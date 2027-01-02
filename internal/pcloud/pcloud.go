// Package pcloud is a small, dependency-free client for the pCloud HTTP API.
//
// Design choices that differ from a naive client, and why:
//
//   - The access token is sent as a POST body parameter, never in the URL query
//     string. pCloud accepts access_token either way, but a token in a query
//     string leaks into server access logs, proxy logs, and browser history.
//     Keeping it in the body closes that exposure.
//
//   - Every call takes a context.Context and uses http.NewRequestWithContext, so
//     a slow download or a hung API call can be cancelled by the caller (the MCP
//     runtime cancels the context when a tool call is abandoned).
//
//   - The token is never logged. Client.String redacts it so the struct is safe
//     to print in diagnostics.
//
// The package deliberately knows nothing about the local filesystem. Turning a
// remote listing into local files is the job of the download package, which runs
// every path through internal/safepath. Keeping the client filesystem-free makes
// it testable with httptest and keeps the security boundary in one place.
package pcloud

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Region identifies which pCloud data region an account lives in. The region is
// returned as locationid by the OAuth token exchange and fixes which API host
// every subsequent call must use.
type Region int

// The supported pCloud data regions, as reported by the OAuth token exchange's
// locationid. Each fixes the API host every subsequent call must use.
const (
	RegionUS Region = 1 // api.pcloud.com
	RegionEU Region = 2 // eapi.pcloud.com
)

// APIHost returns the API host for the region, defaulting to US for any
// unrecognised value so a malformed locationid fails loudly on a real request
// rather than silently producing an empty host.
func (r Region) APIHost() string {
	if r == RegionEU {
		return "eapi.pcloud.com"
	}
	return "api.pcloud.com"
}

// Client talks to one pCloud account in one region.
type Client struct {
	http   *http.Client // for CDN links
	api    *http.Client // for API calls, which carry the token
	host   string
	token  string
	scheme string // "https" in production; overridable for tests

	readStall, changeStall time.Duration
}

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient overrides the underlying *http.Client (timeouts, transport).
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) { c.http = h }
}

// withBaseURL points the client at an arbitrary host+scheme. It exists for tests
// (httptest gives an http:// URL); production code uses New and stays on https.
func withBaseURL(raw string) Option {
	return func(c *Client) {
		if u, err := url.Parse(raw); err == nil {
			c.scheme = u.Scheme
			c.host = u.Host
		}
	}
}

// New returns a Client for the given OAuth access token and region.
func New(token string, region Region, opts ...Option) *Client {
	c := &Client{
		http:   &http.Client{}, // no overall timeout: see stallGuard
		host:   region.APIHost(),
		token:  token,
		scheme: "https",

		readStall:   defaultReadStall,
		changeStall: defaultChangeStall,
	}
	for _, opt := range opts {
		opt(c)
	}
	c.api = withoutRedirects(c.http)
	return c
}

// withoutRedirects returns a copy of h that hands a redirect back as the answer.
// A 307 or 308 repeats the request body, and with it a secret, at whatever address
// the answer names. The API has no reason to redirect, so it counts as a failure.
func withoutRedirects(h *http.Client) *http.Client {
	strict := *h
	strict.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &strict
}

// String redacts the token so the client is safe to log.
func (c *Client) String() string {
	return fmt.Sprintf("pcloud.Client{host:%s, token:<redacted>}", c.host)
}

// APIError is a non-zero pCloud result code with its message. pCloud signals
// application errors in the JSON body (HTTP status stays 200), so callers must
// inspect this rather than the HTTP status.
type APIError struct {
	Result  int
	Message string
	Method  string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("pcloud %s: result %d: %s", e.Method, e.Result, e.Message)
}

// HTTPStatusError is an HTTP status other than 200. pCloud reports its own errors
// with status 200, so this means trouble on the way or on the server.
type HTTPStatusError int

func (e HTTPStatusError) Error() string { return fmt.Sprintf("http %d", int(e)) }

