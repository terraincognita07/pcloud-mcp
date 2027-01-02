package localdir

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestNewRejectsUnusableFolders(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", ".", "relative/dir", "~/Documents", file, file + "-missing"} {
		if _, err := New(p); err == nil {
			t.Errorf("New(%q) succeeded", p)
		}
	}
}

func TestNilDirRefusesEverything(t *testing.T) {
	var d *Dir
	_, errOpen := d.Open("x")
	_, _, errRoot := d.Root("x")
	for _, err := range []error{errOpen, errRoot} {
		if !errors.Is(err, ErrOff) {
			t.Errorf("err = %v; want ErrOff", err)
		}
	}
}

// TestConfinement: outside holds a secret and an empty directory. No spelling of
// a path may reach either, for reading or for writing.
func TestConfinement(t *testing.T) {
	parent := t.TempDir()
	allowed, outside := filepath.Join(parent, "allowed"), filepath.Join(parent, "allowed-not")
	for _, dir := range []string{filepath.Join(allowed, "sub"), outside} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(allowed, "sub", "ok.txt"): "ok",
		filepath.Join(outside, "secret"):        "secret",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	links := os.Symlink(outside, filepath.Join(allowed, "out")) == nil &&
		os.Symlink(filepath.Join(outside, "secret"), filepath.Join(allowed, "link")) == nil

	d, err := New(allowed)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"sub/ok.txt", filepath.Join(allowed, "sub", "ok.txt"), allowed + "/sub/../sub/ok.txt"} {
		f, err := d.Open(p)
		if err != nil {
			t.Errorf("Open(%q): %v", p, err)
			continue
		}
		if got, _ := io.ReadAll(f); string(got) != "ok" {
			t.Errorf("Open(%q) read %q", p, got)
		}
		f.Close()
	}
	for p, want := range map[string]string{
		".": allowed, allowed: allowed,
		"new/deep":                     filepath.Join(allowed, "new", "deep"),
		filepath.Join(allowed, "new2"): filepath.Join(allowed, "new2"),
	} {
		root, got, err := d.Root(p)
		if err != nil || got != want {
			t.Errorf("Root(%q) = %q, %v; want %q", p, got, err, want)
			continue
		}
		root.Close()
	}

	bad := []string{"..", "../allowed-not", outside, parent, "/", "sub/../../allowed-not", "~", "~/x"}
	if links {
		bad = append(bad, "out", filepath.Join(allowed, "out"), "out/new")
	}
	for _, p := range bad {
		if root, _, err := d.Root(p); err == nil {
			root.Close()
			t.Errorf("Root(%q) succeeded", p)
		}
		if f, err := d.Open(filepath.Join(p, "secret")); err == nil {
			f.Close()
			t.Errorf("Open(%q) succeeded", filepath.Join(p, "secret"))
		}
	}
	if links {
		if f, err := d.Open("link"); err == nil {
			f.Close()
			t.Error("Open followed a symlink out of the folder")
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 1 {
		t.Errorf("outside was changed: %v", entries)
	}
}

// TestOpenRefusesNonFiles: uploading a directory makes no sense.
func TestOpenRefusesNonFiles(t *testing.T) {
	d, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Open("."); !errors.Is(err, ErrNotFile) {
		t.Errorf("err = %v; want ErrNotFile", err)
	}
}
