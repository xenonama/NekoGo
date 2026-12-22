<!-- Modal endpoint picker backed by the shared Cloudflare TLS scanner.
     Used by the WireGuard generator ("Scan ▾"), SNI Spoofing and the
     WireGuard profile fields so every surface picks from the same
     ranked, persisted list. -->
<template>
  <div v-if="show" class="nb-modal-overlay cfp-overlay" @click.self="emit('close')">
    <div class="nb-modal cfp-modal" role="dialog" aria-modal="true" aria-label="Cloudflare endpoint scanner">
      <div class="nb-modal-head">
        <span class="nb-section-title">Pick a Cloudflare endpoint</span>
        <button class="nb-icon-btn" title="Close" @click="emit('close')"><Icon name="x" :size="18" /></button>
      </div>
      <div class="cfp-body">
        <CloudflareScanner pickable :initial-sni="initialSni" @pick="onPick" />
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import Icon from './Icon.vue'
import CloudflareScanner from './CloudflareScanner.vue'
import type { CloudflareScanResult } from '../types'

withDefaults(
  defineProps<{
    show: boolean
    initialSni?: string
  }>(),
  { initialSni: '' },
)
const emit = defineEmits<{
  (e: 'close'): void
  (e: 'pick', r: CloudflareScanResult): void
}>()

function onPick(r: CloudflareScanResult) {
  emit('pick', r)
  emit('close')
}
</script>

<style scoped>
.cfp-overlay { z-index: 60; }
.cfp-modal { width: min(920px, 94vw); max-height: 88vh; display: flex; flex-direction: column; }
.cfp-body { overflow: auto; padding: 4px 2px 8px; }
</style>
