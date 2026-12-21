import { api, state, hasGrant, inboundKey, esc, icon, toast, modal, confirmAction, size, on, copy } from './ui.js'

const GiB = 1024 ** 3
const dateFormat = new Intl.DateTimeFormat('zh-CN', {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false
})

function status(u) {
  if (u.pending) return ['待处理', 'amber']
  if (!u.enable) return ['已停用', '']
  if (u.expiryTime && u.expiryTime <= Date.now()) return ['已到期', 'amber']
  if (u.capped || (u.total && u.up + u.down >= u.total)) return ['已耗尽', 'amber']
  return ['已启用', 'green']
}

function loginStatus(u) {
  return u.account.status
}

const loginLabels = { none: '未绑定', active: '用户账号', admin: '我的订阅' }

function accountLink(u) {
  const status = loginStatus(u)
  if (u.pending && status === 'none') return ''
  const label = status === 'none' ? '绑定账号' : '管理账号'
  const text = status === 'none' ? label : status === 'admin' ? loginLabels.admin : u.account.username
  return `<button type="button" class="link account-link" data-action="userAccount" data-id="${esc(u.id)}"
    aria-label="${label} · ${esc(u.name)}" title="${label} · ${esc(text)}">${icon(status === 'admin' ? 'crown' : 'user')}<span>${esc(text)}</span></button>`
}

function row(u) {
  const [label, color] = status(u)
  const used = u.up + u.down
  const servers = new Set(u.grants.map(g => g.machineId))
  const names = u.grants.map(g => {
    const m = state.machines.find(m => m.id === g.machineId)
    const i = state.inbounds.find(i => inboundKey(i) === inboundKey(g))
    return (m?.name || '未知服务器') + ' · ' + (i?.remark || i?.tag || '入站 #' + g.id)
  }).join('、')
  const action = (key, glyph, title, text = '') =>
    `<button data-action="user${key}" data-id="${esc(u.id)}" title="${title}"
      aria-label="${title} · ${esc(u.name)}" class="${text ? 'link' : 'icon'}">${icon(glyph)}${text}</button>`
  const mayDelete = !u.pending
  return `<tr>
    <td><strong title="${esc(u.name)}">${esc(u.name)}</strong>${accountLink(u)}</td>
    <td><span class="tag ${color}">${label}</span>${u.pending ? `<div class="hint">${esc(u.pending)}</div>` : ''}
      ${u.error ? `<div class="hint warning">${esc(u.error)}</div>` : ''}</td>
    <td title="${esc(names)}">${servers.size} 台服务器 · ${u.nodeCount} 个节点<div class="muted">${u.monthly ? '每月 1 日重置' : '累计流量'}</div></td>
    <td title="上传 ${size(u.up)} · 下载 ${size(u.down)}">
      ${size(used)} <span class="muted">/ ${u.total ? size(u.total) : '不限'}</span>
      ${u.total ? `<br><progress aria-label="已用流量" max="${u.total}" value="${Math.min(used, u.total)}"></progress>` : ''}
    </td>
    <td>${u.expiryTime ? dateFormat.format(u.expiryTime) : '永久'}</td>
    <td><div class="actions">
      ${u.pending ? (state.linksPending ? '<a href="#links">链路同步</a>' : action('Retry', 'refresh', '重试' + esc(u.pending), '重试')) : ''}
      ${label === '已启用' && u.link && u.grants.length ? action('Copy', 'copy', '复制订阅链接', '复制链接') : ''}
      ${!u.pending ? action('Edit', 'edit', '编辑用户') : ''}
      ${!u.pending && u.enable ? action('Reset', 'refresh', '重置流量') : ''}
      ${!u.pending && u.enable ? action('Rotate', 'link', '更换订阅链接') : ''}
      ${mayDelete ? action('Delete', 'trash', '删除用户') : ''}
    </div></td>
  </tr>`
}

let serverFilter = ''
on('viewUsers', button => {
  serverFilter = button.dataset.id
  location.hash = 'users'
})

