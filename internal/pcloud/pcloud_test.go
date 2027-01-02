package pcloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newTestClient wires a Client at an httptest server's URL so requests never
// leave the process.
func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New("tok-secret", RegionUS, withBaseURL(srv.URL))
}

func TestRegionHost(t *testing.T) {
	if got := RegionUS.APIHost(); got != "api.pcloud.com" {
		t.Errorf("US host = %q", got)
	}
	if got := RegionEU.APIHost(); got != "eapi.pcloud.com" {
		t.Errorf("EU host = %q", got)
	}
	if got := Region(99).APIHost(); got != "api.pcloud.com" {
		t.Errorf("unknown region should default to US, got %q", got)
	}
}

// TestTokenInBodyNotURL is the security-relevant assertion: the access token must
// travel in the POST body, never in the request URL.
func TestTokenInBodyNotURL(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "tok-secret") {
			t.Errorf("token leaked into URL query: %q", r.URL.RawQuery)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if r.PostForm.Get("access_token") != "tok-secret" {
			t.Errorf("token not found in POST body; got %v", r.PostForm)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"root","isfolder":true}}`)
	})
	if _, err := c.ListFolder(context.Background(), 0, false); err != nil {
		t.Fatalf("ListFolder: %v", err)
	}
}

func TestStringRedactsToken(t *testing.T) {
	c := New("super-secret-token", RegionUS)
	if strings.Contains(c.String(), "super-secret-token") {
		t.Errorf("String() leaked the token: %s", c.String())
	}
}

func TestAPIErrorMapped(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":2094,"error":"Invalid 'access_token' provided."}`)
	})
	_, err := c.ListFolder(context.Background(), 0, false)
	if err == nil {
		t.Fatal("expected APIError, got nil")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("expected *APIError, got %T: %v", err, err)
	}
	if apiErr.Result != 2094 {
		t.Errorf("Result = %d; want 2094", apiErr.Result)
	}
	if apiErr.Method != "listfolder" {
		t.Errorf("Method = %q; want %q", apiErr.Method, "listfolder")
	}
}

func TestListFolderRecursiveTree(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("recursive") != "1" {
			t.Errorf("recursive flag not sent")
		}
		io.WriteString(w, `{
			"result":0,
			"metadata":{
				"name":"root","isfolder":true,"folderid":1,
				"contents":[
					{"name":"a.txt","isfolder":false,"fileid":10,"size":3},
					{"name":"sub","isfolder":true,"folderid":2,"contents":[
						{"name":"b.txt","isfolder":false,"fileid":11,"size":5}
					]}
				]
			}
		}`)
	})
	md, err := c.ListFolder(context.Background(), 1, true)
	if err != nil {
		t.Fatalf("ListFolder: %v", err)
	}
	if len(md.Contents) != 2 {
		t.Fatalf("expected 2 children, got %d", len(md.Contents))
	}
	sub := md.Contents[1]
	if !sub.IsFolder || sub.FolderID != 2 || len(sub.Contents) != 1 {
		t.Errorf("subfolder not parsed: %+v", sub)
	}
	if sub.Contents[0].FileID != 11 {
		t.Errorf("nested file id = %d; want 11", sub.Contents[0].FileID)
	}
}

// TestListFolder_LargeUnsignedHash reproduces a real production failure: pCloud
// returns "hash" as a full-range unsigned 64-bit value that can exceed
// math.MaxInt64 (here 12693041523775600936). When Metadata.Hash was int64, the
// JSON decoder rejected the value and failed the ENTIRE response, so the folder
// could not be listed at all. Hash must decode as uint64.
func TestListFolder_LargeUnsignedHash(t *testing.T) {
	const bigHash = uint64(12693041523775600936)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{
			"result":0,
			"metadata":{
				"name":"root","isfolder":true,"folderid":0,
				"contents":[
					{"name":"a.txt","isfolder":false,"fileid":10,"size":3,"hash":12693041523775600936}
				]
			}
		}`)
	})
	md, err := c.ListFolder(context.Background(), 0, false)
	if err != nil {
		t.Fatalf("ListFolder must not fail on an unsigned hash > MaxInt64: %v", err)
	}
	if len(md.Contents) != 1 {
		t.Fatalf("expected 1 child, got %d", len(md.Contents))
	}
	if got := md.Contents[0].Hash; got != bigHash {
		t.Errorf("Hash = %d; want %d", got, bigHash)
	}
}

func TestGetFileLinkBuildsURL(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":0,"hosts":["c1.pcloud.com","c2.pcloud.com"],"path":"/x/My%20file.jpg"}`)
	})
	got, err := c.GetFileLink(context.Background(), 42, true)
	if err != nil {
		t.Fatalf("GetFileLink: %v", err)
	}
	want := "https://c1.pcloud.com/x/My%20file.jpg"
	if got != want {
		t.Errorf("GetFileLink = %q; want %q", got, want)
	}
}

