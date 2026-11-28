import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import {
  AppstoreOutlined,
  ClockCircleOutlined,
  FileTextOutlined,
  HomeOutlined,
  InfoCircleOutlined,
  MoonOutlined,
  SearchOutlined,
  SunOutlined,
  TagsOutlined,
} from '@ant-design/icons'
import { useNavigate } from 'react-router-dom'
import { api } from '../api/client'
import type { PostSummary } from '../api/types'
import { useSite } from '../context/SiteContext'
import { useTheme } from '../context/ThemeContext'

interface Command {
  id: string
  label: string
  hint: string
  icon: React.ReactNode
  /** 分组标题：导航 / 文章 / 标签 / 主题 */
  group: string
  run: () => void
}

const SEARCH_DEBOUNCE = 180

/** matchScore 给命令做简单的模糊匹配：前缀命中优先，其次包含。 */
function matches(label: string, query: string): boolean {
  return label.toLowerCase().includes(query.toLowerCase())
}

/**
 * CommandPalette 是 ⌘K / Ctrl+K 唤出的命令面板：
 * 搜索文章、跳到主要页面、按标签筛选、切换昼夜。
 * 数据全部走已有的公开接口，不新增后端契约。
 */
export function CommandPalette({ open, onClose }: { open: boolean; onClose: () => void }) {
  const navigate = useNavigate()
  const { site } = useSite()
  const { mode, setPreference } = useTheme()
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const [posts, setPosts] = useState<PostSummary[]>([])
  const [loading, setLoading] = useState(false)
  const inputRef = useRef<HTMLInputElement | null>(null)
  const listRef = useRef<HTMLDivElement | null>(null)

  // 每次打开都从干净状态开始，避免上次的关键词影响这一次。
  useEffect(() => {
    if (!open) {
      return
    }
    setQuery('')
    setActive(0)
    setPosts([])
  }, [open])

  // 输入框在面板挂载时直接聚焦：不依赖定时器，从任何页面唤出都能立即输入。
  const focusInput = useCallback((node: HTMLInputElement | null) => {
    inputRef.current = node
    node?.focus()
  }, [])

  // Esc 关闭监听挂在 window 上：焦点不在面板内（如刚用快捷键唤出）时也能关闭。
  useEffect(() => {
    if (!open) {
      return
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault()
        onClose()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [open, onClose])

  // 面板打开期间锁住背景滚动，避免滚轮滚动穿透到下面的页面。
  useEffect(() => {
    if (!open) {
      return
    }
    const previous = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      document.body.style.overflow = previous
    }
  }, [open])

  // Tab 在面板内部循环：面板是模态的，焦点不应该跑到背后的页面上。
  const onPanelKeyDown = useCallback((event: React.KeyboardEvent) => {
    if (event.key !== 'Tab') {
      return
    }
    const panel = event.currentTarget as HTMLElement
    const focusables = panel.querySelectorAll<HTMLElement>('input, button')
    if (focusables.length === 0) {
      return
    }
    const first = focusables[0]
    const last = focusables[focusables.length - 1]
    const active = document.activeElement
    if (event.shiftKey && active === first) {
      event.preventDefault()
      last.focus()
    } else if (!event.shiftKey && active === last) {
      event.preventDefault()
      first.focus()
    }
  }, [])

  // 关键词变化后防抖请求文章，输入为空时不发请求。
  useEffect(() => {
    const keyword = query.trim()
    if (!open || keyword === '') {
      setPosts([])
      setLoading(false)
      return
    }
    const controller = new AbortController()
    setLoading(true)
    const timer = window.setTimeout(() => {
      api
        .listPosts({ page: 1, pageSize: 6, q: keyword }, controller.signal)
        .then((result) => {
          if (!controller.signal.aborted) {
            setPosts(result.items)
          }
        })
        .catch(() => {
          // 搜索失败不打断面板，保留导航命令可用。
          if (!controller.signal.aborted) {
            setPosts([])
          }
        })
        .finally(() => {
          if (!controller.signal.aborted) {
            setLoading(false)
          }
        })
    }, SEARCH_DEBOUNCE)

    return () => {
      controller.abort()
      window.clearTimeout(timer)
    }
  }, [open, query])

  const go = useCallback(
    (path: string) => {
      onClose()
      navigate(path)
    },
    [navigate, onClose],
  )

  const commands = useMemo<Command[]>(() => {
    const items: Command[] = [
      {
        id: 'home',
        label: '首页',
        hint: '回到站首',
        icon: <HomeOutlined />,
        group: '导航',
        run: () => go('/'),
      },
      {
        id: 'posts',
        label: '全部文章',
        hint: '浏览与搜索',
        icon: <FileTextOutlined />,
        group: '导航',
        run: () => go('/posts'),
      },
      {
        id: 'archive',
        label: '时间归档',
        hint: '按月份阅读',
        icon: <ClockCircleOutlined />,
        group: '导航',
        run: () => go('/archive'),
      },
      {
        id: 'about',
        label: '关于',
        hint: '本站与作者',
        icon: <InfoCircleOutlined />,
        group: '导航',
        run: () => go('/about'),
      },
      {
        id: 'admin',
        label: '管理后台',
        hint: '写作与设置',
        icon: <AppstoreOutlined />,
        group: '导航',
        run: () => go('/admin'),
      },
      {
        id: 'theme',
        label: mode === 'day' ? '切换到夜色' : '切换到昼光',
        hint: '换一套纸色',
        icon: mode === 'day' ? <MoonOutlined /> : <SunOutlined />,
        group: '主题',
        run: () => {
          setPreference(mode === 'day' ? 'night' : 'day')
          onClose()
        },
      },
    ]

    for (const tag of site?.tags.slice(0, 6) ?? []) {
      items.push({
        id: `tag-${tag.name}`,
        label: `标签：${tag.name}`,
        hint: `${tag.count} 篇`,
        icon: <TagsOutlined />,
        group: '标签',
        run: () => go(`/posts?tag=${encodeURIComponent(tag.name)}`),
      })
    }

    for (const category of site?.categories.slice(0, 6) ?? []) {
      items.push({
        id: `category-${category.name}`,
        label: `分类：${category.name}`,
        hint: `${category.count} 篇`,
        icon: <TagsOutlined />,
        group: '标签',
        run: () => go(`/posts?category=${encodeURIComponent(category.name)}`),
      })
    }

    for (const post of posts) {
      items.push({
        id: `post-${post.id}`,
        label: post.title,
        hint: post.summary || '文章',
        icon: <FileTextOutlined />,
        group: '文章',
        run: () => go(`/posts/${post.slug}`),
      })
    }

    if (query.trim()) {
      const keyword = query.trim()
      items.unshift({
        id: 'search',
        label: `搜索「${keyword}」`,
        hint: '在全部文章中查找',
        icon: <SearchOutlined />,
        group: '导航',
        run: () => go(`/posts?q=${encodeURIComponent(keyword)}`),
      })
    }

    return items
  }, [go, mode, onClose, posts, query, setPreference, site?.categories, site?.tags])

  const visible = useMemo(() => {
    const keyword = query.trim()
    if (!keyword) {
      return commands
    }
    // 搜索命令与匹配到的文章始终保留，避免关键词一输就让结果列表抖动。
    return commands.filter(
      (command) =>
        command.group === '文章' || command.id === 'search' || matches(command.label, keyword),
    )
  }, [commands, query])

  // 结果数量变化时把选中项收回到有效范围。
  useEffect(() => {
    setActive((index) => (index >= visible.length ? 0 : index))
  }, [visible.length])

  // 让选中项始终保持可见，键盘导航不会跑到可视区域外。
  useEffect(() => {
    const node = listRef.current?.querySelector<HTMLElement>('[data-active="true"]')
    node?.scrollIntoView({ block: 'nearest' })
  }, [active, visible.length])

  const onKeyDown = useCallback(
    (event: React.KeyboardEvent) => {
      if (event.key === 'Tab') {
        onPanelKeyDown(event)
        return
      }
      if (event.key === 'ArrowDown') {
        event.preventDefault()
        setActive((index) => (visible.length === 0 ? 0 : (index + 1) % visible.length))
        return
      }
      if (event.key === 'ArrowUp') {
        event.preventDefault()
        setActive((index) => (visible.length === 0 ? 0 : (index - 1 + visible.length) % visible.length))
        return
      }
      if (event.key === 'Enter') {
        event.preventDefault()
        visible[active]?.run()
        return
      }
      if (event.key === 'Escape') {
        event.preventDefault()
        onClose()
        return
      }
    },
    [active, onClose, onPanelKeyDown, visible],
  )

  if (!open) {
    return null
  }

  let lastGroup = ''

  return createPortal(
    <div className="command-palette" role="presentation" onMouseDown={onClose}>
      <div
        className="command-palette__panel"
        role="dialog"
        aria-modal="true"
        aria-label="命令面板"
        onMouseDown={(event) => event.stopPropagation()}
        onKeyDown={onKeyDown}
      >
        <div className="command-palette__search">
          <SearchOutlined className="command-palette__search-icon" />
          <input
            ref={focusInput}
            className="command-palette__input"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder="搜索文章、跳转页面…"
            aria-label="搜索文章或跳转页面"
            autoComplete="off"
            spellCheck={false}
          />
          <kbd className="command-palette__kbd">Esc</kbd>
        </div>

        <div className="command-palette__list" ref={listRef} role="listbox" aria-label="命令列表">
          {visible.length === 0 && (
            <div className="command-palette__empty">
              {loading ? '正在检索…' : '没有找到匹配项，换个关键词试试。'}
            </div>
          )}
          {visible.map((command, index) => {
            const showGroup = command.group !== lastGroup
            lastGroup = command.group
            return (
              <div key={command.id}>
                {showGroup && <div className="command-palette__group">{command.group}</div>}
                <button
                  type="button"
                  role="option"
                  aria-selected={index === active}
                  data-active={index === active}
                  className={`command-palette__item${index === active ? ' command-palette__item--active' : ''}`}
                  onMouseMove={() => setActive(index)}
                  onClick={() => command.run()}
                >
                  <span className="command-palette__icon">{command.icon}</span>
                  <span className="command-palette__label">{command.label}</span>
                  <span className="command-palette__hint">{command.hint}</span>
                </button>
              </div>
            )
          })}
        </div>

        <div className="command-palette__footer">
          <span>
            <kbd className="command-palette__kbd">↑</kbd>
            <kbd className="command-palette__kbd">↓</kbd> 选择
          </span>
          <span>
            <kbd className="command-palette__kbd">↵</kbd> 打开
          </span>
          <span>
            <kbd className="command-palette__kbd">Esc</kbd> 关闭
          </span>
        </div>
      </div>
    </div>,
    document.body,
  )
}
