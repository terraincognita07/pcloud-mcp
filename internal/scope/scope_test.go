package scope

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
)

// The fake account. 100 is the confined folder.
//
//	0 ─ 100 ─ 110 ─ 111      files: 1 in 100, 2 in 111
//	  ─ 200 ─ 210            files: 3 in 200, 4 in the account root
//	300 ⇄ 301                a cycle, which pCloud should never return
const root = 100

var folderParent = map[int64]int64{100: 0, 110: 100, 111: 110, 200: 0, 210: 200, 300: 301, 301: 300}
var fileParent = map[int64]int64{1: 100, 2: 111, 3: 200, 4: 0}

// fake records the calls that would change or reveal something. The lookups
// used for access checks (StatFolder, ChecksumFile) are counted separately.
type fake struct {
	calls   []string
	ids     []int64
	lookups int
	lie     bool // describe a different item than asked for
	fail    error
}

func (f *fake) hit(name string, ids ...int64) {
	f.calls = append(f.calls, name)
	f.ids = append(f.ids, ids...)
}

func (f *fake) StatFolder(_ context.Context, id int64) (*pcloud.Metadata, error) {
	f.lookups++
	if f.fail != nil {
		return nil, f.fail
	}
	parent, ok := folderParent[id]
	if !ok {
		return nil, errors.New("no such folder")
	}
	if f.lie {
		id, parent = id+1, root
	}
	return &pcloud.Metadata{IsFolder: true, FolderID: id, ParentFolderID: parent}, nil
}

func (f *fake) ChecksumFile(_ context.Context, id int64) (*pcloud.FileChecksums, error) {
	f.lookups++
	if f.fail != nil {
		return nil, f.fail
	}
	parent, ok := fileParent[id]
	if !ok {
		return nil, errors.New("no such file")
	}
	if f.lie {
		id, parent = id+1, root
	}
	return &pcloud.FileChecksums{Metadata: pcloud.Metadata{FileID: id, ParentFolderID: parent}}, nil
}

func (f *fake) ListFolder(_ context.Context, id int64, _ bool) (*pcloud.Metadata, error) {
	f.hit("ListFolder", id)
	return &pcloud.Metadata{}, nil
}
func (f *fake) CreateFolder(_ context.Context, id int64, _ string) (*pcloud.Metadata, error) {
	f.hit("CreateFolder", id)
	return &pcloud.Metadata{}, nil
}
func (f *fake) RenameFolder(_ context.Context, id int64, to *int64, _ string) (*pcloud.Metadata, error) {
	f.hit("RenameFolder", id)
	if to != nil {
		f.ids = append(f.ids, *to)
	}
	return &pcloud.Metadata{}, nil
}
func (f *fake) CopyFolder(_ context.Context, id, to int64, _ string) (*pcloud.Metadata, error) {
	f.hit("CopyFolder", id, to)
	return &pcloud.Metadata{}, nil
}
func (f *fake) DeleteFolderRecursive(_ context.Context, id int64) error {
	f.hit("DeleteFolderRecursive", id)
	return nil
}
func (f *fake) GetFolderPubLink(_ context.Context, id int64, _ pcloud.LinkOptions) (*pcloud.PubLinkResult, error) {
	f.hit("GetFolderPubLink", id)
	return &pcloud.PubLinkResult{}, nil
}
func (f *fake) RenameFile(_ context.Context, id int64, to *int64, _ string) (*pcloud.Metadata, error) {
	f.hit("RenameFile", id)
	if to != nil {
		f.ids = append(f.ids, *to)
	}
	return &pcloud.Metadata{}, nil
}
func (f *fake) CopyFile(_ context.Context, id, to int64, _ string) (*pcloud.Metadata, error) {
	f.hit("CopyFile", id, to)
	return &pcloud.Metadata{}, nil
}
func (f *fake) DeleteFile(_ context.Context, id int64) error { f.hit("DeleteFile", id); return nil }
func (f *fake) GetFilePubLink(_ context.Context, id int64, _ pcloud.LinkOptions) (*pcloud.PubLinkResult, error) {
	f.hit("GetFilePubLink", id)
	return &pcloud.PubLinkResult{}, nil
}
func (f *fake) GetFileLink(_ context.Context, id int64, _ bool) (string, error) {
	f.hit("GetFileLink", id)
	return "", nil
}
func (f *fake) GetThumbLink(_ context.Context, id int64, _ string) (string, error) {
	f.hit("GetThumbLink", id)
	return "", nil
}
func (f *fake) GetStreamLink(_ context.Context, id int64, _ bool) (string, error) {
	f.hit("GetStreamLink", id)
	return "", nil
}
func (f *fake) UploadFile(_ context.Context, id int64, _ string, _ io.Reader, _ int64) (*pcloud.Metadata, error) {
	f.hit("UploadFile", id)
	return &pcloud.Metadata{}, nil
}
func (f *fake) UploadFromURL(_ context.Context, _ string, id int64) ([]pcloud.Metadata, error) {
	f.hit("UploadFromURL", id)
	return nil, nil
}
func (f *fake) Download(context.Context, string, io.Writer) (int64, error) {
	f.hit("Download")
	return 0, nil
}
func (f *fake) GetUserInfo(context.Context) (*pcloud.UserInfo, error) {
	f.hit("GetUserInfo")
	return &pcloud.UserInfo{}, nil
}
func (f *fake) DeletePubLink(context.Context, int64) error { f.hit("DeletePubLink"); return nil }

