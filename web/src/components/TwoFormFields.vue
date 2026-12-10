<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import {
  NAutoComplete,
  NButton,
  NFormItem,
  NIcon,
  NInput,
  NRadioButton,
  NRadioGroup,
  NSelect,
  NSpace,
  NSwitch,
  NText,
  useMessage,
  type SelectGroupOption,
  type SelectOption,
} from 'naive-ui'
import { AddOutline, CloseOutline, KeyOutline } from '@vicons/ionicons5'
import { cardsApi, tasksApi } from '@/api/client'
import { useAppState } from '@/composables/useAppState'
import type { ProxyItem, TaskOptions, TaskProfile } from '@/types/api'
import { cleanPhoneDigits, shortProxyLabel } from '@/utils/format'

const props = defineProps<{
  profile: TaskProfile
  options: TaskOptions
  cardId: string
  proxyUrl: string
  browserKernel?: string
  addressId?: string
  emailId?: string
  phoneId?: string
}>()

const emit = defineEmits<{
  (e: 'update:cardId', value: string): void
  (e: 'update:proxyUrl', value: string): void
  (e: 'update:browserKernel', value: string): void
  (e: 'update:addressId', value: string): void
  (e: 'update:emailId', value: string): void
  (e: 'update:phoneId', value: string): void
}>()

const message = useMessage()
const { state } = useAppState()
const genLoading = ref(false)

// Inline mini card creation
const quickCardOpen = ref(false)
const savingQuickCard = ref(false)
const quickCard = reactive({
  cardholder_name: '',
  brand: 'auto',
  number: '',
  cvv: '',
  expiry: '',
})

const countryOptions = computed<SelectOption[]>(() =>
  state.catalog.countries.map((c) => ({
    label: c.label ? `${c.label} (${c.name})` : c.name,
    value: c.name,
  })),
)

const regionOptions = computed<Array<SelectGroupOption | SelectOption>>(() => {
  const groups = new Map<string, SelectOption[]>()
  for (const r of state.catalog.home_regions) {
    const g = r.group || 'Other'
    if (!groups.has(g)) groups.set(g, [])
    groups.get(g)!.push({ label: r.name, value: r.name })
  }
  return Array.from(groups.entries()).map(([group, children]) => ({
    type: 'group',
    label: group,
    key: group,
    children,
  }))
})

const stateSuggestions = computed(() => {
  const q = (props.profile.state_province || '').trim().toLowerCase()
  const list = state.catalog.us_states || []
  return list
    .filter((s) => !q || s.toLowerCase().includes(q))
    .slice(0, 18)
    .map((s) => ({ label: s, value: s }))
})

const emailSuggestions = computed(() => {
  const q = (props.profile.email || '').trim().toLowerCase()
  return state.emails
    .filter((e) => !q || e.address.toLowerCase().includes(q) || (e.label || '').toLowerCase().includes(q))
    .map((e) => ({
      label: e.label && e.label !== e.address ? `${e.address} · ${e.label}` : e.address,
      value: e.address,
    }))
})

const phoneSuggestions = computed(() => {
  const q = cleanPhoneDigits(props.profile.phone || '')
  return state.phones
    .filter((p) => !q || p.number.includes(q) || (p.label || '').toLowerCase().includes(q))
    .map((p) => ({
      label: p.label && p.label !== `+${p.number}` ? `+${p.number} · ${p.label}` : `+${p.number}`,
      value: p.number,
    }))
})

const addressPickerOptions = computed<SelectOption[]>(() =>
  state.addresses.map((a) => ({
    label: `${a.label} (${a.city}, ${a.country})`,
    value: a.id,
  })),
)

const cardOptions = computed<SelectOption[]>(() => [
  { label: '不绑定卡片', value: '' },
  ...state.cards.map((c) => ({
    label: `${c.brand_label || c.brand} ${c.masked} · ${c.cardholder_name} (${c.exp_month}/${c.exp_year})`,
    value: c.id,
  })),
])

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

function proxyOptionLabel(p: ProxyItem): string {
  const t = p.test
  const probe = t ? (t.ok ? ` · ${t.latency_ms}ms ${t.country || ''}`.trimEnd() : ' · 不可用') : ''
  return `${p.label} (${shortProxyLabel(p.url)})${probe}`
}

const proxyOptions = computed<SelectOption[]>(() => {
  const direct: SelectOption = { label: '直连（无代理）', value: '' }
  const manual = state.proxies.filter((p) => p.source !== 'pool' && p.url)
  const groups = new Map<string, ProxyItem[]>()
  for (const p of state.proxies.filter((p) => p.source === 'pool')) {
    const key = p.group || '代理池'
    groups.set(key, [...(groups.get(key) ?? []), p])
  }
  const toOption = (p: ProxyItem): SelectOption => ({ label: proxyOptionLabel(p), value: p.url })
  if (groups.size === 0) return [direct, ...manual.map(toOption)]
  const out: SelectOption[] = [direct]
  if (manual.length) {
    out.push({ type: 'group', label: '本地代理', key: 'grp-manual', children: manual.map(toOption) })
  }
  for (const [name, items] of groups) {
    out.push({ type: 'group', label: `代理池 · ${name}`, key: `grp-${name}`, children: items.map(toOption) })
  }
  return out
})

