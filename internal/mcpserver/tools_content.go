package mcpserver

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// --- get_thumbnail ---

// Thumbnail limits. The size is bounded so a request cannot ask pCloud for a
// huge render, and the fetched bytes are capped so an unexpectedly large body
// cannot blow the response/context budget.
const (
	defaultThumbSize = "256x256"
	minThumbDim      = 16
	maxThumbDim      = 1024
	maxThumbBytes    = 8 << 20 // 8 MiB; real thumbnails are far smaller
)

// GetThumbnailInput selects an image/video and an optional preview size.
type GetThumbnailInput struct {
	FileID int64  `json:"file_id" jsonschema:"pCloud file id of an image or video (from pcloud_list_folder)"`
	Size   string `json:"size,omitempty" jsonschema:"thumbnail size as WIDTHxHEIGHT, e.g. 256x256; default 256x256, each dimension 16..1024"`
}

// ThumbnailOutput is the structured side of a thumbnail (the JPEG itself is the
// tool result's image content).
type ThumbnailOutput struct {
	FileID int64  `json:"file_id"`
	Size   string `json:"size"`
	Bytes  int64  `json:"bytes"`
}

// GetThumbnail returns a small JPEG preview of a file inline.
func (s *Server) GetThumbnail(ctx context.Context, _ *mcp.CallToolRequest, in GetThumbnailInput) (*mcp.CallToolResult, ThumbnailOutput, error) {
	size, err := normalizeThumbSize(in.Size)
	if err != nil {
		return nil, ThumbnailOutput{}, err
	}
	link, err := s.client.GetThumbLink(ctx, in.FileID, size)
	if err != nil {
		return nil, ThumbnailOutput{}, err
	}
	var buf bytes.Buffer
	n, err := s.client.Download(ctx, link, &cappedWriter{w: &buf, max: maxThumbBytes})
	if err != nil {
		return nil, ThumbnailOutput{}, err
	}
	result := &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.ImageContent{Data: buf.Bytes(), MIMEType: "image/jpeg"}},
	}
	return result, ThumbnailOutput{FileID: in.FileID, Size: size, Bytes: n}, nil
}

// normalizeThumbSize validates a "WIDTHxHEIGHT" thumbnail size and returns it in
// canonical form. An empty size defaults to defaultThumbSize.
func normalizeThumbSize(size string) (string, error) {
	if size == "" {
		return defaultThumbSize, nil
	}
	w, h, ok := strings.Cut(size, "x")
	if !ok {
		return "", fmt.Errorf("size %q must be WIDTHxHEIGHT, e.g. 256x256", size)
	}
	wi, err1 := strconv.Atoi(w)
	hi, err2 := strconv.Atoi(h)
	if err1 != nil || err2 != nil || wi < minThumbDim || hi < minThumbDim || wi > maxThumbDim || hi > maxThumbDim {
		return "", fmt.Errorf("size %q out of range; each dimension must be %d..%d", size, minThumbDim, maxThumbDim)
	}
	return strconv.Itoa(wi) + "x" + strconv.Itoa(hi), nil
}

// errCapExceeded is returned by cappedWriter when a body grows past its limit,
// so callers can distinguish "too big" (fall back to a link) from a transfer
// error (surface it).
var errCapExceeded = errors.New("size cap exceeded")

// cappedWriter fails the copy if more than max bytes are written, so an
// unexpectedly large body errors out instead of being silently truncated.
type cappedWriter struct {
	w   *bytes.Buffer
	n   int64
	max int64
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if c.n+int64(len(p)) > c.max {
		return 0, errCapExceeded
	}
	c.n += int64(len(p))
	return c.w.Write(p)
}

// --- read_file ---

// Read limits keep an inline response bounded. Text comes in pages that fit a
// model's context; an image cannot be cut, so a large one comes back as a link.
const (
	maxReadFile     = 10 << 20  // 10 MiB: larger files are not fetched at all
	maxInlineImage  = 5 << 20   // 5 MiB
	defaultTextPage = 64 << 10  // 64 KiB
	maxTextPage     = 512 << 10 // 512 KiB
)

// ReadFileInput selects a file and, for text, the part to return.
type ReadFileInput struct {
	FileID   int64 `json:"file_id" jsonschema:"pCloud file id to read (from pcloud_list_folder)"`
	Offset   int   `json:"offset,omitempty" jsonschema:"for a long text: byte offset to continue from, as given at the end of the previous part; default 0"`
	MaxBytes int   `json:"max_bytes,omitempty" jsonschema:"for a long text: max bytes to return in this part; default 64 KiB, max 512 KiB"`
}

