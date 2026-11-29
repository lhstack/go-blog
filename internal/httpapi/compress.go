package httpapi

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// compressMinSize 是启用压缩的最小响应体大小。
// 小响应压缩后反而更大（gzip 头固定 18 字节），也会白白消耗 CPU。
const compressMinSize = 1024

// compressibleTypes 是值得压缩的响应类型。
// 图片、字体、视频本身已是压缩格式，再压一遍只会浪费时间。
var compressibleTypes = []string{
	"text/",
	"application/json",
	"application/xml",
	"application/rss+xml",
	"application/javascript",
	"application/x-javascript",
	"image/svg+xml",
	"application/manifest+json",
}

// gzipWriterPool 复用 gzip.Writer，避免每个请求重新分配压缩字典。
var gzipWriterPool = sync.Pool{
	New: func() any {
		writer, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return writer
	},
}

// acceptsGzip 判断客户端是否接受 gzip 编码。
// 只信任明确包含 gzip 的 Accept-Encoding，不做通配符推断。
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		encoding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(encoding), "gzip") {
			continue
		}
		// q=0 表示明确拒绝该编码。
		if weight := strings.TrimSpace(params); strings.HasPrefix(weight, "q=") {
			if q, err := strconv.ParseFloat(strings.TrimPrefix(weight, "q="), 64); err == nil && q <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

// isCompressible 判断响应类型是否值得压缩。
func isCompressible(contentType string) bool {
	lower := strings.ToLower(contentType)
	for _, prefix := range compressibleTypes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// compressResponseWriter 在写出首个字节时决定是否压缩。
// 延迟到 Write 再判断，是因为 Content-Type 通常由下游在 WriteHeader 前设置。
type compressResponseWriter struct {
	http.ResponseWriter
	gzipWriter  *gzip.Writer
	status      int
	decided     bool
	compressing bool
	wroteHeader bool
}

// WriteHeader 记录状态码，并在“不可能有响应体”的状态上立即写出。
// 不能无条件延迟：204/304 的处理器通常不会再调 Write，延迟写出会让状态码丢失（退化成 200）。
func (w *compressResponseWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.status = status
	w.wroteHeader = true

	if status == http.StatusNoContent || status == http.StatusNotModified {
		// 无响应体，不压缩，直接交给底层。
		w.decided = true
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *compressResponseWriter) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	if !w.decided {
		w.decide(len(data))
	}
	if w.compressing {
		return w.gzipWriter.Write(data)
	}
	return w.ResponseWriter.Write(data)
}

// decide 依据状态码、类型与大小决定是否压缩，并写下最终响应头。
func (w *compressResponseWriter) decide(size int) {
	w.decided = true
	header := w.ResponseWriter.Header()

	// 204/304 没有响应体；已经由下游压缩过的内容不再二次压缩。
	w.compressing = size >= compressMinSize &&
		w.status != http.StatusNoContent &&
		w.status != http.StatusNotModified &&
		header.Get("Content-Encoding") == "" &&
		isCompressible(header.Get("Content-Type"))

	// 无论是否压缩都要声明 Vary，否则缓存可能把压缩版本发给不支持的客户端。
	appendVary(header, "Accept-Encoding")

	if w.compressing {
		header.Del("Content-Length")
		header.Set("Content-Encoding", "gzip")
		w.gzipWriter = gzipWriterPool.Get().(*gzip.Writer)
		w.gzipWriter.Reset(w.ResponseWriter)
	}
	w.ResponseWriter.WriteHeader(w.status)
}

// Close 冲刷压缩流、补写尚未落地的响应头，并归还 writer。
// 必须由中间件在请求结束时调用：处理器可能只调了 WriteHeader 而没有写任何 body。
func (w *compressResponseWriter) Close() error {
	if !w.wroteHeader {
		// 处理器什么都没写，交由底层写默认状态。
		return nil
	}
	if !w.decided {
		// 只调了 WriteHeader 且没有 body：不压缩，直接落地状态码。
		w.decided = true
		w.ResponseWriter.WriteHeader(w.status)
	}
	if w.gzipWriter == nil {
		return nil
	}
	err := w.gzipWriter.Close()
	w.gzipWriter.Reset(io.Discard)
	gzipWriterPool.Put(w.gzipWriter)
	w.gzipWriter = nil
	return err
}

// appendVary 追加 Vary 字段，避免重复追加同一个值。
func appendVary(header http.Header, value string) {
	for _, existing := range header.Values("Vary") {
		for _, field := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(field), value) {
				return
			}
		}
	}
	header.Add("Vary", value)
}

