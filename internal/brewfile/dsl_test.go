package brewfile

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// Cases from Homebrew's test/bundle/dsl_spec.rb, so `go test` covers them
// without Ruby; test/homebrew/run.sh runs the spec itself.

func evalErr(t *testing.T, src string) string {
	t.Helper()
	_, _, _, err := EvalBrewfileRuby([]byte(src), "Brewfile")
	var re *RubyError
	if !errors.As(err, &re) {
		t.Fatalf("%s: want an error, got %v", src, err)
	}
	return re.Message
}

func TestDSLErrorsLikeHomebrew(t *testing.T) {
	for src, want := range map[string]string{
		"abcdef":                     "undefined local variable or method 'abcdef'",
		"brew 1":                     "undefined method 'downcase' for an instance of Integer",
		"cask 1":                     "undefined method 'split' for an instance of Integer",
		"tap 1":                      "undefined method 'downcase' for an instance of Integer",
		"cask_args ''":               "no implicit conversion of String into Hash",
		"brew 'foo', ['bad_option']": "brew options must be a Hash",
		"cask 'foo', ['bad_option']": "no implicit conversion of Symbol into Integer",
		"tap 'foo', ['bad']":         "tap clone target must be a String",
		"flatpak 'foo', ['bad']":     `options(["bad"]) should be a Hash object`,
		`go "x", with: ["y"]`:        "unknown options([:with]) for go",
		`uv "m", with: "a"`:          `options[:with]("a") should be an Array of String objects`,
		`uv "m", with: [1]`:          "should be an Array of String objects",
		`uv "r", source: 123`:        "options[:source](123) should be a String object",
		`uv "r", branch: "main"`:     "unknown options([:branch]) for uv",
		`winget "P", id: 123`:        "options[:id](123) should be a String object",
		`winget "P", source: "x"`:    `options[:source]("x") should be one of ["winget", "msstore"]`,
		`winget "P", elevated: true`: "unknown options([:elevated]) for winget",
		`mas "Xcode"`:                "options[:id]() should be an Integer object",
		`npm "a", {}, {}`:            "wrong number of arguments (given 3, expected 1..2)",
		`npm("a") { }`:               "blocks are not supported for npm",
		`foo "x"`:                    "undefined method 'foo' for an instance of Homebrew::Bundle::Dsl",
	} {
		if got := evalErr(t, src); !strings.Contains(got, want) {
			t.Errorf("%s: error %q, want %q", src, got, want)
		}
	}
}

func TestDSLNormalisesLikeHomebrew(t *testing.T) {
	src := `cask_args appdir: '/Applications'
tap 'telemachus/brew', 'https://telemachus@bitbucket.org/telemachus/brew.git'
tap "thirdparty/tap", trusted: true
brew 'mysql@5.6', restart_service: true, link: true, conflicts_with: ['mysql']
brew 'emacs', args: ['with-cocoa'], link: :overwrite
cask 'firefox', args: { appdir: '~/my-apps/Applications' }
cask_args require_sha: true
cask 'homebrew/cask-versions/adoptopenjdk8'
mas '1Password', id: 443987910
winget 'PowerToys', id: 'XP89DCGQ3K6VLD', source: 'msstore'
flatpak "org.gnome.Calculator"
uv 'mkdocs', { with: ['b', ' a ', '', 'b'] }
`
	es, caskArgs, inc, err := EvalBrewfileRuby([]byte(src), "Brewfile")
	if err != nil || inc {
		t.Fatalf("err=%v incomplete=%v", err, inc)
	}
	h := func(kv ...any) RubyHash {
		r := RubyHash{Keys: []any{}, Vals: []any{}}
		for i := 0; i < len(kv); i += 2 {
			r.Keys = append(r.Keys, RubySymbol(kv[i].(string)))
			r.Vals = append(r.Vals, kv[i+1])
		}
		return r
	}
	want := []RubyEntry{
		{"tap", "telemachus/brew", h("clone_target", "https://telemachus@bitbucket.org/telemachus/brew.git")},
		{"tap", "thirdparty/tap", h("trusted", true, "clone_target", nil)},
		{"brew", "mysql@5.6", h("restart_service", true, "link", true, "conflicts_with", []any{"mysql"})},
		{"brew", "emacs", h("args", []any{"with-cocoa"}, "link", RubySymbol("overwrite"))},
		{"cask", "firefox", h("args", h("appdir", "~/my-apps/Applications"), "full_name", "firefox")},
		{"cask", "adoptopenjdk8", h("full_name", "homebrew/cask-versions/adoptopenjdk8", "args", h("appdir", "/Applications", "require_sha", true))},
		{"mas", "1Password", h("id", int64(443987910))},
		{"winget", "PowerToys", h("id", "XP89DCGQ3K6VLD", "source", "msstore")},
		{"flatpak", "org.gnome.Calculator", h("remote", "flathub")},
		{"uv", "mkdocs", h("with", []any{"a", "b"})},
	}
	if len(es) != len(want) {
		t.Fatalf("got %d entries: %+v", len(es), es)
	}
	for i := range want {
		// Ruby hashes compare without regard to order
		if !rubyEqual(es[i], want[i]) {
			t.Errorf("entry %d:\n got %+v\nwant %+v", i, es[i], want[i])
		}
	}
	if !rubyEqual(caskArgs, h("appdir", "/Applications", "require_sha", true)) {
		t.Errorf("cask_args = %+v", caskArgs)
	}
}

