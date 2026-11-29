package brewfile

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// The Brewfile DSL methods, following Homebrew's Bundle::Dsl and the
// `entry` method of each Bundle extension (Library/Homebrew/bundle): the same
// arity, the same validation and error messages, and the same normalised
// options. test/homebrew runs Homebrew's own dsl_spec.rb against this.

// rubyEntry is an entry as Bundle::Dsl::Entry holds it (Ruby-typed options).
type rubyEntry struct {
	kind string
	name rbValue
	opts *rbHash
}

var (
	tapNameRe      = regexp.MustCompile(`\A[\w.-]+/[\w.-]+\z`)
	packageRefRe   = regexp.MustCompile(`\A(?:[\w.-]+/[\w.-]+/)?[\w+\-.@]+\z`)
	uvLocalSource  = regexp.MustCompile(`\A(?:git\+)?(?:file://|\.{0,2}/)`)
	cargoGitSource = regexp.MustCompile(`\A(?:ssh|git|https?)://`)
	wingetSources  = []string{"winget", "msstore"}
)

// SanitizeBrewName is Bundle::Dsl.sanitize_brew_name.
func SanitizeBrewName(name string) string {
	name = strings.ToLower(name)
	if !packageRefRe.MatchString(name) {
		return name
	}
	i := strings.LastIndex(name, "/")
	if i < 0 {
		return name
	}
	tap, formula := name[:i], name[i+1:]
	if tap == "homebrew/homebrew" {
		return formula
	}
	return SanitizeTapName(tap) + "/" + formula
}

// SanitizeTapName is Bundle::Dsl.sanitize_tap_name.
func SanitizeTapName(name string) string {
	name = strings.ToLower(name)
	if !tapNameRe.MatchString(name) {
		return name
	}
	return strings.Replace(name, "/homebrew-", "/", 1)
}

// SanitizeCaskName is Bundle::Dsl.sanitize_cask_name: the token without its tap.
func SanitizeCaskName(name string) string {
	parts := strings.SplitN(name, "/", 3)
	if len(parts) == 3 {
		name = parts[2]
	}
	return strings.ToLower(name)
}

func (in *rbInterp) noMethod(line int, method string, recv rbValue) {
	if recv == nil {
		in.raise("NoMethodError", line, "undefined method '%s' for nil", method)
	}
	in.raise("NoMethodError", line, "undefined method '%s' for an instance of %s", method, className(recv))
}

func (in *rbInterp) arity(line int, given, lo, hi int) {
	if given >= lo && given <= hi {
		return
	}
	want := fmt.Sprintf("%d..%d", lo, hi)
	if hi < 0 {
		want = fmt.Sprintf("%d+", lo)
	}
	in.raise("ArgumentError", line, "wrong number of arguments (given %d, expected %s)", given, want)
}

func (in *rbInterp) mustString(line int, v rbValue, method string) string {
	s, ok := v.(string)
	if !ok {
		in.noMethod(line, method, v)
	}
	return s
}

// splitKeywords separates keyword arguments (`name, a: 1`) from positional
// ones; a `{...}` literal or a hash variable is positional, as in Ruby 3.
func splitKeywords(args []rbValue) ([]rbValue, *rbHash) {
	if n := len(args); n > 0 {
		if h, ok := args[n-1].(*rbHash); ok && h.kw {
			return args[:n-1], h
		}
	}
	return args, nil
}

