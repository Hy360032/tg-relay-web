'use strict';
(() => {
  const page = el('admin'), form = el('admin-form'), fields = el('admin-fields');
  const username = el('admin-username'), current = el('admin-current-password');
  const next = el('admin-new-password'), confirm = el('admin-confirm-password');
  const error = el('admin-error'), status = el('admin-status'), retry = el('admin-retry');
  const save = el('admin-save'), logout = el('admin-logout');
  let loaded = false, loading = false, saving = false;

  function sync() {
    fields.disabled = save.disabled = !loaded || saving || signingOut;
    retry.disabled = loading || signingOut;
    logout.disabled = saving || signingOut;
    save.querySelector('span').textContent = saving ? '正在保存…' : '保存修改';
    logout.textContent = signingOut ? '正在退出…' : '退出登录';
    form.setAttribute('aria-busy', String(loading || saving));
    if (!page.hidden) controls();
  }

  function clearPasswords() {
    current.value = next.value = confirm.value = '';
  }

  function clearError() {
    error.textContent = '';
    for (const field of [username, current, next, confirm]) field.removeAttribute('aria-invalid');
  }

  function showError(message, field) {
    error.textContent = message;
    if (field) {
      field.setAttribute('aria-invalid', 'true');
      field.focus();
    }
  }

  async function load() {
    if (page.hidden || loading || saving || signingOut) return;
    loaded = false;
    loading = true;
    retry.hidden = true;
    clearError();
    clearPasswords();
    status.textContent = '正在读取登录账号…';
    sync();
    try {
      const account = await api('admin');
      if (!page.hidden) {
        username.value = account.username;
        loaded = true;
      }
    } catch (err) {
      if (!page.hidden) {
        showError(err.message);
        retry.hidden = false;
      }
    } finally {
      loading = false;
      status.textContent = '';
      sync();
    }
  }

  form.addEventListener('input', clearError);
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (save.disabled) return;
    clearError();
    const name = username.value.trim();
    if (!name) return showError('请输入用户名。', username);
    if (!current.value) return showError('请输入当前密码。', current);
    if (next.value && [...next.value].length < 12) {
      return showError('新密码至少需要 12 个字符。', next);
    }
    if (next.value !== confirm.value) return showError('两次输入的新密码不一致。', confirm);

    const payload = {username: name, current_password: current.value, new_password: next.value};
    clearPasswords();
    saving = true;
    sync();
    try {
      const result = await api('admin', payload);
      if (!page.hidden) {
        username.value = result.username ?? name;
        loaded = true;
      }
      notify('登录凭据已更新。');
    } catch (err) {
      if (!page.hidden) showError(err.message);
    } finally {
      saving = false;
      sync();
      if (!loaded) load();
    }
  });

  logout.addEventListener('click', async () => {
    if (saving || signingOut) return;
    clearPasswords();
    signingOut = true;
    sync();
    try {
      await api('logout', {});
      form.reset();
      history.replaceState(null, '', '/');
      location.reload();
    } catch (err) {
      signingOut = false;
      sync();
      notify(err.message);
    }
  });

  function reset() {
    form.reset();
    loaded = false;
    retry.hidden = true;
    clearError();
    status.textContent = '';
    sync();
  }

  retry.addEventListener('click', load);
  el('refresh').addEventListener('click', load);
  window.addEventListener('hashchange', () => { if (page.hidden) reset(); else load(); });
  window.addEventListener('pagehide', reset);
  window.addEventListener('pageshow', event => { if (event.persisted) load(); });
  load();
})();
