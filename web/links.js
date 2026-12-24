import {api, state, esc, icon, on, modal, confirmAction, refresh} from './ui.js'

let entryFilter = ''
let activeProfileId = 'default'
on('openLinks', b => {
  entryFilter = b.dataset.id
  location.hash = 'links'
})

export function renderLinks() {
  return '<section class="card" id="links"><div class="empty" role="status">正在读取链路规则…</div></section>'
}

const cross = e => e.machineId !== e.exitId
const key = e => JSON.stringify([e.machineId,e.inboundId,e.exitId,e.outboundTag])
const matchSource = (e,r) => e.machineId === r.machineId && e.inboundId === r.id
const matchTarget = (e,t) => e.exitId === t.exitId && e.outboundTag === t.outboundTag
const label = r => r.remark || r.tag || '入站 #' + r.id
const allowedTag = t => !/^blocked$/i.test(t.trim()) && !t.startsWith('sas-link-')
function unavailable(r) {
  if (!r.tag) return '缺少入站标签'
  if (!r.enable) return '已停用'
  if (r.excludeFromSub) return '已排除订阅'
  if (r.expiryTime > 0 && r.expiryTime <= Date.now()) return '已到期'
  if (r.protocol !== 'vless' || !['tcp','raw'].includes(r.network) || r.security !== 'reality') return '需要 VLESS + REALITY'
  if (!r.vision) return '未开启 Vision'
  return ''
}

export async function mountLinks() {
  const root = document.querySelector('#links')
  if (!root) return
  const filter = entryFilter
  entryFilter = ''
  try {
    const data = await api('linksGet')
    if (root.isConnected) profilePicker(root,data,filter)
  } catch (err) {
    root.innerHTML = `<div class="empty" role="alert">${esc(err.message)} <button data-action="refresh">重新读取</button></div>`
  }
}

function profilePicker(root, data, filter) {
  const {version,profiles} = data
  root.innerHTML = `<div class="lk-bar lk-profiles">
    <label>当前规则<select name="profileId" aria-describedby="lk-scope">
      ${profiles.map(p => `<option value="${esc(p.id)}">${esc(p.name)}</option>`).join('')}
    </select></label>
    <div class="actions">
      <button data-op="create">${icon('plus')}新增规则</button>
      <button data-op="rename">${icon('edit')}重命名</button>
      <button data-op="delete" aria-label="删除规则">${icon('trash')}删除</button>
    </div>
    <p class="hint" id="lk-scope" aria-live="polite"></p>
  </div><div class="lk-editor"></div>`
  const picker = root.querySelector('select')
  const scope = root.querySelector('#lk-scope')
  const add = root.querySelector('[data-op=create]')
  const rename = root.querySelector('[data-op=rename]')
  const remove = root.querySelector('[data-op=delete]')
  const graph = root.querySelector('.lk-editor')
  let profile

  function controls(dirty) {
    const {userCount,inviteCount,id} = profile
    const blocked = id === 'default' ? '默认规则不能删除' :
      userCount || inviteCount ? '仍有用户或待使用邀请关联该规则，无法删除' : ''
    picker.disabled = dirty || !!data.pendingProfile
    add.disabled = rename.disabled = dirty || data.pending
    remove.disabled = add.disabled || !!blocked
    remove.title = blocked || '删除规则'
    const hint = data.pendingProfile ? '当前规则同步未完成。请重试同步或修改连线后保存，完成后可切换规则。' :
      dirty ? '请先保存或撤销连线更改，再切换或管理规则。' :
      `${userCount} 位用户 · ${inviteCount} 份待使用邀请。可在「订阅用户」中为用户或邀请选择规则。`
    if (scope.textContent !== hint) scope.textContent = hint
  }

  function select(id) {
    profile = profiles.find(p => p.id === id) || profiles[0]
    picker.value = activeProfileId = profile.id
    if (!state.machines.length && !data.pending) {
      controls(false)
      graph.innerHTML = `<div class="empty first">
        <div class="starter"><span>${icon('user')}</span><i></i><span>${icon('server')}</span><i></i><span>${icon('outbound')}</span></div>
        <h2>先接入服务器</h2><p class="muted">接入后，即可将入站与出站连成订阅节点。</p>
        <button data-action="create">${icon('plus')}添加服务器</button></div>`
      return
    }
    editor(graph, data, filter, profile, controls)
  }

  function editName(create) {
    const form = modal({
      title:create ? '新增链路规则' : '重命名链路规则', submit:create ? '创建规则' : '保存名称',
      body:`<label>规则名称<input name="profileName" required autocomplete="off" placeholder="1 至 64 个字符" value="${create?'':esc(profile.name)}"></label>
        <p class="hint">${create?'新规则没有节点。创建后请连接入站和出站，再保存并应用。':'重命名后，已有用户和邀请仍使用这套规则。'}</p>`,
      onSubmit:async f => {
        const name = f.elements.profileName.value.trim()
        if (!name || Array.from(name).length > 64) throw new Error('请填写 1 至 64 个字符的规则名称')
        if (create) activeProfileId = (await api('linksCreate',{version,name})).id
        else await api('linksRename',{version,profileId:profile.id,name})
        return create ? '已创建链路规则' : '已更新规则名称'
      }
    })
    form.elements.profileName.select()
  }
  picker.onchange = () => select(picker.value)
  add.onclick = () => editName(true)
  rename.onclick = () => editName(false)
  remove.onclick = () => confirmAction('删除链路规则',
    `确定删除「${esc(profile.name)}」及其全部连线？此操作无法撤销。`, '删除规则', async () => {
      await api('linksDelete',{version,profileId:profile.id})
      activeProfileId = 'default'
      return '已删除链路规则'
    })
  select(data.pendingProfile || activeProfileId)
}

