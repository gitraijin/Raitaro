'use strict'
// The desktop: a rail at the left edge, everything else grows out of it. The
// home screen shows the state and the apps; a window slides out of the rail.
// Places are in the address ("#/store", "#/app/btcpay"), so Back works.

let S, APPS = [], lastActive, struck = false, switching = ''
const logs = {} // place -> log text the user opened

function h(tag, props, ...kids) {
  const e = document.createElement(tag)
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v)
    else if (k in e && k !== 'list') e[k] = v
    else e.setAttribute(k, v === true ? '' : v)
  }
  e.append(...kids.flat().filter(k => k != null && k !== false))
  return e
}
const sign = name => svg('svg', { class: 'sign-' + name, 'aria-hidden': 'true' }, svg('use', { href: '#i-' + name }))
const num = n => Number(n).toLocaleString(lang)
const bytes = n => n >= 1e12 ? num((n / 1e12).toFixed(1)) + ' TB' : num(Math.round(n / 1e9)) + ' GB'
const btn = (label, f, cls) => h('button', { type: 'button', className: cls || '', onclick: e => act(e.currentTarget, f) }, label)
const go = place => { location.hash = '#/' + place }
const route = () => location.hash.startsWith('#/') ? location.hash.slice(2).split('/') : ['']

// put replaces the content of a place only when what it shows has changed, so
// a poll does not take the focus, a selection or a half-typed line away.
const shown = new WeakMap()
function put(host, state, make) {
  const key = lang + JSON.stringify(state)
  if (shown.get(host) === key) return
  shown.set(host, key)
  const typed = [...host.querySelectorAll('input[name]:not([type=radio], [type=checkbox])')].map(i => [i.name, i.value])
  host.replaceChildren(...[make()].flat().filter(Boolean))
  for (const [name, value] of typed) {
    const i = host.querySelector(`input[name="${name}"]`)
    if (i) i.value = value
  }
}

// --- state in, picture out ---------------------------------------------------
async function updateDesk(s) {
  S = s
  if (s.cluster?.active) {
    struck = !!lastActive && lastActive !== s.cluster.active
    lastActive = s.cluster.active
  }
  freshPage()
  await updateResources()
  await Promise.all([updateLayout(), updateNotices(), updateUpdates()])
  await updateApps()
}
let appTimer
async function updateApps() {
  clearTimeout(appTimer)
  const before = new Map(APPS.map(a => [a.id, a]))
  APPS = await call('GET', '/apps')
  for (const a of APPS) a.fresh = !!before.get(a.id)?.job && !a.job && a.running
  renderDesk()
  // While something loads, look more often than the poll does.
  if (APPS.some(busy)) appTimer = setTimeout(() => { if (current === 'desk') updateApps().catch(e => say(e.message)) }, 700)
}
const busy = a => !!a.job && !a.job.error

function renderDesk() {
  if (!S) return
  if (drag?.on) return // not under the hand that moves something
  renderDock()
  renderHome()
  renderWindow()
  paintResources()
  paintProgress()
  renderBell()
}
function closeDesk() {
  endDrag()
  closeBell()
  $('window').hidden = true
  closeMenu()
  if ($('dialog').open) $('dialog').close()
}
window.addEventListener('hashchange', () => { if (current === 'desk') { closeMenu(); renderDesk(); if (route()[0] === 'resources') updateResources().then(renderDesk); if (route()[0] === 'backup') updateBackup().then(renderDesk).catch(() => {}); if (route()[0] === 'storage') updateStorage().then(renderDesk).catch(() => {}); if (!$('window').hidden) $('window').focus() } })
window.addEventListener('keydown', e => {
  if (e.key !== 'Escape' || current !== 'desk' || $('dialog').open) return
  if (!$('menu').hidden) closeMenu()
  else if (!$('window').hidden) go('')
})

// --- progress: one ring everywhere, painted without rebuilding anything ------
function ring(id) {
  return svg('svg', { class: 'ring', viewBox: '0 0 40 40', 'data-job': id, 'aria-hidden': 'true' },
    svg('circle', { class: 'track', cx: 20, cy: 20, r: 16 }),
    svg('circle', { class: 'bar', cx: 20, cy: 20, r: 16, pathLength: 100, 'stroke-dasharray': '0 100' }))
}
function paintProgress() {
  for (const e of document.querySelectorAll('[data-job]')) {
    const job = APPS.find(a => a.id === e.dataset.job)?.job
    if (!job) continue
    const open = job.progress < 0, p = open ? 28 : Math.max(2, job.progress * 100)
    if (e.classList.contains('ring')) {
      e.classList.toggle('open', open)
      e.querySelector('.bar').setAttribute('stroke-dasharray', `${p} 100`)
    } else if (e.tagName === 'PROGRESS') {
      if (open) e.removeAttribute('value')
      else e.value = job.progress
    } else e.textContent = phase(job)
  }
}
const phase = job => t('app.phase.' + job.phase) + (job.progress >= 0 ? ` ${Math.round(job.progress * 100)} %` : '')

function tile(a) {
  const face = h('span', { className: 'tile' }, h('img', { src: a.icon || (a.added ? `/api/v1/apps/${a.id}/icon` : `icons/${a.id}.svg`), alt: '', draggable: false,
    // an app without a drawing of ours gets its first letters
    onerror: e => e.target.replaceWith(h('b', {}, a.name.slice(0, 2))) }))
  return face
}

