package homebrew

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/buildinfo"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// Third-party taps have no formulae.brew.sh API, so mise-brew reads them from
// GitHub: the repository tree lists formulae/casks, and each Ruby file is parsed
// for the metadata Homebrew shows. Everything is cached under
// <mise cache>/mise-brew/taps and refreshed by `brew update`.

type TapIndex struct {
	Fetched  time.Time         `json:"fetched"`
	Owner    string            `json:"owner"`
	Repo     string            `json:"repo"`
	Formulae map[string]string `json:"formulae"` // name -> path in repo
	Casks    map[string]string `json:"casks"`
	Local    string            `json:"-"` // the tap's directory, for a local tap
}

const TapTTL = 24 * time.Hour

// tapRetry is how long a stale cache is reused after a failed refresh before
// the network is tried again; tapFetchTimeout bounds tap metadata requests.
const (
	tapRetry        = time.Hour
	tapFetchTimeout = 10 * time.Second
)

var TapIndexCache = map[string]*TapIndex{}

var TapRefresh bool

// set by `brew update`

// githubTokenSource returns the environment variable holding a GitHub token and its value.
func githubTokenSource() (string, string) {
	for _, k := range []string{"HOMEBREW_GITHUB_API_TOKEN", "GITHUB_TOKEN", "GH_TOKEN"} {
		if v := os.Getenv(k); v != "" {
			return k, v
		}
	}
	return "", ""
}

func githubToken() string {
	_, v := githubTokenSource()
	return v
}

func HttpGet(url string, accept string) ([]byte, error) {
	return httpGetWith(url, accept, 30*time.Second)
}

var githubWarned bool

// warnGitHubOnce reports a GitHub API authentication/rate-limit problem once per process.
func warnGitHubOnce(format string, a ...any) {
	if githubWarned {
		return
	}
	githubWarned = true
	ui.Opoo(format, a...)
}

// httpGetWith fetches url. api.github.com requests carry a GitHub token when one
// is set; an invalid token (HTTP 401) is retried once anonymously, since public
// endpoints work without one.
func httpGetWith(url, accept string, timeout time.Duration) ([]byte, error) {
	api := strings.HasPrefix(url, "https://api.github.com/")
	tokVar, tok := "", ""
	if api {
		tokVar, tok = githubTokenSource()
	}
	body, resp, err := httpDo(url, accept, tok, timeout)
	if err == nil && resp.StatusCode == 401 && tok != "" {
		body, resp, err = httpDo(url, accept, "", timeout)
		if err == nil && resp.StatusCode == 200 {
			warnGitHubOnce("GitHub rejected the token in %s (HTTP 401); continuing without authentication.\nSet HOMEBREW_GITHUB_API_TOKEN to a valid token.", tokVar)
		}
	}
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		if api {
			switch {
			case resp.StatusCode == 401:
				warnGitHubOnce("GitHub API request failed (HTTP 401: bad credentials).\nSet HOMEBREW_GITHUB_API_TOKEN to a valid token.")
			case resp.StatusCode == 429 || (resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") == "0"):
				warnGitHubOnce("GitHub API rate limit exceeded; third-party tap data may be stale or missing.\nSet HOMEBREW_GITHUB_API_TOKEN to raise the limit.")
			}
		}
		return body, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return body, nil
}

func httpDo(url, accept, token string, timeout time.Duration) ([]byte, *http.Response, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "mise-brew/"+buildinfo.Version)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	return body, resp, nil
}

// githubURLRe matches GitHub remotes (https or ssh); the repo may contain dots.
var githubURLRe = regexp.MustCompile(`^(?:https?://(?:[^@/]+@)?(?:www\.)?|ssh://git@|git@)github\.com[/:]([^/]+)/([^/]+?)(?:\.git)?/?$`)

var nonGitHubWarned = map[string]bool{}

// TapRepo returns the GitHub owner/repo backing a tap, or "" when the tap's
// remote is not on GitHub (mise-brew can only read taps through GitHub).
func TapRepo(tap string) (string, string) {
	tap = strings.ToLower(tap)
	if u := ConfiguredTapURLs()[tap]; u != "" {
		m := githubURLRe.FindStringSubmatch(strings.TrimSpace(u))
		if m == nil || !ValidName(m[1]) || !ValidName(m[2]) {
			if !nonGitHubWarned[tap] {
				nonGitHubWarned[tap] = true
				ui.Opoo("Tap %s has a non-GitHub remote (%s); mise-brew can only read third-party taps hosted on GitHub.", tap, u)
			}
			return "", ""
		}
		return m[1], m[2]
	}
	parts := strings.SplitN(tap, "/", 2)
	if len(parts) != 2 || !ValidName(parts[0]) || !ValidName(parts[1]) {
		return "", ""
	}
	return parts[0], "homebrew-" + strings.TrimPrefix(parts[1], "homebrew-")
}

var TapURLCache map[string]string

func ConfiguredTapURLs() map[string]string {
	if TapURLCache == nil {
		TapURLCache = configuredTapsFromFiles()
	}
	return TapURLCache
}