// envelope is the common header every pCloud JSON response carries. Result is a
// pointer so that a missing code is not mistaken for 0, which means success.
type envelope struct {
	Result *int   `json:"result"`
	Error  string `json:"error"`
}

// readMethods are the API methods that change nothing. Any other method is
// treated as a change, so a method left out here errs on the side of a warning.
var readMethods = map[string]bool{
	"checksumfile": true,
	"getaudiolink": true,
	"getfilelink":  true,
	"getthumblink": true,
	"getvideolink": true,
	"listfolder":   true,
	"userinfo":     true,
}

// ErrOutcomeUnknown marks a failed change that pCloud may have carried out all
// the same, because the request was sent but no usable answer came back.
var ErrOutcomeUnknown = errors.New("the change may still have happened, check pCloud before repeating it")

// noAnswer wraps err, which left method without a usable answer.
func noAnswer(method string, err error) error {
	if readMethods[method] {
		return fmt.Errorf("pcloud %s: %w", method, err)
	}
	return fmt.Errorf("pcloud %s: %w; %w", method, err, ErrOutcomeUnknown)
}

var (
	errNoMetadata = errors.New("no metadata in the answer")
	errNoLink     = errors.New("no link in the answer")
)

// Metadata describes a file or folder as returned by the API. The numeric IDs
// (folder/file/parent) are int64; only the fields the server actually populates
// for a given kind are non-zero (e.g. FileID/Size for files, FolderID/Contents
// for folders). Hash is the deliberate exception — uint64: pCloud returns a
// full-range unsigned 64-bit file hash that routinely exceeds math.MaxInt64, so
// decoding it into int64 fails the whole response (see TestListFolder_LargeUnsignedHash).
type Metadata struct {
	Name           string     `json:"name"`
	Path           string     `json:"path"`
	IsFolder       bool       `json:"isfolder"`
	FolderID       int64      `json:"folderid"`
	FileID         int64      `json:"fileid"`
	ParentFolderID int64      `json:"parentfolderid"`
	Size           int64      `json:"size"`
	ContentType    string     `json:"contenttype"`
	Hash           uint64     `json:"hash"`
	Created        string     `json:"created"`
	Modified       string     `json:"modified"`
	DeletedFileID  int64      `json:"deletedfileid"` // set when a move replaced a file
	Contents       []Metadata `json:"contents"`
}

// call performs a form-encoded POST to /method with the access token in the
// body, then decodes the JSON response into out. It is the single choke point for auth and
// error handling.
func (c *Client) call(ctx context.Context, method string, params url.Values, out interface{}) error {
	if params == nil {
		params = url.Values{}
	}
	params.Set("access_token", c.token)

	endpoint := c.scheme + "://" + c.host + "/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint,
		strings.NewReader(params.Encode()))
	if err != nil {
		return fmt.Errorf("pcloud %s: build request: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	return c.do(req, method, out)
}

// do sends req and decodes the envelope + payload, mapping a non-zero result to
// an *APIError. Shared by call and uploadFile.
func (c *Client) do(req *http.Request, method string, out interface{}) error {
	limit := c.changeStall
	if readMethods[method] {
		limit = c.readStall
	}
	guard := newStallGuard(req.Context(), limit)
	defer guard.stop()
	req = req.WithContext(guard.ctx)
	if req.Body != nil {
		req.Body = guard.watch(req.Body)
	}

	resp, err := c.api.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" { // never reached pCloud
			return fmt.Errorf("pcloud %s: %w", method, guard.explain(err))
		}
		return noAnswer(method, guard.explain(err))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(guard.watch(resp.Body))
	if err != nil {
		return noAnswer(method, fmt.Errorf("read body: %w", guard.explain(err)))
	}
	if resp.StatusCode != http.StatusOK {
		return noAnswer(method, HTTPStatusError(resp.StatusCode))
	}

	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return noAnswer(method, fmt.Errorf("decode envelope: %w", err))
	}
	if env.Result == nil {
		return noAnswer(method, errors.New("no result code in the answer"))
	}
	if *env.Result != 0 {
		return &APIError{Result: *env.Result, Message: env.Error, Method: method}
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return noAnswer(method, fmt.Errorf("decode payload: %w", err))
		}
	}
	return nil
}