// --- home -----------------------------------------------------------------------
function greeting() {
  const now = new Date().getHours()
  return t('greet.' + (now < 5 ? 'evening' : now < 11 ? 'morning' : now < 18 ? 'day' : 'evening'))
}
function lightningText(l) {
  if (l.state === 'ready') return l.synced ? t('ln.ready') : t('ln.chain')
  if (l.state === 'chain') return t('ln.chain')
  if (l.state === 'standby') return S.cluster?.active ? t('ln.standby', { name: S.cluster.active }) : t('ln.off')
  return t(l.state === 'no-wallet' ? 'ln.no-wallet' : 'ln.starting')
}
function troubles() {
  const list = S.problems.map(p => t(p))
  const c = S.cluster
  if (c && !c.majority) list.push(t('cl.lead.majority'))
  else if (c && !c.active) list.push(t('cl.lead.none'))
  return list
}
function renderHome() {
  const b = S.bitcoin, witness = S.setup.chain === 'witness'
  $('greet').textContent = greeting()
  const name = S.setup.name
  $('summary').textContent = t(troubles().length ? 'home.attention' : witness ? 'home.ok' : !b.ready ? 'home.starting' : b.syncing ? 'home.syncing' : 'home.ok', { name })
  const news = UPD?.rolling ? t('upd.runs', { v: UPD.rolling }) : updateReady() ? t('upd.there', { v: UPD.latest }) : ''
  put($('alerts'), [troubles(), news], () => [...troubles().map(text => h('li', {}, sign('warn'), text)), news && h('li', { className: 'news' }, sign('up'), h('a', { href: '#/update' }, news))])

  renderWidgets()

  // The app grid, as on a phone: an app that is being installed stands here
  // already, dimmed, with the ring on it.
  const mine = myApps(), [at, end] = spots(mine, columns())
  put($('icons'), [end, mine.map(a => [a.id, at[a.id], a.running, a.job?.action, a.job?.error, a.open, a.host, a.failing, a.fresh])], () => [
    ...[...mine].sort((a, b) => at[a.id][1] - at[b.id][1] || at[a.id][0] - at[b.id][0]).map(a => settle(appIcon(a), at[a.id])),
    settle(h('a', { className: 'icon add', href: '#/store' }, h('span', { className: 'tile' }, sign('plus')), h('span', { className: 'label' }, t('nav.store'))), end),
  ])
}
// A tap opens the page of the app, or what there is to know about it.
function appLink(a, e) {
  const page = a.open && a.running && !busy(a)
  e.href = page ? openURL(a) : '#/app/' + a.id
  if (page) Object.assign(e, { target: '_blank', rel: 'noopener' })
  return e
}
function appIcon(a) {
  const e = appLink(a, h('a', { className: 'icon', 'data-drag': 'icon:' + a.id }, tile(a),
    h('span', { className: 'label', 'data-job': busy(a) ? a.id : null }, a.name)))
  if (busy(a)) { e.classList.add('busy'); e.firstChild.append(ring(a.id)) }
  else if (!a.running) { e.classList.add('stopped'); e.title = t('app.stopped') }
  if (a.job?.error || a.failing) { e.classList.add('failed'); e.firstChild.append(sign('warn')) }
  if (a.fresh) e.classList.add('fresh')
  onHold(e, (x, y) => appMenu(a, x, y))
  return e
}
// {host}: the name this browser reaches the node by.
// a.host: in a cluster the app may run on another machine.
const openURL = a => {
  const host = a.host || location.hostname
  return a.open.replace('{host}', host.includes(':') ? `[${host}]` : host)
}

// Right click, or a long press: the menu of an app.
function onHold(e, f) {
  let timer, held = false
  e.addEventListener('contextmenu', ev => { ev.preventDefault(); if (!held) f(ev.clientX, ev.clientY) })
  e.addEventListener('touchstart', ev => {
    held = false
    const p = ev.touches[0]
    timer = setTimeout(() => { held = true; f(p.clientX, p.clientY) }, 500)
  }, { passive: true })
  for (const end of ['touchend', 'touchmove', 'touchcancel']) e.addEventListener(end, () => clearTimeout(timer), { passive: true })
  e.addEventListener('click', ev => { if (held) { ev.preventDefault(); ev.stopPropagation(); held = false } })
}
const menuItem = (label, f, cls) => h('button', { type: 'button', role: 'menuitem', className: cls || '', onclick: () => { closeMenu(); f() } }, label)
function openMenu(x, y, items) {
  const m = $('menu')
  m.replaceChildren(...items.filter(Boolean))
  m.hidden = false
  m.style.left = Math.min(x, innerWidth - m.offsetWidth - 8) + 'px'
  m.style.top = Math.min(y, innerHeight - m.offsetHeight - 8) + 'px'
  m.firstChild.focus()
}
function appMenu(a, x, y) {
  const run = action => appAction(a, action).catch(e => say(e.message))
  openMenu(x, y, [
    a.open && a.running && !busy(a) && menuItem(t('app.open'), () => window.open(openURL(a), '_blank', 'noopener')),
    menuItem(t('app.settings'), () => go('app/' + a.id)),
    ...pinItems(pinOf(a.id)),
    !busy(a) && a.running && menuItem(t('app.restart'), () => run('restart')),
    !busy(a) && menuItem(t(a.running ? 'app.stop' : 'app.start'), () => run(a.running ? 'stop' : 'start')),
    !busy(a) && menuItem(t('app.remove'), () => removeApp(a).catch(e => say(e.message)), 'danger'),
  ])
}
function closeMenu() { $('menu').hidden = true }
document.addEventListener('pointerdown', e => { if (!$('menu').contains(e.target)) closeMenu() })
$('menu').addEventListener('keydown', e => {
  const step = { ArrowDown: 1, ArrowUp: -1 }[e.key]
  if (!step) return
  e.preventDefault()
  const all = [...$('menu').children]
  all[(all.indexOf(document.activeElement) + step + all.length) % all.length].focus()
})

