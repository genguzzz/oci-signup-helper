<script setup lang="ts">
import { computed, h, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import {
  NButton,
  NCheckbox,
  NDropdown,
  NEmpty,
  NForm,
  NFormItem,
  NIcon,
  NInput,
  NModal,
  NPopover,
  NSelect,
  NSpace,
  NSwitch,
  NTag,
  NTooltip,
  useDialog,
  useMessage,
  type DropdownOption,
  type SelectOption,
} from 'naive-ui'
import {
  AddOutline,
  BookmarkOutline,
  CloseOutline,
  CopyOutline,
  CreateOutline,
  DesktopOutline,
  DocumentTextOutline,
  EllipsisHorizontalOutline,
  FilterOutline,
  LayersOutline,
  PlayOutline,
  SearchOutline,
  StopOutline,
  TimeOutline,
  TrashOutline,
} from '@vicons/ionicons5'
import { presetsApi, tasksApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import { DIM_LABELS, useHistoryLabels } from '@/composables/useHistoryLabels'
import {
  allTaskTags,
  filterTasksByDims,
  taskDimCounts,
  toggleTaskDim,
  type TaskDim,
  type TaskDims,
} from '@/utils/taskFilter'
import type { TaskItem, TaskSchedule } from '@/types/api'
import {
  defaultSchedule,
  formatScheduleSummary,
  isActiveSessionStatus,
  isBlockedStatus,
  shortStageLabel,
  taskStatusMeta,
} from '@/utils/format'
import TaskEditorDrawer from '@/components/TaskEditorDrawer.vue'
import RunHistoryDrawer from '@/components/RunHistoryDrawer.vue'
import ScheduleFields from '@/components/ScheduleFields.vue'

const router = useRouter()
const route = useRoute()
const message = useMessage()
const dialog = useDialog()
const {
  state,
  selectedTaskId,
  isAtSessionLimit,
  getSessionForTask,
  focusBrowserSession,
  applyStatePatch,
  proxyDisplayName,
} = useAppState()

const { dimValueLabel } = useHistoryLabels()

const statusTab = ref('all')

// 标签与维度筛选（口径同执行记录），记在本机
const DIMS_KEY = 'sh_task_dims'
// 选择器里用 ~ 表示空值（无标签、直连等）
const EMPTY_TOKEN = '~'
function loadDims(): TaskDims {
  try {
    const raw = JSON.parse(localStorage.getItem(DIMS_KEY) || '{}')
    return raw && typeof raw === 'object' ? (raw as TaskDims) : {}
  } catch {
    return {}
  }
}
const dims = ref<TaskDims>(loadDims())
watch(dims, (v) => localStorage.setItem(DIMS_KEY, JSON.stringify(v)), { deep: true })

const dimFilterCount = computed(() => Object.values(dims.value).flat().length)

// 工具栏空白处按宽度平铺最常用的维度，其余收进「更多」
const DIM_PRIORITY: TaskDim[] = ['email', 'home_region', 'tag', 'proxy', 'card_brand', 'country', 'address']
const DIM_SELECT_W = 168
const DIM_GAP = 8
const MORE_BTN_W = 84
const dimInlineEl = ref<HTMLElement | null>(null)
const inlineCount = ref(2)
let dimObserver: ResizeObserver | null = null

function fitInline(width: number) {
  const all = DIM_PRIORITY.length
  if (width >= all * DIM_SELECT_W + (all - 1) * DIM_GAP) {
    inlineCount.value = all
    return
  }
  inlineCount.value = Math.max(0, Math.floor((width - MORE_BTN_W) / (DIM_SELECT_W + DIM_GAP)))
}

onMounted(() => {
  if (!dimInlineEl.value || typeof ResizeObserver === 'undefined') return
  dimObserver = new ResizeObserver((entries) => fitInline(entries[0].contentRect.width))
  dimObserver.observe(dimInlineEl.value)
})
onBeforeUnmount(() => dimObserver?.disconnect())

const inlineDims = computed(() => DIM_PRIORITY.slice(0, inlineCount.value))
const moreDims = computed(() => DIM_PRIORITY.slice(inlineCount.value))
const moreFilterCount = computed(() => moreDims.value.reduce((n, d) => n + (dims.value[d]?.length || 0), 0))
const tagOptions = computed(() => allTaskTags(state.tasks))

function toggleDim(dim: TaskDim, value: string) {
  dims.value = toggleTaskDim(dims.value, dim, value)
}

function dimOptions(dim: TaskDim): SelectOption[] {
  const counts = new Map(taskDimCounts(filterTasksByDims(state.tasks, dims.value, dim), dim))
  for (const v of dims.value[dim] || []) if (!counts.has(v)) counts.set(v, 0)
  return [...counts.entries()].map(([key, n]) => ({
    label: `${dimValueLabel(dim, key)}  ·  ${n}`,
    value: key === '' ? EMPTY_TOKEN : key,
  }))
}

/** 平铺的下拉框很窄：选中值只显示纯文字并截断，不带「· 次数」 */
function dimTagRenderer(dim: TaskDim) {
  return ({ option, handleClose }: { option: SelectOption; handleClose: () => void }) => {
    const raw = String(option.value ?? '')
    const text = dimValueLabel(dim, raw === EMPTY_TOKEN ? '' : raw)
    return h(
      NTag,
      { size: 'small', closable: true, bordered: false, onClose: handleClose, class: 'dim-tag', title: text },
      { default: () => text },
    )
  }
}

function dimSelectValue(dim: TaskDim): string[] {
  return (dims.value[dim] || []).map((v) => (v === '' ? EMPTY_TOKEN : v))
}

function onDimSelect(dim: TaskDim, values: string[]) {
  const next = { ...dims.value }
  const clean = values.map((v) => (v === EMPTY_TOKEN ? '' : v))
  if (clean.length) next[dim] = clean
  else delete next[dim]
  dims.value = next
}

/** 收在「更多」里的已选条件，显示成可移除的小块（标签另有快捷按钮） */
const dimChips = computed(() =>
  moreDims.value.filter((d) => d !== 'tag').flatMap((dim) =>
    (dims.value[dim] || []).map((value) => ({
      id: `${dim}:${value}`,
      text: `${DIM_LABELS[dim]}：${dimValueLabel(dim, value)}`,
      clear: () => toggleDim(dim, value),
    })),
  ),
)

const dimFilteredTasks = computed(() => filterTasksByDims(state.tasks, dims.value))
// 执行记录页「打开任务」会带上 ?q=任务名
const search = ref(String(route.query.q || ''))
const editorOpen = ref(false)
const editingTask = ref<TaskItem | null>(null)
const historyOpen = ref(false)
const historyTask = ref<TaskItem | null>(null)

// From Preset modal
const fromPresetOpen = ref(false)
const fromPresetForm = reactive({
  presetId: '',
  name: '',
  autoStart: false,
})
const creatingFromPreset = ref(false)

// Schedule modal
const scheduleModalOpen = ref(false)
const scheduleTask = ref<TaskItem | null>(null)
const scheduleDraft = reactive<TaskSchedule>(defaultSchedule())
const savingSchedule = ref(false)

// Save as Preset modal
const toPresetOpen = ref(false)
const toPresetTask = ref<TaskItem | null>(null)
const toPresetForm = reactive({
  name: '',
  description: '',
  extract_resources: true,
})
const savingPreset = ref(false)

function effectiveStatus(task: TaskItem): string {
  const s = getSessionForTask(task.id)
  return s?.status || task.status || 'idle'
}

function isTaskActive(task: TaskItem): boolean {
  return isActiveSessionStatus(effectiveStatus(task))
}

const counts = computed(() => {
  const all = dimFilteredTasks.value
  return {
    all: all.length,
    running: all.filter((t) => isActiveSessionStatus(effectiveStatus(t)) || t.status === 'queued').length,
    scheduled: all.filter((t) => t.schedule?.enabled && t.schedule?.mode !== 'manual').length,
    blocked: all.filter((t) => isBlockedStatus(effectiveStatus(t)) || Boolean(t.blocker)).length,
    completed: all.filter((t) => ['completed', 'succeeded'].includes(effectiveStatus(t))).length,
  }
})

const filterPills = computed(() => [
  { key: 'all', label: '全部', count: counts.value.all },
  { key: 'running', label: '运行中', count: counts.value.running },
  { key: 'scheduled', label: '定时', count: counts.value.scheduled },
  { key: 'blocked', label: '阻塞', count: counts.value.blocked },
  { key: 'completed', label: '已完成', count: counts.value.completed },
])

const filteredTasks = computed(() => {
  const q = search.value.trim().toLowerCase()
  return dimFilteredTasks.value.filter((t) => {
    const st = effectiveStatus(t)
    if (statusTab.value === 'running' && !(isActiveSessionStatus(st) || st === 'queued')) {
      return false
    }
    if (statusTab.value === 'scheduled' && !(t.schedule?.enabled && t.schedule?.mode !== 'manual')) {
      return false
    }
    if (statusTab.value === 'blocked' && !(isBlockedStatus(st) || t.blocker)) {
      return false
    }
    if (statusTab.value === 'completed' && !['completed', 'succeeded'].includes(st)) {
      return false
    }
    if (q) {
      const hay = [
        t.name,
        t.profile?.email,
        t.profile?.account_name,
        t.profile?.home_region,
        t.profile?.first_name,
        t.profile?.last_name,
        ...(t.tags || []),
      ]
        .filter(Boolean)
        .join(' ')
        .toLowerCase()
      if (!hay.includes(q)) return false
    }
    return true
  })
})

const presetOptions = computed<SelectOption[]>(() =>
  state.presets.map((p) => ({
    label: `${p.name} · ${p.profile.email}`,
    value: p.id,
  })),
)

function cardLabel(cardId: string): string {
  if (!cardId) return '未绑卡'
  const c = state.cards.find((x) => x.id === cardId)
  return c ? `${c.brand_label || c.brand} ${c.masked}` : cardId
}

function compactScheduleText(schedule?: TaskSchedule | null): string {
  if (!schedule || !schedule.enabled || schedule.mode === 'manual') return '手动'
  if (schedule.mode === 'interval') return `每 ${schedule.interval_minutes || 60}m`
  if (schedule.mode === 'daily') return `每日 ${schedule.daily_time || '08:00'}`
  if (schedule.mode === 'cron') return schedule.cron || 'Cron'
  return formatScheduleSummary(schedule)
}

function renderIcon(comp: typeof CreateOutline) {
  return () => h(NIcon, null, { default: () => h(comp) })
}

function rowMenuOptions(task: TaskItem): DropdownOption[] {
  const active = isTaskActive(task)
  const opts: DropdownOption[] = [
    { key: 'edit', label: '编辑', icon: renderIcon(CreateOutline) },
    { key: 'schedule', label: '定时设置', icon: renderIcon(TimeOutline) },
    { key: 'to-preset', label: '存为预设', icon: renderIcon(BookmarkOutline) },
    { key: 'clone', label: '复制', icon: renderIcon(CopyOutline) },
  ]
  if (active) {
    opts.push({ type: 'divider', key: 'd1' })
    opts.push({ key: 'stop', label: '停止会话', icon: renderIcon(StopOutline) })
  }
  opts.push({ type: 'divider', key: 'd2' })
  opts.push({ key: 'delete', label: '删除', icon: renderIcon(TrashOutline) })
  return opts
}

function openCreate() {
  editingTask.value = null
  editorOpen.value = true
}

function openEdit(task: TaskItem) {
  editingTask.value = task
  editorOpen.value = true
}

function openHistory(task: TaskItem) {
  historyTask.value = task
  historyOpen.value = true
}

async function openLive(task: TaskItem) {
  selectedTaskId.value = task.id
  await focusBrowserSession(task.id)
  router.push('/live')
}

async function handleStart(task: TaskItem) {
  try {
    const res = await tasksApi.start(task.id)
    if (res.state) applyStatePatch(res.state)
    selectedTaskId.value = task.id
    await focusBrowserSession(task.id)
    message.success(`已启动：${task.name}`)
    router.push('/live')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '启动失败')
  }
}

async function handleStop(task: TaskItem) {
  try {
    const res = await tasksApi.stop(task.id)
    if (res.state) applyStatePatch(res.state)
    message.info(`已停止：${task.name}`)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '停止失败')
  }
}

