package homebrew

import (
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// Build-machine facts Homebrew records in a receipt's built_on
// (DevelopmentTools.build_system_info) and uses for bottles.

var cpuinfo = sync.OnceValue(func() string {
	b, _ := os.ReadFile("/proc/cpuinfo")
	return string(b)
})

func sysctlInt(key string) uint32 {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", key).Output()
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	return uint32(n)
}

// CPUFamily is Hardware::CPU.family ("skylake", "zen3",
// "arm_firestorm_icestorm", "dunno").
func CPUFamily() string {
	arm := runtime.GOARCH == "arm64"
	if runtime.GOOS == "darwin" {
		fam := sysctlInt("hw.cpufamily")
		if arm {
			if v, ok := map[uint32]string{
				0x2c91a47e: "arm_typhoon", 0x92fb37c8: "arm_twister", 0x67ceee93: "arm_hurricane_zephyr",
				0xe81e7ef6: "arm_monsoon_mistral", 0x07d34b9f: "arm_vortex_tempest", 0x462504d2: "arm_lightning_thunder",
				0x573b5eec: "arm_firestorm_icestorm", 0x1b588bb3: "arm_firestorm_icestorm", 0xda33d83d: "arm_blizzard_avalanche",
				0xfa33415e: "arm_ibiza", 0x5f4dea93: "arm_lobos", 0x72015832: "arm_palma", 0x6f5129ac: "arm_donan",
				0x17d5b93a: "arm_brava", 0x1d5a87e8: "arm_hidra", 0xf76c5b1a: "arm_sotra",
			}[fam]; ok {
				return v
			}
			return "dunno"
		}
		if v, ok := map[uint32]string{
			0x73d67300: "core", 0x426f69ef: "core2", 0x78ea4fbc: "penryn", 0x6b5a4cd2: "nehalem", 0x573b5eec: "westmere",
			0x5490b78c: "sandybridge", 0x1f65e835: "ivybridge", 0x10b282dc: "haswell", 0x582ed09c: "broadwell",
			0x37fc219f: "skylake", 0x0f817246: "kabylake", 0x38435547: "icelake", 0x1cf8a03e: "cometlake",
		}[fam]; ok {
			return v
		}
		return "dunno"
	}
	if arm {
		return "arm"
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "386" {
		return "dunno"
	}
	info := cpuinfo()
	field := func(re string) string {
		if m := regexp.MustCompile(`(?m)^` + re + `\s*: (.*)$`).FindStringSubmatch(info); m != nil {
			return strings.TrimSpace(m[1])
		}
		return ""
	}
	family, _ := strconv.Atoi(field("cpu family"))
	model, _ := strconv.Atoi(field("model"))
	unknown := "unknown_0x" + strconv.FormatInt(int64(family), 16) + "_0x" + strconv.FormatInt(int64(model), 16)
	var name string
	switch field("vendor_id") {
	case "GenuineIntel":
		name = intelFamily(family, model)
	case "AuthenticAMD":
		name = amdFamily(family, model)
	}
	if name == "" {
		return unknown
	}
	return name
}

func intelFamily(family, model int) string {
	in := func(vs ...int) bool {
		for _, v := range vs {
			if v == model {
				return true
			}
		}
		return false
	}
	switch family {
	case 0x06:
		switch {
		case in(0x3a, 0x3e):
			return "ivybridge"
		case in(0x2a, 0x2d):
			return "sandybridge"
		case in(0x25, 0x2c, 0x2f):
			return "westmere"
		case in(0x1a, 0x1e, 0x1f, 0x2e):
			return "nehalem"
		case in(0x17, 0x1d):
			return "penryn"
		case in(0x0f, 0x16):
			return "merom"
		case in(0x0d):
			return "dothan"
		case in(0x1c, 0x26, 0x27, 0x35, 0x36):
			return "atom"
		case in(0x3c, 0x3f, 0x45, 0x46):
			return "haswell"
		case in(0x3d, 0x47, 0x4f, 0x56):
			return "broadwell"
		case in(0x4e, 0x5e, 0x8e, 0x9e, 0xa5, 0xa6):
			return "skylake"
		case in(0x66):
			return "cannonlake"
		case in(0x6a, 0x6c, 0x7d, 0x7e):
			return "icelake"
		case in(0xa7):
			return "rocketlake"
		case in(0x8c, 0x8d):
			return "tigerlake"
		case in(0x97, 0x9a, 0xbe, 0xb7, 0xba, 0xbf, 0xaa, 0xac):
			return "alderlake"
		case in(0xc5, 0xb5, 0xc6, 0xbd):
			return "arrowlake"
		case in(0xcc):
			return "pantherlake"
		case in(0xad, 0xae):
			return "graniterapids"
		case in(0xcf, 0x8f):
			return "sapphirerapids"
		}
	case 0x0f:
		switch model {
		case 0x06:
			return "presler"
		case 0x03, 0x04:
			return "prescott"
		}
	}
	return ""
}

func amdFamily(family, model int) string {
	between := func(lo, hi int) bool { return model >= lo && model <= hi }
	switch family {
	case 0x06:
		return "amd_k7"
	case 0x0f:
		return "amd_k8"
	case 0x10:
		return "amd_k10"
	case 0x11:
		return "amd_k8_k10_hybrid"
	case 0x12:
		return "amd_k10_llano"
	case 0x14:
		return "bobcat"
	case 0x15:
		return "bulldozer"
	case 0x16:
		return "jaguar"
	case 0x17:
		switch {
		case between(0x10, 0x2f):
			return "zen"
		case between(0x30, 0x3f), model == 0x47, between(0x60, 0x7f), between(0x84, 0x87), between(0x90, 0xaf):
			return "zen2"
		}
	case 0x19:
		switch {
		case model <= 0x0f, between(0x20, 0x5f):
			return "zen3"
		case between(0x10, 0x1f), between(0x60, 0x7f), between(0xa0, 0xaf):
			return "zen4"
		}
	case 0x1a:
		return "zen5"
	}
	return ""
}

// OldestCPU is Hardware.oldest_cpu.
func OldestCPU() string {
	switch {
	case runtime.GOOS == "darwin" && runtime.GOARCH == "arm64":
		return "arm_vortex_tempest"
	case runtime.GOOS == "darwin":
		if currentMacOSMajor() >= 13 {
			return "westmere"
		}
		return "nehalem"
	case runtime.GOARCH == "arm64":
		return "armv8"
	}
	return "core2"
}

// OSVersion is HOMEBREW_OS_VERSION ("macOS 15.1", "Ubuntu 24.04.1 LTS").
func OSVersion() string {
	if runtime.GOOS == "darwin" {
		out, _ := exec.Command("sw_vers", "-productVersion").Output()
		return "macOS " + strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("lsb_release", "-s", "-d").Output(); err == nil && len(strings.TrimSpace(string(out))) > 0 {
		return strings.Trim(strings.TrimSpace(string(out)), `"`)
	}
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		if m := regexp.MustCompile(`(?m)^PRETTY_NAME="?([^"\n]*)"?$`).FindStringSubmatch(string(b)); m != nil {
			return m[1]
		}
	}
	return "Unknown"
}

// GlibcVersion is OS::Linux::Glibc.version ("" elsewhere).
func GlibcVersion() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	out, _ := exec.Command("ldd", "--version").CombinedOutput()
	if m := regexp.MustCompile(`(?m)^ldd .* (\d+\.\d+)`).FindStringSubmatch(string(out)); m != nil {
		return m[1]
	}
	return ""
}

// XcodeVersion and CLTVersion are MacOS::Xcode.version and
// MacOS::CLT.version ("" if not installed).
func XcodeVersion() string {
	out, err := exec.Command("xcodebuild", "-version").Output()
	if err != nil {
		return ""
	}
	f := strings.Fields(string(out))
	if len(f) >= 2 && f[0] == "Xcode" {
		return f[1]
	}
	return ""
}

func CLTVersion() string {
	out, err := exec.Command("pkgutil", "--pkg-info=com.apple.pkg.CLTools_Executables").Output()
	if err != nil {
		return ""
	}
	if m := regexp.MustCompile(`(?m)^version: (\S+)`).FindStringSubmatch(string(out)); m != nil {
		return m[1]
	}
	return ""
}

// BuildSystemInfo is DevelopmentTools.build_system_info.
func BuildSystemInfo() map[string]any {
	info := map[string]any{"os": map[bool]string{true: "Macintosh", false: "Linux"}[runtime.GOOS == "darwin"],
		"os_version": OSVersion(), "cpu_family": CPUFamily()}
	if runtime.GOOS == "darwin" {
		info["xcode"] = nilIfBlank(XcodeVersion())
		info["clt"] = nilIfBlank(CLTVersion())
		perl := ""
		if out, err := exec.Command("/usr/bin/perl", "-e", `print "$^V"`).Output(); err == nil {
			if m := regexp.MustCompile(`v(\d+\.\d+)`).FindStringSubmatch(string(out)); m != nil {
				perl = m[1]
			}
		}
		info["preferred_perl"] = perl
	} else {
		info["glibc_version"] = nilIfBlank(GlibcVersion())
		info["oldest_cpu_family"] = OldestCPU()
	}
	return info
}

func nilIfBlank(s string) any {
	if s == "" {
		return nil
	}
	return s
}
