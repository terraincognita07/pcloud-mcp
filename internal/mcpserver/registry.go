package mcpserver

import (
	"context"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Options selects which tools are exposed.
type Options struct {
	// Remote hides the tools that use the local disk. Over HTTP the server runs
	// on a host, so they would read and write that host's disk, not the user's.
	Remote bool
	// Logger receives failed tool calls; nil = no logging.
	Logger *slog.Logger
	// ReadOnly exposes only the tools that change nothing, neither in the
	// account nor on the local disk.
	ReadOnly bool
	// Confined hides the tools that cannot be limited to one folder. It does not
	// enforce the limit; that is the job of a client wrapped by package scope.
	Confined bool
}

// effect is what a tool does to the user's data. It decides both the hints sent
// to the host and whether the tool is available in read-only mode, so the two
// cannot disagree.
type effect int

const (
	// destructive is the zero value: a tool whose effect was left out is treated
	// as the most dangerous kind, not the least.
	destructive effect = iota
	additive
	readOnly
)

// spec describes one tool.
type spec struct {
	name, title, description string
	effect                   effect
	localDisk                bool // reads or writes the disk of the server's machine
	accountWide              bool // acts on ids that cannot be traced to a folder
}

func (o Options) allows(s spec) bool {
	switch {
	case o.Remote && s.localDisk:
		return false
	case o.ReadOnly && s.effect != readOnly:
		return false
	case o.Confined && s.accountWide:
		return false
	}
	return true
}

func (s spec) annotations() *mcp.ToolAnnotations {
	yes, no := true, false
	a := &mcp.ToolAnnotations{OpenWorldHint: &yes}
	switch s.effect {
	case readOnly:
		a.ReadOnlyHint = true
	case additive:
		a.DestructiveHint = &no
	default:
		a.DestructiveHint = &yes
	}
	return a
}

// linkReach keeps the model from handing the user a link that cannot open. pCloud
// answers 410 "This link was generated for another IP address", and with a remote
// server that is every device the user has.
const linkReach = "The link opens only from the network address of the machine that runs this server; " +
	"to open the file anywhere else, a public share link is needed."

type registry struct {
	server *mcp.Server
	opts   Options
}

// add registers a tool unless the options exclude it.
func add[In, Out any](r registry, s spec, h mcp.ToolHandlerFor[In, Out]) {
	if !r.opts.allows(s) {
		return
	}
	mcp.AddTool(r.server, &mcp.Tool{
		Name:        s.name,
		Title:       s.title,
		Description: s.description,
		Annotations: s.annotations(),
	}, h)
}

// contentOnly adapts a handler whose payload is a content block (file text, an
// image) so that the result carries no structuredContent beside it.
//
// Hosts may show the model structuredContent instead of content when both are
// present; Claude does, so a metadata-only structured result hid the very file
// the tool had fetched. Out becomes any because a tool that declares an output
// schema must always return a structured result. A result without content blocks
// (the link fallback) is still returned in structured form.
func contentOnly[In, Out any](h mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		res, out, err := h(ctx, req, in)
		if err != nil {
			return nil, nil, err
		}
		if res != nil && len(res.Content) > 0 {
			return res, nil, nil
		}
		return res, out, nil
	}
}

