'use strict'
// New versions of Raitaro itself: what there is, and the way through the machines.

let UPD = null, updAsked = 0, away = false, firstVersion = '' // GET /updates; a machine restarts and nobody answers
async function updateUpdates(now) {
  const near = route()[0] === 'update' || UPD?.rolling
  if (!now && Date.now() - updAsked < (near ? 2500 : 300000)) return
  updAsked = Date.now()
  UPD = await call('GET', '/updates').catch(e => { if (UPD?.rolling) away = true; return UPD })
}
// The page itself is of the version that served it.
function freshPage() {
  away = false
  firstVersion ||= S.version
  if (S.version !== firstVersion && !$('dialog').open && !/^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement?.tagName)) location.reload()
}
const updateReady = () => UPD?.newer && !UPD.rolling && UPD.latest

function machineState(m) {
  if (!m.online) return lamp(UPD.rolling ? 'wait' : 'bad', t(UPD.rolling ? 'upd.restarts' : 'cl.offline'))
  if (m.state === 'failed') return lamp('bad', t('upd.failed'))
  if (!UPD.rolling) return UPD.latest && m.version !== UPD.latest ? lamp('on', t('upd.old')) : lamp('ok', UPD.latest ? t('upd.done') : '')
  if (m.state === 'load' && m.progress >= 0) return lamp('wait', t('upd.load', { p: Math.floor(m.progress * 100) }))
  return { load: () => lamp('wait', t('upd.waits')), ready: () => lamp('on', t('upd.ready')), install: () => lamp('wait', t('upd.install')),
    check: () => lamp('wait', t('upd.check')), done: () => lamp('ok', t('upd.done')) }[m.state]?.() || lamp('wait', t('upd.waits'))
}

function updateWindow() {
  if (!UPD) { updateUpdates(true).then(renderDesk); return h('p', {}, t('res.wait')) }
  const u = UPD, many = u.machines.length > 1, post = (action, body) => call('POST', '/updates/' + action, body || {}).then(() => updateUpdates(true)).then(renderDesk)
  const when = s => new Date(s * 1000).toLocaleString(lang, { dateStyle: 'medium', timeStyle: 'short' })
  const notes = u.notes?.[lang] || u.notes?.en, failed = u.machines.filter(m => m.state === 'failed')
  const install = async () => {
    if (!await ask(t('upd.ask', { v: u.latest }), t(many ? 'upd.ask.many' : 'upd.ask.one'), t('upd.now'))) return
    await sure(() => call('POST', '/updates/install', { version: u.latest }))
    await updateUpdates(true)
    renderDesk()
  }
  const own = (key, on, body) => h('label', { className: 'choice' }, h('input', { type: 'checkbox', checked: on, onchange: e => post('settings', body(e.target.checked)).catch(x => say(t(x.message))) }),
    h('span', {}, h('b', {}, t(key)), h('span', {}, t(key + '.text'))))
  return [
    h('p', { className: 'figure' }, u.rolling || (u.newer ? u.latest : u.version), h('small', {}, t(u.rolling ? 'upd.rolling' : u.newer ? 'upd.new' : u.latest ? 'upd.newest' : 'upd.unknown'))),
    away && h('p', { className: 'lead', role: 'status' }, t('upd.away')),
    failed.length > 0 && h('div', { className: 'failure' }, h('b', {}, t('upd.back')), failed.map(m => h('p', {}, `${m.name}: ${t(m.error)}`))),
    u.error && h('p', { className: 'alarm' }, t(u.error)),
    u.newer && !u.rolling && h('div', { className: 'row' }, btn(t('upd.now'), install), h('small', {}, size(u.size))),
    u.rolling && h('div', { className: 'row' }, btn(t('upd.stop'), async () => { if (await ask(t('upd.stop'), t('upd.stop.text'), t('upd.stop'))) await post('stop') }, 'quiet')),
    notes && (u.newer || u.rolling) && group(t('upd.notes'), h('p', { className: 'notes' }, notes)),
    group(t(many ? 'upd.machines' : 'upd.machine'), h('ul', { className: 'members ways' }, u.machines.map(m => h('li', {},
      h('div', {}, h('b', {}, m.name), h('small', {}, [many && m.active && t('upd.active'), many && m.self && t('cl.this')].filter(Boolean).join(' · ')),
        u.rolling && m.state === 'load' && m.progress >= 0 && h('progress', { max: 1, value: m.progress }), m.state === 'load' && m.error && h('small', {}, t(m.error))),
      machineState(m), h('code', {}, m.version || '')))), many && h('p', { className: 'note' }, t('upd.order'))),
    group(t('upd.look'), h('div', { className: 'making' }, own('upd.daily', u.check, v => ({ check: v })), u.check && own('upd.count', u.count, v => ({ count: v }))),
      h('p', { className: 'note' }, t('upd.sent')), u.check && h('pre', { className: 'sent' }, `GET ${u.source}latest.json${u.count ? `?c=${many ? 1 : 0}&v=${u.version}` : ''}`),
      h('div', { className: 'row' }, btn(t('upd.search'), () => post('check'), 'quiet'), h('small', {}, u.checked ? t('upd.checked', { t: when(u.checked) }) : ''))),
  ]
}
const updateSig = () => [UPD, away]
setInterval(async () => {
  if (document.hidden || current !== 'desk' || $('dialog').open || route()[0] !== 'update' && !UPD?.rolling) return
  await updateUpdates()
  renderDesk()
}, 3000)
