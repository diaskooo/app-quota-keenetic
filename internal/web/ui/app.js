'use strict';
// appquota UI: vanilla JS, no build step. Every text from the router (device names) goes through text nodes.

const S = {
  tab: 'today', status: null, cfg: null, rev: '', hosts: null, hostByMac: {},
  draft: null, draftErr: '', qosDraft: null, sform: null, history: null, histRule: '', histDays: 30, histMetric: 'time', journal: null, jrFilter: '', diag: null, busy: false,
  login: '', started: false,
};
const DAYS = [['mon', 'Пн'], ['tue', 'Вт'], ['wed', 'Ср'], ['thu', 'Чт'], ['fri', 'Пт'], ['sat', 'Сб'], ['sun', 'Вс']];
const REASON = { limit: 'Время исчерпано', traffic: 'Трафик исчерпан', window: 'Вне разрешённого времени', manual: 'Заблокировано вручную', always: 'Постоянно', schedule: 'По часам' };
const MIB = 1048576;
// device speed presets of a throttle rule, kbit/s (the router accepts 64…100000)
const RATES = [128, 256, 512, 1024, 2048, 3072, 5120, 10240, 20480, 51200];

// IntelliQoS groupsets (names as in the router's web interface) and priorities: 1 is served first.
const QOS_CAT = {
  calling: ['Конференц-связь и телефония', 1], gaming: ['Игры', 2], streaming: ['Потоковое видео и аудио', 3],
  work: ['Удалённая работа и обучение', 4], surfing: ['Интернет-серфинг', 5], other: ['Другие', 6], filetransfering: ['Обмен файлами', 7],
};
const QOS_PRIO = ['', 'наивысший', 'критичный', 'высокий', 'выше среднего', 'средний', 'обычный', 'низкий'];
function qosPrio(p) { return `${p} — ${tx(QOS_PRIO[p])}`; }

// fmtKbps: 512 → "512 Кбит/с", 1024 → "1 Мбит/с", 1536 → "1,5 Мбит/с".
function fmtKbps(kbps) {
  if (kbps < 1024) return tx('{0} Кбит/с', kbps);
  return tx('{0} Мбит/с', dec(Math.round(kbps / 1024 * 10) / 10));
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

// ---------- panel controls ----------
let uid = 0;
// field: the panel's outlined control with the label on its border; hint is a muted line below it.
function field(label, control, hint, cls) {
  if (!control.id) control.id = 'f' + (++uid);
  return h('div', { class: 'ofield' + (cls ? ' ' + cls : '') }, control, h('label', { for: control.id }, label),
    hint ? h('div', { class: 'hint' }, hint) : null);
}
// check: a 16px checkbox (or radio, when attrs.type is 'radio') with its label.
function check(label, attrs) {
  return h('label', { class: 'check' }, h('input', Object.assign({ type: 'checkbox' }, attrs)), h('span', {}, label));
}
// help: the «?» next to a title; the text shows as a tooltip and is read by screen readers.
function help(text) {
  return h('span', { class: 'help', title: text, role: 'img', 'aria-label': text, tabindex: '0' },
    s('svg', { viewBox: '0 0 16 16', 'aria-hidden': 'true' }, s('circle', { cx: 8, cy: 8, r: 7.2 }),
      s('path', { d: 'M6.2 6.2a1.9 1.9 0 1 1 2.6 1.7c-.5.2-.8.6-.8 1.1v.4' }), s('circle', { cx: 8, cy: 11.6, r: .3 })));
}
const ICON = {
  close: () => s('svg', { viewBox: '0 0 20 20', 'aria-hidden': 'true' }, s('path', { d: 'M4 4l12 12M16 4L4 16' })),
  pencil: () => s('svg', { viewBox: '0 0 16 16', 'aria-hidden': 'true' }, s('path', { d: 'M10.5 2.5l3 3-8 8H2.5v-3zM9 4l3 3' })),
  trash: () => s('svg', { viewBox: '0 0 16 16', 'aria-hidden': 'true' }, s('path', { d: 'M2.5 4h11M6 4V2.5h4V4M4 4l.7 9.5h6.6L12 4M6.8 6.5v4.5M9.2 6.5v4.5' })),
  plus: () => s('svg', { viewBox: '0 0 16 16', 'aria-hidden': 'true' }, s('path', { d: 'M8 2.5v11M2.5 8h11' })),
};

// openModal: the panel's edit dialog. body() builds the content and is called again by refresh() — render()
// refreshes the open dialog too, so it follows state changes the way the page does; foot() builds the action
// buttons. Escape, ×, closeModal() and changing the tab close it; opts.onclose runs once. opts.compact: a short
// dialog (a name to enter) is sized by its content instead of the full height. One dialog at a time.
let MODAL = null;
function closeModal() { if (MODAL) MODAL.close(); }
function openModal(title, body, foot, opts) {
  const { onclose, compact } = opts || {};
  closeModal();
  const content = h('div', { class: 'modal-body' });
  const actions = h('div', { class: 'modal-foot' });
  const dlg = h('dialog', { class: 'modal' + (compact ? ' compact' : ''), 'aria-label': title, tabindex: '-1' },
    h('div', { class: 'modal-head' }, h('h1', {}, title),
      h('button', { class: 'modal-x', type: 'button', 'aria-label': tx('Закрыть'), onclick: () => m.close() }, ICON.close())),
    content, actions);
  // the 'close' event is queued (and late in a background tab): closing from code cleans up right away,
  // the event covers Escape
  let closed = false;
  const finish = () => {
    if (closed) return;
    closed = true;
    const t = document.getElementById('toast');
    if (dlg.contains(t)) document.body.append(t); // toast() moved it into the dialog
    dlg.remove();
    if (MODAL === m) MODAL = null;
    if (onclose) onclose();
  };
  const m = {
    refresh() {
      const top = content.scrollTop;
      content.replaceChildren(...[body()].flat(Infinity).filter(Boolean));
      const f = foot ? [foot()].flat(Infinity).filter(Boolean) : [];
      actions.replaceChildren(...f);
      actions.hidden = !f.length;
      content.scrollTop = top;
    },
    close() { dlg.close(); finish(); },
  };
  dlg.addEventListener('close', finish);
  MODAL = m;
  document.body.append(dlg);
  m.refresh();
  dlg.showModal();
  dlg.focus(); // the dialog itself, not the ×: no focus ring at open, no keyboard popping up on phones
  return m;
}

class ApiError extends Error { constructor(msg, status) { super(msg); this.status = status; } }

async function api(method, path, body) {
  const opt = { method, headers: { 'X-AQ-Request': '1' }, cache: 'no-store' };
  if (body !== undefined) { opt.headers['Content-Type'] = 'application/json'; opt.body = JSON.stringify(body); }
  let res;
  try { res = await fetch(path, opt); } catch (e) { throw new ApiError(tx('Нет связи с роутером'), 0); }
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch (e) { /* not JSON */ }
  if (res.status === 401 && path !== '/api/login') showLogin(tx('Сеанс завершён — войдите снова'));
  if (!res.ok) throw new ApiError((data && tsrv(data.error)) || tx('Ошибка {0}', res.status), res.status);
  return data;
}

let toastTimer;
function toast(msg, bad) {
  const t = document.getElementById('toast');
  // an open dialog sits in the top layer above the page: the toast goes inside it to stay visible
  const host = document.querySelector('dialog.modal[open]') || document.body;
  if (t.parentNode !== host) host.append(t);
  t.textContent = msg;
  t.className = 'show' + (bad ? ' bad' : '');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.className = ''; }, bad ? 6000 : 2500);
}

