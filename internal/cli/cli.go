package cli

import (
	"fmt"
	"github.com/rubnogueira/mise-brew/internal/phase"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/mise"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

type command struct {
	run     func([]string)
	summary string
	usage   string
}

var commands map[string]*command

var aliases = map[string]string{
	"ls":            "list",
	"rm":            "uninstall",
	"remove":        "uninstall",
	"uninstal":      "uninstall",
	"instal":        "install",
	"abv":           "info",
	"dr":            "doctor",
	"-S":            "search",
	"ln":            "link",
	"homepage":      "home",
	"up":            "update",
	"--config":      "config",
	"environment":   "--env",
	"env":           "--env",
	"--repo":        "--repository",
	"-v":            "--version",
	"lc":            "livecheck",
	"x":             "exec",
	"tc":            "typecheck",
	"update-reset":  "update",
	"update-report": "update",
	"--help":        "help",
	"-h":            "help",
}

func init() {
	commands = map[string]*command{
		// package lifecycle (mise bootstrap packages)
		"install":     {cmdInstall, "Install a formula or cask (mise bootstrap packages use)", "install [--formula|--cask] [-n] [--no-record] formula|cask ..."},
		"reinstall":   {cmdReinstall, "Uninstall and then reinstall a formula", "reinstall [--formula] formula ..."},
		"uninstall":   {cmdUninstall, "Uninstall and undeclare a formula or cask", "uninstall [--formula|--cask] [-f] [--zap] [--ignore-dependencies] installed_formula|installed_cask ..."},
		"upgrade":     {cmdUpgrade, "Upgrade outdated formulae and casks (mise bootstrap packages upgrade)", "upgrade [--formula|--cask] [-n] [installed_formula|installed_cask ...]"},
		"update":      {cmdUpdate, "Refresh mise's copy of the Homebrew API", "update [-q] [-v]"},
		"outdated":    {cmdOutdated, "List installed formulae and casks that have a newer version", "outdated [--formula|--cask] [-q|-v] [--json[=v1|v2]] [--greedy] [installed_formula|installed_cask ...]"},
		"autoremove":  {cmdAutoremove, "Remove formulae no mise config declares or needs (mise bootstrap packages prune)", "autoremove [-n]"},
		"cleanup":     {cmdCleanup, "Remove old kegs, stale bottles and dead symlinks", "cleanup [-n] [-s] [--prune=days|all] [formula ...]"},
		"bundle":      {cmdBundle, "Install or check a Brewfile through mise", "bundle [install|check|list|dump|cleanup|exec] [--file=path] [--global]"},
		"tap":         {cmdTap, "Add or list taps (mise bootstrap packages brew tap)", "tap [user/repo] [URL]"},
		"untap":       {cmdUntap, "Remove taps (mise bootstrap packages brew untap)", "untap tap ..."},
		"tap-info":    {cmdTapInfo, "Show information about taps", "tap-info [--installed] [--json] [tap ...]"},
		"pin":         {cmdPin, "Pin a formula so upgrade skips it", "pin installed_formula ..."},
		"unpin":       {cmdUnpin, "Unpin a formula", "unpin installed_formula ..."},
		"link":        {cmdLink, "Symlink a formula's files into the prefix", "link [--overwrite] [-n] [-f] installed_formula ..."},
		"unlink":      {cmdUnlink, "Remove a formula's symlinks from the prefix", "unlink [-n] installed_formula ..."},
		"services":    {cmdServices, "Manage background services (launchctl / systemctl)", "services [list|info|run|start|stop|kill|restart|cleanup] [formula|--all]"},
		"postinstall": {cmdPostinstall, "Rerun the post-install steps for a formula", "postinstall installed_formula ..."},
		"test":        {cmdTest, "Run the test do block of an installed formula", "test [-f] [--keep-tmp] installed_formula ..."},
		"tab":         {cmdTab, "Edit a keg's install receipt", "tab [--installed-on-request|--no-installed-on-request] installed_formula ..."},

		// queries
		"list":                       {cmdList, "List installed formulae and casks", "list [--formula|--cask] [--versions] [--pinned] [-1] [-l] [-t] [-r] [installed_formula|installed_cask ...]"},
		"info":                       {cmdInfo, "Show information about formulae and casks", "info [--json[=v1|v2]] [--installed] [--eval-all] [--formula|--cask] [formula|cask ...]"},
		"search":                     {cmdSearch, "Search formulae and casks", "search [--formula|--cask] [--desc] text|/regex/ ..."},
		"desc":                       {cmdDesc, "Show a formula's or cask's description", "desc [-s|-n|-d] [--formula|--cask] formula|cask|text ..."},
		"deps":                       {cmdDeps, "Show dependencies", "deps [--tree] [-n] [--installed] [--direct] [--include-build] [--include-test] [--union] [--for-each] [formula ...]"},
		"uses":                       {cmdUses, "Show formulae that depend on a formula", "uses [--installed] [--recursive] [--include-build] [--include-test] formula ..."},
		"leaves":                     {cmdLeaves, "List installed formulae that no other installed formula needs", "leaves [-r|--installed-on-request] [-p|--installed-as-dependency]"},
		"missing":                    {cmdMissing, "Show missing runtime dependencies", "missing [installed_formula ...]"},
		"home":                       {cmdHome, "Open a formula's or cask's homepage", "home [formula|cask ...]"},
		"docs":                       {cmdDocs, "Open Homebrew's documentation", "docs"},
		"cat":                        {cmdCat, "Print a formula's or cask's source (fetched from GitHub)", "cat [--formula|--cask] formula|cask"},
		"formulae":                   {cmdFormulae, "List all available formulae", "formulae"},
		"casks":                      {cmdCasks, "List all available casks", "casks"},
		"options":                    {cmdOptions, "Show install options (bottles have none)", "options formula ..."},
		"which-formula":              {cmdWhichFormula, "Show which formula provides a command", "which-formula command ..."},
		"fetch":                      {cmdFetch, "Download a bottle (into mise's cache) or cask without installing it", "fetch [--deps] [-f] [--bottle-tag=tag] formula|cask ..."},
		"ruby":                       {cmdRuby, "Run Ruby code with Homebrew's formula runtime (mise-brew's interpreter)", "ruby [-r lib] (-e text|file) [args]"},
		"irb":                        {cmdIrb, "Enter the interactive Homebrew Ruby shell (mise-brew's interpreter)", "irb [--examples]"},
		"generate-cask-token":        {cmdGenerateCaskToken, "Generate a cask token, filename and header line for an application", "generate-cask-token app_or_name"},
		"find-appcast":               {cmdFindAppcast, "Find the appcast of an app bundle, for a cask livecheck block", "find-appcast app_path"},
		"bump-compatibility-version": {cmdBumpCompatibilityVersion, "Create a commit to increment the compatibility_version of a formula", "bump-compatibility-version [--dry-run] [--write-only] [--message=] formula ..."},
		"update-python-resources":    {cmdUpdatePythonResources, "Update versions for PyPI resource blocks in a formula", "update-python-resources [options] formula ..."},
		"formula-python-resources":   {cmdFormulaPythonResources, "Print JSON describing the PyPI resources used by a formula", "formula-python-resources [--all [--tap=]] [formula ...]"},
		"update-perl-resources":      {cmdUpdatePerlResources, "Update versions for CPAN resource blocks in a formula", "update-perl-resources [--print-only] [--ignore-errors] formula ..."},
		"audit":                      {cmdAudit, "Check formula or cask for Homebrew coding style violations", "audit [options] [formula|cask ...]"},
		"lgtm":                       {cmdLgtm, "Run brew typecheck, brew style --changed and the relevant brew tests, brew audit and brew test checks in one go", "lgtm [--online]"},
		"generate-zap":               {cmdGenerateZap, "Generate a zap stanza for a cask by scanning the system for associated files and directories", "generate-zap [--name] cask|name"},
		"benchmark":                  {cmdBenchmark, "Benchmark this brew with hyperfine", "benchmark [--exec] [--runs=] formula [...]"},
		"vulns":                      {cmdVulns, "Check formula for known security vulnerabilities using the OSV.dev database", "vulns [options] [formula ...]"},
		"bump-formula-pr":            {cmdBumpFormulaPR, "Create a pull request to update formula with a new URL or a new tag", "bump-formula-pr [options] [formula]"},
		"bump-cask-pr":               {cmdBumpCaskPR, "Create a pull request to update cask with a new version", "bump-cask-pr [options] cask"},
		"bump":                       {cmdBump, "Display out-of-date packages and the latest version available", "bump [options] [formula|cask ...]"},
		"bump-unversioned-casks":     {cmdBumpUnversionedCasks, "Check all casks with unversioned URLs in a given tap for updates", "bump-unversioned-casks [options] cask|tap [...]"},
		"bump-python-resources-pr":   {cmdBumpPythonResourcesPR, "Update vulnerable PyPI resources in formula, bump its revision, and create a pull request", "bump-python-resources-pr --packages=... formula"},
		"create":                     {cmdCreate, "Generate a formula or cask for the downloadable file at URL", "create [options] URL"},
		"unbottled":                  {cmdUnbottled, "Show the unbottled dependents of formulae", "unbottled [--tag=] [--dependents|--total|--lost] [formula ...]"},
		"gist-logs":                  {cmdGistLogs, "Upload logs for a failed build of a formula to a new Gist", "gist-logs [--new-issue] [--private] formula"},
		"verify":                     {cmdVerify, "Verify the build provenance of bottles using GitHub's attestation tools", "verify [--os=] [--arch=] [--bottle-tag=] [--deps] [--force] [--json] formula ..."},
		"bump-revision":              {cmdBumpRevision, "Create a commit to increment the revision of a formula", "bump-revision [--dry-run] [--remove-bottle-block] [--write-only] [--message=] formula ..."},
		"mcp-server":                 {cmdMcpServer, "Starts the Homebrew MCP (Model Context Protocol) server", "mcp-server [--debug]"},
		"livecheck":                  {cmdLivecheck, "Check for newer versions of formulae and/or casks from upstream", "livecheck [options] [formula|cask ...]"},
		"source":                     {cmdSource, "Open a formula's source repository in a browser", "source [formula ...]"},
		"exec":                       {cmdExec, "Run a command in an environment populated by Homebrew formulae", "exec [--formulae=a,b] [--sandbox=path] [--deny-network] [--] command [args ...]"},
		"sandbox-exec":               {cmdSandboxExec, "Run a command in Homebrew's sandbox", "sandbox-exec [--deny-network] writable-path [--] command [args ...]"},
		"--taps":                     {cmdTapsDir, "Display the path to Homebrew's taps directory", "--taps"},
		"nodenv-sync":                {cmdNodenvSync, "Symlink Homebrew's NodeJS versions into ~/.nodenv/versions", "nodenv-sync"},
		"pyenv-sync":                 {cmdPyenvSync, "Symlink Homebrew's Python versions into ~/.pyenv/versions", "pyenv-sync"},
		"rbenv-sync":                 {cmdRbenvSync, "Symlink Homebrew's Ruby versions into ~/.rbenv/versions", "rbenv-sync"},
		"version-install":            {cmdVersionInstall, "Extract a specific version of a formula into a personal tap and install it", "version-install formula[@version] [version]"},
		"as-brew-user":               {cmdAsBrewUser, "Run brew as the user who owns the Homebrew prefix", "as-brew-user command [args ...]"},
		"as-console-user":            {cmdAsConsoleUser, "Run brew as the macOS console user", "as-console-user command [args ...]"},
		"trust":                      {cmdTrust, "Trust non-official tap formulae, casks or commands so Homebrew may load them", "trust [--tap|--formula|--cask|--command] [--json=v1] [target ...]"},
		"untrust":                    {cmdUntrust, "Stop trusting non-official tap formulae, casks or commands", "untrust [--tap|--formula|--cask|--command] [target ...]"},
		"bottle":                     {cmdBottle, "Generate a bottle from a formula installed with --build-bottle", "bottle [options] installed_formula|file ..."},
		"extract":                    {cmdExtract, "Copy an older version of a formula into a tap (from the tap's history)", "extract [--version=] [--git-revision=] [--force] formula tap"},
		"tap-new":                    {cmdTapNew, "Generate the template files for a new tap", "tap-new [--no-git] [--branch=] [--github-packages] user/repo"},
		"log":                        {cmdLog, "Show the git log of a formula or cask (GitHub API)", "log [--oneline] [-n N] [-p] [--stat] formula|cask"},
		"linkage":                    {cmdLinkage, "Check the library links of installed kegs", "linkage [--test] [--strict] [--reverse] [installed_formula ...]"},
		"formula":                    {cmdFormula, "Print the path to a formula's Ruby file (downloaded copy)", "formula formula ..."},
		"edit":                       {cmdEdit, "Open a formula or cask's Ruby file in an editor (read-only copy)", "edit [--print-path] formula|cask ..."},
		"unpack":                     {cmdUnpack, "Unpack the source of a formula", "unpack [--destdir=path] [-f] [-g] formula ..."},
		"alias":                      {cmdAlias, "Manage custom user-created brew aliases (~/.brew-aliases)", "alias [alias=command] [alias]"},
		"unalias":                    {cmdUnalias, "Remove brew aliases", "unalias alias ..."},
		"command-not-found-init":     {cmdCommandNotFoundInit, "Print a shell hook suggesting formulae for unknown commands", "command-not-found-init [bash|zsh|fish]"},
		"which-update":               {cmdWhichUpdate, "Refresh the executables database (built from the API)", "which-update"},
		"command":                    {cmdCommand, "Display the path to the file being used when invoking brew cmd", "command cmd ..."},

		// environment
		"--prefix":             {cmdPrefix, "Print the Homebrew prefix or a formula's opt path", "--prefix [--installed] [formula ...]"},
		"--cellar":             {cmdCellar, "Print the Cellar path", "--cellar [formula ...]"},
		"--caskroom":           {cmdCaskroom, "Print the Caskroom path", "--caskroom [cask ...]"},
		"--cache":              {cmdCache, "Print mise's Homebrew download cache", "--cache [formula ...]"},
		"--repository":         {cmdRepository, "Print the Homebrew repository path", "--repository [tap ...]"},
		"--version":            {cmdVersion, "Print the version", "--version"},
		"--env":                {cmdEnv, "Print the build environment", "--env [--shell=bash|zsh|fish|plain] [formula ...]"},
		"shellenv":             {cmdShellenv, "Print shell commands that set up Homebrew's environment", "shellenv [bash|zsh|fish|csh|pwsh]"},
		"config":               {cmdConfig, "Show system configuration", "config"},
		"doctor":               {cmdDoctor, "Check the system for problems", "doctor"},
		"commands":             {cmdCommands, "List commands", "commands [--quiet]"},
		"help":                 {cmdHelp, "Show help", "help [command]"},
		"analytics":            {cmdAnalytics, "Analytics are always off", "analytics [state|on|off]"},
		"developer":            {cmdDeveloper, "Developer mode is always off", "developer [state|on|off]"},
		"completions":          {cmdCompletions, "Shell completions state", "completions [state|link|unlink]"},
		"sh":                   {cmdSh, "Start a shell with the build environment", "sh [--cmd=command]"},
		"migrate":              {noop("No migration needed."), "No-op", "migrate"},
		"readall":              {noop(""), "No-op", "readall"},
		"vendor-install":       {noop(""), "No-op", "vendor-install"},
		"install-bundler-gems": {noop(""), "No-op", "install-bundler-gems"},
		"setup-ruby":           {noop(""), "No-op", "setup-ruby"},
		"update-if-needed":     {func(a []string) { cmdUpdate(append([]string{"--quiet"}, a...)) }, "Update metadata", "update-if-needed"},
	}
}

// Developer / Ruby-runtime commands that cannot work without Homebrew itself.
// unsupported lists Homebrew commands mise-brew does not provide.
// rubyOnly need Homebrew's Ruby itself (RuboCop, Sorbet, RSpec, the Ruby
// profiler and debugger, its gems); the rest are Homebrew's own CI, release
// and API-publishing infrastructure, which has no meaning on top of mise.
var rubyOnly = []string{"debugger", "prof", "rubocop", "style", "tests", "typecheck", "update-test", "vendor-gems",
	"rubydoc", "update-portable-ruby"}

var unsupported = append(append([]string{}, rubyOnly...),
	"advisory-match", "cask-ci", "contributions", "determine-test-runners", "dispatch-build-bottle",
	"formula-analytics", "generate-advisories-api", "generate-analytics-api", "generate-bottle-ci-matrix",
	"generate-cask-api", "generate-cask-ci-matrix", "generate-cask-feeds", "generate-formula-api",
	"generate-formula-feeds", "generate-internal-api", "generate-man-completions", "generate-vulns-advisories",
	"pr-automerge", "pr-publish", "pr-pull", "pr-upload", "release", "test-bot", "update-license-data",
	"update-maintainers", "update-sponsors")

func noop(msg string) func([]string) {
	return func([]string) {
		if msg != "" {
			fmt.Println(msg)
		}
	}
}

func Main() {
	phase.Start(os.Args[1:])
	code := run(os.Args[1:])
	phase.Write()
	os.Exit(code)
}

func run(argv []string) (code int) {
	ui.InitUI()
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(ui.ExitError); ok {
				code = e.Code
				return
			}
			panic(r)
		}
	}()
	full := argv
	if len(argv) > 0 && argv[0] == "__formula-phase" {
		cmdFormulaPhase(argv[1:]) // a sandboxed formula phase (sandbox.go)
		return 0
	}

	// Leading global flags (brew -v install foo, brew --debug ...).
	for len(argv) > 0 {
		switch argv[0] {
		case "--verbose":
			ui.Verbose = true
		case "-v":
			if len(argv) == 1 {
				goto dispatch
			}
			ui.Verbose = true
		case "--debug", "-d":
			ui.Debug = true
		case "--quiet", "-q":
			ui.Quiet = true
		default:
			goto dispatch
		}
		argv = argv[1:]
	}