func LoadTapIndex(tap string) *TapIndex {
	tap = strings.ToLower(tap)
	if ti, ok := TapIndexCache[tap]; ok {
		return ti
	}
	if dir := LocalTapPath(tap); dir != "" && paths.IsDir(dir) {
		ti := localTapIndex(tap, dir)
		TapIndexCache[tap] = ti
		return ti
	}
	owner, repo := TapRepo(tap)
	if owner == "" {
		return nil
	}
	cacheFile := filepath.Join(paths.MiseBrewCacheDir(), "taps", owner, repo+".json")
	var ti TapIndex
	cached := false
	if data, err := os.ReadFile(cacheFile); err == nil && json.Unmarshal(data, &ti) == nil {
		cached = ti.Formulae != nil
	}
	if cached && !TapRefresh && time.Since(ti.Fetched) < TapTTL {
		TapIndexCache[tap] = &ti
		return &ti
	}
	var tree struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		} `json:"tree"`
	}
	body, err := httpGetWith(fmt.Sprintf("https://api.github.com/repos/%s/%s/git/trees/HEAD?recursive=1", owner, repo), "application/vnd.github+json", tapFetchTimeout)
	if err == nil {
		err = json.Unmarshal(body, &tree)
	}
	if err != nil {
		ui.Odebug("tap %s: %v", tap, err)
		if cached {
			// A stale cache beats nothing; back off instead of re-hitting the
			// network on every command.
			ti.Fetched = time.Now().Add(tapRetry - TapTTL)
			if data, err := json.Marshal(ti); err == nil {
				_ = os.WriteFile(cacheFile, data, 0o644)
			}
			TapIndexCache[tap] = &ti
			return &ti
		}
		TapIndexCache[tap] = nil
		return nil
	}
	ti = TapIndex{Fetched: time.Now(), Owner: owner, Repo: repo, Formulae: map[string]string{}, Casks: map[string]string{}}
	for _, e := range tree.Tree {
		if e.Type != "blob" || !strings.HasSuffix(e.Path, ".rb") {
			continue
		}
		name := strings.TrimSuffix(path.Base(e.Path), ".rb")
		if !ValidName(name) || strings.Contains(e.Path, "..") {
			continue
		}
		switch {
		case strings.HasPrefix(e.Path, "Casks/"):
			ti.Casks[name] = e.Path
		case strings.HasPrefix(e.Path, "Formula/") || strings.HasPrefix(e.Path, "HomebrewFormula/") || !strings.Contains(e.Path, "/"):
			ti.Formulae[name] = e.Path
		}
	}
	_ = os.MkdirAll(filepath.Dir(cacheFile), 0o755)
	if data, err := json.Marshal(ti); err == nil {
		_ = os.WriteFile(cacheFile, data, 0o644)
	}
	TapIndexCache[tap] = &ti
	return &ti
}

