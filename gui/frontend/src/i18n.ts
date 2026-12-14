/* Small DOM-level UI localizer.
 *
 * The UI was written with hardcoded English copy. Rather than retemplate
 * every component, this module swaps exact English strings in text nodes
 * and a few display attributes for their Farsi equivalents, and restores
 * them when the locale flips back. Unknown strings (user data, profile
 * names, URLs, interpolated numbers, logs) are left untouched, so the
 * fallback is always the original English.
 *
 * Originals are remembered per node in WeakMaps: the UI is often
 * re-rendered with different numbers ("Total: 3"), and remembering the
 * English we replaced restores it exactly, with no reverse dictionary.
 *
 * It is intentionally dependency-free and reversible: a MutationObserver
 * re-translates nodes Vue renders after a locale change (tab switches,
 * menus, mode changes) without any component needing to know about i18n.
 */
import { fa, faDynamic } from './locales/fa'

export type Locale = 'en' | 'fa'

let locale: Locale = 'en'
let observer: MutationObserver | null = null

/** English text/attribute values we replaced, per live DOM node. */
const textOriginals = new WeakMap<Text, string>()
const attrOriginals = new WeakMap<Element, Map<string, string>>()

const ATTRS = ['title', 'placeholder', 'aria-label', 'alt'] as const

/** Text inside these surfaces is data/code/log content, never UI copy. */
const SKIP_TEXT = [
  '[data-no-i18n]',
  'script',
  'style',
  'noscript',
  'pre',
  'code',
  'textarea',
  '.logbox',
  '.nb-log',
  '.nb-json',
  '.nb-json-error',
  '.nb-raw',
  '.nb-mono',
  '.mono',
  '.selectable',
  '.nb-srv',
  '.nb-px-name',
  '.nb-px-sub',
  '.nb-px-addr',
  '.nb-px-group-name',
  '.nb-sub-name',
  '.nb-sub-url',
  '.nb-sub-note',
  '.nb-conn-server .name',
].join(',')

/** Attributes on these surfaces describe user data, not UI actions. */
const SKIP_ATTR = [
  '[data-no-i18n]',
  'pre',
  'code',
  '.logbox',
  '.nb-json',
  '.nb-raw',
  '.nb-px-name',
  '.nb-px-sub',
  '.nb-sub-name',
  '.nb-sub-url',
  '.nb-sub-note',
].join(',')

function normalize(text: string): string {
  return text.replace(/\s+/g, ' ').trim()
}

/** English -> Farsi, exact key first then the interpolated-label rules. */
function toFarsi(text: string): string | undefined {
  if (!text) return undefined
  const exact = fa[text]
  if (exact !== undefined) return exact
  for (const [pattern, out] of faDynamic) {
    const m = pattern.exec(text)
    if (m) return out.replace(/\$(\d)/g, (_, i: string) => m[Number(i)] ?? '')
  }
  return undefined
}

function translateTextNode(node: Text) {
  const parent = node.parentElement
  if (!parent || parent.closest(SKIP_TEXT)) return
  const raw = node.data
  if (!raw || !/\S/.test(raw)) return

  if (locale === 'en') {
    const original = textOriginals.get(node)
    if (original !== undefined && raw !== original) node.data = original
    return
  }

  const lead = raw.match(/^\s*/)?.[0] ?? ''
  const trail = raw.match(/\s*$/)?.[0] ?? ''
  const core = raw.slice(lead.length, raw.length - trail.length)
  const target = toFarsi(normalize(core))
  if (!target) return
  const next = lead + target + trail
  if (next === raw) return
  textOriginals.set(node, raw)
  node.data = next
}

function translateAttrs(el: Element) {
  if (el.closest(SKIP_ATTR)) return
  for (const name of ATTRS) {
    const value = el.getAttribute(name)
    if (!value) continue

    if (locale === 'en') {
      const stored = attrOriginals.get(el)?.get(name)
      if (stored !== undefined && stored !== value) el.setAttribute(name, stored)
      continue
    }

    const target = toFarsi(normalize(value))
    if (!target || target === value) continue
    let stored = attrOriginals.get(el)
    if (!stored) {
      stored = new Map()
      attrOriginals.set(el, stored)
    }
    stored.set(name, value)
    el.setAttribute(name, target)
  }
}

function translateElement(el: Element) {
  translateAttrs(el)
  for (const child of Array.from(el.childNodes)) {
    if (child.nodeType === Node.TEXT_NODE) translateTextNode(child as Text)
    else if (child.nodeType === Node.ELEMENT_NODE) translateElement(child as Element)
  }
}

/** Translate one batch of mutation records.
 *
 *  Our own writes (node.data, setAttribute) also queue mutation records.
 *  Left connected, the observer would see them as new work and could ping
 *  back and forth with Vue renders. Disconnecting for the duration of the
 *  batch drops the records our writes produce; the queue is empty again by
 *  the time we re-observe. */
function flushRecords(records: MutationRecord[]) {
  const roots = new Set<Element>()
  const texts = new Set<Text>()
  for (const record of records) {
    if (record.type === 'characterData') {
      texts.add(record.target as Text)
    } else if (record.type === 'attributes' && record.target instanceof Element) {
      translateAttrs(record.target)
    } else if (record.type === 'childList') {
      for (const node of Array.from(record.addedNodes)) {
        if (node.nodeType === Node.TEXT_NODE) texts.add(node as Text)
        else if (node.nodeType === Node.ELEMENT_NODE) roots.add(node as Element)
      }
    }
  }
  // A parent mutation already covers its freshly added children.
  for (const el of roots) {
    for (const other of roots) {
      if (other !== el && other.contains(el)) {
        roots.delete(el)
        break
      }
    }
  }
  for (const el of roots) translateElement(el)
  for (const node of texts) {
    if (node.isConnected) translateTextNode(node)
  }
}

function observe() {
  observer?.observe(document.body, {
    childList: true,
    subtree: true,
    characterData: true,
    attributes: true,
    attributeFilter: [...ATTRS],
  })
}

function startObserver() {
  if (!observer && typeof MutationObserver !== 'undefined') {
    observer = new MutationObserver((records) => {
      // Our own mutations are dropped by disconnecting before we write.
      observer?.disconnect()
      try {
        flushRecords(records)
      } finally {
        observe()
      }
    })
  }
  observe()
}

/** Apply a saved/stored language value ("fa" selects Farsi, anything
 *  else falls back to English) and translate what is already mounted.
 *
 *  `persianLeftToRight` keeps the shell LTR while Persian copy is shown;
 *  false mirrors the document to RTL. It has no effect on English. */
export function applyLocale(value: string | undefined, persianLeftToRight = true) {
  locale = value === 'fa' ? 'fa' : 'en'
  const root = document.documentElement
  const rtl = locale === 'fa' && !persianLeftToRight
  root.lang = locale
  // English keeps the document exactly as before (no dir attribute);
  // Persian sets an explicit direction so the shell can mirror or not.
  if (locale === 'fa') root.dir = rtl ? 'rtl' : 'ltr'
  else root.removeAttribute('dir')
  root.classList.toggle('nb-locale-fa', locale === 'fa')
  // English needs no observer: Vue renders English natively, and running
  // the dictionary over user content would be both wasteful and risky.
  observer?.disconnect()
  observer = null
  if (document.body) translateElement(document.body)
  if (locale === 'fa') startObserver()
}

/** Programmatic lookup for future code that needs the same dictionary. */
export function t(english: string): string {
  return locale === 'fa' ? fa[english] ?? english : english
}
