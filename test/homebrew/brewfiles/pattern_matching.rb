config = { os: "mac", arch: "arm64", apps: ["firefox", "iterm2"], extra: { gpu: true } }

case config
in { os: "linux" }
  brew "linux"
in { os: "mac", arch: "arm64" | "aarch64" => arch, apps: [first, *rest] }
  brew "mac-#{arch}-#{first}-#{rest.size}"
end

case config
in { extra: { gpu: true } } then brew "gpu"
end

case [1, [2, 3]]
in [Integer => a, [b, *]] if a < b
  brew "arr-#{a}-#{b}"
end

case 5
in 0..3 then brew "low"
in 4.. then brew "high"
end

case "jq"
in String => s unless s.empty?
  brew s
end

expected = "wget"
case "wget"
in ^expected then brew "pinned"
end

case { name: "x", link: true }
in { name: String => name, **rest }
  brew name, **rest
end

case { a: 1 }
in { a: Integer, **nil } then brew "exact"
end

Pkg = Struct.new(:name, :kind)
case Pkg.new("htop", :brew)
in [name, :brew] then brew name
end
case Pkg.new("vlc", :cask)
in { name:, kind: :cask } then cask name
end
case Pkg.new("z", :brew)
in Pkg(name:) then brew "const-#{name}"
end

case [:a, nil]
in [Symbol, nil] then brew "nil-ok"
end

case %w[x y]
in "x", "y" then brew "bare-array"
end

case 42
in Float | Integer => n then brew "num-#{n}"
end

case :none
in :some then brew "never"
else brew "else-branch"
end
