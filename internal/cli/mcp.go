package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
)

// `brew mcp-server` (mcp_server.rb): Homebrew's Model Context Protocol
// server on stdin/stdout; each tool call runs `brew <tool> …`.

const (
	mcpProtocolVersion = "2025-06-18"
	mcpParseError      = -32700
	mcpInvalidRequest  = -32600
	mcpMethodNotFound  = -32601
	mcpInvalidParams   = -32602
)

var inlineCaskDSLRe = regexp.MustCompile(`\A\s*cask\s*['"(]`)

func mcpTools() om {
	pkgType := om{{"type", "string"}, {"enum", []string{"formula", "cask"}}, {"description", "Only consider formulae or only casks"}}
	foc := om{{"formula_or_cask", om{{"type", "string"}, {"description", "Formula or cask name"}}}, {"package_type", pkgType}}
	ro := om{{"readOnlyHint", true}, {"destructiveHint", false}, {"idempotentHint", true}, {"openWorldHint", false}}
	roOnline := om{{"readOnlyHint", true}, {"destructiveHint", false}, {"idempotentHint", true}, {"openWorldHint", true}}
	ann := func(ro, destr, idem, open bool) om {
		return om{{"readOnlyHint", ro}, {"destructiveHint", destr}, {"idempotentHint", idem}, {"openWorldHint", open}}
	}
	empty := om{{"type", "object"}, {"properties", om{}}}
	tool := func(name, title, desc string, schema, annotations om) kv {
		return kv{name, om{{"name", name}, {"title", title}, {"description", desc}, {"inputSchema", schema}, {"annotations", annotations}}}
	}
	return om{
		tool("search", "Search formulae and casks", "Perform a substring search of cask tokens and formula names for <text>. If <text> is flanked by slashes, it is interpreted as a regular expression.",
			om{{"type", "object"}, {"properties", om{{"text_or_regex", om{{"type", "string"}, {"description", "Text or regex to search for"}}}, {"package_type", pkgType}}}, {"required", []string{"text_or_regex"}}}, roOnline),
		tool("info", "Formula or cask information", "Display brief statistics for your Homebrew installation. If a <formula> or <cask> is provided, show summary of information about it.",
			om{{"type", "object"}, {"properties", foc}}, roOnline),
		tool("install", "Install a formula or cask", "Install a <formula> or <cask>.",
			om{{"type", "object"}, {"properties", foc}, {"required", []string{"formula_or_cask"}}}, ann(false, false, true, true)),
		tool("update", "Update Homebrew", "Fetch the newest version of Homebrew and all formulae from GitHub using `git` and perform any necessary migrations.",
			empty, ann(false, false, true, true)),
		tool("upgrade", "Upgrade outdated packages", "Upgrade outdated, unpinned packages using the same options they were originally installed with, plus any appended brew formula options. If <cask> or <formula> are specified, upgrade only the given <cask> or <formula> (unless they are pinned).",
			om{{"type", "object"}, {"properties", foc}}, ann(false, true, true, true)),
		tool("uninstall", "Uninstall a formula or cask", "Uninstall a <formula> or <cask>.",
			om{{"type", "object"}, {"properties", foc}, {"required", []string{"formula_or_cask"}}}, ann(false, true, true, false)),
		tool("list", "List installed packages", "List all installed formulae and casks. If <formula> is provided, summarise the paths within its current keg. If <cask> is provided, list its artifacts.",
			om{{"type", "object"}, {"properties", foc}}, ro),
		tool("config", "Homebrew configuration", "Show Homebrew and system configuration info useful for debugging. If you file a bug report, you will be required to provide this information.",
			empty, ro),
		tool("doctor", "Check for problems", "Check your system for potential problems. Will exit with a non-zero status if any potential problems are found. Please note that these warnings are just used to help the Homebrew maintainers with debugging if you file an issue. If everything you use Homebrew for is working fine: please don't worry or file an issue; just ignore this.",
			empty, ro),
		tool("typecheck", "Typecheck Homebrew's code", "Check for typechecking errors using Sorbet.", empty, ro),
		tool("style", "Check or fix code style", "Check formulae or files for conformance to Homebrew style guidelines.",
			om{{"type", "object"}, {"properties", om{
				{"fix", om{{"type", "boolean"}, {"description", "Fix style violations automatically using RuboCop's auto-correct feature"}}},
				{"files", om{{"type", "string"}, {"description", "Specific files to check (space-separated)"}}},
				{"changed", om{{"type", "boolean"}, {"description", "Only check files that were changed from the `main` branch"}}},
			}}}, ann(false, false, true, false)),
		tool("tests", "Run Homebrew's tests", "Run Homebrew's unit and integration tests.",
			om{{"type", "object"}, {"properties", om{
				{"only", om{{"type", "string"}, {"description", "Specific tests to run (comma-separated) e.g. for `<file>_spec.rb` pass `<file>`. Appending `:<line_number>` will start at a specific line"}}},
				{"fail_fast", om{{"type", "boolean"}, {"description", "Exit early on the first failing test"}}},
				{"changed", om{{"type", "boolean"}, {"description", "Only runs tests on files that were changed from the `main` branch"}}},
				{"online", om{{"type", "boolean"}, {"description", "Run online tests"}}},
			}}}, roOnline),
		tool("commands", "List brew commands", "Show lists of built-in and external commands.", empty, ro),
		tool("help", "Show command usage", "Outputs the usage instructions for a built-in `brew` <command>.",
			om{{"type", "object"}, {"properties", om{{"command", om{{"type", "string"}, {"description", "Built-in command or alias to get help for"}}}}}}, ro),
	}
}

