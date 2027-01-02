package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terraincognita07/pcloud-mcp/internal/localdir"
	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
	"github.com/terraincognita07/pcloud-mcp/internal/scope"
)

// TestFailedCallsAreLogged goes through the protocol. Each failure must leave one
// line that names the tool and the kind of failure, and nothing private.
func TestFailedCallsAreLogged(t *testing.T) {
	var out syncBuilder
	cs := connectWith(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/deletefile":
			io.WriteString(w, `{"result":2009,"error":"File private-name not found."}`)
		case "/deletefolderrecursive":
			w.WriteHeader(http.StatusBadGateway)
		default:
			io.WriteString(w, `{"result":0,"metadata":{"name":"D","isfolder":true,"contents":[{"name":"private-name","fileid":9}]}}`)
		}
	}, Options{Logger: slog.New(slog.NewTextHandler(&out, nil))})

	type args = map[string]any
	for _, tc := range []struct {
		tool string
		args args
		want string // "" = nothing is logged
	}{
		{"pcloud_list_folder", args{"folder_id": 1}, ""},
		{"pcloud_delete_file", args{"file_id": 1}, "pcloud deletefile: result 2009"},
		{"pcloud_delete_folder", args{"folder_id": 1}, "pcloud answered HTTP 502, outcome unknown"},
		{"pcloud_share_file", args{"file_id": 1, "expire_date": "private-name"}, "invalid arguments"},
		{"pcloud_delete_file", args{"file_id": "private-name"}, "invalid arguments"},
		{"pcloud_move_file", args{"file_id": 1, "to_folder_id": 2, "new_name": "private-name"}, "name already taken"},
		{"pcloud_save_text", args{"folder_id": 1, "name": "../private-name", "content": "x"}, "unsafe name"},
		{"pcloud_upload_file", args{"folder_id": 1, "local_path": filepath.Join(t.TempDir(), "..", "..", "..", "private-name")}, "local folder not allowed"},
	} {
		before := len(out.String())
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError != (tc.want != "") {
			t.Errorf("%s: isError = %v", tc.tool, res.IsError)
		}
		line := out.String()[before:]
		if tc.want == "" {
			if line != "" {
				t.Errorf("%s succeeded but logged %q", tc.tool, line)
			}
			continue
		}
		if strings.Count(line, "\n") != 1 || !strings.Contains(line, tc.tool) || !strings.Contains(line, tc.want) {
			t.Errorf("%s: log = %q; want one line with %q", tc.tool, line, tc.want)
		}
	}
	if strings.Contains(out.String(), "private-name") {
		t.Errorf("the log contains a file name:\n%s", out.String())
	}
}

func TestReason(t *testing.T) {
	for want, err := range map[string]error{
		"pcloud went silent":                  fmt.Errorf("x: %w", pcloud.ErrStalled),
		"pcloud went silent, outcome unknown": fmt.Errorf("x: %w; %w", pcloud.ErrStalled, pcloud.ErrOutcomeUnknown),
		"refused by the pCloud folder limit":  fmt.Errorf("x: %w", scope.ErrScopeFolder),
		"not a regular file":                  fmt.Errorf("x: %w", localdir.ErrNotFile),
		"cancelled by the client":             fmt.Errorf("x: %w", context.Canceled),
		"other":                               errors.New("open /home/me/private-name: no such file"),
	} {
		if got := reason(err); got != want {
			t.Errorf("reason(%v) = %q; want %q", err, got, want)
		}
	}
}

// syncBuilder is a strings.Builder for a logger that runs in other goroutines.
type syncBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuilder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuilder) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