// --- windows -------------------------------------------------------------------
const WINDOWS = {
  store: () => [t('nav.store'), [APPS.map(appSig), stores], storeWindow],
  app: id => {
    const a = APPS.find(a => a.id === id)
    return a && [a.name, [appSig(a), logs['app/' + id]], () => appWindow(a), 'store']
  },
  cluster: () => [t('nav.cluster'), [S.cluster, switching, clusterWidth()], clusterWindow],
  bitcoin: () => ['Bitcoin', [S.bitcoin, S.setup, logs.bitcoind, CHAIN], bitcoinWindow],
  lightning: () => ['Lightning', [S.lightning, S.cluster?.active, logs[S.setup.lightning], LND, lndForm], lightningWindow],
  resources: () => [t('nav.resources'), RES.map(m => m.name), resourcesWindow],
  widgets: () => [t('widget.edit'), [chosenWidgets(), !!own()?.temperature], widgetsWindow],
  backup: () => [t('bak.title'), [BAK, adding, sshKey, newKey, history, STO?.length, APPS.length], backupWindow, 'settings'],
  storage: () => [t('sto.title'), [STO, making, wrote], storageWindow, 'settings'],
  update: () => [t('upd.title'), updateSig(), updateWindow, 'settings'],
  settings: () => [t('nav.settings'), [updateReady(), S.setup, S.version, Math.floor(S.uptime / 3600), S.addresses, S.services, theme(), look(), LAYOUT.dock, LAYOUT.icons.mode, signIn, scan, notify], settingsWindow],
}
const appSig = a => [a.id, a.version, a.installed, a.running, a.failing, a.blocked, a.open, a.host, a.asks, a.job?.action, a.job?.error,
  a.mode, a.migrate, a.gate, a.can_gate, signIn?.signers.length, a.ports, a.host_name, a.tls, a.login, picks[a.id], a.update, a.user, a.password, a.allow, a.devices, a.found, passwords[a.id], a.places?.map(p => ({ ...p, job: p.job?.error || !!p.job, copy: copyLook(p) }))]

function renderWindow() {
  const [name, ...rest] = route()
  const w = Object.hasOwn(WINDOWS, name) && WINDOWS[name](...rest)
  const was = $('window').hidden
  $('window').hidden = !w
  if (!w) for (const id of Object.keys(passwords)) delete passwords[id]
  document.body.classList.toggle('windowed', !!w)
  if (!w) return
  const [title, state, make, back] = w
  $('window-title').textContent = title
  $('window-back').hidden = !back
  if (back) $('window-back').href = '#/' + back
  $('window-back').setAttribute('aria-label', t('back'))
  $('window-close').setAttribute('aria-label', t('close'))
  const place = route().join('/')
  for (const id of Object.keys(passwords)) if (place !== 'app/' + id) delete passwords[id]
  if (was || $('window').dataset.place !== place) $('window-body').scrollTop = 0
  $('window').dataset.place = place
  put($('window-body'), [place, state], make)
  struck = false
}

const facts = rows => h('dl', {}, rows.filter(Boolean).flatMap(([k, v]) => [h('dt', {}, k), h('dd', {}, v)]))
const group = (title, ...kids) => h('section', { className: 'group' }, title && h('h2', {}, title), ...kids)
const lamp = (cls, text) => h('span', { className: 'lamp ' + cls }, text)
function logBox(place, path) {
  const load = async () => { logs[place] = (await call('GET', path)).text || t('log.empty'); renderDesk() }
  const box = logs[place] != null && h('pre', { tabIndex: 0 }, logs[place])
  if (box) requestAnimationFrame(() => { box.scrollTop = box.scrollHeight })
  return h('div', { className: 'log' }, btn(t(box ? 'log.reload' : 'log.show'), load, 'quiet'), box)
}
function copyRow(label, text) {
  return h('div', { className: 'command' }, h('span', {}, label), h('code', {}, text), btn(t('copy'), async () => {
    await navigator.clipboard.writeText(text)
    say(t('copied'))
  }, 'quiet'))
}

// ask shows a dialog and answers with what was typed (or true), or null.
// input: one field, or a list of them with a label each; then the answer is a list.
function ask(title, note, ok, input, danger) {
  const d = $('dialog')
  return new Promise(done => {
    let answer = null
    const many = Array.isArray(input), fields = many ? input.map(({ label, ...props }) => h('input', props)) : [], field = many ? h('div', {}, input.map((x, i) => h('label', { className: 'field' }, x.label, fields[i]))) : input && h('input', input)
    d.replaceChildren(h('form', { method: 'dialog', onsubmit: () => { answer = many ? fields.map(f => f.value.trim()) : field ? field.value.trim() : true } },
      h('h2', {}, title), h('p', {}, note), field,
      h('div', { className: 'row' }, h('button', { type: 'button', className: 'quiet', onclick: () => d.close() }, t('cancel')),
        h('button', { className: danger ? 'danger' : '' }, ok))))
    d.onclose = () => done(answer)
    d.showModal()
  })
}

// --- the app store ---------------------------------------------------------------
const SHELVES = [['pay', ['btcpay', 'nwc']], ['wallet', ['mempool', 'fulcrum', 'blindbit']], ['node', ['thunderhub', 'rtl', 'lndg', 'public-pool', 'monitoring', 'uptime-kuma', 'tailscale', 'backup-server']],
  ['home', ['immich', 'nextcloud', 'files', 'shares', 'syncthing', 'paperless', 'stirling-pdf', 'vaultwarden', 'home-assistant', 'pihole', 'actual', 'mealie', 'memos', 'trilium', 'karakeep', 'linkwarden', 'freshrss', 'firefly-iii', 'wallos', 'ghostfolio', 'homebox', 'vikunja', 'bookstack']],
  ['media', ['artcraft', 'jellyfin', 'audiobookshelf', 'navidrome', 'komga', 'buchlover', 'romm', 'transmission', 'metube', 'seerr', 'radarr', 'sonarr', 'prowlarr']],
  ['tools', ['n8n', 'grafana', 'kimai', 'openwerkstatt', 'excalidraw', 'convertx', 'searxng', 'forgejo', 'ntfy', 'changedetection', 'it-tools']], ['ai', ['ollama', 'opencode', 'hermes', 'openclaw']]]