function usersOnServer() {
  return serverFilter ? state.users.filter(u => hasGrant(u, serverFilter)) : state.users
}

function userRows(users) {
  return users.map(row).join('') || '<tr><td colspan="6" class="empty">暂无符合条件的用户</td></tr>'
}

export function renderUsers() {
  if (!state.machines.some(m => m.id === serverFilter)) serverFilter = ''
  if (!state.users.length && !serverFilter) {
    const hint = '创建账号和流量额度后，用户会自动获得链路规则中的节点。'
    return `<section class="card"><div class="empty">${icon('user')}<h3>暂无订阅用户</h3>${hint}</div></section>`
  }
  const users = usersOnServer()
  return `<section class="card" id="users-table">
    <div class="toolbar">
      <div class="search">${icon('search')}<input type="search" placeholder="显示名称或登录用户名" aria-label="搜索用户"></div>
      <select name="server" aria-label="按服务器筛选"><option value="">全部服务器</option>
        ${state.machines.map(m => `<option value="${esc(m.id)}" ${m.id === serverFilter ? 'selected' : ''}>${esc(m.name)}</option>`).join('')}
      </select>
      <select name="status" aria-label="按用户状态筛选"><option value="">全部状态</option>
        ${['已启用','已停用','已到期','已耗尽','待处理'].map(s => `<option>${s}</option>`).join('')}
      </select>
      <select name="login" aria-label="按账号类型筛选"><option value="">全部账号类型</option>
        ${Object.entries(loginLabels).map(([key,label]) => `<option value="${key}">${label}</option>`).join('')}
      </select>
      <button class="link" data-action="users-reset" ${serverFilter ? '' : 'hidden'}>清除筛选</button>
      <span class="muted" aria-live="polite">${users.length} 位用户</span>
    </div>
    <div class="table-wrap"><table>
      <thead><tr><th>用户 / 登录账号</th><th>状态</th><th>链路范围</th><th>已用 / 总流量</th><th>到期时间</th><th>操作</th></tr></thead>
      <tbody>${userRows(users)}</tbody>
    </table></div>
  </section>`
}

function filterUsers(table) {
  const query = table.querySelector('input').value.trim().toLowerCase()
  serverFilter = table.querySelector('[name=server]').value
  const filter = table.querySelector('[name=status]').value
  const login = table.querySelector('[name=login]').value
  const users = usersOnServer().filter(u => (!filter || status(u)[0] === filter) &&
    (!login || loginStatus(u) === login) &&
    [u.name, u.account.username].some(s => s.toLowerCase().includes(query)))
  table.querySelector('[data-action=users-reset]').hidden = !(serverFilter || query || filter || login)
  table.querySelector('[aria-live]').textContent = `${users.length} 位用户`
  table.querySelector('tbody').innerHTML = userRows(users)
}

document.addEventListener('input', e => {
  const table = e.target.closest('#users-table')
  if (table) filterUsers(table)
})

on('users-reset', b => {
  const table = b.closest('#users-table')
  for (const field of table.querySelectorAll('input, select')) field.value = ''
  filterUsers(table)
  table.querySelector('input').focus()
})

function localTime(ms) {
  if (!ms) return ''
  const d = new Date(ms)
  return new Date(ms - d.getTimezoneOffset() * 60000).toISOString().slice(0,16)
}

export function openUser() {
  editUser()
}

