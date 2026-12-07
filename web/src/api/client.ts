import type {
  AddressItem,
  AddressPayload,
  BootstrapData,
  BrowserState,
  CardImportResult,
  CardItem,
  CardPayload,
  EmailCheckResult,
  EmailItem,
  EmailPayload,
  PhoneItem,
  PhonePayload,
  PresetItem,
  PresetPayload,
  NotifySettings,
  NotifyUpdatePayload,
  SolverSettings,
  SolverUpdatePayload,
  PoolSubscriptionResult,
  ProxyItem,
  ProxyPoolSnapshot,
  ProxyTestResult,
  ScreenshotMeta,
  SystemStatus,
  CacheTrimResult,
  TaskItem,
  TaskPayload,
  TaskRun,
  TaskSchedule,
} from '@/types/api'

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

let onUnauthorized: (() => void) | null = null

export function setUnauthorizedHandler(handler: () => void) {
  onUnauthorized = handler
}

async function apiFetch<T>(
  path: string,
  options: {
    method?: string
    body?: unknown
    skipAuthRedirect?: boolean
  } = {},
): Promise<T> {
  const { method = 'GET', body, skipAuthRedirect = false } = options
  const headers: Record<string, string> = {
    Accept: 'application/json',
  }
  const init: RequestInit = {
    method,
    credentials: 'same-origin',
    headers,
  }
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    init.body = JSON.stringify(body)
  }

  const res = await fetch(path, init)
  let payload: unknown = null
  const contentType = res.headers.get('content-type') || ''
  if (contentType.includes('application/json')) {
    try {
      payload = await res.json()
    } catch {
      payload = null
    }
  } else {
    const text = await res.text()
    payload = text ? { error: text } : null
  }

  if (res.status === 401) {
    if (!skipAuthRedirect && onUnauthorized) {
      onUnauthorized()
    }
    const msg =
      (payload && typeof payload === 'object' && 'error' in payload && String((payload as { error: unknown }).error)) ||
      '请先登录控制面板'
    throw new ApiError(401, msg)
  }

  if (!res.ok) {
    const msg =
      (payload && typeof payload === 'object' && 'error' in payload && String((payload as { error: unknown }).error)) ||
      `请求失败 (${res.status})`
    throw new ApiError(res.status, msg)
  }

  return payload as T
}

export const authApi = {
  login(password: string) {
    return apiFetch<{ ok: boolean }>('/api/login', {
      method: 'POST',
      body: { password },
      skipAuthRedirect: true,
    })
  },
  logout() {
    return apiFetch<{ ok: boolean }>('/api/logout', {
      method: 'POST',
      body: {},
      skipAuthRedirect: true,
    })
  },
}

export const bootstrapApi = {
  get() {
    return apiFetch<BootstrapData>('/api/bootstrap')
  },
}

export const tasksApi = {
  list() {
    return apiFetch<{ tasks: TaskItem[] }>('/api/tasks')
  },
  create(payload: TaskPayload) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>('/api/tasks', {
      method: 'POST',
      body: payload,
    })
  },
  update(id: string, payload: Partial<TaskPayload>) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}`,
      {
        method: 'PUT',
        body: payload,
      },
    )
  },
  remove(id: string) {
    return apiFetch<{ ok: boolean; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    )
  },
  generatePassword() {
    return apiFetch<{ password: string }>('/api/tasks/generate-password', {
      method: 'POST',
      body: {},
    })
  },
  start(id: string, startStage?: string) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/start`,
      {
        method: 'POST',
        body: startStage ? { start_stage: startStage } : {},
      },
    )
  },
  pause(id: string) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/pause`,
      { method: 'POST', body: {} },
    )
  },
  resume(id: string, advance = false) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/resume`,
      { method: 'POST', body: { advance } },
    )
  },
  retryStage(id: string, stage?: string) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/retry-stage`,
      { method: 'POST', body: stage ? { stage } : {} },
    )
  },
  skipStage(id: string, stage?: string) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/skip-stage`,
      { method: 'POST', body: stage ? { stage } : {} },
    )
  },
  stop(id: string) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/stop`,
      { method: 'POST', body: {} },
    )
  },
  clone(id: string) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/clone`,
      { method: 'POST', body: {} },
    )
  },
  screenshot(id: string, label?: string, caption?: string) {
    return apiFetch<{ screenshot: ScreenshotMeta; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/screenshot`,
      { method: 'POST', body: { label, caption } },
    )
  },
  openLink(id: string, url: string) {
    return apiFetch<{ ok: boolean }>(`/api/tasks/${encodeURIComponent(id)}/open-link`, {
      method: 'POST',
      body: { url },
    })
  },
  checkEmail(id: string) {
    return apiFetch<{ result: EmailCheckResult; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/check-email`,
      { method: 'POST', body: {} },
    )
  },
  schedule(id: string, schedule: Partial<TaskSchedule>) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/schedule`,
      { method: 'POST', body: schedule },
    )
  },
  toPreset(id: string, payload: { name?: string; description?: string; extract_resources?: boolean }) {
    return apiFetch<{ preset: PresetItem; state?: Partial<BootstrapData> }>(
      `/api/tasks/${encodeURIComponent(id)}/to-preset`,
      { method: 'POST', body: payload },
    )
  },
  runs(id: string) {
    return apiFetch<{ runs: TaskRun[] }>(`/api/tasks/${encodeURIComponent(id)}/runs`)
  },
}

export const presetsApi = {
  list() {
    return apiFetch<{ presets: PresetItem[] }>('/api/presets')
  },
  create(payload: PresetPayload) {
    return apiFetch<{ preset: PresetItem; state?: Partial<BootstrapData> }>('/api/presets', {
      method: 'POST',
      body: payload,
    })
  },
  update(id: string, payload: Partial<PresetPayload>) {
    return apiFetch<{ preset: PresetItem; state?: Partial<BootstrapData> }>(
      `/api/presets/${encodeURIComponent(id)}`,
      { method: 'PUT', body: payload },
    )
  },
  remove(id: string) {
    return apiFetch<{ ok: boolean; state?: Partial<BootstrapData> }>(
      `/api/presets/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    )
  },
  clone(id: string) {
    return apiFetch<{ preset: PresetItem; state?: Partial<BootstrapData> }>(
      `/api/presets/${encodeURIComponent(id)}/clone`,
      { method: 'POST', body: {} },
    )
  },
  createTask(
    id: string,
    payload: { name?: string; auto_start?: boolean; schedule?: Partial<TaskSchedule> } = {},
  ) {
    return apiFetch<{ task: TaskItem; state?: Partial<BootstrapData> }>(
      `/api/presets/${encodeURIComponent(id)}/create-task`,
      { method: 'POST', body: payload },
    )
  },
}

