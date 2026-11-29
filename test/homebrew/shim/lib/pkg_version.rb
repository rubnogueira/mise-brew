# frozen_string_literal: true

require "version"

# PkgVersion backed by mise-brew's version.SplitRevision and version.Compare
# (version.CompareVersions is Compare followed by the revision).
class PkgVersion
  include Comparable

  attr_reader :version, :revision

  def self.parse(path)
    reply = MisebrewShim.call(op: "pkg_version_parse", a: path.to_s)
    new(Version.new(reply["version"]), reply["revision"])
  end

  def self.method_missing(name, *) = MisebrewShim.na!("PkgVersion.#{name}")
  def self.respond_to_missing?(*) = false

  def initialize(version, revision)
    @version = version
    @revision = revision
  end

  def to_s = revision.positive? ? "#{version}_#{revision}" : version.to_s

  def <=>(other)
    MisebrewShim.na!("PkgVersion <=> #{other.class}") unless other.is_a?(PkgVersion)

    (version <=> other.version).nonzero? || revision <=> other.revision
  end

  # Homebrew API mise-brew has no equivalent of (matchers like be_head ask
  # respond_to? first, so every method "exists").
  def method_missing(name, *) = MisebrewShim.na!("PkgVersion##{name}")
  def respond_to_missing?(*) = true
  def eql?(*) = MisebrewShim.na!("PkgVersion#eql?")
  def hash = MisebrewShim.na!("PkgVersion#hash")
end
