// Keep the original text, including whitespace and numeric precision. Gutter
// numbers come from CSS and are never included in the copied configuration.
export function renderJSON(element, text) {
  element.textContent = ''
  element.scrollTop = element.scrollLeft = 0
  if (!text) return
  // Avoid expanding large records into tens of thousands of DOM nodes.
  if (text.length > 256 * 1024) {
    element.textContent = text
    return
  }
  const content = document.createDocumentFragment()
  const tokens = /"(?:\\.|[^"\\])*"([ \t]*:)?|(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)|\b(?:true|false|null)\b/g
  let budget = 6000
  for (const line of text.split('\n')) {
    if (--budget < 0) {
      element.textContent = text
      return
    }
    if (content.childNodes.length) content.append('\n')
    const row = document.createElement('span')
    row.className = 'json-line'
    let offset = 0
    for (const match of line.matchAll(tokens)) {
      if (--budget < 0) {
        element.textContent = text
        return
      }
      const [value, colon = '', number] = match
      const token = document.createElement('span')
      token.className = colon ? 'json-key' : number ? 'json-number' :
        value.startsWith('"') ? 'json-string' : 'json-literal'
      if (offset < match.index) row.append(line.slice(offset, match.index))
      offset = match.index + value.length - colon.length
      token.textContent = line.slice(match.index, offset)
      row.append(token)
    }
    row.append(line.slice(offset))
    content.append(row)
  }
  element.append(content)
}
