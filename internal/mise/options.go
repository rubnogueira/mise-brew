package mise

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// EntryEdit is one declaration SetEntryOption changed or could not change.
type EntryEdit struct {
	File     string
	Line     int // 0-based
	Text     string
	Editable bool
}

// SetEntryOption sets (or, with value nil, removes) one option of the
// [bootstrap.packages] entry pkg in every config file that declares it, the
// way `mise bootstrap packages` reads entry options:
//
//	"brew:jq" = "latest"                    # no options
//	"brew:jq" = "1.7.1"                     # version only
//	"brew:jq" = { version = "1.7.1", ... }  # inline table
//	[bootstrap.packages."brew:jq"]          # sub-table
//
// A plain string entry is the `version` option. Setting `version` to
// "latest" removes it, and an entry left without options is written back as
// "latest", so pin/unpin round-trips to the original line. Each real file is
// edited once, re-parsed to check the result, and all files are restored if a
// write fails. It returns the declarations it saw; those with Editable false
// were left alone because their form (a multi-line value) can't be edited
// safely line by line.
func SetEntryOption(pkg, key string, value any) (edits []EntryEdit, restore func(), err error) {
	restore = func() {}
	if key == "version" && value == "latest" {
		value = nil
	}
	decls := FindDeclarations(pkg, ConfigFiles())
	type fileEdit struct {
		real  string
		decls []Declaration
	}
	var order []*fileEdit
	byReal := map[string]*fileEdit{}
	for _, d := range decls {
		edits = append(edits, EntryEdit{File: d.File, Line: d.Line, Text: d.Text, Editable: d.Editable})
		if !d.Editable {
			continue
		}
		real, rerr := filepath.EvalSymlinks(d.File)
		if rerr != nil {
			return edits, restore, rerr
		}
		fe := byReal[real]
		if fe == nil {
			fe = &fileEdit{real: real}
			byReal[real] = fe
			order = append(order, fe)
		}
		fe.decls = append(fe.decls, d)
	}
	var backups []configBackup
	var contents [][]byte
	for _, fe := range order {
		fi, serr := os.Stat(fe.real)
		if serr != nil {
			return edits, restore, serr
		}
		data, rerr := os.ReadFile(fe.real)
		if rerr != nil {
			return edits, restore, rerr
		}
		lines := strings.Split(string(data), "\n")
		// edit from the bottom up so earlier line numbers stay valid
		ds := append([]Declaration(nil), fe.decls...)
		sort.Slice(ds, func(i, j int) bool { return ds[i].Line > ds[j].Line })
		for _, d := range ds {
			end := d.lineEnd()
			if d.Line < 0 || end > len(lines) || strings.Join(lines[d.Line:end], "\n") != d.Text {
				return edits, restore, fmt.Errorf("%s changed while editing it (line %d is no longer %q); not editing it", paths.Tildify(d.File), d.Line+1, strings.TrimSpace(d.Text))
			}
			repl, eerr := editDeclaration(lines[d.Line:end], key, value)
			if eerr != nil {
				return edits, restore, fmt.Errorf("%s:%d: %v", paths.Tildify(d.File), d.Line+1, eerr)
			}
			lines = append(lines[:d.Line], append(repl, lines[end:]...)...)
		}
		edited := []byte(strings.Join(lines, "\n"))
		if cerr := checkEntryOption(edited, pkg, key, value); cerr != nil {
			return edits, restore, fmt.Errorf("%s: %v; not editing it", paths.Tildify(fe.real), cerr)
		}
		backups = append(backups, configBackup{fe.real, data, fi.Mode().Perm()})
		contents = append(contents, edited)
	}
	for i, b := range backups {
		if werr := writeConfigAtomic(b.Path, contents[i], b.Mode); werr != nil {
			restoreConfigs(backups[:i], nil)
			return edits, restore, werr
		}
	}
	done := false
	restore = func() {
		if !done {
			done = true
			restoreConfigs(backups, nil)
		}
	}
	return edits, restore, nil
}

// editDeclaration rewrites the lines of one editable declaration.
func editDeclaration(lines []string, key string, value any) ([]string, error) {
	if len(lines) == 0 {
		return lines, nil
	}
	if tableHeaderRe.MatchString(lines[0]) {
		return editSubTable(lines, key, value)
	}
	if len(lines) != 1 {
		return nil, fmt.Errorf("multi-line value")
	}
	lhs, rhs, comment, ok := splitAssignment(lines[0])
	if !ok {
		return nil, fmt.Errorf("not a key = value line")
	}
	var parsed map[string]any
	if _, err := toml.Decode("v = "+rhs, &parsed); err != nil {
		return nil, fmt.Errorf("can't parse %q: %v", rhs, err)
	}
	opts := map[string]any{}
	switch v := parsed["v"].(type) {
	case string:
		if v != "latest" {
			opts["version"] = v
		}
	case map[string]any:
		for k, x := range v {
			opts[k] = x
		}
	default:
		return nil, fmt.Errorf("unexpected value %q", rhs)
	}
	if value == nil {
		delete(opts, key)
	} else {
		opts[key] = value
	}
	if s, ok := opts["version"].(string); ok && s == "latest" {
		delete(opts, "version")
	}
	var out string
	switch {
	case len(opts) == 0:
		out = `"latest"`
	case len(opts) == 1 && opts["version"] != nil:
		out = renderTOML(opts["version"])
	default:
		out = renderTOML(opts)
	}
	line := lhs + "= " + out
	if comment != "" {
		line += " " + comment
	}
	return []string{line}, nil
}

