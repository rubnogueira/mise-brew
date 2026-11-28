package homebrew

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/paths"
)

// Service is a formula's `service` block as the formula API describes it
// (Homebrew::Service.from_hash), and what FormulaInstaller#install_service
// writes into a keg built from source: the launchd plist, the systemd unit
// and, for timed services, the systemd timer.
type Service struct {
	Formula                        string
	PlistName, ServiceName         string
	Run                            []string
	RunType                        string
	Interval                       *int64
	Cron                           map[string]string // Minute Hour Day Month Weekday: "*" or a number
	KeepAlive                      map[string]any
	LaunchOnlyOnce, RequireRoot    bool
	MacOSLegacyTimers              bool
	RunAtLoad                      bool
	EnvironmentVariables           [][2]string
	WorkingDir, RootDir, InputPath string
	LogPath, ErrorLogPath          string
	RestartDelay, ThrottleInterval *int64
	StopTimeout, Nice              *int64
	ProcessType                    string
	Sockets                        []socket
}

type socket struct{ name, host, port, typ string }

var socketRegexp = regexp.MustCompile(`(?i)^([a-z]+)://(.+):([0-9]+)$`)

// ServiceFromJSON reads a formula's API "service" JSON (keeping the order
// of its environment variables); nil if it has no command.
func ServiceFromJSON(formula string, raw []byte) *Service {
	var h map[string]any
	if json.Unmarshal(raw, &h) != nil {
		return nil
	}
	s := ServiceFromAPI(formula, h)
	if s == nil || len(s.EnvironmentVariables) < 2 {
		return s
	}
	var probe struct {
		Env json.RawMessage `json:"environment_variables"`
	}
	if json.Unmarshal(raw, &probe) == nil && len(probe.Env) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(probe.Env)))
		var order []string
		depth := 0
		expectKey := false
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case json.Delim:
				if t == '{' {
					depth++
					expectKey = depth == 1
				} else if t == '}' {
					depth--
				}
				continue
			case string:
				if depth == 1 && expectKey {
					order = append(order, t)
					expectKey = false
					continue
				}
			}
			if depth == 1 {
				expectKey = true
			}
		}
		pos := map[string]int{}
		for i, k := range order {
			pos[k] = i
		}
		sort.SliceStable(s.EnvironmentVariables, func(i, j int) bool {
			return pos[s.EnvironmentVariables[i][0]] < pos[s.EnvironmentVariables[j][0]]
		})
	}
	return s
}

// ServiceFromAPI reads a formula's API "service" hash; nil if it has no
// command.
func ServiceFromAPI(formula string, h map[string]any) *Service {
	if h == nil {
		return nil
	}
	s := &Service{Formula: formula, PlistName: "sh.brew." + formula, ServiceName: "sh.brew." + formula,
		RunType: "immediate", RunAtLoad: true}
	if n, ok := h["name"].(map[string]any); ok {
		if v, ok := n["macos"].(string); ok {
			s.PlistName = v
		}
		if v, ok := n["linux"].(string); ok {
			s.ServiceName = v
		}
	}
	run := h["run"]
	if m, ok := run.(map[string]any); ok { // run macos: ..., linux: ...
		run = m["linux"]
		if runtime.GOOS == "darwin" {
			run = m["macos"]
		}
	}
	switch v := run.(type) {
	case string:
		s.Run = []string{placeholders(v)}
	case []any:
		for _, a := range v {
			s.Run = append(s.Run, placeholders(fmt.Sprint(a)))
		}
	}
	if len(s.Run) == 0 {
		return nil
	}
	for i, a := range s.Run {
		if strings.HasPrefix(a, "~") {
			s.Run[i] = expandHome(a)
		}
	}
	str := func(k string) string {
		if v, ok := h[k].(string); ok {
			return placeholders(v)
		}
		return ""
	}
	num := func(k string) *int64 {
		switch v := h[k].(type) {
		case float64:
			n := int64(v)
			return &n
		case json.Number:
			n, _ := v.Int64()
			return &n
		case int64:
			return &v
		}
		return nil
	}
	if v := str("run_type"); v != "" {
		s.RunType = v
	}
	s.ProcessType = str("process_type")
	s.WorkingDir, s.RootDir, s.InputPath = str("working_dir"), str("root_dir"), str("input_path")
	s.LogPath, s.ErrorLogPath = str("log_path"), str("error_log_path")
	s.Interval, s.RestartDelay, s.ThrottleInterval = num("interval"), num("restart_delay"), num("throttle_interval")
	s.StopTimeout, s.Nice = num("stop_timeout"), num("nice")
	s.LaunchOnlyOnce, _ = h["launch_only_once"].(bool)
	s.RequireRoot, _ = h["require_root"].(bool)
	s.MacOSLegacyTimers, _ = h["macos_legacy_timers"].(bool)
	if c := str("cron"); c != "" {
		s.Cron = parseCron(c)
	}
	switch v := h["keep_alive"].(type) {
	case map[string]any:
		s.KeepAlive = v
	case bool:
		s.KeepAlive = map[string]any{"always": v}
	}
	if env, ok := h["environment_variables"].(map[string]any); ok {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys) // the API's JSON object order is not kept by a map
		for _, k := range keys {
			s.EnvironmentVariables = append(s.EnvironmentVariables, [2]string{k, placeholders(fmt.Sprint(env[k]))})
		}
	}
	addSocket := func(name, spec string) {
		if m := socketRegexp.FindStringSubmatch(spec); m != nil {
			s.Sockets = append(s.Sockets, socket{name: name, typ: m[1], host: m[2], port: m[3]})
		}
	}
	switch v := h["sockets"].(type) {
	case string:
		addSocket("listeners", v)
	case map[string]any:
		names := make([]string, 0, len(v))
		for k := range v {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			addSocket(k, fmt.Sprint(v[k]))
		}
	}
	return s
}

