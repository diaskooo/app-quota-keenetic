'use strict';
// appquota UI: vanilla JS, no build step. Every text from the router (device names) goes through text nodes.

const S = {
  tab: 'today', status: null, cfg: null, rev: '', hosts: null, hostByMac: {},
  draft: null, draftErr: '', qosDraft: null, history: null, histRule: '', histDays: 30, histMetric: 'time', diag: null, busy: false,
  login: '', started: false,
};
const DAYS = [['mon', 'Пн'], ['tue', 'Вт'], ['wed', 'Ср'], ['thu', 'Чт'], ['fri', 'Пт'], ['sat', 'Сб'], ['sun', 'Вс']];
const REASON = { limit: 'Время исчерпано', traffic: 'Трафик исчерпан', window: 'Вне разрешённого времени', manual: 'Заблокировано вручную', always: 'Постоянно' };
const MIB = 1048576;
// device speed presets of a throttle rule, kbit/s (the router accepts 64…100000)
const RATES = [128, 256, 512, 1024, 2048, 3072, 5120, 10240, 20480, 51200];

// IntelliQoS groupsets (names as in the router's web interface) and priorities: 1 is served first.
const QOS_CAT = {
  calling: ['Конференц-связь и телефония', 1], gaming: ['Игры', 2], streaming: ['Потоковое видео и аудио', 3],
  work: ['Удалённая работа и обучение', 4], surfing: ['Интернет-серфинг', 5], other: ['Другие', 6], filetransfering: ['Обмен файлами', 7],
};
const QOS_PRIO = ['', 'наивысший', 'критичный', 'высокий', 'выше среднего', 'средний', 'обычный', 'низкий'];
function qosPrio(p) { return `${p} — ${QOS_PRIO[p]}`; }

// fmtKbps: 512 → "512 Кбит/с", 1024 → "1 Мбит/с", 1536 → "1,5 Мбит/с".
function fmtKbps(kbps) {
  if (kbps < 1024) return `${kbps} Кбит/с`;
  return `${String(Math.round(kbps / 1024 * 10) / 10).replace('.', ',')} Мбит/с`;
}

// throttleText: "1 Мбит/с" or "1 Мбит/с ↓ · 512 Кбит/с ↑".
function throttleText(t) {
  return t.up && t.up !== t.down ? `${fmtKbps(t.down)} ↓ · ${fmtKbps(t.up)} ↑` : fmtKbps(t.down);
}

// ---------- helpers ----------
function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'class') el.className = v;
    else if (k === 'value') el.value = v;
    else if (k === 'checked') el.checked = !!v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat(Infinity)) {
    if (kid == null || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}
const svgNS = 'http://www.w3.org/2000/svg';
function s(tag, attrs, ...kids) {
  const el = document.createElementNS(svgNS, tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v); else el.setAttribute(k, v);
  }
  for (const kid of kids.flat()) if (kid != null) el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  return el;
}

class ApiError extends Error { constructor(msg, status) { super(msg); this.status = status; } }

async function api(method, path, body) {
  const opt = { method, headers: { 'X-AQ-Request': '1' }, cache: 'no-store' };
  if (body !== undefined) { opt.headers['Content-Type'] = 'application/json'; opt.body = JSON.stringify(body); }
  let res;
  try { res = await fetch(path, opt); } catch (e) { throw new ApiError('Нет связи с роутером', 0); }
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch (e) { /* not JSON */ }
  if (res.status === 401 && path !== '/api/login') showLogin('Сеанс завершён — войдите снова');
  if (!res.ok) throw new ApiError((data && data.error) || `Ошибка ${res.status}`, res.status);
  return data;
}

let toastTimer;
function toast(msg, bad) {
  const t = document.getElementById('toast');
  t.textContent = msg;
  t.className = 'show' + (bad ? ' bad' : '');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.className = ''; }, bad ? 6000 : 2500);
}

