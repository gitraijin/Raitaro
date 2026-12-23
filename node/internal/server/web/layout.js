'use strict'
// Where things are: the icons, the widgets and the dock, moved with the mouse,
// a finger or the menu. It is kept on the node, so that every browser, every
// address and every machine of a cluster shows the same desktop.
// LAYOUT: icons {mode: sorted|free, at: {app: [column, row]}}, widgets [ids],
// dock {side: left|right|bottom, style: bar|float, pins: [ids] or null,
// fold: true when the pages are put away and only the apps are there},
// seen and cleared: until when the bell was read, emptied.

const SIDES = ['left', 'right', 'bottom'], STYLES = ['bar', 'float']
const strings = x => Array.isArray(x) ? [...new Set(x.filter(s => typeof s === 'string'))] : null
function cleanLayout(x) {
  const spot = p => Array.isArray(p) && p.length === 2 && p.every(n => Number.isInteger(n) && n >= 0 && n < 500)
  return {
    icons: { mode: x?.icons?.mode === 'free' ? 'free' : 'sorted', at: Object.fromEntries(Object.entries(x?.icons?.at || {}).filter(([, p]) => spot(p))) },
    widgets: strings(x?.widgets),
    dock: { side: SIDES.includes(x?.dock?.side) ? x.dock.side : 'left', style: STYLES.includes(x?.dock?.style) ? x.dock.style : 'bar', pins: strings(x?.dock?.pins), fold: x?.dock?.fold === true },
    seen: Number(x?.seen) || 0, cleared: Number(x?.cleared) || 0,
  }
}
let LAYOUT = cleanLayout(JSON.parse(localStorage.getItem('raitaro-desk') || '{}')), layoutAsked = 0, saveTimer
async function updateLayout() {
  if (Date.now() - layoutAsked < 30000 || saveTimer || drag) return
  const first = !layoutAsked
  layoutAsked = Date.now()
  const got = await call('GET', '/desk').catch(() => null)
  if (!got || saveTimer || drag) return
  if (Object.keys(got).length) LAYOUT = cleanLayout(got)
  else if (first) { // from before the node kept it
    const old = localStorage.getItem('raitaro-widgets')
    if (old != null && !LAYOUT.widgets) { LAYOUT.widgets = old.split(' ').filter(Boolean); saveLayout() }
  }
  localStorage.setItem('raitaro-desk', JSON.stringify(LAYOUT))
}
function saveLayout() {
  localStorage.setItem('raitaro-desk', JSON.stringify(LAYOUT))
  clearTimeout(saveTimer)
  saveTimer = setTimeout(() => { saveTimer = null; call('POST', '/desk', LAYOUT).catch(e => say(t(e.message))) }, 500)
}
function setLayout(change) {
  change(LAYOUT)
  saveLayout()
  renderDesk()
}

// --- the dock ----------------------------------------------------------------------
const PAGES = { store: ['store', () => t('nav.store')], cluster: ['cluster', () => t('nav.cluster')], bitcoin: ['bitcoin', () => 'Bitcoin'], lightning: ['lightning', () => 'Lightning'],
  resources: ['gauge', () => t('nav.resources')], settings: ['settings', () => t('nav.settings')], storage: ['files', () => t('sto.title')], backup: ['up', () => t('bak.title')] }
