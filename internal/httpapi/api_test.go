package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"goblog/internal/database"
	"goblog/internal/httpapi"
	"goblog/internal/markdown"
	"goblog/internal/model"
	"goblog/internal/service"
	"goblog/internal/store"
	"goblog/internal/webassets"
)

// testApp 是测试用的完整服务实例，包含真实 SQLite 文件与 HTTP 处理器。
type testApp struct {
	server *httptest.Server
	token  string
	// hasAssets 表示内嵌的前端产物存在（仓库里只提交占位文件，新克隆默认没有）。
	// 依赖真实 index.html 的用例据此跳过，而不是伪装通过。
	hasAssets bool
}

const markerStart = "<!-- meta:start -->"

// hasBuiltIndex 判断内嵌产物里是否有真正的前端构建结果。
func hasBuiltIndex() bool {
	data, err := fs.ReadFile(webassets.FS(), "index.html")
	if err != nil {
		return false
	}
	return bytes.Contains(data, []byte(markerStart))
}

func newTestApp(t *testing.T) *testApp {
	t.Helper()
	return newTestAppWith(t, nil)
}

// newTestAppWith 允许用例在注入前调整依赖，例如替换健康检查的探测函数。
func newTestAppWith(t *testing.T, mutate func(*httpapi.Dependencies)) *testApp {
	t.Helper()

	dir := t.TempDir()
	db, err := database.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	repo := store.New(db)
	auth := service.NewAuthService(repo.User, []byte("test-secret-key-for-integration"), time.Hour, "admin", "admin123")
	if _, err := auth.EnsureAdmin(t.Context()); err != nil {
		t.Fatalf("初始化管理员: %v", err)
	}
	settings := service.NewSettingsService(repo.Conf)
	posts := service.NewPostService(repo.Post, repo.Tag, markdown.New())
	comments := service.NewCommentService(repo.Cmt, repo.Post, settings)
	media := service.NewMediaService(t.TempDir())

	deps := httpapi.Dependencies{
		Auth:     auth,
		Posts:    posts,
		Comments: comments,
		Settings: settings,
		Media:    media,
		Assets:   webassets.Handler(),
		AssetFS:  webassets.FS(),
		Ping:     db.PingContext,
	}
	if mutate != nil {
		mutate(&deps)
	}

	handler := httpapi.New(deps).Handler("", dir)

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	app := &testApp{server: server, hasAssets: hasBuiltIndex()}
	app.token = app.login(t, "admin", "admin123")
	return app
}

func (a *testApp) request(t *testing.T, method, path string, body any) *http.Response {
	t.Helper()

	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体: %v", err)
		}
		reader = bytes.NewReader(payload)
	}

	req, err := http.NewRequestWithContext(t.Context(), method, a.server.URL+path, reader)
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.token != "" && path != "/api/auth/login" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}

	resp, err := a.server.Client().Do(req)
	if err != nil {
		t.Fatalf("发送请求: %v", err)
	}
	return resp
}

func (a *testApp) login(t *testing.T, username, password string) string {
	t.Helper()

	resp := a.request(t, http.MethodPost, "/api/auth/login", map[string]string{
		"username": username,
		"password": password,
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("登录失败，状态码 %d", resp.StatusCode)
	}

	var session struct {
		Token string `json:"token"`
	}
	decode(t, resp, &session)
	return session.Token
}

func decode(t *testing.T, resp *http.Response, target any) {
	t.Helper()
	if err := json.NewDecoder(resp.Body).Decode(target); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
}

func expectStatus(t *testing.T, resp *http.Response, want int) {
	t.Helper()
	if resp.StatusCode != want {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("状态码期望 %d，实际 %d，响应 %s", want, resp.StatusCode, string(body))
	}
}

func createPost(t *testing.T, app *testApp, input model.PostInput) model.Post {
	t.Helper()

	resp := app.request(t, http.MethodPost, "/api/admin/posts", input)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusCreated)

	var post model.Post
	decode(t, resp, &post)
	return post
}

func TestHealthAndSiteInfo(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodGet, "/api/health", nil)
	expectStatus(t, resp, http.StatusOK)
	var health map[string]string
	decode(t, resp, &health)
	resp.Body.Close()
	if health["status"] != "ok" {
		t.Errorf("health 应报告 ok，实际 %v", health)
	}
	if health["database"] != "ok" {
		t.Errorf("health 应报告数据库可用，实际 %v", health)
	}

	resp = app.request(t, http.MethodGet, "/api/site", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	var site struct {
		Settings model.Settings `json:"settings"`
		Tags     []model.Tag    `json:"tags"`
	}
	decode(t, resp, &site)
	if site.Settings.Title == "" {
		t.Error("站点标题不应为空")
	}
	if !site.Settings.CommentNeed {
		t.Error("默认应开启评论审核")
	}
}

