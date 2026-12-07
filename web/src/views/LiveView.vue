<script setup lang="ts">
import { computed, h, ref, watch } from 'vue'
import { useRouter } from 'vue-router'

defineOptions({ name: 'LiveView' })
import {
  NButton,
  NDropdown,
  NEmpty,
  NIcon,
  NSpace,
  NTag,
  NText,
  useMessage,
  type DropdownOption,
} from 'naive-ui'
import {
  AddOutline,
  CameraOutline,
  ContractOutline,
  DesktopOutline,
  EllipsisHorizontalOutline,
  ExpandOutline,
  ImagesOutline,
  LinkOutline,
  MailOutline,
  OpenOutline,
  PauseOutline,
  PlayOutline,
  RefreshOutline,
  StopOutline,
} from '@vicons/ionicons5'
import { browserApi, tasksApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { Blocker, BrowserState, LogEntry, ScreenshotMeta, StageState } from '@/types/api'
import {
  formatDateTime,
  isActiveSessionStatus,
  isBlockedStatus,
  taskStatusMeta,
} from '@/utils/format'
import StagePipeline from '@/components/StagePipeline.vue'
import BlockerBanner from '@/components/BlockerBanner.vue'
import NetworkErrorAlert from '@/components/NetworkErrorAlert.vue'
import LogTerminal from '@/components/LogTerminal.vue'
import ScreenshotLightbox from '@/components/ScreenshotLightbox.vue'
import OpenLinkModal from '@/components/OpenLinkModal.vue'
import VncControls, { type VncLayout } from '@/components/VncControls.vue'

const router = useRouter()
const message = useMessage()
const {
  state,
  selectedTaskId,
  selectedTask,
  allSessions,
  activeSessionCount,
  maxConcurrentSessions,
  isAtSessionLimit,
  getSessionForTask,
  focusBrowserSession,
  applyStatePatch,
  proxyDisplayName,
} = useAppState()

const heroTab = ref<'vnc' | 'screenshots'>('vnc')
const stagesCollapsed = ref(false)
const vncKey = ref(0)
const vncFullscreen = ref(false)
const fallbackShotTs = ref(Date.now())
const busyAction = ref('')
const openLinkVisible = ref(false)

const lightboxOpen = ref(false)
const lightboxIndex = ref(0)
const extraLightboxShot = ref<ScreenshotMeta | null>(null)

// Sessions displayed as pills in top strip
interface SessionPill {
  taskId: string
  name: string
  status: string
  proxyLabel: string
  isSession: boolean
}

const sessionPills = computed<SessionPill[]>(() => {
  const pills: SessionPill[] = []
  const seen = new Set<string>()

  for (const s of allSessions.value) {
    if (!s.task_id) continue
    seen.add(s.task_id)
    const task = state.tasks.find((t) => t.id === s.task_id)
    pills.push({
      taskId: s.task_id,
      name: task?.name || s.task_id,
      status: s.status || task?.status || 'idle',
      proxyLabel: proxyDisplayName(s.proxy_url ?? task?.proxy_url),
      isSession: true,
    })
  }

  // Ensure currently selected task always has a pill so user can start/inspect it
  if (selectedTask.value && !seen.has(selectedTask.value.id)) {
    pills.unshift({
      taskId: selectedTask.value.id,
      name: selectedTask.value.name,
      status: selectedTask.value.status || 'idle',
      proxyLabel: proxyDisplayName(selectedTask.value.proxy_url),
      isSession: false,
    })
  }

  return pills
})

const launchableTaskOptions = computed<DropdownOption[]>(() => {
  const opts: DropdownOption[] = []
  const activeIds = new Set(
    allSessions.value.filter((s) => isActiveSessionStatus(s.status)).map((s) => s.task_id),
  )

  for (const t of state.tasks) {
    const running = activeIds.has(t.id)
    opts.push({
      key: t.id,
      label: `${t.name} · ${proxyDisplayName(t.proxy_url)}${running ? ' (运行中)' : ''}`,
      disabled: running || isAtSessionLimit.value,
    })
  }
  if (opts.length === 0) {
    opts.push({ key: '__go_tasks__', label: '前往新建任务...' })
  }
  return opts
})

const focusedSession = computed<BrowserState | null>(() => {
  if (selectedTask.value) {
    const s = getSessionForTask(selectedTask.value.id)
    if (s) return s
  }
  if (!selectedTask.value && state.browser) return state.browser
  return null
})

const isFocusedActive = computed(() => isActiveSessionStatus(focusedSession.value?.status))

const currentStatus = computed(() => {
  if (focusedSession.value?.status) return focusedSession.value.status
  return selectedTask.value?.status || 'idle'
})

const currentStage = computed(() => {
  if (focusedSession.value) return focusedSession.value.current_stage || null
  return selectedTask.value?.current_stage || null
})

const completedStages = computed(() => {
  if (focusedSession.value) return focusedSession.value.completed_stages || []
  return selectedTask.value?.completed_stages || []
})

const stageStates = computed<Record<string, StageState>>(() => {
  if (focusedSession.value?.stage_states) return focusedSession.value.stage_states
  return selectedTask.value?.stage_states || {}
})

const activeBlocker = computed<Blocker | null>(() => {
  if (focusedSession.value) return focusedSession.value.blocker || null
  return selectedTask.value?.blocker || null
})

const activeNetworkErrors = computed(() => {
  if (focusedSession.value?.network_errors?.length) return focusedSession.value.network_errors
  if (selectedTask.value?.network_errors?.length) return selectedTask.value.network_errors
  if (activeBlocker.value?.network_error) return [activeBlocker.value.network_error]
  return []
})

const showBlockerStrip = computed(() => {
  if (activeBlocker.value) return true
  return isBlockedStatus(currentStatus.value)
})

const currentLogs = computed<LogEntry[]>(() => {
  if (focusedSession.value?.log) return focusedSession.value.log
  return selectedTask.value?.last_logs || []
})

const currentScreenshots = computed<ScreenshotMeta[]>(() => {
  if (focusedSession.value?.screenshots) return focusedSession.value.screenshots
  return selectedTask.value?.last_screenshots || []
})

const lightboxList = computed<ScreenshotMeta[]>(() => {
  if (extraLightboxShot.value) return [extraLightboxShot.value]
  return currentScreenshots.value
})

const vncMounted = ref(false)
const vncFrameEl = ref<HTMLIFrameElement | null>(null)
const vncLayout = ref<VncLayout | null>(null)
const compactViewport = window.matchMedia('(pointer: coarse), (max-width: 640px)').matches
// 手机上「适应」模式按远程画面比例定高，避免上下大片黑边；1:1 拖动仍用固定高度便于平移
const vncFitRatio = computed<string>(() => {
  const l = vncLayout.value
  if (!compactViewport || !usesSessionViewer.value || vncFullscreen.value || !l || l.mode !== 'fit' || !l.width || !l.height) return ''
  return `${l.width} / ${l.height}`
})
const usesSessionViewer = computed(() => vncSrc.value.includes('/vnc-viewer.html'))

const stableNovncBase = computed(() => {
  return state.browser?.novnc_url || focusedSession.value?.novnc_url || ''
})

const vncSrc = computed(() => {
  const base = stableNovncBase.value
  if (!base) return ''
  if (vncKey.value === 0) return base
  const sep = base.includes('?') ? '&' : '?'
  return `${base}${sep}_r=${vncKey.value}`
})

const showLiveVncIframe = computed(() => {
  return Boolean(
    state.features.novnc !== false &&
      vncSrc.value &&
      (isFocusedActive.value || activeSessionCount.value > 0),
  )
})

watch(
  showLiveVncIframe,
  (visible) => {
    if (visible) vncMounted.value = true
  },
  { immediate: true },
)

const latestScreenshotUrl = computed(() => {
  const url = focusedSession.value?.latest_screenshot_url || state.browser?.latest_screenshot_url
  if (!url) return ''
  const sep = url.includes('?') ? '&' : '?'
  return `${url}${sep}t=${fallbackShotTs.value}`
})

const displayProxyPill = computed(() => {
  const disp = focusedSession.value?.display || state.browser?.display || ':99'
  const proxy = proxyDisplayName(focusedSession.value?.proxy_url ?? selectedTask.value?.proxy_url)
  return `${disp} · ${proxy}`
})

const primaryActionMode = computed<'start' | 'pause' | 'resume'>(() => {
  if (isFocusedActive.value) {
    if (['paused', 'awaiting_human'].includes(currentStatus.value)) return 'resume'
    return 'pause'
  }
  return 'start'
})

function renderIcon(comp: typeof CameraOutline) {
  return () => h(NIcon, null, { default: () => h(comp) })
}

const overflowOptions = computed<DropdownOption[]>(() => [
  {
    key: 'screenshot',
    label: '截取快照',
    icon: renderIcon(CameraOutline),
    disabled: !selectedTask.value || !isFocusedActive.value,
  },
  {
    key: 'check-email',
    label: '检查验证邮件',
    icon: renderIcon(MailOutline),
    disabled: !selectedTask.value,
  },
  {
    key: 'open-link',
    label: '粘贴验证链接',
    icon: renderIcon(LinkOutline),
    disabled: !selectedTask.value || !isFocusedActive.value,
  },
  { type: 'divider', key: 'd1' },
  {
    key: 'reconnect-vnc',
    label: '重连 VNC',
    icon: renderIcon(RefreshOutline),
  },
  {
    key: 'open-vnc',
    label: '新窗口打开',
    icon: renderIcon(OpenOutline),
    disabled: !vncSrc.value,
  },
  {
    key: 'fullscreen',
    label: vncFullscreen.value ? '退出全屏' : '全屏',
    icon: renderIcon(vncFullscreen.value ? ContractOutline : ExpandOutline),
  },
])

watch(
  () => focusedSession.value?.updated_at,
  () => {
    fallbackShotTs.value = Date.now()
  },
)

function pillDotClass(status: string): string {
  if (['starting', 'running'].includes(status)) return 'pulse-dot--live'
  if (['paused', 'awaiting_human'].includes(status)) return 'pulse-dot--warn'
  if (['failed', 'error'].includes(status)) return 'pulse-dot--err'
  return 'pulse-dot--idle'
}

async function runAction(key: string, fn: () => Promise<void>) {
  busyAction.value = key
  try {
    await fn()
  } catch (err) {
    message.error(err instanceof Error ? err.message : '操作失败')
  } finally {
    busyAction.value = ''
  }
}

async function handleSelectPill(taskId: string) {
  await focusBrowserSession(taskId)
}

function handleLaunchOther(key: string) {
  if (key === '__go_tasks__') {
    router.push('/tasks')
    return
  }
  runAction('launch', async () => {
    const res = await tasksApi.start(key)
    if (res.state) applyStatePatch(res.state)
    selectedTaskId.value = key
    await focusBrowserSession(key)
    message.success(`已启动会话：${res.task.name}`)
  })
}

function handleStart(startStage?: string) {
  if (!selectedTask.value) {
    message.warning('请先创建任务')
    return
  }
  const tid = selectedTask.value.id
  runAction(startStage ? `run:${startStage}` : 'start', async () => {
    const res = await tasksApi.start(tid, startStage)
    if (res.state) applyStatePatch(res.state)
    await focusBrowserSession(tid)
    message.success(startStage ? `已从阶段 ${startStage} 启动` : '任务已启动')
  })
}

function handlePause() {
  if (!selectedTask.value) return
  const tid = selectedTask.value.id
  runAction('pause', async () => {
    const res = await tasksApi.pause(tid)
    if (res.state) applyStatePatch(res.state)
    message.info('已暂停，可直接在 VNC 中人工操作')
  })
}

function handleResume(advance = false) {
  if (!selectedTask.value) return
  const tid = selectedTask.value.id
  runAction('resume', async () => {
    const res = await tasksApi.resume(tid, advance)
    if (res.state) applyStatePatch(res.state)
    message.success(advance ? '已继续下一阶段' : '已恢复运行')
  })
}

function handlePrimaryClick() {
  if (primaryActionMode.value === 'pause') {
    handlePause()
  } else if (primaryActionMode.value === 'resume') {
    handleResume(false)
  } else {
    handleStart()
  }
}

function handleStopSession() {
  const tid = selectedTask.value?.id
  runAction('stop', async () => {
    if (tid) {
      const res = await tasksApi.stop(tid)
      if (res.state) applyStatePatch(res.state)
    } else {
      const res = await browserApi.stop()
      if (res.state) applyStatePatch(res.state)
    }
    message.info('会话已停止')
  })
}

function handleRetryStage(stageId?: string) {
  if (!selectedTask.value) return
  const tid = selectedTask.value.id
  const key = stageId ? `retry:${stageId}` : 'retry'
  runAction(key, async () => {
    const res = await tasksApi.retryStage(tid, stageId)
    if (res.state) applyStatePatch(res.state)
    message.success('已触发阶段重试')
  })
}

function handleSkipStage(stageId: string) {
  if (!selectedTask.value) return
  const tid = selectedTask.value.id
  runAction(`skip:${stageId}`, async () => {
    const res = await tasksApi.skipStage(tid, stageId)
    if (res.state) applyStatePatch(res.state)
    message.warning('已跳过当前阶段')
  })
}

function handleOverflowSelect(key: string) {
  if (key === 'screenshot' && selectedTask.value) {
    const tid = selectedTask.value.id
    runAction('screenshot', async () => {
      const res = await tasksApi.screenshot(tid, 'manual', 'Manual snapshot')
      if (res.state) applyStatePatch(res.state)
      fallbackShotTs.value = Date.now()
      message.success('快照已保存')
    })
  } else if (key === 'check-email' && selectedTask.value) {
    const tid = selectedTask.value.id
    runAction('check-email', async () => {
      const res = await tasksApi.checkEmail(tid)
      if (res.state) applyStatePatch(res.state)
      const info = res.result
      if (info?.found || info?.has_link) {
        message.success(info.notice || info.message || '检测到新验证邮件')
      } else {
        message.info(info?.notice || info?.message || '暂未收到新验证邮件')
      }
    })
  } else if (key === 'open-link') {
    openLinkVisible.value = true
  } else if (key === 'reconnect-vnc') {
    vncKey.value++
    fallbackShotTs.value = Date.now()
  } else if (key === 'open-vnc' && vncSrc.value) {
    window.open(vncSrc.value, '_blank', 'noopener')
  } else if (key === 'fullscreen') {
    heroTab.value = 'vnc'
    vncFullscreen.value = !vncFullscreen.value
  }
}

function openShotByIndex(idx: number) {
  extraLightboxShot.value = null
  lightboxIndex.value = idx
  lightboxOpen.value = true
}

function openShotById(id: string) {
  const idx = currentScreenshots.value.findIndex((s) => s.id === id)
  if (idx >= 0) {
    openShotByIndex(idx)
  } else {
    message.info('当前会话暂无该截图')
  }
}

function openBlockerShot(url: string, screenshotId?: string | null) {
  if (screenshotId) {
    const idx = currentScreenshots.value.findIndex((s) => s.id === screenshotId)
    if (idx >= 0) {
      openShotByIndex(idx)
      return
    }
  }
  extraLightboxShot.value = {
    id: screenshotId || 'blocker',
    filename: 'blocker.png',
    stage: activeBlocker.value?.stage || 'blocker',
    label: '阻塞现场截图',
    caption: activeBlocker.value?.reason || 'Blocker screenshot',
    taken_at: activeBlocker.value?.occurred_at || new Date().toISOString(),
    url,
  }
  lightboxIndex.value = 0
  lightboxOpen.value = true
}
</script>

<template>
  <div class="live-workspace">
    <!-- Top Compact Control Strip -->
    <div class="control-strip sh-panel">
      <div class="session-pills-scroll">
        <button
          v-for="pill in sessionPills"
          :key="pill.taskId"
          type="button"
          class="session-pill"
          :class="{ 'session-pill--active': selectedTask?.id === pill.taskId }"
          @click="handleSelectPill(pill.taskId)"
        >
          <span class="pulse-dot" :class="pillDotClass(pill.status)" />
          <span class="session-pill-name">{{ pill.name }}</span>
          <span class="session-pill-proxy mono">{{ pill.proxyLabel }}</span>
        </button>

        <NDropdown
          trigger="click"
          :options="launchableTaskOptions"
          @select="handleLaunchOther"
        >
          <NButton
            size="tiny"
            dashed
            :loading="busyAction === 'launch'"
            :disabled="state.tasks.length > 0 && isAtSessionLimit"
          >
            <template #icon>
              <NIcon :component="AddOutline" />
            </template>
            启动任务
            <span v-if="activeSessionCount > 0" class="mono" style="margin-left: 4px; opacity: 0.7">
              {{ activeSessionCount }}/{{ maxConcurrentSessions }}
            </span>
          </NButton>
        </NDropdown>
      </div>

      <!-- Exactly 3 concise controls -->
      <div class="control-actions">
        <NButton
          size="small"
          :type="primaryActionMode === 'pause' ? 'warning' : 'primary'"
          :disabled="!selectedTask || (primaryActionMode === 'start' && isAtSessionLimit)"
          :loading="['start', 'pause', 'resume'].includes(busyAction)"
          @click="handlePrimaryClick"
        >
          <template #icon>
            <NIcon :component="primaryActionMode === 'pause' ? PauseOutline : PlayOutline" />
          </template>
          {{
            primaryActionMode === 'pause'
              ? '暂停'
              : primaryActionMode === 'resume'
                ? '继续'
                : '启动'
          }}
        </NButton>

        <NButton
          size="small"
          secondary
          type="error"
          :disabled="!isFocusedActive"
          :loading="busyAction === 'stop'"
          @click="handleStopSession"
        >
          <template #icon>
            <NIcon :component="StopOutline" />
          </template>
          停止
        </NButton>

        <NDropdown
          trigger="click"
          placement="bottom-end"
          :options="overflowOptions"
          @select="handleOverflowSelect"
        >
          <NButton size="small" secondary :loading="['screenshot', 'check-email'].includes(busyAction)">
            <template #icon>
              <NIcon :component="EllipsisHorizontalOutline" />
            </template>
          </NButton>
        </NDropdown>
      </div>
    </div>

    <!-- Empty state if no tasks exist -->
    <div v-if="!selectedTask" class="sh-panel empty-workspace">
      <NEmpty description="暂无任务，创建一个任务后即可在此实时接管浏览器">
        <template #extra>
          <NSpace>
            <NButton type="primary" @click="router.push('/tasks')">创建任务</NButton>
            <NButton secondary @click="router.push('/presets')">管理预设</NButton>
          </NSpace>
        </template>
      </NEmpty>
    </div>

    <!-- Main Split Workspace: Hero VNC + 340px Inspector Rail -->
    <div v-else class="live-split">
      <!-- LEFT PANEL: Hero VNC & Screenshots -->
      <div class="hero-card sh-panel">
        <div class="hero-bar">
          <div class="seg-group">
            <button
              type="button"
              class="seg-btn"
              :class="{ 'seg-btn--active': heroTab === 'vnc' }"
              @click="heroTab = 'vnc'"
            >
              <NIcon :size="14" :component="DesktopOutline" />
              <span>实时 VNC</span>
            </button>
            <button
              type="button"
              class="seg-btn"
              :class="{ 'seg-btn--active': heroTab === 'screenshots' }"
              @click="heroTab = 'screenshots'"
            >
              <NIcon :size="14" :component="ImagesOutline" />
              <span>关键截图 ({{ currentScreenshots.length }})</span>
            </button>
          </div>

          <div class="hero-meta">
            <NTag :type="taskStatusMeta(currentStatus).type" size="tiny" round :bordered="false">
              {{ taskStatusMeta(currentStatus).label }}
            </NTag>
            <span class="meta-pill mono">{{ displayProxyPill }}</span>
          </div>
        </div>

        <!-- Prominent OCI / CyberSource Network Error Diagnostic Banner -->
        <NetworkErrorAlert
          v-if="activeNetworkErrors.length > 0 && heroTab === 'vnc'"
          :errors="activeNetworkErrors"
        />

        <!-- Slim 1-row Blocker Strip -->
        <BlockerBanner
          v-if="showBlockerStrip && heroTab === 'vnc'"
          :blocker="activeBlocker"
          :status="currentStatus"
          :current-stage="currentStage"
          :error-text="focusedSession?.error || selectedTask.error"
          :detail-text="focusedSession?.detail || selectedTask.detail"
          :stages="state.stages"
          :can-control="isFocusedActive"
          :busy-action="busyAction"
          @retry-current="handleRetryStage(activeBlocker?.stage || currentStage || undefined)"
          @resume-advance="handleResume(true)"
          @open-link="openLinkVisible = true"
          @zoom-screenshot="openBlockerShot"
        />

        <VncControls
          v-if="heroTab === 'vnc' && vncMounted && isFocusedActive && usesSessionViewer && state.features.novnc !== false"
          :key="`ctl-${vncKey}`"
          :frame="vncFrameEl"
          @layout="vncLayout = $event"
        />

        <!-- VNC Viewport (kept mounted with v-show so switching to Screenshots never disconnects VNC) -->
        <div
          v-show="heroTab === 'vnc'"
          class="vnc-frame-wrap"
          :class="{ 'vnc-frame-wrap--fullscreen': vncFullscreen, 'vnc-frame-wrap--fit': vncFitRatio !== '' }"
          :style="vncFitRatio ? { aspectRatio: vncFitRatio } : undefined"
        >
          <div v-if="vncFullscreen" class="vnc-fs-close">
            <NButton type="primary" size="small" @click="vncFullscreen = false">
              <template #icon>
                <NIcon :component="ContractOutline" />
              </template>
              退出全屏
            </NButton>
          </div>

          <iframe
            v-if="vncMounted && vncSrc && state.features.novnc !== false"
            v-show="isFocusedActive"
            ref="vncFrameEl"
            :key="vncKey"
            :src="vncSrc"
            class="vnc-iframe"
            allow="clipboard-read; clipboard-write"
          />

          <div
            v-if="!isFocusedActive && (focusedSession?.has_screenshot || state.browser?.has_screenshot) && latestScreenshotUrl"
            class="vnc-fallback"
          >
            <img :src="latestScreenshotUrl" alt="Latest browser frame" class="vnc-fallback-img" />
            <div class="vnc-fallback-overlay">
              <NText style="color: #e2e8f0; font-size: 12px">
                会话未运行 · 最近快照
              </NText>
              <NButton
                size="tiny"
                type="primary"
                :disabled="isAtSessionLimit"
                :loading="busyAction === 'start'"
                @click="handleStart()"
              >
                启动
              </NButton>
            </div>
          </div>

          <div
            v-else-if="isFocusedActive && state.features.novnc === false && (focusedSession?.has_screenshot || state.browser?.has_screenshot) && latestScreenshotUrl"
            class="vnc-fallback"
          >
            <img :src="latestScreenshotUrl" alt="Latest browser frame" class="vnc-fallback-img" />
            <div class="vnc-fallback-overlay">
              <NText style="color: #e2e8f0; font-size: 12px">
                noVNC 未启用 · 最新画面
              </NText>
            </div>
          </div>

          <div v-else-if="!isFocusedActive" class="vnc-empty">
            <NEmpty description="当前会话未启动">
              <template #extra>
                <NButton
                  type="primary"
                  size="small"
                  :disabled="isAtSessionLimit"
                  :loading="busyAction === 'start'"
                  @click="handleStart()"
                >
                  <template #icon>
                    <NIcon :component="PlayOutline" />
                  </template>
                  启动 {{ selectedTask.name }}
                </NButton>
              </template>
            </NEmpty>
          </div>
        </div>

        <!-- Milestone Screenshots Grid inside Hero Area -->
        <div v-show="heroTab === 'screenshots'" class="hero-shots-body">
          <NEmpty
            v-if="currentScreenshots.length === 0"
            description="暂无关键截图"
            style="padding: 80px 0"
          />
          <div v-else class="screenshot-grid">
            <div
              v-for="(shot, idx) in currentScreenshots"
              :key="shot.id"
              class="screenshot-card"
              @click="openShotByIndex(idx)"
            >
              <img :src="shot.url" :alt="shot.caption || shot.label" class="screenshot-thumb" />
              <div class="shot-meta">
                <div class="shot-meta-top">
                  <NTag size="tiny" type="info" :bordered="false" class="mono">
                    {{ shot.stage }}
                  </NTag>
                  <NText depth="3" class="mono" style="font-size: 10px">
                    {{ formatDateTime(shot.taken_at).slice(11) }}
                  </NText>
                </div>
                <div class="shot-caption">{{ shot.caption || shot.label }}</div>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- RIGHT PANEL: Stacked Stages + Live Logs (no tab switching) -->
      <div class="rail-card sh-panel">
        <div class="rail-section-head">
          <span class="rail-section-title">
            流程
            <span class="rail-count mono">{{ completedStages.length }}/{{ state.stages.length }}</span>
          </span>
          <button
            type="button"
            class="rail-collapse-btn"
            @click="stagesCollapsed = !stagesCollapsed"
          >
            {{ stagesCollapsed ? '展开' : '收起' }}
          </button>
        </div>

        <div v-show="!stagesCollapsed" class="rail-stages-wrap">
          <StagePipeline
            :stages="state.stages"
            :stage-states="stageStates"
            :current-stage="currentStage"
            :completed-stages="completedStages"
            :blocker="activeBlocker"
            :is-running-task="isFocusedActive"
            :can-start-from-stage="!isFocusedActive && !isAtSessionLimit"
            :busy-action="busyAction"
            @retry="handleRetryStage"
            @skip="handleSkipStage"
            @run-from="(s) => handleStart(s)"
          />
        </div>

        <div class="rail-section-head rail-section-head--logs">
          <span class="rail-section-title">
            实时日志
            <span v-if="currentLogs.length" class="rail-count mono">{{ currentLogs.length }}</span>
          </span>
        </div>

        <div class="rail-logs-wrap">
          <LogTerminal
            :logs="currentLogs"
            :stages="state.stages"
            height="100%"
            compact
            @open-screenshot="openShotById"
          />
        </div>
      </div>
    </div>

    <ScreenshotLightbox
      v-model:show="lightboxOpen"
      v-model:index="lightboxIndex"
      :screenshots="lightboxList"
    />

    <OpenLinkModal
      v-if="selectedTask"
      v-model:show="openLinkVisible"
      :task-id="selectedTask.id"
    />
  </div>
</template>

<style scoped>
.control-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 8px 12px;
  min-height: 48px;
}

