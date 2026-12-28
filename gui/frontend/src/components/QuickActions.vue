<!-- Quick Actions: four animated control cards for the everyday actions.
     Each card keeps a real backend effect (selection, latency probes, TUN,
     live OS proxy) while surfacing its state in the card itself. -->
<template>
  <section class="nb-qa-section">
    <div class="nb-section-head nb-qa-head">
      <span class="nb-section-title">Quick Actions</span>
      <span v-if="testing" class="nb-qa-progress" role="status">
        <span class="nb-qa-progress-dot" aria-hidden="true" />
        {{ testedCount }} / {{ profiles.profiles.length }} tested
      </span>
    </div>

    <div class="nb-qa-grid">
      <button
        type="button"
        class="nb-qa nb-qa--blue"
        :class="{ 'is-done': pingState === 'ok', 'is-error': pingState === 'fail', 'is-busy': pinging }"
        :disabled="pinging || !pingTargetProfile"
        :aria-busy="pinging"
        :title="pingTitle"
        @click="pingCurrent"
      >
        <span class="nb-qa-glow" aria-hidden="true" />
        <span class="nb-qa-top">
          <span class="nb-qa-ico ico ico-blue">
            <span class="nb-qa-halo" aria-hidden="true" />
            <Icon
              :name="pinging ? 'refresh' : pingState === 'ok' ? 'check' : pingState === 'fail' ? 'x' : 'bolt'"
              :size="22"
              :class="{ 'nb-qa-spin-ico': pinging }"
            />
          </span>
          <span class="nb-qa-go" aria-hidden="true"><Icon name="chevron" :size="16" /></span>
        </span>
        <span class="nb-qa-copy">
          <span class="t">{{ pinging ? 'Testing…' : 'Ping' }}</span>
          <span class="s" :class="{ err: pingState === 'fail' }">{{ pingSub }}</span>
        </span>
      </button>

      <button
        type="button"
        class="nb-qa nb-qa--green"
        :class="{ 'is-running': testing }"
        :disabled="testing || profiles.profiles.length === 0"
        :aria-busy="testing"
        @click="testAll"
      >
        <span class="nb-qa-glow" aria-hidden="true" />
        <span class="nb-qa-top">
          <span class="nb-qa-ico ico ico-green">
            <span class="nb-qa-halo" aria-hidden="true" />
            <Icon
              :name="testing ? 'refresh' : 'list'"
              :size="22"
              :class="{ 'nb-qa-spin-ico': testing }"
            />
          </span>
          <span class="nb-qa-go" aria-hidden="true"><Icon name="chevron" :size="16" /></span>
        </span>
        <span class="nb-qa-copy">
          <span class="t">{{ testing ? 'Testing…' : 'Test All' }}</span>
          <span class="s">{{ testing ? 'Probing latencies' : 'Check every server' }}</span>
        </span>
        <span v-if="testing" class="nb-qa-meter" aria-hidden="true">
          <span class="nb-qa-meter-fill" :style="{ width: testProgress + '%' }" />
        </span>
      </button>

      <button
        type="button"
        class="nb-qa nb-qa--purple"
        :class="{ active: tunOn }"
        :aria-pressed="tunOn"
        @click="toggleTun"
      >
        <span class="nb-qa-glow" aria-hidden="true" />
        <span class="nb-qa-top">
          <span class="nb-qa-ico ico ico-purple">
            <span class="nb-qa-halo" aria-hidden="true" />
            <Icon name="shield" :size="22" />
          </span>
          <span class="nb-qa-switch" :class="{ on: tunOn }" aria-hidden="true">
            <span class="nb-qa-knob" />
          </span>
        </span>
        <span class="nb-qa-copy">
          <span class="t">TUN Mode</span>
          <span class="s">{{ tunOn ? 'Enabled' : 'Full tunnel' }}</span>
        </span>
      </button>

      <button
        type="button"
        class="nb-qa nb-qa--pink"
        :class="{ active: sysProxyOn, 'is-error': !!sysProxyMsg, 'is-busy': sysProxyBusy }"
        :disabled="sysProxyBusy"
        :aria-pressed="sysProxyOn"
        :aria-busy="sysProxyBusy"
        @click="toggleSysProxy"
      >
        <span class="nb-qa-glow" aria-hidden="true" />
        <span class="nb-qa-top">
          <span class="nb-qa-ico ico ico-pink">
            <span class="nb-qa-halo" aria-hidden="true" />
            <Icon name="globe" :size="22" />
          </span>
          <span class="nb-qa-switch" :class="{ on: sysProxyOn }" aria-hidden="true">
            <span class="nb-qa-knob" />
          </span>
        </span>
        <span class="nb-qa-copy">
          <span class="t">System Proxy</span>
          <span class="s" :class="{ err: !!sysProxyMsg }">{{ sysProxyMsg || sysProxyLabel }}</span>
        </span>
      </button>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import Icon from './Icon.vue'
import { backend } from '../api'
import { useProfilesStore } from '../stores/profiles'
import { useSettingsStore } from '../stores/settings'
import { useConnectionStore } from '../stores/connection'