dispatch:
	if len(argv) == 0 {
		printUsage(os.Stderr)
		return 1
	}
	name := canonical(argv[0])
	rest := argv[1:]
	if os.Getenv(mise.RecursionEnv) != "" && os.Getenv("MISEBREW_ALLOW_NESTED") == "" {
		// mise itself invoked `brew`: answer read-only queries, refuse anything else.
		if !isReadOnly(name, rest) {
			ui.Onoe("mise-brew was called from inside mise (%s); refusing to recurse.", strings.Join(full, " "))
			return 1
		}
	}
	if name == "--version" || (len(argv) == 1 && argv[0] == "-v") {
		cmdVersion(rest)
		return 0
	}
	endLoad := phase.Begin("command_load", name)
	c, ok := commands[name]
	endLoad()
	if !ok {
		for _, u := range unsupported {
			if u == name {
				if contains(rubyOnly, name) {
					ui.Onoe("`brew %s` needs Homebrew's Ruby runtime, which mise-brew replaces with mise.", name)
				} else {
					ui.Onoe("`brew %s` is part of Homebrew's own CI, release and API infrastructure, which mise-brew does not run.", name)
				}
				return 1
			}
		}
		if code, ok := runAlias(argv[0], rest); ok {
			return code
		}
		// External commands are looked up on PATH by name only; a name with
		// a path separator would make LookPath resolve it relative to cwd.
		if homebrew.ValidName(name) {
			if path, err := exec.LookPath("brew-" + name); err == nil {
				return execExternal(path, rest)
			}
			if path, err := exec.LookPath("brew-" + name + ".rb"); err == nil {
				ui.Onoe("external Ruby command %s is not supported by mise-brew", path)
				return 1
			}
		}
		ui.Onoe("Unknown command: brew %s", argv[0])
		return 1
	}
	currentCmd = name
	for _, a := range rest {
		if a == "--" {
			break
		}
		if a == "--help" || a == "-h" {
			if name != "help" {
				printCommandHelp(name)
				return 0
			}
		}
	}
	validateFlags(name, rest)
	c.run(rest)
	return 0
}

