// xiaomi-sound — the panel: 3D speaker in the middle, controls around.
import { t, applyStatic, setLang, getLang, onLang } from './i18n.js';
import { fillIcons, setIcon } from './icons.js';
import { view, live, onChange, act, apiGet, apiPost, loadState, connect, detectAdmin } from './store.js';
import { synthFrame } from './ledsynth.js';
import { Equalizer, ColorWheel, EQ_FREQS } from './widgets.js';

const $ = (id) => document.getElementById(id);
const app = $('app');
let speaker = null;

// Local copies of the hub's EQ presets, only to show a preset at once (the
// hub's own curve arrives with the next state). Keep in step with the hub.
const EQ_PRESETS = {
  flat: [0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
  bass: [6, 5, 3.5, 1.5, 0, 0, 0, 0.5, 1, 1],
  voice: [-3, -2, -1, 0.5, 2, 3.5, 3.5, 2, 0, -1],
  night: [-5, -4, -2.5, -1, 0, 0.5, 0.5, -0.5, -2, -3],
};
const EFFECTS = [
  ['rainbow', 'linear-gradient(90deg,#ff3b30,#ffcc00,#34c759,#007aff,#af52de)'],
  ['breathe', 'linear-gradient(90deg,rgba(10,132,255,.15),#0a84ff,rgba(10,132,255,.15))'],
  ['music', 'linear-gradient(90deg,#ff2d55 0 20%,transparent 20% 30%,#ff9500 30% 55%,transparent 55% 65%,#ff2d55 65%)'],
  ['fire', 'linear-gradient(90deg,#ff3b00,#ff9500,#ff5e00,#ffb300)'],
  ['candle', 'linear-gradient(90deg,#ff8c28,#ffb35c,#ff8c28)'],
  ['volume', 'linear-gradient(90deg,#fff 0 60%,rgba(127,127,127,.3) 60%)'],
];
const COLOR_EFFECTS = new Set(['breathe', 'music', 'volume']);
const SWATCHES = ['#ffffff', '#ffb35c', '#ff3b30', '#ff9500', '#34c759', '#30b0c7', '#007aff', '#af52de'];

// ---------- helpers ----------
let toastTimer = null;
let lastToast = '';
function toast(msg) {
  const el = $('toast');
  if (msg === lastToast && !el.hidden) return;
  lastToast = msg;
  el.textContent = msg;
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (el.hidden = true), 3500);
}
const fail = (key) => (err) => toast(err && err.status === 503 ? t('err.offline') : t(key));

// Send at most every `ms` while dragging; the final value always goes.
function sender(fn, ms = 160) {
  let last = 0;
  let timer = null;
  let pending = null;
  return (v, final) => {
    pending = v;
    const now = performance.now();
    clearTimeout(timer);
    if (final || now - last >= ms) {
      last = now;
      fn(pending);
    } else {
      timer = setTimeout(() => {
        last = performance.now();
        fn(pending);
      }, ms - (now - last));
    }
  };
}

function setChecked(group, value) {
  group.querySelectorAll('[role="radio"]').forEach((b) => {
    const on = b.dataset.value === String(value);
    b.setAttribute('aria-checked', on ? 'true' : 'false');
    b.tabIndex = on ? 0 : -1;
  });
  if (!group.querySelector('[aria-checked="true"]')) {
    const first = group.querySelector('[role="radio"]');
    if (first) first.tabIndex = 0;
  }
}
// arrow keys move inside a radio group
function radioKeys(group, onPick) {
  group.addEventListener('keydown', (ev) => {
    const items = [...group.querySelectorAll('[role="radio"]')];
    const i = items.indexOf(document.activeElement);
    if (i < 0) return;
    let j = -1;
    if (ev.key === 'ArrowRight' || ev.key === 'ArrowDown') j = (i + 1) % items.length;
    if (ev.key === 'ArrowLeft' || ev.key === 'ArrowUp') j = (i - 1 + items.length) % items.length;
    if (j < 0) return;
    ev.preventDefault();
    items[j].focus();
    onPick(items[j].dataset.value);
  });
  group.addEventListener('click', (ev) => {
    const b = ev.target.closest('[role="radio"]');
    if (b && group.contains(b)) onPick(b.dataset.value);
  });
}
const sliderFill = (el) => {
  const p = ((el.value - el.min) / (el.max - el.min)) * 100;
  el.style.setProperty('--p', `${p}%`);
};
const busy = new Set(); // controls being dragged right now
function holdWhileDragging(el) {
  el.addEventListener('pointerdown', () => busy.add(el));
  const done = () => setTimeout(() => busy.delete(el), 400);
  el.addEventListener('pointerup', done);
  el.addEventListener('pointercancel', done);
  el.addEventListener('blur', done);
}

