package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew gist-logs` (cmd/gist-logs.rb): a failed build's logs as a new Gist.

// githubPost is GitHub::API.open_rest with a body (POST).
func githubPost(url string, body any) (map[string]any, int, error) {
	token := homebrew.GitHubToken()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", url, bytes.NewReader(data))
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m, resp.StatusCode, nil
}

// truncateTextToApproximateSize is GistLogs.truncate_text_to_approximate_size.
func truncateTextToApproximateSize(s string, maxBytes int, frontWeight float64) string {
	if len(s) <= maxBytes {
		return s
	}
	glue := "\n[...snip...]\n"
	in := max(maxBytes-len(glue), 1)
	front := int(float64(in) * frontWeight)
	back := in - front
	out := s[:front] + glue + s[len(s)-back:]
	return strings.ToValidUTF8(out, "�")
}

func loadLogs(dir, base string, logs map[string]string) {
	entries, _ := os.ReadDir(dir)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			loadLogs(p, base, logs)
			continue
		}
		b, _ := os.ReadFile(p)
		content := string(b)
		if len(b) == 0 {
			content = "empty log"
		}
		if !utf8.ValidString(content) {
			content = strings.ToValidUTF8(content, "�")
		}
		rel, _ := filepath.Rel(base, p)
		logs[strings.ReplaceAll(rel, "/", ":")] = truncateTextToApproximateSize(content, 1_000_000, 0.2)
	}
}

// osVersionString is OS_VERSION ("macOS 15.4", "Ubuntu 24.04.2 LTS").
func osVersionString() string {
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
			return "macOS " + strings.TrimSpace(string(out))
		}
	}
	return homebrew.OSVersion()
}

func captureSelf(args ...string) string {
	self, _ := os.Executable()
	out, _ := exec.Command(self, args...).CombinedOutput()
	return string(out)
}

func cmdGistLogs(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("with-hostname") {
		ui.Odie("Calling `brew gist-logs --with-hostname` is disabled! There is no replacement.")
	}
	if len(o.Pos) != 1 {
		ui.Odie("Invalid usage: This command requires exactly 1 formula argument.")
	}
	f := resolvePackage(strings.ToLower(o.Pos[0]), o.withFlag("formula", "")).f
	core := f.Tap == "" || f.Tap == "homebrew/core"
	if o.Has("new-issue") && !core {
		if homebrew.TapRemote(f.Tap) != "" {
			ui.Odie("%s is from a tap with a custom remote; please report the issue to the tap's maintainers.", f.Name)
		}
	}
	logDir := filepath.Join(logsDir(), f.Name)
	if runtime.GOOS != "darwin" {
		logDir = filepath.Join(os.Getenv("HOME"), ".cache", "Homebrew", "Logs", f.Name)
	}
	if v := os.Getenv("HOMEBREW_LOGS"); v != "" {
		logDir = filepath.Join(v, f.Name)
	}
	logs := map[string]string{}
	if fi, err := os.Stat(logDir); err == nil && fi.IsDir() {
		loadLogs(logDir, logDir, logs)
	}
	if len(logs) == 0 {
		ui.Odie("No logs.")
	}
	fi, _ := os.Stat(logDir)
	built := fi.ModTime()
	ver := osVersionString()
	full := homebrew.QualifiedFormulaName(f)
	logs[fmt.Sprintf("# %s - %s.txt", f.Name, built.Format("2006-01-02_15-04-05"))] =
		fmt.Sprintf("Homebrew build logs for %s on %s\nBuild date: %s\n", full, ver, built.Format("2006-01-02 15:04:05"))
	logs["00.config.out"] = captureSelf("config")
	logs["00.doctor.out"] = captureSelf("doctor")
	if !core {
		src, _ := formulaSource(f)
		logs["00.tap.out"] = fmt.Sprintf("Formula: %s\n    Tap: %s\n   Path: %s\n", f.Name, f.Tap, src)
	}
	if homebrew.GitHubToken() == "" {
		ui.Odie("`brew gist-logs` requires `$HOMEBREW_GITHUB_API_TOKEN` to be set!")
	}
	descr := fmt.Sprintf("%s on %s - Homebrew build logs", f.Name, ver)
	if !core {
		descr = fmt.Sprintf("%s (%s) on %s - Homebrew build logs", f.Name, full, ver)
	}
	files := map[string]any{}
	for k, v := range logs {
		files[k] = map[string]string{"content": v}
	}
	resp, status, err := githubPost("https://api.github.com/gists", map[string]any{"files": files, "description": descr, "public": !o.Has("private")})
	if err != nil {
		ui.Odie("%v", err)
	}
	if status == 404 {
		ui.Odie("Your GitHub API token likely doesn't have the `gist` scope.\nCreate a GitHub personal access token:\n  https://github.com/settings/tokens/new?scopes=gist&description=Homebrew\necho 'export HOMEBREW_GITHUB_API_TOKEN=your_token_here' >> ~/.profile")
	}
	if status >= 300 {
		ui.Odie("GitHub API: HTTP %d: %v", status, resp["message"])
	}
	url, _ := resp["html_url"].(string)
	if o.Has("new-issue") {
		tap := f.Tap
		if tap == "" {
			tap = "homebrew/core"
		}
		owner, repo := homebrew.TapRepo(tap)
		if tap == "homebrew/core" {
			owner, repo = "Homebrew", "homebrew-core"
		}
		issue, st, err := githubPost(fmt.Sprintf("https://api.github.com/repos/%s/%s/issues", owner, repo),
			map[string]any{"title": fmt.Sprintf("%s failed to build on %s", f.Name, ver), "body": url})
		if err != nil || st >= 300 {
			ui.Odie("could not create the issue: %v %v", err, issue["message"])
		}
		url, _ = issue["html_url"].(string)
	}
	if url != "" {
		fmt.Println(url)
	}
}
