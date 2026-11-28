import { useCallback, useEffect, useRef, useState } from 'react'

/** 输入类元素内的按键不应该触发全局快捷键。 */
function isTypingTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) {
    return false
  }
  if (target.isContentEditable) {
    return true
  }
  const tag = target.tagName
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT'
}

/** isMac 用于在提示里显示 ⌘ 还是 Ctrl。 */
export function isMac(): boolean {
  return typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
}

export const paletteShortcutHint = isMac() ? '⌘ K' : 'Ctrl K'

/**
 * useCommandPaletteShortcut 注册命令面板的全局开关。
 * 除 ⌘K / CtrlK 外，也用 `/` 打开并把焦点放在搜索框，
 * 但 `/` 只在没有输入焦点时生效，避免打断正常输入。
 */
export function useCommandPaletteShortcut() {
  const [open, setOpen] = useState(false)
  const openPalette = useCallback(() => setOpen(true), [])
  const closePalette = useCallback(() => setOpen(false), [])
  const togglePalette = useCallback(() => setOpen((value) => !value), [])

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        togglePalette()
        return
      }
      if (event.key === '/' && !isTypingTarget(event.target) && !event.metaKey && !event.ctrlKey) {
        event.preventDefault()
        openPalette()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [openPalette, togglePalette])

  return { open, openPalette, closePalette }
}

/** 连续按键（如 g h）的等待窗口。 */
const SEQUENCE_TIMEOUT = 1200

/**
 * useNavigationShortcuts 提供 g + 字母 的跳转快捷键：
 * g h 首页、g p 文章、g a 归档、g f 关于。
 * 只在非输入状态下生效；按下 g 后若超时未接第二键则作废。
 */
export function useNavigationShortcuts(handlers: Record<string, () => void>) {
  const handlersRef = useRef(handlers)
  handlersRef.current = handlers
  const [armed, setArmed] = useState(false)

  useEffect(() => {
    if (!armed) {
      return
    }
    const timer = window.setTimeout(() => setArmed(false), SEQUENCE_TIMEOUT)
    return () => window.clearTimeout(timer)
  }, [armed])

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.metaKey || event.ctrlKey || event.altKey || isTypingTarget(event.target)) {
        return
      }
      const key = event.key.toLowerCase()

      if (!armed) {
        if (key === 'g') {
          setArmed(true)
        }
        return
      }

      setArmed(false)
      const handler = handlersRef.current[key]
      if (handler) {
        event.preventDefault()
        handler()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [armed])

  return { armed }
}