function fmtMin(m) {
  m = Math.max(0, Math.round(m));
  if (m < 60) return `${m} мин`;
  const hh = Math.floor(m / 60), mm = m % 60;
  return mm ? `${hh} ч ${mm} мин` : `${hh} ч`;
}
function fmtTime(iso) {
  const d = new Date(iso);
  if (!iso || d.getFullYear() < 2000) return '—';
  return d.toLocaleString('ru-RU', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit' });
}
function fmtDate(date) {
  const d = new Date(date + 'T12:00:00');
  return d.toLocaleDateString('ru-RU', { weekday: 'short', day: 'numeric', month: 'short' });
}
function fmtUptime(sec) {
  const d = Math.floor(sec / 86400), hh = Math.floor(sec % 86400 / 3600), mm = Math.floor(sec % 3600 / 60);
  return (d ? `${d} д ` : '') + `${hh} ч ${mm} мин`;
}
function hostName(mac) { const x = S.hostByMac[mac]; return (x && x.name) || mac; }
function groupName(id) { const g = S.cfg && S.cfg.groups.find(x => x.id === id); return g ? g.name : id; }
function newId(prefix) { return prefix + Date.now().toString(36); }
function clone(x) { return JSON.parse(JSON.stringify(x)); }
function isWeekend(date) { const d = new Date(date + 'T12:00:00').getDay(); return d === 0 || d === 6; }

// ---------- data ----------
async function loadStatus() { S.status = await api('GET', '/api/status'); renderHealth(); }
async function loadConfig() { const r = await api('GET', '/api/config'); S.cfg = r.config; S.rev = r.revision; }
async function loadHosts() {
  try {
    S.hosts = await api('GET', '/api/hosts');
    S.hostByMac = Object.fromEntries(S.hosts.map(x => [x.mac, x]));
  } catch (e) { S.hosts = S.hosts || []; toast('Список устройств: ' + e.message, true); }
}

// saveConfig applies a change to a copy of the config and sends it; on success the server's copy wins.
async function saveConfig(mutate, okMsg) {
  const cfg = clone(S.cfg);
  mutate(cfg);
  try {
    const r = await api('PUT', '/api/config', { revision: S.rev, config: cfg });
    S.cfg = r.config; S.rev = r.revision;
    toast(r.warning || okMsg, !!r.warning);
    loadStatus().then(render).catch(() => {});
    return '';
  } catch (e) {
    if (e.status === 409) { await loadConfig(); render(); }
    return e.message;
  }
}

async function action(path, body, okMsg) {
  if (S.busy) return;
  S.busy = true;
  try {
    const r = await api('POST', path, body);
    if (r && r.warning) { S.status = r.status; toast(r.warning, true); } else { S.status = r; toast(okMsg); }
    renderHealth(); render();
  } catch (e) { toast(e.message, true); } finally { S.busy = false; }
}

// ---------- layout ----------
function renderHealth() {
  const el = document.getElementById('health');
  const st = S.status;
  if (!st) { el.textContent = ''; return; }
  const problems = (st.warnings || []).length + (st.last_error ? 1 : 0) + (st.enforce_error ? 1 : 0);
  el.className = 'health chip status ' + (problems ? 'bad' : 'good');
  const t = new Date(st.last_poll);
  el.textContent = problems ? 'есть проблемы' : (t.getFullYear() > 2000 ? 'обновлено ' + t.toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit' }) : '');
}

function setTab(tab) {
  S.tab = tab;
  S.draft = null;
  if (location.hash !== '#' + tab) history.replaceState(null, '', '#' + tab);
  for (const b of document.querySelectorAll('#tabs button')) b.setAttribute('aria-current', b.dataset.tab === tab ? 'page' : 'false');
  render();
  if (tab === 'history') loadHistory();
  if (tab === 'traffic') loadTraffic();
  if (tab === 'settings') {
    api('GET', '/api/diag').then(d => { S.diag = d; if (S.tab === 'settings') render(); }).catch(() => {});
    api('GET', '/api/lan-addrs').then(a => { S.lanAddrs = a; if (S.tab === 'settings') render(); }).catch(() => {});
  }
  if (tab === 'groups' || tab === 'today' || tab === 'history') loadHosts().then(render);
}

function render() {
  const view = document.getElementById('view');
  if (!S.status || !S.cfg) return;
  const y = window.scrollY;
  const fn = { today: viewToday, rules: S.draft ? viewRuleEditor : viewRules, groups: viewGroups, history: viewHistory, traffic: viewTraffic, settings: viewSettings }[S.tab];
  // card lists flow into two columns on wide screens (style.css); editors, charts and tables stay full width
  view.dataset.layout = ['today', 'groups', 'settings'].includes(S.tab) || (S.tab === 'rules' && !S.draft) ? 'cards' : 'wide';
  view.replaceChildren(...[fn()].flat());
  window.scrollTo(0, y);
}

function banners() {
  const st = S.status, out = [];
  if (st.uninstalled) out.push(h('div', { class: 'banner bad' }, 'Сервис отключён командой «удалить»: блокировок нет. Чтобы удалить его полностью, выполните на роутере /opt/etc/appquota/uninstall.sh.'));
  if (st.paused) out.push(h('div', { class: 'banner' }, 'Пауза: все блокировки сняты, учёт времени продолжается.',
    h('div', {}, h('button', { class: 'btn primary', onclick: () => action('/api/pause', { paused: false }, 'Блокировки снова действуют') }, 'Возобновить'))));
  if (st.mode === 'dry-run') out.push(h('div', { class: 'banner' }, 'Режим наблюдения (dry-run): время считается, но роутер не блокирует.'));
  for (const w of st.warnings || []) out.push(h('div', { class: 'banner bad' }, w));
  if (st.last_error) out.push(h('div', { class: 'banner bad' }, 'Ошибка опроса: ' + st.last_error));
  if (st.enforce_error) out.push(h('div', { class: 'banner bad' }, 'Ошибка блокировки: ' + st.enforce_error));
  return out;
}

// ---------- Today ----------
function viewToday() {
  const st = S.status, out = banners();
  if (!st.rules.length) {
    out.push(h('div', { class: 'card' }, 'Правил пока нет. ', h('button', { class: 'btn primary', onclick: () => { setTab('rules'); startRule(); } }, 'Создать правило')));
  }
  for (const r of st.rules) out.push(ruleCard(r));
  const qos = (st.qos || []).filter(q => q.active);
  if (qos.length) {
    out.push(h('div', { class: 'card' },
      h('div', { class: 'row between' }, h('div', { class: 'title' }, 'Приоритеты приложений'), h('span', { class: 'chip status warn' }, 'по расписанию')),
      h('ul', { class: 'hosts' }, qos.map(q => h('li', {}, h('span', {}, (QOS_CAT[q.category] || [q.category])[0]), h('span', {}, qosPrio(q.actual || q.priority))))),
      h('div', { class: 'muted' }, 'Для всей сети, пока идёт интервал; потом вернётся прежний порядок групп. Скорость не ограничивается: приоритет решает, кого роутер обслуживает первым, когда канал загружен.')));
  }
  out.push(...strangers());
  if ((st.events || []).length) {
    out.push(h('h2', {}, 'События'), h('div', { class: 'card' }, h('ul', { class: 'hosts' },
      st.events.slice().reverse().map(e => h('li', {}, h('span', {}, e.text), h('span', { class: 'muted' }, fmtTime(e.at)))))));
  }
  out.push(h('p', { class: 'muted' }, `Данные обновляются раз в ${Math.round(S.cfg.poll_interval_sec / 60)} мин; ручные действия применяются сразу.`));
  return out;
}

// meter is "used of limit" with a progress bar; red once the limit is reached.
function meter(used, limit, fmt, rest) {
  const bar = h('div', { class: 'bar' + (used >= limit ? ' over' : '') }, h('div'));
  bar.firstChild.style.width = (limit > 0 ? Math.min(100, used / limit * 100) : 100) + '%';
  return [h('div', { class: 'row between', style: null },
    h('div', {}, h('span', { class: 'big' }, fmt(used)), h('span', { class: 'muted' }, ` из ${fmt(limit)}`)),
    h('div', { class: 'muted' }, rest)), bar];
}

function ruleCard(r) {
  const ov = r.overrides || {};
  let chip;
  if (!r.enabled) chip = h('span', { class: 'chip status off' }, 'Выключено');
  else if (r.blocked && r.action === 'throttle') chip = h('span', { class: 'chip status warn', title: REASON[r.reason] || '' }, 'Замедлено');
  else if (r.blocked) chip = h('span', { class: 'chip status bad' }, REASON[r.reason] || 'Заблокировано');
  else if (ov.unblock_today) chip = h('span', { class: 'chip status warn' }, 'Без ограничений до конца дня');
  else if (S.status.paused) chip = h('span', { class: 'chip status warn' }, 'Пауза');
  else chip = h('span', { class: 'chip status good' }, 'Доступно');

  const meters = [];
  if (r.has_time_limit) meters.push(meter(r.used_min, r.limit_min, fmtMin, r.remaining_min > 0 ? `осталось ${fmtMin(r.remaining_min)}` : 'время исчерпано'));
  if (r.has_traffic_limit) meters.push(meter(r.used_bytes, r.limit_bytes, fmtBytes, r.remaining_bytes > 0 ? `осталось ${fmtBytes(r.remaining_bytes)}` : 'трафик исчерпан'));
  const unlimited = [];
  if (!r.has_time_limit) unlimited.push('время ' + fmtMin(r.used_min));
  if (!r.has_traffic_limit && r.used_bytes > 0) unlimited.push('трафик ' + fmtBytes(r.used_bytes));

  const extras = [];
  if (ov.bonus_min) extras.push(h('span', { class: 'chip' }, `+${fmtMin(ov.bonus_min)} добавлено сегодня`));
  if (ov.bonus_mb) extras.push(h('span', { class: 'chip' }, `+${fmtBytes(ov.bonus_mb * MIB)} трафика добавлено сегодня`));
  if (!r.in_window && r.enabled) extras.push(h('span', { class: 'chip' }, 'сейчас вне разрешённого времени'));
  const throttle = r.action === 'throttle';
  if (throttle && r.blocked) extras.push(h('span', { class: 'chip' }, `скорость ${throttleText(r.throttle_kbps)}` + (r.reason === 'always' ? ' постоянно' : '')));

  const rule = r.id, base = `/api/rules/${encodeURIComponent(rule)}`;
  const bonus = m => action(base + '/bonus', { minutes: m }, `Добавлено ${fmtMin(m)}`);
  const bonusMB = mb => action(base + '/bonus', { mb }, `Добавлено ${fmtMB(mb)}`);
  const acts = [
    r.has_time_limit ? [
      h('button', { class: 'btn', onclick: () => bonus(15) }, '+15 мин'),
      h('button', { class: 'btn', onclick: () => bonus(30) }, '+30 мин'),
      h('button', { class: 'btn', onclick: () => bonus(60) }, '+1 ч')] : null,
    r.has_traffic_limit ? [
      h('button', { class: 'btn', onclick: () => bonusMB(500) }, '+500 МБ'),
      h('button', { class: 'btn', onclick: () => bonusMB(1024) }, '+1 ГБ')] : null,
    r.blocked
      ? h('button', { class: 'btn primary', onclick: () => action(base + '/unblock', {}, 'Ограничение снято до конца дня') }, throttle ? 'Без замедления до конца дня' : 'Разрешить до конца дня')
      : h('button', { class: 'btn danger', onclick: () => action(base + '/block', {}, throttle ? 'Замедлено до конца дня' : 'Заблокировано до конца дня') }, throttle ? 'Замедлить сейчас' : 'Заблокировать сейчас'),
  ];
  if (ov.bonus_min || ov.bonus_mb || ov.block_now || ov.unblock_today) {
    acts.push(h('button', { class: 'btn', onclick: () => action(base + '/reset', {}, 'Ручные действия отменены') }, 'Отменить ручные действия'));
  }

  return h('div', { class: 'card' + (r.enabled ? '' : ' dim') },
    h('div', { class: 'row between' }, h('div', { class: 'grow' }, h('div', { class: 'title' }, r.name), h('div', { class: 'muted' }, groupName(r.group))), chip),
    meters,
    unlimited.length ? h('div', { class: 'muted' }, (meters.length ? 'Без лимита: ' : 'Сегодня: ') + unlimited.join(', ')) : null,
    extras.length ? h('div', { class: 'row' }, extras) : null,
    (r.hosts || []).length ? h('ul', { class: 'hosts' },
      r.hosts.map(x => h('li', {}, h('span', { class: 'row' }, h('span', { class: 'dot' + ((S.hostByMac[x.mac] || {}).active ? ' on' : '') }), hostName(x.mac)),
        h('span', {}, fmtMin(x.minutes) + (x.bytes > 0 || r.has_traffic_limit ? ' · ' + fmtBytes(x.bytes || 0) : ''))))) : null,
    r.enabled ? h('div', { class: 'actions' }, acts) : null);
}

// strangers: devices in no group at all where a rule's apps were seen today — a new device or a device that
// changed its random MAC. The parent can add it to a group or hide it (kept in this browser).
const IGNORED_KEY = 'appquota.ignored';
function ignored() { try { return JSON.parse(localStorage.getItem(IGNORED_KEY)) || []; } catch (e) { return []; } }
function strangers() {
  if (!S.hosts) return [];
  const skip = ignored(), out = [];
  for (const x of S.hosts) {
    if ((x.groups || []).length || !(x.seen_rules || []).length || skip.includes(x.mac)) continue;
    const rules = x.seen_rules.map(id => S.cfg.rules.find(r => r.id === id)).filter(Boolean);
    const groups = [...new Set(rules.map(r => r.group))];
    out.push(h('div', { class: 'card' },
      h('div', {}, h('b', {}, x.name || x.mac), x.name ? h('span', { class: 'muted' }, ' ' + x.mac) : null),
      h('div', { class: 'muted' }, `За сутки замечено: ${rules.map(r => r.name).join(', ')}. Устройство не входит ни в одну группу — лимиты на него не действуют.`),
      x.random_mac ? h('div', { class: 'warnline' }, '⚠ Случайный MAC — возможно, это знакомое устройство с новым адресом.') : null,
      h('div', { class: 'actions' },
        groups.map(gid => h('button', {
          class: 'btn', onclick: async () => {
            const err = await saveConfig(c => { const g = c.groups.find(g => g.id === gid); if (g && !g.hosts.includes(x.mac)) g.hosts.push(x.mac); }, 'Устройство добавлено в группу');
            if (err) toast(err, true); else loadHosts().then(render);
          },
        }, `Добавить в «${groupName(gid)}»`)),
        h('button', { class: 'btn', onclick: () => { localStorage.setItem(IGNORED_KEY, JSON.stringify([...skip, x.mac])); render(); } }, 'Скрыть'))));
  }
  return out.length ? [h('h2', {}, 'Устройства без ограничений'), ...out] : [];
}

// windowsEditor edits a list of time windows in place: days, from, to; def is the window "+" adds.
function windowsEditor(ws, def) {
  return [
    ws.map((w, i) => h('div', { class: 'window' },
      h('div', { class: 'days' }, DAYS.map(([id, label]) => h('button', {
        type: 'button', 'aria-pressed': String(w.days.includes(id)),
        onclick: () => { w.days = w.days.includes(id) ? w.days.filter(x => x !== id) : DAYS.map(x => x[0]).filter(x => x === id || w.days.includes(x)); render(); },
      }, label))),
      h('div', { class: 'row' }, 'с', h('input', { type: 'time', value: w.from, onchange: e => { w.from = e.target.value; } }),
        'до', h('input', { type: 'time', value: w.to === '24:00' ? '00:00' : w.to, onchange: e => { w.to = e.target.value === '00:00' ? '24:00' : e.target.value; } }),
        h('button', { class: 'btn danger', onclick: () => { ws.splice(i, 1); render(); } }, 'Убрать')))),
    h('div', { class: 'actions' }, h('button', { class: 'btn', onclick: () => { ws.push(clone(def)); render(); } }, '+ Интервал времени')),
    h('div', { class: 'muted' }, 'Интервал, который заканчивается раньше, чем начинается, переходит через полночь (например 20:00–02:00).'),
  ];
}

// ---------- Rules ----------
function windowsText(ws) {
  if (!ws || !ws.length) return 'весь день';
  return ws.map(w => {
    const days = w.days.length === 7 ? 'ежедневно' : DAYS.filter(d => w.days.includes(d[0])).map(d => d[1]).join(', ');
    return `${days} ${w.from}\u2060–\u2060${w.to}`; // word joiners: the range never wraps at the dash
  }).join('; ');
}

// limitsText: "Лимит: будни 2 ч, выходные 3 ч · Трафик: будни 2 ГБ, выходные 5 ГБ".
function limitsText(r) {
  const parts = [];
  if (r.limit_min) parts.push(`Лимит: будни ${fmtMin(r.limit_min.weekday)}, выходные ${fmtMin(r.limit_min.weekend)}`);
  if (r.limit_mb) parts.push(`Трафик: будни ${fmtMB(r.limit_mb.weekday)}, выходные ${fmtMB(r.limit_mb.weekend)}`);
  if (r.action === 'throttle' && r.throttle_kbps) {
    const t = throttleText(r.throttle_kbps);
    parts.push(parts.length ? `Затем замедлить до ${t}` : (r.windows || []).length ? `Вне интервалов замедлить до ${t}` : `Замедление постоянно: ${t}`);
  }
  return parts.length ? parts.join(' · ') : 'Без лимитов';
}

function viewRules() {
  ensureCategories();
  const out = [];
  for (const r of S.cfg.rules) {
    out.push(h('div', { class: 'card' + (r.enabled ? '' : ' dim') },
      h('div', { class: 'row between' },
        h('div', { class: 'grow' }, h('div', { class: 'title' }, r.name), h('div', { class: 'muted' }, `Группа: ${groupName(r.group)}`)),
        h('label', { class: 'switch' }, h('input', {
          type: 'checkbox', checked: r.enabled, onchange: async e => {
            const on = e.target.checked;
            const err = await saveConfig(c => { c.rules.find(x => x.id === r.id).enabled = on; }, on ? 'Правило включено' : 'Правило выключено');
            if (err) { toast(err, true); e.target.checked = !on; }
          },
        }), 'вкл')),
      h('div', { class: 'row', style: null }, r.targets.map(t => h('span', { class: 'chip' }, targetLabel(t)))),
      h('div', { class: 'muted' }, limitsText(r) + ` · Время: ${windowsText(r.windows)}`),
      h('div', { class: 'actions' },
        h('button', { class: 'btn', onclick: () => { S.draft = Object.assign({ windows: [], targets: [] }, clone(r), { _new: false }); S.draftErr = ''; render(); } }, 'Изменить'),
        h('button', {
          class: 'btn danger', onclick: async () => {
            if (!confirm(`Удалить правило «${r.name}»? Блокировки по нему будут сняты.`)) return;
            const err = await saveConfig(c => { c.rules = c.rules.filter(x => x.id !== r.id); }, 'Правило удалено');
            if (err) toast(err, true);
          },
        }, 'Удалить'))));
  }
  out.push(h('button', { class: 'btn primary', onclick: startRule }, '+ Новое правило'));
  return out;
}

function startRule() {
  if (!S.cfg.groups.length) { toast('Сначала создайте группу устройств', true); setTab('groups'); return; }
  S.draft = { id: newId('r'), name: '', enabled: true, group: S.cfg.groups[0].id, targets: [], limit_min: { weekday: 120, weekend: 120 }, windows: [], _new: true };
  S.draftErr = '';
  render();
}

// ---------- Catalog (categories and applications of the traffic classifier) ----------
// The service keeps the catalog in memory; the page additionally keeps the category list (~50 items) and
// the application searches it made, so reopening the editor or typing the same query costs no request.
const CAT = { groups: null, loading: null, err: '', search: new Map() };
const CAT_SEARCH_MAX = 100;

function catName(it) { return it.long || it.short; }

function loadCategories() {
  if (CAT.groups) return Promise.resolve(CAT.groups);
  if (!CAT.loading) {
    CAT.loading = api('GET', '/api/catalog?kind=group&limit=200')
      .then(items => {
        CAT.groups = items.slice().sort((a, b) => catName(a).localeCompare(catName(b), 'ru'));
        CAT.err = '';
        return CAT.groups;
      })
      .finally(() => { CAT.loading = null; });
  }
  return CAT.loading;
}

// ensureCategories starts loading the category list once and re-renders when it arrives.
function ensureCategories() {
  if (CAT.groups || CAT.loading || CAT.err) return;
  loadCategories().then(() => render(), e => { CAT.err = e.message; render(); });
}

async function searchApps(q) {
  const key = q.toLowerCase();
  if (CAT.search.has(key)) return CAT.search.get(key);
  const items = await api('GET', '/api/catalog?kind=application&limit=40&q=' + encodeURIComponent(q));
  if (CAT.search.size >= CAT_SEARCH_MAX) CAT.search.clear();
  CAT.search.set(key, items);
  return items;
}

function categoryName(id, fallback) {
  const g = (CAT.groups || []).find(x => x.id === id);
  return g ? catName(g) : fallback;
}
function targetLabel(t) {
  if (t.kind === 'host') return 'весь трафик';
  return t.kind === 'group' ? 'категория: ' + categoryName(t.id, t.short) : t.short;
}
const ALL_TRAFFIC = { kind: 'host' };
function isAllTraffic(r) { return (r.targets || []).some(t => t.kind === 'host'); }

let searchTimer, searchSeq = 0;
function viewRuleEditor() {
  const d = S.draft;
  ensureCategories();
  const groups = d.targets.filter(t => t.kind === 'group');
  const apps = d.targets.filter(t => t.kind === 'application');
  const chosen = new Set(groups.map(t => t.id));
  const chip = (t, label) => h('span', { class: 'chip' }, label,
    h('button', { 'aria-label': 'Убрать ' + label, onclick: () => { d.targets = d.targets.filter(x => x !== t); render(); } }, '×'));
  const chips = (list, label) => h('div', { class: 'row' }, list.length ? list.map(t => chip(t, label(t))) : h('span', { class: 'muted' }, 'не выбрано'));

  // categories: a select of the ones not chosen yet; choosing one drops its applications (counted by it already)
  const addCategory = id => {
    const g = (CAT.groups || []).find(x => x.id === id);
    if (!g) return;
    const inside = d.targets.filter(t => t.kind !== 'group' && t.group === id);
    d.targets = d.targets.filter(t => !inside.includes(t));
    d.targets.push({ kind: 'group', id: g.id, short: g.short });
    if (inside.length) toast(`Убраны приложения категории «${catName(g)}»: ${inside.map(t => t.short).join(', ')} — их трафик уже учитывается`);
    render();
  };
  let categories;
  if (CAT.groups) {
    categories = h('select', { id: 'rcat', onchange: e => addCategory(+e.target.value) },
      h('option', { value: '' }, '+ Добавить категорию'),
      CAT.groups.filter(g => !chosen.has(g.id)).map(g => h('option', { value: g.id }, catName(g))));
  } else if (CAT.err) {
    categories = h('div', { class: 'row' }, h('span', { class: 'err' }, 'Категории: ' + CAT.err),
      h('button', { class: 'btn', onclick: () => { CAT.err = ''; render(); } }, 'Повторить'));
  } else {
    categories = h('div', { class: 'muted' }, 'Загрузка категорий…');
  }

  const results = h('div', { class: 'results', hidden: true });
  const search = h('input', {
    id: 'rapp', type: 'search', placeholder: 'Найти приложение: youtube, tiktok, roblox…', autocomplete: 'off',
    oninput: e => {
      clearTimeout(searchTimer);
      const q = e.target.value.trim();
      searchTimer = setTimeout(() => runSearch(q, results), 250);
    },
  });

  const num = (obj, key, maxV, step) => h('input', { type: 'number', min: 0, max: maxV, step, value: obj[key], oninput: e => { obj[key] = parseInt(e.target.value, 10) || 0; } });
  // a limit is switched on or off as a whole; off = null, so the rule has no such limit
  const limitBlock = (key, title, unit, def, maxV, step) => [
    h('div', { class: 'row', style: null }, h('label', { class: 'switch' }, h('input', {
      type: 'checkbox', checked: !!d[key], onchange: e => { d[key] = e.target.checked ? Object.assign({}, def) : null; render(); },
    }), title)),
    d[key] ? h('div', { class: 'row' },
      h('span', { class: 'inline' }, 'будни', num(d[key], 'weekday', maxV, step)),
      h('span', { class: 'inline' }, 'выходные', num(d[key], 'weekend', maxV, step)),
      h('span', { class: 'muted' }, unit)) : null,
  ];

  // what happens while the rule is in force: block its applications or slow the devices down
  const allTraffic = isAllTraffic(d);
  const throttle = allTraffic || d.action === 'throttle';
  const rateSelect = (key, label, allowSame) => {
    const cur = d.throttle_kbps[key] || 0;
    const opts = RATES.includes(cur) || !cur ? RATES : [cur, ...RATES].sort((a, b) => a - b);
    return h('span', { class: 'inline' }, label, h('select', { onchange: e => { d.throttle_kbps[key] = +e.target.value; } },
      allowSame ? h('option', { value: 0, selected: !cur ? 'selected' : null }, 'как загрузка') : null,
      opts.map(v => h('option', { value: v, selected: v === cur ? 'selected' : null }, fmtKbps(v)))));
  };
  const actionBlock = [
    h('label', { class: 'field' }, allTraffic ? 'Когда ограничение действует — замедлить устройства' : 'Когда ограничение действует'),
    // all traffic cannot be blocked by an application filter: such a rule only slows the devices down
    allTraffic ? null : segmented([['block', 'Заблокировать приложения'], ['throttle', 'Замедлить устройства']], throttle ? 'throttle' : 'block', v => {
      d.action = v;
      if (v === 'throttle' && !d.throttle_kbps) d.throttle_kbps = { down: 1024 };
      render();
    }, 'Действие'),
    throttle ? [
      h('div', { class: 'row' }, rateSelect('down', 'загрузка', false), rateSelect('up', 'отдача', true)),
      h('div', { class: 'muted' }, (allTraffic ? '' : 'Замедляется весь интернет устройств группы, а не только выбранные приложения (они задают, что считается в лимит). ')
        + 'Используется лимит скорости устройства KeeneticOS: нужен компонент «Ограничитель скорости», устройство должно быть зарегистрировано. '
        + 'Если у устройства уже есть свой лимит, он вернётся, когда замедление снимется; свой лимит строже — он и останется.'),
    ] : null,
  ];

  // what the limits count: the chosen applications and categories, or all traffic of the devices
  const setAllTraffic = on => {
    if (on === allTraffic) return;
    if (on) {
      d._appTargets = d.targets; // kept while the editor is open, in case the choice is switched back
      d.targets = [Object.assign({}, ALL_TRAFFIC)];
      d.action = 'throttle';
      if (!d.throttle_kbps) d.throttle_kbps = { down: 1024 };
    } else {
      d.targets = d._appTargets || [];
    }
    render();
  };
  const what = allTraffic
    ? h('div', { class: 'muted' }, 'Считается весь трафик устройств группы — загрузка и отдача, по учёту самого роутера (классификатор приложений не нужен). '
      + 'Учитываются только зарегистрированные устройства. Трафик, пока устройства замедлены, в лимит не входит.')
    : [
      h('label', { class: 'field', for: 'rcat' }, 'Категории'),
      chips(groups, t => categoryName(t.id, t.short)),
      categories,
      h('label', { class: 'field', for: 'rapp' }, 'Приложения'),
      chips(apps, t => t.short),
      search, results,
      h('div', { class: 'muted' }, 'Время всех выбранных категорий и приложений считается общим. Категория учитывает все свои приложения — добавлять их отдельно не нужно.'),
    ];

  return [
    h('h2', {}, d._new ? 'Новое правило' : 'Правило: ' + d.name),
    h('div', { class: 'card' },
      h('label', { class: 'field', for: 'rname' }, 'Название'),
      h('input', { id: 'rname', type: 'text', value: d.name, maxlength: 60, placeholder: 'Например: YouTube детям', oninput: e => { d.name = e.target.value; } }),
      h('div', { class: 'row', style: null }, h('label', { class: 'switch' }, h('input', { type: 'checkbox', checked: d.enabled, onchange: e => { d.enabled = e.target.checked; } }), 'Правило включено')),
      h('label', { class: 'field', for: 'rgroup' }, 'Для каких устройств'),
      h('select', { id: 'rgroup', onchange: e => { d.group = e.target.value; } }, S.cfg.groups.map(g => h('option', { value: g.id, selected: g.id === d.group ? 'selected' : null }, `${g.name} (${g.hosts.length} устр.)`))),
      h('label', { class: 'field' }, 'Что считать'),
      segmented([['apps', 'Приложения и категории'], ['host', 'Весь трафик']], allTraffic ? 'host' : 'apps', v => setAllTraffic(v === 'host'), 'Что считать'),
      what,
      h('label', { class: 'field' }, 'Лимиты в день'),
      limitBlock('limit_min', 'Лимит времени', 'минут', { weekday: 120, weekend: 120 }, 1440, 5),
      limitBlock('limit_mb', 'Лимит трафика', 'МБ (1 ГБ = 1024 МБ)', { weekday: 2048, weekend: 2048 }, 1048576, 256),
      d.limit_min || d.limit_mb ? h('div', { class: 'muted' }, (throttle ? 'Замедление включается' : 'Доступ закрывается') + ', когда исчерпан любой из лимитов. Трафик считается вместе: загрузка и отдача.')
        : h('div', { class: 'muted' }, throttle ? 'Без лимитов устройства замедлены вне интервалов ниже, а без интервалов — постоянно.' : 'Без лимитов правило ограничивает только время суток (интервалы ниже).'),
      actionBlock,
      h('label', { class: 'field' }, throttle ? 'Когда без замедления' : 'Когда разрешено пользоваться'),
      d.windows.length ? null : h('div', { class: 'muted' }, !throttle ? 'Весь день (в пределах лимита).'
        : d.limit_min || d.limit_mb ? 'Весь день — пока не исчерпан лимит.' : 'Интервалов нет — устройства замедлены постоянно.'),
      windowsEditor(d.windows, { days: DAYS.map(x => x[0]), from: '07:00', to: '22:00' }),
      h('details', {}, h('summary', { class: 'muted' }, 'Дополнительно'),
        h('label', { class: 'field' }, 'Порог активной минуты, КБ (пусто — общий из настроек)'),
        h('input', { type: 'number', min: 1, step: 64, value: d.threshold_bytes ? Math.round(d.threshold_bytes / 1024) : '', oninput: e => { const v = parseInt(e.target.value, 10); d.threshold_bytes = v > 0 ? v * 1024 : 0; } })),
      S.draftErr ? h('div', { class: 'err' }, S.draftErr) : null,
      h('div', { class: 'actions' },
        h('button', { class: 'btn primary', onclick: saveDraft }, 'Сохранить'),
        h('button', { class: 'btn', onclick: () => { S.draft = null; render(); } }, 'Отмена'))),
  ];
}

async function runSearch(q, box) {
  const seq = ++searchSeq;
  if (!q) { box.hidden = true; box.replaceChildren(); return; }
  box.hidden = false;
  const cached = CAT.search.get(q.toLowerCase());
  if (!cached) box.replaceChildren(h('div', { class: 'muted', style: null }, 'Поиск…'));
  let items;
  try { items = cached || await searchApps(q); } catch (e) { box.replaceChildren(h('div', { class: 'err' }, e.message)); return; }
  if (seq !== searchSeq) return;
  const d = S.draft;
  if (!d) return;
  if (!items.length) { box.replaceChildren(h('div', { class: 'muted' }, 'Ничего не найдено')); return; }
  box.replaceChildren(...items.map(it => {
    const added = d.targets.some(t => t.kind === it.kind && t.id === it.id);
    const inCategory = it.group_id && d.targets.some(t => t.kind === 'group' && t.id === it.group_id);
    return h('button', {
      type: 'button', disabled: added || inCategory,
      title: inCategory ? 'Категория уже выбрана — приложение учитывается в ней' : null,
      onclick: () => {
        const t = { kind: it.kind, id: it.id, short: it.short };
        if (it.group_id) t.group = it.group_id;
        d.targets.push(t);
        render();
      },
    }, h('span', { class: 'grow' }, it.long || it.short),
    h('span', { class: 'muted' }, inCategory ? `в категории «${it.group}»` : (it.group || '')), added ? '✓' : '');
  }));
}

async function saveDraft() {
  const d = clone(S.draft);
  const isNew = d._new;
  delete d._new;
  delete d._appTargets;
  if (!d.threshold_bytes) delete d.threshold_bytes;
  if (!d.limit_min) delete d.limit_min;
  if (!d.limit_mb) delete d.limit_mb;
  if (d.action !== 'throttle') { delete d.action; delete d.throttle_kbps; } else if (!d.throttle_kbps.up) delete d.throttle_kbps.up;
  if (!d.windows.length) delete d.windows;
  const err = await saveConfig(c => {
    const i = c.rules.findIndex(x => x.id === d.id);
    if (i >= 0) c.rules[i] = d; else c.rules.push(d);
  }, isNew ? 'Правило создано' : 'Правило сохранено');
  if (err) { S.draftErr = err; render(); return; }
  S.draft = null;
  render();
}

// ---------- Groups ----------
const RANDOM_HINT = 'Случайный (частный) MAC: устройство может сменить его, и лимит перестанет действовать. Отключите «Частный адрес Wi-Fi» для домашней сети в настройках устройства.';

function viewGroups() {
  const out = [];
  if (!S.hosts) out.push(h('p', { class: 'muted' }, 'Загрузка устройств…'));
  for (const g of S.cfg.groups) out.push(groupCard(g));
  const name = h('input', { type: 'text', placeholder: 'Название новой группы', maxlength: 60 });
  out.push(h('div', { class: 'card' }, h('div', { class: 'row' }, h('div', { class: 'grow' }, name),
    h('button', {
      class: 'btn primary', onclick: async () => {
        const n = name.value.trim();
        if (!n) { name.focus(); return; }
        const err = await saveConfig(c => { c.groups.push({ id: newId('g'), name: n, hosts: [] }); }, 'Группа создана');
        if (err) toast(err, true);
      },
    }, '+ Группа'))));
  return out;
}

function groupCard(g) {
  const used = S.cfg.rules.filter(r => r.group === g.id);
  const save = (mutate, msg) => saveConfig(c => mutate(c.groups.find(x => x.id === g.id)), msg).then(err => { if (err) toast(err, true); });
  const members = g.hosts.map(mac => {
    const x = S.hostByMac[mac] || { mac };
    return h('div', { class: 'item' },
      h('span', { class: 'dot' + (x.active ? ' on' : '') }),
      h('div', { class: 'grow' }, h('div', {}, x.name || '(неизвестное устройство)'), h('div', { class: 'muted' }, mac + (x.ip ? ' · ' + x.ip : '') + (x.known === false ? ' · роутер его сейчас не видит' : '')),
        x.random_mac ? h('div', { class: 'warnline' }, '⚠ Случайный MAC') : null),
      h('button', { class: 'btn danger', onclick: () => save(gg => { gg.hosts = gg.hosts.filter(m => m !== mac); }, 'Устройство убрано из группы') }, 'Убрать'));
  });

  const filter = h('input', { type: 'search', placeholder: 'Фильтр: имя, IP или MAC' });
  const list = h('div', { class: 'picker' });
  const fill = () => {
    const q = filter.value.trim().toLowerCase();
    const cands = (S.hosts || []).filter(x => x.known && !g.hosts.includes(x.mac) &&
      (!q || (x.name || '').toLowerCase().includes(q) || x.mac.includes(q) || (x.ip || '').includes(q))).slice(0, 50);
    list.replaceChildren(...cands.map(x => h('div', { class: 'item' },
      h('span', { class: 'dot' + (x.active ? ' on' : '') }),
      h('div', { class: 'grow' }, h('div', {}, x.name || x.mac), h('div', { class: 'muted' }, x.mac + (x.ip ? ' · ' + x.ip : '') + (x.random_mac ? ' · случайный MAC' : ''))),
      h('button', { class: 'btn', onclick: () => save(gg => { if (!gg.hosts.includes(x.mac)) gg.hosts.push(x.mac); }, 'Устройство добавлено') }, 'Добавить'))));
    if (!cands.length) list.replaceChildren(h('div', { class: 'muted' }, 'Нет подходящих устройств'));
  };
  filter.addEventListener('input', fill);
  const picker = h('details', {}, h('summary', { class: 'btn' }, '+ Добавить устройство'), filter, list);
  picker.addEventListener('toggle', () => { if (picker.open) fill(); });

  const rename = h('input', { type: 'text', value: g.name, maxlength: 60 });
  return h('div', { class: 'card' },
    h('div', { class: 'row' }, h('div', { class: 'grow' }, rename),
      h('button', { class: 'btn', onclick: () => { const n = rename.value.trim(); if (n && n !== g.name) save(gg => { gg.name = n; }, 'Группа переименована'); } }, 'Переименовать')),
    h('div', { class: 'muted' }, used.length ? 'Правила: ' + used.map(r => r.name).join(', ') : 'Не используется в правилах'),
    g.hosts.length ? h('div', { class: 'picker' }, members) : h('p', { class: 'muted' }, 'В группе нет устройств.'),
    g.hosts.some(mac => (S.hostByMac[mac] || {}).random_mac) ? h('div', { class: 'banner hint' }, '⚠ ' + RANDOM_HINT) : null,
    picker,
    h('div', { class: 'actions' }, h('button', {
      class: 'btn danger', disabled: used.length > 0, title: used.length ? 'Группа используется в правилах' : null,
      onclick: () => { if (confirm(`Удалить группу «${g.name}»?`)) saveConfig(c => { c.groups = c.groups.filter(x => x.id !== g.id); }, 'Группа удалена').then(err => { if (err) toast(err, true); }); },
    }, 'Удалить группу')));
}

// ---------- History ----------
async function loadHistory() {
  try { S.history = await api('GET', '/api/history?days=' + S.histDays); } catch (e) { toast(e.message, true); }
  if (S.tab === 'history') render();
}

function viewHistory() {
  const rules = S.cfg.rules;
  if (!rules.length) return h('p', { class: 'muted' }, 'Правил нет.');
  if (!rules.some(r => r.id === S.histRule)) S.histRule = rules[0].id;
  const rule = rules.find(r => r.id === S.histRule);
  const traffic = S.histMetric === 'traffic';
  const controls = h('div', { class: 'row controls' },
    h('select', { onchange: e => { S.histRule = e.target.value; render(); } }, rules.map(r => h('option', { value: r.id, selected: r.id === S.histRule ? 'selected' : null }, r.name))),
    h('select', { onchange: e => { S.histDays = +e.target.value; loadHistory(); } }, [7, 30, 90].map(n => h('option', { value: n, selected: n === S.histDays ? 'selected' : null }, `${n} дней`))),
    segmented([['time', 'Время'], ['traffic', 'Трафик']], traffic ? 'traffic' : 'time', v => { S.histMetric = v; render(); }, 'Величина'));
  if (!S.history) return [controls, h('p', { class: 'muted' }, 'Загрузка…')];

  // the limit line follows the current settings; none when the rule has no such limit
  const lim = traffic ? rule.limit_mb : rule.limit_min;
  const scale = traffic ? MIB : 1;
  const fmt = traffic ? fmtBytes : fmtMin;
  const rows = S.history.days.map(d => ({ date: d.date, rd: d.rules[rule.id], partial: false }))
    .concat([{ date: S.history.today.date, rd: S.history.today.rules[rule.id], partial: true }])
    .map(x => ({ date: x.date, partial: x.partial,
      value: x.rd ? (traffic ? x.rd.bytes || 0 : x.rd.minutes) : 0,
      hosts: (x.rd && (traffic ? x.rd.host_bytes : x.rd.hosts)) || {},
      limit: lim ? (isWeekend(x.date) ? lim.weekend : lim.weekday) * scale : null }));
  const total = rows.filter(r => !r.partial).reduce((a, r) => a + r.value, 0);
  const closed = rows.filter(r => !r.partial).length;

  return [controls,
    h('div', { class: 'card' },
      h('div', { class: 'title' }, `${rule.name}: ${traffic ? 'трафик' : 'минут'} в день`),
      h('div', { class: 'muted' }, closed ? `В среднем ${fmt(total / closed)} в день за ${closed} дн.` : 'Завершённых дней пока нет — история пополняется в полночь.'),
      chart(rows, traffic ? BYTES_AXIS : MINUTES_AXIS),
      h('div', { class: 'legend' }, h('span', {}, h('span', { class: 'sq' }), traffic ? 'трафик' : 'минуты'), h('span', {}, h('span', { class: 'sq partial' }), 'сегодня (идёт)'),
        lim ? h('span', {}, h('span', { class: 'sw' }), 'лимит (по текущим настройкам)') : null)),
    h('div', { class: 'card' }, h('table', {},
      h('thead', {}, h('tr', {}, h('th', {}, 'День'), h('th', { class: 'num' }, traffic ? 'Трафик' : 'Минут'), h('th', {}, 'По устройствам'))),
      h('tbody', {}, rows.slice().reverse().map(r => h('tr', {},
        h('td', {}, fmtDate(r.date) + (r.partial ? ' (сегодня)' : '')),
        h('td', { class: 'num' }, fmt(r.value)),
        h('td', { class: 'muted' }, Object.entries(r.hosts).filter(([, m]) => m > 0).map(([mac, m]) => `${hostName(mac)}: ${fmt(m)}`).join(', ') || '—')))))),
  ];
}

// Axes of the history chart: nice top value, grid step and tick label.
const MINUTES_AXIS = {
  fmt: fmtMin, label: 'Минуты по дням',
  scale(maxV) { const top = Math.ceil(Math.max(60, maxV) / 60) * 60; return { top, step: top <= 240 ? 60 : top <= 600 ? 120 : 240, tick: v => v / 60 + ' ч' }; },
};
const BYTES_AXIS = {
  fmt: fmtBytes, label: 'Трафик по дням',
  scale(maxV) {
    // grid step: a round number of KB/MB/GB giving at most 5 lines; ticks then read 1 ГБ, 2 ГБ, …
    maxV = Math.max(MIB, maxV);
    let unit = 1;
    while (unit * 1024 <= maxV) unit *= 1024;
    const step = [0.1, 0.2, 0.5, 1, 2, 5, 10, 20, 50, 100, 200, 500].map(x => x * unit).find(x => maxV / x <= 5) || 1024 * unit;
    return { top: Math.ceil(maxV / step) * step, step, tick: fmtBytes };
  },
};

// chart draws one series of daily bars with a dashed per-day limit step and a hover tooltip.
function chart(rows, axis) {
  const W = Math.max(300, Math.min(760, document.getElementById('view').clientWidth - 30)), H = 200, padB = 22, padT = 8;
  const { top, step: stepH, tick } = axis.scale(Math.max(...rows.map(r => Math.max(r.value, r.limit || 0))));
  const padL = axis === BYTES_AXIS ? 58 : 34, plotW = W - padL - 4, plotH = H - padT - padB;
  const y = v => padT + plotH - v / top * plotH;
  const slot = plotW / rows.length, bw = Math.max(2, Math.min(28, slot - 2));
  const g = [];
  for (let v = 0; v <= top + 1e-9; v += stepH) {
    g.push(s('line', { class: 'gridline', x1: padL, x2: W - 4, y1: y(v), y2: y(v) }));
    g.push(s('text', { class: 'axis', x: padL - 6, y: y(v) + 4, 'text-anchor': 'end' }, tick(v)));
  }
  const wrap = h('div', { class: 'chart' });
  const tip = h('div', { class: 'tip', hidden: true });
  let limitPath = '';
  rows.forEach((r, i) => {
    const x = padL + i * slot + (slot - bw) / 2;
    const bh = Math.max(0, plotH - (y(r.value) - padT));
    const rad = Math.min(4, bw / 2, bh);
    // bar with rounded top, square base
    const d = bh > 0 ? `M${x},${y(0)} V${y(r.value) + rad} Q${x},${y(r.value)} ${x + rad},${y(r.value)} H${x + bw - rad} Q${x + bw},${y(r.value)} ${x + bw},${y(r.value) + rad} V${y(0)} Z` : '';
    const lx0 = padL + i * slot, lx1 = lx0 + slot;
    if (r.limit != null) limitPath += `${limitPath ? 'L' : 'M'}${lx0},${y(r.limit)} L${lx1},${y(r.limit)} `;
    const mark = s('path', { class: 'barmark' + (r.partial ? ' partial' : ''), d });
    const hit = s('rect', {
      class: 'hit', x: lx0, y: padT, width: slot, height: plotH,
      onmouseenter: () => {
        mark.classList.add('hover');
        tip.replaceChildren(h('div', {}, h('b', {}, fmtDate(r.date)), r.partial ? ' (идёт)' : ''), h('div', {}, axis.fmt(r.value) + (r.limit != null ? ` из ${axis.fmt(r.limit)}` : '')));
        tip.hidden = false;
        const box = wrap.getBoundingClientRect(), k = box.width / W;
        tip.style.left = Math.min(box.width - 150, Math.max(0, (lx0 + slot / 2) * k - 60)) + 'px';
        tip.style.top = Math.max(0, y(Math.max(r.value, r.limit || 0)) * k - 52) + 'px';
      },
      onmouseleave: () => { mark.classList.remove('hover'); tip.hidden = true; },
    });
    g.push(mark, hit);
    const every = Math.ceil(rows.length / Math.max(3, Math.floor(W / 70)));
    // today's label is always drawn; a regular one too close to it would overlap
    const nearToday = rows[rows.length - 1].partial && rows.length - 1 - i < Math.ceil(every / 2);
    if ((i % every === 0 && !nearToday) || r.partial) {
      g.push(s('text', { class: 'axis', x: lx0 + slot / 2, y: H - 6, 'text-anchor': 'middle' }, r.date.slice(8, 10) + '.' + r.date.slice(5, 7)));
    }
  });
  if (limitPath) g.push(s('path', { class: 'limit', d: limitPath }));
  const svg = s('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': axis.label + '; точные значения — в таблице ниже' }, g);
  wrap.append(svg, tip);
  return wrap;
}

// ---------- Traffic ----------
const TR_RANGES = [['3m', '3 мин'], ['1h', '1 час'], ['3h', '3 часа'], ['1d', '1 день']];
const TR_BY = [['app', 'Приложения'], ['group', 'Категории'], ['host', 'Устройства']];
const TR_SLOTS = 7; // categorical colors --c1..--c7; the tail folds into "Другие" (--c-other)
const TR = { by: 'app', mac: '', app: '', group: '', range: '3h', speed: false, data: null, err: '', loading: false, loadedAt: 0, slots: {} };

async function loadTraffic() {
  if (TR.loading) return;
  TR.loading = true;
  const q = new URLSearchParams({ by: TR.by, range: TR.range });
  if (TR.mac) q.set('mac', TR.mac);
  if (TR.app && TR.by !== 'group') q.set('app', TR.app);
  if (TR.group) q.set('group', TR.group);
  try {
    TR.data = await api('GET', '/api/traffic?' + q);
    TR.err = '';
    assignSlots(TR.data.series);
  } catch (e) { TR.err = e.message; } finally { TR.loading = false; TR.loadedAt = Date.now(); }
  if (S.tab === 'traffic') render();
}
// pickTrafficGroup narrows the chart to a category; a chosen application of another category is dropped.
function pickTrafficGroup(group) {
  const app = TR.data && (TR.data.apps || []).find(o => o.id === TR.app);
  setTraffic({ group, app: group && app && app.group !== group ? '' : TR.app });
}
function setTraffic(patch) { Object.assign(TR, patch, { allRows: false }); TR.data = null; render(); loadTraffic(); }

// assignSlots keeps a series' color while it stays on the chart; new series take the lowest free slot.
function assignSlots(series) {
  const keys = series.map(x => x.key).filter(k => k !== 'other');
  const kept = {};
  for (const k of keys) if (TR.slots[k] != null) kept[k] = TR.slots[k];
  const used = new Set(Object.values(kept));
  for (const k of keys) {
    if (kept[k] != null) continue;
    let i = 0;
    while (used.has(i)) i++;
    kept[k] = i; used.add(i);
  }
  TR.slots = kept;
}
function seriesColor(key) { return key === 'other' ? 'var(--c-other)' : `var(--c${(TR.slots[key] % TR_SLOTS) + 1})`; }

// fmtMB: a limit in MB as entered ("2 ГБ", "1536 МБ").
function fmtMB(mb) { return mb % 1024 === 0 ? `${mb / 1024} ГБ` : `${mb} МБ`; }

function fmtBytes(n) {
  const u = ['Б', 'КБ', 'МБ', 'ГБ', 'ТБ'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i && n < 10 ? n.toFixed(1) : Math.round(n)).toString().replace('.', ',') + ' ' + u[i];
}
function fmtRate(bytes, step) {
  let v = bytes * 8 / step;
  const u = ['бит/с', 'кбит/с', 'Мбит/с', 'Гбит/с'];
  let i = 0;
  while (v >= 1000 && i < u.length - 1) { v /= 1000; i++; }
  return (i && v < 10 ? v.toFixed(1) : Math.round(v)).toString().replace('.', ',') + ' ' + u[i];
}
function fmtClock(sec, withSec) {
  return new Date(sec * 1000).toLocaleTimeString('ru-RU', withSec ? { hour: '2-digit', minute: '2-digit', second: '2-digit' } : { hour: '2-digit', minute: '2-digit' });
}

function segmented(items, current, onpick, label) {
  return h('div', { class: 'seg', role: 'group', 'aria-label': label },
    items.map(([v, text]) => h('button', { type: 'button', 'aria-pressed': String(v === current), onclick: () => { if (v !== current) onpick(v); } }, text)));
}

function viewTraffic() {
  const d = TR.data;
  const opts = (list, cur, all) => {
    const items = (list || []).slice();
    if (cur && !items.some(o => o.id === cur)) items.unshift({ id: cur, name: cur });
    return [h('option', { value: '' }, all), items.map(o => h('option', { value: o.id, selected: o.id === cur ? 'selected' : null }, o.name))];
  };
  const filters = h('div', { class: 'controls' },
    h('div', { class: 'row' },
      segmented(TR_BY, TR.by, v => setTraffic({ by: v, app: v === 'group' ? '' : TR.app }), 'Разбивка'),
      segmented([[false, 'Трафик'], [true, 'Скорость']], TR.speed, v => { TR.speed = v; render(); }, 'Величина'),
      segmented(TR_RANGES, TR.range, v => setTraffic({ range: v }), 'Период')),
    h('div', { class: 'row', style: null },
      h('select', { 'aria-label': 'Устройство', onchange: e => setTraffic({ mac: e.target.value }) }, opts(d && d.hosts, TR.mac, 'Все устройства')),
      h('select', { 'aria-label': 'Категория', onchange: e => pickTrafficGroup(e.target.value) }, opts(d && d.groups, TR.group, 'Все категории')),
      h('select', { 'aria-label': 'Приложение', disabled: TR.by === 'group', title: TR.by === 'group' ? 'В разбивке по категориям приложение не выбирается' : null, onchange: e => setTraffic({ app: e.target.value }) },
        opts(d && d.apps && d.apps.filter(o => !TR.group || o.group === TR.group), TR.app, TR.group ? 'Все приложения категории' : 'Все приложения')),
      (TR.mac || TR.app || TR.group) ? h('button', { class: 'btn', onclick: () => setTraffic({ mac: '', app: '', group: '' }) }, 'Сбросить') : null));

  if (TR.err) return [filters, h('div', { class: 'banner bad' }, 'Трафик: ' + TR.err)];
  if (!d) return [filters, h('p', { class: 'muted' }, 'Загрузка…')];
  if (!d.series.length || !d.rows) return [filters, h('div', { class: 'card muted' }, 'За выбранный период трафика нет.')];

  const notes = [];
  if (d.truncated) notes.push('Пар «устройство + приложение» слишком много: показаны недавно активные.');
  if (d.failed) notes.push(`${d.failed} запрос(ов) к роутеру не удались — часть трафика не показана.`);
  return [filters,
    h('div', { class: 'card' },
      h('div', { class: 'row between' },
        h('div', {}, h('span', { class: 'big' }, fmtBytes(d.total)), h('span', { class: 'muted' }, ` за ${TR_RANGES.find(r => r[0] === d.range)[1]}`)),
        h('div', { class: 'muted' }, TR.loading ? 'обновление…' : 'обновлено ' + fmtClock(d.now, true))),
      trafficChart(d),
      trafficLegend(d),
      notes.length ? h('div', { class: 'muted' }, notes.join(' ')) : null),
    h('div', { class: 'card' }, trafficTable(d)),
    h('p', { class: 'muted' }, 'Учитывается входящий и исходящий трафик вместе. Последний столбец — текущий интервал, он ещё заполняется.'),
  ];
}

// trafficLegend names the chart layers (color, name, total); a click narrows the chart to the application
// or device.
function trafficLegend(d) {
  return h('div', { class: 'legend tlegend' }, d.series.map(x => {
    const id = x.key.split('/')[1];
    const go = x.key === 'other' ? null
      : d.by === 'group' ? () => setTraffic({ group: id, app: '', by: 'app' })
        : d.by === 'host' ? () => setTraffic({ mac: x.key, by: 'app' }) : () => setTraffic({ app: id, by: 'host' });
    const sq = h('span', { class: 'sq' });
    sq.style.background = seriesColor(x.key);
    const body = [sq, h('span', {}, x.name), h('span', { class: 'muted' }, ' ' + fmtBytes(x.total))];
    return go ? h('button', { type: 'button', class: 'linkbtn', onclick: go }, body) : h('span', {}, body);
  }));
}

// trafficTable is the table view: one row per (application or category, device) pair, largest first.
// The application and the device are links that narrow the chart.
const TR_ROWS = 30;
function trafficTable(d) {
  const rows = TR.allRows ? d.rows : d.rows.slice(0, TR_ROWS);
  const group = d.by === 'group';
  const link = (text, go) => go ? h('button', { type: 'button', class: 'linkbtn', onclick: go }, text) : text;
  return [h('table', { class: 'pairs' },
    h('thead', {}, h('tr', {},
      h('th', {}, group ? 'Категория' : 'Приложение'), h('th', {}, 'Устройство'),
      h('th', { class: 'num' }, 'Трафик'), h('th', { class: 'num' }, 'Доля'))),
    h('tbody', {}, rows.map(r => {
      const sq = h('span', { class: 'sq' });
      sq.style.background = seriesColor(r.series);
      const id = r.key.split('/')[1];
      const appGo = group ? () => setTraffic({ group: id, app: '', by: 'app' })
        : TR.app === id ? null : () => setTraffic({ app: id, by: 'host' });
      const hostGo = TR.mac === r.mac ? null : () => setTraffic({ mac: r.mac, by: group ? 'group' : 'app' });
      return h('tr', {},
        h('td', {}, h('div', { class: 'cellname' }, sq, h('span', {}, link(r.name, appGo), r.sub ? h('span', { class: 'muted sub' }, ' · ' + r.sub) : null))),
        h('td', {}, link(r.host_name, hostGo), r.host_name !== r.mac ? h('div', { class: 'muted' }, r.mac) : null),
        h('td', { class: 'num' }, fmtBytes(r.total)),
        h('td', { class: 'num muted' }, d.total ? (r.total / d.total < 0.01 ? '<1%' : Math.round(r.total / d.total * 100) + '%') : '—'));
    }))),
  d.rows.length > TR_ROWS ? h('div', { class: 'actions' }, h('button', { class: 'btn', onclick: () => { TR.allRows = !TR.allRows; render(); } },
    TR.allRows ? 'Свернуть' : `Показать все (${d.rows.length})`)) : null,
  h('div', { class: 'muted' }, group ? 'Нажмите на категорию, чтобы увидеть её приложения, или на устройство — его трафик по категориям.' : 'Нажмите на приложение или устройство, чтобы показать только его.')];
}

// trafficChart draws stacked bars per bin (largest series at the base) with a per-bin hover tooltip.
function trafficChart(d) {
  const n = d.series[0].values.length, step = d.step;
  const W = Math.max(300, Math.min(760, document.getElementById('view').clientWidth - 30)), H = 220, padL = 62, padB = 22, padT = 8;
  const plotW = W - padL - 4, plotH = H - padT - padB;
  const val = b => TR.speed ? b * 8 / step : b;
  const fmt = b => TR.speed ? fmtRate(b, step) : fmtBytes(b);
  const stacks = Array.from({ length: n }, (_, i) => d.series.reduce((a, x) => a + x.values[i], 0));
  const maxB = Math.max(1, ...stacks);
  // nice top: 1, 2 or 5 times a power of the unit base, in bytes
  const base = TR.speed ? 1000 : 1024;
  let top = 1;
  const vmax = val(maxB);
  while (top * base <= vmax) top *= base;
  const cand = [];
  for (let p = 1; p < base; p *= 10) cand.push(p, 2 * p, 2.5 * p, 5 * p);
  cand.push(base);
  const nice = cand.map(k => k * top).find(t => t >= vmax) || base * top;
  const y = v => padT + plotH - v / nice * plotH;
  const g = [];
  for (let k = 0; k <= 4; k++) {
    const v = nice * k / 4;
    g.push(s('line', { class: 'gridline', x1: padL, x2: W - 4, y1: y(v), y2: y(v) }));
    g.push(s('text', { class: 'axis', x: padL - 6, y: y(v) + 4, 'text-anchor': 'end' }, k ? (TR.speed ? fmtRate(v * step / 8, step) : fmtBytes(v)) : '0'));
  }
  const slot = plotW / n, bw = Math.max(2, slot - 2);
  const wrap = h('div', { class: 'chart' });
  const tip = h('div', { class: 'tip', hidden: true });
  const every = Math.ceil(n / Math.max(3, Math.floor(plotW / 64)));
  for (let i = 0; i < n; i++) {
    const x0 = padL + i * slot, x = x0 + (slot - bw) / 2, partial = i === n - 1;
    const segs = [];
    let acc = 0;
    d.series.forEach(ser => {
      const v = ser.values[i];
      if (v <= 0) return;
      const y1 = y(val(acc)), y2 = y(val(acc + v));
      acc += v;
      segs.push({ ser, v, y1, y2 });
    });
    segs.forEach((sg, j) => {
      const hgt = Math.max(1, sg.y1 - sg.y2);
      const rad = j === segs.length - 1 ? Math.min(4, bw / 2, hgt) : 0; // rounded data-end, square base
      const yt = sg.y1 - hgt;
      const path = `M${x},${sg.y1} V${yt + rad} Q${x},${yt} ${x + rad},${yt} H${x + bw - rad} Q${x + bw},${yt} ${x + bw},${yt + rad} V${sg.y1} Z`;
      const p = s('path', { class: 'seg-mark' + (partial ? ' partial' : ''), d: path });
      p.style.fill = seriesColor(sg.ser.key);
      g.push(p);
    });
    const t0 = d.start + i * step;
    g.push(s('rect', {
      class: 'hit', x: x0, y: padT, width: slot, height: plotH,
      onmouseenter: () => {
        const rows = segs.slice().reverse().map(sg => {
          const sq = h('span', { class: 'sq' });
          sq.style.background = seriesColor(sg.ser.key);
          return h('div', { class: 'tiprow' }, sq, h('span', { class: 'grow' }, sg.ser.name), h('b', {}, fmt(sg.v)));
        });
        tip.replaceChildren(
          h('div', {}, h('b', {}, `${fmtClock(t0, step < 60)}–${fmtClock(t0 + step, step < 60)}`), partial ? ' (идёт)' : ''),
          h('div', { class: 'muted' }, rows.length ? 'Всего ' + fmt(stacks[i]) : 'Трафика нет'), ...rows);
        tip.hidden = false;
        // beside the bar, on the side with room for the tooltip's real width
        const box = wrap.getBoundingClientRect(), k = box.width / W, cx = (x0 + slot / 2) * k, tw = tip.offsetWidth;
        const left = cx + 12 + tw <= box.width ? cx + 12 : cx - 12 - tw;
        tip.style.left = Math.max(0, Math.min(box.width - tw, left)) + 'px';
        tip.style.top = padT * k + 'px';
      },
      onmouseleave: () => { tip.hidden = true; },
    }));
    // counted from the right: the newest bin (now) is always labelled
    if ((n - 1 - i) % every === 0) g.push(s('text', { class: 'axis', x: x0 + slot / 2, y: H - 6, 'text-anchor': 'middle' }, fmtClock(t0, step < 60)));
  }
  const svg = s('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': 'Трафик по интервалам; итоги — в таблице ниже' }, g);
  wrap.append(svg, tip);
  return wrap;
}

