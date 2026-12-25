import { esc, icon, modal } from './ui.js'

const protocols = {
  freedom:'直连 · freedom', blackhole:'阻断 · blackhole', socks:'SOCKS', http:'HTTP',
  vless:'VLESS', vmess:'VMess', trojan:'Trojan', shadowsocks:'Shadowsocks', dns:'DNS', loopback:'回环 · loopback'
}
const transports = { tcp:'RAW (TCP)', ws:'WebSocket', grpc:'gRPC', httpupgrade:'HTTPUpgrade', xhttp:'XHTTP' }
const strategies = ['AsIs','UseIP','UseIPv4','UseIPv6','UseIPv4v6','UseIPv6v4','ForceIP','ForceIPv4','ForceIPv6','ForceIPv4v6','ForceIPv6v4']
const fingerprints = ['chrome','firefox','safari','ios','android','edge','360','qq','random','randomized','randomizednoalpn']
const methods = ['2022-blake3-aes-128-gcm','2022-blake3-aes-256-gcm','2022-blake3-chacha20-poly1305','aes-256-gcm','chacha20-poly1305','chacha20-ietf-poly1305','xchacha20-ietf-poly1305']
const isObject = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const isProxy = p => p === 'http' || p === 'socks'
const hasStream = p => ['vless','vmess','trojan','shadowsocks'].includes(p)
const canReality = (p,net) => ['vless','trojan'].includes(p) && ['tcp','grpc','xhttp'].includes(net)
const list = text => text.split(/[,，]/).map(s => s.trim()).filter(Boolean)

function preset(protocol, tag) {
  const out = { tag, protocol, settings:{} }
  const server = {address:'', port:443}
  switch (protocol) {
    case 'socks': case 'http':
      out.settings.servers = [{address:'',port:protocol === 'socks' ? 1080 : 8080,users:[]}]
      break
    case 'vless':
      out.settings = {...server, id:'', flow:'xtls-rprx-vision', encryption:'none'}
      out.streamSettings = {network:'tcp',security:'reality',realitySettings:{fingerprint:'chrome'}}
      break
    case 'vmess':
      out.settings.vnext = [{...server, users:[{id:'',security:'auto'}]}]
      out.streamSettings = {network:'tcp',security:'tls'}
      break
    case 'trojan':
      out.settings.servers = [{...server,password:''}]
      out.streamSettings = {network:'tcp',security:'tls'}
      break
    case 'shadowsocks':
      out.settings.servers = [{...server, method:methods[0], password:''}]
      break
    case 'dns': out.settings.rewritePort = 53
  }
  return out
}

function fromJSON(text) {
  let value
  try { value = JSON.parse(text) }
  catch { throw new Error('JSON 格式有误，请检查引号、逗号和括号。') }
  if (!isObject(value) || typeof value.protocol !== 'string' || !value.protocol.trim()) {
    throw new Error('请填写包含 protocol 的单条出站 JSON 对象。')
  }
  for (const key of ['settings','streamSettings','mux']) {
    if (key in value && !isObject(value[key])) throw new Error(`${key} 必须是 JSON 对象。`)
  }
  return value
}

