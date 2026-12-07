<script setup lang="ts">
import { computed, h, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NButton, NIcon, NPopover, NSelect, NTag, type SelectOption } from 'naive-ui'
import { FilterOutline } from '@vicons/ionicons5'

/**
 * 工具栏里的筛选：按 dims 的顺序（最常用在前）平铺宽度放得下的下拉框，其余收进「更多」。
 * 选中值在框里只显示纯文字并截断，框始终一行高。
 */
const props = defineProps<{
  dims: string[]
  dimLabel: (dim: string) => string
  /** 选中值的显示文字（框里的小标签）；value 为下拉框里的原始值 */
  valueLabel: (dim: string, value: string) => string
  options: (dim: string) => SelectOption[]
  value: (dim: string) => string[]
}>()

const emit = defineEmits<{
  (e: 'change', dim: string, values: string[]): void
  /** 收在「更多」里的维度，页面可据此把它们的已选值显示成小块 */
  (e: 'hidden', dims: string[]): void
}>()

const SELECT_W = 168
const GAP = 8
const MORE_W = 84

const el = ref<HTMLElement | null>(null)
const inlineCount = ref(2)
let observer: ResizeObserver | null = null

function fit(width: number) {
  const all = props.dims.length
  if (width >= all * SELECT_W + (all - 1) * GAP) inlineCount.value = all
  else inlineCount.value = Math.max(0, Math.floor((width - MORE_W) / (SELECT_W + GAP)))
}

onMounted(() => {
  if (!el.value || typeof ResizeObserver === 'undefined') return
  observer = new ResizeObserver((entries) => fit(entries[0].contentRect.width))
  observer.observe(el.value)
})
onBeforeUnmount(() => observer?.disconnect())

const inlineDims = computed(() => props.dims.slice(0, inlineCount.value))
const moreDims = computed(() => props.dims.slice(inlineCount.value))
const moreCount = computed(() => moreDims.value.reduce((n, d) => n + props.value(d).length, 0))
watch(moreDims, (v) => emit('hidden', v), { immediate: true })

function tagRenderer(dim: string) {
  return ({ option, handleClose }: { option: SelectOption; handleClose: () => void }) => {
    const text = props.valueLabel(dim, String(option.value ?? ''))
    return h(
      NTag,
      { size: 'small', closable: true, bordered: false, onClose: handleClose, class: 'inline-filters__tag', title: text },
      { default: () => text },
    )
  }
}
</script>

<template>
  <div ref="el" class="inline-filters">
    <NSelect
      v-for="dim in inlineDims"
      :key="dim"
      class="inline-filters__select"
      size="small"
      multiple
      filterable
      clearable
      :max-tag-count="1"
      :render-tag="tagRenderer(dim)"
      :placeholder="dimLabel(dim)"
      :options="options(dim)"
      :value="value(dim)"
      :consistent-menu-width="false"
      @update:value="(v: string[]) => emit('change', dim, v)"
    />
    <NPopover v-if="moreDims.length" trigger="click" placement="bottom-end" :show-arrow="false">
      <template #trigger>
        <NButton size="small" secondary :type="moreCount ? 'primary' : 'default'" class="inline-filters__more">
          <template #icon>
            <NIcon :component="FilterOutline" />
          </template>
          {{ inlineDims.length ? '更多' : '筛选' }}<span v-if="moreCount" class="mono">&nbsp;{{ moreCount }}</span>
        </NButton>
      </template>
      <div class="inline-filters__grid">
        <!-- div, not label: a label forwards clicks to the select and reopens its menu -->
        <div v-for="dim in moreDims" :key="dim" class="inline-filters__item">
          <span>{{ dimLabel(dim) }}</span>
          <NSelect
            size="small"
            multiple
            filterable
            clearable
            max-tag-count="responsive"
            placeholder="不限"
            :options="options(dim)"
            :value="value(dim)"
            :consistent-menu-width="false"
            @update:value="(v: string[]) => emit('change', dim, v)"
          />
        </div>
      </div>
    </NPopover>
  </div>
</template>

<style scoped>
.inline-filters {
  display: flex;
  flex: 1 1 0;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  min-width: 84px;
}

.inline-filters__select {
  flex: 0 0 168px;
  width: 168px;
}

.inline-filters__more {
  flex-shrink: 0;
}

/* 始终一行：已选值可收缩截断，搜索输入接在同一行，聚焦时高度不变 */
.inline-filters :deep(.n-base-selection-tags) {
  flex-wrap: nowrap;
  overflow: hidden;
}

.inline-filters :deep(.n-base-selection-tag-wrapper) {
  flex: 0 1 auto;
  min-width: 0;
}

.inline-filters :deep(.n-base-selection-input-tag) {
  flex: 1 0 16px;
  min-width: 16px;
}

.inline-filters :deep(.inline-filters__tag) {
  max-width: 100%;
}

.inline-filters :deep(.inline-filters__tag .n-tag__content) {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.inline-filters__grid {
  display: grid;
  grid-template-columns: repeat(2, 240px);
  gap: var(--sh-space-3) var(--sh-space-4);
  padding: var(--sh-space-2) var(--sh-space-1);
}

.inline-filters__item {
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
  color: var(--sh-text-muted);
}

@media (max-width: 768px) {
  .inline-filters__grid {
    grid-template-columns: minmax(0, 1fr);
    width: min(320px, calc(100vw - 48px));
    max-height: 60vh;
    overflow-y: auto;
  }
}
</style>
