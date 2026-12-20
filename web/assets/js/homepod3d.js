// The 3D Apple HomePod mini (2020), built procedurally. Measurements and the
// photos it was compared with: docs/web-notes.md ("HomePod mini").
//
// Units: 1 scene unit = 100 mm (same as the Xiaomi model, so both show at their
// true relative size). It stands on y = 0; the front (away from the cable) is +z.
// Plugged into Speaker3D with addDevice('homepod_mini', new HomePodModel(...)).

import {
  BufferAttribute,
  BufferGeometry,
  CanvasTexture,
  CircleGeometry,
  Color,
  Group,
  LatheGeometry,
  MathUtils,
  Mesh,
  MeshBasicMaterial,
  MeshPhysicalMaterial,
  MeshStandardMaterial,
  PlaneGeometry,
  RepeatWrapping,
  ShaderMaterial,
  SRGBColorSpace,
  Vector2,
  Vector3,
} from '../../vendor/three/three.bundle.min.js';
import { makeShadow } from './textures.js';

const MM = 0.01;
// Apple: 84.3 mm tall, 97.9 mm wide, 345 g. A sphere (Ø 97.9) cut flat at both ends:
// top cap ≈ 9 mm (fabric opening Ø ≈ 55 mm), bottom cap ≈ 4.6 mm (foot Ø ≈ 42 mm).
export const HP_W = 97.9;
export const HP_H = 84.3;
const R = HP_W / 2;
const YC = 44.35; // sphere centre above the table
const ROLL = 2.6; // the fabric rolls over the opening with this radius
const TOUCH_R = 24.4; // touch surface Ø ≈ 49 mm (0.5 of the width)
const TOUCH_Y = 81.8; // ≈ 2.5 mm below the fabric crest
const MARK_X = 13.5; // "−" left, "+" right, ±13.5 mm from the centre
const KNIT_N = 96; // diamonds around the equator (≈ 3.2 mm each)
const KNIT_K = 1.5; // diamond width : height = 3 : 2

// Finishes (sRGB, sampled from Apple / review photos). top = touch glass,
// mark = printed +/−, hole = the inner layer seen through the knit.
export const FINISHES = {
  space_gray: { strand: '#53555a', hole: '#0c0c0e', top: '#17161c', mark: '#55555c', cable: '#3d4146', foot: '#56575b' },
  white: { strand: '#e6e7eb', hole: '#a3a4a9', top: '#f1f1f3', mark: '#9a9b9f', cable: '#e4e4e7', foot: '#d4d4d8' },
  yellow: { strand: '#f2b632', hole: '#9f741e', top: '#f8eccb', mark: '#cf9a2c', cable: '#eeb53b', foot: '#d6a23a' },
  orange: { strand: '#f3724f', hole: '#7c2812', top: '#f8e0d4', mark: '#de5a3c', cable: '#ec7250', foot: '#d4633f' },
  blue: { strand: '#31607f', hole: '#0b2232', top: '#d9e2ec', mark: '#55789a', cable: '#2e5878', foot: '#2b4a63' },
};

// ---------- profile ----------
// (r, y) mm from the foot to the inner side of the roll at the top.
function bodyProfile() {
  const pts = [];
  // underside: the fabric tucks in to the foot rim
  pts.push([21.6, 0.55], [22.4, 0.95]);
  // sphere: polar angle α from the top, from near the bottom up to the roll
  const cosA0 = (HP_H - YC - ROLL) / (R - ROLL);
  const a0 = Math.acos(cosA0); // where the roll circle touches the sphere
  const aBot = Math.PI - Math.acos((YC - 1.15) / R);
  const n = 64;
  for (let i = 0; i <= n; i++) {
    const a = aBot + (a0 - aBot) * (i / n);
    pts.push([R * Math.sin(a), YC + R * Math.cos(a)]);
  }
  // the roll: over the crest and down the inside
  const cr = (R - ROLL) * Math.sin(a0);
  const cy = YC + (R - ROLL) * Math.cos(a0);
  const g0 = MathUtils.radToDeg(a0);
  const steps = 18;
  for (let i = 1; i <= steps; i++) {
    const g = MathUtils.degToRad(g0 + (-118 - g0) * (i / steps));
    pts.push([cr + ROLL * Math.sin(g), cy + ROLL * Math.cos(g)]);
  }
  const last = pts[pts.length - 1];
  pts.push([last[0] - 0.25, TOUCH_Y - 1.6]);
  return pts;
}

