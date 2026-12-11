// The sign-in flow: QR code or phone number → code → two-step password.
//
// The server holds the state of the login (core.LoginStatus); this dialog
// renders it and sends the next step. Recoverable mistakes come back inside
// the status (error, error_code, retry_after) and are shown next to the field
// they belong to.

import { api, apiBlob, ApiError, errorText } from '../api.js';
import { h, clear, icon, button, openDialog, field, notice, withBusy, fill } from '../dom.js';
import { t, has, formatClock } from '../i18n.js';
import { personName, formatPhone } from './common.js';

// How the code travels, by LoginStatus.code_type.
const CODE_TYPES = {
  app: 'login.codeApp',
  sms: 'login.codeSms',
  call: 'login.codeCall',
  flash_call: 'login.codeFlashCall',
  missed_call: 'login.codeMissedCall',
  email: 'login.codeEmail',
  fragment: 'login.codeFragment',
};

const RESEND_TYPES = {
  app: 'login.resendApp',
  sms: 'login.resendSms',
  call: 'login.resendCall',
  flash_call: 'login.resendCall',
  missed_call: 'login.resendCall',
  email: 'login.resendEmail',
  fragment: 'login.resendFragment',
};

// While the QR code is on screen the user only waits: poll as a fallback for
// a lost notification.
const QR_POLL_MS = 5000;

/** The message for the error carried by a login status. */
function loginErrorText(status) {
  const key = 'loginErr.' + status.error_code;
  if (status.error_code && has(key)) return t(key);
  return status.error || t('loginErr.unknown');
}

/**
 * Opens the sign-in dialog.
 * accountId: '' adds a new account, otherwise that account signs in again.
 * status: the status of a login already in progress, to continue it.
 */
