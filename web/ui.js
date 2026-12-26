const paths={
 route:'M8 5a3 3 0 1 1-6 0 3 3 0 0 1 6 0ZM22 19a3 3 0 1 1-6 0 3 3 0 0 1 6 0ZM8 5h10a3.5 3.5 0 0 1 0 7H6a3.5 3.5 0 0 0 0 7h10',
 eye:'M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12zM15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0',
 server:'M3 3h18v7H3zM3 14h18v7H3zM6.5 6.5h1m-1 11h1M15 6.5h3m-3 11h3',
 folder:'M3 19V5a1 1 0 0 1 1-1h5l2.5 3H20a1 1 0 0 1 1 1v11a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1zM3 10h18',
 chevron:'M9 6l6 6-6 6',
 plus:'M12 5v14M5 12h14', arrow:'M4 12h16m-6-6 6 6-6 6',
 nodes:'M9 2h6v6H9zM2 16h6v6H2zm14 0h6v6h-6zM12 8v4m-7 4v-4h14v4',
 user:'M16 21v-2a5 5 0 0 0-5-5H7a5 5 0 0 0-5 5v2M5 7a4 4 0 1 0 8 0 4 4 0 1 0-8 0M17 3.4a4 4 0 0 1 0 7.2M18 14.4a5 5 0 0 1 4 5V21',
 edit:'M15 5l4 4m-2-6 4 4L8 20l-5 1 1-5z',
 copy:'M9 9h12v12H9zM15 5V3H3v12h2',
 close:'M6 6l12 12M6 18 18 6',
 link:'M10 13a5 5 0 0 0 7 0l3-3a5 5 0 0 0-7-7l-2 2m3 6a5 5 0 0 0-7 0l-3 3a5 5 0 0 0 7 7l2-2',
 power:'M12 2v10M6 5.5a9 9 0 1 0 12 0',
 search:'M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0m-2 5 6 6',
 refresh:'M20 5v6h-6m5 0A8 8 0 1 0 19 16',
 trash:'M3 6h18M9 6V3h6v3M5 6l1 15h12M19 6l-1 15M10 10v7m4-7v7',
 logout:'M10 4H4v16h6M10 12h11l-4-4m4 4-4 4',
 shield:'M12 2 3.5 6v5c0 5 3.5 9 8.5 11 5-2 8.5-6 8.5-11V6zM8 12l3 3 5-6',
 settings:'M4 6h5m4 0h7M4 12h11m4 0h1M4 18h2m4 0h10M13 6a2 2 0 1 1-4 0 2 2 0 1 1 4 0m6 6a2 2 0 1 1-4 0 2 2 0 1 1 4 0m-9 6a2 2 0 1 1-4 0 2 2 0 1 1 4 0',
 inbound:'M4 12V4h16v8M4 16v4h16v-4M12 8v8m-4-4 4 4 4-4',
 outbound:'M4 12v8h16v-8M4 8V4h16v4M12 16V8m-4 4 4-4 4 4',
 upload:'M4 15v5h16v-5M12 16V4m-5 5 5-5 5 5',
 download:'M4 15v5h16v-5M12 4v12m-5-5 5 5 5-5',
 up:'M12 20V4m-6 6 6-6 6 6',down:'M12 4v16m-6-6 6 6 6-6',
 first:'M12 21V8m-6 6 6-6 6 6M5 3h14',
 pulse:'M2 12h5l3-9 4 18 3-9h5', crown:'M3 6l5 5 4-7 4 7 5-5-2 11H5zM6 21h12',
}
export const icon = key => `<svg class="glyph" viewBox="0 0 24 24" aria-hidden="true"><path d="${paths[key]||paths.nodes}"/></svg>`
export const esc = x => String(x??'').replace(/[&<>"']/g,k=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[k]))
export function size(n){
 let unit=0
 while(n>=1024 && unit<5){unit++; n/=1024}
 return `${Number(n.toFixed(2))} ${['B','KiB','MiB','GiB','TiB','PiB'][unit]}`
}
export const state={machines:[],inbounds:[],users:[],profiles:[],invites:[],rotationBatch:'',rotationPending:[]}
// Panel-local inbound numbers can repeat on every server.
export const inboundKey=({machineId,id})=>machineId+':'+id
export const hasGrant=(user,machineId)=>user.grants.some(g=>g.machineId===machineId)
let render,expired
export function connect(draw,login){render=draw;expired=login}
const dialog=document.querySelector('#dialog')
const actions=new Map()
export function on(name,fn){actions.set(name,fn)}
document.addEventListener('click',async event=>{
 const b=event.target.closest('[data-action]')
 if(!b || b.disabled || !actions.has(b.dataset.action)) return
 event.preventDefault()
 b.disabled=true
 try{await actions.get(b.dataset.action)(b)}catch(e){toast(e.message)}
 finally{b.disabled=false}
})
export async function api(action,obj={}){
 const res=await fetch('/api/'+action,{method:'POST',headers:{'Content-Type':'application/json','X-SAS':'1'},body:JSON.stringify(obj),redirect:'error'})
 const body=await res.json()
 if(res.status===401 && !['login','setup','auth'].includes(action))expired()
 if(!res.ok)throw Object.assign(new Error(body.error||'请求失败'),{pending:body.pending===true,status:res.status})
 return body
}
let stamp=0,syncTimer
export function clearState(){
 stamp++
 clearTimeout(syncTimer)
 dialog.close()
 dialog.replaceChildren()
 Object.assign(state,{machines:[],users:[],inbounds:[],profiles:[],invites:[],publicURL:'',portalURL:'',adminUsername:'',linksPending:false,syncPending:false,syncError:'',syncProgress:'',rotationBatch:'',rotationPending:[],catalogVersion:'',updatedAt:''})
}
const dirtyLinks=()=>document.querySelector('#links [data-op="save"]:enabled')
const editing=()=>dialog.open || dirtyLinks()
// Poll only local task state while a saved operation is outstanding. Never
// replace an open editor or discard unsaved link names or ordering.
function watchSync(id,immediate=false){
 clearTimeout(syncTimer)
 if(!state.syncPending && !state.rotationBatch)return
 syncTimer=setTimeout(async()=>{
  if(id!==stamp)return
  try{
   if(!editing() && !document.hidden){
    let done
    if(state.rotationBatch){
     done=(await api('inboundRotateCheck',{batch:state.rotationBatch,items:[]})).done
    }else{
     const status=await api('syncStatus',{detailsOnly:true})
     if(id!==stamp)return
     done=typeof status==='boolean' ? !status : !status.pending
     if(!done){
      state.syncProgress=status.total>0 ? `共 ${status.total} 位用户，已准备 ${status.staged} 位，已生效 ${status.completed} 位。` : ''
      const label=document.querySelector('[data-sync-progress]')
      if(label && label.textContent!==state.syncProgress)label.textContent=state.syncProgress
     }
    }
    if(done && id===stamp && !editing()){
     await refresh(true)
     return
    }
   }
  }catch(e){
   if(e.status===400 && state.rotationBatch && id===stamp && !editing()){
    await refresh(true).catch(()=>{})
    return
   }
  }
  if(id===stamp)watchSync(id)
 },immediate?0:5000)
}
// Do not let an earlier in-flight state request roll back a local edit.
export function keepSnapshot(){watchSync(++stamp)}
// A metadata edit does not need live traffic. Only merge a local snapshot
// when every grant and server still matches the last full inventory.
export const refreshDetails=()=>refresh(false,true)
function blocked(background){
 if(!dirtyLinks())return false
 if(!background)toast('请先保存或撤销链路更改，再刷新页面。')
 return true
}
export async function refresh(background=false,detailsOnly=false){
 if(blocked(background))return
 const id=++stamp
 try{
  let data=await api('state',detailsOnly?{detailsOnly:true}:{})
  if(id!==stamp)return
  if(data.detailsOnly){
   const same=data.catalogVersion && data.catalogVersion===state.catalogVersion &&
    data.users.length===state.users.length && data.users.every((u,i)=>u.id===state.users[i].id)
   if(!same)data=await api('state')
   else {
    data.users=data.users.map((u,i)=>({...state.users[i],...u}))
    delete data.detailsOnly
   }
  }
  if(id!==stamp || (background && dialog.open) || blocked(background))return
  Object.assign(state,{rotationBatch:'',rotationPending:[],syncProgress:''},data)
  if(data.machines)state.updatedAt=new Date().toLocaleTimeString('zh-CN',{hour12:false})
  for(const u of state.users)if(u.link)u.link=new URL(u.link,location.origin).href
  render()
 }finally{
  if(id===stamp)watchSync(id)
 }
}
// Show a saved rate or topology change immediately. Refresh live traffic
// once the task has finished updating the panels.
export function showLinkSync(previousLinks,accepted){
 Object.assign(state,{linksPending:true,syncPending:true,syncError:'',syncProgress:''})
 if(previousLinks && location.hash==='#links')render(previousLinks)
 watchSync(++stamp,accepted)
}
// Reflect an accepted rotation without waiting for another full panel scan.
export function showRotation(batch,pending){
 if(state.rotationBatch===batch && state.rotationPending?.join()===pending.join())return
 state.rotationBatch=batch
 state.rotationPending=pending
 if(location.hash==='#inbounds')render()
 watchSync(++stamp)
}
on('syncNow',async()=>{
 try{await api('syncNow');toast('同步已完成')}
 finally{if(!editing())await refresh(true)}
})
let tick
export function toast(message){
 const el=document.querySelector('#toast')
 clearTimeout(tick)
 el.textContent=message
 el.hidden=false
 tick=setTimeout(()=>el.hidden=true,4300)
}
export async function copy(value,label='订阅链接'){
 try{await navigator.clipboard.writeText(value);toast('已复制'+label)}
 catch{
  const f=modal({title:label,body:`<label>请手动复制<input readonly value="${esc(value)}"></label>`,submit:'完成',onSubmit:()=>{}})
  f.querySelector('input').select()
 }
}
export function modal({title,body,submit,onSubmit,wide=false,afterSave=refresh}){
 if(dialog.open)dialog.close()
 dialog.classList.toggle('wide',wide)
 dialog.innerHTML=`<form method="post"><header><h2 id="dialog-title">${esc(title)}</h2><button type="button" class="icon" data-action="dismiss" aria-label="关闭">${icon('close')}</button></header>
 <div class="fields">${body}</div><div class="dialog-error" role="alert" hidden></div>
 <footer><button type="button" data-action="dismiss">取消</button><button type="submit" class="${/删除|移除|重置流量/.test(submit)?'danger':'primary'}">${esc(submit)}</button></footer></form>`
 const form=dialog.querySelector('form')
 const msg=form.querySelector('.dialog-error')
 dialog.showModal()
 const go=form.querySelector('[type=submit]')
 form.onsubmit=async e=>{
  e.preventDefault()
  if(go.disabled)return
  msg.hidden=true
  go.disabled=true
  form.setAttribute('aria-busy','true')
  const text=go.textContent
  go.textContent='处理中…'
  try{
   const result=await onSubmit(form)
   if(result===false)return
   if(dialog.contains(form)){dialog.close();dialog.replaceChildren()}
   if(!dialog.open)toast(typeof result==='string'?result:'操作已完成')
   await afterSave()
  }catch(e){
   if(e.pending){
    if(dialog.contains(form))dialog.close()
    toast(e.message)
    await refresh().catch(()=>{})
    return
   }
   msg.textContent=e.message
   msg.hidden=false
   if(!dialog.contains(form))toast(e.message)
  }finally{
   form.removeAttribute('aria-busy')
   go.disabled=false
   go.textContent=go.dataset.next||text
  }
 }
 return form
}
on('dismiss',()=>{if(!dialog.querySelector('[aria-busy]'))dialog.close()})
dialog.oncancel=e=>{if(dialog.querySelector('[aria-busy]'))e.preventDefault()}
dialog.onclose=()=>{if(!dialog.open)dialog.replaceChildren()}
export function confirmAction(title,body,submit,action,afterSave){
 return modal({title,body:`<div class="confirm-text">${body}</div>`,submit,onSubmit:action,afterSave})
}
