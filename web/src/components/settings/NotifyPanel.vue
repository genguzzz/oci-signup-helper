<script setup lang="ts">
// 设置 · 通知：Telegram / Bark 推送，按事件开关（参考 restockd 的通知设计）
import { computed, reactive, ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NCheckbox,
  NCheckboxGroup,
  NForm,
  NFormItem,
  NInput,
  NSelect,
  NSpace,
  NSwitch,
  NTag,
  NText,
  useMessage,
  type SelectOption,
} from 'naive-ui'
import { notifyApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { NotifyChannelState, NotifySettings, NotifyUpdatePayload } from '@/types/api'

const message = useMessage()
const { state } = useAppState()

const EVENT_META: Record<string, { label: string; hint: string }> = {
  task_started: { label: '任务开始', hint: '手动或定时启动浏览器时' },
  task_awaiting_human: { label: '需要人工', hint: '卡在验证、暂停等需要你接手时（Bark 为时效性通知）' },
  task_completed: { label: '任务完成', hint: '跑完全部阶段' },
  task_failed: { label: '任务失败', hint: '报错、浏览器启动失败' },
  task_stopped: { label: '任务停止', hint: '手动停止' },
  proxy_pool: { label: '代理池异常', hint: '订阅自动更新失败' },
}

const saved = computed<NotifySettings | null>(() => state.notify)

const form = reactive({
  tgEnabled: false,
  tgToken: '',
  tgChat: '',
  tgProxy: '',
  barkEnabled: false,
  barkUrls: '',
  barkGroup: '',
  barkSound: '',
  barkIcon: '',
  barkProxy: '',
  events: [] as string[],
  includeDetail: true,
})

function resetForm(s: NotifySettings | null) {
  if (!s) return
  form.tgEnabled = s.telegram.enabled
  form.tgToken = ''
  form.tgChat = s.telegram.chat_id
  form.tgProxy = s.telegram.proxy_url
  form.barkEnabled = s.bark.enabled
  form.barkUrls = ''
  form.barkGroup = s.bark.group
  form.barkSound = s.bark.sound
  form.barkIcon = s.bark.icon
  form.barkProxy = s.bark.proxy_url
  form.events = [...s.events]
  form.includeDetail = s.include_detail
}

const loaded = ref(false)
watch(
  saved,
  (s) => {
    if (s && !loaded.value) {
      resetForm(s)
      loaded.value = true
    }
  },
  { immediate: true },
)

const proxyOptions = computed<SelectOption[]>(() => [
  { label: '直连', value: '' },
  ...state.proxies.filter((p) => p.url).map((p) => ({ label: `${p.label}（${p.url}）`, value: p.url })),
])

function stateTag(st?: NotifyChannelState): { type: 'success' | 'warning' | 'default'; text: string } {
  if (st === 'ok') return { type: 'success', text: '已生效' }
  if (st === 'not_configured') return { type: 'warning', text: '未配置完整' }
  return { type: 'default', text: '未启用' }
}

const saving = ref(false)
async function save() {
  const payload: NotifyUpdatePayload = {
    telegram: { enabled: form.tgEnabled, chat_id: form.tgChat.trim(), proxy_url: form.tgProxy },
    bark: {
      enabled: form.barkEnabled,
      group: form.barkGroup,
      sound: form.barkSound,
      icon: form.barkIcon.trim(),
      proxy_url: form.barkProxy,
    },
    events: form.events,
    include_detail: form.includeDetail,
  }
  if (form.tgToken.trim()) payload.telegram!.bot_token = form.tgToken.trim()
  if (form.barkUrls.trim()) payload.bark!.device_urls = form.barkUrls.trim()
  saving.value = true
  try {
    const res = await notifyApi.update(payload)
    state.notify = res.notify
    resetForm(res.notify)
    message.success('通知设置已保存')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存失败')
  } finally {
    saving.value = false
  }
}

async function clearSecret(channel: 'telegram' | 'bark') {
  try {
    const res = await notifyApi.update(
      channel === 'telegram' ? { telegram: { clear_token: true } } : { bark: { clear_devices: true } },
    )
    state.notify = res.notify
    message.success(channel === 'telegram' ? '已清除 Bot Token' : '已清除设备地址')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '清除失败')
  }
}

