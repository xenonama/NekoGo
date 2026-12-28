<template>
  <div class="panel">
    <h3>{{ model.id ? 'Edit profile' : 'Add profile' }}</h3>
    <div class="form-grid">
      <label>Name</label><input v-model="model.name" />
      <label>Core</label>
      <PickSelect
        v-if="model.rawOutbound?.trim()"
        :model-value="String(model.core)"
        icon="power"
        title="Raw outbound format"
        aria-label="Raw outbound format"
        quiet
        :options="coreOptions"
        @update:model-value="model.core = Number($event) as Profile['core']"
      />
      <span v-else-if="model.core === 2" class="muted">SNI Spoofing</span>
      <span v-else class="muted">Uses Settings → Connection → Core engine</span>
      <p v-if="model.rawOutbound?.trim()" class="muted">Selects the engine whose JSON schema this raw outbound uses.</p>
      <p v-if="model.core === 2 && !model.rawOutbound?.trim()" class="muted">Routes trojan/vless through the built-in sni-spoof core. Requires admin + WinDivert (Windows only).</p>
      <p v-if="model.core === 3 && model.rawOutbound?.trim()" class="muted">Runs mihomo.exe (Clash Meta) with this profile as its only proxy. Needs mihomo.exe in the bin folder; traffic and the connection table come from its own controller.</p>
      <label>Protocol</label>
      <PickSelect v-model="model.protocol" icon="globe" title="Protocol" aria-label="Protocol" quiet :options="protocolOptions" />
      <p v-if="rawOnlyProtocol" class="muted">Hysteria 2 and TUIC need a Raw outbound JSON entry below; the form fields above do not configure them.</p>
      <p v-if="model.protocol === 'aether'" class="muted">Runs the Aether engine next to sing-box (like PattNG): the profile dials its internal SOCKS listener.</p>
      <AetherFields v-if="model.protocol === 'aether'" :model="model" />
      <!-- Aether carries its own endpoint rows, behind the gates that
           decide whether the profile has an endpoint at all. -->
      <template v-if="model.protocol !== 'aether'">
        <label>Address</label>
        <div class="nb-wg-inline">
          <input v-model="model.address" placeholder="example.com" aria-label="Address" />
          <button v-if="wireGuardMode" class="nb-act nb-act--sm nb-act--accent" title="Pick a scanned Cloudflare endpoint" @click="pickerOpen = true">
            <Icon name="search" :size="13" />Scan ▾
          </button>
        </div>
        <label>Port</label><input v-model.number="model.port" type="number" />
      </template>
      <template v-if="wireGuardMode">
        <label>WireGuard Private Key</label>
        <div class="nb-wg-inline">
          <input v-model="model.wireGuardPrivateKey" class="nb-mono" data-no-i18n placeholder="base64 private key" />
          <button class="nb-act nb-act--sm nb-act--ghost" title="Paste private key" @click="pasteWgKey('private')">
            <Icon name="clipboard" :size="13" />Paste
          </button>
        </div>
        <label>Server Public Key</label>
        <div class="nb-wg-inline">
          <input v-model="model.wireGuardPeerPublicKey" class="nb-mono" data-no-i18n placeholder="base64 peer public key" />
          <button class="nb-act nb-act--sm nb-act--ghost" title="Paste server public key" @click="pasteWgKey('peer')">
            <Icon name="clipboard" :size="13" />Paste
          </button>
        </div>
        <label>WireGuard Address</label>
        <input v-model="model.wireGuardAddress" class="nb-mono" data-no-i18n placeholder="172.16.0.2/32" />
        <label>WireGuard MTU</label>
        <input v-model.number="model.wireGuardMtu" type="number" min="576" max="65535" placeholder="1420" />
        <label>WireGuard Reserved (optional)</label>
        <input v-model="model.wireGuardReserved" class="nb-mono" data-no-i18n placeholder="0,0,0" />
        <label>WireGuard Keepalive (s)</label>
        <input v-model.number="model.wireGuardKeepalive" type="number" min="0" max="65535" placeholder="25" />
      </template>
      <label>ID / Password</label><input v-model="model.idOrPassword" placeholder="uuid or password" />
      <label>Method (ss)</label><input v-model="model.method" placeholder="aes-256-gcm" />
      <label>Network</label>
      <PickSelect v-model="model.network" icon="wifi" title="Network" aria-label="Network" quiet :options="networkOptions" />
      <label>TLS</label><input type="checkbox" v-model="model.tls" />
      <label>SNI</label><input v-model="model.serverName" />
      <label>Fingerprint</label><input v-model="model.fingerprint" placeholder="chrome" />
      <label>TLS fingerprint</label>
      <PickSelect v-model="model.tlsFingerprint" icon="tune" title="TLS fingerprint" aria-label="TLS fingerprint" quiet :options="tlsFingerprintOptions" />
      <label>Fragment mode</label>
      <PickSelect v-model="model.tlsFragment" icon="code" title="Fragment mode" aria-label="Fragment mode" quiet :options="tlsFragmentOptions" />
      <label>Fragment length</label><input v-model="model.tlsFragmentLen" placeholder="10-20" />
      <label>Fragment interval (ms)</label><input v-model.number="model.tlsFragmentInt" type="number" min="0" />
      <label>Mux</label><input type="checkbox" v-model="model.muxEnabled" />
      <label>Mux protocol</label>
      <PickSelect v-model="model.muxProtocol" icon="layers" title="Mux protocol" aria-label="Mux protocol" quiet :options="muxProtocolOptions" />
      <label>Mux concurrency</label><input v-model.number="model.muxConcurrency" type="number" min="0" max="1024" placeholder="0 = core default" />
      <label>REALITY</label><input type="checkbox" v-model="model.realityEnabled" />
      <label>REALITY pubkey</label><input v-model="model.realityPublicKey" />
      <label>REALITY shortId</label><input v-model="model.realityShortId" />
      <label>Flow</label><input v-model="model.flow" placeholder="xtls-rprx-vision" />
      <label>Path / Service</label><input v-model="model.path" />
      <label>Host</label><input v-model="model.host" />
      <label>Dial mode</label>
      <input
        v-model="model.dialMode"
        class="nb-mono"
        list="dial-mode-presets"
        placeholder="oob.0 / ttl.10 / Decoy222.auto.chatgpt.com"
        aria-label="Dial mode"
      />
      <datalist id="dial-mode-presets">
        <option value="oob.0" />
        <option value="oob.0,0" />
        <option value="ttl.10" />
        <option value="Decoy222.auto.chatgpt.com" />
      </datalist>
      <p class="muted" style="grid-column: 1 / -1">
        Xray streamSettings.sockopt.dialMode (oob/ttl/Decoy222). Presets and Decoy222 come from
        PattN by Patterniha (patterniha/PattN); Decoy222 requires patterniha/Xray-core.
      </p>
      <label>Raw outbound JSON</label><textarea v-model="model.rawOutbound" rows="3" placeholder='{"type":"vless",...} or xray outbound' />
      <label>Test URL</label><input v-model="model.testUrl" />
    </div>
    <div v-if="validation && validation.issues?.length && (model.name || model.address)" class="nb-preflight" :class="{ 'nb-preflight--error': !validation.ok }" role="status">
      <div v-for="(issue, idx) in validation.issues" :key="idx" class="nb-preflight-row" :class="'is-' + issue.severity">
        <Icon :name="issue.severity === 'error' ? 'warn' : 'info'" :size="14" />
        <span>{{ issue.message }}</span>
      </div>
      <p v-if="!validation.ok" class="nb-preflight-note">
        These errors block Connect. Save still stores the draft so it can be fixed later.
      </p>
    </div>
    <div class="toolbar" style="padding: 12px 0 0">
      <button class="nb-act nb-act--primary" :disabled="saving" @click="save">
        <Icon name="check" :size="14" />{{ saving ? 'Saving…' : 'Save' }}
      </button>
      <button class="nb-act nb-act--ghost" :disabled="saving" @click="$emit('cancel')">
        <Icon name="x" :size="14" />Cancel
      </button>
      <span v-if="err" class="latency-bad">{{ err }}</span>
    </div>
    <CloudflarePicker :show="pickerOpen" @close="pickerOpen = false" @pick="onWgPick" />
  </div>
