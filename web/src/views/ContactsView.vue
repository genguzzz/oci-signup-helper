<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import {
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
  NTooltip,
  useMessage,
} from 'naive-ui'
import {
  AddOutline,
  CallOutline,
  CreateOutline,
  MailOutline,
  RefreshOutline,
  SearchOutline,
  TrashOutline,
} from '@vicons/ionicons5'
import { emailsApi, phonesApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { ContactStatus, EmailItem, EmailProvider, PhoneItem } from '@/types/api'
import { cleanPhoneDigits, formatDateTime } from '@/utils/format'

defineProps<{ embedded?: boolean }>()

const message = useMessage()
const { state, applyStatePatch } = useAppState()

const search = ref('')

// Email modal
const emailModalOpen = ref(false)
const editingEmail = ref<EmailItem | null>(null)
const savingEmail = ref(false)
const checkingEmailId = ref('')
const emailForm = reactive<{
  label: string
  address: string
  provider: EmailProvider
  status: ContactStatus
  notes: string
}>({
  label: '',
  address: '',
  provider: 'mailhub',
  status: 'active',
  notes: '',
})

// Phone modal
const phoneModalOpen = ref(false)
const editingPhone = ref<PhoneItem | null>(null)
const savingPhone = ref(false)
const phoneForm = reactive<{
  label: string
  country_code: string
  number: string
  status: ContactStatus
  notes: string
}>({
  label: '',
  country_code: '1',
  number: '',
  status: 'active',
  notes: '',
})

const statusOptions = [
  { label: '可用', value: 'active' },
  { label: '已用', value: 'used' },
  { label: '弃用', value: 'retired' },
]

const providerOptions = [
  { label: 'mailhub', value: 'mailhub' },
  { label: 'Gmail', value: 'gmail' },
  { label: 'NodeSeek', value: 'nodeseek' },
  { label: '自定义', value: 'custom' },
]

const filteredEmails = computed(() => {
  const q = search.value.trim().toLowerCase()
  if (!q) return state.emails
  return state.emails.filter((e) =>
    [e.label, e.address, e.provider, e.notes].filter(Boolean).join(' ').toLowerCase().includes(q),
  )
})

const filteredPhones = computed(() => {
  const q = search.value.trim().toLowerCase()
  if (!q) return state.phones
  return state.phones.filter((p) =>
    [p.label, p.number, p.country_code, p.notes].filter(Boolean).join(' ').toLowerCase().includes(q),
  )
})

function statusTagType(st: string): 'success' | 'warning' | 'default' {
  if (st === 'active') return 'success'
  if (st === 'used') return 'warning'
  return 'default'
}

function statusLabel(st: string): string {
  if (st === 'active') return '可用'
  if (st === 'used') return '已用'
  return '弃用'
}

function openCreateEmail() {
  editingEmail.value = null
  emailForm.label = ''
  emailForm.address = ''
  emailForm.provider = 'mailhub'
  emailForm.status = 'active'
  emailForm.notes = ''
  emailModalOpen.value = true
}

function openEditEmail(item: EmailItem) {
  editingEmail.value = item
  emailForm.label = item.label || ''
  emailForm.address = item.address
  emailForm.provider = item.provider || 'mailhub'
  emailForm.status = item.status || 'active'
  emailForm.notes = item.notes || ''
  emailModalOpen.value = true
}

async function saveEmail() {
  if (!emailForm.address.trim()) {
    message.warning('请输入邮箱地址')
    return
  }
  savingEmail.value = true
  try {
    const payload = {
      label: emailForm.label.trim() || undefined,
      address: emailForm.address.trim(),
      provider: emailForm.provider,
      status: emailForm.status,
      notes: emailForm.notes.trim(),
    }
    const res = editingEmail.value
      ? await emailsApi.update(editingEmail.value.id, payload)
      : await emailsApi.create(payload)
    if (res.state) applyStatePatch(res.state)
    message.success(editingEmail.value ? '邮箱已更新' : '邮箱已添加')
    emailModalOpen.value = false
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存失败')
  } finally {
    savingEmail.value = false
  }
}

async function deleteEmail(item: EmailItem) {
  try {
    const res = await emailsApi.remove(item.id)
    if (res.state) applyStatePatch(res.state)
    message.success('邮箱已删除')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '删除失败')
  }
}

async function checkEmailMailhub(item: EmailItem) {
  checkingEmailId.value = item.id
  try {
    const res = await emailsApi.check(item.id)
    if (res.state) applyStatePatch(res.state)
    const info = res.result
    if (info?.found || info?.has_link) {
      message.success(info.notice || info.message || '检测到验证邮件')
    } else {
      message.info(info?.notice || info?.message || '暂未收到新验证邮件')
    }
  } catch (err) {
    message.error(err instanceof Error ? err.message : '检查失败')
  } finally {
    checkingEmailId.value = ''
  }
}

