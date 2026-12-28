import {api,state,esc,icon,modal,on,toast,keepSnapshot} from './ui.js'

export const version=v=>!v||v==='Unknown'?'未知':/^\d/.test(v)?'v'+v:v
export const same=(a,b)=>version(a)===version(b)
const coreState=state=>({running:'运行中',stop:'已停止',error:'运行异常'})[state]||'状态未知'
export const versionWarning=panel=>panel?'升级会重启面板，可能同时替换 Xray-core。请先备份面板数据。Docker 部署请通过更新镜像升级。':'切换会重启 Xray-core，现有连接将中断。请确认所选版本支持当前配置。'

export function versionConfirmed(request,result){
 return request.component==='panel'
  ? result.updateState==='success' && same(result.version,request.target)
  : result.xray==='running' && same(result.xrayVersion,request.target)
}

export function reflectVersions(m,cell,result){
 const {version,xrayVersion,xray}=result
 if(m.version===version && m.xrayVersion===xrayVersion && m.xray===xray)return
 Object.assign(m,{version,xrayVersion,xray})
 if(cell)cell.innerHTML=versionControls(m)
}

export function versionControls(m){
 const button=(key,label,title,value,glyph)=>`<button class="link" data-action="machineVersions" data-id="${esc(m.id)}" data-component="${key}"
  title="${m.online?title:'服务器离线'}" aria-label="${title} · ${esc(m.name)} · ${esc(version(value))}" ${m.online?'':'disabled'}>
  <span>${label}</span><span class="mono">${m.online?esc(version(value)):'—'}</span>${icon(glyph)}</button>`
 return `<div>${button('panel','面板','升级 3x-ui 面板',m.version,'up')}
  ${button('xray','Xray','切换 Xray-core 版本',m.xrayVersion,'chevron')}</div>`
}

function panelOptions(current,info){
 const channel=info.channel==='dev'?'开发通道':'稳定通道'
 return `<div class="version-line">更新通道<span class="tag">${channel}</span></div>
  <div class="version-line">当前版本<span class="tag green mono">${esc(version(current))}</span></div>
  <div class="version-line">最新版本<span class="tag blue mono">${esc(version(info.latestVersion))}</span></div>`
}

function coreOptions(current,data){
 return `<div class="version-line">当前版本<span class="tag ${data.xray==='running'?'green':'amber'}">${esc(version(current))} · ${esc(coreState(data.xray))}</span></div>
  <fieldset class="version-list"><legend>选择 Xray-core 版本</legend>
   <div>${data.xrayVersions.map(tag=>{
    const active=same(tag,current)
    return `<label><input type="radio" name="target" value="${esc(tag)}" ${active?'checked disabled':''}>
     <span class="mono">${esc(tag)}</span>${active?'<span class="tag green">当前版本</span>':''}</label>`
   }).join('')||'<p class="hint">面板未返回可选版本</p>'}</div>
  </fieldset>`
}

