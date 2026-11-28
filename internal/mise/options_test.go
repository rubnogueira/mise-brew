package mise

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rubnogueira/mise-brew/internal/testutil"
)

func TestSetEntryOptionRoundTrip(t *testing.T) {
	testutil.IsolateMise(t, "")
	cfg := filepath.Join(t.TempDir(), "mise.toml")
	orig := `[bootstrap.packages]
"brew:jq" = "latest" # json
'brew:fd' = { version = "latest", os = ["macos", "linux"] }
"brew:wget" = "latest"

[bootstrap.packages."brew:gh"]
os = ["macos"]
`
	testutil.Write(t, cfg, orig)
	t.Setenv("MISEBREW_CONFIG", cfg)

	for _, k := range []string{"brew:jq", "brew:fd", "brew:gh"} {
		edits, _, err := SetEntryOption(k, "version", "1.7.1_1")
		if err != nil || len(edits) != 1 || !edits[0].Editable {
			t.Fatalf("%s: edits=%+v err=%v", k, edits, err)
		}
	}
	b, _ := os.ReadFile(cfg)
	got := string(b)
	for _, want := range []string{
		`"brew:jq" = "1.7.1_1" # json`,
		`'brew:fd' = { version = "1.7.1_1", os = ["macos", "linux"] }`,
		`"brew:wget" = "latest"`,
		"[bootstrap.packages.\"brew:gh\"]\nversion = \"1.7.1_1\"\nos = [\"macos\"]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}

	for _, k := range []string{"brew:jq", "brew:fd", "brew:gh"} {
		if _, _, err := SetEntryOption(k, "version", "latest"); err != nil {
			t.Fatal(err)
		}
	}
	b, _ = os.ReadFile(cfg)
	got = string(b)
	for _, want := range []string{
		`"brew:jq" = "latest" # json`,
		`'brew:fd' = { os = ["macos", "linux"] }`,
		"[bootstrap.packages.\"brew:gh\"]\nos = [\"macos\"]\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestSetEntryOptionAdoptAndRestore(t *testing.T) {
	testutil.IsolateMise(t, "")
	cfg := filepath.Join(t.TempDir(), "mise.toml")
	orig := "[bootstrap.packages]\n\"brew-cask:firefox\" = \"latest\"\n"
	testutil.Write(t, cfg, orig)
	t.Setenv("MISEBREW_CONFIG", cfg)
	_, restore, err := SetEntryOption("brew-cask:firefox", "adopt", true)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cfg); !strings.Contains(string(b), `"brew-cask:firefox" = { adopt = true }`) {
		t.Fatalf("after adopt:\n%s", b)
	}
	restore()
	if b, _ := os.ReadFile(cfg); string(b) != orig {
		t.Fatalf("after restore:\n%s", b)
	}
}

func TestSetEntryOptionSkipsMultiLine(t *testing.T) {
	testutil.IsolateMise(t, "")
	cfg := filepath.Join(t.TempDir(), "mise.toml")
	orig := "[bootstrap.packages]\n\"brew:jq\" = { os = [\n  \"macos\",\n] }\n"
	testutil.Write(t, cfg, orig)
	t.Setenv("MISEBREW_CONFIG", cfg)
	edits, _, err := SetEntryOption("brew:jq", "version", "1.7.1")
	if err != nil {
		t.Fatal(err)
	}
	if len(edits) == 0 || edits[0].Editable {
		t.Fatalf("multi-line entry must be reported as not editable: %+v", edits)
	}
	if b, _ := os.ReadFile(cfg); string(b) != orig {
		t.Fatalf("multi-line entry was edited:\n%s", b)
	}
}
