<!-- Connection hero: status pill + power ring + current server +
     one clear Connect/Disconnect button. The old giant gray circle
     had near-zero contrast and no explicit action; the state now
     reads at a glance in both themes. -->
<template>
  <div class="nb-card nb-conn" :class="running ? 'is-on' : 'is-off'">
    <div class="nb-conn-top">
      <button
        class="nb-power-btn"
        :class="{ on: running }"
        :disabled="btnDisabled"
        :title="connectTitle"
        @click="toggle"
      >
        <Icon name="power" :size="44" />
      </button>
      <div class="nb-conn-meta">
        <span class="nb-pill" :class="pillClass">{{ pillText }}</span>
        <span v-if="current" class="nb-conn-server">
          <span class="nb-flag">{{ flagEmoji(current.countryCode) }}</span>
          <span class="meta">
            <span class="name">{{ current.name }}</span>
            <span class="city">{{ current.city }}</span>
          </span>
        </span>
        <span v-else class="muted">No server selected — add one in Proxies.</span>
      </div>
      <div class="nb-conn-aside">
        <span
          v-if="showTimer"
          class="nb-conn-timer"
          :class="{ live: timerActive }"
          title="Connection duration"
        >
          <Icon name="clock" :size="14" />
          <span class="nb-conn-timer-text">{{ durationText }}</span>
        </span>
        <div class="nb-conn-rates">
          <template v-if="current && !apiDown">
            <span class="nb-speed down">↓ {{ downText }}</span>
            <span class="nb-speed up">↑ {{ upText }}</span>
          </template>
          <span v-else-if="apiDown" class="nb-speed api-down">API down</span>
        </div>
      </div>
    </div>
    <!-- Live traffic: the card's own instantaneous rates, above the
         Connect/Disconnect action and below the duration. Distinct from
         the large Traffic Overview, which keeps the long history. -->
    <div
      v-if="showLiveTraffic"
      class="nb-live"
      :class="{ waiting: connection.connecting, stalled: liveUnavailable }"
    >
      <div class="nb-live-sec down">
        <div class="nb-live-head">
          <span class="nb-live-ico"><Icon name="download" :size="15" /></span>
          <span class="nb-live-label">Download</span>
          <span class="nb-live-rate">{{ liveDownText }}</span>
        </div>
        <svg class="nb-spark" viewBox="0 0 120 32" preserveAspectRatio="none" aria-hidden="true">
          <path class="nb-spark-line" :d="downPath" />
        </svg>
      </div>
      <div class="nb-live-sec up">
        <div class="nb-live-head">
          <span class="nb-live-ico"><Icon name="upload" :size="15" /></span>
          <span class="nb-live-label">Upload</span>
          <span class="nb-live-rate">{{ liveUpText }}</span>
        </div>
        <svg class="nb-spark" viewBox="0 0 120 32" preserveAspectRatio="none" aria-hidden="true">
          <path class="nb-spark-line" :d="upPath" />
        </svg>
      </div>
    </div>
    <button
      class="nb-connect-btn"
      :class="{ 'is-on': running, 'is-cancel': connecting }"
      :disabled="btnDisabled"
      @click="toggle"
    >
      <span class="nb-connect-ico">
        <Icon :name="connecting ? 'x' : running ? 'power' : 'bolt'" :size="18" />
      </span>
      <span class="nb-connect-label">{{ connectLabel }}</span>
      <span v-if="running && !connecting" class="nb-connect-dot" aria-hidden="true" />
    </button>
    <button
      v-if="reconnectVisible()"
      class="nb-act nb-act--ghost nb-conn-reconnect"
      :disabled="btnDisabled"
      :title="reconnectTitle"
      @click="reconnect"
    >
      <Icon name="refresh" :size="14" />
      Reconnect
    </button>
    <div v-if="torBootVisible" class="nb-conn-tor" role="status">
      <div class="nb-conn-tor-row">
        <span class="nb-conn-tor-label">{{ torBootLabel }}</span>
        <span v-if="torBootCold" class="muted">first fetch can take up to {{ torBootBudgetMin }} minutes</span>
      </div>
      <div class="nb-conn-tor-track" aria-hidden="true">
        <span class="nb-conn-tor-fill" :style="{ width: torBootPct + '%' }" />
      </div>
    </div>
    <div v-if="connection.fault" class="nb-conn-err">{{ connection.fault }}</div>
    <div v-else-if="connection.error" class="nb-conn-err">{{ connection.error }}</div>
    <!-- Feature 48: where the last Connect spent its time (preparation
         overlaps the orphan-scan wait, then engine start and mode sync). -->
    <details v-if="stageTrace" class="nb-conn-stages">
      <summary>
        Last connect: {{ stageTrace.totalMs }} ms<template v-if="stageTrace.overlappedMs"> · {{ stageTrace.overlappedMs }} ms overlapped</template>
      </summary>
      <div v-for="st in stageTrace.stages" :key="st.name + ':' + st.startMs" class="nb-stage-row">
        <span class="nb-stage-name">{{ st.name.replace(/_/g, ' ') }}</span>
        <span class="muted">+{{ st.startMs }} ms · took {{ st.durationMs }} ms<template v-if="st.overlapped"> · overlapped</template></span>
      </div>
      <div v-if="stageTrace.error" class="nb-json-error">{{ stageTrace.error }}</div>
    </details>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import Icon from './Icon.vue'
