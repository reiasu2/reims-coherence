import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { createRequire } from 'node:module';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const repoRoot = path.resolve(__dirname, '..');
const require = createRequire(import.meta.url);
const panel = require(path.join(repoRoot, 'panel', 'app.js'));

function createMockHost(handlers = {}, options = {}) {
  const rpcCalls = [];
  const winListeners = new Set();
  const hostOrigin = options.hostOrigin || '';

  const mockWin = {
    addEventListener(type, fn) {
      if (type === 'message') winListeners.add(fn);
    },
    removeEventListener(type, fn) {
      if (type === 'message') winListeners.delete(fn);
    },
  };

  function dispatchRawEvent(event) {
    for (const fn of winListeners) {
      fn(event);
    }
  }

  let mockParent = null;

  function dispatchFromHost(data) {
    dispatchRawEvent({ data, source: mockParent, origin: hostOrigin });
  }

  mockParent = {
    postMessage(msg) {
      assert.equal(msg.type, 'reims:rpc');
      rpcCalls.push({ id: msg.id, method: msg.method, params: msg.params });

      const handler = handlers[msg.method];
      Promise.resolve()
        .then(() => {
          if (!handler) throw new Error(`Unhandled RPC method: ${msg.method}`);
          return handler(msg.params, { dispatchFromHost, dispatchRawEvent, id: msg.id });
        })
        .then((result) => {
          dispatchFromHost({
            type: 'reims:rpc-result',
            id: msg.id,
            ok: true,
            result,
          });
        })
        .catch((err) => {
          dispatchFromHost({
            type: 'reims:rpc-result',
            id: msg.id,
            ok: false,
            error: err && err.message ? err.message : String(err),
            errorDetail: err && err.detail ? err.detail : '',
          });
        });
    },
  };

  const bridge = panel.createBridgeClient(
    mockWin,
    mockParent,
    options.expectedOrigin ? { expectedOrigin: options.expectedOrigin } : undefined,
  );
  return { bridge, rpcCalls, dispatchFromHost, dispatchRawEvent, mockParent };
}

class MockClassList {
  constructor(initial = []) {
    this._set = new Set(initial);
  }
  add(...names) {
    for (const n of names) if (n) this._set.add(n);
  }
  remove(...names) {
    for (const n of names) this._set.delete(n);
  }
  toggle(name, force) {
    if (force === undefined) {
      if (this._set.has(name)) {
        this._set.delete(name);
        return false;
      }
      this._set.add(name);
      return true;
    }
    if (force) this._set.add(name);
    else this._set.delete(name);
    return Boolean(force);
  }
  contains(name) {
    return this._set.has(name);
  }
}

class MockElement {
  constructor(tagName = 'div', id = '') {
    this.tagName = tagName.toUpperCase();
    this.id = id;
    this.classList = new MockClassList();
    this.dataset = {};
    this.attributes = {};
    this.style = {
      _props: new Map(),
      setProperty(k, v) {
        this._props.set(k, v);
      },
      getPropertyValue(k) {
        return this._props.get(k) || '';
      },
    };
    this.children = [];
    this.listeners = new Map();
    this._textContent = '';
    this.value = '';
    this.checked = false;
    this.disabled = false;
    this.open = false;
    this.placeholder = '';
    this.src = '';
    this.alt = '';
    this.title = '';
  }

  get className() {
    return Array.from(this.classList._set).join(' ');
  }

  set className(val) {
    this.classList = new MockClassList(String(val || '').split(/\s+/).filter(Boolean));
  }

  get textContent() {
    if (this.children.length === 0) return this._textContent;
    return this.children.map((c) => c.textContent).join('');
  }

  set textContent(val) {
    this._textContent = String(val ?? '');
    this.children = [];
  }

  appendChild(child) {
    this.children.push(child);
    return child;
  }

  setAttribute(name, value) {
    this.attributes[name] = String(value);
  }

  getAttribute(name) {
    return this.attributes[name] ?? null;
  }

  addEventListener(type, fn) {
    if (!this.listeners.has(type)) this.listeners.set(type, new Set());
    this.listeners.get(type).add(fn);
  }

  dispatchEvent(type, event = {}) {
    const set = this.listeners.get(type);
    if (!set) return;
    for (const fn of set) fn(event);
  }

  querySelectorAll(selector) {
    const out = [];
    const matchAttr = selector.match(/^\[([a-z0-9-]+)\]$/i);
    const visit = (node) => {
      for (const child of node.children) {
        if (matchAttr) {
          const attr = matchAttr[1];
          const dataKey = attr.startsWith('data-')
            ? attr.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase())
            : null;
          if ((dataKey && child.dataset[dataKey] !== undefined) || child.attributes[attr] !== undefined) {
            out.push(child);
          }
        }
        visit(child);
      }
    };
    visit(this);
    return out;
  }
}

function createMockDocument() {
  const byId = new Map();
  const rootEl = new MockElement('html');
  rootEl.lang = 'zh-CN';
  rootEl.dir = 'ltr';
  rootEl.dataset.theme = 'light';

  const make = (id, tag = 'div', i18nKey = '') => {
    const node = new MockElement(tag, id);
    if (i18nKey) node.dataset.i18n = i18nKey;
    byId.set(id, node);
    rootEl.appendChild(node);
    return node;
  };

  make('conn-badge', 'span');
  make('conn-badge-text', 'span', 'statusWaiting');
  make('meta-host', 'span');
  make('meta-sep-1', 'span');
  make('meta-popped', 'span');
  make('btn-refresh', 'button');
  make('status-loading', 'section');
  make('error-banner', 'section');
  make('error-banner-title', 'div', 'errorTitle');
  make('error-banner-text', 'div');
  make('btn-error-retry', 'button', 'retry');
  make('btn-error-dismiss', 'button', 'dismiss');
  make('feedback-banner', 'section');
  make('feedback-banner-text', 'div');
  make('btn-feedback-dismiss', 'button', 'dismiss');
  make('permission-banner', 'section');
  make('permission-banner-desc', 'div');
  make('btn-request-permissions', 'button', 'requestPermissions');
  make('stage-manager-banner', 'section');
  make('stage-manager-title', 'div', 'stageManagerTitle');
  make('stage-manager-desc', 'div', 'stageManagerDesc');
  make('btn-dismiss-stage-manager', 'button', 'dismiss');
  make('agent-update-banner', 'section');
  make('agent-update-title', 'div', 'agentUpdateTitle');
  make('agent-update-desc', 'div');
  make('btn-upgrade-agent', 'button', 'agentUpdateUpgradeBtn');
  make('btn-copy-upgrade-cmd', 'button', 'agentUpdateCopyBtn');
  make('btn-dismiss-agent-update', 'button', 'agentUpdateLaterBtn');
  make('drop-notice-banner', 'section');
  make('drop-notice-title', 'div');
  make('drop-notice-desc', 'div');
  make('btn-dismiss-drop-notice', 'button', 'dismiss');
  make('install-details', 'details');
  make('install-card-title', 'span');
  make('install-gateway-badge', 'span');
  make('install-command-code', 'code');
  make('btn-copy-install', 'button');
  make('btn-type-install', 'button');
  make('install-vm-picker', 'div');
  make('select-install-vm', 'select');
  make('install-vm-auth-hint', 'div');
  make('copy-fallback-hint', 'div');

  make('tab-apps', 'button', 'tabApps');
  make('tab-windows', 'button', 'tabWindows');
  make('tab-windows-count', 'span');
  make('tab-settings', 'button', 'tabSettings');
  make('panel-apps', 'section');
  make('panel-windows', 'section');
  make('panel-settings', 'section');

  make('input-app-search', 'input');
  make('btn-clear-search', 'button');
  make('btn-refresh-apps', 'button');
  make('btn-toggle-custom-form', 'button');
  make('custom-app-card', 'section');
  make('custom-app-form', 'div');
  make('input-custom-name', 'input');
  make('input-custom-bundle', 'input');
  make('input-custom-path', 'input');
  make('input-custom-args', 'input');
  make('custom-form-error', 'div');
  make('btn-cancel-custom-app', 'button');
  make('btn-save-custom-app', 'button');

  make('apps-empty-state', 'section');
  make('apps-empty-title', 'div');
  make('apps-empty-desc', 'div');
  make('apps-pinned-section', 'section');
  make('apps-pinned-count', 'span');
  make('apps-pinned-list', 'div');
  make('apps-all-section', 'section');
  make('apps-all-count', 'span');
  make('apps-all-list', 'div');

  make('windows-summary', 'div');
  make('btn-refresh-windows', 'button');
  make('windows-empty-state', 'section');
  make('windows-empty-title', 'div');
  make('windows-empty-desc', 'div');
  make('menu-bar-card', 'section');
  make('menu-bar-app-name', 'span', 'menuBarTitle');
  make('btn-refresh-menu-bar', 'button', 'refreshMenuBar');
  make('menu-bar-items', 'div');
  make('menu-bar-dropdown', 'div');
  make('windows-list-card', 'section');
  make('windows-list', 'div');

  make('settings-save-state', 'span');
  const styleGroup = make('choice-window-style', 'div');
  for (const val of ['native', 'borderless']) {
    const btn = new MockElement('button');
    btn.dataset.windowStyle = val;
    styleGroup.appendChild(btn);
  }
  const inputGroup = make('choice-input-mode', 'div');
  for (const val of ['host_ime', 'passthrough']) {
    const btn = new MockElement('button');
    btn.dataset.inputMode = val;
    inputGroup.appendChild(btn);
  }
  make('pref-allow-upscaling', 'input');
  make('toggle-ctrl-to-cmd', 'input');
  make('pref-win-to-cmd', 'input');
  make('pref-auto-hide-vm', 'input');
  make('pref-desktop-shortcuts', 'input');
  make('pref-file-drop', 'input');
  make('pref-file-drop-desc', 'div', 'settingFileDropDesc');
  make('pref-tray-icon', 'input');
  make('pref-tray-icon-label', 'label', 'settingTrayIcon');
  make('pref-tray-icon-desc', 'div', 'settingTrayIconDesc');
  make('pref-auto-popout-new', 'input');
  make('pref-auto-popout-new-label', 'label', 'settingAutoPopOutNewWindows');
  make('pref-auto-popout-new-desc', 'div', 'settingAutoPopOutNewWindowsDesc');
  make('pref-remember-layout', 'input');
  make('pref-remember-layout-label', 'label', 'settingRememberWindowLayout');
  make('pref-remember-layout-desc', 'div', 'settingRememberWindowLayoutDesc');
  make('settings-stage-manager-title', 'span', 'settingsStageManagerTitle');
  make('settings-stage-manager-desc', 'div', 'settingsStageManagerDesc');
  make('settings-tip-resize-label', 'span', 'settingsTipWindowResizeLabel');
  make('settings-tip-resize-desc', 'span', 'settingsTipWindowResizeDesc');
  make('settings-tip-ime-label', 'span', 'settingsTipImeLabel');
  make('settings-tip-ime-desc', 'span', 'settingsTipImeDesc');
  make('settings-tip-win-label', 'span', 'settingsTipWinKeyLabel');
  make('settings-tip-win-desc', 'span', 'settingsTipWinKeyDesc');
  make('settings-tip-retract-label', 'span', 'settingsTipQuickRetractLabel');
  make('settings-tip-retract-desc', 'span', 'settingsTipQuickRetractDesc');

  return {
    documentElement: rootEl,
    getElementById(id) {
      return byId.get(id) || null;
    },
    createElement(tag) {
      return new MockElement(tag);
    },
    querySelectorAll(sel) {
      return rootEl.querySelectorAll(sel);
    },
  };
}

function sampleDisconnectedStatus() {
  return {
    connected: false,
    agent: null,
    gateway: {
      port: 54321,
      hostForGuest: '10.0.2.2',
      tokenMasked: 'abcd****wxyz',
      installCommand: 'curl -fsSL 10.0.2.2:54321/install.sh?token=secret | sh',
      connectedSince: '',
    },
    pinnedBundleIds: [],
    customApps: [],
    openWindowIds: [],
    preferences: {
      windowStyle: 'native',
      inputMode: 'host_ime',
      ctrlToCmd: true,
    },
  };
}

function sampleConnectedStatus(overrides = {}) {
  return Object.assign({
    connected: true,
    agent: {
      agentVersion: '0.1.0',
      hostName: 'Reims-Mac',
      macOSVersion: '15.4',
      arch: 'x86_64',
      permissions: {
        screenRecording: true,
        accessibility: true,
      },
    },
    gateway: {
      port: 54321,
      hostForGuest: '10.0.2.2',
      tokenMasked: 'abcd****wxyz',
      installCommand: 'curl -fsSL 10.0.2.2:54321/install.sh?token=secret | sh',
      connectedSince: '2026-12-04T12:00:00Z',
    },
    pinnedBundleIds: ['com.apple.Safari'],
    customApps: [
      { id: 'custom-1', name: 'WeChat', bundleId: 'com.tencent.xinWeChat', path: '/Applications/WeChat.app', args: [] },
    ],
    openWindowIds: [101],
    preferences: {
      windowStyle: 'native',
      inputMode: 'host_ime',
      ctrlToCmd: true,
    },
  }, overrides);
}

function sampleApps() {
  return [
    {
      bundleId: 'com.apple.Safari',
      name: 'Safari',
      path: '/Applications/Safari.app',
      iconPngBase64: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=',
    },
    {
      bundleId: 'com.apple.Notes',
      name: 'Notes',
      path: '/System/Applications/Notes.app',
      iconPngBase64: '',
    },
    {
      bundleId: 'com.microsoft.VSCode',
      name: 'Visual Studio Code',
      path: '/Applications/Visual Studio Code.app',
      iconPngBase64: '',
    },
  ];
}