.session-pills-scroll {
  display: flex;
  align-items: center;
  gap: 6px;
  overflow-x: auto;
  min-width: 0;
  flex: 1;
  scrollbar-width: none;
}

.session-pills-scroll::-webkit-scrollbar {
  display: none;
}

.session-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 28px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--sh-border);
  background: var(--sh-surface-subtle);
  color: var(--sh-text-muted);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  flex-shrink: 0;
  transition: all 0.14s ease;
}

.session-pill:hover {
  border-color: var(--sh-border-strong);
  color: var(--sh-text);
}

.session-pill--active {
  border-color: rgba(16, 185, 129, 0.55);
  background: var(--sh-accent-soft);
  color: var(--sh-text);
}

.session-pill-name {
  max-width: 140px;
  overflow: hidden;
  text-overflow: ellipsis;
}

.session-pill-proxy {
  font-size: 10.5px;
  padding: 0 5px;
  border-radius: 4px;
  background: var(--sh-surface-hover);
  color: var(--sh-text-muted);
}

.control-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.empty-workspace {
  padding: 72px 20px;
}

.hero-card {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}

.hero-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 7px 12px;
  border-bottom: 1px solid var(--sh-border);
  flex-shrink: 0;
}

.seg-group {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 2px;
  border-radius: 8px;
  background: var(--sh-surface-subtle);
  border: 1px solid var(--sh-border);
}

