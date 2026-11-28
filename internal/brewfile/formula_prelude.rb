# Homebrew's Formula DSL, run by mise-brew's own Ruby interpreter (no Ruby is
# involved). It follows Library/Homebrew/formula.rb, software_spec.rb,
# dependency_collector.rb, service.rb and friends closely enough that
# Formula.to_api_hash matches the formula JSON Homebrew publishes
# (test/homebrew compares every homebrew-core formula). The constants
# MISEBREW_* are set by formula.go before this file runs.

HOMEBREW_PREFIX_PLACEHOLDER = "$HOMEBREW_PREFIX"
HOMEBREW_CELLAR_PLACEHOLDER = "$HOMEBREW_CELLAR"
HOMEBREW_HOME_PLACEHOLDER = "$HOME"

class Pathname
  attr_reader :path

  def initialize(path) = @path = path.to_s
  def to_s = @path
  def to_str = @path
  def to_path = @path
  def inspect = "#<Pathname:#{@path}>"
  def ==(other) = other.respond_to?(:to_str) && @path == other.to_str
  def eql?(other) = self == other
  def hash = @path.hash
  def <=>(other) = @path <=> other.to_s

  def /(other) = join(other)

  def +(other)
    other = other.to_s
    return Pathname.new(other) if other.start_with?("/")

    Pathname.new(@path.end_with?("/") ? "#{@path}#{other}" : "#{@path}/#{other}")
  end

  def join(*parts) = parts.reduce(self) { |p, part| p + part.to_s }
  def basename(suffix = nil) = Pathname.new(suffix ? File.basename(@path, suffix) : File.basename(@path))
  def dirname = Pathname.new(File.dirname(@path))
  def parent = dirname
  def extname = __misebrew_extname(@path)
  def stem = File.basename(@path, extname)
  def sub(*args) = Pathname.new(@path.sub(*args))
  def absolute? = @path.start_with?("/")
  def relative? = !absolute?
  def exist? = File.exist?(@path)
  def directory? = File.directory?(@path)
  def file? = File.file?(@path)
  def symlink? = File.symlink?(@path)
  def read = File.read(@path)
  def start_with?(*prefixes) = @path.start_with?(*prefixes)
  def end_with?(*suffixes) = @path.end_with?(*suffixes)
  def include?(s) = @path.include?(s)
  def to_json(*) = @path.to_json
  def method_missing(name, *args, &) = @path.send(name, *args, &)
end

def Pathname(path) = Pathname.new(path)

HOMEBREW_PREFIX = Pathname.new(MISEBREW_PREFIX)
HOMEBREW_CELLAR = Pathname.new(MISEBREW_CELLAR)
HOMEBREW_REPOSITORY = Pathname.new(MISEBREW_REPOSITORY)
HOMEBREW_LIBRARY = HOMEBREW_REPOSITORY / "Library"
HOMEBREW_CACHE = Pathname.new(MISEBREW_CACHE)
HOMEBREW_LOGS = Pathname.new(MISEBREW_CACHE) / "Logs"
HOMEBREW_TEMP = Pathname.new(MISEBREW_HOST_OS == "macos" ? "/private/tmp" : "/tmp")
HOMEBREW_DEFAULT_PREFIX = MISEBREW_DEFAULT_PREFIX
HOMEBREW_VERSION = "5.1.15"

class Version
  include Comparable

  def self.create(val) = new(val)
  def self.parse(spec) = Version.new(__misebrew_version_detect(spec.to_s, nil))

  def self.detect(url, tag: nil)
    v = __misebrew_version_detect(url.to_s, tag)
    v.empty? ? nil : Version.new(v)
  end

  def initialize(val)
    raise ArgumentError, "Version must not be empty" if val.to_s.empty?

    @version = val.to_s
  end

  def to_s = @version
  def to_str = @version
  def inspect = "#<Version #{@version.inspect}>"
  def to_i = @version.to_i
  def to_f = @version.to_f
  def to_json(*) = @version.to_json
  def hash = @version.hash
  def eql?(other) = other.is_a?(Version) && (self <=> other).zero?
  def head? = @version == "HEAD" || @version.start_with?("HEAD-")
  def null? = false
  def blank? = false
  def tokens = __misebrew_version_tokens(@version).map { Version.new(it) }
  def major = tokens[0]
  def minor = tokens[1]
  def patch = tokens[2]
  def major_minor = Version.new(tokens.first(2).map(&:to_s).join("."))
  def major_minor_patch = Version.new(tokens.first(3).map(&:to_s).join("."))
  def numeric? = @version.match?(/\A\d+\z/)
  def commit = head? ? @version.delete_prefix("HEAD").delete_prefix("-") : nil

  def <=>(other)
    other = Version.new(other.to_s) if other.is_a?(String) || other.is_a?(Integer)
    return unless other.is_a?(Version)

    __misebrew_version_compare(@version, other.to_s)
  end

  def method_missing(name, *args, &) = @version.send(name, *args, &)
end

class PkgVersion
  include Comparable
  attr_reader :version, :revision

  def initialize(version, revision)
    @version = version
    @revision = revision
  end

  def self.parse(path)
    version, revision = path.to_s.split("_", 2)
    new(Version.new(version), revision.to_i)
  end

  def to_s = revision.positive? ? "#{version}_#{revision}" : version.to_s
  def to_str = to_s
  def major = version.major
  def minor = version.minor
  def major_minor = version.major_minor
  def <=>(other)
    other = PkgVersion.new(Version.new(other.to_s), 0) unless other.is_a?(PkgVersion)
    (version <=> other.version).nonzero? || revision <=> other.revision
  end
end

# a fails_with (CompilerFailure): a type, a version and whether only that
# GCC major version fails
class MisebrewCompilerFailure
  attr_reader :type, :exact_major_match

  def initialize(spec)
    if spec.is_a?(Hash)
      compiler, major = spec.first
      raise ArgumentError, "The `fails_with` hash syntax only supports GCC" if compiler != :gcc

      @type = compiler
      @version = "#{major}.999"
      @exact_major_match = true
    else
      @type = spec
      @version = "9999"
      @exact_major_match = false
    end
  end

  def version(val = nil)
    @version = val.to_s if val
    @version
  end

  def build(val = nil) = version(val)
  def cause(*) = nil
  def to_h = { "type" => @type.to_s, "version" => @version.to_s, "exact_major_match" => @exact_major_match }
end

# what the pypi_packages DSL recorded (Formula#pypi_packages_info)
class PypiPackages
  attr_reader :package_name, :extra_packages, :exclude_packages, :dependencies

  def initialize(package_name: nil, extra_packages: [], exclude_packages: [], dependencies: [])
    @package_name = package_name
    @extra_packages = extra_packages
    @exclude_packages = exclude_packages
    @dependencies = dependencies
  end
end

# --- the platform being described -------------------------------------------

MACOS_VERSIONS = {
  golden_gate: "27", tahoe: "26", sequoia: "15", sonoma: "14", ventura: "13", monterey: "12",
  big_sur: "11", catalina: "10.15", mojave: "10.14", high_sierra: "10.13", sierra: "10.12",
  el_capitan: "10.11"
}.freeze

class MacOSVersion < Version
  SYMBOLS = MACOS_VERSIONS

  def self.from_symbol(sym)
    v = SYMBOLS[sym.to_sym] or raise ArgumentError, "unknown or unsupported macOS version: #{sym.inspect}"
    new(v)
  end

  def self.kernel_major_version(version)
    version = MacOSVersion.new(version.to_s) unless version.is_a?(Version)
    major = version.major.to_i
    v = if major > 15 then major - 1 # macOS 26 runs Darwin 25
    elsif major > 10 then major + 9
    else version.minor.to_i + 4
    end
    Version.new(v.to_s)
  end

  def to_sym = SYMBOLS.key(major_minor_for_symbol)
  def major_minor_for_symbol = to_s.start_with?("10.") ? major_minor.to_s : major.to_s
  def pretty_name = to_sym.to_s.split("_").map(&:capitalize).join(" ")

  def <=>(other)
    other = MacOSVersion.from_symbol(other) if other.is_a?(Symbol)
    super
  end
end

