<!-- WireGuard key generator -> Proxies flow (Settings -> Tools).
     Generates a local keypair (private key + auto-derived public key),
     fills the clean endpoint from the shared Cloudflare TLS scanner,
     previews the config in the currently selected core's schema and
     saves a ready-to-connect native WireGuard profile to Proxies. -->
<template>
  <div class="wg-gen" id="tool-wg-generator">
    <div class="stg-head">
      <span class="stg-head-chip"><Icon name="shield" :size="22" /></span>
      <span class="stg-head-text">
        <span class="stg-head-title">WireGuard Key Generator</span>
        <span class="stg-head-sub">Generate keys, pick a scanned clean endpoint, preview and add to Proxies</span>
      </span>
    </div>

    <div class="wg-grid">
      <div class="wg-field wg-field--wide">
        <label class="muted" for="wg-name">Profile name</label>
        <input id="wg-name" v-model="name" class="stg-text" type="text" :placeholder="defaultName" aria-label="Profile name" />
      </div>

      <div class="wg-field wg-field--wide">
        <label class="muted" for="wg-priv">Private Key</label>
        <div class="wg-inline">
          <input
            id="wg-priv"
            v-model="privateKey"
            class="stg-text nb-mono"
            :type="showKey ? 'text' : 'password'"
            autocomplete="off"
            spellcheck="false"
            placeholder="Generate or paste a WireGuard private key"
            aria-label="Private Key"
            data-no-i18n
          />
          <button class="nb-act nb-act--sm nb-act--ghost" :title="showKey ? 'Hide private key' : 'Show private key'" @click="showKey = !showKey">
            <Icon :name="showKey ? 'eye-off' : 'eye'" :size="14" />{{ showKey ? 'Hide' : 'Show' }}
          </button>
          <button class="nb-act nb-act--sm nb-act--ghost" title="Copy private key" @click="copy('priv', privateKey)">
            <Icon name="copy" :size="13" />{{ copied === 'priv' ? 'Copied!' : 'Copy' }}
          </button>
          <button class="nb-act nb-act--sm nb-act--primary" :disabled="keyBusy" @click="generateKeys">
            <Icon name="bolt" :size="13" />{{ keyBusy ? 'Generating…' : 'Generate' }}
          </button>
        </div>
      </div>

      <div class="wg-field wg-field--wide">
        <label class="muted" for="wg-pub">Public Key (derived from Private Key)</label>
        <div class="wg-inline">
          <input
            id="wg-pub"
            class="stg-text nb-mono"
            type="text"
            readonly
            :value="derivedPublicKey"
            placeholder="Auto-derived from the private key"
            aria-label="Public Key"
            data-no-i18n
          />
          <button class="nb-act nb-act--sm nb-act--ghost" :disabled="!derivedPublicKey" title="Copy public key" @click="copy('pub', derivedPublicKey)">
            <Icon name="copy" :size="13" />{{ copied === 'pub' ? 'Copied!' : 'Copy' }}
          </button>
        </div>
        <span v-if="deriveError" class="nb-json-error">{{ deriveError }}</span>
      </div>

      <div class="wg-field wg-field--wide">
        <label class="muted" for="wg-ip">Clean IP</label>
        <div class="wg-inline">
          <input
            id="wg-ip"
            v-model="cleanIp"
            class="stg-text nb-mono"
            type="text"
            placeholder="e.g. 162.159.192.1 or a scanned Cloudflare IP"
            aria-label="Clean IP"
            data-no-i18n
          />
          <button class="nb-act nb-act--sm nb-act--accent" @click="pickerOpen = true">
            <Icon name="search" :size="13" />Scan ▾
          </button>
        </div>
        <span v-if="lastPicked" class="muted wg-picked">Picked from scanner: <span class="nb-mono">{{ lastPicked }}</span></span>
      </div>

      <div class="wg-field">
        <label class="muted" for="wg-port">Port</label>
        <input id="wg-port" v-model.number="port" class="stg-num" type="number" min="1" max="65535" aria-label="Port" />
      </div>

      <div class="wg-field wg-field--wide">
        <label class="muted" for="wg-peer">Server Public Key</label>
        <input
          id="wg-peer"
          v-model="serverPublicKey"
          class="stg-text nb-mono"
          type="text"
          spellcheck="false"
          placeholder="Peer/server public key from your WireGuard server"
          aria-label="Server Public Key"
          data-no-i18n
        />
      </div>

      <div class="wg-field">
        <label class="muted" for="wg-addr">Address</label>
        <input id="wg-addr" v-model="address" class="stg-text nb-mono" type="text" placeholder="172.16.0.2/32" aria-label="Address" data-no-i18n />
      </div>

      <div class="wg-field">
        <label class="muted" for="wg-mtu">MTU</label>
        <input id="wg-mtu" v-model.number="mtu" class="stg-num" type="number" min="576" max="65535" aria-label="MTU" />
      </div>

      <div class="wg-field">
        <label class="muted" for="wg-res">Reserved (optional, WARP)</label>
        <input id="wg-res" v-model="reserved" class="stg-text nb-mono" type="text" placeholder="0,0,0" aria-label="Reserved" data-no-i18n />
      </div>

      <div class="wg-field">
        <label class="muted" for="wg-ka">Keepalive (s)</label>
        <input id="wg-ka" v-model.number="keepalive" class="stg-num" type="number" min="0" max="65535" aria-label="Keepalive" />
      </div>
    </div>

    <p class="muted wg-note">{{ engineNote }}</p>

    <div class="toolbar">
      <button class="nb-act nb-act--primary" :disabled="previewBusy || addBusy" @click="preview">
        <Icon name="code" :size="14" />{{ previewBusy ? 'Building…' : 'Preview Config' }}
      </button>
      <button class="nb-act nb-act--accent" :disabled="addBusy || previewBusy" @click="addToProxies">
        <Icon name="plus" :size="14" />{{ addBusy ? 'Adding…' : 'Add Config → Proxies' }}
      </button>
      <span v-if="addedName" class="nb-json-valid">
        Added "{{ addedName }}" to Proxies.
        <button class="nb-act nb-act--sm nb-act--primary" @click="emit('navigate', 'proxies')">Open Proxies</button>
      </span>
      <span v-if="formError" class="nb-json-error">{{ formError }}</span>
    </div>

    <div v-if="previewText" class="wg-preview">
      <div class="sni-preview-head">
        <span>Config preview ({{ engineLabel }})</span>
        <button class="nb-act nb-act--sm nb-act--ghost" @click="copy('preview', previewText)">
          <Icon name="copy" :size="13" />{{ copied === 'preview' ? 'Copied!' : 'Copy' }}
        </button>
      </div>
      <pre class="nb-raw nb-json wg-preview-pre" data-no-i18n>{{ previewText }}</pre>
    </div>

    <CloudflarePicker :show="pickerOpen" initial-sni="www.cloudflare.com" @close="pickerOpen = false" @pick="onPick" />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import Icon from './Icon.vue'
