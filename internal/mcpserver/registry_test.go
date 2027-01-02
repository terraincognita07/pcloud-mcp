package mcpserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func listTools(t *testing.T, opts Options) map[string]*mcp.Tool {
	t.Helper()
	cs := connectWith(t, func(http.ResponseWriter, *http.Request) {}, opts)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		out[tool.Name] = tool
	}
	return out
}

// TestEveryToolHasTitleAndHints: directories and hosts rely on both.
func TestEveryToolHasTitleAndHints(t *testing.T) {
	titles := map[string]string{}
	for name, tool := range listTools(t, Options{}) {
		if tool.Title == "" {
			t.Errorf("%s has no title", name)
		}
		if other, dup := titles[tool.Title]; dup {
			t.Errorf("%s and %s share the title %q", name, other, tool.Title)
		}
		titles[tool.Title] = name
		if a := tool.Annotations; a == nil || (!a.ReadOnlyHint && a.DestructiveHint == nil) {
			t.Errorf("%s says neither that it is read-only nor whether it is destructive", name)
		}
	}
}

// TestZeroEffectIsDestructive pins the safe default for a forgotten field.
func TestZeroEffectIsDestructive(t *testing.T) {
	var s spec
	if a := s.annotations(); a.ReadOnlyHint || a.DestructiveHint == nil || !*a.DestructiveHint {
		t.Errorf("zero spec annotations = %+v; want destructive", a)
	}
}
