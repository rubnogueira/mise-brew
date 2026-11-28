package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/ui"
)

// flagSpec is one option of a command, as Homebrew documents it.
type flagSpec struct {
	short string
	long  string
	value bool // takes a value (--long=VALUE or --long VALUE)
	// optional: the value may only be attached (--long=VALUE); a bare --long
	// is valid on its own and never consumes the next argument.
	optional bool
	desc     string
}

// Spec lines: "-s, --long=  description" ("=" marks a value flag, "[=]" an
// optional-value flag such as --json[=v2]; short is optional).
var globalFlagLines = `
-d, --debug  Display any debugging information.
-q, --quiet  Make some output more quiet.
-v, --verbose  Make some output more verbose.
-h, --help  Show this message.`

var caskDirFlagLines = `
--appdir=  Target location for Applications (default: /Applications).
--keyboard-layoutdir=  Target location for Keyboard Layouts.
--colorpickerdir=  Target location for Color Pickers.
--prefpanedir=  Target location for Preference Panes.
--qlplugindir=  Target location for Quick Look Plugins.
--mdimporterdir=  Target location for Spotlight Plugins.
--dictionarydir=  Target location for Dictionaries.
--fontdir=  Target location for Fonts.
--servicedir=  Target location for Services.
--input-methoddir=  Target location for Input Methods.
--internet-plugindir=  Target location for Internet Plugins.
--audio-unit-plugindir=  Target location for Audio Unit Plugins.
--vst-plugindir=  Target location for VST Plugins.
--vst3-plugindir=  Target location for VST3 Plugins.
--screen-saverdir=  Target location for Screen Savers.
--language=  Comma-separated list of language codes to prefer for cask installation.
--no-binaries  Disable linking of helper executables.
--binaries  Enable linking of helper executables.
--require-sha  Require all casks to have a checksum.
--quarantine  Set the quarantine attribute on the installed app.
--no-quarantine  Do not set the quarantine attribute (mise's default).
--skip-cask-deps  Skip installing cask dependencies.`

var installCommonLines = `
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.
-f, --force  Install formulae without checking for previously installed keg-only or non-migrated versions.
--ignore-dependencies  With --build-from-source: build without installing dependencies first.
-s, --build-from-source  Compile formula from source even if a bottle is available.
--force-bottle  Install from a bottle if it exists.
--include-test  Install testing dependencies (with --build-from-source).
--HEAD  Build and install the HEAD version from its upstream repository.
--fetch-HEAD  Fetch the upstream repository to detect if the HEAD installation is outdated.
--keep-tmp  Retain the temporary files created during a source build.
--debug-symbols  Generate debug symbols on build. Source will be retained in a cache directory.
--build-bottle  Prepare the formula for eventual bottling during installation, skipping any post-install steps.
--skip-post-install  Build from source but skip any post-install steps.
--skip-link  Install but skip linking the keg into the prefix.
--as-dependency  Install but mark as installed as a dependency and not on request.
--bottle-arch=  Optimise bottles for the specified architecture rather than the oldest architecture supported by the version of macOS the bottles are built on.
--cc=  Attempt to compile using the specified compiler (with --build-from-source).
-i, --interactive  Download and patch formula, then open a shell.
-g, --git  With --interactive: create a Git repository of the source.
--overwrite  Delete files that already exist in the prefix while linking.
--display-times  Print install times for each package at the end of the run.
--ask  Ask for confirmation before downloading and installing formulae.
--adopt  Adopt existing artifacts in the destination that are identical to those being installed.
--no-record  Install without recording the package in mise config (mise-brew).`

