// Theme and language before the first paint: follows the device unless the
// person picked light/dark (localStorage "xs-theme"); language from
// localStorage "xs-lang" (Russian by default).
(function () {
  'use strict';
  var root = document.documentElement;
  try {
    var t = localStorage.getItem('xs-theme');
    if (t === 'light' || t === 'dark') root.setAttribute('data-theme', t);
    var l = localStorage.getItem('xs-lang');
    if (l === 'en' || l === 'ru') root.setAttribute('lang', l);
  } catch (e) {}
})();
