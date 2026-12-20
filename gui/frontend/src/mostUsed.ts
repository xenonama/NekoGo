// Shared "most used" window for the Servers rail. The tray menu builds the
// same 25 rows from gui/most_used.go, so the comparator below must stay in
// sync with rankProfilesByUsage there.
import type { Profile } from './types'

/** Mirrors trayServerCap in gui/tray.go. */
export const MOST_USED_LIMIT = 25

/** Successful connects first, then the most recent connect, then name
 *  (case-insensitive), then ID for a stable tie-break. */
export function compareMostUsed(a: Profile, b: Profile): number {
  const ca = a.connectCount ?? 0
  const cb = b.connectCount ?? 0
  if (ca !== cb) return cb - ca
  const la = connectedAtMillis(a.lastConnectedAt)
  const lb = connectedAtMillis(b.lastConnectedAt)
  if (la !== lb) return lb - la
  const an = a.name.toLowerCase()
  const bn = b.name.toLowerCase()
  if (an !== bn) return an < bn ? -1 : 1
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0
}

/** RFC3339 stamps may carry a local offset (backend) or Z (local mirror),
 *  so compare instants, not strings. Empty/unparsable sorts as zero. */
function connectedAtMillis(s?: string): number {
  if (!s) return 0
  const t = Date.parse(s)
  return Number.isNaN(t) ? 0 : t
}

export function rankProfilesByUsage(profiles: Profile[]): Profile[] {
  return [...profiles].sort(compareMostUsed)
}

/** The top `limit` rows by usage, always keeping the selected profile
 *  visible by swapping it in for the last row (same rule as the tray). */
export function mostUsedProfiles(
  profiles: Profile[],
  activeId: string,
  limit = MOST_USED_LIMIT,
): Profile[] {
  const ranked = rankProfilesByUsage(profiles)
  if (limit <= 0 || ranked.length <= limit) return ranked
  const rows = ranked.slice(0, limit)
  if (activeId && !rows.some((p) => p.id === activeId)) {
    const active = ranked.slice(limit).find((p) => p.id === activeId)
    if (active) rows[limit - 1] = active
  }
  return rows
}