func TestGetThumbLinkBuildsURL(t *testing.T) {
	var gotSize string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotSize = r.PostForm.Get("size")
		if r.PostForm.Get("fileid") != "42" {
			t.Errorf("fileid = %q; want 42", r.PostForm.Get("fileid"))
		}
		io.WriteString(w, `{"result":0,"hosts":["c1.pcloud.com"],"path":"/t/thumb.jpg"}`)
	})
	got, err := c.GetThumbLink(context.Background(), 42, "256x256")
	if err != nil {
		t.Fatalf("GetThumbLink: %v", err)
	}
	if gotSize != "256x256" {
		t.Errorf("size param = %q; want 256x256", gotSize)
	}
	if want := "https://c1.pcloud.com/t/thumb.jpg"; got != want {
		t.Errorf("GetThumbLink = %q; want %q", got, want)
	}
}

// TestBuildDownloadURL_RejectsHostConfusion is the regression test for the
// malicious-upstream finding: a path or host crafted to move the authority off
// the real CDN host must be refused.
func TestBuildDownloadURL_RejectsHostConfusion(t *testing.T) {
	bad := []struct{ host, path string }{
		{"c1.pcloud.com", "@evil.com/x"}, // userinfo smuggled via path
		{"c1.pcloud.com", "evil.com/x"},  // no leading slash
		{"c1.pcloud.com@evil.com", "/x"}, // userinfo in host
		{"evil.com/c1.pcloud.com", "/x"}, // separator in host
		{"c1.pcloud.com?x=1", "/y"},      // query smuggled in host
		{"c1.pcloud.com ", "/y"},         // trailing space
	}
	for _, c := range bad {
		if got, err := buildDownloadURL(c.host, c.path); err == nil {
			t.Errorf("buildDownloadURL(%q,%q) = %q; want rejection", c.host, c.path, got)
		}
	}
	// A normal response still works, path left percent-encoded.
	got, err := buildDownloadURL("c63.pcloud.com", "/dl/My%20file.jpg")
	if err != nil {
		t.Fatalf("benign URL rejected: %v", err)
	}
	if got != "https://c63.pcloud.com/dl/My%20file.jpg" {
		t.Errorf("benign URL = %q", got)
	}
}

func TestGetFileLinkEmptyHostsErrors(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":0,"hosts":[],"path":""}`)
	})
	if _, err := c.GetFileLink(context.Background(), 42, false); err == nil {
		t.Error("expected error on empty hosts/path")
	}
}

func TestDownloadStreams(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "file-bytes")
	})
	// Download hits an absolute URL; point it at the same test server.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "file-bytes")
	}))
	t.Cleanup(srv.Close)
	var buf strings.Builder
	n, err := c.Download(context.Background(), srv.URL+"/whatever", &buf)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if buf.String() != "file-bytes" || n != int64(len("file-bytes")) {
		t.Errorf("Download got %q (n=%d)", buf.String(), n)
	}
}

// TestDownloadRejectsHTTPError: an error page must not be saved as the file.
func TestDownloadRejectsHTTPError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "<html>gone</html>")
	})
	var got strings.Builder
	if _, err := c.Download(context.Background(), c.scheme+"://"+c.host+"/x", &got); err == nil || got.Len() != 0 {
		t.Errorf("err = %v, wrote %q; want an error and nothing written", err, got.String())
	}
}

