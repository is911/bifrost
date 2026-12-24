package integrations

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fasthttp/router"
	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	configtables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib/libtest"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

const planBody = `{"model":"gpt-test","input":[{"role":"user","content":"Hello"}],"store":false,"stream":true}`

func TestZtoPlanRoutes(t *testing.T) {
	plugin := &codexPassthroughReceipt{}
	client, err := bifrost.Init(context.Background(), schemas.BifrostConfig{Account: codexPassthroughAccount{}, LLMPlugins: []schemas.LLMPlugin{plugin}, Logger: bifrost.NewNoOpLogger()})
	require.NoError(t, err)
	defer client.Shutdown()
	r := router.New()
	NewZtoPlanRouter(client, &mockHandlerStore{}, nil, &testLogger{}).RegisterRoutes(r)
	for _, tc := range []struct {
		method, path, auth, vk, body, override string
		status                                 int
	}{
		{"GET", "/models", "Bearer grant", "sk-bf-test", "", "", 403},
		{"POST", "/responses", "Bearer grant", "sk-bf-test", planBody, "", 403},
		{"GET", "/models", "Bearer sk-test", "sk-bf-test", "", "", 401},
		{"POST", "/responses", "Bearer sk-test", "sk-bf-test", planBody, "", 401},
		{"POST", "/responses", "", "sk-bf-test", planBody, "", 401},
		{"POST", "/responses", "Bearer grant", "", planBody, "", 401},
		{"POST", "/responses", "Bearer fixture", "sk-bf-test", planBody, "X-Zto-Cache-Affinity", 400},
		{"POST", "/responses", "Bearer grant", "sk-bf-test", planBody, "x-bf-direct-key", 400},
		{"POST", "/responses", "Bearer grant", "sk-bf-test", planBody, "x-model-provider", 400},
		{"POST", "/responses", "Bearer grant", "sk-bf-test", planBody, "x-http-method-override", 400},
		{"POST", "/responses", "Bearer grant", "sk-bf-test", `{"input":[],"model":"gpt-test","store":true,"stream":true}`, "", 400},
		{"POST", "/responses", "Bearer grant", "sk-bf-test", `{"input":[],"model":"gpt-test","store":false}`, "", 400},
		{"POST", "/chat/completions", "Bearer grant", "sk-bf-test", planBody, "", 404},
	} {
		t.Run(tc.method+tc.path+tc.override, func(t *testing.T) {
			plugin.request = nil
			var ctx fasthttp.RequestCtx
			ctx.Request.SetRequestURI("/zto_chatgpt/v1" + tc.path)
			ctx.Request.Header.SetMethod(tc.method)
			ctx.Request.Header.Set("Authorization", tc.auth)
			ctx.Request.Header.Set("x-bf-vk", tc.vk)
			ctx.Request.Header.Set("cookie", "test")
			ctx.Request.Header.SetContentType("application/json")
			if tc.override != "" {
				ctx.Request.Header.Set(tc.override, "true")
			}
			ctx.Request.SetBodyString(tc.body)
			r.Handler(&ctx)
			require.Equal(t, tc.status, ctx.Response.StatusCode(), string(ctx.Response.Body()))
			if tc.status != 403 {
				require.Nil(t, plugin.request)
				return
			}
			require.Contains(t, string(ctx.Response.Body()), "synthetic policy denial")
			require.NotNil(t, plugin.request)
			req := plugin.request.PassthroughRequest
			require.True(t, plugin.skipKeySelection)
			require.Equal(t, "https://api.openai.com", req.UpstreamURL)
			require.Equal(t, "/v1"+tc.path, req.Path)
			require.Equal(t, tc.auth, req.SafeHeaders["authorization"])
			require.NotContains(t, req.SafeHeaders, "x-bf-vk")
			require.NotContains(t, req.SafeHeaders, "cookie")
			require.Equal(t, tc.body, string(req.Body))
			require.Equal(t, tc.method == "GET", plugin.skipModelCheck)
			require.Equal(t, tc.method == "GET", plugin.modelListFilter != nil)
			if tc.method == "POST" {
				require.Equal(t, schemas.PassthroughStreamRequest, plugin.request.RequestType)
				require.Equal(t, "gpt-test", req.Model)
			}
		})
	}
}