const testing = ref<string | null>(null)
async function sendTest(channel: 'telegram' | 'bark') {
  testing.value = channel
  try {
    const res = await notifyApi.test(channel)
    if (res.ok) message.success('测试通知已发送')
    else message.error(res.error || '发送失败')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '发送失败')
  } finally {
    testing.value = null
  }
}

const dirty = computed(() => {
  const s = saved.value
  if (!s) return false
  return (
    form.tgEnabled !== s.telegram.enabled ||
    !!form.tgToken.trim() ||
    form.tgChat !== s.telegram.chat_id ||
    form.tgProxy !== s.telegram.proxy_url ||
    form.barkEnabled !== s.bark.enabled ||
    !!form.barkUrls.trim() ||
    form.barkGroup !== s.bark.group ||
    form.barkSound !== s.bark.sound ||
    form.barkIcon !== s.bark.icon ||
    form.barkProxy !== s.bark.proxy_url ||
    form.includeDetail !== s.include_detail ||
    [...form.events].sort().join() !== [...s.events].sort().join()
  )
})
</script>

<template>
  <div v-if="!saved" class="notify-wrap">
    <NAlert type="info" :bordered="false">通知模块未启用。</NAlert>
  </div>
  <div v-else class="notify-wrap">
    <div class="channel-grid">
      <!-- Telegram -->
      <div class="channel-card">
        <div class="channel-head">
          <div class="channel-title">
            <span>Telegram</span>
            <NTag size="tiny" :bordered="false" :type="stateTag(saved.telegram.state).type">
              {{ stateTag(saved.telegram.state).text }}
            </NTag>
          </div>
          <NSwitch v-model:value="form.tgEnabled" size="small" />
        </div>
        <NForm label-placement="top" size="small" class="channel-form">
          <NFormItem label="Bot Token">
            <NInput
              v-model:value="form.tgToken"
              type="password"
              show-password-on="click"
              class="mono"
              :placeholder="saved.telegram.has_token ? `已保存 ${saved.telegram.token_hint}，留空不修改` : '123456:ABC-DEF…（@BotFather 获取）'"
            />
          </NFormItem>
          <NFormItem label="Chat ID" feedback="个人 ID 或群组 ID（-100 开头），可通过 @userinfobot 获取">
            <NInput v-model:value="form.tgChat" class="mono" placeholder="123456789" />
          </NFormItem>
          <NFormItem label="出站代理" feedback="服务器访问不了 api.telegram.org 时选一个代理池节点">
            <NSelect v-model:value="form.tgProxy" :options="proxyOptions" filterable />
          </NFormItem>
        </NForm>
        <div class="channel-foot">
          <NText v-if="saved.telegram.last" :type="saved.telegram.last.ok ? 'success' : 'error'" class="last-send">
            {{ saved.telegram.last.ok ? '上次发送成功' : `上次发送失败：${saved.telegram.last.error}` }}
          </NText>
          <span v-else />
          <NSpace :size="6">
            <NButton v-if="saved.telegram.has_token" size="tiny" quaternary @click="clearSecret('telegram')">
              清除 Token
            </NButton>
            <NButton
              size="tiny"
              secondary
              :disabled="saved.telegram.state !== 'ok' && !(saved.telegram.has_token && saved.telegram.chat_id)"
              :loading="testing === 'telegram'"
              @click="sendTest('telegram')"
            >
              发送测试
            </NButton>
          </NSpace>
        </div>
      </div>

      <!-- Bark -->
      <div class="channel-card">
        <div class="channel-head">
          <div class="channel-title">
            <span>Bark（iOS 推送）</span>
            <NTag size="tiny" :bordered="false" :type="stateTag(saved.bark.state).type">
              {{ stateTag(saved.bark.state).text }}
            </NTag>
          </div>
          <NSwitch v-model:value="form.barkEnabled" size="small" />
        </div>
        <NForm label-placement="top" size="small" class="channel-form">
          <NFormItem
            label="设备地址"
            :feedback="saved.bark.device_count
              ? `已保存 ${saved.bark.device_count} 个：${saved.bark.device_hints.join('、')}；填写会整体替换`
              : 'https://api.day.app/<设备 key>，多个用换行分隔；自建服务器同样适用'"
          >
            <NInput
              v-model:value="form.barkUrls"
              type="textarea"
              class="mono"
              :autosize="{ minRows: 2, maxRows: 4 }"
              :placeholder="saved.bark.device_count ? '留空不修改' : 'https://api.day.app/xxxxxxxx'"
            />
          </NFormItem>
          <div class="form-row">
            <NFormItem label="分组">
              <NInput v-model:value="form.barkGroup" placeholder="表单助手" />
            </NFormItem>
            <NFormItem label="铃声">
              <NInput v-model:value="form.barkSound" placeholder="默认" />
            </NFormItem>
          </div>
          <div class="form-row">
            <NFormItem label="图标 URL（可选）">
              <NInput v-model:value="form.barkIcon" placeholder="https://…/icon.png" />
            </NFormItem>
            <NFormItem label="出站代理">
              <NSelect v-model:value="form.barkProxy" :options="proxyOptions" filterable />
            </NFormItem>
          </div>
        </NForm>
        <div class="channel-foot">
          <NText v-if="saved.bark.last" :type="saved.bark.last.ok ? 'success' : 'error'" class="last-send">
            {{ saved.bark.last.ok ? '上次发送成功' : `上次发送失败：${saved.bark.last.error}` }}
          </NText>
          <span v-else />
          <NSpace :size="6">
            <NButton v-if="saved.bark.device_count" size="tiny" quaternary @click="clearSecret('bark')">
              清除设备
            </NButton>
            <NButton
              size="tiny"
              secondary
              :disabled="!saved.bark.device_count"
              :loading="testing === 'bark'"
              @click="sendTest('bark')"
            >
              发送测试
            </NButton>
          </NSpace>
        </div>
      </div>
    </div>

    <!-- 事件 -->
    <div class="events-card">
      <div class="events-head">
        <span>推送哪些事件</span>
        <label class="detail-toggle">
          <NSwitch v-model:value="form.includeDetail" size="small" />
          <span>附带阶段与状态说明</span>
        </label>
      </div>
      <NCheckboxGroup v-model:value="form.events">
        <div class="event-grid">
          <NCheckbox v-for="ev in saved.all_events" :key="ev" :value="ev" class="event-item">
            <div class="event-text">
              <span>{{ EVENT_META[ev]?.label ?? ev }}</span>
              <NText depth="3" class="event-hint">{{ EVENT_META[ev]?.hint ?? '' }}</NText>
            </div>
          </NCheckbox>
        </div>
      </NCheckboxGroup>
      <NText depth="3" class="privacy-note">
        通知只含任务名、阶段和状态；邮箱、手机号、卡号会在发送前自动打码。设置了 SELFHOST_PUBLIC_URL 时附带面板链接。
      </NText>
    </div>

    <div class="save-bar">
      <NText v-if="dirty" depth="3">有未保存的修改</NText>
      <NButton :disabled="!dirty" @click="resetForm(saved)">撤销</NButton>
      <NButton type="primary" :loading="saving" :disabled="!dirty" @click="save">保存通知设置</NButton>
    </div>
  </div>