func TestUploadFileMultipart(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			t.Errorf("not multipart: %q", r.Header.Get("Content-Type"))
		}
		// The streaming body must still announce an exact Content-Length (pCloud
		// gets a sized request, not chunked transfer encoding).
		if r.ContentLength <= 0 {
			t.Errorf("ContentLength = %d; want an exact positive length", r.ContentLength)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("parse multipart: %v", err)
		}
		if r.FormValue("access_token") != "tok-secret" {
			t.Errorf("token missing in multipart body")
		}
		if r.FormValue("folderid") != "7" {
			t.Errorf("folderid = %q; want 7", r.FormValue("folderid"))
		}
		if r.FormValue("renameifexists") != "1" {
			t.Error("renameifexists not set; pCloud would overwrite a same-named file")
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("FormFile: %v", err)
		}
		defer f.Close()
		if hdr.Filename != "note.txt" {
			t.Errorf("filename = %q", hdr.Filename)
		}
		content, _ := io.ReadAll(f)
		if string(content) != "hello" {
			t.Errorf("content = %q", content)
		}
		io.WriteString(w, `{"result":0,"metadata":[{"name":"note.txt","fileid":99,"size":5}]}`)
	})
	md, err := c.UploadFile(context.Background(), 7, "note.txt", strings.NewReader("hello"), 5)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if md.FileID != 99 {
		t.Errorf("returned fileid = %d; want 99", md.FileID)
	}
}

// TestUploadFileUnknownSize covers the size<0 fallback: the upload must still
// parse as well-formed multipart on the server when the client cannot announce
// a Content-Length up front.
func TestUploadFileUnknownSize(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("parse multipart: %v", err)
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("FormFile: %v", err)
		}
		defer f.Close()
		content, _ := io.ReadAll(f)
		if string(content) != "stream" {
			t.Errorf("content = %q", content)
		}
		io.WriteString(w, `{"result":0,"metadata":[{"name":"s.bin","fileid":100,"size":6}]}`)
	})
	if _, err := c.UploadFile(context.Background(), 1, "s.bin", strings.NewReader("stream"), -1); err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
}

func int64Ptr(v int64) *int64 { return &v }

// nameFree answers the lookups RenameFile and RenameFolder make before they move
// anything, so that the name is free, and passes the move itself to h.
func nameFree(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksumfile", "/listfolder":
			io.WriteString(w, `{"result":0,"metadata":{"name":"current","parentfolderid":3}}`)
		default:
			h(w, r)
		}
	}
}

// TestRenameRefusesTakenName: pCloud's renamefile replaces a same-named file, so
// the client must find the clash first and send no move at all.
func TestRenameRefusesTakenName(t *testing.T) {
	// File 5 "a.txt" and folder 6 "sub" live in folder 3. Folder 8 already holds
	// "a.txt", "sub" and "новый.txt"; folder 3 also holds "taken.txt".
	api := func(moves *int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			r.ParseForm()
			switch r.URL.Path {
			case "/checksumfile":
				io.WriteString(w, `{"result":0,"metadata":{"name":"a.txt","fileid":5,"parentfolderid":3}}`)
			case "/listfolder":
				switch id := r.PostForm.Get("folderid"); id {
				case "3":
					io.WriteString(w, `{"result":0,"metadata":{"folderid":3,"isfolder":true,"contents":[{"name":"a.txt","fileid":5},{"name":"sub","folderid":6,"isfolder":true},{"name":"taken.txt","fileid":7}]}}`)
				case "6":
					io.WriteString(w, `{"result":0,"metadata":{"name":"sub","folderid":6,"parentfolderid":3,"isfolder":true}}`)
				case "8":
					io.WriteString(w, `{"result":0,"metadata":{"folderid":8,"isfolder":true,"contents":[{"name":"a.txt","fileid":50},{"name":"sub","folderid":60,"isfolder":true},{"name":"новый.txt","fileid":51}]}}`)
				default:
					t.Errorf("listed folder %q", id)
				}
			case "/renamefile", "/renamefolder":
				*moves++
				io.WriteString(w, `{"result":0,"metadata":{"name":"x","fileid":5,"folderid":6}}`)
			default:
				t.Errorf("unexpected call %s", r.URL.Path)
			}
		}
	}
	tests := []struct {
		name    string
		folder  bool
		to      *int64
		newName string
		taken   bool
	}{
		{"file: move keeps its name, taken", false, int64Ptr(8), "", true},
		{"file: move with new name, taken", false, int64Ptr(8), "новый.txt", true},
		{"file: move with new name, other case", false, int64Ptr(8), "НОВЫЙ.txt", true},
		{"file: name held by a folder", false, int64Ptr(8), "sub", true},
		{"file: rename in place, taken", false, nil, "taken.txt", true},
		{"file: rename in place, free", false, nil, "free.txt", false},
		{"file: change only the case of its own name", false, nil, "A.txt", false},
		{"file: move with new name, free", false, int64Ptr(8), "free.txt", false},
		{"folder: move keeps its name, taken", true, int64Ptr(8), "", true},
		{"folder: rename in place, taken", true, nil, "taken.txt", true},
		{"folder: change only the case of its own name", true, nil, "SUB", false},
		{"folder: move with new name, free", true, int64Ptr(8), "free", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			moves := 0
			c := newTestClient(t, api(&moves))
			var err error
			if tc.folder {
				_, err = c.RenameFolder(context.Background(), 6, tc.to, tc.newName)
			} else {
				_, err = c.RenameFile(context.Background(), 5, tc.to, tc.newName)
			}
			if tc.taken && (!errors.Is(err, ErrNameTaken) || moves != 0) {
				t.Errorf("err = %v, moves sent = %d; want ErrNameTaken and no move", err, moves)
			}
			if !tc.taken && (err != nil || moves != 1) {
				t.Errorf("err = %v, moves sent = %d; want one move", err, moves)
			}
		})
	}
}

