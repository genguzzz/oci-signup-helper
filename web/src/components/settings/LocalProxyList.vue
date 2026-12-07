<script setup lang="ts">
// 设置 · 代理池页底部：手动添加的本地回环代理与环境变量预设（兼容原 socks / http 直填方式）
import { computed, reactive, ref } from 'vue'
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
import { AddOutline, PulseOutline, TrashOutline } from '@vicons/ionicons5'
import { proxiesApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { ProxyItem, ProxyTestResult } from '@/types/api'
import { countryFlag, latencyType } from '@/utils/format'

const DIRECT_KEY = '__direct__'

const message = useMessage()
const { state } = useAppState()

const localProxies = computed<ProxyItem[]>(() => state.proxies.filter((p) => p.source !== 'pool' && p.url))

const addOpen = ref(false)
const saving = ref(false)
const form = reactive({ label: '', url: 'socks5://127.0.0.1:10808' })
const testing = ref<string | null>(null)
const results = reactive<Record<string, ProxyTestResult>>({})

async function add() {
  if (!form.label.trim()) {
    message.warning('请输入代理名称')
    return
  }
  saving.value = true
  try {
    const res = await proxiesApi.create({ label: form.label.trim(), url: form.url.trim() })
    state.proxies = res.proxies
    message.success('已添加代理')
    addOpen.value = false
    form.label = ''
    form.url = 'socks5://127.0.0.1:10808'
  } catch (err) {
    message.error(err instanceof Error ? err.message : '添加失败')
  } finally {
    saving.value = false
  }
}

async function remove(proxy: ProxyItem) {
  try {
    const res = await proxiesApi.remove(proxy.id)
    state.proxies = res.proxies
    message.success('代理已删除')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '删除失败')
  }
}

async function test(url: string) {
  const key = url || DIRECT_KEY
  testing.value = key
  try {
    const res = await proxiesApi.test(url)
    results[key] = res
    if (!res.ok) message.error(res.error || '测速失败')
  } catch (err) {
    const msg = err instanceof Error ? err.message : '测试失败'
    results[key] = { ok: false, url, error: msg }
    message.error(msg)
  } finally {
    testing.value = null
  }
}

function sourceTag(p: ProxyItem): string {
  if (p.custom) return '手动'
  if (p.id === 'env-default') return '默认'
  return '预设'
}

const rows = computed(() => [
  { id: DIRECT_KEY, label: '直连出口', url: '', custom: false } as ProxyItem,
  ...localProxies.value,
])
</script>

<template>
  <section>
    <div class="section-head">
      <span>本地代理</span>
      <NText depth="3">手动填写的 127.0.0.1 SOCKS5 / HTTP 代理和环境变量预设，与代理池节点并存</NText>
      <div class="spacer" />
      <NButton size="small" secondary @click="addOpen = true">
        <template #icon><NIcon :component="AddOutline" /></template>
        添加本地代理
      </NButton>
    </div>

    <div class="proxy-list">
      <div v-for="proxy in rows" :key="proxy.id" class="proxy-row">
        <div class="proxy-main">
          <div class="proxy-head">
            <span class="proxy-name">{{ proxy.label }}</span>
            <span v-if="proxy.url" class="mono proxy-url">{{ proxy.url }}</span>
            <NTag v-if="proxy.id !== DIRECT_KEY" size="tiny" :bordered="false">{{ sourceTag(proxy) }}</NTag>
          </div>
          <div v-if="results[proxy.url || DIRECT_KEY]" class="proxy-res">
            <template v-if="results[proxy.url || DIRECT_KEY].ok">
              <NTag
                size="tiny"
                :type="latencyType(results[proxy.url || DIRECT_KEY].latency_ms)"
                :bordered="false"
                class="mono"
              >
                {{ results[proxy.url || DIRECT_KEY].latency_ms }}ms
              </NTag>
              <span class="mono">{{ results[proxy.url || DIRECT_KEY].ip }}</span>
              <NText depth="3">
                {{ countryFlag(results[proxy.url || DIRECT_KEY].country) }}
                {{
                  [
                    results[proxy.url || DIRECT_KEY].city,
                    results[proxy.url || DIRECT_KEY].region,
                    results[proxy.url || DIRECT_KEY].country,
                  ]
                    .filter(Boolean)
                    .join(', ')
                }}
                <template v-if="results[proxy.url || DIRECT_KEY].org">
                  · {{ results[proxy.url || DIRECT_KEY].org }}
                </template>
              </NText>
            </template>
            <NText v-else type="error">{{ results[proxy.url || DIRECT_KEY].error }}</NText>
          </div>
        </div>
        <NSpace :size="4" align="center" :wrap="false">
          <NButton
            size="tiny"
            secondary
            :loading="testing === (proxy.url || DIRECT_KEY)"
            @click="test(proxy.url)"
          >
            <template #icon><NIcon :component="PulseOutline" /></template>
            测速
          </NButton>
          <NPopconfirm v-if="proxy.custom" @positive-click="remove(proxy)">
            <template #trigger>
              <NButton size="tiny" quaternary circle type="error" title="删除">
                <template #icon><NIcon :component="TrashOutline" /></template>
              </NButton>
            </template>
            删除代理「{{ proxy.label }}」？
          </NPopconfirm>
        </NSpace>
      </div>
      <NEmpty v-if="localProxies.length === 0" size="small" description="没有手动代理" class="list-empty" />
    </div>

    <NModal v-model:show="addOpen" preset="card" title="添加本地回环代理" style="width: min(440px, 94vw)">
      <NForm label-placement="top" size="small">
        <NFormItem label="名称">
          <NInput v-model:value="form.label" placeholder="如 美西住宅 SOCKS5" />
        </NFormItem>
        <NFormItem
          label="代理地址"
          feedback="只接受本机地址（127.0.0.1 / localhost）。远程节点请用上方「导入节点」，由 sing-box 转成本地入口。"
        >
          <NInput v-model:value="form.url" class="mono" placeholder="socks5://127.0.0.1:10808" />
        </NFormItem>
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="addOpen = false">取消</NButton>
          <NButton type="primary" :loading="saving" @click="add">添加</NButton>
        </NSpace>
      </template>
    </NModal>
  </section>
</template>

<style scoped>
.section-head {
  display: flex;
  align-items: center;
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

.spacer {
  flex: 1;
}

.proxy-list {
  border: 1px solid var(--sh-border);
  border-radius: 10px;
  overflow: hidden;
}

.proxy-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 9px 14px;
  border-bottom: 1px solid var(--sh-border);
}

.proxy-row:last-of-type {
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
  font-size: 13px;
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
  margin-top: 4px;
  font-size: 12px;
}

.list-empty {
  padding: 10px 0 14px;
}
</style>
