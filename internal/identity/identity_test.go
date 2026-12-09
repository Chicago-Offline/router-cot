package identity

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// uuidv4 with our prefix.
var uidRE = regexp.MustCompile(`^router-cot-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestNewShape(t *testing.T) {
	uid, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !uidRE.MatchString(uid) {
		t.Errorf("uid %q does not match %v", uid, uidRE)
	}
	if err := Validate(uid); err != nil {
		t.Errorf("freshly minted uid fails Validate: %v", err)
	}
}

func TestNewIsUnique(t *testing.T) {
	seen := make(map[string]bool, 512)
	for i := 0; i < 512; i++ {
		uid, err := New()
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if seen[uid] {
			t.Fatalf("duplicate uid after %d draws: %s", i, uid)
		}
		seen[uid] = true
	}
}

// The whole point of the package: the same router keeps the same marker.
func TestLoadIsStableAcrossCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "dir", "uid")

	first, err := Load(path)
	if err != nil {
		t.Fatalf("Load (create): %v", err)
	}
	if !uidRE.MatchString(first) {
		t.Fatalf("generated uid %q has wrong shape", first)
	}

	for i := 0; i < 3; i++ {
		again, err := Load(path)
		if err != nil {
			t.Fatalf("Load (reuse %d): %v", i, err)
		}
		if again != first {
			t.Fatalf("uid changed on reload: %q then %q", first, again)
		}
	}
}

func TestLoadCreatesParentDirectories(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "etc", "router-cot", "uid")

	if _, err := Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("uid file not created: %v", err)
	}
}

func TestLoadTrimsTrailingNewline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "uid")
	want := "router-cot-abc"
	if err := os.WriteFile(path, []byte(want+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != want {
		t.Errorf("Load = %q, want %q", got, want)
	}
}

// A corrupt file must be an error, never a silent new identity: regenerating
// would duplicate this node on every operator's map and hide the cause.
func TestLoadRefusesCorruptFileInsteadOfRegenerating(t *testing.T) {
	cases := map[string]string{
		"empty":        "",
		"whitespace":   "   \n",
		"embedded nul": "router-cot-\x00bad",
		"xml quote":    `router-cot-"bad`,
		"xml angle":    "router-cot-<bad>",
		"too long":     "router-cot-" + strings.Repeat("a", maxLen),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "uid")
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			uid, err := Load(path)
			if err == nil {
				t.Fatalf("accepted corrupt uid %q", uid)
			}
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("error %v does not wrap ErrInvalid", err)
			}
			// The bad file must still be there for the operator to see.
			after, rerr := os.ReadFile(path)
			if rerr != nil {
				t.Fatalf("file removed on failure: %v", rerr)
			}
			if string(after) != body {
				t.Errorf("file rewritten on failure: %q", after)
			}
		})
	}
}

func TestResetChangesIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "uid")

	first, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	second, err := Reset(path)
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if second == first {
		t.Fatal("Reset returned the same uid")
	}
	third, err := Load(path)
	if err != nil {
		t.Fatalf("Load after Reset: %v", err)
	}
	if third != second {
		t.Errorf("Reset did not persist: Load = %q, Reset = %q", third, second)
	}
}

// Atomic write: no temp files left behind for the operator to trip over, and
// no window where the uid file exists but is empty.
func TestStoreLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uid")

	for i := 0; i < 5; i++ {
		if _, err := Reset(path); err != nil {
			t.Fatalf("Reset: %v", err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "uid" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("directory contains %v, want just [uid]", names)
	}
}

func TestValidate(t *testing.T) {
	ok := []string{
		"router-cot-0123456789abcdef",
		"ANDROID-deadbeef",
		"a",
		strings.Repeat("a", maxLen),
	}
	for _, uid := range ok {
		if err := Validate(uid); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", uid, err)
		}
	}

	bad := []string{
		"",
		"has space",
		"has\ttab",
		"has\nnewline",
		"bad&amp",
		"bad<tag>",
		`bad"quote`,
		strings.Repeat("a", maxLen+1),
	}
	for _, uid := range bad {
		if err := Validate(uid); err == nil {
			t.Errorf("Validate(%q) = nil, want an error", uid)
		}
	}
}

func TestLoadDefaultsPathWithoutTouchingIt(t *testing.T) {
	// Guard the default constant itself; the package must not quietly
	// point somewhere that does not survive reboot.
	if DefaultPath != "/etc/router-cot/uid" {
		t.Errorf("DefaultPath = %q", DefaultPath)
	}
	if !filepath.IsAbs(DefaultPath) {
		t.Error("DefaultPath must be absolute")
	}
}
