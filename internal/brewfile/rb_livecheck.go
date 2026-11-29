package brewfile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// __mb_livecheck(op, ...): the network side of livecheck strategies, done as
// Homebrew does it (curl with Homebrew's arguments, git ls-remote, the
// GitHub REST API), and loading the formulae and casks livecheck blocks
// reference.
//
//	"page", url, options  → {content:, final_url:} or {messages: [...]}
//	"headers", url, options → [response headers hash, ...]
//	"ls_remote", url      → {content:, messages:}
//	"github", url         → the response body (raises on an HTTP error)
//	"load", kind, name    → the referenced formula (an instance) or cask
//	"user_agent", which   → Homebrew's curl or browser user agent

// HomebrewVersion is what mise-brew reports as HOMEBREW_VERSION.
const HomebrewVersion = "5.1.15"

const fakeSafariUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.0 Safari/605.1.15"

var curlVersionRe = regexp.MustCompile(`curl (\d+(?:\.\d+)+)`)

// homebrewCurlUserAgent is HOMEBREW_USER_AGENT_CURL.
func homebrewCurlUserAgent() string {
	if v := os.Getenv("HOMEBREW_USER_AGENT_CURL"); v != "" {
		return v
	}
	system, osv := "Linux", ""
	if runtime.GOOS == "darwin" {
		system = "Macintosh"
		if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
			osv = "Mac OS X " + strings.TrimSpace(string(out))
		}
	} else if b, err := os.ReadFile("/etc/os-release"); err == nil {
		if m := regexp.MustCompile(`(?m)^PRETTY_NAME="?([^"\n]+)`).FindSubmatch(b); m != nil {
			osv = string(m[1])
		}
	}
	proc := map[string]string{"amd64": "x86_64", "arm64": "arm64"}[runtime.GOARCH]
	if proc == "" {
		proc = runtime.GOARCH
	}
	curl := "curl/8.7.1"
	if out, err := exec.Command("curl", "--version").Output(); err == nil {
		if m := curlVersionRe.FindStringSubmatch(string(out)); m != nil {
			curl = "curl/" + m[1]
		}
	}
	return fmt.Sprintf("Homebrew/%s (%s; %s %s) %s", HomebrewVersion, system, proc, osv, curl)
}

func (in *rbInterp) hashGet(h rbValue, k string) rbValue {
	hh, ok := h.(*rbHash)
	if !ok {
		return nil
	}
	if v, ok := hh.get(rbSym(k)); ok {
		return v
	}
	if v, ok := hh.get(k); ok {
		return v
	}
	return nil
}

// curlArgs is Utils::Curl.curl_args for livecheck's requests.
func (in *rbInterp) curlArgs(opts rbValue, userAgent rbValue) []string {
	args := []string{"--disable"}
	if rc := os.Getenv("HOMEBREW_CURLRC"); strings.HasPrefix(rc, "/") {
		args = []string{"--disable", "--config", rc}
	} else if rc != "" {
		args = nil
	}
	cookie := os.DevNull
	if c, ok := in.hashGet(opts, "cookies").(*rbHash); ok && len(c.keys) > 0 {
		var parts []string
		for i, k := range c.keys {
			parts = append(parts, in.toS(k)+"="+in.toS(c.vals[i]))
		}
		cookie = strings.Join(parts, ";")
	}
	args = append(args, "--cookie", cookie, "--globoff", "--show-error")
	ua := homebrewCurlUserAgent()
	switch v := userAgent.(type) {
	case rbSym:
		if v == "browser" || v == "fake" {
			ua = fakeSafariUA
		} else if v == "curl" {
			ua = ""
		}
	case string:
		ua = v
	}
	if ua != "" {
		args = append(args, "--user-agent", ua)
	}
	args = append(args, "--header", "Accept-Language: en")
	switch h := in.hashGet(opts, "header").(type) {
	case string:
		args = append(args, "--header", h)
	case *rbArray:
		for _, x := range h.v {
			args = append(args, "--header", strings.TrimSpace(in.toS(x)))
		}
	}
	args = append(args, "--fail", "--silent", "--connect-timeout", "10", "--max-time", "15")
	if r := in.hashGet(opts, "referer"); r != nil && in.toS(r) != "" {
		args = append(args, "--referer", in.toS(r))
	}
	return args
}

func (in *rbInterp) postArgs(opts rbValue) []string {
	var args []string
	if f, ok := in.hashGet(opts, "post_form").(*rbHash); ok && len(f.keys) > 0 {
		v := url.Values{}
		for i, k := range f.keys {
			v.Add(in.toS(k), in.toS(f.vals[i]))
		}
		args = []string{"--data", v.Encode()}
	} else if j := in.hashGet(opts, "post_json"); j != nil {
		args = []string{"--json", in.jsonGenerate(j, false, 0)}
	}
	if len(args) == 0 {
		return nil
	}
	args = append(args, "--header", fmt.Sprintf("Content-Length: %d", len(args[1])))
	return append([]string{"--request", "POST"}, args...)
}