const FIRST_PINS = ['store', 'cluster', 'bitcoin', 'lightning', 'resources', 'settings']
const pinOf = id => 'app:' + id
// Until somebody touches it, the dock has the pages and every app that runs.
const pins = () => LAYOUT.dock.pins || [...FIRST_PINS, ...APPS.filter(a => a.installed && a.running).map(a => pinOf(a.id))]
const pinApp = pin => pin.startsWith('app:') ? APPS.find(a => a.id === pin.slice(4) && a.installed) : null
const isPage = pin => Object.hasOwn(PAGES, pin)
const shownPins = () => pins().filter(p => isPage(p) ? !LAYOUT.dock.fold : pinApp(p))
const isPinned = pin => pins().includes(pin)
// Every change goes through here, with the ones that are not shown kept in place.
function setPins(f) { setLayout(l => { const list = [...pins()]; l.dock.pins = f(list) || list }) }
const unpin = pin => setPins(l => l.filter(p => p !== pin))
function pinAt(pin, before) { // before: the pin it goes in front of, none for the end
  setPins(l => {
    const list = l.filter(p => p !== pin), i = before ? list.indexOf(before) : -1
    list.splice(i < 0 ? list.length : i, 0, pin)
    return list
  })
}
function stepPin(pin, by) {
  const list = shownPins(), i = list.indexOf(pin)
  if (by < 0 && i > 0) pinAt(pin, list[i - 1])
  if (by > 0 && i < list.length - 1) pinAt(pin, list[i + 2])
}
const pinItems = pin => isPinned(pin) ? [shownPins()[0] !== pin && menuItem(t('dock.earlier'), () => stepPin(pin, -1)),
  shownPins().at(-1) !== pin && menuItem(t('dock.later'), () => stepPin(pin, 1)), menuItem(t('dock.drop'), () => unpin(pin))]
  : [menuItem(t('dock.add'), () => pinAt(pin))]

const lying = () => LAYOUT.dock.side === 'bottom' || innerWidth <= 760
function renderDock() {
  document.body.dataset.dock = LAYOUT.dock.side
  document.body.dataset.dockStyle = LAYOUT.dock.style
  $('rail-home').toggleAttribute('aria-current', route()[0] === '')
  $('clock').textContent = new Date().toLocaleTimeString(lang, { hour: '2-digit', minute: '2-digit' })
  const list = shownPins(), at = route()
  put($('rail-pins'), list.map(p => { const a = pinApp(p); return a ? [a.id, a.name, a.icon, a.running, !!a.job, a.open, a.host] : p }), () => list.map(p => {
    const a = pinApp(p)
    const e = a ? appLink(a, h('a', { className: 'app' + (a.running ? '' : ' stopped') }, tile(a), h('span', {}, a.name)))
      : h('a', { href: '#/' + p }, sign(PAGES[p][0]), h('span', {}, PAGES[p][1]()))
    e.dataset.pin = p
    e.dataset.drag = 'pin:' + p
    onHold(e, (x, y) => a ? appMenu(a, x, y) : openMenu(x, y, [...pinItems(p), menuItem(t('dock.edit'), () => go('settings'))]))
    return e
  }))
  for (const e of $('rail-pins').children) e.toggleAttribute('aria-current', e.dataset.pin === at[0] || at[0] === 'app' && e.dataset.pin === pinOf(at[1]))
  renderFold(at[0])
  fitDock()
}
// One button puts all pages (everything in the dock that is no app) away and
// brings them back. It is lit while the open page is among those put away.
function renderFold(page) {
  const b = $('rail-fold'), { fold } = LAYOUT.dock
  b.hidden = !pins().some(isPage)
  b.setAttribute('aria-expanded', String(!fold))
  b.setAttribute('aria-label', t(fold ? 'dock.unfold' : 'dock.fold'))
  b.toggleAttribute('aria-current', fold && isPage(page) && isPinned(page))
  put(b, fold, () => sign(fold ? 'pages' : 'up'))
}
$('rail-fold').addEventListener('click', () => { $('tip').hidden = true; setLayout(l => { l.dock.fold = !l.dock.fold }) })
// The icons move closer together until they are too small; then the dock scrolls.
function fitDock() {
  const rail = $('rail'), box = $('rail-pins'), n = box.children.length
  if (!n || rail.hidden) return
  const flat = lying(), [most, least] = flat ? [58, 44] : [52, 38]
  const size = e => { const r = e.getBoundingClientRect(); return flat ? r.width : r.height }
  const room = (flat ? innerWidth : innerHeight) - size($('rail-home')) - size($('rail-fold')) - size($('rail-end')) - (LAYOUT.dock.style === 'float' && innerWidth > 760 ? 66 : 44)
  const slot = Math.max(least, Math.min(most, Math.floor(room / n)))
  rail.style.setProperty('--slot', slot + 'px')
  box.classList.toggle('scrolls', slot * n > room + 1)
}
window.addEventListener('resize', () => { if (current === 'desk') renderDesk() })
$('rail-pins').addEventListener('wheel', e => {
  if (!lying() || !$('rail-pins').classList.contains('scrolls') || Math.abs(e.deltaX) > Math.abs(e.deltaY)) return
  $('rail-pins').scrollLeft += e.deltaY
  e.preventDefault()
}, { passive: false })
$('rail').addEventListener('contextmenu', e => {
  if (e.target.closest('[data-pin], #rail-home, #bell')) return
  e.preventDefault()
  openMenu(e.clientX, e.clientY, [menuItem(t('dock.edit'), () => go('settings'))])
})

