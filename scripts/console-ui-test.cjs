// Optional browser regression test. Run with node scripts/console-ui-test.cjs
// and Playwright Core + Chromium installed. No server or panel is contacted.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const {chromium} = require(process.env.PLAYWRIGHT_CORE || 'playwright-core')

function mockConsole() {
  const make = (length, f) => Array.from({length}, (_,i) => f(i))
  const batch = location.search === '?batch'
  const machines = make(batch ? 6 : 2, i => ({id:'m'+i, name:'Server '+i, url:'https://server.invalid/', online:i!==5}))
  const runtime = Object.fromEntries(machines.map(m => [m.id,{version:'3.12.0',xrayVersion:'26.11.9',xray:'running'}]))
  if (batch) runtime.m4.version = '3.12.1'
  const runId = '1798345678901234567'
  const batchRun = id => runId.slice(0,-1)+id.slice(1)
  const inbounds = make(8, i => ({
    machineId:machines[i%2].id, id:1+Math.floor(i/2), tag:'in-'+i, port:12000+i,
    protocol:'vless', network:'tcp', security:'reality', enable:true, vision:true
  }))
  const users = make(121, i => ({
    id:'u'+i, name:'User '+i, account:{username:'u'+i,status:'active'},
    enable:true, monthly:false, total:0, expiryTime:0, up:0, down:0, profileId:'default',
    grants:inbounds.map(({machineId,id}) => ({machineId,id})), nodeCount:inbounds.length
  }))
  const profile = {id:'default', name:'Default', userCount:users.length, inviteCount:0}
  let edges = inbounds.map(({machineId,id},i) => ({
    machineId, inboundId:id, exitId:machineId, outboundTag:'exit', multiplier:1, nodeName:'Node '+i
  }))
  let version = 0
  const app = window.mock = {calls:[],writes:[],batches:[],progress:{pending:false}}
  // Drive the polling intervals manually.
  const schedule = window.setTimeout
  window.setTimeout = (fn,delay,...args) => {
    if (delay === 2000) { app.poll2s = fn; return 0 }
    if (delay !== 5000) return schedule(fn,delay,...args)
    app.poll = fn
    return 0
  }
  window.fetch = async (uri,opts) => {
    const op = uri.split('/').pop()
    const req = JSON.parse(opts.body)
    const local = req.detailsOnly
    app.calls.push(op + (local ? ':local' : ''))
    const reply = (body,status=200) => new Response(JSON.stringify(body),{status})
    const summary = {...profile,nodeCount:edges.length}
    const pending = app.progress.pending
    switch (op) {
      case 'auth': return reply({logged:true,role:'admin'})
      case 'state': {
        if (app.hold) await new Promise(resolve => {app.release = resolve})
        const metadata = {profiles:[summary], invites:[], syncPending:pending, linksPending:pending}
        if (local) return reply({...metadata, detailsOnly:true, catalogVersion:'changed',
          users:users.map(({id,name,account}) => ({id,name,account}))})
        return reply({...metadata, catalogVersion:'original', users, machines:machines.map(m => ({...m,...runtime[m.id]})), inbounds})
      }
      case 'publicURL': return reply(true)
      case 'machineVersions': {
        const m = runtime[req.id]
        if (app.noCommon && req.id==='m0') return reply({...m,xrayVersions:['v26.12.1']})
        if (app.recovery && req.id==='m2') return reply({error:'连接失败'},400)
        if (app.recovery && req.id==='m1') m.xrayVersion='26.11.9'
        const xrayVersions = batch && req.id==='m1' ? ['v26.11.9','26.10.29'] : ['v26.12.1','v26.11.9','v26.10.29']
        return reply(req.component === 'panel'
          ? {...m,panel:{channel:'stable',currentVersion:m.version,latestVersion:'v3.12.1',updateAvailable:m.version==='3.12.0'}}
          : {...m,xrayVersions})
      }
      case 'machineVersionBatchApply':
        app.batches.push(req)
        return reply({items:req.items.map(({id}) => {
          if (app.recovery) return {id,accepted:false,unconfirmed:true,error:'连接中断'}
          if (req.component === 'xray') return {id,accepted:true}
          if (id === 'm1') return {id,accepted:false,error:'面板拒绝升级'}
          return {id,accepted:true,runId:batchRun(id)}
        })})
      case 'machineVersionApply':
        app.upgrade = req
        app.updating = req.component === 'panel'
        return reply({accepted:true,runId:app.updating ? runId : undefined})
      case 'machineVersionStatus': {
        const m = runtime[req.id]
        if (batch) {
          if (app.batches.at(-1).component === 'panel') {
            if (req.runId !== batchRun(req.id)) return reply({error:'升级任务不匹配'},400)
            m.version = '3.12.1'
            return reply({...m,updateState:'success'})
          }
          m.xrayVersion = '26.10.29'
          return reply(m)
        }
        if (app.versionChecks?.length) {
          const next = app.versionChecks.shift()
          return next ? reply({...m,...next}) : reply({error:'面板通信失败'},400)
        }
        if (app.upgrade.component === 'panel') {
          if (req.runId !== runId) throw new Error('wrong panel update ID')
          if (app.updating) {
            app.updating = false
            return reply({...m,updateState:'pending'})
          }
          m.version = '3.12.1'
          return reply({...m,updateState:'success'})
        }
        m.xrayVersion = '26.10.29'
        return reply(m)
      }
      case 'machineResetPreview': return reply({name:'Server 0',version:'r1',inbounds:4,
        sources:0,outbounds:0,routes:0,balancers:0,links:4,profiles:1,users:121})
      case 'machineReset':
        return new Promise(resolve => {
          app.finishReset = ok => resolve(ok ? reply(true) : reply({error:'lost confirmation'},500))
        })
      case 'userSave': return reply({local:true,id:req.id,name:'Server name'})
      case 'linksGet': return reply({
        profiles:[{...summary,edges}], globalLinks:edges, pending,
        pendingProfile:pending ? 'default' : '', version:String(version)+(local?'':'.remote'),
        machines:local ? undefined : machines.map(({id}) => ({id,firstInboundId:1,targets:['exit']}))
      })
      case 'linksSave':
      case 'linksSync':
        app.writes.push(req)
        if (req.edges) edges = req.edges
        version++
        if (!req.background) return reply(true)
        app.progress = {pending:true,total:121,staged:42,completed:8}
        return reply({accepted:true,pending:true},202)
      case 'syncStatus':
        if (local && req.resetId === 'm0') return reply({reset:app.reset})
        return reply(local ? app.progress : pending)
      default: throw new Error('unexpected action '+op)
    }
  }
}

