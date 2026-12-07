<script setup lang="ts">
// 设置：代理池 / 验证码求解 / 通知（系统状态已拆到独立的「系统」页）
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NIcon, NTabPane, NTabs } from 'naive-ui'
import { EyeOutline, GitNetworkOutline, NotificationsOutline } from '@vicons/ionicons5'
import { useAppState } from '@/composables/useAppState'
import ProxyPoolPanel from '@/components/settings/ProxyPoolPanel.vue'
import NotifyPanel from '@/components/settings/NotifyPanel.vue'
import SolverPanel from '@/components/settings/SolverPanel.vue'

type SettingsTab = 'proxies' | 'solver' | 'notify'
const VALID_TABS: SettingsTab[] = ['proxies', 'solver', 'notify']

const route = useRoute()
const router = useRouter()
const { state } = useAppState()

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
  .settings-shell {
    padding: 6px 12px 14px;
  }
}
</style>
