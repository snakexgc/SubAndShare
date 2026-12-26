import {api, state, esc, icon, toast, modal, refresh, refreshDetails, on, connect, clearState} from './ui.js'
import {renderInbounds,openInbound,rotationAction} from './inbounds.js'
import {renderUsers,openInvite,openOwner} from './users.js'
import {renderMachines} from './machines.js'
import {renderOutbounds,mountOutbounds} from './outbounds.js'
import {renderLinks,mountLinks} from './links.js'

const app=document.querySelector('#app')
const brand='<div class="brand"><img width="34" height="34" src="/logo.svg" alt="">SubAndShare</div>'
const sessions='BroadcastChannel' in window ? new BroadcastChannel('sas-portal-session') : null
const siteURL=()=>new URL(state.portalURL, location.origin).href
const views={
 servers:['服务器','server','添加服务器','create',renderMachines],
 inbounds:['入站管理','inbound','创建入站','createIB',renderInbounds],
 outbounds:['出站管理','outbound','','',renderOutbounds],
 links:['链路规则','route','','',renderLinks],
 users:['订阅用户','user','邀请用户','inviteUser',renderUsers],
 settings:['系统设置','settings','','',settings]
}
function settings(){
 return `<section class="card settings">
  <div>${icon('link')}<section><h3>订阅访问地址</h3>
  <p class="muted">登录、邀请和订阅链接共用同一个站点。留空则使用当前站点地址。</p>
  <code>${esc(state.publicURL || location.origin)}/login?…</code></section><button data-action="url">更改地址</button></div>
  <div>${icon('user')}<section><h3>登录地址</h3>
  <p class="muted">在「订阅用户」中选择链路规则并生成一次性邀请链接。用户自行注册后，可在「我的节点」查看所分配的节点。</p>
  <code>${esc(siteURL())}</code></section><button data-action="copySite">复制地址</button></div>
  <div>${icon('shield')}<section><h3>管理员账号</h3>${state.adminUsername ? `<code>${esc(state.adminUsername)}</code>` : ''}
  <p class="muted">修改密码后，所有管理会话都会失效。已分享的订阅链接保持不变。</p></section><button data-action="password">修改密码</button></div>
 </section><p class="hint">对外开放前，请先完成管理员注册并为整个站点配置 HTTPS。</p>`
}

on('copySite',async()=>{
 const url=siteURL()
 try{await navigator.clipboard.writeText(url);toast('已复制登录地址')}
 catch{
  const f=modal({title:'登录地址',body:`<label>请手动复制<input readonly value="${esc(url)}"></label>`,submit:'完成',
   onSubmit:form=>{form.closest('dialog').close();return false}})
  f.querySelector('input').select()
 }
})
on('url',()=>modal({title:'订阅访问地址',body:`<label>外部地址<input name="url" type="url" placeholder="https://sub.example.com" value="${esc(state.publicURL)}"></label>
 <p class="hint">填写站点首页地址，例如 https://sub.example.com。系统会自动生成订阅链接。</p>`,submit:'保存地址',
 afterSave:refreshDetails, onSubmit:async f=>{await api('publicURL',{url:f.elements.url.value.trim()})}}))
on('password',()=>modal({title:'修改管理密码',body:`<div class="form-grid">
 <label class="full">原密码<input type="password" name="old" autocomplete="current-password" required></label>
 <label class="full">新密码<input type="password" name="password" placeholder="10 至 256 字节" autocomplete="new-password" required></label></div>`,
 submit:'修改并重新登录',onSubmit:async f=>{await api('password',Object.fromEntries(new FormData(f)));signedOut();return false}}))
