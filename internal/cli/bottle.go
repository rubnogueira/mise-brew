package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew bottle` (dev-cmd/bottle.rb with keg_relocate.rb): a keg installed
// with --build-bottle is relocated to placeholders, checked for paths that
// would pin it to this prefix, packed into a bottle tarball and put back.
// Text is relocated in mise-brew; ELF run paths and interpreters in place
// (or with patchelf when they grow), Mach-O install names with
// install_name_tool.

const (
	prefixPlaceholder     = "@@HOMEBREW_PREFIX@@"
	cellarPlaceholder     = "@@HOMEBREW_CELLAR@@"
	repositoryPlaceholder = "@@HOMEBREW_REPOSITORY@@"
	libraryPlaceholder    = "@@HOMEBREW_LIBRARY@@"
	perlPlaceholder       = "@@HOMEBREW_PERL@@"
	javaPlaceholder       = "@@HOMEBREW_JAVA@@"
	maxStringMatches      = 100
)

var (
	metafileExtensions = map[string]bool{".adoc": true, ".asc": true, ".asciidoc": true, ".creole": true, ".html": true,
		".markdown": true, ".md": true, ".mdown": true, ".mediawiki": true, ".mkdn": true, ".org": true, ".pod": true,
		".rdoc": true, ".rst": true, ".rtf": true, ".textile": true, ".txt": true, ".wiki": true}
	defaultCellars = []string{"/usr/local/Cellar", "/opt/homebrew/Cellar", "/home/linuxbrew/.linuxbrew/Cellar"}
)

// relocPair is one of Keg::Relocation's replacements: a path (matched where
// RELOCATABLE_PATH_REGEX_PREFIX allows: at a word boundary or after -F, -I,
// -L or -isystem) or a pattern.
type relocPair struct {
	old string
	re  *regexp.Regexp
	new string
}

func isAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func pathStartAllowed(s []byte, i int) bool {
	if i == 0 || !isAlnum(s[i-1]) {
		return true
	}
	for _, p := range []string{"-F", "-I", "-L", "-isystem"} {
		if i >= len(p) && string(s[i-len(p):i]) == p {
			return true
		}
	}
	return false
}

// replacePath replaces old by new where a path may start (all of them, or
// the first with once).
func replacePath(s []byte, old, new string, once bool) ([]byte, bool) {
	var out []byte
	changed := false
	pos := 0
	for {
		i := bytes.Index(s[pos:], []byte(old))
		if i < 0 {
			break
		}
		i += pos
		if !pathStartAllowed(s, i) {
			out = append(out, s[pos:i+1]...)
			pos = i + 1
			continue
		}
		out = append(append(out, s[pos:i]...), new...)
		pos = i + len(old)
		changed = true
		if once {
			break
		}
	}
	if !changed {
		return s, false
	}
	return append(out, s[pos:]...), true
}

func containsPath(s []byte, old string) bool {
	_, ok := replacePath(s, old, "", true)
	return ok
}

func applyRelocation(pairs []relocPair, s []byte) ([]byte, bool) {
	any := false
	for _, p := range pairs {
		if p.re != nil {
			if p.re.Match(s) {
				s = p.re.ReplaceAll(s, []byte(p.new))
				any = true
			}
			continue
		}
		var ch bool
		if s, ch = replacePath(s, p.old, p.new, false); ch {
			any = true
		}
	}
	return s, any
}

// hbLibraryDir is HOMEBREW_LIBRARY as formula code sees it: where
// mise-brew keeps Homebrew's shims (homebrewLibrary).
func hbLibraryDir() string { return homebrewLibrary() }

func newUsrLocalPairs(name string) [][2]string {
	return [][2]string{
		{"/usr/local/opt", prefixPlaceholder + "/opt"},
		{"/usr/local/Caskroom", prefixPlaceholder + "/Caskroom"},
		{"/usr/local/etc/" + name, prefixPlaceholder + "/etc/" + name},
		{"/usr/local/var/homebrew", prefixPlaceholder + "/var/homebrew"},
		{"/usr/local/var/www", prefixPlaceholder + "/var/www"},
		{"/usr/local/var/" + name, prefixPlaceholder + "/var/" + name},
		{"/usr/local/var/log/" + name, prefixPlaceholder + "/var/log/" + name},
		{"/usr/local/var/lib/" + name, prefixPlaceholder + "/var/lib/" + name},
		{"/usr/local/var/run/" + name, prefixPlaceholder + "/var/run/" + name},
		{"/usr/local/var/db/" + name, prefixPlaceholder + "/var/db/" + name},
		{"/usr/local/share/" + name, prefixPlaceholder + "/share/" + name},
	}
}

// placeholderRelocation is prepare_relocation_to_placeholders, in the order
// Relocation#replace_text! applies it (the last added first).
func placeholderRelocation(name string, usrLocal bool) []relocPair {
	prefix, repo := paths.BrewPrefix(), paths.BrewRepository()
	var added []relocPair
	if usrLocal {
		for _, p := range newUsrLocalPairs(name) {
			added = append(added, relocPair{old: p[0], new: p[1]})
		}
	} else {
		added = append(added, relocPair{old: prefix, new: prefixPlaceholder})
	}
	added = append(added, relocPair{old: paths.Cellar(), new: cellarPlaceholder})
	if prefix != repo {
		added = append(added, relocPair{old: repo, new: repositoryPlaceholder})
	}
	added = append(added, relocPair{old: hbLibraryDir(), new: libraryPlaceholder})
	q := regexp.QuoteMeta(prefix)
	added = append(added,
		relocPair{re: regexp.MustCompile(`\A#![ \t]*(?:/usr/bin/perl\d\.\d+|` + q + `/opt/perl/bin/perl)( |\n|$)`), new: "#!" + perlPlaceholder + "$1"},
		relocPair{re: regexp.MustCompile(q + `/opt/openjdk(?:@\d+(?:\.\d+)*)?/libexec(?:/openjdk\.jdk/Contents/Home)?`), new: javaPlaceholder})
	out := make([]relocPair, len(added))
	for i, p := range added {
		out[len(added)-1-i] = p
	}
	return out
}

// kegBackup keeps the bytes of every file bottling changes, to put them back.
type kegBackup map[string][]byte