import { useConnectionStore } from '../stores/connection'
import { useProfilesStore } from '../stores/profiles'
import { useSettingsStore } from '../stores/settings'
import { flagEmoji, formatRate } from '../data/servers'
import { profileEndpointLabel } from '../aether'
import { backend } from '../api'
import type { ConnectTrace } from '../types'

const connection = useConnectionStore()
const profiles = useProfilesStore()
const settings = useSettingsStore()

const running = computed(() => connection.status.running)
// switching covers the selection IPC that runs BEFORE the store sets its
// busy flag: without it the button stayed enabled for that whole window
// and a second click re-entered toggle and raced the first connect.
const switching = ref(false)
const connectDisabled = computed(() => switching.value || connection.busy || connection.connectBusy)
// Core process alive but stats API unreachable: counters are stale, so
// show "API down" instead of misleading rates.
const apiDown = computed(() => connection.stats.apiDown === true)

const pillText = computed(() =>
  connection.connectBusy ? 'Connecting' : running.value ? 'Connected' : 'Disconnected',
)
const pillClass = computed(() =>
  connection.connectBusy ? 'is-busy' : running.value ? 'is-on' : 'is-off',
)

// Resolve the selected server from real backend profiles only. While a
// core runs, the RUNNING profile is shown: the rail lets the selection
// move without reconnecting, and the card used to label that selection
// "Connected" while the rates and the disconnect action belonged to the
// live profile.
const current = computed(() => {
  const runningID = running.value ? connection.status.profileId : ''
  const id = runningID || settings.settings.activeProfileId || profiles.profiles[0]?.id
  const p = profiles.profiles.find((x) => x.id === id)
  if (!p) return null
  return { id: p.id, name: p.name, city: profileEndpointLabel(p), countryCode: p.countryCode ?? '' }
})

// The hero button and the power ring are one action, and while a connect is
// in flight that action is Cancel. Only the abort's own round-trip disables
// them: a connect can take half a minute (Aether waits 30s for a usable
// port, a Psiphon-fronted chain 120s for its tunnel) and the button that
// used to grey out for all of it is the one the user reaches for.
const connecting = computed(() => connection.connecting)
const btnDisabled = computed(() =>
  connecting.value
    ? connection.cancelling
    : connectDisabled.value || (!running.value && !current.value),
)
const connectLabel = computed(() =>
  connecting.value
    ? connection.cancelling ? 'Cancelling…' : 'Cancel'
    : running.value ? 'Disconnect' : 'Connect',
)
const connectTitle = computed(() =>
  connecting.value
    ? connection.cancelling ? 'Cancelling…' : 'Cancel the connect in flight'
    : running.value ? 'Disconnect' : 'Connect',
)

