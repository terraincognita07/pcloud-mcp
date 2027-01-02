package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terraincognita07/pcloud-mcp/internal/download"
	"github.com/terraincognita07/pcloud-mcp/internal/localdir"
	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
	"github.com/terraincognita07/pcloud-mcp/internal/safepath"
	"github.com/terraincognita07/pcloud-mcp/internal/scope"
)

// logged reports each failed call of h to logger.
func logged[In, Out any](logger *slog.Logger, tool string, h mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	if logger == nil {
		return h
	}
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		start := time.Now()
		res, out, err := h(ctx, req, in)
		if err != nil {
			logger.Warn("tool call failed", "tool", tool, "reason", reason(err), "ms", time.Since(start).Milliseconds())
		}
		return res, out, err
	}
}

// reason names the kind of failure for the log. The error text itself stays out
// of it: it can contain file names, local paths and links that open a file.
func reason(err error) string {
	kind := "other"
	var api *pcloud.APIError
	switch {
	case errors.As(err, &api):
		kind = fmt.Sprintf("pcloud %s: result %d", api.Method, api.Result)
	case errors.Is(err, pcloud.ErrStalled):
		kind = "pcloud went silent"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		kind = "cancelled by the client"
	case errors.Is(err, pcloud.ErrNameTaken), errors.Is(err, download.ErrExists):
		kind = "name already taken"
	case errors.Is(err, scope.ErrOutside):
		kind = "outside the pCloud folder limit"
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
