// Package scope confines a pCloud client to one folder of the account.
//
// The OAuth token this server holds opens the whole account. This package adds a
// narrower limit on our side. Every file
// or folder id that reaches the API is first traced through its parents, and
// the call is refused unless the chain passes through the configured folder.
//
// Rules:
//
//   - Folder id 0, normally the account root, means the confined folder. A model
//     that starts at "the root" therefore starts where it is allowed to be.
//   - The confined folder itself cannot be renamed, moved, or deleted.
//   - Anything that cannot be verified is refused: an API error, a response
//     about a different item, or missing parent information.
//   - Revoking links is refused, because a link id cannot be traced to a file.
//
// This limits what the tools of this server can reach. It does not weaken the
// token itself: whoever reads the credentials file still has the full account.
package scope

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
)

var (
	// ErrOutside is returned for a file or folder outside the confined folder.
	ErrOutside = errors.New("outside the folder this server is limited to")
	// ErrScopeFolder is returned for an operation that would rename, move, or
	// delete the confined folder itself.
	ErrScopeFolder = errors.New("the folder this server is limited to cannot itself be changed")
	// ErrLinkUnverifiable is returned for revoking a link by id.
	ErrLinkUnverifiable = errors.New("links cannot be revoked while this server is limited to one folder")
)

const (
	// maxDepth bounds the walk up the tree, so a malformed (cyclic) chain of
	// parents ends in a refusal instead of an endless loop.
	maxDepth = 128
	// verdictTTL is how long a folder stays known to be inside. It keeps a large
	// folder download from re-walking the same parents for every file. The cost:
	// a folder moved out by another pCloud app stays reachable for this long.
	verdictTTL = 30 * time.Second
	// maxVerdicts bounds the cache of a long-running server.
	maxVerdicts = 4096
)

// Client is a pcloud.API limited to one folder and everything below it.
type Client struct {
	inner pcloud.API
	root  int64
	now   func() time.Time

	mu     sync.Mutex
	inside map[int64]time.Time // folder id → when the verdict expires
}

var _ pcloud.API = (*Client)(nil)

// New confines inner to the folder with id root. The account root (0) is not
// accepted: it would look like a limit while being none.
func New(inner pcloud.API, root int64) (*Client, error) {
	if root <= 0 {
		return nil, fmt.Errorf("scope: folder id must be positive, got %d", root)
	}
	return &Client{inner: inner, root: root, now: time.Now, inside: map[int64]time.Time{}}, nil
}

// folder maps a caller-supplied folder id to the real one (0 → the confined
// folder) and verifies that it is inside.
func (c *Client) folder(ctx context.Context, id int64) (int64, error) {
	if id == 0 {
		return c.root, nil
	}
	return id, c.verify(ctx, id)
}

// below is folder for operations that change the folder itself, which the
// confined folder must survive.
func (c *Client) below(ctx context.Context, id int64) (int64, error) {
	if id == 0 || id == c.root {
		return 0, ErrScopeFolder
	}
	return id, c.verify(ctx, id)
}

// destination is folder for an optional move target, where nil means "stay".
func (c *Client) destination(ctx context.Context, id *int64) (*int64, error) {
	if id == nil {
		return nil, nil
	}
	real, err := c.folder(ctx, *id)
	if err != nil {
		return nil, err
	}
	return &real, nil
}

// file verifies that a file is inside.
func (c *Client) file(ctx context.Context, id int64) error {
	sums, err := c.inner.ChecksumFile(ctx, id)
	if err != nil {
		return fmt.Errorf("check access to file %d: %w", id, err)
	}
	return c.fileInside(ctx, id, sums)
}

func (c *Client) fileInside(ctx context.Context, id int64, sums *pcloud.FileChecksums) error {
	if sums.Metadata.FileID != id {
		return fmt.Errorf("check access to file %d: pCloud described file %d", id, sums.Metadata.FileID)
	}
	return c.verify(ctx, sums.Metadata.ParentFolderID)
}