.seg-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  border: 0;
  background: transparent;
  color: var(--sh-text-muted);
  font-size: 12px;
  font-weight: 500;
  padding: 4px 10px;
  border-radius: 6px;
  cursor: pointer;
  white-space: nowrap;
  transition: all 0.14s ease;
}

.seg-btn:hover {
  color: var(--sh-text);
}

.seg-btn--active {
  background: var(--sh-surface);
  color: var(--sh-text);
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.08);
}

.hero-meta {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}

.meta-pill {
  font-size: 11px;
  color: var(--sh-text-muted);
  padding: 2px 7px;
  border-radius: 6px;
  background: var(--sh-surface-subtle);
  border: 1px solid var(--sh-border);
}

.hero-shots-body {
  flex: 1 1 auto;
  overflow-y: auto;
  padding: 14px;
}

.shot-meta {
  padding: 7px 9px;
}

.shot-meta-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.shot-caption {
  margin-top: 4px;
  font-size: 12px;
  font-weight: 500;
  line-height: 1.35;
}

.vnc-fs-close {
  position: absolute;
  top: 12px;
  right: 12px;
  z-index: 10;
}

.vnc-fallback {
  position: relative;
  width: 100%;
  height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
}

.vnc-fallback-img {
  max-width: 100%;
  max-height: 100%;
  object-fit: contain;
}

