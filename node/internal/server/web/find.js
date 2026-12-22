'use strict'
// Search: Ctrl+K, the slash key, or the button on the home screen. It finds
// pages, apps and what can be done with them.

function findable() {
  const page = (name, place, also = '') => ({ name, note: t('find.page'), also, run: () => go(place) })
  const out = [page(t('nav.store'), 'store'), page(t('nav.resources'), 'resources', 'cpu ram ' + t('disk')), page('Bitcoin', 'bitcoin', t('btc.difficulty') + ' ' + t('btc.mempool')), page('Lightning', 'lightning', ['lnd', t('ln.send'), t('ln.receive'), t('ln.channels')].join(' ')),
    page(t('nav.settings'), 'settings', [t('set.look'), t('set.lang'), t('in.password'), t('power.title')].join(' ')), page(t('bak.title'), 'backup', 'restic nas usb s3 sftp'),
    page(t('upd.title'), 'update', 'update version'), page(t('sto.title'), 'storage', 'raid ssd smart'), page(t('widget.edit'), 'widgets')]
  if (S.cluster) out.push(page(t('nav.cluster'), 'cluster', S.cluster.members.map(m => m.name).join(' ')))
  for (const a of APPS) {
    const about = [a.id, tagline(a)].join(' ')
    if (!a.installed) { out.push({ name: a.name, icon: a, note: t('app.install'), also: about, run: () => go('app/' + a.id) }); continue }
    if (a.open && a.running) out.push({ name: a.name, icon: a, note: t('app.open'), also: about, run: () => window.open(openURL(a), '_blank', 'noopener') })
    out.push({ name: a.name, icon: a, note: t('app.settings'), also: about, run: () => go('app/' + a.id) })
    if (!busy(a)) for (const x of a.running ? ['restart', 'stop'] : ['start']) out.push({ name: a.name, icon: a, note: t('app.' + x), also: a.id, low: true, run: () => appAction(a, x).catch(e => say(t(e.message))) })
  }
  return out
}
// Each word has to be there; a name that begins with it comes first.
function matches(text) {
  const plain = s => s.toLowerCase().normalize('NFD').replace(/\p{M}/gu, '')
  const words = plain(text).split(/\s+/).filter(Boolean)
  return findable().map((x, i) => {
    const name = plain(x.name), all = plain([x.name, x.note, x.also].join(' '))
    if (!words.every(w => all.includes(w))) return null
    return [x, words.reduce((n, w) => n + (name.startsWith(w) ? 0 : name.includes(w) ? 1 : 3), x.low ? 2 : 0) + i / 1000]
  }).filter(Boolean).sort((a, b) => a[1] - b[1]).map(x => x[0]).slice(0, words.length ? 9 : 7)
}
function openFind() {
  const d = $('dialog')
  if (d.open || current !== 'desk') return
  let at = 0, list = []
  const field = h('input', { type: 'search', placeholder: t('find.hint'), 'aria-label': t('find.title'), autocomplete: 'off', spellcheck: false, role: 'combobox', 'aria-expanded': 'true', 'aria-controls': 'found' })
  const found = h('ul', { id: 'found', role: 'listbox' })
  const take = x => { d.close(); x.run() }
  const paint = () => {
    list = matches(field.value)
    at = Math.min(at, Math.max(0, list.length - 1))
    found.replaceChildren(...list.map((x, i) => h('li', { role: 'option', id: 'found-' + i, 'aria-selected': String(i === at), onclick: () => take(x) },
      x.icon ? tile(x.icon) : h('span', { className: 'tile' }, sign('search')), h('b', {}, x.name), h('span', {}, x.note))))
    if (!list.length) found.replaceChildren(h('li', { className: 'none' }, t('find.none')))
    field.setAttribute('aria-activedescendant', 'found-' + at)
    found.children[at]?.scrollIntoView({ block: 'nearest' })
  }
  field.addEventListener('input', () => { at = 0; paint() })
  field.addEventListener('keydown', e => {
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key]
    if (step && list.length) { e.preventDefault(); at = (at + step + list.length) % list.length; paint() }
    if (e.key === 'Enter') { e.preventDefault(); if (list[at]) take(list[at]) }
  })
  d.classList.add('find')
  d.addEventListener('close', () => d.classList.remove('find'), { once: true })
  d.replaceChildren(field, found)
  paint()
  d.showModal()
  field.focus()
}
window.addEventListener('keydown', e => {
  const typing = /^(INPUT|SELECT|TEXTAREA)$/.test(document.activeElement?.tagName) || document.activeElement?.closest?.('.xterm')
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k' || e.key === '/' && !typing && !e.ctrlKey && !e.metaKey) {
    if (current !== 'desk') return
    e.preventDefault()
    openFind()
  }
})
$('find').addEventListener('click', openFind)
$('dialog').addEventListener('click', e => { if (e.target === $('dialog') && $('dialog').classList.contains('find')) $('dialog').close() })