const tagline = a => I18N.en['app.' + a.id] ? t('app.' + a.id) : a.description

async function appAction(a, action, more) {
  await call('POST', `/apps/${a.id}/${action}`, more || {})
  if (action === 'install' || action === 'place') delete picks[a.id]
  await updateApps()
}
// Another machine: the data comes along, unless the machine that has it is gone.
async function placeApp(a, where) {
  try { await appAction(a, 'place', where) } catch (e) {
    if (!e.message.startsWith("the app's data is on a machine")) throw e
    await placeFresh(a, where)
  }
}
async function placeFresh(a, where) {
  if (await ask(t('fresh.ask', { name: a.name }), t('fresh.note'), t('fresh.ok'), null, true)) await appAction(a, 'place', { ...where, fresh: true })
}
async function migrateApp(a) {
  if (await ask(t('migrate.ask'), t('migrate.note', { name: a.name }), t('migrate.ok'))) await appAction(a, 'migrate')
}
async function removeApp(a) {
  if (await ask(t('app.remove.ask', { name: a.name }), t('app.remove.note'), t('app.remove'), null, true)) await appAction(a, 'remove')
}
// The one button of an app, as on a phone: install, a ring, open.
function appButton(a) {
  if (busy(a)) return h('span', { className: 'loading' }, ring(a.id), h('span', { 'data-job': a.id, role: 'status' }))
  if (a.installed && !a.running) return btn(t('app.start'), () => appAction(a, 'start'), 'pill')
  if (a.installed && a.open) return h('a', { className: 'button pill', href: openURL(a), target: '_blank', rel: 'noopener' }, t('app.open'))
  if (a.installed) return a.failing ? lamp('bad', '') : lamp('ok', t('app.running'))
  // It needs an answer first: that is on the app's own page.
  if (a.asks.some(s => !s.optional && !s.set) && route()[0] === 'store') return h('a', { className: 'button pill', href: '#/app/' + a.id }, t('app.install'))
  return h('button', { type: 'button', className: 'pill', disabled: !!a.blocked, onclick: e => act(e.currentTarget, () => {
    const secrets = {}
    for (const i of $('window-body').querySelectorAll('.asks input')) if (i.value.trim()) secrets[i.name] = i.value.trim()
    return appAction(a, 'install', { secrets, ...chosen(a) })
  }) }, t('app.install'))
}
function storeWindow() {
  const placed = SHELVES.flatMap(s => s[1])
  const shelves = [...SHELVES, ['other', APPS.map(a => a.id).filter(id => !placed.includes(id))]]
  const old = APPS.filter(a => a.update && !busy(a))
  return [h('p', { className: 'lead' }, t('store.intro')), old.length > 0 && group(t('update.all.title'), facts(old.map(a => [a.name, `${a.version} → ${a.update}`])),
    h('p', { className: 'note' }, t('update.all.text')), btn(t('update.all'), async () => {
      const failed = []
      for (const a of old) await call('POST', `/apps/${a.id}/update`, {}).catch(e => failed.push(`${a.name}: ${t(e.message)}`))
      await updateApps()
      if (failed.length) throw new Error(failed.join('; '))
    }, 'pill')), ...shelves.map(([name, ids]) => {
    const apps = ids.map(id => APPS.find(a => a.id === id)).filter(Boolean)
    return apps.length > 0 && group(t('store.' + name), h('div', { className: 'shelf' }, apps.map(a =>
      h('article', { className: 'offer' + (a.blocked && !a.installed ? ' blocked' : '') }, tile(a),
        h('div', {}, h('h3', {}, h('a', { href: '#/app/' + a.id }, a.name)),
          h('p', {}, a.blocked && !a.installed ? t('app.blocked.' + a.blocked) : tagline(a))),
        appButton(a)))))
  }), storesGroup(), group(t('own.title'), h('p', {}, t('own.text')),
    copyRow(t('own.add'), `tar c my-app | ssh raitaro@${location.hostname} sudo raitaro app add -`))]
}

