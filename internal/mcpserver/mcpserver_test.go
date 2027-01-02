package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terraincognita07/pcloud-mcp/internal/localdir"
	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
)

// redirectTransport forces every request to the test server regardless of host,
// so a real pcloud.Client can be exercised with no network.
type redirectTransport struct{ base *url.URL }

func (t redirectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r.URL.Scheme = t.base.Scheme
	r.URL.Host = t.base.Host
	return http.DefaultTransport.RoundTrip(r)
}

func newServer(t *testing.T, h http.HandlerFunc) (*Server, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	hc := &http.Client{Transport: redirectTransport{base: u}}
	return New(pcloud.New("tok", pcloud.RegionUS, pcloud.WithHTTPClient(hc)), testLocalDir(t)), srv
}

// testLocalDir allows the directory that holds every t.TempDir.
func testLocalDir(t *testing.T) *localdir.Dir {
	t.Helper()
	d, err := localdir.New(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestLocalToolsStayInAllowedFolder: each tool that touches the local disk must
// refuse a path outside the allowed folder, and explain itself when none is set,
// before it asks pCloud for anything.
func TestLocalToolsStayInAllowedFolder(t *testing.T) {
	allowed, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := localdir.New(allowed)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := newServer(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("request sent: %s", r.URL.Path) })
	for want, local := range map[error]*localdir.Dir{localdir.ErrOutside: dir, localdir.ErrOff: nil} {
		s.local = local
		_, _, errFile := s.DownloadFile(context.Background(), nil, DownloadFileInput{FileID: 1, Name: "a", Destination: outside})
		_, _, errFolder := s.DownloadFolder(context.Background(), nil, DownloadFolderInput{FolderID: 1, Name: "a", Destination: outside})
		_, _, errUpload := s.UploadFile(context.Background(), nil, UploadFileInput{LocalPath: secret})
		for tool, err := range map[string]error{"download_file": errFile, "download_folder": errFolder, "upload_file": errUpload} {
			if !errors.Is(err, want) {
				t.Errorf("%s: err = %v; want %v", tool, err, want)
			}
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 1 {
		t.Errorf("outside was changed: %v", entries)
	}
}

func TestListFolder(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":0,"metadata":{"name":"root","folderid":0,"isfolder":true,"contents":[
			{"name":"doc.pdf","isfolder":false,"fileid":5,"size":99,"contenttype":"application/pdf"},
			{"name":"Photos","isfolder":true,"folderid":7}
		]}}`)
	})
	_, out, err := s.ListFolder(context.Background(), nil, ListFolderInput{FolderID: 0})
	if err != nil {
		t.Fatalf("ListFolder: %v", err)
	}
	if len(out.Entries) != 2 {
		t.Fatalf("entries = %d; want 2", len(out.Entries))
	}
	if out.Entries[0].ID != 5 || out.Entries[0].Size == nil || *out.Entries[0].Size != 99 || out.Entries[0].IsFolder {
		t.Errorf("file entry wrong: %+v", out.Entries[0])
	}
	if out.Entries[1].ID != 7 || !out.Entries[1].IsFolder {
		t.Errorf("folder entry wrong: %+v", out.Entries[1])
	}
}

func TestListFolder_Pagination(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":0,"metadata":{"name":"big","folderid":1,"isfolder":true,"contents":[
			{"name":"a","isfolder":false,"fileid":1},
			{"name":"b","isfolder":false,"fileid":2},
			{"name":"c","isfolder":false,"fileid":3},
			{"name":"d","isfolder":false,"fileid":4},
			{"name":"e","isfolder":false,"fileid":5}
		]}}`)
	})
	_, out, err := s.ListFolder(context.Background(), nil, ListFolderInput{FolderID: 1, Offset: 1, Limit: 2})
	if err != nil {
		t.Fatalf("ListFolder: %v", err)
	}
	if out.Total != 5 || out.Offset != 1 || len(out.Entries) != 2 {
		t.Fatalf("page wrong: total=%d offset=%d n=%d", out.Total, out.Offset, len(out.Entries))
	}
	if out.Entries[0].Name != "b" || out.Entries[1].Name != "c" {
		t.Errorf("page contents wrong: %+v", out.Entries)
	}
	if !out.HasMore || out.NextOffset != 3 {
		t.Errorf("expected has_more with next_offset=3, got has_more=%v next=%d", out.HasMore, out.NextOffset)
	}

	// Last page: no more.
	_, last, err := s.ListFolder(context.Background(), nil, ListFolderInput{FolderID: 1, Offset: 4, Limit: 2})
	if err != nil {
		t.Fatalf("ListFolder last: %v", err)
	}
	if len(last.Entries) != 1 || last.HasMore || last.NextOffset != 0 {
		t.Errorf("last page wrong: n=%d has_more=%v next=%d", len(last.Entries), last.HasMore, last.NextOffset)
	}
}

