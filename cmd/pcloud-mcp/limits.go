package main

import (
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/terraincognita07/pcloud-mcp/internal/mcpserver"
	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
	"github.com/terraincognita07/pcloud-mcp/internal/scope"
)

// Environment equivalents of the limit flags, for container deployments.
const (
	envReadOnly = "PCLOUD_MCP_READ_ONLY"
	envFolderID = "PCLOUD_MCP_FOLDER_ID"
	envLocalDir = "PCLOUD_MCP_LOCAL_DIR"
)

// limits is what the operator allows this server to do. The zero value is the
// whole account with every tool, but no access to local files.
type limits struct {
	readOnly bool
	folderID int64  // 0 = the whole account
	localDir string // "" = no local files
}

// parseServeArgs reads the serve flags and the limits. An explicit flag wins
// over the environment. A limit that cannot be parsed is an error rather than
// "no limit": a typo must not open the account the operator meant to close.
func parseServeArgs(args []string, getenv func(string) string) (httpAddr string, lim limits, err error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("http", "", "serve over authenticated HTTP on this address (e.g. 127.0.0.1:8080); requires PCLOUD_MCP_TOKEN")
	readOnly := fs.Bool("read-only", false, "expose only tools that change nothing (env "+envReadOnly+")")
	folderID := fs.String("folder-id", "", "limit the server to this pCloud folder and everything below it (env "+envFolderID+")")
	localDir := fs.String("local-dir", "", "the only local folder downloads and uploads may use, in local mode (env "+envLocalDir+")")
	if err := fs.Parse(args); err != nil {
		return "", limits{}, err
	}
	// A leftover word means the flags after it were never read: in
	// "serve --read-only false --folder-id 5" the folder limit would be lost.
	if fs.NArg() > 0 {
		return "", limits{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	// An empty variable in a start script must not turn a remote server into a
	// local one without a word.
	if set["http"] && *addr == "" {
		return "", limits{}, fmt.Errorf("--http needs an address, e.g. 127.0.0.1:8080")
	}

	lim.readOnly = *readOnly
	if v := strings.TrimSpace(getenv(envReadOnly)); !set["read-only"] && v != "" {
		if lim.readOnly, err = strconv.ParseBool(v); err != nil {
			return "", limits{}, fmt.Errorf("%s must be true or false, got %q", envReadOnly, v)
		}
	}

	if lim.localDir = *localDir; !set["local-dir"] {
		lim.localDir = getenv(envLocalDir)
	}

	source, raw := "--folder-id", *folderID
	if !set["folder-id"] {
		source, raw = envFolderID, strings.TrimSpace(getenv(envFolderID))
		if raw == "" {
			return *addr, lim, nil
		}
	}
	lim.folderID, err = strconv.ParseInt(raw, 10, 64)
	if err != nil || lim.folderID <= 0 {
		return "", limits{}, fmt.Errorf("%s must be a positive pCloud folder id, got %q", source, raw)
	}
	return *addr, lim, nil
}

// apply turns the limits into the client the tools use and the tool set they
// form. Both come from here so that a folder limit cannot be half-applied.
func (l limits) apply(client pcloud.API, remote bool) (pcloud.API, mcpserver.Options, error) {
	opts := mcpserver.Options{Remote: remote, ReadOnly: l.readOnly, Confined: l.folderID != 0}
	if l.folderID == 0 {
		return client, opts, nil
	}
	confined, err := scope.New(client, l.folderID)
	if err != nil {
		return nil, mcpserver.Options{}, err
	}
	return confined, opts, nil
}

// instructions extends the server guidance with the limits in force, so the
// model explains a missing tool instead of hunting for a way around it.
func (l limits) instructions() string {
	s := serverInstructions
	if l.readOnly {
		s += " This server is read-only: nothing in the account can be changed through it."
	}
	if l.folderID != 0 {
		s += " This server is limited to one folder: folder id 0 means that folder, not the account root, " +
			"and anything outside it is refused."
	}
	return s
}
