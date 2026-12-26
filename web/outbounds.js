import {api, state, on, modal, toast, esc, icon, size, confirmAction, refresh} from './ui.js'
import {serverFolders} from './server-folders.js'
import {renderJSON} from './json-code.js'
import {openOutboundForm} from './outbound-form.js'
import {openOutboundSources} from './outbound-sources.js'

const filters = {q:'', server:'', origin:''}
const folders = serverFolders('ob', '出站', 6, () => filters.q.trim() || filters.origin || filters.server)
let mode = 'tcp'

on('openOB', button => {
  Object.assign(filters, {q:'', server:button.dataset.id, origin:''})
  folders.resetSearch()
  location.hash = 'outbounds'
})

const typeNames = {freedom:'直连', blackhole:'阻断', dns:'DNS', loopback:'回环', shadowsocks:'Shadowsocks'}
const protocol = o => Object.hasOwn(typeNames, o.protocol) ? typeNames[o.protocol] : o.protocol.toUpperCase()
const describe = o => o.addresses?.join('、') || ({freedom:'直接连接', blackhole:'阻断流量', dns:'DNS 解析', loopback:'返回入站'})[o.protocol] || '—'

export function renderOutbounds() {
  if (!state.machines.length) return `<section class="card"><div class="empty">${icon('server')}
    <h3>暂无服务器</h3><p class="muted">添加服务器后，系统会自动读取已有出站。</p>
    <button class="link" data-action="create">添加服务器</button></div></section>`
  if (!state.machines.some(m => m.id === filters.server)) filters.server = ''
  return `<section id="ob-browser" class="card">
    <div class="toolbar">
      <div class="search">${icon('search')}<input type="search" name="q" placeholder="搜索服务器、出站或地址"
        aria-label="搜索出站" value="${esc(filters.q)}"></div>
      <select name="server" id="ob-machine" aria-label="按服务器筛选">
        <option value="">全部服务器</option>${state.machines.map(m =>
          `<option value="${esc(m.id)}" ${m.id === filters.server ? 'selected' : ''}>${esc(m.name)}</option>`).join('')}
      </select>
      <select name="origin" id="ob-origin" aria-label="筛选出站来源">
        <option value="">全部来源</option>
        <option value="manual" ${filters.origin === 'manual' ? 'selected' : ''}>手动配置</option>
        <option value="relay" ${filters.origin === 'relay' ? 'selected' : ''}>中转出站</option>
        <option value="sub" ${filters.origin === 'sub' ? 'selected' : ''}>订阅出站</option>
      </select>
      <select id="ob-mode" aria-label="测试方式" title="测试方式">${[['tcp','TCP 测试'],['http','HTTP 测试'],['real','真实延迟']].map(([id, name]) =>
        `<option value="${id}" ${mode === id ? 'selected' : ''}>${name}</option>`).join('')}</select>
      <div id="ob-overview"></div>
    </div>
    <div id="ob-result"></div>
  </section>
  <p class="hint ob-note">每台服务器独立排序，调整首位可能改变默认出口。订阅出站由订阅源更新。测试全部和重置流量仅作用于所在服务器，包含被筛选隐藏的出站。</p>`
}

