package brewfile

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/eval/*.json from the evaluator's output")

// The .json next to each Brewfile in testdata/eval is the expected result on
// x86_64 Linux. test/homebrew/run.sh evaluates the same Brewfiles with
// Homebrew's own Bundle::Dsl and checks it agrees.
func TestEvalBrewfileGolden(t *testing.T) {
	oldOS, oldArch := hostOS, hostArch
	hostOS, hostArch = "linux", "amd64"
	t.Cleanup(func() { hostOS, hostArch = oldOS, oldArch })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USER", "tester")
	files, _ := filepath.Glob("testdata/eval/*.rb")
	if len(files) == 0 {
		t.Fatal("no testdata")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			got := goldenResult(t, data, f)
			want := strings.TrimSuffix(f, ".rb") + ".json"
			if *update {
				if err := os.WriteFile(want, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			exp, err := os.ReadFile(want)
			if err != nil {
				t.Fatalf("%v (run with -update to create it)", err)
			}
			if strings.TrimSpace(string(exp)) != strings.TrimSpace(string(got)) {
				t.Errorf("result differs from %s:\n got: %s\nwant: %s", want, got, exp)
			}
		})
	}
}

func goldenResult(t *testing.T, data []byte, f string) []byte {
	t.Helper()
	// keep the evaluator's own output out of the test log
	oldOut, oldErr := os.Stdout, os.Stderr
	devnull, _ := os.Open(os.DevNull)
	os.Stdout, os.Stderr = devnull, devnull
	es, caskArgs, inc, err := EvalBrewfile(data, f, filepath.Base(f))
	os.Stdout, os.Stderr = oldOut, oldErr
	devnull.Close()
	type entry struct {
		Kind    string         `json:"kind"`
		Name    string         `json:"name"`
		Args    []string       `json:"args,omitempty"`
		Options map[string]any `json:"options,omitempty"`
	}
	res := struct {
		Entries    []entry        `json:"entries"`
		CaskArgs   map[string]any `json:"cask_args,omitempty"`
		Incomplete bool           `json:"incomplete,omitempty"`
		Error      string         `json:"error,omitempty"`
	}{CaskArgs: caskArgs, Incomplete: inc}
	if err != nil {
		res.Error = err.Error()
	}
	for _, e := range es {
		opts := map[string]any{}
		for k, v := range e.Options {
			if k != "editor" {
				opts[k] = v
			}
		}
		res.Entries = append(res.Entries, entry{e.Kind, e.Name, e.Args, opts})
	}
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func TestEvalBrewfileMacOSVersion(t *testing.T) {
	oldOS, oldArch, oldFn := hostOS, hostArch, macosVersionFn
	hostOS, hostArch = "darwin", "arm64"
	macosVersionFn = func() string { return "14.6.1" }
	t.Cleanup(func() { hostOS, hostArch, macosVersionFn = oldOS, oldArch, oldFn })
	src := `brew "sonoma-plus" if MacOS.version >= :sonoma
brew "not-sequoia" if MacOS.version < :sequoia
brew "exact" if OS::Mac.full_version == "14.6.1" && MacOS.version == "14"
cask "arm" if Hardware::CPU.arm? && OS.mac?
brew "platform" if RUBY_PLATFORM.start_with?("arm64-darwin")
brew "range" if (:ventura..:sonoma).include?(MacOS.version)
`
	es, _, inc, err := EvalBrewfile([]byte(src), "Brewfile", "Brewfile")
	if err != nil || inc {
		t.Fatalf("inc=%v err=%v", inc, err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name)
	}
	if got := strings.Join(names, ","); got != "sonoma-plus,not-sequoia,exact,arm,platform,range" {
		t.Errorf("entries = %s", got)
	}
}

// Whatever a Brewfile contains, evaluating it reports an error or a
// (possibly incomplete) result; it never takes mise-brew down.
func TestEvalBrewfileNeverPanics(t *testing.T) {
	cases := []struct {
		src        string
		incomplete bool
		err        bool
	}{
		{"class Foo; end\nbrew 'a'", false, false},
		{"BEGIN { }\nbrew 'a'", false, true}, // unsupported syntax: the caller falls back
		{"brew 'x' if Mystery.thing?", true, false},
		{"x = Mystery.thing\nbrew x.name, link: x.link?", true, false},
		{"[1,2].each_slice", false, true},
		{"brew [].fetch(3)", false, true},
		{"def m(a) = a * 2\nbrew m('z')", false, false},
		{"h = {}\nh.default_proc = 1", true, false},
		{"case x\nin [a]\nend", false, true},
		{"brew \"#{", false, true},
		{"%w[a b].each(&method(:brew))", false, false},
		{"brew 'x' if ObjectSpace.count_objects.any?", true, false},
		{"loop do\n break\nend\nbrew 'after-loop'", false, false},
		{"yield", false, true},
		{"return\nbrew 'never'", false, false},
		{"brew 1/0", false, true},
		{"x = 1\nx.foo = 2", true, false},
		{"require 'json'\nbrew JSON.parse('[]').to_s", false, false},
		{"require 'yaml'\nbrew YAML.load('[]').to_s", true, false},
		{"while true do end", false, true},
	}
	for _, c := range cases {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("panic for %q: %v", c.src, r)
				}
			}()
			oldErr := os.Stderr
			devnull, _ := os.Open(os.DevNull)
			os.Stderr = devnull
			_, _, inc, err := EvalBrewfile([]byte(c.src), "Brewfile", "Brewfile")
			os.Stderr = oldErr
			devnull.Close()
			if inc != c.incomplete || (err != nil) != c.err {
				t.Errorf("%q: incomplete=%v err=%v", c.src, inc, err)
			}
		}()
	}
}