const kernelOptions = computed<SelectOption[]>(() => {
  const def = state.features.default_browser_kernel || 'cloakbrowser'
  const avail = state.features.available_kernels || {}
  const list = state.catalog.browser_kernels?.length
    ? state.catalog.browser_kernels
    : [
        { id: 'cloakbrowser', label: 'CloakBrowser (Stealth Chromium)', engine: 'chromium' },
        { id: 'camoufox', label: 'Camoufox (Stealth Firefox)', engine: 'firefox' },
        { id: 'chromium', label: 'Patchright Chromium (Fallback)', engine: 'chromium' },
      ]
  return [
    { label: `跟随服务端默认 (${def})`, value: '' },
    ...list.map((k) => {
      const installed = avail[k.id]
      const suffix = installed === false ? ' · 未预装（运行时自动下载/回退）' : installed === true ? ' · 已就绪' : ''
      return { label: `${k.label}${suffix}`, value: k.id }
    }),
  ]
})

function onCountryChange(val: string) {
  props.profile.country = val
  const found = state.catalog.countries.find((c) => c.name === val)
  if (found) {
    props.profile.locale = found.locale
  }
}

function onEmailUpdate(val: string) {
  props.profile.email = val
  const match = state.emails.find((e) => e.address.toLowerCase() === val.trim().toLowerCase())
  emit('update:emailId', match ? match.id : '')
}

function onPhoneUpdate(val: string) {
  const digits = cleanPhoneDigits(val)
  props.profile.phone = digits
  const match = state.phones.find((p) => cleanPhoneDigits(p.number) === digits)
  emit('update:phoneId', match ? match.id : '')
}

function applyAddress(id: string | null) {
  emit('update:addressId', id || '')
  if (!id) return
  const addr = state.addresses.find((a) => a.id === id)
  if (!addr) return
  props.profile.country = addr.country
  props.profile.address_line1 = addr.address_line1
  props.profile.address_line2 = addr.address_line2 || ''
  props.profile.city = addr.city
  props.profile.state_province = addr.state_province || ''
  props.profile.postal_code = addr.postal_code
  props.profile.county = addr.county || ''
  if (addr.locale) props.profile.locale = addr.locale
  props.profile.timezone_id = addr.timezone_id || ''
  message.success(`已填入地址：${addr.label}`)
}

async function handleGeneratePassword() {
  genLoading.value = true
  try {
    const res = await tasksApi.generatePassword()
    props.profile.password = res.password
    message.success('已生成强密码')
  } catch (err) {
    message.error(err instanceof Error ? err.message : '生成密码失败')
  } finally {
    genLoading.value = false
  }
}

function toggleQuickCard() {
  quickCardOpen.value = !quickCardOpen.value
  if (quickCardOpen.value && !quickCard.cardholder_name) {
    const full = `${props.profile.first_name || ''} ${props.profile.last_name || ''}`.trim()
    if (full) quickCard.cardholder_name = full
  }
}

async function saveQuickCard() {
  if (!quickCard.cardholder_name.trim() || !quickCard.number.trim() || !quickCard.cvv.trim() || !quickCard.expiry.trim()) {
    message.warning('请填写完整持卡人、卡号、有效期和 CVV')
    return
  }
  savingQuickCard.value = true
  try {
    const res = await cardsApi.create({
      cardholder_name: quickCard.cardholder_name.trim(),
      brand: quickCard.brand,
      number: quickCard.number.trim(),
      cvv: quickCard.cvv.trim(),
      expiry: quickCard.expiry.trim(),
    })
    state.cards = res.cards
    emit('update:cardId', res.card.id)
    quickCard.cardholder_name = ''
    quickCard.number = ''
    quickCard.cvv = ''
    quickCard.expiry = ''
    quickCard.brand = 'auto'
    quickCardOpen.value = false
    message.success(`已新增并选中卡片 ${res.card.masked}`)
  } catch (err) {
    message.error(err instanceof Error ? err.message : '新增卡片失败')
  } finally {
    savingQuickCard.value = false
  }
}
</script>