type ztoPlanUpstreamHit struct {
	method, host, path, query, body string
	headers                         http.Header
}

type ztoPlanUpstreamFixture struct {
	mu     sync.Mutex
	hits   []ztoPlanUpstreamHit
	server *httptest.Server
	proxy  *httptest.Server
}

func newZtoPlanUpstreamFixture(t *testing.T) *ztoPlanUpstreamFixture {
	t.Helper()
	f := &ztoPlanUpstreamFixture{}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.hits = append(f.hits, ztoPlanUpstreamHit{
			method: r.Method, host: r.Host, path: r.URL.Path, query: r.URL.RawQuery, body: string(body),
			headers: r.Header.Clone(),
		})
		f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"slug":"gpt-5-codex","display_name":"GPT-5 Codex"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.completed\n")
			_, _ = io.WriteString(w, `data: {"type":"response.completed","response":{"id":"resp_zto_fixture","model":"gpt-test"}}`)
			_, _ = io.WriteString(w, "\n\n")
		default:
			http.Error(w, "unexpected upstream route", http.StatusBadGateway)
		}
	}))
	t.Cleanup(f.server.Close)
	f.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		target, err := net.Dial("tcp", f.server.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = target.Close()
			return
		}
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() {
			_, _ = io.Copy(target, client)
			_ = target.Close()
		}()
		go func() {
			_, _ = io.Copy(client, target)
			_ = client.Close()
		}()
	}))
	t.Cleanup(f.proxy.Close)
	return f
}

func (f *ztoPlanUpstreamFixture) take() []ztoPlanUpstreamHit {
	f.mu.Lock()
	defer f.mu.Unlock()
	got := append([]ztoPlanUpstreamHit(nil), f.hits...)
	f.hits = nil
	return got
}

type ztoPlanProxyAccount struct {
	codexPassthroughAccount
	proxyURL    string
	passthrough *schemas.PassthroughPolicy
}

func (a ztoPlanProxyAccount) GetKeysForProvider(context.Context, schemas.ModelProvider) ([]schemas.Key, error) {
	return []schemas.Key{{
		ID: "zto-plan-operator-key", Value: *schemas.NewSecretVar("sk-operator-must-not-reach-upstream"),
		Models: schemas.WhiteList{"*"}, Weight: 1,
	}}, nil
}

func (a ztoPlanProxyAccount) GetConfigForProvider(schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	network := schemas.DefaultNetworkConfig
	network.MaxRetries = 0
	network.InsecureSkipVerify = true
	return &schemas.ProviderConfig{
		NetworkConfig: network,
		ProxyConfig: &schemas.ProxyConfig{
			Type: schemas.HTTPProxy,
			URL:  schemas.NewSecretVar(a.proxyURL),
		},
		Passthrough:              a.passthrough,
		ConcurrencyAndBufferSize: schemas.DefaultConcurrencyAndBufferSize,
	}, nil
}

type ztoPlanPrecondition struct {
	hasVirtualKey bool
	skipSelection bool
	upstreamURL   string
}

type ztoPlanPreconditionObserver struct {
	seen chan ztoPlanPrecondition
}

func newZtoPlanPreconditionObserver() *ztoPlanPreconditionObserver {
	return &ztoPlanPreconditionObserver{seen: make(chan ztoPlanPrecondition, 1)}
}