on('createIB',()=>openInbound())
on('quickIB',b=>openInbound(b.dataset.id))
on('inviteUser',openInvite)
on('addOwner',openOwner)
on('logout',async()=>{await api('logout');signedOut()})
on('refresh',async b=>{
 b.classList.add('rotating')
 try{await refresh()}finally{b.classList.remove('rotating')}
})
let logged=false
function adminPage(){
 const key=location.hash.slice(1)
 return Object.hasOwn(views,key) ? key : ''
}
function draw(previousLinks){
 const page=adminPage()
 if(!page)return location.replace('/portal/')
 logged=true
 const [title,glyph,cta,action,body]=views[page]
 const reset=state.users.find(u=>u.resetUnconfirmed)
 document.title=title+' · SubAndShare'
 const counts={servers:state.machines.length,inbounds:state.inbounds.length,users:state.users.length}
 app.innerHTML=`<div class="layout">
 <aside>${brand}
 <nav aria-label="主导航">${Object.entries(views).map(([id,[label,key]])=>`<a href="#${id}" ${id===page?'aria-current="page"':''}>${icon(key)}${label}${counts[id]?`<small>${counts[id]}</small>`:''}</a>`).join('')}</nav>
 <div class="operator"><span class="avatar">${esc(Array.from(state.adminUsername || 'A')[0].toUpperCase())}</span>
 <div title="${esc(state.adminUsername)}">${esc(state.adminUsername || '管理员')}<small>管理员</small></div>
 <button data-action="logout" class="icon" aria-label="退出登录" title="退出登录">${icon('logout')}</button></div></aside>
 <main>
 <header class="bar"><div class="crumb">${icon(glyph)}<span>控制台</span><span class="slash">/</span>${title}</div>
 <div class="actions"><a class="my-nodes" href="/portal/">${icon('nodes')}我的节点</a>
 <span class="muted" title="最近一次刷新面板数据">更新于 ${esc(state.updatedAt)}</span><button class="icon" data-action="refresh" aria-label="刷新数据" title="刷新数据">${icon('refresh')}</button><button class="icon mobile" data-action="logout" aria-label="退出登录">${icon('logout')}</button></div></header>
 <div class="content">
 <div class="heading"><h1>${title}</h1>
 ${cta?`<div class="actions page-actions">
 ${page==='inbounds'?rotationAction():''}
 ${page==='users'&&!state.users.some(u=>u.account.status==='admin')?`<button data-action="addOwner">${icon('crown')}添加我的订阅</button>`:''}
 <button class="primary" data-action="${action}" ${page==='inbounds'&&!state.machines.length?'disabled title="请先添加服务器"':''}>${icon('plus')}${cta}</button></div>`:''}</div>
 ${reset?`<div class="notice sync-notice" role="status"><div>「${esc(reset.name)}」的流量清零结果尚未确认，后台会继续核对计数。若确认需要再次清零，可在此重试。</div>
 <button data-action="userRetry" data-id="${esc(reset.id)}">${icon('refresh')}重试重置</button></div>`:
 state.rotationBatch?`<div class="notice sync-notice" role="status"><div><strong>快速轮换正在后台进行。</strong>
 ${state.rotationPending?.length?`还有 ${state.rotationPending.length} 台服务器待处理。`:'正在核对入站和用户凭据。'}</div>
 ${page==='inbounds'?'':'<button data-action="ib-rotate">查看轮换进度</button>'}</div>`:
 state.syncPending?`<div class="notice sync-notice" role="status"><div><strong>修改已保存，后台将自动继续同步。</strong>
 <span data-sync-progress>${esc(state.syncProgress)}</span>
 ${state.syncError?`<div>${esc(state.syncError)}</div>`:''}</div><button data-action="syncNow">${icon('refresh')}立即重试</button></div>`:''}
 ${body()}
 </div>
 </main>
 </div>`
 if(page==='outbounds')mountOutbounds()
 if(page==='links')mountLinks(previousLinks)
}
const registrationPage = () => location.pathname === '/register'
window.addEventListener('hashchange',()=>{
 if(registrationPage()) boot()
 else if(logged) draw()
})

function signedOut(){
 sessions?.postMessage('changed')
 login()
}

function registrationMessage(title, text){
 document.title=title+' · SubAndShare'
 app.innerHTML=`<main class="signin"><section class="card login">
 ${brand}<h1>${esc(title)}</h1><p role="status">${esc(text)}</p>
 <a href="/">返回登录页</a></section></main>`
}

