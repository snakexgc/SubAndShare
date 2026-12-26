import {api, state, esc, icon, on, modal, confirmAction, refresh, showLinkSync, keepSnapshot, toast, inboundKey} from './ui.js'
import {mountGlobalLinks} from './global-links.js'

let entryFilter = ''
let activeProfileId = 'default'
let globalMode = false
on('openLinks', b => {
  globalMode = false
  entryFilter = b.dataset.id
  location.hash = 'links'
})

export function renderLinks() {
  return '<section class="card" id="links"><div class="empty" role="status">正在读取链路规则…</div></section>'
}

const cross = e => e.machineId !== e.exitId
const defaultRate = e => cross(e) ? 2 : 1
// Keep incomplete input intact across reordering, filtering and reconnection.
function rate(e) {
  const value = String(e.multiplier ?? defaultRate(e)).trim().replace(',', '.')
  return /^(?:\d+(?:\.\d{0,2})?|\.\d{1,2})$/.test(value) && Number(value) <= 100 ? Number(value) : null
}
const key = e => JSON.stringify([e.machineId,e.inboundId,e.exitId,e.outboundTag])
const sameDetails = (a,b) => a.length === b.length && a.every((e,i) =>
  key(e) === key(b[i]) && (e.nodeName || '') === (b[i].nodeName || '') && rate(e) === rate(b[i]) &&
  !!e.nameOverride === !!b[i].nameOverride && !!e.rateOverride === !!b[i].rateOverride)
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

// Only the grip captures a pointer. Text selection, buttons and touch scrolling
// elsewhere on a row keep their native behavior. Commit once on release.
function bindSort(list, drop) {
  list.onpointerdown = start => {
    const grip = start.target.closest('[data-drag]')
    if (!grip || start.button || !start.isPrimary) return
    start.preventDefault()
    const row = grip.closest('.lk-item'), rows = [...list.children]
    const from = rows.indexOf(row)
    const top = list.getBoundingClientRect().top
    const boxes = rows.map(el => el.getBoundingClientRect())
    const box = boxes[from]
    const listeners = new AbortController()
    const options = {signal:listeners.signal}
    let to = from, pointerY = start.clientY, frame

    function preview() {
      if (!grip.isConnected) return finish()
      const area = list.getBoundingClientRect()
      // Measure against the original slots even while the page scrolls.
      const y = pointerY + top - area.top
      const shift = Math.max(top-box.top, Math.min(y-start.clientY, boxes.at(-1).bottom-box.bottom))
      row.style.transform = `translateY(${shift}px)`
      const target = boxes.findIndex(r => y < r.bottom)
      const next = target < 0 ? rows.length-1 : target
      if (next !== to) {
        to = next
        rows.forEach((el,i) => {
          if (i === from) return
          const dir = i >= to && i < from ? 1 : i <= to && i > from ? -1 : 0
          el.style.transform = dir ? `translateY(${dir*box.height}px)` : ''
        })
      }
      const speed = pointerY < 56 && area.top < 0 ? pointerY-56 :
        pointerY > innerHeight-56 && area.bottom > innerHeight ? pointerY-innerHeight+56 : 0
      if (speed) {
        window.scrollBy(0, Math.sign(speed) * Math.min(16, Math.ceil(Math.abs(speed)/3)))
        frame = requestAnimationFrame(preview)
      }
    }

    function finish(event) {
      cancelAnimationFrame(frame)
      listeners.abort()
      if (grip.hasPointerCapture(start.pointerId)) grip.releasePointerCapture(start.pointerId)
      row.classList.remove('lk-dragging')
      list.classList.remove('lk-sorting')
      for (const el of rows) el.style.transform = ''
      if (event?.type === 'pointerup' && from !== to && grip.isConnected) drop(from, to)
    }

    grip.setPointerCapture(start.pointerId)
    // A quick touch drag can otherwise consume the next tap as a flick stop.
    if (start.pointerType === 'touch') grip.addEventListener('touchmove', event => {
      if (event.cancelable) event.preventDefault()
    }, {...options,passive:false})
    grip.addEventListener('pointermove', event => {
      if (event.pointerId !== start.pointerId) return
      pointerY = event.clientY
      if (!row.classList.contains('lk-dragging')) {
        if (Math.abs(pointerY-start.clientY) < 5) return
        list.classList.add('lk-sorting')
        row.classList.add('lk-dragging')
      }
      cancelAnimationFrame(frame)
      preview()
    }, options)
    for (const type of ['pointerup','pointercancel','lostpointercapture']) {
      grip.addEventListener(type, event => {
        if (event.pointerId === start.pointerId) finish(event)
      }, options)
    }
    window.addEventListener('blur', finish, options)
    window.addEventListener('keydown', event => {
      if (event.key === 'Escape') {
        event.stopPropagation()
        finish()
      }
    }, {...options,capture:true})
  }
}

