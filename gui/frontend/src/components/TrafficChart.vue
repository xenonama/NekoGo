<!-- Real-time traffic chart (hand-rolled SVG, zero deps).
     Renders the connection store's shared 4Hz, 60-second history so the
     graph survives tab switches and stays in step with the Home card. -->
<template>
  <div class="nb-card nb-traffic-chart">
    <div class="nb-chart-head">
      <span class="muted">Traffic — last 60s</span>
      <span class="nb-chart-legend">
        <span class="nb-dot down" />↓ {{ formatRate(lastDown) }}
        <span class="nb-dot up" />↑ {{ formatRate(lastUp) }}
      </span>
    </div>
    <svg viewBox="0 0 300 64" preserveAspectRatio="none" class="nb-chart-svg" aria-label="Traffic chart">
      <polyline :points="downPoints" class="nb-line down" />
      <polyline :points="upPoints" class="nb-line up" />
    </svg>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted } from 'vue'
import { useConnectionStore } from '../stores/connection'
import { formatRate } from '../data/servers'

const connection = useConnectionStore()
// 4 samples/s * 60s.
const MAX_SAMPLES = 240

function toPoints(series: number[]): string {
  if (series.length === 0) return ''
  const max = Math.max(1, ...series)
  const n = series.length
  const step = 300 / (MAX_SAMPLES - 1)
  return series
    .map((v, i) => {
      // Right-aligned across a fixed 60-second window.
      const x = 300 - (n - 1 - i) * step
      const y = 62 - (v / max) * 60
      return `${x.toFixed(1)},${y.toFixed(1)}`
    })
    .join(' ')
}

const downPoints = computed(() => toPoints(connection.downSamples))
const upPoints = computed(() => toPoints(connection.upSamples))
const lastDown = computed(() => connection.downRate)
const lastUp = computed(() => connection.upRate)

// Keep the shared traffic sampler alive while the chart is mounted.
onMounted(() => connection.acquire())
onUnmounted(() => connection.release())
</script>
