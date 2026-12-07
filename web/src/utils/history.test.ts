import { describe, expect, it } from 'vitest'
import type { RunSummary } from '@/types/api'
import {
  DONE_KEY,
  computeKpis,
  filterRuns,
  lastDaysRange,
  median,
  pivotRuns,
  previousRange,
  runEndStage,
  runOutcome,
  stageFunnel,
  timeBuckets,
  toggleDimValue,
  type HistoryFilter,
} from './history'

const STAGES = [
  'stage1_basic',
  'stage1_captcha',
  'stage1_email',
  'stage2_account',
  'stage2_address',
  'stage3_payment',
  'stage3_submit',
]

function run(over: Partial<RunSummary>): RunSummary {
  return {
    run_id: 'r',
    task_id: 't1',
    task_name: 'T1',
    task_exists: true,
    trigger: 'manual',
    start_stage: 'stage1_basic',
    status: 'completed',
    current_stage: '',
    completed_stages: [],
    blocker_stage: '',
    error: '',
    result_summary: '',
    started_at: '2026-12-01T10:00:00',
    finished_at: null,
    duration_ms: null,
    stage_ms: {},
    log_count: 0,
    screenshot_count: 0,
    preset_id: '',
    country: '',
    home_region: '',
    account_type: '',
    proxy: '',
    card_brand: '',
    ...over,
  }
}

function historyFilter(over: Partial<HistoryFilter> = {}): HistoryFilter {
  return { range: { from: null, to: null }, query: '', dims: {}, ...over }
}

describe('runOutcome', () => {
  it('maps completed and succeeded to completed', () => {
    expect(runOutcome('completed')).toBe('completed')
    expect(runOutcome('succeeded')).toBe('completed')
  })

  it('maps failed and error to failed', () => {
    expect(runOutcome('failed')).toBe('failed')
    expect(runOutcome('error')).toBe('failed')
  })

  it('maps stopped to stopped', () => {
    expect(runOutcome('stopped')).toBe('stopped')
  })

  it('maps in-progress and unknown statuses to active', () => {
    expect(runOutcome('running')).toBe('active')
    expect(runOutcome('paused')).toBe('active')
    expect(runOutcome('awaiting_human')).toBe('active')
    expect(runOutcome('queued')).toBe('active')
    expect(runOutcome('')).toBe('active')
    expect(runOutcome(undefined)).toBe('active')
  })
})

describe('runEndStage', () => {
  it('records a completed run as done', () => {
    expect(runEndStage(run({ status: 'completed' }))).toBe(DONE_KEY)
    expect(DONE_KEY).toBe('__done')
  })

  it('prefers blocker_stage over current_stage when the run failed', () => {
    expect(
      runEndStage(
        run({ status: 'failed', blocker_stage: 'stage1_captcha', current_stage: 'stage1_email' }),
      ),
    ).toBe('stage1_captcha')
  })

  it('falls back to current_stage when blocker_stage is empty', () => {
    expect(
      runEndStage(run({ status: 'failed', blocker_stage: '', current_stage: 'stage3_payment' })),
    ).toBe('stage3_payment')
  })
})

describe('filterRuns', () => {
  it('keeps runs inside a half-open local range and drops a missing start when a bound is set', () => {
    const runs = [
      run({ run_id: 'before', started_at: '2026-11-30T23:59:00' }),
      run({ run_id: 'start', started_at: '2026-12-01T00:00:00' }),
      run({ run_id: 'inside', started_at: '2026-12-02T23:59:00' }),
      run({ run_id: 'end', started_at: '2026-12-03T00:00:00' }),
    ]
    const range = {
      from: new Date(2026, 11, 1).getTime(),
      to: new Date(2026, 11, 3).getTime(),
    }

    expect(filterRuns(runs, historyFilter({ range })).map((item) => item.run_id)).toEqual(['start', 'inside'])
    expect(filterRuns(runs, historyFilter())).toHaveLength(4)
    expect(
      filterRuns(
        [run({ run_id: 'missing', started_at: null })],
        historyFilter({ range: { from: new Date(2026, 11, 1).getTime(), to: null } }),
      ),
    ).toEqual([])
  })

  it('filters by every selected dimension and treats an empty value list as no filter', () => {
    const runs = [
      run({ run_id: 'failed-scheduled', status: 'failed', trigger: 'scheduled' }),
      run({ run_id: 'failed-manual', status: 'failed', trigger: 'manual' }),
      run({ run_id: 'completed-scheduled', status: 'completed', trigger: 'scheduled' }),
    ]

    expect(
      filterRuns(runs, historyFilter({ dims: { outcome: ['failed'], trigger: ['scheduled'] } })).map(
        (item) => item.run_id,
      ),
    ).toEqual(['failed-scheduled'])
    expect(filterRuns(runs, historyFilter({ dims: { outcome: [] } }))).toEqual(runs)
  })

  it('requires every query word to match somewhere, ignoring case and extra spaces', () => {
    const matched = run({
      run_id: 'tokyo-declined',
      home_region: 'Japan East (Tokyo)',
      error: 'Card DECLINED',
    })
    const tokyoOnly = run({ run_id: 'tokyo-only', home_region: 'Tokyo' })

    expect(filterRuns([matched, tokyoOnly], historyFilter({ query: 'tokyo  declined' }))).toEqual([matched])
  })
})