</template>

<style scoped>
.notify-wrap {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.channel-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(340px, 1fr));
  gap: 12px;
}

.channel-card,
.events-card {
  border: 1px solid var(--sh-border);
  border-radius: 10px;
  padding: 12px 14px;
  background: var(--sh-surface);
}

.channel-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
}

.channel-title {
  display: flex;
  align-items: center;
  gap: 8px;
  font-weight: 600;
  font-size: 14px;
}

.channel-form :deep(.n-form-item) {
  margin-bottom: 2px;
}

.form-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}

.channel-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 6px;
}

.last-send {
  font-size: 12px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.events-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
  font-weight: 600;
  font-size: 14px;
  margin-bottom: 10px;
}

.detail-toggle {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  font-weight: 400;
  cursor: pointer;
}

.event-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));
  gap: 8px 16px;
}

.event-text {
  display: flex;
  flex-direction: column;
  line-height: 1.35;
}

.event-hint {
  font-size: 11.5px;
}

.privacy-note {
  display: block;
  margin-top: 12px;
  font-size: 12px;
}

.save-bar {
  position: sticky;
  bottom: 0;
  display: flex;
  justify-content: flex-end;
  align-items: center;
  gap: 8px;
  padding: 10px 0 2px;
  background: var(--sh-surface);
}

@media (max-width: 640px) {
  .form-row {
    grid-template-columns: 1fr;
  }
}
</style>
