brew "big" if OS.mac? && MacOS.version >= :big_sur
brew "linuxy" unless OS.mac?
brew "lt" if Gem::Version.new("1.2.3") < Gem::Version.new("1.10")