// ---------- shaders ----------
const PERTURB = /* glsl */ `
vec3 hpPerturb(vec3 surf_pos, vec3 surf_norm, vec2 dHdxy, float faceDir) {
  vec3 sx = dFdx(surf_pos);
  vec3 sy = dFdy(surf_pos);
  vec3 r1 = cross(sy, surf_norm);
  vec3 r2 = cross(surf_norm, sx);
  float det = dot(sx, r1) * faceDir;
  vec3 grad = sign(det) * (dHdxy.x * r1 + dHdxy.y * r2);
  return normalize(abs(det) * surf_norm - grad);
}`;

// The seamless knit: two families of loxodromes (straight lines in longitude ×
// Mercator latitude) cross as diamonds, which keep their shape and shrink
// towards the opening — as on the real mesh.
const KNIT = /* glsl */ `
uniform vec3 uStrand;
uniform vec3 uHole;
uniform vec3 uRimGlow;
varying vec3 vObj;
float knitH;
float knitFade;
// integral of a pulse train (pulses of width d centred on the integers)
float knitInteg(float x, float d) {
  float y = x + 0.5 * d;
  return floor(y) * d + min(fract(y), d);
}
float knitFilt(float x, float w, float d) {
  w = max(w, 1e-4);
  return clamp((knitInteg(x + 0.5 * w, d) - knitInteg(x - 0.5 * w, d)) / w, 0.0, 1.0);
}
float knitCov(vec3 p) {
  vec3 q = p * 100.0 - vec3(0.0, ${YC.toFixed(2)}, 0.0);
  float lat = asin(clamp(q.y / max(length(q), 1e-4), -0.995, 0.995));
  float merc = log(tan(0.7853982 + lat * 0.5));
  float s = ${KNIT_N.toFixed(1)} / 6.2831853;
  float phi = atan(q.z, q.x);
  float phi2 = atan(-q.z, -q.x); // the other branch: no derivative jump at the seam
  float a = (phi + ${KNIT_K.toFixed(2)} * merc) * s;
  float b = (phi - ${KNIT_K.toFixed(2)} * merc) * s;
  float wa = min(fwidth(a), fwidth((phi2 + ${KNIT_K.toFixed(2)} * merc) * s));
  float wb = min(fwidth(b), fwidth((phi2 - ${KNIT_K.toFixed(2)} * merc) * s));
  float ea = abs(fract(a + 0.5) - 0.5); // 0 on a strand, 0.5 mid-cell
  float eb = abs(fract(b + 0.5) - 0.5);
  const float hw = 0.13; // strand ≈ 0.45 mm across a 1.8 mm pitch
  // strand coverage box-filtered over the pixel footprint: no shimmer, and far
  // away it settles on the true mean instead of a flat colour
  float ca = knitFilt(a, wa * 1.3, 2.0 * hw);
  float cb = knitFilt(b, wb * 1.3, 2.0 * hw);
  // over/under: alternate which strand lies on top at the crossings
  float over = mod(floor(a + 0.5) + floor(b + 0.5), 2.0);
  float ha = ca * sqrt(max(0.0, 1.0 - (ea * ea) / (hw * hw))) * mix(0.78, 1.0, over);
  float hb = cb * sqrt(max(0.0, 1.0 - (eb * eb) / (hw * hw))) * mix(1.0, 0.78, over);
  knitH = max(ha, hb);
  knitFade = smoothstep(0.12, 0.35, max(wa, wb)); // bump only while cells are bigger than a pixel
  return ca + cb - ca * cb;
}`;