func (*ztoPlanPreconditionObserver) GetName() string { return "zto-plan-precondition-observer" }
func (*ztoPlanPreconditionObserver) Cleanup() error  { return nil }
func (*ztoPlanPreconditionObserver) PreRequestHook(*schemas.BifrostContext, *schemas.BifrostRequest) error {
	return nil
}
func (p *ztoPlanPreconditionObserver) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	var got ztoPlanPrecondition
	if grant := ctx.Grant(); grant != nil {
		if identity := grant.Identity(); identity != nil && identity.VirtualKey() != nil {
			got.hasVirtualKey = true
		}
	}
	got.skipSelection, _ = ctx.Value(schemas.BifrostContextKeySkipKeySelection).(bool)
	if req != nil && req.PassthroughRequest != nil {
		got.upstreamURL = req.PassthroughRequest.UpstreamURL
	}
	select {
	case p.seen <- got:
	default:
	}
	return req, nil, nil
}
func (*ztoPlanPreconditionObserver) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, err, nil
}

type ztoPlanDestinationMutator struct {
	upstreamURL string
}

func (*ztoPlanDestinationMutator) GetName() string { return "zto-plan-destination-mutator" }
func (*ztoPlanDestinationMutator) Cleanup() error  { return nil }
func (*ztoPlanDestinationMutator) PreRequestHook(*schemas.BifrostContext, *schemas.BifrostRequest) error {
	return nil
}
func (m *ztoPlanDestinationMutator) PreLLMHook(_ *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	if req != nil && req.PassthroughRequest != nil {
		req.PassthroughRequest.UpstreamURL = m.upstreamURL
	}
	return req, nil, nil
}
func (*ztoPlanDestinationMutator) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, err, nil
}

type ztoPlanAdmissionHarness struct {
	upstream *ztoPlanUpstreamFixture
	api      *router.Router
	observer *ztoPlanPreconditionObserver
}

type ztoPlanHarnessOptions struct {
	allowedModels schemas.WhiteList
	passthrough   *schemas.PassthroughPolicy
}

func newZtoPlanAdmissionHarness(t *testing.T, extraPlugins ...schemas.LLMPlugin) *ztoPlanAdmissionHarness {
	t.Helper()
	return newZtoPlanAdmissionHarnessWithOptions(t, ztoPlanHarnessOptions{}, extraPlugins...)
}

func newZtoPlanAdmissionHarnessWithOptions(t *testing.T, options ztoPlanHarnessOptions, extraPlugins ...schemas.LLMPlugin) *ztoPlanAdmissionHarness {
	t.Helper()
	allowedModels := options.allowedModels
	if allowedModels == nil {
		allowedModels = schemas.WhiteList{"*"}
	}
	upstream := newZtoPlanUpstreamFixture(t)
	cfg := libtest.FileOnlyGovernance(t,
		libtest.WithSettings(t, &lib.Config{}, libtest.Settings{Client: &configstore.ClientConfig{}}),
		map[schemas.ModelProvider]configstore.ProviderConfig{schemas.OpenAI: {}},
		map[schemas.ModelProvider][]schemas.Key{schemas.OpenAI: {{
			ID: "zto-plan-operator-key", Value: *schemas.NewSecretVar("sk-operator-must-not-reach-upstream"),
			Models: schemas.WhiteList{"*"}, Weight: 1,
		}}},
		&configstore.GovernanceConfig{VirtualKeys: []configtables.TableVirtualKey{{
			ID: "zto-plan-test-vk", Name: "zto-plan-test-vk",
			Value:    *schemas.NewSecretVar("sk-bf-zto-plan-test"),
			IsActive: new(true),
			ProviderConfigs: []configtables.TableVirtualKeyProviderConfig{{
				Provider: string(schemas.OpenAI), AllowedModels: allowedModels, AllowAllKeys: true,
			}},
		}}},
	)
	governancePlugin, err := governance.Init(t.Context(), nil, bifrost.NewNoOpLogger(), nil, cfg.LiveStore, nil, nil)
	require.NoError(t, err)
	observer := newZtoPlanPreconditionObserver()
	plugins := make([]schemas.LLMPlugin, 0, 2+len(extraPlugins))
	plugins = append(plugins, governancePlugin, observer)
	plugins = append(plugins, extraPlugins...)
	client, err := bifrost.Init(context.Background(), schemas.BifrostConfig{
		Account:    ztoPlanProxyAccount{proxyURL: upstream.proxy.URL, passthrough: options.passthrough},
		LLMPlugins: plugins,
		Logger:     bifrost.NewNoOpLogger(),
	})
	require.NoError(t, err)
	t.Cleanup(func() { client.Shutdown() })
	api := router.New()
	NewZtoPlanRouter(client, &mockHandlerStore{}, nil, &testLogger{}).RegisterRoutes(api)
	return &ztoPlanAdmissionHarness{upstream: upstream, api: api, observer: observer}
}

