<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import {
  NAlert,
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
  NText,
  useMessage,
  type SelectOption,
} from 'naive-ui'
import {
  AddOutline,
  CardOutline,
  CloudUploadOutline,
  CreateOutline,
  LockClosedOutline,
  SearchOutline,
  TrashOutline,
} from '@vicons/ionicons5'
import { cardsApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { CardImportResult, CardItem } from '@/types/api'

defineProps<{ embedded?: boolean }>()

const message = useMessage()
const { state } = useAppState()

const search = ref('')
const modalOpen = ref(false)
const editingCard = ref<CardItem | null>(null)
const saving = ref(false)

const importOpen = ref(false)
const importText = ref('')
const importing = ref(false)
const importResult = ref<CardImportResult | null>(null)

const form = reactive({
  label: '',
  cardholder_name: '',
  brand: 'auto',
  number: '',
  cvv: '',
  expiry: '',
  notes: '',
})

const brandOptions = computed<SelectOption[]>(() => [
  { label: '自动识别', value: 'auto' },
  ...(state.catalog.card_brands?.length
    ? state.catalog.card_brands.map((b) => ({ label: b.label, value: b.id }))
    : [
        { label: 'Visa', value: 'visa' },
        { label: 'Mastercard', value: 'mastercard' },
        { label: 'American Express', value: 'amex' },
        { label: 'Discover', value: 'discover' },
      ]),
])

const filteredCards = computed(() => {
  const q = search.value.trim().toLowerCase()
  if (!q) return state.cards
  return state.cards.filter((c) =>
    [c.label, c.cardholder_name, c.brand_label, c.brand, c.last4, c.notes]
      .filter(Boolean)
      .join(' ')
      .toLowerCase()
      .includes(q),
  )
})

function brandTagType(brand: string): 'info' | 'warning' | 'success' | 'default' {
  const b = (brand || '').toLowerCase()
  if (b === 'visa') return 'info'
  if (b === 'mastercard') return 'warning'
  if (b === 'amex') return 'success'
  return 'default'
}

function openCreate() {
  editingCard.value = null
  form.label = ''
  form.cardholder_name = ''
  form.brand = 'auto'
  form.number = ''
  form.cvv = ''
  form.expiry = ''
  form.notes = ''
  modalOpen.value = true
}

function openEdit(card: CardItem) {
  editingCard.value = card
  form.label = card.label || ''
  form.cardholder_name = card.cardholder_name
  form.brand = card.brand || 'auto'
  form.number = ''
  form.cvv = ''
  form.expiry = `${card.exp_month}/${card.exp_year}`
  form.notes = card.notes || ''
  modalOpen.value = true
}

async function handleSave() {
  if (!form.cardholder_name.trim()) {
    message.warning('请填写持卡人姓名')
    return
  }
  if (!editingCard.value && (!form.number.trim() || !form.cvv.trim())) {
    message.warning('新增卡片需填写卡号和安全码')
    return
  }
  if (!form.expiry.trim()) {
    message.warning('请填写有效期 (MM/YYYY)')
    return
  }
  saving.value = true
  try {
    const payload = {
      label: form.label.trim() || undefined,
      cardholder_name: form.cardholder_name.trim(),
      brand: form.brand,
      number: form.number.trim() || undefined,
      cvv: form.cvv.trim() || undefined,
      expiry: form.expiry.trim(),
      notes: form.notes.trim(),
    }
    const res = editingCard.value
      ? await cardsApi.update(editingCard.value.id, payload)
      : await cardsApi.create(payload)
    state.cards = res.cards
    message.success(editingCard.value ? '卡片已更新' : '卡片已入库')
    modalOpen.value = false
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存失败')
  } finally {
    saving.value = false
  }
}

async function handleDelete(card: CardItem) {
  try {
    const res = await cardsApi.remove(card.id)
    state.cards = res.cards
    message.success('卡片已删除')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '删除失败')
  }
}

function openImport() {
  importText.value = ''
  importResult.value = null
  importOpen.value = true
}

async function handleBulkImport() {
  if (!importText.value.trim()) {
    message.warning('请输入要导入的卡片文本')
    return
  }
  importing.value = true
  try {
    const res = await cardsApi.importBulk(importText.value)
    state.cards = res.cards
    importResult.value = res
    if (res.imported_count > 0) {
      message.success(`成功导入 ${res.imported_count} 张`)
      importText.value = ''
    } else {
      message.warning('未导入新卡片')
    }
  } catch (err) {
    message.error(err instanceof Error ? err.message : '批量导入失败')
  } finally {
    importing.value = false
  }
}
</script>