async function handleClone(task: TaskItem) {
  try {
    const res = await tasksApi.clone(task.id)
    if (res.state) applyStatePatch(res.state)
    message.success(`已复制：${res.task.name}`)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '复制失败')
  }
}

function confirmDelete(task: TaskItem) {
  dialog.warning({
    title: '删除任务',
    content: `确认删除任务「${task.name}」？`,
    positiveText: '删除',
    negativeText: '取消',
    onPositiveClick: async () => {
      try {
        const res = await tasksApi.remove(task.id)
        if (res.state) applyStatePatch(res.state)
        message.success('任务已删除')
      } catch (err) {
        message.error(err instanceof Error ? err.message : '删除失败')
      }
    },
  })
}

function openScheduleModal(task: TaskItem) {
  scheduleTask.value = task
  Object.assign(scheduleDraft, defaultSchedule(), task.schedule || {})
  scheduleModalOpen.value = true
}

async function saveScheduleModal() {
  if (!scheduleTask.value) return
  savingSchedule.value = true
  try {
    const res = await tasksApi.schedule(scheduleTask.value.id, { ...scheduleDraft })
    if (res.state) applyStatePatch(res.state)
    message.success('定时配置已保存')
    scheduleModalOpen.value = false
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存失败')
  } finally {
    savingSchedule.value = false
  }
}