// TestHealthReportsDatabaseFailure 验证数据库不可用时探活返回 503，
// 而不是无论如何都报 ok（否则编排器无法据此重启或摘流量）。
func TestHealthReportsDatabaseFailure(t *testing.T) {
	app := newTestAppWith(t, func(deps *httpapi.Dependencies) {
		deps.Ping = func(context.Context) error { return errors.New("数据库已关闭") }
	})

	resp := app.request(t, http.MethodGet, "/api/health", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusServiceUnavailable)

	var health map[string]string
	decode(t, resp, &health)
	if health["status"] != "degraded" {
		t.Errorf("应报告 degraded，实际 %v", health)
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "wrong-password",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusUnauthorized)
}

// TestLoginRateLimitedAfterRepeatedFailures 验证连续失败后返回 429 并带 Retry-After。
// 注意：每个用例都是独立的 Server 实例，因此这里的失败次数从 0 开始计。
func TestLoginRateLimitedAfterRepeatedFailures(t *testing.T) {
	app := newTestApp(t)

	const attempts = 10 // 与 ratelimit.go 的 loginFailLimit 一致
	for i := 0; i < attempts; i++ {
		resp := app.request(t, http.MethodPost, "/api/auth/login", map[string]string{
			"username": "admin",
			"password": "wrong-password",
		})
		expectStatus(t, resp, http.StatusUnauthorized)
		resp.Body.Close()
	}

	// 达到上限后，即使密码正确也应被拦下。
	resp := app.request(t, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "admin123",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusTooManyRequests)
	if retry := resp.Header.Get("Retry-After"); retry == "" {
		t.Error("429 应带 Retry-After 头")
	}
}

func TestAdminRequiresToken(t *testing.T) {
	app := newTestApp(t)
	app.token = ""

	resp := app.request(t, http.MethodGet, "/api/admin/posts", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusUnauthorized)
}

