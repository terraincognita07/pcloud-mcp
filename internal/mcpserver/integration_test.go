package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
)

// connect stands up a real MCP server with the pCloud tools registered, wires a
// real MCP client to it over the in-memory transport, and returns the client
// session. This exercises the whole stack — schema generation, transport,
// dispatch, typed argument unmarshaling — exactly as a host like Claude would.
func connect(t *testing.T, apiHandler http.HandlerFunc) *mcp.ClientSession {
	return connectWith(t, apiHandler, Options{})
}

func connectWith(t *testing.T, apiHandler http.HandlerFunc, opts Options) *mcp.ClientSession {
	t.Helper()

	api := httptest.NewServer(apiHandler)
	t.Cleanup(api.Close)
	u, _ := url.Parse(api.URL)
	hc := &http.Client{Transport: redirectTransport{base: u}}
	client := pcloud.New("tok", pcloud.RegionUS, pcloud.WithHTTPClient(hc))

	srv := mcp.NewServer(&mcp.Implementation{Name: "pcloud", Version: "test"}, nil)
	New(client, testLocalDir(t)).Register(srv, opts)

	serverT, clientT := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(context.Background(), serverT, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "test"}, nil).
		Connect(context.Background(), clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// TestIntegration_AllToolsRegistered asserts the full, expected tool surface is
// advertised over the protocol — a guard against a tool silently dropping out of
// Register or being renamed.
func TestIntegration_AllToolsRegistered(t *testing.T) {
	cs := connect(t, func(w http.ResponseWriter, r *http.Request) {})
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	got := map[string]bool{}
	for _, tool := range res.Tools {
		got[tool.Name] = true
	}
	want := []string{
		"pcloud_list_folder", "pcloud_get_thumbnail", "pcloud_read_file", "pcloud_account_info", "pcloud_file_info",
		"pcloud_download_file", "pcloud_download_folder",
		"pcloud_upload_file", "pcloud_create_folder", "pcloud_delete_file",
		"pcloud_delete_folder", "pcloud_move_file", "pcloud_move_folder",
		"pcloud_copy_file", "pcloud_copy_folder", "pcloud_delete_link",
		"pcloud_share_folder", "pcloud_upload_from_url", "pcloud_get_media_link",
		"pcloud_share_file", "pcloud_save_text",
	}
	if len(res.Tools) != len(want) {
		t.Errorf("tool count = %d; want %d", len(res.Tools), len(want))
	}
	for _, name := range want {
		if !got[name] {
			t.Errorf("tool %q not advertised", name)
		}
	}
}

// TestIntegration_RemoteModeHidesLocalDiskTools verifies that the HTTP/remote
// tool set omits the three tools that read or write the server's local disk,
// while keeping the cloud-side tools. Exposing download_*/upload_file on a
// hosted server would touch the server's filesystem, not the user's.
func TestIntegration_RemoteModeHidesLocalDiskTools(t *testing.T) {
	cs := connectWith(t, func(w http.ResponseWriter, r *http.Request) {}, Options{Remote: true})
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	got := map[string]bool{}
	for _, tool := range res.Tools {
		got[tool.Name] = true
	}
	for _, hidden := range []string{"pcloud_download_file", "pcloud_download_folder", "pcloud_upload_file"} {
		if got[hidden] {
			t.Errorf("remote mode must NOT expose local-disk tool %q", hidden)
		}
	}
	for _, present := range []string{"pcloud_list_folder", "pcloud_share_file", "pcloud_save_text", "pcloud_delete_file"} {
		if !got[present] {
			t.Errorf("remote mode must still expose cloud tool %q", present)
		}
	}
}

// TestIntegration_DeleteToolMarkedDestructive verifies the destructive-operation
// annotations actually reach the wire, so a host can warn the user before a
// permanent delete.
func TestIntegration_DeleteToolMarkedDestructive(t *testing.T) {
	cs := connect(t, func(w http.ResponseWriter, r *http.Request) {})
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range res.Tools {
		switch tool.Name {
		case "pcloud_delete_file", "pcloud_delete_folder":
			if tool.Annotations == nil || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
				t.Errorf("%s must carry DestructiveHint=true", tool.Name)
			}
		case "pcloud_list_folder":
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Errorf("%s must carry ReadOnlyHint=true", tool.Name)
			}
		}
	}
}

