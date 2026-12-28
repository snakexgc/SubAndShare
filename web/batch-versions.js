import {api,esc,icon,modal,keepSnapshot} from './ui.js'
import {version,same,versionConfirmed,versionWarning,reflectVersions} from './machine-versions.js'

// Each group is one bounded write on the server. Status checks are independent reads.
const groupSize=4

function commonVersions(rows){
 const lists=rows.filter(r=>r.data).map(r=>r.data.xrayVersions.map(version))
 return (lists[0]||[]).filter(tag=>lists.every(list=>list.includes(tag)))
}

function batchRow(r){
 const {m,current,target,channel,state,reason}=r
 const labels={reading:'检查中',ready:'待执行',select:'待选择',skipped:'已跳过',submitting:'提交中',
  verifying:'核对中',success:'成功',failed:'失败',unknown:'未确认'}
 const change=state!=='skipped' && target && !same(current,target)
 return `<div class="batch-row" data-batch-id="${esc(m.id)}" data-state="${state}">
  <div><strong>${esc(m.name)}</strong><div class="hint">${esc(new URL(m.url).host)}</div></div>
  <div class="batch-version">
   ${channel?`<span class="hint">${channel==='dev'?'开发':'稳定'}</span>`:''}
   <span class="mono">${esc(version(current))}</span>
   ${change?`${icon('arrow')}<b class="mono">${esc(version(target))}</b>`:''}
  </div>
  <span class="tag">${labels[state]}</span>
  ${reason?`<div class="hint batch-reason">${esc(reason)}</div>`:''}
 </div>`
}

