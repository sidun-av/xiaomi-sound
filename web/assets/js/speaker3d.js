// The 3D Xiaomi Smart Speaker Pro (2025, OH2P), built procedurally.
// Measurements and details: docs/web-notes.md ("Модель").
//
// Units: 1 scene unit = 100 mm. The speaker stands on y = 0, its front
// (the side with the light strip and the play/pause icon) faces +z.

import {
  BufferAttribute,
  BufferGeometry,
  CanvasTexture,
  CircleGeometry,
  Color,
  DirectionalLight,
  Group,
  HalfFloatType,
  LatheGeometry,
  MathUtils,
  Mesh,
  MeshBasicMaterial,
  MeshLambertMaterial,
  MeshPhysicalMaterial,
  MeshStandardMaterial,
  NeutralToneMapping,
  PerspectiveCamera,
  PlaneGeometry,
  PMREMGenerator,
  Quaternion,
  Raycaster,
  RepeatWrapping,
  RingGeometry,
  Scene,
  ShaderMaterial,
  Shape,
  ShapeGeometry,
  SRGBColorSpace,
  Vector2,
  Vector3,
  WebGLRenderer,
  WebGLRenderTarget,
  OrbitControls,
  RoomEnvironment,
  EffectComposer,
  RenderPass,
  ShaderPass,
  UnrealBloomPass,
  OutputPass,
} from '../../vendor/three/three.bundle.min.js';
import { makeWeave, WEAVE_MM, drawDisc, DISC_MM, makeShadow } from './textures.js';

const MM = 0.01; // mm → scene units
const XIAOMI = 'xiaomi_oh2p'; // device key of this model
const W = 110; // body width, mm
const H = 209; // height, mm
const A = W / 2;
const SQUIRCLE_N = 3.6; // superellipse exponent: fitted to the mi.com top-view drawing (45° radius 1.166)
const RING_N = 192; // samples around the outline

export const LED_COUNT = 12;
// The 12 LEDs sit in one straight row behind the front edge of the top cap
// (52audio teardown photo of the sub-board). LED_SPACING_MM: row ≈ 56 mm long.
const LED_SPACING_MM = 5.1;
// Which physical LED index (led_rgb idx 0..11) is at which slot, slot 0 being
// the left end seen from the front. Verify on the device (light idx 0 only).
export const LED_ORDER = [0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11];

// ---------- outline ----------
function buildOutline(n = SQUIRCLE_N, a = A, count = RING_N) {
  // Dense sample of |x/a|^n + |z/a|^n = 1, then resample by arc length,
  // starting at the front centre (0, +a) and going towards +x.
  const M = 4096;
  const raw = [];
  for (let i = 0; i <= M; i++) {
    const t = Math.PI / 2 - (i / M) * Math.PI * 2;
    const c = Math.cos(t);
    const s = Math.sin(t);
    raw.push([a * Math.sign(c) * Math.pow(Math.abs(c), 2 / n), a * Math.sign(s) * Math.pow(Math.abs(s), 2 / n)]);
  }
  const cum = [0];
  for (let i = 1; i <= M; i++) cum.push(cum[i - 1] + Math.hypot(raw[i][0] - raw[i - 1][0], raw[i][1] - raw[i - 1][1]));
  const P = cum[M];
  const pts = [];
  const nrm = [];
  const s = [];
  let j = 0;
  for (let k = 0; k < count; k++) {
    const target = (k / count) * P;
    while (cum[j + 1] < target) j++;
    const f = (target - cum[j]) / (cum[j + 1] - cum[j] || 1);
    const x = raw[j][0] + (raw[j + 1][0] - raw[j][0]) * f;
    const z = raw[j][1] + (raw[j + 1][1] - raw[j][1]) * f;
    pts.push([x, z]);
    // outward normal = gradient of the implicit function
    let gx = Math.sign(x) * Math.pow(Math.abs(x / a), n - 1);
    let gz = Math.sign(z) * Math.pow(Math.abs(z / a), n - 1);
    const l = Math.hypot(gx, gz) || 1;
    nrm.push([gx / l, gz / l]);
    s.push(target > P / 2 ? target - P : target); // signed, 0 = front centre, + = right
  }
  return { pts, nrm, s, P };
}

const OUTLINE = buildOutline();

// A ring of the outline moved inwards by d mm.
function inset(d) {
  return OUTLINE.pts.map(([x, z], i) => [x - d * OUTLINE.nrm[i][0], z - d * OUTLINE.nrm[i][1]]);
}