var commandFlagLines = map[string]string{
	"install": `
-n, --dry-run  Show what would be installed, but do not actually install anything.
--only-dependencies  Install the dependencies but do not install the formula itself.` + installCommonLines + caskDirFlagLines,
	"reinstall": installCommonLines + caskDirFlagLines + `
--zap  For use with brew reinstall --cask. Remove all files associated with a cask.`,
	"upgrade": `
-n, --dry-run  Show what would be upgraded, but do not actually upgrade anything.
--greedy  Also include casks with auto_updates true or version :latest.
--greedy-latest  Also include casks with version :latest.
--greedy-auto-updates  Also include casks with auto_updates true.` + installCommonLines + caskDirFlagLines,
	"uninstall": `
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.
-f, --force  Delete all installed versions of formula. Uninstall even if cask is not installed.
--zap  Remove all files associated with a cask. May remove files shared between applications.
--ignore-dependencies  Don't fail uninstall, even if formula is a dependency of any installed formulae.
-n, --dry-run  Show what would be removed without removing anything (mise-brew).`,
	"update": `
-f, --force  Always do a slower, full update check.
--merge  Use git merge to apply updates (ignored).
--auto-update  Run on auto-updates (ignored).`,
	"outdated": `
--formula, --formulae  List only outdated formulae.
--cask, --casks  List only outdated casks.
--json[=]  Print output in JSON format (v2, the default, or v1).
--fetch-HEAD  Fetch the upstream repository to detect if the HEAD installation is outdated.
-g, --greedy  Also include outdated casks with auto_updates true or version :latest.
--greedy-latest  Also include outdated casks including those with version :latest.
--greedy-auto-updates  Also include outdated casks including those with auto_updates true.`,
	"autoremove": `
-n, --dry-run  List what would be uninstalled, but do not actually uninstall anything.
--mise  Use mise's rule instead: remove every formula no mise config declares or needs.`,
	"cleanup": `
--prune=  Remove all cache files older than specified days. If you want to remove everything, use --prune=all.
-n, --dry-run  Show what would be removed, but do not actually remove anything.
-s, --scrub  Scrub the cache, including downloads for even the latest versions.
--prune-prefix  Only prune the symlinks and directories from the prefix and remove no other files.`,
	"bundle": `
--file=  Read from or write to the Brewfile from this location. Use --file=- to pipe to stdin/stdout.
--global  Read from or write to the Brewfile from $HOMEBREW_BUNDLE_FILE_GLOBAL or ~/.Brewfile.
--no-upgrade  install does not run brew upgrade on outdated dependencies.
--upgrade  install runs brew upgrade on outdated dependencies, even if HOMEBREW_BUNDLE_NO_UPGRADE is set.
--install  Run install before continuing to other operations.
-f, --force  dump overwrites an existing Brewfile; cleanup actually performs its cleanup operations.
--cleanup  install performs cleanup operation, same as running cleanup --force.
--no-lock  No lockfile is written (always the case).
--all  list all dependencies.
--formula, --formulae, --brews  list or dump Homebrew formula dependencies.
--cask, --casks  list or dump Homebrew cask dependencies.
--tap, --taps  list or dump tap dependencies.
--mas  list or dump Mac App Store dependencies.
--vscode  list or dump VSCode (and forks/variants) extensions.
--go  list or dump Go packages.
--cargo  list or dump Cargo packages.
--uv  list or dump uv tools.
--npm  list or dump npm packages.
--flatpak  list or dump Flatpak packages.
--whalebrew  list or dump Whalebrew dependencies.
--krew  list or dump Krew plugins.
--winget  list or dump WinGet packages (WSL only).
--no-vscode  dump without VSCode extensions.
--no-go  dump without Go packages.
--no-cargo  dump without Cargo packages.
--no-uv  dump without uv tools.
--no-npm  dump without npm packages.
--no-flatpak  dump without Flatpak packages.
--no-mas  dump without Mac App Store apps.
--no-tap  dump without taps.
--no-brew  dump without formulae.
--no-cask  dump without casks.
--describe  dump adds a description comment above each line.
--no-restart  dump does not add restart_service to formula lines.
--zap  cleanup casks using the zap command instead of uninstall.
--check  Check that all dependencies in the Brewfile are installed before running exec, sh, or env.
--services  Temporarily start services while running exec or sh.
--no-secrets  Attempt to remove secrets from the environment before exec, sh, or env.
--sandbox=  exec: run the command in Homebrew's sandbox, allowing writes to the path and Homebrew's temporary and cache directories.
--deny-network  exec: deny network access from inside the sandbox.`,
	"tap": `
--custom-remote  Install or change a tap with a custom remote.
--repair  Add missing symlinks to tap manpages and shell completions (no-op).
--eval-all  Evaluate all formulae, casks and aliases in the new tap to check validity.
-f, --force  Force install core taps even under API mode.`,
	"untap": `
-f, --force  Untap even if formulae or casks from this tap are currently installed.`,
	"tap-info": `
--installed  Show information on each installed tap.
--json[=]  Print a JSON representation of tap. Currently the default and only accepted value is v1.`,
	"link": `
--overwrite  Delete files that already exist in the prefix while linking.
-n, --dry-run  List files which would be linked or deleted by brew link --overwrite without actually linking or deleting any files.
-f, --force  Allow keg-only formulae to be linked.
--HEAD  Link the HEAD version of the formula if it is installed.`,
	"unlink": `
-n, --dry-run  List files which would be unlinked without actually unlinking or deleting any files.`,
	"services": `
--all  Run subcommand on all services.
--file=  Use the service file from this location to start the service.
--sudo-service-user=  When run as root on macOS, run the service(s) as this user.
--max-wait=  Wait at most this many seconds for stop to finish stopping a service.
--no-wait  Don't wait for stop to finish stopping the service.
--keep  When stopped, don't unregister the service from launching at login (or boot).
--json  Output as JSON.`,
	"tab": `
--formula, --formulae  Only mark formulae.
--cask, --casks  Only mark casks.
--installed-on-request  Mark installed_formula or installed_cask as installed on request.
--no-installed-on-request  Mark installed_formula or installed_cask as not installed on request.`,
	"list": `
--formula, --formulae  List only formulae.
--cask, --casks  List only casks.
--full-name  Print formulae with fully-qualified names.
--versions  Show the version number for installed formulae.
--multiple  Only show formulae with multiple versions installed.
--pinned  List only pinned formulae.
--installed-on-request  List the formulae installed on request.
--installed-as-dependency  List the formulae installed as dependencies.
--poured-from-bottle  List the formulae installed from a bottle.
--built-from-source  List the formulae compiled from source.
-1  Force output to be one entry per line.
-l  List formulae and/or casks in long format.
-r  Reverse the order of formulae and/or casks sort.
-t  Sort formulae and/or casks by time modified, listing most recently modified first.`,
	"info": `
--analytics  List global Homebrew analytics data or, if specified, installation and build error data for formula.
--days=  How many days of analytics data to retrieve (30, 90 or 365).
--category=  Which type of analytics data to retrieve (install, install-on-request, build-error, cask-install).
--github  Open the GitHub source page for formula and cask in a browser.
--fetch-manifest  Fetch GitHub Packages manifest for extra information when formula is not installed.
--json[=]  Print a JSON representation (v1 or v2).
--installed  Print JSON of formulae that are currently installed.
--eval-all  Evaluate all available formulae and casks to print their JSON.
--variations  Include the variations hash in each formula's JSON output.
--sizes  Show the size of installed formulae and casks.
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.`,
	"search": `
--formula, --formulae  Search for formulae.
--cask, --casks  Search for casks.
--desc  Search for formulae with a description matching text and casks with a name or description matching text.
--eval-all  Evaluate all available formulae and casks.
--pull-request  Search for GitHub pull requests containing text.
--open  Search for only open GitHub pull requests.
--closed  Search for only closed GitHub pull requests.
--alpine  Search for text in the given database.
--repology  Search for text in the given database.
--macports  Search for text in the given database.
--fink  Search for text in the given database.
--opensuse  Search for text in the given database.
--fedora  Search for text in the given database.
--archlinux  Search for text in the given database.
--debian  Search for text in the given database.
--ubuntu  Search for text in the given database.`,
	"desc": `
-s, --search  Search both names and descriptions for text.
-n, --name  Search just names for text.
-d, --description  Search just descriptions for text.
--eval-all  Evaluate all available formulae and casks.
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.`,
	"deps": `
-n, --topological  Sort dependencies in topological order.
-1, --direct  Show only the direct dependencies declared in the formula.
--union  Show the union of dependencies for multiple formula, instead of the intersection.
--full-name  List dependencies by their full name.
--include-build  Include :build dependencies for formula.
--include-optional  Include :optional dependencies for formula.
--include-test  Include :test dependencies for formula (non-recursive unless --include-build).
--skip-recommended  Skip :recommended dependencies for formula.
--include-requirements  Include requirements in addition to dependencies for formula.
--tree  Show dependencies as a tree.
--prune  Prune parts of tree already seen.
--graph  Show dependencies as a directed graph.
--dot  Show text-based graph description in DOT format.
--annotate  Mark any build, test, implicit, optional, or recommended dependencies as such in the output.
--installed  List dependencies for formulae that are currently installed.
--missing  Show only missing dependencies.
--declared  Show only the dependencies declared in the formula, not the installed runtime dependencies.
--eval-all  Evaluate all available formulae and casks.
--for-each  Switch into the mode used by the --eval-all option, but only list dependencies for each provided formula.
--HEAD  Show dependencies for HEAD version instead of stable version.
--os=  Show dependencies for the given operating system.
--arch=  Show dependencies for the given CPU architecture.
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.`,
	"uses": `
--recursive  Resolve more than one level of dependencies.
--installed  Only list formulae and casks that are currently installed.
--missing  Only list formulae and casks that are not currently installed.
--eval-all  Evaluate all available formulae and casks.
--include-build  Include formulae that specify formula as a :build dependency.
--include-test  Include formulae that specify formula as a :test dependency.
--include-optional  Include formulae that specify formula as an :optional dependency.
--skip-recommended  Skip all formulae that specify formula as :recommended type dependency.
--formula, --formulae  Include only formulae.
--cask, --casks  Include only casks.`,
	"leaves": `
-r, --installed-on-request  Only list leaves that were manually installed.
-p, --installed-as-dependency  Only list leaves that were installed as dependencies.`,
	"missing": `
--hide=  Act as if none of the specified hidden are installed.`,
	"home": `
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.`,
	"cat": `
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.`,
	"options": `
--compact  Show all options on a single line separated by spaces.
--installed  Show options for formulae that are currently installed.
--eval-all  Evaluate all available formulae and casks.
--command=  Show options for the specified command.`,
	"which-formula": `
--explain  Output explanation of how to get cmd by installing one of the providing formulae.
--skip-update  Skip updating the executables database if any version exists on disk.`,
	"fetch": `
--os=  Download for the given operating system.
--arch=  Download for the given CPU architecture.
--bottle-tag=  Download a bottle for given tag.
--HEAD  Fetch HEAD version instead of stable version (not supported).
-f, --force  Remove a previously cached version and re-fetch.
--retry  Retry if downloading fails or re-download if the checksum of a previously cached version no longer matches.
--deps  Also download dependencies for any listed formula.
-s, --build-from-source  Download source packages rather than a bottle.
--build-bottle  Download source packages (for eventual bottling) rather than a bottle.
--force-bottle  Download a bottle if it exists for the current or newest version of macOS.
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.`,
	"--prefix": `
--unbrewed  List files in Homebrew's prefix not installed by Homebrew.
--installed  Outputs nothing and returns a failing status code if formula is not installed.
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.`,
	"--cellar":     ``,
	"--caskroom":   ``,
	"--repository": ``,
	"--version":    ``,
	"--cache": `
-s, --build-from-source  Show the cache file used when building from source.
--force-bottle  Show the cache file used when pouring a bottle.
--bottle-tag=  Show the cache file used when pouring a bottle for the given tag.
--HEAD  Show the cache file used when building from HEAD.
--os=  Show cache file for the given operating system.
--arch=  Show cache file for the given CPU architecture.
--formula, --formulae  Only show cache files for formulae.
--cask, --casks  Only show cache files for casks.`,
	"--env": `
--shell=  Generate a list of environment variables for the specified shell, or --shell=auto to detect the current shell.
--plain  Generate plain output even when piped.`,
	"shellenv": ``,
	"config":   ``,
	"doctor": `
--list-checks  List all audit methods.
-D, --audit-debug  Enable debugging and profiling of audit methods.`,
	"commands": `
--include-aliases  Include aliases of internal commands.`,
	"help":        ``,
	"analytics":   ``,
	"developer":   ``,
	"completions": ``,
	"sh": `
--env=  Use the standard PATH instead of superenv's when std is passed.
-c, --cmd=  Execute commands in a non-interactive shell.`,
	"ruby": `
-r=  Load a library using ` + "`require`" + `.
-e=  Execute the given text string as a script.`,
	"irb": `
--examples  Show several examples.
--pry  Use Pry instead of IRB.`,
	"sandbox-exec": `
--deny-network  Deny network access from inside the sandbox.`,
	"--taps": ``,
	"exec": `
--formulae=  Comma-separated formulae to install and add to ` + "`PATH`" + ` before running <command>.
--sandbox=  Run <command> in Homebrew's sandbox, allowing writes to <path> and Homebrew's temporary and cache directories.
--deny-network  Deny network access from inside the sandbox.`,
	"as-brew-user":        ``,
	"as-console-user":     ``,
	"source":              ``,
	"generate-cask-token": ``,
	"find-appcast":        ``,
	"bump-compatibility-version": `
-n, --dry-run  Print what would be done rather than doing it.
--write-only  Make the expected file modifications without taking any Git actions.
--message=  Append <message> to the default commit message.`,
	"audit": `
--os=  Audit the given operating system. (Pass ` + "`all`" + ` to audit all operating systems.)
--arch=  Audit the given CPU architecture. (Pass ` + "`all`" + ` to audit all architectures.)
--strict  Run additional, stricter style checks.
--git  Run additional, slower style checks that navigate the Git repository.
--online  Run additional, slower style checks that require a network connection.
--installed  Only check formulae and casks that are currently installed.
--eval-all  Evaluate all available formulae and casks, whether installed or not, to audit them.
--new  Run various additional style checks to determine if a new formula or cask is eligible for Homebrew.
--signing  Audit for app signatures, which are required by macOS on ARM.
--no-signing  Do not audit for app signatures.
--changed  Check files that were changed from the main branch.
--tap=  Check formulae and casks within the given tap, specified as <user>/<repo>.
--fix  Fix style violations automatically using RuboCop's auto-correct feature.
--display-cop-names  Include the RuboCop cop name for each violation in the output.
--display-filename  Prefix every line of output with the file or formula name being audited.
--skip-style  Skip running non-RuboCop style checks.
-D, --audit-debug  Enable debugging and profiling of audit methods.
--only=  Specify a comma-separated <method> list to only run the methods named audit_<method>.
--except=  Specify a comma-separated <method> list to skip running the methods named audit_<method>.
--only-cops=  Specify a comma-separated <cops> list to check for violations of only the listed RuboCop cops.
--except-cops=  Specify a comma-separated <cops> list to skip checking for violations of the listed RuboCop cops.
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.`,
	"update-python-resources": `
-p, --print-only  Print the updated resource blocks instead of changing <formula>.
-s, --silent  Suppress any output.
--ignore-errors  Record all discovered resources, even those that can't be resolved successfully.
--ignore-non-pypi-packages  Don't fail if <formula> is not a PyPI package.
--ignore-main-package-cooldown  Bypass the release cooldown for <formula>'s own package when resolving resources.
--install-dependencies  Install missing dependencies required to update resources.
--version=  Use the specified <version> when finding resources for <formula>.
--package-name=  Use the specified <package-name> when finding resources for <formula>.
--extra-packages=  Include these additional packages when finding resources.
--exclude-packages=  Exclude these packages when finding resources.`,
	"update-perl-resources": `
-p, --print-only  Print the updated resource blocks instead of changing <formula>.
-s, --silent  Suppress any output.
--ignore-errors  Continue processing even if some resources can't be resolved.`,
	"formula-python-resources": `
--all  Include all available formulae.
--tap=  Only include formulae from the named tap. Requires --all.`,
	"lgtm": `
--online  Run additional, slower checks that require a network connection.`,
	"generate-zap": `
--name  Treat the argument as a raw application name instead of a cask token.
--tap-source  Load the selected registered tap source for cask CI.`,
	"benchmark": `
--exec  Run hyperfine with the arguments given after -- instead of Homebrew's own workloads.
--runs=  Number of repetitions of each workload. Defaults to 3.`,
	"vulns": `
-d, --deps  Also check the dependencies of named formulae.
--no-ignore-patches  Report vulnerabilities even when a formula patch resolves them.
--brewfile[=]  Check formulae listed in a Brewfile. Defaults to ./Brewfile; use --brewfile=<path> to specify another.
--fix-available  Only report vulnerabilities that have a released version fix available.
--no-fix-available  Only report vulnerabilities that do not have a released version fix available.
--fix-type=  Filter findings by fix type: released, patch, any, none, unreleased.
--list-skipped  List packages skipped due to missing or unsupported source URL.
-s, --severity=  Only report findings at or above: low, medium, high, critical.
-m, --max-summary=  Truncate summaries to <n> characters (default 60, 0 for no limit).
-j, --json  Output findings and scan coverage as JSON.`,
	"bump-formula-pr": `
-n, --dry-run  Print what would be done rather than doing it.
--write-pr-to=  Write the proposed formula changes and pull request details as JSON in <directory> for publication in a separate step.
--write-only  Make the expected file modifications without taking any Git actions.
--commit  When passed with --write-only, generate a new commit after writing changes to the formula file.
--no-audit  Don't run brew audit before opening the PR.
--strict  Run brew audit --strict before opening the PR.
--online  Run brew audit --online before opening the PR.
--no-browse  Print the pull request URL instead of opening in a browser.
--no-fork  Don't try to fork the repository.
--mirror=  Use the specified <URL> as a mirror URL. If <URL> is a comma-separated list of URLs, multiple mirrors will be added.
--fork-org=  Use the specified GitHub organisation for forking.
--version=  Use the specified <version> to override the value parsed from the URL or tag.
--message=  Prepend <message> to the default pull request message.
--url=  Specify the <URL> for the new download.
--sha256=  Specify the <SHA-256> checksum of the new download.
--tag=  Specify the new git commit <tag> for the formula.
--revision=  Specify the new commit <revision> corresponding to the specified git <tag> or specified <version>.
-f, --force  Remove all mirrors if --mirror was not specified.
--install-dependencies  Install missing dependencies required to update resources.
--python-package-name=  Use the specified <package-name> when finding Python resources for <formula>.
--python-extra-packages=  Include these additional Python packages when finding resources.
--python-exclude-packages=  Exclude these Python packages when finding resources.
--bump-synced=  (hidden)
--resource-versions=  JSON-encoded resource version data from brew bump.`,
	"bump-cask-pr": `
-n, --dry-run  Print what would be done rather than doing it.
--write-pr-to=  Write the proposed cask changes and pull request details as JSON in <directory> for publication in a separate step.
--write-only  Make the expected file modifications without taking any Git actions.
--commit  When passed with --write-only, generate a new commit after writing changes to the cask file.
--no-audit  Don't run brew audit before opening the PR.
--no-style  Don't run brew style --fix before opening the PR.
--no-browse  Print the pull request URL instead of opening in a browser.
--no-fork  Don't try to fork the repository.
--version=  Specify the new <version> for the cask.
--version-arm=  Specify the new cask <version> for macOS on ARM.
--version-intel=  Specify the new cask <version> for macOS on Intel.
--version-linux-arm=  Specify the new cask <version> for Linux on ARM.
--version-linux-intel=  Specify the new cask <version> for Linux on Intel.
--message=  Prepend <message> to the default pull request message.
--url=  Specify the <URL> for the new download.
--sha256=  Specify the <SHA-256> checksum of the new download.
--fork-org=  Use the specified GitHub organisation for forking.`,
	"bump": `
--full-name  Print formulae/casks with fully-qualified names.
--no-pull-requests  Do not retrieve pull requests from GitHub.
--auto  Read the list of formulae/casks from the tap autobump list.
--no-autobump  Ignore formulae/casks in autobump list (official repositories only).
--formula, --formulae  Check only formulae.
--cask, --casks  Check only casks.
--eval-all  Evaluate all available formulae and casks.
--repology  Use Repology to check for outdated packages.
--tap=  Check formulae and casks within the given tap, specified as <user>/<repo>.
--installed  Check formulae and casks that are currently installed.
--no-fork  Don't try to fork the repository.
--open-pr  Open a pull request for the new version if none have been opened yet.
--write-pr-to=  With --formula or --cask, write one JSON file per proposed pull request in <directory> for later publication.
--prepare-prs=  (hidden)
--commit-pr-from=  (hidden)
--sign-pr  (hidden)
--start-with=  Letter or word that the list of package results should alphabetically follow.
--bump-synced  Bump additional formulae marked as synced with the given formulae.`,
	"bump-unversioned-casks": `
-n, --dry-run  Do everything except caching state and opening pull requests.
--limit=  Maximum runtime in minutes.
--state-file=  File for caching state.`,
	"bump-python-resources-pr": `
-n, --dry-run  Print what would be done rather than creating a pull request.
--no-fork  Don't try to fork the repository.
--install-dependencies  Install missing dependencies required to update resources.
--packages=  Names of vulnerable Python packages that must be updated.
--branch=  Branch name to use for the pull request.
--message=  Message to prepend to the pull request body.
--output=  Write the JSON result to this file instead of standard output.`,
	"create": `
--autotools  Create a basic template for an Autotools-style build.
--cabal  Create a basic template for a Cabal build.
--cask  Create a basic template for a cask.
--cmake  Create a basic template for a CMake-style build.
--crystal  Create a basic template for a Crystal build.
--go  Create a basic template for a Go build.
--meson  Create a basic template for a Meson-style build.
--node  Create a basic template for a Node build.
--perl  Create a basic template for a Perl build.
--python  Create a basic template for a Python build.
--ruby  Create a basic template for a Ruby build.
--rust  Create a basic template for a Rust build.
--zig  Create a basic template for a Zig build.
--no-fetch  Homebrew will not download <URL> to the cache and will thus not add its SHA-256 to the formula for you, nor will it check the GitHub API for GitHub projects (to fill out its description and homepage).
--HEAD  Indicate that <URL> points to the package's repository rather than a file.
--set-name=  Explicitly set the <name> of the new formula or cask.
--set-version=  Explicitly set the <version> of the new formula or cask.
--set-license=  Explicitly set the <license> of the new formula.
--tap=  Generate the new formula within the given tap, specified as <user>` + "`/`" + `<repo>.
-f, --force  Ignore errors for disallowed formula names and names that shadow aliases.`,
	"unbottled": `
--tag=  Use the specified bottle tag (e.g. ` + "`big_sur`" + `) instead of the current OS.
--dependents  Skip getting analytics data and sort by number of dependents instead.
--total  Print the number of unbottled and total formulae.
--lost  Print the ` + "`homebrew/core`" + ` commits where bottles were lost in the last week.
--eval-all  Evaluate all available formulae and casks, whether installed or not, to check them.`,
	"gist-logs": `
--with-hostname  Include the hostname in the Gist.
-n, --new-issue  Automatically create a new issue in the appropriate GitHub repository after creating the Gist.
-p, --private  The Gist will be marked private and will not appear in listings but will be accessible with its link.`,
	"verify": `
--os=  Download for the given operating system. (Pass ` + "`all`" + ` to download for all operating systems.)
--arch=  Download for the given CPU architecture. (Pass ` + "`all`" + ` to download for all architectures.)
--bottle-tag=  Download a bottle for given tag.
--deps  Also download dependencies for any listed <formula>.
-f, --force  Remove a previously cached version and re-fetch.
-j, --json  Return JSON for the attestation data for each bottle.`,
	"bump-revision": `
-n, --dry-run  Print what would be done rather than doing it.
--remove-bottle-block  Remove the bottle block in addition to bumping the revision.
--write-only  Make the expected file modifications without taking any Git actions.
--message=  Append <message> to the default commit message.`,
	"mcp-server": `
--ping  Start the server, act as if receiving a ping and then exit.`,
	"livecheck": `
--full-name  Print formulae and casks with fully-qualified names.
--tap=  Check formulae and casks within the given tap, specified as <user>` + "`/`" + `<repo>.
--eval-all  Evaluate all available formulae and casks, whether installed or not, to check them.
--installed  Check formulae and casks that are currently installed.
--newer-only  Show the latest version only if it's newer than the current formula or cask version.
--json  Output information in JSON format.
-r, --resources  Also check resources for formulae.
-q, --quiet  Suppress warnings, don't print a progress bar for JSON output.
--formula, --formulae  Only check formulae.
--cask, --casks  Only check casks.
--extract-plist  Enable checking multiple casks with ExtractPlist strategy.
--autobump  Include packages that are autobumped by BrewTestBot. By default these are skipped.`,
	"nodenv-sync":     ``,
	"pyenv-sync":      ``,
	"rbenv-sync":      ``,
	"version-install": ``,
	"trust": `
--tap, --taps  Trust the named tap.
--formula, --formulae  Trust the named formula.
--cask, --casks  Trust the named cask.
--command, --commands  Trust the named external command.
--json=  Print trusted entries as JSON. A <version> number is required. The only accepted value for <version> is ` + "`v1`" + `.`,
	"untrust": `
--tap  Untrust the named tap.
--formula, --formulae  Untrust the named formula.
--cask, --casks  Untrust the named cask.
--command, --commands  Untrust the named external command.`,
	"bottle": `
--skip-relocation  Do not check if the bottle can be marked as relocatable.
--force-core-tap  Build a bottle even if <formula> is not in ` + "`homebrew/core`" + ` or any installed taps.
--no-rebuild  If the formula specifies a rebuild version, remove it from the generated DSL.
--keep-old  If the formula specifies a rebuild version, attempt to preserve its value in the generated DSL.
--json  Write bottle information to a JSON file, which can be used as the value for ` + "`--merge`" + `.
--merge  Generate an updated bottle block for a formula and optionally merge it into the formula file. Instead of a formula name, requires the path to a JSON file generated with ` + "`brew bottle --json`" + ` <formula>.
--write  Write changes to the formula file. A new commit will be generated unless ` + "`--no-commit`" + ` is passed.
--no-commit  When passed with ` + "`--write`" + `, a new commit will not generated after writing changes to the formula file.
--only-json-tab  When passed with ` + "`--json`" + `, the tab will be written to the JSON file but not the bottle.
--no-all-checks  Don't try to create an ` + "`all`" + ` bottle or stop a no-change upload.
--committer=  Specify a committer name and email in ` + "`git`" + `'s standard author format.
--root-url=  Use the specified <URL> as the root of the bottle's URL instead of Homebrew's default.
--root-url-using=  Use the specified download strategy class for downloading the bottle's URL instead of Homebrew's default.`,
	"extract": `
--git-revision=  Search for the specified <version> of <formula> starting at <revision> instead of HEAD.
--version=  Extract the specified <version> of <formula> instead of the most recent.
-f, --force  Overwrite the destination formula if it already exists.`,
	"tap-new": `
--no-git  Don't initialise a Git repository for the tap.
--pull-label=  Ignored; publishing pull requests is now manually dispatched.
--branch=  Initialise a Git repository and set up GitHub Actions workflows with the specified branch name (default: ` + "`main`" + `).
--github-packages  Upload bottles to GitHub Packages.`,
	"log": `
-p, --patch  Also print patch from commit.
--stat  Also print diffstat from commit.
--oneline  Print only one commit per line.
-1  Print only one commit.
-n, --max-count=  Print only a specified number of commits.
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.`,
	"linkage": `
--test  Show only missing libraries and exit with a non-zero status if any missing libraries are found.
--strict  Exit with a non-zero status if any undeclared dependencies with linkage are found.
--reverse  For every library that a keg references, print its dylib path followed by the binaries that link to it.
--cached  Print the cached linkage values stored (computed fresh by mise-brew).`,
	"unpack": `
--destdir=  Create subdirectories in the directory named by path instead.
--patch  Patches for formula will be applied to the unpacked source.
-g, --git  Initialise a Git repository in the unpacked source.
-f, --force  Overwrite the destination directory if it already exists.`,
	"edit": `
--formula, --formulae  Treat all named arguments as formulae.
--cask, --casks  Treat all named arguments as casks.
--print-path  Print the file path to be edited, without opening an editor.`,
	"formula":     ``,
	"postinstall": ``,
	"test": `
-f, --force  Test formulae even if they are unlinked.
--keep-tmp  Retain the temporary files created for the test.`,
	"alias":                  `--edit  Edit aliases in a text editor.`,
	"unalias":                ``,
	"command-not-found-init": ``,
	"which-update":           ``,
	"command":                ``,
	"pin":                    ``,
	"unpin":                  ``,
	"formulae":               ``,
	"casks":                  ``,
	"docs":                   ``,
	"migrate":                `-f, --force  Treat installed formula and provided formula as if they are from the same taps and migrate them anyway.`,
	"readall": `--os=  Read using the given operating system.
--arch=  Read using the given CPU architecture.
--aliases  Verify any alias symlinks in each tap.
--syntax  Syntax-check all of Homebrew's Ruby files.
--eval-all  Evaluate all available formulae and casks.
--no-simulate  Don't simulate other system configurations.`,
	"vendor-install": ``,
	"install-bundler-gems": `--groups=  Installs the specified comma-separated list of gem groups.
--add-groups=  Installs the specified comma-separated list of gem groups, in addition to those already installed.`,
	"setup-ruby":       ``,
	"update-if-needed": ``,
}