function fmtMin(m) {
  m = Math.max(0, Math.round(m));
  if (m < 60) return tx('{0} мин', m);
  const hh = Math.floor(m / 60), mm = m % 60;
  return mm ? tx('{0} ч {1} мин', hh, mm) : tx('{0} ч', hh);
}
function fmtTime(iso) {
  const d = new Date(iso);
  if (!iso || d.getFullYear() < 2000) return '—';
  return d.toLocaleString(locale(), { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit' });
}
// fmtClock: unix seconds as "15:30"
function fmtClock(sec) { return new Date(sec * 1000).toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' }); }
// fmtWhen: "07:00", or "пн 23:00" when it is more than a day away.
function fmtWhen(sec) {
  const clock = fmtClock(sec);
  return sec * 1000 - Date.now() < 864e5 ? clock : new Date(sec * 1000).toLocaleDateString(locale(), { weekday: 'short' }) + ' ' + clock;
}
function fmtDate(date) {
  const d = new Date(date + 'T12:00:00');
  return d.toLocaleDateString(locale(), { weekday: 'short', day: 'numeric', month: 'short' });
}
function fmtUptime(sec) {
  const d = Math.floor(sec / 86400), hh = Math.floor(sec % 86400 / 3600), mm = Math.floor(sec % 3600 / 60);
  return (d ? tx('{0} д', d) + ' ' : '') + tx('{0} ч {1} мин', hh, mm);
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
  } catch (e) { S.hosts = S.hosts || []; toast(tx('Список устройств: ') + e.message, true); }
}

// saveConfig applies a change to a copy of the config and sends it; on success the server's copy wins.
async function saveConfig(mutate, okMsg) {
  const cfg = clone(S.cfg);
  mutate(cfg);
  try {
    const r = await api('PUT', '/api/config', { revision: S.rev, config: cfg });
    S.cfg = r.config; S.rev = r.revision;
    toast(tsrv(r.warning) || okMsg, !!r.warning);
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
    if (r && r.warning) { S.status = r.status; toast(tsrv(r.warning), true); } else { S.status = r; toast(okMsg); }
    renderHealth(); render();
  } catch (e) {
    toast(e.message, true);
    if (e.status !== 401) refreshStatus().catch(() => {}); // the page may have shown an outdated state
  } finally { S.busy = false; }
}

// refreshStatus reloads the status and redraws the page, unless a field of «Настройки» is being filled in.
async function refreshStatus() {
  await loadStatus();
  const view = document.getElementById('view'), el = document.activeElement;
  const typing = S.tab === 'settings' && (MODAL || (view.contains(el) && el.matches('input, select, textarea'))
    || [...view.querySelectorAll('input[type=password]')].some(x => x.value));
  if (!typing) render();
}

// ---------- layout ----------
function renderHealth() {
  const el = document.getElementById('health');
  const st = S.status;
  if (!st) { el.textContent = ''; return; }
  const problems = (st.warnings || []).length + (st.last_error ? 1 : 0) + (st.enforce_error ? 1 : 0);
  el.className = 'health chip status ' + (problems ? 'bad' : 'good');
  const t = new Date(st.last_poll);
  el.textContent = problems ? tx('есть проблемы') : (t.getFullYear() > 2000 ? tx('обновлено ') + t.toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' }) : '');
}

function setTab(tab) {
  closeModal();
  S.tab = tab;
  S.draft = null;
  S.sform = null; // unsaved settings are dropped with the page, as in the panel
  if (location.hash !== '#' + tab) history.replaceState(null, '', '#' + tab);
  for (const b of document.querySelectorAll('#tabs button')) b.setAttribute('aria-current', b.dataset.tab === tab ? 'page' : 'false');
  render();
  if (tab === 'history') loadHistory();
  if (tab === 'traffic') loadTraffic();
  if (tab === 'journal') loadJournal();
  if (tab === 'about' && !S.system) {
    api('GET', '/api/system').then(x => { S.system = x; if (S.tab === 'about') render(); }).catch(() => {});
  }
  if (tab === 'settings') {
    if (S.started) refreshStatus().catch(() => {});
    api('GET', '/api/diag').then(d => { S.diag = d; if (S.tab === 'settings') render(); }).catch(() => {});
    api('GET', '/api/lan-addrs').then(a => { S.lanAddrs = a; if (S.tab === 'settings') render(); }).catch(() => {});
    api('GET', '/api/system').then(x => { S.system = x; if (S.tab === 'settings') render(); }).catch(() => {});
  }
  if (tab === 'groups' || tab === 'today' || tab === 'history') loadHosts().then(render);
}

function render() {
  const view = document.getElementById('view');
  if (!S.status || !S.cfg || S.removed) return;
  const y = window.scrollY;
  const fn = { today: viewToday, rules: viewRules, groups: viewGroups, history: viewHistory, traffic: viewTraffic, journal: viewJournal, settings: viewSettings, about: viewAbout }[S.tab];
  // the cards of «Сегодня» flow into two columns on wide screens (style.css); the other pages take the whole
  // width, as the panel's pages
  view.dataset.tab = S.tab;
  view.dataset.layout = S.tab === 'today' ? 'cards' : 'page';
  view.replaceChildren(...[fn()].flat(Infinity).filter(x => x != null && x !== false));
  window.scrollTo(0, y);
  if (MODAL) MODAL.refresh();
}

function banners() {
  const st = S.status, out = [];
  if (st.uninstalled) out.push(h('div', { class: 'banner bad' }, tx('Сервис отключён: блокировок нет. Удалить его с роутера полностью можно в «Настройках», блок «Удаление».')));
  if (st.paused) out.push(h('div', { class: 'banner' }, tx('Пауза: все блокировки сняты, учёт времени продолжается.'),
    h('div', {}, h('button', { class: 'btn primary', onclick: () => action('/api/pause', { paused: false }, tx('Блокировки снова действуют')) }, tx('Возобновить')))));
  if (st.mode === 'dry-run') out.push(h('div', { class: 'banner' }, tx('Режим наблюдения: время считается, но роутер не блокирует. Включить блокировку — в «Настройках», блок «Режим».')));
  for (const w of st.warnings || []) out.push(h('div', { class: 'banner bad' }, tsrv(w)));
  if (st.last_error) out.push(h('div', { class: 'banner bad' }, tx('Ошибка опроса: ') + tsrv(st.last_error)));
  if (st.enforce_error) out.push(h('div', { class: 'banner bad' }, tx('Ошибка блокировки: ') + tsrv(st.enforce_error)));
  return out;
}

// ---------- Today ----------
function viewToday() {
  const st = S.status, out = banners();
  if (!st.rules.length) {
    out.push(h('div', { class: 'card' }, h('div', { class: 'title' }, tx('Правил пока нет')),
      h('div', { class: 'muted' }, tx('Правило задаёт суточный лимит времени или трафика для приложений на устройствах группы.')),
      h('div', { class: 'actions' }, h('button', { class: 'btn small primary', onclick: () => { setTab('rules'); startRule(); } }, ICON.plus(), tx('Создать правило')))));
  }
  for (const r of st.rules) out.push(ruleCard(r));
  const qos = (st.qos || []).filter(q => q.active);
  if (qos.length) {
    out.push(h('div', { class: 'card' },
      h('div', { class: 'row between' }, h('div', { class: 'title' }, tx('Приоритеты приложений')), h('span', { class: 'chip status warn' }, tx('по расписанию'))),
      h('ul', { class: 'hosts' }, qos.map(q => h('li', {}, h('span', {}, qosName(q.category)), h('span', {}, qosPrio(q.actual || q.priority))))),
      h('div', { class: 'muted' }, tx('Для всей сети, пока идёт интервал; потом вернётся прежний порядок групп. Скорость не ограничивается: приоритет решает, кого роутер обслуживает первым, когда канал загружен.'))));
  }
  out.push(...strangers());
  if ((st.events || []).length) {
    out.push(h('div', { class: 'card' }, h('div', { class: 'title' }, tx('События')), h('ul', { class: 'hosts' },
      st.events.slice().reverse().map(e => h('li', {}, h('span', {}, tsrv(e.text)), h('span', { class: 'muted nowrap' }, fmtTime(e.at)))))));
  }
  out.push(h('p', { class: 'muted' }, tx('Данные обновляются раз в {0} мин; ручные действия применяются сразу.', Math.round(S.cfg.poll_interval_sec / 60))));
  return out;
}

// meter is "used of limit" with a progress bar; red once the limit is reached.
function meter(used, limit, fmt, rest) {
  const bar = h('div', { class: 'bar' + (used >= limit ? ' over' : '') }, h('div'));
  bar.firstChild.style.width = (limit > 0 ? Math.min(100, used / limit * 100) : 100) + '%';
  return [h('div', { class: 'row between', style: null },
    h('div', {}, h('span', { class: 'big' }, fmt(used)), h('span', { class: 'muted' }, ' ' + tx('из {0}', fmt(limit)))),
    h('div', { class: 'muted' }, rest)), bar];
}

function ruleCard(r) {
  const ov = r.overrides || {};
  let chip;
  if (!r.enabled) chip = h('span', { class: 'chip status off' }, tx('Выключено'));
  else if (r.blocked && r.action === 'throttle') chip = h('span', { class: 'chip status warn', title: tx(REASON[r.reason] || '') }, tx('Замедлено'));
  else if (r.blocked && r.reason === 'schedule' && r.schedule_change) chip = h('span', { class: 'chip status bad' }, tx('Заблокировано до {0}', fmtWhen(r.schedule_change)));
  else if (r.blocked && r.reason === 'always') chip = h('span', { class: 'chip status bad' }, tx('Заблокировано постоянно'));
  else if (r.blocked) chip = h('span', { class: 'chip status bad' }, tx(REASON[r.reason] || 'Заблокировано'));
  else if (ov.unblock_today) chip = h('span', { class: 'chip status warn' }, tx('Без ограничений до конца дня'));
  else if (r.allowed_until) chip = h('span', { class: 'chip status warn' }, tx('Разрешено до {0}', fmtClock(r.allowed_until)));
  else if (S.status.paused) chip = h('span', { class: 'chip status warn' }, tx('Пауза'));
  else chip = h('span', { class: 'chip status good' }, tx('Доступно'));

  const meters = [];
  if (r.has_time_limit) meters.push(meter(r.used_min, r.limit_min, fmtMin, r.remaining_min > 0 ? tx('осталось {0}', fmtMin(r.remaining_min)) : tx('время исчерпано')));
  if (r.has_traffic_limit) meters.push(meter(r.used_bytes, r.limit_bytes, fmtBytes, r.remaining_bytes > 0 ? tx('осталось {0}', fmtBytes(r.remaining_bytes)) : tx('трафик исчерпан')));
  const unlimited = [];
  const uncounted = r.always || r.scheduled; // in force all the time or by its schedule: nothing is counted
  if (uncounted) { /* no use to show */ } else if (!r.has_time_limit) unlimited.push(tx('время ') + fmtMin(r.used_min));
  if (!r.has_traffic_limit && r.used_bytes > 0) unlimited.push(tx('трафик ') + fmtBytes(r.used_bytes));

  const extras = [];
  if (ov.bonus_min) extras.push(h('span', { class: 'chip' }, tx('+{0} добавлено сегодня', fmtMin(ov.bonus_min))));
  if (ov.bonus_mb) extras.push(h('span', { class: 'chip' }, tx('+{0} трафика добавлено сегодня', fmtBytes(ov.bonus_mb * MIB))));
  if (!r.in_window && r.enabled) extras.push(h('span', { class: 'chip' }, tx('сейчас вне разрешённого времени')));
  const throttle = r.action === 'throttle';
  if (throttle && r.blocked) extras.push(h('span', { class: 'chip' }, tx('скорость {0}', throttleText(r.throttle_kbps)) + (r.reason === 'always' ? tx(' постоянно') : '')));

  if (r.scheduled && r.enabled && r.schedule_change) {
    if (!r.in_schedule) extras.push(h('span', { class: 'chip' }, (throttle ? tx('замедление начнётся: {0}', fmtWhen(r.schedule_change)) : tx('блокировка начнётся: {0}', fmtWhen(r.schedule_change)))));
    else if (throttle && r.reason === 'schedule') extras.push(h('span', { class: 'chip' }, tx('до {0}', fmtWhen(r.schedule_change))));
  }

  const rule = r.id, base = `/api/rules/${encodeURIComponent(rule)}`;
  const bonus = m => action(base + '/bonus', { minutes: m }, tx('Добавлено {0}', fmtMin(m)));
  const bonusMB = mb => action(base + '/bonus', { mb }, tx('Добавлено {0}', fmtMB(mb)));
  const allow = m => action(base + '/allow', { minutes: m }, throttle ? tx('Без замедления на {0}', fmtMin(m)) : tx('Доступ открыт на {0}', fmtMin(m)));
  // a used-up limit is lifted by a bonus; a rule in force for another reason (always, outside the windows,
  // blocked by hand) — for a while, or longer while the allowance runs
  const allowFor = r.allowed_until || (r.blocked && r.reason !== 'limit' && r.reason !== 'traffic');
  // a scheduled rule is lifted until its current interval ends, which may be after midnight
  const end = r.in_schedule && r.schedule_change ? fmtWhen(r.schedule_change) : '';
  const lift = h('button', { class: 'btn small primary', onclick: () => action(base + '/unblock', {}, end ? tx('Ограничение снято до {0}', end) : tx('Ограничение снято до конца дня')) },
    end ? (throttle ? tx('Без замедления до {0}', end) : tx('Разрешить до {0}', end)) : throttle ? tx('Без замедления до конца дня') : tx('Разрешить до конца дня'));
  const acts = [
    r.has_time_limit ? [
      h('button', { class: 'btn small', onclick: () => bonus(15) }, tx('+15 мин')),
      h('button', { class: 'btn small', onclick: () => bonus(30) }, tx('+30 мин')),
      h('button', { class: 'btn small', onclick: () => bonus(60) }, tx('+1 ч'))] : null,
    r.has_traffic_limit ? [
      h('button', { class: 'btn small', onclick: () => bonusMB(500) }, tx('+500 МБ')),
      h('button', { class: 'btn small', onclick: () => bonusMB(1024) }, tx('+1 ГБ'))] : null,
    allowFor ? [
      h('button', { class: 'btn small', onclick: () => allow(30) }, r.allowed_until ? tx('Ещё 30 мин') : throttle ? tx('Без замедления 30 мин') : tx('Разрешить на 30 мин')),
      h('button', { class: 'btn small', onclick: () => allow(60) }, r.allowed_until ? tx('Ещё 1 ч') : throttle ? tx('Без замедления 1 ч') : tx('Разрешить на 1 ч'))] : null,
    r.blocked
      ? (r.scheduled && !r.in_schedule ? null : lift) // between intervals only "block now" holds: it is cancelled below
      : h('button', { class: 'btn small', onclick: () => action(base + '/block', {}, throttle ? tx('Замедлено до конца дня') : tx('Заблокировано до конца дня')) }, throttle ? tx('Замедлить сейчас') : tx('Заблокировать сейчас')),
  ];
  if (ov.bonus_min || ov.bonus_mb || ov.block_now || ov.unblock_today || r.allowed_until) {
    acts.push(h('button', { class: 'btn small', onclick: () => action(base + '/reset', {}, tx('Ручные действия отменены')) }, tx('Отменить ручные действия')));
  }

  return h('div', { class: 'card' + (r.enabled ? '' : ' dim') },
    h('div', { class: 'row between' }, h('div', { class: 'grow' }, h('div', { class: 'title' }, r.name), h('div', { class: 'muted' }, groupName(r.group))), chip),
    meters,
    unlimited.length ? h('div', { class: 'muted' }, (meters.length ? tx('Без лимита: ') : tx('Сегодня: ')) + unlimited.join(', ')) : null,
    extras.length ? h('div', { class: 'row' }, extras) : null,
    (r.hosts || []).length ? h('ul', { class: 'hosts' },
      r.hosts.map(x => h('li', {}, h('span', { class: 'row' }, h('span', { class: 'dot' + ((S.hostByMac[x.mac] || {}).active ? ' on' : '') }), hostName(x.mac)),
        uncounted ? null : h('span', {}, fmtMin(x.minutes) + (x.bytes > 0 || r.has_traffic_limit ? ' · ' + fmtBytes(x.bytes || 0) : ''))))) : null,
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
    out.push(h('div', { class: 'stranger' },
      h('div', {}, x.name || x.mac, x.name ? h('span', { class: 'muted' }, ' ' + x.mac) : null),
      h('div', { class: 'muted' }, tx('За сутки замечено: {0}.', rules.map(r => r.name).join(', '))),
      x.random_mac ? h('div', { class: 'warnline' }, tx('⚠ Случайный MAC — возможно, это знакомое устройство с новым адресом.')) : null,
      h('div', { class: 'actions' },
        groups.map(gid => h('button', {
          class: 'btn small', onclick: async () => {
            const err = await saveConfig(c => { const g = c.groups.find(g => g.id === gid); if (g && !g.hosts.includes(x.mac)) g.hosts.push(x.mac); }, tx('Устройство добавлено в группу'));
            if (err) toast(err, true); else loadHosts().then(render);
          },
        }, ICON.plus(), tx('В группу «{0}»', groupName(gid)))),
        h('button', { class: 'btn small', onclick: () => { localStorage.setItem(IGNORED_KEY, JSON.stringify([...skip, x.mac])); render(); } }, tx('Скрыть')))));
  }
  return out.length ? [h('div', { class: 'card' },
    h('div', { class: 'row between' }, h('div', { class: 'title' }, tx('Устройства без ограничений')), h('span', { class: 'chip' }, String(out.length))),
    h('div', { class: 'muted' }, tx('Не входят ни в одну группу, но сегодня на них были приложения из правил: лимиты на них не действуют.')),
    out)] : [];
}

// windowsEditor edits a list of time windows in place: days, from, to; def is the window "+" adds.
function windowsEditor(ws, def) {
  return [
    ws.map((w, i) => h('div', { class: 'window' },
      h('div', { class: 'days' }, DAYS.map(([id, label]) => h('button', {
        type: 'button', 'aria-pressed': String(w.days.includes(id)),
        onclick: () => { w.days = w.days.includes(id) ? w.days.filter(x => x !== id) : DAYS.map(x => x[0]).filter(x => x === id || w.days.includes(x)); render(); },
      }, tx(label)))),
      h('div', { class: 'field-row' },
        field(tx('С'), h('input', { type: 'time', value: w.from, onchange: e => { w.from = e.target.value; } }), null, 'narrow'),
        field(tx('До'), h('input', { type: 'time', value: w.to === '24:00' ? '00:00' : w.to, onchange: e => { w.to = e.target.value === '00:00' ? '24:00' : e.target.value; } }), null, 'narrow'),
        h('button', { class: 'btn small', onclick: () => { ws.splice(i, 1); render(); } }, ICON.trash(), tx('Убрать'))))),
    h('div', { class: 'toolbar' }, h('button', { class: 'btn small', onclick: () => { ws.push(clone(def)); render(); } }, ICON.plus(), tx('Интервал времени'))),
    h('p', { class: 'muted note' }, tx('Интервал, который заканчивается раньше, чем начинается, переходит через полночь (например 20:00–02:00).')),
  ];
}

// ---------- Rules ----------
function windowsText(ws) {
  if (!ws || !ws.length) return tx('весь день');
  return ws.map(w => {
    const days = w.days.length === 7 ? tx('ежедневно') : DAYS.filter(d => w.days.includes(d[0])).map(d => tx(d[1])).join(', ');
    return `${days} ${w.from}\u2060–\u2060${w.to}`; // word joiners: the range never wraps at the dash
  }).join('; ');
}

// isAlways: a rule without limits and windows is in force all the time (blocked or slowed down).
function isAlways(r) { return !isScheduled(r) && !r.limit_min && !r.limit_mb && !(r.windows || []).length; }
// isScheduled: a rule with active_windows is in force during them and at no other time.
function isScheduled(r) { return (r.active_windows || []).length > 0; }

// limitsText: "Лимит: будни 2 ч, выходные 3 ч · Трафик: будни 2 ГБ, выходные 5 ГБ".
function limitsText(r) {
  if (isAlways(r) && r.action !== 'throttle') return tx('Заблокировано постоянно');
  if (isScheduled(r)) return r.action === 'throttle' ? tx('Замедление по часам: {0}', throttleText(r.throttle_kbps)) : tx('Блокировка по часам');
  const parts = [];
  if (r.limit_min) parts.push(tx('Лимит: будни {0}, выходные {1}', fmtMin(r.limit_min.weekday), fmtMin(r.limit_min.weekend)));
  if (r.limit_mb) parts.push(tx('Трафик: будни {0}, выходные {1}', fmtMB(r.limit_mb.weekday), fmtMB(r.limit_mb.weekend)));
  if (r.action === 'throttle' && r.throttle_kbps) {
    const t = throttleText(r.throttle_kbps);
    parts.push(tx(parts.length ? 'Затем замедлить до {0}' : (r.windows || []).length ? 'Вне интервалов замедлить до {0}' : 'Замедление постоянно: {0}', t));
  }
  return parts.length ? parts.join(' · ') : tx('Без лимитов');
}

// clickable table row, as in the panel: Enter on the focused row works like a click
function clickRow(cls, open, ...cells) {
  return h('tr', { class: 'click' + (cls ? ' ' + cls : ''), tabindex: '0', onclick: open, onkeydown: e => { if (e.key === 'Enter' && e.target === e.currentTarget) open(); } }, cells);
}
// a control inside a clickable row does its own job, without opening the row
function noRowClick(el) { el.addEventListener('click', e => e.stopPropagation()); return el; }
function devCount(gid) { const g = S.cfg.groups.find(x => x.id === gid); return g ? tx('{0} устр.', g.hosts.length) : tx('группа удалена'); }

function viewRules() {
  ensureCategories();
  const rules = S.cfg.rules;
  const toggle = r => noRowClick(h('label', { class: 'switch', title: r.enabled ? tx('Правило включено') : tx('Правило выключено') }, h('input', {
    type: 'checkbox', checked: r.enabled, 'aria-label': tx('Правило «{0}» включено', r.name), onchange: async e => {
      const on = e.target.checked;
      const err = await saveConfig(c => { c.rules.find(x => x.id === r.id).enabled = on; }, on ? tx('Правило включено') : tx('Правило выключено'));
      if (err) { toast(err, true); e.target.checked = !on; }
    },
  })));
  const row = r => clickRow(r.enabled ? '' : 'off', () => editRule(r),
    h('td', {}, r.name,
      h('span', { class: 'subline show-sm' }, groupName(r.group)),
      h('span', { class: 'subline' }, r.targets.map(targetLabel).join(', ') || tx('ничего не выбрано'))),
    h('td', { class: 'hide-sm' }, groupName(r.group), h('span', { class: 'subline' }, devCount(r.group))),
    h('td', {}, limitsText(r), isAlways(r) ? null : h('span', { class: 'subline' }, tx('Время: ') + windowsText(isScheduled(r) ? r.active_windows : r.windows))),
    h('td', { class: 'acts' }, toggle(r)),
    h('td', { class: 'acts hide-sm' }, noRowClick(h('button', { class: 'btn icon small', 'aria-label': tx('Изменить правило «{0}»', r.name), onclick: () => editRule(r) }, ICON.pencil()))));
  return [
    h('div', { class: 'page-head' }, h('h1', {}, tx('Правила')),
      help(tx('Правило задаёт суточный лимит времени или трафика для приложений на устройствах одной группы и время суток, когда ими можно пользоваться.'))),
    h('p', { class: 'page-desc' }, tx('Суточные лимиты для групп устройств. Нажмите на правило, чтобы изменить или удалить его; переключатель включает и выключает правило сразу.')),
    h('div', { class: 'toolbar' }, h('button', { class: 'btn small', onclick: startRule }, ICON.plus(), tx('Добавить правило'))),
    rules.length
      ? h('table', {},
        h('thead', {}, h('tr', {}, h('th', {}, tx('Правило')), h('th', { class: 'hide-sm' }, tx('Группа')), h('th', {}, tx('Лимит в день')), h('th', {}, tx('Вкл.')), h('th', { class: 'hide-sm' }))),
        h('tbody', {}, rules.map(row)))
      : h('div', { class: 'spacer' }, tx('Правил пока нет')),
  ];
}

function startRule() {
  if (!S.cfg.groups.length) { toast(tx('Сначала создайте группу устройств'), true); setTab('groups'); return; }
  S.draft = { id: newId('r'), name: '', enabled: true, group: S.cfg.groups[0].id, targets: [], limit_min: { weekday: 120, weekend: 120 }, windows: [], _new: true, _mode: 'quota' };
  openRuleEditor();
}

function editRule(r) {
  S.draft = Object.assign({ windows: [], targets: [] }, clone(r), { _new: false, _mode: isScheduled(r) ? 'schedule' : isAlways(r) ? 'always' : 'quota' });
  if (S.draft._mode === 'schedule') scheduleTargets(S.draft);
  openRuleEditor();
}

// scheduleTargets: a scheduled rule counts nothing, so slowing down takes no applications: it is for all traffic.
function scheduleTargets(d) {
  if (d.action === 'throttle' && !isAllTraffic(d)) { d._appTargets = d.targets; d.targets = [Object.assign({}, ALL_TRAFFIC)]; }
}

// the rule editor is the panel's edit dialog; the draft lives in S.draft while it is open
function openRuleEditor() {
  S.draftErr = S.draftNameErr = '';
  const d = S.draft;
  openModal(d._new ? tx('Новое правило') : d.name, ruleEditorBody, () => [
    h('div', { class: 'err', role: 'alert' }, S.draftErr),
    d._new ? null : h('button', { class: 'btn del', 'aria-label': tx('Удалить правило'), onclick: deleteDraftRule }, ICON.trash(), h('span', {}, tx('Удалить правило'))),
    h('button', { class: 'btn', onclick: closeModal }, tx('Отмена')),
    h('button', { class: 'btn primary', onclick: saveDraft }, d._new ? tx('Создать') : tx('Сохранить')),
  ], { onclose: () => { S.draft = null; S.draftErr = S.draftNameErr = ''; render(); } });
}

async function deleteDraftRule() {
  const d = S.draft;
  if (!d || !confirm(tx('Удалить правило «{0}»? Блокировки по нему будут сняты.', d.name))) return;
  const err = await saveConfig(c => { c.rules = c.rules.filter(x => x.id !== d.id); }, tx('Правило удалено'));
  if (err) { draftFail(ruleError(err, d.id)); return; }
  closeModal();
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
        CAT.groups = items.slice().sort((a, b) => catName(a).localeCompare(catName(b), LANG));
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
  if (t.kind === 'host') return tx('весь трафик');
  return t.kind === 'group' ? tx('категория: ') + categoryName(t.id, t.short) : t.short;
}
const ALL_TRAFFIC = { kind: 'host' };
function isAllTraffic(r) { return (r.targets || []).some(t => t.kind === 'host'); }

let searchTimer, searchSeq = 0;
// ruleEditorBody: the sections of the rule dialog, built from S.draft
function ruleEditorBody() {
  const d = S.draft;
  if (!d) return [];
  ensureCategories();
  const groups = d.targets.filter(t => t.kind === 'group');
  const apps = d.targets.filter(t => t.kind === 'application');
  const chosen = new Set(groups.map(t => t.id));
  const chip = (t, label) => h('span', { class: 'chip' }, label,
    h('button', { 'aria-label': tx('Убрать ') + label, onclick: () => { d.targets = d.targets.filter(x => x !== t); render(); } }, '×'));
  const chips = (list, label) => h('div', { class: 'chips' }, list.length ? list.map(t => chip(t, label(t))) : h('span', { class: 'muted' }, tx('не выбрано')));

  // categories: a select of the ones not chosen yet; choosing one drops its applications (counted by it already)
  const addCategory = id => {
    const g = (CAT.groups || []).find(x => x.id === id);
    if (!g) return;
    const inside = d.targets.filter(t => t.kind !== 'group' && t.group === id);
    d.targets = d.targets.filter(t => !inside.includes(t));
    d.targets.push({ kind: 'group', id: g.id, short: g.short });
    if (inside.length) toast(tx('Убраны приложения категории «{0}»: {1} — их трафик уже учитывается', catName(g), inside.map(t => t.short).join(', ')));
    render();
  };
  let categories;
  if (CAT.groups) {
    categories = field(tx('Добавить категорию'), h('select', { onchange: e => addCategory(+e.target.value) },
      h('option', { value: '' }, tx('Выберите категорию')),
      CAT.groups.filter(g => !chosen.has(g.id)).map(g => h('option', { value: g.id }, catName(g)))));
  } else if (CAT.err) {
    categories = h('div', { class: 'row' }, h('span', { class: 'err' }, tx('Категории: ') + CAT.err),
      h('button', { class: 'btn small', onclick: () => { CAT.err = ''; render(); } }, tx('Повторить')));
  } else {
    categories = h('p', { class: 'muted' }, tx('Загрузка категорий…'));
  }

  const results = h('div', { class: 'results', hidden: true });
  const search = h('input', {
    type: 'search', placeholder: ' ', autocomplete: 'off',
    oninput: e => {
      clearTimeout(searchTimer);
      const q = e.target.value.trim();
      searchTimer = setTimeout(() => runSearch(q, results), 250);
    },
  });

  const num = (obj, key, maxV, step) => h('input', { type: 'number', min: 0, max: maxV, step, value: obj[key], oninput: e => { obj[key] = parseInt(e.target.value, 10) || 0; } });
  // a limit is switched on or off as a whole; off = null, so the rule has no such limit
  const limitBlock = (key, title, unit, def, maxV, step) => h('div', { class: 'limit' },
    h('div', { class: 'checks' }, check(title, { checked: !!d[key], onchange: e => { d[key] = e.target.checked ? Object.assign({}, def) : null; render(); } })),
    d[key] ? h('div', { class: 'field-row' },
      field(tx('Будни, {0}', unit), num(d[key], 'weekday', maxV, step), null, 'narrow'),
      field(tx('Выходные, {0}', unit), num(d[key], 'weekend', maxV, step), null, 'narrow')) : null);

  // what happens while the rule is in force: block its applications or slow the devices down
  const allTraffic = isAllTraffic(d);
  const throttle = allTraffic || d.action === 'throttle';
  const rateSelect = (key, label, allowSame) => {
    const cur = d.throttle_kbps[key] || 0;
    const opts = RATES.includes(cur) || !cur ? RATES : [cur, ...RATES].sort((a, b) => a - b);
    return field(label, h('select', { onchange: e => { d.throttle_kbps[key] = +e.target.value; } },
      allowSame ? h('option', { value: 0, selected: !cur ? 'selected' : null }, tx('как загрузка')) : null,
      opts.map(v => h('option', { value: v, selected: v === cur ? 'selected' : null }, fmtKbps(v)))), null, 'narrow');
  };
  const actionBlock = [
    // all traffic cannot be blocked by an application filter: such a rule only slows the devices down
    allTraffic ? null : h('div', { class: 'seg-row' }, segmented([['block', tx('Заблокировать приложения')], ['throttle', tx('Замедлить устройства')]], throttle ? 'throttle' : 'block', v => {
      d.action = v;
      if (v === 'throttle' && !d.throttle_kbps) d.throttle_kbps = { down: 1024 };
      render();
    }, tx('Действие'))),
    throttle ? [
      h('div', { class: 'field-row' }, rateSelect('down', tx('Загрузка'), false), rateSelect('up', tx('Отдача'), true)),
      h('p', { class: 'muted note' }, (allTraffic ? '' : tx('Замедляется весь интернет устройств группы, а не только выбранные приложения (они задают, что считается в лимит). '))
        + tx('Используется лимит скорости устройства KeeneticOS: нужен компонент «Ограничитель скорости», устройство должно быть зарегистрировано. Если у устройства уже есть свой лимит, он вернётся, когда замедление снимется; свой лимит строже — он и останется.')),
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
      if (d._mode === 'schedule') d.action = 'block';
    }
    render();
  };
  // when the rule is in force: by its limits and windows, during its active windows, or all the time; the fields
  // of the other modes are kept while the editor is open, in case the choice is switched back
  const always = d._mode === 'always', sched = d._mode === 'schedule', uncounted = always || sched;
  const setMode = mode => {
    const kept = d._kept = d._kept || {
      quota: { limit_min: { weekday: 120, weekend: 120 }, limit_mb: null, windows: [] },
      schedule: { active_windows: [{ days: DAYS.map(x => x[0]), from: '23:00', to: '07:00' }] },
    };
    if (d._mode === 'quota') kept.quota = { limit_min: d.limit_min, limit_mb: d.limit_mb, windows: d.windows };
    if (sched) kept.schedule = { active_windows: d.active_windows };
    Object.assign(d, { limit_min: null, limit_mb: null, windows: [], active_windows: [] }, kept[mode]);
    d._mode = mode;
    if (mode === 'schedule') scheduleTargets(d);
    render();
  };
  const blockNote = tx('Блокирует классификатор трафика роутера: отдельный сайт может попасть в другую категорию, а VPN или зашифрованный DNS (DoH) на устройстве обходят блокировку.');
  const modeSection = h('section', {}, h('h2', {}, tx('Когда ограничивать')),
    h('div', { class: 'seg-row' }, segmented([['quota', tx('По лимитам')], ['schedule', tx('По часам')], ['always', tx('Всегда')]], d._mode, setMode, tx('Когда ограничивать'))),
    sched ? [
      windowsEditor(d.active_windows, { days: DAYS.map(x => x[0]), from: '23:00', to: '07:00' }),
      h('p', { class: 'muted note' }, (throttle ? tx('В эти часы устройства замедлены, в остальное время — без ограничений.')
        : tx('В эти часы выбранные приложения и категории заблокированы, в остальное время — без ограничений.') + ' ' + blockNote)
        + ' ' + tx('Дни — когда интервал начинается: «Пт 23:00–07:00» — это ночь на субботу.'))] : null,
    always ? h('p', { class: 'muted note' }, throttle
      ? tx('Устройства замедлены постоянно. Снять замедление на время можно на вкладке «Сегодня».')
      : tx('Выбранные приложения и категории заблокированы постоянно. Открыть доступ на время можно на вкладке «Сегодня»: «Разрешить на 30 мин», «на 1 ч» или «до конца дня».') + ' ' + blockNote) : null);

  const what = allTraffic && sched
    ? h('p', { class: 'muted note' }, tx('Замедляется весь интернет каждого устройства группы. Скорость отдельного приложения роутер ограничить не умеет.'))
    : allTraffic ? h('p', { class: 'muted note' }, tx('Считается весь трафик устройств группы — загрузка и отдача, по учёту самого роутера (классификатор приложений не нужен). Учитываются только зарегистрированные устройства. Трафик, пока устройства замедлены, в лимит не входит.'))
    : [
      h('div', { class: 'subhead' }, tx('Категории')),
      chips(groups, t => categoryName(t.id, t.short)),
      categories,
      h('div', { class: 'subhead' }, tx('Приложения')),
      chips(apps, t => t.short),
      field(tx('Найти приложение'), search, tx('Например: youtube, tiktok, roblox')),
      results,
      h('p', { class: 'muted note' }, uncounted && !throttle
        ? tx('Категория блокирует все свои приложения — добавлять их отдельно не нужно.')
        : tx('Время всех выбранных категорий и приложений считается общим. Категория учитывает все свои приложения — добавлять их отдельно не нужно.')),
    ];

  return [
    h('section', {}, h('h2', {}, tx('Основные настройки')),
      nameField(d),
      field(tx('Для каких устройств'), h('select', { onchange: e => { d.group = e.target.value; } },
        S.cfg.groups.map(g => h('option', { value: g.id, selected: g.id === d.group ? 'selected' : null }, g.name + ' (' + tx('{0} устр.', g.hosts.length) + ')')))),
      h('div', { class: 'checks' }, check(tx('Правило включено'), { checked: d.enabled, onchange: e => { d.enabled = e.target.checked; } }))),
    h('section', {}, h('h2', {}, sched ? tx('Что ограничивать') : always && !throttle ? tx('Что блокировать') : tx('Что считать')),
      h('div', { class: 'seg-row' }, segmented(sched ? [['apps', tx('Заблокировать приложения')], ['host', tx('Замедлить весь интернет')]]
        : [['apps', tx('Приложения и категории')], ['host', tx('Весь трафик')]], allTraffic ? 'host' : 'apps', v => setAllTraffic(v === 'host'), sched ? tx('Что ограничивать') : tx('Что считать'))),
      what),
    modeSection,
    uncounted ? null : h('section', {}, h('h2', {}, tx('Лимиты в день')),
      limitBlock('limit_min', tx('Лимит времени'), tx('мин'), { weekday: 120, weekend: 120 }, 1440, 5),
      limitBlock('limit_mb', tx('Лимит трафика'), tx('МБ'), { weekday: 2048, weekend: 2048 }, 1048576, 256),
      h('p', { class: 'muted note' }, d.limit_min || d.limit_mb
        ? (throttle ? tx('Замедление включается, когда исчерпан любой из лимитов.') : tx('Доступ закрывается, когда исчерпан любой из лимитов.')) + ' ' + tx('Трафик считается вместе: загрузка и отдача; 1 ГБ = 1024 МБ.')
        : throttle ? tx('Без лимитов устройства замедлены вне интервалов ниже.') : tx('Без лимитов правило ограничивает только время суток (интервалы ниже).'))),
    sched && !throttle ? null : h('section', {}, h('h2', {}, allTraffic ? tx('Когда ограничение действует — замедлить устройства') : tx('Когда ограничение действует')), actionBlock),
    uncounted ? null : h('section', {}, h('h2', {}, throttle ? tx('Когда без замедления') : tx('Когда разрешено пользоваться')),
      d.windows.length ? null : h('p', { class: 'muted note bottom' }, !(d.limit_min || d.limit_mb) ? tx('Задайте лимит или хотя бы один интервал — или выберите «Всегда» выше.')
        : throttle ? tx('Весь день — пока не исчерпан лимит.') : tx('Весь день (в пределах лимита).')),
      windowsEditor(d.windows, { days: DAYS.map(x => x[0]), from: '07:00', to: '22:00' })),
    uncounted ? null : h('section', {}, h('h2', {}, tx('Дополнительно')),
      field(tx('Порог активной минуты, КБ'), h('input', { type: 'number', min: 1, step: 64, placeholder: ' ', value: d.threshold_bytes ? Math.round(d.threshold_bytes / 1024) : '', oninput: e => { const v = parseInt(e.target.value, 10); d.threshold_bytes = v > 0 ? v * 1024 : 0; } }),
        tx('Пусто — общий порог из «Настроек»'), 'narrow')),
  ];
}

async function runSearch(q, box) {
  const seq = ++searchSeq;
  if (!q) { box.hidden = true; box.replaceChildren(); return; }
  box.hidden = false;
  const cached = CAT.search.get(q.toLowerCase());
  if (!cached) box.replaceChildren(h('div', { class: 'muted', style: null }, tx('Поиск…')));
  let items;
  try { items = cached || await searchApps(q); } catch (e) { box.replaceChildren(h('div', { class: 'err' }, e.message)); return; }
  if (seq !== searchSeq) return;
  const d = S.draft;
  if (!d) return;
  if (!items.length) { box.replaceChildren(h('div', { class: 'muted' }, tx('Ничего не найдено'))); return; }
  box.replaceChildren(...items.map(it => {
    const added = d.targets.some(t => t.kind === it.kind && t.id === it.id);
    const inCategory = it.group_id && d.targets.some(t => t.kind === 'group' && t.id === it.group_id);
    return h('button', {
      type: 'button', disabled: added || inCategory,
      title: inCategory ? tx('Категория уже выбрана — приложение учитывается в ней') : null,
      onclick: () => {
        const t = { kind: it.kind, id: it.id, short: it.short };
        if (it.group_id) t.group = it.group_id;
        d.targets.push(t);
        render();
      },
    }, h('span', { class: 'grow' }, it.long || it.short),
    h('span', { class: 'muted' }, inCategory ? tx('в категории «{0}»', it.group) : (it.group || '')), added ? '✓' : '');
  }));
}

// nameField: the rule name; an empty one is shown as an error right at the field (red frame, the message in place
// of the hint) until something is typed
function nameField(d) {
  const hint = tx('Например: YouTube детям');
  const input = h('input', {
    type: 'text', id: 'rule-name', value: d.name, maxlength: 60, placeholder: ' ', 'aria-invalid': S.draftNameErr ? 'true' : null,
    oninput: e => {
      d.name = e.target.value;
      if (!S.draftNameErr || !d.name.trim()) return;
      S.draftNameErr = '';
      f.classList.remove('bad');
      input.removeAttribute('aria-invalid');
      Object.assign(note, { textContent: hint, className: 'hint' });
      note.removeAttribute('role');
    },
  });
  const f = field(tx('Название'), input, S.draftNameErr || hint, S.draftNameErr ? 'bad' : null);
  const note = f.querySelector('.hint');
  if (S.draftNameErr) { note.classList.add('err'); note.setAttribute('role', 'alert'); }
  return f;
}

// ruleError: a config error as the rule editor shows it — without the header and, for the edited rule, without
// its path in the config ("rules[3] (r1): пустое имя" → "пустое имя")
function ruleError(msg, id) {
  const path = /^rules\[\d+\] \(([^)]*)\): /;
  return String(msg).split('\n')
    .filter(l => !/^(конфигурация не принята|config rejected):$/.test(l))
    .map(l => { const m = l.match(path); return m && m[1] === id ? l.slice(m[0].length) : l; })
    .join('\n');
}

// draftFail shows a problem of the rule being edited; focus brings its field into view (it may be scrolled away)
function draftFail(msg, focus) {
  // the name's error is shown at the field itself, the others above the buttons
  S.draftNameErr = focus === 'rule-name' ? msg : '';
  S.draftErr = focus === 'rule-name' ? '' : msg;
  render();
  const el = focus && document.getElementById(focus);
  if (el) { el.scrollIntoView({ block: 'center' }); el.focus(); }
}

async function saveDraft() {
  const d = clone(S.draft);
  d.name = (d.name || '').trim();
  if (!d.name) { draftFail(tx('Введите название правила'), 'rule-name'); return; }
  if (!d.targets.length) { draftFail(tx('Выберите хотя бы одно приложение или категорию')); return; }
  const isNew = d._new;
  // "by limits" without any limit or window would be in force all the time: that is the "always" choice
  if (d._mode === 'schedule' && !isScheduled(d)) { draftFail(tx('Добавьте хотя бы один интервал времени')); return; }
  if (d._mode === 'quota' && isAlways(d)) { draftFail(tx('Задайте лимит времени, лимит трафика или интервал — или выберите «Всегда».')); return; }
  delete d._new;
  delete d._appTargets;
  delete d._mode;
  delete d._kept;
  if (!isScheduled(d)) delete d.active_windows;
  if (!d.threshold_bytes) delete d.threshold_bytes;
  if (!d.limit_min) delete d.limit_min;
  if (!d.limit_mb) delete d.limit_mb;
  if (d.action !== 'throttle') { delete d.action; delete d.throttle_kbps; } else if (!d.throttle_kbps.up) delete d.throttle_kbps.up;
  if (!d.windows.length) delete d.windows;
  const err = await saveConfig(c => {
    const i = c.rules.findIndex(x => x.id === d.id);
    if (i >= 0) c.rules[i] = d; else c.rules.push(d);
  }, isNew ? tx('Правило создано') : tx('Правило сохранено'));
  if (err) { draftFail(ruleError(err, d.id)); return; }
  closeModal(); // clears the draft and renders the list
}

// ---------- Groups ----------
const RANDOM_HINT = 'Случайный (частный) MAC: устройство может сменить его, и лимит перестанет действовать. Отключите «Частный адрес Wi-Fi» для домашней сети в настройках устройства.';

function viewGroups() {
  const out = [
    h('div', { class: 'page-head' }, h('h1', {}, tx('Группы устройств')),
      help(tx('Правило действует на все устройства своей группы. Устройства берутся из списка клиентов роутера; одно устройство может входить в несколько групп.'))),
    h('p', { class: 'page-desc' }, tx('Устройства, на которые действуют правила. Нажмите на карандаш рядом с названием группы, чтобы переименовать или удалить её.')),
    h('div', { class: 'toolbar' }, h('button', { class: 'btn small', onclick: newGroup }, ICON.plus(), tx('Добавить группу'))),
  ];
  if (!S.hosts) out.push(h('p', { class: 'muted' }, tx('Загрузка устройств…')));
  if (!S.cfg.groups.length) out.push(h('div', { class: 'spacer' }, tx('Групп пока нет')));
  for (const g of S.cfg.groups) out.push(groupBlock(g));
  return out;
}

// saveGroup changes one group of the config; the error, if any, is shown and returned
async function saveGroup(gid, mutate, msg) {
  const err = await saveConfig(c => { const g = c.groups.find(x => x.id === gid); if (g) mutate(g); }, msg);
  if (err) toast(err, true);
  return err;
}

// device cell: the online dot and the name, MAC (and a random-MAC warning) below
function deviceCell(x) {
  return h('td', {}, h('span', { class: 'devname' }, h('span', { class: 'dot' + (x.active ? ' on' : '') }), x.name || tx('(неизвестное устройство)')),
    h('span', { class: 'subline' }, x.mac + (x.ip ? ' · ' + x.ip : '')),
    x.random_mac ? h('span', { class: 'subline warnline' }, tx('⚠ Случайный MAC')) : null);
}

function groupBlock(g) {
  const used = S.cfg.rules.filter(r => r.group === g.id);
  const rows = g.hosts.map(mac => {
    const x = S.hostByMac[mac] || { mac };
    return h('tr', {}, deviceCell(x),
      h('td', { class: 'hide-sm' }, x.known === false ? tx('роутер его сейчас не видит') : x.active ? tx('в сети') : tx('не в сети')),
      h('td', { class: 'acts' }, h('button', {
        class: 'btn small', onclick: () => saveGroup(g.id, gg => { gg.hosts = gg.hosts.filter(m => m !== mac); }, tx('Устройство убрано из группы')),
      }, tx('Убрать'))));
  });
  return h('section', { class: 'page-block' },
    h('div', { class: 'block-head' }, h('h3', {}, g.name),
      h('button', { class: 'btn icon small', title: tx('Переименовать или удалить группу'), 'aria-label': tx('Изменить группу «{0}»', g.name), onclick: () => editGroup(g.id) }, ICON.pencil())),
    h('p', { class: 'block-desc muted' }, used.length ? tx('Правила: ') + used.map(r => r.name).join(', ') : tx('Не используется в правилах')),
    h('div', { class: 'toolbar' }, h('button', { class: 'btn small', onclick: () => addDevices(g.id) }, ICON.plus(), tx('Добавить устройство'))),
    g.hosts.length
      ? h('table', {}, h('thead', {}, h('tr', {}, h('th', {}, tx('Устройство')), h('th', { class: 'hide-sm' }, tx('Состояние')), h('th', {}))), h('tbody', {}, rows))
      : h('div', { class: 'spacer' }, tx('В группе нет устройств')),
    g.hosts.some(mac => (S.hostByMac[mac] || {}).random_mac) ? h('div', { class: 'banner hint' }, '⚠ ' + tx(RANDOM_HINT)) : null);
}

// groupNameField: the name input of the "new group" and "edit group" dialogs; Enter saves
function groupNameField(value, onEnter) {
  const name = h('input', { type: 'text', value, maxlength: 60, placeholder: ' ', onkeydown: e => { if (e.key === 'Enter') onEnter(); } });
  return name;
}

function newGroup() {
  let err = '';
  const create = async () => {
    const n = name.value.trim();
    if (!n) { name.focus(); return; }
    const id = newId('g');
    err = await saveConfig(c => { c.groups.push({ id, name: n, hosts: [] }); }, tx('Группа создана'));
    if (err) { if (MODAL) MODAL.refresh(); return; }
    addDevices(id); // a new group is filled right away
  };
  const name = groupNameField('', create);
  openModal(tx('Новая группа'), () => [field(tx('Название группы'), name, tx('Например: Дети, Гостиная'))], () => [
    h('div', { class: 'err', role: 'alert' }, err),
    h('button', { class: 'btn', onclick: closeModal }, tx('Отмена')),
    h('button', { class: 'btn primary', onclick: create }, tx('Создать')),
  ], { compact: true });
  name.focus();
}

function editGroup(gid) {
  const g = S.cfg.groups.find(x => x.id === gid);
  if (!g) return;
  let err = '';
  const done = e => { err = e; if (err) { if (MODAL) MODAL.refresh(); } else closeModal(); };
  const save = async () => {
    const n = name.value.trim();
    if (!n) { name.focus(); return; }
    if (n === g.name) { closeModal(); return; }
    done(await saveConfig(c => { c.groups.find(x => x.id === gid).name = n; }, tx('Группа переименована')));
  };
  const name = groupNameField(g.name, save);
  openModal(g.name, () => {
    const used = S.cfg.rules.filter(r => r.group === gid);
    return [field(tx('Название группы'), name),
      h('p', { class: 'muted note' }, used.length
        ? tx('Правила группы: {0}. Чтобы удалить группу, удалите эти правила или переведите их на другую группу.', used.map(r => r.name).join(', '))
        : tx('Группа не используется в правилах.'))];
  }, () => {
    const used = S.cfg.rules.some(r => r.group === gid);
    return [
      h('div', { class: 'err', role: 'alert' }, err),
      h('button', {
        class: 'btn del', 'aria-label': tx('Удалить группу'), disabled: used, title: used ? tx('Группа используется в правилах') : null,
        onclick: async () => { if (confirm(tx('Удалить группу «{0}»?', g.name))) done(await saveConfig(c => { c.groups = c.groups.filter(x => x.id !== gid); }, tx('Группа удалена'))); },
      }, ICON.trash(), h('span', {}, tx('Удалить группу'))),
      h('button', { class: 'btn', onclick: closeModal }, tx('Отмена')),
      h('button', { class: 'btn primary', onclick: save }, tx('Сохранить')),
    ];
  }, { compact: true });
}

// addDevices: the router's known devices not in the group yet; the dialog stays open to add several
function addDevices(gid) {
  const g0 = S.cfg.groups.find(x => x.id === gid);
  if (!g0) return;
  const filter = h('input', { type: 'search', placeholder: ' ', autocomplete: 'off' });
  const list = h('div', {});
  const fill = () => {
    const g = S.cfg.groups.find(x => x.id === gid);
    if (!g) { list.replaceChildren(); return; }
    if (!S.hosts) { list.replaceChildren(h('p', { class: 'muted' }, tx('Загрузка устройств…'))); return; }
    const q = filter.value.trim().toLowerCase();
    const cands = S.hosts.filter(x => x.known && !g.hosts.includes(x.mac) &&
      (!q || (x.name || '').toLowerCase().includes(q) || x.mac.includes(q) || (x.ip || '').includes(q))).slice(0, 50);
    list.replaceChildren(cands.length
      ? h('table', {}, h('thead', {}, h('tr', {}, h('th', {}, tx('Устройство')), h('th', {}))), h('tbody', {}, cands.map(x => h('tr', {}, deviceCell(x),
        h('td', { class: 'acts' }, h('button', {
          class: 'btn small', onclick: async () => { if (!await saveGroup(gid, gg => { if (!gg.hosts.includes(x.mac)) gg.hosts.push(x.mac); }, tx('Устройство добавлено'))) fill(); },
        }, ICON.plus(), tx('Добавить')))))))
      : h('div', { class: 'spacer' }, q ? tx('Нет подходящих устройств') : tx('Все устройства роутера уже в группе')));
  };
  filter.addEventListener('input', fill);
  if (!S.hosts) loadHosts().then(render);
  openModal(tx('Устройства для «{0}»', g0.name), () => { fill(); return [field(tx('Поиск: имя, IP или MAC'), filter), list]; },
    () => [h('button', { class: 'btn primary', onclick: closeModal }, tx('Готово'))]);
}

// ---------- History ----------
async function loadHistory() {
  try { S.history = await api('GET', '/api/history?days=' + S.histDays); } catch (e) { toast(e.message, true); }
  if (S.tab === 'history') render();
}

// Chart pages (history, traffic) follow the panel's traffic monitor: pickers in a row, the chart on the page and
// a framed summary beside it (under it on narrower screens), then the table.
const WIDE_CHART = '(min-width: 1240px)'; // style.css: .chart-wrap puts the summary beside the chart
function chartWidth() {
  const v = document.getElementById('view'), cs = getComputedStyle(v);
  const inner = v.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight);
  return Math.max(300, Math.round(matchMedia(WIDE_CHART).matches ? inner - 292 - 32 : inner));
}
function chartHeight(W) { return W < 600 ? 200 : 280; }
// statBox: the framed summary beside a chart — a caption, the main figure, a note and a list (the legend)
function statBox(caption, value, note, items) {
  return h('aside', { class: 'statbox' }, h('h4', {}, caption), value ? h('div', { class: 'big' }, value) : null,
    note ? h('div', { class: 'muted' }, note) : null, items && items.length ? h('ul', { class: 'slist' }, items) : null);
}
// statItem: a legend line — a mark (a color square or the limit's dash), a name and a value
function statItem(mark, name, value) {
  return h('li', {}, mark, h('span', { class: 'grow' }, name), value != null ? h('span', { class: 'val' }, value) : null);
}
function swatch(color, cls) {
  const sq = h('span', { class: 'sq' + (cls ? ' ' + cls : '') });
  if (color) sq.style.background = color;
  return sq;
}

function viewHistory() {
  const rules = S.cfg.rules;
  const head = [
    h('div', { class: 'page-head' }, h('h1', {}, tx('История'))),
    h('p', { class: 'page-desc' }, tx('Сколько времени или трафика правило насчитало по дням. Завершённый день добавляется в полночь; линия лимита показывает текущие настройки правила.')),
  ];
  if (!rules.length) return [head, h('div', { class: 'spacer' }, tx('Правил пока нет'))];
  if (!rules.some(r => r.id === S.histRule)) S.histRule = rules[0].id;
  const rule = rules.find(r => r.id === S.histRule);
  const traffic = S.histMetric === 'traffic';
  const controls = h('div', { class: 'field-row filters' },
    field(tx('Правило'), h('select', { onchange: e => { S.histRule = e.target.value; render(); } },
      rules.map(r => h('option', { value: r.id, selected: r.id === S.histRule ? 'selected' : null }, r.name)))),
    field(tx('Период'), h('select', { onchange: e => { S.histDays = +e.target.value; loadHistory(); } },
      [7, 30, 90].map(n => h('option', { value: n, selected: n === S.histDays ? 'selected' : null }, tx('{0} дней', n))))),
    segmented([['time', tx('Время')], ['traffic', tx('Трафик')]], traffic ? 'traffic' : 'time', v => { S.histMetric = v; render(); }, tx('Величина')));
  if (!S.history) return [head, controls, h('div', { class: 'spacer' }, tx('Загрузка…'))];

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
  const today = rows[rows.length - 1];

  return [head, controls,
    h('div', { class: 'chart-wrap' },
      chart(rows, traffic ? BYTES_AXIS : MINUTES_AXIS),
      statBox(tx('В среднем за день'), closed ? fmt(total / closed) : '—',
        closed ? tx('{0}, за {1} дн.', rule.name, closed) : tx('Завершённых дней пока нет — история пополняется в полночь.'), [
          statItem(swatch(), traffic ? tx('Трафик за день') : tx('Время за день')),
          statItem(swatch(null, 'partial'), tx('Сегодня (идёт)'), fmt(today.value)),
          lim ? statItem(h('span', { class: 'sw' }), tx('Лимит'), traffic ? `${fmtMB(lim.weekday)} / ${fmtMB(lim.weekend)}` : `${fmtMin(lim.weekday)} / ${fmtMin(lim.weekend)}`) : null,
        ].filter(Boolean),
      )),
    h('table', {},
      h('thead', {}, h('tr', {}, h('th', {}, tx('День')), h('th', { class: 'num' }, traffic ? tx('Трафик') : tx('Время')), h('th', { class: 'hide-sm' }, tx('По устройствам')))),
      h('tbody', {}, rows.slice().reverse().map(r => {
        const hosts = Object.entries(r.hosts).filter(([, m]) => m > 0).map(([mac, m]) => `${hostName(mac)}: ${fmt(m)}`).join(', ') || '—';
        return h('tr', {},
          h('td', {}, fmtDate(r.date), r.partial ? h('span', { class: 'subline' }, tx('сегодня, идёт')) : null, h('span', { class: 'subline show-sm' }, hosts)),
          h('td', { class: 'num' }, fmt(r.value), r.limit != null ? h('span', { class: 'subline' }, tx('из ') + fmt(r.limit)) : null),
          h('td', { class: 'hide-sm' }, hosts));
      }))),
  ];
}

// ---------- Journal ----------
// why a rule or a schedule entry stopped acting (store.Cause*)
const RULE_CAUSE = {
  paused: 'Пауза или сервис выключен', disabled: 'Правило выключено', deleted: 'Правило удалено',
  unblock: 'Разблокировано на сегодня', allow: 'Разрешено на время', day: 'Начались новые сутки', window: 'Начался разрешённый интервал', schedule: 'Интервал правила закончился',
  limit: 'Лимит увеличен', cancel: 'Ручная блокировка отменена', changed: 'Настройки правила изменены',
};
const QOS_CAUSE = {
  paused: 'Пауза или сервис выключен', disabled: 'Расписание выключено', deleted: 'Расписание удалено', window: 'Интервал расписания закончился',
};

async function loadJournal() {
  try { S.journal = await api('GET', '/api/journal'); } catch (e) { if (e.status !== 401) toast(e.message, true); }
  if (S.tab === 'journal') render();
}

function fmtClock(unix) { return new Date(unix * 1000).toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' }); }
function localDate(unix) {
  const d = new Date(unix * 1000);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}
// lasted: "действовало 2 ч 15 мин, с 21:00" (with the date when it began on an earlier day)
function lasted(e) {
  if (!e.since) return '';
  const d = localDate(e.since);
  return tx('действовало {0}, с {1}', fmtMin((e.at - e.since) / 60), fmtClock(e.since)) + (d !== localDate(e.at) ? ' ' + fmtDate(d) : '');
}

// journalEvent: the status chip and the explanation lines of one entry
function journalEvent(e) {
  if (e.kind === 'qos') {
    if (e.event === 'off') return [h('span', { class: 'chip status good' }, tx('Прежний приоритет')), tx(QOS_CAUSE[e.cause] || ''), lasted(e)];
    return [h('span', { class: 'chip status warn' }, tx('Приоритет {0}', qosPrio(e.priority))),
      e.event === 'change' ? tx('Было: ') + qosPrio(e.prev_priority) : tx('Начался интервал расписания')];
  }
  const throttle = e.action === 'throttle';
  if (e.event === 'off') return [h('span', { class: 'chip status good' }, throttle ? tx('Скорость восстановлена') : tx('Разблокировано')), tx(RULE_CAUSE[e.cause] || ''), lasted(e)];
  const chip = throttle ? h('span', { class: 'chip status warn' }, tx('Замедлено')) : h('span', { class: 'chip status bad' }, tx('Заблокировано'));
  const why = e.event === 'change' ? `${tx(REASON[e.prev] || e.prev)} → ${tx(REASON[e.reason] || e.reason)}` : tx(REASON[e.reason] || e.reason);
  return [chip, why, throttle && e.throttle_kbps ? tx('скорость ') + throttleText(e.throttle_kbps) : ''];
}

function viewJournal() {
  const days = S.journal ? S.journal.days : 7;
  const head = [
    h('div', { class: 'page-head' }, h('h1', {}, tx('Журнал'))),
    h('p', { class: 'page-desc' }, tx('Когда срабатывали правила и расписания приоритетов за последние {0} дней: что было заблокировано или замедлено, почему и когда снято. Более старые записи удаляются.', days)),
  ];
  if (!S.journal) return [head, h('div', { class: 'spacer' }, tx('Загрузка…'))];
  const entries = S.journal.entries;
  // a rule removed from the settings keeps the name it had
  const names = new Map(S.cfg.rules.map(r => [r.id, r.name]));
  for (const e of entries) if (e.kind === 'rule' && !names.has(e.rule)) names.set(e.rule, e.name + tx(' (удалено)'));
  const opts = [['', tx('Все записи')], ...[...names].map(([id, name]) => ['rule:' + id, name])];
  if ((S.cfg.qos || []).length || entries.some(e => e.kind === 'qos')) opts.push(['qos', tx('Приоритеты IntelliQoS')]);
  if (!opts.some(([v]) => v === S.jrFilter)) S.jrFilter = '';
  const controls = h('div', { class: 'field-row filters' },
    field(tx('Показать'), h('select', { onchange: e => { S.jrFilter = e.target.value; render(); } },
      opts.map(([v, t]) => h('option', { value: v, selected: v === S.jrFilter ? 'selected' : null }, t)))));
  const shown = entries.filter(e => !S.jrFilter || (S.jrFilter === 'qos' ? e.kind === 'qos' : e.kind === 'rule' && 'rule:' + e.rule === S.jrFilter));
  if (!shown.length) {
    return [head, controls, h('div', { class: 'spacer' }, entries.length ? tx('Для выбранного записей нет') : tx('Записей пока нет: правила и расписания ещё не срабатывали'))];
  }

  const event = e => {
    const [chip, ...notes] = journalEvent(e);
    return [chip, h('span', { class: 'subline' }, notes.filter(Boolean).join(' · ')),
      e.dry_run ? h('span', { class: 'subline warnline' }, tx('Режим наблюдения: на роутере не применялось')) : null];
  };
  const rows = [];
  let day = '';
  for (const e of shown) {
    const d = localDate(e.at);
    if (d !== day) {
      day = d;
      rows.push(h('tr', { class: 'dayrow' }, h('td', { colspan: 3 }, fmtDate(d))));
    }
    const name = e.kind === 'qos' ? qosName(e.category) : names.get(e.rule) || e.name;
    const where = e.kind === 'qos' ? tx('приоритет IntelliQoS, вся сеть') : groupName(e.group);
    rows.push(h('tr', {},
      h('td', { class: 'nowrap jr-time' }, fmtClock(e.at)),
      h('td', {}, name, h('span', { class: 'subline' }, where), h('div', { class: 'show-sm jr-event' }, event(e))),
      h('td', { class: 'hide-sm' }, h('div', { class: 'jr-event' }, event(e)))));
  }
  return [head, controls, h('table', { class: 'journal' },
    h('thead', {}, h('tr', {}, h('th', {}, tx('Время')), h('th', {}, tx('Правило')), h('th', { class: 'hide-sm' }, tx('Событие')))),
    h('tbody', {}, rows))];
}


// Axes of the history chart: nice top value, grid step and tick label.
const MINUTES_AXIS = {
  fmt: fmtMin, label: 'Минуты по дням',
  scale(maxV) { const top = Math.ceil(Math.max(60, maxV) / 60) * 60; return { top, step: top <= 240 ? 60 : top <= 600 ? 120 : 240, tick: v => v / 60 + tx(' ч') }; },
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
  const W = chartWidth(), H = chartHeight(W), padB = 22, padT = 8;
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
        tip.replaceChildren(h('div', {}, h('b', {}, fmtDate(r.date)), r.partial ? tx(' (идёт)') : ''), h('div', {}, axis.fmt(r.value) + (r.limit != null ? ' ' + tx('из {0}', axis.fmt(r.limit)) : '')));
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
      // the last label ends at the chart's edge instead of running over it
      const last = i === rows.length - 1;
      g.push(s('text', { class: 'axis', x: last ? lx0 + slot : lx0 + slot / 2, y: H - 6, 'text-anchor': last ? 'end' : 'middle' }, r.date.slice(8, 10) + '.' + r.date.slice(5, 7)));
    }
  });
  if (limitPath) g.push(s('path', { class: 'limit', d: limitPath }));
  const svg = s('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': tx(axis.label) + tx('; точные значения — в таблице ниже') }, g);
  wrap.append(svg, tip);
  return wrap;
}