// Sweep a profile [(d inset mm, y mm), …] (bottom → top) around the outline.
function sweep(profile, { withS = false } = {}) {
  const N = RING_N;
  const J = profile.length;
  const pos = new Float32Array((N + 1) * J * 3);
  const nor = new Float32Array((N + 1) * J * 3);
  const uv = new Float32Array((N + 1) * J * 2);
  const sAttr = withS ? new Float32Array((N + 1) * J) : null;
  // profile arc length for v
  const vlen = [0];
  for (let j = 1; j < J; j++) {
    vlen.push(vlen[j - 1] + Math.hypot(profile[j][0] - profile[j - 1][0], profile[j][1] - profile[j - 1][1]));
  }
  const step = OUTLINE.P / N;
  for (let j = 0; j < J; j++) {
    const [d, y] = profile[j];
    const jp = Math.min(J - 1, j + 1);
    const jm = Math.max(0, j - 1);
    const dd = profile[jp][0] - profile[jm][0];
    const dy = profile[jp][1] - profile[jm][1];
    for (let i = 0; i <= N; i++) {
      const k = i % N;
      const [x, z] = OUTLINE.pts[k];
      const [nx, nz] = OUTLINE.nrm[k];
      const o = (j * (N + 1) + i) * 3;
      pos[o] = (x - d * nx) * MM;
      pos[o + 1] = y * MM;
      pos[o + 2] = (z - d * nz) * MM;
      // normal = dy * N_out + dd * up
      let ax = dy * nx;
      let ay = dd;
      let az = dy * nz;
      const l = Math.hypot(ax, ay, az) || 1;
      nor[o] = ax / l;
      nor[o + 1] = ay / l;
      nor[o + 2] = az / l;
      const u = (j * (N + 1) + i) * 2;
      uv[u] = (i * step) / WEAVE_MM;
      uv[u + 1] = vlen[j] / WEAVE_MM;
      if (sAttr) sAttr[j * (N + 1) + i] = OUTLINE.s[k];
    }
  }
  const idx = [];
  for (let j = 0; j < J - 1; j++) {
    for (let i = 0; i < N; i++) {
      const a = j * (N + 1) + i;
      const b = a + 1;
      const c = a + (N + 1);
      const e = c + 1;
      idx.push(a, b, c, b, e, c);
    }
  }
  const g = new BufferGeometry();
  g.setAttribute('position', new BufferAttribute(pos, 3));
  g.setAttribute('normal', new BufferAttribute(nor, 3));
  g.setAttribute('uv', new BufferAttribute(uv, 2));
  if (sAttr) g.setAttribute('aS', new BufferAttribute(sAttr, 1));
  g.setIndex(idx);
  return g;
}

function arc(cd, cy, r, a0, a1, steps) {
  // points of a circle (centre in (d, y) space) from angle a0 to a1 (deg);
  // angle 0 = outward (d smaller), 90 = up
  const out = [];
  for (let i = 0; i <= steps; i++) {
    const a = MathUtils.degToRad(a0 + ((a1 - a0) * i) / steps);
    out.push([cd - r * Math.cos(a), cy + r * Math.sin(a)]);
  }
  return out;
}

// A flat face: the outline inset by d, at height y, facing up or down.
function face(d, y, up = true) {
  const shape = new Shape();
  const ring = inset(d);
  ring.forEach(([x, z], i) => (i ? shape.lineTo(x * MM, -z * MM) : shape.moveTo(x * MM, -z * MM)));
  shape.closePath();
  const g = new ShapeGeometry(shape, 1);
  g.rotateX(-Math.PI / 2); // shape xy → xz (y=-z → z)
  if (!up) g.rotateX(Math.PI);
  g.translate(0, y * MM, 0);
  return g;
}

// ---------- shader patches ----------
const ledHeader = /* glsl */ `
uniform vec3 uLed[${LED_COUNT}];
uniform vec3 uLedPos[${LED_COUNT}];
uniform float uLedS[${LED_COUNT}];
`;

// The light-guide ring: each LED lights a soft patch around its position
// along the front edge, with a long faint tail into the corners.
function patchBand(mat, uniforms) {
  mat.onBeforeCompile = (sh) => {
    Object.assign(sh.uniforms, uniforms);
    sh.vertexShader = sh.vertexShader
      .replace('#include <common>', '#include <common>\nattribute float aS;\nvarying float vS;\nvarying float vY;')
      .replace('#include <begin_vertex>', '#include <begin_vertex>\nvS = aS;\nvY = position.y;');
    sh.fragmentShader = sh.fragmentShader
      .replace('#include <common>', '#include <common>\nvarying float vS;\nvarying float vY;\n' + ledHeader)
      .replace(
        '#include <emissivemap_fragment>',
        `#include <emissivemap_fragment>
        vec3 band = vec3(0.0);
        for (int i = 0; i < ${LED_COUNT}; i++) {
          float d = vS - uLedS[i];
          band += uLed[i] * (exp(-d * d / 26.0) + 0.22 * exp(-abs(d) / 16.0));
        }
        totalEmissiveRadiance += band;`
      );
  };
  mat.customProgramCacheKey = () => 'band';
}