module Misebrew
  # host: the machine evaluating (see FormulaPlatform.Host); otherwise the
  # platform the formula is described for
  def self.os(host = false) = host ? MISEBREW_HOST_OS : MISEBREW_OS
  def self.arch(host = false) = host ? MISEBREW_HOST_ARCH : MISEBREW_ARCH
  def self.macos?(host = false) = os(host) == "macos"
  def self.linux?(host = false) = os(host) == "linux"
  def self.arm?(host = false) = arch(host) == "arm64"
  def self.intel?(host = false) = arch(host) == "x86_64"
  def self.host_macos? = macos?(true)
  def self.building? = false # formula_build.rb: true
  def self.macos_version(host = false) = MacOSVersion.new(host ? MISEBREW_HOST_MACOS_VERSION : MISEBREW_MACOS_VERSION)

  # OS::Mac::CLT.latest_clang_version, by macOS version
  def self.clang_for(macos)
    case macos.to_s.split(".").first
    when "27", "26" then "2100"
    when "15" then "1700"
    when "14" then "1600"
    when "13" then "1500"
    when "12" then "1400"
    else "1300"
    end
  end

  # on_sonoma(:or_newer) and friends
  def self.macos_matches?(sym, how = nil, host = false)
    return false unless macos?(host)

    want = MacOSVersion.from_symbol(sym)
    have = macos_version(host)
    case how
    when :or_newer then have >= want
    when :or_older then have <= want
    else have.major_minor_for_symbol == want.major_minor_for_symbol
    end
  end

  # on_system :linux, macos: :sonoma_or_newer
  def self.system_matches?(*args, macos: nil, host: false)
    return true if args.include?(:linux) && linux?(host)
    return false unless macos?(host) && macos

    m = macos.to_s.match(/\A(.+?)(?:_(or_newer|or_older))?\z/)
    macos_matches?(m[1].to_sym, m[2]&.to_sym, host)
  end

  def self.today = MISEBREW_TODAY

  # SPDX.parse_license_expression: [licenses, exceptions]; symbols as ":name"
  def self.parse_license_expression(expr)
    licenses = []
    exceptions = []
    case expr
    when nil then nil
    when String then licenses << expr
    when Symbol then licenses << ":#{expr}"
    when Hash, Array
      if expr.is_a?(Hash)
        expr = expr.filter_map do |key, value|
          if key.is_a?(String)
            licenses << key
            exceptions << value[:with].to_s
            next
          end
          value
        end
      end
      expr.each do |l|
        sl, se = parse_license_expression(l)
        licenses.concat(sl)
        exceptions.concat(se)
      end
    end
    [licenses, exceptions]
  end
end

module OnSystem
  # Homebrew records that a formula, spec or resource used on_* (its API
  # only has platform variations for formulae that did)
  def misebrew_mark_on_system = @misebrew_on_system = true
  def misebrew_on_system? = @misebrew_on_system == true

  def on_macos(&) = (misebrew_mark_on_system; yield if Misebrew.macos?)
  def on_linux(&) = (misebrew_mark_on_system; yield if Misebrew.linux?)
  def on_arm(&) = (misebrew_mark_on_system; yield if Misebrew.arm?)
  def on_intel(&) = (misebrew_mark_on_system; yield if Misebrew.intel?)

  def on_system(*args, macos: nil, &)
    misebrew_mark_on_system
    yield if Misebrew.system_matches?(*args, macos:)
  end

  MACOS_VERSIONS.each_key do |sym|
    define_method(:"on_#{sym}") do |how = nil, &b|
      misebrew_mark_on_system
      b.call if Misebrew.macos_matches?(sym, how)
    end
  end

  def on_arch_conditional(arm: nil, intel: nil) = (misebrew_mark_on_system; Misebrew.arm? ? arm : intel)
  def on_system_conditional(macos: nil, linux: nil) = (misebrew_mark_on_system; Misebrew.macos? ? macos : linux)
end

# --- dependencies and requirements ------------------------------------------

class Dependency
  attr_reader :name, :tags

  def initialize(name, tags = [])
    @name = name
    @tags = tags
  end

  def build? = tags.include?(:build)
  def test? = tags.include?(:test)
  def optional? = tags.include?(:optional)
  def recommended? = tags.include?(:recommended)
  def no_linkage? = tags.include?(:no_linkage)
  def implicit? = tags.include?(:implicit)
  def uses_from_macos? = false
  def ==(other) = other.class == self.class && name == other.name && tags == other.tags
  def to_s = name
  def to_formula = FormulaReference.new(name)
  def opt_bin = to_formula.opt_bin
  def opt_prefix = to_formula.opt_prefix
end

class UsesFromMacOSDependency < Dependency
  attr_reader :bounds

  def initialize(name, tags = [], bounds: {})
    super(name, tags)
    @bounds = bounds
  end

  def uses_from_macos? = true
  def ==(other) = super && bounds == other.bounds

  def use_macos_install?
    return false unless Misebrew.macos?
    return true if bounds[:since].nil?

    Misebrew.macos_version >= MacOSVersion.from_symbol(bounds[:since])
  end
end

class Requirement
  attr_reader :tags

  def self.fatal(*) = nil
  def self.satisfy(*, &) = nil
  def self.download(val = nil) = val ? (@download = val) : @download
  def self.cask(val = nil) = val ? (@cask = val) : @cask
  def self.env(*, &) = nil
  def self.method_missing(*, &) = nil

  def initialize(tags = [])
    @tags = tags
  end

  def name
    cls = self.class.name.to_s.split("::").last
    cls.sub(/Requirement\z/, "").downcase
  end

  def version = nil
  def comparator = nil
  def cask = self.class.cask
  def download = self.class.download
  def ==(other) = other.class == self.class && name == other.name && tags == other.tags && version == other.version
end

class LinuxRequirement < Requirement
  def name = "linux"
end

class LinuxKernelRequirement < Requirement
  def name = "linuxkernel"
end

class MacOSRequirement < Requirement
  attr_reader :comparator

  def initialize(tags = [], comparator: ">=")
    @version = nil
    tags = tags.dup
    if (sym = tags.find { MACOS_VERSIONS.key?(it) })
      @version = MacOSVersion.from_symbol(sym).to_s
      tags.delete(sym)
    elsif (arr = tags.find { it.is_a?(Array) })
      @version = arr.map { MacOSVersion.from_symbol(it).to_s }
      tags.delete(arr)
    end
    @comparator = comparator
    super(tags)
  end

  def name = "macos"
  def version = @version
end

class XcodeRequirement < Requirement
  def initialize(tags = [])
    tags = tags.dup
    @version = tags.find { it.is_a?(String) && it.match?(/\A\d/) }
    tags.delete(@version) if @version
    super(tags)
  end

  def name = "xcode"
  def version = @version
end

class ArchRequirement < Requirement
  def initialize(tags = [])
    tags = tags.dup
    @arch = tags.shift
    super(tags)
  end

  def name = "arch"
  def version = @arch.to_s
end

class CodesignRequirement < Requirement
  def initialize(tags = [], identity: nil, with: nil, url: nil)
    super(tags)
  end

  def name = "codesign"
end

class DependencyCollector
  attr_reader :deps, :requirements

  def initialize
    @deps = []
    @requirements = []
  end

  def add(spec)
    case (dep = build(spec))
    when Dependency then @deps << dep unless @deps.include?(dep)
    when Requirement then @requirements << dep unless @requirements.include?(dep)
    end
    dep
  end

  def build(spec)
    return spec if spec.is_a?(Dependency) || spec.is_a?(Requirement)

    spec, tags = spec.is_a?(Hash) ? spec.first : spec
    tags = Array(tags)
    case spec
    when String then Dependency.new(spec, tags)
    when Symbol then parse_symbol_spec(spec, tags)
    when Class then spec.new(tags)
    else raise ArgumentError, "unsupported dependency #{spec.inspect}"
    end
  end

  def parse_symbol_spec(spec, tags)
    case spec
    when :arch then ArchRequirement.new(tags)
    when :linux then LinuxRequirement.new(tags)
    when :macos then MacOSRequirement.new(tags)
    when :maximum_macos then MacOSRequirement.new(tags, comparator: "<=")
    when :xcode then XcodeRequirement.new(tags)
    when :codesign then CodesignRequirement.new(tags)
    else raise ArgumentError, "Unsupported special dependency: #{spec.inspect}"
    end
  end
end

# --- specs: stable, head, resources, patches, bottles ------------------------

class Resource
  include OnSystem
  attr_reader :name, :url_value, :specs, :checksum, :patches, :mirrors

  def initialize(name = nil, &block)
    @name = name
    @specs = {}
    @patches = []
    @mirrors = []
    @patch_files = []
    instance_eval(&block) if block
  end

  def url(val = nil, specs = {}, **kw)
    return @url_value if val.nil?

    @url_value = val.to_s
    @specs = specs.merge(kw)
    @using = @specs[:using]
  end

  def version(val = nil)
    return @version = Version.new(val.to_s) if val

    @version ||= Version.detect(@url_value.to_s, tag: @specs[:tag]) if @url_value
  end

  def using = @using
  def sha256(val) = @checksum = val
  def mirror(val) = @mirrors << val
  def apply(*files) = (@patch_files += files.flatten)
  def patch_files = @patch_files
  def directory(val = nil) = val ? (@directory = val) : @directory
  def livecheck(&block)
    return @livecheck_value unless block

    @livecheck_defined = true
    @livecheck_value ||= Livecheck.new
    __misebrew_ignoring_gaps do
      @livecheck_value.instance_eval(&block)
    rescue StandardError
      nil
    end
  end

  def livecheck_formula = @livecheck_value&.formula
  def livecheck_defined? = !!@livecheck_defined
  attr_writer :misebrew_test

  def test? = !!@misebrew_test
  def patch(strip = :p1, src = nil, &) = @patches << Patch.create(strip, src, &)
  def stage(*, &) = nil
  def method_missing(*, &) = nil
end

