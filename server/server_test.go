package server

import (
	"net"
	"testing"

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
