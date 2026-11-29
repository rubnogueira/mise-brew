// Command helper answers the Ruby shim in ../shim with mise-brew's Go
// implementations of Homebrew behaviour, so Homebrew's own RSpec files can run
// against them (see ../run.sh). It reads one JSON request per line on stdin
// and writes one JSON response per line on stdout. While it works on a request
// it may write {"callback": ...} lines, each answered by one {"value": ...}
// line, so mocked ENV/File/Dir lookups on the Ruby side reach the Go code.
//
// Ruby values are tagged: {"$sym": "x"} is a Symbol, {"$hash": [[k, v], ...]}
// a Hash and {"$float": 1.0} a Float; strings, integers, arrays, true, false
// and nil are plain JSON.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/version"
)

type request struct {
	Op     string `json:"op"`
	Src    string `json:"src"`
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	A      string `json:"a"`
	B      string `json:"b"`
	File   string `json:"file"`
	Global bool   `json:"global"`
	Dash   bool   `json:"dash"`
}

var (
	in  = bufio.NewReader(os.Stdin)
	out = json.NewEncoder(os.Stdout)
)

func main() {
	// MISEBREW_HB_PLATFORM=macos-arm64-15.1 evaluates Brewfiles as on that Mac
	if p := strings.SplitN(os.Getenv("MISEBREW_HB_PLATFORM"), "-", 3); len(p) >= 2 {
		goos, goarch := p[0], p[1]
		if goos == "macos" {
			goos = "darwin"
		}
		if goarch == "x86_64" {
			goarch = "amd64"
		}
		brewfile.SetPlatform(goos, goarch)
		if len(p) == 3 {
			os.Setenv("MISEBREW_MACOS_VERSION", p[2])
		}
	}
	for {
		line, err := in.ReadBytes('\n')
		if len(line) == 0 && err != nil {
			return
		}
		var r request
		if err := json.Unmarshal(line, &r); err != nil {
			fail(err)
		}
		if err := out.Encode(handle(r)); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "helper:", err)
	os.Exit(1)
}

// callback asks the Ruby side for a value mid-request.
func callback(kind, arg string) any {
	if err := out.Encode(map[string]string{"callback": kind, "arg": arg}); err != nil {
		fail(err)
	}
	line, err := in.ReadBytes('\n')
	if err != nil {
		fail(err)
	}
	var v struct{ Value any }
	if err := json.Unmarshal(line, &v); err != nil {
		fail(err)
	}
	return v.Value
}

func handle(r request) map[string]any {
	switch r.Op {
	case "dsl":
		entries, caskArgs, incomplete, err := brewfile.EvalBrewfileRuby([]byte(r.Src), r.Path)
		var re *brewfile.RubyError
		var se *brewfile.UnsupportedSyntaxError
		switch {
		case errors.As(err, &re):
			return map[string]any{"error": map[string]any{"class": re.Class, "message": re.Message}}
		case errors.As(err, &se):
			return map[string]any{"unsupported": se.Error()}
		case err != nil:
			return map[string]any{"unsupported": err.Error()}
		}
		var es []any
		for _, e := range entries {
			es = append(es, map[string]any{"type": e.Type, "name": tag(e.Name), "options": tag(e.Options)})
		}
		return map[string]any{"entries": es, "cask_arguments": tag(caskArgs), "incomplete": incomplete}
	case "sanitize":
		f := map[string]func(string) string{
			"brew": brewfile.SanitizeBrewName, "tap": brewfile.SanitizeTapName, "cask": brewfile.SanitizeCaskName,
		}[r.Kind]
		return map[string]any{"result": f(r.Name)}
	case "version_cmp":
		return map[string]any{"result": version.Compare(r.A, r.B)}
	case "version_detect":
		return map[string]any{"result": version.Detect(r.A, r.B)}
	case "version_parse":
		return map[string]any{"result": version.Parse(r.A)}
	case "pkg_version_parse":
		v, rev := version.SplitRevision(r.A)
		return map[string]any{"version": v, "revision": rev}
	case "brewfile_path":
		str := func(v any) string { s, _ := v.(string); return s }
		p, err := brewfile.Path(brewfile.PathOptions{
			File: r.File, Global: r.Global, DashWritesToStdout: r.Dash,
			Getenv:    func(k string) string { return str(callback("getenv", k)) },
			Home:      str(callback("home", "")),
			Cwd:       str(callback("cwd", "")),
			FileExist: func(p string) bool { b, _ := callback("file_exist", p).(bool); return b },
			DirExist:  func(p string) bool { b, _ := callback("dir_exist", p).(bool); return b },
		})
		if err != nil {
			return map[string]any{"error": map[string]any{"class": "RuntimeError", "message": err.Error()}}
		}
		return map[string]any{"result": p}
	}
	return map[string]any{"unsupported": "unknown op " + r.Op}
}

func tag(v any) any {
	switch x := v.(type) {
	case brewfile.RubySymbol:
		return map[string]any{"$sym": string(x)}
	case brewfile.RubyHash:
		pairs := make([]any, len(x.Keys))
		for i := range x.Keys {
			pairs[i] = []any{tag(x.Keys[i]), tag(x.Vals[i])}
		}
		return map[string]any{"$hash": pairs}
	case float64:
		return map[string]any{"$float": x}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = tag(e)
		}
		return out
	}
	return v
}
