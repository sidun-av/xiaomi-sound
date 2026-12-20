// SF-Symbols-like line icons (own drawings), 24×24, currentColor.
const P = {
  play: '<path d="M7 4.8v14.4a1 1 0 0 0 1.5.86l12-7.2a1 1 0 0 0 0-1.72l-12-7.2A1 1 0 0 0 7 4.8z" fill="currentColor"/>',
  pause: '<rect x="6" y="4.5" width="4" height="15" rx="1.2" fill="currentColor"/><rect x="14" y="4.5" width="4" height="15" rx="1.2" fill="currentColor"/>',
  forward: '<path d="M3 6.6v10.8a.8.8 0 0 0 1.24.66L12 12.9v4.5a.8.8 0 0 0 1.24.66l8.1-5.4a.8.8 0 0 0 0-1.32l-8.1-5.4A.8.8 0 0 0 12 6.6v4.5L4.24 5.94A.8.8 0 0 0 3 6.6z" fill="currentColor"/>',
  backward: '<path d="M21 6.6v10.8a.8.8 0 0 1-1.24.66L12 12.9v4.5a.8.8 0 0 1-1.24.66l-8.1-5.4a.8.8 0 0 1 0-1.32l8.1-5.4A.8.8 0 0 1 12 6.6v4.5l7.76-5.16A.8.8 0 0 1 21 6.6z" fill="currentColor"/>',
  speaker: '<path d="M4 9.2h3.2L12 5v14l-4.8-4.2H4a1 1 0 0 1-1-1V10.2a1 1 0 0 1 1-1z" fill="currentColor"/>',
  speakerWave: '<path d="M3.5 9.2h3L11 5v14l-4.5-4.2h-3a1 1 0 0 1-1-1V10.2a1 1 0 0 1 1-1z" fill="currentColor"/><path d="M14.5 9a4.2 4.2 0 0 1 0 6M17.2 6.5a7.8 7.8 0 0 1 0 11M19.9 4a11.4 11.4 0 0 1 0 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>',
  speakerSlash: '<path d="M4 9.2h3.2L12 5v14l-4.8-4.2H4a1 1 0 0 1-1-1V10.2a1 1 0 0 1 1-1z" fill="currentColor"/><path d="M15.5 9.5l5 5m0-5l-5 5" stroke="currentColor" stroke-width="1.9" stroke-linecap="round"/>',
  mic: '<rect x="8.6" y="2.8" width="6.8" height="11.4" rx="3.4" fill="currentColor"/><path d="M5.6 11a6.4 6.4 0 0 0 12.8 0M12 17.4v3.4" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>',
  micSlash: '<path d="M8.6 6.2a3.4 3.4 0 0 1 6.8 0v4.6a3.4 3.4 0 0 1-.5 1.8L8.6 6.6z" fill="currentColor"/><path d="M5.6 11a6.4 6.4 0 0 0 10.3 5.1M18.4 11a6.3 6.3 0 0 1-.6 2.7M12 17.4v3.4M4 3.5l16 17" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>',
  bluetooth: '<path d="M7 7.5l10 9L12 21V3l5 4.5-10 9" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"/>',
  moon: '<path d="M20 14.6A8.4 8.4 0 0 1 9.4 4a8.4 8.4 0 1 0 10.6 10.6z" fill="currentColor"/>',
  person: '<circle cx="12" cy="7.5" r="3.8" fill="currentColor"/><path d="M4.5 20c.6-4 3.6-6.4 7.5-6.4s6.9 2.4 7.5 6.4z" fill="currentColor"/>',
  music: '<path d="M9 18.2V6.4l11-2.4v11.6" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"/><ellipse cx="6.6" cy="18.3" rx="2.6" ry="2.1" fill="currentColor"/><ellipse cx="17.6" cy="15.7" rx="2.6" ry="2.1" fill="currentColor"/>',
  arrowUp: '<path d="M12 19V5.5M6 11.2l6-6 6 6" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/>',
  restart: '<path d="M19.4 13.2A7.5 7.5 0 1 1 17.2 6.3M17.6 2.8v3.8h-3.8" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"/>',
  wifiSlash: '<path d="M2.8 9.2a13.3 13.3 0 0 1 4.6-2.8m4.6-.8a13.3 13.3 0 0 1 9.2 3.6M6 12.6a8.6 8.6 0 0 1 3.2-1.8m5.8.4A8.6 8.6 0 0 1 18 12.6M9.3 16a4 4 0 0 1 5.4 0M3.5 3.5l17 17" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/><circle cx="12" cy="19.4" r="1.3" fill="currentColor"/>',
  sunMin: '<circle cx="12" cy="12" r="3.2" fill="currentColor"/><g stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><path d="M12 5.6v.6M12 17.8v.6M5.6 12h.6M17.8 12h.6M7.5 7.5l.4.4M16.1 16.1l.4.4M7.5 16.5l.4-.4M16.1 7.9l.4-.4"/></g>',
  sunMax: '<circle cx="12" cy="12" r="4.2" fill="currentColor"/><g stroke="currentColor" stroke-width="1.9" stroke-linecap="round"><path d="M12 2.5v2.2M12 19.3v2.2M2.5 12h2.2M19.3 12h2.2M5.3 5.3l1.5 1.5M17.2 17.2l1.5 1.5M5.3 18.7l1.5-1.5M17.2 6.8l1.5-1.5"/></g>',
  themeAuto: '<circle cx="12" cy="12" r="8.2" fill="none" stroke="currentColor" stroke-width="1.8"/><path d="M12 3.8a8.2 8.2 0 0 1 0 16.4z" fill="currentColor"/>',
  themeLight: '<circle cx="12" cy="12" r="4" fill="none" stroke="currentColor" stroke-width="1.8"/><g stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><path d="M12 2.8v2M12 19.2v2M2.8 12h2M19.2 12h2M5.5 5.5l1.4 1.4M17.1 17.1l1.4 1.4M5.5 18.5l1.4-1.4M17.1 6.9l1.4-1.4"/></g>',
  themeDark: '<path d="M19.6 14.4A8 8 0 0 1 9.6 4.4a8 8 0 1 0 10 10z" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"/>',
  devXiaomi: '<rect x="6.6" y="2.6" width="10.8" height="18.8" rx="3.4" fill="none" stroke="currentColor" stroke-width="1.8"/><path d="M9.6 6.4h4.8" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/>',
  devHomePod: '<path d="M7.45 5.4h9.1a8.6 8.6 0 0 1-.93 15.2H8.38a8.6 8.6 0 0 1-.93-15.2z" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"/><path d="M9.4 8.3h5.2" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" opacity=".7"/>',
  devSpeaker: '<rect x="5.5" y="3" width="13" height="18" rx="3" fill="none" stroke="currentColor" stroke-width="1.8"/><circle cx="12" cy="14" r="3.4" fill="none" stroke="currentColor" stroke-width="1.8"/><circle cx="12" cy="7.2" r="1.2" fill="currentColor"/>',
  link: '<path d="M10 14a4 4 0 0 0 5.7 0l3.1-3.1a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3.1 3.1a4 4 0 0 0 5.7 5.7l1-1" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round"/>',
  chevronUpDown: '<path d="M7.5 9.5L12 5l4.5 4.5M7.5 14.5L12 19l4.5-4.5" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>',
};

export function icon(name) {
  const body = P[name];
  if (!body) return '';
  return `<svg class="glyph" viewBox="0 0 24 24" aria-hidden="true" focusable="false">${body}</svg>`;
}

export function fillIcons(root = document) {
  root.querySelectorAll('[data-icon]').forEach((el) => {
    if (!el.firstElementChild || el.dataset.iconDone !== el.dataset.icon) {
      el.innerHTML = icon(el.dataset.icon);
      el.dataset.iconDone = el.dataset.icon;
    }
  });
}

export function setIcon(el, name) {
  el.dataset.icon = name;
  el.innerHTML = icon(name);
  el.dataset.iconDone = name;
}
