package server

import (
	"bufio"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAcceptsGzip(t *testing.T) {
	t.Parallel()
	for header, want := range map[string]bool{
		"":                          false,
		"gzip":                      true,
		"gzip, deflate, br, zstd":   true,
		"br;q=1.0, GZIP;q=0.5":      true,
		"gzip;q=0":                  false,
		"*":                         true,
		"identity":                  false,
		"deflate, gzip;q=0.0, br":   false,
		" gzip ; q=0.001 , deflate": true,
	} {
		assert.Equal(t, want, acceptsGzip(header), header)
	}
}

func TestCompression(t *testing.T) {
	t.Parallel()
	css := strings.Repeat("body { color: red; }\n", 200)
	png := strings.Repeat("\x89PNG", 1000)
	s, err := New(WithStaticFS(fstest.MapFS{
		"styles.css": {Data: []byte(css)},
		"small.css":  {Data: []byte("body {}")},
		"image.png":  {Data: []byte(png)},
	}))
	require.NoError(t, err)

	do := func(method, url string, header http.Header) *http.Response {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, url, nil)
		for k, v := range header {
			req.Header[k] = v
		}
		s.ServeHTTP(rec, req)
		return rec.Result()
	}
	gzipHeader := http.Header{"Accept-Encoding": {"gzip, deflate"}}

	t.Run("compressed", func(t *testing.T) {
		t.Parallel()
		res := do(http.MethodGet, "/static/styles.css", gzipHeader)
		assert.Equal(t, http.StatusOK, res.StatusCode)
		assert.Equal(t, "gzip", res.Header.Get("Content-Encoding"))
		assert.Empty(t, res.Header.Get("Content-Length"))
		assert.Contains(t, res.Header.Values("Vary"), "Accept-Encoding")
		zr, err := gzip.NewReader(res.Body)
		require.NoError(t, err)
		body, err := io.ReadAll(zr)
		require.NoError(t, err)
		assert.Equal(t, css, string(body))
	})

	t.Run("not accepted", func(t *testing.T) {
		t.Parallel()
		res := do(http.MethodGet, "/static/styles.css", nil)
		assert.Empty(t, res.Header.Get("Content-Encoding"))
		assert.Contains(t, res.Header.Values("Vary"), "Accept-Encoding")
		body, _ := io.ReadAll(res.Body)
		assert.Equal(t, css, string(body))
	})

	t.Run("left as is", func(t *testing.T) {
		t.Parallel()
		for _, url := range []string{"/static/small.css", "/static/image.png", "/v1/health"} {
			res := do(http.MethodGet, url, gzipHeader)
			assert.Equal(t, http.StatusOK, res.StatusCode, url)
			assert.Empty(t, res.Header.Get("Content-Encoding"), url)
		}
	})

	t.Run("range", func(t *testing.T) {
		t.Parallel()
		res := do(http.MethodGet, "/static/styles.css", http.Header{"Accept-Encoding": {"gzip"}, "Range": {"bytes=0-3"}})
		assert.Equal(t, http.StatusPartialContent, res.StatusCode)
		assert.Empty(t, res.Header.Get("Content-Encoding"))
		body, _ := io.ReadAll(res.Body)
		assert.Equal(t, "body", string(body))
	})

	t.Run("head", func(t *testing.T) {
		t.Parallel()
		res := do(http.MethodHead, "/static/styles.css", gzipHeader)
		assert.Equal(t, "gzip", res.Header.Get("Content-Encoding"))
		body, _ := io.ReadAll(res.Body)
		assert.Empty(t, body)
	})
}

// TestCompressionStream checks that every flushed event of a compressed stream can be read right away, before the
// response ends, and that write deadlines still reach the connection.
func TestCompressionStream(t *testing.T) {
	t.Parallel()
	next := make(chan struct{})
	done := make(chan struct{})
	handler := withCompression(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		rc := http.NewResponseController(w)
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			assert.NoError(t, rc.SetWriteDeadline(time.Now().Add(time.Second)))
			_, err := io.WriteString(w, "data: "+strings.Repeat("x", i+1)+"\n\n")
			assert.NoError(t, err)
			assert.NoError(t, rc.Flush())
			select {
			case <-next:
			case <-r.Context().Done():
				return
			}
		}
	}))
	srv := httptest.NewServer(handler)
	defer srv.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	require.NoError(t, err)
	// Setting the header turns off the transport's transparent decompression, so the encoding can be checked.
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	assert.Equal(t, "gzip", res.Header.Get("Content-Encoding"))

	zr, err := gzip.NewReader(res.Body)
	require.NoError(t, err)
	lines := bufio.NewReader(zr)
	for i := range 3 {
		line, err := lines.ReadString('\n')
		require.NoError(t, err)
		assert.Equal(t, "data: "+strings.Repeat("x", i+1)+"\n", line)
		_, _ = lines.ReadString('\n')
		next <- struct{}{}
	}
	<-done
	rest, err := io.ReadAll(lines)
	require.NoError(t, err)
	assert.Empty(t, rest)
}
