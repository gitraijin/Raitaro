'use strict'
// A simulated node for webdev/preview.mjs: answers /api/v1 in the browser, so
// the desktop can be seen as a cluster without three machines. The panel at
// the lower right plays the events. ?scene=cluster picks one from the start.
;(() => {
  const real = window.fetch.bind(window)
  const SCENES = {
    single: 'Einzelknoten', prune: 'Prune-Knoten', sync: 'Sync läuft', wallet: 'Ohne Wallet',
    cluster: 'Cluster', five: 'Cluster mit 5', catching: 'Standby holt auf', failover: 'Aktive fällt aus', minority: 'Keine Mehrheit',
    pair: 'Kopplung', setup: 'Einrichtung',
  }
  const start = Date.now()
  let scene, members, active, vip, setup, wallet, progress
  const apps = SIM_APPS.map(a => ({ ...a, installed: false, running: false, can_gate: !!a.shipped && !!a.open }))
  for (const id of ['btcpay', 'fulcrum', 'nwc', 'immich', 'mempool', 'pihole']) Object.assign(apps.find(a => a.id === id), { installed: true, running: true })
  apps.find(a => a.id === 'btcpay').migrate = true // an installation from before
  for (const a of apps) Object.assign(a, a.cluster === 'follow' && !a.migrate ? { mode: 'follow' } : { mode: 'on', on: ['m1'] })
  const DAY = 86400
  Object.assign(apps.find(a => a.id === 'pihole'), { update: '2026.12.0' })
  for (const [id, days] of [['nwc', 80], ['thunderhub', 0]]) Object.assign(apps.find(a => a.id === id), { named: true, host_name: days ? 'nwc.example.com' : '192.168.1.50',
    tls: { own: !days, fits: true, until: Math.floor(start / 1000) + (days || 3650) * DAY } })
  const M = (name, id, role, more) => ({ name, id, role, self: id === 'm1', online: true, in_sync: false, voter: true, ...more })

  function play(name) {
    scene = name
    Object.assign(apps.find(a => a.id === 'fulcrum'), { installed: name !== 'prune', running: name !== 'prune' })
    wallet = name !== 'wallet'
    setup = { name: 'Raitaro', network: 'signet', chain: name === 'prune' ? 'prune' : 'full', prune_gb: name === 'prune' ? 50 : 0, bitcoin: 'core-32', lightning: 'lnd', electrum: name === 'prune' ? 'none' : 'fulcrum' }
    if (name === 'setup' || name === 'pair') setup = null
    progress = .8731
    const cluster = ['cluster', 'five', 'catching', 'failover', 'minority'].includes(name)
    members = null
    if (!cluster) return
    active = 'm1'
    vip = '10.0.0.99'
    members = [M('kaminari', 'm1', 'full'), M('inazuma', 'm2', 'full', { in_sync: true }), M('mimamori', 'm3', 'witness')]
    if (name === 'five') members.splice(1, 1, ...['inazuma', 'arashi', 'kumo'].map((n, i) => M(n, 'm' + (i ? i + 3 : 2), 'prune', { in_sync: !i })))
    if (name === 'catching') members[1].in_sync = false
    if (name === 'minority') { active = ''; members[1].online = members[2].online = members[1].in_sync = false }
    if (name === 'failover') {
      // First as usual, then the active machine is gone and the standby takes over.
      members[0].self = false; members[1].self = true
      const mine = members
      setTimeout(() => { if (members === mine) { mine[0].online = false; active = ''; mine[1].in_sync = false; poke() } }, 2500)
      setTimeout(() => { if (members === mine) { active = 'm2'; poke() } }, 5500)
    }
  }
  const poke = () => { if (current) refresh().catch(() => {}) }

  function status() {
    const minutes = (Date.now() - start) / 60000
    const syncing = scene === 'sync'
    if (syncing) progress = Math.min(1, progress + .0007)
    const headers = 283104 + Math.floor(minutes / 2)
    const list = members?.map(m => ({ ...m, active: m.id === active }))
    const majority = !list || list.filter(m => m.online).length * 2 > list.length
    const mine = list?.find(m => m.self)
    const warnings = []
    if (list && !majority) warnings.push('no majority: Lightning stays off until more machines are back')
    else if (list && !active) warnings.push('no machine is active right now')
    return {
      version: nodeVersion(), configured: true, setup: { ...setup }, uptime: 1040000 + Math.floor(minutes * 60),
      tailnet_name: 'node.example.ts.net', addresses: ['10.0.0.11', '100.64.0.11'], fingerprint: '7D:46:0A:91:3C:EE:58:B2:14:F0:6B:27:9D:C3:71:8A:05:DE:42:96:BB:1F:60:E8:33:A7:5C:09:F4:82:63:4C',
      data_ready: true, disk_total: 2e12, disk_free: scene === 'prune' ? 1.4e11 : 1.13e12, problems: scene === 'prune' ? ['the data disk is almost full'] : [],
      services: ['bitcoind', 'postgres', 'lnd', 'tor'].map(name => ({ name, state: name === 'lnd' && mine && !mine.active ? 'inactive' : 'active' })),
      bitcoin: { ready: true, blocks: syncing ? Math.floor(headers * progress) : headers, headers, progress: syncing ? progress : 1, syncing, pruned: setup.chain === 'prune', size: 2.61e10, peers: 11 },
      lightning: !wallet ? { state: 'no-wallet' } : mine && !mine.active ? { state: 'standby' }
        : { state: 'ready', synced: !syncing, alias: 'Raitaro', pubkey: '02c0ffee'.padEnd(66, '5ea1'), channels: 7, peers: 9 },
      cluster: list && { active: list.find(m => m.active)?.name || '', majority, members: list, vip, warnings },
    }
  }

  // Updates of Raitaro: the witness first, then the standbys, the active one last.
  let roll = null
  const upd = { check: true, count: true, checked: Math.floor(start / 1000) - 7200 }, NEXT = '0.4.5'
  const done = {}
  const nodeVersion = () => done[members?.find(m => m.self)?.id || 'm1'] || '0.3.26'
  function updates() {
    const ms = members || [{ id: 'm1', name: setup.name, self: true, online: true }]
    if (roll) {
      const order = [...ms].sort((a, b) => (a.role === 'witness' ? 0 : a.id === active ? 2 : 1) - (b.role === 'witness' ? 0 : b.id === active ? 2 : 1))
      const s = (Date.now() - roll) / 1000 - 6
      order.forEach((m, i) => { const x = s - i * 8; m.step = s < 0 ? 'load' : x < 0 ? 'ready' : x < 4 ? 'install' : x < 7 ? 'check' : 'done'; if (m.step === 'done') done[m.id] = NEXT })
      if (order.every(m => m.step === 'done')) { roll = null; notices.unshift({ at: Math.floor(Date.now() / 1000), kind: 'node-done', text: NEXT, machine: setup.name }) }
    }
    return { version: nodeVersion(), latest: NEXT, size: 9.5e8, time: start / 1000, ...upd, source: 'https://raijinhub.com/raitaro/release/', rolling: roll ? NEXT : '', newer: ms.some(m => !done[m.id]),
      notes: { en: 'Bitcoin and Lightning show much more.\nUpdates can be installed from here.', de: 'Bitcoin und Lightning zeigen viel mehr.\nUpdates lassen sich hier einspielen.' },
      machines: ms.map(m => ({ name: m.name, role: m.role, self: m.self, active: !members || m.id === active, online: m.online, version: done[m.id] || '0.3.26', state: roll ? m.step : '', progress: roll && m.step === 'load' ? Math.min(1, (Date.now() - roll) / 6000) : -1 })) }
  }

  function appList() {
    return apps.map(a => ({ ...a, on: undefined, places: places(a), safe: a.id === 'btcpay', cluster: a.migrate ? 'one' : a.cluster, host: members && a.mode === 'follow' ? vip : '', open: a.installed ? a.open : '', job: a.job && { ...a.job },
      blocked: setup.chain === 'prune' && a.needs.includes('full') ? 'full' : !wallet && a.needs.includes('lnd') ? 'wallet' : '' }))
  }
  // In a cluster: which machine has the app, and what it does there.
  function places(a) {
    return members?.filter(m => m.role !== 'witness').map(m => {
      const chosen = a.installed && (a.mode === 'follow' || a.on.includes(m.id))
      return { id: m.id, machine: m.name, online: m.online, chosen, installed: chosen && m.online,
        running: chosen && m.online && a.running && (a.mode !== 'follow' || m.id === active),
        copy: a.mode === 'follow' && chosen && m.id !== active ? { at: Math.floor(Date.now() / 1000) - 12, progress: a.id === 'immich' ? .43 : -1 } : undefined,
        found: FOUND[m.id],
        login: chosen && m.online ? a.login : undefined, blocked: m.role === 'prune' && a.needs.includes('full') ? 'full' : '', job: a.job && (a.mode === 'follow' || a.on.includes(m.id)) ? { ...a.job } : undefined }
    })
  }
  let told = {}, stores = []
  let bakTargets = [], bakSkip = [], bakJob = 0
  let disksMove = false
  const FOUND = { m1: [{ kind: 'nvidia', ready: true }, { kind: 'serial', ready: true }], m2: [{ kind: 'intel', ready: true }] }
  function action(a, what, { secrets, mode, on, reach, host, allow, devices, gate }) {
    if (what === 'gate') { a.gate = gate === 'off' ? undefined : gate; return }
    if (what === 'cert') { a.tls = { own: false, fits: true, until: Math.floor(Date.now() / 1000) + 89 * DAY }; return }
    if (devices !== undefined) a.devices = devices
    if (mode) Object.assign(a, { mode, on: on || [] })
    if (what === 'reach') { a.ports = a.ports.map(p => ({ ...p, access: reach === 'lan' ? ['lan', 'tailnet'] : ['tailnet'] })); return }
    if (what === 'allow') { a.allow = allow.split(/\s+/).filter(Boolean); return }
    if (what === 'update') { a.version = a.update; delete a.update }
    const wait = (ms, f) => setTimeout(f, ms)
    if (host) Object.assign(a, { host_name: host, tls: { own: true, fits: true, until: Math.floor(Date.now() / 1000) + 3650 * DAY } })
    const job = (phase, progress = -1) => { a.job = { action: what, phase, progress } }
    const done = more => { delete a.job; Object.assign(a, more) }
    if (what === 'place' || what === 'migrate') {
      job('move')
      wait(3500, () => done(what === 'migrate' ? { migrate: false, mode: 'follow' } : {}))
      return
    }
    if (what !== 'install') {
      job(what)
      wait(1800, () => done({ running: ['start', 'restart', 'name', 'update', 'devices'].includes(what), installed: what !== 'remove' }))
      return
    }
    for (const s of a.asks) if (secrets?.[s.name]) s.set = true
    job('prepare')
    // ThunderHub fails at the first try, to show what that looks like.
    const fails = a.id === 'thunderhub' && !a.tried
    a.tried = true
    let p = 0
    const load = () => {
      p += .015 + Math.random() * .035
      if (fails && p > .6) { a.job = { action: what, phase: 'download', progress: p, error: 'download of apotdevin/thunderhub: connection reset by peer' }; return }
      if (p < 1) { job('download', p); wait(220, load); return }
      job('start')
      wait(1800, () => {
        done({ installed: true, running: true })
        if (a.id === 'tailscale' && !a.asks[0].set) { a.login = 'https://login.tailscale.com/a/example'; wait(20000, () => delete a.login) }
      })
    }
    wait(1600, load)
  }

  // What the machines use: a slow wave with some noise, a value every five seconds.
  const HEAVY = { bitcoind: [.06, 2.1e9, 6.1e11], lnd: [.015, 3.1e8, 1.4e9], postgres: [.02, 4.2e8, 2.2e9], etcd: [.004, 9e7, 0], raitarod: [.003, 5e7, 0], immich: [.05, 2.4e9, 8.6e10], btcpay: [.01, 6.5e8, 9e8], fulcrum: [.03, 1.3e9, 1.6e11], mempool: [.02, 7e8, 3e9] }
  function machineUse(m, k) {
    const noise = x => { const y = Math.sin(x * 127.1 + k * 311.7) * 43758.5453; return y - Math.floor(y) }
    const now = Math.floor(Date.now() / 5000), history = f => Array.from({ length: 60 }, (_, i) => f(now - 59 + i))
    const cpu = history(i => .16 + .09 * Math.sin(i / 9 + k) + .13 * noise(i) ** 3), mem = history(i => .5 + k * .06 + .02 * Math.sin(i / 14))
    const item = (kind, id) => { const [c, m, d] = HEAVY[id] || [.002, 1.2e8, 2e8]; return { id, kind, cpu: c * (.6 + .8 * noise(now + id.length)), mem: m, disk: d || undefined } }
    const mine = appList().filter(a => a.running && (!a.places || a.places.some(p => p.id === m.id && p.running)))
    return { name: m.name, self: !!m.self, cores: 8, cpu: cpu.at(-1), cpu_history: cpu, mem_history: mem, mem_total: 1.65e10, mem_used: 1.65e10 * mem.at(-1),
      disk_total: 2e12, disk_free: 1.13e12, net_in: 8e5 * (1 + noise(now)), net_out: 3e5 * (1 + noise(now + 1)), temperature: 47 + k * 3,
      items: [...['bitcoind', 'lnd', 'postgres', 'raitarod', ...(members ? ['etcd'] : [])].map(id => item('service', id)), ...mine.map(a => item('app', a.id)), { id: 'files', kind: 'service', cpu: 0, mem: 0, disk: 2.1e11 }] }
  }

  const signin = { password: true, totp: true, recovery: 7, signers: [{ name: 'Kinko', npub: 'npub1raitaro0000000000000000000000000000000000000000000000sim' }], relays: ['wss://nos.lol'], terminal: true, confirmed: true,
    sessions: [{ id: 'a', device: 'Firefox, Linux', created: Date.now() / 1000 - 9 * DAY, current: true }, { id: 'b', device: 'Chrome, Android', created: Date.now() / 1000 - 2 * DAY }] }
  let desk = {}
  const ago = m => Math.floor(start / 1000) - m * 60
  const notices = [{ at: ago(3), kind: 'over', text: 'the machine kaminari is not reachable', machine: 'raijin' }, { at: ago(9), kind: 'active', text: '', machine: 'raijin' }, { at: ago(11), kind: 'trouble', text: 'the machine kaminari is not reachable', machine: 'raijin' },
    { at: ago(95), kind: 'app-done', app: 'immich', action: 'install', text: '', machine: 'raijin' }, { at: ago(1500), kind: 'app-failed', app: 'thunderhub', action: 'install', text: 'connection reset by peer', machine: 'raijin' }]
  // Bitcoin and Lightning. A block comes every 20 seconds, so that one sees it.
  const COUNTRIES = { DE: 3, US: 4, NL: 1, FR: 1, CA: 1, JP: 1, BR: 1, SG: 1, AU: 1 }, POOLS = ['Foundry USA', 'AntPool', 'OCEAN', 'ViaBTC', 'F2Pool', '']
  function chain() {
    const s = status(), top = s.bitcoin.blocks + Math.floor((Date.now() - start) / 20000), r = k => { const y = Math.sin(k * 127.1) * 43758.5453; return y - Math.floor(y) }
    return { height: top, difficulty: 1.482e14, hashrate: 1.06e21, retarget: { left: 734, done: .636, change: .0214, at: Date.now() / 1000 + 734 * 590 }, halving: 97104,
      blocks: Array.from({ length: 6 }, (_, i) => { const h = top - i; return { height: h, hash: 'sim' + h, time: (i ? Date.now() - (i * 9 + r(h) * 6) * 60000 : start + (h - s.bitcoin.blocks) * 20000) / 1000, txs: Math.round(1500 + 3000 * r(h)), size: 1.2e6 + 6e5 * r(h + 1), weight: 4e6 * (r(h) < .15 ? .3 : .99), fees: 4e6, reward: 312500000 + 9e6 * r(h), fee_rate: 1 + 9 * r(h + 2), miner: POOLS[Math.floor(r(h + 3) * 6)] } }),
      mempool: { txs: 18000 + Math.floor((Date.now() - start) / 300), size: 8.3e6 }, fees: { fast: 6.2, hour: 3.4, day: 1.1 }, in: 4, out: 11, networks: { ipv4: 9, onion: 4, ipv6: 1, i2p: 1 }, countries: COUNTRIES }
  }
  const key = c => ('02' + c.repeat(64)).slice(0, 66)
  const ln = { chain: 1840500, invoice: 0, channels: [['ACINQ', 5e6, 3.1e6, 'a'], ['Boltz', 3e6, 9e5, 'b'], ['Kraken', 2e6, 1.96e6, 'c'], ['Hinterzimmer', 1e6, 4.2e5, 'd', { active: false }]].map(([alias, capacity, local, c, more]) =>
    ({ state: 'open', alias, capacity, local, remote: capacity - local - 3000, peer: key(c), point: c.repeat(64).slice(0, 64) + ':0', active: true, ...more })),
  history: [{ kind: 'invoice', id: '1', at: ago(12), amount: 21000, text: 'Kaffee' }, { kind: 'pay', id: '2', at: ago(200), amount: -4200, fee: 3 }, { kind: 'chain', id: '3', at: ago(900), amount: 500000 }, { kind: 'chain', id: '4', at: ago(2900), amount: -2000153, fee: 153, text: 'open' }] }
  function lnView() {
    const on = ln.channels.filter(c => c.active), sum = (l, k) => l.reduce((n, c) => n + c[k], 0)
    return { alias: 'Raitaro', pubkey: key('e'), uris: [key('e') + '@exampleexampleexample.onion:9735'], synced: true, chain: ln.chain, unconfirmed: 0, reserved: 40000, local: sum(on, 'local'), remote: sum(on, 'remote'), idle: sum(ln.channels.filter(c => c.state === 'open' && !c.active), 'local'),
      pending: sum(ln.channels.filter(c => c.state !== 'open'), 'local'), channels: ln.channels, history: ln.history, funding: ln.funding || undefined, limit: ln.limit || { on: false, sats: 0 }, fees: { fast: 6.2, hour: 3.4, day: 1.1 } }
  }
  const moved = e => { ln.history = [{ id: String(Math.random()), at: Math.floor(Date.now() / 1000), ...e }, ...ln.history]; return {} }
  const QR = 'data:image/svg+xml,' + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 29 29"><path fill="#fff" d="M0 0h29v29H0z"/>' + Array.from({ length: 841 }, (_, i) => (i * 7919 % 13) < 6 ? `<path d="M${i % 29} ${Math.floor(i / 29)}h1v1h-1z"/>` : '').join('') + '</svg>')
  const answers = {
    'GET /chain': chain, 'POST /lightning/view': b => b.qr ? { qr: QR } : lnView(),
    'POST /lightning/address': () => ({ Address: 'tb1qexample0example0example0example0exampl' }),
    'POST /lightning/invoice': b => { ln.invoice = Date.now(); ln.asked = b; return { request: 'lntbs' + '1example'.repeat(30), hash: 'ab'.repeat(32) } },
    'POST /lightning/paid': () => { const paid = Date.now() - ln.invoice > 8000; if (paid) moved({ kind: 'invoice', amount: ln.asked.amount || 1000, text: ln.asked.text }); return { paid } },
    'POST /lightning/decode': b => ({ request: b.text, hash: '', to: 'Bäckerei Blitz', text: 'Zwei Brötchen', amount: 2100, max_fee: 21 }),
    'POST /lightning/pay': async b => { await new Promise(r => setTimeout(r, 1200)); moved({ kind: 'pay', amount: -b.amount, fee: 1 }); ln.channels[0].local -= b.amount; return { fee: 1 } },
    'POST /lightning/send': b => { moved({ kind: 'chain', amount: -(b.amount || ln.chain), fee: 141, waiting: true }); ln.chain -= b.amount || ln.chain; return {} },
    'POST /lightning/open': b => { ln.channels.unshift({ state: 'opening', alias: b.peer.slice(0, 12), capacity: b.amount, local: b.amount, remote: 0, peer: b.peer, point: 'f:0' }); ln.chain -= b.amount; return {} },
    'POST /lightning/limit': b => { ln.limit = { on: !!b.on, sats: b.amount }; return {} },
    'POST /lightning/fund': b => { ln.funding = { id: 'f1'.repeat(32), peer: b.peer.split('@')[0], alias: 'ACINQ', address: 'tb1qexample0channel0example0channel0example0channel0example0ch', amount: b.amount, pay_to: b.address, until: Math.floor(Date.now() / 1000) + 570 }; return ln.funding },
    'POST /lightning/unfund': () => { ln.funding = null; return {} },
    'POST /lightning/funded': b => { const f = ln.funding; if (!/^cHNidP/.test(b.psbt)) throw new Error('that is not a PSBT'); ln.funding = null; ln.channels.unshift({ state: 'opening', alias: f.alias, capacity: f.amount, local: f.amount, remote: 0, peer: f.peer, point: 'e:0' }); return { txid: 'ab'.repeat(32) } },
    'POST /lightning/close': b => { const c = ln.channels.find(c => c.point === b.point); c.state = b.force ? 'forced' : 'closing'; c.active = false; if (b.force) c.blocks = 432; return {} },
    'GET /desk': () => desk, 'POST /desk': b => { desk = b; return {} },
    'GET /notices': () => notices,
    'GET /updates': updates, 'POST /updates/check': () => { upd.checked = Math.floor(Date.now() / 1000); return {} },
    'POST /updates/settings': b => { Object.assign(upd, b); return {} }, 'POST /updates/install': () => { roll = Date.now(); return {} }, 'POST /updates/stop': () => { roll = null; return {} },
    'GET /signin': () => signin,
    'GET /terminal': () => ({ on: signin.terminal, allowed: true, machines: (members || []).filter(m => m.role !== 'witness').map(m => ({ id: m.id, name: m.name, online: m.online })), hosts: [{ name: 'NAS', target: 'alice@192.168.1.20' }], gate: { url: '', npub: '' }, key: 'ssh-ed25519 AAAAC3Nz...sim raitaro@kaminari' }),
    'POST /power': () => ({}),
    'POST /signin/password': b => { signin.password = !!b.password; return {} },
    'POST /signin/terminal': b => { signin.terminal = b.terminal; return {} },
    'GET /stores': () => stores, 'POST /stores/look': b => ({ id: 'ab12cd34ef', name: 'Nakamoto Apps', url: b.url + '#pXk3vJq8', key: 'pXk3vJq8Zt1m5rYbWc0dLxQe7uAoSiGf2nHkTzVyPq4', apps: ['Lightning Wall', 'Node Radio', 'Zap Board'] }),
    'POST /stores/add': b => { stores = [{ id: 'ab12cd34ef', name: 'Nakamoto Apps', url: 'https://apps.example.com/', key: 'pXk3vJq8Zt1m5rYbWc0dLxQe7uAoSiGf2nHkTzVyPq4', apps: ['Lightning Wall', 'Node Radio', 'Zap Board'], at: Date.now() / 1000 }]; return {} },
    'POST /stores/remove': () => { stores = []; return {} }, 'POST /stores/refresh': () => ({}),
    'GET /notify': () => ({ npub: '', url: '', ...told }), 'POST /notify': b => { told = b; return {} }, 'POST /notify/test': () => ({}),
    'GET /backup': () => ({ ready: bakTargets.length > 0, no_files: false, skip: bakSkip, targets: bakTargets, machines: (members ? members.filter(m => m.role !== 'witness') : [{ name: setup.name, self: true }]).map((m, i) => ({ id: m.id || '', name: m.name, self: m.self, offline: m.online === false, sets: i ? [] : ['node', '_files', 'btcpay', 'immich', 'nwc', 'vaultwarden'],
      job: !i && bakJob > 0 && bakJob-- ? { phase: 'backup', set: 'immich', progress: 1 - bakJob / 6 } : undefined,
      states: Object.fromEntries(bakTargets.map(x => [x.id, { at: Date.now() / 1000 - 3e4, tried: Date.now() / 1000 - 3e4, verified: Date.now() / 1000 - 3e5, ...!i && { channels_at: Date.now() / 1000 - 9e3, channels_tried: Date.now() / 1000 - (x.kind === 'smb' ? 60 : 9e3) } }])) })) }),
    'POST /backup/ssh': () => ({ public_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExample raitaro-backup' }),
    'POST /backup/add': b => { const key = !bakTargets.length; bakTargets.push({ ...b.target, id: 't' + bakTargets.length, secret: '', title: b.target.address || 'Seagate Expansion' }); bakJob = 6; return { key: key ? '9b1e-44c0-7a2f-d380-15ce-6b97-02fa-c8d1' : '' } },
    'POST /backup/remove': b => { bakTargets = bakTargets.filter(x => x.id !== b.target.id); return {} },
    'POST /backup/settings': b => { bakSkip = b.skip; return {} },
    'POST /backup/key': () => ({ key: '9b1e-44c0-7a2f-d380-15ce-6b97-02fa-c8d1' }),
    'POST /backup/run': () => { bakJob = 6; return {} }, 'POST /backup/verify': () => ({}), 'POST /backup/restore': () => { bakJob = 6; return {} },
    'POST /backup/list': () => ({ rounds: [1, 2, 3, 4].map(d => ({ id: 'run-' + d, at: Date.now() / 1000 - 86400 * d, sets: { node: 1e6, _files: 4e10, btcpay: 3e8, immich: 9e10, nwc: 1e5 } })) }),
    'GET /storage': () => (members ? members.filter(m => m.role !== 'witness') : [{ name: setup.name, self: true }]).map((m, i) => ({ id: m.id || '', name: m.name, self: m.self, offline: m.online === false, total: 9.6e11, free: 3.4e11, offers: [], plan: i ? 'pool' : disksMove ? 'copy' : '',
      pool: i ? { level: 'raid5', state: 'ok', disks: 3, missing: 0, size: 8e12, progress: -1, encrypted: true } : undefined, job: !i && disksMove ? { phase: 'copy', progress: .37 } : undefined,
      disks: [{ name: 'nvme0n1', model: 'Samsung 990 PRO', size: 1e12, use: 'system', health: 'ok', temperature: 41, hours: 4100, worn: 3 },
        ...['sda', 'sdb', 'sdc'].map((name, j) => ({ name, model: 'WD Red Plus', size: 4e12, spinning: true, use: i || disksMove ? 'pool' : '', old: j === 1 ? 'PHOTOS' : '', health: j === 2 ? 'worn' : 'ok', temperature: 34, hours: 21000 })),
        ...(i ? [{ name: 'sdd', model: 'Seagate IronWolf', size: 4e12, spinning: true, use: '', health: 'ok', temperature: 30, hours: 12 }] : [])] })),
    'POST /storage/create': () => { disksMove = true; return { recovery: '1f3a-90bc-77de-a412-5c0d-e9f1-3b28-46aa' } },
    'POST /storage/cancel': () => { disksMove = false; return {} },
    'GET /resources': () => (members ? members.filter(m => m.online && m.role !== 'witness') : [{ name: setup.name, self: true }]).map(machineUse),
    'GET /hello': () => ({ product: 'raitaro', configured: !!setup, paired: scene !== 'pair', password: true, totp: true, signer: true }),
    'GET /status': status,
    'GET /apps': appList,
    'POST /pair': () => { play('cluster'); paint(); return {} },
    'POST /setup': b => { play('wallet'); setup = { ...setup, ...b }; paint(); return b.encrypt !== 'off' ? { recovery_key: 'cbdefghi-jklnrtuv-cbdefghi-jklnrtuv-cbdefghi-jklnrtuv-cbdefghi-jklnrtuv' } : {} },
    'POST /wallet/seed': () => ({ words: Array.from({ length: 24 }, (_, i) => 'beispiel' + (i + 1)), ask: [3, 11, 20] }),
    'POST /wallet/confirm': () => { wallet = true; return {} },
    'POST /cluster/vip': b => { vip = b.address === 'none' ? '' : b.address; return {} },
    'POST /cluster/switchover': async b => {
      await new Promise(r => setTimeout(r, 2500))
      const old = members.find(m => m.id === active), to = members.find(m => m.name === b.name)
      active = to.id
      to.in_sync = false
      old.in_sync = true
      return {}
    },
  }
  window.fetch = async (url, init = {}) => {
    const path = String(url).split('/api/v1')[1]
    if (path == null) return real(url, init)
    const reply = (data, status = 200) => new Response(JSON.stringify(data), { status })
    const method = init.method || 'GET', body = init.body ? JSON.parse(init.body) : {}
    await new Promise(r => setTimeout(r, 40))
    const known = answers[`${method} ${path}`]
    if (known) return reply(await known(body))
    const [, id, what] = path.match(/^\/apps\/([\w-]+)\/(\w+)$/) || []
    if (what === 'logs' || path.startsWith('/logs/')) {
      return reply({ text: Array.from({ length: 14 }, (_, i) => `2026-12-22T09:${10 + i}:00 simulated line ${i + 1}`).join('\n') })
    }
    if (what === 'password') return reply({ text: 'beispiel-3f9c-a41e' })
    const a = apps.find(a => a.id === id)
    if (!a) return reply({ error: 'the simulation does not know ' + path }, 400)
    action(a, what, body)
    return reply({})
  }

  const panel = document.createElement('div')
  panel.id = 'sim'
  const label = Object.assign(document.createElement('label'), { textContent: 'Simulation ' })
  const pick = document.createElement('select')
  for (const [k, v] of Object.entries(SCENES)) pick.append(Object.assign(document.createElement('option'), { value: k, textContent: v }))
  pick.addEventListener('change', () => { play(pick.value); poke() })
  label.append(pick)
  panel.append(label)
  const paint = () => { pick.value = scene }
  const wanted = new URLSearchParams(location.search).get('scene')
  play(SCENES[wanted] ? wanted : 'cluster')
  paint()
  document.body.append(panel)
})()
