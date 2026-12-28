<!-- SNI Spoofing tab: status + Psiphon chain + engine options + IP list +
     decoy-SNI list + live stats + engine logs for the sni-spoof core.
     All state comes from the backend (SpoofGetStatus/Stats/Config):
     Stop never flips an optimistic flag — every click round-trips and the
     card re-renders from the next poll. Starting happens through Connect
     (Home / Proxies) for the selected profile; the Psiphon chain button
     below is the only start path this tab owns.
     The engine always dials the checked IPs and rotates the checked decoy
     SNIs. Every row has a "Ping & use" button: an IP is probed against the
     pinned SNI and, when it passes, selected as the primary IP; an SNI is
     resolved over DoH, probed, and its IP is added to the pool and pinned
     as the primary endpoint together with the SNI. -->
<template>
  <div class="nb-card nb-page">
    <h3>SNI Spoofing</h3>
    <p class="muted">Requires admin + WinDivert (Windows only).</p>
    <div v-if="msg" class="muted">{{ msg }}</div>
    <div v-if="err" class="latency-bad">{{ err }}</div>
  </div>

  <!-- 1. Status -->
  <div class="nb-card nb-page">
    <h3>Status</h3>
    <div v-if="spoofable.length === 0 && convertible.length === 0" class="muted">
      No eligible profile. Import a trojan/vless link over TLS+WS in Proxies (direct domain or chained 127.0.0.1 address) — it will be offered here for the SNI spoof core.
    </div>
    <!-- Status row: stg-meta holds the state pill (+ subs), stg-ctl holds
         the Stop control. Starting happens through Connect (Home / Proxies)
         for the selected profile — there is no separate engine-only start
         and no profile picker here. The shared .stg-row grid is a 40px
         chip slot — wrong for this card, so it gets its own template. -->
    <div class="stg-row stg-row--status">
      <span class="stg-meta">
        <span class="stg-title">
          <span class="nb-pill" :class="status.running ? 'is-on' : ''">{{ status.running ? 'Running' : 'Stopped' }}</span>
        </span>
        <span v-if="status.running" class="stg-sub nb-num">Listening on 127.0.0.1:{{ status.listenPort }} ?· uptime {{ uptimeText }}</span>
        <span v-if="status.lastError" class="stg-sub latency-bad">{{ status.lastError }}</span>
        <span v-if="!status.running" class="stg-sub">Connect a spoof profile from Home or Proxies to run it.</span>
      </span>
      <span v-if="status.running" class="stg-ctl">
        <button class="nb-act nb-act--warn" :disabled="busy" @click="stop">
          <Icon name="minus" :size="14" />Stop
        </button>
      </span>
    </div>
    <div class="sni-status-grid">
      <div class="sni-status-k">Pinned IP</div>
      <div class="sni-status-v">
        <span class="mono">{{ selectedIp || '—' }}</span>
        <span class="sni-status-sub" :class="pinIp.cls">{{ pinIp.text }}</span>
      </div>
      <div class="sni-status-k">Pinned SNI</div>
      <div class="sni-status-v">
        <span class="mono">{{ selectedSni || '—' }}</span>
        <span class="sni-status-sub" :class="pinSni.cls">{{ pinSni.text }}</span>
      </div>
      <div class="sni-status-k">Elevation</div>
      <div class="sni-status-v">
        <span :class="privileged === false ? 'lat-warn' : privileged === true ? 'lat-ok' : ''">{{ elevationText }}</span>
        <button
          v-if="privileged === false"
          class="nb-act nb-act--sm nb-act--warn sni-env-btn"
          :disabled="relaunching"
          title="Restart NekoGo elevated — the engine needs admin rights (WinDivert)"
          @click="relaunchElevated"
        >
          <Icon name="shield" :size="12" />{{ relaunching ? 'Relaunching…' : 'Relaunch as admin' }}
        </button>
      </div>
    </div>
  </div>

  <!-- SNI spoofing config generator: duplicate a normal eligible profile and
       tag the copy for the SNI spoof core (core=2). The original is never
       modified. -->
  <div class="nb-card nb-page">
    <h3>SNI spoofing config generator</h3>
    <p class="muted">
      Duplicate a normal profile as an SNI Spoofing config. The generated profile points to 127.0.0.1, and the IP and decoy SNI are chosen at connect time. The original profile stays unchanged.
    </p>
    <div class="toolbar">
      <PickSelect
        v-if="generatorOptions.length > 0"
        v-model="generatorProfileId"
        icon="layers"
        title="Normal profile to duplicate"
        aria-label="Normal profile to duplicate"
        quiet
        :options="generatorOptions"
      />
      <input
        v-model="generatorName"
        class="nb-input"
        placeholder="New profile name"
        aria-label="New profile name"
      />
      <button
        class="nb-act nb-act--accent"
        :disabled="generatorBusy || !generatorProfileId"
        @click="generateSpoofProfile"
      >
        <Icon name="copy" :size="14" />{{ generatorBusy ? 'Generating…' : 'Generate SNI spoofing config' }}
      </button>
    </div>
    <div v-if="generatorOptions.length === 0" class="muted" style="margin-top: 8px">
      No normal trojan/vless TLS+ws profile to duplicate yet.
    </div>
    <div v-if="generatorMsg" class="muted" style="margin-top: 8px">{{ generatorMsg }}</div>
    <div v-if="generatorErr" class="latency-bad" style="margin-top: 8px">{{ generatorErr }}</div>
  </div>

  <!-- Auto-scan controls + scheduler (Aether-style): the connect-time
       check pings the checked IP/SNI entries that are configured and
       scans the checked matrix on failure; the scheduler runs the
       checked IP x decoy-SNI scan on the shared scanner slot at
       startup, on a local network change and once a day.
       Results are stamped into the two lists and the fastest passing pair
       is pinned; lists are never modified. -->
  <div class="nb-card nb-page">
    <h3>Auto-scan scheduler</h3>
    <p class="muted">
      Runs the checked IPs x checked decoy SNIs scan on the shared probe slot, stamps the rows, and pins the fastest passing pair. When Auto-Scan is on and both lists are empty, it scans the complete pre-built list and adds passing entries marked with a yellow star. The history below is persisted newest-first.
    </p>

    <!-- Strategy chooser -->
    <div class="nb-form-group">
      <label class="stg-label">Auto-scan strategy</label>
      <PickSelect
        v-model="selectedStrategy"
        icon="bolt"
        title="Auto-scan strategy"
        aria-label="Auto-scan strategy"
        quiet
        :options="strategyOptions"
        @update:model-value="saveStrategy"
      />
    </div>

    <div class="sni-sched">
      <label class="sni-sched-row">
        <input v-model="autoScanOn" type="checkbox" :disabled="busy" @change="saveAutoScan" />
        <span>On connect, ping checked IPs / SNIs (whichever are configured) and scan for a working pair when they fail (also after a failed Ping &amp; use)</span>
      </label>
      <label class="sni-sched-row">
        <input
          type="checkbox"
          :checked="!!settings.settings.sniAutoScanOnStartup"
          :disabled="schedSaving"
          @change="setScheduler('sniAutoScanOnStartup', ($event.target as HTMLInputElement).checked)"
        />
        <span>Scan once after startup</span>
      </label>
      <label class="sni-sched-row">
        <input
          type="checkbox"
          :checked="!!settings.settings.sniAutoScanOnNetworkChange"
          :disabled="schedSaving"
          @change="setScheduler('sniAutoScanOnNetworkChange', ($event.target as HTMLInputElement).checked)"
        />
        <span>Scan when the network changes</span>
      </label>
      <label class="sni-sched-row">
        <input
          type="checkbox"
          :checked="!!settings.settings.sniAutoScanDaily"
          :disabled="schedSaving"
          @change="setScheduler('sniAutoScanDaily', ($event.target as HTMLInputElement).checked)"
        />
        <span>Scan once a day</span>
      </label>
    </div>
    <div v-if="autoScanMsg" class="muted" style="margin-top: 8px">{{ autoScanMsg }}</div>
    <div v-if="schedMsg" class="muted" style="margin-top: 8px">{{ schedMsg }}</div>
    <div v-if="scanInfo.running && !scanning" class="toolbar" style="padding: 8px 0 0">
      <span class="muted nb-num">
        {{ scanInfo.total > 0 ? `Auto-scan running: ${scanInfo.done}/${scanInfo.total}` : 'Auto-scan running...' }}
        <template v-if="scanInfo.last"> ({{ scanInfo.last }})</template>
      </span>
      <button class="nb-act nb-act--warn nb-act--sm" title="Abort the running auto scan" @click="cancelScan">Cancel scan</button>
    </div>
    <template v-if="sniHistory.length > 0">
      <div class="toolbar" style="padding: 12px 0 0">
        <strong>Scan history</strong>
        <span class="muted nb-num">{{ sniHistory.length }} runs</span>
      </div>
      <div
        v-for="(h, i) in sniHistory.slice(0, 8)"
        :key="`${h.at}-${i}`"
        class="sni-sched-hist"
      >
        <span class="muted nb-num">{{ fmtTime(h.at) }}</span>
        <span class="sni-chip" :class="h.ok ? 'info' : 'error'">{{ h.trigger }}</span>
        <span v-if="h.ip || h.sni" class="mono">{{ h.ip || '?' }} / {{ h.sni || '?' }}</span>
        <span v-if="h.latencyMs" class="muted nb-num">{{ h.latencyMs }} ms</span>
        <span v-if="h.probed" class="muted nb-num">{{ h.passed ?? 0 }}/{{ h.probed }} passed</span>
        <span v-if="h.error" class="latency-bad">{{ h.error }}</span>
      </div>
    </template>
  </div>

  <!-- 2. Psiphon chain -->
  <div class="nb-card nb-page">
    <h3>Psiphon chain</h3>
    <label class="sni-chain-row">
      <input v-model="chainOn" type="checkbox" :disabled="busy" @change="saveChain" />
      <span>Run Psiphon after SNI spoofing</span>
    </label>
    <div v-if="status.chain" class="muted">
      Chain active — {{ status.chainDriver === 'tor' ? 'Tor' : 'Psiphon' }} listening on
      <span class="mono">127.0.0.1:{{ status.chainPort }}</span>.
    </div>
    <div v-if="chainOn && !status.running" class="toolbar" style="padding: 12px 0 0">
      <button
        class="nb-act nb-act--primary"
        :disabled="busy || !chainReady || connection.busy || connection.connectBusy"
        @click="startChain"
      >
        <Icon name="bolt" :size="14" />Connect {{ chainProfile ? `"${chainLabel}" ` : '' }}with Psiphon
      </button>
      <span v-if="chainMsg" class="muted">{{ chainMsg }}</span>
      <span v-else-if="!chainProfile" class="muted">Select a profile on Home or in Proxies first.</span>
      <span v-else-if="!chainReady" class="muted">The active profile is not a trojan/vless + TLS + WS profile, so it cannot run through the SNI spoof core.</span>
    </div>
  </div>

  <!-- 4. Engine options: no Save button — each control persists as soon as
         its value settles (number boxes wait for the typing to stop). -->
  <div class="nb-card nb-page">
    <h3>Engine options</h3>
    <p class="muted">Empty = engine default. Changes save automatically.</p>
    <div class="form-grid">
      <label>Method</label>
      <PickSelect v-model="draft.method" icon="wrench" title="Bypass method" aria-label="Bypass method" quiet neutral="" :options="methodOptions" />
      <label>Fingerprint</label>
      <PickSelect v-model="draft.fingerprint" icon="shield" title="TLS fingerprint" aria-label="TLS fingerprint" quiet neutral="" :options="fpOptions" />
      <label>QUIC mode</label>
      <PickSelect v-model="draft.quicMode" icon="globe" title="QUIC mode" aria-label="QUIC mode" quiet neutral="" :options="quicOptions" />
      <label>IP mode</label>
      <PickSelect v-model="draft.ipMode" icon="layers" title="IP mode" aria-label="IP mode" quiet neutral="" :options="ipModeOptions" />
      <label>Handshake timeout (0.5–10.0)</label><input v-model="draft.handshakeTimeout" type="number" min="0" max="10" step="0.1" placeholder="engine default" />
      <label>Max connections (10–2000)</label><input v-model="draft.maxConnections" type="number" min="0" max="2000" placeholder="engine default" />
      <label>Fake delay (0.0–5.0)</label><input v-model="draft.fakeDelay" type="number" min="0" max="5" step="0.01" placeholder="engine default" />
      <label>Seq overlap (0–16)</label><input v-model="draft.seqOverlap" type="number" min="0" max="16" placeholder="engine default" />
      <label>Padding size (0–128)</label><input v-model="draft.paddingSize" type="number" min="0" max="128" placeholder="engine default" />
    </div>
    <div class="toolbar" style="padding: 12px 0 0">
      <span v-if="cfgSaving" class="muted">Saving…</span>
      <span v-else-if="cfgError" class="latency-bad">{{ cfgError }}</span>
      <span v-else-if="cfgMsg" class="muted">{{ cfgMsg }}</span>
    </div>
  </div>

  <!-- 3b. Shared Cloudflare TLS scanner: pick a verified endpoint and
       add/select it in the IP + decoy-SNI lists atomically. -->
  <div class="nb-card nb-page" id="sni-cf-scanner">
    <div class="stg-head">
      <span class="stg-head-chip"><Icon name="bolt" :size="22" /></span>
      <span class="stg-head-text">
        <span class="stg-head-title">Cloudflare endpoint scanner</span>
        <span class="stg-head-sub">Shared TLS scan results; apply a passing endpoint to the lists below</span>
      </span>
      <span class="stg-ctl">
        <button class="nb-act nb-act--accent" :disabled="busy" @click="cfPickerOpen = true">
          <Icon name="search" :size="14" />Find Cloudflare IPs
        </button>
      </span>
    </div>
    <p class="muted">
      Uses the shared Cloudflare TLS scanner from Settings → Tools.
      <template v-if="cfStore.results.length > 0">{{ cfCachedText }}</template>
    </p>
    <div v-if="cfMsg" class="muted">{{ cfMsg }}</div>
    <div v-if="cfError" class="latency-bad">{{ cfError }}</div>
  </div>
  <CloudflarePicker :show="cfPickerOpen" @close="cfPickerOpen = false" @pick="onCfPick" />

  <!-- 4. IPs: the editable endpoint pool the engine dials. -->
  <SniListCard
    title="IPs"
    :hint="ipHint"
    :rows="ipRows"
    :primary-key="selectedIp"
    check-title="Check to hand this IP to the engine (star = primary)"
    :scan-title="ipScanTitle"
    :can-scan="!!selectedSni"
    :scanning="scanActive"
    :scanning-key="scanningKey"
    :pinging="pinging"
    :pinging-key="pingingKey"
    :can-ping="!!selectedSni"
    :ping-title="ipPingTitle"
    placeholder="1.2.3.4 or a batch"
    search-placeholder="Filter IPs"
    add-label="+ Add IP(s)"
    empty-text="No IPs yet — add one above."
    remove-failed-title="Remove scanned-failing IPs (the primary entry is kept)"
    :busy="busy"
    @toggle="toggleIp"
    @set-checked="setIpsChecked"
    @make-primary="makeIpPrimary"
    @scan="scanIp"
    @ping-use="pingUseIp"
    @remove="removeIp"
    @remove-failed="removeFailedIps"
    @add-bulk="addIps"
  >
    <template #toolbar>
      <button class="nb-act nb-act--accent" :disabled="busy || scanActive || pinging || !selectedSni || checkedIpCount === 0" :title="scanCheckedIpsTitle" @click="scanCheckedIps">
        <Icon name="search" :size="14" />Scan checked ({{ checkedIpCount }})
      </button>
      <button v-if="scanActive" class="nb-act nb-act--warn" title="Abort the running scan" @click="cancelScan">
        <Icon name="x" :size="14" />Cancel scan
      </button>
      <span v-if="scanActive" class="muted nb-num">probe {{ scanShownDone }}/{{ scanShownTotal }}</span>
      <button class="nb-act nb-act--ghost" :disabled="busy || scanActive || pinging" title="Restore the curated IPs + decoy SNIs (keeps scan results for kept entries)" @click="resetLists">
        <Icon name="refresh" :size="14" />Reset to defaults
      </button>
    </template>
  </SniListCard>

  <!-- 5. Decoy SNIs: the per-connection rotation pool. -->
  <SniListCard
    title="Decoy SNIs"
    :hint="sniHint"
    :rows="sniRows"
    :primary-key="selectedSni"
    check-title="Check to hand this SNI to the engine (star = primary)"
    :scan-title="sniScanTitle"
    :can-scan="!!selectedIp"
    :scanning="scanActive"
    :scanning-key="scanningKey"
    :pinging="pinging"
    :pinging-key="pingingKey"
    :can-ping="true"
    :ping-title="sniPingTitle"
    placeholder="example.com or a batch"
    search-placeholder="Filter SNIs"
    add-label="+ Add SNI(s)"
    empty-text="No SNIs yet — add a decoy host above."
    remove-failed-title="Remove scanned-failing SNIs (the primary entry is kept)"
    :busy="busy"
    @toggle="toggleSni"
    @set-checked="setSnisChecked"
    @make-primary="makeSniPrimary"
    @scan="scanSni"
    @ping-use="pingUseSni"
    @remove="removeSni"
    @remove-failed="removeFailedSnis"
    @add-bulk="addSnis"
  >
    <template #toolbar>
      <button class="nb-act nb-act--accent" :disabled="busy || scanActive || pinging || !selectedIp || checkedSniCount === 0" :title="scanCheckedSnisTitle" @click="scanCheckedSnis">
        <Icon name="search" :size="14" />Scan checked ({{ checkedSniCount }})
      </button>
      <button v-if="scanActive" class="nb-act nb-act--warn" title="Abort the running scan" @click="cancelScan">
        <Icon name="x" :size="14" />Cancel scan
      </button>
      <span v-if="scanActive" class="muted nb-num">probe {{ scanShownDone }}/{{ scanShownTotal }}</span>
      <button class="nb-act nb-act--ghost" :disabled="busy || scanActive || pinging" title="Restore the curated IPs + decoy SNIs (keeps scan results for kept entries)" @click="resetLists">
        <Icon name="refresh" :size="14" />Reset to defaults
      </button>
    </template>
  </SniListCard>

  <!-- 6. Stats -->
  <div class="nb-card nb-page">
    <h3>Stats</h3>
    <div class="toolbar sni-stats-toolbar">
      <span class="spacer" />
      <button class="nb-act nb-act--ghost" :disabled="busy || statsClearing || !status.running" @click="clearStats">
        <Icon name="trash" :size="14" />{{ statsClearing ? 'Clearing…' : 'Clear' }}
      </button>
    </div>
    <div v-if="!stats" class="muted">No stats yet — start the engine to collect them.</div>
    <template v-else>
      <div class="sni-stat-grid">
        <div class="sni-stat"><div class="k">Active</div><div class="v">{{ stats.active }}</div></div>
        <div class="sni-stat"><div class="k">Connections</div><div class="v">{{ stats.total }}</div></div>
        <div class="sni-stat"><div class="k">Success rate</div><div class="v" :class="rateClass">{{ rateText }}</div></div>
        <div class="sni-stat"><div class="k">Failed</div><div class="v" :class="stats.failed > 0 ? 'lat-bad' : ''">{{ stats.failed }}</div></div>
        <div class="sni-stat"><div class="k">Up</div><div class="v">{{ fmtBytes(stats.up_bytes) }}</div></div>
        <div class="sni-stat"><div class="k">Down</div><div class="v">{{ fmtBytes(stats.down_bytes) }}</div></div>
        <div class="sni-stat"><div class="k">Best endpoint</div><div class="v mono">{{ stats.best_endpoint || '—' }}</div></div>
        <div class="sni-stat"><div class="k">Best method</div><div class="v mono">{{ stats.best_method || '—' }}</div></div>
      </div>
      <div v-if="(stats.methods ?? []).length > 0" class="sni-methods">
        <div class="sni-methods-title">Bypass methods</div>
        <div v-for="m in (stats.methods ?? []).slice(0, 5)" :key="m.key" class="sni-method" :title="rankTitle(m)">
          <span class="sni-method-name mono">{{ m.key }}</span>
          <span class="nb-quota"><span class="nb-quota-fill" :style="{ width: barWidth(m.rate) }" /></span>
          <span class="sni-method-rate">{{ (m.rate * 100).toFixed(1) }}%</span>
          <span class="sni-method-lat">{{ latText(m) }}</span>
          <span class="sni-method-counts">{{ m.ok }} ok ?· {{ m.fail }} fail</span>
        </div>
      </div>
    </template>
  </div>

  <!-- 7. Logs -->
  <div class="nb-card nb-page">
    <h3>Logs</h3>
    <div class="toolbar">
      <PickSelect
        v-model="logFilter"
        icon="terminal"
        title="Log level filter"
        aria-label="Log level filter"
        neutral=""
        :options="logLevelOptions"
      />
      <span class="spacer" />
      <button class="nb-act nb-act--ghost" @click="clearLogs">
        <Icon name="trash" />
        Clear
      </button>
    </div>
    <div v-if="filteredLogs.length === 0" class="muted">No engine logs yet.</div>
    <div v-else class="sni-log">
      <div v-for="(l, i) in shownLogs" :key="i" class="sni-log-line">
        <span class="sni-log-time">{{ fmtTime(l.time) }}</span>
        <span class="sni-chip" :class="chipClass(l.level)">{{ l.level }}</span>
        <span class="sni-log-msg"><LogMessage :message="l.message" /></span>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { backend } from '../api'