// The name of what the pointer is on. Outside of the dock, which would cut it off.
function showTip(e) {
  const a = drag?.on ? null : e.target.closest?.('#rail a, #rail-fold, #bell'), tip = $('tip')
  if (!a || e.type === 'pointerover' && e.pointerType !== 'mouse') { tip.hidden = true; return }
  tip.textContent = a.querySelector('span:last-child')?.textContent || a.getAttribute('aria-label')
  tip.hidden = false
  const r = a.getBoundingClientRect(), w = tip.offsetWidth, tall = tip.offsetHeight
  const side = lying() ? 'bottom' : LAYOUT.dock.side
  tip.style.left = (side === 'left' ? r.right + 10 : side === 'right' ? r.left - w - 10 : Math.max(6, Math.min(innerWidth - w - 6, r.left + r.width / 2 - w / 2))) + 'px'
  tip.style.top = (side === 'bottom' ? r.top - tall - 12 : r.top + r.height / 2 - tall / 2) + 'px'
}
document.addEventListener('pointerover', showTip)
document.addEventListener('focusin', e => { if (e.target.matches?.(':focus-visible')) showTip(e); else $('tip').hidden = true })
document.addEventListener('pointerdown', () => { $('tip').hidden = true })

// --- the icons ---------------------------------------------------------------------
const byName = (a, b) => a.name.localeCompare(b.name, lang, { sensitivity: 'base' })
const columns = () => Math.max(1, getComputedStyle($('icons')).gridTemplateColumns.split(' ').length)
// spots gives every app a cell. What does not fit in a narrow window moves up
// to the next free one, for this window only.
function spots(apps, cols) {
  const taken = new Set(), out = {}, free = LAYOUT.icons.mode === 'free'
  const take = (id, c, r) => { taken.add(c + ' ' + r); out[id] = [c, r] }
  if (free) for (const a of apps) {
    const p = LAYOUT.icons.at[a.id]
    if (p && p[0] < cols && !taken.has(p.join(' '))) take(a.id, ...p)
  }
  let i = 0
  const next = () => { while (taken.has(i % cols + ' ' + Math.floor(i / cols))) i++; return [i % cols, Math.floor(i / cols)] }
  for (const a of [...apps].sort(free ? () => 0 : byName)) if (!out[a.id]) take(a.id, ...next())
  const last = Math.max(-1, ...Object.values(out).map(([c, r]) => r * cols + c)) + 1
  return [out, [last % cols, Math.floor(last / cols)]]
}
const settle = (e, [c, r]) => { e.style.gridColumn = c + 1; e.style.gridRow = r + 1; return e }
const myApps = () => APPS.filter(a => a.installed || busy(a) && a.job.action === 'install')
function placeIcon(id, spot) {
  const cols = columns(), [now] = spots(myApps(), cols)
  if (!now[id] || now[id].join() === spot.join()) return
  const other = Object.keys(now).find(k => k !== id && now[k].join() === spot.join())
  if (LAYOUT.icons.mode !== 'free') say(t('icons.now'))
  setLayout(l => {
    // In a narrow window the others keep the place they have in a wide one.
    const at = l.icons.mode === 'free' ? { ...now, ...l.icons.at } : now
    if (other) at[other] = now[id]
    l.icons = { mode: 'free', at: { ...at, [id]: spot } }
  })
}

