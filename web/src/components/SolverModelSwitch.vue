<script setup lang="ts">
// 侧栏左下角：当前验证码求解模型，下拉即可切换（模型列表来自已保存接口的标准 /models）
import { computed, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NIcon, NSelect, NTooltip, useMessage, type SelectOption } from 'naive-ui'
import { EyeOutline } from '@vicons/ionicons5'
import { useAppState } from '@/composables/useAppState'
import { useSolverModels } from '@/composables/useSolverModels'

const props = defineProps<{ collapsed?: boolean }>()

const router = useRouter()
const message = useMessage()
const { state } = useAppState()
const { models, loading, loadModels, saveSolver } = useSolverModels()

const solver = computed(() => state.solver)
const switching = ref(false)

const options = computed<SelectOption[]>(() => {
  const ids = new Set(models.value)
  if (solver.value?.model) ids.add(solver.value.model)
  return [...ids].sort().map((id) => ({ label: id, value: id }))
})

const statusText = computed(() => {
  const s = solver.value
  if (!s) return '验证码求解不可用'
  if (s.ready) return `验证码求解：${s.model}`
  return s.enabled ? '验证码求解未配置完整' : '验证码求解已关闭'
})

async function onOpen(show: boolean) {
  if (!show || !solver.value?.api_base || !solver.value.has_key) return
  try {
    await loadModels()
  } catch {
    message.warning('获取模型列表失败，可直接输入模型 ID 或去设置里检查接口')
  }
}

async function onSelect(model: string) {
  if (!model || model === solver.value?.model) return
  switching.value = true
  try {
    await saveSolver({ model })
    message.success(`求解模型已切换为 ${model}`)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '切换失败')
  } finally {
    switching.value = false
  }
}

function openSettings() {
  router.push({ path: '/settings', query: { tab: 'solver' } })
}
</script>

<template>
  <div v-if="solver" class="solver-switch" :class="{ 'solver-switch--collapsed': props.collapsed }">
    <NTooltip v-if="props.collapsed" placement="right">
      <template #trigger>
        <button type="button" class="solver-icon-btn" @click="openSettings">
          <NIcon :size="17" :component="EyeOutline" />
          <span class="pulse-dot solver-dot" :class="solver.ready ? 'pulse-dot--live' : 'pulse-dot--idle'" />
        </button>
      </template>
      {{ statusText }}
    </NTooltip>
    <template v-else>
      <button type="button" class="solver-label" @click="openSettings">
        <span class="pulse-dot" :class="solver.ready ? 'pulse-dot--live' : 'pulse-dot--idle'" />
        <span>验证码模型</span>
      </button>
      <NSelect
        size="small"
        :value="solver.model || null"
        :options="options"
        filterable
        tag
        :loading="loading || switching"
        :disabled="switching || !solver.has_key || !solver.api_base"
        :consistent-menu-width="false"
        placement="top-start"
        placeholder="未配置，点上方进入设置"
        class="mono solver-select"
        @update:show="onOpen"
        @update:value="onSelect"
      />
    </template>
  </div>
</template>

<style scoped>
.solver-switch {
  position: sticky;
  bottom: 0;
  margin-top: auto;
  padding: 10px 12px 12px;
  border-top: 1px solid var(--sh-border);
  background: inherit;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.solver-switch--collapsed {
  align-items: center;
  padding: 10px 0 12px;
}

.solver-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 0;
  border: 0;
  background: none;
  color: var(--sh-text-muted);
  font-size: 11.5px;
  cursor: pointer;
}

.solver-label:hover {
  color: var(--sh-text);
}

.solver-select :deep(.n-base-selection-label) {
  font-size: 12px;
}

.solver-icon-btn {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 34px;
  height: 34px;
  border: 0;
  border-radius: 8px;
  background: none;
  color: var(--sh-text-muted);
  cursor: pointer;
}

.solver-icon-btn:hover {
  background: var(--sh-surface-subtle);
  color: var(--sh-text);
}

.solver-dot {
  position: absolute;
  top: 6px;
  right: 6px;
}
</style>
