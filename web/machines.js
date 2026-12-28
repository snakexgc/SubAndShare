import {api,state,hasGrant,esc,icon,size,modal,confirmAction,on,refresh} from './ui.js'
import {versionControls} from './machine-versions.js'
import {openBatchVersions} from './batch-versions.js'

const machine=id=>state.machines.find(m=>m.id===id)
const selected=new Set()
const host=m=>new URL(m.url).host
const readResult=m=>m.inboundError?'入站读取失败 · '+m.inboundError:
 m.localCount===0?'暂无本地入站':`已读取 ${m.localCount} 个本地入站`

function countLink(m, action, label, count){
 return `<button class="link server-count" data-action="${action}" data-id="${esc(m.id)}"
   aria-label="${label} · ${esc(m.name)} · ${count}" title="${label}">${count} ${icon('arrow')}</button>`
}

function monthTraffic(t){
 if(!t)return '<span class="muted">待采样</span>'
 return `<strong>${size(t.total)}${t.stale?' <small class="warning">上次采样</small>':''}</strong>
 <div class="muted"><span>上传 ${size(t.up)}</span><span>下载 ${size(t.down)}</span></div>`
}

function serverRow(m){
 const users=state.users.filter(u=>hasGrant(u,m.id)).length
 const action=(key,svg,label,text=false)=>`<button data-action="${key}" data-id="${esc(m.id)}" aria-label="${label} · ${esc(m.name)}" class="${text?'link':'icon'}" title="${label}">${icon(svg)}${text?label:''}</button>`
 return `<tr>
 <td><div class="identity">
 <input type="checkbox" data-machine-select value="${esc(m.id)}" id="select-${esc(m.id)}" aria-label="选择服务器 · ${esc(m.name)}"
  ${selected.has(m.id)?'checked':''} ${m.online?'':'disabled title="服务器离线"'}>
 <div><label for="select-${esc(m.id)}"><strong>${esc(m.name)}</strong></label><div class="mono muted">${esc(host(m))}</div></div></div></td>
 <td>${m.online?`<span class="health"><i></i>在线</span><span class="muted ms">${m.latency} ms</span>`:`<span class="health off"><i></i>离线</span>`}
 ${[m.error,m.inboundError,m.clientError].filter(Boolean).map(s=>`<div class="hint warning">${esc(s)}</div>`).join('')}</td>
 <td>${m.inboundError?'<span class="warning">读取失败</span>':m.localCount==null?'—':countLink(m,'viewIB','查看入站',m.localCount)}</td>
 <td>${countLink(m,'viewUsers','查看授权用户',users)}</td>
 <td class="server-versions" data-versions-for="${esc(m.id)}">${versionControls(m)}</td>
 <td class="server-traffic">${monthTraffic(m.monthTraffic)}</td>
 <td><div class="actions server-actions">
 ${action('quickIB','plus','创建入站',true)}
 ${action('openOB','outbound','出站管理')}
 ${action('openLinks','route','链路规则')}
 ${action('edit','edit','编辑服务器')}
 <div class="server-controls">
 ${action('remove','trash','移除服务器',true)}
 ${action('machineReset','shield','重置服务器',true)}
 </div></div></td></tr>`
}