func newClient(t *testing.T) (*Client, *fake) {
	t.Helper()
	f := &fake{}
	c, err := New(f, root)
	if err != nil {
		t.Fatal(err)
	}
	return c, f
}

func ptr(v int64) *int64 { return &v }

// op calls one API method with a source id and, where it takes one, a target.
type op struct {
	method string
	run    func(c *Client, src, dst int64) error
}

var ctx = context.Background()

var folderOps = []op{
	{"ListFolder", func(c *Client, s, _ int64) error { _, err := c.ListFolder(ctx, s, false); return err }},
	{"CreateFolder", func(c *Client, s, _ int64) error { _, err := c.CreateFolder(ctx, s, "n"); return err }},
	{"RenameFolder", func(c *Client, s, d int64) error { _, err := c.RenameFolder(ctx, s, ptr(d), ""); return err }},
	{"CopyFolder", func(c *Client, s, d int64) error { _, err := c.CopyFolder(ctx, s, d, ""); return err }},
	{"DeleteFolderRecursive", func(c *Client, s, _ int64) error { return c.DeleteFolderRecursive(ctx, s) }},
	{"GetFolderPubLink", func(c *Client, s, _ int64) error {
		_, err := c.GetFolderPubLink(ctx, s, pcloud.LinkOptions{})
		return err
	}},
	{"UploadFile", func(c *Client, s, _ int64) error {
		_, err := c.UploadFile(ctx, s, "n", strings.NewReader(""), 0)
		return err
	}},
	{"UploadFromURL", func(c *Client, s, _ int64) error { _, err := c.UploadFromURL(ctx, "https://x", s); return err }},
}

var fileOps = []op{
	{"RenameFile", func(c *Client, s, d int64) error { _, err := c.RenameFile(ctx, s, ptr(d), ""); return err }},
	{"CopyFile", func(c *Client, s, d int64) error { _, err := c.CopyFile(ctx, s, d, ""); return err }},
	{"DeleteFile", func(c *Client, s, _ int64) error { return c.DeleteFile(ctx, s) }},
	{"GetFilePubLink", func(c *Client, s, _ int64) error {
		_, err := c.GetFilePubLink(ctx, s, pcloud.LinkOptions{})
		return err
	}},
	{"GetFileLink", func(c *Client, s, _ int64) error { _, err := c.GetFileLink(ctx, s, false); return err }},
	{"GetThumbLink", func(c *Client, s, _ int64) error { _, err := c.GetThumbLink(ctx, s, ""); return err }},
	{"GetStreamLink", func(c *Client, s, _ int64) error { _, err := c.GetStreamLink(ctx, s, false); return err }},
}

var twoEnded = map[string]bool{"RenameFolder": true, "CopyFolder": true, "RenameFile": true, "CopyFile": true}

