// Interactive widgets: the equaliser (curve + 10 vertical sliders in one) and
// the colour wheel.
import { t } from './i18n.js';

export const EQ_FREQS = [31, 63, 125, 250, 500, 1000, 2000, 4000, 8000, 16000];
const fmtFreq = (f) => (f >= 1000 ? `${f / 1000}k` : String(f));
const fmtDb = (v) => (v > 0 ? '+' : v < 0 ? '−' : '') + Math.abs(v).toFixed(Math.abs(v) % 1 ? 1 : 0);
const SVGNS = 'http://www.w3.org/2000/svg';
const LEFT = 26; // room for the dB labels
const LABELS = 22; // room for the frequency labels
const PAD = 11;

export class Equalizer {
  constructor(root, onInput) {
    this.root = root;
    this.onInput = onInput;
    this.bands = Array(10).fill(0);
    this.active = -1;
    this.svg = document.createElementNS(SVGNS, 'svg');
    this.svg.setAttribute('aria-hidden', 'true');
    this.grid = document.createElementNS(SVGNS, 'g');
    this.grid.setAttribute('class', 'eq-grid');
    this.area = document.createElementNS(SVGNS, 'path');
    this.area.setAttribute('class', 'eq-area');
    this.curve = document.createElementNS(SVGNS, 'path');
    this.curve.setAttribute('class', 'eq-curve');
    this.svg.append(this.grid, this.area, this.curve);
    this.cols = document.createElement('div');
    this.cols.className = 'eq-cols';
    root.append(this.svg, this.cols);
    this.colEls = EQ_FREQS.map((f, i) => {
      const c = document.createElement('div');
      c.className = 'eq-col';
      c.tabIndex = 0;
      c.setAttribute('role', 'slider');
      c.setAttribute('aria-valuemin', '-12');
      c.setAttribute('aria-valuemax', '12');
      c.setAttribute('aria-orientation', 'vertical');
      c.innerHTML = `<span class="eq-track"></span><span class="eq-val"></span><span class="eq-thumb"></span><span class="eq-freq">${fmtFreq(f)}</span>`;
      this._bindCol(c, i);
      this.cols.appendChild(c);
      return c;
    });
    this.ro = new ResizeObserver(() => this._layout());
    this.ro.observe(root);
    this.relabel();
  }

  relabel() {
    this.colEls.forEach((c, i) => c.setAttribute('aria-label', t('eq.band', EQ_FREQS[i] >= 1000 ? `${EQ_FREQS[i] / 1000} kHz` : `${EQ_FREQS[i]} Hz`)));
  }

  set(bands) {
    if (this.active >= 0 || !Array.isArray(bands)) return;
    this.bands = bands.slice(0, 10).map(Number);
    while (this.bands.length < 10) this.bands.push(0);
    this._draw();
  }

  _y(v) {
    const h = this.h - LABELS;
    return PAD + ((12 - v) / 24) * (h - 2 * PAD);
  }
  _v(y) {
    const h = this.h - LABELS;
    const v = 12 - ((y - PAD) / (h - 2 * PAD)) * 24;
    return Math.max(-12, Math.min(12, Math.round(v * 2) / 2));
  }

  _layout() {
    if (!this.root.clientWidth || !this.root.clientHeight) return; // hidden (another device is shown)
    this.w = this.root.clientWidth;
    this.h = this.root.clientHeight;
    const h = this.h - LABELS;
    this.svg.setAttribute('viewBox', `0 0 ${this.w} ${h}`);
    this.grid.innerHTML = '';
    for (const v of [12, 6, 0, -6, -12]) {
      const y = this._y(v);
      const l = document.createElementNS(SVGNS, 'line');
      l.setAttribute('x1', LEFT);
      l.setAttribute('x2', this.w);
      l.setAttribute('y1', y);
      l.setAttribute('y2', y);
      if (v === 0) l.setAttribute('class', 'is-zero');
      this.grid.appendChild(l);
      if (v % 12 === 0) {
        const tx = document.createElementNS(SVGNS, 'text');
        tx.setAttribute('x', 0);
        tx.setAttribute('y', y + 3.5);
        tx.textContent = v === 0 ? '0' : fmtDb(v);
        this.grid.appendChild(tx);
      }
    }
    this._draw();
  }

