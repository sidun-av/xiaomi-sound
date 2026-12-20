// An approximation of what the 12 LEDs show for a given state. The panel uses
// it only while no real "led" frames arrive (so the model is never dead), and
// the dev mock uses it to fake the frames. Real frames always win.

const hex = (r, g, b) =>
  '#' + [r, g, b].map((v) => Math.max(0, Math.min(255, Math.round(v))).toString(16).padStart(2, '0')).join('');
const parse = (h) => {
  const m = /^#?([0-9a-f]{6})$/i.exec(h || '');
  const n = m ? parseInt(m[1], 16) : 0xffffff;
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
};
function hsv(h, s, v) {
  const f = (n) => {
    const k = (n + h * 6) % 6;
    return v * (1 - s * Math.max(0, Math.min(k, 4 - k, 1)));
  };
  return [f(5) * 255, f(3) * 255, f(1) * 255];
}
// deterministic flicker, so the fallback does not need Math.random
const noise = (x) => {
  const s = Math.sin(x * 12.9898) * 43758.5453;
  return s - Math.floor(s);
};

// state: hub State ({device, voice, connected}); t: seconds; volFlash: show
// the volume level instead (after a change).
export function synthFrame(state, t, { volFlash = false } = {}) {
  const off = Array(12).fill('#000000');
  if (!state || state.connected === false) return off;
  const d = state.device || {};
  const L = d.led || { mode: 'off' };
  const br = (L.brightness ?? 255) / 255;
  const phase = (state.voice && state.voice.phase) || d.voice_phase || 'idle';
  const out = [];
  if (phase !== 'idle' && L.show_voice !== false) {
    for (let i = 0; i < 12; i++) {
      let v = 0;
      if (phase === 'wake') v = 1;
      else if (phase === 'listening') v = 0.55 + 0.45 * Math.sin(t * 6 - Math.abs(i - 5.5) * 0.6);
      else if (phase === 'thinking') v = Math.max(0, Math.cos((i - ((t * 14) % 16)) * 0.6)) ** 3;
      else if (phase === 'speaking') v = 0.35 + 0.65 * Math.abs(Math.sin(t * 7 + i * 0.25));
      else if (phase === 'error') v = Math.floor(t * 4) % 2;
      const c = phase === 'error' ? [255, 40, 30] : [255, 255, 255];
      out.push(hex(c[0] * v, c[1] * v, c[2] * v));
    }
    return out;
  }
  // the factory indicator for a muted microphone is pink
  if (d.mic_muted && L.mode === 'off') return Array(12).fill(hex(255 * 0.9, 45, 110));
  if (volFlash) {
    // from the centre to both ends, like the speaker
    const fill = ((d.volume ?? 0) / 100) * 6;
    for (let i = 0; i < 12; i++) out.push(Math.abs(i - 5.5) - 0.5 < fill - 0.5 ? hex(255 * br, 255 * br, 255 * br) : '#000000');
    return out;
  }
  if (L.mode === 'off') return off;
  if (L.mode === 'pixels' && Array.isArray(L.leds)) return L.leds.slice(0, 12);
  const [r, g, b] = parse(L.color);
  const playing = !!(d.airplay && d.airplay.playing);
  for (let i = 0; i < 12; i++) {
    let c = [r, g, b];
    let v = 1;
    if (L.mode === 'effect') {
      switch (L.effect) {
        case 'rainbow':
          c = hsv((i / 12 + t * 0.15) % 1, 1, 1);
          break;
        case 'breathe':
          v = 0.15 + 0.85 * (0.5 + 0.5 * Math.sin(t * 2));
          break;
        case 'music': {
          const beat = playing ? Math.abs(Math.sin(t * 4.1)) * (0.5 + 0.5 * Math.abs(Math.sin(t * 1.3 + i))) : 0.15;
          v = Math.min(1, 0.1 + beat * (0.4 + (1 - Math.abs(i - 5.5) / 6)));
          break;
        }
        case 'fire': {
          const n = noise(Math.floor(t * 12) + i * 7.1);
          c = [255, 70 + 60 * n, 0];
          v = 0.55 + 0.45 * noise(Math.floor(t * 10) + i * 3.3);
          break;
        }
        case 'candle':
          c = [255, 140, 40];
          v = 0.72 + 0.28 * noise(Math.floor(t * 8) + i);
          break;
        case 'volume':
          v = Math.abs(i - 5.5) - 0.5 < ((d.volume ?? 0) / 100) * 6 - 0.5 ? 1 : 0.04;
          break;
      }
    }
    out.push(hex(c[0] * v * br, c[1] * v * br, c[2] * v * br));
  }
  return out;
}
