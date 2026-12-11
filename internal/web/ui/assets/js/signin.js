// The sign-in page: translations, the language switch and the password form.

import { t, getLang, setLang } from './i18n.js';
import { adoptPendingKey, sessionHeaders, setSessionKey } from './sessionkey.js';

function translate() {
  document.documentElement.lang = getLang();
  document.title = t('signin.title');
  for (const el of document.querySelectorAll('[data-i18n]')) {
    el.textContent = t(el.dataset.i18n);
  }
  for (const btn of document.querySelectorAll('[data-lang]')) {
    btn.setAttribute('aria-pressed', String(btn.dataset.lang === getLang()));
  }
  const switcher = document.getElementById('lang-switch');
  if (switcher) switcher.setAttribute('aria-label', t('lang.label'));
}

for (const btn of document.querySelectorAll('[data-lang]')) {
  btn.addEventListener('click', () => {
    setLang(btn.dataset.lang);
    translate();
  });
}
translate();

// The session cookie is SameSite=Strict: a browser that followed the login
// link from another site, or from the launcher file of "tgmcp open", holds it
// but did not send it with that navigation, so it got this page. The session
// key came in the fragment and was set aside by session.js. A request made by
// this page carries the cookie: if the server accepts the key with it, the
// browser is signed in, so move on to the application.
async function resumeSession() {
  try {
    const enter = () => {
      sessionStorage.setItem('tgmcp.resumed', '1');
      window.location.replace('/');
    };
    if (await adoptPendingKey()) {
      enter();
      return;
    }
    if (sessionStorage.getItem('tgmcp.resumed')) return;
    const res = await fetch('/api/v1/state', { credentials: 'same-origin', cache: 'no-store', headers: sessionHeaders() });
    if (res.ok) enter();
  } catch {
    // Stay on the sign-in page.
  }
}
resumeSession();

const form = document.getElementById('signin-form');
if (form) {
  const input = document.getElementById('password');
  const error = document.getElementById('signin-error');
  const submit = document.getElementById('signin-submit');
  const fail = (message) => {
    error.textContent = message;
    error.hidden = !message;
    input.toggleAttribute('aria-invalid', Boolean(message));
  };
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    const password = input.value;
    if (!password || submit.disabled) return;
    fail('');
    submit.disabled = true;
    submit.classList.add('is-busy');
    try {
      const res = await fetch('/auth/login', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password }),
      });
      if (res.ok) {
        input.value = '';
        // The key of the new session: the application sends it with every
        // request, next to the cookie.
        const data = await res.json();
        if (!data || !data.session_key || !setSessionKey(data.session_key)) {
          fail(t('signin.noStorage'));
          return;
        }
        window.location.replace('/');
        return;
      }
      input.value = '';
      input.focus();
      if (res.status === 429) fail(t('err.rate_limited'));
      else if (res.status === 401) fail(t('err.invalid_password'));
      else if (res.status === 403) fail(t('err.password_disabled'));
      else fail(t('err.internal'));
    } catch {
      fail(t('err.network'));
    } finally {
      submit.disabled = false;
      submit.classList.remove('is-busy');
    }
  });
  input.focus();
}