func placeholders(s string) string {
	home, _ := os.UserHomeDir()
	return strings.NewReplacer("$HOMEBREW_PREFIX", paths.BrewPrefix(), "$HOMEBREW_CELLAR", paths.Cellar(), "/$HOME", home).Replace(s)
}

func expandHome(p string) string {
	home, _ := os.UserHomeDir()
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func expandPath(p string) string {
	p = expandHome(p)
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// parseCron is Service#parse_cron.
func parseCron(c string) map[string]string {
	out := map[string]string{"Month": "*", "Day": "*", "Weekday": "*", "Hour": "*", "Minute": "*"}
	switch c {
	case "@hourly":
		out["Minute"] = "0"
	case "@daily":
		out["Minute"], out["Hour"] = "0", "0"
	case "@weekly":
		out["Minute"], out["Hour"], out["Weekday"] = "0", "0", "0"
	case "@monthly":
		out["Minute"], out["Hour"], out["Day"] = "0", "0", "1"
	case "@yearly", "@annually":
		out["Minute"], out["Hour"], out["Day"], out["Month"] = "0", "0", "1", "1"
	default:
		parts := strings.Fields(c)
		if len(parts) == 5 {
			for i, k := range []string{"Minute", "Hour", "Day", "Month", "Weekday"} {
				out[k] = parts[i]
			}
		}
	}
	return out
}

// Timed reports a cron or interval service.
func (s *Service) Timed() bool { return s.RunType == "cron" || s.RunType == "interval" }

// effectiveEnv merges $HOMEBREW_USER_CONFIG_HOME/services/<formula>.env.
func (s *Service) effectiveEnv() [][2]string {
	env := append([][2]string(nil), s.EnvironmentVariables...)
	dir := os.Getenv("HOMEBREW_USER_CONFIG_HOME")
	if dir == "" {
		return env
	}
	file := filepath.Join(dir, "services", s.Formula+".env")
	fi, err := os.Stat(file)
	if err != nil || !fi.Mode().IsRegular() || os.Geteuid() == 0 || fi.Mode().Perm()&0o022 != 0 {
		return env
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return env
	}
	for _, l := range strings.Split(string(data), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			continue
		}
		replaced := false
		for i := range env {
			if env[i][0] == k {
				env[i][1], replaced = v, true
			}
		}
		if !replaced {
			env = append(env, [2]string{k, v})
		}
	}
	return env
}

// plist values, emitted as the plist gem does (keys sorted, tabs).
type plistDict map[string]any

func plistValue(b *strings.Builder, v any, indent string) {
	esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	switch x := v.(type) {
	case string:
		b.WriteString(indent + "<string>" + esc(x) + "</string>\n")
	case bool:
		b.WriteString(indent + map[bool]string{true: "<true/>", false: "<false/>"}[x] + "\n")
	case int64:
		b.WriteString(indent + "<integer>" + strconv.FormatInt(x, 10) + "</integer>\n")
	case []string:
		b.WriteString(indent + "<array>\n")
		for _, e := range x {
			plistValue(b, e, indent+"\t")
		}
		b.WriteString(indent + "</array>\n")
	case plistDict:
		b.WriteString(indent + "<dict>\n")
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(indent + "\t<key>" + esc(k) + "</key>\n")
			plistValue(b, x[k], indent+"\t")
		}
		b.WriteString(indent + "</dict>\n")
	}
}