class PatchResource < Resource
  def initialize(&block)
    @resolves = []
    @type = nil
    super("patch", &block)
  end

  def resolves(*ids) = ids.empty? ? @resolves : @resolves.concat(ids.flatten).uniq
  def type(val = nil) = val.nil? ? @type : (@type = val)
  def file(val = nil) = val.nil? ? @file : (@file = val)
end

# Patch.create (Library/Homebrew/patch.rb)
class Patch
  attr_reader :strip, :resource, :file, :string

  def self.create(strip = :p1, src = nil, &block)
    p = new
    case strip
    when :DATA then p.set(:p1, data: true)
    when String then p.set(:p1, string: strip)
    else
      case src
      when :DATA then p.set(strip, data: true)
      when String then p.set(strip, string: src)
      else
        r = PatchResource.new(&block)
        if r.file
          p.set(strip, file: r.file, resource: r)
        else
          p.set(strip, resource: r)
        end
      end
    end
    p
  end

  def set(strip, data: false, string: nil, file: nil, resource: nil)
    @strip = strip
    @data = data
    @string = string
    @file = file
    @resource = resource
  end

  def external? = !@resource.nil? && @file.nil?
  def local? = !@file.nil?
  def type = @resource&.type

  # ExternalPatch#resolves / LocalPatch#resolves: declared ids plus CVEs
  # named in the URL or file names
  def resolves
    return [] unless @resource

    names = local? ? [@file.to_s] : [@resource.url.to_s, *@resource.patch_files.map(&:to_s)]
    cves = names.flat_map { it.scan(/CVE-?(\d{4})-(\d{4,})/i) }.map { |y, id| "CVE-#{y}-#{id}" }
    (@resource.resolves + cves).uniq
  end
end

class BottleSpecification
  include OnSystem
  attr_reader :collector, :rebuild_value

  def initialize
    @rebuild_value = 0
    @collector = []
    @root_url = nil
  end

  def rebuild(val = nil) = val.nil? ? @rebuild_value : (@rebuild_value = val)

  def root_url(var = nil, specs = {})
    return @root_url || MISEBREW_BOTTLE_ROOT if var.nil?

    @root_url = var
  end

  def default_cellar(tag)
    tag = tag.to_s
    return "/home/linuxbrew/.linuxbrew/Cellar" if tag.end_with?("_linux")
    return "/opt/homebrew/Cellar" if tag.start_with?("arm64_")

    "/usr/local/Cellar"
  end

  def sha256(hash)
    hash = hash.dup
    cellar = hash.delete(:cellar)
    hash.each do |tag, sha|
      tag, sha = sha, tag if tag.is_a?(String) # old form: "sha" => :tag
      @collector.reject! { it[:tag] == tag }
      @collector << { tag:, checksum: sha, cellar: cellar || default_cellar(tag) }
    end
  end

  def manifest_sha256(val = nil) = val ? (@manifest_sha256 = val) : @manifest_sha256
  def method_missing(*, &) = nil
end

class SoftwareSpec
  include OnSystem
  attr_reader :name, :specs, :resources, :patches, :options, :collector, :checksum, :mirrors

  def initialize(name)
    @name = name
    @specs = {}
    @resources = {}
    @patches = []
    @options = []
    @mirrors = []
    @collector = DependencyCollector.new
  end

  def url(val = nil, specs = {}, **kw)
    return @url if val.nil?

    @url = val.to_s
    @specs = specs.merge(kw)
    @using = @specs[:using]
  end

  def using = @using
  def url? = !@url.nil?

  def version(val = nil)
    return @version = Version.new(val.to_s) if val
    return Version.new("HEAD") if @name == :head
    return @version if @version
    return unless @url

    @version = Version.detect(@url, tag: @specs[:tag])
  end

  def sha256(val) = @checksum = val
  def mirror(val) = @mirrors << val
  def bottle(&block) = (@bottle ||= BottleSpecification.new).instance_eval(&block)
  def bottle_specification = @bottle
  def bottle_defined? = !@bottle.nil? && !@bottle.collector.empty?
  def depends_on(spec = nil, **kw) = @collector.add(spec.nil? ? kw : spec)

  def uses_from_macos(dep, bounds = {})
    if dep.is_a?(Hash)
      bounds = dep.dup
      dep, tags = bounds.shift
      tags = [*tags]
    else
      tags = []
    end
    depends_on UsesFromMacOSDependency.new(dep, tags, bounds:)
  end

  def declared_deps = @collector.deps
  def requirements = @collector.requirements
  def resource(name, klass = Resource, &block)
    @resources[name] ||= Resource.new(name, &block).tap { it.misebrew_test = true if klass == :test }
  end
  def resource_defined?(name) = @resources.key?(name)
  def patch(strip = :p1, src = nil, &)
    p = Patch.create(strip, src, &)
    return if p.external? && p.resource.url.to_s.empty?

    @patches << p
  end

  def option(name, description = "") = (@options << [name, description] unless @options.any? { it[0] == name })
  def evaluate(&block) = instance_eval(&block)
  def go_resource(*, &) = nil
  def method_missing(*, &) = nil
end

class KegOnlyReason
  attr_reader :reason, :explanation

  def initialize(reason, explanation)
    @reason = reason
    @explanation = explanation
  end

  def by_macos? = %i[provided_by_macos shadowed_by_macos].include?(@reason)
  def applicable? = Misebrew.host_macos? || !by_macos?

  def to_hash
    { "reason" => @reason.is_a?(Symbol) ? @reason.inspect : @reason.to_s, "explanation" => @explanation }
  end
end

class Livecheck
  attr_reader :skip_msg

  def initialize = @skip = false
  def skip(msg = nil) = (@skip = true; @skip_msg = msg)
  def skip? = @skip
  def url(val = nil, **) = val.nil? ? @url : (@url = val)
  def throttle(rate = nil, days: nil) = rate.nil? && days.nil? ? @throttle : (@throttle = rate; @throttle_days = days)
  def throttle_days = @throttle_days
  def formula(name = nil) = name.nil? ? @formula : (@formula = name)
  def cask(name = nil) = name.nil? ? @cask : (@cask = name)
  def method_missing(*, &) = nil
end

module SPDX
  def self.to_string(expr, bracket: false, hash_type: nil)
    case expr
    when String then expr
    when Symbol then "LicenseRef-Homebrew-#{expr.to_s.tr("_", "-")}"
    when Hash
      exprs = []
      if expr.keys.length == 1
        hash_type = expr.keys.first
        if hash_type.is_a?(String)
          exprs.push "#{hash_type} WITH #{expr[hash_type][:with]}"
        else
          exprs += expr[hash_type].map { to_string(it, bracket: true, hash_type:) }
        end
      else
        bracket = false
        expr.each { |e| exprs.push to_string([e].to_h, bracket: true) }
      end
      op = hash_type == :any_of ? " OR " : " AND "
      bracket ? "(#{exprs.join(op)})" : exprs.join(op)
    end
  end
end

# --- services -----------------------------------------------------------------