// callMetadata is call for the methods that answer with one file or folder. An
// answer without it is an error, never an empty entry with id 0.
func (c *Client) callMetadata(ctx context.Context, method string, params url.Values) (*Metadata, error) {
	var out struct {
		Metadata *Metadata `json:"metadata"`
	}
	if err := c.call(ctx, method, params, &out); err != nil {
		return nil, err
	}
	if out.Metadata == nil {
		return nil, noAnswer(method, errNoMetadata)
	}
	return out.Metadata, nil
}

// callLink is call for the methods that answer with the host and path of a
// temporary CDN link.
func (c *Client) callLink(ctx context.Context, method string, params url.Values) (string, error) {
	var out struct {
		Hosts []string `json:"hosts"`
		Path  string   `json:"path"`
	}
	if err := c.call(ctx, method, params, &out); err != nil {
		return "", err
	}
	if len(out.Hosts) == 0 || out.Path == "" {
		return "", noAnswer(method, errNoLink)
	}
	link, err := buildDownloadURL(out.Hosts[0], out.Path)
	if err != nil {
		return "", fmt.Errorf("pcloud %s: %w", method, err)
	}
	return link, nil
}

// callPubLink is call for the methods that create a public link.
func (c *Client) callPubLink(ctx context.Context, method string, params url.Values) (*PubLinkResult, error) {
	var out PubLinkResult
	if err := c.call(ctx, method, params, &out); err != nil {
		return nil, err
	}
	if out.Link == "" {
		return nil, noAnswer(method, errNoLink)
	}
	return &out, nil
}

// ListFolder returns the metadata for folderID. When recursive is true the whole
// subtree is populated via nested Contents, which is what download uses to walk a
// folder in a single round trip.
func (c *Client) ListFolder(ctx context.Context, folderID int64, recursive bool) (*Metadata, error) {
	params := url.Values{}
	params.Set("folderid", strconv.FormatInt(folderID, 10))
	if recursive {
		params.Set("recursive", "1")
	}
	return c.callMetadata(ctx, "listfolder", params)
}

// StatFolder returns folderID's own metadata, including its parent, without
// listing the files in it.
func (c *Client) StatFolder(ctx context.Context, folderID int64) (*Metadata, error) {
	params := url.Values{}
	params.Set("folderid", strconv.FormatInt(folderID, 10))
	params.Set("nofiles", "1")
	return c.callMetadata(ctx, "listfolder", params)
}

// GetFileLink resolves a direct, time-limited download URL for fileID. forceDl
// asks pCloud to serve the file as an attachment (application/octet-stream),
// which avoids the CDN second-guessing the content type.
func (c *Client) GetFileLink(ctx context.Context, fileID int64, forceDl bool) (string, error) {
	params := url.Values{}
	params.Set("fileid", strconv.FormatInt(fileID, 10))
	if forceDl {
		params.Set("forcedownload", "1")
	}
	return c.callLink(ctx, "getfilelink", params)
}

// GetThumbLink resolves a direct, time-limited URL to a JPEG thumbnail of fileID
// at the requested size ("WIDTHxHEIGHT", e.g. "256x256"). pCloud renders
// thumbnails for image and video files. The host/path come from the API and are
// assembled through the same buildDownloadURL host-confusion guard as
// GetFileLink, so a malicious upstream cannot redirect the fetch off-host.
func (c *Client) GetThumbLink(ctx context.Context, fileID int64, size string) (string, error) {
	params := url.Values{}
	params.Set("fileid", strconv.FormatInt(fileID, 10))
	params.Set("size", size)
	return c.callLink(ctx, "getthumblink", params)
}