// Tor bootstrap progress: both Tor clients (standalone tor.exe and
// aether's arti) can spend minutes fetching a directory on a cold start.
// The backend reports the live percentage and that run's readiness budget
// while the Tor child is up; showing them here keeps a slow connect from
// looking stuck behind a bare Connecting pill.
const torBootPct = computed(() => {
  const raw = Number(connection.status.torBootPct ?? 0)
  return Number.isFinite(raw) ? Math.min(100, Math.max(0, Math.round(raw))) : 0
})
const torBootBudgetSec = computed(() => {
  const raw = Number(connection.status.torBootBudgetSec ?? 0)
  return Number.isFinite(raw) && raw > 0 ? raw : 0
})
const torBootVisible = computed(
  () => connecting.value && torBootBudgetSec.value > 0 && torBootPct.value < 100,
)
const torBootLabel = computed(() =>
  torBootPct.value > 0 ? `Tor bootstrap: ${torBootPct.value}%` : 'Starting Tor bootstrap…',
)
const torBootBudgetMin = computed(() => Math.max(1, Math.round(torBootBudgetSec.value / 60)))
const torBootCold = computed(() => torBootBudgetSec.value >= 600)

// The Reconnect mode (Chain tab, in advanced mode) decides both whether
// this button exists and when it shows. "off" removes it. "restart" is
// the tunnel control it has always been, so it needs a tunnel. "sticky"
// sits below Connect whatever the state, because what it promises is
// about the NEXT connect (reuse the chain's last exit hop), not the
// current one — pressing it while disconnected is a plain connect
// through the same call, which is exactly what the button was for.
const reconnectMode = computed(() => settings.settings.reconnectMode || 'restart')

function reconnectVisible(): boolean {
  if (reconnectMode.value === 'off') return false
  if (reconnectMode.value === 'sticky') return !connecting.value
  return running.value && !connecting.value
}

const reconnectTitle = computed(() =>
  reconnectMode.value === 'sticky'
    ? 'Restart the tunnel on the same server, keeping the chain’s last exit hop'
    : 'Restart the tunnel on the same server',
)

// --- Connection duration -------------------------------------------------
// Both extras are individually switchable in Settings → Appearance; an
// absent value keeps the historical on default.
const showTimer = computed(() => settings.settings.showConnectionTimer !== false)
const showLiveTraffic = computed(() => settings.settings.showLiveTraffic !== false)

// A local one-second tick keeps HH:MM:SS moving even when consecutive
// status polls return the same values. The number itself is always
// derived from the backend's successful-connect timestamp.
const nowTick = ref(Date.now())
let clockTimer: number | undefined
// Only used when the backend reports a running core without a timestamp
// (e.g. a stale first poll after an app upgrade); it is never an
// incrementing counter and it resets with the tunnel.
let fallbackStart = 0

const connectedAt = computed(() => {
  const raw = Number(connection.status.connectedAt ?? 0)
  return Number.isFinite(raw) && raw > 0 ? raw : 0
})
const timerActive = computed(() => running.value && !connection.busy && !connection.connecting)
const clockNeeded = computed(() => timerActive.value && (showTimer.value || showLiveTraffic.value))
const durationSeconds = computed(() => {
  if (!timerActive.value) return 0
  const start = connectedAt.value || fallbackStart
  if (!start) return 0
  return Math.max(0, Math.floor((nowTick.value - start) / 1000))
})
const durationText = computed(() => {
  const total = durationSeconds.value
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = total % 60
  return `${pad2(h)}:${pad2(m)}:${pad2(s)}`
})

function pad2(n: number): string {
  return n < 10 ? `0${n}` : String(n)
}

function tickClock() {
  nowTick.value = Date.now()
}

function stopClock() {
  if (clockTimer !== undefined) {
    window.clearInterval(clockTimer)
    clockTimer = undefined
  }
}

watch(
  clockNeeded,
  (on) => {
    stopClock()
    tickClock()
    if (on) clockTimer = window.setInterval(tickClock, 1000)
  },
  { immediate: true },
)
onUnmounted(stopClock)