// ---------- devices (players) ----------
// The hub lists the sound devices (GET /api/state "players", SSE "players"): the
// Xiaomi itself (kind "native": the full panel) and others through Home
// Assistant (kind "ha": now playing, volume, transport, play together).
const MODEL_NAMES = { xiaomi_oh2p: 'Xiaomi Smart Speaker Pro', homepod_mini: 'HomePod mini' };
let sel = initialSel(); // selected player id
let selResolved = false;
function players() {
  const v = view();
  return (v && Array.isArray(v.players) && v.players) || [];
}
function playerIdx(id) {
  return players().findIndex((p) => p.id === id);
}
function current() {
  return players().find((p) => p.id === sel) || null;
}
function nativePlayer() {
  return players().find((p) => p.kind === 'native') || null;
}
function isNative() {
  const p = current();
  return !p || p.kind === 'native';
}
const hasFeat = (p, f) => !!(p && Array.isArray(p.features) && p.features.includes(f));
function initialSel() {
  const h = decodeURIComponent(location.hash.slice(1));
  if (h) return h;
  try {
    return localStorage.getItem('xs-device') || '';
  } catch {
    return '';
  }
}
function resolveSel() {
  const list = players();
  if (!list.length) return;
  if (!list.some((p) => p.id === sel)) sel = (nativePlayer() || list[0]).id;
  if (!selResolved) {
    selResolved = true;
    applyDeviceModel(false);
  }
}
function selectDevice(id, { animate = true } = {}) {
  if (!players().some((p) => p.id === id)) return;
  sel = id;
  try {
    localStorage.setItem('xs-device', id);
  } catch {}
  const hash = '#' + encodeURIComponent(id);
  if (location.hash !== hash) history.replaceState(null, '', hash);
  applyDeviceModel(animate);
  renderAll();
}
function modelKeyOf(p) {
  if (!p || p.kind === 'native') return 'xiaomi_oh2p';
  return 'homepod_mini'; // the only other model drawn so far
}
function applyDeviceModel(animate) {
  if (!speaker) return;
  const p = current();
  const key = modelKeyOf(p);
  const dev = speaker.devices[key];
  if (!dev) return;
  if (dev.setFinish && p && p.color && dev.finish !== p.color) dev.setFinish(p.color);
  if (speaker.active !== key) speaker.showDevice(key, { animate });
}
const failHA = (key) => (err) => toast(err && err.status === 503 ? t('err.ha') : t(key));
const pPath = (k) => `players.${playerIdx(sel)}.${k}`;
function playerAct(action, body, values, opts) {
  return act(`api/players/${encodeURIComponent(sel)}/${action}`, body, values, opts);
}
const sendPlayerVolume = sender((level) =>
  playerAct('volume', { level }, { [pPath('volume')]: level }).catch(failHA('err.volume'))
);
function playerToggle() {
  const p = current();
  if (!p) return;
  const playing = p.state === 'playing';
  playerAct(playing ? 'pause' : 'play', {}, { [pPath('state')]: playing ? 'paused' : 'playing' }, { coalesce: false }).catch(
    failHA('err.media')
  );
}
function onPlayButton() {
  if (isNative()) togglePlay();
  else playerToggle();
}

function renderSwitcher() {
  const list = players();
  const nav = $('devices');
  nav.hidden = list.length < 2;
  if (nav.hidden) return;
  const key = list.map((p) => `${p.id}\u0000${p.model}`).join('|');
  if (nav.dataset.key !== key) {
    nav.textContent = '';
    for (const p of list) {
      const b = document.createElement('button');
      b.type = 'button';
      b.className = 'dev';
      b.setAttribute('role', 'radio');
      b.dataset.value = p.id;
      b.innerHTML =
        '<span class="dev-ic"><span data-icon=""></span><span class="dev-dot"></span></span>' +
        '<span class="dev-text"><span class="dev-name"></span><span class="dev-sub"><span class="dev-eq" aria-hidden="true"><i></i><i></i><i></i></span><span class="dev-sub-t"></span></span></span>';
      b.querySelector('[data-icon]').dataset.icon = p.model === 'homepod_mini' ? 'devHomePod' : p.kind === 'native' ? 'devXiaomi' : 'devSpeaker';
      nav.appendChild(b);
    }
    nav.dataset.key = key;
    fillIcons(nav);
  }
  const v = view();
  const hubDown = live.conn === 'nohub';
  for (const b of nav.children) {
    const p = list.find((x) => x.id === b.dataset.value);
    if (!p) continue;
    const online = !hubDown && (p.kind === 'native' ? live.conn !== 'offline' && p.online : p.online && v.ha_players !== false);
    const playing = online && p.state === 'playing';
    b.classList.toggle('is-online', online);
    b.classList.toggle('is-playing', playing);
    b.querySelector('.dev-name').textContent = p.room && p.kind !== 'native' ? `${p.name}` : p.name;
    const sub = !online
      ? t('dev.offline')
      : playing
        ? (p.group || []).length > 1
          ? t('dev.together')
          : t('dev.playing')
        : p.state === 'paused'
          ? t('dev.paused')
          : p.room || t('conn.online');
    b.querySelector('.dev-sub-t').textContent = sub;
    b.setAttribute('aria-label', [p.name, p.room, sub].filter(Boolean).join(', '));
  }
  setChecked(nav, sel);
}

function renderStage() {
  const p = current();
  const native = isNative();
  $('stage-name').textContent = native
    ? MODEL_NAMES.xiaomi_oh2p
    : [MODEL_NAMES[p.model] || p.name, p.room].filter(Boolean).join(' · ');
  const coarse = matchMedia('(pointer: coarse)').matches;
  const hk = native ? (coarse ? 'stage.hintTouch' : 'stage.hint') : coarse ? 'stage.hintHPTouch' : 'stage.hintHP';
  const hint = $('stage-hint');
  if (hint.dataset.i18n !== hk) {
    hint.dataset.i18n = hk;
    hint.textContent = t(hk);
  }
  const title = $('stage-title');
  title.dataset.i18n = native ? 'stage.title' : 'stage.titleHP';
  title.textContent = t(title.dataset.i18n);
  // the HomePod model mirrors its player
  const hp = speaker && speaker.devices.homepod_mini;
  if (hp && !native && p) {
    hp.setState({ playing: p.state === 'playing', volume: p.volume, muted: p.muted, online: p.online && live.conn !== 'nohub' });
  }
}

