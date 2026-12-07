import { shortProxyLabel } from '@/utils/format'
import { computed, reactive, ref } from 'vue'
import { ApiError, authApi, bootstrapApi, browserApi, setUnauthorizedHandler } from '@/api/client'
import type {
  AddressItem,
  BootstrapData,
  BrowserState,
  CardItem,
  CatalogData,
  EmailItem,
  EventItem,
  FeaturesInfo,
  PhoneItem,
  PresetItem,
  NotifySettings,
  SolverSettings,
  ProxyItem,
  ProxyPoolSnapshot,
  StageMeta,
  TaskItem,
} from '@/types/api'
import { isActiveSessionStatus } from '@/utils/format'

export type SseStatus = 'connected' | 'reconnecting' | 'disconnected'

export const DEFAULT_STAGES: StageMeta[] = [
  { id: 'stage1_basic', phase: 1, label: 'Basic Identity', zh_label: '基础信息' },
  { id: 'stage1_captcha', phase: 1, label: 'Image Challenge', zh_label: '人机验证' },
  { id: 'stage1_email', phase: 1, label: 'Email Verification', zh_label: '邮箱验证' },
  { id: 'stage2_account', phase: 2, label: 'Account & Region', zh_label: '账号与区域' },
  { id: 'stage2_address', phase: 2, label: 'Billing Address', zh_label: '账单地址' },
  { id: 'stage3_payment', phase: 3, label: 'Payment Card', zh_label: '支付验证' },
  { id: 'stage3_submit', phase: 3, label: 'Final Submit', zh_label: '提交试用' },
]

const state = reactive<{
  authenticated: boolean
  authChecked: boolean
  loading: boolean
  sseStatus: SseStatus
  stages: StageMeta[]
  catalog: CatalogData
  proxies: ProxyItem[]
  cards: CardItem[]
  addresses: AddressItem[]
  phones: PhoneItem[]
  emails: EmailItem[]
  presets: PresetItem[]
  tasks: TaskItem[]
  browser: BrowserState | null
  sessions: BrowserState[]
  events: EventItem[]
  features: FeaturesInfo
  proxyPool: ProxyPoolSnapshot | null
  notify: NotifySettings | null
  solver: SolverSettings | null
}>({
  authenticated: false,
  authChecked: false,
  loading: false,
  sseStatus: 'disconnected',
  stages: [...DEFAULT_STAGES],
  catalog: {
    countries: [],
    home_regions: [],
    us_states: [],
    card_brands: [],
  },
  proxies: [],
  cards: [],
  addresses: [],
  phones: [],
  emails: [],
  presets: [],
  tasks: [],
  browser: null,
  sessions: [],
  events: [],
  features: {
    mailhub: false,
    captcha_solver: false,
    captcha_provider: '',
    captcha_model: '',
    novnc: false,
    telegram: false,
    default_proxy: '',
    scheduler: true,
    max_concurrent_sessions: 4,
  },
  proxyPool: null,
  notify: null,
  solver: null,
})

const selectedTaskId = ref<string>('')
let eventSource: EventSource | null = null
let reconnectTimer: ReturnType<typeof setTimeout> | null = null

function upsertSession(br: BrowserState | null | undefined) {
  if (!br || !br.task_id) return
  const idx = state.sessions.findIndex((s) => s.task_id === br.task_id)
  if (idx >= 0) {
    state.sessions.splice(idx, 1, br)
  } else {
    state.sessions.push(br)
  }
}

function applyStatePatch(patch?: Partial<BootstrapData> | null) {
  if (!patch || typeof patch !== 'object') return
  if (Array.isArray(patch.stages) && patch.stages.length > 0) {
    state.stages = patch.stages
  }
  if (patch.catalog) state.catalog = patch.catalog
  if (Array.isArray(patch.proxies)) state.proxies = patch.proxies
  if (Array.isArray(patch.cards)) state.cards = patch.cards
  if (Array.isArray(patch.addresses)) state.addresses = patch.addresses
  if (Array.isArray(patch.phones)) state.phones = patch.phones
  if (Array.isArray(patch.emails)) state.emails = patch.emails
  if (Array.isArray(patch.presets)) state.presets = patch.presets
  if (Array.isArray(patch.tasks)) state.tasks = patch.tasks
  if ('browser' in patch && patch.browser !== undefined) state.browser = patch.browser
  if (Array.isArray(patch.sessions)) {
    state.sessions = patch.sessions
  } else if (patch.browser?.task_id) {
    upsertSession(patch.browser)
  }
  if (Array.isArray(patch.events)) state.events = patch.events
  if (patch.features) state.features = patch.features
  if (patch.proxy_pool !== undefined) state.proxyPool = patch.proxy_pool ?? null
  if (patch.notify !== undefined) state.notify = patch.notify ?? null
  if (patch.solver !== undefined) state.solver = patch.solver ?? null

  // Keep selectedTaskId pointing at focused browser task or a valid task
  if (
    state.browser?.task_id &&
    (!selectedTaskId.value || !state.tasks.some((t) => t.id === selectedTaskId.value))
  ) {
    selectedTaskId.value = state.browser.task_id
  } else if (!selectedTaskId.value && state.tasks.length > 0) {
    selectedTaskId.value = state.tasks[0].id
  } else if (selectedTaskId.value && !state.tasks.some((t) => t.id === selectedTaskId.value)) {
    selectedTaskId.value = state.tasks[0]?.id ?? ''
  }
}

