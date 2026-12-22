'use strict'
// The Bitcoin window: the newest blocks come in from the right and push the older ones
// to the left; next to it the difficulty, what waits, and where the peers are.

let CHAIN = null, chainAsked = 0
async function updateChain(now) {
  if (route()[0] !== 'bitcoin' || S.setup.chain === 'witness' || !S.bitcoin.ready || !now && Date.now() - chainAsked < 4500) return
  chainAsked = Date.now()
  CHAIN = await call('GET', '/chain').catch(() => CHAIN)
}
const still = () => matchMedia('(prefers-reduced-motion: reduce)').matches
const short = (n, unit) => { // 148.2 T
  const i = Math.min(Math.floor(Math.log10(Math.max(n, 1)) / 3), 7)
  return `${num((n / 1000 ** i).toPrecision(3))} ${['', 'k', 'M', 'G', 'T', 'P', 'E', 'Z'][i]}${unit || ''}`.trim()
}
const feeText = f => `${num(f >= 10 ? Math.round(f) : Math.round(f * 10) / 10)} sat/vB`
const btcText = sat => num((sat / 1e8).toFixed(sat >= 1e8 ? 3 : 5)) + ' BTC'
function ago(s) {
  const m = Math.max(0, Math.round((Date.now() / 1000 - s) / 60)), f = new Intl.RelativeTimeFormat(lang, { numeric: 'auto', style: 'short' })
  return m < 1 ? t('btc.now') : m < 100 ? f.format(-m, 'minute') : m < 2880 ? f.format(-Math.round(m / 60), 'hour') : f.format(-Math.round(m / 1440), 'day')
}

// The row stays the same element from one look to the next, so that it can move.
let row, newest = ''
function blockRow() {
  row ||= h('div', { className: 'blocks', tabIndex: 0, role: 'group' })
  row.setAttribute('aria-label', t('btc.newest'))
  const list = [...CHAIN.blocks].reverse(), top = CHAIN.blocks[0], pool = CHAIN.mempool
  const before = newest
  put(row, [CHAIN.blocks.map(b => b.hash), pool, CHAIN.fees.fast, Math.floor(Date.now() / 30000)], () => [
    ...list.map(b => h('article', { className: 'block', title: b.hash }, h('b', {}, num(b.height)),
      full(b.weight / 4e6, [b.fee_rate > 0 && h('strong', {}, '~' + feeText(b.fee_rate)), h('span', {}, t('btc.txs', { n: num(b.txs) })), h('span', {}, num((b.size / 1e6).toFixed(2)) + ' MB'), b.reward > 0 && h('span', {}, btcText(b.reward))]),
      h('small', {}, ago(b.time)), h('small', { className: 'miner' }, b.miner || ' '))),
    h('article', { className: 'block next' }, h('b', {}, t('btc.next')), full(pool.size / 1e6, [h('strong', {}, '~' + feeText(CHAIN.fees.fast)), h('span', {}, t('btc.waiting', { n: num(pool.txs) }))]),
      h('small', {}, top ? t('btc.since', { t: ago(top.time) }) : ''), h('small', { className: 'miner' }, ' ')),
  ])
  if (!row.isConnected) requestAnimationFrame(() => { row.scrollLeft = row.scrollWidth })
  if (top?.hash !== before) {
    newest = top?.hash || ''
    requestAnimationFrame(() => {
      row.scrollLeft = row.scrollWidth
      if (!before || still() || !row.children.length) return
      const all = [...row.children], step = all.length > 1 ? all[1].offsetLeft - all[0].offsetLeft : 0
      for (const e of all) e.animate([{ transform: `translateX(${step}px)` }, { transform: 'none' }], { duration: 1100, easing: 'cubic-bezier(.2,.8,.2,1)' })
      all.at(-2)?.querySelector('.fill').animate([{ filter: 'brightness(1.9)', boxShadow: '0 0 40px var(--gold)' }, { filter: 'none', boxShadow: 'none' }], { duration: 2600, easing: 'ease-out' })
    })
  }
  return row
}
function full(part, kids) {
  const level = h('i', {})
  level.style.height = Math.round(Math.min(Math.max(part, .03), 1) * 100) + '%'
  return h('div', { className: 'fill' }, level, ...kids)
}

