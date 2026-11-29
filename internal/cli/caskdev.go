package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/dlclark/regexp2"
	"gopkg.in/yaml.v3"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// Cask authoring: Cask::TokenGenerator (`brew generate-cask-token`) and
// Cask::Appcast (`brew find-appcast`).

var (
	preserveTrailingRe = regexp2.MustCompile(`(?:(?i:id3)|(?i:mp3)|(?i:3[\s-]*d)|(?i:diff3)|(?i:\A[^\d]+\+\Z))\Z`, regexp2.IgnoreCase)
	removeTrailingRe   = regexp2.MustCompile(`(?<=.)(?:\s+|\bapp|\b(?:quick[\s-]*)?launcher|\b(?:for)?[\s-]*mac(?:intosh|OS)?|\b(?:for)?[\s-]*os[\s-]*x|(?:\bfor\s*)?x.?86|(?:\bfor\s*)?\bppc|(?:\bfor\s*)?\barm(?:64|v\d+)?|(?:\bfor\s*)?\d+.?bits?|\b(?:for)?[\s-]*(?:oracle|apple|sun)*[\s-]*(?:jvm|java|jre)|\bgtk|\bqt|\bwx|\bcocoa|en\s*-\s*us|[^a-z0-9]+|\b(?:version|alpha|beta|gamma|release|release.?candidate)(?:[\s.\d-]*\d[\s.\d-]*)?)\Z`, regexp2.IgnoreCase)
)

func isASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

// plistValue reads key from an app's Info.plist (PlistBuddy on macOS,
// plutil or the XML otherwise).
func plistValue(plist, key string) string {
	if out, err := exec.Command("/usr/libexec/PlistBuddy", "-c", "Print "+key, plist).Output(); err == nil {
		return strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	}
	b, err := os.ReadFile(plist)
	if err != nil {
		return ""
	}
	if out, err := exec.Command("plutil", "-convert", "xml1", "-o", "-", plist).Output(); err == nil {
		b = out
	}
	m := regexp.MustCompile(`<key>` + regexp.QuoteMeta(key) + `</key>\s*<string>([^<]*)</string>`).FindSubmatch(b)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(string(m[1]))
}

func englishAppName(app string) string {
	if isASCII(app) || !paths.IsDir(app) {
		return app
	}
	plist := filepath.Join(app, "Contents", "Info.plist")
	for _, k := range []string{"CFBundleDisplayName", "CFBundleName"} {
		if v := plistValue(plist, k); v != "" && isASCII(v) {
			return v
		}
	}
	for _, dir := range []string{"en.lproj", "English.lproj"} {
		if b, err := os.ReadFile(filepath.Join(app, "Contents", "Resources", dir, "InfoPlist.strings")); err == nil {
			s := string(b)
			if len(b) >= 2 && (b[0] == 0xff && b[1] == 0xfe) {
				u := make([]rune, 0, len(b)/2)
				for i := 2; i+1 < len(b); i += 2 {
					u = append(u, rune(b[i])|rune(b[i+1])<<8)
				}
				s = string(u)
			}
			if m := regexp.MustCompile(`(?m)^CFBundle(?:Display)?Name\s*=\s*"(.*)";\s*$`).FindStringSubmatch(s); m != nil && isASCII(m[1]) {
				return m[1]
			}
			break
		}
	}
	if v := plistValue(plist, "CFBundleExecutable"); v != "" && isASCII(v) {
		return v
	}
	return app
}

// simplifiedAppName is TokenGenerator.simplified_app_name.
func simplifiedAppName(app string) string {
	name := englishAppName(app)
	if _, err := os.Stat(name); err == nil {
		name = filepath.Base(name)
	}
	name = strings.NewReplacer("·", "-", "‧", "-", "・", "-", "･", "-").Replace(name)
	if !isASCII(name) {
		var b strings.Builder
		for _, r := range name {
			switch {
			case r <= unicode.MaxASCII:
				b.WriteRune(r)
			case latinDecomposition[r] != "":
				b.WriteString(latinDecomposition[r])
			}
		}
		name = b.String()
	}
	name = regexp.MustCompile(`(?i)\.app\z`).ReplaceAllString(name, "")
	name = strings.ReplaceAll(name, "_", " ")
	for {
		m, _ := removeTrailingRe.FindStringMatch(name)
		if m == nil {
			break
		}
		if p, _ := preserveTrailingRe.MatchString(name); p {
			break
		}
		name = name[:m.Index]
	}
	return name
}

