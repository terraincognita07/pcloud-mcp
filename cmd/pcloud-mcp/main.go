// Command pcloud-mcp is a hardened Model Context Protocol server for pCloud.
//
// Usage:
//
//	pcloud-mcp auth              # one-time OAuth setup; saves credentials 0600
//	pcloud-mcp serve            # run over stdio (local, for Claude Desktop)
//	pcloud-mcp serve --http :8080   # run over authenticated HTTP (remote)
//
// Either serve form can be limited with --read-only and --folder-id ID, or with
// PCLOUD_MCP_READ_ONLY and PCLOUD_MCP_FOLDER_ID.
//
// The OAuth client id and secret are read from the environment for `auth`:
//
//	PCLOUD_CLIENT_ID, PCLOUD_CLIENT_SECRET
//
// HTTP mode additionally requires a bearer token in PCLOUD_MCP_TOKEN; requests
// must send "Authorization: Bearer <that token>". HTTP mode also hides the
// local-filesystem tools (download_*, upload_file), which would otherwise write
// to the server's disk rather than the user's.
//
// All diagnostics go to stderr; stdout is reserved for the MCP stdio protocol.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terraincognita07/pcloud-mcp/internal/config"
	"github.com/terraincognita07/pcloud-mcp/internal/httpserver"
	"github.com/terraincognita07/pcloud-mcp/internal/localdir"
	"github.com/terraincognita07/pcloud-mcp/internal/mcpserver"
	"github.com/terraincognita07/pcloud-mcp/internal/oauth"
	"github.com/terraincognita07/pcloud-mcp/internal/pcloud"
)

const version = "0.7.0"

func main() {
	cmd, args := "serve", []string(nil)
	if len(os.Args) > 1 {
		cmd, args = os.Args[1], os.Args[2:]
	}

	var err error
	switch cmd {
	case "auth":
		err = runAuth()
	case "serve":
		err = runServe(args)
	case "-h", "--help", "help":
		usage()
		return
	case "-v", "--version", "version":
		fmt.Fprintln(os.Stderr, "pcloud-mcp "+version)
		return
	default:
		usage()
		os.Exit(2)
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `pcloud-mcp `+version+` — hardened MCP server for pCloud

Usage:
  pcloud-mcp auth                 One-time OAuth setup (needs PCLOUD_CLIENT_ID / PCLOUD_CLIENT_SECRET)
  pcloud-mcp serve                Run over stdio (local; for Claude Desktop on this machine)
  pcloud-mcp serve --http 127.0.0.1:8080
                                  Run over authenticated HTTP (remote; needs PCLOUD_MCP_TOKEN)
      --read-only                 Expose only tools that change nothing (or PCLOUD_MCP_READ_ONLY=true)
      --local-dir DIR             The one local folder downloads and uploads may use (or PCLOUD_MCP_LOCAL_DIR=DIR)
      --folder-id ID              Limit the server to one pCloud folder (or PCLOUD_MCP_FOLDER_ID=ID)
  pcloud-mcp version              Print version (also -v, --version)
  pcloud-mcp help                 Show this help (also -h, --help)

Credentials are stored with owner-only permissions under your user config dir.
In HTTP mode, clients must send "Authorization: Bearer $PCLOUD_MCP_TOKEN", and
the local-filesystem tools (download/upload) are hidden.
`)
}