// TestEveryMethodIsCovered fails when pcloud.API gains a method that the tables
// above do not exercise.
func TestEveryMethodIsCovered(t *testing.T) {
	covered := map[string]bool{
		// Tested on their own below.
		"StatFolder": true, "ChecksumFile": true, "DeletePubLink": true,
		// Nothing to confine.
		"Download": true, "GetUserInfo": true,
	}
	for _, o := range append(append([]op{}, folderOps...), fileOps...) {
		covered[o.method] = true
	}
	api := reflect.TypeFor[pcloud.API]()
	for i := range api.NumMethod() {
		if name := api.Method(i).Name; !covered[name] {
			t.Errorf("no access test for %s", name)
		}
	}
}

func TestInsideIsAllowed(t *testing.T) {
	check := func(o op, src int64) {
		c, f := newClient(t)
		if err := o.run(c, src, 110); err != nil {
			t.Errorf("%s(%d): %v", o.method, src, err)
		}
		if len(f.calls) != 1 || f.calls[0] != o.method {
			t.Errorf("%s(%d): reached the API as %v", o.method, src, f.calls)
		}
	}
	for _, o := range folderOps {
		check(o, 111)
	}
	for _, o := range fileOps {
		check(o, 1)
		check(o, 2)
	}
}

func TestOutsideIsRefused(t *testing.T) {
	refused := func(o op, src, dst int64) {
		c, f := newClient(t)
		if err := o.run(c, src, dst); err == nil {
			t.Errorf("%s(%d → %d) was allowed", o.method, src, dst)
		}
		if len(f.calls) != 0 {
			t.Errorf("%s(%d → %d) reached the API: %v", o.method, src, dst, f.calls)
		}
	}
	for _, o := range folderOps {
		// A sibling, its child, a cycle, a missing and a negative id.
		for _, src := range []int64{200, 210, 300, 999, -1} {
			refused(o, src, 110)
		}
		if twoEnded[o.method] {
			refused(o, 110, 200)
		}
	}
	for _, o := range fileOps {
		// In a sibling, in the account root, missing, zero.
		for _, src := range []int64{3, 4, 999, 0} {
			refused(o, src, 110)
		}
		if twoEnded[o.method] {
			refused(o, 1, 200)
		}
	}
}

// TestZeroMeansScopeFolder: a model starts at folder id 0 and must land in the
// confined folder, never in the account root.
func TestZeroMeansScopeFolder(t *testing.T) {
	for _, o := range folderOps {
		if o.method == "RenameFolder" || o.method == "DeleteFolderRecursive" {
			continue // refused, see TestScopeFolderIsProtected
		}
		c, f := newClient(t)
		if err := o.run(c, 0, 0); err != nil {
			t.Errorf("%s(0): %v", o.method, err)
		}
		for _, id := range f.ids {
			if id != root {
				t.Errorf("%s(0) sent folder id %d; want %d", o.method, id, root)
			}
		}
	}
	// As a move or copy target.
	for _, o := range fileOps {
		if !twoEnded[o.method] {
			continue
		}
		c, f := newClient(t)
		if err := o.run(c, 2, 0); err != nil {
			t.Errorf("%s(2 → 0): %v", o.method, err)
		}
		if f.ids[1] != root {
			t.Errorf("%s(2 → 0) sent target %d; want %d", o.method, f.ids[1], root)
		}
	}
}