func TestGetThumbnail(t *testing.T) {
	jpeg := "\xff\xd8\xff\xe0JPEGBYTES"
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getthumblink"):
			io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/t/p.jpg"}`)
		case strings.HasPrefix(r.URL.Path, "/t/"):
			io.WriteString(w, jpeg)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	res, out, err := s.GetThumbnail(context.Background(), nil, GetThumbnailInput{FileID: 7})
	if err != nil {
		t.Fatalf("GetThumbnail: %v", err)
	}
	if out.FileID != 7 || out.Size != "256x256" || out.Bytes != int64(len(jpeg)) {
		t.Errorf("output wrong: %+v", out)
	}
	if res == nil || len(res.Content) != 1 {
		t.Fatalf("expected one content block, got %+v", res)
	}
	img, ok := res.Content[0].(*mcp.ImageContent)
	if !ok {
		t.Fatalf("content is %T, want *mcp.ImageContent", res.Content[0])
	}
	if img.MIMEType != "image/jpeg" || string(img.Data) != jpeg {
		t.Errorf("image content wrong: mime=%q bytes=%q", img.MIMEType, img.Data)
	}
}

func TestGetThumbnail_RejectsBadSize(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("must not call API for an invalid size: %s", r.URL.Path)
	})
	for _, bad := range []string{"256", "0x0", "9999x9999", "axb", "256x"} {
		if _, _, err := s.GetThumbnail(context.Background(), nil, GetThumbnailInput{FileID: 7, Size: bad}); err == nil {
			t.Errorf("size %q should be rejected", bad)
		}
	}
}

func TestReadFile_Text(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getfilelink"):
			io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/dl/n.md"}`)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			io.WriteString(w, "# hello\nplain text body")
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	res, out, err := s.ReadFile(context.Background(), nil, ReadFileInput{FileID: 3})
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if out.Kind != "text" || res == nil || len(res.Content) != 1 {
		t.Fatalf("expected text content, out=%+v", out)
	}
	txt, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(txt.Text, "plain text body") {
		t.Errorf("text content wrong: %+v", res.Content[0])
	}
}

func TestReadFile_Image(t *testing.T) {
	jpeg := "\xff\xd8\xff\xe0imagebytes"
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getfilelink"):
			io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/dl/p.jpg"}`)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			io.WriteString(w, jpeg)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	res, out, err := s.ReadFile(context.Background(), nil, ReadFileInput{FileID: 3})
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if out.Kind != "image" || out.ContentType != "image/jpeg" {
		t.Fatalf("expected image, out=%+v", out)
	}
	img, ok := res.Content[0].(*mcp.ImageContent)
	if !ok || string(img.Data) != jpeg {
		t.Errorf("image content wrong: %+v", res.Content[0])
	}
}

// readServer serves body as the content of every file.
func readServer(t *testing.T, body string) *Server {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/getfilelink" {
			io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/dl/x"}`)
			return
		}
		io.WriteString(w, body)
	})
	return s
}