type mcpServer struct {
	out     io.Writer
	outMu   sync.Mutex
	debug   bool
	tools   om
	toolMap map[string]bool
}

func (s *mcpServer) log(text string) { fmt.Fprintln(os.Stderr, text) }

func (s *mcpServer) send(v any) {
	b, _ := json.Marshal(v)
	if m, ok := v.(om); ok {
		b, _ = m.MarshalJSON()
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	fmt.Fprintln(s.out, strings.TrimSpace(string(b)))
}

func mcpResult(id any, result any) om {
	if result == nil {
		result = om{}
	}
	return om{{"jsonrpc", "2.0"}, {"id", id}, {"result", result}}
}

func mcpError(id any, code int, msg string) om {
	return om{{"jsonrpc", "2.0"}, {"id", id}, {"error", om{{"code", code}, {"message", msg}}}}
}

func mcpToolResult(text string, isErr bool) om {
	return om{{"content", []any{om{{"type", "text"}, {"text", text}}}}, {"isError", isErr}}
}

func (s *mcpServer) handle(req map[string]any) om {
	id, ok := req["id"]
	if !ok || id == nil {
		return nil
	}
	switch id.(type) {
	case float64, string:
	default:
		return mcpError(nil, mcpInvalidRequest, "Invalid request")
	}
	params := map[string]any{}
	if p, ok := req["params"]; ok && p != nil {
		pm, ok := p.(map[string]any)
		if !ok {
			return mcpError(id, mcpInvalidParams, "Invalid params")
		}
		params = pm
	}
	method, _ := req["method"].(string)
	switch method {
	case "initialize":
		v := mcpProtocolVersion
		if r, _ := params["protocolVersion"].(string); r == mcpProtocolVersion || r == "2025-03-26" {
			v = r
		}
		return mcpResult(id, om{{"protocolVersion", v},
			{"capabilities", om{{"tools", om{{"listChanged", false}}}, {"prompts", om{}}, {"resources", om{}}, {"logging", om{}}}},
			{"serverInfo", om{{"name", "brew-mcp-server"}, {"version", brewfile.HomebrewVersion}}}})
	case "resources/list":
		return mcpResult(id, om{{"resources", []any{}}})
	case "resources/templates/list":
		return mcpResult(id, om{{"resourceTemplates", []any{}}})
	case "prompts/list":
		return mcpResult(id, om{{"prompts", []any{}}})
	case "ping", "notifications/initialized", "notifications/cancelled":
		return mcpResult(id, nil)
	case "logging/setLevel":
		s.debug = params["level"] == "debug"
		return mcpResult(id, nil)
	case "tools/list":
		var list []any
		for _, t := range s.tools {
			list = append(list, t.v)
		}
		return mcpResult(id, om{{"tools", list}})
	case "tools/call":
		return s.toolsCall(id, params)
	}
	return mcpError(id, mcpMethodNotFound, "Method not found")
}

func (s *mcpServer) toolsCall(id any, params map[string]any) om {
	name := fmt.Sprint(params["name"])
	if !s.toolMap[name] {
		return mcpError(id, mcpInvalidParams, "Unknown tool")
	}
	args := map[string]any{}
	if a, ok := params["arguments"]; ok && a != nil {
		am, ok := a.(map[string]any)
		if !ok {
			return mcpError(id, mcpInvalidParams, "Invalid tool arguments")
		}
		args = am
	}
	for _, k := range []string{"formula_or_cask", "text_or_regex"} {
		if v, ok := args[k]; ok && v != nil && strings.TrimSpace(fmt.Sprint(v)) == "" {
			return mcpResult(id, mcpToolResult("Empty formula, cask or search argument", true))
		}
	}
	if pt, ok := args["package_type"]; ok && pt != nil && pt != "formula" && pt != "cask" {
		return mcpResult(id, mcpToolResult("Invalid package_type argument: expected formula or cask", true))
	}
	if name == "help" {
		c := fmt.Sprint(args["command"])
		if args["command"] == nil {
			c = ""
		}
		c = canonical(c)
		_, builtin := commands[c]
		if c != "" && (strings.ContainsAny(c, "/\x00") || (!builtin && !contains(unsupported, c))) {
			return mcpResult(id, mcpToolResult("Invalid command argument: expected a built-in command", true))
		}
	}
	cmdArgs := mcpCommandArgs(name, args)
	for _, a := range cmdArgs {
		if inlineCaskDSLRe.MatchString(a) {
			return mcpResult(id, mcpToolResult("Invalid formula or cask argument", true))
		}
	}
	var token any
	if meta, ok := params["_meta"].(map[string]any); ok {
		token = meta["progressToken"]
	}
	self, _ := os.Executable()
	cmd := exec.Command(self, append([]string{name}, cmdArgs...)...)
	var buf bytes.Buffer
	var mu sync.Mutex
	progress, newOutput := 0, false
	w := writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		buf.Write(p)
		progress++
		newOutput = true
		return len(p), nil
	})
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Start(); err != nil {
		return mcpResult(id, mcpToolResult(err.Error(), true))
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
loop:
	for {
		select {
		case err = <-done:
			break loop
		case <-time.After(time.Second):
			if token == nil {
				continue
			}
			mu.Lock()
			n, fresh := progress, newOutput
			newOutput = false
			mu.Unlock()
			if fresh {
				s.send(om{{"jsonrpc", "2.0"}, {"method", "notifications/progress"}, {"params", om{{"progressToken", token}, {"progress", n}}}})
			}
		}
	}
	return mcpResult(id, mcpToolResult(buf.String(), err != nil))
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// mcpCommandArgs is tool_command_arguments.
func mcpCommandArgs(tool string, args map[string]any) []string {
	var flags, names []string
	str := func(k string) string {
		if v, ok := args[k]; ok && v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	switch tool {
	case "style":
		if args["fix"] == true {
			flags = append(flags, "--fix")
		}
		if args["changed"] == true {
			flags = append(flags, "--changed")
		}
		names = strings.Fields(str("files"))
	case "tests":
		if o := strings.TrimSpace(str("only")); o != "" {
			flags = append(flags, "--only="+o)
		}
		for _, k := range []string{"fail_fast", "changed", "online"} {
			if args[k] == true {
				flags = append(flags, "--"+strings.ReplaceAll(k, "_", "-"))
			}
		}
	case "search", "info", "install", "upgrade", "uninstall", "list":
		if pt := str("package_type"); pt != "" {
			flags = append(flags, "--"+pt)
		}
		k := "formula_or_cask"
		if tool == "search" {
			k = "text_or_regex"
		}
		names = []string{str(k)}
	case "help":
		if c := str("command"); c != "" {
			return []string{c}
		}
		return nil
	}
	var nn []string
	for _, n := range names {
		if n != "" {
			nn = append(nn, n)
		}
	}
	if len(nn) == 0 {
		return flags
	}
	return append(append(flags, "--"), nn...)
}

func cmdMcpServer(args []string) {
	s := &mcpServer{out: os.Stdout, tools: mcpTools(), toolMap: map[string]bool{}}
	ping := false
	for _, a := range args {
		switch a {
		case "-d", "--debug":
			s.debug = true
		case "--ping":
			ping = true
		}
	}
	for _, t := range s.tools {
		s.toolMap[t.k] = true
	}
	fmt.Fprintln(os.Stderr, "==> Started Homebrew MCP server...")
	rd := bufio.NewReader(os.Stdin)
	for {
		var input string
		if ping {
			input = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
		} else {
			line, err := rd.ReadString('\n')
			if err != nil && line == "" {
				return
			}
			input = line
		}
		if strings.TrimSpace(input) == "" {
			continue
		}
		var resp om
		var req any
		if err := json.Unmarshal([]byte(input), &req); err != nil {
			resp = mcpError(nil, mcpParseError, "Parse error")
		} else if m, ok := req.(map[string]any); ok {
			if s.debug {
				pretty, _ := json.MarshalIndent(m, "", "  ")
				s.log("Request: " + string(pretty))
			}
			resp = s.handle(m)
		} else {
			resp = mcpError(nil, mcpInvalidRequest, "Invalid request")
		}
		if resp == nil {
			if s.debug {
				s.log("Response: nil")
			}
			continue
		}
		if s.debug {
			b, _ := resp.MarshalJSON()
			var pretty bytes.Buffer
			_ = json.Indent(&pretty, b, "", "  ")
			s.log("Response: " + pretty.String())
		}
		s.send(resp)
		if ping {
			return
		}
	}
}