const GLOW = /* glsl */ `
uniform float uT;
uniform float uGlow;
uniform float uSiri;
uniform float uFlash;
uniform vec2 uFlashPos;
uniform float uMarks;
uniform float uMarkHot;
uniform vec2 uMarkHotPos;
varying vec3 vObj;
vec3 lin(vec3 c) { return pow(c, vec3(2.2)); }
float hpMarks(vec2 p) {
  float aa = fwidth(p.x) * 0.9 + 0.03;
  const float w = 0.32;
  const float L = 2.8;
  vec2 m = p - vec2(${(-MARK_X).toFixed(1)}, 0.0);
  float minus = (1.0 - smoothstep(w - aa, w + aa, abs(m.y))) * (1.0 - smoothstep(L - aa, L + aa, abs(m.x)));
  vec2 q = p - vec2(${MARK_X.toFixed(1)}, 0.0);
  float ph = (1.0 - smoothstep(w - aa, w + aa, abs(q.y))) * (1.0 - smoothstep(L - aa, L + aa, abs(q.x)));
  float pv = (1.0 - smoothstep(w - aa, w + aa, abs(q.x))) * (1.0 - smoothstep(L - aa, L + aa, abs(q.y)));
  return max(minus, max(ph, pv));
}
vec3 hpGlow(vec2 p) {
  float r = length(p);
  float edge = 1.0 - smoothstep(${(TOUCH_R - 3.5).toFixed(1)}, ${TOUCH_R.toFixed(1)}, r);
  // playing: a soft white light in the centre that drifts a little
  vec2 d = p - vec2(sin(uT * 0.71), cos(uT * 0.53)) * 1.4;
  float blob = exp(-dot(d, d) / (2.0 * 9.6 * 9.6));
  vec3 g = vec3(0.92, 0.93, 0.95) * blob * uGlow * (1.0 - uSiri);
  // Siri: a swirl of cyan, pink, violet, peach and periwinkle around a pale centre
  if (uSiri > 0.001) {
    float ang = atan(p.y, p.x) + uT * 0.9 + r * 0.07 * sin(uT * 0.6);
    vec3 c = lin(vec3(0.40, 0.88, 0.95)) * pow(max(0.0, cos(ang)), 2.0)
           + lin(vec3(0.96, 0.62, 0.90)) * pow(max(0.0, cos(ang - 1.26)), 2.0)
           + lin(vec3(0.88, 0.62, 0.98)) * pow(max(0.0, cos(ang - 2.51)), 2.0)
           + lin(vec3(0.97, 0.74, 0.56)) * pow(max(0.0, cos(ang - 3.77)), 2.0)
           + lin(vec3(0.62, 0.74, 0.96)) * pow(max(0.0, cos(ang - 5.03)), 2.0);
    vec3 centre = lin(vec3(0.99, 0.92, 0.99));
    float k = smoothstep(2.0, 17.0, r);
    vec3 siri = mix(centre, c * 1.25, k) * (1.0 - 0.35 * smoothstep(16.0, ${TOUCH_R.toFixed(1)}, r));
    g += siri * uSiri * 1.6;
  }
  // a touch / volume flash where the finger is
  vec2 f = p - uFlashPos;
  g += vec3(1.0) * uFlash * exp(-dot(f, f) / (2.0 * 6.5 * 6.5)) * 0.55;
  return g * edge;
}
vec3 hpMarkLight(vec2 p, float marks) {
  vec2 h = p - uMarkHotPos;
  float hot = uMarkHot * exp(-dot(h, h) / 60.0);
  return vec3(0.95) * marks * clamp(uMarks + hot, 0.0, 1.4);
}`;

