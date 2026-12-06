import { describe, expect, it } from 'vitest'
import {
  cleanPhoneDigits,
  filterLogs,
  formatDuration,
  formatRelativeTime,
  formatScheduleSummary,
  groupStagesByPhase,
  isActiveSessionStatus,
  isBlockedStatus,
  shortProxyLabel,
  shortStageLabel,
  stageStatusMeta,
  taskStatusMeta,
} from './format'
import type { LogEntry, StageMeta, TaskSchedule } from '@/types/api'

describe('formatDuration', () => {
  it('handles missing or negative durations', () => {
    expect(formatDuration(null)).toBe('—')
    expect(formatDuration(undefined)).toBe('—')
    expect(formatDuration(-5)).toBe('—')
  })

  it('formats milliseconds, seconds, minutes, and hours cleanly', () => {
    expect(formatDuration(420)).toBe('420ms')
    expect(formatDuration(4230)).toBe('4.2s')
    expect(formatDuration(72000)).toBe('1m 12s')
    expect(formatDuration(3900000)).toBe('1h 5m')
  })
})

describe('status helpers', () => {
  it('maps stage statuses to labels and Naive tag types', () => {
    expect(stageStatusMeta('running')).toEqual({ label: '运行中', type: 'info' })
    expect(stageStatusMeta('awaiting_human')).toEqual({ label: '待人工处理', type: 'warning' })
    expect(stageStatusMeta('completed')).toEqual({ label: '已完成', type: 'success' })
    expect(stageStatusMeta('failed')).toEqual({ label: '失败', type: 'error' })
    expect(stageStatusMeta('skipped')).toEqual({ label: '已跳过', type: 'default' })
    expect(stageStatusMeta('pending')).toEqual({ label: '待执行', type: 'default' })
  })

  it('maps task statuses accurately', () => {
    expect(taskStatusMeta('queued')).toEqual({ label: '排队中', type: 'info' })
    expect(taskStatusMeta('awaiting_human')).toEqual({ label: '待人工介入', type: 'warning' })
    expect(taskStatusMeta('succeeded')).toEqual({ label: '已完成', type: 'success' })
    expect(taskStatusMeta('error')).toEqual({ label: '失败', type: 'error' })
    expect(isBlockedStatus('awaiting_human')).toBe(true)
    expect(isBlockedStatus('running')).toBe(false)
  })
})

describe('formatScheduleSummary', () => {
  it('returns manual when disabled or manual mode', () => {
    expect(formatScheduleSummary(null)).toBe('手动运行')
    expect(formatScheduleSummary({ enabled: false, mode: 'interval', interval_minutes: 30 })).toBe(
      '手动运行',
    )
    expect(formatScheduleSummary({ enabled: true, mode: 'manual' })).toBe('手动运行')
  })

  it('formats interval, daily, cron, and once schedules', () => {
    const interval: TaskSchedule = { enabled: true, mode: 'interval', interval_minutes: 45 }
    expect(formatScheduleSummary(interval)).toBe('每隔 45 分钟')

    const daily: TaskSchedule = { enabled: true, mode: 'daily', daily_time: '09:30' }
    expect(formatScheduleSummary(daily)).toBe('每日 09:30 UTC')

    const cron: TaskSchedule = { enabled: true, mode: 'cron', cron: '15 */4 * * *' }
    expect(formatScheduleSummary(cron)).toBe('Cron · 15 */4 * * *')

    const onceMissing: TaskSchedule = { enabled: true, mode: 'once', run_at: null }
    expect(formatScheduleSummary(onceMissing)).toBe('单次 · 未设时间')
  })
})

describe('filterLogs', () => {
  const sampleLogs: LogEntry[] = [
    { at: '2026-12-06T10:00:01Z', level: 'info', stage: 'stage1_basic', message: 'Opened signup page' },
    { at: '2026-12-06T10:00:05Z', level: 'warn', stage: 'stage1_captcha', message: 'Empty tile board, retrying' },
    { at: '2026-12-06T10:00:12Z', level: 'success', stage: 'stage1_captcha', message: 'Captcha solved', screenshot_id: 'sc-1' },
    { at: '2026-12-06T10:00:30Z', level: 'error', stage: 'stage3_payment', message: 'Payment card declined' },
  ]

  it('filters by level, stage, and search query', () => {
    expect(filterLogs(sampleLogs, { level: 'all', stage: 'all', query: '' })).toHaveLength(4)
    expect(filterLogs(sampleLogs, { level: 'error', stage: 'all', query: '' })).toHaveLength(1)
    expect(filterLogs(sampleLogs, { level: 'all', stage: 'stage1_captcha', query: '' })).toHaveLength(2)
    expect(filterLogs(sampleLogs, { level: 'all', stage: 'all', query: 'declined' })).toHaveLength(1)
    expect(
      filterLogs(sampleLogs, { level: 'success', stage: 'stage1_captcha', query: 'solved' }),
    ).toHaveLength(1)
  })
})

describe('groupStagesByPhase & helpers', () => {
  it('groups stages by phase in ascending order', () => {
    const stages: StageMeta[] = [
      { id: 'stage3_payment', phase: 3, label: 'Pay', zh_label: '支付' },
      { id: 'stage1_basic', phase: 1, label: 'Basic', zh_label: '基础' },
      { id: 'stage2_account', phase: 2, label: 'Account', zh_label: '账号' },
    ]
    const grouped = groupStagesByPhase(stages)
    expect(grouped.map((g) => g.phase)).toEqual([1, 2, 3])
    expect(grouped[0].items[0].id).toBe('stage1_basic')
  })

  it('strips non-digits from phone numbers', () => {
    expect(cleanPhoneDigits('+1 (415) 555-0199')).toBe('14155550199')
  })

  it('formats relative time accurately', () => {
    const now = new Date('2026-12-06T12:00:00Z').getTime()
    expect(formatRelativeTime('2026-12-06T12:05:00Z', now)).toBe('5分钟后')
    expect(formatRelativeTime('2026-12-06T11:59:30Z', now)).toBe('30秒前')
  })

  it('formats short proxy labels, active statuses, and concise stage labels', () => {
    expect(shortProxyLabel('')).toBe('直连')
    expect(shortProxyLabel('socks5://127.0.0.1:10808')).toBe(':10808')
    expect(shortProxyLabel('http://127.0.0.1:7890')).toBe(':7890')
    expect(isActiveSessionStatus('running')).toBe(true)
    expect(isActiveSessionStatus('awaiting_human')).toBe(true)
    expect(isActiveSessionStatus('stopped')).toBe(false)
    expect(shortStageLabel('stage1_basic')).toBe('基础信息')
    expect(shortStageLabel('stage3_payment')).toBe('支付验证')
  })
})
