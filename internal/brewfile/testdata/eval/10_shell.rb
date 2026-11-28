host = `echo myhost`.strip
brew "host-#{host}"
brew "status-#{$?.success?}"
brew "sys" if system("true")
brew "nosys" if system("false")
out = `printf 'a\nb\n'`.split("\n")
out.each { |o| brew "sh-#{o}" }
