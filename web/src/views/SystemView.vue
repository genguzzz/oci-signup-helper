<script setup lang="ts">
import { reactive, ref } from 'vue'
import {
  NButton,
  NEmpty,
  NForm,
  NFormItem,
  NIcon,
  NInput,
  NModal,
  NPopconfirm,
  NSpace,
  NTag,
  NText,
  useMessage,
} from 'naive-ui'
import {
  AddOutline,
  CheckmarkCircleOutline,
  CloseCircleOutline,
  PulseOutline,
  TrashOutline,
} from '@vicons/ionicons5'
import { proxiesApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { ProxyItem, ProxyTestResult } from '@/types/api'
import { formatDateTime } from '@/utils/format'

defineProps<{ embedded?: boolean }>()

const message = useMessage()
const { state, maxConcurrentSessions } = useAppState()

const addModalOpen = ref(false)
const savingProxy = ref(false)
const newProxy = reactive({
  label: '',
  url: 'socks5://127.0.0.1:10808',
})

const testingUrl = ref<string | null>(null)
const testResults = reactive<Record<string, ProxyTestResult>>({})

async function handleAddProxy() {
  if (!newProxy.label.trim()) {
    message.warning('请输入代理名称')
    return
  }
  savingProxy.value = true
  try {
    const res = await proxiesApi.create({
      label: newProxy.label.trim(),
      url: newProxy.url.trim(),
    })
    state.proxies = res.proxies
    message.success('已添加代理')
    addModalOpen.value = false
    newProxy.label = ''
    newProxy.url = 'socks5://127.0.0.1:10808'
  } catch (err) {
    message.error(err instanceof Error ? err.message : '添加失败')
  } finally {
    savingProxy.value = false
  }
}

async function handleDeleteProxy(proxy: ProxyItem) {
  try {
    const res = await proxiesApi.remove(proxy.id)
    state.proxies = res.proxies
    message.success('代理已删除')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '删除失败')
  }
}

async function handleTestProxy(url: string) {
  const key = url || '__direct__'
  testingUrl.value = key
  try {
    const res = await proxiesApi.test(url)
    testResults[key] = res
    if (res.ok) {
      message.success(`${res.ip || 'OK'} (${res.latency_ms ?? '?'}ms)`)
    } else {
      message.error(res.error || '测速失败')
    }
  } catch (err) {
    const errMsg = err instanceof Error ? err.message : '测试失败'
    testResults[key] = { ok: false, url, error: errMsg }
    message.error(errMsg)
  } finally {
    testingUrl.value = null
  }
}

const featureList = [
  { key: 'mailhub' as const, label: 'mailhub' },
  { key: 'captcha_solver' as const, label: '视觉打码' },
  { key: 'novnc' as const, label: 'noVNC' },
  { key: 'scheduler' as const, label: '调度器' },
  { key: 'telegram' as const, label: 'Telegram' },
]
</script>