</template>

<script setup lang="ts">
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import { backend } from '../api'
import { readText } from '../clipboard'
import { useProfilesStore } from '../stores/profiles'
import { aetherPortUnused } from '../aether'
import type { CloudflareScanResult, Profile, ProfileValidation } from '../types'
import AetherFields from './AetherFields.vue'
import CloudflarePicker from './CloudflarePicker.vue'
import Icon from './Icon.vue'
import PickSelect from './PickSelect.vue'

const coreOptions = [
  { value: '0', label: 'sing-box (nekogo_core)' },
  { value: '1', label: 'xray' },
  { value: '3', label: 'mihomo (Clash Meta)' },
]
const protocolOptions = ['vless', 'vmess', 'trojan', 'shadowsocks', 'socks', 'http', 'wireguard', 'hysteria2', 'tuic', 'aether']
  .map((v) => ({ value: v, label: v }))
// These two exist in the dropdown for discoverability only: the form
// has no fields for them and the backend rejects them until a Raw
// outbound JSON object is supplied. WireGuard is natively mapped now
// (typed fields below + Settings -> Tools generator).
const rawOnlyProtocols = ['hysteria2', 'tuic']
// Networks both renderers can carry: kcp/h2 were dropped because sing-box
// rejects kcp and Xray removed the HTTP transport, and neither profile
// field set expresses their parameters (rawOutbound still can).
const networkOptions = ['tcp', 'ws', 'grpc', 'xhttp', 'httpupgrade', 'quic'].map((v) => ({ value: v, label: v }))
const tlsFingerprintOptions = [
  { value: '', label: 'none (use Fingerprint)' },
  ...['chrome', 'firefox', 'safari', 'ios', 'android', 'edge', '360', 'qq', 'random', 'randomized', 'unsafe']
    .map((v) => ({ value: v, label: v })),
]
const tlsFragmentOptions = [
  { value: '', label: 'off' },
  ...['tlshello', '1-1', '1-2', '1-3', '1-5'].map((v) => ({ value: v, label: v })),
]
const muxProtocolOptions = [
  { value: '', label: 'h2mux (default)' },
  ...['h2mux', 'smux', 'yamux'].map((v) => ({ value: v, label: v })),
]

