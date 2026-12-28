<!-- One shell for both modes: the nav, pages and right panel never
     remount on a mode switch. Advanced only reveals extra sections
     inside the same Simple tabs. -->
<template>
  <div class="nb-root">
    <!-- Above both branches: with the native caption gone this is the only
         way to move or close the window, including while settings load. -->
    <TitleBar />
    <div v-if="!settings.loaded" class="nb-splash">
      <img class="nb-logo-img" :src="appIcon" alt="NekoGo" draggable="false" />
      <span class="nb-spin" title="Loading…" />
    </div>
    <SimpleShell
      v-else
      :version="version"
      :mode="settings.settings.advancedMode ? 'advanced' : 'simple'"
      :startup-error="startupError"
      @dismiss-error="startupError = ''"
    />
    <CustomContextMenu v-if="settings.loaded" />
    <ElevationPrompt />
    <ConfirmPrompt />
  </div>
</template>

<script setup lang="ts">
import { onMounted, onUnmounted, ref, watch } from 'vue'
import { Events } from '@wailsio/runtime'
import { useProfilesStore } from './stores/profiles'
import { useSettingsStore } from './stores/settings'
import { useConnectionStore } from './stores/connection'
import { useSubscriptionsStore } from './stores/subscriptions'
import { backend, versionPending } from './api'
import { syncColoredTextClass, syncThemeClass } from './theme'
import { applyLocale } from './i18n'
import appIcon from './assets/app.png'
import SimpleShell from './components/SimpleShell.vue'
import CustomContextMenu from './components/CustomContextMenu.vue'
import ElevationPrompt from './components/ElevationPrompt.vue'
import ConfirmPrompt from './components/ConfirmPrompt.vue'
import TitleBar from './components/TitleBar.vue'

const profiles = useProfilesStore()
const settings = useSettingsStore()
const connection = useConnectionStore()
const version = ref(versionPending)
// Last startup/tray-level backend error (auto-connect etc.), if any.
const startupError = ref('')

async function reconcileSelection() {
  const runningId = connection.status.running ? connection.status.profileId : ''
  if (runningId) {
    // A live core is truth: adopt its profile when we disagree.
    if (settings.settings.activeProfileId !== runningId) {
      try {
        await settings.setActiveProfileId(runningId)
      } catch {
        /* offline/dev: keep memory state */
      }
    }
    return
  }
  const stored = settings.settings.activeProfileId
  if (!profiles.loaded) {
    // The list never loaded (transient IPC failure at startup): an empty
    // array says nothing about the stored id, and clearing it here threw
    // away the user's selection (and the auto-connect target) for good.
    return
  }
  if (stored && !profiles.profiles.some((p) => p.id === stored)) {
    // Dangling target (deleted selection / never-persisted failure):
    // clear so auto-connect cannot aim at a dead id.
    try {
      await settings.setActiveProfileId('')
    } catch {
      settings.settings.activeProfileId = ''
    }
    return
  }
  if (!stored && profiles.profiles.length > 0) {
    try {
      await settings.setActiveProfileId(profiles.profiles[0].id)
    } catch {
      /* offline/dev: keep memory state */
    }
  }
}

const subs = useSubscriptionsStore()

// A mode switch is just a prop flip on the same shell: same stores,
// same scroll, no refetch. Wholesale changes (backup import/reset)
// still reload via stores/sync.ts.

// Throne parity (sub_auto_update): re-fetch every subscription on a
// frontend-owned timer. Backend stays on-demand; the stores refresh
// in place so the shell shows the new profiles. Skips while offline
// or while a manual update runs.
let subTimer = 0

function armSubAutoUpdate() {
  window.clearInterval(subTimer)
  subTimer = 0
  const mins = Number(settings.settings.subAutoUpdateM ?? 0)
  if (!mins || mins <= 0) return
  const ms = Math.max(5, Math.min(24 * 60, mins)) * 60 * 1000
  subTimer = window.setInterval(async () => {
    if (!backend.available() || subs.busy) return
    try {
      await subs.updateAll()
      await profiles.load()
    } catch {
      /* message already stored on the subs store */
    }
  }, ms)
}

watch(
  () => settings.settings.subAutoUpdateM,
  () => armSubAutoUpdate(),
)

// Language lives in settings, so every entry point (Settings dropdown,
// restored backup, reset) goes through one watcher. applyLocale also
// starts the DOM observer that translates content Vue renders later.
// The layout flag rides along: Persian can keep the LTR shell and only
// translate the copy, or mirror everything when the user opts in.
function applyChosenLocale() {
  applyLocale(
    settings.settings.language,
    settings.settings.persianLeftToRight !== false,
  )
}
watch(
  [() => settings.settings.language, () => settings.settings.persianLeftToRight],
  applyChosenLocale,
)

// Colored-text readability option lives in settings, so the toggle, backup
// restore and reset all reach the <html> class through this one watcher.
watch(
  () => settings.settings.coloredText,
  (on) => syncColoredTextClass(on === true),
)

// Native events -> DOM CustomEvents for components, plus poller suspension
// (feature 46). Wails Events.On callbacks receive { name, data }.
let offBackendEvents: Array<() => void> = []
function bindBackendEvents() {
  if (!backend.available()) return
  const bind = (name: string, onData?: (data: any) => void) => {
    try {
      offBackendEvents.push(
        Events.On(name, (ev: any) => {
          const data = ev?.data ?? ev
          if (name === 'nekogo:window-state') {
            connection.setSuspended(!!data?.minimized)
          }
          onData?.(data)
          window.dispatchEvent(new CustomEvent(name, { detail: data }))
        }),
      )
    } catch {
      /* no Wails runtime (vite dev): nothing emits these */
    }
  }
  bind('nekogo:window-state')
  bind('nekogo:memory-trimmed')
  bind('nekogo:connect-stages')
  bind('nekogo:profiles-changed', () => {
    void profiles.load()
  })
}

onUnmounted(() => {
  window.clearInterval(subTimer)
  for (const off of offBackendEvents) off()
  offBackendEvents = []
  connection.release()
})

onMounted(async () => {
  await backend.init()
  bindBackendEvents()
  await settings.load()
  applyChosenLocale()
  syncThemeClass(settings.settings.theme)
  syncColoredTextClass(settings.settings.coloredText === true)
  await profiles.load()
  try {
    await subs.load()
  } catch { /* dev mode */
  }
  await connection.refresh()
  // BUG-012: reconcile the selection on load. A running core wins (its
  // profile is truth); otherwise a stored id with no matching profile
  // is dangling (failed connect / deleted selection) and must not
  // survive as the auto-connect target. All writes go through the
  // persisting action, never a bare mutation.
  await reconcileSelection()
  // Ref-counted poller: acquires on mount so live connection state stays
  // fresh while the app is loaded. Released on unmount (app teardown).
  connection.acquire()
  armSubAutoUpdate()
  try {
    startupError.value = await backend.lastError()
  } catch {
    startupError.value = ''
  }
  try {
    version.value = (await backend.appVersion()) || versionPending
  } catch {
    version.value = versionPending
  }
})
</script>
