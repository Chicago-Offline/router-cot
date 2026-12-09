// Package identity provides the node's stable CoT UID.
//
// SPEC §7: the UID must be randomly generated once and then survive reboots.
// ATAK keys a marker by UID, so a UID that changes on every boot litters the
// map with duplicate stale markers, and a UID shared between two routers makes
// them fight over one marker. Both failures are worse than no marker.
package identity

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// DefaultPath is where the UID lives on OpenWrt.
//
// /etc is on the overlay, so this survives reboot. It does NOT automatically
// survive sysupgrade: the package must list this path in its conffiles (or
// /lib/upgrade/keep.d) for "keep settings" to retain it. See packaging.
const DefaultPath = "/etc/router-cot/uid"

// Prefix marks a UID as ours at a glance in an ATAK contact list or a packet
// capture. It is cosmetic; the randomness after it is what matters.
const Prefix = "router-cot-"

// maxLen bounds what we will accept from the file. A UID is an opaque string
// in CoT, but something megabytes long is a corrupt file, not a UID.
const maxLen = 128

// ErrInvalid reports a stored UID that we refuse to use.
var ErrInvalid = errors.New("identity: stored UID is not usable")

// Load returns the UID at path, generating and persisting one if absent.
//
// It is deliberately not "repair on read": a file that exists but holds
// something unusable is an error, not an excuse to mint a new identity. A
// silently regenerated UID would duplicate the node on every operator's map,
// and the cause (a half-written file, a bad hand-edit) would go unnoticed.
// Use Reset for the deliberate version.
func Load(path string) (string, error) {
	if path == "" {
		path = DefaultPath
	}

	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		uid := strings.TrimSpace(string(b))
		if verr := Validate(uid); verr != nil {
			return "", fmt.Errorf("%s: %w", path, verr)
		}
		return uid, nil
	case errors.Is(err, fs.ErrNotExist):
		// fall through to generation
	default:
		return "", fmt.Errorf("identity: read %s: %w", path, err)
	}

	uid, err := New()
	if err != nil {
		return "", err
	}
	if err := store(path, uid); err != nil {
		return "", err
	}
	return uid, nil
}

// Reset generates a new UID and overwrites any existing one.
//
// This is the only way to change a node's identity, and it is an explicit
// operator action because every ATAK client that has seen the old UID will
// keep showing that marker until it goes stale.
func Reset(path string) (string, error) {
	if path == "" {
		path = DefaultPath
	}
	uid, err := New()
	if err != nil {
		return "", err
	}
	if err := store(path, uid); err != nil {
		return "", err
	}
	return uid, nil
}

// New mints a UID: Prefix followed by an RFC 4122 version 4 UUID.
//
// The randomness comes from crypto/rand and nowhere else. Deriving a UID from
// a MAC address, hostname or the GNSS receiver's serial was considered and
// rejected: the bench u-blox reports an empty iSerial, hostnames collide
// across identically flashed routers, and a MAC-derived UID broadcasts a
// hardware address to everyone on the mesh.
func New() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Refuse rather than fall back to a weak source. A predictable
		// UID is a collision waiting to happen.
		return "", fmt.Errorf("identity: no entropy: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%s%x-%x-%x-%x-%x", Prefix, b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// Validate reports whether a UID is safe to put in a CoT event.
//
// CoT treats uid as an opaque string, so this is about our own hygiene:
// non-empty, bounded, and free of whitespace or control characters that would
// corrupt an XML attribute or make two UIDs that look identical compare
// unequal.
func Validate(uid string) error {
	if uid == "" {
		return fmt.Errorf("%w: empty", ErrInvalid)
	}
	if len(uid) > maxLen {
		return fmt.Errorf("%w: %d bytes exceeds %d", ErrInvalid, len(uid), maxLen)
	}
	for i, r := range uid {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: control character at byte %d", ErrInvalid, i)
		}
		if r == ' ' || r == '\t' {
			return fmt.Errorf("%w: whitespace at byte %d", ErrInvalid, i)
		}
		if r == '<' || r == '>' || r == '&' || r == '"' {
			return fmt.Errorf("%w: XML metacharacter %q at byte %d", ErrInvalid, r, i)
		}
	}
	return nil
}

// store writes the UID atomically.
//
// Write-then-rename matters here specifically because routers lose power
// without warning. A torn write would leave a truncated UID that Load then
// refuses, which is recoverable; a partially-overwritten file that still
// parses would be a silent identity change, which is not.
func store(path, uid string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("identity: create %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".uid-*")
	if err != nil {
		return fmt.Errorf("identity: temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename succeeds

	if _, err := tmp.WriteString(uid + "\n"); err != nil {
		tmp.Close()
		return fmt.Errorf("identity: write %s: %w", tmpName, err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return fmt.Errorf("identity: chmod %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("identity: sync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("identity: close %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("identity: rename to %s: %w", path, err)
	}

	// Flush the directory entry too. Without this the rename itself can be
	// lost on an unclean power cut, which on a router is the normal way to
	// turn it off.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