// Flush 在压缩模式下先冲刷 gzip 缓冲，再通知底层。
func (w *compressResponseWriter) Flush() {
	if w.gzipWriter != nil {
		_ = w.gzipWriter.Flush()
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// 保证 compressResponseWriter 满足 http.Flusher，
// 否则流式响应（如未来的实时接口）会因为缺少接口而退化。
var _ http.Flusher = (*compressResponseWriter)(nil)

// 压缩缓存只服务于构建产物，规模由 assets 目录的文件数决定；
// 上限是防止异常请求把内存撑爆的保险。
const (
	compressCacheMaxEntries = 256
	compressCacheMaxBytes   = 64 << 20
)

// compressedAsset 是一份已压缩的不可变静态资源。
type compressedAsset struct {
	contentType string
	body        []byte
}

// assetCompressCache 缓存带内容哈希的静态资源的压缩结果。
//
// 这些资源的 URL 里带内容哈希，同名即同内容且长期不可变，
// 因此压缩一次即可复用。不缓存会让每个访客都重复承担压缩大包的 CPU 成本
// （antd 主包单次约 28ms）。
type assetCompressCache struct {
	mu      sync.Mutex
	entries map[string]*compressedAsset
	bytes   int
}

func newAssetCompressCache() *assetCompressCache {
	return &assetCompressCache{entries: make(map[string]*compressedAsset)}
}

func (c *assetCompressCache) get(key string) (*compressedAsset, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	asset, ok := c.entries[key]
	return asset, ok
}

func (c *assetCompressCache) put(key string, asset *compressedAsset) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.entries) >= compressCacheMaxEntries || c.bytes+len(asset.body) > compressCacheMaxBytes {
		return
	}
	if _, exists := c.entries[key]; exists {
		return
	}
	c.entries[key] = asset
	c.bytes += len(asset.body)
}

// isImmutableAsset 判断请求是否指向带内容哈希的构建产物。
// 只有这些资源值得缓存压缩结果：其它路径的内容随时可能变化。
func isImmutableAsset(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	// Range 请求要求返回原始字节区间，压缩会破坏 Content-Range 语义。
	if r.Header.Get("Range") != "" {
		return false
	}
	clean := strings.TrimPrefix(r.URL.Path, "/")
	return strings.HasPrefix(clean, "assets/")
}

// bufferResponse 把下游写出完整捕获下来，供压缩后缓存。
type bufferResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferResponse) Header() http.Header { return b.header }

func (b *bufferResponse) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *bufferResponse) Write(data []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(data)
}

// gzipBytes 压缩一段字节，返回压缩结果。
func gzipBytes(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	writer := gzipWriterPool.Get().(*gzip.Writer)
	writer.Reset(&buf)
	_, err := writer.Write(data)
	if closeErr := writer.Close(); err == nil {
		err = closeErr
	}
	writer.Reset(io.Discard)
	gzipWriterPool.Put(writer)
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// serveCompressedAsset 先查缓存，未命中时渲染并压缩一次后存下。
func (s *Server) serveCompressedAsset(w http.ResponseWriter, r *http.Request, next http.Handler) {
	key := r.URL.Path
	if asset, ok := s.compressCache.get(key); ok {
		w.Header().Set("Content-Type", asset.contentType)
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(asset.body)))
		appendVary(w.Header(), "Accept-Encoding")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(asset.body)
		return
	}

	// 未命中：完整捕获下游响应，只在确认是可压缩的 200 响应时才缓存。
	buffer := &bufferResponse{header: make(http.Header)}
	next.ServeHTTP(buffer, r)

	for name, values := range buffer.header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}

	contentType := buffer.header.Get("Content-Type")
	body := buffer.body.Bytes()
	cacheable := buffer.status == http.StatusOK &&
		buffer.header.Get("Content-Encoding") == "" &&
		len(body) >= compressMinSize &&
		isCompressible(contentType)

	if !cacheable {
		// 不可缓存（例如 404 或已压缩内容）：按原样输出，只补 Vary。
		appendVary(w.Header(), "Accept-Encoding")
		if buffer.status != 0 {
			w.WriteHeader(buffer.status)
		}
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}

	compressed, err := gzipBytes(body)
	if err != nil {
		// 压缩失败时退回未压缩内容，不向客户端暴露内部错误。
		w.Header().Del("Content-Length")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}

	s.compressCache.put(key, &compressedAsset{contentType: contentType, body: compressed})

	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("Content-Length", strconv.Itoa(len(compressed)))
	appendVary(w.Header(), "Accept-Encoding")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(compressed)
}

// withCompression 对文本类响应启用 gzip 压缩。
// 带内容哈希的静态资源走压缩缓存，避免每个请求重复压缩大包。
func (s *Server) withCompression(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		if isImmutableAsset(r) {
			s.serveCompressedAsset(w, r, next)
			return
		}
		if r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		// Range 请求要求返回原始字节区间，整体压缩会破坏区间语义，直接放行。
		if r.Header.Get("Range") != "" {
			next.ServeHTTP(w, r)
			return
		}
		writer := &compressResponseWriter{ResponseWriter: w}
		defer writer.Close()
		next.ServeHTTP(writer, r)
	})
}
