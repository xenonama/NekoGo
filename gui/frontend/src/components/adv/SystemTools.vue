<!-- System tools: proxy, DNS, cache HTTP. Previously re-hosted from the
     old Console -> System section; WireGuard key generation moved to
     Settings -> Tools. Privileges and Protocol Support cards were removed
     (Security covers elevation, and protocol support is no longer shown). -->
<template>
  <div class="net-stack">
    <!-- A) System Proxy (GUI-owned, works with any core) -->
    <div v-if="show('proxy')" id="adv-tool-proxy" class="stg-card">
      <div class="stg-head">
        <span class="stg-head-chip"><Icon name="globe" :size="22" /></span>
        <span class="stg-head-text">
          <span class="stg-head-title">System Proxy</span>
          <span class="stg-head-sub">Point the OS proxy at the GUI-owned local port</span>
        </span>
      </div>
      <div class="stg-row">
        <span class="stg-chip"><Icon name="power" :size="18" /></span>
        <span class="stg-meta">
          <span class="stg-title">Enable system proxy</span>
          <span class="stg-sub">{{ sysProxyNote }}</span>
        </span>
        <span class="stg-ctl">
          <button
            class="stg-toggle"
            :class="{ on: proxyOn }"
            role="switch"
            :aria-checked="proxyOn"
            aria-label="Enable system proxy"
            :disabled="proxyBusy"
            @click="flipProxy"
          >
            <span class="knob" />
          </button>
        </span>
      </div>
      <div v-if="proxyError" class="nb-json-error">{{ proxyError }}</div>
    </div>
    <!-- B) System DNS (sing-box only; the RPC takes no address) -->
    <div v-if="show('dns')" id="adv-tool-dns" class="stg-card">
      <div class="stg-head">
        <span class="stg-head-chip"><Icon name="shield" :size="22" /></span>
        <span class="stg-head-text">
          <span class="stg-head-title">System DNS</span>
          <span class="stg-head-sub">Apply or restore the core's local DNS</span>
        </span>
      </div>
      <div class="toolbar">
        <button class="nb-act nb-act--primary" :disabled="!canUseSys || dnsBusy" @click="applyDNS">
          <Icon name="check" :size="14" />Apply
        </button>
        <button class="nb-act" :disabled="!canUseSys || dnsBusy" @click="restoreDNS">
          <Icon name="refresh" :size="14" />Restore
        </button>
        <span class="muted">{{ singBoxNote }}</span>
      </div>
      <div v-if="dnsMsg" class="nb-json-valid">{{ dnsMsg }}</div>
      <div v-if="dnsError" class="nb-json-error">{{ dnsError }}</div>
    </div>
    <!-- F) Cache HTTP (sing-box only) -->
    <div v-if="show('cache')" id="adv-tool-cache" class="stg-card">
      <div class="stg-head">
        <span class="stg-head-chip"><Icon name="download" :size="22" /></span>
        <span class="stg-head-text">
          <span class="stg-head-title">Cache HTTP</span>
          <span class="stg-head-sub">Fetch a URL into the core ruleset cache</span>
        </span>
      </div>
      <div class="toolbar">
        <input
          v-model="cacheInput"
          class="nb-mono nb-field"
          style="flex: 1; min-width: 180px"
          placeholder="https://example.com/ruleset.srs"
          aria-label="URL to cache"
        />
        <button class="nb-act nb-act--primary" :disabled="!canUseSys || cacheBusy || !cacheInput.trim()" @click="fetchCache">
          <Icon name="download" :size="14" />Fetch and cache
        </button>
      </div>
      <p v-if="!canUseSys" class="muted">{{ singBoxNote }}</p>
      <div v-if="cachePath" class="nb-json-valid nb-mono">Cached at {{ cachePath }}</div>
      <div v-if="cacheError" class="nb-json-error">{{ cacheError }}</div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import Icon from '../Icon.vue'
import { backend } from '../../api'
import { useConnectionStore } from '../../stores/connection'

// Section filter for the System workspace: each Panel mounts one
// SystemTools with a single key (proxy/dns/cache). Null renders
// everything (legacy full list).
const props = withDefaults(
  defineProps<{ only?: string[] | null }>(),
  { only: null },
)

function show(...keys: string[]): boolean {
  return !props.only || keys.some((k) => props.only!.includes(k))
}

const connection = useConnectionStore()