// editSubTable sets key in a [bootstrap.packages."<pkg>"] table.
func editSubTable(lines []string, key string, value any) ([]string, error) {
	out := []string{lines[0]}
	found := false
	for _, l := range lines[1:] {
		k, _, ok := keyOfLine(l)
		if ok && k == key {
			found = true
			if value != nil {
				indent := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
				out = append(out, indent+key+" = "+renderTOML(value))
			}
			continue
		}
		out = append(out, l)
	}
	if !found && value != nil {
		out = append(out[:1], append([]string{key + " = " + renderTOML(value)}, out[1:]...)...)
	}
	return out, nil
}

// splitAssignment splits `lhs = rhs # comment`, keeping lhs's spacing.
func splitAssignment(line string) (lhs, rhs, comment string, ok bool) {
	var q rune
	eq := -1
	for i, r := range line {
		if q != 0 {
			if r == q {
				q = 0
			}
			continue
		}
		if r == '"' || r == '\'' {
			q = r
		} else if r == '=' {
			eq = i
			break
		}
	}
	if eq < 0 {
		return "", "", "", false
	}
	lhs = line[:eq]
	if !strings.HasSuffix(lhs, " ") {
		lhs += " "
	}
	rest := line[eq+1:]
	val := stripComment(rest)
	comment = strings.TrimSpace(rest[len(val):])
	return lhs, strings.TrimSpace(val), comment, true
}

// checkEntryOption re-parses the edited file and checks the option took.
func checkEntryOption(edited []byte, pkg, key string, value any) error {
	var m map[string]any
	if _, err := toml.Decode(string(edited), &m); err != nil {
		return fmt.Errorf("the edit would leave invalid TOML (%v)", err)
	}
	b, _ := m["bootstrap"].(map[string]any)
	pkgs, _ := b["packages"].(map[string]any)
	entry, ok := pkgs[pkg]
	if !ok {
		return fmt.Errorf("%s would no longer be declared", pkg)
	}
	var got any
	switch e := entry.(type) {
	case string:
		if key == "version" && e != "latest" {
			got = e
		}
	case map[string]any:
		got = e[key]
		if key == "version" && got == "latest" {
			got = nil
		}
	}
	if !sameTOML(got, value) {
		return fmt.Errorf("%s.%s would be %v, not %v", pkg, key, got, value)
	}
	return nil
}

func sameTOML(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return renderTOML(a) == renderTOML(b)
}

// renderTOML renders a value as an inline TOML value.
func renderTOML(v any) string {
	switch x := v.(type) {
	case string:
		return quoteTOML(x)
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return strconv.FormatFloat(x, 'g', -1, 64)
		}
		s := strconv.FormatFloat(x, 'f', -1, 64)
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return s
	case []string:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = quoteTOML(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			// version first, as mise's docs write it
			if (keys[i] == "version") != (keys[j] == "version") {
				return keys[i] == "version"
			}
			return keys[i] < keys[j]
		})
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = renderKey(k) + " = " + renderTOML(x[k])
		}
		if len(parts) == 0 {
			return "{}"
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice {
		parts := make([]string, rv.Len())
		for i := range parts {
			parts[i] = renderTOML(rv.Index(i).Interface())
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	return quoteTOML(fmt.Sprint(v))
}

func renderKey(k string) string {
	for _, r := range k {
		if !(r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return quoteTOML(k)
		}
	}
	if k == "" {
		return `""`
	}
	return k
}

func quoteTOML(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// ReportEntryEdits prints what SetEntryOption did, like Undeclare.
func ReportEntryEdits(pkg string, edits []EntryEdit, did string) {
	for _, e := range edits {
		if e.Editable {
			fmt.Printf("%s %s in %s\n", did, pkg, paths.Tildify(e.File))
		} else {
			ui.Opoo("%s is declared in %s:%d in a form mise-brew can't edit; change it by hand:\n  %s", pkg, paths.Tildify(e.File), e.Line+1, strings.TrimSpace(e.Text))
		}
	}
}

// DeclaredVersion is the version option of the [bootstrap.packages] entry pkg
// ("" when it is "latest" or the package isn't declared), from the first of
// files (the most specific config) that declares it.
func DeclaredVersion(pkg string, files []string) string {
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var m map[string]any
		if _, err := toml.Decode(string(data), &m); err != nil {
			continue
		}
		b, _ := m["bootstrap"].(map[string]any)
		pkgs, _ := b["packages"].(map[string]any)
		entry, ok := pkgs[pkg]
		if !ok {
			continue
		}
		var v string
		switch e := entry.(type) {
		case string:
			v = e
		case map[string]any:
			v, _ = e["version"].(string)
		}
		if v == "latest" {
			v = ""
		}
		return v
	}
	return ""
}
