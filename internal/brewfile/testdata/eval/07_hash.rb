opts = { link: false }
brew "h1", **opts
brew "h2", opts.merge(restart_service: true)
casks = { "c1" => { greedy: true }, "c2" => {} }
casks.each { |n, o| cask n, **o }
h = Hash.new(0)
h[:a] += 1
h[:a] += 1
brew "count-#{h[:a]}"
cfg = { "tools" => ["t1", "t2"], "nested" => { "deep" => "d1" } }
cfg["tools"].each { |t| brew t }
brew cfg.dig("nested", "deep")
brew cfg.fetch("missing", "fallback")
brew cfg.key?("tools").to_s
brew cfg.keys.sort.join(",")
brew "x", args: { "string-key" => 1, sym: [:a, "b", 2.5, nil, true] }
