<script setup lang="ts">
import { computed, h, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter, type LocationQuery, type LocationQueryRaw } from 'vue-router'
import {
  NButton,
  NDataTable,
  NDatePicker,
  NEmpty,
  NIcon,
  NInput,
  NPagination,
  NPopover,
  NSelect,
  NSkeleton,
  NTag,
  NTooltip,
  useMessage,
  type DataTableColumns,
} from 'naive-ui'
import {
  CloseOutline,
  DownloadOutline,
  FilterOutline,
  RefreshOutline,
  SearchOutline,
  TrendingDownOutline,
  TrendingUpOutline,
} from '@vicons/ionicons5'
import { runsApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import { DIM_LABELS, useHistoryLabels } from '@/composables/useHistoryLabels'
import type { RunSummary } from '@/types/api'
import { formatDuration, formatRelativeTime, taskStatusMeta } from '@/utils/format'
import {
  DONE_KEY,
  computeKpis,
  dimKeys,
  filterRuns,
  lastDaysRange,
  pivotRuns,
  previousRange,
  runEndStage,
  runOutcome,
  stageFunnel,
  startOfLocalDay,
  timeBuckets,
  toggleDimValue,
  type HistoryDim,
  type HistoryFilter,
  type HistoryRange,
  type Outcome,
  type TimeBucket,
} from '@/utils/history'
import OutcomeTimeline from '@/components/history/OutcomeTimeline.vue'
import PivotPanel from '@/components/history/PivotPanel.vue'
import StageFunnel from '@/components/history/StageFunnel.vue'
import HistoryRunDrawer from '@/components/history/HistoryRunDrawer.vue'

type RangePreset = 'today' | '7d' | '30d' | '90d' | 'all' | 'custom'

const RANGE_PRESETS: Array<{ key: Exclude<RangePreset, 'custom'>; label: string; days: number | null }> = [
  { key: 'today', label: '今天', days: 1 },
  { key: '7d', label: '7 天', days: 7 },
  { key: '30d', label: '30 天', days: 30 },
  { key: '90d', label: '90 天', days: 90 },
  { key: 'all', label: '全部', days: null },
]
const DEFAULT_PRESET: RangePreset = '30d'
const FILTER_DIMS: HistoryDim[] = [
  'outcome',
  'tag',
  'task',
  'trigger',
  'end_stage',
  'home_region',
  'country',
  'email',
  'address',
  'proxy',
  'card_brand',
  'weekday',
  'hour',
]
const PIVOT_DIMS: HistoryDim[] = [
  'task',
  'tag',
  'home_region',
  'country',
  'email',
  'address',
  'end_stage',
  'trigger',
  'proxy',
  'card_brand',
  'weekday',
  'hour',
]
// 查询串里用 ~ 表示空值（如「直连」代理）
const EMPTY_TOKEN = '~'
const RAIL_KEY = 'sh_history_rail'
const PIVOT_DIM_KEY = 'sh_history_pivot_dim'
const PAGE_SIZE = 25
const LIVE_RELOAD_DELAY_MS = 1200

const route = useRoute()
const router = useRouter()
const message = useMessage()
const { state } = useAppState()
const { dimValueLabel, stageLabel, triggerLabel } = useHistoryLabels()

const runs = ref<RunSummary[]>([])
const loading = ref(true)
const loadError = ref('')
const showRail = ref(localStorage.getItem(RAIL_KEY) !== '0')
const pivotDim = ref<HistoryDim>((localStorage.getItem(PIVOT_DIM_KEY) as HistoryDim) || 'task')
const page = ref(1)
const drawerOpen = ref(false)
const drawerIndex = ref(-1)
const searchText = ref(String(route.query.q || ''))

// 窄屏把表格换成卡片列表；断点与页面里的 768px 媒体查询一致
const mobileQuery = window.matchMedia('(max-width: 768px)')
const isMobile = ref(mobileQuery.matches)
const onMobileChange = (e: MediaQueryListEvent) => {
  isMobile.value = e.matches
}
mobileQuery.addEventListener('change', onMobileChange)
onBeforeUnmount(() => mobileQuery.removeEventListener('change', onMobileChange))

watch(showRail, (v) => localStorage.setItem(RAIL_KEY, v ? '1' : '0'))
watch(pivotDim, (v) => localStorage.setItem(PIVOT_DIM_KEY, v))

async function load(silent = false) {
  if (!silent) loading.value = true
  try {
    const res = await runsApi.list()
    runs.value = res.runs || []
    loadError.value = ''
  } catch (err) {
    loadError.value = err instanceof Error ? err.message : '加载执行记录失败'
  } finally {
    loading.value = false
  }
}

// 任务状态变化（开始、结束、新运行）时静默刷新
let reloadTimer: ReturnType<typeof setTimeout> | null = null
const taskSignature = computed(() => state.tasks.map((t) => `${t.id}:${t.status}:${t.last_run_id || ''}`).join('|'))
watch(taskSignature, () => {
  if (reloadTimer) clearTimeout(reloadTimer)
  reloadTimer = setTimeout(() => load(true), LIVE_RELOAD_DELAY_MS)
})

onMounted(() => load())
onBeforeUnmount(() => {
  if (reloadTimer) clearTimeout(reloadTimer)
  if (searchTimer) clearTimeout(searchTimer)
})

// ------------------------------------------------------------ 查询串 ⇄ 筛选状态（查询串是唯一来源）

function parseLocalDate(value: unknown): number | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(String(value || ''))
  return m ? new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])).getTime() : null
}