// ReadFileOutput describes how the content came back: text/image inline, or a
// link together with the reason why there is no content.
type ReadFileOutput struct {
	FileID      int64  `json:"file_id"`
	Kind        string `json:"kind"` // "text", "image", or "link"
	ContentType string `json:"content_type,omitempty"`
	Bytes       int64  `json:"bytes,omitempty"`
	Link        string `json:"link,omitempty"`   // set when kind == "link"
	Reason      string `json:"reason,omitempty"` // set when kind == "link"
}

// ReadFile returns a file's content inline (text or image), falling back to a
// temporary download link for oversized or non-renderable files.
func (s *Server) ReadFile(ctx context.Context, _ *mcp.CallToolRequest, in ReadFileInput) (*mcp.CallToolResult, ReadFileOutput, error) {
	link, err := s.client.GetFileLink(ctx, in.FileID, false)
	if err != nil {
		return nil, ReadFileOutput{}, err
	}
	asLink := func(mime string, n int, reason string) (*mcp.CallToolResult, ReadFileOutput, error) {
		return nil, ReadFileOutput{FileID: in.FileID, Kind: "link", ContentType: mime, Bytes: int64(n), Link: link, Reason: reason}, nil
	}

	var buf bytes.Buffer
	if _, err := s.client.Download(ctx, link, &cappedWriter{w: &buf, max: maxReadFile}); err != nil {
		if errors.Is(err, errCapExceeded) {
			return asLink("", 0, "the file is larger than 10 MiB")
		}
		return nil, ReadFileOutput{}, err
	}

	data := buf.Bytes()
	mime, _, _ := strings.Cut(http.DetectContentType(data), ";")
	switch {
	case isInlineImage(mime):
		if len(data) > maxInlineImage {
			return asLink(mime, len(data), "the image is larger than 5 MiB; pcloud_get_thumbnail can show a smaller version")
		}
		res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: data, MIMEType: mime}}}
		return res, ReadFileOutput{FileID: in.FileID, Kind: "image", ContentType: mime, Bytes: int64(len(data))}, nil
	case !strings.HasPrefix(mime, "text/"):
		return asLink(mime, len(data), "the file is neither text nor an image that can be shown")
	}

	text, ok := decodeText(data)
	if !ok {
		return asLink(mime, len(data), "the text is not in UTF-8 or UTF-16 (older files are often in Windows-1251 or similar); it has to be converted before it can be read here")
	}
	page, note, err := textPage(text, in.Offset, in.MaxBytes)
	if err != nil {
		return nil, ReadFileOutput{}, err
	}
	res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: page}}}
	if note != "" {
		res.Content = append(res.Content, &mcp.TextContent{Text: note})
	}
	return res, ReadFileOutput{FileID: in.FileID, Kind: "text", ContentType: mime, Bytes: int64(len(page))}, nil
}

// decodeText returns data as UTF-8 without a byte order mark. UTF-16 is accepted
// only with its mark (Windows writes one); without it the encoding would be a
// guess, and a wrong guess looks like a corrupt file.
func decodeText(data []byte) (string, bool) {
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		order = binary.LittleEndian
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		order = binary.BigEndian
	default:
		data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
		return string(data), utf8.Valid(data)
	}
	data = data[2:]
	if len(data)%2 != 0 {
		return "", false
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = order.Uint16(data[2*i:])
	}
	return string(utf16.Decode(units)), true
}

// textPage returns the part of text that starts at offset and a note telling the
// model where it stands; the note is empty when the page is the whole text. Parts
// never split a character, and consecutive parts join back into the text.
func textPage(text string, offset, limit int) (page, note string, err error) {
	if limit <= 0 {
		limit = defaultTextPage
	}
	limit = min(max(limit, utf8.UTFMax), maxTextPage) // at least one character, or paging would stall
	if offset < 0 || offset > len(text) {
		return "", "", fmt.Errorf("offset %d is outside the text, which has %d bytes", offset, len(text))
	}
	start := charStart(text, offset)
	end := charStart(text, min(start+limit, len(text)))
	if start == 0 && end == len(text) {
		return text, "", nil
	}
	note = fmt.Sprintf("[This is a part of the file: bytes %d to %d of %d.", start, end, len(text))
	if end < len(text) {
		note += fmt.Sprintf(" To continue, call pcloud_read_file again with offset=%d.]", end)
	} else {
		note += " This is the end of the file.]"
	}
	return text[start:end], note, nil
}

// charStart moves i back to the start of the character it falls into.
func charStart(text string, i int) int {
	for i < len(text) && i > 0 && !utf8.RuneStart(text[i]) {
		i--
	}
	return i
}

// isInlineImage reports whether ct is an image format the model can view inline.
func isInlineImage(ct string) bool {
	switch ct {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return true
	}
	return false
}
