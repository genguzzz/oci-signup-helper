import type { TaskItem } from '@/types/api'
import type { HistoryDim } from '@/utils/history'

/** 任务页可筛选的维度：与执行记录同名同口径（取值来自后端 facets） */
export type TaskDim = Extract<HistoryDim, 'tag' | 'home_region' | 'country' | 'email' | 'address' | 'proxy' | 'card_brand'>

export const TASK_DIMS: TaskDim[] = ['tag', 'home_region', 'country', 'email', 'address', 'proxy', 'card_brand']

export type TaskDims = Partial<Record<TaskDim, string[]>>

/** 任务在某维度上的取值；只有标签会有多个，没有值记为 '' */
export function taskDimKeys(task: TaskItem, dim: TaskDim): string[] {
  if (dim === 'tag') return task.tags?.length ? task.tags : ['']
  return [task.facets?.[dim] ?? '']
}

/** 同一维度内多选取「或」，不同维度之间取「且」；except 用于计算该维度自身的候选项 */
export function filterTasksByDims(tasks: TaskItem[], dims: TaskDims, except?: TaskDim): TaskItem[] {
  const active = (Object.entries(dims) as [TaskDim, string[] | undefined][]).filter(
    ([dim, values]) => dim !== except && values && values.length > 0,
  )
  if (!active.length) return tasks
  return tasks.filter((t) => active.every(([dim, values]) => taskDimKeys(t, dim).some((k) => values!.includes(k))))
}

/** 某维度每个取值有几个任务，按数量降序 */
export function taskDimCounts(tasks: TaskItem[], dim: TaskDim): [string, number][] {
  const counts = new Map<string, number>()
  for (const t of tasks) for (const k of taskDimKeys(t, dim)) counts.set(k, (counts.get(k) || 0) + 1)
  return [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
}

/** 所有任务用过的标签，按使用次数降序 */
export function allTaskTags(tasks: TaskItem[]): string[] {
  return taskDimCounts(tasks, 'tag')
    .map(([k]) => k)
    .filter(Boolean)
}

export function toggleTaskDim(dims: TaskDims, dim: TaskDim, value: string): TaskDims {
  const current = dims[dim] || []
  const next = current.includes(value) ? current.filter((v) => v !== value) : [...current, value]
  const out = { ...dims }
  if (next.length) out[dim] = next
  else delete out[dim]
  return out
}
