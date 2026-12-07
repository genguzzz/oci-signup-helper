<script setup lang="ts">
import { computed, h, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import {
  NButton,
  NDrawer,
  NDrawerContent,
  NIcon,
  NLayout,
  NLayoutContent,
  NLayoutHeader,
  NLayoutSider,
  NMenu,
  NSpace,
  NTooltip,
  type MenuOption,
} from 'naive-ui'
import {
  DesktopOutline,
  FolderOpenOutline,
  LayersOutline,
  ListOutline,
  LogOutOutline,
  MenuOutline,
  MoonOutline,
  PulseOutline,
  SettingsOutline,
  ShieldCheckmarkOutline,
  SunnyOutline,
  TimeOutline,
} from '@vicons/ionicons5'
import { useAppState } from '@/composables/useAppState'
import { useTheme } from '@/composables/useTheme'
import SolverModelSwitch from '@/components/SolverModelSwitch.vue'

const route = useRoute()
const router = useRouter()
const { state, activeSessionCount, maxConcurrentSessions, runningSessions, logout } = useAppState()
const { isDark, toggleTheme } = useTheme()

const collapsed = ref(false)
// 侧栏内容纵向铺满，左下角固定放求解模型切换器
const SIDER_CONTENT_STYLE = 'display: flex; flex-direction: column; min-height: 100%;'
const mobileDrawerOpen = ref(false)
const isMobile = ref(false)

function checkMobile() {
  isMobile.value = window.innerWidth < 880
}

onMounted(() => {
  checkMobile()
  window.addEventListener('resize', checkMobile)
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', checkMobile)
})

function renderIcon(icon: typeof DesktopOutline) {
  return () => h(NIcon, null, { default: () => h(icon) })
}

// 按用途分三组：运行、资料、平台
const menuOptions: MenuOption[] = [
  {
    type: 'group',
    label: '运行',
    key: 'g-run',
    children: [
      { label: '控制台', key: '/live', icon: renderIcon(DesktopOutline) },
      { label: '任务', key: '/tasks', icon: renderIcon(ListOutline) },
      { label: '执行记录', key: '/history', icon: renderIcon(TimeOutline) },
    ],
  },
  {
    type: 'group',
    label: '资料',
    key: 'g-data',
    children: [
      { label: '预设', key: '/presets', icon: renderIcon(LayersOutline) },
      { label: '资料库', key: '/vault', icon: renderIcon(FolderOpenOutline) },
    ],
  },
  {
    type: 'group',
    label: '平台',
    key: 'g-platform',
    children: [
      { label: '系统', key: '/system', icon: renderIcon(PulseOutline) },
      { label: '设置', key: '/settings', icon: renderIcon(SettingsOutline) },
    ],
  },
]

const activeKey = computed(() => {
  if (route.path.startsWith('/vault')) return '/vault'
  if (route.path.startsWith('/settings')) return '/settings'
  return route.path
})

const hasBlockedSession = computed(() =>
  runningSessions.value.some((s) => ['paused', 'awaiting_human', 'failed'].includes(s.status)),
)

const sessionDotClass = computed(() => {
  if (hasBlockedSession.value) return 'pulse-dot--warn'
  if (activeSessionCount.value > 0) return 'pulse-dot--live'
  return 'pulse-dot--idle'
})

const sseMeta = computed(() => {
  if (state.sseStatus === 'connected') {
    return { text: '实时连接正常', dotClass: 'pulse-dot--live' }
  }
  if (state.sseStatus === 'reconnecting') {
    return { text: '实时流重连中', dotClass: 'pulse-dot--warn' }
  }
  return { text: '实时流未连接', dotClass: 'pulse-dot--err' }
})

function handleMenuSelect(key: string) {
  mobileDrawerOpen.value = false
  if (route.path !== key) {
    router.push(key)
  }
}
</script>

<template>
  <NLayout has-sider style="min-height: 100vh">
    <NLayoutSider
      v-if="!isMobile"
      bordered
      collapse-mode="width"
      :collapsed-width="60"
      :width="196"
      :collapsed="collapsed"
      show-trigger="arrow-circle"
      :content-style="SIDER_CONTENT_STYLE"
      @collapse="collapsed = true"
      @expand="collapsed = false"
    >
      <div class="brand-bar" :class="{ 'brand-bar--collapsed': collapsed }" @click="router.push('/live')">
        <div class="brand-icon">
          <NIcon :size="18" color="#ffffff" :component="ShieldCheckmarkOutline" />
        </div>
        <span v-if="!collapsed" class="brand-name">表单助手</span>
      </div>

      <NMenu
        :value="activeKey"
        :collapsed="collapsed"
        :collapsed-width="60"
        :collapsed-icon-size="19"
        :indent="18"
        :options="menuOptions"
        @update:value="handleMenuSelect"
      />
      <SolverModelSwitch :collapsed="collapsed" />
    </NLayoutSider>

    <NDrawer v-model:show="mobileDrawerOpen" placement="left" :width="220">
      <NDrawerContent body-content-style="padding: 8px 0">
        <div class="brand-bar" style="padding: 10px 18px 14px">
          <div class="brand-icon">
            <NIcon :size="18" color="#ffffff" :component="ShieldCheckmarkOutline" />
          </div>
          <span class="brand-name">表单助手</span>
        </div>
        <NMenu :value="activeKey" :options="menuOptions" @update:value="handleMenuSelect" />
        <SolverModelSwitch />
      </NDrawerContent>
    </NDrawer>

    <NLayout>
      <NLayoutHeader bordered class="app-header">
        <NSpace align="center" :size="10">
          <NButton v-if="isMobile" quaternary circle size="small" @click="mobileDrawerOpen = true">
            <template #icon>
              <NIcon :component="MenuOutline" />
            </template>
          </NButton>

          <span class="header-title">{{ route.meta?.title || '控制台' }}</span>

          <button
            type="button"
            class="session-badge"
            :class="{
              'session-badge--active': activeSessionCount > 0 && !hasBlockedSession,
              'session-badge--warn': hasBlockedSession,
            }"
            @click="router.push('/live')"
          >
            <span class="pulse-dot" :class="sessionDotClass" />
            <span v-if="activeSessionCount > 0">
              {{ activeSessionCount }} 个运行会话
            </span>
            <span v-else>空闲</span>
            <span v-if="activeSessionCount > 0" class="session-cap mono">
              {{ activeSessionCount }}/{{ maxConcurrentSessions }}
            </span>
          </button>
        </NSpace>

        <NSpace align="center" :size="6">
          <NTooltip trigger="hover">
            <template #trigger>
              <div class="sse-dot-wrap" aria-label="SSE status">
                <span class="pulse-dot" :class="sseMeta.dotClass" />
              </div>
            </template>
            {{ sseMeta.text }}
          </NTooltip>

          <NTooltip trigger="hover">
            <template #trigger>
              <NButton quaternary circle size="small" @click="toggleTheme">
                <template #icon>
                  <NIcon :size="17" :component="isDark ? SunnyOutline : MoonOutline" />
                </template>
              </NButton>
            </template>
            {{ isDark ? '浅色模式' : '深色模式' }}
          </NTooltip>

          <NTooltip trigger="hover">
            <template #trigger>
              <NButton quaternary circle size="small" @click="logout">
                <template #icon>
                  <NIcon :size="17" :component="LogOutOutline" />
                </template>
              </NButton>
            </template>
            退出登录
          </NTooltip>
        </NSpace>
      </NLayoutHeader>

      <NLayoutContent class="app-content">
        <slot />
      </NLayoutContent>
    </NLayout>
  </NLayout>