// TestReadFile_Kinds: what comes back for each sort of file, and that a link
// always says why there is no content.
func TestReadFile_Kinds(t *testing.T) {
	const jpeg = "\xff\xd8\xff\xe0"
	utf16le := "\xff\xfe" + "h\x00i\x00 \x00\x1f\x04\x3d\xd8\x00\xde" // "hi П😀"
	utf16be := "\xfe\xff" + "\x00h\x00i\x00 \x04\x1f\xd8\x3d\xde\x00"
	tests := []struct {
		name, body, kind, want string // want: the text, or a word of the reason
	}{
		{"empty", "", "text", ""},
		{"utf-8", "Привет", "text", "Привет"},
		{"utf-8 with mark", "\xef\xbb\xbfПривет", "text", "Привет"},
		{"utf-16 little endian", utf16le, "text", "hi П😀"},
		{"utf-16 big endian", utf16be, "text", "hi П😀"},
		{"utf-16 cut in half", utf16le + "x", "link", "UTF-16"},
		{"windows-1251", "\xcf\xf0\xe8\xe2\xe5\xf2, world", "link", "Windows-1251"},
		{"binary", "\x00\x01\x02\x03", "link", "neither text nor an image"},
		{"image at the limit", jpeg + strings.Repeat("x", maxInlineImage-len(jpeg)), "image", ""},
		{"image over the limit", jpeg + strings.Repeat("x", maxInlineImage-len(jpeg)+1), "link", "pcloud_get_thumbnail"},
		{"text over the limit", strings.Repeat("x", maxReadFile+1), "link", "10 MiB"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, out, err := readServer(t, tc.body).ReadFile(context.Background(), nil, ReadFileInput{FileID: 3})
			if err != nil || out.Kind != tc.kind {
				t.Fatalf("out = %+v, err = %v; want kind %q", out, err, tc.kind)
			}
			switch tc.kind {
			case "text":
				if len(res.Content) != 1 || res.Content[0].(*mcp.TextContent).Text != tc.want {
					t.Errorf("content = %+v; want exactly %q", res.Content, tc.want)
				}
			case "link":
				if res != nil || out.Link == "" || !strings.Contains(out.Reason, tc.want) {
					t.Errorf("res = %v, out = %+v; want a link and a reason with %q", res, out, tc.want)
				}
			}
		})
	}
}

// TestReadFile_Paging follows the notes the way a model would. The parts must
// join back into the text, stay within the limit and never split a character.
func TestReadFile_Paging(t *testing.T) {
	text := strings.Repeat("Жук 🐞 ", 60_000) // 1, 2 and 4 byte characters
	s := readServer(t, text)
	for _, size := range []int{1, 0, 100_001, 1 << 30} {
		body := text
		if size == 1 {
			body = text[:30] // one character at a time is enough on a short text
			s := readServer(t, body)
			checkPaging(t, s, body, size, utf8.UTFMax)
			continue
		}
		limit := size
		if size == 0 {
			limit = defaultTextPage
		}
		checkPaging(t, s, body, size, min(limit, maxTextPage))
	}
	for _, offset := range []int{-1, len(text) + 1} {
		if _, _, err := s.ReadFile(context.Background(), nil, ReadFileInput{FileID: 3, Offset: offset}); err == nil {
			t.Errorf("offset %d accepted", offset)
		}
	}
}

func checkPaging(t *testing.T, s *Server, text string, maxBytes, limit int) {
	t.Helper()
	next := regexp.MustCompile(`offset=(\d+)\.\]$`)
	var got strings.Builder
	for offset := 0; ; {
		res, _, err := s.ReadFile(context.Background(), nil, ReadFileInput{FileID: 3, Offset: offset, MaxBytes: maxBytes})
		if err != nil {
			t.Fatal(err)
		}
		page := res.Content[0].(*mcp.TextContent).Text
		if page == "" || len(page) > limit || !utf8.ValidString(page) {
			t.Fatalf("max_bytes=%d offset=%d: part of %d bytes, valid=%v; want 1..%d", maxBytes, offset, len(page), utf8.ValidString(page), limit)
		}
		got.WriteString(page)
		if len(res.Content) != 2 {
			t.Fatalf("max_bytes=%d offset=%d: a part must carry a note", maxBytes, offset)
		}
		note := res.Content[1].(*mcp.TextContent).Text
		m := next.FindStringSubmatch(note)
		if m == nil {
			if !strings.Contains(note, "end of the file") {
				t.Errorf("last note = %q", note)
			}
			break
		}
		offset, _ = strconv.Atoi(m[1])
	}
	if got.String() != text {
		t.Errorf("max_bytes=%d: the parts do not join back into the text", maxBytes)
	}
}