function editUser(u) {
  const expiry = localTime(u?.expiryTime)
  const form = modal({
    title: u ? '编辑用户' : '创建用户',
    submit: u ? '保存更改' : '创建用户',
    wide: true,
    body: `<div class="form-grid">
      ${u ? '' : accountFields()}
      <label>显示名称<input name="displayName" value="${esc(u?.name || '')}" placeholder="选填，默认使用登录用户名" autocomplete="off"></label>
      <label>共享总流量（GiB）<input type="number" name="quota" min="0" step="any" required value="${u ? u.total / GiB : ''}" placeholder="填 0 表示不限"></label>
      <label>到期时间（本地时间）<input type="datetime-local" name="expiry" value="${expiry}"></label>
      <div><div class="hint">留空表示永久有效</div><div class="actions">
        <button type="button" data-days="30">+30 天</button>
        <button type="button" data-days="90">+90 天</button>
        <button type="button" data-days="0">永久</button>
      </div></div>
      <div class="full user-options">
        <label><input type="checkbox" name="enable" ${!u || u.enable ? 'checked' : ''}>启用用户</label>
        <label><input type="checkbox" name="monthly" ${!u || u.monthly ? 'checked' : ''}>每月 1 日重置流量</label>
      </div>
      <p class="hint full">按本服务时区重置流量，到期时间不变。取消勾选后用量持续累计。</p>
      <div class="full hint">所有用户共享「链路规则」中的节点。每条连线对应一个节点，跨服务器节点的流量按两倍扣除。</div>
    </div>`,
    onSubmit: async f => {
      const values = new FormData(f)
      const account = u ? { id: u.id } : readAccount(f)
      const username = u ? u.account.username : account.forAdmin ? state.adminUsername : account.username
      const name = values.get('displayName').trim() || username || u?.name
      const quota = Number(values.get('quota'))
      const total = Math.round(quota * GiB)
      const value = values.get('expiry')
      const expiryTime = value && value === expiry ? u.expiryTime : (value ? new Date(value).getTime() : 0)
      const enable = values.has('enable')
      if (!name || Array.from(name).length > 64) throw new Error('显示名称需为 1 至 64 个字符')
      if (!Number.isSafeInteger(total) || quota < 0 || (quota > 0 && !total)) throw new Error('请检查流量额度')
      if (!Number.isFinite(expiryTime) || expiryTime < 0 || (enable && expiryTime && expiryTime <= Date.now())) {
        throw new Error('启用用户时请设置未来的到期时间，或留空表示永久')
      }
      const monthly = values.has('monthly')
      await api('userSave', { ...account, name, input: { total, expiryTime, enable, monthly } })
      if (!u) serverFilter = ''
      if (account.forAdmin) return '已添加到「我的节点」'
      if (!u && f.isConnected) receipt(account, enable)
      return u ? '用户已更新' : '用户已创建'
    }
  })
  if (!u) bindAccount(form)
  form.querySelectorAll('[data-days]').forEach(b => b.addEventListener('click', () => {
    const field = form.elements.expiry
    const start = Math.max(Date.now(), new Date(field.value).getTime() || 0)
    const d = new Date(start)
    d.setDate(d.getDate() + Number(b.dataset.days))
    field.value = b.dataset.days === '0' ? '' : localTime(d.getTime())
  }))
}

const findUser = b => state.users.find(u => u.id === b.dataset.id)
on('userEdit', b => editUser(findUser(b)))
on('userCopy', b => {
  const u = findUser(b)
  if (u && status(u)[0] === '已启用') return copy(u.link)
})

function done(form) {
  form.closest('dialog').close()
  return false
}

function loginField(key, label, editable = false) {
  const password = key === 'password'
  const id = 'login-' + key
  const copyButton = !editable || password
  return `<div class="login-field">
    <label for="${id}">${label}</label>
    <div>
      <input id="${id}" name="${key}" type="${password ? 'password' : 'text'}"
        autocomplete="${password && editable ? 'new-password' : 'off'}" spellcheck="false" autocapitalize="none"
        ${editable ? 'required' : 'readonly'} ${editable && password ? 'placeholder="至少 10 个字节"' : ''}>
      ${password && editable ? `<button type="button" class="link" data-generate>${icon('refresh')}随机</button>` : ''}
      ${password ? `<button type="button" class="icon" data-show title="显示密码" aria-label="显示密码">${icon('eye')}</button>` : ''}
      ${copyButton ? `<button type="button" class="icon" data-copy="${key}" title="复制${label}" aria-label="复制${label}">${icon('copy')}</button>` : ''}
    </div>
  </div>`
}

