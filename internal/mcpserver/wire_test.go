package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// apiCall is one request the tool sent to pCloud. Params hold every form field
// except the access token; an uploaded file appears as "file" = "name|content".
type apiCall struct {
	endpoint string
	params   map[string]string
}

func recordCall(t *testing.T, r *http.Request) apiCall {
	t.Helper()
	c := apiCall{endpoint: strings.TrimPrefix(r.URL.Path, "/"), params: map[string]string{}}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse upload: %v", err)
			return c
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Errorf("upload without a file: %v", err)
			return c
		}
		defer f.Close()
		body, _ := io.ReadAll(f)
		c.params["file"] = hdr.Filename + "|" + string(body)
	} else if err := r.ParseForm(); err != nil {
		t.Errorf("parse form: %v", err)
	}
	for k, v := range r.PostForm {
		if k != "access_token" {
			c.params[k] = strings.Join(v, ",")
		}
	}
	return c
}

// TestWire_EveryTool pins, for every tool, exactly what it asks pCloud to do and
// what it reports back. The ids in one call all differ, so acting on the wrong
// file or folder, or swapping source and destination, fails here. The expected
// values are written by hand, never derived from the code.
func TestWire_EveryTool(t *testing.T) {
	const (
		file   = `{"result":0,"metadata":{"name":"f.txt","fileid":81,"size":5,"contenttype":"text/plain"}}`
		folder = `{"result":0,"metadata":{"name":"D","folderid":82,"isfolder":true}}`
		files  = `{"result":0,"metadata":[{"name":"f.txt","fileid":81,"size":5,"contenttype":"text/plain"}]}`
		link   = `{"result":0,"hosts":["cdn"],"path":"/cdn/x"}`
		pub    = `{"result":0,"link":"https://pub/x","linkid":83}`
		ok     = `{"result":0}`
		tree   = `{"result":0,"metadata":{"name":"D","folderid":12,"isfolder":true,"contents":[{"name":"f.txt","fileid":13,"size":4}]}}`

		fileEntry   = `{"name":"f.txt","id":81,"is_folder":false,"size":5,"content_type":"text/plain"}`
		folderEntry = `{"name":"D","id":82,"is_folder":true}`
		upload      = `{"file_id":81,"name":"f.txt","size":5}`
	)
	local := filepath.Join(t.TempDir(), "local.txt")
	if err := os.WriteFile(local, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()

	type args = map[string]any
	type params = map[string]string
	tests := []struct {
		tool  string
		args  args
		reply string
		want  []apiCall
		out   string // structured result; empty when the payload is inline content
	}{
		{"pcloud_list_folder", args{"folder_id": 12}, tree,
			[]apiCall{{"listfolder", params{"folderid": "12"}}},
			`{"folder_id":12,"name":"D","total":1,"offset":0,"has_more":false,"entries":[{"name":"f.txt","id":13,"is_folder":false,"size":4}]}`},
		// An empty file has a size, a folder has none.
		{"pcloud_list_folder", args{"folder_id": 12}, `{"result":0,"metadata":{"name":"D","folderid":12,"isfolder":true,"contents":[{"name":"empty","fileid":13,"size":0},{"name":"sub","folderid":14,"isfolder":true}]}}`,
			[]apiCall{{"listfolder", params{"folderid": "12"}}},
			`{"folder_id":12,"name":"D","total":2,"offset":0,"has_more":false,"entries":[{"name":"empty","id":13,"is_folder":false,"size":0},{"name":"sub","id":14,"is_folder":true}]}`},
		{"pcloud_account_info", args{}, `{"result":0,"email":"a@example.com","userid":7,"quota":10,"usedquota":4}`,
			[]apiCall{{"userinfo", params{}}},
			`{"email":"a@example.com","email_verified":false,"user_id":7,"quota_bytes":10,"used_bytes":4,"premium":false}`},
		{"pcloud_file_info", args{"file_id": 11}, `{"result":0,"sha1":"s1","metadata":{"name":"f.txt","fileid":11,"size":5}}`,
			[]apiCall{{"checksumfile", params{"fileid": "11"}}},
			`{"file_id":11,"name":"f.txt","size":5,"sha1":"s1"}`},
		{"pcloud_get_thumbnail", args{"file_id": 11, "size": "64x32"}, link,
			[]apiCall{{"getthumblink", params{"fileid": "11", "size": "64x32"}}}, ""},
		{"pcloud_read_file", args{"file_id": 11}, link,
			[]apiCall{{"getfilelink", params{"fileid": "11"}}}, ""},
		{"pcloud_get_media_link", args{"file_id": 11}, link,
			[]apiCall{{"getvideolink", params{"fileid": "11"}}}, `{"link":"https://cdn/cdn/x"}`},
		{"pcloud_get_media_link", args{"file_id": 11, "audio": true}, link,
			[]apiCall{{"getaudiolink", params{"fileid": "11"}}}, `{"link":"https://cdn/cdn/x"}`},

		{"pcloud_create_folder", args{"parent_id": 12, "name": "D"}, folder,
			[]apiCall{{"createfolder", params{"folderid": "12", "name": "D"}}}, `{"folder_id":82,"name":"D"}`},
		{"pcloud_delete_file", args{"file_id": 11}, ok,
			[]apiCall{{"deletefile", params{"fileid": "11"}}}, `{"deleted":true}`},
		{"pcloud_delete_folder", args{"folder_id": 12}, ok,
			[]apiCall{{"deletefolderrecursive", params{"folderid": "12"}}}, `{"deleted":true}`},
		{"pcloud_move_file", args{"file_id": 11, "to_folder_id": 14, "new_name": "f.txt"}, file,
			[]apiCall{{"listfolder", params{"folderid": "14"}}, {"renamefile", params{"fileid": "11", "tofolderid": "14", "toname": "f.txt"}}}, fileEntry},
		{"pcloud_move_folder", args{"folder_id": 12, "to_folder_id": 14, "new_name": "D"}, folder,
			[]apiCall{{"listfolder", params{"folderid": "14"}}, {"renamefolder", params{"folderid": "12", "tofolderid": "14", "toname": "D"}}}, folderEntry},
		{"pcloud_copy_file", args{"file_id": 11, "to_folder_id": 14, "new_name": "f.txt"}, file,
			[]apiCall{{"copyfile", params{"fileid": "11", "tofolderid": "14", "toname": "f.txt", "noover": "1"}}}, fileEntry},
		{"pcloud_copy_folder", args{"folder_id": 12, "to_folder_id": 14, "new_name": "D"}, folder,
			[]apiCall{{"copyfolder", params{"folderid": "12", "tofolderid": "14", "toname": "D", "noover": "1"}}}, folderEntry},

		{"pcloud_share_file", args{"file_id": 11, "expire_date": "2099-01-02 03:04:05", "password": "pw", "max_downloads": 3}, pub,
			[]apiCall{{"getfilepublink", params{"fileid": "11", "expire": "2099-01-02 03:04:05", "linkpassword": "pw", "maxdownloads": "3"}}},
			`{"link":"https://pub/x","link_id":83}`},
		{"pcloud_share_folder", args{"folder_id": 12, "expire_date": "2099-01-02 03:04:05", "password": "pw", "max_downloads": 3}, pub,
			[]apiCall{{"getfolderpublink", params{"folderid": "12", "expire": "2099-01-02 03:04:05", "linkpassword": "pw", "maxdownloads": "3"}}},
			`{"link":"https://pub/x","link_id":83}`},
		{"pcloud_delete_link", args{"link_id": 15}, ok,
			[]apiCall{{"deletepublink", params{"linkid": "15"}}}, `{"deleted":true}`},

		{"pcloud_save_text", args{"folder_id": 12, "name": "f.txt", "content": "hello"}, files,
			[]apiCall{{"uploadfile", params{"folderid": "12", "file": "f.txt|hello", "nopartial": "1", "renameifexists": "1"}}}, upload},
		{"pcloud_upload_file", args{"folder_id": 12, "local_path": local}, files,
			[]apiCall{{"uploadfile", params{"folderid": "12", "file": "local.txt|data", "nopartial": "1", "renameifexists": "1"}}}, upload},
		{"pcloud_upload_file", args{"folder_id": 12, "local_path": local, "name": "other.txt"}, files,
			[]apiCall{{"uploadfile", params{"folderid": "12", "file": "other.txt|data", "nopartial": "1", "renameifexists": "1"}}}, upload},
		{"pcloud_upload_from_url", args{"folder_id": 12, "url": "https://example.com/f.txt"}, files,
			[]apiCall{
				{"createfolder", params{"folderid": "12", "name": "<incoming>"}},
				{"downloadfile", params{"folderid": "82", "url": "https://example.com/f.txt"}},
				{"listfolder", params{"folderid": "12"}},
				{"listfolder", params{"folderid": "12"}},
				{"renamefile", params{"fileid": "81", "tofolderid": "12", "toname": "f (2).txt"}},
				{"deletefolder", params{"folderid": "82"}},
			}, `{"files":[` + fileEntry + `]}`},

		{"pcloud_download_file", args{"file_id": 11, "name": "f.txt", "destination": dest}, `{"result":0,"metadata":{"name":"f.txt","fileid":11,"size":4}}`,
			[]apiCall{{"checksumfile", params{"fileid": "11"}}, {"getfilelink", params{"fileid": "11", "forcedownload": "1"}}},
			`{"files":1,"bytes":4,"path":"` + filepath.ToSlash(filepath.Join(dest, "f.txt")) + `"}`},
		{"pcloud_download_folder", args{"folder_id": 12, "name": "D", "destination": dest}, tree,
			[]apiCall{
				{"listfolder", params{"folderid": "12", "recursive": "1"}},
				{"getfilelink", params{"fileid": "13", "forcedownload": "1"}},
			},
			`{"files":1,"bytes":4,"path":"` + filepath.ToSlash(filepath.Join(dest, "D")) + `"}`},
	}

	tested := map[string]bool{}
	for _, tc := range tests {
		tested[tc.tool] = true
		t.Run(tc.tool, func(t *testing.T) {
			var mu sync.Mutex
			var got []apiCall
			cs := connect(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/cdn/") {
					io.WriteString(w, "body")
					return
				}
				c := recordCall(t, r)
				if strings.HasPrefix(c.params["name"], ".pcloud-mcp-") { // random
					c.params["name"] = "<incoming>"
				}
				mu.Lock()
				got = append(got, c)
				mu.Unlock()
				reply := tc.reply
				switch {
				case c.endpoint == "getfilelink":
					reply = link
				case tc.tool == "pcloud_upload_from_url": // several steps, each with its own answer
					reply = map[string]string{"createfolder": folder, "downloadfile": files, "listfolder": tree, "renamefile": file, "deletefolder": ok}[c.endpoint]
				}
				io.WriteString(w, reply)
			})
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			if res.IsError {
				t.Fatalf("tool error: %+v", res.Content[0])
			}
			mu.Lock()
			defer mu.Unlock()
			if len(got) != len(tc.want) {
				t.Fatalf("sent %d requests %v; want %d", len(got), got, len(tc.want))
			}
			for i, want := range tc.want {
				if got[i].endpoint != want.endpoint || !maps.Equal(got[i].params, want.params) {
					t.Errorf("request %d = %v\nwant %v", i, got[i], want)
				}
			}
			if tc.out == "" {
				return
			}
			var want any
			if err := json.Unmarshal([]byte(tc.out), &want); err != nil {
				t.Fatal(err)
			}
			if out := decoded(t, res.StructuredContent); !reflect.DeepEqual(out, want) {
				t.Errorf("result = %v\nwant %v", out, want)
			}
		})
	}

	// A new tool must be added to the table.
	tools, err := connect(t, func(http.ResponseWriter, *http.Request) {}).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if !tested[tool.Name] {
			t.Errorf("no wire test for %s", tool.Name)
		}
	}
}

// decoded turns a structured result into plain JSON values, with a local path in
// it made comparable across platforms.
func decoded(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if m, ok := out.(map[string]any); ok {
		if p, ok := m["path"].(string); ok {
			m["path"] = filepath.ToSlash(p)
		}
	}
	return out
}
