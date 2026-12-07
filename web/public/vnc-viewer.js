// 会话实时画面：直接使用 noVNC 的 RFB 核心（含触摸手势），不加载 vnc.html 的整套 UI。
// 父页面（同源）通过 window.shViewer 控制显示模式、画质和键盘输入，并通过 postMessage 收到状态。
import RFB from '/novnc/v/core/rfb.js'
import KeyTable from '/novnc/v/core/input/keysym.js'
import keysyms from '/novnc/v/core/input/keysymdef.js'

const params = new URLSearchParams(location.search)
const path = (params.get('path') || '').replace(/^\/+/, '')
const screen = document.getElementById('screen')
const statusEl = document.getElementById('status')
const coarse = window.matchMedia('(pointer: coarse)').matches || navigator.maxTouchPoints > 0
const RECONNECT_MS = 1000

const QUALITY = {
  sharp: { quality: 8, compression: 2 },
  balanced: { quality: 6, compression: 4 },
  saver: { quality: 3, compression: 8 },
}

const KEYS = {
  Enter: [KeyTable.XK_Return, 'Enter'],
  Backspace: [KeyTable.XK_BackSpace, 'Backspace'],
  Tab: [KeyTable.XK_Tab, 'Tab'],
  Escape: [KeyTable.XK_Escape, 'Escape'],
  Delete: [KeyTable.XK_Delete, 'Delete'],
  ArrowLeft: [KeyTable.XK_Left, 'ArrowLeft'],
  ArrowRight: [KeyTable.XK_Right, 'ArrowRight'],
  ArrowUp: [KeyTable.XK_Up, 'ArrowUp'],
  ArrowDown: [KeyTable.XK_Down, 'ArrowDown'],
  Home: [KeyTable.XK_Home, 'Home'],
  End: [KeyTable.XK_End, 'End'],
}

const settings = {
  mode: params.get('mode') === 'pan' ? 'pan' : 'fit',
  quality: QUALITY[params.get('q')] ? params.get('q') : coarse ? 'saver' : 'balanced',
  viewOnly: params.get('view_only') === '1',
}

let rfb = null
let state = 'connecting'
let stopped = false
let reconnectTimer = 0
let startedAt = 0
const stats = { connectMs: 0, connects: 0, drops: 0 }

function post(extra = {}) {
  try {
    window.parent.postMessage(
      {
        type: 'sh-vnc',
        state,
        mode: settings.mode,
        quality: settings.quality,
        coarse,
        // 远程画面尺寸（ServerInit 之后才有），父页面据此按比例设置画面框高度
        width: rfb ? rfb._fbWidth || 0 : 0,
        height: rfb ? rfb._fbHeight || 0 : 0,
        ...extra,
      },
      location.origin,
    )
  } catch {
    // 独立窗口打开时没有父页面
  }
}

function setStatus(next, text) {
  state = next
  statusEl.textContent = text
  statusEl.className = `status status--${next}`
  post()
}

function applySettings() {
  if (!rfb) return
  const q = QUALITY[settings.quality]
  rfb.qualityLevel = q.quality
  rfb.compressionLevel = q.compression
  rfb.viewOnly = settings.viewOnly
  rfb.showDotCursor = coarse
  if (settings.mode === 'pan') {
    // 1:1 显示，单指拖动平移画面；轻点仍是点击
    rfb.scaleViewport = false
    rfb.clipViewport = true
    rfb.dragViewport = true
  } else {
    rfb.dragViewport = false
    rfb.clipViewport = false
    rfb.scaleViewport = true
  }
}

function connect() {
  clearTimeout(reconnectTimer)
  if (!path) {
    setStatus('failed', '缺少会话地址')
    return
  }
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
  setStatus('connecting', '连接中…')
  startedAt = performance.now()
  rfb = new RFB(screen, `${scheme}://${location.host}/${path}`, { shared: true, wsProtocols: ['binary'] })
  rfb.background = '#080c12'
  rfb.focusOnClick = !coarse
  applySettings()
  rfb.addEventListener('connect', () => {
    stats.connectMs = Math.round(performance.now() - startedAt)
    stats.connects += 1
    setStatus('connected', '已连接')
  })
  rfb.addEventListener('disconnect', (ev) => {
    rfb = null
    if (stopped) return
    if (state === 'connected') stats.drops += 1
    setStatus('reconnecting', ev.detail && ev.detail.clean ? '会话已断开，重连中…' : '连接中断，重连中…')
    reconnectTimer = window.setTimeout(connect, RECONNECT_MS)
  })
  rfb.addEventListener('securityfailure', () => setStatus('failed', '远程桌面拒绝连接'))
}

function sendChar(ch) {
  if (ch === '\n') {
    rfb.sendKey(KeyTable.XK_Return, 'Enter')
    return
  }
  const keysym = keysyms.lookup(ch.codePointAt(0))
  if (keysym) rfb.sendKey(keysym, null)
}

window.shViewer = {
  get state() {
    return state
  },
  get settings() {
    return { ...settings, coarse }
  },
  setMode(mode) {
    settings.mode = mode === 'pan' ? 'pan' : 'fit'
    applySettings()
    post()
  },
  setQuality(level) {
    if (!QUALITY[level]) return
    settings.quality = level
    applySettings()
    post()
  },
  /** 把一段文字逐字输入到远程浏览器当前焦点（手机输入法不稳定时用这个）。 */
  typeText(text) {
    if (!rfb || state !== 'connected') return false
    for (const ch of String(text)) sendChar(ch)
    return true
  },
  pressKey(name) {
    const key = KEYS[name]
    if (!rfb || !key) return false
    rfb.sendKey(key[0], key[1])
    return true
  },
  /** Ctrl/Cmd 组合键，例如全选 a、复制 c、粘贴 v。 */
  pressCombo(letter) {
    if (!rfb || !/^[a-z]$/.test(letter)) return false
    rfb.sendKey(KeyTable.XK_Control_L, 'ControlLeft', true)
    rfb.sendKey(keysyms.lookup(letter.codePointAt(0)), null)
    rfb.sendKey(KeyTable.XK_Control_L, 'ControlLeft', false)
    return true
  },
  /** 连接耗时与断线次数，便于排查“连不上 / 老断”。 */
  get stats() {
    return { ...stats }
  },
  /** 调试用：当前 noVNC RFB 实例（可能为 null）。 */
  get rfb() {
    return rfb
  },
  reconnect() {
    if (rfb) rfb.disconnect()
    else connect()
  },
  focus() {
    if (rfb) rfb.focus()
  },
}

window.addEventListener('pagehide', () => {
  stopped = true
  if (rfb) rfb.disconnect()
})

connect()