// TestRenameStopsWhenDestinationUnknown: if the check itself fails, nothing moves.
func TestRenameStopsWhenDestinationUnknown(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/listfolder" {
			t.Errorf("unexpected call %s", r.URL.Path)
		}
		io.WriteString(w, `{"result":2005,"error":"Directory does not exist."}`)
	})
	if _, err := c.RenameFile(context.Background(), 5, int64Ptr(8), "a.txt"); err == nil {
		t.Error("RenameFile moved without a successful check")
	}
	if _, err := c.RenameFolder(context.Background(), 5, int64Ptr(8), "a"); err == nil {
		t.Error("RenameFolder moved without a successful check")
	}
}

func TestRenameFileSendsParams(t *testing.T) {
	c := newTestClient(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("fileid") != "5" {
			t.Errorf("fileid = %q", r.PostForm.Get("fileid"))
		}
		if r.PostForm.Get("tofolderid") != "8" {
			t.Errorf("tofolderid = %q", r.PostForm.Get("tofolderid"))
		}
		if r.PostForm.Get("toname") != "renamed.txt" {
			t.Errorf("toname = %q", r.PostForm.Get("toname"))
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"renamed.txt","fileid":5}}`)
	}))
	if _, err := c.RenameFile(context.Background(), 5, int64Ptr(8), "renamed.txt"); err != nil {
		t.Fatalf("RenameFile: %v", err)
	}
}

// TestRenameFileToRootSendsZero pins the "move to account root" case: folder id
// 0 is a real pCloud destination, so an explicit 0 must reach the wire as
// tofolderid=0 (the old int sentinel silently dropped it).
func TestRenameFileToRootSendsZero(t *testing.T) {
	c := newTestClient(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if got, ok := r.PostForm["tofolderid"]; !ok || got[0] != "0" {
			t.Errorf("tofolderid = %v (present=%v); want explicit \"0\"", got, ok)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"a.txt","fileid":5,"parentfolderid":0}}`)
	}))
	if _, err := c.RenameFile(context.Background(), 5, int64Ptr(0), ""); err != nil {
		t.Fatalf("RenameFile: %v", err)
	}
}