// --- Phase D tool cards: system-level RPCs. ---
/** xray and mihomo expose no nekogo_core RPCs (Go: noCoreRPCs), so the
 *  sing-box-only cards stay disabled on both instead of offering a call
 *  that would dial a core which is not running. */
const coreWithoutRPCs = computed(
  () => connection.status.core === 'xray' || connection.status.core === 'mihomo',
)
const sysRunning = computed(() => connection.status.running)
/** sing-box-only controls need a RUNNING sing-box core. */
const canUseSys = computed(() => sysRunning.value && !coreWithoutRPCs.value)
/** The system-proxy toggle works regardless of connection state: the GUI
 *  owns the OS proxy and falls back to the configured mixed port when no
 *  core is running (so it starts working as soon as Connect comes up). */
const sysProxyNote = computed(() =>
  proxyOn.value
    ? 'OS proxy points at the GUI-owned local port'
    : 'Works without connecting: points the OS proxy at the configured mixed port',
)
/** DNS and Cache HTTP are sing-box-only RPCs and still need a live core. */
const singBoxNote = computed(() => {
  if (!sysRunning.value) return 'Connect first'
  if (coreWithoutRPCs.value) return 'sing-box only'
  return '127.0.0.1:mixed port via the GUI'
})

// A) System proxy toggle (requested state only; errors revert it).
const proxyOn = ref(false)
const proxyBusy = ref(false)
const proxyError = ref('')

async function flipProxy() {
  const next = !proxyOn.value
  proxyBusy.value = true
  proxyError.value = ''
  try {
    if (next) await backend.enableSystemProxyGUI()
    else await backend.disableSystemProxyGUI()
  } catch (e) {
    proxyError.value = String(e)
  } finally {
    proxyBusy.value = false
  }
  // Re-read the OS instead of painting `next`: the switch is not ours
  // to claim. A call that was refused (a registry the administrator
  // owns, no usable port) used to render as if it had worked, and the
  // card then sent the opposite verb on the next click.
  await refreshProxyState()
}

// B) System DNS apply/restore (the RPC takes no address).
// BUG-011: shared dnsBusy (mirrors proxyBusy) disables both buttons
// until settle — without it Apply+Restore double-clicks race and the
// last-to-resolve message can describe the opposite adapter state.
const dnsMsg = ref('')
const dnsError = ref('')
const dnsBusy = ref(false)

async function applyDNS() {
  if (dnsBusy.value) return
  dnsBusy.value = true
  dnsMsg.value = ''
  dnsError.value = ''
  try {
    await backend.setSystemDNS(false)
    dnsMsg.value = 'Core DNS applied.'
  } catch (e) {
    dnsError.value = String(e)
  } finally {
    dnsBusy.value = false
  }
}

async function restoreDNS() {
  if (dnsBusy.value) return
  dnsBusy.value = true
  dnsMsg.value = ''
  dnsError.value = ''
  try {
    await backend.setSystemDNS(true)
    dnsMsg.value = 'System DNS restored.'
  } catch (e) {
    dnsError.value = String(e)
  } finally {
    dnsBusy.value = false
  }
}

// F) Cache HTTP (sing-box only).
const cacheInput = ref('')
const cacheBusy = ref(false)
const cachePath = ref('')
const cacheError = ref('')

async function fetchCache() {
  cacheBusy.value = true
  cachePath.value = ''
  cacheError.value = ''
  try {
    cachePath.value = await backend.cacheHTTP(cacheInput.value.trim())
  } catch (e) {
    cacheError.value = String(e)
  } finally {
    cacheBusy.value = false
  }
}

// BUG-010: reconcile the proxy toggle with the ACTUAL OS switch on
// mount — a crash leftover, external change, or restart otherwise leaves
// it showing OFF while the OS proxy is ON (and the first click sends
// Enable instead of Disable).
async function refreshProxyState() {
  try {
    proxyOn.value = await backend.getSystemProxyState()
  } catch {
    /* keep local state when unreadable */
  }
}

// Connecting/disconnecting is the other way the OS switch moves under this
// card: proxy mode turns it on, TUN mode leaves autoProxyOn to revert it.
// Mount alone leaves the toggle stale (and the next click sends the wrong
// verb). App.vue owns the poller, so the core state arrives without an
// acquire here.
watch(() => connection.status.running, () => void refreshProxyState())

onMounted(() => {
  void refreshProxyState()
})
</script>