// Spill: the strip's light falling on the fabric and the cap just around it.
function patchSpill(mat, uniforms, strength, key) {
  const prev = mat.onBeforeCompile;
  mat.onBeforeCompile = (sh, r) => {
    if (prev) prev(sh, r);
    Object.assign(sh.uniforms, uniforms);
    sh.uniforms.uSpill = { value: strength };
    sh.vertexShader = sh.vertexShader
      .replace('#include <common>', '#include <common>\nvarying vec3 vObj;')
      .replace('#include <begin_vertex>', '#include <begin_vertex>\nvObj = position;');
    sh.fragmentShader = sh.fragmentShader
      .replace('#include <common>', '#include <common>\nvarying vec3 vObj;\nuniform float uSpill;\n' + ledHeader)
      .replace(
        '#include <emissivemap_fragment>',
        `#include <emissivemap_fragment>
        vec3 spill = vec3(0.0);
        for (int i = 0; i < ${LED_COUNT}; i++) {
          vec3 dv = vObj - uLedPos[i];
          dv.y *= 1.6;
          spill += uLed[i] * exp(-dot(dv, dv) / 0.0072);
        }
        totalEmissiveRadiance += spill * uSpill;`
      );
  };
  mat.customProgramCacheKey = () => 'spill-' + key;
}

// Composite: the scene plus the bloom of the light strip only.
const MixShader = {
  uniforms: { baseTexture: { value: null }, bloomTexture: { value: null }, uBloom: { value: 1 } },
  vertexShader: /* glsl */ `varying vec2 vUv; void main(){ vUv = uv; gl_Position = projectionMatrix * modelViewMatrix * vec4(position, 1.0); }`,
  fragmentShader: /* glsl */ `
    uniform sampler2D baseTexture; uniform sampler2D bloomTexture; uniform float uBloom; varying vec2 vUv;
    void main(){ vec4 b = texture2D(baseTexture, vUv); gl_FragColor = vec4(b.rgb + uBloom * texture2D(bloomTexture, vUv).rgb, b.a); }`,
};

// Last pass: lay the (already tone-mapped) picture over the page colour, so
// the stage background is exactly the CSS colour, untouched by tone mapping.
const BgShader = {
  uniforms: { tDiffuse: { value: null }, uBg: { value: new Color(1, 1, 1) } },
  vertexShader: MixShader.vertexShader,
  fragmentShader: /* glsl */ `
    uniform sampler2D tDiffuse; uniform vec3 uBg; varying vec2 vUv;
    void main(){ vec4 c = texture2D(tDiffuse, vUv); gl_FragColor = vec4(c.rgb + uBg * (1.0 - clamp(c.a, 0.0, 1.0)), 1.0); }`,
};

// ---------- the model ----------
export class Speaker3D {
  constructor(container, { onButton, onHover, onBandClick, lowPower = false } = {}) {
    this.container = container;
    this.onButton = onButton || (() => {});
    this.onHover = onHover || (() => {});
    this.onBandClick = onBandClick || (() => {});
    this.lowPower = lowPower;
    this.reduceMotion = matchMedia('(prefers-reduced-motion: reduce)').matches;
    this.led = Array.from({ length: LED_COUNT }, () => new Color(0, 0, 0)); // shown (linear)
    this.ledTarget = Array.from({ length: LED_COUNT }, () => new Color(0, 0, 0));
    this.playing = false;
    this.offline = false;
    this.hoverZone = null;
    this.pressZone = null;
    this.pressAmt = 0;
    this.lastUser = -1e9;
    this.sway = 0;
    // other devices (HomePod mini …) share the scene at true scale; one is shown
    this.devices = {};
    this.active = XIAOMI;
    this.trans = null;
    this._init();
  }

