Pkg = Struct.new(:name, :link) do
  def options = link ? { link: true } : {}
  def to_s = "pkg-#{name}"
end

pkgs = [Pkg.new("jq", true), Pkg.new("wget"), Pkg.new("curl", false)]
pkgs.each { |p| brew p.name, **p.options }
brew pkgs.first.to_s
brew "eq" if Pkg.new("a", 1) == Pkg.new("a", 1)
brew "members-#{Pkg.members.join("-")}"
brew "h-#{pkgs.first.to_h.keys.join("-")}"

Opt = Struct.new(:id, :greedy, keyword_init: true)
o = Opt.new(id: "firefox", greedy: true)
cask o.id, greedy: o.greedy

Point = Data.define(:x, :y)
pt = Point.new(x: 1, y: 2)
brew "point-#{pt.x + pt.y}"

class Shelf
  include Enumerable
  def initialize(*items) = @items = items
  def each(&) = @items.each(&)
end
Shelf.new("b-tool", "a-tool").sort.each { |t| brew t }
brew "count-#{Shelf.new(1, 2, 3).count}"
brew "found-#{Shelf.new("x", "yy").find { |s| s.size == 2 }}"