// --- moving things -----------------------------------------------------------------
// Anything with data-drag="kind:id". The mouse takes it as soon as it moves, a
// finger after a moment, so that scrolling stays scrolling.
let drag = null
document.addEventListener('dragstart', e => { if (e.target.closest?.('[data-drag]')) e.preventDefault() })
document.addEventListener('pointerdown', e => {
  const from = e.target.closest?.('[data-drag]')
  if (!from || e.button || drag) return
  const [kind, ...rest] = from.dataset.drag.split(':')
  drag = { from, kind, id: rest.join(':'), x: e.clientX, y: e.clientY, pointer: e.pointerId, ready: e.pointerType === 'mouse' }
  if (!drag.ready) drag.timer = setTimeout(() => { if (drag) drag.ready = true }, 420)
})
document.addEventListener('touchmove', e => { if (drag?.ready) e.preventDefault() }, { passive: false })
document.addEventListener('pointermove', e => {
  if (!drag || e.pointerId !== drag.pointer) return
  if (!drag.on) {
    if (Math.hypot(e.clientX - drag.x, e.clientY - drag.y) < 7) return
    if (!drag.ready) { endDrag(); return } // scrolling
    beginDrag()
  }
  drag.ghost.style.transform = `translate(${e.clientX - drag.x}px, ${e.clientY - drag.y}px)`
  aim(e.clientX, e.clientY)
})
function beginDrag() {
  closeMenu()
  closeBell()
  $('tip').hidden = true
  const r = drag.from.getBoundingClientRect(), g = drag.from.cloneNode(true)
  for (const x of [g, ...g.querySelectorAll('[id]')]) x.removeAttribute('id')
  g.classList.add('ghost')
  Object.assign(g.style, { left: r.left + 'px', top: r.top + 'px', width: r.width + 'px', height: r.height + 'px' })
  document.body.append(g)
  drag.from.classList.add('lifted')
  document.body.classList.add('dragging')
  drag.mark = h('i', { className: 'mark' })
  Object.assign(drag, { on: true, ghost: g })
}
// before finds what lies behind the pointer in a row or a column.
function before(list, x, y, flat) {
  return list.find(e => { const r = e.getBoundingClientRect(); return flat ? x < r.left + r.width / 2 : y < r.top + r.height / 2 })
}
function aim(x, y) {
  const over = r => x >= r.left && x <= r.right && y >= r.top && y <= r.bottom
  const near = (r, d) => over({ left: r.left - d, right: r.right + d, top: r.top - d, bottom: r.bottom + d })
  const { mark, kind } = drag
  drag.drop = null
  const pin = kind === 'pin' ? drag.id : kind === 'icon' ? pinOf(drag.id) : null
  if (pin && near($('rail').getBoundingClientRect(), kind === 'pin' ? 26 : 4)) {
    const box = $('rail-pins'), flat = lying(), b = box.getBoundingClientRect()
    const at = before([...box.children].filter(e => e !== mark && e !== drag.from), x, y, flat)
    mark.className = 'mark in-dock'
    mark.removeAttribute('style')
    if (mark.parentNode !== box || mark.nextSibling !== (at || null)) box.insertBefore(mark, at || null)
    // At its ends a dock that scrolls moves on.
    const p = flat ? x : y, [lo, hi] = flat ? [b.left, b.right] : [b.top, b.bottom], step = p < lo + 24 ? -9 : p > hi - 24 ? 9 : 0
    if (step) flat ? box.scrollLeft += step : box.scrollTop += step
    drag.drop = () => pinAt(pin, at?.dataset.pin)
    drag.ghost.classList.remove('gone')
    return
  }
  if (kind === 'pin') {
    mark.remove()
    drag.ghost.classList.add('gone') // out of the dock: let go and it is out
    drag.drop = () => unpin(pin)
    return
  }
  if (kind === 'icon') {
    const box = $('icons'), b = box.getBoundingClientRect(), css = getComputedStyle(box), cols = columns()
    const wide = parseFloat(css.gridTemplateColumns) + parseFloat(css.columnGap), tall = drag.from.offsetHeight + parseFloat(css.rowGap)
    const c = Math.floor((x - b.left) / wide), r = Math.floor((y - b.top) / tall)
    if (c < 0 || c >= cols || r < 0 || r > 60 || !$('window').hidden && over($('window').getBoundingClientRect())) { mark.remove(); return }
    mark.className = 'mark cell'
    settle(mark, [c, r])
    if (mark.parentNode !== box) box.append(mark)
    drag.drop = () => placeIcon(drag.id, [c, r])
    return
  }
  const box = $('widgets')
  if (!near(box.getBoundingClientRect(), 60)) { mark.remove(); return }
  const others = [...box.querySelectorAll('[data-widget]')].filter(e => e !== drag.from)
  const at = others.find(e => { const r = e.getBoundingClientRect(); return y < r.top || y <= r.bottom + 7 && x < r.left + r.width / 2 })
  mark.className = 'mark widget'
  mark.style.width = drag.from.offsetWidth + 'px'
  const end = box.querySelector('.widget-edit')
  if (mark.parentNode !== box || mark.nextSibling !== (at || end)) box.insertBefore(mark, at || end)
  drag.from.classList.add('out')
  drag.drop = () => {
    const list = chosenWidgets().filter(w => w !== drag.id), i = at ? list.indexOf(at.dataset.widget) : list.length
    list.splice(i, 0, drag.id)
    keepWidgets(list)
  }
}
function endDrag(drop) {
  const d = drag
  if (!d) return
  clearTimeout(d.timer)
  if (d.on) {
    // The click that follows letting go is none.
    const eat = e => { e.preventDefault(); e.stopPropagation() }
    window.addEventListener('click', eat, { capture: true, once: true })
    setTimeout(() => window.removeEventListener('click', eat, { capture: true }), 60)
    d.ghost.remove()
    d.mark.remove()
    d.from.classList.remove('lifted', 'out')
    document.body.classList.remove('dragging')
    if (drop) d.drop?.()
  }
  drag = null
  if (d.on) renderDesk()
}
document.addEventListener('pointerup', e => { if (drag && e.pointerId === drag.pointer) endDrag(true) })
document.addEventListener('pointercancel', e => { if (drag && e.pointerId === drag.pointer) endDrag() })
window.addEventListener('blur', () => endDrag())
window.addEventListener('keydown', e => { if (e.key === 'Escape' && drag?.on) { e.stopImmediatePropagation(); endDrag() } }, true)

