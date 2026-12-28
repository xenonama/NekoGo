<!-- Advanced "Profile tools": the per-profile expert actions (speed/IP
     probes, duplicate, move-to-group, edit-as-JSON) that the Proxies
     table leaves out, plus the whole-store Repair action. Proxies itself
     keeps Connect / Test / Edit / Delete / Re-detect. One card, one head. -->
<template>
  <div class="stg-card">
    <div class="stg-head">
      <span class="stg-head-chip"><Icon name="wrench" :size="22" /></span>
      <span class="stg-head-text">
        <span class="stg-head-title">Profile tools</span>
        <span class="stg-head-sub">Speed/IP probes, duplicate, move, raw JSON, and whole-store repair</span>
      </span>
    </div>
    <div v-if="profiles.profiles.length === 0" class="muted">No profiles yet — add one in Proxies.</div>
    <template v-else>
      <div class="toolbar">
        <PickSelect
          v-model="targetId"
          icon="servers"
          title="Profile under test"
          aria-label="Profile under test"
          quiet
          :disabled="busy"
          :options="targetOptions"
        />
        <span v-if="note" class="muted">{{ note }}</span>
      </div>
      <div class="stg-row">
        <span class="stg-chip"><Icon name="download" :size="18" /></span>
        <span class="stg-meta">
          <span class="stg-title">Speed test</span>
          <span class="stg-sub">Switches to this profile, measures, restores</span>
        </span>
        <span class="stg-ctl">
          <button class="nb-act nb-act--primary" :disabled="probeBlocked || !target" @click="probeSpeed">
            <Icon name="download" :size="14" />{{ busy && busyWhat === 'speed' ? 'Measuring…' : 'Run speed test' }}
          </button>
        </span>
      </div>
      <div class="stg-row">
        <span class="stg-chip"><Icon name="globe" :size="18" /></span>
        <span class="stg-meta">
          <span class="stg-title">IP test</span>
          <span class="stg-sub">Switches to this profile, probes egress, restores</span>
        </span>
        <span class="stg-ctl">
          <button class="nb-act" :disabled="probeBlocked || !target" @click="probeIP">
            <Icon name="globe" :size="14" />{{ busy && busyWhat === 'ip' ? 'Probing…' : 'Run IP test' }}
          </button>
        </span>
      </div>
      <div class="stg-row">
        <span class="stg-chip"><Icon name="copy" :size="18" /></span>
        <span class="stg-meta">
          <span class="stg-title">Duplicate profile</span>
          <span class="stg-sub">Clone via saveProfile (new id + suffix)</span>
        </span>
        <span class="stg-ctl">
          <button class="nb-act" :disabled="busy || !target" @click="duplicate">
            <Icon name="copy" :size="14" />Duplicate
          </button>
        </span>
      </div>
      <div class="stg-row">
        <span class="stg-chip"><Icon name="folder" :size="18" /></span>
        <span class="stg-meta">
          <span class="stg-title">Move to group</span>
          <span class="stg-sub">Re-file this profile via saveProfile</span>
        </span>
        <span class="stg-ctl stg-ctl--pair">
          <PickSelect
            v-model="moveGroup"
            icon="folder"
            title="Target group"
            aria-label="Target group"
            quiet
            :disabled="busy || !target"
            :options="groupOptions"
          />
          <button class="nb-act" :disabled="!canMove" @click="moveToGroup">
            <Icon name="folder" :size="14" />Move
          </button>
        </span>
      </div>
      <div class="stg-row">
        <span class="stg-chip"><Icon name="code" :size="18" /></span>
        <span class="stg-meta">
          <span class="stg-title">Edit as JSON</span>
          <span class="stg-sub">Raw profile editor with validation</span>
        </span>
        <span class="stg-ctl">
          <button class="nb-act" :disabled="busy || !target" @click="openJson">
            <Icon name="code" :size="14" />Open editor
          </button>
        </span>
      </div>
      <div v-if="msg" class="muted">{{ msg }}</div>
    </template>
    <div class="stg-row">
      <span class="stg-chip"><Icon name="wrench" :size="18" /></span>
      <span class="stg-meta">
        <span class="stg-title">Repair config</span>
        <span class="stg-sub">Duplicates, orphaned runtime state, dangling groups and feeds</span>
      </span>
      <span class="stg-ctl">
        <button class="nb-act" :disabled="busy || repairBusy" @click="repairPrompt = true">
          <Icon name="wrench" :size="14" />{{ repairBusy ? 'Repairing…' : 'Repair config' }}
        </button>
      </span>
    </div>
    <div v-if="repairResult" class="muted">{{ repairSummary }}</div>
    <JsonEditorModal
      v-model="showJson"
      :profile="editingProfile"
      @saved="onProfileSaved"
    />
    <!-- New-group name input. Teleported to the body because the card is
         a size container, which would otherwise become the containing
         block for the fixed overlay (same reason as ProxiesTable). -->
    <Teleport to="body">
      <div
        v-if="groupPrompt"
        class="nb-modal-overlay"
        @click.self="cancelNewGroup"
        @keydown.esc.prevent="cancelNewGroup"
      >
        <div class="nb-modal" role="dialog" aria-modal="true" aria-label="New group">
          <div class="nb-modal-head">
            <span class="nb-section-title">New group</span>
            <button class="nb-icon-btn" title="Close" @click="cancelNewGroup">
              <Icon name="x" :size="18" />
            </button>
          </div>
          <p class="muted nb-modal-hint">
            Name a remark group, then "{{ target?.name }}" moves into it.
          </p>
          <label class="nb-sub-field">
            <span class="muted">Group remark</span>
            <input
              ref="groupInput"
              v-model="newGroupName"
              placeholder="e.g. US nodes"
              @keydown.enter.prevent="submitNewGroup"
            />
          </label>
          <div class="nb-modal-foot">
            <button class="nb-act nb-act--ghost" @click="cancelNewGroup">
              <Icon name="x" :size="14" />Cancel
            </button>
            <button class="nb-act nb-act--primary" :disabled="!newGroupName.trim()" @click="submitNewGroup">
              <Icon name="check" :size="14" />Move
            </button>
          </div>
        </div>
      </div>
      <div
        v-if="repairPrompt"
        class="nb-modal-overlay"
        @click.self="repairPrompt = false"
        @keydown.esc.prevent="repairPrompt = false"
      >
        <div class="nb-modal" role="dialog" aria-modal="true" aria-label="Repair config">
          <div class="nb-modal-head">
            <span class="nb-section-title">Repair config</span>
            <button class="nb-icon-btn" title="Close" @click="repairPrompt = false">
              <Icon name="x" :size="18" />
            </button>
          </div>
          <p class="muted nb-modal-hint">
            This removes duplicate profiles, prunes runtime state for profiles that no
            longer exist, clears an active id that points at a deleted profile, and drops
            duplicate groups or unreadable subscription records. The profile carrying
            traffic is never removed, and the regular config backup is refreshed.
          </p>
          <div class="nb-modal-foot">
            <button class="nb-act nb-act--ghost" @click="repairPrompt = false">
              <Icon name="x" :size="14" />Cancel
            </button>
            <button class="nb-act nb-act--primary" @click="runRepair">
              <Icon name="wrench" :size="14" />Repair
            </button>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import Icon from '../Icon.vue'