// TestRenameFileNilKeepsInPlace pins the rename-only case: a nil toFolderID
// must not send tofolderid at all.
func TestRenameFileNilKeepsInPlace(t *testing.T) {
	c := newTestClient(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if _, ok := r.PostForm["tofolderid"]; ok {
			t.Errorf("tofolderid sent for a rename-in-place: %v", r.PostForm["tofolderid"])
		}
		if r.PostForm.Get("toname") != "new.txt" {
			t.Errorf("toname = %q", r.PostForm.Get("toname"))
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"new.txt","fileid":5}}`)
	}))
	if _, err := c.RenameFile(context.Background(), 5, nil, "new.txt"); err != nil {
		t.Fatalf("RenameFile: %v", err)
	}
}

func TestCreateFolderSendsParams(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("folderid") != "3" {
			t.Errorf("folderid = %q", r.PostForm.Get("folderid"))
		}
		if r.PostForm.Get("name") != "newdir" {
			t.Errorf("name = %q", r.PostForm.Get("name"))
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"newdir","folderid":42,"isfolder":true}}`)
	})
	md, err := c.CreateFolder(context.Background(), 3, "newdir")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	if md.Name != "newdir" {
		t.Errorf("Name = %q; want %q", md.Name, "newdir")
	}
}

// TestCreateFolderAPIError pins the API-error path: pCloud answers with HTTP 200
// and a non-zero result, which must surface as a typed *APIError, not a generic
// error.
func TestCreateFolderAPIError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":2004,"error":"Please provide 'name'."}`)
	})
	_, err := c.CreateFolder(context.Background(), 3, "")
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T: %v", err, err)
	}
	if apiErr.Result != 2004 {
		t.Errorf("Result = %d; want 2004", apiErr.Result)
	}
	if apiErr.Method != "createfolder" {
		t.Errorf("Method = %q; want %q", apiErr.Method, "createfolder")
	}
}

func TestDeleteFileSendsParams(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("fileid") != "9" {
			t.Errorf("fileid = %q", r.PostForm.Get("fileid"))
		}
		io.WriteString(w, `{"result":0}`)
	})
	if err := c.DeleteFile(context.Background(), 9); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
}

func TestDeleteFolderRecursiveSendsParams(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("folderid") != "12" {
			t.Errorf("folderid = %q", r.PostForm.Get("folderid"))
		}
		io.WriteString(w, `{"result":0}`)
	})
	if err := c.DeleteFolderRecursive(context.Background(), 12); err != nil {
		t.Fatalf("DeleteFolderRecursive: %v", err)
	}
}

func TestRenameFolderSendsParams(t *testing.T) {
	c := newTestClient(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("folderid") != "5" {
			t.Errorf("folderid = %q", r.PostForm.Get("folderid"))
		}
		if r.PostForm.Get("tofolderid") != "8" {
			t.Errorf("tofolderid = %q", r.PostForm.Get("tofolderid"))
		}
		if r.PostForm.Get("toname") != "renamed" {
			t.Errorf("toname = %q", r.PostForm.Get("toname"))
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"renamed","folderid":5,"isfolder":true}}`)
	}))
	if _, err := c.RenameFolder(context.Background(), 5, int64Ptr(8), "renamed"); err != nil {
		t.Fatalf("RenameFolder: %v", err)
	}
}

// TestRenameFolderToRootSendsZero mirrors TestRenameFileToRootSendsZero: folder
// id 0 is a real pCloud destination (the account root), so an explicit 0 must
// reach the wire as tofolderid=0, not be dropped by an int sentinel.
func TestRenameFolderToRootSendsZero(t *testing.T) {
	c := newTestClient(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if got, ok := r.PostForm["tofolderid"]; !ok || got[0] != "0" {
			t.Errorf("tofolderid = %v (present=%v); want explicit \"0\"", got, ok)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"sub","folderid":5,"parentfolderid":0,"isfolder":true}}`)
	}))
	if _, err := c.RenameFolder(context.Background(), 5, int64Ptr(0), ""); err != nil {
		t.Fatalf("RenameFolder: %v", err)
	}
}

