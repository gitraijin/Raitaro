'use strict'
// Ways into the node besides the code on its screen, the confirmation before
// something powerful, and the settings for both.

let ways = {} // from /hello: which ways there are

// answered asks until the phone has answered.
async function answered(path) {
  while (!(await call('GET', path)).done);
}
const field = (label, props) => h('label', {}, label, h('input', props))
const passField = () => field(t('sign.password'), { name: 'password', type: 'password', autocomplete: 'current-password', required: true })
const codeField = label => field(label, { name: 'code', autocomplete: 'one-time-code', autocapitalize: 'characters', spellcheck: false, maxLength: 9, required: true })

// The page before the desktop: what else than the code of the screen works.
function showWays(hello) {
  ways = hello
  put($('ways'), [hello.password, hello.totp, hello.signer], () => [
    hello.password && h('form', { onsubmit: e => {
      e.preventDefault()
      const d = new FormData(e.target)
      act(e.submitter, async () => { await call('POST', '/signin', { password: d.get('password'), code: d.get('code') || '' }); await refresh() })
    } }, passField(), hello.totp && codeField(t('in.appcode')), h('button', {}, t('pair.connect'))),
    hello.signer && h('div', {}, h('h2', {}, t('in.signer')), h('p', {}, t('in.signer.text')), btn(t('in.signer.ask'), signInWithSigner)),
  ])
}
async function signInWithSigner() {
  const { id } = await call('POST', '/signin/signer')
  say(t('in.signer.wait'))
  await answered('/signin/signer/' + id)
  say()
  await refresh()
}

// sure runs f; if the node wants to know that it is still you, it asks for that
// and runs it again.
async function sure(f) {
  try { return await f() } catch (e) {
    if (e.message !== 'confirm that it is you') throw e
  }
  if (await confirmMe()) return f()
}
async function confirmMe() {
  ways = await call('GET', '/hello')
  const d = $('dialog')
  return new Promise(done => {
    let ok = false
    const fail = h('p', { className: 'alarm', role: 'alert' })
    const send = async (button, f) => {
      button.disabled = true
      fail.textContent = ''
      try { await f(); ok = true; d.close() } catch (e) { fail.textContent = t(e.message); button.disabled = false }
    }
    const typed = ways.password || ways.totp
    const console_ = h('form', { hidden: typed || ways.signer, onsubmit: e => {
      e.preventDefault()
      const code = new FormData(e.target).get('code')
      send(e.submitter, () => call('POST', '/confirm', { code }))
    } }, h('p', {}, t('sure.console')), h('code', {}, 'raitaro pair'), codeField(t('pair.code')), h('button', {}, t('sure.ok')))
    d.replaceChildren(h('h2', {}, t('sure.title')), h('p', {}, t('sure.text')),
      typed ? h('form', { onsubmit: e => {
        e.preventDefault()
        const x = new FormData(e.target)
        send(e.submitter, () => call('POST', '/confirm', { password: x.get('password') || '', code: x.get('code') || '' }))
      } }, ways.password && passField(), ways.totp && codeField(t('in.appcode')), h('button', {}, t('sure.ok'))) : '',
      ways.signer ? h('button', { type: 'button', className: typed ? 'quiet' : '', onclick: e => send(e.currentTarget, async () => {
        const { id } = await call('POST', '/confirm/signer')
        fail.textContent = t('in.signer.wait')
        await answered('/waiting/' + id)
      }) }, t('in.signer.ask')) : '',
      console_, fail,
      h('div', { className: 'row' }, h('button', { type: 'button', className: 'quiet', onclick: () => d.close() }, t('cancel')),
        console_.hidden && h('button', { type: 'button', className: 'quiet', onclick: e => { console_.hidden = false; e.currentTarget.remove() } }, t('sure.other'))))
    d.onclose = () => done(ok)
    d.showModal()
  })
}

