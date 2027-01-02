package mcpserver

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terraincognita07/pcloud-mcp/internal/download"
	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
	"github.com/terraincognita07/pcloud-mcp/internal/safepath"
)

// --- download_file / download_folder ---

// DownloadFileInput selects a file and a local destination directory.
type DownloadFileInput struct {
	FileID      int64  `json:"file_id" jsonschema:"pCloud file id to download (from pcloud_list_folder)"`
	Name        string `json:"name" jsonschema:"the file's name (from pcloud_list_folder); used as the local filename"`
	Destination string `json:"destination" jsonschema:"local directory to save the file into: absolute, or relative to the allowed local folder"`
}

// DownloadResult summarises a completed download.
type DownloadResult struct {
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
	Path  string `json:"path"`
}

// DownloadFile downloads one file into a local directory.
func (s *Server) DownloadFile(ctx context.Context, _ *mcp.CallToolRequest, in DownloadFileInput) (*mcp.CallToolResult, DownloadResult, error) {
	if in.Destination == "" {
		return nil, DownloadResult{}, fmt.Errorf("destination directory is required")
	}
	// Checked again by the downloader; here it comes before creating folders.
	if _, err := safepath.SafeName(in.Name); err != nil {
		return nil, DownloadResult{}, err
	}
	root, dir, err := s.local.Root(in.Destination)
	if err != nil {
		return nil, DownloadResult{}, err
	}
	defer root.Close()
	info, err := s.client.ChecksumFile(ctx, in.FileID)
	if err != nil {
		return nil, DownloadResult{}, err
	}
	stats, err := download.New(s.client, root).File(ctx, &pcloud.Metadata{Name: in.Name, FileID: in.FileID, Size: info.Metadata.Size})
	if err != nil {
		return nil, DownloadResult{}, err
	}
	return nil, DownloadResult{Files: stats.Files, Bytes: stats.Bytes, Path: filepath.Join(dir, in.Name)}, nil
}

// DownloadFolderInput selects a folder tree and a local destination directory.
type DownloadFolderInput struct {
	FolderID    int64  `json:"folder_id" jsonschema:"pCloud folder id to download (from pcloud_list_folder)"`
	Name        string `json:"name" jsonschema:"the folder's name (from pcloud_list_folder); the tree is mirrored under destination/<name>"`
	Destination string `json:"destination" jsonschema:"local directory to mirror the folder into: absolute, or relative to the allowed local folder"`
}

// DownloadFolder mirrors a folder tree into a local directory.
func (s *Server) DownloadFolder(ctx context.Context, _ *mcp.CallToolRequest, in DownloadFolderInput) (*mcp.CallToolResult, DownloadResult, error) {
	if in.Destination == "" {
		return nil, DownloadResult{}, fmt.Errorf("destination directory is required")
	}
	// Checked again by the downloader; here it saves listing the whole tree.
	if _, err := safepath.SafeName(in.Name); err != nil {
		return nil, DownloadResult{}, err
	}
	root, dir, err := s.local.Root(in.Destination)
	if err != nil {
		return nil, DownloadResult{}, err
	}
	defer root.Close()

	tree, err := s.client.ListFolder(ctx, in.FolderID, true)
	if err != nil {
		return nil, DownloadResult{}, err
	}
	path := filepath.Join(dir, in.Name)
	stats, err := download.New(s.client, root).Folder(ctx, in.Name, tree)
	if err != nil {
		if stats.Files > 0 {
			err = fmt.Errorf("%w; the folder is incomplete: %d files (%d bytes) were already saved in %s and stay there", err, stats.Files, stats.Bytes, path)
		}
		return nil, DownloadResult{}, err
	}
	return nil, DownloadResult{Files: stats.Files, Bytes: stats.Bytes, Path: path}, nil
}

// --- upload_file ---

// UploadFileInput selects a local file and a pCloud destination.
type UploadFileInput struct {
	LocalPath string `json:"local_path" jsonschema:"local file to upload: absolute path, or relative to the allowed local folder"`
	FolderID  int64  `json:"folder_id" jsonschema:"destination pCloud folder id; use 0 for the account root"`
	Name      string `json:"name,omitempty" jsonschema:"optional name to store the file as; defaults to the local file name"`
}

// UploadResult identifies an uploaded (or text-saved) file.
type UploadResult struct {
	FileID int64  `json:"file_id"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
}

// UploadFile uploads a local file into a pCloud folder.
func (s *Server) UploadFile(ctx context.Context, _ *mcp.CallToolRequest, in UploadFileInput) (*mcp.CallToolResult, UploadResult, error) {
	if in.LocalPath == "" {
		return nil, UploadResult{}, fmt.Errorf("local_path is required")
	}
	name := in.Name
	if name == "" {
		// The default name is the user's own local file name — trusted input,
		// not re-validated (a legitimate local name may use characters safepath
		// rejects).
		name = filepath.Base(in.LocalPath)
	} else if _, err := safepath.SafeName(name); err != nil {
		// An explicit name comes from the model; hold it to the same single-
		// component rule as save_text.
		return nil, UploadResult{}, err
	}
	f, err := s.local.Open(in.LocalPath)
	if err != nil {
		return nil, UploadResult{}, fmt.Errorf("open local file: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, UploadResult{}, fmt.Errorf("stat local file: %w", err)
	}

	md, err := s.client.UploadFile(ctx, in.FolderID, name, f, fi.Size())
	if err != nil {
		return nil, UploadResult{}, err
	}
	return nil, UploadResult{FileID: md.FileID, Name: md.Name, Size: md.Size}, nil
}

// --- upload_from_url ---

// UploadFromURLInput is a remote URL and the folder pCloud should fetch it into.
type UploadFromURLInput struct {
	URL      string `json:"url" jsonschema:"the remote URL pCloud should fetch into the folder"`
	FolderID int64  `json:"folder_id" jsonschema:"destination folder id; 0 = account root"`
}

// UploadFromURLOutput lists the files pCloud fetched.
type UploadFromURLOutput struct {
	Files []Entry `json:"files"`
}

// UploadFromURL has pCloud fetch a remote URL straight into a folder.
func (s *Server) UploadFromURL(ctx context.Context, _ *mcp.CallToolRequest, in UploadFromURLInput) (*mcp.CallToolResult, UploadFromURLOutput, error) {
	if in.URL == "" {
		return nil, UploadFromURLOutput{}, fmt.Errorf("url is required")
	}
	mds, err := s.client.UploadFromURL(ctx, in.URL, in.FolderID)
	if err != nil {
		return nil, UploadFromURLOutput{}, err
	}
	out := UploadFromURLOutput{}
	for _, md := range mds {
		out.Files = append(out.Files, entryOf(md))
	}
	return nil, out, nil
}

// --- get_media_link ---

// GetMediaLinkInput selects a media file and the stream kind.
type GetMediaLinkInput struct {
	FileID int64 `json:"file_id" jsonschema:"pCloud file id of a video or audio file"`
	Audio  bool  `json:"audio,omitempty" jsonschema:"set true for an audio stream (getaudiolink); default false = video"`
}

// GetMediaLink returns a temporary streaming URL for a video or audio file.
func (s *Server) GetMediaLink(ctx context.Context, _ *mcp.CallToolRequest, in GetMediaLinkInput) (*mcp.CallToolResult, LinkResult, error) {
	link, err := s.client.GetStreamLink(ctx, in.FileID, in.Audio)
	if err != nil {
		return nil, LinkResult{}, err
	}
	return nil, LinkResult{Link: link}, nil
}
