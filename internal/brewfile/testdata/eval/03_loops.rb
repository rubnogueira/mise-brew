%w[jq wget curl].each { |f| brew f }
%w[a b].each do |name|
  brew "#{name}-tool", link: true
end
["x", "y"].each_with_index { |n, i| brew "#{n}#{i}" }
{ "fx" => :changed, "fy" => :always }.each do |name, mode|
  brew name, restart_service: mode
end
tools = %i[one two three]
tools.map(&:to_s).select { |t| t.length == 3 }.each { |t| cask t }
3.times { |i| brew "t#{i}" }
(1..2).each { |i| brew "r#{i}" }
for x in ["f1", "f2"] do brew x end
list = []
list << "l1"
list.push("l2", "l3")
list += ["l4"]
list.uniq.sort.reverse.each { |l| brew l }