var commandSpecs map[string][]flagSpec

func parseFlagLines(lines string) []flagSpec {
	var out []flagSpec
	for _, l := range strings.Split(lines, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		head, desc, _ := strings.Cut(l, "  ")
		var short []string
		var longs []string
		for _, part := range strings.Split(head, ",") {
			part = strings.TrimSpace(part)
			switch {
			case strings.HasPrefix(part, "--"):
				longs = append(longs, part[2:])
			case strings.HasPrefix(part, "-"):
				short = append(short, part[1:])
			}
		}
		value, optional := false, false
		for i, lg := range longs {
			if strings.HasSuffix(lg, "[=]") {
				optional = true
				longs[i] = strings.TrimSuffix(lg, "[=]")
			} else if strings.HasSuffix(lg, "=") {
				value = true
				longs[i] = strings.TrimSuffix(lg, "=")
			}
		}
		s := ""
		if len(short) > 0 {
			s = short[0]
		}
		if len(longs) == 0 { // short-only flags such as -1, -l (or -r= with a value)
			v := strings.HasSuffix(s, "=")
			s = strings.TrimSuffix(s, "=")
			out = append(out, flagSpec{short: s, long: s, value: v, desc: strings.TrimSpace(desc)})
			continue
		}
		for i, lg := range longs {
			fs := flagSpec{long: lg, value: value, optional: optional, desc: strings.TrimSpace(desc)}
			if i == 0 {
				fs.short = s
			}
			out = append(out, fs)
		}
	}
	return out
}

