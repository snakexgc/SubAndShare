import {showTutorial} from './tutorial.js'

const $ = selector => document.querySelector(selector)
const tutorial = location.pathname === '/portal/tutorial'
const meter = $('progress')
const clock = new Intl.DateTimeFormat('zh-CN', {timeStyle: 'medium', hour12: false})
const date = new Intl.DateTimeFormat('zh-CN', {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false
})
const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB', 'EiB']
const states = {
  active: ['正常', '订阅链接暂不可用，请稍后刷新。'],
  expired: ['已到期', '订阅已到期，请联系管理员续期。'],
  exhausted: ['流量已用完', '剩余流量不足，请联系管理员。'],
  disabled: ['已停用', '订阅已停用，请联系管理员。'],
  empty: ['暂无可用节点', '暂无可用节点，请联系管理员。']
}
let link = '', revision = 0
let retryTimer, retryRead
const sessions = 'BroadcastChannel' in window ? new BroadcastChannel('sas-portal-session') : null
const share = $('#share-dialog')

async function api(path, data = {}) {
  const res = await fetch(path, {
    method: 'POST', credentials: 'same-origin', cache: 'no-store', redirect: 'error',
    headers: {'Content-Type': 'application/json', 'X-SAS': '1'},
    body: JSON.stringify(data)
  })
  const result = await res.json().catch(() => null)
  if (!res.ok || !result) {
    const error = new Error(res.status < 500 && result?.error || '暂时无法获取数据，请稍后再试。')
    error.status = res.status
    error.pending = result?.pending === true
    throw error
  }
  return result
}

function size(bytes) {
  let i = 0
  while (bytes >= 1024 && i < units.length - 1) {
    bytes /= 1024
    i++
  }
  return Number(bytes.toFixed(2)) + ' ' + units[i]
}

function message(target, text = '') {
  const el = $(target)
  el.textContent = text
  el.hidden = !text
}

function showLink(visible) {
  const input = $('#link')
  input.value = visible ? link : ''
  input.placeholder = link ? '••••••••••••••••••••••••' : ''
  const button = $('#reveal')
  button.title = (visible ? '隐藏' : '显示') + '订阅链接'
  button.setAttribute('aria-label', button.title)
  button.querySelector('use').setAttribute('href', visible ? '#eye-off' : '#eye')
}

function clearDetails() {
  closeShare()
  link = ''
  showLink(false)
  $('#dashboard').hidden = true
  $('#status').hidden = true
  $('#placeholder').hidden = true
  $('tbody').replaceChildren()
  meter.removeAttribute('value')
  meter.removeAttribute('max')
  for (const key of ['placeholder-title','hint','updated','status','balance','unit','used','total','up','down',
    'expires','cycle','copy-result','node-count','unavailable']) {
    $('#' + key).textContent = ''
  }
  message('#service-error')
}

function clearAccount() {
  revision++
  stopPolling()
  clearDetails()
  $('#who').textContent = ''
  $('#who').removeAttribute('title')
  $('#account').hidden = $('#admin').hidden = true
  $('#guide article').replaceChildren()
  for (const dialog of document.querySelectorAll('dialog')) {
    dialog.close()
    dialog.querySelector('form')?.reset()
  }
}

function goToLogin() {
  clearAccount()
  location.replace('../')
}

function signedOut() {
  sessions?.postMessage('changed')
  goToLogin()
}

// The account controls remain usable even if the 3x-ui panel is offline.
function showAccount(identity) {
  $('#admin').hidden = identity.role !== 'admin'
  $('#who').textContent = identity.username || ''
  $('#who').title = identity.name || identity.username || ''
  $('#loading').hidden = true
  $('#account').hidden = false
}

function placeholder(title, hint) {
  clearDetails()
  $('#placeholder-title').textContent = title
  $('#hint').textContent = hint
  $('#placeholder').hidden = false
}