  _init() {
    const el = this.container;
    const renderer = new WebGLRenderer({ antialias: true, powerPreference: 'high-performance' });
    this.dpr = Math.min(window.devicePixelRatio || 1, this.lowPower ? 1.5 : 2);
    renderer.setPixelRatio(this.dpr);
    renderer.toneMapping = NeutralToneMapping;
    renderer.toneMappingExposure = 1.0;
    renderer.outputColorSpace = SRGBColorSpace;
    el.appendChild(renderer.domElement);
    renderer.domElement.setAttribute('aria-hidden', 'true');
    this.renderer = renderer;

    const scene = new Scene();
    this.scene = scene;
    const pmrem = new PMREMGenerator(renderer);
    scene.environment = pmrem.fromScene(new RoomEnvironment(), 0.04).texture;
    scene.environmentIntensity = 0.85;

    const key = new DirectionalLight(0xffffff, 1.6);
    key.position.set(-2.5, 5, 4);
    scene.add(key);
    const rim = new DirectionalLight(0xdfe6ff, 0.9);
    rim.position.set(3, 2.5, -3.5);
    scene.add(rim);

    const camera = new PerspectiveCamera(26, 1, 0.1, 100);
    this.camera = camera;
    this.target = new Vector3(0, H * MM * 0.41, 0);

    // shared LED uniforms
    const ledPos = [];
    const ledS = [];
    const front = OUTLINE.pts[0][1];
    for (let i = 0; i < LED_COUNT; i++) {
      const s = (i - (LED_COUNT - 1) / 2) * LED_SPACING_MM;
      ledS.push(s);
      ledPos.push(new Vector3(s * MM, 202.7 * MM, (front - 6.8) * MM));
    }
    this.uniforms = {
      uLed: { value: this.led },
      uLedPos: { value: ledPos },
      uLedS: { value: ledS },
    };

    this.model = new Group();
    this.body = new Group(); // scaled a hair when music plays
    this.model.add(this.body);
    scene.add(this.model);
    this._buildSpeaker();
    this._buildShadow();
    this.devices[XIAOMI] = {
      group: this.model,
      target: this.target.clone(),
      view: { az: 30, el: 21 },
      fit: (aspect, tanHalf) => {
        const fitH = (H * MM * 1.62) / 2 / tanHalf;
        return Math.max(fitH, fitH / Math.min(1, aspect * 1.75));
      },
    };

    // post-processing: selective bloom of the strip
    const size = new Vector2(1, 1);
    this.bloomComposer = new EffectComposer(renderer);
    this.bloomComposer.renderToScreen = false;
    this.bloomComposer.addPass(new RenderPass(scene, camera));
    this.bloomPass = new UnrealBloomPass(size, 0.55, 0.32, 0.0);
    this.bloomComposer.addPass(this.bloomPass);
    // MSAA in the composer's target: the renderer's own antialias does not
    // reach render targets
    this.finalComposer = new EffectComposer(
      renderer,
      new WebGLRenderTarget(1, 1, { type: HalfFloatType, samples: this.lowPower ? 2 : 4 })
    );
    this.finalComposer.addPass(new RenderPass(scene, camera, null, new Color(0, 0, 0), 0));
    this.mixPass = new ShaderPass(new ShaderMaterial(MixShader), 'baseTexture');
    this.mixPass.material.uniforms.bloomTexture.value = this.bloomComposer.renderTarget2.texture;
    this.mixPass.needsSwap = true;
    this.finalComposer.addPass(this.mixPass);
    this.finalComposer.addPass(new OutputPass());
    this.bgPass = new ShaderPass(new ShaderMaterial(BgShader));
    this.finalComposer.addPass(this.bgPass);
    this.black = new MeshBasicMaterial({ color: 0x000000 });
    // the strip in the bloom pass: its LED light only, no reflections
    this.bandGlow = new MeshLambertMaterial({ color: 0x000000 });
    patchBand(this.bandGlow, this.uniforms);

    this._bindPointer();
    const controls = new OrbitControls(camera, renderer.domElement);
    controls.target.copy(this.target);
    controls.enableDamping = true;
    controls.dampingFactor = 0.08;
    controls.enablePan = false;
    controls.rotateSpeed = 0.7;
    controls.minPolarAngle = MathUtils.degToRad(28);
    controls.maxPolarAngle = MathUtils.degToRad(96);
    controls.addEventListener('start', () => (this.lastUser = performance.now()));
    controls.addEventListener('change', () => (this.lastUser = Math.max(this.lastUser, performance.now() - 5000)));
    this.controls = controls;
    // let the page scroll vertically over the model on touch screens
    renderer.domElement.style.touchAction = 'pan-y';

    this._resize();
    this.ro = new ResizeObserver(() => this._resize());
    this.ro.observe(el);
    this.visible = true;
    this.io = new IntersectionObserver((e) => (this.visible = e[0].isIntersecting));
    this.io.observe(el);
    this.t0 = performance.now();
    this.prev = this.t0;
    this.frames = 0;
    this.fpsT = this.t0;
    this.fps = 0;
    renderer.setAnimationLoop(() => this._frame());
  }

  setBackground(css) {
    // the colour is used after tone mapping and sRGB encoding: keep it as is
    const srgb = { r: 1, g: 1, b: 1 };
    new Color().setStyle(css).getRGB(srgb, SRGBColorSpace);
    this.bgPass.material.uniforms.uBg.value.setRGB(srgb.r, srgb.g, srgb.b); // raw, no conversion
    const light = srgb.r + srgb.g + srgb.b > 1.5;
    this.bgLight = light;
    this.shadow.material.opacity = light ? 1 : 0.9;
    for (const d of Object.values(this.devices)) if (d.setBackground) d.setBackground(light);
    this.mixPass.material.uniforms.uBloom.value = light ? 0.7 : 0.75;
  }

