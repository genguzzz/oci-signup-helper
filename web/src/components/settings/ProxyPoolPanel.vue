<script setup lang="ts">
// 设置 · 代理池：订阅 / 分享链接导入，sing-box 为每个节点开一个本地入口
import { computed, h, reactive, ref } from 'vue'
import {
  NAlert,
  NButton,
  NDataTable,
  NDropdown,
  NEmpty,
  NForm,
  NFormItem,
  NIcon,
  NInput,
  NModal,
  NPopconfirm,
  NProgress,
  NSelect,
  NSpace,
  NSwitch,
  NTag,
  NText,
  NTooltip,
  useDialog,
  useMessage,
  type DataTableColumns,
  type DataTableRowKey,
  type DropdownOption,
  type SelectOption,
} from 'naive-ui'
import {
  AddOutline,
  CloudDownloadOutline,
  CopyOutline,
  CreateOutline,
  EllipsisHorizontal,
  FlashOutline,
  PulseOutline,
  RefreshOutline,
  SearchOutline,
  TrashOutline,
} from '@vicons/ionicons5'
import { proxyPoolApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { PoolNode, PoolSubscription, PoolSubscriptionResult, ProxyPoolSnapshot } from '@/types/api'
import { countryFlag, formatBytes, formatDateTime, formatRelativeTime, latencyType } from '@/utils/format'
import LocalProxyList from './LocalProxyList.vue'

const message = useMessage()
const dialog = useDialog()
const { state } = useAppState()

const pool = computed<ProxyPoolSnapshot | null>(() => state.proxyPool)
const status = computed(() => pool.value?.status)
const nodes = computed<PoolNode[]>(() => pool.value?.nodes ?? [])
const subscriptions = computed<PoolSubscription[]>(() => pool.value?.subscriptions ?? [])

function applyPool(next?: ProxyPoolSnapshot) {
  if (next) state.proxyPool = next
}

function errText(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback
}

function resultText(r: PoolSubscriptionResult): string {
  const parts = [`新增 ${r.added}`]
  if (r.duplicates) parts.push(`去重 ${r.duplicates}`)
  if (r.removed) parts.push(`移除 ${r.removed}`)
  if (r.skipped) parts.push(`跳过 ${r.skipped}`)
  if (r.info_nodes) parts.push(`信息节点 ${r.info_nodes}`)
  if (r.overflow) parts.push(`超出上限 ${r.overflow}`)
  return parts.join(' · ')
}

function reportResult(r: PoolSubscriptionResult, verb: string) {
  if (r.apply_error) {
    message.warning(`${verb}：${resultText(r)}；内核未应用：${r.apply_error.split('\n').pop()}`)
  } else {
    message.success(`${verb}：${resultText(r)}`)
  }
}

// ------------------------------------------------------------------ kernel status

const kernelMeta = computed(() => {
  const st = status.value
  if (!st || !st.available) return { dot: 'pulse-dot--err', text: '未检测到 sing-box 内核' }
  if (st.error) return { dot: 'pulse-dot--err', text: `sing-box ${st.version} · 异常` }
  if (st.running) return { dot: 'pulse-dot--live', text: `sing-box ${st.version} · 运行中` }
  if (st.enabled_count === 0) return { dot: 'pulse-dot--idle', text: `sing-box ${st.version} · 待机（无启用节点）` }
  return { dot: 'pulse-dot--warn', text: `sing-box ${st.version} · 未运行` }
})

const testedCount = computed(() => nodes.value.filter((n) => n.test).length)
const okCount = computed(() => nodes.value.filter((n) => n.test?.ok).length)
const failedCount = computed(() => nodes.value.filter((n) => n.test && !n.test.ok).length)

const restarting = ref(false)
async function restartKernel() {
  restarting.value = true
  try {
    const res = await proxyPoolApi.restart()
    applyPool(res.pool)
    if (res.error) message.error(res.error.split('\n').pop() || '重启失败')
    else message.success('内核已重启')
  } catch (err) {
    message.error(errText(err, '重启失败'))
  } finally {
    restarting.value = false
  }
}

async function showKernelLog() {
  try {
    const res = await proxyPoolApi.log()
    dialog.info({
      title: 'sing-box 日志（最近 60 行）',
      style: 'width: min(760px, 94vw)',
      content: () => h('pre', { class: 'kernel-log mono' }, res.log || '（暂无日志）'),
      positiveText: '关闭',
    })
  } catch (err) {
    message.error(errText(err, '读取日志失败'))
  }
}

async function testNodes(ids?: string[]) {
  try {
    const res = await proxyPoolApi.test(ids)
    applyPool(res.pool)
    message.info(`开始测速 ${res.started} 个节点，结果会自动刷新`)
  } catch (err) {
    message.error(errText(err, '测速失败'))
  }
}

async function removeFailed() {
  try {
    const res = await proxyPoolApi.removeFailed()
    applyPool(res.pool)
    message.success(`已删除 ${res.removed} 个不可用节点`)
  } catch (err) {
    message.error(errText(err, '删除失败'))
  }
}

const moreOptions = computed<DropdownOption[]>(() => [
  { label: `删除不可用节点（${failedCount.value}）`, key: 'remove-failed', disabled: failedCount.value === 0 },
  { label: '重启内核', key: 'restart', disabled: !status.value?.available },
  { label: '查看内核日志', key: 'log', disabled: !status.value?.available },
])

function onMore(key: string) {
  if (key === 'remove-failed') {
    dialog.warning({
      title: '删除不可用节点',
      content: `将删除最近一次测速失败的 ${failedCount.value} 个节点。订阅节点在下次更新订阅时会重新加入。`,
      positiveText: '删除',
      negativeText: '取消',
      onPositiveClick: removeFailed,
    })
  } else if (key === 'restart') {
    restartKernel()
  } else if (key === 'log') {
    showKernelLog()
  }
}

// ------------------------------------------------------------------ import modal

const importOpen = ref(false)
const importText = ref('')
const importing = ref(false)
const importResult = ref<PoolSubscriptionResult | null>(null)

function openImport() {
  importText.value = ''
  importResult.value = null
  importOpen.value = true
}

async function doImport() {
  if (!importText.value.trim()) {
    message.warning('请粘贴节点内容')
    return
  }
  importing.value = true
  try {
    const res = await proxyPoolApi.importText(importText.value)
    applyPool(res.pool)
    importResult.value = res.result
    reportResult(res.result, '导入完成')
    if (res.result.added > 0 && !res.result.skipped) importOpen.value = false
  } catch (err) {
    message.error(errText(err, '导入失败'))
  } finally {
    importing.value = false
  }
}

// ------------------------------------------------------------------ subscription modal

const AUTO_UPDATE_OPTIONS: SelectOption[] = [
  { label: '不自动更新', value: 0 },
  { label: '每 6 小时', value: 6 },
  { label: '每 12 小时', value: 12 },
  { label: '每 24 小时', value: 24 },
  { label: '每 3 天', value: 72 },
]

const subOpen = ref(false)
const subSaving = ref(false)
const editingSub = ref<PoolSubscription | null>(null)
const subForm = reactive({ name: '', url: '', auto_update_hours: 24 })

function openSub(sub?: PoolSubscription) {
  editingSub.value = sub ?? null
  subForm.name = sub?.name ?? ''
  subForm.url = ''
  subForm.auto_update_hours = sub?.auto_update_hours ?? 24
  subOpen.value = true
}

async function saveSub() {
  subSaving.value = true
  try {
    if (editingSub.value) {
      const payload: { name: string; auto_update_hours: number; url?: string } = {
        name: subForm.name.trim(),
        auto_update_hours: subForm.auto_update_hours,
      }
      if (subForm.url.trim()) payload.url = subForm.url.trim()
      const res = await proxyPoolApi.updateSubscription(editingSub.value.id, payload)
      applyPool(res.pool)
      message.success('订阅已保存')
    } else {
      if (!subForm.url.trim()) {
        message.warning('请输入订阅地址')
        return
      }
      const res = await proxyPoolApi.addSubscription({
        name: subForm.name.trim(),
        url: subForm.url.trim(),
        auto_update_hours: subForm.auto_update_hours,
      })
      applyPool(res.pool)
      reportResult(res.result, '订阅已添加')
    }
    subOpen.value = false
  } catch (err) {
    message.error(errText(err, '保存失败'))
  } finally {
    subSaving.value = false
  }
}

const refreshingSub = ref<string | null>(null)
async function refreshSub(sub: PoolSubscription) {
  refreshingSub.value = sub.id
  try {
    const res = await proxyPoolApi.refreshSubscription(sub.id)
    applyPool(res.pool)
    reportResult(res.result, `「${sub.name}」已更新`)
  } catch (err) {
    message.error(errText(err, '更新失败'))
  } finally {
    refreshingSub.value = null
  }
}

async function removeSub(sub: PoolSubscription) {
  try {
    const res = await proxyPoolApi.removeSubscription(sub.id)
    applyPool(res.pool)
    message.success(`已删除订阅及其 ${res.removed_nodes} 个节点`)
  } catch (err) {
    message.error(errText(err, '删除失败'))
  }
}

function usagePercent(sub: PoolSubscription): number | null {
  const u = sub.userinfo
  if (!u?.total) return null
  return Math.min(100, Math.round((((u.upload ?? 0) + (u.download ?? 0)) / u.total) * 100))
}

function expireText(sub: PoolSubscription): string {
  const exp = sub.userinfo?.expire
  if (!exp) return ''
  return formatDateTime(new Date(exp * 1000).toISOString()).slice(0, 10)
}

// ------------------------------------------------------------------ node table

const search = ref('')
const sourceFilter = ref<string>('')
const onlyHealthy = ref(false)
const checkedKeys = ref<DataTableRowKey[]>([])

const sourceOptions = computed<SelectOption[]>(() => [
  { label: '全部来源', value: '' },
  { label: '手动导入', value: 'manual' },
  ...subscriptions.value.map((s) => ({ label: s.name, value: s.id })),
])

const filteredNodes = computed<PoolNode[]>(() => {
  const q = search.value.trim().toLowerCase()
  return nodes.value.filter((n) => {
    if (sourceFilter.value && n.source_id !== sourceFilter.value) return false
    if (onlyHealthy.value && !n.test?.ok) return false
    if (!q) return true
    return [n.name, n.server, n.protocol, String(n.local_port), n.test?.country ?? '', n.test?.ip ?? '']
      .join(' ')
      .toLowerCase()
      .includes(q)
  })
})

async function toggleNode(node: PoolNode, enabled: boolean) {
  try {
    const res = await proxyPoolApi.updateNode(node.id, { enabled })
    applyPool(res.pool)
  } catch (err) {
    message.error(errText(err, '保存失败'))
  }
}

async function removeNodes(ids: string[]) {
  try {
    const res = await proxyPoolApi.removeNodes(ids)
    applyPool(res.pool)
    checkedKeys.value = checkedKeys.value.filter((k) => !ids.includes(String(k)))
    message.success(`已删除 ${res.removed} 个节点`)
  } catch (err) {
    message.error(errText(err, '删除失败'))
  }
}

function confirmRemoveChecked() {
  const ids = checkedKeys.value.map(String)
  dialog.warning({
    title: '删除所选节点',
    content: `删除 ${ids.length} 个节点？引用这些节点的任务会改为连接失败，需要重新选择代理。`,
    positiveText: '删除',
    negativeText: '取消',
    onPositiveClick: () => removeNodes(ids),
  })
}

async function copyUrl(url: string) {
  try {
    await navigator.clipboard.writeText(url)
    message.success(`已复制 ${url}`)
  } catch {
    message.info(url)
  }
}

const PROTOCOL_LABEL: Record<string, string> = {
  shadowsocks: 'SS',
  vmess: 'VMess',
  vless: 'VLESS',
  trojan: 'Trojan',
  hysteria2: 'Hy2',
  tuic: 'TUIC',
  anytls: 'AnyTLS',
  socks: 'SOCKS5',
  http: 'HTTP',
}

const columns = computed<DataTableColumns<PoolNode>>(() => [
  { type: 'selection', width: 36 },
  {
    title: '启用',
    key: 'enabled',
    width: 60,
    render: (row) =>
      h(NSwitch, { size: 'small', value: row.enabled, 'onUpdate:value': (v: boolean) => toggleNode(row, v) }),
  },
  {
    title: '节点',
    key: 'name',
    minWidth: 200,
    ellipsis: { tooltip: true },
    render: (row) =>
      h('div', { class: 'node-name-cell' }, [
        h('span', { class: 'node-name' }, row.name),
        h('span', { class: 'node-sub' }, row.source_name),
      ]),
  },
  {
    title: '协议',
    key: 'protocol',
    width: 130,
    render: (row) =>
      h(NSpace, { size: 4, wrap: false }, () => [
        h(NTag, { size: 'tiny', bordered: false, type: 'info' }, () => PROTOCOL_LABEL[row.protocol] || row.protocol),
        row.transport ? h(NTag, { size: 'tiny', bordered: false }, () => row.transport) : null,
        row.tls ? h(NTag, { size: 'tiny', bordered: false }, () => 'TLS') : null,
      ]),
  },
  {
    title: '服务器',
    key: 'server',
    minWidth: 160,
    ellipsis: { tooltip: true },
    render: (row) => h('span', { class: 'mono muted' }, `${row.server}:${row.server_port}`),
  },
  {
    title: '本地入口',
    key: 'local_port',
    width: 120,
    sorter: (a, b) => a.local_port - b.local_port,
    render: (row) =>
      h(
        NButton,
        { size: 'tiny', quaternary: true, class: 'mono', onClick: () => copyUrl(row.url) },
        { default: () => `:${row.local_port}`, icon: () => h(NIcon, { component: CopyOutline }) },
      ),
  },
  {
    title: '出口 / 延迟',
    key: 'test',
    minWidth: 190,
    sorter: (a, b) => (a.test?.ok ? a.test.latency_ms ?? 1e9 : 1e9) - (b.test?.ok ? b.test.latency_ms ?? 1e9 : 1e9),
    render: (row) => {
      const t = row.test
      if (!t) return h(NText, { depth: 3 }, () => '未测速')
      if (!t.ok) {
        return h(NTooltip, null, {
          trigger: () => h(NTag, { size: 'small', type: 'error', bordered: false }, () => '不可用'),
          default: () => t.error || '连接失败',
        })
      }
      return h('div', { class: 'probe-cell' }, [
        h(NTag, { size: 'small', type: latencyType(t.latency_ms), bordered: false, class: 'mono' }, () => `${t.latency_ms}ms`),
        h('span', { class: 'probe-geo' }, `${countryFlag(t.country)} ${t.country || ''}`.trim()),
        h('span', { class: 'mono muted probe-ip' }, t.ip || ''),
      ])
    },
  },
  {
    title: '',
    key: 'actions',
    width: 84,
    render: (row) =>
      h(NSpace, { size: 2, wrap: false }, () => [
        h(
          NButton,
          {
            size: 'tiny',
            quaternary: true,
            circle: true,
            disabled: !row.enabled || !status.value?.running || status.value?.testing,
            title: '测速',
            onClick: () => testNodes([row.id]),
          },
          { icon: () => h(NIcon, { component: PulseOutline }) },
        ),
        h(
          NPopconfirm,
          { onPositiveClick: () => removeNodes([row.id]) },
          {
            trigger: () =>
              h(
                NButton,
                { size: 'tiny', quaternary: true, circle: true, type: 'error', title: '删除' },
                { icon: () => h(NIcon, { component: TrashOutline }) },
              ),
            default: () => `删除节点「${row.name}」？`,
          },
        ),
      ]),
  },
])
</script>

<template>
  <div class="pool-wrap">
    <!-- 内核状态 + 主操作 -->
    <div class="kernel-bar">
      <div class="kernel-info">
        <span class="pulse-dot" :class="kernelMeta.dot" />
        <span class="kernel-text">{{ kernelMeta.text }}</span>
        <NText v-if="status" depth="3" class="kernel-meta">
          节点 {{ status.enabled_count }}/{{ status.node_count }}
          <template v-if="testedCount"> · 可用 {{ okCount }}/{{ testedCount }}</template>
          · 入口从 :{{ status.port_base }} 起
        </NText>
      </div>
      <NSpace :size="8">
        <NButton size="small" type="primary" @click="openImport">
          <template #icon><NIcon :component="AddOutline" /></template>
          导入节点
        </NButton>
        <NButton size="small" secondary @click="openSub()">
          <template #icon><NIcon :component="CloudDownloadOutline" /></template>
          添加订阅
        </NButton>
        <NButton
          size="small"
          secondary
          :loading="status?.testing"
          :disabled="!status?.running || nodes.length === 0"
          @click="testNodes()"
        >
          <template #icon><NIcon :component="FlashOutline" /></template>
          {{ status?.testing ? '测速中' : '全部测速' }}
        </NButton>
        <NDropdown trigger="click" :options="moreOptions" @select="onMore">
          <NButton size="small" quaternary circle :loading="restarting">
            <template #icon><NIcon :component="EllipsisHorizontal" /></template>
          </NButton>
        </NDropdown>
      </NSpace>
    </div>

    <NAlert v-if="status && !status.available" type="warning" :bordered="false">
      当前环境没有 sing-box 内核：节点会被保存，但不会开启本地入口。Docker 镜像已内置；本机运行请安装 sing-box，
      或用 <span class="mono">SELFHOST_SINGBOX_BIN</span> 指定路径。
    </NAlert>
    <NAlert v-else-if="status?.error" type="error" :bordered="false" title="内核报错">
      <pre class="kernel-err mono">{{ status.error }}</pre>
    </NAlert>

    <!-- 订阅 -->
    <section>
      <div class="section-head">
        <span>订阅</span>
        <NText depth="3">{{ subscriptions.length }} 个 · 更新时自动去重，订阅里删掉的节点会同步移除</NText>
      </div>
      <div v-if="subscriptions.length === 0" class="empty-card">
        <NEmpty size="small" description="还没有订阅。支持 Base64 / Clash / sing-box 格式的通用订阅链接">
          <template #extra>
            <NButton size="small" @click="openSub()">添加订阅</NButton>
          </template>
        </NEmpty>
      </div>
      <div v-else class="sub-grid">
        <div v-for="sub in subscriptions" :key="sub.id" class="sub-card">
          <div class="sub-top">
            <div class="sub-title">
              <span class="sub-name">{{ sub.name }}</span>
              <NTag size="tiny" :bordered="false" round>{{ sub.node_count }} 节点</NTag>
            </div>
            <NSpace :size="2" :wrap="false">
              <NButton
                size="tiny"
                quaternary
                circle
                title="立即更新"
                :loading="refreshingSub === sub.id"
                @click="refreshSub(sub)"
              >
                <template #icon><NIcon :component="RefreshOutline" /></template>
              </NButton>
              <NButton size="tiny" quaternary circle title="编辑" @click="openSub(sub)">
                <template #icon><NIcon :component="CreateOutline" /></template>
              </NButton>
              <NPopconfirm @positive-click="removeSub(sub)">
                <template #trigger>
                  <NButton size="tiny" quaternary circle type="error" title="删除">
                    <template #icon><NIcon :component="TrashOutline" /></template>
                  </NButton>
                </template>
                删除订阅「{{ sub.name }}」及其 {{ sub.node_count }} 个节点？
              </NPopconfirm>
            </NSpace>
          </div>
          <div class="sub-url mono">{{ sub.url_masked }}</div>
          <div v-if="usagePercent(sub) !== null" class="sub-usage">
            <NProgress
              type="line"
              :percentage="usagePercent(sub) ?? 0"
              :show-indicator="false"
              :height="4"
              :status="(usagePercent(sub) ?? 0) > 90 ? 'error' : 'success'"
            />
            <span class="mono">
              {{ formatBytes((sub.userinfo.upload ?? 0) + (sub.userinfo.download ?? 0)) }} /
              {{ formatBytes(sub.userinfo.total) }}
              <template v-if="expireText(sub)"> · 到期 {{ expireText(sub) }}</template>
            </span>
          </div>
          <div class="sub-foot">
            <NText v-if="sub.last_error" type="error" class="sub-err">{{ sub.last_error }}</NText>
            <NText v-else depth="3">
              {{ sub.updated_at ? `${formatRelativeTime(sub.updated_at)}更新` : '未更新' }}
              <template v-if="sub.last_result"> · {{ resultText(sub.last_result) }}</template>
            </NText>
            <NText depth="3">{{ sub.auto_update_hours ? `每 ${sub.auto_update_hours}h 自动更新` : '手动更新' }}</NText>
          </div>
        </div>
      </div>
    </section>

    <!-- 节点 -->
    <section>
      <div class="section-head">
        <span>节点</span>
        <NText depth="3">每个启用节点对应一个本地 HTTP/SOCKS5 入口，可直接在任务或预设的「代理」里选择</NText>
      </div>
      <div class="node-toolbar">
        <NInput v-model:value="search" size="small" clearable placeholder="搜索名称 / 服务器 / 国家 / 端口" class="node-search">
          <template #prefix><NIcon :component="SearchOutline" /></template>
        </NInput>
        <NSelect v-model:value="sourceFilter" size="small" :options="sourceOptions" class="node-source" />
        <label class="healthy-toggle">
          <NSwitch v-model:value="onlyHealthy" size="small" />
          <span>仅可用</span>
        </label>
        <div class="toolbar-spacer" />
        <template v-if="checkedKeys.length">
          <NText depth="3">已选 {{ checkedKeys.length }}</NText>
          <NButton size="small" secondary :disabled="!status?.running" @click="testNodes(checkedKeys.map(String))">
            测速所选
          </NButton>
          <NButton size="small" secondary type="error" @click="confirmRemoveChecked">删除所选</NButton>
        </template>
      </div>
      <NDataTable
        v-model:checked-row-keys="checkedKeys"
        size="small"
        :columns="columns"
        :data="filteredNodes"
        :row-key="(row: PoolNode) => row.id"
        :pagination="filteredNodes.length > 50 ? { pageSize: 50 } : false"
        :max-height="560"
        :scroll-x="900"
        class="node-table"
      >
        <template #empty>
          <NEmpty size="small" :description="nodes.length ? '没有匹配的节点' : '还没有节点：导入分享链接或添加订阅'" />
        </template>
      </NDataTable>
    </section>

    <!-- 本地回环代理（手动 / 环境变量） -->
    <LocalProxyList />

    <!-- 导入弹窗 -->
    <NModal v-model:show="importOpen" preset="card" title="导入节点" style="width: min(620px, 94vw)">
      <NForm label-placement="top" size="small">
        <NFormItem
          label="节点内容"
          feedback="支持 ss / vmess / vless / trojan / hysteria2 / tuic / anytls / socks / http 分享链接（每行一个）、Base64 订阅内容、Clash YAML、sing-box JSON。重复节点自动跳过。"
        >
          <NInput
            v-model:value="importText"
            type="textarea"
            class="mono"
            :autosize="{ minRows: 8, maxRows: 16 }"
            placeholder="vless://…&#10;hysteria2://…&#10;或粘贴整段订阅内容"
          />
        </NFormItem>
      </NForm>
      <NAlert v-if="importResult" :type="importResult.added ? 'success' : 'warning'" :bordered="false" class="import-result">
        {{ resultText(importResult) }}
        <div v-if="importResult.skip_reasons?.length" class="skip-reasons">
          跳过原因：{{ importResult.skip_reasons.join('；') }}
        </div>
      </NAlert>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="importOpen = false">关闭</NButton>
          <NButton type="primary" :loading="importing" @click="doImport">导入</NButton>
        </NSpace>
      </template>
    </NModal>

    <!-- 订阅弹窗 -->
    <NModal
      v-model:show="subOpen"
      preset="card"
      :title="editingSub ? '编辑订阅' : '添加订阅'"
      style="width: min(500px, 94vw)"
    >
      <NForm label-placement="top" size="small">
        <NFormItem label="名称">
          <NInput v-model:value="subForm.name" placeholder="如 机场 A（留空用域名）" />
        </NFormItem>
        <NFormItem
          :label="editingSub ? '订阅地址（留空不修改）' : '订阅地址'"
          feedback="地址里通常带有账号令牌，保存后只显示域名"
        >
          <NInput
            v-model:value="subForm.url"
            type="password"
            show-password-on="click"
            class="mono"
            :placeholder="editingSub ? editingSub.url_masked : 'https://…/api/v1/client/subscribe?token=…'"
          />
        </NFormItem>
        <NFormItem label="自动更新">
          <NSelect v-model:value="subForm.auto_update_hours" :options="AUTO_UPDATE_OPTIONS" />
        </NFormItem>
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="subOpen = false">取消</NButton>
          <NButton type="primary" :loading="subSaving" @click="saveSub">
            {{ editingSub ? '保存' : '添加并拉取' }}
          </NButton>
        </NSpace>
      </template>
    </NModal>
  </div>
</template>

<style scoped>
.pool-wrap {
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.kernel-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  padding: 10px 14px;
  border: 1px solid var(--sh-border);
  border-radius: 10px;
  background: var(--sh-surface-subtle);
}

.kernel-info {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  min-width: 0;
}

.kernel-text {
  font-weight: 600;
  font-size: 13.5px;
}

.kernel-meta {
  font-size: 12.5px;
}

.kernel-err {
  margin: 0;
  white-space: pre-wrap;
  font-size: 12px;
  max-height: 160px;
  overflow: auto;
}

:deep(.kernel-log) {
  margin: 0;
  max-height: 60vh;
  overflow: auto;
  white-space: pre-wrap;
  font-size: 11.5px;
  line-height: 1.5;
}

.section-head {
  display: flex;
  align-items: baseline;
  gap: 10px;
  flex-wrap: wrap;
  margin-bottom: 8px;
  font-size: 13.5px;
  font-weight: 600;
}

.section-head :deep(.n-text) {
  font-size: 12px;
  font-weight: 400;
}

.empty-card {
  border: 1px dashed var(--sh-border-strong);
  border-radius: 10px;
  padding: 18px 0;
}

.sub-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(300px, 1fr));
  gap: 10px;
}

