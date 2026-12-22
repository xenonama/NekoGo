import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { backend } from '../api'
import { useSettingsStore } from './settings'
import type {
  CloudflareApplyRequest,
  CloudflareScanRequest,
  CloudflareScanResult,
  CloudflareScanStatus,
} from '../types'

/** Shared Cloudflare TLS scanner state.
 *
 *  One results list, one live status, one in-flight scan, shared by
 *  Settings -> Tools, the WireGuard generator, SNI spoofing and the
 *  profile endpoint pickers. The backend persists the ranked results in
 *  Settings, so a fresh mount (or restart) loads the same list. */
export const useCloudflareScanStore = defineStore('cloudflareScan', () => {
  const results = ref<CloudflareScanResult[]>([])
  const status = ref<CloudflareScanStatus>({
    running: false,
    done: 0,
    total: 0,
    succeeded: 0,
    failed: 0,
  })
  const loaded = ref(false)
  const error = ref('')
  const notice = ref('')

  let pollTimer: number | undefined
  let pollGeneration = 0

  const running = computed(() => status.value.running)

  function syncSettingsResults() {
    try {
      const settings = useSettingsStore()
      settings.settings.cloudflareScanResults = results.value.map((r) => ({ ...r }))
    } catch {
      /* settings store unavailable in an isolated test */
    }
  }

  async function load(force = false) {
    if (loaded.value && !force) return results.value
    if (!backend.available()) {
      const settings = useSettingsStore()
      results.value = settings.settings.cloudflareScanResults ?? []
      loaded.value = true
      return results.value
    }
    try {
      results.value = await backend.getCloudflareScanResults()
      syncSettingsResults()
    } catch (e) {
      error.value = String(e)
    } finally {
      loaded.value = true
    }
    return results.value
  }

  async function refreshStatus(): Promise<CloudflareScanStatus> {
    try {
      status.value = await backend.cloudflareScanStatus()
    } catch {
      /* keep the last known status */
    }
    return status.value
  }

  function stopPoll() {
    pollGeneration++
    if (pollTimer !== undefined) {
      window.clearInterval(pollTimer)
      pollTimer = undefined
    }
  }

  function startPoll() {
    stopPoll()
    const generation = pollGeneration
    pollTimer = window.setInterval(() => {
      if (generation !== pollGeneration) return
      void refreshStatus()
    }, 250)
  }

  /** Run one shared scan. Resolves with the ranked results when done
   *  (cancelled runs resolve with whatever passed before the cancel). */
  async function scan(req: CloudflareScanRequest): Promise<CloudflareScanResult[]> {
    if (running.value) return results.value
    error.value = ''
    notice.value = ''
    status.value = { running: true, done: 0, total: 0, succeeded: 0, failed: 0 }
    if (!backend.available()) {
      error.value = 'Backend unavailable (dev mode).'
      status.value.running = false
      return results.value
    }
    startPoll()
    try {
      const out = await backend.scanCloudflare(req)
      results.value = out ?? []
      syncSettingsResults()
      notice.value = results.value.length > 0
        ? `Found ${results.value.length} working endpoint${results.value.length === 1 ? '' : 's'}.`
        : 'No working endpoints found.'
      return results.value
    } catch (e) {
      const msg = String(e)
      if (/canceled|cancelled/i.test(msg)) {
        notice.value = 'Scan cancelled.'
        try {
          results.value = await backend.getCloudflareScanResults()
          syncSettingsResults()
        } catch {
          /* keep the previous list */
        }
      } else {
        error.value = msg
      }
      return results.value
    } finally {
      stopPoll()
      await refreshStatus()
      status.value = { ...status.value, running: false }
    }
  }

  async function cancel() {
    if (!backend.available()) return
    try {
      await backend.cancelCloudflareScan()
    } catch {
      /* the run may already have finished */
    }
  }

  async function clear() {
    error.value = ''
    notice.value = ''
    if (!backend.available()) {
      results.value = []
      syncSettingsResults()
      return
    }
    try {
      await backend.clearCloudflareScanResults()
      results.value = []
      syncSettingsResults()
    } catch (e) {
      error.value = String(e)
    }
  }

  async function exportJSON(): Promise<string> {
    if (!backend.available()) return JSON.stringify(results.value, null, 2)
    return backend.cloudflareScanExportJSON(results.value)
  }

  async function exportIPPort(): Promise<string> {
    if (!backend.available()) {
      return results.value
        .map((r) => (r.ip.includes(':') ? `[${r.ip}]:${r.port}` : `${r.ip}:${r.port}`))
        .join('\n')
    }
    return backend.cloudflareScanExportIPPort(results.value)
  }

  /** Apply a scanned endpoint to SNI Spoofing (atomic backend update). */
  async function applyToSNI(req: CloudflareApplyRequest) {
    error.value = ''
    if (!backend.available()) return
    const updated = await backend.applyCloudflareScanResult(req)
    const settings = useSettingsStore()
    settings.settings = updated
  }

  return {
    results, status, loaded, error, notice, running,
    load, refreshStatus, scan, cancel, clear, exportJSON, exportIPPort, applyToSNI,
  }
})
