tap "Homebrew/homebrew-Cask"
tap "user.name/homebrew-repo.name", trusted: true
tap "thirdparty/tap", "https://example.com/t.git", trusted: true
brew "Homebrew/homebrew/Foo"
brew "user/homebrew-repo/bar"
brew "user/my-homebrew-repo/baz"
cask_args appdir: "/global-apps"
cask_args require_sha: true
cask "homebrew/cask-versions/adoptopenjdk8"
cask_args appdir: "~/my-apps"
cask "firefox", args: { appdir: "~/my-apps/Applications" }, greedy: true
mas "1Password", id: 443987910
flatpak "org.gnome.Calculator"
flatpak "com.custom.App", remote: "custom-repo", url: "https://example.com/repo"
uv "mkdocs", with: [" mkdocs-material<10 ", "", "a", "a"]
uv "ruff", source: " git+https://github.com/astral-sh/ruff.git "
uv "x", { with: ["b"] }, source: "git+https://example.com/x"
cargo "ripgrep", source: "https://github.com/BurntSushi/ripgrep#frag"
cargo "y", source: "https://github.com/a/y?branch=main"
winget "PowerToys", id: "XP89DCGQ3K6VLD", source: "msstore"
winget "Git.Git"
krew "ctx"
vscode "GitHub.codespaces"
go "github.com/charmbracelet/crush"
npm "prettier"
