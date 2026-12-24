package bifrost

import (
	"net/http"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
)

// ztoPlanUpstreamURL is the fixed OpenAI host the ZTO plan transport forwards to.
const ztoPlanUpstreamURL = "https://api.openai.com"

// ztoPlanDestination reports whether req is one of the two ZTO plan passthrough operations
// bound for its fixed public OpenAI host. The transport prepares these requests with key
// selection skipped and the plan bearer in Authorization, so the virtual-key host-override
// refusal can admit them without allowing a caller-selected upstream host.
func ztoPlanDestination(ctx *schemas.BifrostContext, req *schemas.BifrostPassthroughRequest) bool {
	if ctx == nil || req == nil || req.UpstreamURL != ztoPlanUpstreamURL ||
		req.Provider != schemas.OpenAI || req.BaseProvider != schemas.OpenAI ||
		req.APIVersion != "" || req.RawQuery != "" || passthroughCarriesMethodOverride(ctx, req) {
		return false
	}
	skip, _ := ctx.Value(schemas.BifrostContextKeySkipKeySelection).(bool)
	if !skip {
		return false
	}
	if !((req.Method == http.MethodGet && req.Path == "/v1/models") ||
		(req.Method == http.MethodPost && req.Path == "/v1/responses")) {
		return false
	}
	for name, value := range req.SafeHeaders {
		if strings.EqualFold(name, "authorization") && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}