func (h *ztoPlanAdmissionHarness) takePrecondition(t *testing.T) ztoPlanPrecondition {
	t.Helper()
	select {
	case got := <-h.observer.seen:
		return got
	default:
		t.Fatal("no admission precondition was observed")
		return ztoPlanPrecondition{}
	}
}

type ztoPlanRequestSpec struct {
	method, path, body, affinity string
	authorization, virtualKey    string
	headers                      map[string]string
}

func sendZtoPlanRequest(t *testing.T, api *router.Router, method, path, body, affinity string) (int, string) {
	t.Helper()
	return sendZtoPlanRequestSpec(t, api, ztoPlanRequestSpec{
		method: method, path: path, body: body, affinity: affinity,
		authorization: "Bearer plan-fixture", virtualKey: "sk-bf-zto-plan-test",
	})
}

func sendZtoPlanRequestSpec(t *testing.T, api *router.Router, spec ztoPlanRequestSpec) (int, string) {
	t.Helper()
	var ctx fasthttp.RequestCtx
	ctx.Request.Header.SetMethod(spec.method)
	ctx.Request.SetRequestURI("/zto_chatgpt" + spec.path)
	if spec.authorization != "" {
		ctx.Request.Header.Set("Authorization", spec.authorization)
	}
	if spec.virtualKey != "" {
		ctx.Request.Header.Set("x-bf-vk", spec.virtualKey)
	}
	ctx.Request.Header.Set("cookie", "must-not-forward")
	ctx.Request.Header.Set("x-caller-leak", "must-not-forward")
	ctx.Request.Header.SetContentType("application/json")
	if spec.affinity != "" {
		ctx.Request.Header.Set("x-zto-cache-affinity", spec.affinity)
	}
	for name, value := range spec.headers {
		ctx.Request.Header.Set(name, value)
	}
	if spec.body != "" {
		ctx.Request.SetBodyString(spec.body)
	}
	api.Handler(&ctx)
	return ctx.Response.StatusCode(), string(ctx.Response.Body())
}

