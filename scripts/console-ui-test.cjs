// Optional browser regression test. Run with node scripts/console-ui-test.cjs
// and Playwright Core + Chromium installed. No server or panel is contacted.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const {chromium} = require(process.env.PLAYWRIGHT_CORE || 'playwright-core')

function mockConsole() {
  const make = (length, f) => Array.from({length}, (_,i) => f(i))
  const machines = make(2, i => ({id:'m'+i, name:'Server '+i, url:'https://server.invalid/', online:true}))
  const runtime = Object.fromEntries(machines.map(m => [m.id,{version:'3.12.0',xrayVersion:'26.11.9',xray:'running'}]))
  const runId = '1798345678901234567'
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
  const app = window.mock = {calls:[],writes:[],progress:{pending:false}}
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
        return reply(req.component === 'panel'
          ? {...m,panel:{channel:'stable',currentVersion:m.version,latestVersion:'v3.12.1',updateAvailable:m.version==='3.12.0'}}
          : {...m,xrayVersions:['v26.12.1','v26.11.9','v26.10.29']})
      }
      case 'machineVersionApply':
        app.upgrade = req
        app.updating = req.component === 'panel'
        return reply({accepted:true,runId:app.updating ? runId : undefined})
      case 'machineVersionStatus': {
        const m = runtime[req.id]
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
