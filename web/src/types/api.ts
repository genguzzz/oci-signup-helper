export type StageStatus =
  | 'pending'
  | 'running'
  | 'paused'
  | 'awaiting_human'
  | 'completed'
  | 'failed'
  | 'skipped'
  | 'stopped'

export interface StageMeta {
  id: string
  phase: number
  label: string
  zh_label: string
}

export interface StageState {
  id: string
  status: StageStatus
  attempts: number
  started_at?: string | null
  finished_at?: string | null
  duration_ms?: number | null
  detail?: string
  blocker?: Blocker | null
  last_error?: string
  screenshot_ids: string[]
  output?: Record<string, unknown>
}

export interface NetworkErrorEntry {
  code: string
  http_status: number
  title: string
  category: string
  endpoint: string
  message: string
  hint?: string
  stage?: string
  at: string
}

export interface Blocker {
  stage: string
  reason: string
  hint: string
  error_code?: string
  network_error?: NetworkErrorEntry | null
  screenshot_id?: string | null
  screenshot_url?: string | null
  occurred_at?: string | null
}

export interface ScreenshotMeta {
  id: string
  filename: string
  stage: string
  label: string
  caption: string
  taken_at: string
  url: string
}

export type LogLevel = 'info' | 'warn' | 'error' | 'success'

export interface LogEntry {
  at: string
  level: LogLevel | string
  stage: string
  message: string
  screenshot_id?: string | null
}

export interface BrowserState {
  task_id: string | null
  run_id: string | null
  status: string
  detail: string
  current_stage: string | null
  completed_stages: string[]
  stage_states: Record<string, StageState>
  blocker: Blocker | null
  network_errors?: NetworkErrorEntry[]
  screenshots: ScreenshotMeta[]
  log: LogEntry[]
  updated_at: string | null
  novnc_url: string
  display?: string
  proxy_url?: string
  browser_kernel?: string
  filled_fields: string[]
  captcha_present: boolean
  captcha_solved: boolean
  result_summary: string
  error: string
  has_screenshot: boolean
  latest_screenshot_url: string
}

export interface CountryInfo {
  name: string
  label: string
  locale: string
  timezone: string
}

export interface HomeRegionInfo {
  name: string
  query: string
  group: string
}

export interface CardBrandInfo {
  id: string
  label: string
  code: string
}

export interface CatalogItem {
  id: string
  label: string
  group?: string
}

export interface BrowserKernelInfo {
  id: string
  label: string
  engine: string
  description?: string
}

export interface CatalogData {
  countries: CountryInfo[]
  locales: CatalogItem[]
  timezones: CatalogItem[]
  home_regions: HomeRegionInfo[]
  us_states: string[]
  card_brands: CardBrandInfo[]
  browser_kernels?: BrowserKernelInfo[]
}

export interface FeaturesInfo {
  mailhub: boolean
  captcha_solver: boolean
  captcha_provider?: string
  captcha_model?: string
  novnc: boolean
  telegram: boolean
  default_proxy: string
  default_browser_kernel?: string
  available_kernels?: Record<string, boolean>
  scheduler: boolean
  max_concurrent_sessions?: number
  bark?: boolean
  singbox?: boolean
}

export interface TaskProfile {
  country: string
  account_type: string
  first_name: string
  last_name: string
  alternate_name?: string
  email: string
  password: string
  /** Required on the account page for some countries (Japan); blank uses the default */
  department_name?: string
  /** Shown next to Department Name; blank uses the default */
  job_title?: string
  account_name: string
  home_region: string
  address_line1: string
  address_line2: string
  city: string
  state_province: string
  postal_code: string
  county: string
  phone: string
  locale: string
  timezone_id: string
}

export interface TaskOptions {
  auto_solve_captcha: boolean
  auto_email_verify: boolean
  auto_submit_payment: boolean
  auto_start_trial: boolean
}

