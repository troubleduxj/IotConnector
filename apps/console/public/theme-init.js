(function () {
  try {
    var pref = localStorage.getItem('fb-theme');
    var dark =
      pref === 'dark' ||
      (pref === 'system' && window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
    if (dark) {
      document.documentElement.classList.add('dark');
      document.documentElement.style.colorScheme = 'dark';
    }
    var lang = localStorage.getItem('fb_lang');
    if (lang === 'en') document.documentElement.lang = 'en';
  } catch (e) {}
})();
