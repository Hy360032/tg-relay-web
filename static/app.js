'use strict';
const el = id => document.getElementById(id);
const services = {drive:'115 网盘', bot:'Telegram Bot'};
const kinds = {share:'分享转存', magnet:'磁力下载', ed2k:'ed2k 下载'};
const states = {pending:'处理中', success:'成功', failed:'失败'};
const localTime = new Intl.DateTimeFormat('zh-CN', {
  year:'numeric', month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit', second:'2-digit', hourCycle:'h23'
});
let state, busy = false, revision = 0, timer, folderDirty = false, refreshing = false;

function clearSecrets() {
  el('cookie').value = el('token').value = '';
}
function navigate() {
  const settings = location.hash === '#settings';
  el('settings').hidden = !settings;
  el('home').hidden = settings;
  document.querySelectorAll('nav a').forEach(a => {
    if (a.hash === (settings ? '#settings' : '#home')) {
      a.setAttribute('aria-current', 'page');
      document.title = `${a.textContent} · 云递`;
    } else a.removeAttribute('aria-current');
  });
  clearSecrets();
  window.scrollTo(0,0);
}
function notify(text) {
  clearTimeout(timer);
  el('notice').textContent = text;
  el('notice').hidden = false;
  timer = setTimeout(() => el('notice').hidden = true, 5000);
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
    let message = typeof result.detail === 'string' ? result.detail : `请求失败 (${response.status})，请检查输入。`;
    for (const secret of [data?.cookie, data?.token]) if (secret) message = message.replaceAll(secret,'***');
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
    const fields = [timestamp, kinds[t.kind] || t.kind, t.source === 'web' ? '工作台' : '机器人', states[t.state] || t.state, t.message || '—'];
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
  document.querySelectorAll('button').forEach(b => b.disabled = busy);
  el('folder').querySelector('button').disabled = busy || !state;
  el('send').disabled = busy || !state?.drive || !el('text').value.trim();
}
function render() {
  for (const service of Object.keys(services)) {
    const name = state[service];
    const label = el(service+'State');
    label.textContent = name ? '已连接' : '未连接';
    label.classList.toggle('on', !!name);
    el(service+'Name').textContent = name || '未连接';
    el(service).hidden = !!name;
    document.querySelector(`[data-service="${service}"]`).hidden = !name;
  }
  el('botInfo').textContent = [state.bot && state.owner && `用户 ID：${state.owner}`, state.status].filter(Boolean).join(' · ');
  el('hint').textContent = !state.drive ? '请先连接 115 网盘，再提交任务。' : !state.bot ? '可直接提交链接，也可接入机器人。' : state.status;
  const folder = String(state.folder || '0');
  el('destination').textContent = folder === '0' ? '115 根目录' : `目录 ID：${folder}`;
  if (!folderDirty && document.activeElement !== el('folderId')) el('folderId').value = folder;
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
    render();
    el('error').hidden = true;
    if (manual) notify('状态已刷新');
  } catch (error) {
    if (version !== revision) return;
    el('error').textContent = error.message;
    el('error').hidden = false;
    if (!state) {
      for (const id of ['driveState','botState','driveName','botName','destination','emptyText']) el(id).textContent = '读取失败';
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
    if (path === 'folder' && el('folderId').value === payload.folder) folderDirty = false;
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
const fields = {drive:{cookie:'cookie'},bot:{token:'token',owner:'owner'},folder:{folder:'folderId'},submit:{text:'text'}};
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
    if (confirm(`确定断开 ${services[service]}？再次连接需要重新填写凭据。`)) post('disconnect',{service},button);
  };
});
el('folderId').oninput = () => folderDirty = true;
el('text').oninput = controls;
el('filter').onchange = () => state && renderTasks();
el('refresh').onclick = () => refresh(true);
window.addEventListener('hashchange',navigate);
window.addEventListener('pagehide',clearSecrets);
navigate();
refresh();
setInterval(() => { if (!busy && !refreshing && !document.hidden && el('settings').hidden) refresh(); }, 10000);