function formatLocalDate(ms: number): string {
  const d = new Date(ms)
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

function addDays(ms: number, days: number): number {
  const d = new Date(ms)
  d.setDate(d.getDate() + days)
  return d.getTime()
}

const preset = computed<RangePreset>(() => {
  const raw = String(route.query.range || DEFAULT_PRESET)
  return (['today', '7d', '30d', '90d', 'all', 'custom'].includes(raw) ? raw : DEFAULT_PRESET) as RangePreset
})

const range = computed<HistoryRange>(() => {
  if (preset.value === 'custom') {
    const from = parseLocalDate(route.query.from)
    const to = parseLocalDate(route.query.to)
    return { from, to: to === null ? null : addDays(to, 1) }
  }
  const days = RANGE_PRESETS.find((p) => p.key === preset.value)?.days ?? null
  return days === null ? { from: null, to: null } : lastDaysRange(days)
})

/** 在趋势图上点选的某一天 / 某一周 */
const selectedBucket = computed<HistoryRange | null>(() => {
  const start = parseLocalDate(route.query.day)
  if (start === null) return null
  return { from: start, to: addDays(start, route.query.span === 'w' ? 7 : 1) }
})

const dims = computed<HistoryFilter['dims']>(() => {
  const out: HistoryFilter['dims'] = {}
  for (const dim of FILTER_DIMS) {
    const raw = route.query[dim]
    if (typeof raw !== 'string' || raw === '') continue
    out[dim] = raw.split(',').map((v) => (v === EMPTY_TOKEN ? '' : decodeURIComponent(v)))
  }
  return out
})

const query = computed(() => String(route.query.q || ''))

function writeQuery(patch: LocationQueryRaw) {
  const next: LocationQueryRaw = { ...(route.query as LocationQuery), ...patch }
  for (const [k, v] of Object.entries(next)) {
    if (v === undefined || v === null || v === '') delete next[k]
  }
  router.replace({ query: next })
}

function setDims(next: HistoryFilter['dims']) {
  const patch: LocationQueryRaw = {}
  for (const dim of FILTER_DIMS) {
    const values = next[dim]
    patch[dim] = values?.length ? values.map((v) => (v === '' ? EMPTY_TOKEN : encodeURIComponent(v))).join(',') : undefined
  }
  writeQuery(patch)
}

function toggleDim(dim: HistoryDim, value: string) {
  setDims(toggleDimValue(dims.value, dim, value))
}

function setPreset(key: RangePreset) {
  writeQuery({ range: key === DEFAULT_PRESET ? undefined : key, from: undefined, to: undefined, day: undefined, span: undefined })
}

const pickerValue = computed<[number, number] | null>(() => {
  const { from, to } = range.value
  return from !== null && to !== null ? [from, addDays(to, -1)] : null
})

function onPickRange(value: [number, number] | null) {
  if (!value) {
    setPreset(DEFAULT_PRESET)
    return
  }
  writeQuery({
    range: 'custom',
    from: formatLocalDate(startOfLocalDay(value[0])),
    to: formatLocalDate(startOfLocalDay(value[1])),
    day: undefined,
    span: undefined,
  })
}

let searchTimer: ReturnType<typeof setTimeout> | null = null
watch(searchText, (v) => {
  if (searchTimer) clearTimeout(searchTimer)
  searchTimer = setTimeout(() => writeQuery({ q: v.trim() || undefined }), 250)
})
watch(query, (v) => {
  if (v !== searchText.value.trim()) searchText.value = v
})

function selectBucket(bucket: TimeBucket) {
  const key = formatLocalDate(bucket.start)
  if (route.query.day === key) writeQuery({ day: undefined, span: undefined })
  else writeQuery({ day: key, span: timeline.value.granularity === 'week' ? 'w' : undefined })
}

function clearAll() {
  searchText.value = ''
  router.replace({ query: preset.value === DEFAULT_PRESET ? {} : { range: route.query.range } })
}

// ------------------------------------------------------------ 交叉筛选：每个面板忽略自身维度的筛选

function filtered(opts: { except?: HistoryDim; withDay?: boolean; rangeOverride?: HistoryRange } = {}): RunSummary[] {
  const d = { ...dims.value }
  if (opts.except) delete d[opts.except]
  let rows = filterRuns(runs.value, { range: opts.rangeOverride ?? range.value, query: query.value, dims: d })
  if (opts.withDay !== false && selectedBucket.value && !opts.rangeOverride) {
    rows = filterRuns(rows, { range: selectedBucket.value, query: '', dims: {} })
  }
  return rows
}

const visibleRuns = computed(() => filtered())
const kpis = computed(() => computeKpis(visibleRuns.value))
const prevKpis = computed(() => {
  const base = selectedBucket.value ?? range.value
  const prev = previousRange(base)
  return prev ? computeKpis(filtered({ rangeOverride: prev })) : null
})

const timelineRuns = computed(() => filtered({ withDay: false }))
const timeline = computed(() => timeBuckets(timelineRuns.value, range.value))
const legendTotals = computed(() => computeKpis(filtered({ except: 'outcome', withDay: false })).counts)

const stageIds = computed(() => state.stages.map((s) => s.id))
const funnelRows = computed(() => stageFunnel(filtered({ except: 'end_stage' }), stageIds.value))
const pivotRows = computed(() => pivotRuns(filtered({ except: pivotDim.value }), pivotDim.value))

const taskNames = computed(() => {
  const map = new Map<string, string>()
  for (const r of runs.value) if (!map.has(r.task_id)) map.set(r.task_id, r.task_name || r.task_id)
  return map
})

function labelFor(dim: HistoryDim, key: string): string {
  return dimValueLabel(dim, key, taskNames.value)
}

const topFailStage = computed(() => {
  const counts = new Map<string, number>()
  for (const r of visibleRuns.value) {
    if (runOutcome(r.status) !== 'failed') continue
    const stage = runEndStage(r)
    counts.set(stage, (counts.get(stage) || 0) + 1)
  }
  const top = [...counts.entries()].sort((a, b) => b[1] - a[1])[0]
  return top ? `${stageLabel(top[0])} ${top[1]} 次` : ''
})

// ------------------------------------------------------------ 指标卡

interface Kpi {
  key: string
  label: string
  value: string
  sub: string
  delta: string
  /** good / bad / flat：只决定箭头和差值的颜色 */
  tone: 'good' | 'bad' | 'flat'
  up: boolean
}

function deltaOf(cur: number | null, prev: number | null, kind: 'count' | 'pct' | 'ms', higherIsBetter: boolean | null) {
  if (cur === null || prev === null) return { delta: '', tone: 'flat' as const, up: false }
  const diff = cur - prev
  if (Math.abs(diff) < (kind === 'pct' ? 0.005 : 1e-9)) return { delta: '持平', tone: 'flat' as const, up: false }
  const up = diff > 0
  let text = ''
  if (kind === 'pct') text = `${Math.abs(Math.round(diff * 100))} 个百分点`
  else if (kind === 'ms') text = formatDuration(Math.abs(diff))
  else text = prev > 0 ? `${Math.round((Math.abs(diff) / prev) * 100)}%` : `${Math.abs(diff)}`
  const tone = higherIsBetter === null ? 'flat' : up === higherIsBetter ? 'good' : 'bad'
  return { delta: text, tone: tone as Kpi['tone'], up }
}

const kpiCards = computed<Kpi[]>(() => {
  const k = kpis.value
  const p = prevKpis.value
  const ended = k.counts.completed + k.counts.failed + k.counts.stopped
  return [
    {
      key: 'total',
      label: '运行次数',
      value: String(k.total),
      sub: `涉及 ${new Set(visibleRuns.value.map((r) => r.task_id)).size} 个任务`,
      ...deltaOf(k.total, p?.total ?? null, 'count', null),
    },
    {
      key: 'rate',
      label: '成功率',
      value: k.successRate === null ? '—' : `${Math.round(k.successRate * 100)}%`,
      sub: `成功 ${k.counts.completed} / 已结束 ${ended}`,
      ...deltaOf(k.successRate, p?.successRate ?? null, 'pct', true),
    },
    {
      key: 'failed',
      label: '失败',
      value: String(k.counts.failed),
      sub: topFailStage.value ? `最多：${topFailStage.value}` : '无失败',
      ...deltaOf(k.counts.failed, p?.counts.failed ?? null, 'count', false),
    },
    {
      key: 'duration',
      label: '成功耗时中位',
      value: formatDuration(k.medianSuccessMs),
      sub: '仅统计成功的运行',
      ...deltaOf(k.medianSuccessMs, p?.medianSuccessMs ?? null, 'ms', false),
    },
    {
      key: 'active',
      label: '进行中',
      value: String(k.counts.active),
      sub: k.needsHuman ? `${k.needsHuman} 个等待人工` : '无需人工',
      delta: '',
      tone: 'flat',
      up: false,
    },
  ]
})

const compareLabel = computed(() => (prevKpis.value ? '较上一周期' : ''))

// ------------------------------------------------------------ 筛选条

const activeChips = computed(() => {
  const chips: Array<{ id: string; text: string; clear: () => void }> = []
  if (selectedBucket.value && route.query.day) {
    chips.push({
      id: 'day',
      text: `${route.query.span === 'w' ? '周' : '日期'}：${route.query.day}`,
      clear: () => writeQuery({ day: undefined, span: undefined }),
    })
  }
  for (const dim of FILTER_DIMS) {
    for (const value of dims.value[dim] || []) {
      chips.push({ id: `${dim}:${value}`, text: `${DIM_LABELS[dim]}：${labelFor(dim, value)}`, clear: () => toggleDim(dim, value) })
    }
  }
  if (query.value) chips.push({ id: 'q', text: `搜索：${query.value}`, clear: () => (searchText.value = '') })
  return chips
})

/** 筛选面板里每个维度的候选值，附带当前条件下的次数 */
function dimOptions(dim: HistoryDim) {
  const counts = new Map<string, number>()
  for (const r of filtered({ except: dim })) {
    for (const key of dimKeys(r, dim)) counts.set(key, (counts.get(key) || 0) + 1)
  }
  for (const v of dims.value[dim] || []) if (!counts.has(v)) counts.set(v, 0)
  return [...counts.entries()]
    .sort((a, b) => b[1] - a[1])
    .map(([key, n]) => ({ label: `${labelFor(dim, key)}  ·  ${n}`, value: key === '' ? EMPTY_TOKEN : key }))
}

function onDimSelect(dim: HistoryDim, values: string[]) {
  setDims({ ...dims.value, [dim]: values.map((v) => (v === EMPTY_TOKEN ? '' : v)) })
}

function dimSelectValue(dim: HistoryDim): string[] {
  return (dims.value[dim] || []).map((v) => (v === '' ? EMPTY_TOKEN : v))
}

const filterPanelDims: HistoryDim[] = [
  'outcome',
  'tag',
  'task',
  'home_region',
  'country',
  'email',
  'address',
  'trigger',
  'end_stage',
  'proxy',
  'card_brand',
]

// ------------------------------------------------------------ 列表

watch([range, selectedBucket, dims, query], () => {
  page.value = 1
})

function stageCells(run: RunSummary) {
  const end = runEndStage(run)
  const outcome = runOutcome(run.status)
  return stageIds.value.map((id) => {
    if (end === DONE_KEY || run.completed_stages.includes(id)) return 'done'
    if (id === end) return outcome === 'failed' ? 'bad' : outcome === 'active' ? 'live' : 'stop'
    return 'none'
  })
}

function shortTime(iso: string | null): string {
  if (!iso) return '—'
  const d = new Date(iso)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

const columns = computed<DataTableColumns<RunSummary>>(() => [
  {
    title: '开始时间',
    key: 'started_at',
    width: 128,
    sorter: (a, b) => String(a.started_at).localeCompare(String(b.started_at)),
    render: (r) =>
      h('div', { class: 'cell-time' }, [
        h('span', { class: 'mono' }, shortTime(r.started_at)),
        h('span', { class: 'cell-sub' }, `${formatRelativeTime(r.started_at)} · ${triggerLabel(r.trigger)}`),
      ]),
  },
  {
    title: '任务',
    key: 'task_name',
    minWidth: 200,
    ellipsis: { tooltip: true },
    render: (r) =>
      h('div', { class: 'cell-task' }, [
        h('span', { class: 'cell-task__name' }, [
          r.task_name || r.task_id,
          !r.task_exists ? h(NTag, { size: 'tiny', bordered: false, class: 'cell-task__tag' }, () => '已归档') : null,
        ]),
        h('span', { class: 'cell-sub' }, [r.home_region, r.country].filter(Boolean).join(' · ') || '—'),
      ]),
  },
  {
    title: '结果',
    key: 'status',
    width: 104,
    render: (r) => {
      const meta = taskStatusMeta(r.status)
      return h(NTag, { type: meta.type, size: 'small', bordered: false, round: true }, () => meta.label)
    },
  },
  {
    title: '阶段',
    key: 'stages',
    width: 150,
    render: (r) =>
      h(
        'div',
        { class: 'cell-stages', title: `终止于：${stageLabel(runEndStage(r))}` },
        stageCells(r).map((tone, i) => h('span', { key: i, class: `pip pip--${tone}` })),
      ),
  },
  {
    title: '耗时',
    key: 'duration_ms',
    width: 92,
    align: 'right',
    sorter: (a, b) => (a.duration_ms ?? -1) - (b.duration_ms ?? -1),
    render: (r) => h('span', { class: 'mono' }, formatDuration(r.duration_ms)),
  },
  {
    title: '说明',
    key: 'error',
    minWidth: 180,
    ellipsis: { tooltip: { style: { maxWidth: '420px' } } },
    render: (r) =>
      r.error
        ? h('span', { class: 'cell-error' }, r.error)
        : h('span', { class: 'cell-muted' }, r.result_summary || '—'),
  },
])

const pagination = computed(() => ({
  page: page.value,
  pageSize: PAGE_SIZE,
  itemCount: visibleRuns.value.length,
  onUpdatePage: (p: number) => {
    page.value = p
  },
}))

function rowKey(r: RunSummary): string {
  return `${r.task_id}/${r.run_id}`
}

const drawerRun = computed(() => visibleRuns.value[drawerIndex.value] || null)

function rowProps(r: RunSummary) {
  return {
    class: isCurrentRun(r) ? 'row--current' : '',
    style: 'cursor: pointer',
    onClick: () => openRun(r),
  }
}

function openRun(r: RunSummary) {
  drawerIndex.value = visibleRuns.value.indexOf(r)
  drawerOpen.value = true
}

const pagedRuns = computed(() => visibleRuns.value.slice((page.value - 1) * PAGE_SIZE, page.value * PAGE_SIZE))

function isCurrentRun(r: RunSummary): boolean {
  return drawerOpen.value && !!drawerRun.value && rowKey(drawerRun.value) === rowKey(r)
}

function stepDrawer(delta: number) {
  const next = drawerIndex.value + delta
  if (next < 0 || next >= visibleRuns.value.length) return
  drawerIndex.value = next
  page.value = Math.floor(next / PAGE_SIZE) + 1
}

// ------------------------------------------------------------ 导出

function csvCell(v: unknown): string {
  const s = String(v ?? '')
  return /[",\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s
}

function exportCsv() {
  const header = ['run_id', 'task', 'status', 'trigger', 'started_at', 'finished_at', 'duration_s', 'end_stage', 'home_region', 'country', 'proxy', 'card_brand', 'error']
  const lines = visibleRuns.value.map((r) =>
    [
      r.run_id,
      r.task_name,
      r.status,
      r.trigger,
      r.started_at,
      r.finished_at,
      r.duration_ms === null ? '' : (r.duration_ms / 1000).toFixed(1),
      runEndStage(r),
      r.home_region,
      r.country,
      r.proxy,
      r.card_brand,
      r.error,
    ]
      .map(csvCell)
      .join(','),
  )
  const blob = new Blob([`﻿${[header.join(','), ...lines].join('\n')}`], { type: 'text/csv;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `runs-${formatLocalDate(Date.now())}.csv`
  a.click()
  URL.revokeObjectURL(url)
  message.success(`已导出 ${lines.length} 条`)
}

function outcomeToggle(o: Outcome) {
  toggleDim('outcome', o)
}
</script>

<template>
  <div class="page-container history">
    <!-- 工具条：时间范围 / 筛选 / 搜索 / 操作 -->
    <div class="page-toolbar">
      <div class="page-toolbar__group">
        <div class="seg" role="group" aria-label="时间范围">
          <button
            v-for="p in RANGE_PRESETS"
            :key="p.key"
            type="button"
            class="seg__btn"
            :class="{ 'seg__btn--on': preset === p.key }"
            @click="setPreset(p.key)"
          >
            {{ p.label }}
          </button>
        </div>
        <NDatePicker
          type="daterange"
          size="small"
          clearable
          class="range-picker"
          :class="{ 'range-picker--on': preset === 'custom' }"
          :value="pickerValue"
          :is-date-disabled="(ts: number) => ts > Date.now()"
          @update:value="onPickRange"
        />
        <NPopover trigger="click" placement="bottom-start" :show-arrow="false" class="filter-pop">
          <template #trigger>
            <NButton size="small" :type="Object.keys(dims).length ? 'primary' : 'default'" secondary>
              <template #icon><NIcon :component="FilterOutline" /></template>
              筛选<span v-if="Object.keys(dims).length" class="mono">&nbsp;{{ Object.values(dims).flat().length }}</span>
            </NButton>
          </template>
          <div class="filter-grid">
            <label v-for="dim in filterPanelDims" :key="dim" class="filter-grid__item">
              <span>{{ DIM_LABELS[dim] }}</span>
              <NSelect
                size="small"
                multiple
                filterable
                clearable
                max-tag-count="responsive"
                placeholder="不限"
                :consistent-menu-width="false"
                :options="dimOptions(dim)"
                :value="dimSelectValue(dim)"
                @update:value="(v: string[]) => onDimSelect(dim, v)"
              />
            </label>
          </div>
        </NPopover>
      </div>
      <div class="page-toolbar__group">
        <NInput v-model:value="searchText" size="small" clearable placeholder="搜索任务 / 邮箱 / 地址 / 错误 / 运行 ID" class="search">
          <template #prefix><NIcon :component="SearchOutline" /></template>
        </NInput>
        <NTooltip>
          <template #trigger>
            <NButton size="small" quaternary circle :loading="loading" @click="load()">
              <template #icon><NIcon :component="RefreshOutline" /></template>
            </NButton>
          </template>
          刷新
        </NTooltip>
        <NTooltip>
          <template #trigger>
            <NButton size="small" quaternary circle :disabled="!visibleRuns.length" @click="exportCsv">
              <template #icon><NIcon :component="DownloadOutline" /></template>
            </NButton>
          </template>
          导出当前筛选结果 (CSV)
        </NTooltip>
      </div>
    </div>

    <TransitionGroup v-if="activeChips.length" name="list" tag="div" class="chips">
      <span v-for="chip in activeChips" :key="chip.id" class="chip">
        {{ chip.text }}
        <button type="button" class="chip__x" :aria-label="`移除 ${chip.text}`" @click="chip.clear()">
          <NIcon :component="CloseOutline" :size="12" />
        </button>
      </span>
      <button key="__clear" type="button" class="chips__clear" @click="clearAll">清除全部</button>
    </TransitionGroup>

    <div v-if="loadError" class="sh-panel error-box">
      <NEmpty :description="loadError">
        <template #extra><NButton size="small" @click="load()">重试</NButton></template>
      </NEmpty>
    </div>

    <template v-else>
      <!-- 指标卡 -->
      <div class="kpis">
        <div v-for="k in kpiCards" :key="k.key" class="kpi sh-panel">
          <div class="kpi__label">{{ k.label }}</div>
          <NSkeleton v-if="loading && !runs.length" text style="width: 60%; height: 28px" />
          <div v-else class="kpi__value mono">{{ k.value }}</div>
          <div class="kpi__foot">
            <span class="kpi__sub">{{ k.sub }}</span>
            <span v-if="k.delta" class="kpi__delta" :class="`kpi__delta--${k.tone}`" :title="compareLabel">
              <NIcon v-if="k.delta !== '持平'" :component="k.up ? TrendingUpOutline : TrendingDownOutline" :size="13" />
              {{ k.delta }}
            </span>
          </div>
        </div>
      </div>

      <!-- 趋势 -->
      <div class="sh-panel panel">
        <OutcomeTimeline
          :buckets="timeline.buckets"
          :granularity="timeline.granularity"
          :totals="legendTotals"
          :active-outcomes="dims.outcome || []"
          :selected-key="(route.query.day as string) || ''"
          @select-bucket="selectBucket"
          @toggle-outcome="outcomeToggle"
        />
      </div>

      <!-- 列表 + 透视侧栏 -->
      <div class="body" :class="{ 'body--rail': showRail }">
        <div class="sh-panel list">
          <div class="list__head">
            <h3 class="section-title">
              执行记录 <small>{{ visibleRuns.length }} 条{{ visibleRuns.length !== runs.length ? ` · 共 ${runs.length}` : '' }}</small>
            </h3>
            <NButton size="tiny" quaternary @click="showRail = !showRail">
              {{ showRail ? '收起透视' : '展开透视' }}
            </NButton>
          </div>
          <NDataTable
            v-if="!isMobile"
            :columns="columns"
            :data="visibleRuns"
            :row-key="rowKey"
            :row-props="rowProps"
            :pagination="pagination"
            :loading="loading && !runs.length"
            :bordered="false"
            size="small"
            :scroll-x="860"
            class="table"
          >
            <template #empty>
              <NEmpty :description="runs.length ? '没有符合条件的运行' : '还没有任何运行记录'">
                <template #extra>
                  <NButton v-if="runs.length" size="small" @click="clearAll">清除筛选</NButton>
                  <NButton v-else size="small" @click="router.push('/tasks')">去任务页启动一次</NButton>
                </template>
              </NEmpty>
            </template>
          </NDataTable>

          <!-- 窄屏：卡片列表 -->
          <template v-else>
            <div v-if="loading && !runs.length" class="cards">
              <NSkeleton v-for="i in 4" :key="i" text :repeat="3" class="card-skel" />
            </div>
            <NEmpty v-else-if="!visibleRuns.length" class="cards-empty" :description="runs.length ? '没有符合条件的运行' : '还没有任何运行记录'">
              <template #extra>
                <NButton v-if="runs.length" size="small" @click="clearAll">清除筛选</NButton>
                <NButton v-else size="small" @click="router.push('/tasks')">去任务页启动一次</NButton>
              </template>
            </NEmpty>
            <ul v-else class="cards">
              <li
                v-for="r in pagedRuns"
                :key="rowKey(r)"
                class="rcard"
                :class="{ 'rcard--current': isCurrentRun(r) }"
                role="button"
                tabindex="0"
                @click="openRun(r)"
                @keydown.enter="openRun(r)"
              >
                <div class="rcard__top">
                  <span class="rcard__name">
                    {{ r.task_name || r.task_id }}
                    <NTag v-if="!r.task_exists" size="tiny" :bordered="false">已归档</NTag>
                  </span>
                  <NTag :type="taskStatusMeta(r.status).type" size="small" :bordered="false" round>
                    {{ taskStatusMeta(r.status).label }}
                  </NTag>
                </div>
                <div class="rcard__meta">
                  <span class="mono">{{ shortTime(r.started_at) }}</span>
                  <span>{{ formatRelativeTime(r.started_at) }} · {{ triggerLabel(r.trigger) }}</span>
                  <span v-if="r.home_region || r.country">{{ [r.home_region, r.country].filter(Boolean).join(' · ') }}</span>
                </div>
                <div class="rcard__stages">
                  <span class="pips" :title="`终止于：${stageLabel(runEndStage(r))}`">
                    <span v-for="(tone, i) in stageCells(r)" :key="i" class="pip" :class="`pip--${tone}`" />
                  </span>
                  <span class="rcard__stage-label">{{ stageLabel(runEndStage(r)) }}</span>
                  <span class="mono rcard__dur">{{ formatDuration(r.duration_ms) }}</span>
                </div>
                <div v-if="r.error || r.result_summary" class="rcard__note" :class="{ 'rcard__note--bad': r.error }">
                  {{ r.error || r.result_summary }}
                </div>
              </li>
            </ul>
            <div v-if="visibleRuns.length > PAGE_SIZE" class="cards-pager">
              <NPagination v-model:page="page" :page-size="PAGE_SIZE" :item-count="visibleRuns.length" :page-slot="5" size="small" />
            </div>
          </template>
        </div>

        <Transition name="rail">
          <aside v-if="showRail" class="rail">
            <div class="sh-panel panel">
              <StageFunnel
                :rows="funnelRows"
                :selected="dims.end_stage || []"
                :label-for="stageLabel"
                @toggle="(s: string) => toggleDim('end_stage', s)"
              />
            </div>
            <div class="sh-panel panel">
              <PivotPanel
                v-model:dim="pivotDim"
                :rows="pivotRows"
                :dims="PIVOT_DIMS"
                :selected="dims[pivotDim] || []"
                :label-for="(k: string) => labelFor(pivotDim, k)"
                @toggle="(k: string) => toggleDim(pivotDim, k)"
              />
            </div>
          </aside>
        </Transition>
      </div>
    </template>

    <HistoryRunDrawer
      v-model:show="drawerOpen"
      :run="drawerRun"
      :has-prev="drawerIndex > 0"
      :has-next="drawerIndex < visibleRuns.length - 1"
      @prev="stepDrawer(-1)"
      @next="stepDrawer(1)"
    />
  </div>
</template>

<style scoped>
.history {
  display: flex;
  flex-direction: column;
  gap: var(--sh-space-4);
}

.history .page-toolbar {
  margin-bottom: 0;
}

.seg {
  display: inline-flex;
  padding: 2px;
  gap: 2px;
  background: var(--sh-surface-subtle);
  border: 1px solid var(--sh-border);
  border-radius: 8px;
}

.seg__btn {
  height: 24px;
  padding: 0 10px;
  font: inherit;
  font-size: 12.5px;
  color: var(--sh-text-muted);
  background: transparent;
  border: 0;
  border-radius: 6px;
  cursor: pointer;
  transition: background-color var(--sh-dur-fast) var(--sh-ease), color var(--sh-dur-fast) var(--sh-ease),
    box-shadow var(--sh-dur-fast) var(--sh-ease);
}

.seg__btn:hover {
  color: var(--sh-text);
}

.seg__btn--on {
  color: var(--sh-text);
  background: var(--sh-surface);
  box-shadow: var(--sh-shadow-1), 0 0 0 1px var(--sh-border);
  font-weight: 500;
}

.range-picker {
  width: 240px;
}

.search {
  width: 260px;
}

.filter-grid {
  display: grid;
  grid-template-columns: repeat(2, 240px);
  gap: var(--sh-space-3) var(--sh-space-4);
  padding: var(--sh-space-2) var(--sh-space-1);
}

.filter-grid__item {
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
  color: var(--sh-text-muted);
}

.chips {
  position: relative;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-top: calc(var(--sh-space-2) * -1);
}

.chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 24px;
  padding: 0 4px 0 10px;
  font-size: 12px;
  color: var(--sh-text);
  background: var(--sh-accent-soft);
  border-radius: 999px;
}

.chip__x {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  padding: 0;
  color: var(--sh-text-muted);
  background: transparent;
  border: 0;
  border-radius: 999px;
  cursor: pointer;
  transition: background-color var(--sh-dur-fast) var(--sh-ease), color var(--sh-dur-fast) var(--sh-ease);
}

.chip__x:hover {
  color: var(--sh-text);
  background: var(--sh-surface-hover);
}

.chips__clear {
  padding: 0 6px;
  font: inherit;
  font-size: 12px;
  color: var(--sh-text-muted);
  background: transparent;
  border: 0;
  cursor: pointer;
}

.chips__clear:hover {
  color: var(--sh-bad);
}

.error-box {
  padding: 48px 0;
}

.kpis {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: var(--sh-space-3);
}

@media (max-width: 1100px) {
  .kpis {
    grid-template-columns: repeat(auto-fill, minmax(180px, 1fr));
  }
}

.kpi {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: var(--sh-space-4) 18px;
  min-width: 0;
}

.kpi__label {
  font-size: 12px;
  color: var(--sh-text-muted);
}

.kpi__value {
  font-size: 26px;
  font-weight: 600;
  line-height: 1.1;
  letter-spacing: -0.02em;
  font-variant-numeric: tabular-nums;
}

.kpi__foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sh-space-2);
  font-size: 11.5px;
  min-width: 0;
}

.kpi__sub {
  color: var(--sh-text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.kpi__delta {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  flex-shrink: 0;
  color: var(--sh-text-muted);
}

.kpi__delta--good {
  color: var(--sh-ok);
}

.kpi__delta--bad {
  color: var(--sh-bad);
}

.panel {
  padding: var(--sh-space-4) 18px;
}

.body {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: var(--sh-space-4);
  align-items: start;
}

.body--rail {
  grid-template-columns: minmax(0, 1fr) 340px;
}

@media (max-width: 1180px) {
  .body--rail {
    grid-template-columns: minmax(0, 1fr);
  }
}

.list {
  min-width: 0;
  overflow: hidden;
}

.list__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 14px 18px 10px;
}

.table :deep(.n-data-table-th) {
  font-size: 12px;
}

.table :deep(.n-data-table-td) {
  padding-top: 9px;
  padding-bottom: 9px;
}

.table :deep(.n-data-table-tr) {
  transition: background-color var(--sh-dur-fast) var(--sh-ease);
}

.table :deep(.row--current .n-data-table-td) {
  background: var(--sh-accent-soft);
}

.table :deep(.n-data-table__pagination) {
  padding: 0 18px 14px;
}

.table :deep(.cell-time),
.table :deep(.cell-task) {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.table :deep(.cell-task__name) {
  display: flex;
  align-items: center;
  gap: 6px;
  font-weight: 500;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.table :deep(.cell-sub) {
  font-size: 11.5px;
  color: var(--sh-text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.table :deep(.cell-muted) {
  color: var(--sh-text-muted);
}

.table :deep(.cell-error) {
  color: var(--sh-bad);
  font-size: 12.5px;
}

.table :deep(.cell-stages) {
  display: flex;
  gap: 3px;
}

.table :deep(.pip) {
  width: 14px;
  height: 6px;
  border-radius: 2px;
  background: var(--sh-surface-hover);
  box-shadow: inset 0 0 0 1px var(--sh-border);
}

.table :deep(.pip--done) {
  background: var(--sh-ok);
  box-shadow: none;
}

.table :deep(.pip--bad) {
  background: var(--sh-bad);
  box-shadow: none;
}

.table :deep(.pip--stop) {
  background: var(--sh-neutral);
  box-shadow: none;
}

.table :deep(.pip--live) {
  background: var(--sh-info);
  box-shadow: none;
  animation: pip-pulse 1.4s ease-in-out infinite;
}

@keyframes pip-pulse {
  50% {
    opacity: 0.45;
  }
}

.rail {
  position: sticky;
  top: calc(var(--sh-header-h) + var(--sh-space-4));
  display: flex;
  flex-direction: column;
  gap: var(--sh-space-4);
  min-width: 0;
}

@media (max-width: 1180px) {
  .rail {
    position: static;
  }
}

.rail-enter-active,
.rail-leave-active {
  transition: opacity var(--sh-dur) var(--sh-ease), transform var(--sh-dur) var(--sh-ease);
}

.rail-enter-from,
.rail-leave-to {
  opacity: 0;
  transform: translateX(12px);
}

/* ---------- 窄屏卡片列表 ---------- */

.cards {
  display: flex;
  flex-direction: column;
  margin: 0;
  padding: 0 0 4px;
  list-style: none;
}

.card-skel {
  padding: 12px 14px;
}

.cards-empty {
  padding: 32px 0 40px;
}

.rcard {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 12px 14px;
  border-top: 1px solid var(--sh-border);
  cursor: pointer;
  -webkit-tap-highlight-color: transparent;
  transition: background-color var(--sh-dur-fast) var(--sh-ease);
}

.rcard:active,
.rcard--current {
  background: var(--sh-accent-soft);
}

.rcard__top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sh-space-2);
  min-width: 0;
}

.rcard__name {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  font-weight: 500;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.rcard__meta {
  display: flex;
  flex-wrap: wrap;
  gap: 2px 10px;
  font-size: 11.5px;
  color: var(--sh-text-muted);
}

.rcard__stages {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
  min-width: 0;
}

.rcard__stage-label {
  flex: 1;
  min-width: 0;
  color: var(--sh-text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.rcard__dur {
  flex-shrink: 0;
}

.rcard__note {
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
  font-size: 12.5px;
  color: var(--sh-text-muted);
  word-break: break-word;
}

.rcard__note--bad {
  color: var(--sh-bad);
}

.pips {
  display: flex;
  flex-shrink: 0;
  gap: 3px;
}

.pips .pip {
  width: 12px;
  height: 6px;
  border-radius: 2px;
  background: var(--sh-surface-hover);
  box-shadow: inset 0 0 0 1px var(--sh-border);
}

.pips .pip--done {
  background: var(--sh-ok);
  box-shadow: none;
}

.pips .pip--bad {
  background: var(--sh-bad);
  box-shadow: none;
}

.pips .pip--stop {
  background: var(--sh-neutral);
  box-shadow: none;
}

.pips .pip--live {
  background: var(--sh-info);
  box-shadow: none;
  animation: pip-pulse 1.4s ease-in-out infinite;
}

.cards-pager {
  display: flex;
  justify-content: center;
  padding: 10px 14px 14px;
  border-top: 1px solid var(--sh-border);
}

@media (max-width: 768px) {
  .history {
    gap: var(--sh-space-3);
  }

  /* 工具条：时间分段占满一行，日期 + 筛选一行，搜索 + 操作一行 */
  .history .page-toolbar,
  .history .page-toolbar__group {
    width: 100%;
  }

  .history .page-toolbar {
    gap: var(--sh-space-2);
  }

  .history .page-toolbar__group {
    flex-wrap: nowrap;
  }

  .history .page-toolbar__group:first-child {
    flex-wrap: wrap;
  }

  .seg {
    display: flex;
    width: 100%;
  }

  .seg__btn {
    flex: 1;
    height: 28px;
    padding: 0 4px;
  }

  .range-picker {
    flex: 1;
    width: auto;
    min-width: 0;
  }

  .search {
    flex: 1;
    width: auto;
    min-width: 0;
  }

  .filter-grid {
    grid-template-columns: minmax(0, 1fr);
    width: min(320px, calc(100vw - 48px));
    max-height: 60vh;
    overflow-y: auto;
  }

  .chips {
    margin-top: 0;
  }

  /* 指标卡两列，进行中占满最后一行 */
  .kpis {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--sh-space-2);
  }

  .kpi {
    gap: 4px;
    padding: 12px 14px;
  }

  .kpi:last-child:nth-child(odd) {
    grid-column: 1 / -1;
  }

  .kpi__value {
    font-size: 22px;
  }

  .kpi__foot {
    font-size: 11px;
  }

  .panel {
    padding: 14px;
  }

  .list__head {
    padding: 12px 14px 10px;
  }
}
</style>