// ---------- Traffic ----------
const TR_RANGES = [['3m', '3 мин'], ['1h', '1 час'], ['3h', '3 часа'], ['1d', '1 день']];
const TR_BY = [['app', 'Приложения'], ['group', 'Категории'], ['host', 'Устройства']];
const TR_SLOTS = 7; // categorical colors --c1..--c7; the tail folds into "Другие" (--c-other)
const TR = { by: 'app', mac: '', app: '', group: '', range: '3h', speed: false, data: null, err: '', loading: false, loadedAt: 0, slots: {}, seq: 0 };

// loadTraffic fetches the chart for the current filter. A filter change (force) asks at once and the answer to an
// earlier request is dropped, or it would be drawn under the new filter until the next refresh; the timer only
// asks when no request is running.
async function loadTraffic(force) {
  if (TR.loading && !force) return;
  const seq = ++TR.seq;
  TR.loading = true;
  const q = new URLSearchParams({ by: TR.by, range: TR.range });
  if (TR.mac) q.set('mac', TR.mac);
  if (TR.app && TR.by !== 'group') q.set('app', TR.app);
  if (TR.group) q.set('group', TR.group);
  let data = null, err = '';
  try { data = await api('GET', '/api/traffic?' + q); } catch (e) { err = e.message; }
  if (seq !== TR.seq) return;
  TR.loading = false;
  TR.loadedAt = Date.now();
  TR.err = err;
  if (data) { TR.data = data; assignSlots(data.series); }
  if (S.tab === 'traffic') render();
}
// pickTrafficGroup narrows the chart to a category; a chosen application of another category is dropped.
function pickTrafficGroup(group) {
  const app = TR.data && (TR.data.apps || []).find(o => o.id === TR.app);
  setTraffic({ group, app: group && app && app.group !== group ? '' : TR.app });
}
function setTraffic(patch) { Object.assign(TR, patch, { allRows: false }); TR.data = null; render(); loadTraffic(true); }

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
function fmtMB(mb) { return mb % 1024 === 0 ? tx('{0} ГБ', mb / 1024) : tx('{0} МБ', mb); }

