<!-- Shared Cloudflare TLS scanner: probes the official IPv4/IPv6 ranges
     with real TLS handshakes (never ICMP), discards failures, ranks the
     passing endpoints by latency and persists them in Settings so the
     WireGuard generator, SNI spoofing and profile editors reuse the same
     list. -->
<template>
  <div class="cf-scan" :class="{ 'cf-scan--compact': compact }">
    <div class="stg-head">
      <span class="stg-head-chip"><Icon name="bolt" :size="22" /></span>
      <span class="stg-head-text">
        <span class="stg-head-title">Cloudflare TLS Scanner</span>
        <span class="stg-head-sub">Real TLS handshake against official Cloudflare ranges, ranked by latency</span>
      </span>
    </div>

    <div class="cf-form">
      <label class="cf-field">
        <span class="muted">SNI</span>
        <input v-model="sni" class="stg-text" type="text" placeholder="www.cloudflare.com" aria-label="SNI" :disabled="store.running" />
      </label>
      <label class="cf-field">
        <span class="muted">Timeout (ms)</span>
        <input v-model.number="timeoutMs" class="stg-num" type="number" min="100" max="30000" step="100" aria-label="Timeout (ms)" :disabled="store.running" />
      </label>
      <label class="cf-field">
        <span class="muted">Samples per range</span>
        <input v-model.number="samples" class="stg-num" type="number" min="1" max="256" step="1" aria-label="Samples per range" :disabled="store.running" />
      </label>
      <div class="cf-field">
        <span class="muted">Ports</span>
        <span class="cf-checks">
          <label v-for="p in PORTS" :key="p" class="cf-check">
            <input v-model="ports" type="checkbox" :value="p" :disabled="store.running" />
            <span class="nb-mono">{{ p }}</span>
          </label>
        </span>
      </div>
      <div class="cf-field">
        <span class="muted">Address families</span>
        <span class="cf-checks">
          <label class="cf-check"><input v-model="v4" type="checkbox" :disabled="store.running" /> <span>IPv4 (15 ranges)</span></label>
          <label class="cf-check"><input v-model="v6" type="checkbox" :disabled="store.running" /> <span>IPv6 (7 ranges)</span></label>
        </span>
      </div>
    </div>
    <p class="muted cf-hint">
      22 official Cloudflare prefixes, sampled deterministically. A candidate counts only when the full TLS handshake with this SNI succeeds; failed probes are discarded.
    </p>

    <div class="toolbar">
      <button class="nb-act nb-act--primary" :disabled="store.running || !canScan" @click="runScan">
        <Icon name="search" :size="14" />{{ store.running ? 'Scanning…' : 'Scan Cloudflare' }}
      </button>
      <button v-if="store.running" class="nb-act nb-act--warn" @click="store.cancel()">
        <Icon name="x" :size="14" />Cancel
      </button>
      <span v-if="store.running || progressTotal > 0" class="muted nb-num">{{ progressText }}</span>
      <button class="nb-act nb-act--ghost" :disabled="store.running || store.results.length === 0" @click="copyJSON">
        <Icon name="copy" :size="14" />{{ copied === 'json' ? 'Copied!' : 'Copy JSON' }}
      </button>
      <button class="nb-act nb-act--ghost" :disabled="store.running || store.results.length === 0" @click="downloadJSON">
        <Icon name="download" :size="14" />Download JSON
      </button>
      <button class="nb-act nb-act--ghost" :disabled="store.running || store.results.length === 0" @click="copyIPPort">
        <Icon name="copy" :size="14" />{{ copied === 'list' ? 'Copied!' : 'Copy IP:port list' }}
      </button>
      <button class="nb-act nb-act--ghost" :disabled="store.running || store.results.length === 0" @click="downloadIPPort">
        <Icon name="download" :size="14" />Download IP:port
      </button>
      <button class="nb-act nb-act--ghost" :disabled="store.running || store.results.length === 0" @click="store.clear()">
        <Icon name="trash" :size="14" />Clear results
      </button>
    </div>

    <div v-if="store.running" class="cf-progress" role="progressbar" :aria-valuenow="progressPct" aria-valuemin="0" aria-valuemax="100">
      <span :style="{ width: progressPct + '%' }" />
    </div>
    <p v-if="formError" class="nb-json-error">{{ formError }}</p>
    <p v-if="store.error" class="nb-json-error">{{ store.error }}</p>
    <p v-if="applyMsg" class="nb-json-valid">{{ applyMsg }}</p>
    <p v-else-if="store.notice && !store.error" class="muted">{{ store.notice }}</p>

    <div v-if="store.results.length === 0 && !store.running" class="cf-empty muted">
      No results yet. Pick the SNI and ports, then press Scan Cloudflare.
    </div>
    <div v-else class="cf-results">
      <div class="cf-row cf-row--head muted">
        <span>#</span>
        <span>Endpoint</span>
        <span>SNI</span>
        <span>Latency</span>
        <span>TLS</span>
        <span />
      </div>
      <div v-for="(r, i) in shown" :key="r.ip + ':' + r.port + ':' + r.sni" class="cf-row">
        <span class="nb-num muted">{{ i + 1 }}</span>
        <span class="nb-mono">{{ endpoint(r) }}<span v-if="r.family" class="cf-tag">{{ r.family }}</span></span>
        <span class="nb-mono cf-sni">{{ r.sni }}</span>
        <span class="nb-num" :class="latencyClass(r.latencyMs)">{{ r.latencyMs }} ms</span>
        <span class="nb-num">{{ r.tlsVersion || '—' }}</span>
        <span class="cf-actions">
          <button v-if="pickable" class="nb-act nb-act--sm nb-act--primary" @click="emit('pick', r)">
            <Icon name="check" :size="13" />Use
          </button>
          <button v-else class="nb-act nb-act--sm nb-act--ghost" :disabled="applyingKey === r.ip + ':' + r.port" @click="applyToSNI(r)">
            <Icon name="shield" :size="13" />Use for SNI
          </button>
          <button class="nb-act nb-act--sm nb-act--ghost" :title="'Copy ' + endpoint(r)" @click="copyEndpoint(r)">
            <Icon name="copy" :size="13" />{{ copied === r.ip + ':' + r.port ? 'Copied!' : 'Copy' }}
          </button>
        </span>
      </div>
      <div v-if="store.results.length > shown.length" class="muted cf-more">
        <span>{{ showingText }}</span>
        <button class="nb-act nb-act--sm nb-act--ghost" @click="showAll = true">Show all</button>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import Icon from './Icon.vue'