export function renderMachines(){
 selected.clear()
 const total=state.machines.length
 if(!total)return `<section class="card empty first">
 <div class="starter"><span>${icon('server')}</span><i></i><span>${icon('inbound')}</span><i></i><span>${icon('user')}</span></div>
 <h2>接入第一台服务器</h2>
 <p class="muted">填写 3x-ui 面板地址和登录信息，保存后自动读取这台服务器的入站。</p>
 <button data-action="create">${icon('plus')}添加服务器</button>
 </section>`
 const online=state.machines.filter(m=>m.online).length
 const enabled=state.inbounds.filter(i=>i.enable).length
 return `<section class="overview">
 <div class="metric"><span>在线服务器</span><strong>${online}<small> / ${total}</small></strong></div>
 <div class="metric"><span>已启用入站</span><strong>${state.machines.some(m=>m.localCount!=null)?`${enabled}<small> / ${state.inbounds.length}</small>`:'—'}</strong></div>
 <div class="metric"><span>订阅用户</span><strong>${state.users.length}</strong></div>
 </section>
 <section class="card" id="fleet">
 <div class="toolbar"><h2>服务器列表</h2><div class="search">${icon('search')}<input type="search" aria-label="搜索服务器" placeholder="搜索名称、地址"></div>
 <select aria-label="按连接状态筛选"><option value="">全部状态</option><option value="online">在线</option><option value="offline">离线</option></select>
 <div class="fleet-batch">
  <label><input type="checkbox" data-select-all ${online?'':'disabled'} aria-label="全选筛选结果中的在线服务器">全选在线</label>
  <span class="muted" data-selected-count role="status">已选 0 台</span>
  <button class="link" data-clear-selection hidden>清空</button>
  <div class="actions">
   <button data-action="batchVersions" data-component="panel" disabled>${icon('up')}批量升级面板</button>
   <button data-action="batchVersions" data-component="xray" disabled>${icon('refresh')}批量切换 Xray</button>
  </div>
 </div></div>
 <div class="table-wrap"><table><thead><tr><th>服务器</th><th>连接状态</th><th>本地入站</th><th>授权用户</th><th>版本管理</th><th>本月流量</th><th>操作</th></tr></thead>
 <tbody>${state.machines.map(serverRow).join('')}</tbody></table></div>
 </section>
 <p class="hint">本月流量从当月首次采样起，按每台服务器本地入站的上传和下载量累计。每月按 SubAndShare 所在时区归零。</p>`
}

function updateSelection(box){
 const all=box.querySelector('[data-select-all]')
 const visible=box.querySelectorAll('[data-machine-select]:enabled').length
 const checked=box.querySelectorAll('[data-machine-select]:checked').length
 const hidden=selected.size-checked
 all.disabled=!visible
 all.checked=visible>0 && checked===visible
 all.indeterminate=checked>0 && checked<visible
 box.querySelector('[data-selected-count]').textContent=`已选 ${selected.size} 台`+(hidden?`（含隐藏的 ${hidden} 台）`:'')
 box.querySelector('[data-clear-selection]').hidden=!selected.size
 for(const b of box.querySelectorAll('[data-action=batchVersions]'))b.disabled=!selected.size
}

function selectVisible(box,checked){
 for(const field of box.querySelectorAll('[data-machine-select]:enabled')){
  field.checked=checked
  if(checked)selected.add(field.value)
  else selected.delete(field.value)
 }
 updateSelection(box)
}

document.addEventListener('click',e=>{
 const clear=e.target.closest('#fleet [data-clear-selection]')
 if(!clear)return
 selected.clear()
 selectVisible(clear.closest('#fleet'),false)
})

document.addEventListener('input',e=>{
 const box=e.target.closest('#fleet')
 if(!box)return
 const field=e.target
 if(field.matches('[data-select-all]'))return selectVisible(box,field.checked)
 if(field.matches('[data-machine-select]')){
  if(field.checked)selected.add(field.value)
  else selected.delete(field.value)
  return updateSelection(box)
 }
 const q=box.querySelector('input[type=search]').value.trim().toLowerCase()
 const status=box.querySelector('select').value
 const rows=state.machines.filter(m=>(!status||m.online===(status==='online'))&&[m.name,host(m)].some(s=>s.toLowerCase().includes(q)))
 box.querySelector('tbody').innerHTML=rows.map(serverRow).join('')||'<tr><td colspan="7" class="empty">没有匹配的服务器</td></tr>'
 updateSelection(box)
})

on('batchVersions',button=>{
 const machines=state.machines.filter(m=>m.online && selected.has(m.id))
 if(machines.length && button.isConnected)openBatchVersions(machines,button.dataset.component,button.closest('#fleet'))
})

