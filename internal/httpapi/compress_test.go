package httpapi

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// serveCompressed 通过压缩中间件请求一个返回固定内容的处理器，
// 返回响应与解压后的正文，便于同时断言响应头与内容。
func serveCompressed(t *testing.T, acceptEncoding string, handler http.HandlerFunc) (*http.Response, string) {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	recorder := httptest.NewRecorder()
	withCompression(handler).ServeHTTP(recorder, req)

	resp := recorder.Result()
	t.Cleanup(func() { resp.Body.Close() })

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取响应体: %v", err)
	}

	if resp.Header.Get("Content-Encoding") == "gzip" {
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("响应声明 gzip 但无法解压: %v", err)
		}
		defer reader.Close()
		decoded, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("解压响应体: %v", err)
		}
		return resp, string(decoded)
	}
	return resp, string(raw)
}

// bigText 生成一段超过压缩阈值的文本，确保确实会进入压缩分支。
func bigText(size int) string {
	return strings.Repeat("晨间笔记：一段用于压缩测试的中文正文。", size/24+1)
}

func TestCompressionCompressesLargeText(t *testing.T) {
	body := bigText(4096)
	resp, decoded := serveCompressed(t, "gzip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(body))
	})

	if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("大文本应启用 gzip，实际 Content-Encoding=%q", got)
	}
	if decoded != body {
		t.Errorf("解压后内容与原内容不一致，长度 %d vs %d", len(decoded), len(body))
	}
	if vary := resp.Header.Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
		t.Errorf("压缩响应必须声明 Vary: Accept-Encoding，实际 %q", vary)
	}
	if length := resp.Header.Get("Content-Length"); length != "" {
		t.Errorf("压缩后必须去掉 Content-Length（长度已变化），实际 %q", length)
	}
}

func TestCompressionSkipsSmallResponses(t *testing.T) {
	resp, decoded := serveCompressed(t, "gzip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})

	if enc := resp.Header.Get("Content-Encoding"); enc != "" {
		t.Errorf("小于阈值的响应不应压缩，实际 Content-Encoding=%q", enc)
	}
	if decoded != `{"status":"ok"}` {
		t.Errorf("内容不应被改动: %q", decoded)
	}
}

func TestCompressionSkipsBinary(t *testing.T) {
	body := strings.Repeat("\x89PNG\r\n\x1a\n", 512)
	resp, _ := serveCompressed(t, "gzip", func(w http.ResponseWriter, r *http.Request) {
		// 图片本身已是压缩格式，再压一遍只会浪费 CPU。
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte(body))
	})

	if enc := resp.Header.Get("Content-Encoding"); enc != "" {
		t.Errorf("图片不应被 gzip，实际 %q", enc)
	}
}

func TestCompressionRespectsClientSupport(t *testing.T) {
	body := bigText(4096)

	cases := map[string]string{
		"未声明编码":     "",
		"明确拒绝 gzip": "gzip;q=0",
		"只接受 br":    "br",
	}
	for name, encoding := range cases {
		t.Run(name, func(t *testing.T) {
			resp, decoded := serveCompressed(t, encoding, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Write([]byte(body))
			})
			if enc := resp.Header.Get("Content-Encoding"); enc != "" {
				t.Errorf("客户端不支持时不应压缩，实际 %q", enc)
			}
			if decoded != body {
				t.Errorf("内容被破坏，长度 %d vs %d", len(decoded), len(body))
			}
		})
	}
}

func TestCompressionKeepsNoContentStatus(t *testing.T) {
	resp, _ := serveCompressed(t, "gzip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNoContent)
	})
	if enc := resp.Header.Get("Content-Encoding"); enc != "" {
		t.Errorf("204 无响应体，不应压缩，实际 %q", enc)
	}
}

// TestRateLimiterBlocksAfterLimit 验证失败计数到阈值后拒绝，并在窗口过后恢复。
func TestRateLimiterBlocksAfterLimit(t *testing.T) {
	limiter := newRateLimiter(2, 50*time.Millisecond)

	if !limiter.allow("user") {
		t.Fatal("初始状态应允许尝试")
	}
	limiter.fail("user")
	limiter.fail("user")
	if limiter.allow("user") {
		t.Fatal("达到上限后应拒绝")
	}
	if retry := limiter.retryAfter("user"); retry < 1 {
		t.Errorf("Retry-After 应为正数，实际 %d", retry)
	}
	// 不同 key 之间互不影响。
	if !limiter.allow("other") {
		t.Error("其他 key 不应被牵连")
	}

	time.Sleep(80 * time.Millisecond)
	if !limiter.allow("user") {
		t.Error("窗口过期后应恢复")
	}
}

// TestRateLimiterResetClearsCount 验证成功登录会清除失败计数。
func TestRateLimiterResetClearsCount(t *testing.T) {
	limiter := newRateLimiter(1, time.Minute)
	limiter.fail("user")
	if limiter.allow("user") {
		t.Fatal("达到上限后应拒绝")
	}
	limiter.reset("user")
	if !limiter.allow("user") {
		t.Error("成功后应清除计数")
	}
}

func TestClientIPPrefersForwardedHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5000"
	if got := clientIP(req); got != "10.0.0.1" {
		t.Errorf("无代理头时应取 RemoteAddr 的主机部分，实际 %q", got)
	}

	req.Header.Set("X-Forwarded-For", "203.0.113.9, 70.41.3.18")
	if got := clientIP(req); got != "203.0.113.9" {
		t.Errorf("应取 X-Forwarded-For 首段，实际 %q", got)
	}
}

// TestCompressionPreservesStatusWithoutBody 锁死“无响应体”的响应不能被延迟写出吞掉状态码。
// 曾经的实现把 WriteHeader 全部推迟到 Write，导致 204 退化成 200。
func TestCompressionPreservesStatusWithoutBody(t *testing.T) {
	cases := []struct {
		name   string
		status int
	}{
		{"204 No Content", http.StatusNoContent},
		{"304 Not Modified", http.StatusNotModified},
		{"200 只写头不写体", http.StatusOK},
		{"404 只写头不写体", http.StatusNotFound},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/probe", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			recorder := httptest.NewRecorder()
			withCompression(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
			})).ServeHTTP(recorder, req)

			if got := recorder.Code; got != tc.status {
				t.Errorf("状态码应保持 %d，实际 %d", tc.status, got)
			}
		})
	}
}