function editor(root, data, filter, profile, controls) {
  const machines = state.machines.map((m,i) => ({
    ...m, ...data.machines.find(x => x.id === m.id), color:i%6
  }))
  const machine = id => machines.find(x => x.id === id)
  const sources = state.inbounds.filter(r => !r.nodeId)
  const targets = machines.flatMap(m => (m.targets || []).filter(allowedTag).map(outboundTag => ({exitId:m.id,outboundTag})))
  const sourceOf = e => sources.find(r => matchSource(e,r))
  const targetOf = e => targets.find(t => matchTarget(e,t))
  const hop = id => sources.find(r => r.machineId === id && r.id === machine(id)?.firstInboundId)
  const original = (profile.edges || []).map(({machineId,inboundId,exitId,outboundTag}) => ({machineId,inboundId,exitId,outboundTag}))
  let edges = original.slice(), selected = null
  if (!machine(filter)) filter = ''

  function inbound(r) {
    const reason = machine(r.machineId).error ? '无法读取服务器' : unavailable(r)
    const name = machine(r.machineId).name+' / '+label(r)+' · '+r.port
    return `<button class="lk-node lk-in" data-source="${sources.indexOf(r)}" aria-pressed="false"
        title="${esc(name+(reason?' · '+reason:''))}" aria-label="${esc(name)}" ${reason?'disabled':''}>
      ${icon('inbound')}<span><strong>${esc(label(r))}</strong><small>${reason || '端口 '+r.port}</small></span>
    </button>`
  }
  function outbound(t) {
    const m = machine(t.exitId)
    return `<button class="lk-node lk-out" data-target="${targets.indexOf(t)}" aria-label="${esc(m.name+' / '+t.outboundTag)}">
      ${icon('outbound')}<span><strong>${esc(t.outboundTag)}</strong><small>${esc(m.name)}</small></span>
      <i class="lk-toggle"></i></button>`
  }
  function row(m,i) {
    const inputs = sources.filter(r => r.machineId === m.id)
    const outputs = targets.filter(t => t.exitId === m.id)
    return `<div class="lk-row lk-color-${m.color}" data-machine="${i}">
      <div class="lk-node lk-server" title="${esc(m.name)}">${icon('server')}
        <span><strong>${esc(m.name)}</strong><small>${inputs.length} 入站 · ${outputs.length} 出站</small></span></div>
      <div class="lk-inputs">${inputs.map(inbound).join('') || '<a href="#inbounds">查看入站</a>'}</div>
      <div class="lk-outputs">${outputs.map(outbound).join('') || '<a href="#outbounds">查看出站</a>'}</div>
    </div>`
  }
  const warnings = machines.flatMap(m => m.error ? [m.name+' · '+m.error] : [])
  if (data.error || data.pending) warnings.unshift(data.error || '链路未应用完成，请重试同步或修改连线后保存。')
  root.innerHTML = `<div class="lk-bar">
    <div class="lk-count" role="status"></div>
    <div class="actions">
      <button data-op="sync">${icon('refresh')}${data.pending?'重试同步':'同步全部规则'}</button>
      <button data-op="undo" disabled>撤销更改</button>
      <button class="primary" data-op="save" disabled>${icon('link')}保存并应用</button>
    </div></div>
    ${warnings.length?`<div class="lk-error" role="alert">${warnings.map(esc).join('<br>')}</div>`:''}
    <div class="lk-guide"><select aria-label="按入口服务器筛选"><option value="">全部入口服务器</option>
    ${machines.map(m => `<option value="${esc(m.id)}" ${m.id===filter?'selected':''}>${esc(m.name)}</option>`).join('')}</select>
    <span aria-live="polite"></span><button class="link" data-op="cancel" hidden>取消选择</button></div>
    <div class="lk-map">
      <div class="lk-labels"><span>使用范围</span><span>入口服务器</span><span>入站</span><span>出站</span></div>
      <div class="lk-board">
        <svg class="lk-wires" xmlns="http://www.w3.org/2000/svg" aria-hidden="true"></svg>
        <div class="lk-node lk-users" title="${esc(profile.name)}">${icon('user')}<span><strong>${esc(profile.name)}</strong><small>${profile.userCount} 位用户</small></span></div>
        ${machines.map(row).join('')}
      </div>
    </div>
    <div class="lk-key"><span>本机出站 · 1 倍</span><span>跨机中转 · 2 倍</span>
      <p>每条连线生成一个节点。跨机时，每位用户在目标服务器的首个入站拥有独立中转账号。</p>
    </div>
    <details class="lk-list"><summary></summary><div></div></details>`
  const find = selector => root.querySelector(selector)
  const all = selector => [...root.querySelectorAll(selector)]
  const board = find('.lk-board')
  const inputButtons = all('[data-source]')
  const outputs = all('[data-target]')
  const buttonFor = r => find(`[data-source="${sources.indexOf(r)}"]`)
  const canLink = t => selected && (selected.machineId === t.exitId || machine(t.exitId).firstInboundId>0)
  const visible = e => !filter || e.machineId === filter
  const edgesFor = r => edges.filter(e => matchSource(e,r))
  const changes = () => ({
    added:edges.filter(e => !original.some(x => key(x) === key(e))).length,
    removed:original.filter(e => !edges.some(x => key(x) === key(e))).length
  })

  function showList() {
    let missing = false
    const items = edges.map((e,i) => {
      if (!visible(e)) return ''
      const r = sourceOf(e), first = hop(e.exitId)
      const invalid = !r || unavailable(r) || !targetOf(e) || (cross(e) && !first)
      missing ||= !!invalid
      const start = (machine(e.machineId)?.name || '未知服务器')+' / '+(r ? label(r)+' · '+r.port : '入站 #'+e.inboundId)
      const end = (machine(e.exitId)?.name || '未知服务器')+' / '+(allowedTag(e.outboundTag)?e.outboundTag:'不可用出站')
      return `<div class="lk-item"><div><strong>${esc(start)} → ${esc(end)}</strong>
        ${invalid?'<div class="hint warning">链路配置不可用，请核对服务器或移除此连线。</div>':
        cross(e)?`<div class="hint">中转入站 · ${esc(first && label(first))} · 端口 ${first.port}</div>`:''}</div>
        <span class="tag ${cross(e)?'blue':''}">${cross(e)?'2':'1'} 倍</span>
        <button class="icon" data-remove="${i}" title="移除连线" aria-label="移除连线 ${esc(start+' → '+end)}">${icon('trash')}</button></div>`
    }).join('')
    find('.lk-list summary').textContent = '链路明细（'+edges.filter(visible).length+'）'
    find('.lk-list div').innerHTML = items || '<div class="hint">暂无连线。选择入站和出站来创建节点。</div>'
    if (missing) find('.lk-list').open = true
  }

  function update() {
    const dirty = edges.length !== original.length || edges.some((e,i) => key(e) !== key(original[i]))
    controls(dirty)
    find('.lk-count').innerHTML = `<strong>${edges.length}</strong> 个节点 <span>含 ${edges.filter(cross).length} 条跨机中转</span>
      ${dirty?'<span class="tag amber">未保存</span>':''}`
    find('[data-op=sync]').disabled = dirty
    find('[data-op=save]').disabled = !dirty
    find('[data-op=undo]').disabled = !dirty
    find('[data-op=cancel]').hidden = !selected
    find('.lk-guide span').textContent = selected?
      `已选「${label(selected)}」 · 点击出站连接或断开，可多选。`:'点击入站，再选择出站。也可从入站拖到出站。'
    for (const el of all('.lk-row')) {
      el.classList.toggle('lk-filtered',filter!=='' && machines[el.dataset.machine].id!==filter)
    }
    for (const b of inputButtons) {
      const r = sources[b.dataset.source]
      b.setAttribute('aria-pressed',selected===r)
      b.classList.toggle('lk-linked',!!edgesFor(r).length)
    }
    for (const b of outputs) {
      const t = targets[b.dataset.target]
      const active = selected && edgesFor(selected).some(e => matchTarget(e,t))
      const relay = selected && selected.machineId !== t.exitId
      const info = !selected?'先选择入站':active?'点击断开':!canLink(t)?'首个入站不可用，无法中转':
        relay?'跨机中转 · 2 倍流量':'本机出站 · 1 倍流量'
      b.disabled = !active && !canLink(t)
      b.title = b.getAttribute('aria-label')+' · '+info
      b.setAttribute('aria-pressed',!!active)
      b.classList.toggle('lk-unavailable',!!selected && b.disabled)
      b.querySelector('.lk-toggle').innerHTML = !selected?'':active?'<svg class="glyph" viewBox="0 0 24 24" aria-hidden="true"><path d="M4 12l5 5L20 6"/></svg>':b.disabled?'':icon('plus')
      b.querySelector('small').textContent = b.disabled && selected?'首个入站不可用':machine(t.exitId).name
    }
    showList()
    draw()
  }

  function draw() {
    // Measure the grid after layout. The same data drives the compact two-column map.
    const base = board.getBoundingClientRect()
    const compact = !find('.lk-labels span').getBoundingClientRect().width
    const paths = []
    const wire = (a,b,color,style,index) => {
      if (!a || !b) return
      const from = a.getBoundingClientRect(), to = b.getBoundingClientRect()
      const x = from.right-base.left, y = from.top+from.height/2-base.top
      const end = to.left-base.left-4, ey = to.top+to.height/2-base.top
      const mid = (end+x)/2
      const d = `M${x} ${y} C${mid} ${y} ${mid} ${ey} ${end-5} ${ey}`
      paths.push(`<g class="lk-color-${color} ${style}" ${index==null?'':`data-wire="${index}"`}>
        <path class="lk-path" d="${d}"/><path class="lk-arrow" d="M${end} ${ey} l-7 -4 v8 Z"/>
        ${index==null?'':`<path class="lk-hit" d="${d}"/>`}</g>`)
    }
    if (!compact) for (const row of all('.lk-row:not(.lk-filtered)')) {
      const m = machines[row.dataset.machine], server = row.querySelector('.lk-server')
      wire(find('.lk-users'),server,m.color,'lk-trunk')
      for (const input of row.querySelectorAll('[data-source]')) wire(server,input,m.color,'lk-trunk')
    }
    edges.forEach((e,i) => {
      const r = sourceOf(e), t = targetOf(e)
      if (!visible(e) || !r || !t) return
      const style = (cross(e)?'lk-cross ':'')+(selected && selected!==r?'lk-dim':'')
      wire(buttonFor(r),outputs[targets.indexOf(t)],machine(e.machineId).color,style,i)
    })
    find('.lk-wires').innerHTML = paths.join('')
  }

  function connect(t, drag=false) {
    if (!selected) return
    const e = {machineId:selected.machineId,inboundId:selected.id,...t}
    const exists = edges.findIndex(x => key(x) === key(e))
    if (exists >= 0) {
      if (!drag) edges.splice(exists,1)
    } else if (canLink(t)) edges.push(e)
    update()
  }

  function apply(sync) {
    const {added,removed} = changes()
    const change = added+removed ? `新增 ${added} 条连线，移除 ${removed} 条连线` : '调整了节点顺序'
    const syncMessage = data.pendingProfile ? `继续同步「${esc(profile.name)}」已保存的入口、中转账号和路由规则。` :
      '按各套规则已保存的连线，重新核对所有用户的入口、中转账号和路由规则。'
    const message = sync ? syncMessage :
      `「${esc(profile.name)}」${change}。保存后共 ${edges.length} 个节点，适用于 ${profile.userCount} 位用户和 ${profile.inviteCount} 份待使用邀请。${removed?'移除的节点将停止服务。':''}`
    confirmAction(sync?'重新同步链路':'应用链路规则',message,sync?'重新同步':'保存并应用',async() => {
      try {
        if (sync) await api('linksSync')
        else await api('linksSave',{version:data.version,profileId:profile.id,edges})
      } catch(err) {
        // A failed panel write can leave a durable operation waiting for a retry.
        if (root.isConnected && !err.message.includes('重试')) {
          const latest = await api('linksGet').catch(()=>null)
          if (latest?.pending) await refresh()
        }
        throw err
      }
      return '已同步链路规则'
    })
  }
  find('select').onchange = e => {
    filter = e.target.value
    selected = null
    update()
  }
  root.onclick = e => {
    const b = e.target.closest('button,[data-wire]')
    if (!b || b.disabled) return
    const d = b.dataset
    if (d.op === 'save' || d.op === 'sync') return apply(d.op === 'sync')
    if (d.op === 'undo') edges = original.slice()
    else if (d.op === 'cancel') selected = null
    else if (d.source != null) selected = selected === sources[d.source] ? null : sources[d.source]
    else if (d.target != null) return connect(targets[d.target])
    else if (d.remove != null || d.wire != null) edges.splice(Number(d.remove ?? d.wire),1)
    update()
  }
  root.onkeydown = e => {
    if (e.key === 'Escape') { selected = null; update() }
  }
  board.onpointerdown = e => {
    const source = e.target.closest('[data-source]')
    if (!source || source.disabled || e.button || !e.isPrimary || e.pointerType === 'touch') return
    const hit = ev => document.elementFromPoint(ev.clientX,ev.clientY)?.closest('[data-target]')
    let dragging = false
    source.onpointermove = ev => {
      if (!dragging) {
        if (Math.hypot(ev.clientX-e.clientX,ev.clientY-e.clientY)<6) return
        dragging = true
        selected = sources[source.dataset.source]
        update()
      }
      const box = board.getBoundingClientRect(), from = source.getBoundingClientRect()
      const x = from.right-box.left, y = from.top+from.height/2-box.top
      const tx = ev.clientX-box.left, ty = ev.clientY-box.top, mid = (tx+x)/2
      find('.lk-preview')?.remove()
      find('.lk-wires').insertAdjacentHTML('beforeend',`<path class="lk-preview" d="M${x} ${y} C${mid} ${y} ${mid} ${ty} ${tx} ${ty}"/>`)
      const over = hit(ev)
      for (const b of outputs) b.classList.toggle('lk-over',b===over && !b.disabled)
    }
    source.onpointerup = source.onpointercancel = ev => {
      source.onpointermove = source.onpointerup = source.onpointercancel = null
      if (!dragging) return
      find('.lk-preview')?.remove()
      for (const b of outputs) b.classList.remove('lk-over')
      const dest = hit(ev)
      if (dest && ev.type==='pointerup') connect(targets[dest.dataset.target],true)
      // A captured drag may end with a synthetic click on the original button.
      const suppress = e => e.stopPropagation()
      source.addEventListener('click',suppress,{once:true})
      setTimeout(()=>source.removeEventListener('click',suppress),0)
    }
    source.setPointerCapture(e.pointerId)
  }
  update()
  if ('ResizeObserver' in window) {
    const observer = new ResizeObserver(() => board.isConnected ? draw() : observer.disconnect())
    observer.observe(board)
  }
}
