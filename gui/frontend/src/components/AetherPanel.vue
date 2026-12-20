<!-- Aether tab: dedicated editor and endpoint scan, mirroring PattNG's
     ServerAetherActivity. The scan runs aether.exe itself (the ranges
     live inside the core); scan state, results, and logs live in the
     shared aether store so switching tabs never loses them. -->
<template>
  <div class="nb-card nb-page">
    <h3>Aether</h3>
    <p class="muted">
      Runs the Aether engine next to sing-box (like PattNG): the profile dials its internal SOCKS
      listener. Scan asks aether.exe for a WARP endpoint; the result stays editable and is saved
      with the profile. A missing WARP key is registered on the first scan or connection.
    </p>
    <div class="form-grid">
      <label>Profile</label>
      <PickSelect
        v-model="selectedId"
        icon="cloud"
        title="Aether profile"
        aria-label="Aether profile"
        neutral=""
        :options="profileOptions"
        @update:model-value="onSelect"
      />
      <label>Name</label><input v-model="draft.name" placeholder="Aether" />
      <AetherFields :model="draft" />
      <template v-if="warpUsed">
        <label>Scan</label>
        <div class="toolbar" style="padding: 0">
          <button class="nb-act nb-act--primary" :disabled="scanDisabled" @click="scan">
            <Icon :name="scanning ? 'refresh' : 'search'" :size="14" />
            {{ scanning ? 'Scanning…' : 'Scan for endpoint' }}
          </button>
          <button v-if="scanning" class="nb-act nb-act--warn" @click="cancelScan">
            <Icon name="x" :size="14" />Cancel
          </button>
          <span v-if="scanning" class="muted">{{ scanStatusText }}</span>
        </div>
      </template>
      <p v-else class="muted">
        Scan runs a WARP tunnel; it is off while Psiphon or Tor is set to "only".
      </p>
      <p v-if="scanning" class="muted">The scan can take a few minutes; live logs are below.</p>
      <p v-if="aetherRunning && !scanning" class="muted">Disconnect the running Aether tunnel before scanning.</p>
    </div>
    <div class="toolbar" style="padding: 12px 0 0">
      <button class="nb-act nb-act--primary" :disabled="saving || scanning" @click="save(false)">
        <Icon name="check" :size="14" />{{ saving ? 'Saving…' : 'Save' }}
      </button>
      <button
        class="nb-act nb-act--accent"
        :disabled="saving || scanning || connection.busy || connection.connectBusy"
        @click="save(true)"
      >
        <Icon name="bolt" :size="14" />Save &amp; connect
      </button>
      <span v-if="err || aether.error" class="latency-bad">{{ err || aether.error }}</span>
    </div>

    <div class="nb-card" style="margin-top: 14px">
      <div class="toolbar" style="padding: 0">
        <strong>Psiphon chain</strong>
        <label style="display: flex; align-items: center; gap: 8px; cursor: pointer">
          <input v-model="aetherChainOn" type="checkbox" :disabled="saving || scanning" @change="saveAetherChain" />
          <span>Run Psiphon after the Aether tunnel</span>
        </label>
      </div>
      <p class="muted">
        Aether → Psiphon, not the SNI spoofing → Psiphon chain from that tab: this one uses the Aether
        core's own chain mode, so <span class="mono">Aether tunnel → Psiphon → internet</span> — Psiphon's
        servers are dialled through the tunnel and NekoGo keeps dialling Psiphon's local listener.
        Connect waits until the chain carries real traffic before the transport starts.
        A profile that sets its own Psiphon mode above keeps it. Applies on the next Connect.
        Tor is the other exit chain this leg can run — the Chain tab (advanced mode) picks between them,
        and turning Psiphon on here replaces it.
      </p>
    </div>

    <div class="nb-card" style="margin-top: 14px">
      <div class="toolbar" style="padding: 0">
        <strong>Scan scheduler</strong>
      </div>
      <p class="muted">
        Runs the same endpoint scan on its own schedule. Scheduled scans never interrupt a live
        Aether tunnel; results are ranked by health and latency.
      </p>
      <div class="aether-sched">
        <label class="aether-check">
          <input type="checkbox" :checked="!!settings.settings.aetherScanOnStartup" @change="setScheduler('aetherScanOnStartup', ($event.target as HTMLInputElement).checked)" />
          <span>Scan once after startup</span>
        </label>
        <label class="aether-check">
          <input type="checkbox" :checked="!!settings.settings.aetherScanOnNetworkChange" @change="setScheduler('aetherScanOnNetworkChange', ($event.target as HTMLInputElement).checked)" />
          <span>Scan when the network changes</span>
        </label>
        <label class="aether-check">
          <input type="checkbox" :checked="!!settings.settings.aetherScanDaily" @change="setScheduler('aetherScanDaily', ($event.target as HTMLInputElement).checked)" />
          <span>Scan once a day</span>
        </label>
        <label class="aether-check">
          <input type="checkbox" :checked="!!settings.settings.aetherApplyBestOnConnect" @change="setScheduler('aetherApplyBestOnConnect', ($event.target as HTMLInputElement).checked)" />
          <span>On connect, use the best-ranked scan result for this profile's protocol</span>
        </label>
      </div>
    </div>

    <AetherKeys :tunnel-running="aetherRunning" :scan-running="scanning" />

    <div class="nb-card" style="margin-top: 14px">
      <div class="toolbar" style="padding: 0">
        <strong>Scan results</strong>
        <span v-if="scanning" class="muted">{{ scanStatusText }}</span>
        <span v-else-if="aether.scanStatus.lastError" class="latency-bad">{{ aether.scanStatus.lastError }}</span>
        <button
          class="nb-act nb-act--ghost"
          :disabled="scanning || aether.scanResults.length === 0"
          @click="clearResults"
        >
          <Icon name="trash" :size="14" />Clear
        </button>
      </div>
      <div v-if="aether.scanResults.length === 0" class="muted">No endpoints scanned yet.</div>
      <div v-else>
        <p v-if="aether.rankedResults.length" class="muted">
          Ranked by health and latency; #1 is the best endpoint.
        </p>
        <div
          v-for="(r, i) in rankedView"
          :key="`${r.rank ?? i}-${r.endpoint || r.outer || r.host || ''}`"
          class="toolbar"
          style="padding: 6px 0; border-top: 1px solid var(--border)"
        >
          <span class="sni-chip" :class="r.error ? 'error' : 'info'">#{{ r.rank || i + 1 }}</span>
          <span class="mono">{{ resultLabel(r) }}</span>
          <span class="muted">{{ resultMeta(r) }}</span>
          <span v-if="r.error" class="latency-bad">{{ r.error }}</span>
          <button class="nb-act nb-act--sm" :disabled="saving || scanning || originalIndex(r) < 0" @click="saveResult(originalIndex(r))">
            <Icon name="plus" :size="13" />Add as config
          </button>
        </div>
      </div>
      <template v-if="aether.scanHistory.length">
        <div class="toolbar" style="padding: 10px 0 0">
          <strong>Scan history</strong>
          <span class="muted">{{ aether.scanHistory.length }} runs</span>
        </div>
        <div
          v-for="(h, i) in aether.scanHistory.slice(0, 8)"
          :key="`${h.at}-${i}`"
          class="toolbar"
          style="padding: 4px 0; border-top: 1px solid var(--border)"
        >
          <span class="muted">{{ fmtTime(h.at) }}</span>
          <span class="sni-chip" :class="h.ok ? 'info' : 'error'">{{ h.trigger }}</span>
          <span class="mono">{{ h.endpoint || '—' }}</span>
          <span v-if="h.latencyMs" class="muted">{{ h.latencyMs }} ms</span>
          <span v-if="h.error" class="latency-bad">{{ h.error }}</span>
        </div>
      </template>
    </div>

    <div class="nb-card" style="margin-top: 14px">
      <div class="toolbar" style="padding: 0">
        <strong>Aether log</strong>
        <span class="muted">{{ aether.scanLogs.length }} lines</span>
        <button class="nb-act nb-act--ghost" :disabled="aether.scanLogs.length === 0" @click="aether.clearLogs()">
          <Icon name="trash" :size="14" />Clear log
        </button>
      </div>
      <div v-if="aether.scanLogs.length === 0" class="muted">No Aether engine logs yet.</div>
      <div v-else ref="logBox" class="sni-log">
        <div v-for="l in aether.scanLogs" :key="l.id" class="sni-log-line">
          <span class="sni-log-time">{{ fmtTime(l.time) }}</span>
          <span class="sni-chip" :class="chipClass(l.level)">{{ l.level }}</span>
          <span class="sni-log-msg">{{ l.message }}</span>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { backendAvailable } from '../api'