// tokenFor is TokenGenerator.token_for.
func tokenFor(appName string) string {
	t := strings.ToLower(appName)
	t = strings.ReplaceAll(t, "+", " plus ")
	t = strings.ReplaceAll(t, "@", " at ")
	t = regexp.MustCompile(` +\z`).ReplaceAllString(t, "")
	t = regexp.MustCompile(` +`).ReplaceAllString(t, "-")
	t = regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(t, "")
	t = regexp.MustCompile(`--+`).ReplaceAllString(t, "-")
	t = regexp.MustCompile(`\A-+|-+\z`).ReplaceAllString(t, "")
	if t == "" {
		ui.Odie("Invalid usage: Could not determine a token from '%s'.", appName)
	}
	return t
}

func cmdGenerateCaskToken(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) != 1 {
		ui.Odie("Invalid usage: This command requires exactly 1 named argument.")
	}
	app := simplifiedAppName(o.Pos[0])
	token := tokenFor(app)
	if ui.Debug {
		fmt.Printf("Proposed Simplified App name: %s\n", app)
	}
	fmt.Printf("Proposed token:               %s\n", token)
	fmt.Printf("Proposed file name:           %s.rb\n", token)
	fmt.Printf("Cask Header Line:             cask %q do\n", token)
	var warnings []string
	if regexp.MustCompile(`\d`).MatchString(regexp.MustCompile(`@.*\z`).ReplaceAllString(token, "")) {
		warnings = append(warnings, fmt.Sprintf("'%s' contains digits. If they are a version number, remove them from the token and file name.", token))
	}
	homebrew.EnsureAPI()
	dup := homebrew.LookupCask(token) != nil
	if dup {
		warnings = append(warnings, fmt.Sprintf("A cask named '%s' already exists. Prepend the vendor name if this is not a duplicate.", token))
	}
	for _, w := range warnings {
		ui.Opoo("%s", w)
	}
	if dup {
		ui.Exit(1)
	}
}

func urlExists(u string) bool {
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return false
	}
	cmd := exec.Command("curl", "--disable", "--location", "--fail", "--silent", "--output", os.DevNull,
		"--connect-timeout", "10", "--max-time", "15", "--user-agent", "Homebrew/5.1.15", "--", u)
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err == nil
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		return false
	}
}

// findAppcast is Cask::Appcast.find: Sparkle's SUFeedURL, then Electron
// Builder's update metadata.
func findAppcast(app string) (url, strategy string) {
	plist := filepath.Join(app, "Contents", "Info.plist")
	if paths.FileExists(plist) {
		if u := plistValue(plist, "SUFeedURL"); u != "" && urlExists(u) {
			return u, "sparkle"
		}
	}
	b, err := os.ReadFile(filepath.Join(app, "Contents", "Resources", "app-update.yml"))
	if err != nil {
		return "", ""
	}
	var c map[string]any
	if yaml.Unmarshal(b, &c) != nil || c == nil {
		return "", ""
	}
	get := func(k string) string {
		if v, ok := c[k]; ok && v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	manifests := []string{"latest-mac.yml"}
	if ch := get("channel"); ch != "" && ch != "latest" {
		manifests = append(manifests, ch+"-mac.yml")
	}
	seen := map[string]bool{}
	for _, m := range manifests {
		for _, u := range []string{
			get("url") + "/" + m,
			get("url") + "/updates/latest/mac/" + m,
			"https://github.com/" + get("owner") + "/" + get("repo") + "/releases/latest/download/" + m,
			"https://" + get("bucket") + ".s3.amazonaws.com/" + m,
			"https://" + get("bucket") + ".s3.amazonaws.com/" + get("path") + "/" + m,
			"https://s3-" + get("region") + ".amazonaws.com/" + get("bucket") + "/" + get("path") + "/" + m,
			"https://s3.amazonaws.com/" + get("bucket") + "/" + get("path") + "/" + m,
			"https://" + get("name") + "." + get("region") + ".digitaloceanspaces.com/" + m,
			"https://" + get("name") + "." + get("region") + ".digitaloceanspaces.com/" + get("path") + "/" + m,
			get("endpoint") + "/" + get("bucket") + "/" + get("path") + "/" + m,
		} {
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") || strings.Contains(u, "///") || strings.Contains(u, "//.") {
				continue
			}
			u = regexp2Replace(u)
			if seen[u] {
				continue
			}
			seen[u] = true
			if urlExists(u) {
				return u, "electron_builder"
			}
		}
	}
	return "", ""
}

