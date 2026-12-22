'use strict'
// The door of an app, on the port of the app itself (server/appgate.go). Whoever
// gets in is sent on to where they wanted to go.
const $ = id => document.getElementById(id)
const nav = (navigator.language || 'en').slice(0, 2).toLowerCase(), lang = I18N[nav] ? nav : 'en'
const t = (key, vars) => (I18N[lang][key] || I18N.en[key] || key).replace(/\{(\w+)\}/g, (m, k) => vars?.[k] ?? m)
document.documentElement.lang = lang

// Only a place of this app, never another site.
function wanted() {
  const to = new URLSearchParams(location.search).get('to') || '/'
  try {
    const u = new URL(to, location.origin)
    if (to.startsWith('/') && u.origin === location.origin && !u.pathname.startsWith('/_gate')) return u.pathname + u.search + location.hash
  } catch {}
  return '/'
}
const enter = () => location.replace(wanted())
function say(text) { $('message').textContent = text || ''; $('message').hidden = !text }
async function call(method, path, body) {
  let res, data
  try {
    res = await fetch('/_gate/api/v1' + path, { method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body && JSON.stringify(body) })
    data = await res.json()
  } catch { throw new Error('err.offline') }
  if (!res.ok) throw new Error(data.error)
  return data
}
function el(tag, props, ...kids) {
  const e = Object.assign(document.createElement(tag), props)
  e.append(...kids.filter(Boolean))
  return e
}
const field = (label, props) => el('label', {}, label, el('input', { required: true, ...props }))
const code = label => field(label, { name: 'code', autocomplete: 'one-time-code', autocapitalize: 'characters', spellcheck: false, maxLength: 9 })
async function run(button, f) {
  button.disabled = true
  say()
  try { await f(); enter() } catch (e) { say(t(e.message)); button.disabled = false }
}
const form = (path, ...kids) => el('form', { onsubmit: e => {
  e.preventDefault()
  run(e.submitter || e.target.querySelector('button'), () => call('POST', path, Object.fromEntries(new FormData(e.target))))
} }, ...kids, el('button', {}, t('pair.connect')))

async function start() {
  const hello = await call('GET', '/hello')
  if (hello.in) { enter(); return }
  document.title = t('gate.title', { a: hello.app })
  $('title').textContent = document.title
  $('node').textContent = hello.node
  $('hint').textContent = t('gate.hint', { n: hello.node })
  $('ways').replaceChildren(...[
    hello.signer && el('div', {}, el('h2', {}, t('in.signer')), el('p', {}, t('in.signer.text')), el('button', { type: 'button', onclick: e => run(e.currentTarget, async () => {
      const { id } = await call('POST', '/signin/signer')
      say(t('in.signer.wait'))
      while (!(await call('GET', '/signin/signer/' + id)).done);
    }) }, t('in.signer.ask'))),
    hello.password && form('/signin', field(t('sign.password'), { name: 'password', type: 'password', autocomplete: 'current-password' }), hello.totp && code(t('in.appcode'))),
    el('div', {}, el('p', {}, t('gate.console') + ' ', el('code', {}, 'raitaro pair')), form('/pair', code(t('pair.code')))),
  ].filter(Boolean))
}
start().catch(e => say(t(e.message)))
