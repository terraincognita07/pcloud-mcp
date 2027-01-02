package mcpserver

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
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

// TestReadOnly_ExactToolSet pins the read-only surface by name. A new tool, or
// one relabelled as read-only by mistake, has to be added here on purpose.
func TestReadOnly_ExactToolSet(t *testing.T) {
	want := []string{
		"pcloud_account_info", "pcloud_file_info", "pcloud_get_media_link",
		"pcloud_get_thumbnail", "pcloud_list_folder", "pcloud_read_file",
	}
	for _, remote := range []bool{false, true} {
		var got []string
		for name := range listTools(t, Options{ReadOnly: true, Remote: remote}) {
			got = append(got, name)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("remote=%v: read-only tools = %v; want %v", remote, got, want)
		}
	}
}

// TestReadOnly_HiddenToolCannotBeCalled: leaving a tool out of the list is not
// enough if a client that knows its name can still call it.
func TestReadOnly_HiddenToolCannotBeCalled(t *testing.T) {
	called := false
	cs := connectWith(t, func(http.ResponseWriter, *http.Request) { called = true }, Options{ReadOnly: true})
	_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "pcloud_delete_file", Arguments: map[string]any{"file_id": 5},
	})
	if err == nil {
		t.Error("calling a hidden tool must fail")
	}
	if called {
		t.Error("a hidden tool reached the pCloud API")
	}
}

func TestConfined_HidesAccountWideTools(t *testing.T) {
	all, confined := listTools(t, Options{}), listTools(t, Options{Confined: true})
	if _, ok := confined["pcloud_delete_link"]; ok {
		t.Error("pcloud_delete_link must be hidden when confined to a folder")
	}
	if len(confined) != len(all)-1 {
		t.Errorf("confined tools = %d; want %d", len(confined), len(all)-1)
	}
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

// TestHintsByTool pins what each tool tells the host about itself, so that a
// host can never run a delete or a public share as a harmless read. The share and
// fetch tools are the ones an injected instruction would use to get data out (see
// SECURITY.md). A new tool has to be added here on purpose.
func TestHintsByTool(t *testing.T) {
	want := map[string]string{
		"pcloud_account_info": "read", "pcloud_file_info": "read", "pcloud_get_media_link": "read",
		"pcloud_get_thumbnail": "read", "pcloud_list_folder": "read", "pcloud_read_file": "read",

		"pcloud_copy_file": "add", "pcloud_copy_folder": "add", "pcloud_create_folder": "add",
		"pcloud_delete_link": "add", "pcloud_download_file": "add", "pcloud_download_folder": "add",
		"pcloud_move_file": "add", "pcloud_move_folder": "add", "pcloud_save_text": "add",
		"pcloud_share_file": "add", "pcloud_share_folder": "add", "pcloud_upload_file": "add",
		"pcloud_upload_from_url": "add",

		"pcloud_delete_file": "destroy", "pcloud_delete_folder": "destroy",
	}
	got := map[string]string{}
	for name, tool := range listTools(t, Options{}) {
		a := tool.Annotations
		if a == nil || a.OpenWorldHint == nil || !*a.OpenWorldHint {
			t.Errorf("%s must say that it reaches outside (OpenWorldHint)", name)
			continue
		}
		switch {
		case a.ReadOnlyHint:
			got[name] = "read"
		case a.DestructiveHint != nil && !*a.DestructiveHint:
			got[name] = "add"
		default:
			got[name] = "destroy"
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("hints = %v\nwant %v", got, want)
	}
}

// TestZeroEffectIsDestructive pins the safe default for a forgotten field.
func TestZeroEffectIsDestructive(t *testing.T) {
	var s spec
	if a := s.annotations(); a.ReadOnlyHint || a.DestructiveHint == nil || !*a.DestructiveHint {
		t.Errorf("zero spec annotations = %+v; want destructive", a)
	}
	if (Options{ReadOnly: true}).allows(s) {
		t.Error("a tool without an effect must not be available in read-only mode")
	}
}

// TestLinkToolsSayWhereTheLinkOpens: otherwise the model gives the user a link
// that pCloud refuses on the user's own device.
func TestLinkToolsSayWhereTheLinkOpens(t *testing.T) {
	want := map[string]bool{"pcloud_read_file": true, "pcloud_get_media_link": true}
	for name, tool := range listTools(t, Options{Remote: true}) {
		if got := strings.Contains(tool.Description, linkReach); got != want[name] {
			t.Errorf("%s: mentions where the link opens = %v; want %v", name, got, want[name])
		}
	}
}
