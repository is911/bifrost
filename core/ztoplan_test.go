package bifrost

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

const ztoPlanTestHost = "https://api.openai.com"

func TestZtoPlanDestination(t *testing.T) {
	newCtx := func(skipSelection bool) *schemas.BifrostContext {
		ctx := virtualKeyCaller()
		ctx.SetValue(schemas.BifrostContextKeySkipKeySelection, skipSelection)
		return ctx
	}
	newReq := func(method, path string) *schemas.BifrostPassthroughRequest {
		return &schemas.BifrostPassthroughRequest{
			Provider:     schemas.OpenAI,
			BaseProvider: schemas.OpenAI,
			Method:       method,
			Path:         path,
			UpstreamURL:  ztoPlanTestHost,
			SafeHeaders:  map[string]string{"authorization": "Bearer plan"},
		}
	}
	gate := func(ctx *schemas.BifrostContext, cfg *schemas.ProviderConfig, req *schemas.BifrostPassthroughRequest, requestType schemas.RequestType) *schemas.BifrostError {
		return passthroughGateError(ctx, schemas.OpenAI, cfg, schemas.OpenAI, requestType, req)
	}
	describe := func(err *schemas.BifrostError) string {
		if err == nil {
			return "<nil>"
		}
		status := 0
		if err.StatusCode != nil {
			status = *err.StatusCode
		}
		code, message := "", ""
		if err.Error != nil {
			message = err.Error.Message
			if err.Error.Code != nil {
				code = *err.Error.Code
			}
		}
		return fmt.Sprintf("status=%d code=%q message=%q", status, code, message)
	}
	mustAllow := func(t *testing.T, ctx *schemas.BifrostContext, cfg *schemas.ProviderConfig, req *schemas.BifrostPassthroughRequest, requestType schemas.RequestType) {
		t.Helper()
		if err := gate(ctx, cfg, req, requestType); err != nil {
			t.Fatalf("gate refused %s %s: %s", req.Method, req.Path, describe(err))
		}
	}
	mustRefuse := func(t *testing.T, ctx *schemas.BifrostContext, cfg *schemas.ProviderConfig, req *schemas.BifrostPassthroughRequest) {
		t.Helper()
		err := gate(ctx, cfg, req, schemas.PassthroughRequest)
		if err == nil {
			t.Fatalf("gate admitted %s %s to %s, want refusal", req.Method, req.Path, req.UpstreamURL)
		}
		if err.StatusCode == nil || *err.StatusCode != http.StatusForbidden ||
			err.Error == nil || err.Error.Code == nil || *err.Error.Code != "passthrough_route_not_allowed" {
			t.Fatalf("refusal = %s, want 403 passthrough_route_not_allowed", describe(err))
		}
	}

	for _, route := range []struct {
		name        string
		method      string
		path        string
		requestType schemas.RequestType
	}{
		{"models", http.MethodGet, "/v1/models", schemas.PassthroughRequest},
		{"responses unary", http.MethodPost, "/v1/responses", schemas.PassthroughRequest},
		{"responses stream", http.MethodPost, "/v1/responses", schemas.PassthroughStreamRequest},
	} {
		route := route
		t.Run("default policy "+route.name, func(t *testing.T) {
			mustAllow(t, newCtx(true), &schemas.ProviderConfig{}, newReq(route.method, route.path), route.requestType)
		})
		t.Run("explicit policy "+route.name, func(t *testing.T) {
			policy := &schemas.PassthroughPolicy{AllowedRoutes: []schemas.PassthroughRouteRule{{
				Methods: []string{route.method},
				Path:    route.path,
			}}}
			mustAllow(t, newCtx(true), &schemas.ProviderConfig{Passthrough: policy}, newReq(route.method, route.path), route.requestType)
		})
	}

	noAuthorization := newReq(http.MethodPost, "/v1/responses")
	noAuthorization.SafeHeaders = map[string]string{"content-type": "application/json"}
	wrongHost := newReq(http.MethodPost, "/v1/responses")
	wrongHost.UpstreamURL = "https://example.invalid"
	lookalikeHost := newReq(http.MethodPost, "/v1/responses")
	lookalikeHost.UpstreamURL = ztoPlanTestHost + ".evil.example"
	trailingSlashHost := newReq(http.MethodPost, "/v1/responses")
	trailingSlashHost.UpstreamURL = ztoPlanTestHost + "/"
	wrongProvider := newReq(http.MethodPost, "/v1/responses")
	wrongProvider.Provider = schemas.ModelProvider("custom")
	wrongBaseProvider := newReq(http.MethodPost, "/v1/responses")
	wrongBaseProvider.BaseProvider = schemas.Anthropic
	withQuery := newReq(http.MethodPost, "/v1/responses")
	withQuery.RawQuery = "a=b"
	wrongMethodGet := newReq(http.MethodGet, "/v1/responses")
	wrongMethodPost := newReq(http.MethodPost, "/v1/models")
	unsupportedPath := newReq(http.MethodPost, "/v1/files")
	suffixPath := newReq(http.MethodPost, "/v1/responses/compact")
	unrootedPath := newReq(http.MethodPost, "v1/responses")
	overrideHeader := newReq(http.MethodPost, "/v1/responses")
	overrideHeader.SafeHeaders = map[string]string{"authorization": "Bearer plan", "X-HTTP-Method-Override": "DELETE"}
	overrideCtx := newCtx(true)
	overrideCtx.SetValue(schemas.BifrostContextKeyExtraHeaders, map[string][]string{"x-http-method-override": {"DELETE"}})
	emptyPolicy := &schemas.ProviderConfig{Passthrough: &schemas.PassthroughPolicy{}}
	modelsOnlyPolicy := &schemas.ProviderConfig{Passthrough: &schemas.PassthroughPolicy{AllowedRoutes: []schemas.PassthroughRouteRule{{
		Methods: []string{http.MethodGet},
		Path:    "/v1/models",
	}}}}
	responsesOnlyPolicy := &schemas.ProviderConfig{Passthrough: &schemas.PassthroughPolicy{AllowedRoutes: []schemas.PassthroughRouteRule{{
		Methods: []string{http.MethodPost},
		Path:    "/v1/responses",
	}}}}
	wildcardPolicy := &schemas.ProviderConfig{Passthrough: &schemas.PassthroughPolicy{AllowedRoutes: []schemas.PassthroughRouteRule{{Path: "/**"}}}}
	caseInsensitiveAuth := newReq(http.MethodPost, "/v1/responses")
	caseInsensitiveAuth.SafeHeaders = map[string]string{"Authorization": "Bearer plan"}
	blankAuth := newReq(http.MethodPost, "/v1/responses")
	blankAuth.SafeHeaders = map[string]string{"authorization": " \t\n"}
	withAPIVersion := newReq(http.MethodPost, "/v1/responses")
	withAPIVersion.APIVersion = "v1"
	plainHTTPHost := newReq(http.MethodPost, "/v1/responses")
	plainHTTPHost.UpstreamURL = "http://api.openai.com"
	explicitPortHost := newReq(http.MethodPost, "/v1/responses")
	explicitPortHost.UpstreamURL = "https://api.openai.com:443"

	t.Run("case-insensitive authorization header", func(t *testing.T) {
		mustAllow(t, newCtx(true), &schemas.ProviderConfig{}, caseInsensitiveAuth, schemas.PassthroughRequest)
	})

	for _, tc := range []struct {
		name string
		ctx  *schemas.BifrostContext
		cfg  *schemas.ProviderConfig
		req  *schemas.BifrostPassthroughRequest
	}{
		{"missing authorization", newCtx(true), &schemas.ProviderConfig{}, noAuthorization},
		{"unapproved host", newCtx(true), &schemas.ProviderConfig{}, wrongHost},
		{"lookalike host", newCtx(true), &schemas.ProviderConfig{}, lookalikeHost},
		{"host with trailing slash", newCtx(true), &schemas.ProviderConfig{}, trailingSlashHost},
		{"wrong provider", newCtx(true), &schemas.ProviderConfig{}, wrongProvider},
		{"wrong base provider", newCtx(true), &schemas.ProviderConfig{}, wrongBaseProvider},
		{"query string", newCtx(true), &schemas.ProviderConfig{}, withQuery},
		{"GET responses", newCtx(true), &schemas.ProviderConfig{}, wrongMethodGet},
		{"POST models", newCtx(true), &schemas.ProviderConfig{}, wrongMethodPost},
		{"unsupported path", newCtx(true), &schemas.ProviderConfig{}, unsupportedPath},
		{"suffix path", newCtx(true), &schemas.ProviderConfig{}, suffixPath},
		{"unrooted path", newCtx(true), &schemas.ProviderConfig{}, unrootedPath},
		{"method override header", newCtx(true), &schemas.ProviderConfig{}, overrideHeader},
		{"method override extra headers", overrideCtx, &schemas.ProviderConfig{}, newReq(http.MethodPost, "/v1/responses")},
		{"key selection not skipped", newCtx(false), &schemas.ProviderConfig{}, newReq(http.MethodPost, "/v1/responses")},
		{"empty explicit policy", newCtx(true), emptyPolicy, newReq(http.MethodPost, "/v1/responses")},
		{"explicit policy does not list responses", newCtx(true), modelsOnlyPolicy, newReq(http.MethodPost, "/v1/responses")},
		{"explicit policy does not list models", newCtx(true), responsesOnlyPolicy, newReq(http.MethodGet, "/v1/models")},
		{"blank authorization", newCtx(true), &schemas.ProviderConfig{}, blankAuth},
		{"nonempty api version", newCtx(true), &schemas.ProviderConfig{}, withAPIVersion},
		{"plain http host", newCtx(true), &schemas.ProviderConfig{}, plainHTTPHost},
		{"explicit port host", newCtx(true), &schemas.ProviderConfig{}, explicitPortHost},
		{"explicit policy cannot waive wrong host", newCtx(true), wildcardPolicy, wrongHost},
	} {
		tc := tc
		t.Run("negative "+tc.name, func(t *testing.T) {
			mustRefuse(t, tc.ctx, tc.cfg, tc.req)
		})
	}
}

func BenchmarkZtoPlanDestination(b *testing.B) {
	ctx := virtualKeyCaller()
	ctx.SetValue(schemas.BifrostContextKeySkipKeySelection, true)
	req := &schemas.BifrostPassthroughRequest{
		Provider:     schemas.OpenAI,
		BaseProvider: schemas.OpenAI,
		Method:       http.MethodPost,
		Path:         "/v1/responses",
		UpstreamURL:  ztoPlanTestHost,
		SafeHeaders:  map[string]string{"authorization": "Bearer plan"},
	}
	for b.Loop() {
		if !ztoPlanDestination(ctx, req) {
			b.Fatal("valid ZTO plan destination rejected")
		}
	}
}