// Import a single node locally. Credentials are never sent to a link parser.
function fromLink(text) {
  let url, credential, remark
  try {
    url = new URL(text)
    credential = decodeURIComponent(url.username)
    remark = decodeURIComponent(url.hash.slice(1)).trim()
  } catch { throw new Error('分享链接格式有误。') }
  const protocol = url.protocol.slice(0,-1)
  if (!['vless','trojan'].includes(protocol) || !credential || !url.hostname || !Number(url.port) ||
      url.password || /[\r\n]/.test(text) || !['','/'].includes(url.pathname)) {
    throw new Error('请粘贴一条完整的 VLESS 或 Trojan 分享链接。')
  }
  const q = url.searchParams
  const network = q.get('type') || 'tcp'
  const security = q.get('security') || (protocol === 'trojan' ? 'tls' : 'none')
  if (!Object.hasOwn(transports,network) || !['none','tls','reality'].includes(security) ||
      (security === 'reality' && !canReality(protocol,network)) ||
      (q.has('headerType') && q.get('headerType') !== 'none') || q.has('extra')) {
    throw new Error('此链接含特殊传输设置，请改用完整的出站 JSON。')
  }
  const server = {address:url.hostname.replace(/^\[|\]$/g,''),port:Number(url.port)}
  const settings = protocol === 'trojan'
    ? {servers:[{...server,password:credential}]}
    : {...server,id:credential,encryption:q.get('encryption') || 'none',flow:q.get('flow') || ''}
  const streamSettings = {network, security}
  if (network === 'grpc') {
    streamSettings.grpcSettings = {serviceName:q.get('serviceName') || '',authority:q.get('authority') || '',multiMode:q.get('mode') === 'multi'}
  } else if (network !== 'tcp') {
    const net = {host:q.get('host') || '',path:q.get('path') || '/'}
    if (network === 'xhttp') net.mode = q.get('mode') || 'auto'
    streamSettings[`${network}Settings`] = net
  }
  if (security === 'reality') {
    streamSettings.realitySettings = {
      fingerprint:q.get('fp') || 'chrome', serverName:q.get('sni') || '', publicKey:q.get('pbk') || '',
      shortId:q.get('sid') || '', spiderX:q.get('spx') || '', mldsa65Verify:q.get('pqv') || ''
    }
  } else if (security === 'tls') {
    const tls = {serverName:q.get('sni') || '', fingerprint:q.get('fp') || ''}
    if (q.get('alpn')) tls.alpn = list(q.get('alpn'))
    streamSettings.tlsSettings = tls
  }
  return {tag:remark || server.address,protocol,settings,streamSettings}
}

function validate(out, tags) {
  const {tag, protocol:p, settings:s, streamSettings:stream} = out
  if (typeof tag !== 'string' || !tag.trim() || tag !== tag.trim() || /\p{Cc}/u.test(tag)) {
    throw new Error('请填写标签，不能包含首尾空格或控制字符。')
  }
  if (tag.startsWith('_bl_') || tag.startsWith('sas-link-') || tag.toLowerCase() === 'blocked' || tag === '-alltags-' || tag === 'api') throw new Error('该标签已被系统保留，请换一个。')
  if (tags.includes(tag)) throw new Error('此服务器已有同名出站，请换一个标签。')
  if (stream?.sockopt?.dialerProxy === tag) throw new Error('前置代理不能指向当前出站。')
  if (isProxy(p) || hasStream(p)) {
    const servers = p === 'vless' ? [s] : p === 'vmess' ? s?.vnext : s?.servers
    if (!Array.isArray(servers) || !servers.length) throw new Error('出站至少需要一个服务器地址和端口。')
    for (const server of servers) {
      if (typeof server?.address !== 'string' || !server.address.trim() || !Number.isInteger(server.port) ||
          server.port < 1 || server.port > 65535) throw new Error('请填写服务器地址和 1 到 65535 之间的端口。')
      if (server.users != null && !Array.isArray(server.users)) throw new Error('users 必须是 JSON 数组。')
      if (isProxy(p)) {
        for (const user of server.users || []) {
          if (!user?.user || !user.pass) throw new Error('认证用户名和密码须同时填写，或同时留空。')
        }
      } else if (p === 'vless') {
        if (!server.id) throw new Error('请填写用户 ID。')
      } else if (p === 'vmess') {
        if (!server.users?.length || server.users.some(user => !user?.id)) throw new Error('请填写用户 ID。')
      } else if (!server.password) throw new Error('请填写出站密码。')
    }
  }
  if (p === 'vless' && s?.flow && !((stream?.network || 'tcp') === 'tcp' && ['tls','reality'].includes(stream?.security)) &&
      (!s.encryption || s.encryption === 'none')) {
    throw new Error('当前传输和加密方式无法使用 Vision，请将流控设为无。')
  }
  if (stream?.security === 'reality') {
    if (!canReality(p,stream.network || 'tcp')) throw new Error('REALITY 需要 VLESS 或 Trojan，并使用 RAW、gRPC 或 XHTTP 传输。')
    const r = stream.realitySettings
    if (!r?.publicKey || !r.serverName) throw new Error('请填写 REALITY 公钥及 SNI。')
    if (r.shortId && !/^(?:[a-f0-9]{2}){1,8}$/i.test(r.shortId)) throw new Error('Short ID 必须是偶数位十六进制字符串，最多 16 位。')
  }
}

