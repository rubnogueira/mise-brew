package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// Homebrew's newer user commands: exec, sandbox-exec, --taps,
// nodenv-sync/pyenv-sync/rbenv-sync, version-install, as-brew-user and
// as-console-user.

// formulaeProviding lists the formulae whose executables include name
// (formulae_containing_executable), sorted.
func formulaeProviding(name string) []string {
	homebrew.EnsureAPI()
	var out []string
	for _, raw := range homebrew.FormulaAPI.All() {
		var m struct {
			Name        string   `json:"name"`
			Executables []string `json:"executables"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		for _, e := range m.Executables {
			if e == name {
				out = append(out, m.Name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// latestKeg is exec-latest-keg: opt/<name>'s keg, or the only keg in the rack.
func latestKeg(formula string) string {
	name := formula[strings.LastIndex(formula, "/")+1:]
	if r, err := filepath.EvalSymlinks(filepath.Join(paths.OptDir(), name)); err == nil && paths.IsDir(r) {
		return r
	}
	entries, _ := os.ReadDir(filepath.Join(paths.Cellar(), name))
	var kegs []string
	for _, e := range entries {
		if e.IsDir() {
			kegs = append(kegs, filepath.Join(paths.Cellar(), name, e.Name()))
		}
	}
	if len(kegs) == 1 {
		return kegs[0]
	}
	return ""
}

func isExecutableFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

func cmdExec(args []string) {
	var formulae []string
	formulaeSeen, sandboxSeen, denyNetwork := false, false, false
	sandboxPath := ""
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			printCommandHelp("exec")
			return
		case a == "-d" || a == "--debug":
			ui.Debug = true
		case a == "-v" || a == "--verbose":
			ui.Verbose = true
		case a == "-q" || a == "--quiet":
			ui.Quiet = true
		case strings.HasPrefix(a, "--formulae="):
			formulae, formulaeSeen = strings.Split(strings.TrimPrefix(a, "--formulae="), ","), true
		case a == "--formulae":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				ui.Odie("`--formulae` requires a comma-separated formula list.")
			}
			i++
			formulae, formulaeSeen = strings.Split(args[i], ","), true
		case strings.HasPrefix(a, "--sandbox="):
			sandboxPath, sandboxSeen = strings.TrimPrefix(a, "--sandbox="), true
		case a == "--sandbox":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				ui.Odie("`--sandbox` requires a writable path.")
			}
			i++
			sandboxPath, sandboxSeen = args[i], true
		case a == "--deny-network":
			denyNetwork = true
		case a == "--":
			i++
			goto done
		case strings.HasPrefix(a, "--"):
			fmt.Fprintf(os.Stderr, "Unknown option: %s\n", a)
			printCommandHelpTo(os.Stderr, "exec")
			ui.Exit(1)
		default:
			goto done
		}
	}
done:
	rest := args[i:]
	if sandboxSeen && sandboxPath == "" {
		ui.Odie("`--sandbox` requires a writable path.")
	}
	if !sandboxSeen && denyNetwork {
		ui.Odie("`--deny-network` requires `--sandbox`.")
	}
	if formulaeSeen {
		if len(formulae) == 1 && formulae[0] == "" {
			ui.Odie("`--formulae` requires a comma-separated formula list.")
		}
		for j, f := range formulae {
			if formulae[j] = strings.TrimSpace(f); formulae[j] == "" {
				ui.Odie("`--formulae` entries must not be empty.")
			}
		}
	}
	if len(rest) == 0 {
		printCommandHelp("exec")
		ui.Exit(1)
	}
	executable, cmdArgs := rest[0], rest[1:]
	lookup := len(formulae) == 0
	if lookup {
		if strings.Contains(executable, "/") {
			ui.Odie("Executable name must not contain path separators without `--formulae`.")
		}
		providers := formulaeProviding(executable)
		if len(providers) == 0 {
			ui.Odie("No Homebrew formula found for `%s`.", executable)
		}
		selected := providers[0]
		for _, p := range providers {
			if latestKeg(p) != "" {
				selected = p
				break
			}
		}
		formulae = []string{selected}
	}
	for _, f := range formulae {
		if latestKeg(f) != "" {
			continue
		}
		if lookup {
			fmt.Fprintf(os.Stderr, "==> Installing `%s` because it provides `%s`.\n", f, executable)
		} else {
			fmt.Fprintf(os.Stderr, "==> Installing `%s`.\n", f)
		}
		if code := runSelfTo(os.Stderr, "install", "--formula", f); code != 0 {
			ui.Exit(code)
		}
	}
	path := executable
	if lookup {
		path = ""
	find:
		for _, f := range formulae {
			name := f[strings.LastIndex(f, "/")+1:]
			for _, c := range []string{filepath.Join(paths.OptDir(), name, "bin", executable), filepath.Join(paths.OptDir(), name, "sbin", executable)} {
				if isExecutableFile(c) {
					path = c
					break find
				}
			}
			if k := latestKeg(f); k != "" {
				for _, c := range []string{filepath.Join(k, "bin", executable), filepath.Join(k, "sbin", executable)} {
					if isExecutableFile(c) {
						path = c
						break find
					}
				}
			}
		}
		if path == "" {
			ui.Odie("`%s` was not found in formulae: %s.", executable, strings.Join(formulae, " "))
		}
	}
	var entries []string
	addPath := func(p string) {
		if paths.IsDir(p) && !contains(entries, p) {
			entries = append(entries, p)
		}
	}
	addFormula := func(f string) {
		name := f[strings.LastIndex(f, "/")+1:]
		addPath(filepath.Join(paths.OptDir(), name, "bin"))
		addPath(filepath.Join(paths.OptDir(), name, "sbin"))
		if k := latestKeg(f); k != "" {
			addPath(filepath.Join(k, "bin"))
			addPath(filepath.Join(k, "sbin"))
		}
	}
	for _, f := range formulae {
		addFormula(f)
	}
	for _, f := range formulae {
		if g := homebrew.LookupFormula(f); g != nil {
			for _, d := range topologicalDeps(g) {
				addFormula(d)
			}
		}
	}
	base := os.Getenv("HOMEBREW_PATH")
	if base == "" {
		base = os.Getenv("PATH")
	}
	newPath := strings.Join(append(entries, base), ":")
	env := mergeEnv(os.Environ(), [][2]string{{"PATH", newPath}})
	if sandboxPath != "" {
		ui.Exit(runSandboxedCommand(append([]string{path}, cmdArgs...), env, sandboxPath, denyNetwork, nil, false))
	}
	if !strings.Contains(path, "/") {
		lp := lookPathIn(path, newPath)
		if lp == "" {
			ui.Odie("%s: command not found", path)
		}
		path = lp
	}
	if err := syscall.Exec(path, append([]string{rest[0]}, cmdArgs...), env); err != nil {
		ui.Odie("%v", err)
	}
}

// topologicalDeps is `brew deps --topological --formula`.
func topologicalDeps(f *homebrew.Formula) []string {
	return recursiveDeps(f, depFilter{})
}

func runSelfTo(w *os.File, args ...string) int {
	self, err := os.Executable()
	if err != nil {
		return 1
	}
	cmd := exec.Command(self, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, w, os.Stderr
	return exitCode(cmd.Run())
}

func cmdSandboxExec(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) < 2 {
		if len(o.Pos) == 0 {
			ui.Odie("Invalid usage: `sandbox-exec` requires a writable path.")
		}
		ui.Odie("Invalid usage: This command requires at least 2 named arguments.")
	}
	ui.Exit(runSandboxedCommand(o.Pos[1:], nil, o.Pos[0], o.Has("deny-network"), nil, false))
}

func cmdTapsDir(args []string) {
	fmt.Println(filepath.Join(paths.BrewRepository(), "Library", "Taps"))
}

// kegVersionParts are a keg version's major, minor and patch numbers.
func kegVersionParts(v string) (int, int, int) {
	v = strings.SplitN(v, "_", 2)[0]
	nums := regexp.MustCompile(`\d+`).FindAllString(v, 3)
	get := func(i int) int {
		if i < len(nums) {
			n, _ := strconv.Atoi(nums[i])
			return n
		}
		return 0
	}
	return get(0), get(1), get(2)
}

// envSync is nodenv-sync, pyenv-sync and rbenv-sync: each installed keg of
// the language linked into <root>/versions under its version (and, unless
// HOMEBREW_ENV_SYNC_STRICT, the older patch, and for node minor, versions).
func envSync(tool, rootEnv, formula string, minors bool, pyExecutables bool) {
	root := os.Getenv(rootEnv)
	if root == "" {
		root = filepath.Join(paths.HomeDir(), "."+tool)
	}
	running := filepath.Join(root, "."+tool+"_sync_running")
	if paths.FileExists(running) {
		return
	}
	versions := filepath.Join(root, "versions")
	if err := os.MkdirAll(versions, 0o755); err != nil {
		ui.Odie("%v", err)
	}
	_ = os.WriteFile(running, nil, 0o644)
	defer os.Remove(running)
	strict := envSet("HOMEBREW_ENV_SYNC_STRICT")
	racks, _ := filepath.Glob(filepath.Join(paths.Cellar(), formula))
	more, _ := filepath.Glob(filepath.Join(paths.Cellar(), formula+"@*"))
	for _, rack := range append(racks, more...) {
		kegs, _ := os.ReadDir(rack)
		for _, k := range kegs {
			keg := filepath.Join(rack, k.Name())
			major, minor, patch := kegVersionParts(k.Name())
			minorsRange := []int{minor}
			if minors && !strict {
				minorsRange = nil
				for m := 0; m <= minor; m++ {
					minorsRange = append(minorsRange, m)
				}
			}
			patches := []int{patch}
			if !strict {
				patches = nil
				for p := 0; p <= patch; p++ {
					patches = append(patches, p)
				}
			}
			for _, m := range minorsRange {
				for _, p := range patches {
					link := filepath.Join(versions, fmt.Sprintf("%d.%d.%d", major, m, p))
					if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink == 0 {
						continue // a user installation
					}
					_ = os.Remove(link)
					_ = os.Symlink(keg, link)
					if !pyExecutables {
						continue
					}
					for _, e := range []string{"python3", "pip3", "wheel3", "idle3", "pydoc3"} {
						ml := filepath.Join(link, "bin", e)
						if fi, err := os.Lstat(ml); err == nil && fi.Mode()&os.ModeSymlink == 0 {
							continue
						}
						_ = os.Remove(ml)
						target := filepath.Join(link, "bin", fmt.Sprintf("%s.%d", e, minor))
						if err := os.Symlink(target, ml); err != nil {
							ui.Opoo("Failed to link %s to %s: %v", target, ml, err)
						}
					}
				}
			}
		}
	}
	entries, _ := os.ReadDir(versions)
	for _, e := range entries {
		p := filepath.Join(versions, e.Name())
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			if _, err := os.Stat(p); err != nil {
				_ = os.Remove(p)
			}
		}
	}
}

func cmdNodenvSync(args []string) { envSync("nodenv", "HOMEBREW_NODENV_ROOT", "node", true, false) }
func cmdPyenvSync(args []string)  { envSync("pyenv", "HOMEBREW_PYENV_ROOT", "python", false, true) }
func cmdRbenvSync(args []string)  { envSync("rbenv", "HOMEBREW_RBENV_ROOT", "ruby", false, false) }

func cmdVersionInstall(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) < 1 || len(o.Pos) > 2 {
		ui.Odie("Invalid usage: This command requires 1 or 2 named arguments.")
	}
	formulaInput, versionInput := o.Pos[0], ""
	if len(o.Pos) > 1 {
		versionInput = o.Pos[1]
	}
	versionedRef := ""
	if versionInput == "" || strings.Contains(formulaInput, "@") {
		if !strings.Contains(formulaInput, "@") {
			ui.Odie("Invalid usage: Specify a version with <formula> <version> or <formula>@<version>.")
		}
		i := strings.LastIndex(formulaInput, "@")
		base, fromInput := formulaInput[:i], formulaInput[i+1:]
		if base == "" || fromInput == "" {
			ui.Odie("Invalid formula reference: %s", formulaInput)
		}
		if versionInput == "" {
			versionInput = fromInput
		}
		if fromInput != versionInput {
			ui.Odie("Version mismatch: %s != %s", formulaInput, versionInput)
		}
		versionedRef, formulaInput = formulaInput, base
	}
	tapName, baseName := "", formulaInput
	if strings.Count(formulaInput, "/") == 2 {
		i := strings.LastIndex(formulaInput, "/")
		tapName, baseName = formulaInput[:i], formulaInput[i+1:]
	}
	baseName = regexp.MustCompile(`(?i)\b@.*\z`).ReplaceAllString(strings.ToLower(baseName), "")
	norm := regexp.MustCompile(`\D+`).ReplaceAllString(regexp.MustCompile(`^\D*(.+?)\D*$`).ReplaceAllString(versionInput, "$1"), ".")
	versionedName := baseName + "@" + norm
	if versionedRef == "" {
		versionedRef = versionedName
		if tapName != "" {
			versionedRef = tapName + "/" + versionedName
		}
	}
	if homebrew.IsFormulaInstalled(versionedName) {
		ui.Ohai("%s is already installed", versionedName)
		return
	}
	target := ""
	if f := homebrew.LookupFormula(versionedRef); f != nil {
		target = homebrew.QualifiedFormulaName(f)
	} else if cur := homebrew.LookupFormula(formulaInput); cur != nil && cur.Versions.Stable == versionInput {
		if homebrew.IsFormulaInstalled(cur.Name) {
			ui.Ohai("%s is already installed", homebrew.QualifiedFormulaName(cur))
			return
		}
		target = homebrew.QualifiedFormulaName(cur)
	}
	if target == "" {
		username := ""
		if os.Getenv("HOMEBREW_NO_GITHUB_API") == "" {
			if b, err := homebrew.HttpGet("https://api.github.com/user", "application/vnd.github+json"); err == nil {
				var u struct {
					Login string `json:"login"`
				}
				if json.Unmarshal(b, &u) == nil {
					username = u.Login
				}
			}
		}
		if username == "" {
			if u, err := user.Current(); err == nil {
				username = u.Username
			}
		}
		if username == "" {
			username = os.Getenv("USER")
		}
		if username == "" {
			ui.Odie("Unable to determine a username for tap creation.")
		}
		tap := strings.ToLower(username) + "/versions"
		if !homebrew.IsLocalTap(tap) {
			ui.Ohai("Creating %s tap for storing versioned formulae...", tap)
			if code := runSelf("tap-new", "--no-git", tap); code != 0 {
				ui.Exit(code)
			}
		}
		ui.Ohai("Extracting %s@%s into %s...", formulaInput, versionInput, tap)
		if code := runSelf("extract", formulaInput, tap, "--version="+versionInput); code != 0 {
			ui.Exit(code)
		}
		target = tap + "/" + versionedName
		ui.Opoo("You are responsible for maintaining this %s!\nIt will not receive any bugfix/security updates.\n"+
			"Homebrew cannot support it for you because we cannot maintain every formula\nat every version or fix older versions in our Git history.", target)
	}
	ui.Ohai("Installing %s...", target)
	if code := runSelf("install", target); code != 0 {
		ui.Exit(code)
	}
}

// asUser is utils/as_user.sh: brew run as the prefix's owner (as-brew-user)
// or the macOS console user, with a clean environment.
func asUser(command string, args []string) {
	for len(args) > 0 {
		switch args[0] {
		case "-h", "--help":
			printCommandHelp(command)
			return
		case "-d", "--debug", "-v", "--verbose", "-q", "--quiet":
			args = args[1:]
			continue
		}
		break
	}
	if len(args) == 0 {
		printCommandHelp(command)
		ui.Exit(1)
	}
	if command == "as-console-user" && runtime.GOOS != "darwin" {
		ui.Odie("`brew as-console-user` is only supported on macOS.")
	}
	var selected string
	if command == "as-brew-user" {
		fi, err := os.Stat(paths.BrewPrefix())
		if err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				if u, err := user.LookupId(strconv.Itoa(int(st.Uid))); err == nil {
					selected = u.Username
				}
			}
		}
		if selected == "" {
			ui.Odie("Could not determine the Homebrew prefix owner.")
		}
		if selected == "root" {
			ui.Odie("The Homebrew prefix owner must not be root.")
		}
	} else {
		fi, err := os.Stat("/dev/console")
		if err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				if u, err := user.LookupId(strconv.Itoa(int(st.Uid))); err == nil && u.Username != "root" && u.Username != "loginwindow" {
					selected = u.Username
				}
			}
		}
		if selected == "" {
			ui.Odie("No supported macOS console user is logged in.")
		}
	}
	u, err := user.Lookup(selected)
	if err != nil || u.HomeDir == "" {
		ui.Odie("Could not determine home directory for user: %s", selected)
	}
	me, _ := user.Current()
	self, _ := os.Executable()
	sudoUser := os.Getenv("HOMEBREW_SUDO_USER")
	var prefix []string
	if (command == "as-console-user" && os.Getenv("HOMEBREW_NO_SUDO") == "") || me == nil || me.Username != selected {
		if _, err := exec.LookPath("sudo"); err == nil && os.Getenv("HOMEBREW_NO_SUDO") == "" {
			prefix = []string{"sudo", "-H", "-u", selected}
			if sudoUser == "" && me != nil {
				sudoUser = me.Username
			}
		} else if os.Geteuid() != 0 {
			ui.Odie("Cannot switch to %s with sudo disabled. Log in as %s instead.", selected, selected)
		} else if runtime.GOOS == "darwin" {
			prefix = []string{"/usr/bin/login", "-fpql", selected}
		} else {
			prefix = []string{"runuser", "-u", selected, "--"}
		}
	}
	wd, _ := os.Getwd()
	envArgs := []string{"/usr/bin/env", "-i", "HOME=" + u.HomeDir, "USER=" + selected, "LOGNAME=" + selected, "PWD=" + wd,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	if sudoUser != "" {
		envArgs = append(envArgs, "SUDO_USER="+sudoUser)
	}
	for _, k := range []string{"HOMEBREW_NO_SUDO", "HOMEBREW_SUDO_THROUGH_SUDO_USER"} {
		if v := os.Getenv(k); v != "" {
			envArgs = append(envArgs, k+"="+v)
		}
	}
	argv := append(append(append(prefix, envArgs...), self), args...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	ui.Exit(exitCode(cmd.Run()))
}

func cmdAsBrewUser(args []string)    { asUser("as-brew-user", args) }
func cmdAsConsoleUser(args []string) { asUser("as-console-user", args) }
