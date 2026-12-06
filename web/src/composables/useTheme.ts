import { computed, ref, watch } from 'vue'
import { darkTheme, type GlobalThemeOverrides } from 'naive-ui'

const STORAGE_KEY = 'selfhost_helper_theme'

function initialDark(): boolean {
  if (typeof window === 'undefined') return false
  const stored = window.localStorage.getItem(STORAGE_KEY)
  if (stored === 'dark') return true
  if (stored === 'light') return false
  return window.matchMedia?.('(prefers-color-scheme: dark)').matches ? true : false
}

const isDark = ref<boolean>(initialDark())

watch(
  isDark,
  (val) => {
    if (typeof window !== 'undefined') {
      window.localStorage.setItem(STORAGE_KEY, val ? 'dark' : 'light')
      document.documentElement.dataset.theme = val ? 'dark' : 'light'
    }
  },
  { immediate: true },
)

const sharedCommon = {
  primaryColor: '#10b981',
  primaryColorHover: '#059669',
  primaryColorPressed: '#047857',
  primaryColorSuppl: '#34d399',
  infoColor: '#3b82f6',
  infoColorHover: '#2563eb',
  warningColor: '#f59e0b',
  warningColorHover: '#d97706',
  errorColor: '#ef4444',
  errorColorHover: '#dc2626',
  borderRadius: '8px',
  borderRadiusSmall: '6px',
  fontFamily:
    "-apple-system, BlinkMacSystemFont, 'Inter', 'Segoe UI', Roboto, 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', sans-serif",
  fontFamilyMono:
    "ui-monospace, SFMono-Regular, 'JetBrains Mono', Menlo, Monaco, Consolas, 'Liberation Mono', monospace",
}

export function useTheme() {
  const naiveTheme = computed(() => (isDark.value ? darkTheme : null))

  const themeOverrides = computed<GlobalThemeOverrides>(() =>
    isDark.value
      ? {
          common: {
            ...sharedCommon,
            primaryColorHover: '#34d399',
            primaryColorPressed: '#059669',
            bodyColor: '#0b0f17',
            cardColor: '#111827',
            modalColor: '#131c2e',
            popoverColor: '#162033',
            tableColor: '#111827',
            inputColor: '#0e1524',
            borderColor: 'rgba(255, 255, 255, 0.08)',
            dividerColor: 'rgba(255, 255, 255, 0.08)',
            textColorBase: '#f1f5f9',
            textColor1: '#f1f5f9',
            textColor2: '#cbd5e1',
            textColor3: '#94a3b8',
            hoverColor: 'rgba(255, 255, 255, 0.05)',
          },
          Layout: {
            color: '#0b0f17',
            siderColor: '#0e1420',
            headerColor: '#0e1420',
            siderBorderColor: 'rgba(255, 255, 255, 0.08)',
            headerBorderColor: 'rgba(255, 255, 255, 0.08)',
          },
          Card: {
            color: '#111827',
            borderColor: 'rgba(255, 255, 255, 0.08)',
            borderRadius: '10px',
            paddingSmall: '12px 14px',
            paddingMedium: '16px 18px',
          },
          Menu: {
            itemBorderRadius: '8px',
            itemColorActive: 'rgba(16, 185, 129, 0.14)',
            itemColorActiveHover: 'rgba(16, 185, 129, 0.2)',
            itemTextColorActive: '#34d399',
            itemTextColorActiveHover: '#34d399',
            itemIconColorActive: '#34d399',
            itemIconColorActiveHover: '#34d399',
          },
          Button: {
            borderRadiusSmall: '7px',
            borderRadiusMedium: '8px',
            fontWeight: '500',
          },
          Drawer: {
            color: '#111827',
            headerBorderBottom: '1px solid rgba(255, 255, 255, 0.08)',
            footerBorderTop: '1px solid rgba(255, 255, 255, 0.08)',
          },
          Tabs: {
            tabBorderRadius: '7px',
          },
        }
      : {
          common: {
            ...sharedCommon,
            bodyColor: '#f8fafc',
            cardColor: '#ffffff',
            modalColor: '#ffffff',
            popoverColor: '#ffffff',
            tableColor: '#ffffff',
            inputColor: '#ffffff',
            borderColor: '#e2e8f0',
            dividerColor: '#e2e8f0',
            textColorBase: '#0f172a',
            textColor1: '#0f172a',
            textColor2: '#334155',
            textColor3: '#64748b',
            hoverColor: 'rgba(15, 23, 42, 0.04)',
          },
          Layout: {
            color: '#f8fafc',
            siderColor: '#ffffff',
            headerColor: '#ffffff',
            siderBorderColor: '#e2e8f0',
            headerBorderColor: '#e2e8f0',
          },
          Card: {
            color: '#ffffff',
            borderColor: '#e2e8f0',
            borderRadius: '10px',
            paddingSmall: '12px 14px',
            paddingMedium: '16px 18px',
          },
          Menu: {
            itemBorderRadius: '8px',
            itemColorActive: 'rgba(16, 185, 129, 0.1)',
            itemColorActiveHover: 'rgba(16, 185, 129, 0.14)',
            itemTextColorActive: '#059669',
            itemTextColorActiveHover: '#059669',
            itemIconColorActive: '#059669',
            itemIconColorActiveHover: '#059669',
          },
          Button: {
            borderRadiusSmall: '7px',
            borderRadiusMedium: '8px',
            fontWeight: '500',
          },
          Drawer: {
            color: '#ffffff',
            headerBorderBottom: '1px solid #e2e8f0',
            footerBorderTop: '1px solid #e2e8f0',
          },
          Tabs: {
            tabBorderRadius: '7px',
          },
        },
  )

  function toggleTheme() {
    isDark.value = !isDark.value
  }

  return {
    isDark,
    naiveTheme,
    themeOverrides,
    toggleTheme,
  }
}
