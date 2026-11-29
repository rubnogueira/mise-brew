package cli

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/paths"
)

//go:embed hbutils
var hbUtils embed.FS

// homebrewLibraryPath is HOMEBREW_LIBRARY_PATH (Library/Homebrew), with
// Homebrew's shell prompt files in utils/.
func homebrewLibraryPath() string {
	dir := filepath.Join(homebrewLibrary(), "Homebrew")
	for _, f := range []string{"zsh/brew-sh-prompt-zshrc.zsh", "bash/brew-sh-prompt-bashrc.bash"} {
		data, _ := hbUtils.ReadFile("hbutils/" + f)
		dst := filepath.Join(dir, "utils", f)
		if b, err := os.ReadFile(dst); err == nil && string(b) == string(data) {
			continue
		}
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		_ = os.WriteFile(dst, data, 0o644)
	}
	return dir
}

// preferredShell is Utils::Shell.preferred_path.
func preferredShell(def string) string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return def
}

// shellWithPrompt is Utils::Shell.shell_with_prompt: the command line of an
// interactive shell whose prompt says type, with path in front of PATH.
func shellWithPrompt(typ, preferred, notice, path string) string {
	var sub string
	switch filepath.Base(preferred) {
	case "zsh":
		zdot := filepath.Join(buildTemp(), fmt.Sprintf("brew-zsh-prompt-%d", os.Geteuid()))
		_ = os.MkdirAll(zdot, 0o700)
		_ = os.Chmod(zdot, 0o700)
		data, _ := os.ReadFile(filepath.Join(homebrewLibraryPath(), "utils/zsh/brew-sh-prompt-zshrc.zsh"))
		_ = os.WriteFile(filepath.Join(zdot, ".zshrc"), data, 0o600)
		for _, f := range []string{".zshenv", ".zcompdump", ".zsh_history", ".zsh_sessions"} {
			_ = os.Remove(filepath.Join(zdot, f))
			_ = os.Symlink(filepath.Join(paths.HomeDir(), f), filepath.Join(zdot, f))
		}
		sub = fmt.Sprintf(`BREW_PROMPT_PATH="%s" BREW_PROMPT_TYPE="%s" ZDOTDIR="%s" %s`, path, typ, zdot, preferred)
	case "bash":
		sub = fmt.Sprintf(`BREW_PROMPT_PATH="%s" BREW_PROMPT_TYPE="%s" %s --rcfile "%s/utils/bash/brew-sh-prompt-bashrc.bash"`,
			path, typ, preferred, homebrewLibraryPath())
	default:
		sub = fmt.Sprintf(`PS1="\[\033[1;32m\]%s \[\033[1;31m\]\w \[\033[1;34m\]$\[\033[0m\] " %s`, typ, preferred)
	}
	if notice != "" {
		fmt.Print(notice)
		if !strings.HasSuffix(notice, "\n") {
			fmt.Println()
		}
	}
	return sub
}

// expandHome expands a leading ~ to $HOME.
func expandHome(p string) string {
	if p == "~" {
		return paths.HomeDir()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(paths.HomeDir(), p[2:])
	}
	return p
}