// ---------- play together (Music Assistant groups) ----------
const pendingGroup = new Map(); // player id → { on, until }
function renderGroup() {
  const v = view();
  const card = $('card-group');
  const list = players();
  const me = current() || nativePlayer();
  if (!v || !me || list.length < 2) {
    card.hidden = true;
    return;
  }
  const can = hasFeat(me, 'group');
  // the Xiaomi shows the card only when it can group; HA players always (with a note)
  card.hidden = me.kind === 'native' && !can && v.ha_players !== false;
  if (card.hidden) return;
  const group = Array.isArray(me.group) ? me.group : [];
  $('group-note').textContent = group.length > 1 ? t('dev.together') : '';
  const box = $('group-list');
  const others = list.filter((o) => o.id !== me.id && hasFeat(o, 'group'));
  let msg = '';
  if (v.ha_players === false || !me.online) msg = v.ha_players === false ? t('group.noHA') : t('offline.device', me.name);
  else if (!can || !others.length) msg = t('group.none');
  if (msg) {
    box.dataset.key = '';
    box.textContent = '';
    const pEl = document.createElement('p');
    pEl.className = 'group-empty';
    pEl.textContent = msg;
    box.appendChild(pEl);
    return;
  }
  const key = others.map((o) => o.id).join('|');
  if (box.dataset.key !== key) {
    box.textContent = '';
    for (const o of others) {
      const row = document.createElement('label');
      row.className = 'row';
      row.innerHTML =
        '<span class="dev-row-ic"><span data-icon=""></span></span><span class="row-body"><span class="row-title"></span><span class="row-sub"></span></span>' +
        '<span class="switch"><input type="checkbox" role="switch"><span class="switch-track"></span></span>';
      row.querySelector('[data-icon]').dataset.icon = o.model === 'homepod_mini' ? 'devHomePod' : o.kind === 'native' ? 'devXiaomi' : 'devSpeaker';
      row.querySelector('input').dataset.id = o.id;
      box.appendChild(row);
    }
    box.dataset.key = key;
    fillIcons(box);
  }
  const now = performance.now();
  for (const row of box.children) {
    const inp = row.querySelector('input');
    if (!inp) continue;
    const o = others.find((x) => x.id === inp.dataset.id);
    let on = group.includes(o.id);
    const pend = pendingGroup.get(o.id);
    if (pend && (now > pend.until || pend.on === on)) pendingGroup.delete(o.id);
    else if (pend) on = pend.on;
    inp.checked = on;
    inp.disabled = !o.online && !on;
    row.querySelector('.row-title').textContent = [o.name, o.room].filter(Boolean).join(' · ');
    row.querySelector('.row-sub').textContent = !o.online
      ? t('group.offline')
      : on
        ? group[0] === o.id
          ? `${t('dev.together')} · ${t('group.leader')}`
          : t('dev.together')
        : t('group.alone');
  }
}
function onGroupToggle(e) {
  const inp = e.target.closest('input[data-id]');
  if (!inp) return;
  const me = current() || nativePlayer();
  const oid = inp.dataset.id;
  const on = inp.checked;
  pendingGroup.set(oid, { on, until: performance.now() + 6000 });
  renderGroup();
  let req;
  if (on) {
    const g = Array.isArray(me.group) && me.group.length > 1 ? me.group : [me.id];
    const leader = g[0];
    const members = [...g, oid].filter((x, i, a) => x !== leader && a.indexOf(x) === i);
    req = apiPost(`api/players/${encodeURIComponent(leader)}/group`, { with: members });
  } else {
    req = apiPost(`api/players/${encodeURIComponent(oid)}/ungroup`);
  }
  req.catch((err) => {
    pendingGroup.delete(oid);
    renderGroup();
    toast(err && err.status === 503 ? t('err.ha') : t('err.group'));
  });
}

function renderInfo() {
  const p = current();
  const dl = $('info');
  dl.textContent = '';
  if (!p || p.kind === 'native') return;
  const rows = [
    ['info.room', p.room],
    ['info.model', MODEL_NAMES[p.model] || p.model],
    ['info.color', p.color ? t('color.' + p.color) : ''],
    ['info.source', p.app || (p.source === 'music_assistant' ? t('media.viaMA') : p.source ? t('media.viaHA') : '')],
    ['info.link', t('info.linkVal')],
  ];
  for (const [k, val] of rows) {
    if (!val) continue;
    const dt = document.createElement('dt');
    dt.textContent = t(k);
    const dd = document.createElement('dd');
    dd.textContent = val;
    dl.append(dt, dd);
  }
}

