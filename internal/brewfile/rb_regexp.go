package brewfile

import (
	"regexp"
	"strings"

	"github.com/dlclark/regexp2"
)

// rbRe is what the interpreter needs from a compiled regular expression.
// Go's RE2 engine handles most Ruby patterns; ones it can't (lookaround,
// backreferences, atomic groups) use regexp2, a backtracking engine with
// Ruby-like syntax.
type rbRe interface {
	MatchString(s string) bool
	FindStringIndex(s string) []int
	FindStringSubmatchIndex(s string) []int
	FindStringSubmatch(s string) []string
	FindAllStringSubmatch(s string, n int) [][]string
	Split(s string, n int) []string
	ReplaceAllStringFunc(s string, f func(string) string) string
	SubexpNames() []string
}

var _ rbRe = (*regexp.Regexp)(nil)

type re2 struct{ re *regexp2.Regexp }

// compileRe compiles a Ruby pattern already rewritten for Go (prefix holds
// the flags), falling back to regexp2.
func compileRe(prefix, goSrc, rubySrc, flags string) (rbRe, error) {
	if re, err := regexp.Compile(prefix + ")" + goSrc); err == nil {
		return re, nil
	}
	opts := regexp2.RegexOptions(regexp2.Multiline) // Ruby's ^ and $ are per line
	if strings.Contains(flags, "i") {
		opts |= regexp2.IgnoreCase
	}
	if strings.Contains(flags, "m") {
		opts |= regexp2.Singleline // Ruby's /m: . matches newlines
	}
	if strings.Contains(flags, "x") {
		opts |= regexp2.IgnorePatternWhitespace
	}
	src := rubySrc
	for from, to := range map[string]string{`\h`: `[0-9a-fA-F]`, `\H`: `[^0-9a-fA-F]`} {
		src = strings.ReplaceAll(src, from, to)
	}
	re, err := regexp2.Compile(src, opts)
	if err != nil {
		return nil, err
	}
	return &re2{re}, nil
}

// byteOffsets maps regexp2's rune positions to byte offsets in s.
func byteOffsets(s string) []int {
	offs := make([]int, 0, len(s)+1)
	for i := range s {
		offs = append(offs, i)
	}
	return append(offs, len(s))
}

func (r *re2) MatchString(s string) bool {
	ok, _ := r.re.MatchString(s)
	return ok
}

func (r *re2) indexes(s string, m *regexp2.Match) []int {
	offs := byteOffsets(s)
	groups := m.Groups()
	out := make([]int, 0, 2*len(groups))
	for _, g := range groups {
		if len(g.Captures) == 0 {
			out = append(out, -1, -1)
			continue
		}
		out = append(out, offs[g.Index], offs[g.Index+g.Length])
	}
	return out
}

func (r *re2) FindStringSubmatchIndex(s string) []int {
	m, err := r.re.FindStringMatch(s)
	if err != nil || m == nil {
		return nil
	}
	return r.indexes(s, m)
}

func (r *re2) FindStringIndex(s string) []int {
	if loc := r.FindStringSubmatchIndex(s); loc != nil {
		return loc[:2]
	}
	return nil
}

func subs(s string, loc []int) []string {
	out := make([]string, len(loc)/2)
	for i := range out {
		if loc[2*i] >= 0 {
			out[i] = s[loc[2*i]:loc[2*i+1]]
		}
	}
	return out
}

func (r *re2) FindStringSubmatch(s string) []string {
	if loc := r.FindStringSubmatchIndex(s); loc != nil {
		return subs(s, loc)
	}
	return nil
}

func (r *re2) all(s string, n int) [][]int {
	var out [][]int
	m, err := r.re.FindStringMatch(s)
	for err == nil && m != nil && (n < 0 || len(out) < n) {
		out = append(out, r.indexes(s, m))
		m, err = r.re.FindNextMatch(m)
	}
	return out
}

func (r *re2) FindAllStringSubmatch(s string, n int) [][]string {
	var out [][]string
	for _, loc := range r.all(s, n) {
		out = append(out, subs(s, loc))
	}
	return out
}

func (r *re2) Split(s string, n int) []string {
	if n == 0 {
		return nil
	}
	var out []string
	last := 0
	for _, loc := range r.all(s, -1) {
		if n > 0 && len(out) == n-1 {
			break
		}
		if loc[1] == 0 && loc[0] == 0 {
			continue
		}
		out = append(out, s[last:loc[0]])
		last = loc[1]
	}
	return append(out, s[last:])
}

func (r *re2) ReplaceAllStringFunc(s string, f func(string) string) string {
	var b strings.Builder
	last := 0
	for _, loc := range r.all(s, -1) {
		b.WriteString(s[last:loc[0]])
		b.WriteString(f(s[loc[0]:loc[1]]))
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func (r *re2) SubexpNames() []string {
	names := make([]string, len(r.re.GetGroupNumbers()))
	for i, num := range r.re.GetGroupNumbers() {
		if n := r.re.GroupNameFromNumber(num); n != "" && n != itoa(num) {
			names[i] = n
		}
	}
	return names
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
