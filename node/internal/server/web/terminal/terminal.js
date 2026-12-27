'use strict'
// The terminal: tabs, each with a shell on a machine (server/terminal.go). A
// page of its own, because xterm.js needs a looser rule for styles.

const $ = id => document.getElementById(id)
const saved = localStorage.getItem('raitaro-lang')
const lang = [saved, (navigator.language || 'en').slice(0, 2).toLowerCase()].find(l => I18N[l]) || 'en'
document.documentElement.lang = lang
document.body.dataset.theme = localStorage.getItem('raitaro-colours') || 'storm'
const t = (key, vars) => {
  const text = I18N[lang][key] || I18N.en[key] || key
  return vars ? text.replace(/\{(\w+)\}/g, (m, k) => vars[k] ?? m) : text
}
function h(tag, props, ...kids) {
  const e = document.createElement(tag)
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v)
    else if (k in e) e[k] = v
    else e.setAttribute(k, v === true ? '' : v)
  }
  e.append(...kids.flat().filter(k => k != null && k !== false))
  return e
}
let sayTimer
function say(text) {
  clearTimeout(sayTimer)
  $('message').textContent = text || ''
  $('message').hidden = !text
  if (text) sayTimer = setTimeout(say, 9000)
}
async function call(method, path, body) {
  let res
  try {
    res = await fetch('/api/v1' + path, { method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body && JSON.stringify(body) })
  } catch { throw new Error(t('err.offline')) }
  if (res.status === 401) { location.href = '/'; throw new Error(t('err.unpaired')) }
  const data = await res.json()
  if (!res.ok) throw new Error(data.error)
  return data
}
async function act(button, f) {
  button.disabled = true
  try { await f() } catch (e) { say(t(e.message)) } finally { button.disabled = false }
}
const btn = (label, f, cls) => h('button', { type: 'button', className: cls || '', onclick: e => act(e.currentTarget, f) }, label)

let T, tabs = [], now = null, ctrl = false

async function load() {
  T = await call('GET', '/terminal')
  render()
}
function render() {
  $('tabs').replaceChildren(h('button', { type: 'button', 'aria-current': !now, onclick: () => pick(null), title: t('term.title') }, '☰'),
    ...tabs.map(x => h('button', { type: 'button', 'aria-current': x === now, onclick: () => pick(x) }, x.name,
      h('span', { className: 'end', role: 'button', 'aria-label': t('close'), onclick: e => { e.stopPropagation(); end(x) } }, '×'))))
  $('start').hidden = !!now
  $('keys').hidden = !now || !matchMedia('(pointer: coarse)').matches
  for (const x of tabs) x.box.hidden = x !== now
  if (now) { now.fit.fit(); now.term.focus(); return }
  if (!T.on) { $('start').replaceChildren(h('h1', {}, t('term.title')), h('p', {}, t('term.off')), h('a', { className: 'button', href: '/#/settings' }, t('nav.settings'))); return }
  const row = (name, note, ...more) => h('li', {}, h('div', {}, h('b', {}, name), note && h('small', {}, note)), more)
  $('start').replaceChildren(h('h1', {}, t('term.title')), h('p', {}, t('term.lead')),
    h('ul', {}, T.machines.length ? T.machines.map(m => row(m.name, m.online ? '' : t('cl.offline'), m.online && btn(t('app.open'), () => open(m.name, { machine: m.id }))))
      : row(t('term.here'), '', btn(t('app.open'), () => open('Raitaro', {}))),
    T.hosts.map(x => row(x.name, x.target + (x.gate ? ' · Kinko Gate' : ''), btn(t('app.open'), () => open(x.name, { host: x.target })),
      btn(t('turnoff'), () => store({ hosts: T.hosts.filter(y => y !== x) }), 'quiet')))),
    addForm(), h('p', {}, t('term.key')), h('code', {}, T.key || ''))
}
function addForm() {
  const gate = h('input', { type: 'checkbox', name: 'gate', onchange: () => { more.hidden = !gate.checked } })
  const more = h('div', { hidden: true }, h('label', {}, t('term.gate.url'), h('input', { name: 'url', type: 'url', value: T.gate.url, placeholder: 'https://gate.example.com' })),
    h('label', {}, 'npub', h('input', { name: 'npub', value: T.gate.npub, autocapitalize: 'none', spellcheck: false, placeholder: 'npub1…' })))
  return h('form', { onsubmit: e => {
    e.preventDefault()
    const d = new FormData(e.target)
    act(e.submitter, () => store({ hosts: [...T.hosts, { name: d.get('name'), target: d.get('target'), gate: d.has('gate') }],
      gate: d.has('gate') ? { url: d.get('url'), npub: d.get('npub').trim() } : T.gate }))
  } }, h('h2', {}, t('term.add')), h('p', {}, t('term.target')),
  h('label', {}, t('setup.name'), h('input', { name: 'name', maxLength: 40 })),
  h('label', {}, 'ssh', h('input', { name: 'target', required: true, autocapitalize: 'none', spellcheck: false, placeholder: 'alice@192.168.1.20' })),
  h('label', { className: 'place' }, gate, ' ', t('term.gate')), more, h('button', {}, t('term.add')))
}
async function store(change) {
  if (await sure(() => call('POST', '/terminal', { hosts: T.hosts, gate: T.gate, ...change }))) await load()
}

