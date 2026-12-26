import { api, state, inboundKey, esc, icon, toast, modal, confirmAction, size, on, refresh, showRotation } from './ui.js'
import { serverFolders } from './server-folders.js'
import { viewInbound, configPanels, bindAdvanced } from './inbound-view.js'

const owner = row => state.machines.find(m => m.id === row.machineId)
const machineName = row => owner(row)?.name || '未知服务器'
const reference = ({machineId, id}) => ({machineId, id})
const title = r => r.remark || r.tag || `入站 #${r.id}`

let filters = { q: '', server: '', status: '' }
const folders = serverFolders('ib', '入站', 7, () => filters.q.trim() || filters.status || filters.server)

on('viewIB', button => {
  filters = { q: '', server: button.dataset.id, status: '' }
  folders.resetSearch()
  location.hash = 'inbounds'
})

function directories() {
  const q = filters.q.trim().toLowerCase()
  const groups = new Map()
  for (const machine of state.machines) {
    if (!filters.server || filters.server === machine.id) {
      groups.set(machine.id, { machine, rows: [], matches: machine.name.toLowerCase().includes(q) })
    }
  }
  for (const r of state.inbounds) {
    const group = groups.get(r.machineId)
    if (!group || (filters.status && r.enable !== (filters.status === 'on'))) continue
    if (!group.matches && ![r.remark, r.tag, r.port, r.protocol, r.network, r.network === 'tcp' ? 'RAW' : '', r.security, r.shareAddr, r.listen, r.target, r.sni]
      .some(text => String(text ?? '').toLowerCase().includes(q))) continue
    group.rows.push(r)
  }
  return [...groups.values()].filter(g => g.rows.length || (g.matches && !filters.status))
}

function row(r) {
  const action = (name, glyph, label) => `<button type="button" class="icon"
    data-action="ib-${name}" data-id="${r.id}" data-machine="${esc(r.machineId)}"
    title="${label}" aria-label="${label} · ${esc(machineName(r))} · ${esc(title(r))}">${icon(glyph)}</button>`
  const transport = [r.network === 'tcp' ? 'RAW' : r.network, r.security !== 'none' && r.security]
    .filter(Boolean).map(s => s.toUpperCase()).join(' · ')
  const used = size(r.up + r.down)
  return `<tr data-row="${r.id}">
    <td><strong title="${esc(title(r))}">${esc(title(r))}</strong>${r.shareAddr ? `<div class="muted">${esc(r.shareAddr)}</div>` : ''}</td>
    <td><span class="mono">${esc(r.protocol.toUpperCase())}</span>
      <div class="muted">${esc(transport || '—')}</div></td>
    <td class="mono" title="${esc(r.listen || '全部地址')}">${r.port || '—'}</td>
    <td>${r.clients}</td>
    <td title="上传 ${size(r.up)} · 下载 ${size(r.down)}">${used}${r.total ? ` / ${size(r.total)}` : ''}</td>
    <td><span class="tag${r.enable ? ' green' : ''}">${r.enable ? '已启用' : '已停用'}</span></td>
    <td><div class="actions">
      ${action('view', 'eye', '查看配置')}
      ${action('edit', 'edit', '编辑入站')}
      ${action('toggle', 'power', r.enable ? '停用入站' : '启用入站')}
      ${action('delete', 'trash', '删除入站')}
    </div></td>
  </tr>`
}

on('ib-view', button => {
  const r = fromButton(button)
  viewInbound(r, owner(r))
})

function directory({machine, rows}, index) {
  return folders.group({
    machine, key: 'ib-rows-' + index, count: rows.length,
    empty: machine.error || machine.inboundError ? '读取失败' : '',
    tools: `<button type="button" class="link" data-action="quickIB" data-id="${esc(machine.id)}"
      aria-label="创建入站 · ${esc(machine.name)}">${icon('plus')}创建入站</button>`,
    children: rows.map(row).join('')
  })
}

function table(groups) {
  if (!groups.length) return `<div class="empty"><strong>没有匹配的入站</strong>
    <button type="button" class="link" data-action="ib-reset">清除筛选</button></div>`
  return `<div class="table-wrap"><table aria-label="入站列表">
    <thead><tr>${['服务器 / 入站', '协议 / 传输', '端口', '客户端', '已用流量', '状态', '操作']
      .map(name => `<th scope="col">${name}</th>`).join('')}</tr></thead>
    ${groups.map(directory).join('')}</table></div>`
}