import { useConnectionStore } from '../stores/connection'
import { useCloudflareScanStore } from '../stores/cloudflareScan'
import { useProfilesStore } from '../stores/profiles'
import { useSettingsStore } from '../stores/settings'
import SniListCard from './SniListCard.vue'
import CloudflarePicker from './CloudflarePicker.vue'
import Icon from './Icon.vue'
import LogMessage from './LogMessage.vue'
import PickSelect from './PickSelect.vue'
import type { CloudflareScanResult, LogEntry, Profile, SNIAutoScanHistoryEntry, SNIConfig, SNIIP, SNISNI, SNIScanStatus, SniListRow, SpoofRanked, SpoofStats, SpoofStatus } from '../types'

const profiles = useProfilesStore()
const settings = useSettingsStore()
const connection = useConnectionStore()
const cfStore = useCloudflareScanStore()
const cfPickerOpen = ref(false)
const cfMsg = ref('')
const cfError = ref('')
const cfCachedText = computed(() => `${cfStore.results.length} cached result(s), fastest first.`)

function onCfPick(r: CloudflareScanResult) {
  cfPickerOpen.value = false
  cfError.value = ''
  cfMsg.value = ''
  void (async () => {
    try {
      await cfStore.applyToSNI({ ip: r.ip, port: r.port, sni: r.sni })
      const ep = r.ip.includes(':') ? `[${r.ip}]:${r.port}` : `${r.ip}:${r.port}`
      cfMsg.value = `Applied ${ep} (${r.sni}) — selected as primary IP and decoy SNI.`
    } catch (e) {
      cfError.value = String(e)
    }
  })()
}
const msg = ref('')
const err = ref('')
const busy = ref(false)
const statsClearing = ref(false)
const status = ref<SpoofStatus>({ running: false, listenPort: 0, startedAt: '', uptime: 0, lastError: '', chain: false, chainPort: 0 })
const stats = ref<SpoofStats | null>(null)
const sniHistory = ref<SNIAutoScanHistoryEntry[]>([])
const logs = ref<LogEntry[]>([])
let logCursor = 0 // newest spoof/psiphon log ID seen (0 = from the start)
const logFilter = ref('')
const logLevelOptions = [
  { value: '', label: 'All levels' },
  { value: 'info', label: 'INFO' },
  { value: 'warn', label: 'WARN' },
  { value: 'error', label: 'ERROR' },
]

