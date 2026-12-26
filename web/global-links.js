import {api, esc, icon, modal, state, inboundKey} from './ui.js'

const key = e => JSON.stringify([e.machineId,e.inboundId,e.exitId,e.outboundTag])
const rate = e => e.multiplier ?? (e.machineId === e.exitId ? 1 : 2)
const nameOf = value => value || '自动命名'
const rateOf = value => value === 0 ? '免费' : value+' 倍'
const parseRate = str => {
  const value = str.trim().replace(',','.')
  return /^(?:\d+(?:\.\d{0,2})?|\.\d{1,2})$/.test(value) && Number(value)<=100 ? Number(value) : null
}

function groupedLinks(data) {
  const machines = new Map(state.machines.map(m => [m.id,m.name]))
  const sources = new Map(state.inbounds.filter(r => !r.nodeId).map(r => [inboundKey(r),r]))
  const rows = (data.globalLinks || []).map(link => {
    const {machineId,inboundId,exitId,outboundTag} = link
    const source = sources.get(inboundKey({machineId,id:inboundId}))
    const entry = machines.get(machineId) || machineId, exit = machines.get(exitId) || exitId
    const inbound = `${source?.remark?.trim() || source?.tag || '入站'} #${inboundId}${source?.port ? ' · '+source.port : ''}`
    const route = `${entry} / ${inbound} → ${exit} / ${outboundTag}`
    return {link,entry,exit,inbound,outboundTag,route,members:[]}
  })
  const paths = new Map(rows.map(row => [key(row.link), row]))
  for (const profile of data.profiles) {
    for (const e of profile.edges || []) paths.get(key(e))?.members.push({profile,e})
  }
  return rows
}

function renderRow(row,i,locked) {
  const {link,entry,exit,inbound,outboundTag,route,members} = row
  const overrides = members.filter(m => m.e.nameOverride || m.e.rateOverride)
  const count = members.length
  const summary = overrides.length ? `${overrides.length} 套单独设置` : '均跟随统一设置'
  const names = members.map(m => m.profile.name).join('、')
  const label = `链路 ${i+1}`
  const disabled = locked ? 'disabled' : ''
  const details = members.map(({profile,e}) => `<div class="gl-member">
    <span><strong>${esc(profile.name)}</strong> · ${profile.userCount} 位用户</span>
    <span>名称 ${e.nameOverride ? `<b>${esc(nameOf(e.nodeName))}</b>` : '跟随统一设置'}</span>
    <span>倍率 ${e.rateOverride ? `<b>${rateOf(rate(e))}</b>` : '跟随统一设置'}</span></div>`).join('')
  return `<div class="gl-item">
    <div class="gl-grid">
      <div class="gl-route" title="${esc(route)}">
        <strong>${esc(entry)} ${icon('arrow')} ${esc(exit)}</strong>
        <span>${esc(inbound)} → ${esc(outboundTag)}</span>
      </div>
      <label><span class="gl-caption">统一节点名称</span>
        <input data-name="${i}" aria-label="${label} 统一节点名称" autocomplete="off" spellcheck="false" value="${esc(link.nodeName)}" placeholder="自动命名" ${disabled}>
        <span class="hint warning" hidden>请输入 64 个字符以内的名称，不含换行或控制字符。</span>
      </label>
      <label><span class="gl-caption">流量倍率</span>
        <span class="gl-rate"><input inputmode="decimal" data-multiplier="${i}" aria-label="${label} 流量倍率" autocomplete="off" value="${rate(link)}" ${disabled}>
        <span class="lk-unit">${rate(link)===0?'免费':'倍'}</span></span>
        <span class="hint warning" hidden>0 至 100，最多两位小数。</span>
      </label>
      <button class="gl-members" aria-label="${label} 关联规则 · ${esc(names)}" aria-expanded="false" aria-controls="gl-details-${i}" title="${esc(names)}">
        <span><strong>${count===1 ? esc(names) : count+' 套规则'}</strong>
        <small class="${overrides.length?'warning':''}">${summary}</small></span>${icon('chevron')}
      </button>
    </div>
    <div class="gl-details" id="gl-details-${i}" hidden>${details}
      ${overrides.length ? `<label class="gl-include"><input type="checkbox" data-include ${disabled}>核对单独设置，保存时选择哪些恢复跟随</label>` : ''}
    </div>
  </div>`
}