export function renderInbounds() {
  const machines = state.machines
  const unavailable = machines.filter(m => m.error || m.inboundError)
  const warning = unavailable.length ? `<div class="notice warn">本地入站读取失败 · ${unavailable.map(m => esc(m.name)).join('、')}。${state.rotationBatch ? '恢复连接后，后台会自动继续轮换。' : '请检查服务器连接和权限后刷新。'}</div>` : ''
  if (!machines.length) {
    return `<section class="card"><div class="empty">${icon('server')}
      <h3>暂无服务器</h3><p class="muted">添加服务器后，系统会自动读取已有入站。</p>
      <button class="link" data-action="create">添加服务器</button></div></section>`
  }
  if (!machines.some(m => m.id === filters.server)) filters.server = ''
  const groups = directories()
  return `${warning}<section class="card" id="ib-browser">
    <div class="toolbar">
      <div class="search">${icon('search')}<input type="search" name="q" aria-label="搜索入站"
        placeholder="搜索服务器、入站或端口" value="${esc(filters.q)}"></div>
      <select name="server" aria-label="按服务器筛选">
        <option value="">全部服务器</option>${machines.map(m => `<option value="${esc(m.id)}"
          ${m.id === filters.server ? 'selected' : ''}>${esc(m.name)}</option>`).join('')}
      </select>
      <select name="status" aria-label="按入站状态筛选">
        <option value="">全部状态</option>
        <option value="on" ${filters.status === 'on' ? 'selected' : ''}>已启用</option>
        <option value="off" ${filters.status === 'off' ? 'selected' : ''}>已停用</option>
      </select>
      <div id="ib-overview">${folders.overview(groups)}</div>
    </div>
    <div id="ib-result">${table(groups)}</div>
  </section>`
}

function redraw() {
  folders.resetSearch()
  const groups = directories()
  document.querySelector('#ib-overview').innerHTML = folders.overview(groups)
  if (!folders.reuseRows(groups)) document.querySelector('#ib-result').innerHTML = table(groups)
}

document.addEventListener('input', ({ target }) => {
  if (!target.closest('#ib-browser .toolbar') || !['q', 'server', 'status'].includes(target.name)) return
  filters[target.name] = target.value
  redraw()
})

on('ib-reset', () => {
  for (const input of document.querySelectorAll('#ib-browser .toolbar [name]')) {
    filters[input.name] = input.value = ''
  }
  redraw()
  document.querySelector('#ib-browser input').focus()
})

function defaultSNI(target) {
  const host = target.trim().replace(/:\d+$/, '')
  return /^[a-z0-9.-]+$/i.test(host) && /[a-z]/i.test(host) ? host : ''
}

function randomRemark() {
  const chars = 'ABCDEFGHJKLMNPQRSTUVWXYZ23456789'
  const bytes = crypto.getRandomValues(new Uint8Array(7))
  return '节点-' + Array.from(bytes, n => chars[n % chars.length]).join('')
}

export function openInbound(machineID = '') {
  const machines = state.machines
  if (!machines.length) return toast('请先添加服务器。')
  const preferred = machineID || filters.server || machines.find(m => m.online)?.id || machines[0].id
  if (!machines.some(m => m.id === preferred)) return toast('服务器已变更，请刷新。')
  realityForm(preferred)
}