func rubyEqual(a, b any) bool {
	norm := func(v any) any { return normRuby(v) }
	return reflect.DeepEqual(norm(a), norm(b))
}

func normRuby(v any) any {
	switch x := v.(type) {
	case RubyHash:
		m := map[any]any{}
		for i, k := range x.Keys {
			m[k] = normRuby(x.Vals[i])
		}
		return m
	case RubyEntry:
		return []any{x.Type, x.Name, normRuby(x.Options)}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normRuby(e)
		}
		return out
	}
	return v
}

func TestSanitizeNamesLikeHomebrew(t *testing.T) {
	for _, c := range []struct {
		f        func(string) string
		in, want string
	}{
		{SanitizeBrewName, "homebrew/homebrew/foo", "foo"},
		{SanitizeBrewName, "homebrew/homebrew-bar/foo", "homebrew/bar/foo"},
		{SanitizeBrewName, "homebrew/bar/foo", "homebrew/bar/foo"},
		{SanitizeBrewName, "Foo", "foo"},
		{SanitizeBrewName, "user/homebrew-repo/foo,bar", "user/homebrew-repo/foo,bar"},
		{SanitizeBrewName, "user.name/homebrew-repo.name/foo", "user.name/repo.name/foo"},
		{SanitizeBrewName, "user/my-homebrew-repo/foo", "user/my-homebrew-repo/foo"},
		{SanitizeTapName, "homebrew/homebrew-foo", "homebrew/foo"},
		{SanitizeTapName, "user.name/homebrew-repo.name", "user.name/repo.name"},
		{SanitizeCaskName, "homebrew/cask-versions/adoptopenjdk8", "adoptopenjdk8"},
		{SanitizeCaskName, "Firefox", "firefox"},
	} {
		if got := c.f(c.in); got != c.want {
			t.Errorf("sanitize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestKeywordsVersusHashLiteral(t *testing.T) {
	// Ruby 3: a braced hash is a positional argument, keywords are not
	if _, _, _, err := EvalBrewfileRuby([]byte(`npm "a", {}, {}`), "B"); err == nil {
		t.Error("two positional hashes should be an arity error")
	}
	es, _, _, err := EvalBrewfileRuby([]byte("opts = { with: [\"x\"] }\nuv \"a\", opts, source: \"git+https://e.com/a\"\n"), "B")
	if err != nil || len(es) != 1 || len(es[0].Options.Keys) != 2 {
		t.Errorf("positional hash + keywords: %+v %v", es, err)
	}
}

func TestToolKeysFollowSourceOptions(t *testing.T) {
	es, _, err := evalBrewfileData([]byte(`cargo "rg", source: "https://github.com/BurntSushi/ripgrep?branch=master"
cargo "plain"
uv "ruff", source: "git+https://github.com/astral-sh/ruff.git"
uv "mkdocs", with: ["mkdocs-material<10", "pymdown-extensions"]
flatpak "org.a.B"
flatpak "org.c.D", remote: "fedora"
`), "Brewfile", "Brewfile")
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for _, e := range es {
		keys = append(keys, ToolKey(e)+"|"+PackageKey(e)+"|"+strings.Join(ToolOptions(e), ","))
	}
	want := []string{
		"cargo:https://github.com/BurntSushi/ripgrep@branch:master||",
		"cargo:plain||",
		"pipx:git+https://github.com/astral-sh/ruff.git||",
		"pipx:mkdocs||uvx_args=--with mkdocs-material<10 --with pymdown-extensions",
		"|flatpak:org.a.B|",
		"||", // another remote: installed with the flatpak CLI, not mise
	}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("keys:\n got %q\nwant %q", keys, want)
	}
}
