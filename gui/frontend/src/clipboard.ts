import { Clipboard } from '@wailsio/runtime'

/** Best-effort clipboard write: async Clipboard API, then Wails' native
 *  clipboard (WebView2 can deny the async API without a permission
 *  grant), then a textarea + execCommand fallback. Returns whether the
 *  copy landed. */
export async function copyText(s: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(s)
    return true
  } catch {
    // fall through to the native bridge
  }
  try {
    await Clipboard.SetText(s)
    return true
  } catch {
    // fall through to execCommand
  }
  try {
    const ta = document.createElement('textarea')
    ta.value = s
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    return ok
  } catch {
    return false
  }
}

/** Best-effort clipboard read for one-click key paste. Prefers Wails'
 *  native clipboard (WebView2 often denies navigator.clipboard.readText)
 *  and falls back to the async Clipboard API in browser/dev mode.
 *  Returns an empty string when the clipboard is unreadable. */
export async function readText(): Promise<string> {
  try {
    const text = await Clipboard.Text()
    if (typeof text === 'string') return text
  } catch {
    // Browser/dev mode or runtime refused: try the Web API below.
  }
  try {
    return await navigator.clipboard.readText()
  } catch {
    return ''
  }
}
