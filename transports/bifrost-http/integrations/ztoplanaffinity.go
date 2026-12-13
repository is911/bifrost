package integrations

import (
	"strings"

	"github.com/bytedance/sonic"
	"github.com/bytedance/sonic/ast"
	"github.com/valyala/fasthttp"
)

// setZtoPlanAffinity runs after the gateway consumes its own session ID and
// strips inbound headers. Use only Zto's pseudonymous per-conversation key
// for upstream cache routing. Never forward arbitrary client header values.
func setZtoPlanAffinity(ctx *fasthttp.RequestCtx, headers map[string]string) bool {
	const modeHeader = "X-Zto-Cache-Affinity"
	mode := ctx.Request.Header.Peek(modeHeader)
	if mode != nil && len(ctx.Request.Header.PeekAll(modeHeader)) != 1 {
		return false
	}
	switch string(mode) {
	case "off":
		return true
	case "", "session", "thread":
	default:
		return false
	}

	// The passthrough router has validated the JSON. Copy only the field
	// so the header remains valid after the request buffer is released.
	node, err := sonic.GetWithOptions(ctx.Request.Body(), ast.SearchOptions{CopyReturn: true}, "prompt_cache_key")
	if err != nil {
		return true
	}
	key, err := node.StrictString()
	if err != nil || len(key) != 36 || !strings.HasPrefix(key, "zto-") ||
		strings.Trim(key[4:], "0123456789abcdef") != "" {
		// A missing key or a custom format retains body-only behavior.
		return true
	}
	headers["session-id"] = key
	if string(mode) == "thread" {
		headers["thread-id"] = key
		headers["x-client-request-id"] = key
	}
	return true
}
