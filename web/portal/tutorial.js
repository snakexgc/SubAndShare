const $ = selector => document.querySelector(selector)

function platformName(platform) {
  if (/^(win|windows)$/i.test(platform)) return 'Windows'
  if (/^android$/i.test(platform)) return 'Android'
  return platform
}

function addDownload(item) {
  const card = $('#client-template').content.firstElementChild.cloneNode(true)
  const platform = platformName(item.platform)
  const icon = platform === 'Windows' ? 'windows' : platform === 'Android' ? 'android' : 'app'
  card.querySelector('.client-icon').classList.add(icon)
  card.querySelector('.client-icon use').setAttribute('href', '#' + icon + '-icon')
  card.querySelector('.client-name').textContent = item.name
  card.querySelector('.muted').textContent = [platform, item.label].filter(Boolean).join(' · ')
  card.querySelector('a').setAttribute('aria-label', '下载 ' + item.name + ' · ' + platform)
  $('.downloads').append(card)
  return card
}

export async function showTutorial(api, current, signIn) {
  const article = $('#guide article')
  const tabs = $('.guide-body nav')
  const status = $('#guide-status')
  const downloads = $('#download-status')
  let items
  try {
    const data = await api('/api/member/tutorial')
    if (!current()) return
    $('#who').textContent = data.username
    $('#who').title = data.username
    items = data.tutorials
  } catch (error) {
    if (!current()) return
    if (error.status === 401) return signIn()
    status.textContent = '暂时无法读取教程，请稍后刷新。'
    return
  }
  if (!items.length) {
    status.textContent = '暂时没有已发布的教程。'
    return
  }

  const rank = item => {
    const platform = platformName(item.platform)
    return platform === 'Windows' ? 0 : platform === 'Android' ? 1 : 2
  }
  items.sort((a, b) => rank(a) - rank(b))
  const cards = new Map()
  const links = new Map()
  for (const item of items) {
    if (item.download) cards.set(item.id, addDownload(item))
    const tab = document.createElement('a')
    tab.href = '#' + item.id.split('/').map(encodeURIComponent).join('/')
    tab.textContent = platformName(item.platform) + ' · ' + item.name
    tabs.append(tab)
    links.set(item.id, tab)
  }
  tabs.hidden = false
  let request = 0
  async function select() {
    if (!current()) return
    let id
    try { id = decodeURIComponent(location.hash.slice(1)) } catch {}
    const preferred = /Android/i.test(navigator.userAgent) ? 'Android' : 'Windows'
    const item = items.find(i => i.id === id) || items.find(i => platformName(i.platform) === preferred) || items[0]
    for (const [key, tab] of links) {
      if (key === item.id) tab.setAttribute('aria-current', 'page')
      else tab.removeAttribute('aria-current')
    }
    const seq = ++request
    article.hidden = true
    article.replaceChildren()
    status.hidden = false
    status.textContent = '正在读取教程…'
    document.title = item.name + ' 使用教程 · SubAndShare'
    try {
      const {html} = await api('/api/member/tutorialRead', {id:item.id})
      if (!current() || seq !== request) return
      article.setAttribute('aria-label', links.get(item.id).textContent)
      article.innerHTML = html
      for (const link of article.querySelectorAll('a')) {
        link.target = '_blank'
        link.rel = 'noopener noreferrer'
      }
      status.hidden = true
      article.hidden = false
    } catch (error) {
      if (!current() || seq !== request) return
      if (error.status === 401) return signIn()
      status.textContent = error.status === 404 ? '教程已移除，请刷新页面。' : '暂时无法读取教程，请稍后刷新。'
    }
  }
  window.addEventListener('hashchange', select)
  select()

  // Render the guide without waiting for the GitHub lookup.
  if (!cards.size) return
  $('.downloads').hidden = downloads.hidden = false
  downloads.textContent = '正在查询客户端版本…'
  let results
  try {
    results = await api('/api/member/downloads')
  } catch (error) {
    if (current() && error.status === 401) return signIn()
    results = []
  }
  if (!current()) return
  const stale = []
  for (const [id, card] of cards) {
    const item = results.find(i => i.id === id)
    const button = card.querySelector('a')
    if (!item?.url) {
      button.textContent = '暂无下载'
      button.setAttribute('aria-label', card.querySelector('.client-name').textContent + ' 暂无下载')
      continue
    }
    card.querySelector('.version').textContent = item.version + (item.prerelease ? ' · 预发布' : '')
    button.href = item.url
    button.removeAttribute('aria-disabled')
    if (item.stale) stale.push(card.querySelector('.client-name').textContent)
  }
  downloads.hidden = !stale.length
  downloads.textContent = stale.length ? stale.join('、') + ' 暂时无法检查更新，已显示备用版本。' : ''
}
