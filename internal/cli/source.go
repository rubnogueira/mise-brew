package cli

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew source` (cmd/source.rb): a formula's source repository, from its
// head URL, stable URL or homepage, opened in the browser.

var (
	githubRepoRe    = regexp.MustCompile(`https?://github\.com/([\w.-]+)/([\w.-]+)(?:/.*)?`)
	gitlabRepoRe    = regexp.MustCompile(`https?://gitlab\.com/((?:[\w.-]+/)*?[\w.-]+)(?:/-/|\.git|/archive/)`)
	bitbucketRepoRe = regexp.MustCompile(`https?://bitbucket\.org/([\w.-]+)/([\w.-]+)(?:/.*)?`)
	codebergRepoRe  = regexp.MustCompile(`https?://codeberg\.org/([\w.-]+)/([\w.-]+)(?:/.*)?`)
	sourcehutRepoRe = regexp.MustCompile(`https?://(?:git\.)?sr\.ht/~([\w.-]+)/([\w.-]+)(?:/.*)?`)
	pypiFileRe      = regexp.MustCompile(`https?://files\.pythonhosted\.org/packages(?:/[^/]+)+/(.+)-.*?(?:\.tar\.[a-z0-9]+|\.[a-z0-9]+)`)
	npmRegistryRe   = regexp.MustCompile(`https?://registry\.npmjs\.org/((?:@[\w.-]+/)?[\w.-]+)/`)
)

func urlToRepo(u string) string {
	two := func(re *regexp.Regexp, host string) string {
		if m := re.FindStringSubmatch(u); m != nil {
			return host + m[1] + "/" + strings.TrimSuffix(m[2], ".git")
		}
		return ""
	}
	if r := two(githubRepoRe, "https://github.com/"); r != "" {
		return r
	}
	if m := gitlabRepoRe.FindStringSubmatch(u); m != nil {
		return "https://gitlab.com/" + strings.TrimSuffix(m[1], ".git")
	}
	for _, c := range []struct {
		re   *regexp.Regexp
		host string
	}{{bitbucketRepoRe, "https://bitbucket.org/"}, {codebergRepoRe, "https://codeberg.org/"}, {sourcehutRepoRe, "https://sr.ht/~"}} {
		if r := two(c.re, c.host); r != "" {
			return r
		}
	}
	if m := pypiFileRe.FindStringSubmatch(u); m != nil {
		name := regexp.MustCompile(`%20|_`).ReplaceAllString(m[1], "-")
		if b, err := homebrew.HttpGet("https://pypi.org/pypi/"+name+"/json", ""); err == nil {
			var j struct {
				Info struct {
					ProjectURLs map[string]string `json:"project_urls"`
				} `json:"info"`
			}
			if json.Unmarshal(b, &j) == nil {
				pu := map[string]string{}
				for k, v := range j.Info.ProjectURLs {
					pu[strings.ToLower(k)] = v
				}
				if r := pu["repository"]; r != "" {
					return r
				}
				if r := pu["source"]; r != "" {
					return r
				}
				return urlToRepo(pu["homepage"])
			}
		}
		return ""
	}
	if m := npmRegistryRe.FindStringSubmatch(u); m != nil {
		if b, err := homebrew.HttpGet("https://registry.npmjs.org/"+url.PathEscape(m[1])+"/latest", ""); err == nil {
			var j struct {
				Repository struct {
					URL string `json:"url"`
				} `json:"repository"`
			}
			if json.Unmarshal(b, &j) == nil && j.Repository.URL != "" {
				return strings.TrimPrefix(j.Repository.URL, "git+")
			}
		}
	}
	return ""
}

func browserOpen(urls ...string) {
	browser := os.Getenv("HOMEBREW_BROWSER")
	if browser == "" {
		browser = os.Getenv("BROWSER")
	}
	if browser == "" {
		browser = map[bool]string{true: "open", false: "xdg-open"}[runtime.GOOS == "darwin"]
	}
	cmd := exec.Command(browser, urls...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		ui.Odie("Failure while executing; `%s %s` exited with %d.", browser, strings.Join(urls, " "), exitCode(err))
	}
}

func cmdSource(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) == 0 {
		browserOpen("https://github.com/Homebrew/brew")
		return
	}
	var urls []string
	for _, n := range o.Pos {
		ref := resolvePackage(n, o.withFlag("formula", ""))
		f := ref.f
		repo := ""
		for _, u := range []string{f.URLs.Head.URL, f.URLs.Stable.URL, f.Homepage} {
			if u != "" {
				if repo = urlToRepo(u); repo != "" {
					break
				}
			}
		}
		if repo == "" {
			ui.Opoo("Could not determine repository URL for %s", f.Name)
			continue
		}
		os.Stdout.WriteString("Opening repository for " + f.Name + "\n")
		urls = append(urls, repo)
	}
	if len(urls) > 0 {
		browserOpen(urls...)
	}
}