func TestAccountInfo(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":0,"email":"u@x.io","emailverified":true,"userid":1,"quota":100,"usedquota":40,"premium":false}`)
	})
	_, out, err := s.AccountInfo(context.Background(), nil, AccountInfoInput{})
	if err != nil {
		t.Fatalf("AccountInfo: %v", err)
	}
	if out.Email != "u@x.io" || out.QuotaBytes != 100 || out.UsedBytes != 40 || !out.EmailVerified {
		t.Errorf("account info = %+v", out)
	}
}

func TestFileInfo(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":0,"sha256":"deadbeef","metadata":{"name":"r.jpg","fileid":7,"size":2048,"contenttype":"image/jpeg"}}`)
	})
	_, out, err := s.FileInfo(context.Background(), nil, FileInfoInput{FileID: 7})
	if err != nil {
		t.Fatalf("FileInfo: %v", err)
	}
	if out.FileID != 7 || out.Name != "r.jpg" || out.Size != 2048 || out.ContentType != "image/jpeg" || out.SHA256 != "deadbeef" {
		t.Errorf("file info = %+v", out)
	}
}

func TestCopyFile(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/copyfile") {
			t.Errorf("endpoint = %s", r.URL.Path)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"c.txt","fileid":99,"size":5,"isfolder":false}}`)
	})
	_, out, err := s.CopyFile(context.Background(), nil, CopyFileInput{FileID: 5, ToFolderID: 9})
	if err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	if out.ID != 99 || out.IsFolder || out.Name != "c.txt" {
		t.Errorf("copy file entry = %+v", out)
	}
}

func TestCopyFolder(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/copyfolder") {
			t.Errorf("endpoint = %s", r.URL.Path)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"D2","folderid":111,"isfolder":true}}`)
	})
	_, out, err := s.CopyFolder(context.Background(), nil, CopyFolderInput{FolderID: 1, ToFolderID: 0, NewName: "D2"})
	if err != nil {
		t.Fatalf("CopyFolder: %v", err)
	}
	if out.ID != 111 || !out.IsFolder || out.Name != "D2" {
		t.Errorf("copy folder entry = %+v", out)
	}
}

