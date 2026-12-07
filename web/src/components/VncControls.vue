<script setup lang="ts">
// 实时画面工具条：显示模式（适应 / 1:1 拖动）、画质、按键与文字输入。
// 通过同源 iframe 里的 window.shViewer 控制 noVNC，手机上不依赖远程页面弹出输入法。
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NButton, NIcon, NInput, NPopover, NRadioButton, NRadioGroup, NTooltip, useMessage } from 'naive-ui'
import {
  ExpandOutline,
  HandLeftOutline,
  KeypadOutline,
  RefreshOutline,
  SendOutline,
} from '@vicons/ionicons5'

type ViewMode = 'fit' | 'pan'
type Quality = 'sharp' | 'balanced' | 'saver'

interface ShViewer {
  state: string
  settings: { mode: ViewMode; quality: Quality; coarse: boolean }
  setMode(mode: ViewMode): void
  setQuality(level: Quality): void
  typeText(text: string): boolean
  pressKey(name: string): boolean
  pressCombo(letter: string): boolean
  reconnect(): void
  focus(): void
}

interface ViewerMessage {
  type: 'sh-vnc'
  state: string
  mode: ViewMode
  quality: Quality
  coarse: boolean
  width: number
  height: number
}

export interface VncLayout {
  mode: ViewMode
  width: number
  height: number
}

const props = defineProps<{ frame: HTMLIFrameElement | null }>()
const emit = defineEmits<{ layout: [VncLayout] }>()

const message = useMessage()
const state = ref('connecting')
const mode = ref<ViewMode>('fit')
const quality = ref<Quality>('balanced')
const coarse = ref(window.matchMedia('(pointer: coarse)').matches || navigator.maxTouchPoints > 0)
const keysOpen = ref(coarse.value)
const text = ref('')
const pressEnter = ref(false)
const fbWidth = ref(0)
const fbHeight = ref(0)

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
  try {
    const win = props.frame?.contentWindow as (Window & { shViewer?: ShViewer }) | null | undefined
    return win?.shViewer ?? null
  } catch {
    return null
  }
}

function onMessage(ev: MessageEvent) {
  if (ev.origin !== window.location.origin || ev.source !== props.frame?.contentWindow) return
  const data = ev.data as ViewerMessage
  if (!data || data.type !== 'sh-vnc') return
  state.value = data.state
  mode.value = data.mode
  quality.value = data.quality
  if (data.width > 0 && data.height > 0) {
    fbWidth.value = data.width
    fbHeight.value = data.height
  }
}

watch([mode, fbWidth, fbHeight], () => emit('layout', { mode: mode.value, width: fbWidth.value, height: fbHeight.value }), {
  immediate: true,
})

onMounted(() => window.addEventListener('message', onMessage))
onBeforeUnmount(() => window.removeEventListener('message', onMessage))

watch(
  () => props.frame,
  () => {
    state.value = 'connecting'
  },
)

function setMode(next: ViewMode) {
  mode.value = next
  viewer()?.setMode(next)
}

function setQuality(next: Quality) {
  quality.value = next
  viewer()?.setQuality(next)
}

function press(key: string) {
  if (!viewer()?.pressKey(key)) message.warning('远程画面未连接')
}

function combo(letter: string) {
  if (!viewer()?.pressCombo(letter)) message.warning('远程画面未连接')
}

function sendText() {
  const v = viewer()
  if (!text.value) return
  if (!v || !v.typeText(text.value)) {
    message.warning('远程画面未连接')
    return
  }
  if (pressEnter.value) v.pressKey('Enter')
  text.value = ''
}

function reconnect() {
  viewer()?.reconnect()
}
</script>

