package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
)

func TestTrustStore(t *testing.T) {
	t.Setenv("HOMEBREW_NO_REQUIRE_TAP_TRUST", "")
	os.Unsetenv("HOMEBREW_NO_REQUIRE_TAP_TRUST")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := homebrew.RequireTrusted("formula", "someone/tools", "foo", "info", []string{"info", "someone/tools/foo"}); err == nil ||
		!strings.Contains(err.Error(), "Refusing to load formula someone/tools/foo from untrusted tap someone/tools.") {
		t.Fatalf("untrusted formula loaded: %v", err)
	}
	// named fully qualified on install, it may load
	if err := homebrew.RequireTrusted("formula", "someone/tools", "foo", "install", []string{"install", "someone/tools/foo"}); err != nil {
		t.Fatalf("install of a named formula refused: %v", err)
	}
	if added, err := homebrew.Trust("formula", "someone/tools/foo"); !added || err != nil {
		t.Fatalf("trust: %v %v", added, err)
	}
	if added, _ := homebrew.Trust("formula", "Someone/Tools/Foo"); added {
		t.Fatal("trusted twice")
	}
	if err := homebrew.RequireTrusted("formula", "someone/tools", "foo", "info", nil); err != nil {
		t.Fatalf("trusted formula refused: %v", err)
	}
	if err := homebrew.RequireTrusted("formula", "someone/tools", "bar", "info", nil); err == nil {
		t.Fatal("trusting one formula trusted the tap")
	}
	if _, err := homebrew.Trust("tap", "someone/tools"); err != nil {
		t.Fatal(err)
	}
	if err := homebrew.RequireTrusted("cask", "someone/tools", "bar", "info", nil); err != nil {
		t.Fatalf("trusted tap's cask refused: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(homebrew.UserConfigHome(), "trust.json"))
	if err != nil || string(b) != "{\n  \"trustedformulae\": [\n    \"someone/tools/foo\"\n  ],\n  \"trustedtaps\": [\n    \"someone/tools\"\n  ]\n}\n" {
		t.Fatalf("trust.json:\n%s (%v)", b, err)
	}
	if fi, _ := os.Stat(filepath.Join(homebrew.UserConfigHome(), "trust.json")); fi.Mode().Perm() != 0o600 {
		t.Errorf("trust.json mode %v", fi.Mode().Perm())
	}
	if removed, _ := homebrew.Untrust("tap", "someone/tools"); !removed {
		t.Fatal("untrust")
	}
	if removed, _ := homebrew.Untrust("formula", "someone/tools/foo"); !removed {
		t.Fatal("untrust formula")
	}
	if _, err := os.Stat(filepath.Join(homebrew.UserConfigHome(), "trust.json")); !os.IsNotExist(err) {
		t.Fatal("an empty store should be removed")
	}
	if !homebrew.TrustedTap("homebrew/cask") {
		t.Fatal("official taps are trusted")
	}
}
