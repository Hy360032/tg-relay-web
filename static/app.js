'use strict';

const el = id => document.getElementById(id);
const services = {drive:'115 网盘', bot:'Telegram Bot'};
const kinds = {share:'分享转存', magnet:'磁力下载', ed2k:'ED2K 下载', forward:'消息转发'};
const states = {pending:'处理中', success:'成功', failed:'失败'};
const sources = {web:'工作台', bot:'机器人', channel:'频道'};
const localTime = new Intl.DateTimeFormat('zh-CN', {
  year:'numeric', month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit', second:'2-digit', hourCycle:'h23'
});
const shortTime = new Intl.DateTimeFormat('zh-CN', {month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit', hourCycle:'h23'});
let state, busy = false, revision = 0, timer, refreshing = false;
let authRedirecting = false, signingOut = false;
let latestTelegramMonitor = null, latestTelegramMonitorAt = 0;

const pages = {home:'工作台', monitor:'万能转发', settings:'设置'};
const locations = new Map([
  ['home', {page:'home', label:'工作台', tags:'新建任务 提交链接 115分享 磁力 magnet ED2K Telegraph 离线下载', focus:'history-heading'}],
  ['history', {page:'home', label:'任务记录', tags:'最近任务 历史 状态 筛选 失败 成功', focus:'history-heading'}],
  ['monitor', {page:'monitor', label:'万能转发', tags:'频道 监听 规则 开关 白名单 黑名单 命令头', focus:'rules-heading'}],
  ['settings', {page:'settings', label:'设置', tags:'配置 接入 管理'}],
  ['directory', {page:'settings', label:'保存目录', tags:'CID 文件夹 关键词 分流', focus:'directoryHeading'}],
  ['account', {page:'settings', label:'115 网盘', tags:'Cookie CK 网盘账号', focus:'drive-dialog'}],
  ['telegram', {page:'settings', label:'Bot 配置', tags:'机器人 Token 用户 ID', focus:'bot-dialog'}],
  ['tgLogin', {page:'settings', label:'个人账号登录', tags:'Telegram API ID Hash 手机号 扫码 会话', focus:'tgLoginDialog'}],
  ['proxy', {page:'settings', label:'Telegram 代理', tags:'网络 连接 HTTP SOCKS5 直连 Telegraph', focus:'proxy'}],
  ['admin', {page:'settings', label:'账号设置', tags:'管理员 用户名 密码 退出登录', focus:'admin-dialog'}],
]);
const links = [...document.querySelectorAll('#rail a')];
const mobile = matchMedia('(max-width: 760px)');
const query = el('query'), results = el('results');
let currentPage = 'home', currentRoute = location.hash.slice(1) || 'home', showHistory = false, taskSignature = '';

function paintState(element, label, tone = 'neutral') {
  element.textContent = label;
  element.dataset.tone = tone;
}

function clearSecrets() {
  el('cookie').value = el('token').value = '';
}

function drawer(open, returnFocus = false) {
  open = open && mobile.matches;
  const wasOpen = el('rail').classList.toggle('visible', open);
  el('shade').hidden = !open;
  el('menu').setAttribute('aria-expanded', String(open));
  document.querySelector('main').inert = open;
  for (const node of document.querySelectorAll('.topbar-inner > :not(#rail)')) node.inert = open;
  if (open && !wasOpen) (links.find(link => link.hasAttribute('aria-current')) || links[0]).focus();
  else if (returnFocus && mobile.matches) el('menu').focus();
}

function navigate(restoreFocus = false) {
  const route = location.hash.slice(1);
  if (route && route !== currentRoute) {
    const before = new CustomEvent('relay:beforeNavigate', {detail:{from:currentRoute,to:route},cancelable:true});
    document.dispatchEvent(before);
    if (before.defaultPrevented) {
      history.replaceState(history.state, '', currentRoute === 'home' ? location.pathname + location.search : '#'+currentRoute);
      return;
    }
  }
  currentRoute = route || 'home';
  const target = locations.get(route) || locations.get('home');
  const previous = currentPage;
  currentPage = target.page;
  for (const [key, label] of Object.entries(pages)) {
    const active = key === target.page;
    el(key).hidden = !active;
    const link = links.find(link => link.hash === '#' + key);
    if (active) {
      link.setAttribute('aria-current', 'page');
      el('title').textContent = label;
      document.title = `${label} · 云递`;
    } else link.removeAttribute('aria-current');
  }
  drawer(false);
  results.hidden = true;
  if (previous !== currentPage) clearSecrets();
  if (route === 'history') setHistory(true);
  const destination = restoreFocus && target.focus ? el(target.focus) : null;
  if (destination) {
    if (destination.matches('dialog')) {
      if (!destination.open) destination.showModal();
      return;
    }
    const focus = destination.matches('[tabindex],button,a,input,select,textarea') ? destination : destination.querySelector('[tabindex],h1,h2,h3,button,a,input,select,textarea');
    focus?.focus({preventScroll:true});
    destination.scrollIntoView({block:'start'});
  } else if (previous !== currentPage || restoreFocus) {
    window.scrollTo(0, 0);
    if (restoreFocus) el('title').focus({preventScroll:true});
  }
  document.dispatchEvent(new CustomEvent('relay:navigate', {detail:{page:currentPage, previous}}));
}

function visit(hash) {
  if (hash !== location.hash) location.hash = hash;
  else navigate(true);
}

function search() {
  const term = query.value.trim().toLowerCase();
  const weighted = [...locations].map(([route, target]) => {
    const label = target.label.toLowerCase();
    const score = !term ? 1 : label === term ? 3 : label.includes(term) ? 2 : target.tags.toLowerCase().includes(term) ? 1 : 0;
    return {route, target, score};
  }).filter(item => item.score).sort((a, b) => b.score - a.score);
  results.replaceChildren();
  for (const {route, target} of weighted) {
    const link = document.createElement('a');
    const label = document.createElement('span');
    link.href = '#' + route;
    label.textContent = target.label;
    link.append(label);
    if (route !== target.page) {
      const area = document.createElement('small');
      area.textContent = pages[target.page];
      link.append(area);
    }
    link.onclick = event => {
      event.preventDefault();
      const hash = link.hash;
      query.value = '';
      query.blur();
      results.hidden = true;
      visit(hash);
    };
    results.append(link);
  }
  if (!weighted.length) {
    const empty = document.createElement('p');
    empty.textContent = '未找到匹配的功能';
    results.append(empty);
  }
  results.hidden = false;
}

query.onfocus = query.oninput = search;
document.querySelector('.search').addEventListener('keydown', event => {
  if (results.hidden) return;
  const matches = [...results.querySelectorAll('a')];
  if (event.key === 'Enter' && event.target === query && matches.length) {
    event.preventDefault();
    matches[0].click();
  } else if (['ArrowDown', 'ArrowUp'].includes(event.key) && matches.length) {
    event.preventDefault();
    const index = matches.indexOf(event.target);
    const next = event.key === 'ArrowDown' ? matches[index + 1] : matches[index - 1] || (index === -1 && matches.at(-1));
    (next || query).focus();
  }
});
document.addEventListener('keydown', event => {
  if (document.querySelector('dialog[open]')) return;
  if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
    event.preventDefault();
    drawer(false);
    query.focus();
    query.select();
    search();
  } else if (event.key === 'Escape') {
    if (el('rail').classList.contains('visible')) drawer(false, true);
    else if (!results.hidden) {
      query.focus();
      results.hidden = true;
      query.blur();
    }
  }
});
for (const name of ['click', 'focusin']) document.addEventListener(name, event => {
  if (!event.target.closest('.search')) results.hidden = true;
});
el('menu').onclick = () => { const visible = el('rail').classList.contains('visible'); drawer(!visible, visible); };
el('shade').onclick = () => drawer(false, true);
mobile.addEventListener('change', () => drawer(false));
document.querySelectorAll('a[href^="#"]').forEach(link => link.addEventListener('click', event => {
  if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  if (locations.has(link.hash.slice(1))) { event.preventDefault(); visit(link.hash); }
}));

function requestClose(dialog) {
  if (typeof dialog.requestClose === 'function') dialog.requestClose();
  else if (dialog.dispatchEvent(new Event('cancel', {cancelable:true}))) dialog.close();
}
document.querySelectorAll('button[data-close]').forEach(button => {
  button.onclick = () => requestClose(button.closest('dialog'));
});
document.querySelectorAll('dialog').forEach(dialog => dialog.addEventListener('close', () => {
  if (locations.has(location.hash.slice(1))) {
    const destination = locations.get(location.hash.slice(1)).focus;
    const trigger = document.querySelector(`[data-dialog="${dialog.id}"]`);
    if (trigger) trigger.focus();
    else if (destination && !el(destination).matches('dialog')) el(destination).focus?.();
  }
  if (locations.get(currentRoute)?.focus === dialog.id) {
    history.replaceState(history.state, '', '#settings');
    currentRoute = 'settings';
    navigate(true);
  }
}));

function notify(text) {
  clearTimeout(timer);
  el('notice').textContent = text;
  el('notice').hidden = false;
  timer = setTimeout(() => el('notice').hidden = true, 5000);
}

function returnToLogin() {
  if (authRedirecting || new URLSearchParams(location.search).get('session') === 'expired') return;
  authRedirecting = true;
  const url = new URL('/', location.href);
  url.searchParams.set('session', 'expired');
  url.hash = location.hash;
  location.replace(url);
}

async function api(path, data) {
  const options = {cache:'no-store', redirect:'error'};
  if (data !== undefined) Object.assign(options, {
    method:'POST', headers:{'Content-Type':'application/json','X-Relay':'1'}, body:JSON.stringify(data)
  });
  let response, result;
  try {
    if (typeof AbortSignal !== 'undefined' && typeof AbortSignal.timeout === 'function') options.signal = AbortSignal.timeout(30000);
    response = await fetch('/api/' + path, options);
    result = await response.json();
  } catch {
    throw new Error(data ? '未收到确认，请刷新并核对结果后再试。' : '无法读取状态，请检查网络和服务后刷新。');
  }
  if (!response.ok) {
    if (response.status === 401) {
      if (!signingOut || path === 'logout') returnToLogin();
      throw new Error('登录已过期，请重新登录。');
    }
    let message = typeof result?.detail === 'string' ? result.detail : `请求失败（${response.status}），请检查输入。`;
    const fields = ['cookie','token','password','api_id','api_hash','phone','code','current_password','new_password'];
    if (path === 'proxy') fields.push('url');
    const secrets = fields.map(key => data?.[key]).filter(Boolean).map(String).sort((a,b) => b.length - a.length);
    for (const secret of secrets) message = message.replaceAll(secret, '***');
    if (path === 'proxy') message = message.replace(/((?:http|socks5):\/\/)[^\s/?#]+@/gi, '$1***@');
    throw new Error(message);
  }
  return result;
}

function setHistory(expanded) {
  showHistory = expanded;
  el('showAll').setAttribute('aria-expanded', String(expanded));
  el('history-heading').textContent = expanded ? '任务记录' : '最近任务';
  if (state) renderTasks();
}

function renderTasks() {
  const filter = el('filter').value;
  const rows = state.tasks.filter(task => !filter || task.state === filter);
  const visible = showHistory ? rows : rows.slice(0, 6);
  const signature = JSON.stringify([filter, visible]);
  if (signature !== taskSignature) {
    taskSignature = signature;
    const fragment = document.createDocumentFragment();
    for (const task of visible) {
      const row = document.createElement('tr');
      row.className = task.state;
      const date = new Date(task.time), validDate = !Number.isNaN(date.getTime());
      const timestamp = validDate ? localTime.format(date) : '—';
      const kind = kinds[task.kind] || task.kind, source = sources[task.source] || task.source;
      const label = states[task.state] || task.state;
      const result = task.message || '—';
      const time = document.createElement('time');
      time.className = 'mono';
      time.textContent = validDate ? shortTime.format(date) : '—';
      if (validDate) time.dateTime = date.toISOString();
      time.title = timestamp;
      row.insertCell().append(time);
      const type = row.insertCell();
      const taskSource = document.createElement('span');
      taskSource.className = 'task-source';
      taskSource.textContent = source;
      type.append(kind, taskSource);
      const indicator = document.createElement('span');
      indicator.className = 'state';
      paintState(indicator, label, task.state === 'failed' ? 'error' : task.state === 'pending' ? 'warning' : 'success');
      row.insertCell().append(indicator);
      const detail = document.createElement('button');
      detail.type = 'button';
      detail.className = 'task-result';
      detail.title = result;
      detail.textContent = result;
      detail.onclick = () => {
        el('task-dialog-meta').textContent = [timestamp, kind, source, label].filter(Boolean).join(' · ');
        el('task-dialog-result').textContent = result;
        el('taskDialog').showModal();
      };
      row.insertCell().append(detail);
      fragment.append(row);
    }
    el('tasks').replaceChildren(fragment);
  }
  el('emptyText').hidden = rows.length > 0;
  el('emptyText').textContent = filter ? '没有符合该状态的任务。' : '暂无任务。提交链接后可在这里查看结果。';
  el('showAll').hidden = rows.length <= 6;
  el('showAll').querySelector('span').textContent = showHistory ? '收起记录' : `查看全部（${rows.length} 条）`;
}

function controls() {
  for (const button of document.querySelectorAll('#drive button, #bot button, #admin-form button, [data-service]')) button.disabled = busy;
  el('send').disabled = busy || !state?.drive || !el('text').value.trim();
  el('refresh').disabled = refreshing || busy;
}

function telegramChannelReady(tg) {
  return tg?.phase === 'ready' && (!tg.channel_sync || tg.channel_sync === 'ready');
}

function renderTelegramStatus(tg = {}) {
  const accountReady = tg.phase === 'ready';
  const channelReady = telegramChannelReady(tg);
  const listening = accountReady && channelReady && !!tg.enabled;
  const authBroken = tg.phase === 'error';
  const accountText = listening ? '监听中' : accountReady ? '已登录' : authBroken || tg.saved ? '会话异常' : '未登录';
  const accountTone = listening || accountReady ? 'success' : authBroken || tg.saved ? 'error' : 'neutral';
  paintState(el('tgState'), accountText, accountTone);
  paintState(el('tgSettingState'), accountText, accountTone);
  el('tgName').textContent = tg.account || '—';
  el('tgManage').textContent = authBroken || (!accountReady && tg.saved) ? '重新登录' : accountReady ? '管理' : '登录';
  el('tgRelogin').textContent = authBroken || (!accountReady && tg.saved) ? '重新登录' : accountReady ? '管理会话' : '登录个人账号';
  el('tgRelogin').hidden = accountReady && !authBroken;
  el('tg-proxy-link').hidden = !(authBroken && (state.proxy?.valid === false || /代理/.test(tg.message || '')));
  el('tgWarning').hidden = false;
  const accountMessage = accountReady ? `个人账号已登录${tg.account ? ` · ${tg.account}` : ''}` : authBroken ? (tg.message || 'Telegram 会话异常，请重新登录。') : '个人账号未登录';
  el('tgWarningMessage').textContent = accountMessage;
  paintState(el('tgWarningMessage'), accountMessage, accountReady ? 'success' : authBroken ? 'error' : 'neutral');
  el('tgPhase').textContent = tg.message || (accountReady ? `已登录 · ${tg.account || '个人账号'}` : '尚未登录');
  const channelSync = tg.channel_sync;
  const channelText = channelSync === 'syncing' ? (tg.channel_message || '频道同步中，完成后即可启用监听') :
    channelSync === 'retrying' ? (tg.channel_message || '频道同步暂不可用，后台正在重试') :
    channelSync === 'ready' ? '频道已就绪，可启用监听' :
    accountReady ? (tg.channel_message || '账号已登录') : '登录个人账号后可同步频道';
  el('tgChannelStatus').textContent = channelText;
  el('tgMessage').textContent = accountReady && tg.channel_sync && tg.channel_sync !== 'ready' ? (tg.channel_message || channelText) : '';
  el('tgStatus').textContent = listening ? '正在监听已启用的频道规则' : channelSync === 'syncing' ? '账号已登录，等待频道同步完成' : channelSync === 'retrying' ? '账号已登录，频道同步将在后台重试' : accountReady ? '账号已登录，监听已关闭' : '登录个人账号后可监听频道';
  el('tgError').textContent = authBroken && !tg.saved ? tg.message || '读取个人账号会话失败，请重试。' : '';
  el('tgError').hidden = !el('tgError').textContent;
  return {accountReady, channelReady, listening};
}

function acceptTelegramMonitor(tg) {
  latestTelegramMonitor = tg;
  latestTelegramMonitorAt = Date.now();
  if (state) state.tg = tg;
  renderTelegramStatus(tg);
}

function render() {
  if (latestTelegramMonitor && Date.now() - latestTelegramMonitorAt < 20000) state.tg = latestTelegramMonitor;
  el('storageMode').textContent = state.persistent ? '已开启加密保存' : '仅本次运行保留接入';
  for (const service of Object.keys(services)) {
    const isBot = service === 'bot', name = state[service];
    const saved = state.saved?.includes(service);
    const reason = state.recovery?.[service] || (isBot ? state.status : '');
    const listening = isBot && name && /正在监听|^监听中$/.test(state.status || '');
    const connecting = isBot && name && !listening && /正在连接/.test(state.status || '');
    const abnormal = !!state.recovery?.[service] || (isBot && !!reason && !listening && !connecting);
    const text = abnormal ? '连接异常' : listening ? '监听中' : connecting ? '连接中' : name ? '已连接' : saved ? '暂未连接' : '未连接';
    const tone = abnormal ? 'error' : connecting || saved && !name ? 'warning' : name ? 'success' : 'neutral';
    paintState(el(service+'State'), text, tone);
    paintState(el(service+'SettingState'), text, tone);
    el(service+'Name').textContent = name || reason || (saved ? '已保存' : '—');
    const manager = el(service+'-manage');
    manager.disabled = false;
    manager.textContent = name ? '管理' : saved ? '重新连接' : '连接';
    el(service).hidden = !!name;
    const disconnect = document.querySelector(`[data-service="${service}"]`);
    disconnect.hidden = !name && !saved;
    disconnect.textContent = name ? '断开连接' : '清除已存凭据';
    if (isBot) el('botInfo').textContent = [name, state.owner && `用户 ID：${state.owner}`, reason].filter(Boolean).join(' · ');
  }
  renderTelegramStatus(state.tg);
  el('hint').hidden = !!state.drive;
  el('hint').textContent = '先连接 115 再提交链接';
  el('admin-name').textContent = state.admin_username || '—';
  el('appVersion').textContent = state.version ? `v${state.version}${state.commit ? ' · ' + state.commit : ''}` : '—';
  paintState(el('adminSettingState'), '已登录', 'success');
  renderTasks();
  controls();
  document.dispatchEvent(new CustomEvent('relay:state', {detail:state}));
}

async function refresh({manual = false} = {}) {
  if (authRedirecting || signingOut) return;
  const version = ++revision;
  refreshing = true;
  controls();
  try {
    const [dataResult, routeResult, tgResult] = await Promise.allSettled([api('state'), api('routing'), api('monitor')]);
    if (version !== revision) return;
    if (dataResult.status !== 'fulfilled') throw dataResult.reason;
    state = {...dataResult.value,
      routing:routeResult.status === 'fulfilled' ? routeResult.value : null,
      tg:tgResult.status === 'fulfilled' ? tgResult.value : {phase:'error',message:tgResult.reason.message,saved:false},
    };
    const url = new URL(location.href);
    if (!authRedirecting && url.searchParams.get('session') === 'expired') {
      url.searchParams.delete('session');
      history.replaceState(history.state, '', url);
    }
    render();
    el('error').hidden = true;
    if (manual) notify('状态已刷新');
  } catch (error) {
    if (version !== revision) return;
    el('error').textContent = error.message;
    el('error').hidden = false;
    if (!state) {
      for (const id of ['driveState', 'botState', 'driveSettingState', 'botSettingState', 'tgState', 'tgSettingState', 'proxy-state']) paintState(el(id), '读取失败', 'error');
      el('tgWarning').hidden = true;
      el('routingStatus').textContent = '刷新页面重试';
      el('emptyText').textContent = '任务记录读取失败，请刷新重试。';
    }
  } finally {
    if (version === revision) { refreshing = false; controls(); }
  }
}

async function post(path, payload, button) {
  if (busy) return;
  ++revision;
  refreshing = false;
  busy = true;
  controls();
  const original = button.textContent;
  button.textContent = '处理中…';
  try {
    const result = await api(path, payload);
    if (path === 'submit' && el('text').value.trim() === payload.text) el('text').value = '';
    if (path in services) el(path+'-dialog').close();
    else if (path === 'disconnect') button.closest('dialog')?.close();
    notify(result.message || '已完成');
    await refresh();
  } catch (error) {
    notify(error.message);
  } finally {
    button.textContent = original;
    busy = false;
    controls();
  }
}

const fields = {drive:{cookie:'cookie'}, bot:{token:'token',owner:'owner'}, submit:{text:'text'}};
for (const [path, inputs] of Object.entries(fields)) {
  el(path).addEventListener('submit', event => {
    event.preventDefault();
    if (busy || (path === 'submit' && el('send').disabled)) return;
    const payload = {};
    for (const [key, id] of Object.entries(inputs)) payload[key] = el(id).value.trim();
    if (path in services) clearSecrets();
    if (Object.values(payload).some(value => !value)) return notify('请输入有效内容。');
    post(path, payload, el(path).querySelector('button[type=submit]') || el('send'));
  });
}

for (const service of Object.keys(services)) {
  const dialog = el(service+'-dialog');
  el(service+'-manage').onclick = () => { el(service).hidden = false; dialog.showModal(); };
  dialog.addEventListener('close', () => el(service).reset());
  const button = dialog.querySelector('[data-service]');
  button.onclick = () => {
    if (!busy && confirm(`确定断开 ${services[service]} 并清除对应凭据？再次连接需要重新填写。`)) post('disconnect', {service}, button);
  };
}

el('text').oninput = controls;
el('filter').onchange = () => state && renderTasks();
el('showAll').onclick = () => {
  setHistory(!showHistory);
  if (!showHistory) el('history-heading').scrollIntoView({block:'nearest'});
};
el('refresh').onclick = () => refresh({manual:true});
window.addEventListener('hashchange', () => navigate(true));
window.addEventListener('pagehide', clearSecrets);
window.addEventListener('pageshow', event => { if (event.persisted) refresh(); });
el('drive-manage').onclick = () => el('drive-dialog').showModal();
el('bot-manage').onclick = () => el('bot-dialog').showModal();
el('tgManage').onclick = () => el('tgLoginDialog').showModal();
el('tgRelogin').onclick = async () => {
  el('tgLoginDialog').showModal();
};
document.querySelectorAll('[data-dialog]').forEach(button => {
  const target = el(button.dataset.dialog);
  if (target && button.tagName === 'BUTTON') button.onclick = () => {
    target.showModal();
    if (target.id === 'admin-dialog' || target.id === 'tgLoginDialog') {
      document.dispatchEvent(new CustomEvent('relay:refresh-settings'));
    }
    target.dispatchEvent(new CustomEvent('relay:dialog-open'));
  };
});
el('drive-dialog').addEventListener('close', () => { el('drive').reset(); clearSecrets(); });
el('bot-dialog').addEventListener('close', () => { el('bot').reset(); clearSecrets(); });
navigate(!!location.hash && location.hash !== '#home');
refresh();
setInterval(() => { if (!busy && !refreshing && !document.hidden) refresh(); }, 10000);
