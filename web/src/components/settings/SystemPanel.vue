<script setup lang="ts">
// 设置 · 系统：功能开关状态与最近事件
import { computed } from 'vue'
import { NEmpty, NIcon, NTag, NText } from 'naive-ui'
import { CheckmarkCircleOutline, CloseCircleOutline } from '@vicons/ionicons5'
import { useAppState } from '@/composables/useAppState'
import { formatDateTime } from '@/utils/format'

const { state, maxConcurrentSessions } = useAppState()

const featureList = computed(() => [
  { label: '邮件中转（mailhub）', on: state.features.mailhub, hint: 'MAILHUB_URL / MAILHUB_TOKEN' },
  {
    label: '视觉打码',
    on: state.features.captcha_solver,
    hint: state.features.captcha_solver
      ? `${state.features.captcha_provider || 'openai'} · ${state.features.captcha_model}`
      : 'CAPTCHA_API_KEY 未配置',
  },
  { label: '远程桌面（noVNC）', on: state.features.novnc, hint: '浏览器画面嵌入控制台' },
  { label: '定时调度', on: state.features.scheduler, hint: `并发上限 ${maxConcurrentSessions.value}` },
  {
    label: 'sing-box 内核',
    on: !!state.features.singbox,
    hint: state.proxyPool?.status.version ? `版本 ${state.proxyPool.status.version}` : '代理池需要',
  },
  { label: 'Telegram 通知', on: state.features.telegram, hint: '设置 · 通知' },
  { label: 'Bark 通知', on: !!state.features.bark, hint: '设置 · 通知' },
  {
    label: '默认代理',
    on: !!state.features.default_proxy,
    hint: state.features.default_proxy || '直连（SELFHOST_BROWSER_PROXY_URL）',
  },
])

function levelType(level?: string): 'error' | 'warning' | 'info' {
  if (level === 'error') return 'error'
  if (level === 'warn' || level === 'warning') return 'warning'
  return 'info'
}
</script>

<template>
  <div class="sys-wrap">
    <div class="feature-grid">
      <div v-for="item in featureList" :key="item.label" class="feature-item">
        <NIcon
          :size="17"
          :component="item.on ? CheckmarkCircleOutline : CloseCircleOutline"
          :class="item.on ? 'ok' : 'off'"
        />
        <div class="feature-text">
          <span class="feature-label">{{ item.label }}</span>
          <NText depth="3" class="feature-hint mono">{{ item.hint }}</NText>
        </div>
      </div>
    </div>

    <div class="events-box">
      <div class="events-head">最近事件</div>
      <div v-if="state.events.length" class="events-list">
        <div v-for="ev in state.events.slice(0, 50)" :key="ev.id || ev.created_at" class="event-item">
          <span class="mono event-time">{{ formatDateTime(ev.created_at).slice(5) }}</span>
          <NTag size="tiny" :type="levelType(ev.level)" :bordered="false" class="mono event-type">
            {{ ev.type || ev.level }}
          </NTag>
          <span class="event-msg">{{ ev.summary }}</span>
        </div>
      </div>
      <NEmpty v-else size="small" description="暂无事件" class="events-empty" />
    </div>
  </div>
</template>

<style scoped>
.sys-wrap {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.feature-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));
  gap: 8px;
}

.feature-item {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 10px 12px;
  border: 1px solid var(--sh-border);
  border-radius: 10px;
  background: var(--sh-surface);
}

.feature-item .ok {
  color: var(--sh-accent);
  margin-top: 1px;
}

.feature-item .off {
  color: var(--sh-text-muted);
  margin-top: 1px;
}

.feature-text {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.feature-label {
  font-size: 13px;
  font-weight: 600;
}

.feature-hint {
  font-size: 11.5px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.events-box {
  border: 1px solid var(--sh-border);
  border-radius: 10px;
  overflow: hidden;
}

.events-head {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--sh-text-muted);
  padding: 8px 12px;
  border-bottom: 1px solid var(--sh-border);
  background: var(--sh-surface-subtle);
}

.events-list {
  max-height: 420px;
  overflow-y: auto;
  padding: 6px 10px;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.event-item {
  display: flex;
  align-items: baseline;
  gap: 8px;
  font-size: 12.5px;
  padding: 3px 4px;
}

.event-time {
  font-size: 11px;
  color: var(--sh-text-muted);
  flex-shrink: 0;
}

.event-type {
  flex-shrink: 0;
}

.event-msg {
  word-break: break-word;
}

.events-empty {
  padding: 18px 0;
}
</style>
