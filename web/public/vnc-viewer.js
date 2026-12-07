// 会话实时画面：直接使用 noVNC 的 RFB 核心（含触摸手势），不加载 vnc.html 的整套 UI。
// 画面始终等比缩放到窗口，编码与画质用 noVNC 默认值，断线自动重连；无需任何设置。
// 父页面（同源）通过 window.shViewer 发送文字和按键，并通过 postMessage 收到连接状态与远程画面尺寸。
import RFB from '/novnc/v/core/rfb.js'
import KeyTable from '/novnc/v/core/input/keysym.js'
import keysyms from '/novnc/v/core/input/keysymdef.js'

const path = (new URLSearchParams(location.search).get('path') || '').replace(/^\/+/, '')
const screen = document.getElementById('screen')
const statusEl = document.getElementById('status')
const coarse = window.matchMedia('(pointer: coarse)').matches
const RECONNECT_MS = 1000

const KEYS = {
  Enter: [KeyTable.XK_Return, 'Enter'],
  Backspace: [KeyTable.XK_BackSpace, 'Backspace'],
  Tab: [KeyTable.XK_Tab, 'Tab'],
  Escape: [KeyTable.XK_Escape, 'Escape'],
  ArrowLeft: [KeyTable.XK_Left, 'ArrowLeft'],
  ArrowRight: [KeyTable.XK_Right, 'ArrowRight'],
  ArrowUp: [KeyTable.XK_Up, 'ArrowUp'],
  ArrowDown: [KeyTable.XK_Down, 'ArrowDown'],
}

let rfb = null
let state = 'connecting'
let stopped = false

function setStatus(next, text) {
  state = next
  statusEl.textContent = text
  statusEl.className = `status status--${next}`
  window.parent.postMessage(
    // 远程画面尺寸在 ServerInit 之后才有，父页面据此按比例设置画面框高度
    { type: 'sh-vnc', state, width: rfb ? rfb._fbWidth : 0, height: rfb ? rfb._fbHeight : 0 },
    location.origin,
  )
}

function connect() {
  if (!path) {
    setStatus('failed', '缺少会话地址')
    return
  }
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
  rfb = new RFB(screen, `${scheme}://${location.host}/${path}`, { shared: true, wsProtocols: ['binary'] })
  rfb.background = '#080c12'
  rfb.scaleViewport = true
  // 触屏：显示远程光标位置；轻点不抢焦点，避免手机弹出无用的输入法
  rfb.showDotCursor = coarse
  rfb.focusOnClick = !coarse
  rfb.addEventListener('connect', () => setStatus('connected', '已连接'))
  rfb.addEventListener('disconnect', () => {
    rfb = null
    if (stopped) return
    setStatus('reconnecting', '连接中断，重连中…')
    window.setTimeout(connect, RECONNECT_MS)
  })
  rfb.addEventListener('securityfailure', () => setStatus('failed', '远程桌面拒绝连接'))
  setStatus('connecting', '连接中…')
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
  selectAll() {
    if (!rfb) return false
    rfb.sendKey(KeyTable.XK_Control_L, 'ControlLeft', true)
    rfb.sendKey(keysyms.lookup('a'.codePointAt(0)), 'KeyA')
    rfb.sendKey(KeyTable.XK_Control_L, 'ControlLeft', false)
    return true
  },
}

window.addEventListener('pagehide', () => {
  stopped = true
  if (rfb) rfb.disconnect()
})

connect()
