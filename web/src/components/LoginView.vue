<script setup lang="ts">
import { ref } from 'vue'
import {
  NAlert,
  NButton,
  NCard,
  NForm,
  NFormItem,
  NIcon,
  NInput,
  NSpace,
  NText,
} from 'naive-ui'
import { LockClosedOutline, MoonOutline, ShieldCheckmarkOutline, SunnyOutline } from '@vicons/ionicons5'
import { useAppState } from '@/composables/useAppState'
import { useTheme } from '@/composables/useTheme'

const { login } = useAppState()
const { isDark, toggleTheme } = useTheme()

const password = ref('')
const loading = ref(false)
const errorText = ref('')
const sso = ref('') // what its button says, when one is set up
fetch('/api/auth/sso').then((r) => (r.ok ? r.json() : null)).then((v) => v?.enabled && (sso.value = v.name ? `使用 ${v.name} 登录` : '统一登录')).catch(() => {})
const withSSO = () => location.assign('/api/auth/sso/start')

async function handleSubmit() {
  if (!password.value.trim()) {
    errorText.value = '请输入访问密码'
    return
  }
  loading.value = true
  errorText.value = ''
  try {
    await login(password.value)
    password.value = ''
  } catch (err) {
    errorText.value = err instanceof Error ? err.message : '登录失败，请检查密码'
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="login-backdrop">
    <div class="login-theme-btn">
      <NButton quaternary circle @click="toggleTheme">
        <template #icon>
          <NIcon :component="isDark ? SunnyOutline : MoonOutline" />
        </template>
      </NButton>
    </div>

    <NCard class="login-card" :bordered="true">
      <NSpace vertical :size="18">
        <div class="login-header">
          <div class="login-logo">
            <NIcon :size="22" color="#ffffff" :component="ShieldCheckmarkOutline" />
          </div>
          <div>
            <div class="login-title">表单助手</div>
            <NText depth="3" style="font-size: 12.5px">本地加密控制面板</NText>
          </div>
        </div>

        <NAlert v-if="errorText" type="error" :show-icon="true" closable @close="errorText = ''">
          {{ errorText }}
        </NAlert>

        <NForm @submit.prevent="handleSubmit">
          <NFormItem label="访问密码">
            <NInput
              v-model:value="password"
              type="password"
              show-password-on="click"
              placeholder="输入面板密码"
              size="large"
              autofocus
              @keyup.enter="handleSubmit"
            >
              <template #prefix>
                <NIcon :component="LockClosedOutline" />
              </template>
            </NInput>
          </NFormItem>
          <NButton
            type="primary"
            block
            size="large"
            :loading="loading"
            attr-type="submit"
            @click="handleSubmit"
          >
            登录
          </NButton>
          <NButton v-if="sso" block size="large" style="margin-top: 12px" @click="withSSO">{{ sso }}</NButton>
        </NForm>
      </NSpace>
    </NCard>
  </div>
</template>

<style scoped>
.login-backdrop {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
  position: relative;
}

.login-theme-btn {
  position: fixed;
  top: 14px;
  right: 14px;
}

.login-card {
  width: 100%;
  max-width: 380px;
  border-radius: 12px;
}

.login-header {
  display: flex;
  align-items: center;
  gap: 12px;
}

.login-logo {
  width: 40px;
  height: 40px;
  border-radius: 10px;
  background: linear-gradient(140deg, #34d399, #059669);
  box-shadow: 0 4px 12px -4px rgba(16, 185, 129, 0.6), inset 0 1px 0 rgba(255, 255, 255, 0.25);
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.login-title {
  font-size: 18px;
  font-weight: 700;
  line-height: 1.2;
}
</style>