describe('previousRange', () => {
  it('returns the equal span immediately before the range', () => {
    expect(previousRange({ from: 100, to: 300 })).toEqual({ from: -100, to: 100 })
  })

  it('returns null when either bound is missing', () => {
    expect(previousRange({ from: null, to: 300 })).toBeNull()
    expect(previousRange({ from: 100, to: null })).toBeNull()
  })
})

describe('median', () => {
  it('returns null for an empty list and the middle value otherwise', () => {
    expect(median([])).toBeNull()
    expect(median([5])).toBe(5)
    expect(median([3, 1, 2])).toBe(2)
    expect(median([4, 1, 3, 2])).toBe(2.5)
  })
})

describe('computeKpis', () => {
  it('counts outcomes, success rate, median successful duration, and runs that need a person', () => {
    const kpis = computeKpis([
      run({ status: 'completed', duration_ms: 1000 }),
      run({ status: 'completed', duration_ms: 3000 }),
      run({ status: 'completed', duration_ms: null }),
      run({ status: 'failed' }),
      run({ status: 'stopped' }),
      run({ status: 'awaiting_human' }),
      run({ status: 'paused' }),
    ])

    expect(kpis.total).toBe(7)
    expect(kpis.counts).toEqual({ completed: 3, failed: 1, stopped: 1, active: 2 })
    expect(kpis.successRate).toBe(3 / 5)
    expect(kpis.medianSuccessMs).toBe(2000)
    expect(kpis.needsHuman).toBe(2)
  })

  it('returns null rates when there are no runs', () => {
    const kpis = computeKpis([])
    expect(kpis.successRate).toBeNull()
    expect(kpis.medianSuccessMs).toBeNull()
  })
})

describe('timeBuckets', () => {
  it('fills every local day in the range, including empty days', () => {
    const result = timeBuckets(
      [
        run({ status: 'completed', started_at: '2026-12-01T09:00:00' }),
        run({ status: 'failed', started_at: '2026-12-01T23:00:00' }),
        run({ status: 'stopped', started_at: '2026-12-03T08:00:00' }),
      ],
      { from: new Date(2026, 11, 1).getTime(), to: new Date(2026, 11, 4).getTime() },
    )

    expect(result.granularity).toBe('day')
    expect(result.buckets.map((bucket) => bucket.key)).toEqual(['2026-12-01', '2026-12-02', '2026-12-03'])
    expect(result.buckets[0].counts).toEqual({ completed: 1, failed: 1, stopped: 0, active: 0 })
    expect(result.buckets[0].total).toBe(2)
    expect(result.buckets[1].total).toBe(0)
    expect(result.buckets[2].counts.stopped).toBe(1)
  })

  it('uses the data span when the range is open, and returns no buckets for no runs', () => {
    const result = timeBuckets(
      [
        run({ started_at: '2026-12-02T10:00:00' }),
        run({ started_at: '2026-12-04T10:00:00' }),
      ],
      { from: null, to: null },
    )

    expect(result.buckets.map((bucket) => bucket.key)).toEqual(['2026-12-02', '2026-12-03', '2026-12-04'])
    expect(timeBuckets([], { from: null, to: null }).buckets).toEqual([])
  })

  it('groups a span longer than 92 days into Monday weeks', () => {
    const runs = [
      run({ run_id: 'a', started_at: '2026-08-15T12:00:00' }),
      run({ run_id: 'b', started_at: '2026-10-01T12:00:00' }),
      run({ run_id: 'c', started_at: '2026-11-20T12:00:00' }),
    ]
    const result = timeBuckets(runs, {
      from: new Date(2026, 7, 1).getTime(),
      to: new Date(2026, 10, 29).getTime(),
    })

    expect(result.granularity).toBe('week')
    expect(result.buckets).toHaveLength(18)
    expect(result.buckets.every((bucket) => new Date(bucket.start).getDay() === 1)).toBe(true)
    expect(result.buckets.reduce((sum, bucket) => sum + bucket.total, 0)).toBe(runs.length)
  })
})

