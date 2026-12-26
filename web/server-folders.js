import {esc, icon} from './ui.js'

// Keep the normal layout intact while a search temporarily opens matching folders.
export function serverFolders(prefix, noun, columns, filtering) {
  const collapsed = new Set(), filtered = new Set()
  const closed = () => filtering() ? filtered : collapsed

  function group({machine, key, count, empty, tools, details = '', children}) {
    const id = esc(machine.id)
    const label = `<span class="ib-chevron">${count ? icon('chevron') : ''}</span>
      ${icon('folder')}<span class="ib-name">${esc(machine.name)}</span>
      <span class="ib-meta muted">${count ? count + ' 个' + noun : esc(empty || '暂无' + noun)}</span>`
    const folded = closed().has(machine.id)
    const title = count
      ? `<button type="button" class="ib-folder" data-folder="${id}" aria-expanded="${!folded}" aria-controls="${key}">${label}</button>`
      : `<span class="ib-folder">${label}</span>`
    return `<tbody class="ib-parent" data-machine="${id}"><tr><th colspan="${columns}">
      <div class="ib-header"><h2 id="${key}-title">${title}</h2>${tools}</div>
      ${details}
    </th></tr></tbody>
    ${count ? `<tbody class="ib-children" data-machine="${id}" id="${key}" aria-labelledby="${key}-title" ${folded ? 'hidden' : ''}>${children}</tbody>` : ''}`
  }

  function overview(groups) {
    const count = groups.reduce((n, g) => n + g.rows.length, 0)
    const folders = groups.filter(g => g.rows.length)
    const open = folders.some(g => !closed().has(g.machine.id))
    return `<span class="muted" id="${prefix}-count" aria-live="polite">${groups.length} 台服务器 · ${count} 个${noun}</span>
      ${folders.length > 1 ? `<button type="button" class="link" id="${prefix}-fold-all">${open ? '全部收起' : '全部展开'}</button>` : ''}`
  }

  // A filter change can leave the same rows visible. Keep their DOM and
  // focus, but still switch between normal and search folder preferences.
  function reuseRows(groups) {
    const parents = document.querySelectorAll(`#${prefix}-result .ib-parent`)
    if (!groups.length || parents.length !== groups.length) return false
    for (const [i,{machine,rows}] of groups.entries()) {
      const parent = parents[i], next = parent.nextElementSibling
      const current = next?.classList.contains('ib-children') ? next.rows : []
      if (parent.dataset.machine !== machine.id || current.length !== rows.length ||
          rows.some((r,j) => current[j].dataset.row !== String(r.id ?? r))) return false
    }
    for (const parent of parents) {
      const button = parent.querySelector('[data-folder]')
      if (!button) continue
      const folded = closed().has(parent.dataset.machine)
      button.setAttribute('aria-expanded',String(!folded))
      parent.nextElementSibling.hidden = folded
    }
    return true
  }

  document.addEventListener('click', ({target}) => {
    const button = target.closest(`#${prefix}-fold-all, #${prefix}-result [data-folder]`)
    if (!button) return
    const all = document.getElementById(prefix + '-fold-all')
    const folders = [...document.querySelectorAll(`#${prefix}-result [data-folder]`)]
    const expanded = b => b.getAttribute('aria-expanded') === 'true'
    const close = button === all ? folders.some(expanded) : expanded(button)
    const set = closed()
    for (const b of button === all ? folders : [button]) {
      if (close) set.add(b.dataset.folder)
      else set.delete(b.dataset.folder)
      b.setAttribute('aria-expanded', String(!close))
      document.getElementById(b.getAttribute('aria-controls')).hidden = close
    }
    if (all) all.textContent = folders.some(expanded) ? '全部收起' : '全部展开'
  })

  return {
    group, overview, reuseRows,
    resetSearch: () => filtered.clear(),
    expand(id) { collapsed.delete(id); filtered.delete(id) }
  }
}