// ---------- theme ----------
const THEMES = ['auto', 'light', 'dark'];
function currentTheme() {
  const a = document.documentElement.getAttribute('data-theme');
  return a === 'light' || a === 'dark' ? a : 'auto';
}
function applyTheme(mode) {
  const root = document.documentElement;
  if (mode === 'auto') root.removeAttribute('data-theme');
  else root.setAttribute('data-theme', mode);
  try {
    if (mode === 'auto') localStorage.removeItem('xs-theme');
    else localStorage.setItem('xs-theme', mode);
  } catch {}
  document.querySelectorAll('meta[data-theme-color]').forEach((m) => {
    const own = m.dataset.themeColor;
    m.setAttribute('media', mode === 'auto' ? `(prefers-color-scheme: ${own})` : own === mode ? 'all' : 'not all');
  });
  const btn = $('theme-btn');
  setIcon(btn, mode === 'auto' ? 'themeAuto' : mode === 'light' ? 'themeLight' : 'themeDark');
  btn.dataset.i18nAria = `theme.${mode}`;
  btn.setAttribute('aria-label', t(`theme.${mode}`));
  syncModelBg();
}
function syncModelBg() {
  if (!speaker) return;
  const c = getComputedStyle($('stage')).getPropertyValue('--stage-model-bg').trim() || '#ffffff';
  speaker.setBackground(c);
}

// ---------- the 3D model ----------
async function initModel() {
  const box = $('stage-canvas');
  let mod;
  try {
    mod = await import('./speaker3d.js');
  } catch (e) {
    console.error(e);
    $('stage-fallback').hidden = false;
    return;
  }
  if (!mod.webglAvailable()) {
    $('stage-fallback').hidden = false;
    return;
  }
  const lowPower = matchMedia('(pointer: coarse)').matches || (navigator.hardwareConcurrency || 8) <= 4;
  try {
    speaker = new mod.Speaker3D(box, { onButton: modelButton, onHover: modelHover, onBandClick: bandClick, lowPower });
  } catch (e) {
    console.error(e);
    $('stage-fallback').hidden = false;
    return;
  }
  window.__speaker = speaker; // for tests / dev
  try {
    const hpMod = await import('./homepod3d.js');
    speaker.addDevice('homepod_mini', new hpMod.HomePodModel({ renderer: speaker.renderer, reduceMotion: speaker.reduceMotion }));
  } catch (e) {
    console.error(e);
  }
  syncModelBg();
  if (selResolved) applyDeviceModel(false);
  box.addEventListener('pointerdown', hideHint, { once: true });
  renderAll();
}

function hideHint() {
  $('stage-hint').classList.add('is-gone');
  try {
    localStorage.setItem('xs-hint', '1');
  } catch {}
}

function zoneLabel(z) {
  const v = view();
  if (z === 'mic') return v && v.device.mic_muted ? t('zone.micOn') : t('zone.micOff');
  return t('zone.' + z);
}
function modelHover(z, x, y) {
  const tip = $('tip');
  if (!z || matchMedia('(pointer: coarse)').matches) {
    tip.hidden = true;
    return;
  }
  tip.textContent = zoneLabel(z);
  tip.style.left = `${x}px`;
  tip.style.top = `${y}px`;
  tip.hidden = false;
}
function bandClick() {
  const card = $('card-light');
  card.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  card.animate([{ boxShadow: '0 0 0 3px var(--accent)' }, { boxShadow: '0 0 0 0 transparent' }], { duration: 1200 });
}
function modelButton(zone, phase) {
  const v = view();
  if (!isNative()) {
    const p = current();
    const conn = effConn();
    if (!v || conn !== 'online') {
      if (phase === 'press') toast(conn === 'nohub' ? t('offline.hub') : v && v.ha_players === false ? t('err.ha') : t('offline.device', p.name));
      return;
    }
    if (zone === 'up' || zone === 'down') {
      if (phase === 'release') return;
      setVolume(Math.max(0, Math.min(100, (p.volume || 0) + (zone === 'up' ? 5 : -5))), true);
    } else if (zone === 'play' && phase === 'release') playerToggle();
    return;
  }
  if (!v || app.dataset.conn === 'offline' || app.dataset.conn === 'nohub') {
    if (phase === 'press') toast(t(app.dataset.conn === 'nohub' ? 'offline.hub' : 'err.offline'));
    return;
  }
  const d = v.device;
  if (zone === 'up' || zone === 'down') {
    if (phase === 'release') return;
    setVolume(Math.max(0, Math.min(100, (d.volume || 0) + (zone === 'up' ? 5 : -5))), true);
  } else if (phase === 'release') {
    if (zone === 'play') togglePlay();
    else if (zone === 'mic') setMic(!d.mic_muted);
  }
}

// ---------- actions ----------
let volFlashUntil = 0;
function setVolume(level, final) {
  volFlashUntil = performance.now() + 1400;
  if (isNative()) sendVolume(level, final);
  else sendPlayerVolume(level, final);
}
const sendVolume = sender((level) =>
  act('api/volume', { level }, { 'device.volume': level }).catch(fail('err.volume'))
);
function togglePlay() {
  const ap = view().device.airplay || {};
  const action = ap.playing ? 'pause' : 'play';
  act('api/media', { action }, { 'device.airplay.playing': !ap.playing }, { coalesce: false }).catch(fail('err.media'));
}
function setMic(muted) {
  act('api/mic', { muted }, { 'device.mic_muted': muted }).catch(fail('err.mic'));
}
// LED changes are merged while throttled, so a quick colour + brightness
// pair is never lost.
let ledPatch = {};
const sendLedNow = (patch) => {
  const cur = view().device.led || {};
  const next = { ...cur, ...patch };
  if (next.mode !== 'pixels') delete next.leds;
  return act('api/led', next, { 'device.led': next }).catch(fail('err.led'));
};
const sendLedThrottled = sender(() => {
  const p = ledPatch;
  ledPatch = {};
  sendLedNow(p);
}, 180);
function setLed(patch, final = true) {
  ledPatch = { ...ledPatch, ...patch };
  sendLedThrottled(null, final);
}
const sendEq = sender((bands) =>
  act('api/eq', { bands }, { 'device.eq': bands, eq_preset: 'custom' }).catch(fail('err.eq'))
);