func symKeys(h *rbHash, allowed ...string) []rbValue {
	var unknown []rbValue
	for _, k := range h.keys {
		s, ok := k.(rbSym)
		if !ok || !contains(allowed, string(s)) {
			unknown = append(unknown, k)
		}
	}
	return unknown
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func (in *rbInterp) caskArgsMap() map[string]any {
	out := map[string]any{}
	for i, k := range in.caskArgsRuby.keys {
		out[in.toS(k)] = in.jsonable(in.caskArgsRuby.vals[i], 0)
	}
	return out
}

func hget(h *rbHash, key string) (rbValue, bool) { return h.get(rbSym(key)) }

func (in *rbInterp) caskArgsCall(args []rbValue, line int) {
	in.arity(line, len(args), 1, 1)
	h, ok := args[0].(*rbHash)
	if !ok {
		in.raise("TypeError", line, "no implicit conversion of %s into Hash", className(args[0]))
	}
	for i, k := range h.keys {
		in.caskArgsRuby.set(k, h.vals[i])
	}
}

// dslEntry runs the Bundle::Dsl method `kind` (brew, cask, tap or an
// extension) and records the entry.
func (in *rbInterp) dslEntry(kind string, args []rbValue, blk *rbProc, line int) {
	if len(args) > 0 {
		if u, ok := args[0].(*rbUnknown); ok {
			in.incomplete = true
			in.warnf(line, "skipping %s entry: its name (%s) can't be evaluated without Ruby", kind, u.what)
			return
		}
	}
	for i, a := range args[min(1, len(args)):] {
		if u, ok := a.(*rbUnknown); ok {
			// the options can't be checked; keep the entry with the rest
			in.incomplete = true
			in.warnf(line, "%s %s: ignoring options that can't be evaluated without Ruby (%s)", kind, rbInspect(args[0]), u.what)
			args = append(append([]rbValue{}, args[:i+1]...), args[i+2:]...)
			in.dslEntry(kind, args, blk, line)
			return
		}
	}
	var name rbValue
	var opts *rbHash
	switch kind {
	case "brew":
		// brew(name, options = {})
		in.arity(line, len(args), 1, 2)
		opts = newHash()
		if len(args) == 2 {
			h, ok := args[1].(*rbHash)
			if !ok {
				in.raise("RuntimeError", line, "brew options must be a Hash")
			}
			opts = h
		}
		name = SanitizeBrewName(in.mustString(line, args[0], "downcase"))
	case "cask":
		// cask(name, options = {})
		in.arity(line, len(args), 1, 2)
		opts = newHash()
		if len(args) == 2 {
			switch h := args[1].(type) {
			case *rbHash:
				// Bundle::Dsl#cask writes into the caller's hash, so casks
				// sharing one see the last full_name; BrewfileEntry.Options
				// below is a snapshot taken now and keeps this cask's own
				opts = h
			case *rbArray, string:
				in.raise("TypeError", line, "no implicit conversion of Symbol into Integer")
			default:
				in.noMethod(line, "[]=", h)
			}
		}
		opts.set(rbSym("full_name"), args[0])
		s, ok := args[0].(string)
		if !ok {
			in.noMethod(line, "split", args[0])
		}
		name = SanitizeCaskName(s)
		merged := in.caskArgsRuby.dup()
		if a, ok := hget(opts, "args"); ok {
			h, ok := a.(*rbHash)
			if !ok {
				in.raise("TypeError", line, "no implicit conversion of %s into Hash", className(a))
			}
			for i, k := range h.keys {
				merged.set(k, h.vals[i])
			}
		}
		opts.set(rbSym("args"), merged)
	case "tap":
		// tap(name, clone_target = nil, options = {}, **keyword_options)
		pos, kw := splitKeywords(args)
		in.arity(line, len(pos), 1, 3)
		var target rbValue
		if len(pos) > 1 {
			target = pos[1]
		}
		if truthy(target) {
			if _, ok := target.(string); !ok {
				in.raise("RuntimeError", line, "tap clone target must be a String")
			}
		}
		opts = newHash()
		if len(pos) > 2 {
			h, ok := pos[2].(*rbHash)
			if !ok {
				in.noMethod(line, "merge!", pos[2])
			}
			opts = h.dup()
		}
		if kw != nil {
			for i, k := range kw.keys {
				opts.set(k, kw.vals[i])
			}
		}
		opts.set(rbSym("clone_target"), target)
		name = SanitizeTapName(in.mustString(line, pos[0], "downcase"))
	default:
		// method_missing(method_name, *args, **options, &block) -> extension.entry
		if blk != nil {
			in.raise("ArgumentError", line, "blocks are not supported for %s", kind)
		}
		pos, kw := splitKeywords(args)
		if len(pos) < 1 || len(pos) > 2 {
			in.raise("ArgumentError", line, "wrong number of arguments (given %d, expected 1..2)", len(pos))
		}
		merged := newHash()
		if len(pos) == 2 {
			h, ok := pos[1].(*rbHash)
			if !ok {
				in.raise("ArgumentError", line, "options(%s) should be a Hash object", rbInspect(pos[1]))
			}
			merged = h.dup()
		}
		if kw != nil {
			for i, k := range kw.keys {
				merged.set(k, kw.vals[i])
			}
		}
		name = pos[0]
		opts = in.extensionOptions(kind, name, merged, line)
	}
	in.rubyEntries = append(in.rubyEntries, rubyEntry{kind: kind, name: name, opts: opts})
	e := BrewfileEntry{Kind: kind, Name: in.toS(name), Line: line, Options: map[string]any{}}
	if kind == "cask" {
		// mise-brew keeps the tap: owner/tap/token installs from that tap
		e.Name = in.toS(args[0])
	}
	if kind == "tap" {
		if s, ok := opts.get(rbSym("clone_target")); ok && s != nil {
			e.Args = []string{in.toS(s)}
		}
	}
	for i, k := range opts.keys {
		e.Options[in.toS(k)] = in.jsonable(opts.vals[i], line)
	}
	normalizeEntry(&e)
	in.entries = append(in.entries, e)
}

// extensionOptions is `entry(name, options)` of the extension for kind.
func (in *rbInterp) extensionOptions(kind string, name rbValue, o *rbHash, line int) *rbHash {
	unknown := func(allowed ...string) {
		if u := symKeys(o, allowed...); len(u) > 0 {
			in.raise("RuntimeError", line, "unknown options(%s) for %s", rbInspect(&rbArray{v: u}), kind)
		}
	}
	out := newHash()
	switch kind {
	case "mas":
		id, _ := hget(o, "id")
		if _, ok := id.(int64); !ok {
			in.raise("RuntimeError", line, "options[:id](%s) should be an Integer object", in.toS(id))
		}
		out.set(rbSym("id"), id)
	case "flatpak":
		unknown("remote", "url")
		remote, _ := hget(o, "remote")
		url, _ := hget(o, "url")
		if _, ok := remote.(string); remote != nil && !ok {
			in.raise("RuntimeError", line, "options[:remote](%s) should be a String object", rbInspect(remote))
		}
		if _, ok := url.(string); url != nil && !ok {
			in.raise("RuntimeError", line, "options[:url](%s) should be a String object", rbInspect(url))
		}
		if r, _ := remote.(string); url != nil && (strings.HasPrefix(r, "http://") || strings.HasPrefix(r, "https://")) {
			in.raise("RuntimeError", line, "url: parameter cannot be used when remote: is already a URL")
		}
		if remote == nil {
			remote = "flathub"
		}
		out.set(rbSym("remote"), remote)
		if url != nil {
			out.set(rbSym("url"), url)
		}
	case "uv":
		unknown("with", "source")
		if with, ok := hget(o, "with"); ok && with != nil {
			arr, ok := with.(*rbArray)
			if ok {
				for _, r := range arr.v {
					if _, ok = r.(string); !ok {
						break
					}
				}
			}
			if !ok {
				in.raise("RuntimeError", line, "options[:with](%s) should be an Array of String objects", rbInspect(with))
			}
			seen := map[string]bool{}
			var reqs []string
			for _, r := range arr.v {
				s := strings.TrimSpace(r.(string))
				if s != "" && !seen[s] {
					seen[s] = true
					reqs = append(reqs, s)
				}
			}
			sort.Strings(reqs)
			if len(reqs) > 0 {
				vals := make([]rbValue, len(reqs))
				for i, s := range reqs {
					vals[i] = s
				}
				out.set(rbSym("with"), &rbArray{v: vals})
			}
		}
		if src, ok := hget(o, "source"); ok && src != nil {
			s, ok := src.(string)
			if !ok {
				in.raise("RuntimeError", line, "options[:source](%s) should be a String object", rbInspect(src))
			}
			if s = strings.TrimSpace(s); s != "" {
				if uvLocalSource.MatchString(s) {
					in.raise("RuntimeError", line, "options[:source](%s) is local to this machine so cannot be used in a Brewfile", rbInspect(src))
				}
				out.set(rbSym("source"), s)
			}
		}
	case "cargo":
		unknown("source")
		if src, ok := hget(o, "source"); ok && src != nil {
			s, ok := src.(string)
			if !ok {
				in.raise("RuntimeError", line, "options[:source](%s) should be a String object", rbInspect(src))
			}
			if s = strings.TrimSpace(s); s != "" {
				if i := strings.LastIndex(s, "#"); i >= 0 {
					s = s[:i]
				}
				if s == "" || !cargoGitSource.MatchString(s) {
					in.raise("RuntimeError", line, "options[:source](%s) should be a git URL", rbInspect(src))
				}
				if _, sel, ok := strings.Cut(s, "?"); ok && sel != "" {
					key, _, _ := strings.Cut(sel, "=")
					if !contains([]string{"branch", "tag", "rev"}, key) {
						in.raise("RuntimeError", line, "options[:source](%s) should select a branch, tag or rev", rbInspect(src))
					}
				}
				out.set(rbSym("source"), s)
			}
		}
	case "winget":
		unknown("id", "source")
		id, ok := hget(o, "id")
		if !ok {
			id = name
		}
		if _, ok := id.(string); !ok {
			in.raise("RuntimeError", line, "options[:id](%s) should be a String object", rbInspect(id))
		}
		src, ok := hget(o, "source")
		if !ok {
			src = "winget"
		}
		s, ok := src.(string)
		if !ok {
			in.raise("RuntimeError", line, "options[:source](%s) should be a String object", rbInspect(src))
		}
		if !contains(wingetSources, s) {
			in.raise("RuntimeError", line, "options[:source](%s) should be one of %s", rbInspect(src), rbInspect(&rbArray{v: []rbValue{"winget", "msstore"}}))
		}
		out.set(rbSym("id"), id)
		out.set(rbSym("source"), src)
	default:
		// Extension.entry: go, npm, krew, vscode (and mise-brew's extras)
		if len(o.keys) > 0 {
			in.raise("RuntimeError", line, "unknown options(%s) for %s", rbInspect(&rbArray{v: o.keys}), kind)
		}
	}
	return out
}
