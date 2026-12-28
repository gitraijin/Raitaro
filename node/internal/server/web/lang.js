'use strict'
// Which language, for every page of ours. en de es fr it ja pt ru zh are in
// i18n.js and i18n-desk.js; each other one is a file in lang/ of its own,
// loaded only where it is used.
const LANG_FILES = new URL('lang/', document.currentScript.src)
function detectLang() {
  const nav = (navigator.language || 'en').split('-')[0].toLowerCase()
  return [localStorage.getItem('raitaro-lang'), nav].find(l => l && Object.hasOwn(LANG_NAMES, l)) || 'en'
}
function loadLang(code) {
  if (I18N[code]) return Promise.resolve()
  return new Promise((done, failed) => {
    const s = document.createElement('script')
    s.src = new URL(code + '.js', LANG_FILES)
    s.onload = () => done()
    s.onerror = () => { s.remove(); failed(new Error('err.offline')) }
    document.head.append(s)
  })
}
// Written into the page, so it is there before the next script runs.
if (!I18N[detectLang()]) document.write(`<script src="${new URL(detectLang() + '.js', LANG_FILES)}"></` + 'script>')