async function exercise(page) {
  const click = selector => page.locator(selector).first().click()
  const submit = () => click('dialog [type=submit]')
  const calls = () => page.evaluate(() => mock.calls.splice(0))
  const name = page.locator('.lk-item [data-name="0"]')
  const save = async () => { await click('[data-op=save]'); await submit() }

  await page.goto('https://console.invalid/#users')
  await click('button[data-page="1"]')
  await click('button[data-page="2"]')
  assert.equal(await page.locator('#users-table tbody tr').count(),21)
  const search = page.locator('#users-table input')
  await search.fill('User 120')
  assert.equal(await page.locator('[data-action=userEdit]').getAttribute('data-id'),'u120')
  await search.fill('')
  await calls()
  await click('[data-action=userEdit]')
  await submit()
  await page.getByText('Server name',{exact:true}).waitFor()
  assert.deepEqual(await calls(),['userSave'])
  await click('a[href="#settings"]')
  await click('[data-action=url]')
  await submit()
  await page.waitForFunction(() => mock.calls.length >= 3)
  assert.deepEqual(await calls(),['publicURL','state:local','state'])

  await click('a[href="#links"]')
  const filter = page.locator('.lk-guide select')
  await filter.selectOption('m0')
  await click('[data-move=down][data-index="0"]')
  assert.equal(await name.inputValue(),'Node 2')
  await filter.selectOption('')
  assert.equal(await page.locator('[data-name="1"]').inputValue(),'Node 1')
  await click('[data-op=undo]')
  await calls()
  await name.fill('Confirmed')
  await save()
  await page.locator('[data-op=save]:disabled').waitFor()
  assert.equal(await name.inputValue(),'Confirmed')
  assert.deepEqual(await calls(),['linksSave','linksGet:local'])
  await page.evaluate(() => {mock.hold = true})
  await click('[data-action=refresh]')
  await page.waitForFunction(() => !!mock.release)
  await name.fill('Next draft')
  await page.evaluate(() => {mock.hold = false; mock.release()})
  await page.locator('[data-action=refresh]:enabled').waitFor()
  assert.equal(await name.inputValue(),'Next draft')
  await click('[data-op=undo]')
  await calls()

  for (const op of ['linksSave','linksSync']) {
    if (op === 'linksSave') {
      await click('[data-remove="2"]')
      await save()
      assert.equal(await page.evaluate(() => mock.writes.at(-1).version),'1.remote')
    } else {
      await click('[data-op=sync]')
      await submit()
    }
    await page.locator('[data-sync-progress]').filter({hasText:'已生效 8 位'}).waitFor()
    assert.deepEqual(await calls(),[op,'linksGet:local','syncStatus:local'])
    await page.evaluate(() => {mock.progress.completed = 20; return mock.poll()})
    assert.match(await page.locator('[data-sync-progress]').textContent(),/已生效 20 位/)
    await page.evaluate(() => {mock.progress.pending = false; return mock.poll()})
    await page.locator('.lk-profiles select:enabled').waitFor()
    assert.deepEqual(await calls(),['syncStatus:local','syncStatus:local','state','linksGet'])
    assert.equal(await page.locator('.sync-notice').count(),0)
  }

  await click('a[href="#servers"]')
  const versions = component => click(`[data-action=machineVersions][data-component=${component}]`)
  const pollVersion = async () => {
    await page.waitForFunction(() => !!mock.poll2s)
    await page.evaluate(() => {const poll = mock.poll2s; mock.poll2s = null; return poll()})
  }
  for (const component of ['panel','xray']) {
    const panel = component === 'panel'
    await versions(component)
    if (!panel) {
      assert.equal(await page.locator('[name=target][value="v26.11.9"]').isDisabled(),true)
      await click('[name=target][value="v26.10.29"]')
      await page.evaluate(() => {mock.versionChecks = [{xrayVersion:'26.10.29',xray:'stop'}]})
    }
    await submit()
    assert.deepEqual(await calls(),['machineVersions'])
    await submit()
    await pollVersion()
    assert.deepEqual(await page.evaluate(() => mock.upgrade),panel
      ? {id:'m0',component,current:'3.12.0',target:'v3.12.1',channel:'stable'}
      : {id:'m0',component,current:'26.11.9',target:'v26.10.29'})
    assert.equal(await page.locator('dialog').isVisible(),true)
    assert.deepEqual(await calls(),['machineVersionApply','machineVersionStatus'])
    await pollVersion()
    await page.locator('dialog').waitFor({state:'hidden'})
    assert.deepEqual(await calls(),['machineVersionStatus'])
    assert.ok((await page.locator('#fleet tbody tr').first().textContent()).includes(panel ? '3.12.1' : '26.10.29'))
  }
  await versions('panel')
  assert.equal(await page.locator('dialog [type=submit]').isDisabled(),true)
  await click('dialog [data-action=dismiss]')
  await versions('xray')
  await click('[name=target][value="v26.12.1"]')
  await submit()
  await click('dialog [data-action=dismiss]')
  assert.deepEqual(await calls(),['machineVersions','machineVersions'])

  // A temporary outage during restart must never trigger a second write.
  await page.evaluate(() => {mock.versionChecks = [null,{updateState:'failed',exitCode:9}]})
  await click('[data-component=panel][data-id=m1]')
  await submit()
  await submit()
  await pollVersion()
  await pollVersion()
  assert.match(await page.locator('dialog .dialog-error').innerText(),/退出码 9/)
  assert.equal(await page.locator('dialog [type=submit]').isVisible(),false)
  await click('dialog [data-reload]')
  await page.locator('dialog [type=submit]:enabled').waitFor()
  await click('dialog [data-action=dismiss]')
  assert.deepEqual(await calls(),['machineVersions','machineVersionApply','machineVersionStatus','machineVersionStatus','machineVersions'])

  await click('[data-action=machineReset]')
  await page.locator('[name=confirmName]').fill('Server 0')
  await submit()
  await page.waitForFunction(() => !!mock.finishReset)
  assert.deepEqual(await calls(),['machineResetPreview','machineReset'])
  await page.evaluate(async () => {
    await mock.poll2s()
    mock.reset = {phase:'清理入站',completed:3,total:4}
    await mock.poll2s()
  })
  assert.equal(await page.locator('.reset-heading [role=status]').textContent(),'清理入站 · 3 / 4')
  await page.evaluate(() => mock.finishReset(true))
  await page.waitForFunction(() => mock.calls.includes('state'))
  await page.evaluate(() => mock.poll2s())
  assert.deepEqual(await calls(),['syncStatus:local','syncStatus:local','state'])

  await page.evaluate(() => {mock.finishReset = null})
  await click('[data-action=machineReset]')
  await page.locator('[name=confirmName]').fill('Server 0')
  await submit()
  await page.waitForFunction(() => !!mock.finishReset)
  await page.evaluate(() => mock.finishReset(false))
  await page.locator('.dialog-error').waitFor()
  await page.evaluate(() => mock.poll2s())
  assert.match(await page.locator('.reset-heading [role=status]').textContent(),/重新读取预览/)
  assert.equal(await page.locator('dialog [type=submit]').isDisabled(),true)
  assert.deepEqual(await calls(),['machineResetPreview','machineReset'])

  await page.goto('https://console.invalid/?batch#servers')
  const selectAll = page.locator('[data-select-all]')
  assert.equal(await page.locator('[data-action=batchVersions]:disabled').count(),2)
  const selected = () => page.locator('[data-machine-select]:checked').evaluateAll(rows => rows.map(r => r.value))
  const online = ['m0','m1','m2','m3','m4']
  const query = page.locator('#fleet input[type=search]')
  assert.equal(await page.locator('[data-machine-select][value=m5]').isDisabled(),true)
  await click('[data-machine-select][value=m0]')
  await query.fill('Server 1')
  await selectAll.check()
  await query.fill('')
  assert.deepEqual(await selected(),['m0','m1'])
  assert.equal(await selectAll.evaluate(el => el.indeterminate),true)
  await click('[data-clear-selection]')
  assert.deepEqual(await selected(),[])
  await selectAll.check()
  assert.deepEqual(await selected(),online)
  await calls()

  const openBatch = component => click(`[data-action=batchVersions][data-component=${component}]`)
  await openBatch('panel')
  await submit()
  await click('dialog [data-action=dismiss]')
  assert.deepEqual(await calls(),online.map(() => 'machineVersions'))

  for (const component of ['panel','xray']) {
    const panel = component === 'panel'
    await selectAll.check()
    await openBatch(component)
    if (!panel) {
      const target = page.locator('dialog select[name=target]')
      await target.selectOption('v26.10.29')
      assert.equal(await target.locator('[value="v26.12.1"]').count(),0)
      assert.equal(await target.locator('[value="v26.11.9"]').isDisabled(),true)
    }
    await submit()
    assert.deepEqual(await calls(),online.map(() => 'machineVersions'))
    await submit()
    await pollVersion()
    if (!panel) {
      // The fifth server may be submitted after the first four are verified.
      await page.waitForFunction(() => !!mock.poll2s || document.querySelectorAll('[data-batch-id][data-state=success]').length===5)
      if (await page.evaluate(() => !!mock.poll2s)) await pollVersion()
    }
    for (const id of online) {
      const state = panel && id==='m4' ? 'skipped' : panel && id==='m1' ? 'failed' : 'success'
      await page.locator(`dialog [data-batch-id=${id}][data-state=${state}]`).waitFor()
    }
    const batches = await page.evaluate(() => mock.batches.splice(0))
    assert.equal(batches.length,panel ? 1 : 2)
    assert.ok(batches.every(b => b.component===component && b.items.length<=4))
    assert.deepEqual(batches.flatMap(b => b.items).sort((a,b) => a.id.localeCompare(b.id)),
      panel ? online.slice(0,4).map(id => ({id,current:'3.12.0',target:'v3.12.1',channel:'stable'}))
        : online.map(id => ({id,current:'26.11.9',target:id==='m1' ? '26.10.29' : 'v26.10.29'})))
    const expected = batches.map(() => 'machineVersionBatchApply')
    expected.push(...Array(panel ? 3 : 5).fill('machineVersionStatus'))
    assert.deepEqual((await calls()).sort(),expected)
    await click('dialog [data-action=dismiss]')
    assert.ok((await page.locator('#fleet tbody tr').first().textContent()).includes(panel ? '3.12.1' : '26.10.29'))
  }

  await click('[data-clear-selection]')
  for (const id of ['m0','m1','m2']) await click(`[data-machine-select][value=${id}]`)
  await page.evaluate(() => {mock.noCommon = true})
  await openBatch('xray')
  await page.locator('dialog [data-note]').filter({hasText:'没有共同'}).waitFor()
  assert.ok(await page.locator('dialog [type=submit]').isDisabled())
  assert.deepEqual(await calls(),Array(3).fill('machineVersions'))

  // Rechecking a lost installation response must only query the affected
  // machine. One of its peers is already current, another failed the preview.
  await page.evaluate(() => {mock.noCommon = false; mock.recovery = true})
  await click('dialog [data-reload]')
  await page.locator('dialog select[name=target]').selectOption('v26.10.29')
  await submit()
  await submit()
  await page.locator('[data-batch-id=m0][data-state=skipped]').waitFor()
  await page.locator('[data-batch-id=m1][data-state=unknown]').waitFor()
  await page.locator('[data-batch-id=m2][data-state=failed]').waitFor()
  assert.deepEqual(await page.evaluate(() => mock.batches.flatMap(b=>b.items.map(i=>i.id))),['m1'])
  assert.deepEqual(await calls(),[...Array(3).fill('machineVersions'),'machineVersionBatchApply'])
  await click('dialog [data-reload]')
  await pollVersion()
  await page.locator('[data-batch-id=m1][data-state=success]').waitFor()
  assert.deepEqual(await calls(),['machineVersionStatus'])
}

async function main() {
  const web = path.resolve(__dirname,'../web')
  const files = new Set(fs.readdirSync(web,{withFileTypes:true}).filter(f => f.isFile()).map(f => f.name))
  const browser = await chromium.launch()
  try {
    for (const width of [1440,390]) {
      const page = await browser.newPage({viewport:{width,height:900},serviceWorkers:'block'})
      const errors = []
      page.on('pageerror',e => errors.push(e.message))
      page.setDefaultTimeout(5000)
      await page.route('**/*',route => {
        const url = new URL(route.request().url())
        const file = url.pathname.slice(1) || 'index.html'
        if (url.origin !== 'https://console.invalid' || !files.has(file)) return route.abort()
        return route.fulfill({path:path.join(web,file)})
      })
      await page.addInitScript(mockConsole)
      await exercise(page)
      assert.deepEqual(errors,[])
      await page.close()
      console.log('PASS Chromium',browser.version(),width+'px')
    }
  } finally {
    await browser.close()
  }
}
main().catch(err => {console.error(err);process.exitCode=1})
