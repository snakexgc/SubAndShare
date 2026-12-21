import { api, state, inboundKey, esc, icon, toast, modal, confirmAction, size, on, refresh } from './ui.js'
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
  return `<tr>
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
  const warning = unavailable.length ? `<div class="notice warn">本地入站读取失败 · ${unavailable.map(m => esc(m.name)).join('、')}。请检查服务器连接和权限后刷新。</div>` : ''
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
  document.querySelector('#ib-result').innerHTML = table(groups)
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
      return edit ? '入站已更新' : '入站已创建，可在订阅用户中分配'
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

// Include eligible inbounds across servers, even disabled and filtered-out rows.
// Keep the confirmed revisions so retries cannot rotate a successful row twice.
on('ib-rotate', async () => {
  await refresh()
  const rows = state.inbounds.filter(r => r.rotation)
  if (!rows.length) return toast('没有可以轮换的 VLESS · RAW · REALITY 入站')
  const servers = new Set(rows.map(r => r.machineId))
  const unavailable = state.machines.filter(m => m.error || m.inboundError)
  const excluded = state.inbounds.length - rows.length
  const disabled = rows.filter(r => !r.enable).length
  const results = new Map()
  const list = () => rows.map(r => {
    const key = inboundKey(r)
    const result = results.get(key)
    const label = { ok:'已轮换', failed:'未写入', pending:'待核对', skipped:'已跳过' }
    const style = { ok:'green', failed:'failed', pending:'amber', skipped:'' }
    const name = result?.status === 'ok' ? state.inbounds.find(v=>inboundKey(v)===key)?.remark || title(r) : title(r)
    const detail = result ? result.message :
      [r.enable ? '' : '已停用', r.autoRemark ? '轮换备注' : '保留备注', r.rotateMLKEM ? 'ML-KEM-768' : '保留无加密设置'].filter(Boolean).join(' · ')
    return `<div><div><strong>${esc(name)}</strong>
      <div class="hint">${esc(machineName(r))} · ${r.port} · ${esc(detail)}</div></div>
      <span class="tag ${result ? style[result.status] : 'blue'}">${result ? label[result.status] : '待轮换'}</span></div>`
  }).join('')
  const byStatus = status => rows.filter(r => results.get(inboundKey(r))?.status === status)
  let action = 'start'
  const f = modal({
    title:'快速轮换', wide:true, submit:'确认轮换',
    body:`<p class="rotation-lead">将轮换 <strong>${servers.size} 台服务器</strong>上的 <strong>${rows.length} 个入站</strong>${disabled ? '，含 '+disabled+' 个已停用入站' : ''}。列表筛选不影响范围。${excluded ? '另有 '+excluded+' 个不匹配的入站会跳过。' : ''}</p>
      ${unavailable.length ? `<p class="notice warn">无法读取以下服务器，本次将跳过 ${unavailable.map(m=>esc(m.name)).join('、')}。</p>` : ''}
      <div class="rotation-list">${list()}</div>
      <p class="hint">各入站分别更新加解密密钥、REALITY 密钥、ML-DSA-65、Short IDs 和 SpiderX。自动格式的备注也会更新。同时为所有用户更换入口和中转账号的 UUID 与 SubID。分享地址、端口、目标、SNI 和用户额度保持不变。</p>
      <div class="notice warn rotation-note">轮换期间暂停订阅更新。旧节点配置将失效，连接可能中断。请通知用户轮换后刷新原订阅。</div>`,
    async onSubmit(form) {
      if (action === 'done') { form.closest('dialog').close(); return false }
      const check = action === 'check'
      const selected = action === 'start' ? rows : byStatus(check ? 'pending' : 'failed')
      if (!selected.length) return false
      const items = selected.map(r => ({
        ...reference(r), version: check ? results.get(inboundKey(r)).expected : r.rotation
      }))
      more.disabled = true
      go.textContent = check ? '核对中…' : '轮换并核对中…'
      try {
        const data = await api(check ? 'inboundRotateCheck' : 'inboundRotate', { items, retry:action==='retry' })
        for (const item of data.results) results.set(inboundKey(item),item)
        action = 'done'
        await refresh().catch(()=>toast('列表暂时无法刷新，请稍后重试'))
        if (!form.isConnected) return false
        const ok = byStatus('ok').length
        const pending = byStatus('pending').length
        const failed = byStatus('failed').length
        const skipped = byStatus('skipped').length
        form.querySelector('h2').textContent = ok === rows.length ? '轮换完成' : '轮换结果'
        form.querySelector('.fields').innerHTML = `<p class="rotation-lead" role="status">
          <strong>已轮换 ${ok} / ${rows.length}</strong>${pending ? ' · 待核对 '+pending : ''}${failed ? ' · 未写入 '+failed : ''}${skipped ? ' · 跳过 '+skipped : ''}</p>
          <div class="rotation-list">${list()}</div>
          ${data.usersPending ? '<p class="notice warn">用户凭据同步待完成，请在「链路规则」重新同步。</p>' : ''}
          ${pending ? '<p class="hint">重新核对只会读取配置，不会再次生成密钥。</p>' : ''}
          ${ok || pending ? '<p class="notice rotation-note">请通知用户刷新原订阅，获取新的节点配置。</p>' : ''}`
        action = pending ? 'check' : failed ? 'retry' : 'done'
        cancel.hidden = action === 'done'
        cancel.textContent = '关闭'
        more.hidden = !(pending && failed)
        go.dataset.next = pending ? '重新核对' : failed ? '仅重试失败项' : '完成'
      } finally {
        more.disabled = false
      }
      return false
    }
  })
  const footer = f.querySelector('footer')
  footer.classList.add('rotation-actions')
  const cancel = footer.querySelector('[data-action=dismiss]')
  const go = footer.querySelector('[type=submit]')
  const more = document.createElement('button')
  more.type = 'button'
  more.hidden = true
  more.textContent = '仅重试失败项'
  more.onclick = () => { action = 'retry'; f.requestSubmit() }
  footer.insertBefore(more,go)
})
