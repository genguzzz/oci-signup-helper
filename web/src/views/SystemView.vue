<script lang="ts">
import { ref as moduleRef } from 'vue'
import type { SystemStatus as CachedStatus } from '@/types/api'

// 上次采集结果留在模块里：再次进入页面先显示它，同时立刻重新采集，避免整页空白后再闪出来
const lastStatus = moduleRef<CachedStatus | null>(null)
</script>

<script setup lang="ts">
// 系统：会话、进程与内存明细（每 5 秒采集一次），以及功能开关和最近事件
import { computed, h, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  NAlert,
  NButton,
  NDataTable,
  NEmpty,
  NIcon,
  NProgress,
  NSkeleton,
  NSwitch,
  NTag,
  NText,
  NTooltip,
  useMessage,
  type DataTableColumns,
} from 'naive-ui'
import { RefreshOutline, SparklesOutline } from '@vicons/ionicons5'
import { systemApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { ProcessCategory, SystemProcess, SystemSessionRow } from '@/types/api'
import { formatBytes, formatUptime, shortStageLabel, taskStatusMeta } from '@/utils/format'
import FeatureEventsPanel from '@/components/system/FeatureEventsPanel.vue'

const POLL_MS = 5000
const CATEGORY_COLORS: Record<ProcessCategory, string> = {
  panel: '#10b981',
  browser: '#3b82f6',
  driver: '#8b5cf6',
  xvfb: '#f59e0b',
  vnc: '#ec4899',
  singbox: '#06b6d4',
  other: '#94a3b8',
}
const DOT_STYLE = { width: '8px', height: '8px', borderRadius: '2px', flex: 'none', display: 'inline-block' }
const CONTAINER_PARTS: Array<{ key: 'anon' | 'file' | 'kernel' | 'shmem' | 'sock'; label: string; hint: string }> = [
  { key: 'anon', label: '进程内存', hint: '各进程的堆、栈等匿名内存' },
  { key: 'file', label: '文件缓存', hint: '最近读写过的文件（程序解包、下载、Chromium）的页缓存；内存紧张时内核先回收，空闲时也会自动释放' },
  { key: 'shmem', label: '共享内存', hint: '/dev/shm 与 tmpfs，Chromium 渲染会用到' },
  { key: 'kernel', label: '内核', hint: 'slab、页表、内核栈等' },
  { key: 'sock', label: '网络缓冲', hint: 'socket 收发缓冲' },
]

const { state } = useAppState()
const status = lastStatus
const loading = ref(false)
const trimming = ref(false)
const message = useMessage()
const error = ref('')
const autoRefresh = ref(true)
const categoryFilter = ref<ProcessCategory | ''>('')
let timer: number | undefined

async function load() {
  if (loading.value) return
  loading.value = true
  try {
    const res = await systemApi.status()
    status.value = res.system
    error.value = ''
  } catch (err) {
    error.value = err instanceof Error ? err.message : '采集失败'
  } finally {
    loading.value = false
  }
}

async function trimCache() {
  trimming.value = true
  try {
    const { result } = await systemApi.trimCache()
    message.success(
      result.freed !== null && result.freed !== undefined
        ? `已释放 ${formatBytes(result.freed)} 文件缓存`
        : `已处理 ${result.files} 个文件`,
    )
    await load()
  } catch (err) {
    message.error(err instanceof Error ? err.message : '释放失败')
  } finally {
    trimming.value = false
  }
}

function tick() {
  if (autoRefresh.value && document.visibilityState === 'visible') void load()
}

onMounted(() => {
  void load()
  timer = window.setInterval(tick, POLL_MS)
})

onBeforeUnmount(() => {
  if (timer !== undefined) window.clearInterval(timer)
})

const collectedAt = computed(() =>
  status.value ? new Date(status.value.collected_at * 1000).toLocaleTimeString('zh-CN', { hour12: false }) : '',
)

const memoryTile = computed(() => {
  const s = status.value
  if (!s) return null
  if (s.container) {
    const limit = s.container.limit ?? s.host?.total ?? null
    const used = s.container.working_set ?? s.container.current
    const cache = s.container.current - used
    const limitText = s.container.limit ? `上限 ${formatBytes(s.container.limit)}` : '未设上限，按主机内存计'
    return {
      title: '容器内存',
      used,
      limit,
      note: cache > 0 ? `${limitText} · 另有 ${formatBytes(cache)} 可回收缓存` : limitText,
      peak: s.container.peak,
    }
  }
  if (s.host) {
    return { title: '主机内存', used: s.host.total - s.host.available, limit: s.host.total, note: '', peak: null }
  }
  return null
})

function percent(used?: number | null, limit?: number | null): number {
  if (!used || !limit) return 0
  return Math.min(100, Math.round((used / limit) * 1000) / 10)
}

function progressStatus(p: number): 'success' | 'warning' | 'error' {
  if (p >= 90) return 'error'
  if (p >= 75) return 'warning'
  return 'success'
}

const categoryTotal = computed(() => (status.value?.categories ?? []).reduce((sum, c) => sum + c.pss, 0))

const containerParts = computed(() => {
  const c = status.value?.container
  if (!c) return []
  return CONTAINER_PARTS.filter((p) => (c.stat[p.key] ?? 0) > 0).map((p) => ({ ...p, value: c.stat[p.key] ?? 0 }))
})

function taskName(taskId: string): string {
  return state.tasks.find((t) => t.id === taskId)?.name || taskId
}

function toggleCategory(key: ProcessCategory) {
  categoryFilter.value = categoryFilter.value === key ? '' : key
}

const filteredProcesses = computed<SystemProcess[]>(() => {
  const rows = status.value?.processes ?? []
  return categoryFilter.value ? rows.filter((r) => r.category === categoryFilter.value) : rows
})

const categoryLabels = computed<Record<string, string>>(() =>
  Object.fromEntries((status.value?.categories ?? []).map((c) => [c.key, c.label])),
)

const sessionByDisplay = computed<Record<string, string>>(() =>
  Object.fromEntries((status.value?.sessions.items ?? []).filter((s) => s.display).map((s) => [s.display, s.task_id])),
)

function cpuText(v?: number | null): string {
  return v === null || v === undefined ? '—' : `${v.toFixed(1)}%`
}

const processColumns = computed<DataTableColumns<SystemProcess>>(() => [
  { title: 'PID', key: 'pid', width: 74, sorter: (a, b) => a.pid - b.pid, render: (r) => h('span', { class: 'mono' }, r.pid) },
  {
    title: '进程',
    key: 'cmd',
    minWidth: 180,
    ellipsis: { tooltip: true },
    render: (r) =>
      h('span', { style: { display: 'inline-flex', alignItems: 'center', gap: '7px' } }, [
        h('span', { style: { ...DOT_STYLE, background: CATEGORY_COLORS[r.category] } }),
        h('span', { class: 'mono' }, r.cmd || r.name),
      ]),
  },
  {
    title: '类别',
    key: 'category',
    width: 128,
    render: (r) => h(NText, { depth: 2 }, { default: () => categoryLabels.value[r.category] || r.category }),
  },
  {
    title: '会话',
    key: 'display',
    width: 130,
    ellipsis: { tooltip: true },
    render: (r) => {
      if (!r.display) return h(NText, { depth: 3 }, { default: () => '—' })
      const tid = sessionByDisplay.value[r.display]
      if (!tid) return h(NTag, { size: 'tiny', type: 'warning', bordered: false }, { default: () => `${r.display} 无会话` })
      return h('span', { class: 'mono' }, `${r.display} · ${taskName(tid)}`)
    },
  },
  {
    title: 'CPU',
    key: 'cpu_percent',
    width: 76,
    align: 'right',
    sorter: (a, b) => (a.cpu_percent ?? 0) - (b.cpu_percent ?? 0),
    render: (r) => h('span', { class: 'mono' }, cpuText(r.cpu_percent)),
  },
  {
    title: () =>
      h(NTooltip, null, {
        trigger: () => h('span', { class: 'th-hint' }, 'PSS'),
        default: () => '按共享比例分摊后的实际占用，各进程相加不会重复计算',
      }),
    key: 'pss',
    width: 90,
    align: 'right',
    sorter: (a, b) => a.pss - b.pss,
    defaultSortOrder: 'descend',
    render: (r) => h('span', { class: 'mono strong' }, formatBytes(r.pss)),
  },
  {
    title: 'RSS',
    key: 'rss',
    width: 86,
    align: 'right',
    sorter: (a, b) => a.rss - b.rss,
    render: (r) => h('span', { class: 'mono' }, formatBytes(r.rss)),
  },
  {
    title: () =>
      h(NTooltip, null, {
        trigger: () => h('span', { class: 'th-hint' }, '独占'),
        default: () => 'USS：进程退出后能立即释放的内存',
      }),
    key: 'uss',
    width: 86,
    align: 'right',
    sorter: (a, b) => a.uss - b.uss,
    render: (r) => h('span', { class: 'mono' }, formatBytes(r.uss)),
  },
  { title: '线程', key: 'threads', width: 64, align: 'right', render: (r) => h('span', { class: 'mono' }, r.threads) },
  {
    title: '运行',
    key: 'uptime',
    width: 86,
    align: 'right',
    sorter: (a, b) => (a.uptime ?? 0) - (b.uptime ?? 0),
    render: (r) => h('span', { class: 'mono' }, formatUptime(r.uptime)),
  },
])

const sessionColumns = computed<DataTableColumns<SystemSessionRow>>(() => [
  {
    title: '任务',
    key: 'task_id',
    minWidth: 160,
    ellipsis: { tooltip: true },
    render: (r) => h('span', { class: 'strong' }, taskName(r.task_id)),
  },
  {
    title: '状态',
    key: 'status',
    width: 96,
    render: (r) => {
      const meta = taskStatusMeta(r.status)
      return h(NTag, { size: 'small', type: meta.type, bordered: false }, { default: () => meta.label })
    },
  },
  {
    title: '阶段',
    key: 'current_stage',
    width: 110,
    render: (r) => h(NText, { depth: 2 }, { default: () => shortStageLabel(r.current_stage) || '—' }),
  },
  { title: '显示', key: 'display', width: 70, render: (r) => h('span', { class: 'mono' }, r.display || '—') },
  { title: '进程', key: 'processes', width: 64, align: 'right', render: (r) => h('span', { class: 'mono' }, r.processes) },
  {
    title: 'CPU',
    key: 'cpu_percent',
    width: 76,
    align: 'right',
    render: (r) => h('span', { class: 'mono' }, r.processes ? cpuText(r.cpu_percent) : '—'),
  },
  {
    title: '内存 PSS',
    key: 'pss',
    width: 100,
    align: 'right',
    render: (r) => h('span', { class: 'mono strong' }, r.processes ? formatBytes(r.pss) : '—'),
  },
])
</script>

<template>
  <div class="page-container sys-page">
    <div class="sys-head">
      <div class="sys-title">
        <span>系统</span>
        <NText v-if="status?.version" depth="3" class="mono">v{{ status.version }}</NText>
      </div>
      <div class="spacer" />
      <NText v-if="collectedAt" depth="3" class="mono head-meta">采集于 {{ collectedAt }}</NText>
      <span class="auto-toggle">
        <NSwitch v-model:value="autoRefresh" size="small" />
        <NText depth="2">每 5 秒刷新</NText>
      </span>
      <NButton size="small" secondary :loading="loading" @click="load">
        <template #icon><NIcon :component="RefreshOutline" /></template>
        刷新
      </NButton>
    </div>

    <NAlert v-if="error" type="error" :bordered="false" class="sys-alert">{{ error }}</NAlert>
    <NAlert v-if="status && !status.supported" type="info" :bordered="false" class="sys-alert">
      当前主机没有 /proc（例如 macOS 开发环境），只能显示控制台进程本身；部署到 Linux / Docker 后可看到完整的进程与内存明细。
    </NAlert>
    <NAlert v-if="status?.totals?.orphans" type="warning" :bordered="false" class="sys-alert">
      有 {{ status.totals.orphans }} 个浏览器或显示进程不属于任何会话，可能是上次运行的残留，会一直占用内存。
    </NAlert>

    <template v-if="!status && !error">
      <div class="tile-grid">
        <div v-for="i in 5" :key="i" class="tile sh-panel">
          <NSkeleton text width="40%" />
          <NSkeleton text width="65%" :height="24" />
          <NSkeleton text :height="4" />
          <NSkeleton text width="80%" />
        </div>
      </div>
      <section class="sh-panel card">
        <div class="card-head"><span>内存明细</span></div>
        <NSkeleton :height="10" :sharp="false" />
        <NSkeleton text :repeat="5" class="skeleton-rows" />
      </section>
      <section class="sh-panel card">
        <div class="card-head"><span>会话</span></div>
        <NSkeleton text :repeat="2" />
      </section>
      <section class="sh-panel card">
        <div class="card-head"><span>进程</span></div>
        <NSkeleton text :repeat="8" />
      </section>
    </template>

    <div v-if="status" class="tile-grid">
      <div class="tile sh-panel">
        <div class="tile-label">浏览器会话</div>
        <div class="tile-value mono">
          {{ status.sessions.active }}<span class="tile-sub"> / {{ status.sessions.max }}</span>
        </div>
        <NProgress
          type="line"
          :percentage="percent(status.sessions.active, status.sessions.max)"
          :show-indicator="false"
          :height="4"
          status="success"
        />
        <NText depth="3" class="tile-note">
          {{ status.totals ? `${status.totals.browsers} 个浏览器主进程` : '并发上限' }}
        </NText>
      </div>

      <div v-if="memoryTile" class="tile sh-panel">
        <div class="tile-label">{{ memoryTile.title }}</div>
        <div class="tile-value mono">
          {{ formatBytes(memoryTile.used) }}
          <span v-if="memoryTile.limit" class="tile-sub"> / {{ formatBytes(memoryTile.limit) }}</span>
        </div>
        <NProgress
          type="line"
          :percentage="percent(memoryTile.used, memoryTile.limit)"
          :status="progressStatus(percent(memoryTile.used, memoryTile.limit))"
          :show-indicator="false"
          :height="4"
        />
        <NText depth="3" class="tile-note">
          {{ memoryTile.note }}<template v-if="memoryTile.peak"> · 峰值 {{ formatBytes(memoryTile.peak) }}</template>
        </NText>
      </div>

      <div class="tile sh-panel">
        <div class="tile-label">应用实际占用</div>
        <div class="tile-value mono">{{ formatBytes(status.totals?.pss ?? status.panel.rss) }}</div>
        <NText depth="3" class="tile-note">
          <template v-if="status.totals">
            {{ status.totals.processes }} 个进程 · 独占 {{ formatBytes(status.totals.uss) }}
          </template>
          <template v-else>控制台进程 RSS</template>
        </NText>
      </div>

      <div class="tile sh-panel">
        <div class="tile-label">控制台进程</div>
        <div class="tile-value mono">{{ formatBytes(status.panel.pss ?? status.panel.rss) }}</div>
        <NText depth="3" class="tile-note mono">
          PID {{ status.panel.pid }} · {{ status.panel.threads }} 线程 · 运行 {{ formatUptime(status.panel.uptime) }}
        </NText>
      </div>

      <div v-if="status.host" class="tile sh-panel">
        <div class="tile-label">主机</div>
        <div class="tile-value mono">
          {{ formatBytes(status.host.available) }}<span class="tile-sub"> 可用</span>
        </div>
        <NText depth="3" class="tile-note mono">
          共 {{ formatBytes(status.host.total) }} · {{ status.host.cpus }} 核 · 负载
          {{ status.host.load.map((v) => v.toFixed(2)).join(' ') }}
        </NText>
      </div>
    </div>

    <section v-if="status?.categories?.length" class="sh-panel card">
      <div class="card-head">
        <span>内存明细</span>
        <NText depth="3">按进程类别汇总 PSS，点类别可筛选下方进程</NText>
        <div class="spacer" />
        <NTooltip v-if="status.container">
          <template #trigger>
            <NButton size="tiny" secondary :loading="trimming" @click="trimCache">
              <template #icon><NIcon :component="SparklesOutline" /></template>
              释放文件缓存
            </NButton>
          </template>
          让内核丢掉控制台用完的文件缓存（程序解包、旧版本、Chromium、截图），不影响运行中的进程和磁盘数据。启动时和会话全部结束后也会自动做一次。
        </NTooltip>
      </div>
      <div class="stack-bar">
        <NTooltip v-for="c in status.categories" :key="c.key">
          <template #trigger>
            <span
              class="stack-seg"
              :style="{ width: `${categoryTotal ? (c.pss / categoryTotal) * 100 : 0}%`, background: CATEGORY_COLORS[c.key] }"
              @click="toggleCategory(c.key)"
            />
          </template>
          {{ c.label }} · {{ formatBytes(c.pss) }}
        </NTooltip>
      </div>
      <div class="cat-table">
        <div class="cat-row cat-row--head">
          <span>类别</span>
          <span>进程</span>
          <span>PSS</span>
          <span>RSS</span>
          <span>独占</span>
          <span>CPU</span>
        </div>
        <div
          v-for="c in status.categories"
          :key="c.key"
          class="cat-row"
          :class="{ 'cat-row--active': categoryFilter === c.key, 'cat-row--dim': categoryFilter && categoryFilter !== c.key }"
          @click="toggleCategory(c.key)"
        >
          <span class="cat-name">
            <span class="cat-dot" :style="{ background: CATEGORY_COLORS[c.key] }" />
            {{ c.label }}
            <NText depth="3" class="mono cat-share">
              {{ categoryTotal ? Math.round((c.pss / categoryTotal) * 100) : 0 }}%
            </NText>
          </span>
          <span class="mono">{{ c.count }}</span>
          <span class="mono strong">{{ formatBytes(c.pss) }}</span>
          <span class="mono">{{ formatBytes(c.rss) }}</span>
          <span class="mono">{{ formatBytes(c.uss) }}</span>
          <span class="mono">{{ cpuText(c.cpu_percent) }}</span>
        </div>
      </div>

      <div v-if="containerParts.length || status.shm" class="sub-grid">
        <div v-for="p in containerParts" :key="p.key" class="sub-item">
          <NTooltip>
            <template #trigger>
              <span class="sub-label">{{ p.label }}</span>
            </template>
            {{ p.hint }}
          </NTooltip>
          <span class="mono sub-value">{{ formatBytes(p.value) }}</span>
        </div>
        <div v-if="status.shm" class="sub-item">
          <span class="sub-label">/dev/shm</span>
          <span class="mono sub-value">{{ formatBytes(status.shm.used) }} / {{ formatBytes(status.shm.total) }}</span>
        </div>
        <div v-if="status.host?.swap_total" class="sub-item">
          <span class="sub-label">交换分区</span>
          <span class="mono sub-value">
            {{ formatBytes(status.host.swap_used) }} / {{ formatBytes(status.host.swap_total) }}
          </span>
        </div>
      </div>
    </section>

    <section v-if="status" class="sh-panel card">
      <div class="card-head">
        <span>会话</span>
        <NText depth="3">进行中的和最近结束的浏览器会话；内存按会话独占的显示和浏览器进程计算</NText>
      </div>
      <NDataTable
        v-if="status.sessions.items.length"
        size="small"
        :columns="sessionColumns"
        :data="status.sessions.items"
        :row-key="(r: SystemSessionRow) => r.task_id"
        :scroll-x="680"
        :bordered="false"
      />
      <NEmpty v-else size="small" description="当前没有浏览器会话" class="card-empty" />
    </section>

    <section v-if="status?.processes?.length" class="sh-panel card">
      <div class="card-head">
        <span>进程</span>
        <NText depth="3">
          {{ filteredProcesses.length }} 个
          <template v-if="categoryFilter"> · 仅{{ categoryLabels[categoryFilter] }}</template>
        </NText>
        <NButton v-if="categoryFilter" size="tiny" quaternary @click="categoryFilter = ''">显示全部</NButton>
      </div>
      <NDataTable
        size="small"
        :columns="processColumns"
        :data="filteredProcesses"
        :row-key="(r: SystemProcess) => r.pid"
        :max-height="440"
        :scroll-x="900"
        :bordered="false"
      />
    </section>

    <section class="sh-panel card">
      <div class="card-head"><span>功能与事件</span></div>
      <FeatureEventsPanel />
    </section>
  </div>
</template>

<style scoped>
.skeleton-rows {
  margin-top: 12px;
}

.sys-page {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.sys-head {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
}

.sys-title {
  display: flex;
  align-items: baseline;
  gap: 8px;
  font-size: 17px;
  font-weight: 650;
}

.sys-title :deep(.n-text) {
  font-size: 12px;
  font-weight: 400;
}

.spacer {
  flex: 1;
}

.head-meta {
  font-size: 12px;
}

.auto-toggle {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
}

.sys-alert {
  margin: 0;
}

.tile-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(200px, 1fr));
  gap: 10px;
}

