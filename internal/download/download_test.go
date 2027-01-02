package download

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
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
	"github.com/terraincognita07/pcloud-mcp/internal/safepath"
)

// redirectTransport sends every request — pCloud API calls and CDN downloads
// alike — to a single test server, regardless of the host in the URL. It lets
// the tests drive a real pcloud.Client through its public API with no live
// network and no test-only seam baked into the client.
type redirectTransport struct {
	base *url.URL
	rt   http.RoundTripper
}

func (t redirectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r.URL.Scheme = t.base.Scheme
	r.URL.Host = t.base.Host
	return t.rt.RoundTrip(r)
}

// newIn returns a Downloader that writes into the directory base.
func newIn(t *testing.T, src Source, base string) *Downloader {
	t.Helper()
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return New(src, root)
}

func testClient(t *testing.T, srv *httptest.Server) *pcloud.Client {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Transport: redirectTransport{base: u, rt: http.DefaultTransport}}
	return pcloud.New("tok", pcloud.RegionUS, pcloud.WithHTTPClient(hc))
}

// fileBytes is the canned content the fake CDN returns, keyed by fileid.
var fileBytes = map[string]string{
	"10": "aaa",
	"11": "bbbbb",
}

// benignServer answers getfilelink with a link back to itself and serves the
// canned bytes for each fileid.
func benignServer(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getfilelink"):
			r.ParseForm()
			id := r.PostForm.Get("fileid")
			io.WriteString(w, `{"result":0,"hosts":["cdn.example"],"path":"/dl/`+id+`"}`)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			id := strings.TrimPrefix(r.URL.Path, "/dl/")
			io.WriteString(w, fileBytes[id])
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
}

// TestFile_PartialDownloadCleanedUp is the regression test for the "a failed
// download never leaves truncated data behind" invariant. The fake CDN promises
// more bytes via Content-Length than it actually sends, then closes — the client
// sees an unexpected EOF mid-copy, and the partial file must be removed.
func TestFile_PartialDownloadCleanedUp(t *testing.T) {
	srv := failingCDN(t)
	defer srv.Close()

	base := t.TempDir()
	d := newIn(t, testClient(t, srv), base)

	_, err := d.File(context.Background(), &pcloud.Metadata{Name: "broken.bin", FileID: 1, Size: 100})
	if err == nil {
		t.Fatal("expected an error from a truncated download")
	}
	// Neither the target nor any temp file may be left behind.
	if _, statErr := os.Stat(filepath.Join(base, "broken.bin")); !os.IsNotExist(statErr) {
		t.Errorf("partial file was left behind (stat err: %v); it must be removed", statErr)
	}
	if entries, _ := os.ReadDir(base); len(entries) != 0 {
		t.Errorf("leftover files after failed download: %v", entries)
	}
}

// failingCDN answers getfilelink, then serves a body that dies mid-transfer
// (Content-Length promises more bytes than are sent before the hijack-close).
func failingCDN(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getfilelink"):
			io.WriteString(w, `{"result":0,"hosts":["cdn.example"],"path":"/dl/x"}`)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("aaa"))
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
			}
		}
	}))
}

// TestFile_NeverReplacesLocalFile covers both moments the name can be taken:
// before the download starts, and while the bytes are on their way.
func TestFile_NeverReplacesLocalFile(t *testing.T) {
	const original = "the only copy"
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("appears during transfer=%v", during), func(t *testing.T) {
			base := t.TempDir()
			target := filepath.Join(base, "a.txt")
			put := func() {
				if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
					t.Error(err)
				}
			}
			if !during {
				put()
			}
			d := newIn(t, stubSource{"10": func(w io.Writer) {
				if !during {
					t.Error("transferred a file that could not be saved")
				}
				put()
				io.WriteString(w, "aaa")
			}}, base)
			_, err := d.File(context.Background(), &pcloud.Metadata{Name: "a.txt", FileID: 10, Size: 3})
			if !errors.Is(err, ErrExists) {
				t.Errorf("err = %v; want ErrExists", err)
			}
			if got := readFile(t, target); got != original {
				t.Errorf("local file replaced: %q", got)
			}
			if entries, _ := os.ReadDir(base); len(entries) != 1 {
				t.Errorf("temp files left: %v", entries)
			}
		})
	}
}