// ToPlist is Service#to_plist.
func (s *Service) ToPlist() string {
	d := plistDict{"Label": s.PlistName, "ProgramArguments": s.Run, "RunAtLoad": s.RunAtLoad}
	if s.LaunchOnlyOnce {
		d["LaunchOnlyOnce"] = true
	}
	if s.MacOSLegacyTimers {
		d["LegacyTimers"] = true
	}
	if s.StopTimeout != nil {
		d["ExitTimeOut"] = *s.StopTimeout
	}
	if s.RestartDelay != nil {
		d["TimeOut"] = *s.RestartDelay
	}
	if s.ThrottleInterval != nil {
		d["ThrottleInterval"] = *s.ThrottleInterval
	}
	if s.ProcessType != "" {
		d["ProcessType"] = strings.ToUpper(s.ProcessType[:1]) + s.ProcessType[1:]
	}
	if s.Nice != nil {
		d["Nice"] = *s.Nice
	}
	if s.Interval != nil && s.RunType == "interval" {
		d["StartInterval"] = *s.Interval
	}
	for k, p := range map[string]string{"WorkingDirectory": s.WorkingDir, "RootDirectory": s.RootDir, "StandardInPath": s.InputPath,
		"StandardOutPath": s.LogPath, "StandardErrorPath": s.ErrorLogPath} {
		if p != "" {
			d[k] = expandPath(p)
		}
	}
	if env := s.effectiveEnv(); len(env) > 0 {
		e := plistDict{}
		for _, kv := range env {
			e[kv[0]] = kv[1]
		}
		d["EnvironmentVariables"] = e
	}
	if ka := s.KeepAlive; len(ka) > 0 {
		switch {
		case truthyAny(ka["always"]):
			d["KeepAlive"] = true
		case ka["successful_exit"] != nil:
			d["KeepAlive"] = plistDict{"SuccessfulExit": truthyAny(ka["successful_exit"])}
		case ka["crashed"] != nil:
			d["KeepAlive"] = plistDict{"Crashed": truthyAny(ka["crashed"])}
		case ka["path"] != nil && fmt.Sprint(ka["path"]) != "":
			d["KeepAlive"] = plistDict{"PathState": placeholders(fmt.Sprint(ka["path"]))}
		}
	}
	if len(s.Sockets) > 0 {
		socks := plistDict{}
		for _, so := range s.Sockets {
			socks[so.name] = plistDict{"SockNodeName": so.host, "SockServiceName": so.port, "SockProtocol": strings.ToUpper(so.typ)}
		}
		d["Sockets"] = socks
	}
	if len(s.Cron) > 0 && s.RunType == "cron" {
		c := plistDict{}
		for k, v := range s.Cron {
			if v != "*" {
				n, _ := strconv.ParseInt(v, 10, 64)
				c[k] = n
			}
		}
		d["StartCalendarInterval"] = c
	}
	d["LimitLoadToSessionType"] = []string{"Aqua", "Background", "LoginWindow", "StandardIO", "System"}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	plistValue(&b, d, "")
	b.WriteString("</plist>\n")
	return b.String()
}

func truthyAny(v any) bool { b, ok := v.(bool); return ok && b }