// buildDownloadURL safely assembles a CDN download URL from the host and
// pre-encoded path returned by getfilelink. The host and path come from the API
// response, so a compromised or MITM'd upstream could try to redirect the
// download to an attacker host via URL confusion — e.g. a path beginning with
// "@evil.com/" turns "https://"+host+path into "https://host@evil.com/",
// reparsing evil.com as the host and exfiltrating the requested file.
//
// Two structural checks close this without constraining legitimate CDN names:
// the host must be a bare hostname (no separators, userinfo, or query), and the
// path must begin with "/" so it cannot smuggle userinfo or a new authority.
// As a final gate the assembled URL is reparsed and its host must equal the
// input host with no userinfo present.
func buildDownloadURL(host, urlPath string) (string, error) {
	if strings.ContainsAny(host, "/@?#: \t") {
		return "", fmt.Errorf("suspicious host %q", host)
	}
	if !strings.HasPrefix(urlPath, "/") {
		return "", fmt.Errorf("path does not start with '/': %q", urlPath)
	}
	raw := "https://" + host + urlPath
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("unparseable download URL: %w", err)
	}
	if u.Host != host || u.User != nil {
		return "", fmt.Errorf("download URL host mismatch (got %q)", u.Host)
	}
	return raw, nil
}

// Download streams the bytes of a direct file link into w. It is a thin GET on
// the CDN host; the link must come from GetFileLink. The body is copied with the
// caller's context so a cancelled tool call aborts a large transfer promptly.
func (c *Client) Download(ctx context.Context, fileURL string, w io.Writer) (int64, error) {
	guard := newStallGuard(ctx, c.readStall)
	defer guard.stop()
	req, err := http.NewRequestWithContext(guard.ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return 0, fmt.Errorf("pcloud download: build request: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("pcloud download: %w", guard.explain(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("pcloud download: %w", HTTPStatusError(resp.StatusCode))
	}
	n, err := io.Copy(w, guard.watch(resp.Body))
	if err != nil {
		return n, fmt.Errorf("pcloud download: copy: %w", guard.explain(err))
	}
	return n, nil
}

// UploadFile uploads content as filename into folderID. The request is
// multipart/form-data with parameters before the file part, as pCloud requires.
//
// The file bytes are streamed, not buffered: only the multipart framing is
// precomputed in memory and content is read on the fly, so uploading a large
// file does not hold it in RAM. size is the content length in bytes and is used
// to send an exact Content-Length; pass a negative size if it is unknown to
// fall back to chunked transfer encoding.
//
// The supplied filename is sent verbatim as the form field; the caller is
// responsible for it being a sane single name (the MCP layer validates the
// names it accepts from the model).
func (c *Client) UploadFile(ctx context.Context, folderID int64, filename string, content io.Reader, size int64) (*Metadata, error) {
	// Multipart prologue: the parameter fields and the file part's header.
	// Parameters first, then the file part — pCloud parses in order.
	var pre bytes.Buffer
	mw := multipart.NewWriter(&pre)
	for k, v := range map[string]string{
		"access_token": c.token,
		"folderid":     strconv.FormatInt(folderID, 10),
		"nopartial":    "1", // never persist a truncated upload
		// On a name conflict store "name (2).ext"; without this pCloud replaces
		// the existing file. The returned metadata carries the final name.
		"renameifexists": "1",
	} {
		if err := mw.WriteField(k, v); err != nil {
			return nil, fmt.Errorf("pcloud uploadfile: write field %s: %w", k, err)
		}
	}
	if _, err := mw.CreateFormFile("file", filename); err != nil {
		return nil, fmt.Errorf("pcloud uploadfile: create file part: %w", err)
	}
	// pre now ends with the file part's header; content goes next on the wire,
	// and the closing boundary (what multipart.Writer.Close would emit) after it.
	post := "\r\n--" + mw.Boundary() + "--\r\n"
	preLen := int64(pre.Len())

	endpoint := c.scheme + "://" + c.host + "/uploadfile"
	body := io.MultiReader(&pre, content, strings.NewReader(post))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("pcloud uploadfile: build request: %w", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if size >= 0 {
		req.ContentLength = preLen + size + int64(len(post))
	}

	var out struct {
		Metadata []Metadata `json:"metadata"`
	}
	if err := c.do(req, "uploadfile", &out); err != nil {
		return nil, err
	}
	if len(out.Metadata) == 0 {
		return nil, noAnswer("uploadfile", errNoMetadata)
	}
	return &out.Metadata[0], nil
}

// CreateFolder creates name inside parentID and returns the new folder. It fails
// if the folder already exists.
func (c *Client) CreateFolder(ctx context.Context, parentID int64, name string) (*Metadata, error) {
	params := url.Values{}
	params.Set("folderid", strconv.FormatInt(parentID, 10))
	params.Set("name", name)
	return c.callMetadata(ctx, "createfolder", params)
}

// DeleteFile deletes fileID. pCloud routes the delete to its Trash, where
// recovery is time-limited and plan-dependent; the MCP layer gates the call
// behind explicit user intent.
func (c *Client) DeleteFile(ctx context.Context, fileID int64) error {
	params := url.Values{}
	params.Set("fileid", strconv.FormatInt(fileID, 10))
	return c.call(ctx, "deletefile", params, nil)
}

// DeleteFolderRecursive deletes folderID and everything under it and removes
// sharing. pCloud routes the delete to its Trash (time-limited, plan-dependent
// recovery), but the MCP layer must still gate it behind explicit user intent.
func (c *Client) DeleteFolderRecursive(ctx context.Context, folderID int64) error {
	params := url.Values{}
	params.Set("folderid", strconv.FormatInt(folderID, 10))
	return c.call(ctx, "deletefolderrecursive", params, nil)
}

// ErrNameTaken is returned by RenameFile and RenameFolder when the destination
// already holds another item with that name.
var ErrNameTaken = errors.New("name already taken")

// ensureNameFree fails with ErrNameTaken if folderID holds an item called name
// other than self. Names are compared without regard to case: refusing a move
// that would have been harmless is cheaper than replacing a file.
func (c *Client) ensureNameFree(ctx context.Context, folderID int64, name string, self func(Metadata) bool) error {
	dir, err := c.ListFolder(ctx, folderID, false)
	if err != nil {
		return fmt.Errorf("check destination: %w", err)
	}
	for _, item := range dir.Contents {
		if strings.EqualFold(item.Name, name) && !self(item) {
			return fmt.Errorf("%w: %q exists in the destination folder; nothing was changed", ErrNameTaken, item.Name)
		}
	}
	return nil
}

// RenameFile renames and/or moves fileID. toFolderID selects the destination
// folder — 0 is a real destination (the account root) — so it is a pointer:
// pass nil to keep the file in its current folder and only change its name.
//
// pCloud replaces a same-named destination file and, unlike copyfile, offers no
// way to refuse, so the destination is checked first. A file created there in
// the instant between check and move is still replaced; its id then comes back
// in DeletedFileID.
func (c *Client) RenameFile(ctx context.Context, fileID int64, toFolderID *int64, newName string) (*Metadata, error) {
	folder, name := toFolderID, newName
	if folder == nil || name == "" {
		cur, err := c.ChecksumFile(ctx, fileID)
		if err != nil {
			return nil, err
		}
		if folder == nil {
			folder = &cur.Metadata.ParentFolderID
		}
		if name == "" {
			name = cur.Metadata.Name
		}
	}
	self := func(m Metadata) bool { return !m.IsFolder && m.FileID == fileID }
	if err := c.ensureNameFree(ctx, *folder, name, self); err != nil {
		return nil, err
	}

	params := url.Values{}
	params.Set("fileid", strconv.FormatInt(fileID, 10))
	if toFolderID != nil {
		params.Set("tofolderid", strconv.FormatInt(*toFolderID, 10))
	}
	if newName != "" {
		params.Set("toname", newName)
	}
	return c.callMetadata(ctx, "renamefile", params)
}

// RenameFolder renames and/or moves folderID, mirroring RenameFile (nil
// toFolderID = keep in place; 0 = move to the account root), including the check
// for a taken name.
func (c *Client) RenameFolder(ctx context.Context, folderID int64, toFolderID *int64, newName string) (*Metadata, error) {
	folder, name := toFolderID, newName
	if folder == nil || name == "" {
		cur, err := c.StatFolder(ctx, folderID)
		if err != nil {
			return nil, err
		}
		if folder == nil {
			folder = &cur.ParentFolderID
		}
		if name == "" {
			name = cur.Name
		}
	}
	self := func(m Metadata) bool { return m.IsFolder && m.FolderID == folderID }
	if err := c.ensureNameFree(ctx, *folder, name, self); err != nil {
		return nil, err
	}

	params := url.Values{}
	params.Set("folderid", strconv.FormatInt(folderID, 10))
	if toFolderID != nil {
		params.Set("tofolderid", strconv.FormatInt(*toFolderID, 10))
	}
	if newName != "" {
		params.Set("toname", newName)
	}
	return c.callMetadata(ctx, "renamefolder", params)
}

// CopyFile copies fileID into toFolderID (optionally under newName) and returns
// the new file's metadata. The original is left in place. pCloud overwrites a
// same-named target by default; noover makes it fail with result 2004 instead.
func (c *Client) CopyFile(ctx context.Context, fileID, toFolderID int64, newName string) (*Metadata, error) {
	params := url.Values{}
	params.Set("fileid", strconv.FormatInt(fileID, 10))
	params.Set("tofolderid", strconv.FormatInt(toFolderID, 10))
	params.Set("noover", "1")
	if newName != "" {
		params.Set("toname", newName)
	}
	return c.callMetadata(ctx, "copyfile", params)
}

// CopyFolder copies folderID and its contents into toFolderID (optionally under
// newName) and returns the new folder's metadata. The original is left in place.
// As in CopyFile, noover turns a name conflict into an error, not an overwrite.
func (c *Client) CopyFolder(ctx context.Context, folderID, toFolderID int64, newName string) (*Metadata, error) {
	params := url.Values{}
	params.Set("folderid", strconv.FormatInt(folderID, 10))
	params.Set("tofolderid", strconv.FormatInt(toFolderID, 10))
	params.Set("noover", "1")
	if newName != "" {
		params.Set("toname", newName)
	}
	return c.callMetadata(ctx, "copyfolder", params)
}

// UserInfo holds the account fields returned by userinfo.
type UserInfo struct {
	Email         string `json:"email"`
	EmailVerified bool   `json:"emailverified"`
	UserID        int64  `json:"userid"`
	Quota         int64  `json:"quota"`
	UsedQuota     int64  `json:"usedquota"`
	Premium       bool   `json:"premium"`
}

// GetUserInfo returns account information (email, storage quota and usage) for
// the authenticated user.
func (c *Client) GetUserInfo(ctx context.Context) (*UserInfo, error) {
	var out UserInfo
	if err := c.call(ctx, "userinfo", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FileChecksums holds a file's metadata and content hashes from checksumfile.
// Which hashes are populated depends on the account's storage region.
type FileChecksums struct {
	Metadata Metadata
	SHA1     string
	SHA256   string
	MD5      string
}

// ChecksumFile returns metadata and content hashes for fileID without
// downloading it.
func (c *Client) ChecksumFile(ctx context.Context, fileID int64) (*FileChecksums, error) {
	params := url.Values{}
	params.Set("fileid", strconv.FormatInt(fileID, 10))
	var out struct {
		Metadata *Metadata `json:"metadata"`
		SHA1     string    `json:"sha1"`
		SHA256   string    `json:"sha256"`
		MD5      string    `json:"md5"`
	}
	if err := c.call(ctx, "checksumfile", params, &out); err != nil {
		return nil, err
	}
	if out.Metadata == nil {
		return nil, noAnswer("checksumfile", errNoMetadata)
	}
	return &FileChecksums{Metadata: *out.Metadata, SHA1: out.SHA1, SHA256: out.SHA256, MD5: out.MD5}, nil
}

// DeletePubLink deletes the public link with linkID, revoking access through it.
func (c *Client) DeletePubLink(ctx context.Context, linkID int64) error {
	params := url.Values{}
	params.Set("linkid", strconv.FormatInt(linkID, 10))
	return c.call(ctx, "deletepublink", params, nil)
}

// LinkOptions are optional settings for a public link. Zero values mean "not
// set" (no expiry / no limit / no password).
type LinkOptions struct {
	Expire       string // datetime "YYYY-MM-DD HH:MM:SS"; empty = never expires
	MaxDownloads int64
	Password     string
}

func (o LinkOptions) apply(p url.Values) {
	if o.Expire != "" {
		p.Set("expire", o.Expire)
	}
	if o.MaxDownloads > 0 {
		p.Set("maxdownloads", strconv.FormatInt(o.MaxDownloads, 10))
	}
	if o.Password != "" {
		p.Set("linkpassword", o.Password)
	}
}

// PubLinkResult is the outcome of creating a public link: the URL plus the
// linkid that revokes it later.
type PubLinkResult struct {
	Link   string `json:"link"`
	LinkID int64  `json:"linkid"`
}

// GetFilePubLink creates a public share link for fileID. Sharing is an
// outward-facing action; the MCP layer should confirm intent.
func (c *Client) GetFilePubLink(ctx context.Context, fileID int64, opts LinkOptions) (*PubLinkResult, error) {
	params := url.Values{}
	params.Set("fileid", strconv.FormatInt(fileID, 10))
	opts.apply(params)
	return c.callPubLink(ctx, "getfilepublink", params)
}

// GetFolderPubLink creates a public share link for an entire folder. Like
// GetFilePubLink it is outward-facing and should be confirmed.
func (c *Client) GetFolderPubLink(ctx context.Context, folderID int64, opts LinkOptions) (*PubLinkResult, error) {
	params := url.Values{}
	params.Set("folderid", strconv.FormatInt(folderID, 10))
	opts.apply(params)
	return c.callPubLink(ctx, "getfolderpublink", params)
}

// UploadFromURL tells pCloud to fetch remoteURL into folderID — the bytes go
// straight from the source to pCloud, never through this server — and returns the
// resulting file metadata.
//
// pCloud picks the file name and replaces a file that has it already, without an
// option to refuse. So the fetch goes into a new folder inside folderID, and the
// file moves out of it under a free name: "name (2).ext" if need be, as pCloud
// itself does for uploads.
func (c *Client) UploadFromURL(ctx context.Context, remoteURL string, folderID int64) ([]Metadata, error) {
	incoming, err := c.CreateFolder(ctx, folderID, ".pcloud-mcp-"+rand.Text()[:8])
	if err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("url", remoteURL)
	params.Set("folderid", strconv.FormatInt(incoming.FolderID, 10))
	var out struct {
		Metadata []Metadata `json:"metadata"`
	}
	// pCloud's remote-fetch-into-account endpoint is literally named "downloadfile"
	// (it downloads remoteURL into *their* storage); despite the name it is not a
	// download for us — this is the upload-from-URL path.
	err = c.call(ctx, "downloadfile", params, &out)
	if err == nil && len(out.Metadata) == 0 {
		err = noAnswer("downloadfile", errNoMetadata)
	}
	if errors.Is(err, ErrOutcomeUnknown) {
		return nil, fmt.Errorf("%w; the file would be in the folder %q", err, incoming.Name)
	}
	if err != nil {
		c.deleteEmptyFolder(ctx, incoming.FolderID)
		return nil, err
	}

	files := make([]Metadata, 0, len(out.Metadata))
	for _, f := range out.Metadata {
		moved, err := c.moveToFreeName(ctx, f, folderID)
		if err != nil {
			return nil, fmt.Errorf("the file was fetched, but is still in the folder %q: %w", incoming.Name, err)
		}
		files = append(files, *moved)
	}
	c.deleteEmptyFolder(ctx, incoming.FolderID)
	return files, nil
}

// moveToFreeName moves f into folderID, numbering its name if it is taken.
func (c *Client) moveToFreeName(ctx context.Context, f Metadata, folderID int64) (*Metadata, error) {
	dir, err := c.ListFolder(ctx, folderID, false)
	if err != nil {
		return nil, err
	}
	taken := func(name string) bool {
		return slices.ContainsFunc(dir.Contents, func(m Metadata) bool { return strings.EqualFold(m.Name, name) })
	}
	name := f.Name
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if stem == "" { // a name like .profile is all stem
		stem, ext = ext, ""
	}
	for n := 2; taken(name); n++ {
		name = fmt.Sprintf("%s (%d)%s", stem, n, ext)
	}
	return c.RenameFile(ctx, f.FileID, &folderID, name)
}

// deleteEmptyFolder tidies up after UploadFromURL. pCloud refuses it for a folder
// that still holds something, so it cannot lose a file. A failure leaves an empty
// folder behind, which is not worth failing the call for.
func (c *Client) deleteEmptyFolder(ctx context.Context, folderID int64) {
	params := url.Values{}
	params.Set("folderid", strconv.FormatInt(folderID, 10))
	_ = c.call(ctx, "deletefolder", params, nil)
}

// GetStreamLink resolves a time-limited streaming URL for a media file: audio
// true uses getaudiolink, otherwise getvideolink. The host/path go through the
// buildDownloadURL guard.
func (c *Client) GetStreamLink(ctx context.Context, fileID int64, audio bool) (string, error) {
	method := "getvideolink"
	if audio {
		method = "getaudiolink"
	}
	params := url.Values{}
	params.Set("fileid", strconv.FormatInt(fileID, 10))
	return c.callLink(ctx, method, params)
}

// OAuthToken is the result of exchanging an authorization code for an access
// token.
type OAuthToken struct {
	AccessToken string
	UID         int64
}

// ExchangeOAuthCode trades an OAuth authorization code for an access token at
// the given API host (which must match the user's region, as reported by the
// authorize callback's locationid/hostname). The client_secret is sent in the
// POST body, never the URL query, so it cannot leak into server or proxy logs.
//
// It is a package-level function rather than a Client method because there is
// no token yet at this point in the flow. Pass a nil *http.Client to use the
// default.
func ExchangeOAuthCode(ctx context.Context, httpc *http.Client, host, clientID, clientSecret, code string) (*OAuthToken, error) {
	if httpc == nil {
		httpc = http.DefaultClient
	}
	if host == "" || clientID == "" || clientSecret == "" || code == "" {
		return nil, fmt.Errorf("pcloud oauth2_token: missing host, client credentials, or code")
	}
	ctx, cancel := context.WithTimeout(ctx, oauthTimeout)
	defer cancel()
	params := url.Values{}
	params.Set("client_id", clientID)
	params.Set("client_secret", clientSecret)
	params.Set("code", code)

	endpoint := "https://" + host + "/oauth2_token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint,
		strings.NewReader(params.Encode()))
	if err != nil {
		return nil, fmt.Errorf("pcloud oauth2_token: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := withoutRedirects(httpc).Do(req)
	if err != nil {
		return nil, fmt.Errorf("pcloud oauth2_token: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("pcloud oauth2_token: read body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("pcloud oauth2_token: http %d", resp.StatusCode)
	}

	var out struct {
		envelope
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		// pCloud is inconsistent across endpoints about uid vs userid; accept
		// either so the user id is captured wherever it lands.
		UID    int64 `json:"uid"`
		UserID int64 `json:"userid"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("pcloud oauth2_token: decode: %w", err)
	}
	if out.Result != nil && *out.Result != 0 {
		return nil, &APIError{Result: *out.Result, Message: out.Error, Method: "oauth2_token"}
	}
	if out.AccessToken == "" {
		return nil, fmt.Errorf("pcloud oauth2_token: empty access token in response")
	}
	uid := out.UID
	if uid == 0 {
		uid = out.UserID
	}
	return &OAuthToken{AccessToken: out.AccessToken, UID: uid}, nil
}
