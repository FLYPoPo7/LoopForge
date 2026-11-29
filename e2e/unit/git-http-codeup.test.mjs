import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import test from 'node:test';

const require = createRequire(new URL('../../chatbot/package.json', import.meta.url));
const { JSDOM } = require('jsdom');
const source = readFileSync(new URL('../../web/app/git-http-credentials.js', import.meta.url), 'utf8');
const workbench = readFileSync(new URL('../../web/app/workbench.js', import.meta.url), 'utf8');
const menuSource = workbench.slice(workbench.indexOf('const GIT_ADD_OPTIONS='), workbench.indexOf('function credentialOptionHTML('));
const fieldSource = workbench.slice(workbench.indexOf('function credentialFieldHTML('), workbench.indexOf('function credentialOAuthHTML('));

async function harness(instances = [], options = {}) {
  const dom = new JSDOM('<!doctype html><body></body>', { runScripts: 'outside-only', url: 'https://loopforge.example.invalid' });
  const w = dom.window;
  const calls = [];
  let credentials = [];
  Object.assign(w, {
    state: { currentUser: { id: 7 } },
    $: selector => w.document.querySelector(selector),
    escapeHTML: value => String(value).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('"', '&quot;'),
    credentialGlyph: () => '', lfT: zh => zh,
    credentialUser: () => ({ id: 7 }), storeCredentialUser() {}, renderCredentialGitGroup() {}, notifyCredentialsChanged() {}, hydrateCredentialIcons() {},
    LoopForgeGitHTTPSHost: raw => raw.replace(/^https:\/\//, '').replace(/\/$/, ''),
    api: async (path, options = {}) => {
      calls.push({ path, ...options });
      if (path === '/api/git-https-hosts') return instances;
      if (path === '/api/git-http-hosts') return [];
      if (path.endsWith('/verify')) return { valid: true, login: 'api-user' };
      if (options.method === 'PUT') {
        const { token, ...input } = JSON.parse(options.body);
        credentials = [{ ...input, id: 'codeup-credential' }];
      }
      return credentials;
    },
  });
  w.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  w.HTMLDialogElement.prototype.close = function () { this.open = false; this.dispatchEvent(new w.Event('close')); };
  w.eval(menuSource + ';globalThis.gitAddOptions=GIT_ADD_OPTIONS;');
  assert.ok(w.gitAddOptions.some(option => option.id === 'codeup' && option.name === 'Codeup（云效）'));
  w.eval(fieldSource + '\n' + source);
  const settle = async () => { await new Promise(resolve => setImmediate(resolve)); };
  w.openGitHTTPCredentials({ add: true, ...options });
  await settle();
  return { w, calls, settle, close: () => dom.window.close() };
}

test('Codeup form requires clone account, saves, reloads and preserves blank edit token', async () => {
  const h = await harness();
  try {
    const { w } = h;
    let dialog = w.document.querySelector('dialog');
    let form = dialog.querySelector('form');
    const field = name => form.elements.namedItem(name);
    field('host').value = 'codeup.aliyun.com';
    field('host').dispatchEvent(new w.Event('change'));
    assert.equal(field('platform').value, 'codeup');
    assert.equal(field('username').required, true);
    assert.equal(field('username').placeholder, 'Codeup HTTPS 克隆账号');
    field('name').value = 'Personal Codeup';
    field('token').value = 'fake-ui-token';
    assert.equal(form.checkValidity(), false);
    field('username').value = 'clone-account';
    assert.equal(form.checkValidity(), true);
    await form.onsubmit({ preventDefault() {} });
    const saved = JSON.parse(h.calls.find(call => call.method === 'PUT').body);
    assert.deepEqual(saved, { host: 'codeup.aliyun.com', platform: 'codeup', name: 'Personal Codeup', username: 'clone-account', token: 'fake-ui-token' });
    assert.match(dialog.textContent, /校验 API 身份/);
    dialog.querySelector('[data-http-cred-verify]').click();
    await h.settle();
    assert.match(dialog.querySelector('[role="status"]').textContent, /^API 身份有效，账号 api-user$/);
    dialog.close();
    w.openGitHTTPCredentials({ id: 'codeup-credential' });
    await h.settle();
    dialog = w.document.querySelector('dialog');
    form = dialog.querySelector('form');
    assert.equal(field('platform').value, 'codeup');
    assert.equal(field('username').value, 'clone-account');
    assert.equal(field('token').value, '');
    assert.equal(field('token').required, false);
    field('name').value = 'Renamed';
    await form.onsubmit({ preventDefault() {} });
    const edited = JSON.parse(h.calls.filter(call => call.method === 'PUT').at(-1).body);
    assert.equal(edited.id, 'codeup-credential');
    assert.equal(edited.token, '');
    assert.equal(edited.username, 'clone-account');
  } finally { h.close(); }
});

test('Codeup trusted instance still exposes and submits the required clone account', async () => {
  const h = await harness([{ host: 'codeup.example.org', platform: 'codeup' }]);
  try {
    const { w } = h;
    const form = w.document.querySelector('dialog form');
    const field = name => form.elements.namedItem(name);
    field('instance').value = 'codeup.example.org';
    field('instance').dispatchEvent(new w.Event('change'));
    assert.equal(field('platform').closest('.credential-field').hidden, true);
    assert.equal(field('username').closest('.credential-field').hidden, false);
    assert.equal(field('username').required, true);
    field('username').value = 'instance-clone';
    field('token').value = 'fake-instance-token';
    await form.onsubmit({ preventDefault() {} });
    const saved = JSON.parse(h.calls.find(call => call.method === 'PUT').body);
    assert.equal(saved.platform, 'codeup');
    assert.equal(saved.username, 'instance-clone');
  } finally { h.close(); }
});


test('official platforms resolve blank hosts before saving, including the credential name', async () => {
  for (const [platform, expectedHost] of [['github', 'github.com'], ['gitlab', 'gitlab.com'], ['codeup', 'codeup.aliyun.com']]) {
    const h = await harness([], platform === 'github' ? {} : { platform });
    try {
      const form = h.w.document.querySelector('dialog form');
      assert.equal(form.elements.host.value, '');
      assert.equal(form.elements.host.required, false);
      form.elements.token.value = 'fake-default-host-token';
      if (platform === 'codeup') form.elements.username.value = 'clone-account';
      assert.equal(form.checkValidity(), true);
      await form.onsubmit({ preventDefault() {} });
      const saved = JSON.parse(h.calls.find(call => call.method === 'PUT').body);
      assert.equal(saved.host, expectedHost);
      assert.equal(saved.name, expectedHost);
      assert.equal(saved.platform, platform);
    } finally { h.close(); }
  }
});

test('other Git and the explicit Enterprise entry require and preserve a custom host', async () => {
  for (const options of [{ platform: 'other' }, { platform: 'github' }]) {
    const h = await harness([], options);
    try {
      const form = h.w.document.querySelector('dialog form');
      form.elements.token.value = 'fake-custom-host-token';
      assert.equal(form.elements.host.required, true);
      assert.equal(form.checkValidity(), false);
      form.elements.host.value = 'git.example.org:8443';
      assert.equal(form.checkValidity(), true);
      await form.onsubmit({ preventDefault() {} });
      const saved = JSON.parse(h.calls.find(call => call.method === 'PUT').body);
      assert.equal(saved.host, 'git.example.org:8443');
      assert.equal(saved.platform, options.platform);
    } finally { h.close(); }
  }
});

test('Codeup default remains available alongside trusted instances', async () => {
  const h = await harness([{ host: 'codeup.example.org', platform: 'codeup' }], { platform: 'codeup' });
  try {
    const form = h.w.document.querySelector('dialog form');
    assert.equal(form.elements.instance.value, '@manual');
    assert.equal(form.elements.host.closest('.credential-field').hidden, false);
    assert.equal(form.elements.host.required, false);
    form.elements.host.value = 'custom.example.org:8443';
    form.elements.platform.value = 'gitlab';
    form.elements.platform.dispatchEvent(new h.w.Event('change'));
    assert.equal(form.elements.host.value, 'custom.example.org:8443');
    form.elements.instance.value = 'codeup.example.org';
    form.elements.instance.dispatchEvent(new h.w.Event('change'));
    form.elements.username.value = 'instance-clone';
    form.elements.token.value = 'fake-selected-host-token';
    await form.onsubmit({ preventDefault() {} });
    const saved = JSON.parse(h.calls.find(call => call.method === 'PUT').body);
    assert.equal(saved.host, 'codeup.example.org');
    assert.equal(saved.platform, 'codeup');
  } finally { h.close(); }
});