import { aetherPortUnused, aetherWarpUsed } from '../aether'
import { useAetherStore } from '../stores/aether'
import { useProfilesStore } from '../stores/profiles'
import { useSettingsStore } from '../stores/settings'
import { useConnectionStore } from '../stores/connection'
import AetherFields from './AetherFields.vue'
import AetherKeys from './AetherKeys.vue'
import Icon from './Icon.vue'
import PickSelect from './PickSelect.vue'
import type { AetherScanResult, AetherSettings, Profile } from '../types'

const profiles = useProfilesStore()
const settings = useSettingsStore()
const connection = useConnectionStore()
const aether = useAetherStore()

function blankAether(): AetherSettings {
  return {
    protocol: 'wg', transport: 'h3', scanMode: 'balanced', obfuscation: 'auto', ipVersion: 'v4',
    masqueSni: '', fingerprint: '', dns: '', exitLoc: '', wiwOuter: '', wiwInner: '',
    fragment: false, fragmentSize: '', fragmentDelay: '', ech: false, echDns: '', echDomain: '',
    command: '', psiphon: 'off', psiphonMode: 'auto', psiphonCdnIps: '', psiphonCdnSni: '',
    psiphonCdnSets: '', psiphonRegion: '', psiphonBundledList: undefined,
    tor: 'off', torBridges: 'auto', torBridgeLines: '', torRelays: 'auto',
  }
}