class Service
  RUN_TYPES = %i[immediate interval cron].freeze

  def initialize(formula)
    @formula = formula
    @run_type = :immediate
    @environment_variables = {}
    @sockets = {}
  end

  def p(v)
    case v
    when Pathname then v.to_s
    when Array then v.map { p(it) }
    when Hash then v.to_h { |k, val| [k, p(val)] }
    else v
    end
  end

  def name(macos: nil, linux: nil)
    @plist_name = macos if macos
    @service_name = linux if linux
  end

  def run(command = nil, macos: nil, linux: nil)
    if command
      @run_params = p(command)
    elsif macos || linux
      @run_params = p({ macos:, linux: }.compact)
    end
  end

  def plist_name = @plist_name || "sh.brew.#{@formula.name}"
  def service_name = @service_name || "sh.brew.#{@formula.name}"

  def working_dir(path = nil) = @working_dir = p(path)
  def root_dir(path = nil) = @root_dir = p(path)
  def input_path(path = nil) = @input_path = p(path)
  def log_path(path = nil) = @log_path = p(path)
  def error_log_path(path = nil) = @error_log_path = p(path)
  def require_root(value = nil) = @require_root = value
  def run_at_load(value = nil) = @run_at_load = value
  def restart_delay(value = nil) = @restart_delay = value
  def throttle_interval(value = nil) = @throttle_interval = value
  def stop_timeout(value = nil) = @stop_timeout = value
  def process_type(value = nil) = @process_type = value
  def run_type(value = nil) = @run_type = value
  def interval(value = nil) = @interval = value
  def nice(value = nil) = @nice = value
  def launch_only_once(value = nil) = @launch_only_once = value
  def macos_legacy_timers(value = nil) = @macos_legacy_timers = value
  def environment_variables(variables = {}) = @environment_variables = p(variables)

  def keep_alive(value = nil)
    @keep_alive = case value
    when true, false then { always: value }
    else value
    end
  end

  def cron(value = nil)
    fields = value.split
    @cron = { Minute: fields[0], Hour: fields[1], Day: fields[2], Month: fields[3], Weekday: fields[4] }
  end

  def sockets(value = nil)
    list = value.is_a?(Hash) ? value : { listeners: value }
    list.each do |k, v|
      m = v.match(%r{\A(?<type>[a-z]+)://(?<host>.+):(?<port>[0-9]+)\z}i)
      @sockets[k] = { type: m[:type], host: m[:host], port: m[:port] }
    end
  end

  def f = @formula
  def method_missing(name, *args, &) = @formula.send(name, *args, &)

  def to_hash
    names = { macos: @plist_name, linux: @service_name }.compact
    return names.empty? ? {} : { name: names } if @run_params.nil? || @run_params.empty?

    cron = @cron && %i[Minute Hour Day Month Weekday].filter_map { (s = @cron[it].to_s).empty? ? nil : s }.join(" ")
    sockets = unless @sockets.empty?
      h = @sockets.transform_values { "#{it[:type]}://#{it[:host]}:#{it[:port]}" }
      h.size == 1 && h.key?(:listeners) ? h[:listeners] : h
    end
    {
      name: names.empty? ? nil : names, run: @run_params, run_type: @run_type, interval: @interval,
      cron: cron.to_s.empty? ? nil : cron, keep_alive: @keep_alive, launch_only_once: @launch_only_once,
      require_root: @require_root, environment_variables: @environment_variables.empty? ? nil : @environment_variables,
      working_dir: @working_dir, root_dir: @root_dir, input_path: @input_path, log_path: @log_path,
      error_log_path: @error_log_path, restart_delay: @restart_delay, throttle_interval: @throttle_interval,
      stop_timeout: @stop_timeout, nice: @nice, process_type: @process_type,
      macos_legacy_timers: @macos_legacy_timers, sockets:
    }.reject { |_, v| v.nil? || v == false || (v.respond_to?(:empty?) && v.empty?) }
  end
end

# --- other formulae, as seen from this one -----------------------------------

class FormulaReference
  attr_reader :name

  def initialize(name) = @name = name.to_s.split("/").last
  def opt_prefix = HOMEBREW_PREFIX / "opt" / @name
  def opt_bin = opt_prefix / "bin"
  def opt_sbin = opt_prefix / "sbin"
  def opt_lib = opt_prefix / "lib"
  def opt_include = opt_prefix / "include"
  def opt_libexec = opt_prefix / "libexec"
  def opt_share = opt_prefix / "share"
  def opt_pkgshare = opt_share / @name
  def opt_frameworks = opt_prefix / "Frameworks"
  def prefix = opt_prefix
  def bin = opt_bin
  def lib = opt_lib
  def include = opt_include
  def libexec = opt_libexec
  def share = opt_share
  def pkgshare = opt_pkgshare
  def any_installed_version = nil
  def latest_installed_prefix = opt_prefix
  def version = (v = __misebrew_formula_version(@name)).to_s.empty? ? nil : Version.new(v)
  def etc = HOMEBREW_PREFIX / "etc"
  def pkgetc = etc / @name
  def var = HOMEBREW_PREFIX / "var"
  def full_name = @name
  def deps = []
  def to_formula = self
  def installed? = false
  def any_version_installed? = false
  def to_s = @name
end

class Dependencies
  include Enumerable

  def initialize(deps = []) = @deps = deps.to_a
  def each(&) = @deps.each(&)
  def to_a = @deps
  def empty? = @deps.empty?
  def build = Dependencies.new(@deps.select(&:build?))
  def required = Dependencies.new(@deps.select { !it.build? && !it.test? && !it.optional? && !it.recommended? })
  def optional = Dependencies.new(@deps.select(&:optional?))
  def recommended = Dependencies.new(@deps.select(&:recommended?))
  def default = Dependencies.new(@deps.select { !it.optional? })
  def dup_without_system_deps = self
  def +(other) = Dependencies.new(@deps + other.to_a)
  def method_missing(name, *args, &) = @deps.send(name, *args, &)
end

module Formatter
  def self.columns(objects, **) = "#{objects.flatten.map(&:to_s).join("\n")}\n"
  def self.url(s) = s.to_s
  def self.bold(s) = s.to_s
  def self.identifier(s) = s.to_s
  def self.option(s) = s.to_s
  def self.success(s, **) = s.to_s
  def self.warning(s, **) = s.to_s
  def self.error(s, **) = s.to_s
end

module Language
  module Python
    module Virtualenv; end
    module Shebang; end
    def self.major_minor_version(python)
      v = python.to_s[/python@?(\d+\.\d+)/, 1] || __misebrew_formula_version("python3").to_s[/\A\d+\.\d+/] || "3.13"
      Version.new(v)
    end

    def self.site_packages(python = "python3")
      return "site-packages" if %w[pypy pypy3].include?(python.to_s)

      "lib/python#{major_minor_version(python)}/site-packages"
    end
  end

  module Node
    module Shebang; end
    def self.std_npm_args(*) = []
  end

  module Perl
    module Shebang; end
  end

  module Java
    def self.java_home(*) = Pathname.new("#{HOMEBREW_PREFIX}/opt/openjdk/libexec")
  end
end

module Utils
  module Shebang; end

  module Shell
    def self.preferred = :bash
    # Shellwords.escape, keeping ~ for tilde expansion
    def self.sh_quote(s)
      s = s.to_s
      return "''" if s.empty?

      s.gsub(%r{[^A-Za-z0-9_\-.,:+/@\n]}) { |c| "\\#{c}" }.gsub("\n", "'\n'").gsub("\\~", "~")
    end

    def self.export_value(key, value, shell = preferred)
      case shell
      when :fish then "set -gx #{key} #{sh_quote(value)}"
      else "export #{key}=#{sh_quote(value)}"
      end
    end

    def self.prepend_path_in_profile(path) = "echo 'export PATH=\"#{sh_quote(path)}:$PATH\"' >> ~/.bash_profile"
  end
end

module DevelopmentTools
  # DevelopmentTools.clang_build_version: the simulated macOS's clang, or
  # the host's
  def self.clang_build_version
    return Version.new(Misebrew.clang_for(MISEBREW_MACOS_VERSION)) if Misebrew.macos?
    return Version.new(Misebrew.clang_for(MISEBREW_HOST_MACOS_VERSION)) if Misebrew.host_macos?

    Version.new("0")
  end
  def self.gcc_version(*) = Version.new("14")
  def self.default_compiler = Misebrew.macos? ? :clang : :gcc

  # DevelopmentTools.ld64_version: the host's linker while a formula builds,
  # the one Homebrew's runners have (Xcode 26's) for a simulated macOS
  def self.ld64_version
    return Version.new("0") unless Misebrew.macos?

    if Misebrew.building? && Misebrew.host_macos?
      out, = __mb_run(["ld", "-v"], nil, "merge")
      v = out[/PROJECT:(?:ld64|ld)-([\d.]+)/, 1]
      return Version.new(v) if v
    end
    Version.new(MISEBREW_MACOS_VERSION.to_i >= 15 ? "1221.4" : "1167.5")
  end
  def self.method_missing(*) = nil
end

# --- install steps (Library/Homebrew/install_steps.rb, the DSL half) ---------

class InstallStepsDSL
  ABSOLUTE_TEMPLATE_TOKENS = %w[
    HOMEBREW_PREFIX HOMEBREW_CELLAR prefix opt_prefix bin sbin lib libexec share pkgshare var etc pkgetc
    staged_path appdir caskroom_path temp rack bash_completion zsh_completion fish_completion pwsh_completion
  ].freeze
  PRESERVED = %w[after args before content env overwrite].freeze

  class TemplateVersion
    def to_s = "{{version}}"
    def major = "{{version.major}}"
    def major_minor = "{{version.major_minor}}"
  end

  attr_reader :steps

  def self.build(default_base: nil, default_source_base: nil, default_target_base: nil, &block)
    dsl = new(default_base, default_source_base, default_target_base)
    dsl.instance_eval(&block) if block
    dsl.steps
  end

  def initialize(base, source_base, target_base)
    @default_base = base
    @default_source_base = source_base
    @default_target_base = target_base
    @steps = []
    @guards = []
    @next_guard_id = 0
  end

  def formula_name = "{{formula_name}}"
  def name = "{{name}}"
  def token = "{{token}}"
  def arch = "{{arch}}"
  def version = TemplateVersion.new

  def self.blank?(v) = v.nil? || v == false || (v.respond_to?(:empty?) && v.empty?)
  def self.compact_blank?(v) = blank?(v) || v == 0

  def self.deep_compact_blank(v)
    case v
    when Hash
      h = v.to_h { |k, x| [k, deep_compact_blank(x)] }.reject { |_, x| compact_blank?(x) }
      h.empty? ? nil : h
    when Array
      a = v.map { deep_compact_blank(it) }.reject { blank?(it) }
      a.empty? ? nil : a
    else v
    end
  end

  def self.normalise_path_value(obj)
    case obj
    when Hash then obj.to_h { |k, x| [k.to_s, x&.to_s] }.reject { |_, x| blank?(x) }
    else { "path" => obj.to_s }
    end
  end

  def self.normalise_step_value(key, obj)
    case obj
    when Symbol then obj.to_s
    when Array
      %w[guards paths writable_paths].include?(key) ? obj.map { normalise_path_value(it) } : obj.map(&:to_s)
    when Hash
      key == "env" ? obj.to_h { |k, x| [k.to_s, x&.to_s] }.compact : normalise_path_value(obj)
    when String, Pathname
      if %w[path source target command matching_certificate stdin_path stdout_path chdir].include?(key)
        normalise_path_value(obj)
      else
        obj.to_s
      end
    else obj
    end
  end

  def self.normalise_steps(steps)
    steps.map do |step|
      step = step.to_h { |k, x| [k.to_s, normalise_step_value(k.to_s, x)] }
      out = deep_compact_blank(step.reject { |k, _| PRESERVED.include?(k) }) || {}
      PRESERVED.each do |k|
        x = step[k]
        next if x.nil?
        next if %w[args env].include?(k) && (x == [] || x == {})

        out[k] = x
      end
      out
    end
  end

  def default_base_for(path, default_base)
    path = path.to_s
    return if path.start_with?("/", "~")
    return if ABSOLUTE_TEMPLATE_TOKENS.any? { path.start_with?("{{#{it}}}") }

    default_base
  end

  def path_spec(path, base:, formula: nil, default_base: nil)
    h = { "base" => (base || default_base_for(path, default_base))&.to_s, "formula" => formula, "path" => path.to_s }
    h.reject { |_, x| InstallStepsDSL.blank?(x) }
  end

  def path_specs(paths, base:, default_base:) = Array(paths).map { path_spec(it, base:, default_base:) }
  def optional_path_spec(path, default_base:) = path ? path_spec(path, base: nil, default_base:) : nil

  def add_step(type, **fields)
    step = fields.transform_keys(&:to_s)
    step["guards"] = @guards unless @guards.empty?
    step["type"] = type
    @steps.concat(InstallStepsDSL.normalise_steps([step]))
  end

  def with_guard(guard, &block)
    previous = @guards
    @next_guard_id += 1
    @guards = [*@guards, guard.merge("id" => @next_guard_id.to_s)]
    instance_eval(&block)
  ensure
    @guards = previous
  end

  def if_path_exists(path, base: nil, &) = with_guard(path_spec(path, base:, default_base: @default_base).merge("condition" => "if_exists"), &)
  def unless_path_exists(path, base: nil, &) = with_guard(path_spec(path, base:, default_base: @default_base).merge("condition" => "unless_exists"), &)
  def on_macos(&) = with_guard({ "condition" => "on", "value" => "macos" }, &)
  def on_linux(&) = with_guard({ "condition" => "on", "value" => "linux" }, &)
  def p(path, base) = path_spec(path, base:, default_base: @default_base)
  def ps(path, base) = path_spec(path, base:, default_base: @default_source_base)
  def pt(path, base, formula = nil) = path_spec(path, base:, formula:, default_base: @default_target_base)

  def mkdir(path, base: nil) = add_step("mkdir", "path" => p(path, base))
  def mkdir_p(path, base: nil) = add_step("mkdir_p", "path" => p(path, base))
  def touch(path, base: nil) = add_step("touch", "path" => p(path, base))

  def move(source, target, source_base: nil, target_base: nil, force: false, overwrite: true, source_glob: false)
    add_step("move", "source" => ps(source, source_base), "target" => pt(target, target_base), "force" => force,
                     "overwrite" => overwrite, "source_glob" => source_glob)
  end

  def mv(source, target, source_base: nil, target_base: nil, force: false, overwrite: true, source_glob: false)
    move(source, target, source_base:, target_base:, overwrite: overwrite || force, source_glob:)
  end

  def move_children(source, target, source_base: nil, target_base: nil) = add_step("move_children", "source" => ps(source, source_base), "target" => pt(target, target_base))
  def move_contents(source, target, source_base: nil, target_base: nil) = add_step("move_contents", "source" => ps(source, source_base), "target" => pt(target, target_base))

  def copy(source, target, source_base: nil, target_base: nil, recursive: false, overwrite: true, source_glob: false)
    add_step("copy", "source" => ps(source, source_base), "target" => pt(target, target_base), "recursive" => recursive,
                     "overwrite" => (overwrite ? nil : false), "source_glob" => source_glob)
  end

  def remove(paths, base: nil, recursive: false, sudo: false, symlink_target_contains: nil, content_contains: nil)
    add_step("remove", "paths" => path_specs(paths, base:, default_base: @default_base), "recursive" => recursive,
                       "sudo" => sudo.is_a?(Symbol) ? sudo.to_s : sudo,
                       "symlink_target_contains" => symlink_target_contains, "content_contains" => content_contains)
  end

  def inreplace(path, before, after, base: nil, audit_result: true, global: true)
    add_step("inreplace", "path" => p(path, base), "before" => before.is_a?(Regexp) ? before.source : before,
                          "after" => after, "regexp" => before.is_a?(Regexp),
                          "regexp_options" => (before.options if before.is_a?(Regexp)),
                          "skip_audit" => !audit_result, "first_only" => !global)
  end

  def symlink(source, target, source_base: nil, target_base: nil, source_formula: nil, target_formula: nil,
              force: false, uninstall: false, overwrite: false, remove_on_uninstall: false, source_glob: false, sudo: false)
    add_step("symlink",
             "source" => path_spec(source, base: source_base, formula: source_formula, default_base: @default_source_base),
             "target" => pt(target, target_base, target_formula), "force" => (true if force || overwrite),
             "uninstall" => (true if uninstall || remove_on_uninstall), "source_glob" => source_glob,
             "sudo" => sudo.is_a?(Symbol) ? sudo.to_s : sudo)
  end

  def ln_s(source, target, source_base: nil, target_base: nil, source_formula: nil, target_formula: nil, force: false, uninstall: false)
    symlink(source, target, source_base:, target_base:, source_formula:, target_formula:, overwrite: force, remove_on_uninstall: uninstall)
  end

  def ln_sf(source, target, source_base: nil, target_base: nil, source_formula: nil, target_formula: nil, uninstall: false)
    symlink(source, target, source_base:, target_base:, source_formula:, target_formula:, overwrite: true, remove_on_uninstall: uninstall)
  end

  def link_dir(source, target, source_base: nil, target_base: :homebrew_prefix) = add_step("link_dir", "source" => ps(source, source_base), "target" => pt(target, target_base))
  def symlink_tree(source, target, source_base: nil, target_base: :homebrew_prefix) = link_dir(source, target, source_base:, target_base:)

  def link_children(source, target = nil, source_base: nil, target_base: :homebrew_prefix, prefix: "", suffix: "")
    add_step("link_children", "source" => ps(source, source_base), "target" => pt(target || source, target_base),
                              "prefix" => prefix, "suffix" => suffix)
  end

  def symlink_children(source, target = nil, source_base: nil, target_base: :homebrew_prefix, prefix: "", suffix: "")
    link_children(source, target, source_base:, target_base:, prefix:, suffix:)
  end

  def write(path, content, base: nil, overwrite: false)
    content = "#{content}\n" unless content.end_with?("\n")
    add_step("write", "path" => p(path, base), "content" => content, "overwrite" => (true if overwrite))
  end

  def write_file(path, content, base: nil, overwrite: true, append_newline: false)
    content = "#{content}\n" if append_newline && !content.end_with?("\n")
    add_step("write", "path" => p(path, base), "content" => content, "overwrite" => (true if overwrite))
  end

  def init_data_dir(path, using:, base: nil, locale: nil)
    using = { "postgresql" => "postgresql_initdb", "mysql" => "mysql_initialize", "mariadb" => "mariadb_install_db" }.fetch(using.to_s, using.to_s)
    add_step("init_data_dir", "path" => p(path, base), "using" => using, "locale" => locale)
  end

  def rebuild(type, path) = add_step(type, "path" => path_spec(path, base: :homebrew_prefix))
  def compile_gsettings_schemas = rebuild("compile_gsettings_schemas", "share/glib-2.0/schemas")
  def gio_querymodules = rebuild("gio_querymodules", "lib/gio/modules")
  def update_gio_modules_cache = gio_querymodules
  def gdk_pixbuf_query_loaders = add_step("gdk_pixbuf_query_loaders")
  def update_gdk_pixbuf_loaders_cache = add_step("gdk_pixbuf_query_loaders")
  def gtk_update_icon_cache = rebuild("gtk_update_icon_cache", "share/icons/hicolor")
  def update_gtk_icon_cache = gtk_update_icon_cache
  def update_mime_database = rebuild("update_mime_database", "share/mime")
  def update_desktop_database = rebuild("update_desktop_database", "share/applications")

  def delete_keychain_certificate(name, matching_certificate: nil, base: nil)
    add_step("delete_keychain_certificate", "name" => name,
             "matching_certificate" => (path_spec(matching_certificate, base:) if matching_certificate))
  end

  def delete_keychain_certificates(name, fingerprint_of: nil, base: nil)
    add_step("delete_keychain_certificate", "name" => name,
             "matching_certificate" => (path_spec(fingerprint_of, base:) if fingerprint_of))
  end

  def set_permissions(paths, permissions, base: nil, recursive: true)
    add_step("set_permissions", "paths" => path_specs(paths, base:, default_base: @default_base),
                                "permissions" => permissions, "non_recursive" => !recursive)
  end

  def set_ownership(paths, user: nil, group: "staff", base: nil, recursive: true)
    add_step("set_ownership", "paths" => path_specs(paths, base:, default_base: @default_base), "user" => user,
                              "group" => (group if group != "staff"), "non_recursive" => !recursive)
  end

  def change_dylib_id(source, id, base: nil, resolve_source: false)
    add_step("change_dylib_id", "source" => ps(source, base), "id" => id.to_s, "resolve_source" => resolve_source)
  end

  def run(command, args: [], base: nil, env: {}, sudo: false, must_succeed: true, print_stdout: false,
          print_stderr: true, stdin_path: nil, stdout_path: nil, chdir: nil, writable_paths: [],
          writable_base: nil, network_access: false)
    add_step("run", "command" => path_spec(command, base:), "args" => args.map(&:to_s), "env" => env,
                    "sudo" => sudo, "allow_failure" => !must_succeed, "print_stdout" => print_stdout,
                    "suppress_stderr" => !print_stderr,
                    "stdin_path" => optional_path_spec(stdin_path, default_base: @default_base),
                    "stdout_path" => optional_path_spec(stdout_path, default_base: @default_base),
                    "chdir" => optional_path_spec(chdir, default_base: @default_base),
                    "writable_paths" => path_specs(writable_paths, base: writable_base, default_base: @default_base),
                    "network_access" => network_access)
  end

  def terminate_process(name, match: :name, sudo: false, attempts: 1, must_succeed: false, notices: [], failure_message: nil)
    raise ArgumentError, "terminate_process attempts must be positive" if attempts < 1

    match = match.to_s
    add_step("terminate_process", "name" => name, "match" => (match if match != "name"), "sudo" => sudo,
                                  "attempts" => (attempts if attempts != 1), "must_succeed" => must_succeed,
                                  "notices" => notices, "failure_message" => failure_message)
  end

  def warn(message) = add_step("warn", "message" => message)
  def configure_gcc_runtime = add_step("configure_gcc_runtime")
  def configure_glibc_runtime = add_step("configure_glibc_runtime")
  def configure_clang_system = add_step("configure_clang_system")
  def configure_php = add_step("configure_php")
  def bootstrap_cpython = add_step("bootstrap_cpython")
  def bootstrap_pypy(abi_version:) = add_step("bootstrap_pypy", "abi_version" => abi_version)

  def install_gzipped_executable(source, target, source_base: nil, target_base: nil)
    add_step("install_gzipped_executable", "source" => ps(source, source_base), "target" => pt(target, target_base))
  end
end

# --- the Formula class --------------------------------------------------------

class Formula
  SUPPORTED_NETWORK_ACCESS_PHASES = %i[build test postinstall].freeze
  include OnSystem
  extend OnSystem

  class << self
    attr_reader :keg_only_reason, :conflicts, :link_overwrite_paths, :deprecate_args, :disable_args,
                :pour_bottle_only_if, :service_block, :autobump_value, :no_autobump_message, :livecheck_value

    def stable_spec = (@stable ||= SoftwareSpec.new(:stable))
    def head_spec = (@head ||= SoftwareSpec.new(:head))
    def specs = [stable_spec, head_spec]

    def desc(val = nil) = val.nil? ? @desc : (@desc = val)
    def homepage(val = nil, **) = val.nil? ? @homepage : (@homepage = val)
    def license(args = nil) = args.nil? ? @license : (@license = args)
    def revision(val = nil) = val.nil? ? (@revision || 0) : (@revision = val)
    def version_scheme(val = nil) = val.nil? ? (@version_scheme || 0) : (@version_scheme = val)
    def compatibility_version(val = nil) = val.nil? ? @compatibility_version : (@compatibility_version = val)
    def url(val = nil, specs = {}, **kw) = stable_spec.url(val, specs, **kw)
    def version(val = nil) = stable_spec.version(val)
    def mirror(val) = stable_spec.mirror(val)
    def sha256(val) = stable_spec.sha256(val)
    def bottle(&) = stable_spec.bottle(&)
    def stable(&block) = block ? stable_spec.instance_eval(&block) : stable_spec

    def head(val = nil, specs = {}, **kw, &block)
      return head_spec if block.nil? && val.nil?

      block ? head_spec.instance_eval(&block) : head_spec.url(val, specs, **kw)
    end

    def resource(name, klass = Resource, &block)
      specs.each { |spec| spec.resource(name, klass, &block) unless spec.resource_defined?(name) }
    end

    def depends_on(dep = nil, **kw) = specs.each { it.depends_on(dep.nil? ? kw : dep) }
    def uses_from_macos(dep, bounds = {}) = specs.each { it.uses_from_macos(dep, bounds) }
    def option(name, description = "") = specs.each { it.option(name, description) }
    def deprecated_option(*) = nil
    def patch(strip = :p1, src = nil, &) = specs.each { it.patch(strip, src, &) }

    def conflicts_with(*names, because: nil, cask: nil)
      @conflicts ||= []
      names.each { @conflicts << [it, because] }
    end

    def keg_only(reason, explanation = "") = @keg_only_reason = KegOnlyReason.new(reason, explanation)
    def link_overwrite(*paths) = (@link_overwrite_paths ||= []).concat(paths.flatten).uniq!
    def deprecate!(date:, because:, replacement: nil, replacement_formula: nil, replacement_cask: nil)
      formula = replacement_formula || replacement
      cask = replacement_cask || replacement
      @deprecate_args = { date:, because:, replacement_formula:, replacement_cask: }
      @deprecation_date = date
      if date.to_s <= Misebrew.today
        mark_deprecated(because, formula, cask)
      else
        @deprecated = false
        @deprecation_reason = @deprecation_replacement_formula = @deprecation_replacement_cask = nil
      end
    end

    def disable!(date:, because:, replacement: nil, replacement_formula: nil, replacement_cask: nil)
      formula = replacement_formula || replacement
      cask = replacement_cask || replacement
      @disable_args = { date:, because:, replacement_formula:, replacement_cask: }
      @disable_date = date
      if date.to_s > Misebrew.today
        mark_deprecated(because, formula, cask) unless @deprecation_date
        return
      end
      @disabled = true
      @disable_reason = because
      @disable_replacement_formula = formula
      @disable_replacement_cask = cask
    end

    def mark_deprecated(reason, formula, cask)
      @deprecated = true
      @deprecation_reason = reason
      @deprecation_replacement_formula = formula
      @deprecation_replacement_cask = cask
    end

    def pour_bottle?(only_if: nil, &block)
      @pour_bottle_only_if = only_if if only_if
    end

    def livecheck(&block)
      @livecheck_value ||= Livecheck.new
      if block
        # only `skip` matters here; the rest is read when livecheck runs
        __misebrew_ignoring_gaps do
          @livecheck_value.instance_eval(&block)
        rescue StandardError
          nil
        end
      end
      @livecheck_value
    end

    def no_autobump!(because:) = (@autobump_value = false; @no_autobump_message = because)
    def service(&block) = block ? (@service_block = block) : @service_block
    def test(&block) = define_method(:test, &block)
    def skip_clean(*) = nil
    def preserve_rpath(*) = nil
    def cxxstdlib_check(*) = nil
    # CompilerFailure.create: what CompilerSelector must not pick
    def fails_with(spec, &block)
      failure = MisebrewCompilerFailure.new(spec)
      failure.instance_eval(&block) if block
      compiler_failures << failure
    end

    def compiler_failures = @compiler_failures ||= []
    def needs(*) = nil
    # network access per phase (Formula.allow_network_access! and friends)
    def network_access_allowed
      @network_access_allowed ||= SUPPORTED_NETWORK_ACCESS_PHASES.to_h { [it, true] }
    end

    def allow_network_access!(phases = [])
      phases = Array(phases)
      if phases.empty?
        network_access_allowed.each_key { network_access_allowed[it] = true }
      else
        phases.each { raise ArgumentError, "Unknown phase: #{it}" unless SUPPORTED_NETWORK_ACCESS_PHASES.include?(it) }
        network_access_allowed.each_key { network_access_allowed[it] = false }
        phases.each { network_access_allowed[it] = true }
      end
    end

    def deny_network_access!(phases = [])
      phases = Array(phases)
      if phases.empty?
        network_access_allowed.each_key { network_access_allowed[it] = false }
      else
        phases.each do |phase|
          raise ArgumentError, "Unknown phase: #{phase}" unless SUPPORTED_NETWORK_ACCESS_PHASES.include?(phase)

          network_access_allowed[phase] = false
        end
      end
    end

    # HOMEBREW_FORMULA_{BUILD,TEST,POSTINSTALL}_NETWORK override the DSL
    def network_access_allowed?(phase)
      raise ArgumentError, "Unknown phase: #{phase}" unless SUPPORTED_NETWORK_ACCESS_PHASES.include?(phase)

      env = ENV["HOMEBREW_FORMULA_#{phase.to_s.upcase}_NETWORK"]
      env.nil? || env.empty? ? network_access_allowed[phase] : env == "allow"
    end
    def pypi_packages(package_name: nil, extra_packages: nil, exclude_packages: nil, dependencies: nil, needs_manual_update: false)
      @pypi_packages_info = PypiPackages.new(package_name:, extra_packages: Array(extra_packages),
                                             exclude_packages: Array(exclude_packages), dependencies: Array(dependencies))
    end

    def pypi_packages_info = @pypi_packages_info
    def go_resource(*, &) = nil
    def link_overwrite?(*) = false
    def post_install_defined? = instance_methods.include?(:post_install)

    def post_install_steps(*steps, &block)
      @post_install_steps ||= []
      return @post_install_steps if steps.empty? && block.nil?

      new_steps = if block
        InstallStepsDSL.build(default_source_base: :prefix, default_target_base: :prefix, &block)
      else
        InstallStepsDSL.normalise_steps(steps)
      end
      @post_install_steps.concat(new_steps)
    end

    def post_install_steps_value = @post_install_steps || []
    def [](name) = FormulaReference.new(name)
    def method_missing(*, &) = nil
  end

  attr_reader :name

  def initialize(name = MISEBREW_FORMULA_NAME)
    @name = name
  end

  def full_name = MISEBREW_FORMULA_FULL_NAME
  def tap = MISEBREW_FORMULA_TAP
  def stable = self.class.stable_spec.url? ? self.class.stable_spec : nil
  def head = self.class.head_spec.url? ? self.class.head_spec : nil
  def version = (stable || head)&.version
  def pkg_version = PkgVersion.new(version, self.class.revision)
  def revision = self.class.revision
  def desc = self.class.desc
  def homepage = self.class.homepage
  def build = BuildOptions.new
  def versioned_formula? = name.include?("@")
  def keg_only? = !self.class.keg_only_reason.nil? && self.class.keg_only_reason.applicable?
  def rack = HOMEBREW_CELLAR / name
  def prefix(v = pkg_version) = rack / v.to_s
  def opt_prefix = HOMEBREW_PREFIX / "opt" / name
  def any_installed_prefix = opt_prefix
  def latest_installed_prefix = opt_prefix
  def installed_prefix = prefix

  %w[bin sbin lib include libexec share frameworks Frameworks].each do |d|
    define_method(d.downcase) { prefix / (d == "frameworks" ? "Frameworks" : d) }
    define_method(:"opt_#{d.downcase}") { opt_prefix / (d == "frameworks" ? "Frameworks" : d) }
  end

  def doc = share / "doc" / name
  def info = share / "info"
  def man = share / "man"
  def man1 = man / "man1"
  def man2 = man / "man2"
  def man3 = man / "man3"
  def man5 = man / "man5"
  def man7 = man / "man7"
  def man8 = man / "man8"
  def pkgshare = share / name
  def opt_pkgshare = opt_share / name
  def elisp = share / "emacs/site-lisp" / name
  def kext_prefix = prefix / "Library/Extensions"
  def bash_completion = prefix / "etc/bash_completion.d"
  def zsh_completion = share / "zsh/site-functions"
  def fish_completion = share / "fish/vendor_completions.d"
  def pwsh_completion = share / "pwsh/completions"
  def zsh_function = share / "zsh/site-functions"
  def fish_function = share / "fish/vendor_functions.d"
  def etc = HOMEBREW_PREFIX / "etc"
  def pkgetc = etc / name
  def var = HOMEBREW_PREFIX / "var"
  def plist_name = service_object&.plist_name || "sh.brew.#{name}"
  def service_name = service_object&.service_name || "sh.brew.#{name}"

  def service_object
    return unless (block = self.class.service_block)

    @service_object ||= Service.new(self).tap { it.instance_eval(&block) }
  end
  def std_service_path_env = "#{HOMEBREW_PREFIX}/bin:#{HOMEBREW_PREFIX}/sbin:/usr/bin:/bin:/usr/sbin:/sbin"

  def shared_library(name, version = nil)
    if Misebrew.host_macos?
      return "*.dylib" if name == "*" && (version.nil? || version.to_s.empty? || version == "*")

      infix = if version == "*" then "{,.*}"
      elsif version && !version.to_s.empty? then ".#{version}"
      end
      "#{name}#{infix}.dylib"
    else
      suffix = if version == "*" || (name == "*" && (version.nil? || version.to_s.empty?)) then "{,.*}"
      elsif version && !version.to_s.empty? then ".#{version}"
      end
      "#{name}.so#{suffix}"
    end
  end
  def launchd_service_path = opt_prefix / "#{plist_name}.plist"
  def systemd_service_path = opt_prefix / "#{service_name}.service"
  def caveats = nil

  # deps without what the system provides (uses_from_macos on macOS)
  def deps(name = nil)
    all = (stable || head)&.declared_deps.to_a.reject { it.uses_from_macos? && it.use_macos_install? }
    return Dependencies.new(all) if name.nil?

    pattern = name.is_a?(Regexp) ? name : /\A#{Regexp.escape(name.to_s)}(?:@\d[\d.]*)?\z/
    Dependencies.new(all.select { it.name.match?(pattern) })
  end

  def python3
    py = deps(/\Apython@3\.\d+\z/).map(&:name).uniq
    raise "`#{full_name}` must have exactly one `python@3.x` dependency to use `python3`; found #{py.empty? ? "none" : py.join(", ")}." if py.length != 1

    FormulaReference.new(py[0]).opt_bin / "python#{py[0].delete_prefix("python@")}"
  end

  def dep(name)
    matches = deps(name).uniq(&:name)
    return matches.fetch(0) if matches.size == 1

    raise "`#{full_name}` must declare exactly one dependency matching #{name.inspect}; found #{matches.map(&:name).join(", ")}."
  end

  def formula_opt_prefix(name) = FormulaReference.new(name).opt_prefix
  def formula_opt_bin(name) = FormulaReference.new(name).opt_bin
  def formula_opt_lib(name) = FormulaReference.new(name).opt_lib
  def formula_opt_libexec(name) = FormulaReference.new(name).opt_libexec
  def formula_opt_include(name) = FormulaReference.new(name).opt_include
  def method_missing(*, &) = nil
  def respond_to_missing?(*) = false

  # what the developer commands read from a formula file (audit,
  # update-python-resources, bump-formula-pr)
  def self.misebrew_describe
    f = new
    res = ->(r) { { "name" => r.name, "url" => r.url, "checksum" => r.checksum, "version" => r.version&.to_s,
                    "test" => r.test?, "livecheck" => r.livecheck_defined?,
                    "livecheck_formula" => r.livecheck_formula.then { it.is_a?(Symbol) ? ":#{it}" : it&.to_s }, "using" => r.using&.to_s,
                    "mirrors" => r.mirrors, "specs" => r.specs.transform_keys(&:to_s).transform_values(&:to_s) } }
    spec = ->(s) { s&.url ? { "url" => s.url, "checksum" => s.checksum, "version" => s.version&.to_s, "using" => s.using&.to_s,
                              "mirrors" => s.mirrors, "specs" => s.specs.transform_keys(&:to_s).transform_values(&:to_s),
                              "resources" => s.resources.values.map(&res),
                              "patches" => s.patches.map { |p| p.respond_to?(:url) ? { "url" => p.url.to_s, "checksum" => (p.respond_to?(:checksum) ? p.checksum : nil) } : { "embedded" => true } } } : nil }
    pi = pypi_packages_info
    { "name" => MISEBREW_FORMULA_NAME, "stable" => spec.call(f.stable), "head" => spec.call(f.head),
      "homepage" => homepage, "desc" => desc, "license" => license.to_s, "revision" => revision,
      "version_scheme" => version_scheme, "compatibility_version" => compatibility_version,
      "livecheck" => !livecheck_value.nil?, "keg_only" => !keg_only_reason.nil?,
      "deprecated" => !!@deprecated, "disabled" => !!@disabled,
      "pypi_packages" => pi && { "package_name" => pi.package_name, "extra_packages" => pi.extra_packages,
                                 "exclude_packages" => pi.exclude_packages, "dependencies" => pi.dependencies },
      "deps" => specs.flat_map { |s| s.declared_deps.map { |d| { "name" => d.name, "tags" => d.tags.map { it.is_a?(Symbol) ? ":#{it}" : it.to_s }, "spec" => s.name.to_s, "uses_from_macos" => d.uses_from_macos? } } },
      "requirements" => specs.flat_map { |s| s.requirements.map { |r| { "name" => r.class.name.to_s, "tags" => (r.respond_to?(:tags) ? r.tags.map { it.is_a?(Symbol) ? ":#{it}" : it.to_s } : []), "spec" => s.name.to_s } } },
      "conflicts" => (conflicts || []).map { |n, b| { "name" => n.to_s, "because" => b } },
      "keg_only_reason" => keg_only_reason && keg_only_reason.reason.to_s,
      "deprecate_because" => deprecate_args && deprecate_args[:because].then { it.is_a?(Symbol) ? ":#{it}" : it.to_s },
      "disable_because" => disable_args && disable_args[:because].then { it.is_a?(Symbol) ? ":#{it}" : it.to_s },
      "bottle_defined" => stable_spec.bottle_defined?,
      "livecheck_skip" => !!livecheck_value&.skip?,
      "livecheck_throttle" => livecheck_value.respond_to?(:throttle) && livecheck_value.throttle_days.nil? ? livecheck_value.throttle : nil,
      "livecheck_throttle_rate" => livecheck_value.respond_to?(:throttle) ? livecheck_value.throttle : nil,
      "livecheck_throttle_days" => livecheck_value.respond_to?(:throttle_days) ? livecheck_value.throttle_days : nil,
      "license_parsed" => Misebrew.parse_license_expression(license) }
  end

  # Formula#to_hash, as the formula API publishes it
  def self.to_api_hash
    f = new
    st = f.stable
    hd = f.head
    h = {
      "name" => f.name, "full_name" => f.full_name, "tap" => f.tap,
      "desc" => desc, "license" => @license.nil? ? nil : SPDX.to_string(@license), "homepage" => homepage,
      "versions" => { "stable" => st&.version&.to_s, "head" => hd&.version&.to_s, "bottle" => !!st&.bottle_defined? },
      "urls" => urls_hash(st, hd),
      "patches" => serialized_patches(st),
      "revision" => revision, "version_scheme" => version_scheme,
      "compatibility_version" => @compatibility_version,
      "autobump" => @autobump_value.nil? ? true : @autobump_value,
      "no_autobump_message" => @no_autobump_message&.to_s,
      "skip_livecheck" => !!@livecheck_value&.skip?,
      "bottle" => {},
      "pour_bottle_only_if" => @pour_bottle_only_if&.to_s,
      "keg_only" => f.keg_only?,
      "keg_only_reason" => @keg_only_reason&.to_hash,
      "options" => (st || hd)&.options.to_a.map { { "option" => "--#{it[0]}", "description" => it[1] } } || [],
      "requirements" => serialized_requirements(st, hd),
      "conflicts_with" => (@conflicts || []).map(&:first),
      "conflicts_with_reasons" => (@conflicts || []).map(&:last),
      "link_overwrite" => @link_overwrite_paths || [],
      "post_install_steps" => post_install_steps_value,
      "post_install_defined" => post_install_defined?,
    }
    caveats = f.caveats
    h["caveats"] = caveats&.to_s&.gsub(HOMEBREW_PREFIX.to_s, HOMEBREW_PREFIX_PLACEHOLDER)
                          &.gsub(HOMEBREW_CELLAR.to_s, HOMEBREW_CELLAR_PLACEHOLDER)
    h["bottle"]["stable"] = bottle_hash(f, st) if st&.bottle_defined?
    h.merge!(dependencies_hash(st, hd))
    deprecation_hash(h)
    h["service"] = service_hash(f)
    # whether Homebrew's API would have variations for other platforms
    h["misebrew_on_system_blocks"] = misebrew_on_system? || stable_spec.misebrew_on_system? ||
                                     head_spec.misebrew_on_system? || f.misebrew_on_system?
    h
  end

  def self.urls_hash(st, hd)
    h = {}
    if st
      h["stable"] = {
        "url" => st.url, "tag" => st.specs[:tag], "revision" => st.specs[:revision],
        "using" => (st.using.to_s if st.using.is_a?(Symbol)), "checksum" => st.checksum
      }
    end
    if hd
      h["head"] = { "url" => hd.url, "branch" => hd.specs[:branch], "using" => (hd.using.to_s if hd.using.is_a?(Symbol)) }
    end
    h
  end

  def self.serialized_patches(st)
    return [] unless st

    st.patches.map do |p|
      h = { "strip" => p.strip.to_s }
      if p.external?
        h["url"] = p.resource.url
        h["sha256"] = p.resource.checksum
        h["apply"] = p.resource.patch_files.map(&:to_s) unless p.resource.patch_files.empty?
        h["directory"] = p.resource.directory.to_s if p.resource.directory
        h["type"] = p.type.to_s.tr("_", "-") if p.type
        h["resolves"] = p.resolves.map { { "type" => resolves_type(it), "id" => it } } unless p.resolves.empty?
      elsif p.local?
        h["file"] = p.file.to_s
        h["type"] = p.type.to_s.tr("_", "-") if p.type
        h["resolves"] = p.resolves.map { { "type" => resolves_type(it), "id" => it } } unless p.resolves.empty?
      else
        h["data"] = true
      end
      h
    end
  end

  def self.resolves_type(id)
    id = id.to_s
    return "security" if id.match?(/\ACVE-\d{4}-\d{4,}\z/) || id.match?(/\AGHSA(-[23456789cfghjmpqrvwx]{4}){3}\z/) ||
                         id.match?(/\AOSV-\d{4}-\d+\z/)

    "defect"
  end

  def self.bottle_hash(f, st)
    b = st.bottle_specification
    h = { "rebuild" => b.rebuild, "root_url" => b.root_url }
    h["manifest_sha256"] = b.manifest_sha256 if b.manifest_sha256
    h["files"] = {}
    image = f.name.tr("@", "/").tr("+", "x")
    b.collector.each do |c|
      cellar = c[:cellar].is_a?(Symbol) ? c[:cellar].inspect : c[:cellar].to_s
      url = if b.root_url.match?(%r{\Ahttps://ghcr\.io/v2/})
        "#{b.root_url}/#{image}/blobs/sha256:#{c[:checksum]}"
      else
        "#{b.root_url}/#{f.name}--#{f.pkg_version}.#{c[:tag]}.bottle.#{"#{b.rebuild}." if b.rebuild.positive?}tar.gz"
      end
      h["files"][c[:tag].to_s] = { "cellar" => cellar, "url" => url, "sha256" => c[:checksum] }
    end
    h
  end

  def self.deps_hash_for(spec_deps)
    deps = spec_deps.reject(&:implicit?)
    plain = deps.reject(&:uses_from_macos?)
    ufm = deps.select(&:uses_from_macos?).uniq
    {
      "build_dependencies" => plain.select(&:build?).map(&:name).uniq,
      "dependencies" => plain.reject { it.optional? || it.recommended? || it.build? || it.test? }.map(&:name).uniq,
      "test_dependencies" => plain.select(&:test?).map(&:name).uniq,
      "recommended_dependencies" => plain.select(&:recommended?).map(&:name).uniq,
      "optional_dependencies" => plain.select(&:optional?).map(&:name).uniq,
      "no_linkage_dependencies" => plain.select(&:no_linkage?).map(&:name).uniq,
      "uses_from_macos" => ufm.map do |d|
        tags = d.tags.map(&:to_s)
        if tags.length >= 2 then { d.name => tags }
        elsif !tags.empty? then { d.name => tags.first }
        else d.name
        end
      end,
      "uses_from_macos_bounds" => ufm.map { it.bounds.transform_values(&:to_s) }
    }
  end

  def self.dependencies_hash(st, hd)
    h = {}
    stable_deps = st&.declared_deps
    h.merge!(deps_hash_for(stable_deps)) if stable_deps
    # Homebrew compares the specs' dependency lists, order included
    key = ->(deps) { deps.map { [it.class.name, it.name, it.tags] } }
    if hd && (!stable_deps || key.call(hd.declared_deps) != key.call(stable_deps))
      h["head_dependencies"] = deps_hash_for(hd.declared_deps)
    end
    h
  end

  def self.serialized_requirements(st, hd)
    merged = []
    [[st, "stable"], [hd, "head"]].each do |spec, label|
      next unless spec

      spec.requirements.each do |r|
        if (existing = merged.find { it[0] == r })
          existing[1] << label
        else
          merged << [r, [label]]
        end
      end
    end
    merged.map do |r, specs|
      name = r.name
      name = "maximum_#{name}" if r.comparator == "<="
      {
        "name" => name, "cask" => r.cask, "download" => r.download, "version" => r.version,
        "contexts" => r.tags.map(&:to_s), "specs" => specs
      }
    end
  end

  def self.deprecation_hash(h)
    s = ->(v) { v.is_a?(Symbol) ? v.to_s : v }
    args = ->(a) { a&.to_h { |k, v| [k.to_s, s.call(v)] } }
    h.merge!(
      "deprecated" => !!@deprecated, "deprecation_date" => @deprecation_date,
      "deprecation_reason" => s.call(@deprecation_reason),
      "deprecation_replacement_formula" => @deprecation_replacement_formula,
      "deprecation_replacement_cask" => @deprecation_replacement_cask, "deprecate_args" => args.call(@deprecate_args),
      "disabled" => !!@disabled, "disable_date" => @disable_date, "disable_reason" => s.call(@disable_reason),
      "disable_replacement_formula" => @disable_replacement_formula,
      "disable_replacement_cask" => @disable_replacement_cask, "disable_args" => args.call(@disable_args),
    )
  end

  def self.service_hash(f)
    return unless @service_block

    s = Service.new(f)
    s.instance_eval(&@service_block)
    s.to_hash.to_h { |k, v| [k.to_s, v.is_a?(Symbol) ? v.to_s : v] }
  end
end

class BuildOptions
  def head? = false
  def stable? = true
  def with?(*) = false
  def without?(*) = true
  def bottle? = false
  def method_missing(*) = false
end

class ScriptFileFormula < Formula; end
class KegOnlyFormula < Formula; end
class AmazonWebServicesFormula < Formula; end