export const cardsApi = {
  list() {
    return apiFetch<{ cards: CardItem[] }>('/api/cards')
  },
  create(payload: CardPayload) {
    return apiFetch<{ card: CardItem; cards: CardItem[] }>('/api/cards', {
      method: 'POST',
      body: payload,
    })
  },
  update(id: string, payload: Partial<CardPayload>) {
    return apiFetch<{ card: CardItem; cards: CardItem[] }>(
      `/api/cards/${encodeURIComponent(id)}`,
      { method: 'PUT', body: payload },
    )
  },
  remove(id: string) {
    return apiFetch<{ ok: boolean; cards: CardItem[] }>(
      `/api/cards/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    )
  },
  importBulk(text: string) {
    return apiFetch<CardImportResult>('/api/cards/import', {
      method: 'POST',
      body: { text },
    })
  },
}

export const addressesApi = {
  list() {
    return apiFetch<{ addresses: AddressItem[] }>('/api/addresses')
  },
  create(payload: AddressPayload) {
    return apiFetch<{ address: AddressItem; state?: Partial<BootstrapData> }>('/api/addresses', {
      method: 'POST',
      body: payload,
    })
  },
  update(id: string, payload: Partial<AddressPayload>) {
    return apiFetch<{ address: AddressItem; state?: Partial<BootstrapData> }>(
      `/api/addresses/${encodeURIComponent(id)}`,
      { method: 'PUT', body: payload },
    )
  },
  remove(id: string) {
    return apiFetch<{ ok: boolean; state?: Partial<BootstrapData> }>(
      `/api/addresses/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    )
  },
}

export const phonesApi = {
  list() {
    return apiFetch<{ phones: PhoneItem[] }>('/api/phones')
  },
  create(payload: PhonePayload) {
    return apiFetch<{ phone: PhoneItem; state?: Partial<BootstrapData> }>('/api/phones', {
      method: 'POST',
      body: payload,
    })
  },
  update(id: string, payload: Partial<PhonePayload>) {
    return apiFetch<{ phone: PhoneItem; state?: Partial<BootstrapData> }>(
      `/api/phones/${encodeURIComponent(id)}`,
      { method: 'PUT', body: payload },
    )
  },
  remove(id: string) {
    return apiFetch<{ ok: boolean; state?: Partial<BootstrapData> }>(
      `/api/phones/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    )
  },
}

export const emailsApi = {
  list() {
    return apiFetch<{ emails: EmailItem[] }>('/api/emails')
  },
  create(payload: EmailPayload) {
    return apiFetch<{ email: EmailItem; state?: Partial<BootstrapData> }>('/api/emails', {
      method: 'POST',
      body: payload,
    })
  },
  update(id: string, payload: Partial<EmailPayload>) {
    return apiFetch<{ email: EmailItem; state?: Partial<BootstrapData> }>(
      `/api/emails/${encodeURIComponent(id)}`,
      { method: 'PUT', body: payload },
    )
  },
  remove(id: string) {
    return apiFetch<{ ok: boolean; state?: Partial<BootstrapData> }>(
      `/api/emails/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    )
  },
  check(id: string) {
    return apiFetch<{ result: EmailCheckResult; email: EmailItem; state?: Partial<BootstrapData> }>(
      `/api/emails/${encodeURIComponent(id)}/check`,
      { method: 'POST', body: {} },
    )
  },
}