function offline() {
  placeholder('暂时无法读取订阅', '节点和流量数据暂不可用，请稍后刷新。')
}

function bindDialog(name, submit) {
  const dialog = $('#' + name + '-dialog')
  const form = dialog.querySelector('form')
  const error = dialog.querySelector('[role=alert]')
  const cancel = dialog.querySelector('[type=button]')
  const confirm = dialog.querySelector('[type=submit]')
  const label = confirm.textContent
  $('#' + name).onclick = () => {
    if (dialog.open || confirm.disabled) return
    error.hidden = true
    form.reset()
    showLink(false)
    dialog.showModal()
  }
  dialog.oncancel = event => { if (confirm.disabled) event.preventDefault() }
  dialog.onclose = () => form.reset()
  cancel.onclick = () => dialog.close()
  form.onsubmit = async event => {
    event.preventDefault()
    if (confirm.disabled || !dialog.open) return
    error.hidden = true
    confirm.disabled = cancel.disabled = true
    confirm.textContent = '处理中…'
    try {
      await submit(form.elements)
      dialog.close()
    } catch (e) {
      if (e.status === 401) return goToLogin()
      error.textContent = e instanceof TypeError ? '连接失败，请检查网络后重试。' : e.message
      error.hidden = false
    } finally {
      confirm.disabled = cancel.disabled = false
      confirm.textContent = label
    }
  }
}

bindDialog('password', async ({old, password, repeat}) => {
  const length = new TextEncoder().encode(password.value).length
  if (!password.value.trim() || length < 10 || length > 256) {
    password.focus()
    throw new Error('新密码需要 10 至 256 个字节，不能全为空白。')
  }
  if (password.value !== repeat.value) {
    repeat.focus()
    throw new Error('两次输入的新密码不一致。')
  }
  await api('/api/member/password', {old: old.value, password: password.value})
  signedOut()
})

bindDialog('rotate', async () => {
  const id = revision
  const result = await api('/api/member/rotate')
  if (id !== revision) return
  sessions?.postMessage('link-changed')
  if (result.pending) return waitForSync(++revision, true)
  clearDetails()
  refresh(true)
})

function closeShare() {
  if (share.open) share.close()
  $('#share-value').value = ''
  $('#share-title').textContent = ''
}

$('#share-close').onclick = closeShare
share.onclose = () => { if (!share.open) closeShare() }

function bindNodeCopy(row, node, enabled, name) {
  const copy = row.querySelector('.node-copy')
  copy.setAttribute('aria-label', '复制分享链接 · ' + name)
  if (!enabled || !node.link) {
    copy.disabled = true
    row.querySelector('.no-link').hidden = !enabled
    return
  }
  copy.onclick = async () => {
    const id = revision
    try {
      await navigator.clipboard.writeText(node.link)
      if (id !== revision) return
      const label = copy.querySelector('span')
      label.textContent = '已复制'
      setTimeout(() => { label.textContent = '复制链接' }, 2000)
    } catch {
      if (id !== revision || document.hidden || $('dialog[open]')) return
      showLink(false)
      $('#share-title').textContent = name + ' · 分享链接'
      const input = $('#share-value')
      input.value = node.link
      share.showModal()
      input.focus()
      input.select()
    }
  }
}

