import { useNavigate } from 'react-router-dom'
import { SiteFooter } from './SiteFooter'
import { SiteHeader } from './SiteHeader'
import { AtmosphereDock } from './AtmosphereDock'
import { BackToTop } from './BackToTop'
import { ReadingProgress } from './ReadingProgress'
import { ScrollToTop } from './ScrollToTop'
import { CommandPalette } from './CommandPalette'
import { useCommandPaletteShortcut, useNavigationShortcuts } from '../lib/shortcuts'

// PublicLayout 提供带页头页脚、阅读进度与逍遥浮坞的页面骨架。
// 命令面板与键盘导航挂在这里，前台任何页面都能唤出。
export function PublicLayout({ children }: { children: React.ReactNode }) {
  const navigate = useNavigate()
  const palette = useCommandPaletteShortcut()
  useNavigationShortcuts({
    h: () => navigate('/'),
    p: () => navigate('/posts'),
    a: () => navigate('/archive'),
    f: () => navigate('/about'),
  })

  return (
    <div className="app-shell">
      <ScrollToTop />
      <ReadingProgress />
      <SiteHeader onOpenPalette={palette.openPalette} />
      <main className="app-main">{children}</main>
      <SiteFooter />
      <BackToTop />
      <AtmosphereDock />
      <CommandPalette open={palette.open} onClose={palette.closePalette} />
    </div>
  )
}