export const proxiesApi = {
  list() {
    return apiFetch<{ proxies: ProxyItem[] }>('/api/proxies')
  },
  create(payload: { label: string; url: string }) {
    return apiFetch<{ proxy: ProxyItem; proxies: ProxyItem[] }>('/api/proxies', {
      method: 'POST',
      body: payload,
    })
  },
  remove(id: string) {
    return apiFetch<{ ok: boolean; proxies: ProxyItem[] }>(
      `/api/proxies/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    )
  },
  test(url: string) {
    return apiFetch<ProxyTestResult>('/api/proxies/test', {
      method: 'POST',
      body: { url },
    })
  },
}

export const proxyPoolApi = {
  get() {
    return apiFetch<{ pool: ProxyPoolSnapshot }>('/api/proxy-pool')
  },
  log() {
    return apiFetch<{ log: string }>('/api/proxy-pool/log')
  },
  importText(text: string) {
    return apiFetch<{ result: PoolSubscriptionResult; pool: ProxyPoolSnapshot }>('/api/proxy-pool/import', {
      method: 'POST',
      body: { text },
    })
  },
  addSubscription(payload: { name: string; url: string; auto_update_hours: number }) {
    return apiFetch<{ result: PoolSubscriptionResult; pool: ProxyPoolSnapshot }>(
      '/api/proxy-pool/subscriptions',
      { method: 'POST', body: payload },
    )
  },
  updateSubscription(
    id: string,
    payload: Partial<{ name: string; url: string; auto_update_hours: number; enabled: boolean }>,
  ) {
    return apiFetch<{ pool: ProxyPoolSnapshot }>(`/api/proxy-pool/subscriptions/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: payload,
    })
  },
  refreshSubscription(id: string) {
    return apiFetch<{ result: PoolSubscriptionResult; pool: ProxyPoolSnapshot }>(
      `/api/proxy-pool/subscriptions/${encodeURIComponent(id)}/refresh`,
      { method: 'POST', body: {} },
    )
  },
  removeSubscription(id: string) {
    return apiFetch<{ removed_nodes: number; pool: ProxyPoolSnapshot }>(
      `/api/proxy-pool/subscriptions/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    )
  },
  updateNode(id: string, payload: Partial<{ name: string; enabled: boolean }>) {
    return apiFetch<{ pool: ProxyPoolSnapshot }>(`/api/proxy-pool/nodes/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: payload,
    })
  },
  removeNodes(ids: string[]) {
    return apiFetch<{ removed: number; pool: ProxyPoolSnapshot }>('/api/proxy-pool/nodes/delete', {
      method: 'POST',
      body: { ids },
    })
  },
  removeFailed() {
    return apiFetch<{ removed: number; pool: ProxyPoolSnapshot }>('/api/proxy-pool/nodes/delete', {
      method: 'POST',
      body: { failed: true },
    })
  },
  test(ids?: string[]) {
    return apiFetch<{ started: number; pool: ProxyPoolSnapshot }>('/api/proxy-pool/test', {
      method: 'POST',
      body: ids ? { ids } : {},
    })
  },
  restart() {
    return apiFetch<{ error: string; pool: ProxyPoolSnapshot }>('/api/proxy-pool/restart', {
      method: 'POST',
      body: {},
    })
  },
}

export const notifyApi = {
  get() {
    return apiFetch<{ notify: NotifySettings }>('/api/settings/notify')
  },
  update(payload: NotifyUpdatePayload) {
    return apiFetch<{ notify: NotifySettings }>('/api/settings/notify', { method: 'PUT', body: payload })
  },
  test(channel: 'telegram' | 'bark') {
    return apiFetch<{ ok: boolean; error: string }>('/api/settings/notify/test', {
      method: 'POST',
      body: { channel },
    })
  },
}

export const solverApi = {
  get() {
    return apiFetch<{ solver: SolverSettings }>('/api/settings/solver')
  },
  update(payload: SolverUpdatePayload) {
    return apiFetch<{ solver: SolverSettings }>('/api/settings/solver', { method: 'PUT', body: payload })
  },
  /** 标准 OpenAI / Anthropic 模型列表；不传的字段用已保存的配置 */
  models(payload: Pick<SolverUpdatePayload, 'provider' | 'api_base' | 'api_key'> = {}) {
    return apiFetch<{ models: string[] }>('/api/settings/solver/models', { method: 'POST', body: payload })
  },
}

export const browserApi = {
  focus(taskId: string) {
    return apiFetch<{
      browser: BrowserState | null
      sessions?: BrowserState[]
      state?: Partial<BootstrapData>
    }>('/api/browser/focus', {
      method: 'POST',
      body: { task_id: taskId },
    })
  },
  stop(taskId?: string) {
    return apiFetch<{
      browser: BrowserState | null
      sessions?: BrowserState[]
      state?: Partial<BootstrapData>
    }>('/api/browser/stop', {
      method: 'POST',
      body: taskId ? { task_id: taskId } : {},
    })
  },
}

export const systemApi = {
  status() {
    return apiFetch<{ system: SystemStatus }>('/api/system')
  },
  trimCache() {
    return apiFetch<{ result: CacheTrimResult }>('/api/system/trim-cache', { method: 'POST', body: {} })
  },
}
