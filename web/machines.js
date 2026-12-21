import {api,state,hasGrant,esc,icon,modal,confirmAction,on} from './ui.js'

const machine=id=>state.machines.find(m=>m.id===id)
const host=m=>new URL(m.url).host
const readResult=m=>m.inboundError?'入站读取失败 · '+m.inboundError:
 m.localCount===0?'暂无本地入站':`已读取 ${m.localCount} 个本地入站`

function countLink(m, action, label, count){
 return `<button class="link server-count" data-action="${action}" data-id="${esc(m.id)}"
   aria-label="${label} · ${esc(m.name)} · ${count}" title="${label}">${count} ${icon('arrow')}</button>`
}

function serverRow(m){
 const users=state.users.filter(u=>hasGrant(u,m.id)).length
 const action=(key,svg,label,text=false)=>`<button data-action="${key}" data-id="${esc(m.id)}" aria-label="${label} · ${esc(m.name)}" class="${text?'link':'icon'}" title="${label}">${icon(svg)}${text?label:''}</button>`
 return `<tr>
 <td><div class="identity"><span class="tile">${icon('server')}</span>
 <div><strong>${esc(m.name)}</strong><div class="mono muted">${esc(host(m))}</div></div></div></td>
 <td>${m.online?`<span class="health"><i></i>在线</span><span class="muted ms">${m.latency} ms</span>`:`<span class="health off"><i></i>离线</span>`}
 ${[m.error,m.inboundError,m.clientError].filter(Boolean).map(s=>`<div class="hint warning">${esc(s)}</div>`).join('')}</td>
 <td>${m.inboundError?'<span class="warning">读取失败</span>':m.localCount==null?'—':countLink(m,'viewIB','查看入站',m.localCount)}</td>
 <td>${countLink(m,'viewUsers','查看授权用户',users)}</td>
 <td class="mono">${esc(m.version||'—')}</td>
 <td><div class="actions">
 ${action('quickIB','plus','创建入站',true)}
 ${action('openOB','outbound','出站管理')}
 ${action('openLinks','route','链路规则')}
 ${action('edit','edit','编辑服务器')}
 ${action('remove','trash','移除服务器')}</div></td></tr>`
}

export function renderMachines(){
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
 <select aria-label="按连接状态筛选"><option value="">全部状态</option><option value="online">在线</option><option value="offline">离线</option></select></div>
 <div class="table-wrap"><table><thead><tr><th>服务器</th><th>连接状态</th><th>本地入站</th><th>授权用户</th><th>面板版本</th><th>操作</th></tr></thead>
 <tbody>${state.machines.map(serverRow).join('')}</tbody></table></div>
 </section>`
}

document.addEventListener('input',e=>{
 const box=e.target.closest('#fleet')
 if(!box)return
 const q=box.querySelector('input').value.trim().toLowerCase()
 const status=box.querySelector('select').value
 const rows=state.machines.filter(m=>(!status||m.online===(status==='online'))&&[m.name,host(m)].some(s=>s.toLowerCase().includes(q)))
 box.querySelector('tbody').innerHTML=rows.map(serverRow).join('')||'<tr><td colspan="6" class="empty">没有匹配的服务器</td></tr>'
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
 confirmAction('移除服务器',`从本地移除「${esc(m.name)}」的配置。原面板已有的入站将保留。`,'移除服务器',async()=>{await api('machineDelete',{id:m.id})})
})