</template>

<style scoped>
.brand-bar {
  display: flex;
  align-items: center;
  gap: 10px;
  height: var(--sh-header-h);
  padding: 0 18px;
  cursor: pointer;
  user-select: none;
  margin-bottom: var(--sh-space-1);
}

.brand-bar--collapsed {
  justify-content: center;
  padding: 0;
}

.brand-icon {
  width: 30px;
  height: 30px;
  border-radius: 9px;
  background: linear-gradient(140deg, #34d399, #059669);
  box-shadow: 0 4px 12px -4px rgba(16, 185, 129, 0.6), inset 0 1px 0 rgba(255, 255, 255, 0.25);
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.brand-name {
  font-size: 14.5px;
  font-weight: 700;
  letter-spacing: -0.01em;
}

.app-content {
  min-height: calc(100vh - var(--sh-header-h));
}

.app-header {
  height: var(--sh-header-h);
  padding: 0 var(--sh-space-6) 0 var(--sh-space-5);
  backdrop-filter: saturate(1.4) blur(10px);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  position: sticky;
  top: 0;
  z-index: 20;
}

.header-title {
  font-size: 14.5px;
  font-weight: 600;
  color: var(--sh-text);
}

.session-badge {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 26px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--sh-border);
  background: var(--sh-surface-subtle);
  color: var(--sh-text-muted);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: border-color var(--sh-dur) var(--sh-ease), background-color var(--sh-dur) var(--sh-ease),
    color var(--sh-dur) var(--sh-ease);
}

.session-badge:hover {
  border-color: var(--sh-border-strong);
  color: var(--sh-text);
}

.session-badge--active {
  border-color: transparent;
  background: var(--sh-ok-soft);
  color: var(--sh-ok);
}

.session-badge--warn {
  border-color: transparent;
  background: var(--sh-warn-soft);
  color: var(--sh-warn);
}

.session-cap {
  font-size: 11px;
  opacity: 0.75;
}

.sse-dot-wrap {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border-radius: 999px;
}
</style>