func TestCreateFolder(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/createfolder") {
			t.Errorf("endpoint = %s", r.URL.Path)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"New","folderid":77,"isfolder":true}}`)
	})
	_, out, err := s.CreateFolder(context.Background(), nil, CreateFolderInput{ParentID: 0, Name: "New"})
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	if out.FolderID != 77 || out.Name != "New" {
		t.Errorf("create folder result = %+v", out)
	}
}

// TestCreateFolder_RequiresName is the empty-name guard rejection path: the
// handler must refuse before calling the API.
func TestCreateFolder_RequiresName(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("must not call API when name is empty")
	})
	if _, _, err := s.CreateFolder(context.Background(), nil, CreateFolderInput{ParentID: 0, Name: ""}); err == nil {
		t.Error("expected error when name is empty")
	}
}

func TestDeleteFile(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/deletefile") {
			t.Errorf("wrong endpoint: %s", r.URL.Path)
		}
		io.WriteString(w, `{"result":0}`)
	})
	_, out, err := s.DeleteFile(context.Background(), nil, DeleteFileInput{FileID: 5})
	if err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if !out.Deleted {
		t.Error("expected Deleted=true")
	}
}

func TestDeleteLink(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/deletepublink") {
			t.Errorf("endpoint = %s", r.URL.Path)
		}
		io.WriteString(w, `{"result":0}`)
	})
	_, out, err := s.DeleteLink(context.Background(), nil, DeleteLinkInput{LinkID: 55})
	if err != nil {
		t.Fatalf("DeleteLink: %v", err)
	}
	if !out.Deleted {
		t.Error("expected Deleted=true")
	}
}

func TestShareFolder(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/getfolderpublink") {
			t.Errorf("endpoint = %s", r.URL.Path)
		}
		io.WriteString(w, `{"result":0,"link":"https://e.pcloud.link/F","linkid":9}`)
	})
	_, out, err := s.ShareFolder(context.Background(), nil, ShareFolderInput{FolderID: 3})
	if err != nil {
		t.Fatalf("ShareFolder: %v", err)
	}
	if !strings.Contains(out.Link, "pcloud.link") || out.LinkID != 9 {
		t.Errorf("share folder result = %+v", out)
	}
}

func TestUploadFromURL(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if !strings.HasSuffix(r.URL.Path, "/downloadfile") || r.PostForm.Get("url") != "https://x/y.jpg" {
			t.Errorf("endpoint/param wrong: %s %v", r.URL.Path, r.PostForm)
		}
		io.WriteString(w, `{"result":0,"metadata":[{"name":"y.jpg","fileid":12,"size":9}]}`)
	})
	_, out, err := s.UploadFromURL(context.Background(), nil, UploadFromURLInput{URL: "https://x/y.jpg", FolderID: 3})
	if err != nil {
		t.Fatalf("UploadFromURL: %v", err)
	}
	if len(out.Files) != 1 || out.Files[0].ID != 12 {
		t.Errorf("files = %+v", out.Files)
	}
}

func TestUploadFromURL_RequiresURL(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("must not call API without a url")
	})
	if _, _, err := s.UploadFromURL(context.Background(), nil, UploadFromURLInput{FolderID: 3}); err == nil {
		t.Error("expected error when url is missing")
	}
}

func TestGetMediaLink(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/getvideolink") {
			t.Errorf("endpoint = %s; want getvideolink", r.URL.Path)
		}
		io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/v/clip.mp4"}`)
	})
	_, out, err := s.GetMediaLink(context.Background(), nil, GetMediaLinkInput{FileID: 9})
	if err != nil {
		t.Fatalf("GetMediaLink: %v", err)
	}
	if !strings.HasSuffix(out.Link, "/v/clip.mp4") {
		t.Errorf("media link = %q", out.Link)
	}
}

func TestDownloadFile(t *testing.T) {
	size := 7
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/checksumfile":
			fmt.Fprintf(w, `{"result":0,"metadata":{"name":"x.txt","fileid":1,"size":%d}}`, size)
		case strings.HasSuffix(r.URL.Path, "/getfilelink"):
			io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/dl/x"}`)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			io.WriteString(w, "payload")
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	dest := t.TempDir()
	_, out, err := s.DownloadFile(context.Background(), nil, DownloadFileInput{FileID: 1, Name: "x.txt", Destination: dest})
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	if out.Files != 1 || out.Bytes != 7 {
		t.Errorf("result = %+v", out)
	}
	b, _ := os.ReadFile(filepath.Join(dest, "x.txt"))
	if string(b) != "payload" {
		t.Errorf("file content = %q", b)
	}

	size = 8
	if _, _, err := s.DownloadFile(context.Background(), nil, DownloadFileInput{FileID: 1, Name: "y.txt", Destination: dest}); err == nil {
		t.Error("accepted a file shorter than pCloud says")
	}
	if _, _, err := s.DownloadFile(context.Background(), nil, DownloadFileInput{FileID: 1, Name: "../y.txt", Destination: filepath.Join(dest, "new")}); err == nil {
		t.Error("accepted an unsafe name")
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 1 {
		t.Errorf("refused downloads left something behind: %v", entries)
	}
}

// TestDownloadFolder_ReportsPartialResult: when the link for the second file
// fails, the user must learn what is already on disk.
func TestDownloadFolder_ReportsPartialResult(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case r.URL.Path == "/listfolder":
			io.WriteString(w, `{"result":0,"metadata":{"isfolder":true,"contents":[{"name":"a","fileid":1,"size":3},{"name":"b","fileid":2,"size":3}]}}`)
		case r.URL.Path == "/getfilelink" && r.PostForm.Get("fileid") == "1":
			io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/dl"}`)
		case r.URL.Path == "/dl":
			io.WriteString(w, "aaa")
		default:
			io.WriteString(w, `{"result":2009,"error":"File not found."}`)
		}
	})
	dest := t.TempDir()
	_, _, err := s.DownloadFolder(context.Background(), nil, DownloadFolderInput{FolderID: 1, Name: "D", Destination: dest})
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"File not found", "1 files (3 bytes)", filepath.Join(dest, "D")} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestDownloadFolder_RejectsTraversalName is the MCP-layer guard: a folder whose
// own name is ".." must be refused before any network call, and nothing may be
// created outside the destination.
func TestDownloadFolder_RejectsTraversalName(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("no network call should happen for an unsafe folder name: %s", r.URL.Path)
	})
	parent := t.TempDir()
	dest := filepath.Join(parent, "dest")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.DownloadFolder(context.Background(), nil, DownloadFolderInput{FolderID: 1, Name: "..", Destination: dest})
	if err == nil {
		t.Fatal("expected rejection of '..' folder name")
	}
	// Nothing escaped into the parent dir.
	entries, _ := os.ReadDir(parent)
	if len(entries) != 1 || entries[0].Name() != "dest" {
		t.Errorf("parent dir modified: %v", entries)
	}
}

