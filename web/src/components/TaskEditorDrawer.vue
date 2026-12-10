<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import {
  NButton,
  NDrawer,
  NDrawerContent,
  NForm,
  NFormItem,
  NInput,
  NSelect,
  NSpace,
  useMessage,
  type SelectOption,
} from 'naive-ui'
import { tasksApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { TaskItem, TaskOptions, TaskProfile, TaskSchedule } from '@/types/api'
import { defaultOptions, defaultProfile, defaultSchedule } from '@/utils/format'
import { allTaskTags } from '@/utils/taskFilter'
import TwoFormFields from './TwoFormFields.vue'
import ScheduleFields from './ScheduleFields.vue'

const props = defineProps<{
  show: boolean
  task: TaskItem | null
}>()

const emit = defineEmits<{
  (e: 'update:show', value: boolean): void
  (e: 'saved', task: TaskItem): void
}>()

const message = useMessage()
const { state, applyStatePatch } = useAppState()

const saving = ref(false)
const chosenPresetId = ref<string | null>(null)

const form = reactive<{
  name: string
  tags: string[]
  preset_id: string
  card_id: string
  proxy_url: string
  browser_kernel: string
  address_id: string
  email_id: string
  phone_id: string
  profile: TaskProfile
  options: TaskOptions
  schedule: TaskSchedule
}>({
  name: '',
  tags: [],
  preset_id: '',
  card_id: '',
  proxy_url: '',
  browser_kernel: '',
  address_id: '',
  email_id: '',
  phone_id: '',
  profile: defaultProfile(),
  options: defaultOptions(),
  schedule: defaultSchedule(),
})

const isEdit = computed(() => Boolean(props.task?.id))

const tagSelectOptions = computed<SelectOption[]>(() =>
  allTaskTags(state.tasks).map((t) => ({ label: t, value: t })),
)

const presetOptions = computed<SelectOption[]>(() =>
  state.presets.map((p) => ({
    label: `${p.name} (${p.profile.email || p.profile.account_name})`,
    value: p.id,
  })),
)

watch(
  () => [props.show, props.task] as const,
  ([visible, task]) => {
    if (!visible) return
    chosenPresetId.value = null
    if (task) {
      form.name = task.name || ''
      form.tags = [...(task.tags || [])]
      form.preset_id = task.preset_id || ''
      form.card_id = task.card_id || ''
      form.proxy_url = task.proxy_url ?? ''
      form.browser_kernel = task.browser_kernel || ''
      form.address_id = ''
      form.email_id = ''
      form.phone_id = ''
      Object.assign(form.profile, defaultProfile(state.catalog), task.profile || {})
      Object.assign(form.options, defaultOptions(), task.options || {})
      Object.assign(form.schedule, defaultSchedule(), task.schedule || {})
    } else {
      form.name = ''
      form.tags = []
      form.preset_id = ''
      form.card_id = state.cards[0]?.id || ''
      form.proxy_url = state.features.default_proxy || ''
      form.browser_kernel = ''
      form.address_id = ''
      form.email_id = ''
      form.phone_id = ''
      Object.assign(form.profile, defaultProfile(state.catalog))
      Object.assign(form.options, defaultOptions())
      Object.assign(form.schedule, defaultSchedule())
    }
  },
  { immediate: true },
)

function applyPreset(presetId: string | null) {
  chosenPresetId.value = presetId
  if (!presetId) return
  const preset = state.presets.find((p) => p.id === presetId)
  if (!preset) return
  if (!form.name) form.name = preset.name
  form.preset_id = preset.id
  form.card_id = preset.card_id || ''
  form.proxy_url = preset.proxy_url ?? ''
  form.browser_kernel = preset.browser_kernel || ''
  form.address_id = preset.address_id || ''
  form.email_id = preset.email_id || ''
  form.phone_id = preset.phone_id || ''
  Object.assign(form.profile, defaultProfile(state.catalog), preset.profile || {})
  Object.assign(form.options, defaultOptions(), preset.options || {})
  message.success(`已套用预设：${preset.name}`)
}

async function handleSave() {
  saving.value = true
  try {
    const payload = {
      name: form.name.trim() || `${form.profile.account_name || '新任务'} · ${form.profile.home_region}`,
      tags: form.tags,
      preset_id: form.preset_id || undefined,
      profile: { ...form.profile },
      card_id: form.card_id,
      proxy_url: form.proxy_url,
      browser_kernel: form.browser_kernel,
      options: { ...form.options },
      schedule: { ...form.schedule },
    }
    const res =
      isEdit.value && props.task
        ? await tasksApi.update(props.task.id, payload)
        : await tasksApi.create(payload)
    if (res.state) applyStatePatch(res.state)
    message.success(isEdit.value ? '任务已更新' : '任务已创建')
    emit('saved', res.task)
    emit('update:show', false)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存任务失败')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <NDrawer
    :show="show"
    width="min(680px, 94vw)"
    placement="right"
    @update:show="(v) => emit('update:show', v)"
  >
    <NDrawerContent :title="isEdit ? `编辑任务 · ${task?.name}` : '新建任务'" closable>
      <NForm label-placement="top" size="small">
        <div class="form-grid-2">
          <NFormItem label="任务名称">
            <NInput v-model:value="form.name" placeholder="留空自动按账号名与区域生成" />
          </NFormItem>

          <NFormItem v-if="state.presets.length > 0" label="套用预设">
            <NSelect
              :value="chosenPresetId"
              :options="presetOptions"
              clearable
              filterable
              placeholder="选择预设快速填充"
              @update:value="applyPreset"
            />
          </NFormItem>

          <NFormItem label="标签" class="form-span-2">
            <NSelect
              v-model:value="form.tags"
              :options="tagSelectOptions"
              multiple
              filterable
              tag
              clearable
              :max-tag-count="4"
              placeholder="用于分类筛选，可输入新标签"
            />
          </NFormItem>
        </div>

        <TwoFormFields
          :profile="form.profile"
          :options="form.options"
          :card-id="form.card_id"
          :proxy-url="form.proxy_url"
          :browser-kernel="form.browser_kernel"
          :address-id="form.address_id"
          :email-id="form.email_id"
          :phone-id="form.phone_id"
          @update:card-id="(v) => (form.card_id = v)"
          @update:proxy-url="(v) => (form.proxy_url = v)"
          @update:browser-kernel="(v) => (form.browser_kernel = v)"
          @update:address-id="(v) => (form.address_id = v)"
          @update:email-id="(v) => (form.email_id = v)"
          @update:phone-id="(v) => (form.phone_id = v)"
        />

        <div class="sched-sec-head">定时调度</div>
        <ScheduleFields :schedule="form.schedule" />
      </NForm>

      <template #footer>
        <NSpace justify="end">
          <NButton @click="emit('update:show', false)">取消</NButton>
          <NButton type="primary" :loading="saving" @click="handleSave">
            {{ isEdit ? '保存更改' : '创建任务' }}
          </NButton>
        </NSpace>
      </template>
    </NDrawerContent>
  </NDrawer>
</template>

<style scoped>
.sched-sec-head {
  font-size: 12px;
  font-weight: 600;
  color: var(--sh-text-muted);
  margin: 14px 0 8px;
  padding-bottom: 5px;
  border-bottom: 1px solid var(--sh-border);
}
</style>
