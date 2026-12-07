<script setup lang="ts">
import { computed } from 'vue'
import { NButton, NIcon, NTooltip } from 'naive-ui'
import {
  AlertCircleOutline,
  ImageOutline,
  LinkOutline,
  PlayForwardOutline,
  RefreshOutline,
} from '@vicons/ionicons5'
import type { Blocker, StageMeta } from '@/types/api'
import { shortStageLabel } from '@/utils/format'

const props = defineProps<{
  blocker: Blocker | null
  status: string
  currentStage?: string | null
  errorText?: string
  detailText?: string
  stages: StageMeta[]
  canControl: boolean
  busyAction?: string
}>()

const emit = defineEmits<{
  (e: 'retry-current'): void
  (e: 'resume-advance'): void
  (e: 'open-link'): void
  (e: 'zoom-screenshot', url: string, screenshotId?: string | null): void
}>()

const stageId = computed(() => props.blocker?.stage || props.currentStage || '')

const stageName = computed(() => {
  if (!stageId.value) return '当前阶段'
  const found = props.stages.find((s) => s.id === stageId.value)
  return shortStageLabel(found || stageId.value)
})

const reasonText = computed(
  () =>
    props.blocker?.reason ||
    props.errorText ||
    props.detailText ||
    'Automation paused and waiting for review.',
)

const isEmailStage = computed(() => {
  const hay = `${stageId.value} ${reasonText.value}`.toLowerCase()
  return stageId.value === 'stage1_email' || hay.includes('email') || hay.includes('verification link')
})

const isErrorTone = computed(() => ['failed', 'error'].includes(props.status))
</script>

<template>
  <div class="blocker-strip" :class="isErrorTone ? 'blocker-strip--err' : 'blocker-strip--warn'">
    <div class="blocker-left">
      <NIcon
        :size="15"
        :color="isErrorTone ? 'var(--sh-bad)' : 'var(--sh-warn)'"
        :component="AlertCircleOutline"
        style="flex-shrink: 0"
      />
      <span class="blocker-stage-pill">{{ stageName }}</span>
      <span v-if="blocker?.error_code" class="blocker-code-pill mono">{{ blocker.error_code }}</span>
      <NTooltip trigger="hover" :style="{ maxWidth: '460px' }">
        <template #trigger>
          <span class="blocker-reason mono">{{ reasonText }}</span>
        </template>
        <div class="mono" style="font-size: 12px">{{ reasonText }}</div>
        <div v-if="blocker?.hint" style="margin-top: 4px; font-size: 12px; opacity: 0.9">
          {{ blocker.hint }}
        </div>
      </NTooltip>
    </div>

    <div class="blocker-actions">
      <NTooltip v-if="blocker?.screenshot_url" trigger="hover">
        <template #trigger>
          <NButton
            size="tiny"
            quaternary
            @click="emit('zoom-screenshot', blocker.screenshot_url!, blocker.screenshot_id)"
          >
            <template #icon>
              <NIcon :size="15" :component="ImageOutline" />
            </template>
          </NButton>
        </template>
        查看阻塞截图
      </NTooltip>

      <NButton
        v-if="isEmailStage"
        size="tiny"
        secondary
        @click="emit('open-link')"
      >
        <template #icon>
          <NIcon :component="LinkOutline" />
        </template>
        链接
      </NButton>

      <NButton
        v-if="canControl"
        size="tiny"
        secondary
        type="warning"
        :loading="busyAction === 'retry'"
        @click="emit('retry-current')"
      >
        <template #icon>
          <NIcon :component="RefreshOutline" />
        </template>
        重试
      </NButton>

      <NButton
        v-if="canControl"
        size="tiny"
        type="primary"
        :loading="busyAction === 'resume'"
        @click="emit('resume-advance')"
      >
        <template #icon>
          <NIcon :component="PlayForwardOutline" />
        </template>
        继续
      </NButton>
    </div>
  </div>
</template>

<style scoped>
.blocker-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 6px 12px;
  border-bottom: 1px solid var(--sh-border);
  min-height: 38px;
  flex-shrink: 0;
}

.blocker-strip--warn {
  background: color-mix(in srgb, var(--sh-warn) 9%, transparent);
  border-bottom-color: color-mix(in srgb, var(--sh-warn) 25%, transparent);
}

.blocker-strip--err {
  background: color-mix(in srgb, var(--sh-bad) 9%, transparent);
  border-bottom-color: color-mix(in srgb, var(--sh-bad) 25%, transparent);
}

.blocker-left {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex: 1;
}

.blocker-stage-pill {
  font-size: 11.5px;
  font-weight: 600;
  padding: 1px 7px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--sh-warn) 16%, transparent);
  color: var(--sh-warn);
  flex-shrink: 0;
}

.blocker-strip--err .blocker-stage-pill {
  background: color-mix(in srgb, var(--sh-bad) 16%, transparent);
  color: var(--sh-bad);
}

.blocker-code-pill {
  font-size: 11.5px;
  font-weight: 800;
  padding: 1px 8px;
  border-radius: 5px;
  background: var(--sh-bad);
  color: #ffffff;
  letter-spacing: 0.04em;
  box-shadow: 0 0 8px color-mix(in srgb, var(--sh-bad) 45%, transparent);
  flex-shrink: 0;
}

.blocker-reason {
  font-size: 12px;
  color: var(--sh-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.blocker-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}
</style>