// tapSource returns the Ruby source of a tap formula or cask.
func tapSource(tap, relPath string) (string, error) {
	ti := LoadTapIndex(tap)
	if ti == nil {
		return "", fmt.Errorf("tap %s is not available", tap)
	}
	if ti.Local != "" {
		b, err := os.ReadFile(filepath.Join(ti.Local, filepath.FromSlash(relPath)))
		return string(b), err
	}
	cacheFile := filepath.Join(paths.MiseBrewCacheDir(), "taps", ti.Owner, ti.Repo, relPath)
	if fi, err := os.Stat(cacheFile); err == nil && !TapRefresh && time.Since(fi.ModTime()) < TapTTL {
		b, err := os.ReadFile(cacheFile)
		return string(b), err
	}
	body, err := httpGetWith(fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/HEAD/%s", ti.Owner, ti.Repo, relPath), "", tapFetchTimeout)
	if err != nil {
		if b, rerr := os.ReadFile(cacheFile); rerr == nil {
			ui.Odebug("tap %s: %v (using cached %s)", tap, err, relPath)
			back := time.Now().Add(tapRetry - TapTTL)
			_ = os.Chtimes(cacheFile, back, back)
			return string(b), nil
		}
		return "", err
	}
	_ = os.MkdirAll(filepath.Dir(cacheFile), 0o755)
	_ = os.WriteFile(cacheFile, body, 0o644)
	return string(body), nil
}

var (
	rbStr           = `"((?:[^"\\]|\\.)*)"`
	rbDescRe        = regexp.MustCompile(`(?m)^\s*desc\s+` + rbStr)
	rbHomeRe        = regexp.MustCompile(`(?m)^\s*homepage\s+` + rbStr)
	rbURLRe         = regexp.MustCompile(`(?m)^\s*url\s+` + rbStr)
	rbHeadRe        = regexp.MustCompile(`(?m)^\s*head\s+` + rbStr)
	rbVersionRe     = regexp.MustCompile(`(?m)^\s*version\s+` + rbStr)
	rbSHARe         = regexp.MustCompile(`(?m)^\s*sha256\s+(?:"([0-9a-fA-F]{64})"|(:no_check)\b|(\w+:\s*"[0-9a-fA-F]{64}"(?:\s*,\s*\w+:\s*"[0-9a-fA-F]{64}")*))`)
	rbArchRe        = regexp.MustCompile(`(?m)^\s*arch\s+(\w+:\s*"[^"]*"(?:\s*,\s*\w+:\s*"[^"]*")*)`)
	rbKVRe          = regexp.MustCompile(`(\w+):\s*"([^"]*)"`)
	rbRevRe         = regexp.MustCompile(`(?m)^\s*revision\s+(\d+)`)
	rbSchemeRe      = regexp.MustCompile(`(?m)^\s*version_scheme\s+(\d+)`)
	rbLicenseRe     = regexp.MustCompile(`(?m)^\s*license\s+(?:` + rbStr + `|:(\w+))`)
	rbDepRe         = regexp.MustCompile(`(?m)^\s*depends_on\s+` + rbStr + `(?:\s*=>\s*(\[[^\]]*\]|:\w+))?`)
	rbKegOnlyRe     = regexp.MustCompile(`(?m)^\s*keg_only\b`)
	rbServiceRe     = regexp.MustCompile(`(?m)^\s*service\s+do\b`)
	rbCaveatRe      = regexp.MustCompile(`(?m)^[ \t]*(?:def[ \t]+caveats[ \t]*\n[ \t]*|caveats[ \t]+)(?:<<([~-]?)["']?(\w+)["']?[^\n]*\n|` + rbStr + `)`)
	rbNameRe        = regexp.MustCompile(`(?m)^\s*name\s+` + rbStr)
	rbAppRe         = regexp.MustCompile(`(?m)^\s*app\s+` + rbStr)
	rbBinaryRe      = regexp.MustCompile(`(?m)^\s*binary\s+` + rbStr)
	rbCaskDepRe     = regexp.MustCompile(`(?m)^\s*depends_on\s+formula:\s*` + rbStr)
	rbCaskCaskDepRe = regexp.MustCompile(`(?m)^\s*depends_on\s+cask:\s*` + rbStr)
	rbInterpRe      = regexp.MustCompile(`#\{([^}]*)\}`)
	urlVerRe        = regexp.MustCompile(`(?i)[-_/v]v?(\d+(?:\.\d+)+(?:[-_.]?(?:alpha|beta|rc|pre|p)\d*)?)(?:[-_.](?:src|source|orig|tar|tgz|zip|darwin|macos|linux|amd64|arm64|x86_64|all))*\.(?:tar\.(?:gz|bz2|xz|zst)|tgz|tbz2?|txz|zip|dmg|pkg|gem|jar)`)
)

// Block structure of a formula/cask file, used to read only the stanzas that
// apply here: on_macos/on_linux/on_arm/on_intel/on_<codename> and
// `if OS.mac?`-style blocks for other systems are skipped, as are blocks whose
// contents are not part of the stable spec (resource, patch, head, bottle, ...).
var (
	rbHeredocRe  = regexp.MustCompile(`<<([~-]?)["']?([A-Za-z_]\w*)["']?`)
	rbOnRe       = regexp.MustCompile(`^on_(\w+)(?:\s+:(or_newer|or_older))?\s+do\b`)
	rbOnSystemRe = regexp.MustCompile(`^on_system\b(.*)\bdo\b`)
	rbSkipRe     = regexp.MustCompile(`^(?:resource|patch|head|bottle|livecheck|test|service|preflight|postflight|uninstall_preflight|uninstall_postflight|caveats|def)\b`)
	rbDoRe       = regexp.MustCompile(`\bdo(?:\s*\|[^|]*\|)?\s*(?:#.*)?$`)
	rbOpenRe     = regexp.MustCompile(`^(?:(?:if|unless|case|while|until|begin|for|class|module)\b|[\w.@\[\]:]+\s*\|?\|?=\s*(?:if|unless|case|begin)\b)`)
	rbEndRe      = regexp.MustCompile(`^end\b`)
	rbEndlessDef = regexp.MustCompile(`^def\s+[\w.?!]+(?:\([^)]*\))?\s*=[^=~]`)
)

// rbTarget is the system tap stanzas are evaluated for (follows platformTag,
// so `brew deps --os/--arch` simulation applies too).
// TargetPlatform is the platform formulae are described for: this machine,
// or the one MISEBREW_BOTTLE_TAG names.
func TargetPlatform() (os, arch string, macosMajor int) {
	linux, arm, macos := rbTarget()
	os, arch = "macos", "x86_64"
	if linux {
		os = "linux"
	}
	if arm {
		arch = "arm64"
	}
	return os, arch, macos
}

func rbTarget() (linux, arm bool, macos int) {
	tag := PlatformTag()
	if strings.HasSuffix(tag, "_linux") {
		return true, strings.HasPrefix(tag, "arm64"), 0
	}
	return false, strings.HasPrefix(tag, "arm64_"), MacosMajorFor(strings.TrimPrefix(tag, "arm64_"))
}

// rbOnMatches evaluates on_<name> [:or_newer|:or_older].
func rbOnMatches(name, mod string) bool {
	linux, arm, macos := rbTarget()
	switch name {
	case "macos":
		return !linux
	case "linux":
		return linux
	case "arm":
		return arm
	case "intel":
		return !arm
	}
	want := MacosMajorFor(name)
	if want == 0 || linux {
		return false
	}
	switch mod {
	case "or_newer":
		return macos >= want
	case "or_older":
		return macos <= want
	}
	return macos == want
}

var rbOnSystemMacRe = regexp.MustCompile(`macos:\s*:(\w+?)(?:_(or_newer|or_older))?\b`)

func rbOnSystemMatches(args string) bool {
	linux, _, _ := rbTarget()
	if linux {
		return strings.Contains(args, ":linux")
	}
	if m := rbOnSystemMacRe.FindStringSubmatch(args); m != nil {
		return rbOnMatches(m[1], m[2])
	}
	return false
}

// rbAndRe splits a condition on `&&` and Ruby's `and` (GoReleaser writes
// `Hardware::CPU.intel? and Hardware::CPU.is_64_bit?`).
var rbAndRe = regexp.MustCompile(`\s*(?:&&|\band\b)\s*`)

// rbCond evaluates simple platform conditions (`OS.mac? && Hardware::CPU.arm?`);
// ok is false for anything else.
func rbCond(cond string) (val, ok bool) {
	linux, arm, _ := rbTarget()
	cond = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(cond), "then"))
	val = true
	for _, t := range rbAndRe.Split(cond, -1) {
		t = strings.TrimSpace(t)
		neg := strings.HasPrefix(t, "!")
		t = strings.TrimSpace(strings.TrimPrefix(t, "!"))
		var v bool
		switch t {
		case "OS.mac?":
			v = !linux
		case "OS.linux?":
			v = linux
		case "Hardware::CPU.arm?":
			v = arm
		case "Hardware::CPU.intel?":
			v = !arm
		case "Hardware::CPU.is_64_bit?":
			v = true
		default:
			return false, false
		}
		val = val && v != neg
	}
	return val, true
}

