'use strict';
(() => {
  const list = el('routingGroups'), editor = el('routingDialog'), form = el('routingForm');
  const groups = {share:'115 分享',ed2k:'ED2K',magnet:'磁力'};
  const save = el('routingSave');
  let config = null, currentKind = '', working = false, dirty = false, folderTarget = null, generation = 0;
  const active = () => !el('settings').hidden;

  function setStatus(text) { el('routingStatus').textContent = text; }
  function report(text = '') {
    el('routingError').textContent = text;
    el('routingError').hidden = !text;
  }
  function render(configData = state?.routing) {
    if (!configData) { config = null; list.replaceChildren(); setStatus('配置读取失败'); return; }
    config = structuredClone(configData);
    list.replaceChildren();
    for (const [kind, name] of Object.entries(groups)) {
      const row = el('routingGroup').content.firstElementChild.cloneNode(true);
      row.id = 'route-' + kind;
      row.dataset.kind = kind;
      row.querySelector('h3').textContent = name;
      updateRow(row, config[kind]);
      list.append(row);
    }
    setStatus('目录和分流规则');
  }
  function updateRow(row, data) {
    row.querySelector('.route-current').textContent = `默认 CID ${data.folder}`;
    row.querySelector('.route-summary').textContent = `${data.rules.length} 条关键词规则`;
    row.querySelector('.route-edit').disabled = working;
  }
  function mark() {
    dirty = true;
    save.disabled = working;
    setStatus('有未保存的修改');
  }
  function addRule(rule = {keyword:'',folder:''}) {
    const row = el('routingRule').content.firstElementChild.cloneNode(true);
    row.querySelector('[name=keyword]').value = rule.keyword;
    row.querySelector('[name=folder]').value = rule.folder;
    return row;
  }
  function open(kind) {
    if (!config || working) return notify('目录设置尚未读取，请刷新后重试。');
    currentKind = kind;
    dirty = false;
    report();
    const group = config[kind];
    el('routing-title').textContent = `${groups[kind]}保存目录`;
    el('route-folder').value = group.folder;
    const rules = el('route-rules');
    rules.replaceChildren(...group.rules.map(addRule));
    save.disabled = true;
    setStatus('目录和分流规则');
    editor.showModal();
  }
  list.addEventListener('click', event => {
    const button = event.target.closest('.route-edit');
    if (button) open(button.closest('[data-kind]').dataset.kind);
  });
  form.addEventListener('input', event => {
    event.target.setCustomValidity('');
    report();
    mark();
  });
  form.addEventListener('click', event => {
    const button = event.target.closest('button');
    if (!button || working) return;
    const row = button.closest('.route-rule');
    if (button.matches('.route-browse')) return browse(row ? row.querySelector('[name=folder]') : el('route-folder'));
    if (button.matches('.route-add')) {
      const newRow = addRule();
      el('route-rules').append(newRow);
      newRow.querySelector('[name=keyword]').focus();
      mark();
    } else if (button.matches('.route-delete')) {
      row.remove();
      mark();
    } else if (button.matches('.route-up') && row.previousElementSibling) {
      row.previousElementSibling.before(row);
      mark();
    } else if (button.matches('.route-down') && row.nextElementSibling) {
      row.nextElementSibling.after(row);
      mark();
    }
  });
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (working || !config || !currentKind) return;
    const folder = el('route-folder');
    folder.setCustomValidity('');
    if (!folder.reportValidity()) return;
    const rules = [], seen = new Set();
    for (const row of el('route-rules').querySelectorAll('.route-rule')) {
      const keyword = row.querySelector('[name=keyword]'), cid = row.querySelector('[name=folder]');
      const normalized = keyword.value.trim().toLowerCase();
      const issue = !normalized ? '请填写关键词。' : seen.has(normalized) ? '同一类的关键词不能重复。' : [...keyword.value.trim()].length > 100 ? '关键词最多 100 字。' : '';
      keyword.setCustomValidity(issue);
      cid.setCustomValidity('');
      if (issue) { report(issue); keyword.reportValidity(); return; }
      if (!cid.reportValidity()) return;
      seen.add(normalized);
      rules.push({keyword:keyword.value.trim(),folder:cid.value.trim()});
    }
    const updated = structuredClone(config);
    updated[currentKind] = {folder:folder.value.trim(),rules};
    working = true;
    save.disabled = true;
    save.textContent = '保存中…';
    try {
      const result = await api('routing',updated);
      config = updated;
      if (state) state.routing = structuredClone(config);
      updateRow(document.getElementById('route-'+currentKind), config[currentKind]);
      dirty = false;
      editor.close('saved');
      notify(result.message || '目录已保存。');
    } catch (error) {
      report(error.message);
    } finally {
      working = false;
      save.textContent = '保存目录';
      save.disabled = !dirty;
    }
  });
  editor.addEventListener('cancel', event => {
    if (dirty && !confirm('放弃尚未保存的目录和关键词修改？')) event.preventDefault();
  });
  document.addEventListener('relay:beforeNavigate', event => {
    if (!editor.open || !dirty) return;
    if (!confirm('保存目录和关键词有未保存的修改。放弃并切换页面？')) event.preventDefault();
    else { dirty = false; editor.close('navigate'); }
  });
  editor.addEventListener('close', () => {
    if (dirty) { dirty = false; notify('已放弃未保存的修改。'); }
    currentKind = '';
    el('directoryHeading').focus();
  });

  const picker = el('folderPicker'), path = el('folderPath'), items = el('folderList');
  const message = el('folderMessage'), choose = el('folderChoose'), more = el('folderMore');
  let currentPage = null;
  function folderButton(item, breadcrumb = false) {
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = item.name || item.id;
    button.title = `CID：${item.id}`;
    button.classList.toggle('breadcrumb', breadcrumb);
    button.onclick = () => fetchFolders(item.id);
    return button;
  }
  async function fetchFolders(cid, offset = 0) {
    const ticket = ++generation;
    items.inert = path.inert = true;
    choose.disabled = more.disabled = true;
    message.textContent = '正在读取 115 目录…';
    try {
      const result = await api('folders', {cid:String(cid),offset});
      if (ticket !== generation) return;
      if (!offset) {
        const crumbs = [...result.path];
        if (crumbs[0]?.id !== '0') crumbs.unshift({id:'0',name:'根目录'});
        path.replaceChildren(...crumbs.map(item => folderButton(item, true)));
        items.replaceChildren();
        el('folderScroll').scrollTop = 0;
      }
      for (const item of result.items) items.append(folderButton(item));
      currentPage = result;
      more.hidden = result.next == null;
      message.textContent = `${!items.childElementCount && more.hidden ? '没有子文件夹 · ' : ''}当前 CID：${result.cid}`;
    } catch (error) {
      if (ticket === generation) message.textContent = error.message;
    } finally {
      if (ticket === generation) {
        items.inert = path.inert = false;
        more.disabled = false;
        choose.disabled = !currentPage;
      }
    }
  }
  function browse(input) {
    folderTarget = input;
    currentPage = null;
    items.replaceChildren();
    path.replaceChildren();
    more.hidden = choose.disabled = true;
    picker.showModal();
    if (!state?.drive) {
      message.textContent = '请先连接 115，或取消后手动填写 CID。';
      return;
    }
    fetchFolders('0');
  }
  more.onclick = () => currentPage && fetchFolders(currentPage.cid,currentPage.next);
  choose.onclick = () => {
    if (!folderTarget || !currentPage) return;
    folderTarget.value = String(currentPage.cid);
    folderTarget.dispatchEvent(new Event('input',{bubbles:true}));
    requestClose(picker);
  };
  picker.addEventListener('close', () => { ++generation; folderTarget = currentPage = null; items.replaceChildren(); path.replaceChildren(); });
  document.addEventListener('relay:state', () => {
    if (dirty) {
      setStatus('有未保存的修改；保留当前编辑');
      return;
    }
    render();
    if (editor.open && currentKind && state.routing) {
      config = structuredClone(state.routing);
      el('route-folder').value = config[currentKind].folder;
      el('route-rules').replaceChildren(...config[currentKind].rules.map(addRule));
    }
  });
  document.addEventListener('relay:beforeNavigate', event => {
    if (!editor.open || !dirty) return;
    if (!confirm('保存目录有未保存的修改。放弃并切换页面？')) event.preventDefault();
    else { dirty = false; save.disabled = true; editor.close('page-change'); }
  });
  document.addEventListener('relay:navigate', () => {
    if (!active()) {
      if (picker.open) requestClose(picker);
      if (editor.open && !dirty) editor.close('page-change');
    } else render();
  });
  el('refresh').addEventListener('click', () => {
    if (!active() || !state) return;
    if (dirty) return notify('请先完成或放弃当前目录修改。');
    api('routing').then(data => { if (!dirty) { config = data; state.routing = structuredClone(data); render(); } }).catch(error => notify(error.message));
  });
  render();
})();