function realityForm(preferred, record, values = {}) {
  const edit = Boolean(record)
  const basic = `<div class="form-grid reality-form">
      <div class="full profile">
        <span class="tile">${icon('shield')}</span>
        <div><strong>VLESS · RAW · REALITY</strong>
        <div class="hint">${edit ? '保留当前加密方式' : 'ML-KEM-768 (random)'} · Chrome</div></div>
      </div>
      <label>目标服务器${edit
        ? `<input disabled value="${esc(machineName(record))}">`
        : `<select name="machineId" required>${state.machines.map(m =>
          `<option value="${esc(m.id)}" ${m.id === preferred ? 'selected' : ''}>${esc(m.name)}${m.online === false ? ' · 离线' : ''}</option>`).join('')}</select>`}
      </label>
      <div class="remark-field"><label for="ib-remark">备注</label>
        <div><input id="ib-remark" name="remark" maxlength="64" value="${esc(values.remark ?? randomRemark())}" placeholder="留空自动生成" autocomplete="off">
        <button type="button" class="icon" data-random title="随机备注" aria-label="随机备注">${icon('refresh')}</button></div>
      </div>
      <label>自定义分享地址<input name="shareAddr" required spellcheck="false" autocomplete="off" value="${esc(values.shareAddr)}" placeholder="公网 IP 或域名，不含端口"></label>
      <label>入站端口<input name="port" required type="number" min="1" max="65535" inputmode="numeric" value="${esc(values.port ?? 443)}"></label>
      <label>REALITY 目标<input name="target" required spellcheck="false" autocomplete="off" value="${esc(values.target)}" placeholder="example.com:443"></label>
      <label>SNI<input name="sni" required spellcheck="false" autocomplete="off" value="${esc(values.sni)}" placeholder="默认跟随目标域名"></label>
      <p class="hint full">目标未指定端口时使用 443。SNI 可单独修改，多个域名用逗号分隔。</p>
      <p class="hint full key-note">${edit
        ? `保存后使用 Chrome 指纹，关闭目标自动替换。保留原密钥、Short ID、SpiderX 和已有的 ${record.clients} 个客户端。`
        : '自动生成加解密参数、REALITY 密钥、ML-DSA-65、8 个 Short ID 和 SpiderX。HTTP、TLS、QUIC 嗅探仅用于路由。回落流量不限速，目标自动替换已关闭。'}</p>
    </div>`
  const readForm = f => {
    const input = Object.fromEntries(new FormData(f))
    input.port = Number(input.port)
    return input
  }
  const form = modal({
    title: edit ? '修改入站' : '创建入站',
    submit: edit ? '保存更改' : '创建入站',
    wide: true,
    body: edit ? configPanels(basic, true) : basic,
    async onSubmit(f) {
      const { machineId, ...input } = readForm(f)
      if (edit) {
        await api('inboundUpdate', { ...reference(record), input })
      } else {
        await api('inboundCreate', { machineId, input })
        filters = { q: '', server: '', status: '' }
        folders.expand(machineId)
      }
      return edit ? '入站已更新，关联链路已同步' : '入站已创建'
    }
  })
  if (edit) {
    const initial = readForm(form)
    bindAdvanced(form, record, owner(record), () => {
      const input = readForm(form)
      if (Object.keys(initial).some(k => initial[k] !== input[k])) return input
    })
  }
  const { target, sni, remark } = form.elements
  let auto = !sni.value || sni.value === defaultSNI(target.value)
  target.addEventListener('input', () => {
    if (auto) sni.value = defaultSNI(target.value)
  })
  sni.addEventListener('input', () => {
    auto = !sni.value || sni.value === defaultSNI(target.value)
  })
  sni.addEventListener('blur', () => {
    if (!sni.value && auto) sni.value = defaultSNI(target.value)
  })
  form.querySelector('[data-random]').onclick = () => { remark.value = randomRemark() }
}

function fromButton(button) {
  const { id, machine } = button.dataset
  const record = state.inbounds.find(r => r.machineId === machine && r.id === Number(id))
  if (!record || !owner(record)) throw new Error('入站已变更，请刷新。')
  return record
}

on('ib-edit', async button => {
  const record = fromButton(button)
  const values = await api('inboundGet', reference(record))
  if (!button.isConnected) return
  realityForm(null, record, values)
})

function changeInbound(button, remove) {
  const r = fromButton(button)
  const label = remove ? '删除入站' : r.enable ? '停用入站' : '启用入站'
  const warning = remove ? `此操作会删除该入站，影响关联的 ${r.clients} 个客户端，且无法撤销。`
    : r.enable ? '停用后，客户端将无法通过该入站建立新连接。' : '启用后，服务器将开始监听此端口。'
  confirmAction(label, `${esc(machineName(r))} · ${esc(title(r))}（${r.port}）。${warning}`, label,
    async () => {
      if (remove) await api('inboundDelete', reference(r))
      else await api('inboundToggle', { ...reference(r), enable: !r.enable })
    })
}

on('ib-toggle', button => changeInbound(button, false))
on('ib-delete', button => changeInbound(button, true))

const unreadable = m => m.online === false || m.error || m.inboundError
const rotating = () => !!(state.rotationBatch || state.rotationPending?.length)

export function rotationAction() {
  const enabled = rotating() || state.inbounds.some(r => r.rotation) || state.machines.some(unreadable)
  return `<button data-action="ib-rotate" ${enabled ? '' : 'disabled'}>${icon('refresh')}${rotating() ? '查看轮换进度' : '快速轮换'}</button>`
}