export async function mountLinks(previousLinks) {
  const root = document.querySelector('#links')
  if (!root) return
  const filter = entryFilter
  entryFilter = ''
  root.innerHTML = `<div class="lk-modes" role="group" aria-label="链路管理方式">
    <button data-mode="profiles">${icon('route')}按规则配置</button>
    <button data-mode="global">${icon('nodes')}统一管理</button>
    <span class="hint" role="status"></span></div><div class="lk-view"></div>`
  const modes = root.querySelector('.lk-modes')
  const view = root.querySelector('.lk-view')
  function controls(dirty) {
    for (const button of modes.querySelectorAll('button')) {
      const active = (button.dataset.mode === 'global') === globalMode
      button.setAttribute('aria-pressed',active)
      button.disabled = !active && dirty
    }
    modes.querySelector('span').textContent = dirty ? '请先保存或撤销更改，再切换视图。' : ''
  }
  // Close the old editor synchronously after a confirmed write. A slow
  // reload must never leave a writable draft that will be thrown away.
  async function saved(previous, pending = false, accepted = false) {
    const reuse = previous && root.isConnected && location.hash === '#links'
    if (pending) showLinkSync(reuse && previous,accepted)
    else keepSnapshot()
    if (reuse) {
      if (!pending) await load(previous)
      return
    }
    view.innerHTML = '<div class="empty" role="status">已保存，正在刷新链路规则…</div>'
    try { await refresh() }
    catch {
      toast('保存已完成，暂时无法刷新页面。')
      view.innerHTML = '<div class="empty">暂时无法读取已保存的规则。<button data-action="refresh">重新读取</button></div>'
    }
  }

  async function load(previous) {
    controls(false)
    view.innerHTML = '<div class="empty" role="status">正在读取链路规则…</div>'
    const content = view.firstElementChild
    const profiles = state.profiles
    try {
      const data = await api('linksGet',globalMode || previous ? {detailsOnly:true} : {})
      if (previous && profiles === state.profiles) {
        state.profiles = data.profiles.map(({edges,...summary}) => summary)
      }
      if (!content.isConnected) return
      if (previous && !globalMode) {
        // Keep the original panel revision. Topology writes must still
        // compare it with a fresh inventory before changing any grants.
        data.machines = previous.machines
        const separator = previous.version.indexOf('.')
        if (separator >= 0) data.version += previous.version.slice(separator)
      }
      content.removeAttribute('role')
      content.className = ''
      if (globalMode) mountGlobalLinks(content,data,controls,pending => saved(data,pending))
      else profilePicker(content,data,filter,controls,saved)
    } catch (err) {
      const message = err.status ? err.message : '暂时无法读取链路规则，请检查连接。'
      content.innerHTML = `<span role="alert">${esc(message)}</span> <button data-action="refresh">重新读取</button>`
    }
  }
  modes.onclick = event => {
    const button = event.target.closest('button')
    if (!button || button.disabled || button.getAttribute('aria-pressed') === 'true') return
    globalMode = button.dataset.mode === 'global'
    load()
  }
  await load(previousLinks)
}

