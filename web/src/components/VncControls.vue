<script setup lang="ts">
// 实时画面的触屏键盘条：手机上远程页面不会弹出输入法，这里输入文字并发送到远程当前光标处。
// 同时把远程画面尺寸转给父组件，用于在窄屏上按比例设置画面框高度。
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { NButton, NIcon, NInput, useMessage } from 'naive-ui'
import { SendOutline } from '@vicons/ionicons5'

interface ShViewer {
  typeText(text: string): boolean
  pressKey(name: string): boolean
  selectAll(): boolean
}

interface ViewerMessage {
  type: 'sh-vnc'
  state: string
  width: number
  height: number
}

export interface VncSize {
  width: number
  height: number
}

const props = defineProps<{ frame: HTMLIFrameElement | null }>()
const emit = defineEmits<{ size: [VncSize] }>()

const message = useMessage()
const touch = window.matchMedia('(pointer: coarse)').matches
const text = ref('')

const QUICK_KEYS: Array<{ key: string; label: string }> = [
  { key: 'Enter', label: '回车' },
  { key: 'Backspace', label: '退格' },
  { key: 'Tab', label: 'Tab' },
  { key: 'Escape', label: 'Esc' },
  { key: 'ArrowLeft', label: '←' },
  { key: 'ArrowRight', label: '→' },
  { key: 'ArrowUp', label: '↑' },
  { key: 'ArrowDown', label: '↓' },
]

function viewer(): ShViewer | null {
  const win = props.frame?.contentWindow as (Window & { shViewer?: ShViewer }) | null | undefined
  return win?.shViewer ?? null
}

function onMessage(ev: MessageEvent) {
  if (ev.origin !== window.location.origin || ev.source !== props.frame?.contentWindow) return
  const data = ev.data as ViewerMessage
  if (data?.type === 'sh-vnc' && data.width > 0 && data.height > 0) {
    emit('size', { width: data.width, height: data.height })
  }
}

onMounted(() => window.addEventListener('message', onMessage))
onBeforeUnmount(() => window.removeEventListener('message', onMessage))

function run(action: (v: ShViewer) => boolean): boolean {
  const v = viewer()
  if (v && action(v)) return true
  message.warning('远程画面未连接')
  return false
}

function sendText() {
  if (text.value && run((v) => v.typeText(text.value))) text.value = ''
}
</script>

<template>
  <div v-if="touch" class="vnc-keys">
    <div class="vk-row">
      <NInput
        v-model:value="text"
        size="small"
        class="vk-text"
        placeholder="输入文字，发送到远程当前光标处"
        :input-props="{ autocapitalize: 'off', autocorrect: 'off', spellcheck: false, enterkeyhint: 'send' }"
        @keydown.enter.prevent="sendText"
      />
      <NButton size="small" type="primary" :disabled="!text" @click="sendText">
        <template #icon><NIcon :component="SendOutline" /></template>
        发送
      </NButton>
    </div>
    <div class="vk-strip">
      <NButton v-for="k in QUICK_KEYS" :key="k.key" size="small" secondary @click="run((v) => v.pressKey(k.key))">
        {{ k.label }}
      </NButton>
      <NButton size="small" secondary @click="run((v) => v.selectAll())">全选</NButton>
    </div>
  </div>
</template>

<style scoped>
.vnc-keys {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--sh-border);
  background: var(--sh-surface-subtle);
}

.vk-row {
  display: flex;
  gap: 6px;
}

.vk-text {
  flex: 1 1 0;
  min-width: 0;
}

/* 快捷键横向滑动，不把画面挤到屏幕外 */
.vk-strip {
  display: flex;
  gap: 4px;
  overflow-x: auto;
  scrollbar-width: none;
}

.vk-strip::-webkit-scrollbar {
  display: none;
}

.vk-strip :deep(.n-button) {
  flex: none;
  min-height: 32px;
}
</style>