function rotationMode(row) {
  const mode = row.rotationMode || (row.rotateMLKEM ? 'mlkem768_random' : '')
  if (mode === 'none') return 'VLESS 保持无加密'
  const name = mode.replace(/^mlkem768/, 'ML-KEM-768').replace(/^x25519/, 'X25519').replaceAll('_', ' · ')
  return name ? '保留 ' + name : '保留原加密模式'
}

function rotationList(rows, results, phase) {
  const labels = { ok:'已轮换', pending:phase === 'done' ? '未核对' : '待处理', skipped:phase === 'preview' ? '将跳过' : '已跳过' }
  const colors = { ok:'green', pending:'amber', skipped:'' }
  return [...rows.values()].map(r => {
    const result = results.get(inboundKey(r))
    const status = result?.status || (r.rotation ? 'pending' : 'skipped')
    const detail = result ? result.message : (!r.rotation ? '不支持快速轮换' :
      [r.enable ? '' : '已停用', r.autoRemark ? '轮换备注' : '保留备注', rotationMode(r)].filter(Boolean).join(' · '))
    return `<div><div><strong>${esc(title(r))}</strong>
      <div class="hint">${esc([machineName(r), r.port, detail].filter(Boolean).join(' · '))}</div></div>
      <span class="tag ${colors[status] || ''}">${labels[status] || '待核对'}</span></div>`
  }).join('')
}