function stopStream() {
  if (reconnectTimer) {
    clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
  if (eventSource) {
    eventSource.close()
    eventSource = null
  }
  state.sseStatus = 'disconnected'
}

function startStream() {
  if (!state.authenticated) return
  stopStream()
  state.sseStatus = 'reconnecting'

  const es = new EventSource('/api/stream')
  eventSource = es

  es.onopen = () => {
    state.sseStatus = 'connected'
  }

  es.addEventListener('state', (ev: MessageEvent) => {
    state.sseStatus = 'connected'
    try {
      const data = JSON.parse(ev.data) as Partial<BootstrapData>
      applyStatePatch(data)
    } catch {
      // ignore malformed payload
    }
  })

  es.addEventListener('browser', (ev: MessageEvent) => {
    state.sseStatus = 'connected'
    try {
      const data = JSON.parse(ev.data) as
        | BrowserState
        | { browser?: BrowserState; sessions?: BrowserState[] }
      if ('sessions' in data && Array.isArray(data.sessions)) {
        state.sessions = data.sessions
      }
      const br = 'browser' in data ? data.browser : (data as BrowserState)
      if (br) {
        if (!selectedTaskId.value && br.task_id) {
          selectedTaskId.value = br.task_id
        }
        // Only overwrite focused state.browser if it matches focused or no focused task
        if (!state.browser?.task_id || !br.task_id || state.browser.task_id === br.task_id) {
          state.browser = br
        }
        upsertSession(br)
      }
    } catch {
      // ignore malformed payload
    }
  })

  es.addEventListener('event', (ev: MessageEvent) => {
    state.sseStatus = 'connected'
    try {
      const item = JSON.parse(ev.data) as EventItem
      state.events = [item, ...state.events].slice(0, 150)
    } catch {
      // ignore malformed payload
    }
  })

  es.onerror = () => {
    if (eventSource !== es) return
    es.close()
    eventSource = null
    if (!state.authenticated) {
      state.sseStatus = 'disconnected'
      return
    }
    state.sseStatus = 'reconnecting'
    reconnectTimer = setTimeout(() => {
      if (state.authenticated) {
        startStream()
      }
    }, 3000)
  }
}

async function loadBootstrap(): Promise<boolean> {
  state.loading = true
  try {
    const data = await bootstrapApi.get()
    applyStatePatch(data)
    state.authenticated = true
    state.authChecked = true
    if (!eventSource) {
      startStream()
    }
    return true
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      state.authenticated = false
      state.authChecked = true
      stopStream()
      return false
    }
    state.authChecked = true
    throw err
  } finally {
    state.loading = false
  }
}

async function login(password: string) {
  await authApi.login(password)
  state.authenticated = true
  await loadBootstrap()
}

async function logout() {
  stopStream()
  try {
    await authApi.logout()
  } catch {
    // ignore logout error
  }
  state.authenticated = false
}

setUnauthorizedHandler(() => {
  state.authenticated = false
  stopStream()
})

export function useAppState() {
  const allSessions = computed<BrowserState[]>(() => {
    if (state.sessions.length > 0) return state.sessions
    if (state.browser?.task_id) return [state.browser]
    return []
  })

  const runningSessions = computed<BrowserState[]>(() =>
    allSessions.value.filter((s) => isActiveSessionStatus(s.status)),
  )

  const activeSessionCount = computed<number>(() => runningSessions.value.length)

  const maxConcurrentSessions = computed<number>(
    () => state.features.max_concurrent_sessions || 4,
  )

  const isAtSessionLimit = computed<boolean>(
    () => activeSessionCount.value >= maxConcurrentSessions.value,
  )

  function getSessionForTask(taskId?: string | null): BrowserState | null {
    if (!taskId) return null
    const found = allSessions.value.find((s) => s.task_id === taskId)
    if (found) return found
    if (state.browser?.task_id === taskId) return state.browser
    return null
  }

  async function focusBrowserSession(taskId: string) {
    selectedTaskId.value = taskId
    const existing = getSessionForTask(taskId)
    if (!existing || !isActiveSessionStatus(existing.status)) return
    try {
      const res = await browserApi.focus(taskId)
      if (res.state) applyStatePatch(res.state)
      if (res.sessions) state.sessions = res.sessions
      if (res.browser) state.browser = res.browser
    } catch {
      // Backend might have closed the session between clicks; SSE will reconcile
    }
  }

  const activeTask = computed<TaskItem | null>(() => {
    const activeId = state.browser?.task_id || runningSessions.value[0]?.task_id
    if (activeId) {
      const found = state.tasks.find((t) => t.id === activeId)
      if (found) return found
    }
    return null
  })

  const selectedTask = computed<TaskItem | null>(() => {
    if (!selectedTaskId.value) return activeTask.value ?? state.tasks[0] ?? null
    return state.tasks.find((t) => t.id === selectedTaskId.value) ?? state.tasks[0] ?? null
  })

  const isBrowserBusy = computed<boolean>(() => {
    if (activeSessionCount.value > 0) return true
    const st = state.browser?.status || 'idle'
    return isActiveSessionStatus(st)
  })

  /** Human name for a proxy URL: the pool node / preset label, else the short ":port" form. */
  function proxyDisplayName(url?: string | null): string {
    const raw = (url || '').trim()
    if (!raw) return '直连'
    const found = state.proxies.find((p) => p.url === raw)
    if (found) return found.label
    return shortProxyLabel(raw)
  }

  return {
    state,
    proxyDisplayName,
    selectedTaskId,
    allSessions,
    runningSessions,
    activeSessionCount,
    maxConcurrentSessions,
    isAtSessionLimit,
    activeTask,
    selectedTask,
    isBrowserBusy,
    getSessionForTask,
    focusBrowserSession,
    loadBootstrap,
    applyStatePatch,
    startStream,
    stopStream,
    login,
    logout,
  }
}