// rbActiveSource returns the lines of src that apply to this system's stable
// spec, with heredoc bodies and non-matching or non-spec blocks removed.
func rbActiveSource(src string) string {
	type block struct {
		parent, keep, cond, taken bool
	}
	var stack []block
	keep := func() bool { return len(stack) == 0 || stack[len(stack)-1].keep }
	var out []string
	heredoc := ""
	for _, line := range strings.Split(src, "\n") {
		t := strings.TrimSpace(line)
		if heredoc != "" {
			if t == heredoc {
				heredoc = ""
			}
			continue
		}
		t = rbCode(t)
		if t == "" {
			continue
		}
		if tag := rbHeredocTag(t); tag != "" {
			heredoc = tag
		}
		parent := keep()
		push := func(k bool) { stack = append(stack, block{parent: parent, keep: parent && k}) }
		oneLine := strings.HasSuffix(t, " end") || strings.HasSuffix(t, ";end")
		switch {
		case rbEndRe.MatchString(t):
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		case strings.HasPrefix(t, "elsif ") || t == "else":
			if n := len(stack); n > 0 {
				b := &stack[n-1]
				if b.cond {
					v, ok := true, false
					if t != "else" {
						v, ok = rbCond(strings.TrimPrefix(t, "elsif "))
					}
					b.keep = b.parent && !b.taken && (v || !ok)
					b.taken = b.taken || (ok && v)
				}
			}
			continue
		case oneLine:
		case rbOnSystemRe.MatchString(t):
			push(rbOnSystemMatches(rbOnSystemRe.FindStringSubmatch(t)[1]))
			continue
		case rbOnRe.MatchString(t):
			m := rbOnRe.FindStringSubmatch(t)
			push(rbOnMatches(m[1], m[2]))
			continue
		case strings.HasPrefix(t, "if ") || strings.HasPrefix(t, "unless "):
			kw, cond, _ := strings.Cut(t, " ")
			v, ok := rbCond(cond)
			if kw == "unless" {
				v = !v
			}
			push(v || !ok)
			stack[len(stack)-1].cond = true
			stack[len(stack)-1].taken = ok && v
			continue
		case rbEndlessDef.MatchString(t):
			continue
		case rbSkipRe.MatchString(t) && (strings.HasPrefix(t, "def") || rbDoRe.MatchString(t)):
			push(false)
			continue
		case rbDoRe.MatchString(t) || rbOpenRe.MatchString(t):
			push(true)
		}
		if parent {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// rbCode strips a trailing comment (a # outside string literals, not #{).
func rbCode(t string) string {
	var quote byte
	for i := 0; i < len(t); i++ {
		switch ch := t[i]; {
		case quote != 0 && ch == '\\':
			i++
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '"' || ch == '\'':
			quote = ch
		case ch == '#' && (i+1 >= len(t) || t[i+1] != '{'):
			return strings.TrimSpace(t[:i])
		}
	}
	return t
}

// rbHeredocTag returns the terminator of a heredoc started on this line
// (outside string literals): <<~TAG, <<-TAG, or <<TAG with an upper-case TAG.
func rbHeredocTag(t string) string {
	for _, loc := range rbHeredocRe.FindAllStringSubmatchIndex(t, -1) {
		if strings.Count(t[:loc[0]], `"`)%2 != 0 {
			continue
		}
		flag, tag := t[loc[2]:loc[3]], t[loc[4]:loc[5]]
		if flag == "" && strings.ToUpper(tag) != tag {
			continue
		}
		return tag
	}
	return ""
}

func rbUnquote(s string) string {
	return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(s)
}

// rbExpand substitutes #{version}-style interpolation. It returns "" when an
// interpolation remains that it cannot evaluate, so callers never use (or
// fetch) a URL with a literal #{...} in it.
func rbExpand(s, version string, vars map[string]string) string {
	if !strings.Contains(s, "#{") {
		return s
	}
	ok := true
	out := rbInterpRe.ReplaceAllStringFunc(s, func(m string) string {
		v, found := rbEval(strings.TrimSpace(m[2:len(m)-1]), version, vars)
		if !found {
			ok = false
		}
		return v
	})
	if !ok || strings.Contains(out, "#{") {
		return ""
	}
	return out
}

var rbIndexRe = regexp.MustCompile(`^(\w+)\[(\d+)\]$`)

// rbEval evaluates `version`, `version.major`, `version.csv.first`, ... and plain variables.
func rbEval(expr, version string, vars map[string]string) (string, bool) {
	if v, ok := vars[expr]; ok {
		return v, true
	}
	methods := strings.Split(expr, ".")
	if methods[0] != "version" || version == "" {
		return "", false
	}
	cur := version
	var list []string
	isList := false
	nth := func(i int) bool {
		if !isList || i >= len(list) {
			return false
		}
		cur, isList = list[i], false
		return true
	}
	parts := func() []string {
		return strings.FieldsFunc(cur, func(r rune) bool { return r == '.' || r == '-' || r == '_' || r == ',' || r == ':' })
	}
	firstN := func(n int) bool {
		p := parts()
		if len(p) < n {
			return false
		}
		cur = strings.Join(p[:n], ".")
		return true
	}
	for _, m := range methods[1:] {
		ok := true
		if im := rbIndexRe.FindStringSubmatch(m); im != nil && im[1] == "csv" {
			i, _ := strconv.Atoi(im[2])
			list, isList = strings.Split(cur, ","), true
			ok = nth(i)
		} else {
			switch m {
			case "csv":
				list, isList = strings.Split(cur, ","), true
			case "first":
				ok = nth(0)
			case "second":
				ok = nth(1)
			case "third":
				ok = nth(2)
			case "fourth":
				ok = nth(3)
			case "last":
				ok = isList && nth(len(list)-1)
			case "major":
				ok = firstN(1)
			case "minor":
				p := parts()
				ok = len(p) > 1
				if ok {
					cur = p[1]
				}
			case "patch":
				p := parts()
				ok = len(p) > 2
				if ok {
					cur = p[2]
				}
			case "major_minor":
				ok = firstN(2)
			case "major_minor_patch":
				ok = firstN(3)
			case "before_comma":
				cur, _, _ = strings.Cut(cur, ",")
			case "after_comma":
				_, cur, ok = strings.Cut(cur, ",")
			case "before_colon":
				cur, _, _ = strings.Cut(cur, ":")
			case "after_colon":
				_, cur, ok = strings.Cut(cur, ":")
			case "no_dots":
				cur = strings.ReplaceAll(cur, ".", "")
			case "no_hyphens":
				cur = strings.ReplaceAll(cur, "-", "")
			case "dots_to_underscores":
				cur = strings.ReplaceAll(cur, ".", "_")
			case "dots_to_hyphens":
				cur = strings.ReplaceAll(cur, ".", "-")
			case "dots_to_slashes":
				cur = strings.ReplaceAll(cur, ".", "/")
			case "to_s":
			default:
				ok = false
			}
		}
		if !ok {
			return "", false
		}
	}
	if isList {
		return "", false
	}
	return cur, true
}

// rbCaveats extracts `def caveats` (formulae) or a `caveats` stanza (casks):
// a heredoc ending at its own terminator line, or a single string literal.
func rbCaveats(src string) *string {
	loc := rbCaveatRe.FindStringSubmatchIndex(src)
	if loc == nil {
		return nil
	}
	if loc[6] >= 0 { // string literal
		c := rbUnquote(src[loc[6]:loc[7]])
		return &c
	}
	squiggly, tag := src[loc[2]:loc[3]], src[loc[4]:loc[5]]
	var body []string
	for _, l := range strings.Split(src[loc[1]:], "\n") {
		if (squiggly == "" && l == tag) || (squiggly != "" && strings.TrimSpace(l) == tag) {
			c := strings.Join(body, "\n")
			if squiggly == "~" {
				c = dedent(c)
			}
			return &c
		}
		body = append(body, l)
	}
	return nil
}

// validDepName accepts a formula name or a tap-qualified user/repo/name.
func validDepName(d string) bool {
	parts := strings.Split(d, "/")
	if len(parts) != 1 && len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if !ValidName(p) {
			return false
		}
	}
	return true
}

// sanitizeTapVersion drops versions from tap Ruby files that cannot be used
// in file names (they end up in cache and unpack paths).
func sanitizeTapVersion(v string) string {
	if v == "" || !SafeVersion(v) || strings.Contains(v, "..") {
		return ""
	}
	return v
}

// rbSHA256 returns the checksum stanza: a hex digest, "no_check", or the
// arch-specific digest of `sha256 arm: "...", intel: "..."`.
func rbSHA256(src string) string {
	m := rbSHARe.FindStringSubmatch(src)
	switch {
	case m == nil:
		return ""
	case m[1] != "":
		return strings.ToLower(m[1])
	case m[2] != "":
		return "no_check"
	}
	linux, arm, _ := rbTarget()
	kv := rbKV(m[3])
	switch {
	case linux && arm:
		return strings.ToLower(kv["arm64_linux"])
	case linux:
		return strings.ToLower(kv["x86_64_linux"])
	case arm:
		return strings.ToLower(kv["arm"])
	}
	return strings.ToLower(kv["intel"])
}

func rbKV(s string) map[string]string {
	out := map[string]string{}
	for _, m := range rbKVRe.FindAllStringSubmatch(s, -1) {
		out[m[1]] = m[2]
	}
	return out
}

// versionFromURL approximates Homebrew's Version.parse for common archive names.
func versionFromURL(u string) string {
	if m := urlVerRe.FindAllStringSubmatch(u, -1); len(m) > 0 {
		return m[len(m)-1][1]
	}
	if i := strings.LastIndex(u, "/"); i >= 0 {
		if m := regexp.MustCompile(`(\d+(?:\.\d+)+)`).FindAllString(u[i:], -1); len(m) > 0 {
			return m[len(m)-1]
		}
	}
	return ""
}

func ParseTapFormula(src, tap, name, relPath string) *Formula {
	f := &Formula{Name: name, FullName: tap + "/" + name, Tap: tap, RubySourcePath: relPath}
	spec := rbActiveSource(src)
	get := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(spec); m != nil {
			return rbUnquote(m[1])
		}
		return ""
	}
	f.Desc = get(rbDescRe)
	f.Homepage = get(rbHomeRe)
	f.Versions.Stable = sanitizeTapVersion(get(rbVersionRe))
	vars := map[string]string{"name": name}
	f.URLs.Stable.URL = rbExpand(get(rbURLRe), f.Versions.Stable, vars)
	f.URLs.Stable.Checksum = rbSHA256(spec)
	f.Versions.Head = rbExpand(get(rbHeadRe), f.Versions.Stable, vars)
	if f.Versions.Stable == "" {
		f.Versions.Stable = sanitizeTapVersion(versionFromURL(f.URLs.Stable.URL))
	}
	if m := rbRevRe.FindStringSubmatch(spec); m != nil {
		f.Revision, _ = strconv.Atoi(m[1])
	}
	if m := rbSchemeRe.FindStringSubmatch(spec); m != nil {
		f.VersionScheme, _ = strconv.Atoi(m[1])
	}
	if m := rbLicenseRe.FindStringSubmatch(spec); m != nil {
		f.License = m[1]
		if f.License == "" {
			f.License = m[2]
		}
	}
	for _, m := range rbDepRe.FindAllStringSubmatch(spec, -1) {
		dep, typ := rbUnquote(m[1]), m[2]
		if !validDepName(dep) {
			ui.Odebug("%s: ignoring invalid dependency name %q", f.FullName, dep)
			continue
		}
		switch {
		case strings.Contains(typ, "build"):
			f.BuildDependencies = append(f.BuildDependencies, dep)
		case strings.Contains(typ, "test"):
			f.TestDependencies = append(f.TestDependencies, dep)
		case strings.Contains(typ, "optional"):
			f.OptionalDependencies = append(f.OptionalDependencies, dep)
		case strings.Contains(typ, "recommended"):
			f.RecommendedDependencies = append(f.RecommendedDependencies, dep)
		default:
			f.Dependencies = append(f.Dependencies, dep)
		}
	}
	f.KegOnly = rbKegOnlyRe.MatchString(spec)
	if rbServiceRe.MatchString(src) {
		f.Service = json.RawMessage(`{}`)
	}
	f.Caveats = rbCaveats(src)
	return f
}

func parseTapCask(src, tap, token, relPath string) *Cask {
	c := &Cask{Token: token, FullToken: tap + "/" + token, Tap: tap, RubySourcePath: relPath}
	spec := rbActiveSource(src)
	get := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(spec); m != nil {
			return rbUnquote(m[1])
		}
		return ""
	}
	c.Version = sanitizeTapVersion(get(rbVersionRe))
	if regexp.MustCompile(`(?m)^\s*version\s+:latest\b`).MatchString(spec) {
		c.Version = "latest"
	}
	vars := map[string]string{"token": token, "appdir": CaskAppdir()}
	if m := rbArchRe.FindStringSubmatch(spec); m != nil {
		kv := rbKV(m[1])
		if _, arm, _ := rbTarget(); arm {
			vars["arch"] = kv["arm"]
		} else {
			vars["arch"] = kv["intel"]
		}
	}
	c.Homepage = rbExpand(get(rbHomeRe), c.Version, vars)
	c.URL = rbExpand(get(rbURLRe), c.Version, vars)
	c.SHA256 = rbSHA256(spec)
	if d := get(rbDescRe); d != "" {
		c.Desc = &d
	}
	for _, m := range rbNameRe.FindAllStringSubmatch(spec, -1) {
		c.Name = append(c.Name, rbUnquote(m[1]))
	}
	for _, m := range rbAppRe.FindAllStringSubmatch(spec, -1) {
		if v := rbExpand(rbUnquote(m[1]), c.Version, vars); v != "" {
			b, _ := json.Marshal(map[string][]string{"app": {v}})
			c.Artifacts = append(c.Artifacts, b)
		}
	}
	for _, m := range rbBinaryRe.FindAllStringSubmatch(spec, -1) {
		if v := rbExpand(rbUnquote(m[1]), c.Version, vars); v != "" {
			b, _ := json.Marshal(map[string][]string{"binary": {v}})
			c.Artifacts = append(c.Artifacts, b)
		}
	}
	for _, m := range rbCaskDepRe.FindAllStringSubmatch(spec, -1) {
		if d := rbUnquote(m[1]); validDepName(d) {
			c.DependsOn.Formula = append(c.DependsOn.Formula, d)
		}
	}
	for _, m := range rbCaskCaskDepRe.FindAllStringSubmatch(spec, -1) {
		if d := rbUnquote(m[1]); validDepName(d) {
			c.DependsOn.Cask = append(c.DependsOn.Cask, d)
		}
	}
	if regexp.MustCompile(`(?m)^\s*auto_updates\s+true\b`).MatchString(spec) {
		t := true
		c.AutoUpdates = &t
	}
	c.Caveats = rbCaveats(src)
	return c
}

