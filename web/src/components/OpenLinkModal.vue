<script setup lang="ts">
import { ref, watch } from 'vue'
import { NAlert, NButton, NInput, NModal, NSpace, useMessage } from 'naive-ui'
import { tasksApi } from '@/api/client'

const props = defineProps<{
  show: boolean
  taskId: string
}>()

const emit = defineEmits<{
  (e: 'update:show', value: boolean): void
  (e: 'submitted'): void
}>()

const message = useMessage()
const url = ref('')
const submitting = ref(false)

watch(
  () => props.show,
  (val) => {
    if (val) url.value = ''
  },
)

async function handleSubmit() {
  const cleaned = url.value.trim()
  if (!cleaned) {
    message.warning('请粘贴完整的验证链接')
    return
  }
  submitting.value = true
  try {
    await tasksApi.openLink(props.taskId, cleaned)
    url.value = ''
    message.success('已指令浏览器打开验证链接')
    emit('submitted')
    emit('update:show', false)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '打开验证链接失败')
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <NModal
    :show="show"
    preset="card"
    title="打开邮箱验证链接"
    style="width: min(560px, 92vw)"
    @update:show="(v) => emit('update:show', v)"
  >
    <NSpace vertical :size="12">
      <NAlert type="info" :show-icon="true">
        验证链接中的查询参数仅送入当前运行中的浏览器页面，不会被写入日志或持久化明文。
      </NAlert>
      <NInput
        v-model:value="url"
        type="textarea"
        :rows="3"
        placeholder="粘贴完整 https://... 验证链接"
      />
      <NSpace justify="end">
        <NButton @click="emit('update:show', false)">取消</NButton>
        <NButton type="primary" :loading="submitting" @click="handleSubmit">
          在浏览器中打开
        </NButton>
      </NSpace>
    </NSpace>
  </NModal>
</template>
