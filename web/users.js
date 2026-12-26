import { api, state, hasGrant, inboundKey, esc, icon, modal, confirmAction, size, on, copy, refresh, refreshDetails, keepSnapshot } from './ui.js'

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
function profileNames() {
  const names = new Map(state.profiles.map(p => [p.id,p.name]))
  return id => names.get(id) || '未知规则'
}
const bindingInvite = u => state.invites.find(i => i.userId === u.id)
const inviteURL = i => new URL(i.link, location.origin).href

function accountLink(u) {
  const status = loginStatus(u)
  if (u.pending && status === 'none') return ''
  const label = status === 'none' ? (bindingInvite(u) ? '查看邀请' : '绑定账号') : '管理账号'
  const text = status === 'none' ? label : status === 'admin' ? loginLabels.admin : u.account.username
  return `<button type="button" class="link account-link" data-action="userAccount" data-id="${esc(u.id)}"
    aria-label="${label} · ${esc(u.name)}" title="${label} · ${esc(text)}">${icon(status === 'admin' ? 'crown' : 'user')}<span>${esc(text)}</span></button>`
}

function row(u, machines, inbounds, profileName) {
  const [label, color] = status(u)
  const used = u.up + u.down
  const profile = esc(profileName(u.profileId))
  const servers = new Set(u.grants.map(g => g.machineId))
  const names = u.grants.map(g => {
    const m = machines.get(g.machineId)
    const i = inbounds.get(inboundKey(g))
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
    <td title="${esc(names)}"><strong title="${profile}">${profile}</strong>
      <div class="muted">${servers.size} 台服务器 · ${u.nodeCount} 个节点</div></td>
    <td title="上传 ${size(u.up)} · 下载 ${size(u.down)}">
      ${size(used)} <span class="muted">/ ${u.total ? size(u.total) : '不限'}</span>
      ${u.total ? `<br><progress aria-label="已用流量" max="${u.total}" value="${Math.min(used, u.total)}"></progress>` : ''}
      <div class="muted">${u.monthly ? '每月 1 日重置' : '累计流量'}</div>
    </td>
    <td>${u.expiryTime ? dateFormat.format(u.expiryTime) : '永久'}</td>
    <td><div class="actions">
      ${u.pending ? (state.linksPending ? '<button data-action="syncNow">重试同步</button>' : action('Retry', 'refresh', '重试' + esc(u.pending), '重试')) : ''}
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

const pageSize = 50
function pager(count, page) {
  if (count <= pageSize) return ''
  const pages = Math.ceil(count / pageSize)
  return `<button data-page="${page-1}" ${page===0?'disabled':''}>上一页</button>
    <span class="muted" role="status">第 ${page+1} / ${pages} 页</span>
    <button data-page="${page+1}" ${page+1>=pages?'disabled':''}>下一页</button>`
}

function userRows(users, page = 0) {
  const machines = new Map(state.machines.map(m => [m.id,m]))
  const inbounds = new Map(state.inbounds.map(i => [inboundKey(i),i]))
  const profileName = profileNames()
  const visible = users.slice(page * pageSize, (page + 1) * pageSize)
  return visible.map(u => row(u, machines, inbounds, profileName)).join('') ||
    '<tr><td colspan="6" class="empty">暂无符合条件的用户</td></tr>'
}

function pendingInvites() {
  if (!state.invites.length) return ''
  const profileName = profileNames()
  return `<details class="card invite-list" open>
    <summary>待使用邀请（${state.invites.length}）<span class="hint">每条链接仅可注册一个账号</span></summary>
    <ul>${state.invites.map(i => `<li>
      <div><strong>${esc(i.name || '以用户名作为显示名称')}</strong> ${i.userId ? '<span class="tag blue">绑定已有订阅</span>' : ''}
        <div class="hint">生成于 ${dateFormat.format(i.createdAt)}</div></div>
      <div>${esc(profileName(i.profileId))} · ${i.total ? size(i.total) : '流量不限'}${i.monthly ? ' · 每月重置' : ''}
        <div class="hint">${i.expiryTime ? dateFormat.format(i.expiryTime) + ' 到期' : '无到期时间'}</div></div>
      <div class="actions">
        <button class="link" data-action="inviteCopy" data-id="${esc(i.id)}">${icon('copy')}复制邀请链接</button>
        <button class="link" data-action="inviteRevoke" data-id="${esc(i.id)}">撤销</button>
      </div></li>`).join('')}</ul>
  </details>`
}

on('inviteCopy', b => {
  const invite = state.invites.find(i => i.id === b.dataset.id)
  if (invite) return copy(inviteURL(invite), '邀请链接')
})
on('inviteRevoke', b => {
  const invite = state.invites.find(i => i.id === b.dataset.id)
  if (!invite) return
  confirmAction('撤销邀请', `确定撤销${invite.name ? '「' + esc(invite.name) + '」的' : ''}邀请链接？撤销后无法再通过此链接注册。`,
    '撤销邀请', async () => {
      await api('inviteRevoke', { id: invite.id })
      return '邀请已撤销'
    }, refreshDetails)
})

export function renderUsers() {
  if (!state.machines.some(m => m.id === serverFilter)) serverFilter = ''
  if (!state.users.length && !serverFilter) {
    const hint = '点击「邀请用户」分配链路规则和流量。对方通过邀请链接注册后，会显示在这里。'
    return `${pendingInvites()}<section class="card"><div class="empty">${icon('user')}<h3>暂无订阅用户</h3>${hint}</div></section>`
  }
  const users = usersOnServer()
  return `${pendingInvites()}<section class="card" id="users-table">
    <div class="toolbar">
      <div class="search">${icon('search')}<input type="search" placeholder="显示名称或登录用户名" aria-label="搜索用户"></div>
      <select name="server" aria-label="按服务器筛选"><option value="">全部服务器</option>
        ${state.machines.map(m => `<option value="${esc(m.id)}" ${m.id === serverFilter ? 'selected' : ''}>${esc(m.name)}</option>`).join('')}
      </select>
      ${state.profiles.length > 1 ? `<select name="profile" aria-label="按链路规则筛选"><option value="">全部链路规则</option>
        ${state.profiles.map(p => `<option value="${esc(p.id)}">${esc(p.name)}</option>`).join('')}
      </select>` : ''}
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
      <thead><tr><th>用户 / 登录账号</th><th>状态</th><th>链路规则</th><th>已用 / 总流量</th><th>到期时间</th><th>操作</th></tr></thead>
      <tbody>${userRows(users)}</tbody>
    </table></div>
    <div class="user-pages" aria-label="用户分页">${pager(users.length, 0)}</div>
  </section>`
}

function filterUsers(table, requestedPage = 0) {
  const query = table.querySelector('input').value.trim().toLowerCase()
  serverFilter = table.querySelector('[name=server]').value
  const filter = table.querySelector('[name=status]').value
  const login = table.querySelector('[name=login]').value
  const profile = table.querySelector('[name=profile]')?.value
  const users = usersOnServer().filter(u => (!filter || status(u)[0] === filter) &&
    (!profile || u.profileId === profile) &&
    (!login || loginStatus(u) === login) &&
    [u.name, u.account.username].some(s => s.toLowerCase().includes(query)))
  table.querySelector('[data-action=users-reset]').hidden = !(serverFilter || profile || query || filter || login)
  table.querySelector('[aria-live]').textContent = `${users.length} 位用户`
  const page = Math.max(0, Math.min(requestedPage, Math.ceil(users.length / pageSize) - 1))
  table.dataset.page = page
  table.querySelector('tbody').innerHTML = userRows(users, page)
  table.querySelector('.user-pages').innerHTML = pager(users.length, page)
}

document.addEventListener('click', e => {
  const button = e.target.closest('#users-table [data-page]')
  if (!button || button.disabled) return
  const table = button.closest('#users-table')
  filterUsers(table, Number(button.dataset.page))
  const first = table.querySelector('tbody button')
  first?.focus({preventScroll:true})
  table.scrollIntoView({block:'start'})
})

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

export const openInvite = () => subscriptionForm(null)
export const openOwner = () => subscriptionForm(null, true)

function subscriptionForm(u, owner = false) {
  const inviting = !u && !owner
  const defaultName = owner ? state.adminUsername : u?.account.username || u?.name || ''
  const expiry = localTime(u?.expiryTime)
  let local = false, details = inviting
  const form = modal({
    title: inviting ? '邀请用户' : owner ? '添加我的订阅' : '编辑用户',
    submit: inviting ? '生成邀请链接' : owner ? '添加订阅' : '保存更改',
    wide: true,
    afterSave: () => {
      if (details) return refreshDetails()
      if (!local) return refresh()
      const table = document.querySelector('#users-table')
      if (table) filterUsers(table, Number(table.dataset.page || 0))
    },
    body: `<div class="form-grid">
      ${inviting ? '<p class="hint full">对方通过链接自行设置用户名和密码，注册后自动启用。每条链接仅限一人使用，订阅到期或撤销邀请后失效。</p>' : ''}
      ${owner ? `<p class="hint full">订阅将绑定管理员账号「${esc(state.adminUsername)}」，可在「我的节点」查看。</p>` : ''}
      <label>显示名称<input name="displayName" value="${esc(u?.name || '')}" placeholder="选填，默认使用登录用户名" autocomplete="off"></label>
      <label>共享总流量（GiB）<input type="number" name="quota" min="0" step="any" required value="${u ? u.total / GiB : ''}" placeholder="填 0 表示不限"></label>
      <label class="full">链路规则<select name="profileId" required>
        ${state.profiles.map(p => `<option value="${esc(p.id)}" ${p.id === (u?.profileId || 'default') ? 'selected' : ''}>${esc(p.name)} · ${p.nodeCount} 个节点</option>`).join('')}
      </select><span class="hint" data-scope></span></label>
      <label>订阅到期时间（本地时间）<input type="datetime-local" name="expiry" value="${expiry}"></label>
      <div><div class="hint">留空表示永久有效</div><div class="actions">
        <button type="button" data-days="30">+30 天</button>
        <button type="button" data-days="90">+90 天</button>
        <button type="button" data-days="0">永久</button>
      </div></div>
      <div class="full user-options">
        ${inviting ? '' : `<label><input type="checkbox" name="enable" ${!u || u.enable ? 'checked' : ''}>启用用户</label>`}
        <label><input type="checkbox" name="monthly" ${!u || u.monthly ? 'checked' : ''}>每月 1 日重置流量</label>
      </div>
      <p class="hint full">按本服务时区重置流量，到期时间不变。取消勾选后用量持续累计。</p>
      ${u && bindingInvite(u) ? '<p class="hint full warning">修改此订阅的授权后，原来的绑定邀请会失效，请重新生成邀请链接。</p>' : ''}
    </div>`,
    onSubmit: async f => {
      const values = new FormData(f)
      const name = values.get('displayName').trim() || defaultName
      const profileId = values.get('profileId')
      const quota = Number(values.get('quota'))
      const total = Math.round(quota * GiB)
      const value = values.get('expiry')
      const expiryTime = value && value === expiry ? u.expiryTime : (value ? new Date(value).getTime() : 0)
      const enable = inviting || values.has('enable')
      if (Array.from(name).length > 64) throw new Error('显示名称最多 64 个字符')
      if (!Number.isSafeInteger(total) || quota < 0 || (quota > 0 && !total)) throw new Error('请检查流量额度')
      if (!Number.isFinite(expiryTime) || expiryTime < 0 || (enable && expiryTime && expiryTime <= Date.now())) {
        throw new Error('请设置未来的到期时间，或留空表示永久')
      }
      const monthly = values.has('monthly')
      const input = { total, expiryTime, monthly }
      if (inviting) return createInvite(f, { name, profileId, input })
      const account = owner ? { forAdmin: true } : { id: u.id }
      const result = await api('userSave', { ...account, name, profileId, input: { ...input, enable } })
      // Trust local-only edits only for this exact snapshot. A concurrent
      // policy change or stale invitation needs a fresh account view.
      if (result.local && u && result.id === u.id && state.users.includes(u) &&
        u.profileId === profileId && u.total === total && u.monthly === monthly &&
        u.enable === enable && u.expiryTime === expiryTime && typeof result.name === 'string') {
        if (result.inviteRevoked || bindingInvite(u)) details = true
        else {
          keepSnapshot()
          u.name = result.name
          local = true
        }
      }
      if (owner) serverFilter = ''
      return owner ? '已添加到「我的节点」' : '用户已更新'
    }
  })
  const select = form.elements.profileId
  const hint = form.querySelector('[data-scope]')
  select.onchange = () => {
    const profile = state.profiles.find(p => p.id === select.value)
    const changed = u && u.profileId !== select.value
    hint.textContent = (!profile?.nodeCount ? '此规则暂无节点。' : '') +
      (changed ? '保存后将切换到所选规则，移除的节点会失效，已用流量保留。' : '仅分配所选规则中的节点，流量按各节点设置的倍率扣除。')
    hint.classList.toggle('warning', !profile?.nodeCount || !!changed)
  }
  select.onchange()
  form.querySelectorAll('[data-days]').forEach(b => b.addEventListener('click', () => {
    const field = form.elements.expiry
    const start = Math.max(Date.now(), new Date(field.value).getTime() || 0)
    const d = new Date(start)
    d.setDate(d.getDate() + Number(b.dataset.days))
    field.value = b.dataset.days === '0' ? '' : localTime(d.getTime())
  }))
}

const findUser = b => state.users.find(u => u.id === b.dataset.id)
on('userEdit', b => {
  const u = findUser(b)
  if (u) subscriptionForm(u)
})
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
  return `<div class="login-field">
    <label for="${id}">${label}</label>
    <div>
      <input id="${id}" name="${key}" type="${password ? 'password' : 'text'}"
        autocomplete="${password && editable ? 'new-password' : 'off'}" spellcheck="false" autocapitalize="none"
        ${editable ? 'required' : 'readonly'} ${editable && password ? 'placeholder="至少 10 个字节"' : ''}>
      ${password && editable ? `<button type="button" class="link" data-generate>${icon('refresh')}随机</button>` : ''}
      ${password ? `<button type="button" class="icon" data-show title="显示密码" aria-label="显示密码">${icon('eye')}</button>` : ''}
      <button type="button" class="icon" data-copy="${key}" title="复制${label}" aria-label="复制${label}">${icon('copy')}</button>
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

function showInvite(invite, enabled) {
  const form = modal({
    title: '邀请链接', submit: '完成', onSubmit: done,
    body: `<div class="login-fields">
      <p class="hint">请将链接私下发送给受邀人。链接只能注册一个账号，订阅到期或撤销邀请后失效。</p>
      ${loginField('link', '邀请链接')}
      ${enabled ? '' : '<p class="hint warning">该订阅已停用。注册后需先启用用户才能登录。</p>'}
      <span class="hint" role="status"></span>
    </div>`
  })
  form.querySelector('footer [data-action=dismiss]').hidden = true
  form.elements.link.value = inviteURL(invite)
  bindLoginFields(form)
  form.elements.link.select()
}

async function createInvite(form, input, enabled = true) {
  const invite = await api('inviteCreate', input)
  if (form.isConnected) showInvite(invite, enabled)
  return '邀请链接已生成'
}

function assignAccount(u) {
  const invite = bindingInvite(u)
  if (invite) return showInvite(invite, u.enable)
  const mine = state.users.some(member => loginStatus(member) === 'admin')
  const expired = u.expiryTime && u.expiryTime <= Date.now()
  const form = modal({
    title: '绑定账号', submit: '生成邀请链接', afterSave: refreshDetails,
    body: `<div class="login-fields">
      <p>为订阅「${esc(u.name)}」生成一次性邀请链接。受邀人注册后将绑定此订阅，原订阅链接、流量和到期时间保持不变。</p>
      ${expired ? '<p class="hint warning">订阅已到期。请先编辑用户延长有效期，再生成邀请。</p>' : ''}
      ${mine ? '' : '<div class="user-options"><label><input type="checkbox" name="forAdmin">绑定到我的管理员账号</label></div>'}
    </div>`,
    onSubmit: async f => {
      if (!f.elements.forAdmin?.checked) return createInvite(f, { userId: u.id }, u.enable)
      await api('accountSet', { id: u.id, forAdmin: true })
      return '已添加到「我的节点」'
    }
  })
  const submit = form.querySelector('[type=submit]')
  const owner = form.elements.forAdmin
  const update = () => {
    if (form.hasAttribute('aria-busy')) return
    submit.disabled = expired && !owner?.checked
    submit.textContent = owner?.checked ? '绑定到我的账号' : '生成邀请链接'
  }
  if (owner) owner.onchange = update
  update()
}

// Show newly assigned credentials only in this dialog. They are never added
// to the subscriber list or written to browser storage.
function passwordReceipt(account, enabled) {
  const form = modal({
    title: '密码已重设', submit: '完成', onSubmit: done,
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

function resetPassword(u) {
  const form = modal({
    title: '重设密码', submit: '保存新密码', afterSave: refreshDetails,
    body: `<div class="login-fields">
      <p class="hint">保存后，旧密码立即失效，用户需在所有设备上重新登录。</p>
      ${loginField('username', '登录用户名')}
      ${loginField('password', '新密码', true)}
      <span class="hint" role="status"></span>
    </div>`,
    onSubmit: async f => {
      const password = f.elements.password.value
      const length = new TextEncoder().encode(password).length
      if (!password.trim() || length < 10 || length > 256) throw new Error('登录密码需要 10 至 256 个字节，不能全为空白')
      await api('accountPassword', { id: u.id, password })
      if (f.isConnected) passwordReceipt({ username: u.account.username, password }, u.enable)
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
    '确认解除', () => api('accountRevoke', { id: u.id }), refreshDetails)
})

for (const [action, title, detail] of [
  ['userReset', '重置流量', '清零所有入站共享的上传和下载计数。因流量耗尽而停用的用户可能会恢复连接。'],
  ['userRotate', '更换订阅链接', '旧链接将立即失效。该用户所有入口和中转账号的 UUID、SubID 都会更换。离线服务器恢复连接后会自动同步，请在同步完成后重新导入订阅。'],
  ['userRetry', '重试', '按上次保存的配置继续处理相关服务器上的任务。'],
  ['userDelete', '删除用户', '同时删除各服务器上的关联客户端、入站授权和流量记录。此操作无法撤销。']
]) {
  on(action, b => {
    const u = findUser(b)
    if (!u) return
    const deleting = action === 'userRetry' && u.pending === '删除'
    const label = action === 'userRetry' ? title + u.pending : title
    const message = deleting ? '继续删除各服务器上的关联客户端和记录。此操作无法撤销。' :
      action === 'userRetry' && u.resetUnconfirmed ? '面板未确认上次清零结果。继续将再次清零该账号，可能清除上次重置后产生的流量。请先核对用量。' : detail
    return confirmAction(label, `<strong>${esc(u.name)}</strong><p>${message}</p>`, label, () => api(action, { id: u.id }))
  })
}
