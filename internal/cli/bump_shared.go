package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// Homebrew::Bump (bump.rb): opening the pull request of a bump. Its
// prepare_prs/commit_prepared_pr/sign_pr are BrewTestBot's autobump
// workflow and are not part of this.

func gitCmd(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(gitNameEmailEnv(), "GIT_TERMINAL_PROMPT=0")
	return cmd
}

// safeSystem is SystemCommand.safe_system for git in dir.
func gitSafe(dir string, args ...string) {
	cmd := gitCmd(dir, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		ui.Odie("Failure while executing; `git %s` exited with %d.", strings.Join(args, " "), exitCode(err))
	}
}

type bumpCommit struct {
	path, oldContents, message string
	additional                 []string
}

type bumpInfo struct {
	tap, branch, title, message string
	commits                     []bumpCommit
}

// bumpPRMessage is Bump.pr_message.
func bumpPRMessage(command, user string) string {
	m := ""
	if strings.TrimSpace(user) != "" {
		m = user + "\n\n---\n\n"
	}
	return m + "Created with `brew " + command + "`."
}

// aliasUpdatePair is Bump.alias_update_pair.
func aliasUpdatePair(aliases []string, newVersion string) []string {
	var versioned string
	for _, a := range aliases {
		if regexp.MustCompile(`^.*@\d+(\.\d+)?$`).MatchString(a) {
			versioned = a
			break
		}
	}
	if versioned == "" {
		return nil
	}
	parts := strings.SplitN(versioned, "@", 2)
	name, old := parts[0], parts[1]
	re := regexp.MustCompile(`^\d+\.\d+`)
	if len(strings.Split(old, ".")) == 1 {
		re = regexp.MustCompile(`^\d+`)
	}
	nv := re.FindString(newVersion)
	if nv == "" || version.Compare(nv, old) <= 0 {
		return nil
	}
	return []string{versioned, name + "@" + nv}
}

func addAuthTokenToURL(u string) string {
	if ghCredentialsType() == "env_token" {
		return strings.Replace(u, "https://github.com/", "https://x-access-token:"+os.Getenv("HOMEBREW_GITHUB_API_TOKEN")+"@github.com/", 1)
	}
	return u
}

func redactedURL(u string) string {
	if t := homebrew.GitHubToken(); t != "" {
		u = strings.ReplaceAll(u, t, "******")
	}
	return u
}

// forkedRepoInfo is Bump.forked_repo_info!.
func forkedRepoInfo(repo, org string) (string, string, error) {
	data := map[string]any{}
	if org != "" {
		data["organization"] = org
	}
	resp, err := ghOpenRESTMap(ghAPIURL+"/repos/"+repo+"/forks", data)
	if err != nil {
		return "", "", err
	}
	name := strings.SplitN(repo, "/", 2)[1]
	user := org
	if user == "" {
		if me, err := ghOpenRESTMap(ghAPIURL+"/user", nil); err == nil {
			user = fmt.Sprint(me["login"])
		}
	}
	for {
		if m, err := ghOpenRESTMap(ghAPIURL+"/repos/"+user+"/"+name, nil); err == nil && m["message"] != "Not Found" {
			break
		} else if err != nil && !ghNotFound(err) {
			return "", "", err
		}
		time.Sleep(time.Second)
	}
	remote := ""
	if exec.Command("git", "config", "--local", "--get-regexp", `remote..*.url`, "git@github.com:.*").Run() == nil {
		remote = fmt.Sprint(resp["ssh_url"])
	} else {
		remote = addAuthTokenToURL(fmt.Sprint(resp["clone_url"]))
	}
	owner, _ := resp["owner"].(map[string]any)
	return remote, fmt.Sprint(owner["login"]), nil
}

func restoreCommits(commits []bumpCommit) {
	for _, c := range commits {
		_ = writeKeepingMode(c.path, []byte(c.oldContents))
	}
}