func (b kegBackup) save(file string) {
	if _, ok := b[file]; ok {
		return
	}
	if data, err := os.ReadFile(file); err == nil {
		b[file] = data
	}
}

func (b kegBackup) restore() {
	for file, data := range b {
		_ = writeKeepingMode(file, data)
	}
}

// writeKeepingMode is Pathname#atomic_write (or, failing that, a write with
// the file made writable).
func writeKeepingMode(file string, data []byte) error {
	fi, err := os.Stat(file)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".")
	if err == nil {
		_, err = tmp.Write(data)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chmod(tmp.Name(), fi.Mode().Perm())
		}
		if err == nil {
			if err = os.Rename(tmp.Name(), file); err == nil {
				return nil
			}
		}
		os.Remove(tmp.Name())
	}
	_ = os.Chmod(file, fi.Mode().Perm()|0o200)
	defer os.Chmod(file, fi.Mode().Perm())
	return os.WriteFile(file, data, fi.Mode().Perm())
}

func fileInode(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}

func fileDevInode(fi os.FileInfo) [2]uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return [2]uint64{uint64(st.Dev), uint64(st.Ino)}
	}
	return [2]uint64{}
}

// kegRegularFiles lists the keg's regular files (no symlinks), sorted.
func kegRegularFiles(keg string) []string {
	var out []string
	_ = filepath.Walk(keg, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func textExecutable(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 1024)
	n, _ := f.Read(b)
	return regexp.MustCompile(`\A#!\s*\S+`).Match(b[:n])
}

// kegTextFiles is Keg#text_files: scripts, and what file(1) calls text.
func kegTextFiles(keg, name string) []string {
	_, e1 := exec.LookPath("file")
	_, e2 := exec.LookPath("xargs")
	if e1 != nil || e2 != nil {
		return nil
	}
	var text, candidates []string
	set := map[string]bool{}
	for _, p := range kegRegularFiles(keg) {
		if filepath.Base(p) != "orig-prefix.txt" {
			if p == filepath.Join(keg, ".brew", name+".rb") || metafileExtensions[filepath.Ext(p)] {
				continue
			}
			if textExecutable(p) {
				text = append(text, p)
				continue
			}
		}
		candidates = append(candidates, p)
		set[p] = true
	}
	if len(candidates) == 0 {
		return text
	}
	cmd := exec.Command("xargs", "-0", "file", "--no-dereference", "--print0")
	cmd.Stdin = strings.NewReader(strings.Join(candidates, "\x00"))
	out, _ := cmd.Output()
	for _, line := range strings.Split(string(out), "\n") {
		p, info, ok := strings.Cut(line, "\x00")
		if ok && strings.Contains(info, "text") && set[p] {
			text = append(text, p)
		}
	}
	return text
}

func libtoolFiles(keg string) []string {
	var out []string
	for _, p := range kegRegularFiles(keg) {
		if e := filepath.Ext(p); e == ".la" || e == ".lai" {
			out = append(out, p)
		}
	}
	return out
}

// replaceTextInFiles is Keg#replace_text_in_files; it returns the files it
// changed, relative to the keg.
func replaceTextInFiles(keg string, pairs []relocPair, files []string, backup kegBackup) []string {
	groups := map[uint64][]string{}
	var order []uint64
	seen := map[string]bool{}
	for _, f := range files {
		if seen[f] {
			continue
		}
		seen[f] = true
		fi, err := os.Lstat(f)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		ino := fileInode(fi)
		if _, ok := groups[ino]; !ok {
			order = append(order, ino)
		}
		groups[ino] = append(groups[ino], f)
	}
	var changed []string
	for _, ino := range order {
		links := groups[ino]
		first := links[0]
		data, err := os.ReadFile(first)
		if err != nil {
			continue
		}
		out, ok := applyRelocation(pairs, data)
		if !ok {
			continue
		}
		for _, l := range links {
			rel, _ := filepath.Rel(keg, l)
			changed = append(changed, rel)
			backup.save(l)
		}
		if err := writeKeepingMode(first, out); err == nil {
			for _, l := range links[1:] {
				_ = os.Remove(l)
				_ = os.Link(first, l)
			}
		}
	}
	return changed
}

var gccVersionedRe = regexp.MustCompile(`^gcc(@\d+(\.\d+)*)?$`)

// relocateLinkageToPlaceholders is relocate_dynamic_linkage(…,
// with_placeholders: true); it returns the files changed, relative to the
// keg, and whether any needed it (require_relocation!).
func relocateLinkageToPlaceholders(keg, name string, backup kegBackup) ([]string, error) {
	if runtime.GOOS == "darwin" {
		return relocateMachOToPlaceholders(keg, backup)
	}
	if regexp.MustCompile(`^glibc(@\d+(\.\d+)*)?$`).MatchString(name) {
		return nil, nil // patching glibc's dynamic linker breaks it
	}
	prefix := paths.BrewPrefix()
	var changed []string
	seen := map[[2]uint64]bool{}
	for _, file := range kegRegularFiles(keg) {
		if !isELF(file) {
			continue
		}
		fi, err := os.Lstat(file)
		if err != nil {
			continue
		}
		if k := fileDevInode(fi); seen[k] {
			continue
		} else {
			seen[k] = true
		}
		ef, err := elf.Open(file)
		if err != nil {
			continue
		}
		typ := ef.Type
		skip := false
		for _, s := range ef.Sections {
			if s.Name == "protodesc_cold" || s.Name == ".bun" {
				skip = true
			}
		}
		ef.Close()
		if skip || (typ != elf.ET_DYN && typ != elf.ET_EXEC) {
			continue
		}
		l, err := readELFLinkage(file)
		if err != nil || !l.dynamic {
			continue
		}
		newRpath := ""
		if l.rpathOff >= 0 {
			var parts []string
			for _, p := range strings.Split(l.rpath, ":") {
				q, _ := replacePath([]byte(p), prefix, prefixPlaceholder, true)
				if s := string(q); strings.HasPrefix(s, prefixPlaceholder) || strings.HasPrefix(s, "$ORIGIN") {
					parts = append(parts, s)
				}
			}
			libPath := prefixPlaceholder + "/lib"
			if !contains(parts, libPath) {
				parts = append(parts, libPath)
			}
			if !gccVersionedRe.MatchString(name) {
				for i, p := range parts {
					parts[i] = regexp.MustCompile(`lib/gcc/\d+$`).ReplaceAllString(p, "lib/gcc/current")
				}
			}
			if r := strings.Join(parts, ":"); r != l.rpath {
				newRpath = r
			}
		}
		newInterp := ""
		if l.interp != "" {
			q, _ := replacePath([]byte(l.interp), prefix, prefixPlaceholder, true)
			if s := string(q); s != l.interp {
				newInterp = s
			}
		}
		if newRpath == "" && newInterp == "" {
			continue
		}
		backup.save(file)
		mode := fi.Mode().Perm()
		_ = os.Chmod(file, mode|0o200)
		err = patchELF(file, l, newInterp, newRpath)
		_ = os.Chmod(file, mode)
		if err != nil {
			return changed, err
		}
		rel, _ := filepath.Rel(keg, file)
		changed = append(changed, rel)
	}
	return changed, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// relocateMachOToPlaceholders: dylib IDs, install names and rpaths in the
// Cellar or prefix move to placeholders (relocated_name_for), then each
// changed file is re-signed.
func relocateMachOToPlaceholders(keg string, backup kegBackup) ([]string, error) {
	prefix, cellar := paths.BrewPrefix(), paths.Cellar()
	relocated := func(old string) string {
		switch {
		case strings.HasPrefix(old, cellar):
			return cellarPlaceholder + strings.TrimPrefix(old, cellar)
		case strings.HasPrefix(old, prefix):
			return prefixPlaceholder + strings.TrimPrefix(old, prefix)
		}
		return ""
	}
	var changed []string
	for _, file := range kegRegularFiles(keg) {
		if !isBinaryObject(file) {
			continue
		}
		var args []string
		if id := machoID(file); id != "" {
			if n := relocated(id); n != "" {
				args = append(args, "-id", n)
			}
		}
		for _, lib := range machoLinks(file) {
			if n := relocated(lib); n != "" {
				args = append(args, "-change", lib, n)
			}
		}
		for _, rp := range machoRpaths(file) {
			if n := relocated(rp); n != "" {
				args = append(args, "-rpath", rp, n)
			}
		}
		if len(args) == 0 {
			continue
		}
		backup.save(file)
		fi, _ := os.Stat(file)
		_ = os.Chmod(file, fi.Mode().Perm()|0o200)
		out, err := exec.Command("install_name_tool", append(args, file)...).CombinedOutput()
		if err == nil {
			_ = exec.Command("codesign", "--sign", "-", "--force", "--preserve-metadata=entitlements,requirements,flags,runtime", file).Run()
		}
		_ = os.Chmod(file, fi.Mode().Perm())
		if err != nil {
			return changed, fmt.Errorf("install_name_tool %s: %s", file, strings.TrimSpace(string(out)))
		}
		rel, _ := filepath.Rel(keg, file)
		changed = append(changed, rel)
	}
	return changed, nil
}

// --- the relocatability check (keg_contain?) --------------------------------

type stringAt struct {
	offset int64
	s      string
}

var printableRun = regexp.MustCompile(`[\t\x20-\x7e]{4,}`)

// printableRuns is `strings -t x` (with -e S on Linux, which keeps 8-bit bytes).
func printableRuns(data []byte, base int64) []stringAt {
	re := printableRun
	if runtime.GOOS == "linux" {
		re = regexp.MustCompile(`[\t\x20-\x7e\x80-\xff]{4,}`)
	}
	var out []stringAt
	for _, loc := range re.FindAllIndex(data, -1) {
		out = append(out, stringAt{base + int64(loc[0]), string(data[loc[0]:loc[1]])})
	}
	return out
}

// elfRelocationStrings is Keg.elf_relocation_strings: the interpreter, the
// dynamic strings the loader references and the printable runs of the other
// sections, nil for files that aren't usable ELF.
func elfRelocationStrings(file, str string) []stringAt {
	f, err := elf.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	if len(f.Sections) == 0 {
		return nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var out []stringAt
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP && p.Off+p.Filesz <= uint64(len(raw)) {
			out = append(out, stringAt{int64(p.Off), strings.TrimRight(string(raw[p.Off:p.Off+p.Filesz]), "\x00")})
		}
	}
	var tabStart, tabEnd int64 = -1, -1
	if ds := f.Section(".dynamic"); ds != nil {
		if data, err := ds.Data(); err == nil {
			entSize := 16
			if f.Class == elf.ELFCLASS32 {
				entSize = 8
			}
			var strtab, strsz uint64
			var offs []uint64
			for i := 0; i+entSize <= len(data); i += entSize {
				var tag, val uint64
				if f.Class == elf.ELFCLASS64 {
					tag, val = f.ByteOrder.Uint64(data[i:]), f.ByteOrder.Uint64(data[i+8:])
				} else {
					tag, val = uint64(f.ByteOrder.Uint32(data[i:])), uint64(f.ByteOrder.Uint32(data[i+4:]))
				}
				switch elf.DynTag(tag) {
				case elf.DT_STRTAB:
					strtab = val
				case elf.DT_STRSZ:
					strsz = val
				case elf.DT_NEEDED, elf.DT_SONAME, elf.DT_RPATH, elf.DT_RUNPATH, elf.DynTag(0x7ffffffd), elf.DynTag(0x7ffffffe), elf.DynTag(0x7fffffff),
					elf.DynTag(0x6ffffefc), elf.DynTag(0x6ffffefb), elf.DynTag(0x6ffffefa):
					offs = append(offs, val)
				}
			}
			if syms, err := f.DynamicSymbols(); err == nil {
				// .dynsym names: debug/elf resolves them, so find them by value
				_ = syms
			}
			for _, p := range f.Progs {
				if p.Type == elf.PT_LOAD && strtab >= p.Vaddr && strtab < p.Vaddr+p.Filesz {
					tabStart = int64(p.Off + (strtab - p.Vaddr))
					if strsz > 0 {
						tabEnd = tabStart + int64(strsz)
					}
				}
			}
			if tabStart >= 0 {
				for _, o := range offs {
					at := tabStart + int64(o)
					if at < int64(len(raw)) {
						end := bytes.IndexByte(raw[at:], 0)
						if end >= 0 {
							out = append(out, stringAt{at, string(raw[at : at+int64(end)])})
						}
					}
				}
			}
		}
	}
	for _, s := range f.Sections {
		if s.Type == elf.SHT_NOBITS || s.Size == 0 || s.Name == ".dynstr" || s.Name == ".interp" {
			continue
		}
		if tabStart >= 0 && tabEnd > tabStart && int64(s.Offset) >= tabStart && int64(s.Offset) < tabEnd {
			continue
		}
		data, err := s.Data()
		if err != nil || !bytes.Contains(data, []byte(str)) {
			continue
		}
		for _, r := range printableRun.FindAllIndex(data, -1) {
			out = append(out, stringAt{int64(s.Offset) + int64(r[0]), string(data[r[0]:r[1]])})
		}
	}
	return out
}

// kegFor is Keg.for: the rack name of the keg path is in, "" when it isn't
// in one.
func kegFor(p string) string {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	cellar, err := filepath.EvalSymlinks(paths.Cellar())
	if err != nil {
		return ""
	}
	for d := real; d != "/" && d != "."; d = filepath.Dir(d) {
		if filepath.Dir(filepath.Dir(d)) == cellar {
			return filepath.Base(filepath.Dir(d))
		}
	}
	return ""
}

var highBytesBeforeSlash = regexp.MustCompile(`\A[\x80-\xff]+/`)

func textMatchesInFile(file, str string, ignores []*regexp.Regexp, linked []string, deps []string) []stringAt {
	var candidates []stringAt
	if isELF(file) {
		candidates = elfRelocationStrings(file, str)
	}
	if candidates == nil {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil
		}
		candidates = printableRuns(data, 0)
	}
	var out []stringAt
	seen := map[int64]bool{}
	for _, c := range candidates {
		ignored := false
		for _, i := range ignores {
			if i.MatchString(c.s) {
				ignored = true
			}
		}
		if ignored || !containsPath([]byte(c.s), str) {
			continue
		}
		for _, sub := range strings.Split(c.s, ":") {
			if loc := highBytesBeforeSlash.FindStringIndex(sub); loc != nil {
				sub = sub[loc[1]-1:]
			}
			if !containsPath([]byte(sub), str) || contains(linked, sub) {
				continue
			}
			if _, err := os.Stat(sub); err != nil {
				continue
			}
			if len(deps) > 0 {
				if k := kegFor(sub); k != "" && !contains(deps, k) {
					continue
				}
			}
			if !seen[c.offset] {
				seen[c.offset] = true
				out = append(out, c)
			}
		}
	}
	return out
}

func binaryFile(file string) bool {
	data, err := os.ReadFile(file)
	return err == nil && bytes.IndexByte(data, 0) >= 0
}

type bottleCheck struct {
	verbose     bool
	binFiles    []string
	diagnostics []map[string]any
}

// kegContain is dev-cmd/bottle.rb's keg_contain?.
func (bc *bottleCheck) kegContain(str, keg string, ignores []*regexp.Regexp, deps []string) bool {
	headerShown := false
	shown := map[string]bool{}
	printFile := func(file string) {
		if !headerShown {
			ui.Opoo("String '%s' still exists in these files:", str)
			headerShown = true
		}
		if !shown[file] {
			fmt.Println(ui.Paint(ui.ColorOut, "31", file))
			shown[file] = true
		}
	}
	result := false
	inodes := map[uint64]bool{}
	for _, file := range kegRegularFiles(keg) {
		data, err := os.ReadFile(file)
		if err != nil || !bytes.Contains(data, []byte(str)) {
			continue
		}
		fi, _ := os.Lstat(file)
		if ino := fileInode(fi); inodes[ino] {
			continue
		} else {
			inodes[ino] = true
		}
		if metafileExtensions[filepath.Ext(file)] {
			continue
		}
		var linked []string
		if runtime.GOOS == "darwin" && isBinaryObject(file) {
			for _, l := range machoLinks(file) {
				if strings.Contains(l, str) {
					linked = append(linked, l)
				}
			}
		}
		if len(linked) > 0 {
			result = true
		}
		if bc.verbose && len(linked) > 0 {
			printFile(file)
			for _, l := range linked {
				fmt.Printf(" %s-->%s links to %s\n", ui.Paint(ui.ColorOut, "1", ""), "", l)
			}
		}
		matches := textMatchesInFile(file, str, ignores, linked, deps)
		if len(matches) > 0 {
			result = true
			if binaryFile(file) {
				rel, _ := filepath.Rel(keg, file)
				if !contains(bc.binFiles, rel) {
					bc.binFiles = append(bc.binFiles, rel)
				}
				for _, m := range matches {
					if len(bc.diagnostics) >= maxStringMatches {
						break
					}
					d := map[string]any{"path": rel, "string": strings.ToValidUTF8(m.s, "�"), "offset": m.offset}
					dup := false
					for _, e := range bc.diagnostics {
						if e["path"] == d["path"] && e["string"] == d["string"] && e["offset"] == d["offset"] {
							dup = true
						}
					}
					if !dup {
						bc.diagnostics = append(bc.diagnostics, d)
					}
				}
			}
		}
		if !bc.verbose || len(matches) == 0 {
			continue
		}
		printFile(file)
		for i, m := range matches {
			if i >= maxStringMatches {
				fmt.Printf("Only the first %d matches were output.\n", maxStringMatches)
				break
			}
			fmt.Printf(" --> match '%s' at offset 0x%x\n", m.s, m.offset)
		}
	}
	return absoluteSymlinkStartingWith(str, keg, bc.verbose) || result
}

func absoluteSymlinkStartingWith(str, keg string, verbose bool) bool {
	var found []string
	_ = filepath.Walk(keg, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			if l, err := os.Readlink(p); err == nil && filepath.IsAbs(l) && strings.HasPrefix(l, str) {
				found = append(found, p)
			}
		}
		return nil
	})
	if verbose && len(found) > 0 {
		ui.Opoo("Absolute symlink starting with %s:", str)
		for _, p := range found {
			l, _ := os.Readlink(p)
			fmt.Printf("  %s -> %s\n", p, l)
		}
	}
	return len(found) > 0
}

