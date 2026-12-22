'use strict'
// The disks of the machines: how they are, and moving the data onto a RAID.

let STO = null, making = null, wrote = '' // GET /storage; what is being chosen; the key of new encrypted disks
async function updateStorage() {
  if (route()[0] === 'storage') STO = await call('GET', '/storage')
}
const machineOf = m => m.id ? '?machine=' + encodeURIComponent(m.id) : ''
async function storageAction(m, action, body = {}) {
  const x = await sure(() => call('POST', '/storage/' + action + machineOf(m), body))
  if (x?.recovery) wrote = x.recovery
  await updateStorage()
  renderDesk()
  return x
}
const LEVELS = { single: [1, s => Math.min(...s)], raid1: [2, s => Math.min(...s)], raid5: [3, s => Math.min(...s) * (s.length - 1)],
  raid6: [4, s => Math.min(...s) * (s.length - 2)], raid10: [4, s => Math.min(...s) * s.length / 2] }
const fits = (level, n) => level === 'single' ? n === 1 : n >= LEVELS[level][0] && (level !== 'raid10' || n % 2 === 0)

function diskLine(m, d) {
  const free = !d.use && !m.offline, pool = m.pool
  const facts_ = [size(d.size), d.spinning ? t('sto.hdd') : t('sto.ssd'), d.temperature && d.temperature + ' °C', d.hours && t('sto.hours', { n: num(Math.round(d.hours / 24)) }), d.worn > 0 && t('sto.worn', { n: d.worn })]
  const buttons = []
  if (free && pool && m.plan === 'pool' && !m.job && !pool.doing && pool.state !== 'failed') {
    if (pool.missing || pool.level !== 'raid10') buttons.push(btn(t(pool.missing ? 'sto.repair' : pool.level === 'single' || pool.level === 'raid1' ? 'sto.mirror' : 'sto.grow'), async () => {
      if (await ask(t('sto.add.ask', { d: d.name }), eraseText([d]), t('sto.add'), null, true)) await storageAction(m, 'add', { disks: [d.name] })
    }, 'quiet'))
    if (!pool.missing) buttons.push(btn(t('sto.swap'), async () => {
      const olds = m.disks.filter(x => x.use === 'pool')
      const old = olds.length === 1 ? olds[0].name : await ask(t('sto.swap.ask'), t('sto.swap.text', { d: d.name, list: olds.map(x => x.name).join(', ') }) + ' ' + eraseText([d]), t('sto.swap'), { required: true, placeholder: olds[0]?.name, autocapitalize: 'none' }, true)
      if (old && (olds.length > 1 || await ask(t('sto.add.ask', { d: d.name }), eraseText([d]), t('sto.swap'), null, true))) await storageAction(m, 'replace', { old: old.trim(), disks: [d.name] })
    }, 'quiet'))
  }
  const health = { ok: ['ok', 'sto.ok'], worn: ['on', 'sto.old'], failing: ['bad', 'sto.failing'] }[d.health]
  return h('li', {}, h('div', {}, h('b', {}, d.name, ' ', h('span', {}, d.model)), h('small', {}, facts_.filter(Boolean).join(' · '), d.old && free ? ' · ' + t('sto.has', { x: d.old }) : '')),
    health ? lamp(health[0], t(health[1])) : h('span', {}, ''), h('div', { className: 'row' }, buttons.length ? buttons : h('small', {}, t('sto.use.' + (d.use || 'free')))))
}
const eraseText = disks => t('sto.erase', { list: disks.map(d => d.name + (d.old ? ` (${d.old})` : '')).join(', ') })

function poolGroup(m) {
  const p = m.pool, used = m.total - m.free
  if (!p) return h('p', {}, t('sto.system', { used: size(used), all: size(m.total) }))
  const look = { ok: ['ok', 'sto.pool.ok'], degraded: ['bad', 'sto.pool.degraded'], failed: ['bad', 'sto.pool.failed'] }[p.state]
  return [facts([[t('status'), lamp(look[0], t(look[1], { n: p.missing }))], [t('sto.level'), `${t('sto.' + p.level)}, ${t('sto.n', { n: p.disks })}`],
    m.plan === 'pool' && m.total > 0 && [t('disk'), `${t('disk.free', { n: size(m.free) })} ${t('disk.of', { n: size(m.total) })}`], p.encrypted && [t('sto.encrypted'), t('on')]]),
  p.doing && [h('p', { className: 'note' }, t('sto.doing', { p: num((p.progress * 100).toFixed(1)) })), h('progress', { max: 1, value: p.progress })]]
}

