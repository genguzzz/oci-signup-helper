import type { RunSummary } from '@/types/api'

/** 运行结果归并为四类，图表与筛选都只认这四类 */
export type Outcome = 'completed' | 'failed' | 'stopped' | 'active'

export const OUTCOMES: Outcome[] = ['completed', 'failed', 'stopped', 'active']

/** 可透视 / 可筛选的维度；outcome 只用于筛选与堆叠，不作为透视行 */
export type HistoryDim =
  | 'outcome'
  | 'tag'
  | 'task'
  | 'trigger'
  | 'home_region'
  | 'country'
  | 'email'
  | 'address'
  | 'proxy'
  | 'end_stage'
  | 'card_brand'
  | 'weekday'
  | 'hour'

export const DONE_KEY = '__done'
const DAY_MS = 86_400_000
const WEEK_BUCKET_THRESHOLD_DAYS = 92

export interface HistoryRange {
  /** 起始时间（含），毫秒 */
  from: number | null
  /** 结束时间（不含），毫秒 */
  to: number | null
}

export interface HistoryFilter {
  range: HistoryRange
  query: string
  dims: Partial<Record<HistoryDim, string[]>>
}

export type OutcomeCounts = Record<Outcome, number>

export interface TimeBucket {
  key: string
  start: number
  end: number
  counts: OutcomeCounts
  total: number
}

export interface PivotRow {
  key: string
  total: number
  counts: OutcomeCounts
  /** 已结束运行中的成功占比；没有已结束运行时为 null */
  successRate: number | null
  medianMs: number | null
}

export interface StageFunnelRow {
  stage: string
  reached: number
  passed: number
  failedHere: number
  stoppedHere: number
  medianMs: number | null
}

export interface HistoryKpis {
  total: number
  counts: OutcomeCounts
  successRate: number | null
  medianSuccessMs: number | null
  needsHuman: number
}

export function emptyCounts(): OutcomeCounts {
  return { completed: 0, failed: 0, stopped: 0, active: 0 }
}

export function runOutcome(status: string | null | undefined): Outcome {
  switch (status) {
    case 'completed':
    case 'succeeded':
      return 'completed'
    case 'failed':
    case 'error':
      return 'failed'
    case 'stopped':
      return 'stopped'
    default:
      return 'active'
  }
}

export function runStartMs(run: RunSummary): number | null {
  if (!run.started_at) return null
  const t = new Date(run.started_at).getTime()
  return Number.isNaN(t) ? null : t
}

/** 运行停在哪个阶段；成功的运行记为 DONE_KEY */
export function runEndStage(run: RunSummary): string {
  if (runOutcome(run.status) === 'completed') return DONE_KEY
  return run.blocker_stage || run.current_stage || run.start_stage || ''
}

export function startOfLocalDay(ms: number): number {
  const d = new Date(ms)
  d.setHours(0, 0, 0, 0)
  return d.getTime()
}

function addLocalDays(ms: number, days: number): number {
  const d = new Date(ms)
  d.setDate(d.getDate() + days)
  return d.getTime()
}

