# Changelog

All notable changes to this project are documented here. Format loosely follows
[Keep a Changelog](https://keepachangelog.com/); this project uses [SemVer](https://semver.org/).

## [Unreleased]

## [0.7.0] — 2027-01-02

Version 0.6.0 was never published; its changes are part of this one.

### Changed
- **Action needed for local use:** downloads and uploads now work only inside one folder, which you name
  with `--local-dir` or `PCLOUD_MCP_LOCAL_DIR`. Until then these three tools refuse and say how to turn
  them on. Remote (HTTP) mode is not affected.
- The tools that return temporary links now say that pCloud opens them only from the server's own IP
  address. With a remote server, use a public share link to open a file on another device.
- `pcloud_read_file` returns a long text in parts of 64 KiB instead of up to 5 MiB at once, and says how to
  get the next part. `max_bytes` now sets the size of a part (up to 512 KiB), and `offset` continues.
- `serve` refuses unexpected arguments instead of ignoring them and everything after them.
- The README says that this is a community project, not pCloud's own MCP service.
- Internal: tools are declared in one registry, where a single field sets a tool's hints, and depend on
  a `pcloud.API` interface. Tool names are unchanged.
- `pcloud_upload_from_url` no longer replaces a file with the same name. pCloud now fetches into a new
  folder `.pcloud-mcp-…` inside the destination, and the file moves out under a free name. If a step fails,
  the error says whether the file is still there.
- **Copies and uploads no longer overwrite.** pCloud replaces a same-named file by default.
  `pcloud_copy_file` / `pcloud_copy_folder` now send `noover` and fail on a conflict;
  `pcloud_save_text` / `pcloud_upload_file` now send `renameifexists`, so the new file is stored as
  `name (2).ext` and the returned name says so.
- MCP Go SDK `v1.6.1 → v1.9.1` and all indirect modules; `golangci-lint` 2.16.0, `govulncheck`
  1.11.0 (1.1.4 panics on Go 1.27), `gosec` 2.31.0; CI actions `checkout` 7.0.1, `setup-go` 7.1.0,
  `codecov-action` 7.2.0, `golangci-lint-action` 10.0.0.

### Added
- Ready-made builds for Linux, macOS and Windows on the release page, with signed provenance that
  `gh attestation verify` checks.
- `--read-only` (`PCLOUD_MCP_READ_ONLY`) exposes only the 6 tools that change nothing.
- `--folder-id` (`PCLOUD_MCP_FOLDER_ID`) limits the server to one pCloud folder and everything below it.
- Every tool now has a human-readable title.
- Failed tool calls and refused requests (HTTP 401) appear in the log, without file names, paths or tokens.

### Fixed
- In local mode, a stop signal ends running calls and lets them clean up. Before, an interrupted download
  left a `.partial-…` file behind.
- `serve --http ""` is an error instead of starting the local mode. `serve -h` ends with exit code 0.
- Uploading a folder or a named pipe is refused at once instead of failing unclearly or hanging.
- An empty file is listed with size 0. Before, its size was missing.
- Stopping the remote server while a client is connected ends with exit code 0 instead of an error.
- Sessions that a client has abandoned are dropped after 24 hours instead of staying in memory.
- `pcloud-mcp` without arguments starts the server, as documented, instead of crashing.
- `auth` saves the region that it got the token from. If pCloud named the EU only by host name, the US was
  saved and the server could not use the token after that.
- The browser page after sign-in no longer says that the setup is complete before it is.
- `pcloud_read_file` reads UTF-16 text, which Windows programs often write. When it returns a link instead
  of content, it now says why.
- Self-hosting guide: how to let the container read `credentials.json` without opening it to everyone, and
  how to go back to the previous version. `.env` is now ignored by Git and left out of the image build.
- Moving or renaming a file onto a name that is already taken is refused. pCloud silently replaces the
  file that was there. Folders get the same check.
- A call to pCloud no longer hangs forever. It is given up after a minute without a single byte (10 minutes
  for changes). A slow transfer that still moves is never cut off.
- Sharing refuses an expiry date that is unreadable or past and a download limit below 1. A negative limit
  used to be dropped, which created a link without any limit.
- Downloads no longer replace local files: if the name is taken, the download fails and the file stays as
  it was. The name of a downloaded folder gets the same containment as the names inside it.
- A folder download checks all names, their length and local files before it writes anything. If it still fails partway,
  the error says how many files were already saved.
- A download that is cut off because the MCP client closes no longer leaves the incomplete file under its
  final name.
- A downloaded file whose size differs from what pCloud reports is rejected.
- Files with names close to the file system's length limit can be downloaded.
- An answer from pCloud without a result code, or without the promised file, folder or link, is an error.
  Before, an empty answer to a delete was reported as "deleted".
- When a change was sent but no usable answer came back, the error says that it may still have happened.
- `pcloud_read_file` and `pcloud_get_thumbnail` came back to Claude as metadata only (size and type,
  no text or image). Hosts that prefer `structuredContent` ignored the content beside it; these two
  tools no longer send it when they return a file or image inline.
- HTTP mode answered `403 invalid Host header` behind a TLS reverse proxy on the same machine when
  the binary ran outside Docker: the SDK's localhost protection rejected the public host name.
- `pcloud-mcp auth` could close its callback server before the browser received the page, showing a
  connection error instead of the outcome. It now waits for the response to be delivered.
- HTTP mode now shuts down gracefully on `SIGTERM` (`docker stop`, systemd), not only on `SIGINT`.

### Security
- Refused requests (HTTP 401) no longer keep their connection, and idle connections are closed after two
  minutes. Without a token, unfinished requests could hold any number of connections open.
- Requests to the pCloud API no longer follow redirects, which could have sent the token to another host.
- The README example binds the server to `127.0.0.1` instead of every network of the machine.
- Build toolchain `go1.26.4 → go1.27.5`. `govulncheck` reported 22 stdlib advisories reachable
  from this code on 1.26.4 (mostly `net/http` and `crypto/tls`, plus two `os.Root` containment
  escapes: GO-2026-4970 on Unix, GO-2026-6604 on Windows) and none on 1.27.5.
- The Docker build now honours the toolchain pin. The official `golang` image sets
  `GOTOOLCHAIN=local`, so the pin in `go.mod` had no effect there.

## [0.5.1] — 2026-07-07

Quality release: no runtime behavior change. Everything in this release hardens the
project's own safety net — tests, lint gate, CI supply chain, and security docs.

### Added
- Test coverage for the previously untested destructive/organize surface: the
  `createfolder` / `deletefile` / `deletefolderrecursive` / `renamefolder` client methods
  (exact wire params, move-to-root pointer semantics, API-error mapping) and the
  `create_folder` / `delete_file` / `move_folder` MCP handlers, including
  `TestMoveFolder_ToRoot` as the twin of the existing `TestMoveFile_ToRoot` regression test.
- `oauth.Run` is now covered end to end: the success path is driven over the real loopback
  listener with the genuine `state` (the constant-time check is exercised, not bypassed),
  plus cancelled-context, timeout, and port-in-use paths. Package coverage 47% → 87%.
- `golangci-lint` (standard set) as the enforced lint gate in CI and `make lint`,
  replacing the standalone `staticcheck` step (which it includes).

### Changed
- CI actions are pinned to full-length commit SHAs, as required by the repository's
  actions policy (floating tags made every job fail at setup).
- SECURITY.md documents that `pcloud_upload_from_url` is a server-side fetch performed by
  pCloud's infrastructure — the SSRF-shaped surface a prompt-injected model could drive;
  the existing host-confirmation guidance applies.

### Removed
- The Go Report Card badge (the service stopped rendering for this repo); its role is
  superseded by the enforced golangci-lint gate.

## [0.5.0] — 2026-06-12

### Fixed
- **Atomic downloads.** `pcloud_download_file` / `pcloud_download_folder` now stream into an
  exclusive temp file and rename it over the target only after the transfer completes. Previously
  the target was opened with `O_TRUNC` and removed on failure, so a network drop while re-downloading
  over an existing local file destroyed the previous copy. A failed transfer now leaves the old file
  untouched and cleans up only its own temp file.
- **Move to root.** `pcloud_move_file` / `pcloud_move_folder` can now move into the account root:
  `to_folder_id` is optional-by-omission (omit = keep in place), so an explicit `0` reaches the API
  as a real destination instead of being silently dropped by the zero-value sentinel. This matches
  the `copy_*` tools' "0 = root" semantics.

### Changed
- **Streaming uploads.** `pcloud_upload_file` no longer buffers the whole file in memory before
  sending: the multipart body is streamed with an exact `Content-Length`, so uploading a large file
  costs O(1) RAM instead of O(file size).
- `pcloud_upload_file` now validates a model-supplied `name` override with the same single-component
  rule as `pcloud_save_text` (the default — the local file's own base name — is unchanged).
- HTTP bearer auth compares SHA-256 digests of the presented and expected tokens, removing the
  token-length timing signal `subtle.ConstantTimeCompare` alone leaves (it returns early on a
  length mismatch). No behavior change for clients.
- Docs: SECURITY.md and SELF-HOSTING.md now describe the loopback boundary precisely — the
  in-container listener binds `:8080`; the loopback confinement comes from the compose port mapping
  (`127.0.0.1:8080:8080`), not from the container itself.

### Removed
- Dead `Metadata.OrigParentFolderID` field (it documented `trash_list`, removed in 0.4.0).

## [0.4.0] — 2026-06-05

### Removed
- Dropped 12 tools that pCloud does not support over OAuth `access_token` auth, so they could never
  work in this OAuth-only server (every call returned `result 1000 "Log in required"`, or `2076 "no
  permissions"` for the user-share family). The token itself is valid — the remaining 21 tools work —
  but pCloud gates these specific methods behind the legacy `auth` token, a long-standing API
  limitation also seen by other OAuth clients (e.g. rclone's trash/cleanup). Shipping them as live
  tools was misleading. Removed: `pcloud_list_trash`, `pcloud_restore_from_trash` (trash_list /
  trash_restore), `pcloud_list_revisions`, `pcloud_revert_revision`, `pcloud_get_zip_link`,
  `pcloud_list_links` (listpublinks), `pcloud_create_upload_link`, `pcloud_list_upload_links`,
  `pcloud_delete_upload_link`, `pcloud_share_folder_with_user`, `pcloud_list_shares`,
  `pcloud_remove_share`. Public link/sharing that *does* work is unchanged: `pcloud_share_file`,
  `pcloud_share_folder` (create a link) and `pcloud_delete_link` (revoke it) remain.
- Tool surface: 33 → 21 (18 cloud-side over HTTP; 3 local-disk in stdio mode).

### Fixed
- Delete wording corrected across the server instruction, tool descriptions, and docs: deletes move to
  pCloud Trash (recoverable for a plan-dependent window), they do not erase permanently. Locked by
  `TestServerInstructions_DeleteWordingIsAccurate`.

## [0.3.0] — 2026-06-05

### Added
- `pcloud_share_folder_with_user` / `pcloud_list_shares` / `pcloud_remove_share` — share a folder with
  another pCloud user by email (read or read/write via can_create/can_modify/can_delete), list shares
  and pending requests (incoming/outgoing), and revoke access.
- `pcloud_list_revisions` / `pcloud_revert_revision` — list a file's version history and revert to an
  earlier revision (reversible — the current content becomes a new revision).
- `pcloud_get_zip_link` — temporary link to download a folder and its contents as one zip.
- `pcloud_upload_from_url` — have pCloud fetch a remote URL straight into a folder (bytes never pass
  through this server, so it works in HTTP mode).
- `pcloud_get_media_link` — temporary streaming URL for a video or audio file.
- `pcloud_share_folder` — create a public link to a whole folder (not just a file).
- `pcloud_list_upload_links` / `pcloud_delete_upload_link` — list and remove the account's upload links.
- `pcloud_list_links` / `pcloud_delete_link` — list the account's existing public links and revoke one
  by id (the shared file/folder itself is untouched). Gives a direct undo for `share_file`.
- `pcloud_list_trash` / `pcloud_restore_from_trash` — list items in pCloud's Trash (paged; each entry
  shows where it lived before deletion) and restore a file or folder, to its original spot or a chosen
  folder. No permanent-delete tool is exposed, so every deletion stays recoverable.
- `pcloud_account_info` — account email, storage quota and used space, premium status (read-only).
- `pcloud_file_info` — one file's metadata (size, content type, dates) and content hashes
  (sha256/sha1/md5, region-dependent) without downloading it (read-only).
- `pcloud_copy_file` / `pcloud_copy_folder` — copy a file or folder (with contents) into another
  folder, optionally under a new name; the original is left in place.
- `pcloud_read_file` — read a file by `file_id` and return its content inline: text as text, viewable
  images (JPEG/PNG/GIF/WebP) as an image. Oversized files (over `max_bytes`, default 5 MiB, max 10 MiB)
  and non-text/non-image binaries return a temporary download link instead, so a large file never
  overflows the context. Available in both stdio and HTTP modes.
- `pcloud_get_thumbnail` — fetch a small JPEG preview of an image or video by `file_id` and return it
  inline, so the model can see it. Renders to JPEG server-side (works for formats the model can't read
  directly, e.g. BMP), size-bounded (`WIDTHxHEIGHT`, default 256x256, max 1024x1024) and byte-capped.
  Available in both stdio and HTTP modes (it doesn't write local disk). Enables cheap visual
  scanning/identification of photos without pulling full-resolution files.

### Changed
- `pcloud_list_folder` now pages: optional `offset`/`limit` (default 200, max 1000) and returns
  `total`/`has_more`/`next_offset`, so a large folder no longer overflows the client's context.
  Backward-compatible — the defaults leave small-folder behavior unchanged.
- `pcloud_share_file` gains optional `expire_date` / `password` / `max_downloads` and now returns
  `link_id` (revoke via `pcloud_delete_link`). Backward-compatible — the new inputs are optional.

### Security
- Red-team follow-up: documented the expanded prompt-injection surface (`read_file`/`get_thumbnail`
  ingest file content inline, including in HTTP mode) and the outward-facing tools that grant external
  access (`share_*`, `share_folder_with_user`, `create_upload_link`, `upload_from_url`) in SECURITY.md
  "Known limitations". These stay *additive* (not `DestructiveHint` — that would be untruthful), but a
  new regression test (`TestIntegration_OutwardToolsNotHarmless`) locks them as non-`ReadOnlyHint` +
  `OpenWorldHint` so a host can never silently auto-run them as a harmless read.
- Narrowed the OAuth-only guard (`TestOAuthOnly_NoPasswordFlow`): removed the bare `"password"` token
  so pCloud's link-password option (`linkpassword`, used by `share_file`/`share_folder`) no longer
  false-positives. A real username/password login is still blocked — it cannot exist without
  `getauth`/`userauth`/`getdigest`/`passworddigest`, and the guard still trips on `username`. The
  non-vacuous guard test (a planted `getauth?username=…&password=…`) still fails the build.

## [0.2.1] — 2026-06-05

### Security
- Bump pinned build toolchain `go1.26.3 → go1.26.4` for two reachable stdlib advisories:
  GO-2026-5039 (`net/textproto`) and GO-2026-5037 (`crypto/x509`), both reached from the OAuth
  paths.
- Bump indirect dep `golang.org/x/sys` v0.41.0 → v0.44.0 (GO-2026-5024, not reachable). `govulncheck`
  is now fully clean — 0 findings, including required modules.

### Fixed
- `pcloud_list_folder`, `pcloud_save_text`, and other metadata-returning calls failed to decode pCloud
  responses whose `hash` exceeds `math.MaxInt64` (a real, full-range unsigned 64-bit value), aborting the
  whole response. `Metadata.Hash` is now `uint64`. Regression test `TestListFolder_LargeUnsignedHash`
  reproduces the original failure. `delete_*` were unaffected (their responses are decoded envelope-only).

### Changed
- `pcloud_delete_file` / `pcloud_delete_folder` descriptions corrected: pCloud routes deletes to its
  time-limited Trash (plan-dependent recovery window) rather than erasing immediately, so the prior
  "permanently delete … cannot be undone" wording overstated irreversibility. The tools remain flagged
  `DestructiveHint=true`; no behavior change.

## [0.2.0] — 2026-06-01

### Added
- `pcloud_save_text` — write text content straight into a new pCloud file, no local file needed.
- `pcloud_create_upload_link` — create a public, anonymous upload link to collect files into a folder
  (e.g. from a phone or another person). The `save_text` file name is validated through `safepath`.
- **HTTP transport** (`serve --http :addr`) for remote access from Claude.ai web/phone, alongside the
  existing stdio mode. Bearer-token authenticated (constant-time compare, fails closed without a token,
  `ReadHeaderTimeout` set). HTTP mode hides the local-filesystem tools (`download_*`, `upload_file`),
  which would otherwise write to the server's disk.
- `docker-compose.yml` (loopback bind, read-only, non-root, caps dropped) and
  [docs/SELF-HOSTING.md](docs/SELF-HOSTING.md) with nginx / Caddy / Traefik reverse-proxy examples.

### Security
- New `internal/httpserver` package isolates the network boundary: bearer auth, loopback bind, graceful
  shutdown. See SECURITY.md → "HTTP (remote) mode".

## [0.1.0] — 2026-06-01

First release. A hardened, ground-up Go reimplementation of an MCP server for pCloud.

### Added
- 10 MCP tools: list folder; download file/folder; upload file; create folder; move/rename file/folder;
  delete file/folder; share file.
- OAuth 2.0 authorization-code setup (`pcloud-mcp auth`) and stdio MCP server (`pcloud-mcp serve`).
- Single static binary; non-root distroless container; CI with build/vet/test plus
  `govulncheck`/`staticcheck`/`gosec`.

### Security
- **Path traversal closed (two layers).** Remote names are validated by `internal/safepath` after
  decoding (fails closed), and all file I/O runs through an `os.Root` scoped to the destination so the
  kernel refuses any escape, including a symlink planted mid-download (TOCTOU). A folder shared with the
  user named `..` cannot walk a download out of its directory.
- **Clean static analysis.** `gosec`, `staticcheck`, and `go vet` run clean; CI pins all tool versions
  and gates on `gofmt`, `go test -race`, and a non-root `docker build`.
- **Token handling.** Access token sent in POST body (not URL query), stored `0600` via atomic write,
  never printed; redacted in `String()`.
- **OAuth.** Loopback bind (`127.0.0.1`), constant-time 256-bit `state` (CSRF), callback race/DoS
  closed (bogus callbacks don't abort setup), malformed `locationid` no longer crashes.
- **Download URL.** `getfilelink` host/path validated to prevent upstream `host@evil` URL confusion.
- **Supply chain.** Build toolchain pinned to a release with current stdlib fixes; `govulncheck` clean.

[0.4.0]: https://github.com/terraincognita07/pcloud-mcp/releases/tag/v0.4.0
[0.3.0]: https://github.com/terraincognita07/pcloud-mcp/releases/tag/v0.3.0
[0.2.1]: https://github.com/terraincognita07/pcloud-mcp/releases/tag/v0.2.1
[0.2.0]: https://github.com/terraincognita07/pcloud-mcp/releases/tag/v0.2.0
[0.1.0]: https://github.com/terraincognita07/pcloud-mcp/releases/tag/v0.1.0
