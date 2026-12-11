// The first script of every page (a classic, blocking one): it takes the
// session key out of the address bar before anything else runs.
//
// An admin session needs two secrets: a cookie, which scripts cannot read,
// and the session key. A login link ends in a redirect to "/#session=<key>".
// The fragment never leaves the browser, so the key reaches no server and no
// log.
//
// The key is not trusted yet: any page can link here with a fragment of its
// choice, and must not be able to replace the key of a browser that is signed
// in. It is only set aside here, for this tab. sessionkey.js stores it for
// good once the server has accepted it together with the cookie.
(function () {
  var match = /^#session=([A-Za-z0-9]+)$/.exec(window.location.hash);
  if (!match) return;
  try {
    history.replaceState(null, '', window.location.pathname + window.location.search);
  } catch (e) {
    window.location.hash = '';
  }
  window.tgmcpPendingKey = match[1];
  try {
    sessionStorage.setItem('tgmcp.pendingKey', match[1]);
    // A new sign-in: let the sign-in page try to enter once more.
    sessionStorage.removeItem('tgmcp.resumed');
  } catch (e) {
    // No storage: the key set aside on the window is enough for this page.
  }
})();
