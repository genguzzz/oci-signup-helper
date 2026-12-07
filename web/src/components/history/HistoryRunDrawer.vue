<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { NAlert, NButton, NDrawer, NDrawerContent, NIcon, NSpin, NTag, NTooltip } from 'naive-ui'
import { ChevronDownOutline, ChevronUpOutline, OpenOutline } from '@vicons/ionicons5'
import { runsApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import { OUTCOME_META, useHistoryLabels } from '@/composables/useHistoryLabels'
import type { RunSummary, TaskRun } from '@/types/api'
import { formatDateTime, formatDuration } from '@/utils/format'
import { runEndStage, runOutcome } from '@/utils/history'
import RunDetail from '../RunDetail.vue'

const props = defineProps<{
  show: boolean
  run: RunSummary | null
  hasPrev: boolean
  hasNext: boolean
}>()

const emit = defineEmits<{
  (e: 'update:show', value: boolean): void
  (e: 'prev'): void
  (e: 'next'): void
}>()

const router = useRouter()
const { state } = useAppState()
const { dimValueLabel, stageLabel, triggerLabel } = useHistoryLabels()

const loading = ref(false)
const detail = ref<TaskRun | null>(null)
const loadError = ref('')
let requestSeq = 0

watch(
  () => [props.show, props.run?.task_id, props.run?.run_id] as const,
  async ([visible]) => {
    const run = props.run
    detail.value = null
    loadError.value = ''
    if (!visible || !run || !run.task_exists) return
    const seq = ++requestSeq
    loading.value = true
    try {
      const res = await runsApi.get(run.task_id, run.run_id)
      if (seq === requestSeq) detail.value = res
    } catch (err) {
      if (seq === requestSeq) loadError.value = err instanceof Error ? err.message : '加载运行详情失败'
    } finally {
      if (seq === requestSeq) loading.value = false
    }
  },
  { immediate: true },
)

const outcome = computed(() => (props.run ? OUTCOME_META[runOutcome(props.run.status)] : null))

const facts = computed<Array<{ label: string; value: string; mono?: boolean }>>(() => {
  const r = props.run
  if (!r) return []
  return [
    { label: '开始', value: formatDateTime(r.started_at), mono: true },
    { label: '耗时', value: formatDuration(r.duration_ms), mono: true },
    { label: '触发', value: triggerLabel(r.trigger) },
    { label: '起始阶段', value: stageLabel(r.start_stage) },
    { label: '终止阶段', value: stageLabel(runEndStage(r)) },
    { label: '主区域', value: r.home_region || '—' },
    { label: '国家', value: r.country || '—' },
    { label: '邮箱', value: r.email || '—', mono: Boolean(r.email) },
    { label: '账单地址', value: r.address || '—' },
    { label: '代理', value: dimValueLabel('proxy', r.proxy), mono: Boolean(r.proxy) },
    { label: '卡组织', value: dimValueLabel('card_brand', r.card_brand) },
    { label: '日志 / 截图', value: `${r.log_count} / ${r.screenshot_count}`, mono: true },
  ]
})

const stageTimes = computed(() => {
  const r = props.run
  if (!r) return []
  const max = Math.max(1, ...Object.values(r.stage_ms || {}))
  const end = runEndStage(r)
  return state.stages.map((s) => {
    const ms = r.stage_ms?.[s.id] ?? null
    const done = r.completed_stages.includes(s.id)
    let tone: 'done' | 'bad' | 'idle' = done ? 'done' : 'idle'
    if (!done && s.id === end && runOutcome(r.status) === 'failed') tone = 'bad'
    return { id: s.id, label: stageLabel(s.id), ms, width: ms ? (ms / max) * 100 : 0, tone }
  })
})

function openTask() {
  if (!props.run) return
  emit('update:show', false)
  router.push({ path: '/tasks', query: { q: props.run.task_name } })
}

function onKey(e: KeyboardEvent) {
  if (!props.show) return
  const target = e.target as HTMLElement | null
  if (target && ['INPUT', 'TEXTAREA', 'SELECT'].includes(target.tagName)) return
  if (e.key === 'j' && props.hasNext) emit('next')
  if (e.key === 'k' && props.hasPrev) emit('prev')
}

onMounted(() => window.addEventListener('keydown', onKey))
onBeforeUnmount(() => window.removeEventListener('keydown', onKey))
</script>

<template>
  <NDrawer
    :show="show"
    width="min(900px, 96vw)"
    placement="right"
    @update:show="(v) => emit('update:show', v)"
  >
    <NDrawerContent closable :native-scrollbar="false">
      <template #header>
        <div v-if="run" class="dh">
          <span class="dh__dot" :style="{ background: outcome?.color }" />
          <span class="dh__title">{{ run.task_name || run.task_id }}</span>
          <NTag v-if="!run.task_exists" size="tiny" :bordered="false">已归档</NTag>
        </div>
      </template>
      <template #header-extra>
        <div class="dh__nav">
          <NTooltip>
            <template #trigger>
              <NButton size="small" quaternary circle :disabled="!hasPrev" @click="emit('prev')">
                <template #icon><NIcon :component="ChevronUpOutline" /></template>
              </NButton>
            </template>
            上一条 (K)
          </NTooltip>
          <NTooltip>
            <template #trigger>
              <NButton size="small" quaternary circle :disabled="!hasNext" @click="emit('next')">
                <template #icon><NIcon :component="ChevronDownOutline" /></template>
              </NButton>
            </template>
            下一条 (J)
          </NTooltip>
          <NButton v-if="run?.task_exists" size="small" quaternary @click="openTask">
            <template #icon><NIcon :component="OpenOutline" /></template>
            打开任务
          </NButton>
        </div>
      </template>

      <div v-if="run" class="dbody">
        <dl class="facts">
          <div v-for="f in facts" :key="f.label" class="facts__item">
            <dt>{{ f.label }}</dt>
            <dd :class="{ mono: f.mono }">{{ f.value }}</dd>
          </div>
        </dl>

        <section class="stages">
          <h4 class="section-title">阶段耗时</h4>
          <div v-for="s in stageTimes" :key="s.id" class="stages__row" :class="`stages__row--${s.tone}`">
            <span class="stages__label">{{ s.label }}</span>
            <span class="stages__track"><span class="stages__bar" :style="{ width: `${s.width}%` }" /></span>
            <span class="stages__ms mono">{{ s.ms ? formatDuration(s.ms) : '—' }}</span>
          </div>
        </section>

        <NSpin v-if="run.task_exists" :show="loading">
          <NAlert v-if="loadError" type="error" :title="loadError" />
          <RunDetail v-else-if="detail" :run="detail" log-height="380px" />
          <div v-else class="dbody__placeholder" />
        </NSpin>
        <template v-else>
          <NAlert type="info" :bordered="false" title="日志与截图已不再保留">
            所属任务已删除，或该任务的运行次数超过保留上限，这里只保留了运行摘要。
          </NAlert>
          <NAlert v-if="run.error" type="warning" :bordered="false" title="错误信息">
            <span class="mono">{{ run.error }}</span>
          </NAlert>
        </template>
      </div>
    </NDrawerContent>
  </NDrawer>
</template>

<style scoped>
.dh {
  display: flex;
  align-items: center;
  gap: var(--sh-space-2);
  min-width: 0;
}

.dh__dot {
  width: 9px;
  height: 9px;
  border-radius: 999px;
  flex-shrink: 0;
}

.dh__title {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.dh__nav {
  display: flex;
  align-items: center;
  gap: 2px;
}

.dbody {
  display: flex;
  flex-direction: column;
  gap: var(--sh-space-4);
}

.dbody__placeholder {
  min-height: 200px;
}

.facts {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
  gap: var(--sh-space-3) var(--sh-space-4);
  margin: 0;
  padding: var(--sh-space-4);
  background: var(--sh-surface-subtle);
  border: 1px solid var(--sh-border);
  border-radius: var(--sh-radius);
}

.facts__item {
  min-width: 0;
}

.facts dt {
  font-size: 11px;
  color: var(--sh-text-muted);
}

.facts dd {
  margin: 2px 0 0;
  font-size: 13px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.stages {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.stages .section-title {
  margin-bottom: 2px;
}

.stages__row {
  display: grid;
  grid-template-columns: 88px minmax(0, 1fr) 64px;
  align-items: center;
  gap: var(--sh-space-3);
  font-size: 12.5px;
}

.stages__label {
  color: var(--sh-text-muted);
}

.stages__row--done .stages__label {
  color: var(--sh-text);
}

.stages__track {
  height: 6px;
  border-radius: 3px;
  background: var(--sh-surface-subtle);
}

.stages__bar {
  display: block;
  height: 100%;
  border-radius: 3px;
  background: var(--sh-neutral);
  transition: width var(--sh-dur-slow) var(--sh-ease);
}

.stages__row--done .stages__bar {
  background: var(--sh-ok);
}

.stages__row--bad .stages__bar {
  background: var(--sh-bad);
}

.stages__row--bad .stages__label {
  color: var(--sh-bad);
}

.stages__ms {
  text-align: right;
  font-size: 12px;
  color: var(--sh-text-muted);
}
</style>