// --- the settings -----------------------------------------------------------------
let signIn, scan // scan: a QR code that is being scanned
async function loadSignIn() {
  signIn = await call('GET', '/signin')
  renderDesk()
}
const changeSignIn = async (path, body) => {
  const out = await sure(() => call('POST', '/signin/' + path, body || {}))
  await loadSignIn()
  return out
}
async function choosePassword() {
  const password = await ask(t('in.password'), t('in.password.note'), t('sure.ok'), { type: 'password', autocomplete: 'new-password', minLength: 10, required: true })
  if (password) await changeSignIn('password', { password })
}
async function startApp2FA() {
  const x = await sure(() => call('POST', '/signin/totp/new', {}))
  if (!x) return
  scan = { kind: 'totp', qr: x.qr, text: x.secret }
  renderDesk()
}
async function finishApp2FA(code) {
  const codes = await sure(() => call('POST', '/signin/totp', { code }))
  if (!codes) return
  scan = { kind: 'codes', codes }
  await loadSignIn()
}
async function pairSigner() {
  const name = await ask(t('in.signer.add'), t('in.signer.name'), t('sure.ok'), { maxLength: 40, required: true, value: 'Kinko' })
  if (!name) return
  const x = await sure(() => call('POST', '/signin/signers', { name }))
  if (!x) return
  const mine = scan = { kind: 'signer', qr: x.qr, text: x.uri }
  renderDesk()
  try { await answered('/waiting/' + x.id) } finally { if (scan === mine) scan = null }
  await loadSignIn()
}
async function setRelays() {
  const relays = await ask(t('in.relays'), t('in.relays.note'), t('sure.ok'), { value: signIn.relays.join(' '), spellcheck: false, autocapitalize: 'none' })
  if (relays !== null) await changeSignIn('relays', { relays })
}
async function power(action) {
  if (!await ask(t('power.' + action + '.ask'), t(S.cluster ? 'power.cluster' : 'power.single'), t('power.' + action), null, true)) return
  if (await sure(() => call('POST', '/power', { action }))) say(t('power.done'))
}

function signInGroups() {
  if (!signIn) { loadSignIn().catch(e => say(e.message)); return [] }
  const x = signIn, line = (name, state, ...buttons) => h('li', {}, h('div', {}, h('b', {}, name)), state || h('span'), h('div', { className: 'row' }, buttons))
  const picture = scan?.qr && h('div', { className: 'scan' }, h('img', { src: scan.qr, alt: 'QR' }), h('div', {}, h('p', {}, t(scan.kind === 'totp' ? 'in.totp.scan' : 'in.signer.scan')),
    copyRow('', scan.text), scan.kind === 'totp' && h('form', { className: 'row', onsubmit: e => {
      e.preventDefault()
      act(e.submitter, () => finishApp2FA(new FormData(e.target).get('code')))
    } }, h('input', { name: 'code', inputMode: 'numeric', maxLength: 7, required: true, autocomplete: 'one-time-code', 'aria-label': t('in.appcode'), placeholder: '123 456' }), h('button', {}, t('sure.ok'))),
    btn(t('cancel'), () => { scan = null; renderDesk() }, 'quiet')))
  const codes = scan?.kind === 'codes' && h('div', { className: 'failure' }, h('b', {}, t('in.codes')), h('p', {}, t('in.codes.text')), h('pre', {}, scan.codes.join('\n')),
    btn(t('recovery.done'), () => { scan = null; renderDesk() }))
  return [group(t('in.title'), h('p', {}, t('in.text')), h('ul', { className: 'members ways' },
    line(t('in.password'), lamp(x.password ? 'ok' : 'off', t(x.password ? 'on' : 'off')), btn(t(x.password ? 'change' : 'setup'), choosePassword, 'quiet'),
      x.password && btn(t('remove'), () => changeSignIn('password', { password: '' }), 'quiet')),
    line(t('in.totp'), lamp(x.totp ? 'ok' : 'off', x.totp ? t('in.codes.left', { n: x.recovery }) : t('off')), !x.totp && btn(t('setup'), startApp2FA, 'quiet'),
      x.totp && btn(t('turnoff'), () => changeSignIn('totp/off'), 'quiet')),
    x.signers.map(s => line(s.name, h('small', {}, s.npub.slice(0, 12) + '…' + s.npub.slice(-6)), btn(t('remove'), () => changeSignIn('signers/remove', { npub: s.npub }), 'quiet'))),
    line(t('in.signer'), '', btn(t('in.signer.add'), pairSigner, 'quiet'), btn(t('in.relays'), setRelays, 'quiet')),
    line(t('term.title'), lamp(x.terminal ? 'ok' : 'off', t(x.terminal ? 'on' : 'off')), btn(t(x.terminal ? 'turnoff' : 'turnon'), () => changeSignIn('terminal', { terminal: !x.terminal }), 'quiet'),
      x.terminal && h('a', { className: 'button quiet', href: 'terminal/', target: '_blank' }, t('app.open')))), picture, codes),
  group(t('in.devices'), h('ul', { className: 'members' }, x.sessions.map(s => h('li', {}, h('div', {}, h('b', {}, (s.device || t('in.device')) + (s.app ? ' · ' + (APPS.find(a => a.id === s.app)?.name || s.app) : '')),
    h('small', {}, new Date(s.created * 1000).toLocaleDateString(lang) + (s.current ? ' · ' + t('in.this') : ''))), h('span'),
  btn(t('in.out'), async () => { await call('DELETE', '/signin/sessions/' + s.id); if (s.current) await refresh(); else await loadSignIn() }, 'quiet')))))]
}
