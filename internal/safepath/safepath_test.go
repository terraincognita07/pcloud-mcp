package safepath

import (
	"errors"
	"testing"
)

func TestSafeName_Valid(t *testing.T) {
	valid := []string{
		"report.pdf",
		"My Backup",
		"file.tar.gz",
		"scom1",         // not reserved, just starts like COM1
		"naïve-Ünïcödé", // non-ASCII is fine
		"a.b.c",
		"%2F-looks-encoded-but-is-literal", // a real name may contain a percent
	}
	for _, name := range valid {
		if got, err := SafeName(name); err != nil || got != name {
			t.Errorf("SafeName(%q) = %q, %v; want %q, nil", name, got, err, name)
		}
	}
}

func TestSafeName_Rejected(t *testing.T) {
	bad := []string{
		"",
		".",
		"..",
		"a/b",           // unix separator
		`a\b`,           // windows separator
		"/etc/passwd",   // absolute-ish, separators
		`C:\Windows`,    // drive letter (colon) + separator
		"stream:name",   // NTFS alternate data stream
		"trailing.",     // trailing dot (Windows strips it)
		"trailing ",     // trailing space (Windows strips it)
		"   ",           // only spaces
		"...",           // collapses to empty after trim
		"with\x00nul",   // NUL byte
		"with\tcontrol", // control character
		"CON",           // reserved device name
		"con.txt",       // reserved, with extension, lower-case
		"NUL",
		"LpT9.log", // reserved, mixed case
	}
	for _, name := range bad {
		if _, err := SafeName(name); err == nil {
			t.Errorf("SafeName(%q) = nil error; want rejection", name)
		}
	}
}

// TestSafeName_DecodedSeparatorIsCaught: a name must be validated in its final,
// decoded form. A decoded separator is refused, while the still-encoded literal
// is a legitimate single name.
func TestSafeName_DecodedSeparatorIsCaught(t *testing.T) {
	if _, err := SafeName("etc/passwd"); err == nil {
		t.Error("decoded separator accepted")
	}
	if _, err := SafeName("etc%2Fpasswd"); err != nil {
		t.Errorf("literal %%2F refused: %v", err)
	}
}

func TestSafeName_ErrorIsTyped(t *testing.T) {
	_, err := SafeName("..")
	if err == nil || !errors.Is(err, ErrUnsafeName) {
		t.Errorf("expected ErrUnsafeName-wrapped error, got %v", err)
	}
}