export function mountGlobalLinks(root,data,onDirty,onSaved) {
  const rows = groupedLinks(data)
  onDirty(false)
  if (!rows.length) {
    root.innerHTML = `<div class="empty">${icon('route')}<h3>暂无链路</h3>先在规则中连接入站和出站，保存后即可统一管理。</div>`
    return
  }
  const locked = data.pending || state.syncPending
  root.innerHTML = `<div class="lk-bar gl-bar">
    <div class="lk-count"><strong>${rows.length}</strong> 条链路 <span>共 ${data.profiles.length} 套规则</span><span class="tag amber" role="status" hidden></span></div>
    <div class="actions"><button data-op="undo" disabled>撤销更改</button><button class="primary" data-op="save" disabled>核对并保存</button></div>
    <p class="hint">${locked ? '正在同步已保存的配置，完成后可继续修改。' :
      '相同链路合并显示。名称留空时自动命名，倍率为 0 时免费。展开关联规则可查看单独设置，保存时可逐项选择是否覆盖。'}</p>
  </div>
  <div class="gl-tools">
    <label>${icon('search')}<input type="search" placeholder="搜索服务器、入站、出站或节点名称" aria-label="搜索链路"></label>
    <select aria-label="筛选关联规则"><option value="">所有规则</option>
      ${data.profiles.map(p=>`<option value="${esc(p.id)}">${esc(p.name)}</option>`).join('')}</select>
    <label><input type="checkbox">仅看单独设置</label>
    <span class="muted" role="status"></span>
    <p class="hint" hidden>筛选只影响列表显示。保存将包含所有已修改的链路及其关联规则。</p>
  </div>
  <div class="gl-grid gl-head" aria-hidden="true"><span>链路</span><span>统一节点名称</span><span>流量倍率</span><span>关联规则</span></div>
  ${rows.map((row,i)=>renderRow(row,i,locked)).join('')}
  <div class="empty" hidden>没有符合条件的链路。<button class="link">清空筛选</button></div>`
  const find = s => root.querySelector(s)
  const search = find('[type=search]'), filter = find('select'), only = find('[type=checkbox]')
  const save = find('[data-op=save]'), undo = find('[data-op=undo]'), badge = find('.gl-bar .tag')
  const items = root.querySelectorAll('.gl-item')
  rows.forEach((row,i) => {
    row.item = items[i]
    row.name = row.item.querySelector('[data-name]')
    row.rate = row.item.querySelector('[data-multiplier]')
    row.include = row.item.querySelector('[data-include]')
    if (row.include) row.include.onchange = () => { update(row); controls() }
    const expand = row.item.querySelector('button')
    expand.onclick = () => {
      const detail = row.item.querySelector('.gl-details')
      detail.hidden = !detail.hidden
      expand.setAttribute('aria-expanded',String(!detail.hidden))
    }
    row.name.oninput = row.rate.oninput = () => { update(row); controls() }
  })
  function update(row) {
    const {name,rate:input,link,item} = row
    const nodeName = name.value.trim(), multiplier = parseRate(input.value)
    const invalid = (el,bad) => {
      el.setAttribute('aria-invalid',String(bad))
      el.closest('label').querySelector('.warning').hidden = !bad
    }
    invalid(name,Array.from(nodeName).length > 64 || /[\p{Cc}\u2028\u2029]/u.test(nodeName))
    invalid(input,multiplier===null)
    item.querySelector('.lk-unit').textContent = multiplier===0 ? '免费' : '倍'
    const diff = {}
    if (nodeName !== (link.nodeName || '') || row.include?.checked && row.members.some(m=>m.e.nameOverride)) diff.nodeName = nodeName
    if (multiplier !== rate(link) || row.include?.checked && row.members.some(m=>m.e.rateOverride)) diff.multiplier = multiplier
    row.diff = Object.keys(diff).length ? diff : null
    item.classList.toggle('gl-edited',!!row.diff)
  }
  function controls() {
    const edits = rows.filter(r=>r.diff).length
    save.disabled = undo.disabled = !edits || locked
    badge.hidden = !edits
    badge.textContent = '已改 '+edits+' 条'
    onDirty(!!edits)
  }
  function applyFilter() {
    const term = search.value.toLowerCase().trim()
    let count = 0
    for (const {route,item,name,members} of rows) {
      item.hidden = !members.some(({profile,e}) =>
        (!filter.value || profile.id===filter.value) && (!only.checked || e.nameOverride || e.rateOverride) &&
        [route,name.value,profile.name,e.nodeName].some(x => x?.toLowerCase().includes(term)))
      if (!item.hidden) count++
    }
    find('.gl-tools .muted').textContent = `显示 ${count} / ${rows.length} 条`
    find('.gl-tools .hint').hidden = !(term || filter.value || only.checked)
    find('.empty').hidden = !!count
  }
  const resetFilter = () => {
    search.value = filter.value = ''
    only.checked = false
    applyFilter()
  }
  search.oninput = filter.onchange = only.onchange = applyFilter
  find('.empty button').onclick = resetFilter
  applyFilter()
  undo.onclick = () => {
    for (const row of rows) {
      if (row.include) row.include.checked = false
      row.name.value = row.link.nodeName || ''
      row.rate.value = rate(row.link)
      update(row)
    }
    controls()
    applyFilter()
  }
  save.onclick = () => {
    const invalid = find('[aria-invalid=true]')
    if (invalid) { resetFilter(); invalid.focus(); return }
    reviewChanges(rows.filter(r=>r.diff),data.version,onSaved)
  }
}