on('machineVersions',button=>{
 const {id,component}=button.dataset
 const m=state.machines.find(row=>row.id===id)
 if(!m?.online || !button.isConnected)return
 const cell=button.closest('td')
 keepSnapshot()
 const panel=component==='panel'
 const title=panel?'升级 3x-ui 面板':'切换 Xray-core 版本'
 const submit=panel?'升级面板':'切换版本'
 const field=panel?'version':'xrayVersion'
 let data,request,timer
 const form=modal({
  title,submit,
  body:`<div class="version-host"><div><strong>${esc(m.name)}</strong>
   <div class="muted mono">${esc(new URL(m.url).host)}</div></div>
   <button type="button" class="link" data-reload>${icon('refresh')}重新检查</button></div>
   <div data-options></div><p class="hint" role="status"></p>`,
  onSubmit:async()=>{
   if(!active() || !data || go.hidden)return false
   if(!request){
    const target=panel?data.panel.latestVersion:form.elements.target.value
    request={id,component,current:data[field],target,channel:data.panel?.channel}
    options.innerHTML=`<div class="version-change"><span class="mono">${esc(version(request.current))}</span>${icon('arrow')}<strong class="mono">${esc(version(target))}</strong></div>
     <p class="notice warn">${versionWarning(panel)}</p>`
    status.textContent=panel?`将按${request.channel==='dev'?'开发':'稳定'}通道升级这台服务器。`:'仅切换这台服务器的内核版本。'
    reload.textContent='返回选择'
    go.dataset.next=panel?'确认升级':'确认切换'
    return false
   }
   reload.hidden=true
   go.hidden=true
   status.textContent=panel?'正在启动面板升级…':'面板正在下载、校验并安装 Xray-core…'
   try{
    const job=await api('machineVersionApply',request)
    if(!active())return false
    if(!job?.accepted || (panel && !job.runId))throw new Error('未收到有效的操作回执。')
    monitor(job.runId)
   }catch(err){
    if(active())showError(err.message+' 请先重新检查实际版本，再决定是否重试。')
   }
   return false
  }
 })
 form.classList.add('version-form')
 const dialog=form.closest('dialog'), go=form.querySelector('[type=submit]')
 const close=form.querySelector('footer [data-action=dismiss]')
 const options=form.querySelector('[data-options]'), reload=form.querySelector('[data-reload]')
 const status=form.querySelector('[role=status]'), error=form.querySelector('.dialog-error')
 const active=()=>dialog.open && form.isConnected && cell.isConnected && state.machines.includes(m)
 function showError(message){
  data=request=null
  go.hidden=true
  close.textContent='关闭'
  status.textContent=''
  error.textContent=message
  error.hidden=reload.hidden=false
  reload.textContent='重新检查'
  reload.onclick=load
 }
 function choose(){
  request=null
  go.hidden=false
  go.disabled=true
  go.textContent=submit
  delete go.dataset.next
  reload.innerHTML=icon('refresh')+'重新检查'
  close.textContent='取消'
  const current=data[field]
  if(panel){
   const available=data.panel.updateAvailable && !same(current,data.panel.latestVersion)
   options.innerHTML=panelOptions(current,data.panel)
   status.textContent=available?'有新版本可用。升级前请先备份面板数据。':'当前通道已是最新版本。'
   go.disabled=!available
  }else{
   options.innerHTML=coreOptions(current,data)
   status.textContent='仅显示该面板提供的版本，切换后会重启内核。'
   options.onchange=()=>{go.disabled=!current || !options.querySelector('input:checked:enabled')}
  }
  if(!current){
   go.disabled=true
   status.textContent='未获取到当前版本，请重新检查。'
  }
 }
 async function load(){
  if(!active() || reload.disabled)return
  if(request)return choose()
  data=null
  error.hidden=go.disabled=reload.disabled=true
  reload.classList.add('rotating')
  options.replaceChildren()
  status.textContent=panel?'正在检查面板更新…':'正在读取 Xray-core 版本…'
  try{
   data=await api('machineVersions',{id,component})
   if(active()){
    reflectVersions(m,cell,data)
    choose()
   }
  }catch(err){
   if(active())showError(err.message)
  }finally{
   reload.disabled=false
   reload.classList.remove('rotating')
  }
 }
 // Once accepted, only poll the selected server. A dropped connection during
 // restart, an old task result or a cached version cannot confirm this update.
 function monitor(runId){
  const deadline=Date.now()+(panel?90000:30000)
  close.textContent='关闭'
  reload.hidden=error.hidden=true
  const waiting=panel?'面板升级中，正在等待重启…':'正在核对 Xray-core 运行状态…'
  status.textContent=waiting
  async function poll(){
   if(!active())return
   let result
   try{result=await api('machineVersionStatus',{id,runId})}
   catch(err){status.textContent=err.message+' 正在重新检查…'}
   if(!active())return
   if(result){
    reflectVersions(m,cell,result)
    status.textContent=waiting
   }
   if(result?.updateState==='failed'){
    showError(`面板升级失败（退出码 ${result.exitCode}），请查看 3x-ui 日志。`)
    return
   }
   if(result && versionConfirmed(request,result)){
    dialog.close()
    cell.querySelector(`[data-component="${component}"]`).focus({preventScroll:true})
    toast(`${m.name} · ${panel?'3x-ui 已升级':'Xray-core 已切换'}至 ${version(request.target)}`)
    return
   }
   if(Date.now()>=deadline){
    const last=result?`当前版本 ${version(result[field])}${panel?'':' · '+coreState(result.xray)}。`:''
    status.textContent=last+'尚未确认目标版本生效。可继续核对或稍后刷新服务器列表，请勿重复提交。'
    reload.textContent='继续核对'
    reload.hidden=false
    reload.onclick=()=>monitor(runId)
    return
   }
   timer=setTimeout(poll,2000)
  }
  timer=setTimeout(poll,2000)
 }
 const leave=()=>{if(form.isConnected)dialog.close()}
 window.addEventListener('hashchange',leave)
 dialog.addEventListener('close',()=>{
  clearTimeout(timer)
  window.removeEventListener('hashchange',leave)
 },{once:true})
 reload.onclick=load
 load()
})