func runCurl(args []string) (string, string, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "curl", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if err != nil {
		code = 1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	return out.String(), errb.String(), code
}

var httpStatusLine = regexp.MustCompile(`^HTTP/\S+ (\d{3})`)

type curlResponse struct {
	status  string
	headers [][2]string
}

// parseCurlOutput is Utils::Curl#parse_curl_output: the responses at the
// start of `curl --include` output, then the body.
func parseCurlOutput(out string, maxIterations int) ([]curlResponse, string) {
	var responses []curlResponse
	for i := 0; i < maxIterations && httpStatusLine.MatchString(out); i++ {
		end := strings.Index(out, "\r\n\r\n")
		sep := 4
		if end < 0 {
			if end = strings.Index(out, "\n\n"); end < 0 {
				break
			}
			sep = 2
		}
		block := out[:end]
		out = out[end+sep:]
		lines := strings.Split(strings.ReplaceAll(block, "\r\n", "\n"), "\n")
		r := curlResponse{status: httpStatusLine.FindStringSubmatch(lines[0])[1]}
		for _, l := range lines[1:] {
			if k, v, ok := strings.Cut(l, ":"); ok {
				r.headers = append(r.headers, [2]string{strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)})
			}
		}
		responses = append(responses, r)
	}
	return responses, out
}

func lastLocation(responses []curlResponse, base string) string {
	loc := ""
	for _, r := range responses {
		for _, h := range r.headers {
			if h[0] == "location" {
				loc = h[1]
			}
		}
	}
	if loc == "" {
		return ""
	}
	if b, err := url.Parse(base); err == nil {
		if l, err := b.Parse(loc); err == nil {
			return l.String()
		}
	}
	return loc
}

func (in *rbInterp) mbLivecheck(args []rbValue, line int) rbValue {
	op := in.toS(args[0])
	arg := func(i int) rbValue {
		if i < len(args) {
			return args[i]
		}
		return nil
	}
	switch op {
	case "user_agent":
		if in.toS(arg(1)) == "browser" {
			return fakeSafariUA
		}
		return homebrewCurlUserAgent()
	case "page":
		u, opts := in.toS(arg(1)), arg(2)
		agents := []rbValue{rbSym("default"), rbSym("browser")}
		if ua := in.hashGet(opts, "user_agent"); ua != nil {
			agents = []rbValue{ua}
		}
		extra := []string{"--include", "--location", "--max-redirs", "5", "--proto-redir", "=https", "--silent"}
		if c := in.hashGet(opts, "compressed"); c != false {
			extra = append(extra, "--compressed")
		}
		stderr := ""
		for _, ua := range agents {
			a := append(append(append(in.postArgs(opts), "--fail-with-body"), extra...), u)
			a = append(in.curlArgs(opts, ua), a...)
			// --fail-with-body replaces curl_args' --fail
			for i := range a {
				if a[i] == "--fail" {
					a = append(a[:i], a[i+1:]...)
					break
				}
			}
			var out string
			var code int
			in.blocking(func() { out, stderr, code = runCurl(a) })
			if code != 0 {
				continue
			}
			responses, body := parseCurlOutput(strings.ToValidUTF8(out, "�"), 6)
			h := newHash()
			h.set(rbSym("content"), body)
			if fu := lastLocation(responses, u); fu != "" && fu != u {
				h.set(rbSym("final_url"), fu)
			}
			return h
		}
		var msgs []rbValue
		for _, m := range regexp.MustCompile(`(?m)^curl:.+$`).FindAllString(stderr, -1) {
			msgs = append(msgs, m)
		}
		if len(msgs) == 0 {
			msgs = []rbValue{"cURL failed without a detectable error"}
		}
		h := newHash()
		h.set(rbSym("messages"), &rbArray{v: msgs})
		return h
	case "headers":
		u, opts := in.toS(arg(1)), arg(2)
		agents := []rbValue{rbSym("default"), rbSym("browser")}
		if ua := in.hashGet(opts, "user_agent"); ua != nil {
			agents = []rbValue{ua}
		}
		post := in.postArgs(opts)
		out := &rbArray{}
		for _, ua := range agents {
			base := []string{"--fail", "--location", "--silent"}
			if len(post) > 0 {
				base = append(base, "--dump-header", "-")
			} else {
				base = append(base, "--head")
			}
			a := append(append(append(in.curlArgs(opts, ua), base...), post...), "--max-redirs", "5", "--proto-redir", "=https", u)
			var stdout string
			var code int
			in.blocking(func() { stdout, _, code = runCurl(a) })
			if code != 0 && len(post) == 0 {
				// some servers refuse HEAD: retry as GET, keeping the headers
				a = append(append(append(in.curlArgs(opts, ua), "--fail", "--location", "--silent", "--dump-header", "-", "--output", os.DevNull, "--request", "GET"), "--max-redirs", "5", "--proto-redir", "=https"), u)
				in.blocking(func() { stdout, _, code = runCurl(a) })
			}
			if code != 0 {
				continue
			}
			responses, _ := parseCurlOutput(stdout, 6)
			for _, r := range responses {
				h := newHash()
				for _, kv := range r.headers {
					if old, ok := h.get(kv[0]); ok {
						switch o := old.(type) {
						case *rbArray:
							o.v = append(o.v, kv[1])
						default:
							h.set(kv[0], &rbArray{v: []rbValue{o, kv[1]}})
						}
						continue
					}
					h.set(kv[0], kv[1])
				}
				out.v = append(out.v, h)
			}
			if len(out.v) > 0 {
				break
			}
		}
		return out
	case "ls_remote":
		u := in.toS(arg(1))
		h := newHash()
		var stdout, stderr bytes.Buffer
		var err error
		in.blocking(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "git", "ls-remote", "--tags", "--end-of-options", u)
			cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err = cmd.Run()
			if ctx.Err() != nil {
				err = ctx.Err()
			}
		})
		if err == context.DeadlineExceeded {
			h.set(rbSym("messages"), &rbArray{v: []rbValue{"git ls-remote timed out after 20 seconds."}})
			return h
		}
		if stdout.Len() > 0 {
			h.set(rbSym("content"), stdout.String())
		}
		if stderr.Len() > 0 {
			var msgs []rbValue
			for _, l := range strings.Split(strings.TrimRight(stderr.String(), "\n"), "\n") {
				msgs = append(msgs, l)
			}
			h.set(rbSym("messages"), &rbArray{v: msgs})
		}
		return h
	case "head_commit":
		var out []byte
		in.blocking(func() {
			cmd := exec.Command("git", "ls-remote", "--end-of-options", in.toS(arg(1)), "HEAD")
			cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
			out, _ = cmd.Output()
		})
		f := strings.Fields(string(out))
		if len(f) == 0 {
			return nil
		}
		return f[0][:min(7, len(f[0]))]
	case "github":
		u := in.toS(arg(1))
		var body []byte
		var status int
		var err error
		in.blocking(func() { body, status, err = githubGet(u) })
		if err != nil {
			in.raise("RuntimeError", line, "%v", err)
		}
		if status >= 400 {
			msg := ""
			var j struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(body, &j) == nil {
				msg = j.Message
			}
			in.raise("GitHub::API::HTTPNotFoundError", line, "%s", strings.TrimSpace(fmt.Sprintf("%s %d", msg, status)))
		}
		return string(body)
	case "load":
		return in.livecheckLoad(in.toS(arg(1)), in.toS(arg(2)), line)
	}
	in.raise("ArgumentError", line, "unknown __mb_livecheck operation %q", op)
	return nil
}

