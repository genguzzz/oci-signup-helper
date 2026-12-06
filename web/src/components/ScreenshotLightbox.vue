<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted } from 'vue'
import { NButton, NIcon, NModal, NSpace, NTag, NText } from 'naive-ui'
import {
  ChevronBackOutline,
  ChevronForwardOutline,
  OpenOutline,
} from '@vicons/ionicons5'
import type { ScreenshotMeta } from '@/types/api'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{
  show: boolean
  screenshots: ScreenshotMeta[]
  index: number
}>()

const emit = defineEmits<{
  (e: 'update:show', value: boolean): void
  (e: 'update:index', value: number): void
}>()

const current = computed(() => props.screenshots[props.index] || null)
const hasPrev = computed(() => props.index > 0)
const hasNext = computed(() => props.index < props.screenshots.length - 1)

function prev() {
  if (hasPrev.value) emit('update:index', props.index - 1)
}

function next() {
  if (hasNext.value) emit('update:index', props.index + 1)
}

function onKeydown(e: KeyboardEvent) {
  if (!props.show) return
  if (e.key === 'ArrowLeft') prev()
  if (e.key === 'ArrowRight') next()
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <NModal
    :show="show"
    preset="card"
    :style="{ width: 'min(1120px, 94vw)' }"
    :title="current ? `${current.label || current.filename} (${index + 1} / ${screenshots.length})` : '截图预览'"
    @update:show="(v) => emit('update:show', v)"
  >
    <template v-if="current">
      <div class="lightbox-meta">
        <NSpace align="center" :size="8" wrap>
          <NTag size="small" type="info" :bordered="false" class="mono">
            {{ current.stage || 'manual' }}
          </NTag>
          <NText>{{ current.caption || current.label }}</NText>
          <NText depth="3" class="mono" style="font-size: 12px">
            {{ formatDateTime(current.taken_at) }}
          </NText>
        </NSpace>

        <NSpace :size="6">
          <NButton size="small" :disabled="!hasPrev" @click="prev">
            <template #icon>
              <NIcon :component="ChevronBackOutline" />
            </template>
            上一张
          </NButton>
          <NButton size="small" :disabled="!hasNext" @click="next">
            下一张
            <template #icon>
              <NIcon :component="ChevronForwardOutline" />
            </template>
          </NButton>
          <NButton size="small" secondary tag="a" :href="current.url" target="_blank" rel="noopener noreferrer">
            <template #icon>
              <NIcon :component="OpenOutline" />
            </template>
            新标签打开
          </NButton>
        </NSpace>
      </div>

      <div class="lightbox-stage">
        <img :src="current.url" :alt="current.caption || current.label" class="lightbox-img" />
      </div>
    </template>
  </NModal>
</template>

<style scoped>
.lightbox-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 12px;
}

.lightbox-stage {
  background: #0a0d12;
  border-radius: 8px;
  border: 1px solid var(--sh-border-subtle);
  display: flex;
  align-items: center;
  justify-content: center;
  max-height: 74vh;
  overflow: auto;
}

.lightbox-img {
  max-width: 100%;
  max-height: 72vh;
  object-fit: contain;
  display: block;
}
</style>
