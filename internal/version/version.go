package version

import (
	"math/big"
	"regexp"
	"strings"
)

// Homebrew's Version and PkgVersion comparison (Library/Homebrew/version.rb,
// pkg_version.rb), ported token class by token class: a version is scanned
// into tokens; alpha < beta < pre < rc sort before a release and patch/post
// after it; numbers missing on one side are skipped (or compare as zero).
// A PkgVersion adds a `_N` revision compared after the version.
// test/homebrew runs Homebrew's version_spec.rb and pkg_version_spec.rb
// against this.

type kind int

const (
	kNull kind = iota
	kAlpha
	kBeta
	kPre
	kRC
	kPatch
	kPost
	kNumeric
	kString
)

type token struct {
	k     kind
	value string   // the token text (StringToken#value)
	num   *big.Int // NumericToken#value, or CompositeToken#rev
}

var (
	scanRe    = regexp.MustCompile(`(?i)alpha[0-9]*|a[0-9]+|beta[0-9]*|b[0-9]+|pre[0-9]*|rc[0-9]*|p[0-9]*|.post[0-9]+|[0-9]+|[a-z]+`)
	createRes = []struct {
		re *regexp.Regexp
		k  kind
	}{
		{regexp.MustCompile(`(?i)\A(?:alpha[0-9]*|a[0-9]+)\z`), kAlpha},
		{regexp.MustCompile(`(?i)\A(?:beta[0-9]*|b[0-9]+)\z`), kBeta},
		{regexp.MustCompile(`(?i)\A(?:rc[0-9]*)\z`), kRC},
		{regexp.MustCompile(`(?i)\A(?:pre[0-9]*)\z`), kPre},
		{regexp.MustCompile(`(?i)\A(?:p[0-9]*)\z`), kPatch},
		{regexp.MustCompile(`(?i)\A(?:.post[0-9]+)\z`), kPost},
		{regexp.MustCompile(`\A[0-9]+\z`), kNumeric},
		{regexp.MustCompile(`(?i)\A[a-z]+\z`), kString},
	}
	digitsRe = regexp.MustCompile(`[0-9]+`)
	erlangRe = regexp.MustCompile(`(?i)\Ar\d+([ab])(\d*)`)
)

func atoi(s string) *big.Int {
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return new(big.Int)
	}
	return n
}

// createToken is Version::Token.create.
func createToken(s string) token {
	for _, c := range createRes {
		if !c.re.MatchString(s) {
			continue
		}
		t := token{k: c.k, value: s}
		switch c.k {
		case kNumeric:
			t.num = atoi(s)
		case kString:
		default: // CompositeToken#rev
			t.num = atoi(digitsRe.FindString(s))
		}
		return t
	}
	return token{k: kString, value: s}
}

var nullToken = token{k: kNull}

// tokens is Version#tokens(for_comparison: true).
func tokens(v string) []token {
	var out []token
	for _, s := range scanRe.FindAllString(v, -1) {
		out = append(out, createToken(s))
	}
	// Erlang/OTP: R16B-2 is revision 0 of series B, followed by patch 2.
	if m := erlangRe.FindStringSubmatchIndex(v); m != nil && len(out) >= 2 &&
		(m[3] >= len(v) || !isLetter(v[m[3]])) { // (?![a-z]) after the series letter
		et := append([]token{}, out[:2]...)
		et = append(et, token{k: kString, value: strings.ToUpper(v[m[2]:m[3]])}, token{k: kNumeric, num: atoi(v[m[4]:m[5]])})
		if len(out) > 3 {
			et = append(et, out[3:]...)
		}
		out = et
	}
	return out
}

