#!/usr/bin/env node
// Dev-only: screenshots of the panel (needs the mock or `hub -fake` running).
//   PLAYWRIGHT_CORE=/path/to/node_modules/playwright-core \
//   CHROME=/path/to/chrome-headless-shell \
//   node web/dev/shots.mjs http://127.0.0.1:8791 out-dir [what]
// what: all (default) | model | compare:<json views>
// On the shared Mac run it under: lockf /tmp/xiaomi-sound-heavy.lock node …
import path from 'node:path';

const pw = await import(process.env.PLAYWRIGHT_CORE ? path.join(process.env.PLAYWRIGHT_CORE, 'index.mjs') : 'playwright-core');
const chromium = pw.chromium || pw.default.chromium;
const [base = 'http://127.0.0.1:8791', out = '.', what = 'all'] = process.argv.slice(2);

const browser = await chromium.launch({
  executablePath: process.env.CHROME || undefined,
  args: ['--use-angle=metal', '--enable-gpu', '--ignore-gpu-blocklist', '--enable-unsafe-swiftshader'],
});
const logs = [];
async function shot(name, { w, h, scheme, lang = 'ru', url = base + '/', full = false, dpr = 1, wait = 2500, before }) {
  const ctx = await browser.newContext({ viewport: { width: w, height: h }, deviceScaleFactor: dpr, colorScheme: scheme, isMobile: w < 500, hasTouch: w < 500 });
  await ctx.addInitScript((l) => {
    try {
      localStorage.setItem('xs-lang', l);
    } catch {}
  }, lang);
  const page = await ctx.newPage();
  page.on('console', (m) => (m.type() === 'error' || m.type() === 'warning') && logs.push(`[${name}] ${m.type()}: ${m.text()}`));
  page.on('pageerror', (e) => logs.push(`[${name}] pageerror: ${e.message}`));
  await page.goto(url, { waitUntil: 'load' });
  await page.waitForTimeout(wait);
  if (before) await before(page);
  const file = path.join(out, name + '.png');
  await page.screenshot({ path: file, fullPage: full });
  const fps = await page.evaluate(() => (window.__speaker ? Math.round(window.__speaker.fps) : null)).catch(() => null);
  console.log(file, fps !== null ? `fps=${fps}` : '');
  await ctx.close();
}

if (what === 'all') {
  await shot('desktop-light', { w: 1440, h: 900, scheme: 'light' });
  await shot('desktop-dark', { w: 1440, h: 900, scheme: 'dark' });
  await shot('desktop-light-full', { w: 1440, h: 900, scheme: 'light', full: true });
  await shot('desktop-en-dark-full', { w: 1440, h: 900, scheme: 'dark', lang: 'en', full: true });
  await shot('phone-light', { w: 390, h: 844, scheme: 'light', dpr: 2 });
  await shot('phone-dark', { w: 390, h: 844, scheme: 'dark', dpr: 2 });
  await shot('phone-light-full', { w: 390, h: 844, scheme: 'light', dpr: 2, full: true });
  await shot('phone-dark-full', { w: 390, h: 844, scheme: 'dark', dpr: 2, full: true });
  await shot('tablet-light', { w: 1024, h: 768, scheme: 'light' });
} else if (what === 'model') {
  await shot('model-desktop', { w: 1440, h: 900, scheme: 'light', dpr: 2 });
} else if (what === 'players') {
  // the device switcher and the HomePod mini (hub -fake has a fake HA with it)
  const hp = base + '/#homepod';
  const xi = base + '/#xiaomi';
  await shot('hp-desktop-light', { w: 1440, h: 900, scheme: 'light', url: hp });
  await shot('hp-desktop-dark', { w: 1440, h: 900, scheme: 'dark', url: hp });
  await shot('hp-desktop-en-light', { w: 1440, h: 900, scheme: 'light', lang: 'en', url: hp });
  await shot('hp-phone-light', { w: 390, h: 844, scheme: 'light', dpr: 2, url: hp });
  await shot('hp-phone-dark', { w: 390, h: 844, scheme: 'dark', dpr: 2, url: hp });
  await shot('hp-phone-light-full', { w: 390, h: 844, scheme: 'light', dpr: 2, url: hp, full: true });
  await shot('xiaomi-desktop-light', { w: 1440, h: 900, scheme: 'light', url: xi });
  await shot('xiaomi-desktop-dark', { w: 1440, h: 900, scheme: 'dark', url: xi });
  await shot('xiaomi-phone-light', { w: 390, h: 844, scheme: 'light', dpr: 2, url: xi });
  // the switch: click the HomePod and catch the camera half-way (true relative size)
  await shot('switch-mid', {
    w: 1440,
    h: 900,
    scheme: 'light',
    url: xi,
    before: async (page) => {
      await page.click('.dev[data-value="homepod"]');
      await page.waitForTimeout(520);
    },
  });
} else if (what.startsWith('compare:')) {
  const q = what.slice(8);
  await shot('compare', { w: 1500, h: 1080, scheme: 'light', url: `${base}/dev/compare.html?${q}`, wait: 3000 });
} else if (what.startsWith('page:')) {
  const [, name, w, h, scheme, p] = what.split(':');
  await shot(name, { w: +w, h: +h, scheme, url: base + (p || '/') });
}
await browser.close();
if (logs.length) console.log([...new Set(logs)].join("\n"));
