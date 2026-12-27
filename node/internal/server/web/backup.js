'use strict'
// Backups: where they go, how the last ones went, and getting something back.

let BAK = null, adding = '', draft = {}, sshKey = '', newKey = '', history = null // what the page shows besides GET /backup
async function updateBackup() {
  if (route()[0] === 'backup') BAK = await call('GET', '/backup')
}
async function backupAction(action, body = {}) {
  const x = await sure(() => call('POST', '/backup/' + action, body))
  if (x) { await updateBackup(); renderDesk() }
  return x
}
const when = at => at ? new Date(at * 1000).toLocaleString(lang, { dateStyle: 'medium', timeStyle: 'short' }) : t('bak.never')
const setName = id => ({ node: t('bak.set.node'), channels: t('bak.set.channels'), _files: t('bak.set.files') })[id] || APPS.find(a => a.id === id)?.name || id

// The fields of each kind of target: what the server calls them, and an example.
const KINDS = {
  disk: [],
  smb: [['address', 'nas.local'], ['path', 'backup'], ['user', ''], ['secret', '']],
  sftp: [['address', 'nas.local:22'], ['user', ''], ['path', 'raitaro-backup']],
  rest: [['address', 'http://192.168.1.20:8010'], ['user', 'backup'], ['secret', '']],
  s3: [['address', 'https://s3.example.com'], ['path', 'bucket'], ['user', ''], ['secret', '']],
}
function addForm() {
  const free = (STO || []).flatMap(m => (m.disks || []).filter(d => !d.use).map(d => ({ ...d, machine: m.id, where: STO.length > 1 ? m.name : '' })))
  const label = k => t('bak.f.' + (adding === 's3' && ['path', 'user', 'secret'].includes(k) ? 's3' : adding === 'smb' && k === 'path' ? 'smb' : '') + k)
  const row = (k, props, name) => h('label', { className: 'field' }, name || label(k), h('input', { value: draft[k] || '', oninput: e => { draft[k] = e.target.value }, autocapitalize: 'none', spellcheck: false, autocomplete: 'off', ...props }))
  return h('form', { className: 'making', onsubmit: e => {
    e.preventDefault()
    act(e.target.querySelector('button[type=submit]'), async () => {
      const target = { kind: adding }
      if (adding === 'disk') {
        const d = free.find(d => d.name + '@' + d.machine === draft.disk)
        if (!d) throw new Error(t('bak.nodisk'))
        Object.assign(target, { disk: d.name, machine: d.machine, erase: !!draft.erase })
        if (draft.erase && !await ask(t('bak.erase'), eraseText([d]), t('bak.erase'), null, true)) return
      } else for (const [k] of KINDS[adding]) target[k] = draft[k] || ''
      const x = await backupAction('add', { target, key: draft.key || '' })
      if (!x) return
      if (x.key) newKey = x.key
      say(t(x.found ? 'bak.found' : 'bak.added'))
      adding = ''; draft = {}
      renderDesk()
    })
  } },
  h('h3', {}, t('bak.kind')), h('select', { 'aria-label': t('bak.kind'), onchange: async e => { adding = e.target.value; draft = {}; if (adding === 'sftp') sshKey = (await call('POST', '/backup/ssh', {})).public_key; renderDesk() } },
    Object.keys(KINDS).map(k => h('option', { value: k, selected: k === adding }, t('bak.kind.' + k)))),
  h('p', { className: 'note' }, t('bak.kind.' + adding + '.text')),
  adding === 'sftp' && copyRow(t('bak.ssh'), sshKey),
  adding === 'disk' ? [free.length ? free.map(d => h('label', { className: 'choice' }, h('input', { type: 'radio', name: 'disk', checked: draft.disk === d.name + '@' + d.machine, onchange: () => { draft.disk = d.name + '@' + d.machine } }),
    h('span', {}, h('b', {}, `${d.name} · ${size(d.size)}`), h('span', {}, [d.where, d.model, d.old && t('sto.has', { x: d.old })].filter(Boolean).join(' · '))))) : h('p', {}, t('bak.nodisk')),
  h('label', { className: 'line' }, h('span', {}, t('bak.erase.first')), h('input', { type: 'checkbox', checked: !!draft.erase, onchange: e => { draft.erase = e.target.checked } }))].flat()
    : KINDS[adding].map(([k, example]) => row(k, { placeholder: example, type: k === 'secret' ? 'password' : 'text', required: k !== 'path' || adding !== 'sftp' && adding !== 'rest', ...k === 'secret' && { autocomplete: 'new-password' } })),
  !BAK.targets.length && row('key', { placeholder: '1a2b-…' }, t('bak.f.key')),
  h('div', { className: 'row' }, h('button', { type: 'submit' }, t('bak.connect')), btn(t('cancel'), () => { adding = ''; draft = {}; renderDesk() }, 'quiet')))
}