function fmtBytes(n) {
  const u = [tx('Б'), tx('КБ'), tx('МБ'), tx('ГБ'), tx('ТБ')];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return dec(i && n < 10 ? n.toFixed(1) : Math.round(n)) + ' ' + u[i];
}
function fmtRate(bytes, step) {
  let v = bytes * 8 / step;
  const u = [tx('бит/с'), tx('кбит/с'), tx('Мбит/с'), tx('Гбит/с')];
  let i = 0;
  while (v >= 1000 && i < u.length - 1) { v /= 1000; i++; }
  return dec(i && v < 10 ? v.toFixed(1) : Math.round(v)) + ' ' + u[i];
}
function fmtClock(sec, withSec) {
  return new Date(sec * 1000).toLocaleTimeString(locale(), withSec ? { hour: '2-digit', minute: '2-digit', second: '2-digit' } : { hour: '2-digit', minute: '2-digit' });
}

function segmented(items, current, onpick, label) {
  return h('div', { class: 'seg', role: 'group', 'aria-label': label },
    items.map(([v, text]) => h('button', { type: 'button', 'aria-pressed': String(v === current), onclick: () => { if (v !== current) onpick(v); } }, tx(text))));
}

function viewTraffic() {
  const d = TR.data;
  const opts = (list, cur, all) => {
    const items = (list || []).slice();
    if (cur && !items.some(o => o.id === cur)) items.unshift({ id: cur, name: cur });
    return [h('option', { value: '' }, all), items.map(o => h('option', { value: o.id, selected: o.id === cur ? 'selected' : null }, o.name))];
  };
  const head = [
    h('div', { class: 'page-head' }, h('h1', {}, tx('Трафик'))),
    h('p', { class: 'page-desc' }, tx('Трафик приложений на устройствах сети по данным классификатора роутера: входящий и исходящий вместе. Последний столбец графика — текущий интервал, он ещё заполняется.')),
    h('div', { class: 'toolbar pickers' },
      segmented(TR_BY, TR.by, v => setTraffic({ by: v, app: v === 'group' ? '' : TR.app }), tx('Разбивка')),
      segmented([[false, tx('Трафик')], [true, tx('Скорость')]], TR.speed, v => { TR.speed = v; render(); }, tx('Величина')),
      segmented(TR_RANGES, TR.range, v => setTraffic({ range: v }), tx('Период'))),
    h('div', { class: 'field-row filters' },
      field(tx('Устройство'), h('select', { onchange: e => setTraffic({ mac: e.target.value }) }, opts(d && d.hosts, TR.mac, tx('Все устройства')))),
      field(tx('Категория'), h('select', { onchange: e => pickTrafficGroup(e.target.value) }, opts(d && d.groups, TR.group, tx('Все категории')))),
      field(tx('Приложение'), h('select', {
        disabled: TR.by === 'group', title: TR.by === 'group' ? tx('В разбивке по категориям приложение не выбирается') : null, onchange: e => setTraffic({ app: e.target.value }),
      }, opts(d && d.apps && d.apps.filter(o => !TR.group || o.group === TR.group), TR.app, TR.group ? tx('Все приложения категории') : tx('Все приложения')))),
      (TR.mac || TR.app || TR.group) ? h('button', { class: 'btn', onclick: () => setTraffic({ mac: '', app: '', group: '' }) }, tx('Сбросить')) : null),
  ];

  if (TR.err) return [head, h('div', { class: 'banner bad' }, tx('Трафик: ') + TR.err)];
  if (!d) return [head, h('div', { class: 'spacer' }, tx('Загрузка…'))];
  if (!d.series.length || !d.rows) return [head, h('div', { class: 'spacer' }, tx('За выбранный период трафика нет'))];

  const notes = [];
  if (d.truncated) notes.push(tx('Пар «устройство + приложение» слишком много: показаны недавно активные.'));
  if (d.failed) notes.push(tx('{0} запрос(ов) к роутеру не удались — часть трафика не показана.', d.failed));
  return [head,
    notes.length ? h('div', { class: 'banner hint' }, notes.join(' ')) : null,
    h('div', { class: 'chart-wrap' },
      trafficChart(d),
      statBox(tx('Всего за {0}', tx(TR_RANGES.find(r => r[0] === d.range)[1])), fmtBytes(d.total),
        TR.loading ? tx('обновление…') : tx('обновлено ') + fmtClock(d.now, true), trafficLegend(d))),
    trafficTable(d),
  ];
}

