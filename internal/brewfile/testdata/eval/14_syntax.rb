=begin
block comment with brew "nope"
=end
brew "multi",
     link: false,
     restart_service: :always
brew "args", args: [
  "with-foo",
  "with-bar",
]
cask "trailing", args: {
  appdir: "~/Apps",
}
names = %w[z y x]
  .map(&:upcase)
  .sort
names.each { |n| brew n }
brew "then" if true
if true then brew "oneline" end
unless false
  brew "unless-body"
else
  brew "unless-else"
end
v = if OS.mac? then "m" else "l" end
brew "ifexpr-#{v}"
brew "safe-#{nil&.length.inspect}"
brew "q-sym" if :"quoted sym" == "quoted sym".to_sym
brew %i[a b].map(&:to_s).join
brew "cont" \
  "inued"
w = 0
begin
  w += 1
end while w < 3
brew "dowhile#{w}"
def finder(list)
  list.each { |x| return x if x.start_with?("k") }
  nil
end
brew finder(%w[a kb kc])
brew "nested-#{[1, [2, 3]].map { |x| x.is_a?(Array) ? x.sum : x }.inspect}"
brew("p-#{%w[a b].each_slice(1).to_a.length}")
brew 'semi'; brew 'colon'
x = [1, 2, 3]
  .select(&:odd?) # comment between chain links
  .map { |n| n * 10 }
brew x.join("-")
brew "neg#{-5.abs}"
brew "kw", **{ link: true }
brew "label-str", "restart_service": :changed
brew "last"
__END__
brew "after-end"