// ---------- Settings: home-network address (config "lan_listen") ----------
function splitAddr(a) { const i = a.lastIndexOf(':'); return [a.slice(0, i), a.slice(i + 1)]; }

function lanCard() {
  const c = S.cfg, lan = (S.status && S.status.lan) || {}, addrs = S.lanAddrs || [];
  const cur = c.lan_listen || 'auto';
  const explicit = cur !== 'auto' && cur !== 'off';
  const [curIP, curPort] = explicit ? splitAddr(cur) : ['auto', '8091'];
  const home = addrs.find(a => a.interface === 'br0');
  const d = { on: cur !== 'off', ip: curIP, port: curPort };
  const err = h('div', { class: 'err' });

  let state;
  if (cur === 'off') state = h('div', { class: 'muted' }, 'Выключено: страница открывается только по адресу KeenDNS.');
  else if (lan.addr && !lan.error) state = h('div', { class: 'row' }, h('span', { class: 'chip status good' }, 'работает'), h('a', { href: `http://${lan.addr}/` }, `http://${lan.addr}`));
  else state = h('div', { class: 'row' }, h('span', { class: 'chip status bad' }, 'не работает'), h('span', { class: 'muted' }, lan.error || 'адрес не занят'));

  const port = h('input', { type: 'number', min: 1, max: 65535, value: d.ip === 'auto' ? 8091 : d.port, disabled: d.ip === 'auto', oninput: e => { d.port = e.target.value.trim(); } });
  const autoLabel = `Автоматически${home ? ` — ${home.ip} (br0, домашняя сеть)` : ' (br0, домашняя сеть)'}`;
  const choices = [{ value: 'auto', label: autoLabel }, ...addrs.map(a => ({ value: a.ip, label: `${a.ip} (${a.interface})` }))];
  if (explicit && !addrs.some(a => a.ip === curIP)) choices.push({ value: curIP, label: `${curIP} (?)` });
  const ipField = h('select', {
    onchange: e => {
      d.ip = e.target.value;
      port.disabled = d.ip === 'auto';
      if (d.ip === 'auto') { port.value = 8091; } else { port.value = d.port; }
    },
  }, choices.map(o => h('option', { value: o.value, selected: o.value === d.ip ? 'selected' : null }, o.label)));

  const save = async () => {
    const next = !d.on ? 'off' : d.ip === 'auto' ? 'auto' : `${d.ip}:${d.port}`;
    if (d.on && d.ip !== 'auto' && (!/^\d+$/.test(d.port) || +d.port < 1 || +d.port > 65535)) { err.textContent = 'Укажите порт от 1 до 65535'; return; }
    if (next === cur && !lan.error) { err.textContent = ''; toast('Без изменений'); return; }
    const here = lan.addr && location.host === lan.addr;
    if (here && next !== cur && !confirm(`Страница открыта по адресу ${lan.addr}. После сохранения он может перестать работать. Продолжить?`)) return;
    err.textContent = await saveConfig(cc => { cc.lan_listen = next; }, next === 'off' ? 'Доступ по IP выключен' : 'Доступ из домашней сети сохранён');
    const target = next === 'off' ? '' : next === 'auto' ? (home ? `${home.ip}:8091` : '') : next;
    if (!err.textContent && here && target && target !== lan.addr) location.href = `http://${target}/#settings`;
  };

  return h('div', { class: 'card' },
    h('div', { class: 'title' }, 'Доступ из домашней сети'),
    h('div', { class: 'muted' }, 'Страница по IP роутера, без KeenDNS: http://<адрес>:<порт>. Вход — та же форма. Соединение без шифрования, установка как приложения по такому адресу недоступна.'),
    h('div', { class: 'lan-state' }, state),
    h('div', { class: 'row' }, h('label', { class: 'switch' }, h('input', { type: 'checkbox', checked: d.on, onchange: e => { d.on = e.target.checked; } }), 'Открывать по IP роутера')),
    h('label', { class: 'field' }, 'Адрес роутера'),
    ipField,
    h('label', { class: 'field' }, 'Порт'),
    port,
    err,
    h('div', { class: 'actions' }, h('button', { class: 'btn primary', onclick: save }, 'Сохранить')));
}

