// Package mcpserver exposes the pCloud client as a set of MCP tools.
//
// Each tool is a thin, typed handler over the already-tested internal packages:
// pcloud (HTTP client), download (filesystem-bounded writes), and safepath (the
// traversal guard). Destructive and outward-facing tools are tagged with the
// matching MCP ToolAnnotations so a client can surface the risk to the user
// before the call is approved.
//
// Tools are methods on Server so they can be unit-tested directly with an
// httptest-backed pcloud.Client, without standing up an MCP transport. The
// handlers are grouped by domain across the tools_*.go files, registry.go decides
// which of them are exposed and with what hints, and this file holds the shared
// result shapes and the small shared helpers.
package mcpserver

import (
	"github.com/terraincognita07/pcloud-mcp/internal/localdir"
	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
)

// Server holds the dependencies shared by every tool handler.
type Server struct {
	client pcloud.API
	local  *localdir.Dir
}

// New returns a Server backed by client. local is the folder the local-disk
// tools may use; with nil they explain how to allow one.
func New(client pcloud.API, local *localdir.Dir) *Server {
	return &Server{client: client, local: local}
}

// --- shared result shapes ---

// Entry is a compact view of one folder child (or a file produced by an
// operation that returns a single item).
type Entry struct {
	Name        string `json:"name"`
	ID          int64  `json:"id"` // folderid for folders, fileid for files
	IsFolder    bool   `json:"is_folder"`
	Size        *int64 `json:"size,omitempty"` // files only; a pointer so that an empty file says 0
	ContentType string `json:"content_type,omitempty"`
}

// entryOf is the single place where pCloud's metadata becomes an Entry. pCloud
// keeps file and folder ids apart; taking the wrong one would address something
// else.
func entryOf(m pcloud.Metadata) Entry {
	if m.IsFolder {
		return Entry{Name: m.Name, ID: m.FolderID, IsFolder: true}
	}
	return Entry{Name: m.Name, ID: m.FileID, Size: &m.Size, ContentType: m.ContentType}
}

// DeleteResult acknowledges a delete/revoke that returns no payload.
type DeleteResult struct {
	Deleted bool `json:"deleted"`
}

// LinkResult carries a single resolved URL.
type LinkResult struct {
	Link string `json:"link"`
}

// --- shared paging ---

// Listing limits keep a single response bounded so a large folder cannot
// overflow the client's context window. pCloud returns the whole folder in one
// call, so the page is sliced server-side.
const (
	defaultListLimit = 200
	maxListLimit     = 1000
)

// paginate clamps offset/limit against total and returns the [start,end) window
// to slice, plus whether more remains and the offset to continue from. A
// non-positive limit defaults to defaultListLimit; it is capped at maxListLimit.
func paginate(total, offset, limit int) (start, end int, hasMore bool, nextOffset int) {
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	start = offset
	if start < 0 {
		start = 0
	}
	if start > total {
		start = total
	}
	end = start + limit
	if end > total {
		end = total
	}
	if end < total {
		hasMore = true
		nextOffset = end
	}
	return start, end, hasMore, nextOffset
}