.tile {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 12px 14px;
  min-width: 0;
}

.tile-label {
  font-size: 12px;
  color: var(--sh-text-muted);
}

.tile-value {
  font-size: 21px;
  font-weight: 650;
  line-height: 1.2;
  white-space: nowrap;
}

.tile-sub {
  font-size: 13px;
  font-weight: 400;
  color: var(--sh-text-muted);
}

.tile-note {
  font-size: 11.5px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.card {
  padding: 12px 16px 14px;
}

.card-head {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  margin-bottom: 10px;
  font-size: 13.5px;
  font-weight: 600;
}

.card-head :deep(.n-text) {
  font-size: 12px;
  font-weight: 400;
}

.card-empty {
  padding: 12px 0;
}

.stack-bar {
  display: flex;
  height: 10px;
  border-radius: 999px;
  overflow: hidden;
  gap: 2px;
  background: var(--sh-surface-hover);
  margin-bottom: 10px;
}

.stack-seg {
  display: block;
  height: 100%;
  min-width: 3px;
  cursor: pointer;
}

.cat-table {
  border: 1px solid var(--sh-border);
  border-radius: 10px;
  overflow: hidden;
}

.cat-row {
  display: grid;
  grid-template-columns: minmax(160px, 2fr) repeat(5, minmax(64px, 1fr));
  align-items: center;
  gap: 8px;
  padding: 7px 12px;
  font-size: 12.5px;
  border-bottom: 1px solid var(--sh-border);
  cursor: pointer;
}

.cat-row > span:not(:first-child) {
  text-align: right;
}

.cat-row:last-child {
  border-bottom: 0;
}

.cat-row:hover {
  background: var(--sh-surface-hover);
}

.cat-row--head {
  cursor: default;
  font-size: 11.5px;
  color: var(--sh-text-muted);
  background: var(--sh-surface-subtle);
}

.cat-row--head:hover {
  background: var(--sh-surface-subtle);
}

.cat-row--active {
  background: var(--sh-accent-soft);
}

.cat-row--dim {
  opacity: 0.55;
}

.cat-name {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  font-weight: 550;
  min-width: 0;
}

.cat-share {
  font-size: 11px;
  font-weight: 400;
}

.cat-dot {
  width: 8px;
  height: 8px;
  border-radius: 2px;
  flex: none;
  display: inline-block;
}

.sub-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
  gap: 8px;
  margin-top: 10px;
}

.sub-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--sh-surface-subtle);
  border: 1px solid var(--sh-border);
}

.sub-label {
  font-size: 11.5px;
  color: var(--sh-text-muted);
  cursor: help;
}

.sub-value {
  font-size: 13px;
  font-weight: 600;
}

:deep(.strong) {
  font-weight: 600;
}

:deep(.th-hint) {
  border-bottom: 1px dashed var(--sh-text-muted);
  cursor: help;
}

@media (max-width: 640px) {
  .tile-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px;
  }

  .tile {
    padding: 10px 12px;
  }

  .tile-value {
    font-size: 17px;
  }

  .tile-note {
    white-space: normal;
  }

  .cat-row {
    grid-template-columns: minmax(120px, 2fr) repeat(2, minmax(56px, 1fr));
  }

  .cat-row > span:nth-child(n + 4) {
    display: none;
  }
}
</style>