// ---------- Settings: IntelliQoS priorities on a schedule (config "qos") ----------
function qosText(q) { return `${qosPrio(q.priority)} · ${windowsText(q.windows)}`; }

function qosCard() {
  const list = S.cfg.qos || [];
  const d = S.qosDraft;
  const used = new Set(list.map(q => q.category));
  // fromEditor: the save of the open editor (its errors are shown there and it closes on success); a switch or
  // a removal leaves the editor of another entry as it is.
  const save = async (mutate, msg, fromEditor) => {
    const err = await saveConfig(cc => { cc.qos = cc.qos || []; mutate(cc.qos); if (!cc.qos.length) delete cc.qos; }, msg);
    if (err && fromEditor && S.qosDraft) { S.qosDraft.err = err; render(); return; }
    if (err) toast(err, true); // render() puts a switch back to the saved state
    else if (fromEditor) S.qosDraft = null;
    render();
  };
  let editor = null;
  if (d) {
    const cats = Object.keys(QOS_CAT).filter(c => c === d.category || !used.has(c) || c === d.was);
    editor = h('div', { class: 'qos-edit' },
      h('label', { class: 'field' }, 'Группа приложений'),
      h('select', { onchange: e => { d.category = e.target.value; render(); } }, cats.map(c => h('option', { value: c, selected: c === d.category ? 'selected' : null }, QOS_CAT[c][0]))),
      h('label', { class: 'field' }, 'Приоритет в эти часы'),
      h('select', { onchange: e => { d.priority = +e.target.value; render(); } }, [1, 2, 3, 4, 5, 6, 7].map(p => h('option', { value: p, selected: p === d.priority ? 'selected' : null }, qosPrio(p)))),
      ...list.filter(x => x.category !== d.was && x.category !== d.category && x.priority === d.priority).map(x => h('div', { class: 'muted' },
        `У группы «${(QOS_CAT[x.category] || [x.category])[0]}» тот же приоритет: если интервалы совпадут, группы встанут на соседние места.`)),
      h('div', { class: 'muted' }, `По умолчанию у группы — ${qosPrio(QOS_CAT[d.category][1])}. Приоритеты — это порядок групп: группа встаёт на это место, остальные сдвигаются, сохраняя свой порядок. Вне интервалов действует порядок, заданный в веб-интерфейсе роутера.`),
      h('label', { class: 'field' }, 'Когда'),
      windowsEditor(d.windows, { days: ['mon', 'tue', 'wed', 'thu', 'fri'], from: '09:00', to: '18:00' }),
      d.err ? h('div', { class: 'err' }, d.err) : null,
      h('div', { class: 'actions' },
        h('button', {
          class: 'btn primary', onclick: () => {
            const e = { category: d.category, priority: d.priority, enabled: d.enabled, windows: d.windows };
            save(q => { const i = q.findIndex(x => x.category === d.was); if (i >= 0) q[i] = e; else q.push(e); }, 'Приоритет сохранён', true);
          },
        }, 'Сохранить'),
        h('button', { class: 'btn', onclick: () => { S.qosDraft = null; render(); } }, 'Отмена')));
  }
  const free = Object.keys(QOS_CAT).filter(c => !used.has(c));
  return h('div', { class: 'card' },
    h('div', { class: 'title' }, 'Приоритеты по расписанию'),
    h('div', { class: 'muted' }, 'IntelliQoS роутера: в заданные часы группа приложений получает другой приоритет — для всей сети. '
      + 'Скорость не ограничивается: при загруженном канале группы с низким приоритетом обслуживаются последними. Нужна включённая «Приоритизация приложений» на странице IntelliQoS роутера.'),
    list.length ? h('ul', { class: 'hosts' }, list.map(q => h('li', {},
      h('span', { class: 'grow' }, h('div', {}, (QOS_CAT[q.category] || [q.category])[0]), h('div', { class: 'muted' }, qosText(q))),
      h('span', { class: 'row' },
        h('label', { class: 'switch' }, h('input', {
          type: 'checkbox', checked: q.enabled, 'aria-label': 'включено',
          onchange: e => save(x => { x.find(y => y.category === q.category).enabled = e.target.checked; }, e.target.checked ? 'Расписание включено' : 'Расписание выключено'),
        })),
        h('button', { class: 'btn', onclick: () => { S.qosDraft = Object.assign(clone(q), { was: q.category, err: '' }); render(); } }, 'Изменить'),
        h('button', {
          class: 'btn danger', onclick: () => { if (confirm(`Убрать расписание для «${(QOS_CAT[q.category] || [q.category])[0]}»?`)) save(x => { x.splice(x.findIndex(y => y.category === q.category), 1); }, 'Расписание удалено'); },
        }, 'Удалить'))))) : null,
    editor || (free.length ? h('div', { class: 'actions' }, h('button', {
      class: 'btn', onclick: () => {
        const cat = free.includes('streaming') ? 'streaming' : free[0];
        S.qosDraft = { category: cat, priority: 7, enabled: true, windows: [{ days: ['mon', 'tue', 'wed', 'thu', 'fri'], from: '09:00', to: '18:00' }], was: null, err: '' };
        render();
      },
    }, '+ Расписание приоритета')) : null));
}