func TestScopeFolderIsProtected(t *testing.T) {
	c, f := newClient(t)
	for _, id := range []int64{0, root} {
		if err := c.DeleteFolderRecursive(ctx, id); !errors.Is(err, ErrScopeFolder) {
			t.Errorf("delete %d: %v", id, err)
		}
		if _, err := c.RenameFolder(ctx, id, nil, "x"); !errors.Is(err, ErrScopeFolder) {
			t.Errorf("rename %d: %v", id, err)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("reached the API: %v", f.calls)
	}
}

func TestRenameInPlaceKeepsNilTarget(t *testing.T) {
	c, f := newClient(t)
	if _, err := c.RenameFile(ctx, 1, nil, "x"); err != nil {
		t.Fatal(err)
	}
	if len(f.ids) != 1 {
		t.Errorf("a rename without a target must not gain one: ids %v", f.ids)
	}
}

func TestStatAndChecksum(t *testing.T) {
	c, _ := newClient(t)
	if md, err := c.StatFolder(ctx, 0); err != nil || md.FolderID != root {
		t.Errorf("StatFolder(0) = %+v, %v", md, err)
	}
	if _, err := c.StatFolder(ctx, 200); !errors.Is(err, ErrOutside) {
		t.Errorf("StatFolder(200): %v", err)
	}
	if _, err := c.ChecksumFile(ctx, 2); err != nil {
		t.Errorf("ChecksumFile(2): %v", err)
	}
	if sums, err := c.ChecksumFile(ctx, 3); !errors.Is(err, ErrOutside) || sums != nil {
		t.Errorf("ChecksumFile(3) = %v, %v", sums, err)
	}
}

func TestUnverifiableIsRefused(t *testing.T) {
	boom := errors.New("network down")
	for name, f := range map[string]*fake{"lookup error": {fail: boom}, "answer about another item": {lie: true}} {
		c, err := New(f, root)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.DeleteFile(ctx, 1); err == nil {
			t.Errorf("%s: file delete allowed", name)
		}
		if err := c.DeleteFolderRecursive(ctx, 110); err == nil {
			t.Errorf("%s: folder delete allowed", name)
		}
		if len(f.calls) != 0 {
			t.Errorf("%s: reached the API: %v", name, f.calls)
		}
	}
	c, f := newClient(t)
	if err := c.DeletePubLink(ctx, 5); !errors.Is(err, ErrLinkUnverifiable) || len(f.calls) != 0 {
		t.Errorf("DeletePubLink: %v, calls %v", err, f.calls)
	}
}

func TestVerdictCacheExpires(t *testing.T) {
	c, f := newClient(t)
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }

	list := func() {
		if _, err := c.ListFolder(ctx, 111, false); err != nil {
			t.Fatal(err)
		}
	}
	list()
	first := f.lookups
	list()
	if f.lookups != first {
		t.Errorf("second check within the TTL made %d lookups", f.lookups-first)
	}
	now = now.Add(verdictTTL)
	list()
	if f.lookups == first {
		t.Error("the verdict was still trusted after the TTL")
	}
}

func TestNewRejectsAccountRoot(t *testing.T) {
	for _, id := range []int64{0, -1} {
		if _, err := New(&fake{}, id); err == nil {
			t.Errorf("New(%d) must fail", id)
		}
	}
}

type redirect struct{ host string }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req.URL.Scheme, req.URL.Host = "http", r.host
	return http.DefaultTransport.RoundTrip(req)
}

// TestWithRealClient runs the check over the real client and JSON decoding, so a
// renamed or dropped parent field is noticed here and not only in production.
func TestWithRealClient(t *testing.T) {
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch path.Base(r.URL.Path) {
		case "checksumfile":
			parent := map[string]string{"2": "111", "3": "200"}[r.PostForm.Get("fileid")]
			fmt.Fprintf(w, `{"result":0,"metadata":{"fileid":%s,"parentfolderid":%s}}`, r.PostForm.Get("fileid"), parent)
		case "listfolder":
			parent := map[string]string{"111": "100", "200": "0"}[r.PostForm.Get("folderid")]
			fmt.Fprintf(w, `{"result":0,"metadata":{"isfolder":true,"folderid":%s,"parentfolderid":%s}}`, r.PostForm.Get("folderid"), parent)
		case "deletefile":
			deleted = append(deleted, r.PostForm.Get("fileid"))
			_, _ = io.WriteString(w, `{"result":0}`)
		}
	}))
	defer srv.Close()
	hc := &http.Client{Transport: redirect{strings.TrimPrefix(srv.URL, "http://")}}
	c, err := New(pcloud.New("tok", pcloud.RegionUS, pcloud.WithHTTPClient(hc)), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFile(ctx, 2); err != nil {
		t.Errorf("inside: %v", err)
	}
	if err := c.DeleteFile(ctx, 3); !errors.Is(err, ErrOutside) {
		t.Errorf("outside: %v", err)
	}
	if !slices.Equal(deleted, []string{"2"}) {
		t.Errorf("deleted = %v; want only 2", deleted)
	}
}

// TestLimitsAreSane: a verdict kept for long would outlive a folder being moved
// out, and a low depth would lock the user out of their own subfolders.
func TestLimitsAreSane(t *testing.T) {
	if verdictTTL > time.Minute {
		t.Errorf("a folder stays trusted for %v", verdictTTL)
	}
	if maxDepth < 64 {
		t.Errorf("folders deeper than %d cannot be reached", maxDepth)
	}
}
