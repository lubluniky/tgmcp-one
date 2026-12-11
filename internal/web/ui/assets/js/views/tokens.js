// Access tokens for MCP clients that connect over HTTP.

import { api, errorText } from '../api.js';
import { h, clear, icon, button, toast, confirmDialog, openDialog, field, notice, withBusy, copyButton, fill, preserveFocus } from '../dom.js';
import { t, formatDate } from '../i18n.js';
import { pageHead, accountName } from './common.js';

const ACCESS = [
  { id: 'read', title: 'access.read', text: 'access.readText' },
  { id: 'write', title: 'access.write', text: 'access.writeText' },
  { id: 'full', title: 'access.full', text: 'access.fullText' },
];
const ACCESS_TITLES = { read: 'access.read', write: 'access.write', full: 'access.full' };

/** The badge of an access level. */
export function accessBadge(access) {
  return h('span', { class: 'tag tag-access tag-access-' + access }, t(ACCESS_TITLES[access] || 'access.unknown'));
}

/**
 * Opens the dialog that creates a token, then shows its secret once.
 * onCreated({ token, secret }) is called when the token exists; the secret is
 * handed over in memory only and never stored by the page.
 */
export function openTokenDialog(app, { onCreated } = {}) {
  const dlg = openDialog({ kicker: t('tokens.kicker'), title: t('tokens.createTitle') });
  const accounts = app.state.accounts;

  const name = h('input', { class: 'input', type: 'text', maxlength: 64, required: true, autocomplete: 'off', placeholder: t('tokens.namePlaceholder') });
  const nameField = field({ label: t('tokens.name'), hint: t('tokens.nameHint') }, name);

  const accessGroup = h('fieldset', { class: 'fieldset' },
    h('legend', { class: 'field-label' }, t('tokens.access')),
    h('div', { class: 'radio-cards' },
      ACCESS.map((level) => h('label', { class: 'radio-card radio-card-' + level.id },
        h('input', { type: 'radio', name: 'access', value: level.id, checked: level.id === 'read' }),
        h('span', { class: 'radio-card-body' },
          h('span', { class: 'radio-card-title' }, t(level.title)),
          h('span', { class: 'radio-card-text' }, t(level.text)))))));

  // No box checked means every account, including those added later.
  const scopeGroup = accounts.length === 0 ? null : h('fieldset', { class: 'fieldset' },
    h('legend', { class: 'field-label' }, t('tokens.scope')),
    h('p', { class: 'field-hint' }, t('tokens.scopeHint')),
    h('div', { class: 'checks' },
      accounts.map((account) => h('label', { class: 'check' },
        h('input', { type: 'checkbox', name: 'account', value: account.id }),
        h('span', null, accountName(account))))));

  const errorArea = h('div', { role: 'alert' });
  const submit = button(t('tokens.create'), { kind: 'primary', type: 'submit', icon: 'key' });
  const form = h('form', { class: 'form', novalidate: true },
    nameField, accessGroup, scopeGroup, errorArea,
    h('div', { class: 'dialog-actions' },
      button(t('common.cancel'), { kind: 'ghost' }, () => dlg.close()),
      submit));
  dlg.body.append(form);
  name.focus();

  form.addEventListener('submit', (event) => {
    event.preventDefault();
    clear(errorArea);
    if (!name.value.trim()) {
      nameField.setError(t('tokens.nameRequired'));
      name.focus();
      return;
    }
    nameField.setError('');
    const data = new FormData(form);
    withBusy(submit, async () => {
      try {
        const created = await api('POST', '/tokens', {
          name: name.value.trim(),
          access: data.get('access'),
          accounts: data.getAll('account'),
        });
        if (onCreated) onCreated(created);
        showSecret(created);
      } catch (err) {
        errorArea.append(notice('error', errorText(err)));
      }
    });
  });

  // The only time the secret is visible.
  function showSecret(created) {
    dlg.title.textContent = t('tokens.createdTitle');
    const secret = h('code', { class: 'secret-value', tabindex: '0' }, created.secret);
    const done = button(t('tokens.savedIt'), { kind: 'primary' }, () => dlg.close());
    fill(dlg.body, h('div', { class: 'secret' },
        notice('warn', t('tokens.onceWarning')),
        h('div', { class: 'secret-box' }, secret, copyButton(() => created.secret, { kind: 'onink' })),
        h('dl', { class: 'meta' },
          h('dt', null, t('tokens.name')), h('dd', null, created.token.name),
          h('dt', null, t('tokens.access')), h('dd', null, accessBadge(created.token.access))),
        h('div', { class: 'dialog-actions' }, done)));
    done.focus();
  }
}

