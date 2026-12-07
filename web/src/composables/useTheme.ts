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

interface ThemeInk {
  body: string
  surface: string
  modal: string
  popover: string
  input: string
  chrome: string
  border: string
  borderSubtle: string
  text1: string
  text2: string
  text3: string
  hover: string
  accentText: string
  accentSoft: string
  accentSoftHover: string
  tableHeader: string
}

const DARK_INK: ThemeInk = {
  body: '#0a0e15',
  surface: '#111722',
  modal: '#141b28',
  popover: '#182131',
  input: '#0d131d',
  chrome: '#0d121b',
  border: 'rgba(255, 255, 255, 0.075)',
  borderSubtle: 'rgba(255, 255, 255, 0.05)',
  text1: '#eef2f7',
  text2: '#cbd5e1',
  text3: '#94a3b8',
  hover: 'rgba(255, 255, 255, 0.05)',
  accentText: '#34d399',
  accentSoft: 'rgba(16, 185, 129, 0.14)',
  accentSoftHover: 'rgba(16, 185, 129, 0.2)',
  tableHeader: '#131a26',
}

const LIGHT_INK: ThemeInk = {
  body: '#f5f7fa',
  surface: '#ffffff',
  modal: '#ffffff',
  popover: '#ffffff',
  input: '#ffffff',
  chrome: '#ffffff',
  border: '#e5e9f0',
  borderSubtle: '#eef1f5',
  text1: '#0f172a',
  text2: '#334155',
  text3: '#5b6b80',
  hover: 'rgba(15, 23, 42, 0.04)',
  accentText: '#059669',
  accentSoft: 'rgba(16, 185, 129, 0.1)',
  accentSoftHover: 'rgba(16, 185, 129, 0.14)',
  tableHeader: '#f8fafc',
}

/** 两套主题只换墨色，组件形状（圆角、内边距、字重）共用一份 */
function buildOverrides(ink: ThemeInk, dark: boolean): GlobalThemeOverrides {
  return {
    common: {
      ...sharedCommon,
      ...(dark ? { primaryColorHover: '#34d399', primaryColorPressed: '#059669' } : {}),
      bodyColor: ink.body,
      cardColor: ink.surface,
      modalColor: ink.modal,
      popoverColor: ink.popover,
      tableColor: ink.surface,
      inputColor: ink.input,
      borderColor: ink.border,
      dividerColor: ink.borderSubtle,
      textColorBase: ink.text1,
      textColor1: ink.text1,
      textColor2: ink.text2,
      textColor3: ink.text3,
      hoverColor: ink.hover,
    },
    Layout: {
      color: ink.body,
      siderColor: ink.chrome,
      headerColor: ink.chrome,
      siderBorderColor: ink.border,
      headerBorderColor: ink.border,
    },
    Card: {
      color: ink.surface,
      borderColor: ink.border,
      borderRadius: '10px',
      paddingSmall: '14px 16px',
      paddingMedium: '18px 20px',
      titleFontSizeSmall: '14px',
      titleFontWeight: '600',
    },
    Menu: {
      itemHeight: '38px',
      itemBorderRadius: '8px',
      itemColorActive: ink.accentSoft,
      itemColorActiveHover: ink.accentSoftHover,
      itemColorActiveCollapsed: ink.accentSoft,
      itemTextColorActive: ink.accentText,
      itemTextColorActiveHover: ink.accentText,
      itemIconColorActive: ink.accentText,
      itemIconColorActiveHover: ink.accentText,
      itemIconColorCollapsedActive: ink.accentText,
      groupTextColor: ink.text3,
    },
    Button: {
      borderRadiusSmall: '7px',
      borderRadiusMedium: '8px',
      fontWeight: '500',
    },
    Tag: {
      borderRadius: '6px',
    },
    DataTable: {
      thColor: ink.tableHeader,
      thFontWeight: '500',
      thTextColor: ink.text3,
      borderColor: ink.borderSubtle,
      tdColorHover: ink.hover,
      borderRadius: '10px',
    },
    Drawer: {
      color: ink.surface,
      headerBorderBottom: `1px solid ${ink.border}`,
      footerBorderTop: `1px solid ${ink.border}`,
    },
    Tabs: {
      tabBorderRadius: '7px',
    },
  }
}

export function useTheme() {
  const naiveTheme = computed(() => (isDark.value ? darkTheme : null))

  const themeOverrides = computed<GlobalThemeOverrides>(() =>
    isDark.value ? buildOverrides(DARK_INK, true) : buildOverrides(LIGHT_INK, false),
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
