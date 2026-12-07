<script setup lang="ts">
import { computed, ref } from 'vue'
import { NIcon, NTag } from 'naive-ui'
import { ChevronDownOutline, ChevronUpOutline, WarningOutline } from '@vicons/ionicons5'
import type { NetworkErrorEntry } from '@/types/api'
import { formatTime } from '@/utils/format'

const props = defineProps<{
  errors: NetworkErrorEntry[]
}>()

const expanded = ref(false)

const latest = computed<NetworkErrorEntry | null>(() => {
  if (!props.errors || props.errors.length === 0) return null
  // Prefer high-signal OCI/CyberSource codes (481, CSDM*, ABC) if present
  const highPriority = [...props.errors]
    .reverse()
    .find((e) => /^(481|CSDM\d+|ABC|475|476|203|204|208|231|232|233|520)$/i.test(e.code))
  return highPriority || props.errors[props.errors.length - 1]
})

const severityClass = computed(() => {
  const code = (latest.value?.code || '').toUpperCase()
  if (code === '481' || code.startsWith('CSDM') || code === 'ABC' || code === '520') {
    return 'net-alert--critical'
  }
  return ''
})
</script>

<template>
  <div v-if="latest" class="net-alert" :class="severityClass">
    <div class="net-alert-main">
      <div class="net-alert-left">
        <span class="net-code-badge mono">
          <span class="net-code-dot" />
          {{ latest.code }}
        </span>
        <NTag size="tiny" :bordered="false" type="error" class="mono">
          HTTP {{ latest.http_status }}
        </NTag>
        <div class="net-alert-body">
          <div class="net-alert-title">
            <NIcon :size="14" :component="WarningOutline" style="margin-right: 4px; vertical-align: -2px" />
            <span>{{ latest.title }}</span>
            <span v-if="latest.endpoint" class="net-endpoint mono">{{ latest.endpoint }}</span>
          </div>
          <div class="net-alert-msg mono">{{ latest.message }}</div>
          <div v-if="latest.hint" class="net-alert-hint">建议：{{ latest.hint }}</div>
        </div>
      </div>

      <button
        v-if="errors.length > 1"
        type="button"
        class="net-history-btn"
        @click="expanded = !expanded"
      >
        <span>共 {{ errors.length }} 条</span>
        <NIcon :size="13" :component="expanded ? ChevronUpOutline : ChevronDownOutline" />
      </button>
    </div>

    <div v-if="expanded && errors.length > 1" class="net-history-list">
      <div
        v-for="(item, idx) in [...errors].reverse()"
        :key="`${item.at}-${item.code}-${idx}`"
        class="net-history-row"
      >
        <span class="net-mini-code mono">{{ item.code }}</span>
        <span class="net-mini-http mono">{{ item.http_status }}</span>
        <span class="net-mini-time mono">{{ formatTime(item.at) }}</span>
        <span class="net-mini-msg mono">{{ item.endpoint }} — {{ item.message }}</span>
      </div>
    </div>
  </div>
</template>

<style scoped>
.net-alert {
  flex-shrink: 0;
  padding: 9px 14px;
  border-bottom: 2px solid color-mix(in srgb, var(--sh-bad) 55%, transparent);
  background: linear-gradient(90deg, color-mix(in srgb, var(--sh-bad) 18%, transparent) 0%, color-mix(in srgb, var(--sh-bad) 8%, transparent) 100%);
  box-shadow: inset 3px 0 0 var(--sh-bad);
}

.net-alert--critical {
  border-bottom-color: var(--sh-bad);
  background: linear-gradient(90deg, color-mix(in srgb, var(--sh-bad) 24%, transparent) 0%, rgba(234, 88, 12, 0.12) 100%);
  box-shadow: inset 4px 0 0 var(--sh-bad);
}

.net-alert-main {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
}

.net-alert-left {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  min-width: 0;
  flex: 1;
}

.net-code-badge {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 3px 10px;
  border-radius: 6px;
  background: var(--sh-bad);
  color: #fff;
  font-size: 13px;
  font-weight: 800;
  letter-spacing: 0.04em;
  box-shadow: 0 0 0 2px color-mix(in srgb, var(--sh-bad) 30%, transparent), 0 2px 8px color-mix(in srgb, var(--sh-bad) 40%, transparent);
  flex-shrink: 0;
}

.net-code-dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: #fef08a;
  box-shadow: 0 0 6px #fef08a;
  animation: pulse-dot 1.4s ease-in-out infinite;
}

@keyframes pulse-dot {
  0%, 100% { opacity: 1; transform: scale(1); }
  50% { opacity: 0.45; transform: scale(0.8); }
}

.net-alert-body {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  flex: 1;
}

.net-alert-title {
  font-size: 12.5px;
  font-weight: 700;
  color: var(--sh-bad);
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.net-endpoint {
  font-size: 11px;
  font-weight: 500;
  color: var(--sh-text-muted);
  opacity: 0.85;
}

.net-alert-msg {
  font-size: 11.5px;
  color: var(--sh-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.net-alert-hint {
  font-size: 11.5px;
  color: var(--sh-warn);
  font-weight: 500;
}

.net-history-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  border: 1px solid color-mix(in srgb, var(--sh-bad) 45%, transparent);
  background: color-mix(in srgb, var(--sh-bad) 14%, transparent);
  color: var(--sh-bad);
  border-radius: 6px;
  padding: 3px 8px;
  font-size: 11px;
  font-weight: 600;
  cursor: pointer;
  flex-shrink: 0;
}

.net-history-btn:hover {
  background: color-mix(in srgb, var(--sh-bad) 24%, transparent);
}

.net-history-list {
  margin-top: 8px;
  padding-top: 7px;
  border-top: 1px dashed color-mix(in srgb, var(--sh-bad) 35%, transparent);
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: 120px;
  overflow-y: auto;
}

.net-history-row {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 11px;
}

.net-mini-code {
  padding: 1px 6px;
  border-radius: 4px;
  background: color-mix(in srgb, var(--sh-bad) 85%, transparent);
  color: #fff;
  font-weight: 700;
  flex-shrink: 0;
}

.net-mini-http {
  color: var(--sh-bad);
  font-weight: 600;
  flex-shrink: 0;
}

.net-mini-time {
  color: var(--sh-text-muted);
  flex-shrink: 0;
}

.net-mini-msg {
  color: var(--sh-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>