function editor(m){
 const values=f=>({...Object.fromEntries(new FormData(f)),id:m?.id||''})
 const form=modal({
  title:m?'编辑服务器':'添加服务器',submit:m?'保存更改':'保存服务器',
  body:`<div class="form-grid">
  <label class="full">服务器名称<input name="name" required maxlength="64" placeholder="例如 香港 01" value="${esc(m?.name)}"></label>
  <label class="full">3x-ui 面板完整地址<input required type="url" name="url" spellcheck="false" placeholder="https://panel.example.com:2053/访问路径/" value="${esc(m?.url)}" autocomplete="off"></label>
  <div class="hint full">填写登录页地址，包含端口和访问路径。请勿附加 /panel/api-docs。</div>
  <label class="full">认证方式<select name="mode"><option value="password">用户名和密码</option><option value="token" ${m?.mode==='token'?'selected':''}>管理员 API Token</option></select></label>
  <label data-mode="password">面板用户名<input name="username" value="${esc(m?.username)}" autocomplete="off"></label>
  <label data-mode="password">面板密码<input type="password" name="password" autocomplete="new-password" placeholder="${m?'留空保留原密码':''}"></label>
  <label data-mode="token" class="full">管理员 API Token<input type="password" name="token" autocomplete="new-password" placeholder="${m?'留空保留原令牌':'请输入 admin 权限令牌'}"></label>
  <details class="full" ${m?.pin?'open':''}><summary>证书设置</summary>
  <label>证书 SHA-256 指纹（可选）<input name="pin" value="${esc(m?.pin)}" placeholder="自签证书可填写 Base64 或十六进制指纹"></label></details>
  <div class="full notice warn" hidden id="http-warn">HTTP 会明文传输凭据，仅适合受信任的测试网络。</div>
  <div class="actions full"><button type="button" id="test">${icon('pulse')}测试连接</button><span role="status" class="hint"></span></div>
  </div>`,
  onSubmit:async f=>{
   const saved=await api('machineSave',values(f))
   return '已保存服务器 · '+readResult(saved)
  }
 })
 const result=form.querySelector('[role=status]')
 const mode=form.elements.mode
 const adjust=()=>{
  result.textContent=''
  form.querySelector('#http-warn').hidden=!/^http:\/\//i.test(form.elements.url.value)
  for(const l of form.querySelectorAll('[data-mode]')){
   l.hidden=mode.value!==l.dataset.mode
   const input=l.querySelector('input')
   input.disabled=l.hidden
   input.required=!m||m.mode!==mode.value||input.name==='username'
  }
 }
 form.addEventListener('input',adjust)
 adjust()
 const test=form.querySelector('#test')
 test.onclick=async()=>{
  if(!form.reportValidity())return
  test.disabled=true
  result.textContent='连接中…'
  try{const st=await api('machineTest',values(form));result.textContent='连接成功 · '+st.version+' · '+readResult(st)}
  catch(e){result.textContent=e.message}finally{test.disabled=false}
 }
}
on('create',()=>editor())
on('edit',b=>editor(machine(b.dataset.id)))
on('remove',b=>{
 const m=machine(b.dataset.id)
 confirmAction('移除服务器',`仅移除 SubAndShare 与「${esc(m.name)}」的管理连接。原 3x-ui 面板上的入站、出站和路由均保留。`,'移除服务器',async()=>{await api('machineDelete',{id:m.id})})
})