function openCreatePhone() {
  editingPhone.value = null
  phoneForm.label = ''
  phoneForm.country_code = '1'
  phoneForm.number = ''
  phoneForm.status = 'active'
  phoneForm.notes = ''
  phoneModalOpen.value = true
}

function openEditPhone(item: PhoneItem) {
  editingPhone.value = item
  phoneForm.label = item.label || ''
  phoneForm.country_code = item.country_code || '1'
  phoneForm.number = item.number
  phoneForm.status = item.status || 'active'
  phoneForm.notes = item.notes || ''
  phoneModalOpen.value = true
}

async function savePhone() {
  const digits = cleanPhoneDigits(phoneForm.number)
  if (digits.length < 7) {
    message.warning('请输入完整纯数字手机号（含区号）')
    return
  }
  savingPhone.value = true
  try {
    const payload = {
      label: phoneForm.label.trim() || undefined,
      country_code: cleanPhoneDigits(phoneForm.country_code) || undefined,
      number: digits,
      status: phoneForm.status,
      notes: phoneForm.notes.trim(),
    }
    const res = editingPhone.value
      ? await phonesApi.update(editingPhone.value.id, payload)
      : await phonesApi.create(payload)
    if (res.state) applyStatePatch(res.state)
    message.success(editingPhone.value ? '手机号已更新' : '手机号已添加')
    phoneModalOpen.value = false
  } catch (err) {
    message.error(err instanceof Error ? err.message : '保存失败')
  } finally {
    savingPhone.value = false
  }
}

