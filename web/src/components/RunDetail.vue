<script setup lang="ts">
import { computed, ref } from 'vue'
import { NAlert, NEmpty, NTabPane, NTabs, NTag } from 'naive-ui'
import type { TaskRun } from '@/types/api'
import { formatDateTime, formatDuration, taskStatusMeta } from '@/utils/format'
import LogTerminal from './LogTerminal.vue'
import ScreenshotLightbox from './ScreenshotLightbox.vue'

/** 单次运行的详情：概要、阻塞原因、执行日志、关键截图。任务抽屉与执行记录页共用。 */
const props = defineProps<{
  run: TaskRun
  logHeight?: string
}>()

const lightboxOpen = ref(false)
const lightboxIndex = ref(0)

const status = computed(() => taskStatusMeta(props.run.status))

const duration = computed<string>(() => {
  const { started_at: start, finished_at: end } = props.run
  if (!start || !end) return '—'
  return formatDuration(new Date(end).getTime() - new Date(start).getTime())
})

function openScreenshotByIndex(idx: number) {
  lightboxIndex.value = idx
  lightboxOpen.value = true
}

function openScreenshotById(id: string) {
  const idx = (props.run.screenshots || []).findIndex((s) => s.id === id)
  if (idx >= 0) openScreenshotByIndex(idx)
}
</script>

<template>
  <div class="run-detail">
    <div class="run-head">
      <div class="run-head__main">
        <NTag :type="status.type" size="small" :bordered="false">{{ status.label }}</NTag>
        <span class="mono run-head__id">{{ run.run_id }}</span>
      </div>
      <span class="mono run-head__meta">{{ formatDateTime(run.started_at) }} · 耗时 {{ duration }}</span>
      <p v-if="run.result_summary" class="run-head__summary">{{ run.result_summary }}</p>
    </div>

    <NAlert
      v-if="run.blocker || run.error"
      type="warning"
      class="run-alert"
      :title="run.blocker ? `阻塞阶段：${run.blocker.stage}` : '运行异常'"
    >
      <div class="mono run-alert__text">{{ run.blocker?.reason || run.error }}</div>
      <div v-if="run.blocker?.hint" class="run-alert__hint">建议：{{ run.blocker.hint }}</div>
    </NAlert>

    <NTabs type="segment" size="small" animated>
      <NTabPane name="logs" :tab="`执行日志 (${run.logs?.length || 0})`">
        <LogTerminal
          :logs="run.logs || []"
          :height="logHeight || '420px'"
          @open-screenshot="openScreenshotById"
        />
      </NTabPane>

      <NTabPane name="shots" :tab="`关键截图 (${run.screenshots?.length || 0})`">
        <NEmpty v-if="!run.screenshots?.length" description="该次运行未保存截图" class="run-empty" />
        <div v-else class="screenshot-grid">
          <div
            v-for="(shot, idx) in run.screenshots"
            :key="shot.id"
            class="screenshot-card"
            @click="openScreenshotByIndex(idx)"
          >
            <img :src="shot.url" :alt="shot.caption || shot.label" class="screenshot-thumb" />
            <div class="shot-meta">
              <div class="shot-meta__row">
                <NTag size="tiny" type="info" :bordered="false" class="mono">{{ shot.stage }}</NTag>
                <span class="mono shot-meta__time">{{ formatDateTime(shot.taken_at).slice(11) }}</span>
              </div>
              <div class="shot-meta__caption">{{ shot.caption || shot.label }}</div>
            </div>
          </div>
        </div>
      </NTabPane>
    </NTabs>

    <ScreenshotLightbox v-model:show="lightboxOpen" v-model:index="lightboxIndex" :screenshots="run.screenshots || []" />
  </div>
</template>

<style scoped>
.run-detail {
  display: flex;
  flex-direction: column;
  gap: var(--sh-space-3);
  min-width: 0;
}

.run-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: var(--sh-space-2) var(--sh-space-4);
  padding: var(--sh-space-3) var(--sh-space-4);
  border: 1px solid var(--sh-border);
  border-radius: var(--sh-radius);
  background: var(--sh-surface-subtle);
}

.run-head__main {
  display: flex;
  align-items: center;
  gap: var(--sh-space-2);
  min-width: 0;
}

.run-head__id {
  font-size: 12px;
  color: var(--sh-text);
  overflow: hidden;
  text-overflow: ellipsis;
}

.run-head__meta {
  font-size: 12px;
  color: var(--sh-text-muted);
}

.run-head__summary {
  flex-basis: 100%;
  margin: 0;
  font-size: 13px;
  color: var(--sh-text);
}

.run-alert__text {
  font-size: 12px;
  white-space: pre-wrap;
  word-break: break-word;
}

.run-alert__hint {
  margin-top: var(--sh-space-1);
  font-size: 12px;
}

.run-empty {
  padding: var(--sh-space-8) 0;
}

.shot-meta {
  padding: var(--sh-space-2) 10px;
}

.shot-meta__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sh-space-1);
}

.shot-meta__time {
  font-size: 10.5px;
  color: var(--sh-text-muted);
}

.shot-meta__caption {
  margin-top: var(--sh-space-1);
  font-size: 12px;
  font-weight: 500;
}
</style>
