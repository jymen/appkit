// Package localapi builds a loopback-only HTTP service with caller authentication.
package localapi

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func New(port int, token string, next http.Handler) (*http.Server, error) {
	if port < 1 || port > 65535 || next == nil || len(token) < 32 || strings.ContainsAny(token, " \r\n\t") {
		return nil, errors.New("invalid port, handler or service token")
	}
	expected := []byte("Bearer " + token)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), expected) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
	return &http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", port), Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}, nil
}
