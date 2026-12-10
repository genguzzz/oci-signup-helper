<script setup lang="ts">
// 设置：全局定时开关 + 代理池 / 验证码求解 / 通知（系统状态已拆到独立的「系统」页）
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NIcon, NSwitch, NTabPane, NTabs, useMessage } from 'naive-ui'
import { AlarmOutline, EyeOutline, GitNetworkOutline, NotificationsOutline } from '@vicons/ionicons5'
import { schedulerApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import ProxyPoolPanel from '@/components/settings/ProxyPoolPanel.vue'
import NotifyPanel from '@/components/settings/NotifyPanel.vue'
import SolverPanel from '@/components/settings/SolverPanel.vue'

type SettingsTab = 'proxies' | 'solver' | 'notify'
const VALID_TABS: SettingsTab[] = ['proxies', 'solver', 'notify']

const route = useRoute()
const router = useRouter()
const { state } = useAppState()
const message = useMessage()
const schedSaving = ref(false)

async function onSchedulerToggle(enabled: boolean) {
  schedSaving.value = true
  try {
    const res = await schedulerApi.setEnabled(enabled)
    state.features.scheduler = res.scheduler.enabled
    message.success(enabled ? '已开启定时任务' : '已暂停所有定时任务')
  } catch (err) {
    message.error(err instanceof Error ? err.message : String(err))
  } finally {
    schedSaving.value = false
  }
}

function resolveTab(raw: unknown): SettingsTab {
  const s = typeof raw === 'string' ? raw : ''
  return VALID_TABS.includes(s as SettingsTab) ? (s as SettingsTab) : 'proxies'
}

if (route.query.tab === 'system') router.replace('/system')

const activeTab = ref<SettingsTab>(resolveTab(route.query.tab))

watch(
  () => route.query.tab,
  (val) => {
    activeTab.value = resolveTab(val)
  },
)

function onTabChange(val: string) {
  const next = resolveTab(val)
  activeTab.value = next
  if (route.query.tab !== next) router.replace({ path: '/settings', query: { tab: next } })
}
</script>

<template>
  <div class="page-container">
    <div class="sched-switch sh-panel" :class="{ 'sched-switch--off': !state.features.scheduler }">
      <NIcon :size="18" :component="AlarmOutline" />
      <div class="sched-switch__text">
        <div class="sched-switch__title">定时任务总开关</div>
        <div class="sched-switch__hint">
          {{
            state.features.scheduler
              ? '开启中：任务按各自的定时计划自动启动'
              : '已暂停：所有定时都不会触发；手动启动不受影响，重新开启后从当前时间重新计算下次运行'
          }}
        </div>
      </div>
      <NSwitch
        :value="state.features.scheduler"
        :loading="schedSaving"
        @update:value="onSchedulerToggle"
      />
    </div>
    <div class="settings-shell sh-panel">
      <NTabs :value="activeTab" type="line" size="medium" animated @update:value="onTabChange">
        <NTabPane name="proxies">
          <template #tab>
            <span class="tab-label">
              <NIcon :size="15" :component="GitNetworkOutline" />
              <span>代理池</span>
              <span class="tab-count mono">{{ state.proxyPool?.status.enabled_count ?? 0 }}</span>
            </span>
          </template>
          <div class="settings-pane"><ProxyPoolPanel /></div>
        </NTabPane>
        <NTabPane name="solver">
          <template #tab>
            <span class="tab-label">
              <NIcon :size="15" :component="EyeOutline" />
              <span>验证码求解</span>
              <span v-if="state.solver?.ready" class="pulse-dot pulse-dot--live tab-dot" />
            </span>
          </template>
          <div class="settings-pane"><SolverPanel /></div>
        </NTabPane>
        <NTabPane name="notify">
          <template #tab>
            <span class="tab-label">
              <NIcon :size="15" :component="NotificationsOutline" />
              <span>通知</span>
              <span
                v-if="state.features.telegram || state.features.bark"
                class="pulse-dot pulse-dot--live tab-dot"
              />
            </span>
          </template>
          <div class="settings-pane"><NotifyPanel /></div>
        </NTabPane>
      </NTabs>
    </div>
  </div>
</template>

<style scoped>
.sched-switch {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 12px var(--sh-space-5);
  margin-bottom: 12px;
}

.sched-switch--off {
  border-color: var(--sh-warn);
}

.sched-switch__text {
  flex: 1;
  min-width: 0;
}

.sched-switch__title {
  font-size: 13.5px;
  font-weight: 600;
}

.sched-switch__hint {
  font-size: 12px;
  color: var(--sh-text-muted);
}

.settings-shell {
  padding: var(--sh-space-1) var(--sh-space-5) var(--sh-space-5);
}

.tab-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13.5px;
  font-weight: 500;
}

.tab-count {
  font-size: 11px;
  padding: 0 6px;
  border-radius: 999px;
  background: var(--sh-surface-hover);
  color: var(--sh-text-muted);
}

.tab-dot {
  width: 6px;
  height: 6px;
}

.settings-pane {
  padding-top: 12px;
}

@media (max-width: 640px) {
  .sched-switch {
    padding: 10px 12px;
  }
  .settings-shell {
    padding: 6px 12px 14px;
  }
}
</style>
