package brewfile

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/rubnogueira/mise-brew/internal/paths"
)

// PathOptions are the inputs of Homebrew's Bundle::Brewfile.path. The
// functions default to the real environment and filesystem; they are fields
// so Homebrew's own spec can drive them (see test/homebrew).
type PathOptions struct {
	File               string // --file
	Global             bool   // --global
	DashWritesToStdout bool   // `dump`: --file=- is stdout, not stdin

	Getenv    func(string) string
	Home      string // Dir.home
	Cwd       string // Dir.pwd
	FileExist func(string) bool
	DirExist  func(string) bool
}

// UserConfigHome is HOMEBREW_USER_CONFIG_HOME as bin/brew sets it.
func UserConfigHome(getenv func(string) string, home string) string {
	if v := getenv("HOMEBREW_USER_CONFIG_HOME"); v != "" {
		return v
	}
	if x := getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "homebrew")
	}
	if x := getenv("HOMEBREW_XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "homebrew")
	}
	return filepath.Join(home, ".homebrew")
}

// Path resolves the Brewfile `brew bundle` reads or writes, like
// Bundle::Brewfile.path: --global wins over --file, then --file, then
// HOMEBREW_BUNDLE_FILE, then ./Brewfile. The result is absolute; "-" is
// /dev/stdin (/dev/stdout for dump).
func Path(o PathOptions) (string, error) {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Home == "" {
		o.Home = paths.HomeDir()
	}
	if o.Cwd == "" {
		o.Cwd, _ = os.Getwd()
	}
	if o.FileExist == nil {
		o.FileExist = func(p string) bool { _, err := os.Stat(p); return err == nil }
	}
	if o.DirExist == nil {
		o.DirExist = func(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }
	}
	envFile := o.Getenv("HOMEBREW_BUNDLE_FILE")
	var name string
	switch {
	case o.Global:
		if g := o.Getenv("HOMEBREW_BUNDLE_FILE_GLOBAL"); g != "" {
			name = g
			break
		}
		if envFile != "" {
			return "", errors.New("'HOMEBREW_BUNDLE_FILE' cannot be specified with '--global'")
		}
		home := o.Home + "/.Brewfile"
		uch := UserConfigHome(o.Getenv, o.Home)
		inConfig := uch + "/Brewfile"
		if uch != "" && o.DirExist(uch) && (o.FileExist(inConfig) || !o.FileExist(home)) {
			name = inConfig
		} else {
			name = home
		}
	case o.File == "-":
		if o.DashWritesToStdout {
			return "/dev/stdout", nil
		}
		return "/dev/stdin", nil
	case o.File != "":
		name = o.File
	case envFile != "":
		name = envFile
	default:
		name = "Brewfile"
	}
	if len(name) > 0 && name[0] == '~' {
		if name == "~" || name[1] == '/' {
			name = o.Home + name[1:]
		}
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(o.Cwd, name)
	}
	return filepath.Clean(name), nil
}