// --- keg clean-up before packing -------------------------------------------

func deletePycFiles(keg string) {
	var dirs []string
	_ = filepath.Walk(keg, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if e := filepath.Ext(p); (e == ".pyc" || e == ".pyo") && !fi.IsDir() {
			_ = os.Remove(p)
		}
		if fi.IsDir() && fi.Name() == "__pycache__" {
			dirs = append(dirs, p)
			return filepath.SkipDir
		}
		return nil
	})
	for _, d := range dirs {
		_ = os.RemoveAll(d)
	}
}

func deleteNodeGypDebris(keg string) {
	var remove []string
	_ = filepath.Walk(keg, func(p string, fi os.FileInfo, err error) error {
		if err != nil || !strings.Contains(p, "/node_modules/") || !strings.Contains(p, "/build/") {
			return nil
		}
		if fi.IsDir() && fi.Name() == "obj.target" {
			remove = append(remove, p)
			return filepath.SkipDir
		}
		if e := filepath.Ext(p); (e == ".o" || e == ".d" || e == ".a") && fi.Mode().IsRegular() {
			remove = append(remove, p)
		}
		return nil
	})
	for _, p := range remove {
		_ = os.RemoveAll(p)
	}
}

func stripNodeGypAddons(keg string) {
	strip, err := exec.LookPath("strip")
	if err != nil {
		return
	}
	_ = filepath.Walk(keg, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || filepath.Ext(p) != ".node" || !strings.Contains(p, "/node_modules/") {
			return nil
		}
		stripped := p + ".stripped"
		if exec.Command(strip, "-S", "-o", stripped, p).Run() == nil {
			_ = os.Chmod(stripped, fi.Mode().Perm())
			_ = os.Rename(stripped, p)
		} else {
			_ = os.Remove(stripped)
		}
		return nil
	})
}