// ---------- small textures ----------
function braidTexture(hex) {
  const c = document.createElement('canvas');
  c.width = 64;
  c.height = 64;
  const g = c.getContext('2d');
  const base = new Color(hex);
  const css = (k) => {
    const x = base.clone().multiplyScalar(k);
    return `#${x.getHexString()}`;
  };
  g.fillStyle = css(0.78);
  g.fillRect(0, 0, 64, 64);
  // two crossing yarn directions, the woven look of the Apple cable
  for (let i = -64; i < 128; i += 8) {
    g.strokeStyle = css(1.05);
    g.lineWidth = 3.2;
    g.beginPath();
    g.moveTo(i, 0);
    g.lineTo(i + 64, 64);
    g.stroke();
    g.strokeStyle = css(0.9);
    g.lineWidth = 2.2;
    g.beginPath();
    g.moveTo(i + 64, 0);
    g.lineTo(i, 64);
    g.stroke();
  }
  const t = new CanvasTexture(c);
  t.colorSpace = SRGBColorSpace;
  t.wrapS = t.wrapT = RepeatWrapping;
  return t;
}

// A tube along a path (the cable). Frames: binormal = tangent × up, so the
// tube never twists on its way down to the table and along it.
function tube(path, radius, radial = 14) {
  const n = path.length;
  const pos = [];
  const nor = [];
  const uv = [];
  let len = 0;
  const up = new Vector3(0, 1, 0);
  let B = new Vector3(1, 0, 0);
  for (let i = 0; i < n; i++) {
    const P = new Vector3(...path[i]);
    const A = new Vector3(...path[Math.max(0, i - 1)]);
    const C = new Vector3(...path[Math.min(n - 1, i + 1)]);
    if (i) len += P.distanceTo(new Vector3(...path[i - 1]));
    const T = C.sub(A).normalize();
    const b = new Vector3().crossVectors(T, up);
    if (b.lengthSq() > 1e-6) B = b.normalize();
    const N = new Vector3().crossVectors(B, T).normalize();
    for (let j = 0; j <= radial; j++) {
      const ang = (j / radial) * Math.PI * 2;
      const d = B.clone().multiplyScalar(Math.cos(ang)).addScaledVector(N, Math.sin(ang));
      pos.push(P.x + d.x * radius, P.y + d.y * radius, P.z + d.z * radius);
      nor.push(d.x, d.y, d.z);
      uv.push(j / radial, len / (radius * 6));
    }
  }
  const idx = [];
  for (let i = 0; i < n - 1; i++) {
    for (let j = 0; j < radial; j++) {
      const a = i * (radial + 1) + j;
      const b = a + radial + 1;
      idx.push(a, b, a + 1, b, b + 1, a + 1);
    }
  }
  const g = new BufferGeometry();
  g.setAttribute('position', new BufferAttribute(new Float32Array(pos), 3));
  g.setAttribute('normal', new BufferAttribute(new Float32Array(nor), 3));
  g.setAttribute('uv', new BufferAttribute(new Float32Array(uv), 2));
  g.setIndex(idx);
  return g;
}

function bezier(p0, p1, p2, p3, n) {
  const out = [];
  for (let i = 0; i <= n; i++) {
    const t = i / n;
    const u = 1 - t;
    out.push(
      [0, 1, 2].map((k) => u * u * u * p0[k] + 3 * u * u * t * p1[k] + 3 * u * t * t * p2[k] + t * t * t * p3[k])
    );
  }
  return out;
}

