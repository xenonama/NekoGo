<!-- Scrollable server list. Renders only real backend profiles;
     empty states replace the old mock catalog. Emits select/test. -->
<template>
  <div :ref="attach" class="nb-list" @scroll="onScroll">
    <!-- Feature 47: 1000+ profiles render through a virtual window; the
         spacers keep the scroll height of the full list. -->
    <div v-if="padTop > 0" :style="{ height: padTop + 'px', flex: '0 0 auto' }" aria-hidden="true" />
    <ServerCard
      v-for="s in rows"
      :key="s.id"
      :server="s"
      :selected="s.id === selectedId"
      :active="isActive(s.id)"
      :testing="testing.has(s.id)"
      :failed="!!profiles.lastError[s.id]"
      :fail-title="failTitle(s.id)"
      @select="$emit('select', $event)"
      @test="testOne"
    />
    <div v-if="padBottom > 0" :style="{ height: padBottom + 'px', flex: '0 0 auto' }" aria-hidden="true" />
    <div v-if="servers.length === 0" class="nb-empty">
      <Icon name="cat" :size="48" class="nb-empty-cat" />
      <p><strong>{{ profiles.profiles.length === 0 ? 'No servers yet' : 'No servers found' }}</strong></p>
      <p class="muted">{{ profiles.profiles.length === 0 ? 'Add some in Proxies.' : 'Try a different search.' }}</p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import Icon from './Icon.vue'
import ServerCard from './ServerCard.vue'
import { useProfilesStore } from '../stores/profiles'
import { useConnectionStore } from '../stores/connection'
import { mostUsedProfiles } from '../mostUsed'
import type { ServerRow } from '../data/servers'
import { profileEndpointLabel } from '../aether'
import { useVirtualRows } from '../useVirtualRows'

const props = defineProps<{ search: string; selectedId: string }>()
defineEmits<{ (e: 'select', id: string): void }>()

const profiles = useProfilesStore()
const connection = useConnectionStore()
const testing = ref<Set<string>>(new Set())

/** The row carrying the live connection (parity with ProxiesTable's
 *  active pill: selection alone never says which core is running). */
function isActive(id: string): boolean {
  return connection.status.running && connection.status.profileId === id
}

/** Top 25 by usage (selected row always visible). With a search the rail
 *  deliberately scans every profile so nothing becomes unreachable. */
const rankedWindow = computed(() => mostUsedProfiles(profiles.profiles, props.selectedId))

const servers = computed<ServerRow[]>(() => {
  const q = props.search.trim().toLowerCase()
  const source = q ? profiles.profiles : rankedWindow.value
  return source
    .filter((p) => !q || p.name.toLowerCase().includes(q) || p.address.toLowerCase().includes(q))
    .map((p) => ({
      id: p.id,
      name: p.name,
      city: profileEndpointLabel(p),
      countryCode: p.countryCode ?? '',
      latencyMs: profiles.latencies[p.id] ?? -1,
      testedAt: profiles.testedAt[p.id] ?? p.lastTestedAt,
    }))
})

// Search scans the full profile list, which can be 1000+ rows: render only
// the rows near the viewport (60px card + 6px flex gap = 66px per row).
const { attach, onScroll, rows, padTop, padBottom, scrollToIndex } = useVirtualRows(servers, {
  rowHeight: 66,
  overscan: 6,
  threshold: 100,
})

// Reveal the selected row and reset to the top when the query changes.
watch(() => props.search, () => {
  scrollToIndex(0, 'start')
})
watch(() => props.selectedId, (id) => {
  const i = servers.value.findIndex((s) => s.id === id)
  if (i >= 0) scrollToIndex(i)
})

/** Tooltip for a failed row: error message + when it failed. */
function failTitle(id: string): string {
  const msg = profiles.lastError[id]
  if (!msg) return ''
  const at = profiles.lastErrorAt[id]
  let when = ''
  if (at) {
    const t = new Date(at).getTime()
    when = Number.isNaN(t) ? at : new Date(t).toLocaleString()
  }
  return when ? `${msg} (failed ${when})` : msg
}

// Keep the active-core pill fresh while the list is mounted.
onMounted(() => connection.acquire())
onUnmounted(() => connection.release())

async function testOne(id: string) {
  testing.value = new Set(testing.value).add(id)
  try {
    await profiles.test(id)
  } catch {
    /* failure is shown via the Failed badge */
  } finally {
    const s = new Set(testing.value)
    s.delete(id)
    testing.value = s
  }
}
</script>
