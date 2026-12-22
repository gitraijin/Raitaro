'use strict'
// Widgets of the home screen, and what the machine and its apps use.

let RES = [] // machines, from GET /resources
const own = () => RES.find(m => m.self)
const share = v => num((v * 100).toFixed(v < .0995 && v > 0 ? 1 : 0)) + ' %'
const size = n => n >= 1e12 ? num((n / 1e12).toFixed(1)) + ' TB' : n >= 1e9 ? num((n / 1e9).toFixed(1)) + ' GB' : num(Math.round(n / 1e6)) + ' MB'
const speed = n => (n >= 1e6 ? num((n / 1e6).toFixed(1)) + ' MB' : num(Math.round(n / 1e3)) + ' kB') + '/s'
const LIVE = ['cpu', 'memory', 'network', 'temperature', 'apps'] // widgets that need the numbers

async function updateResources() {
  if (route()[0] !== 'resources' && !chosenWidgets().some(id => LIVE.includes(id))) return
  // Without the numbers the desktop still works.
  RES = await call('GET', '/resources').catch(() => [])
}

// --- one line over the last five minutes ---------------------------------------
const POINTS = 60
// chart draws values 0..1. The element stays, so pointing at it survives a poll.
function chart(label, big) {
  const line = svg('path', { class: 'curve' }), area = svg('path', { class: 'area' })
  const at = svg('line', { class: 'at', y1: 0, y2: 100, visibility: 'hidden' })
  const tip = big && h('output', { hidden: true })
  const grid = big ? [25, 50, 75].map(y => svg('line', { class: 'grid', x1: 0, x2: 100, y1: y, y2: y })) : []
  const e = h('div', { className: 'chart' + (big ? ' big' : ''), role: 'img', 'aria-label': label },
    svg('svg', { viewBox: '0 0 100 100', preserveAspectRatio: 'none', 'aria-hidden': 'true' }, ...grid, area, line, at), tip)
  let values = [], pointed = null
  const point = () => {
    const i = pointed == null ? -1 : Math.round(pointed * (POINTS - 1)) - (POINTS - values.length)
    const on = i >= 0 && i < values.length
    at.setAttribute('visibility', on ? 'visible' : 'hidden')
    tip.hidden = !on
    if (!on) return
    const x = (i + POINTS - values.length) / (POINTS - 1) * 100
    at.setAttribute('x1', x)
    at.setAttribute('x2', x)
    tip.textContent = `${share(values[i])} · ${new Date(Date.now() - (values.length - 1 - i) * 5000).toLocaleTimeString(lang)}`
    tip.style.left = Math.min(82, Math.max(18, x)) + '%'
  }
  if (big) {
    e.addEventListener('pointermove', ev => { const r = e.getBoundingClientRect(); pointed = (ev.clientX - r.left) / r.width; point() })
    e.addEventListener('pointerleave', () => { pointed = null; point() })
  }
  e.draw = v => {
    values = v
    const d = v.map((y, i) => `${i ? 'L' : 'M'}${((i + POINTS - v.length) / (POINTS - 1) * 100).toFixed(2)} ${(100 - Math.min(1, y) * 100).toFixed(1)}`).join('')
    line.setAttribute('d', d)
    area.setAttribute('d', v.length > 1 ? `${d}L100 100L${((POINTS - v.length) / (POINTS - 1) * 100).toFixed(2)} 100Z` : '')
    if (big) point()
  }
  return e
}

