<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { OUTCOME_META } from '@/composables/useHistoryLabels'
import { OUTCOMES, type Outcome, type OutcomeCounts, type TimeBucket } from '@/utils/history'

/**
 * 按日（或周）堆叠的运行结果柱状图。
 * 悬停显示明细；点击柱子按该时间段筛选；点击图例切换结果筛选。
 */
const props = defineProps<{
  buckets: TimeBucket[]
  granularity: 'day' | 'week'
  totals: OutcomeCounts
  activeOutcomes: string[]
  selectedKey?: string
}>()

const emit = defineEmits<{
  (e: 'select-bucket', bucket: TimeBucket): void
  (e: 'toggle-outcome', outcome: Outcome): void
}>()

const PLOT_HEIGHT = 168
const PAD_TOP = 10
const PAD_BOTTOM = 24
const PAD_LEFT = 34
const PAD_RIGHT = 8
const MAX_BAR = 24
const SEGMENT_GAP = 2
const RADIUS = 4
// 自下而上的堆叠顺序：成功贴着基线
const STACK_ORDER: Outcome[] = ['completed', 'failed', 'stopped', 'active']

const root = ref<HTMLElement | null>(null)
const width = ref(800)
const hoverIndex = ref<number | null>(null)
let observer: ResizeObserver | null = null

onMounted(() => {
  if (!root.value) return
  observer = new ResizeObserver((entries) => {
    width.value = Math.max(320, Math.floor(entries[0].contentRect.width))
  })
  observer.observe(root.value)
})

onBeforeUnmount(() => observer?.disconnect())

const svgHeight = PLOT_HEIGHT + PAD_TOP + PAD_BOTTOM
const plotWidth = computed(() => width.value - PAD_LEFT - PAD_RIGHT)
const band = computed(() => (props.buckets.length ? plotWidth.value / props.buckets.length : plotWidth.value))
const barWidth = computed(() => Math.max(3, Math.min(MAX_BAR, band.value * 0.62)))

/** 取整到 1/2/5×10^n 的刻度上限 */
const yTicks = computed<number[]>(() => {
  const max = Math.max(1, ...props.buckets.map((b) => b.total))
  const rough = max / 4
  const pow = 10 ** Math.floor(Math.log10(rough))
  const step = [1, 2, 5, 10].map((m) => m * pow).find((s) => s >= rough) || pow
  const niceStep = Math.max(1, Math.ceil(step))
  const top = Math.ceil(max / niceStep) * niceStep
  const ticks: number[] = []
  for (let v = 0; v <= top; v += niceStep) ticks.push(v)
  return ticks
})

const yMax = computed(() => yTicks.value[yTicks.value.length - 1] || 1)

function yOf(value: number): number {
  return PAD_TOP + PLOT_HEIGHT - (value / yMax.value) * PLOT_HEIGHT
}

function roundedTop(x: number, y: number, w: number, h: number): string {
  const r = Math.min(RADIUS, h, w / 2)
  return `M${x},${y + h}V${y + r}Q${x},${y} ${x + r},${y}H${x + w - r}Q${x + w},${y} ${x + w},${y + r}V${y + h}Z`
}

interface Segment {
  outcome: Outcome
  d: string
}

const columns = computed(() =>
  props.buckets.map((bucket, i) => {
    const cx = PAD_LEFT + band.value * i + band.value / 2
    const x = cx - barWidth.value / 2
    const present = STACK_ORDER.filter((o) => bucket.counts[o] > 0)
    const segments: Segment[] = []
    let base = yOf(0)
    present.forEach((outcome, idx) => {
      const h = (bucket.counts[outcome] / yMax.value) * PLOT_HEIGHT
      const isTop = idx === present.length - 1
      // 段与段之间留 2px 表面色缝隙，顶段圆角、底部贴基线为直角
      const drawH = Math.max(1, h - (idx > 0 ? SEGMENT_GAP : 0))
      const y = base - h
      const d = isTop
        ? roundedTop(x, y, barWidth.value, drawH)
        : `M${x},${y}H${x + barWidth.value}V${y + drawH}H${x}Z`
      segments.push({ outcome, d })
      base = y
    })
    return { bucket, cx, segments }
  }),
)