export type ScheduleMode = 'manual' | 'once' | 'interval' | 'daily' | 'cron'

export interface TaskSchedule {
  enabled: boolean
  mode: ScheduleMode
  run_at?: string | null
  interval_minutes?: number
  daily_time?: string
  cron?: string
  next_run_at?: string | null
  last_triggered_at?: string | null
  run_count?: number
  max_runs?: number
}

export interface TaskRun {
  run_id: string
  task_id?: string
  task_name?: string
  trigger?: string
  status: string
  started_at?: string | null
  finished_at?: string | null
  current_stage?: string | null
  completed_stages: string[]
  stage_states: Record<string, StageState>
  blocker: Blocker | null
  result_summary: string
  error: string
  logs: LogEntry[]
  screenshots: ScreenshotMeta[]
}

/** Light row from GET /api/runs: one run across all tasks, live or archived. */
export interface RunSummary {
  run_id: string
  task_id: string
  task_name: string
  /** false when the full record (logs, screenshots) is gone: task deleted or run trimmed */
  task_exists: boolean
  trigger: string
  start_stage: string
  status: string
  current_stage: string
  completed_stages: string[]
  blocker_stage: string
  error: string
  result_summary: string
  started_at: string | null
  finished_at: string | null
  duration_ms: number | null
  stage_ms: Record<string, number>
  log_count: number
  screenshot_count: number
  preset_id: string
  country: string
  home_region: string
  /** 收验证邮件的邮箱（小写） */
  email: string
  /** 账单地址：街道、城市、州省 */
  address: string
  account_type: string
  proxy: string
  card_brand: string
  /** 运行开始时任务上的标签 */
  tags?: string[]
}

/** 任务的筛选维度取值，与执行记录同一套口径（后端 run_meta） */
export interface TaskFacets {
  email: string
  address: string
  country: string
  home_region: string
  proxy: string
  card_brand: string
}

export interface TaskItem {
  id: string
  name: string
  tags?: string[]
  facets?: TaskFacets
  preset_id?: string
  status: string
  detail?: string
  current_stage?: string | null
  completed_stages?: string[]
  stage_states?: Record<string, StageState>
  blocker?: Blocker | null
  network_errors?: NetworkErrorEntry[]
  result_summary?: string
  error?: string
  profile: TaskProfile
  card_id: string
  proxy_url: string
  browser_kernel?: string
  options: TaskOptions
  schedule?: TaskSchedule
  run_count?: number
  last_run_id?: string | null
  last_screenshots?: ScreenshotMeta[]
  last_logs?: LogEntry[]
  created_at?: string
  updated_at?: string
}

export interface PresetItem {
  id: string
  name: string
  description: string
  profile: TaskProfile
  card_id: string
  address_id?: string
  email_id?: string
  phone_id?: string
  proxy_url: string
  browser_kernel?: string
  options: TaskOptions
  created_at?: string
  updated_at?: string
}

export interface CardItem {
  id: string
  label: string
  brand: string
  brand_label: string
  cardholder_name: string
  cardholder_first: string
  cardholder_last: string
  last4: string
  masked: string
  exp_month: string
  exp_year: string
  luhn_valid: boolean
  notes: string
  used_count: number
  last_used_at?: string | null
  created_at?: string
  updated_at?: string
}

export interface AddressItem {
  id: string
  label: string
  country: string
  address_line1: string
  address_line2: string
  city: string
  state_province: string
  postal_code: string
  county: string
  locale: string
  timezone_id: string
  notes: string
  created_at?: string
  updated_at?: string
}

export type ContactStatus = 'active' | 'used' | 'retired'
export type EmailProvider = 'mailhub' | 'gmail' | 'nodeseek' | 'custom'

export interface PhoneItem {
  id: string
  label: string
  country_code: string
  number: string
  status: ContactStatus
  notes: string
  used_count?: number
  created_at?: string
  updated_at?: string
}