async function deletePhone(item: PhoneItem) {
  try {
    const res = await phonesApi.remove(item.id)
    if (res.state) applyStatePatch(res.state)
    message.success('手机号已删除')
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
        placeholder="搜索邮箱 / 手机号 / 备注..."
        style="width: 240px"
      >
        <template #prefix>
          <NIcon :component="SearchOutline" />
        </template>
      </NInput>
    </div>

    <div class="contacts-grid">
      <!-- Left: Emails -->
      <div class="contact-col">
        <div class="col-head">
          <div class="col-title">
            <NIcon :size="15" :component="MailOutline" />
            <span>邮箱</span>
            <span class="col-count mono">{{ filteredEmails.length }}</span>
          </div>
          <NButton size="tiny" type="primary" secondary @click="openCreateEmail">
            <template #icon>
              <NIcon :component="AddOutline" />
            </template>
            新增
          </NButton>
        </div>

        <NEmpty v-if="filteredEmails.length === 0" description="暂无邮箱" style="padding: 36px 0" />

        <div v-else class="compact-list">
          <div v-for="em in filteredEmails" :key="em.id" class="compact-item">
            <div class="compact-main">
              <div class="compact-line-1">
                <span class="mono compact-val">{{ em.address }}</span>
                <NTag size="tiny" type="info" :bordered="false">{{ em.provider }}</NTag>
                <NTag size="tiny" :type="statusTagType(em.status)" :bordered="false">
                  {{ statusLabel(em.status) }}
                </NTag>
              </div>
              <div v-if="em.last_check_notice || em.notes" class="compact-sub">
                <span v-if="em.last_check_notice" class="check-inline">
                  {{ em.last_check_notice }}
                  <span v-if="em.last_checked_at" class="mono">
                    ({{ formatDateTime(em.last_checked_at).slice(11) }})
                  </span>
                </span>
                <span v-else>{{ em.notes }}</span>
              </div>
            </div>

            <div class="compact-actions">
              <NTooltip trigger="hover">
                <template #trigger>
                  <NButton
                    size="tiny"
                    secondary
                    type="primary"
                    :loading="checkingEmailId === em.id"
                    @click="checkEmailMailhub(em)"
                  >
                    <template #icon>
                      <NIcon :component="RefreshOutline" />
                    </template>
                    查信
                  </NButton>
                </template>
                检查 Mailhub 验证邮件
              </NTooltip>
              <NButton size="tiny" quaternary circle @click="openEditEmail(em)">
                <template #icon>
                  <NIcon :component="CreateOutline" />
                </template>
              </NButton>
              <NPopconfirm @positive-click="deleteEmail(em)">
                <template #trigger>
                  <NButton size="tiny" quaternary circle type="error">
                    <template #icon>
                      <NIcon :component="TrashOutline" />
                    </template>
                  </NButton>
                </template>
                删除邮箱 {{ em.address }}？
              </NPopconfirm>
            </div>
          </div>
        </div>
      </div>

      <!-- Right: Phones -->
      <div class="contact-col">
        <div class="col-head">
          <div class="col-title">
            <NIcon :size="15" :component="CallOutline" />
            <span>手机号</span>
            <span class="col-count mono">{{ filteredPhones.length }}</span>
          </div>
          <NButton size="tiny" type="primary" secondary @click="openCreatePhone">
            <template #icon>
              <NIcon :component="AddOutline" />
            </template>
            新增
          </NButton>
        </div>

        <NEmpty v-if="filteredPhones.length === 0" description="暂无手机号" style="padding: 36px 0" />

        <div v-else class="compact-list">
          <div v-for="ph in filteredPhones" :key="ph.id" class="compact-item">
            <div class="compact-main">
              <div class="compact-line-1">
                <span class="mono compact-val">+{{ ph.number }}</span>
                <NTag size="tiny" :type="statusTagType(ph.status)" :bordered="false">
                  {{ statusLabel(ph.status) }}
                </NTag>
              </div>
              <div v-if="(ph.label && ph.label !== `+${ph.number}`) || ph.notes" class="compact-sub">
                {{ [ph.label !== `+${ph.number}` ? ph.label : '', ph.notes].filter(Boolean).join(' · ') }}
              </div>
            </div>

            <div class="compact-actions">
              <NButton size="tiny" quaternary circle @click="openEditPhone(ph)">
                <template #icon>
                  <NIcon :component="CreateOutline" />
                </template>
              </NButton>
              <NPopconfirm @positive-click="deletePhone(ph)">
                <template #trigger>
                  <NButton size="tiny" quaternary circle type="error">
                    <template #icon>
                      <NIcon :component="TrashOutline" />
                    </template>
                  </NButton>
                </template>
                删除手机号 +{{ ph.number }}？
              </NPopconfirm>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- Email Modal -->
    <NModal
      v-model:show="emailModalOpen"
      preset="card"
      :title="editingEmail ? '编辑邮箱' : '新增邮箱'"
      style="width: min(460px, 94vw)"
    >
      <NForm label-placement="top" size="small">
        <NFormItem label="邮箱地址">
          <NInput v-model:value="emailForm.address" placeholder="name@example.com" />
        </NFormItem>
        <div class="form-grid-2">
          <NFormItem label="渠道">
            <NSelect v-model:value="emailForm.provider" :options="providerOptions" />
          </NFormItem>
          <NFormItem label="状态">
            <NSelect v-model:value="emailForm.status" :options="statusOptions" />
          </NFormItem>
          <NFormItem label="标签">
            <NInput v-model:value="emailForm.label" placeholder="可选" />
          </NFormItem>
          <NFormItem label="备注">
            <NInput v-model:value="emailForm.notes" placeholder="可选" />
          </NFormItem>
        </div>
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="emailModalOpen = false">取消</NButton>
          <NButton type="primary" :loading="savingEmail" @click="saveEmail">保存</NButton>
        </NSpace>
      </template>
    </NModal>

    <!-- Phone Modal -->
    <NModal
      v-model:show="phoneModalOpen"
      preset="card"
      :title="editingPhone ? '编辑手机号' : '新增手机号'"
      style="width: min(460px, 94vw)"
    >
      <NForm label-placement="top" size="small">
        <div class="form-grid-2">
          <NFormItem label="区号">
            <NInput
              :value="phoneForm.country_code"
              placeholder="1"
              @update:value="(v) => (phoneForm.country_code = cleanPhoneDigits(v))"
            >
              <template #prefix>+</template>
            </NInput>
          </NFormItem>
          <NFormItem label="手机号（含区号）">
            <NInput
              :value="phoneForm.number"
              class="mono"
              placeholder="14155550199"
              @update:value="(v) => (phoneForm.number = cleanPhoneDigits(v))"
            />
          </NFormItem>
          <NFormItem label="标签">
            <NInput v-model:value="phoneForm.label" placeholder="可选" />
          </NFormItem>
          <NFormItem label="状态">
            <NSelect v-model:value="phoneForm.status" :options="statusOptions" />
          </NFormItem>
          <NFormItem label="备注" class="form-span-2">
            <NInput v-model:value="phoneForm.notes" placeholder="可选" />
          </NFormItem>
        </div>
      </NForm>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="phoneModalOpen = false">取消</NButton>
          <NButton type="primary" :loading="savingPhone" @click="savePhone">保存</NButton>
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
  margin-bottom: 14px;
}

.contacts-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px;
  align-items: start;
}

@media (max-width: 860px) {
  .contacts-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}

.contact-col {
  border: 1px solid var(--sh-border);
  border-radius: 9px;
  background: var(--sh-surface-subtle);
  overflow: hidden;
}

.col-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 10px 12px;
  border-bottom: 1px solid var(--sh-border);
}

.col-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 600;
}

.col-count {
  font-size: 11px;
  color: var(--sh-text-muted);
}

.compact-list {
  display: flex;
  flex-direction: column;
}

.compact-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  border-bottom: 1px solid var(--sh-border);
}

.compact-item:last-child {
  border-bottom: 0;
}

.compact-main {
  min-width: 0;
  flex: 1;
}

.compact-line-1 {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.compact-val {
  font-size: 13px;
  font-weight: 600;
}

.compact-sub {
  font-size: 11.5px;
  color: var(--sh-text-muted);
  margin-top: 2px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.check-inline {
  color: var(--sh-ok);
}

.compact-actions {
  display: flex;
  align-items: center;
  gap: 3px;
  flex-shrink: 0;
}
</style>
