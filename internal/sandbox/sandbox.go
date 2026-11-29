// Package sandbox runs a command with limited reads, writes and network
// access: Homebrew's build sandbox (Library/Homebrew/sandbox.rb), with its
// rules and helpers, enforced the way mise sandboxes `mise exec` — Landlock
// and seccomp on Linux, Seatbelt (sandbox-exec) on macOS.
package sandbox

import (
	"os"
	"path/filepath"
	"strings"
)

// PathType is how a rule's path matches.
type PathType int

const (
	Literal PathType = iota // the path itself
	Subpath                 // the path and everything below it
	Regex                   // a Seatbelt regular expression (macOS only)
)

type rule struct {
	allow    bool
	op       string // "file-read*", "file-write*", "file-write-setugid", "file-write-mode", "network*", "process-exec"
	path     string // "" for a rule without a filter
	typ      PathType
	modifier string
}

// Sandbox is a profile under construction (Homebrew's Sandbox instance).
type Sandbox struct {
	rules   []rule
	Env     Env
	Warn    func(format string, a ...any) // Homebrew's opoo
	Logfile string                        // where denials are recorded (macOS)
}

// Env holds the Homebrew paths the profile helpers refer to.
type Env struct {
	Prefix, Repository, Cache, Logs, Temp string
	BrewFile                              string   // HOMEBREW_BREW_FILE: the brew executable
	Readable                              []string // other paths the sandboxed code must read (mise-brew itself)
	Home                                  string
}

// New is an empty profile.
func New(env Env) *Sandbox {
	if env.Home == "" {
		env.Home, _ = os.UserHomeDir()
	}
	return &Sandbox{Env: env, Warn: func(string, ...any) {}}
}

func (s *Sandbox) add(allow bool, op, path string, t PathType, modifier string) {
	if path != "" && t != Regex {
		path = expandRealpath(path)
	}
	s.rules = append(s.rules, rule{allow: allow, op: op, path: path, typ: t, modifier: modifier})
}

// expandRealpath resolves the symlinks in the existing part of a path.
func expandRealpath(p string) string {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(expandRealpath(parent), filepath.Base(p))
}

func (s *Sandbox) AllowRead(path string, t PathType) { s.add(true, "file-read*", path, t, "") }
func (s *Sandbox) DenyRead(path string, t PathType)  { s.add(false, "file-read*", path, t, "") }
func (s *Sandbox) DenyReadPath(path string)          { s.DenyRead(path, Subpath) }

func (s *Sandbox) AllowReadIfExists(path string, t PathType) {
	if path != "" && exists(path) {
		s.AllowRead(path, t)
	}
}

func (s *Sandbox) AllowWrite(path string, t PathType) {
	s.add(true, "file-write*", path, t, "")
	s.add(true, "file-write-setugid", path, t, "")
	s.add(true, "file-write-mode", path, t, "")
}

func (s *Sandbox) DenyWrite(path string, t PathType) { s.add(false, "file-write*", path, t, "") }
func (s *Sandbox) AllowWritePath(path string)        { s.AllowWrite(path, Subpath) }
func (s *Sandbox) DenyWritePath(path string)         { s.DenyWrite(path, Subpath) }

func (s *Sandbox) AllowWritePathIfExists(path string) {
	if path != "" && exists(path) {
		s.AllowWritePath(path)
	}
}

func (s *Sandbox) AllowProcessExec(path string, noSandbox bool) {
	m := ""
	if noSandbox {
		m = "no-sandbox"
	}
	s.add(true, "process-exec", path, Literal, m)
}

func (s *Sandbox) AllowNetwork(path string, t PathType) { s.add(true, "network*", path, t, "") }
func (s *Sandbox) DenyAllNetwork()                      { s.add(false, "network*", "", Literal, "") }

// AllowWriteTempAndCache lets the command write HOMEBREW_TEMP (and the
// system's temporary directories) and HOMEBREW_CACHE.
func (s *Sandbox) AllowWriteTempAndCache() {
	s.AllowWriteSystemTemp()
	s.AllowWritePath(s.Env.Cache)
}

// AllowWriteCellar lets a formula's build write its rack, etc and var.
func (s *Sandbox) AllowWriteCellar(name string) {
	s.AllowWritePath(filepath.Join(s.Env.Prefix, "Cellar", name))
	s.AllowWritePath(filepath.Join(s.Env.Prefix, "etc"))
	s.AllowWritePath(filepath.Join(s.Env.Prefix, "var"))
}

// AllowWriteLog lets a formula write its logs directory.
func (s *Sandbox) AllowWriteLog(logs string) { s.AllowWritePath(logs) }

// ProtectHomebrewState keeps sandboxed code away from Homebrew's locks
// (after AllowWriteCellar, whose var tree contains them).
func (s *Sandbox) ProtectHomebrewState() {
	if !FullWriteIsolation() {
		return // Landlock can't exclude locks without preventing new directories under var
	}
	locks := filepath.Join(s.Env.Prefix, "var", "homebrew", "locks")
	s.DenyWritePath(locks)
	s.DenyReadPath(locks)
}

// DenyWriteHomebrewRepository protects brew itself.
func (s *Sandbox) DenyWriteHomebrewRepository() {
	if s.Env.BrewFile != "" {
		s.DenyWrite(s.Env.BrewFile, Literal)
	}
	repo := s.Env.Repository
	if repo == "" {
		return
	}
	if within(expandRealpath(s.Env.Prefix), expandRealpath(repo)) {
		s.DenyWritePath(filepath.Join(repo, "Library"))
		s.DenyWritePath(filepath.Join(repo, ".git"))
	} else {
		s.DenyWritePath(repo)
	}
}