/** 横轴标签抽稀：大约每 70px 一个 */
const xLabelEvery = computed(() => Math.max(1, Math.ceil(70 / band.value)))

function xLabel(bucket: TimeBucket): string {
  const d = new Date(bucket.start)
  return `${d.getMonth() + 1}/${d.getDate()}`
}

function bucketTitle(bucket: TimeBucket): string {
  const d = new Date(bucket.start)
  const base = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
  if (props.granularity === 'day') return `${base} ${['周日', '周一', '周二', '周三', '周四', '周五', '周六'][d.getDay()]}`
  return `${base} 起一周`
}

const hovered = computed(() => (hoverIndex.value === null ? null : columns.value[hoverIndex.value] || null))

const TIP_WIDTH = 164
const TIP_OFFSET = 14

/** 提示框放在柱子旁边而不是压在柱子上；靠右时翻到左侧 */
const tooltipStyle = computed(() => {
  if (!hovered.value) return {}
  const right = hovered.value.cx + band.value / 2 + TIP_OFFSET
  const left = right + TIP_WIDTH > width.value ? hovered.value.cx - band.value / 2 - TIP_OFFSET - TIP_WIDTH : right
  return { left: `${Math.max(0, left)}px` }
})

function isDimmed(key: string): boolean {
  return Boolean(props.selectedKey) && props.selectedKey !== key
}

function outcomeOff(outcome: Outcome): boolean {
  return props.activeOutcomes.length > 0 && !props.activeOutcomes.includes(outcome)
}
</script>

<template>
  <div class="timeline">
    <div class="timeline__head">
      <h3 class="section-title">
        运行趋势 <small>{{ granularity === 'day' ? '按日' : '按周' }} · 点击柱子筛选当天</small>
      </h3>
      <div class="legend" role="group" aria-label="按结果筛选">
        <button
          v-for="o in OUTCOMES"
          :key="o"
          type="button"
          class="legend__item"
          :class="{ 'legend__item--off': outcomeOff(o), 'legend__item--on': activeOutcomes.includes(o) }"
          @click="emit('toggle-outcome', o)"
        >
          <span class="legend__swatch" :style="{ background: OUTCOME_META[o].color }" />
          {{ OUTCOME_META[o].label }}
          <span class="legend__count mono">{{ totals[o] }}</span>
        </button>
      </div>
    </div>

    <div ref="root" class="timeline__plot" @mouseleave="hoverIndex = null">
      <svg :width="width" :height="svgHeight" role="img" aria-label="运行结果趋势图">
        <g class="grid">
          <g v-for="t in yTicks" :key="t">
            <line :x1="PAD_LEFT" :x2="width - PAD_RIGHT" :y1="yOf(t)" :y2="yOf(t)" :class="t === 0 ? 'axis' : 'gridline'" />
            <text :x="PAD_LEFT - 8" :y="yOf(t)" class="tick tick--y" dominant-baseline="middle" text-anchor="end">
              {{ t }}
            </text>
          </g>
        </g>
        <g
          v-for="(col, i) in columns"
          :key="col.bucket.key"
          class="col"
          :class="{ 'col--dim': isDimmed(col.bucket.key), 'col--hover': hoverIndex === i }"
          @mouseenter="hoverIndex = i"
          @click="col.bucket.total && emit('select-bucket', col.bucket)"
        >
          <rect
            class="col__hit"
            :x="col.cx - band / 2"
            :y="PAD_TOP"
            :width="band"
            :height="PLOT_HEIGHT"
            :style="{ cursor: col.bucket.total ? 'pointer' : 'default' }"
          />
          <path v-for="seg in col.segments" :key="seg.outcome" :d="seg.d" :fill="OUTCOME_META[seg.outcome].color" />
          <text
            v-if="i % xLabelEvery === 0"
            :x="col.cx"
            :y="PAD_TOP + PLOT_HEIGHT + 16"
            class="tick"
            text-anchor="middle"
          >
            {{ xLabel(col.bucket) }}
          </text>
        </g>
      </svg>

      <Transition name="tip">
        <div v-if="hovered" class="tip" :style="tooltipStyle">
          <div class="tip__title">{{ bucketTitle(hovered.bucket) }}</div>
          <div v-for="o in OUTCOMES" :key="o" class="tip__row" :class="{ 'tip__row--zero': !hovered.bucket.counts[o] }">
            <span class="legend__swatch" :style="{ background: OUTCOME_META[o].color }" />
            <span>{{ OUTCOME_META[o].label }}</span>
            <span class="mono tip__val">{{ hovered.bucket.counts[o] }}</span>
          </div>
          <div class="tip__total">
            <span>合计</span><span class="mono">{{ hovered.bucket.total }}</span>
          </div>
        </div>
      </Transition>
    </div>
  </div>