// ---------- static UI ----------
function buildUI() {
  // language
  const langSw = $('lang-switch');
  setChecked(langSw, getLang());
  radioKeys(langSw, (l) => {
    setLang(l);
    setChecked(langSw, l);
  });
  onLang(() => {
    eq.relabel();
    applyTheme(currentTheme());
    renderAll();
  });
  // theme
  $('theme-btn').addEventListener('click', () => applyTheme(THEMES[(THEMES.indexOf(currentTheme()) + 1) % 3]));
  matchMedia('(prefers-color-scheme: dark)').addEventListener('change', syncModelBg);

  // hint (the text follows the device: renderStage)
  try {
    if (localStorage.getItem('xs-hint')) $('stage-hint').classList.add('is-gone');
  } catch {}

  // volume
  const vol = $('vol');
  holdWhileDragging(vol);
  vol.addEventListener('input', () => {
    sliderFill(vol);
    setVolume(+vol.value, false);
  });
  vol.addEventListener('change', () => setVolume(+vol.value, true));
  $('btn-mute').addEventListener('click', () => {
    if (!isNative()) {
      const m = !(current() || {}).muted;
      playerAct('mute', { on: m }, { [pPath('muted')]: m }).catch(failHA('err.mute'));
      return;
    }
    const m = !view().device.muted;
    act('api/mute', { on: m }, { 'device.muted': m }).catch(fail('err.mute'));
  });

  // media
  $('btn-play').addEventListener('click', onPlayButton);
  document.querySelectorAll('[data-media]').forEach((b) =>
    b.addEventListener('click', () => {
      if (!isNative()) playerAct(b.dataset.media, {}, {}, { coalesce: false }).catch(failHA('err.media'));
      else act('api/media', { action: b.dataset.media }, {}, { coalesce: false }).catch(fail('err.media'));
    })
  );

  // devices
  radioKeys($('devices'), (id) => selectDevice(id));
  addEventListener('hashchange', () => {
    const id = decodeURIComponent(location.hash.slice(1));
    if (id && id !== sel) selectDevice(id);
  });
  $('group-list').addEventListener('change', onGroupToggle);
  // the speaker-only cards go dim with the speaker; the HA cards follow their device
  $('card-group').classList.add('needs-device');
  $('np-img').addEventListener('error', () => ($('np-img').hidden = true));
  $('np-img').addEventListener('load', () => ($('np-img').hidden = false));

  // voice
  const sayText = $('say-text');
  const sayBtn = $('say-send');
  const syncSay = () => (sayBtn.disabled = !sayText.value.trim());
  sayText.addEventListener('input', syncSay);
  syncSay();
  $('say-form').addEventListener('submit', (ev) => {
    ev.preventDefault();
    const text = sayText.value.trim();
    if (!text) return;
    // a question to the assistant: the hub shows both bubbles (SSE) and the speaker says the answer
    sayText.value = '';
    syncSay();
    apiPost('api/ask', { text, lang: getLang() }).catch((e) => {
      sayText.value = text;
      syncSay();
      fail('err.say')(e);
    });
  });

  // lighting
  const modeSeg = $('light-mode');
  radioKeys(modeSeg, (m) => {
    const cur = view().device.led || {};
    const patch = { mode: m };
    if (m === 'effect' && !cur.effect) patch.effect = 'rainbow';
    if (m === 'solid' && !cur.color) patch.color = '#ffffff';
    if (m !== 'off' && !cur.brightness) patch.brightness = 160;
    setLed(patch);
  });
  const fx = $('effects');
  fx.innerHTML = EFFECTS.map(
    ([id, bg]) =>
      `<button type="button" class="effect" role="radio" data-value="${id}"><span class="effect-swatch" style="background:${bg}"></span><span data-i18n="fx.${id}"></span></button>`
  ).join('');
  radioKeys(fx, (e) => setLed({ mode: 'effect', effect: e }));
  const sw = $('swatches');
  sw.innerHTML = SWATCHES.map(
    (c) => `<button type="button" class="swatch" role="radio" data-value="${c}" style="background:${c}" aria-label="${c}"></button>`
  ).join('');
  radioKeys(sw, (c) => {
    const L = view().device.led || {};
    setLed(L.mode === 'effect' && COLOR_EFFECTS.has(L.effect) ? { color: c } : { mode: 'solid', color: c });
  });
  wheel = new ColorWheel($('wheel'), $('wheel-knob'), (hex, final) => {
    const L = view().device.led || {};
    setLed(L.mode === 'effect' && COLOR_EFFECTS.has(L.effect) ? { color: hex } : { mode: 'solid', color: hex }, final);
  });
  holdWhileDragging($('wheel'));
  const br = $('bright');
  holdWhileDragging(br);
  br.addEventListener('input', () => {
    sliderFill(br);
    setLed({ brightness: +br.value }, false);
  });
  br.addEventListener('change', () => setLed({ brightness: +br.value }, true));
  $('sw-showvoice').addEventListener('change', (e) => setLed({ show_voice: e.target.checked }));
  $('sw-showvol').addEventListener('change', (e) => setLed({ show_volume: e.target.checked }));
  $('sw-showmusic').addEventListener('change', (e) => setLed({ show_music: e.target.checked }));
  $('sw-showbt').addEventListener('change', (e) => setLed({ show_bt: e.target.checked }));

  // equaliser
  const pre = $('eq-presets');
  pre.innerHTML = Object.keys(EQ_PRESETS)
    .map((p) => `<button type="button" role="radio" data-value="${p}" data-i18n="preset.${p}"></button>`)
    .join('');
  radioKeys(pre, (name) =>
    act('api/eq/preset', { name }, { 'device.eq': EQ_PRESETS[name], eq_preset: name }).catch(fail('err.eq'))
  );
  $('eq-reset').addEventListener('click', () =>
    act('api/eq/preset', { name: 'flat' }, { 'device.eq': EQ_PRESETS.flat, eq_preset: 'flat' }).catch(fail('err.eq'))
  );
  eq = new Equalizer($('eq'), (bands, final) => sendEq(bands, final));
  $('amp').addEventListener('change', (e) => {
    const index = +e.target.value;
    act('api/amp', { index }, { 'device.amp_preset': index }).catch(fail('err.amp'));
  });

  // device
  $('sw-mic').addEventListener('change', (e) => setMic(!e.target.checked));
  $('sw-bt').addEventListener('change', (e) =>
    act('api/bt', { enabled: e.target.checked }, { 'device.bt.enabled': e.target.checked }).catch(fail('err.bt'))
  );
  const sendNight = (patch) => {
    const night = { ...(view().device.night || {}), ...patch };
    act('api/night', night, { 'device.night': night }).catch(fail('err.night'));
  };
  $('sw-night').addEventListener('change', (e) => sendNight({ enabled: e.target.checked }));
  $('night-start').addEventListener('change', (e) => e.target.value && sendNight({ start: e.target.value }));
  $('night-stop').addEventListener('change', (e) => e.target.value && sendNight({ stop: e.target.value }));

  // admin
  $('diag-refresh').addEventListener('click', loadDiag);
  $('btn-reboot').addEventListener('click', () => $('confirm-reboot').showModal());
  $('confirm-reboot').addEventListener('close', () => {
    if ($('confirm-reboot').returnValue !== 'ok') return;
    apiPost('api/reboot')
      .then(() => toast(t('admin.rebooting')))
      .catch(fail('err.reboot'));
  });

  // what needs the speaker online
  document
    .querySelectorAll(
      '#card-media .transport, #card-volume .vol-row, #card-voice .say, #card-light > :not(.card-h), #card-eq > :not(.card-h), #card-eq .card-h .link-btn, #card-device .group'
    )
    .forEach((el) => el.classList.add('needs-device'));

  // the LED preview bar
  $('ledbar').innerHTML = '<i></i>'.repeat(12);

  applyStatic();
  fillIcons();
}
let eq;
let wheel;