// trafficLegend names the chart layers (color, name, total); a click narrows the chart to the application
// or device.
function trafficLegend(d) {
  return d.series.map(x => {
    const id = x.key.split('/')[1];
    const go = x.key === 'other' ? null
      : d.by === 'group' ? () => setTraffic({ group: id, app: '', by: 'app' })
        : d.by === 'host' ? () => setTraffic({ mac: x.key, by: 'app' }) : () => setTraffic({ app: id, by: 'host' });
    return statItem(swatch(seriesColor(x.key)), go ? h('button', { type: 'button', class: 'linkbtn', onclick: go }, tsrv(x.name)) : tsrv(x.name), fmtBytes(x.total));
  });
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
      h('th', {}, group ? tx('Категория') : tx('Приложение')), h('th', {}, tx('Устройство')),
      h('th', { class: 'num' }, tx('Трафик')), h('th', { class: 'num hide-sm' }, tx('Доля')))),
    h('tbody', {}, rows.map(r => {
      const id = r.key.split('/')[1];
      const appGo = group ? () => setTraffic({ group: id, app: '', by: 'app' })
        : TR.app === id ? null : () => setTraffic({ app: id, by: 'host' });
      const hostGo = TR.mac === r.mac ? null : () => setTraffic({ mac: r.mac, by: group ? 'group' : 'app' });
      const share = d.total ? (r.total / d.total < 0.01 ? '<1%' : Math.round(r.total / d.total * 100) + '%') : '—';
      return h('tr', {},
        h('td', {}, h('div', { class: 'cellname' }, swatch(seriesColor(r.series)), h('span', {}, link(r.name, appGo),
          r.sub ? h('span', { class: 'subline' }, r.sub) : null))),
        h('td', {}, link(r.host_name, hostGo), r.host_name !== r.mac ? h('span', { class: 'subline' }, r.mac) : null),
        h('td', { class: 'num' }, fmtBytes(r.total), h('span', { class: 'subline show-sm' }, share)),
        h('td', { class: 'num hide-sm' }, share));
    }))),
  d.rows.length > TR_ROWS ? h('div', { class: 'toolbar table-more' }, h('button', { class: 'btn small', onclick: () => { TR.allRows = !TR.allRows; render(); } },
    TR.allRows ? tx('Свернуть') : tx('Показать все ({0})', d.rows.length))) : null,
  h('p', { class: 'muted note table-note' }, group ? tx('Нажмите на категорию, чтобы увидеть её приложения, или на устройство — его трафик по категориям.') : tx('Нажмите на приложение или устройство, чтобы показать только его.'))];
}