// ---------- the model ----------
export class HomePodModel {
  constructor({ renderer, color = 'space_gray', reduceMotion = false } = {}) {
    this.renderer = renderer;
    this.reduceMotion = reduceMotion;
    this.group = new Group();
    this.height = HP_H * MM;
    this.width = HP_W * MM;
    this.target = new Vector3(0, HP_H * MM * 0.47, 0);
    // camera: a little above, so the touch surface reads
    this.view = { az: 0, el: 27 };
    this.state = { playing: false, online: true, muted: false, volume: 0, siri: false };
    this.glow = 0;
    this.siri = 0;
    this.pressAmt = 0;
    this.pressZone = null;
    this.marksLit = 0;
    this.hot = 0;
    this.flashAmt = 0;
    this.uniforms = {
      uT: { value: 0 },
      uGlow: { value: 0 },
      uSiri: { value: 0 },
      uFlash: { value: 0 },
      uFlashPos: { value: new Vector2(0, 0) },
      uMarks: { value: 0 },
      uMarkHot: { value: 0 },
      uMarkHotPos: { value: new Vector2(MARK_X, 0) },
      uMarkCol: { value: new Color() },
    };
    this.knitUniforms = { uStrand: { value: new Color() }, uHole: { value: new Color() }, uRimGlow: { value: new Color(0, 0, 0) } };
    this.siriCols = ['#65e1f2', '#f5b7ed', '#e5aef9', '#f5c7a2', '#adc4f1'].map((c) => new Color(c));
    this._build();
    this.setFinish(color);
  }

  // Camera distance that frames the model: the HomePod is shown closer than the
  // Xiaomi, but never so close that it looks as big (true relative size reads
  // in the switch animation and stays obvious after it).
  fit(aspect, tanHalf, ref) {
    const fitW = (this.width * 1.7) / 2 / tanHalf / Math.max(0.1, aspect);
    const fitH = (this.height * 2.2) / 2 / tanHalf;
    return Math.max(fitW, fitH, ref ? ref * 0.64 : 0);
  }

  setFinish(name) {
    const f = FINISHES[name] || FINISHES.space_gray;
    this.finish = FINISHES[name] ? name : 'space_gray';
    this.knitUniforms.uStrand.value.set(f.strand);
    this.knitUniforms.uHole.value.set(f.hole);
    this.fabricMat.sheenColor.set(f.strand).multiplyScalar(0.55); // the yarn's own colour, not a grey veil
    this.topMat.color.set(f.top);
    this.uniforms.uMarkCol.value.set(f.mark);
    const dark = new Color(f.top).getHSL({ h: 0, s: 0, l: 0 }).l < 0.4;
    // dark glass is glossy; the light finishes are satin
    // the room's ceiling lights would mirror in it from above: keep the
    // reflections faint so the glass reads charcoal, as in Apple's photos
    this.topMat.roughness = dark ? 0.3 : 0.45;
    this.topMat.clearcoat = dark ? 0.35 : 0.2;
    this.topMat.envMapIntensity = dark ? 0.08 : 0.5;
    this.footMat.color.set(f.foot);
    this.grommetMat.color.set(f.cable);
    if (this.cableTex) this.cableTex.dispose();
    this.cableTex = braidTexture(f.cable);
    this.cableTex.repeat.set(2, 1);
    this.cableMat.map = this.cableTex;
    this.cableMat.needsUpdate = true;
    this.gapMat.color.set(dark ? '#050506' : new Color(f.hole).multiplyScalar(0.55));
  }