  _xs() {
    const cw = (this.w - LEFT) / 10;
    return this.bands.map((_, i) => LEFT + cw * (i + 0.5));
  }

  _draw() {
    if (!this.w) return;
    const xs = this._xs();
    const pts = this.bands.map((v, i) => [xs[i], this._y(v)]);
    // Catmull-Rom → cubic Bézier, flat to both edges
    const all = [[LEFT, pts[0][1]], ...pts, [this.w, pts[9][1]]];
    let d = `M${all[0][0]},${all[0][1]}`;
    for (let i = 0; i < all.length - 1; i++) {
      const p0 = all[Math.max(0, i - 1)];
      const p1 = all[i];
      const p2 = all[i + 1];
      const p3 = all[Math.min(all.length - 1, i + 2)];
      const c1 = [p1[0] + (p2[0] - p0[0]) / 6, p1[1] + (p2[1] - p0[1]) / 6];
      const c2 = [p2[0] - (p3[0] - p1[0]) / 6, p2[1] - (p3[1] - p1[1]) / 6];
      d += ` C${c1[0]},${c1[1]} ${c2[0]},${c2[1]} ${p2[0]},${p2[1]}`;
    }
    this.curve.setAttribute('d', d);
    const z = this._y(0);
    this.area.setAttribute('d', `${d} L${this.w},${z} L${LEFT},${z} Z`);
    this.colEls.forEach((c, i) => {
      const v = this.bands[i];
      const y = this._y(v);
      c.querySelector('.eq-thumb').style.top = `${y}px`;
      const val = c.querySelector('.eq-val');
      val.style.top = `${y}px`;
      val.textContent = `${fmtDb(v)} dB`;
      c.setAttribute('aria-valuenow', String(v));
      c.setAttribute('aria-valuetext', `${fmtDb(v)} dB`);
    });
  }

  _bindCol(c, i) {
    const setFrom = (ev) => {
      const r = c.getBoundingClientRect();
      const v = this._v(ev.clientY - r.top);
      if (v !== this.bands[i]) {
        this.bands[i] = v;
        this._draw();
        this.onInput(this.bands.slice(), false);
      }
    };
    c.addEventListener('pointerdown', (ev) => {
      if (c.closest('[inert]') || this.disabled) return;
      this.active = i;
      c.classList.add('is-active');
      c.setPointerCapture(ev.pointerId);
      setFrom(ev);
      ev.preventDefault();
    });
    c.addEventListener('pointermove', (ev) => {
      if (this.active === i) setFrom(ev);
    });
    const end = () => {
      if (this.active !== i) return;
      this.active = -1;
      c.classList.remove('is-active');
      this.onInput(this.bands.slice(), true);
    };
    c.addEventListener('pointerup', end);
    c.addEventListener('pointercancel', end);
    c.addEventListener('keydown', (ev) => {
      if (this.disabled) return;
      const step = { ArrowUp: 0.5, ArrowRight: 0.5, ArrowDown: -0.5, ArrowLeft: -0.5, PageUp: 3, PageDown: -3 }[ev.key];
      let v = this.bands[i];
      if (step !== undefined) v += step;
      else if (ev.key === 'Home') v = -12;
      else if (ev.key === 'End') v = 12;
      else return;
      ev.preventDefault();
      this.bands[i] = Math.max(-12, Math.min(12, v));
      this._draw();
      this.onInput(this.bands.slice(), true);
    });
  }
}