// trafficChart draws stacked bars per bin (largest series at the base) with a per-bin hover tooltip.
function trafficChart(d) {
  const n = d.series[0].values.length, step = d.step;
  const W = chartWidth(), H = chartHeight(W), padL = 62, padB = 22, padT = 8;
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
          return h('div', { class: 'tiprow' }, sq, h('span', { class: 'grow' }, tsrv(sg.ser.name)), h('b', {}, fmt(sg.v)));
        });
        tip.replaceChildren(
          h('div', {}, h('b', {}, `${fmtClock(t0, step < 60)}–${fmtClock(t0 + step, step < 60)}`), partial ? tx(' (идёт)') : ''),
          h('div', { class: 'muted' }, rows.length ? tx('Всего ') + fmt(stacks[i]) : tx('Трафика нет')), ...rows);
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
    // the newest label ends at the chart's edge instead of running over it
    if ((n - 1 - i) % every === 0) g.push(s('text', { class: 'axis', x: partial ? x0 + slot : x0 + slot / 2, y: H - 6, 'text-anchor': partial ? 'end' : 'middle' }, fmtClock(t0, step < 60)));
  }
  const svg = s('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': tx('Трафик по интервалам; итоги — в таблице ниже') }, g);
  wrap.append(svg, tip);
  return wrap;
}

// ---------- Settings ----------
// The page is the panel's settings page: blocks with a heading. The form (accounting and the home-network
// address) is edited in S.sform; while it differs from the saved config the panel's save bar is pinned to the
// bottom. Pause, priorities, sign-out and uninstall act at once.
function splitAddr(a) { const i = a.lastIndexOf(':'); return [a.slice(0, i), a.slice(i + 1)]; }

function settingsForm() {
  const c = S.cfg, cur = c.lan_listen || 'auto';
  const [ip, port] = cur !== 'auto' && cur !== 'off' ? splitAddr(cur) : ['auto', '8091'];
  return { poll: c.poll_interval_sec, thr: Math.round(c.active_threshold_bytes / 1024), rec: !!c.ntce_autorecover, lanOn: cur !== 'off', ip, port, err: '' };
}
function lanValue(f) { return !f.lanOn ? 'off' : f.ip === 'auto' ? 'auto' : `${f.ip}:${f.port}`; }
function settingsDirty(f) {
  const b = settingsForm();
  return f.poll !== b.poll || f.thr !== b.thr || f.rec !== b.rec || lanValue(f) !== lanValue(b);
}
// a typed value changes the form without a render (the field keeps its focus): only the save bar follows
function syncSaveBar() {
  const bar = document.getElementById('savebar');
  if (bar) bar.hidden = !settingsDirty(S.sform);
}

async function saveSettings() {
  const f = S.sform, lan = (S.status && S.status.lan) || {}, cur = S.cfg.lan_listen || 'auto';
  const next = lanValue(f);
  const fail = msg => { f.err = msg; render(); };
  if (f.lanOn && f.ip !== 'auto' && (!/^\d+$/.test(f.port) || +f.port < 1 || +f.port > 65535)) { fail(tx('Укажите порт от 1 до 65535')); return; }
  const here = lan.addr && location.host === lan.addr;
  if (here && next !== cur && !confirm(tx('Страница открыта по адресу {0}. После сохранения он может перестать работать. Продолжить?', lan.addr))) return;
  const err = await saveConfig(c => {
    c.poll_interval_sec = f.poll; c.active_threshold_bytes = f.thr * 1024; c.ntce_autorecover = f.rec;
    if (next !== cur) c.lan_listen = next;
  }, tx('Настройки сохранены'));
  if (err) { fail(err); return; }
  S.sform = null;
  render();
  // the page was opened by the address that has just changed: follow it
  const home = (S.lanAddrs || []).find(a => a.interface === 'br0');
  const target = next === 'off' ? '' : next === 'auto' ? (home ? `${home.ip}:8091` : '') : next;
  if (here && next !== cur && target && target !== lan.addr) location.href = `http://${target}/#settings`;
}

function settingsBlock(title, desc, ...body) {
  return h('section', { class: 'page-block' }, h('div', { class: 'block-head' }, h('h3', {}, title)),
    desc ? h('p', { class: 'block-desc' }, desc) : null, body);
}
// checkItem: a checkbox with a grey description under its label, as the panel's
function checkItem(label, desc, attrs) {
  return h('div', { class: 'check-item' }, check(label, attrs), desc ? h('div', { class: 'check-desc' }, desc) : null);
}

function lanBlock(f) {
  const lan = (S.status && S.status.lan) || {}, addrs = S.lanAddrs || [], cur = S.cfg.lan_listen || 'auto';
  const home = addrs.find(a => a.interface === 'br0');
  let state;
  if (cur === 'off') state = h('span', { class: 'muted' }, tx('Выключено: страница открывается только по адресу KeenDNS.'));
  else if (lan.addr && !lan.error) state = [h('span', { class: 'chip status good' }, tx('работает')), h('a', { href: `http://${lan.addr}/` }, `http://${lan.addr}`)];
  else {
    state = [h('span', { class: 'chip status bad' }, tx('не работает')), h('span', { class: 'muted' }, tsrv(lan.error) || tx('адрес не занят')),
      h('button', {
        class: 'btn small', onclick: async () => {
          const err = await saveConfig(c => { c.lan_listen = cur; }, tx('Адрес открывается заново'));
          if (err) toast(err, true);
        },
      }, tx('Повторить'))];
  }
  const choices = [{ value: 'auto', label: home ? tx('Автоматически — {0} (br0)', home.ip) : tx('Автоматически (br0)') }, ...addrs.map(a => ({ value: a.ip, label: `${a.ip} (${a.interface})` }))];
  if (f.ip !== 'auto' && !addrs.some(a => a.ip === f.ip)) choices.push({ value: f.ip, label: `${f.ip} (?)` });
  return settingsBlock(tx('Доступ из домашней сети'),
    tx('Страница по IP роутера, без KeenDNS: http://<адрес>:<порт>. Вход — та же форма. Соединение без шифрования, установка как приложения по такому адресу недоступна.'),
    h('div', { class: 'lan-state' }, state),
    checkItem(tx('Открывать по IP роутера'), null, { checked: f.lanOn, onchange: e => { f.lanOn = e.target.checked; render(); } }),
    field(tx('Адрес роутера'), h('select', { disabled: !f.lanOn, onchange: e => { f.ip = e.target.value; render(); } },
      choices.map(o => h('option', { value: o.value, selected: o.value === f.ip ? 'selected' : null }, o.label)))),
    field(tx('Порт'), h('input', {
      type: 'number', min: 1, max: 65535, value: f.ip === 'auto' ? 8091 : f.port, disabled: !f.lanOn || f.ip === 'auto',
      oninput: e => { f.port = e.target.value.trim(); syncSaveBar(); },
    }), null, 'narrow'));
}

// ---------- Settings: IntelliQoS priorities on a schedule (config "qos") ----------
function qosName(cat) { return QOS_CAT[cat] ? tx(QOS_CAT[cat][0]) : cat; }
function saveQosList(mutate, msg) {
  return saveConfig(c => { c.qos = c.qos || []; mutate(c.qos); if (!c.qos.length) delete c.qos; }, msg);
}