// --- where an app runs, in a cluster -----------------------------------------------
// picks holds what was ticked but not sent yet: 'follow' or the ids of machines.
const picks = {}
const needsLightning = a => a.needs.some(n => n === 'lnd' || n.startsWith('lnd:'))
function placed(a) {
  if (picks[a.id]) return picks[a.id]
  if (a.installed) return a.mode === 'follow' ? ['follow'] : a.places.filter(p => p.chosen).map(p => p.id)
  if (a.cluster === 'follow') return ['follow']
  const fits = a.places.filter(p => p.online && !p.blocked)
  const here = S.cluster.members.find(m => m.self)?.id
  return [(fits.find(p => p.id === here) || fits[0])?.id].filter(Boolean)
}
const chosen = a => !a.places ? {} : placed(a)[0] === 'follow' ? { mode: 'follow' } : { mode: 'on', on: placed(a) }
// copyLook: what there is to say about the copy on a machine where the app does
// not run. In steps, because the window is drawn anew with each.
function copyLook(p) {
  const c = p.copy
  if (!c) return ['wait', 'copy.first']
  if (c.progress >= 0) return ['wait', 'copy.now', Math.floor(c.progress * 20) * 5]
  if (c.error) return ['bad', 'copy.failed', c.error]
  if (!c.at) return ['wait', 'copy.first']
  const late = Math.floor((Date.now() / 1000 - c.at) / 600) // the next one is due after half an hour at most
  return late > 4 ? ['wait', 'copy.old', new Date(c.at * 1000).toLocaleString(lang, { dateStyle: 'short', timeStyle: 'short' })] : ['ok', 'place.ready']
}
function copyLamp(p) {
  const [cls, text, more] = copyLook(p)
  return lamp(cls, text === 'copy.now' ? `${t(text)} ${more} %` : t(text, { d: more }))
}
function placeLamp(a, p) {
  if (!p.online) return lamp('bad', t('cl.offline'))
  if (p.job?.error) return lamp('bad', t('app.failed'))
  if (p.job) return lamp('wait', t('app.phase.' + p.job.phase))
  if (p.failing) return lamp('bad', t('app.failing').split(/[.。]/)[0])
  if (p.running) return lamp('ok', t('app.running'))
  if (p.installed) return a.mode === 'follow' && a.running ? copyLamp(p) : lamp('off', t('app.stopped'))
  return p.blocked ? h('small', {}, t('app.blocked.' + p.blocked)) : ''
}
function placeGroup(a) {
  if (!a.places || a.blocked && !a.installed) return null
  const now = placed(a), many = a.cluster === 'each'
  const only = a.cluster === 'follow' && needsLightning(a) // nothing to choose
  const pick = (id, on) => {
    picks[a.id] = many ? [...now.filter(x => x !== id), ...(on ? [id] : [])].sort() : [id]
    renderDesk()
  }
  const box = (id, disabled) => !only && h('input', { type: many ? 'checkbox' : 'radio', name: 'place', value: id, checked: now.includes(id), disabled,
    onchange: e => pick(id, e.target.checked) })
  const same = a.installed && [...now].sort().join() === (a.mode === 'follow' ? 'follow' : a.places.filter(p => p.chosen).map(p => p.id).sort().join())
  return group(t('place.title'),
    a.cluster === 'follow' && h('label', { className: 'place' }, box('follow'), h('span', {}, h('b', {}, t('place.follow')), h('small', {}, t(a.safe ? 'place.follow.safe' : 'place.follow.text')))),
    !only && h('p', { className: 'note' }, t(many ? 'place.each' : 'place.one'), a.cluster === 'one' && needsLightning(a) ? ' ' + t('place.lightning') : ''),
    h('ul', { className: 'members places' }, a.places.map(p => h('li', {},
      h('label', { className: 'place' }, box(p.id, !p.online || !!p.blocked && !p.chosen), h('b', {}, p.machine)), h('span', {}, placeLamp(a, p))))),
    ...a.places.filter(p => p.job?.error).map(p => h('div', { className: 'failure' }, h('b', {}, p.machine), h('pre', {}, p.job.error),
      p.job.action === 'move' && btn(t('fresh.ok'), () => placeFresh(a, chosen(a)), 'quiet'))),
    ...a.places.filter(p => p.copy?.error && !p.running).map(p => h('div', { className: 'failure' }, h('b', {}, p.machine), h('pre', {}, p.copy.error))),
    a.installed && !same && !many && h('p', { className: 'note' }, t('place.along')),
    a.installed && !same && h('div', { className: 'row' }, h('button', { type: 'button', className: 'pill', disabled: !now.length,
      onclick: e => act(e.currentTarget, () => placeApp(a, chosen(a))) }, t('place.apply'))))
}

// reachGroup: whether the home network may open the app, too.
function reachGroup(a) {
  const open = a.ports.filter(p => p.access.length)
  if (!a.installed || !open.length) return null
  const lan = open.every(p => p.access.includes('lan'))
  const box = (value, on) => h('label', { className: 'place' }, h('input', { type: 'radio', name: 'reach', value, checked: on,
    onchange: e => act(e.target, () => appAction(a, 'reach', { reach: value })) }), h('span', {}, h('b', {}, t('reach.' + value))))
  return group(t('reach.title'), box('lan', lan), box('tailnet', !lan), h('p', { className: 'note' }, t('reach.note')))
}

