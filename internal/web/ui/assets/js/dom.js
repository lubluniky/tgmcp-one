// DOM helpers. Nodes are always built element by element, never from HTML
// strings: nothing a user or Telegram supplies can become markup.

import { t } from './i18n.js';

const SVG_NS = 'http://www.w3.org/2000/svg';

/**
 * Creates an element.
 *
 * props: `class`, `dataset` (object), `on<event>` listeners, and attributes
 * (false/null/undefined are skipped, true sets an empty attribute). Children
 * may be nodes, strings, numbers, arrays, or null/false (skipped).
 */
export function h(tag, props, ...children) {
  const el = document.createElement(tag);
  for (const [key, value] of Object.entries(props || {})) {
    if (value === null || value === undefined || value === false) continue;
    if (key === 'class') {
      el.className = value;
    } else if (key === 'dataset') {
      Object.assign(el.dataset, value);
    } else if (key.startsWith('on') && typeof value === 'function') {
      el.addEventListener(key.slice(2).toLowerCase(), value);
    } else if (value === true) {
      el.setAttribute(key, '');
    } else {
      el.setAttribute(key, String(value));
    }
  }
  append(el, children);
  return el;
}

function append(parent, children) {
  for (const child of children) {
    if (child === null || child === undefined || child === false) continue;
    if (Array.isArray(child)) append(parent, child);
    else parent.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
}

/** Removes every child of el. */
export function clear(el) {
  el.replaceChildren();
  return el;
}

/** Replaces the children of el; null and false children are skipped. */
export function fill(el, ...children) {
  el.replaceChildren();
  append(el, children);
  return el;
}

function focusKey(el) {
  const cls = String(el.className).replace(/\s*\bis-busy\b/, '');
  return el.tagName + '|' + cls + '|' + (el.getAttribute('aria-label') || el.textContent);
}

/**
 * Runs render, which rebuilds the content of root, and keeps the keyboard
 * focus: on the control that took the place of the focused one (same kind,
 * same label, same position among its equals), else on fallback. Without this
 * a live update would throw a keyboard user back to the top of the page.
 */
export function preserveFocus(root, fallback, render) {
  const focused = document.activeElement;
  if (!focused || !root.contains(focused)) {
    render();
    return;
  }
  const key = focusKey(focused);
  const controls = (el) => Array.from(el.querySelectorAll('button, a[href], input, select, textarea, [tabindex]'));
  const index = controls(root).filter((el) => focusKey(el) === key).indexOf(focused);
  render();
  if (root.contains(document.activeElement)) return;
  const next = controls(root).filter((el) => focusKey(el) === key)[index];
  if (next && !next.disabled) next.focus();
  else fallback.focus();
}

// Stroke icons on a 24×24 grid.
const ICONS = {
  plus: 'M12 5v14M5 12h14',
  x: 'M18 6 6 18M6 6l12 12',
  check: 'M20 6 9 17l-5-5',
  copy: 'M9 9h11v11H9zM5 15H4V4h11v1',
  trash: 'M3 6h18M8 6V4h8v2M19 6l-1 14H6L5 6M10 11v6M14 11v6',
  star: 'm12 2 3.09 6.26L22 9.27l-5 4.87 1.18 6.88L12 17.77l-6.18 3.25L7 14.14 2 9.27l6.91-1.01z',
  key: 'm21 2-2 2m-7.61 7.61a5.5 5.5 0 1 1-7.78 7.78 5.5 5.5 0 0 1 7.78-7.78zm0 0L15.5 7.5m0 0 3 3L22 7l-3-3m-3.5 3.5L19 4',
  lock: 'M5 11h14v10H5zM8 11V7a4 4 0 0 1 8 0v4',
  refresh: 'M23 4v6h-6M1 20v-6h6M3.51 9a9 9 0 0 1 14.85-3.36L23 10M1 14l4.64 4.36A9 9 0 0 0 20.49 15',
  external: 'M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6M15 3h6v6M10 14 21 3',
  logout: 'M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9',
  phone: 'M7 2h10a2 2 0 0 1 2 2v16a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2zM12 18h.01',
  qr: 'M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h3v3h-3zM20.5 14v.01M14 20.5v.01M17.5 20.5H21V17',
  alert: 'M10.29 3.86 1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0zM12 9v4M12 17h.01',
  info: 'M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20zM12 16v-4M12 8h.01',
  sun: 'M12 17a5 5 0 1 0 0-10 5 5 0 0 0 0 10zM12 1v2M12 21v2M4.22 4.22l1.42 1.42M18.36 18.36l1.42 1.42M1 12h2M21 12h2M4.22 19.78l1.42-1.42M18.36 5.64l1.42-1.42',
  moon: 'M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z',
  contrast: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM12 3v18M12 7l5 0M12 12h7M12 17h5',
  edit: 'M12 20h9M16.5 3.5a2.12 2.12 0 0 1 3 3L7 19l-4 1 1-4z',
  arrow: 'M5 12h14M12 5l7 7-7 7',
  back: 'M19 12H5M12 19l-7-7 7-7',
};

/** Returns an inline SVG icon; decorative, hidden from assistive technology. */
export function icon(name, cls) {
  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('class', 'icon' + (cls ? ' ' + cls : ''));
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('focusable', 'false');
  const path = document.createElementNS(SVG_NS, 'path');
  path.setAttribute('d', ICONS[name]);
  svg.append(path);
  return svg;
}

/** A button. opts: kind (primary|secondary|ghost|danger), icon, type, small. */
export function button(label, opts = {}, onClick) {
  const cls = ['btn', 'btn-' + (opts.kind || 'secondary')];
  if (opts.small) cls.push('btn-small');
  if (opts.class) cls.push(opts.class);
  return h('button', {
    type: opts.type || 'button',
    class: cls.join(' '),
    disabled: opts.disabled,
    title: opts.title,
    'aria-label': opts.ariaLabel,
    onclick: onClick,
  }, opts.icon ? icon(opts.icon) : null, label ? h('span', null, label) : null);
}

/** Copies text to the clipboard; resolves to whether it worked. */
export async function copyText(text) {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // Fall through to the selection-based copy.
  }
  // Plain HTTP on a non-loopback address has no Clipboard API.
  const area = h('textarea', { class: 'offscreen', readonly: true, 'aria-hidden': 'true', tabindex: '-1' });
  area.value = text;
  document.body.append(area);
  area.select();
  let ok = false;
  try {
    ok = document.execCommand('copy');
  } catch {
    ok = false;
  }
  area.remove();
  return ok;
}

