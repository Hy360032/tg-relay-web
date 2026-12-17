'use strict';
const el = id => document.getElementById(id);
const services = {drive:'115 网盘', bot:'Telegram Bot'};
const kinds = {share:'分享转存', magnet:'磁力下载', ed2k:'ed2k 下载', forward:'消息转发'};
const states = {pending:'处理中', success:'成功', failed:'失败'};
const localTime = new Intl.DateTimeFormat('zh-CN', {
  year:'numeric', month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit', second:'2-digit', hourCycle:'h23'
});
let state, busy = false, revision = 0, timer, refreshing = false;
let authRedirecting = false, signingOut = false;

function clearSecrets() {
  el('cookie').value = el('token').value = '';
}
const links = [...document.querySelectorAll('nav a')];
const panels = [...document.querySelectorAll('#settings .settings details')];
function drawer(open) {
  el('rail').classList.toggle('visible', open);
  el('shade').hidden = !open;
  el('menu').setAttribute('aria-expanded', String(open));
}
function navigate() {
  const active = links.find(a => a.hash === location.hash) || links[0];
  const key = active.hash.slice(1);
  const settings = ['settings','account','telegram'].includes(key);
  el('settings').hidden = !settings;
  el('monitor').hidden = key !== 'monitor';
  el('directory').hidden = key !== 'directory';
  el('admin').hidden = key !== 'admin';
  el('home').hidden = !['home','history'].includes(key);
  document.querySelector('.workspace').hidden = key === 'history';
  links.forEach(a => a.removeAttribute('aria-current'));
  active.setAttribute('aria-current','page');
  active.parentElement.open = true;
  el('title').textContent = active.textContent;
  document.title = `${active.textContent} · 云递`;
  panels.forEach(p => p.open = p.id === key);
  drawer(false);
  clearSecrets();
  controls();
  window.scrollTo(0,0);
}
el('menu').onclick = () => drawer(true);
el('shade').onclick = () => drawer(false);
links.forEach(a => a.onclick = () => { if (a.hash === location.hash) navigate(); });
const query = el('query'), results = el('results');
function search() {
  const term = query.value.trim().toLowerCase();
  results.replaceChildren();
  for (const a of links) {
    if (!(a.textContent+' '+a.dataset.tags).toLowerCase().includes(term)) continue;
    const hit = a.cloneNode(true);
    hit.removeAttribute('aria-current');
    hit.onclick = () => {
      query.value = '';
      query.blur();
      results.hidden = true;
      if (hit.hash === location.hash) navigate();
    };
    results.append(hit);
  }
  if (!results.childElementCount) results.textContent = '未找到匹配的功能';
  results.hidden = false;
}
query.onfocus = query.oninput = search;
query.onkeydown = e => {
  if (e.key === 'Enter') results.querySelector('a')?.click();
  if (e.key === 'ArrowDown') { e.preventDefault(); results.querySelector('a')?.focus(); }
};
document.addEventListener('keydown', e => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
    e.preventDefault(); drawer(false); query.focus(); search();
  }
  if (e.key === 'Escape') { drawer(false); results.hidden = true; query.blur(); }
});
for (const event of ['click','focusin']) document.addEventListener(event, e => {
  if (!e.target.closest('.search')) results.hidden = true;
});
panels.forEach(p => p.ontoggle = () => {
  if (p.open) {
    panels.forEach(other => { if (p !== other) other.open = false; });
    if (location.hash !== '#settings') {
      history.replaceState(null,'','#'+p.id);
      const current = links.find(a => a.hash === location.hash);
      links.forEach(a => a.removeAttribute('aria-current'));
      current.setAttribute('aria-current','page');
      el('title').textContent = current.textContent;
      document.title = `${current.textContent} · 云递`;
    }
  } else {
    const secret = p.querySelector('input[type=password]');
    if (secret) secret.value = '';
  }
  controls();
});
function primaryAction() {
  if (!el('directory').hidden) return ['保存修改','save-icon',() => el('routingSave').click()];
  if (!el('monitor').hidden) return ['保存修改','save-icon',() => el('tgSave').click()];
  if (!el('admin').hidden) return ['保存修改','save-icon',() => el('admin-form').requestSubmit()];
  if (el('settings').hidden) return location.hash === '#history' ? ['刷新记录','reload',refresh] : ['接入设置','sliders',() => location.hash='settings'];
  const form = document.querySelector('#settings details[open] form:not([hidden])');
  if (!form) return ['刷新状态','reload',refresh];
  return [form.id==='bot'?'连接机器人':'连接网盘','save-icon',() => form.requestSubmit()];
}
el('action').onclick = () => primaryAction()[2](true);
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
  if (data) Object.assign(options, {method:'POST', headers:{'Content-Type':'application/json','X-Relay':'1'}, body:JSON.stringify(data)});
  let response, result;
  try {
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
    let message = typeof result?.detail === 'string' ? result.detail : `请求失败 (${response.status})，请检查输入。`;
    const secrets = [data?.cookie, data?.token, data?.password, data?.api_id, data?.api_hash, data?.current_password, data?.new_password];
    for (const secret of secrets.filter(Boolean).map(String).sort((a,b) => b.length - a.length)) message = message.replaceAll(secret,'***');
    throw new Error(message);
  }
  return result;
}
function renderTasks() {
  const filter = el('filter').value;
  const rows = state.tasks.filter(t => !filter || t.state === filter);
  const fragment = document.createDocumentFragment();
  for (const t of rows) {
    const tr = document.createElement('tr');
    tr.className = t.state;
    const date = new Date(t.time);
    const timestamp = Number.isNaN(date.getTime()) ? '—' : localTime.format(date);
    const fields = [timestamp, kinds[t.kind] || t.kind, t.source === 'channel' ? '频道' : t.source === 'web' ? '工作台' : '机器人', states[t.state] || t.state, t.message || '—'];
    for (const field of fields) {
      const td = document.createElement('td');
      td.textContent = field;
      tr.append(td);
    }
    fragment.append(tr);
  }
  el('tasks').replaceChildren(fragment);
  el('emptyText').parentElement.hidden = rows.length > 0;
  el('emptyText').textContent = filter ? '没有符合该状态的任务' : '暂无任务。提交链接后，可在这里查看处理结果。';
}
function controls() {
  document.querySelectorAll('#home form button,#settings form button,.remove,#action,#refresh').forEach(b => b.disabled = busy);
  if (!el('monitor').hidden) el('action').disabled = el('tgSave').disabled;
  const [title, icon] = primaryAction();
  el('action').querySelector('span').textContent = title;
  el('action').querySelector('use').setAttribute('href','#'+icon);
  if (!el('directory').hidden) el('action').disabled = el('routingSave').disabled;
  if (!el('admin').hidden) el('action').disabled = el('admin-save').disabled;
  el('send').disabled = busy || !state?.drive || !el('text').value.trim();
}
function render() {
  el('storageMode').textContent = state.persistent ? '已开启加密保存。服务重启后自动恢复连接，主动断开会删除对应凭据。' : '仅内存登录。服务重启后需重新连接 115 和机器人。';
  for (const service of Object.keys(services)) {
    const name = state[service];
    const label = el(service+'State');
    label.textContent = name ? '已连接' : '未连接';
    label.classList.toggle('on', !!name);
    const saved = state.saved?.includes(service);
    el(service+'Name').textContent = name || state.recovery?.[service] || '未连接';
    el(service).hidden = !!name;
    const remove = document.querySelector(`[data-service="${service}"]`);
    remove.hidden = !name && !saved;
    remove.textContent = !name && saved ? '清除已存凭据' : '断开连接';
    remove.parentElement.classList.toggle('saved-error',!!saved && !name);
  }
  el('botInfo').textContent = [state.bot && state.owner && `用户 ID：${state.owner}`, state.status].filter(Boolean).join(' · ');
  el('hint').textContent = !state.drive ? '请先连接 115 网盘，再提交任务。' : !state.bot ? '可直接提交链接，也可接入机器人。' : state.status;
  renderTasks();
  controls();
}
async function refresh(manual = false) {
  const version = ++revision;
  refreshing = true;
  try {
    const data = await api('state');
    if (version !== revision) return;
    state = data;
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
      for (const id of ['driveState','botState','driveName','botName','emptyText']) el(id).textContent = '读取失败';
    }
  } finally {
    if (version === revision) refreshing = false;
  }
}
async function post(path, payload, button) {
  if (busy) return;
  ++revision;
  refreshing = false;
  busy = true;
  controls();
  const original = [...button.childNodes];
  button.textContent = '处理中…';
  try {
    const result = await api(path, payload);
    if (path === 'submit' && el('text').value.trim() === payload.text) el('text').value = '';
    notify(result.message || '已完成');
    await refresh();
  } catch (error) {
    notify(error.message);
  } finally {
    button.replaceChildren(...original);
    busy = false;
    controls();
  }
}
const fields = {drive:{cookie:'cookie'},bot:{token:'token',owner:'owner'},submit:{text:'text'}};
for (const [path, inputs] of Object.entries(fields)) {
  el(path).addEventListener('submit', event => {
    event.preventDefault();
    if (busy) return;
    const payload = {};
    for (const [key, id] of Object.entries(inputs)) payload[key] = el(id).value.trim();
    if (path === 'drive' || path === 'bot') clearSecrets();
    if (Object.values(payload).includes('')) return notify('请输入有效内容。');
    post(path, payload, el(path).querySelector('button'));
  });
}
document.querySelectorAll('[data-service]').forEach(button => {
  const service = button.dataset.service;
  button.onclick = () => {
    if (confirm(`确定断开 ${services[service]} 并清除对应凭据？再次连接需要重新填写。`)) post('disconnect',{service},button);
  };
});
el('text').oninput = controls;
el('filter').onchange = () => state && renderTasks();
el('refresh').onclick = () => {drawer(false);if (el('monitor').hidden && el('directory').hidden && el('admin').hidden) refresh(true);};
window.addEventListener('hashchange',navigate);
window.addEventListener('pagehide',clearSecrets);
window.addEventListener('pageshow',event => { if (event.persisted) refresh(); });
navigate();
refresh();
setInterval(() => { if (!busy && !refreshing && !document.hidden && !el('home').hidden) refresh(); }, 10000);