async function toggleScheduleEnabled(task: TaskItem, enabled: boolean) {
  const base = { ...defaultSchedule(), ...(task.schedule || {}) }
  if (enabled && base.mode === 'manual') {
    openScheduleModal(task)
    return
  }
  try {
    const res = await tasksApi.schedule(task.id, { ...base, enabled })
    if (res.state) applyStatePatch(res.state)
    message.success(enabled ? '已启用定时' : '已关闭定时')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '切换失败')
  }
}

function openToPresetModal(task: TaskItem) {
  toPresetTask.value = task
  toPresetForm.name = `${task.name} 预设`
  toPresetForm.description = ''
  toPresetForm.extract_resources = true
  toPresetOpen.value = true
}

async function confirmToPreset() {
  if (!toPresetTask.value) return
  savingPreset.value = true
  try {
    const res = await tasksApi.toPreset(toPresetTask.value.id, { ...toPresetForm })
    if (res.state) applyStatePatch(res.state)
    message.success(`已存为预设：${res.preset.name}`)
    toPresetOpen.value = false
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存预设失败')
  } finally {
    savingPreset.value = false
  }
}

function openFromPresetModal() {
  fromPresetForm.presetId = state.presets[0]?.id || ''
  fromPresetForm.name = ''
  fromPresetForm.autoStart = false
  fromPresetOpen.value = true
}