// Tokens is Version#tokens as strings: the parts a version is compared by.
func Tokens(v string) []string {
	return scanRe.FindAllString(v, -1)
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isStringLike(k kind) bool { return k != kNull && k != kNumeric } // StringToken and its subclasses

func preRelease(k kind) bool { return k == kAlpha || k == kBeta || k == kPre || k == kRC }

// cmp is `a <=> b` with a's class deciding, as in Ruby.
func cmp(a, b token) int {
	switch a.k {
	case kNull:
		switch {
		case b.k == kNull:
			return 0
		case b.k == kNumeric:
			if b.num.Sign() == 0 {
				return 0
			}
			return -1
		case preRelease(b.k):
			return 1
		}
		return -1
	case kNumeric:
		switch {
		case b.k == kNumeric:
			return a.num.Cmp(b.num)
		case b.k == kNull:
			if a.num.Sign() == 0 {
				return 0
			}
			return 1
		}
		return 1
	}
	// composite tokens
	if a.k != kString {
		if b.k == a.k {
			return a.num.Cmp(b.num)
		}
		if r, ok := compositeOrder(a.k, b.k); ok {
			return r
		}
	}
	return cmpStringToken(a, b)
}

// compositeOrder is the explicit ordering between composite token classes.
func compositeOrder(a, b kind) (int, bool) {
	lower := map[kind][]kind{ // classes a sorts after
		kAlpha: {},
		kBeta:  {kAlpha},
		kPre:   {kAlpha, kBeta},
		kRC:    {kAlpha, kBeta, kPre},
		kPatch: {kAlpha, kBeta, kRC, kPre},
		kPost:  {kAlpha, kBeta, kRC, kPre},
	}
	higher := map[kind][]kind{ // classes a sorts before
		kAlpha: {kBeta, kRC, kPre, kPatch, kPost},
		kBeta:  {kPre, kRC, kPatch, kPost},
		kPre:   {kRC, kPatch, kPost},
		kRC:    {kPatch, kPost},
	}
	for _, k := range lower[a] {
		if k == b {
			return 1, true
		}
	}
	for _, k := range higher[a] {
		if k == b {
			return -1, true
		}
	}
	return 0, false
}

// cmpStringToken is StringToken#<=>.
func cmpStringToken(a, b token) int {
	switch {
	case isStringLike(b.k):
		// The unsuffixed release separates pre-releases from lettered patches.
		if a.k != b.k {
			if cmp(a, nullToken) < 0 {
				return -1
			}
			if cmp(b, nullToken) < 0 {
				return 1
			}
		}
		return strings.Compare(a.value, b.value)
	case b.k == kNumeric:
		return -1
	}
	return -cmp(b, a) // NullToken
}

func isHead(v string) bool { return v == "HEAD" || strings.HasPrefix(v, "HEAD-") }

// Compare is Version#<=> for two non-empty versions.
func Compare(a, b string) int {
	if a == b {
		return 0
	}
	switch ha, hb := isHead(a), isHead(b); {
	case ha && hb:
		return 0
	case ha:
		return 1
	case hb:
		return -1
	}
	lt, rt := tokens(a), tokens(b)
	n := max(len(lt), len(rt))
	for l, r := 0, 0; l < n || r < n; {
		x, y := nullToken, nullToken
		if l < len(lt) {
			x = lt[l]
		}
		if r < len(rt) {
			y = rt[r]
		}
		switch c := cmp(x, y); {
		case c == 0:
			l++
			r++
		case x.k == kNumeric && y.k != kNumeric:
			if cmp(x, nullToken) > 0 {
				return 1
			}
			l++
		case x.k != kNumeric && y.k == kNumeric:
			if cmp(y, nullToken) > 0 {
				return -1
			}
			r++
		default:
			return c
		}
	}
	return 0
}

// SplitRevision splits a pkg_version: "1.2.3_4" is ("1.2.3", 4).
func SplitRevision(v string) (string, int) {
	if i := strings.LastIndex(v, "_"); i > 0 && i < len(v)-1 {
		digits := v[i+1:]
		if strings.Trim(digits, "0123456789") == "" {
			n := atoi(digits)
			if n.IsInt64() && n.Int64() < 1<<31 {
				return v[:i], int(n.Int64())
			}
		}
	}
	return v, 0
}

// CompareVersions compares Homebrew pkg_versions ("version[_revision]").
func CompareVersions(a, b string) int {
	va, ra := SplitRevision(a)
	vb, rb := SplitRevision(b)
	if c := Compare(va, vb); c != 0 {
		return c
	}
	switch {
	case ra < rb:
		return -1
	case ra > rb:
		return 1
	}
	return 0
}