export function localDayKey(ms: number): string {
  const d = new Date(ms)
  const pad = (n: number): string => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

/** 最近 N 天（含今天）的范围 */
export function lastDaysRange(days: number, nowMs: number = Date.now()): HistoryRange {
  const end = addLocalDays(startOfLocalDay(nowMs), 1)
  return { from: addLocalDays(end, -days), to: end }
}

/** 一条运行在某维度上的所有取值；只有标签会有多个，没有标签记为 '' */
export function dimKeys(run: RunSummary, dim: HistoryDim): string[] {
  if (dim === 'tag') return run.tags?.length ? run.tags : ['']
  return [dimKey(run, dim)]
}

export function dimKey(run: RunSummary, dim: HistoryDim): string {
  switch (dim) {
    case 'tag':
      return run.tags?.[0] || ''
    case 'outcome':
      return runOutcome(run.status)
    case 'task':
      return run.task_id
    case 'trigger':
      return run.trigger || 'manual'
    case 'home_region':
      return run.home_region
    case 'country':
      return run.country
    case 'email':
      return run.email || ''
    case 'address':
      return run.address || ''
    case 'proxy':
      return run.proxy
    case 'end_stage':
      return runEndStage(run)
    case 'card_brand':
      return run.card_brand
    case 'weekday': {
      const t = runStartMs(run)
      return t === null ? '' : String(new Date(t).getDay())
    }
    case 'hour': {
      const t = runStartMs(run)
      return t === null ? '' : String(new Date(t).getHours())
    }
  }
}

function inRange(run: RunSummary, range: HistoryRange): boolean {
  if (range.from === null && range.to === null) return true
  const t = runStartMs(run)
  if (t === null) return false
  if (range.from !== null && t < range.from) return false
  if (range.to !== null && t >= range.to) return false
  return true
}

function matchesQuery(run: RunSummary, query: string): boolean {
  const q = query.trim().toLowerCase()
  if (!q) return true
  const hay = [
    run.task_name,
    run.run_id,
    run.error,
    run.result_summary,
    run.home_region,
    run.country,
    run.email,
    run.address,
    run.proxy,
    ...(run.tags || []),
  ]
    .join(' ')
    .toLowerCase()
  return q.split(/\s+/).every((part) => hay.includes(part))
}

export function filterRuns(runs: RunSummary[], filter: HistoryFilter): RunSummary[] {
  const dimEntries = (Object.entries(filter.dims) as [HistoryDim, string[] | undefined][]).filter(
    ([, values]) => values && values.length > 0,
  )
  return runs.filter((run) => {
    if (!inRange(run, filter.range)) return false
    for (const [dim, values] of dimEntries) {
      if (!dimKeys(run, dim).some((k) => values?.includes(k))) return false
    }
    return matchesQuery(run, filter.query)
  })
}

/** 与当前范围等长、紧邻其前的一段，用于环比 */
export function previousRange(range: HistoryRange): HistoryRange | null {
  if (range.from === null || range.to === null) return null
  const span = range.to - range.from
  return { from: range.from - span, to: range.from }
}

export function median(values: number[]): number | null {
  if (!values.length) return null
  const sorted = [...values].sort((a, b) => a - b)
  const mid = Math.floor(sorted.length / 2)
  return sorted.length % 2 ? sorted[mid] : (sorted[mid - 1] + sorted[mid]) / 2
}

function successRate(counts: OutcomeCounts): number | null {
  const ended = counts.completed + counts.failed + counts.stopped
  return ended ? counts.completed / ended : null
}

export function computeKpis(runs: RunSummary[]): HistoryKpis {
  const counts = emptyCounts()
  const successDurations: number[] = []
  let needsHuman = 0
  for (const run of runs) {
    const outcome = runOutcome(run.status)
    counts[outcome] += 1
    if (outcome === 'completed' && typeof run.duration_ms === 'number') successDurations.push(run.duration_ms)
    if (run.status === 'awaiting_human' || run.status === 'paused') needsHuman += 1
  }
  return {
    total: runs.length,
    counts,
    successRate: successRate(counts),
    medianSuccessMs: median(successDurations),
    needsHuman,
  }
}

/**
 * 按本地日（跨度超过 92 天时按周，周一起）分桶，连续无缺口。
 * 没有给定范围时取数据本身的首尾。
 */
export function timeBuckets(runs: RunSummary[], range: HistoryRange): { granularity: 'day' | 'week'; buckets: TimeBucket[] } {
  const times = runs.map(runStartMs).filter((t): t is number => t !== null)
  if (!times.length && (range.from === null || range.to === null)) return { granularity: 'day', buckets: [] }
  const first = range.from ?? Math.min(...times)
  const lastExclusive = range.to ?? addLocalDays(startOfLocalDay(Math.max(...times)), 1)
  const startDay = startOfLocalDay(first)
  const spanDays = Math.round((lastExclusive - startDay) / DAY_MS)
  const granularity = spanDays > WEEK_BUCKET_THRESHOLD_DAYS ? 'week' : 'day'
  let cursor = startDay
  if (granularity === 'week') {
    const weekday = (new Date(cursor).getDay() + 6) % 7
    cursor = addLocalDays(cursor, -weekday)
  }
  const step = granularity === 'week' ? 7 : 1
  const buckets: TimeBucket[] = []
  while (cursor < lastExclusive) {
    const end = addLocalDays(cursor, step)
    buckets.push({ key: localDayKey(cursor), start: cursor, end, counts: emptyCounts(), total: 0 })
    cursor = end
  }
  for (const run of runs) {
    const t = runStartMs(run)
    if (t === null) continue
    const bucket = findBucket(buckets, t)
    if (!bucket) continue
    bucket.counts[runOutcome(run.status)] += 1
    bucket.total += 1
  }
  return { granularity, buckets }
}

function findBucket(buckets: TimeBucket[], t: number): TimeBucket | undefined {
  let lo = 0
  let hi = buckets.length - 1
  while (lo <= hi) {
    const mid = (lo + hi) >> 1
    const b = buckets[mid]
    if (t < b.start) hi = mid - 1
    else if (t >= b.end) lo = mid + 1
    else return b
  }
  return undefined
}

export function pivotRuns(runs: RunSummary[], dim: HistoryDim): PivotRow[] {
  const groups = new Map<string, { counts: OutcomeCounts; durations: number[]; total: number }>()
  for (const run of runs) {
    // 多标签的运行在每个标签下各计一次
    for (const key of dimKeys(run, dim)) {
      let group = groups.get(key)
      if (!group) {
        group = { counts: emptyCounts(), durations: [], total: 0 }
        groups.set(key, group)
      }
      const outcome = runOutcome(run.status)
      group.counts[outcome] += 1
      group.total += 1
      if (outcome === 'completed' && typeof run.duration_ms === 'number') group.durations.push(run.duration_ms)
    }
  }
  const rows: PivotRow[] = [...groups.entries()].map(([key, g]) => ({
    key,
    total: g.total,
    counts: g.counts,
    successRate: successRate(g.counts),
    medianMs: median(g.durations),
  }))
  if (dim === 'weekday' || dim === 'hour') {
    // 周一排第一，小时按时序
    const order = (k: string): number => (dim === 'weekday' ? (Number(k) + 6) % 7 : Number(k))
    return rows.sort((a, b) => order(a.key) - order(b.key))
  }
  return rows.sort((a, b) => b.total - a.total || a.key.localeCompare(b.key))
}

/** 每个阶段有多少次运行到达、通过、在此失败或停止，以及该阶段耗时中位数 */
export function stageFunnel(runs: RunSummary[], stageIds: string[]): StageFunnelRow[] {
  const rows: StageFunnelRow[] = stageIds.map((stage) => ({
    stage,
    reached: 0,
    passed: 0,
    failedHere: 0,
    stoppedHere: 0,
    medianMs: null,
  }))
  const durations: number[][] = stageIds.map(() => [])
  for (const run of runs) {
    const outcome = runOutcome(run.status)
    const startIdx = Math.max(0, stageIds.indexOf(run.start_stage))
    const endStage = runEndStage(run)
    const endIdx = endStage === DONE_KEY ? stageIds.length : stageIds.indexOf(endStage)
    if (endIdx < 0) continue
    for (let i = startIdx; i <= Math.min(endIdx, stageIds.length - 1); i += 1) {
      rows[i].reached += 1
      if (i < endIdx) rows[i].passed += 1
      const ms = run.stage_ms?.[stageIds[i]]
      if (typeof ms === 'number' && i < endIdx) durations[i].push(ms)
    }
    if (endIdx < stageIds.length) {
      if (outcome === 'failed') rows[endIdx].failedHere += 1
      else if (outcome === 'stopped') rows[endIdx].stoppedHere += 1
    }
  }
  rows.forEach((row, i) => {
    row.medianMs = median(durations[i])
  })
  return rows
}

/** 在某维度上切换一个取值（点击透视行 / 图例时用），返回新的 dims */
export function toggleDimValue(
  dims: HistoryFilter['dims'],
  dim: HistoryDim,
  value: string,
): HistoryFilter['dims'] {
  const current = dims[dim] || []
  const next = current.includes(value) ? current.filter((v) => v !== value) : [...current, value]
  const out = { ...dims }
  if (next.length) out[dim] = next
  else delete out[dim]
  return out
}