// Register adds the tools that opts allows to m.
func (s *Server) Register(m *mcp.Server, opts Options) {
	r := registry{server: m, opts: opts}
	if opts.Logger != nil {
		m.AddReceivingMiddleware(logFailedCalls(opts.Logger))
	}

	add(r, spec{
		name:        "pcloud_list_folder",
		title:       "List folder",
		description: "List the immediate contents of a pCloud folder. Use folder_id 0 for the account root. Returns each child's name, id, and whether it is a folder.",
		effect:      readOnly,
	}, s.ListFolder)

	add(r, spec{
		name:        "pcloud_get_thumbnail",
		title:       "Preview image or video",
		description: "Fetch a small JPEG thumbnail of a pCloud image or video by file_id and return it inline so the model can see it. size is WIDTHxHEIGHT (default 256x256, max 1024x1024). The fetched preview is capped at 8 MiB and, unlike pcloud_read_file, has no link fallback — an over-cap render returns an error (real thumbnails are far smaller). Use this to visually scan or identify photos cheaply without pulling full-resolution files; it also works for formats the model can't read directly (e.g. BMP), since pCloud renders the preview as JPEG.",
		effect:      readOnly,
	}, contentOnly(s.GetThumbnail))

	add(r, spec{
		name:        "pcloud_read_file",
		title:       "Read file",
		description: "Read a pCloud file by file_id and return its content inline: text files (md/json/txt/code) as text, viewable images (JPEG/PNG/GIF/WebP) as an image the model can see. A long text comes in parts (64 KiB by default); each part ends with a note that gives the offset for the next one. Text must be UTF-8 or UTF-16. Files over 10 MiB, images over 5 MiB and other binaries return a temporary download link and the reason instead of content. " + linkReach + " Works in both stdio and HTTP modes.",
		effect:      readOnly,
	}, contentOnly(s.ReadFile))

	add(r, spec{
		name:        "pcloud_account_info",
		title:       "Account information",
		description: "Return account information for the authenticated pCloud user: email (and whether it's verified), storage quota and used space in bytes, and premium status. Read-only.",
		effect:      readOnly,
	}, s.AccountInfo)

	add(r, spec{
		name:        "pcloud_file_info",
		title:       "File details",
		description: "Return metadata for one pCloud file by file_id without downloading it: name, size, content type, created/modified time, and content hashes (sha256/sha1/md5, where the account's region provides them). Read-only.",
		effect:      readOnly,
	}, s.FileInfo)

	add(r, spec{
		name:        "pcloud_get_media_link",
		title:       "Get streaming link",
		description: "Get a temporary streaming URL for a video or audio file by file_id (set audio=true for audio). " + linkReach + " Read-only.",
		effect:      readOnly,
	}, s.GetMediaLink)

	add(r, spec{
		name:        "pcloud_download_file",
		title:       "Download file",
		description: "Download a single pCloud file to a local directory. Provide file_id and the file's name (both from pcloud_list_folder) and a local destination directory. The name is validated to prevent path traversal. Fails if a file with that name is already there; nothing local is replaced.",
		effect:      additive,
		localDisk:   true,
	}, s.DownloadFile)

	add(r, spec{
		name:        "pcloud_download_folder",
		title:       "Download folder",
		description: "Download a pCloud folder and its entire subtree to a local directory, mirroring the structure under destination/<name>. Every remote name is validated to prevent path traversal; the download aborts if any name is unsafe or a local file is in the way; nothing local is replaced.",
		effect:      additive,
		localDisk:   true,
	}, s.DownloadFolder)

	add(r, spec{
		name:        "pcloud_upload_file",
		title:       "Upload file",
		description: "Upload a local file into a pCloud folder. Use folder_id 0 for the account root. By default the local file name is kept; set name to store under a different name. If the name is already taken, pCloud keeps the existing file and stores this one as \"name (2).ext\"; check the returned name.",
		effect:      additive,
		localDisk:   true,
	}, s.UploadFile)

	add(r, spec{
		name:        "pcloud_create_folder",
		title:       "Create folder",
		description: "Create a new folder inside a pCloud parent folder. Use parent_id 0 for the account root.",
		effect:      additive,
	}, s.CreateFolder)

	add(r, spec{
		name:        "pcloud_delete_file",
		title:       "Delete file",
		description: "Delete a pCloud file by file_id. pCloud normally moves deleted items to Trash, recoverable for a limited, plan-dependent period before permanent purge; sharing is not restored. Destructive — do not rely on Trash as a backup.",
		effect:      destructive,
	}, s.DeleteFile)

	add(r, spec{
		name:        "pcloud_delete_folder",
		title:       "Delete folder",
		description: "Delete a pCloud folder by folder_id and ALL of its contents, recursively, removing its sharing. Deleted items normally go to pCloud Trash, restorable for a limited, plan-dependent time before permanent purge; do not rely on recovery. Destructive.",
		effect:      destructive,
	}, s.DeleteFolder)

	add(r, spec{
		name:        "pcloud_move_file",
		title:       "Move or rename file",
		description: "Rename and/or move a pCloud file. Set new_name to rename, to_folder_id to move (0 = account root); either or both may be provided. Omit to_folder_id to keep the file in its current folder. Fails if the name is already taken there; nothing is replaced.",
		effect:      additive,
	}, s.MoveFile)

	add(r, spec{
		name:        "pcloud_move_folder",
		title:       "Move or rename folder",
		description: "Rename and/or move a pCloud folder. Set new_name to rename, to_folder_id to move (0 = account root); either or both may be provided. Omit to_folder_id to keep the folder where it is. Fails if the name is already taken there.",
		effect:      additive,
	}, s.MoveFolder)

	add(r, spec{
		name:        "pcloud_copy_file",
		title:       "Copy file",
		description: "Copy a pCloud file into another folder (to_folder_id 0 = root), optionally under new_name. The original is left in place; returns the new file. Fails if a file with that name already exists there — nothing is overwritten.",
		effect:      additive,
	}, s.CopyFile)

	add(r, spec{
		name:        "pcloud_copy_folder",
		title:       "Copy folder",
		description: "Copy a pCloud folder and all its contents into another folder (to_folder_id 0 = root), optionally under new_name. The original is left in place; returns the new folder. Fails if same-named files already exist there — nothing is overwritten.",
		effect:      additive,
	}, s.CopyFolder)

	add(r, spec{
		name:        "pcloud_share_file",
		title:       "Share file by public link",
		description: "Create a public share link for a pCloud file. Anyone with the link can access the file, so confirm intent before sharing. Optional: expire_date, password, max_downloads. Returns link_id (revoke with pcloud_delete_link).",
		effect:      additive,
	}, s.ShareFile)

	add(r, spec{
		name:        "pcloud_share_folder",
		title:       "Share folder by public link",
		description: "Create a public share link for an entire pCloud folder. Anyone with the link can browse and download the folder, so confirm intent. Optional: expire_date, password, max_downloads. Returns link_id (revoke with pcloud_delete_link).",
		effect:      additive,
	}, s.ShareFolder)

	add(r, spec{
		name:        "pcloud_delete_link",
		title:       "Revoke public link",
		description: "Revoke a public link by link_id (returned by pcloud_share_file / pcloud_share_folder) so the URL stops working. This tightens access — the shared file/folder itself is untouched.",
		effect:      additive,
		accountWide: true,
	}, s.DeleteLink)

	add(r, spec{
		name:        "pcloud_save_text",
		title:       "Save text as file",
		description: "Save text content directly into a new pCloud file (e.g. a note, summary, or generated document) without needing a local file. Provide folder_id (0 = root), a file name, and the text content. If the name is already taken, pCloud keeps the existing file and stores this one as \"name (2).ext\"; check the returned name.",
		effect:      additive,
	}, s.SaveText)

	add(r, spec{
		name:        "pcloud_upload_from_url",
		title:       "Upload from URL",
		description: "Have pCloud fetch a remote URL directly into a folder (folder_id 0 = root). The bytes go from the source straight to pCloud, never through this server — so it works in HTTP mode too. Outward-facing (fetches an external URL into your account) — confirm intent. If the name is already taken, the existing file stays and the new one is stored as \"name (2).ext\"; check the returned name.",
		effect:      additive,
	}, s.UploadFromURL)
}