// --- the bell ----------------------------------------------------------------------
let NOTICES = [], noticesAsked = 0
async function updateNotices(now) {
  if (!now && Date.now() - noticesAsked < 15000) return
  noticesAsked = Date.now()
  NOTICES = await call('GET', '/notices').catch(() => NOTICES)
}
const freshNotices = () => NOTICES.filter(n => n.at > LAYOUT.cleared)
const updatesDue = () => APPS.filter(a => a.update && a.installed && !busy(a))
function noticeText(n) {
  const app = APPS.find(a => a.id === n.app)?.name || n.app, m = n.machine || S.setup.name
  if (n.kind === 'active') return t('bell.active', { m })
  if (n.kind === 'app-done') return t('bell.done.' + n.action, { a: app })
  if (n.kind === 'node-done' || n.kind === 'node-failed') return t('bell.' + n.kind, { v: n.text })
  if (n.kind === 'app-failed') return t('bell.failed', { a: app })
  const [, kind, name] = n.text.match(/^the (app|machine) (.+) (?:does not stay up|is not reachable)$/) || []
  const text = kind ? t('bell.' + kind, { x: name }) : n.text.startsWith('the cluster has no majority') ? t('cl.lead.majority') : t(n.text)
  return n.kind === 'over' ? t('bell.over', { x: text }) : text
}
const LOOKS = { 'node-done': ['check', 'ok'], 'node-failed': ['warn', 'bad'], trouble: ['warn', 'bad'], 'app-failed': ['warn', 'bad'], over: ['check', 'ok'], 'app-done': ['check', 'ok'], active: ['cluster', ''] }
function renderBell() {
  const unread = freshNotices().filter(n => n.at > LAYOUT.seen).length
  $('bell').classList.toggle('unread', unread > 0)
  $('bell').dataset.count = unread > 9 ? '9+' : unread || ''
  $('bell').setAttribute('aria-label', unread ? t('bell.new', { n: unread }) : t('bell.title'))
  if ($('notices').hidden) return
  const list = freshNotices(), due = updatesDue()
  const next = updateReady()
  put($('notices'), [list, due.map(a => a.id), next], () => [
    h('header', {}, h('h2', {}, t('bell.title')), list.length > 0 && h('button', { type: 'button', className: 'quiet', onclick: () => setLayout(l => { l.cleared = Math.floor(Date.now() / 1000) }) }, t('bell.clear'))),
    h('ul', {}, next && h('li', {}, sign('up'), h('div', {}, h('a', { href: '#/update', onclick: closeBell }, t('upd.there', { v: next })))),
      due.length > 0 && h('li', {}, sign('up'), h('div', {}, h('a', { href: '#/store', onclick: closeBell }, t('bell.updates', { n: due.length })), h('small', {}, due.map(a => a.name).join(', ')))),
      list.map(n => { const [icon, cls] = LOOKS[n.kind] || LOOKS.trouble; return h('li', { className: cls }, sign(icon), h('div', {},
        n.app || n.kind.startsWith('node-') ? h('a', { href: n.app ? '#/app/' + n.app : '#/update', onclick: closeBell }, noticeText(n)) : h('span', {}, noticeText(n)),
        h('small', {}, [n.kind !== 'active' && n.machine, new Date(n.at * 1000).toLocaleString(lang, { dateStyle: 'medium', timeStyle: 'short' })].filter(Boolean).join(' · ')))) }),
      !list.length && !due.length && !next && h('li', { className: 'none' }, t('bell.none'))),
    h('a', { href: '#/settings', className: 'note', onclick: closeBell }, t('bell.settings'))])
}
function openBell() {
  const box = $('notices')
  if (!box.hidden) { closeBell(); return }
  closeMenu()
  box.hidden = false
  $('bell').setAttribute('aria-expanded', 'true')
  renderBell()
  box.focus()
  updateNotices(true).then(() => {
    if (freshNotices()[0]?.at > LAYOUT.seen) setLayout(l => { l.seen = freshNotices()[0].at })
    else renderBell()
  })
}
function closeBell() { $('notices').hidden = true; $('bell').setAttribute('aria-expanded', 'false') }
$('bell').addEventListener('click', openBell)
document.addEventListener('pointerdown', e => { if (!$('notices').contains(e.target) && !$('bell').contains(e.target)) closeBell() })
window.addEventListener('keydown', e => { if (e.key === 'Escape' && !$('notices').hidden) { e.stopImmediatePropagation(); closeBell(); $('bell').focus() } }, true)