function sampleWindows() {
  return [
    {
      id: 101,
      pid: 2001,
      bundleId: 'com.apple.Safari',
      appName: 'Safari',
      title: 'Apple',
      x: 100,
      y: 100,
      width: 1280,
      height: 800,
      layer: 0,
      isPopup: false,
      isMain: true,
    },
    {
      id: 102,
      pid: 2001,
      bundleId: 'com.apple.Safari',
      appName: 'Safari',
      title: 'Context Menu',
      x: 150,
      y: 160,
      width: 240,
      height: 180,
      layer: 101,
      isPopup: true,
      isMain: false,
      ownerWindowId: 101,
    },
    {
      id: 103,
      pid: 2002,
      bundleId: 'com.apple.Notes',
      appName: 'Notes',
      title: 'Daily Notes',
      x: 300,
      y: 120,
      width: 900,
      height: 640,
      layer: 0,
      isPopup: false,
      isMain: true,
    },
  ];
}

test('panel build supplies identical HTML at both Reims-Go view entry paths', (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'coherence-panel-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const manifest = JSON.parse(fs.readFileSync(path.join(repoRoot, 'plugin.json'), 'utf8'));
  const entry = manifest.contributes.views[0].entry;
  const html = fs.readFileSync(path.join(repoRoot, entry));
  fs.mkdirSync(path.join(dir, manifest.entry.panelDir));
  fs.writeFileSync(path.join(dir, entry), html);

  execFileSync(process.execPath, [path.join(repoRoot, 'scripts', 'build-panel.mjs')], { cwd: dir });
  assert.deepEqual(fs.readFileSync(path.join(dir, entry)), html);
  assert.deepEqual(fs.readFileSync(path.join(dir, manifest.entry.panelDir, entry)), html);
});

