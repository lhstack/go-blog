package httpapi

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// rateLimiter 是按 key 计数的失败次数限流器，用于抑制登录撞库与垃圾评论。
//
// 采用“滑动窗口内的失败计数”：只有被判定失败的请求才计数，
// 成功请求不会挤占配额，因此正常使用不会触发限制。
type rateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	entries map[string]*rateEntry
}

type rateEntry struct {
	count     int
	resetTime time.Time
}

// newRateLimiter 构造限流器。limit 为窗口内允许的失败次数。
func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{limit: limit, window: window, entries: make(map[string]*rateEntry)}
}

// allow 判断该 key 当前是否仍可尝试。窗口过期后重新计数。
func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.entries[key]
	now := time.Now()
	if !ok || now.After(entry.resetTime) {
		return true
	}
	return entry.count < l.limit
}

// fail 记录一次失败。
func (l *rateLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	entry, ok := l.entries[key]
	if !ok || now.After(entry.resetTime) {
		l.entries[key] = &rateEntry{count: 1, resetTime: now.Add(l.window)}
		return
	}
	entry.count++

	// 顺手清理过期条目，避免长期运行后 map 无限增长。
	if len(l.entries) > 1024 {
		l.pruneLocked(now)
	}
}

// reset 在成功后清除计数，避免用户偶尔输错密码被持续累计。
func (l *rateLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

// retryAfter 返回该 key 还需等待的秒数，供 Retry-After 响应头使用。
func (l *rateLimiter) retryAfter(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.entries[key]
	if !ok {
		return 0
	}
	remaining := time.Until(entry.resetTime)
	if remaining <= 0 {
		return 0
	}
	return int(remaining.Seconds()) + 1
}

func (l *rateLimiter) pruneLocked(now time.Time) {
	for key, entry := range l.entries {
		if now.After(entry.resetTime) {
			delete(l.entries, key)
		}
	}
}

// clientIP 取客户端地址，优先信任反向代理写入的 X-Forwarded-For 首段。
func clientIP(r *http.Request) string {
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		if first, _, found := strings.Cut(forwarded, ","); found || first != "" {
			return strings.TrimSpace(first)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// 登录与评论的限流额度：登录按“用户名 + IP”限制，同时用 IP 兜底，
// 避免攻击者用字典轮换用户名绕过单账号限额。
//
// 窗口取 5 分钟而非更长：锁定期间即使密码正确也会被拦下，
// 阈值定得太紧会让管理员连续输入错误后被自己锁在门外。
const (
	loginFailLimit    = 10
	loginFailWindow   = 5 * time.Minute
	loginIPFailLimit  = 30
	commentRateLimit  = 8
	commentRateWindow = 10 * time.Minute
)

// writeTooManyRequests 输出 429 并带上 Retry-After，方便客户端与运维判断。
func writeTooManyRequests(w http.ResponseWriter, retryAfter int, message string) {
	if retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	}
	writeError(w, http.StatusTooManyRequests, message)
}