// Must mirror the core's accepted sets (sni_core::fake_tcp::SUPPORTED_METHODS
// and TlsProfile): a value here that the engine rejects makes Start fail, and a
// value the engine accepts but is missing here cannot be selected at all.
// hello_split is the strategy that segments the client's own ClientHello.
const methods = ['auto', 'wrong_seq', 'wrong_seq_ttl', 'split_seq', 'fragmented', 'padding', 'hello_split', 'hostfakesplit', 'fakedsplit']
const fps = ['legacy', 'chrome', 'firefox']
const quics = ['block', 'spoof', 'passthrough']
const ipmodes = ['ipv4', 'ipv6', 'both']

function withDefault(values: string[]) {
  return [{ value: '', label: 'engine default' }, ...values.map((v) => ({ value: v, label: v }))]
}
const methodOptions = withDefault(methods)
const fpOptions = withDefault(fps)
const quicOptions = withDefault(quics)
const ipModeOptions = withDefault(ipmodes)

const draft = reactive({
  method: 'hello_split', fingerprint: 'legacy', quicMode: 'block', ipMode: 'ipv4',
  handshakeTimeout: '', maxConnections: '', fakeDelay: '', seqOverlap: '', paddingSize: '',
})
const cfgMsg = ref('')

const cfgSnapshot = ref<SNIConfig>({})