const props = defineProps<{ profile: Profile | null }>()
const emit = defineEmits(['saved', 'cancel'])
const profiles = useProfilesStore()
const err = ref('')

const blank: Profile = { id: '', name: '', core: 1, protocol: 'vless', address: '', port: 443, network: 'tcp' }
// fullBlank extends blank with every optional key the form can touch,
// set to its empty/zero value. The watcher overlays the incoming
// profile ON TOP of this (see applyProfile), so keys absent from the
// new profile are actively cleared instead of leaking from the
// previously edited profile (frontend BUG-002: edit-then-add kept
// e.g. method/flow/realityPublicKey on the wrong profile).
const fullBlank: Profile = {
  ...blank,
  idOrPassword: '',
  method: '',
  alterId: 0,
  security: '',
  tls: false,
  serverName: '',
  fingerprint: '',
  realityEnabled: false,
  realityPublicKey: '',
  realityShortId: '',
  realitySpiderX: '',
  flow: '',
  path: '',
  host: '',
  alpn: '',
  allowInsecure: false,
  tlsFingerprint: '',
  tlsFragment: '',
  tlsFragmentLen: '',
  tlsFragmentInt: 0,
  dialMode: '',
  muxEnabled: false,
  muxProtocol: '',
  muxConcurrency: 0,
  rawOutbound: '',
  wireGuardPrivateKey: '',
  wireGuardPeerPublicKey: '',
  wireGuardAddress: '172.16.0.2/32',
  wireGuardMtu: 1420,
  wireGuardReserved: '',
  wireGuardKeepalive: 25,
  testUrl: '',
  aether: {
    protocol: '', transport: '', scanMode: '', obfuscation: '', ipVersion: '',
    masqueSni: '', fingerprint: '', dns: '', exitLoc: '', wiwOuter: '', wiwInner: '',
    fragment: false, fragmentSize: '', fragmentDelay: '', ech: false, echDns: '',
    echDomain: '', command: '', psiphon: '', psiphonMode: '', psiphonCdnIps: '',
    psiphonCdnSni: '', psiphonCdnSets: '', psiphonRegion: '', psiphonBundledList: undefined,
    tor: '', torBridges: '', torBridgeLines: '', torRelays: '',
  },
  group: '',
  lastConnectedAt: '',
  lastLatency: 0,
  lastTestedAt: '',
  countryCode: '',
  countryName: '',
  countryAt: '',
}
const model = reactive<Profile>({ ...blank })
const rawOnlyProtocol = computed(() => rawOnlyProtocols.includes(model.protocol) && !model.rawOutbound?.trim())
const wireGuardMode = computed(() => model.protocol === 'wireguard' && !model.rawOutbound?.trim())
const pickerOpen = ref(false)

