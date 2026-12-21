import {api, state, esc, icon, toast, modal, refresh, on, connect, clearState} from './ui.js'
import {renderInbounds,openInbound} from './inbounds.js'
import {renderUsers,openUser} from './users.js'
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
 users:['订阅用户','user','创建用户','createUser',renderUsers],
 settings:['系统设置','settings','','',settings]
}
function settings(){
 return `<section class="card settings">
  <div>${icon('link')}<section><h3>订阅访问地址</h3>
  <p class="muted">登录和订阅链接共用同一个站点。留空则使用当前站点地址。</p>
  <code>${esc(state.publicURL || location.origin)}/login?…</code></section><button data-action="url">更改地址</button></div>
  <div>${icon('user')}<section><h3>登录地址</h3>
  <p class="muted">在「订阅用户」中直接创建账号，节点由链路规则统一分配。所有账号登录后先进入「我的节点」，管理员可从该页进入管理后台。</p>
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
 onSubmit:async f=>{await api('publicURL',{url:f.elements.url.value.trim()})}}))
on('password',()=>modal({title:'修改管理密码',body:`<div class="form-grid">
 <label class="full">原密码<input type="password" name="old" autocomplete="current-password" required></label>
 <label class="full">新密码<input type="password" name="password" placeholder="10 至 256 字节" autocomplete="new-password" required></label></div>`,
 submit:'修改并重新登录',onSubmit:async f=>{await api('password',Object.fromEntries(new FormData(f)));signedOut();return false}}))
on('createIB',()=>openInbound())
on('quickIB',b=>openInbound(b.dataset.id))
on('createUser',()=>openUser())
on('logout',async()=>{await api('logout');signedOut()})
on('refresh',async b=>{b.classList.add('rotating');await refresh()})
let logged=false
function adminPage(){
 const key=location.hash.slice(1)
 return Object.hasOwn(views,key) ? key : ''
}
function draw(){
 const page=adminPage()
 if(!page)return location.replace('/portal/')
 logged=true
 const [title,glyph,cta,action,body]=views[page]
 document.title=title+' · SubAndShare'
 const counts={servers:state.machines.length,inbounds:state.inbounds.length,users:state.users.length}
 const now=new Date().toLocaleTimeString('zh-CN',{hour12:false})
 app.innerHTML=`<div class="layout">
 <aside>${brand}
 <nav aria-label="主导航">${Object.entries(views).map(([id,[label,key]])=>`<a href="#${id}" ${id===page?'aria-current="page"':''}>${icon(key)}${label}${counts[id]?`<small>${counts[id]}</small>`:''}</a>`).join('')}</nav>
 <div class="operator"><span class="avatar">${esc(Array.from(state.adminUsername || 'A')[0].toUpperCase())}</span>
 <div title="${esc(state.adminUsername)}">${esc(state.adminUsername || '管理员')}<small>管理员</small></div>
 <button data-action="logout" class="icon" aria-label="退出登录" title="退出登录">${icon('logout')}</button></div></aside>
 <main>
 <header class="bar"><div class="crumb">${icon(glyph)}<span>控制台</span><span class="slash">/</span>${title}</div>
 <div class="actions"><a class="my-nodes" href="/portal/">${icon('nodes')}我的节点</a>
 <span class="muted">更新于 ${now}</span><button class="icon" data-action="refresh" aria-label="刷新数据" title="刷新数据">${icon('refresh')}</button><button class="icon mobile" data-action="logout" aria-label="退出登录">${icon('logout')}</button></div></header>
 <div class="content">
 <div class="heading"><h1>${title}</h1>
 ${cta?`<div class="actions page-actions">
 ${page==='inbounds'?`<button data-action="ib-rotate" ${state.inbounds.some(r=>r.rotation)?'':'disabled'}>${icon('refresh')}快速轮换</button>`:''}
 <button class="primary" data-action="${action}" ${page==='inbounds'&&!state.machines.length?'disabled title="请先添加服务器"':''}>${icon('plus')}${cta}</button></div>`:''}</div>
 ${body()}
 </div>
 </main>
 </div>`
 if(page==='outbounds')mountOutbounds()
 if(page==='links')mountLinks()
}
window.addEventListener('hashchange',()=>{if(logged)draw()})

function signedOut(){
 sessions?.postMessage('changed')
 login()
}

function login(setup=false){
 logged=false
 clearState()
 const title=setup?'注册管理员':'账号登录'
 const hint=setup
  ? '首个账号自动成为管理员。登录后可在管理后台创建其他账号。'
  : '请输入用户名和密码。还没有账号？请联系管理员。'
 document.title=title+' · SubAndShare'
 app.innerHTML=`<main class="signin">
 <section class="login-card">
 <div class="cover">${brand}<img class="graphic" alt="" src="/mesh.svg">
 <div><p class="eyebrow">SUBANDSHARE &nbsp; / &nbsp; NETWORK</p><h2>节点与订阅</h2><p>查看可用节点、订阅链接和剩余流量</p></div></div>
 <form class="login" method="post">${brand}<h1>${title}</h1>
 <p class="muted">${hint}</p>
 <label>用户名<input name="username" required autocomplete="username" spellcheck="false" autocapitalize="none" placeholder="请输入用户名"></label>
 <label>密码<input name="password" type="password" required autocomplete="${setup?'new':'current'}-password" placeholder="${setup?'输入 10 至 256 字节的密码':'请输入密码'}"></label>
 ${setup?'<label>确认密码<input name="repeat" type="password" required autocomplete="new-password" placeholder="再次输入密码"></label>':''}
 <div role="alert" class="dialog-error" hidden></div>
 <button type="submit" class="primary">${setup?'注册并进入':'登录'}${icon('arrow')}</button>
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
   if(setup && password.value!==f.elements.repeat.value)throw new Error('两次输入的密码不一致。')
   await api(setup?'setup':'login',{username:username.value,password:password.value})
   if(!f.isConnected)return
   f.reset()
   sessions?.postMessage('changed')
   location.replace('/portal/')
  }catch(e){
   msg.textContent=e.message
   msg.hidden=false
  }
  finally{btn.disabled=false}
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
