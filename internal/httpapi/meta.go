package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"net/http"
	"path"
	"strings"

	"goblog/internal/model"
	"goblog/internal/service"
)

// 前端 index.html 用这对注释标出可被服务端替换的头部区域。
// 前端开发服务器（Vite）直接读取 index.html，看到的是标出的默认头部；
// 生产环境由本文件按路由注入真实标题、描述与分享卡片信息。
const (
	metaStart = "<!-- meta:start -->"
	metaEnd   = "<!-- meta:end -->"
)

// pageMeta 是一个页面要注入到 index.html 的头部信息。
type pageMeta struct {
	Title       string
	Description string
	Canonical   string
	Image       string
	Type        string
	NoIndex     bool
	// Missing 表示该地址在服务端已确认不存在（失效的文章链接、未知路径）。
	// 这类请求除不收录外还要返回 404 状态码；页面内容仍由前端渲染提示。
	// 与 NoIndex 区分开：后台是真实存在的页面，只是不该被收录，仍应返回 200。
	Missing bool
}

// missing 判断该地址是否已确认不存在，应返回 404 状态码。
// 与 noindex 区分开：后台是真实存在的页面，只是不该被收录，仍应返回 200；
// 失效的文章链接与未知路径才是真的不存在。
func (m pageMeta) missing() bool {
	return m.Missing
}

// headBlock 渲染为可直接插入 index.html 的标签块。
// 所有取值都来自站点配置或文章字段，但仍统一转义，避免标题里的引号破坏属性。
func (m pageMeta) headBlock() string {
	kind := m.Type
	if kind == "" {
		kind = "website"
	}
	var b strings.Builder
	b.WriteString("\n    <title>")
	b.WriteString(html.EscapeString(m.Title))
	b.WriteString("</title>")

	writeMeta := func(attr, key, value string) {
		if value == "" {
			return
		}
		b.WriteString("\n    ")
		b.WriteString(tag("meta", fmt.Sprintf(`%s="%s" content="%s"`, attr, key, html.EscapeString(value))))
	}

	writeMeta("name", "description", m.Description)
	if m.NoIndex {
		// 不收录的页面（后台、无效文章）不需要分享卡片，少写一批无意义的标签。
		writeMeta("name", "robots", "noindex, nofollow")
		b.WriteString("\n    ")
		return b.String()
	}

	writeMeta("property", "og:type", kind)
	writeMeta("property", "og:title", m.Title)
	writeMeta("property", "og:description", m.Description)
	writeMeta("property", "og:url", m.Canonical)
	writeMeta("property", "og:image", m.Image)
	// 有封面时用大图卡片，否则退到紧凑卡片，避免声明一个永远拿不到图的尺寸。
	card := "summary"
	if m.Image != "" {
		card = "summary_large_image"
	}
	writeMeta("name", "twitter:card", card)
	writeMeta("name", "twitter:title", m.Title)
	writeMeta("name", "twitter:description", m.Description)
	writeMeta("name", "twitter:image", m.Image)

	if m.Canonical != "" {
		b.WriteString("\n    ")
		b.WriteString(tag("link", fmt.Sprintf(`rel="canonical" href="%s"`, html.EscapeString(m.Canonical))))
	}
	b.WriteString("\n    ")
	return b.String()
}

func tag(name, attrs string) string {
	return "<" + name + " " + attrs + " />"
}

// injectMeta 用生成的头部替换 index.html 中 metaStart 与 metaEnd 之间的内容。
// 标记缺失时原样返回：说明内嵌的是旧构建产物，此时保持默认头部而不是拼接出畸形 HTML。
func injectMeta(index []byte, block string) []byte {
	start := bytes.Index(index, []byte(metaStart))
	if start < 0 {
		return index
	}
	rel := bytes.Index(index[start:], []byte(metaEnd))
	if rel < 0 {
		return index
	}
	end := start + rel + len(metaEnd)

	// 标记本身不输出：它只是构建产物里供服务端定位的锚点。
	out := make([]byte, 0, len(index)+len(block))
	out = append(out, index[:start]...)
	out = append(out, block...)
	out = append(out, index[end:]...)
	return out
}

