#!/usr/bin/env node
// Dev-only mock of the hub's panel API (docs/SPEC.md "HTTP API hub"), so the
// panel can be built without a speaker. Serves web/ as static files plus:
//   GET /api/state, GET /api/events (SSE: state, voice, led, airplay),
//   POST /api/{volume,mute,led,eq,eq/preset,amp,mic,bt,night,media,say,reboot},
//   GET /api/diag (admin only), GET /api/cover.
// Run: node web/dev/mock-server.mjs [--port 8791] [--admin] [--fail 0.2]
// Dev helpers: POST /dev/offline {on}, /dev/voice {phase}, /dev/voice-scene {text},
// /dev/airplay {...}, /dev/device {...} (merge into the device state), /dev/voice-text {last_text, last_reply}.
// Not embedded in production (web/embed.go embeds only index.html, assets, vendor).

import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { synthFrame } from '../assets/js/ledsynth.js';

const args = process.argv.slice(2);
const opt = (name, def) => {
  const i = args.indexOf('--' + name);
  if (i < 0) return def;
  const v = args[i + 1];
  return v === undefined || v.startsWith('--') ? true : v;
};
const PORT = Number(opt('port', process.env.PORT || 8791));
const ADMIN = !!opt('admin', process.env.MOCK_ADMIN === '1');
const FAIL = Number(opt('fail', process.env.MOCK_FAIL || 0));
const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

const EQ_PRESETS = {
  flat: [0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
  bass: [6, 5, 3.5, 1.5, 0, 0, 0, 0.5, 1, 1],
  voice: [-3, -2, -1, 0.5, 2, 3.5, 3.5, 2, 0, -1],
  night: [-5, -4, -2.5, -1, 0, 0.5, 0.5, -0.5, -2, -3],
};

const state = {
  device: {
    volume: 42,
    muted: false,
    mic_muted: false,
    led: { mode: 'effect', color: '#ff9f0a', brightness: 180, effect: 'music', show_voice: true, show_volume: true },
    voice_phase: 'idle',
    eq: [...EQ_PRESETS.bass],
    amp_preset: 0,
    amp_presets: ['Стандарт', 'Музыка', 'Речь', 'Без обработки'],
    airplay: {
      active: true,
      playing: true,
      title: 'Ночной Ленинград (Remastered 2024)',
      artist: 'Ленинградский симфонический оркестр',
      album: 'Песни о городе',
      cover_id: 'c1',
      volume: 60,
      client: 'iPhone',
    },
    bt: { enabled: true, connected: false, device: '' },
    night: { enabled: false, start: '22:15', stop: '07:15' },
    presence: true,
    uptime_s: 93784,
    mem_free_kb: 61234,
    firmware: '1.62.41',
    spkd_version: '0.1.0-dev',
  },
  connected: true,
  voice: { phase: 'idle', last_text: 'Какая погода завтра?', last_reply: 'Завтра облачно, до +9 °C, к вечеру небольшой дождь.' },
  entities_ha: true,
  eq_preset: 'bass',
};

const clients = new Set();
function send(res, event, data) {
  res.write(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);
}
function broadcast(event, data) {
  for (const c of clients) send(c, event, data);
}
function pushState() {
  broadcast('state', state);
}

// ---------- LED animation (what spkd would report as led.frame) ----------
let tick = 0;
let volFlash = 0;
function ledFrame() {
  const flash = volFlash > 0;
  if (flash) volFlash--;
  return synthFrame(state, tick / 15, { volFlash: flash });
}
setInterval(() => {
  tick++;
  if (clients.size) broadcast('led', { leds: ledFrame() });
}, 1000 / 15);

// a little voice scene every ~40 s so the panel has something to show
let voiceTimer = null;
function voiceScene(text = 'Включи свет в гостиной') {
  if (voiceTimer) return;
  const steps = [
    ['wake', 600],
    ['listening', 2200],
    ['thinking', 1500],
    ['speaking', 2600],
    ['idle', 0],
  ];
  let i = 0;
  const next = () => {
    const [phase, ms] = steps[i++];
    state.voice.phase = phase;
    state.device.voice_phase = phase;
    if (phase === 'thinking') state.voice.last_text = text;
    if (phase === 'speaking') state.voice.last_reply = 'Готово, свет в гостиной включён.';
    broadcast('voice', state.voice);
    if (phase === 'idle') {
      voiceTimer = null;
      return;
    }
    voiceTimer = setTimeout(next, ms);
  };
  next();
}
setInterval(() => {
  if (clients.size && state.connected && !state.device.mic_muted) voiceScene();
}, 40000);

// ---------- HTTP ----------
const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.webp': 'image/webp',
  '.json': 'application/json',
  '.woff2': 'font/woff2',
};

