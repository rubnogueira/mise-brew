case RUBY_PLATFORM
when /darwin/
  brew "darwin"
when /linux/
  brew "linux"
end
kind = :server
case kind
when :desktop, :laptop then cask "slack"
when :server
  brew "htop"
else
  brew "none"
end
case 5
when 1..3 then brew "low"
when 4..6 then brew "mid"
end
case "x"
when String then brew "is-string"
end
v = case
    when false then "no"
    else "yes"
    end
brew "case-#{v}"
