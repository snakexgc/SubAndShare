import { api, esc, icon, modal } from './ui.js'
import { renderJSON } from './json-code.js'

export function viewInbound(r, machine) {
  const fields = [
    ['服务器', machine.name], ['备注', r.remark || '—'],
    ['自定义分享地址', r.shareAddr || '—'], ['入站端口', r.port || '—'],
    ['协议', r.protocol.toUpperCase()], ['传输与安全', [r.network === 'tcp' ? 'RAW' : r.network, r.security].filter(Boolean).join(' · ').toUpperCase() || '—'],
    ...(r.security === 'reality' ? [['REALITY 目标', r.target || '—'], ['SNI', r.sni || '—']] : []),
    ['客户端', r.clients], ['状态', r.enable ? '已启用' : '已停用']
  ]
  const summary = `<dl class="form-grid inbound-details">${fields.map(([k,v]) =>
    `<div><dt class="muted">${k}</dt><dd>${esc(v)}</dd></div>`).join('')}</dl>`
  const form = modal({
    title: '入站配置', submit: '关闭', wide: true, body: configPanels(summary),
    onSubmit(f) { f.closest('dialog').close(); return false }
  })
  form.querySelector('footer [data-action=dismiss]').hidden = true
  bindAdvanced(form, r, machine)
}

const sections = [['json','全部'], ['settings','设置'], ['streamSettings','Stream'], ['sniffing','Sniffing']]

export function configPanels(basic, edit = false) {
  return `<div role="tablist" aria-label="配置视图" class="config-tabs">
    <button type="button" role="tab" id="summary-tab" aria-selected="true" aria-controls="summary-view">${edit ? '基础配置' : '简略版'}</button>
    <button type="button" role="tab" id="advanced-tab" aria-selected="false" aria-controls="advanced-view" tabindex="-1">高级配置</button>
  </div>
  <section role="tabpanel" id="summary-view" aria-labelledby="summary-tab">${basic}</section>
  <section role="tabpanel" id="advanced-view" aria-labelledby="advanced-tab" hidden>
    <div class="config-source"><h3>入站 JSON 部分</h3><span class="muted" id="json-owner"></span></div>
    <div role="tablist" aria-label="入站 JSON 部分" class="config-tabs sections">
      ${sections.map(([key,label],i) => `<button type="button" role="tab" data-part="${key}" id="section-${key}" aria-controls="section-content" aria-selected="${!i}" tabindex="${i ? -1 : 0}">${label}</button>`).join('')}
    </div>
    <div role="tabpanel" id="section-content" aria-labelledby="section-json">
      <div class="actions config-controls">
        <span id="json-caption" class="hint" role="status"></span>
        <button type="button" id="json-copy" disabled>${icon('copy')}复制 JSON</button>
        <button type="button" class="icon" id="json-refresh" aria-label="重新读取 JSON" title="重新读取 JSON">${icon('refresh')}</button>
      </div>
      <div id="json-code" tabindex="0" aria-label="入站 JSON" hidden></div>
      <div class="hint" id="copy-result" role="status"></div>
    </div>
  </section>`
}

function bindTabs(container, selected) {
  const tabs = [...container.querySelectorAll('[role=tab]')]
  function select(tab) {
    if (tab.getAttribute('aria-selected') === 'true') return
    for (const item of tabs) {
      item.setAttribute('aria-selected', String(item === tab))
      item.tabIndex = item === tab ? 0 : -1
    }
    tab.focus()
    selected(tab)
  }
  for (const tab of tabs) {
    tab.onclick = () => select(tab)
    tab.onkeydown = e => {
      const available = tabs.filter(t => !t.hidden)
      const i = available.indexOf(tab), n = available.length
      const keys = { ArrowLeft: (i+n-1)%n, ArrowRight: (i+1)%n, Home: 0, End: n-1 }
      if (!Object.hasOwn(keys,e.key)) return
      e.preventDefault()
      select(available[keys[e.key]])
    }
  }
  return select
}

// Both dialogs show the same panel record. A draft is a preview of the
// ordinary form submission and is never sent to a panel write endpoint here.
export function bindAdvanced(form, r, machine, draft = () => undefined) {
  const find = selector => form.querySelector(selector)
  const summary = find('#summary-view'), advanced = find('#advanced-view')
  const code = find('#json-code'), caption = find('#json-caption')
  const copy = find('#json-copy'), reload = find('#json-refresh')
  const feedback = find('#copy-result')
  const parts = [...form.querySelectorAll('[data-part]')]
  let revision = 0, data, part = 'json'

  function clear() {
    revision++
    data = undefined
    code.replaceChildren()
    feedback.textContent = ''
    code.hidden = copy.disabled = true
  }
  function display() {
    feedback.textContent = ''
    find('#section-content').setAttribute('aria-labelledby', 'section-' + part)
    if (data) renderJSON(code, data[part])
  }
  const selectPart = bindTabs(find('.sections'), tab => {
    part = tab.dataset.part
    display()
  })
  async function read() {
    clear()
    const current = revision
    const input = draft()
    find('#json-owner').textContent = [machine.name, r.remark || r.tag, input?.port ?? r.port].join(' · ')
    reload.disabled = true
    caption.textContent = '正在读取入站配置…'
    caption.classList.remove('warning')
    try {
      const result = await api('inboundAdvanced', {
        machineId: machine.id, id: r.id,
        tag: r.tag, port: r.port, protocol: r.protocol, listen: r.listen, draft: input
      })
      if (!form.isConnected || current !== revision) return
      data = result
      for (const tab of parts) tab.hidden = !data[tab.dataset.part]
      if (!data[part]) selectPart(parts[0])
      caption.textContent = (input ? '未保存的修改' : '当前入站') + ' · 含敏感参数，请妥善保管'
      code.hidden = copy.disabled = false
      display()
    } catch (error) {
      if (current !== revision || !form.isConnected) return
      caption.textContent = error.message
      caption.classList.add('warning')
    } finally {
      if (current === revision) reload.disabled = false
    }
  }
  reload.onclick = read
  copy.onclick = async () => {
    const current = revision
    try {
      await navigator.clipboard.writeText(code.textContent)
      if (current === revision) feedback.textContent = '已复制当前部分的 JSON'
    } catch {
      if (current !== revision || !form.isConnected) return
      code.focus()
      window.getSelection().selectAllChildren(code)
      feedback.textContent = '已选中 JSON，请手动复制。'
    }
  }
  const simple = find('#summary-tab')
  const selectView = bindTabs(find('.config-tabs'), tab => {
    summary.hidden = tab !== simple
    advanced.hidden = !summary.hidden
    if (advanced.hidden) clear()
    else {
      selectPart(parts[0])
      read()
    }
  })
  form.addEventListener('invalid', () => selectView(simple), true)
  form.closest('dialog').addEventListener('close', clear, { once: true })
}