const resetCounts={
 inbounds:'本地入站',sources:'出站订阅源',outbounds:'自定义出站',routes:'自定义路由',
 balancers:'负载均衡',links:'关联链路',profiles:'涉及规则',users:'受影响用户'
}
on('machineReset',button=>{
 const m=machine(button.dataset.id)
 if(!m || !button.isConnected)return
 const {id,name}=m
 let preview,uncertain=false
 const form=modal({
  title:`重置服务器「${name}」`,submit:'确认重置服务器',wide:true,
  body:`<section class="server-reset">
   <p class="reset-warning"><strong>此操作不可撤销。</strong> 将直接修改 <bdi>${esc(host(m))}</bdi> 上的 3x-ui 配置。</p>
   <div class="reset-heading"><strong role="status"></strong>
    <button type="button" class="link" data-preview>${icon('refresh')}重新读取预览</button></div>
   <dl class="reset-counts" hidden></dl>
   <ul>
    <li>删除全部本地入站，包括非本系统创建的入站。相关连接将中断。</li>
    <li>删除全部出站订阅源。整个 Xray 模板恢复为面板默认值，包括出站、路由、负载均衡、DNS 和策略。</li>
    <li>移除所有关联链路。跨服链路两端的对应授权和托管路由也会清理。</li>
    <li>保留管理连接、用户账号、订阅地址和已统计流量。建议先备份面板。</li>
   </ul>
   <label><span>请输入完整的服务器名称 <bdi>${esc(name)}</bdi> 确认重置</span>
    <input name="confirmName" required disabled autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="名称须完全一致"></label>
  </section>`,
  onSubmit:async()=>{
   if(!current() || !preview || field.value!==name)return false
   const request={id,version:preview.version,confirmName:field.value}
   // A lost reply can follow a partial reset. Never reuse this authorization.
   invalidate()
   reload.disabled=true
   status.textContent='正在重置服务器…'
   // Poll only the read-only status of this attempt. A late response must
   // not overwrite an error or the preview for a new confirmation.
   let waiting=true, timer=setTimeout(progress,2000)
   async function progress(){
    if(!waiting || !current())return
    try{
     const {reset}=await api('syncStatus',{detailsOnly:true,resetId:id})
     if(waiting && current() && reset){
      status.textContent=reset.phase+(reset.total>0?` · ${reset.completed} / ${reset.total}`:'')
     }
    }catch{} // Only the original reset request can confirm success or failure.
    if(waiting && current())timer=setTimeout(progress,2000)
   }
   try{
    const result=await api('machineReset',request)
    if(!current())return false
    if(result!==true)throw new Error('服务器未返回完成确认。')
    uncertain=false
    return `服务器「${name}」已重置`
   }catch(err){
    if(!current())return false
    if(err.pending){
     uncertain=false
     throw err
    }
    uncertain=true
    reload.disabled=false
    status.textContent='请重新读取预览并核对剩余操作'
    form.querySelector('.fields').scrollTop=0
    throw new Error('未能确认重置完成，部分操作可能已执行。'+err.message)
   }finally{
    waiting=false
    clearTimeout(timer)
   }
  }
 })
 form.classList.add('reset-form')
 const dialog=form.closest('dialog'), field=form.elements.confirmName
 const status=form.querySelector('[role=status]'), counts=form.querySelector('dl')
 const reload=form.querySelector('[data-preview]'), go=form.querySelector('[type=submit]')
 const error=form.querySelector('.dialog-error')
 go.className='danger'
 const current=()=>dialog.open && form.isConnected && button.isConnected && machine(id)===m && location.hash==='#servers'
 const validate=()=>{go.disabled=!current() || !preview || field.value!==name}
 function invalidate(){
  preview=null
  field.value=''
  field.disabled=go.disabled=counts.hidden=true
  counts.replaceChildren()
 }
 async function readPreview(){
  if(!current() || reload.disabled)return
  invalidate()
  reload.disabled=error.hidden=true
  status.textContent='正在读取重置范围…'
  try{
   const data=await api('machineResetPreview',{id})
   if(!current())return
   if(data?.name!==name)throw new Error('服务器名称已变化，请刷新列表后重新选择。')
   if(typeof data.version!=='string' || !data.version ||
     Object.keys(resetCounts).some(k=>!Number.isSafeInteger(data[k]) || data[k]<0)){
    throw new Error('重置范围不完整，无法确认。')
   }
   counts.innerHTML=Object.entries(resetCounts).map(([k,title])=>
    `<div><dt>${title}</dt><dd>${data[k]}</dd></div>`).join('')
   preview=data
   status.textContent=uncertain?'最新影响范围，请重新确认':'影响范围'
   counts.hidden=field.disabled=false
  }catch(err){
   if(!current())return
   status.textContent='暂时无法读取重置范围'
   error.textContent=err.message
   error.hidden=false
  }finally{
   reload.disabled=false
  }
 }
 // The shared modal normally enables submit again after a rejected request.
 const submit=form.onsubmit
 form.onsubmit=async event=>{await submit(event);validate()}
 field.oninput=validate
 reload.onclick=readPreview
 const leave=()=>{if(form.isConnected)dialog.close()}
 window.addEventListener('hashchange',leave)
 dialog.addEventListener('close',()=>{
  window.removeEventListener('hashchange',leave)
  if(uncertain && button.isConnected && !dialog.open)refresh(true).catch(()=>{})
 },{once:true})
 readPreview()
})