// livecheckLoad evaluates a referenced formula or cask in this interpreter.
func (in *rbInterp) livecheckLoad(kind, name string, line int) rbValue {
	if in.run == nil || in.run.LivecheckSource == nil {
		in.raise("RuntimeError", line, "livecheck %s %s not found", kind, name)
	}
	src, path, _, full, err := in.run.LivecheckSource(kind, name)
	if err != nil {
		in.raise("RuntimeError", line, "%v", err)
	}
	short := full[strings.LastIndex(full, "/")+1:]
	if kind == "cask" {
		saved := in.gvars["$misebrew_cask"]
		in.evalSource(src, path, newScope(nil, &frame{name: "<main>"}))
		c := in.gvars["$misebrew_cask"]
		in.gvars["$misebrew_cask"] = saved
		return c
	}
	in.evalSource(src, path, newScope(nil, &frame{name: "<main>"}))
	base, _ := in.consts["Formula"].(*rbUserClass)
	klass := in.formulaClass(base, short)
	if klass == nil {
		in.raise("RuntimeError", line, "%s: no Formula subclass found", full)
	}
	f := in.callClass(klass, "new", nil, nil, line)
	if inst, ok := f.(*rbInstance); ok {
		inst.ivars["@misebrew_full_name"] = full
	}
	return f
}

// githubGet is GitHub::API.open_rest: the REST API with a token when one is set.
func githubGet(u string) ([]byte, int, error) {
	args := []string{"--disable", "--silent", "--location", "--header", "Accept: application/vnd.github+json",
		"--header", "X-GitHub-Api-Version: 2022-11-28", "--user-agent", homebrewCurlUserAgent(), "--write-out", "\n%{http_code}"}
	for _, k := range []string{"HOMEBREW_GITHUB_API_TOKEN", "GITHUB_TOKEN", "GH_TOKEN"} {
		if t := os.Getenv(k); t != "" {
			args = append(args, "--header", "Authorization: Bearer "+t)
			break
		}
	}
	out, stderr, code := runCurl(append(args, u))
	if code != 0 {
		return nil, 0, fmt.Errorf("curl %s failed: %s", u, strings.TrimSpace(stderr))
	}
	i := strings.LastIndex(out, "\n")
	status := 0
	fmt.Sscanf(out[i+1:], "%d", &status)
	return []byte(out[:i]), status, nil
}