import PickSelect from '../PickSelect.vue'
import JsonEditorModal from '../JsonEditorModal.vue'
import { useProfilesStore } from '../../stores/profiles'
import { useConnectionStore } from '../../stores/connection'
import { useSettingsStore } from '../../stores/settings'
import { backend } from '../../api'
import type { ConfigRepairReport, Profile } from '../../types'

const profiles = useProfilesStore()
const connection = useConnectionStore()
const settings = useSettingsStore()

const targetId = ref(settings.settings.activeProfileId || profiles.profiles[0]?.id || '')
const busy = ref(false)
const busyWhat = ref('')
const note = ref('')
const msg = ref('')
const moveGroup = ref('')
const groupPrompt = ref(false)
const newGroupName = ref('')
const groupInput = ref<HTMLInputElement | null>(null)
const showJson = ref(false)
const editingProfile = ref<Profile | null>(null)
const repairPrompt = ref(false)
const repairBusy = ref(false)
const repairResult = ref<ConfigRepairReport | null>(null)

const repairSummary = computed(() => {
  const r = repairResult.value
  if (!r) return ''
  if (!r.changed) return 'Config is already clean.'
  const parts: string[] = []
  if (r.removedProfiles?.length) parts.push(`${r.removedProfiles.length} duplicate profile(s)`)
  if (r.prunedStateEntries) parts.push(`${r.prunedStateEntries} stale runtime row(s)`)
  if (r.clearedActiveProfile) parts.push('a dangling active profile id')
  if (r.removedProxyGroups?.length) parts.push(`${r.removedProxyGroups.length} duplicate group name(s)`)
  if (r.removedSubscriptions?.length) parts.push(`${r.removedSubscriptions.length} unreadable feed(s)`)
  if (r.removedCollapsedGroups) parts.push(`${r.removedCollapsedGroups} collapsed-group reference(s)`)
  return parts.length ? `Repaired: ${parts.join(', ')}.` : 'Repaired.'
})

