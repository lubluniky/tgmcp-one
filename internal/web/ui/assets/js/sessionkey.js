// The session key: the second secret of an admin session, next to the
// HttpOnly cookie. See session.js for where it comes from. Every request of
// the REST API sends it in a header; the key is read from the storage each
// time, so that a tab picks up the key of a sign-in made in another tab.
//
// It is kept in localStorage, which only pages of this very scheme, host and
// port can read: a server on another port of the same host gets the cookie
// from the browser, but never the key.

const STORAGE_KEY = 'tgmcp.sessionKey';
const PENDING_KEY = 'tgmcp.pendingKey';

/** The name of the request header that carries the session key. */
export const SESSION_KEY_HEADER = 'X-Tgmcp-Session-Key';

/** The stored session key, or '' if this browser holds none. */
export function getSessionKey() {
  for (const storage of ['localStorage', 'sessionStorage']) {
    try {
      const key = window[storage].getItem(STORAGE_KEY);
      if (key) return key;
    } catch {
      // This storage is unavailable.
    }
  }
  return '';
}

/** Stores the key of a new session. Reports whether it could be kept. */
export function setSessionKey(key) {
  for (const storage of ['localStorage', 'sessionStorage']) {
    try {
      window[storage].setItem(STORAGE_KEY, key);
      return true;
    } catch {
      // Try the next one.
    }
  }
  return false;
}

/**
 * Stores the key that a login link delivered in the fragment (session.js), if
 * the server accepts it with the cookie of this browser. A fragment proves
 * nothing: any page can link here with one. Without this check a foreign page
 * could replace the key of a signed-in browser with nonsense and so sign its
 * owner out.
 *
 * Resolves to whether a new key was stored. Called once, before the first
 * request of a page.
 */
export async function adoptPendingKey() {
  let pending = window.tgmcpPendingKey || '';
  try {
    pending = pending || sessionStorage.getItem(PENDING_KEY) || '';
  } catch {
    // Only the window holds it.
  }
  if (!pending) return false;
  let accepted;
  try {
    const res = await fetch('/api/v1/state', {
      credentials: 'same-origin', cache: 'no-store', headers: { [SESSION_KEY_HEADER]: pending },
    });
    accepted = res.ok;
  } catch {
    // The daemon does not answer: keep the key for the next load of the page.
    return false;
  }
  window.tgmcpPendingKey = '';
  try {
    sessionStorage.removeItem(PENDING_KEY);
  } catch {
    // Nothing to remove.
  }
  return accepted && setSessionKey(pending);
}

/** Forgets the session key: on sign-out. */
export function clearSessionKey() {
  for (const storage of ['localStorage', 'sessionStorage']) {
    try {
      window[storage].removeItem(STORAGE_KEY);
    } catch {
      // Nothing to remove.
    }
  }
}

/** Calls fn when another tab stored or removed the session key. */
export function onSessionKeyChange(fn) {
  window.addEventListener('storage', (event) => {
    if (event.key === STORAGE_KEY || event.key === null) fn();
  });
}

/** Headers of a request that belongs to the session. */
export function sessionHeaders(headers = {}) {
  const key = getSessionKey();
  return key ? { ...headers, [SESSION_KEY_HEADER]: key } : { ...headers };
}
