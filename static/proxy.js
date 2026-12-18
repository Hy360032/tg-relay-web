'use strict';
(() => {
  const dialog = el('proxyDialog'), form = el('proxy-form'), modes = el('proxy-modes');
  const title = el('proxy-title'), current = el('proxy-current'), storage = el('proxy-storage-note');
  const url = el('proxy-url'), urlField = url.closest('.proxy-address-field'), error = el('proxy-error');
  const save = el('proxy-save'), retry = el('proxy-retry');
  const probe = el('proxy-probe'), probeStatus = el('proxy-probe-status');
  const allButtons = [...dialog.querySelectorAll('button')];
  const labels = {default:'部署默认', custom:'自定义代理', direct:'直连'};
  const notes = {
    default:'使用部署时配置的代理。部署未配置代理时，直接连接。',
    custom:'使用下方地址，覆盖部署时配置的代理。',
    direct:'不使用代理，即使部署时已配置。',
  };
  let snapshot, loading = false, saving = false, loadId = 0, probing = false, probeId = 0;

  function clearProbe() {
    ++probeId;
    probing = false;
    probeStatus.textContent = '';
    probeStatus.removeAttribute('data-tone');
  }

  function probeMessage(data) {
    if (!data?.ok) return data?.message || '检测失败，请检查代理地址、端口、认证或网络';
    const ms = Number.isInteger(data.latency_ms) && data.latency_ms >= 0 ? data.latency_ms : null;
    return ms === null ? '连接正常' : `连接正常 · ${ms} ms`;
  }

  function addressOf(data) {
    // Never render user information or a URL path in the endpoint preview.
    const address = data?.address;
    return typeof address === 'string' && /^(?:http|socks5):\/\/(?:\[[^\[\]@/?#\\\s]+\]|[^:\[\]@/?#\\\s]+):\d+$/.test(address) ? address : '';
  }

  function modeLabel(data) {
    if (!Object.hasOwn(labels, data?.mode)) return '读取失败';
    return labels[data.mode] + (data.valid ? '' : ' · 配置无效');
  }

  function renderRow(data) {
    const address = addressOf(data), cell = el('proxy-address');
    cell.textContent = address || '—';
    cell.title = address;
    paintState(el('proxy-state'), modeLabel(data), !data ? 'error' : data.valid ? 'neutral' : 'warning');
  }

  function clearAddress() { url.value = ''; }

  function report(message = '', invalid = false) {
    error.textContent = message;
    error.hidden = !message;
    if (invalid) {
      url.setAttribute('aria-invalid', 'true');
      url.setAttribute('aria-describedby', 'proxy-url-hint proxy-error');
    } else {
      url.removeAttribute('aria-invalid');
      url.setAttribute('aria-describedby', 'proxy-url-hint');
    }
  }

  function sync() {
    const mode = form.elements.mode.value;
    const editable = !!snapshot && !loading && !saving;
    modes.disabled = save.disabled = !editable;
    retry.disabled = loading || saving;
    probe.disabled = !editable || mode !== 'custom' || probing;
    probe.textContent = probing ? '检测中…' : '检测延迟';
    for (const button of allButtons) button.disabled = loading || saving || probing;
    for (const input of modes.querySelectorAll('input')) input.disabled = loading || saving || probing;
    urlField.hidden = mode !== 'custom';
    url.disabled = !editable || urlField.hidden;
    url.required = !urlField.hidden;
    if (urlField.hidden) clearAddress();
    const note = el('proxy-mode-note');
    note.textContent = notes[mode] || '';
    note.hidden = !note.textContent;
    save.textContent = saving ? '保存中…' : '保存代理';
    form.setAttribute('aria-busy', String(loading || saving));
  }

  async function load() {
    if (!dialog.open || saving) return;
    const id = ++loadId;
    if (document.activeElement === retry) title.focus({preventScroll:true});
    snapshot = null;
    loading = true;
    clearProbe();
    form.reset();
    clearAddress();
    report();
    retry.hidden = storage.hidden = true;
    current.textContent = '正在读取代理设置…';
    sync();
    try {
      const data = await api('proxy');
      if (id !== loadId || !dialog.open) return;
      if (!Object.hasOwn(labels, data?.mode)) throw new Error('无法读取代理设置，请重新读取。');
      snapshot = data;
      form.elements.mode.value = data.mode;
      current.textContent = `当前设置：${[modeLabel(data), addressOf(data)].filter(Boolean).join(' · ')}`;
      storage.textContent = data.persistent
        ? '保存后会尝试重新连接 Telegram。代理设置将加密保存。'
        : '保存后会尝试重新连接 Telegram。代理设置仅在本次运行期间有效。';
      storage.hidden = false;
      renderRow(data);
    } catch (problem) {
      if (id !== loadId || !dialog.open) return;
      current.textContent = '';
      report(problem.message);
      retry.hidden = false;
    } finally {
      if (id === loadId && dialog.open) {
        loading = false;
        sync();
        if (document.activeElement === title) (modes.querySelector(':checked') || retry).focus({preventScroll:true});
      }
    }
  }

  function validAddress(value) {
    const authority = /^(?:http|socks5):\/\/([^/?#\\\s]+)\/?$/i.exec(value)?.[1];
    if (!authority) return false;
    // URL.port normalizes away an explicitly entered HTTP :80.
    const endpoint = authority.slice(authority.lastIndexOf('@') + 1);
    const port = Number(/^(?:\[[^\[\]@]+\]|[^:\[\]@]+):(\d+)$/.exec(endpoint)?.[1]);
    if (!(port > 0 && port <= 65535)) return false;
    try { return !!new URL(value).hostname; }
    catch { return false; }
  }

  dialog.addEventListener('relay:dialog-open', load);
  retry.onclick = load;
  modes.addEventListener('change', () => { clearProbe(); report(); sync(); });
  url.addEventListener('input', () => { clearProbe(); report(); });
  probe.onclick = async () => {
    if (!snapshot || loading || saving || probing || !dialog.open) return;
    const value = url.value.trim();
    if (!validAddress(value)) {
      report(value ? '请输入有效的 HTTP 或 SOCKS5 代理地址，并指定端口（1–65535）。' : '请输入完整的代理地址。', true);
      url.focus();
      return;
    }
    report();
    const ticket = ++probeId;
    probing = true;
    probeStatus.textContent = '正在检测到 Telegram 的延迟…';
    probeStatus.setAttribute('data-tone', 'neutral');
    sync();
    try {
      const data = await api('proxy-probe', {url:value});
      if (ticket !== probeId || !dialog.open) return;
      probeStatus.textContent = probeMessage(data);
      probeStatus.setAttribute('data-tone', data.ok ? 'success' : 'error');
    } catch (problem) {
      if (ticket === probeId && dialog.open) {
        probeStatus.textContent = problem.message;
        probeStatus.setAttribute('data-tone', 'error');
      }
    } finally {
      if (ticket === probeId && dialog.open) {
        probing = false;
        sync();
      }
    }
  };
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (!snapshot || loading || saving || probing) return;
    const mode = form.elements.mode.value;
    if (!Object.hasOwn(labels, mode)) return;
    const payload = {mode};
    report();
    if (mode === 'custom') {
      const value = url.value.trim();
      clearAddress();
      if (!validAddress(value)) {
        report(value ? '请输入有效的 HTTP 或 SOCKS5 代理地址，并指定端口（1–65535）。' : '请输入完整的代理地址。', true);
        url.focus();
        return;
      }
      payload.url = value;
    }
    saving = true;
    sync();
    try {
      const data = await api('proxy', payload);
      if (state) state.proxy = data;
      renderRow(data);
      dialog.close('saved');
      notify(data.message || '代理设置已保存。');
      void refresh();
    } catch (problem) {
      report(problem.message);
    } finally {
      saving = false;
      sync();
      if (dialog.open && !error.hidden) (mode === 'custom' ? url : save).focus();
    }
  });

  dialog.addEventListener('cancel', event => {
    if (saving || probing) event.preventDefault();
    else clearAddress();
  });
  dialog.addEventListener('close', () => {
    if (dialog.open) return;
    ++loadId;
    snapshot = null;
    loading = false;
    clearProbe();
    form.reset();
    clearAddress();
    report();
    sync();
  });
  document.addEventListener('relay:beforeNavigate', event => {
    if (!dialog.open || event.defaultPrevented) return;
    if (saving || probing) event.preventDefault();
    else { clearAddress(); dialog.close(); }
  });
  window.addEventListener('pagehide', clearAddress);
  document.addEventListener('relay:state', event => renderRow(event.detail.proxy));
  if (state) renderRow(state.proxy);
})();