// TestIntegration_OutwardToolsNotHarmless locks the truthful annotation of the
// outward-facing tools that expose data or open a write path outside the account
// (share/upload links, share-with-user, fetch-from-URL). They are additive, not
// destructive, so DestructiveHint stays false — but they MUST NOT be ReadOnlyHint
// and MUST advertise OpenWorldHint, so a host can never silently auto-run them as
// a harmless read. This is the deterministic guard for the injection->external-
// share exfiltration chain (SECURITY.md "Outward-facing tools grant external
// access"): the host still owns confirmation, but the server must not mislabel
// these as safe.
func TestIntegration_OutwardToolsNotHarmless(t *testing.T) {
	cs := connect(t, func(w http.ResponseWriter, r *http.Request) {})
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	outward := map[string]bool{
		"pcloud_share_file":      true,
		"pcloud_share_folder":    true,
		"pcloud_upload_from_url": true,
	}
	seen := 0
	for _, tool := range res.Tools {
		if !outward[tool.Name] {
			continue
		}
		seen++
		a := tool.Annotations
		if a == nil {
			t.Errorf("%s: missing annotations", tool.Name)
			continue
		}
		if a.ReadOnlyHint {
			t.Errorf("%s must NOT be ReadOnlyHint — it grants external access/writes", tool.Name)
		}
		if a.OpenWorldHint == nil || !*a.OpenWorldHint {
			t.Errorf("%s must advertise OpenWorldHint=true (it touches external parties)", tool.Name)
		}
	}
	if seen != len(outward) {
		t.Errorf("only %d/%d outward tools advertised; the surface changed — update this guard", seen, len(outward))
	}
}

// TestIntegration_CallListFolder calls a tool the whole way through the protocol
// and checks the structured result, confirming argument marshaling and output
// schema round-trip end to end.
func TestIntegration_CallListFolder(t *testing.T) {
	cs := connect(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":0,"metadata":{"name":"root","folderid":0,"isfolder":true,"contents":[
			{"name":"a.txt","isfolder":false,"fileid":5,"size":3}
		]}}`)
	})
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "pcloud_list_folder",
		Arguments: map[string]any{"folder_id": 0},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool reported error: %v", res.Content)
	}
	// StructuredContent carries the typed Out value.
	raw, _ := json.Marshal(res.StructuredContent)
	var out ListFolderOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode structured content: %v", err)
	}
	if len(out.Entries) != 1 || out.Entries[0].Name != "a.txt" || out.Entries[0].ID != 5 {
		t.Errorf("structured result wrong: %+v", out)
	}
}

// TestIntegration_InlineContentNotShadowed guards what the model actually sees.
// Claude shows structuredContent instead of content when a result has both, so
// a tool that returns a file or image inline must not add a metadata-only
// structured result: that made every read come back as just a size and a type.
// The link fallback has no content of its own and stays structured.
func TestIntegration_InlineContentNotShadowed(t *testing.T) {
	const jpeg = "\xff\xd8\xff\xe0imagebytes"
	cs := connect(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/getfilelink":
			io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/dl/`+r.PostForm.Get("fileid")+`"}`)
		case "/getthumblink":
			io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/dl/2"}`)
		case "/dl/1":
			io.WriteString(w, "plain text body")
		case "/dl/2":
			io.WriteString(w, jpeg)
		case "/dl/3":
			io.WriteString(w, "\x00\x01\x02binary")
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	call := func(name string, id int) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name: name, Arguments: map[string]any{"file_id": id},
		})
		if err != nil {
			t.Fatalf("%s(%d): %v", name, id, err)
		}
		if res.IsError || len(res.Content) != 1 {
			t.Fatalf("%s(%d): isError=%v content=%v", name, id, res.IsError, res.Content)
		}
		return res
	}

	text := call("pcloud_read_file", 1)
	if c, ok := text.Content[0].(*mcp.TextContent); !ok || c.Text != "plain text body" {
		t.Errorf("text read: content = %+v", text.Content[0])
	}
	image := call("pcloud_read_file", 2)
	thumb := call("pcloud_get_thumbnail", 2)
	for name, res := range map[string]*mcp.CallToolResult{"image read": image, "thumbnail": thumb} {
		if c, ok := res.Content[0].(*mcp.ImageContent); !ok || string(c.Data) != jpeg {
			t.Errorf("%s: content = %+v", name, res.Content[0])
		}
	}
	for name, res := range map[string]*mcp.CallToolResult{"text read": text, "image read": image, "thumbnail": thumb} {
		if res.StructuredContent != nil {
			t.Errorf("%s: structuredContent %v would hide the content", name, res.StructuredContent)
		}
	}

	link := call("pcloud_read_file", 3)
	if s, ok := link.StructuredContent.(map[string]any); !ok || s["link"] != "https://cdn/dl/3" {
		t.Errorf("binary read: structuredContent = %v; want a link", link.StructuredContent)
	}

	// Without an output schema the structured result is legitimately optional.
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range tools.Tools {
		switch tool.Name {
		case "pcloud_read_file", "pcloud_get_thumbnail":
			if tool.OutputSchema != nil {
				t.Errorf("%s declares an output schema, which requires structuredContent", tool.Name)
			}
		}
	}
}

// TestIntegration_ToolErrorSurfaces confirms a handler error is delivered as a
// tool-level error result (IsError) rather than killing the session, so the LLM
// can see and react to it.
func TestIntegration_ToolErrorSurfaces(t *testing.T) {
	cs := connect(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":2005,"error":"Directory does not exist."}`)
	})
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "pcloud_list_folder",
		Arguments: map[string]any{"folder_id": 999},
	})
	if err != nil {
		t.Fatalf("transport-level error (should be tool-level): %v", err)
	}
	if !res.IsError {
		t.Error("expected IsError=true for an upstream API failure")
	}
}
