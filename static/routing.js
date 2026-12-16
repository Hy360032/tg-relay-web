'use strict';
(() => {
  const page = el('directory'), groups = el('routingGroups'), form = el('routingForm');
  const types = {share:'115 分享', ed2k:'ED2K', magnet:'磁力链'};
  let loaded = false, dirty = false, working = false;

  function error(text = '') {
    el('routingError').hidden = !text;
    el('routingError').textContent = text;
  }
  function sync() {
    el('routingSave').disabled = working || !loaded;
    groups.inert = working;
    if (!page.hidden) el('action').disabled = el('routingSave').disabled;
    el('routingStatus').textContent = working ? '正在处理…' : !loaded ? '请刷新重试' : dirty ? '有未保存的修改' : '三类目录与规则一起保存。';
  }
  function mark() { dirty = true; sync(); }
  function update(group) {
    const rows = [...group.querySelectorAll('.route-rule')];
    group.querySelector('small').textContent = `默认 CID：${group.querySelector('.route-default').value || '未填写'} · ${rows.length} 条分流规则`;
    group.querySelector('.route-add').disabled = rows.length >= 100;
    rows.forEach((row,i) => {
      row.querySelector('.route-up').disabled = !i;
      row.querySelector('.route-down').disabled = i === rows.length - 1;
    });
  }
  function add(group, rule = {keyword:'',folder:''}) {
    const row = el('routingRule').content.firstElementChild.cloneNode(true);
    row.querySelector('[name=folder]').value = rule.folder;
    row.querySelector('[name=keyword]').value = rule.keyword;
    group.querySelector('.route-rules').append(row);
    return row;
  }
  function render(config) {
    const fragment = document.createDocumentFragment();
    for (const [type,label] of Object.entries(types)) {
      const group = el('routingGroup').content.firstElementChild.cloneNode(true);
      group.id = 'route-' + type;
      group.querySelector('b').textContent = label + '保存目录';
      group.querySelector('.route-default').value = config[type].folder;
      config[type].rules.forEach(rule => add(group,rule));
      update(group);
      fragment.append(group);
    }
    groups.replaceChildren(fragment);
  }
  groups.oninput = event => {
    event.target.setCustomValidity('');
    if (event.target.matches('.route-default')) update(event.target.closest('details'));
    mark();
  };
  groups.onclick = event => {
    const button = event.target.closest('button');
    if (!button || working) return;
    const group = button.closest('details'), row = button.closest('.route-rule');
    if (button.matches('.route-browse')) return browse((row || group).querySelector('[name=folder]'));
    if (button.matches('.route-add')) add(group).querySelector('[name=keyword]').focus();
    else if (button.matches('.route-delete')) row.remove();
    else if (button.matches('.route-up')) row.previousElementSibling.before(row);
    else if (button.matches('.route-down')) row.nextElementSibling.after(row);
    update(group); mark();
  };
  function validate(input, reason = '') {
    input.value = input.value.trim();
    input.setCustomValidity(reason);
    if (input.checkValidity()) return true;
    input.closest('details').open = true;
    input.scrollIntoView({block:'center'});
    input.reportValidity();
    return false;
  }
  form.onsubmit = async event => {
    event.preventDefault();
    if (!loaded || working) return;
    const config = {};
    for (const type of Object.keys(types)) {
      const group = el('route-'+type), folder = group.querySelector('.route-default');
      if (!validate(folder)) return;
      const rules = [], seen = new Set();
      for (const row of group.querySelectorAll('.route-rule')) {
        const keyword = row.querySelector('[name=keyword]'), cid = row.querySelector('[name=folder]');
        const key = keyword.value.trim().toLowerCase();
        if (!validate(keyword, seen.has(key) ? '同类关键词不能重复' : [...keyword.value.trim()].length > 100 ? '关键词最多 100 字' : '') || !validate(cid)) return;
        seen.add(key);
        rules.push({keyword:keyword.value, folder:cid.value});
      }
      config[type] = {folder:folder.value,rules};
    }
    working = true; sync(); error();
    try {
      const result = await api('routing',config);
      dirty = false;
      notify(result.message);
    } catch (err) { error(err.message); notify(err.message); }
    finally { working = false; sync(); }
  };
  async function load(manual = false) {
    if (working || page.hidden || dirty && (!manual || !confirm('放弃尚未保存的分流设置并刷新？'))) return;
    working = true; sync(); error();
    try {
      render(await api('routing'));
      loaded = true; dirty = false;
      if (manual) notify('保存目录已刷新');
    } catch (err) { error(err.message); }
    finally { working = false; sync(); }
  }

  const picker = el('folderPicker'), path = el('folderPath'), list = el('folderList');
  const message = el('folderMessage'), choose = el('folderChoose'), more = el('folderMore');
  let target, current, generation = 0;
  function folderButton(item) {
    const button = document.createElement('button');
    button.textContent = item.name || item.id;
    button.title = `CID：${item.id}`;
    button.onclick = () => fetchFolders(item.id);
    return button;
  }
  async function fetchFolders(cid,offset = 0) {
    const ticket = ++generation;
    list.inert = path.inert = choose.disabled = more.disabled = true;
    message.textContent = '正在读取 115 目录…';
    try {
      const data = await api('folders',{cid:String(cid),offset});
      if (ticket !== generation) return;
      if (offset === 0) {
        const parts = [...data.path];
        if (parts[0]?.id !== '0') parts.unshift({id:'0',name:'根目录'});
        path.replaceChildren(...parts.map(folderButton));
        list.replaceChildren();
        el('folderScroll').scrollTop = 0;
      }
      for (const item of data.items) list.append(folderButton(item));
      current = data;
      more.hidden = data.next == null;
      message.textContent = `${!list.childElementCount && more.hidden ? '没有子文件夹 · ' : ''}当前 CID：${data.cid}`;
    } catch (err) {
      if (ticket === generation) message.textContent = err.message;
    } finally {
      if (ticket === generation) {
        list.inert = path.inert = more.disabled = false;
        choose.disabled = !current;
      }
    }
  }
  function browse(input) {
    target = input; current = null;
    path.replaceChildren(); list.replaceChildren();
    more.hidden = choose.disabled = true;
    picker.showModal();
    if (state && !state.drive) {
      message.textContent = '请先在「115 账号配置」连接网盘，或取消后手动填写 CID。';
      return;
    }
    fetchFolders('0');
  }
  more.onclick = () => fetchFolders(current.cid,current.next);
  choose.onclick = () => {
    target.value = current.cid;
    target.dispatchEvent(new Event('input',{bubbles:true}));
    picker.close();
  };
  el('folderCancel').onclick = () => picker.close();
  picker.onclose = () => { ++generation; current = target = null; list.replaceChildren(); path.replaceChildren(); };
  el('refresh').addEventListener('click', () => load(true));
  window.addEventListener('hashchange', () => { if (picker.open) picker.close(); load(); });
  window.addEventListener('beforeunload', event => { if (dirty) {event.preventDefault();event.returnValue='';} });
  load();
})();