// regexp2Replace collapses repeated slashes not after a colon
// (gsub(%r{(?<!:)/{2,}}, "/")).
func regexp2Replace(u string) string {
	re := regexp2.MustCompile(`(?<!:)/{2,}`, 0)
	out, _ := re.Replace(u, "/", -1, -1)
	return out
}

func cmdFindAppcast(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) != 1 {
		ui.Odie("Invalid usage: This command requires exactly 1 named argument.")
	}
	url, strategy := findAppcast(o.Pos[0])
	if url == "" {
		fmt.Println("No appcast found.")
		return
	}
	fmt.Printf("Found :%s appcast!\n", strategy)
	fmt.Printf("livecheck do\n  url %s\n  strategy :%s\nend\n", rubyInspect(url), strategy)
}

var compatibilityLineRe = regexp.MustCompile(`(?m)^  compatibility_version (\d+)\n`)

func cmdBumpCompatibilityVersion(args []string) {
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
		f := resolvePackage(n, o.withFlag("formula", "")).f
		path := localFormulaFile(f)
		b, err := os.ReadFile(path)
		if err != nil {
			ui.Odie("%v", err)
		}
		src := string(b)
		cur, present := 0, false
		if m := compatibilityLineRe.FindStringSubmatch(src); m != nil {
			fmt.Sscanf(m[1], "%d", &cur)
			present = true
		}
		next := cur + 1
		if o.Has("dry-run") {
			if !ui.Quiet {
				if !present {
					ui.Ohai("add %q", fmt.Sprintf("compatibility_version %d", next))
				} else {
					ui.Ohai("replace %q with %q", fmt.Sprintf("compatibility_version %d", cur), fmt.Sprintf("compatibility_version %d", next))
				}
			}
		} else {
			line := fmt.Sprintf("  compatibility_version %d\n", next)
			if present {
				src = compatibilityLineRe.ReplaceAllLiteralString(src, line)
			} else {
				src = addStanzaAfter(src, []string{"include", "desc", "homepage", "url", "mirror", "version", "sha256", "license", "revision", "version_scheme"}, line)
			}
			if err := writeKeepingMode(path, []byte(src)); err != nil {
				ui.Odie("%v", err)
			}
		}
		message := fmt.Sprintf("%s: compatibility_version bump %s", f.Name, msg)
		if o.Has("dry-run") {
			ui.Ohai("git commit --no-edit --verbose --message=%s -- %s", message, path)
		} else if !o.Has("write-only") {
			gitCommitFile(path, message)
		}
	}
}

func gitCommitFile(path, message string) {
	cmd := exec.Command("git", "commit", "--no-edit", "--verbose", "--message="+message, "--", path)
	cmd.Dir, cmd.Env = filepath.Dir(path), gitNameEmailEnv()
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		ui.Odie("Failure while executing; `git commit` exited with %d.", exitCode(err))
	}
}