// TestZtoPlanTransportToCoreAdmission drives real HTTP routing through real core admission with
// a settled virtual-key grant. The CONNECT proxy keeps the exact public UpstreamURL under test
// while routing the provider dial to the loopback TLS fixture. Each case gets its own router,
// governance store and upstream.
func TestZtoPlanTransportToCoreAdmission(t *testing.T) {
	responsesBody := strings.TrimSuffix(planBody, "}") + `,"prompt_cache_key":"` + ztoTestCacheKey + `"}`
	for _, tc := range []struct {
		name, method, path, body, affinity, wantResponse string
	}{
		{"models", http.MethodGet, "/v1/models", "", "", "gpt-5-codex"},
		{"responses stream", http.MethodPost, "/v1/responses", responsesBody, "session", "response.completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newZtoPlanAdmissionHarness(t)
			status, respBody := sendZtoPlanRequest(t, h.api, tc.method, tc.path, tc.body, tc.affinity)
			require.Equal(t, fasthttp.StatusOK, status, respBody)
			require.Contains(t, respBody, tc.wantResponse)

			pre := h.takePrecondition(t)
			require.True(t, pre.hasVirtualKey, "the core gate must see a settled virtual-key grant")
			require.True(t, pre.skipSelection, "the transport must skip operator key selection")
			require.Equal(t, "https://api.openai.com", pre.upstreamURL)

			hits := h.upstream.take()
			require.Len(t, hits, 1)
			hit := hits[0]
			require.Equal(t, tc.method, hit.method)
			require.Equal(t, "api.openai.com", hit.host)
			require.Equal(t, tc.path, hit.path)
			require.Empty(t, hit.query)
			require.Equal(t, "Bearer plan-fixture", hit.headers.Get("Authorization"))
			require.NotContains(t, hit.headers.Get("Authorization"), "sk-operator")
			require.Equal(t, "application/json", hit.headers.Get("Content-Type"))
			require.Empty(t, hit.headers.Get("x-bf-vk"))
			require.Empty(t, hit.headers.Get("Cookie"))
			require.Empty(t, hit.headers.Get("x-caller-leak"))
			require.Empty(t, hit.headers.Get("x-zto-cache-affinity"))
			if tc.method == http.MethodPost {
				require.Equal(t, tc.body, hit.body)
				require.Equal(t, "text/event-stream", hit.headers.Get("Accept"))
				require.Equal(t, ztoTestCacheKey, hit.headers.Get("session-id"))
				require.Empty(t, hit.headers.Get("x-session-id"))
				require.Empty(t, hit.headers.Get("thread-id"))
			} else {
				require.Empty(t, hit.headers.Get("session-id"))
			}
		})
	}
}

// TestZtoPlanTransportToCoreRefusesChangedDestination proves the restored ZTO exception is not
// a blanket host waiver once the HTTP transport has built a governed request.
func TestZtoPlanTransportToCoreRefusesChangedDestination(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{"models", http.MethodGet, "/v1/models", ""},
		{"responses stream", http.MethodPost, "/v1/responses", planBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newZtoPlanAdmissionHarness(t, &ztoPlanDestinationMutator{upstreamURL: "https://example.invalid"})
			status, respBody := sendZtoPlanRequest(t, h.api, tc.method, tc.path, tc.body, "")
			require.Equal(t, fasthttp.StatusForbidden, status, respBody)
			require.Contains(t, respBody, "passthrough_route_not_allowed")
			require.Contains(t, respBody, "remove the upstream host override")
			pre := h.takePrecondition(t)
			require.True(t, pre.hasVirtualKey)
			require.True(t, pre.skipSelection)
			require.Equal(t, "https://api.openai.com", pre.upstreamURL)
			require.Empty(t, h.upstream.take())
		})
	}
}

// invalidZtoPlanAuthorization builds a synthetic three-part token whose issuer is not auth.openai.com.
func invalidZtoPlanAuthorization() string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://example.invalid"}`))
	return "Bearer " + header + "." + payload + ".c2ln"
}

