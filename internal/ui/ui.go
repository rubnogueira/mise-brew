package ui

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"
)

var (
	StdoutTTY bool
	stderrTTY bool
	ColorOut  bool
	ColorErr  bool
	Verbose   bool
	Quiet     bool
	Debug     bool
)

func InitUI() {
	StdoutTTY = isTTY(os.Stdout)
	stderrTTY = isTTY(os.Stderr)
	ColorOut, ColorErr = StdoutTTY, stderrTTY
	if os.Getenv("HOMEBREW_COLOR") != "" {
		ColorOut, ColorErr = true, true
	}
	if os.Getenv("NO_COLOR") != "" || os.Getenv("HOMEBREW_NO_COLOR") != "" {
		ColorOut, ColorErr = false, false
	}
	Verbose = os.Getenv("HOMEBREW_VERBOSE") != ""
	Debug = os.Getenv("HOMEBREW_DEBUG") != ""
}

func isTTY(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func Paint(on bool, code, s string) string {
	if !on {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

// Ohai prints a blue "==>" header like Homebrew.
func Ohai(format string, a ...any) {
	title := fmt.Sprintf(format, a...)
	fmt.Println(Paint(ColorOut, "34", "==>") + " " + Paint(ColorOut, "1", title))
}

// Oh1 prints a green "==>" header (used for success summaries).
func Oh1(format string, a ...any) {
	title := fmt.Sprintf(format, a...)
	fmt.Println(Paint(ColorOut, "32", "==>") + " " + Paint(ColorOut, "1", title))
}

func Opoo(format string, a ...any) {
	fmt.Fprintln(os.Stderr, Paint(ColorErr, "4;33", "Warning")+": "+fmt.Sprintf(format, a...))
}

func Onoe(format string, a ...any) {
	fmt.Fprintln(os.Stderr, Paint(ColorErr, "4;31", "Error")+": "+fmt.Sprintf(format, a...))
}

// ExitError carries an exit code up to main without calling os.Exit deep in the stack.
type ExitError struct{ Code int }

func (e ExitError) Error() string { return "exit " + strconv.Itoa(e.Code) }

func Odie(format string, a ...any) {
	Onoe(format, a...)
	panic(ExitError{1})
}

func Exit(code int) { panic(ExitError{code}) }

func Odebug(format string, a ...any) {
	if Debug || Verbose {
		fmt.Fprintln(os.Stderr, Paint(ColorErr, "2", fmt.Sprintf(format, a...)))
	}
}

func Check() string { return Paint(ColorOut, "32", "✔") }

func Cross() string { return Paint(ColorOut, "31", "✘") }

func Bold(s string) string { return Paint(ColorOut, "1", s) }

func termWidth() int {
	if v, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && v > 0 {
		return v
	}
	type winsize struct{ Row, Col, X, Y uint16 }
	var ws winsize
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	if errno == 0 && ws.Col > 0 {
		return int(ws.Col)
	}
	return 80
}

// visibleLen ignores ANSI escapes.
func visibleLen(s string) int {
	n, esc := 0, false
	for _, r := range s {
		switch {
		case esc:
			if r == 'm' {
				esc = false
			}
		case r == '\033':
			esc = true
		default:
			n++
		}
	}
	return n
}

// PutsColumns prints items in columns on a TTY, one per line otherwise (like Homebrew).
func PutsColumns(items []string) {
	if len(items) == 0 {
		return
	}
	if !StdoutTTY {
		for _, it := range items {
			fmt.Println(it)
		}
		return
	}
	width := termWidth()
	maxLen := 0
	for _, it := range items {
		if l := visibleLen(it); l > maxLen {
			maxLen = l
		}
	}
	colW := maxLen + 2
	cols := width / colW
	if cols < 1 {
		cols = 1
	}
	rows := (len(items) + cols - 1) / cols
	for r := 0; r < rows; r++ {
		var b strings.Builder
		for c := 0; c < cols; c++ {
			i := c*rows + r
			if i >= len(items) {
				break
			}
			it := items[i]
			b.WriteString(it)
			if c < cols-1 && (c+1)*rows+r < len(items) {
				b.WriteString(strings.Repeat(" ", colW-visibleLen(it)))
			}
		}
		fmt.Println(b.String())
	}
}

func HumanSize(n int64) string {
	f := float64(n)
	switch {
	case f >= 1<<30:
		return trimFloat(f/(1<<30)) + "GB"
	case f >= 1<<20:
		return trimFloat(f/(1<<20)) + "MB"
	case f >= 1<<10:
		return trimFloat(f/(1<<10)) + "KB"
	}
	return strconv.FormatInt(n, 10) + "B"
}

func trimFloat(f float64) string {
	s := strconv.FormatFloat(f, 'f', 1, 64)
	return strings.TrimSuffix(s, ".0")
}

func Plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	if strings.HasSuffix(word, "a") { // formula -> formulae
		return fmt.Sprintf("%d %se", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func PadRight(s string, n int) string {
	if l := utf8.RuneCountInString(s); l < n {
		return s + strings.Repeat(" ", n-l)
	}
	return s
}

// Badge is what Homebrew puts before an install summary: HOMEBREW_INSTALL_BADGE
// (🍺 by default) and two spaces, or nothing with HOMEBREW_NO_EMOJI.
func Badge() string {
	if EnvSet("HOMEBREW_NO_EMOJI") {
		return ""
	}
	if b := os.Getenv("HOMEBREW_INSTALL_BADGE"); b != "" {
		return b + "  "
	}
	return "🍺  "
}

// PrettyDuration is Homebrew's pretty_duration: "1 minute 5 seconds",
// minutes only past five minutes, hours and minutes past an hour.
func PrettyDuration(d time.Duration) string {
	seconds := int(d.Seconds())
	hideSeconds := seconds > 300
	minutes, seconds := seconds/60, seconds%60
	hours, minutes := minutes/60, minutes%60
	var parts []string
	if hours > 0 {
		parts = append(parts, Plural(hours, "hour"))
		if minutes > 0 {
			parts = append(parts, Plural(minutes, "minute"))
		}
		return strings.Join(parts, " ")
	}
	if minutes > 0 {
		parts = append(parts, Plural(minutes, "minute"))
		if hideSeconds || seconds == 0 {
			return strings.Join(parts, " ")
		}
	}
	return strings.Join(append(parts, Plural(seconds, "second")), " ")
}

// EnvSet is Homebrew's boolean environment check: set, and not one of
// false, no, off, nil or 0.
func EnvSet(name string) bool {
	switch strings.ToLower(os.Getenv(name)) {
	case "", "false", "no", "off", "nil", "0":
		return false
	}
	return true
}

// failed is Homebrew.failed: the command goes on but exits 1.
var failed bool

// SetFailed marks the command as failed (Homebrew.failed = true).
func SetFailed() { failed = true }

// ExitIfFailed exits 1 when SetFailed was called.
func ExitIfFailed() {
	if failed {
		Exit(1)
	}
}