const profiles = useProfilesStore()
const settings = useSettingsStore()
const connection = useConnectionStore()
const tunOn = computed(() => settings.settings.tunEnabled)
// Live OS proxy switch (Connect applies it in proxy mode and leaves it
// off in TUN mode; this button flips the real switch instead of a
// settings flag).
const sysProxyLive = ref<boolean | null>(null)
const sysProxyBusy = ref(false)
const sysProxyMsg = ref('')
const sysProxyOn = computed(() => sysProxyLive.value ?? settings.settings.systemProxy)
const sysProxyLabel = computed(() => (sysProxyOn.value ? 'On' : 'Off'))
const testing = ref(false)
const testedCount = ref(0)
const testProgress = computed(() => {
  const total = profiles.profiles.length
  if (!testing.value || total <= 0) return 0
  return Math.min(100, Math.round((testedCount.value / total) * 100))
})

// Ping tests the config whose tunnel is actually up when connected, else the
// currently selected config. It never changes the selection.
const pingTargetProfile = computed(() => {
  const runningId = connection.status.running ? connection.status.profileId : ''
  const id = runningId || settings.settings.activeProfileId || profiles.profiles[0]?.id || ''
  return profiles.profiles.find((p) => p.id === id) ?? null
})
const pinging = ref(false)
const pingState = ref<'' | 'ok' | 'fail'>('')
const pingLatency = ref(0)
const pingSub = computed(() => {
  if (pinging.value) return 'Probing latency'
  if (pingState.value === 'ok') return `${pingLatency.value} ms`
  if (pingState.value === 'fail') return 'No response'
  return connection.status.running && connection.status.profileId
    ? 'Connected server'
    : 'Selected server'
})
const pingTitle = computed(() => {
  const p = pingTargetProfile.value
  if (!p) return 'No server selected'
  return connection.status.running && connection.status.profileId
    ? `Ping connected server: ${p.name}`
    : `Ping selected server: ${p.name}`
})

async function pingCurrent() {
  const p = pingTargetProfile.value
  if (!p || pinging.value) return
  pinging.value = true
  pingState.value = ''
  pingLatency.value = 0
  try {
    await profiles.test(p.id)
    const latency = profiles.latencies[p.id] ?? -1
    if (profiles.lastError[p.id] || !(latency > 0)) {
      pingState.value = 'fail'
    } else {
      pingLatency.value = latency
      pingState.value = 'ok'
    }
  } catch {
    pingState.value = 'fail'
  } finally {
    pinging.value = false
  }
}

// A new selection / connection target invalidates the previous readout.
watch(() => pingTargetProfile.value?.id ?? '', () => {
  if (pinging.value) return
  pingState.value = ''
  pingLatency.value = 0
})

/** Probe every profile once (sequentially, failures recorded per
 *  row by the store — never aborts the batch). */
async function testAll() {
  if (testing.value || profiles.profiles.length === 0) return
  testing.value = true
  testedCount.value = 0
  try {
    for (const p of profiles.profiles) {
      try {
        await profiles.test(p.id)
      } catch {
        /* recorded on the row; keep going */
      }
      testedCount.value++
    }
  } finally {
    testing.value = false
  }
}

async function toggleTun() {
  const next = !settings.settings.tunEnabled
  settings.settings.tunEnabled = next
  try {
    await settings.save()
  } catch {
    // Disk did not keep the choice: roll back, or the tile keeps claiming a
    // tunnel mode the next connect will not actually use.
    settings.settings.tunEnabled = !next
  }
}

async function toggleSysProxy() {
  if (sysProxyBusy.value) return
  sysProxyBusy.value = true
  sysProxyMsg.value = ''
  // Toggle FROM the displayed state (sysProxyOn = live ?? settings):
  // checking sysProxyLive alone could show "On" (settings fallback)
  // yet re-enable on click when the live probe never succeeded.
  const wantOn = !sysProxyOn.value
  try {
    if (wantOn) await backend.enableSystemProxyGUI()
    else await backend.disableSystemProxyGUI()
  } catch (e) {
    // This used to be a silent catch that deferred the message to the
    // System card — which is often not even mounted, so a refused call
    // rendered as a successful toggle.
    sysProxyMsg.value = String(e)
  } finally {
    sysProxyBusy.value = false
  }
  // Re-read the OS instead of assigning wantOn: this tile reports a
  // real switch, and one that refused to move must not render as moved.
  await refreshSysProxyLive()
}

async function refreshSysProxyLive() {
  try {
    sysProxyLive.value = await backend.getSystemProxyState()
  } catch {
    /* probe unavailable: the settings flag stays as fallback */
  }
}

// Connect applies the OS proxy in proxy mode and leaves it off in TUN
// mode (autoProxyOn owns the revert), so the real switch can flip while
// this card is mounted — re-read it on every core state change.
watch(() => connection.status.running, refreshSysProxyLive)

onMounted(() => {
  refreshSysProxyLive()
  connection.acquire()
})
onUnmounted(() => {
  connection.release()
})
</script>
