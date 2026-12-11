// The admin application: shell, navigation, shared state and live updates.

import { api, apiFetch, ApiError, errorText, onSessionKeyLost } from './api.js';
import { h, clear, icon, toast, notice, button } from './dom.js';
import { adoptPendingKey, clearSessionKey, onSessionKeyChange, sessionHeaders } from './sessionkey.js';
import { t, getLang, setLang, LANGS } from './i18n.js';
import * as accounts from './views/accounts.js';
import * as connect from './views/connect.js';
import * as tokens from './views/tokens.js';
import * as activity from './views/activity.js';
import * as settings from './views/settings.js';

const ROUTES = [
  { id: 'accounts', view: accounts, title: 'nav.accounts' },
  { id: 'connect', view: connect, title: 'nav.connect' },
  { id: 'tokens', view: tokens, title: 'nav.tokens' },
  { id: 'activity', view: activity, title: 'nav.activity' },
  { id: 'settings', view: settings, title: 'nav.settings' },
];

const THEMES = ['auto', 'light', 'dark'];
const THEME_ICONS = { auto: 'contrast', light: 'sun', dark: 'moon' };
const THEME_LABELS = { auto: 'theme.auto', light: 'theme.light', dark: 'theme.dark' };

const root = document.getElementById('app');

/** Shared application context handed to every view. */
const app = {
  /** The latest GET /api/v1/state. */
  state: null,
  /** Events for live updates: "state" (state re-read), "login" (detail: account ID). */
  bus: new EventTarget(),
  refresh,
  navigate,
};

let current = null; // { route, handle }
let mainEl = null;

async function refresh() {
  app.state = await api('GET', '/state');
  app.bus.dispatchEvent(new Event('state'));
  return app.state;
}