async function runRepair() {
  repairPrompt.value = false
  repairBusy.value = true
  msg.value = ''
  try {
    repairResult.value = await backend.repairConfig()
    await Promise.all([profiles.load(), settings.load()])
    msg.value = repairResult.value.changed ? 'Repair applied.' : 'Nothing to repair.'
  } catch (e) {
    msg.value = String(e)
  } finally {
    repairBusy.value = false
  }
}

const target = computed(() => profiles.profiles.find((p) => p.id === targetId.value) ?? null)

// A row probe switches the active profile and reconnects, so it must not
// start while another connect owns the core — the switch would be refused
// and the measurement would ride whatever tunnel is already up.
const probeBlocked = computed(() => busy.value || connection.busy || connection.connectBusy)

const groupNames = computed(() =>
  [...new Set([
    ...profiles.profiles.map((p) => p.group).filter((g): g is string => !!g),
    ...(settings.settings.proxyGroups ?? []),
  ])].sort(),
)

const targetOptions = computed(() =>
  profiles.profiles.map((p) => ({ value: p.id, label: p.name })),
)
const groupOptions = computed(() => [
  { value: '', label: '(no group)' },
  ...groupNames.value.map((g) => ({ value: g, label: g })),
  { value: '__new__', label: 'New group…' },
])

/** Picking the group the profile already sits in is a no-op, so Move stays
 *  disabled until the choice actually changes something. */
const canMove = computed(() => {
  if (busy.value || !target.value) return false
  const g = moveGroup.value
  return g === '__new__' || g !== (target.value.group ?? '')
})

// Keep the selector on a live profile when the list changes.
watch(() => profiles.profiles.length, () => {
  if (!profiles.profiles.some((p) => p.id === targetId.value)) {
    targetId.value = profiles.profiles[0]?.id || ''
  }
})

// The move picker must show the group the chosen profile is actually in;
// otherwise it keeps a stale choice from a previous profile (or from the
// last move) and the next Move silently re-files to the wrong group.
watch(
  () => [target.value?.id, target.value?.group] as const,
  () => {
    moveGroup.value = target.value?.group ?? ''
  },
  { immediate: true },
)

/** Temporarily switch the active profile to id, run fn (a network
 *  tool against the now-active core), then restore the previous
 *  selection and connection. Moved with the row probes. */
async function withSwitchedProfile(id: string, fn: () => Promise<void>) {
  const prevActive = settings.settings.activeProfileId
  const wasRunning = connection.status.running
  const wasProfile = connection.status.profileId
  if (wasRunning && wasProfile === id) {
    try {
      await fn()
    } finally {
      // The IP test stamps the measured country on this profile in the
      // backend; reload so its flag updates without a manual refresh.
      await profiles.load()
    }
    return
  }
  await settings.setActiveProfileId(id)
  try {
    if (!(await connection.connect(id))) {
      // Measuring now would ride the PREVIOUS tunnel while the note labels
      // the result with this profile's name — a wrong answer presented as
      // a right one. The finally below still restores the old selection.
      throw new Error(connection.error || 'another connect is in progress')
    }
    await fn()
  } finally {
    try {
      if (prevActive !== id) await settings.setActiveProfileId(prevActive)
    } catch {
      /* keep the probed selection when restore fails */
    }
    if (wasRunning && wasProfile && wasProfile !== id) {
      await connection.connect(wasProfile)
    } else if (!wasRunning) {
      await connection.disconnect()
    }
    await profiles.load()
  }
}