<template>
  <div class="two-form">
    <!-- Section 1: Identity -->
    <div class="sec-head">身份信息</div>
    <div class="form-grid-2">
      <NFormItem label="类型">
        <NRadioGroup v-model:value="profile.account_type" style="width: 100%">
          <NRadioButton value="Individual" style="width: 50%; text-align: center">
            个人
          </NRadioButton>
          <NRadioButton value="Corporate" style="width: 50%; text-align: center">
            企业
          </NRadioButton>
        </NRadioGroup>
      </NFormItem>

      <NFormItem label="名">
        <NInput v-model:value="profile.first_name" placeholder="First name" />
      </NFormItem>

      <NFormItem label="姓">
        <NInput v-model:value="profile.last_name" placeholder="Last name" />
      </NFormItem>

      <NFormItem label="备用名" class="form-span-2">
        <NInput
          v-model:value="profile.alternate_name"
          placeholder="部分国家（如中国）必填，仅英文字母和空格；留空自动用「名 姓」"
        />
      </NFormItem>

      <NFormItem label="邮箱" class="form-span-2">
        <NAutoComplete
          :value="profile.email"
          :options="emailSuggestions"
          :get-show="() => true"
          clearable
          placeholder="选择已有或直接输入，保存时自动入库"
          @update:value="onEmailUpdate"
        />
      </NFormItem>
    </div>

    <!-- Section 2: Account & Region -->
    <div class="sec-head">账号与区域</div>
    <div class="form-grid-2">
      <NFormItem label="账号名">
        <NInput v-model:value="profile.account_name" placeholder="全局唯一，不含真实全名" />
      </NFormItem>

      <NFormItem label="部门">
        <NInput v-model:value="profile.department_name" placeholder="部分国家必填，留空用 IT Department" />
      </NFormItem>

      <NFormItem label="职称">
        <NInput v-model:value="profile.job_title" placeholder="留空用 Backend Engineer" />
      </NFormItem>

      <NFormItem label="主区域（账户区域）">
        <NSelect
          v-model:value="profile.home_region"
          :options="regionOptions"
          filterable
          placeholder="账户所在区域，与账单地址无关；提交后不可更改"
        />
      </NFormItem>

      <NFormItem label="密码" class="form-span-2">
        <div class="inline-row">
          <NInput
            v-model:value="profile.password"
            type="password"
            show-password-on="click"
            placeholder="8-40位，含大小写+数字+符号，不含姓名/邮箱"
            style="flex: 1; min-width: 0"
          />
          <NButton secondary type="primary" :loading="genLoading" @click="handleGeneratePassword">
            <template #icon>
              <NIcon :component="KeyOutline" />
            </template>
            生成
          </NButton>
        </div>
      </NFormItem>
    </div>

    <!-- Section 3: Billing Address & Phone (tied to the card, independent of the home region) -->
    <div class="sec-head-row">
      <span class="sec-head" style="margin: 0">账单地址与手机</span>
    </div>
    <p class="sec-note">与银行卡账单地址一致，与上面的「主区域」无关；换卡才改这里。</p>
    <div class="addr-picker-bar">
      <NSelect
        :value="addressId || null"
        :options="addressPickerOptions"
        clearable
        filterable
        size="small"
        placeholder="选择已有地址（或直接在下方填写新地址，保存时自动入库）"
        @update:value="applyAddress"
      />
    </div>

    <div class="form-grid-2">
      <NFormItem label="国家" class="form-span-2">
        <NSelect
          :value="profile.country"
          :options="countryOptions"
          filterable
          placeholder="账单所在国家或地区（与卡一致）"
          @update:value="onCountryChange"
        />
      </NFormItem>
      <NFormItem label="街道" class="form-span-2">
        <NInput v-model:value="profile.address_line1" placeholder="Street address" />
      </NFormItem>

      <NFormItem label="街道 2" class="form-span-2">
        <NInput v-model:value="profile.address_line2" placeholder="Apt / Suite（可选）" />
      </NFormItem>

      <NFormItem label="城市">
        <NInput v-model:value="profile.city" placeholder="City" />
      </NFormItem>

      <NFormItem label="州/省">
        <NAutoComplete
          v-model:value="profile.state_province"
          :options="stateSuggestions"
          placeholder="如 California"
          clearable
        />
      </NFormItem>

      <NFormItem label="邮编">
        <NInput v-model:value="profile.postal_code" placeholder="ZIP / Postal code" />
      </NFormItem>

      <NFormItem label="区/县">
        <NInput v-model:value="profile.county" placeholder="County（可选）" />
      </NFormItem>

      <NFormItem label="手机号" class="form-span-2">
        <NAutoComplete
          :value="profile.phone"
          :options="phoneSuggestions"
          :get-show="() => true"
          clearable
          placeholder="纯数字含区号（如 14155550199），选择已有或输入自动入库"
          @update:value="onPhoneUpdate"
        />
      </NFormItem>
    </div>

    <!-- Section 4: Payment & Proxy -->
    <div class="sec-head">支付卡与代理</div>
    <div class="form-grid-2">
      <NFormItem label="支付卡" class="form-span-2">
        <div class="inline-row">
          <NSelect
            :value="cardId"
            :options="cardOptions"
            filterable
            placeholder="选择已存卡片"
            style="flex: 1; min-width: 0"
            @update:value="(v) => emit('update:cardId', v || '')"
          />
          <NButton secondary @click="toggleQuickCard">
            <template #icon>
              <NIcon :component="quickCardOpen ? CloseOutline : AddOutline" />
            </template>
            新卡
          </NButton>
        </div>
      </NFormItem>
    </div>

    <!-- Inline Mini Card Creator -->
    <div v-if="quickCardOpen" class="quick-card-box">
      <div class="quick-card-head">
        <NText strong style="font-size: 12.5px">快速新增卡片（AES-256-GCM 加密写入）</NText>
      </div>
      <div class="form-grid-2">
        <NFormItem label="持卡人">
          <NInput v-model:value="quickCard.cardholder_name" size="small" placeholder="First Last" />
        </NFormItem>
        <NFormItem label="卡组织">
          <NSelect v-model:value="quickCard.brand" size="small" :options="brandOptions" />
        </NFormItem>
        <NFormItem label="卡号" class="form-span-2">
          <NInput
            v-model:value="quickCard.number"
            size="small"
            type="password"
            show-password-on="click"
            class="mono"
            placeholder="13-19 位卡号"
          />
        </NFormItem>
        <NFormItem label="有效期">
          <NInput v-model:value="quickCard.expiry" size="small" class="mono" placeholder="MM/YYYY" />
        </NFormItem>
        <NFormItem label="CVV">
          <NInput
            v-model:value="quickCard.cvv"
            size="small"
            type="password"
            show-password-on="click"
            class="mono"
            placeholder="3-4 位"
          />
        </NFormItem>
      </div>
      <NSpace justify="end" :size="8">
        <NButton size="tiny" @click="quickCardOpen = false">取消</NButton>
        <NButton size="tiny" type="primary" :loading="savingQuickCard" @click="saveQuickCard">
          保存并选中
        </NButton>
      </NSpace>
    </div>

    <div class="form-grid-2">
      <NFormItem label="代理" class="form-span-2">
        <NSelect
          :value="proxyUrl"
          :options="proxyOptions"
          filterable
          tag
          placeholder="选择或输入本地回环代理（留空直连）"
          @update:value="(v) => emit('update:proxyUrl', v || '')"
        />
      </NFormItem>

      <NFormItem label="浏览器内核" class="form-span-2">
        <NSelect
          :value="browserKernel || ''"
          :options="kernelOptions"
          placeholder="跟随服务端默认"
          @update:value="(v) => emit('update:browserKernel', v || '')"
        />
      </NFormItem>
    </div>

    <!-- Section 5: Automation switches -->
    <div class="sec-head">自动化选项</div>
    <div class="opt-grid">
      <label class="opt-row">
        <span>自动过图盾</span>
        <NSwitch v-model:value="options.auto_solve_captcha" size="small" />
      </label>
      <label class="opt-row">
        <span>自动收验证邮</span>
        <NSwitch v-model:value="options.auto_email_verify" size="small" />
      </label>
      <label class="opt-row">
        <span>自动填支付卡</span>
        <NSwitch v-model:value="options.auto_submit_payment" size="small" />
      </label>
      <label class="opt-row">
        <span>自动最终提交</span>
        <NSwitch v-model:value="options.auto_start_trial" size="small" />
      </label>
    </div>
  </div>
</template>

<style scoped>
.two-form {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.sec-note {
  margin: -2px 0 8px;
  font-size: 12px;
  color: var(--sh-text-muted);
}

.sec-head {
  font-size: 12px;
  font-weight: 600;
  color: var(--sh-text-muted);
  letter-spacing: 0.02em;
  margin: 12px 0 8px;
  padding-bottom: 5px;
  border-bottom: 1px solid var(--sh-border);
}

.sec-head:first-child {
  margin-top: 2px;
}

.sec-head-row {
  margin: 12px 0 8px;
}

.addr-picker-bar {
  margin-bottom: 10px;
}

.inline-row {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
}

.quick-card-box {
  padding: 10px 12px;
  border-radius: 8px;
  border: 1px dashed var(--sh-border-strong);
  background: var(--sh-surface-subtle);
  margin-bottom: 12px;
}

.quick-card-head {
  margin-bottom: 8px;
}

.opt-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
}

@media (max-width: 560px) {
  .opt-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}

.opt-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 8px 11px;
  border-radius: 8px;
  border: 1px solid var(--sh-border);
  background: var(--sh-surface-subtle);
  font-size: 12.5px;
  cursor: pointer;
}
</style>
