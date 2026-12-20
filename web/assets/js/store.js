// State, API calls and the live event stream.
//
// The server state (GET /api/state, SSE "state") is never edited in place by
// the UI. An action puts its value in an overlay keyed by a path; the view is
// server state + overlay. Success writes the value into the server state and
// drops the overlay entry; failure just drops it — that is the rollback.

const listeners = new Set();
let server = null; // hub State: { device, connected, voice, entities_ha, ... }
const overlay = new Map(); // path → { value, seq }
let seq = 0;
export const live = {
  conn: 'connecting', // connecting | online | reconnecting | offline (speaker) | nohub
  leds: null, // last LED frame (12 × "#rrggbb")
  ledAt: 0,
  admin: null, // null unknown, true/false
  coverURL: '',
};

export function onChange(f) {
  listeners.add(f);
}
function emit(what) {
  for (const f of listeners) f(what);
}

function getPath(obj, path) {
  return path.split('.').reduce((o, k) => (o == null ? undefined : o[k]), obj);
}
function setPath(obj, path, value) {
  const ks = path.split('.');
  let o = obj;
  for (let i = 0; i < ks.length - 1; i++) {
    if (o[ks[i]] == null || typeof o[ks[i]] !== 'object') o[ks[i]] = {};
    o = o[ks[i]];
  }
  o[ks[ks.length - 1]] = value;
}
const clone = (v) => (v == null ? v : JSON.parse(JSON.stringify(v)));

export function view() {
  if (!server) return null;
  if (!overlay.size) return server;
  const v = clone(server);
  for (const [p, e] of overlay) setPath(v, p, clone(e.value));
  return v;
}

export function get(path) {
  const v = view();
  return v ? getPath(v, path) : undefined;
}

// Normalise whatever the hub sends as "state": the hub State, or a bare
// device State (link.State) — tolerate both.
function normalise(data) {
  if (!data || typeof data !== 'object') return null;
  if ('device' in data) return data;
  return { ...(server || {}), device: data, connected: true };
}

function setServer(next) {
  server = next;
  if (server && !server.device) server.device = {};
  updateConn();
  emit('state');
}

// A state from the hub means the hub is reachable; "connected" says whether
// the speaker is.
function updateConn() {
  if (server) setConn(server.connected === false ? 'offline' : 'online');
}

function setConn(c) {
  if (live.conn !== c) {
    live.conn = c;
    emit('conn');
  }
}

// ---------- HTTP ----------
export class ApiError extends Error {
  constructor(status, msg) {
    super(msg || `HTTP ${status}`);
    this.status = status;
  }
}

async function request(method, path, body) {
  const ctl = new AbortController();
  const timer = setTimeout(() => ctl.abort(), 10000);
  try {
    const res = await fetch(path, {
      method,
      credentials: 'same-origin',
      headers: body ? { 'Content-Type': 'application/json' } : undefined,
      body: body ? JSON.stringify(body) : undefined,
      signal: ctl.signal,
      cache: 'no-store',
    });
    const text = await res.text();
    let data = null;
    try {
      data = text ? JSON.parse(text) : null;
    } catch {
      data = text;
    }
    if (!res.ok) throw new ApiError(res.status, data && data.error ? data.error : res.statusText);
    return data;
  } catch (e) {
    if (e instanceof ApiError) throw e;
    throw new ApiError(0, e.name === 'AbortError' ? 'timeout' : e.message);
  } finally {
    clearTimeout(timer);
  }
}
export const apiGet = (p) => request('GET', p);
export const apiPost = (p, b) => request('POST', p, b || {});

// Optimistic action: show `values` ({path: value}) at once, POST, then keep
// or roll back. Returns a promise that rejects on failure.
//
// Requests to one endpoint go one at a time, in order (the hub may finish
// two parallel calls in any order). Setters carry the whole new value, so
// while one is in flight only the newest waiting call is kept (coalesce);
// pass {coalesce: false} for calls that each matter (next track).
const lanes = new Map(); // endpoint → { busy, queue: [job] }

export function act(endpoint, body, values, { coalesce = true } = {}) {
  const my = ++seq;
  for (const [p, v] of Object.entries(values || {})) overlay.set(p, { value: v, seq: my });
  emit('state');
  let lane = lanes.get(endpoint);
  if (!lane) lanes.set(endpoint, (lane = { busy: false, queue: [] }));
  return new Promise((resolve, reject) => {
    const job = { my, body, values, resolve, reject };
    if (coalesce) {
      for (const old of lane.queue) old.resolve({ superseded: true });
      lane.queue = [];
    }
    lane.queue.push(job);
    pump(endpoint, lane);
  });
}

