// Connect: ready-to-paste configuration for MCP clients.

import { h, clear, icon, button, notice, snippet, preserveFocus } from '../dom.js';
import { t } from '../i18n.js';
import { pageHead } from './common.js';
import { openTokenDialog } from './tokens.js';

const TOKEN_PLACEHOLDER = '<token>';

/** Quotes a path for a POSIX shell, or for cmd/PowerShell if it is a Windows path. */
function shellQuote(path) {
  if (/^[A-Za-z0-9_/.:=@%+-]+$/.test(path)) return path;
  if (/^[A-Za-z]:\\/.test(path) || path.includes('\\')) return '"' + path + '"';
  return "'" + path.replace(/'/g, "'\\''") + "'";
}

export function mount(root, app) {
  // The secret of a token created here: kept in memory only, gone as soon as
  // the page is left.
  let secret = '';
  let usePublic = Boolean(app.state.urls.public_mcp);
  let signature = '';
  const body = h('div', { class: 'connect' });

  root.append(pageHead('02', t('connect.title'), t('connect.lede')), body);

  function render() {
    const state = app.state;
    const binary = state.binary;
    const mcpURL = usePublic && state.urls.public_mcp ? state.urls.public_mcp : state.urls.mcp;
    const token = secret || TOKEN_PLACEHOLDER;

    // Written out by hand to keep "args" on one line; values are JSON-encoded.
    const stdioJSON = [
      '{',
      '  "mcpServers": {',
      '    "tgmcp": {',
      '      "command": ' + JSON.stringify(binary) + ',',
      '      "args": ["stdio"]',
      '    }',
      '  }',
      '}',
    ].join('\n');
    const httpJSON = [
      '{',
      '  "mcpServers": {',
      '    "tgmcp": {',
      '      "type": "http",',
      '      "url": ' + JSON.stringify(mcpURL) + ',',
      '      "headers": { "Authorization": ' + JSON.stringify('Bearer ' + token) + ' }',
      '    }',
      '  }',
      '}',
    ].join('\n');

    clear(body);
    if (state.accounts.length === 0) {
      body.append(notice('info', h('span', null, t('connect.noAccounts') + ' ',
        h('a', { href: '#/accounts' }, t('connect.noAccountsLink')))));
    }

    body.append(
      h('section', { class: 'card reveal-0' },
        h('header', { class: 'card-head' },
          h('p', { class: 'card-tab' }, 'A'),
          h('div', null,
            h('h2', { class: 'card-title' }, 'Claude Code'),
            h('p', { class: 'card-text' }, t('connect.claudeCodeText')))),
        snippet('claude mcp add tgmcp -- ' + shellQuote(binary) + ' stdio', { label: 'Claude Code' })),

      h('section', { class: 'card reveal-1' },
        h('header', { class: 'card-head' },
          h('p', { class: 'card-tab' }, 'B'),
          h('div', null,
            h('h2', { class: 'card-title' }, 'Claude Desktop · Cursor'),
            h('p', { class: 'card-text' }, t('connect.jsonText')))),
        snippet(stdioJSON, { label: 'JSON' }),
        h('ul', { class: 'where' },
          h('li', null, h('strong', null, 'Claude Desktop'), ' — ', t('connect.whereClaude')),
          h('li', null, h('strong', null, 'Cursor'), ' — ', h('code', { class: 'mono' }, '~/.cursor/mcp.json')))),

      h('section', { class: 'card reveal-2' },
        h('header', { class: 'card-head' },
          h('p', { class: 'card-tab' }, 'C'),
          h('div', null,
            h('h2', { class: 'card-title' }, t('connect.httpTitle')),
            h('p', { class: 'card-text' }, t('connect.httpText')))),
        state.urls.public_mcp ? h('div', { class: 'segmented', role: 'group', 'aria-label': t('connect.address') },
          h('button', { type: 'button', 'aria-pressed': String(usePublic), onclick: () => setPublic(true) }, t('connect.public')),
          h('button', { type: 'button', 'aria-pressed': String(!usePublic), onclick: () => setPublic(false) }, t('connect.local'))) : null,
        h('dl', { class: 'kv' },
          h('dt', null, 'URL'),
          h('dd', null, snippet(mcpURL, { label: 'URL' })),
          h('dt', null, t('connect.header')),
          h('dd', null, snippet('Authorization: Bearer ' + token, { label: t('connect.header') }))),
        secret
          ? notice('warn', t('connect.tokenShownOnce'))
          : h('div', { class: 'token-cta' },
            h('p', null, t('connect.needToken')),
            button(t('connect.createToken'), { kind: 'primary', small: true, icon: 'key' }, createToken)),
        h('h3', { class: 'card-subtitle' }, 'Claude Code'),
        snippet('claude mcp add --transport http tgmcp ' + mcpURL + ' --header "Authorization: Bearer ' + token + '"',
          { label: 'Claude Code, HTTP', wrap: true }),
        h('h3', { class: 'card-subtitle' }, t('connect.jsonConfig')),
        snippet(httpJSON, { label: 'JSON, HTTP' }),
        !state.urls.public_mcp ? h('p', { class: 'card-note' }, icon('info'), h('span', null, t('connect.localOnly') + ' ',
          h('a', { href: '#/settings' }, t('connect.localOnlyLink')))) : null));
  }

  function setPublic(value) {
    usePublic = value;
    preserveFocus(body, root, render);
  }

  function createToken() {
    openTokenDialog(app, {
      onCreated: (created) => {
        secret = created.secret;
        preserveFocus(body, root, render);
      },
    });
  }

  const onState = () => {
    const s = app.state;
    const next = JSON.stringify([s.binary, s.urls, s.accounts.length]);
    if (next === signature) return;
    signature = next;
    preserveFocus(body, root, render);
  };
  app.bus.addEventListener('state', onState);
  onState();
  return {
    destroy() {
      secret = '';
      app.bus.removeEventListener('state', onState);
    },
  };
}
