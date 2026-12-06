<script setup lang="ts">
import { computed, watch, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NIcon, NTabPane, NTabs } from 'naive-ui'
import {
  CardOutline,
  LocationOutline,
  MailOutline,
  ServerOutline,
} from '@vicons/ionicons5'
import { useAppState } from '@/composables/useAppState'
import CardsView from '@/views/CardsView.vue'
import AddressesView from '@/views/AddressesView.vue'
import ContactsView from '@/views/ContactsView.vue'
import SystemView from '@/views/SystemView.vue'

type VaultTab = 'cards' | 'addresses' | 'contacts' | 'proxies'
const VALID_TABS: VaultTab[] = ['cards', 'addresses', 'contacts', 'proxies']

const route = useRoute()
const router = useRouter()
const { state } = useAppState()

function resolveTab(raw: unknown): VaultTab {
  const s = typeof raw === 'string' ? raw : ''
  return VALID_TABS.includes(s as VaultTab) ? (s as VaultTab) : 'cards'
}

const activeTab = ref<VaultTab>(resolveTab(route.query.tab))

watch(
  () => route.query.tab,
  (val) => {
    const next = resolveTab(val)
    if (next !== activeTab.value) {
      activeTab.value = next
    }
  },
)

function onTabChange(val: string) {
  const next = resolveTab(val)
  activeTab.value = next
  if (route.query.tab !== next) {
    router.replace({ path: '/vault', query: { ...route.query, tab: next } })
  }
}

const contactsCount = computed(() => state.emails.length + state.phones.length)
</script>

<template>
  <div class="page-container">
    <div class="vault-shell sh-panel">
      <NTabs
        :value="activeTab"
        type="line"
        size="medium"
        animated
        class="vault-tabs"
        @update:value="onTabChange"
      >
        <NTabPane name="cards">
          <template #tab>
            <span class="tab-label">
              <NIcon :size="15" :component="CardOutline" />
              <span>卡片</span>
              <span class="tab-count mono">{{ state.cards.length }}</span>
            </span>
          </template>
          <div class="vault-pane">
            <CardsView embedded />
          </div>
        </NTabPane>

        <NTabPane name="addresses">
          <template #tab>
            <span class="tab-label">
              <NIcon :size="15" :component="LocationOutline" />
              <span>地址</span>
              <span class="tab-count mono">{{ state.addresses.length }}</span>
            </span>
          </template>
          <div class="vault-pane">
            <AddressesView embedded />
          </div>
        </NTabPane>

        <NTabPane name="contacts">
          <template #tab>
            <span class="tab-label">
              <NIcon :size="15" :component="MailOutline" />
              <span>手机与邮箱</span>
              <span class="tab-count mono">{{ contactsCount }}</span>
            </span>
          </template>
          <div class="vault-pane">
            <ContactsView embedded />
          </div>
        </NTabPane>

        <NTabPane name="proxies">
          <template #tab>
            <span class="tab-label">
              <NIcon :size="15" :component="ServerOutline" />
              <span>代理与系统</span>
              <span class="tab-count mono">{{ state.proxies.length }}</span>
            </span>
          </template>
          <div class="vault-pane">
            <SystemView embedded />
          </div>
        </NTabPane>
      </NTabs>
    </div>
  </div>
</template>

<style scoped>
.vault-shell {
  padding: 6px 18px 18px;
}

.tab-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13.5px;
  font-weight: 500;
}

.tab-count {
  font-size: 11px;
  padding: 0 6px;
  border-radius: 999px;
  background: var(--sh-surface-hover);
  color: var(--sh-text-muted);
}

.vault-pane {
  padding-top: 12px;
}

@media (max-width: 640px) {
  .vault-shell {
    padding: 6px 12px 14px;
  }
}
</style>