// --- widgets ---------------------------------------------------------------------
const usageName = u => u.kind === 'app' ? APPS.find(a => a.id === u.id)?.name || u.id : t('use.' + u.id)
const usageTile = u => {
  const a = u.kind === 'app' && APPS.find(a => a.id === u.id)
  return a ? tile(a) : h('span', { className: 'tile part' }, sign({ bitcoind: 'bitcoin', lnd: 'lightning', files: 'files' }[u.id] || 'chip'))
}
const live = f => { const m = own(); return m ? f(m) : [h('strong', { className: 'words' }, t('res.wait'))] }
const WIDGETS = {
  bitcoin: {
    to: 'bitcoin', name: () => 'Bitcoin', on: () => S.setup.chain !== 'witness',
    draw() {
      const b = S.bitcoin
      return [h('strong', {}, b.syncing ? num((b.progress * 100).toFixed(1)) + ' %' : num(b.blocks)),
        b.syncing ? h('progress', { max: 1, value: b.progress }) : null,
        h('small', {}, !b.ready ? t('ln.starting') : b.syncing ? `${num(b.blocks)} ${t('btc.of', { n: num(b.headers) })}` : t('btc.synced'))]
    },
  },
  lightning: {
    to: 'lightning', name: () => 'Lightning', on: () => S.setup.chain !== 'witness',
    draw() {
      const l = S.lightning
      return l.state === 'ready' ? [h('strong', {}, num(l.channels), h('i', {}, t('ln.channels'))), h('small', {}, lightningText(l))]
        : [h('strong', { className: 'words' }, lightningText(l))]
    },
  },
  cpu: { to: 'resources', name: () => t('res.cpu'), curve: 'cpu_history', draw: () => live(m => [h('strong', {}, share(m.cpu))]) },
  memory: {
    to: 'resources', name: () => t('res.memory'), curve: 'mem_history',
    draw: () => live(m => [h('strong', {}, size(m.mem_used), h('i', {}, t('disk.of', { n: size(m.mem_total) })))]),
  },
  disk: {
    to: 'resources', name: () => t('disk'), on: () => S.disk_total,
    draw() {
      const used = 1 - S.disk_free / S.disk_total
      return [h('strong', {}, bytes(S.disk_free)), h('progress', { max: 1, value: used, className: used > .9 ? 'full' : '' }),
        h('small', {}, t('disk.free', { n: '' }).trim() + ' ' + t('disk.of', { n: bytes(S.disk_total) }))]
    },
  },
  cluster: {
    to: 'cluster', name: () => t('nav.cluster'), on: () => S.cluster,
    draw: () => [clusterMini(S.cluster), h('small', {}, S.cluster.active ? `${S.cluster.active}: ${t('cl.active')}`
      : t('cl.online', { n: S.cluster.members.filter(m => m.online).length, m: S.cluster.members.length }))],
  },
  apps: {
    to: 'resources', name: () => t('res.top'),
    draw: () => live(m => [h('ul', { className: 'top' }, [...m.items].sort((a, b) => b.mem - a.mem).slice(0, 3).map(u =>
      h('li', {}, usageTile(u), h('span', {}, usageName(u)), h('b', {}, size(u.mem)))))]),
  },
  network: {
    to: 'resources', name: () => t('res.network'),
    draw: () => live(m => [h('dl', { className: 'net' }, h('dt', {}, t('res.in')), h('dd', {}, speed(m.net_in)), h('dt', {}, t('res.out')), h('dd', {}, speed(m.net_out)))]),
  },
  temperature: {
    to: 'resources', name: () => t('res.temperature'), on: () => !own() || own().temperature,
    draw: () => live(m => [h('strong', {}, num(Math.round(m.temperature)) + ' °C')]),
  },
}
const FIRST = ['bitcoin', 'lightning', 'cpu', 'memory', 'disk', 'cluster']
function chosenWidgets() {
  return LAYOUT.widgets?.filter(id => Object.hasOwn(WIDGETS, id)) || FIRST
}
function keepWidgets(list) {
  setLayout(l => { l.widgets = list })
  updateResources().then(renderDesk)
}
function moveWidget(id, step) {
  const list = [...chosenWidgets()], i = list.indexOf(id), to = i + step
  if (i < 0 || to < 0 || to >= list.length) return
  list.splice(i, 1)
  list.splice(to, 0, id)
  keepWidgets(list)
}
const dropWidget = id => keepWidgets(chosenWidgets().filter(x => x !== id))

function renderWidgets() {
  const ids = chosenWidgets().filter(id => !WIDGETS[id].on || WIDGETS[id].on())
  put($('widgets'), ids, () => [...ids.map(id => {
    const w = WIDGETS[id]
    const e = h('a', { className: 'widget w-' + id, href: '#/' + w.to, 'data-widget': id, 'data-drag': 'widget:' + id }, h('h2', {}, w.name()), h('div', {}), w.curve && chart(w.name()))
    onHold(e, (x, y) => openMenu(x, y, [
      menuItem(t('widget.left'), () => moveWidget(id, -1)), menuItem(t('widget.right'), () => moveWidget(id, 1)),
      menuItem(t('widget.remove'), () => dropWidget(id)), menuItem(t('widget.edit'), () => go('widgets')),
    ]))
    return e
  }), h('a', { className: 'widget-edit', href: '#/widgets', title: t('widget.edit'), 'aria-label': t('widget.edit') }, sign('plus'))])
  for (const e of $('widgets').querySelectorAll('[data-widget]')) {
    const w = WIDGETS[e.dataset.widget], made = w.draw()
    put(e.children[1], made.map(x => x?.outerHTML), () => made)
    if (w.curve) e.lastChild.draw(own()?.[w.curve] || [])
  }
}

