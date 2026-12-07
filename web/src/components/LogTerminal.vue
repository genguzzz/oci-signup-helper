<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { NButton, NIcon, NInput, NTooltip, useMessage } from 'naive-ui'
import { ArrowDownOutline, CameraOutline, CopyOutline, SearchOutline } from '@vicons/ionicons5'
import type { LogEntry } from '@/types/api'
import { filterLogs, formatTime } from '@/utils/format'

const props = withDefaults(
  defineProps<{
    logs: LogEntry[]
    height?: string
  }>(),
  {
    height: '100%',
  },
)

const emit = defineEmits<{
  (e: 'open-screenshot', screenshotId: string): void
}>()

const message = useMessage()
const levelFilter = ref<string>('all')
const query = ref<string>('')
const showSearch = ref<boolean>(false)
const autoScroll = ref<boolean>(true)
const terminalRef = ref<HTMLElement | null>(null)

const levelPills = [
  { label: '全部', value: 'all' },
  { label: '警告', value: 'warn' },
  { label: '错误', value: 'error' },
  { label: '调试', value: 'debug' },
]

const filtered = computed(() =>
  filterLogs(props.logs || [], {
    level: levelFilter.value,
    stage: 'all',
    query: query.value,
  }),
)

async function scrollToBottom() {
  if (!autoScroll.value) return
  await nextTick()
  if (terminalRef.value) {
    terminalRef.value.scrollTop = terminalRef.value.scrollHeight
  }
}

onMounted(() => {
  scrollToBottom()
})

watch(
  () => filtered.value.length,
  () => {
    scrollToBottom()
  },
)

function shortStageTag(stage?: string): string {
  if (!stage) return ''
  return stage.replace(/^stage\d+_/, '')
}

function extractNetErrCode(msg?: string): string {
  const m = (msg || '').match(/^\[NET-ERR\s+([A-Za-z0-9_-]+)\]/)
  return m ? m[1] : ''
}

function stripNetErrPrefix(msg?: string): string {
  return (msg || '').replace(/^\[NET-ERR\s+[A-Za-z0-9_-]+\]\s*/, '')
}

function levelClass(level?: string): string {
  const lv = (level || 'info').toLowerCase()
  if (lv === 'error') return 'log-lvl--error'
  if (lv === 'warn') return 'log-lvl--warn'
  if (lv === 'success') return 'log-lvl--success'
  if (lv === 'debug') return 'log-lvl--debug'
  return 'log-lvl--info'
}

async function copyAll() {
  const text = filtered.value
    .map(
      (e) =>
        `[${formatTime(e.at)}] [${(e.level || 'info').toUpperCase()}] [${e.stage || '-'}] ${e.message}`,
    )
    .join('\n')
  try {
    await navigator.clipboard.writeText(text)
    message.success('已复制日志')
  } catch {
    message.warning('剪贴板写入失败')
  }
}
</script>