  _buildSpeaker() {
    const body = this.body;
    // Fabric shell: rolls under to the base at the bottom and over the top
    // edge up to the light ring.
    const fabricProfile = [
      ...arc(6.5, 10.5, 6.5, -78, 0, 12),
      [0, 60],
      [0, 130],
      ...arc(8, 194, 8, 0, 80, 16),
    ];
    const weave = makeWeave(512);
    const fmap = new CanvasTexture(weave.color);
    fmap.colorSpace = SRGBColorSpace;
    const fnorm = new CanvasTexture(weave.normal);
    const aniso = this.renderer.capabilities.getMaxAnisotropy();
    for (const t of [fmap, fnorm]) {
      t.wrapS = t.wrapT = RepeatWrapping;
      t.anisotropy = Math.min(8, aniso);
    }
    const fabricMat = new MeshPhysicalMaterial({
      color: 0xffffff,
      map: fmap,
      normalMap: fnorm,
      normalScale: new Vector2(1.0, 1.0),
      roughness: 0.93,
      metalness: 0,
      sheen: 1,
      sheenRoughness: 0.5,
      sheenColor: new Color(0x3c3d42),
    });
    patchSpill(fabricMat, this.uniforms, 0.42, 'fabric');
    this.fabricMat = fabricMat;
    const fabric = new Mesh(sweep(fabricProfile), fabricMat);
    body.add(fabric);

    // Light guide: a thin translucent grey ring between fabric and cap.
    const top = fabricProfile[fabricProfile.length - 1];
    const ringProfile = [
      [top[0] - 0.05, top[1]],
      [top[0] - 0.25, top[1] + 0.35],
      [top[0] - 0.3, top[1] + 0.9],
      [top[0] - 0.25, top[1] + 1.45],
      [top[0] - 0.05, top[1] + 1.75],
    ];
    const ringMat = new MeshPhysicalMaterial({
      color: 0x4a4c51,
      roughness: 0.55,
      metalness: 0,
      emissive: 0x000000,
    });
    patchBand(ringMat, this.uniforms);
    this.band = new Mesh(sweep(ringProfile, { withS: true }), ringMat);
    this.band.userData.bloom = true;
    body.add(this.band);

    // Cap: short side, rounded edge, flat top at 209 mm.
    const ct = ringProfile[ringProfile.length - 1];
    // the cap's top surface curves straight down into the ring
    const capR = 3.2;
    const cd = ct[0] + 0.2 + capR;
    const capProfile = [[ct[0] + 0.05, ct[1]], [ct[0] + 0.2, ct[1] + 0.4], ...arc(cd, H - capR, capR, 0, 90, 16)];
    const capMat = new MeshPhysicalMaterial({
      color: 0x323338,
      roughness: 0.55,
      metalness: 0,
      clearcoat: 0.08,
      clearcoatRoughness: 0.6,
    });
    patchSpill(capMat, this.uniforms, 0.12, 'cap');
    body.add(new Mesh(sweep(capProfile), capMat));
    const capTopD = capProfile[capProfile.length - 1][0];
    body.add(new Mesh(face(capTopD, H, true), capMat));

    // Six microphone holes on a 40 mm circle (top, bottom and four at ±30°).
    const holeMat = new MeshBasicMaterial({ color: 0x050505 });
    const holeGeo = new CircleGeometry(0.55 * MM, 16);
    holeGeo.rotateX(-Math.PI / 2);
    for (const deg of [90, 30, -30, -90, -150, 150]) {
      const a = MathUtils.degToRad(deg);
      const h = new Mesh(holeGeo, holeMat);
      h.position.set(Math.cos(a) * 40 * MM, H * MM + 0.0004, -Math.sin(a) * 40 * MM);
      body.add(h);
    }

    // The button disc: one rocker over four micro-switches.
    const R = DISC_MM / 2;
    const groove = new Mesh(
      new RingGeometry((R - 0.1) * MM, (R + 0.55) * MM, 96),
      new MeshBasicMaterial({ color: 0x0a0a0b })
    );
    groove.rotation.x = -Math.PI / 2;
    groove.position.y = H * MM + 0.0003;
    body.add(groove);
    this.disc = new Group();
    this.disc.position.set(0, H * MM, 0);
    body.add(this.disc);
    const rim = new LatheGeometry(
      [
        new Vector2((R - 0.1) * MM, -0.6 * MM),
        new Vector2(R * MM, 0.05 * MM),
        new Vector2((R - 0.25) * MM, 0.4 * MM),
        new Vector2((R - 0.9) * MM, 0.55 * MM),
      ],
      96
    );
    const discCanvas = document.createElement('canvas');
    discCanvas.width = discCanvas.height = 1024;
    drawDisc(discCanvas);
    const glowCanvas = document.createElement('canvas');
    glowCanvas.width = glowCanvas.height = 512;
    drawDisc(glowCanvas, { glow: true });
    this.discCanvas = discCanvas;
    this.glowCanvas = glowCanvas;
    this.discTex = new CanvasTexture(discCanvas);
    this.discTex.colorSpace = SRGBColorSpace;
    this.discTex.anisotropy = Math.min(8, this.renderer.capabilities.getMaxAnisotropy());
    this.glowTex = new CanvasTexture(glowCanvas);
    this.glowTex.colorSpace = SRGBColorSpace;
    const discMat = new MeshPhysicalMaterial({
      color: 0xffffff,
      map: this.discTex,
      roughness: 0.48,
      clearcoat: 0.35,
      clearcoatRoughness: 0.35,
      emissive: 0xffffff,
      emissiveMap: this.glowTex,
      emissiveIntensity: 0,
    });
    this.discMat = discMat;
    const rimMesh = new Mesh(rim, new MeshPhysicalMaterial({ color: 0x2a2b2e, roughness: 0.5, clearcoat: 0.3 }));
    this.disc.add(rimMesh);
    const discTop = new CircleGeometry((R - 0.9) * MM, 96);
    discTop.rotateX(-Math.PI / 2);
    discTop.translate(0, 0.55 * MM, 0);
    this.discTop = new Mesh(discTop, discMat);
    this.disc.add(this.discTop);
    // the planar UVs of CircleGeometry map +x→u, +z (front)→ bottom of the canvas: as drawn.

    // Base plinth and bottom.
    const fb = fabricProfile[0];
    const baseProfile = [[6.4, 0], ...arc(6.4, 1.6, 1.6, -90, 0, 6).slice(1), [fb[0] - 0.3, fb[1] - 0.2], [fb[0] + 0.3, fb[1] + 0.3]];
    const baseMat = new MeshStandardMaterial({ color: 0x1c1c1e, roughness: 0.78 });
    body.add(new Mesh(sweep(baseProfile), baseMat));
    body.add(new Mesh(face(6.4, 0, false), baseMat));
  }