function bindLoginFields(form) {
  const feedback = form.querySelector('[role=status]')
  const password = form.elements.password
  const show = form.querySelector('[data-show]')
  const reveal = visible => {
    password.type = visible ? 'text' : 'password'
    show.title = visible ? '隐藏密码' : '显示密码'
    show.setAttribute('aria-label', show.title)
  }
  if (show) show.onclick = () => reveal(password.type === 'password')
  const generate = form.querySelector('[data-generate]')
  if (generate) generate.onclick = () => {
    const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_'
    password.value = Array.from(crypto.getRandomValues(new Uint8Array(22)), n => alphabet[n % 64]).join('')
    feedback.textContent = '已生成随机密码'
  }
  form.addEventListener('input', () => { feedback.textContent = '' })
  for (const button of form.querySelectorAll('[data-copy]')) {
    button.onclick = async () => {
      const field = form.elements[button.dataset.copy]
      if (!field.value) return field.focus()
      try {
        await navigator.clipboard.writeText(field.value)
        feedback.textContent = '已' + button.title
      } catch {
        if (field === password) reveal(true)
        field.focus()
        field.select()
        feedback.textContent = '已选中内容，请手动复制'
      }
    }
  }
}

function accountFields() {
  const mine = state.users.find(u => loginStatus(u) === 'admin')
  return `<section class="full account-fields">
    <div class="plan"><strong>登录账号</strong><label>
      <input type="checkbox" name="forAdmin" ${mine ? 'disabled' : ''}>作为我的订阅
    </label></div>
    ${mine ? `<p class="hint">管理员账号已绑定「${esc(mine.name)}」，如需更换，请先解除绑定。</p>` : ''}
    <fieldset data-login>
      ${loginField('username', '登录用户名', true)}
      ${loginField('password', '登录密码', true)}
    </fieldset>
    <p class="hint" data-mine hidden>使用管理员账号「${esc(state.adminUsername)}」登录后，可在「我的节点」中查看本订阅。</p>
    <span class="hint" role="status"></span>
  </section>`
}

function bindAccount(form) {
  bindLoginFields(form)
  const {forAdmin} = form.elements
  const login = form.querySelector('[data-login]')
  forAdmin.onchange = () => {
    login.disabled = login.hidden = forAdmin.checked
    form.querySelector('[data-mine]').hidden = !forAdmin.checked
    form.querySelector('[role=status]').textContent = ''
  }
  forAdmin.onchange()
}

function readAccount(form) {
  if (form.elements.forAdmin?.checked) return { forAdmin: true }
  const username = form.elements.username.value
  const password = form.elements.password.value
  if (!username || username !== username.trim() || Array.from(username).length > 64 || /\p{Cc}/u.test(username)) {
    throw new Error('登录用户名需为 1 至 64 个字符，不能有首尾空格或控制字符')
  }
  const length = new TextEncoder().encode(password).length
  if (!password.trim() || length < 10 || length > 256) throw new Error('登录密码需要 10 至 256 个字节，不能全为空白')
  return { username, password }
}

// Show newly assigned credentials only in this dialog. They are never added
// to the subscriber list or written to browser storage.
function receipt(account, enabled, title = '账号已创建') {
  const form = modal({
    title, submit: '完成', onSubmit: done,
    body: `<div class="login-fields">
      <p class="hint">${enabled ? '用户可使用以下账号登录，查看已授权的节点和订阅。' : '当前用户已停用，启用后即可登录。'}</p>
      ${loginField('link', '登录地址')}
      ${loginField('username', '登录用户名')}
      ${loginField('password', '登录密码')}
      <p class="warning hint">关闭后将无法再次查看此密码，请先复制并妥善保管。</p>
      <span class="hint" role="status"></span>
    </div>`
  })
  form.querySelector('footer [data-action=dismiss]').hidden = true
  form.elements.username.value = account.username
  form.elements.password.value = account.password
  form.elements.link.value = new URL(state.portalURL, location.origin).href
  bindLoginFields(form)
}

