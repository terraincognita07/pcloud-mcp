// Package localdir limits the tools that use the local disk to one folder the
// user chose.
//
// The paths those tools receive are written by the model, and a file it has read
// may have told it what to write. Without a limit, "upload ~/.ssh/id_ed25519" and
// "download into ~/.config/autostart" are valid calls. All access therefore goes
// through an os.Root on the allowed folder: the lexical check here only produces
// clear errors, and the operating system refuses what it might miss, such as a
// symlink that leads out.
package localdir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrOff is returned when no folder was configured.
var ErrOff = errors.New("access to local files is off: the user must choose one folder by starting the server with " +
	"--local-dir /absolute/path (or PCLOUD_MCP_LOCAL_DIR), see \"Local files\" in the README")

// ErrOutside is returned for a path outside the allowed folder.
var ErrOutside = errors.New("outside the allowed local folder")

// ErrNotFile is returned by Open for a directory, a pipe or a device.
var ErrNotFile = errors.New("not a regular file")

// Dir is the allowed folder. The nil Dir is valid and refuses everything.
type Dir struct{ path string }

// New allows access below path, which must be an existing directory.
func New(path string) (*Dir, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("local folder %q must be an absolute path", path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("local folder: %w", err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("local folder %q is not a directory", path)
	}
	return &Dir{filepath.Clean(path)}, nil
}

// Open opens the file p for reading. Anything but a regular file is refused
// before it is opened: opening a named pipe waits for a writer, maybe forever.
func (d *Dir) Open(p string) (*os.File, error) {
	rel, err := d.rel(p)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(d.path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fi, err := root.Stat(rel)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", p, ErrNotFile)
	}
	return root.Open(rel)
}

// Root creates the directory p if needed and opens it, also returning its
// absolute path for messages. Nothing done through the root can leave p.
func (d *Dir) Root(p string) (*os.Root, string, error) {
	rel, err := d.rel(p)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(d.path)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	if err := root.MkdirAll(rel, 0o750); err != nil {
		return nil, "", err
	}
	sub, err := root.OpenRoot(rel)
	if err != nil {
		return nil, "", err
	}
	return sub, filepath.Join(d.path, rel), nil
}

// rel turns p into a path relative to the allowed folder.
func (d *Dir) rel(p string) (string, error) {
	if d == nil {
		return "", ErrOff
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return "", fmt.Errorf("%q: write the full path instead of ~; the allowed folder is %s", p, d.path)
	}
	rel := filepath.Clean(p)
	if filepath.IsAbs(p) {
		var err error
		if rel, err = filepath.Rel(d.path, p); err != nil {
			return "", fmt.Errorf("%s: %w %s", p, ErrOutside, d.path)
		}
	}
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s: %w %s", p, ErrOutside, d.path)
	}
	return rel, nil
}
