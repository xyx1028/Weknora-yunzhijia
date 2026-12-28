package gitlabwiki

import (
	"context"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"strings"
	"testing"
)

type retryTransport func(*http.Request) (*http.Response, error)

func (f retryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestMetadataGETRetriesConnectionEOF(t *testing.T) {
	calls := 0
	c := &client{baseURL: "https://gitlab.example/api/v4", token: "secret", jsonLimit: 1024, http: &http.Client{Transport: retryTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "secret", r.Header.Get("PRIVATE-TOKEN"))
		if calls < 3 {
			return nil, io.EOF
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":7}`)), Header: make(http.Header)}, nil
	})}}
	require.NoError(t, c.ping(context.Background()))
	require.Equal(t, 3, calls)
}
func TestMetadataGETDoesNotRetryAuthFailure(t *testing.T) {
	calls := 0
	c := &client{baseURL: "https://gitlab.example/api/v4", http: &http.Client{Transport: retryTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("denied")), Header: make(http.Header)}, nil
	})}}
	require.Error(t, c.ping(context.Background()))
	require.Equal(t, 1, calls)
}
func TestMetadataGETHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	c := &client{baseURL: "https://gitlab.example/api/v4", http: &http.Client{Transport: retryTransport(func(*http.Request) (*http.Response, error) { calls++; cancel(); return nil, io.EOF })}}
	require.Error(t, c.ping(ctx))
	require.Equal(t, 1, calls)
}