async function confirmFromPreset() {
  if (!fromPresetForm.presetId) {
    message.warning('请选择预设')
    return
  }
  creatingFromPreset.value = true
  try {
    const res = await presetsApi.createTask(fromPresetForm.presetId, {
      name: fromPresetForm.name.trim() || undefined,
      auto_start: fromPresetForm.autoStart,
    })
    if (res.state) applyStatePatch(res.state)
    message.success(`已创建任务：${res.task.name}`)
    fromPresetOpen.value = false
    if (fromPresetForm.autoStart) {
      selectedTaskId.value = res.task.id
      await focusBrowserSession(res.task.id)
      router.push('/live')
    }
  } catch (err) {
    message.error(err instanceof Error ? err.message : '创建任务失败')
  } finally {
    creatingFromPreset.value = false
  }
}

function handleRowMenu(key: string, task: TaskItem) {
  if (key === 'edit') openEdit(task)
  else if (key === 'schedule') openScheduleModal(task)
  else if (key === 'to-preset') openToPresetModal(task)
  else if (key === 'clone') handleClone(task)
  else if (key === 'stop') handleStop(task)
  else if (key === 'delete') confirmDelete(task)
}
</script>

<template>
  <div class="page-container">
    <!-- Compact Status Pills + Actions -->
    <div class="tasks-toolbar">
      <div class="pill-group">
        <button
          v-for="pill in filterPills"
          :key="pill.key"
          type="button"
          class="filter-pill"
          :class="{ 'filter-pill--active': statusTab === pill.key }"
          @click="statusTab = pill.key"
        >
          <span>{{ pill.label }}</span>
          <span class="filter-count mono">{{ pill.count }}</span>
        </button>
      </div>

      <div ref="dimInlineEl" class="dim-inline">
        <NSelect
          v-for="dim in inlineDims"
          :key="dim"
          class="dim-inline__select"
          size="small"
          multiple
          filterable
          clearable
          :max-tag-count="1"
          :render-tag="dimTagRenderer(dim)"
          :placeholder="DIM_LABELS[dim]"
          :options="dimOptions(dim)"
          :value="dimSelectValue(dim)"
          :consistent-menu-width="false"
          @update:value="(v: string[]) => onDimSelect(dim, v)"
        />
        <NPopover v-if="moreDims.length" trigger="click" placement="bottom-end" :show-arrow="false">
          <template #trigger>
            <NButton size="small" secondary :type="moreFilterCount ? 'primary' : 'default'" class="dim-inline__more">
              <template #icon>
                <NIcon :component="FilterOutline" />
              </template>
              {{ inlineDims.length ? '更多' : '筛选' }}<span v-if="moreFilterCount" class="mono">&nbsp;{{ moreFilterCount }}</span>
            </NButton>
          </template>
          <div class="dim-grid">
            <label v-for="dim in moreDims" :key="dim" class="dim-grid__item">
              <span>{{ DIM_LABELS[dim] }}</span>
              <NSelect
                size="small"
                multiple
                filterable
                clearable
                max-tag-count="responsive"
                placeholder="不限"
                :consistent-menu-width="false"
                :options="dimOptions(dim)"
                :value="dimSelectValue(dim)"
                @update:value="(v: string[]) => onDimSelect(dim, v)"
              />
            </label>
          </div>
        </NPopover>
      </div>

      <NSpace :size="8" align="center" wrap>
        <NInput
          v-model:value="search"
          size="small"
          clearable
          placeholder="搜索任务 / 邮箱 / 区域..."
          style="width: 210px"
        >
          <template #prefix>
            <NIcon :component="SearchOutline" />
          </template>
        </NInput>

        <NButton
          size="small"
          secondary
          :disabled="state.presets.length === 0"
          @click="openFromPresetModal"
        >
          <template #icon>
            <NIcon :component="LayersOutline" />
          </template>
          从预设创建
        </NButton>

        <NButton size="small" type="primary" @click="openCreate">
          <template #icon>
            <NIcon :component="AddOutline" />
          </template>
          新建任务
        </NButton>
      </NSpace>
    </div>

    <!-- 标签快捷筛选 + 收在「更多」里的已选条件 -->
    <div v-if="tagOptions.length || dimChips.length || dimFilterCount" class="tag-bar">
      <button
        v-for="tag in tagOptions"
        :key="tag"
        type="button"
        class="tag-pill"
        :class="{ 'tag-pill--on': dims.tag?.includes(tag) }"
        @click="toggleDim('tag', tag)"
      >
        # {{ tag }}
      </button>
      <span v-for="chip in dimChips" :key="chip.id" class="dim-chip">
        {{ chip.text }}
        <button type="button" class="dim-chip__x" :aria-label="`移除 ${chip.text}`" @click="chip.clear()">
          <NIcon :component="CloseOutline" :size="12" />
        </button>
      </span>
      <button v-if="dimFilterCount" type="button" class="tag-bar__clear" @click="dims = {}">清除筛选</button>
    </div>

    <!-- Clean Task List -->
    <div v-if="filteredTasks.length === 0" class="sh-panel empty-box">
      <NEmpty :description="dimFilterCount ? '没有符合筛选条件的任务' : '暂无匹配的任务'">
        <template #extra>
          <NButton v-if="dimFilterCount" size="small" @click="dims = {}">清除筛选</NButton>
          <NButton v-else type="primary" size="small" @click="openCreate">新建任务</NButton>
        </template>
      </NEmpty>
    </div>

    <TransitionGroup v-else name="list" tag="div" class="row-list">
      <div v-for="task in filteredTasks" :key="task.id" class="row-list-item task-item">
        <div class="task-main">
          <!-- Line 1: Name + Status + Stage/Blocker + Schedule pill -->
          <div class="task-line-1">
            <span class="task-name">{{ task.name }}</span>

            <button
              v-for="tag in task.tags || []"
              :key="tag"
              type="button"
              class="task-tag"
              :class="{ 'task-tag--on': dims.tag?.includes(tag) }"
              :title="`按标签 ${tag} 筛选`"
              @click="toggleDim('tag', tag)"
            >
              # {{ tag }}
            </button>

            <NTag :type="taskStatusMeta(effectiveStatus(task)).type" size="tiny" round :bordered="false">
              {{ taskStatusMeta(effectiveStatus(task)).label }}
            </NTag>

            <NTag
              v-if="getSessionForTask(task.id)?.current_stage || task.current_stage"
              size="tiny"
              :bordered="false"
            >
              {{ shortStageLabel(getSessionForTask(task.id)?.current_stage || task.current_stage) }}
            </NTag>

            <span
              v-if="getSessionForTask(task.id)?.blocker || task.blocker"
              class="blocker-dot-pill"
            >
              <span class="pulse-dot pulse-dot--warn" />
              <span>阻塞</span>
            </span>

            <div class="sched-inline">
              <NSwitch
                :value="Boolean(task.schedule?.enabled && task.schedule?.mode !== 'manual')"
                size="small"
                @update:value="(v) => toggleScheduleEnabled(task, v)"
              />
              <span
                class="sched-label"
                :class="{ 'sched-label--on': task.schedule?.enabled && task.schedule?.mode !== 'manual' }"
                @click="openScheduleModal(task)"
              >
                {{ compactScheduleText(task.schedule) }}
              </span>
            </div>
          </div>

          <!-- Line 2: Compact muted metadata -->
          <div class="task-line-2">
            <span class="mono">{{ task.profile.email || '—' }}</span>
            <span class="sep">·</span>
            <span>{{ task.profile.home_region || '—' }}</span>
            <span class="sep">·</span>
            <span>{{ cardLabel(task.card_id) }}</span>
            <span class="sep">·</span>
            <span>{{ proxyDisplayName(task.proxy_url) }}</span>
          </div>
        </div>

        <!-- Right side: ONLY 2 visible buttons + overflow -->
        <div class="task-actions">
          <NButton
            v-if="isTaskActive(task)"
            size="small"
            type="info"
            secondary
            @click="openLive(task)"
          >
            <template #icon>
              <NIcon :component="DesktopOutline" />
            </template>
            查看
          </NButton>

          <NButton
            v-else
            size="small"
            type="primary"
            :disabled="isAtSessionLimit"
            @click="handleStart(task)"
          >
            <template #icon>
              <NIcon :component="PlayOutline" />
            </template>
            启动
          </NButton>

          <NTooltip trigger="hover">
            <template #trigger>
              <NButton size="small" quaternary circle @click="openHistory(task)">
                <template #icon>
                  <NIcon :component="DocumentTextOutline" />
                </template>
              </NButton>
            </template>
            运行记录
          </NTooltip>

          <NDropdown
            trigger="click"
            placement="bottom-end"
            :options="rowMenuOptions(task)"
            @select="(k) => handleRowMenu(String(k), task)"
          >
            <NButton size="small" quaternary circle>
              <template #icon>
                <NIcon :component="EllipsisHorizontalOutline" />
              </template>
            </NButton>
          </NDropdown>
        </div>
      </div>
    </TransitionGroup>

    <!-- Drawers -->
    <TaskEditorDrawer v-model:show="editorOpen" :task="editingTask" />
    <RunHistoryDrawer v-model:show="historyOpen" :task="historyTask" />

    <!-- Schedule Modal -->
    <NModal
      v-model:show="scheduleModalOpen"
      preset="card"
      :title="`定时设置 · ${scheduleTask?.name || ''}`"
      style="width: min(520px, 94vw)"
    >
      <NForm label-placement="top" size="small">
        <ScheduleFields :schedule="scheduleDraft" />
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="scheduleModalOpen = false">取消</NButton>
          <NButton type="primary" :loading="savingSchedule" @click="saveScheduleModal">保存</NButton>
        </NSpace>
      </template>
    </NModal>

    <!-- From Preset Modal -->
    <NModal
      v-model:show="fromPresetOpen"
      preset="card"
      title="从预设创建任务"
      style="width: min(460px, 94vw)"
    >
      <NForm label-placement="top" size="small">
        <NFormItem label="选择预设">
          <NSelect
            v-model:value="fromPresetForm.presetId"
            :options="presetOptions"
            filterable
            placeholder="请选择预设"
          />
        </NFormItem>
        <NFormItem label="任务名称">
          <NInput v-model:value="fromPresetForm.name" placeholder="留空沿用预设名称" />
        </NFormItem>
        <NFormItem>
          <NCheckbox v-model:checked="fromPresetForm.autoStart">创建后立即启动</NCheckbox>
        </NFormItem>
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="fromPresetOpen = false">取消</NButton>
          <NButton type="primary" :loading="creatingFromPreset" @click="confirmFromPreset">创建</NButton>
        </NSpace>
      </template>
    </NModal>

    <!-- Save as Preset Modal -->
    <NModal
      v-model:show="toPresetOpen"
      preset="card"
      title="存为预设"
      style="width: min(460px, 94vw)"
    >
      <NForm label-placement="top" size="small">
        <NFormItem label="预设名称">
          <NInput v-model:value="toPresetForm.name" placeholder="输入预设名称" />
        </NFormItem>
        <NFormItem label="备注">
          <NInput v-model:value="toPresetForm.description" placeholder="可选说明" />
        </NFormItem>
        <NFormItem>
          <NCheckbox v-model:checked="toPresetForm.extract_resources">
            同时保存地址、邮箱和手机号到资料库
          </NCheckbox>
        </NFormItem>
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="toPresetOpen = false">取消</NButton>
          <NButton type="primary" :loading="savingPreset" @click="confirmToPreset">保存</NButton>
        </NSpace>
      </template>
    </NModal>
  </div>