// ---------- Settings ----------
function viewSettings() {
  const st = S.status, c = S.cfg, dg = S.diag || {};
  const draft = { poll: c.poll_interval_sec, thr: Math.round(c.active_threshold_bytes / 1024), rec: c.ntce_autorecover };
  let err = h('div', { class: 'err' });
  const kv = (pairs) => h('dl', { class: 'kv' }, pairs.filter(p => p[1] != null && p[1] !== '').map(([k, v]) => [h('dt', {}, k), h('dd', {}, v)]));
  const kb = n => n ? (n / 1024).toFixed(1) + ' МБ' : null;
  return [
    ...banners(),
    h('div', { class: 'card' },
      h('div', { class: 'row between' }, h('div', { class: 'grow' }, h('div', { class: 'title' }, 'Пауза'), h('div', { class: 'muted' }, 'Снять все блокировки, продолжая считать время.')),
        h('label', { class: 'switch' }, h('input', { type: 'checkbox', checked: st.paused, onchange: e => action('/api/pause', { paused: e.target.checked }, e.target.checked ? 'Пауза включена' : 'Блокировки снова действуют') }), 'пауза'))),
    h('div', { class: 'card' },
      h('div', { class: 'title' }, 'Учёт'),
      h('label', { class: 'field' }, 'Опрашивать роутер'),
      h('select', { onchange: e => { draft.poll = +e.target.value; } }, [60, 120, 300, 600].map(v => h('option', { value: v, selected: v === c.poll_interval_sec ? 'selected' : null }, `раз в ${v / 60} мин`))),
      h('div', { class: 'muted' }, 'Чаще — точнее момент блокировки, но больше нагрузка на роутер.'),
      h('label', { class: 'field' }, 'Минута считается активной от, КБ'),
      h('input', { type: 'number', min: 1, step: 64, value: draft.thr, oninput: e => { draft.thr = parseInt(e.target.value, 10) || 0; } }),
      h('div', { class: 'muted' }, 'Фоновые запросы приложения меньше порога не тратят лимит. По умолчанию 512 КБ.'),
      h('div', { class: 'row' }, h('label', { class: 'switch' }, h('input', { type: 'checkbox', checked: c.ntce_autorecover, onchange: e => { draft.rec = e.target.checked; } }),
        'Включать службу классификации трафика, если роутер её выключил (не чаще раза в час)')),
      err,
      h('div', { class: 'actions' }, h('button', {
        class: 'btn primary', onclick: async () => {
          const e2 = await saveConfig(cc => { cc.poll_interval_sec = draft.poll; cc.active_threshold_bytes = draft.thr * 1024; cc.ntce_autorecover = draft.rec; }, 'Настройки сохранены');
          err.textContent = e2;
        },
      }, 'Сохранить'))),
    lanCard(),
    qosCard(),
    h('div', { class: 'card' },
      h('div', { class: 'title' }, 'Диагностика'),
      kv([
        ['Версия', st.version], ['Режим', st.mode === 'run' ? 'блокировка (run)' : 'наблюдение (dry-run)'],
        ['Запущен', fmtTime(st.started_at)], ['Последний опрос', fmtTime(st.last_poll)], ['Опросов', String(st.polls)],
        ['Аптайм роутера', fmtUptime(st.router_uptime)], ['Часы', st.clock_synced ? 'синхронизированы' : 'НЕ синхронизированы'],
        ['Служба NTCE', st.ntce.service_enabled ? `работает, устройств в базе: ${st.ntce.database_hosts}` : 'ВЫКЛЮЧЕНА'],
        ['Память сервиса', kb(dg.rss_kb)], ['Свободно на роутере', dg.mem_available_kb ? `${kb(dg.mem_available_kb)} из ${kb(dg.mem_total_kb)}` : null],
        ['Ошибка опроса', st.last_error], ['Ошибка блокировки', st.enforce_error],
      ]),
      (st.pending_commands || []).length ? [h('div', { class: 'field' }, 'Команды, которые выполнились бы в режиме run:'), h('pre', { class: 'muted' }, st.pending_commands.join('\n'))] : null),
    h('div', { class: 'card' },
      h('div', { class: 'row between' },
        h('div', { class: 'grow' }, h('div', { class: 'title' }, 'Сеанс'), h('div', { class: 'muted' }, S.login ? `Вы вошли как ${S.login}.` : 'Вход выполнен.')),
        h('button', { class: 'btn', onclick: logout }, 'Выйти'))),
    h('div', { class: 'card' },
      h('div', { class: 'title' }, 'Отключение'),
      h('div', { class: 'muted' }, 'Снимает все блокировки и удаляет профили appquota с роутера, возвращает прежние лимиты скорости устройств и приоритеты приложений. Собственные профили фильтра не меняются. Сервис перестанет блокировать до переустановки.'),
      h('div', { class: 'actions' }, h('button', {
        class: 'btn danger solid', disabled: st.uninstalled, onclick: () => {
          if (confirm('Снять все блокировки и отключить сервис? Вернуть можно только переустановкой.')) action('/api/uninstall', {}, 'Сервис отключён, профили удалены');
        },
      }, 'Отключить и удалить профили'))),
  ];
}