// ---------- rendering ----------
// The connection state of the selected device: the hub link first, then the
// speaker link (Xiaomi) or the player's own state (Home Assistant players).
function effConn() {
  const c = live.conn;
  if (isNative() || (c !== 'online' && c !== 'offline')) return c;
  const v = view();
  return current().online && !(v && v.ha_players === false) ? 'online' : 'offline';
}
function renderStatus() {
  const c = effConn();
  app.dataset.conn = c;
  app.dataset.kind = isNative() ? 'native' : 'ha';
  const v = view();
  const p = current();
  const haDown = !isNative() && v && v.ha_players === false;
  const st = $('status').querySelector('.status-text');
  st.textContent = c === 'offline' && !isNative() ? (haDown ? t('offline.ha') : t('conn.deviceOffline', p.name)) : t('conn.' + c);
  const off = c === 'offline' || c === 'nohub';
  $('stage-offline').hidden = !off;
  $('stage-offline').querySelector('.chip-text').textContent =
    c === 'nohub' ? t('offline.hub') : isNative() ? t('offline.speaker') : haDown ? t('offline.ha') : t('offline.device', p.name);
  document.querySelectorAll('.needs-device').forEach((el) => (el.inert = off));
  if (speaker) speaker.setOffline(live.conn === 'offline' || live.conn === 'nohub');
}

function renderMediaHA(p) {
  const active = !!(p.online && (p.state === 'playing' || p.state === 'paused') && (p.title || p.artist));
  $('np').classList.toggle('is-idle', !active);
  $('np-title').textContent = active ? p.title || p.album || '—' : t('media.idle');
  $('np-artist').textContent = active ? p.artist || '' : t('media.idleSubHA');
  $('np-album').textContent = active ? p.album || '' : '';
  $('np-title').title = active ? p.title || '' : '';
  $('np-artist').title = active ? p.artist || '' : '';
  $('media-source').textContent = active ? p.app || (p.source === 'music_assistant' ? t('media.viaMA') : t('media.viaHA')) : '';
  setCover(active && p.has_art ? `api/players/${encodeURIComponent(p.id)}/art?v=${encodeURIComponent(p.art_id || '')}` : '');
  const playing = p.state === 'playing';
  const btn = $('btn-play');
  setIcon(btn.firstElementChild, playing ? 'pause' : 'play');
  btn.setAttribute('aria-label', t(playing ? 'media.pause' : 'media.play'));
  btn.disabled = !hasFeat(p, 'transport');
  document.querySelectorAll('[data-media]').forEach((b) => (b.disabled = !active || !hasFeat(p, 'skip')));
}
function setCover(src) {
  const img = $('np-img');
  if (!src) {
    img.hidden = true;
    img.dataset.src = '';
    return;
  }
  if (img.dataset.src !== src) {
    img.dataset.src = src;
    img.src = src;
  }
}

