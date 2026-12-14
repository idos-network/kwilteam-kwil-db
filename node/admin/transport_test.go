package adminclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAdminRedirect(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/rpc/v1" || r.Method != http.MethodPost || r.ContentLength <= 0 || r.Header.Get("Authorization") == "" {
			t.Error("expected authenticated JSON-RPC POST to /rpc/v1")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := NewClient(ctx, server.URL, WithPass("fixture"))
	require.NoError(t, err)
	_, err = client.Ping(ctx)
	require.ErrorContains(t, err, "admin RPC redirects are disabled")
	require.Equal(t, int32(1), requests.Load())
}

func TestAdminTransport(t *testing.T) {
	pass := WithPass("fixture")
	for _, tt := range []struct {
		target  string
		option  Opt
		wantErr string
	}{
		{"admin.example:8584", pass, "https://"},
		{"http://192.0.2.1:8584", pass, "https://"},
		{"http://[2001:db8::1]", pass, "https://"},
		{"localhost", pass, "https://"},
		{"http://user:fixture@admin.example", nil, "userinfo"},
		{"admin.example", WithTLS("ca.pem", "", ""), "https://"},
		{"http://127.0.0.1", WithTLS("", "key.pem", "cert.pem"), "https://"},
		{"unix:///tmp/test.socket", WithTLS("ca.pem", "", ""), "https://"},
		{"admin.example", nil, ""},
		{"https://admin.example", pass, ""},
		{"127.0.0.1:8584", pass, ""},
		{"http://[::1]:8584", pass, ""},
		{"/tmp/test.socket", pass, ""},
		{"unix:///tmp/test.socket", pass, ""},
	} {
		name := "allow/"
		if tt.wantErr != "" {
			name = "reject/"
		}
		t.Run(name+tt.target, func(t *testing.T) {
			var opts []Opt
			if tt.option != nil {
				opts = append(opts, tt.option)
			}
			client, err := NewClient(context.Background(), tt.target, opts...)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.NotContains(t, err.Error(), "fixture")
				require.Nil(t, client)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, client)
		})
	}
}
