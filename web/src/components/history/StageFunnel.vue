<script setup lang="ts">
import { computed } from 'vue'
import { OUTCOME_META } from '@/composables/useHistoryLabels'
import type { StageFunnelRow } from '@/utils/history'
import { formatDuration } from '@/utils/format'

/**
 * 阶段漏斗：每段条长 = 到达该阶段的运行数，
 * 绿色为通过、红色为在此失败、灰色为在此停止、蓝色为仍在此阶段。点击阶段按「终止阶段」筛选。
 */
const props = defineProps<{
  rows: StageFunnelRow[]
  selected: string[]
  labelFor: (stage: string) => string
}>()

const emit = defineEmits<{
  (e: 'toggle', stage: string): void
}>()

const maxReached = computed(() => Math.max(1, ...props.rows.map((r) => r.reached)))

function parts(row: StageFunnelRow) {
  const pending = Math.max(0, row.reached - row.passed - row.failedHere - row.stoppedHere)
  return [
    { key: 'passed', value: row.passed, color: OUTCOME_META.completed.color },
    { key: 'failed', value: row.failedHere, color: OUTCOME_META.failed.color },
    { key: 'stopped', value: row.stoppedHere, color: OUTCOME_META.stopped.color },
    { key: 'pending', value: pending, color: OUTCOME_META.active.color },
  ].filter((p) => p.value > 0)
}

function passRate(row: StageFunnelRow): string {
  return row.reached ? `${Math.round((row.passed / row.reached) * 100)}%` : '—'
}

function tooltip(row: StageFunnelRow): string {
  return `${props.labelFor(row.stage)}：到达 ${row.reached} · 通过 ${row.passed} · 失败 ${row.failedHere} · 停止 ${row.stoppedHere}`
}
</script>

<template>
  <section class="funnel">
    <header class="funnel__head">
      <h3 class="section-title">阶段漏斗 <small>通过率 · 阶段耗时中位</small></h3>
    </header>
    <div class="funnel__rows">
      <button
        v-for="(row, i) in rows"
        :key="row.stage"
        type="button"
        class="funnel__row"
        :class="{ 'funnel__row--on': selected.includes(row.stage) }"
        :title="tooltip(row)"
        @click="emit('toggle', row.stage)"
      >
        <span class="funnel__idx mono">{{ i + 1 }}</span>
        <span class="funnel__main">
          <span class="funnel__label">
            <span>{{ labelFor(row.stage) }}</span>
            <span v-if="row.failedHere" class="funnel__fail mono">✕ {{ row.failedHere }}</span>
          </span>
          <span class="funnel__track">
            <span class="funnel__bar" :style="{ width: `${(row.reached / maxReached) * 100}%` }">
              <span
                v-for="p in parts(row)"
                :key="p.key"
                class="funnel__seg"
                :style="{ flexGrow: p.value, background: p.color }"
              />
            </span>
          </span>
        </span>
        <span class="funnel__num mono">{{ passRate(row) }}</span>
        <span class="funnel__num funnel__num--muted mono">{{ formatDuration(row.medianMs) }}</span>
      </button>
    </div>
  </section>
</template>

<style scoped>
.funnel__head {
  margin-bottom: var(--sh-space-2);
}

.funnel__rows {
  display: flex;
  flex-direction: column;
}

.funnel__row {
  display: grid;
  grid-template-columns: 18px minmax(0, 1fr) 40px 58px;
  align-items: center;
  gap: var(--sh-space-2);
  padding: 6px 8px;
  font: inherit;
  font-size: 12.5px;
  color: var(--sh-text);
  text-align: left;
  background: transparent;
  border: 0;
  border-radius: var(--sh-radius-sm);
  cursor: pointer;
  transition: background-color var(--sh-dur-fast) var(--sh-ease);
}

.funnel__row:hover {
  background: var(--sh-surface-hover);
}

.funnel__row--on,
.funnel__row--on:hover {
  background: var(--sh-accent-soft);
  box-shadow: inset 2px 0 0 var(--sh-accent);
}

.funnel__idx {
  font-size: 11px;
  color: var(--sh-text-subtle);
  text-align: center;
}

.funnel__main {
  display: flex;
  flex-direction: column;
  gap: 5px;
  min-width: 0;
}

.funnel__label {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: var(--sh-space-2);
}

.funnel__fail {
  font-size: 11px;
  color: var(--sh-bad);
}

.funnel__track {
  display: block;
  height: 6px;
  border-radius: 3px;
  background: var(--sh-surface-subtle);
}

.funnel__bar {
  display: flex;
  gap: 2px;
  height: 100%;
  min-width: 4px;
  transition: width var(--sh-dur-slow) var(--sh-ease);
}

.funnel__seg {
  flex-basis: 0;
  min-width: 2px;
  border-radius: 2px;
}

.funnel__num {
  text-align: right;
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.funnel__num--muted {
  color: var(--sh-text-muted);
}
</style>