<template>
  <div :class="{ 'page-container': !embedded }" class="sys-wrap">
    <!-- System status pills -->
    <div class="status-strip">
      <NSpace :size="6" wrap align="center">
        <NTag
          v-for="item in featureList"
          :key="item.key"
          :type="state.features[item.key] ? 'success' : 'default'"
          size="small"
          round
          :bordered="false"
        >
          <template #icon>
            <NIcon
              :component="state.features[item.key] ? CheckmarkCircleOutline : CloseCircleOutline"
            />
          </template>
          {{ item.label }}
        </NTag>

        <NTag size="small" type="info" round :bordered="false" class="mono">
          并发上限 {{ maxConcurrentSessions }}
        </NTag>

        <NTag
          v-if="state.features.captcha_solver && state.features.captcha_model"
          size="small"
          type="success"
          round
          :bordered="false"
          class="mono"
        >
          {{ state.features.captcha_provider || 'openai' }} · {{ state.features.captcha_model }}
        </NTag>

        <NTag v-if="state.features.default_proxy" size="small" :bordered="false" class="mono">
          默认 {{ state.features.default_proxy }}
        </NTag>
      </NSpace>

      <NSpace :size="8">
        <NButton
          size="small"
          secondary
          :loading="testingUrl === '__direct__'"
          @click="handleTestProxy('')"
        >
          <template #icon>
            <NIcon :component="PulseOutline" />
          </template>
          测直连
        </NButton>
        <NButton size="small" type="primary" @click="addModalOpen = true">
          <template #icon>
            <NIcon :component="AddOutline" />
          </template>
          添加代理
        </NButton>
      </NSpace>
    </div>

    <!-- Proxies list -->
    <div class="proxy-list">
      <div v-if="testResults['__direct__']" class="proxy-row">
        <div class="proxy-main">
          <span class="proxy-name">直连出口</span>
          <div class="proxy-res">
            <template v-if="testResults['__direct__'].ok">
              <NTag size="tiny" type="success" :bordered="false" class="mono">
                {{ testResults['__direct__'].latency_ms }}ms
              </NTag>
              <span class="mono">{{ testResults['__direct__'].ip }}</span>
              <NText depth="3">
                {{
                  [
                    testResults['__direct__'].city,
                    testResults['__direct__'].region,
                    testResults['__direct__'].country,
                  ]
                    .filter(Boolean)
                    .join(', ')
                }}
              </NText>
            </template>
            <NText v-else type="error">{{ testResults['__direct__'].error }}</NText>
          </div>
        </div>
      </div>

      <NEmpty v-if="state.proxies.length === 0" description="暂无代理节点" style="padding: 36px 0" />

      <div v-for="proxy in state.proxies" :key="proxy.id" class="proxy-row">
        <div class="proxy-main">
          <div class="proxy-head">
            <span class="proxy-name">{{ proxy.label }}</span>
            <span class="mono proxy-url">{{ proxy.url || '直连' }}</span>
            <NTag v-if="proxy.custom" size="tiny" type="info" :bordered="false">自定义</NTag>
          </div>

          <div v-if="testResults[proxy.url || '__direct__']" class="proxy-res">
            <template v-if="testResults[proxy.url || '__direct__'].ok">
              <NTag size="tiny" type="success" :bordered="false" class="mono">
                {{ testResults[proxy.url || '__direct__'].latency_ms }}ms
              </NTag>
              <span class="mono" style="font-weight: 600">
                {{ testResults[proxy.url || '__direct__'].ip }}
              </span>
              <NText depth="3">
                {{
                  [
                    testResults[proxy.url || '__direct__'].city,
                    testResults[proxy.url || '__direct__'].region,
                    testResults[proxy.url || '__direct__'].country,
                  ]
                    .filter(Boolean)
                    .join(', ')
                }}
                <span v-if="testResults[proxy.url || '__direct__'].org">
                  · {{ testResults[proxy.url || '__direct__'].org }}
                </span>
              </NText>
            </template>
            <NText v-else type="error">{{ testResults[proxy.url || '__direct__'].error }}</NText>
          </div>
        </div>

        <NSpace :size="4" align="center">
          <NButton
            size="tiny"
            type="primary"
            secondary
            :loading="testingUrl === (proxy.url || '__direct__')"
            @click="handleTestProxy(proxy.url)"
          >
            <template #icon>
              <NIcon :component="PulseOutline" />
            </template>
            测速
          </NButton>
          <NPopconfirm v-if="proxy.custom" @positive-click="handleDeleteProxy(proxy)">
            <template #trigger>
              <NButton size="tiny" quaternary circle type="error">
                <template #icon>
                  <NIcon :component="TrashOutline" />
                </template>
              </NButton>
            </template>
            删除代理「{{ proxy.label }}」？
          </NPopconfirm>
        </NSpace>
      </div>
    </div>

    <!-- Compact recent system events -->
    <div v-if="state.events.length > 0" class="events-box">
      <div class="events-head">最近事件 ({{ state.events.length }})</div>
      <div class="events-list">
        <div v-for="(ev, idx) in state.events.slice(0, 30)" :key="idx" class="event-item">
          <span class="mono event-time">{{ formatDateTime(ev.at || ev.timestamp).slice(5) }}</span>
          <NTag
            v-if="ev.level || ev.type"
            size="tiny"
            :type="ev.level === 'error' ? 'error' : ev.level === 'warn' ? 'warning' : 'info'"
            :bordered="false"
            class="mono"
          >
            {{ ev.type || ev.level }}
          </NTag>
          <span class="event-msg">{{ ev.message || ev.detail }}</span>
        </div>
      </div>
    </div>

    <NModal
      v-model:show="addModalOpen"
      preset="card"
      title="添加本地回环代理"
      style="width: min(440px, 94vw)"
    >
      <NForm label-placement="top" size="small">
        <NFormItem label="名称">
          <NInput v-model:value="newProxy.label" placeholder="如 美西住宅 SOCKS5" />
        </NFormItem>
        <NFormItem label="代理地址（127.0.0.1 / localhost）">
          <NInput v-model:value="newProxy.url" class="mono" placeholder="socks5://127.0.0.1:10808" />
        </NFormItem>
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="addModalOpen = false">取消</NButton>
          <NButton type="primary" :loading="savingProxy" @click="handleAddProxy">添加</NButton>
        </NSpace>
      </template>
    </NModal>
  </div>
</template>

<style scoped>
.sys-wrap {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.status-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
}

.proxy-list {
  border: 1px solid var(--sh-border);
  border-radius: 9px;
  background: var(--sh-surface-subtle);
  overflow: hidden;
}

.proxy-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--sh-border);
}

.proxy-row:last-child {
  border-bottom: 0;
}

.proxy-main {
  min-width: 0;
  flex: 1;
}

.proxy-head {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.proxy-name {
  font-size: 13.5px;
  font-weight: 600;
}

.proxy-url {
  font-size: 12px;
  color: var(--sh-text-muted);
}

.proxy-res {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  margin-top: 5px;
  font-size: 12px;
}

.events-box {
  border: 1px solid var(--sh-border);
  border-radius: 9px;
  overflow: hidden;
}

.events-head {
  font-size: 12px;
  font-weight: 600;
  color: var(--sh-text-muted);
  padding: 8px 12px;
  border-bottom: 1px solid var(--sh-border);
  background: var(--sh-surface-subtle);
}

.events-list {
  max-height: 240px;
  overflow-y: auto;
  padding: 6px 10px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.event-item {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
  padding: 3px 4px;
}

.event-time {
  font-size: 11px;
  color: var(--sh-text-muted);
  flex-shrink: 0;
}

.event-msg {
  word-break: break-word;
}
</style>