func TestZtoPlanTransportToCoreGovernanceAndPolicy(t *testing.T) {
	t.Run("unknown virtual key is refused before upstream", func(t *testing.T) {
		h := newZtoPlanAdmissionHarness(t)
		status, body := sendZtoPlanRequestSpec(t, h.api, ztoPlanRequestSpec{
			method: http.MethodPost, path: "/v1/responses", body: planBody,
			authorization: "Bearer plan-fixture", virtualKey: "sk-bf-not-issued",
		})
		require.Equal(t, fasthttp.StatusUnauthorized, status, body)
		require.Empty(t, h.upstream.take())
	})

	t.Run("invalid plan authorization is refused before upstream", func(t *testing.T) {
		h := newZtoPlanAdmissionHarness(t)
		status, body := sendZtoPlanRequestSpec(t, h.api, ztoPlanRequestSpec{
			method: http.MethodPost, path: "/v1/responses", body: planBody,
			authorization: invalidZtoPlanAuthorization(), virtualKey: "sk-bf-zto-plan-test",
		})
		require.Equal(t, fasthttp.StatusUnauthorized, status, body)
		require.Empty(t, h.upstream.take())
	})

	t.Run("unauthorized provider is refused before upstream", func(t *testing.T) {
		h := newZtoPlanAdmissionHarness(t)
		status, body := sendZtoPlanRequestSpec(t, h.api, ztoPlanRequestSpec{
			method: http.MethodPost, path: "/v1/responses", body: planBody,
			authorization: "Bearer plan-fixture", virtualKey: "sk-bf-zto-plan-test",
			headers: map[string]string{"x-model-provider": string(schemas.Anthropic)},
		})
		require.Equal(t, fasthttp.StatusBadRequest, status, body)
		require.Empty(t, h.upstream.take())
	})

	t.Run("unexpected query is refused before upstream", func(t *testing.T) {
		h := newZtoPlanAdmissionHarness(t)
		status, body := sendZtoPlanRequest(t, h.api, http.MethodGet, "/v1/models?limit=1", "", "")
		require.Equal(t, fasthttp.StatusBadRequest, status, body)
		require.Empty(t, h.upstream.take())
	})

	t.Run("model outside the virtual key allowlist is refused", func(t *testing.T) {
		h := newZtoPlanAdmissionHarnessWithOptions(t, ztoPlanHarnessOptions{allowedModels: schemas.WhiteList{"gpt-allowed"}})
		status, body := sendZtoPlanRequest(t, h.api, http.MethodPost, "/v1/responses", planBody, "")
		require.Equal(t, fasthttp.StatusForbidden, status, body)
		require.Contains(t, body, "not allowed")
		require.Empty(t, h.upstream.take())
	})

	t.Run("explicit provider policy denies the standard route", func(t *testing.T) {
		h := newZtoPlanAdmissionHarnessWithOptions(t, ztoPlanHarnessOptions{passthrough: &schemas.PassthroughPolicy{}})
		status, body := sendZtoPlanRequest(t, h.api, http.MethodGet, "/v1/models", "", "")
		require.Equal(t, fasthttp.StatusForbidden, status, body)
		require.Contains(t, body, "passthrough_route_not_allowed")
		require.NotContains(t, body, "remove the upstream host override")
		require.Empty(t, h.upstream.take())
	})

	t.Run("explicit provider policy permits both operations", func(t *testing.T) {
		policy := &schemas.PassthroughPolicy{AllowedRoutes: []schemas.PassthroughRouteRule{
			{Methods: []string{http.MethodGet}, Path: "/v1/models"},
			{Methods: []string{http.MethodPost}, Path: "/v1/responses"},
		}}
		h := newZtoPlanAdmissionHarnessWithOptions(t, ztoPlanHarnessOptions{passthrough: policy})
		for _, tc := range []struct {
			name, method, path, body, want string
		}{
			{"models", http.MethodGet, "/v1/models", "", "gpt-5-codex"},
			{"responses stream", http.MethodPost, "/v1/responses", planBody, "response.completed"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				status, body := sendZtoPlanRequest(t, h.api, tc.method, tc.path, tc.body, "")
				require.Equal(t, fasthttp.StatusOK, status, body)
				require.Contains(t, body, tc.want)
				hits := h.upstream.take()
				require.Len(t, hits, 1)
				require.Equal(t, tc.method, hits[0].method)
				require.Equal(t, tc.path, hits[0].path)
			})
		}
	})
}

const ztoTestCacheKey = "zto-0123456789abcdef0123456789abcdef"