function json(res, code, body) {
  res.writeHead(code, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
  res.end(JSON.stringify(body));
}

function readBody(req) {
  return new Promise((resolve) => {
    let b = '';
    req.on('data', (c) => (b += c));
    req.on('end', () => {
      try {
        resolve(b ? JSON.parse(b) : {});
      } catch {
        resolve(null);
      }
    });
  });
}

function cover(id) {
  const hues = { c1: [222, 280], c2: [12, 48], c3: [160, 200] };
  const [h1, h2] = hues[id] || [200, 260];
  return `<svg xmlns="http://www.w3.org/2000/svg" width="600" height="600" viewBox="0 0 600 600">
<defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="hsl(${h1},70%,45%)"/><stop offset="1" stop-color="hsl(${h2},75%,22%)"/></linearGradient></defs>
<rect width="600" height="600" fill="url(#g)"/><circle cx="420" cy="190" r="110" fill="hsla(${h1 + 40},90%,75%,.55)"/>
<path d="M0 470 Q150 380 300 450 T600 420 V600 H0Z" fill="rgba(0,0,0,.35)"/></svg>`;
}

const TRACKS = [
  { title: 'Ночной Ленинград (Remastered 2024)', artist: 'Ленинградский симфонический оркестр', album: 'Песни о городе', cover_id: 'c1' },
  { title: 'Clair de Lune', artist: 'Claude Debussy · Alexis Weissenberg', album: 'Suite bergamasque', cover_id: 'c2' },
  { title: 'Weightless', artist: 'Marconi Union', album: 'Ambient Transmissions, Vol. 2', cover_id: 'c3' },
];
let track = 0;

async function api(req, res, url) {
  const d = state.device;
  if (req.method === 'GET' && url.pathname === '/api/state') return json(res, 200, state);
  if (req.method === 'GET' && url.pathname === '/api/events') {
    res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-store', Connection: 'keep-alive' });
    res.write('retry: 2000\n\n');
    send(res, 'state', state);
    clients.add(res);
    const ka = setInterval(() => res.write(': ka\n\n'), 15000);
    req.on('close', () => {
      clearInterval(ka);
      clients.delete(res);
    });
    return;
  }
  if (req.method === 'GET' && url.pathname === '/api/cover') {
    if (!d.airplay.active) return json(res, 404, { error: 'no cover' });
    res.writeHead(200, { 'Content-Type': 'image/svg+xml', 'Cache-Control': 'no-store' });
    return res.end(cover(d.airplay.cover_id));
  }
  if (req.method === 'GET' && url.pathname === '/api/diag') {
    if (!ADMIN) return json(res, 403, { error: 'admin only' });
    return json(res, 200, {
      hub_version: '0.1.0-dev',
      spkd_version: d.spkd_version,
      firmware: d.firmware,
      connected: state.connected,
      uptime_s: d.uptime_s,
      mem_free_kb: d.mem_free_kb,
      link_rtt_ms: 4.2,
      ha_connected: true,
      sse_clients: clients.size,
      speaker_ip: '192.0.2.10',
    });
  }
  if (req.method !== 'POST') return json(res, 404, { error: 'not found' });
  const body = await readBody(req);
  if (body === null) return json(res, 400, { error: 'bad json' });
  await new Promise((r) => setTimeout(r, 120 + Math.random() * 180));
  if (url.pathname.startsWith('/dev/')) {
    if (url.pathname === '/dev/offline') {
      state.connected = !body.on;
      pushState();
    } else if (url.pathname === '/dev/voice') {
      state.voice.phase = body.phase || 'idle';
      broadcast('voice', state.voice);
    } else if (url.pathname === '/dev/voice-scene') voiceScene(body.text);
    else if (url.pathname === '/dev/device') {
      // shallow merge into the device state, objects one level deep
      for (const [k, v] of Object.entries(body)) d[k] = v && typeof v === 'object' && !Array.isArray(v) ? { ...d[k], ...v } : v;
      pushState();
    } else if (url.pathname === '/dev/voice-text') {
      Object.assign(state.voice, body);
      broadcast('voice', state.voice);
    }
    else if (url.pathname === '/dev/airplay') {
      Object.assign(d.airplay, body);
      broadcast('airplay', d.airplay);
      pushState();
    }
    return json(res, 200, { ok: true });
  }
  if (!state.connected && url.pathname !== '/api/say') return json(res, 503, { error: 'speaker offline' });
  if (FAIL && Math.random() < FAIL) return json(res, 500, { error: 'mock failure' });
  switch (url.pathname) {
    case '/api/volume':
      d.volume = Math.max(0, Math.min(100, Math.round(body.level)));
      if (d.led.show_volume) volFlash = 20;
      break;
    case '/api/mute':
      d.muted = !!body.on;
      break;
    case '/api/led':
      d.led = { ...d.led, ...body };
      break;
    case '/api/eq':
      if (!Array.isArray(body.bands) || body.bands.length !== 10) return json(res, 400, { error: 'need 10 bands' });
      d.eq = body.bands.map((v) => Math.max(-12, Math.min(12, Number(v))));
      state.eq_preset = 'custom';
      break;
    case '/api/eq/preset':
      if (!EQ_PRESETS[body.name]) return json(res, 400, { error: 'unknown preset' });
      d.eq = [...EQ_PRESETS[body.name]];
      state.eq_preset = body.name;
      break;
    case '/api/amp':
      d.amp_preset = body.index;
      break;
    case '/api/mic':
      d.mic_muted = !!body.muted;
      break;
    case '/api/bt':
      d.bt.enabled = !!body.enabled;
      if (!d.bt.enabled) d.bt.connected = false;
      break;
    case '/api/night':
      d.night = { ...d.night, ...body };
      break;
    case '/api/media': {
      const a = body.action;
      if (a === 'play') d.airplay.playing = true;
      else if (a === 'pause') d.airplay.playing = false;
      else if (a === 'next' || a === 'prev') {
        track = (track + (a === 'next' ? 1 : TRACKS.length - 1)) % TRACKS.length;
        Object.assign(d.airplay, TRACKS[track], { active: true, playing: true });
      }
      broadcast('airplay', d.airplay);
      break;
    }
    case '/api/say':
      state.voice.last_reply = body.text;
      state.voice.phase = 'speaking';
      broadcast('voice', state.voice);
      setTimeout(() => {
        state.voice.phase = 'idle';
        broadcast('voice', state.voice);
      }, 2500);
      return json(res, 200, { ok: true });
    case '/api/reboot':
      if (!ADMIN) return json(res, 403, { error: 'admin only' });
      state.connected = false;
      pushState();
      setTimeout(() => {
        state.connected = true;
        d.uptime_s = 5;
        pushState();
      }, 8000);
      return json(res, 200, { ok: true });
    default:
      return json(res, 404, { error: 'not found' });
  }
  pushState();
  json(res, 200, { ok: true });
}

function serveStatic(req, res, url) {
  let p = decodeURIComponent(url.pathname);
  if (p === '/') p = '/index.html';
  const file = path.join(ROOT, p);
  if (!file.startsWith(ROOT)) return json(res, 403, { error: 'forbidden' });
  fs.readFile(file, (err, data) => {
    if (err) return json(res, 404, { error: 'not found' });
    res.writeHead(200, { 'Content-Type': MIME[path.extname(file)] || 'application/octet-stream', 'Cache-Control': 'no-cache' });
    res.end(data);
  });
}

setInterval(() => (state.device.uptime_s += 1), 1000);

http
  .createServer((req, res) => {
    const url = new URL(req.url, 'http://x');
    if (url.pathname.startsWith('/api/') || (url.pathname.startsWith('/dev/') && req.method === 'POST')) return api(req, res, url);
    serveStatic(req, res, url);
  })
  .listen(PORT, '127.0.0.1', () => {
    console.log(`mock hub on http://127.0.0.1:${PORT}  admin=${ADMIN} fail=${FAIL}`);
  });