export function mount(root, app) {
  let tokens = null;
  let failure = null;
  const list = h('div', { class: 'token-list' });

  root.append(
    pageHead('03', t('tokens.title'), t('tokens.lede'),
      button(t('tokens.new'), { kind: 'primary', icon: 'plus' }, () => openTokenDialog(app, { onCreated: load }))),
    list,
    accessLegend());

  function accessLegend() {
    return h('section', { class: 'legend', 'aria-label': t('tokens.access') },
      ACCESS.map((level) => h('div', { class: 'legend-item' },
        accessBadge(level.id),
        h('p', null, t(level.text)))));
  }

  function scopeText(token) {
    if (!token.accounts || token.accounts.length === 0) return t('tokens.allAccounts');
    const byId = new Map(app.state.accounts.map((a) => [a.id, a]));
    return token.accounts.map((id) => (byId.has(id) ? accountName(byId.get(id)) : id)).join(', ');
  }

  function render() {
    clear(list);
    if (failure) {
      list.append(notice('error', failure), button(t('common.retry'), { icon: 'refresh' }, load));
      return;
    }
    if (tokens === null) {
      list.append(h('p', { class: 'loading' }, h('span', { class: 'spinner', 'aria-hidden': 'true' }), t('common.loading')));
      return;
    }
    if (tokens.length === 0) {
      list.append(h('div', { class: 'empty' },
        h('span', { class: 'empty-icon', 'aria-hidden': 'true' }, icon('key')),
        h('p', { class: 'empty-title' }, t('tokens.empty')),
        h('p', { class: 'empty-text' }, t('tokens.emptyText'))));
      return;
    }
    list.append(h('div', { class: 'table-wrap' },
      h('table', { class: 'table' },
        h('thead', null, h('tr', null,
          h('th', { scope: 'col' }, t('tokens.name')),
          h('th', { scope: 'col' }, t('tokens.secret')),
          h('th', { scope: 'col' }, t('tokens.access')),
          h('th', { scope: 'col' }, t('tokens.scope')),
          h('th', { scope: 'col' }, t('tokens.created')),
          h('th', { scope: 'col' }, t('tokens.lastUsed')),
          h('th', { scope: 'col' }, h('span', { class: 'visually-hidden' }, t('common.actions'))))),
        h('tbody', null, tokens.map((token) => h('tr', null,
          h('th', { scope: 'row', 'data-label': t('tokens.name') }, token.name),
          h('td', { 'data-label': t('tokens.secret') }, h('code', { class: 'mono' }, token.prefix + '…')),
          h('td', { 'data-label': t('tokens.access') }, accessBadge(token.access)),
          h('td', { 'data-label': t('tokens.scope') }, scopeText(token)),
          h('td', { 'data-label': t('tokens.created') }, formatDate(token.created_at)),
          h('td', { 'data-label': t('tokens.lastUsed') }, token.last_used_at ? formatDate(token.last_used_at) : t('tokens.never')),
          h('td', { class: 'table-actions' },
            button(t('tokens.revoke'), { kind: 'danger', small: true, icon: 'trash', ariaLabel: t('tokens.revoke') + ': ' + token.name },
              () => revoke(token)))))))));
  }

  async function load() {
    try {
      tokens = (await api('GET', '/tokens')).tokens;
      failure = null;
    } catch (err) {
      failure = errorText(err);
    }
    preserveFocus(list, root, render);
  }

  async function revoke(token) {
    const ok = await confirmDialog({
      kicker: token.name,
      title: t('tokens.revokeTitle'),
      text: t('tokens.revokeText'),
      confirmLabel: t('tokens.revoke'),
      danger: true,
    });
    if (!ok) return;
    try {
      await api('DELETE', '/tokens/' + encodeURIComponent(token.id));
      toast(t('tokens.revoked'));
    } catch (err) {
      toast(errorText(err), 'error');
    }
    load();
  }

  // Removing an account changes the scope of its tokens.
  let accountsSignature = JSON.stringify(app.state.accounts.map((a) => [a.id, a.label]));
  const onState = () => {
    const next = JSON.stringify(app.state.accounts.map((a) => [a.id, a.label]));
    if (next === accountsSignature) return;
    accountsSignature = next;
    load();
  };
  app.bus.addEventListener('state', onState);

  render();
  load();
  return {
    destroy() {
      app.bus.removeEventListener('state', onState);
    },
  };
}
