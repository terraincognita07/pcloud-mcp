package pcloud

import (
	"context"
	"io"
)

// API is the set of account operations the MCP tools are built on. Client is
// the real implementation.
type API interface {
	ListFolder(ctx context.Context, folderID int64, recursive bool) (*Metadata, error)
	CreateFolder(ctx context.Context, parentID int64, name string) (*Metadata, error)
	RenameFolder(ctx context.Context, folderID int64, toFolderID *int64, newName string) (*Metadata, error)
	CopyFolder(ctx context.Context, folderID, toFolderID int64, newName string) (*Metadata, error)
	DeleteFolderRecursive(ctx context.Context, folderID int64) error
	GetFolderPubLink(ctx context.Context, folderID int64, opts LinkOptions) (*PubLinkResult, error)

	ChecksumFile(ctx context.Context, fileID int64) (*FileChecksums, error)
	RenameFile(ctx context.Context, fileID int64, toFolderID *int64, newName string) (*Metadata, error)
	CopyFile(ctx context.Context, fileID, toFolderID int64, newName string) (*Metadata, error)
	DeleteFile(ctx context.Context, fileID int64) error
	GetFilePubLink(ctx context.Context, fileID int64, opts LinkOptions) (*PubLinkResult, error)
	GetFileLink(ctx context.Context, fileID int64, forceDl bool) (string, error)
	GetThumbLink(ctx context.Context, fileID int64, size string) (string, error)
	GetStreamLink(ctx context.Context, fileID int64, audio bool) (string, error)

	UploadFile(ctx context.Context, folderID int64, filename string, content io.Reader, size int64) (*Metadata, error)
	UploadFromURL(ctx context.Context, remoteURL string, folderID int64) ([]Metadata, error)
	// Download fetches a link returned by one of the Get*Link methods, which is
	// where access to the file is decided.
	Download(ctx context.Context, fileURL string, w io.Writer) (int64, error)

	GetUserInfo(ctx context.Context) (*UserInfo, error)
	DeletePubLink(ctx context.Context, linkID int64) error
}

var _ API = (*Client)(nil)