// A lost response must never resubmit a write. Check both the default and
// the effective values of the chosen exceptions using the local snapshot.
function confirmed(data,rows,changes) {
  const current = new Map(groupedLinks(data).map(r => [key(r.link),r]))
  return rows.every((row,i) => {
    const saved = current.get(key(row.link))
    const change = changes[i]
    if (!saved || change.nodeName != null && (saved.link.nodeName||'') !== change.nodeName ||
        change.multiplier != null && rate(saved.link) !== change.multiplier) return false
    return row.members.every(({profile,e}) => {
      const actual = saved.members.find(m => m.profile.id===profile.id)?.e
      if (!actual) return false
      const decision = change.decisions.find(d=>d.profileId===profile.id)
      const keepName = decision?.name === 'keep', keepRate = decision?.rate === 'keep'
      if (change.nodeName != null && ((actual.nodeName||'') !== (keepName?e.nodeName||'':change.nodeName) ||
          !!actual.nameOverride !== keepName)) return false
      if (change.multiplier != null && (rate(actual) !== (keepRate?rate(e):change.multiplier) ||
          !!actual.rateOverride !== keepRate)) return false
      return true
    })
  })
}

function reviewChanges(rows,version,onSaved) {
  const choices = [], changes = []
  const profiles = new Set(rows.flatMap(row => row.members.map(m=>m.profile.id)))
  const summary = rows.map(({link,route,members,diff}) => {
    const {machineId,inboundId,exitId,outboundTag} = link
    const decisions = []
    changes.push({machineId,inboundId,exitId,outboundTag,...diff,decisions})
    const changeName = diff.nodeName != null, changeRate = diff.multiplier != null
    const edit = (label,before,after) => `<p>${label}　${esc(before)}${before===after?'':' → <strong>'+esc(after)+'</strong>'}</p>`
    const local = members.map(({profile,e}) => {
      const decision = {profileId:profile.id}
      function select(field,label,value) {
        const index = choices.push({decision,field})-1
        return `<label class="gl-choice"><span>${label} · ${esc(value)}</span>
          <select data-choice="${index}" aria-label="${esc(route+' · '+profile.name+' · '+label)}">
            <option value="keep">保留</option><option value="overwrite">覆盖</option>
          </select></label>`
      }
      const name = changeName && e.nameOverride ? select('name','名称','「'+nameOf(e.nodeName)+'」') : ''
      const cost = changeRate && e.rateOverride ? select('rate','倍率',rateOf(rate(e))) : ''
      if (!name && !cost) return ''
      decisions.push(decision)
      return `<div class="gl-conflict"><strong>${esc(profile.name)}</strong><div>${name}${cost}</div></div>`
    }).join('')
    return `<div class="gl-review"><h3>${esc(route)}</h3>
      <div class="gl-values">
      ${changeName?edit('统一名称',nameOf(link.nodeName),nameOf(diff.nodeName)):''}
      ${changeRate?edit('统一倍率',rateOf(rate(link)),rateOf(diff.multiplier)):''}
      <p class="hint">关联规则 · ${members.map(m=>esc(m.profile.name)).join('、')}</p></div>
      ${local}</div>`
  }).join('')
  const changed = rows.some(({link,diff}) => diff.nodeName != null && diff.nodeName !== (link.nodeName||'') ||
    diff.multiplier != null && diff.multiplier !== rate(link))
  let verify = false, pending = false
  const form = modal({
    title:'确认统一设置', wide:true, submit:'确认保存',
    body:`<p>已选择 <strong>${rows.length}</strong> 条链路，关联 <strong>${profiles.size}</strong> 套规则。${choices.length?'单独设置默认保留，选择「覆盖」后将跟随统一设置。':'关联规则将跟随新的统一设置。'}</p>
      ${changes.some(x=>x.multiplier!=null)?'<p class="hint">以后台同步时核实的流量读数为界，此前的用量保留原计费。</p>':''}
      ${choices.length?`<div class="gl-bulk"><span role="status"></span><div>
        <button type="button" data-all="keep">全部保留</button>
        <button type="button" data-all="overwrite">全部覆盖</button></div></div>`:''}
      ${summary}`,
    onSubmit:async f => {
      if (verify) {
        let data
        try { data = await api('linksGet',{detailsOnly:true}) }
        catch { throw new Error('暂时无法核对，请在连接恢复后再次核对。') }
        if (!confirmed(data,rows,changes)) throw new Error('已保存的设置与草稿不一致。可再次核对或取消返回编辑。')
        pending = data.pending
      } else {
        for (const el of f.querySelectorAll('[data-choice],[data-all]')) el.disabled = true
        try {
          const result = await api('linksGlobalSave',{version,changes})
          pending = result?.pending
        } catch (err) {
          if (err.pending) {
            pending = true
            return err.message
          }
          if (err.status >= 400 && err.status < 500) {
            for (const el of f.querySelectorAll('[data-choice],[data-all]')) el.disabled = false
            throw err
          }
          verify = true
          f.querySelector('[type=submit]').dataset.next = '核对保存结果'
          throw new Error('未收到保存确认。草稿已保留，请核对保存结果，无需重复提交。')
        }
      }
      return pending ? '统一设置已保存，正在后台同步倍率' : '已保存统一设置，请刷新客户端订阅'
    },
    afterSave: () => onSaved(pending)
  })
  if (!choices.length) return
  const selects = [...form.querySelectorAll('[data-choice]')]
  function count() {
    let overwrite = 0
    for (const el of selects) {
      const {decision,field} = choices[el.dataset.choice]
      decision[field] = el.value
      if (el.value==='overwrite') overwrite++
    }
    form.querySelector('.gl-bulk span').textContent = `保留 ${choices.length-overwrite} 项 · 覆盖 ${overwrite} 项`
    form.querySelector('[type=submit]').disabled = !changed && !overwrite
  }
  form.onchange = count
  for (const all of form.querySelectorAll('[data-all]')) all.onclick = () => {
    for (const el of selects) el.value = all.dataset.all
    count()
  }
  count()
}