  _buildShadow() {
    const norm = OUTLINE.pts.map(([x, z]) => [x / A, z / A]);
    const tex = new CanvasTexture(makeShadow(norm));
    const m = new Mesh(
      new PlaneGeometry(2.6, 2.6),
      new MeshBasicMaterial({ map: tex, transparent: true, depthWrite: false, toneMapped: false })
    );
    m.rotation.x = -Math.PI / 2;
    m.position.y = 0.0005;
    this.shadow = m;
    this.model.add(m);
  }

  // ----- inputs -----
  // colours: 12 × "#rrggbb" in physical LED order.
  setLeds(colours) {
    for (let slot = 0; slot < LED_COUNT; slot++) {
      const hex = colours && colours[LED_ORDER[slot]];
      const c = this.ledTarget[slot];
      if (typeof hex === 'string' && /^#?[0-9a-f]{6}$/i.test(hex)) {
        c.set(hex.startsWith('#') ? hex : '#' + hex); // → linear
        c.multiplyScalar(1.9);
      } else c.setRGB(0, 0, 0);
    }
  }
  setPlaying(on) {
    this.playing = !!on;
  }
  setOffline(on) {
    this.offline = !!on;
  }

  // ----- pointer: hover / press the disc, click the strip -----
  _zoneAt(ev) {
    const r = this.renderer.domElement.getBoundingClientRect();
    const p = new Vector2(((ev.clientX - r.left) / r.width) * 2 - 1, -((ev.clientY - r.top) / r.height) * 2 + 1);
    this.ray = this.ray || new Raycaster();
    this.ray.setFromCamera(p, this.camera);
    if (this.trans) return null;
    const other = this._other();
    if (other) {
      const oh = this.ray.intersectObjects(other.pick, false);
      return oh.length ? other.zoneAt(oh[0]) : null;
    }
    const hits = this.ray.intersectObjects([this.discTop, this.band], false);
    if (!hits.length) return null;
    if (hits[0].object === this.band) return 'band';
    const local = this.disc.worldToLocal(hits[0].point.clone());
    const x = local.x / MM;
    const z = local.z / MM;
    const rr = Math.hypot(x, z);
    if (rr < 11) return null; // the wordmark: no switch under it
    const ang = Math.atan2(-z, x) * (180 / Math.PI); // 0 = right, 90 = back
    if (ang > -45 && ang <= 45) return 'up';
    if (ang > 45 && ang <= 135) return 'mic';
    if (ang <= -45 && ang > -135) return 'play';
    return 'down';
  }

  _bindPointer() {
    const el = this.renderer.domElement;
    // registered before OrbitControls so a press on a button does not rotate
    el.addEventListener('pointerdown', (ev) => {
      const z = this._zoneAt(ev);
      if (!z) return;
      this.controls && (this.controls.enabled = false);
      if (z === 'band') {
        this.onBandClick();
        setTimeout(() => this.controls && (this.controls.enabled = true));
        return;
      }
      this.pressZone = z;
      if (this._other()) this._other().press(z);
      this.lastUser = performance.now();
      el.setPointerCapture(ev.pointerId);
      this.onButton(z, 'press');
      if (z === 'up' || z === 'down') {
        this.repeat = setTimeout(() => {
          this.repeat = setInterval(() => this.onButton(z, 'repeat'), 220);
        }, 450);
      }
    });
    const end = (ev) => {
      if (!this.pressZone) return;
      clearTimeout(this.repeat);
      clearInterval(this.repeat);
      const z = this.pressZone;
      this.pressZone = null;
      if (this._other()) this._other().press(null);
      if (ev.type === 'pointerup') this.onButton(z, 'release');
      setTimeout(() => this.controls && (this.controls.enabled = true));
    };
    el.addEventListener('pointerup', end);
    el.addEventListener('pointercancel', end);
    el.addEventListener('pointermove', (ev) => {
      if (ev.buttons && !this.pressZone) return; // orbiting
      const z = this._zoneAt(ev);
      el.style.cursor = z ? 'pointer' : 'grab';
      if (z !== this.hoverZone) {
        this.hoverZone = z;
        this._drawHover();
      }
      this.onHover(z, ev.clientX, ev.clientY);
    });
    el.addEventListener('pointerleave', () => {
      if (this.hoverZone) {
        this.hoverZone = null;
        this._drawHover();
      }
      this.onHover(null);
    });
  }

