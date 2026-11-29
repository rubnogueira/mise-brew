package brewfile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// TestCaskAPI evaluates homebrew-cask casks and compares the result with
// Homebrew's cask API. It runs only when MISEBREW_CASK_TAP (a homebrew-cask
// checkout) and MISEBREW_CASK_JSON (cask.json generated from that commit) are
// set; test/homebrew/run.sh sets them.
// artifactsByKind orders artifacts of the same kind by their JSON. Homebrew
// sorts a cask's artifacts by kind with Ruby's unstable sort, so the order
// among artifacts of one kind in its API depends on Ruby's sort algorithm;
// mise-brew keeps the order the cask declares them in.
func artifactsByKind(v any) any {
	list, ok := v.([]any)
	if !ok {
		return v
	}
	kind := func(a any) string {
		for k := range a.(map[string]any) {
			if k != "target" {
				return k
			}
		}
		return ""
	}
	key := func(a any) string { b, _ := json.Marshal(a); return string(b) }
	// kinds Homebrew sorts as equals (Cask::Artifact::AbstractArtifact#sort_order)
	rank := map[string]string{
		"binary": "bin", "command_wrapper": "bin",
		"bash_completion": "comp", "zsh_completion": "comp", "fish_completion": "comp", "pwsh_completion": "comp",
	}
	for _, k := range strings.Fields(`app app_image suite artifact colorpicker prefpane qlplugin mdimporter
		dictionary font service input_method internet_plugin keyboard_layout audio_unit_plugin vst_plugin
		vst3_plugin screen_saver`) {
		rank[k] = "moved"
	}
	group := func(a any) string {
		if r, ok := rank[kind(a)]; ok {
			return r
		}
		return kind(a)
	}
	out := append([]any(nil), list...)
	for i := 0; i < len(out); {
		j := i
		for j < len(out) && group(out[j]) == group(out[i]) {
			j++
		}
		run := out[i:j]
		sort.Slice(run, func(x, y int) bool { return key(run[x]) < key(run[y]) })
		i = j
	}
	return out
}

// supported: the API lists the platform among the cask's supported ones
// (variations for others are not meaningful).
func supported(list any, tag string) bool {
	l, ok := list.([]any)
	if !ok {
		return true
	}
	for _, e := range l {
		if e == tag {
			return true
		}
	}
	return false
}