// relativizePrefixSymlinks makes absolute symlinks into the prefix or the
// Cellar relative.
func relativizePrefixSymlinks(keg string) {
	prefix, cellar := paths.BrewPrefix(), paths.Cellar()
	_ = filepath.Walk(keg, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		l, err := os.Readlink(p)
		if err != nil || !filepath.IsAbs(l) {
			return nil
		}
		var target string
		switch {
		case strings.HasPrefix(l, cellar+"/"):
			target = filepath.Join(cellar, strings.TrimPrefix(l, cellar+"/"))
		case strings.HasPrefix(l, prefix+"/"):
			target = filepath.Join(prefix, strings.TrimPrefix(l, prefix+"/"))
		default:
			return nil
		}
		rel, err := filepath.Rel(filepath.Dir(p), target)
		if err == nil {
			_ = os.Remove(p)
			_ = os.Symlink(rel, p)
		}
		return nil
	})
}

// --- packing ------------------------------------------------------------------

// writeBottleTar packs rel (name/version under the Cellar) into tarPath: in
// name order, with numeric owners, and with reproducible headers (owner 0,
// one mtime, PAX) for --only-json-tab.
func writeBottleTar(cellar, rel, tarPath string, reproducible bool, mtime time.Time) error {
	out, err := os.Create(tarPath)
	if err != nil {
		return err
	}
	defer out.Close()
	tw := tar.NewWriter(out)
	links := map[[2]uint64]string{}
	var files []string
	_ = filepath.Walk(filepath.Join(cellar, rel), func(p string, fi os.FileInfo, err error) error {
		if err == nil {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	for _, p := range files {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(cellar, p)
		link := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(p)
		}
		hdr, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(name)
		if fi.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uname, hdr.Gname = "", ""
		hdr.Format = tar.FormatGNU
		hdr.AccessTime, hdr.ChangeTime = time.Time{}, time.Time{}
		if reproducible {
			hdr.Uid, hdr.Gid = 0, 0
			hdr.ModTime = mtime
			hdr.Format = tar.FormatPAX
		}
		if fi.Mode().IsRegular() {
			k := fileDevInode(fi)
			if first, ok := links[k]; ok && k != ([2]uint64{}) {
				hdr.Typeflag, hdr.Linkname, hdr.Size = tar.TypeLink, first, 0
			} else {
				links[k] = hdr.Name
			}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeReg {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, f)
			f.Close()
			if err != nil {
				return err
			}
		}
	}
	return tw.Close()
}

// gzipBottle is Utils::Gzip.compress_with_options.
func gzipBottle(tarPath, origName, output string, mtime int64) error {
	if mtime <= 0 {
		mtime = 1
	}
	in, err := os.Open(tarPath)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(output)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(out)
	gz.Name, gz.ModTime = origName, time.Unix(mtime, 0)
	if _, err := io.Copy(gz, in); err != nil {
		gz.Close()
		out.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(tarPath)
}

func fileSHA256(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	_, _ = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

// --- the bottle block ---------------------------------------------------------

type bottleChecksum struct {
	cellar string // ":any", ":any_skip_relocation" or a path
	tag    string
	digest string
}

type bottleSpec struct {
	rootURL   string
	rebuild   int
	checksums []bottleChecksum
}

func bottleDefaultDomain() string {
	if v := os.Getenv("HOMEBREW_BOTTLE_DOMAIN"); v != "" {
		return strings.TrimSuffix(v, "/")
	}
	return "https://ghcr.io/v2/homebrew/core"
}

func cellarParameterNeeded(cellar string) bool {
	return cellar != "" && !contains(defaultCellars, cellar)
}

func cellarText(cellar string) string {
	if strings.HasPrefix(cellar, ":") {
		return cellar
	}
	return strconv.Quote(cellar)
}

// bottleOutput renders BOTTLE_ERB.
func bottleOutput(b bottleSpec, rootURLUsing string) string {
	tagColumn := 0
	for _, c := range b.checksums {
		if strings.HasPrefix(c.cellar, ":") || cellarParameterNeeded(c.cellar) {
			if n := len("cellar: " + cellarText(c.cellar) + ", "); n > tagColumn {
				tagColumn = n
			}
		}
	}
	maxTag := 0
	for _, c := range b.checksums {
		maxTag = max(maxTag, len(c.tag))
	}
	digestColumn := tagColumn + maxTag + 2
	var s strings.Builder
	s.WriteString("  bottle do\n")
	if def := bottleDefaultDomain(); b.rootURL != def && b.rootURL != def+"/bottles" {
		s.WriteString(`    root_url "` + b.rootURL + `"`)
		if rootURLUsing != "" {
			s.WriteString(",\n      using: " + rootURLUsing)
		}
		s.WriteString("\n")
	}
	if b.rebuild > 0 {
		fmt.Fprintf(&s, "    rebuild %d\n", b.rebuild)
	}
	for _, c := range b.checksums {
		line := "sha256 "
		tc, dc := tagColumn+len(line), digestColumn+len(line)
		if strings.HasPrefix(c.cellar, ":") || cellarParameterNeeded(c.cellar) {
			line += "cellar: " + cellarText(c.cellar) + ","
		}
		line += strings.Repeat(" ", max(0, tc-len(line)))
		line += c.tag + ":"
		line += strings.Repeat(" ", max(0, dc-len(line)))
		s.WriteString("    " + line + `"` + c.digest + `"` + "\n")
	}
	s.WriteString("  end\n")
	return s.String()
}

// bottleFilename is Bottle::Filename (its to_s and json).
func bottleFilename(name, version, tag string, rebuild int) (file, jsonFile, urlEncoded string) {
	ext := "." + tag + ".bottle"
	if rebuild > 0 {
		ext += "." + strconv.Itoa(rebuild)
	}
	ext += ".tar.gz"
	return name + "--" + version + ext, name + "--" + version + "." + tag + ".bottle.json",
		url.PathEscape(name + "-" + version + ext)
}

func defaultCellarFor(tag string) string {
	switch {
	case strings.HasSuffix(tag, "_linux"):
		return "/home/linuxbrew/.linuxbrew/Cellar"
	case strings.HasPrefix(tag, "arm64_"):
		return "/opt/homebrew/Cellar"
	}
	return "/usr/local/Cellar"
}

func paddedPrefixFor(tag string) string {
	pad := func(s string) string { return s + strings.Repeat("_", max(0, 64-len(s))) }
	switch tag {
	case "arm64_linux":
		return pad("/home/linuxbrew/.linuxbrew/.brew-padded-arm64")
	case "x86_64_linux":
		return pad("/home/linuxbrew/.linuxbrew/.brew-padded-x86_64")
	}
	if strings.HasPrefix(tag, "arm64_") {
		return pad("/opt/homebrew/.brew-padded-arm64")
	}
	return ""
}

// --- brew bottle --------------------------------------------------------------

func cmdBottle(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("no-rebuild") && o.Has("keep-old") {
		ui.Odie("Options --no-rebuild and --keep-old are mutually exclusive.")
	}
	for _, d := range [][2]string{{"write", "merge"}, {"no-commit", "write"}, {"only-json-tab", "json"}, {"no-all-checks", "merge"}} {
		if o.Has(d[0]) && !o.Has(d[1]) {
			ui.Odie("Option --%s requires --%s.", d[0], d[1])
		}
	}
	if _, ok := o.Val("committer"); ok {
		ui.Odie("Calling `brew bottle --committer` is disabled! Use `HOMEBREW_GIT_COMMITTER_NAME` and `HOMEBREW_GIT_COMMITTER_EMAIL` instead.")
	}
	if len(o.Pos) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 named argument.")
	}
	if o.Has("merge") {
		bottleMerge(o)
		return
	}
	failed := false
	for _, n := range o.Pos {
		if !bottleFormula(n, o) {
			failed = true
		}
	}
	if failed {
		ui.Exit(1)
	}
}

func bottleFormula(name string, o Opts) bool {
	f := homebrew.LookupFormula(name)
	if f == nil {
		ui.Onoe("No available formula with the name \"%s\".", name)
		return false
	}
	full := homebrew.QualifiedFormulaName(f)
	keg := homebrew.KegPath(f.Name, f.PkgVersion())
	if !paths.IsDir(keg) {
		ui.Onoe("Formula not installed or up-to-date: %s", full)
		return false
	}
	r := homebrew.ReadReceipt(keg)
	if r == nil || !r.BuiltAsBottle {
		ui.Onoe("Formula was not installed with `--build-bottle`: %s", full)
		return false
	}
	tap := f.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	if f.URLs.Stable.URL == "" {
		ui.Onoe("Formula has no stable version: %s", full)
		return false
	}
	tag := homebrew.PlatformTag()
	rebuild := 0
	switch {
	case o.Has("no-rebuild"):
	case o.Has("keep-old"):
		rebuild = f.Bottle.Stable.Rebuild
	default:
		ui.Ohai("Determining %s bottle rebuild...", full)
		if up := upstreamFormula(f); up != nil && up.PkgVersion() == f.PkgVersion() {
			rebuild = up.Bottle.Stable.Rebuild + 1
		}
	}
	localFilename, jsonFilename, urlFilename := bottleFilename(f.Name, f.PkgVersion(), tag, rebuild)
	cwd, _ := os.Getwd()
	bottlePath := filepath.Join(cwd, localFilename)
	tarPath := strings.TrimSuffix(bottlePath, ".gz")
	prefix, cellar := paths.BrewPrefix(), paths.Cellar()
	padded := prefix == paddedPrefixFor(tag)
	ui.Ohai("Bottling %s...", localFilename)

	src, err := formulaSource(f)
	if err != nil {
		ui.Onoe("%v", err)
		return false
	}
	data, err := os.ReadFile(src)
	if err != nil {
		ui.Onoe("%v", err)
		return false
	}
	pol := formulaPolicy(f, data, src, buildOptions{})

	defer homebrew.LockPrefix()()
	bc := &bottleCheck{verbose: ui.Verbose}
	backup := kegBackup{}
	receiptFile := filepath.Join(keg, "INSTALL_RECEIPT.json")
	origReceipt, _ := os.ReadFile(receiptFile)
	relocatable, skipRelocation := false, false
	var tab map[string]any
	ok := func() bool {
		defer func() {
			if origReceipt != nil {
				_ = os.WriteFile(receiptFile, origReceipt, 0o644)
			}
			backup.restore()
		}()
		deletePycFiles(keg)
		deleteNodeGypDebris(keg)
		stripNodeGypAddons(keg)
		relativizePrefixSymlinks(keg)
		var changed, linkage []string
		requireRelocation := false
		if !o.Has("skip-relocation") {
			usrLocal := prefix == "/usr/local"
			linkage, err = relocateLinkageToPlaceholders(keg, f.Name, backup)
			if err != nil {
				ui.Onoe("%v", err)
				return false
			}
			requireRelocation = len(linkage) > 0
			files := append(kegTextFiles(keg, f.Name), libtoolFiles(keg)...)
			changed = replaceTextInFiles(keg, placeholderRelocation(f.Name, usrLocal), files, backup)
		}
		_ = json.Unmarshal(origReceipt, &tab)
		if tab == nil {
			tab = map[string]any{}
		}
		if _, ok := tab["built_prefix"]; ok && tab["built_prefix"] != nil {
			tab["built_prefix"] = prefix
		}
		tab["poured_from_bottle"] = false
		tab["time"] = nil
		if o.Has("skip-relocation") {
			tab["changed_files"], tab["linkage_files"] = nil, nil
		} else {
			sort.Strings(linkage)
			tab["changed_files"], tab["linkage_files"] = strsOrEmpty(changed), strsOrEmpty(linkage)
		}
		if du, _ := homebrew.DiskUsage(keg); du > 0 {
			if _, size := homebrew.DiskUsage(keg); size > 1<<20 {
				ui.Ohai("Detecting if %s is relocatable...", filepath.Base(bottlePath))
			}
		}
		prefixCheck := prefix
		if prefix == "/usr/local" {
			prefixCheck = prefix + "/opt"
		}
		ignores := []*regexp.Regexp{regexp.MustCompile(`/include/|\.(?:c|cc|cpp|h|hpp)$`)}
		for _, d := range append(append([]string{}, f.BuildDependencies...), f.Dependencies...) {
			if regexp.MustCompile(`^go(@\d+(\.\d+)*)?$`).MatchString(d) {
				ignores = append(ignores, regexp.MustCompile(regexp.QuoteMeta(cellar)+`/go(@[\d.]+)?/[\d.]+/libexec`))
				break
			}
		}
		repoRef := paths.BrewRepository()
		if prefix == repoRef {
			repoRef = hbLibraryDir()
		}
		allow := append(append([]*regexp.Regexp{}, ignores...), regexp.MustCompile(regexp.QuoteMeta(hbLibraryDir())+`/Homebrew/os/(?:mac|linux)/pkgconfig`))
		if bc.kegContain(repoRef, keg, allow, nil) {
			ui.Onoe("Bottle contains non-relocatable reference to %s!", repoRef)
			return false
		}
		deps := []string{f.Name}
		for _, d := range r.RuntimeDependencies {
			deps = append(deps, homebrew.BaseName(d.FullName))
		}
		relocatable = true
		if o.Has("skip-relocation") {
			skipRelocation = true
		} else {
			for _, p := range []string{prefixCheck, cellar, hbLibraryDir()} {
				if bc.kegContain(p, keg, ignores, deps) {
					relocatable = false
				}
			}
			if prefix == "/usr/local" {
				if absoluteSymlinkStartingWith(prefix, keg, bc.verbose) {
					relocatable = false
				}
				for _, p := range newUsrLocalPairs(f.Name) {
					if bc.kegContain(p[0], keg, ignores, nil) {
						relocatable = false
					}
				}
			}
			skipRelocation = relocatable && !requireRelocation
		}
		if padded && !relocatable {
			tab["padded_prefix"] = true
		} else {
			delete(tab, "padded_prefix")
		}
		if o.Has("skip-relocation") {
			delete(tab, "binary_relocation_files")
		} else {
			sort.Strings(bc.binFiles)
			tab["binary_relocation_files"] = strsOrEmpty(bc.binFiles)
		}
		if o.Has("only-json-tab") {
			if cf, ok := tab["changed_files"].([]string); ok {
				var keep []string
				for _, c := range cf {
					if c != "INSTALL_RECEIPT.json" {
						keep = append(keep, c)
					}
				}
				tab["changed_files"] = strsOrEmpty(keep)
			}
			_ = os.Remove(receiptFile)
		} else {
			out, _ := json.MarshalIndent(tab, "", "  ")
			_ = os.WriteFile(receiptFile, append(out, '\n'), 0o644)
		}
		if err := writeSBOM(f, keg, pol, true); err != nil {
			ui.Opoo("could not write the SBOM: %v", err)
		}
		smt, _ := tab["source_modified_time"].(float64)
		mtime := time.Unix(max(1, int64(smt)), 0)
		if err := writeBottleTar(cellar, filepath.Join(f.Name, f.PkgVersion()), tarPath, o.Has("only-json-tab"), mtime); err != nil {
			ui.Onoe("%v", err)
			return false
		}
		relTar := filepath.Join(filepath.Dir(tarPath), f.Name+"-bottle.tar")
		if err := os.Rename(tarPath, relTar); err != nil {
			ui.Onoe("%v", err)
			return false
		}
		if err := gzipBottle(relTar, f.Name+"-bottle.tar", bottlePath, int64(smt)); err != nil {
			ui.Onoe("%v", err)
			return false
		}
		if !relocatable && ui.Verbose {
			fmt.Println()
		}
		return true
	}()
	if !ok {
		_ = os.Remove(bottlePath)
		return false
	}
	rootURL := bottleDefaultDomain()
	if v, ok := o.Val("root-url"); ok && v != "" {
		rootURL = v
	}
	bottleCellar := cellar
	switch {
	case relocatable && skipRelocation:
		bottleCellar = ":any_skip_relocation"
	case relocatable:
		bottleCellar = ":any"
	case padded:
		bottleCellar = defaultCellarFor(tag)
	}
	sum := fileSHA256(bottlePath)
	spec := bottleSpec{rootURL: rootURL, rebuild: rebuild, checksums: []bottleChecksum{{bottleCellar, tag, sum}}}
	if o.Has("keep-old") && len(f.Bottle.Stable.Files) > 0 {
		var mism []string
		if old := oldRootURL(f); old != spec.rootURL {
			mism = append(mism, fmt.Sprintf("root_url: old: %q, new: %q", old, spec.rootURL))
		}
		if f.Bottle.Stable.Rebuild != rebuild {
			mism = append(mism, fmt.Sprintf("rebuild: old: %d, new: %d", f.Bottle.Stable.Rebuild, rebuild))
		}
		if len(mism) > 0 {
			_ = os.Remove(bottlePath)
			ui.Odie("`--keep-old` was passed but there are changes in:\n%s", strings.Join(mism, "\n"))
		}
	}
	using, _ := o.Val("root-url-using")
	fmt.Println("./" + localFilename)
	fmt.Print(bottleOutput(spec, using))
	if !o.Has("json") {
		return true
	}
	var execFiles, allFiles []string
	for _, d := range []string{"bin", "sbin"} {
		entries, _ := os.ReadDir(filepath.Join(keg, d))
		for _, e := range entries {
			if fi, err := os.Stat(filepath.Join(keg, d, e.Name())); err == nil && fi.Mode()&0o111 != 0 {
				execFiles = append(execFiles, d+"/"+e.Name())
			}
		}
	}
	_ = filepath.Walk(keg, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				rel, _ := filepath.Rel(keg, p)
				allFiles = append(allFiles, rel)
			}
		}
		return nil
	})
	_, size := homebrew.DiskUsage(keg)
	cellarJSON := strings.TrimPrefix(bottleCellar, ":")
	tapPath := homebrew.LocalTapPath(tap)
	formulaPath := filepath.Join(tapPath, filepath.FromSlash(f.RubySourcePath))
	gitHead, gitRemote := tapGitInfo(f, tap)
	date := time.Now().UTC()
	if fi, err := os.Stat(localFilename); err == nil {
		date = fi.ModTime().UTC()
	}
	desc := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r > 127 {
			return -1
		}
		return r
	}, f.Desc))
	doc := om{{full, om{
		{"formula", om{
			{"name", f.Name}, {"pkg_version", f.PkgVersion()},
			{"path", strings.TrimPrefix(formulaPath, paths.BrewRepository()+"/")},
			{"tap_git_path", f.RubySourcePath}, {"tap_git_revision", gitHead}, {"tap_git_remote", gitRemote},
			{"desc", desc}, {"license", nilIfEmpty(f.License)}, {"homepage", f.Homepage},
		}},
		{"bottle", om{
			{"root_url", rootURL}, {"cellar", cellarJSON}, {"rebuild", rebuild},
			{"date", date.Format("2006-01-02T15:04:05Z")},
			{"tags", om{{tag, om{
				{"filename", urlFilename}, {"local_filename", localFilename}, {"sha256", sum},
				{"tab", tabBottleHash(tab)}, {"binary_relocation_diagnostics", nonNilMaps(bc.diagnostics)},
				{"sbom", sbomSupplement(f, keg, pol)}, {"path_exec_files", strsOrEmpty(execFiles)},
				{"all_files", strsOrEmpty(allFiles)}, {"installed_size", size},
			}}}},
		}},
	}}}
	raw, _ := doc.MarshalJSON()
	var pretty bytes.Buffer
	_ = json.Indent(&pretty, raw, "", "  ")
	if ui.Verbose {
		fmt.Printf("Writing %s\n", jsonFilename)
	}
	_ = os.Remove(jsonFilename)
	if err := os.WriteFile(jsonFilename, pretty.Bytes(), 0o644); err != nil {
		ui.Onoe("%v", err)
		return false
	}
	return true
}

func strsOrEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilMaps(s []map[string]any) []map[string]any {
	if s == nil {
		return []map[string]any{}
	}
	return s
}

// tabBottleHash is Tab#to_bottle_hash.
func tabBottleHash(tab map[string]any) om {
	out := om{}
	add := func(k string, v any, dropNil bool) {
		if dropNil && v == nil {
			return
		}
		out = append(out, kv{k, v})
	}
	add("homebrew_version", tab["homebrew_version"], false)
	add("built_prefix", tab["built_prefix"], true)
	add("padded_prefix", tab["padded_prefix"], true)
	add("changed_files", tab["changed_files"], false)
	add("linkage_files", tab["linkage_files"], true)
	add("binary_relocation_files", tab["binary_relocation_files"], true)
	smt, _ := tab["source_modified_time"].(float64)
	add("source_modified_time", int64(smt), false)
	if s, _ := tab["stdlib"].(string); s != "" {
		add("stdlib", s, false)
	}
	add("compiler", fmt.Sprint(tab["compiler"]), false)
	add("runtime_dependencies", tab["runtime_dependencies"], false)
	if src, ok := tab["source"].(map[string]any); ok && src["scm_revision"] != nil {
		add("source", map[string]any{"scm_revision": src["scm_revision"]}, false)
	}
	add("arch", tab["arch"], false)
	add("built_on", tab["built_on"], false)
	return out
}