// TestFile_ConcurrentDownloadsOneWins: two downloads of one name must not end
// with the later silently replacing the earlier.
func TestFile_ConcurrentDownloadsOneWins(t *testing.T) {
	base := t.TempDir()
	var ready sync.WaitGroup
	ready.Add(2)
	d := newIn(t, stubSource{"10": func(w io.Writer) {
		ready.Done()
		ready.Wait() // both are past the early check
		io.WriteString(w, "aaa")
	}}, base)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := d.File(context.Background(), &pcloud.Metadata{Name: "a.txt", FileID: 10, Size: 3})
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), ErrExists) {
		t.Errorf("errors = %v, %v; want one success and one ErrExists", a, b)
	}
	if got := readFile(t, filepath.Join(base, "a.txt")); got != "aaa" {
		t.Errorf("content = %q", got)
	}
}

// TestFolder_LocalObstacles: whatever already sits at a path the tree needs, it
// keeps its content, and nothing is written through a symlink.
func TestFolder_LocalObstacles(t *testing.T) {
	tree := &pcloud.Metadata{IsFolder: true, Contents: []pcloud.Metadata{
		{Name: "sub", IsFolder: true, Contents: []pcloud.Metadata{{Name: "a.txt", FileID: 10, Size: 3}}},
	}}
	write := func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(t *testing.T, to, at string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(at), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, at); err != nil {
			t.Skip("symlinks unavailable: ", err)
		}
	}
	tests := map[string]struct {
		prepare func(t *testing.T, base, other string)
		ok      bool
	}{
		"nothing there":        {func(*testing.T, string, string) {}, true},
		"directories exist":    {func(t *testing.T, base, _ string) { write(t, filepath.Join(base, "D", "sub", "b.txt")) }, true},
		"target file exists":   {func(t *testing.T, base, _ string) { write(t, filepath.Join(base, "D", "sub", "a.txt")) }, false},
		"file in place of sub": {func(t *testing.T, base, _ string) { write(t, filepath.Join(base, "D", "sub")) }, false},
		"file in place of D":   {func(t *testing.T, base, _ string) { write(t, filepath.Join(base, "D")) }, false},
		"D links elsewhere":    {func(t *testing.T, base, other string) { link(t, other, filepath.Join(base, "D")) }, false},
		"sub links elsewhere":  {func(t *testing.T, base, other string) { link(t, other, filepath.Join(base, "D", "sub")) }, false},
		"target links elsewhere": {func(t *testing.T, base, other string) {
			link(t, filepath.Join(other, "x"), filepath.Join(base, "D", "sub", "a.txt"))
		}, false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			base, other := t.TempDir(), t.TempDir()
			tc.prepare(t, base, other)
			_, err := newIn(t, stubSource{"10": func(w io.Writer) { io.WriteString(w, "aaa") }}, base).Folder(context.Background(), "D", tree)
			if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, ErrExists)) {
				t.Errorf("err = %v; want success = %v, else ErrExists", err, tc.ok)
			}
			if entries, _ := os.ReadDir(other); len(entries) != 0 {
				t.Errorf("written outside the destination: %v", entries)
			}
			_ = filepath.WalkDir(base, func(path string, e os.DirEntry, _ error) error {
				if e.Type().IsRegular() {
					if got := readFile(t, path); got != "mine" && !tc.ok {
						t.Errorf("%s = %q; want the original content only", path, got)
					}
				}
				return nil
			})
		})
	}
}

// TestFolder_ChecksEverythingFirst: a problem known from the listing must not
// surface after part of the tree is already on disk.
func TestFolder_ChecksEverythingFirst(t *testing.T) {
	good := pcloud.Metadata{Name: "a.txt", FileID: 10, Size: 3}
	deep := func(bad pcloud.Metadata) *pcloud.Metadata {
		return &pcloud.Metadata{Contents: []pcloud.Metadata{good, {Name: "sub", IsFolder: true, Contents: []pcloud.Metadata{good, bad}}}}
	}
	trees := map[string]*pcloud.Metadata{
		"unsafe file name":   deep(pcloud.Metadata{Name: "call 12:30.txt", FileID: 10, Size: 3}),
		"unsafe folder name": deep(pcloud.Metadata{Name: "..", IsFolder: true}),
		"too long file name": deep(pcloud.Metadata{Name: strings.Repeat("я", 150), FileID: 10}),
		"name listed twice":  deep(good),
		"taken file name":    deep(pcloud.Metadata{Name: "taken.txt", FileID: 10, Size: 3}),
	}
	for name, tree := range trees {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			if err := os.MkdirAll(filepath.Join(base, "D", "sub"), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "D", "sub", "taken.txt"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			stats, err := newIn(t, stubSource{"10": func(io.Writer) { t.Error("transfer started") }}, base).Folder(context.Background(), "D", tree)
			if err == nil || stats.Files != 0 {
				t.Errorf("stats = %+v, err = %v; want a refusal before any file", stats, err)
			}
			if _, err := os.Stat(filepath.Join(base, "D", "a.txt")); !os.IsNotExist(err) {
				t.Error("a file landed on disk before the check finished")
			}
		})
	}
}