<template>
  <div class="log-panel" :class="{ 'log-panel--fill': height === '100%' }">
    <div class="log-toolbar">
      <div class="level-pills">
        <button
          v-for="pill in levelPills"
          :key="pill.value"
          type="button"
          class="level-pill"
          :class="{ 'level-pill--active': levelFilter === pill.value }"
          @click="levelFilter = pill.value"
        >
          {{ pill.label }}
        </button>
      </div>

      <div class="log-toolbar-right">
        <NTooltip trigger="hover">
          <template #trigger>
            <NButton
              size="tiny"
              :type="showSearch || query ? 'primary' : 'default'"
              :quaternary="!showSearch && !query"
              :secondary="showSearch || Boolean(query)"
              circle
              @click="showSearch = !showSearch"
            >
              <template #icon>
                <NIcon :size="13" :component="SearchOutline" />
              </template>
            </NButton>
          </template>
          搜索日志
        </NTooltip>

        <NTooltip trigger="hover">
          <template #trigger>
            <NButton
              size="tiny"
              :type="autoScroll ? 'primary' : 'default'"
              :quaternary="!autoScroll"
              :secondary="autoScroll"
              circle
              @click="autoScroll = !autoScroll"
            >
              <template #icon>
                <NIcon :size="13" :component="ArrowDownOutline" />
              </template>
            </NButton>
          </template>
          {{ autoScroll ? '自动滚动：开' : '自动滚动：关' }}
        </NTooltip>

        <NTooltip trigger="hover">
          <template #trigger>
            <NButton size="tiny" quaternary circle @click="copyAll">
              <template #icon>
                <NIcon :size="13" :component="CopyOutline" />
              </template>
            </NButton>
          </template>
          复制日志
        </NTooltip>
      </div>
    </div>

    <NInput
      v-if="showSearch || query"
      v-model:value="query"
      size="tiny"
      clearable
      placeholder="筛选关键字..."
    >
      <template #prefix>
        <NIcon :size="13" :component="SearchOutline" />
      </template>
    </NInput>

    <div
      ref="terminalRef"
      class="log-terminal log-scroll"
      :style="height === '100%' ? undefined : { height }"
    >
      <div v-if="filtered.length === 0" class="log-empty">
        暂无匹配日志
      </div>
      <div
        v-for="(entry, idx) in filtered"
        :key="`${entry.at}-${idx}`"
        class="log-line"
        :class="{ 'log-line--neterr': Boolean(extractNetErrCode(entry.message)) }"
      >
        <span class="log-time">{{ formatTime(entry.at) }}</span>
        <span class="log-lvl" :class="levelClass(entry.level)">
          {{ (entry.level || 'info').slice(0, 4).toUpperCase() }}
        </span>
        <span class="log-msg">
          <span v-if="entry.stage" class="log-stage">{{ shortStageTag(entry.stage) }}</span>
          <span v-if="extractNetErrCode(entry.message)" class="log-neterr-chip mono">
            {{ extractNetErrCode(entry.message) }}
          </span>
          {{ extractNetErrCode(entry.message) ? stripNetErrPrefix(entry.message) : entry.message }}
        </span>
        <button
          v-if="entry.screenshot_id"
          type="button"
          class="log-shot-btn"
          title="查看截图"
          @click="emit('open-screenshot', entry.screenshot_id)"
        >
          <NIcon :size="12" :component="CameraOutline" />
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.log-panel {
  display: flex;
  flex-direction: column;
  gap: 7px;
  min-height: 0;
}

.log-panel--fill {
  height: 100%;
  flex: 1;
}

.log-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.level-pills {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 2px;
  border-radius: 7px;
  background: var(--sh-surface-subtle);
  border: 1px solid var(--sh-border);
}

.level-pill {
  border: 0;
  background: transparent;
  color: var(--sh-text-muted);
  font-size: 11px;
  font-weight: 500;
  padding: 2px 8px;
  border-radius: 5px;
  cursor: pointer;
  transition: all 0.14s ease;
}

.level-pill:hover {
  color: var(--sh-text);
}

.level-pill--active {
  background: var(--sh-surface);
  color: var(--sh-text);
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.08);
}

.log-toolbar-right {
  display: flex;
  align-items: center;
  gap: 2px;
}

.log-scroll {
  flex: 1 1 auto;
  min-height: 120px;
}

.log-empty {
  color: #64748b;
  padding: 20px 8px;
  text-align: center;
}

.log-time {
  color: #64748b;
  flex-shrink: 0;
  font-size: 10.5px;
}

.log-lvl {
  font-weight: 700;
  flex-shrink: 0;
  width: 30px;
  font-size: 10.5px;
}

.log-stage {
  display: inline-block;
  color: #c4b5fd;
  background: rgba(167, 139, 250, 0.14);
  border-radius: 3px;
  padding: 0 4px;
  margin-right: 5px;
  font-size: 10px;
  line-height: 1.4;
}

.log-msg {
  color: #e2e8f0;
  white-space: nowrap;
}

.log-line--neterr {
  background: rgba(220, 38, 38, 0.22);
  border-left: 3px solid #ef4444;
  padding-left: 6px;
  border-radius: 3px;
}

.log-line--neterr .log-msg {
  color: #fecaca;
  font-weight: 600;
}

.log-neterr-chip {
  display: inline-block;
  background: #dc2626;
  color: #ffffff;
  font-weight: 800;
  font-size: 10.5px;
  padding: 0 6px;
  border-radius: 4px;
  margin-right: 6px;
  letter-spacing: 0.04em;
  box-shadow: 0 0 6px rgba(239, 68, 68, 0.55);
}

.log-shot-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 2px 4px;
  border-radius: 4px;
  border: 1px solid rgba(16, 185, 129, 0.45);
  background: rgba(16, 185, 129, 0.15);
  color: #34d399;
  cursor: pointer;
  flex-shrink: 0;
}

.log-shot-btn:hover {
  background: rgba(16, 185, 129, 0.3);
}
</style>
