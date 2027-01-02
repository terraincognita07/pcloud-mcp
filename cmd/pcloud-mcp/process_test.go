package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These tests run the real program in its own process, main included: argument
// handling, environment, exit codes and signals exist only there. The test
// binary plays the program when runAsProgram is set.
const runAsProgram = "PCLOUD_MCP_TEST_RUN_AS_PROGRAM"

const processToken = "0123456789abcdef0123456789abcdef"

func TestMain(m *testing.M) {
	if os.Getenv(runAsProgram) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

// program prepares the program with made-up credentials and no inherited
// settings. env entries are added last and win.
func program(t *testing.T, args []string, env ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	// Where os.UserConfigDir looks: Linux, then macOS, then Windows.
	for _, dir := range []string{".config", filepath.Join("Library", "Application Support"), "AppData"} {
		dir = filepath.Join(home, dir, "pcloud-mcp")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(`{"access_token":"made-up","locationid":2}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append([]string{
		runAsProgram + "=1", "HOME=" + home, "USERPROFILE=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "AppData=" + filepath.Join(home, "AppData"),
		"SystemRoot=" + os.Getenv("SystemRoot"),
	}, env...)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	return cmd, stderr
}

func TestProcess_ExitCodes(t *testing.T) {
	noCreds := []string{"HOME=/nonexistent", "USERPROFILE=/nonexistent", "XDG_CONFIG_HOME=/nonexistent", "AppData=/nonexistent"}
	for _, tc := range []struct {
		name string
		args []string
		env  []string
		code int
		say  string
	}{
		{"version", []string{"version"}, nil, 0, version},
		{"help", []string{"--help"}, nil, 0, "Usage:"},
		{"serve help", []string{"serve", "-h"}, nil, 0, "-local-dir"},
		{"unknown command", []string{"srve"}, nil, 2, "Usage:"},
		{"no arguments mean serve", nil, noCreds, 1, "pcloud-mcp auth"},
		{"no credentials", []string{"serve"}, noCreds, 1, "pcloud-mcp auth"},
		{"auth without app id", []string{"auth"}, nil, 1, "PCLOUD_CLIENT_ID"},
		{"http without token", []string{"serve", "--http", "127.0.0.1:0"}, nil, 1, "PCLOUD_MCP_TOKEN"},
		{"http with short token", []string{"serve", "--http", "127.0.0.1:0"}, []string{"PCLOUD_MCP_TOKEN=short"}, 1, "too short"},
		{"bad limit", []string{"serve"}, []string{envFolderID + "=Work"}, 1, envFolderID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd, stderr := program(t, tc.args, tc.env...)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			hung := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
			defer hung.Stop()
			_ = cmd.Wait()
			if got := cmd.ProcessState.ExitCode(); got != tc.code || !strings.Contains(stderr.String(), tc.say) {
				t.Errorf("exit code %d, stderr:\n%s\nwant code %d and %q", got, stderr, tc.code, tc.say)
			}
		})
	}
}

func TestProcess_Stdio(t *testing.T) {
	cmd, stderr := program(t, []string{"serve"})
	names := toolNames(t, &mcp.CommandTransport{Command: cmd})
	if len(names) != 21 || !slices.Contains(names, "pcloud_download_file") {
		t.Errorf("local tools = %v; want all 21\n%s", names, stderr)
	}
}

// TestProcess_StdioStopsOnSignal: a stop from outside is a normal end here too.
func TestProcess_StdioStopsOnSignal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGTERM")
	}
	cmd, stderr := program(t, []string{"serve"})
	stdin, err := cmd.StdinPipe() // stays open: the client is still there
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	hung := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
	defer hung.Stop()
	// The first answer shows that the signal handler is in place.
	io.WriteString(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`+"\n")
	if _, err := stdout.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("after SIGTERM: %v\n%s", err, stderr)
	}
}

// TestProcess_HTTP covers what only the running remote server can show: it lets
// in nobody without the token, offers no tool that touches its own disk, and
// ends cleanly on the signal that Docker and systemd send.
func TestProcess_HTTP(t *testing.T) {
	addr := freeAddr(t)
	cmd, stderr := program(t, []string{"serve", "--http", addr}, "PCLOUD_MCP_TOKEN="+processToken)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	waitForPort(t, addr)
	resp, err := http.Post("http://"+addr, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a token: HTTP %d; want 401", resp.StatusCode)
	}

	names := toolNames(t, &mcp.StreamableClientTransport{
		Endpoint:   "http://" + addr,
		HTTPClient: &http.Client{Transport: withToken(processToken)},
	})
	if len(names) != 18 {
		t.Errorf("remote tools = %v; want 18", names)
	}
	for _, local := range []string{"pcloud_download_file", "pcloud_download_folder", "pcloud_upload_file"} {
		if slices.Contains(names, local) {
			t.Errorf("remote server offers %s", local)
		}
	}

	if runtime.GOOS == "windows" {
		return // no SIGTERM
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("after SIGTERM: %v\n%s", err, stderr)
		}
	case <-time.After(20 * time.Second):
		t.Error("still running long after SIGTERM")
	}
	// Log lines are for reading and sharing; neither secret may be in them.
	for _, secret := range []string{processToken, "made-up"} {
		if strings.Contains(stderr.String(), secret) {
			t.Errorf("the log contains a token:\n%s", stderr)
		}
	}
}

func toolNames(t *testing.T, tr mcp.Transport) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

type withToken string

func (tok withToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(tok))
	return http.DefaultTransport.RoundTrip(r)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func waitForPort(t *testing.T, addr string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if c, err := net.Dial("tcp", addr); err == nil {
			_ = c.Close()
			return
		}
	}
	t.Fatalf("nothing listens on %s", addr)
}