<template>
  <div :class="{ 'page-container': !embedded }">
    <div class="sub-toolbar">
      <NSpace align="center" :size="8">
        <NInput
          v-model:value="search"
          size="small"
          clearable
          placeholder="搜索持卡人 / 末四位 / 备注..."
          style="width: 230px"
        >
          <template #prefix>
            <NIcon :component="SearchOutline" />
          </template>
        </NInput>
        <NTag size="small" type="success" :bordered="false" round>
          <template #icon>
            <NIcon :component="LockClosedOutline" />
          </template>
          加密存储 · 仅显示末四位
        </NTag>
      </NSpace>

      <NSpace :size="8">
        <NButton size="small" secondary @click="openImport">
          <template #icon>
            <NIcon :component="CloudUploadOutline" />
          </template>
          批量导入
        </NButton>
        <NButton size="small" type="primary" @click="openCreate">
          <template #icon>
            <NIcon :component="AddOutline" />
          </template>
          新增卡片
        </NButton>
      </NSpace>
    </div>

    <NEmpty
      v-if="filteredCards.length === 0"
      description="暂无支付卡"
      style="padding: 48px 0"
    />

    <div v-else class="card-grid-3">
      <div v-for="card in filteredCards" :key="card.id" class="vault-card">
        <div class="vault-card-head">
          <div class="vault-card-title">
            <NIcon :size="16" :component="CardOutline" />
            <span class="mono" style="font-weight: 700; font-size: 14px">
              {{ card.masked || `•••• ${card.last4}` }}
            </span>
          </div>
          <NSpace :size="5">
            <NTag :type="brandTagType(card.brand)" size="tiny" :bordered="false">
              {{ card.brand_label || card.brand }}
            </NTag>
            <NTag v-if="!card.luhn_valid" type="warning" size="tiny" :bordered="false">
              Luhn
            </NTag>
          </NSpace>
        </div>

        <div class="vault-card-body">
          <div class="vault-meta-row">
            <span>{{ card.cardholder_name }}</span>
            <span class="mono">{{ card.exp_month }}/{{ card.exp_year }}</span>
          </div>
          <div class="vault-meta-sub">
            <span v-if="card.label">{{ card.label }} · </span>
            <span>使用 {{ card.used_count }} 次</span>
            <span v-if="card.notes"> · {{ card.notes }}</span>
          </div>
        </div>

        <div class="vault-card-foot">
          <NButton size="tiny" quaternary @click="openEdit(card)">
            <template #icon>
              <NIcon :component="CreateOutline" />
            </template>
            编辑
          </NButton>
          <NPopconfirm @positive-click="handleDelete(card)">
            <template #trigger>
              <NButton size="tiny" quaternary type="error">
                <template #icon>
                  <NIcon :component="TrashOutline" />
                </template>
                删除
              </NButton>
            </template>
            确认删除卡片 {{ card.masked }}？
          </NPopconfirm>
        </div>
      </div>
    </div>

    <!-- Add / Edit Modal -->
    <NModal
      v-model:show="modalOpen"
      preset="card"
      :title="editingCard ? `编辑卡片 · ${editingCard.masked}` : '新增支付卡'"
      style="width: min(500px, 94vw)"
    >
      <NForm label-placement="top" size="small">
        <div class="form-grid-2">
          <NFormItem label="持卡人">
            <NInput v-model:value="form.cardholder_name" placeholder="First Last" />
          </NFormItem>
          <NFormItem label="卡组织">
            <NSelect v-model:value="form.brand" :options="brandOptions" />
          </NFormItem>
          <NFormItem :label="editingCard ? '卡号（留空不改）' : '卡号'" class="form-span-2">
            <NInput
              v-model:value="form.number"
              type="password"
              show-password-on="click"
              class="mono"
              placeholder="13-19 位卡号"
            />
          </NFormItem>
          <NFormItem label="有效期">
            <NInput v-model:value="form.expiry" class="mono" placeholder="MM/YYYY" />
          </NFormItem>
          <NFormItem :label="editingCard ? 'CVV（留空不改）' : 'CVV'">
            <NInput
              v-model:value="form.cvv"
              type="password"
              show-password-on="click"
              class="mono"
              placeholder="3-4 位"
            />
          </NFormItem>
          <NFormItem label="标签">
            <NInput v-model:value="form.label" placeholder="可选" />
          </NFormItem>
          <NFormItem label="备注">
            <NInput v-model:value="form.notes" placeholder="可选" />
          </NFormItem>
        </div>
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="modalOpen = false">取消</NButton>
          <NButton type="primary" :loading="saving" @click="handleSave">
            {{ editingCard ? '保存' : '加密入库' }}
          </NButton>
        </NSpace>
      </template>
    </NModal>

    <!-- Bulk Import Modal -->
    <NModal
      v-model:show="importOpen"
      preset="card"
      title="批量导入支付卡"
      style="width: min(560px, 94vw)"
    >
      <NSpace vertical :size="10">
        <NText depth="3" style="font-size: 12.5px">
          单行逗号分隔（<code>姓名, 卡号, CVV, MM/YYYY</code>）或 4 行一组文本块，自动去重。
        </NText>
        <NInput
          v-model:value="importText"
          type="textarea"
          :rows="7"
          class="mono"
          placeholder="Alice Smith, 4111111111111111, 123, 08/2029"
        />
        <NAlert
          v-if="importResult"
          :type="importResult.error_count > 0 ? 'warning' : 'success'"
          :show-icon="true"
        >
          导入 {{ importResult.imported_count }} · 跳过 {{ importResult.skipped_count }} · 失败
          {{ importResult.error_count }}
          <div v-if="importResult.errors?.length" style="margin-top: 4px; font-size: 11.5px">
            <div v-for="(err, i) in importResult.errors" :key="i" class="mono">{{ err }}</div>
          </div>
        </NAlert>
      </NSpace>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="importOpen = false">关闭</NButton>
          <NButton type="primary" :loading="importing" @click="handleBulkImport">导入</NButton>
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
  gap: 7px;
}

.vault-card-body {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.vault-meta-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 13px;
  font-weight: 500;
}

.vault-meta-sub {
  font-size: 12px;
  color: var(--sh-text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.vault-card-foot {
  display: flex;
  justify-content: flex-end;
  gap: 4px;
  padding-top: 6px;
  border-top: 1px solid var(--sh-border);
}
</style>
