package cli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// A formula's history, as `brew extract` searches it: mise-brew has no git
// checkout, so the tap's commits come from the GitHub API and each revision
// of the file from raw.githubusercontent.com.

// historicFormula is one revision of a formula file.
type historicFormula struct {
	rev, path, file string // commit, path in the tap, local copy
	f               *homebrew.Formula
	contents        []byte
}

// historyPaths are where a formula's file may have lived: the sharded
// Formula/<letter>/<name>.rb homebrew-core uses now and Formula/<name>.rb.
func historyPaths(src sourceRef, name string) []string {
	out := []string{src.path}
	if src.owner == "Homebrew" && src.repo == "homebrew-core" {
		if old := "Formula/" + name + ".rb"; old != src.path {
			out = append(out, old)
		}
	} else if p := name + ".rb"; p != src.path {
		out = append(out, p)
	}
	return out
}

type commitRef struct {
	SHA string `json:"sha"`
}

// fileCommits lists the commits that touched path, newest first (up to
// maxPages pages of 100).
func fileCommits(src sourceRef, path string, maxPages int) ([]string, error) {
	var out []string
	for page := 1; page <= maxPages; page++ {
		q := url.Values{"path": {path}, "per_page": {"100"}, "page": {fmt.Sprint(page)}}
		if src.ref != "" {
			q.Set("sha", src.ref)
		}
		u := fmt.Sprintf("https://api.github.com/repos/%s/%s/commits?%s", url.PathEscape(src.owner), url.PathEscape(src.repo), q.Encode())
		body, err := homebrew.HttpGet(u, "application/vnd.github+json")
		if err != nil {
			return out, err
		}
		var cs []commitRef
		if err := json.Unmarshal(body, &cs); err != nil {
			return out, err
		}
		for _, c := range cs {
			out = append(out, c.SHA)
		}
		if len(cs) < 100 {
			break
		}
	}
	return out, nil
}

// fileAtCommit is path's contents at rev ("" when it didn't exist there),
// cached: a revision never changes.
func fileAtCommit(src sourceRef, path, rev string) (string, []byte, error) {
	local := filepath.Join(paths.MiseBrewCacheDir(), "sources", src.owner, src.repo+"@"+rev, filepath.FromSlash(path))
	if b, err := os.ReadFile(local); err == nil {
		return local, b, nil
	}
	r := sourceRef{src.owner, src.repo, path, rev}
	body, err := homebrew.HttpGet(r.rawURL(), "")
	if err != nil {
		if strings.Contains(err.Error(), "404") {
			return "", nil, nil
		}
		return "", nil, err
	}
	_ = os.MkdirAll(filepath.Dir(local), 0o755)
	if err := os.WriteFile(local, body, 0o644); err != nil {
		return "", nil, err
	}
	return local, body, nil
}

// evalHistoric reads one revision of a formula file as the API would
// describe it on this platform.
func evalHistoric(tap, name, path string, contents []byte) *homebrew.Formula {
	if homebrew.EvalFormulaSource == nil {
		return nil
	}
	data, err := homebrew.EvalFormulaSource(string(contents), tap, name, path)
	if err != nil {
		ui.Odebug("%s at %s: %v", name, path, err)
		return nil
	}
	f := &homebrew.Formula{}
	if json.Unmarshal(data, f) != nil || f.Versions.Stable == "" {
		return nil
	}
	f.Name, f.RubySourcePath = name, path
	if tap != "homebrew/core" {
		f.Tap, f.FullName = tap, tap+"/"+name
	} else {
		f.Tap, f.FullName = "homebrew/core", name
	}
	return f
}

// versionMatches is extract's test: the version itself, a pkg_version
// (1.7.1_1) when want has a revision, or want as a prefix of the version's
// segments (1.7 for 1.7.1).
func versionMatches(f *homebrew.Formula, want string) bool {
	if strings.Contains(want, "_") {
		return f.PkgVersion() == want
	}
	if f.Versions.Stable == want {
		return true
	}
	ws, fs := strings.Split(want, "."), strings.Split(f.Versions.Stable, ".")
	return len(ws) < len(fs) && strings.Join(fs[:len(ws)], ".") == want
}

// findFormulaVersion walks the history of name's file, newest first, for
// the latest revision whose version is want ("" is the newest revision).
func findFormulaVersion(name, want string) (*historicFormula, error) {
	cur := homebrew.LookupFormula(name)
	if cur == nil {
		return nil, fmt.Errorf("No available formula with the name \"%s\".", name)
	}
	tap := cur.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	return searchHistory(historyOf(tap, formulaSourceRef(cur)), tap, cur.Name, want)
}

// formulaHistory reads a tap's history: a local clone's git, or GitHub.
type formulaHistory struct {
	src sourceRef
	dir string // a local tap with a .git directory
}

func historyOf(tap string, src sourceRef) formulaHistory {
	if dir := homebrew.LocalTapPath(tap); dir != "" && paths.IsDir(filepath.Join(dir, ".git")) {
		return formulaHistory{src: src, dir: dir}
	}
	return formulaHistory{src: src}
}

func (h formulaHistory) commits(path string) ([]string, error) {
	if h.dir == "" {
		return fileCommits(h.src, path, 20)
	}
	rev := h.src.ref
	if rev == "" {
		rev = "HEAD"
	}
	out, err := exec.Command("git", "-C", h.dir, "log", "--format=%H", rev, "--", path).Output()
	return strings.Fields(string(out)), err
}

func (h formulaHistory) file(path, rev string) (string, []byte, error) {
	if h.dir == "" {
		return fileAtCommit(h.src, path, rev)
	}
	out, err := exec.Command("git", "-C", h.dir, "show", rev+":"+path).Output()
	if err != nil {
		return "", nil, nil // not there at rev
	}
	local := filepath.Join(paths.MiseBrewCacheDir(), "sources", "local", h.src.owner, h.src.repo+"@"+rev, filepath.FromSlash(path))
	_ = os.MkdirAll(filepath.Dir(local), 0o755)
	if err := os.WriteFile(local, out, 0o644); err != nil {
		return "", nil, err
	}
	return local, out, nil
}

// searchHistory is extract's loop: each revision of the file, newest first,
// until one has the version wanted (or, with want "", the newest).
func searchHistory(h formulaHistory, tap, name, want string) (*historicFormula, error) {
	base := strings.SplitN(want, "_", 2)[0]
	notFound := fmt.Errorf("Could not find %s! The formula or version may not have existed.", name)
	older := 0
	for _, path := range historyPaths(h.src, name) {
		revs, err := h.commits(path)
		if err != nil && len(revs) == 0 {
			ui.Odebug("history of %s: %v", path, err)
			continue
		}
		for _, rev := range revs {
			file, contents, err := h.file(path, rev)
			if err != nil {
				return nil, err
			}
			if len(contents) == 0 {
				ui.Odebug("Skipping revision %s - file is empty at this revision", rev)
				continue
			}
			f := evalHistoric(tap, name, path, contents)
			if f == nil {
				continue
			}
			if want == "" || versionMatches(f, want) {
				return &historicFormula{rev: rev, path: path, file: file, f: f, contents: contents}, nil
			}
			ui.Odebug("Trying %s from revision %s against desired %s", f.Versions.Stable, rev, want)
			// Homebrew reads the whole history; long runs of older versions
			// mean the one wanted is not further back (a version scheme
			// change is the exception the margin allows for)
			if version.Compare(f.Versions.Stable, base) < 0 {
				if older++; older >= 50 {
					return nil, notFound
				}
			} else {
				older = 0
			}
		}
	}
	return nil, notFound
}
