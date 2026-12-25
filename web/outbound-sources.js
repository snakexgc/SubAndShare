import {api, esc, icon, modal, refresh} from './ui.js'

function sourceRow(s, index, all) {
  const name = s.remark || s.host || '订阅源 #' + s.id
  const button = (action, label, glyph, disabled = false) =>
    `<button type="button" class="${glyph ? 'icon' : 'link'}" data-source="${action}" aria-label="${label} · ${esc(name)}" title="${label}" ${disabled ? 'disabled' : ''}>${glyph ? icon(glyph) : label}</button>`
  const time = s.lastUpdated ? '上次更新 ' + new Date(s.lastUpdated * 1000).toLocaleString('zh-CN',{hour12:false}) : '尚未更新'
  return `<li data-id="${s.id}">
    <div class="os-title"><strong>${esc(name)}</strong>
      <span class="${s.enabled ? 'os-on' : 'muted'}">${s.enabled ? '已启用' : '已停用'}</span>
      <span>${s.count} 个出站</span></div>
    <div class="hint">${s.remark && s.host ? esc(s.host) + ' · ' : ''}${esc(s.tagPrefix)} · ${s.prepend ? '手动出站前' : '手动出站后'} · ${time}</div>
    ${s.restricted ? '<p class="hint warning">此源使用了受限地址或不安全选项，请编辑并保存公网地址。</p>' :
        s.hasError ? '<p class="hint warning">上次拉取有异常，请核对订阅地址和面板日志。</p>' : ''}
    <div class="actions">
      ${button('up','上移','arrow',index===0)}${button('down','下移','arrow',index===all.length-1)}
      ${button('Toggle',s.enabled?'停用':'启用','',s.restricted)}
      ${button('Refresh','立即刷新','',s.restricted)}
      ${button('edit','编辑','edit')}${button('delete','删除','trash')}
    </div>
  </li>`
}

function editor(s) {
  return `<div class="form-grid">
    <label class="full">订阅地址<input name="url" type="url" ${s?.host ? '' : 'required'} autocomplete="off" spellcheck="false"
      placeholder="${s?.host ? '留空保留 ' + esc(s.host) + ' 的地址' : 'https://example.com/sub/…'}"></label>
    <p class="hint full">使用公网 HTTP 或 HTTPS 地址。由所选服务器获取订阅并校验证书。</p>
    <label>备注<input name="remark" value="${esc(s?.remark)}" placeholder="便于区分订阅源"></label>
    <label>标签前缀<input name="tagPrefix" value="${esc(s?.tagPrefix)}" placeholder="留空自动分配"></label>
    <label>更新间隔（秒）<input name="updateInterval" type="number" required min="60" max="2147483647" value="${s?.updateInterval ?? 600}"></label>
    <label>User-Agent<input name="userAgent" value="${esc(s?.userAgent)}" placeholder="使用面板默认值"></label>
    <div class="user-options full">
      <label><input type="checkbox" name="enabled" ${s && !s.enabled ? '' : 'checked'}>启用订阅源</label>
      <label><input type="checkbox" name="prepend" ${s?.prepend ? 'checked' : ''}>排在手动出站之前</label>
    </div>
    <p class="hint warning full" data-first ${s?.prepend ? '' : 'hidden'}>首个出站会成为默认出口。置于手动出站前可能改变未命中路由规则的流量去向。</p>
    ${s?.restricted ? '<p class="hint warning full">保存会关闭允许私网和跳过证书校验选项。</p>' : ''}
    <div class="actions full"><button type="button" data-source="preview">${icon('eye')}预览出站</button>
      <span class="hint">仅解析，不保存。最终标签以面板生成为准。</span></div>
    <div class="os-preview full" role="status" hidden></div>
  </div>`
}