export function openBatchVersions(machines,component,box){
 keepSnapshot()
 const panel=component==='panel'
 const field=panel?'version':'xrayVersion'
 const action=panel?'升级':'切换'
 const cells=new Map([...box.querySelectorAll('[data-versions-for]')].map(c=>[c.dataset.versionsFor,c]))
 let rows,phase,timer,polling=false
 const form=modal({
  title:panel?'批量升级面板':'批量切换 Xray-core 版本',wide:true,submit:'下一步',
  body:`<div class="batch-heading"><strong role="status"></strong>
   <button type="button" data-reload class="link"></button></div>
   <label class="batch-target" hidden>目标版本<select name="target"></select></label>
   <p class="hint" data-note></p>
   <div class="batch-list"></div>`,
  onSubmit:async()=>{
   if(!active())return false
   if(phase==='choose'){
    const count=ready().length
    if(!count)return false
    phase='confirm'
    go.dataset.next=`确认${action} ${count} 台`
    reload.textContent='返回选择'
    target.closest('label').hidden=true
    note.className='notice warn'
    note.textContent=versionWarning(panel)+(count>groupSize?' 服务器将分组提交，请保持页面打开。':'')
    form.querySelector('.fields').scrollTop=0
   }else if(phase==='confirm'){
    await apply()
   }
   return false
  }
 })
 const dialog=form.closest('dialog'), go=form.querySelector('[type=submit]')
 const reload=form.querySelector('[data-reload]'), close=form.querySelector('footer [data-action=dismiss]')
 const target=form.elements.target, list=form.querySelector('.batch-list')
 const summary=form.querySelector('[role=status]'), note=form.querySelector('[data-note]')
 const active=()=>dialog.open && form.isConnected && box.isConnected
 const ready=()=>rows.filter(r=>r.state==='ready')
 const draw=()=>{list.innerHTML=rows.map(batchRow).join('')}
 const report=(r,data)=>reflectVersions(r.m,cells.get(r.m.id),data)
 async function readAll(items,read){
  let index=0
  await Promise.all(Array.from({length:Math.min(groupSize,items.length)},async()=>{
   while(index<items.length && active())await read(items[index++])
  }))
 }

 function choose(){
  phase='choose'
  reload.innerHTML=icon('refresh')+'重新检查'
  reload.disabled=false
  delete go.dataset.next
  go.textContent='下一步'
  const selectable=target.querySelector('option[value]:enabled:not([value=""])')
  for(const r of rows){
   if(!r.data)continue
   if(panel){
    r.channel=r.data.panel.channel
    r.target=r.data.panel.latestVersion
    const skip=!r.data.panel.updateAvailable || same(r.current,r.target)
    r.state=skip?'skipped':'ready'
    r.reason=skip?'当前通道暂无更新':''
   }else{
    r.target=r.data.xrayVersions.find(tag=>same(tag,target.value))
    const skip=r.target && same(r.current,r.target)
    r.state=!selectable||skip?'skipped':r.target?'ready':'select'
    r.reason=skip?'已是目标版本':''
   }
  }
  const count=ready().length
  const available=rows.some(r=>r.data)
  target.closest('label').hidden=panel || !selectable
  go.disabled=!count
  summary.textContent=`已选 ${rows.length} 台`+(panel||target.value?` · 待${action} ${count} 台`:'')
  note.className='hint'
  if(!available)note.textContent='未能读取可用版本，请检查连接后重试。'
  else if(panel)note.textContent='每台服务器沿用自己的更新通道，仅升级有新版本的面板。'
  else if(!target.options.length)note.textContent='没有共同可用的 Xray-core 版本，请调整所选服务器。'
  else if(!selectable)note.textContent='所有检查通过的服务器都已运行唯一的共同版本。'
  else note.textContent='仅列出检查通过的服务器共同提供的版本。已是目标版本的服务器将跳过。'
  draw()
 }

 async function preview(){
  phase='reading'
  reload.disabled=go.disabled=target.closest('label').hidden=true
  reload.textContent='检查中…'
  note.textContent=''
  target.replaceChildren()
  rows=machines.map(m=>({m,current:m[field],state:'reading'}))
  draw()
  let done=0
  summary.textContent=`正在检查 ${rows.length} 台服务器`
  await readAll(rows,async r=>{
   try{
    const data=await api('machineVersions',{id:r.m.id,component})
    if(!active())return
    report(r,data)
    if(!data[field])throw new Error('未获取到当前版本')
    if(!panel && !data.xrayVersions.length)throw new Error('面板未返回可选版本')
    r.data=data
    r.current=data[field]
   }catch(err){
    r.state='failed'
    r.reason='检查失败，未提交。'+err.message
   }
   summary.textContent=`已检查 ${++done} / ${rows.length} 台`
  })
  if(!active())return
  if(!panel){
   const common=commonVersions(rows)
   if(common.length)target.add(new Option('请选择 Xray-core 版本',''))
   for(const tag of common){
    const option=new Option(tag,tag)
    option.disabled=rows.every(r=>!r.data||same(r.current,tag))
    target.add(option)
   }
  }
  choose()
 }

 function progress(){
  draw()
  const count=state=>rows.filter(r=>r.state===state).length
  const pending=count('ready')+count('submitting')+count('verifying')
  const unknown=count('unknown')
  summary.textContent=[pending?`处理中 ${pending} 台`:'批量操作结束',`成功 ${count('success')}`,
   `失败 ${count('failed')}`,`跳过 ${count('skipped')}`,unknown?`未确认 ${unknown}`:''].filter(Boolean).join(' · ')
  note.textContent=count('ready')||count('submitting')?'正在分组提交，请保持页面打开。':
   pending?'正在核对实际运行版本，关闭窗口不会取消已提交的操作。':
   unknown?'部分结果未确认，请核对实际版本和面板日志，避免重复提交。':''
  reload.hidden=!!pending || !unknown
  if(!polling && count('verifying')){
   polling=true
   timer=setTimeout(poll,2000)
  }
 }

 function verify(r){
  r.state='verifying'
  r.reason=''
  r.deadline=Date.now()+(panel?90000:30000)
 }
 async function poll(){
  if(!active())return
  await readAll(rows.filter(r=>r.state==='verifying'),async r=>{
   try{
    const data=await api('machineVersionStatus',{id:r.m.id,runId:r.runId})
    if(!active())return
    report(r,data)
    r.reason=''
    if(data.updateState==='failed'){
     r.state='failed'
     r.reason=`升级失败（退出码 ${data.exitCode}），请查看 3x-ui 日志。`
    }else if(versionConfirmed({component,target:r.target},data)){
     r.state='success'
    }
   }catch(err){r.reason=err.message}
   // A lost POST response has no job to follow. A manual check can still
   // report the running version, but cannot attribute a panel upgrade.
   if(r.state==='verifying' && (!r.accepted || Date.now()>=r.deadline)){
    r.state='unknown'
    r.reason=r.reason||`回读版本为 ${version(r.m[field])}，${panel&&!r.runId?'缺少本次升级任务编号。':'尚未确认目标版本生效。'}`
   }
  })
  polling=false
  if(active())progress()
 }

 async function apply(){
  phase='running'
  const pending=ready()
  go.hidden=reload.hidden=true
  close.disabled=true
  note.className='hint'
  reload.textContent='继续核对'
  for(let i=0;i<pending.length && active();i+=groupSize){
   const group=pending.slice(i,i+groupSize)
   for(const r of group)r.state='submitting'
   progress()
   const items=group.map(r=>({id:r.m.id,current:r.current,target:r.target,channel:r.channel}))
   try{
    const result=await api('machineVersionBatchApply',{component,items})
    if(!active())return
    for(const r of group){
     const job=result.items?.find(item=>item.id===r.m.id)
     if(job?.accepted && (!panel||job.runId)){
      r.accepted=true
      r.runId=job.runId
      verify(r)
     }else{
      r.state=job?.accepted===false && !job.unconfirmed?'failed':'unknown'
      r.reason=job?.error||'未收到有效的操作回执。'
     }
    }
   }catch(err){
    if(!active())return
    for(const r of group){
     r.state=err.status===400?'failed':'unknown'
     r.reason=err.message
    }
   }
   progress()
  }
  close.disabled=false
  close.textContent='关闭'
 }
 target.onchange=()=>{if(phase==='choose')choose()}
 reload.onclick=()=>{
  if(phase==='confirm')choose()
  else if(phase==='choose')preview()
  else if(phase==='running'){
   for(const r of rows)if(r.state==='unknown')verify(r)
   progress()
  }
 }
 const leave=()=>{if(form.isConnected)dialog.close()}
 window.addEventListener('hashchange',leave)
 dialog.addEventListener('close',()=>{
  clearTimeout(timer)
  window.removeEventListener('hashchange',leave)
 },{once:true})
 preview()
}
