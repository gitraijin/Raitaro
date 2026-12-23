'use strict'
// The picture of the cluster. Every machine is a hexagon, the Raitaro mark.
// Three things flow between them, each with its own line:
//   gold       wallets -> shared address -> the active machine
//   blue       the active machine's database -> the machines that copy it
//   dotted     the votes, between all that have one
// Wide screens read left to right, phones top to bottom.

const calm = matchMedia('(prefers-reduced-motion: reduce)')

function svg(tag, attrs, ...kids) {
  const e = document.createElementNS('http://www.w3.org/2000/svg', tag)
  for (const [k, v] of Object.entries(attrs || {})) if (v != null) e.setAttribute(k, v)
  e.append(...kids.filter(k => k != null))
  return e
}
const hexagon = (x, y, r) => [[0, -1], [.866, -.5], [.866, .5], [0, 1], [-.866, .5], [-.866, -.5]]
  .map(([a, b]) => `${(x + a * r).toFixed(1)},${(y + b * r).toFixed(1)}`).join(' ')

// c: without an active machine nobody can copy anything, so they wait.
function memberState(m, c) {
  if (!m.online && !m.active) return 'offline'
  if (m.active) return 'active'
  if (m.role === 'witness') return 'votes'
  if (m.in_sync) return 'standby'
  if (!c.active) return 'waiting'
  // One copy is certain to have everything, that one takes over. The others copy too, and
  // one of them moves up when it is needed.
  return c.members.some(o => o.in_sync) ? 'copies' : 'catching'
}

// Where everything goes, for a given width. text says on which side of a
// machine its name stands.
function clusterLayout(c, W) {
  const active = c.members.find(m => m.active)
  const others = c.members.filter(m => m !== active)
  const n = others.length, at = new Map()
  if (W >= 760) {
    // The names at the right need their room.
    const x = Math.min(W * .77, W - (n > 2 ? 265 : 235))
    const H = Math.max(400, n * 160 + 40), mid = H / 2
    if (active) at.set(active, { x: W * .5, y: mid - 12, r: 66, text: 'below' })
    others.forEach((m, i) => at.set(m, {
      x: x + (n > 2 && i % 2 ? 30 : 0), y: n === 1 ? mid - 12 : 95 + i * (H - 190) / (n - 1), r: m.role === 'witness' ? 32 : 46, text: 'right',
    }))
    return { W, H, active, at, wide: true, clients: { x: 88, y: mid - 12 }, vip: { x: W * .275, y: mid - 12 } }
  }
  // More than two do not fit side by side: a column, with the lines in lanes
  // at its left.
  const lanes = n > 2, H = lanes ? 370 + n * 104 : 590
  if (active) at.set(active, { x: W * .36, y: 262, r: 58, text: 'side' })
  others.forEach((m, i) => at.set(m, lanes
    ? { x: W * .36, y: 400 + i * 104, r: m.role === 'witness' ? 28 : 36, text: 'side' }
    : { x: n === 1 ? W * .36 : W * (i % 2 ? .76 : .24), y: 460, r: m.role === 'witness' ? 30 : 40, text: 'below' }))
  return { W, H, active, at, lanes, wide: false, clients: { x: W * .36, y: 38 }, vip: { x: W * .36, y: 138 } }
}

// A line from a to b that leaves room for the shapes at its ends.
function curve(a, b, ra, rb, bend) {
  const dx = b.x - a.x, dy = b.y - a.y, len = Math.hypot(dx, dy) || 1
  const ux = dx / len, uy = dy / len
  const p = [a.x + ux * ra, a.y + uy * ra], q = [b.x - ux * rb, b.y - uy * rb]
  const m = [(p[0] + q[0]) / 2 - uy * bend, (p[1] + q[1]) / 2 + ux * bend]
  return `M${p.map(v => v.toFixed(1))} Q${m.map(v => v.toFixed(1))} ${q.map(v => v.toFixed(1))}`
}

// Down a lane at the left edge and into the machine from its side.
function lane(a, b, x) {
  const from = a.x - a.r * .866 - 14, to = b.x - b.r * .866 - 8, y = a.y + (30 - x) * .8, end = b.y + (30 - x) * .5
  return `M${from} ${y} H${x + 14} Q${x} ${y} ${x} ${y + 14} V${end - 14} Q${x} ${end} ${x + 14} ${end} H${to}`
}

let flowId = 0
function flow(kind, d, drops, seconds) {
  const id = 'flow' + ++flowId
  const g = svg('g', { class: 'flow ' + kind }, svg('path', { id, d }))
  if (!calm.matches) {
    for (let i = 0; i < drops; i++) {
      g.append(svg('circle', { r: kind === 'pay' ? 3.6 : 3 },
        svg('animateMotion', { dur: seconds + 's', begin: `${(-i * seconds / drops).toFixed(2)}s`, repeatCount: 'indefinite' },
          svg('mpath', { href: '#' + id }))))
    }
  }
  return g
}

