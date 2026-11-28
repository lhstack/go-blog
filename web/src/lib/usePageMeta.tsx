import { createContext, useCallback, useContext, useEffect, useMemo, useState } from 'react'
import { useLocation } from 'react-router-dom'
import { useSite } from '../context/SiteContext'
import { applyPageMeta, defaultMetaFor, type PageMeta } from './meta'

/** 覆盖值带上声明它的路径，切页时不会被上一页的声明带偏。 */
interface Override {
  path: string
  meta: PageMeta
}

interface PageMetaContextValue {
  override: Override | null
  setOverride: (override: Override | null) => void
}

/**
 * mergeMeta 把页面声明叠加到路径默认值上。
 * 空字符串视为“未声明”：文章没有摘要时不应把站点描述清空，否则分享卡片会丢掉描述。
 */
function mergeMeta(base: PageMeta, own: PageMeta): PageMeta {
  const merged = { ...base, ...own }
  if (!own.description) {
    merged.description = base.description
  }
  if (!own.image) {
    merged.image = base.image
  }
  return merged
}

const PageMetaContext = createContext<PageMetaContextValue>({
  override: null,
  setOverride: () => undefined,
})

/**
 * PageMetaProvider 汇总页面头部信息并写入 document。
 *
 * 进程内只有这一处写 document.title 与 meta：页面组件通过 usePageMeta 声明自己的
 * 标题与摘要，其余路由按路径推导默认值。覆盖值记录它声明的路径，
 * 这样切换路由时不会短暂沿用上一页的标题。
 */
export function PageMetaProvider({ children }: { children: React.ReactNode }) {
  const { site } = useSite()
  const { pathname } = useLocation()
  const [override, setOverride] = useState<Override | null>(null)

  useEffect(() => {
    const own = override && override.path === pathname ? override.meta : null
    const fallback = defaultMetaFor(pathname, site)
    applyPageMeta(own ? mergeMeta(fallback, own) : fallback)
  }, [pathname, site, override])

  const value = useMemo(() => ({ override, setOverride }), [override])
  return <PageMetaContext.Provider value={value}>{children}</PageMetaContext.Provider>
}

/**
 * usePageMeta 声明当前页面的头部信息。
 *
 * 传入的字段覆盖按路径推导的默认值；组件卸载时自动撤销。
 * 依赖用序列化结果而非对象引用，调用方可以放心传内联对象。
 */
export function usePageMeta(meta?: PageMeta): void {
  const { pathname } = useLocation()
  const { setOverride } = useContext(PageMetaContext)
  const key = meta ? JSON.stringify(meta) : ''

  const apply = useCallback(() => {
    setOverride(key ? { path: pathname, meta: JSON.parse(key) as PageMeta } : null)
  }, [key, pathname, setOverride])

  useEffect(() => {
    apply()
    return () => setOverride(null)
  }, [apply, setOverride])
}
