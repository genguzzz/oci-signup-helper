<script setup lang="ts">
import { onBeforeUnmount, onMounted } from 'vue'
import { RouterView } from 'vue-router'
import {
  NConfigProvider,
  NDialogProvider,
  NGlobalStyle,
  NMessageProvider,
  NNotificationProvider,
  NSpin,
  dateZhCN,
  zhCN,
} from 'naive-ui'
import { useTheme } from '@/composables/useTheme'
import { useAppState } from '@/composables/useAppState'
import AppShell from '@/components/AppShell.vue'
import LoginView from '@/components/LoginView.vue'

const { naiveTheme, themeOverrides } = useTheme()
const { state, loadBootstrap, stopStream } = useAppState()

onMounted(async () => {
  try {
    await loadBootstrap()
  } catch {
    // Non-401 startup error leaves authChecked true so LoginView or retry can recover
  }
})

onBeforeUnmount(() => {
  stopStream()
})
</script>

<template>
  <NConfigProvider
    :theme="naiveTheme"
    :theme-overrides="themeOverrides"
    :locale="zhCN"
    :date-locale="dateZhCN"
  >
    <NGlobalStyle />
    <NDialogProvider>
      <NNotificationProvider>
        <NMessageProvider>
          <div v-if="!state.authChecked" class="boot-loader">
            <NSpin size="large" description="正在连接控制面板..." />
          </div>
          <LoginView v-else-if="!state.authenticated" />
          <AppShell v-else>
            <RouterView v-slot="{ Component, route }">
              <Transition name="page" mode="out-in">
                <component :is="Component" :key="route.path" />
              </Transition>
            </RouterView>
          </AppShell>
        </NMessageProvider>
      </NNotificationProvider>
    </NDialogProvider>
  </NConfigProvider>
</template>

<style scoped>
.boot-loader {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
}
</style>
