package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/mise"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// Brewfile entries mise has no package manager for are installed with their
// own CLI, with the commands Homebrew's bundle extensions run: flatpaks from a
// remote other than flathub, krew plugins and (from WSL) WinGet packages.

func runVisible(dry bool, name string, args ...string) bool {
	fmt.Printf("==> %s %s\n", name, strings.Join(args, " "))
	if dry {
		return true
	}
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run() == nil
}

func commandOutput(name string, args ...string) string {
	out, _ := exec.Command(name, args...).Output()
	return string(out)
}

// installOwnCLIEntry installs e if it is one of those entries; handled
// reports whether it was, ok whether installing succeeded.
func installOwnCLIEntry(e brewfile.BrewfileEntry, dry bool) (handled, ok bool) {
	switch e.Kind {
	case "flatpak":
		if brewfile.PackageKey(e) != "" {
			return false, true // flathub: mise's flatpak manager
		}
		return true, installFlatpakFromRemote(e, dry)
	case "krew":
		return true, installKrewPlugin(e, dry)
	case "winget":
		return true, installWinget(e, dry)
	}
	return false, true
}

// installFlatpakFromRemote follows Homebrew's three cases: a named remote
// with a URL (added once, shared), a URL alone (a .flatpakref, or a
// single-app "<id>-origin" remote) and a named remote that already exists.
func installFlatpakFromRemote(e brewfile.BrewfileEntry, dry bool) bool {
	flatpak, err := exec.LookPath("flatpak")
	if err != nil {
		ui.Onoe("Unable to install %s Flatpak. flatpak is not installed.", e.Name)
		return false
	}
	if exec.Command(flatpak, "info", e.Name).Run() == nil {
		return runVisible(dry, flatpak, "update", "-y", "--noninteractive", e.Name)
	}
	remote, url := e.OptString("remote"), e.OptString("url")
	remotes := map[string]string{}
	for _, l := range strings.Split(commandOutput(flatpak, "remote-list", "--system", "--columns=name,url"), "\n") {
		if n, u, ok := strings.Cut(l, "\t"); ok {
			remotes[n] = u
		}
	}
	addRemote := func(name, url string) bool {
		args := []string{"remote-add", "--if-not-exists", "--system"}
		if !strings.HasSuffix(url, ".flatpakrepo") {
			args = append(args, "--no-gpg-verify")
		}
		return runVisible(dry, flatpak, append(args, name, url)...)
	}
	isURL := strings.HasPrefix(remote, "http://") || strings.HasPrefix(remote, "https://")
	switch {
	case url != "":
		if have, ok := remotes[remote]; ok && have != url {
			ui.Opoo("Remote '%s' exists with different URL (%s), using existing", remote, have)
		} else if !ok && !addRemote(remote, url) {
			return false
		}
	case isURL && strings.HasSuffix(remote, ".flatpakref"):
		return runVisible(dry, flatpak, "install", "-y", "--system", remote)
	case isURL:
		single := e.Name + "-origin"
		if have, ok := remotes[single]; ok && have != remote {
			if !runVisible(dry, flatpak, "remote-delete", "--system", "--force", single) {
				return false
			}
			delete(remotes, single)
		}
		if _, ok := remotes[single]; !ok && !addRemote(single, remote) {
			return false
		}
		remote = single
	}
	return runVisible(dry, flatpak, "install", "-y", "--system", remote, e.Name)
}

func installKrewPlugin(e brewfile.BrewfileEntry, dry bool) bool {
	krew, err := exec.LookPath("kubectl-krew")
	if err != nil {
		// as Homebrew does, install the package manager first
		fmt.Println("Installing krew. It is not currently installed.")
		if dry {
			return true
		}
		if code := mise.RunMise(append(append([]string{"bootstrap", "packages", "use"}, mise.ScopeArgs()...), "brew:krew")...); code != 0 {
			ui.Onoe("Unable to install %s krew plugin. krew installation failed.", e.Name)
			return false
		}
		if krew, err = exec.LookPath("kubectl-krew"); err != nil {
			ui.Onoe("Unable to install %s krew plugin. krew installation failed.", e.Name)
			return false
		}
	}
	installed := false
	for _, l := range strings.Split(commandOutput(krew, "list"), "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == e.Name {
			installed = true
		}
	}
	verb := "install"
	if installed {
		verb = "upgrade"
	}
	return runVisible(dry, krew, verb, e.Name)
}

// isWSL is Homebrew's OS.wsl?.
func isWSL() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if os.Getenv("WSL_DISTRO_NAME") != "" {
		return true
	}
	b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return bytes.Contains(bytes.ToLower(b), []byte("microsoft"))
}

func installWinget(e brewfile.BrewfileEntry, dry bool) bool {
	winget := ""
	if isWSL() {
		winget, _ = exec.LookPath("winget.exe")
	}
	if winget == "" {
		ui.Onoe("Unable to install %s WinGet package. winget.exe is not installed.", e.Name)
		return false
	}
	id, source := e.OptString("id"), e.OptString("source")
	verb := "install"
	if exec.Command(winget, "list", "--id", id, "--exact", "--source", source, "--accept-source-agreements", "--disable-interactivity").Run() == nil {
		verb = "upgrade"
	}
	return runVisible(dry, winget, verb, "--id", id, "--exact", "--source", source,
		"--accept-source-agreements", "--accept-package-agreements", "--disable-interactivity")
}
