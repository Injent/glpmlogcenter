package diagnostics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestOperatorSession(t *testing.T) {
	store, err := OpenStore(context.Background(), "", filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	config := Config{
		AppIssuer: "test-glpm", AppSigningKey: []byte("test-app-signing-key-with-32-bytes"),
		OperatorKeys: map[string]string{"operator": operatorKey}, CIKeys: map[string]string{"ci": ciKey},
	}
	server, err := NewServer(store, config)
	if err != nil {
		t.Fatal(err)
	}
	const path = "/v1/admin/session"
	request := httptest.NewRequest(http.MethodPost, "https://logcenter.example"+path, nil)
	request.Header.Set("Authorization", "Bearer "+operatorKey)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	cookies := response.Result().Cookies()
	if response.Code != http.StatusOK || len(cookies) != 1 {
		t.Fatalf("login returned %d and %d cookies", response.Code, len(cookies))
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge <= 0 ||
		cookie.Value == operatorKey {
		t.Fatal("expected a persistent, scoped cookie with a session token")
	}
	server, err = NewServer(store, config)
	if err != nil {
		t.Fatal(err)
	}
	callSession := func(method, path, site string, status int) {
		t.Helper()
		request := httptest.NewRequest(method, "https://logcenter.example"+path, nil)
		request.AddCookie(cookie)
		request.Header.Set("Sec-Fetch-Site", site)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s returned %d instead of %d", method, path, response.Code, status)
		}
	}
	callSession(http.MethodGet, "/v1/admin/me", "same-origin", http.StatusOK)
	callSession(http.MethodPost, path, "same-origin", http.StatusUnauthorized)
	callSession(http.MethodDelete, path, "cross-site", http.StatusForbidden)
	callSession(http.MethodGet, "/v1/admin/me", "same-origin", http.StatusOK)
	callSession(http.MethodDelete, path, "same-origin", http.StatusNoContent)
	callSession(http.MethodGet, "/v1/admin/me", "same-origin", http.StatusUnauthorized)
}
