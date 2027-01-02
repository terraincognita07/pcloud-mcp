package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/terraincognita07/pcloud-mcp/internal/httpserver"
	"github.com/terraincognita07/pcloud-mcp/internal/mcpserver"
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
	srv := newMCPServer(pcloud.New("tok", pcloud.RegionUS), mcpserver.Options{Remote: true}, logger)
	ts := httptest.NewServer(httpserver.BearerAuth(token, newHTTPHandler(srv)))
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