// ---------- colour wheel ----------
export function hexToHsv(hex) {
  const n = parseInt((hex || '#ffffff').slice(1), 16);
  const r = ((n >> 16) & 255) / 255;
  const g = ((n >> 8) & 255) / 255;
  const b = (n & 255) / 255;
  const max = Math.max(r, g, b);
  const min = Math.min(r, g, b);
  const d = max - min;
  let h = 0;
  if (d) {
    if (max === r) h = ((g - b) / d) % 6;
    else if (max === g) h = (b - r) / d + 2;
    else h = (r - g) / d + 4;
    h /= 6;
    if (h < 0) h += 1;
  }
  return { h, s: max ? d / max : 0, v: max };
}
export function hsvToHex(h, s, v) {
  const f = (n) => {
    const k = (n + h * 6) % 6;
    return v * (1 - s * Math.max(0, Math.min(k, 4 - k, 1)));
  };
  return '#' + [f(5), f(3), f(1)].map((x) => Math.round(x * 255).toString(16).padStart(2, '0')).join('');
}

export class ColorWheel {
  constructor(canvas, knob, onInput) {
    this.cv = canvas;
    this.knob = knob;
    this.onInput = onInput;
    this.hex = '#ffffff';
    this.dragging = false;
    this._paint();
    const pick = (ev, final) => {
      const r = canvas.getBoundingClientRect();
      const x = (ev.clientX - r.left) / r.width - 0.5;
      const y = (ev.clientY - r.top) / r.height - 0.5;
      const s = Math.min(1, Math.hypot(x, y) / 0.5);
      let h = Math.atan2(y, x) / (2 * Math.PI);
      if (h < 0) h += 1;
      this.hex = hsvToHex(h, s, 1);
      this._place();
      this.onInput(this.hex, final);
    };
    canvas.addEventListener('pointerdown', (ev) => {
      this.dragging = true;
      canvas.setPointerCapture(ev.pointerId);
      pick(ev, false);
    });
    canvas.addEventListener('pointermove', (ev) => this.dragging && pick(ev, false));
    const end = (ev) => {
      if (!this.dragging) return;
      this.dragging = false;
      pick(ev, true);
    };
    canvas.addEventListener('pointerup', end);
    canvas.addEventListener('pointercancel', () => (this.dragging = false));
    canvas.addEventListener('keydown', (ev) => {
      const { h, s } = hexToHsv(this.hex);
      let nh = h;
      let ns = s;
      if (ev.key === 'ArrowLeft') nh = (h + 1 - 1 / 36) % 1;
      else if (ev.key === 'ArrowRight') nh = (h + 1 / 36) % 1;
      else if (ev.key === 'ArrowUp') ns = Math.min(1, s + 0.1);
      else if (ev.key === 'ArrowDown') ns = Math.max(0, s - 0.1);
      else return;
      ev.preventDefault();
      this.hex = hsvToHex(nh, ns, 1);
      this._place();
      this.onInput(this.hex, true);
    });
  }
  _paint() {
    const S = this.cv.width;
    const ctx = this.cv.getContext('2d');
    const img = ctx.createImageData(S, S);
    for (let y = 0; y < S; y++) {
      for (let x = 0; x < S; x++) {
        const dx = (x + 0.5) / S - 0.5;
        const dy = (y + 0.5) / S - 0.5;
        const r = Math.hypot(dx, dy) / 0.5;
        const i = (y * S + x) * 4;
        if (r > 1.0) continue;
        let h = Math.atan2(dy, dx) / (2 * Math.PI);
        if (h < 0) h += 1;
        const hex = hsvToHex(h, Math.min(1, r), 1);
        const n = parseInt(hex.slice(1), 16);
        img.data[i] = (n >> 16) & 255;
        img.data[i + 1] = (n >> 8) & 255;
        img.data[i + 2] = n & 255;
        img.data[i + 3] = r > 0.985 ? Math.round(255 * (1 - (r - 0.985) / 0.015)) : 255;
      }
    }
    ctx.putImageData(img, 0, 0);
  }
  _place() {
    const { h, s } = hexToHsv(this.hex);
    const a = h * 2 * Math.PI;
    this.knob.style.left = `${50 + Math.cos(a) * s * 50}%`;
    this.knob.style.top = `${50 + Math.sin(a) * s * 50}%`;
    this.knob.style.background = this.hex;
    this.cv.setAttribute('aria-valuetext', this.hex);
  }
  set(hex) {
    if (this.dragging || !hex) return;
    this.hex = hex;
    this._place();
  }
}