function renderMedia(v) {
  if (!isNative()) return renderMediaHA(current());
  $('btn-play').disabled = false;
  const ap = v.device.airplay || {};
  const active = !!(ap.active && (ap.title || ap.artist));
  $('np').classList.toggle('is-idle', !active);
  $('np-title').textContent = active ? ap.title || ap.album || '—' : t('media.idle');
  $('np-artist').textContent = active ? ap.artist || '' : t('media.idleSub');
  $('np-album').textContent = active ? ap.album || '' : '';
  $('np-title').title = active ? ap.title || '' : '';
  $('np-artist').title = active ? ap.artist || '' : '';
  $('media-source').textContent = active ? (ap.client ? t('media.from', ap.client) : t('media.airplay')) : '';
  const img = $('np-img');
  const src = active ? live.coverURL || `api/cover?id=${encodeURIComponent(ap.cover_id || '')}` : '';
  if (!active) img.hidden = true;
  else if (img.dataset.src !== src) {
    img.dataset.src = src;
    img.src = src;
  }
  const playing = !!ap.playing;
  const btn = $('btn-play');
  setIcon(btn.firstElementChild, playing ? 'pause' : 'play');
  btn.setAttribute('aria-label', t(playing ? 'media.pause' : 'media.play'));
  document.querySelectorAll('[data-media]').forEach((b) => (b.disabled = !active));
  if (speaker) speaker.setPlaying(playing && active);
}

function renderVolume(v) {
  const d = isNative() ? v.device : current();
  const vol = $('vol');
  if (!busy.has(vol)) vol.value = d.volume ?? 0;
  sliderFill(vol);
  vol.style.setProperty('--fill-accent', d.muted ? 'var(--label-3)' : 'var(--accent)');
  $('vol-value').textContent = d.muted ? t('volume.muted') : String(d.volume ?? '—');
  const m = $('btn-mute');
  m.setAttribute('aria-pressed', d.muted ? 'true' : 'false');
  m.setAttribute('aria-label', t(d.muted ? 'volume.unmute' : 'volume.mute'));
  setIcon(m.firstElementChild, d.muted ? 'speakerSlash' : 'speaker');
}

function renderVoice(v) {
  const voice = v.voice || {};
  const phase = voice.phase || v.device.voice_phase || 'idle';
  const micOff = !!v.device.mic_muted;
  const ph = $('voice-phase');
  ph.dataset.phase = phase;
  ph.querySelector('.phase-text').textContent = micOff && phase === 'idle' ? t('phase.micOff') : t('phase.' + phase);
  const chip = $('voice-chip');
  chip.hidden = phase === 'idle' || app.dataset.conn !== 'online' || !isNative();
  chip.querySelector('.chip-text').textContent = t('phase.' + phase);
  chip.querySelector('.chip-dot').style.background =
    phase === 'thinking' ? 'var(--purple)' : phase === 'speaking' ? 'var(--success)' : phase === 'error' ? 'var(--destructive)' : '';
  $('mic-chip').hidden = !micOff || app.dataset.conn !== 'online' || !isNative();
  const req = $('voice-req');
  const rep = $('voice-rep');
  req.hidden = !voice.last_text;
  rep.hidden = !voice.last_reply;
  req.querySelector('.bubble-text').textContent = voice.last_text || '';
  rep.querySelector('.bubble-text').textContent = voice.last_reply || '';
  $('voice-empty').hidden = !!(voice.last_text || voice.last_reply);
}

function renderLight(v) {
  const L = v.device.led || { mode: 'off' };
  setChecked($('light-mode'), L.mode === 'pixels' ? '' : L.mode);
  const showFx = L.mode === 'effect';
  $('effects').hidden = !showFx;
  setChecked($('effects'), L.effect);
  const colorOn = L.mode === 'solid' || (L.mode === 'effect' && COLOR_EFFECTS.has(L.effect));
  $('colorbox').hidden = L.mode === 'off' || (L.mode === 'effect' && !colorOn) || L.mode === 'pixels';
  setChecked($('swatches'), (L.color || '').toLowerCase());
  wheel.set(L.color || '#ffffff');
  const br = $('bright');
  br.closest('.row-slider').hidden = L.mode === 'off';
  if (!busy.has(br)) br.value = L.brightness ?? 128;
  sliderFill(br);
  $('sw-showvoice').checked = L.show_voice !== false;
  $('sw-showvol').checked = !!L.show_volume;
  $('sw-showmusic').checked = L.show_music !== false;
  $('sw-showbt').checked = L.show_bt !== false;
  $('light-note').textContent =
    L.mode === 'off' ? '' : L.mode === 'pixels' ? t('light.pixels') : `${Math.round(((L.brightness ?? 0) / 255) * 100)} %`;
}

function presetOf(v) {
  if (v.eq_preset && v.eq_preset !== 'custom' && EQ_PRESETS[v.eq_preset]) return v.eq_preset;
  if (v.eq_preset === 'custom') return 'custom';
  const bands = v.device.eq || [];
  for (const [name, curve] of Object.entries(EQ_PRESETS)) {
    if (curve.every((x, i) => Math.abs(x - (bands[i] ?? 0)) < 0.26)) return name;
  }
  return 'custom';
}
function renderEq(v) {
  eq.set(v.device.eq || Array(10).fill(0));
  const p = presetOf(v);
  setChecked($('eq-presets'), p);
  $('eq-reset').disabled = (v.device.eq || []).every((x) => !x);
  const sel = $('amp');
  const names = v.device.amp_presets && v.device.amp_presets.length ? v.device.amp_presets : ['0', '1', '2'];
  const key = names.join('|');
  if (sel.dataset.key !== key) {
    sel.innerHTML = names.map((n, i) => `<option value="${i}"></option>`).join('');
    [...sel.options].forEach((o, i) => (o.textContent = names[i]));
    sel.dataset.key = key;
  }
  sel.value = String(v.device.amp_preset ?? 0);
}