</template>

<style scoped>
.tasks-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 14px;
}

.pill-group {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex-wrap: wrap;
}

.filter-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--sh-border);
  background: var(--sh-surface);
  color: var(--sh-text-muted);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: all var(--sh-dur-fast) var(--sh-ease);
}

.filter-pill:hover {
  border-color: var(--sh-border-strong);
  color: var(--sh-text);
}

.filter-pill--active {
  border-color: color-mix(in srgb, var(--sh-ok) 50%, transparent);
  background: var(--sh-accent-soft);
  color: var(--sh-text);
}

.filter-count {
  font-size: 11px;
  opacity: 0.75;
}

.dim-grid {
  display: grid;
  grid-template-columns: repeat(2, 240px);
  gap: var(--sh-space-3) var(--sh-space-4);
  padding: var(--sh-space-2) var(--sh-space-1);
}

.dim-grid__item {
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
  color: var(--sh-text-muted);
}

.dim-inline {
  display: flex;
  flex: 1 1 0;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  min-width: 84px;
}

.dim-inline__select {
  flex: 0 0 168px;
  width: 168px;
}

.dim-inline__more {
  flex-shrink: 0;
}

/* 始终一行：已选值可收缩截断，搜索输入接在同一行，聚焦时高度不变 */
.dim-inline :deep(.n-base-selection-tags) {
  flex-wrap: nowrap;
  overflow: hidden;
}

