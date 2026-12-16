'use strict';
(() => {
  const page = el('monitor'), container = el('tgRules'), toggle = el('tgEnabled');
  const rows = () => [...container.querySelectorAll('.tg-rule')];
  const labels = {idle:'未登录', connecting:'正在连接 Telegram', qr:'请用手机 Telegram 扫码登录', code:'等待验证码', password:'需要两步验证', ready:'已登录', error:'登录异常'};
  function choosePhone(phone) {
    el('tgByPhone').setAttribute('aria-pressed',String(phone));
    el('tgByQr').setAttribute('aria-pressed',String(!phone));
    el('tgPhoneField').hidden = el('tgPhone').disabled = !phone;
    if (!phone) el('tgPhone').value = '';
    el('tgStart').textContent = phone ? '获取验证码' : '生成登录二维码';
  }
  el('tgByPhone').onclick = () => choosePhone(true);
  el('tgByQr').onclick = () => choosePhone(false);
  let current, dirty = false, posting = false, pending = false, generation = 0, poll;
  const ready = () => current?.phase === 'ready';
  function clearLogin() {
    el('tgCredentials').reset();
    el('tgCodeForm').reset();
    el('tgTwoFactor').reset();
    el('tgQr')?.remove();
    el('tgScan').hidden = true;
  }
  function report(message = '') {
    el('tgError').textContent = message;
    el('tgError').hidden = !message;
  }
  function route(card, locked) {
    const {enabled, direct, target, spoiler} = card.elements;
    const command = card.classList.contains('tg-command');
    const local = !command && direct.checked;
    const automatic = !local && !command && !target.value.trim();
    const hint = card.querySelector('.tg-route');
    const test = card.querySelector('.tg-test');
    const bot = current?.bot?.replace(/^@/, '');
    const mismatch = !current?.owner || String(current.owner) !== String(current.account);
    card.querySelector('.tg-enabled-label').textContent = enabled.checked ? '已启用' : '已停用';
    target.disabled = local;
    if (local) target.value = '';
    target.placeholder = local ? '不经过 Telegram 私聊' : command ? '目标 ID（必填，正数私聊 ID）' : '目标 ID（留空发给自己的 Bot）';
    spoiler.parentElement.hidden = command || local;
    hint.classList.toggle('tg-warning', automatic && ready() && (!bot || mismatch));
    if (local) hint.textContent = '仅提取链接，按保存目录规则提交 115。';
    else if (command) hint.textContent = '命令头与正文、链接一起发往指定私聊。';
    else if (!automatic) hint.textContent = '仅支持正数私聊 ID，不能填群组或频道 ID。';
    else if (!bot) hint.textContent = '目标留空会发给自己的 Bot。请先在「Bot 配置」连接机器人。';
    else if (!ready()) hint.textContent = `将发给 @${bot}。请登录与 Bot 绑定用户 ID 一致的个人号。`;
    else if (mismatch) hint.textContent = `@${bot} 的绑定用户 ID 与当前个人号不一致，请先修改 Bot 配置。`;
    else hint.textContent = `目标留空，发给自己的 Bot：@${bot}。`;
    test.textContent = local ? '测试 115 连接' : '测试转发';
    test.disabled = locked || (!local && !ready()) || (automatic && (!bot || mismatch));
  }
  function sync() {
    const locked = posting || !current;
    for (const id of ['tgByPhone','tgByQr','tgStart','tgConfirmCode','tgVerify','tgStop','tgSave','tgAdd','tgAddCommand']) el(id).disabled = locked;
    if (container.childElementCount >= 100) el('tgAdd').disabled = el('tgAddCommand').disabled = true;
    toggle.disabled = locked || !ready();
    for (const card of rows()) {
      card.disabled = locked;
      route(card, locked);
    }
    el('tgEmpty').hidden = !!container.childElementCount;
    el('tgDirty').textContent = dirty ? '有未保存的修改' : '开关和全部规则一并保存。';
    el('tgCount').textContent = `${container.childElementCount} 条规则 · 设置监听来源、转发目标和过滤条件${dirty ? '（未保存）' : ''}`;
    if (!page.hidden) el('action').disabled = locked;
  }
  function edit() { dirty = true; sync(); }
  function fillPicker(card) {
    const select = card.querySelector('.tg-picker');
    const dialogs = ready() ? current.dialogs || [] : [];
    select.replaceChildren(new Option(!ready() ? '登录后可选择频道' : dialogs.length ? '选择频道以填入来源' : '暂无可选频道', ''));
    for (const item of dialogs) select.add(new Option(`${item.name} (${item.id})`, String(item.id)));
    select.disabled = !dialogs.length;
    select.value = card.elements.source.value.trim();
    if (select.selectedIndex < 0) select.selectedIndex = 0;
  }
  function add(rule, command = !!rule.prefix) {
    const card = el('tgRuleTemplate').content.firstElementChild.cloneNode(true);
    const fields = card.elements;
    for (const input of card.querySelectorAll('input')) {
      if (input.type === 'checkbox') input.checked = !!rule[input.name];
      else input.value = rule[input.name] || '';
    }
    card.classList.toggle('tg-command', command);
    card.querySelector('legend').textContent = command ? '携带命令头转发卡片' : '普通万能转发卡片';
    fields.direct.parentElement.hidden = command;
    fields.direct.checked = !command && (rule.direct ?? !fields.target.value.trim());
    fields.prefix.parentElement.hidden = !command;
    fields.target.required = fields.prefix.required = command;
    const picker = card.querySelector('.tg-picker');
    fillPicker(card);
    picker.onchange = () => { if (picker.value) { fields.source.value = picker.value; edit(); } };
    fields.source.oninput = () => { picker.value = fields.source.value.trim(); if (picker.selectedIndex < 0) picker.selectedIndex = 0; };
    card.querySelector('.tg-delete').onclick = () => {
      if (!confirm('删除这条规则？保存修改后生效。')) return;
      card.remove(); edit();
    };
    card.querySelector('.tg-test').onclick = () => {
      const row = readRule(card);
      if (!row) return;
      const destination = row.target ? `私聊 ID ${row.target}` : `自己的 Bot @${current.bot?.replace(/^@/, '')}`;
      const prompt = row.direct ? '仅检查本机 115 连接，不提交转存或下载任务。继续？' : `将使用当前个人号向${destination}发送真实测试消息，确认发送？`;
      if (confirm(prompt)) send('tg-test', {row});
    };
    container.append(card);
    return card;
  }
  function readRule(card) {
    const row = {};
    for (const field of card.querySelectorAll('input')) {
      const value = field.value.trim();
      field.setCustomValidity(field.required && !value ? '请填写此项' : '');
      if (!field.checkValidity()) {
        el('tgConfig').open = true;
        field.scrollIntoView({block:'center'});
        field.reportValidity();
        return null;
      }
      row[field.name] = field.type === 'checkbox' ? field.checked && !field.parentElement.hidden :
        ['include','exclude','prefix'].includes(field.name) ? field.value : value;
    }
    return row;
  }
  function show(data) {
    const first = !current;
    const channelChange = first || data.phase !== current.phase || JSON.stringify(data.dialogs) !== JSON.stringify(current.dialogs);
    const changedRules = first || JSON.stringify(data.rules) !== JSON.stringify(current.rules);
    const changedAccount = !first && current.account !== data.account;
    const stopped = !first && current.enabled && !data.enabled;
    current = {...data, qr:''};
    if (!dirty && changedRules) {
      container.replaceChildren();
      data.rules.forEach(rule => add(rule));
    } else if (channelChange) rows().forEach(fillPicker);
    if (!ready() || stopped) toggle.checked = false;
    else if (changedAccount) toggle.checked = !!data.enabled;
    else if (!dirty) toggle.checked = !!data.enabled;
    el('tgPhase').textContent = ready() ? `已登录 · ${data.account}` : `${labels[data.phase] || '未连接'} · 使用个人账号监听已加入的频道。`;
    el('tgStatus').textContent = `${data.enabled && ready() ? '已启用' : '已关闭'} · ${data.status || '控制全部规则的运行状态。'}`;
    el('tgMessage').textContent = data.message || '';
    el('tgCredentials').hidden = !['idle','error'].includes(data.phase);
    el('tgCodeForm').hidden = data.phase !== 'code';
    if (el('tgCodeForm').hidden) el('tgCodeForm').reset();
    el('tgStorage').textContent = data.persistent ? '已开启加密保存。重启后自动恢复有效会话和监听开关，注销会清除会话。' : '仅内存登录，服务重启后需重新登录。';
    el('tgStop').hidden = data.phase === 'idle' && !data.saved;
    el('tgStop').textContent = ready() ? '注销账号' : data.saved ? '清除已存会话' : '停止登录';
    el('tgTwoFactor').hidden = data.phase !== 'password';
    const scan = el('tgScan');
    scan.hidden = !el('tgLogin').open || data.phase !== 'qr' || !/^data:image\/png;base64,/.test(data.qr);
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
    if (el('tgCredentials').hidden) el('tgCredentials').reset();
    sync();
  }
  function schedule() {
    clearTimeout(poll);
    if (!page.hidden && !document.hidden) poll = setTimeout(load, ['qr','connecting','code','password'].includes(current?.phase) ? 1800 : 6500);
  }
  async function load(manual = false) {
    if (posting || pending || page.hidden) return;
    const version = ++generation;
    pending = true;
    try {
      const data = await api('monitor');
      if (version !== generation || page.hidden) return;
      show(data); report();
      if (manual) notify('状态已刷新');
    } catch (err) {
      if (version === generation) report(err.message);
    } finally {
      if (version === generation) { pending = false; schedule(); }
    }
  }
  async function send(path, data) {
    if (posting || !current) return;
    ++generation; pending = false; posting = true; clearTimeout(poll); sync(); report();
    try {
      const result = await api(path, data);
      if (path === 'tg-rules') dirty = false;
      if (path === 'tg-stop') { toggle.checked = false; clearLogin(); }
      notify(result.message || '操作成功');
    } catch (err) {
      notify(err.message);
    } finally {
      posting = false; sync(); load();
    }
  }
  el('tgCredentials').onsubmit = event => {
    event.preventDefault();
    const api_id = el('tgApiId').value.trim(), api_hash = el('tgApiHash').value.trim();
    if (!api_hash) return notify('请填写有效的 API Hash');
    const data = {api_id,api_hash};
    if (!el('tgPhone').disabled) {
      data.phone = el('tgPhone').value.replace(/[ ()-]/g,'');
      if (!/^\+[1-9][0-9]{5,14}$/.test(data.phone)) return notify('请填带 + 和国际区号的手机号');
    }
    clearLogin();
    send('tg-start', data);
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
    clearLogin(); send('tg-password', {password});
  };
  el('tgStop').onclick = () => {
    if ((!ready() && !current?.saved) || confirm('断开 Telegram、清除已存会话并停止转发？规则将保留。')) send('tg-stop', {});
  };
  toggle.onchange = edit;
  container.oninput = event => { event.target.setCustomValidity(''); edit(); };
  for (const id of ['tgAdd','tgAddCommand']) el(id).onclick = () => {
    const card = add({enabled:true, direct:false}, id === 'tgAddCommand');
    edit(); card.elements.name.focus();
  };
  el('tgSave').onclick = () => {
    const rules = [];
    for (const card of rows()) {
      const row = readRule(card);
      if (!row) return;
      rules.push(row);
    }
    send('tg-rules',{enabled:ready() && toggle.checked, rules});
  };
  el('tgLogin').ontoggle = () => { if (!el('tgLogin').open) clearLogin(); else load(); };
  el('refresh').addEventListener('click', () => { if (!page.hidden) load(true); });
  function visit() {
    if (page.hidden) { clearTimeout(poll); clearLogin(); }
    else { sync(); load(); }
  }
  window.addEventListener('hashchange',visit);
  window.addEventListener('pagehide',clearLogin);
  document.addEventListener('visibilitychange', () => { if (!document.hidden) visit(); });
  window.addEventListener('beforeunload', e => { if (dirty) { e.preventDefault(); e.returnValue=''; } });
  visit();
})();
