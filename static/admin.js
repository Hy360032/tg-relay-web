'use strict';
(() => {
  const dialog = el('admin-dialog'), form = el('admin-form'), fields = el('admin-fields');
  const username = el('admin-username'), current = el('admin-current-password');
  const next = el('admin-new-password'), confirm = el('admin-confirm-password');
  const error = el('admin-error'), status = el('admin-status'), retry = el('admin-retry');
  const save = el('admin-save'), logout = el('admin-logout');
  let loaded = false, loading = false, saving = false, loggingOut = false;

  function sync() {
    fields.disabled = !loaded || loading || saving || loggingOut;
    save.disabled = !loaded || loading || saving || loggingOut;
    retry.disabled = loading || loggingOut;
    logout.disabled = saving || loggingOut;
    save.textContent = saving ? '保存中…' : '保存账号';
    form.setAttribute('aria-busy', String(loading || saving));
  }
  function clearPasswords() { current.value = next.value = confirm.value = ''; }
  function clearError() {
    error.hidden = true;
    error.textContent = '';
    for (const field of [username, current, next, confirm]) field.removeAttribute('aria-invalid');
  }
  function showError(message, field) {
    error.hidden = false;
    error.textContent = message;
    if (field) { field.setAttribute('aria-invalid', 'true'); field.focus(); }
  }
  async function load() {
    if (!dialog.open || loading || saving || loggingOut) return;
    loaded = false; loading = true; retry.hidden = true;
    clearError(); clearPasswords(); status.textContent = '正在读取账号…'; sync();
    try {
      const result = await api('admin');
      if (dialog.open) { username.value = result.username; loaded = true; }
    } catch (problem) {
      if (dialog.open) { showError(problem.message); retry.hidden = false; }
    } finally {
      loading = false; status.textContent = ''; sync();
    }
  }
  el('admin-edit').onclick = () => { dialog.showModal(); load(); };
  dialog.addEventListener('relay:dialog-open', load);
  document.addEventListener('relay:refresh-settings', () => {
    if (dialog.open) load();
  });
  retry.onclick = load;
  form.addEventListener('input', clearError);
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (!loaded || saving || loggingOut) return;
    clearError();
    const name = username.value.trim();
    if (!name) return showError('请输入用户名。', username);
    if (!current.value) return showError('请输入当前密码。', current);
    if (next.value !== confirm.value) return showError('两次输入的新密码不一致。', confirm);
    const payload = {username:name,current_password:current.value,new_password:next.value};
    clearPasswords(); saving = true; sync();
    try {
      const result = await api('admin', payload);
      if (dialog.open) { username.value = result.username || name; loaded = true; }
      notify('管理员账号已更新。');
    } catch (problem) {
      if (dialog.open) showError(problem.message);
    } finally {
      saving = false; sync();
      if (!loaded && dialog.open) load();
    }
  });
  dialog.addEventListener('toggle', () => {
    if (dialog.open) load();
  });
  dialog.addEventListener('close', () => {
    form.reset(); clearPasswords(); clearError();
    loaded = false; loading = false; status.textContent = ''; sync();
  });
  logout.onclick = async () => {
    if (saving || loggingOut) return;
    clearPasswords();
    loggingOut = signingOut = true; sync();
    try {
      await api('logout', {});
      form.reset(); history.replaceState(null, '', '/'); location.reload();
    } catch (problem) {
      loggingOut = signingOut = false; sync(); notify(problem.message);
    }
  };
  window.addEventListener('pagehide', () => { form.reset(); clearPasswords(); });
  load();
})();