import { copyText } from '../clipboard'
import { useCloudflareScanStore } from '../stores/cloudflareScan'
import type { CloudflareScanRequest, CloudflareScanResult } from '../types'

const PORTS = [443, 2053, 2083, 2087, 2096, 8443]
const PREVIEW_LIMIT = 50

const props = withDefaults(
  defineProps<{
    pickable?: boolean
    compact?: boolean
    initialSNI?: string
  }>(),
  { pickable: false, compact: false, initialSNI: '' },
)
const emit = defineEmits<{
  (e: 'pick', r: CloudflareScanResult): void
}>()

const store = useCloudflareScanStore()

const sni = ref(props.initialSNI || 'www.cloudflare.com')
const ports = ref<number[]>([443])
const timeoutMs = ref(2000)
const samples = ref(8)
const v4 = ref(true)
const v6 = ref(true)
const formError = ref('')
const applyMsg = ref('')
const applyingKey = ref('')
const copied = ref('')
const showAll = ref(false)

const canScan = computed(() => sni.value.trim().length > 0 && ports.value.length > 0 && (v4.value || v6.value) && samples.value >= 1)

const progressTotal = computed(() => store.status.total ?? 0)
const progressDone = computed(() => store.status.done ?? 0)
const progressOk = computed(() => store.status.succeeded ?? 0)
const progressFailed = computed(() => store.status.failed ?? 0)
const progressPct = computed(() => {
  const total = progressTotal.value
  if (total <= 0) return store.running ? 5 : 0
  return Math.max(0, Math.min(100, Math.round((progressDone.value / total) * 100)))
})
const progressText = computed(
  () => `${progressDone.value}/${progressTotal.value} probed · ${progressOk.value} OK · ${progressFailed.value} failed`,
)

const shown = computed(() => (showAll.value || props.compact ? store.results : store.results.slice(0, PREVIEW_LIMIT)))
const showingText = computed(
  () => `Showing the ${shown.value.length} fastest of ${store.results.length} endpoints.`,
)

function endpoint(r: CloudflareScanResult): string {
  return r.ip.includes(':') ? `[${r.ip}]:${r.port}` : `${r.ip}:${r.port}`
}

function latencyClass(ms: number): string {
  if (ms <= 150) return 'cf-lat cf-lat--good'
  if (ms <= 400) return 'cf-lat cf-lat--ok'
  return 'cf-lat cf-lat--slow'
}

async function runScan() {
  formError.value = ''
  applyMsg.value = ''
  const s = sni.value.trim()
  if (!s) {
    formError.value = 'SNI is required.'
    return
  }
  if (ports.value.length === 0) {
    formError.value = 'Select at least one port.'
    return
  }
  if (!v4.value && !v6.value) {
    formError.value = 'Enable IPv4 or IPv6 (or both).'
    return
  }
  const req: CloudflareScanRequest = {
    sni: s,
    ports: [...ports.value].sort((a, b) => a - b),
    timeoutMs: Math.max(100, Math.min(30000, Math.trunc(Number(timeoutMs.value) || 2000))),
    samplesPerRange: Math.max(1, Math.min(256, Math.trunc(Number(samples.value) || 8))),
    includeIPv4: v4.value,
    includeIPv6: v6.value,
  }
  showAll.value = false
  await store.scan(req)
}

