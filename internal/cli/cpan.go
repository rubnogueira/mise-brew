package cli

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew update-perl-resources` (utils/cpan.rb).

const metacpanPrefix = "https://cpan.metacpan.org/authors/id/"

var cpanArchiveRe = regexp.MustCompile(`^(.+)-([0-9.v]+)\.(?:tar\.gz|tgz)$`)

func latestCPANInfo(name string) []string {
	b, err := homebrew.HttpGet("https://fastapi.metacpan.org/v1/download_url/"+name, "")
	if err != nil {
		return nil
	}
	var j struct {
		DownloadURL string `json:"download_url"`
		Checksum    string `json:"checksum_sha256"`
		Version     any    `json:"version"`
	}
	if json.Unmarshal(b, &j) != nil || j.DownloadURL == "" || j.Checksum == "" {
		return nil
	}
	v := ""
	if j.Version != nil {
		v = fmt.Sprint(j.Version)
	}
	return []string{name, j.DownloadURL, j.Checksum, v}
}

func updatePerlResources(f *homebrew.Formula, printOnly, quiet, ignoreErrors bool) {
	path := formulaFileForEdit(f, !printOnly)
	d := describeFormulaFile(f, path)
	var all, cpan []fdResource
	if d.Stable != nil {
		all = d.Stable.Resources
	}
	var nonCPAN, livecheck []string
	for _, r := range all {
		if strings.HasPrefix(r.URL, metacpanPrefix) {
			cpan = append(cpan, r)
			if r.Livecheck {
				livecheck = append(livecheck, r.Name)
			}
		} else {
			nonCPAN = append(nonCPAN, r.Name)
		}
	}
	if len(cpan) == 0 {
		ui.Odie("%q has no CPAN resources to update.", f.Name)
	}
	if !printOnly {
		sort.Strings(nonCPAN)
		sort.Strings(livecheck)
		if len(nonCPAN) > 0 {
			ui.Odie("%q contains non-CPAN resources: %s\nPlease update the resources manually.", f.Name, strings.Join(nonCPAN, ", "))
		}
		if len(livecheck) > 0 {
			ui.Odie("%q contains CPAN resources with livecheck blocks: %s\nPlease update the resources manually.", f.Name, strings.Join(livecheck, ", "))
		}
	}
	show := !printOnly && !quiet
	if show {
		ui.Ohai("Found %d CPAN resources to update", len(cpan))
	}
	var blocks, errs strings.Builder
	updated := 0
	for _, r := range cpan {
		if show {
			ui.Ohai("Checking %q for updates...", r.Name)
		}
		info := latestCPANInfo(r.Name)
		if info == nil {
			if ignoreErrors {
				fmt.Fprintf(&errs, "  # RESOURCE-ERROR: Unable to resolve %q\n", r.Name)
				continue
			}
			ui.Odie("Unable to resolve %q", r.Name)
		}
		cur := ""
		if m := cpanArchiveRe.FindStringSubmatch(filepath.Base(r.URL)); m != nil {
			cur = m[2]
		}
		if cur != "" && info[3] != "" && cur != info[3] {
			if show {
				ui.Ohai("%q: %s -> %s", r.Name, cur, info[3])
			}
			updated++
		} else if show && cur != "" {
			ui.Ohai("%q: already up to date (%s)", r.Name, cur)
		}
		fmt.Fprintf(&blocks, "  resource %q do\n    url %q\n    sha256 %q\n  end\n\n", info[0], info[1], info[2])
	}
	e := errs.String()
	if e != "" {
		e += "\n"
	}
	section := e + blocks.String()
	if printOnly {
		fmt.Println(strings.TrimSuffix(section, "\n"))
		return
	}
	if !quiet {
		ui.Ohai("Updating resource blocks")
	}
	replaceExisting := false
	for _, r := range all {
		if !strings.HasPrefix(r.Name, "homebrew-") {
			replaceExisting = true
		}
	}
	out, ok := replaceResourceStanzas(string(d.Raw), section, replaceExisting, false)
	if !ok {
		ui.Odie("Unable to update resource blocks for %q automatically. Please update them manually.", f.Name)
	}
	if err := writeKeepingMode(path, []byte(out)); err != nil {
		ui.Odie("%v", err)
	}
	if e != "" {
		ui.Onoe("Unable to resolve some dependencies. Please check %s for RESOURCE-ERROR comments.", path)
		ui.SetFailed()
	} else if updated > 0 && !quiet {
		ui.Ohai("Updated %s", ui.Plural(updated, "CPAN resource"))
	}
}

func cmdUpdatePerlResources(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("silent") {
		ui.Odie("Calling `brew update-perl-resources --silent` is disabled! Use `--quiet` instead.")
	}
	if len(o.Pos) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 formula argument.")
	}
	for _, n := range o.Pos {
		updatePerlResources(resolvePackage(n, o.withFlag("formula", "")).f, o.Has("print-only"), ui.Quiet, o.Has("ignore-errors"))
	}
	ui.ExitIfFailed()
}