function profilePicker(root, data, filter, onDirty, reload) {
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
    onDirty(dirty)
    const {userCount,inviteCount,id} = profile
    const blocked = id === 'default' ? '默认规则不能删除' :
      userCount || inviteCount ? '仍有用户或待使用邀请关联该规则，无法删除' : ''
    picker.disabled = dirty || !!data.pendingProfile
    add.disabled = rename.disabled = dirty || data.pending
    remove.disabled = add.disabled || !!blocked
    remove.title = blocked || '删除规则'
    const hint = data.ratePending ? '正在同步流量倍率。新倍率在同步完成后生效，以同步时读取的实际用量为界。请等同步完成后再保存其他修改。' :
      data.pendingProfile ? '后台正在同步当前规则。完成后可切换规则。' :
      dirty ? '请先保存或撤销节点更改，再切换或管理规则。' :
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
    editor(graph, data, filter, profile, controls, reload)
  }

  function editName(create) {
    const form = modal({
      title:create ? '新增链路规则' : '重命名链路规则', submit:create ? '创建规则' : '保存名称',
      body:`<label>规则名称<input name="profileName" required autocomplete="off" placeholder="1 至 64 个字符" value="${create?'':esc(profile.name)}"></label>
        <p class="hint">${create?'新规则没有节点。创建后请连接入站和出站，再保存并应用。':'重命名后，已有用户和邀请仍使用这套规则。'}</p>`,
      afterSave:() => reload(data),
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
    }, () => reload(data))
  select(data.pendingProfile || activeProfileId)
}

