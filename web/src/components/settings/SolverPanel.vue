<script setup lang="ts">
// 设置 · 验证码求解：OpenAI / Anthropic 标准接口（Base URL + Key），可拉取模型列表并切换求解模型
import { computed, reactive, ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NForm,
  NFormItem,
  NInput,
  NInputNumber,
  NSelect,
  NSwitch,
  NTag,
  NText,
  useMessage,
  type SelectOption,
} from 'naive-ui'
import { useAppState } from '@/composables/useAppState'
import { useSolverModels } from '@/composables/useSolverModels'
import type { SolverProvider, SolverSettings, SolverUpdatePayload } from '@/types/api'

const message = useMessage()
const { state } = useAppState()
const { models, loading: modelsLoading, error: modelsError, loadModels, saveSolver } = useSolverModels()

const saved = computed<SolverSettings | null>(() => state.solver)

const PROVIDER_OPTIONS: SelectOption[] = [
  { label: 'OpenAI 兼容（/v1/chat/completions）', value: 'openai' },
  { label: 'Anthropic（/v1/messages）', value: 'anthropic' },
]

const form = reactive({
  enabled: true,
  provider: 'openai' as SolverProvider,
  apiBase: '',
  apiKey: '',
  model: '',
  maxRounds: 5,
})

function resetForm(s: SolverSettings | null) {
  if (!s) return
  form.enabled = s.enabled
  form.provider = s.provider
  form.apiBase = s.api_base
  form.apiKey = ''
  form.model = s.model
  form.maxRounds = s.max_rounds
}

function formMatches(s: SolverSettings): boolean {
  return (
    form.enabled === s.enabled &&
    form.provider === s.provider &&
    form.apiBase.trim() === s.api_base &&
    !form.apiKey.trim() &&
    form.model.trim() === s.model &&
    form.maxRounds === s.max_rounds
  )
}

// 首次加载填表；之后别处（如侧栏切换器）改了设置，表单没被编辑过就跟着更新
watch(
  saved,
  (s, prev) => {
    if (s && (!prev || formMatches(prev))) resetForm(s)
  },
  { immediate: true },
)

const endpointChanged = computed(
  () => !!saved.value && (form.apiBase.trim() !== saved.value.api_base || form.provider !== saved.value.provider),
)

const modelOptions = computed<SelectOption[]>(() => {
  const ids = new Set(models.value)
  if (form.model) ids.add(form.model)
  return [...ids].sort().map((id) => ({ label: id, value: id }))
})

async function fetchModels() {
  try {
    const list = await loadModels(
      {
        provider: form.provider,
        api_base: form.apiBase.trim(),
        ...(form.apiKey.trim() ? { api_key: form.apiKey.trim() } : {}),
      },
      true,
    )
    message.success(`获取到 ${list.length} 个模型`)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '获取模型列表失败')
  }
}

const dirty = computed(() => {
  const s = saved.value
  if (!s) return false
  return (
    form.enabled !== s.enabled ||
    form.provider !== s.provider ||
    form.apiBase.trim() !== s.api_base ||
    !!form.apiKey.trim() ||
    form.model.trim() !== s.model ||
    form.maxRounds !== s.max_rounds
  )
})