const ipList = computed(() => settings.settings.sniIps ?? [])
const sniList = computed(() => settings.settings.sniSnis ?? [])

// SNI hosts are compared/spread normalized (same rule as addSnis).
function normSni(v: string): string {
  return String(v ?? '').trim().toLowerCase().replace(/^\.+|\.+$/g, '')
}

// Checked = handed to the engine (absent/null flag = legacy = checked).
function isChecked(e: { selected?: boolean | null }): boolean {
  return e.selected !== false
}

// Mirror of the backend pin policy (spoofPinIP/spoofPinSNI): the
// stored pin wins while its entry stays checked (or while it is not
// in the list at all — loose legacy pins); an unchecked pin yields to
// the first checked entry. Empty = nothing checked (the engine falls
// back to the profile's own target).
const selectedIp = computed(() => {
  const pin = String(settings.settings.sniSelectedIp ?? '').trim()
  if (pin) {
    const hit = ipList.value.find((e) => String(e.ip ?? '').trim() === pin)
    if (!hit || isChecked(hit)) return pin
  }
  const first = ipList.value.find(isChecked)
  return first ? String(first.ip ?? '').trim() : ''
})
const selectedSni = computed(() => {
  const pin = normSni(settings.settings.sniSelectedSni ?? '')
  if (pin) {
    const hit = sniList.value.find((e) => normSni(e.host) === pin)
    if (!hit || isChecked(hit)) return pin
  }
  const first = sniList.value.find(isChecked)
  return first ? normSni(first.host) : ''
})

// Store entries -> list-card rows (scan line + health stamps for the
// card's sort/filter; `index` stays the store position for removal).
const ipRows = computed<SniListRow[]>(() =>
  ipList.value.map((e, index) => ({
    key: e.ip, index, label: e.ip,
    sub: scanText(e.lastOk, e.lastMs, e.lastAt, e.lastTls),
    cls: scanClass(e.lastOk, e.lastAt),
    ok: !!e.lastOk, ms: e.lastMs ?? 0, at: e.lastAt ?? '',
    tls: e.lastTls ?? '', issuer: e.lastIssuer ?? '', subject: e.lastSubject ?? '',
    alpn: e.lastAlpn ?? '', errorKind: e.lastErrorKind ?? '',
    checked: isChecked(e),
    primary: isChecked(e) && String(e.ip ?? '').trim() === selectedIp.value,
    autoAdded: !!e.autoAdded,
  })),
)
const sniRows = computed<SniListRow[]>(() =>
  sniList.value.map((e, index) => ({
    key: e.host, index, label: e.host,
    sub: scanText(e.lastOk, e.lastMs, e.lastAt, e.lastTls),
    cls: scanClass(e.lastOk, e.lastAt),
    ok: !!e.lastOk, ms: e.lastMs ?? 0, at: e.lastAt ?? '',
    tls: e.lastTls ?? '', issuer: e.lastIssuer ?? '', subject: e.lastSubject ?? '',
    alpn: e.lastAlpn ?? '', errorKind: e.lastErrorKind ?? '',
    checked: isChecked(e),
    primary: isChecked(e) && normSni(e.host) === selectedSni.value,
    autoAdded: !!e.autoAdded,
  })),
)

const spoofable = computed(() => profiles.profiles.filter((p) => p.core === 2))

// Mirror of the backend's spoofEligibilityIssue (spoof_manager.go):
// trojan/vless over TLS on a transport the engine can relay (ws, xhttp,
// httpupgrade), no REALITY, no xtls flow, with an address. Profiles
// matching it but still on another core (e.g. IP literals, which never
// auto-tag) are offered in the selector and converted by SpoofUseProfile
// on Start.
const spoofTransports = ['ws', 'xhttp', 'httpupgrade']
function isConvertible(p: Profile): boolean {
  return p.core !== 2
    && (p.protocol === 'trojan' || p.protocol === 'vless')
    && !!p.tls && !p.realityEnabled && !p.flow
    && spoofTransports.includes(String(p.network ?? '').toLowerCase())
    && String(p.address ?? '').trim() !== ''
}
const convertible = computed(() => profiles.profiles.filter(isConvertible))

// SNI spoofing config generator: the backend duplicates a normal eligible
// profile into a standalone CoreSpoof profile (127.0.0.1:40443); the
// original profile is never modified. The name defaults to
// "<name> (SNI Spoof)" and stays editable before generating.
const generatorProfileId = ref('')
const generatorName = ref('')
const generatorBusy = ref(false)
const generatorMsg = ref('')
const generatorErr = ref('')
const generatorOptions = computed(() =>
  profiles.profiles
    .filter((p) => p.core !== 2 && isConvertible(p))
    .map((p) => ({ value: p.id, label: optionLabel(p) })),
)
watch(
  generatorOptions,
  (opts) => {
    if (opts.some((o) => o.value === generatorProfileId.value)) return
    generatorProfileId.value = opts[0]?.value ?? ''
  },
  { immediate: true },
)
watch(
  generatorProfileId,
  (id) => {
    const p = profiles.profiles.find((x) => x.id === id)
    if (p) generatorName.value = `${p.name} (SNI Spoof)`
  },
  { immediate: true },
)
async function generateSpoofProfile() {
  if (generatorBusy.value) return
  generatorBusy.value = true
  generatorErr.value = ''
  generatorMsg.value = ''
  try {
    const saved = await backend.generateSpoofProfile(generatorProfileId.value, generatorName.value)
    generatorMsg.value = `Generated "${saved.name}" as an SNI Spoofing config.`
    generatorProfileId.value = ''
    try { await profiles.load() } catch { /* store already updated */ }
  } catch (e) {
    generatorErr.value = String(e)
  } finally {
    generatorBusy.value = false
  }
}

// The chain button targets whatever profile Connect would use — the app has
// exactly one "current" profile and the SNI tab must not keep a second,
// hidden selection of its own.
const chainProfile = computed<Profile | null>(() => {
  const id = String(settings.settings.activeProfileId ?? '')
  return profiles.profiles.find((p) => p.id === id) ?? null
})
const chainLabel = computed(() => (chainProfile.value ? optionLabel(chainProfile.value) : ''))
/** Spoof core already, or convertible by the same eligibility rule the importer uses. */
const chainReady = computed(() => {
  const p = chainProfile.value
  return !!p && (p.core === 2 || isConvertible(p))
})

// Same-named profiles are common (an old import plus a re-import):
// label with the server name (or address) so the target is readable.
function optionLabel(p: Profile): string {
  return `${p.name} — ${p.serverName || p.address || p.protocol}`
}

const uptimeText = computed(() => {
  const u = Math.floor(status.value.uptime)
  if (u < 60) return `${u}s`
  if (u < 3600) return `${Math.floor(u / 60)}m ${u % 60}s`
  return `${Math.floor(u / 3600)}h ${Math.floor((u % 3600) / 60)}m`
})

// --- Status-card environment readouts ---

// Elevation: the engine needs admin rights (WinDivert). null = probe
// unavailable (dev browser); never fabricate a state.
const privileged = ref<boolean | null>(null)
const relaunching = ref(false)

async function loadPrivileged() {
  try {
    privileged.value = await backend.isPrivileged()
  } catch {
    privileged.value = null
  }
}

const elevationText = computed(() => {
  if (privileged.value === null) return 'Unknown'
  return privileged.value ? 'Windows administrator' : 'Standard user'
})

async function relaunchElevated() {
  if (relaunching.value) return
  // One action only: ask Windows for elevation. The OS UAC prompt is
  // already the confirmation step, so NekoGo adds no dialog of its own
  // and the elevated child starts idle (no reconnect, no profile switch).
  relaunching.value = true
  err.value = ''
  try {
    await backend.relaunchAsAdminOnly()
    // On success the backend shuts this app down; keep the button
    // disabled until the process is gone.
  } catch (e) {
    err.value = String(e)
    relaunching.value = false
    await loadPrivileged()
  }
}

