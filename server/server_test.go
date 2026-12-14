package server

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
)

func TestBrowsableURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		configured, actual, want string
	}{
		{"localhost:9521", "127.0.0.1:9521", "http://localhost:9521/"},
		{"127.0.0.1:9521", "127.0.0.1:9521", "http://127.0.0.1:9521/"},
		{"0.0.0.0:9521", "0.0.0.0:9521", "http://localhost:9521/"},
		{":9521", "[::]:9521", "http://localhost:9521/"},
		{"[::1]:9521", "[::1]:9521", "http://[::1]:9521/"},
		{"localhost:0", "127.0.0.1:52123", "http://localhost:52123/"},
	}
	for _, tt := range tests {
		actual, err := net.ResolveTCPAddr("tcp", tt.actual)
		assert.NoError(t, err)
		assert.Equal(t, tt.want, browsableURL(tt.configured, actual), tt.configured)
	}
}

func TestStaticAssetCaching(t *testing.T) {
	t.Parallel()
	s, err := New(WithStaticFS(fstest.MapFS{"styles.css": {Data: []byte("body {}")}}))
	assert.NoError(t, err)

	get := func(url string) *http.Response {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		return rec.Result()
	}
	versioned := get("/static/styles.css?v=abc")
	assert.Equal(t, http.StatusOK, versioned.StatusCode)
	assert.Equal(t, "public, max-age=31536000, immutable", versioned.Header.Get("Cache-Control"))
	assert.Equal(t, "no-cache", get("/static/styles.css").Header.Get("Cache-Control"))
}
