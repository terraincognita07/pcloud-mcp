// Package download writes pCloud files and folder trees to the local disk
// inside a fixed base directory, refusing any remote name that would escape it.
//
// This is where the server's headline hardening lives end to end. The names in
// a pCloud listing are attacker-controlled — a shared folder may legitimately
// be named ".." — so the download is contained in two independent layers:
//
//  1. internal/safepath validates every remote name lexically (no traversal
//     tokens, separators, NUL, or reserved names) before it is used, and aborts
//     the whole download on the first bad name. This gives clear errors and
//     fails closed.
//  2. all file and directory I/O goes through an *os.Root scoped to the base
//     directory, so the operating system itself refuses any path that resolves
//     outside base — including via a symlink planted between validation and
//     write (a TOCTOU race that lexical validation alone cannot close).
//
// No remote name is ever URL-decoded into a path component, and the local
// filename always comes from the listing's literal name field, never from a CDN
// link path.
package download

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
	"github.com/terraincognita07/pcloud-mcp/internal/safepath"
)

// Stats summarises a completed download.
type Stats struct {
	Files int
	Bytes int64
}

// ErrExists is returned when the local target is already there. A download never
// replaces or merges into anything but a real directory.
var ErrExists = errors.New("already exists locally")

// Source resolves and fetches remote files. Taking an interface keeps access
// rules in force here: a client confined by package scope checks every file.
type Source interface {
	GetFileLink(ctx context.Context, fileID int64, forceDl bool) (string, error)
	Download(ctx context.Context, fileURL string, w io.Writer) (int64, error)
}

// Downloader writes into root, the directory the user chose, so nothing the API
// returns can move a write outside it.
type Downloader struct {
	client Source
	root   *os.Root
}

// New returns a Downloader that writes into root. The caller closes root.
func New(client Source, root *os.Root) *Downloader {
	return &Downloader{client: client, root: root}
}

// File downloads a single file (described by meta, including its size) into the
// base directory, using its literal name as the local filename.
func (d *Downloader) File(ctx context.Context, meta *pcloud.Metadata) (Stats, error) {
	if _, err := safepath.SafeName(meta.Name); err != nil {
		return Stats{}, err
	}
	// Fail before a long transfer; commit checks again when the bytes are here.
	if _, err := d.root.Lstat(meta.Name); err == nil {
		return Stats{}, fmt.Errorf("%s: %w", meta.Name, ErrExists)
	}

	n, err := d.downloadFile(ctx, d.root, meta, meta.Name)
	if err != nil {
		return Stats{}, err
	}
	return Stats{Files: 1, Bytes: n}, nil
}

// Folder walks the (recursively listed) tree and downloads every file under
// base/name, mirroring the remote structure. name comes from a pCloud listing,
// so it is handled inside base like every other remote name. It fails closed: the first
// unsafe name aborts the whole download rather than skipping the item, so a
// malicious tree can never partially land on disk.
func (d *Downloader) Folder(ctx context.Context, name string, tree *pcloud.Metadata) (Stats, error) {
	if _, err := safepath.SafeName(name); err != nil {
		return Stats{}, err
	}

	// Names and local obstacles are known in advance, so check the whole tree
	// before the first byte: a refusal then leaves nothing half-downloaded.
	if err := check(d.root, tree, name); err != nil {
		return Stats{}, err
	}

	// From here on a failure can still leave files behind; s says how many.
	var s Stats
	if err := mkdir(d.root, name); err != nil {
		return s, err
	}
	if err := d.walk(ctx, d.root, tree, name, &s); err != nil {
		return s, err
	}
	return s, nil
}

// check walks the tree without writing and reports the first name that is unsafe,
// too long for the file system, listed twice, or already taken locally.
func check(root *os.Root, node *pcloud.Metadata, rel string) error {
	if fi, err := root.Lstat(rel); err == nil && !fi.IsDir() {
		return fmt.Errorf("%s: %w and is not a directory", rel, ErrExists)
	}
	seen := make(map[string]bool, len(node.Contents))
	for i := range node.Contents {
		child := &node.Contents[i]
		if _, err := safepath.SafeName(child.Name); err != nil {
			return fmt.Errorf("download aborted at %q: %w", child.Name, err)
		}
		if seen[child.Name] {
			return fmt.Errorf("download aborted: %q is listed twice in the same folder", child.Name)
		}
		seen[child.Name] = true
		// pCloud allows longer names than most file systems. Only the system knows
		// its limit, and asking in root works before the target folder exists.
		if _, err := root.Lstat(child.Name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("download aborted: the name cannot be used here: %w", err)
		}
		childRel := filepath.Join(rel, child.Name)
		if child.IsFolder {
			if err := check(root, child, childRel); err != nil {
				return err
			}
		} else if _, err := root.Lstat(childRel); err == nil {
			return fmt.Errorf("%s: %w", childRel, ErrExists)
		}
	}
	return nil
}