// nameGroup: the name the app is reached by, and whether its certificate is real.
async function renameApp(a) {
  const host = await ask(t('name.title'), t('name.ask'), t('name.set'), { value: /[a-z]/.test(a.host_name) ? a.host_name : '', placeholder: a.id + '.example.com', autocapitalize: 'none', spellcheck: false, required: true })
  if (host) await appAction(a, 'name', { host })
}
function nameGroup(a) {
  if (!a.installed || !a.named) return null
  const c = a.tls
  const state = !c ? null : c.own ? lamp('wait', t('cert.own')) : !c.fits ? lamp('bad', t('cert.other'))
    : lamp(c.until * 1000 > Date.now() ? 'ok' : 'bad', t('cert.until', { d: new Date(c.until * 1000).toLocaleDateString(lang) }))
  return group(t('name.title'), h('p', {}, t(a.id === 'nwc' ? 'name.nwc' : 'name.text')),
    h('div', { className: 'command' }, h('code', {}, a.host_name || '-'), btn(t('name.set'), () => renameApp(a), 'quiet')),
    state && h('p', { className: 'note' }, state), !a.added ? c && (c.own || !c.fits) && h('p', { className: 'note' }, t('cert.how'))
      : /[a-z]/.test(a.host_name) && h('form', { className: 'row', onsubmit: e => {
        e.preventDefault()
        const [cert, key] = [...e.target.querySelectorAll('input')].map(i => i.files[0])
        act(e.submitter, async () => appAction(a, 'cert', { cert: await cert.text(), key: await key.text() }))
      } }, ['fullchain.pem', 'privkey.pem'].map(n => h('label', {}, n, h('input', { type: 'file', accept: '.pem,.crt,.key', required: true }))), h('button', { className: 'quiet' }, t('cert.set'))))
}
// deviceGroup: a graphics card and USB sticks for an app that can use them. In a
// cluster each machine passes on its own; one without runs on the processor.
const CARDS = ['nvidia', 'amd', 'intel']
function deviceGroup(a) {
  if (!a.needs.includes('gpu') && !a.needs.includes('serial')) return null
  const now = (a.devices || '').split(' ').filter(Boolean), found = a.places ? a.places.filter(p => p.online) : [{ found: a.found }]
  const choose = (e, words) => act(e.target, () => appAction(a, 'devices', { devices: words.join(' ') }))
  const lines = found.map(p => {
    const here = (p.found || []).filter(d => a.needs.includes(d.kind === 'serial' ? 'serial' : 'gpu'))
    return h('li', {}, h('div', {}, h('b', {}, p.machine || t('dev.here'))), h('span', {}, here.length ? here.map(d => t('dev.' + d.kind) + (d.ready ? '' : ' (' + t('dev.nodriver') + ')')).join(', ') : t('dev.none')))
  })
  const card = now.find(w => w !== 'serial') || ''
  return group(t('dev.title'), h('ul', { className: 'members' }, lines),
    a.needs.includes('gpu') && h('label', { className: 'pick' }, t('dev.card'), h('select', { onchange: e => choose(e, [e.target.value, now.includes('serial') && 'serial'].filter(Boolean)) },
      ['', 'any', ...CARDS].map(v => h('option', { value: v, selected: v === card }, t(v ? 'dev.' + v : 'dev.off'))))),
    a.needs.includes('serial') && h('label', { className: 'choice' }, h('input', { type: 'checkbox', checked: now.includes('serial'), onchange: e => choose(e, [card, e.target.checked && 'serial'].filter(Boolean)) }), h('span', {}, h('b', {}, t('dev.serial')))),
    h('p', { className: 'note' }, t('dev.note')))
}
// gateGroup: whether raitarod asks who is there before it lets anybody to the app.
const PHONES = ['immich', 'nextcloud', 'jellyfin', 'home-assistant', 'audiobookshelf', 'navidrome', 'ntfy', 'mealie', 'paperless', 'komga', 'linkwarden', 'vikunja', 'homebox', 'firefly-iii', 'kimai', 'radarr', 'sonarr'] // their own apps know no such door
function gateGroup(a) {
  if (!a.can_gate && !a.gate) return null
  const box = (value, on) => h('label', { className: 'place' }, h('input', { type: 'radio', name: 'gate', value, checked: on,
    onchange: e => act(e.target, async () => { try { await sure(() => appAction(a, 'gate', { gate: value })) } finally { shown.delete($('window-body')); renderDesk() } }) }),
  h('span', {}, h('b', {}, t('gate.' + value)), h('small', {}, t('gate.' + value + '.text'))))
  return group('Kinko Gate', h('p', {}, t('gate.text')), box('off', !a.gate), box('session', a.gate === 'session'), box('ask', a.gate === 'ask'),
    a.id === 'vaultwarden' && h('p', { className: 'note' }, t('gate.vault')), PHONES.includes(a.id) && h('p', { className: 'note' }, t('gate.phones')),
    signIn && !signIn.signers.length && h('p', { className: 'note' }, t('gate.pair') + ' ', h('a', { href: '#/settings' }, t('nav.settings'))))
}
// signGroup: how to sign in, for apps the node made a password for. It is
// fetched only when somebody wants to see it, and gone with the window.
const passwords = {}
function signGroup(a) {
  if (!a.user && !a.password) return null
  return group(t('sign.title'), a.user && copyRow(t('sign.user'), a.user), a.password && (passwords[a.id] ? copyRow(t('sign.password'), passwords[a.id])
    : h('div', { className: 'command' }, h('span', {}, t('sign.password')), h('code', {}, '••••••••'), btn(t('sign.show'), async () => {
      passwords[a.id] = (await call('GET', `/apps/${a.id}/password`)).text
      renderDesk()
    }, 'quiet'))))
}
// allowGroup: machines at home that an app with internet may reach, too.
function allowGroup(a) {
  if (!a.needs.includes('internet')) return null
  const field = h('input', { name: 'allow', value: (a.allow || []).join(' '), placeholder: '192.168.1.20:11434', 'aria-label': t('allow.title'), autocapitalize: 'none', autocomplete: 'off', spellcheck: false })
  return group(t('allow.title'), h('p', {}, t('allow.text')), h('form', { className: 'row', onsubmit: e => {
    e.preventDefault()
    act(e.submitter, () => appAction(a, 'allow', { allow: field.value.trim() }))
  } }, field, h('button', { className: 'quiet' }, t('allow.save'))))
}
// loginGroup: Tailscale waits until the user has let the machine in.
function loginGroup(a) {
  const all = a.places ? a.places.filter(p => p.login) : a.login ? [{ login: a.login }] : []
  return all.length > 0 && group(t('login.title'), h('p', {}, t('login.text')), h('div', { className: 'row' }, all.map(p =>
    h('a', { className: 'button pill', href: p.login, target: '_blank', rel: 'noopener noreferrer' }, p.machine ? `${t('login.open')}: ${p.machine}` : t('login.open')))))
}

// What to know before and after installing one of these.
const NOTES = [[['immich', 'jellyfin', 'audiobookshelf', 'navidrome', 'actual', 'n8n', 'memos', 'karakeep', 'romm', 'forgejo', 'trilium', 'radarr', 'sonarr', 'prowlarr', 'seerr', 'komga', 'homebox', 'wallos', 'firefly-iii', 'linkwarden', 'convertx', 'ghostfolio'], 'note.first'], [['pihole'], 'note.dns'], [['files', 'immich', 'jellyfin', 'artcraft', 'paperless', 'audiobookshelf', 'navidrome', 'romm', 'transmission', 'metube', 'syncthing', 'komga', 'buchlover', 'radarr', 'sonarr'], 'note.files'], [['ollama'], 'note.ollama']]

