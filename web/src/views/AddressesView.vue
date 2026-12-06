<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import {
  NAutoComplete,
  NButton,
  NEmpty,
  NForm,
  NFormItem,
  NIcon,
  NInput,
  NModal,
  NPopconfirm,
  NSelect,
  NSpace,
  NTag,
  useMessage,
  type SelectOption,
} from 'naive-ui'
import {
  AddOutline,
  CreateOutline,
  LocationOutline,
  SearchOutline,
  TrashOutline,
} from '@vicons/ionicons5'
import { addressesApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { AddressItem } from '@/types/api'

defineProps<{ embedded?: boolean }>()

const message = useMessage()
const { state, applyStatePatch } = useAppState()

const search = ref('')
const modalOpen = ref(false)
const editing = ref<AddressItem | null>(null)
const saving = ref(false)

const form = reactive({
  label: '',
  country: 'United States',
  address_line1: '',
  address_line2: '',
  city: '',
  state_province: '',
  postal_code: '',
  county: '',
  locale: 'en-US',
  timezone_id: 'America/Los_Angeles',
  notes: '',
})

const countryOptions = computed<SelectOption[]>(() =>
  state.catalog.countries.map((c) => ({
    label: c.label ? `${c.label} (${c.name})` : c.name,
    value: c.name,
  })),
)

const stateSuggestions = computed(() => {
  const q = form.state_province.trim().toLowerCase()
  const list = state.catalog.us_states || []
  return list
    .filter((s) => !q || s.toLowerCase().includes(q))
    .slice(0, 18)
    .map((s) => ({ label: s, value: s }))
})

const filteredAddresses = computed(() => {
  const q = search.value.trim().toLowerCase()
  if (!q) return state.addresses
  return state.addresses.filter((a) =>
    [a.label, a.country, a.address_line1, a.city, a.state_province, a.postal_code, a.notes]
      .filter(Boolean)
      .join(' ')
      .toLowerCase()
      .includes(q),
  )
})

function onCountryChange(val: string) {
  form.country = val
  const found = state.catalog.countries.find((c) => c.name === val)
  if (found) {
    form.locale = found.locale
    form.timezone_id = found.timezone
  }
}

function openCreate() {
  editing.value = null
  const c0 = state.catalog.countries[0]
  form.label = ''
  form.country = c0?.name || 'United States'
  form.address_line1 = ''
  form.address_line2 = ''
  form.city = ''
  form.state_province = ''
  form.postal_code = ''
  form.county = ''
  form.locale = c0?.locale || 'en-US'
  form.timezone_id = c0?.timezone || 'America/Los_Angeles'
  form.notes = ''
  modalOpen.value = true
}

function openEdit(addr: AddressItem) {
  editing.value = addr
  form.label = addr.label || ''
  form.country = addr.country || 'United States'
  form.address_line1 = addr.address_line1
  form.address_line2 = addr.address_line2 || ''
  form.city = addr.city
  form.state_province = addr.state_province || ''
  form.postal_code = addr.postal_code
  form.county = addr.county || ''
  form.locale = addr.locale || ''
  form.timezone_id = addr.timezone_id || ''
  form.notes = addr.notes || ''
  modalOpen.value = true
}

async function handleSave() {
  if (!form.address_line1.trim() || !form.city.trim() || !form.postal_code.trim()) {
    message.warning('街道、城市与邮编为必填')
    return
  }
  saving.value = true
  try {
    const payload = {
      label: form.label.trim() || undefined,
      country: form.country,
      address_line1: form.address_line1.trim(),
      address_line2: form.address_line2.trim(),
      city: form.city.trim(),
      state_province: form.state_province.trim(),
      postal_code: form.postal_code.trim(),
      county: form.county.trim(),
      locale: form.locale.trim(),
      timezone_id: form.timezone_id.trim(),
      notes: form.notes.trim(),
    }
    const res = editing.value
      ? await addressesApi.update(editing.value.id, payload)
      : await addressesApi.create(payload)
    if (res.state) applyStatePatch(res.state)
    message.success(editing.value ? '地址已更新' : '地址已添加')
    modalOpen.value = false
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存失败')
  } finally {
    saving.value = false
  }
}

async function handleDelete(addr: AddressItem) {
  try {
    const res = await addressesApi.remove(addr.id)
    if (res.state) applyStatePatch(res.state)
    message.success('地址已删除')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '删除失败')
  }
}
</script>

