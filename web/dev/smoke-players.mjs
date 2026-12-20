#!/usr/bin/env node
// Dev-only smoke test of the device switcher and the HomePod mini against
// `hub -fake` (it runs a fake Home Assistant with the HomePod): taps on the
// model, transport, play together, deep link, remembered choice, offline HA.
// Same env as shots.mjs (PLAYWRIGHT_CORE, CHROME).
//   node web/dev/smoke-players.mjs http://127.0.0.1:8790 out-dir
import path from 'node:path';

const pw = await import(process.env.PLAYWRIGHT_CORE ? path.join(process.env.PLAYWRIGHT_CORE, 'index.mjs') : 'playwright-core');
const chromium = pw.chromium || pw.default.chromium;
const [base = 'http://127.0.0.1:8790', out = '.'] = process.argv.slice(2);
const browser = await chromium.launch({ executablePath: process.env.CHROME || undefined, args: ['--use-angle=metal', '--ignore-gpu-blocklist'] });
const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
const page = await ctx.newPage();
const errors = [];
page.on('pageerror', (e) => errors.push(e.message));
page.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
const players = async () => Object.fromEntries((await (await fetch(base + '/api/players')).json()).map((p) => [p.id, p]));
let fails = 0;
const check = (ok, msg) => {
  console.log((ok ? 'ok   ' : 'FAIL ') + msg);
  if (!ok) fails++;
};
const until = async (f, ms = 3000) => {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (await f()) return true;
    await new Promise((r) => setTimeout(r, 100));
  }
  return false;
};

await page.goto(base + '/#homepod');
await page.waitForFunction(() => window.__speaker && window.__speaker.fps > 0 && window.__speaker.active === 'homepod_mini', null, { timeout: 15000 });
await page.waitForTimeout(1200);
check((await page.getAttribute('#app', 'data-kind')) === 'ha', 'deep link #homepod selects the HomePod');
check(!(await page.isVisible('#card-eq')) && !(await page.isVisible('#card-light')), 'no EQ / lighting for the HomePod');
check(await page.isVisible('#card-group'), '"play together" card shown');
check(/Северный ветер|Kitchen|Тихая/.test(await page.textContent('#np-title')), 'now playing from HA');
check(await page.evaluate(() => document.getElementById('np-img').naturalWidth > 0), 'artwork loads through the hub');

// the model: hover, "+" and the centre
const at = (z) => page.evaluate((z) => window.__speaker.zoneScreen(z), z);
const v0 = (await players())['homepod'].volume;
let p = await at('up');
await page.mouse.move(p.x, p.y);
await page.waitForTimeout(250);
check(/Громче/.test(await page.textContent('#tip')), 'hover "+" on the HomePod shows "Громче"');
await page.screenshot({ path: path.join(out, 'hp-hover-up.png'), clip: { x: p.x - 260, y: p.y - 160, width: 520, height: 320 } });
await page.mouse.down();
await page.mouse.up();
check(await until(async () => (await players())['homepod'].volume === Math.min(100, v0 + 5)), `"+" on the model: volume ${v0} → ${v0 + 5}`);
p = await at('down');
await page.mouse.click(p.x, p.y);
check(await until(async () => (await players())['homepod'].volume === v0), '"−" on the model: volume back');
const s0 = (await players())['homepod'].state;
p = await at('play');
await page.mouse.click(p.x, p.y);
check(await until(async () => (await players())['homepod'].state !== s0), `tap the centre: ${s0} → paused/playing`);
await page.click('#btn-play');
check(await until(async () => (await players())['homepod'].state === s0), 'play button in the panel toggles back');
const t0 = (await players())['homepod'].title;
await page.click('[data-media="next"]');
check(await until(async () => (await players())['homepod'].title !== t0), 'next track');

// play together
await page.click('#group-list .switch');
check(await until(async () => ((await players()).xiaomi.group || []).includes('homepod')), 'switch on: Xiaomi joins the HomePod');
await page.waitForTimeout(400);
check(await page.isChecked('#group-list input'), 'switch shows the group');
await page.screenshot({ path: path.join(out, 'hp-grouped.png') });
await page.click('#group-list .switch');
check(await until(async () => !((await players()).xiaomi.group || []).length), 'switch off: Xiaomi leaves');

// switch to the Xiaomi, then reload: the choice is remembered
await page.click('.dev[data-value="xiaomi"]');
await page.waitForTimeout(1500);
check((await page.evaluate(() => location.hash)) === '#xiaomi' && (await page.isVisible('#card-eq')), 'Xiaomi pill: hash + full panel');
check(await page.evaluate(() => window.__speaker.active === 'xiaomi_oh2p' && !window.__speaker.devices.homepod_mini.group.visible), 'only the Xiaomi model stays visible');
await page.goto(base + '/');
await page.waitForTimeout(1500);
check((await page.getAttribute('#app', 'data-kind')) === 'native', 'reload without hash keeps the Xiaomi (localStorage)');
await page.click('.dev[data-value="homepod"]');
await page.waitForTimeout(1500);
await page.goto(base + '/');
await page.waitForTimeout(1500);
check((await page.getAttribute('#app', 'data-kind')) === 'ha', 'reload remembers the HomePod');

// the camera turns only when dragged: two frames 1 s apart are identical
const cam = () => page.evaluate(() => window.__speaker.camera.position.toArray().map((x) => x.toFixed(5)).join());
const c1 = await cam();
await page.waitForTimeout(1000);
check(c1 === (await cam()), 'no auto-rotation / sway');

check(errors.length === 0, `no console errors${errors.length ? ': ' + errors.join(' | ') : ''}`);
await browser.close();
console.log(fails ? `${fails} FAILED` : 'all ok');
process.exit(fails ? 1 : 0);
