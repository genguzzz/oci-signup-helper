import type {
  CatalogData,
  LogEntry,
  StageMeta,
  StageStatus,
  TaskOptions,
  TaskProfile,
  TaskSchedule,
} from '@/types/api'

export type TagType = 'default' | 'info' | 'success' | 'warning' | 'error'

export function formatDuration(ms?: number | null): string {
  if (ms === null || ms === undefined || Number.isNaN(ms) || ms < 0) return '—'
  if (ms < 1000) return `${Math.round(ms)}ms`
  const totalSec = ms / 1000
  if (totalSec < 60) return `${totalSec.toFixed(1)}s`
  const mins = Math.floor(totalSec / 60)
  const remSec = Math.round(totalSec % 60)
  if (mins < 60) return `${mins}m ${remSec}s`
  const hrs = Math.floor(mins / 60)
  const remMin = mins % 60
  return `${hrs}h ${remMin}m`
}

export function formatTime(iso?: string | null): string {
  if (!iso) return '--:--:--'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

export function formatDateTime(iso?: string | null): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

export function formatRelativeTime(iso?: string | null, nowMs: number = Date.now()): string {
  if (!iso) return '—'
  const t = new Date(iso).getTime()
  if (Number.isNaN(t)) return iso
  const diffSec = Math.round((t - nowMs) / 1000)
  const abs = Math.abs(diffSec)
  const suffix = diffSec >= 0 ? '后' : '前'
  if (abs < 60) return `${abs}秒${suffix}`
  if (abs < 3600) return `${Math.round(abs / 60)}分钟${suffix}`
  if (abs < 86400) return `${Math.round(abs / 3600)}小时${suffix}`
  return `${Math.round(abs / 86400)}天${suffix}`
}

export function stageStatusMeta(status?: StageStatus | string | null): {
  label: string
  type: TagType
} {
  switch (status) {
    case 'running':
      return { label: '运行中', type: 'info' }
    case 'paused':
      return { label: '已暂停', type: 'warning' }
    case 'awaiting_human':
      return { label: '待人工处理', type: 'warning' }
    case 'completed':
      return { label: '已完成', type: 'success' }
    case 'failed':
      return { label: '失败', type: 'error' }
    case 'skipped':
      return { label: '已跳过', type: 'default' }
    case 'stopped':
      return { label: '已停止', type: 'default' }
    case 'pending':
    default:
      return { label: '待执行', type: 'default' }
  }
}

export function taskStatusMeta(status?: string | null): {
  label: string
  type: TagType
} {
  switch (status) {
    case 'starting':
      return { label: '启动中', type: 'info' }
    case 'running':
      return { label: '运行中', type: 'info' }
    case 'queued':
      return { label: '排队中', type: 'info' }
    case 'paused':
      return { label: '已暂停', type: 'warning' }
    case 'awaiting_human':
      return { label: '待人工介入', type: 'warning' }
    case 'completed':
    case 'succeeded':
      return { label: '已完成', type: 'success' }
    case 'failed':
    case 'error':
      return { label: '失败', type: 'error' }
    case 'stopped':
      return { label: '已停止', type: 'default' }
    case 'idle':
    case 'ready':
    case 'draft':
    default:
      return { label: '就绪', type: 'default' }
  }
}

export function formatScheduleSummary(schedule?: TaskSchedule | null): string {
  if (!schedule || !schedule.enabled || schedule.mode === 'manual') {
    return '手动运行'
  }
  switch (schedule.mode) {
    case 'once':
      return schedule.run_at ? `单次 · ${formatDateTime(schedule.run_at)}` : '单次 · 未设时间'
    case 'interval':
      return `每隔 ${schedule.interval_minutes || 60} 分钟`
    case 'daily':
      return `每日 ${schedule.daily_time || '08:00'} UTC`
    case 'cron':
      return `Cron · ${schedule.cron || '未设置'}`
    default:
      return '手动运行'
  }
}

export function filterLogs(
  logs: LogEntry[],
  opts: { level?: string; stage?: string; query?: string },
): LogEntry[] {
  const level = (opts.level || 'all').toLowerCase()
  const stage = opts.stage || 'all'
  const q = (opts.query || '').trim().toLowerCase()

  return logs.filter((entry) => {
    if (level !== 'all' && (entry.level || 'info').toLowerCase() !== level) {
      return false
    }
    if (stage !== 'all' && entry.stage !== stage) {
      return false
    }
    if (q) {
      const hay = `${entry.stage || ''} ${entry.level || ''} ${entry.message || ''}`.toLowerCase()
      if (!hay.includes(q)) return false
    }
    return true
  })
}

export function groupStagesByPhase(stages: StageMeta[]): Array<{
  phase: number
  title: string
  items: StageMeta[]
}> {
  const phaseTitles: Record<number, string> = {
    1: '阶段 1 · 身份与验证',
    2: '阶段 2 · 账号与账单地址',
    3: '阶段 3 · 支付卡与最终提交',
  }
  const map = new Map<number, StageMeta[]>()
  for (const s of stages) {
    const p = s.phase || 1
    if (!map.has(p)) map.set(p, [])
    map.get(p)!.push(s)
  }
  return Array.from(map.entries())
    .sort((a, b) => a[0] - b[0])
    .map(([phase, items]) => ({
      phase,
      title: phaseTitles[phase] || `阶段 ${phase}`,
      items,
    }))
}

export function cleanPhoneDigits(raw: string): string {
  return (raw || '').replace(/\D/g, '')
}

export function defaultProfile(catalog?: CatalogData | null): TaskProfile {
  const defaultCountry = catalog?.countries?.[0]?.name || 'United States'
  const cdef = catalog?.countries?.find((c) => c.name === defaultCountry)
  return {
    country: defaultCountry,
    account_type: 'Individual',
    first_name: '',
    last_name: '',
    alternate_name: '',
    email: '',
    password: '',
    account_name: '',
    home_region: catalog?.home_regions?.[0]?.name || 'US West (San Jose)',
    address_line1: '',
    address_line2: '',
    city: '',
    state_province: '',
    postal_code: '',
    county: '',
    phone: '',
    locale: cdef?.locale || 'en-US',
    timezone_id: cdef?.timezone || 'America/Los_Angeles',
  }
}

export function defaultOptions(): TaskOptions {
  return {
    auto_solve_captcha: true,
    auto_email_verify: true,
    auto_submit_payment: true,
    auto_start_trial: false,
  }
}

export function defaultSchedule(): TaskSchedule {
  return {
    enabled: false,
    mode: 'manual',
    run_at: null,
    interval_minutes: 60,
    daily_time: '08:00',
    cron: '0 */6 * * *',
    next_run_at: null,
    last_triggered_at: null,
    run_count: 0,
    max_runs: 0,
  }
}

export function isBlockedStatus(status?: string | null): boolean {
  return ['paused', 'awaiting_human', 'failed', 'error'].includes(status || '')
}

export function isActiveSessionStatus(status?: string | null): boolean {
  return ['starting', 'running', 'paused', 'awaiting_human'].includes(status || '')
}

export function shortProxyLabel(url?: string | null): string {
  const raw = (url || '').trim()
  if (!raw) return '直连'
  try {
    const u = new URL(raw.includes('://') ? raw : `http://${raw}`)
    if (u.port) return `:${u.port}`
    return u.hostname || raw
  } catch {
    const match = raw.match(/:(\d{2,5})(?:\/|$)/)
    return match ? `:${match[1]}` : raw
  }
}

const SHORT_STAGE_LABELS: Record<string, string> = {
  stage1_basic: '基础信息',
  stage1_captcha: '人机验证',
  stage1_email: '邮箱验证',
  stage2_account: '账号与区域',
  stage2_address: '账单地址',
  stage3_payment: '支付验证',
  stage3_submit: '提交试用',
}

export function shortStageLabel(stage: StageMeta | string | null | undefined): string {
  if (!stage) return ''
  if (typeof stage === 'string') {
    return SHORT_STAGE_LABELS[stage] || stage
  }
  if (SHORT_STAGE_LABELS[stage.id]) return SHORT_STAGE_LABELS[stage.id]
  if (stage.zh_label) {
    const idx = stage.zh_label.indexOf('·')
    return idx >= 0 ? stage.zh_label.slice(idx + 1).trim() : stage.zh_label
  }
  return stage.label || stage.id
}

export function formatBytes(bytes?: number | null): string {
  if (bytes === undefined || bytes === null || !Number.isFinite(bytes) || bytes < 0) return '—'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let value = bytes
  let idx = 0
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024
    idx += 1
  }
  return `${value >= 100 || idx === 0 ? value.toFixed(0) : value.toFixed(1)} ${units[idx]}`
}

/** Latency → tag type: green under 300 ms, amber under 800 ms, red above or failed. */
export function latencyType(ms?: number | null, ok = true): 'success' | 'warning' | 'error' {
  if (!ok || ms === undefined || ms === null) return 'error'
  if (ms < 300) return 'success'
  if (ms < 800) return 'warning'
  return 'error'
}

/** ISO country code → flag emoji ("US" → 🇺🇸); empty for anything else. */
export function countryFlag(code?: string | null): string {
  const cc = (code || '').trim().toUpperCase()
  if (!/^[A-Z]{2}$/.test(cc)) return ''
  return String.fromCodePoint(...[...cc].map((c) => 0x1f1e6 + c.charCodeAt(0) - 65))
}

/** 秒数 → 「3天4时」「5时12分」「42秒」这类紧凑时长。 */
export function formatUptime(seconds?: number | null): string {
  if (seconds === undefined || seconds === null || !Number.isFinite(seconds) || seconds < 0) return '—'
  const s = Math.floor(seconds)
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  if (d > 0) return `${d}天${h}时`
  if (h > 0) return `${h}时${m}分`
  if (m > 0) return `${m}分${s % 60}秒`
  return `${s}秒`
}
