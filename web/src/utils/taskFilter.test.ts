import { describe, expect, it } from 'vitest'
import type { TaskItem } from '@/types/api'
import { allTaskTags, filterTasksByDims, taskDimCounts, toggleTaskDim } from './taskFilter'

function task(id: string, tags: string[], region: string, email: string): TaskItem {
  return {
    id,
    name: id,
    tags,
    facets: { email, address: '', country: '', home_region: region, proxy: '', card_brand: 'visa' },
    status: 'draft',
    profile: {} as TaskItem['profile'],
    card_id: '',
    proxy_url: '',
    options: {} as TaskItem['options'],
  }
}

const tasks = [
  task('a', ['akn', '日区'], 'Japan Central (Osaka)', 'a@x.co'),
  task('b', ['gvm'], 'Japan Central (Osaka)', 'b@x.co'),
  task('c', [], 'US West (San Jose)', 'a@x.co'),
]

describe('task filters', () => {
  it('ORs values within a dimension and ANDs across dimensions', () => {
    expect(filterTasksByDims(tasks, { tag: ['akn', 'gvm'] }).map((t) => t.id)).toEqual(['a', 'b'])
    expect(filterTasksByDims(tasks, { tag: ['akn', 'gvm'], email: ['b@x.co'] }).map((t) => t.id)).toEqual(['b'])
    expect(filterTasksByDims(tasks, { tag: [''] }).map((t) => t.id)).toEqual(['c'])
  })

  it('ignores the excluded dimension when listing its own options', () => {
    expect(filterTasksByDims(tasks, { tag: ['gvm'] }, 'tag')).toHaveLength(3)
  })

  it('counts multi-tag tasks under every tag and lists tags by use', () => {
    expect(taskDimCounts(tasks, 'home_region')[0]).toEqual(['Japan Central (Osaka)', 2])
    expect(allTaskTags(tasks)).toEqual(['akn', 'gvm', '日区'])
  })

  it('toggles a value on and off', () => {
    const on = toggleTaskDim({}, 'tag', 'akn')
    expect(on).toEqual({ tag: ['akn'] })
    expect(toggleTaskDim(on, 'tag', 'akn')).toEqual({})
  })
})