func TestCreatePostPublishesAndAppearsPublicly(t *testing.T) {
	app := newTestApp(t)

	post := createPost(t, app, model.PostInput{
		Title:    "第一篇：Go 与 SQLite",
		Content:  "# 你好\n\n正文内容。\n\n```go\nfmt.Println(\"hi\")\n```",
		Status:   model.PostPublished,
		Tags:     []string{"Go", "SQLite", "go"},
		Category: "技术",
	})

	if post.Slug != "go-sqlite" && !strings.HasPrefix(post.Slug, "post-") {
		t.Errorf("期望由标题生成别名，实际 %q", post.Slug)
	}
	if len(post.Tags) != 2 {
		t.Errorf("重复标签应去重，实际 %v", post.Tags)
	}
	if post.PublishedAt == nil {
		t.Fatal("发布文章应设置发布时间")
	}
	if !strings.Contains(post.ContentHTML, "<h1") {
		t.Errorf("正文应已渲染为 HTML，实际 %q", post.ContentHTML)
	}

	resp := app.request(t, http.MethodGet, "/api/posts", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	var list model.PageResult[model.PostSummary]
	decode(t, resp, &list)
	if list.Total != 1 || len(list.Items) != 1 {
		t.Fatalf("公开列表应包含 1 篇，实际 %d", list.Total)
	}

	resp = app.request(t, http.MethodGet, "/api/posts/"+post.Slug, nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	var detail model.PostDetail
	decode(t, resp, &detail)
	if detail.Post.Views != 1 {
		t.Errorf("首次访问后阅读量应为 1，实际 %d", detail.Post.Views)
	}
}

func TestDraftIsInvisibleToPublic(t *testing.T) {
	app := newTestApp(t)

	post := createPost(t, app, model.PostInput{
		Title:   "草稿文章",
		Content: "尚未完成的正文",
		Status:  model.PostDraft,
	})
	if post.PublishedAt != nil {
		t.Error("草稿不应有发布时间")
	}

	resp := app.request(t, http.MethodGet, "/api/posts/"+post.Slug, nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusNotFound)

	resp = app.request(t, http.MethodGet, "/api/posts", nil)
	defer resp.Body.Close()

	var list model.PageResult[model.PostSummary]
	decode(t, resp, &list)
	if list.Total != 0 {
		t.Errorf("公开列表不应包含草稿，实际 %d 篇", list.Total)
	}

	// 管理端仍应可见，便于继续编辑。
	resp = app.request(t, http.MethodGet, "/api/admin/posts", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	var adminList model.PageResult[model.PostSummary]
	decode(t, resp, &adminList)
	if adminList.Total != 1 {
		t.Errorf("管理列表应包含草稿，实际 %d 篇", adminList.Total)
	}
}

func TestPostValidationErrors(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodPost, "/api/admin/posts", model.PostInput{
		Title:   "",
		Content: "",
		Status:  "unknown",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusBadRequest)

	var body struct {
		Message string            `json:"message"`
		Fields  map[string]string `json:"fields"`
	}
	decode(t, resp, &body)
	for _, field := range []string{"title", "contentMd", "status"} {
		if body.Fields[field] == "" {
			t.Errorf("缺少字段 %q 的错误提示，实际 %v", field, body.Fields)
		}
	}
}

func TestSlugConflictIsRejected(t *testing.T) {
	app := newTestApp(t)

	createPost(t, app, model.PostInput{
		Title:   "第一篇文章",
		Slug:    "fixed-slug",
		Content: "正文",
		Status:  model.PostPublished,
	})

	resp := app.request(t, http.MethodPost, "/api/admin/posts", model.PostInput{
		Title:   "第二篇文章",
		Slug:    "fixed-slug",
		Content: "正文",
		Status:  model.PostPublished,
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusBadRequest)

	var body struct {
		Fields map[string]string `json:"fields"`
	}
	decode(t, resp, &body)
	if body.Fields["slug"] == "" {
		t.Errorf("应返回别名冲突提示，实际 %v", body.Fields)
	}
}

func TestReservedSlugIsRejected(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodPost, "/api/admin/posts", model.PostInput{
		Title:   "冲突页面",
		Slug:    "admin",
		Content: "正文",
		Status:  model.PostDraft,
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusBadRequest)
}

func TestUpdateKeepsPublishTimeAndAllowsSlugChange(t *testing.T) {
	app := newTestApp(t)

	created := createPost(t, app, model.PostInput{
		Title:   "初始标题",
		Content: "初始正文",
		Status:  model.PostPublished,
	})

	resp := app.request(t, http.MethodPut, "/api/admin/posts/"+strconv.FormatInt(created.ID, 10), model.PostInput{
		Title:   "更新后的标题",
		Slug:    "renamed-post",
		Content: "更新后的正文",
		Status:  model.PostPublished,
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	var updated model.Post
	decode(t, resp, &updated)
	if updated.Title != "更新后的标题" || updated.Slug != "renamed-post" {
		t.Errorf("更新未生效: %+v", updated)
	}
	if updated.PublishedAt == nil || !updated.PublishedAt.Equal(*created.PublishedAt) {
		t.Errorf("发布时间应保持不变: %v -> %v", created.PublishedAt, updated.PublishedAt)
	}
	if updated.Views != created.Views {
		t.Errorf("更新不应重置阅读量: %d -> %d", created.Views, updated.Views)
	}
}

func TestCommentLifecycleWithReview(t *testing.T) {
	app := newTestApp(t)

	post := createPost(t, app, model.PostInput{
		Title:   "评论测试",
		Content: "正文",
		Status:  model.PostPublished,
	})

	resp := app.request(t, http.MethodPost, "/api/posts/"+post.Slug+"/comments", model.CommentInput{
		Author:  "访客",
		Email:   "visitor@example.com",
		Website: "https://example.com",
		Content: "写得不错",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusCreated)

	var submitted struct {
		Visible bool `json:"visible"`
	}
	decode(t, resp, &submitted)
	if submitted.Visible {
		t.Error("开启审核时新评论不应立即可见")
	}

	resp = app.request(t, http.MethodGet, "/api/posts/"+post.Slug+"/comments", nil)
	defer resp.Body.Close()

	var listed struct {
		Items []model.Comment `json:"items"`
	}
	decode(t, resp, &listed)
	if len(listed.Items) != 0 {
		t.Fatalf("待审评论不应出现在公开列表，实际 %d 条", len(listed.Items))
	}

	resp = app.request(t, http.MethodGet, "/api/admin/comments?status=pending", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	var pending model.PageResult[model.Comment]
	decode(t, resp, &pending)
	if pending.Total != 1 {
		t.Fatalf("应有 1 条待审评论，实际 %d", pending.Total)
	}

	commentID := pending.Items[0].ID
	resp = app.request(t, http.MethodPatch, "/api/admin/comments/"+strconv.FormatInt(commentID, 10), map[string]string{
		"status": "approved",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusNoContent)

	resp = app.request(t, http.MethodGet, "/api/posts/"+post.Slug+"/comments", nil)
	defer resp.Body.Close()
	decode(t, resp, &listed)
	if len(listed.Items) != 1 {
		t.Fatalf("审核通过后应可见 1 条评论，实际 %d", len(listed.Items))
	}
}

func TestCommentValidation(t *testing.T) {
	app := newTestApp(t)

	post := createPost(t, app, model.PostInput{
		Title:   "评论校验",
		Content: "正文",
		Status:  model.PostPublished,
	})

	resp := app.request(t, http.MethodPost, "/api/posts/"+post.Slug+"/comments", model.CommentInput{
		Author:  "",
		Email:   "not-an-email",
		Website: "ftp://example.com",
		Content: "",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusBadRequest)

	var body struct {
		Fields map[string]string `json:"fields"`
	}
	decode(t, resp, &body)
	for _, field := range []string{"author", "email", "website", "content"} {
		if body.Fields[field] == "" {
			t.Errorf("缺少字段 %q 的错误提示，实际 %v", field, body.Fields)
		}
	}
}

func TestCommentOnUnknownPost(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodPost, "/api/posts/not-exist/comments", model.CommentInput{
		Author:  "访客",
		Content: "你好",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusNotFound)
}

func TestSettingsRoundTrip(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodPut, "/api/admin/settings", model.Settings{
		Title:       "新标题",
		Subtitle:    "新副标题",
		Description: "新的描述",
		Author:      "作者",
		CommentNeed: false,
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	resp = app.request(t, http.MethodGet, "/api/site", nil)
	defer resp.Body.Close()

	var site struct {
		Settings model.Settings `json:"settings"`
	}
	decode(t, resp, &site)
	if site.Settings.Title != "新标题" {
		t.Errorf("标题未持久化: %q", site.Settings.Title)
	}
	if site.Settings.CommentNeed {
		t.Error("审核开关未持久化")
	}
}

func TestSettingsVersesValidation(t *testing.T) {
	app := newTestApp(t)

	// 留白与空行应被去除，按非空行保存
	resp := app.request(t, http.MethodPut, "/api/admin/settings", model.Settings{
		Title:  "标题",
		Verses: "\n  北冥有鱼，其名为鳍。  \n\n鹏之徙于南冥也。\n",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	resp = app.request(t, http.MethodGet, "/api/site", nil)
	defer resp.Body.Close()
	var site struct {
		Settings model.Settings `json:"settings"`
	}
	decode(t, resp, &site)
	if want := "北冥有鱼，其名为鳍。\n鹏之徙于南冥也。"; site.Settings.Verses != want {
		t.Errorf("诗句未按行规整: %q", site.Settings.Verses)
	}
}

func TestSettingsVersesRejectsTooManyLines(t *testing.T) {
	app := newTestApp(t)

	lines := make([]string, 0, 21)
	for i := 0; i < 21; i++ {
		lines = append(lines, "第 "+strconv.Itoa(i+1)+" 句")
	}
	resp := app.request(t, http.MethodPut, "/api/admin/settings", model.Settings{
		Title:  "标题",
		Verses: strings.Join(lines, "\n"),
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("超过 20 句应返回 400，实际 %d", resp.StatusCode)
	}

	var body struct {
		Fields map[string]string `json:"fields"`
	}
	decode(t, resp, &body)
	if body.Fields["verses"] == "" {
		t.Errorf("应在 verses 字段上返回提示，实际 %v", body.Fields)
	}
}

func TestDeletePostRemovesComments(t *testing.T) {
	app := newTestApp(t)

	post := createPost(t, app, model.PostInput{
		Title:   "待删除",
		Content: "正文",
		Status:  model.PostPublished,
	})

	resp := app.request(t, http.MethodPost, "/api/posts/"+post.Slug+"/comments", model.CommentInput{
		Author:  "访客",
		Content: "评论内容",
	})
	resp.Body.Close()

	resp = app.request(t, http.MethodDelete, "/api/admin/posts/"+strconv.FormatInt(post.ID, 10), nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusNoContent)

	resp = app.request(t, http.MethodGet, "/api/admin/comments", nil)
	defer resp.Body.Close()

	var comments model.PageResult[model.Comment]
	decode(t, resp, &comments)
	if comments.Total != 0 {
		t.Errorf("文章删除后评论应级联删除，实际剩余 %d 条", comments.Total)
	}
}

func TestArchiveGroupsByMonth(t *testing.T) {
	app := newTestApp(t)

	createPost(t, app, model.PostInput{Title: "第一篇", Content: "正文", Status: model.PostPublished})
	createPost(t, app, model.PostInput{Title: "第二篇", Content: "正文", Status: model.PostPublished})

	resp := app.request(t, http.MethodGet, "/api/archive", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	var archive struct {
		Items []model.ArchiveGroup `json:"items"`
	}
	decode(t, resp, &archive)
	if len(archive.Items) != 1 {
		t.Fatalf("同月文章应聚合为一组，实际 %d 组", len(archive.Items))
	}
	if len(archive.Items[0].Posts) != 2 {
		t.Errorf("分组应包含 2 篇，实际 %d", len(archive.Items[0].Posts))
	}
	if !strings.Contains(archive.Items[0].Month, "-") {
		t.Errorf("月份格式应为 YYYY-MM，实际 %q", archive.Items[0].Month)
	}
}

func TestFeedAndSitemap(t *testing.T) {
	app := newTestApp(t)

	post := createPost(t, app, model.PostInput{
		Title:   "订阅测试",
		Content: "正文内容",
		Status:  model.PostPublished,
	})

	resp := app.request(t, http.MethodGet, "/rss.xml", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "rss") {
		t.Errorf("RSS 内容类型不正确: %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), post.Title) {
		t.Errorf("RSS 应包含文章标题: %s", body)
	}

	resp = app.request(t, http.MethodGet, "/sitemap.xml", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)
	body, _ = io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "/posts/"+post.Slug) {
		t.Errorf("站点地图应包含文章地址: %s", body)
	}
}

func TestSPAFallbackServesIndex(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodGet, "/posts/some-deep-link", nil)
	defer resp.Body.Close()
	// 文章不存在时仍返回 index.html 让前端渲染提示，但状态码必须是 404：
	// 返回 200 等于告诉爬虫“这个地址有内容”。
	expectStatus(t, resp, http.StatusNotFound)
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("前端路由应回退到 index.html，实际内容类型 %q", ct)
	}
}

func TestUnknownFrontRoutesAreNotOK(t *testing.T) {
	app := newTestApp(t)

	cases := map[string]int{
		// 后台是真实存在的页面（前端要渲染登录/面板），只是不该被收录：状态码仍是 200。
		// 不收录与不存在是两件事，混用会让浏览器控制台刷满 404。
		"/admin":          http.StatusOK,
		"/admin/settings": http.StatusOK,
		// 完全未知的前台路径则是真的不存在。
		"/no-such-page": http.StatusNotFound,
	}
	for path, want := range cases {
		resp := app.request(t, http.MethodGet, path, nil)
		expectStatus(t, resp, want)
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Errorf("%s 应返回 HTML，实际 %q", path, ct)
		}
		resp.Body.Close()
	}
}

func TestMissingAssetReturns404NotHTML(t *testing.T) {
	app := newTestApp(t)

	// 发版后旧 chunk 失效、或手误写错资源路径时，回 HTML 会让浏览器把 index.html 当 JS 执行。
	for _, path := range []string{"/assets/index-deadbeef.js", "/favicon.ico", "/assets/old.css"} {
		resp := app.request(t, http.MethodGet, path, nil)
		expectStatus(t, resp, http.StatusNotFound)
		if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/html") {
			t.Errorf("%s 不应回退为 HTML，实际 %q", path, ct)
		}
		resp.Body.Close()
	}
}

func TestRobotsTxt(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodGet, "/robots.txt", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("robots.txt 内容类型应为纯文本，实际 %q", ct)
	}
	body := readBody(t, resp)
	for _, want := range []string{"User-agent: *", "Disallow: /admin", "Disallow: /api/", "Sitemap: "} {
		if !strings.Contains(body, want) {
			t.Errorf("robots.txt 缺少 %q，实际内容:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<html") {
		t.Errorf("robots.txt 不应返回 HTML 页面:\n%s", body)
	}
}

func TestSitemapCoversAllPublishedPosts(t *testing.T) {
	app := newTestApp(t)

	// 建 101 篇：超过列表接口单页上限 100，验证站点地图确实翻页取全量。
	// 旧实现固定取 60 篇，第 61 篇之后永远不会进 sitemap。
	const total = 101
	for i := 0; i < total; i++ {
		createPost(t, app, model.PostInput{
			Title:   "批量文章 " + strconv.Itoa(i),
			Content: "正文内容",
			Status:  model.PostPublished,
		})
	}

	resp := app.request(t, http.MethodGet, "/sitemap.xml", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	body := readBody(t, resp)
	if got := strings.Count(body, "<loc>"); got < total+3 {
		t.Errorf("站点地图应覆盖全部 %d 篇文章加 3 个固定页，实际 %d 条", total, got)
	}
}

func TestUnknownAPIReturns404(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodGet, "/api/not-exist", nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusNotFound)
}

func TestChangePassword(t *testing.T) {
	app := newTestApp(t)

	resp := app.request(t, http.MethodPost, "/api/auth/password", map[string]string{
		"oldPassword": "admin123",
		"newPassword": "new-secret-123",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusNoContent)

	resp = app.request(t, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "new-secret-123",
	})
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)
}

// TestIndexHeadInjectedPerRoute 验证服务端按路由重写入口 HTML 的头部：
// 爬虫不执行 JS，标题、描述与 canonical 必须在 HTML 里就正确。
func TestIndexHeadInjectedPerRoute(t *testing.T) {
	app := newTestApp(t)
	if !app.hasAssets {
		t.Skip("未构建前端产物，跳过依赖真实 index.html 的路由级头部验证")
	}

	post := createPost(t, app, model.PostInput{
		Title:   "分享卡片测试",
		Summary: "一段用于分享卡片的摘要。",
		Content: "正文",
		Status:  model.PostPublished,
		Cover:   "/uploads/card.png",
	})

	cases := []struct {
		name    string
		path    string
		status  int
		want    []string
		notWant []string
	}{
		{
			name:   "首页带站点标题与描述",
			path:   "/",
			status: http.StatusOK,
			want:   []string{"<title>", "og:type", "canonical", "twitter:card"},
		},
		{
			name:   "文章页带文章标题与绝对封面",
			path:   "/posts/" + post.Slug,
			status: http.StatusOK,
			want:   []string{"分享卡片测试", "一段用于分享卡片的摘要。", `property="og:type" content="article"`, "/uploads/card.png"},
		},
		{
			name:    "不存在的文章标记为不收录",
			path:    "/posts/not-exist",
			status:  http.StatusNotFound,
			want:    []string{"noindex, nofollow"},
			notWant: []string{`content="article"`},
		},
		{
			name:    "后台页面标记为不收录但仍是 200",
			path:    "/admin/posts",
			status:  http.StatusOK,
			want:    []string{"noindex, nofollow", "管理后台"},
			notWant: []string{"canonical"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := app.request(t, http.MethodGet, tc.path, nil)
			defer resp.Body.Close()
			expectStatus(t, resp, tc.status)

			body := readBody(t, resp)
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("页面头部缺少 %q", want)
				}
			}
			for _, absent := range tc.notWant {
				if strings.Contains(body, absent) {
					t.Errorf("页面头部不应包含 %q", absent)
				}
			}
			if strings.Contains(body, "meta:start") {
				t.Error("不该把注入标记泄露给客户端")
			}
		})
	}
}

// TestIndexHeadDoesNotCountViews 验证生成分享卡片不会累加阅读量。
func TestIndexHeadDoesNotCountViews(t *testing.T) {
	app := newTestApp(t)
	if !app.hasAssets {
		t.Skip("未构建前端产物，跳过依赖真实 index.html 的阅读量验证")
	}

	post := createPost(t, app, model.PostInput{
		Title:   "阅读量测试",
		Content: "正文",
		Status:  model.PostPublished,
	})

	// 连续两次请求入口 HTML，只读查询不应改动统计。
	for i := 0; i < 2; i++ {
		resp := app.request(t, http.MethodGet, "/posts/"+post.Slug, nil)
		resp.Body.Close()
	}

	resp := app.request(t, http.MethodGet, "/api/posts/"+post.Slug, nil)
	defer resp.Body.Close()
	expectStatus(t, resp, http.StatusOK)

	var detail model.PostDetail
	decode(t, resp, &detail)
	if detail.Post.Views != 1 {
		t.Errorf("只有一次详情接口请求，阅读量应为 1，实际 %d", detail.Post.Views)
	}
}

// readBody 读取响应体文本，供 HTML 断言使用。
func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取响应体: %v", err)
	}
	return string(body)
}