func TestUploadFile(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		_, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Filename != "up.txt" {
			t.Errorf("filename = %q", hdr.Filename)
		}
		io.WriteString(w, `{"result":0,"metadata":[{"name":"up.txt","fileid":55,"size":4}]}`)
	})
	local := filepath.Join(t.TempDir(), "up.txt")
	if err := os.WriteFile(local, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, out, err := s.UploadFile(context.Background(), nil, UploadFileInput{LocalPath: local, FolderID: 0})
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if out.FileID != 55 || out.Name != "up.txt" {
		t.Errorf("result = %+v", out)
	}
}

func TestUploadFile_MissingLocalFile(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("should not call API when local file is missing")
	})
	_, _, err := s.UploadFile(context.Background(), nil, UploadFileInput{LocalPath: filepath.Join(t.TempDir(), "nope.txt")})
	if err == nil {
		t.Error("expected error for missing local file")
	}
}

// TestUploadFile_RejectsUnsafeExplicitName holds the model-supplied name
// override to the same safepath rule as save_text (the default name — the local
// file's own base name — is trusted user input and stays un-checked).
func TestUploadFile_RejectsUnsafeExplicitName(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("should not call API for an unsafe explicit name")
	})
	local := filepath.Join(t.TempDir(), "ok.txt")
	if err := os.WriteFile(local, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../evil", "a/b.txt", "con"} {
		if _, _, err := s.UploadFile(context.Background(), nil, UploadFileInput{LocalPath: local, Name: bad}); err == nil {
			t.Errorf("explicit name %q must be rejected", bad)
		}
	}
}

func TestDeleteFolder(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/deletefolderrecursive") {
			t.Errorf("wrong endpoint: %s", r.URL.Path)
		}
		io.WriteString(w, `{"result":0}`)
	})
	_, out, err := s.DeleteFolder(context.Background(), nil, DeleteFolderInput{FolderID: 9})
	if err != nil {
		t.Fatalf("DeleteFolder: %v", err)
	}
	if !out.Deleted {
		t.Error("expected Deleted=true")
	}
}

func TestMoveFile_RequiresAnArgument(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("should not call API with no rename/move target")
	})
	if _, _, err := s.MoveFile(context.Background(), nil, MoveFileInput{FileID: 1}); err == nil {
		t.Error("expected error when neither new_name nor to_folder_id is set")
	}
}

func int64Ptr(v int64) *int64 { return &v }

// nameFree answers the lookups made before a move so that the name is free, and
// passes the move itself to h.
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

// TestMoveFile_ReportsReplacedFile: a file created in the instant between the
// name check and the move is replaced by pCloud; the user must hear about it.
func TestMoveFile_ReportsReplacedFile(t *testing.T) {
	s, _ := newServer(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":0,"metadata":{"name":"a.txt","fileid":1,"deletedfileid":77}}`)
	}))
	_, out, err := s.MoveFile(context.Background(), nil, MoveFileInput{FileID: 1, ToFolderID: int64Ptr(8)})
	if err != nil {
		t.Fatal(err)
	}
	if out.ID != 1 || out.ReplacedFileID != 77 {
		t.Errorf("out = %+v; want id 1 and replaced file 77", out)
	}
}