// A batch owns a single write. Progress checks can discover additional
// inbounds as previously unavailable machines reconnect.
on('ib-rotate', async () => {
  if (!state.rotationBatch) await refresh()
  const resume = !!state.rotationBatch
  if (!resume && rotating()) return toast('正在核对已有轮换任务，请稍后刷新进度')
  const rows = new Map(state.inbounds.map(r => [inboundKey(r), r]))
  const eligible = state.inbounds.filter(r => r.rotation)
  const items = eligible.map(r => ({...reference(r), version:r.rotation}))
  const offline = state.machines.filter(unreadable).map(m => m.id)
  if (!resume && !items.length && !offline.length) return toast('没有支持快速轮换的本地入站')
  const requested = state.rotationBatch || Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2,'0')).join('')
  let batch = requested
  const version = state.rotationVersion
  const results = new Map()
  const names = ids => ids.map(machineId => esc(machineName({machineId}))).join('、')
  const empty = state.machines.filter(m => !unreadable(m) && !state.inbounds.some(r => r.machineId === m.id)).map(m => m.id)
  const coverage = () => empty.length ? `<p class="hint">${names(empty)} 没有本地入站。</p>` : ''
  const disabled = eligible.filter(r => !r.enable).length
  const excluded = rows.size - eligible.length
  const preview = `<p class="rotation-lead">已读取 <strong>${eligible.length} 个可轮换入站</strong>${disabled ? '，含 '+disabled+' 个已停用入站' : ''}。轮换范围包含所有服务器，不受列表筛选影响。${excluded ? '另有 '+excluded+' 个入站不支持轮换，将跳过。' : ''}</p>
    ${offline.length ? `<p class="notice warn">${names(offline)} 暂时离线或无法读取入站。恢复连接后，系统会自动轮换这些服务器上支持的入站，跳过不支持的入站。</p>` : ''}
    ${coverage()}
    <div class="rotation-list">${rotationList(rows, results, 'preview')}</div>
    <p class="hint">保留各入站的 VLESS 加密模式，更新对应密钥及 REALITY 参数。所有用户的入口和中转账号都会更换 UUID 和 SubID，原订阅地址和用户额度保持不变。</p>
    <div class="notice warn rotation-note">旧节点配置将失效，连接可能中断。轮换期间仅临时隐藏尚未就绪的链路，用户可随时刷新原订阅获取已就绪的节点。</div>`
  const form = modal({
    title:resume ? '轮换进度' : '快速轮换', wide:true, submit:resume ? '刷新进度' : '确认轮换',
    body:resume ? '<p role="status">正在读取轮换进度…</p>' : preview
  })
  const dialog = form.closest('dialog')
  const fields = form.querySelector('.fields')
  const go = form.querySelector('[type=submit]')
  const close = form.querySelector('footer [data-action=dismiss]')
  const error = form.querySelector('[role=alert]')
  let submitted = resume, finished = false, timer
  const visible = () => form.isConnected && dialog.open
  function report(data) {
    // Another administrator may have started a rotation after our preview.
    if (data.batch) batch = data.batch
    for (const result of data.results || []) {
      const key = inboundKey(result)
      if (!rows.has(key)) rows.set(key, reference(result))
      results.set(key, result)
    }
    const pending = data.pendingMachines || []
    let ok = 0, skipped = 0
    for (const [key, r] of rows) {
      const result = results.get(key)
      if (result?.status === 'ok') ok++
      else if (result?.status === 'skipped' || (!r.rotation && !result)) skipped++
    }
    const unknown = rows.size - ok - skipped
    const covered = new Set([...results.values()].map(r => r.machineId))
    const uncovered = offline.filter(id => !pending.includes(id) && !covered.has(id))
    finished = data.done === true && !pending.length && !data.usersPending
    const all = finished && ok > 0 && ok === rows.size && !uncovered.length && !empty.length && !data.warning && batch === requested
    form.querySelector('h2').textContent = !finished ? '轮换进度' : all ? '轮换完成' : '轮换结果'
    const top = fields.querySelector('.rotation-list')?.scrollTop || 0
    fields.innerHTML = `<p class="rotation-lead" role="status">
      <strong>已轮换 ${ok} 个入站</strong>${unknown ? ' · '+(finished ? '未核对' : '待处理')+' '+unknown : ''}${skipped ? ' · 已跳过 '+skipped : ''}</p>
      ${batch !== requested ? '<p class="notice warn">已有轮换任务在执行，以下显示该任务的进度。本次没有新建任务。</p>' : ''}
      ${pending.length ? `<p class="notice warn">等待处理的服务器有 ${names(pending)}。离线服务器恢复连接后会自动继续。</p>` : ''}
      ${uncovered.length ? `<p class="notice warn">${names(uncovered)} 尚未返回入站轮换结果。</p>` : ''}
      ${coverage()}
      ${data.warning ? `<p class="notice warn">${esc(data.warning)}</p>` : ''}
      <div class="rotation-list">${rotationList(rows, results, finished ? 'done' : 'pending')}</div>
      ${finished ? (ok ? '<p class="notice rotation-note">请通知用户刷新原订阅，获取新的节点配置。</p>' : '') :
        `<p class="notice rotation-note">${data.usersPending ? '正在同步用户和中转凭据。' : ''}用户可刷新原订阅获取已就绪的节点，其他链路将在就绪后显示。关闭窗口后，后台仍会自动处理。</p>`}`
    close.hidden = finished
    fields.querySelector('.rotation-list').scrollTop = top
    if (!state.rotationBatch || state.rotationBatch === batch || state.rotationBatch === requested) {
      showRotation(finished ? '' : batch, pending)
    }
  }
  // Keep dismissal available while the server is working. A lost response
  // must never turn the next click into another rotation.
  async function run() {
    if (go.disabled || !visible()) return
    clearTimeout(timer)
    if (finished) return dialog.close()
    const start = !submitted
    submitted = true
    close.textContent = '关闭'
    go.disabled = true
    go.textContent = start ? '正在提交…' : '正在刷新…'
    error.hidden = true
    if (start) {
      fields.innerHTML = '<p role="status">正在提交轮换任务，可以关闭此窗口。</p>'
      showRotation(batch, offline)
    }
    try {
      const data = await (start ? api('inboundRotate', {items, offline, batch, version}) : api('inboundRotateCheck', {batch, items:[]}))
      if (visible()) report(data)
    } catch (e) {
      if (!visible()) return
      if (e.status >= 400 && e.status < 500 && !e.pending) {
        finished = true
        close.hidden = true
        fields.innerHTML = '<p role="status">关闭后将重新读取任务状态。</p>'
      } else if (start) {
        fields.innerHTML = '<p role="status">提交结果尚未确认。刷新进度只会读取本次任务的状态。</p>'
      }
      error.textContent = e.message
      error.hidden = false
    } finally {
      go.disabled = false
      go.textContent = finished ? '关闭' : '刷新进度'
      if (!finished && visible()) timer = setTimeout(run, 6000)
    }
  }
  form.onsubmit = event => { event.preventDefault(); run() }
  dialog.addEventListener('close', () => {
    clearTimeout(timer)
    if (submitted && state.machines.length) refresh(true).catch(()=>{})
  }, {once:true})
  if (resume) run()
})