function renderNodes(nodes, active) {
  const list = document.createDocumentFragment()
  let available = 0
  for (const node of nodes) {
    const row = $('#node').content.cloneNode(true)
    const enabled = active && node.enable
    if (enabled) available++
    const name = node.name || '未命名节点'
    row.querySelector('strong').textContent = name
    const rate = node.multiplier ?? (node.relay ? 2 : 1)
    row.querySelector('.node-name .muted').textContent = [node.machineName, node.relay && '跨机中转', rate === 0 ? '不扣流量' : rate + ' 倍流量'].filter(Boolean).join(' · ')
    row.querySelector('.protocol').textContent = node.protocol.toUpperCase()
    const transport = node.network === 'tcp' ? 'RAW' : node.network
    row.querySelector('.transport').textContent = [transport, node.security !== 'none' && node.security]
      .filter(Boolean).join(' · ').toUpperCase() || '—'
    row.querySelector('.port').textContent = node.port || '—'
    const badge = row.querySelector('.badge')
    badge.textContent = enabled ? '可用' : node.enable ? '不可用' : '已停用'
    badge.classList.toggle('ok', enabled)
    bindNodeCopy(row, node, enabled, [node.machineName, name].filter(Boolean).join(' · '))
    list.append(row)
  }
  $('tbody').replaceChildren(list)
  $('#node-count').textContent = available + ' / ' + nodes.length + ' 个可用'
  $('#empty').hidden = !!nodes.length
  $('table').hidden = !nodes.length
}

function render(data, rotated) {
  closeShare()
  showAccount(data)
  if (data.status === 'unavailable') return offline()
  if (data.status === 'disabled' && !data.nodes.length) {
    return placeholder('订阅已停用', states.disabled[1])
  }
  if (data.status === 'unassigned') {
    return placeholder('尚未分配订阅', '分配订阅后，可在这里查看流量、订阅链接和授权节点。')
  }
  $('#placeholder').hidden = true
  const active = data.status === 'active'
  const state = Object.hasOwn(states, data.status) ? states[data.status] : states.disabled
  $('#status').textContent = state[0]
  $('#status').classList.toggle('ok', active)
  $('#status').hidden = false

  $('#balance-title').textContent = data.monthly ? '本月剩余流量' : '剩余流量'
  const remaining = data.total ? data.usagePending ? '待核对' : size(Math.max(0, data.remaining)) : '不限'
  const [amount, unit] = remaining.split(' ')
  $('#balance').textContent = amount
  $('#unit').textContent = unit || ''
  const used = data.up + data.down
  $('#up').textContent = size(data.up)
  $('#down').textContent = size(data.down)
  $('#used').textContent = '已用 ' + size(used) + (data.usagePending ? '（部分待核对）' : '')
  $('#total').textContent = data.total ? '共 ' + size(data.total) : '不限流量'
  meter.hidden = !data.total
  if (data.total) {
    meter.max = data.total
    meter.value = Math.min(used, data.total)
  }
  $('#expires').textContent = data.expiryTime ? date.format(data.expiryTime) : '永久有效'
  $('#cycle').textContent = data.monthly ? '每月 1 日（服务时区）' : '不自动重置'
  link = active && data.link ? new URL(data.link, location.origin).href : ''
  showLink(false)
  $('#copy-result').textContent = rotated ? '链接已更换，请重新复制并在客户端更新。' : '仅供本人使用，请妥善保管。'
  $('#rotate').hidden = $('#link-block').hidden = !link
  message('#unavailable', link ? '' : data.status === 'exhausted' && data.monthly
    ? '本月流量已用完，重置后可继续使用。' : state[1])
  renderNodes(data.nodes, active)
  $('#updated').textContent = '更新于 ' + clock.format(new Date())
  $('#dashboard').hidden = false
}

function stopPolling() {
  clearTimeout(retryTimer)
  retryRead = null
}

// Only read the signed-in subscriber's own view. The server resumes the
// saved operation independently, even if the portal is closed.
function waitForSync(id, rotated) {
  placeholder(rotated ? '订阅链接已更换' : '正在同步订阅', '同步完成后会自动显示最新的订阅信息。')
  retryRead = () => {
    if (id === revision && !document.hidden) refresh(rotated, true)
  }
  if (!document.hidden) retryTimer = setTimeout(retryRead, 5000)
}

