package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew bump-revision` (dev-cmd/bump-revision.rb).

var revisionLineRe = regexp.MustCompile(`(?m)^  revision \d+\n`)

// localFormulaFile is the formula's file in its local tap (the commands that
// edit formulae need a checkout).
func localFormulaFile(f *homebrew.Formula) string {
	tap := f.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	if !homebrew.IsLocalTap(tap) {
		ui.Odie("%s is in %s, which isn't checked out under %s; clone it there to edit its formulae.", f.Name, tap, homebrew.LocalTapPath(tap))
	}
	return filepath.Join(homebrew.LocalTapPath(tap), filepath.FromSlash(f.RubySourcePath))
}

// removeStanzaBlock is FormulaAST#remove_stanza for a block: the block, its
// line's newline and, when a blank line came before it, that line too.
func removeStanzaBlock(src, name string) string {
	q := regexp.QuoteMeta(name)
	if re := regexp.MustCompile(`(?ms)\n\n  ` + q + ` do\n.*?^  end\n`); re.MatchString(src) {
		return re.ReplaceAllString(src, "\n")
	}
	return regexp.MustCompile(`(?ms)^  `+q+` do\n.*?^  end\n`).ReplaceAllString(src, "")
}

func cmdBumpRevision(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("dry-run") && o.Has("write-only") {
		ui.Odie("Options --dry-run and --write-only are mutually exclusive.")
	}
	if len(o.Pos) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 formula argument.")
	}
	msg, _ := o.Val("message")
	for _, n := range o.Pos {
		ref := resolvePackage(n, o.withFlag("formula", ""))
		f := ref.f
		cur := f.Revision
		next := cur + 1
		path := ""
		if !o.Has("dry-run") {
			path = localFormulaFile(f)
		}
		if o.Has("dry-run") {
			if !ui.Quiet {
				if cur == 0 {
					ui.Ohai("add %q", fmt.Sprintf("revision %d", next))
				} else {
					ui.Ohai("replace %q with %q", fmt.Sprintf("revision %d", cur), fmt.Sprintf("revision %d", next))
				}
			}
		} else {
			b, err := os.ReadFile(path)
			if err != nil {
				ui.Odie("%v", err)
			}
			src := string(b)
			line := "  revision " + strconv.Itoa(next) + "\n"
			if revisionLineRe.MatchString(src) {
				src = revisionLineRe.ReplaceAllLiteralString(src, line)
			} else {
				src = addStanzaAfter(src, []string{"include", "desc", "homepage", "url", "mirror", "version", "sha256", "license"}, line)
			}
			if o.Has("remove-bottle-block") {
				src = removeStanzaBlock(src, "bottle")
			}
			if err := writeKeepingMode(path, []byte(src)); err != nil {
				ui.Odie("%v", err)
			}
		}
		message := fmt.Sprintf("%s: revision bump %s", f.Name, msg)
		if o.Has("dry-run") {
			ui.Ohai("git commit --no-edit --verbose --message=%s -- %s", message, filepath.Join(homebrew.LocalTapPath(f.Tap), f.RubySourcePath))
		} else if !o.Has("write-only") {
			cmd := exec.Command("git", "commit", "--no-edit", "--verbose", "--message="+message, "--", path)
			cmd.Dir, cmd.Env = filepath.Dir(path), gitNameEmailEnv()
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			if err := cmd.Run(); err != nil {
				ui.Odie("Failure while executing; `git commit` exited with %d.", exitCode(err))
			}
		}
	}
}