func canonical(n string) string {
	if a, ok := aliases[n]; ok {
		return a
	}
	return n
}

// readOnlyCommands never change the prefix, mise config or caches through
// mise, so they are safe to answer when mise itself runs `brew`. Anything not
// listed (including aliases, external commands and unknown commands) is
// refused under MISEBREW_ACTIVE.
var readOnlyCommands = map[string]bool{
	"list": true, "info": true, "search": true, "desc": true, "deps": true, "uses": true,
	"leaves": true, "missing": true, "cat": true, "formulae": true, "casks": true,
	"options": true, "which-formula": true, "log": true, "linkage": true, "formula": true,
	"command": true, "outdated": true, "tap-info": true, "command-not-found-init": true,
	"--prefix": true, "--cellar": true, "--caskroom": true, "--cache": true,
	"--repository": true, "--version": true, "--env": true, "shellenv": true,
	"config": true, "doctor": true, "commands": true, "help": true,
	"analytics": true, "developer": true, "completions": true,
	"home": true, "docs": true, "readall": true, "migrate": true, "vendor-install": true,
	"setup-ruby": true, "install-bundler-gems": true,
}

// isReadOnly reports whether `brew cmd args...` is a read-only invocation.
// cmd must already be canonical and stripped of leading global flags.
func isReadOnly(cmd string, args []string) bool {
	if readOnlyCommands[cmd] {
		return true
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--help" || a == "-h" {
			return true // `brew install --help` only prints usage
		}
	}
	if cmd == "alias" && len(args) == 0 {
		return true // listing aliases
	}
	if cmd == "edit" && slices.Contains(args, "--print-path") {
		return true
	}
	sub := ""
	if cmd == "bundle" || cmd == "services" || cmd == "tap" {
		prev := currentCmd
		currentCmd = cmd
		o := parseArgs(args, nil, nil)
		currentCmd = prev
		if len(o.Pos) > 0 {
			sub = o.Pos[0]
		}
		switch cmd {
		case "bundle":
			return (sub == "check" || sub == "list") && !o.Has("install")
		case "services":
			return sub == "" || sub == "list" || sub == "ls" || sub == "info" || sub == "i"
		case "tap":
			return sub == "" // listing taps
		}
	}
	return false
}