export function openLogin(app, { accountId = '', status = null } = {}) {
  const firstAccount = app.state.accounts.length === 0;
  // Set when an existing account signs in again.
  const existing = accountId ? app.state.accounts.find((a) => a.id === accountId) : null;
  let st = null; // The current core.LoginStatus.
  let signature = '';
  let forcePhone = false; // Show the phone form although the step is qr/code.
  let retryUntil = 0; // Until when retry_after forbids another attempt.
  let errorScreen = ''; // The screen whose action produced the error of the status.
  let tickers = []; // Countdown updaters, called twice a second.
  let closed = false;
  // The QR image on the screen: the token it shows and its blob URL.
  let qrImage = { version: null, url: '' };

  function releaseQrImage() {
    if (qrImage.url) URL.revokeObjectURL(qrImage.url);
    qrImage = { version: null, url: '' };
  }

  const dlg = openDialog({
    kicker: existing ? personName(existing) : t('login.kicker'),
    title: existing ? t('login.titleAgain') : t('login.title'),
    onClose: cleanup,
  });
  dlg.dialog.classList.add('login');
  const steps = h('ol', { class: 'steps', 'aria-hidden': 'true' },
    h('li', null, t('login.stepMethod')), h('li', null, t('login.stepVerify')), h('li', null, t('login.stepDone')));
  const stage = h('div', { class: 'login-stage', 'aria-live': 'polite' });
  dlg.body.append(steps, stage);

  const tickTimer = setInterval(() => tickers.forEach((fn) => fn()), 500);
  const pollTimer = setInterval(() => {
    if (st && st.step === 'qr') reload();
  }, QR_POLL_MS);
  const onLoginEvent = (event) => {
    if (st && event.detail === st.account_id) reload();
  };
  app.bus.addEventListener('login', onLoginEvent);

  function cleanup() {
    closed = true;
    releaseQrImage();
    clearInterval(tickTimer);
    clearInterval(pollTimer);
    app.bus.removeEventListener('login', onLoginEvent);
    // Closing before the end gives the slot back. A failed login is canceled
    // too: the server may still hold it.
    if (st && st.step !== 'done') {
      api('DELETE', '/logins/' + st.account_id).catch(() => {}).finally(() => app.refresh().catch(() => {}));
    } else {
      app.refresh().catch(() => {});
    }
  }

  /**
   * Takes a new status from the server and re-renders if it changed. origin
   * is the screen whose action the status answers, if any: an error is shown
   * only there, not on another form the user moves to.
   */
  function apply(next, force, origin) {
    if (closed) return;
    const nextSignature = JSON.stringify(next);
    if (nextSignature === signature && !force) return;
    if (!st || st.step !== next.step) forcePhone = false;
    if (nextSignature !== signature || origin) {
      errorScreen = origin || (next.step === 'start' ? 'choose' : next.step);
    }
    signature = nextSignature;
    st = next;
    retryUntil = st.retry_after > 0 ? Date.now() + st.retry_after * 1000 : 0;
    render();
  }

  function failed(err) {
    // The login is gone on the server (timed out or canceled elsewhere).
    const code = err instanceof ApiError && err.code === 'no_login' ? 'expired' : '';
    apply({ account_id: st ? st.account_id : accountId, step: 'failed', error: errorText(err), error_code: code });
  }

  async function reload() {
    if (closed || !st || st.step === 'done' || st.step === 'failed') return;
    try {
      apply(await api('GET', '/logins/' + st.account_id));
    } catch (err) {
      if (err instanceof ApiError && err.code === 'no_login') failed(err);
    }
  }

  async function begin() {
    fill(stage, h('p', { class: 'login-wait' }, h('span', { class: 'spinner', 'aria-hidden': 'true' }), t('login.connecting')));
    try {
      // Starting over: drop the previous attempt first, or it would keep
      // holding one of the three lines.
      if (st) await api('DELETE', '/logins/' + st.account_id).catch(() => {});
      apply(await api('POST', '/logins', { account_id: accountId }));
    } catch (err) {
      signature = '';
      st = null;
      fill(stage, notice('error', errorText(err)),
        h('div', { class: 'dialog-actions' },
          err instanceof ApiError && err.code === 'no_credentials'
            ? button(t('login.openSettings'), { kind: 'primary' }, () => {
              dlg.close();
              app.navigate('settings');
            })
            : button(t('common.retry'), { kind: 'primary', icon: 'refresh' }, begin),
          button(t('common.close'), { kind: 'ghost' }, () => dlg.close())));
    }
  }

  /**
   * Sends one step; the button is busy meanwhile. The answer is always
   * rendered, even if it equals the previous status.
   */
  function send(btn, path, body) {
    const origin = currentScreen();
    return withBusy(btn, async () => {
      try {
        const next = await api('POST', '/logins/' + st.account_id + path, body);
        // A code was sent: leave the phone form, also when only the number changed.
        if (path === '/phone' && next.step === 'code' && !next.error_code) forcePhone = false;
        apply(next, true, origin);
      } catch (err) {
        if (err instanceof ApiError && (err.code === 'no_login' || err.code === 'login_state')) {
          if (err.code === 'no_login') failed(err);
          else await reload();
          return;
        }
        showFormError(errorText(err));
      }
    });
  }

  let showFormError = () => {};

  function render() {
    tickers = [];
    showFormError = () => {};
    const screen = currentScreen();
    const index = { choose: 0, phone: 0, qr: 1, code: 1, password: 1, done: 2, failed: 1 }[screen];
    Array.from(steps.children).forEach((li, i) => {
      li.className = i < index ? 'is-done' : i === index ? 'is-current' : '';
    });
    clear(stage);
    stage.append(SCREENS[screen]());
    const focus = stage.querySelector('[data-autofocus]');
    if (focus) focus.focus();
  }

  function currentScreen() {
    if (st.step === 'start') return forcePhone ? 'phone' : 'choose';
    if ((st.step === 'qr' || st.step === 'code') && forcePhone) return 'phone';
    return st.step;
  }

  /** The error of the status, with a countdown while retry_after runs. */
  function statusError() {
    if (!st.error && !st.error_code) return null;
    if (st.step !== 'failed' && errorScreen !== currentScreen()) return null;
    const text = h('span', null, loginErrorText(st));
    if (!retryUntil) return notice('error', text);
    const clock = h('strong', { class: 'countdown' });
    const update = () => {
      const left = Math.max(0, Math.ceil((retryUntil - Date.now()) / 1000));
      clock.textContent = left > 0 ? ' ' + t('login.retryIn', { time: formatClock(left) }) : '';
    };
    tickers.push(update);
    update();
    return notice('error', [text, clock]);
  }

  /** Keeps a submit button disabled while retry_after runs. */
  function holdWhileWaiting(btn) {
    if (!retryUntil) return;
    const update = () => {
      const waiting = Date.now() < retryUntil;
      if (!btn.classList.contains('is-busy')) btn.disabled = waiting;
    };
    tickers.push(update);
    update();
  }

  /** A form-level error area, filled by showFormError. */
  function formErrorArea() {
    const area = h('div', { class: 'form-error', role: 'alert' });
    showFormError = (message) => {
      clear(area);
      if (message) area.append(notice('error', message));
    };
    return area;
  }

  const SCREENS = {
    choose() {
      const qr = h('button', { type: 'button', class: 'choice', 'data-autofocus': true },
        h('span', { class: 'choice-icon', 'aria-hidden': 'true' }, icon('qr')),
        h('span', { class: 'choice-title' }, t('login.byQr')),
        h('span', { class: 'choice-text' }, t('login.byQrText')));
      qr.addEventListener('click', () => send(qr, '/qr'));
      const phone = h('button', { type: 'button', class: 'choice' },
        h('span', { class: 'choice-icon', 'aria-hidden': 'true' }, icon('phone')),
        h('span', { class: 'choice-title' }, t('login.byPhone')),
        h('span', { class: 'choice-text' }, t('login.byPhoneText')));
      phone.addEventListener('click', () => {
        forcePhone = true;
        render();
      });
      return h('div', { class: 'login-screen' },
        h('p', { class: 'login-lede' }, t('login.chooseLede')),
        statusError(),
        formErrorArea(),
        h('div', { class: 'choices' }, qr, phone),
        h('p', { class: 'login-foot' }, icon('lock'), t('login.privacy')));
    },

    phone() {
      const input = h('input', {
        class: 'input input-big', type: 'tel', name: 'phone', autocomplete: 'tel', inputmode: 'tel',
        placeholder: '+1 555 123 4567', required: true, maxlength: 32, 'data-autofocus': true,
      });
      const phoneField = field({ label: t('login.phone'), hint: t('login.phoneHint') }, input);
      const submit = button(t('login.sendCode'), { kind: 'primary', type: 'submit', icon: 'arrow' });
      holdWhileWaiting(submit);
      const form = h('form', { class: 'form', novalidate: true },
        phoneField,
        statusError(),
        formErrorArea(),
        h('div', { class: 'dialog-actions dialog-actions-split' },
          linkButton(t('login.useQr'), 'qr', (btn) => send(btn, '/qr')),
          submit));
      form.addEventListener('submit', (event) => {
        event.preventDefault();
        const phone = input.value.trim();
        if (!phone) {
          phoneField.setError(t('login.phoneRequired'));
          input.focus();
          return;
        }
        phoneField.setError('');
        send(submit, '/phone', { phone });
      });
      return h('div', { class: 'login-screen' }, form);
    },

    qr() {
      // The image needs the session key like every endpoint of the API, and
      // an <img> cannot send it: fetch it and show it from a blob URL. A new
      // token means a new image.
      const img = h('img', { class: 'qr-image', width: 232, height: 232, alt: t('login.qrAlt') });
      const version = st.qr_expires || st.qr_url || '';
      if (qrImage.version === version && qrImage.url) {
        img.src = qrImage.url;
      } else {
        const loading = { version, url: '' };
        releaseQrImage();
        qrImage = loading;
        apiBlob('/logins/' + encodeURIComponent(st.account_id) + '/qr.svg').then((blob) => {
          if (closed || qrImage !== loading) return;
          loading.url = URL.createObjectURL(blob);
          img.src = loading.url;
        }, () => {
          // The next status update draws it again.
          if (qrImage === loading) qrImage = { version: null, url: '' };
        });
      }
      return h('div', { class: 'login-screen login-qr' },
        h('div', { class: 'qr-plate' }, img),
        h('div', { class: 'qr-how' },
          h('ol', { class: 'howto' },
            h('li', null, t('login.qrStep1')),
            h('li', null, t('login.qrStep2')),
            h('li', null, t('login.qrStep3'))),
          h('p', { class: 'login-wait' }, h('span', { class: 'spinner', 'aria-hidden': 'true' }), t('login.qrWaiting')),
          statusError(),
          formErrorArea(),
          linkButton(t('login.usePhone'), 'phone', () => {
            forcePhone = true;
            render();
          })));
    },

    code() {
      const length = st.code_length > 0 ? st.code_length : 0;
      const input = h('input', {
        class: 'input input-code', type: 'text', name: 'code', inputmode: 'numeric',
        autocomplete: 'one-time-code', autocapitalize: 'off', spellcheck: 'false', required: true,
        maxlength: length || 16, size: length || 8, 'data-autofocus': true,
        placeholder: length ? '•'.repeat(length) : null,
      });
      if (length) input.classList.add('input-code-' + Math.min(Math.max(length, 4), 8));
      const codeField = field({
        label: t('login.code'),
        hint: length ? t('login.codeLength', { n: length }) : null,
      }, input);
      const submit = button(t('login.confirm'), { kind: 'primary', type: 'submit', icon: 'check' });
      holdWhileWaiting(submit);

      const submitCode = () => {
        const code = input.value.trim();
        if (!code) {
          codeField.setError(t('login.codeRequired'));
          input.focus();
          return;
        }
        // The code leaves the page as soon as it is sent.
        input.value = '';
        codeField.setError('');
        send(submit, '/code', { code });
      };
      const form = h('form', { class: 'form', novalidate: true },
        h('p', { class: 'login-lede' }, t(CODE_TYPES[st.code_type] || 'login.codeUnknown', { phone: formatPhone(st.phone) })),
        codeField,
        statusError(),
        formErrorArea(),
        resendRow(),
        h('div', { class: 'dialog-actions dialog-actions-split' },
          linkButton(t('login.changeNumber'), 'back', () => {
            forcePhone = true;
            render();
          }),
          submit));
      form.addEventListener('submit', (event) => {
        event.preventDefault();
        submitCode();
      });
      if (length) {
        input.addEventListener('input', () => {
          if (input.value.trim().length >= length && !submit.disabled) submitCode();
        });
      }
      return h('div', { class: 'login-screen' }, form);
    },

    password() {
      const input = h('input', {
        class: 'input input-big', type: 'password', name: 'telegram-two-step-password',
        // Not a credential of this site: keep password managers from filling
        // in the admin password here, or offering to save this one.
        autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', required: true, 'data-autofocus': true,
      });
      const passwordField = field({
        label: t('login.password'),
        hint: st.password_hint ? t('login.passwordHint', { hint: st.password_hint }) : t('login.passwordNoHint'),
      }, input);
      const submit = button(t('login.confirm'), { kind: 'primary', type: 'submit', icon: 'check' });
      holdWhileWaiting(submit);
      const form = h('form', { class: 'form', novalidate: true, autocomplete: 'off' },
        h('p', { class: 'login-lede' }, t('login.passwordLede')),
        passwordField,
        statusError(),
        formErrorArea(),
        h('div', { class: 'dialog-actions' }, submit));
      form.addEventListener('submit', (event) => {
        event.preventDefault();
        const password = input.value;
        if (!password) {
          passwordField.setError(t('login.passwordRequired'));
          input.focus();
          return;
        }
        // The password leaves the page as soon as it is sent.
        input.value = '';
        passwordField.setError('');
        send(submit, '/password', { password });
      });
      return h('div', { class: 'login-screen' }, form);
    },

    done() {
      const account = st.account || {};
      const actions = [button(t('common.done'), { kind: firstAccount ? 'secondary' : 'primary' }, () => dlg.close())];
      if (firstAccount) {
        actions.push(button(t('login.connectClient'), { kind: 'primary', icon: 'arrow' }, () => {
          dlg.close();
          app.navigate('connect');
        }));
      }
      actions[actions.length - 1].setAttribute('data-autofocus', '');
      return h('div', { class: 'login-screen login-done' },
        h('div', { class: 'done-mark', 'aria-hidden': 'true' }, icon('check')),
        h('p', { class: 'done-title' }, t('login.doneTitle')),
        h('p', { class: 'done-text' }, t('login.doneText', { name: personName(account) })),
        h('div', { class: 'dialog-actions dialog-actions-center' }, actions));
    },

    failed() {
      const retry = button(t('login.startOver'), { kind: 'primary', icon: 'refresh', class: 'js-retry' }, begin);
      retry.setAttribute('data-autofocus', '');
      return h('div', { class: 'login-screen' },
        notice('error', h('div', null,
          h('p', { class: 'notice-title' }, t('login.failedTitle')),
          h('p', null, loginErrorText(st)))),
        h('div', { class: 'dialog-actions' },
          button(t('common.close'), { kind: 'ghost' }, () => dlg.close()),
          retry));
    },
  };

  /** The "send again" line, counting down to LoginStatus.resend_at. */
  function resendRow() {
    if (!st.next_code_type) {
      return h('p', { class: 'resend' }, t('login.resendUnavailable'));
    }
    const label = t(RESEND_TYPES[st.next_code_type] || 'login.resendOther');
    const btn = button(label, { kind: 'ghost', small: true, icon: 'refresh' });
    btn.addEventListener('click', () => send(btn, '/resend'));
    const clock = h('span', { class: 'countdown' });
    const until = st.resend_at ? Date.parse(st.resend_at) : 0;
    const update = () => {
      const left = until ? Math.max(0, Math.ceil((until - Date.now()) / 1000)) : 0;
      if (!btn.classList.contains('is-busy')) btn.disabled = left > 0;
      clock.textContent = left > 0 ? t('login.resendIn', { time: formatClock(left) }) : '';
    };
    tickers.push(update);
    update();
    return h('p', { class: 'resend' }, btn, clock);
  }

  function linkButton(label, iconName, onClick) {
    const btn = button(label, { kind: 'ghost', small: true, icon: iconName });
    btn.addEventListener('click', () => onClick(btn));
    return btn;
  }

  if (status) apply(status);
  else begin();
}