// verify walks from a real folder id up to the confined folder. Here 0 is the
// account root, reached only by leaving the confined folder (or when pCloud
// sent no parent), so it is always outside.
func (c *Client) verify(ctx context.Context, id int64) error {
	var walked []int64
	for range maxDepth {
		if id == 0 {
			return ErrOutside
		}
		if id == c.root || c.known(id) {
			c.remember(walked)
			return nil
		}
		md, err := c.inner.StatFolder(ctx, id)
		if err != nil {
			return fmt.Errorf("check access to folder %d: %w", id, err)
		}
		if md.FolderID != id {
			return fmt.Errorf("check access to folder %d: pCloud described folder %d", id, md.FolderID)
		}
		walked = append(walked, id)
		id = md.ParentFolderID
	}
	return ErrOutside
}

func (c *Client) known(id int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	expires, ok := c.inside[id]
	return ok && c.now().Before(expires)
}

func (c *Client) remember(ids []int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.inside)+len(ids) > maxVerdicts {
		clear(c.inside)
	}
	expires := c.now().Add(verdictTTL)
	for _, id := range ids {
		c.inside[id] = expires
	}
}

// --- folders ---

// ListFolder lists a folder inside the scope.
func (c *Client) ListFolder(ctx context.Context, folderID int64, recursive bool) (*pcloud.Metadata, error) {
	id, err := c.folder(ctx, folderID)
	if err != nil {
		return nil, err
	}
	return c.inner.ListFolder(ctx, id, recursive)
}

// StatFolder describes a folder inside the scope.
func (c *Client) StatFolder(ctx context.Context, folderID int64) (*pcloud.Metadata, error) {
	id, err := c.folder(ctx, folderID)
	if err != nil {
		return nil, err
	}
	return c.inner.StatFolder(ctx, id)
}

// CreateFolder creates a folder under a parent inside the scope.
func (c *Client) CreateFolder(ctx context.Context, parentID int64, name string) (*pcloud.Metadata, error) {
	id, err := c.folder(ctx, parentID)
	if err != nil {
		return nil, err
	}
	return c.inner.CreateFolder(ctx, id, name)
}

// RenameFolder renames or moves a folder; both ends must be inside the scope.
func (c *Client) RenameFolder(ctx context.Context, folderID int64, toFolderID *int64, newName string) (*pcloud.Metadata, error) {
	id, err := c.below(ctx, folderID)
	if err != nil {
		return nil, err
	}
	to, err := c.destination(ctx, toFolderID)
	if err != nil {
		return nil, err
	}
	return c.inner.RenameFolder(ctx, id, to, newName)
}

// CopyFolder copies a folder; both ends must be inside the scope.
func (c *Client) CopyFolder(ctx context.Context, folderID, toFolderID int64, newName string) (*pcloud.Metadata, error) {
	id, err := c.folder(ctx, folderID)
	if err != nil {
		return nil, err
	}
	to, err := c.folder(ctx, toFolderID)
	if err != nil {
		return nil, err
	}
	return c.inner.CopyFolder(ctx, id, to, newName)
}

// DeleteFolderRecursive deletes a folder below the confined one.
func (c *Client) DeleteFolderRecursive(ctx context.Context, folderID int64) error {
	id, err := c.below(ctx, folderID)
	if err != nil {
		return err
	}
	return c.inner.DeleteFolderRecursive(ctx, id)
}

// GetFolderPubLink creates a public link to a folder inside the scope.
func (c *Client) GetFolderPubLink(ctx context.Context, folderID int64, opts pcloud.LinkOptions) (*pcloud.PubLinkResult, error) {
	id, err := c.folder(ctx, folderID)
	if err != nil {
		return nil, err
	}
	return c.inner.GetFolderPubLink(ctx, id, opts)
}

// --- files ---

// ChecksumFile describes a file inside the scope.
func (c *Client) ChecksumFile(ctx context.Context, fileID int64) (*pcloud.FileChecksums, error) {
	sums, err := c.inner.ChecksumFile(ctx, fileID)
	if err != nil {
		return nil, err
	}
	if err := c.fileInside(ctx, fileID, sums); err != nil {
		return nil, err
	}
	return sums, nil
}