func TestZtoPlanCacheAffinity(t *testing.T) {
	for _, tc := range []struct {
		name, mode, key, session string
		thread, invalid          bool
	}{
		{"default", "", ztoTestCacheKey, ztoTestCacheKey, false, false},
		{"control", "off", ztoTestCacheKey, "", false, false},
		{"session", "session", ztoTestCacheKey, ztoTestCacheKey, false, false},
		{"thread", "thread", ztoTestCacheKey, ztoTestCacheKey, true, false},
		{"custom key", "", "operator-value", "", false, false},
		{"different session", "", "zto-fedcba9876543210fedcba9876543210", "zto-fedcba9876543210fedcba9876543210", false, false},
		{"unsafe key", "thread", "zto-0123456789abcdef0123456789abcd\\r\\n", "", false, false},
		{"invalid mode", "unknown", ztoTestCacheKey, "", false, true},
		{"duplicate mode", "duplicate", ztoTestCacheKey, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ctx fasthttp.RequestCtx
			ctx.Request.Header.SetMethod("POST")
			ctx.Request.Header.Set("Authorization", "Bearer grant")
			ctx.Request.Header.Set("x-bf-vk", "sk-bf-test")
			ctx.Request.Header.Set("x-session-id", "only-in-telemetry")
			ctx.Request.Header.Set("session-id", "untrusted")
			if tc.mode == "duplicate" {
				ctx.Request.Header.Add("x-zto-cache-affinity", "off")
				ctx.Request.Header.Add("x-zto-cache-affinity", "thread")
			} else if tc.mode != "" {
				ctx.Request.Header.Set("x-zto-cache-affinity", tc.mode)
			}
			body := planBody[:len(planBody)-1] + `,"prompt_cache_key":"` + tc.key + `"}`
			ctx.Request.SetBodyString(body)
			bf := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			h := map[string]string{"session-id": "untrusted", "thread-id": "untrusted", "x-client-request-id": "untrusted", "x-zto-cache-affinity": "untrusted"}
			failure := prepareZtoPlan(&ctx, bf, "Bearer grant", h, "gpt-test", true)
			if tc.invalid {
				require.NotNil(t, failure)
				require.Equal(t, 400, *failure.StatusCode)
				return
			}
			require.Nil(t, failure)
			require.Equal(t, body, string(ctx.Request.Body()))
			want := map[string]string{"authorization": "Bearer grant", "content-type": "application/json", "accept": "text/event-stream"}
			if tc.session != "" {
				want["session-id"] = tc.session
			}
			if tc.thread {
				want["thread-id"] = tc.session
				want["x-client-request-id"] = tc.session
			}
			require.Equal(t, want, h)
		})
	}
}

func BenchmarkZtoPlanAffinity(b *testing.B) {
	for _, size := range []int{8192, 330000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			var ctx fasthttp.RequestCtx
			ctx.Request.Header.SetMethod("POST")
			ctx.Request.Header.Set("Authorization", "Bearer grant")
			ctx.Request.Header.Set("x-bf-vk", "sk-bf-test")
			ctx.Request.SetBodyString(`{"input":[{"role":"developer","content":"` + strings.Repeat("A", size) + `"}],"model":"gpt-test","stream":true,"store":false,"prompt_cache_key":"` + ztoTestCacheKey + `"}`)
			bf := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
			h := make(map[string]string)
			for b.Loop() {
				if prepareZtoPlan(&ctx, bf, "Bearer grant", h, "gpt-test", true) != nil {
					b.Fatal("unexpected denial")
				}
			}
		})
	}
}
func BenchmarkZtoPlanPreparation(b *testing.B) {
	var ctx fasthttp.RequestCtx
	ctx.Request.Header.SetMethod("POST")
	ctx.Request.Header.Set("Authorization", "Bearer grant")
	ctx.Request.Header.Set("x-bf-vk", "sk-bf-test")
	ctx.Request.SetBodyString(planBody)
	bf := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	headers := make(map[string]string)
	for b.Loop() {
		if prepareZtoPlan(&ctx, bf, "Bearer grant", headers, "gpt-test", true) != nil {
			b.Fatal("unexpected denial")
		}
	}
}

// A test-only plugin redirects the approved upstream to a loopback TLS
// fixture, then records what Bifrost's telemetry plugins can observe.
type planUsagePlugin struct {
	codexPassthroughReceipt
	upstream string
	usage    chan schemas.BifrostLLMUsage
	session  string
}