test('static panel assets obey Reims-Go L4 sandbox security rules', () => {
  const html = fs.readFileSync(path.join(repoRoot, 'panel', 'index.html'), 'utf8');
  const css = fs.readFileSync(path.join(repoRoot, 'panel', 'styles.css'), 'utf8');
  const js = fs.readFileSync(path.join(repoRoot, 'panel', 'app.js'), 'utf8');

  for (const [name, content] of [['index.html', html], ['styles.css', css], ['app.js', js]]) {
    assert.equal(/https?:\/\//i.test(content), false, `${name} must not reference external http(s) URLs`);
  }

  // No inline event handlers in HTML markup (check outside inline style / script blocks)
  const styleBlockRe = new RegExp('<style id="coh-inline-styles">\\r?\\n([\\s\\S]*?)\\r?\\n\\s*</style>');
  const scriptBlockRe = new RegExp('<' + 'script>\\r?\\n([\\s\\S]*?)\\r?\\n\\s*</' + 'script>');
  const styleMatch = html.match(styleBlockRe);
  const scriptMatch = html.match(scriptBlockRe);
  assert.ok(styleMatch, 'index.html must contain inline <style id="coh-inline-styles">');
  assert.ok(scriptMatch, 'index.html must contain inline script block');

  // Verify self-contained inlining: no external stylesheet/script refs and exact sync with authoritative sources
  assert.equal(/<link\b[^>]*rel=["']stylesheet["']/i.test(html), false, 'index.html must not load external stylesheets');
  const externalScriptRe = new RegExp('<' + 'script\\b[^>]*\\bsrc=', 'i');
  assert.equal(externalScriptRe.test(html), false, 'index.html must not load external script files');

  const norm = (s) => s.replace(/\r\n/g, '\n').trim();
  assert.equal(norm(styleMatch[1]), norm(css), 'inline <style id="coh-inline-styles"> must stay in sync with panel/styles.css');
  assert.equal(norm(scriptMatch[1]), norm(js), 'inline script block must stay in sync with panel/app.js');

  const htmlMarkupOnly = html.replace(styleBlockRe, '').replace(scriptBlockRe, '');
  assert.equal(/\son[a-z]+\s*=/i.test(htmlMarkupOnly), false, 'index.html must not contain inline event handlers');
  assert.equal(/<form\b/i.test(htmlMarkupOnly), false, 'index.html must not use <form> (Reims-Go iframe sandbox omits allow-forms)');
  assert.equal(/\btype\s*=\s*["']submit["']/i.test(htmlMarkupOnly), false, 'index.html must not use type="submit" inside sandboxed iframe');
  for (const m of htmlMarkupOnly.matchAll(/<button\b([^>]*)>/gi)) {
    assert.equal(/\btype\s*=\s*["']button["']/i.test(m[1]), true, `every <button> in index.html must declare type="button": ${m[0]}`);
  }

  // No dynamic code execution or closing script tag in JS
  const closingScriptRe = new RegExp('</' + 'script', 'i');
  assert.equal(closingScriptRe.test(js), false, 'app.js must not contain closing script tag');
  const dynamicExecRe = new RegExp('\\b' + 'ev' + 'al\\s*\\(');
  assert.equal(dynamicExecRe.test(js), false, 'app.js must not invoke dynamic code evaluation');
  const dynamicFnRe = new RegExp('\\bnew\\s+' + 'Func' + 'tion\\b');
  assert.equal(dynamicFnRe.test(js), false, 'app.js must not use dynamic Function constructor');
  assert.equal(/\binnerHTML\b/.test(js), false, 'app.js must not assign innerHTML');

  // CSS safety rules
  assert.equal(/@import\b/i.test(css), false, 'styles.css must not use @import');
  assert.equal(/\burl\s*\(/i.test(css), false, 'styles.css must not use url()');
  assert.equal(/<\/style/i.test(css), false, 'styles.css must not contain </style');
  assert.equal(/\bexpression\s*\(/i.test(css), false, 'styles.css must not use expression()');
});

test('bridge handshake, disconnected state rendering, copy install command and fallback', async () => {
  let failCopy = false;
  const copiedTexts = [];
  const doc = createMockDocument();

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN', dir: 'ltr' }),
    'events.subscribe': () => ({ ok: true }),
    'ui.copy': ({ text }) => {
      if (failCopy) throw new Error('clipboard denied');
      copiedTexts.push(text);
      return { ok: true };
    },
    'command.invoke': ({ command }) => {
      if (command === 'status') return sampleDisconnectedStatus();
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  assert.deepEqual(
    host.rpcCalls.map((c) => c.method),
    ['hello', 'events.subscribe', 'command.invoke'],
  );
  assert.deepEqual(host.rpcCalls[2].params, { command: 'status', args: {} });

  // Disconnected UI checks
  assert.equal(ctrl.getState().connected, false);
  assert.equal(doc.getElementById('conn-badge').classList.contains('is-disconnected'), true);
  assert.equal(doc.getElementById('conn-badge-text').textContent, '等待 macOS 助手连接');
  assert.equal(doc.getElementById('install-details').open, true);
  assert.equal(doc.getElementById('permission-banner').classList.contains('is-hidden'), true);
  assert.equal(doc.getElementById('apps-empty-state').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('apps-empty-title').textContent, '尚未连接到 macOS 助手');

  // Copy install command succeeds via bridge ui.copy
  const copyOk = await ctrl.copyInstallCommand();
  assert.deepEqual(copyOk, { ok: true, fallback: false });
  assert.equal(copiedTexts.length, 1);
  assert.match(copiedTexts[0], /install\.sh/);
  assert.equal(doc.getElementById('copy-fallback-hint').classList.contains('is-hidden'), true);

  // Copy install command falls back gracefully when ui.copy fails
  failCopy = true;
  const copyFail = await ctrl.copyInstallCommand();
  assert.deepEqual(copyFail, { ok: false, fallback: true });
  assert.equal(doc.getElementById('copy-fallback-hint').classList.contains('is-hidden'), false);
  assert.match(doc.getElementById('copy-fallback-hint').textContent, /Ctrl\+C/);

  ctrl.destroy();
  host.bridge.destroy();
});

test('connected state, missing permissions banner, permissions-request, theme and zh-CN/en-US switching', async () => {
  let permRequests = 0;
  const doc = createMockDocument();

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN', dir: 'ltr' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') {
        return sampleConnectedStatus({
          agent: {
            agentVersion: '0.1.0',
            hostName: 'Reims-Mac',
            macOSVersion: '15.4',
            arch: 'x86_64',
            permissions: {
              screenRecording: false,
              accessibility: true,
            },
          },
        });
      }
      if (command === 'apps-list') {
        return {
          connected: true,
          apps: sampleApps(),
          pinnedBundleIds: ['com.apple.Safari'],
          customApps: [],
        };
      }
      if (command === 'windows-list') {
        return {
          connected: true,
          activePid: 2001,
          windows: sampleWindows(),
          openWindowIds: [101],
        };
      }
      if (command === 'permissions-request') {
        permRequests += 1;
        return { requested: true };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  assert.equal(ctrl.getState().connected, true);
  assert.equal(doc.getElementById('conn-badge').classList.contains('is-connected'), true);
  assert.equal(doc.getElementById('conn-badge-text').textContent, '已连接 macOS 助手');
  assert.match(doc.getElementById('meta-host').textContent, /Reims-Mac/);
  assert.match(doc.getElementById('meta-host').textContent, /15\.4/);
  assert.equal(doc.getElementById('meta-popped').textContent, '已弹出 1 个窗口');
  // Connected collapses install guide by default
  assert.equal(doc.getElementById('install-details').open, false);

  // Missing permission banner is visible and names Screen Recording
  assert.equal(doc.getElementById('permission-banner').classList.contains('is-hidden'), false);
  assert.match(doc.getElementById('permission-banner-desc').textContent, /屏幕录制/);

  // Request permissions invokes permissions-request
  await ctrl.requestPermissions();
  assert.equal(permRequests, 1);
  assert.equal(doc.getElementById('feedback-banner').classList.contains('is-hidden'), false);

  // Switch theme to dark and inject custom token
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'theme.changed',
    data: { appearance: 'dark', tokens: { '--accent': '#0a84ff' } },
  });
  assert.equal(ctrl.getState().appearance, 'dark');
  assert.equal(doc.documentElement.dataset.theme, 'dark');
  assert.equal(doc.documentElement.style.getPropertyValue('--accent'), '#0a84ff');

  // Switch locale to en-US and verify DOM labels update
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.equal(ctrl.getState().locale, 'en-US');
  assert.equal(doc.documentElement.lang, 'en-US');
  assert.equal(doc.getElementById('conn-badge-text').textContent, 'macOS Agent Connected');
  assert.equal(doc.getElementById('meta-popped').textContent, '1 popped out');
  assert.match(doc.getElementById('permission-banner-desc').textContent, /Screen Recording/);

  // Direct host handshake messages (reims:theme & reims:i18n) update theme, tokens, and locale immediately
  host.dispatchFromHost({
    type: 'reims:theme',
    appearance: 'light',
    locale: 'zh-CN',
    dir: 'ltr',
    tokens: { '--accent': '#007aff', '--surface-1': '#f5f6f8' },
    messages: {},
  });
  assert.equal(ctrl.getState().appearance, 'light');
  assert.equal(doc.documentElement.dataset.theme, 'light');
  assert.equal(doc.documentElement.style.getPropertyValue('--accent'), '#007aff');
  assert.equal(ctrl.getState().locale, 'zh-CN');
  assert.equal(doc.documentElement.lang, 'zh-CN');
  assert.equal(doc.getElementById('conn-badge-text').textContent, '已连接 macOS 助手');

  host.dispatchFromHost({
    type: 'reims:i18n',
    locale: 'en-US',
    dir: 'rtl',
    messages: {},
  });
  assert.equal(ctrl.getState().locale, 'en-US');
  assert.equal(ctrl.getState().dir, 'rtl');
  assert.equal(doc.documentElement.lang, 'en-US');
  assert.equal(doc.documentElement.dir, 'rtl');
  assert.equal(doc.getElementById('conn-badge-text').textContent, 'macOS Agent Connected');

  ctrl.destroy();
  host.bridge.destroy();
});

test('apps search, pinning, custom app save/delete, icon sanitization, and launch with autoPopOut', async () => {
  const doc = createMockDocument();
  let pinnedBundleIds = ['com.apple.Safari'];
  let customApps = [
    { id: 'custom-1', name: 'WeChat', bundleId: 'com.tencent.xinWeChat', path: '/Applications/WeChat.app', args: [] },
  ];
  const launchCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') {
        return sampleConnectedStatus({ pinnedBundleIds, customApps });
      }
      if (command === 'apps-list') {
        return { connected: true, apps: sampleApps(), pinnedBundleIds, customApps };
      }
      if (command === 'windows-list') {
        return { connected: true, activePid: 2001, windows: sampleWindows(), openWindowIds: [101] };
      }
      if (command === 'apps-pin') {
        if (args.pinned) {
          if (!pinnedBundleIds.includes(args.bundleId)) pinnedBundleIds = [...pinnedBundleIds, args.bundleId];
        } else {
          pinnedBundleIds = pinnedBundleIds.filter((id) => id !== args.bundleId);
        }
        return { pinnedBundleIds };
      }
      if (command === 'apps-custom-save') {
        const saved = { id: 'custom-2', ...args };
        customApps = [...customApps, saved];
        return { customApps };
      }
      if (command === 'apps-custom-delete') {
        customApps = customApps.filter((c) => c.id !== args.id);
        return { customApps };
      }
      if (command === 'apps-launch') {
        launchCalls.push(args);
        return { launched: true, poppedWindowId: 205 };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  // Initial partition: 2 pinned/custom (WeChat + Safari), 2 regular (Notes + VSCode)
  assert.equal(doc.getElementById('apps-pinned-list').children.length, 2);
  assert.equal(doc.getElementById('apps-all-list').children.length, 2);

  // Search narrows results and handles no-match empty state
  ctrl.setSearchQuery('vscode');
  assert.equal(doc.getElementById('apps-pinned-list').children.length, 0);
  assert.equal(doc.getElementById('apps-all-list').children.length, 1);

  ctrl.setSearchQuery('nonexistent-app-xyz');
  assert.equal(doc.getElementById('apps-empty-state').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('apps-empty-title').textContent, '没有匹配的应用');

  ctrl.setSearchQuery('');

  // Pin Notes -> moves into pinned section
  await ctrl.togglePinApp('com.apple.Notes', true);
  assert.equal(ctrl.getState().pinnedBundleIds.includes('com.apple.Notes'), true);
  assert.equal(doc.getElementById('apps-pinned-list').children.length, 3);
  assert.equal(doc.getElementById('apps-all-list').children.length, 1);

  // Unpin Safari -> moves back to all apps
  await ctrl.togglePinApp('com.apple.Safari', false);
  assert.equal(ctrl.getState().pinnedBundleIds.includes('com.apple.Safari'), false);

  // Custom app validation rejects missing name or missing bundleId/path
  const badSave = await ctrl.saveCustomApp({ name: '', bundleId: '', path: '', argsText: '' });
  assert.equal(badSave, null);
  assert.equal(ctrl.getState().customForm.errorKey, 'errCustomNameRequired');

  const badTarget = await ctrl.saveCustomApp({ name: 'MyTool', bundleId: '', path: '', argsText: '' });
  assert.equal(badTarget, null);
  assert.equal(ctrl.getState().customForm.errorKey, 'errCustomTargetRequired');

  // Valid custom app save with quoted args
  await ctrl.saveCustomApp({
    name: 'iTerm2',
    bundleId: 'com.googlecode.iterm2',
    path: '/Applications/iTerm.app',
    argsText: '--profile "Dev Box" --tab',
  });
  assert.equal(ctrl.getState().customApps.length, 2);
  assert.deepEqual(ctrl.getState().customApps[1].args, ['--profile', 'Dev Box', '--tab']);

  // Delete custom app
  await ctrl.deleteCustomApp('custom-1', 'WeChat');
  assert.equal(ctrl.getState().customApps.length, 1);
  assert.equal(ctrl.getState().customApps[0].id, 'custom-2');

  // Launch app sends autoPopOut: true
  await ctrl.launchApp({
    name: 'Safari',
    bundleId: 'com.apple.Safari',
    path: '/Applications/Safari.app',
  });
  assert.deepEqual(launchCalls[0], {
    bundleId: 'com.apple.Safari',
    path: '/Applications/Safari.app',
    autoPopOut: true,
  });

  // Icon sanitizer accepts valid base64 and rejects scripts/URLs
  assert.match(panel.sanitizeIconDataUrl('iVBORw0KGgo='), /^data:image\/png;base64,iVBORw0KGgo=$/);
  assert.equal(panel.sanitizeIconDataUrl('javascript:alert(1)'), '');

  ctrl.destroy();
  host.bridge.destroy();
});

test('windows tab filters isPopup, opens, retracts, and closes guest windows', async () => {
  const doc = createMockDocument();
  let openWindowIds = [101];
  const closeCalls = [];
  const openCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus({ openWindowIds });
      if (command === 'apps-list') {
        return {
          connected: true,
          apps: [
            {
              bundleId: 'com.apple.Safari',
              name: 'Safari',
              path: '/Applications/Safari.app',
              iconPngBase64: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB',
            },
          ],
          pinnedBundleIds: [],
          customApps: [],
        };
      }
      if (command === 'windows-list') {
        return { connected: true, activePid: 2001, windows: sampleWindows(), openWindowIds };
      }
      if (command === 'windows-open') {
        openCalls.push(args);
        openWindowIds = [...new Set([...openWindowIds, args.windowId])];
        return { opened: true, openWindowIds };
      }
      if (command === 'windows-close') {
        closeCalls.push(args);
        openWindowIds = openWindowIds.filter((id) => id !== args.windowId);
        return { closed: true, openWindowIds };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();
  ctrl.setActiveTab('windows');

  // 3 raw windows with 1 isPopup=true -> only 2 rendered
  const rows = doc.getElementById('windows-list').children;
  assert.equal(rows.length, 2);
  assert.equal(doc.getElementById('tab-windows-count').textContent, '2');
  // Matched app icon renders as <img>, unmatched falls back to initial letter
  const firstIcon = rows[0].children[0].children[0];
  assert.equal(firstIcon.className, 'coh-app-icon');
  assert.equal(firstIcon.children.length, 1);
  assert.equal(firstIcon.children[0].tagName, 'IMG');
  assert.equal(firstIcon.children[0].src, 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB');
  const secondIcon = rows[1].children[0].children[0];
  assert.equal(secondIcon.className, 'coh-app-icon');
  assert.equal(secondIcon.children.length, 0);
  assert.equal(secondIcon.textContent, 'N');

  // Pop out window 103
  await ctrl.openWindow({ id: 103, pid: 2002, appName: 'Notes', title: 'Daily Notes' });
  assert.deepEqual(openCalls[0], { windowId: 103, pid: 2002 });
  assert.deepEqual(ctrl.getState().openWindowIds.sort(), [101, 103]);

  // Retract window 101 (closeInGuest: false)
  await ctrl.closeWindow({ id: 101, pid: 2001, appName: 'Safari', title: 'Apple' }, false);
  assert.deepEqual(closeCalls[0], { windowId: 101, closeInGuest: false });
  assert.deepEqual(ctrl.getState().openWindowIds, [103]);
  assert.equal(doc.getElementById('windows-list').children.length, 2);

  // Close window 103 in guest (closeInGuest: true)
  await ctrl.closeWindow({ id: 103, pid: 2002, appName: 'Notes', title: 'Daily Notes' }, true);
  assert.deepEqual(closeCalls[1], { windowId: 103, closeInGuest: true });
  assert.equal(doc.getElementById('windows-list').children.length, 1);

  ctrl.destroy();
  host.bridge.destroy();
});

test('settings updates invoke settings-update, show saved state, and roll back on error with retry', async () => {
  const doc = createMockDocument();
  let failNextUpdate = false;
  let prefs = { windowStyle: 'native', inputMode: 'host_ime', ctrlToCmd: true };
  const updateCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus({ preferences: prefs });
      if (command === 'apps-list') return { connected: true, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected: true, activePid: 0, windows: [], openWindowIds: [] };
      if (command === 'settings-update') {
        updateCalls.push(args);
        if (failNextUpdate) {
          failNextUpdate = false;
          throw new Error('disk full');
        }
        prefs = { ...prefs, ...args };
        return { preferences: prefs };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();
  ctrl.setActiveTab('settings');

  // Switch windowStyle to borderless
  await ctrl.updateSettings({ windowStyle: 'borderless' });
  assert.deepEqual(updateCalls[0], { windowStyle: 'borderless' });
  assert.equal(ctrl.getState().preferences.windowStyle, 'borderless');
  assert.equal(ctrl.getState().settingsSaved, true);
  assert.equal(doc.getElementById('settings-save-state').textContent, '已保存');

  // Switch inputMode to passthrough and ctrlToCmd to false
  await ctrl.updateSettings({ inputMode: 'passthrough' });
  await ctrl.updateSettings({ ctrlToCmd: false });
  assert.equal(ctrl.getState().preferences.inputMode, 'passthrough');
  assert.equal(ctrl.getState().preferences.ctrlToCmd, false);
  assert.equal(doc.getElementById('toggle-ctrl-to-cmd').checked, false);

  // Failed update rolls back and shows error banner; retry re-invokes settings-update
  failNextUpdate = true;
  await ctrl.updateSettings({ ctrlToCmd: true });
  assert.equal(ctrl.getState().preferences.ctrlToCmd, false);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('error-banner-text').textContent, 'disk full');

  await ctrl.retryLastAction();
  assert.equal(ctrl.getState().preferences.ctrlToCmd, true);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);

  ctrl.destroy();
  host.bridge.destroy();
});

test('#12 bridge ignores forged RPC replies and theme.changed events from other windows or wrong origins', async () => {
  const expectedOrigin = 'wails://wails.localhost';
  let resolveRealRpc;
  let capturedRpcId = '';
  const themeEvents = [];

  const host = createMockHost(
    {
      hello: (_params, ctx) => {
        capturedRpcId = ctx.id;
        return new Promise((resolve) => {
          resolveRealRpc = resolve;
        });
      },
    },
    { hostOrigin: expectedOrigin, expectedOrigin },
  );

  host.bridge.on('theme.changed', (data) => {
    themeEvents.push(data);
  });

  const helloPromise = host.bridge.call('hello', {});
  await new Promise((r) => setImmediate(r));
  assert.ok(capturedRpcId, 'RPC id should be captured');

  const otherWindow = { name: 'attacker-frame' };

  // Forged RPC reply with matching ID from another window must be ignored
  host.dispatchRawEvent({
    source: otherWindow,
    origin: expectedOrigin,
    data: {
      type: 'reims:rpc-result',
      id: capturedRpcId,
      ok: true,
      result: { bridgeApi: 'forged', locale: 'en-US' },
    },
  });

  // Forged RPC reply from parent with wrong origin must also be ignored
  host.dispatchRawEvent({
    source: host.mockParent,
    origin: 'wails://evil.localhost',
    data: {
      type: 'reims:rpc-result',
      id: capturedRpcId,
      ok: true,
      result: { bridgeApi: 'forged-origin', locale: 'en-US' },
    },
  });

  // Forged theme.changed event from another window must be ignored
  host.dispatchRawEvent({
    source: otherWindow,
    origin: expectedOrigin,
    data: {
      type: 'reims:event',
      event: 'theme.changed',
      data: { appearance: 'dark', tokens: { '--accent': '#ff0000' } },
    },
  });
  host.dispatchRawEvent({
    source: otherWindow,
    origin: expectedOrigin,
    data: {
      type: 'reims:theme',
      appearance: 'dark',
      tokens: { '--accent': '#ff0000' },
    },
  });
  assert.equal(themeEvents.length, 0);

  // Authentic host theme event is accepted
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'theme.changed',
    data: { appearance: 'dark', tokens: { '--accent': '#0a84ff' } },
  });
  assert.equal(themeEvents.length, 1);
  assert.equal(themeEvents[0].appearance, 'dark');

  // Authentic host RPC reply resolves the pending call
  resolveRealRpc({ bridgeApi: '1.1.0', locale: 'zh-CN' });
  const result = await helloPromise;
  assert.equal(result.bridgeApi, '1.1.0');
  assert.equal(result.locale, 'zh-CN');

  host.bridge.destroy();
});

test('#16 stale apps-list and status responses do not roll back newer pin or settings writes', async () => {
  const doc = createMockDocument();
  let pinnedBundleIds = ['com.apple.Safari'];
  let prefs = { windowStyle: 'native', inputMode: 'host_ime', ctrlToCmd: true };
  let delayNextAppsList = false;
  let releaseDelayedAppsList = null;
  let delayNextStatus = false;
  let releaseDelayedStatus = null;

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') {
        const snapshot = sampleConnectedStatus({ pinnedBundleIds: pinnedBundleIds.slice(), preferences: { ...prefs } });
        if (delayNextStatus) {
          delayNextStatus = false;
          return new Promise((resolve) => {
            releaseDelayedStatus = () => resolve(snapshot);
          });
        }
        return snapshot;
      }
      if (command === 'apps-list') {
        const snapshot = {
          connected: true,
          apps: sampleApps(),
          pinnedBundleIds: pinnedBundleIds.slice(),
          customApps: [],
        };
        if (delayNextAppsList) {
          delayNextAppsList = false;
          return new Promise((resolve) => {
            releaseDelayedAppsList = () => resolve(snapshot);
          });
        }
        return snapshot;
      }
      if (command === 'windows-list') {
        return { connected: true, activePid: 2001, windows: sampleWindows(), openWindowIds: [101] };
      }
      if (command === 'apps-pin') {
        if (args.pinned && !pinnedBundleIds.includes(args.bundleId)) {
          pinnedBundleIds = [...pinnedBundleIds, args.bundleId];
        } else if (!args.pinned) {
          pinnedBundleIds = pinnedBundleIds.filter((id) => id !== args.bundleId);
        }
        return { pinnedBundleIds: pinnedBundleIds.slice() };
      }
      if (command === 'settings-update') {
        prefs = { ...prefs, ...args };
        return { preferences: { ...prefs } };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  // Start an apps-list request that captures old pinnedBundleIds and stalls
  delayNextAppsList = true;
  const staleAppsPromise = ctrl.refreshApps({ refresh: false });
  await new Promise((r) => setImmediate(r));
  assert.equal(typeof releaseDelayedAppsList, 'function');

  // While apps-list is in flight, pin Notes
  await ctrl.togglePinApp('com.apple.Notes', true);
  assert.deepEqual(ctrl.getState().pinnedBundleIds, ['com.apple.Safari', 'com.apple.Notes']);

  // Deliver the stale apps-list response -> must NOT roll back Notes pin
  releaseDelayedAppsList();
  await staleAppsPromise;
  assert.deepEqual(ctrl.getState().pinnedBundleIds, ['com.apple.Safari', 'com.apple.Notes']);

  // Start a status poll that captures old preferences and stalls
  delayNextStatus = true;
  const staleStatusPromise = ctrl.refreshStatus();
  await new Promise((r) => setImmediate(r));
  assert.equal(typeof releaseDelayedStatus, 'function');

  // Update settings to borderless while stale status is in flight
  await ctrl.updateSettings({ windowStyle: 'borderless' });
  assert.equal(ctrl.getState().preferences.windowStyle, 'borderless');

  // Deliver stale status -> must NOT roll back preferences
  releaseDelayedStatus();
  await staleStatusPromise;
  assert.equal(ctrl.getState().preferences.windowStyle, 'borderless');

  ctrl.destroy();
  host.bridge.destroy();
});

test('#17 parseArgsString and custom app validation preserve empty args and reject unclosed quotes', async () => {
  // Explicit empty string arguments are preserved
  assert.deepEqual(panel.parseArgsString('--label "" --tail ok'), ['--label', '', '--tail', 'ok']);
  assert.deepEqual(panel.parseArgsString("--label '' --tail ok"), ['--label', '', '--tail', 'ok']);
  assert.deepEqual(panel.parseArgsString('""'), ['']);
  assert.deepEqual(panel.parseArgsString('--profile "Dev Box" --empty "" --end'), [
    '--profile',
    'Dev Box',
    '--empty',
    '',
    '--end',
  ]);
  assert.deepEqual(panel.parseArgsString('   '), []);

  // Unclosed quotes throw with UNCLOSED_QUOTE code
  assert.throws(
    () => panel.parseArgsString('--label "unclosed'),
    (err) => err && err.code === 'UNCLOSED_QUOTE',
  );
  assert.throws(
    () => panel.parseArgsString("--label 'unclosed"),
    (err) => err && err.code === 'UNCLOSED_QUOTE',
  );

  // Array input in validateCustomAppInput also preserves explicit empty string
  const arrayCheck = panel.validateCustomAppInput({
    name: 'CLI Tool',
    path: '/Applications/CLI.app',
    args: ['--label', '', '--tail', 'ok'],
  });
  assert.equal(arrayCheck.ok, true);
  assert.deepEqual(arrayCheck.payload.args, ['--label', '', '--tail', 'ok']);

  // Form validation surfaces bilingual error message on unclosed quote
  const doc = createMockDocument();
  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') return sampleConnectedStatus();
      if (command === 'apps-list') return { connected: true, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected: true, activePid: 0, windows: [], openWindowIds: [] };
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  const res = await ctrl.saveCustomApp({
    name: 'BrokenArgsApp',
    bundleId: 'com.example.broken',
    path: '',
    argsText: '--title "missing end quote',
  });
  assert.equal(res, null);
  assert.equal(ctrl.getState().customForm.errorKey, 'errCustomArgsUnclosedQuote');
  assert.equal(doc.getElementById('custom-form-error').classList.contains('is-hidden'), false);
  assert.match(doc.getElementById('custom-form-error').textContent, /未闭合/);

  // Switch to en-US and verify English error message
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.match(doc.getElementById('custom-form-error').textContent, /unclosed quote/i);

  ctrl.destroy();
  host.bridge.destroy();
});

test('#2 & #7 failed closeInGuest preserves row with error banner, and launch without pop-out gives clear hint', async () => {
  const doc = createMockDocument();
  let closeMode = 'reject';
  let launchResponse = { launched: true };

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') return sampleConnectedStatus({ openWindowIds: [101] });
      if (command === 'apps-list') return { connected: true, apps: sampleApps(), pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') {
        return { connected: true, activePid: 2001, windows: sampleWindows(), openWindowIds: [101] };
      }
      if (command === 'windows-close') {
        if (closeMode === 'reject') {
          throw new Error('Accessibility permission required to close window');
        }
        return { closed: false, error: 'Window has no close button' };
      }
      if (command === 'apps-launch') {
        return launchResponse;
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();
  ctrl.setActiveTab('windows');

  // 2 normal windows rendered initially
  assert.equal(doc.getElementById('windows-list').children.length, 2);

  // Rejecting windows-close(closeInGuest: true) preserves the row and shows error banner
  const failedReject = await ctrl.closeWindow({ id: 103, pid: 2002, appName: 'Notes', title: 'Daily Notes' }, true);
  assert.equal(failedReject, null);
  assert.equal(doc.getElementById('windows-list').children.length, 2);
  assert.equal(ctrl.getState().windows.some((w) => w.id === 103), true);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.match(doc.getElementById('error-banner-text').textContent, /Accessibility permission/);

  // Explicit { closed: false } response also preserves the row and shows error banner
  closeMode = 'false';
  const failedFalse = await ctrl.closeWindow({ id: 103, pid: 2002, appName: 'Notes', title: 'Daily Notes' }, true);
  assert.equal(failedFalse, null);
  assert.equal(doc.getElementById('windows-list').children.length, 2);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.match(doc.getElementById('error-banner-text').textContent, /no close button/);

  // Launch succeeds without poppedWindowId -> clear hint to switch to Running Windows
  launchResponse = { launched: true };
  await ctrl.launchApp({ name: 'Notes', bundleId: 'com.apple.Notes' });
  assert.match(doc.getElementById('feedback-banner-text').textContent, /暂未检测到可弹出窗口/);
  assert.match(doc.getElementById('feedback-banner-text').textContent, /运行中窗口/);

  // Launch succeeds without poppedWindowId with reason -> includes reason
  launchResponse = { launched: true, reason: '等待窗口超时' };
  await ctrl.launchApp({ name: 'Notes', bundleId: 'com.apple.Notes' });
  assert.match(doc.getElementById('feedback-banner-text').textContent, /等待窗口超时/);

  // Launch succeeds with poppedWindowId -> shows popped window ID
  launchResponse = { launched: true, poppedWindowId: 309 };
  await ctrl.launchApp({ name: 'Safari', bundleId: 'com.apple.Safari' });
  assert.match(doc.getElementById('feedback-banner-text').textContent, /#309/);

  ctrl.destroy();
  host.bridge.destroy();
});

test('#1 hidden panel keeps low-frequency status keepalive when windows are popped out, and pauses when none are open', async () => {
  let statusCalls = 0;
  let openWindowIds = [101];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') {
        statusCalls += 1;
        return sampleConnectedStatus({ openWindowIds: openWindowIds.slice() });
      }
      if (command === 'apps-list') return { connected: true, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected: true, activePid: 2001, windows: sampleWindows(), openWindowIds: openWindowIds.slice() };
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({
    bridge: host.bridge,
    pollIntervalMs: 0,
    keepAliveIntervalMs: 25,
  });
  await ctrl.init();
  const initialStatusCalls = statusCalls;

  // Hide panel while window 101 is still popped out -> keepalive status calls should fire
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'view.visibilityChanged',
    data: { visible: false },
  });
  await new Promise((r) => setTimeout(r, 90));
  assert.ok(statusCalls > initialStatusCalls, `expected keepalive status calls while hidden with open windows (got ${statusCalls} vs ${initialStatusCalls})`);

  // When popped windows drop to 0, keepalive stops after next tick observes empty openWindowIds
  openWindowIds = [];
  await new Promise((r) => setTimeout(r, 60));
  const afterCloseStatusCalls = statusCalls;
  await new Promise((r) => setTimeout(r, 80));
  assert.equal(statusCalls, afterCloseStatusCalls, 'keepalive should pause once no windows are popped out');

  ctrl.destroy();
  host.bridge.destroy();
});

test('#11 independent write generations preserve out-of-order pin and custom app updates and survive newer write failures', async () => {
  const doc = createMockDocument();
  let pinnedBundleIds = [];
  let customApps = [
    { id: 'custom-1', name: 'WeChat', bundleId: 'com.tencent.xinWeChat', path: '/Applications/WeChat.app', args: [] },
    { id: 'custom-2', name: 'iTerm2', bundleId: 'com.googlecode.iterm2', path: '/Applications/iTerm.app', args: [] },
  ];
  const pendingPins = [];
  const pendingDeletes = [];
  let releaseAppsList = null;

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') {
        return sampleConnectedStatus({
          pinnedBundleIds: pinnedBundleIds.slice(),
          customApps: customApps.slice(),
        });
      }
      if (command === 'apps-list') {
        if (releaseAppsList === 'arm') {
          const snapshot = {
            connected: true,
            apps: [
              ...sampleApps(),
              { bundleId: 'com.apple.Terminal', name: 'Terminal', path: '/System/Applications/Utilities/Terminal.app', iconPngBase64: '' },
            ],
            pinnedBundleIds: ['stale-bundle-id'],
            customApps: [{ id: 'custom-from-poll', name: 'PolledApp', bundleId: 'com.example.polled', path: '', args: [] }],
          };
          return new Promise((resolve) => {
            releaseAppsList = () => resolve(snapshot);
          });
        }
        return {
          connected: true,
          apps: sampleApps(),
          pinnedBundleIds: pinnedBundleIds.slice(),
          customApps: customApps.slice(),
        };
      }
      if (command === 'windows-list') {
        return { connected: true, activePid: 2001, windows: sampleWindows(), openWindowIds: [101] };
      }
      if (command === 'apps-pin') {
        return new Promise((resolve, reject) => {
          pendingPins.push({ args, resolve, reject });
        });
      }
      if (command === 'apps-custom-delete') {
        return new Promise((resolve, reject) => {
          pendingDeletes.push({ args, resolve, reject });
        });
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  // 1. Start pin Notes, then start delete custom-1; deliver delete FIRST, then pin SECOND
  const pinPromise = ctrl.togglePinApp('com.apple.Notes', true);
  const delPromise = ctrl.deleteCustomApp('custom-1', 'WeChat');
  await new Promise((r) => setImmediate(r));
  assert.equal(pendingPins.length, 1);
  assert.equal(pendingDeletes.length, 1);

  customApps = customApps.filter((c) => c.id !== 'custom-1');
  pendingDeletes.shift().resolve({ customApps: customApps.slice() });
  await delPromise;
  assert.deepEqual(ctrl.getState().customApps.map((c) => c.id), ['custom-2']);

  pinnedBundleIds = ['com.apple.Notes'];
  pendingPins.shift().resolve({ pinnedBundleIds: pinnedBundleIds.slice() });
  await pinPromise;

  // Both fields must keep their latest successful states
  assert.deepEqual(ctrl.getState().pinnedBundleIds, ['com.apple.Notes']);
  assert.deepEqual(ctrl.getState().customApps.map((c) => c.id), ['custom-2']);

  // 2. Newer write failure on same field must not swallow an earlier successful write
  const earlierPinPromise = ctrl.togglePinApp('com.apple.Safari', true);
  const newerFailedPinPromise = ctrl.togglePinApp('com.microsoft.VSCode', true);
  await new Promise((r) => setImmediate(r));
  assert.equal(pendingPins.length, 2);

  // Newer pin fails first
  pendingPins[1].reject(new Error('temporary pin error'));
  await newerFailedPinPromise;

  // Earlier pin succeeds after newer failure -> must still apply
  pinnedBundleIds = ['com.apple.Notes', 'com.apple.Safari'];
  pendingPins[0].resolve({ pinnedBundleIds: pinnedBundleIds.slice() });
  pendingPins.length = 0;
  await earlierPinPromise;
  assert.deepEqual(ctrl.getState().pinnedBundleIds, ['com.apple.Notes', 'com.apple.Safari']);

  // 3. Field-level snapshot merge: stale pinnedBundleIds is ignored while fresh apps and customApps still merge
  releaseAppsList = 'arm';
  const appsListPromise = ctrl.refreshApps({ refresh: true });
  await new Promise((r) => setImmediate(r));
  assert.equal(typeof releaseAppsList, 'function');

  const pinDuringPoll = ctrl.togglePinApp('com.microsoft.VSCode', true);
  await new Promise((r) => setImmediate(r));
  pinnedBundleIds = ['com.apple.Notes', 'com.apple.Safari', 'com.microsoft.VSCode'];
  pendingPins.shift().resolve({ pinnedBundleIds: pinnedBundleIds.slice() });
  await pinDuringPoll;

  releaseAppsList();
  await appsListPromise;
  assert.equal(ctrl.getState().apps.some((a) => a.bundleId === 'com.apple.Terminal'), true);
  assert.deepEqual(ctrl.getState().pinnedBundleIds, ['com.apple.Notes', 'com.apple.Safari', 'com.microsoft.VSCode']);
  assert.deepEqual(ctrl.getState().customApps.map((c) => c.id), ['custom-from-poll']);

  ctrl.destroy();
  host.bridge.destroy();
});

test('#4 closeInGuest with window_still_open preserves row and shows bilingual confirmation hint', async () => {
  const doc = createMockDocument();
  let mode = 'reject';

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') return sampleConnectedStatus({ openWindowIds: [101] });
      if (command === 'apps-list') return { connected: true, apps: sampleApps(), pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') {
        return { connected: true, activePid: 2001, windows: sampleWindows(), openWindowIds: [101] };
      }
      if (command === 'windows-close') {
        if (mode === 'reject') {
          throw new Error('window_still_open: macOS window remained open after close');
        }
        return { closed: false, error: 'window_still_open' };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();
  ctrl.setActiveTab('windows');

  // Case 1: RPC error containing window_still_open in zh-CN
  const resZh = await ctrl.closeWindow({ id: 103, pid: 2002, appName: 'Notes', title: 'Daily Notes' }, true);
  assert.equal(resZh, null);
  assert.equal(ctrl.getState().windows.some((w) => w.id === 103), true);
  assert.equal(doc.getElementById('windows-list').children.length, 2);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.match(doc.getElementById('error-banner-text').textContent, /Daily Notes/);
  assert.match(doc.getElementById('error-banner-text').textContent, /等待确认|保存对话框/);

  // Case 2: { closed: false, error: 'window_still_open' } in en-US
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  mode = 'false';
  const resEn = await ctrl.closeWindow({ id: 103, pid: 2002, appName: 'Notes', title: 'Daily Notes' }, true);
  assert.equal(resEn, null);
  assert.equal(ctrl.getState().windows.some((w) => w.id === 103), true);
  assert.equal(doc.getElementById('windows-list').children.length, 2);
  assert.match(doc.getElementById('error-banner-text').textContent, /still open/i);
  assert.match(doc.getElementById('error-banner-text').textContent, /save dialog|confirmation/i);

  ctrl.destroy();
  host.bridge.destroy();
});

test('#6 launchApp with launched:true and popOutError shows clear pop-out failure hint without marking launch as failed retry', async () => {
  const doc = createMockDocument();
  let launchCount = 0;

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') return sampleConnectedStatus({ openWindowIds: [101] });
      if (command === 'apps-list') return { connected: true, apps: sampleApps(), pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') {
        return { connected: true, activePid: 2001, windows: sampleWindows(), openWindowIds: [101] };
      }
      if (command === 'apps-launch') {
        launchCount += 1;
        return { launched: true, popOutError: 'screen recording permission denied' };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  const resZh = await ctrl.launchApp({ name: 'Safari', bundleId: 'com.apple.Safari' });
  assert.deepEqual(resZh, { launched: true, popOutError: 'screen recording permission denied' });
  assert.equal(launchCount, 1);
  assert.equal(ctrl.getState().error, '');
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);
  assert.equal(doc.getElementById('feedback-banner').classList.contains('is-hidden'), false);
  assert.match(doc.getElementById('feedback-banner-text').textContent, /已启动，但弹出失败：screen recording permission denied/);

  // Retrying last action must NOT re-launch the app (launch itself succeeded)
  await ctrl.retryLastAction();
  assert.equal(launchCount, 1);

  // Verify English message as well
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  await ctrl.launchApp({ name: 'Safari', bundleId: 'com.apple.Safari' });
  assert.equal(launchCount, 2);
  assert.equal(ctrl.getState().error, '');
  assert.match(doc.getElementById('feedback-banner-text').textContent, /Launched "Safari", but pop-out failed: screen recording permission denied/);

  ctrl.destroy();
  host.bridge.destroy();
});

test('install-type auto-types into a single running authorized VM and shows bilingual success feedback', async () => {
  const doc = createMockDocument();
  const typeCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') {
        return Object.assign(sampleDisconnectedStatus(), {
          vms: [
            { vm: 'vm-rei', name: 'Rei', driverId: 'qemu', state: 'running', authorized: true },
            { vm: 'vm-27', name: 'macos-27', driverId: 'qemu', state: 'stopped', authorized: true },
          ],
        });
      }
      if (command === 'install-type') {
        typeCalls.push(args);
        return { typed: true, vm: args.vm, characters: 58 };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  const typeBtn = doc.getElementById('btn-type-install');
  assert.equal(typeBtn.disabled, false);
  assert.match(typeBtn.title, /Rei/);
  // Only 1 running VM -> selector stays hidden, auth hint hidden
  assert.equal(doc.getElementById('install-vm-picker').classList.contains('is-hidden'), true);
  assert.equal(doc.getElementById('install-vm-auth-hint').classList.contains('is-hidden'), true);
  assert.equal(ctrl.getState().selectedVm, 'vm-rei');

  // Click keyboard button -> invokes install-type with { vm: 'vm-rei' }
  typeBtn.dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(typeCalls, [{ vm: 'vm-rei' }]);
  assert.equal(doc.getElementById('feedback-banner').classList.contains('is-hidden'), false);
  assert.equal(
    doc.getElementById('feedback-banner-text').textContent,
    '已将安装命令键入到虚拟机 Rei，请在 macOS 终端按回车执行',
  );

  // Switch to en-US and invoke again -> English success message
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  await ctrl.typeInstallCommand();
  assert.match(
    doc.getElementById('feedback-banner-text').textContent,
    /Typed install command into VM Rei.*Press Return/i,
  );

  ctrl.destroy();
  host.bridge.destroy();
});

test('install-type shows target VM selector when multiple VMs are running and respects selection change', async () => {
  const doc = createMockDocument();
  const typeCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') {
        return Object.assign(sampleDisconnectedStatus(), {
          vms: [
            { vm: 'vm-alpha', name: 'macOS Sequoia', driverId: 'qemu', state: 'running', authorized: true },
            { vm: 'vm-beta', name: 'macOS Tahoe', driverId: 'qemu', state: 'running', authorized: true },
            { vm: 'vm-off', name: 'Stopped VM', driverId: 'qemu', state: 'stopped', authorized: true },
          ],
        });
      }
      if (command === 'install-type') {
        typeCalls.push(args);
        return { typed: true, vm: args.vm, characters: 58 };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  const picker = doc.getElementById('install-vm-picker');
  const selectEl = doc.getElementById('select-install-vm');
  assert.equal(picker.classList.contains('is-hidden'), false);
  assert.equal(selectEl.children.length, 2);
  assert.equal(selectEl.value, 'vm-alpha');

  // Switch target VM via selector change event
  selectEl.value = 'vm-beta';
  selectEl.dispatchEvent('change', { target: selectEl });
  assert.equal(ctrl.getState().selectedVm, 'vm-beta');

  await ctrl.typeInstallCommand();
  assert.deepEqual(typeCalls, [{ vm: 'vm-beta' }]);
  assert.match(doc.getElementById('feedback-banner-text').textContent, /macOS Tahoe/);

  ctrl.destroy();
  host.bridge.destroy();
});

test('install-type keyboard button is disabled with clear tooltip when no VM is running', async () => {
  const doc = createMockDocument();

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') {
        return Object.assign(sampleDisconnectedStatus(), {
          vms: [
            { vm: 'vm-27', name: 'macos-27', driverId: 'qemu', state: 'stopped', authorized: true },
          ],
        });
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  const typeBtn = doc.getElementById('btn-type-install');
  assert.equal(typeBtn.disabled, true);
  assert.equal(typeBtn.title, '先启动一台 macOS 虚拟机后即可自动键入');
  assert.equal(doc.getElementById('install-vm-picker').classList.contains('is-hidden'), true);

  // Switch to en-US and verify tooltip updates
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.equal(typeBtn.disabled, true);
  assert.match(typeBtn.title, /Start a macOS VM first/i);

  ctrl.destroy();
  host.bridge.destroy();
});

test('install-type shows bilingual authorization guidance when VM is unauthorized or returns vm_access_disabled', async () => {
  const doc = createMockDocument();
  let typeAttempts = 0;

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') {
        return Object.assign(sampleDisconnectedStatus(), {
          vms: [
            { vm: 'vm-rei', name: 'Rei', driverId: 'qemu', state: 'running', authorized: false },
          ],
        });
      }
      if (command === 'install-type') {
        typeAttempts += 1;
        throw new Error('vm_access_disabled: VM typing permission is not enabled');
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  // Button remains clickable so user can retry immediately after enabling, while soft hint is visible
  const typeBtn = doc.getElementById('btn-type-install');
  const authHint = doc.getElementById('install-vm-auth-hint');
  assert.equal(typeBtn.disabled, false);
  assert.equal(authHint.classList.contains('is-hidden'), false);
  assert.equal(
    authHint.textContent,
    '请在 Reims-Go 插件设置中为「Rei」开启「允许向此虚拟机自动键入命令」后重试',
  );

  // Clicking when backend returns vm_access_disabled shows clear zh-CN guidance in error banner
  await ctrl.typeInstallCommand();
  assert.equal(typeAttempts, 1);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(
    doc.getElementById('error-banner-text').textContent,
    '请在 Reims-Go 插件设置中为「Rei」开启「允许向此虚拟机自动键入命令」后重试',
  );

  // Switch to en-US and verify both inline hint and error guidance are in English
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.match(authHint.textContent, /Allow auto-typing commands into this VM.*"Rei"/i);
  await ctrl.typeInstallCommand();
  assert.equal(typeAttempts, 2);
  assert.match(doc.getElementById('error-banner-text').textContent, /Allow auto-typing commands into this VM.*"Rei"/i);

  ctrl.destroy();
  host.bridge.destroy();
});

test('winToCmd defaults to false, toggles via pref-win-to-cmd, rolls back on error, and retries', async () => {
  assert.equal(panel.DEFAULT_PREFERENCES.winToCmd, false);
  assert.equal(
    panel.normalizePreferences({ windowStyle: 'native', inputMode: 'host_ime', ctrlToCmd: true }).winToCmd,
    false,
  );
  assert.equal(panel.normalizePreferences({ winToCmd: true }).winToCmd, true);

  const doc = createMockDocument();
  let failNextUpdate = false;
  let prefs = { windowStyle: 'native', inputMode: 'host_ime', ctrlToCmd: true };
  const updateCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus({ preferences: prefs });
      if (command === 'apps-list') return { connected: true, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected: true, activePid: 0, windows: [], openWindowIds: [] };
      if (command === 'settings-update') {
        updateCalls.push(args);
        if (failNextUpdate) {
          failNextUpdate = false;
          throw new Error('failed to save winToCmd');
        }
        prefs = { ...prefs, ...args };
        return { preferences: prefs };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();
  ctrl.setActiveTab('settings');

  // Legacy preferences without winToCmd fall back to false
  const winToggle = doc.getElementById('pref-win-to-cmd');
  assert.equal(ctrl.getState().preferences.winToCmd, false);
  assert.equal(winToggle.checked, false);
  assert.equal(winToggle.disabled, false);

  // Toggle pref-win-to-cmd on -> invokes settings-update with { winToCmd: true }
  winToggle.checked = true;
  winToggle.dispatchEvent('change', { target: winToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[0], { winToCmd: true });
  assert.equal(ctrl.getState().preferences.winToCmd, true);
  assert.equal(winToggle.checked, true);
  assert.equal(winToggle.disabled, false);

  // Toggle pref-win-to-cmd off -> succeeds
  winToggle.checked = false;
  winToggle.dispatchEvent('change', { target: winToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(updateCalls[1], { winToCmd: false });
  assert.equal(ctrl.getState().preferences.winToCmd, false);
  assert.equal(winToggle.checked, false);

  // Toggle pref-win-to-cmd on when backend errors -> rolls back to false and shows error
  failNextUpdate = true;
  winToggle.checked = true;
  winToggle.dispatchEvent('change', { target: winToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[2], { winToCmd: true });
  assert.equal(ctrl.getState().preferences.winToCmd, false);
  assert.equal(winToggle.checked, false);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('error-banner-text').textContent, 'failed to save winToCmd');

  // Retry succeeds and persists winToCmd: true
  await ctrl.retryLastAction();
  assert.deepEqual(updateCalls[3], { winToCmd: true });
  assert.equal(ctrl.getState().preferences.winToCmd, true);
  assert.equal(winToggle.checked, true);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);

  ctrl.destroy();
  host.bridge.destroy();
});

test('Stage Manager banner displays when enabled, dismisses, resets after turning off, and switches zh-CN/en-US', async () => {
  const doc = createMockDocument();
  let stageManagerEnabled = false;
  let connected = true;

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN', dir: 'ltr' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') {
        if (!connected) return sampleDisconnectedStatus();
        return sampleConnectedStatus({
          agent: {
            agentVersion: '0.1.0',
            hostName: 'Reims-Mac',
            macOSVersion: '15.4',
            arch: 'x86_64',
            stageManagerEnabled,
            permissions: {
              screenRecording: true,
              accessibility: true,
            },
          },
        });
      }
      if (command === 'apps-list') return { connected, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected, activePid: 0, windows: [], openWindowIds: [] };
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  const banner = doc.getElementById('stage-manager-banner');
  const titleEl = doc.getElementById('stage-manager-title');
  const descEl = doc.getElementById('stage-manager-desc');
  const dismissBtn = doc.getElementById('btn-dismiss-stage-manager');
  const settingsTitleEl = doc.getElementById('settings-stage-manager-title');
  const settingsDescEl = doc.getElementById('settings-stage-manager-desc');

  // Hidden when stageManagerEnabled is false
  assert.equal(banner.classList.contains('is-hidden'), true);
  assert.equal(settingsTitleEl.textContent, '多窗口与 macOS 台前调度说明');
  assert.match(settingsDescEl.textContent, /台前调度/);

  // Enable Stage Manager -> banner becomes visible with zh-CN copy
  stageManagerEnabled = true;
  await ctrl.refreshAll({ silent: true, refreshGuest: false });
  assert.equal(banner.classList.contains('is-hidden'), false);
  assert.equal(titleEl.textContent, '检测到 macOS 已开启「台前调度」（Stage Manager）');
  assert.match(descEl.textContent, /桌面与程序坞/);
  assert.match(descEl.textContent, /防缩小保护/);

  // Switch locale to en-US -> banner and settings tip switch to English copy
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.equal(banner.classList.contains('is-hidden'), false);
  assert.equal(titleEl.textContent, 'macOS Stage Manager is enabled');
  assert.match(descEl.textContent, /Desktop & Dock/);
  assert.match(descEl.textContent, /shrink protection is active/);
  assert.equal(settingsTitleEl.textContent, 'Multi-window & macOS Stage Manager');
  assert.match(settingsDescEl.textContent, /Control Center/);

  // Switch back to zh-CN
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'zh-CN', dir: 'ltr' },
  });
  assert.equal(titleEl.textContent, '检测到 macOS 已开启「台前调度」（Stage Manager）');

  // Click dismiss button -> hides banner while stageManagerEnabled stays true
  dismissBtn.dispatchEvent('click');
  assert.equal(ctrl.getState().stageManagerDismissed, true);
  assert.equal(banner.classList.contains('is-hidden'), true);

  // Subsequent status refresh with stageManagerEnabled still true keeps it dismissed
  await ctrl.refreshAll({ silent: true, refreshGuest: false });
  assert.equal(banner.classList.contains('is-hidden'), true);

  // Turning Stage Manager off hides banner and resets dismissed flag
  stageManagerEnabled = false;
  await ctrl.refreshAll({ silent: true, refreshGuest: false });
  assert.equal(ctrl.getState().stageManagerDismissed, false);
  assert.equal(banner.classList.contains('is-hidden'), true);

  // Turning Stage Manager back on shows banner again
  stageManagerEnabled = true;
  await ctrl.refreshAll({ silent: true, refreshGuest: false });
  assert.equal(banner.classList.contains('is-hidden'), false);

  // Disconnecting hides banner and resets dismissed state
  connected = false;
  await ctrl.refreshAll({ silent: true, refreshGuest: false });
  assert.equal(banner.classList.contains('is-hidden'), true);

  ctrl.destroy();
  host.bridge.destroy();
});

test('upscaling, auto-hide and desktop shortcuts default to off and update via switches', async () => {
  assert.equal(panel.DEFAULT_PREFERENCES.allowUpscaling, false);
  assert.equal(panel.normalizePreferences({}).allowUpscaling, false);
  assert.equal(panel.DEFAULT_PREFERENCES.autoHideVMWindow, false);
  assert.equal(panel.DEFAULT_PREFERENCES.desktopShortcutsEnabled, false);

  const legacy = panel.normalizePreferences({
    windowStyle: 'native',
    inputMode: 'host_ime',
    ctrlToCmd: true,
  });
  assert.equal(legacy.autoHideVMWindow, false);
  assert.equal(legacy.desktopShortcutsEnabled, false);

  const normalized = panel.normalizePreferences({
    autoHideVMWindow: true,
    desktopShortcutsEnabled: true,
  });
  assert.equal(normalized.autoHideVMWindow, true);
  assert.equal(normalized.desktopShortcutsEnabled, true);

  const doc = createMockDocument();
  let failNextUpdate = false;
  let prefs = { windowStyle: 'native', inputMode: 'host_ime', ctrlToCmd: true };
  const updateCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus({ preferences: prefs });
      if (command === 'apps-list') return { connected: true, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected: true, activePid: 0, windows: [], openWindowIds: [] };
      if (command === 'settings-update') {
        updateCalls.push(args);
        if (failNextUpdate) {
          failNextUpdate = false;
          throw new Error('failed to save advanced prefs');
        }
        prefs = { ...prefs, ...args };
        return { preferences: prefs };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();
  ctrl.setActiveTab('settings');

  const autoHideToggle = doc.getElementById('pref-auto-hide-vm');
  const shortcutsToggle = doc.getElementById('pref-desktop-shortcuts');
  assert.equal(ctrl.getState().preferences.autoHideVMWindow, false);
  assert.equal(ctrl.getState().preferences.desktopShortcutsEnabled, false);
  assert.equal(autoHideToggle.checked, false);
  assert.equal(shortcutsToggle.checked, false);

  // Toggle autoHideVMWindow on -> succeeds
  autoHideToggle.checked = true;
  autoHideToggle.dispatchEvent('change', { target: autoHideToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(updateCalls[0], { autoHideVMWindow: true });
  assert.equal(ctrl.getState().preferences.autoHideVMWindow, true);
  assert.equal(autoHideToggle.checked, true);

  // Toggle desktopShortcutsEnabled on -> succeeds
  shortcutsToggle.checked = true;
  shortcutsToggle.dispatchEvent('change', { target: shortcutsToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(updateCalls[1], { desktopShortcutsEnabled: true });
  assert.equal(ctrl.getState().preferences.desktopShortcutsEnabled, true);
  assert.equal(shortcutsToggle.checked, true);

  // Toggle autoHideVMWindow off when backend errors -> rolls back to true
  failNextUpdate = true;
  autoHideToggle.checked = false;
  autoHideToggle.dispatchEvent('change', { target: autoHideToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(updateCalls[2], { autoHideVMWindow: false });
  assert.equal(ctrl.getState().preferences.autoHideVMWindow, true);
  assert.equal(autoHideToggle.checked, true);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('error-banner-text').textContent, 'failed to save advanced prefs');

  // Retry succeeds and persists autoHideVMWindow: false
  await ctrl.retryLastAction();
  assert.deepEqual(updateCalls[3], { autoHideVMWindow: false });
  assert.equal(ctrl.getState().preferences.autoHideVMWindow, false);
  assert.equal(autoHideToggle.checked, false);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);

  // Toggle desktopShortcutsEnabled off when backend errors -> rolls back to true
  failNextUpdate = true;
  shortcutsToggle.checked = false;
  shortcutsToggle.dispatchEvent('change', { target: shortcutsToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(updateCalls[4], { desktopShortcutsEnabled: false });
  assert.equal(ctrl.getState().preferences.desktopShortcutsEnabled, true);
  assert.equal(shortcutsToggle.checked, true);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);

  const upscaleToggle = doc.getElementById('pref-allow-upscaling');
  assert.equal(upscaleToggle.checked, false);
  for (const allowUpscaling of [true, false]) {
    upscaleToggle.checked = allowUpscaling;
    upscaleToggle.dispatchEvent('change', { target: upscaleToggle });
    await new Promise((r) => setImmediate(r));
    assert.deepEqual(updateCalls.at(-1), { allowUpscaling });
    assert.equal(ctrl.getState().preferences.allowUpscaling, allowUpscaling);
    assert.equal(upscaleToggle.checked, allowUpscaling);
  }

  ctrl.destroy();
  host.bridge.destroy();
});

test('app cards hide desktop shortcut button by default and invoke apps-shortcut when enabled', async () => {
  const doc = createMockDocument();
  let prefs = {
    windowStyle: 'native',
    inputMode: 'host_ime',
    ctrlToCmd: true,
    winToCmd: false,
    autoHideVMWindow: false,
    desktopShortcutsEnabled: false,
  };
  const shortcutCalls = [];
  let failShortcut = false;

  const customApps = [
    {
      id: 'custom-1',
      name: 'WeChat',
      bundleId: 'com.tencent.xinWeChat',
      path: '/Applications/WeChat.app',
      args: ['--profile', 'work'],
    },
  ];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN', dir: 'ltr' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus({ preferences: prefs, customApps });
      if (command === 'apps-list') {
        return { connected: true, apps: sampleApps(), pinnedBundleIds: ['com.apple.Safari'], customApps };
      }
      if (command === 'windows-list') {
        return { connected: true, activePid: 2001, windows: sampleWindows(), openWindowIds: [101] };
      }
      if (command === 'settings-update') {
        prefs = { ...prefs, ...args };
        return { preferences: prefs };
      }
      if (command === 'apps-shortcut') {
        shortcutCalls.push(args);
        if (failShortcut) {
          failShortcut = false;
          throw new Error('desktop path not writable');
        }
        return { created: true, path: 'C:\\Users\\Rei\\Desktop\\WeChat (macOS).lnk' };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  const findShortcutButtons = () => [
    ...doc.getElementById('apps-pinned-list').querySelectorAll('[data-action]'),
    ...doc.getElementById('apps-all-list').querySelectorAll('[data-action]'),
  ].filter((btn) => btn.dataset.action === 'create-shortcut');

  // Default desktopShortcutsEnabled: false -> no shortcut buttons rendered
  assert.equal(findShortcutButtons().length, 0);

  // Enable desktopShortcutsEnabled -> shortcut button appears on every app card
  await ctrl.updateSettings({ desktopShortcutsEnabled: true });
  let shortcutBtns = findShortcutButtons();
  assert.equal(shortcutBtns.length, 4);
  assert.equal(shortcutBtns[0].textContent, '桌面快捷方式');
  assert.equal(shortcutBtns[0].disabled, false);

  // Click first card (custom WeChat) shortcut button -> calls apps-shortcut with full payload
  shortcutBtns[0].dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(shortcutCalls.length, 1);
  assert.deepEqual(shortcutCalls[0], {
    name: 'WeChat',
    bundleId: 'com.tencent.xinWeChat',
    path: '/Applications/WeChat.app',
    args: ['--profile', 'work'],
  });
  assert.equal(doc.getElementById('feedback-banner').classList.contains('is-hidden'), false);
  assert.match(
    doc.getElementById('feedback-banner-text').textContent,
    /WeChat.*C:\\Users\\Rei\\Desktop\\WeChat \(macOS\)\.lnk/,
  );

  // Switch locale to en-US -> button label and success feedback update to English
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  shortcutBtns = findShortcutButtons();
  assert.equal(shortcutBtns[0].textContent, 'Shortcut');

  shortcutBtns[1].dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(shortcutCalls.length, 2);
  assert.deepEqual(shortcutCalls[1], {
    name: 'Safari',
    bundleId: 'com.apple.Safari',
    path: '/Applications/Safari.app',
    args: [],
  });
  assert.match(
    doc.getElementById('feedback-banner-text').textContent,
    /Created desktop shortcut for "Safari": C:\\Users\\Rei\\Desktop\\WeChat \(macOS\)\.lnk/,
  );

  // Failure shows error banner and allows retry
  failShortcut = true;
  shortcutBtns = findShortcutButtons();
  shortcutBtns[0].dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('error-banner-text').textContent, 'desktop path not writable');

  await ctrl.retryLastAction();
  assert.equal(shortcutCalls.length, 4);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);

  // Disable desktopShortcutsEnabled -> shortcut buttons disappear again
  await ctrl.updateSettings({ desktopShortcutsEnabled: false });
  assert.equal(findShortcutButtons().length, 0);

  ctrl.destroy();
  host.bridge.destroy();
});

test('fileDropEnabled defaults to false, toggles via pref-file-drop, rolls back on error, and retries', async () => {
  assert.equal(panel.DEFAULT_PREFERENCES.fileDropEnabled, false);
  assert.equal(
    panel.normalizePreferences({ windowStyle: 'native', inputMode: 'host_ime', ctrlToCmd: true }).fileDropEnabled,
    false,
  );
  assert.equal(panel.normalizePreferences({ fileDropEnabled: true }).fileDropEnabled, true);

  const doc = createMockDocument();
  let failNextUpdate = false;
  let prefs = { windowStyle: 'native', inputMode: 'host_ime', ctrlToCmd: true };
  const updateCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus({ preferences: prefs });
      if (command === 'apps-list') return { connected: true, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected: true, activePid: 0, windows: [], openWindowIds: [] };
      if (command === 'settings-update') {
        updateCalls.push(args);
        if (failNextUpdate) {
          failNextUpdate = false;
          throw new Error('failed to save fileDropEnabled');
        }
        prefs = { ...prefs, ...args };
        return { preferences: prefs };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();
  ctrl.setActiveTab('settings');

  const fileDropToggle = doc.getElementById('pref-file-drop');
  assert.equal(ctrl.getState().preferences.fileDropEnabled, false);
  assert.equal(fileDropToggle.checked, false);
  assert.equal(fileDropToggle.disabled, false);

  // Toggle on -> invokes settings-update with { fileDropEnabled: true }
  fileDropToggle.checked = true;
  fileDropToggle.dispatchEvent('change', { target: fileDropToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[0], { fileDropEnabled: true });
  assert.equal(ctrl.getState().preferences.fileDropEnabled, true);
  assert.equal(fileDropToggle.checked, true);

  // Toggle off when backend fails -> rolls back to true and shows error banner
  failNextUpdate = true;
  fileDropToggle.checked = false;
  fileDropToggle.dispatchEvent('change', { target: fileDropToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[1], { fileDropEnabled: false });
  assert.equal(ctrl.getState().preferences.fileDropEnabled, true);
  assert.equal(fileDropToggle.checked, true);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('error-banner-text').textContent, 'failed to save fileDropEnabled');

  // Retry succeeds and persists fileDropEnabled: false
  await ctrl.retryLastAction();
  assert.deepEqual(updateCalls[2], { fileDropEnabled: false });
  assert.equal(ctrl.getState().preferences.fileDropEnabled, false);
  assert.equal(fileDropToggle.checked, false);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);

  ctrl.destroy();
  host.bridge.destroy();
});

test('windows tab loads menu-bar-list on demand, expands dropdown, and triggers menu-bar-press', async () => {
  const doc = createMockDocument();
  const menuListCalls = [];
  const menuPressCalls = [];
  let activePid = 2001;
  let failNextPress = false;

  const safariMenus = [
    {
      title: '文件',
      enabled: true,
      separator: false,
      shortcut: '',
      path: ['文件'],
      children: [
        { title: '新建窗口', enabled: true, separator: false, shortcut: '⌘N', path: ['文件', '新建窗口'], children: [] },
        { title: '', enabled: false, separator: true, shortcut: '', path: [], children: [] },
        { title: '不可用操作', enabled: false, separator: false, shortcut: '⌘⇧K', path: ['文件', '不可用操作'], children: [] },
        {
          title: '导出',
          enabled: true,
          separator: false,
          shortcut: '',
          path: ['文件', '导出'],
          children: [
            { title: '导出为 PDF', enabled: true, separator: false, shortcut: '', path: ['文件', '导出', '导出为 PDF'], children: [] },
          ],
        },
      ],
    },
    {
      title: '编辑',
      enabled: true,
      separator: false,
      shortcut: '',
      path: ['编辑'],
      children: [
        { title: '偏好设置…', enabled: true, separator: false, shortcut: '⌘,', path: ['编辑', '偏好设置…'], children: [] },
      ],
    },
  ];

  const notesMenus = [
    {
      title: '备忘录',
      enabled: true,
      separator: false,
      shortcut: '',
      path: ['备忘录'],
      children: [
        { title: '新建备忘录', enabled: true, separator: false, shortcut: '⌘N', path: ['备忘录', '新建备忘录'], children: [] },
      ],
    },
  ];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN', dir: 'ltr' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus({ openWindowIds: [101] });
      if (command === 'apps-list') return { connected: true, apps: sampleApps(), pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') {
        return { connected: true, activePid, windows: sampleWindows(), openWindowIds: [101] };
      }
      if (command === 'menu-bar-list') {
        menuListCalls.push(args);
        const resolvedPid = args.pid || activePid;
        if (resolvedPid === 2002) {
          return { connected: true, pid: 2002, appName: 'Notes', menus: notesMenus };
        }
        return { connected: true, pid: 2001, appName: 'Safari', menus: safariMenus };
      }
      if (command === 'menu-bar-press') {
        menuPressCalls.push(args);
        if (failNextPress) {
          failNextPress = false;
          throw new Error('AXMenuItem press failed');
        }
        return { pressed: true };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  // Not called on initial load while on Apps tab
  assert.equal(menuListCalls.length, 0);

  // Switch to Windows tab -> automatically fetches menu-bar-list
  ctrl.setActiveTab('windows');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(menuListCalls, [{ pid: 2001 }]);
  assert.equal(doc.getElementById('menu-bar-card').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('menu-bar-app-name').textContent, '顶部菜单栏 · Safari');

  const topTriggers = doc.getElementById('menu-bar-items').children;
  assert.equal(topTriggers.length, 2);
  assert.equal(topTriggers[0].textContent, '文件');
  assert.equal(topTriggers[1].textContent, '编辑');
  assert.equal(doc.getElementById('menu-bar-dropdown').classList.contains('is-hidden'), true);

  // Click "文件" -> expands dropdown with items, separator, disabled item, and submenu
  topTriggers[0].dispatchEvent('click');
  const dropdown = doc.getElementById('menu-bar-dropdown');
  assert.equal(dropdown.classList.contains('is-hidden'), false);
  assert.equal(dropdown.children.length, 5);
  assert.equal(dropdown.children[0].children[0].textContent, '新建窗口');
  assert.equal(dropdown.children[0].children[1].textContent, '⌘N');
  assert.equal(dropdown.children[0].disabled, false);
  assert.equal(dropdown.children[1].getAttribute('role'), 'separator');
  assert.equal(dropdown.children[2].disabled, true);
  assert.equal(dropdown.children[3].textContent, '导出');
  assert.equal(dropdown.children[4].children[0].textContent, '导出为 PDF');
  assert.equal(dropdown.children[4].classList.contains('coh-menubar-item-sub'), true);

  // Click "新建窗口" -> invokes menu-bar-press with pid & path, collapses dropdown, shows feedback
  dropdown.children[0].dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(menuPressCalls[0], { pid: 2001, path: ['文件', '新建窗口'] });
  assert.equal(doc.getElementById('menu-bar-dropdown').classList.contains('is-hidden'), true);
  assert.equal(doc.getElementById('feedback-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('feedback-banner-text').textContent, '已执行菜单项「新建窗口」。');

  // Switch locale to en-US and click nested submenu item
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.equal(doc.getElementById('menu-bar-app-name').textContent, 'Menu Bar · Safari');

  doc.getElementById('menu-bar-items').children[0].dispatchEvent('click');
  doc.getElementById('menu-bar-dropdown').children[4].dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(menuPressCalls[1], { pid: 2001, path: ['文件', '导出', '导出为 PDF'] });
  assert.equal(doc.getElementById('feedback-banner-text').textContent, 'Triggered menu item "导出为 PDF".');

  // Failed menu-bar-press shows error banner and supports retry
  failNextPress = true;
  doc.getElementById('menu-bar-items').children[1].dispatchEvent('click');
  doc.getElementById('menu-bar-dropdown').children[0].dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(menuPressCalls[2], { pid: 2001, path: ['编辑', '偏好设置…'] });
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('error-banner-text').textContent, 'AXMenuItem press failed');

  await ctrl.retryLastAction();
  assert.deepEqual(menuPressCalls[3], { pid: 2001, path: ['编辑', '偏好设置…'] });
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);

  // Active app changes on windows-list refresh -> automatically reloads menu bar for new pid
  activePid = 2002;
  await ctrl.refreshWindows({ refresh: true });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(menuListCalls[1], { pid: 2002 });
  assert.equal(doc.getElementById('menu-bar-app-name').textContent, 'Menu Bar · Notes');
  assert.equal(doc.getElementById('menu-bar-items').children[0].textContent, '备忘录');

  // Manual refresh button invokes menu-bar-list
  doc.getElementById('btn-refresh-menu-bar').dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(menuListCalls.length, 3);
  assert.deepEqual(menuListCalls[2], { pid: 2002 });

  ctrl.destroy();
  host.bridge.destroy();
});

test('isVersionOlder compares dotted numeric versions safely', () => {
  assert.equal(panel.isVersionOlder('0.1.13', '0.1.15'), true);
  assert.equal(panel.isVersionOlder('0.1.9', '0.1.15'), true);
  assert.equal(panel.isVersionOlder('v0.1.13', 'v0.1.15'), true);
  assert.equal(panel.isVersionOlder('0.1', '0.1.1'), true);
  assert.equal(panel.isVersionOlder('0.1.15', '0.1.15'), false);
  assert.equal(panel.isVersionOlder('0.1.16', '0.1.15'), false);
  assert.equal(panel.isVersionOlder('0.2.0', '0.1.99'), false);
  assert.equal(panel.isVersionOlder('0.1.0', '0.1'), false);
  assert.equal(panel.isVersionOlder('', '0.1.15'), false);
  assert.equal(panel.isVersionOlder('0.1.13', ''), false);
  assert.equal(panel.isVersionOlder(null, '0.1.15'), false);
  assert.equal(panel.isVersionOlder('0.1.x', '0.1.15'), false);
  assert.equal(panel.isVersionOlder('dev', '0.1.15'), false);
});

test('agent-update-banner displays when agent is older, triggers install-type/copy, dismisses, and hides when up to date', async () => {
  const doc = createMockDocument();
  const typeCalls = [];
  const copiedTexts = [];
  let connected = true;
  let agentVersion = '0.1.13';
  let expectedAgentVersion = '0.1.15';
  let vms = [
    { vm: 'vm-macos-1', name: 'macOS Sequoia', driverId: 'qemu', state: 'running', authorized: true },
  ];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN', dir: 'ltr' }),
    'events.subscribe': () => ({ ok: true }),
    'ui.copy': ({ text }) => {
      copiedTexts.push(text);
      return { ok: true };
    },
    'command.invoke': ({ command, args }) => {
      if (command === 'status') {
        if (!connected) {
          return Object.assign(sampleDisconnectedStatus(), { expectedAgentVersion, vms });
        }
        return sampleConnectedStatus({
          expectedAgentVersion,
          vms,
          agent: {
            agentVersion,
            hostName: 'Reims-Mac',
            macOSVersion: '15.4',
            arch: 'x86_64',
            permissions: { screenRecording: true, accessibility: true },
          },
        });
      }
      if (command === 'apps-list') return { connected, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected, activePid: 0, windows: [], openWindowIds: [] };
      if (command === 'install-type') {
        typeCalls.push(args);
        return { vm: args.vm, typed: true };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  const banner = doc.getElementById('agent-update-banner');
  const titleEl = doc.getElementById('agent-update-title');
  const descEl = doc.getElementById('agent-update-desc');
  const upgradeBtn = doc.getElementById('btn-upgrade-agent');
  const copyBtn = doc.getElementById('btn-copy-upgrade-cmd');
  const dismissBtn = doc.getElementById('btn-dismiss-agent-update');

  // Shown when agentVersion (0.1.13) < expectedAgentVersion (0.1.15)
  assert.equal(banner.classList.contains('is-hidden'), false);
  assert.equal(titleEl.textContent, 'macOS 助手可升级');
  assert.match(descEl.textContent, /v0\.1\.13/);
  assert.match(descEl.textContent, /v0\.1\.15/);
  assert.equal(upgradeBtn.disabled, false);
  assert.equal(upgradeBtn.textContent, '一键在虚拟机升级');
  assert.equal(copyBtn.disabled, false);
  assert.equal(dismissBtn.textContent, '稍后');

  // Switch to en-US -> bilingual strings update
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.equal(titleEl.textContent, 'macOS Agent Update Available');
  assert.match(descEl.textContent, /VM agent is v0\.1\.13, while this plugin ships v0\.1\.15/);
  assert.equal(upgradeBtn.textContent, 'Upgrade in VM');
  assert.equal(copyBtn.textContent, 'Copy Command');
  assert.equal(dismissBtn.textContent, 'Later');

  // Click one-click upgrade -> invokes install-type for selected running VM
  upgradeBtn.dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(typeCalls, [{ vm: 'vm-macos-1' }]);
  assert.equal(doc.getElementById('feedback-banner').classList.contains('is-hidden'), false);

  // Click copy upgrade command -> invokes ui.copy
  copyBtn.dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(copiedTexts.length, 1);
  assert.match(copiedTexts[0], /install\.sh/);

  // Click "Later" -> hides banner and stays hidden across status refresh with same expectedAgentVersion
  dismissBtn.dispatchEvent('click');
  assert.equal(banner.classList.contains('is-hidden'), true);
  assert.equal(ctrl.getState().dismissedAgentUpdateVersion, '0.1.15');
  await ctrl.refreshAll({ silent: true });
  assert.equal(banner.classList.contains('is-hidden'), true);

  // Newer expectedAgentVersion (0.1.16) resets dismissal and shows banner again
  expectedAgentVersion = '0.1.16';
  await ctrl.refreshAll({ silent: true });
  assert.equal(banner.classList.contains('is-hidden'), false);
  assert.equal(ctrl.getState().dismissedAgentUpdateVersion, '');
  assert.match(descEl.textContent, /v0\.1\.16/);

  // No running VM disables upgrade button with clear tooltip
  vms = [];
  await ctrl.refreshAll({ silent: true });
  assert.equal(upgradeBtn.disabled, true);
  assert.match(upgradeBtn.title, /Start a macOS VM first/);

  // Version matches (0.1.16 === 0.1.16) -> banner hides
  agentVersion = '0.1.16';
  await ctrl.refreshAll({ silent: true });
  assert.equal(banner.classList.contains('is-hidden'), true);

  // Disconnected -> banner stays hidden
  agentVersion = '0.1.13';
  connected = false;
  await ctrl.refreshAll({ silent: true });
  assert.equal(banner.classList.contains('is-hidden'), true);

  ctrl.destroy();
  host.bridge.destroy();
});

test('drop-notice-banner shows skipped/failed notices, dismisses per ts, reappears on new ts, and settings tips support zh-CN/en-US', async () => {
  const doc = createMockDocument();
  let lastDropNotice = {
    code: 'drop_skipped',
    message: '已跳过不支持的文件夹',
    skippedCount: 2,
    ts: 1700000001000,
  };

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN', dir: 'ltr' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command }) => {
      if (command === 'status') {
        return sampleConnectedStatus({ lastDropNotice });
      }
      if (command === 'apps-list') return { connected: true, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected: true, activePid: 0, windows: [], openWindowIds: [] };
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  const dropBanner = doc.getElementById('drop-notice-banner');
  const dropTitle = doc.getElementById('drop-notice-title');
  const dropDesc = doc.getElementById('drop-notice-desc');
  const dropDismiss = doc.getElementById('btn-dismiss-drop-notice');

  // Visible with warn styling for drop_skipped
  assert.equal(dropBanner.classList.contains('is-hidden'), false);
  assert.equal(dropBanner.classList.contains('coh-notice-warn'), true);
  assert.equal(dropBanner.classList.contains('coh-notice-error'), false);
  assert.equal(dropTitle.textContent, '文件拖放提示');
  assert.equal(dropDesc.textContent, '已跳过不支持的文件夹（已跳过 2 项）');

  // Dismiss hides banner and stays hidden for same ts
  dropDismiss.dispatchEvent('click');
  assert.equal(dropBanner.classList.contains('is-hidden'), true);
  assert.equal(ctrl.getState().dismissedDropNoticeTs, 1700000001000);
  await ctrl.refreshAll({ silent: true });
  assert.equal(dropBanner.classList.contains('is-hidden'), true);

  // Newer ts with drop_failed re-displays banner with error styling
  lastDropNotice = {
    code: 'drop_failed',
    message: '文件超过 32 MiB 上限',
    ts: 1700000002000,
  };
  await ctrl.refreshAll({ silent: true });
  assert.equal(dropBanner.classList.contains('is-hidden'), false);
  assert.equal(dropBanner.classList.contains('coh-notice-error'), true);
  assert.equal(dropBanner.classList.contains('coh-notice-warn'), false);
  assert.equal(dropTitle.textContent, '文件拖放失败');
  assert.equal(dropDesc.textContent, '文件超过 32 MiB 上限');

  // Check updated file drop description and 3 usage tips in zh-CN
  assert.match(doc.getElementById('pref-file-drop-desc').textContent, /单批最多 10 个.*32 MiB.*暂不支持文件夹.*7 天.*500 MiB/);
  assert.equal(doc.getElementById('settings-tip-resize-label').textContent, '窗口缩放建议');
  assert.match(doc.getElementById('settings-tip-resize-desc').textContent, /Windows 最大化\/最小化/);
  assert.equal(doc.getElementById('settings-tip-ime-label').textContent, '中文输入法');
  assert.match(doc.getElementById('settings-tip-ime-desc').textContent, /host_ime/);
  assert.equal(doc.getElementById('settings-tip-win-label').textContent, 'Win → Cmd');
  assert.match(doc.getElementById('settings-tip-win-desc').textContent, /Win\+L/);

  // Switch to en-US and verify bilingual drop notice + file drop description + tips
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.equal(dropTitle.textContent, 'File Drop Failed');
  assert.match(doc.getElementById('pref-file-drop-desc').textContent, /up to 10 files, 32 MiB each; folders not supported; temporary files over 7 days or 500 MiB are auto-cleaned/);
  assert.equal(doc.getElementById('settings-tip-resize-label').textContent, 'Window Resize');
  assert.equal(doc.getElementById('settings-tip-ime-label').textContent, 'Chinese / CJK IME');
  assert.match(doc.getElementById('settings-tip-win-desc').textContent, /Win\+L/);

  ctrl.destroy();
  host.bridge.destroy();
});

test('trayIconEnabled defaults to false, handles legacy preferences, toggles via settings-update, rolls back on error, and renders zh-CN/en-US copy', async () => {
  assert.equal(panel.DEFAULT_PREFERENCES.trayIconEnabled, false);
  assert.equal(panel.normalizePreferences({}).trayIconEnabled, false);
  assert.equal(panel.normalizePreferences({ windowStyle: 'native', ctrlToCmd: true }).trayIconEnabled, false);
  assert.equal(panel.normalizePreferences({ trayIconEnabled: true }).trayIconEnabled, true);
  assert.equal(panel.normalizePreferences({ trayIconEnabled: 1 }).trayIconEnabled, true);
  assert.equal(panel.normalizePreferences({ trayIconEnabled: 0 }).trayIconEnabled, false);

  const doc = createMockDocument();
  let prefs = {
    windowStyle: 'native',
    inputMode: 'host_ime',
    ctrlToCmd: true,
    // Legacy config without trayIconEnabled field
  };
  let failNextUpdate = false;
  const updateCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN', dir: 'ltr' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus({ preferences: prefs });
      if (command === 'apps-list') return { connected: true, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected: true, activePid: 0, windows: [], openWindowIds: [] };
      if (command === 'settings-update') {
        updateCalls.push(args);
        if (failNextUpdate) {
          failNextUpdate = false;
          throw new Error('failed to save trayIconEnabled');
        }
        prefs = { ...prefs, ...args };
        return { preferences: prefs };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();
  ctrl.setActiveTab('settings');

  const trayIconToggle = doc.getElementById('pref-tray-icon');
  assert.equal(ctrl.getState().preferences.trayIconEnabled, false);
  assert.equal(trayIconToggle.checked, false);
  assert.equal(trayIconToggle.disabled, false);

  // Verify zh-CN copy for tray icon setting and quick retract tip
  assert.equal(doc.getElementById('pref-tray-icon-label').textContent, 'Windows 系统托盘快捷入口');
  assert.equal(
    doc.getElementById('pref-tray-icon-desc').textContent,
    '在任务栏右下角显示托盘图标，可随时弹出后台 macOS 窗口、启动应用、显隐虚拟机主窗或一键收回全部融合窗口，并可在托盘内快捷切换常用开关。',
  );
  assert.equal(doc.getElementById('settings-tip-retract-label').textContent, '快捷收回');
  assert.equal(
    doc.getElementById('settings-tip-retract-desc').textContent,
    '在 Windows 任务栏右键任意融合窗口（或按 Alt+Space）可直接选择「收回此窗口到虚拟机」或「收回全部融合窗口」，无需切回插件面板。',
  );

  // Toggle on -> invokes settings-update with { trayIconEnabled: true }
  trayIconToggle.checked = true;
  trayIconToggle.dispatchEvent('change', { target: trayIconToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[0], { trayIconEnabled: true });
  assert.equal(ctrl.getState().preferences.trayIconEnabled, true);
  assert.equal(trayIconToggle.checked, true);

  // Toggle off when backend fails -> rolls back to true and shows error banner
  failNextUpdate = true;
  trayIconToggle.checked = false;
  trayIconToggle.dispatchEvent('change', { target: trayIconToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[1], { trayIconEnabled: false });
  assert.equal(ctrl.getState().preferences.trayIconEnabled, true);
  assert.equal(trayIconToggle.checked, true);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('error-banner-text').textContent, 'failed to save trayIconEnabled');

  // Retry succeeds and persists trayIconEnabled: false
  await ctrl.retryLastAction();
  assert.deepEqual(updateCalls[2], { trayIconEnabled: false });
  assert.equal(ctrl.getState().preferences.trayIconEnabled, false);
  assert.equal(trayIconToggle.checked, false);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);

  // Switch to en-US and verify bilingual copy
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.equal(doc.getElementById('pref-tray-icon-label').textContent, 'Windows System Tray Menu');
  assert.equal(
    doc.getElementById('pref-tray-icon-desc').textContent,
    'Show a Windows tray icon to pop out background macOS windows, launch apps, toggle the VM window, retract all Coherence windows, and toggle common preferences from the tray.',
  );
  assert.equal(doc.getElementById('settings-tip-retract-label').textContent, 'Quick Retract');
  assert.equal(
    doc.getElementById('settings-tip-retract-desc').textContent,
    'Right-click any Coherence window on the Windows taskbar (or press Alt+Space) to retract it or retract all windows without returning to this panel.',
  );

  ctrl.destroy();
  host.bridge.destroy();
});

test('autoPopOutNewWindows and rememberWindowLayout default to false, handle legacy preferences, toggle via settings-update, roll back/retry on error, and render zh-CN/en-US copy', async () => {
  assert.equal(panel.DEFAULT_PREFERENCES.autoPopOutNewWindows, false);
  assert.equal(panel.DEFAULT_PREFERENCES.rememberWindowLayout, false);

  assert.equal(panel.normalizePreferences({}).autoPopOutNewWindows, false);
  assert.equal(panel.normalizePreferences({}).rememberWindowLayout, false);
  assert.equal(panel.normalizePreferences({ windowStyle: 'native', ctrlToCmd: true }).autoPopOutNewWindows, false);
  assert.equal(panel.normalizePreferences({ windowStyle: 'native', ctrlToCmd: true }).rememberWindowLayout, false);
  assert.equal(panel.normalizePreferences({ autoPopOutNewWindows: true }).autoPopOutNewWindows, true);
  assert.equal(panel.normalizePreferences({ autoPopOutNewWindows: 1 }).autoPopOutNewWindows, true);
  assert.equal(panel.normalizePreferences({ autoPopOutNewWindows: 0 }).autoPopOutNewWindows, false);
  assert.equal(panel.normalizePreferences({ rememberWindowLayout: true }).rememberWindowLayout, true);
  assert.equal(panel.normalizePreferences({ rememberWindowLayout: 1 }).rememberWindowLayout, true);
  assert.equal(panel.normalizePreferences({ rememberWindowLayout: 0 }).rememberWindowLayout, false);

  const doc = createMockDocument();
  let prefs = {
    windowStyle: 'native',
    inputMode: 'host_ime',
    ctrlToCmd: true,
    // Legacy config without autoPopOutNewWindows or rememberWindowLayout
  };
  let failNextError = '';
  const updateCalls = [];

  const host = createMockHost({
    hello: () => ({ bridgeApi: '1.1.0', locale: 'zh-CN', dir: 'ltr' }),
    'events.subscribe': () => ({ ok: true }),
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus({ preferences: prefs });
      if (command === 'apps-list') return { connected: true, apps: [], pinnedBundleIds: [], customApps: [] };
      if (command === 'windows-list') return { connected: true, activePid: 0, windows: [], openWindowIds: [] };
      if (command === 'settings-update') {
        updateCalls.push(args);
        if (failNextError) {
          const msg = failNextError;
          failNextError = '';
          throw new Error(msg);
        }
        prefs = { ...prefs, ...args };
        return { preferences: prefs };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();
  ctrl.setActiveTab('settings');

  const autoPopOutToggle = doc.getElementById('pref-auto-popout-new');
  const rememberLayoutToggle = doc.getElementById('pref-remember-layout');

  assert.equal(ctrl.getState().preferences.autoPopOutNewWindows, false);
  assert.equal(ctrl.getState().preferences.rememberWindowLayout, false);
  assert.equal(autoPopOutToggle.checked, false);
  assert.equal(autoPopOutToggle.disabled, false);
  assert.equal(rememberLayoutToggle.checked, false);
  assert.equal(rememberLayoutToggle.disabled, false);

  // Verify zh-CN copy
  assert.equal(doc.getElementById('pref-auto-popout-new-label').textContent, '新窗口自动弹出（全自动融合）');
  assert.equal(
    doc.getElementById('pref-auto-popout-new-desc').textContent,
    '当 macOS 中新打开应用窗口（如微信里点开浏览器）时自动弹出到 Windows 桌面。',
  );
  assert.equal(doc.getElementById('pref-remember-layout-label').textContent, '记住窗口位置与重连自动恢复');
  assert.equal(
    doc.getElementById('pref-remember-layout-desc').textContent,
    '记住各应用在 Windows 桌面上的位置，重启虚拟机或重连助手后自动恢复上次打开的融合窗口。',
  );

  // Toggle autoPopOutNewWindows on -> settings-update
  autoPopOutToggle.checked = true;
  autoPopOutToggle.dispatchEvent('change', { target: autoPopOutToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[0], { autoPopOutNewWindows: true });
  assert.equal(ctrl.getState().preferences.autoPopOutNewWindows, true);
  assert.equal(autoPopOutToggle.checked, true);

  // Toggle autoPopOutNewWindows off with backend failure -> rolls back & shows error banner
  failNextError = 'failed to save autoPopOutNewWindows';
  autoPopOutToggle.checked = false;
  autoPopOutToggle.dispatchEvent('change', { target: autoPopOutToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[1], { autoPopOutNewWindows: false });
  assert.equal(ctrl.getState().preferences.autoPopOutNewWindows, true);
  assert.equal(autoPopOutToggle.checked, true);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('error-banner-text').textContent, 'failed to save autoPopOutNewWindows');

  // Retry succeeds and persists autoPopOutNewWindows: false
  await ctrl.retryLastAction();
  assert.deepEqual(updateCalls[2], { autoPopOutNewWindows: false });
  assert.equal(ctrl.getState().preferences.autoPopOutNewWindows, false);
  assert.equal(autoPopOutToggle.checked, false);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);

  // Toggle rememberWindowLayout on -> settings-update
  rememberLayoutToggle.checked = true;
  rememberLayoutToggle.dispatchEvent('change', { target: rememberLayoutToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[3], { rememberWindowLayout: true });
  assert.equal(ctrl.getState().preferences.rememberWindowLayout, true);
  assert.equal(rememberLayoutToggle.checked, true);

  // Toggle rememberWindowLayout off with backend failure -> rolls back & shows error banner
  failNextError = 'failed to save rememberWindowLayout';
  rememberLayoutToggle.checked = false;
  rememberLayoutToggle.dispatchEvent('change', { target: rememberLayoutToggle });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(updateCalls[4], { rememberWindowLayout: false });
  assert.equal(ctrl.getState().preferences.rememberWindowLayout, true);
  assert.equal(rememberLayoutToggle.checked, true);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), false);
  assert.equal(doc.getElementById('error-banner-text').textContent, 'failed to save rememberWindowLayout');

  // Retry succeeds and persists rememberWindowLayout: false
  await ctrl.retryLastAction();
  assert.deepEqual(updateCalls[5], { rememberWindowLayout: false });
  assert.equal(ctrl.getState().preferences.rememberWindowLayout, false);
  assert.equal(rememberLayoutToggle.checked, false);
  assert.equal(doc.getElementById('error-banner').classList.contains('is-hidden'), true);

  // Switch to en-US and verify bilingual copy
  host.dispatchFromHost({
    type: 'reims:event',
    event: 'locale.changed',
    data: { locale: 'en-US', dir: 'ltr' },
  });
  assert.equal(doc.getElementById('pref-auto-popout-new-label').textContent, 'Auto-Pop Out New macOS Windows');
  assert.equal(
    doc.getElementById('pref-auto-popout-new-desc').textContent,
    'Automatically pop out newly opened macOS app windows onto the Windows desktop.',
  );
  assert.equal(doc.getElementById('pref-remember-layout-label').textContent, 'Remember Window Layout & Auto-Restore');
  assert.equal(
    doc.getElementById('pref-remember-layout-desc').textContent,
    "Save each app's Windows position and restore previously open Coherence windows after reconnecting.",
  );

  ctrl.destroy();
  host.bridge.destroy();
});

test('custom app saves via button click and Enter on input without sandbox-blocked form submit', async () => {
  const doc = createMockDocument();
  const savedPayloads = [];
  const host = createMockHost({
    'command.invoke': ({ command, args }) => {
      if (command === 'status') return sampleConnectedStatus();
      if (command === 'apps-list') return { apps: sampleApps() };
      if (command === 'windows-list') return { windows: [] };
      if (command === 'apps-custom-save') {
        savedPayloads.push(args);
        return { customApps: [{ id: 'c-' + savedPayloads.length, ...args }] };
      }
      throw new Error(`Unexpected command ${command}`);
    },
  });

  const ctrl = panel.createPanelController({ bridge: host.bridge, doc, pollIntervalMs: 0 });
  await ctrl.init();

  doc.getElementById('btn-toggle-custom-form').dispatchEvent('click');
  const nameInput = doc.getElementById('input-custom-name');
  const pathInput = doc.getElementById('input-custom-path');
  nameInput.value = 'iTerm';
  nameInput.dispatchEvent('input', { target: nameInput });
  pathInput.value = '/Applications/iTerm.app';
  pathInput.dispatchEvent('input', { target: pathInput });

  // Direct button click saves without form submit
  doc.getElementById('btn-save-custom-app').dispatchEvent('click');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(savedPayloads.length, 1);
  assert.equal(savedPayloads[0].name, 'iTerm');
  assert.equal(savedPayloads[0].path, '/Applications/iTerm.app');

  // Reopen form: IME composing Enter and button Enter must not save; input Enter saves
  doc.getElementById('btn-toggle-custom-form').dispatchEvent('click');
  nameInput.value = 'Ghostty';
  nameInput.dispatchEvent('input', { target: nameInput });
  pathInput.value = '/Applications/Ghostty.app';
  pathInput.dispatchEvent('input', { target: pathInput });

  const formEl = doc.getElementById('custom-app-form');
  formEl.dispatchEvent('keydown', { key: 'Enter', isComposing: true, target: nameInput });
  formEl.dispatchEvent('keydown', { key: 'Enter', isComposing: false, target: doc.getElementById('btn-cancel-custom-app') });
  await new Promise((r) => setImmediate(r));
  assert.equal(savedPayloads.length, 1);

  let prevented = false;
  formEl.dispatchEvent('keydown', {
    key: 'Enter',
    isComposing: false,
    target: pathInput,
    preventDefault: () => { prevented = true; },
  });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(prevented, true);
  assert.equal(savedPayloads.length, 2);
  assert.equal(savedPayloads[1].name, 'Ghostty');

  ctrl.destroy();
  host.bridge.destroy();
});
