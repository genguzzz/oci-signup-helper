<script setup lang="ts">
import { computed, h, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import {
  NButton,
  NDrawer,
  NDrawerContent,
  NDropdown,
  NEmpty,
  NForm,
  NFormItem,
  NIcon,
  NInput,
  NSpace,
  NTag,
  useDialog,
  useMessage,
  type DropdownOption,
} from 'naive-ui'
import {
  AddOutline,
  CopyOutline,
  CreateOutline,
  EllipsisHorizontalOutline,
  FlashOutline,
  PlayOutline,
  SearchOutline,
  TrashOutline,
} from '@vicons/ionicons5'
import { presetsApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { PresetItem, TaskOptions, TaskProfile } from '@/types/api'
import { defaultOptions, defaultProfile } from '@/utils/format'
import TwoFormFields from '@/components/TwoFormFields.vue'

const router = useRouter()
const message = useMessage()
const dialog = useDialog()
const { state, selectedTaskId, isAtSessionLimit, focusBrowserSession, applyStatePatch, proxyDisplayName } =
  useAppState()

const search = ref('')
const drawerOpen = ref(false)
const editingPreset = ref<PresetItem | null>(null)
const saving = ref(false)

const form = reactive<{
  name: string
  description: string
  card_id: string
  proxy_url: string
  browser_kernel: string
  address_id: string
  email_id: string
  phone_id: string
  profile: TaskProfile
  options: TaskOptions
}>({
  name: '',
  description: '',
  card_id: '',
  proxy_url: '',
  browser_kernel: '',
  address_id: '',
  email_id: '',
  phone_id: '',
  profile: defaultProfile(),
  options: defaultOptions(),
})

const filteredPresets = computed(() => {
  const q = search.value.trim().toLowerCase()
  if (!q) return state.presets
  return state.presets.filter((p) =>
    [p.name, p.description, p.profile.email, p.profile.account_name, p.profile.home_region]
      .filter(Boolean)
      .join(' ')
      .toLowerCase()
      .includes(q),
  )
})

function cardSummary(cardId: string): string {
  if (!cardId) return '未绑卡'
  const c = state.cards.find((x) => x.id === cardId)
  return c ? `${c.brand_label || c.brand} ${c.masked}` : cardId
}

function renderIcon(comp: typeof CreateOutline) {
  return () => h(NIcon, null, { default: () => h(comp) })
}

function presetMenuOptions(): DropdownOption[] {
  return [
    { key: 'edit', label: '编辑', icon: renderIcon(CreateOutline) },
    { key: 'clone', label: '复制', icon: renderIcon(CopyOutline) },
    { type: 'divider', key: 'd1' },
    { key: 'delete', label: '删除', icon: renderIcon(TrashOutline) },
  ]
}

function openCreate() {
  editingPreset.value = null
  form.name = ''
  form.description = ''
  form.card_id = state.cards[0]?.id || ''
  form.proxy_url = state.features.default_proxy || ''
  form.browser_kernel = ''
  form.address_id = ''
  form.email_id = ''
  form.phone_id = ''
  Object.assign(form.profile, defaultProfile(state.catalog))
  Object.assign(form.options, defaultOptions())
  drawerOpen.value = true
}

function openEdit(preset: PresetItem) {
  editingPreset.value = preset
  form.name = preset.name
  form.description = preset.description || ''
  form.card_id = preset.card_id || ''
  form.proxy_url = preset.proxy_url ?? ''
  form.browser_kernel = preset.browser_kernel || ''
  form.address_id = preset.address_id || ''
  form.email_id = preset.email_id || ''
  form.phone_id = preset.phone_id || ''
  Object.assign(form.profile, defaultProfile(state.catalog), preset.profile || {})
  Object.assign(form.options, defaultOptions(), preset.options || {})
  drawerOpen.value = true
}

async function handleSave() {
  saving.value = true
  try {
    const payload = {
      name: form.name.trim(),
      description: form.description.trim(),
      profile: { ...form.profile },
      card_id: form.card_id,
      address_id: form.address_id || undefined,
      email_id: form.email_id || undefined,
      phone_id: form.phone_id || undefined,
      proxy_url: form.proxy_url,
      browser_kernel: form.browser_kernel,
      options: { ...form.options },
    }
    const res = editingPreset.value
      ? await presetsApi.update(editingPreset.value.id, payload)
      : await presetsApi.create(payload)
    if (res.state) applyStatePatch(res.state)
    message.success(editingPreset.value ? '预设已更新' : '预设已创建')
    drawerOpen.value = false
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存预设失败')
  } finally {
    saving.value = false
  }
}

async function handleCreateTask(preset: PresetItem, autoStart: boolean) {
  try {
    const res = await presetsApi.createTask(preset.id, { auto_start: autoStart })
    if (res.state) applyStatePatch(res.state)
    message.success(autoStart ? `已启动：${res.task.name}` : `已创建任务：${res.task.name}`)
    if (autoStart) {
      selectedTaskId.value = res.task.id
      await focusBrowserSession(res.task.id)
      router.push('/live')
    }
  } catch (err) {
    message.error(err instanceof Error ? err.message : '创建任务失败')
  }
}

async function handleClone(preset: PresetItem) {
  try {
    const res = await presetsApi.clone(preset.id)
    if (res.state) applyStatePatch(res.state)
    message.success(`已复制：${res.preset.name}`)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '复制失败')
  }
}

function confirmDelete(preset: PresetItem) {
  dialog.warning({
    title: '删除预设',
    content: `确认删除预设「${preset.name}」？`,
    positiveText: '删除',
    negativeText: '取消',
    onPositiveClick: async () => {
      try {
        const res = await presetsApi.remove(preset.id)
        if (res.state) applyStatePatch(res.state)
        message.success('预设已删除')
      } catch (err) {
        message.error(err instanceof Error ? err.message : '删除失败')
      }
    },
  })
}

function handleMenuAction(key: string, preset: PresetItem) {
  if (key === 'edit') openEdit(preset)
  else if (key === 'clone') handleClone(preset)
  else if (key === 'delete') confirmDelete(preset)
}
</script>

<template>
  <div class="page-container">
    <div class="page-toolbar">
      <h2 class="section-title">
        全部预设 <small>{{ state.presets.length }} 个</small>
      </h2>

      <div class="page-toolbar__group">
        <NInput
          v-model:value="search"
          size="small"
          clearable
          placeholder="搜索预设 / 邮箱 / 区域..."
          class="toolbar-search"
        >
          <template #prefix>
            <NIcon :component="SearchOutline" />
          </template>
        </NInput>
        <NButton type="primary" size="small" @click="openCreate">
          <template #icon>
            <NIcon :component="AddOutline" />
          </template>
          新建预设
        </NButton>
      </div>
    </div>

    <div v-if="filteredPresets.length === 0" class="sh-panel empty-box">
      <NEmpty description="暂无预设">
        <template #extra>
          <NButton type="primary" size="small" @click="openCreate">新建预设</NButton>
        </template>
      </NEmpty>
    </div>

    <div v-else class="card-grid-3">
      <div v-for="preset in filteredPresets" :key="preset.id" class="preset-card sh-panel">
        <div class="preset-head">
          <div class="preset-title-col">
            <span class="preset-name">{{ preset.name }}</span>
            <span v-if="preset.description" class="preset-desc">{{ preset.description }}</span>
          </div>
          <NTag size="tiny" :bordered="false" type="info">
            {{ preset.profile.account_type === 'Corporate' ? '企业' : '个人' }}
          </NTag>
        </div>

        <div class="preset-meta">
          <div class="meta-line">
            <span class="meta-k">身份</span>
            <span class="meta-v">
              {{ preset.profile.first_name }} {{ preset.profile.last_name }} ·
              <span class="mono">{{ preset.profile.email || '—' }}</span>
            </span>
          </div>
          <div class="meta-line">
            <span class="meta-k">账号</span>
            <span class="meta-v">
              <span class="mono">{{ preset.profile.account_name || '—' }}</span> ·
              {{ preset.profile.home_region }}
            </span>
          </div>
          <div class="meta-line">
            <span class="meta-k">支付</span>
            <span class="meta-v">{{ cardSummary(preset.card_id) }}</span>
          </div>
          <div class="meta-line">
            <span class="meta-k">代理</span>
            <span class="meta-v">{{ proxyDisplayName(preset.proxy_url) }}</span>
          </div>
          <div v-if="preset.browser_kernel" class="meta-line">
            <span class="meta-k">内核</span>
            <span class="meta-v mono">{{ preset.browser_kernel }}</span>
          </div>
        </div>

        <div class="preset-foot">
          <NSpace :size="6">
            <NButton
              size="tiny"
              type="primary"
              :disabled="isAtSessionLimit"
              @click="handleCreateTask(preset, true)"
            >
              <template #icon>
                <NIcon :component="PlayOutline" />
              </template>
              运行
            </NButton>
            <NButton size="tiny" secondary @click="handleCreateTask(preset, false)">
              <template #icon>
                <NIcon :component="FlashOutline" />
              </template>
              建任务
            </NButton>
          </NSpace>

          <NDropdown
            trigger="click"
            placement="bottom-end"
            :options="presetMenuOptions()"
            @select="(k) => handleMenuAction(String(k), preset)"
          >
            <NButton size="tiny" quaternary circle>
              <template #icon>
                <NIcon :component="EllipsisHorizontalOutline" />
              </template>
            </NButton>
          </NDropdown>
        </div>
      </div>
    </div>

    <NDrawer
      v-model:show="drawerOpen"
      width="min(680px, 94vw)"
      placement="right"
    >
      <NDrawerContent :title="editingPreset ? `编辑预设 · ${editingPreset.name}` : '新建预设'" closable>
        <NForm label-placement="top" size="small">
          <div class="form-grid-2">
            <NFormItem label="预设名称">
              <NInput v-model:value="form.name" placeholder="留空自动命名" />
            </NFormItem>
            <NFormItem label="备注">
              <NInput v-model:value="form.description" placeholder="可选说明" />
            </NFormItem>
          </div>

          <TwoFormFields
            :profile="form.profile"
            :options="form.options"
            :card-id="form.card_id"
            :proxy-url="form.proxy_url"
            :browser-kernel="form.browser_kernel"
            :address-id="form.address_id"
            :email-id="form.email_id"
            :phone-id="form.phone_id"
            @update:card-id="(v) => (form.card_id = v)"
            @update:proxy-url="(v) => (form.proxy_url = v)"
            @update:browser-kernel="(v) => (form.browser_kernel = v)"
            @update:address-id="(v) => (form.address_id = v)"
            @update:email-id="(v) => (form.email_id = v)"
            @update:phone-id="(v) => (form.phone_id = v)"
          />
        </NForm>

        <template #footer>
          <NSpace justify="end">
            <NButton @click="drawerOpen = false">取消</NButton>
            <NButton type="primary" :loading="saving" @click="handleSave">
              {{ editingPreset ? '保存修改' : '创建预设' }}
            </NButton>
          </NSpace>
        </template>
      </NDrawerContent>
    </NDrawer>
  </div>
</template>

<style scoped>
.preset-card {
  padding: var(--sh-space-4) 18px;
  display: flex;
  flex-direction: column;
  gap: var(--sh-space-3);
  transition: border-color var(--sh-dur) var(--sh-ease), box-shadow var(--sh-dur) var(--sh-ease),
    transform var(--sh-dur) var(--sh-ease);
}

.preset-card:hover {
  border-color: var(--sh-border-strong);
  box-shadow: var(--sh-shadow-2);
  transform: translateY(-1px);
}

.preset-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
}

.preset-title-col {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.preset-name {
  font-size: 14.5px;
  font-weight: 650;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.preset-desc {
  font-size: 12px;
  color: var(--sh-text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.preset-meta {
  display: flex;
  flex-direction: column;
  gap: 5px;
  font-size: 12.5px;
}

.meta-line {
  display: flex;
  align-items: baseline;
  gap: 8px;
  min-width: 0;
}

.meta-k {
  color: var(--sh-text-muted);
  font-size: 11.5px;
  width: 30px;
  flex-shrink: 0;
}

.meta-v {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.preset-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding-top: 10px;
  border-top: 1px solid var(--sh-border);
}
</style>