// --- Live traffic --------------------------------------------------------
// Rates come from the backend's cumulative byte counters, divided by the
// real elapsed time between samples. 60 samples ≈ the last minute.
const MAX_SAMPLES = 60
const downRate = ref(0)
const upRate = ref(0)
const downSamples = ref<number[]>([])
const upSamples = ref<number[]>([])
// Consecutive ticks with no movement while running; after two, the
// top-right summary shows the cumulative total instead of "0 B/s".
const stallTicks = ref(0)
// -1 means "no baseline yet": the next sampleRates() tick only records it.
let prevDown = -1
let prevUp = -1
let prevAt = 0

// A failed getStats() leaves the previous counters in place, so the store
// stamp is what tells a live reading from a frozen one. Without this the
// card would keep showing the last rate after the stats API went away.
const statsStale = computed(
  () => running.value && (!connection.statsAt || nowTick.value - connection.statsAt > 2500),
)
const liveUnavailable = computed(
  () => running.value && !connection.connecting && (apiDown.value || statsStale.value),
)
const liveActive = computed(
  () => running.value && !connection.busy && !connection.connecting && !liveUnavailable.value,
)

function resetLiveSeries() {
  downRate.value = 0
  upRate.value = 0
  stallTicks.value = 0
  downSamples.value = []
  upSamples.value = []
  prevDown = -1
  prevUp = -1
  prevAt = 0
}

function sampleRates() {
  const d = connection.stats.downlink ?? 0
  const u = connection.stats.uplink ?? 0
  const now = Date.now()
  if (liveActive.value && prevDown >= 0 && prevAt > 0) {
    // Actual elapsed time, not a fixed 1 s assumption: the poller can
    // slip or coalesce, and dividing by the real gap keeps the rate
    // honest.
    const dt = Math.max(0.25, (now - prevAt) / 1000)
    const dd = Math.max(0, d - prevDown)
    const du = Math.max(0, u - prevUp)
    stallTicks.value = dd === 0 && du === 0 ? stallTicks.value + 1 : 0
    downRate.value = dd / dt
    upRate.value = du / dt
    downSamples.value = [...downSamples.value, downRate.value].slice(-MAX_SAMPLES)
    upSamples.value = [...upSamples.value, upRate.value].slice(-MAX_SAMPLES)
  } else if (liveActive.value) {
    stallTicks.value = 0
  }
  if (liveActive.value) {
    prevDown = d
    prevUp = u
    prevAt = now
  }
}

const stalled = computed(() => liveActive.value && stallTicks.value >= 2)
const downText = computed(() =>
  stalled.value
    ? formatBytes(connection.stats.downlink ?? 0)
    : `${formatRate(downRate.value)} (${formatBytes(connection.stats.downlink ?? 0)})`,
)
const upText = computed(() =>
  stalled.value
    ? formatBytes(connection.stats.uplink ?? 0)
    : `${formatRate(upRate.value)} (${formatBytes(connection.stats.uplink ?? 0)})`,
)
const liveDownText = computed(() => liveRateText(downRate.value))
const liveUpText = computed(() => liveRateText(upRate.value))

function liveRateText(rate: number): string {
  if (connection.connecting) return 'Waiting…'
  if (!running.value) return '0 B/s'
  if (liveUnavailable.value) return '—'
  return formatRate(rate)
}

// Smooth right-aligned sparkline over a fixed 60-slot window.
const SPARK_W = 120
const SPARK_H = 32

function sparkPath(series: number[]): string {
  const base = SPARK_H - 3
  if (series.length === 0) return `M 0 ${base} L ${SPARK_W} ${base}`
  const n = series.length
  const max = Math.max(1, ...series)
  const step = SPARK_W / (MAX_SAMPLES - 1)
  const startX = SPARK_W - (n - 1) * step
  const pts = series.map((v, i) => {
    const x = startX + i * step
    const y = base - (v / max) * (SPARK_H - 8)
    return [x, y] as const
  })
  if (pts.length === 1) {
    const [x, y] = pts[0]
    return `M ${x.toFixed(1)} ${y.toFixed(1)} L ${Math.min(SPARK_W, x + 2).toFixed(1)} ${y.toFixed(1)}`
  }
  let d = `M ${pts[0][0].toFixed(1)} ${pts[0][1].toFixed(1)}`
  for (let i = 1; i < pts.length; i++) {
    const [x0, y0] = pts[i - 1]
    const [x1, y1] = pts[i]
    const cx = (x0 + x1) / 2
    d += ` C ${cx.toFixed(1)} ${y0.toFixed(1)}, ${cx.toFixed(1)} ${y1.toFixed(1)}, ${x1.toFixed(1)} ${y1.toFixed(1)}`
  }
  return d
}

