<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { NButton, NDrawer, NDrawerContent, NEmpty, NSpin, NTag, useMessage } from 'naive-ui'
import { tasksApi } from '@/api/client'
import type { TaskItem, TaskRun } from '@/types/api'
import { formatDateTime, formatDuration, taskStatusMeta } from '@/utils/format'
import RunDetail from './RunDetail.vue'

const props = defineProps<{
  show: boolean
  task: TaskItem | null
}>()

const emit = defineEmits<{
  (e: 'update:show', value: boolean): void
}>()

const message = useMessage()
const router = useRouter()

const loading = ref(false)
const runs = ref<TaskRun[]>([])
const selectedRunId = ref<string>('')

const activeRun = computed<TaskRun | null>(
  () => runs.value.find((r) => r.run_id === selectedRunId.value) || runs.value[0] || null,
)

async function fetchRuns(taskId: string) {
  loading.value = true
  try {
    const res = await tasksApi.runs(taskId)
    runs.value = res.runs || []
    selectedRunId.value = runs.value[0]?.run_id || ''
  } catch (err) {
    message.error(err instanceof Error ? err.message : '加载运行历史失败')
    runs.value = []
  } finally {
    loading.value = false
  }
}

watch(
  () => [props.show, props.task?.id] as const,
  ([visible, id]) => {
    if (visible && id) fetchRuns(id)
  },
)

function runDuration(run: TaskRun): string {
  if (!run.started_at || !run.finished_at) return '—'
  return formatDuration(new Date(run.finished_at).getTime() - new Date(run.started_at).getTime())
}

function openAllHistory() {
  emit('update:show', false)
  router.push({ path: '/history', query: props.task ? { task: props.task.id } : {} })
}
</script>

<template>
  <NDrawer
    :show="show"
    width="min(860px, 94vw)"
    placement="right"
    @update:show="(v) => emit('update:show', v)"
  >
    <NDrawerContent :title="`运行记录 · ${task?.name || ''}`" closable>
      <template #header-extra>
        <NButton size="small" quaternary @click="openAllHistory">在执行记录中查看</NButton>
      </template>
      <NSpin :show="loading">
        <NEmpty v-if="!loading && runs.length === 0" description="该任务暂无历史运行记录" class="drawer-empty" />

        <div v-else class="runs-layout">
          <div class="runs-list">
            <button
              v-for="run in runs"
              :key="run.run_id"
              type="button"
              class="run-item"
              :class="{ 'run-item--active': activeRun?.run_id === run.run_id }"
              @click="selectedRunId = run.run_id"
            >
              <span class="run-item__row">
                <NTag :type="taskStatusMeta(run.status).type" size="tiny" :bordered="false">
                  {{ taskStatusMeta(run.status).label }}
                </NTag>
                <span class="mono run-item__dur">{{ runDuration(run) }}</span>
              </span>
              <span class="mono run-item__time">{{ formatDateTime(run.started_at) }}</span>
              <span v-if="run.blocker" class="run-item__blocker">阻塞于 {{ run.blocker.stage }}</span>
            </button>
          </div>

          <RunDetail v-if="activeRun" :run="activeRun" />
        </div>
      </NSpin>
    </NDrawerContent>
  </NDrawer>
</template>

<style scoped>
.drawer-empty {
  padding: 48px 0;
}

.runs-layout {
  display: grid;
  grid-template-columns: 200px minmax(0, 1fr);
  gap: var(--sh-space-4);
  align-items: start;
}

@media (max-width: 720px) {
  .runs-layout {
    grid-template-columns: minmax(0, 1fr);
  }
}

.runs-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.run-item {
  display: flex;
  flex-direction: column;
  gap: var(--sh-space-1);
  width: 100%;
  padding: 9px 10px;
  text-align: left;
  font: inherit;
  color: inherit;
  background: transparent;
  border: 1px solid var(--sh-border);
  border-radius: var(--sh-radius-sm);
  cursor: pointer;
  transition: border-color var(--sh-dur-fast) var(--sh-ease), background-color var(--sh-dur-fast) var(--sh-ease);
}

.run-item:hover {
  border-color: var(--sh-border-strong);
  background: var(--sh-surface-hover);
}

.run-item--active,
.run-item--active:hover {
  border-color: var(--sh-accent);
  background: var(--sh-accent-soft);
}

.run-item__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.run-item__dur,
.run-item__time {
  font-size: 11px;
  color: var(--sh-text-muted);
}

.run-item__blocker {
  font-size: 11px;
  color: var(--sh-warn);
}
</style>