  _drawHover() {
    if (this._other()) {
      this._other().hover(this.hoverZone);
      return;
    }
    const z = this.hoverZone === 'band' ? null : this.hoverZone;
    drawDisc(this.discCanvas, { highlight: z });
    drawDisc(this.glowCanvas, { glow: true, highlight: z });
    this.discTex.needsUpdate = true;
    this.glowTex.needsUpdate = true;
    this.discMat.emissiveIntensity = z ? 0.35 : 0;
  }

  // Where a button icon is on screen (client px) — for tests.
  zoneScreen(zone) {
    if (this._other()) {
      const w = this._other().zoneWorld(zone).project(this.camera);
      const rr = this.renderer.domElement.getBoundingClientRect();
      return { x: rr.left + ((w.x + 1) / 2) * rr.width, y: rr.top + ((1 - w.y) / 2) * rr.height };
    }
    const off = { up: [21, 0], down: [-21, 0], mic: [0, -21], play: [0, 21] }[zone] || [0, 0];
    const p = new Vector3(off[0] * MM, 0.6 * MM, off[1] * MM);
    this.disc.localToWorld(p);
    p.project(this.camera);
    const r = this.renderer.domElement.getBoundingClientRect();
    return { x: r.left + ((p.x + 1) / 2) * r.width, y: r.top + ((1 - p.y) / 2) * r.height };
  }

  // Press the model's button from outside (a hardware button event).
  flash(zone) {
    if (this._other()) return this._other().flash(zone);
    this.extPress = { zone, t: performance.now() };
  }

  // ----- frame -----
  _resize() {
    const w = this.container.clientWidth || 1;
    const h = this.container.clientHeight || 1;
    this.renderer.setSize(w, h, false);
    this.camera.aspect = w / h;
    // fit the shown device (with some air) into the view
    const dist = this._fitDist(this.active);
    if (this.trans) {
      this.trans.toDist = dist; // the switch animation lands on the new framing
    } else if (!this.placed) {
      this.camera.position.copy(this.target).addScaledVector(viewDir(this.devices[this.active].view), dist);
      this.placed = true;
    } else {
      const dir = this.camera.position.clone().sub(this.target).setLength(dist);
      this.camera.position.copy(this.target).add(dir);
    }
    if (this.controls && !this.trans) {
      this.controls.minDistance = dist * 0.62;
      this.controls.maxDistance = dist * 1.5;
    }
    this.camera.updateProjectionMatrix();
    const pr = this.renderer.getPixelRatio();
    this.bloomComposer.setPixelRatio(pr);
    this.finalComposer.setPixelRatio(pr);
    this.bloomComposer.setSize(w, h);
    this.finalComposer.setSize(w, h);
    const bs = this.lowPower ? 0.35 : 0.5;
    this.bloomPass.resolution.set(w * bs, h * bs);
  }

  // ----- devices -----
  _fitDist(key) {
    const tanHalf = Math.tan(MathUtils.degToRad(this.camera.fov / 2));
    const ref = this.devices[XIAOMI].fit(this.camera.aspect, tanHalf);
    return key === XIAOMI ? ref : this.devices[key].fit(this.camera.aspect, tanHalf, ref);
  }
  _worldTarget(key) {
    const d = this.devices[key];
    return d.target.clone().add(d.group.position);
  }
  // the shown device when it is not the Xiaomi
  _other() {
    return this.active === XIAOMI ? null : this.devices[this.active];
  }

  // Add another device model next to the Xiaomi (offsetX scene units, true scale).
  addDevice(key, dev, offsetX = -2.4) {
    dev.group.position.x = offsetX;
    dev.group.visible = false;
    this.scene.add(dev.group);
    this.devices[key] = dev;
    if (dev.setEnv) dev.setEnv(this.scene.environment);
    if (dev.setBackground) dev.setBackground(this.bgLight !== false);
  }

  // Show a device: the camera glides over (both models visible on the way, at
  // their real relative size) and frames the new one.
  showDevice(key, { animate = true } = {}) {
    if (!this.devices[key] || (key === this.active && !this.trans)) return;
    const from = this.active;
    this.active = key;
    this.hoverZone = null;
    this.pressZone = null;
    const toT = this._worldTarget(key);
    const toDist = this._fitDist(key);
    const toDir = viewDir(this.devices[key].view);
    if (!animate || this.reduceMotion || !this.placed) {
      this.trans = null;
      for (const [k, d] of Object.entries(this.devices)) d.group.visible = k === key;
      this.target.copy(toT);
      this.controls.target.copy(toT);
      this.camera.position.copy(toT).addScaledVector(toDir, toDist);
      this.controls.minDistance = toDist * 0.62;
      this.controls.maxDistance = toDist * 1.5;
      this.controls.enabled = true;
      return;
    }
    for (const [k, d] of Object.entries(this.devices)) d.group.visible = k === key || k === from || d.group.visible;
    const fromT = this.controls.target.clone();
    this.trans = {
      t0: performance.now(),
      dur: 1150,
      fromT,
      toT,
      fromDist: this.camera.position.distanceTo(fromT),
      toDist,
      fromDir: this.camera.position.clone().sub(fromT).normalize(),
      toDir,
    };
    this.controls.enabled = false;
    this.controls.minDistance = 0;
    this.controls.maxDistance = 1000;
  }