const downPath = computed(() => sparkPath(downSamples.value))
const upPath = computed(() => sparkPath(upSamples.value))

/** Cumulative bytes without "/s": "0 B" / "1.2 KB" / "3.4 MB" / "5.6 GB". */
function formatBytes(n: number): string {
  if (!n || n <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(1)} ${units[i]}`
}

watch(
  running,
  (on) => {
    if (on) {
      // Do NOT snapshot here: the store may not have refreshed yet, and an
      // early snapshot would zero out the first real delta. -1 marks
      // "no baseline", so the first sampleRates() tick only records it.
      if (!connectedAt.value && !fallbackStart) fallbackStart = Date.now()
      downRate.value = 0
      upRate.value = 0
      stallTicks.value = 0
      prevDown = -1
      prevUp = -1
      prevAt = 0
    } else {
      fallbackStart = 0
      resetLiveSeries()
    }
  },
  // App keeps both shells mounted (v-show), but this card unmounts
  // when the Home view switches away — without immediate a mount made
  // mid-connection would never sample.
  { immediate: true },
)
// A connect/disconnect/API fault only stops the series; the next live
// sample starts a fresh baseline instead of averaging across the gap.
watch(liveActive, (on) => {
  if (!on) resetLiveSeries()
})
// Sample on the connection store's own 1s tick (it replaces `stats`
// on every refresh) instead of running a second timer of our own.
watch(
  () => connection.stats,
  () => {
    if (running.value) sampleRates()
  },
)

// Feature 48: last connect's staged timings, pushed live by the backend's
// "nekogo:connect-stages" event (bridged to a DOM CustomEvent in App.vue)
// and fetched once on mount for a connect that happened before the tab
// mounted.
const stageTrace = ref<ConnectTrace | null>(null)
function onConnectStages(e: Event) {
  const d = (e as CustomEvent).detail as ConnectTrace | undefined
  if (d && Array.isArray(d.stages)) stageTrace.value = d
}
onMounted(() => {
  connection.acquire()
  window.addEventListener('nekogo:connect-stages', onConnectStages)
  if (backend.available()) {
    backend.connectStages().then((t) => {
      if (t && !stageTrace.value) stageTrace.value = t
    }).catch(() => {})
  }
})
onUnmounted(() => {
  window.removeEventListener('nekogo:connect-stages', onConnectStages)
  connection.release()
})

async function toggle() {
  // Cancel comes first: `connectDisabled` is true for the whole connect, so
  // guarding on it here is what used to swallow the press and leave the
  // user waiting out a handshake they had already given up on.
  if (connection.connecting) {
    await connection.cancelConnect()
    return
  }
  if (connectDisabled.value) return
  switching.value = true
  try {
    if (running.value) {
      await connection.disconnect()
    } else {
      const id = settings.settings.activeProfileId || profiles.profiles[0]?.id
      if (!id) return
      // Persist selection so the right panel and reconnect agree; abort
      // the connect when persistence fails (same BUG-004 discipline as
      // the other selection paths).
      try {
        await settings.setActiveProfileId(id)
      } catch {
        return
      }
      await connection.connect(id)
    }
  } finally {
    switching.value = false
  }
}

/** Stop the running tunnel and raise it again on the same profile. */
function reconnect() {
  // The RUNNING profile, not the selected one: the rail lets the selection
  // move without reconnecting, and this button restarts what is up.
  const id = connection.status.profileId || settings.settings.activeProfileId || profiles.profiles[0]?.id
  if (id) void connection.reconnect(id)
}
</script>
