package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/fakeyanss/jt808-server-go/internal/config"
	"github.com/fakeyanss/jt808-server-go/internal/observability"
	"github.com/fakeyanss/jt808-server-go/internal/runtime"
)

func testOptions(token string, rate float64, burst int) config.AdminOptions {
	return config.AdminOptions{
		Addr:          "127.0.0.1:0",
		Token:         token,
		RatePerSecond: rate,
		Burst:         burst,
		KeyBy:         config.AdminRateKeyBySource,
	}
}

func doRequest(t *testing.T, handler http.Handler, method, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func decodeError(t *testing.T, recorder *httptest.ResponseRecorder) errorBody {
	t.Helper()
	require.Equal(t, "application/json; charset=utf-8", recorder.Header().Get("Content-Type"))
	var body errorBody
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	return body
}

func TestAdminHealthzIsPublic(t *testing.T) {
	serv := NewServer(testOptions("secret", 10, 20), Dependencies{})
	recorder := doRequest(t, serv.Handler(), http.MethodGet, "/healthz", "")
	require.Equal(t, http.StatusOK, recorder.Code)
	require.JSONEq(t, `{"status":"ok"}`, recorder.Body.String())
}

func TestAdminAuthRejectsMissingAndInvalidToken(t *testing.T) {
	serv := NewServer(testOptions("secret", 10, 20), Dependencies{})

	recorder := doRequest(t, serv.Handler(), http.MethodGet, "/ping", "")
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	require.Equal(t, codeUnauthorized, decodeError(t, recorder).Code)

	recorder = doRequest(t, serv.Handler(), http.MethodGet, "/ping", "wrong")
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	require.Equal(t, codeUnauthorized, decodeError(t, recorder).Code)

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.Header.Set("Authorization", "Basic secret")
	recorder = httptest.NewRecorder()
	serv.Handler().ServeHTTP(recorder, req)
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	require.Equal(t, codeUnauthorized, decodeError(t, recorder).Code)
}

func TestAdminAuthAcceptsValidToken(t *testing.T) {
	serv := NewServer(testOptions("secret", 10, 20), Dependencies{})
	recorder := doRequest(t, serv.Handler(), http.MethodGet, "/ping", "secret")
	require.Equal(t, http.StatusOK, recorder.Code)
	require.JSONEq(t, `{"status":"ok"}`, recorder.Body.String())
}

func TestAdminRateLimitBySource(t *testing.T) {
	serv := NewServer(testOptions("secret", 1, 1), Dependencies{})

	recorder := doRequest(t, serv.Handler(), http.MethodGet, "/ping", "secret")
	require.Equal(t, http.StatusOK, recorder.Code)

	recorder = doRequest(t, serv.Handler(), http.MethodGet, "/ping", "secret")
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.NotEmpty(t, recorder.Header().Get("Retry-After"))
	require.Equal(t, codeRateLimited, decodeError(t, recorder).Code)
}

func TestAdminUnknownRouteUsesJSONError(t *testing.T) {
	serv := NewServer(testOptions("secret", 10, 20), Dependencies{})
	recorder := doRequest(t, serv.Handler(), http.MethodGet, "/missing", "secret")
	require.Equal(t, http.StatusNotFound, recorder.Code)
	require.Equal(t, codeNotFound, decodeError(t, recorder).Code)
}

func TestAdminReadyzReflectsFailedChecks(t *testing.T) {
	serv := NewServer(testOptions("secret", 10, 20), Dependencies{
		Probes: &observability.Provider{Checks: []observability.Check{
			{Name: "database", Fn: func(context.Context) error { return errors.New("database is down") }},
		}},
	})

	recorder := doRequest(t, serv.Handler(), http.MethodGet, "/readyz", "")
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"status":"not ready"`)
	require.Contains(t, recorder.Body.String(), `"name":"database"`)
	require.Contains(t, recorder.Body.String(), "database is down")
}

func TestAdminReadyzDefaultsToReady(t *testing.T) {
	serv := NewServer(testOptions("secret", 10, 20), Dependencies{})
	recorder := doRequest(t, serv.Handler(), http.MethodGet, "/readyz", "")
	require.Equal(t, http.StatusOK, recorder.Code)
	require.JSONEq(t, `{"status":"ready","checks":[]}`, recorder.Body.String())
}

func TestAdminMetricsRequiresToken(t *testing.T) {
	serv := NewServer(testOptions("secret", 10, 20), Dependencies{
		Probes: &observability.Provider{
			Role:   observability.RoleGateway,
			Groups: []observability.Group{observability.GroupSessions},
		},
	})

	recorder := doRequest(t, serv.Handler(), http.MethodGet, "/metrics", "")
	require.Equal(t, http.StatusUnauthorized, recorder.Code)

	recorder = doRequest(t, serv.Handler(), http.MethodGet, "/metrics", "wrong")
	require.Equal(t, http.StatusUnauthorized, recorder.Code)

	recorder = doRequest(t, serv.Handler(), http.MethodGet, "/metrics", "secret")
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "text/plain; version=0.0.4; charset=utf-8", recorder.Header().Get("Content-Type"))
	require.Contains(t, recorder.Body.String(), `jt808_sessions_connected{role="gateway"} 0`)
	require.NotContains(t, recorder.Body.String(), "jt808_attachments_completed_total")
	require.NotContains(t, recorder.Body.String(), "jt808_outbox_pending")
}

// token 为空表示整个管理面免鉴权：指标与运维路由都不要求 Authorization。
func TestAdminAuthDisabledWhenTokenEmpty(t *testing.T) {
	serv := NewServer(testOptions("", 100, 200), Dependencies{
		Conn: runtime.NewConnectionRegistry(),
		Probes: &observability.Provider{
			Role:   observability.RoleStandalone,
			Groups: []observability.Group{observability.GroupSessions},
		},
		Role: observability.RoleStandalone,
		Ops:  true,
	})

	for _, path := range []string{"/healthz", "/readyz", "/ping", "/metrics", "/sessions"} {
		recorder := doRequest(t, serv.Handler(), http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, recorder.Code, "path=%s", path)
	}
}

// 会话与历史接口只在 control 角色注册；其它角色只保留探针与指标。
func TestAdminOpsRoutesOnlyForControlRole(t *testing.T) {
	gateway := NewServer(testOptions("secret", 100, 200), Dependencies{
		Role: observability.RoleGateway,
	})
	recorder := doRequest(t, gateway.Handler(), http.MethodGet, "/sessions", "secret")
	require.Equal(t, http.StatusNotFound, recorder.Code)
	recorder = doRequest(t, gateway.Handler(), http.MethodGet, "/metrics", "secret")
	require.Equal(t, http.StatusOK, recorder.Code)

	control := NewServer(testOptions("secret", 100, 200), Dependencies{
		Conn: runtime.NewConnectionRegistry(),
		Role: observability.RoleControl,
		Ops:  true,
	})
	recorder = doRequest(t, control.Handler(), http.MethodGet, "/sessions", "secret")
	require.Equal(t, http.StatusOK, recorder.Code)
}
