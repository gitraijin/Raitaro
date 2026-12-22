'use strict'
// The Lightning window: the wallet, the channels, and what came and went. lnd runs on
// the active machine; the node asks there. Whatever spends money is shown once more
// and needs a fresh confirmation (sure).

let LND = null, lndAsked = 0, lndForm = null // GET view; what is being filled in: {mode, ...}
const lnCall = (action, body) => call('POST', '/lightning/' + action, body || {})
const lnThere = () => S.setup.chain !== 'witness' && (S.lightning.state === 'ready' || S.lightning.state === 'standby' && S.cluster?.active)
// Nothing is redrawn under somebody who types.
const typing = () => $('window').contains(document.activeElement) && /^(INPUT|TEXTAREA)$/.test(document.activeElement.tagName) && !/^(radio|checkbox)$/.test(document.activeElement.type)
async function updateLightning(now) {
  if (route()[0] !== 'lightning' || !lnThere() || !now && (typing() || Date.now() - lndAsked < 4500)) return
  lndAsked = Date.now()
  LND = await lnCall('view').catch(e => { if (now === 'loud') throw e; return LND })
}
const sat = n => num(n) + ' sat'
const lnAgain = () => updateLightning(true).then(renderDesk)
const form = (mode, more) => { lndForm = mode ? { mode, ...more } : null; renderDesk() }