func init() {
	commandSpecs = map[string][]flagSpec{}
	global := parseFlagLines(globalFlagLines)
	for name, lines := range commandFlagLines {
		specs := parseFlagLines(lines)
		// Command-specific short letters (e.g. desc -d) override the global ones.
		taken := map[string]bool{}
		for _, s := range specs {
			if s.short != "" {
				taken[s.short] = true
			}
		}
		for _, g := range global {
			if taken[g.short] {
				g.short = ""
			}
			specs = append(specs, g)
		}
		commandSpecs[name] = specs
	}
}

// shortMap returns the short->long mapping for a command.
func shortMap(cmd string) map[string]string {
	m := map[string]string{}
	for _, s := range commandSpecs[cmd] {
		if s.short != "" {
			m[s.short] = s.long
		}
	}
	return m
}

func valueFlags(cmd string) []string {
	var out []string
	for _, s := range commandSpecs[cmd] {
		if s.value {
			out = append(out, s.long)
		}
	}
	return out
}

// optionalValueFlags lists flags whose value must be attached (--json=v2); a
// bare --json is complete and never takes the next argument.
func optionalValueFlags(cmd string) []string {
	var out []string
	for _, s := range commandSpecs[cmd] {
		if s.optional {
			out = append(out, s.long)
		}
	}
	return out
}

