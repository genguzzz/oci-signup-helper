<script setup lang="ts">
// 设置：代理池 / 通知 / 系统
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NIcon, NTabPane, NTabs } from 'naive-ui'
import { GitNetworkOutline, NotificationsOutline, PulseOutline } from '@vicons/ionicons5'
import { useAppState } from '@/composables/useAppState'
import ProxyPoolPanel from '@/components/settings/ProxyPoolPanel.vue'
import NotifyPanel from '@/components/settings/NotifyPanel.vue'
import SystemPanel from '@/components/settings/SystemPanel.vue'

type SettingsTab = 'proxies' | 'notify' | 'system'
const VALID_TABS: SettingsTab[] = ['proxies', 'notify', 'system']

const route = useRoute()
const router = useRouter()
const { state } = useAppState()

function resolveTab(raw: unknown): SettingsTab {
  const s = typeof raw === 'string' ? raw : ''
  return VALID_TABS.includes(s as SettingsTab) ? (s as SettingsTab) : 'proxies'
}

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
        <NTabPane name="system">
          <template #tab>
            <span class="tab-label">
              <NIcon :size="15" :component="PulseOutline" />
              <span>系统</span>
            </span>
          </template>
          <div class="settings-pane"><SystemPanel /></div>
        </NTabPane>
      </NTabs>
    </div>
  </div>
</template>

<style scoped>
.settings-shell {
  padding: 6px 18px 18px;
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