describe('pivotRuns', () => {
  it('orders trigger rows by volume and leaves an open group without a success rate', () => {
    const rows = pivotRuns(
      [
        run({ trigger: 'manual', status: 'completed', duration_ms: 1000 }),
        run({ trigger: 'manual', status: 'completed', duration_ms: 3000 }),
        run({ trigger: 'manual', status: 'failed' }),
        run({ trigger: 'scheduled', status: 'running' }),
      ],
      'trigger',
    )

    expect(rows.map((row) => row.key)).toEqual(['manual', 'scheduled'])
    expect(rows[0].total).toBe(3)
    expect(rows[0].successRate).toBe(2 / 3)
    expect(rows[0].medianMs).toBe(2000)
    expect(rows[1].successRate).toBeNull()
    expect(rows[1].medianMs).toBeNull()
  })

  it('orders weekdays from Monday and hours by clock time', () => {
    const byWeekday = pivotRuns(
      [
        run({ started_at: '2026-12-06T12:00:00' }),
        run({ started_at: '2026-12-07T12:00:00' }),
        run({ started_at: '2026-12-02T12:00:00' }),
      ],
      'weekday',
    )
    expect(byWeekday.map((row) => row.key)).toEqual(['1', '3', '0'])

    const byHour = pivotRuns(
      [
        run({ started_at: '2026-12-01T23:00:00' }),
        run({ started_at: '2026-12-01T02:00:00' }),
        run({ started_at: '2026-12-01T10:00:00' }),
      ],
      'hour',
    )
    expect(byHour.map((row) => row.key)).toEqual(['2', '10', '23'])
  })
})

describe('stageFunnel', () => {
  it('counts reach, pass, and where each run failed or stopped', () => {
    const rows = stageFunnel(
      [
        run({
          run_id: 'A',
          status: 'completed',
          start_stage: 'stage1_basic',
          stage_ms: { stage1_basic: 1000 },
        }),
        run({ run_id: 'B', status: 'failed', blocker_stage: 'stage1_email' }),
        run({ run_id: 'C', status: 'stopped', current_stage: 'stage1_captcha' }),
        run({
          run_id: 'D',
          status: 'failed',
          start_stage: 'stage2_account',
          blocker_stage: 'stage2_address',
        }),
        run({ run_id: 'unknown', status: 'failed', current_stage: 'bogus' }),
      ],
      STAGES,
    )
    const byStage = Object.fromEntries(rows.map((row) => [row.stage, row]))

    expect(byStage.stage1_basic).toMatchObject({ reached: 3, passed: 3, medianMs: 1000 })
    expect(byStage.stage1_captcha).toMatchObject({ reached: 3, passed: 2, stoppedHere: 1 })
    expect(byStage.stage1_email).toMatchObject({ reached: 2, passed: 1, failedHere: 1 })
    expect(byStage.stage2_account).toMatchObject({ reached: 2, passed: 2 })
    expect(byStage.stage2_address).toMatchObject({ reached: 2, passed: 1, failedHere: 1 })
    expect(byStage.stage3_submit).toMatchObject({ reached: 1, passed: 1 })
  })
})

describe('toggleDimValue', () => {
  it('adds a value, then removes the key instead of leaving an empty list', () => {
    const input: HistoryFilter['dims'] = {}
    const selected = toggleDimValue(input, 'trigger', 'manual')
    expect(selected).toEqual({ trigger: ['manual'] })
    expect(input).toEqual({})

    const cleared = toggleDimValue(selected, 'trigger', 'manual')
    expect(cleared).toEqual({})
    expect(selected).toEqual({ trigger: ['manual'] })
  })
})

describe('lastDaysRange', () => {
  it('covers the last 7 local days through the start of tomorrow', () => {
    expect(lastDaysRange(7, new Date(2026, 11, 7, 15, 30).getTime())).toEqual({
      from: new Date(2026, 11, 1).getTime(),
      to: new Date(2026, 11, 8).getTime(),
    })
  })
})
