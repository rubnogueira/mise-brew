package homebrew

import (
	"strings"
	"testing"

	"github.com/rubnogueira/mise-brew/internal/paths"
)

// What install_service writes matches the files in Homebrew's dnsmasq
// bottle (whose service names are the older homebrew.mxcl.* ones).
func TestServiceFiles(t *testing.T) {
	t.Setenv("MISEBREW_PREFIX", "/opt/hb")
	paths.PrefixCache = ""
	t.Cleanup(func() { paths.PrefixCache = "" })
	s := ServiceFromJSON("dnsmasq", []byte(`{"run": ["$HOMEBREW_PREFIX/opt/dnsmasq/sbin/dnsmasq", "--keep-in-foreground", "-C", "$HOMEBREW_PREFIX/etc/dnsmasq.conf"], "run_type": "immediate", "keep_alive": {"always": true}, "require_root": true}`))
	if s.PlistName != "sh.brew.dnsmasq" || s.ServiceName != "sh.brew.dnsmasq" {
		t.Errorf("names = %s, %s", s.PlistName, s.ServiceName)
	}
	s.PlistName = "homebrew.mxcl.dnsmasq"
	want := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>KeepAlive</key>
	<true/>
	<key>Label</key>
	<string>homebrew.mxcl.dnsmasq</string>
	<key>LimitLoadToSessionType</key>
	<array>
		<string>Aqua</string>
		<string>Background</string>
		<string>LoginWindow</string>
		<string>StandardIO</string>
		<string>System</string>
	</array>
	<key>ProgramArguments</key>
	<array>
		<string>/opt/hb/opt/dnsmasq/sbin/dnsmasq</string>
		<string>--keep-in-foreground</string>
		<string>-C</string>
		<string>/opt/hb/etc/dnsmasq.conf</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
</dict>
</plist>
`
	if got := s.ToPlist(); got != want {
		t.Errorf("plist:\n%s\nwant:\n%s", got, want)
	}
	unit := `[Unit]
Description=Homebrew generated unit for dnsmasq

[Install]
WantedBy=default.target

[Service]
Type=simple
ExecStart="/opt/hb/opt/dnsmasq/sbin/dnsmasq" "--keep-in-foreground" "-C" "/opt/hb/etc/dnsmasq.conf"
Restart=on-failure
`
	if got := s.ToSystemdUnit(); got != unit {
		t.Errorf("unit:\n%s\nwant:\n%s", got, unit)
	}
	c := ServiceFromJSON("x", []byte(`{"run": "$HOMEBREW_PREFIX/bin/x", "run_type": "cron", "cron": "5 3 * * 1", "environment_variables": {"Z": "1", "A": "$HOMEBREW_PREFIX"}}`))
	if !c.Timed() || !strings.Contains(c.ToSystemdTimer(), "OnCalendar=Mon *-*-* 03:05:00\n") || !strings.Contains(c.ToSystemdTimer(), "Persistent=true") {
		t.Errorf("timer:\n%s", c.ToSystemdTimer())
	}
	if u := c.ToSystemdUnit(); !strings.Contains(u, "Environment=\"Z=1\"\nEnvironment=\"A=/opt/hb\"") {
		t.Errorf("environment order:\n%s", u)
	}
	if p := c.ToPlist(); !strings.Contains(p, "<key>StartCalendarInterval</key>\n\t<dict>\n\t\t<key>Hour</key>\n\t\t<integer>3</integer>") {
		t.Errorf("cron plist:\n%s", p)
	}
}