<template>
  <div class="vnc-controls" :class="{ 'vnc-controls--touch': coarse }">
    <div class="vc-row">
      <span class="vc-state" :class="`vc-state--${state}`" :title="state" />
      <NRadioGroup size="small" :value="mode" @update:value="setMode">
        <NRadioButton value="fit">
          <span class="vc-btn-label"><NIcon :component="ExpandOutline" />适应</span>
        </NRadioButton>
        <NRadioButton value="pan">
          <span class="vc-btn-label"><NIcon :component="HandLeftOutline" />1:1 拖动</span>
        </NRadioButton>
      </NRadioGroup>
      <NRadioGroup size="small" :value="quality" @update:value="setQuality">
        <NRadioButton value="sharp">清晰</NRadioButton>
        <NRadioButton value="balanced">均衡</NRadioButton>
        <NRadioButton value="saver">省流</NRadioButton>
      </NRadioGroup>
      <div class="vc-actions">
      <NButton size="small" :secondary="!keysOpen" :type="keysOpen ? 'primary' : 'default'" @click="keysOpen = !keysOpen">
        <template #icon><NIcon :component="KeypadOutline" /></template>
        键盘
      </NButton>
      <NTooltip>
        <template #trigger>
          <NButton size="small" quaternary @click="reconnect">
            <template #icon><NIcon :component="RefreshOutline" /></template>
          </NButton>
        </template>
        重连画面
      </NTooltip>
      <NPopover v-if="coarse" trigger="click" placement="bottom-end">
        <template #trigger>
          <NButton size="small" quaternary>?</NButton>
        </template>
        <div class="vc-help">
          轻点 = 点击 · 双指轻点 = 右键 · 双指拖动 = 滚动 · 双指捏合 = 缩放网页<br />
          「1:1 拖动」下单指拖动平移画面，适合点小按钮
        </div>
      </NPopover>
      </div>
    </div>
    <div v-if="keysOpen" class="vc-row vc-row--keys">
      <NInput
        v-model:value="text"
        size="small"
        class="vc-text"
        placeholder="输入文字，发送到远程当前光标处"
        :input-props="{ autocapitalize: 'off', autocorrect: 'off', spellcheck: false, enterkeyhint: 'send' }"
        @keydown.enter.prevent="sendText"
      />
      <NButton size="small" type="primary" :disabled="!text" @click="sendText">
        <template #icon><NIcon :component="SendOutline" /></template>
        发送
      </NButton>
      <div class="vc-keys">
        <NButton size="small" :type="pressEnter ? 'primary' : 'default'" secondary @click="pressEnter = !pressEnter">
          {{ pressEnter ? '发送后回车' : '不回车' }}
        </NButton>
        <NButton v-for="k in QUICK_KEYS" :key="k.key" size="small" secondary @click="press(k.key)">{{ k.label }}</NButton>
        <NButton size="small" secondary @click="combo('a')">全选</NButton>
      </div>
    </div>
  </div>
</template>

<style scoped>
.vnc-controls {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--sh-border);
  background: var(--sh-surface-subtle);
}

.vc-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.vc-row--keys {
  gap: 6px;
}

.vc-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  margin-left: auto;
}

.vc-btn-label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.vc-state {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: #f59e0b;
  flex: none;
}

.vc-state--connected {
  background: #10b981;
}

.vc-state--failed {
  background: #ef4444;
}

.vc-text {
  flex: 1 1 220px;
  min-width: 160px;
}

.vc-keys {
  display: flex;
  gap: 4px;
  flex-wrap: wrap;
}

/* 触屏：文字框与发送占一行，快捷键横向滑动，不把画面挤到屏幕外 */
.vnc-controls--touch .vc-row {
  gap: 6px;
}

.vnc-controls--touch .vc-text {
  flex: 1 1 0;
  min-width: 0;
}

.vnc-controls--touch .vc-keys {
  flex: 1 0 100%;
  flex-wrap: nowrap;
  overflow-x: auto;
  scrollbar-width: none;
  -webkit-overflow-scrolling: touch;
}

.vnc-controls--touch .vc-keys::-webkit-scrollbar {
  display: none;
}

.vnc-controls--touch .vc-keys :deep(.n-button) {
  flex: none;
}

.vc-help {
  max-width: 260px;
  font-size: 12.5px;
  line-height: 1.6;
}

.vnc-controls--touch :deep(.n-button) {
  min-height: 32px;
}
</style>