async function probeSpeed() {
  if (probeBlocked.value || !target.value) return
  busy.value = true
  busyWhat.value = 'speed'
  note.value = 'Switching…'
  msg.value = ''
  try {
    await withSwitchedProfile(target.value.id, async () => {
      note.value = 'Measuring…'
      const r = await backend.startSpeedTest()
      if (r.error) note.value = `Speed failed: ${r.error}`
      else note.value = `↓ ${r.downloadMbps ?? '—'} Mbps · ↑ ${r.uploadMbps ?? '—'} Mbps · ${r.latencyMs ?? '—'} ms`
    })
  } catch (e) {
    note.value = String(e)
  } finally {
    busy.value = false
    busyWhat.value = ''
  }
}

async function probeIP() {
  if (probeBlocked.value || !target.value) return
  busy.value = true
  busyWhat.value = 'ip'
  note.value = 'Switching…'
  msg.value = ''
  try {
    await withSwitchedProfile(target.value.id, async () => {
      note.value = 'Probing…'
      const r = await backend.startIPTest()
      if (r.error) note.value = `IP failed: ${r.error}`
      else note.value = `IP ${r.ip ?? '—'}${r.country || r.cc ? ` (${r.country || r.cc})` : ''}`
    })
  } catch (e) {
    note.value = String(e)
  } finally {
    busy.value = false
    busyWhat.value = ''
  }
}

/** Clone the profile via saveProfile (new id + suffix). */
async function duplicate() {
  if (!target.value) return
  busy.value = true
  msg.value = ''
  try {
    const p = target.value
    const copy: Profile = {
      ...p, id: '', name: `${p.name} (copy)`,
      lastLatency: undefined, lastTestedAt: undefined, lastConnectedAt: undefined,
    }
    const saved = await profiles.save(copy)
    msg.value = `Duplicated as ${saved.name}.`
    targetId.value = saved.id
  } catch (e) {
    msg.value = String(e)
  } finally {
    busy.value = false
  }
}

/** Move the profile to a group via saveProfile. "New group…" asks for
 *  the name in the app's own dialog: WebView2 can refuse prompt()
 *  outright, which left the option doing nothing at all. */
async function moveToGroup() {
  if (!target.value) return
  const g = moveGroup.value
  if (g === '__new__') {
    newGroupName.value = ''
    groupPrompt.value = true
    void nextTick(() => groupInput.value?.focus())
    return
  }
  await applyMove(g)
}

async function submitNewGroup() {
  const name = newGroupName.value.trim()
  if (!name) return
  groupPrompt.value = false
  await applyMove(name)
}

async function applyMove(g: string) {
  if (!target.value) return
  const name = g.trim()
  const isNewGroup = !!name && !groupNames.value.includes(name)
  busy.value = true
  msg.value = ''
  try {
    const saved = await profiles.save({ ...target.value, group: name || undefined })
    // A name created here must survive the profile moving out later, so
    // mirror it into Settings just like Proxies' group editor does.
    if (isNewGroup) {
      const prev = settings.settings.proxyGroups ?? []
      settings.settings.proxyGroups = [...prev, name]
      try {
        await settings.save()
      } catch {
        settings.settings.proxyGroups = prev
      }
    }
    msg.value = name ? `Moved to ${name}.` : 'Removed from group.'
    moveGroup.value = saved.group ?? ''
  } catch (e) {
    msg.value = String(e)
  } finally {
    busy.value = false
  }
}

/** Cancel the "New group…" prompt without leaving that pseudo-choice in
 *  the picker, which would make the next Move reopen the prompt. */
function cancelNewGroup() {
  groupPrompt.value = false
  moveGroup.value = target.value?.group ?? ''
}

function openJson() {
  editingProfile.value = target.value
  showJson.value = true
}

async function onProfileSaved() {
  await profiles.load()
}
</script>
