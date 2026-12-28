import { defineStore } from 'pinia'
import { computed, ref, shallowRef } from 'vue'
import { backend } from '../api'
import { useElevationStore } from './elevation'
import { useProfilesStore } from './profiles'
import { useSettingsStore } from './settings'
import type { ConnStatus, LogEntry, Stats } from '../types'

export const useConnectionStore = defineStore('connection', () => {
  const status = ref<ConnStatus>({ core: 'sing-box', profileId: '', running: false })
  const stats = ref<Stats>({ uplink: 0, downlink: 0, running: false, core: '' })
  // Wall-clock time of the last successful getStats() replacement. A
  // failed read leaves the previous counters in place; consumers use this
  // stamp to render "unavailable" instead of showing a frozen rate.
  const statsAt = ref(0)
  // shallowRef: LogViewer only iterates logs, never mutates per-entry.
  // The poller replaces the whole array on each fetch, which shallowRef
  // tracks — avoiding deep Proxy traversal of the fetched window every poll.
  const logs = shallowRef<LogEntry[]>([])
  // What Clear hides, as an id watermark: the backend stamps every entry
  // from one monotonic counter, so "hidden up to N" needs no growing set of
  // ids. It lives here, not in LogViewer, because the Logs tab is mounted
  // with `v-else-if` — leaving it destroys the component, and a dismissal
  // list owned by that instance died with it, so every cleared line was
  // back the next time the tab opened.
  const logsClearedThrough = ref(0)
  const sniLogsClearedThrough = ref(0)
  const busy = ref(false)
  // connectBusy mirrors the backend in-flight Connect state (auto-connect
  // included): while true, Connect/Disconnect buttons stay disabled.
  const connectBusy = ref(false)
  // connectRequested covers the window the poller has not sampled yet:
  // between the click and the next status() tick connectBusy is still
  // false, and a button reading only the backend would say "Connect"
  // while one is running.
  const connectRequested = ref(false)
  // Set by a press of Cancel and read by connect()'s catch. The abort comes
  // back as the core manager's own error, and the plan the user just
  // executed is not a failure to report.
  const cancelRequested = ref(false)
  // True while the abort's Disconnect round-trip is in flight, so the
  // button can read "Cancelling…" and a second press does nothing.
  const cancelling = ref(false)
  // What the connect button asks: is a connect still cancellable? `busy`
  // is not the answer — it also covers Disconnect, whose press must not
  // turn the same button into a Cancel.
  const connecting = computed(() => connectRequested.value || connectBusy.value)
  const error = ref('')
  // fault mirrors the backend's last engine-death report. Kept apart
  // from error (a Connect failure) so a successful reconnect does not
  // erase the crash story, and vice versa.
  const fault = ref('')
  let timer: number | undefined
  let trafficTimer: number | undefined
  let logsTimer: number | undefined
  // Ref count of mounted consumers for the STATUS poller (status() +
  // getStats() every 1s). Starts on 0->1, stops on 1->0 so these two
  // calls are not fetched when no tab needs live data.
  let subs = 0
  // Ref count of mounted consumers for the LOGS poller (the configured
  // recent-logs window every 2s). Independent of subs: the logs timer only
  // exists while logsSubs > 0, so polling traffic disappears when the Logs
  // tab is closed.
  let logsSubs = 0
  // Feature 46: while the window is minimized / hidden in the tray the
  // logs poller stops so no needless IPC wakes the webview. The status
  // poller and live-traffic sampling stay alive: Show Live Traffic keeps
  // updating in the tray, and the chart continues across tab switches
  // because the series lives here rather than in ConnectionCard.
  let suspended = false
  // --- Live traffic series (shared, survives component unmounts) --------
  // Rates come from the backend's cumulative byte counters, divided by the
  // real elapsed time between samples. 4 samples/s gives 240 points = the
  // last minute, with the displayed rates eased between samples by rAF.
  const MAX_LIVE_SAMPLES = 240
  const trafficPollMs = 250
  const downRate = ref(0)
  const upRate = ref(0)
  const downSamples = ref<number[]>([])
  const upSamples = ref<number[]>([])
  const stallTicks = ref(0)
  // -1 means "no baseline yet": the next sample only records it.
  let livePrevDown = -1
  let livePrevUp = -1
  let livePrevAt = 0
  let ratePrimed = false
  let smoothDown = 0
  let smoothUp = 0
  let targetDown = 0
  let targetUp = 0
  let shownDown = 0
  let shownUp = 0
  let rateRaf: number | undefined
  let rateRafLast = 0
  let statsInFlight: Promise<void> | null = null
  // inFlight is the running poll leg rather than a boolean: an overlapping
  // timer tick still drops itself instead of piling concurrent Thrift calls
  // onto the non-concurrent client (frontend BUG-001), but a forced sample
  // queues behind it and then runs, so the refresh after connect/disconnect
  // is no longer silently skipped for up to a second.
  let inFlight: Promise<void> | null = null
  // A 2s read cadence keeps live logs responsive without polling the bridge
  // every second.
  const logPollMs = 2000
  let lastLogFetch = 0
  // First status sample is a baseline: a core that was already running when
  // the webview loaded must not count as a fresh connect in the usage rank.
  let usageSeen = false
  // The elevation store owns the relaunch dialog's state; this store only
  // asks, so the dialog can live in the shell rather than in a caller.
  const elevation = useElevationStore()
  const settings = useSettingsStore()
  // --- Display rates: slow, readable numbers ---------------------------
  // The raw/smoothed rates below move at 4Hz (plus rAF easing) so the
  // sparkline and chart glide. The text readouts (Home card, Console
  // traffic row) must be legible instead of flickering, so they read
  // these refs, which are republished at most once per displayTickMs.
  const displayTickMs = 1000
  let displayLastPublish = 0
  const downRateDisplay = ref(0)
  const upRateDisplay = ref(0)

  function noteError(e: unknown) {
    if (backend.available()) error.value = String(e)
  }

  async function sampleStatus(waitForFreshStats = false) {
    try {
      const prev = status.value
      status.value = await backend.status()
      connectBusy.value = status.value.connectBusy === true
      fault.value = status.value.lastError ?? ''
      // The store owns live-traffic lifetime: clear the series only when the
      // tunnel actually transitions (stopped, or a different profile became
      // active), never because a view unmounted and remounted.
      if (
        (!status.value.running && prev.running) ||
        (status.value.running &&
          (!prev.running || (status.value.profileId && prev.profileId && prev.profileId !== status.value.profileId)))
      ) {
        resetLiveTraffic()
      }
      // Keep the "most used" rank fresh for connects started outside this
      // store (tray menu, auto-connect): the backend persists the usage
      // counter, and a running id change is the reliable signal here.
      if (!usageSeen) {
        usageSeen = true
      } else if (
        status.value.running &&
        status.value.profileId &&
        (!prev.running || prev.profileId !== status.value.profileId)
      ) {
        useProfilesStore().markConnected(status.value.profileId)
      }
    } catch (e) {
      noteError(e)
    }
    await sampleStats(waitForFreshStats)
  }

  /** Fetch cumulative counters once; serialized so the 1s status leg and
   *  the 4Hz traffic leg can never stack overlapping core API calls. A
   *  forced caller queues behind an in-flight read so connect/disconnect
   *  never settles on counters captured before the state change. */
  async function sampleStats(waitForFresh = false) {
    while (statsInFlight) {
      if (!waitForFresh) return statsInFlight
      const pending = statsInFlight
      try {
        await pending
      } catch {
        /* sample swallows its own errors */
      }
      if (statsInFlight === pending) statsInFlight = null
    }
    const run = (async () => {
      let statsOk = false
      try {
        stats.value = await backend.getStats()
        statsAt.value = Date.now()
        statsOk = true
      } catch (e) {
        noteError(e)
      }
      sampleLiveTraffic(statsOk)
    })()
    statsInFlight = run
    try {
      await run
    } finally {
      if (statsInFlight === run) statsInFlight = null
    }
  }

  function cancelRateAnimation() {
    if (rateRaf !== undefined && typeof window !== 'undefined') {
      window.cancelAnimationFrame(rateRaf)
    }
    rateRaf = undefined
    rateRafLast = 0
  }

  function resetLiveTraffic() {
    cancelRateAnimation()
    ratePrimed = false
    smoothDown = 0
    smoothUp = 0
    targetDown = 0
    targetUp = 0
    shownDown = 0
    shownUp = 0
    downRate.value = 0
    upRate.value = 0
    downRateDisplay.value = 0
    upRateDisplay.value = 0
    displayLastPublish = 0
    stallTicks.value = 0
    downSamples.value = []
    upSamples.value = []
    livePrevDown = -1
    livePrevUp = -1
    livePrevAt = 0
  }

  /** Ease the displayed rate toward the latest measured rate. The backend
   *  is sampled at 4Hz; the visible number and sparkline tip move at display
   *  refresh rate instead of stepping once per poll. */
  function animateRates() {
    if (rateRaf !== undefined) return
    if (targetDown === 0 && targetUp === 0 && shownDown === 0 && shownUp === 0) {
      downRate.value = 0
      upRate.value = 0
      return
    }
    if (typeof window === 'undefined' || typeof window.requestAnimationFrame !== 'function') {
      shownDown = targetDown
      shownUp = targetUp
      downRate.value = shownDown
      upRate.value = shownUp
      return
    }
    rateRafLast = performance.now()
    const step = (now: number) => {
      rateRaf = undefined
      const dt = Math.min(0.12, Math.max(0.001, (now - rateRafLast) / 1000))
      rateRafLast = now
      // ~180 ms time constant: smooth but still reacts immediately to a burst.
      const k = 1 - Math.exp(-dt / 0.18)
      shownDown += (targetDown - shownDown) * k
      shownUp += (targetUp - shownUp) * k
      const epsDown = Math.max(0.5, targetDown * 0.002)
      const epsUp = Math.max(0.5, targetUp * 0.002)
      let settled = true
      if (Math.abs(targetDown - shownDown) <= epsDown) shownDown = targetDown
      else settled = false
      if (Math.abs(targetUp - shownUp) <= epsUp) shownUp = targetUp
      else settled = false
      downRate.value = shownDown
      upRate.value = shownUp
      if (!settled) rateRaf = window.requestAnimationFrame(step)
    }
    rateRaf = window.requestAnimationFrame(step)
  }

  /** Sample the cumulative counters on each traffic tick. The series is
   *  store-owned so switching tabs (unmounting ConnectionCard) or hiding
   *  the window to the tray never loses or freezes the live sparkline. */
  function sampleLiveTraffic(statsOk: boolean) {
    const connectingNow = connectRequested.value || connectBusy.value
    const stale = !statsOk && statsAt.value > 0 && Date.now() - statsAt.value > 2500
    const active =
      status.value.running &&
      !busy.value &&
      !connectingNow &&
      stats.value.apiDown !== true &&
      !stale
    if (!active) {
      // Only clear once: this path also runs at 4Hz while disconnected, and
      // replacing the empty series refs on every poll would wake the
      // sparkline/chart computed properties for no reason.
      if (livePrevAt !== 0 || downSamples.value.length > 0 || upSamples.value.length > 0) {
        resetLiveTraffic()
      }
      return
    }
    const d = stats.value.downlink ?? 0
    const u = stats.value.uplink ?? 0
    const now = Date.now()
    if (livePrevDown >= 0 && livePrevAt > 0) {
      // Actual elapsed time, not a fixed assumption: the poller can slip
      // or coalesce, and dividing by the real gap keeps the rate honest.
      const dt = Math.max(0.05, (now - livePrevAt) / 1000)
      const dd = Math.max(0, d - livePrevDown)
      const du = Math.max(0, u - livePrevUp)
      stallTicks.value = dd === 0 && du === 0 ? stallTicks.value + 1 : 0
      const rawDown = dd / dt
      const rawUp = du / dt
      // Smooth the 4Hz samples with a short time-constant EMA before they
      // reach the sparkline; the display rate gets a second, rAF-driven
      // ease below so both the number and the graph glide instead of
      // stepping on each poll. The first sample starts at the raw rate so
      // a fresh connection reacts immediately.
      if (!ratePrimed) {
        smoothDown = rawDown
        smoothUp = rawUp
        ratePrimed = true
      } else {
        const alpha = 1 - Math.exp(-dt / 0.3)
        smoothDown += (rawDown - smoothDown) * alpha
        smoothUp += (rawUp - smoothUp) * alpha
      }
      targetDown = smoothDown
      targetUp = smoothUp
      downSamples.value = [...downSamples.value, smoothDown].slice(-MAX_LIVE_SAMPLES)
      upSamples.value = [...upSamples.value, smoothUp].slice(-MAX_LIVE_SAMPLES)
      animateRates()
      // Text readouts (Home card, Console traffic row) refresh at most once
      // a second instead of following the rAF easing frame by frame. That
      // keeps the B/s numbers legible: they settle on a value per tick
      // rather than visibly counting through every intermediate number.
      // The chart and sparkline keep reading the fast series/rates above.
      if (now - displayLastPublish >= displayTickMs) {
        displayLastPublish = now
        downRateDisplay.value = smoothDown
        upRateDisplay.value = smoothUp
      }
    } else {
      stallTicks.value = 0
    }
    livePrevDown = d
    livePrevUp = u
    livePrevAt = now
  }

  async function sampleLogs(force: boolean) {
    const now = Date.now()
    if (!force && now - lastLogFetch < logPollMs) return
    lastLogFetch = now
    try {
      const limit = settings.settings.consoleLogLimit ?? 300
      logs.value = await backend.recentLogs(limit)
    } catch (e) {
      noteError(e)
    }
  }

  /** Hide every log line fetched so far. A view action only: the backend
   *  buffer and the log file keep the history, and lines written after the
   *  clear carry larger ids, so they still show. */
  function clearLogs() {
    let max = 0
    for (const l of logs.value) if (l.id > max) max = l.id
    logsClearedThrough.value = max
  }

  function clearSniLogs(throughID: number) {
    sniLogsClearedThrough.value = Math.max(sniLogsClearedThrough.value, throughID)
  }

  /** Run one poll leg, serialized against any leg already running. The
   *  samples swallow their own errors, so the chain never rejects. */
  async function poll(sample: () => Promise<void>, force: boolean) {
    const prev = inFlight
    if (prev && !force) return
    const run = prev ? prev.then(sample) : sample()
    inFlight = run
    try {
      await run
    } finally {
      if (inFlight === run) inFlight = null
    }
  }

  /** Fetch status() + getStats() (the 1s status poller leg). */
  async function refreshStatus(force = false) {
    await poll(() => sampleStatus(force), force)
  }

  /** Fetch the configured recent-logs window (the 2s logs poller leg).
   *  Gated by logPollMs so it only actually crosses the bridge every 2s even
   *  though the timer fires every 1s; force skips that cadence gate. */
  async function refreshLogs(force = false) {
    await poll(() => sampleLogs(force), force)
  }

  /** Fetch everything: status + stats + logs. Used one-shot on mount
   *  and after connect/disconnect; the timers call the individual legs. */
  async function refresh() {
    await refreshStatus()
    await refreshLogs()
  }

  /** Starts a profile. Resolves true only when the backend accepted the
   *  connect — callers that act on the new tunnel (speed/IP probes, row
   *  feedback) must check it instead of reading `error`, which the poller
   *  also writes. The guard is synchronous: two components clicking in the
   *  same tick must not both reach backend.connect. */
  async function connect(id: string): Promise<boolean> {
    return await runConnect(id, backend.connect)
  }

  // The one raise-the-tunnel path, used for a plain Connect and for a
  // Reconnect alike: the busy bookkeeping, the Cancel story and the
  // elevation handoff belong to the connect, not to whichever RPC got us
  // here.
  async function runConnect(
    id: string,
    call: (id: string) => Promise<unknown>,
  ): Promise<boolean> {
    if (busy.value) return false
    busy.value = true
    connectRequested.value = true
    cancelRequested.value = false
    error.value = ''
    try {
      await call(id)
      await refreshStatus(true)
      await refreshLogs(true)
      // Cancel can arrive after App.Connect already returned: the RPC
      // succeeded, then cancelConnect's Disconnect tore the fresh tunnel
      // down. Report failure so callers do not run post-connect actions
      // (speed/IP probes, row feedback) against a disconnected app.
      if (cancelRequested.value) return false
      return true
    } catch (e) {
      const msg = String(e)
      // The button turning into Cancel is the user's answer to a connect
      // that is taking too long, and pulling it makes the backend stop the
      // engine it was still raising — which App.Connect reports as the
      // manager's "connect aborted (concurrent stop)". Expected, so it is
      // neither a failure to publish below nor a reason to offer
      // elevation, and the status refresh is what flips the button back.
      if (cancelRequested.value && msg.includes('connect aborted (concurrent stop)')) {
        await refreshStatus(true)
        await refreshLogs(true)
        return false
      }
      error.value = msg
      // TUN needs an elevated process for the Wintun adapter, and the SNI
      // spoof engine needs one for WinDivert. The backend refuses the
      // connect with an actionable error that names which, and persists the
      // requested profile, so the existing RelaunchAsAdmin handoff resumes
      // it via --connect. Both messages carry this phrase — matching only
      // the TUN one left a spoof connect failing on a driver error with no
      // way to fix it from the UI.
      if (msg.includes('requires administrator rights') && backend.available()) {
        // The app's own dialog: window.confirm renders as a browser box
        // in WebView2, and this is the ask that restarts the process.
        if (await elevation.ask(msg)) {
          try {
            await backend.relaunchAsAdmin()
          } catch (re) {
            error.value = String(re)
          }
        }
      }
      return false
    } finally {
      // A connect-time SNI auto scan (or a failed-ping fallback scan)
      // persists fresh pins/stamps in the backend; reload so the SNI tab
      // shows the selection Connect actually started with.
      try { await settings.load() } catch { /* keep the current copy */ }
      // Connect can also stamp the profile's country flag from the
      // endpoint the engine actually dialled (Aether gateway/SNI-spoof
      // target); reload profiles so the new flag shows without a manual
      // refresh.
      try { await useProfilesStore().load() } catch { /* keep the current copy */ }
      connectRequested.value = false
      cancelRequested.value = false
      busy.value = false
    }
  }

  /** Stops the running core. Same contract as connect: true only when the
   *  backend accepted it. */
  async function disconnect(): Promise<boolean> {
    if (busy.value) return false
    busy.value = true
    try {
      await backend.disconnect()
      await refreshStatus(true)
      await refreshLogs(true)
      return true
    } catch (e) {
      error.value = String(e)
      return false
    } finally {
      busy.value = false
    }
  }

  /** Gives up on the Connect in flight. backend.disconnect() is the whole
   *  mechanism: stopping the core manager bumps its epoch, which is how a
   *  Start that is still raising the engine learns it has been superseded —
   *  the same lever a mid-connect Disconnect has always pulled, and the one
   *  that reaps a half-built Aether or Psiphon leg. It goes straight to the
   *  backend rather than through disconnect() above because that refuses
   *  while busy, and busy is exactly the state the connect being cancelled
   *  leaves the store in. An engine that was already up is taken down too,
   *  which is what the user asked for by pressing Cancel. */
  async function cancelConnect(): Promise<boolean> {
    if (!connecting.value || cancelling.value || cancelRequested.value) return false
    cancelRequested.value = true
    cancelling.value = true
    try {
      await backend.disconnect()
      await refreshStatus(true)
      return true
    } catch (e) {
      error.value = String(e)
      return false
    } finally {
      cancelling.value = false
    }
  }

  /** The one explicit "restart the tunnel" control: one backend call that
   *  stops and starts the same profile. Going through the backend rather
   *  than disconnect()+connect() is what makes the Reconnect mode mean
   *  anything — the chain leg a sticky reconnect hands over has to be
   *  spared inside the teardown, and a client-side Disconnect would
   *  already have reaped it by the time connect() ran. Beyond the profile
   *  id nothing is carried over: the chain, its Psiphon/Tor options and an
   *  Aether front are re-read from the saved profile on the way back up.
   *  There is no reuse of last time's endpoint and no retry on a dropped
   *  connection; this button is pressed by a person, not by a timer. */
  async function reconnect(id: string): Promise<boolean> {
    if (!id || busy.value || connectBusy.value) return false
    return await runConnect(id, backend.reconnect)
  }

  /** Mounted-consumer ref count for the STATUS poller. Starts the 1s
   *  timer on 0->1, stops it on 1->0. Called by Sidebar, ConnectionCard,
   *  TrafficStats, TrafficChart, SettingsPanel, ProxiesTable, ServerList,
   *  About, AetherPanel, CoreConfigEditor, SimpleShell, QuickActions,
   *  and App.vue. */
  function startStatusTimer() {
    // Status + live-traffic sampling stay alive even while minimized.
    if (timer !== undefined) return
    void refreshStatus()
    // Status stays on a 1s cadence; cumulative traffic counters are read at
    // 4Hz so the live graph and rate chips get fresh data instead of
    // stepping once per second.
    timer = window.setInterval(refreshStatus, 1000)
    trafficTimer = window.setInterval(() => {
      void sampleStats()
    }, trafficPollMs)
  }

  function stopStatusTimer() {
    if (timer !== undefined) {
      window.clearInterval(timer)
      timer = undefined
    }
    if (trafficTimer !== undefined) {
      window.clearInterval(trafficTimer)
      trafficTimer = undefined
    }
    cancelRateAnimation()
  }

  function acquire() {
    subs += 1
    if (subs === 1) startStatusTimer()
  }

  function release() {
    subs = Math.max(0, subs - 1)
    if (subs === 0) stopStatusTimer()
  }

  /** Mounted-consumer ref count for the LOGS poller. Starts the 2s
   *  timer on 0->1, stops it on 1->0. Called only by LogViewer (mounted
   *  conditionally by ConsolePanel when the Logs tab is active), so log
   *  polling stops entirely when no consumer needs it. */
  function startLogsTimer() {
    if (suspended || logsTimer !== undefined) return
    void refreshLogs()
    // 2s cadence matches the log view's read rate.
    logsTimer = window.setInterval(refreshLogs, 2000)
  }

  function stopLogsTimer() {
    if (logsTimer !== undefined) {
      window.clearInterval(logsTimer)
      logsTimer = undefined
    }
  }

  function acquireLogs() {
    logsSubs += 1
    if (logsSubs === 1) startLogsTimer()
  }

  function releaseLogs() {
    logsSubs = Math.max(0, logsSubs - 1)
    if (logsSubs === 0) stopLogsTimer()
  }

  /** Feature 46: pause/resume background polling from the native
   *  window-state event (minimize / hide to tray vs restore / show).
   *  Only the logs poller is suspended: the status poller and the live
   *  traffic sampler keep running so Show Live Traffic stays live while
   *  hidden. */
  function setSuspended(on: boolean) {
    if (suspended === on) return
    suspended = on
    if (on) {
      stopLogsTimer()
    } else if (logsSubs > 0) {
      startLogsTimer()
    }
  }

  return {
    status,
    stats,
    statsAt,
    logs,
    logsClearedThrough,
    sniLogsClearedThrough,
    busy,
    connectBusy,
    connecting,
    cancelling,
    error,
    fault,
    downRate,
    upRate,
    downRateDisplay,
    upRateDisplay,
    downSamples,
    upSamples,
    stallTicks,
    resetLiveTraffic,
    refresh,
    refreshStatus,
    refreshLogs,
    clearLogs,
    clearSniLogs,
    connect,
    disconnect,
    cancelConnect,
    reconnect,
    acquire,
    release,
    acquireLogs,
    releaseLogs,
    setSuspended,
  }
})