function widgetsWindow() {
  const on = chosenWidgets(), off = Object.keys(WIDGETS).filter(id => !on.includes(id))
  const can = id => !WIDGETS[id].on || WIDGETS[id].on()
  const step = (id, by, icon, label) => h('button', { type: 'button', className: 'quiet round', 'aria-label': `${WIDGETS[id].name()}: ${label}`, title: label, onclick: () => moveWidget(id, by) }, sign(icon))
  return [h('p', { className: 'lead' }, t('widget.text')),
    h('ul', { className: 'members arrange' }, [...on, ...off].filter(can).map(id => h('li', {},
      h('label', { className: 'place' }, h('input', { type: 'checkbox', checked: on.includes(id),
        onchange: e => e.target.checked ? keepWidgets([...chosenWidgets(), id]) : dropWidget(id) }), h('b', {}, WIDGETS[id].name())),
      on.includes(id) && h('span', { className: 'row' }, on.indexOf(id) > 0 && step(id, -1, 'up', t('widget.left')), on.indexOf(id) < on.length - 1 && step(id, 1, 'down', t('widget.right')))))),
  ]
}

// --- the window ------------------------------------------------------------------
// The frame is built once, the numbers are painted into it.
function resourcesWindow() {
  if (!RES.length) return h('p', { className: 'lead' }, t('res.wait'))
  return RES.map((m, i) => h('section', { className: 'machine-use', 'data-machine': i },
    RES.length > 1 && h('h2', { className: 'headline' }, m.name, m.self && h('small', {}, t('cl.this'))),
    h('div', { className: 'charts' }, [['cpu', 'cpu_history'], ['memory', 'mem_history']].map(([k, history]) =>
      h('div', { 'data-chart': history }, h('h3', {}, t('res.' + k)), h('p', { className: 'figure' }), chart(t('res.' + k), true), h('small', {}, t('res.span'))))),
    h('div', { 'data-facts': '' }), h('div', { 'data-table': '' })))
}
function paintResources() {
  for (const host of $('window-body').querySelectorAll('[data-machine]')) {
    const m = RES[host.dataset.machine]
    if (!m) continue
    const figures = { cpu_history: [share(m.cpu), t('res.cores', { n: m.cores })], mem_history: [size(m.mem_used), t('disk.of', { n: size(m.mem_total) })] }
    for (const c of host.querySelectorAll('[data-chart]')) {
      const f = figures[c.dataset.chart]
      put(c.children[1], f, () => [document.createTextNode(f[0]), h('small', {}, f[1])])
      c.querySelector('.chart').draw(m[c.dataset.chart] || [])
    }
    const rows = [
      m.disk_total > 0 && [t('disk'), `${t('disk.free', { n: bytes(m.disk_free) })} ${t('disk.of', { n: bytes(m.disk_total) })}`],
      [t('res.network'), `${t('res.in')} ${speed(m.net_in)} · ${t('res.out')} ${speed(m.net_out)}`],
      m.temperature > 0 && [t('res.temperature'), num(Math.round(m.temperature)) + ' °C'],
    ]
    put(host.querySelector('[data-facts]'), rows, () => facts(rows))
    const items = [...m.items].sort((a, b) => b.mem - a.mem || (b.disk || 0) - (a.disk || 0))
    const cells = items.map(u => [u.id, usageName(u), u.kind === 'service' && u.id === 'files' ? '' : share(u.cpu), u.mem ? size(u.mem) : '', u.disk ? size(u.disk) : ''])
    put(host.querySelector('[data-table]'), cells, () => h('table', {}, h('thead', {}, h('tr', {}, ['res.what', 'res.cpu', 'res.memory', 'disk'].map(k => h('th', { scope: 'col' }, t(k))))),
      h('tbody', {}, items.map((u, i) => h('tr', {}, h('th', { scope: 'row' }, h('span', {}, usageTile(u), cells[i][1])), cells[i].slice(2).map(c => h('td', {}, c || '–')))))))
  }
}