// systemdQuote is Utils::Service.systemd_quote.
func systemdQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\a':
			b.WriteString(`\a`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\v':
			b.WriteString(`\v`)
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// ToSystemdUnit is Service#to_systemd_unit.
func (s *Service) ToSystemdUnit() string {
	cmd := make([]string, len(s.Run))
	for i, a := range s.Run {
		cmd[i] = systemdQuote(a)
	}
	typ := "simple"
	if s.LaunchOnlyOnce {
		typ = "oneshot"
	}
	opts := []string{"Type=" + typ, "ExecStart=" + strings.Join(cmd, " ")}
	if ka := s.KeepAlive; len(ka) > 0 {
		switch {
		case truthyAny(ka["always"]) || truthyAny(ka["crashed"]):
			opts = append(opts, "Restart=on-failure")
		case ka["successful_exit"] != nil:
			opts = append(opts, "Restart="+map[bool]string{true: "on-success", false: "on-failure"}[truthyAny(ka["successful_exit"])])
		}
	}
	if s.RestartDelay != nil {
		opts = append(opts, fmt.Sprintf("RestartSec=%d", *s.RestartDelay))
	}
	if s.StopTimeout != nil {
		opts = append(opts, fmt.Sprintf("TimeoutStopSec=%d", *s.StopTimeout))
	}
	if s.Nice != nil {
		opts = append(opts, fmt.Sprintf("Nice=%d", *s.Nice))
	}
	if s.WorkingDir != "" {
		opts = append(opts, "WorkingDirectory="+expandPath(s.WorkingDir))
	}
	if s.RootDir != "" {
		opts = append(opts, "RootDirectory="+expandPath(s.RootDir))
	}
	if s.InputPath != "" {
		opts = append(opts, "StandardInput=file:"+expandPath(s.InputPath))
	}
	if s.LogPath != "" {
		opts = append(opts, "StandardOutput=append:"+expandPath(s.LogPath))
	}
	if s.ErrorLogPath != "" {
		opts = append(opts, "StandardError=append:"+expandPath(s.ErrorLogPath))
	}
	for _, kv := range s.effectiveEnv() {
		opts = append(opts, fmt.Sprintf(`Environment="%s=%s"`, kv[0], kv[1]))
	}
	return "[Unit]\nDescription=Homebrew generated unit for " + s.Formula + "\n\n[Install]\nWantedBy=default.target\n\n[Service]\n" +
		strings.Join(opts, "\n") + "\n"
}

// ToSystemdTimer is Service#to_systemd_timer.
func (s *Service) ToSystemdTimer() string {
	var opts []string
	if s.RunType == "cron" {
		opts = append(opts, "Persistent=true")
	}
	if s.RunType == "interval" && s.Interval != nil {
		opts = append(opts, fmt.Sprintf("OnUnitActiveSec=%d", *s.Interval))
	}
	if s.RunType == "cron" {
		two := func(v string) string {
			if v == "*" {
				return "*"
			}
			n, _ := strconv.Atoi(v)
			return fmt.Sprintf("%02d", n)
		}
		weekday := ""
		if w := s.Cron["Weekday"]; w != "*" {
			if n, err := strconv.Atoi(w); err == nil && n >= 0 && n <= 7 {
				weekday = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}[n%7] + " "
			}
		}
		opts = append(opts, fmt.Sprintf("OnCalendar=%s*-%s-%s %s:%s:00", weekday, s.Cron["Month"], s.Cron["Day"], two(s.Cron["Hour"]), two(s.Cron["Minute"])))
	}
	return "[Unit]\nDescription=Homebrew generated timer for " + s.Formula + "\n\n[Install]\nWantedBy=timers.target\n\n[Timer]\nUnit=" +
		s.ServiceName + ".service\n" + strings.Join(opts, "\n") + "\n"
}

// InstallServiceFiles is FormulaInstaller#install_service for a keg.
func InstallServiceFiles(keg string, s *Service) error {
	unit := filepath.Join(keg, s.ServiceName+".service")
	if err := os.WriteFile(unit, []byte(s.ToSystemdUnit()), 0o644); err != nil {
		return err
	}
	_ = os.Chmod(unit, 0o644)
	if s.Timed() {
		timer := filepath.Join(keg, s.ServiceName+".timer")
		if err := os.WriteFile(timer, []byte(s.ToSystemdTimer()), 0o644); err != nil {
			return err
		}
	}
	plist := s.ToPlist()
	file := filepath.Join(keg, s.PlistName+".plist")
	if err := os.WriteFile(file, []byte(plist), 0o644); err != nil {
		return err
	}
	_ = os.Chmod(file, 0o644)
	if log := filepath.Join(paths.BrewPrefix(), "var", "log"); strings.Contains(plist, log) {
		_ = os.MkdirAll(log, 0o755)
	}
	return nil
}