function qosBlock() {
  const list = S.cfg.qos || [];
  const free = Object.keys(QOS_CAT).filter(c => !list.some(q => q.category === c));
  const toggle = q => noRowClick(h('label', { class: 'switch', title: q.enabled ? tx('Расписание включено') : tx('Расписание выключено') }, h('input', {
    type: 'checkbox', checked: q.enabled, 'aria-label': tx('Расписание «{0}» включено', qosName(q.category)), onchange: async e => {
      const on = e.target.checked;
      const err = await saveQosList(x => { x.find(y => y.category === q.category).enabled = on; }, on ? tx('Расписание включено') : tx('Расписание выключено'));
      if (err) { toast(err, true); e.target.checked = !on; }
    },
  })));
  const row = q => clickRow(q.enabled ? '' : 'off', () => editQos(q),
    h('td', {}, qosName(q.category), h('span', { class: 'subline show-sm' }, windowsText(q.windows))),
    h('td', {}, qosPrio(q.priority)),
    h('td', { class: 'hide-sm' }, windowsText(q.windows)),
    h('td', { class: 'acts' }, toggle(q)),
    h('td', { class: 'acts hide-sm' }, noRowClick(h('button', { class: 'btn icon small', 'aria-label': tx('Изменить расписание «{0}»', qosName(q.category)), onclick: () => editQos(q) }, ICON.pencil()))));
  return settingsBlock(tx('Приоритеты по расписанию'),
    tx('IntelliQoS роутера: в заданные часы группа приложений получает другой приоритет — для всей сети. Скорость не ограничивается: при загруженном канале группы с низким приоритетом обслуживаются последними. Нужна включённая «Приоритизация приложений» на странице IntelliQoS роутера.'),
    h('div', { class: 'toolbar' }, h('button', { class: 'btn small', disabled: !free.length, title: free.length ? null : tx('Расписание есть у всех групп'), onclick: startQos }, ICON.plus(), tx('Добавить расписание'))),
    list.length
      ? h('table', {},
        h('thead', {}, h('tr', {}, h('th', {}, tx('Группа приложений')), h('th', {}, tx('Приоритет')), h('th', { class: 'hide-sm' }, tx('Когда')), h('th', {}, tx('Вкл.')), h('th', { class: 'hide-sm' }))),
        h('tbody', {}, list.map(row)))
      : h('div', { class: 'spacer' }, tx('Расписаний пока нет')));
}

function startQos() {
  const free = Object.keys(QOS_CAT).filter(c => !(S.cfg.qos || []).some(q => q.category === c));
  if (!free.length) return;
  S.qosDraft = { category: free.includes('streaming') ? 'streaming' : free[0], priority: 7, enabled: true, windows: [{ days: ['mon', 'tue', 'wed', 'thu', 'fri'], from: '09:00', to: '18:00' }], was: null, err: '' };
  openQosEditor();
}
function editQos(q) {
  S.qosDraft = Object.assign({ windows: [] }, clone(q), { was: q.category, err: '' });
  openQosEditor();
}

function openQosEditor() {
  const d = S.qosDraft;
  openModal(d.was ? qosName(d.was) : tx('Новое расписание приоритета'), qosEditorBody, () => [
    h('div', { class: 'err', role: 'alert' }, d.err),
    d.was ? h('button', { class: 'btn del', 'aria-label': tx('Удалить расписание'), onclick: deleteQos }, ICON.trash(), h('span', {}, tx('Удалить расписание'))) : null,
    h('button', { class: 'btn', onclick: closeModal }, tx('Отмена')),
    h('button', { class: 'btn primary', onclick: saveQos }, d.was ? tx('Сохранить') : tx('Создать')),
  ], { onclose: () => { S.qosDraft = null; } });
}

function qosEditorBody() {
  const d = S.qosDraft;
  if (!d) return [];
  const list = S.cfg.qos || [];
  const cats = Object.keys(QOS_CAT).filter(c => c === d.category || c === d.was || !list.some(q => q.category === c));
  return [
    h('section', {}, h('h2', {}, tx('Основные настройки')),
      field(tx('Группа приложений'), h('select', { onchange: e => { d.category = e.target.value; render(); } },
        cats.map(c => h('option', { value: c, selected: c === d.category ? 'selected' : null }, qosName(c))))),
      field(tx('Приоритет в эти часы'), h('select', { onchange: e => { d.priority = +e.target.value; render(); } },
        [1, 2, 3, 4, 5, 6, 7].map(p => h('option', { value: p, selected: p === d.priority ? 'selected' : null }, qosPrio(p)))),
      tx('По умолчанию у группы — {0}.', qosPrio(QOS_CAT[d.category][1]))),
      list.filter(x => x.category !== d.was && x.category !== d.category && x.priority === d.priority).map(x => h('p', { class: 'muted note' },
        tx('У группы «{0}» тот же приоритет: если интервалы совпадут, группы встанут на соседние места.', qosName(x.category)))),
      h('p', { class: 'muted note' }, tx('Приоритеты — это порядок групп: группа встаёт на это место, остальные сдвигаются, сохраняя свой порядок. Вне интервалов действует порядок, заданный в веб-интерфейсе роутера.')),
      check(tx('Расписание включено'), { checked: d.enabled, onchange: e => { d.enabled = e.target.checked; } })),
    h('section', {}, h('h2', {}, tx('Когда действует')),
      windowsEditor(d.windows, { days: ['mon', 'tue', 'wed', 'thu', 'fri'], from: '09:00', to: '18:00' })),
  ];
}

async function saveQos() {
  const d = S.qosDraft;
  const e = { category: d.category, priority: d.priority, enabled: d.enabled, windows: d.windows };
  const err = await saveQosList(q => { const i = q.findIndex(x => x.category === d.was); if (i >= 0) q[i] = e; else q.push(e); },
    d.was ? tx('Расписание сохранено') : tx('Расписание добавлено'));
  if (err) { d.err = err; if (MODAL) MODAL.refresh(); return; }
  closeModal();
}

async function deleteQos() {
  const d = S.qosDraft;
  if (!confirm(tx('Удалить расписание для «{0}»?', qosName(d.was)))) return;
  const err = await saveQosList(q => { const i = q.findIndex(x => x.category === d.was); if (i >= 0) q.splice(i, 1); }, tx('Расписание удалено'));
  if (err) { d.err = err; if (MODAL) MODAL.refresh(); return; }
  closeModal();
}

// ---------- Settings: mode, traffic classifier, KeenDNS, update, removal ----------
function modeBlock() {
  const cur = S.cfg.mode || S.status.mode;
  return settingsBlock(tx('Режим'),
    tx('В режиме наблюдения время считается и видно, что было бы заблокировано, но роутер ничего не блокирует — удобно, пока правила настраиваются. При переходе в наблюдение блокировки, лимиты скорости и приоритеты appquota снимаются.'),
    segmented([['dry-run', tx('Наблюдение')], ['run', tx('Блокировка')]], cur, async m => {
      if (m === 'run' && !confirm(tx('Включить блокировку? Правила начнут действовать при следующем опросе роутера.'))) return;
      const err = await saveConfig(c => { c.mode = m; }, m === 'run' ? tx('Блокировка включена') : tx('Режим наблюдения: блокировки снимаются'));
      if (err) toast(err, true);
    }, tx('Режим работы')));
}

// ntceButton: the traffic classifier or its statistics are off (a new router, or switched off by hand)
function ntceButton() {
  const n = S.status.ntce || {};
  if (new Date(S.status.last_poll).getFullYear() < 2000 || (n.service_enabled && n.stats_enabled)) return null;
  return h('div', { class: 'lan-state' }, h('span', { class: 'chip status bad' }, n.service_enabled ? tx('статистика выключена') : tx('классификация выключена')),
    h('button', { class: 'btn small primary', onclick: () => action('/api/ntce/enable', {}, tx('Классификация трафика включена')) }, tx('Включить классификацию')));
}

function publishBlock() {
  const p = S.status.publish || {};
  const opened = p.url && location.host === new URL(p.url).host;
  const publish = on => {
    if (!on && opened && !confirm(tx('Страница открыта через KeenDNS: после снятия публикации она перестанет открываться по этому адресу. Продолжить?'))) return;
    action('/api/publish', { on }, on ? tx('Страница опубликована') : tx('Публикация снята'));
  };
  let body;
  if (!p.keendns && !p.on) {
    body = h('p', { class: 'muted note' }, tx('У роутера нет имени KeenDNS. Зарегистрируйте его в разделе «Доменное имя» веб-панели роутера, затем вернитесь сюда.'));
  } else if (!p.on) {
    body = h('div', { class: 'lan-state' }, h('span', { class: 'muted' }, tx('Не опубликована. Адрес будет {0}', `https://appquota.${p.keendns}`)),
      h('button', { class: 'btn small primary', onclick: () => publish(true) }, tx('Опубликовать')));
  } else {
    body = [
      h('div', { class: 'lan-state' }, h('span', { class: 'chip status good' }, tx('опубликована')),
        p.url ? h('a', { href: p.url, target: '_blank', rel: 'noopener' }, p.url) : null,
        h('button', { class: 'btn small', onclick: () => publish(false) }, tx('Снять публикацию'))),
      p.auth ? h('p', { class: 'muted note' }, tx('Прокси спрашивает пароль роутера ещё до страницы (так его настраивали раньше). «Опубликовать заново» уберёт лишний запрос: у страницы свой вход.')) : null,
      p.upstream ? h('p', { class: 'muted note' }, tx('Прокси ведёт на {0}, а сервис слушает другой адрес. «Опубликовать заново» исправит это.', p.upstream)) : null,
      p.auth || p.upstream ? h('button', { class: 'btn small', onclick: () => publish(true) }, tx('Опубликовать заново')) : null,
    ];
  }
  return settingsBlock(tx('Доступ из интернета'),
    tx('Страница на поддомене KeenDNS роутера, по HTTPS с сертификатом роутера. Вход — та же форма с паролем пользователя роутера.'), body);
}

// rciAccessText: how the service reaches the router's RCI (status.rci), for the block and the diagnostics
function rciAccessText(a) {
  a = a || {};
  if (a.mode === 'token') return a.own ? tx('по токену доступа appquota (id {0})', a.token_id) : tx('по токену доступа, заданному вручную');
  if (a.mode === 'legacy') return tx('без авторизации (устаревший способ)');
  if (a.mode === 'denied') return tx('НЕТ ДОСТУПА — роутер требует токен');
  return tx('ещё не было запросов');
}

// rciBlock: the RCI access token. Firmware 5.2 marks RCI without authentication obsolete; appquota issues its
// own token (label appquota) through the router's CLI, or takes one the owner made in the router's web interface.
function rciBlock() {
  const a = S.status.rci || {};
  const chip = a.mode === 'token' ? h('span', { class: 'chip status good' }, tx('по токену'))
    : a.mode === 'legacy' ? h('span', { class: 'chip status warn' }, tx('без авторизации'))
    : a.mode === 'denied' ? h('span', { class: 'chip status bad' }, tx('нет доступа'))
    : h('span', { class: 'chip status' }, tx('неизвестно'));
  const issue = () => action('/api/rci-token', { token: '' }, tx('Токен доступа выпущен'));
  const input = h('input', { type: 'password', autocomplete: 'off', spellcheck: 'false', placeholder: ' ' });
  const save = () => {
    const v = input.value.trim();
    if (!v) { toast(tx('Вставьте токен'), true); return; }
    action('/api/rci-token', { token: v }, tx('Токен доступа сохранён'));
  };
  return settingsBlock(tx('Доступ к роутеру'),
    tx('Сервис управляет роутером через его RCI API. Прошивки 5.2 и новее требуют для этого токен доступа: appquota выпускает свой (метка «appquota» в разделе «Пользователи и доступ» → «Токены доступа» веб-панели роутера) и удаляет его при удалении программы.'),
    h('div', { class: 'lan-state' }, chip, h('span', { class: 'muted' }, rciAccessText(a)),
      h('button', { class: 'btn small' + (a.mode === 'token' ? '' : ' primary'), onclick: issue }, a.mode === 'token' ? tx('Выпустить заново') : tx('Выпустить токен'))),
    a.mode === 'legacy' ? h('p', { class: 'muted note' }, tx('Прошивка помечает доступ без авторизации устаревшим и в следующих версиях его уберёт. appquota перейдёт на токен сам, как только прошивка их поддержит.')) : null,
    a.error ? h('p', { class: 'muted note' }, tx('Последняя ошибка: ') + tsrv(a.error)) : null,
    h('details', {}, h('summary', { class: 'muted' }, tx('Задать токен вручную')),
      h('p', { class: 'muted note' }, tx('Если токен не выпускается автоматически: создайте его в веб-панели роутера — «Пользователи и доступ» → «Токены доступа» → «Добавить токен» для пользователя admin, — и вставьте сюда. Токен проверяется запросом к роутеру и хранится только на роутере.')),
      field(tx('Токен доступа'), input),
      h('button', { class: 'btn small', onclick: save }, tx('Сохранить токен'))));
}

// waitRestart reloads the page once the service is back after an update (it stops, the supervisor starts the
// new binary). Sessions live in memory: the sign-in form follows.
function waitRestart() {
  let down = false;
  const t0 = Date.now();
  const tick = async () => {
    let up = false;
    try { await fetch('/api/health', { cache: 'no-store' }); up = true; } catch (e) { down = true; }
    if (up && (down || Date.now() - t0 > 20000)) { location.reload(); return; }
    if (Date.now() - t0 > 120000) { toast(tx('Сервис не отвечает после обновления — обновите страницу позже'), true); return; }
    setTimeout(tick, 2000);
  };
  setTimeout(tick, 2000);
}

function updateBlock() {
  const sys = S.system, rel = S.rel;
  if (!sys) return null;
  const check = async () => {
    try { S.rel = await api('GET', '/api/update'); } catch (e) { toast(e.message, true); return; }
    if (!S.rel.newer) toast(tx('Установлена последняя версия'));
    render();
  };
  const install = async () => {
    if (!confirm(tx('Установить {0}? Сервис перезапустится, войти нужно будет заново.', rel.latest))) return;
    S.updating = true; render();
    try {
      await api('POST', '/api/update', { tag: rel.latest });
      toast(tx('Версия {0} установлена, сервис перезапускается…', rel.latest));
      waitRestart();
    } catch (e) { S.updating = false; render(); toast(e.message, true); }
  };
  const method = { ipk: tx('пакет opkg (Entware)'), entware: tx('архив и install.sh (Entware)'), opt: tx('архив /opt из веб-панели роутера') }[sys.install] || sys.install;
  let act;
  if (!sys.can_update) act = h('p', { class: 'muted note' }, tx('Обновление из веб-интерфейса недоступно для этой сборки.'));
  else if (rel && rel.newer) {
    act = h('div', { class: 'lan-state' }, h('span', { class: 'chip status warn' }, tx('доступна {0}', rel.latest)),
      rel.url ? h('a', { href: rel.url, target: '_blank', rel: 'noopener' }, tx('что нового')) : null,
      h('button', { class: 'btn small primary', disabled: !!S.updating, onclick: install }, S.updating ? tx('Устанавливается…') : tx('Установить {0}', rel.latest)));
  } else {
    act = h('div', { class: 'lan-state' }, rel ? h('span', { class: 'muted' }, tx('Последняя версия — {0}', rel.latest)) : null,
      h('button', { class: 'btn small', onclick: check }, tx('Проверить обновления')));
  }
  return settingsBlock(tx('Обновление'), null,
    h('dl', { class: 'kv' }, h('dt', {}, tx('Установлена')), h('dd', {}, sys.version), h('dt', {}, tx('Способ установки')), h('dd', {}, method)),
    act,
    sys.install === 'ipk' && sys.can_update ? h('p', { class: 'muted note' }, tx('После обновления отсюда opkg продолжает показывать прежнюю версию пакета — на работу это не влияет.')) : null);
}