// Bind controls to specific wire fields. A form edit patches only changed values,
// preserving options that were supplied by the panel or via the JSON editor.
function renderFields(root, draft, tags) {
  const p = draft.protocol, s = draft.settings || {}, st = draft.streamSettings || {}
  const read = path => path.split('.').reduce((v,k) => v?.[k],draft)
  function field(path,label,options = {}) {
    const {full,choices,required,type='text',placeholder='',fallback='',long} = options
    const raw = read(path) ?? fallback
    const value = Array.isArray(raw) ? raw.join(', ') : String(raw)
    const props = `name="${path}" data-path="${path}" ${required ? 'required' : ''} autocomplete="${type==='password'?'new-password':'off'}" spellcheck="false"`
    let control
    if (choices) {
      const entries = Array.isArray(choices) ? choices.map(v => [v,v]) : Object.entries(choices)
      if (!entries.some(([v]) => value === v)) entries.push([value,value])
      control = `<select ${props}>${entries.map(([v,name]) =>
        `<option value="${esc(v)}" ${v===value?'selected':''}>${esc(name)}</option>`).join('')}</select>`
    } else if (long) {
      control = `<textarea ${props} rows="2" placeholder="${esc(placeholder)}">${esc(value)}</textarea>`
    } else {
      control = `<input ${props} type="${type}" placeholder="${esc(placeholder)}" value="${esc(value)}" ${type==='number'?'min="1" max="65535" inputmode="numeric"':''}>`
    }
    return `<label${full?' class="full"':''}><span${required?' class="ob-required"':''}>${label}</span>${control}</label>`
  }
  const select = (key,label,choices,fallback) => field(key,label,{choices,fallback})
  const section = (title,...fields) => `<section class="ob-section"><h3>${title}</h3><div class="form-grid">${fields.join('')}</div></section>`
  const net = st.network || 'tcp', sec = st.security || 'none'
  const head = `<div class="form-grid">
    ${select('protocol','协议',protocols)}
    ${field('tag','标签',{required:true,placeholder:'同一服务器内唯一'})}
  </div>`
  const serverList = p==='vless' ? undefined : p==='vmess' ? s.vnext : s.servers
  if (!Object.hasOwn(protocols,p) || serverList?.length > 1 || serverList?.[0]?.users?.length > 1 ||
      (hasStream(p) && !Object.hasOwn(transports,net))) {
    root.innerHTML = head + '<div class="ob-section"><p class="hint">此出站使用自定义协议、传输或多条服务器配置，请在 JSON 页编辑详细参数。</p></div>'
    return
  }
  const fields = []
  if (isProxy(p) || hasStream(p)) {
    const base = p === 'vless' ? 'settings' : p === 'vmess' ? 'settings.vnext.0' : 'settings.servers.0'
    fields.push(
      field(`${base}.address`,'服务器地址',{required:true,placeholder:'IP 或域名'}),
      field(`${base}.port`,'端口',{type:'number',required:true})
    )
    if (isProxy(p)) fields.push(
      field(`${base}.users.0.user`,'用户名',{placeholder:'无需认证时留空'}),
      field(`${base}.users.0.pass`,'密码',{type:'password',placeholder:'无需认证时留空'})
    )
    if (p === 'vless') fields.push(
      field('settings.id','用户 ID',{required:true,placeholder:'UUID'}),
      select('settings.flow','流控',{ '':'无','xtls-rprx-vision':'xtls-rprx-vision','xtls-rprx-vision-udp443':'xtls-rprx-vision-udp443' }),
      field('settings.encryption','加密参数',{long:true,full:true,required:true,fallback:'none'})
    )
    if (p === 'vmess') fields.push(
      field(`${base}.users.0.id`,'用户 ID',{required:true,placeholder:'UUID'}),
      select(`${base}.users.0.security`,'加密方式',['auto','aes-128-gcm','chacha20-poly1305'],'auto')
    )
    if (p === 'trojan' || p === 'shadowsocks') {
      fields.push(field(`${base}.password`,'密码',{type:'password',required:true,full:p==='trojan'}))
      if (p === 'shadowsocks') fields.push(select(`${base}.method`,'加密方式',methods,methods[0]))
    }
  }
  if (p === 'freedom') fields.push(
    select('streamSettings.sockopt.domainStrategy','域名解析策略',strategies,'AsIs'),
    field('settings.redirect','重定向地址',{placeholder:'选填，如 example.com:443'})
  )
  if (p === 'blackhole') {
    fields.push(select('settings.response.type','拦截响应',{none:'无响应',http:'HTTP 403',custom:'自定义'},'none'))
    if (s.response?.type === 'custom') fields.push(field('settings.response.customResponseData','自定义内容',{placeholder:'Base64',required:true}))
  }
  if (p === 'dns') fields.push(
    select('settings.rewriteNetwork','改写网络',{'':'保持原网络',tcp:'TCP',udp:'UDP'}),
    field('settings.rewriteAddress','改写地址',{placeholder:'选填，IP 或域名'}),
    field('settings.rewritePort','改写端口',{type:'number',placeholder:'53'})
  )
  if (p === 'loopback') fields.push(field('settings.inboundTag','回环入站标签',{full:true,required:true}))
  let body = head + section('协议设置',...fields)
  if (hasStream(p)) {
    const security = {none:'无',tls:'TLS'}
    if (canReality(p,net)) security.reality = 'REALITY'
    const transport = [
      select('streamSettings.network','传输',transports,'tcp'),
      select('streamSettings.security','安全',security,'none')
    ]
    const key = `streamSettings.${net}Settings`
    if (net === 'grpc') transport.push(field(`${key}.serviceName`,'服务名称'),field(`${key}.authority`,'Authority'))
    else if (net !== 'tcp') {
      transport.push(field(`${key}.host`,'Host'),field(`${key}.path`,'路径',{placeholder:'/'}))
      if (net === 'xhttp') transport.push(select(`${key}.mode`,'模式',['auto','packet-up','stream-up','stream-one'],'auto'))
    }
    if (sec === 'tls' || sec === 'reality') {
      const prefix = `streamSettings.${sec}Settings`
      const reality = sec === 'reality'
      transport.push(
        field(`${prefix}.serverName`,'SNI',{required:reality,placeholder:'example.com'}),
        select(`${prefix}.fingerprint`,'uTLS 指纹',reality ? fingerprints : {'':'默认',...Object.fromEntries(fingerprints.map(i=>[i,i]))},reality ? 'chrome':'')
      )
      if (reality) transport.push(
        field(`${prefix}.publicKey`,'REALITY 公钥',{required:true,full:true}),
        field(`${prefix}.shortId`,'Short ID',{placeholder:'十六进制，最多 16 位'}),
        field(`${prefix}.spiderX`,'SpiderX',{placeholder:'/'}),
        field(`${prefix}.mldsa65Verify`,'ML-DSA-65 Verify',{full:true,long:true,placeholder:'选填'})
      )
      else transport.push(field(`${prefix}.alpn`,'ALPN',{placeholder:'例如 h2, http/1.1',full:true}))
    }
    body += section('传输与安全',...transport)
  }
  const proxies = Object.fromEntries([['','不使用'],...tags.filter(t=>t && t !== draft.tag).map(t=>[t,t])])
  root.innerHTML = body + `<details class="ob-section"><summary>更多设置</summary><div class="form-grid">
    ${field('sendThrough','源 IP',{placeholder:'选填，指定出口 IP'})}
    ${p==='freedom'?'':select('targetStrategy','目标解析策略',strategies,'AsIs')}
    ${select('streamSettings.sockopt.dialerProxy','前置代理',proxies)}
  </div></details>`
}

