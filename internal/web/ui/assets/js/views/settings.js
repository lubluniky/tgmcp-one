// Settings: Telegram API credentials, proxy, network, admin password,
// sessions.

import { api, ApiError, errorText } from '../api.js';
import { h, clear, icon, button, toast, confirmDialog, openDialog, field, notice, withBusy, fill } from '../dom.js';
import { clearSessionKey } from '../sessionkey.js';
import { t } from '../i18n.js';
import { pageHead } from './common.js';

const TELEGRAM_APPS_URL = 'https://my.telegram.org/apps';

function cardHead(tab, title, text) {
  return h('header', { class: 'card-head' },
    h('p', { class: 'card-tab' }, tab),
    h('div', null,
      h('h2', { class: 'card-title' }, title),
      text ? h('p', { class: 'card-text' }, text) : null));
}

function loadingLine() {
  return h('p', { class: 'loading' }, h('span', { class: 'spinner', 'aria-hidden': 'true' }), t('common.loading'));
}

/**
 * The Telegram API credentials form, with the guide to obtain them. Used on
 * the settings page and, on the first run, on the accounts page.
 * opts: firstRun, data (settings already loaded), tab.
 */
export function credentialsCard(app, opts = {}) {
  const card = h('section', { class: 'card card-credentials' + (opts.firstRun ? ' card-first-run' : '') });

  function render(data) {
    const fromEnv = data.credentials_from_env;
    const apiId = h('input', {
      class: 'input mono', type: 'text', inputmode: 'numeric', autocomplete: 'off', spellcheck: 'false',
      name: 'api_id', maxlength: 12, placeholder: '1234567', value: data.api_id || null, disabled: fromEnv,
    });
    const apiHash = h('input', {
      class: 'input mono', type: 'password', autocomplete: 'off', spellcheck: 'false', autocapitalize: 'off',
      name: 'api_hash', maxlength: 64, disabled: fromEnv,
      placeholder: data.api_hash_set ? t('settings.apiHashSaved') : '0123456789abcdef0123456789abcdef',
    });
    const idField = field({ label: 'api_id', hint: t('settings.apiIdHint') }, apiId);
    const hashField = field({
      label: 'api_hash',
      hint: data.api_hash_set ? t('settings.apiHashKeepHint') : t('settings.apiHashHint'),
    }, apiHash);
    const errorArea = h('div', { role: 'alert' });
    const save = button(opts.firstRun ? t('settings.saveAndContinue') : t('common.save'), { kind: 'primary', type: 'submit', disabled: fromEnv });

    const form = h('form', { class: 'form', novalidate: true, autocomplete: 'off' },
      h('div', { class: 'form-row' }, idField, hashField),
      errorArea,
      h('div', { class: 'form-actions' },
        save,
        data.credentials_set && !fromEnv ? h('span', { class: 'saved-mark' }, icon('check'), t('settings.credentialsSet')) : null));

    form.addEventListener('submit', (event) => {
      event.preventDefault();
      clear(errorArea);
      idField.setError('');
      hashField.setError('');
      const id = apiId.value.trim();
      const hash = apiHash.value.trim();
      if (!/^[1-9][0-9]*$/.test(id)) {
        idField.setError(t('err.invalid_api_id'));
        apiId.focus();
        return;
      }
      if (!hash && !data.api_hash_set) {
        hashField.setError(t('settings.apiHashRequired'));
        apiHash.focus();
        return;
      }
      if (hash && !/^[0-9a-fA-F]{32}$/.test(hash)) {
        hashField.setError(t('err.invalid_api_hash'));
        apiHash.focus();
        return;
      }
      // api_hash is write-only: it is sent only when typed, and the field is
      // emptied right away.
      const patch = { api_id: Number(id) };
      if (hash) patch.api_hash = hash;
      apiHash.value = '';
      withBusy(save, async () => {
        try {
          const next = await api('PATCH', '/settings', patch);
          toast(t('settings.saved'));
          if (next.warning) toast(next.warning, 'error');
          render(next);
          await app.refresh();
        } catch (err) {
          const message = errorText(err);
          if (err instanceof ApiError && err.code === 'invalid_api_id') idField.setError(message);
          else if (err instanceof ApiError && err.code === 'invalid_api_hash') hashField.setError(message);
          else errorArea.append(notice('error', message));
        }
      });
    });

    fill(card, cardHead(opts.tab || 'A', t('settings.apiTitle'), t('settings.apiText')),
      h('div', { class: 'guide' },
        h('ol', { class: 'howto' },
          h('li', null, t('settings.guide1') + ' ',
            h('a', { href: TELEGRAM_APPS_URL, target: '_blank', rel: 'noopener noreferrer' },
              'my.telegram.org/apps', icon('external'), h('span', { class: 'visually-hidden' }, ' ' + t('common.newTab')))),
          h('li', null, t('settings.guide2')),
          h('li', null, t('settings.guide3')),
          h('li', null, t('settings.guide4')))),
      fromEnv ? notice('info', t('settings.credentialsFromEnv')) : null,
      form);
  }

  if (opts.data) {
    render(opts.data);
  } else {
    card.append(cardHead(opts.tab || 'A', t('settings.apiTitle'), t('settings.apiText')), loadingLine());
    api('GET', '/settings').then(render, (err) => {
      fill(card, cardHead(opts.tab || 'A', t('settings.apiTitle'), t('settings.apiText')), notice('error', errorText(err)));
    });
  }
  return card;
}

