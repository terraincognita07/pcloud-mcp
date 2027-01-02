# Security Policy

## Reporting a vulnerability

Please report security issues privately via GitHub's
[private vulnerability reporting](https://github.com/terraincognita07/pcloud-mcp/security/advisories/new)
rather than a public issue. I aim to acknowledge within a few days. There is no bounty — this is a
personal open-source project — but credit is given in the advisory unless you prefer otherwise.

## Why this exists

An MCP server for cloud storage is unusually sensitive: the host LLM is handed both a full-access cloud
token and local filesystem access, and **file/folder names returned by the pCloud API are
attacker-influenced** — a folder shared with the user may legitimately be named `..`. The hardening
below is the point of the project, not an afterthought.

## Hardening (with the attack each closes)

| Area | Guarantee | Attack closed |
|------|-----------|---------------|
| Path containment | Two independent layers: `internal/safepath` validates every remote name (no `..`, separators, NUL, reserved names) **after** decoding and fails closed, and all file I/O runs through an `os.Root` scoped to the destination so the **kernel** refuses any escape — including a symlink planted mid-download (TOCTOU). | Path traversal via a shared folder named `..` → arbitrary file overwrite (`~/.ssh/authorized_keys`, `~/.bashrc`). |
| Local folder | The tools that use the local disk work only below the folder the user names in `--local-dir`, through an `os.Root`, for reading and writing. Without it they refuse. | An injected instruction uploading `~/.ssh` or writing into an autostart folder. |
| Token in transit | Access token sent in the POST body, never the URL query. | Token leakage into server/proxy access logs and browser history. |
| Redirects | Requests to the pCloud API, and the code exchange at sign-in, do not follow redirects. | A redirect answer sending the token or the app secret to another host. |
| Token at rest | Credentials file is `0600`, written atomically (temp + rename). | Local disclosure / half-written file races. |
| Token in output | Token never printed to stdout; redacted in `String()` methods. | Leakage via terminal scrollback, screenshots, shell history. |
| Log | Failed calls are logged by tool and kind of failure, refused requests by count, at most once a minute. Error texts and the tokens sent are left out. | File names, links or a mistyped secret ending up in the log; filling the disk from outside. |
| OAuth bind | Callback server binds `127.0.0.1`, not `0.0.0.0`. | Other hosts on the LAN reaching/racing the callback. |
| OAuth state | Random 256-bit `state`, constant-time compared; required on callback. | OAuth CSRF (RFC 6749 §10.12) — binding the attacker's account. |
| OAuth callback race | A callback without the correct state is rejected over HTTP but does **not** abort setup; only the genuine state completes the flow. | Local process racing the browser to repeatedly kill setup (local DoS). |
| OAuth robustness | Malformed `locationid` falls back to US instead of crashing the handler. | Handler crash on a non-numeric `locationid`. |
| Download URL | `getfilelink` host+path validated structurally and the assembled URL's host re-checked. | Compromised/MITM upstream redirecting a download via `host@evil.com` URL confusion. |
| Destructive ops | `delete_file` / `delete_folder` carry MCP `DestructiveHint`; recursion is explicit. | Silent destructive calls the host can't warn about. |
| Read-only mode (optional) | `--read-only` registers only tools that change nothing. The same field sets a tool's hint and its availability, and a forgotten field counts as destructive. | An injected instruction deleting, overwriting, or sharing data. |
| Folder limit (optional) | `--folder-id` traces every file and folder id through its parents before use and refuses anything outside the folder, or anything it cannot verify. | An injected instruction reaching the rest of the account. |
| Auth model | OAuth only — no username/password flow. | A password sent as a URL query parameter leaks into logs and history. |
| Supply chain | Build toolchain pinned to a release with current stdlib fixes; `govulncheck` is clean and gated in CI. | Known reachable stdlib CVEs. |

Each row has a regression test that reproduces the original attack (see `*_test.go`).

## Known limitations (by design / host responsibility)

These are not bugs in this server; they are properties of the MCP trust model. Documented so operators
can reason about them:

- **Prompt injection via file content.** If the agent reads a file containing instructions and then
  acts on them, that is the *host's* trust boundary. This server validates *paths and arguments*, not
  file *content*. This surface exists in **HTTP (remote) mode too**: `pcloud_read_file` and
  `pcloud_get_thumbnail` return file content/previews inline, so a maliciously-named or maliciously-
  authored shared file can carry instructions into the model even when the local-disk tools are hidden.
- **Outward-facing tools grant external access.** `pcloud_share_file`, `pcloud_share_folder` and
  `pcloud_upload_from_url` are *additive* (so they are not marked `DestructiveHint` — that would be
  untruthful) yet they expose data or open a path to people outside your account: a public
  `share_folder` link to sensitive data is a quiet, persistent exfiltration. Injection (above) plus an
  ungated outward call is a real chain. These tools advertise `OpenWorldHint` and say "confirm intent"
  in their descriptions — **keep host confirmation enabled for sharing, not only for delete.**
  Note also that `pcloud_upload_from_url` is a server-side fetch: the URL is retrieved by **pCloud's**
  infrastructure (the bytes never pass through this server or your machine), so a prompt-injected
  model could direct pCloud to fetch an arbitrary URL into your account. The same host-confirmation
  advice applies.
- **The host approves tool calls.** Destructive and outward-facing tools are annotated, but enforcing
  "ask the user before deleting or sharing" lives in the MCP host (e.g. Claude's permission prompt),
  not here. If you do not need those tools, `--read-only` removes them.
- **Token scope.** A pCloud OAuth token is full-account. Treat the credentials file as a secret; revoke
  the app authorization in pCloud settings to invalidate it. `--read-only` and `--folder-id` limit what
  this server does, not what the token can do: whoever reads the credentials file has the whole account.
- **Folder limit details.** A folder found inside the limit is trusted for 30 seconds, so one moved out
  by another pCloud app stays reachable that long. Links created earlier keep working.
  Read-only mode still returns temporary download and streaming links for files it can read.
- **No per-file size cap.** A download mirrors whatever the remote tree contains; a hostile share could
  be large. Run with a destination on a volume you can afford, or review the listing first via
  `pcloud_list_folder`.

## HTTP (remote) mode

`serve --http` exposes the server to the network, so it adds attack surface that
stdio does not. Controls:

- **Bearer token required.** Every request must carry `Authorization: Bearer
  <PCLOUD_MCP_TOKEN>`; it is compared in constant time, missing/wrong returns
  `401`, and the server **refuses to start without a token** (fails closed). Use
  a long random secret (`openssl rand -hex 32`).
- **Loopback exposure + TLS proxy.** Inside the container the listener binds
  `:8080`; what keeps it off the network is the compose file's port mapping
  (`127.0.0.1:8080:8080`), so only the reverse proxy on the same host can reach
  it, and HTTPS is terminated there. If you run the image without that compose
  file, do not publish the port to all interfaces (`-p 8080:8080`) — keep the
  mapping loopback-only yourself.
- **Reduced tool set.** Local-filesystem tools (`download_*`, `upload_file`) are
  hidden in HTTP mode so a remote request cannot read or write the server's disk.
- **Host header.** The MCP SDK's localhost-only `Host` check is off, because a
  TLS proxy on the same machine legitimately forwards the public host name over
  loopback. DNS rebinding, which that check targets, is closed by the bearer
  token: a web page cannot supply it.
- **Held connections.** Headers must arrive within 10 seconds, and a refused request loses its connection
  at once, so nobody without the token can hold connections open with slow or unfinished requests. The
  number of simultaneous connections is not limited; the reverse proxy is the place for that.

Known limitations: the bearer token is a single shared secret (rotate by changing
the env var and restarting; revoke pCloud access from your account's app
settings). Do not place a human-login gateway (Authelia/OAuth2-Proxy) in front of
the MCP route — Claude cannot complete a login form, and the bearer token is the
access control. OAuth 2.1 (multi-user) can be layered on later without changing
the tools.

## Auditing it yourself

The minimum gate, also enforced in CI (alongside `golangci-lint` and `gosec`):

```
go test ./... && go vet ./... && go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```
