// Procedural textures for the speaker model: the woven fabric (colour + normal),
// the printed button disc and the soft contact shadow. Everything is drawn on
// canvases at start-up, so nothing is downloaded.

// Small deterministic PRNG so the weave looks the same on every load.
function rng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (s + 0x6d2b79f5) >>> 0;
    let t = s;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

// The OH2P fabric is a fine two-tone knit: rows of small rounded loops,
// every other row shifted by half a loop, black yarn mixed with grey yarn
// (a melange), about 1.2 mm per loop. One tile = CELLS × CELLS loops.
export const WEAVE_CELLS = 16;
export const WEAVE_MM = 19.2; // tile size on the model, mm (1.2 mm per loop)

export function makeWeave(size = 512) {
  const cell = size / WEAVE_CELLS;
  const rand = rng(20250227);
  const h = new Float32Array(size * size); // height field 0..1
  const col = new Float32Array(size * size * 3);
  // Two-ply melange yarn: every loop shows a dark strand and a grey strand
  // twisted together, which reads as fine diagonal flecks from a distance.
  const jitter = [];
  for (let r = 0; r < WEAVE_CELLS; r++) {
    jitter.push([]);
    for (let c = 0; c < WEAVE_CELLS; c++) jitter[r].push([rand() * 0.5 - 0.25, 0.85 + rand() * 0.3, rand() < 0.18]);
  }
  const DARK = 0.016; // linear
  const GREY = 0.125;
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      const row = Math.floor(y / cell);
      const shift = row % 2 ? cell / 2 : 0;
      const xs = (x + shift) % size;
      const colI = Math.floor(xs / cell);
      // position inside the loop, -1..1
      const u = ((xs % cell) / cell) * 2 - 1;
      const v = ((y % cell) / cell) * 2 - 1;
      const uu = u + v * 0.22; // loops lean a little
      const d = Math.pow(Math.abs(uu) / 0.94, 2.4) + Math.pow(Math.abs(v) / 0.9, 2.4);
      const bump = Math.max(0, 1 - d);
      const height = Math.sqrt(bump);
      const i = y * size + x;
      h[i] = height;
      const [ph, gain, light] = jitter[row % WEAVE_CELLS][colI % WEAVE_CELLS];
      // the twist: a soft stripe across the loop
      const tw = 0.5 + 0.5 * Math.sin((uu * 1.25 - v * 0.9 + ph) * Math.PI * 1.6);
      let tone = DARK + (GREY - DARK) * Math.pow(tw, 1.6) * gain;
      if (light) tone *= 1.35;
      const lit = 0.25 + 0.75 * height; // gaps between loops are dark
      const t = tone * lit;
      col[i * 3] = t;
      col[i * 3 + 1] = t;
      col[i * 3 + 2] = t * 1.05;
    }
  }
  // colour canvas (sRGB)
  const cc = document.createElement('canvas');
  cc.width = cc.height = size;
  const cctx = cc.getContext('2d');
  const cimg = cctx.createImageData(size, size);
  for (let i = 0; i < size * size; i++) {
    for (let k = 0; k < 3; k++) {
      const lin = Math.min(1, col[i * 3 + k]);
      const srgb = lin <= 0.0031308 ? lin * 12.92 : 1.055 * Math.pow(lin, 1 / 2.4) - 0.055;
      cimg.data[i * 4 + k] = Math.round(srgb * 255);
    }
    cimg.data[i * 4 + 3] = 255;
  }
  cctx.putImageData(cimg, 0, 0);
  // normal canvas from the height field (Sobel, wrapping)
  const nc = document.createElement('canvas');
  nc.width = nc.height = size;
  const nctx = nc.getContext('2d');
  const nimg = nctx.createImageData(size, size);
  const at = (x, y) => h[((y + size) % size) * size + ((x + size) % size)];
  const strength = 2.4;
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      const dx =
        at(x + 1, y - 1) + 2 * at(x + 1, y) + at(x + 1, y + 1) - at(x - 1, y - 1) - 2 * at(x - 1, y) - at(x - 1, y + 1);
      const dy =
        at(x - 1, y + 1) + 2 * at(x, y + 1) + at(x + 1, y + 1) - at(x - 1, y - 1) - 2 * at(x, y - 1) - at(x + 1, y - 1);
      let nx = -dx * strength;
      let ny = dy * strength;
      let nz = 1;
      const l = Math.hypot(nx, ny, nz);
      nx /= l;
      ny /= l;
      nz /= l;
      const i = (y * size + x) * 4;
      nimg.data[i] = Math.round((nx * 0.5 + 0.5) * 255);
      nimg.data[i + 1] = Math.round((ny * 0.5 + 0.5) * 255);
      nimg.data[i + 2] = Math.round((nz * 0.5 + 0.5) * 255);
      nimg.data[i + 3] = 255;
    }
  }
  nctx.putImageData(nimg, 0, 0);
  return { color: cc, normal: nc };
}

// ---------- The button disc ----------
// The real disc (Ø ≈ 51 mm) carries the lowercase "xiaomi" wordmark in the
// middle and four icons on its rim: mic-off at the back, + on the right,
// play/pause at the front, − on the left (seen from the front).
export const DISC_MM = 48.4; // 0.44 of the width, as on the mi.com key drawing

