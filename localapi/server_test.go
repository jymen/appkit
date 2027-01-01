package localapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBoundary(t *testing.T) {
	token := strings.Repeat("x", 32)
	calls := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(204) })
	srv, err := New(8080, token, handler)
	if err != nil || srv.Addr != "127.0.0.1:8080" {
		t.Fatal(err)
	}
	for _, auth := range []string{"", "Bearer wrong", "Bearer " + token} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Authorization", auth)
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, req)
		if auth != "Bearer "+token && rec.Code != 401 {
			t.Fatal(rec.Code)
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}