<template>
  <div :class="{ 'page-container': !embedded }">
    <div class="sub-toolbar">
      <NInput
        v-model:value="search"
        size="small"
        clearable
        placeholder="搜索标签 / 城市 / 邮编..."
        style="width: 230px"
      >
        <template #prefix>
          <NIcon :component="SearchOutline" />
        </template>
      </NInput>

      <NButton size="small" type="primary" @click="openCreate">
        <template #icon>
          <NIcon :component="AddOutline" />
        </template>
        新增地址
      </NButton>
    </div>

    <NEmpty
      v-if="filteredAddresses.length === 0"
      description="暂无账单地址"
      style="padding: 48px 0"
    />

    <div v-else class="card-grid-3">
      <div v-for="addr in filteredAddresses" :key="addr.id" class="vault-card">
        <div class="vault-card-head">
          <div class="vault-card-title">
            <NIcon :size="15" :component="LocationOutline" />
            <span style="font-weight: 600; font-size: 13.5px">{{ addr.label }}</span>
          </div>
          <NTag size="tiny" type="info" :bordered="false">{{ addr.country }}</NTag>
        </div>

        <div class="addr-lines">
          <div>{{ addr.address_line1 }}<span v-if="addr.address_line2">, {{ addr.address_line2 }}</span></div>
          <div class="addr-muted">
            {{ addr.city }}<span v-if="addr.state_province">, {{ addr.state_province }}</span>
            <span class="mono" style="margin-left: 6px">{{ addr.postal_code }}</span>
          </div>
          <div v-if="addr.locale || addr.timezone_id" class="addr-tags">
            <NTag v-if="addr.locale" size="tiny" :bordered="false" class="mono">{{ addr.locale }}</NTag>
            <NTag v-if="addr.timezone_id" size="tiny" :bordered="false" class="mono">
              {{ addr.timezone_id }}
            </NTag>
          </div>
        </div>

        <div class="vault-card-foot">
          <NButton size="tiny" quaternary @click="openEdit(addr)">
            <template #icon>
              <NIcon :component="CreateOutline" />
            </template>
            编辑
          </NButton>
          <NPopconfirm @positive-click="handleDelete(addr)">
            <template #trigger>
              <NButton size="tiny" quaternary type="error">
                <template #icon>
                  <NIcon :component="TrashOutline" />
                </template>
                删除
              </NButton>
            </template>
            确认删除地址「{{ addr.label }}」？
          </NPopconfirm>
        </div>
      </div>
    </div>

    <NModal
      v-model:show="modalOpen"
      preset="card"
      :title="editing ? '编辑地址' : '新增地址'"
      style="width: min(540px, 94vw)"
    >
      <NForm label-placement="top" size="small">
        <div class="form-grid-2">
          <NFormItem label="标签">
            <NInput v-model:value="form.label" placeholder="留空自动生成" />
          </NFormItem>
          <NFormItem label="国家">
            <NSelect
              :value="form.country"
              :options="countryOptions"
              filterable
              @update:value="onCountryChange"
            />
          </NFormItem>
          <NFormItem label="街道" class="form-span-2">
            <NInput v-model:value="form.address_line1" placeholder="Street address" />
          </NFormItem>
          <NFormItem label="街道 2" class="form-span-2">
            <NInput v-model:value="form.address_line2" placeholder="Apt / Suite（可选）" />
          </NFormItem>
          <NFormItem label="城市">
            <NInput v-model:value="form.city" placeholder="City" />
          </NFormItem>
          <NFormItem label="州/省">
            <NAutoComplete
              v-model:value="form.state_province"
              :options="stateSuggestions"
              placeholder="如 California"
              clearable
            />
          </NFormItem>
          <NFormItem label="邮编">
            <NInput v-model:value="form.postal_code" placeholder="ZIP / Postal code" />
          </NFormItem>
          <NFormItem label="区/县">
            <NInput v-model:value="form.county" placeholder="可选" />
          </NFormItem>
          <NFormItem label="Locale">
            <NInput v-model:value="form.locale" class="mono" placeholder="en-US" />
          </NFormItem>
          <NFormItem label="时区">
            <NInput v-model:value="form.timezone_id" class="mono" placeholder="America/Los_Angeles" />
          </NFormItem>
          <NFormItem label="备注" class="form-span-2">
            <NInput v-model:value="form.notes" placeholder="可选" />
          </NFormItem>
        </div>
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="modalOpen = false">取消</NButton>
          <NButton type="primary" :loading="saving" @click="handleSave">保存</NButton>
        </NSpace>
      </template>
    </NModal>
  </div>
</template>

<style scoped>
.sub-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
  margin-bottom: 14px;
}

.vault-card {
  border: 1px solid var(--sh-border);
  border-radius: 9px;
  padding: 12px 14px;
  background: var(--sh-surface-subtle);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.vault-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.vault-card-title {
  display: flex;
  align-items: center;
  gap: 6px;
}

.addr-lines {
  font-size: 12.5px;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.addr-muted {
  color: var(--sh-text-muted);
}

.addr-tags {
  display: flex;
  gap: 5px;
  margin-top: 3px;
}

.vault-card-foot {
  display: flex;
  justify-content: flex-end;
  gap: 4px;
  padding-top: 6px;
  border-top: 1px solid var(--sh-border);
}
</style>