function worldMap() {
  const c = CHAIN.countries, names = new Intl.DisplayNames([lang], { type: 'region' }), name = cc => { try { return names.of(cc) } catch { return cc } }
  const all = Object.entries(c).sort((a, b) => b[1] - a[1])
  const spot = ([cc, n], i) => {
    const at = WORLD.at[cc]
    if (!at) return null
    const r = 2.4 + 1.5 * Math.sqrt(n), wave = svg('circle', { class: 'wave', cx: at[0], cy: at[1], r })
    wave.style.animationDelay = (i % 7) * .45 + 's'
    return svg('g', {}, svg('title', {}, `${name(cc)}: ${n}`), wave, svg('circle', { cx: at[0], cy: at[1], r }))
  }
  const nets = { ipv4: 'IPv4', ipv6: 'IPv6', onion: 'Tor', i2p: 'I2P', cjdns: 'CJDNS', not_publicly_routable: t('btc.local') }
  return [h('div', { className: 'world' }, svg('svg', { viewBox: `0 0 ${WORLD.w} ${WORLD.h}`, role: 'img', 'aria-label': all.map(([cc, n]) => `${name(cc)} ${n}`).join(', ') || t('btc.nowhere') },
    svg('path', { d: WORLD.land }), ...all.map(spot).filter(Boolean))),
  h('p', { className: 'nets' }, Object.entries(CHAIN.networks).sort((a, b) => b[1] - a[1]).map(([k, n]) => h('span', {}, nets[k] || k, ' ', h('b', {}, num(n)))), h('span', {}, t('btc.inout', { i: num(CHAIN.in), o: num(CHAIN.out) }))),
  h('p', { className: 'note' }, all.slice(0, 6).map(([cc, n]) => `${name(cc)} ${n}`).join(' · ') || t('btc.nowhere'), ' ', t('btc.map.text'))]
}

const stat = (title, value, ...more) => h('div', { className: 'stat' }, h('h3', {}, title), h('strong', {}, value), ...more.filter(Boolean).map(x => typeof x === 'string' ? h('small', {}, x) : x))
function chainStats() {
  const c = CHAIN, r = c.retarget, day = s => new Date(s * 1000).toLocaleDateString(lang, { day: 'numeric', month: 'short', year: s * 1000 - Date.now() > 2e10 ? 'numeric' : undefined })
  const change = r?.change
  return h('div', { className: 'stats' },
    stat(t('btc.difficulty'), short(c.difficulty), t('btc.hashrate', { n: short(c.hashrate, 'H/s') })),
    r && stat(t('btc.retarget'), change == null ? '–' : `${change >= 0 ? '+' : '−'}${num(Math.abs(change * 100).toFixed(1))} %`, h('progress', { max: 1, value: r.done }), t('btc.left', { n: num(r.left) }) + (r.at ? ' · ' + day(r.at) : '')),
    stat(t('btc.fees'), feeText(c.fees.fast), `${t('fee.hour')} ${feeText(c.fees.hour)}`, `${t('fee.day')} ${feeText(c.fees.day)}`),
    stat(t('btc.mempool'), num(c.mempool.txs), c.mempool.size < 1e6 ? `${num(Math.ceil(c.mempool.size / 1e3))} kvB` : `${num((c.mempool.size / 1e6).toFixed(1))} MvB`),
    stat(t('btc.halving'), num(c.halving), t('btc.halving.text', { d: day(Date.now() / 1000 + c.halving * 600) })))
}

function bitcoinWindow() {
  const b = S.bitcoin, s = S.setup
  if (s.chain === 'witness') return h('p', { className: 'lead' }, t('app.blocked.witness'))
  if (!CHAIN && b.ready && !chainAsked) updateChain(true).then(renderDesk)
  return [
    h('p', { className: 'figure' }, num(Math.max(b.blocks, CHAIN?.height || 0)), h('small', {}, b.syncing ? t('btc.of', { n: num(b.headers) }) : t('btc.height'))),
    b.syncing && h('progress', { max: 1, value: b.progress }),
    CHAIN && blockRow(), CHAIN && chainStats(), CHAIN && group(t('btc.peers', { n: num(CHAIN.in + CHAIN.out) }), ...worldMap()),
    group(t('btc.node'), facts([
      [t('status'), lamp(!b.ready ? 'wait' : b.syncing ? 'wait' : 'ok', !b.ready ? t('ln.starting') : b.syncing ? `${t('btc.syncing')} ${num((b.progress * 100).toFixed(2))} %` : t('btc.synced'))],
      !b.ready && b.detail && ['', b.detail],
      [t('network'), s.network],
      [t('btc.kind'), s.chain === 'prune' ? t('btc.kind.prune', { n: s.prune_gb }) : t('btc.kind.full')],
      b.size > 0 && [t('btc.size'), bytes(b.size)],
    ])),
    logBox('bitcoind', '/logs/bitcoind?lines=200'),
  ]
}
