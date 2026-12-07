import { useAppState } from '@/composables/useAppState'
import type { HistoryDim, Outcome } from '@/utils/history'
import { DONE_KEY } from '@/utils/history'
import { shortStageLabel } from '@/utils/format'

export const OUTCOME_META: Record<Outcome, { label: string; color: string }> = {
  completed: { label: '成功', color: 'var(--sh-ok)' },
  failed: { label: '失败', color: 'var(--sh-bad)' },
  stopped: { label: '停止', color: 'var(--sh-neutral)' },
  active: { label: '进行中', color: 'var(--sh-info)' },
}

export const DIM_LABELS: Record<HistoryDim, string> = {
  outcome: '结果',
  tag: '标签',
  task: '任务',
  trigger: '触发方式',
  home_region: '主区域',
  country: '国家',
  email: '邮箱',
  address: '账单地址',
  proxy: '代理',
  end_stage: '终止阶段',
  card_brand: '卡组织',
  weekday: '星期',
  hour: '时段',
}

const TRIGGER_LABELS: Record<string, string> = {
  manual: '手动',
  scheduled: '定时',
  retry: '阶段重试',
}

const WEEKDAYS = ['周日', '周一', '周二', '周三', '周四', '周五', '周六']

/** 把维度取值翻译成界面文案；任务名需要从运行记录里带进来 */
export function useHistoryLabels() {
  const { state, proxyDisplayName } = useAppState()

  function triggerLabel(key: string): string {
    return TRIGGER_LABELS[key] || key || '手动'
  }

  function stageLabel(key: string): string {
    if (key === DONE_KEY) return '全部完成'
    if (!key) return '未开始'
    const meta = state.stages.find((s) => s.id === key)
    return shortStageLabel(meta || key)
  }

  function brandLabel(key: string): string {
    if (!key) return '未用卡'
    return state.catalog.card_brands.find((b) => b.id === key)?.label || key.toUpperCase()
  }

  function dimValueLabel(dim: HistoryDim, key: string, taskNames?: Map<string, string>): string {
    switch (dim) {
      case 'outcome':
        return OUTCOME_META[key as Outcome]?.label || key
      case 'tag':
        return key || '无标签'
      case 'task':
        return taskNames?.get(key) || key
      case 'trigger':
        return triggerLabel(key)
      case 'end_stage':
        return stageLabel(key)
      case 'proxy':
        // 与任务列表一致：优先显示代理池里的名字
        return proxyDisplayName(key)
      case 'card_brand':
        return brandLabel(key)
      case 'weekday':
        return WEEKDAYS[Number(key)] || key
      case 'hour':
        return key === '' ? '—' : `${key.padStart(2, '0')}:00`
      default:
        return key || '未填写'
    }
  }

  return { dimValueLabel, stageLabel, triggerLabel }
}