function appWindow(a) {
  // An app that asks for something has its button below the questions.
  const asking = !a.installed && !a.blocked && !busy(a) && a.asks.length > 0
  const parts = [h('header', { className: 'app-head' }, tile(a), h('div', {}, h('p', { className: 'lead' }, tagline(a)), !asking && appButton(a)))]
  if (busy(a)) parts.push(h('progress', { 'data-job': a.id, max: 1 }))
  if (a.failing) parts.push(h('p', { className: 'failure' }, t('app.failing')))
  if (a.job?.error && !a.places?.some(p => p.job?.error)) parts.push(h('div', { className: 'failure' }, h('b', {}, t('app.failed')), h('pre', {}, a.job.error)))
  if (!a.installed && !busy(a)) {
    if (a.blocked) parts.push(h('p', { className: 'note' }, t('app.blocked.' + a.blocked)))
    else if (asking) {
      parts.push(h('div', { className: 'group asks' }, a.asks.map(s => h('label', {}, t('ask.' + s.name), s.optional && h('i', {}, t('ask.optional')),
        h('input', { name: s.name, type: s.name.endsWith('url') ? 'url' : 'password', autocomplete: 'off', spellcheck: false }),
        s.set && h('small', {}, t('ask.set')))), appButton(a)))
    }
  }
  for (const [ids, text] of NOTES) if (ids.includes(a.id)) parts.push(h('p', { className: 'note' }, t(text, { address: (a.host || S.addresses[0] || '').replace(/\/.*/, '') })))
  // Before the button of an app with questions, else below the head.
  const place = placeGroup(a)
  if (place) asking ? parts.splice(1, 0, place) : parts.push(place)
  if (a.migrate && !busy(a)) parts.push(group(t('migrate.title'), h('p', {}, t(a.places ? 'migrate.cluster' : 'migrate.single')), btn(t('migrate.ok'), () => migrateApp(a), 'pill')))
  if (a.installed && !busy(a)) {
    if (a.update) parts.push(group(t('update.title'), h('p', {}, t('update.text', { v: a.update, old: a.version })), btn(t('update.ok'), () => appAction(a, 'update'), 'pill')))
    parts.push(loginGroup(a), signGroup(a), nameGroup(a))
    const reach = reachGroup(a)
    if (reach) parts.push(reach)
    parts.push(gateGroup(a), allowGroup(a), deviceGroup(a))
    if (!a.open) parts.push(h('p', { className: 'note' }, t('app.noweb')))
    parts.push(h('div', { className: 'row' },
      a.running && btn(t('app.restart'), () => appAction(a, 'restart'), 'quiet'),
      a.running && btn(t('app.stop'), () => appAction(a, 'stop'), 'quiet'),
      btn(t('app.remove'), () => removeApp(a), 'quiet danger')))
  }
  if (a.added) {
    parts.push(group(t('grants'), h('ul', { className: 'grants' }, (a.needs.length ? a.needs : ['none']).map(n => h('li', {}, t('grant.' + n)))),
      h('p', { className: 'note' }, a.store ? t('app.store', { x: a.store_name }) : t(a.shipped ? 'app.shipped' : 'app.added'))))
  }
  parts.push(group('', h('p', {}, a.description), facts([
    a.installed && [t('status'), lamp(a.failing ? 'bad' : a.running ? 'ok' : 'off', t(a.running ? 'app.running' : 'app.stopped'))],
    a.author && [t('app.author'), a.author],
    [t('app.version'), a.version],
    [t('app.ports'), a.ports.length ? a.ports.map(p => h('div', {}, `${p.port} `, h('small', {}, p.access.map(z => t('zone.' + z)).join(', ')))) : t('app.ports.none')],
  ])))
  if (a.installed && !busy(a)) parts.push(logBox('app/' + a.id, `/apps/${a.id}/logs`))
  return parts
}

// --- the cluster -------------------------------------------------------------------
const clusterWidth = () => Math.min(1000, Math.round($('window-body').clientWidth || innerWidth) - (innerWidth < 760 ? 32 : 80))
window.addEventListener('resize', () => { if (current === 'desk' && route()[0] === 'cluster') renderDesk() })

function clusterWindow() {
  const c = S.cluster
  const console_ = cmds => group(t('cl.console'), h('p', {}, t('cl.console.why')), ...cmds.map(([k, cmd]) => copyRow(t('cl.cmd.' + k), cmd)))
  if (!c) {
    return [h('h2', { className: 'headline' }, t('cl.single.title')), h('p', { className: 'lead' }, t('cl.single.text')),
      console_([['init', 'raitaro cluster init'], ['invite', 'raitaro cluster invite'], ['join', 'raitaro cluster join CODE --chain prune --name NAME']])]
  }
  const next = c.members.find(m => m.in_sync && !m.active)
  const lead = !c.majority ? t('cl.lead.majority') : !c.active ? t('cl.lead.none')
    : next ? t('cl.lead.ok', { name: c.active, next: next.name }) : t('cl.lead.alone', { name: c.active })
  const known = ['no majority', 'no machine'] // said by the line above
  return [
    h('p', { className: 'lead' + (c.majority && next ? '' : ' alarm') }, switching ? `${t('cl.switching')}: ${switching}` : lead),
    ...(c.warnings || []).filter(w => !known.some(k => w.startsWith(k))).map(w => h('p', { className: 'note' }, t(w))),
    h('figure', {}, clusterPicture(c, clusterWidth(), struck), h('figcaption', {}, ['pay', 'copy', 'vote'].map(k =>
      h('span', {}, svg('svg', { class: 'cluster-picture', width: 34, height: 8, 'aria-hidden': 'true' }, svg('g', { class: 'flow ' + k }, svg('path', { d: 'M2 4H32' }))), t('cl.flow.' + k))))),
    group(t('cl.machines'), h('ul', { className: 'members' }, c.members.map(m => {
      const state = memberState(m, c)
      return h('li', {}, h('div', {}, h('b', {}, m.name), h('small', {}, t('cl.role.' + m.role) + (m.self ? ' · ' + t('cl.this') : ''))),
        lamp({ active: 'on', standby: 'ok', votes: 'ok', copies: 'ok', catching: 'wait', waiting: 'wait', offline: 'bad' }[state], t('cl.' + state)),
        m.in_sync && !m.active && S.setup.chain !== 'witness' && btn(t('cl.switch'), () => switchTo(m), 'quiet'))
    }))),
    group(t('cl.vip'), h('p', {}, t('cl.vip.text')), h('div', { className: 'command' }, h('code', {}, c.vip || t('cl.vip.none')),
      btn(t('cl.vip.set'), setVip, 'quiet'))),
    console_([['invite', 'raitaro cluster invite'], ['join', 'raitaro cluster join CODE --chain prune --name NAME'], ['remove', 'raitaro cluster remove NAME']]),
  ]
}
async function switchTo(m) {
  if (!await ask(t('cl.switch.ask', { name: m.name }), t('cl.switch.note'), t('cl.switch'))) return
  switching = m.name
  renderDesk()
  try { await call('POST', '/cluster/switchover', { name: m.name }) } finally { switching = '' }
  await refresh()
}
async function setVip() {
  const address = await ask(t('cl.vip'), t('cl.vip.hint'), t('cl.vip.set'), { name: 'vip', value: S.cluster.vip || '', inputMode: 'decimal', placeholder: '192.168.1.200', pattern: '(\\d{1,3}\\.){3}\\d{1,3}' })
  if (address === null) return
  await call('POST', '/cluster/vip', { address: address || 'none' })
  await refresh()
}

