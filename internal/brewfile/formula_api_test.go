package brewfile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// TestFormulaAPI evaluates homebrew-core formulae and compares the result
// with Homebrew's formula API. It runs only when MISEBREW_CORE_TAP (a
// homebrew-core checkout) and MISEBREW_FORMULA_JSON (formula.json generated
// from that commit) are set; test/homebrew/run.sh sets them.
func TestFormulaAPI(t *testing.T) {
	tapDir, apiPath := os.Getenv("MISEBREW_CORE_TAP"), os.Getenv("MISEBREW_FORMULA_JSON")
	if tapDir == "" || apiPath == "" {
		t.Skip("MISEBREW_CORE_TAP and MISEBREW_FORMULA_JSON are not set")
	}
	data, err := os.ReadFile(apiPath)
	if err != nil {
		t.Fatal(err)
	}
	var api []map[string]any
	if err := json.Unmarshal(data, &api); err != nil {
		t.Fatal(err)
	}
	only := os.Getenv("MISEBREW_FORMULA_ONLY")
	fields := strings.Fields(`desc license homepage versions urls revision version_scheme compatibility_version
		bottle pour_bottle_only_if keg_only keg_only_reason options build_dependencies dependencies
		test_dependencies recommended_dependencies optional_dependencies no_linkage_dependencies
		uses_from_macos uses_from_macos_bounds requirements conflicts_with conflicts_with_reasons
		link_overwrite caveats deprecated deprecation_date deprecation_reason deprecation_replacement_formula
		deprecation_replacement_cask deprecate_args disabled disable_date disable_reason
		disable_replacement_formula disable_replacement_cask disable_args post_install_steps post_install_defined service head_dependencies
		patches autobump no_autobump_message skip_livecheck`)
	// The API's top level is arm64 macOS 27; variations hold what differs
	// on other platforms.
	apiHost := &FormulaPlatform{OS: "macos", Arch: "arm64", MacOSVersion: "27"}
	platforms := []struct {
		tag  string
		plat *FormulaPlatform
	}{
		{"", &FormulaPlatform{OS: "macos", Arch: "arm64", MacOSVersion: "27"}},
		{"x86_64_linux", &FormulaPlatform{OS: "linux", Arch: "x86_64", Host: apiHost}},
		{"arm64_linux", &FormulaPlatform{OS: "linux", Arch: "arm64", Host: apiHost}},
		{"sonoma", &FormulaPlatform{OS: "macos", Arch: "x86_64", MacOSVersion: "14", Host: apiHost}},
	}
	if p := os.Getenv("MISEBREW_FORMULA_PLATFORM"); p != "" {
		for _, pl := range platforms {
			if pl.tag == p || (p == "base" && pl.tag == "") {
				platforms = platforms[:0]
				platforms = append(platforms, pl)
				break
			}
		}
	}
	versions := map[string]string{}
	for _, f := range api {
		if v, ok := f["versions"].(map[string]any)["stable"].(string); ok {
			versions[f["name"].(string)] = v
		}
	}
	lookup := func(n string) string { return versions[n] }
	byField := map[string][]string{}
	failed, total := 0, 0
	for _, base := range api {
		name := base["name"].(string)
		if only != "" && !slices.Contains(strings.Split(only, ","), name) {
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
			label := name
			if pl.tag != "" {
				label = name + " (" + pl.tag + ")"
				if vs, ok := base["variations"].(map[string]any)[pl.tag].(map[string]any); ok {
					for k, v := range vs {
						want[k] = v
					}
				}
			}
			got, inc, err := EvalFormula(src, FormulaOptions{Name: name, FullName: name, Tap: "homebrew/core", Path: path, Platform: pl.plat, FormulaVersion: lookup})
			if err != nil || inc {
				byField["(error)"] = append(byField["(error)"], fmt.Sprintf("%s: %v incomplete=%v", label, err, inc))
				bad = true
				continue
			}
			var g map[string]any
			if err := json.Unmarshal([]byte(got), &g); err != nil {
				t.Fatalf("%s: %v\n%s", label, err, got)
			}
			// Homebrew only works out variations for formulae with on_*
			// blocks or clang_build_version checks; for the rest every
			// platform gets the macOS description
			if pl.tag != "" && g["misebrew_on_system_blocks"] != true && !strings.Contains(string(src), "clang_build_version") {
				continue
			}
			var baseGot map[string]any
			for _, f := range fields {
				if f == "patches" && pl.tag != "" && patchVariationQuirks[name] {
					continue
				}
				// A key a platform's hash lacks is not recorded in the API's
				// variations, so that platform inherits the base value
				// (head_dependencies, present only when the head spec differs).
				if _, has := g[f]; !has && pl.tag != "" && f == "head_dependencies" {
					if baseGot == nil {
						bj, _, _ := EvalFormula(src, FormulaOptions{Name: name, FullName: name, Tap: "homebrew/core", Path: path, Platform: platforms[0].plat, FormulaVersion: lookup})
						_ = json.Unmarshal([]byte(bj), &baseGot)
					}
					g[f] = baseGot[f]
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
	if os.Getenv("MISEBREW_FORMULA_ALL") != "" {
		show = 100000
	}
	if only != "" {
		show = 1000
	}
	for _, k := range keys {
		v := byField[k]
		t.Logf("%-28s %4d differ, e.g.", k, len(v))
		for _, e := range v[:min(show, len(v))] {
			t.Logf("    %s", e)
		}
	}
	t.Logf("%d of %d formulae match Homebrew's API", total-failed, total)
	if failed > 0 {
		t.Fail()
	}
}

// patchVariationQuirks are formulae whose patch list in the API's Linux or
// older-macOS variations is not what evaluating the formula for that
// platform gives: Homebrew generates the variations on macOS and some patch
// blocks there (inside `stable do`, or patches with on_* inside) keep their
// macOS evaluation. Evaluating on the real platform, as mise-brew does, is
// what Homebrew itself does when it runs there.
var patchVariationQuirks = map[string]bool{
	"ctags": true, "dnstracer": true, "dvd+rw-tools": true, "dynomite": true, "freeimage": true,
	"openmotif": true,
}

// norm makes JSON values comparable: nil and empty collections are equal.
func norm(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 {
			return nil
		}
		out := map[string]any{}
		for k, e := range x {
			out[k] = norm(e)
		}
		return out
	case []any:
		if len(x) == 0 {
			return nil
		}
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = norm(e)
		}
		return out
	}
	return v
}