func execExternal(path string, args []string) int {
	pairs := [][2]string{
		{"HOMEBREW_PREFIX", paths.BrewPrefix()},
		{"HOMEBREW_CELLAR", paths.Cellar()},
		{"HOMEBREW_REPOSITORY", paths.BrewRepository()},
		{"HOMEBREW_CACHE", paths.BrewCacheDir()},
	}
	if self, err := os.Executable(); err == nil {
		pairs = append(pairs, [2]string{"HOMEBREW_BREW_FILE", self})
	}
	env := mergeEnv(os.Environ(), pairs)
	if err := syscall.Exec(path, append([]string{path}, args...), env); err != nil {
		ui.Onoe("%v", err)
		return 1
	}
	return 0
}

func printUsage(w *os.File) {
	fmt.Fprint(w, `Example usage:
  brew search TEXT|/REGEX/
  brew info [FORMULA|CASK...]
  brew install FORMULA|CASK...
  brew update
  brew upgrade [FORMULA|CASK...]
  brew uninstall FORMULA|CASK...
  brew list [FORMULA|CASK...]

Troubleshooting:
  brew config
  brew doctor

mise-brew:
  Every install, upgrade and uninstall is performed by
  `+"`mise bootstrap packages`"+` and recorded in your mise config.
  brew commands      list every supported command
  brew help COMMAND  show a command's usage

Further help:
  https://github.com/rubnogueira/mise-brew
  https://mise.jdx.dev/bootstrap/packages/
`)
}

