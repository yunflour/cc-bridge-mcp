package server

import (
	"bufio"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/x500x/local-mcp-go/internal/core"
)

const gzipMinBytes = 1024

// Bounded 1-slot pool prevents sync.Pool from retaining GOMAXPROCS * ~800KB flate tables across threads.
var gzipWriterPool = make(chan *gzip.Writer, 1)

func init() {
	core.RegisterMemoryCleanup(func() {
		for {
			select {
			case <-gzipWriterPool:
			default:
				return
			}
		}
	})
}

func acquireGzipWriter(w io.Writer) *gzip.Writer {
	select {
	case gw := <-gzipWriterPool:
		gw.Reset(w)
		return gw
	default:
		gw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		return gw
	}
}

func releaseGzipWriter(gw *gzip.Writer) {
	if gw == nil {
		return
	}
	gw.Reset(io.Discard)
	select {
	case gzipWriterPool <- gw:
	default:
	}
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	buf         []byte
	statusCode  int
	headerSet   bool
	committed   bool
	bypass      bool
}

func (g *gzipResponseWriter) shouldBypass() bool {
	ct := strings.ToLower(g.Header().Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") ||
		strings.HasPrefix(ct, "image/") ||
		strings.HasPrefix(ct, "video/") ||
		strings.HasPrefix(ct, "audio/") ||
		strings.Contains(ct, "application/octet-stream") ||
		strings.Contains(ct, "application/zip") ||
		strings.Contains(ct, "application/gzip") {
		return true
	}
	return g.Header().Get("Content-Encoding") != ""
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.headerSet || g.committed {
		return
	}
	g.headerSet = true
	g.statusCode = code
	if code == http.StatusNoContent || code == http.StatusNotModified || (code >= 100 && code < 200) || g.shouldBypass() {
		g.bypass = true
		g.committed = true
		g.ResponseWriter.WriteHeader(code)
	}
}

func (g *gzipResponseWriter) commit(useGzip bool) {
	if g.committed {
		return
	}
	g.committed = true
	if g.statusCode == 0 {
		g.statusCode = http.StatusOK
	}
	if !useGzip || g.shouldBypass() {
		g.bypass = true
		g.ResponseWriter.WriteHeader(g.statusCode)
		if len(g.buf) > 0 {
			_, _ = g.ResponseWriter.Write(g.buf)
			g.buf = nil
		}
		return
	}
	g.Header().Del("Content-Length")
	g.Header().Set("Content-Encoding", "gzip")
	g.Header().Add("Vary", "Accept-Encoding")
	g.ResponseWriter.WriteHeader(g.statusCode)
	g.gz = acquireGzipWriter(g.ResponseWriter)
	if len(g.buf) > 0 {
		_, _ = g.gz.Write(g.buf)
		g.buf = nil
	}
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	if !g.headerSet && !g.committed {
		if g.Header().Get("Content-Type") == "" && len(b) > 0 {
			g.Header().Set("Content-Type", http.DetectContentType(b))
		}
		g.WriteHeader(http.StatusOK)
	}
	if g.bypass {
		return g.ResponseWriter.Write(b)
	}
	if !g.committed {
		if len(g.buf)+len(b) < gzipMinBytes {
			g.buf = append(g.buf, b...)
			return len(b), nil
		}
		g.commit(true)
	}
	return g.gz.Write(b)
}

func (g *gzipResponseWriter) Flush() {
	if !g.committed {
		g.commit(len(g.buf) >= gzipMinBytes)
	}
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if fl, ok := g.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (g *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := g.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (g *gzipResponseWriter) Close() {
	if !g.committed {
		if g.headerSet || len(g.buf) > 0 {
			if g.Header().Get("Content-Length") == "" && len(g.buf) > 0 {
				g.Header().Set("Content-Length", strconv.Itoa(len(g.buf)))
			}
			g.commit(false)
		}
		return
	}
	if g.gz != nil {
		_ = g.gz.Close()
		releaseGzipWriter(g.gz)
		g.gz = nil
	}
}

func withGzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if r.Method == http.MethodHead ||
			!strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") ||
			strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
			strings.Contains(r.Header.Get("Accept"), "text/event-stream") ||
			strings.HasPrefix(p, "/p/") ||
			strings.HasPrefix(p, "/r/") ||
			strings.HasPrefix(p, "/f/") {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.Close()
		next.ServeHTTP(gw, r)
	})
}
