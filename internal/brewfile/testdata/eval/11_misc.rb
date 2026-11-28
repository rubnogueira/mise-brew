brew "lam" if ->(x) { x > 1 }.call(2)
sq = lambda { |x| x * x }
brew "sq#{sq.(3)}"
pr = proc { |a, b| "#{a}#{b}" }
brew pr.call("p", "q")
arr = [[1, "one"], [2, "two"]]
arr.each { |num, word| brew "#{word}#{num}" }
arr.to_h.each_pair { |k, v| brew "#{v}-#{k}" }
brew [3, 1, 2].sort.inspect
brew [1, nil, 2].compact.size.to_s
brew [[1, [2]], 3].flatten.inspect
brew %w[b a c].min
brew [1, 2, 3].inject(:+).to_s
brew [1, 2, 3].reduce(10) { |a, b| a + b }.to_s
brew (1..10).select(&:even?).inspect
brew [1, 2, 3, 4].partition(&:odd?).inspect
brew({a: 1}.inspect)
brew nil.to_a.inspect
brew [1, 2].frozen?.to_s
x = nil
x ||= "orx"
brew x
y = "set"
y &&= y + "!"
brew y
a, b = "ma", "mb"
brew a
brew b
i = 0
while i < 3
  i += 1
  next if i == 2
  brew "w#{i}"
end
until i >= 5 do i += 1 end
brew "until#{i}"
[1, 2, 3].each do |n|
  break if n == 3
  brew "br#{n}"
end
brew "neg#{-5.abs}#{10 / 3}#{-7 / 2}#{-7 % 3}#{2**10}"
brew 1.5.round.to_s
brew "%.2f" % 3.14159
