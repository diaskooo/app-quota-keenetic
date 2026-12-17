'use strict';
// Static demo (GitHub Pages): answers the page's /api/ requests in the browser, with no server.
// GET requests come from data/<lang>/*.json — snapshots of `go run ./tools/demo -export`, i.e. the real API on the
// demo's made-up data. Actions (bonus, block, pause, editing rules and groups) change a copy in memory and
// rebuild the rules' state the way internal/policy does; a reload starts over. Nothing reaches a router.
// The made-up names come in the page's language (data/ru, data/en; LANG of i18n.js, loaded before this file):
// changing the language reloads the page with the other set.
(() => {
  const realFetch = window.fetch.bind(window);
  const REPO = 'https://github.com/diaskooo/app-quota-keenetic';
  const MiB = 1 << 20;
  const DAYS = ['sun', 'mon', 'tue', 'wed', 'thu', 'fri', 'sat'];
  const lang = typeof LANG !== 'undefined' && LANG === 'en' ? 'en' : 'ru';
  const L = (ru, en) => lang === 'en' ? en : ru;
  const dataURL = name => new URL(`data/${lang}/${name}.json`, document.baseURI);
  const clone = x => JSON.parse(JSON.stringify(x));

  // ---------- dates: the snapshots move to "now" ----------
  const pad = n => String(n).padStart(2, '0');
  const localDate = d => `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
  const dayNum = s => { const [y, m, d] = s.split('-').map(Number); return Date.UTC(y, m - 1, d) / 864e5; };
  const addDays = (s, n) => new Date((dayNum(s) + n) * 864e5).toISOString().slice(0, 10);
  const UNIX_KEYS = new Set(['at', 'since', 'now', 'start']); // journal and traffic times, seconds

  let builtAt = 0, dayDelta = 0;
  // shift moves a snapshot's times by the time passed since the export, its dates by whole days
  function shift(x, key) {
    if (Array.isArray(x)) return x.map(v => shift(v));
    if (x && typeof x === 'object') {
      for (const k of Object.keys(x)) x[k] = shift(x[k], k);
      return x;
    }
    if (typeof x === 'string') {
      if (/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}/.test(x)) return new Date(Date.parse(x) + Date.now() - builtAt).toISOString();
      if (/^\d{4}-\d{2}-\d{2}$/.test(x)) return addDays(x, dayDelta);
    }
    if (typeof x === 'number' && UNIX_KEYS.has(key) && x > 1e9) return x + Math.round((Date.now() - builtAt) / 1000);
    return x;
  }

  // ---------- snapshots ----------
  const cache = {};
  function raw(name) {
    if (!cache[name]) {
      cache[name] = realFetch(dataURL(name), { cache: 'no-cache' }).then(r => {
        if (!r.ok) throw new Error(`${name}: ${r.status}`);
        return r.json();
      });
    }
    return cache[name];
  }
  const snapshot = async name => shift(clone(await raw(name)));

  // ---------- state ----------
  const st = { login: 'demo' }; // signed in from the start: the demo is for looking around
  let ready;
  function init() {
    ready = ready || (async () => {
      const [meta, status, conf] = await Promise.all([raw('meta'), raw('status'), raw('config')]);
      builtAt = meta.built_at;
      dayDelta = dayNum(localDate(new Date())) - dayNum(status.today);
      st.status = shift(clone(status));
      st.cfg = clone(conf.config);
      st.rev = 1;
      st.usage = {}; // rule → mac → today's use (made up by the demo)
      st.ov = {};    // rule → today's manual actions
      for (const r of st.status.rules) {
        st.usage[r.id] = Object.fromEntries((r.hosts || []).map(h => [h.mac, { m: h.minutes, b: h.bytes }]));
        st.ov[r.id] = r.overrides;
      }
    })();
    return ready;
  }

  // ---------- internal/policy, in JavaScript ----------
  const hhmm = s => { const [h, m] = s.split(':').map(Number); return h * 60 + m; };
  function inWindows(ws, now) {
    if (!ws || !ws.length) return true;
    const m = now.getHours() * 60 + now.getMinutes(), today = now.getDay(), yesterday = (today + 6) % 7;
    const has = (days, d) => (days || []).includes(DAYS[d]);
    return ws.some(w => {
      const from = hhmm(w.from), to = hhmm(w.to);
      if (to > from) return has(w.days, today) && m >= from && m < to;
      return (has(w.days, today) && m >= from) || (has(w.days, yesterday) && m < to); // crosses midnight
    });
  }

  // nextChange: the next moment (unix seconds) inWindows changes, 0 if it never does
  function nextChange(ws, now) {
    const was = inWindows(ws, now);
    let next = 0;
    for (const w of ws) for (let day = -1; day <= 8; day++) for (const m of [hhmm(w.from), hhmm(w.to)]) {
      const t = new Date(now.getFullYear(), now.getMonth(), now.getDate() + day, 0, m);
      if (t > now && (!next || t < next) && inWindows(ws, t) !== was) next = t;
    }
    return next ? next.getTime() / 1000 : 0;
  }

  const isScheduled = r => (r.active_windows || []).length > 0;
  // isAlways: a rule without limits and windows is in force all the time
  const isAlways = r => !isScheduled(r) && !r.limit_min && !r.limit_mb && !(r.windows || []).length;

  function evaluate(r, u, ov, now, paused) {
    const weekend = now.getDay() === 0 || now.getDay() === 6;
    const pick = l => l ? (weekend ? l.weekend : l.weekday) : null;
    const d = {
      has_time_limit: false, limit_min: 0, used_min: u.m, remaining_min: 0,
      has_traffic_limit: false, limit_bytes: 0, used_bytes: u.b, remaining_bytes: 0,
      blocked: false, reason: '', in_window: inWindows(r.windows, now),
    };
    const lm = pick(r.limit_min);
    if (lm != null) {
      d.has_time_limit = true;
      d.limit_min = lm + (ov.bonus_min || 0);
      d.remaining_min = Math.max(0, d.limit_min - u.m);
    }
    const lb = pick(r.limit_mb);
    if (lb != null) {
      d.has_traffic_limit = true;
      d.limit_bytes = (lb + (ov.bonus_mb || 0)) * MiB;
      d.remaining_bytes = Math.max(0, d.limit_bytes - u.b);
    }
    const block = reason => Object.assign(d, { blocked: true, reason });
    if (paused || !r.enabled || ov.unblock_today) return d;
    if (now.getTime() / 1000 < (ov.allow_until || 0)) return Object.assign(d, { allowed_until: ov.allow_until });
    if (ov.block_now) return block('manual');
    if (d.has_time_limit && u.m >= d.limit_min) return block('limit');
    if (d.has_traffic_limit && u.b >= d.limit_bytes) return block('traffic');
    if (isAlways(r)) return block('always');
    if (isScheduled(r)) return inWindows(r.active_windows, now) ? block('schedule') : d;
    if (!d.in_window) return block('window');
    return d;
  }

  const demoLAN = v => v === 'off' ? {} : (!v || v === 'auto') ? { addr: '192.168.1.1:8091' } : { addr: v };

  // recompute rebuilds the rules' state from the config, the made-up use and today's actions. As in the demo,
  // rules are evaluated at noon: the page shows quotas, not the time of day it was opened at.
  function recompute() {
    const s = st.status, cfg = st.cfg, today = localDate(new Date());
    const noon = new Date(); noon.setHours(12, 0, 0, 0);
    s.today = today;
    s.mode = cfg.mode || 'run';
    s.lan = demoLAN(cfg.lan_listen);
    s.last_poll = new Date(Math.floor(Date.now() / 300000) * 300000).toISOString();
    s.rules = cfg.rules.map(r => {
      const g = cfg.groups.find(x => x.id === r.group);
      const hosts = (g ? g.hosts : []).map(mac => {
        const u = (st.usage[r.id] || {})[mac] || { m: 0, b: 0 };
        return { mac, minutes: u.m, bytes: u.b };
      });
      const u = { m: hosts.reduce((a, h) => a + h.minutes, 0), b: hosts.reduce((a, h) => a + h.bytes, 0) };
      const ov = Object.assign({ bonus_min: 0, block_now: false, unblock_today: false }, st.ov[r.id], { date: today });
      const d = evaluate(r, u, ov, noon, s.paused);
      const out = Object.assign({ id: r.id, name: r.name, group: r.group, enabled: r.enabled }, d,
        { overrides: ov, hosts, action: r.action === 'throttle' ? 'throttle' : 'block' });
      if (!out.reason) delete out.reason;
      if (isAlways(r)) out.always = true;
      if (isScheduled(r)) Object.assign(out, { scheduled: true, in_schedule: inWindows(r.active_windows, noon), schedule_change: nextChange(r.active_windows, noon) });
      if (r.action === 'throttle') out.throttle_kbps = r.throttle_kbps;
      return out;
    }).sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0);
    s.qos = (cfg.qos || []).map(q => ({ category: q.category, priority: q.priority, active: q.enabled && !s.paused && inWindows(q.windows, noon) }));
    return s;
  }

  // ---------- the API ----------
  const ok = x => [200, x];
  const fail = (code, error) => [code, { error }];
  const notHere = () => fail(502, L('В демо-версии недоступно: здесь ничего не устанавливается и не удаляется', 'Not available in the demo: nothing is installed or removed here'));
  const status = () => ok(recompute());

  async function trafficSnapshot(q) {
    const key = f => [q.by, q.range, f.mac && 'm' + f.mac.replace(/:/g, ''), f.app && 'a' + f.app, f.group && 'g' + f.group].filter(Boolean).join('_');
    // the snapshots have one filter at most (tools/demo/export.go); of a combined one the device wins,
    // then the category, then the application
    const one = q.mac ? { mac: q.mac } : q.group ? { group: q.group } : q.app && q.by !== 'group' ? { app: q.app } : {};
    for (const f of [one, {}]) {
      try { return await snapshot('traffic/' + key(f)); } catch (e) { /* the next one */ }
    }
    return null;
  }

  async function get(path, q) {
    switch (path) {
      case 'status': return status();
      case 'config': return ok({ revision: String(st.rev), config: clone(st.cfg) });
      case 'hosts': {
        const hosts = await snapshot('hosts');
        for (const h of hosts) {
          const groups = st.cfg.groups.filter(g => g.hosts.includes(h.mac)).map(g => g.id);
          if (groups.length) h.groups = groups; else delete h.groups;
        }
        return ok(hosts);
      }
      case 'history': {
        const h = await snapshot('history');
        const days = Math.min(Math.max(parseInt(q.days, 10) || 30, 1), 90);
        h.days = (h.days || []).slice(-days);
        return ok(h);
      }
      case 'catalog': {
        const all = await raw('catalog'), text = (q.q || '').toLowerCase();
        const def = q.kind === 'group' || !text ? 200 : 30;
        const limit = Math.min(Math.max(parseInt(q.limit, 10) || def, 1), 200);
        return ok(all.filter(it => (!q.kind || it.kind === q.kind) &&
          (text ? (it.short + ' ' + it.long).toLowerCase().includes(text) : it.kind === 'group')).slice(0, limit));
      }
      case 'traffic': {
        const t = await trafficSnapshot(q);
        return t ? ok(t) : fail(400, L('нет такого среза трафика в демо', 'no such traffic view in the demo'));
      }
      case 'journal': case 'lan-addrs': case 'diag': case 'system': case 'update':
        return ok(await snapshot(path));
    }
    return fail(404, 'нет такого метода API');
  }

  function post(path, b) {
    const s = st.status;
    const rule = path.match(/^rules\/([^/]+)\/(bonus|block|unblock|allow|reset)$/);
    if (rule) {
      const [, id, act] = rule;
      if (!st.cfg.rules.some(r => r.id === id)) return fail(404, L(`правила ${id} нет`, `no rule ${id}`));
      const ov = Object.assign({ bonus_min: 0, block_now: false, unblock_today: false }, st.ov[id]);
      if (act === 'bonus') {
        if (b.mb) ov.bonus_mb = Math.max(0, (ov.bonus_mb || 0) + b.mb); else ov.bonus_min += b.minutes || 0;
      } else if (act === 'block') Object.assign(ov, { block_now: true, unblock_today: false, allow_until: 0 });
      else if (act === 'unblock') { // a scheduled rule: until its current interval ends
        const r = st.cfg.rules.find(x => x.id === id), noon = new Date(); noon.setHours(12, 0, 0, 0);
        const inside = isScheduled(r) && inWindows(r.active_windows, noon), end = inside ? nextChange(r.active_windows, noon) : 0;
        Object.assign(ov, { block_now: false, unblock_today: !isScheduled(r) || (inside && !end), allow_until: end });
      }
      else if (act === 'allow') {
        // counted from noon: the demo evaluates its rules at noon (see recompute)
        if (!(b.minutes >= 1 && b.minutes <= 1440)) return fail(400, L('ожидается {"minutes": n}, n от 1 до 1440', 'expected {"minutes": n}, n from 1 to 1440'));
        const noon = new Date(); noon.setHours(12, 0, 0, 0);
        ov.allow_until = Math.max(noon.getTime() / 1000, ov.allow_until || 0) + b.minutes * 60;
      }
      st.ov[id] = act === 'reset' ? {} : ov;
      return status();
    }
    switch (path) {
      case 'pause': s.paused = !!b.paused; return status();
      case 'ntce/enable': Object.assign(s.ntce, { service_enabled: true, stats_enabled: true }); return status();
      case 'publish': {
        const name = s.publish.keendns;
        s.publish = b.on ? { keendns: name, on: true, url: 'https://appquota.' + name } : { keendns: name, on: false };
        return status();
      }
      case 'rci-token': {
        const t = typeof b.token === 'string' ? b.token.trim() : null;
        if (t === null) return fail(400, L('ожидается {"token": "…"}', 'expected {"token": "…"}'));
        if (t && !/^[A-Za-z0-9._~+/=-]{16,512}$/.test(t)) return fail(400, L('токен доступа не подходит: это не похоже на токен', 'the access token does not fit: this does not look like a token'));
        s.rci = { mode: 'token', token_id: (s.rci && s.rci.token_id || 2) + 1, own: !t, since: new Date().toISOString() };
        return status();
      }
      case 'uninstall': case 'update': case 'remove': return notHere();
    }
    return fail(404, 'нет такого метода API');
  }

  function putConfig(b) {
    if (!b || !b.config) return fail(400, L('ожидается {revision, config}', 'expected {revision, config}'));
    if (b.revision && b.revision !== String(st.rev)) return fail(409, L('конфигурацию успели изменить — обновите страницу', 'the configuration has changed — reload the page'));
    st.cfg = clone(b.config);
    st.rev++;
    st.status.events = (st.status.events || []).concat({ at: new Date().toISOString(), text: L('Настройки изменены.', 'Settings changed.') });
    recompute();
    return ok({ revision: String(st.rev), config: clone(st.cfg) });
  }

  async function handle(method, path, q, b) {
    if (path === 'login' && method === 'POST') {
      if (!b || !b.login || !b.password) return fail(401, L('Введите имя пользователя и пароль', 'Enter the user name and password'));
      st.login = b.login;
      return ok({ login: b.login });
    }
    if (path === 'health') return ok({ ok: true });
    if (!st.login) return fail(401, L('нужен вход', 'sign-in required'));
    await init();
    if (path === 'logout' && method === 'POST') { st.login = ''; return ok({ ok: true }); }
    if (path === 'session' && method === 'GET') return ok({ login: st.login });
    if (method === 'GET') return get(path, q);
    if (method === 'POST') return post(path, b || {});
    if (method === 'PUT' && path === 'config') return putConfig(b);
    return fail(405, L('метод не поддерживается', 'method not supported'));
  }

  window.fetch = async (input, opt = {}) => {
    const url = new URL(typeof input === 'string' ? input : input.url, location.href);
    if (url.origin !== location.origin || !url.pathname.startsWith('/api/')) return realFetch(input, opt);
    let body = null;
    try { body = opt.body ? JSON.parse(opt.body) : null; } catch (e) { /* not JSON */ }
    let code, data;
    try {
      [code, data] = await handle((opt.method || 'GET').toUpperCase(), url.pathname.slice('/api/'.length),
        Object.fromEntries(url.searchParams), body);
    } catch (e) {
      [code, data] = fail(500, L('демо: ', 'demo: ') + e.message);
    }
    return new Response(JSON.stringify(data), { status: code, headers: { 'Content-Type': 'application/json' } });
  };

  // no service worker: a cached copy of the page would outlive the next deploy
  if (navigator.serviceWorker) navigator.serviceWorker.register = () => Promise.resolve();

  document.addEventListener('DOMContentLoaded', () => {
    const h1 = document.querySelector('.appbar h1');
    if (h1) {
      const chip = document.createElement('a');
      chip.className = 'chip status warn demo-chip';
      chip.href = REPO;
      chip.target = '_blank';
      chip.rel = 'noopener';
      chip.title = L('Демо на выдуманных данных. Изменения действуют до перезагрузки страницы. Исходный код — на GitHub',
        'Demo on made-up data. Changes last until the page is reloaded. The source code is on GitHub');
      chip.textContent = L('демо', 'demo');
      h1.append(chip);
    }
    const hint = document.querySelector('.login-hint');
    if (hint) hint.textContent = L('Демо: подойдут любые имя и пароль', 'Demo: any user name and password will do');
    const css = document.createElement('style');
    css.textContent = '.appbar h1 { display: flex; align-items: center; gap: 8px; } .demo-chip { text-decoration: none; }';
    document.head.append(css);
  });
  window.addEventListener('load', () => {
    if (typeof toast === 'function') toast(L('Демо на выдуманных данных: действия и правки работают до перезагрузки страницы',
      'Demo on made-up data: actions and edits work until the page is reloaded'));
    // the other language has its own set of made-up names: start over with it (app.js calls applyLang by name)
    if (typeof applyLang === 'function') window.applyLang = l => { setLang(l); location.reload(); };
  });
})();