function onWgPick(r: CloudflareScanResult) {
  model.address = r.ip
  model.port = r.port
  pickerOpen.value = false
}

async function pasteWgKey(target: 'private' | 'peer') {
  err.value = ''
  const raw = (await readText()).trim()
  if (!raw) {
    err.value = 'Paste failed: clipboard is empty or unavailable.'
    return
  }
  if (target === 'private') model.wireGuardPrivateKey = raw
  else model.wireGuardPeerPublicKey = raw
}

// BUG-007: busy guard — without it a double-click fires two concurrent
// saves and a new profile gets two fresh ids (duplicates).
const saving = ref(false)
// Live preflight: the same backend rules Save/Connect apply, shown while
// the user types. Debounced so a fast typist does not spawn a call per key.
const validation = ref<ProfileValidation | null>(null)
let validateTimer: number | undefined
let validateGen = 0

function scheduleValidation() {
  window.clearTimeout(validateTimer)
  validateTimer = window.setTimeout(runValidation, 250)
}

async function runValidation() {
  if (!backend.available()) {
    validation.value = null
    return
  }
  const gen = ++validateGen
  try {
    const result = await backend.validateProfile({ ...model, aether: { ...model.aether } })
    if (gen === validateGen) validation.value = result
  } catch {
    if (gen === validateGen) validation.value = null
  }
}

watch(model, scheduleValidation, { deep: true, immediate: true })
onUnmounted(() => window.clearTimeout(validateTimer))

function applyProfile(p: Profile | null) {
  // Reset every field to the full defaults first, then overlay the
  // incoming profile. Keys absent from p stay at their empty value.
  // aether is a nested object, so it is spread too: sharing it made the
  // form alias fullBlank.aether (every new profile inherited the last
  // edits) or the live store row (Cancel kept the edits).
  Object.assign(model, { ...fullBlank, aether: { ...fullBlank.aether } })
  if (p) {
    Object.assign(model, p, { aether: { ...fullBlank.aether, ...(p.aether ?? {}) } })
  }
}

watch(() => props.profile, (p) => applyProfile(p), { immediate: true })

// Aether rides the sing-box core (the engine hosts its listener); keep
// the core selection consistent when a profile switches protocol in and
// out of aether, and seed a default aether settings object.
watch(() => model.protocol, (proto, old) => {
  if (!model.aether) model.aether = { ...fullBlank.aether }
  if (proto === 'aether' && (!model.aether.protocol || old === 'aether')) {
    if (!model.aether.protocol) model.aether.protocol = 'masque'
  }
  if (proto === 'aether' && old !== undefined && old !== 'aether' && model.core !== 0) {
    model.core = 0
  }
})

async function save() {
  if (saving.value) return
  // BUG-007: fail fast on the save path like Edit-as-JSON does, instead
  // of persisting port 0/99999 that only dies slowly at Connect. Raw
  // passthrough profiles bypass the check (backend-legal: port unused).
  // So does an Aether profile whose endpoint row is hidden — two hops, or
  // a carrier-only run — and one whose hand-written command names its own
  // listener (the engine port stands, profile port unused).
  if (!model.rawOutbound && !aetherPortUnused(model.protocol, model.aether)
    && !(model.protocol === 'aether' && model.aether?.command?.trim()
      && /--(?:tor-bind|psiphon-bind|socks-listen|bind|listener|listen)\b/.test(model.aether.command))) {
    const port = Number(model.port)
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      err.value = `Port must be 1..65535 (got ${model.port})`
      return
    }
  }
  saving.value = true
  err.value = ''
  try {
    await profiles.save({ ...model })
    emit('saved')
  } catch (e) {
    err.value = String(e)
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.nb-wg-inline { display: flex; gap: 6px; align-items: center; min-width: 0; }
.nb-wg-inline > input { flex: 1; min-width: 0; }
</style>