// The channel backup goes out by itself at every change, by the active machine:
// its last success, and whether a later try failed. No row without lnd.
function channelsRow(states) {
  const at = Math.max(0, ...states.map(s => s.channels_at || 0)), tried = Math.max(0, ...states.map(s => s.channels_tried || 0))
  if (!tried) return []
  return [[t('bak.set.channels'), tried > at ? lamp('bad', t('bak.channels.failed', { x: when(at) })) : lamp('ok', when(at))]]
}

function targetGroup(x) {
  const machines = BAK.machines.filter(m => x.kind !== 'disk' || !x.machine || x.machine === m.id)
  return group(`${t('bak.kind.' + x.kind)} · ${[x.title, x.path].filter(Boolean).join(' / ')}`,
    facts(machines.map(m => {
      const s = m.states?.[x.id]
      const look = m.offline ? ['off', t('cl.offline')] : !s?.tried ? ['wait', t('bak.soon')] : s.error ? ['bad', s.error] : ['ok', when(s.at)]
      return [BAK.machines.length > 1 ? m.name : t('bak.last'), lamp(...look)]
    }).concat(channelsRow(machines.map(m => m.states?.[x.id]).filter(Boolean)), [[t('bak.checked'), when(Math.max(0, ...machines.map(m => m.states?.[x.id]?.verified || 0)))]])),
    h('div', { className: 'row' }, btn(t('bak.back'), async () => {
      history = { id: x.id, rounds: null }; renderDesk()
      try { history = { id: x.id, rounds: (await call('POST', '/backup/list', { target: { id: x.id } })).rounds || [] } } catch (e) { history = null; throw e } finally { renderDesk() }
    }, 'quiet'), btn(t('bak.verify'), () => backupAction('verify', { target: { id: x.id } }), 'quiet'), btn(t('bak.remove'), async () => {
      if (await ask(t('bak.remove'), t('bak.remove.text'), t('bak.remove'), null, true)) await backupAction('remove', { target: { id: x.id } })
    }, 'quiet')),
    history?.id === x.id && historyList(x))
}
function historyList(x) {
  if (!history.rounds) return h('p', {}, t('res.wait'))
  if (!history.rounds.length) return h('p', {}, t('bak.empty'))
  return h('ul', { className: 'members ways' }, history.rounds.slice(0, 30).map(r => h('li', {}, h('div', {}, h('b', {}, when(r.at)), h('small', {}, Object.keys(r.sets).map(setName).join(', '))), h('span', {}, ''),
    h('div', { className: 'row' }, h('select', { 'aria-label': t('bak.restore'), onchange: e => {
      const set = e.target.value
      e.target.value = ''
      if (set) act(e.target, async () => {
        const app = !['node', 'channels', '_files'].includes(set)
        if (await ask(t('bak.restore.ask', { x: setName(set) }), t(app ? 'bak.restore.app' : set === '_files' ? 'bak.restore.files' : 'bak.restore.node'), t('bak.restore'), null, app)) await backupAction('restore', { target: { id: x.id }, set, round: r.id })
      })
    } }, h('option', { value: '' }, t('bak.restore')), Object.keys(r.sets).map(s => h('option', { value: s }, setName(s))))))))
}