// TestRenameFolderNilKeepsInPlace mirrors TestRenameFileNilKeepsInPlace: a nil
// toFolderID must not send tofolderid at all.
func TestRenameFolderNilKeepsInPlace(t *testing.T) {
	c := newTestClient(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if _, ok := r.PostForm["tofolderid"]; ok {
			t.Errorf("tofolderid sent for a rename-in-place: %v", r.PostForm["tofolderid"])
		}
		if r.PostForm.Get("toname") != "newname" {
			t.Errorf("toname = %q", r.PostForm.Get("toname"))
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"newname","folderid":5,"isfolder":true}}`)
	}))
	if _, err := c.RenameFolder(context.Background(), 5, nil, "newname"); err != nil {
		t.Fatalf("RenameFolder: %v", err)
	}
}

func TestGetFilePubLink(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("expire") != "2030-01-01 00:00:00" || r.PostForm.Get("linkpassword") != "s3cret" || r.PostForm.Get("maxdownloads") != "5" {
			t.Errorf("options not forwarded: %v", r.PostForm)
		}
		io.WriteString(w, `{"result":0,"link":"https://my.pcloud.com/publink/show?code=ABC","linkid":7,"code":"ABC"}`)
	})
	res, err := c.GetFilePubLink(context.Background(), 1, LinkOptions{Expire: "2030-01-01 00:00:00", Password: "s3cret", MaxDownloads: 5})
	if err != nil {
		t.Fatalf("GetFilePubLink: %v", err)
	}
	if !strings.Contains(res.Link, "publink") || res.LinkID != 7 {
		t.Errorf("result = %+v", res)
	}
}

func TestGetFolderPubLink(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/getfolderpublink") {
			t.Errorf("endpoint = %s; want getfolderpublink", r.URL.Path)
		}
		_ = r.ParseForm()
		if r.PostForm.Get("folderid") != "3" {
			t.Errorf("folderid = %q; want 3", r.PostForm.Get("folderid"))
		}
		io.WriteString(w, `{"result":0,"link":"https://e.pcloud.link/F","linkid":9,"code":"F"}`)
	})
	res, err := c.GetFolderPubLink(context.Background(), 3, LinkOptions{})
	if err != nil {
		t.Fatalf("GetFolderPubLink: %v", err)
	}
	if res.LinkID != 9 || res.Link == "" {
		t.Errorf("result = %+v", res)
	}
}

func TestCopyFile(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/copyfile") {
			t.Errorf("endpoint = %s; want copyfile", r.URL.Path)
		}
		_ = r.ParseForm()
		if r.PostForm.Get("fileid") != "5" || r.PostForm.Get("tofolderid") != "9" {
			t.Errorf("params: fileid=%q tofolderid=%q", r.PostForm.Get("fileid"), r.PostForm.Get("tofolderid"))
		}
		if r.PostForm.Get("noover") != "1" {
			t.Error("noover not set; pCloud would overwrite a same-named file")
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"copy.txt","fileid":77,"size":3,"isfolder":false}}`)
	})
	md, err := c.CopyFile(context.Background(), 5, 9, "")
	if err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	if md.FileID != 77 || md.Name != "copy.txt" {
		t.Errorf("metadata = %+v", md)
	}
}