// pageMetaFor 依据请求路径推导页面头部信息。
// 只做读取，不产生副作用：文章页不会因为生成分享卡片而累加阅读量。
func (s *Server) pageMetaFor(r *http.Request) pageMeta {
	clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	base := s.siteBaseURL(r, nil)

	settings, err := s.settings.Get(r.Context())
	if err != nil {
		// 配置读取失败时不阻断页面，交给前端自行提示；这里只保留默认标题。
		return pageMeta{Title: "博客", Canonical: base + "/"}
	}
	siteName := strings.TrimSpace(settings.Title)
	if siteName == "" {
		siteName = "博客"
	}
	description := strings.TrimSpace(settings.Description)
	if description == "" {
		description = strings.TrimSpace(settings.Subtitle)
	}

	switch {
	case clean == "" || clean == "index.html":
		title := siteName
		if subtitle := strings.TrimSpace(settings.Subtitle); subtitle != "" {
			title = siteName + " · " + subtitle
		}
		return pageMeta{
			Title:       title,
			Description: description,
			Canonical:   base + "/",
			Image:       absoluteURL(base, settings.Cover),
		}

	case clean == "posts":
		return pageMeta{
			Title:       "文章 · " + siteName,
			Description: description,
			Canonical:   base + "/posts",
			Image:       absoluteURL(base, settings.Cover),
		}

	case strings.HasPrefix(clean, "posts/"):
		slug := strings.TrimPrefix(clean, "posts/")
		post, err := s.posts.LookupPublished(r.Context(), slug)
		if errors.Is(err, service.ErrNotFound) {
			// 文章不存在时前端会渲染 404 内容，头部给出明确的不收录提示，并返回 404 状态码。
			return pageMeta{
				Title:       "文章不存在 · " + siteName,
				Description: description,
				Canonical:   base + "/posts/" + slug,
				NoIndex:     true,
				Missing:     true,
			}
		}
		if err != nil {
			return pageMeta{Title: siteName, Description: description, Canonical: base + "/" + clean}
		}
		return postPageMeta(base, siteName, post)

	case clean == "archive":
		return pageMeta{
			Title:       "时间归档 · " + siteName,
			Description: description,
			Canonical:   base + "/archive",
			Image:       absoluteURL(base, settings.Cover),
		}

	case clean == "about":
		return pageMeta{
			Title:       "关于 · " + siteName,
			Description: description,
			Canonical:   base + "/about",
			Image:       absoluteURL(base, settings.Cover),
		}

	case clean == "admin" || strings.HasPrefix(clean, "admin/"):
		return pageMeta{
			Title:   "管理后台 · " + siteName,
			NoIndex: true,
		}
	}

	// 前台只有上面这几个路由（与 web/src/App.tsx 一致）。其余地址一律视为不存在：
	// 不标成不存在的话，任意乱写的地址都会返回 200 + 站点标题 + 指向自己的 canonical，
	// 搜索引擎会收录成批软 404，与真实页面抢索引。
	return pageMeta{
		Title:   "页面不存在 · " + siteName,
		NoIndex: true,
		Missing: true,
	}
}

// postPageMeta 把文章字段映射为分享卡片信息。
func postPageMeta(base, siteName string, post *model.Post) pageMeta {
	description := strings.TrimSpace(post.Summary)
	if description == "" {
		description = strings.TrimSpace(post.Title)
	}
	meta := pageMeta{
		Title:       post.Title + " · " + siteName,
		Description: description,
		Canonical:   base + "/posts/" + post.Slug,
		Type:        "article",
	}
	if cover := absoluteURL(base, post.Cover); cover != "" {
		meta.Image = cover
	}
	return meta
}

// absoluteURL 把站内相对路径补成完整地址，分享卡片要求绝对 URL。
func absoluteURL(base, raw string) string {
	value := strings.TrimSpace(raw)
	switch {
	case value == "":
		return ""
	case strings.HasPrefix(value, "http://"), strings.HasPrefix(value, "https://"):
		return value
	case strings.HasPrefix(value, "/"):
		return strings.TrimSuffix(base, "/") + value
	default:
		return strings.TrimSuffix(base, "/") + "/" + value
	}
}
