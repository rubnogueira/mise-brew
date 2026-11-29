# frozen_string_literal: true

# Homebrew's own Utils::AST (FormulaAST, CaskAST) applied to every formula and
# cask given, with the edits `brew bump-formula-pr`, `bump-cask-pr` and
# `bump-python-resources-pr` make. ast_conformance_test.go makes the same
# edits with mise-brew's editor and compares the results.
#
#   ruby reference.rb BREW_CHECKOUT FORMULA_LIST CASK_LIST > reference.json

require "json"
require "prism"
require "sorbet-runtime"
require "rubocop-ast"

class Module
  include T::Sig
end
HOMEBREW_REQUIRED_RUBY_VERSION = "3.4"
class Version
  def initialize(s) = @s = s.to_s
  def major_minor = Version.new(@s.split(".").first(2).join("."))
  def to_f = @s.to_f
  def to_s = @s
end
module OnSystem
  ARCH_OPTIONS = [:intel, :arm].freeze
  BASE_OS_OPTIONS = [:macos, :linux].freeze
end
class MacOSVersion
  SYMBOLS = { tahoe: "26", sequoia: "15", sonoma: "14", ventura: "13", monterey: "12", big_sur: "11",
              catalina: "10.15", mojave: "10.14", high_sierra: "10.13", sierra: "10.12", el_capitan: "10.11" }.freeze
end
class URL
  def self.automatic_mirror(_) = nil
end
class Object
  def present? = !blank?
  def blank? = respond_to?(:empty?) ? empty? : !self
end
class NilClass
  def blank? = true
end

brew, formula_list, cask_list = ARGV
lib = "#{brew}/Library/Homebrew"
eval(File.read("#{lib}/ast_constants.rb").sub(/^require .*$/, ""), binding, "ast_constants.rb") # rubocop:disable Security/Eval
eval(File.read("#{lib}/utils/ast.rb").gsub(/^require .*$/, ""), binding, "ast.rb") # rubocop:disable Security/Eval

enc = ->(v) { v.is_a?(Symbol) ? ":#{v}" : v }
dec = ->(v) { v&.start_with?(":") ? v[1..].to_sym : v }
try = lambda do |errors, &block|
  block.call
rescue => e
  errors << e.message
end
valid = ->(src) { Prism.parse(src).success? }

formulae = File.readlines(formula_list, chomp: true).to_h do |path|
  src = File.read(path)
  r = {}

  a = Utils::AST::FormulaAST.new(src)
  errors = []
  try.call(errors) { a.remove_stanza(:revision) }
  try.call(errors) { a.remove_stable_stanzas(:mirror) }
  try.call(errors) { a.replace_stable_stanza_value(:url, "https://example.com/new-1.0.tar.gz") }
  try.call(errors) { a.replace_stable_stanza_value(:sha256, "ab" * 32) }
  try.call(errors) { a.replace_stable_stanza_hash_value(:url, :tag, "v9.9") }
  try.call(errors) { a.replace_stable_stanza_hash_value(:url, :revision, "f" * 40) }
  try.call(errors) { a.add_stable_stanzas_after(:url, [[:mirror, 'mirror "https://m.example/x"']]) }
  try.call(errors) { a.replace_stable_stanza_value(:version, "9.9") } if (r["version"] = a.stable_stanza?(:version))
  r["stable"] = a.process
  r["stable_errors"] = errors
  r["patch"] = a.contains_call?(:patch)

  if (name = src[/^\s*resource "([^"]+)" do/, 1])
    b = Utils::AST::FormulaAST.new(src)
    errors = []
    old_url = src[/resource "#{Regexp.escape(name)}" do\n\s+url "([^"]+)"/, 1]
    old_sha = src[/resource "#{Regexp.escape(name)}" do\n\s+url "[^"]+"\n\s+(?:mirror "[^"]+"\n\s+)*sha256 "([^"]+)"/, 1]
    try.call(errors) { b.replace_resource_stanza_value(name, :url, "https://example.com/r-2.0.tar.gz", old_value: old_url) }
    try.call(errors) { b.replace_resource_stanza_value(name, :sha256, "cd" * 32, old_value: old_sha) }
    try.call(errors) { b.replace_resource_stanza_hash_value(name, :url, :tag, "v2") }
    has = begin
      b.resource_stanza?(name, :version)
    rescue => e
      errors << e.message
      nil
    end
    unless has
      try.call(errors) { b.add_stanzas_after(:sha256, [[:version, 'version "2.0"']], parent: b.resource(name)) }
    end
    r["resource"] = { "name" => name, "old_url" => old_url, "old_sha" => old_sha, "text" => b.process }
  end

  c = Utils::AST::FormulaAST.new(src)
  if (rev = src[/^  revision (\d+)/, 1])
    c.replace_stanza(:revision, rev.to_i + 1)
  else
    c.add_stanza(:revision, 1)
  end
  r["revision"] = c.process
  r["revision_valid"] = valid.call(r["revision"])
  [path, r]
end

casks = File.readlines(cask_list, chomp: true).to_h do |path|
  src = File.read(path)
  a = Utils::AST::CaskAST.new(src)
  r = {}
  r["root_version"] = rv = enc.call(a.first_stanza_value(:version, within: :root))
  r["first_version"] = fv = enc.call(a.first_stanza_value(:version))
  r["first_sha"] = fs = enc.call(a.first_stanza_value(:sha256))
  r["arm_v"] = a.stanza?(:version, within: :on_arm)
  r["intel_any_sha"] = a.stanza_anywhere?(:sha256, within: :on_intel)
  r["mac_any_v"] = a.stanza_anywhere?(:version, within: :on_macos)
  errors = []
  try.call(errors) { a.replace_first_stanza_value(:url, "https://example.com/x.dmg") }
  r["n_version"] = fv ? a.replace_stanza_value(:version, dec.call(fv), "9.9") : nil
  r["n_sha"] = fs && !fs.start_with?(":") ? a.replace_stanza_value(:sha256, fs, "ab" * 32) : nil
  r["edited"] = a.process
  r["errors"] = errors
  b = Utils::AST::CaskAST.new(src)
  b.replace_root_stanza_with_arch_blocks(:version, dec.call(rv)) if rv
  r["split"] = b.process
  [path, r]
end

puts JSON.generate({ "formulae" => formulae, "casks" => casks })