// TestMoveFile_ToRoot pins that to_folder_id=0 means "move to the account
// root" — a real destination — not "keep in place" (the old zero-sentinel bug).
func TestMoveFile_ToRoot(t *testing.T) {
	s, _ := newServer(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if got, ok := r.PostForm["tofolderid"]; !ok || got[0] != "0" {
			t.Errorf("tofolderid = %v (present=%v); want explicit \"0\"", got, ok)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"a.txt","fileid":1,"parentfolderid":0}}`)
	}))
	if _, _, err := s.MoveFile(context.Background(), nil, MoveFileInput{FileID: 1, ToFolderID: int64Ptr(0)}); err != nil {
		t.Fatalf("MoveFile to root: %v", err)
	}
}

func TestMoveFolder_RequiresAnArgument(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("should not call API with no rename/move target")
	})
	if _, _, err := s.MoveFolder(context.Background(), nil, MoveFolderInput{FolderID: 1}); err == nil {
		t.Error("expected error when neither new_name nor to_folder_id is set")
	}
}

func TestMoveFolder(t *testing.T) {
	s, _ := newServer(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/renamefolder") {
			t.Errorf("wrong endpoint: %s", r.URL.Path)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"D2","folderid":3,"isfolder":true}}`)
	}))
	_, out, err := s.MoveFolder(context.Background(), nil, MoveFolderInput{FolderID: 3, NewName: "D2"})
	if err != nil {
		t.Fatalf("MoveFolder: %v", err)
	}
	if out.ID != 3 || !out.IsFolder || out.Name != "D2" {
		t.Errorf("move folder entry = %+v", out)
	}
}

// TestMoveFolder_ToRoot is MoveFile_ToRoot's twin: to_folder_id=0 means "move
// to the account root" — a real destination — not "keep in place" (the old
// zero-sentinel bug), and the same pointer semantics apply to folders.
func TestMoveFolder_ToRoot(t *testing.T) {
	s, _ := newServer(t, nameFree(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if got, ok := r.PostForm["tofolderid"]; !ok || got[0] != "0" {
			t.Errorf("tofolderid = %v (present=%v); want explicit \"0\"", got, ok)
		}
		io.WriteString(w, `{"result":0,"metadata":{"name":"D","folderid":1,"parentfolderid":0,"isfolder":true}}`)
	}))
	if _, _, err := s.MoveFolder(context.Background(), nil, MoveFolderInput{FolderID: 1, ToFolderID: int64Ptr(0)}); err != nil {
		t.Fatalf("MoveFolder to root: %v", err)
	}
}

func TestShareFile(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":0,"link":"https://my.pcloud.com/publink/show?code=XYZ"}`)
	})
	_, out, err := s.ShareFile(context.Background(), nil, ShareFileInput{FileID: 1})
	if err != nil {
		t.Fatalf("ShareFile: %v", err)
	}
	if !strings.Contains(out.Link, "publink") {
		t.Errorf("link = %q", out.Link)
	}
}

func TestSaveText(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if hdr.Filename != "note.md" {
			t.Errorf("filename = %q", hdr.Filename)
		}
		body, _ := io.ReadAll(f)
		if string(body) != "hello world" {
			t.Errorf("content = %q", body)
		}
		io.WriteString(w, `{"result":0,"metadata":[{"name":"note.md","fileid":42,"size":11}]}`)
	})
	_, out, err := s.SaveText(context.Background(), nil, SaveTextInput{FolderID: 0, Name: "note.md", Content: "hello world"})
	if err != nil {
		t.Fatalf("SaveText: %v", err)
	}
	if out.FileID != 42 {
		t.Errorf("result = %+v", out)
	}
}