// latinDecomposition is NFKD's ASCII part for Latin letters (decompose_to_ascii).
var latinDecomposition = map[rune]string{
	'À': "A",
	'Á': "A",
	'Â': "A",
	'Ã': "A",
	'Ä': "A",
	'Å': "A",
	'Ç': "C",
	'È': "E",
	'É': "E",
	'Ê': "E",
	'Ë': "E",
	'Ì': "I",
	'Í': "I",
	'Î': "I",
	'Ï': "I",
	'Ñ': "N",
	'Ò': "O",
	'Ó': "O",
	'Ô': "O",
	'Õ': "O",
	'Ö': "O",
	'Ù': "U",
	'Ú': "U",
	'Û': "U",
	'Ü': "U",
	'Ý': "Y",
	'à': "a",
	'á': "a",
	'â': "a",
	'ã': "a",
	'ä': "a",
	'å': "a",
	'ç': "c",
	'è': "e",
	'é': "e",
	'ê': "e",
	'ë': "e",
	'ì': "i",
	'í': "i",
	'î': "i",
	'ï': "i",
	'ñ': "n",
	'ò': "o",
	'ó': "o",
	'ô': "o",
	'õ': "o",
	'ö': "o",
	'ù': "u",
	'ú': "u",
	'û': "u",
	'ü': "u",
	'ý': "y",
	'ÿ': "y",
	'Ā': "A",
	'ā': "a",
	'Ă': "A",
	'ă': "a",
	'Ą': "A",
	'ą': "a",
	'Ć': "C",
	'ć': "c",
	'Ĉ': "C",
	'ĉ': "c",
	'Ċ': "C",
	'ċ': "c",
	'Č': "C",
	'č': "c",
	'Ď': "D",
	'ď': "d",
	'Ē': "E",
	'ē': "e",
	'Ĕ': "E",
	'ĕ': "e",
	'Ė': "E",
	'ė': "e",
	'Ę': "E",
	'ę': "e",
	'Ě': "E",
	'ě': "e",
	'Ĝ': "G",
	'ĝ': "g",
	'Ğ': "G",
	'ğ': "g",
	'Ġ': "G",
	'ġ': "g",
	'Ģ': "G",
	'ģ': "g",
	'Ĥ': "H",
	'ĥ': "h",
	'Ĩ': "I",
	'ĩ': "i",
	'Ī': "I",
	'ī': "i",
	'Ĭ': "I",
	'ĭ': "i",
	'Į': "I",
	'į': "i",
	'İ': "I",
	'Ĳ': "IJ",
	'ĳ': "ij",
	'Ĵ': "J",
	'ĵ': "j",
	'Ķ': "K",
	'ķ': "k",
	'Ĺ': "L",
	'ĺ': "l",
	'Ļ': "L",
	'ļ': "l",
	'Ľ': "L",
	'ľ': "l",
	'Ŀ': "L",
	'ŀ': "l",
	'Ń': "N",
	'ń': "n",
	'Ņ': "N",
	'ņ': "n",
	'Ň': "N",
	'ň': "n",
	'ŉ': "n",
	'Ō': "O",
	'ō': "o",
	'Ŏ': "O",
	'ŏ': "o",
	'Ő': "O",
	'ő': "o",
	'Ŕ': "R",
	'ŕ': "r",
	'Ŗ': "R",
	'ŗ': "r",
	'Ř': "R",
	'ř': "r",
	'Ś': "S",
	'ś': "s",
	'Ŝ': "S",
	'ŝ': "s",
	'Ş': "S",
	'ş': "s",
	'Š': "S",
	'š': "s",
	'Ţ': "T",
	'ţ': "t",
	'Ť': "T",
	'ť': "t",
	'Ũ': "U",
	'ũ': "u",
	'Ū': "U",
	'ū': "u",
	'Ŭ': "U",
	'ŭ': "u",
	'Ů': "U",
	'ů': "u",
	'Ű': "U",
	'ű': "u",
	'Ų': "U",
	'ų': "u",
	'Ŵ': "W",
	'ŵ': "w",
	'Ŷ': "Y",
	'ŷ': "y",
	'Ÿ': "Y",
	'Ź': "Z",
	'ź': "z",
	'Ż': "Z",
	'ż': "z",
	'Ž': "Z",
	'ž': "z",
	'ſ': "s",
	'Ơ': "O",
	'ơ': "o",
	'Ư': "U",
	'ư': "u",
	'Ǆ': "DZ",
	'ǅ': "Dz",
	'ǆ': "dz",
	'Ǉ': "LJ",
	'ǈ': "Lj",
	'ǉ': "lj",
	'Ǌ': "NJ",
	'ǋ': "Nj",
	'ǌ': "nj",
	'Ǎ': "A",
	'ǎ': "a",
	'Ǐ': "I",
	'ǐ': "i",
	'Ǒ': "O",
	'ǒ': "o",
	'Ǔ': "U",
	'ǔ': "u",
	'Ǖ': "U",
	'ǖ': "u",
	'Ǘ': "U",
	'ǘ': "u",
	'Ǚ': "U",
	'ǚ': "u",
	'Ǜ': "U",
	'ǜ': "u",
	'Ǟ': "A",
	'ǟ': "a",
	'Ǡ': "A",
	'ǡ': "a",
	'Ǧ': "G",
	'ǧ': "g",
	'Ǩ': "K",
	'ǩ': "k",
	'Ǫ': "O",
	'ǫ': "o",
	'Ǭ': "O",
	'ǭ': "o",
	'ǰ': "j",
	'Ǳ': "DZ",
	'ǲ': "Dz",
	'ǳ': "dz",
	'Ǵ': "G",
	'ǵ': "g",
	'Ǹ': "N",
	'ǹ': "n",
	'Ǻ': "A",
	'ǻ': "a",
	'Ȁ': "A",
	'ȁ': "a",
	'Ȃ': "A",
	'ȃ': "a",
	'Ȅ': "E",
	'ȅ': "e",
	'Ȇ': "E",
	'ȇ': "e",
	'Ȉ': "I",
	'ȉ': "i",
	'Ȋ': "I",
	'ȋ': "i",
	'Ȍ': "O",
	'ȍ': "o",
	'Ȏ': "O",
	'ȏ': "o",
	'Ȑ': "R",
	'ȑ': "r",
	'Ȓ': "R",
	'ȓ': "r",
	'Ȕ': "U",
	'ȕ': "u",
	'Ȗ': "U",
	'ȗ': "u",
	'Ș': "S",
	'ș': "s",
	'Ț': "T",
	'ț': "t",
	'Ȟ': "H",
	'ȟ': "h",
	'Ȧ': "A",
	'ȧ': "a",
	'Ȩ': "E",
	'ȩ': "e",
	'Ȫ': "O",
	'ȫ': "o",
	'Ȭ': "O",
	'ȭ': "o",
	'Ȯ': "O",
	'ȯ': "o",
	'Ȱ': "O",
	'ȱ': "o",
	'Ȳ': "Y",
	'ȳ': "y",
	'Ḁ': "A",
	'ḁ': "a",
	'Ḃ': "B",
	'ḃ': "b",
	'Ḅ': "B",
	'ḅ': "b",
	'Ḇ': "B",
	'ḇ': "b",
	'Ḉ': "C",
	'ḉ': "c",
	'Ḋ': "D",
	'ḋ': "d",
	'Ḍ': "D",
	'ḍ': "d",
	'Ḏ': "D",
	'ḏ': "d",
	'Ḑ': "D",
	'ḑ': "d",
	'Ḓ': "D",
	'ḓ': "d",
	'Ḕ': "E",
	'ḕ': "e",
	'Ḗ': "E",
	'ḗ': "e",
	'Ḙ': "E",
	'ḙ': "e",
	'Ḛ': "E",
	'ḛ': "e",
	'Ḝ': "E",
	'ḝ': "e",
	'Ḟ': "F",
	'ḟ': "f",
	'Ḡ': "G",
	'ḡ': "g",
	'Ḣ': "H",
	'ḣ': "h",
	'Ḥ': "H",
	'ḥ': "h",
	'Ḧ': "H",
	'ḧ': "h",
	'Ḩ': "H",
	'ḩ': "h",
	'Ḫ': "H",
	'ḫ': "h",
	'Ḭ': "I",
	'ḭ': "i",
	'Ḯ': "I",
	'ḯ': "i",
	'Ḱ': "K",
	'ḱ': "k",
	'Ḳ': "K",
	'ḳ': "k",
	'Ḵ': "K",
	'ḵ': "k",
	'Ḷ': "L",
	'ḷ': "l",
	'Ḹ': "L",
	'ḹ': "l",
	'Ḻ': "L",
	'ḻ': "l",
	'Ḽ': "L",
	'ḽ': "l",
	'Ḿ': "M",
	'ḿ': "m",
	'Ṁ': "M",
	'ṁ': "m",
	'Ṃ': "M",
	'ṃ': "m",
	'Ṅ': "N",
	'ṅ': "n",
	'Ṇ': "N",
	'ṇ': "n",
	'Ṉ': "N",
	'ṉ': "n",
	'Ṋ': "N",
	'ṋ': "n",
	'Ṍ': "O",
	'ṍ': "o",
	'Ṏ': "O",
	'ṏ': "o",
	'Ṑ': "O",
	'ṑ': "o",
	'Ṓ': "O",
	'ṓ': "o",
	'Ṕ': "P",
	'ṕ': "p",
	'Ṗ': "P",
	'ṗ': "p",
	'Ṙ': "R",
	'ṙ': "r",
	'Ṛ': "R",
	'ṛ': "r",
	'Ṝ': "R",
	'ṝ': "r",
	'Ṟ': "R",
	'ṟ': "r",
	'Ṡ': "S",
	'ṡ': "s",
	'Ṣ': "S",
	'ṣ': "s",
	'Ṥ': "S",
	'ṥ': "s",
	'Ṧ': "S",
	'ṧ': "s",
	'Ṩ': "S",
	'ṩ': "s",
	'Ṫ': "T",
	'ṫ': "t",
	'Ṭ': "T",
	'ṭ': "t",
	'Ṯ': "T",
	'ṯ': "t",
	'Ṱ': "T",
	'ṱ': "t",
	'Ṳ': "U",
	'ṳ': "u",
	'Ṵ': "U",
	'ṵ': "u",
	'Ṷ': "U",
	'ṷ': "u",
	'Ṹ': "U",
	'ṹ': "u",
	'Ṻ': "U",
	'ṻ': "u",
	'Ṽ': "V",
	'ṽ': "v",
	'Ṿ': "V",
	'ṿ': "v",
	'Ẁ': "W",
	'ẁ': "w",
	'Ẃ': "W",
	'ẃ': "w",
	'Ẅ': "W",
	'ẅ': "w",
	'Ẇ': "W",
	'ẇ': "w",
	'Ẉ': "W",
	'ẉ': "w",
	'Ẋ': "X",
	'ẋ': "x",
	'Ẍ': "X",
	'ẍ': "x",
	'Ẏ': "Y",
	'ẏ': "y",
	'Ẑ': "Z",
	'ẑ': "z",
	'Ẓ': "Z",
	'ẓ': "z",
	'Ẕ': "Z",
	'ẕ': "z",
	'ẖ': "h",
	'ẗ': "t",
	'ẘ': "w",
	'ẙ': "y",
	'ẚ': "a",
	'ẛ': "s",
	'Ạ': "A",
	'ạ': "a",
	'Ả': "A",
	'ả': "a",
	'Ấ': "A",
	'ấ': "a",
	'Ầ': "A",
	'ầ': "a",
	'Ẩ': "A",
	'ẩ': "a",
	'Ẫ': "A",
	'ẫ': "a",
	'Ậ': "A",
	'ậ': "a",
	'Ắ': "A",
	'ắ': "a",
	'Ằ': "A",
	'ằ': "a",
	'Ẳ': "A",
	'ẳ': "a",
	'Ẵ': "A",
	'ẵ': "a",
	'Ặ': "A",
	'ặ': "a",
	'Ẹ': "E",
	'ẹ': "e",
	'Ẻ': "E",
	'ẻ': "e",
	'Ẽ': "E",
	'ẽ': "e",
	'Ế': "E",
	'ế': "e",
	'Ề': "E",
	'ề': "e",
	'Ể': "E",
	'ể': "e",
	'Ễ': "E",
	'ễ': "e",
	'Ệ': "E",
	'ệ': "e",
	'Ỉ': "I",
	'ỉ': "i",
	'Ị': "I",
	'ị': "i",
	'Ọ': "O",
	'ọ': "o",
	'Ỏ': "O",
	'ỏ': "o",
	'Ố': "O",
	'ố': "o",
	'Ồ': "O",
	'ồ': "o",
	'Ổ': "O",
	'ổ': "o",
	'Ỗ': "O",
	'ỗ': "o",
	'Ộ': "O",
	'ộ': "o",
	'Ớ': "O",
	'ớ': "o",
	'Ờ': "O",
	'ờ': "o",
	'Ở': "O",
	'ở': "o",
	'Ỡ': "O",
	'ỡ': "o",
	'Ợ': "O",
	'ợ': "o",
	'Ụ': "U",
	'ụ': "u",
	'Ủ': "U",
	'ủ': "u",
	'Ứ': "U",
	'ứ': "u",
	'Ừ': "U",
	'ừ': "u",
	'Ử': "U",
	'ử': "u",
	'Ữ': "U",
	'ữ': "u",
	'Ự': "U",
	'ự': "u",
	'Ỳ': "Y",
	'ỳ': "y",
	'Ỵ': "Y",
	'ỵ': "y",
	'Ỷ': "Y",
	'ỷ': "y",
	'Ỹ': "Y",
	'ỹ': "y",
}