  _stepTransition(now) {
    const tr = this.trans;
    const p = Math.min(1, (now - tr.t0) / tr.dur);
    const e = p < 0.5 ? 4 * p * p * p : 1 - Math.pow(-2 * p + 2, 3) / 2;
    const tgt = tr.fromT.clone().lerp(tr.toT, e);
    const dir = tr.fromDir.clone().lerp(tr.toDir, e).normalize();
    // pull back half-way so both devices stand side by side at their real sizes
    const apart = tr.fromT.distanceTo(tr.toT);
    const tanHalf = Math.tan(MathUtils.degToRad(this.camera.fov / 2));
    const both = ((apart + 1.4) / 2 / tanHalf / Math.min(1, this.camera.aspect)) * 1.05;
    const base = tr.fromDist * Math.pow(tr.toDist / tr.fromDist, e);
    const dist = base + Math.max(0, both - base) * Math.sin(Math.PI * e);
    this.target.copy(tgt);
    this.controls.target.copy(tgt);
    this.camera.position.copy(tgt).addScaledVector(dir, dist);
    if (p >= 1) {
      this.trans = null;
      for (const [k, d] of Object.entries(this.devices)) d.group.visible = k === this.active;
      this.controls.minDistance = tr.toDist * 0.62;
      this.controls.maxDistance = tr.toDist * 1.5;
      this.controls.enabled = true;
    }
  }

  _frame() {
    const now = performance.now();
    const dt = Math.min(0.05, (now - this.prev) / 1000);
    this.prev = now;
    this.frames++;
    if (now - this.fpsT > 1000) {
      this.fps = (this.frames * 1000) / (now - this.fpsT);
      this.frames = 0;
      this.fpsT = now;
      // too slow for this screen: render fewer pixels (never below 1×)
      this.slow = this.visible && !document.hidden && this.fps < 48 ? (this.slow || 0) + 1 : 0;
      if (this.slow >= 2 && this.renderer.getPixelRatio() > 1) {
        this.renderer.setPixelRatio(Math.max(1, this.renderer.getPixelRatio() - 0.25));
        this._resize();
        this.slow = 0;
      }
    }
    if (!this.visible || document.hidden) return;
    const t = (now - this.t0) / 1000;

    // LEDs: ease towards the latest frame (frames come ≤ 15/s)
    const k = 1 - Math.exp(-dt / 0.06);
    for (let i = 0; i < LED_COUNT; i++) {
      const target = this.offline ? this.black.color : this.ledTarget[i];
      this.led[i].lerp(target, k);
    }

    // no idle sway: the model stays still; it turns only when dragged
    for (const [k, d] of Object.entries(this.devices)) if (k !== XIAOMI && d.group.visible) d.update(dt, t);
    if (this.trans) this._stepTransition(now);

    // music: a barely visible breathing of the body
    const pulse = this.playing && !this.reduceMotion ? 1 + 0.0035 * (0.5 + 0.5 * Math.sin(t * Math.PI * 2 * 1.9)) : 1;
    this.body.scale.set(pulse, 1, pulse);

    // button press animation: tilt the rocker towards the pressed icon
    let zone = this.pressZone;
    if (!zone && this.extPress && now - this.extPress.t < 180) zone = this.extPress.zone;
    if (zone) this.lastZone = zone;
    this.pressAmt += ((zone ? 1 : 0) - this.pressAmt) * Math.min(1, dt * 22);
    const dirs = { up: [1, 0], down: [-1, 0], mic: [0, -1], play: [0, 1] };
    const d = dirs[this.lastZone] || [0, 1];
    const axis = new Vector3(d[1], 0, -d[0]).normalize();
    this.disc.quaternion.copy(new Quaternion().setFromAxisAngle(axis, MathUtils.degToRad(2.2) * this.pressAmt));
    this.disc.position.y = H * MM - 0.35 * MM * this.pressAmt;

    this.controls.update();

    // selective bloom: everything but the strip renders black
    const saved = [];
    this.scene.traverse((o) => {
      if (o.isMesh) {
        saved.push([o, o.material]);
        o.material = o.userData.bloom ? o.userData.bloomMat || this.bandGlow : this.black;
      }
    });
    this.bloomComposer.render();
    for (const [o, m] of saved) o.material = m;
    this.finalComposer.render();
  }

  dispose() {
    this.renderer.setAnimationLoop(null);
    this.ro.disconnect();
    this.io.disconnect();
    this.renderer.dispose();
  }
}

// camera direction for a view {az, el} in degrees (az 0 = from the front)
function viewDir({ az, el }) {
  const a = MathUtils.degToRad(az);
  const e = MathUtils.degToRad(el);
  return new Vector3(Math.cos(e) * Math.sin(a), Math.sin(e), Math.cos(e) * Math.cos(a));
}

export function webglAvailable() {
  try {
    const c = document.createElement('canvas');
    return !!(c.getContext('webgl2') || c.getContext('webgl'));
  } catch {
    return false;
  }
}
