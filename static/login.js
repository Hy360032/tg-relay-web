'use strict';
(() => {
  const form = document.getElementById('login-form');
  const username = document.getElementById('login-username');
  const password = document.getElementById('login-password');
  const error = document.getElementById('login-error');
  const status = document.getElementById('login-status');
  const submit = form.querySelector('button[type="submit"]');
  const remember = document.getElementById('login-remember');
  const fields = [username, password];
  let pending = false;
  const STORAGE_KEY = 'yundi.login.remember';

  function loadRemembered() {
    try {
      const saved = JSON.parse(localStorage.getItem(STORAGE_KEY) || 'null');
      if (saved && typeof saved.username === 'string' && typeof saved.password === 'string') {
        username.value = saved.username;
        password.value = saved.password;
        remember.checked = true;
      }
    } catch {}
  }

  function saveRemembered(name, secret) {
    try { localStorage.setItem(STORAGE_KEY, JSON.stringify({username: name, password: secret})); } catch {}
  }

  function clearRemembered() {
    try { localStorage.removeItem(STORAGE_KEY); } catch {}
  }

  function showError(message, field) {
    error.textContent = message;
    if (field) {
      field.setAttribute('aria-invalid', 'true');
      field.focus();
    }
  }

  function clearError() {
    error.textContent = '';
    for (const field of fields) field.removeAttribute('aria-invalid');
  }

  function setPending(value) {
    pending = value;
    submit.disabled = value;
    form.setAttribute('aria-busy', String(value));
    for (const field of fields) field.readOnly = value;
    submit.textContent = value ? '正在登录…' : '登录';
    status.textContent = value ? '正在登录，请稍候。' : '';
  }

  const url = new URL(location.href);
  if (url.searchParams.get('session') === 'expired') {
    showError('登录已过期，请重新登录。');
  }
  loadRemembered();
  remember.addEventListener('change', () => { if (!remember.checked) clearRemembered(); });

  form.addEventListener('input', clearError);
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (pending) return;
    clearError();
    const name = username.value.trim();
    const secret = password.value;
    if (!name) return showError('请输入用户名。', username);
    if (!secret) return showError('请输入密码。', password);

    password.value = '';
    setPending(true);
    let message;
    let invalidPassword = false;
    try {
      const response = await fetch('/api/login', {
        method: 'POST',
        headers: {'Content-Type': 'application/json', 'X-Relay': '1'},
        body: JSON.stringify({username: name, password: secret}),
        cache: 'no-store',
        redirect: 'error',
      });
      if (response.ok) {
        if (remember.checked) saveRemembered(name, secret);
        else clearRemembered();
        form.reset();
        const current = new URL(location.href);
        if (current.searchParams.get('session') === 'expired') {
          current.searchParams.delete('session');
          history.replaceState(history.state, '', current);
        }
        location.reload();
        return;
      }
      const result = await response.json().catch(() => null);
      invalidPassword = response.status === 401;
      const detail = result?.detail;
      if (typeof detail === 'string' && detail && !detail.includes(secret)) {
        message = detail;
      } else if (invalidPassword) {
        message = '用户名或密码不正确，请重试。';
      } else if (response.status === 429) {
        message = '登录尝试过于频繁，请稍后再试。';
      } else {
        message = '登录失败，请检查输入后重试。';
      }
    } catch {
      message = '暂时无法连接云递，请检查网络后重试。';
    }
    setPending(false);
    showError(message, invalidPassword ? password : undefined);
  });

  window.addEventListener('pagehide', () => form.reset());
  window.addEventListener('pageshow', event => {
    if (event.persisted) setPending(false);
  });
  setPending(false);
})();