function blankProfile(): Profile {
  return {
    id: '', name: '', core: 0, protocol: 'aether', address: '', port: 443,
    aether: blankAether(),
  }
}

const draft = reactive<Profile>(blankProfile())
const selectedId = ref('')
const saving = ref(false)
const err = ref('')
const logBox = ref<HTMLElement | null>(null)

const scanning = computed(() => aether.scanStatus.running)
const aetherProfiles = computed(() => profiles.profiles.filter((p) => p.protocol === 'aether'))
const profileOptions = computed(() => [
  { value: '', label: 'New Aether profile' },
  ...aetherProfiles.value.map((p) => ({ value: p.id, label: p.name || p.address || 'Aether' })),
])
const warpUsed = computed(() => aetherWarpUsed(draft.aether))
// Ranked results are the same rows as scanResults, just reordered; the
// backend keeps the stored order stable so "Add as config" still needs
// the index in scanResults, which originalIndex maps back.
const rankedView = computed<AetherScanResult[]>(() =>
  aether.rankedResults.length ? aether.rankedResults : aether.scanResults,
)

function originalIndex(r: AetherScanResult): number {
  const key = (x: AetherScanResult) =>
    [x.endpoint, x.protocol, x.transport, x.outer, x.inner, x.host, x.port].join('|')
  const wanted = key(r)
  return aether.scanResults.findIndex((x) => key(x) === wanted)
}

type SchedulerField = 'aetherScanOnStartup' | 'aetherScanOnNetworkChange' | 'aetherScanDaily' | 'aetherApplyBestOnConnect'

async function setScheduler(field: SchedulerField, value: boolean) {
  const prev = !!settings.settings[field]
  settings.settings[field] = value
  err.value = ''
  try {
    await settings.save()
  } catch (e) {
    settings.settings[field] = prev
    err.value = String(e)
  }
}
// The RUNNING profile decides whether an Aether tunnel is up: the rail
// lets the selection move to a non-Aether profile while the tunnel keeps
// running, which used to re-enable Scan behind a live engine (the backend
// then refuses, but the warning vanished too).
const runningProfile = computed(() => profiles.profiles.find((p) => p.id === connection.status.profileId))
const aetherRunning = computed(() => connection.status.running && runningProfile.value?.protocol === 'aether')
const scanDisabled = computed(() =>
  scanning.value || saving.value || !backendAvailable.value || aetherRunning.value ||
  connection.busy || connection.connectBusy,
)
const scanStatusText = computed(() => {
  const s = aether.scanStatus
  return s.total > 0 ? `Scanning ${s.done}/${s.total}…` : 'Scanning…'
})