// --- settings ---------------------------------------------------

// A theme is the picture behind everything and the colours that go with it.
// Eight pictures have colours of their own, the others borrow them.
const WALLS = { storm: 'storm', torii: 'dawn', neon: 'storm', aurora: 'forest', koi: 'umi', galaxy: 'ink', lanterns: 'dawn', bamboo: 'forest', momiji: 'dawn',
  dawn: 'dawn', forest: 'forest', umi: 'umi', seigaiha: 'umi', ink: 'ink', washi: 'washi', dunes: 'washi', sakura: 'sakura', winter: 'winter' }
function theme() {
  const w = localStorage.getItem('raitaro-wall')
  return Object.hasOwn(WALLS, w) ? w : 'storm'
}
function dress() {
  localStorage.setItem('raitaro-colours', document.body.dataset.theme = WALLS[theme()]) // for the terminal
  document.body.style.backgroundImage = `url(wall/${theme()}.svg)`
}
dress()
const SIZES = { small: '14.5px', normal: '16px', large: '18px', huge: '21px' }
function look() { // the size of the text and the contrast, of this browser only
  const size = localStorage.getItem('raitaro-size'), strong = localStorage.getItem('raitaro-contrast') === 'strong'
  document.documentElement.style.fontSize = document.body.style.fontSize = SIZES[size] || ''
  document.body.classList.toggle('strong', strong)
  return [SIZES[size] ? size : 'normal', strong]
}
look()
function settingsWindow() {
  const s = S.setup
  const pick = h('select', { 'aria-label': t('set.lang'), onchange: e => setLang(e.target.value) },
    Object.entries(LANG_NAMES).map(([v, n]) => h('option', { value: v, selected: v === lang }, n)))
  return [
    group(t('set.look'), h('div', { className: 'walls', role: 'group', 'aria-label': t('set.theme') }, Object.keys(WALLS).map(w =>
      h('button', { type: 'button', 'aria-pressed': String(w === theme()), onclick: () => {
        localStorage.setItem('raitaro-wall', w)
        dress()
        renderDesk()
      } }, h('img', { src: `wall/${w}.svg`, alt: '', loading: 'lazy' }), t('set.theme.' + w)))),
    h('label', { className: 'line' }, t('set.lang'), pick),
    h('label', { className: 'line' }, t('set.size'), h('select', { onchange: e => { localStorage.setItem('raitaro-size', e.target.value); look(); renderDesk() } },
      Object.keys(SIZES).map(k => h('option', { value: k, selected: k === look()[0] }, t('set.size.' + k))))),
    h('label', { className: 'line' }, t('set.contrast'), h('input', { type: 'checkbox', checked: look()[1], onchange: e => { localStorage.setItem('raitaro-contrast', e.target.checked ? 'strong' : ''); look(); renderDesk() } }))),
    ...layoutGroups(),
    group(t('set.node'), facts([
      [t('set.name'), s.name], [t('app.version'), S.version], [t('network'), s.network],
      s.bitcoin && [t('set.choices'), [s.bitcoin, s.lightning, s.electrum].join(', ')],
      [t('set.uptime'), t('set.days', { d: Math.floor(S.uptime / 86400), h: Math.floor(S.uptime / 3600) % 24 })],
      S.disk_total && [t('disk'), `${t('disk.free', { n: bytes(S.disk_free) })} ${t('disk.of', { n: bytes(S.disk_total) })}`],
      [t('set.addresses'), [...S.addresses.map(a => h('div', {}, h('code', {}, a))), S.tailnet_name && h('div', {}, h('a', { href: 'https://' + S.tailnet_name }, S.tailnet_name))].filter(Boolean)],
      [t('set.fingerprint'), h('code', {}, S.fingerprint)],
    ])),
    group(t('upd.title'), h('p', {}, updateReady() ? t('upd.there', { v: UPD.latest }) : t('upd.link.text')), h('a', { className: updateReady() ? 'button' : 'button quiet', href: '#/update' }, t('app.open'))),
    group(t('sto.title'), h('p', {}, t('sto.link.text')), h('a', { className: 'button quiet', href: '#/storage' }, t('app.open'))),
    notifyGroup(),
    group(t('bak.title'), h('p', {}, t('bak.link.text')), h('a', { className: 'button quiet', href: '#/backup' }, t('app.open'))),
    ...signInGroups(),
    S.services.length > 0 && group(t('set.services'), facts(S.services.map(v =>
      [v.name, lamp({ active: 'ok', failed: 'bad', activating: 'wait' }[v.state] || 'off', v.state)]))),
    group(t('power.title'), h('div', { className: 'row' }, btn(t('power.reboot'), () => power('reboot'), 'quiet'), btn(t('power.poweroff'), () => power('poweroff'), 'danger'))),
  ]
}
