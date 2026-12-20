// Feature 47: reusable windowed rendering for long lists. Full data stays
// in memory (the store/computed array is untouched); only the rows inside
// the viewport (plus a small overscan) become DOM nodes. Lists at or below
// `threshold` render everything, so small lists keep their natural height
// and transitions.
import { computed, onUnmounted, ref, type Ref } from 'vue'

export interface VirtualRowsOptions {
  /** Fixed rendered height of one row, including its gap (px). */
  rowHeight: number
  /** Extra rows rendered above and below the viewport. */
  overscan?: number
  /** Lists longer than this switch to windowed rendering. */
  threshold?: number
}

export function useVirtualRows<T>(source: Ref<T[]>, opts: VirtualRowsOptions) {
  const rowHeight = Math.max(1, opts.rowHeight)
  const overscan = opts.overscan ?? 8
  const threshold = opts.threshold ?? 150

  const viewport = ref<HTMLElement | null>(null)
  const scrollTop = ref(0)
  const viewportHeight = ref(600)
  let ro: ResizeObserver | null = null

  function measure() {
    const el = viewport.value
    if (!el) return
    viewportHeight.value = el.clientHeight || 600
    scrollTop.value = el.scrollTop
  }

  function onScroll() {
    const el = viewport.value
    if (el) scrollTop.value = el.scrollTop
  }

  /** Template ref callback: `<div :ref="attach">`. */
  function attach(el: unknown) {
    ro?.disconnect()
    ro = null
    const node = (el as HTMLElement | null) ?? null
    viewport.value = node
    if (!node) return
    if (typeof ResizeObserver !== 'undefined') {
      ro = new ResizeObserver(() => measure())
      ro.observe(node)
    }
    measure()
  }

  onUnmounted(() => {
    ro?.disconnect()
    ro = null
  })

  const total = computed(() => source.value.length)
  const virtualized = computed(() => total.value > threshold)

  const start = computed(() => {
    if (!virtualized.value) return 0
    return Math.max(0, Math.floor(scrollTop.value / rowHeight) - overscan)
  })
  const end = computed(() => {
    if (!virtualized.value) return total.value
    return Math.min(
      total.value,
      Math.ceil((scrollTop.value + viewportHeight.value) / rowHeight) + overscan,
    )
  })
  const rows = computed(() => source.value.slice(start.value, end.value))
  const padTop = computed(() => start.value * rowHeight)
  const padBottom = computed(() => Math.max(0, (total.value - end.value) * rowHeight))

  /** Scroll the viewport so row `index` is visible (keyboard navigation). */
  function scrollToIndex(index: number, align: 'start' | 'center' | 'end' = 'center') {
    const el = viewport.value
    if (!el || !virtualized.value) return
    const top = index * rowHeight
    if (align === 'start') {
      el.scrollTop = top
    } else if (align === 'end') {
      el.scrollTop = top - el.clientHeight + rowHeight
    } else {
      el.scrollTop = Math.max(0, top - el.clientHeight / 2 + rowHeight / 2)
    }
    onScroll()
  }

  return {
    viewport,
    attach,
    onScroll,
    virtualized,
    total,
    rows,
    start,
    end,
    padTop,
    padBottom,
    scrollToIndex,
  }
}