function directory({group:g, machine:m, rows}) {
  const {data, error, testing, more, results} = g
  const key = 'ob-rows-' + g.index
  const manual = data?.rows.filter(o => !o.subscribed && !o.managed).length || 0
  const button = (action, glyph, label, disabled = false, attrs = '') =>
    `<button type="button" data-ob="${action}" class="link" aria-label="${label} · ${esc(m.name)}"
      ${disabled ? 'disabled' : ''} ${attrs}>${icon(glyph)}${label}</button>`
  let tools = button('sources','link','订阅源')
  if (error) tools += button('retry','refresh','重试')
  if (data) {
    tools += button('testAll','pulse',testing ? '测试中…' : '测试全部',testing || !data.rows.some(o => o.testable))
    tools += button('add','plus','添加出站')
    tools += button('more','chevron','更多',false,`aria-expanded="${more}" aria-controls="${key}-more"`)
  }
  const extras = data ? `<div class="ob-more" id="${key}-more" ${more ? '' : 'hidden'}>
    ${button('import','upload','导入')}
    ${button('export','download','导出',!manual)}
    ${button('resetAll','refresh','重置流量',!data.rows.length)}
    ${button('retry','refresh','刷新')}
  </div>` : ''
  const notice = error || data?.trafficError
  return folders.group({
    machine:m, key, count:rows.length,
    empty:error ? '读取失败' : data ? '暂无出站' : '读取中…',
    tools:`<div class="ob-tools">${tools}</div>`,
    details:extras + (notice ? `<p class="hint warning ob-tip">${esc(notice)}</p>` : ''),
    children:rows.map(i => row(data.rows[i], i, manual, g, results.get(i))).join('')
  })
}

function table(groups) {
  if (!groups.length) return `<div class="empty"><strong>没有匹配的出站</strong>
    <button type="button" class="link" data-ob="clear">清除筛选</button></div>`
  return `<div class="table-wrap"><table aria-label="出站列表">
    <thead><tr>${['服务器 / 出站','协议','目标地址','上传 / 下载','延迟 / 出口','操作']
      .map(name => `<th scope="col">${name}</th>`).join('')}</tr></thead>
    ${groups.map(directory).join('')}</table></div>`
}

function probeCell(o, res, group) {
  if (!o.testable) return '<span class="muted">不适用</span>'
  if (res?.pending) return '<span class="muted" role="status">测试中…</span>'
  const end = res?.egress
  const egress = [end?.country, end?.ipv4 || end?.ipv6].filter(Boolean).join(' · ')
  const text = !res ? '测试' : res.success ? res.delay + ' ms' : '测试失败'
  const hint = res ? [res.mode?.toUpperCase(), res.httpStatus && 'HTTP ' + res.httpStatus,
    res.connectMs && '连接 ' + res.connectMs + ' ms', res.tlsMs && 'TLS ' + res.tlsMs + ' ms',
    res.ttfbMs && '首字节 ' + res.ttfbMs + ' ms', end?.ipv6].filter(Boolean).join(' · ') : '测试当前出站'
  return `<button type="button" class="link ${res ? res.success ? 'ob-ok' : 'ob-fail' : ''}" data-ob="test"
    ${group.testing ? 'disabled' : ''} aria-label="测试出站 · ${esc(group.machine.name)} · ${esc(o.tag)}" title="${esc(hint)}">${icon('pulse')}${esc(text)}</button>
    ${egress ? `<div class="muted">${esc(egress)}</div>` : ''}`
}

function row(o, i, count, group, result) {
  const {data, machine} = group
  const action = (key,glyph,label,disabled=false) =>
    `<button class="icon" type="button" data-ob="${key}" title="${label}" aria-label="${label} · ${esc(machine.name)} · ${esc(o.tag)}" ${disabled ? 'disabled' : ''}>${icon(glyph)}</button>`
  const managed = o.subscribed || o.managed
  const info = [o.network === 'tcp' ? 'RAW' : o.network, o.security !== 'none' && o.security].filter(Boolean).join(' · ').toUpperCase()
  const refs = o.references?.join('、') || ''
  const flow = data.trafficError ? '—' : `<span>↑ ${size(o.up)}</span><span>↓ ${size(o.down)}</span>`
  return `<tr data-row="${i}">
    <td><div class="ob-tag"><strong>${esc(o.tag || '无标签')}</strong>
      ${managed ? `<span class="tag">${o.managed?'中转':'订阅'}</span>` : i === 0 ? '<span class="tag green">首位</span>' : ''}</div>
      ${managed ? `<div class="muted">${o.managed?'由链路规则维护':'只读'}</div>` : `<div class="ob-order">
        ${action('first','first','置顶',i===0)}${action('up','up','上移',i===0)}${action('down','down','下移',i===count-1)}</div>`}
    </td>
    <td><strong title="${esc(o.protocol)}">${esc(protocol(o))}</strong><div class="muted">${esc(info || o.protocol)}</div></td>
    <td><div class="ob-destination">${esc(describe(o))}</div>${refs ? `<div class="muted">${esc(refs)}引用</div>` : ''}</td>
    <td class="ob-usage" title="合计 ${data.trafficError ? '—' : size(o.up + o.down)}">${flow}</td>
    <td class="ob-delay">${probeCell(o, result, group)}</td>
    <td><div class="actions">
      ${o.managed ? '' : action('view','eye','查看配置')}
      ${managed ? '' : action('edit','edit','编辑')}
      ${o.managed ? '' : action('copy','copy','复制为新出站')}
      ${o.managed ? '' : action('reset','refresh','重置流量')}
      ${managed ? '' : action('delete','trash','删除')}
    </div></td>
  </tr>`
}