// bumpCreatePR is Bump.create_pr; it returns the pull request's URL.
func bumpCreatePR(info bumpInfo, dryRun, noFork bool, forkOrg string, commit bool) string {
	dir := homebrew.LocalTapPath(info.tap)
	repo := tapRemoteRepository(dir)
	if repo == "" {
		ui.Odie("The tap %s does not have a remote repository!", info.tap)
	}
	remoteBranch := strings.TrimPrefix(strings.TrimSpace(gitOut(dir, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD")), "origin/")
	if remoteBranch == "" {
		ui.Odie("The tap %s does not have a default branch!", info.tap)
	}
	var remoteURL, username string
	if noFork {
		remoteURL = addAuthTokenToURL(strings.TrimSpace(gitOut(dir, "remote", "get-url", "--push", "origin")))
		username = strings.SplitN(info.tap, "/", 2)[0]
	} else {
		var err error
		remoteURL, username, err = forkedRepoInfo(repo, forkOrg)
		if err != nil {
			restoreCommits(info.commits)
			ui.Odie("Unable to fork: %v!", err)
		}
	}
	gitDir := strings.TrimSpace(gitOut(dir, "rev-parse", "--git-dir"))
	if gitDir != "" && !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	shallow := gitDir != "" && fileExists(filepath.Join(gitDir, "shallow"))
	if !dryRun {
		if !commit && shallow {
			gitSafe(dir, "fetch", "--unshallow", "origin")
		}
		if !commit {
			gitSafe(dir, "checkout", "--no-track", "-b", info.branch, "origin/"+remoteBranch)
		}
	}
	for _, c := range info.commits {
		files := append([]string{c.path}, c.additional...)
		if dryRun {
			ui.Ohai("git checkout --no-track -b %s origin/%s", info.branch, remoteBranch)
			if shallow {
				ui.Ohai("git fetch --unshallow origin")
			}
			ui.Ohai("git add %s", strings.Join(files, " "))
			ui.Ohai("git commit --no-edit --verbose --message='%s' -- %s", c.message, strings.Join(files, " "))
			ui.Ohai("git push --set-upstream %s %s:%s", redactedURL(remoteURL), info.branch, info.branch)
			ui.Ohai("git checkout --quiet -")
			ui.Ohai("create pull request with GitHub API (base branch: %s)", remoteBranch)
			continue
		}
		cdir := filepath.Dir(c.path)
		gitSafe(cdir, append([]string{"add", "--"}, files...)...)
		gitSafe(cdir, append([]string{"commit", "--no-edit", "--verbose", "--message=" + c.message, "--"}, files...)...)
	}
	if commit || dryRun || remoteURL == "" {
		return ""
	}
	gitSafe(dir, "push", "--set-upstream", remoteURL, info.branch+":"+info.branch)
	gitSafe(dir, "checkout", "--quiet", "-")
	pr, err := ghOpenRESTMap(ghAPIURL+"/repos/"+repo+"/pulls", map[string]any{"title": info.title,
		"head": username + ":" + info.branch, "base": remoteBranch, "body": info.message, "maintainer_can_modify": true})
	if err != nil {
		restoreCommits(info.commits)
		ui.Odie("Unable to open pull request for %s: %v!", repo, err)
	}
	return fmt.Sprint(pr["html_url"])
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// tapAllowBump is Tap#allow_bump?.
func tapAllowBump(tap, name string) bool {
	if os.Getenv("HOMEBREW_TEST_BOT_AUTOBUMP") != "" || !homebrew.OfficialTap(tap) {
		return true
	}
	return !tapAutobumpList(tap)[name]
}

// tapAutobumpList is Tap#autobump: the API's autobumped packages for the
// official taps (falling back to .github/autobump.txt).
func tapAutobumpList(tap string) map[string]bool {
	out := map[string]bool{}
	src := homebrew.FormulaAPI
	if tap == "homebrew/cask" {
		src = homebrew.CaskAPI
	}
	if tap == "homebrew/core" || tap == "homebrew/cask" {
		for _, raw := range src.All() {
			var m map[string]any
			if json.Unmarshal(raw, &m) != nil {
				continue
			}
			if m["disabled"] == true {
				if v, _ := m["variations"].(map[string]any); len(v) == 0 {
					continue
				}
			}
			if v, _ := m["variations"].(map[string]any); len(v) > 0 {
				all := true
				for _, x := range v {
					xm, _ := x.(map[string]any)
					d, ok := xm["disabled"]
					if !ok {
						d = m["disabled"]
					}
					if d != true {
						all = false
					}
				}
				if all {
					continue
				}
			}
			if m["skip_livecheck"] == true || m["autobump"] != true {
				continue
			}
			key := "name"
			if tap == "homebrew/cask" {
				key = "token"
			}
			out[fmt.Sprint(m[key])] = true
		}
	}
	if len(out) == 0 {
		for n := range tapAutobump(tap) {
			out[n] = true
		}
	}
	return out
}

func nowUnix() int64 { return time.Now().Unix() }
