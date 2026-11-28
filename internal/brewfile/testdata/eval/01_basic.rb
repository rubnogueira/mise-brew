# frozen_string_literal: true
tap "homebrew/bundle"
tap "acme/tools", "https://example.com/acme/tools.git"
brew "jq"
brew("wget") # parens
brew "postgresql@17", restart_service: :changed, link: false, conflicts_with: ["postgresql@16"]
brew 'mysql', args: ["with-foo"], start_service: true
cask "firefox", args: { appdir: "/Applications/Web", require_sha: true }
cask "x", greedy: true
mas "Xcode", id: 497799835
vscode "golang.go"
cargo "ripgrep"
go "github.com/x/y"
npm "prettier"
uv "ruff"
flatpak "org.gimp.GIMP", remote: "flathub"
cask_args appdir: "~/Applications", require_sha: true
