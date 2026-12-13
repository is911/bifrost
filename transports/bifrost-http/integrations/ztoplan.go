package integrations

import (
	"strings"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/tidwall/gjson"
	"github.com/valyala/fasthttp"
)

const (
	ztoPrefix   = "/zto_chatgpt"
	ztoPlanHost = "https://api.openai.com"
)

// NewZtoPlanRouter carries Zto's user-authorized ChatGPT plan traffic through
// the normal passthrough plugins. Sign-in and token renewal stay on the client.
func NewZtoPlanRouter(client *bifrost.Bifrost, store lib.HandlerStore, resolver AccessResolver, logger schemas.Logger) *PassthroughRouter {
	return NewPassthroughRouter(client, store, resolver, logger, &PassthroughConfig{
		Provider:    schemas.OpenAI,
		UpstreamURL: ztoPlanHost,
		StripPrefix: []string{ztoPrefix},
		AllowedRoutes: []PassthroughRoute{
			{Method: fasthttp.MethodGet, Path: ztoPrefix + "/v1/models"},
			{Method: fasthttp.MethodPost, Path: ztoPrefix + "/v1/responses"},
		},
		ModelFreePath: func(method, path string) bool { return method == fasthttp.MethodGet && path == "/v1/models" },
		ModelList: func(method, path string) schemas.PassthroughModelListFilter {
			if method == fasthttp.MethodGet && path == "/v1/models" {
				return filterCodexModelList
			}
			return nil
		},
	})
}

// The public Responses API validates the access token and its plan grant.
// Reject conventional API keys locally, and never select a gateway key.
func prepareZtoPlan(ctx *fasthttp.RequestCtx, bf *schemas.BifrostContext, auth string, headers map[string]string, model string, stream bool) *schemas.BifrostError {
	token, bearer := strings.CutPrefix(auth, "Bearer ")
	if !bearer || token == "" || strings.ContainsAny(token, " \t,\r\n") || strings.HasPrefix(strings.ToLower(token), "sk-") ||
		len(ctx.Request.Header.PeekAll("Authorization")) != 1 || (strings.HasPrefix(token, "eyJ") && !isChatGPTBearer(auth)) {
		return newBifrostErrorWithCode(nil, "Zto requires a ChatGPT plan credential", fasthttp.StatusUnauthorized)
	}
	if !strings.HasPrefix(string(ctx.Request.Header.Peek("x-bf-vk")), "sk-bf-") || len(ctx.Request.Header.PeekAll("x-bf-vk")) != 1 {
		return newBifrostErrorWithCode(nil, "Zto requires a Bifrost virtual key", fasthttp.StatusUnauthorized)
	}
	if len(ctx.URI().QueryString()) != 0 || len(ctx.Request.Header.Peek("x-bf-direct-key")) != 0 ||
		len(ctx.Request.Header.Peek("x-http-method-override")) != 0 || len(ctx.Request.Header.Peek("x-http-method")) != 0 ||
		len(ctx.Request.Header.Peek("x-method-override")) != 0 {
		return newBifrostErrorWithCode(nil, "Zto plan routes do not accept overrides", fasthttp.StatusBadRequest)
	}
	if ctx.IsPost() {
		body := ctx.Request.Body()
		if model == "" || strings.Contains(model, "/") || !stream || gjson.GetBytes(body, "stream").Type != gjson.True ||
			gjson.GetBytes(body, "store").Type != gjson.False || !gjson.GetBytes(body, "input").IsArray() {
			return newBifrostErrorWithCode(nil, "Zto requires a native model, input array, stream=true and store=false", fasthttp.StatusBadRequest)
		}
	}
	// The session and governance context has already been captured.
	// Build the upstream header set independently of the caller's headers.
	clear(headers)
	headers["authorization"] = auth
	headers["content-type"] = "application/json"
	if ctx.IsPost() {
		headers["accept"] = "text/event-stream"
		if !setZtoPlanAffinity(ctx, headers) {
			return newBifrostErrorWithCode(nil, "invalid Zto cache affinity mode", fasthttp.StatusBadRequest)
		}
	}
	bf.SetValue(schemas.BifrostContextKeySkipKeySelection, true)
	return nil
}