// TestSaveText_RejectsUnsafeName is the security check: a file name that tries to
// traverse must be refused before any API call.
func TestSaveText_RejectsUnsafeName(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("must not call API for an unsafe name: %s", r.URL.Path)
	})
	if _, _, err := s.SaveText(context.Background(), nil, SaveTextInput{Name: "../evil", Content: "x"}); err == nil {
		t.Error("expected rejection of traversal name in save_text")
	}
}

func TestAPIErrorPropagates(t *testing.T) {
	s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":2005,"error":"Directory does not exist."}`)
	})
	if _, _, err := s.ListFolder(context.Background(), nil, ListFolderInput{FolderID: 123}); err == nil {
		t.Error("expected API error to propagate to the tool handler")
	}
}

// TestShare_RefusesBadLimits: a restriction that cannot be applied must stop the
// link from being created, never be dropped.
func TestShare_RefusesBadLimits(t *testing.T) {
	future := time.Now().UTC().Add(time.Hour).Format(time.DateTime)
	past := time.Now().UTC().Add(-time.Minute).Format(time.DateTime)
	tests := []struct {
		name, expire string
		max          *int64
		ok           bool
	}{
		{"no limits", "", nil, true},
		{"future date, one download", future, int64Ptr(1), true},
		{"zero downloads", "", int64Ptr(0), false},
		{"negative downloads", "", int64Ptr(-1), false},
		{"date in words", "tomorrow", nil, false},
		{"date without time", "2099-01-01", nil, false},
		{"no such day", "2099-02-30 00:00:00", nil, false},
		{"past date", past, nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sent := 0
			s, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				sent++
				io.WriteString(w, `{"result":0,"link":"https://pub/x","linkid":1}`)
			})
			_, _, errFile := s.ShareFile(context.Background(), nil, ShareFileInput{FileID: 1, ExpireDate: tc.expire, MaxDownloads: tc.max})
			_, _, errFolder := s.ShareFolder(context.Background(), nil, ShareFolderInput{FolderID: 1, ExpireDate: tc.expire, MaxDownloads: tc.max})
			if tc.ok && (errFile != nil || errFolder != nil || sent != 2) {
				t.Errorf("file: %v, folder: %v, sent %d; want two links", errFile, errFolder, sent)
			}
			if !tc.ok && (errFile == nil || errFolder == nil || sent != 0) {
				t.Errorf("file: %v, folder: %v, sent %d; want two refusals and no request", errFile, errFolder, sent)
			}
		})
	}
}

// TestPaginate covers the values a model can get wrong: they must neither crash
// the server nor let one page grow without bound.
func TestPaginate(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		total, offset, limit int
		start, end, next     int // next 0 = no more pages
	}{
		{"defaults", 500, 0, 0, 0, 200, 200},
		{"negative limit", 500, 0, -5, 0, 200, 200},
		{"limit above the cap", 5000, 0, 4000, 0, 1000, 1000},
		{"negative offset", 10, -3, 4, 0, 4, 4},
		{"last page", 10, 8, 4, 8, 10, 0},
		{"offset past the end", 10, 99, 4, 10, 10, 0},
		{"empty folder", 0, 0, 0, 0, 0, 0},
	} {
		start, end, more, next := paginate(tc.total, tc.offset, tc.limit)
		if start != tc.start || end != tc.end || next != tc.next || more != (tc.next != 0) {
			t.Errorf("%s: got [%d,%d) more=%v next=%d; want [%d,%d) next=%d", tc.name, start, end, more, next, tc.start, tc.end, tc.next)
		}
	}
}

// TestGetThumbnail_SizeCap: exactly 8 MiB passes, one byte more is an error.
func TestGetThumbnail_SizeCap(t *testing.T) {
	for extra, ok := range map[int]bool{0: true, 1: false} {
		s, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/getthumblink" {
				io.WriteString(w, `{"result":0,"hosts":["cdn"],"path":"/dl"}`)
				return
			}
			_, _ = w.Write(make([]byte, maxThumbBytes+extra))
		})
		if _, _, err := s.GetThumbnail(context.Background(), nil, GetThumbnailInput{FileID: 1}); (err == nil) != ok {
			t.Errorf("%d bytes over the cap: err = %v", extra, err)
		}
	}
}
