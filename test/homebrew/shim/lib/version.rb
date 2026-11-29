# frozen_string_literal: true

# Version backed by mise-brew's version.Compare. mise-brew only compares
# versions (to find outdated formulae and the newest keg), so everything else
# Homebrew's Version does (tokens, major/minor, URL detection, NULL) is
# reported as not implemented.
class Version
  include Comparable

  # Placeholders so the spec file loads; using them marks the example pending.
  class Token
    def self.method_missing(name, *) = MisebrewShim.na!("Version::Token.#{name}")
    def self.respond_to_missing?(*) = false
  end

  def self.const_missing(name) = MisebrewShim.na!("Version::#{name}")

  # Version.parse / Version.detect: version.Parse / version.Detect. A spec
  # with no version is Version::NULL.
  def self.parse(spec, detected_from_url: false)
    op = detected_from_url ? "version_detect" : "version_parse"
    from_go(MisebrewShim.call(op:, a: spec.to_s, b: "")["result"])
  end

  def self.detect(url, tag: nil)
    from_go(MisebrewShim.call(op: "version_detect", a: url.to_s, b: tag.to_s)["result"])
  end

  def self.from_go(result)
    return NULL if result.empty?

    v = new(result)
    v.instance_variable_set(:@detected, true)
    v
  end
  def self.method_missing(name, *) = MisebrewShim.na!("Version.#{name}")
  def self.respond_to_missing?(*) = false

  def null? = @version.nil?
  def detected_from_url? = @detected || false

  def initialize(val, **kwargs)
    MisebrewShim.na!("Version.new(detected_from_url:)") unless kwargs.empty?
    MisebrewShim.na!("Version.new(#{val.inspect})") unless val.is_a?(String) && !val.empty?

    @version = val
  end

  def to_s = @version.to_s
  def to_str = @version
  def inspect = "#<Version #{@version.inspect}>"

  def <=>(other)
    MisebrewShim.na!("Version::NULL comparison") if null? || (other.is_a?(Version) && other.null?)
    other = Version.new(other) if other.is_a?(String) && !other.empty?
    MisebrewShim.na!("Version <=> #{other.class}") unless other.is_a?(Version)

    MisebrewShim.call(op: "version_cmp", a: to_s, b: other.to_s)["result"]
  end

  def compare(comparator, other)
    case comparator
    when ">=" then self >= other
    when ">" then self > other
    when "<" then self < other
    when "<=" then self <= other
    when "==" then self == other
    when "!=" then self != other
    else MisebrewShim.na!("Version#compare(#{comparator.inspect})")
    end
  end

  # Homebrew API mise-brew has no equivalent of (matchers like be_head ask
  # respond_to? first, so every method "exists").
  def method_missing(name, *) = MisebrewShim.na!("Version##{name}")
  def respond_to_missing?(*) = true
  def eql?(*) = MisebrewShim.na!("Version#eql?")
  def hash = MisebrewShim.na!("Version#hash")
end

# Version::NULL, the result of a failed detection. mise-brew has no NULL
# version beyond "detection found nothing", so the rest of its API is not
# implemented.
null = Version.allocate
%i[to_s to_str to_json to_f inspect respond_to?].each do |m|
  null.define_singleton_method(m) { |*| MisebrewShim.na!("Version::NULL##{m}") }
end
Version.const_set(:NULL, null.freeze)