func (p *planUsagePlugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	p.session, _ = ctx.Value(schemas.BifrostContextKeySessionID).(string)
	req.PassthroughRequest.UpstreamURL = p.upstream
	return req, nil, nil
}
func (p *planUsagePlugin) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, err *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	if resp != nil && resp.PassthroughResponse != nil {
		if u := resp.PassthroughResponse.PassthroughUsage; u != nil && u.LLMUsage != nil {
			select {
			case p.usage <- *u.LLMUsage:
			default:
			}
		}
	}
	return resp, err, nil
}

type planTLSAccount struct {
	codexPassthroughAccount
	cert string
}

func (a planTLSAccount) GetConfigForProvider(schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	n := schemas.DefaultNetworkConfig
	n.CACertPEM = schemas.NewSecretVar(a.cert)
	n.MaxRetries = 0
	n.AllowPrivateNetwork = true
	return &schemas.ProviderConfig{NetworkConfig: n, ConcurrencyAndBufferSize: schemas.DefaultConcurrencyAndBufferSize}, nil
}

func TestZtoPlanStreamTelemetry(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("session-id") != ztoTestCacheKey || r.Header.Get("x-session-id") != "" || r.Header.Get("x-zto-cache-affinity") != "" || r.Header.Get("thread-id") != "" {
			t.Error("unexpected affinity headers at upstream")
		}
		grant := r.Header.Get("Authorization")
		if grant != "Bearer fixture" || r.Header.Get("x-bf-vk") != "" || r.URL.Path != "/v1/responses" {
			t.Error("upstream received unexpected credentials or path")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if _, err := io.WriteString(w, `event: response.completed
data: {"type":"response.completed","response":{"id":"resp_1","model":"gpt-test","usage":{"input_tokens":11,"output_tokens":5,"total_tokens":16,"output_tokens_details":{"reasoning_tokens":3}}}}

`); err != nil {
			t.Errorf("write event: %v", err)
		}
	}))
	defer upstream.Close()
	account := planTLSAccount{cert: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw}))}
	plugin := &planUsagePlugin{upstream: upstream.URL, usage: make(chan schemas.BifrostLLMUsage, 1)}
	client, err := bifrost.Init(context.Background(), schemas.BifrostConfig{Account: account, LLMPlugins: []schemas.LLMPlugin{plugin}, Logger: bifrost.NewNoOpLogger()})
	require.NoError(t, err)
	defer client.Shutdown()
	r := router.New()
	NewZtoPlanRouter(client, &mockHandlerStore{}, nil, &testLogger{}).RegisterRoutes(r)
	var ctx fasthttp.RequestCtx
	ctx.Request.SetRequestURI("/zto_chatgpt/v1/responses")
	ctx.Request.Header.SetMethod("POST")
	ctx.Request.Header.SetContentType("application/json")
	ctx.Request.Header.Set("x-session-id", "test-session")
	ctx.Request.Header.Set("x-bf-vk", "sk-bf-test")
	ctx.Request.Header.Set("Authorization", "Bearer fixture")
	ctx.Request.Header.Set("session-id", "ignore-caller")
	ctx.Request.Header.Set("x-zto-cache-affinity", "session")
	ctx.Request.SetBodyString(planBody[:len(planBody)-1] + `,"prompt_cache_key":"` + ztoTestCacheKey + `"}`)
	r.Handler(&ctx)
	body := string(ctx.Response.Body())
	require.Equal(t, 200, ctx.Response.StatusCode(), body)
	require.Contains(t, body, "response.completed")
	require.Equal(t, "test-session", plugin.session)
	select {
	case usage := <-plugin.usage:
		require.Equal(t, 11, usage.PromptTokens)
		require.Equal(t, 5, usage.CompletionTokens)
		require.Equal(t, 16, usage.TotalTokens)
		require.NotNil(t, usage.CompletionTokensDetails)
		require.Equal(t, 3, usage.CompletionTokensDetails.ReasoningTokens)
	case <-time.After(3 * time.Second):
		t.Fatal("no token usage reached the post hook")
	}
}
