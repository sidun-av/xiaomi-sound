#!/usr/bin/env node
// Dev-only smoke test against the mock (node web/dev/mock-server.mjs --admin):
// presses the model's buttons, checks the API saw it, checks offline and
// rollback. Same env as shots.mjs (PLAYWRIGHT_CORE, CHROME).
//   node web/dev/smoke.mjs http://127.0.0.1:8791 out-dir
import path from 'node:path';

const pw = await import(process.env.PLAYWRIGHT_CORE ? path.join(process.env.PLAYWRIGHT_CORE, 'index.mjs') : 'playwright-core');
const chromium = pw.chromium || pw.default.chromium;
const [base = 'http://127.0.0.1:8791', out = '.'] = process.argv.slice(2);
const browser = await chromium.launch({ executablePath: process.env.CHROME || undefined, args: ['--use-angle=metal', '--ignore-gpu-blocklist'] });
const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
const errors = [];
page.on('pageerror', (e) => errors.push(e.message));
page.on('console', (m) => m.type() === 'error' && !/status of 503/.test(m.text()) && errors.push(m.text())); // 503 = the forced offline call
const state = async () => (await (await fetch(base + '/api/state')).json()).device;
const post = (p, b) => fetch(base + p, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(b) });
let fails = 0;
const check = (ok, msg) => {
  console.log((ok ? 'ok   ' : 'FAIL ') + msg);
  if (!ok) fails++;
};

await page.goto(base + '/');
await page.waitForFunction(() => window.__speaker && window.__speaker.fps > 0, null, { timeout: 15000 });
await page.waitForTimeout(800);
await page.evaluate(() => (window.__speaker.lastUser = performance.now() + 1e9)); // stop the sway
await page.waitForTimeout(1500);

const at = (z) => page.evaluate((z) => window.__speaker.zoneScreen(z), z);
// hover shows a tooltip
let p = await at('up');
await page.mouse.move(p.x, p.y);
await page.waitForTimeout(300);
const tip = await page.textContent('#tip');
check((await page.isVisible('#tip')) && /Громче/.test(tip), `hover "+" shows tooltip (${tip})`);
await page.screenshot({ path: path.join(out, 'hover-up.png'), clip: { x: p.x - 200, y: p.y - 150, width: 400, height: 300 } });

// press +
const v0 = (await state()).volume;
await page.mouse.down();
await page.waitForTimeout(120);
await page.screenshot({ path: path.join(out, 'press-up.png'), clip: { x: p.x - 200, y: p.y - 150, width: 400, height: 300 } });
await page.mouse.up();
await page.waitForTimeout(700);
const v1 = (await state()).volume;
check(v1 === Math.min(100, v0 + 5), `press "+" → volume ${v0} → ${v1}`);
check((await page.inputValue('#vol')) === String(v1), 'volume slider follows');

// press −
p = await at('down');
await page.mouse.move(p.x, p.y);
await page.mouse.down();
await page.mouse.up();
await page.waitForTimeout(700);
check((await state()).volume === v1 - 5, 'press "−" → volume down');

// mic
p = await at('mic');
const m0 = (await state()).mic_muted;
await page.mouse.move(p.x, p.y);
await page.mouse.down();
await page.mouse.up();
await page.waitForTimeout(700);
check((await state()).mic_muted === !m0, 'press mic → mic_muted toggled');
check(await page.isVisible('#mic-chip'), 'mic-off chip on the stage');
await page.mouse.down();
await page.mouse.up();
await page.waitForTimeout(500);

// play/pause
p = await at('play');
const pl0 = (await state()).airplay.playing;
await page.mouse.move(p.x, p.y);
await page.mouse.down();
await page.mouse.up();
await page.waitForTimeout(700);
check((await state()).airplay.playing === !pl0, 'press play → playing toggled');

// led frames reach the model
const lit = await page.evaluate(() => window.__speaker.led.some((c) => c.r + c.g + c.b > 0.01));
check(lit, 'LED frames light the band');

// panel → API: lighting solid red
await page.click('#light-mode [data-value="solid"]');
await page.click('#swatches [data-value="#ff3b30"]');
await page.waitForTimeout(800);
const L = (await state()).led;
check(L.mode === 'solid' && L.color === '#ff3b30', `lighting set to solid red (${L.mode} ${L.color})`);
await page.waitForTimeout(800);
await page.screenshot({ path: path.join(out, 'red-band.png') });

// eq preset
await page.click('#eq-presets [data-value="voice"]');
await page.waitForTimeout(700);
check((await state()).eq[5] === 3.5, 'EQ preset "voice" applied');

// voice phase chip
await post('/dev/voice', { phase: 'listening' });
await page.waitForTimeout(600);
check(await page.isVisible('#voice-chip'), 'voice chip shows while listening');
await page.screenshot({ path: path.join(out, 'listening.png') });
await post('/dev/voice', { phase: 'idle' });

// offline
await post('/dev/offline', { on: true });
await page.waitForTimeout(800);
check((await page.getAttribute('#app', 'data-conn')) === 'offline', 'speaker offline state');
check(await page.isVisible('#stage-offline'), 'offline chip on the stage');
await page.screenshot({ path: path.join(out, 'offline.png') });
// rollback: the mock refuses with 503 while offline; force a call through the store
const before = (await state()).volume;
const shown = await page.evaluate(async () => {
  const m = await import('/assets/js/store.js');
  const p = m.act('api/volume', { level: 3 }, { 'device.volume': 3 });
  const during = m.get('device.volume');
  await p.catch(() => {});
  return [during, m.get('device.volume')];
});
check(shown[0] === 3 && shown[1] === before, `optimistic 3 then rollback to ${before} (${shown})`);
await post('/dev/offline', { on: false });
await page.waitForTimeout(800);
check((await page.getAttribute('#app', 'data-conn')) === 'online', 'back online');

check(errors.length === 0, 'no page errors' + (errors.length ? ': ' + errors.join(' | ') : ''));
await browser.close();
process.exit(fails ? 1 : 0);