function showJSON(title, value, download = false) {
  const text = JSON.stringify(value, null, 2)
  const form = modal({title, wide:true, submit:download ? '下载 JSON' : '复制 JSON',
    body:`<p class="hint">可能包含节点凭据，请妥善保管。</p><pre id="json-code" tabindex="0"></pre>`,
    onSubmit: async () => {
      if (download) {
        const a = document.createElement('a')
        a.href = URL.createObjectURL(new Blob([text], {type:'application/json'}))
        a.download = 'outbounds.json'
        a.click()
        setTimeout(() => URL.revokeObjectURL(a.href), 1000)
        toast('已导出手动出站')
      } else {
        try { await navigator.clipboard.writeText(text); toast('已复制出站 JSON') }
        catch {
          const range = document.createRange()
          range.selectNodeContents(form.querySelector('pre'))
          const sel = getSelection()
          sel.removeAllRanges()
          sel.addRange(range)
          toast('已选中 JSON，请手动复制')
        }
      }
      return false
    }})
  renderJSON(form.querySelector('pre'), text)
  form.querySelector('footer [data-action=dismiss]').textContent = '关闭'
}

function importJSON(m, save, afterSave) {
  const form = modal({title:'导入出站 · '+m.name, wide:true, afterSave, submit:'追加到出站列表',
    body:`<label>选择 JSON 文件<input type="file" accept=".json,application/json"></label>
    <label>出站 JSON<textarea class="ob-raw" required spellcheck="false" placeholder="粘贴单条出站、出站数组或含 outbounds 的配置"></textarea></label>
    <p class="hint">仅追加出站，不导入路由和其他设置。存在重复标签时整批取消。</p>`,
    onSubmit:async f => {
      let raw
      try { raw = JSON.parse(f.querySelector('textarea').value) } catch { throw new Error('无法解析出站 JSON') }
      const values = Array.isArray(raw) ? raw : raw?.outbounds || [raw]
      if (!Array.isArray(values) || !values.length || values.some(o => !o?.tag || !o?.protocol)) throw new Error('每条出站都需要标签和协议')
      await save(values)
      return `已导入 ${values.length} 条出站`
    }})
  form.querySelector('input').onchange = async e => {
    const file = e.target.files[0]
    if (!file) return
    if (file.size > 2 * 1024 * 1024) return toast('请选择不超过 2 MiB 的文件')
    try { form.querySelector('textarea').value = await file.text() } catch { toast('无法读取文件') }
  }
}

