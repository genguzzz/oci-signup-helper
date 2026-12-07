<script setup lang="ts">
import { ref, watch } from 'vue'
import { NButton, NIcon, NText } from 'naive-ui'
import {
  AlertCircleOutline,
  CheckmarkOutline,
  ChevronDownOutline,
  CloseOutline,
  PlayForwardOutline,
  PlayOutline,
  RefreshOutline,
  SyncOutline,
} from '@vicons/ionicons5'
import type { Blocker, StageMeta, StageState } from '@/types/api'
import { formatDuration, shortStageLabel, stageStatusMeta } from '@/utils/format'

const props = defineProps<{
  stages: StageMeta[]
  stageStates: Record<string, StageState>
  currentStage?: string | null
  completedStages?: string[]
  blocker?: Blocker | null
  isRunningTask: boolean
  canStartFromStage: boolean
  busyAction?: string
}>()

const emit = defineEmits<{
  (e: 'retry', stageId: string): void
  (e: 'skip', stageId: string): void
  (e: 'run-from', stageId: string): void
}>()

const expandedId = ref<string>('')

function pickDefaultExpanded(): string {
  if (props.blocker?.stage) return props.blocker.stage
  if (props.currentStage) return props.currentStage
  const active = props.stages.find((s) => {
    const st = props.stageStates?.[s.id]?.status
    return st && ['running', 'paused', 'awaiting_human', 'failed'].includes(st)
  })
  return active?.id || props.stages[0]?.id || ''
}

watch(
  () => [props.currentStage, props.blocker?.stage] as const,
  ([cur, blk]) => {
    if (blk) {
      expandedId.value = blk
    } else if (cur) {
      expandedId.value = cur
    } else if (!expandedId.value) {
      expandedId.value = pickDefaultExpanded()
    }
  },
  { immediate: true },
)

function toggleExpand(stageId: string) {
  expandedId.value = expandedId.value === stageId ? '' : stageId
}

function getStageState(stageId: string): StageState {
  const existing = props.stageStates?.[stageId]
  // 任务已经不在跑了，残留的 running 阶段按已停止显示（旧数据或状态还没同步到时）
  if (existing) return existing.status === 'running' && !props.isRunningTask ? { ...existing, status: 'stopped' } : existing
  const isCompleted = props.completedStages?.includes(stageId)
  const isCurrent = props.currentStage === stageId
  return {
    id: stageId,
    // 只有任务真在跑时，当前阶段才算运行中；停止后的残留 current_stage 不算
    status: isCompleted ? 'completed' : isCurrent && props.isRunningTask ? 'running' : 'pending',
    attempts: 0,
    screenshot_ids: [],
  }
}

function effectiveTone(st: StageState, stageId: string): string {
  const hasBlocker = Boolean(st.blocker || (props.blocker && props.blocker.stage === stageId))
  if (st.status === 'failed') return 'failed'
  if (hasBlocker || st.status === 'awaiting_human' || st.status === 'paused') return 'blocked'
  if (st.status === 'running') return 'running'
  if (st.status === 'completed') return 'completed'
  if (st.status === 'skipped') return 'skipped'
  return 'pending'
}

function canSkip(status: string): boolean {
  return ['running', 'paused', 'awaiting_human', 'failed'].includes(status)
}
</script>