import CloudflarePicker from './CloudflarePicker.vue'
import { backend } from '../api'
import { copyText } from '../clipboard'
import { useProfilesStore } from '../stores/profiles'
import { useSettingsStore } from '../stores/settings'
import type { CloudflareScanResult, Profile } from '../types'

const emit = defineEmits<{
  (e: 'added', p: Profile): void
  (e: 'navigate', view: 'proxies'): void
}>()

const profiles = useProfilesStore()
const settings = useSettingsStore()

const name = ref('')
const privateKey = ref('')
const derivedPublicKey = ref('')
const deriveError = ref('')
const showKey = ref(false)
const serverPublicKey = ref('')
const cleanIp = ref('')
const port = ref(51820)
const address = ref('172.16.0.2/32')
const mtu = ref(1420)
const reserved = ref('')
const keepalive = ref(25)

const keyBusy = ref(false)
const previewBusy = ref(false)
const addBusy = ref(false)
const previewText = ref('')
const formError = ref('')
const addedName = ref('')
const pickerOpen = ref(false)
const lastPicked = ref('')
const copied = ref('')

const defaultName = computed(() => (cleanIp.value.trim() ? `WireGuard ${cleanIp.value.trim()}` : 'WireGuard'))

const engineLabel = computed(() => {
  switch (settings.settings.coreEngine) {
    case 'upstream': return 'sing-box'
    case 'xray': return 'Xray'
    case 'mihomo': return 'mihomo'
    default: return 'NekoGo Core (sing-box)'
  }
})
const engineNote = computed(
  () => `Preview and the saved profile follow the selected Core engine (Settings → Connection → Core engine): ${engineLabel.value}. NekoGo renders the matching schema (sing-box, Xray or mihomo) from these fields.`,
)

let deriveTimer: number | undefined
let deriveGen = 0