// Aether → Psiphon: a persisted Settings flag the backend turns into the
// engine's own chain mode on every Aether connect. Separate from the SNI
// spoof chain (SNI tab): this one rides the Aether tunnel.
const aetherChainOn = computed({
  get: () => !!settings.settings.aetherPsiphon,
  set: (v: boolean) => { settings.settings.aetherPsiphon = v },
})

async function saveAetherChain() {
  err.value = ''
  // One exit chain per leg: the backend clears this leg's Tor when
  // Psiphon is armed, and the store's copy is not re-read after a save,
  // so the Chain tab would keep showing Tor as the driver.
  if (aetherChainOn.value) settings.settings.aetherTor = false
  try {
    await settings.save()
  } catch (e) {
    err.value = String(e)
  }
}

function clone(p: Profile): Profile {
  return JSON.parse(JSON.stringify(p)) as Profile
}

function useProfile(p: Profile) {
  const copy = clone(p)
  copy.aether = { ...blankAether(), ...(copy.aether ?? {}) }
  Object.assign(draft, blankProfile(), copy)
  selectedId.value = p.id || ''
  err.value = ''
}

function onSelect() {
  const p = profiles.profiles.find((x) => x.id === selectedId.value)
  if (p) useProfile(p)
  else useProfile(blankProfile())
}

onMounted(() => {
  if (profiles.profiles.length === 0) void profiles.load()
  aether.acquire()
  connection.acquire()
})

onUnmounted(() => {
  aether.release()
  connection.release()
})

watch(
  () => aether.scanLogs.length,
  async () => {
    await nextTick()
    if (logBox.value) logBox.value.scrollTop = logBox.value.scrollHeight
  },
)

function endpointText(host?: string, port?: number): string {
  if (!host) return ''
  const h = host.includes(':') ? `[${host}]` : host
  return port ? `${h}:${port}` : h
}

function resultLabel(r: AetherScanResult): string {
  if (r.outer) return r.inner ? `${r.outer} → ${r.inner}` : r.outer
  return r.endpoint || endpointText(r.host, r.port)
}

function resultMeta(r: AetherScanResult): string {
  return [r.protocol, r.transport, r.latencyMs ? `${r.latencyMs} ms` : '', r.lastScannedAt]
    .filter(Boolean)
    .join(' · ')
}

function fmtTime(t: string): string {
  const d = new Date(t)
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleTimeString(undefined, { hour12: false })
}

function chipClass(level: string): string {
  const l = String(level ?? '').toLowerCase()
  if (l === 'warn' || l === 'warning') return 'warn'
  if (l === 'error') return 'error'
  if (l === 'debug') return 'debug'
  return 'info'
}

async function scan() {
  if (scanDisabled.value) return
  err.value = ''
  await aether.startScan(1, 480000, clone(draft))
}

async function cancelScan() {
  await aether.cancelScan()
}

async function clearResults() {
  await aether.clearResults()
}

async function saveResult(index: number) {
  if (index < 0) return
  if (saving.value || scanning.value) return
  err.value = ''
  saving.value = true
  try {
    const saved = await aether.saveAsConfig(index, draft.name.trim())
    await profiles.load()
    useProfile(saved)
  } catch (e) {
    err.value = String(e)
  } finally {
    saving.value = false
  }
}

async function save(connect: boolean) {
  if (saving.value || scanning.value) return
  err.value = ''
  if (!draft.name.trim()) {
    err.value = 'Name is required.'
    return
  }
  // A blank endpoint is legal: the engine scans for one, which is what
  // PattN's "leave blank to scan" offers. The port still has to be one
  // the profile could carry, since an endpoint typed later uses it.
  if (!aetherPortUnused(draft.protocol, draft.aether)) {
    const port = Number(draft.port)
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      err.value = `Port must be 1..65535 (got ${draft.port})`
      return
    }
  }
  saving.value = true
  try {
    const saved = await profiles.save(clone(draft))
    useProfile(saved)
    if (connect) {
      try {
        await settings.setActiveProfileId(saved.id)
      } catch {
        /* selection is best effort; connect still takes the id */
      }
      if (!(await connection.connect(saved.id))) {
        err.value = connection.error || 'Another connect is in progress.'
      }
    }
  } catch (e) {
    err.value = String(e)
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.aether-sched { display: flex; flex-direction: column; gap: 2px; }
.aether-check {
  display: flex; align-items: center; gap: 8px;
  font-size: 13px; font-weight: 400; padding: 3px 0; cursor: pointer;
}
</style>
