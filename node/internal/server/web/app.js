'use strict'
const $ = id => document.getElementById(id)
const sections = ['pair', 'setup', 'recovery', 'seed'] // the way in; then 'desk' (desk.js)
let current, timer

// --- i18n: the installation frontend in every language raijinhub.com offers.
// The choice is remembered; the browser language is only the default (lang.js).
const langSel = $('lang')
let lang = detectLang()
function t(key, vars) {
  const text = (I18N[lang] && I18N[lang][key]) || I18N.en[key] || key
  return vars ? text.replace(/\{(\w+)\}/g, (m, k) => vars[k] ?? m) : text
}
function applyLang() {
  document.documentElement.lang = lang
  for (const el of document.querySelectorAll('[data-i18n]')) el.textContent = t(el.getAttribute('data-i18n'))
  langSel.value = lang
}
for (const code of Object.keys(LANG_NAMES)) {
  const o = document.createElement('option')
  o.value = code
  o.textContent = LANG_NAMES[code]
  langSel.append(o)
}
let nextLang
async function setLang(code) {
  nextLang = code
  const ok = await loadLang(code).then(() => true, () => false)
  if (nextLang !== code) return // another choice since
  if (ok) localStorage.setItem('raitaro-lang', lang = code)
  else say(t('err.offline'))
  applyLang()
  if (current === 'desk') renderDesk()
}
langSel.addEventListener('change', () => setLang(langSel.value))
applyLang()

function show(name) {
  current = name
  for (const s of sections) $(s).hidden = s !== name
  $('gate').hidden = name === 'desk'
  $('rail').hidden = $('desk').hidden = name !== 'desk'
  if (name !== 'desk') closeDesk()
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
    res = await fetch('/api/v1' + path, {
      method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body && JSON.stringify(body),
    })
  } catch {
    throw new Error(t('err.offline'))
  }
  const data = await res.json()
  if (res.status === 401) { show('pair'); throw new Error(t('err.unpaired')) }
  if (!res.ok) throw new Error(data.error)
  return data
}
// Runs an action of a button: one at a time, errors are shown.
async function act(button, f) {
  button.disabled = true
  say()
  try { await f() } catch (e) { say(t(e.message)) } finally { button.disabled = false }
}
function onSubmit(section, f) {
  const form = $(section).querySelector('form')
  form.addEventListener('submit', e => {
    e.preventDefault()
    act(form.querySelector('button'), () => f(new FormData(form), form))
  })
}

async function pair(code) {
  await call('POST', '/pair', { code })
  await refresh()
}
onSubmit('pair', d => pair(d.get('code')))

$('setup').addEventListener('change', () => {
  const val = n => $('setup').querySelector(`[name=${n}]:checked`).value
  const prune = val('chain') === 'prune'
  $('gb').hidden = !prune
  // A prune node keeps only recent blocks; every Electrum server of its own
  // needs all of them. The choices that do not fit step aside.
  for (const name of ['fulcrum', 'electrs', 'electrumx']) {
    $('setup').querySelector(`[name=electrum][value=${name}]`).disabled = prune
  }
  if (prune && ['fulcrum', 'electrs', 'electrumx'].includes(val('electrum'))) {
    $('setup').querySelector('[name=electrum][value=none]').checked = true
  }
  // The encryption fields appear with the mode that needs them.
  const enc = val('encrypt')
  $('encrypt-pass-wrap').hidden = enc !== 'passphrase'
  $('encrypt-pin-wrap').hidden = enc !== 'tpm-pin'
  // Mainnet asks for the explicit confirmation.
  $('mainnet-wrap').hidden = val('network') !== 'mainnet'
})
onSubmit('setup', async d => {
  const prune = d.get('chain') === 'prune'
  const network = $('setup').querySelector('[name=network]:checked').value
  const body = {
    name: d.get('name'), network, chain: d.get('chain'), prune_gb: prune ? Number(d.get('prune_gb')) : 0,
    bitcoin: d.get('bitcoin'), lightning: d.get('lightning'), electrum: d.get('electrum'),
    encrypt: d.get('encrypt') || 'off', no_count: !d.has('count'),
  }
  if (network === 'mainnet') body.accept_test_build = d.has('accept_test_build')
  if (body.encrypt === 'passphrase') body.encrypt_pass = d.get('encrypt_pass')
  if (body.encrypt === 'tpm-pin') body.encrypt_pin = d.get('encrypt_pin')
  const reply = await call('POST', '/setup', body)
  if (reply.recovery_key) {
    $('recovery-key').textContent = reply.recovery_key
    show('recovery')
    return
  }
  await refresh()
})
$('recovery-done').addEventListener('click', e => act(e.target, async () => {
  $('recovery-key').textContent = ''
  current = ''
  await refresh()
}))

// The texts speak of the 24 words of lnd; Core Lightning has twelve.
const wordCount = (text, n) => n === 24 ? text : text.replace('24 слова', n + (lang === 'uk' ? ' слів' : ' слов')).replace('24 słowa', n + ' słów').replace('24', n)

async function createWallet() {
  const seed = await call('POST', '/wallet/seed')
  document.querySelector('[data-i18n="seed.title"]').textContent = wordCount(t('seed.title'), seed.words.length)
  $('words').replaceChildren(...seed.words.map(w => Object.assign(document.createElement('li'), { textContent: w })))
  $('ask').replaceChildren(...seed.ask.map(n => {
    const label = document.createElement('label')
    const input = Object.assign(document.createElement('input'), { name: 'word', required: true, autocomplete: 'off', spellcheck: false })
    input.setAttribute('autocapitalize', 'none')
    label.append(t('word', { n }), input)
    return label
  }))
  show('seed')
}
onSubmit('seed', async d => {
  await call('POST', '/wallet/confirm', { words: d.getAll('word') })
  $('words').replaceChildren()
  $('ask').replaceChildren()
  current = ''
  await refresh()
})

// The words and the recovery key are shown only once: the poll must not take
// them off the screen.
const shownOnce = () => current === 'seed' || current === 'recovery'

async function refresh() {
  clearTimeout(timer)
  try {
    const hello = await call('GET', '/hello')
    if (!hello.paired) { show('pair'); showWays(hello) }
    else if (!hello.configured) show('setup')
    else if (!shownOnce()) {
      const s = await call('GET', '/status')
      if (!shownOnce()) { show('desk'); await updateDesk(s) }
    }
  } finally {
    timer = setTimeout(() => refresh().catch(e => {
      if (UPD?.rolling && current === 'desk') { away = true; renderDesk() } else say(e.message)
    }), 5000)
  }
}

// From the QR code: https://node/#CODE. Take the code out of the address bar.
// "#/..." is a place on the desktop.
window.addEventListener('DOMContentLoaded', () => {
  const code = location.hash.startsWith('#/') ? '' : location.hash.slice(1)
  if (code) history.replaceState(null, '', '/')
  ;(code ? pair(code).catch(async e => { await refresh(); if (current === 'pair') say(e.message) }) : refresh())
    .catch(e => say(e.message))
})