func lenient() bool { return os.Getenv("MISEBREW_LENIENT") != "" }

// validateFlags rejects options Homebrew would reject, like brew's own parser.
// passthroughCommands take another command's arguments after their own
// (as Homebrew's shell commands parse them), so only they check them.
var passthroughCommands = map[string]bool{"exec": true, "as-brew-user": true, "as-console-user": true}

func validateFlags(cmd string, args []string) {
	specs, ok := commandSpecs[cmd]
	if !ok || lenient() || passthroughCommands[cmd] {
		return
	}
	known := map[string]flagSpec{}
	short := map[string]bool{}
	for _, s := range specs {
		known[s.long] = s
		if s.short != "" {
			short[s.short] = true
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return
		}
		switch {
		case strings.HasPrefix(a, "--"):
			k, _, hasV := strings.Cut(a[2:], "=")
			s, ok := known[k]
			if !ok {
				invalidOption(cmd, a)
			}
			if s.value && !s.optional && !hasV {
				if i+1 >= len(args) {
					ui.Onoe("Invalid usage: option --%s requires an argument", k)
					ui.Exit(1)
				}
				i++
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if long := shortMap(cmd)[string(a[1])]; long != "" && known[long].value {
				if len(a) == 2 {
					i++
				}
				continue
			}
			for _, r := range a[1:] {
				if !short[string(r)] && known[string(r)].long == "" {
					invalidOption(cmd, a)
				}
			}
		}
	}
}

func invalidOption(cmd, opt string) {
	printCommandHelpTo(os.Stderr, cmd)
	fmt.Fprintln(os.Stderr)
	ui.Onoe("invalid option: %s", opt)
	ui.Exit(1)
}

func printCommandHelpTo(w *os.File, name string) {
	c := commands[name]
	if c == nil {
		return
	}
	fmt.Fprintf(w, "Usage: brew %s\n\n%s\n", c.usage, c.summary)
	if h, ok := extraHelp[name]; ok {
		fmt.Fprint(w, "\n"+h)
	}
	var specs, globals []flagSpec
	for _, s := range commandSpecs[name] {
		if isGlobalFlag(s.long) {
			globals = append(globals, s)
		} else {
			specs = append(specs, s)
		}
	}
	specs = append(specs, globals...)
	if len(specs) == 0 {
		return
	}
	fmt.Fprintln(w)
	for i := 0; i < len(specs); i++ {
		s := specs[i]
		left := "--" + s.long
		if s.long == s.short {
			left = "-" + s.short
		} else if s.short != "" {
			left = "-" + s.short + ", " + left
		}
		// Aliases share a description: print them on one line (--formula, --formulae).
		for i+1 < len(specs) && specs[i+1].desc == s.desc && specs[i+1].short == "" {
			i++
			left += ", --" + specs[i].long
		}
		if s.value {
			left += "="
		}
		fmt.Fprintf(w, "  %s%s\n", ui.PadRight(left, 30), wrapDesc(s.desc, 32))
	}
}

func isGlobalFlag(l string) bool {
	switch l {
	case "debug", "quiet", "verbose", "help":
		return true
	}
	return false
}

func wrapDesc(s string, indent int) string {
	width := 80 - indent
	var lines []string
	cur := ""
	for _, w := range strings.Fields(s) {
		if cur != "" && len(cur)+1+len(w) > width {
			lines = append(lines, cur)
			cur = w
			continue
		}
		if cur == "" {
			cur = w
		} else {
			cur += " " + w
		}
	}
	lines = append(lines, cur)
	return strings.Join(lines, "\n"+strings.Repeat(" ", indent))
}