<template>
  <div class="stage-rail">
    <div
      v-for="(stage, idx) in stages"
      :key="stage.id"
      class="stage-row"
      :class="`stage-row--${effectiveTone(getStageState(stage.id), stage.id)}`"
    >
      <button type="button" class="stage-row-head" @click="toggleExpand(stage.id)">
        <span
          class="stage-circle"
          :class="`stage-circle--${effectiveTone(getStageState(stage.id), stage.id)}`"
        >
          <NIcon
            v-if="effectiveTone(getStageState(stage.id), stage.id) === 'completed'"
            :size="13"
            :component="CheckmarkOutline"
          />
          <NIcon
            v-else-if="effectiveTone(getStageState(stage.id), stage.id) === 'running'"
            :size="13"
            class="spin-icon"
            :component="SyncOutline"
          />
          <NIcon
            v-else-if="effectiveTone(getStageState(stage.id), stage.id) === 'failed'"
            :size="13"
            :component="CloseOutline"
          />
          <NIcon
            v-else-if="effectiveTone(getStageState(stage.id), stage.id) === 'blocked'"
            :size="13"
            :component="AlertCircleOutline"
          />
          <NIcon
            v-else-if="effectiveTone(getStageState(stage.id), stage.id) === 'skipped'"
            :size="12"
            :component="PlayForwardOutline"
          />
          <span v-else>{{ idx + 1 }}</span>
        </span>

        <div class="stage-label-col">
          <span class="stage-name">{{ shortStageLabel(stage) }}</span>
          <span
            v-if="getStageState(stage.id).duration_ms"
            class="stage-dur mono"
          >
            {{ formatDuration(getStageState(stage.id).duration_ms) }}
          </span>
        </div>

        <span
          class="stage-status-chip"
          :class="`stage-status-chip--${effectiveTone(getStageState(stage.id), stage.id)}`"
        >
          {{ stageStatusMeta(getStageState(stage.id).status).label }}
        </span>

        <NIcon
          :size="14"
          class="stage-chevron"
          :class="{ 'stage-chevron--open': expandedId === stage.id }"
          :component="ChevronDownOutline"
        />
      </button>

      <div v-if="expandedId === stage.id" class="stage-row-body">
        <div class="stage-meta-line">
          <NText depth="3" class="mono" style="font-size: 11px">{{ stage.id }}</NText>
          <NText v-if="getStageState(stage.id).attempts > 0" depth="3" style="font-size: 11px">
            尝试 {{ getStageState(stage.id).attempts }} 次
          </NText>
        </div>

        <div
          v-if="
            getStageState(stage.id).blocker?.reason ||
            (blocker && blocker.stage === stage.id && blocker.reason) ||
            getStageState(stage.id).last_error ||
            getStageState(stage.id).detail
          "
          class="stage-detail mono"
        >
          {{
            getStageState(stage.id).blocker?.reason ||
            (blocker && blocker.stage === stage.id ? blocker.reason : '') ||
            getStageState(stage.id).last_error ||
            getStageState(stage.id).detail
          }}
        </div>

        <div
          v-if="getStageState(stage.id).output && Object.keys(getStageState(stage.id).output || {}).length > 0"
          class="stage-output-chips mono"
        >
          <span
            v-for="(val, key) in getStageState(stage.id).output"
            :key="key"
            class="stage-output-chip"
          >
            {{ key }}={{ typeof val === 'object' ? JSON.stringify(val) : String(val) }}
          </span>
        </div>

        <div class="stage-actions">
          <NButton
            v-if="isRunningTask"
            size="tiny"
            secondary
            type="info"
            :loading="busyAction === `retry:${stage.id}`"
            @click="emit('retry', stage.id)"
          >
            <template #icon>
              <NIcon :component="RefreshOutline" />
            </template>
            重试
          </NButton>

          <NButton
            v-if="isRunningTask && canSkip(getStageState(stage.id).status)"
            size="tiny"
            secondary
            type="warning"
            :loading="busyAction === `skip:${stage.id}`"
            @click="emit('skip', stage.id)"
          >
            <template #icon>
              <NIcon :component="PlayForwardOutline" />
            </template>
            跳过
          </NButton>

          <NButton
            v-if="canStartFromStage"
            size="tiny"
            secondary
            type="primary"
            :loading="busyAction === `run:${stage.id}`"
            @click="emit('run-from', stage.id)"
          >
            <template #icon>
              <NIcon :component="PlayOutline" />
            </template>
            从此运行
          </NButton>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.stage-rail {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.stage-row {
  border: 1px solid var(--sh-border);
  border-radius: 8px;
  background: var(--sh-surface-subtle);
  transition: border-color var(--sh-dur) var(--sh-ease), background-color var(--sh-dur) var(--sh-ease);
  overflow: hidden;
}

.stage-row--running {
  border-color: color-mix(in srgb, var(--sh-info) 45%, transparent);
  background: color-mix(in srgb, var(--sh-info) 6%, transparent);
}

.stage-row--completed {
  border-color: color-mix(in srgb, var(--sh-ok) 30%, transparent);
}

.stage-row--blocked {
  border-color: color-mix(in srgb, var(--sh-warn) 55%, transparent);
  background: color-mix(in srgb, var(--sh-warn) 7%, transparent);
}

.stage-row--failed {
  border-color: color-mix(in srgb, var(--sh-bad) 50%, transparent);
  background: color-mix(in srgb, var(--sh-bad) 7%, transparent);
}

.stage-row-head {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 9px;
  padding: 10px 10px;
  border: 0;
  background: transparent;
  color: inherit;
  cursor: pointer;
  text-align: left;
}

.stage-row-head:hover {
  background: var(--sh-surface-hover);
}

.stage-circle {
  width: 24px;
  height: 24px;
  border-radius: 999px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: 11.5px;
  font-weight: 600;
  flex-shrink: 0;
  border: 1px solid var(--sh-border-strong);
  color: var(--sh-text-muted);
  background: var(--sh-surface);
}

.stage-circle--completed {
  background: color-mix(in srgb, var(--sh-ok) 15%, transparent);
  border-color: color-mix(in srgb, var(--sh-ok) 50%, transparent);
  color: var(--sh-ok);
}

.stage-circle--running {
  background: color-mix(in srgb, var(--sh-info) 15%, transparent);
  border-color: color-mix(in srgb, var(--sh-info) 55%, transparent);
  color: var(--sh-info);
}

.stage-circle--blocked {
  background: color-mix(in srgb, var(--sh-warn) 16%, transparent);
  border-color: color-mix(in srgb, var(--sh-warn) 55%, transparent);
  color: var(--sh-warn);
}

.stage-circle--failed {
  background: color-mix(in srgb, var(--sh-bad) 16%, transparent);
  border-color: color-mix(in srgb, var(--sh-bad) 55%, transparent);
  color: var(--sh-bad);
}

.stage-label-col {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: baseline;
  gap: 6px;
}

.stage-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--sh-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.stage-dur {
  font-size: 10.5px;
  color: var(--sh-text-muted);
  flex-shrink: 0;
}

.stage-status-chip {
  font-size: 11px;
  font-weight: 500;
  padding: 1px 6px;
  border-radius: 999px;
  color: var(--sh-text-muted);
  background: var(--sh-surface-hover);
  flex-shrink: 0;
}

.stage-status-chip--completed {
  color: var(--sh-ok);
  background: color-mix(in srgb, var(--sh-ok) 12%, transparent);
}

.stage-status-chip--running {
  color: var(--sh-info);
  background: color-mix(in srgb, var(--sh-info) 12%, transparent);
}

.stage-status-chip--blocked {
  color: var(--sh-warn);
  background: var(--sh-warn-soft);
}

.stage-status-chip--failed {
  color: var(--sh-bad);
  background: color-mix(in srgb, var(--sh-bad) 14%, transparent);
}

.stage-chevron {
  color: var(--sh-text-muted);
  transition: transform var(--sh-dur) var(--sh-ease);
  flex-shrink: 0;
}

.stage-chevron--open {
  transform: rotate(180deg);
}

.stage-row-body {
  padding: 0 10px 10px 43px;
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.stage-meta-line {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.stage-detail {
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--sh-text-muted);
  word-break: break-word;
}

.stage-output-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}

.stage-output-chip {
  font-size: 10.5px;
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--sh-surface-subtle);
  border: 1px solid var(--sh-border);
  color: var(--sh-text-muted);
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.stage-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.spin-icon {
  animation: stage-spin 1.3s linear infinite;
}

@keyframes stage-spin {
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}
</style>
