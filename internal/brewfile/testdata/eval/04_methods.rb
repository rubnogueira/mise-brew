def mac_cask(name, **opts)
  cask name, **opts if OS.mac?
end

def tools(*names, link: true)
  names.each { |n| brew n, link: link }
end

def maybe(name)
  return if name.empty?
  brew name
end

mac_cask "iterm2", greedy: true
tools "a", "b", link: false
tools "c"
maybe ""
maybe "d"
CORE = %w[git gh].freeze
CORE.each { |c| brew c }
@extra = "e1"
brew @extra
$glob = "g1"
brew $glob