// runAuth performs the OAuth flow and persists the credentials.
func runAuth() error {
	clientID := os.Getenv("PCLOUD_CLIENT_ID")
	clientSecret := os.Getenv("PCLOUD_CLIENT_SECRET")
	if clientID == "" || clientSecret == "" {
		return fmt.Errorf("set PCLOUD_CLIENT_ID and PCLOUD_CLIENT_SECRET (create an app at https://docs.pcloud.com/my_apps/)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	creds, err := oauth.Run(ctx, oauth.Config{ClientID: clientID, ClientSecret: clientSecret})
	if err != nil {
		return err
	}

	path, err := config.DefaultPath()
	if err != nil {
		return err
	}
	if err := config.Save(path, creds); err != nil {
		return err
	}
	// Never print the token. Report only where it was stored and for whom.
	fmt.Fprintf(os.Stderr, "Authorized. Credentials saved to %s (region %d, uid %d).\n", path, creds.Region, creds.UID)
	fmt.Fprintln(os.Stderr, "You can now run: pcloud-mcp serve")
	return nil
}

// runServe loads credentials and serves the MCP tools, over stdio by default or
// over authenticated HTTP when --http is given.
func runServe(args []string) error {
	httpAddr, lim, err := parseServeArgs(args, os.Getenv)
	if err != nil {
		return err
	}

	client, err := loadClient()
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	// `docker stop`, systemd and some MCP hosts send SIGTERM, not SIGINT. Either
	// is a request to finish in order: calls in progress get to clean up.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if httpAddr != "" {
		return serveHTTP(ctx, httpAddr, client, lim, logger)
	}
	return serveStdio(ctx, client, lim, logger)
}

// loadClient reads stored credentials and builds a pCloud client.
func loadClient() (*pcloud.Client, error) {
	path, err := config.DefaultPath()
	if err != nil {
		return nil, err
	}
	creds, err := config.Load(path)
	if err != nil {
		return nil, fmt.Errorf("%w (run `pcloud-mcp auth` first)", err)
	}
	return pcloud.New(creds.AccessToken, pcloud.Region(creds.Region)), nil
}

// serverInstructions is the MCP server-level guidance shown to hosts. The delete
// wording must match reality: deletefile/deletefolderrecursive move items to
// pCloud Trash (recoverable for a plan-dependent window), they do NOT erase
// permanently — claiming otherwise misleads a host into over-warning the user.
// Guarded by TestServerInstructions_DeleteWordingIsAccurate.
const serverInstructions = "Tools for a pCloud account. List, organize, delete, and share files. " +
	"Deleting moves items to pCloud Trash, recoverable for a limited, plan-dependent " +
	"period before permanent purge; do not rely on Trash as a backup."

// newMCPServer builds the MCP server with the tool set that lim allows. remote
// leaves out the tools that use the local disk.
func newMCPServer(client pcloud.API, remote bool, lim limits, logger *slog.Logger) (*mcp.Server, error) {
	client, opts, err := lim.apply(client, remote)
	if err != nil {
		return nil, err
	}
	var local *localdir.Dir
	if lim.localDir != "" && !remote {
		if local, err = localdir.New(lim.localDir); err != nil {
			return nil, err
		}
	}
	opts.Logger = logger
	impl := &mcp.Implementation{Name: "pcloud", Title: "pCloud", Version: version}
	srv := mcp.NewServer(impl, &mcp.ServerOptions{
		Logger:       logger,
		Instructions: lim.instructions(),
	})
	mcpserver.New(client, local).Register(srv, opts)
	logger.Info("access limits", "read_only", lim.readOnly, "folder_id", lim.folderID, "local_dir", lim.localDir)
	return srv, nil
}

// serveStdio runs the full (local) tool set over stdio.
func serveStdio(ctx context.Context, client pcloud.API, lim limits, logger *slog.Logger) error {
	srv, err := newMCPServer(client, false, lim, logger)
	if err != nil {
		return err
	}
	logger.Info("pcloud-mcp serving over stdio", "version", version)
	return runUntilDone(ctx, srv, &mcp.StdioTransport{})
}

// runUntilDone serves one client until it hangs up or ctx ends. Both are the
// normal end. Run returns only after the calls in progress have returned, so a
// download has removed its temporary file by then. The SDK cancels those calls
// when the client hangs up, but not when ctx ends; the middleware does that.
func runUntilDone(ctx context.Context, srv *mcp.Server, t mcp.Transport) error {
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(callCtx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			callCtx, cancel := context.WithCancel(callCtx)
			defer cancel()
			defer context.AfterFunc(ctx, cancel)()
			return next(callCtx, method, req)
		}
	})
	err := srv.Run(ctx, t)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// serveHTTP runs the remote tool set over bearer-authenticated HTTP. The token
// comes from PCLOUD_MCP_TOKEN; httpserver.Serve refuses to start without it.
func serveHTTP(ctx context.Context, addr string, client pcloud.API, lim limits, logger *slog.Logger) error {
	token := os.Getenv("PCLOUD_MCP_TOKEN")
	if token == "" {
		return fmt.Errorf("HTTP mode requires PCLOUD_MCP_TOKEN (a long random secret clients send as a bearer token)")
	}
	srv, err := newMCPServer(client, true, lim, logger)
	if err != nil {
		return err
	}
	return httpserver.Serve(ctx, addr, token, newHTTPHandler(srv, sessionTimeout), logger)
}

// sessionTimeout is long enough that a conversation left open overnight survives.
const sessionTimeout = 24 * time.Hour

// newHTTPHandler wraps srv in the streamable HTTP transport. It must only be
// served behind httpserver's bearer auth.
//
// The SDK's localhost protection answers 403 to any request that arrives on a
// loopback address with a non-localhost Host header. That is exactly what a TLS
// reverse proxy on the same machine sends (the documented deployment), so it is
// turned off here. The attack it guards against, DNS rebinding from a browser
// page, is already closed: such a page cannot supply the bearer token.
//
// A session that sends nothing for idle is dropped: clients rarely say goodbye,
// and each abandoned session keeps its memory. A client that returns later gets
// 404 and, as the MCP specification requires, starts a new session.
func newHTTPHandler(srv *mcp.Server, idle time.Duration) http.Handler {
	return mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true, SessionTimeout: idle},
	)
}