  _build() {
    const body = new Group();
    this.body = body;
    this.group.add(body);

    // fabric
    const prof = bodyProfile().map(([r, y]) => new Vector2(r * MM, y * MM));
    const fabricGeo = new LatheGeometry(prof, 160);
    const fabricMat = new MeshPhysicalMaterial({
      color: 0xffffff,
      roughness: 0.82,
      metalness: 0,
      sheen: 0.35,
      sheenRoughness: 0.6,
      sheenColor: new Color(0x9a9ca2),
    });
    const ku = this.knitUniforms;
    fabricMat.onBeforeCompile = (sh) => {
      Object.assign(sh.uniforms, ku);
      sh.vertexShader = sh.vertexShader
        .replace('#include <common>', '#include <common>\nvarying vec3 vObj;')
        .replace('#include <begin_vertex>', '#include <begin_vertex>\nvObj = position;');
      sh.fragmentShader = sh.fragmentShader
        .replace('#include <common>', '#include <common>\n' + KNIT + PERTURB)
        .replace(
          '#include <map_fragment>',
          `#include <map_fragment>
          float cov = knitCov(vObj);
          vec3 strand = uStrand * mix(0.5 + 0.35 * knitH, 0.66, knitFade);
          diffuseColor.rgb *= mix(uHole, strand, cov);`
        )
        .replace(
          '#include <emissivemap_fragment>',
          `#include <emissivemap_fragment>
          // the top's light falls on the inside of the fabric roll
          float rr = length(vObj.xz) * 100.0;
          totalEmissiveRadiance += uRimGlow * mix(0.35, 1.0, cov) * smoothstep(79.5, 84.0, vObj.y * 100.0) * (1.0 - smoothstep(25.5, 28.5, rr));`
        )
        .replace(
          '#include <normal_fragment_maps>',
          `#include <normal_fragment_maps>
          float hh = knitH * 0.0035 * (1.0 - knitFade);
          normal = hpPerturb(-vViewPosition, normal, vec2(dFdx(hh), dFdy(hh)), faceDirection);`
        );
    };
    fabricMat.customProgramCacheKey = () => 'hp-knit';
    this.fabricMat = fabricMat;
    body.add(new Mesh(fabricGeo, fabricMat));

    // the dark gap between the fabric and the touch surface
    this.gapMat = new MeshBasicMaterial({ color: 0x050506 });
    const gap = new CircleGeometry((TOUCH_R + 0.9) * MM, 96);
    gap.rotateX(-Math.PI / 2);
    gap.translate(0, (TOUCH_Y - 1.5) * MM, 0);
    body.add(new Mesh(gap, this.gapMat));

    // touch surface: a flat glass disc with a tiny bevelled edge
    this.touch = new Group();
    this.touch.position.y = TOUCH_Y * MM;
    body.add(this.touch);
    const topMat = new MeshPhysicalMaterial({
      color: 0x17161c,
      roughness: 0.22,
      metalness: 0,
      clearcoat: 1,
      clearcoatRoughness: 0.18,
      emissive: 0xffffff,
      emissiveIntensity: 1,
    });
    const u = this.uniforms;
    topMat.onBeforeCompile = (sh) => {
      Object.assign(sh.uniforms, u);
      sh.vertexShader = sh.vertexShader
        .replace('#include <common>', '#include <common>\nvarying vec3 vObj;')
        .replace('#include <begin_vertex>', '#include <begin_vertex>\nvObj = position;');
      sh.fragmentShader = sh.fragmentShader
        .replace('#include <common>', '#include <common>\nuniform vec3 uMarkCol;\n' + GLOW)
        .replace(
          '#include <map_fragment>',
          `#include <map_fragment>
          vec2 tp = vObj.xz * 100.0;
          float marks = hpMarks(tp);
          diffuseColor.rgb = mix(diffuseColor.rgb, uMarkCol, marks);`
        )
        .replace(
          '#include <emissivemap_fragment>',
          `#include <emissivemap_fragment>
          totalEmissiveRadiance = hpGlow(tp) + hpMarkLight(tp, marks);`
        );
    };
    topMat.customProgramCacheKey = () => 'hp-top';
    this.topMat = topMat;
    const disc = new CircleGeometry((TOUCH_R - 0.6) * MM, 128);
    disc.rotateX(-Math.PI / 2);
    this.disc = new Mesh(disc, topMat);
    this.disc.userData.bloom = true;
    this.touch.add(this.disc);
    const bevel = new LatheGeometry(
      [
        new Vector2((TOUCH_R - 0.6) * MM, 0),
        new Vector2((TOUCH_R - 0.15) * MM, -0.25 * MM),
        new Vector2(TOUCH_R * MM, -0.9 * MM),
        new Vector2((TOUCH_R - 0.1) * MM, -1.6 * MM),
      ],
      128
    );
    this.touch.add(new Mesh(bevel, topMat));

    // what the bloom pass sees of the top: only its light
    this.bloomMat = new ShaderMaterial({
      uniforms: u,
      vertexShader: /* glsl */ `varying vec3 vObj; void main(){ vObj = position; gl_Position = projectionMatrix * modelViewMatrix * vec4(position, 1.0); }`,
      fragmentShader:
        GLOW +
        /* glsl */ `
        void main(){
          vec2 tp = vObj.xz * 100.0;
          gl_FragColor = vec4((hpGlow(tp) + hpMarkLight(tp, hpMarks(tp))) * 0.35, 1.0);
        }`,
    });
    this.disc.userData.bloomMat = this.bloomMat;

    // foot: grey rubber disc
    this.footMat = new MeshStandardMaterial({ color: 0x56575b, roughness: 0.9 });
    const foot = new LatheGeometry(
      [
        new Vector2(0, 0),
        new Vector2(20.6 * MM, 0),
        new Vector2(21.5 * MM, 0.25 * MM),
        new Vector2(21.9 * MM, 0.75 * MM),
      ],
      96
    );
    body.add(new Mesh(foot, this.footMat));

    // cable: out of a grommet low on the back, then flat along the table
    const gy = 5.2;
    const gr = Math.sqrt(R * R - (YC - gy) ** 2);
    const nrm = new Vector3(0, gy - YC, -gr).normalize();
    const start = new Vector3(0, gy, -gr);
    this.grommetMat = new MeshStandardMaterial({ color: 0x3d4146, roughness: 0.75, side: 2 }); // 2 = DoubleSide
    const grom = new Mesh(
      new LatheGeometry(
        [new Vector2(2.6 * MM, 1.2 * MM), new Vector2(4.6 * MM, 1.0 * MM), new Vector2(5.0 * MM, 0), new Vector2(4.9 * MM, -1.2 * MM)],
        40
      ),
      this.grommetMat
    );
    grom.position.copy(start).multiplyScalar(MM);
    grom.quaternion.setFromUnitVectors(new Vector3(0, 1, 0), nrm);
    body.add(grom);
    const p0 = start.clone().addScaledVector(nrm, 0.6);
    const cr = 2.5;
    // down to the table behind it, then away in a lazy curve to the left
    // (away from the Xiaomi, which stands to the right in the scene)
    const z0 = p0.z;
    const path = [
      ...bezier([0, p0.y, z0], [0, p0.y + nrm.y * 5, z0 + nrm.z * 5], [-4, cr, z0 - 10], [-12, cr, z0 - 22], 20),
      ...bezier([-12, cr, z0 - 22], [-24, cr, z0 - 44], [-70, cr, z0 - 62], [-170, cr, z0 - 66], 28).slice(1),
    ].map((q) => [q[0] * MM, q[1] * MM, q[2] * MM]);
    this.cableMat = new MeshPhysicalMaterial({ color: 0xffffff, roughness: 0.7, sheen: 0.5, sheenRoughness: 0.6, side: 2 });
    body.add(new Mesh(tube(path, cr * MM), this.cableMat));

    // soft contact shadow
    const circle = [];
    for (let i = 0; i < 96; i++) {
      const a = (i / 96) * Math.PI * 2;
      circle.push([Math.cos(a), Math.sin(a)]);
    }
    const sh = new Mesh(
      new PlaneGeometry(2.6 * 0.6, 2.6 * 0.6),
      new MeshBasicMaterial({ map: new CanvasTexture(makeShadow(circle)), transparent: true, depthWrite: false, toneMapped: false })
    );
    sh.rotation.x = -Math.PI / 2;
    sh.position.y = 0.0005;
    this.shadow = sh;
    this.group.add(sh);

    this.pick = [this.disc];
  }