</template>

<style scoped>
.timeline__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: var(--sh-space-2) var(--sh-space-4);
  margin-bottom: var(--sh-space-2);
}

.legend {
  display: flex;
  flex-wrap: wrap;
  gap: var(--sh-space-1);
}

.legend__item {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 26px;
  padding: 0 10px;
  font: inherit;
  font-size: 12px;
  color: var(--sh-text-muted);
  background: transparent;
  border: 1px solid transparent;
  border-radius: 999px;
  cursor: pointer;
  transition: background-color var(--sh-dur-fast) var(--sh-ease), opacity var(--sh-dur) var(--sh-ease),
    border-color var(--sh-dur-fast) var(--sh-ease);
}

.legend__item:hover {
  background: var(--sh-surface-hover);
  color: var(--sh-text);
}

.legend__item--on {
  border-color: var(--sh-border-strong);
  color: var(--sh-text);
}

.legend__item--off {
  opacity: 0.45;
}

.legend__swatch {
  width: 8px;
  height: 8px;
  border-radius: 2px;
  flex-shrink: 0;
}

.legend__count {
  color: var(--sh-text);
  font-size: 11.5px;
}

.timeline__plot {
  position: relative;
  width: 100%;
}

svg {
  display: block;
  overflow: visible;
}

.gridline {
  stroke: var(--sh-chart-grid);
  stroke-width: 1;
  shape-rendering: crispEdges;
}

.axis {
  stroke: var(--sh-chart-axis);
  stroke-width: 1;
  shape-rendering: crispEdges;
}

.tick {
  fill: var(--sh-text-muted);
  font-size: 10.5px;
  font-variant-numeric: tabular-nums;
}

.col path {
  transition: opacity var(--sh-dur) var(--sh-ease);
}

.col__hit {
  fill: transparent;
}

.col--hover .col__hit {
  fill: var(--sh-surface-hover);
}

.col--dim path {
  opacity: 0.28;
}

.tip {
  position: absolute;
  top: 0;
  width: 164px;
  padding: 10px 12px;
  pointer-events: none;
  background: var(--sh-surface-raised);
  border: 1px solid var(--sh-border);
  border-radius: var(--sh-radius);
  box-shadow: var(--sh-shadow-2);
  font-size: 12px;
  z-index: 3;
}

.tip__title {
  font-weight: 600;
  margin-bottom: 6px;
}

.tip__row,
.tip__total {
  display: flex;
  align-items: center;
  gap: 6px;
  line-height: 20px;
  color: var(--sh-text-muted);
}

.tip__row--zero {
  opacity: 0.5;
}

.tip__val,
.tip__total .mono {
  margin-left: auto;
  color: var(--sh-text);
}

.tip__total {
  margin-top: 4px;
  padding-top: 4px;
  border-top: 1px solid var(--sh-border-subtle);
  color: var(--sh-text);
}

.tip-enter-active,
.tip-leave-active {
  transition: opacity var(--sh-dur-fast) var(--sh-ease);
}

.tip-enter-from,
.tip-leave-to {
  opacity: 0;
}
</style>