.dim-inline :deep(.n-base-selection-tag-wrapper) {
  flex: 0 1 auto;
  min-width: 0;
}

.dim-inline :deep(.n-base-selection-input-tag) {
  flex: 1 0 16px;
  min-width: 16px;
}

.dim-inline :deep(.dim-tag) {
  max-width: 100%;
}

.dim-inline :deep(.dim-tag .n-tag__content) {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.tag-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-bottom: var(--sh-space-3);
}

.tag-pill,
.task-tag {
  height: 24px;
  padding: 0 10px;
  font: inherit;
  font-size: 12px;
  color: var(--sh-text-muted);
  background: var(--sh-surface-subtle);
  border: 1px solid var(--sh-border);
  border-radius: 999px;
  cursor: pointer;
  transition: background-color var(--sh-dur-fast) var(--sh-ease), color var(--sh-dur-fast) var(--sh-ease),
    border-color var(--sh-dur-fast) var(--sh-ease);
}

.tag-pill:hover,
.task-tag:hover {
  color: var(--sh-text);
}

.tag-pill--on,
.task-tag--on {
  color: var(--sh-text);
  background: var(--sh-accent-soft);
  border-color: transparent;
}

.task-tag {
  height: 20px;
  padding: 0 8px;
  font-size: 11.5px;
}

