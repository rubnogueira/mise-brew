opts = { link: :overwrite }
brew "a", opts
brew "b", **opts, restart_service: :changed
%w[c d].each { |n| brew n, args: ["with-#{n}"] }
casks = { "e" => true, "f" => false }
casks.each { |name, greedy| cask name, greedy: greedy }
shared = { args: { appdir: "/x" } }
cask "g", shared
cask "h", shared
def maybe(name, **kw) = brew(name, **kw)
maybe "i", link: false
[["j", 1], ["k", 2]].to_h.each_pair { |n, i| mas n, id: i }