// upstreamFormula is the formula at origin/HEAD: a local clone's, or what the
// API (or the GitHub tap) says.
func upstreamFormula(f *homebrew.Formula) *homebrew.Formula {
	tap := f.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	if homebrew.IsLocalTap(tap) {
		dir := homebrew.LocalTapPath(tap)
		out, err := exec.Command("git", "-C", dir, "show", "origin/HEAD:"+f.RubySourcePath).Output()
		if err != nil {
			return nil
		}
		return evalHistoric(tap, f.Name, f.RubySourcePath, out)
	}
	return f
}

func tapGitInfo(f *homebrew.Formula, tap string) (head, remote any) {
	if homebrew.IsLocalTap(tap) {
		dir := homebrew.LocalTapPath(tap)
		if out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output(); err == nil {
			head = strings.TrimSpace(string(out))
		}
		if out, err := exec.Command("git", "-C", dir, "config", "--get", "remote.origin.url").Output(); err == nil {
			remote = strings.TrimSpace(string(out))
		}
		return
	}
	if f.TapGitHead != "" {
		head = f.TapGitHead
	}
	if o, r := homebrew.TapRepo(tap); o != "" {
		remote = "https://github.com/" + o + "/" + r
	} else if tap == "homebrew/core" {
		remote = "https://github.com/Homebrew/homebrew-core"
	}
	return
}

func oldRootURL(f *homebrew.Formula) string {
	for _, file := range f.Bottle.Stable.Files {
		if i := strings.LastIndex(file.URL, "/blobs/"); i > 0 {
			u := file.URL[:i]
			return u[:strings.LastIndex(u, "/")]
		}
	}
	return bottleDefaultDomain()
}