// --- the settings ------------------------------------------------------------------
function layoutGroups() {
  const d = LAYOUT.dock
  const choice = (side, style) => h('button', { type: 'button', className: `dock-choice at-${side} ${style}`, 'aria-pressed': String(d.side === side && d.style === style),
    onclick: () => setLayout(l => { l.dock.side = side; l.dock.style = style }) }, h('span', { 'aria-hidden': 'true' }, h('i')), t('dock.' + side), h('small', {}, t('dock.' + style)))
  const box = (value, on) => h('label', { className: 'place' }, h('input', { type: 'radio', name: 'arrange', value, checked: on,
    onchange: () => setLayout(l => { l.icons = value === 'free' ? { mode: 'free', at: spots(myApps(), columns())[0] } : { mode: 'sorted', at: {} } }) }), h('span', {}, h('b', {}, t('icons.' + value)), h('small', {}, t('icons.' + value + '.text'))))
  return [group(t('dock.title'), h('div', { className: 'docks' }, STYLES.flatMap(style => SIDES.map(side => choice(side, style)))), h('p', { className: 'note' }, t('dock.text')),
    d.pins && h('button', { type: 'button', className: 'quiet', onclick: () => setLayout(l => { l.dock.pins = null }) }, t('dock.reset'))),
  group(t('icons.title'), box('sorted', LAYOUT.icons.mode === 'sorted'), box('free', LAYOUT.icons.mode === 'free'))]
}