function machine(m, p, c) {
  const state = memberState(m, c), g = svg('g', { class: 'machine ' + state })
  if (state === 'active') g.append(svg('polygon', { class: 'halo', points: hexagon(p.x, p.y, p.r + 13) }))
  g.append(svg('polygon', { class: 'body', points: hexagon(p.x, p.y, p.r) }))
  const k = p.r / 40
  g.append(m.role === 'witness'
    // a raised hand of the vote: a tick in a box
    ? svg('path', { class: 'sign line', d: `M${p.x - 11} ${p.y + 1} l8 8 l15 -17` })
    : svg('use', { class: 'sign', href: '#i-glyph', x: p.x - 20 * k, y: p.y - 20 * k, width: 40 * k, height: 40 * k }))
  const lines = [[m.name, 'name'], [t('cl.' + state), 'state'],
    [t('cl.role.' + m.role), 'role'], ...(m.self ? [[t('cl.this'), 'role']] : [])]
  const side = p.text !== 'below'
  const x = side ? p.x + p.r * .866 + 16 : p.x, y = side ? p.y - 14 : p.y + p.r + (state === 'active' ? 36 : 26)
  lines.forEach(([text, cls], i) => g.append(svg('text', {
    class: cls, x, y: y + i * 20, 'text-anchor': side ? 'start' : 'middle',
  }, text)))
  return g
}

function clusterPicture(c, width, struck) {
  const L = clusterLayout(c, width), { at, active } = L
  const pic = svg('svg', { class: 'cluster-picture', viewBox: `0 0 ${L.W} ${L.H}`, width: L.W, height: L.H, role: 'img', 'aria-label': t('cl.graphic') })
  const lines = svg('g'), shapes = svg('g')

  // votes: between all that vote and are there
  const voters = c.members.filter(m => m.voter && (m.online || m.active))
  voters.forEach((a, i) => voters.slice(i + 1).forEach(b => {
    // With many machines only the votes for the active one are drawn.
    if (voters.length > 3 && active && a !== active && b !== active) return
    if (b === active) [a, b] = [b, a]
    const p = at.get(a), q = at.get(b)
    if (L.lanes) {
      if (a === active) lines.append(flow('vote', lane(p, q, 14), 1, 4))
      return
    }
    const bend = a === active || b === active ? (p.y <= q.y === (a === active) ? 34 : -34) : (L.wide ? -40 : 30)
    lines.append(flow('vote', curve(p, q, p.r + 10, q.r + 8, bend), 1, 4))
  }))
  if (active) {
    const p = at.get(active)
    for (const m of c.members) {
      if (m === active || m.role === 'witness' || !m.online) continue
      const q = at.get(m)
      const late = memberState(m, c) === 'catching'
      lines.append(flow('copy' + (late ? ' late' : ''), L.lanes ? lane(p, q, 38) : curve(p, q, p.r + 10, q.r + 8, 0), late ? 2 : 4, late ? 4.5 : 2.2))
    }
    const end = L.wide ? { x: p.x, y: p.y } : p
    const via = c.vip ? L.vip : null
    if (via) {
      const half = L.wide ? 74 : 25
      lines.append(flow('pay', curve(L.clients, via, L.wide ? 48 : 32, half, 0), 2, 1.6))
      lines.append(flow('pay', curve(via, end, half, p.r + 12, 0), 2, 1.6))
    } else lines.append(flow('pay', curve(L.clients, end, L.wide ? 48 : 56, p.r + 12, 0), 5, 3))
  }

  // wallets: a phone and a till
  const { x, y } = L.clients
  shapes.append(svg('g', { class: 'clients' },
    svg('rect', { x: x - 27, y: y - 24, width: 24, height: 42, rx: 5 }), svg('path', { d: `M${x - 19} ${y + 12}h8` }),
    svg('rect', { x: x + 5, y: y - 12, width: 30, height: 22, rx: 4 }), svg('path', { d: `M${x + 13} ${y + 18}h14M${x + 20} ${y + 10}v8` }),
    L.wide ? svg('text', { x: x + 2, y: y + 46, 'text-anchor': 'middle' }, t('cl.clients'))
      : svg('text', { x: x + 50, y: y + 4, 'text-anchor': 'start' }, t('cl.clients'))))
  if (c.vip) {
    const v = L.vip
    shapes.append(svg('g', { class: 'vip' },
      svg('rect', { x: v.x - 70, y: v.y - 21, width: 140, height: 42, rx: 21 }),
      svg('text', { class: 'name', x: v.x, y: v.y + 5.5, 'text-anchor': 'middle' }, c.vip),
      L.wide ? svg('text', { x: v.x, y: v.y + 46, 'text-anchor': 'middle' }, t('cl.vip'))
        : svg('text', { x: v.x + 82, y: v.y + 5 }, t('cl.vip'))))
  }
  for (const [m, p] of at) shapes.append(machine(m, p, c))
  pic.append(lines, shapes)

  // The active machine changed: lightning strikes the new one.
  if (struck && active && !calm.matches) {
    const p = at.get(active), top = p.y - p.r
    pic.append(svg('polyline', { class: 'strike', points: `${p.x + 34},0 ${p.x + 4},${top * .42} ${p.x + 24},${top * .46} ${p.x},${top}` }))
  }
  return pic
}

// The small picture for the home screen: only who is there and who is active.
function clusterMini(c) {
  const step = 46, W = c.members.length * step
  const pic = svg('svg', { class: 'cluster-picture mini', viewBox: `0 0 ${W} 44`, width: W, height: 44, 'aria-hidden': 'true' })
  c.members.forEach((m, i) => {
    const x = i * step + 22, state = memberState(m, c)
    if (i) pic.append(svg('path', { class: 'join', d: `M${x - step + 18} 22H${x - 18}` }))
    pic.append(svg('g', { class: 'machine ' + state }, svg('polygon', { class: 'body', points: hexagon(x, 22, 18) }),
      m.role === 'witness' ? svg('path', { class: 'sign line', d: `M${x - 6} 23l4 4 8-9` })
        : svg('use', { class: 'sign', href: '#i-glyph', x: x - 9, y: 13, width: 18, height: 18 })))
  })
  return pic
}