// AddInstallHookRules are the post-install sandbox's.
func (s *Sandbox) AddInstallHookRules(networkAllowed bool) {
	s.AllowWriteTempAndCache()
	s.DenyWriteHomebrewRepository()
	s.DenyReadHome(false)
	if !networkAllowed {
		s.DenyAllNetwork()
	}
}

// gitCredentialPaths stay readable for Git downloads.
var gitCredentialPaths = []string{".ssh", ".gitconfig", ".git-credentials", ".config/gh", ".netrc"}

// personalPaths are what is denied in $HOME when $HOME must stay readable.
var personalPaths = []string{
	".aws", ".azure", ".boto", ".docker", ".config/fish", ".config/gcloud", ".config/huggingface", ".config/pip",
	".config/pypoetry", ".config/rclone", ".config/containers/auth.json", ".config/composer/auth.json",
	".config/sops/age/keys.txt", ".gnupg", ".gsutil", ".kube", ".npmrc", ".yarnrc", ".yarnrc.yml", ".pnpmrc",
	".bunfig.toml", ".pypirc", ".pip", ".poetry", ".local/share/pypoetry", ".gem/credentials", ".bundle/config",
	".cargo/credentials", ".cargo/credentials.toml", ".composer/auth.json", ".condarc", ".m2/settings.xml",
	".gradle/gradle.properties", ".sbt/1.0/credentials.sbt", ".terraform.d/credentials.tfrc.json",
	".pulumi/credentials.json", ".oci/config", ".huggingface/token", ".cache/huggingface/token", ".claude",
	".claude.json", ".kiro", ".bash_login", ".bash_logout", ".bash_profile", ".bashrc", ".bash_history", ".profile",
	".zlogin", ".zlogout", ".zprofile", ".zshenv", ".zshrc", ".zsh_history", ".python_history", ".mysql_history",
	".psql_history", ".env", ".env.local", "Documents", "Movies", "Music", "Pictures", "Library/Keychains",
	"Library/Mobile Documents", "Library/CloudStorage", "Dropbox", "Google Drive", "OneDrive",
}

// DenyReadHome hides $HOME from the command. When a path the command needs
// (the prefix, the cache, mise-brew itself, CI workspaces) is inside it,
// only credentials and personal data are hidden instead; git keeps Git's
// credentials readable for downloads.
func (s *Sandbox) DenyReadHome(git bool) {
	home := expandRealpath(s.Env.Home)
	if home == "" || home == "/" {
		return
	}
	var readable []string
	for _, p := range append([]string{s.Env.Prefix, s.Env.Repository, s.Env.Cache, s.Env.Logs, s.Env.Temp,
		os.Getenv("GITHUB_WORKSPACE"), os.Getenv("RUNNER_WORKSPACE"), os.Getenv("RUNNER_TEMP")}, s.Env.Readable...) {
		if p == "" {
			continue
		}
		readable = append(readable, filepath.Clean(p))
		if r, err := filepath.EvalSymlinks(p); err == nil {
			readable = append(readable, r)
		}
	}
	for _, p := range homeWritePaths(s.Env.Home) {
		if exists(p) {
			readable = append(readable, p)
		}
	}
	needsHome := git
	for _, p := range readable {
		if within(p, home) {
			needsHome = true
		}
	}
	if !needsHome {
		s.DenyReadPath(home)
		return
	}
	isGit := map[string]bool{}
	for _, p := range gitCredentialPaths {
		isGit[p] = true
	}
	for _, rel := range append(append([]string{}, gitCredentialPaths...), personalPaths...) {
		if git && isGit[rel] {
			continue
		}
		p := filepath.Join(home, rel)
		if !exists(p) {
			continue
		}
		p = expandRealpath(p)
		if !within(p, home) {
			continue
		}
		blocked := ""
		for _, r := range readable {
			if within(r, p) {
				blocked = r
				break
			}
		}
		if blocked != "" {
			s.Warn("The sandbox cannot prevent formulae from reading:\n  %s\nbecause this required path is inside it:\n  %s\nFormulae may access personal data in this directory.", p, blocked)
			continue
		}
		s.DenyReadPath(p)
	}
	if git {
		for _, rel := range gitCredentialPaths {
			p := filepath.Join(home, rel)
			if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
					s.AllowRead(p, Literal)
				}
			}
		}
	}
}

// within reports whether p is dir or below it.
func within(p, dir string) bool {
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// deniesAllNetwork reports a filter-less network deny rule.
func (s *Sandbox) deniesAllNetwork() bool {
	for _, r := range s.rules {
		if !r.allow && r.op == "network*" && r.path == "" {
			return true
		}
	}
	return false
}

// paths lists the paths of rules that match allow and start with op.
func (s *Sandbox) paths(allow bool, op string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range s.rules {
		if r.allow == allow && strings.HasPrefix(r.op, op) && r.path != "" && r.typ != Regex && !seen[r.path] {
			seen[r.path] = true
			out = append(out, r.path)
		}
	}
	return out
}

// sandboxEnvironment is what the command sees as its temporary directory.
func (s *Sandbox) sandboxEnvironment(tmpdir string) map[string]string {
	s.AllowRead(tmpdir, Subpath)
	s.AllowWritePath(tmpdir)
	s.AllowNetwork(tmpdir, Subpath)
	return map[string]string{"HOMEBREW_TEMP": tmpdir, "TMPDIR": tmpdir, "TEMP": tmpdir, "TMP": tmpdir}
}