export function openOutboundSources(machine, onChanged) {
  const form = modal({title:'出站订阅源', wide:true, submit:'添加订阅源',
    body:'<fieldset class="os-content"></fieldset><div class="os-feedback hint" role="status"></div>'})
  const content = form.querySelector('.os-content')
  const message = form.querySelector('.os-feedback')
  const error = form.querySelector('[role=alert]')
  const back = form.querySelector('footer button')
  const submit = form.querySelector('[type=submit]')
  const request = (act, data={}) => api('outboundSource'+act,{machineId:machine.id,...data})
  let snapshot, view, selected
  function show(next, source) {
    view = next
    selected = source
    error.hidden = true
    message.textContent = ''
    const list = next === 'list'
    const deleting = next === 'delete'
    const title = list ? '出站订阅源' : deleting ? '删除订阅源' : source ? '编辑订阅源' : '添加订阅源'
    form.querySelector('h2').textContent = title + ' · ' + machine.name
    back.textContent = list ? '关闭' : '返回列表'
    back.dataset.action = list ? 'dismiss' : ''
    submit.textContent = list ? '添加订阅源' : deleting ? '确认删除' : '保存订阅源'
    submit.className = deleting ? 'danger' : 'primary'
    if (list) {
      const items = snapshot?.items || []
      content.innerHTML = `<div class="os-tools"><strong>${snapshot ? items.length + ' 个订阅源' : '订阅源列表'}</strong>
        <button type="button" class="link" data-source="reload">${icon('refresh')}刷新列表</button></div>
        <p class="hint">3x-ui 按设定间隔拉取。修改或刷新后会自动应用出站变更，调整顺序可能改变默认出口。</p>
        ${items.length ? `<ul>${items.map(sourceRow).join('')}</ul>` : snapshot ? '<p class="os-empty muted">此服务器还没有出站订阅源</p>' : ''}`
    } else if (deleting) {
      content.innerHTML = `<p class="confirm-text">确定从该服务器删除「${esc(source.remark || source.host || '#'+source.id)}」吗？该源的 ${source.count} 个出站将被移除。仍有链路或路由引用时，系统会阻止删除。</p>`
    } else {
      content.innerHTML = editor(source)
      form.elements.url.focus()
    }
    content.parentElement.scrollTop = 0
  }
  async function run(operation) {
    if (form.hasAttribute('aria-busy')) return
    form.setAttribute('aria-busy','true')
    error.hidden = true
    content.disabled = back.disabled = submit.disabled = true
    message.classList.remove('warning')
    message.textContent = '正在处理…'
    try {
      const result = await operation()
      message.textContent = result || ''
    } catch (e) {
      error.textContent = e.message
      error.hidden = false
      if (message.textContent === '正在处理…') message.textContent = ''
    } finally {
      content.disabled = back.disabled = false
      submit.disabled = !snapshot
      form.removeAttribute('aria-busy')
    }
  }
  async function reload() {
    const data = await request('List').catch(err => {
      if (!form.isConnected) throw err
      return request('List')
    })
    if (!form.isConnected) return
    snapshot = data
    show('list')
  }
  function params(item) { return {id:item?.id || 0, version:snapshot.version} }
  async function change(action, data) {
    const result = await request(action,data)
    if (!form.isConnected) return
    if (result.pending) {
      form.closest('dialog').addEventListener('close', () => refresh(true).catch(()=>{}), {once:true})
    }
    // Do not leave a submitted creation form open if fetching the updated list fails.
    snapshot = null
    show('list')
    const status = result.warning || '操作已完成'
    message.classList.toggle('warning', !!result.warning)
    message.textContent = status
    const [, changed] = await Promise.all([reload(), Promise.resolve().then(onChanged).catch(()=>false)])
    if (changed !== false) return status
    message.classList.add('warning')
    return status + ' 暂时无法读取最新出站列表。'
  }
  function draft() {
    const f = form.elements
    return {...params(selected),input:{
      remark:f.remark.value.trim(), url:f.url.value.trim(), tagPrefix:f.tagPrefix.value.trim(),
      userAgent:f.userAgent.value.trim(), updateInterval:f.updateInterval.valueAsNumber,
      enabled:f.enabled.checked, prepend:f.prepend.checked
    }}
  }
  form.onsubmit = event => {
    event.preventDefault()
    if (submit.disabled) return
    if (view === 'list') show('edit')
    else if (view === 'delete') run(()=>change('Delete',params(selected)))
    else {
      const data = draft()
      run(()=>change('Save',data))
    }
  }
  form.oninput = () => {
    if (view !== 'edit') return
    content.querySelector('[data-first]').hidden = !form.elements.prepend.checked
    content.querySelector('.os-preview').hidden = true
  }
  back.onclick = event => {
    if (view === 'list') return
    event.stopPropagation()
    show('list')
  }
  form.addEventListener('click', event => {
    const b = event.target.closest('[data-source]')
    if (!b || b.disabled || form.hasAttribute('aria-busy')) return
    const op = b.dataset.source
    if (op === 'reload') return run(reload)
    if (op === 'preview') {
      if (!form.reportValidity()) return
      const data = draft()
      return run(async()=>{
        const {items} = await request('Preview',data)
        const box = content.querySelector('.os-preview')
        box.innerHTML = `<strong>解析到 ${items?.length || 0} 个出站</strong>` +
          (items || []).map(i=>`<p>${esc(i.tag)} <span class="muted">${esc(i.protocol)}</span></p>`).join('')
        box.hidden = false
        box.scrollIntoView({block:'nearest'})
      })
    }
    const item = snapshot.items.find(i=>i.id===Number(b.closest('li').dataset.id))
    if (op==='edit' || op==='delete') return show(op,item)
    if (op==='up' || op==='down') return run(()=>change('Move',{...params(item),dir:op}))
    run(()=>change(op,params(item)))
  })
  show('list')
  run(reload)
}