export interface EmailItem {
  id: string
  label: string
  address: string
  provider: EmailProvider
  status: ContactStatus
  notes: string
  used_count?: number
  last_checked_at?: string | null
  last_check_notice?: string
  created_at?: string
  updated_at?: string
}

export interface ProxyItem {
  id: string
  label: string
  url: string
  custom?: boolean
  /** custom = added by hand, pool = served by the sing-box proxy pool, absent = env / preset */
  source?: 'custom' | 'pool'
  group?: string
  protocol?: string
  test?: NodeTestResult | null
}

export interface NodeTestResult {
  ok: boolean
  latency_ms?: number
  ip?: string
  city?: string
  region?: string
  country?: string
  org?: string
  error?: string
  tested_at?: string
}

export interface PoolNode {
  id: string
  name: string
  protocol: string
  server: string
  server_port: number
  tls: boolean
  transport: string
  local_port: number
  url: string
  enabled: boolean
  source_id: string
  source_name: string
  test: NodeTestResult | null
  created_at: string
}

export interface PoolSubscriptionResult {
  added: number
  duplicates: number
  removed: number
  renamed?: number
  overflow?: number
  skipped: number
  skip_reasons?: string[]
  info_nodes: number
  format: string
  apply_error?: string
}

export interface PoolSubscription {
  id: string
  name: string
  url_masked: string
  auto_update_hours: number
  enabled: boolean
  node_count: number
  updated_at: string
  last_error: string
  last_result?: PoolSubscriptionResult | null
  userinfo: { upload?: number; download?: number; total?: number; expire?: number }
  created_at: string
}

export interface PoolStatus {
  available: boolean
  version: string
  running: boolean
  pid?: number | null
  started_at?: string
  error: string
  node_count: number
  enabled_count: number
  subscription_count: number
  testing: boolean
  port_base: number
}

export interface ProxyPoolSnapshot {
  status: PoolStatus
  subscriptions: PoolSubscription[]
  nodes: PoolNode[]
}

export type NotifyChannelState = 'ok' | 'disabled' | 'not_configured'

export interface NotifyLastSend {
  ok: string
  event: string
  error: string
}

export interface NotifySettings {
  telegram: {
    enabled: boolean
    chat_id: string
    proxy_url: string
    has_token: boolean
    token_hint: string
    state: NotifyChannelState
    last?: NotifyLastSend | null
  }
  bark: {
    enabled: boolean
    group: string
    sound: string
    icon: string
    proxy_url: string
    device_count: number
    device_hints: string[]
    state: NotifyChannelState
    last?: NotifyLastSend | null
  }
  events: string[]
  all_events: string[]
  include_detail: boolean
}

export type SolverProvider = 'openai' | 'anthropic'

export interface SolverSettings {
  enabled: boolean
  provider: SolverProvider
  api_base: string
  model: string
  max_rounds: number
  has_key: boolean
  key_hint: string
  ready: boolean
  source: 'env' | 'panel'
}

export interface SolverUpdatePayload {
  enabled?: boolean
  provider?: SolverProvider
  api_base?: string
  api_key?: string
  model?: string
  max_rounds?: number
}

export interface NotifyUpdatePayload {
  telegram?: Partial<{
    enabled: boolean
    bot_token: string
    chat_id: string
    proxy_url: string
    clear_token: boolean
  }>
  bark?: Partial<{
    enabled: boolean
    device_urls: string
    group: string
    sound: string
    icon: string
    proxy_url: string
    clear_devices: boolean
  }>
  events?: string[]
  include_detail?: boolean
}

export interface ProxyTestResult {
  ok: boolean
  url: string
  latency_ms?: number
  ip?: string
  city?: string
  region?: string
  country?: string
  org?: string
  timezone?: string
  error?: string
}

export interface EventItem {
  id?: string
  created_at?: string
  level?: string
  type?: string
  task_id?: string
  summary?: string
}