function removeBlock() {
  const sys = S.system;
  if (!sys) return null;
  if (!sys.can_remove) {
    return settingsBlock(tx('Удаление'), tx('appquota установлен пакетом opkg: удалите его в SSH Entware командой opkg remove appquota — она же снимет блокировки и вернёт профили устройств.'));
  }
  const remove = async () => {
    if (!confirm(tx('Удалить appquota с роутера? Блокировки, профили, лимиты скорости и приоритеты appquota снимаются, настройки и история удаляются.'))) return;
    let r;
    try { r = await api('POST', '/api/remove', {}); } catch (e) { toast(e.message, true); return; }
    S.removed = true;
    document.getElementById('view').replaceChildren(h('div', { class: 'banner' }, tx('appquota удалён с роутера: страница больше не откроется.'),
      r && r.install === 'opt' ? h('p', {}, tx('Если накопитель для OPKG больше не нужен, отключите его на странице OPKG веб-панели роутера (команда no opkg disk).')) : null));
  };
  return settingsBlock(tx('Удаление'), tx('Снимает всё, что appquota сделал на роутере, удаляет публикацию KeenDNS, файлы программы, настройки и историю.'),
    h('button', { class: 'btn danger solid', onclick: remove }, tx('Удалить appquota')));
}

const REPO_URL = 'https://github.com/diaskooo/app-quota-keenetic';

function viewAbout() {
  const ext = (href, text) => h('a', { href, target: '_blank', rel: 'noopener' }, text);
  const feature = (name, text) => h('li', {}, h('b', {}, name), ' ', text);
  return [
    h('div', { class: 'page-head' }, h('h1', {}, tx('О модуле'))),
    h('p', { class: 'page-desc' }, tx('appquota — суточные лимиты на приложения для устройств домашней сети на роутерах Keenetic и Netcraze: «YouTube — 2 часа в день», «игры — час в будни и три в выходные, с 15:00 до 21:00», «3 ГБ интернета в день, дальше — медленно».')),
    settingsBlock(tx('Возможности'), tx('В KeeneticOS есть блокировка приложений по расписанию, но нет лимита «N минут в день». appquota его добавляет.'),
      h('ul', { class: 'features' },
        feature(tx('Лимит времени'), tx('на приложение или категорию (видео, игры, соцсети) — отдельно для будней и выходных.')),
        feature(tx('Лимит трафика'), tx('в день — например, «2 ГБ на загрузки игр».')),
        feature(tx('Разрешённые часы'), tx('— например, игры только с 15:00 до 21:00.')),
        feature(tx('Блокировка или замедление.'), tx('Когда лимит исчерпан, приложение блокируется. Вместо блокировки можно замедлить интернет устройства — в том числе по лимиту всего трафика устройства.')),
        feature(tx('Приоритеты по расписанию'), tx('— в рабочие часы видео получает низкий приоритет IntelliQoS во всей сети.')),
        feature(tx('Ручное управление на сегодня:'), tx('+15/30/60 минут, +500 МБ/1 ГБ, заблокировать или разрешить до конца дня, пауза.')),
        feature(tx('История и трафик:'), tx('минуты и трафик по дням за срок до 90 дней, трафик по устройствам, приложениям и категориям.')),
        feature(tx('Журнал:'), tx('когда за последние 7 дней срабатывали правила и расписания приоритетов, почему и когда сняты.')),
        feature(tx('Режим наблюдения:'), tx('сначала только считает и показывает, что сделал бы, и лишь потом блокирует.')))),
    settingsBlock(tx('Как это работает'), tx('Раз в 5 минут appquota читает поминутную статистику службы классификации трафика роутера (NTCE). Минута засчитывается, если приложение передало за неё больше порога (по умолчанию 512 КБ): фоновые запросы лимит не тратят. Для блокировки appquota добавляет устройству профиль «Фильтра приложений» aq_<mac>. Ваши собственные профили, лимиты скорости и приоритеты он не трогает или возвращает в исходное состояние.')),
    settingsBlock(tx('Проект'), tx('Неофициальный проект, не связан с Keenetic и Netcraze; техподдержка производителя по внешним пакетам не консультирует. Вопросы, ошибки и предложения — в Issues на GitHub.'),
      h('dl', { class: 'kv' },
        S.system ? [h('dt', {}, tx('Версия')), h('dd', {}, S.system.version)] : null,
        h('dt', {}, tx('Исходный код')), h('dd', {}, ext(REPO_URL, 'github.com/diaskooo/app-quota-keenetic')),
        h('dt', {}, tx('Лицензия')), h('dd', {}, ext(REPO_URL + '/blob/main/LICENSE', 'MIT'))),
      h('div', { class: 'actions' },
        h('a', { class: 'btn primary', href: REPO_URL + '/issues/new', target: '_blank', rel: 'noopener' }, tx('Создать issue')),
        h('a', { class: 'btn', href: REPO_URL, target: '_blank', rel: 'noopener' }, tx('Открыть репозиторий')))),
  ];
}

function viewSettings() {
  const st = S.status, dg = S.diag || {};
  if (!S.sform || !settingsDirty(S.sform)) S.sform = settingsForm(); // a clean form follows the saved config
  const f = S.sform;
  const kv = pairs => h('dl', { class: 'kv' }, pairs.filter(p => p[1] != null && p[1] !== '').map(([k, v]) => [h('dt', {}, k), h('dd', {}, v)]));
  const kb = n => n ? (n / 1024).toFixed(1) + tx(' МБ') : null;
  return [
    h('div', { class: 'page-head' }, h('h1', {}, tx('Настройки'))),
    ...banners(),
    modeBlock(),
    settingsBlock(tx('Пауза'), tx('Снять все блокировки, продолжая считать время.'),
      h('button', {
        class: 'btn' + (st.paused ? ' primary' : ''),
        onclick: () => action('/api/pause', { paused: !st.paused }, st.paused ? tx('Блокировки снова действуют') : tx('Пауза включена')),
      }, st.paused ? tx('Возобновить') : tx('Поставить на паузу'))),
    settingsBlock(tx('Учёт'), null,
      ntceButton(),
      field(tx('Опрашивать роутер'), h('select', { onchange: e => { f.poll = +e.target.value; syncSaveBar(); } },
        [60, 120, 300, 600].map(v => h('option', { value: v, selected: v === f.poll ? 'selected' : null }, tx('раз в {0} мин', v / 60)))),
      tx('Чаще — точнее момент блокировки, но больше нагрузка на роутер.')),
      field(tx('Минута считается активной от, КБ'), h('input', {
        type: 'number', min: 1, step: 64, value: f.thr, oninput: e => { f.thr = parseInt(e.target.value, 10) || 0; syncSaveBar(); },
      }), tx('Фоновые запросы приложения меньше порога не тратят лимит. По умолчанию 512 КБ.')),
      checkItem(tx('Включать службу классификации трафика, если роутер её выключил'), tx('Не чаще раза в час.'),
        { checked: f.rec, onchange: e => { f.rec = e.target.checked; syncSaveBar(); } })),
    lanBlock(f),
    rciBlock(),
    publishBlock(),
    qosBlock(),
    updateBlock(),
    settingsBlock(tx('Диагностика'), null,
      kv([
        [tx('Версия'), st.version], [tx('Режим'), st.mode === 'run' ? tx('блокировка (run)') : tx('наблюдение (dry-run)')],
        [tx('Запущен'), fmtTime(st.started_at)], [tx('Последний опрос'), fmtTime(st.last_poll)], [tx('Опросов'), String(st.polls)],
        [tx('Аптайм роутера'), fmtUptime(st.router_uptime)], [tx('Часы'), st.clock_synced ? tx('синхронизированы') : tx('НЕ синхронизированы')],
        [tx('Служба NTCE'), !st.ntce.service_enabled ? tx('ВЫКЛЮЧЕНА') : !st.ntce.stats_enabled ? tx('работает, статистика ВЫКЛЮЧЕНА') : tx('работает, устройств в базе: {0}', st.ntce.database_hosts)],
        [tx('Память сервиса'), kb(dg.rss_kb)], [tx('Свободно на роутере'), dg.mem_available_kb ? tx('{0} из {1}', kb(dg.mem_available_kb), kb(dg.mem_total_kb)) : null],
        [tx('Доступ к роутеру'), rciAccessText(st.rci)],
        [tx('Ошибка опроса'), tsrv(st.last_error)], [tx('Ошибка блокировки'), tsrv(st.enforce_error)],
      ]),
      (st.pending_commands || []).length ? [h('p', { class: 'block-desc' }, tx('Команды, которые выполнились бы в режиме run:')), h('pre', {}, st.pending_commands.join('\n'))] : null),
    settingsBlock(tx('Сеанс'), S.login ? tx('Вы вошли как {0}.', S.login) : tx('Вход выполнен.'),
      field(tx('Язык'), langSelect()),
      h('button', { class: 'btn', onclick: logout }, tx('Выйти'))),
    settingsBlock(tx('Отключение'), tx('Снимает все блокировки и удаляет профили appquota с роутера, возвращает прежние лимиты скорости устройств и приоритеты приложений. Собственные профили фильтра не меняются. Сервис перестанет блокировать до переустановки.'),
      h('button', {
        class: 'btn danger solid', disabled: st.uninstalled, onclick: () => {
          if (confirm(tx('Снять все блокировки и отключить сервис? Вернуть можно только переустановкой.'))) action('/api/uninstall', {}, tx('Сервис отключён, профили удалены'));
        },
      }, tx('Отключить и удалить профили'))),
    removeBlock(),
    // the panel's save bar: pinned to the bottom while the form has unsaved changes
    h('div', { class: 'savebar', id: 'savebar', hidden: !settingsDirty(f) },
      h('div', { class: 'err', role: 'alert' }, f.err),
      h('button', { class: 'btn primary', onclick: saveSettings }, tx('Сохранить')),
      h('button', { class: 'btn', onclick: () => { S.sform = null; render(); } }, tx('Отменить'))),
  ];
}

// ---------- sign-in ----------
function signedOut() { return document.body.classList.contains('signin'); }

function showLogin(msg) {
  if (signedOut()) return;
  closeModal(); // a dialog is in the top layer and would cover the sign-in form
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
  if (!user.value.trim() || !pass.value) { err.textContent = tx('Введите имя пользователя и пароль'); (user.value.trim() ? pass : user).focus(); return; }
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

function eyeLabel() {
  const b = document.getElementById('login-eye');
  b.setAttribute('aria-label', b.getAttribute('aria-pressed') === 'true' ? tx('Скрыть пароль') : tx('Показать пароль'));
}

document.getElementById('login-eye').addEventListener('click', e => {
  const b = e.currentTarget, pass = document.getElementById('login-pass'), show = pass.type === 'password';
  pass.type = show ? 'text' : 'password';
  b.setAttribute('aria-pressed', String(show));
  eyeLabel();
  pass.focus();
});

// the language is chosen on the sign-in form and in «Настройки» → «Сеанс»; it is kept in this browser
function langSelect() {
  return h('select', { onchange: e => applyLang(e.target.value) },
    LANG_NAMES.map(([v, name]) => h('option', { value: v, lang: v, selected: v === LANG ? 'selected' : null }, name)));
}
function applyLang(lang) {
  setLang(lang);
  eyeLabel();
  document.getElementById('login-err').textContent = ''; // a message of the other language
  renderHealth();
  render();
}
document.getElementById('login-lang').addEventListener('change', e => applyLang(e.target.value));

async function logout() {
  try {
    await api('POST', '/api/logout', {});
  } catch (e) {
    // 401: the session has already ended. Without an answer the session and its cookie are still valid: the page
    // must not look signed out on a shared device
    if (e.status !== 401) { toast(tx('Выход не выполнен: {0} — повторите', e.message), true); return; }
  }
  S.login = '';
  showLogin();
}

// ---------- start ----------
translateStatic();
eyeLabel();
document.getElementById('tabs').addEventListener('click', e => { const t = e.target.closest('button'); if (t) setTab(t.dataset.tab); });
window.addEventListener('hashchange', () => { const t = location.hash.slice(1); if (t && t !== S.tab) setTab(t); });
// charts are drawn for the page width: redraw them once the width has settled after a resize
let resizeTimer, lastWidth = window.innerWidth;
window.addEventListener('resize', () => {
  clearTimeout(resizeTimer);
  resizeTimer = setTimeout(() => {
    if (window.innerWidth === lastWidth) return; // a phone's keyboard or toolbar changes only the height
    lastWidth = window.innerWidth;
    if ((S.tab === 'history' || S.tab === 'traffic') && !signedOut()) render();
  }, 200);
});

async function start() {
  try {
    const [, , sess] = await Promise.all([loadStatus(), loadConfig(), api('GET', '/api/session')]);
    S.login = sess.login;
  } catch (e) {
    if (e.status === 401) return; // the sign-in form is shown; start() runs again after login
    document.getElementById('view').replaceChildren(h('div', { class: 'banner bad' }, tx('Сервис не отвечает: ') + e.message));
    setTimeout(start, 10000);
    return;
  }
  const t = location.hash.slice(1);
  setTab(['today', 'rules', 'groups', 'history', 'traffic', 'journal', 'settings', 'about'].includes(t) ? t : S.tab);
  if (S.started) return;
  S.started = true;
  setInterval(() => {
    if (document.hidden || signedOut()) return;
    if (S.tab === 'journal') { loadJournal(); return; }
    if (S.tab !== 'today' && S.tab !== 'settings') return;
    refreshStatus().catch(e => { if (e.status !== 401) toast(e.message, true); });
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
    if (S.tab === 'journal') { loadJournal(); return; }
    if (S.tab !== 'today' && S.tab !== 'settings') return;
    refreshStatus().catch(e => { if (e.status !== 401) toast(e.message, true); });
  });
}
start();
if ('serviceWorker' in navigator) navigator.serviceWorker.register('sw.js').catch(() => { /* http or private mode: works as a plain page */ });