// RenameFile renames or moves a file; both ends must be inside the scope.
func (c *Client) RenameFile(ctx context.Context, fileID int64, toFolderID *int64, newName string) (*pcloud.Metadata, error) {
	if err := c.file(ctx, fileID); err != nil {
		return nil, err
	}
	to, err := c.destination(ctx, toFolderID)
	if err != nil {
		return nil, err
	}
	return c.inner.RenameFile(ctx, fileID, to, newName)
}

// CopyFile copies a file; both ends must be inside the scope.
func (c *Client) CopyFile(ctx context.Context, fileID, toFolderID int64, newName string) (*pcloud.Metadata, error) {
	if err := c.file(ctx, fileID); err != nil {
		return nil, err
	}
	to, err := c.folder(ctx, toFolderID)
	if err != nil {
		return nil, err
	}
	return c.inner.CopyFile(ctx, fileID, to, newName)
}

// DeleteFile deletes a file inside the scope.
func (c *Client) DeleteFile(ctx context.Context, fileID int64) error {
	if err := c.file(ctx, fileID); err != nil {
		return err
	}
	return c.inner.DeleteFile(ctx, fileID)
}

// GetFilePubLink creates a public link to a file inside the scope.
func (c *Client) GetFilePubLink(ctx context.Context, fileID int64, opts pcloud.LinkOptions) (*pcloud.PubLinkResult, error) {
	if err := c.file(ctx, fileID); err != nil {
		return nil, err
	}
	return c.inner.GetFilePubLink(ctx, fileID, opts)
}

// GetFileLink resolves a download link for a file inside the scope.
func (c *Client) GetFileLink(ctx context.Context, fileID int64, forceDl bool) (string, error) {
	if err := c.file(ctx, fileID); err != nil {
		return "", err
	}
	return c.inner.GetFileLink(ctx, fileID, forceDl)
}

// GetThumbLink resolves a thumbnail link for a file inside the scope.
func (c *Client) GetThumbLink(ctx context.Context, fileID int64, size string) (string, error) {
	if err := c.file(ctx, fileID); err != nil {
		return "", err
	}
	return c.inner.GetThumbLink(ctx, fileID, size)
}

// GetStreamLink resolves a streaming link for a file inside the scope.
func (c *Client) GetStreamLink(ctx context.Context, fileID int64, audio bool) (string, error) {
	if err := c.file(ctx, fileID); err != nil {
		return "", err
	}
	return c.inner.GetStreamLink(ctx, fileID, audio)
}

// --- uploads and downloads ---

// UploadFile uploads into a folder inside the scope.
func (c *Client) UploadFile(ctx context.Context, folderID int64, filename string, content io.Reader, size int64) (*pcloud.Metadata, error) {
	id, err := c.folder(ctx, folderID)
	if err != nil {
		return nil, err
	}
	return c.inner.UploadFile(ctx, id, filename, content, size)
}

// UploadFromURL has pCloud fetch a URL into a folder inside the scope.
func (c *Client) UploadFromURL(ctx context.Context, remoteURL string, folderID int64) ([]pcloud.Metadata, error) {
	id, err := c.folder(ctx, folderID)
	if err != nil {
		return nil, err
	}
	return c.inner.UploadFromURL(ctx, remoteURL, id)
}

// Download passes through: the link came from a Get*Link call checked above.
func (c *Client) Download(ctx context.Context, fileURL string, w io.Writer) (int64, error) {
	return c.inner.Download(ctx, fileURL, w)
}

// --- account ---

// GetUserInfo passes through: it describes the account, not any file in it.
func (c *Client) GetUserInfo(ctx context.Context) (*pcloud.UserInfo, error) {
	return c.inner.GetUserInfo(ctx)
}

// DeletePubLink is always refused; see ErrLinkUnverifiable.
func (c *Client) DeletePubLink(context.Context, int64) error {
	return ErrLinkUnverifiable
}
