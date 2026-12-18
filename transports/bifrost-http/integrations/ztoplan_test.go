package integrations

import (
	"context"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fasthttp/router"
	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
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