func printCommandHelp(name string) {
	if commands[name] == nil {
		ui.Onoe("Unknown command: %s", name)
		ui.Exit(1)
	}
	printCommandHelpTo(os.Stdout, name)
}

var extraHelp = map[string]string{
	"install": `Packages are added to [bootstrap.packages] with ` + "`mise bootstrap packages use`" + `
(global config by default) and installed. Packages already declared in any
config are installed with ` + "`mise bootstrap packages apply`" + ` instead.

Environment:
  MISEBREW_CONFIG   global (default), local, or a path to a mise config file
  MISEBREW_ENV      write to mise.<ENV>.toml
  MISEBREW_RECORD=0 install without recording (same as --no-record)
`,
	"uninstall": `Removes the package's entries from every mise config file that declares it,
then removes the keg (formulae) or prunes the cask through mise.
`,
	"autoremove": `Runs ` + "`mise bootstrap packages prune`" + `, which removes every formula that no mise
config declares and no declared formula or cask needs.
`,
}

func cmdHelp(args []string) {
	if len(args) == 0 {
		printUsage(os.Stdout)
		return
	}
	printCommandHelp(canonical(args[0]))
}

func cmdCommands(args []string) {
	o := parseArgs(args, nil, nil)
	var names []string
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	if o.Has("quiet") {
		for _, n := range names {
			fmt.Println(n)
		}
		return
	}
	ui.Ohai("Built-in commands")
	ui.PutsColumns(names)
	fmt.Println()
	ui.Ohai("Aliases")
	var al []string
	for a, t := range aliases {
		al = append(al, a+" → "+t)
	}
	sort.Strings(al)
	ui.PutsColumns(al)
}
