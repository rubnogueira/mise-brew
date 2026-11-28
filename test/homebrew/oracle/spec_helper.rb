# frozen_string_literal: true

# Loads Homebrew's real Bundle::Dsl (Library/Homebrew/bundle/dsl.rb and the
# extensions' `entry` methods) from the checkout in MISEBREW_HB_BREW, so a
# Brewfile can be evaluated by Homebrew's own code and by mise-brew's and the
# results compared. Only what a Brewfile can reach is stubbed: the platform
# (OS, Hardware::CPU, MacOS), as MISEBREW_HB_PLATFORM says, and the parts of
# Homebrew the extension files load but entry evaluation never uses.

require "rspec"
require "sorbet-runtime"
require "pathname"
require "stringio"
require_relative "../shim/misebrew"

# Homebrew runs without runtime type checks unless HOMEBREW_SORBET_RUNTIME is set.
T::Configuration.default_checked_level = :never
class Module
  include T::Sig
end

PLATFORM_OS, PLATFORM_ARCH, PLATFORM_MACOS = ENV.fetch("MISEBREW_HB_PLATFORM").split("-", 3)
LIBRARY = Pathname(ENV.fetch("MISEBREW_HB_BREW")) / "Library/Homebrew"
HOMEBREW_LIBRARY = LIBRARY.parent
HOMEBREW_LIBRARY_PATH = LIBRARY
ORIGINAL_PATHS = ENV.fetch("PATH").split(File::PATH_SEPARATOR).map { Pathname(it) }
$LOAD_PATH.unshift(File.join(__dir__, "stubs"))
$LOAD_PATH.push(LIBRARY.to_s)

require "extend/blank"
require "extend/enumerable"
require "package_constants"
require "tap_constants"
require "version"
require "macos_version"

module OS
  def self.mac? = PLATFORM_OS == "macos"
  def self.linux? = PLATFORM_OS == "linux"
  def self.wsl? = false

  module Mac
    def self.version = MacOSVersion.new(PLATFORM_MACOS)
  end
end
MacOS = OS::Mac if OS.mac?

# The Ruby a Brewfile sees on that platform (Homebrew's portable Ruby).
Object.send(:remove_const, :RUBY_PLATFORM)
RUBY_PLATFORM = if OS.mac?
  kernel = { "26" => "25", "15" => "24", "14" => "23", "13" => "22" }.fetch(PLATFORM_MACOS.split(".").first)
  "#{PLATFORM_ARCH}-darwin#{kernel}"
else
  "#{PLATFORM_ARCH.sub("arm64", "aarch64")}-linux"
end.freeze

module Hardware
  module CPU
    def self.arm? = PLATFORM_ARCH == "arm64"
    def self.intel? = PLATFORM_ARCH == "x86_64"
    def self.arch = PLATFORM_ARCH.to_sym
    def self.is_64_bit? = true
  end
end

module Utils
  module Output
    module Mixin; end
  end

  # Utils.name_from_full_name (Library/Homebrew/utils.rb)
  def self.name_from_full_name(full_name)
    _, _, name = full_name.split("/", 3)
    name || full_name
  end
end

require "bundle/dsl"
require "bundle/extensions"
