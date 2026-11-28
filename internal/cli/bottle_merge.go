package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew bottle --merge [--write]`: the bottle JSON files of one or more
// `brew bottle --json` runs become the formula's bottle block, printed or
// written into the formula file (and committed).

// macosVersionOfTag is the MacOSVersion a tag names, "" for other tags.
func macosVersionOfTag(tag string) string {
	t := strings.TrimPrefix(tag, "arm64_")
	if t == "catalina" {
		return "10.15"
	}
	for _, c := range []string{"golden_gate", "tahoe", "sequoia", "sonoma", "ventura", "monterey", "big_sur"} {
		if c == t {
			return strconv.Itoa(homebrew.MacosMajorFor(c))
		}
	}
	return ""
}

// sortBottleTags is BottleSpecification#checksums' order: arm64 macOS,
// then Intel macOS (newest first), then arm64 Linux, then the rest.
func sortBottleTags(cs []bottleChecksum) {
	key := func(tag string) string {
		arm := strings.HasPrefix(tag, "arm64_")
		if v := macosVersionOfTag(tag); v != "" {
			return map[bool]string{true: "3", false: "2"}[arm] + "." + v + "_" + tag
		}
		return map[bool]string{true: "1", false: "0"}[arm] + "." + tag
	}
	sort.SliceStable(cs, func(i, j int) bool { return key(cs[i].tag) > key(cs[j].tag) })
}

func deepMerge(dst, src map[string]any) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				dst[k] = deepMerge(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
	return dst
}

func dig(m map[string]any, keys ...string) any {
	var v any = m
	for _, k := range keys {
		mm, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = mm[k]
	}
	return v
}

var bottleBlockLineRe = regexp.MustCompile(`(?ms)^  bottle do\n.*?^  end\n`)

// formulaComponentOrder is FORMULA_COMPONENT_PRECEDENCE_LIST up to bottle:
// the stanzas a new bottle block goes after.
var beforeBottle = []string{"include", "desc", "homepage", "url", "mirror", "version", "sha256", "license",
	"revision", "version_scheme", "compatibility_version", "head", "stable", "livecheck", "no_autobump!"}

// addBottleBlock is FormulaAST#add_bottle_block: after the last stanza that
// comes before bottle, and the comments directly after it.
func addBottleBlock(src, block string) string { return addStanzaAfter(src, beforeBottle, "\n"+block) }

// addStanzaAfter is FormulaAST#add_stanza: text goes after the last of the
// stanzas (in FORMULA_COMPONENT_PRECEDENCE_LIST order) that precede it.
func addStanzaAfter(src string, before []string, block string) string {
	lines := strings.SplitAfter(src, "\n")
	classLine := -1
	for i, l := range lines {
		if regexp.MustCompile(`^class \S+ < Formula`).MatchString(l) {
			classLine = i
			break
		}
	}
	if classLine < 0 {
		return src
	}
	insertAfter := classLine
	stanzaRe := regexp.MustCompile(`^  ([a-z_!]+)\b`)
	for i := classLine + 1; i < len(lines); i++ {
		l := lines[i]
		if strings.HasPrefix(l, "end") {
			break
		}
		m := stanzaRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if !contains(before, m[1]) {
			break
		}
		end := i
		if strings.HasSuffix(strings.TrimRight(l, "\n"), " do") || strings.Contains(l, " do |") {
			for j := i + 1; j < len(lines); j++ {
				if strings.HasPrefix(lines[j], "  end") {
					end = j
					break
				}
			}
		} else {
			// continued arguments (a trailing comma or backslash)
			for end+1 < len(lines) && regexp.MustCompile(`[,\\]\s*$`).MatchString(lines[end]) {
				end++
			}
		}
		insertAfter = end
		i = end
	}
	for insertAfter+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[insertAfter+1]), "#") {
		insertAfter++
	}
	var out strings.Builder
	for i, l := range lines {
		out.WriteString(l)
		if i == insertAfter {
			out.WriteString(block)
		}
	}
	return out.String()
}

func bottleMerge(o Opts) {
	merged := map[string]any{}
	for _, file := range o.Pos {
		b, err := os.ReadFile(file)
		if err != nil {
			ui.Odie("%v", err)
		}
		var j map[string]any
		if err := json.Unmarshal(b, &j); err != nil {
			ui.Odie("%s: %v", file, err)
		}
		for _, v := range j {
			fh, _ := v.(map[string]any)
			bh, _ := fh["bottle"].(map[string]any)
			if bh == nil {
				continue
			}
			cellar := bh["cellar"]
			delete(bh, "cellar")
			tags, _ := bh["tags"].(map[string]any)
			for _, t := range tags {
				if tm, ok := t.(map[string]any); ok && tm["cellar"] == nil {
					tm["cellar"] = cellar
				}
			}
		}
		merged = deepMerge(merged, j)
	}
	names := make([]string, 0, len(merged))
	for n := range merged {
		names = append(names, n)
	}
	sort.Strings(names)
	using, _ := o.Val("root-url-using")
	for _, name := range names {
		h, _ := merged[name].(map[string]any)
		ui.Ohai("%s", name)
		rootURL, _ := dig(h, "bottle", "root_url").(string)
		rebuildF, _ := dig(h, "bottle", "rebuild").(float64)
		rebuild := int(rebuildF)
		relPath, _ := dig(h, "formula", "path").(string)
		pkgVersion, _ := dig(h, "formula", "pkg_version").(string)
		short := name[strings.LastIndex(name, "/")+1:]
		path := filepath.Join(paths.BrewRepository(), filepath.FromSlash(relPath))
		contents, err := os.ReadFile(path)
		local := err == nil
		var cur *homebrew.Formula
		if !local {
			cur = homebrew.LookupFormula(name)
			if cur == nil {
				ui.Odie("No available formula with the name \"%s\".", name)
			}
			src, err := formulaSource(cur)
			if err != nil {
				ui.Odie("%v", err)
			}
			path = src
			if contents, err = os.ReadFile(src); err != nil {
				ui.Odie("%v", err)
			}
		}
		tap := "homebrew/core"
		if strings.Count(name, "/") == 2 {
			tap = name[:strings.LastIndex(name, "/")]
		}
		old := evalHistoric(tap, short, relPath, contents)
		if old == nil {
			old = &homebrew.Formula{}
		}
		oldPkgVersion := old.PkgVersion()
		if up := upstreamFormula(old); up != nil && up != old {
			oldPkgVersion = up.PkgVersion()
		}
		oldRoot := oldRootURL(old)
		oldMatches := pkgVersion == oldPkgVersion && rootURL == oldRoot && len(old.Bottle.Stable.Files) > 0
		tags, _ := dig(h, "bottle", "tags").(map[string]any)
		tagNames := make([]string, 0, len(tags))
		for t := range tags {
			tagNames = append(tagNames, t)
		}
		sort.Strings(tagNames)
		uniq := map[string]bool{}
		anyPadded := false
		for _, t := range tagNames {
			th, _ := tags[t].(map[string]any)
			uniq[fmt.Sprint(th["cellar"])+"-"+fmt.Sprint(th["sha256"])] = true
			if dig(th, "tab", "padded_prefix") == true {
				anyPadded = true
			}
		}
		allBottle := !o.Has("no-all-checks") && (!oldMatches || rebuild != old.Bottle.Stable.Rebuild) &&
			len(tagNames) > 1 && !anyPadded && len(uniq) == 1
		spec := bottleSpec{rootURL: rootURL, rebuild: rebuild}
		for _, t := range tagNames {
			th, _ := tags[t].(map[string]any)
			cellar := fmt.Sprint(th["cellar"])
			if cellar == "any" || cellar == "any_skip_relocation" {
				cellar = ":" + cellar
			}
			tag := t
			if allBottle {
				tag = "all"
			}
			spec.checksums = append(spec.checksums, bottleChecksum{cellar, tag, fmt.Sprint(th["sha256"])})
			if allBottle {
				break
			}
		}
		if !o.Has("write") {
			sortBottleTags(spec.checksums)
			fmt.Print(bottleOutput(spec, using))
			continue
		}
		noChanges := false
		if !o.Has("no-all-checks") && oldMatches && rebuild != old.Bottle.Stable.Rebuild {
			noChanges = true
			for _, c := range spec.checksums {
				of, ok := old.Bottle.Stable.Files[c.tag]
				ocellar := of.Cellar
				if ocellar == "any" || ocellar == "any_skip_relocation" {
					ocellar = ":" + ocellar
				}
				if !ok || ocellar != c.cellar || of.SHA256 != c.digest {
					noChanges = false
				}
			}
		}
		var allDone bool
		for _, t := range tagNames {
			th, _ := tags[t].(map[string]any)
			file, jsonFile, _ := bottleFilename(short, pkgVersion, t, rebuild)
			if allBottle && !allDone {
				allDone = true
				allFile, allJSON, allURL := bottleFilename(short, pkgVersion, "all", rebuild)
				all := map[string]any{}
				for k, v := range th {
					all[k] = v
				}
				all["filename"], all["local_filename"] = allURL, allFile
				cellar := all["cellar"]
				delete(all, "cellar")
				sboms := map[string]any{}
				for _, tt := range tagNames {
					if s := dig(tags[tt].(map[string]any), "sbom"); s != nil {
						sboms[tt] = s
					}
				}
				if len(sboms) > 0 {
					all["sbom"] = map[string]any{"tags": sboms}
				}
				fh := map[string]any{}
				for k, v := range h {
					fh[k] = v
				}
				bh := map[string]any{}
				for k, v := range h["bottle"].(map[string]any) {
					bh[k] = v
				}
				bh["cellar"], bh["tags"] = cellar, map[string]any{"all": all}
				fh["bottle"] = bh
				if ui.Verbose {
					fmt.Printf("Copying %s to %s\n", file, allFile)
				}
				if b, err := os.ReadFile(file); err == nil {
					_ = os.WriteFile(allFile, b, 0o644)
				}
				out, _ := json.MarshalIndent(map[string]any{name: fh}, "", "  ")
				_ = os.Remove(allJSON)
				_ = os.WriteFile(allJSON, out, 0o644)
			}
			if allBottle || noChanges {
				if ui.Verbose {
					fmt.Printf("Removing %s and %s\n", file, jsonFile)
				}
				_ = os.Remove(file)
				_ = os.Remove(jsonFile)
			}
		}
		if noChanges {
			continue
		}
		if !local {
			ui.Odie("%s is not in a local tap, so its formula file can't be written. Clone the tap into %s first.", name, homebrew.LocalTapPath(tap))
		}
		src := string(contents)
		hasBlock := bottleBlockLineRe.MatchString(src)
		if hasBlock && o.Has("keep-old") {
			// old checksums stay, unless they changed (merge_bottle_spec)
			var mism []string
			if oldRoot != rootURL {
				mism = append(mism, fmt.Sprintf("root_url: old: %q, new: %q", oldRoot, rootURL))
			}
			if old.Bottle.Stable.Rebuild != rebuild {
				mism = append(mism, fmt.Sprintf("rebuild: old: %q, new: %q", strconv.Itoa(old.Bottle.Stable.Rebuild), strconv.Itoa(rebuild)))
			}
			for t, of := range old.Bottle.Stable.Files {
				nv, ok := tags[t].(map[string]any)
				switch {
				case ok && fmt.Sprint(nv["sha256"]) != of.SHA256:
					mism = append(mism, fmt.Sprintf("sha256 %s: old: %q, new: %q", t, of.SHA256, nv["sha256"]))
				case ok && fmt.Sprint(nv["cellar"]) != of.Cellar:
					mism = append(mism, fmt.Sprintf("cellar %s: old: %q, new: %q", t, of.Cellar, nv["cellar"]))
				default:
					c := of.Cellar
					if c == "any" || c == "any_skip_relocation" {
						c = ":" + c
					}
					dup := false
					for _, e := range spec.checksums {
						if e.tag == t {
							dup = true
						}
					}
					if !dup {
						spec.checksums = append(spec.checksums, bottleChecksum{c, t, of.SHA256})
					}
				}
			}
			if len(mism) > 0 {
				ui.Odie("`--keep-old` was passed but there are changes in:\n%s", strings.Join(mism, "\n"))
			}
		}
		sortBottleTags(spec.checksums)
		block := bottleOutput(spec, using)
		fmt.Print(block)
		if hasBlock {
			src = bottleBlockLineRe.ReplaceAllLiteralString(src, block)
		} else {
			src = addBottleBlock(src, block)
		}
		if err := writeKeepingMode(path, []byte(src)); err != nil {
			ui.Odie("%v", err)
		}
		if o.Has("no-commit") {
			continue
		}
		action := map[bool]string{true: "update", false: "add"}[hasBlock]
		cmd := exec.Command("git", "commit", "--no-edit", "--verbose",
			fmt.Sprintf("--message=%s: %s %s bottle.", short, action, pkgVersion), "--", path)
		cmd.Dir, cmd.Env = filepath.Dir(path), gitNameEmailEnv()
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			os.Stderr.Write(out.Bytes())
			ui.Odie("Failure while executing; `git commit` exited with %d.", exitCode(err))
		}
		os.Stdout.Write(out.Bytes())
	}
}
