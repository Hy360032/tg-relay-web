'use strict';
(() => {
  const page = el('monitor'), dialog = el('tgLoginDialog');
  const container = el('tgRules'), toggle = el('tgEnabled');
  const form = el('ruleForm'), fields = el('ruleFields'), editor = el('ruleEditor');
  const rows = () => [...container.querySelectorAll('.tg-rule')];
  let current, dirty = false, editorDirty = false, posting = false, pending = false, generation = 0, poll, editing = null;
  const ready = () => current?.phase === 'ready';
  const channelReady = () => typeof telegramChannelReady === 'function' ? telegramChannelReady(current) : ready() && (!current?.channel_sync || current.channel_sync === 'ready');
  const active = () => !page.hidden || dialog.open;

  function report(message = '') {
    el('tgError').textContent = message;
    el('tgError').hidden = !message;
  }

  function clearLogin() {
    el('tgCredentials').reset();
    el('tgCodeForm').reset();
    el('tgTwoFactor').reset();
    el('tgQr')?.remove();
    el('tgScan').hidden = true;
  }

  function choosePhone(phone) {
    el('tgByPhone').setAttribute('aria-pressed', String(phone));
    el('tgByQr').setAttribute('aria-pressed', String(!phone));
    el('tgPhoneField').hidden = el('tgPhone').disabled = !phone;
    if (!phone) el('tgPhone').value = '';
    el('tgStart').textContent = phone ? '获取验证码' : '生成登录二维码';
  }

  function fillPicker(row) {
    const select = row.querySelector('.tg-picker');
    const dialogs = ready() ? current.dialogs || [] : [];
    select.replaceChildren(new Option(!ready() ? '登录后可选择频道' : dialogs.length ? '选择频道以填入来源' : '暂无可选频道', ''));
    for (const item of dialogs) select.add(new Option(`${item.name} (${item.id})`, String(item.id)));
    select.disabled = !dialogs.length || posting;
    const source = row.dataset.ruleSource || '';
    select.value = source;
    if (select.selectedIndex < 0) select.selectedIndex = 0;
  }

  function routeHint(row, rule = row.dataset.rule ? JSON.parse(row.dataset.rule) : {}) {
    const direct = !!rule.direct, command = !!rule.prefix;
    const target = rule.target || '';
    const bot = current?.bot?.replace(/^@/, '');
    const mismatch = !current?.owner || String(current.owner) !== String(current.account);
    if (direct) return '直交115';
    if (command) return target ? `命令头 · 私聊 ${target}` : '命令头需要私聊目标';
    if (target) return `私聊 ${target}`;
    if (!bot) return '目标留空时发给自己的 Bot';
    if (!ready()) return `发给 @${bot} · 个人账号未登录`;
    if (mismatch) return `@${bot} 的绑定用户 ID 与当前账号不一致`;
    return `发给自己的 Bot · @${bot}`;
  }

  function renderRow(rule, index) {
    const row = el('tgRuleTemplate').content.firstElementChild.cloneNode(true);
    row.dataset.rule = JSON.stringify(rule);
    row.dataset.ruleIndex = String(index);
    row.dataset.ruleSource = rule.source || '';
    row.querySelector('.tg-source').textContent = rule.source || `规则 ${index + 1}`;
    row.querySelector('.tg-source').title = rule.name || rule.source || '';
    row.querySelector('.tg-target').textContent = routeHint(row, rule);
    row.querySelector('.tg-filters').textContent = [rule.include && `白名单：${rule.include}`, rule.exclude && `黑名单：${rule.exclude}`, rule.prefix && `命令：${rule.prefix}`, rule.spoiler && '防剧透'].filter(Boolean).join(' · ') || '未设置过滤条件';
    const enabled = row.querySelector('[name=enabled]');
    enabled.checked = !!rule.enabled;
    enabled.setAttribute('aria-label', `启用规则：${rule.name || rule.source || `规则 ${index + 1}`}`);
    enabled.disabled = posting || !current;
    enabled.onchange = () => { dirty = true; sync(); };
    row.querySelector('.tg-edit').onclick = () => openEditor(row);
    container.append(row);
    return row;
  }

  function renderRules(rules) {
    container.replaceChildren();
    rules.forEach(renderRow);
  }

  function sync() {
    const loggedOut = !current || !ready();
    for (const id of ['tgByPhone','tgByQr','tgStart','tgConfirmCode','tgVerify']) el(id).disabled = posting;
    toggle.disabled = posting || loggedOut || !channelReady();
    const testAction = editor.querySelector('.tg-test');
    if (testAction) testAction.disabled = !editing || posting || !channelReady();
    rows().forEach(row => row.querySelector('[name=enabled]').disabled = posting);
    el('tgAdd').disabled = posting || !current;
    el('tgAddCommand').disabled = posting || !current;
    el('tgCount').textContent = `${rows().length} 条`;
    el('tgDirty').textContent = dirty ? '有未保存的修改' : '总开关与规则一起保存。';
    el('tgEmpty').hidden = !!rows().length;
    el('tgSave').disabled = posting || !current || !dirty || (ready() && !channelReady());
    if (editor.open) fields.disabled = posting;
  }

  function buildRule() {
    const previous = editing ? JSON.parse(editing.dataset.rule) : {enabled:true, source:'', target:'', include:'', exclude:'', prefix:'', spoiler:false, direct:false, name:''};
    const result = {...previous};
    for (const input of fields.querySelectorAll('input')) {
      if (input.type === 'checkbox') result[input.name] = input.checked;
      else result[input.name] = ['include','exclude','prefix'].includes(input.name) ? input.value : input.value.trim();
    }
    return result;
  }

  function updateEditorHint(rule = buildRule()) {
    const direct = form.elements.direct.checked;
    const target = form.elements.target.value.trim();
    const prefix = form.elements.prefix.value.trim();
    form.elements.target.disabled = direct;
    if (direct) form.elements.target.value = '';
    form.elements.prefix.required = !!prefix;
    const bot = current?.bot?.replace(/^@/, '');
    const warning = direct ? '直接交给 115；只检验 115 连接，不会在测试时提交资源。' : prefix ? target ? `命令头规则将发往私聊 ${target}。` : '命令头规则必须指定私聊目标。' : target ? `转发目标：私聊 ${target}。` : !bot ? '留空目标将发给已连接的自己的 Bot。' : !ready() ? `将转发给 @${bot}；需登录对应个人账号。` : current.owner !== current.account ? `@${bot} 的 Bot 绑定用户与个人账号不一致。` : `转发给自己的 Bot：@${bot}。`;
    fields.querySelector('.tg-route').textContent = warning;
    fields.querySelector('.tg-route').dataset.tone = /必须|不一致/.test(warning) ? 'warning' : 'neutral';
  }

  function openEditor(row = null, command = false) {
    if (!current) return;
    editing = row;
    editorDirty = false;
    const rule = row ? JSON.parse(row.dataset.rule) : {name:'',enabled:true,source:'',target:'',include:'',exclude:'',prefix:command?'/save':'',spoiler:false,direct:!command};
    if (row) rule.enabled = row.querySelector('[name=enabled]').checked;
    form.reset();
    for (const input of fields.querySelectorAll('input')) {
      if (input.type === 'checkbox') input.checked = !!rule[input.name];
      else input.value = rule[input.name] || '';
    }
    const del = form.querySelector('.tg-delete');
    const test = form.querySelector('.tg-test');
    del.hidden = !row;
    del.onclick = () => {
      if (!editing || !confirm('删除这条规则？请保存修改后生效。')) return;
      editing.remove();
      editing = null;
      dirty = true;
      editor.close('delete');
      sync();
    };
    test.disabled = !row || posting || !channelReady();
    test.onclick = () => {
      const parsed = buildRule();
      const validation = validateRule(parsed);
      if (validation) return notify(validation);
      const destination = parsed.target ? `私聊 ID ${parsed.target}` : `自己的 Bot @${current.bot?.replace(/^@/, '')}`;
      const prompt = parsed.direct ? '仅检查本机 115 连接，不提交转存或下载任务。继续？' : `将使用当前个人号向${destination}发送真实测试消息。继续？`;
      if (confirm(prompt)) send('tg-test', {row:parsed});
    };
    fillEditorPicker(rule);
    editor.showModal();
    updateEditorHint(rule);
    fields.querySelector('[name=name]').focus();
  }

  function fillEditorPicker(rule) {
    const picker = form.querySelector('.tg-picker');
    const dialogs = ready() ? current.dialogs || [] : [];
    picker.replaceChildren(new Option(!ready() ? '登录后可选择频道' : dialogs.length ? '选择频道并填入来源' : '暂无可选频道', ''));
    for (const item of dialogs) picker.add(new Option(`${item.name} (${item.id})`, String(item.id)));
    picker.value = rule.source || '';
    if (picker.selectedIndex < 0) picker.selectedIndex = 0;
    picker.onchange = () => {
      if (picker.value) form.elements.source.value = picker.value;
    };
  }

  function validateRule(row) {
    if (!row.source) return '请填写转发来源。';
    if (row.direct && row.prefix) return '直接交给 115 不能同时使用命令头。';
    if (row.prefix && !row.target) return '使用命令头必须填写目标私聊 ID。';
    if (row.target && !/^[1-9][0-9]{0,18}$/.test(row.target)) return '目标 ID 仅支持正数私聊 ID。';
    if (row.direct) row.target = '';
    return '';
  }

  function applyEditor(event) {
    event.preventDefault();
    const row = buildRule();
    const message = validateRule(row);
    const source = form.elements.source;
    source.setCustomValidity(message && !row.source ? '请填写此项' : '');
    if (message) {
      report(message);
      if (!row.source) source.reportValidity();
      return;
    }
    report();
    if (editing) {
      editing.dataset.rule = JSON.stringify(row);
      editing.dataset.ruleSource = row.source;
      const headline = editing.querySelector('.tg-source');
      headline.textContent = row.source;
      headline.title = row.name || row.source;
      editing.querySelector('.tg-target').textContent = routeHint(editing, row);
      editing.querySelector('.tg-filters').textContent = [row.include && `白名单：${row.include}`, row.exclude && `黑名单：${row.exclude}`, row.prefix && `命令：${row.prefix}`, row.spoiler && '防剧透'].filter(Boolean).join(' · ') || '未设置过滤条件';
      editing.querySelector('[name=enabled]').checked = !!row.enabled;
    } else renderRow(row, rows().length);
    dirty = true;
    editorDirty = false;
    editing = null;
    editor.close('apply');
    sync();
  }

  editor.addEventListener('cancel', event => {
    if (editorDirty && !confirm('放弃这条规则中尚未应用的编辑？')) event.preventDefault();
  });
  editor.addEventListener('close', () => { editorDirty = false; editing = null; report(); });
  form.addEventListener('input', () => { editorDirty = true; report(); });
  form.addEventListener('change', () => { editorDirty = true; });

  function saveRules() {
    const rules = rows().map(row => {
      const rule = JSON.parse(row.dataset.rule);
      rule.enabled = row.querySelector('[name=enabled]').checked;
      return rule;
    });
    if (ready() && !channelReady()) return notify(current.channel_message || '频道同步尚未完成，规则暂不能保存。');
    const enabled = channelReady() && toggle.checked;
    if (enabled && !rules.some(rule => rule.enabled)) {
      return notify('请至少启用一条转发规则。');
    }
    if (enabled && rules.some(rule => rule.direct) && !state?.drive) {
      return notify('有规则直接交给 115，请先连接 115。');
    }
    send('tg-rules', {enabled, rules});
  }

  function show(data) {
    const first = !current;
    const changedRules = first || JSON.stringify(data.rules) !== JSON.stringify(current.rules);
    current = {...data, qr:''};
    if (!dirty && changedRules) renderRules(data.rules);
    if (!channelReady() || !data.enabled) toggle.checked = false;
    else if (!dirty) toggle.checked = !!data.enabled;
    if (['connecting','qr','code','password'].includes(data.phase) && !dialog.open) dialog.showModal();
    el('tgCredentials').hidden = !['idle','error'].includes(data.phase);
    el('tgCodeForm').hidden = data.phase !== 'code';
    el('tgTwoFactor').hidden = data.phase !== 'password';
    el('tgStop').hidden = data.phase === 'idle' && !data.saved;
    el('tgStop').textContent = ready() ? '断开连接' : data.saved ? '清除已存会话' : '停止登录';
    el('tgStorage').textContent = data.persistent && data.saved ? '会话已加密保存，重启后会尝试恢复。' : data.persistent ? '会话尚未持久化，重启后需重新登录。' : '会话仅在内存保存，重启后需重新登录。';
    if (typeof acceptTelegramMonitor === 'function') acceptTelegramMonitor(data);
    else if (typeof renderTelegramStatus === 'function') renderTelegramStatus(data);
    const canReconnect = ['idle','error'].includes(data.phase) && !!data.saved;
    el('tgReconnect').hidden = !canReconnect;
    el('tgReconnect').disabled = posting;
    const scan = el('tgScan');
    scan.hidden = !dialog.open || data.phase !== 'qr' || !/^data:image\/png;base64,/.test(data.qr);
    if (scan.hidden) el('tgQr')?.remove();
    else if (el('tgQr')?.getAttribute('src') !== data.qr) {
      const image = new Image();
      image.id = 'tgQr';
      image.alt = 'Telegram 登录二维码';
      image.src = data.qr;
      el('tgQr')?.remove();
      scan.prepend(image);
    }
    if (el('tgTwoFactor').hidden) el('tgTwoFactor').reset();
    if (el('tgCodeForm').hidden) el('tgCodeForm').reset();
    if (el('tgCredentials').hidden) el('tgCredentials').reset();
    sync();
  }

  function schedule() {
    clearTimeout(poll);
    if (active() && !document.hidden) poll = setTimeout(load, ['qr','connecting','code','password'].includes(current?.phase) ? 1800 : ['syncing','retrying'].includes(current?.channel_sync) ? 1500 : 6500);
  }

  async function load(manual = false) {
    if (posting || pending || !active()) return;
    const ticket = ++generation;
    pending = true;
    try {
      const data = await api('monitor');
      if (ticket !== generation || !active()) return;
      show(data);
      report();
      if (manual) notify('状态已刷新');
    } catch (error) {
      if (ticket === generation) report(error.message);
    } finally {
      if (ticket === generation) { pending = false; schedule(); }
    }
  }

  async function send(path, payload) {
    if (posting || !current) return;
    ++generation; pending = false; posting = true; clearTimeout(poll); sync(); report();
    try {
      const result = await api(path, payload);
      if (path === 'tg-rules') dirty = false;
      if (path === 'tg-stop') { toggle.checked = false; clearLogin(); }
      notify(result.message || '操作成功');
    } catch (error) {
      notify(error.message);
    } finally {
      posting = false; sync();
      if (active()) load();
    }
  }

  el('tgByPhone').onclick = () => choosePhone(true);
  el('tgByQr').onclick = () => choosePhone(false);
  function choosePhone(phone) {
    el('tgByPhone').setAttribute('aria-pressed', String(phone));
    el('tgByQr').setAttribute('aria-pressed', String(!phone));
    el('tgPhoneField').hidden = el('tgPhone').disabled = !phone;
    if (!phone) el('tgPhone').value = '';
    el('tgStart').textContent = phone ? '获取验证码' : '生成登录二维码';
  }

  el('tgCredentials').onsubmit = event => {
    event.preventDefault();
    const api_id = el('tgApiId').value.trim(), api_hash = el('tgApiHash').value.trim();
    if (!api_hash) return notify('请填写 API Hash。');
    const payload = {api_id, api_hash};
    if (!el('tgPhone').disabled) {
      payload.phone = el('tgPhone').value.replace(/[ ()-]/g, '');
      if (!/^\+[1-9][0-9]{5,14}$/.test(payload.phone)) return notify('请填写含国际区号的手机号。');
    }
    clearLogin();
    el('tgCredentials').hidden = false;
    send('tg-start', payload);
  };
  el('tgCodeForm').onsubmit = event => {
    event.preventDefault();
    const code = el('tgCode').value.trim();
    el('tgCodeForm').reset();
    send('tg-code', {code});
  };
  el('tgTwoFactor').onsubmit = event => {
    event.preventDefault();
    const password = el('tgPassword').value;
    el('tgTwoFactor').reset();
    send('tg-password', {password});
  };
  el('tgStop').onclick = () => {
    if ((!ready() && !current?.saved) || confirm('断开 Telegram、清除已存会话并停止转发？规则将保留。')) send('tg-stop', {});
  };
  el('tgReconnect').onclick = () => send('tg-reconnect', {});
  form.elements.direct.onchange = () => updateEditorHint();
  form.elements.target.oninput = () => updateEditorHint();
  form.elements.prefix.oninput = () => updateEditorHint();
  form.onsubmit = applyEditor;
  for (const id of ['tgAdd', 'tgAddCommand']) {
    el(id).onclick = () => openEditor(null, id === 'tgAddCommand');
  }
  container.onclick = event => {
    const row = event.target.closest('.tg-rule');
    if (!row) return;
    if (event.target.closest('.tg-edit')) openEditor(row);
  };
  container.onchange = event => {
    if (event.target.matches('.switch')) { dirty = true; sync(); }
  };
  fields.oninput = event => {
    event.target.setCustomValidity('');
    report();
  };
  fields.onchange = event => {
    if (event.target.matches('.tg-picker') && event.target.value) form.elements.source.value = event.target.value;
  };
  toggle.onchange = () => { dirty = true; sync(); };
  el('tgSave').onclick = saveRules;
  editor.querySelector('.tg-delete').onclick = () => {
    if (!editing || !confirm('删除这条规则？应用后生效。')) return;
    editing.remove(); editing = null; dirty = true; editorDirty = false; editor.close('delete'); sync();
  };
  editor.querySelector('.tg-test').onclick = () => {
    const row = buildRule();
    const message = validateRule(row);
    if (message) return notify(message);
    const target = row.target ? `私聊 ID ${row.target}` : `自己的 Bot @${current.bot?.replace(/^@/, '')}`;
    const prompt = row.direct ? '只检查 115 连接，不提交实际转存。继续？' : `将向${target}发送真实测试消息。继续？`;
    if (confirm(prompt)) send('tg-test', {row});
  };
  el('refresh').addEventListener('click', () => load(true));
  dialog.addEventListener('toggle', () => { if (dialog.open) load(); });
  document.addEventListener('relay:navigate', () => {
    if (active()) { sync(); load(); }
    else { clearTimeout(poll); clearLogin(); }
  });
  document.addEventListener('relay:beforeNavigate', event => {
    if (!active() || !dirty) return;
    if (!confirm('万能转发有未保存的规则修改。放弃并切换页面？')) event.preventDefault();
    else dirty = false;
  });
  document.addEventListener('visibilitychange', () => { if (!document.hidden && active()) load(); });
  window.addEventListener('beforeunload', event => { if (dirty) { event.preventDefault(); event.returnValue = ''; } });
  dialog.addEventListener('close', clearLogin);
  if (active()) { sync(); load(); }
})();