.vnc-fallback-overlay {
  position: absolute;
  bottom: 14px;
  left: 50%;
  transform: translateX(-50%);
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 6px 12px;
  border-radius: 999px;
  background: rgba(11, 15, 23, 0.84);
  backdrop-filter: blur(8px);
}

.vnc-empty {
  height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
}

.rail-card {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}

.rail-section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 7px 12px;
  border-bottom: 1px solid var(--sh-border);
  background: var(--sh-surface-subtle);
  flex-shrink: 0;
}

.rail-section-head--logs {
  border-top: 1px solid var(--sh-border);
}

.rail-section-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  font-weight: 600;
  color: var(--sh-text);
}

.rail-count {
  font-size: 11px;
  font-weight: 500;
  color: var(--sh-text-muted);
  padding: 0 5px;
  border-radius: 4px;
  background: var(--sh-surface);
  border: 1px solid var(--sh-border);
}

.rail-collapse-btn {
  border: 0;
  background: transparent;
  color: var(--sh-text-muted);
  font-size: 11.5px;
  cursor: pointer;
  padding: 2px 6px;
  border-radius: 4px;
}

.rail-collapse-btn:hover {
  color: var(--sh-text);
  background: var(--sh-surface-hover);
}

.rail-stages-wrap {
  flex: 0 1 auto;
  max-height: 50%;
  overflow-y: auto;
  padding: 8px 10px;
}

.rail-logs-wrap {
  flex: 1 1 0;
  min-height: 180px;
  display: flex;
  flex-direction: column;
  overflow: hidden;
  padding: 8px 10px 10px;
}

@media (max-width: 1024px) {
  .control-strip {
    flex-wrap: wrap;
  }

  .hero-card {
    min-height: 480px;
  }

  .rail-card {
    max-height: 640px;
  }
}
</style>
