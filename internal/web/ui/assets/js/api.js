// Client of the REST API of the admin UI (/api/v1).

import { t, has } from './i18n.js';
import { getSessionKey, SESSION_KEY_HEADER } from './sessionkey.js';

/** An API failure: HTTP status, machine-readable code, server message. */
export class ApiError extends Error {
  constructor(status, code, message) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

// How long a request that was refused for its session key waits for the key
// of a sign-in that another tab is completing right now, and how often it
// looks for it.
const KEY_WAIT_MS = 3000;
const KEY_POLL_MS = 100;

let leaving = false;
let keyLost = false;
let keyLostHandler = null;

/**
 * Registers what to do when the server refuses the session key of this
 * browser for good: the application shows how to sign in again.
 */
export function onSessionKeyLost(handler) {
  keyLostHandler = handler;
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

/**
 * Sends a request of the API with the session: the cookie, which the browser
 * adds, and the session key in a header. Every endpoint needs both, so the
 * event stream and the images go through here as well. Resolves to the
 * Response, whatever its status, except 401.
 *
 * A 401 is the end of the session and rejects with ApiError:
 *   - "session_key_required": the cookie is fine, the key is not. If another
 *     tab has just signed in, the new key arrives a moment after the new
 *     cookie, and the request is sent once more. Otherwise this browser lost
 *     its key: the page says so, see onSessionKeyLost. It is not reloaded,
 *     which would only load the application again.
 *   - anything else: the session is gone. The page is reloaded, which shows
 *     the sign-in page.
 */
export async function apiFetch(path, init = {}) {
  for (let attempt = 0; ; attempt += 1) {
    if (keyLost) throw new ApiError(401, 'session_key_required', t('err.session_key_required'));
    const key = getSessionKey();
    const headers = { ...(init.headers || {}) };
    if (key) headers[SESSION_KEY_HEADER] = key;
    let res;
    try {
      res = await fetch('/api/v1' + path, { ...init, credentials: 'same-origin', cache: 'no-store', headers });
    } catch (err) {
      if (err && err.name === 'AbortError') throw err;
      throw new ApiError(0, 'network', t('err.network'));
    }
    if (res.status !== 401) return res;

    let code = 'unauthorized';
    try {
      code = (await res.json()).code || code;
    } catch {
      // Not the JSON of the API: treat it as the end of the session.
    }
    if (code !== 'session_key_required') {
      if (!leaving) {
        leaving = true;
        window.location.reload();
      }
      throw new ApiError(401, code, t('err.unauthorized'));
    }
    if (attempt === 0) {
      for (let waited = 0; getSessionKey() === key && waited < KEY_WAIT_MS; waited += KEY_POLL_MS) {
        await sleep(KEY_POLL_MS);
      }
      if (getSessionKey() !== key) continue;
    }
    if (!keyLost) {
      keyLost = true;
      if (keyLostHandler) keyLostHandler();
    }
    throw new ApiError(401, code, t('err.session_key_required'));
  }
}

/**
 * Calls the API. body, if given, is sent as JSON. Resolves to the parsed
 * response, or null for 204. Rejects with ApiError.
 */
export async function api(method, path, body) {
  const init = { method, headers: {} };
  if (body !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  const res = await apiFetch(path, init);
  if (res.status === 204) return null;
  let data = null;
  try {
    data = await res.json();
  } catch {
    data = null;
  }
  if (!res.ok) {
    throw new ApiError(res.status, (data && data.code) || 'internal', (data && data.error) || res.statusText);
  }
  return data;
}

/**
 * Fetches a binary resource of the API, such as an image, which an <img>
 * element cannot load by itself: it could not send the session key. Resolves
 * to a Blob. Rejects with ApiError.
 */
export async function apiBlob(path) {
  const res = await apiFetch(path, { method: 'GET' });
  if (!res.ok) {
    let data = null;
    try {
      data = await res.json();
    } catch {
      data = null;
    }
    throw new ApiError(res.status, (data && data.code) || 'internal', (data && data.error) || res.statusText);
  }
  return res.blob();
}

/**
 * The message to show for a failure: a translation for the codes the UI
 * knows, the server's own text otherwise.
 */
export function errorText(err) {
  if (err instanceof ApiError) {
    const key = 'err.' + err.code;
    if (has(key)) return t(key);
    return err.message || t('err.internal');
  }
  return t('err.internal');
}
