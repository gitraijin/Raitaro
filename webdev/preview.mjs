#!/usr/bin/env node
// The web desktop without a node: the real files from node/internal/server/web
// plus a simulated API (sim.js) with a cluster, app installs and failures. The
// simulation is only added here, it is never part of raitarod.
//
//   webdev/preview.mjs            check the texts, serve http://127.0.0.1:8097
//   webdev/preview.mjs --out DIR  check the texts, write static files to DIR
//
// While serving, files are read from disk on every request: edit, reload.
import { cpSync, existsSync, mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { dirname, extname, join, normalize } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url)), root = join(here, '..')
const web = join(root, 'node/internal/server/web')

// Every text in every language, and every key the scripts use.
function check() {
  const read = f => readFileSync(join(web, f), 'utf8')
  const more = readdirSync(join(web, 'lang')).map(f => read('lang/' + f))
  const texts = new Function([read('i18n.js'), read('i18n-desk.js'), ...more, 'return { I18N, DESK, DESK_LANGS, LANG_NAMES }'].join('\n;'))()
  const bad = [], vars = s => (s.match(/\{\w+\}/g) || []).sort().join()
  for (const [key, list] of Object.entries(texts.DESK)) if (list.length !== texts.DESK_LANGS.length) bad.push(`${key}: ${list.length} languages`)
  if (Object.keys(texts.LANG_NAMES).sort().join() !== Object.keys(texts.I18N).sort().join()) bad.push('the languages of LANG_NAMES and of the texts differ')
  for (const [l, all] of Object.entries(texts.I18N)) {
    for (const key of Object.keys(all)) if (!texts.I18N.en[key]) bad.push(`${l}: ${key} is not used any more`)
    for (const [key, en] of Object.entries(texts.I18N.en)) {
      if (!all[key]) bad.push(`${l}: ${key} is missing`)
      else if (vars(all[key]) !== vars(en)) bad.push(`${l}: ${key} has other {variables}`)
    }
  }
  const code = ['app.js', 'desk.js', 'layout.js', 'gate/gate.js', 'cluster.js', 'resources.js', 'signin.js', 'storage.js', 'backup.js', 'update.js', 'bitcoin.js', 'lightning.js', 'find.js', 'terminal/terminal.js'].map(read).join('\n')
  const used = [...code.matchAll(/\bt\('([^']+)'[,)]/g), ...read('index.html').matchAll(/data-i18n="([^"]+)"/g)].map(m => m[1])
  for (const key of new Set(used)) if (!texts.I18N.en[key]) bad.push(`no text for ${key}`)
  // Every app of ours has a line of its own, every right a sentence.
  for (const a of catalog()) {
    if (a.author !== 'RaijinHub' && !a.id.includes('blockclock') && !texts.I18N.en['app.' + a.id]) bad.push(`no text for app ${a.id}`)
    for (const n of a.needs) if (a.added && !texts.I18N.en['grant.' + n]) bad.push(`no text for grant ${n}`)
  }
  for (const p of ['bell.done.install', 'bell.done.update', 'bell.done.move']) if (!texts.I18N.en[p]) bad.push(`no text for ${p}`)
  // All scripts of the page share one scope: the same name twice stops the second file.
  try { new Function([...read('index.html').matchAll(/<script src="([^"]+)"/g)].map(m => read(m[1])).join('\n;')) } catch (e) { bad.push(`the scripts together: ${e.message}`) }
  if (bad.length) { console.error(bad.join('\n')); process.exit(1) }
  console.log(`${Object.keys(texts.I18N.en).length} texts in ${Object.keys(texts.I18N).length} languages`)
}

// The catalog comes from the real manifests.
function catalog() {
  return [join(root, 'apps'), join(root, 'store'), join(root, 'examples')].flatMap(dir => readdirSync(dir).filter(id => existsSync(join(dir, id, 'app.yml'))).map(id => {
    const yml = readFileSync(join(dir, id, 'app.yml'), 'utf8')
    const value = k => (yml.match(new RegExp(`^${k}:(.*)$`, 'm'))?.[1] || '').replace(/ #.*/, '').trim()
    const list = k => value(k).split(/[[\], ]+/).filter(Boolean)
    const icon = join(dir, id, 'icon.svg')
    return {
      ...existsSync(icon) && { added: true, shipped: dir.endsWith('store'), author: value('author'), icon: 'data:image/svg+xml,' + encodeURIComponent(readFileSync(icon, 'utf8')) },
      id, cluster: value('cluster'), name: value('name'), version: value('version'), description: value('description'), needs: list('needs'),
      user: value('login') || undefined, password: value('login') !== '', allow: [],
      open: value('open').replace(/\$\{[^}]*\}/, 'thunderhub.example.com'),
      ports: [...yml.matchAll(/port:\s*(\d+).*?name:\s*([\w-]+).*?access:\s*\[([^\]]*)\]/g)].map(m => ({ port: +m[1], name: m[2], access: m[3].split(/,\s*/) })),
      asks: list('asks').map(n => ({ name: n.replace('?', ''), optional: n.endsWith('?'), set: false })),
    }
  }))
}
const page = () => readFileSync(join(web, 'index.html'), 'utf8')
  .replace('<script src="i18n.js">', '<script src="sim-apps.js"></script>\n<script src="sim.js"></script>\n<script src="i18n.js">')
  .replace('</head>', '<link rel="stylesheet" href="sim.css">\n</head>')
const apps = () => `const SIM_APPS = ${JSON.stringify(catalog(), null, 1)}\n`

check()
const out = process.argv[2] === '--out' && process.argv[3]
if (out) {
  // Only ever replace a folder this script made.
  if (existsSync(out) && !existsSync(join(out, 'sim.js'))) { console.error(`${out} exists and is not a preview`); process.exit(1) }
  rmSync(out, { recursive: true, force: true })
  mkdirSync(out, { recursive: true })
  cpSync(web, out, { recursive: true })
  for (const f of ['sim.js', 'sim.css']) cpSync(join(here, f), join(out, f))
  writeFileSync(join(out, 'index.html'), page())
  writeFileSync(join(out, 'sim-apps.js'), apps())
  console.log(`wrote ${out}`)
} else {
  const types = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.woff2': 'font/woff2' }
  // the same policy as raitarod's, so what breaks there breaks here
  const csp = readFileSync(join(root, 'node/internal/server/server.go'), 'utf8')
    .match(/"Content-Security-Policy", "([^"]*script-src.+)"\)/)[1].replace('"+style+"', "'self'")
  const port = +(process.env.PORT || 8097)
  createServer((req, res) => {
    const path = normalize(decodeURIComponent(new URL(req.url, 'http://x').pathname))
    const name = path === '/' ? '/index.html' : path
    try {
      const body = name === '/index.html' ? page() : name === '/sim-apps.js' ? apps()
        : readFileSync(join(name.startsWith('/sim.') ? here : web, name))
      res.writeHead(200, { 'Content-Type': (types[extname(name)] || 'text/plain') + '; charset=utf-8', 'Content-Security-Policy': csp, 'Cache-Control': 'no-store' })
      res.end(body)
    } catch { res.writeHead(404).end() }
  }).listen(port, '127.0.0.1', () => console.log(`http://127.0.0.1:${port}`))
}