/** A "copy" button that confirms in place. getText is called on click. */
export function copyButton(getText, opts = {}) {
  const label = h('span', null, opts.label || t('common.copy'));
  const btn = h('button', { type: 'button', class: 'btn btn-' + (opts.kind || 'ghost') + ' btn-small copy-btn' }, icon('copy'), label);
  let timer = 0;
  btn.addEventListener('click', async () => {
    const ok = await copyText(getText());
    label.textContent = ok ? t('common.copied') : t('common.copyFailed');
    btn.classList.toggle('is-done', ok);
    clearTimeout(timer);
    timer = setTimeout(() => {
      label.textContent = opts.label || t('common.copy');
      btn.classList.remove('is-done');
    }, 1800);
  });
  return btn;
}

/** A block of copyable code. */
export function snippet(text, opts = {}) {
  const code = h('code', null, text);
  return h('div', { class: 'snippet' + (opts.wrap ? ' snippet-wrap' : '') },
    h('pre', { tabindex: '0', 'aria-label': opts.label || null }, code),
    copyButton(() => code.textContent, { kind: 'onink' }));
}

let toastHost = null;

/** Shows a short status message. kind: ok | error. */
export function toast(message, kind = 'ok') {
  if (!toastHost) {
    toastHost = h('div', { class: 'toasts', role: 'status', 'aria-live': 'polite' });
    document.body.append(toastHost);
  }
  // Inside an open modal dialog the page behind is inert and hidden from the
  // top layer: show the message within the dialog instead.
  const dialogs = document.querySelectorAll('dialog[open]');
  const host = dialogs.length ? dialogs[dialogs.length - 1] : document.body;
  if (toastHost.parentNode !== host) host.append(toastHost);
  const el = h('div', { class: 'toast toast-' + kind }, icon(kind === 'error' ? 'alert' : 'check'), h('span', null, message));
  toastHost.append(el);
  setTimeout(() => {
    el.classList.add('is-leaving');
    setTimeout(() => el.remove(), 300);
  }, kind === 'error' ? 6000 : 3000);
}

