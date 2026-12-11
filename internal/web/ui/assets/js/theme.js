// Applied before the first paint (a classic, blocking script): the saved
// theme and language, so that the page does not flash the wrong ones.
(function () {
  var root = document.documentElement;
  try {
    var theme = localStorage.getItem('tgmcp.theme');
    if (theme === 'light' || theme === 'dark') root.dataset.theme = theme;
    var lang = localStorage.getItem('tgmcp.lang');
    if (lang === 'en' || lang === 'ru') root.lang = lang;
  } catch (e) {
    // Storage is unavailable: follow the system.
  }
})();