function editor(root, data, filter, profile, controls, reload) {
  const inventory = new Map(data.machines.map(m => [m.id,m]))
  const machines = state.machines.map((m,i) => ({...m, ...inventory.get(m.id), color:i%6}))
  const byId = new Map(machines.map(m => [m.id,m]))
  const machine = id => byId.get(id)
  const sources = state.inbounds.filter(r => !r.nodeId)
  const targets = machines.flatMap(m => (m.targets || []).filter(allowedTag).map(outboundTag => ({exitId:m.id,outboundTag})))
  const targetKey = t => JSON.stringify([t.exitId,t.outboundTag])
  const sourceIndex = new Map(sources.map((r,i) => [inboundKey(r),i]))
  const targetIndex = new Map(targets.map((t,i) => [targetKey(t),i]))
  const sourceOf = e => sources[sourceIndex.get(inboundKey({machineId:e.machineId,id:e.inboundId}))]
  const targetOf = e => targets[targetIndex.get(targetKey(e))]
  const hop = id => sources[sourceIndex.get(inboundKey({machineId:id,id:machine(id)?.firstInboundId}))]
  const defaults = new Map((data.globalLinks || []).map(e => [key(e),e]))
  const shared = e => defaults.get(key(e)) || {nodeName:'',multiplier:defaultRate(e)}
  const original = (profile.edges || []).map(({machineId,inboundId,exitId,outboundTag,nodeName='',multiplier,nameOverride,rateOverride}) =>
    ({machineId,inboundId,exitId,outboundTag,nodeName,multiplier,nameOverride,rateOverride}))
  const saved = new Map(original.map(e => [key(e),e]))
  const detached = new Map()
  let edges = original.slice(), selected = null
  if (!machine(filter)) filter = ''

  function inbound(r) {
    const reason = machine(r.machineId).error ? '无法读取服务器' : unavailable(r)
    const name = machine(r.machineId).name+' / '+label(r)+' · '+r.port
    return `<button class="lk-node lk-in" data-source="${sourceIndex.get(inboundKey(r))}" aria-pressed="false"
        title="${esc(name+(reason?' · '+reason:''))}" aria-label="${esc(name)}" ${reason?'disabled':''}>
      ${icon('inbound')}<span><strong>${esc(label(r))}</strong><small>${reason || '端口 '+r.port}</small></span>
    </button>`
  }
  function outbound(t) {
    const m = machine(t.exitId)
    return `<button class="lk-node lk-out" data-target="${targetIndex.get(targetKey(t))}" aria-label="${esc(m.name+' / '+t.outboundTag)}">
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
  if (data.pending && (!state.syncPending || data.error && data.error !== state.syncError)) {
    warnings.unshift(data.error || '后台正在同步链路规则。')
  }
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
    <div class="lk-key"><span>本机出站 · 默认 1 倍</span><span>跨机中转 · 默认 2 倍</span>
      <p>每条连线生成一个节点。跨机时，每位用户在目标服务器的首个入站拥有独立中转账号。</p>
    </div>
    <details class="lk-list" open><summary></summary>
      <p class="hint">拖动序号或用箭头排序。这里的修改只影响当前规则。点「恢复跟随」可重新使用统一设置。<span></span><br>
        流量倍率可设为 0 到 100，最多两位小数。0 表示免费，修改只影响后续用量。</p>
      <div class="lk-items"></div>
    </details>`
  const find = selector => root.querySelector(selector)
  const all = selector => [...root.querySelectorAll(selector)]
  const board = find('.lk-board')
  const list = find('.lk-items')
  const inputButtons = all('[data-source]')
  const outputs = all('[data-target]')
  const sourceButtons = new Map(inputButtons.map(b => [sources[b.dataset.source],b]))
  const targetButtons = new Map(outputs.map(b => [targets[b.dataset.target],b]))
  const canLink = t => selected && (selected.machineId === t.exitId || machine(t.exitId).firstInboundId>0)
  const visible = e => !filter || e.machineId === filter
  const positions = () => edges.map((_,i) => i).filter(i => visible(edges[i]))
  const invalidName = name => Array.from(name).length > 64 || /[\p{Cc}\u2028\u2029]/u.test(name)
  function fieldMode(e,i,isName) {
    const custom = isName ? e.nameOverride : e.rateOverride
    const label = isName ? '名称' : '倍率'
    const value = isName ? shared(e).nodeName || '自动命名' : rate(shared(e))+' 倍'
    const title = esc('统一'+label+' · '+value)
    return custom ? `<button class="link lk-follow" data-follow="${isName?'name':'rate'}" data-index="${i}"
        aria-label="节点 ${i+1} ${label}恢复跟随 · ${esc(value)}" title="${title}">恢复跟随</button>` :
      `<span class="lk-follow" title="${title}">跟随统一</span>`
  }

  function showList(indices = positions(), start = 0, end = indices.length) {
    let missing = false
    const items = indices.slice(start,end).map((i,offset) => {
      const index = start + offset
      const e = edges[i]
      const r = sourceOf(e), first = hop(e.exitId)
      const invalid = !r || unavailable(r) || !targetOf(e) || (cross(e) && !first)
      missing ||= !!invalid
      const entry = machine(e.machineId)?.name || '未知服务器', exit = machine(e.exitId)?.name || '未知服务器'
      const remark = r?.remark?.trim() || '入站 #'+e.inboundId
      const tag = allowedTag(e.outboundTag) ? e.outboundTag : '不可用出站'
      const auto = `${entry} · ${remark} → ${exit} · ${tag}`
      const route = `${entry} / ${r ? label(r)+' · '+r.port : remark} → ${exit} / ${tag}`
      const move = (action,title,disabled) => `<button class="icon" data-move="${action}" data-index="${i}"
        title="${title}" aria-label="${title}节点 ${i+1}" ${disabled?'disabled':''}>${icon(action)}</button>`
      return `<div class="lk-item">
        <span class="lk-position" ${indices.length>1?`data-drag="${i}" title="拖动排序"`:''}>
          <svg aria-hidden="true" viewBox="0 0 16 20"><path d="M5 4h.01M11 4h.01M5 10h.01M11 10h.01M5 16h.01M11 16h.01"/></svg>${i+1}</span>
        <div class="lk-path-info"><strong>${esc(route)}</strong>
        ${invalid?'<div class="hint warning">链路配置不可用，请核对服务器或移除此连线。</div>':
        cross(e)?`<div class="hint">中转入站 · ${esc(label(first))} · 端口 ${first.port}</div>`:''}</div>
        <div class="lk-name"><label><input data-name="${i}" aria-label="节点 ${i+1} 名称" autocomplete="off" spellcheck="false"
          value="${esc(e.nodeName)}" placeholder="${esc(auto)}" title="默认名称 · ${esc(auto)}" aria-invalid="${invalidName(e.nodeName)}">
          <span class="hint warning">最多 64 个字符，不能包含换行或控制字符。</span></label>${fieldMode(e,i,true)}</div>
        <div class="lk-rate"><label><input data-multiplier="${i}" aria-label="节点 ${i+1} 流量倍率" inputmode="decimal" autocomplete="off"
          value="${esc(e.multiplier ?? defaultRate(e))}" title="统一倍率 · ${rate(shared(e))} 倍"
          aria-invalid="${rate(e)===null}" aria-errormessage="lk-rate-error-${i}">
          <span class="lk-unit">${rate(e)===0?'免费':'倍'}</span>
          <span id="lk-rate-error-${i}" class="hint warning">请输入 0 到 100，最多两位小数。</span></label>${fieldMode(e,i,false)}</div>
        <div class="lk-actions">
          ${move('first','置顶',index===0)}${move('up','上移',index===0)}${move('down','下移',index===indices.length-1)}
          <button class="icon" data-remove="${i}" title="移除连线" aria-label="移除连线 ${esc(route)}">${icon('trash')}</button>
        </div></div>`
    }).join('')
    find('.lk-list summary').textContent = '链路明细（'+indices.length+'） · 节点名称、倍率与排序'
    find('.lk-list p span').textContent = filter ? '筛选时仅调整可见节点，序号为完整列表中的位置。' : ''
    if (start === 0 && end === indices.length) {
      list.innerHTML = items || '<div class="hint">暂无连线。选择入站和出站来创建节点。</div>'
    } else {
      const range = document.createRange()
      range.setStart(list,start)
      range.setEnd(list,end)
      range.deleteContents()
      range.insertNode(range.createContextualFragment(items))
    }
    if (missing) find('.lk-list').open = true
  }

  function updateControls() {
    const dirty = !sameDetails(edges,original)
    controls(dirty)
    find('.lk-count').innerHTML = `<strong>${edges.length}</strong> 个节点 <span>含 ${edges.filter(cross).length} 条跨机中转</span>
      ${dirty?'<span class="tag amber">未保存</span>':''}`
    find('[data-op=sync]').disabled = dirty
    find('[data-op=save]').disabled = !dirty
    find('[data-op=undo]').disabled = !dirty
  }

  function updateSelection() {
    const connected = new Set(edges.filter(e => sourceOf(e) === selected).map(targetOf))
    find('[data-op=cancel]').hidden = !selected
    find('.lk-guide span').textContent = selected?
      `已选「${label(selected)}」 · 点击出站连接或断开，可多选。`:'点击入站，再选择出站。也可从入站拖到出站。'
    for (const b of inputButtons) {
      const r = sources[b.dataset.source]
      b.setAttribute('aria-pressed',selected===r)
    }
    for (const b of outputs) {
      const t = targets[b.dataset.target]
      const active = selected && connected.has(t)
      const relay = selected && selected.machineId !== t.exitId
      const info = !selected?'先选择入站':active?'点击断开':!canLink(t)?'首个入站不可用，无法中转':
        relay?'跨机中转 · 默认 2 倍流量':'本机出站 · 默认 1 倍流量'
      b.disabled = !active && !canLink(t)
      b.title = b.getAttribute('aria-label')+' · '+info
      b.setAttribute('aria-pressed',!!active)
      b.classList.toggle('lk-unavailable',!!selected && b.disabled)
      b.querySelector('.lk-toggle').innerHTML = !selected?'':active?'<svg class="glyph" viewBox="0 0 24 24" aria-hidden="true"><path d="M4 12l5 5L20 6"/></svg>':b.disabled?'':icon('plus')
      const caption = b.querySelector('small')
      const text = b.disabled && selected?'首个入站不可用':machine(t.exitId).name
      if (caption.textContent !== text) caption.textContent = text
    }
  }

  function selectSource(r) {
    selected = r
    updateSelection()
    for (const wire of all('[data-wire]')) {
      wire.classList.toggle('lk-dim', !!selected && sourceOf(edges[wire.dataset.wire]) !== selected)
    }
  }

  function update() {
    updateControls()
    for (const el of all('.lk-row')) {
      el.classList.toggle('lk-filtered',filter!=='' && machines[el.dataset.machine].id!==filter)
    }
    const connected = new Set(edges.map(sourceOf))
    for (const [source,button] of sourceButtons) button.classList.toggle('lk-linked',connected.has(source))
    updateSelection()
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
      wire(sourceButtons.get(r),targetButtons.get(t),machine(e.machineId).color,style,i)
    })
    find('.lk-wires').innerHTML = paths.join('')
  }

  function disconnect(i) {
    const [edge] = edges.splice(i,1)
    detached.set(key(edge),edge)
  }

  function connect(t, drag=false) {
    if (!selected) return
    const e = {machineId:selected.machineId,inboundId:selected.id,...t}
    const exists = edges.findIndex(x => key(x) === key(e))
    if (exists >= 0) {
      if (!drag) disconnect(exists)
    } else if (canLink(t)) {
      const base = defaults.get(key(e))
      edges.push(detached.get(key(e)) || {...e,nodeName:base?.nodeName || '',multiplier:base?.multiplier})
    }
    update()
  }

  function reorder(indices, from, to) {
    // Keep filtered-out paths in their original slots.
    const ordered = indices.map(j => edges[j])
    const wires = all('[data-wire]').map(w => [w, edges[w.dataset.wire]])
    ordered.splice(to, 0, ...ordered.splice(from, 1))
    indices.forEach((j,k) => { edges[j] = ordered[k] })
    // The endpoints stay put. Only the click targets and the rows within
    // the moved range need new indices, including under a server filter.
    const index = new Map(edges.map((e,i) => [e,i]))
    for (const [wire,edge] of wires) wire.dataset.wire = index.get(edge)
    updateControls()
    showList(indices, Math.min(from,to), Math.max(from,to)+1)
  }

  bindSort(list, (from, to) => reorder(positions(), from, to))

  function moveNode(i, action) {
    const indices = positions(), from = indices.indexOf(i)
    const to = action === 'first' ? 0 : from + (action === 'up' ? -1 : 1)
    reorder(indices, from, to)
    const row = find(`[data-name="${indices[to]}"]`).closest('.lk-item')
    const button = row.querySelector(`[data-move="${action}"]:enabled`) || row.querySelector('[data-move]:enabled')
    button.focus()
  }

  function apply(sync) {
    const invalid = edges.findIndex(e => invalidName(e.nodeName) || rate(e) === null)
    if (!sync && invalid !== -1) {
      if (!visible(edges[invalid])) {
        filter = find('select').value = ''
        update()
      }
      find('.lk-list').open = true
      find('.lk-item input[aria-invalid=true]').focus()
      return
    }
    const before = saved
    const after = new Set(edges.map(key))
    const kept = edges.filter(e => before.has(key(e)))
    const added = edges.length-kept.length, removed = original.length-kept.length
    const renamed = kept.filter(e => e.nodeName !== before.get(key(e)).nodeName).length
    const adjusted = kept.filter(e => rate(e) !== rate(before.get(key(e)))).length
    const following = kept.filter(e => (e.followName && before.get(key(e)).nameOverride) || (e.followRate && before.get(key(e)).rateOverride)).length
    const prior = original.filter(e => after.has(key(e)))
    const reordered = kept.some((e,i) => key(e) !== key(prior[i]))
    const change = [added && `新增 ${added} 条连线`,removed && `移除 ${removed} 条连线`,
      renamed && `修改 ${renamed} 个节点名称`,adjusted && `修改 ${adjusted} 个节点的流量倍率`,
      following && `${following} 个节点恢复跟随统一设置`,reordered && '调整节点顺序'].filter(Boolean).join('，')
    const syncMessage = data.ratePending ? `继续同步「${esc(profile.name)}」尚未生效的流量倍率。` :
      data.pendingProfile ? `继续同步「${esc(profile.name)}」已保存的入口、中转账号和路由规则。` :
      '按各套规则已保存的连线，重新核对所有用户的入口、中转账号和路由规则。'
    const message = sync ? syncMessage :
      `「${esc(profile.name)}」${change}。保存后共 ${edges.length} 个节点，适用于 ${profile.userCount} 位用户和 ${profile.inviteCount} 份待使用邀请。${adjusted?'新倍率在同步完成后生效。以同步时的实际流量读数为界，此前的用量仍按原倍率计算。':''}${removed?'移除的节点将停止服务。':''}`
    let verify = false, pending = false, accepted = false
    confirmAction(sync?'重新同步链路':'应用链路规则',message,sync?'重新同步':'保存并应用',async form => {
      if (sync) {
        try {
          const result = await api('linksSync',{background:true})
          pending = result?.pending
          accepted = result?.accepted
        } catch (err) {
          if (!err.pending) throw err
          pending = true
          return err.message
        }
      } else if (verify) {
        // A dropped response may mean the change is already committed.
        // Recheck the entire ordered profile without submitting it again.
        let current
        try { current = await api('linksGet',{detailsOnly:true}) }
        catch { throw new Error('暂时无法核对保存结果。草稿已保留，请在恢复连接后重新核对。') }
        const saved = current.profiles.find(p => p.id === profile.id)
        if (!saved || !sameDetails(edges,saved.edges || [])) {
          throw new Error('服务器上的规则与草稿不一致。草稿已保留，请稍后再次核对或返回编辑。')
        }
        pending = current.pending
      } else {
        try {
          const result = await api('linksSave',{version:data.version,profileId:profile.id,
            background:!!(added || removed),
            edges:edges.map(e => e.multiplier == null ? e : {...e,multiplier:rate(e)})})
          pending = result?.pending
          accepted = result?.accepted
        } catch (err) {
          if (err.pending) {
            pending = true
            return err.message
          }
          if (err.status >= 400 && err.status < 500) throw err
          verify = true
          form.querySelector('[type=submit]').dataset.next = '核对保存结果'
          throw new Error('未收到保存确认。草稿已保留，请先核对保存结果，无需重复提交。')
        }
      }
      if (pending) return '链路规则已保存，正在后台同步。完成后请刷新客户端订阅。'
      if (adjusted && !added && !removed && !renamed && !reordered) return '流量倍率已更新，仅影响后续用量'
      return sync ? '已同步链路规则' : '已保存链路规则，请在客户端刷新订阅'
    },() => {
      // A 202 response confirms persistence only. Poll the local task and
      // refresh traffic/inventory once the new grants are actually applied.
      const full = !accepted && (sync || added || removed || data.pending)
      return reload(full ? null : data,pending,accepted)
    })
  }
  find('select').onchange = e => {
    filter = e.target.value
    selected = null
    update()
  }
  root.oninput = e => {
    const field = e.target, i = field.dataset.name ?? field.dataset.multiplier
    if (i == null) return
    const prior = saved.get(key(edges[i]))
    if (field.dataset.multiplier != null) {
      edges[i] = {...edges[i],multiplier:field.value}
      const value = rate(edges[i])
      if (value !== rate(shared(edges[i]))) edges[i].followRate = false
      edges[i].rateOverride = value !== rate(shared(edges[i])) ||
        !!prior?.rateOverride && value === rate(prior) && !edges[i].followRate
      field.setAttribute('aria-invalid', value === null)
      field.nextElementSibling.textContent = value === 0 ? '免费' : '倍'
    } else {
      const nodeName = field.value.trim()
      const differs = nodeName !== shared(edges[i]).nodeName
      const followName = !differs && !!edges[i].followName
      const nameOverride = differs || !!prior?.nameOverride && nodeName === prior.nodeName && !followName
      edges[i] = {...edges[i],nodeName,followName,nameOverride}
      field.setAttribute('aria-invalid', invalidName(nodeName))
    }
    field.closest('label').nextElementSibling.outerHTML = fieldMode(edges[i],Number(i),field.dataset.name != null)
    updateControls()
  }
  root.onclick = e => {
    const b = e.target.closest('button,[data-wire]')
    if (!b || b.disabled) return
    const d = b.dataset
    if (d.op === 'save' || d.op === 'sync') return apply(d.op === 'sync')
    if (d.follow) {
      const i = Number(d.index), edge = edges[i], base = shared(edge)
      edges[i] = d.follow === 'name' ?
        {...edge,nodeName:base.nodeName,nameOverride:false,followName:true} :
        {...edge,multiplier:rate(base),rateOverride:false,followRate:true}
      update()
      find(`[data-${d.follow==='name'?'name':'multiplier'}="${i}"]`).focus()
      return
    }
    if (d.op === 'undo') {
      edges = original.slice()
      detached.clear()
    } else if (d.op === 'cancel') return selectSource(null)
    else if (d.source != null) return selectSource(selected === sources[d.source] ? null : sources[d.source])
    else if (d.target != null) return connect(targets[d.target])
    else if (d.move) return moveNode(Number(d.index),d.move)
    else if (d.remove != null || d.wire != null) disconnect(Number(d.remove ?? d.wire))
    update()
  }
  root.onkeydown = e => {
    if (e.key === 'Escape' && selected) selectSource(null)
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
        selectSource(sources[source.dataset.source])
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