func (d *Downloader) walk(ctx context.Context, root *os.Root, node *pcloud.Metadata, rel string, s *Stats) error {
	for i := range node.Contents {
		child := node.Contents[i]
		// Lexical gate: validate the name before it is ever used as a path
		// component. os.Root enforces containment a second time at the syscall.
		if _, err := safepath.SafeName(child.Name); err != nil {
			return fmt.Errorf("download aborted at %q: %w", child.Name, err)
		}
		childRel := filepath.Join(rel, child.Name)

		if child.IsFolder {
			// Parent dirs are always created before their children by this
			// top-down walk, so a single-level Mkdir is sufficient.
			if err := mkdir(root, childRel); err != nil {
				return err
			}
			if err := d.walk(ctx, root, &child, childRel, s); err != nil {
				return err
			}
		} else {
			n, err := d.downloadFile(ctx, root, &child, childRel)
			if err != nil {
				return err
			}
			s.Files++
			s.Bytes += n
		}
	}
	return nil
}

// mkdir creates rel, or accepts a directory that is already there. Anything else
// under that name, a symlink to a directory included, is refused.
func mkdir(root *os.Root, rel string) error {
	err := root.Mkdir(rel, 0o750)
	if err == nil {
		return nil
	}
	if fi, statErr := root.Lstat(rel); statErr == nil {
		if fi.IsDir() {
			return nil
		}
		return fmt.Errorf("create dir %s: %w and is not a directory", rel, ErrExists)
	}
	return fmt.Errorf("create dir %s: %w", rel, err)
}

// downloadFile resolves a direct link for meta and streams it to root/rel. All
// I/O goes through the root, so neither rel nor the temp file can escape base.
//
// The write is atomic: bytes land in an exclusive temp file beside the target,
// which takes the name rel only after the transfer completes. A failed transfer
// therefore removes only its own temp file, and a file that already exists at
// rel is never touched.
func (d *Downloader) downloadFile(ctx context.Context, root *os.Root, meta *pcloud.Metadata, rel string) (int64, error) {
	link, err := d.client.GetFileLink(ctx, meta.FileID, true)
	if err != nil {
		return 0, err
	}
	tmp, f, err := createTemp(root, rel)
	if err != nil {
		return 0, err
	}
	n, err := d.client.Download(ctx, link, f)
	closeErr := f.Close()
	if err != nil {
		_ = root.Remove(tmp) // drop the partial temp; rel itself is untouched
		return 0, err
	}
	if closeErr != nil {
		_ = root.Remove(tmp)
		return 0, fmt.Errorf("close %s: %w", tmp, closeErr)
	}
	// This catches a complete transfer of something else, such as a file changed
	// after the listing, and is a second barrier against a cut-off one.
	if n != meta.Size {
		_ = root.Remove(tmp)
		return 0, fmt.Errorf("%s: received %d bytes, but pCloud lists %d; list the folder again and retry", rel, n, meta.Size)
	}
	if err := commit(root, tmp, rel); err != nil {
		_ = root.Remove(tmp)
		return 0, err
	}
	return n, nil
}

// commit gives tmp its final name without replacing anything. Rename alone would
// overwrite, so the name is first claimed with an exclusive create, which also
// fails on a symlink; of two downloads racing for a name, one gets ErrExists.
func commit(root *os.Root, tmp, rel string) error {
	claim, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return fmt.Errorf("%s: %w", rel, ErrExists)
	}
	if err != nil {
		return fmt.Errorf("commit %s: %w", rel, err)
	}
	_ = claim.Close()
	if err := root.Rename(tmp, rel); err != nil {
		_ = root.Remove(rel) // the empty file created above
		return fmt.Errorf("commit %s: %w", rel, err)
	}
	return nil
}

// createTemp opens an exclusive (O_EXCL) temp file next to rel — same
// directory, so the final rename cannot cross a filesystem boundary and stays
// atomic. The name is random so it cannot collide with a real remote name in the
// same listing, and short so that it fits wherever rel does; O_EXCL turns any
// remaining collision into a retry instead of an overwrite.
func createTemp(root *os.Root, rel string) (string, *os.File, error) {
	for range 4 {
		suffix, err := randomSuffix()
		if err != nil {
			return "", nil, err
		}
		name := filepath.Join(filepath.Dir(rel), ".partial-"+suffix)
		f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err == nil {
			return name, f, nil
		}
		if !os.IsExist(err) {
			return "", nil, fmt.Errorf("open temp for %s: %w", rel, err)
		}
	}
	return "", nil, fmt.Errorf("open temp for %s: name collisions persist", rel)
}

// randomSuffix returns 8 hex chars of crypto-grade randomness for temp names.
func randomSuffix() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("temp name randomness: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
