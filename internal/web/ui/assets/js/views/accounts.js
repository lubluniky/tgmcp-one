// Accounts: three lines, like the three account slots of the official apps.

import { api, errorText } from '../api.js';
import { h, clear, icon, button, toast, confirmDialog, openDialog, field, notice, withBusy, preserveFocus } from '../dom.js';
import { t } from '../i18n.js';
import { pageHead, personName, accountName, formatPhone, avatar, stateBadge } from './common.js';
import { openLogin } from './login.js';
import { credentialsCard } from './settings.js';

const MAX_LABEL = 32;
const SETUP_DISMISSED = 'tgmcp.setupDismissed';

function setupDismissed() {
  try {
    return localStorage.getItem(SETUP_DISMISSED) === '1';
  } catch {
    return false;
  }
}

export function mount(root, app) {
  let signature = '';

  function render() {
    const state = app.state;
    clear(root);
    root.append(pageHead('01', t('accounts.title'), t('accounts.lede')));

    const hasCredentials = state.credentials.set;
    const hasAccounts = state.accounts.length > 0;
    if (!hasCredentials || !hasAccounts || !setupDismissed()) {
      root.append(setupStrip(state));
    }
    if (!hasCredentials) {
      root.append(credentialsCard(app, { firstRun: true }));
    }
    root.append(slots(state));
    root.append(limitNote(state));
  }

  // The three steps of the first run.
  function setupStrip(state) {
    const hasCredentials = state.credentials.set;
    const hasAccounts = state.accounts.length > 0;
    const step = (num, done, active, title, text, action) => h('li', {
      class: 'setup-step' + (done ? ' is-done' : active ? ' is-current' : ''),
      'aria-current': active ? 'step' : null,
    },
    h('span', { class: 'setup-num', 'aria-hidden': 'true' }, done ? icon('check') : num),
    h('div', { class: 'setup-body' },
      h('p', { class: 'setup-title' }, title, done ? h('span', { class: 'visually-hidden' }, ' — ' + t('setup.done')) : null),
      h('p', { class: 'setup-text' }, text),
      active ? action : null));

    const complete = hasCredentials && hasAccounts;
    return h('section', { class: 'setup', 'aria-label': t('setup.label') },
      h('ol', { class: 'setup-steps' },
        step('1', hasCredentials, !hasCredentials, t('setup.credentials'), t('setup.credentialsText'), null),
        step('2', hasAccounts, hasCredentials && !hasAccounts, t('setup.account'), t('setup.accountText'),
          button(t('accounts.add'), { kind: 'primary', small: true, icon: 'plus' }, () => startLogin(''))),
        step('3', false, complete, t('setup.connect'), t('setup.connectText'),
          h('div', { class: 'setup-actions' },
            button(t('setup.connectAction'), { kind: 'primary', small: true, icon: 'arrow' }, () => app.navigate('connect')),
            button(t('setup.dismiss'), { kind: 'ghost', small: true }, () => {
              try {
                localStorage.setItem(SETUP_DISMISSED, '1');
              } catch {
                // Without storage the strip comes back after a reload.
              }
              render();
            })))));
  }

  function slots(state) {
    const max = state.limits.max_accounts;
    const known = new Set(state.accounts.map((a) => a.id));
    const loginOf = new Map(state.logins.map((l) => [l.account_id, l]));
    // Logins of accounts that do not exist yet hold a slot of their own.
    const pending = state.logins.filter((l) => !known.has(l.account_id));

    const cards = [];
    for (const account of state.accounts) cards.push(accountCard(account, loginOf.get(account.id)));
    for (const login of pending) {
      if (cards.length < max) cards.push(pendingCard(login));
    }
    let firstEmpty = true;
    while (cards.length < max) {
      cards.push(emptyCard(state, firstEmpty));
      firstEmpty = false;
    }
    return h('section', { class: 'lines', 'aria-label': t('accounts.title') },
      cards.map((card, i) => {
        card.querySelector('.line-num').textContent = t('accounts.line') + ' ' + String(i + 1).padStart(2, '0');
        card.classList.add('reveal-' + i);
        return card;
      }));
  }

  function accountCard(account, login) {
    const name = personName(account);
    const handle = [account.username ? '@' + account.username : '', formatPhone(account.phone)].filter(Boolean);

    const readOnly = h('button', {
      type: 'button', class: 'switch', role: 'switch', 'aria-checked': String(account.read_only),
      'aria-describedby': 'ro-hint-' + account.id,
      onclick: (event) => run(event.currentTarget, () =>
        api('PATCH', '/accounts/' + account.id, { read_only: !account.read_only })),
    },
    h('span', { class: 'switch-track', 'aria-hidden': 'true' }, h('span', { class: 'switch-thumb' })),
    h('span', { class: 'switch-label' }, t('accounts.readOnly')));

    const actions = [];
    if (login) {
      actions.push(button(t('accounts.continueLogin'), { kind: 'primary', small: true, icon: 'arrow' },
        () => startLogin(account.id, login)));
    } else if (account.state === 'auth_required') {
      actions.push(button(t('accounts.relogin'), { kind: 'primary', small: true, icon: 'key' }, () => startLogin(account.id)));
    }
    if (!account.is_default) {
      actions.push(button(t('accounts.makeDefault'), { small: true, icon: 'star' }, (event) =>
        run(event.currentTarget, () => api('POST', '/accounts/' + account.id + '/default'))));
    }
    actions.push(button(t('accounts.remove'), { kind: 'danger', small: true, icon: 'trash' }, () => removeAccount(account)));

    return h('article', { class: 'line line-' + account.state, 'aria-label': accountName(account) },
      h('header', { class: 'line-head' },
        h('span', { class: 'line-num' }),
        stateBadge(account.state)),
      h('div', { class: 'line-id' },
        avatar(account),
        h('div', { class: 'line-who' },
          h('h2', { class: 'line-name' }, name,
            account.premium ? h('span', { class: 'tag tag-premium', title: 'Telegram Premium' }, icon('star'), h('span', { class: 'visually-hidden' }, 'Telegram Premium')) : null),
          handle.length ? h('p', { class: 'line-handle' }, handle.map((part) => h('span', null, part))) : null)),
      h('div', { class: 'line-label' },
        h('span', { class: 'line-label-key' }, t('accounts.label')),
        account.label
          ? h('span', { class: 'line-label-value' }, account.label)
          : h('span', { class: 'line-label-none' }, t('accounts.noLabel')),
        h('button', {
          type: 'button', class: 'icon-btn icon-btn-small', title: t('accounts.rename'),
          'aria-label': t('accounts.rename') + ': ' + name, onclick: () => renameAccount(account),
        }, icon('edit')),
        account.is_default ? h('span', { class: 'stamp' }, t('accounts.default')) : null),
      account.frozen ? notice('warn', t('accounts.frozen')) : null,
      account.state === 'auth_required' ? notice('warn', t('accounts.authRequired')) : null,
      account.error ? notice('error', account.error) : null,
      h('div', { class: 'line-option' },
        readOnly,
        h('p', { class: 'line-option-hint', id: 'ro-hint-' + account.id }, t('accounts.readOnlyHint'))),
      h('footer', { class: 'line-actions' }, actions));
  }

  // A sign-in that was started and not finished: it holds a slot.
  function pendingCard(login) {
    return h('article', { class: 'line line-pending', 'aria-label': t('accounts.pending') },
      h('header', { class: 'line-head' },
        h('span', { class: 'line-num' }),
        h('span', { class: 'lamp lamp-connecting' },
          h('span', { class: 'lamp-dot', 'aria-hidden': 'true' }),
          h('span', { class: 'lamp-text' }, t('accounts.pending')))),
      h('div', { class: 'line-id' },
        h('span', { class: 'avatar avatar-none', 'aria-hidden': 'true' }, '…'),
        h('div', { class: 'line-who' },
          h('h2', { class: 'line-name' }, login.phone ? formatPhone(login.phone) : t('accounts.pendingName')),
          h('p', { class: 'line-handle' }, t('accounts.pendingText')))),
      h('footer', { class: 'line-actions' },
        button(t('accounts.continueLogin'), { kind: 'primary', small: true, icon: 'arrow' }, () => startLogin(login.account_id, login)),
        button(t('common.cancel'), { kind: 'ghost', small: true }, (event) =>
          run(event.currentTarget, () => api('DELETE', '/logins/' + login.account_id)))));
  }

  function emptyCard(state, first) {
    const ready = state.credentials.set;
    return h('article', { class: 'line line-empty' },
      h('header', { class: 'line-head' },
        h('span', { class: 'line-num' }),
        h('span', { class: 'lamp lamp-off' },
          h('span', { class: 'lamp-dot', 'aria-hidden': 'true' }),
          h('span', { class: 'lamp-text' }, t('accounts.free')))),
      h('button', {
        type: 'button', class: 'line-add', disabled: !ready,
        onclick: () => startLogin(''),
      },
      h('span', { class: 'line-add-plus', 'aria-hidden': 'true' }, icon('plus')),
      h('span', { class: 'line-add-title' }, t('accounts.add')),
      h('span', { class: 'line-add-text' }, ready
        ? (first ? t('accounts.addText') : t('accounts.addTextMore'))
        : t('accounts.addNeedsCredentials'))));
  }

  function limitNote(state) {
    const max = state.limits.max_accounts;
    const used = state.accounts.length;
    const full = used >= max;
    return h('p', { class: 'limit-note' + (full ? ' is-full' : '') },
      h('span', { class: 'limit-count' }, used + ' / ' + max),
      full ? t('accounts.limitFull') : t('accounts.limit'));
  }

  // Runs an action of a card and re-reads the state.
  async function run(btn, action) {
    await withBusy(btn, async () => {
      try {
        await action();
        await app.refresh();
      } catch (err) {
        toast(errorText(err), 'error');
        app.refresh().catch(() => {});
      }
    });
  }

  function startLogin(accountId, status) {
    openLogin(app, { accountId, status });
  }

  function renameAccount(account) {
    const input = h('input', {
      class: 'input', type: 'text', maxlength: MAX_LABEL, value: account.label || '',
      autocomplete: 'off', placeholder: t('accounts.labelPlaceholder'),
    });
    const labelField = field({ label: t('accounts.label'), hint: t('accounts.labelHint') }, input);
    const save = button(t('common.save'), { kind: 'primary', type: 'submit' });
    const form = h('form', { class: 'form', novalidate: true },
      labelField,
      h('div', { class: 'dialog-actions' },
        button(t('common.cancel'), { kind: 'ghost' }, () => dlg.close()),
        save));
    const dlg = openDialog({ kicker: personName(account), title: t('accounts.rename') });
    dlg.body.append(form);
    input.focus();
    input.select();
    form.addEventListener('submit', (event) => {
      event.preventDefault();
      withBusy(save, async () => {
        try {
          await api('PATCH', '/accounts/' + account.id, { label: input.value.trim() });
          dlg.close();
          await app.refresh();
        } catch (err) {
          labelField.setError(errorText(err));
        }
      });
    });
  }

  async function removeAccount(account) {
    const ok = await confirmDialog({
      kicker: accountName(account),
      title: t('accounts.removeTitle'),
      text: h('div', { class: 'dialog-text' },
        h('p', null, t('accounts.removeText')),
        h('ul', { class: 'plain-list' },
          h('li', null, t('accounts.removeItem1')),
          h('li', null, t('accounts.removeItem2')),
          h('li', null, t('accounts.removeItem3')))),
      confirmLabel: t('accounts.removeConfirm'),
      danger: true,
    });
    if (!ok) return;
    try {
      await api('DELETE', '/accounts/' + account.id);
      toast(t('accounts.removed'));
    } catch (err) {
      toast(errorText(err), 'error');
    }
    app.refresh().catch(() => {});
  }

  // Re-render only when something this page shows has changed: a refresh
  // must not wipe a form the user is typing into.
  function update() {
    const s = app.state;
    const next = JSON.stringify([s.credentials, s.accounts, s.logins, s.limits]);
    if (next === signature) return;
    signature = next;
    preserveFocus(root, root, render);
  }

  app.bus.addEventListener('state', update);
  update();
  return {
    destroy() {
      app.bus.removeEventListener('state', update);
    },
  };
}