// TestFolder_SizeMismatch: the second file arrives complete but shorter than
// listed. It must not be saved, and the count must cover the first one only.
func TestFolder_SizeMismatch(t *testing.T) {
	base := t.TempDir()
	d := newIn(t, stubSource{
		"10": func(w io.Writer) { io.WriteString(w, "aaa") },
		"11": func(w io.Writer) { io.WriteString(w, "b") },
		"12": func(io.Writer) {},
	}, base)
	tree := &pcloud.Metadata{Contents: []pcloud.Metadata{
		{Name: "empty", FileID: 12, Size: 0},
		{Name: "a", FileID: 10, Size: 3},
		{Name: "b", FileID: 11, Size: 1000},
	}}
	stats, err := d.Folder(context.Background(), "D", tree)
	if err == nil || stats != (Stats{Files: 2, Bytes: 3}) {
		t.Errorf("stats = %+v, err = %v; want an error after 2 files / 3 bytes", stats, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(base, "D")); len(entries) != 2 {
		t.Errorf("on disk: %v; want empty and a", entries)
	}
}

// TestFile_WrongSizeIsRefused: too much is as wrong as too little, also for a file
// listed as empty.
func TestFile_WrongSizeIsRefused(t *testing.T) {
	for _, size := range []int64{0, 2, 4} {
		base := t.TempDir()
		_, err := newIn(t, stubSource{"10": func(w io.Writer) { io.WriteString(w, "aaa") }}, base).File(context.Background(), &pcloud.Metadata{Name: "a", FileID: 10, Size: size})
		if entries, _ := os.ReadDir(base); err == nil || len(entries) != 0 {
			t.Errorf("3 bytes for a listed size of %d: err = %v, on disk %v", size, err, entries)
		}
	}
}

// TestFile_LongName: the temp file must fit wherever the final name does. 240
// bytes is under the usual limit of 255, also as 120 two-byte letters.
func TestFile_LongName(t *testing.T) {
	for _, name := range []string{strings.Repeat("a", 240), strings.Repeat("я", 120)} {
		base := t.TempDir()
		if _, err := newIn(t, stubSource{"10": func(w io.Writer) { io.WriteString(w, "aaa") }}, base).File(context.Background(), &pcloud.Metadata{Name: name, FileID: 10, Size: 3}); err != nil {
			t.Errorf("name of %d bytes: %v", len(name), err)
		}
	}
}

// stubSource serves file ids from memory.
type stubSource map[string]func(io.Writer)

func (s stubSource) GetFileLink(_ context.Context, fileID int64, _ bool) (string, error) {
	return strconv.FormatInt(fileID, 10), nil
}

func (s stubSource) Download(_ context.Context, link string, w io.Writer) (int64, error) {
	cw := &countingWriter{w: w}
	s[link](cw)
	return cw.n, nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func TestFolder_DownloadsTree(t *testing.T) {
	srv := benignServer(t)
	defer srv.Close()
	base := t.TempDir()
	d := newIn(t, testClient(t, srv), base)

	root := &pcloud.Metadata{
		Name: "root", IsFolder: true, FolderID: 1,
		Contents: []pcloud.Metadata{
			{Name: "a.txt", IsFolder: false, FileID: 10, Size: 3},
			{Name: "sub", IsFolder: true, FolderID: 2, Contents: []pcloud.Metadata{
				{Name: "b.txt", IsFolder: false, FileID: 11, Size: 5},
			}},
		},
	}
	stats, err := d.Folder(context.Background(), "D", root)
	if err != nil {
		t.Fatalf("Folder: %v", err)
	}
	if stats.Files != 2 || stats.Bytes != 8 {
		t.Errorf("stats = %+v; want 2 files / 8 bytes", stats)
	}
	if got := readFile(t, filepath.Join(base, "D", "a.txt")); got != "aaa" {
		t.Errorf("a.txt = %q", got)
	}
	if got := readFile(t, filepath.Join(base, "D", "sub", "b.txt")); got != "bbbbb" {
		t.Errorf("sub/b.txt = %q", got)
	}
}

// TestFolder_BlocksTraversalEndToEnd is the headline security test: a shared
// tree whose folders are named ".." must be refused, nothing may be written
// outside base, and no download may even be attempted.
func TestFolder_BlocksTraversalEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("download attempted for a malicious tree: %s", r.URL.Path)
	}))
	defer srv.Close()

	parent := t.TempDir()
	base := filepath.Join(parent, "MyBackup")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	d := newIn(t, testClient(t, srv), base)

	// The exact attack from the Python reference server: folders named ".."
	// chained down to a payload file.
	root := &pcloud.Metadata{
		Name: "shared", IsFolder: true, FolderID: 1,
		Contents: []pcloud.Metadata{
			{Name: "..", IsFolder: true, FolderID: 2, Contents: []pcloud.Metadata{
				{Name: "..", IsFolder: true, FolderID: 3, Contents: []pcloud.Metadata{
					{Name: ".bashrc", IsFolder: false, FileID: 99, Size: 4},
				}},
			}},
		},
	}
	_, err := d.Folder(context.Background(), "D", root)
	if err == nil {
		t.Fatal("expected traversal to be refused, got nil error")
	}
	if !errors.Is(err, safepath.ErrUnsafeName) {
		t.Errorf("error should be ErrUnsafeName-typed: %v", err)
	}
	// Nothing must have escaped into the parent directory.
	if _, statErr := os.Stat(filepath.Join(parent, ".bashrc")); !os.IsNotExist(statErr) {
		t.Error(".bashrc escaped base into the parent directory")
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 1 || entries[0].Name() != "MyBackup" {
		t.Errorf("parent dir was modified: %v", entries)
	}
}

