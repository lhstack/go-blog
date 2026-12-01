package httpapi

import (
	"strings"
	"testing"
)

// 这些是纯函数级测试：不依赖前端构建产物，因此新克隆的仓库（dist 只有占位文件）
// 也能完整验证头部注入逻辑。路由级验证见 api_test.go 中的集成用例。

const fixtureIndex = `<!doctype html>
<html lang="zh-CN">
  <head>
    <meta charset="UTF-8" />
<!-- meta:start -->
    <title>博客</title>
<!-- meta:end -->
  </head>
  <body><div id="root"></div></body>
</html>`

func TestInjectMetaReplacesMarkerRegion(t *testing.T) {
	block := pageMeta{Title: "新标题", Description: "新描述", Canonical: "https://example.com/x"}.headBlock()
	out := string(injectMeta([]byte(fixtureIndex), block))

	if !strings.Contains(out, "<title>新标题</title>") {
		t.Errorf("应注入新标题，实际: %s", out)
	}
	if strings.Contains(out, "<title>博客</title>") {
		t.Errorf("默认标题应被替换: %s", out)
	}
	if strings.Contains(out, "meta:start") || strings.Contains(out, "meta:end") {
		t.Errorf("注入标记不应出现在输出中: %s", out)
	}
	// 标记之外的原有内容必须保留。
	if !strings.Contains(out, `<div id="root"></div>`) || !strings.Contains(out, "UTF-8") {
		t.Errorf("标记外的内容被破坏: %s", out)
	}
}

func TestInjectMetaLeavesIndexUntouchedWithoutMarkers(t *testing.T) {
	raw := []byte("<!doctype html><html><head><title>x</title></head></html>")
	out := string(injectMeta(raw, pageMeta{Title: "新标题"}.headBlock()))

	if out != string(raw) {
		t.Errorf("缺少标记时应原样返回，实际: %s", out)
	}
}

// TestInjectMetaLeavesSingleDescription 锁住一个真实踩过的坑：
// index.html 若在标记之外再写一个静态 description，注入后会同时存在两个同名标签，
// 爬虫只取第一个，注入的文章描述就被忽略。构建产物里必须只有一个。
func TestInjectMetaLeavesSingleDescription(t *testing.T) {
	index := `<!doctype html><html><head>
<!-- meta:start -->
<title>博客</title>
<meta name="description" content="默认描述" />
<!-- meta:end -->
</head></html>`

	block := pageMeta{Title: "文章标题", Description: "文章描述"}.headBlock()
	out := string(injectMeta([]byte(index), block))

	if n := strings.Count(out, `name="description"`); n != 1 {
		t.Fatalf("description 应只有一个，实际 %d 个: %s", n, out)
	}
	if !strings.Contains(out, `content="文章描述"`) {
		t.Errorf("应注入文章描述: %s", out)
	}
	if strings.Contains(out, "默认描述") {
		t.Errorf("默认描述应被替换: %s", out)
	}
}

func TestHeadBlockEscapesValues(t *testing.T) {
	block := pageMeta{
		Title:       `He said "hi" & <bye>`,
		Description: `描述 "引号" & <标签>`,
		Canonical:   `https://example.com/?a=1&b="2"`,
	}.headBlock()

	if strings.Contains(block, `<bye>`) {
		t.Errorf("标题中的尖括号未转义: %s", block)
	}
	if !strings.Contains(block, "&amp;") {
		t.Errorf("& 未转义: %s", block)
	}
	// 属性值里的引号必须转义，否则会截断属性并注入新属性。
	if strings.Contains(block, `content="描述 "引号"`) {
		t.Errorf("属性中的引号未转义: %s", block)
	}
}

func TestHeadBlockNoIndexOmitsShareTags(t *testing.T) {
	block := pageMeta{Title: "管理后台", NoIndex: true}.headBlock()

	if !strings.Contains(block, `content="noindex, nofollow"`) {
		t.Errorf("缺少 noindex: %s", block)
	}
	for _, absent := range []string{"og:", "twitter:", `rel="canonical"`} {
		if strings.Contains(block, absent) {
			t.Errorf("不收录页面不应包含 %q: %s", absent, block)
		}
	}
}

func TestHeadBlockHonoursImageAndType(t *testing.T) {
	withImage := pageMeta{Title: "t", Image: "https://example.com/a.png", Type: "article"}.headBlock()
	if !strings.Contains(withImage, `content="summary_large_image"`) {
		t.Errorf("有封面时应声明大图卡片: %s", withImage)
	}
	if !strings.Contains(withImage, `property="og:type" content="article"`) {
		t.Errorf("文章页应声明 og:type=article: %s", withImage)
	}

	withoutImage := pageMeta{Title: "t"}.headBlock()
	if !strings.Contains(withoutImage, `name="twitter:card" content="summary"`) {
		t.Errorf("无封面时应退到紧凑卡片: %s", withoutImage)
	}
}

func TestAbsoluteURL(t *testing.T) {
	cases := []struct {
		base, raw, want string
	}{
		{"https://example.com", "", ""},
		{"https://example.com", "https://cdn.example.com/a.png", "https://cdn.example.com/a.png"},
		{"https://example.com", "/uploads/a.png", "https://example.com/uploads/a.png"},
		{"https://example.com/", "uploads/a.png", "https://example.com/uploads/a.png"},
	}
	for _, tc := range cases {
		if got := absoluteURL(tc.base, tc.raw); got != tc.want {
			t.Errorf("absoluteURL(%q, %q) = %q，期望 %q", tc.base, tc.raw, got, tc.want)
		}
	}
}
