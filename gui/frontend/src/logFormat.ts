// Structured rendering for connect summary log lines. The backend logs
// "Aether connect: <bind> -> <endpoint> [(-> <inner>)] (<protocol>)
// sni=... scan=... obf=... ip=..." once the engine is serving, and
// "SNI spoofing connected with sni: <sni> ip: <ip>" once the spoof
// engine is up. This splits those lines into colored segments while
// keeping the exact text (search, copy and the plain message string
// stay untouched).

export interface LogSegment {
  text: string
  cls: string
}

const CONNECT_PREFIX = 'Aether connect:'
const SNI_CONNECT_PREFIX = 'SNI spoofing connected with'

const SETTING_CLASS: Record<string, string> = {
  sni: 'lcon-sni',
  scan: 'lcon-scan',
  obf: 'lcon-obf',
  ip: 'lcon-ip',
}

function parseAetherConnect(message: string): LogSegment[] | null {
  const rest = message.slice(CONNECT_PREFIX.length)
  if (rest !== '' && !/^\s/.test(rest)) return null
  const segments: LogSegment[] = [{ text: CONNECT_PREFIX, cls: 'lcon-label' }]
  let afterArrow = false
  let sawProtocol = false
  for (const token of rest.match(/\s+|\S+/g) ?? []) {
    if (/^\s+$/.test(token)) {
      segments.push({ text: token, cls: '' })
      continue
    }
    if (token === '->') {
      afterArrow = true
      segments.push({ text: token, cls: 'lcon-arrow' })
      continue
    }
    if (/^\([a-z0-9/_-]+\)$/i.test(token)) {
      sawProtocol = true
      segments.push({ text: token, cls: 'lcon-proto' })
      continue
    }
    const eq = token.indexOf('=')
    if (eq > 0) {
      const key = token.slice(0, eq)
      segments.push({ text: key, cls: 'lcon-key' })
      segments.push({ text: '=', cls: 'lcon-eq' })
      segments.push({ text: token.slice(eq + 1), cls: SETTING_CLASS[key] ?? 'lcon-value' })
      continue
    }
    if (!sawProtocol) {
      segments.push({ text: token, cls: afterArrow ? 'lcon-endpoint' : 'lcon-bind' })
      continue
    }
    segments.push({ text: token, cls: 'lcon-value' })
  }
  return segments
}

function parseSniConnect(message: string): LogSegment[] | null {
  const rest = message.slice(SNI_CONNECT_PREFIX.length)
  if (rest !== '' && !/^\s/.test(rest)) return null
  const segments: LogSegment[] = [{ text: SNI_CONNECT_PREFIX, cls: 'lcon-label' }]
  let valueClass: string | null = null
  for (const token of rest.match(/\s+|\S+/g) ?? []) {
    if (/^\s+$/.test(token)) {
      segments.push({ text: token, cls: '' })
      continue
    }
    if (valueClass !== null) {
      segments.push({ text: token, cls: valueClass })
      valueClass = null
      continue
    }
    const key = token.toLowerCase()
    if (key === 'sni:' || key === 'ip:') {
      segments.push({ text: token, cls: 'lcon-key' })
      valueClass = key === 'sni:' ? 'lcon-sni' : 'lcon-ip'
      continue
    }
    segments.push({ text: token, cls: 'lcon-value' })
  }
  return segments
}

export function parseLogSegments(message: string): LogSegment[] | null {
  if (message.startsWith(CONNECT_PREFIX)) return parseAetherConnect(message)
  if (message.startsWith(SNI_CONNECT_PREFIX)) return parseSniConnect(message)
  return null
}
