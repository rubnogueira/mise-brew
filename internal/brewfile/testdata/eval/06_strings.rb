name = "Hello World"
brew name.downcase.tr(" ", "-")
brew name.split.map(&:upcase).join("_")
brew "a,b,,c".split(",").reject(&:empty?).join("+")
brew format("%s-%03d", "fmt", 7)
brew "%s:%s" % ["p", "q"]
brew "  pad  ".strip
brew "x" * 3
brew "foo.rb".sub(/\.rb\z/, "")
brew "a-b-c".gsub("-", "_")
brew "ver-1.2.3".gsub(/(\d+)/) { |d| (d.to_i + 1).to_s }
brew "abc"[1..]
brew "hello"[0, 2]
brew 'single #{not} interp'
brew "esc\ttab".length.to_s
brew :sym.to_s
brew "#{1 + 2}#{[1, 2].sum}"
s = "base"
s += "-plus"
brew s
heredoc = <<~EOS
  line1
  line2
EOS
heredoc.lines.map(&:chomp).each { |l| brew l }