export function drawDisc(canvas, { highlight = null, base = '#2b2c2f', ink = '#8d8f95', glow = false } = {}) {
  const S = canvas.width;
  const ctx = canvas.getContext('2d');
  const px = S / DISC_MM; // pixels per mm
  const c = S / 2;
  ctx.clearRect(0, 0, S, S);
  if (!glow) {
    ctx.fillStyle = base;
    ctx.fillRect(0, 0, S, S);
    // very soft centre-to-rim shading of the slightly domed disc
    const g = ctx.createRadialGradient(c, c * 0.9, S * 0.05, c, c, S * 0.5);
    g.addColorStop(0, 'rgba(255,255,255,0.035)');
    g.addColorStop(1, 'rgba(0,0,0,0.06)');
    ctx.fillStyle = g;
    ctx.fillRect(0, 0, S, S);
  } else {
    ctx.fillStyle = '#000';
    ctx.fillRect(0, 0, S, S);
  }
  const R = 20.6 * px; // icon ring radius
  const lw = 0.32 * px;
  const draw = (zone) => !glow || zone === highlight;
  ctx.lineCap = 'round';
  ctx.lineJoin = 'round';
  const inkFor = (zone) => (glow ? '#fff' : zone === highlight ? '#c9cbd0' : ink);

  // wordmark (centre) — never highlighted
  if (!glow) {
    ctx.fillStyle = ink;
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    let fs = 4.3 * px;
    ctx.font = `600 ${fs}px "SF Pro Rounded", ui-rounded, "Arial Rounded MT Bold", "Helvetica Neue", Arial, sans-serif`;
    if ('letterSpacing' in ctx) ctx.letterSpacing = `${0.55 * px}px`;
    const w = ctx.measureText('xiaomi').width;
    const target = 16.8 * px;
    fs *= target / w;
    ctx.font = `600 ${fs}px "SF Pro Rounded", ui-rounded, "Arial Rounded MT Bold", "Helvetica Neue", Arial, sans-serif`;
    ctx.fillText('xiaomi', c, c + 0.2 * px);
    if ('letterSpacing' in ctx) ctx.letterSpacing = '0px';
  }

  // mic-off (back = top of the texture)
  if (draw('mic')) {
    ctx.save();
    ctx.translate(c, c - R);
    ctx.strokeStyle = inkFor('mic');
    ctx.lineWidth = lw;
    const u = px;
    ctx.beginPath(); // capsule
    ctx.moveTo(-0.75 * u, -0.4 * u);
    ctx.lineTo(-0.75 * u, -1.05 * u);
    ctx.arc(0, -1.05 * u, 0.75 * u, Math.PI, 0);
    ctx.lineTo(0.75 * u, -0.4 * u);
    ctx.arc(0, -0.4 * u, 0.75 * u, 0, Math.PI);
    ctx.stroke();
    ctx.beginPath(); // cradle
    ctx.arc(0, -0.45 * u, 1.3 * u, 0.15 * Math.PI, 0.85 * Math.PI);
    ctx.moveTo(0, 0.85 * u);
    ctx.lineTo(0, 1.5 * u);
    ctx.stroke();
    ctx.beginPath(); // slash
    ctx.moveTo(-1.45 * u, -1.75 * u);
    ctx.lineTo(1.45 * u, 1.45 * u);
    ctx.stroke();
    ctx.restore();
  }
  // + (right)
  if (draw('up')) {
    ctx.strokeStyle = inkFor('up');
    ctx.lineWidth = lw;
    const a = 1.6 * px;
    ctx.beginPath();
    ctx.moveTo(c + R - a, c);
    ctx.lineTo(c + R + a, c);
    ctx.moveTo(c + R, c - a);
    ctx.lineTo(c + R, c + a);
    ctx.stroke();
  }
  // − (left)
  if (draw('down')) {
    ctx.strokeStyle = inkFor('down');
    ctx.lineWidth = lw;
    const a = 1.6 * px;
    ctx.beginPath();
    ctx.moveTo(c - R - a, c);
    ctx.lineTo(c - R + a, c);
    ctx.stroke();
  }
  // play/pause (front = bottom of the texture): outlined triangle + two bars
  if (draw('play')) {
    ctx.save();
    ctx.translate(c, c + R);
    ctx.strokeStyle = inkFor('play');
    ctx.lineWidth = lw;
    const u = px;
    ctx.beginPath();
    ctx.moveTo(-1.85 * u, -1.05 * u);
    ctx.lineTo(-0.1 * u, 0);
    ctx.lineTo(-1.85 * u, 1.05 * u);
    ctx.closePath();
    ctx.stroke();
    ctx.beginPath();
    ctx.moveTo(0.75 * u, -1.05 * u);
    ctx.lineTo(0.75 * u, 1.05 * u);
    ctx.moveTo(1.7 * u, -1.05 * u);
    ctx.lineTo(1.7 * u, 1.05 * u);
    ctx.stroke();
    ctx.restore();
  }
}

// ---------- Contact shadow ----------
// A blurred squircle drawn as stacked translucent layers (canvas filters are
// not available everywhere).
export function makeShadow(outline, size = 256) {
  const cv = document.createElement('canvas');
  cv.width = cv.height = size;
  const ctx = cv.getContext('2d');
  const c = size / 2;
  // outline: array of [x, z] in "half-width = 1" units
  const steps = 28;
  for (let k = steps; k >= 0; k--) {
    const t = k / steps; // 0 inner .. 1 outer
    const scale = 0.205 + t * 0.13;
    ctx.beginPath();
    outline.forEach(([x, z], i) => {
      const X = c + x * size * scale;
      const Y = c + z * size * scale;
      if (i) ctx.lineTo(X, Y);
      else ctx.moveTo(X, Y);
    });
    ctx.closePath();
    ctx.fillStyle = `rgba(0,0,0,${0.05 * (1 - t) + 0.004})`;
    ctx.fill();
  }
  return cv;
}
