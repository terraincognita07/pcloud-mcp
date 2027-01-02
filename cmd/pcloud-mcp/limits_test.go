package main

import (
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
	"github.com/terraincognita07/pcloud-mcp/internal/scope"
)

func TestParseServeArgs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		env     map[string]string
		addr    string
		want    limits
		wantErr bool
	}{
		{name: "defaults"},
		{name: "http only", args: []string{"--http", ":8080"}, addr: ":8080"},
		{name: "flags", args: []string{"--read-only", "--folder-id", "42"}, want: limits{readOnly: true, folderID: 42}},
		{name: "env", env: map[string]string{envReadOnly: "true", envFolderID: " 42 "}, want: limits{readOnly: true, folderID: 42}},
		// docker compose passes an unset variable through as an empty string.
		{name: "empty env is unset", env: map[string]string{envReadOnly: "", envFolderID: ""}},
		{name: "flag wins over env", args: []string{"--read-only=false", "--folder-id=7"},
			env: map[string]string{envReadOnly: "true", envFolderID: "42"}, want: limits{folderID: 7}},

		{name: "local dir flag", args: []string{"--local-dir", "/a b"}, env: map[string]string{envLocalDir: "/c"}, want: limits{localDir: "/a b"}},
		{name: "local dir env", env: map[string]string{envLocalDir: "/c"}, want: limits{localDir: "/c"}},

		{name: "empty http address", args: []string{"--http", ""}, wantErr: true},
		// A limit that cannot be understood must stop the server.
		{name: "bad env bool", env: map[string]string{envReadOnly: "yes please"}, wantErr: true},
		{name: "bad env folder", env: map[string]string{envFolderID: "Work"}, wantErr: true},
		{name: "zero env folder", env: map[string]string{envFolderID: "0"}, wantErr: true},
		{name: "zero folder flag", args: []string{"--folder-id=0"}, wantErr: true},
		{name: "empty folder flag", args: []string{"--folder-id="}, wantErr: true},
		{name: "negative folder flag", args: []string{"--folder-id=-5"}, wantErr: true},
		{name: "limit lost after a stray word", args: []string{"--read-only", "false", "--folder-id", "5"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, got, err := parseServeArgs(tc.args, func(k string) string { return tc.env[k] })
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v; wantErr %v", err, tc.wantErr)
			}
			if addr != tc.addr || got != tc.want {
				t.Errorf("got %q %+v; want %q %+v", addr, got, tc.addr, tc.want)
			}
		})
	}
}

// TestLimitsApply checks that a folder limit always brings both halves: the
// confined client and the tool set without untraceable tools.
func TestLimitsApply(t *testing.T) {
	base := pcloud.New("tok", pcloud.RegionUS)

	c, opts, err := limits{}.apply(base, true)
	if err != nil || c != pcloud.API(base) || opts.Confined || opts.ReadOnly || !opts.Remote {
		t.Errorf("no limits: client %T, opts %+v, err %v", c, opts, err)
	}
	c, opts, err = limits{readOnly: true, folderID: 42}.apply(base, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.(*scope.Client); !ok || !opts.Confined || !opts.ReadOnly || opts.Remote {
		t.Errorf("limited: client %T, opts %+v", c, opts)
	}
}

func TestLimitsInstructions(t *testing.T) {
	if got := (limits{}).instructions(); got != serverInstructions {
		t.Errorf("unlimited server must keep the plain instructions, got %q", got)
	}
	got := limits{readOnly: true, folderID: 42}.instructions()
	for _, want := range []string{"read-only", "limited to one folder", "Trash"} {
		if !strings.Contains(got, want) {
			t.Errorf("instructions lack %q: %q", want, got)
		}
	}
}

// TestLocalDirMustBeUsable: a wrong folder stops the local server at start. Over
// HTTP no tool uses the disk, so the setting has no effect there.
func TestLocalDirMustBeUsable(t *testing.T) {
	client := pcloud.New("tok", pcloud.RegionUS)
	log := slog.New(slog.DiscardHandler)
	for _, dir := range []string{"relative", filepath.Join(t.TempDir(), "missing")} {
		if _, err := newMCPServer(client, false, limits{localDir: dir}, log); err == nil {
			t.Errorf("local server started with folder %q", dir)
		}
		if _, err := newMCPServer(client, true, limits{localDir: dir}, log); err != nil {
			t.Errorf("remote server: %v", err)
		}
	}
	if _, err := newMCPServer(client, false, limits{localDir: t.TempDir()}, log); err != nil {
		t.Errorf("valid folder: %v", err)
	}
}
