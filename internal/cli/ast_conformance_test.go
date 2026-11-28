package cli

import (
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestASTConformance compares rbEditor with Homebrew's own Utils::AST on the
// edits the bump commands make, for every formula and cask that
// test/homebrew/ast/reference.rb processed (test/homebrew/run.sh runs both).
// A place where Homebrew's add_stanza writes invalid Ruby (a stanza inside a
// multi-line literal) is not compared: mise-brew keeps the file valid.
func TestASTConformance(t *testing.T) {
	ref := os.Getenv("MISEBREW_AST_REFERENCE")
	if ref == "" {
		t.Skip("MISEBREW_AST_REFERENCE is not set")
	}
	b, err := os.ReadFile(ref)
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Formulae map[string]struct {
			Stable       string   `json:"stable"`
			StableErrors []string `json:"stable_errors"`
			Version      bool     `json:"version"`
			Patch        bool     `json:"patch"`
			Resource     *struct {
				Name   string  `json:"name"`
				OldURL *string `json:"old_url"`
				OldSHA *string `json:"old_sha"`
				Text   string  `json:"text"`
			} `json:"resource"`
			Revision      string `json:"revision"`
			RevisionValid bool   `json:"revision_valid"`
		} `json:"formulae"`
		Casks map[string]struct {
			RootVersion  *string  `json:"root_version"`
			FirstVersion *string  `json:"first_version"`
			FirstSHA     *string  `json:"first_sha"`
			ArmV         bool     `json:"arm_v"`
			IntelAnySHA  bool     `json:"intel_any_sha"`
			MacAnyV      bool     `json:"mac_any_v"`
			NVersion     *int     `json:"n_version"`
			NSHA         *int     `json:"n_sha"`
			Edited       string   `json:"edited"`
			Errors       []string `json:"errors"`
			Split        string   `json:"split"`
		} `json:"casks"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		t.Fatal(err)
	}
	fail := 0
	report := func(path, what string) {
		fail++
		if fail <= 20 {
			t.Errorf("%s: %s differs from Homebrew's Utils::AST", path, what)
		}
	}
	revRe := regexp.MustCompile(`(?m)^  revision (\d+)`)
	for path, r := range data.Formulae {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		a := newRbEditor(string(src))
		errs := []string{}
		try := func(err error) {
			if err != nil {
				errs = append(errs, err.Error())
			}
		}
		try(a.removeStanza("revision"))
		try(a.removeStableStanzas("mirror"))
		try(a.replaceStableStanzaValue("url", "https://example.com/new-1.0.tar.gz"))
		try(a.replaceStableStanzaValue("sha256", strings.Repeat("ab", 32)))
		try(a.replaceStableStanzaHashValue("url", "tag", "v9.9"))
		try(a.replaceStableStanzaHashValue("url", "revision", strings.Repeat("f", 40)))
		try(a.addStableStanzasAfter("url", []string{`mirror "https://m.example/x"`}))
		if v := a.stableStanzaExists("version"); v != r.Version {
			report(path, "stable_stanza?(:version)")
		} else if v {
			try(a.replaceStableStanzaValue("version", "9.9"))
		}
		if a.process() != r.Stable {
			report(path, "the stable-spec edit")
		}
		if strings.Join(errs, "\n") != strings.Join(r.StableErrors, "\n") {
			report(path, "the stable-spec errors")
		}
		if a.containsCall("patch") != r.Patch {
			report(path, "contains_call?(:patch)")
		}
		if rr := r.Resource; rr != nil {
			e := newRbEditor(string(src))
			_ = e.replaceResourceStanzaValue(rr.Name, "url", "https://example.com/r-2.0.tar.gz", rr.OldURL)
			_ = e.replaceResourceStanzaValue(rr.Name, "sha256", strings.Repeat("cd", 32), rr.OldSHA)
			_ = e.replaceResourceStanzaHashValue(rr.Name, "url", "tag", "v2")
			if !e.resourceStanzaExists(rr.Name, "version") {
				if res, err := e.resource(rr.Name); err == nil {
					_ = e.addStanzasAfter("sha256", []string{`version "2.0"`}, res)
				}
			}
			if e.process() != rr.Text {
				report(path, "the resource edit")
			}
		}
		if r.RevisionValid {
			c := newRbEditor(string(src))
			if m := revRe.FindStringSubmatch(string(src)); m != nil {
				n, _ := strconv.Atoi(m[1])
				_ = c.replaceStanza("revision", strconv.Itoa(n+1))
			} else {
				c.addStanza("revision", "1", "")
			}
			if c.process() != r.Revision {
				report(path, "add_stanza/replace_stanza(:revision)")
			}
		}
	}
	val := func(v string, ok bool) *string {
		if !ok {
			return nil
		}
		return &v
	}
	eq := func(a, b *string) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
	eqi := func(a, b *int) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
	for path, r := range data.Casks {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		a := newRbEditor(string(src))
		rv := val(a.caskFirstStanzaValue("version", "root"))
		fv := val(a.caskFirstStanzaValue("version", ""))
		fs := val(a.caskFirstStanzaValue("sha256", ""))
		if !eq(rv, r.RootVersion) || !eq(fv, r.FirstVersion) || !eq(fs, r.FirstSHA) {
			report(path, "first_stanza_value")
		}
		if a.caskStanzaExists("version", "on_arm") != r.ArmV || a.caskStanzaAnywhere("sha256", "on_intel") != r.IntelAnySHA ||
			a.caskStanzaAnywhere("version", "on_macos") != r.MacAnyV {
			report(path, "stanza?/stanza_anywhere?")
		}
		errs := []string{}
		if err := a.caskReplaceFirstStanzaValue("url", "https://example.com/x.dmg"); err != nil {
			errs = append(errs, err.Error())
		}
		var nv, ns *int
		if fv != nil {
			n := a.caskReplaceStanzaValue("version", *fv, "9.9", "")
			nv = &n
		}
		if fs != nil && !strings.HasPrefix(*fs, ":") {
			n := a.caskReplaceStanzaValue("sha256", *fs, strings.Repeat("ab", 32), "")
			ns = &n
		}
		if !eqi(nv, r.NVersion) || !eqi(ns, r.NSHA) {
			report(path, "replace_stanza_value counts")
		}
		if a.process() != r.Edited || strings.Join(errs, "\n") != strings.Join(r.Errors, "\n") {
			report(path, "the cask edit")
		}
		b2 := newRbEditor(string(src))
		if rv != nil {
			b2.caskReplaceRootStanzaWithArchBlocks("version", *rv)
		}
		if b2.process() != r.Split {
			report(path, "replace_root_stanza_with_arch_blocks")
		}
	}
	if fail > 0 {
		t.Errorf("%d differences in %d formulae and %d casks", fail, len(data.Formulae), len(data.Casks))
	}
}
