package pcloud

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// apiMethods calls every client method that talks to the API once. changes tells
// whether the call alters the account.
var apiMethods = map[string]struct {
	changes bool
	call    func(context.Context, *Client) error
}{
	"ListFolder":            {false, func(ctx context.Context, c *Client) error { _, err := c.ListFolder(ctx, 1, false); return err }},
	"StatFolder":            {false, func(ctx context.Context, c *Client) error { _, err := c.StatFolder(ctx, 1); return err }},
	"ChecksumFile":          {false, func(ctx context.Context, c *Client) error { _, err := c.ChecksumFile(ctx, 1); return err }},
	"GetUserInfo":           {false, func(ctx context.Context, c *Client) error { _, err := c.GetUserInfo(ctx); return err }},
	"GetFileLink":           {false, func(ctx context.Context, c *Client) error { _, err := c.GetFileLink(ctx, 1, true); return err }},
	"GetThumbLink":          {false, func(ctx context.Context, c *Client) error { _, err := c.GetThumbLink(ctx, 1, "32x32"); return err }},
	"GetStreamLink":         {false, func(ctx context.Context, c *Client) error { _, err := c.GetStreamLink(ctx, 1, true); return err }},
	"CreateFolder":          {true, func(ctx context.Context, c *Client) error { _, err := c.CreateFolder(ctx, 1, "n"); return err }},
	"DeleteFile":            {true, func(ctx context.Context, c *Client) error { return c.DeleteFile(ctx, 1) }},
	"DeleteFolderRecursive": {true, func(ctx context.Context, c *Client) error { return c.DeleteFolderRecursive(ctx, 1) }},
	"RenameFile": {true, func(ctx context.Context, c *Client) error {
		_, err := c.RenameFile(ctx, 1, int64Ptr(2), "n")
		return err
	}},
	"RenameFolder": {true, func(ctx context.Context, c *Client) error {
		_, err := c.RenameFolder(ctx, 1, int64Ptr(2), "n")
		return err
	}},
	"CopyFile":   {true, func(ctx context.Context, c *Client) error { _, err := c.CopyFile(ctx, 1, 2, "n"); return err }},
	"CopyFolder": {true, func(ctx context.Context, c *Client) error { _, err := c.CopyFolder(ctx, 1, 2, "n"); return err }},
	"GetFilePubLink": {true, func(ctx context.Context, c *Client) error {
		_, err := c.GetFilePubLink(ctx, 1, LinkOptions{})
		return err
	}},
	"GetFolderPubLink": {true, func(ctx context.Context, c *Client) error {
		_, err := c.GetFolderPubLink(ctx, 1, LinkOptions{})
		return err
	}},
	"DeletePubLink": {true, func(ctx context.Context, c *Client) error { return c.DeletePubLink(ctx, 1) }},
	"UploadFromURL": {true, func(ctx context.Context, c *Client) error {
		_, err := c.UploadFromURL(ctx, "https://e.com/x", 1)
		return err
	}},
	"UploadFile": {true, func(ctx context.Context, c *Client) error {
		_, err := c.UploadFile(ctx, 1, "n", strings.NewReader("x"), 1)
		return err
	}},
}

// TestEveryAPIMethodIsCovered makes a new client method join the table above.
// Download is the exception: it reads bytes from a CDN host, not an API answer.
func TestEveryAPIMethodIsCovered(t *testing.T) {
	api := reflect.TypeOf((*API)(nil)).Elem()
	for i := range api.NumMethod() {
		if name := api.Method(i).Name; name != "Download" {
			if _, ok := apiMethods[name]; !ok {
				t.Errorf("%s is missing from apiMethods", name)
			}
		}
	}
}

// TestUnusableAnswerIsNeverSuccess: HTTP 200 alone proves nothing. Without a
// result code no call may report success, and a change must say that its outcome
// is unknown, because pCloud may have carried it out.
func TestUnusableAnswerIsNeverSuccess(t *testing.T) {
	answers := map[string]http.HandlerFunc{
		"empty object": func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{}`) },
		"null result":  func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"result":null}`) },
		"not JSON":     func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `<html>`) },
		"HTTP 502":     func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"cut off": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, `{"result":0}`)
		},
		"no answer": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	}
	for answer, h := range answers {
		for name, m := range apiMethods {
			t.Run(answer+"/"+name, func(t *testing.T) {
				c := newTestClient(t, freeDestination(name, h))
				checkUnusable(t, m.call(context.Background(), c), m.changes)
			})
		}
	}
}