function writeField(draft, path, value) {
  const parts = path.split('.')
  let target = draft
  for (let i=0; i<parts.length-1; i++) {
    const key = parts[i]
    if (target[key] == null) target[key] = parts[i+1] === '0' ? [] : {}
    if (typeof target[key] !== 'object') throw new Error('参数结构有误，请切换到 JSON 页检查。')
    target = target[key]
  }
  const key = parts.at(-1)
  if (value === '' && key !== 'flow') delete target[key]
  else target[key] = value
}

function uniqueTag(tag,tags) {
  let next = tag
  for (let i=2; tags.includes(next); i++) next = `${tag}-${i}`
  return next
}

export function openOutboundForm({machine, value, mode, tags, onSave, afterSave}) {
  let draft = value ? JSON.parse(JSON.stringify(value)) : preset('freedom','')
  if (mode === 'copy') draft.tag = uniqueTag(`${draft.tag || draft.protocol}-copy`,tags)
  const title = mode === 'edit' ? '编辑出站' : mode === 'copy' ? '复制出站' : '添加出站'
  const form = modal({
    title, submit:mode === 'edit' ? '保存更改' : '添加出站', wide:true, afterSave,
    body:`<div class="ob-editor">
      <div class="config-tabs" role="tablist" aria-label="出站配置">
        <button type="button" role="tab" id="ob-basic-tab" aria-controls="ob-basic" aria-selected="true">基础配置</button>
        <button type="button" role="tab" id="ob-json-tab" aria-controls="ob-raw" aria-selected="false" tabindex="-1">JSON 配置</button>
        <span class="ob-owner muted" title="${esc(machine.name)}">${icon('server')}${esc(machine.name)}</span>
      </div>
      <section id="ob-basic" role="tabpanel" aria-labelledby="ob-basic-tab">
        <details class="ob-import">
          <summary>从分享链接或 JSON 导入</summary>
          <textarea rows="3" aria-label="分享链接或出站 JSON" autocomplete="off" spellcheck="false" placeholder="vless://、trojan:// 或单条出站 JSON"></textarea>
          <div class="actions">
            <span class="hint">导入会替换当前草稿，确认后再保存。</span>
            <button type="button" data-import>导入配置</button>
          </div>
        </details>
        <div role="status" class="hint ob-status"></div>
        <div data-fields></div>
      </section>
      <section id="ob-raw" role="tabpanel" aria-labelledby="ob-json-tab" hidden>
        <div class="actions ob-toolbar">
          <span class="hint">编辑单条出站对象。这里包含完整凭据，请妥善保管。</span>
          <button type="button" data-format>格式化</button>
        </div>
        <textarea class="ob-json" aria-label="出站 JSON" spellcheck="false" autocomplete="off"></textarea>
      </section>
      <p class="hint ob-apply">保存后将应用到该服务器，Xray 可能短暂重启。</p>
    </div>`,
    async onSubmit() {
      if (source.value.trim()) throw new Error('请先点击「导入配置」或清空基础配置中的导入内容。')
      const out = raw.hidden ? readFields() : fromJSON(editor.value)
      validate(out,tags)
      const container = find('.ob-editor')
      container.inert = true
      try { return await onSave(out) }
      finally { container.inert = false }
    }
  })
  const find = selector => form.querySelector(selector)
  const error = find('.dialog-error'), status = find('.ob-status')
  const basic = find('#ob-basic'), raw = find('#ob-raw'), editor = find('.ob-json')
  const source = find('.ob-import textarea')
  const root = find('[data-fields]'), tabs = [...form.querySelectorAll('[role=tab]')]
  const drafts = new Map()
  let controls
  function draw() {
    renderFields(root,draft,tags)
    controls = [...root.querySelectorAll('[data-path]')].map(el => ({el,path:el.dataset.path,initial:el.value}))
  }
  function readFields() {
    const out = JSON.parse(JSON.stringify(draft))
    for (const {el,path,initial} of controls) {
      if (el.value === initial || path === 'protocol') continue
      let next = el.value
      if (el.type === 'number' && next) next = Number(next)
      if (path.endsWith('.alpn') && next) next = list(next)
      writeField(out,path,next)
    }
    if (isProxy(out.protocol)) {
      const server = out.settings?.servers?.[0]
      if (server?.users?.length === 1 && isObject(server.users[0]) && !Object.keys(server.users[0]).length) server.users = []
    }
    return out
  }
  function attempt(action) {
    if (form.hasAttribute('aria-busy')) return
    error.hidden = true
    status.textContent = ''
    try { action() }
    catch (e) {
      error.textContent = e.message
      error.hidden = false
    }
  }
  function replaceDraft(out) {
    draft = out
    drafts.clear()
    draw()
  }
  function switchTab(index) {
    if (raw.hidden === (index === 0)) return
    attempt(()=>{
      if (index === 1) {
        draft = readFields()
        editor.value = JSON.stringify(draft,null,2)
        root.replaceChildren()
      } else replaceDraft(fromJSON(editor.value))
      basic.hidden = index === 1
      raw.hidden = !basic.hidden
      tabs.forEach((tab,i)=>{
        tab.setAttribute('aria-selected',i===index)
        tab.tabIndex = i===index ? 0 : -1
      })
      tabs[index].focus()
    })
  }
  tabs.forEach((tab,index)=>{
    tab.onclick = () => switchTab(index)
    tab.onkeydown = e => {
      if (!['ArrowRight','ArrowLeft','Home','End'].includes(e.key)) return
      e.preventDefault()
      switchTab(e.key==='Home' ? 0 : e.key==='End' ? 1 : 1-index)
    }
  })
  find('[data-format]').onclick = () => attempt(()=>{
    editor.value = JSON.stringify(fromJSON(editor.value),null,2)
  })
  find('[data-import]').onclick = () => attempt(()=>{
    const text = source.value.trim()
    if (!text) throw new Error('请先粘贴分享链接或出站 JSON。')
    const out = text.startsWith('{') ? fromJSON(text) : fromLink(text)
    const tag = root.querySelector('[data-path="tag"]').value
    if (tag) out.tag = tag
    else if (typeof out.tag === 'string' && out.tag) out.tag = uniqueTag(out.tag,tags)
    replaceDraft(out)
    source.value = ''
    find('.ob-import').open = false
    status.textContent = '已导入草稿，请核对标签和连接参数。'
  })
  root.onchange = event => attempt(()=>{
    const el = event.target
    const path = el.dataset.path
    if (!['protocol','streamSettings.network','streamSettings.security','settings.response.type'].includes(path)) return
    const out = readFields()
    if (path === 'protocol') {
      drafts.set(draft.protocol,out)
      draft = drafts.get(el.value) || preset(el.value,out.tag || '')
      draft.tag = out.tag || ''
    } else {
      const st = out.streamSettings
      if (path === 'streamSettings.network') {
        const prev = draft.streamSettings?.network || 'tcp'
        if (prev !== el.value) delete st[`${prev}Settings`]
        if (st.security === 'reality' && !canReality(out.protocol,el.value)) {
          el.value = prev
          throw new Error('请先将安全方式改为 TLS 或无，再选择此传输。')
        }
      }
      if (path === 'streamSettings.security') {
        if (el.value !== 'tls') delete st.tlsSettings
        if (el.value !== 'reality') delete st.realitySettings
        else st.realitySettings ??= {fingerprint:'chrome'}
      }
      if (path === 'settings.response.type' && el.value !== 'custom') delete out.settings.response.customResponseData
      draft = out
    }
    draw()
    controls.find(c=>c.path===path)?.el.focus({preventScroll:true})
  })
  draw()
  return form
}