.dim-chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 24px;
  padding: 0 4px 0 10px;
  font-size: 12px;
  color: var(--sh-text);
  background: var(--sh-accent-soft);
  border-radius: 999px;
}

.dim-chip__x {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  padding: 0;
  color: var(--sh-text-muted);
  background: transparent;
  border: 0;
  border-radius: 999px;
  cursor: pointer;
}

.dim-chip__x:hover {
  color: var(--sh-text);
  background: var(--sh-surface-hover);
}

.tag-bar__clear {
  padding: 0 6px;
  font: inherit;
  font-size: 12px;
  color: var(--sh-text-muted);
  background: transparent;
  border: 0;
  cursor: pointer;
}

.tag-bar__clear:hover {
  color: var(--sh-bad);
}

@media (max-width: 768px) {
  .dim-grid {
    grid-template-columns: minmax(0, 1fr);
    width: min(320px, calc(100vw - 48px));
    max-height: 60vh;
    overflow-y: auto;
  }
}

.empty-box {
  padding: 64px 20px;
}

.task-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
}

.task-main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.task-line-1 {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.task-name {
  font-size: 14px;
  font-weight: 600;
  color: var(--sh-text);
}

.blocker-dot-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 11px;
  color: var(--sh-warn);
  padding: 1px 7px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--sh-warn) 12%, transparent);
}

.sched-inline {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  margin-left: 4px;
}

.sched-label {
  font-size: 11.5px;
  color: var(--sh-text-muted);
  cursor: pointer;
}

.sched-label--on {
  color: var(--sh-ok);
  font-weight: 500;
}

.task-line-2 {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--sh-text-muted);
}

.sep {
  opacity: 0.45;
}

.task-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

@media (max-width: 680px) {
  .task-item {
    flex-direction: column;
    align-items: flex-start;
  }

  .task-actions {
    width: 100%;
    justify-content: flex-end;
  }
}
</style>