  // The room environment, set on the top's own material: envMapIntensity only
  // applies to a material's own envMap (scene.environment ignores it).
  setEnv(tex) {
    this.topMat.envMap = tex;
    this.topMat.needsUpdate = true;
  }

  setBackground(light) {
    this.shadow.material.opacity = light ? 0.55 : 0.8;
  }

  // ----- inputs -----
  setState(s) {
    const prev = this.state;
    this.state = { ...prev, ...s };
    if (prev.volume !== this.state.volume && this.started) this.flash(this.state.volume > prev.volume ? 'up' : 'down');
    this.started = true;
  }

  // A zone from a ray hit on the touch surface.
  zoneAt(hit) {
    const p = this.touch.worldToLocal(hit.point.clone());
    const x = p.x / MM;
    const z = p.z / MM;
    if (Math.hypot(x, z) > TOUCH_R) return null;
    if (x > 7.5) return 'up';
    if (x < -7.5) return 'down';
    return 'play';
  }

  zonePos(zone) {
    return { up: [MARK_X, 0], down: [-MARK_X, 0] }[zone] || [0, 0];
  }

  // where a zone is in world space (tests, tooltips)
  zoneWorld(zone) {
    const [x, z] = this.zonePos(zone);
    return this.touch.localToWorld(new Vector3(x * MM, 0.1 * MM, z * MM));
  }