func mapsClone(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// macosAllowed: depends_on macos: (as the API records it) admits macOS
// version v; non-macOS platforms always pass.
func macosAllowed(dependsOn any, v string) bool {
	d, _ := dependsOn.(map[string]any)
	req, _ := d["macos"].(map[string]any)
	if v == "" || len(req) == 0 {
		return true
	}
	cmp := func(a, b string) int {
		var x, y float64
		fmt.Sscan(a, &x)
		fmt.Sscan(b, &y)
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return 0
	}
	for op, vs := range req {
		list, _ := vs.([]any)
		for _, e := range list {
			w := fmt.Sprint(e)
			switch op {
			case ">=":
				return cmp(v, w) >= 0
			case "<=":
				return cmp(v, w) <= 0
			case "==":
				if cmp(v, w) == 0 {
					return true
				}
			}
		}
		if op == "==" {
			return false
		}
	}
	return true
}

func TestCaskAPI(t *testing.T) {
	tapDir, apiPath := os.Getenv("MISEBREW_CASK_TAP"), os.Getenv("MISEBREW_CASK_JSON")
	if tapDir == "" || apiPath == "" {
		t.Skip("MISEBREW_CASK_TAP and MISEBREW_CASK_JSON are not set")
	}
	data, err := os.ReadFile(apiPath)
	if err != nil {
		t.Fatal(err)
	}
	var api []map[string]any
	if err := json.Unmarshal(data, &api); err != nil {
		t.Fatal(err)
	}
	only := os.Getenv("MISEBREW_CASK_ONLY")
	fields := strings.Fields(`name desc homepage url url_specs version autobump no_autobump_message
		skip_livecheck sha256 artifacts caveats caveats_rosetta depends_on conflicts_with container rename
		auto_updates deprecated deprecation_date deprecation_reason deprecation_replacement_formula
		deprecation_replacement_cask deprecate_args disabled disable_date disable_reason
		disable_replacement_formula disable_replacement_cask disable_args languages`)
	apiHost := &FormulaPlatform{OS: "macos", Arch: "arm64", MacOSVersion: "27"}
	platforms := []struct {
		tag   string
		plat  *FormulaPlatform
		macos string // the macOS version, for depends_on macos:
	}{
		{"", apiHost, "27"},
		{"x86_64_linux", &FormulaPlatform{OS: "linux", Arch: "x86_64", Host: apiHost}, ""},
		{"arm64_linux", &FormulaPlatform{OS: "linux", Arch: "arm64", Host: apiHost}, ""},
		{"sonoma", &FormulaPlatform{OS: "macos", Arch: "x86_64", MacOSVersion: "14", Host: apiHost}, "14"},
		{"arm64_sequoia", &FormulaPlatform{OS: "macos", Arch: "arm64", MacOSVersion: "15", Host: apiHost}, "15"},
	}
	byField := map[string][]string{}
	failed, total := 0, 0
	for _, base := range api {
		token := base["token"].(string)
		if only != "" && token != only {
			continue
		}
		total++
		path := filepath.Join(tapDir, base["ruby_source_path"].(string))
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		bad := false
		for _, pl := range platforms {
			want := map[string]any{}
			for k, v := range base {
				want[k] = v
			}
			label := token
			if pl.tag != "" {
				label = token + " (" + pl.tag + ")"
				vs, ok := base["variations"].(map[string]any)[pl.tag].(map[string]any)
				if ok {
					for k, v := range vs {
						want[k] = v
					}
				}
			}
			if pl.tag != "" && (!supported(base["supported_platforms"], pl.tag) || !macosAllowed(base["depends_on"], pl.macos)) {
				continue // Homebrew does not describe a cask for platforms it does not support
			}
			got, inc, err := EvalCask(src, FormulaOptions{Name: token, FullName: token, Tap: "homebrew/cask", Path: path, Platform: pl.plat})
			if err != nil || inc {
				byField["(error)"] = append(byField["(error)"], fmt.Sprintf("%s: %v incomplete=%v", label, err, inc))
				bad = true
				continue
			}
			var g map[string]any
			if err := json.Unmarshal([]byte(got), &g); err != nil {
				t.Fatalf("%s: %v\n%s", label, err, got)
			}
			if pl.tag != "" {
				// Homebrew works out variations only for casks with on_*
				// blocks, and skips macOS versions depends_on macos: excludes
				if g["misebrew_on_system_blocks"] != true || !macosAllowed(base["depends_on"], pl.macos) ||
					!supported(base["supported_platforms"], pl.tag) {
					continue
				}
			}
			for _, f := range fields {
				if f == "artifacts" {
					g[f], want[f] = artifactsByKind(g[f]), artifactsByKind(want[f])
				}
				if f == "depends_on" {
					// Homebrew's API serialises `depends_on :linux` as the
					// requirement's inspect output (#<LinuxRequirement:0x...>)
					if d, ok := want[f].(map[string]any); ok {
						if l, ok := d["linux"].(string); ok && strings.HasPrefix(l, "#<LinuxRequirement:") {
							d = mapsClone(d)
							d["linux"] = map[string]any{}
							want[f] = d
						}
					}
				}
				if !reflect.DeepEqual(norm(g[f]), norm(want[f])) {
					gj, _ := json.Marshal(g[f])
					wj, _ := json.Marshal(want[f])
					byField[f] = append(byField[f], fmt.Sprintf("%s:\n      got  %s\n      want %s", label, gj, wj))
					bad = true
				}
			}
		}
		if bad {
			failed++
		}
	}
	keys := make([]string, 0, len(byField))
	for k := range byField {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	show := 3
	if only != "" || os.Getenv("MISEBREW_FORMULA_ALL") != "" {
		show = 100000
	}
	for _, k := range keys {
		v := byField[k]
		t.Logf("%-28s %4d differ, e.g.", k, len(v))
		for _, e := range v[:min(show, len(v))] {
			t.Logf("    %s", e)
		}
	}
	t.Logf("%d of %d casks match Homebrew's API", total-failed, total)
	if failed > 0 {
		t.Fail()
	}
}
