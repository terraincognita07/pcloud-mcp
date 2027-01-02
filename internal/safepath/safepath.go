// Package safepath decides whether an untrusted name, such as one returned by the
// pCloud API, may become the name of a local file or folder. It is the first of
// two barriers: every remote name must pass SafeName before it is used, and the
// writing itself goes through an os.Root, which the operating system confines
// (see package download).
//
// The threat it closes is path traversal via remote metadata. pCloud allows a
// folder or file to be named "..", and an attacker who shares such a structure
// can, in a naive client, walk the download out of its intended directory and
// overwrite arbitrary files (~/.ssh/authorized_keys, ~/.bashrc, cron entries).
// A name may also smuggle a separator that only appears after URL-decoding
// (".."+"%2F"+".."), so validation MUST run on the final, already-decoded name.
package safepath

import (
	"errors"
	"fmt"
	"strings"
)

// ErrUnsafeName is returned when a name is not a plain, separator-free,
// non-traversal name.
var ErrUnsafeName = errors.New("unsafe path component")

// reservedWindowsNames are device names the Windows filesystem treats specially
// regardless of extension (CON, CON.txt, ...). They are rejected on every OS so
// that a downloaded tree stays portable and a Windows client is never tricked.
var reservedWindowsNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {},
	"COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {},
	"LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SafeName validates that name is a single, benign path component: a real file
// or folder name with no separators, no traversal token, no NUL or control
// bytes, and no Windows-reserved form. On success it returns name unchanged.
//
// It deliberately does not "clean" the input — silently rewriting "../x" to "x"
// would hide an attack. A bad name is an error the caller must surface.
func SafeName(name string) (string, error) {
	switch name {
	case "":
		return "", fmt.Errorf("%w: empty", ErrUnsafeName)
	case ".", "..":
		return "", fmt.Errorf("%w: %q is a traversal token", ErrUnsafeName, name)
	}
	// Any separator (either platform) means this is not a single component.
	if strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("%w: %q contains a path separator", ErrUnsafeName, name)
	}
	for _, r := range name {
		switch {
		case r == 0:
			return "", fmt.Errorf("%w: %q contains NUL", ErrUnsafeName, name)
		case r < 0x20:
			return "", fmt.Errorf("%w: %q contains a control character", ErrUnsafeName, name)
		case r == ':':
			// Drive letters ("C:") and NTFS alternate data streams ("x:y").
			return "", fmt.Errorf("%w: %q contains a colon", ErrUnsafeName, name)
		}
	}
	// Windows silently strips trailing dots and spaces, so "evil." can collide
	// with "evil" and "   " can vanish entirely. Forbid those forms outright.
	if strings.TrimRight(name, ". ") != name {
		return "", fmt.Errorf("%w: %q has a trailing dot or space", ErrUnsafeName, name)
	}
	// Reserved device names, case-insensitive, with or without an extension.
	stem := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		stem = name[:i]
	}
	if _, bad := reservedWindowsNames[strings.ToUpper(stem)]; bad {
		return "", fmt.Errorf("%w: %q is a reserved device name", ErrUnsafeName, name)
	}
	return name, nil
}