// Pinned-entry scan health from the stored list stamps.
function pinHealth(entry?: { lastOk?: boolean; lastMs?: number; lastAt?: string }): { text: string; cls: string } {
  if (!entry || !entry.lastAt) return { text: 'never scanned', cls: '' }
  return entry.lastOk
    ? { text: `scan ok${entry.lastMs ? ` ?· ${entry.lastMs} ms` : ''}`, cls: 'lat-ok' }
    : { text: 'scan failed', cls: 'lat-bad' }
}
const pinnedIpEntry = computed(() => ipList.value.find((e) => e.ip === selectedIp.value))
const pinnedSniEntry = computed(() => sniList.value.find((e) => e.host === selectedSni.value))
const pinIp = computed(() => pinHealth(pinnedIpEntry.value))
const pinSni = computed(() => pinHealth(pinnedSniEntry.value))

const rateText = computed(() => {
  if (!stats.value) return '—'
  return `${(stats.value.success_rate * 100).toFixed(1)}%`
})
const rateClass = computed(() => {
  if (!stats.value) return ''
  const r = stats.value.success_rate
  if (r >= 0.9) return 'lat-ok'
  if (r >= 0.5) return 'lat-warn'
  return 'lat-bad'
})
const filteredLogs = computed(() =>
  logs.value.filter((l) => (l.pinned || l.id > connection.sniLogsClearedThrough)
    && (!logFilter.value || l.level === logFilter.value)),
)
// Keep the pinned connection summary in the visible window no matter how
// many newer engine lines arrive (and regardless of the 200-row slice).
function capLogs(list: LogEntry[], limit: number): LogEntry[] {
  if (list.length <= limit) return list
  const pinned = list.filter((l) => l.pinned)
  const room = Math.max(0, limit - pinned.length)
  const recent = room > 0 ? list.filter((l) => !l.pinned).slice(-room) : []
  const keep = new Set([...pinned, ...recent])
  return list.filter((l) => keep.has(l))
}
const shownLogs = computed(() => capLogs(filteredLogs.value, 200))

function barWidth(rate: number): string {
  const pct = Math.min(100, Math.max(0, (Number(rate) || 0) * 100))
  return `${pct.toFixed(1)}%`
}

// Rows reach us already sorted by the engine's own score (stats.rs
// ranked()), so showing the number that ordered them is the only way to
// explain why a 100% method sits below a slower one. latency_ms is null
// until that method has completed a handshake at all.
function latText(m: SpoofRanked): string {
  return m.latency_ms === null || m.latency_ms === undefined ? '—' : `${Math.round(m.latency_ms)}ms`
}

function rankTitle(m: SpoofRanked): string {
  return `auto ranks on score ${m.score.toFixed(3)} — success rate minus latency drag`
}