async function copyJSON() {
  if (!(await copyText(await store.exportJSON()))) {
    formError.value = 'Copy failed: clipboard unavailable'
    return
  }
  copied.value = 'json'
  window.setTimeout(() => { if (copied.value === 'json') copied.value = '' }, 1500)
}

async function copyIPPort() {
  if (!(await copyText(await store.exportIPPort()))) {
    formError.value = 'Copy failed: clipboard unavailable'
    return
  }
  copied.value = 'list'
  window.setTimeout(() => { if (copied.value === 'list') copied.value = '' }, 1500)
}

function downloadText(filename: string, text: string, mime: string) {
  try {
    const blob = new Blob([text], { type: mime })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = filename
    document.body.appendChild(a)
    a.click()
    document.body.removeChild(a)
    URL.revokeObjectURL(url)
  } catch (e) {
    formError.value = String(e)
  }
}

async function downloadJSON() {
  formError.value = ''
  try {
    downloadText('cloudflare-scan.json', await store.exportJSON(), 'application/json')
  } catch (e) {
    formError.value = String(e)
  }
}

async function downloadIPPort() {
  formError.value = ''
  try {
    downloadText('cloudflare-scan-ip-port.txt', await store.exportIPPort(), 'text/plain')
  } catch (e) {
    formError.value = String(e)
  }
}

async function copyEndpoint(r: CloudflareScanResult) {
  const key = r.ip + ':' + r.port
  if (!(await copyText(endpoint(r)))) {
    formError.value = 'Copy failed: clipboard unavailable'
    return
  }
  copied.value = key
  window.setTimeout(() => { if (copied.value === key) copied.value = '' }, 1500)
}

async function applyToSNI(r: CloudflareScanResult) {
  const key = r.ip + ':' + r.port
  applyingKey.value = key
  applyMsg.value = ''
  try {
    await store.applyToSNI({ ip: r.ip, port: r.port, sni: r.sni })
    applyMsg.value = `Applied ${endpoint(r)} (${r.sni}) to SNI Spoofing.`
  } catch (e) {
    formError.value = String(e)
  } finally {
    applyingKey.value = ''
  }
}

onMounted(() => {
  void store.load()
})
</script>

<style scoped>
.cf-scan { display: flex; flex-direction: column; gap: 10px; min-width: 0; }
.cf-form { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 10px; }
.cf-field { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.cf-checks { display: flex; flex-wrap: wrap; gap: 8px 12px; align-items: center; min-height: 28px; }
.cf-check { display: inline-flex; align-items: center; gap: 4px; white-space: nowrap; }
.cf-hint { margin: 0; font-size: 12px; }
.cf-progress { height: 6px; border-radius: 4px; background: var(--border); overflow: hidden; }
.cf-progress > span { display: block; height: 100%; background: var(--accent); transition: width 0.15s linear; }
.cf-empty { padding: 8px 0; }
.cf-results { display: flex; flex-direction: column; gap: 2px; max-height: 420px; overflow: auto; }
.cf-row { display: grid; grid-template-columns: 34px minmax(170px, 1.4fr) minmax(120px, 1fr) 86px 44px minmax(150px, auto); gap: 8px; align-items: center; padding: 5px 4px; border-radius: 6px; }
.cf-row:not(.cf-row--head):hover { background: var(--row-hover); }
.cf-row--head { font-size: 11px; text-transform: uppercase; letter-spacing: 0.04em; border-bottom: 1px solid var(--border); border-radius: 0; }
.cf-sni { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.cf-tag { margin-left: 6px; font-size: 10px; padding: 1px 5px; border-radius: 4px; background: var(--accent-soft); color: var(--accent); vertical-align: middle; }
.cf-actions { display: flex; gap: 4px; justify-content: flex-end; flex-wrap: wrap; }
.cf-lat { font-variant-numeric: tabular-nums; }
.cf-lat--good { color: var(--state-connected, #059669); }
.cf-lat--ok { color: var(--fg); }
.cf-lat--slow { color: var(--muted); }
.cf-more { padding-top: 6px; }
@media (max-width: 760px) {
  .cf-row { grid-template-columns: 28px minmax(140px, 1.2fr) 80px 40px minmax(120px, auto); }
  .cf-row > :nth-child(3) { display: none; }
}
</style>
