// Activity: the latest MCP tool calls.

import { api, errorText } from '../api.js';
import { h, clear, icon, button, notice } from '../dom.js';
import { t, formatTime } from '../i18n.js';
import { pageHead, accountName } from './common.js';

const LIMIT = 200;
const REFRESH_MS = 5000;

const CLASS_LABELS = { read: 'activity.classRead', write: 'activity.classWrite', destructive: 'activity.classDestructive' };

function formatDuration(ms) {
  if (ms < 1000) return ms + ' ms';
  return (ms / 1000).toFixed(ms < 10000 ? 1 : 0) + ' s';
}

export function mount(root, app) {
  let entries = null;
  let failure = null;
  let signature = '';
  const list = h('div', { class: 'activity' });
  const refreshBtn = button(t('common.refresh'), { icon: 'refresh' }, () => load(true));

  root.append(pageHead('05', t('activity.title'), t('activity.lede'), refreshBtn), list);

  function accountText(id) {
    if (!id) return '—';
    const account = app.state.accounts.find((a) => a.id === id);
    return account ? accountName(account) : id;
  }

  function render() {
    clear(list);
    if (failure) {
      list.append(notice('error', failure));
      return;
    }
    if (entries === null) {
      list.append(h('p', { class: 'loading' }, h('span', { class: 'spinner', 'aria-hidden': 'true' }), t('common.loading')));
      return;
    }
    if (entries.length === 0) {
      list.append(h('div', { class: 'empty' },
        h('span', { class: 'empty-icon', 'aria-hidden': 'true' }, icon('info')),
        h('p', { class: 'empty-title' }, t('activity.empty')),
        h('p', { class: 'empty-text' }, t('activity.emptyText')),
        button(t('activity.connect'), { kind: 'primary', small: true, icon: 'arrow' }, () => app.navigate('connect'))));
      return;
    }
    list.append(h('div', { class: 'table-wrap' },
      h('table', { class: 'table table-activity' },
        h('thead', null, h('tr', null,
          h('th', { scope: 'col' }, t('activity.time')),
          h('th', { scope: 'col' }, t('activity.tool')),
          h('th', { scope: 'col' }, t('activity.client')),
          h('th', { scope: 'col' }, t('activity.account')),
          h('th', { scope: 'col' }, t('activity.target')),
          h('th', { scope: 'col' }, t('activity.result')),
          h('th', { scope: 'col', class: 'num' }, t('activity.duration')))),
        h('tbody', null, entries.map((entry) => h('tr', { class: entry.ok ? null : 'is-failed' },
          h('td', { 'data-label': t('activity.time'), class: 'mono nowrap' }, formatTime(entry.time)),
          h('th', { scope: 'row', 'data-label': t('activity.tool') },
            h('span', { class: 'tool' },
              h('code', { class: 'mono' }, entry.tool),
              h('span', { class: 'tag tag-class tag-class-' + entry.class }, t(CLASS_LABELS[entry.class] || 'activity.classOther')))),
          h('td', { 'data-label': t('activity.client') }, entry.token || '—'),
          h('td', { 'data-label': t('activity.account') }, accountText(entry.account)),
          h('td', { 'data-label': t('activity.target'), class: 'mono' }, entry.target || '—'),
          h('td', { 'data-label': t('activity.result') }, entry.ok
            ? h('span', { class: 'result result-ok' }, icon('check'), t('activity.ok'))
            : h('span', { class: 'result result-failed' }, icon('alert'), entry.error || t('activity.failed'))),
          h('td', { 'data-label': t('activity.duration'), class: 'mono num nowrap' }, formatDuration(entry.duration_ms))))))),
      h('p', { class: 'table-note' }, t('activity.note', { n: LIMIT })));
  }

  async function load(manual) {
    if (manual) refreshBtn.classList.add('is-busy');
    try {
      const next = (await api('GET', '/activity?limit=' + LIMIT)).entries;
      const recovered = failure !== null;
      failure = null;
      // The table is rebuilt only when something new arrived, so that a
      // selection or the scroll position is not disturbed every few seconds.
      const nextSignature = next.length + ':' + (next[0] ? next[0].time + next[0].tool : '');
      if (entries !== null && nextSignature === signature && !recovered) return;
      signature = nextSignature;
      entries = next;
    } catch (err) {
      failure = errorText(err);
    } finally {
      refreshBtn.classList.remove('is-busy');
    }
    render();
  }

  const timer = setInterval(() => {
    if (document.visibilityState === 'visible') load(false);
  }, REFRESH_MS);

  render();
  load(false);
  return {
    destroy() {
      clearInterval(timer);
    },
  };
}