function fmtBytes(n: number): string {
  const v = Number(n) || 0
  if (v < 1024) return `${v} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let x = v / 1024
  let i = 0
  while (x >= 1024 && i < units.length - 1) { x /= 1024; i++ }
  return `${x.toFixed(x >= 100 ? 0 : 1)} ${units[i]}`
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

function scanText(ok?: boolean, ms?: number, at?: string, tls?: string): string {
  if (!at) return 'never scanned'
  return `${ok ? 'ok' : 'failed'}${ms ? ` ?· ${ms} ms` : ''}${tls ? ` ?· TLS ${tls}` : ''} ?· ${at}`
}

function scanClass(ok?: boolean, at?: string): string {
  if (!at) return ''
  return ok ? 'lat-ok' : 'lat-bad'
}

function strOrUndef(v: unknown): string | undefined {
  // Defensive: v-model on number inputs may hand us a number at
  // runtime despite the string type — never call .trim() blind.
  const t = String(v ?? '').trim()
  return t === '' ? undefined : t
}

function numOrUndef(v: unknown): number | undefined {
  const t = String(v ?? '').trim()
  if (t === '') return undefined
  const n = Number(t)
  return Number.isFinite(n) ? n : undefined
}

// The 2s poll can outlive a slow refresh (three awaited IPC calls): two
// overlapping refreshes read the same log cursor and append the same chunk
// twice. The connection and aether stores guard the same way.
let refreshInFlight = false
let logGeneration = 0

async function refresh() {
  if (refreshInFlight) return
  refreshInFlight = true
  const generation = logGeneration
  try {
    const wasRunning = status.value.running
    try {
      status.value = await backend.spoofGetStatus()
      // The auto scanner can pin a new IP/SNI before the engine starts;
      // reload the settings copy on the stopped -> running edge so the
      // primary stars and scan stamps match what the backend persisted.
      if (status.value.running && !wasRunning) {
        try { await settings.load() } catch { /* best-effort */ }
      }
    } catch (e) { err.value = String(e) }
    try {
      stats.value = await backend.spoofGetStats()
    } catch { stats.value = null }
    try {
      const chunk = await backend.spoofGetLogs(logCursor)
      if (generation === logGeneration && chunk.length > 0) {
        // Cursor is the newest log ID, not a count: the backend buffer is a
        // 2000-entry ring, so an offset drifts and then stops advancing.
        logCursor = chunk.reduce((max, e) => Math.max(max, Number(e.id ?? 0)), logCursor)
        logs.value = capLogs([...logs.value, ...chunk], 1000)
      }
    } catch { /* logs are best-effort */ }
    try { sniHistory.value = await backend.sniAutoScanHistory() } catch { /* history is best-effort */ }
    // Background scans (scheduled, connect-time, failed ping) share the
    // scanner slot with the manual buttons; mirror their live status so
    // progress, cancellation and disabled states stay in sync.
    const wasScanRunning = scanInfo.value.running
    try {
      const st = await backend.scanSNIStatus()
      scanInfo.value = st
      // A background scan can pin a new pair and stamp rows without the
      // manual scanPair path reloading the store; refresh on completion.
      if (wasScanRunning && !st.running) {
        try { await settings.load() } catch { /* best-effort */ }
      }
    } catch { /* status is best-effort */ }
  } finally {
    refreshInFlight = false
  }
}

async function stop() {
  busy.value = true
  err.value = ''
  try {
    await backend.spoofStop()
    await refresh()
  } catch (e) { err.value = String(e) } finally { busy.value = false }
}

async function clearStats() {
  if (statsClearing.value) return
  statsClearing.value = true
  err.value = ''
  msg.value = ''
  try {
    const cleared = await backend.spoofClearStats()
    if (cleared) stats.value = cleared
    else await refresh()
    msg.value = 'SNI spoofing stats cleared.'
  } catch (e) { err.value = String(e) } finally { statsClearing.value = false }
}

// Psiphon chain: a persisted Settings flag the backend reads on every
// CoreSpoof Connect. Saves go through immediately (the lists' contract).
const chainMsg = ref('')
const chainOn = computed({
  get: () => !!settings.settings.spoofPsiphon,
  set: (v: boolean) => { settings.settings.spoofPsiphon = v },
})

// Opt-in connect-time SNI scan: persisted Settings flag read by Go on
// every CoreSpoof Connect. Failure restores the checkbox so the UI never
// shows a state disk did not keep.
const autoScanMsg = ref('')
const autoScanOn = computed({
  get: () => !!settings.settings.sniAutoScanOnConnect,
  set: (v: boolean) => { settings.settings.sniAutoScanOnConnect = v },
})
async function saveAutoScan() {
  const next = autoScanOn.value
  busy.value = true
  err.value = ''
  autoScanMsg.value = ''
  try {
    await settings.save()
    autoScanMsg.value = next
      ? 'Auto-scan on: Connect pings checked IPs and SNIs (whichever are configured), then scans the checked IP x SNI matrix when they fail. A failed Ping & use does the same.'
      : 'Auto-scan disabled.'
  } catch (e) {
    autoScanOn.value = !next
    err.value = String(e)
  } finally { busy.value = false }
}

type SNISchedulerField = 'sniAutoScanOnStartup' | 'sniAutoScanOnNetworkChange' | 'sniAutoScanDaily'
const schedSaving = ref(false)
const schedMsg = ref('')
async function setScheduler(field: SNISchedulerField, value: boolean) {
  if (schedSaving.value) return
  const prev = !!settings.settings[field]
  settings.settings[field] = value
  schedSaving.value = true
  err.value = ''
  schedMsg.value = ''
  try {
    await settings.save()
    schedMsg.value = value ? 'Scheduled auto-scan enabled.' : 'Scheduled auto-scan disabled.'
  } catch (e) {
    settings.settings[field] = prev
    err.value = String(e)
  } finally { schedSaving.value = false }
}

async function saveChain() {
  busy.value = true
  err.value = ''
  chainMsg.value = ''
  // A leg runs one exit chain, so arming Psiphon drops this leg's Tor.
  // The backend applies that rule on save and the store's copy is never
  // re-read afterwards, so the clear has to happen here too — otherwise
  // the Chain tab goes on showing a driver disk no longer holds.
  if (chainOn.value) settings.settings.spoofTor = false
  try {
    await settings.save()
    chainMsg.value = chainOn.value
      ? 'Psiphon chain enabled — Connect a spoof profile to run it.'
      : 'Psiphon chain disabled.'
  } catch (e) { err.value = String(e) } finally { busy.value = false }
}

// The chain is a CoreManager group (spoof engine + transport + Psiphon),
// so it only runs through Connect — the active profile is the target.
async function startChain() {
  const target = chainProfile.value
  // Gate BEFORE spoofUseProfile below: that call permanently rewrites the
  // profile's core, so a connect that is going to be refused must not leave
  // the rewrite behind. connection.error is not a gate — the status poller
  // writes it too, so a poll hiccup would block a legitimate start.
  if (!target || busy.value || connection.busy || connection.connectBusy) return
  busy.value = true
  err.value = ''
  msg.value = ''
  chainMsg.value = ''
  try {
    // A profile still on another core (e.g. loopback ws imported as
    // sing-box) would dial a dead local port; switch it first via the
    // same eligibility rule the importer uses, then connect.
    if (target.core !== 2) {
      const saved = await backend.spoofUseProfile(target.id)
      chainMsg.value = `Switched "${saved.name || target.name}" to the SNI spoof core.`
      await profiles.load()
    }
    if (!(await connection.connect(target.id))) {
      throw new Error(connection.error || 'another connect is in progress')
    }
    chainMsg.value = 'Connected through the SNI spoof → Psiphon chain.'
    await refresh()
  } catch (e) { err.value = String(e) } finally { busy.value = false }
}

// --- Engine options: autosave ------------------------------------------
// Every control in the card persists as soon as its value settles, like
// the rest of the tab (mode, chain and both lists already save on the
// spot). A Save click used to be the only path — and when the backend
// refused a value the tab itself offered, the refusal discarded the whole
// card and said so only in the banner at the top of the page, which is
// how "I pressed Save and nothing was saved" happened.
type Knob =
  | 'method' | 'fingerprint' | 'quicMode' | 'ipMode'
  | 'handshakeTimeout' | 'maxConnections' | 'fakeDelay' | 'seqOverlap' | 'paddingSize'

const selectKnobs = ['method', 'fingerprint', 'quicMode', 'ipMode'] as const
const numberKnobs = ['handshakeTimeout', 'maxConnections', 'fakeDelay', 'seqOverlap', 'paddingSize'] as const
const debouncedKnobs = [...numberKnobs] as const

// Mirrors the ranges App.SpoofSetConfig enforces (gui/app.go). Autosaving
// makes them a UI concern: "1" is a half-typed "10", and sending it would
// be refused (or land as an engine default) while the user is still in the
// box. Out of range means wait, not fail.
const knobRange: Partial<Record<Knob, [number, number]>> = {
  handshakeTimeout: [0.5, 10],
  maxConnections: [10, 2000],
  fakeDelay: [0, 5],
  seqOverlap: [0, 16],
  paddingSize: [0, 128],
}

const cfgSaving = ref(false)
const cfgError = ref('')
const knobTimers: Partial<Record<Knob, number>> = {}
let configSaveQueue: Promise<void> = Promise.resolve()
let pendingConfigSaves = 0

/** The value as it goes on the wire. Empty and 0 both mean "engine
 *  default", and the backend omits zeros, so clearing a box resets it. */
function knobWire(k: Knob): string | number | undefined {
  return (numberKnobs as readonly string[]).includes(k)
    ? numOrUndef(draft[k]) || undefined
    : strOrUndef(draft[k])
}

function knobProblem(k: Knob): string {
  const range = knobRange[k]
  if (!range) return ''
  const raw = String(draft[k] ?? '').trim()
  if (raw === '') return ''
  const n = Number(raw)
  if (!Number.isFinite(n)) return `${k} is not a number`
  if (n !== 0 && (n < range[0] || n > range[1])) return `${k} must be ${range[0]}–${range[1]} (empty = engine default)`
  return ''
}

/** Empty, 0 and absent all spell "engine default", so a value that only
 *  differs in that spelling is not a change worth saving. This is also
 *  what keeps loadConfig() writing the stored values back into the draft
 *  from re-triggering a save. */
function knobAlreadySaved(k: Knob, wire: string | number | undefined): boolean {
  const spell = (v: unknown) => (v === undefined || v === null || v === '' || v === 0 ? '' : String(v))
  const stored = (cfgSnapshot.value as unknown as Record<string, unknown>)[k]
  return spell(stored) === spell(wire)
}

function queueConfigSave(patch: Partial<SNIConfig>, skip?: () => boolean): Promise<SNIConfig | null> {
  const pending = configSaveQueue.then(async () => {
    if (skip?.()) return null
    const next = { ...cfgSnapshot.value, ...patch } as SNIConfig
    await backend.spoofSetConfig(next)
    cfgSnapshot.value = next
    settings.settings.sniConfig = next
    return next
  })
  configSaveQueue = pending.then(() => undefined, () => undefined)
  return pending
}

async function persistKnob(k: Knob) {
  window.clearTimeout(knobTimers[k])
  delete knobTimers[k]
  const problem = knobProblem(k)
  if (problem) {
    cfgError.value = `${problem} — not saved`
    return
  }
  const wire = knobWire(k)
  if (knobAlreadySaved(k, wire)) {
    cfgError.value = ''
    return
  }
  pendingConfigSaves++
  cfgSaving.value = true
  cfgError.value = ''
  try {
    // Merge onto the latest saved snapshot, not onto the draft: an
    // unrelated half-typed box must never ride along with this change.
    const next = await queueConfigSave({ [k]: wire }, () => knobAlreadySaved(k, wire))
    if (next) cfgMsg.value = 'Saved.'
  } catch (e) {
    cfgError.value = `${String(e)} — reverted to what is stored`
    try { await loadConfig() } catch { /* keeps the card as-is */ }
  } finally {
    pendingConfigSaves--
    cfgSaving.value = pendingConfigSaves > 0
  }
}

for (const k of selectKnobs) watch(() => draft[k], () => { void persistKnob(k) })
for (const k of debouncedKnobs) {
  watch(() => draft[k], () => {
    // Say what the box holds right now: a valid pending value must not
    // keep showing a complaint about the characters that came before it.
    const problem = knobProblem(k)
    cfgError.value = problem ? `${problem} — not saved` : ''
    window.clearTimeout(knobTimers[k])
    knobTimers[k] = window.setTimeout(() => { void persistKnob(k) }, 500)
  })
}

// loadConfig pulls the persisted engine options: cfgSnapshot for the
// config queue and the draft for the knobs above.
async function loadConfig() {
  const cfg = await backend.spoofGetConfig()
  cfgSnapshot.value = cfg
  settings.settings.sniConfig = cfg
  draft.method = String(cfg.method ?? 'hello_split')
  draft.fingerprint = String(cfg.fingerprint ?? 'legacy')
  draft.quicMode = String(cfg.quicMode ?? 'block')
  draft.ipMode = String(cfg.ipMode ?? 'ipv4')
  draft.handshakeTimeout = cfg.handshakeTimeout?.toString() ?? ''
  draft.maxConnections = cfg.maxConnections?.toString() ?? ''
  draft.fakeDelay = cfg.fakeDelay?.toString() ?? ''
  draft.seqOverlap = cfg.seqOverlap?.toString() ?? ''
  draft.paddingSize = cfg.paddingSize?.toString() ?? ''
}

async function persistLists() {
  busy.value = true
  err.value = ''
  try {
    await settings.save()
  } catch (e) { err.value = String(e) } finally { busy.value = false }
}

// Pin changes here are intentional user edits: bump the backend pin
// revision so SaveSettings accepts them. Without the bump a snapshot that
// predates a connect-time auto scan (or a failed-ping fallback scan)
// would keep the older revision and the backend would discard these pins.
function bumpSniSelectionRev() {
  settings.settings.sniSelectionRev = Number(settings.settings.sniSelectionRev ?? 0) + 1
}

// Bulk paste: dedupe against the store (and within the batch), then a
// single persist — pasting hundreds of IPs costs one settings save.
// Manual entries arrive checked (the common case: the user pasted
// endpoints to use).
async function addIps(values: string[]) {
  const existing = new Set(ipList.value.map((e) => e.ip))
  const fresh: SNIIP[] = []
  for (const v of values) {
    const ip = v.trim()
    if (!ip || existing.has(ip)) continue
    existing.add(ip)
    fresh.push({ ip, source: 'manual', selected: true })
  }
  if (fresh.length === 0) { msg.value = 'Nothing added (all duplicates).'; return }
  settings.settings.sniIps = [...(settings.settings.sniIps ?? []), ...fresh]
  settings.settings.sniSelectedIp = selectedIp.value
  bumpSniSelectionRev()
  await persistLists()
  msg.value = `Added ${fresh.length} IP(s).`
}

async function removeIp(i: number) {
  settings.settings.sniIps = (settings.settings.sniIps ?? []).filter((_, j) => j !== i)
  settings.settings.sniSelectedIp = selectedIp.value
  bumpSniSelectionRev()
  await persistLists()
}

// Checkbox toggle: store the explicit flag, then re-derive the pin
// (unchecking the pin yields to the first checked entry — the backend
// applies the same rule via spoofPinIP).
async function toggleIp(ip: string) {
  const e = ipList.value.find((x) => x.ip === ip)
  if (!e) return
  e.selected = e.selected === false
  settings.settings.sniSelectedIp = selectedIp.value
  bumpSniSelectionRev()
  await persistLists()
}

// "Remove N failed" bulk action: only entries with a failed scan stamp
// (never-scanned ones are kept), and never the primary entry.
async function removeFailedIps() {
  const pinned = selectedIp.value
  const list = settings.settings.sniIps ?? []
  const kept = list.filter((e) => !(e.lastAt && !e.lastOk) || e.ip === pinned)
  const removed = list.length - kept.length
  if (removed === 0) return
  settings.settings.sniIps = kept
  settings.settings.sniSelectedIp = selectedIp.value
  bumpSniSelectionRev()
  await persistLists()
  msg.value = `Removed ${removed} failing IP(s)${pinned ? ' (primary entry kept)' : ''}.`
}

async function addSnis(values: string[]) {
  const existing = new Set(sniList.value.map((e) => e.host))
  const fresh: SNISNI[] = []
  for (const v of values) {
    const host = normSni(v)
    if (!host || existing.has(host)) continue
    existing.add(host)
    fresh.push({ host, source: 'manual', selected: true })
  }
  if (fresh.length === 0) { msg.value = 'Nothing added (all duplicates).'; return }
  settings.settings.sniSnis = [...(settings.settings.sniSnis ?? []), ...fresh]
  settings.settings.sniSelectedSni = selectedSni.value
  bumpSniSelectionRev()
  await persistLists()
  msg.value = `Added ${fresh.length} SNI(s).`
}

async function removeSni(i: number) {
  settings.settings.sniSnis = (settings.settings.sniSnis ?? []).filter((_, j) => j !== i)
  settings.settings.sniSelectedSni = selectedSni.value
  bumpSniSelectionRev()
  await persistLists()
}

// Checkbox toggle (same contract as toggleIp, for the decoy-SNI list).
async function toggleSni(host: string) {
  const e = sniList.value.find((x) => x.host === host)
  if (!e) return
  e.selected = e.selected === false
  settings.settings.sniSelectedSni = selectedSni.value
  bumpSniSelectionRev()
  await persistLists()
}

// Bulk check/uncheck ("Check all"/"Uncheck all", Shift-click ranges):
// one store write, then re-derive the pin and persist once (same
// contract as toggleIp — an unchecked pin yields to the first checked).
async function setIpsChecked(keys: string[], checked: boolean) {
  const set = new Set(keys)
  for (const e of ipList.value) if (set.has(e.ip)) e.selected = checked
  settings.settings.sniSelectedIp = selectedIp.value
  bumpSniSelectionRev()
  await persistLists()
}
async function setSnisChecked(keys: string[], checked: boolean) {
  const set = new Set(keys)
  for (const e of sniList.value) if (set.has(e.host)) e.selected = checked
  settings.settings.sniSelectedSni = selectedSni.value
  bumpSniSelectionRev()
  await persistLists()
}

// Star action: pin any entry as the primary (checks it first). The
// backend pin policy keeps the stored pin while its entry is checked,
// so the starred row becomes the engine's dial target.
async function makeIpPrimary(ip: string) {
  const e = ipList.value.find((x) => x.ip === ip)
  if (!e) return
  e.selected = true
  settings.settings.sniSelectedIp = String(e.ip ?? '').trim()
  bumpSniSelectionRev()
  await persistLists()
}
async function makeSniPrimary(host: string) {
  const e = sniList.value.find((x) => x.host === host)
  if (!e) return
  e.selected = true
  settings.settings.sniSelectedSni = normSni(e.host)
  bumpSniSelectionRev()
  await persistLists()
}

async function removeFailedSnis() {
  const pinned = selectedSni.value
  const list = settings.settings.sniSnis ?? []
  const kept = list.filter((e) => !(e.lastAt && !e.lastOk) || normSni(e.host) === pinned)
  const removed = list.length - kept.length
  if (removed === 0) return
  settings.settings.sniSnis = kept
  settings.settings.sniSelectedSni = selectedSni.value
  bumpSniSelectionRev()
  await persistLists()
  msg.value = `Removed ${removed} failing SNI(s)${pinned ? ' (primary entry kept)' : ''}.`
}

const scanning = ref(false)
// Row key of the scan in flight — a bare IP or host (same values the
// cards put in `key`).
const scanningKey = ref('')
// Row key of a Ping & use probe in flight (same key shape).
const pinging = ref(false)
const pingingKey = ref('')

// The shared scanner slot can also be held by a scheduled/connect-time
// auto scan (see sni_scheduler.go / sni_autoscan.go). Poll the backend's
// live status from refresh() so background progress, cancellation and the
// disabled state of the manual controls match the one slot.
const scanInfo = ref<SNIScanStatus>({ running: false, done: 0, total: 0 })
const scanActive = computed(() => scanning.value || scanInfo.value.running)
const scanShownDone = computed(() => (scanning.value ? scanDone.value : scanInfo.value.done))
const scanShownTotal = computed(() => (scanning.value ? scanTotal.value : scanInfo.value.total))

const scanKind = ref<'ip' | 'sni' | ''>('')
const scanDone = ref(0)
const scanTotal = ref(0)

// Auto-scan strategy: 'all' probes every candidate and pins the fastest
// passing pair (default); 'first' stops at the first responding pair.
// Persisted Settings flag read by the Go auto scanner on every run.
const selectedStrategy = computed<'all' | 'first'>({
  get: () => (settings.settings.sniAutoScanStrategy === 'first' ? 'first' : 'all'),
  set: (v) => { settings.settings.sniAutoScanStrategy = v },
})
const strategyOptions = [
  { label: 'Scan everything then pick best', value: 'all' },
  { label: 'Pick first responding', value: 'first' },
]
async function saveStrategy() {
  const next = selectedStrategy.value
  err.value = ''
  try {
    await settings.save()
    msg.value = next === 'first'
      ? 'Auto-scan strategy: pick the first responding pair.'
      : 'Auto-scan strategy: scan everything then pick the best pair.'
  } catch (e) {
    settings.settings.sniAutoScanStrategy = next === 'first' ? 'all' : 'first'
    err.value = String(e)
  }
}
const checkedIpCount = computed(() => ipList.value.filter((e) => isChecked(e)).length)
const checkedSniCount = computed(() => sniList.value.filter((e) => isChecked(e)).length)
let scanPoll = 0
function startScanPoll(kind: 'ip' | 'sni') {
  scanKind.value = kind
  scanDone.value = 0
  scanTotal.value = 0
  window.clearInterval(scanPoll)
  scanPoll = window.setInterval(async () => {
    if (!scanning.value) return
    try {
      const s = await backend.scanSNIStatus()
      scanDone.value = s.done
      scanTotal.value = s.total
      const [ip, sni] = String(s.last ?? '').split(' / ')
      // Row keys are bare (an IP or a host), so the in-flight row is
      // found by value.
      if (kind === 'ip' && ip) {
        const row = ipList.value.find((e) => String(e.ip ?? '').trim() === ip)
        if (row) scanningKey.value = String(row.ip ?? '').trim()
      } else if (kind === 'sni' && sni) {
        const row = sniList.value.find((e) => normSni(e.host) === sni)
        if (row) scanningKey.value = String(row.host ?? '')
      }
    } catch { /* the run may have just finished */ }
  }, 250)
}
function stopScanPoll() {
  window.clearInterval(scanPoll)
  scanPoll = 0
  scanKind.value = ''
}

const ipHint = computed(() => {
  if (!ipList.value.some(isChecked)) {
    return 'No IPs checked — the engine uses the profile endpoint.'
  }
  return 'Checked IPs feed the engine; star one as primary.'
})
const sniHint = computed(() => {
  if (!sniList.value.some(isChecked)) {
    return 'No SNIs checked — the engine uses the profile SNI.'
  }
  return 'Checked SNIs rotate as decoys; star one as primary.'
})

const ipScanTitle = computed(() =>
  selectedSni.value
    ? `Probe this IP against the pinned SNI (${selectedSni.value}) with a real TLS handshake`
    : 'Check a decoy SNI first — an IP probe needs a ServerName to dial',
)
const ipPingTitle = computed(() =>
  selectedSni.value
    ? `Ping this IP against the pinned SNI (${selectedSni.value}) and, on success, select it as the primary IP`
    : 'Check a decoy SNI first — a ping needs a ServerName to present',
)
const sniScanTitle = computed(() =>
  selectedIp.value
    ? `Probe this SNI against the pinned IP (${selectedIp.value}) with a real TLS handshake`
    : 'Check an IP first — an SNI probe needs an endpoint to dial',
)
const sniPingTitle = 'Resolve this SNI over DoH, ping the address it returns, and on success add/select that IP as primary and use this SNI'
const scanCheckedIpsTitle = computed(() =>
  selectedSni.value
    ? `Probe every checked IP against the pinned SNI (${selectedSni.value}) — one TLS handshake per IP`
    : 'Check a decoy SNI first — IP probes need a ServerName to dial',
)
const scanCheckedSnisTitle = computed(() =>
  selectedIp.value
    ? `Probe the pinned IP (${selectedIp.value}) against every checked SNI — one TLS handshake per SNI`
    : 'Check an IP first — SNI probes need an endpoint to dial',
)

async function scanIp(key: string) {
  const sni = selectedSni.value
  if (!sni) return
  await scanPair([key], [sni], key, 'ip')
}

async function scanSni(host: string) {
  const ip = selectedIp.value
  if (!ip) return
  await scanPair([ip], [host], host, 'sni')
}

// "Scan checked (N)": the checked subset only, against the pinned
// counterpart — never the full matrix.
async function scanCheckedIps() {
  const sni = selectedSni.value
  const ips = ipList.value.filter((e) => isChecked(e)).map((e) => String(e.ip ?? '').trim()).filter(Boolean)
  if (!sni || ips.length === 0) return
  await scanPair(ips, [sni], '', 'ip')
}

async function scanCheckedSnis() {
  const snis = sniList.value.filter((e) => isChecked(e)).map((e) => normSni(e.host)).filter(Boolean)
  if (snis.length === 0) return
  const ip = selectedIp.value
  if (!ip) return
  await scanPair([ip], snis, '', 'sni')
}

// Ping & use: one row at a time. The backend resolves (SNI rows only),
// probes with a real TLS handshake and writes the selection; the store is
// reloaded so the card shows the new primary and stamps.
async function pingUseIp(ip: string) {
  if (busy.value || scanActive.value || pinging.value) return
  pinging.value = true
  pingingKey.value = ip
  err.value = ''
  msg.value = ''
  try {
    const r = await backend.pingUseSpoofIP(ip)
    if (r.ok) {
      msg.value = `Ping ${r.sni} @ ${r.ip}: OK${r.latencyMs ? ` ?· ${r.latencyMs} ms` : ''} — selected as the primary IP.`
    } else {
      msg.value = `Ping ${r.sni} @ ${r.ip}: failed${r.error ? ` — ${r.error}` : ''}.`
    }
    await settings.load()
  } catch (e) {
    err.value = String(e)
  } finally {
    pinging.value = false
    pingingKey.value = ''
  }
}

async function pingUseSni(host: string) {
  if (busy.value || scanActive.value || pinging.value) return
  pinging.value = true
  pingingKey.value = host
  err.value = ''
  msg.value = ''
  try {
    const r = await backend.pingUseSpoofSNI(host)
    const target = `${r.sni} → ${r.ip || 'no address'}`
    if (r.ok) {
      msg.value = `Ping ${target}: OK${r.latencyMs ? ` ?· ${r.latencyMs} ms` : ''} — IP ${r.ip} added and selected as primary.`
    } else {
      msg.value = `Ping ${target}: failed${r.error ? ` — ${r.error}` : ''}.`
    }
    await settings.load()
  } catch (e) {
    err.value = String(e)
  } finally {
    pinging.value = false
    pingingKey.value = ''
  }
}

// One probe at a time (the backend rejects concurrent runs): flag the
// row(s), poll live progress, round-trip, then reload the scanner
// stamps. `key` is a row key as the cards build them (a bare IP or host).
async function scanPair(ips: string[], snis: string[], key: string, kind: 'ip' | 'sni') {
  scanning.value = true
  scanningKey.value = key
  err.value = ''
  msg.value = ''
  startScanPoll(kind)
  try {
    const r = await backend.scanSNIPairs(ips, snis)
    if (r.length === 1) {
      const hit = r[0]
      const target = `${hit.sni} @ ${hit.ip}`
      if (hit.ok) {
        msg.value = `Scan ${target}: OK${hit.latencyMs ? ` ?· ${hit.latencyMs} ms` : ''}.`
      } else {
        msg.value = `Scan ${target}: failed${hit.error ? ` — ${hit.error}` : ''}.`
      }
    } else {
      const ok = r.filter((x) => x.ok).length
      msg.value = `Scanned ${r.length} pair(s): ${ok} OK, ${r.length - ok} failed.`
    }
    await settings.load()
  } catch (e) {
    // A user Cancel surfaces as context canceled — not an error.
    const m = String(e)
    if (/canceled|cancelled/i.test(m)) msg.value = 'Scan cancelled.'
    else err.value = m
  } finally {
    stopScanPoll()
    scanning.value = false
    scanningKey.value = ''
  }
}

async function cancelScan() {
  try { await backend.cancelSNIScan() } catch { /* run may have finished */ }
}

async function resetLists() {
  busy.value = true
  err.value = ''
  try {
    await backend.resetSNIDefaults()
    await settings.load()
    msg.value = 'Lists reset to curated defaults.'
  } catch (e) { err.value = String(e) } finally { busy.value = false }
}

async function clearLogs() {
  logGeneration += 1
  const through = logs.value.reduce((max, l) => Math.max(max, Number(l.id ?? 0)), logCursor)
  logs.value = []
  logCursor = through
  connection.clearSniLogs(through)
  try {
    const latest = await backend.recentLogs(1)
    const newest = latest.reduce((max, l) => Math.max(max, Number(l.id ?? 0)), through)
    logCursor = Math.max(logCursor, newest)
    connection.clearSniLogs(newest)
  } catch { /* keep the local watermark when the backend is unavailable */ }
}

let timer = 0
// Set on unmount: the mount repair below awaits several RPCs, and an
// interval installed after the tab is gone was never cleared (every quick
// visit leaked another 2 s poller).
let disposed = false

onMounted(async () => {
  void cfStore.load()
  try {
    await loadConfig()
  } catch (e) { err.value = String(e) }
  // Fresh profiles: the store may predate an import done from another
  // shell, which is exactly how a convertible profile shows up here.
  try { await profiles.load() } catch { /* keep store */ }
  await loadPrivileged()
  await refresh()
  if (disposed) return
  timer = window.setInterval(refresh, 2000)
})

onUnmounted(() => {
  disposed = true
  window.clearInterval(timer)
  window.clearInterval(scanPoll)
  // A half-typed box must not lose its value to a tab switch: flush what
  // is still pending instead of dropping the timers with the component.
  for (const k of debouncedKnobs) {
    if (knobTimers[k]) void persistKnob(k)
  }
})
</script>

<style scoped>
.sni-sched { display: flex; flex-direction: column; gap: 2px; }
.sni-sched-row { display: flex; align-items: center; gap: 8px; font-size: var(--fs-md); font-weight: 400; padding: 3px 0; cursor: pointer; }
.sni-sched-hist { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 10px; padding: 4px 0; border-top: 1px solid var(--border); font-size: var(--fs-sm); font-variant-numeric: tabular-nums; }
</style>

