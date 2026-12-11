// Pieces shared by the views.

import { h } from '../dom.js';
import { t } from '../i18n.js';

/** The heading of a page: section number, title, introduction. */
export function pageHead(num, title, lede, actions) {
  return h('header', { class: 'page-head' },
    h('div', { class: 'page-head-text' },
      h('p', { class: 'kicker' }, '§ ' + num),
      h('h1', { class: 'page-title' }, title),
      lede ? h('p', { class: 'lede' }, lede) : null),
    actions ? h('div', { class: 'page-head-actions' }, actions) : null);
}

/** The Telegram name of an account, without its label. */
export function personName(account) {
  const name = [account.first_name, account.last_name].filter(Boolean).join(' ');
  if (name) return name;
  if (account.username) return '@' + account.username;
  if (account.phone) return formatPhone(account.phone);
  return t('accounts.unnamed');
}

/** The best name of an account: its label, else its Telegram name. */
export function accountName(account) {
  return account.label || personName(account);
}

/** "+15551234567" for display. */
export function formatPhone(phone) {
  return phone ? '+' + String(phone).replace(/^\+/, '') : '';
}

function initials(account) {
  const words = [account.first_name, account.last_name].filter(Boolean);
  let text = words.map((w) => Array.from(w)[0]).join('');
  if (!text && account.username) text = Array.from(account.username)[0];
  if (!text && account.label) text = Array.from(account.label)[0];
  return (text || '?').slice(0, 2).toUpperCase();
}

/** A stable small number derived from a string, to pick an avatar color. */
function hash(text) {
  let n = 0;
  for (const ch of String(text)) n = (n * 31 + ch.codePointAt(0)) % 9973;
  return n;
}

/** The avatar of an account: its initials on one of six colors. */
export function avatar(account) {
  return h('span', { class: 'avatar avatar-' + (hash(account.id) % 6), 'aria-hidden': 'true' }, initials(account));
}

const STATE_LABELS = {
  ready: 'state.ready',
  connecting: 'state.connecting',
  auth_required: 'state.auth_required',
  stopped: 'state.stopped',
  error: 'state.error',
};

/** The state lamp with its label. */
export function stateBadge(state) {
  return h('span', { class: 'lamp lamp-' + state },
    h('span', { class: 'lamp-dot', 'aria-hidden': 'true' }),
    h('span', { class: 'lamp-text' }, t(STATE_LABELS[state] || 'state.unknown')));
}
