package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terraincognita07/pcloud-mcp/internal/download"
	"github.com/terraincognita07/pcloud-mcp/internal/localdir"
	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
	"github.com/terraincognita07/pcloud-mcp/internal/safepath"
	"github.com/terraincognita07/pcloud-mcp/internal/scope"
)

// inputError is a refusal of the arguments before anything was sent to pCloud.
type inputError string

func (e inputError) Error() string { return string(e) }

func badInput(format string, args ...any) error {
	return inputError(fmt.Sprintf(format, args...))
}

// logFailedCalls reports each failed tool call to logger. It is a middleware so
// that it also sees the calls the SDK refuses before they reach a handler.
func logFailedCalls(logger *slog.Logger) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			if !ok {
				return next(ctx, method, req)
			}
			start := time.Now()
			res, err := next(ctx, method, req)
			failure := err
			if r, ok := res.(*mcp.CallToolResult); ok && r != nil && failure == nil {
				failure = r.GetError()
			}
			if failure != nil {
				logger.Warn("tool call failed", "tool", call.Name, "reason", reason(failure), "ms", time.Since(start).Milliseconds())
			}
			return res, err
		}
	}
}

// reason names the kind of failure for the log. The error text itself stays out
// of it: it can contain file names, local paths and links that open a file.
func reason(err error) string {
	kind := "other"
	var api *pcloud.APIError
	var status pcloud.HTTPStatusError
	var input inputError
	switch {
	case errors.As(err, &api):
		kind = fmt.Sprintf("pcloud %s: result %d", api.Method, api.Result)
	case errors.As(err, &status):
		kind = fmt.Sprintf("pcloud answered HTTP %d", int(status))
	case errors.As(err, &input), strings.HasPrefix(err.Error(), "validating "): // the SDK's schema check
		kind = "invalid arguments"
	case errors.Is(err, pcloud.ErrStalled):
		kind = "pcloud went silent"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		kind = "cancelled by the client"
	case errors.Is(err, pcloud.ErrNameTaken), errors.Is(err, download.ErrExists):
		kind = "name already taken"
	case errors.Is(err, scope.ErrOutside), errors.Is(err, scope.ErrScopeFolder), errors.Is(err, scope.ErrLinkUnverifiable):
		kind = "refused by the pCloud folder limit"
	case errors.Is(err, localdir.ErrNotFile):
		kind = "not a regular file"
	case errors.Is(err, localdir.ErrOutside), errors.Is(err, localdir.ErrOff):
		kind = "local folder not allowed"
	case errors.Is(err, safepath.ErrUnsafeName):
		kind = "unsafe name"
	}
	if errors.Is(err, pcloud.ErrOutcomeUnknown) {
		kind += ", outcome unknown"
	}
	return kind
}