function backupWindow() {
  if (!BAK) { Promise.all([updateBackup(), call('GET', '/storage').then(s => { STO = s })]).then(renderDesk).catch(e => say(t(e.message))); return h('p', {}, t('res.wait')) }
  const sets = [...new Set(BAK.machines.flatMap(m => m.sets || []))].filter(s => s !== 'node' && s !== '_files')
  const files = BAK.machines.some(m => m.sets?.includes('_files'))
  const settings = change => backupAction('settings', { skip: BAK.skip || [], no_files: BAK.no_files, ...change })
  const box = (on, name, f) => h('label', { className: 'line' }, h('span', {}, name), h('input', { type: 'checkbox', checked: on, onchange: e => act(e.target, async () => { try { await f(e.target.checked) } finally { shown.delete($('window-body')); renderDesk() } }) }))
  const jobs = BAK.machines.filter(m => m.job)
  return [h('p', { className: 'lead' }, t('bak.lead')),
    newKey && h('div', { className: 'failure' }, h('b', {}, t('bak.key')), h('p', {}, t('bak.key.text')), h('pre', {}, newKey), btn(t('recovery.done'), () => { newKey = ''; renderDesk() })),
    ...jobs.map(m => m.job.error ? h('div', { className: 'failure' }, h('b', {}, t('sto.failed')), h('pre', {}, m.job.error))
      : h('div', {}, h('p', {}, [BAK.machines.length > 1 && m.name, t('bak.job.' + m.job.phase), m.job.set && setName(m.job.set)].filter(Boolean).join(' · ')), h('progress', m.job.progress >= 0 ? { max: 1, value: m.job.progress } : { max: 1 }))),
    ...BAK.targets.map(targetGroup),
    adding ? addForm() : h('div', { className: 'row' }, btn(t(BAK.targets.length ? 'bak.another' : 'bak.first'), async () => { STO = await call('GET', '/storage'); adding = 'disk'; draft = {}; renderDesk() }, BAK.targets.length ? 'quiet' : ''),
      BAK.targets.length > 0 && btn(t('bak.now'), () => backupAction('run'), 'quiet'), BAK.ready && btn(t('bak.showkey'), async () => { const x = await backupAction('key'); if (x) { newKey = x.key; renderDesk() } }, 'quiet')),
    group(t('bak.what'), h('p', {}, t('bak.what.text')), files && box(!BAK.no_files, t('bak.set.files'), on => settings({ no_files: !on })),
      ...sets.map(id => box(!(BAK.skip || []).includes(id), setName(id), on => settings({ skip: on ? BAK.skip.filter(x => x !== id) : [...BAK.skip || [], id] })))),
    h('p', { className: 'note' }, t('bak.lnd'))]
}
setInterval(() => { if (!document.hidden && current === 'desk' && route()[0] === 'backup' && !$('dialog').open) updateBackup().then(renderDesk).catch(() => {}) }, 4000)

// --- messages when something is wrong ---
let notify = null
async function setNotify(change) {
  const { npub, url } = { ...notify, ...change }
  if (await sure(() => call('POST', '/notify', { npub, url }))) { notify = await call('GET', '/notify'); renderDesk() }
}
function notifyGroup() {
  if (!notify) { call('GET', '/notify').then(x => { notify = x; renderDesk() }).catch(() => {}); return null }
  const line = (key, name, placeholder) => h('li', {}, h('div', {}, h('b', {}, name), notify[key] && h('small', {}, notify[key])), lamp(notify[key] ? 'ok' : 'off', t(notify[key] ? 'on' : 'off')),
    h('div', { className: 'row' }, btn(t(notify[key] ? 'change' : 'setup'), async () => {
      const v = await ask(name, t('note.' + key), t('sure.ok'), { value: notify[key], placeholder, required: true, autocapitalize: 'none', spellcheck: false })
      if (v) { await setNotify({ [key]: v }); say(t('note.saved')) }
    }, 'quiet'), notify[key] && btn(t('turnoff'), () => setNotify({ [key]: '' }), 'quiet')))
  return group(t('note.title'), h('p', {}, t('note.text')), h('ul', { className: 'members ways' }, line('npub', 'Nostr', 'npub1…'), line('url', 'ntfy, webhook', 'https://ntfy.sh/…')),
    (notify.npub || notify.url) && btn(t('note.test'), async () => { await call('POST', '/notify/test', {}); say(t('note.sent')) }, 'quiet'))
}

// --- app stores of other people ---
let stores = null
async function storeAction(action, body) {
  if (await sure(() => call('POST', '/stores/' + action, body).then(() => true))) { stores = await call('GET', '/stores'); await updateApps(); renderDesk() }
}
function storesGroup() {
  if (!stores) { call('GET', '/stores').then(x => { stores = x; renderDesk() }).catch(() => {}); return null }
  const add = async () => {
    const url = await ask(t('stores.add'), t('stores.url'), t('sure.ok'), { placeholder: 'https://…', required: true, autocapitalize: 'none', spellcheck: false })
    if (!url) return
    const s = await sure(() => call('POST', '/stores/look', { url }))
    if (!s) return
    const names = s.apps.slice(0, 8).join(', ') + (s.apps.length > 8 ? ', …' : '')
    if (await ask(s.name, t('stores.trust', { n: s.apps.length, x: names, k: s.key }), t('stores.add'))) await storeAction('add', { url: s.url })
  }
  return group(t('stores.title'), h('p', {}, t('stores.text')), stores.length > 0 && h('ul', { className: 'members ways' }, stores.map(s =>
    h('li', {}, h('div', {}, h('b', {}, s.name), h('small', {}, s.url.replace(/^https:\/\//, '').replace(/\/$/, ''))), s.error ? lamp('bad', t(s.error)) : lamp('ok', t('stores.count', { n: s.apps.length })),
      h('div', { className: 'row' }, btn(t('remove'), async () => { if (await ask(s.name, t('stores.remove'), t('remove'))) await storeAction('remove', { id: s.id }) }, 'quiet'))))),
    btn(t('stores.add'), add, 'quiet'))
}