func dedent(s string) string {
	lines := strings.Split(s, "\n")
	min := -1
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		n := len(l) - len(strings.TrimLeft(l, " \t"))
		if min < 0 || n < min {
			min = n
		}
	}
	for i, l := range lines {
		if len(l) >= min && min > 0 {
			lines[i] = l[min:]
		}
	}
	return strings.Join(lines, "\n")
}

func splitTapName(full string) (tap, name string, ok bool) {
	full = strings.ToLower(full)
	if strings.Count(full, "/") != 2 {
		return "", "", false
	}
	i := strings.LastIndex(full, "/")
	return full[:i], full[i+1:], true
}

var TapFormulaCache = map[string]*Formula{}

// EvalFormulaSource evaluates a tap formula's Ruby source into the JSON
// Homebrew's formula API would publish for it. The cli package sets it to
// mise-brew's Formula DSL interpreter (internal/brewfile); when it is unset
// or fails, ParseTapFormula's pattern reader is used instead.
var EvalFormulaSource func(src, tap, name, relPath string) ([]byte, error)

// EvalCaskSource is EvalFormulaSource for casks.
var EvalCaskSource func(src, tap, token, relPath string) ([]byte, error)

func parseTapCaskSource(src, tap, token, relPath string) *Cask {
	if EvalCaskSource != nil {
		data, err := EvalCaskSource(src, tap, token, relPath)
		if err == nil {
			c := &Cask{}
			if err = json.Unmarshal(data, c); err == nil {
				c.Token, c.FullToken, c.Tap, c.RubySourcePath = token, tap+"/"+token, tap, relPath
				return c
			}
		}
		ui.Odebug("%s/%s: evaluating the cask failed (%v); reading it by pattern instead", tap, token, err)
	}
	return parseTapCask(src, tap, token, relPath)
}