function assignAccount(u) {
  const form = modal({
    title: '绑定账号', submit: '确认绑定',
    body: `<p class="hint">为订阅「${esc(u.name)}」设置登录账号。原订阅链接、流量和到期时间保持不变。</p>${accountFields()}`,
    onSubmit: async f => {
      const account = readAccount(f)
      await api('accountSet', { id: u.id, ...account })
      if (account.forAdmin) return '已添加到「我的节点」'
      if (f.isConnected) receipt(account, u.enable, '账号已绑定')
      return '账号已绑定'
    }
  })
  bindAccount(form)
  form.elements.username.value = u.name
}

function resetPassword(u) {
  const form = modal({
    title: '重设密码', submit: '保存新密码',
    body: `<div class="login-fields">
      <p class="hint">保存后，旧密码立即失效，用户需在所有设备上重新登录。</p>
      ${loginField('username', '登录用户名')}
      ${loginField('password', '新密码', true)}
      <span class="hint" role="status"></span>
    </div>`,
    onSubmit: async f => {
      const account = readAccount(f)
      await api('accountPassword', { id: u.id, password: account.password })
      if (f.isConnected) receipt(account, u.enable, '密码已重设')
      return '密码已重设'
    }
  })
  form.elements.username.value = u.account.username
  bindLoginFields(form)
  form.elements.password.focus()
}

on('userAccount', button => {
  const u = findUser(button)
  if (!u) return
  const status = loginStatus(u)
  if (status === 'none') return assignAccount(u)
  const mine = status === 'admin'
  const form = modal({
    title: '管理账号', submit: '完成', onSubmit: done,
    body: `<div class="login-fields">
      <div class="plan"><strong>${esc(u.name)}</strong><span class="tag blue">${loginLabels[status]}</span></div>
      ${loginField('username', '登录用户名')}
      ${loginField('link', '登录地址')}
      ${mine ? '<p class="hint">此订阅已绑定管理员账号。如需修改管理密码，请前往「系统设置」。</p>' : ''}
      <div class="actions">
        ${mine ? '' : '<button type="button" data-reset>重设密码</button>'}
        <button type="button" data-revoke>解除绑定</button>
      </div>
      <span class="hint" role="status"></span>
    </div>`
  })
  form.querySelector('footer [data-action=dismiss]').hidden = true
  form.elements.username.value = mine ? state.adminUsername : u.account.username
  form.elements.link.value = new URL(state.portalURL, location.origin).href
  bindLoginFields(form)
  if (!mine) form.querySelector('[data-reset]').onclick = () => resetPassword(u)
  const detail = mine
    ? '该订阅将从「我的节点」移除。管理员账号和管理权限保持不变。'
    : `账号「${esc(u.account.username)}」将无法登录，现有登录会话立即失效。`
  form.querySelector('[data-revoke]').onclick = () => confirmAction('解除绑定',
    `<strong>${esc(u.name)}</strong><p>${detail}原订阅链接和节点授权仍保留。如需停止节点访问，请在编辑用户时取消「启用用户」。</p>`,
    '确认解除', () => api('accountRevoke', { id: u.id }))
})

for (const [action, title, detail] of [
  ['userReset', '重置流量', '清零所有入站共享的上传和下载计数。因流量耗尽而停用的用户可能会恢复连接。'],
  ['userRotate', '更换订阅链接', '旧链接及该用户全部入口、中转账号的旧 UUID 将失效，请重新导入节点。'],
  ['userRetry', '重试', '按上次保存的配置继续处理相关服务器上的任务。'],
  ['userDelete', '删除用户', '同时删除各服务器上的关联客户端、入站授权和流量记录。此操作无法撤销。']
]) {
  on(action, b => {
    const u = findUser(b)
    if (!u) return
    const deleting = action === 'userRetry' && u.pending === '删除'
    const label = action === 'userRetry' ? title + u.pending : title
    const message = deleting ? '继续删除各服务器上的关联客户端和记录。此操作无法撤销。' : detail
    return confirmAction(label, `<strong>${esc(u.name)}</strong><p>${message}</p>`, label, () => api(action, { id: u.id }))
  })
}