async function derivePublic() {
  const key = privateKey.value.trim()
  deriveError.value = ''
  const gen = ++deriveGen
  if (!key) {
    derivedPublicKey.value = ''
    return
  }
  if (!backend.available()) {
    derivedPublicKey.value = ''
    return
  }
  try {
    const pub = await backend.deriveWgPublicKey(key)
    if (gen === deriveGen) derivedPublicKey.value = pub
  } catch (e) {
    if (gen === deriveGen) {
      derivedPublicKey.value = ''
      deriveError.value = `Cannot derive public key: ${String(e)}`
    }
  }
}

watch(privateKey, () => {
  window.clearTimeout(deriveTimer)
  deriveTimer = window.setTimeout(() => void derivePublic(), 150)
})

async function generateKeys() {
  if (keyBusy.value) return
  keyBusy.value = true
  formError.value = ''
  try {
    const pair = await backend.genWgKeyPair()
    privateKey.value = pair.privateKey
    derivedPublicKey.value = pair.publicKey
    // Derive through the same RPC the watch uses so invalid/blank keys
    // cannot leave a stale public key on screen.
    await derivePublic()
  } catch (e) {
    formError.value = String(e)
  } finally {
    keyBusy.value = false
  }
}

function onPick(r: CloudflareScanResult) {
  cleanIp.value = r.ip
  port.value = r.port
  lastPicked.value = `${r.ip.includes(':') ? `[${r.ip}]` : r.ip}:${r.port} · ${r.sni} · ${r.latencyMs} ms`
}

function buildProfile(): Profile {
  const ip = cleanIp.value.trim()
  if (!ip) throw new Error('Clean IP is required (use Scan to pick a Cloudflare endpoint or type one).')
  const p = Number(port.value)
  if (!Number.isInteger(p) || p < 1 || p > 65535) throw new Error(`Port must be 1..65535 (got ${port.value})`)
  if (!privateKey.value.trim()) throw new Error('Private Key is required (press Generate).')
  if (!serverPublicKey.value.trim()) throw new Error('Server Public Key is required.')
  return {
    id: '',
    name: name.value.trim() || defaultName.value,
    core: 0,
    protocol: 'wireguard',
    address: ip,
    port: p,
    wireGuardPrivateKey: privateKey.value.trim(),
    wireGuardPeerPublicKey: serverPublicKey.value.trim(),
    wireGuardAddress: address.value.trim() || '172.16.0.2/32',
    wireGuardMtu: Number(mtu.value) || 1420,
    wireGuardReserved: reserved.value.trim(),
    wireGuardKeepalive: Number(keepalive.value) || 25,
  }
}

async function preview() {
  if (previewBusy.value) return
  formError.value = ''
  addedName.value = ''
  try {
    const p = buildProfile()
    if (!backend.available()) throw new Error('Backend unavailable (dev mode).')
    previewBusy.value = true
    previewText.value = await backend.previewProfileConfig(p, '')
  } catch (e) {
    previewText.value = ''
    formError.value = String(e)
  } finally {
    previewBusy.value = false
  }
}

async function addToProxies() {
  if (addBusy.value) return
  formError.value = ''
  addedName.value = ''
  try {
    const p = buildProfile()
    addBusy.value = true
    const saved = await profiles.save(p)
    addedName.value = saved.name
    emit('added', saved)
  } catch (e) {
    formError.value = String(e)
  } finally {
    addBusy.value = false
  }
}

async function copy(key: string, text: string) {
  const value = String(text ?? '')
  if (!value) return
  if (!(await copyText(value))) {
    formError.value = 'Copy failed: clipboard unavailable'
    return
  }
  copied.value = key
  window.setTimeout(() => { if (copied.value === key) copied.value = '' }, 1500)
}

onMounted(() => {
  if (backend.available()) void generateKeys()
})
onUnmounted(() => window.clearTimeout(deriveTimer))
</script>

<style scoped>
.wg-gen { display: flex; flex-direction: column; gap: 12px; }
.wg-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 10px 12px; }
.wg-field { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.wg-field--wide { grid-column: span 2; }
.wg-inline { display: flex; gap: 6px; align-items: center; min-width: 0; }
.wg-inline > input { flex: 1; min-width: 0; }
.wg-picked { font-size: 12px; }
.wg-note { margin: 0; font-size: 12px; }
.wg-preview { display: flex; flex-direction: column; gap: 6px; }
.wg-preview-pre { margin: 0; padding: 10px; max-height: 360px; overflow: auto; border-radius: 8px; border: 1px solid var(--border); background: var(--input); white-space: pre; }
@media (max-width: 720px) {
  .wg-field--wide { grid-column: span 1; }
  .wg-inline { flex-wrap: wrap; }
}
</style>