// TapFormulaRaw holds the evaluated API JSON of tap formulae by full name.
var TapFormulaRaw = map[string][]byte{}

// FormulaRawMap is a formula's API hash: the formula API's record for core
// formulae, the evaluated one for tap formulae (nil when unknown).
func FormulaRawMap(f *Formula) map[string]any {
	var raw []byte
	if f.Tap != "" && f.Tap != "homebrew/core" {
		raw = TapFormulaRaw[f.Tap+"/"+f.Name]
	} else if r, ok := FormulaAPI.Raw(f.Name); ok {
		raw = MergeVariationsRaw(r)
	}
	if raw == nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func parseTapFormulaSource(src, tap, name, relPath string) *Formula {
	if EvalFormulaSource != nil {
		data, err := EvalFormulaSource(src, tap, name, relPath)
		if err == nil {
			f := &Formula{}
			if err = json.Unmarshal(data, f); err == nil {
				f.Name, f.FullName, f.Tap, f.RubySourcePath = name, tap+"/"+name, tap, relPath
				TapFormulaRaw[tap+"/"+name] = data
				return f
			}
		}
		ui.Odebug("%s/%s: evaluating the formula failed (%v); reading it by pattern instead", tap, name, err)
	}
	return ParseTapFormula(src, tap, name, relPath)
}

func LookupTapFormula(full string) *Formula {
	if f, ok := TapFormulaCache[full]; ok {
		return f
	}
	tap, name, ok := splitTapName(full)
	if !ok {
		return nil
	}
	var f *Formula
	if ti := LoadTapIndex(tap); ti != nil {
		if p, ok := ti.Formulae[name]; ok {
			if TrustHook != nil {
				TrustHook("formula", tap, name) // Formulary.load_formula's require_trusted_formula!
			}
			if src, err := tapSource(tap, p); err == nil {
				f = parseTapFormulaSource(src, tap, name, p)
			}
		}
	}
	TapFormulaCache[full] = f
	return f
}

func LookupTapCask(full string) *Cask {
	tap, token, ok := splitTapName(full)
	if !ok {
		return nil
	}
	if ti := LoadTapIndex(tap); ti != nil {
		if p, ok := ti.Casks[token]; ok {
			if TrustHook != nil {
				TrustHook("cask", tap, token)
			}
			if src, err := tapSource(tap, p); err == nil {
				return parseTapCaskSource(src, tap, token, p)
			}
		}
	}
	return nil
}

// InstalledTapOf returns the third-party tap an installed formula came from.
func InstalledTapOf(name string) string {
	if !IsFormulaInstalled(name) {
		return ""
	}
	if r := ReadReceipt(KegPath(name, CurrentVersion(name))); r != nil {
		t := strings.ToLower(r.Source.Tap)
		if t != "" && t != "homebrew/core" {
			return t
		}
	}
	return ""
}

// TapNames lists formula and cask names (fully qualified) of all configured taps.
func TapNames() (formulae, casks []string) {
	for tap := range ConfiguredTaps() {
		ti := LoadTapIndex(tap)
		if ti == nil {
			continue
		}
		for n := range ti.Formulae {
			formulae = append(formulae, tap+"/"+n)
		}
		for n := range ti.Casks {
			casks = append(casks, tap+"/"+n)
		}
	}
	sort.Strings(formulae)
	sort.Strings(casks)
	return
}

// LocalTapPath is where Homebrew keeps a tap: Library/Taps/user/homebrew-repo
// under the repository. mise-brew reads a tap from there when that directory
// exists (made by `brew tap-new` or `brew extract`, or a clone), and from
// GitHub otherwise.
func LocalTapPath(tap string) string {
	parts := strings.SplitN(strings.ToLower(tap), "/", 2)
	if len(parts) != 2 || !ValidName(parts[0]) || !ValidName(parts[1]) {
		return ""
	}
	return filepath.Join(paths.BrewRepository(), "Library", "Taps", parts[0], "homebrew-"+strings.TrimPrefix(parts[1], "homebrew-"))
}

// IsLocalTap reports whether tap is read from its directory.
func IsLocalTap(tap string) bool {
	dir := LocalTapPath(tap)
	return dir != "" && paths.IsDir(dir)
}

// LocalTaps lists the taps under Library/Taps.
func LocalTaps() []string {
	var out []string
	users, _ := os.ReadDir(filepath.Join(paths.BrewRepository(), "Library", "Taps"))
	for _, u := range users {
		repos, _ := os.ReadDir(filepath.Join(paths.BrewRepository(), "Library", "Taps", u.Name()))
		for _, r := range repos {
			if r.IsDir() && strings.HasPrefix(r.Name(), "homebrew-") {
				t := strings.ToLower(u.Name() + "/" + strings.TrimPrefix(r.Name(), "homebrew-"))
				if t != "homebrew/core" && t != "homebrew/cask" {
					out = append(out, t)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// localTapIndex lists a local tap's formulae and casks as Tap#formula_files
// and #cask_files do: Formula/, HomebrewFormula/ or the root, and Casks/.
func localTapIndex(tap, dir string) *TapIndex {
	parts := strings.SplitN(tap, "/", 2)
	ti := &TapIndex{Fetched: time.Now(), Owner: parts[0], Repo: "homebrew-" + strings.TrimPrefix(parts[1], "homebrew-"),
		Formulae: map[string]string{}, Casks: map[string]string{}, Local: dir}
	formulaDir := ""
	for _, d := range []string{"Formula", "HomebrewFormula"} {
		if paths.IsDir(filepath.Join(dir, d)) {
			formulaDir = d
			break
		}
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && rel != "." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".rb") {
			return nil
		}
		name := strings.TrimSuffix(path.Base(rel), ".rb")
		if !ValidName(name) {
			return nil
		}
		switch {
		case strings.HasPrefix(rel, "Casks/"):
			ti.Casks[name] = rel
		case formulaDir != "" && strings.HasPrefix(rel, formulaDir+"/"):
			ti.Formulae[name] = rel
		case formulaDir == "" && !strings.Contains(rel, "/"):
			ti.Formulae[name] = rel
		}
		return nil
	})
	return ti
}

// IsLocalTapOnGitHub reports whether a local tap is a clone of a GitHub
// repository (its origin), which mise can then install from too.
func IsLocalTapOnGitHub(tap string) bool {
	dir := LocalTapPath(tap)
	if dir == "" {
		return false
	}
	out, err := exec.Command("git", "-C", dir, "config", "--get", "remote.origin.url").Output()
	return err == nil && githubURLRe.MatchString(strings.TrimSpace(string(out)))
}

// gitOrigin is a clone's remote.origin.url.
func gitOrigin(dir string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "config", "--get", "remote.origin.url").Output()
	return strings.TrimSpace(string(out)), err
}

// TrustHook stops a command before a tap formula or cask from an untrusted
// tap is evaluated (the cli package sets it).
var TrustHook func(typ, tap, name string)

// GitHubToken is GitHub::API.credentials: HOMEBREW_GITHUB_API_TOKEN, then
// GITHUB_TOKEN / GH_TOKEN, then `gh auth token`.
func GitHubToken() string {
	if t := githubToken(); t != "" {
		return t
	}
	if out, err := exec.Command("gh", "auth", "token").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return ""
}