function jobGroup(m) {
  const j = m.job
  if (!j && m.plan === 'copy') return [h('p', {}, t('sto.stopped')), h('div', { className: 'row' }, btn(t('sto.copy'), () => storageAction(m, 'copy')), btn(t('sto.cancel'), () => cancelMove(m), 'quiet'))]
  if (!j) return null
  if (j.error) return [h('div', { className: 'failure' }, h('b', {}, t('sto.failed')), h('pre', {}, j.error)), m.plan !== 'pool' && h('div', { className: 'row' },
    m.plan === 'copy' && btn(t('sto.copy'), () => storageAction(m, 'copy')), btn(t('sto.cancel'), () => cancelMove(m), 'quiet'))]
  if (j.phase === 'ready') return [h('p', {}, t('sto.ready')), h('div', { className: 'row' }, btn(t('sto.finish'), async () => {
    if (await ask(t('sto.finish'), t('sto.finish.text'), t('power.reboot'), null, true)) { await storageAction(m, 'finish'); say(t('power.done')) }
  }), btn(t('sto.cancel'), () => cancelMove(m), 'quiet'))]
  return [h('p', {}, t(j.phase === 'copy' ? 'sto.copying' : 'sto.busy')), h('progress', j.progress >= 0 ? { max: 1, value: j.progress } : { max: 1 }), m.plan === 'copy' && btn(t('sto.cancel'), () => cancelMove(m), 'quiet')]
}
async function cancelMove(m) {
  if (await ask(t('sto.cancel'), t('sto.cancel.text'), t('sto.cancel'), null, true)) await storageAction(m, 'cancel')
}

function makeGroup(m) {
  const free = m.disks.filter(d => !d.use)
  if (m.pool || m.plan || m.job || m.offline) return null
  if (!free.length) return h('p', { className: 'note' }, t('sto.nofree'))
  if (making?.id !== m.id) return btn(t('sto.make'), () => { making = { id: m.id, disks: free.map(d => d.name), level: '' }; renderDesk() }, 'pill')
  const picked = free.filter(d => making.disks.includes(d.name)), n = picked.length, sizes = picked.map(d => d.size)
  const can = Object.keys(LEVELS).filter(l => fits(l, n))
  if (!can.includes(making.level)) making.level = n === 1 ? 'single' : n === 2 ? 'raid1' : n === 3 ? 'raid5' : n ? 'raid6' : ''
  const room = making.level ? LEVELS[making.level][1](sizes) : 0, small = room > 0 && room * .93 < (m.total - m.free) * 1.05
  return h('div', { className: 'making' }, h('h3', {}, t('sto.which')), free.map(d => h('label', { className: 'choice' }, h('input', { type: 'checkbox', checked: making.disks.includes(d.name),
    onchange: e => { making.disks = e.target.checked ? [...making.disks, d.name] : making.disks.filter(x => x !== d.name); renderDesk() } }), h('span', {}, h('b', {}, `${d.name} · ${size(d.size)}`), h('span', {}, d.model, d.old ? ' · ' + t('sto.has', { x: d.old }) : '')))),
  h('h3', {}, t('sto.how')), Object.keys(LEVELS).map(l => h('label', { className: 'choice' }, h('input', { type: 'radio', name: 'level', disabled: !can.includes(l), checked: making.level === l, onchange: () => { making.level = l; renderDesk() } }),
    h('span', {}, h('b', {}, t('sto.' + l), can.includes(l) ? ' · ' + size(LEVELS[l][1](sizes)) : ''), h('span', {}, t('sto.' + l + '.text'))))),
  small && h('p', { className: 'note' }, t('sto.small')),
  h('div', { className: 'row' }, h('button', { disabled: !making.level || small, onclick: e => act(e.target, async () => {
    if (!await ask(t('sto.make'), eraseText(picked), t('sto.make.ok'), null, true)) return
    const { disks, level } = making
    if (await storageAction(m, 'create', { disks, level })) making = null
    renderDesk()
  }) }, t('sto.make')), btn(t('cancel'), () => { making = null; renderDesk() }, 'quiet')))
}

function storageWindow() {
  if (!STO) { updateStorage().then(renderDesk).catch(e => say(t(e.message))); return h('p', {}, t('res.wait')) }
  return [h('p', { className: 'lead' }, t('sto.lead')),
    wrote && h('div', { className: 'failure' }, h('b', {}, t('sto.key')), h('p', {}, t('sto.key.text')), h('pre', {}, wrote), btn(t('recovery.done'), () => { wrote = ''; renderDesk() })),
    ...STO.map(m => group(STO.length > 1 ? m.name : '', m.offline ? h('p', {}, t('cl.offline')) : [poolGroup(m), jobGroup(m)].flat().concat(h('ul', { className: 'members ways' }, m.disks.map(d => diskLine(m, d))), makeGroup(m)))),
    S.cluster && h('p', { className: 'note' }, t('sto.cluster'))]
}
setInterval(() => { if (!document.hidden && current === 'desk' && route()[0] === 'storage' && !$('dialog').open) updateStorage().then(renderDesk).catch(() => {}) }, 5000)