const val = name => $('window-body').querySelector(`[name="${name}"]`)?.value.trim() || ''
const amountOf = () => { const v = val('ln-amount'); return /^(\d+|\d{1,3}([\s.,'’]\d{3})+)$/.test(v) ? Number(v.replace(/\D/g, '')) : 0 } // 1.000 is a thousand, 1.5 is nothing
const lnField = (label, props) => h('label', { className: 'field' }, label, h('input', { autocomplete: 'off', spellcheck: false, autocapitalize: 'none', ...props }))
const amountField = optional => lnField(t(optional ? 'ln.amount.any' : 'ln.amount'), { name: 'ln-amount', inputMode: 'numeric', placeholder: 'sat' })
function feeField() {
  const set = v => { const i = $('window-body').querySelector('[name="ln-rate"]'); i.value = v }
  return h('div', { className: 'field' }, lnField(t('fee.rate'), { name: 'ln-rate', inputMode: 'decimal', value: Math.ceil(LND.fees.hour) }),
    h('div', { className: 'row' }, ['fast', 'hour', 'day'].map(k => h('button', { type: 'button', className: 'quiet', onclick: () => set(Math.ceil(LND.fees[k])) }, `${t('fee.' + k)}: ${Math.ceil(LND.fees[k])}`))))
}
const allBox = text => h('label', { className: 'choice' }, h('input', { type: 'checkbox', checked: !!lndForm.all, onchange: e => { lndForm.all = e.target.checked; renderDesk() } }), h('span', {}, h('b', {}, text)))
const rateOf = () => { const r = Number(val('ln-rate').replace(',', '.')); if (!(r >= 1)) throw new Error('the fee is not right'); return r }

async function showQR(text, more) {
  const { qr } = await lnCall('view', { qr: more.short || text })
  lndForm = { ...lndForm, qr, text, ...more }
  renderDesk()
}
function receiveForm() {
  const f = lndForm, chain = f.way === 'chain'
  if (f.paid) return [h('p', { className: 'headline' }, lamp('ok', t('ln.received'))), btn(t('close'), () => form(null))]
  if (f.qr) return [h('div', { className: 'scan' }, h('img', { src: f.qr, alt: 'QR' }), h('div', {}, h('p', {}, t(chain ? 'ln.address.text' : 'ln.invoice.text')), copyRow(t(chain ? 'ln.address' : 'ln.invoice'), f.text)))]
  const way = (id, text) => h('label', { className: 'choice' }, h('input', { type: 'radio', name: 'ln-way', checked: (f.way || 'ln') === id, onchange: () => { f.way = id; renderDesk() } }), h('span', {}, h('b', {}, t(text)), h('span', {}, t(text + '.text'))))
  return [way('ln', 'ln.way.ln'), way('chain', 'ln.way.chain'), !chain && amountField(true), !chain && lnField(t('ln.memo'), { name: 'ln-memo', maxLength: 200 }),
    h('div', { className: 'row' }, btn(t(chain ? 'ln.address.make' : 'ln.invoice.make'), async () => {
      if (chain) { const { Address: a } = await lnCall('address'); return showQR(a, { short: 'bitcoin:' + a }) }
      const x = await lnCall('invoice', { amount: amountOf(), text: val('ln-memo') })
      await showQR(x.request, { short: x.request.toUpperCase(), hash: x.hash })
    }))]
}
function sendForm() {
  const f = lndForm
  if (f.invoice) {
    const i = f.invoice
    return [facts([[t('ln.to'), i.to], i.text && [t('ln.memo'), i.text], i.amount > 0 && [t('ln.amount'), sat(i.amount)]]), i.expired && h('p', { className: 'alarm' }, t('this invoice has expired')), !i.amount && amountField(),
      h('div', { className: 'row' }, h('button', { type: 'button', disabled: i.expired, onclick: e => act(e.currentTarget, async () => {
        const amount = i.amount || amountOf()
        if (amount <= 0) throw new Error('the amount is not right')
        if (!await ask(t('ln.pay.ask', { n: sat(amount) }), t('ln.pay.text', { to: i.to, n: sat(Math.max(Math.floor(amount / 100), 10)) }), t('ln.pay'))) return
        const done = await sure(() => lnCall('pay', { text: i.request, amount })).finally(lnAgain)
        if (done) { form(null); say(t('ln.paid', { n: sat(done.fee) })) }
      }) }, t('ln.pay')))]
  }
  if (f.address) return [facts([[t('ln.to'), h('code', {}, f.address)]]), !f.all && amountField(), allBox(t('ln.all')), feeField(),
    h('div', { className: 'row' }, btn(t('ln.send'), async () => {
      const amount = f.all ? 0 : amountOf(), rate = rateOf()
      if (!f.all && amount <= 0) throw new Error('the amount is not right')
      if (!await ask(t('ln.send.ask', { n: f.all ? t('ln.all') : sat(amount) }), t('ln.send.text', { to: f.address, n: rate }), t('ln.send'), null, true)) return
      const done = await sure(() => lnCall('send', { address: f.address, amount, all: !!f.all, rate })).finally(lnAgain)
      if (done) { form(null); say(t('ln.sent')) }
    }))]
  return [lnField(t('ln.what'), { name: 'ln-target', placeholder: 'ln… / bc1…' }), h('div', { className: 'row' }, btn(t('ln.next'), async () => {
    let text = val('ln-target'), amount = 0
    if (/^bitcoin:/i.test(text)) {
      const [address, query] = text.slice(8).split('?'), q = new URLSearchParams(query)
      text = q.get('lightning') || address
      amount = Math.round(Number(q.get('amount') || 0) * 1e8)
    }
    if (/^(lightning:)?ln/i.test(text)) f.invoice = await lnCall('decode', { text })
    else if (/^[a-z0-9]{14,100}$/i.test(text)) f.address = text
    else throw new Error('that is not an invoice')
    renderDesk()
    if (f.address && amount) $('window-body').querySelector('[name="ln-amount"]').value = amount
  }))]
}
function openForm() {
  const f = lndForm
  return [h('p', {}, t('ln.open.text')), lnField(t('ln.peer'), { name: 'ln-peer', placeholder: '02…@host:9735' }), !f.all && amountField(), allBox(t('ln.all')), feeField(),
    h('label', { className: 'choice' }, h('input', { type: 'checkbox', checked: !!f.private, onchange: e => { f.private = e.target.checked } }), h('span', {}, h('b', {}, t('ln.private')), h('span', {}, t('ln.private.text')))),
    h('div', { className: 'row' }, btn(t('ln.open'), async () => {
      const amount = f.all ? 0 : amountOf(), rate = rateOf(), peer = val('ln-peer')
      if (!f.all && amount <= 0) throw new Error('the amount is not right')
      if (!await ask(t('ln.open.ask', { n: f.all ? t('ln.all') : sat(amount) }), t('ln.open.note', { to: peer, n: rate }), t('ln.open'))) return
      const done = await sure(() => lnCall('open', { peer, amount, all: !!f.all, private: !!f.private, rate })).finally(lnAgain)
      if (done) { form(null); say(t('ln.opened')) }
    }))]
}
async function closeChannel(c) {
  const rate = c.active && await ask(t('ln.close.ask', { a: c.alias }), t('ln.close.text', { n: sat(c.local) }), t('ln.close'), { name: 'rate', inputMode: 'decimal', value: Math.ceil(LND.fees.hour), required: true, pattern: '[0-9]{1,4}', 'aria-label': t('fee.rate') }, true)
  if (c.active ? !rate : !await ask(t('ln.force.ask', { a: c.alias }), t('ln.force.text', { n: sat(c.local) }), t('ln.force'), null, true)) return
  if (await sure(() => lnCall('close', { point: c.point, rate: Number(rate) || 0, force: !c.active })).finally(lnAgain)) say(t('ln.closing'))
}

function channelLine(c) {
  const mine = h('i', {}), look = c.state !== 'open' ? ['wait', t('ln.state.' + c.state)] : c.active ? ['ok', t('ln.active')] : ['off', t('ln.away')]
  mine.style.width = Math.round(100 * c.local / Math.max(c.capacity, 1)) + '%'
  return h('li', { className: c.state === 'open' && !c.active ? 'away' : '' }, h('div', { className: 'chan-head' }, h('b', { title: c.peer }, c.alias), h('span', {}, sat(c.capacity)), c.private && h('small', {}, t('ln.private')), lamp(...look),
    c.state === 'open' ? btn(t(c.active ? 'ln.close' : 'ln.force'), () => closeChannel(c), 'quiet') : h('small', {}, c.blocks > 0 ? t('ln.free', { n: num(c.blocks) }) : '')),
  h('div', { className: 'balance', 'aria-hidden': 'true' }, mine), h('div', { className: 'chan-ends' }, h('span', {}, `${t('ln.mine')} ${sat(c.local)}`), h('span', {}, `${t('ln.theirs')} ${sat(c.remote)}`)))
}
function historyLine(e) {
  const text = e.kind === 'chain' ? t(e.text ? 'ln.h.' + e.text : e.amount < 0 ? 'ln.h.sent' : 'ln.h.got') : e.text || t(e.kind === 'pay' ? 'ln.h.pay' : 'ln.h.invoice')
  return h('li', {}, sign(e.kind === 'chain' ? 'bitcoin' : 'lightning'), h('div', {}, h('b', {}, text), h('small', {}, new Date(e.at * 1000).toLocaleString(lang, { dateStyle: 'medium', timeStyle: 'short' }), e.waiting && ' · ' + t('ln.h.waits'), e.fee > 0 && ` · ${t('ln.h.fee', { n: sat(e.fee) })}`)),
    h('span', { className: e.amount > 0 ? 'plus' : '' }, (e.amount > 0 ? '+' : e.amount < 0 ? '−' : '') + sat(Math.abs(e.amount))))
}

function walletGroups() {
  const l = LND, modes = [['receive', 'down', 'ln.receive', receiveForm], ['send', 'up', 'ln.send', sendForm], ['open', 'plus', 'ln.open', openForm]], now = modes.find(m => m[0] === lndForm?.mode)
  return [
    h('div', { className: 'purses' },
      h('section', {}, h('h2', {}, sign('lightning'), 'Lightning'), h('strong', {}, num(l.local), h('i', {}, 'sat')), h('small', {}, t('ln.can.receive', { n: sat(l.remote) })), l.idle > 0 && h('small', {}, t('ln.idle', { n: sat(l.idle) }))),
      h('section', {}, h('h2', {}, sign('bitcoin'), t('ln.onchain')), h('strong', {}, num(l.chain), h('i', {}, 'sat')), l.unconfirmed !== 0 && h('small', {}, t('ln.unconfirmed', { n: sat(l.unconfirmed) })), l.pending > 0 && h('small', {}, t('ln.pending', { n: sat(l.pending) })),
        l.reserved > 0 && h('small', {}, t('ln.reserved', { n: sat(l.reserved) })))),
    h('div', { className: 'row moves' }, modes.map(([id, icon, text]) => h('button', { type: 'button', className: now?.[0] === id ? '' : 'quiet', 'aria-expanded': String(now?.[0] === id), onclick: () => form(now?.[0] === id ? null : id) }, sign(icon), t(text)))),
    now && h('section', { className: 'making lnform' }, h('h3', {}, t(now[2])), ...now[3](), h('button', { type: 'button', className: 'quiet', onclick: () => form(null) }, t('cancel'))),
    group(`${t('ln.channels')} ${l.channels.length || ''}`, l.channels.length ? h('ul', { className: 'channels' }, l.channels.map(channelLine)) : h('p', {}, t('ln.nochannels'))),
    l.history.length > 0 && group(t('ln.history'), h('ul', { className: 'moved' }, l.history.map(historyLine)))]
}

function lightningWindow() {
  const l = S.lightning
  if (S.setup.chain === 'witness') return h('p', { className: 'lead' }, t('app.blocked.witness'))
  if (l.state === 'no-wallet') return [h('p', { className: 'lead' }, t('ln.wallet.text')), btn(t('seed.create'), createWallet)]
  if (lnThere() && !LND) updateLightning('loud').then(renderDesk).catch(() => {})
  return [
    ...lnThere() ? LND ? walletGroups() : [h('p', {}, t('res.wait'))] : [],
    group(t('ln.node'), facts([
      [t('status'), lamp(l.state === 'ready' && l.synced || l.state === 'standby' ? 'ok' : 'wait', lightningText(l))],
      l.state === 'ready' && [t('peers'), num(l.peers)],
      LND?.alias && [t('ln.alias'), LND.alias],
    ]), LND?.pubkey && copyRow(t('ln.uri'), LND.uris?.[0] || LND.pubkey)),
    logBox('lnd', '/logs/lnd?lines=200'),
  ]
}
// Looks in while somebody waits for an invoice, and for new blocks.
setInterval(async () => {
  if (document.hidden || current !== 'desk' || $('dialog').open) return
  const at = route()[0], f = lndForm
  if (at === 'bitcoin') await updateChain()
  else if (at !== 'lightning') { if (f) lndForm = null; return } else {
    if (f?.hash && !f.paid && (await lnCall('paid', { hash: f.hash }).catch(() => ({}))).paid && lndForm === f) { f.paid = true; await updateLightning(true) }
    await updateLightning()
    if (typing()) return
  }
  renderDesk()
}, 2500)