// ---------- sign-in ----------
function signedOut() { return document.body.classList.contains('signin'); }

function showLogin(msg) {
  if (signedOut()) return;
  document.body.classList.add('signin');
  document.getElementById('login').hidden = false;
  document.getElementById('login-err').textContent = S.started && msg ? msg : '';
  const pass = document.getElementById('login-pass');
  pass.value = '';
  const user = document.getElementById('login-user');
  (user.value ? pass : user).focus();
}

function hideLogin() {
  document.body.classList.remove('signin');
  document.getElementById('login').hidden = true;
  document.getElementById('login-pass').value = '';
}

document.getElementById('login-form').addEventListener('submit', async e => {
  e.preventDefault();
  const user = document.getElementById('login-user'), pass = document.getElementById('login-pass');
  const err = document.getElementById('login-err'), btn = document.getElementById('login-submit');
  if (!user.value.trim() || !pass.value) { err.textContent = 'Введите имя пользователя и пароль'; (user.value.trim() ? pass : user).focus(); return; }
  btn.disabled = true;
  err.textContent = '';
  try {
    const r = await api('POST', '/api/login', { login: user.value.trim(), password: pass.value });
    S.login = r.login;
    hideLogin();
    start();
  } catch (x) {
    err.textContent = x.message;
    pass.select();
  } finally { btn.disabled = false; }
});