async function refresh(rotated = false, waiting = false) {
  stopPolling()
  closeShare()
  const id = ++revision
  const button = $('#refresh')
  button.disabled = $('#rotate').disabled = true
  if ($('#dashboard').hidden && !waiting) {
    placeholder(rotated ? '订阅链接已更换' : '正在读取订阅信息…', '正在汇总节点和流量数据。')
  }
  $('#updated').textContent = '正在刷新…'
  message('#service-error')
  try {
    const data = await api('/api/member/me')
    if (id !== revision) return
    if (data.pending || waiting && data.status === 'unavailable') return waitForSync(id, rotated)
    render(data, rotated)
  } catch (error) {
    if (id !== revision) return
    if (error.status === 401) return goToLogin()
    if (error.pending || waiting && (!error.status || error.status >= 500)) return waitForSync(id, rotated)
    offline()
  } finally {
    if (id === revision) button.disabled = $('#rotate').disabled = false
  }
}

let catalogRevision = 0
async function refreshTutorialNav() {
  const id = ++catalogRevision
  try {
    const {tutorials} = await api('/api/member/tutorial')
    if (id === catalogRevision && !$('#account').hidden) $('.portal-nav').hidden = !tutorials.length
  } catch {
    // A tutorial directory error must not interfere with the subscription.
  }
}

$('#refresh').onclick = () => {
  refreshTutorialNav()
  if (retryRead) retryRead()
  else refresh()
}
$('#logout').onclick = async () => {
  const id = ++revision
  stopPolling()
  clearDetails()
  $('#password').disabled = $('#logout').disabled = $('#refresh').disabled = true
  try {
    await api('/api/logout')
    if (id === revision) signedOut()
  } catch (error) {
    if (id !== revision) return
    if (error.status === 401) goToLogin()
    else message('#service-error', '退出失败，请检查网络后重新退出。')
  } finally {
    $('#password').disabled = $('#logout').disabled = $('#refresh').disabled = false
  }
}
$('#reveal').onclick = () => showLink(!$('#link').value)
$('#copy').onclick = async () => {
  if (!link) return
  const id = revision
  try {
    await navigator.clipboard.writeText(link)
    if (id === revision) $('#copy-result').textContent = '已复制订阅链接。'
  } catch {
    if (id !== revision || document.hidden || $('dialog[open]')) return
    showLink(true)
    $('#link').focus()
    $('#link').select()
    $('#copy-result').textContent = '已选中链接，请手动复制。'
  }
}

async function start() {
  const section = tutorial ? location.hash : ''
  if (location.hash !== section || location.search) history.replaceState(null, '', location.pathname + section)
  $(tutorial ? '#nav-guide' : '#nav-nodes').setAttribute('aria-current', 'page')
  if (tutorial) {
    document.title = '使用教程 · SubAndShare'
    $('#loading').textContent = '正在读取教程…'
    $('#node-heading').hidden = true
    $('#guide').hidden = false
  }
  const id = ++revision
  try {
    const auth = await api('/api/auth')
    if (id !== revision) return
    if (!auth.logged || (auth.role !== 'user' && auth.role !== 'admin')) return goToLogin()
    showAccount(auth)
    if (tutorial) {
      $('.portal-nav').hidden = false
      showTutorial(api, () => !$('#account').hidden, goToLogin)
      return
    }
    refreshTutorialNav()
    refresh()
  } catch (error) {
    if (id !== revision) return
    if (error.status === 401) return goToLogin()
    $('#loading').textContent = '暂时无法连接服务，请刷新页面重试。'
  }
}

// Drop stale links and grants in other tabs without sharing any account data.
if (sessions) sessions.onmessage = ({data}) => {
  if (data === 'changed') goToLogin()
  if (!tutorial && data === 'link-changed' && !$('#account').hidden && !$('#logout').disabled) {
    $('#rotate-dialog').close()
    clearDetails()
    refresh(true)
  }
}
document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    clearTimeout(retryTimer)
    showLink(false)
    closeShare()
  } else {
    retryRead?.()
  }
})
window.addEventListener('pagehide', () => {
  clearAccount()
  sessions?.close()
})
window.addEventListener('pageshow', event => {
  if (event.persisted) location.reload()
})
start()