function renderDevice(v) {
  const d = v.device;
  $('sw-mic').checked = !d.mic_muted;
  $('mic-sub').textContent = t(d.mic_muted ? 'device.micOff' : 'device.micOn');
  const bt = d.bt || {};
  $('sw-bt').checked = !!bt.enabled;
  $('bt-sub').textContent = !bt.enabled
    ? t('device.btOff')
    : bt.connected
      ? t('device.btConnected', bt.device || '?')
      : t('device.btOn');
  const n = d.night || {};
  $('sw-night').checked = !!n.enabled;
  $('night-sub').textContent = n.enabled ? t('device.nightOn', n.start || '22:00', n.stop || '07:00') : t('device.nightOff');
  $('night-times').hidden = !n.enabled;
  if (document.activeElement !== $('night-start')) $('night-start').value = n.start || '';
  if (document.activeElement !== $('night-stop')) $('night-stop').value = n.stop || '';
  const pr = $('presence-row');
  pr.hidden = d.presence === undefined || d.presence === null;
  $('presence-val').textContent = d.presence ? t('device.someone') : t('device.nobody');
}

function fmtDuration(s) {
  s = Math.max(0, Math.floor(s));
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  return [d && `${d} ${t('unit.d')}`, (d || h) && `${h} ${t('unit.h')}`, `${m} ${t('unit.m')}`].filter(Boolean).join(' ');
}
let diag = null;
function renderDiag() {
  $('card-admin').hidden = live.admin !== true;
  const dl = $('diag');
  if (!diag) {
    dl.innerHTML = '';
    return;
  }
  const v = view();
  const merged = { ...diag };
  if (v && v.device) {
    merged.uptime_s ??= v.device.uptime_s;
    merged.mem_free_kb ??= v.device.mem_free_kb;
    merged.firmware ??= v.device.firmware;
    merged.spkd_version ??= v.device.spkd_version;
  }
  const fmt = (k, val) => {
    if (typeof val === 'boolean') return t(val ? 'common.yes' : 'common.no');
    if (k === 'uptime_s') return fmtDuration(val);
    if (k === 'mem_free_kb') return `${(val / 1024).toFixed(1)} ${t('unit.mb')}`;
    if (k.endsWith('_ms')) return `${val} ${t('unit.ms')}`;
    if (val && typeof val === 'object') return JSON.stringify(val);
    return String(val);
  };
  dl.innerHTML = '';
  for (const [k, val] of Object.entries(merged)) {
    if (val === undefined || val === null || val === '') continue;
    const dt = document.createElement('dt');
    const label = t('diag.' + k);
    dt.textContent = label === 'diag.' + k ? k : label;
    const dd = document.createElement('dd');
    dd.textContent = fmt(k, val);
    dl.append(dt, dd);
  }
}
async function loadDiag() {
  try {
    diag = await apiGet('api/diag');
  } catch (e) {
    if (e.status === 403) live.admin = false;
    else toast(t('err.diag'));
  }
  renderDiag();
}

function renderAll() {
  resolveSel();
  renderStatus();
  const v = view();
  if (!v) return;
  if (selResolved) applyDeviceModel(false);
  renderSwitcher();
  renderStage();
  renderGroup();
  renderInfo();
  renderMedia(v);
  renderVolume(v);
  renderVoice(v);
  renderLight(v);
  renderEq(v);
  renderDevice(v);
  renderDiag();
}

// ---------- LEDs on the model and in the preview bar ----------
const bar = () => $('ledbar').children;
function showLeds(frame) {
  if (speaker) speaker.setLeds(frame);
  const b = bar();
  for (let i = 0; i < 12 && i < b.length; i++) b[i].style.background = frame[i] || '#000';
}
const t0 = performance.now();
function ledTick() {
  // real frames win; without them for 2.5 s, show an approximation
  if (performance.now() - live.ledAt > 2500) {
    const v = view();
    if (v) showLeds(synthFrame(v, (performance.now() - t0) / 1000, { volFlash: performance.now() < volFlashUntil && v.device.led?.show_volume }));
  }
}

// ---------- start ----------
function start() {
  buildUI();
  applyTheme(currentTheme());
  renderStatus();
  onChange((what) => {
    if (what === 'led') showLeds(live.leds);
    else if (what === 'conn') {
      renderStatus();
      renderAll();
    } else if (what === 'admin') {
      renderDiag();
    } else if (what && what.button) {
      const z = { vol_up: 'up', vol_down: 'down', play: 'play', mic: 'mic' }[what.button.key];
      if (z && speaker && what.button.action !== 'release') speaker.flash(z);
    } else renderAll();
  });
  setInterval(ledTick, 1000 / 15);
  initModel();
  loadState().then(async () => {
    connect();
    const d = await detectAdmin();
    if (d) diag = d;
    renderDiag();
  });
  setInterval(() => {
    if (live.admin && !document.hidden) loadDiag();
  }, 30000);
}

start();
