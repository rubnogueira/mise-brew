require "json"

%w[a-tool b-tool].each(&method(:brew))
def wrap(...) = brew(...)
wrap "fwd", link: true
def anon(*, **, &) = brew(*, **, &)
anon "anon", restart_service: :changed
[["c1", { greedy: true }], ["c2", {}]].each_with_index { |(name, opts), i| cask name, **opts if i < 5 }
{ "x" => [1, 2] }.each { |k, (first, *rest)| brew "#{k}-#{first}-#{rest.size}" }

config = JSON.parse('{"brews": ["jq", "wget"], "casks": {"firefox": {"greedy": true}}, "n": 1.5, "nil": null}')
config["brews"].each { |b| brew b }
config["casks"].each { |c, o| cask c, greedy: o["greedy"] }
sym = JSON.parse('{"a": {"b": [true, false]}}', symbolize_names: true)
brew "sym-#{sym[:a][:b].size}"
brew "gen-#{JSON.generate({ "a" => [1, nil, "x<y"] }).size}"
brew "to-json-#{%w[a b].to_json}"
brew "pretty-#{JSON.pretty_generate({ "k" => [1] }).lines.size}"
begin
  JSON.parse("{nope")
rescue JSON::ParserError
  brew "bad-json"
end
