<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  NAlert,
  NCard,
  NDrawer,
  NDrawerContent,
  NEmpty,
  NSpace,
  NSpin,
  NTabPane,
  NTabs,
  NTag,
  NText,
  useMessage,
} from 'naive-ui'
import { tasksApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { ScreenshotMeta, TaskItem, TaskRun } from '@/types/api'
import { formatDateTime, formatDuration, taskStatusMeta } from '@/utils/format'
import LogTerminal from './LogTerminal.vue'
import ScreenshotLightbox from './ScreenshotLightbox.vue'

const props = defineProps<{
  show: boolean
  task: TaskItem | null
}>()

const emit = defineEmits<{
  (e: 'update:show', value: boolean): void
}>()

const message = useMessage()
const { state } = useAppState()

const loading = ref(false)
const runs = ref<TaskRun[]>([])
const selectedRunId = ref<string>('')
const lightboxOpen = ref(false)
const lightboxIndex = ref(0)

const activeRun = computed<TaskRun | null>(() => {
  if (!runs.value.length) return null
  return runs.value.find((r) => r.run_id === selectedRunId.value) || runs.value[0]
})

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
    if (visible && id) {
      fetchRuns(id)
    }
  },
)

function runDuration(run: TaskRun): string {
  if (!run.started_at || !run.finished_at) return '—'
  const diff = new Date(run.finished_at).getTime() - new Date(run.started_at).getTime()
  return formatDuration(diff)
}

function openScreenshotByIndex(idx: number) {
  lightboxIndex.value = idx
  lightboxOpen.value = true
}

function openScreenshotById(id: string) {
  const list: ScreenshotMeta[] = activeRun.value?.screenshots || []
  const idx = list.findIndex((s) => s.id === id)
  if (idx >= 0) {
    openScreenshotByIndex(idx)
  }
}
</script>

<template>
  <NDrawer
    :show="show"
    width="min(820px, 94vw)"
    placement="right"
    @update:show="(v) => emit('update:show', v)"
  >
    <NDrawerContent :title="`运行记录与历史日志 · ${task?.name || ''}`" closable>
      <NSpin :show="loading">
        <NEmpty v-if="!loading && runs.length === 0" description="该任务暂无历史运行记录" />

        <div v-else class="runs-layout">
          <div class="runs-list">
            <div
              v-for="run in runs"
              :key="run.run_id"
              class="run-item"
              :class="{ 'run-item--active': activeRun?.run_id === run.run_id }"
              @click="selectedRunId = run.run_id"
            >
              <NSpace justify="space-between" align="center" :size="6">
                <NTag :type="taskStatusMeta(run.status).type" size="tiny" :bordered="false">
                  {{ taskStatusMeta(run.status).label }}
                </NTag>
                <NText depth="3" class="mono" style="font-size: 11px">
                  {{ runDuration(run) }}
                </NText>
              </NSpace>
              <div class="mono" style="font-size: 11px; margin-top: 4px; opacity: 0.8">
                {{ formatDateTime(run.started_at) }}
              </div>
              <div v-if="run.blocker" style="font-size: 11px; color: #f0a020; margin-top: 3px">
                阻塞于 {{ run.blocker.stage }}
              </div>
            </div>
          </div>

          <div v-if="activeRun" class="run-detail">
            <NCard size="small" :bordered="true" style="margin-bottom: 12px">
              <NSpace justify="space-between" align="center" wrap>
                <NSpace align="center" :size="8">
                  <NTag :type="taskStatusMeta(activeRun.status).type" size="small">
                    {{ taskStatusMeta(activeRun.status).label }}
                  </NTag>
                  <NText class="mono" style="font-size: 12px">{{ activeRun.run_id }}</NText>
                </NSpace>
                <NText depth="3" class="mono" style="font-size: 12px">
                  {{ formatDateTime(activeRun.started_at) }} · 耗时 {{ runDuration(activeRun) }}
                </NText>
              </NSpace>
              <div v-if="activeRun.result_summary" style="margin-top: 6px; font-size: 13px">
                {{ activeRun.result_summary }}
              </div>
            </NCard>

            <NAlert
              v-if="activeRun.blocker || activeRun.error"
              type="warning"
              style="margin-bottom: 12px"
              :title="activeRun.blocker ? `阻塞阶段: ${activeRun.blocker.stage}` : '运行异常'"
            >
              <div class="mono" style="font-size: 12px">
                {{ activeRun.blocker?.reason || activeRun.error }}
              </div>
              <div v-if="activeRun.blocker?.hint" style="margin-top: 4px; font-size: 12px">
                建议：{{ activeRun.blocker.hint }}
              </div>
            </NAlert>

            <NTabs type="segment" size="small">
              <NTabPane name="logs" :tab="`英文执行日志 (${activeRun.logs?.length || 0})`">
                <LogTerminal
                  :logs="activeRun.logs || []"
                  :stages="state.stages"
                  height="420px"
                  @open-screenshot="openScreenshotById"
                />
              </NTabPane>

              <NTabPane name="shots" :tab="`关键步骤截图 (${activeRun.screenshots?.length || 0})`">
                <NEmpty
                  v-if="!activeRun.screenshots?.length"
                  description="该次运行未保存截图"
                  style="padding: 32px 0"
                />
                <div v-else class="screenshot-grid">
                  <div
                    v-for="(shot, idx) in activeRun.screenshots"
                    :key="shot.id"
                    class="screenshot-card"
                    @click="openScreenshotByIndex(idx)"
                  >
                    <img :src="shot.url" :alt="shot.caption || shot.label" class="screenshot-thumb" />
                    <div style="padding: 7px 9px">
                      <NSpace justify="space-between" align="center" :size="4">
                        <NTag size="tiny" type="info" :bordered="false" class="mono">
                          {{ shot.stage }}
                        </NTag>
                        <NText depth="3" class="mono" style="font-size: 10px">
                          {{ formatDateTime(shot.taken_at).slice(11) }}
                        </NText>
                      </NSpace>
                      <div style="font-size: 12px; margin-top: 4px; font-weight: 500">
                        {{ shot.caption || shot.label }}
                      </div>
                    </div>
                  </div>
                </div>
              </NTabPane>
            </NTabs>
          </div>
        </div>
      </NSpin>

      <ScreenshotLightbox
        v-model:show="lightboxOpen"
        v-model:index="lightboxIndex"
        :screenshots="activeRun?.screenshots || []"
      />
    </NDrawerContent>
  </NDrawer>
</template>

<style scoped>
.runs-layout {
  display: grid;
  grid-template-columns: 200px minmax(0, 1fr);
  gap: 14px;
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
  gap: 8px;
}

.run-item {
  border: 1px solid var(--sh-border-subtle);
  border-radius: 8px;
  padding: 9px 10px;
  cursor: pointer;
  transition: border-color 0.16s ease, background-color 0.16s ease;
}

.run-item:hover {
  border-color: rgba(24, 160, 88, 0.5);
}

.run-item--active {
  border-color: #18a058;
  background: rgba(24, 160, 88, 0.1);
}
</style>
