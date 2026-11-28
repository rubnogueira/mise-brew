if OS.mac?
  brew "mac-only"
elsif OS.linux?
  brew "linux-only"
else
  brew "other"
end
brew "arm" if Hardware::CPU.arm?
brew "intel" unless Hardware::CPU.arm?
cask "c1" if OS.mac? && Hardware::CPU.arm?
brew "c2" if OS.linux? || ENV["NOPE_NOT_SET"]
brew "c3" unless ENV.fetch("NOPE_NOT_SET", nil)
brew "c4" if ENV.key?("HOME")
brew "c5" if ENV["HOME"].start_with?("/")
brew "c6" if !ENV["NOPE"].nil? or true
brew "c7" if RUBY_PLATFORM.include?("linux")
brew "c8" if not OS.mac?
work = ENV["USER"] == "nobody-xyz"
brew(work ? "work-tool" : "home-tool")
brew "tern-#{OS.mac? ? 'mac' : 'linux'}"
