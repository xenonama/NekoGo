<!-- Share QR modal: shows a scannable QR code in front of the
     generated share link, with a copy action for the same link. The
     link always comes from backend.buildShareLink so the QR and the
     copied text are the exact same string. -->
<template>
  <Teleport to="body">
    <div
      v-if="show"
      class="nb-modal-overlay"
      @click.self="$emit('close')"
      @keydown.esc.prevent="$emit('close')"
    >
      <div class="nb-modal nb-qr-modal" role="dialog" aria-modal="true" aria-label="Share config">
        <div class="nb-modal-head">
          <span class="nb-section-title">Share config</span>
          <button class="nb-icon-btn" title="Close" @click="$emit('close')">
            <Icon name="x" :size="18" />
          </button>
        </div>
        <p v-if="name" class="nb-qr-name">{{ name }}</p>
        <p class="muted nb-modal-hint">Scan this QR code or copy the link to share this config.</p>
        <div v-if="svg" class="nb-qr-frame" data-no-i18n v-html="svg"></div>
        <code v-if="link" class="nb-qr-link" data-no-i18n>{{ link }}</code>
        <div v-else class="nb-conn-err">No share link available for this config.</div>
        <div class="nb-modal-foot nb-qr-foot">
          <button class="nb-act nb-act--primary" :disabled="!link" @click="copyLink">
            <Icon name="copy" :size="14" />{{ copied ? 'Copied!' : 'Copy link' }}
          </button>
          <button class="nb-act" @click="$emit('close')">Close</button>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import qrcode from 'qrcode-generator'
import Icon from './Icon.vue'
import { copyText } from '../clipboard'

const props = withDefaults(defineProps<{ show: boolean; link: string; name?: string }>(), {
  name: '',
})
const emit = defineEmits<{ (e: 'close'): void }>()

const copied = ref(false)
let copiedTimer = 0

// The library returns a complete white-backed SVG tag. Data is encoded
// into the modules, never interpolated as markup, so v-html only ever
// carries the library's own rect/path output.
const svg = computed(() => {
  const value = String(props.link ?? '')
  if (!value) return ''
  try {
    const qr = qrcode(0, 'M')
    qr.addData(value, 'Byte')
    qr.make()
    return qr.createSvgTag({ cellSize: 6, margin: 4, scalable: true })
  } catch {
    // A link too long for any QR version has no scannable code; the
    // link itself stays visible and copyable.
    return ''
  }
})

async function copyLink() {
  if (!props.link) return
  if (!(await copyText(props.link))) return
  copied.value = true
  window.clearTimeout(copiedTimer)
  copiedTimer = window.setTimeout(() => { copied.value = false }, 1500)
}

function onEsc(e: KeyboardEvent) {
  if (e.key === 'Escape' && props.show) emit('close')
}

watch(
  () => props.show,
  (open) => {
    if (open) {
      copied.value = false
      window.addEventListener('keydown', onEsc)
    } else {
      window.removeEventListener('keydown', onEsc)
    }
  },
  { immediate: true },
)

onUnmounted(() => {
  window.removeEventListener('keydown', onEsc)
  window.clearTimeout(copiedTimer)
})
</script>

<style scoped>
.nb-qr-modal { width: 420px; max-width: 100%; }
.nb-qr-name {
  margin: 0 0 4px;
  font-weight: 700;
  font-size: var(--fs-lg);
  overflow-wrap: anywhere;
}
.nb-qr-frame {
  width: 220px;
  max-width: 100%;
  margin: 6px auto 14px;
  padding: 8px;
  background: #fff;
  border: 1px solid var(--border);
  border-radius: 12px;
  line-height: 0;
}
.nb-qr-frame :deep(svg) {
  display: block;
  width: 100%;
  height: auto;
}
.nb-qr-link {
  display: block;
  padding: 8px 10px;
  border: 1px solid var(--border);
  border-radius: 10px;
  background: var(--input);
  font-family: var(--font-mono);
  font-size: var(--fs-sm);
  line-height: 1.45;
  word-break: break-all;
  user-select: all;
  max-height: 96px;
  overflow: auto;
  direction: ltr;
  text-align: left;
}
.nb-qr-foot { align-items: center; }
</style>