function currentRouteId() {
  const id = window.location.hash.replace(/^#\/?/, '').split('/')[0];
  return ROUTES.some((r) => r.id === id) ? id : 'accounts';
}

function navigate(id) {
  if (currentRouteId() === id) {
    showRoute();
  } else {
    window.location.hash = '#/' + id;
  }
}

function getTheme() {
  const theme = document.documentElement.dataset.theme;
  return theme === 'light' || theme === 'dark' ? theme : 'auto';
}

function setTheme(theme) {
  if (theme === 'auto') delete document.documentElement.dataset.theme;
  else document.documentElement.dataset.theme = theme;
  try {
    if (theme === 'auto') localStorage.removeItem('tgmcp.theme');
    else localStorage.setItem('tgmcp.theme', theme);
  } catch {
    // The choice then lasts until the page is reloaded.
  }
}

async function signOut() {
  try {
    // With the session key, so that the server closes the session and does
    // not only clear the cookie.
    await fetch('/auth/logout', { method: 'POST', credentials: 'same-origin', headers: sessionHeaders() });
  } finally {
    clearSessionKey();
    window.location.replace('/');
  }
}

/**
 * Replaces the application with the way back in. The server refused the
 * session key of this browser: the cookie is still there, so reloading would
 * only load the application again.
 */
function showSessionKeyLost() {
  if (events) events.abort();
  clearTimeout(refreshTimer);
  if (current && current.handle && current.handle.destroy) current.handle.destroy();
  current = null;
  for (const dialog of document.querySelectorAll('dialog[open]')) dialog.close();
  document.body.classList.add('signin');
  document.title = t('signin.title');
  // Laid out like the sign-in page: the card is a child of the body.
  root.remove();
  document.body.append(h('main', { class: 'signin-card' },
    h('div', { class: 'brand brand-signin' },
      h('span', { class: 'brand-mark', 'aria-hidden': 'true' }, 'T'),
      h('span', { class: 'brand-text' },
        h('span', { class: 'brand-name' }, 'tgmcp'),
        h('span', { class: 'brand-sub' }, 'telegram ⇄ mcp'))),
    notice('error', t('signin.keyLost')),
    h('h1', { class: 'page-title' }, t('signin.title')),
    h('section', { class: 'signin-how' },
      h('p', { class: 'signin-how-title' }, t('signin.how')),
      h('div', { class: 'snippet' }, h('pre', null, h('code', null, 'tgmcp open'))),
      h('p', { class: 'signin-how-text' }, t('signin.howText'))),
    h('div', { class: 'form-actions' },
      // Clears the cookie, so that "/" shows the sign-in page, with the
      // password form if a password is set.
      button(t('signin.otherWays'), { kind: 'ghost' }, signOut))));
  // A sign-in in another tab brings a new key: come back by itself.
  onSessionKeyChange(() => window.location.reload());
}
onSessionKeyLost(showSessionKeyLost);

function buildShell() {
  const active = currentRouteId();
  const nav = h('nav', { class: 'nav', 'aria-label': t('nav.label') },
    ROUTES.map((route, i) => h('a', {
      class: 'nav-item',
      href: '#/' + route.id,
      'aria-current': route.id === active ? 'page' : null,
      dataset: { route: route.id },
    },
    h('span', { class: 'nav-num', 'aria-hidden': 'true' }, String(i + 1).padStart(2, '0')),
    h('span', { class: 'nav-text' }, t(route.title)))));

  const theme = getTheme();
  const themeBtn = h('button', {
    type: 'button', class: 'icon-btn', title: t(THEME_LABELS[theme]),
    'aria-label': t('theme.label') + ': ' + t(THEME_LABELS[theme]),
    onclick: () => {
      setTheme(THEMES[(THEMES.indexOf(getTheme()) + 1) % THEMES.length]);
      render();
    },
  }, icon(THEME_ICONS[theme]));

  const langSwitch = h('div', { class: 'lang', role: 'group', 'aria-label': t('lang.label') },
    LANGS.map((lang) => h('button', {
      type: 'button', class: 'lang-btn', lang: lang.code,
      'aria-pressed': String(getLang() === lang.code), title: lang.name,
      onclick: () => {
        if (getLang() === lang.code) return;
        setLang(lang.code);
        render();
      },
    }, lang.short)));

  mainEl = h('main', { class: 'main', id: 'main', tabindex: '-1' });

  return h('div', { class: 'shell' },
    h('button', { type: 'button', class: 'skip-link', onclick: () => mainEl.focus() }, t('common.skip')),
    h('header', { class: 'rail' },
      h('a', { class: 'brand', href: '#/accounts', 'aria-label': 'tgmcp' },
        h('span', { class: 'brand-mark', 'aria-hidden': 'true' }, 'T'),
        h('span', { class: 'brand-text' },
          h('span', { class: 'brand-name' }, 'tgmcp'),
          h('span', { class: 'brand-sub' }, 'telegram ⇄ mcp'))),
      nav,
      h('div', { class: 'rail-foot' },
        h('div', { class: 'rail-tools' },
          langSwitch,
          themeBtn,
          h('button', { type: 'button', class: 'icon-btn', title: t('common.signOut'), 'aria-label': t('common.signOut'), onclick: signOut }, icon('logout'))),
        h('p', { class: 'rail-version' }, 'v' + app.state.version))),
    mainEl);
}

function showRoute() {
  const id = currentRouteId();
  const route = ROUTES.find((r) => r.id === id);
  if (current && current.handle && current.handle.destroy) current.handle.destroy();
  for (const item of root.querySelectorAll('.nav-item')) {
    if (item.dataset.route === id) item.setAttribute('aria-current', 'page');
    else item.removeAttribute('aria-current');
  }
  clear(mainEl);
  document.title = t(route.title) + ' · tgmcp';
  current = { route, handle: route.view.mount(mainEl, app) };
  // Keep the selected section visible in the scrolling navigation of phones.
  const item = root.querySelector('.nav-item[aria-current="page"]');
  if (item && item.scrollIntoView) item.scrollIntoView({ block: 'nearest', inline: 'nearest' });
}

/** Rebuilds the whole page: after a language or theme change. */
function render() {
  if (current && current.handle && current.handle.destroy) current.handle.destroy();
  current = null;
  document.documentElement.lang = getLang();
  clear(root);
  root.append(buildShell());
  showRoute();
}

// Live updates. A notification is only a hint: the state is re-read.
let refreshTimer = 0;
function scheduleRefresh() {
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(() => {
    refresh().catch(() => {});
  }, 80);
}

// How long to wait before the event stream is opened again.
const EVENTS_RETRY_MS = 3000;
// The request of the open event stream.
let events = null;

/**
 * Reads the event stream (Server-Sent Events). EventSource cannot be used:
 * it cannot send the session key, which every endpoint of the API needs. So
 * the stream is read from a fetch response, and reopened when it ends.
 */
async function connectEvents() {
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  let opened = false;
  for (;;) {
    events = new AbortController();
    try {
      const res = await apiFetch('/events', { headers: { Accept: 'text/event-stream' }, signal: events.signal });
      if (res.ok && res.body) {
        // Notifications sent while the stream was down are lost: catch up.
        if (opened) scheduleRefresh();
        opened = true;
        await readEvents(res.body);
      } else if (res.body) {
        // Refused, e.g. too many open tabs: try again later.
        res.body.cancel().catch(() => {});
      }
    } catch (err) {
      // The session ended: api.js shows the way back in.
      if (err instanceof ApiError && err.status === 401) return;
      if (events.signal.aborted) return;
      // Otherwise the daemon is restarting or the network is down.
    }
    if (events.signal.aborted) return;
    await sleep(EVENTS_RETRY_MS);
  }
}

/** Parses an event stream and handles its "data" events until it ends. */
async function readEvents(body) {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  let data = [];
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buffer += decoder.decode(value, { stream: true });
    // Lines may be split between chunks: keep the unfinished one.
    const lines = buffer.split(/\r\n|\n|\r/);
    buffer = lines.pop();
    for (const line of lines) {
      if (line === '') {
        if (data.length) handleEvent(data.join('\n'));
        data = [];
      } else if (line.startsWith('data:')) {
        data.push(line.slice(5).replace(/^ /, ''));
      }
      // Comments (keep-alive) and other fields are not used.
    }
  }
}

function handleEvent(data) {
  let note;
  try {
    note = JSON.parse(data);
  } catch {
    return;
  }
  if (note.kind === 'login') {
    app.bus.dispatchEvent(new CustomEvent('login', { detail: note.account_id }));
  }
  scheduleRefresh();
}

async function boot() {
  // A login link may have delivered the key of a new session.
  await adoptPendingKey();
  try {
    await refresh();
  } catch (err) {
    // The way back in is on the screen already.
    if (err instanceof ApiError && err.code === 'session_key_required') return;
    clear(root);
    root.append(h('div', { class: 'boot-error' },
      notice('error', errorText(err)),
      button(t('common.retry'), { kind: 'primary', icon: 'refresh' }, () => window.location.reload())));
    return;
  }
  render();
  window.addEventListener('hashchange', showRoute);
  connectEvents();
  // A tab that was in the background may have missed changes.
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') scheduleRefresh();
  });
}

app.toast = toast;
boot();