func TestCopyFolder(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/copyfolder") {
			t.Errorf("endpoint = %s; want copyfolder", r.URL.Path)
		}
		_ = r.ParseForm()
		if r.PostForm.Get("noover") != "1" {
			t.Error("noover not set; pCloud would overwrite same-named files")
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"CopyDir","folderid":88,"isfolder":true}}`)
	})
	md, err := c.CopyFolder(context.Background(), 1, 2, "CopyDir")
	if err != nil {
		t.Fatalf("CopyFolder: %v", err)
	}
	if md.FolderID != 88 || !md.IsFolder {
		t.Errorf("metadata = %+v", md)
	}
}

func TestGetUserInfo(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/userinfo") {
			t.Errorf("endpoint = %s; want userinfo", r.URL.Path)
		}
		io.WriteString(w, `{"result":0,"email":"a@b.c","emailverified":true,"userid":42,"quota":1000,"usedquota":250,"premium":true}`)
	})
	ui, err := c.GetUserInfo(context.Background())
	if err != nil {
		t.Fatalf("GetUserInfo: %v", err)
	}
	if ui.Email != "a@b.c" || ui.Quota != 1000 || ui.UsedQuota != 250 || !ui.Premium || ui.UserID != 42 {
		t.Errorf("userinfo = %+v", ui)
	}
}

func TestChecksumFile(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/checksumfile") {
			t.Errorf("endpoint = %s; want checksumfile", r.URL.Path)
		}
		io.WriteString(w, `{"result":0,"sha256":"abc","sha1":"def","metadata":{"name":"f.bin","fileid":7,"size":12,"contenttype":"application/octet-stream"}}`)
	})
	cs, err := c.ChecksumFile(context.Background(), 7)
	if err != nil {
		t.Fatalf("ChecksumFile: %v", err)
	}
	if cs.SHA256 != "abc" || cs.SHA1 != "def" || cs.Metadata.FileID != 7 || cs.Metadata.Size != 12 {
		t.Errorf("checksums = %+v", cs)
	}
}

func TestDeletePubLink(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/deletepublink") {
			t.Errorf("endpoint = %s; want deletepublink", r.URL.Path)
		}
		_ = r.ParseForm()
		if r.PostForm.Get("linkid") != "55" {
			t.Errorf("linkid = %q; want 55", r.PostForm.Get("linkid"))
		}
		io.WriteString(w, `{"result":0}`)
	})
	if err := c.DeletePubLink(context.Background(), 55); err != nil {
		t.Fatalf("DeletePubLink: %v", err)
	}
}

// TestUploadFromURL plays pCloud, whose downloadfile replaces a file of the same
// name. The fetch must therefore never run in the folder the user named, and the
// file must arrive there under a free name.
func TestUploadFromURL(t *testing.T) {
	const fetched = `{"result":0,"metadata":[{"name":%q,"fileid":12,"size":9}]}`
	tests := map[string]struct {
		name  string // of the fetched file
		fetch string // answer to downloadfile
		move  string // answer to renamefile; empty = success
		want  string // final name; empty = an error
		calls string
		err   string
	}{
		"free name":      {name: "y.jpg", want: "y.jpg", calls: "createfolder downloadfile listfolder listfolder renamefile deletefolder"},
		"taken":          {name: "a.txt", want: "a (3).txt", calls: "createfolder downloadfile listfolder listfolder renamefile deletefolder"},
		"taken dotfile":  {name: ".profile", want: ".profile (2)", calls: "createfolder downloadfile listfolder listfolder renamefile deletefolder"},
		"refused":        {fetch: `{"result":2000,"error":"bad url"}`, calls: "createfolder downloadfile deletefolder", err: "bad url"},
		"unknown result": {fetch: `{}`, calls: "createfolder downloadfile", err: "the file would be in the folder \".pcloud-mcp-"},
		"no metadata":    {fetch: `{"result":0}`, calls: "createfolder downloadfile", err: "the file would be in the folder \".pcloud-mcp-"},
		"move fails":     {name: "y.jpg", move: `{"result":5000,"error":"internal"}`, calls: "createfolder downloadfile listfolder listfolder renamefile", err: "still in the folder \".pcloud-mcp-"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var calls []string
			var incoming string
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				method := strings.TrimPrefix(r.URL.Path, "/")
				calls = append(calls, method)
				expect := func(key, want string) {
					if got := r.PostForm.Get(key); got != want {
						t.Errorf("%s: %s = %q; want %q", method, key, got, want)
					}
				}
				switch method {
				case "createfolder":
					expect("folderid", "3")
					incoming = r.PostForm.Get("name")
					fmt.Fprintf(w, `{"result":0,"metadata":{"name":%q,"folderid":77,"isfolder":true}}`, incoming)
				case "downloadfile":
					expect("folderid", "77")
					expect("url", "https://x/y")
					if tc.fetch != "" {
						io.WriteString(w, tc.fetch)
						return
					}
					fmt.Fprintf(w, fetched, tc.name)
				case "listfolder":
					expect("folderid", "3")
					io.WriteString(w, `{"result":0,"metadata":{"folderid":3,"isfolder":true,"contents":[{"name":"A.txt","fileid":5},{"name":"a (2).txt","fileid":6},{"name":".profile","fileid":7}]}}`)
				case "renamefile":
					expect("fileid", "12")
					expect("tofolderid", "3")
					if tc.move != "" {
						io.WriteString(w, tc.move)
						return
					}
					fmt.Fprintf(w, `{"result":0,"metadata":{"name":%q,"fileid":12,"size":9}}`, r.PostForm.Get("toname"))
				case "deletefolder":
					expect("folderid", "77")
					io.WriteString(w, `{"result":0}`)
				default:
					t.Errorf("unexpected %s", method)
				}
			})
			mds, err := c.UploadFromURL(context.Background(), "https://x/y", 3)
			if got := strings.Join(calls, " "); got != tc.calls {
				t.Errorf("calls = %s\nwant    %s", got, tc.calls)
			}
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("err = %v; want %q", err, tc.err)
				}
				return
			}
			if err != nil || len(mds) != 1 || mds[0].Name != tc.want || mds[0].FileID != 12 {
				t.Errorf("files = %+v, err = %v; want %q", mds, err, tc.want)
			}
		})
	}
}

func TestGetStreamLink(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/getaudiolink") {
			t.Errorf("endpoint = %s; want getaudiolink", r.URL.Path)
		}
		io.WriteString(w, `{"result":0,"hosts":["c1.pcloud.com"],"path":"/s/track.mp3"}`)
	})
	link, err := c.GetStreamLink(context.Background(), 9, true)
	if err != nil {
		t.Fatalf("GetStreamLink: %v", err)
	}
	if link != "https://c1.pcloud.com/s/track.mp3" {
		t.Errorf("stream link = %q", link)
	}
}

func TestExchangeOAuthCode(t *testing.T) {
	var sawSecretInURL bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "shh-secret") {
			sawSecretInURL = true
		}
		r.ParseForm()
		if r.PostForm.Get("client_secret") != "shh-secret" {
			t.Errorf("client_secret not in body: %v", r.PostForm)
		}
		if r.PostForm.Get("code") != "auth-code" {
			t.Errorf("code = %q", r.PostForm.Get("code"))
		}
		io.WriteString(w, `{"result":0,"access_token":"AT","token_type":"bearer","uid":777}`)
	}))
	defer srv.Close()

	host := strings.TrimPrefix(srv.URL, "http://")
	// ExchangeOAuthCode hardcodes https; point it back at the test server via a
	// transport that rewrites scheme+host.
	hc := &http.Client{Transport: rewriteTransport{host: host}}
	tok, err := ExchangeOAuthCode(context.Background(), hc, host, "cid", "shh-secret", "auth-code")
	if err != nil {
		t.Fatalf("ExchangeOAuthCode: %v", err)
	}
	if tok.AccessToken != "AT" || tok.UID != 777 {
		t.Errorf("token = %+v", tok)
	}
	if sawSecretInURL {
		t.Error("client_secret leaked into URL query")
	}
}

func TestExchangeOAuthCode_APIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":2012,"error":"Invalid code."}`)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	hc := &http.Client{Transport: rewriteTransport{host: host}}
	if _, err := ExchangeOAuthCode(context.Background(), hc, host, "cid", "sec", "bad"); err == nil {
		t.Error("expected APIError for bad code")
	}
}

