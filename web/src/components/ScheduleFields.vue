<script setup lang="ts">
import { computed } from 'vue'
import {
  NButton,
  NDatePicker,
  NFormItem,
  NInput,
  NInputNumber,
  NSelect,
  NSpace,
  NSwitch,
  NTag,
  NText,
} from 'naive-ui'
import type { ScheduleMode, TaskSchedule } from '@/types/api'

const props = defineProps<{
  schedule: TaskSchedule
}>()

const modeOptions: Array<{ label: string; value: ScheduleMode }> = [
  { label: '仅手动运行', value: 'manual' },
  { label: '单次定时 (once)', value: 'once' },
  { label: '固定间隔 (interval)', value: 'interval' },
  { label: '每日定时 (daily UTC)', value: 'daily' },
  { label: 'Cron 表达式 (UTC)', value: 'cron' },
]

const cronExamples = [
  { label: '每 6h', expr: '0 */6 * * *' },
  { label: '每 30m', expr: '*/30 * * * *' },
  { label: '工作日 02:30', expr: '30 2 * * 1-5' },
  { label: '每日 00:00', expr: '0 0 * * *' },
]

const runAtTimestamp = computed<number | null>({
  get() {
    if (!props.schedule.run_at) return null
    const t = new Date(props.schedule.run_at).getTime()
    return Number.isNaN(t) ? null : t
  },
  set(val: number | null) {
    props.schedule.run_at = val ? new Date(val).toISOString() : null
  },
})

function onModeChange(mode: ScheduleMode) {
  props.schedule.mode = mode
  props.schedule.enabled = mode !== 'manual'
}
</script>

<template>
  <div class="sched-fields">
    <div class="form-grid-2">
      <NFormItem label="调度模式">
        <NSelect :value="schedule.mode" :options="modeOptions" @update:value="onModeChange" />
      </NFormItem>

      <NFormItem label="启用定时">
        <NSpace align="center" :size="8">
          <NSwitch v-model:value="schedule.enabled" :disabled="schedule.mode === 'manual'" size="small" />
          <NText depth="3" style="font-size: 12px">
            {{ schedule.enabled && schedule.mode !== 'manual' ? '已启用' : '关闭' }}
          </NText>
        </NSpace>
      </NFormItem>
    </div>

    <NFormItem v-if="schedule.mode === 'once'" label="执行时间">
      <NDatePicker v-model:value="runAtTimestamp" type="datetime" clearable style="width: 100%" />
    </NFormItem>

    <NFormItem v-if="schedule.mode === 'interval'" label="间隔（分钟）">
      <NInputNumber
        v-model:value="schedule.interval_minutes"
        :min="1"
        :max="10080"
        style="width: 100%"
      >
        <template #suffix>分钟</template>
      </NInputNumber>
    </NFormItem>

    <NFormItem v-if="schedule.mode === 'daily'" label="每日时间 (HH:MM UTC)">
      <NInput v-model:value="schedule.daily_time" placeholder="08:00" />
    </NFormItem>

    <NFormItem v-if="schedule.mode === 'cron'" label="Cron 表达式 (5段 UTC)">
      <NSpace vertical :size="6" style="width: 100%">
        <NInput v-model:value="schedule.cron" class="mono" placeholder="0 */6 * * *" />
        <NSpace :size="6" wrap>
          <NButton
            v-for="ex in cronExamples"
            :key="ex.expr"
            size="tiny"
            secondary
            @click="schedule.cron = ex.expr"
          >
            {{ ex.label }}: <span class="mono" style="margin-left: 4px">{{ ex.expr }}</span>
          </NButton>
        </NSpace>
      </NSpace>
    </NFormItem>

    <NFormItem v-if="schedule.mode !== 'manual'" label="最大触发次数（0 = 不限）">
      <NSpace align="center" :size="10">
        <NInputNumber v-model:value="schedule.max_runs" :min="0" :max="9999" style="width: 160px" />
        <NTag v-if="schedule.run_count" size="small" :bordered="false">
          已触发 {{ schedule.run_count }} 次
        </NTag>
      </NSpace>
    </NFormItem>
  </div>
</template>
