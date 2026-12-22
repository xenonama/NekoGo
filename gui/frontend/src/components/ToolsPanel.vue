<!-- Settings -> Tools: the shared network/system toolbox, available in
     both Simple and Advanced modes. Console is a pure log viewer now;
     its old Network tools and System tools moved here, joined by the
     WireGuard key generator and the shared Cloudflare TLS scanner. -->
<template>
  <div class="net-stack tools-panel">
    <WireGuardGenerator @navigate="(v) => emit('navigate', v)" />

    <div class="tool-section" id="tool-cf-scanner">
      <CloudflareScanner />
    </div>

    <h4 class="nb-adv-div">Network tools</h4>
    <template v-if="connection.status.running">
      <NetworkTools />
    </template>
    <p v-else class="nb-adv-note">Connect a profile to run IP, speed and URL tests.</p>

    <h4 class="nb-adv-div">System tools</h4>
    <SystemTools />
  </div>
</template>

<script setup lang="ts">
import { useConnectionStore } from '../stores/connection'
import WireGuardGenerator from './WireGuardGenerator.vue'
import CloudflareScanner from './CloudflareScanner.vue'
import NetworkTools from './adv/NetworkTools.vue'
import SystemTools from './adv/SystemTools.vue'

const emit = defineEmits<{
  (e: 'navigate', view: 'proxies'): void
}>()

const connection = useConnectionStore()
</script>
