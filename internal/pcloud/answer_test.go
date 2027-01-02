package pcloud

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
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