// rewriteTransport forces every request to the test server, letting us exercise
// the https-only ExchangeOAuthCode against httptest's http listener.
type rewriteTransport struct{ host string }

func (rt rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r.URL.Scheme = "http"
	r.URL.Host = rt.host
	return http.DefaultTransport.RoundTrip(r)
}

// TestEnvelopeDecodes guards the assumption that result+payload coexist in one
// JSON object (pCloud does not nest the payload under a "data" key).
func TestEnvelopeDecodes(t *testing.T) {
	var out struct {
		envelope
		Metadata Metadata `json:"metadata"`
	}
	raw := `{"result":0,"metadata":{"name":"x","isfolder":false,"fileid":3}}`
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	if out.Result == nil || *out.Result != 0 || out.Metadata.FileID != 3 {
		t.Errorf("decoded = %+v", out)
	}
}

// TestStatFolder checks the lookup that package scope bases access decisions on.
func TestStatFolder(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if !strings.HasSuffix(r.URL.Path, "/listfolder") || r.PostForm.Get("folderid") != "5" || r.PostForm.Get("nofiles") != "1" {
			t.Errorf("unexpected call %s %v", r.URL.Path, r.PostForm)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"sub","folderid":5,"parentfolderid":3,"isfolder":true}}`)
	})
	md, err := c.StatFolder(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if md.FolderID != 5 || md.ParentFolderID != 3 {
		t.Errorf("metadata = %+v", md)
	}
}