async function pump(endpoint, lane) {
  if (lane.busy) return;
  const job = lane.queue.shift();
  if (!job) return;
  lane.busy = true;
  try {
    const r = await apiPost(endpoint, job.body);
    for (const [p, v] of Object.entries(job.values || {})) {
      if (server) setPath(server, p, clone(v));
      const e = overlay.get(p);
      if (e && e.seq === job.my) overlay.delete(p);
    }
    emit('state');
    job.resolve(r);
  } catch (err) {
    for (const p of Object.keys(job.values || {})) {
      const e = overlay.get(p);
      if (e && e.seq === job.my) overlay.delete(p);
    }
    emit('state');
    job.reject(err);
  } finally {
    lane.busy = false;
    pump(endpoint, lane);
  }
}

// ---------- live stream ----------
let es = null;
let retry = 0;
let retryTimer = null;

export async function loadState() {
  try {
    const s = await apiGet('api/state');
    setServer(normalise(s));
    return true;
  } catch (e) {
    if (!server) setConn('nohub');
    return false;
  }
}

export function connect() {
  if (es) es.close();
  es = new EventSource('api/events');
  es.addEventListener('open', () => {
    retry = 0;
    if (live.conn === 'reconnecting' || live.conn === 'nohub' || live.conn === 'connecting') {
      loadState();
    }
  });
  es.addEventListener('state', (ev) => {
    const d = parse(ev.data);
    if (d) setServer(normalise(d));
  });
  es.addEventListener('voice', (ev) => {
    const d = parse(ev.data);
    if (!d || !server) return;
    server.voice = { ...(server.voice || {}), ...d };
    if (d.phase && server.device) server.device.voice_phase = d.phase;
    emit('voice');
  });
  es.addEventListener('led', (ev) => {
    const d = parse(ev.data);
    const leds = Array.isArray(d) ? d : d && Array.isArray(d.leds) ? d.leds : null;
    if (!leds) return;
    live.leds = leds;
    live.ledAt = performance.now();
    emit('led');
  });
  es.addEventListener('airplay', (ev) => {
    const d = parse(ev.data);
    if (!d || !server) return;
    if (d.cover_jpeg_b64) {
      live.coverURL = 'data:image/jpeg;base64,' + d.cover_jpeg_b64;
      delete d.cover_jpeg_b64;
    } else if (d.cover_id !== (server.device.airplay || {}).cover_id) live.coverURL = '';
    server.device.airplay = { ...(server.device.airplay || {}), ...d };
    emit('airplay');
    emit('state');
  });
  // other players (HomePod …): the whole list, whenever something in it changes
  es.addEventListener('players', (ev) => {
    const d = parse(ev.data);
    if (!Array.isArray(d) || !server) return;
    server.players = d;
    emit('players');
  });
  es.addEventListener('button', (ev) => {
    const d = parse(ev.data);
    if (d) emit({ button: d });
  });
  es.addEventListener('error', () => {
    // EventSource retries by itself while CONNECTING; if it gave up (CLOSED,
    // e.g. a 5xx/403), reconnect with backoff.
    setConn(server ? 'reconnecting' : 'nohub');
    if (es.readyState === EventSource.CLOSED) {
      clearTimeout(retryTimer);
      const wait = Math.min(30000, 1000 * 2 ** retry++);
      retryTimer = setTimeout(async () => {
        await loadState();
        connect();
      }, wait);
    }
  });
}

function parse(s) {
  try {
    return JSON.parse(s);
  } catch {
    return null;
  }
}

// Admin: /api/state may say so (contract request: "user": {"admin": true});
// otherwise probe GET /api/diag — 200 means admin.
export async function detectAdmin() {
  const u = server && server.user;
  if (u && typeof u.admin === 'boolean') {
    live.admin = u.admin;
    emit('admin');
    return live.admin ? apiGet('api/diag').catch(() => null) : null;
  }
  try {
    const d = await apiGet('api/diag');
    live.admin = true;
    emit('admin');
    return d;
  } catch (e) {
    live.admin = false;
    emit('admin');
    return null;
  }
}