export function mount(root, app) {
  const body = h('div', { class: 'settings' }, loadingLine());
  root.append(pageHead('06', t('settings.title'), t('settings.lede')), body);
  let destroyed = false;

  function proxyCard(data) {
    const card = h('section', { class: 'card reveal-1' });
    const render = (current) => {
      const input = h('input', {
        class: 'input mono', type: 'text', name: 'proxy', autocomplete: 'off', spellcheck: 'false', autocapitalize: 'off',
        maxlength: 512, placeholder: 'socks5://user:password@host:1080', value: current.proxy || null,
      });
      const proxyField = field({
        label: t('settings.proxy'),
        hint: current.proxy_password_set ? t('settings.proxyPasswordHint') : t('settings.proxyHint'),
      }, input);
      const save = button(t('common.save'), { kind: 'primary', type: 'submit' });
      const form = h('form', { class: 'form', novalidate: true, autocomplete: 'off' },
        proxyField,
        h('div', { class: 'form-actions' },
          save,
          current.proxy ? button(t('settings.proxyRemove'), { kind: 'ghost' }, () => submit('')) : null));
      const submit = (value) => {
        proxyField.setError('');
        // The stored password is never sent to the page: an untouched field
        // must not be saved, or it would overwrite the proxy without it.
        if (value === (current.proxy || '')) {
          toast(t('settings.nothingChanged'));
          return;
        }
        withBusy(save, async () => {
          try {
            const next = await api('PATCH', '/settings', { proxy: value });
            toast(t('settings.saved'));
            if (next.warning) toast(next.warning, 'error');
            render(next);
          } catch (err) {
            proxyField.setError(errorText(err));
          }
        });
      };
      form.addEventListener('submit', (event) => {
        event.preventDefault();
        submit(input.value.trim());
      });
      fill(card, cardHead('B', t('settings.proxyTitle'), t('settings.proxyText')), form);
    };
    render(data);
    return card;
  }

  function networkCard(data) {
    const card = h('section', { class: 'card reveal-2' });
    const render = (current, restart) => {
      const listen = h('input', {
        class: 'input mono', type: 'text', name: 'listen', autocomplete: 'off', spellcheck: 'false',
        maxlength: 128, placeholder: '127.0.0.1:8484', value: current.listen || null,
      });
      const publicURL = h('input', {
        class: 'input mono', type: 'url', name: 'public_url', autocomplete: 'off', spellcheck: 'false',
        maxlength: 256, placeholder: 'https://tg.example.com', value: current.public_url || null,
      });
      const listenField = field({ label: t('settings.listen'), hint: t('settings.listenHint') }, listen);
      const publicField = field({ label: t('settings.publicUrl'), hint: t('settings.publicUrlHint') }, publicURL);
      const errorArea = h('div', { role: 'alert' });
      const save = button(t('common.save'), { kind: 'primary', type: 'submit' });
      const form = h('form', { class: 'form', novalidate: true },
        listenField,
        current.listen_from_env ? notice('info', t('settings.listenFromEnv', { value: current.listen_effective })) : null,
        publicField,
        current.public_url_from_env ? notice('info', t('settings.publicUrlFromEnv', { value: current.public_url_effective })) : null,
        errorArea,
        restart ? notice('warn', t('settings.restartRequired')) : null,
        h('div', { class: 'form-actions' }, save));
      form.addEventListener('submit', (event) => {
        event.preventDefault();
        clear(errorArea);
        listenField.setError('');
        publicField.setError('');
        const patch = {};
        if (listen.value.trim() !== (current.listen || '')) patch.listen = listen.value.trim();
        if (publicURL.value.trim() !== (current.public_url || '')) patch.public_url = publicURL.value.trim();
        if (Object.keys(patch).length === 0) {
          toast(t('settings.nothingChanged'));
          return;
        }
        withBusy(save, async () => {
          try {
            const next = await api('PATCH', '/settings', patch);
            toast(t('settings.saved'));
            render(next, restart || next.restart_required);
            await app.refresh();
          } catch (err) {
            const message = errorText(err);
            if (err instanceof ApiError && err.code === 'invalid_listen') listenField.setError(message);
            else if (err instanceof ApiError && err.code === 'invalid_public_url') publicField.setError(message);
            else errorArea.append(notice('error', message));
          }
        });
      });
      fill(card, cardHead('C', t('settings.networkTitle'), t('settings.networkText')), form);
    };
    render(data, false);
    return card;
  }

  function passwordCard(data) {
    const card = h('section', { class: 'card reveal-3' });
    const render = (isSet) => {
      // Changing or removing a password needs the one in force: a session
      // alone must not be able to replace it.
      const current = isSet ? h('input', {
        class: 'input', type: 'password', name: 'current-password', autocomplete: 'current-password', maxlength: 256, required: true,
      }) : null;
      const password = h('input', {
        class: 'input', type: 'password', name: 'new-password', autocomplete: 'new-password', minlength: 8, maxlength: 256, required: true,
      });
      const repeat = h('input', {
        class: 'input', type: 'password', name: 'repeat-password', autocomplete: 'new-password', maxlength: 256, required: true,
      });
      const currentField = current ? field({ label: t('settings.currentPassword') }, current) : null;
      const passwordField = field({ label: isSet ? t('settings.newPassword') : t('settings.password'), hint: t('settings.passwordHint') }, password);
      const repeatField = field({ label: t('settings.repeatPassword') }, repeat);
      const save = button(isSet ? t('settings.changePassword') : t('settings.setPassword'), { kind: 'primary', type: 'submit', icon: 'lock' });
      const form = h('form', { class: 'form', novalidate: true },
        // Password managers file the new password under this name.
        h('input', { class: 'visually-hidden', type: 'text', name: 'username', autocomplete: 'username', value: 'tgmcp admin', tabindex: '-1', 'aria-hidden': 'true', readonly: true }),
        currentField,
        h('div', { class: 'form-row' }, passwordField, repeatField),
        h('div', { class: 'form-actions' },
          save,
          isSet ? button(t('settings.removePassword'), { kind: 'danger' }, remove) : null));
      form.addEventListener('submit', (event) => {
        event.preventDefault();
        if (currentField) currentField.setError('');
        passwordField.setError('');
        repeatField.setError('');
        if (current && !current.value) {
          currentField.setError(t('settings.currentPasswordRequired'));
          current.focus();
          return;
        }
        if (password.value.length < 8) {
          passwordField.setError(t('err.weak_password'));
          password.focus();
          return;
        }
        if (password.value !== repeat.value) {
          repeatField.setError(t('settings.passwordMismatch'));
          repeat.focus();
          return;
        }
        const request = { password: password.value };
        if (current) request.current_password = current.value;
        password.value = '';
        repeat.value = '';
        if (current) current.value = '';
        withBusy(save, async () => {
          try {
            await api('PUT', '/settings/password', request);
            toast(t('settings.passwordSaved'));
            render(true);
            await app.refresh();
          } catch (err) {
            const wrongCurrent = err instanceof ApiError && (err.code === 'invalid_current_password' || err.code === 'rate_limited');
            if (wrongCurrent && currentField) {
              currentField.setError(errorText(err));
              current.focus();
            } else {
              passwordField.setError(errorText(err));
            }
          }
        });
      });
      // Asks for the password that is removed.
      function remove() {
        const input = h('input', {
          class: 'input', type: 'password', name: 'current-password', autocomplete: 'current-password', maxlength: 256, required: true,
        });
        const inputField = field({ label: t('settings.currentPassword') }, input);
        const dlg = openDialog({ title: t('settings.removePasswordTitle') });
        const confirm = button(t('settings.removePassword'), { kind: 'danger', type: 'submit' });
        const dialogForm = h('form', { class: 'form', novalidate: true },
          h('p', { class: 'dialog-text' }, t('settings.removePasswordText')),
          inputField,
          h('div', { class: 'dialog-actions' },
            button(t('common.cancel'), { kind: 'ghost' }, () => dlg.close()),
            confirm));
        dialogForm.addEventListener('submit', (event) => {
          event.preventDefault();
          inputField.setError('');
          if (!input.value) {
            inputField.setError(t('settings.currentPasswordRequired'));
            input.focus();
            return;
          }
          const value = input.value;
          input.value = '';
          withBusy(confirm, async () => {
            try {
              await api('DELETE', '/settings/password', { current_password: value });
              dlg.close();
              toast(t('settings.passwordRemoved'));
              render(false);
              await app.refresh();
            } catch (err) {
              inputField.setError(errorText(err));
              input.focus();
            }
          });
        });
        dlg.body.append(dialogForm);
        input.focus();
      }
      fill(card, cardHead('D', t('settings.passwordTitle'), t('settings.passwordText')),
        h('p', { class: 'status-line' },
          h('span', { class: 'lamp ' + (isSet ? 'lamp-ready' : 'lamp-off') },
            h('span', { class: 'lamp-dot', 'aria-hidden': 'true' }),
            h('span', { class: 'lamp-text' }, isSet ? t('settings.passwordOn') : t('settings.passwordOff')))),
        form);
    };
    render(data.admin_password_set);
    return card;
  }

  function sessionsCard() {
    const card = h('section', { class: 'card reveal-3' });
    const signOutAll = button(t('settings.signOutAll'), { kind: 'danger', icon: 'logout' }, async () => {
      const ok = await confirmDialog({
        title: t('settings.signOutAllTitle'),
        text: t('settings.signOutAllText'),
        confirmLabel: t('settings.signOutAll'),
        danger: true,
      });
      if (!ok) return;
      withBusy(signOutAll, async () => {
        try {
          await api('DELETE', '/sessions');
          // This browser is signed out too: back to the sign-in page.
          clearSessionKey();
          window.location.replace('/');
        } catch (err) {
          toast(errorText(err), 'error');
        }
      });
    });
    fill(card, cardHead('E', t('settings.sessionsTitle'), t('settings.sessionsText')),
      h('div', { class: 'form-actions' }, signOutAll));
    return card;
  }

  api('GET', '/settings').then((data) => {
    if (destroyed) return;
    const credentials = credentialsCard(app, { data });
    credentials.classList.add('reveal-0');
    fill(body, credentials, proxyCard(data), networkCard(data), passwordCard(data), sessionsCard());
  }, (err) => {
    if (destroyed) return;
    fill(body, notice('error', errorText(err)),
      button(t('common.retry'), { icon: 'refresh' }, () => app.navigate('settings')));
  });

  return {
    destroy() {
      destroyed = true;
    },
  };
}