.sub-card {
  border: 1px solid var(--sh-border);
  border-radius: 10px;
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  background: var(--sh-surface);
}

.sub-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.sub-title {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.sub-name {
  font-weight: 600;
  font-size: 13.5px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.sub-url {
  font-size: 11.5px;
  color: var(--sh-text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.sub-usage {
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: 11.5px;
  color: var(--sh-text-muted);
}

.sub-foot {
  display: flex;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
}

.sub-foot > :last-child {
  flex-shrink: 0;
  white-space: nowrap;
}

.sub-err {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.node-toolbar {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 8px;
}

.node-search {
  width: 260px;
}

.node-source {
  width: 160px;
}

.healthy-toggle {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  cursor: pointer;
}

.toolbar-spacer {
  flex: 1;
}

.node-table :deep(.node-name-cell) {
  display: flex;
  flex-direction: column;
  line-height: 1.3;
  min-width: 0;
}

.node-table :deep(.node-name) {
  font-weight: 500;
  overflow: hidden;
  text-overflow: ellipsis;
}

.node-table :deep(.node-sub) {
  font-size: 11px;
  color: var(--sh-text-muted);
}

.node-table :deep(.muted) {
  color: var(--sh-text-muted);
  font-size: 12px;
}

.node-table :deep(.probe-cell) {
  display: flex;
  align-items: center;
  gap: 6px;
  white-space: nowrap;
}

.node-table :deep(.probe-geo) {
  font-size: 12px;
}

.node-table :deep(.probe-ip) {
  font-size: 11.5px;
}

.import-result {
  margin-top: 4px;
}

.skip-reasons {
  margin-top: 4px;
  font-size: 12px;
  opacity: 0.85;
}

@media (max-width: 640px) {
  .node-search,
  .node-source {
    width: 100%;
  }
}
</style>
