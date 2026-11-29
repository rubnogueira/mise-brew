package version

import (
	"net/url"
	"path"
	"regexp"
	"strings"
)

// Version.parse and Version.detect (Library/Homebrew/version.rb): the
// version in a download URL or file name, tried against Homebrew's parsers in
// order. A UrlParser looks at the whole spec, a StemParser at the file name
// without its archive extension.

const (
	numOptDots = `(?:\d+(?:\.\d+)*)`
	numDots    = `(?:\d+(?:\.\d+)+)`
	minorPatch = `(?:\d+(?:\.\d+){1,2})`
	contentSfx = `(?:[._-](?i:bin|dist|stable|src|sources?|final|full))`
	preSfx     = `(?:[._-]?(?i:alpha|beta|pre|rc)\.?\d{0,2})`
)

type parser struct {
	re   *regexp.Regexp
	stem bool
	fix  func(string) string
}

func up(re string) parser { return parser{re: regexp.MustCompile(re)} }
func sp(re string) parser { return parser{re: regexp.MustCompile(re), stem: true} }

var parsers = []parser{
	// date-based versioning: 2023-09-28.tar.gz, ltopers-v2017-04-14.tar.gz
	sp(`(?:^|[._-]?)v?(\d{4}-\d{2}-\d{2})`),
	// GitHub tarballs: github.com/foo/bar/tarball/v1.2.3
	up(`github\.com/.+/(?:zip|tar)ball/(?:v|\w+-)?((?:\d+[._-])+\d*)$`),
	// GitHub releases: github.com/foo/bar/releases/download/v1.2/foo-1.2.0.tar.gz
	up(`github\.com/.+/releases/download/(?:[rvV]_?)?(` + numDots + `)/`),
	// Erlang: OTP_R15B01
	up(`[_-]([Rr]\d+[AaBb]\d*(?:-\d+)?)`),
	// boost_1_39_0
	{re: regexp.MustCompile(`((?:\d+_)+\d+)$`), stem: true, fix: func(s string) string { return strings.ReplaceAll(s, "_", ".") }},
	// foobar-4.5.1-1, unrtf_0.20.4-1, ruby-1.9.1-p243
	sp(`[_-](` + numDots + `-(?:p|P|rc|RC)?\d+)` + contentSfx + `?$`),
	// 1.6.0-1-src.tar.gz
	sp(`^v?(` + numDots + `(?:-` + numOptDots + `)+)`),
	// URL ending in a version: .../v1.2.3, .../foo-1.2
	up(`[-v](` + numOptDots + `)$`),
	// lame-398-1
	sp(`-(\d+-\d+)`),
	// foobar-4.5.1
	sp(`-(` + numOptDots + `)$`),
	// foobar-4.5.1.post1
	sp(`-(` + numOptDots + `(?:.post\d+)?)$`),
	// foobar-4.5.1b, foobar-4.5.1rc2
	sp(`-(` + numOptDots + `(?:[abc]|rc|RC)\d*)$`),
	// foobar-4.5.0-alpha5, foobar-4.5.0-beta1, foobar-4.5.0-rc1
	sp(`-(` + numOptDots + `-(?:alpha|beta|rc)\d*)$`),
	// jenkins-1.2.3-win32
	sp(`-(` + minorPatch + `)-w(?:in)?(?:32|64)$`),
	// opam: foo.1.2.3+opam
	sp(`\.(` + minorPatch + `)\+opam$`),
	// foobar-4.5.1-x86_64
	sp(`[_-](` + minorPatch + `(?:-\d+)?)[._-](?:i[36]86|x86|x64(?:[_-](?:32|64))?)$`),
	// 4.0.18-beta, 1.0-rc1, 3.2.0rc4
	sp(`[-.vV]?(` + numDots + preSfx + `)`),
	// foobar4.5.1
	sp(`(` + numOptDots + `)$`),
	// foobar-4.5.0-bin, foo-1.2c-src
	sp(`[-vV](` + numDots + `[abc]?)` + contentSfx + `$`),
	// dash version: foo-1.2.3-something
	sp(`-(` + numDots + `)-`),
	// Debian: foo_1.2.3.orig
	sp(`_(` + numOptDots + `[abc]?)\.orig$`),
	// anything with a digit after a dash or underscore
	sp(`-v?(\d[^-]+)`),
	sp(`_v?(\d[^_]+)`),
	// a version-like directory: .../v1.2.3/...
	up(`/(?:[rvV]_?)?(\d+\.\d+(?:\.\d+){0,2})`),
	// foo.v1
	sp(`\.v(\d+[a-z]?)`),
	// last resort: any dotted version
	up(`[-.vV]?(` + numDots + preSfx + `?)`),
}