async function open(name, where) {
  T = await call('GET', '/terminal')
  if (!T.allowed && !await confirmMe()) return
  const x = { name, where, box: h('div', { className: 'screen' }) }
  x.term = new Terminal({ cursorBlink: true, fontSize: innerWidth < 600 ? 12 : 14, scrollback: 5000, fontFamily: 'ui-monospace, "JetBrains Mono", Menlo, Consolas, monospace',
    theme: { background: '#0b0d14', foreground: '#e9e4d6', cursor: '#ffc93c', selectionBackground: '#3a4163' } })
  x.fit = new FitAddon.FitAddon()
  x.term.loadAddon(x.fit)
  x.term.onData(s => {
    if (ctrl && s.length === 1) { s = String.fromCharCode(s.toUpperCase().charCodeAt(0) & 31); hold(false) }
    if (x.ws?.readyState === 1) x.ws.send(new TextEncoder().encode(s))
  })
  x.term.onResize(({ cols, rows }) => { if (x.ws?.readyState === 1) x.ws.send(JSON.stringify({ cols, rows })) })
  $('screens').append(x.box)
  tabs.push(x)
  now = x
  $('start').hidden = true
  x.term.open(x.box)
  render()
  connect(x)
}
function connect(x) {
  x.box.querySelector('.ended')?.remove()
  const ws = x.ws = new WebSocket(`wss://${location.host}/api/v1/terminal/open?` + new URLSearchParams({ ...x.where, cols: x.term.cols, rows: x.term.rows }))
  ws.binaryType = 'arraybuffer'
  ws.onopen = () => x.term.focus()
  ws.onmessage = e => x.term.write(new Uint8Array(e.data))
  ws.onclose = e => {
    if (!tabs.includes(x)) return
    x.box.append(h('div', { className: 'ended' }, t(e.reason) || t('term.ended'), btn(t('term.again'), async () => {
      if ((await call('GET', '/terminal')).allowed || await confirmMe()) connect(x)
    })))
  }
}
function pick(x) { now = x; render(); if (!x) load().catch(e => say(t(e.message))) }
function end(x) {
  tabs = tabs.filter(y => y !== x)
  x.ws?.close()
  x.term.dispose()
  x.box.remove()
  pick(now === x ? tabs.at(-1) || null : now)
}

// The keys a phone does not have.
const KEYS = [['Esc', '\x1b'], ['Tab', '\t'], ['Ctrl'], ['←', '\x1b[D'], ['↓', '\x1b[B'], ['↑', '\x1b[A'], ['→', '\x1b[C'], ['|', '|'], ['/', '/'], ['-', '-'], ['~', '~'], ['^C', '\x03']]
function hold(on) { ctrl = on; $('keys').querySelector('[data-ctrl]').setAttribute('aria-pressed', String(on)) }
$('keys').append(...KEYS.map(([label, code]) => h('button', { type: 'button', 'data-ctrl': !code, onpointerdown: e => e.preventDefault(), onclick: () => {
  if (!code) return hold(!ctrl)
  now?.ws?.send(new TextEncoder().encode(code))
} }, label)))
addEventListener('resize', () => now?.fit.fit())
load().catch(e => say(t(e.message)))
