# frozen_string_literal: true

# Every Brewfile in MISEBREW_HB_BREWFILES (colon-separated directories) must
# evaluate to the same entries, options and cask_args, or raise the same
# error, with Homebrew's Bundle::Dsl and with mise-brew's Go evaluator.
#
# A first-line comment `# oracle: macos` or `# oracle: linux` limits a
# Brewfile to that platform; `# oracle: skip (reason)` documents a deliberate
# difference and only checks that mise-brew evaluates it.

files = ENV.fetch("MISEBREW_HB_BREWFILES").split(":").flat_map { Dir[File.join(it, "*.rb")] }.sort

# Homebrew evaluates a Brewfile with instance_eval, so classes it defines live
# in the Dsl object's singleton class and are named `#<Class:0x...>::Foo`: an
# address no other run reproduces. mise-brew names them `Foo`.
def without_singleton_prefix(value)
  case value
  when String then value.gsub(/#<Class:0x\h+>::/i, "")
  when Array then value.map { without_singleton_prefix(it) }
  when Hash then value.to_h { |k, v| [without_singleton_prefix(k), without_singleton_prefix(v)] }
  else value
  end
end

def homebrew_result(file) = without_singleton_prefix(raw_homebrew_result(file))

def raw_homebrew_result(file)
  out = $stdout
  err = $stderr
  $stdout = $stderr = StringIO.new
  dsl = Homebrew::Bundle::Dsl.new(Pathname(file))
  { entries: dsl.entries.map { [it.type, it.name, it.options] }, cask_arguments: dsl.cask_arguments }
rescue RuntimeError => e
  { error: e.message.lines.first.chomp }
ensure
  $stdout = out
  $stderr = err
end

def misebrew_result(file)
  reply = MisebrewShim.call(op: "dsl", src: File.read(file), path: file)
  return { unsupported: reply["unsupported"] } if reply["unsupported"]
  return { error: "Invalid Brewfile: #{reply["error"]["message"]}" } if reply["error"]

  result = {
    entries:        Array(reply["entries"]).map do |e|
      [e["type"].to_sym, MisebrewShim.decode(e["name"]), MisebrewShim.decode(e["options"])]
    end,
    cask_arguments: MisebrewShim.decode(reply["cask_arguments"]),
  }
  result[:incomplete] = true if reply["incomplete"]
  result
end

RSpec.describe "Homebrew::Bundle::Dsl vs mise-brew (#{ENV.fetch("MISEBREW_HB_PLATFORM")})" do
  files.each do |file|
    only = File.foreach(file).first.to_s[/\A# oracle: (\w+)/, 1]
    if only == "skip"
      it "evaluates #{File.basename(file)} (a mise-brew extension)" do
        expect(misebrew_result(file).keys).to eq([:entries, :cask_arguments])
      end
      next
    end
    next if only && only != PLATFORM_OS

    it "evaluates #{File.basename(file)} like Homebrew" do
      expect(misebrew_result(file)).to eq(homebrew_result(file))
    end
  end
end