function login(setup=false,token='',switching=false){
 logged=false
 clearState()
 const register=setup || !!token
 const title=token?'邀请注册':setup?'注册管理员':'账号登录'
 const hint=token
  ? '请设置登录用户名和密码。此邀请仅可注册一个账号。'+(switching?'注册后将切换到新账号。':'')
  : setup ? '首个账号自动成为管理员。登录后可在管理后台邀请其他用户。'
  : '请输入用户名和密码。还没有账号？请向管理员索取邀请链接。'
 document.title=title+' · SubAndShare'
 app.innerHTML=`<main class="signin">
 <section class="login-card">
 <div class="cover">${brand}<img class="graphic" alt="" src="/mesh.svg">
 <div><p class="eyebrow">SUBANDSHARE &nbsp; / &nbsp; NETWORK</p><h2>节点与订阅</h2><p>查看可用节点、订阅链接和剩余流量</p></div></div>
 <form class="login" method="post">${brand}<h1>${title}</h1>
 <p class="muted">${hint}</p>
 <label>用户名<input name="username" required autocomplete="username" spellcheck="false" autocapitalize="none" placeholder="请输入用户名"></label>
 <label>密码<input name="password" type="password" required autocomplete="${register?'new':'current'}-password" placeholder="${register?'输入 10 至 256 字节的密码':'请输入密码'}"></label>
 ${register?'<label>确认密码<input name="repeat" type="password" required autocomplete="new-password" placeholder="再次输入密码"></label>':''}
 <div role="alert" class="dialog-error" hidden></div>
 <button type="submit" class="primary">${register?'注册并进入':'登录'}${icon('arrow')}</button>
 ${token?'<a href="/">返回登录页</a>':''}
 </form></section></main>`
 const f=app.querySelector('form')
 f.onsubmit=async e=>{
  e.preventDefault()
  const btn=f.querySelector('button')
  if(btn.disabled)return
  const msg=f.querySelector('[role=alert]')
  const {username,password}=f.elements
  msg.hidden=true
  btn.disabled=true
  try{
   if(!username.value.trim() || username.value!==username.value.trim() ||
      Array.from(username.value).length>64 || /\p{Cc}/u.test(username.value)){
    username.focus()
    throw new Error('用户名需为 1 至 64 个字符，不能有首尾空格或控制字符。')
   }
   if(register && password.value!==f.elements.repeat.value)throw new Error('两次输入的密码不一致。')
   const credentials={username:username.value,password:password.value}
   if(token) {
    credentials.token=token
    btn.textContent='正在注册并同步订阅…'
   }
   const result=await api(token?'register':setup?'setup':'login',credentials)
   if(!f.isConnected)return
   f.reset()
   if(token && (result.pending || result.disabled)){
    history.replaceState(null,'','/')
    return registrationMessage('注册成功',result.pending
     ? '账号已创建。后台正在同步订阅，请稍后使用刚设置的账号登录。'
     : '账号已创建。请联系管理员启用订阅后再登录。')
   }
   sessions?.postMessage('changed')
   location.replace('/portal/')
  }catch(e){
   msg.textContent=e.message
   msg.hidden=false
  }
  finally{
   btn.disabled=false
   if(token)btn.innerHTML='注册并进入'+icon('arrow')
  }
 }
}
connect(draw,login)
let bootVersion=0
async function boot(){
 const version=++bootVersion
 logged=false
 clearState()
 app.innerHTML='<div class="loading" role="status">正在连接…</div>'
 try{
  const res=await api('auth')
  if(version!==bootVersion)return
  if(registrationPage()){
   const token=location.hash.slice(1)
   if(!/^[0-9a-f]{64}$/.test(token))return registrationMessage('邀请链接无效','请打开管理员发送的完整邀请链接。')
   try{
    await api('inviteCheck',{token})
    if(version===bootVersion)login(false,token,res.logged)
   }catch(e){
    if(version===bootVersion)registrationMessage('无法使用邀请',e.message)
   }
   return
  }
  if(!res.logged)login(res.setup)
  else if(res.role==='admin' && adminPage())await refresh()
  else location.replace('/portal/')
 }catch(e){
  if(version!==bootVersion)return
  app.innerHTML=`<div class="loading">${esc(e.message)} <button data-action="retry">重新连接</button></div>`
 }
}
if(sessions)sessions.onmessage=({data})=>{if(data==='changed')boot()}
window.addEventListener('pagehide',()=>{
 bootVersion++
 logged=false
 sessions?.close()
 clearState()
 app.replaceChildren()
})
window.addEventListener('pageshow',e=>{if(e.persisted)location.reload()})
on('retry',boot)
boot()
