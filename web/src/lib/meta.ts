import type { SiteInfo } from '../api/types'

/**
 * 页面头部信息。生产环境由后端按路由注入（internal/httpapi/meta.go），
 * 这里负责 SPA 内跳转时的同步——两者规则保持一致，避免前进后退后头部残留上一页的信息。
 */
export interface PageMeta {
  title: string
  description?: string
  image?: string
  url?: string
  /** og:type，文章详情用 article，其余页面用 website。 */
  type?: string
  /** 后台与不存在的文章不收录。 */
  noIndex?: boolean
}

/** absoluteURL 把站内相对路径补成绝对地址，分享卡片要求绝对 URL。 */
export function absoluteURL(raw: string | undefined): string {
  const value = (raw ?? '').trim()
  if (!value) {
    return ''
  }
  if (/^https?:\/\//i.test(value)) {
    return value
  }
  const origin = window.location.origin
  return value.startsWith('/') ? `${origin}${value}` : `${origin}/${value}`
}

function upsert(selector: string, create: () => HTMLElement, apply: (el: HTMLElement) => void) {
  let element = document.head.querySelector<HTMLElement>(selector)
  if (!element) {
    element = create()
    document.head.appendChild(element)
  }
  apply(element)
}

function setMetaByName(name: string, content: string) {
  if (!content) {
    document.head.querySelector(`meta[name="${name}"]`)?.remove()
    return
  }
  upsert(
    `meta[name="${name}"]`,
    () => {
      const meta = document.createElement('meta')
      meta.setAttribute('name', name)
      return meta
    },
    (el) => el.setAttribute('content', content),
  )
}

function setMetaByProperty(property: string, content: string) {
  if (!content) {
    document.head.querySelector(`meta[property="${property}"]`)?.remove()
    return
  }
  upsert(
    `meta[property="${property}"]`,
    () => {
      const meta = document.createElement('meta')
      meta.setAttribute('property', property)
      return meta
    },
    (el) => el.setAttribute('content', content),
  )
}

/** applyPageMeta 把页面信息写入 document，重复调用是幂等的。 */
export function applyPageMeta(meta: PageMeta): void {
  document.title = meta.title

  const description = meta.description ?? ''
  const image = absoluteURL(meta.image)
  const url = meta.url ?? window.location.href

  setMetaByName('description', description)

  // 不收录的页面（后台、失效文章）只保留标题、描述与 robots，不写分享卡片。
  if (meta.noIndex) {
    setMetaByName('robots', 'noindex, nofollow')
    for (const key of ['twitter:card', 'twitter:title', 'twitter:description', 'twitter:image']) {
      setMetaByName(key, '')
    }
    for (const key of ['og:type', 'og:title', 'og:description', 'og:image', 'og:url']) {
      setMetaByProperty(key, '')
    }
    document.head.querySelector('link[rel="canonical"]')?.remove()
    return
  }

  setMetaByName('robots', '')
  // 有封面时用大图卡片，否则退到紧凑卡片，与后端 headBlock 的规则一致。
  setMetaByName('twitter:card', image ? 'summary_large_image' : 'summary')
  setMetaByName('twitter:title', meta.title)
  setMetaByName('twitter:description', description)
  setMetaByName('twitter:image', image)

  setMetaByProperty('og:type', meta.type ?? 'website')
  setMetaByProperty('og:title', meta.title)
  setMetaByProperty('og:description', description)
  setMetaByProperty('og:image', image)
  setMetaByProperty('og:url', url)

  upsert(
    'link[rel="canonical"]',
    () => {
      const link = document.createElement('link')
      link.setAttribute('rel', 'canonical')
      return link
    },
    (el) => el.setAttribute('href', url),
  )
}

/** siteDescription 在描述缺省时退回副标题，再退回一句通用说明。 */
function siteDescription(site: SiteInfo | null): string {
  const settings = site?.settings
  return (
    (settings?.description ?? '').trim() ||
    (settings?.subtitle ?? '').trim() ||
    '一个自托管的个人博客。'
  )
}

/**
 * defaultMetaFor 为路径推导默认头部，规则与后端 meta.go 一一对应。
 * 文章详情页会用 usePageMeta 覆盖成文章自身的标题与摘要。
 */
export function defaultMetaFor(pathname: string, site: SiteInfo | null): PageMeta {
  const settings = site?.settings
  const siteName = (settings?.title ?? '').trim() || '博客'
  const subtitle = (settings?.subtitle ?? '').trim()
  const description = siteDescription(site)
  const origin = window.location.origin
  const clean = pathname.replace(/\/+$/, '')

  const withSite = (label: string) => `${label} · ${siteName}`

  if (clean === '') {
    return {
      title: subtitle ? `${siteName} · ${subtitle}` : siteName,
      description,
      image: settings?.cover,
      url: `${origin}/`,
    }
  }
  if (clean === '/posts') {
    return { title: withSite('文章'), description, image: settings?.cover, url: `${origin}/posts` }
  }
  if (clean === '/archive') {
    return { title: withSite('时间归档'), description, image: settings?.cover, url: `${origin}/archive` }
  }
  if (clean === '/about') {
    return { title: withSite('关于'), description, image: settings?.cover, url: `${origin}/about` }
  }
  if (clean.startsWith('/admin')) {
    return { title: withSite('管理后台'), noIndex: true }
  }
  // 文章页与 404 会由页面组件调用 usePageMeta 覆盖，这里先给出站点级兜底。
  return { title: siteName, description, image: settings?.cover, url: `${origin}${pathname}` }
}