export interface BootstrapData {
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
  sessions?: BrowserState[]
  events: EventItem[]
  features: FeaturesInfo
  proxy_pool?: ProxyPoolSnapshot | null
  notify?: NotifySettings | null
  solver?: SolverSettings | null
}

export interface EmailCheckResult {
  found?: boolean
  has_link?: boolean
  subject?: string
  from?: string
  received_at?: string
  notice?: string
  message?: string
  error?: string
}

export interface CardImportResult {
  imported_count: number
  skipped_count: number
  error_count: number
  imported: CardItem[]
  errors: string[]
  cards: CardItem[]
}

export interface TaskPayload {
  name: string
  tags?: string[]
  preset_id?: string
  profile: TaskProfile
  card_id: string
  proxy_url: string
  browser_kernel?: string
  options: TaskOptions
  schedule?: Partial<TaskSchedule>
}

export interface PresetPayload {
  name: string
  description?: string
  profile: TaskProfile
  card_id: string
  address_id?: string
  email_id?: string
  phone_id?: string
  proxy_url: string
  browser_kernel?: string
  options: TaskOptions
}

export interface CardPayload {
  label?: string
  cardholder_name: string
  brand: string
  number?: string
  cvv?: string
  expiry: string
  notes?: string
}

export interface AddressPayload {
  label?: string
  country: string
  address_line1: string
  address_line2?: string
  city: string
  state_province?: string
  postal_code: string
  county?: string
  locale?: string
  timezone_id?: string
  notes?: string
}

export interface PhonePayload {
  label?: string
  country_code?: string
  number: string
  status?: ContactStatus
  notes?: string
}

export interface EmailPayload {
  label?: string
  address: string
  provider?: EmailProvider
  status?: ContactStatus
  notes?: string
}

// ---- 系统状态（GET /api/system）----

export type ProcessCategory = 'panel' | 'browser' | 'driver' | 'xvfb' | 'vnc' | 'other'

export interface SystemProcess {
  pid: number
  ppid: number
  name: string
  category: ProcessCategory
  role: string
  display: string
  state: string
  threads: number
  cpu_percent: number | null
  uptime: number | null
  rss: number
  pss: number
  uss: number
  swap: number
  cmd: string
}

export interface SystemCategory {
  key: ProcessCategory
  label: string
  count: number
  rss: number
  pss: number
  uss: number
  cpu_percent: number
}

export interface SystemSessionRow {
  task_id: string
  status: string
  current_stage: string
  detail: string
  display: string
  focused: boolean
  updated_at: string
  processes: number
  pss: number
  rss: number
  cpu_percent: number
}

export interface SystemStatus {
  collected_at: number
  supported: boolean
  version?: string
  panel: {
    pid: number
    python: string
    threads: number
    rss?: number
    pss?: number
    uss?: number
    cpu_percent?: number | null
    uptime?: number | null
  }
  sessions: { active: number; max: number; items: SystemSessionRow[] }
  singbox: { running?: boolean; pid?: number | null; version?: string; [key: string]: unknown } | null
  host?: {
    total: number
    available: number
    free: number
    cached: number
    shmem: number
    swap_total: number
    swap_used: number
    load: number[]
    cpus: number
  }
  container?: {
    version: number
    current: number
    working_set?: number
    limit: number | null
    peak: number | null
    stat: Partial<
      Record<'anon' | 'file' | 'kernel' | 'shmem' | 'sock' | 'file_mapped' | 'slab' | 'active_file' | 'inactive_file', number>
    >
  } | null
  cache_trim?: CacheTrimResult | null
  shm?: { total: number; used: number } | null
  totals?: { processes: number; rss: number; pss: number; uss: number; browsers: number; orphans: number }
  categories?: SystemCategory[]
  processes?: SystemProcess[]
}

export interface CacheTrimResult {
  files: number
  bytes: number
  seconds: number
  at: number
  file_cache_before?: number | null
  file_cache_after?: number | null
  freed?: number | null
}