let dialogSeq = 0;

/**
 * Opens a modal dialog and returns { dialog, body, close }.
 * opts: title, kicker, wide, onClose(result).
 * The native <dialog> traps focus and closes on Escape.
 */
export function openDialog(opts = {}) {
  const titleId = 'dlg-title-' + (++dialogSeq);
  const body = h('div', { class: 'dialog-body' });
  const closeBtn = h('button', { type: 'button', class: 'icon-btn dialog-close', 'aria-label': t('common.close') }, icon('x'));
  const dialog = h('dialog', { class: 'dialog' + (opts.wide ? ' dialog-wide' : ''), 'aria-labelledby': titleId },
    h('header', { class: 'dialog-head' },
      h('div', null,
        opts.kicker ? h('p', { class: 'kicker' }, opts.kicker) : null,
        h('h2', { id: titleId, class: 'dialog-title' }, opts.title || '')),
      closeBtn),
    body);
  const previous = document.activeElement;
  let result;
  const close = (value) => {
    result = value;
    dialog.close();
  };
  closeBtn.addEventListener('click', () => close(undefined));
  dialog.addEventListener('close', () => {
    dialog.remove();
    // Back to where the user was; if the page was redrawn meanwhile and that
    // element is gone, to the top of the content rather than nowhere.
    const main = document.getElementById('main');
    if (previous && previous.isConnected) previous.focus();
    else if (main) main.focus();
    if (opts.onClose) opts.onClose(result);
  });
  document.body.append(dialog);
  dialog.showModal();
  return { dialog, body, close, title: dialog.querySelector('.dialog-title') };
}

/**
 * Asks for confirmation. Resolves to true if confirmed.
 * opts: title, text (string or node), confirmLabel, danger.
 */
export function confirmDialog(opts) {
  return new Promise((resolve) => {
    const dlg = openDialog({ title: opts.title, kicker: opts.kicker, onClose: (v) => resolve(v === true) });
    const cancel = button(t('common.cancel'), { kind: 'ghost' }, () => dlg.close(false));
    dlg.body.append(
      typeof opts.text === 'string' ? h('p', { class: 'dialog-text' }, opts.text) : opts.text,
      h('div', { class: 'dialog-actions' },
        cancel,
        button(opts.confirmLabel, { kind: opts.danger ? 'danger' : 'primary' }, () => dlg.close(true))));
    // The safe choice gets the focus.
    cancel.focus();
  });
}

/** A labelled form field. opts: label, hint, error id is managed here. */
export function field(opts, control) {
  const id = control.id || ('f-' + (++dialogSeq));
  control.id = id;
  const hint = opts.hint ? h('p', { class: 'field-hint', id: id + '-hint' }, opts.hint) : null;
  const error = h('p', { class: 'field-error', id: id + '-error', role: 'alert', hidden: true });
  const described = [hint ? hint.id : null, error.id].filter(Boolean).join(' ');
  control.setAttribute('aria-describedby', described);
  const wrap = h('div', { class: 'field' + (opts.class ? ' ' + opts.class : '') },
    h('label', { class: 'field-label', for: id }, opts.label),
    control, hint, error);
  wrap.setError = (message) => {
    error.hidden = !message;
    error.textContent = message || '';
    control.toggleAttribute('aria-invalid', Boolean(message));
  };
  return wrap;
}

/** A live message area for form-level errors and notes. */
export function notice(kind, content) {
  return h('div', { class: 'notice notice-' + kind, role: kind === 'error' ? 'alert' : null },
    icon(kind === 'error' || kind === 'warn' ? 'alert' : kind === 'ok' ? 'check' : 'info'),
    h('div', { class: 'notice-text' }, content));
}

/**
 * Runs an async action while showing the button as busy. A second activation
 * meanwhile is ignored. The button is not disabled: a disabled control would
 * drop the keyboard focus.
 */
export async function withBusy(btn, action) {
  if (btn.disabled || btn.classList.contains('is-busy')) return undefined;
  btn.classList.add('is-busy');
  btn.setAttribute('aria-busy', 'true');
  try {
    return await action();
  } finally {
    btn.classList.remove('is-busy');
    btn.removeAttribute('aria-busy');
  }
}
