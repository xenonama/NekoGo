<!-- Country flag: circular SVG flags (bundled offline from circle-flags) for
     every ISO country. Iran's bundled flag (ir.svg) is the Lion and Sun
     (Shir o Khorshid) flag instead of the current emblem, so IR is
     temporarily disabled and renders the neutral globe until a suitable
     flag image is chosen. -->
<template>
  <span
    class="nb-flag"
    role="img"
    :aria-label="label"
    :title="label"
  >
    <img v-if="url" class="nb-flag-img" :src="url" alt="" aria-hidden="true" />
    <svg v-else class="nb-flag-svg nb-flag-globe" viewBox="0 0 32 32" aria-hidden="true">
      <circle cx="16" cy="16" r="11" fill="none" stroke="currentColor" stroke-width="1.8" />
      <ellipse cx="16" cy="16" rx="5" ry="11" fill="none" stroke="currentColor" stroke-width="1.5" />
      <path d="M5.5 12.5h21M5.5 19.5h21" stroke="currentColor" stroke-width="1.5" />
    </svg>
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'

const props = defineProps<{ code?: string }>()

// Every SVG flag is bundled with the app (no network needed). Vite keeps
// the URL map eager so the component renders synchronously on first paint.
const flagUrls = import.meta.glob('../assets/flags/*.svg', {
  eager: true,
  query: '?url',
  import: 'default',
}) as Record<string, string>

const code = computed(() => String(props.code ?? '').trim().toUpperCase())
const url = computed(() => {
  if (!/^[A-Z]{2}$/.test(code.value)) return ''
  // Temporary: no suitable Iran flag image yet; fall back to the globe.
  if (code.value === 'IR') return ''
  return flagUrls[`../assets/flags/${code.value.toLowerCase()}.svg`] ?? ''
})
const label = computed(() => (code.value ? `Flag: ${code.value}` : 'Unknown country'))
</script>

<style scoped>
.nb-flag {
  width: 32px;
  height: 32px;
  flex: 0 0 32px;
  border-radius: 50%;
  overflow: hidden;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  vertical-align: middle;
  line-height: 1;
  background: var(--flag-bg, #2a2d34);
  color: #b7bcc6;
}
.nb-flag-img,
.nb-flag-svg {
  display: block;
  width: 100%;
  height: 100%;
  border-radius: 50%;
  object-fit: cover;
}
.nb-flag-globe {
  width: 68%;
  height: 68%;
}
</style>