var (
	bottleExtRe    = regexp.MustCompile(`\.([a-z0-9_]+)\.bottle\.(?:(\d+)\.)?tar\.gz$`)
	archiveExtRe   = regexp.MustCompile(`(\.(?:tar|cpio|pax)\.(?:gz|bz2|lz|xz|zst|Z))$`)
	versionLikeRe  = regexp.MustCompile(`\b\d+\.\d+[^.]*$`)
	sourceforgeRe  = regexp.MustCompile(`(?:sourceforge\.net|sf\.net)/.*/download$`)
	noFileExtRe    = regexp.MustCompile(`\.[^a-zA-Z]+$`)
	whitespaceOnly = regexp.MustCompile(`^\s*$`)
)

// rbBasename is Ruby's File.basename.
func rbBasename(p string) string {
	p = strings.TrimRight(p, "/")
	if p == "" {
		return "/"
	}
	return path.Base(p)
}

// rbExtname is Ruby's File.extname.
func rbExtname(base string) string {
	trimmed := strings.TrimLeft(base, ".")
	i := strings.LastIndex(trimmed, ".")
	if i < 0 {
		return ""
	}
	return trimmed[i:]
}

// Extname is Homebrew's Pathname#extname: bottle and .tar.* double
// extensions count as one, and a trailing version number is not one.
func Extname(p string) string {
	base := rbBasename(p)
	if m := bottleExtRe.FindString(base); m != "" {
		return m
	}
	if m := archiveExtRe.FindStringSubmatch(base); m != nil {
		return m[1]
	}
	if versionLikeRe.MatchString(base) && !strings.HasSuffix(base, ".7z") {
		return ""
	}
	return rbExtname(base)
}

// Stem is Homebrew's Pathname#stem: the file name without Extname.
func Stem(p string) string {
	base := rbBasename(p)
	if ext := Extname(p); ext != "" && strings.HasSuffix(base, ext) && base != ext {
		return strings.TrimSuffix(base, ext)
	}
	return base
}

func rbDirname(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndex(p, "/"); i > 0 {
		return strings.TrimRight(p[:i], "/")
	} else if i == 0 {
		return "/"
	}
	return "."
}

// Parse is Version.parse: the version in spec, or "" (Version::NULL).
func Parse(spec string) string {
	stem := ""
	switch {
	case sourceforgeRe.MatchString(spec):
		stem = Stem(rbDirname(spec))
	case noFileExtRe.MatchString(spec):
		stem = rbBasename(spec)
	default:
		stem = Stem(spec)
	}
	for _, p := range parsers {
		s := spec
		if p.stem {
			s = stem
		}
		m := p.re.FindStringSubmatch(s)
		if m == nil || len(m) < 2 || m[1] == "" || whitespaceOnly.MatchString(m[1]) {
			continue
		}
		if p.fix != nil {
			return p.fix(m[1])
		}
		return m[1]
	}
	return ""
}

// Detect is Version.detect(url, tag:): the version of a download, from its
// tag when there is one.
func Detect(u, tag string) string {
	spec := u
	if tag != "" {
		spec = tag
	}
	// a rough decode, as Homebrew does for URLs
	if dec, err := url.QueryUnescape(spec); err == nil {
		spec = dec
	}
	return Parse(spec)
}