document.getElementById('login-eye').addEventListener('click', e => {
  const b = e.currentTarget, pass = document.getElementById('login-pass'), show = pass.type === 'password';
  pass.type = show ? 'text' : 'password';
  b.setAttribute('aria-pressed', String(show));
  b.setAttribute('aria-label', show ? 'Скрыть пароль' : 'Показать пароль');
  pass.focus();
});

async function logout() {
  try { await api('POST', '/api/logout', {}); } catch (e) { /* the session is gone either way */ }
  S.login = '';
  showLogin();
}

// ---------- start ----------
document.getElementById('tabs').addEventListener('click', e => { const t = e.target.closest('button'); if (t) setTab(t.dataset.tab); });
window.addEventListener('hashchange', () => { const t = location.hash.slice(1); if (t && t !== S.tab) setTab(t); });

async function start() {
  try {
    const [, , sess] = await Promise.all([loadStatus(), loadConfig(), api('GET', '/api/session')]);
    S.login = sess.login;
  } catch (e) {
    if (e.status === 401) return; // the sign-in form is shown; start() runs again after login
    document.getElementById('view').replaceChildren(h('div', { class: 'banner bad' }, 'Сервис не отвечает: ' + e.message));
    setTimeout(start, 10000);
    return;
  }
  const t = location.hash.slice(1);
  setTab(['today', 'rules', 'groups', 'history', 'traffic', 'settings'].includes(t) ? t : S.tab);
  if (S.started) return;
  S.started = true;
  setInterval(() => {
    if (document.hidden || signedOut() || S.tab !== 'today') return;
    loadStatus().then(render).catch(e => { if (e.status !== 401) toast(e.message, true); });
  }, 30000);
  // traffic: the 3-minute view moves every few seconds, the others once a minute
  setInterval(() => {
    if (document.hidden || signedOut() || S.tab !== 'traffic') return;
    if (Date.now() - TR.loadedAt >= (TR.range === '3m' ? 15000 : 60000)) loadTraffic();
  }, 5000);
  // an installed app is resumed rather than reopened: refresh right away instead of waiting for the timer
  document.addEventListener('visibilitychange', () => {
    if (document.hidden || signedOut()) return;
    if (S.tab === 'traffic') { loadTraffic(); return; }
    if (S.tab !== 'today') return;
    loadStatus().then(render).catch(e => { if (e.status !== 401) toast(e.message, true); });
  });
}
start();
if ('serviceWorker' in navigator) navigator.serviceWorker.register('sw.js').catch(() => { /* http or private mode: works as a plain page */ });