const saving = ref(false)
async function save() {
  const s = saved.value
  if (!s) return
  const payload: SolverUpdatePayload = {
    enabled: form.enabled,
    provider: form.provider,
    model: form.model.trim(),
    max_rounds: form.maxRounds,
  }
  if (form.apiBase.trim() !== s.api_base) payload.api_base = form.apiBase.trim()
  if (form.apiKey.trim()) payload.api_key = form.apiKey.trim()
  saving.value = true
  try {
    const next = await saveSolver(payload)
    resetForm(next)
    message.success('求解设置已保存，下一次验证码即生效')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存失败')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div v-if="!saved" class="solver-wrap">
    <NAlert type="info" :bordered="false">浏览器未启用，没有验证码求解器。</NAlert>
  </div>
  <div v-else class="solver-wrap">
    <div class="solver-card">
      <div class="solver-head">
        <div class="solver-title">
          <span>验证码自动求解</span>
          <NTag size="tiny" :bordered="false" :type="saved.ready ? 'success' : saved.enabled ? 'warning' : 'default'">
            {{ saved.ready ? '已生效' : saved.enabled ? '未配置完整' : '未启用' }}
          </NTag>
          <NTag size="tiny" :bordered="false">{{ saved.source === 'panel' ? '面板配置' : '环境变量' }}</NTag>
        </div>
        <NSwitch v-model:value="form.enabled" size="small" />
      </div>
      <NForm label-placement="top" size="small" class="solver-form">
        <div class="form-row">
          <NFormItem label="接口类型">
            <NSelect v-model:value="form.provider" :options="PROVIDER_OPTIONS" />
          </NFormItem>
          <NFormItem label="最多轮数" feedback="每次验证最多提交几轮">
            <NInputNumber v-model:value="form.maxRounds" :min="1" :max="10" :precision="0" style="width: 100%" />
          </NFormItem>
        </div>
        <NFormItem label="Base URL" feedback="例如 https://api.openai.com/v1，或本机代理 http://127.0.0.1:8317/v1">
          <NInput v-model:value="form.apiBase" class="mono" placeholder="https://api.openai.com/v1" />
        </NFormItem>
        <NFormItem
          label="API Key"
          :feedback="endpointChanged && !form.apiKey.trim() ? '换了 Base URL 需要重新填写 Key' : undefined"
        >
          <NInput
            v-model:value="form.apiKey"
            type="password"
            show-password-on="click"
            class="mono"
            :placeholder="saved.has_key ? `已保存 ${saved.key_hint}，留空不修改` : 'sk-…'"
          />
        </NFormItem>
        <NFormItem label="求解模型" :feedback="modelsError || '需要支持图片输入的模型；可直接输入模型 ID'">
          <div class="model-row">
            <NSelect
              v-model:value="form.model"
              :options="modelOptions"
              filterable
              tag
              :loading="modelsLoading"
              placeholder="选择或输入模型 ID"
              class="mono"
            />
            <NButton
              secondary
              :loading="modelsLoading"
              :disabled="!form.apiBase.trim() || (endpointChanged && !form.apiKey.trim())"
              @click="fetchModels"
            >
              获取模型列表
            </NButton>
          </div>
        </NFormItem>
      </NForm>
      <NText depth="3" class="note">
        Key 只保存在加密存储里，面板只显示是否已设置；保存后立即切换，正在求解的那一次仍用原模型跑完。
      </NText>
    </div>

    <div class="save-bar">
      <NText v-if="dirty" depth="3">有未保存的修改</NText>
      <NButton :disabled="!dirty" @click="resetForm(saved)">撤销</NButton>
      <NButton type="primary" :loading="saving" :disabled="!dirty || !form.model.trim()" @click="save">
        保存求解设置
      </NButton>
    </div>
  </div>
</template>

<style scoped>
.solver-wrap {
  display: flex;
  flex-direction: column;
  gap: 14px;
  max-width: 760px;
}

.solver-card {
  border: 1px solid var(--sh-border);
  border-radius: 10px;
  padding: 12px 14px;
  background: var(--sh-surface);
}

.solver-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
}

.solver-title {
  display: flex;
  align-items: center;
  gap: 8px;
  font-weight: 600;
  font-size: 14px;
}

.solver-form :deep(.n-form-item) {
  margin-bottom: 2px;
}

.form-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}

.model-row {
  display: flex;
  gap: 8px;
  width: 100%;
}

.model-row :deep(.n-select) {
  flex: 1;
  min-width: 0;
}

.note {
  display: block;
  margin-top: 10px;
  font-size: 12px;
}

.save-bar {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 10px;
}

@media (max-width: 640px) {
  .form-row {
    grid-template-columns: 1fr;
  }
}
</style>