// The same tag and position can occur on several machines. Keep the native
// row index through filtering and send its own machine's template revision.
export function mountOutbounds() {
  const root = document.querySelector('#ob-browser')
  if (!root) return
  const machines = new Map(state.machines.map((machine,index) => [machine.id, {
    machine, index, data:null, error:'', revision:0, more:false,
    results:new Map(), testing:false, moving:false
  }]))
  const overview = root.querySelector('#ob-overview')
  const content = root.querySelector('#ob-result')
  const probeMode = root.querySelector('#ob-mode')
  let editor = 0

  async function load(g, redraw = true) {
    if (!root.isConnected) return
    const revision = ++g.revision
    g.error = ''
    g.data = null
    g.testing = false
    g.results.clear()
    if (redraw) draw(g)
    // Allow one transient read failure after a write without replaying the write.
    const list = () => api('outboundList', {machineId:g.machine.id})
    try {
      const data = await list().catch(error => {
        if (!redraw || !root.isConnected || revision !== g.revision) throw error
        return list()
      })
      if (revision === g.revision) g.data = data
    } catch (error) {
      if (revision === g.revision) g.error = error.message
    }
    if (root.isConnected && revision === g.revision) draw(g)
    return revision !== g.revision || !g.error
  }

  function draw(changed, filtering = false) {
    const q = filters.q.trim().toLowerCase()
    const groups = []
    let testing = false
    for (const g of machines.values()) {
      const {machine, data} = g
      testing ||= g.testing
      if (filters.server && machine.id !== filters.server) continue
      if (changed && g !== changed) {
        if (g.visible) groups.push(g.visible)
        continue
      }
      const matches = machine.name.toLowerCase().includes(q)
      const rows = []
      data?.rows.forEach((o,i) => {
        const origin = o.managed ? 'relay' : o.subscribed ? 'sub' : 'manual'
        if (filters.origin && origin!==filters.origin) return
        if (!matches && ![o.tag, o.protocol, protocol(o), describe(o), o.network, o.security]
          .some(x => String(x || '').toLowerCase().includes(q))) return
        rows.push(i)
      })
      g.visible = rows.length || (matches && (!filters.origin || !data)) ? {group:g, machine, rows} : null
      if (g.visible) groups.push(g.visible)
    }
    probeMode.disabled = testing
    overview.innerHTML = folders.overview(groups)
    if (filtering && folders.reuseRows(groups)) return
    // One response must not rebuild other machines' rows or reset their
    // active controls. Filtering can add or remove a whole directory.
    if (changed) {
      const parent = [...content.querySelectorAll('.ib-parent')].find(b => b.dataset.machine === changed.machine.id)
      const current = groups.find(view => view.group === changed)
      if (!parent && !current) return
      if (parent && current) {
        if (parent.nextElementSibling?.classList.contains('ib-children')) parent.nextElementSibling.remove()
        parent.outerHTML = directory(current)
        return
      }
    }
    content.innerHTML = table(groups)
  }

  function filter() {
    editor++
    folders.resetSearch()
    for (const g of machines.values()) {
      if (!g.revision && (!filters.server || filters.server === g.machine.id)) load(g, false)
    }
    draw(null, true)
  }
  for (const input of root.querySelectorAll('.toolbar [name]')) {
    const update = () => {
      if (filters[input.name] === input.value) return
      filters[input.name] = input.value
      filter()
    }
    input.oninput = input.onchange = update
  }
  probeMode.onchange = () => {
    mode = probeMode.value
    for (const g of machines.values()) g.results.clear()
    draw()
  }

  async function act(b) {
    const key = b.dataset.ob
    if (key === 'clear') {
      for (const input of root.querySelectorAll('.toolbar [name]')) filters[input.name] = input.value = ''
      filter()
      root.querySelector('input').focus()
      return
    }
    const g = machines.get(b.closest('tbody')?.dataset.machine)
    if (!g || g.moving) return
    const {machine:m, data, results} = g
    const reload = () => load(g)
    const current = () => root.isConnected && g.data === data
    const ticket = ++editor
    if (key === 'retry') return reload()
    if (key === 'sources') return openOutboundSources(m, reload)
    if (!data) return
    if (key === 'more') {
      g.more = !g.more
      b.setAttribute('aria-expanded',String(g.more))
      document.getElementById(b.getAttribute('aria-controls')).hidden = !g.more
      return
    }
    const {rows, version} = data
    const send = (action, extra = {}) => api('outbound' + action, {machineId:m.id, version, ...extra})
    const index = Number(b.closest('tr')?.dataset.row)
    const o = rows[index]
    const ref = o ? {tag:o.tag, subscribed:o.subscribed} : {}
    if (key === 'test' || key === 'testAll') {
      if (g.testing) return
      g.testing = true
      const indexes = rows.map((v,i) => v.testable && (key === 'testAll' || index === i) ? i : -1).filter(i => i >= 0)
      for (const i of indexes) results.set(i, {pending:true})
      draw(g)
      try {
        const batch = await send('Test', key === 'test' ? {...ref,mode} : {all:true,mode})
        if (!current()) return
        indexes.forEach((i,j) => results.set(i,batch[j]))
        if (key === 'testAll') toast(`${m.name} 测试完成，${batch.filter(x=>x.success).length} / ${batch.length} 条通过`)
      } finally {
        if (current()) {
          g.testing = false
          for (const i of indexes) if (results.get(i)?.pending) results.delete(i)
          draw(g)
        }
      }
      return
    }
    if (key === 'import') return importJSON(m, values => send('Import',{values}), reload)
    if (key === 'export' || key === 'view') {
      const exporting = key === 'export'
      const value = await send(exporting ? 'Export' : 'Get',ref)
      if (current() && editor === ticket) showJSON(exporting ? '导出手动出站 · '+m.name : '出站配置 · '+m.name+' · '+o.tag,value,exporting)
      return
    }
    if (key === 'add' || key === 'edit' || key === 'copy') {
      const value = o ? await send('Get',ref) : null
      if (!current() || editor !== ticket) return
      return openOutboundForm({
        machine:m, mode:key, value, tags:rows.filter(v => v !== o || key !== 'edit').map(v => v.tag),
        afterSave:reload,
        onSave:async next => {
          await send('Save', {tag:key === 'edit' ? o.tag : '', value:next})
          if (key !== 'edit') folders.expand(m.id)
          return key === 'edit' ? '出站已更新' : '已添加出站'
        }
      })
    }
    const name = `「${esc(m.name)}」`
    if (key === 'reset' || key === 'resetAll') {
      const target = key === 'resetAll' ? '全部出站' : `出站「${esc(o.tag)}」`
      return confirmAction('重置出站流量',`将清零${name}的${target}统计。订阅用户的已用流量保持不变。`,'重置流量',
        async () => { await send('Reset',o ? ref : {all:true}); return '出站流量已重置' },reload)
    }
    if (!o || o.subscribed || o.managed) return
    if (key === 'delete') {
      if (o.references?.length) throw new Error(`该出站仍被${o.references.join('、')}引用，请先解除引用`)
      const more = index === 0 ? '删除首位出站可能改变默认出口。' : ''
      return confirmAction('删除出站',`确定从${name}删除出站「${esc(o.tag)}」？${more}`,'删除出站',
        async () => { await send('Delete',ref);return '出站已删除' },reload)
    }
    const move = async () => {
      await send('Move', {...ref, direction:key})
      return '已调整出站顺序'
    }
    if (key === 'first' || (key === 'up' && index === 1) || (key === 'down' && index === 0)) {
      const top = key === 'down' ? rows[1] : o
      return confirmAction('更改首位出站',`将「${esc(top.tag)}」移至${name}的手动出站首位，可能改变未命中路由规则时的默认出口。`,'确认调整',move,reload)
    }
    if (key === 'up' || key === 'down') {
      g.moving = true
      try {
        toast(await move())
        if (current()) await reload()
      } finally { g.moving = false }
    }
  }
  root.onclick = async e => {
    const b = e.target.closest('button[data-ob]')
    if (!b || b.disabled) return
    b.disabled = true
    try { await act(b) } catch (err) {
      if(root.isConnected) toast(err.message)
      if(err.pending) await refresh(true).catch(()=>{})
    }
    finally { if(b.isConnected) b.disabled = false }
  }
  filter()
}
