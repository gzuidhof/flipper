package server

import (
	"compress/gzip"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// minCompressSize is the smallest response, by its Content-Length, that is compressed. Responses without a length,
// like streams, are always compressed.
const minCompressSize = 1024

var gzipWriters = sync.Pool{New: func() any { return gzip.NewWriter(nil) }}

// withCompression gzips text responses for clients that accept it. Streams work too: a flush through
// http.ResponseController flushes what was compressed so far, and other ResponseController calls (like write
// deadlines) reach the underlying writer.
func withCompression(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		// Ranges are of the uncompressed content, so those requests are served as they are.
		if !acceptsGzip(r.Header.Get("Accept-Encoding")) || r.Header.Get("Range") != "" {
			next.ServeHTTP(w, r)
			return
		}
		cw := &compressWriter{ResponseWriter: w, head: r.Method == http.MethodHead}
		defer cw.close()
		next.ServeHTTP(cw, r)
	})
}

// acceptsGzip reports whether an Accept-Encoding header allows gzip.
func acceptsGzip(header string) bool {
	for part := range strings.SplitSeq(header, ",") {
		coding, params, _ := strings.Cut(part, ";")
		coding = strings.ToLower(strings.TrimSpace(coding))
		if coding != "gzip" && coding != "*" {
			continue
		}
		q, found := strings.CutPrefix(strings.TrimSpace(params), "q=")
		if !found {
			return true
		}
		if v, err := strconv.ParseFloat(q, 64); err == nil && v > 0 {
			return true
		}
	}
	return false
}

// compressible reports whether a response with this content type is worth compressing.
func compressible(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	switch {
	case strings.HasPrefix(mediaType, "text/"),
		mediaType == "application/json",
		mediaType == "application/javascript",
		mediaType == "image/svg+xml":
		return true
	}
	return false
}

// compressWriter decides when the headers are written whether to compress the response.
type compressWriter struct {
	http.ResponseWriter

	head        bool
	wroteHeader bool
	gz          *gzip.Writer
}

func (cw *compressWriter) WriteHeader(status int) {
	if cw.wroteHeader {
		cw.ResponseWriter.WriteHeader(status)
		return
	}
	cw.wroteHeader = true

	h := cw.Header()
	if cw.shouldCompress(status, h) {
		h.Set("Content-Encoding", "gzip")
		h.Del("Content-Length")
		// The compressed response is a different representation, so a strong validator would be wrong for it.
		if etag := h.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
			h.Set("ETag", "W/"+etag)
		}
		if !cw.head {
			gz, _ := gzipWriters.Get().(*gzip.Writer)
			gz.Reset(cw.ResponseWriter)
			cw.gz = gz
		}
	}
	cw.ResponseWriter.WriteHeader(status)
}

func (cw *compressWriter) shouldCompress(status int, h http.Header) bool {
	if status < http.StatusOK || status == http.StatusNoContent || status == http.StatusNotModified {
		return false
	}
	if h.Get("Content-Encoding") != "" || !compressible(h.Get("Content-Type")) {
		return false
	}
	if n, err := strconv.Atoi(h.Get("Content-Length")); err == nil && n < minCompressSize {
		return false
	}
	return true
}

func (cw *compressWriter) Write(p []byte) (int, error) {
	if !cw.wroteHeader {
		// Like net/http, a response without a content type gets one sniffed from its start.
		if cw.Header().Get("Content-Type") == "" {
			cw.Header().Set("Content-Type", http.DetectContentType(p))
		}
		cw.WriteHeader(http.StatusOK)
	}
	if cw.gz != nil {
		return cw.gz.Write(p) //nolint:wrapcheck // Same as the underlying writer.
	}
	return cw.ResponseWriter.Write(p) //nolint:wrapcheck // Same as the underlying writer.
}

// FlushError sends what was written so far, compressed or not. http.ResponseController uses it for Flush.
func (cw *compressWriter) FlushError() error {
	if !cw.wroteHeader {
		cw.WriteHeader(http.StatusOK)
	}
	if cw.gz != nil {
		if err := cw.gz.Flush(); err != nil {
			return err //nolint:wrapcheck // Same as the underlying writer.
		}
	}
	return http.NewResponseController(cw.ResponseWriter).Flush() //nolint:wrapcheck // Same as the underlying writer.
}

// Flush implements http.Flusher, for handlers that check for it.
func (cw *compressWriter) Flush() { _ = cw.FlushError() }

// Unwrap lets http.ResponseController reach the underlying writer.
func (cw *compressWriter) Unwrap() http.ResponseWriter { return cw.ResponseWriter }

// close ends the compressed stream, if there is one.
func (cw *compressWriter) close() {
	if cw.gz == nil {
		return
	}
	_ = cw.gz.Close()
	cw.gz.Reset(nil)
	gzipWriters.Put(cw.gz)
	cw.gz = nil
}
