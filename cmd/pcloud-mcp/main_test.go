package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terraincognita07/pcloud-mcp/internal/httpserver"
	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
)

// TestHTTPHandler_ReverseProxyHost reproduces a TLS proxy on the same machine:
// the connection arrives on loopback while Host carries the public name. The
// SDK's default localhost protection rejected this with 403, which broke the
// documented deployment for a binary run outside Docker. The second case pins
// why disabling it is safe: without the bearer token the request goes nowhere.
func TestHTTPHandler_ReverseProxyHost(t *testing.T) {
	const token = "0123456789abcdef0123"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := newMCPServer(pcloud.New("tok", pcloud.RegionUS), true, limits{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(httpserver.BearerAuth(token, newHTTPHandler(srv, sessionTimeout), logger))
	defer ts.Close()

	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
		`"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
	for _, tc := range []struct {
		name, auth string
		want       int
	}{
		{"with token", "Bearer " + token, http.StatusOK},
		{"without token", "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(initialize))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "pcloud-mcp.example.com"
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				body, _ := io.ReadAll(resp.Body)
				t.Errorf("status = %d; want %d (%s)", resp.StatusCode, tc.want, body)
			}
		})
	}
}

// TestServerInstructions_DeleteWordingIsAccurate locks the server-level
// instruction against regressing to the old, inaccurate "permanent / cannot be
// undone" claim. Deletions move to pCloud Trash and are recoverable, so the
// guidance must say so — otherwise a host over-warns the user before a routine,
// reversible delete. See serverInstructions in main.go.
func TestServerInstructions_DeleteWordingIsAccurate(t *testing.T) {
	got := strings.ToLower(serverInstructions)

	if !strings.Contains(got, "trash") {
		t.Errorf("server instructions must tell hosts that deletes go to Trash; got: %q", serverInstructions)
	}
	for _, banned := range []string{"cannot be undone", "permanent and", "permanently delete"} {
		if strings.Contains(got, banned) {
			t.Errorf("server instructions overstate delete irreversibility (found %q); deletes are recoverable from Trash", banned)
		}
	}
}

// TestHTTPHandler_DropsIdleSessions: an abandoned session ends, a used one lives
// on past the limit.
func TestHTTPHandler_DropsIdleSessions(t *testing.T) {
	const idle = 400 * time.Millisecond
	srv, err := newMCPServer(pcloud.New("tok", pcloud.RegionUS), true, limits{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(newHTTPHandler(srv, idle))
	defer ts.Close()

	post := func(session, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	session := post("", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`).Header.Get("Mcp-Session-Id")
	if session == "" {
		t.Fatal("no session id")
	}
	post(session, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	const list = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	for range 6 {
		time.Sleep(idle / 4)
		if got := post(session, list).StatusCode; got != http.StatusOK {
			t.Fatalf("session in use: HTTP %d; want 200", got)
		}
	}
	time.Sleep(3 * idle)
	if got := post(session, list).StatusCode; got != http.StatusNotFound {
		t.Errorf("abandoned session: HTTP %d; want 404", got)
	}
}

// TestServerLogsFailedCalls: the log is connected, not only implemented.
func TestServerLogsFailedCalls(t *testing.T) {
	var out strings.Builder
	srv, err := newMCPServer(pcloud.New("tok", pcloud.RegionUS), true, limits{}, slog.New(slog.NewTextHandler(&out, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The name is refused before anything is sent to pCloud.
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "pcloud_save_text", Arguments: map[string]any{"folder_id": 1, "name": "../x", "content": "x"}})
	if err != nil || !res.IsError {
		t.Fatalf("res = %+v, err = %v; want a tool error", res, err)
	}
	cs.Close()
	_ = ss.Wait()
	if !strings.Contains(out.String(), "tool call failed") {
		t.Errorf("nothing in the log:\n%s", out.String())
	}
}

// TestSessionTimeoutIsSane: a conversation left open overnight must survive.
func TestSessionTimeoutIsSane(t *testing.T) {
	if sessionTimeout < 12*time.Hour || sessionTimeout > 7*24*time.Hour {
		t.Errorf("sessions end after %v", sessionTimeout)
	}
}

// TestStopDuringDownload: when the server is stopped or the client hangs up in
// the middle of a download, nothing may stay on disk, neither under the final
// name nor as a temporary file.
func TestStopDuringDownload(t *testing.T) {
	for _, how := range []string{"signal", "client hangs up"} {
		t.Run(how, func(t *testing.T) {
			started := make(chan struct{})
			fake := roundTripper(func(r *http.Request) (*http.Response, error) {
				body := io.ReadCloser(http.NoBody)
				switch r.URL.Path {
				case "/checksumfile":
					body = io.NopCloser(strings.NewReader(`{"result":0,"metadata":{"name":"f","fileid":1,"size":1000}}`))
				case "/getfilelink":
					body = io.NopCloser(strings.NewReader(`{"result":0,"hosts":["cdn"],"path":"/f"}`))
				case "/f":
					body = &endlessBody{ctx: r.Context(), started: started}
				}
				return &http.Response{StatusCode: http.StatusOK, Body: body, Request: r}, nil
			})
			dir := t.TempDir()
			client := pcloud.New("tok", pcloud.RegionUS, pcloud.WithHTTPClient(&http.Client{Transport: fake}))
			srv, err := newMCPServer(client, false, limits{localDir: dir}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			fromClient, toServer := io.Pipe()
			fromServer, toClient := io.Pipe()
			st := &mcp.IOTransport{Reader: fromClient, Writer: toClient}
			ct := &mcp.IOTransport{Reader: fromServer, Writer: toServer}
			ended := make(chan error, 1)
			go func() { ended <- runUntilDone(ctx, srv, st) }()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(context.Background(), ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				_, _ = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "pcloud_download_file", Arguments: map[string]any{"file_id": 1, "name": "f", "destination": "."}})
			}()
			<-started
			if how == "signal" {
				stop()
			} else {
				toServer.Close()
				fromServer.Close()
			}
			select {
			case err := <-ended:
				if err != nil {
					t.Errorf("err = %v; want a normal end", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the server is still running")
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("left on disk: %v", entries)
			}
		})
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// endlessBody gives a few bytes and then waits for the end of the request. Like
// net/http it reports the cause of that end.
type endlessBody struct {
	ctx     context.Context
	started chan struct{}
	sent    bool
}

func (b *endlessBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, "partial"), nil
	}
	close(b.started)
	<-b.ctx.Done()
	return 0, context.Cause(b.ctx)
}

func (b *endlessBody) Close() error { return nil }
