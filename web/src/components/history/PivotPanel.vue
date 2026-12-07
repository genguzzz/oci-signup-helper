<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { NSelect } from 'naive-ui'
import { DIM_LABELS, OUTCOME_META } from '@/composables/useHistoryLabels'
import { OUTCOMES, type HistoryDim, type PivotRow } from '@/utils/history'
import { formatDuration } from '@/utils/format'

/** 透视表：选一个维度，逐行看次数、结果构成、成功率与成功耗时中位数；点行即筛选 */
const props = defineProps<{
  rows: PivotRow[]
  dim: HistoryDim
  dims: HistoryDim[]
  selected: string[]
  labelFor: (key: string) => string
}>()

const emit = defineEmits<{
  (e: 'update:dim', dim: HistoryDim): void
  (e: 'toggle', key: string): void
}>()

const COLLAPSED_ROWS = 8
const expanded = ref(false)

watch(
  () => props.dim,
  () => {
    expanded.value = false
  },
)

const dimOptions = computed(() => props.dims.map((d) => ({ label: DIM_LABELS[d], value: d })))
const visibleRows = computed(() => (expanded.value ? props.rows : props.rows.slice(0, COLLAPSED_ROWS)))
const maxTotal = computed(() => Math.max(1, ...props.rows.map((r) => r.total)))

function rateText(rate: number | null): string {
  return rate === null ? '—' : `${Math.round(rate * 100)}%`
}

function rateClass(rate: number | null): string {
  if (rate === null) return ''
  if (rate >= 0.6) return 'rate--good'
  if (rate < 0.3) return 'rate--bad'
  return ''
}
</script>

<template>
  <section class="pivot">
    <header class="pivot__head">
      <h3 class="section-title">透视</h3>
      <NSelect
        :value="dim"
        :options="dimOptions"
        size="small"
        class="pivot__dim"
        :consistent-menu-width="false"
        @update:value="(v: HistoryDim) => emit('update:dim', v)"
      />
    </header>

    <div v-if="!rows.length" class="pivot__empty">没有符合条件的运行</div>

    <div v-else class="pivot__table" role="table">
      <div class="pivot__row pivot__row--head" role="row">
        <span role="columnheader">{{ DIM_LABELS[dim] }}</span>
        <span role="columnheader" class="num">次数</span>
        <span role="columnheader" class="num">成功率</span>
        <span role="columnheader" class="num">中位耗时</span>
      </div>
      <TransitionGroup name="list" tag="div" class="pivot__body">
        <button
          v-for="row in visibleRows"
          :key="row.key"
          type="button"
          role="row"
          class="pivot__row"
          :class="{ 'pivot__row--on': selected.includes(row.key) }"
          :title="`点击${selected.includes(row.key) ? '取消' : ''}筛选：${labelFor(row.key)}`"
          @click="emit('toggle', row.key)"
        >
          <span class="pivot__label" role="cell">
            <span class="pivot__name">{{ labelFor(row.key) }}</span>
            <span class="mix" :style="{ width: `${(row.total / maxTotal) * 100}%` }" aria-hidden="true">
              <span
                v-for="o in OUTCOMES"
                v-show="row.counts[o]"
                :key="o"
                class="mix__seg"
                :style="{ flexGrow: row.counts[o], background: OUTCOME_META[o].color }"
              />
            </span>
          </span>
          <span class="num mono" role="cell">{{ row.total }}</span>
          <span class="num mono" :class="rateClass(row.successRate)" role="cell">{{ rateText(row.successRate) }}</span>
          <span class="num mono muted" role="cell">{{ formatDuration(row.medianMs) }}</span>
        </button>
      </TransitionGroup>
      <button v-if="rows.length > COLLAPSED_ROWS" type="button" class="pivot__more" @click="expanded = !expanded">
        {{ expanded ? '收起' : `展开全部 ${rows.length} 项` }}
      </button>
    </div>
  </section>
</template>

<style scoped>
.pivot__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sh-space-2);
  margin-bottom: var(--sh-space-2);
}

.pivot__dim {
  width: 128px;
}

.pivot__empty {
  padding: var(--sh-space-6) 0;
  text-align: center;
  font-size: 12px;
  color: var(--sh-text-muted);
}

.pivot__body {
  position: relative;
}

.pivot__row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 44px 52px 64px;
  align-items: center;
  gap: var(--sh-space-2);
  width: 100%;
  padding: 7px 8px;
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

.pivot__row:hover {
  background: var(--sh-surface-hover);
}

.pivot__row--on,
.pivot__row--on:hover {
  background: var(--sh-accent-soft);
  box-shadow: inset 2px 0 0 var(--sh-accent);
}

.pivot__row--head {
  cursor: default;
  padding-top: 0;
  padding-bottom: 4px;
  font-size: 11px;
  color: var(--sh-text-muted);
}

.pivot__row--head:hover {
  background: transparent;
}

.pivot__label {
  display: flex;
  flex-direction: column;
  gap: 5px;
  min-width: 0;
}

.pivot__name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.mix {
  display: flex;
  gap: 2px;
  height: 4px;
  min-width: 6px;
  transition: width var(--sh-dur-slow) var(--sh-ease);
}

.mix__seg {
  flex-basis: 0;
  border-radius: 2px;
  min-width: 2px;
}

.num {
  text-align: right;
  font-variant-numeric: tabular-nums;
}

.muted {
  color: var(--sh-text-muted);
}

.rate--good {
  color: var(--sh-ok);
}

.rate--bad {
  color: var(--sh-bad);
}

.pivot__more {
  display: block;
  width: 100%;
  margin-top: var(--sh-space-1);
  padding: 6px;
  font: inherit;
  font-size: 12px;
  color: var(--sh-text-muted);
  background: transparent;
  border: 1px dashed var(--sh-border);
  border-radius: var(--sh-radius-sm);
  cursor: pointer;
  transition: color var(--sh-dur-fast) var(--sh-ease), border-color var(--sh-dur-fast) var(--sh-ease);
}

.pivot__more:hover {
  color: var(--sh-text);
  border-color: var(--sh-border-strong);
}
</style>