// TestSuccessWithoutDataIsAnError: result 0 without the promised data must not
// turn into an entry with id 0 (the account root) or an empty link.
func TestSuccessWithoutDataIsAnError(t *testing.T) {
	noData := map[string]bool{"DeleteFile": true, "DeleteFolderRecursive": true, "DeletePubLink": true, "GetUserInfo": true}
	for name, m := range apiMethods {
		t.Run(name, func(t *testing.T) {
			c := newTestClient(t, freeDestination(name, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, `{"result":0}`)
			}))
			err := m.call(context.Background(), c)
			if noData[name] {
				if err != nil {
					t.Errorf("result 0 is enough here; got %v", err)
				}
				return
			}
			checkUnusable(t, err, m.changes)
		})
	}
}

// TestIncompleteLinkIsAnError: half an address is as useless as none.
func TestIncompleteLinkIsAnError(t *testing.T) {
	for _, answer := range []string{
		`{"result":0,"hosts":["c1.pcloud.com"]}`,
		`{"result":0,"path":"/x"}`,
	} {
		c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, answer) })
		for _, name := range []string{"GetFileLink", "GetThumbLink", "GetStreamLink"} {
			if err := apiMethods[name].call(context.Background(), c); !errors.Is(err, errNoLink) {
				t.Errorf("%s with %s: err = %v; want errNoLink", name, answer, err)
			}
		}
	}
}

// freeDestination lets the name check that precedes a move pass, so that h
// answers the move itself.
func freeDestination(method string, h http.HandlerFunc) http.HandlerFunc {
	if strings.HasPrefix(method, "Rename") {
		return nameFree(h)
	}
	return h
}

func checkUnusable(t *testing.T, err error, changes bool) {
	t.Helper()
	if err == nil {
		t.Fatal("reported success")
	}
	if got := errors.Is(err, ErrOutcomeUnknown); got != changes {
		t.Errorf("outcome unknown = %v, want %v: %v", got, changes, err)
	}
}

// TestDefiniteFailureIsNotUnknown: a refusal by pCloud, or a request that never
// left, is a plain failure. Sending the user to check would be noise.
func TestDefiniteFailureIsNotUnknown(t *testing.T) {
	refused := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"result":2009,"error":"File not found."}`)
	})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + l.Addr().String()
	l.Close()
	for name, c := range map[string]*Client{"refused": refused, "unreachable": New("t", RegionUS, withBaseURL(dead))} {
		if err := c.DeleteFile(context.Background(), 1); err == nil || errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("%s: err = %v; want a plain failure", name, err)
		}
	}
}

// TestRedirectDoesNotCarryTheToken: a 307 asks the client to repeat the request,
// body included, at another address.
func TestRedirectDoesNotCarryTheToken(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("request to another host: %s", r.URL)
		io.WriteString(w, `{"result":0,"access_token":"x"}`)
	}))
	defer other.Close()
	away := http.RedirectHandler(other.URL, http.StatusTemporaryRedirect)
	for name, m := range apiMethods {
		if err := m.call(context.Background(), newTestClient(t, away.ServeHTTP)); err == nil {
			t.Errorf("%s: a redirect counts as success", name)
		}
	}
	api := httptest.NewTLSServer(away)
	defer api.Close()
	if _, err := ExchangeOAuthCode(context.Background(), api.Client(), strings.TrimPrefix(api.URL, "https://"), "id", "secret", "code"); err == nil {
		t.Error("ExchangeOAuthCode: a redirect counts as success")
	}
}

// TestStallLimitsAreSane: see the constants for why changes get longer.
func TestStallLimitsAreSane(t *testing.T) {
	c := New("t", RegionUS)
	if c.readStall < 20*time.Second || c.readStall > 5*time.Minute {
		t.Errorf("reads give up after %v", c.readStall)
	}
	if c.changeStall < 5*time.Minute || c.changeStall > time.Hour {
		t.Errorf("changes give up after %v", c.changeStall)
	}
}

// TestHTTPErrorIsNotContent: an error page must not be saved as the file.
func TestHTTPErrorIsNotContent(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusGone)
		io.WriteString(w, "This link was generated for another IP address")
	})
	var got strings.Builder
	if _, err := c.Download(context.Background(), c.scheme+"://"+c.host+"/f", &got); err == nil || got.Len() != 0 {
		t.Errorf("err = %v, content = %q; want an error and nothing written", err, got.String())
	}
}

// TestUploadAnnouncesItsSize: without a length pCloud could not tell a complete
// upload from one that was cut off.
func TestUploadAnnouncesItsSize(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if n, _ := io.Copy(io.Discard, r.Body); r.ContentLength != n {
			t.Errorf("Content-Length = %d for %d bytes", r.ContentLength, n)
		}
		io.WriteString(w, `{"result":0,"metadata":[{"name":"n","fileid":1,"size":5}]}`)
	})
	if _, err := c.UploadFile(context.Background(), 1, "n", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
}
