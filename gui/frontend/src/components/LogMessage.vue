<!-- Renders one log line. Connect summaries (Aether and SNI spoofing)
     get colored fields (see logFormat.ts); every other message stays plain text. -->
<template>
  <span v-if="segments" class="lcon"><span v-for="(seg, i) in segments" :key="i" :class="seg.cls">{{ seg.text }}</span></span>
  <template v-else>{{ message }}</template>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { parseLogSegments } from '../logFormat'

const props = defineProps<{ message: string }>()
const segments = computed(() => parseLogSegments(props.message))
</script>