  hover(zone) {
    this.hoverZone = zone;
  }

  press(zone) {
    this.pressZone = zone;
    if (zone) this.flash(zone);
  }

  flash(zone) {
    const [x, z] = this.zonePos(zone);
    this.uniforms.uFlashPos.value.set(x, z);
    this.uniforms.uMarkHotPos.value.set(x, z);
    this.flashAmt = 1;
    this.hot = zone === 'up' || zone === 'down' ? 1.2 : 0;
  }

  // ----- frame -----
  update(dt, t) {
    const s = this.state;
    const k = (tau) => 1 - Math.exp(-dt / tau);
    const on = s.online !== false;
    const playing = on && s.playing;
    let g = playing ? 0.48 : 0;
    if (playing && !this.reduceMotion) g *= 0.86 + 0.14 * Math.sin(t * Math.PI * 2 * 0.32); // slow breathing
    this.glow += (g - this.glow) * k(0.35);
    this.siri += ((on && s.siri ? 1 : 0) - this.siri) * k(0.25);
    this.flashAmt = Math.max(0, this.flashAmt - dt * (this.reduceMotion ? 6 : 1.7));
    this.hot = Math.max(0, this.hot - dt * 1.4);
    // the +/− light up while it plays, on hover and on a volume change
    const marks = !on ? 0 : playing ? 0.75 : this.hoverZone ? 0.45 : 0;
    this.marksLit += (marks - this.marksLit) * k(0.2);
    const u = this.uniforms;
    u.uT.value = this.reduceMotion ? 0 : t;
    u.uGlow.value = this.glow;
    u.uSiri.value = this.siri;
    u.uFlash.value = this.flashAmt;
    u.uMarks.value = this.marksLit;
    u.uMarkHot.value = this.hot;
    // light on the inner roll: white while playing, the Siri colours cycling
    const rim = this.knitUniforms.uRimGlow.value.setRGB(0.9, 0.9, 0.92).multiplyScalar(this.glow * 0.22 + this.flashAmt * 0.12);
    if (this.siri > 0.001) {
      const ph = (this.reduceMotion ? 0 : t * 0.25) % 1;
      const n = this.siriCols.length;
      const i = Math.floor(ph * n);
      const c = this.siriCols[i].clone().lerp(this.siriCols[(i + 1) % n], ph * n - i);
      rim.add(c.multiplyScalar(this.siri * 0.55));
    }
    // the surface gives a little under the finger
    this.pressAmt += ((this.pressZone ? 1 : 0) - this.pressAmt) * Math.min(1, dt * 22);
    this.touch.position.y = (TOUCH_Y - 0.35 * this.pressAmt) * MM;
  }
}