// TestOSRoot_KernelBlocksEscape proves the SECOND, independent barrier in
// isolation. TestFolder_BlocksTraversalEndToEnd exercises the lexical guard
// (safepath rejects ".." before any I/O). Here we bypass that guard entirely and
// hand a "../" path straight to the os.Root the downloader writes through — the
// kernel itself must refuse it. This is the defense-in-depth that survives even
// if the lexical layer is ever weakened, and it closes the symlink-TOCTOU gap a
// purely lexical check cannot.
func TestOSRoot_KernelBlocksEscape(t *testing.T) {
	parent := t.TempDir()
	base := filepath.Join(parent, "scoped")
	if err := os.MkdirAll(base, 0o750); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Every one of these tries to climb out of `base`. os.Root must reject each,
	// and the escape target in the parent must never be created.
	escapes := []string{
		"../escaped.txt",
		"../../escaped.txt",
		"sub/../../escaped.txt",
	}
	for _, p := range escapes {
		if _, err := root.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			t.Errorf("os.Root let %q escape the base — kernel containment failed", p)
		}
	}
	// The parent dir must still hold only `scoped`; nothing leaked out.
	if _, statErr := os.Stat(filepath.Join(parent, "escaped.txt")); !os.IsNotExist(statErr) {
		t.Error("a file escaped the os.Root into the parent directory")
	}

	// Sanity: a legitimate in-bounds path still works through the same root.
	f, err := root.OpenFile("inside.txt", os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("os.Root rejected a legitimate in-bounds path: %v", err)
	}
	_ = f.Close()
}

func TestFile_Single(t *testing.T) {
	srv := benignServer(t)
	defer srv.Close()
	base := t.TempDir()
	d := newIn(t, testClient(t, srv), base)

	stats, err := d.File(context.Background(), &pcloud.Metadata{Name: "a.txt", FileID: 10, Size: 3})
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if stats.Files != 1 || stats.Bytes != 3 {
		t.Errorf("stats = %+v", stats)
	}
	if readFile(t, filepath.Join(base, "a.txt")) != "aaa" {
		t.Error("content mismatch")
	}
	if fi, err := os.Stat(filepath.Join(base, "a.txt")); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, err = %v; want a file only its owner can read", fi.Mode(), err)
	}
}

func TestFile_RejectsUnsafeName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("should not hit network for an unsafe name: %s", r.URL.Path)
	}))
	defer srv.Close()
	d := newIn(t, testClient(t, srv), t.TempDir())
	if _, err := d.File(context.Background(), &pcloud.Metadata{Name: "../evil", FileID: 1}); err == nil {
		t.Error("expected rejection of unsafe single-file name")
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}
