# mise-brew's runtime for a formula's install, post_install and test code,
# run by mise-brew's own interpreter after formula_prelude.rb (no Ruby is
# involved). It follows Library/Homebrew/formula.rb, build.rb,
# extend/pathname.rb, resource.rb, patch.rb, utils/inreplace.rb,
# language/python.rb, formula_assertions.rb and install_steps.rb. The file
# system is reached through __mb_fs, processes through __mb_run and
# downloads through __mb_fetch / __mb_extract (rb_build.go); the MISEBREW_*
# constants come from formula_run.go.

HOMEBREW_TEMP = Pathname.new(MISEBREW_TEMP)
HOMEBREW_LIBRARY_PATH = MISEBREW_LIBRARY_PATH.empty? ? HOMEBREW_LIBRARY / "Homebrew" : Pathname.new(MISEBREW_LIBRARY_PATH)
HOMEBREW_BREW_FILE = HOMEBREW_PREFIX / "bin/brew"
HOMEBREW_ORIGINAL_BREW_FILE = HOMEBREW_BREW_FILE
HOMEBREW_SHIMS_PATH = HOMEBREW_LIBRARY_PATH / "shims"
ORIGINAL_PATHS = ENV.fetch("PATH", "").split(":").reject(&:empty?).map { Pathname.new(it) }

class BuildError < RuntimeError; end
class ErrorDuringExecution < RuntimeError; end
class DownloadError < RuntimeError; end
class ShebangDetectionError < RuntimeError; end
class FormulaUnknownPythonError < RuntimeError; end
class FormulaAmbiguousPythonError < RuntimeError; end
class MissingApplyError < RuntimeError; end
class ChecksumMismatchError < RuntimeError; end

module Minitest
  class Assertion < Exception; end
end

# --- Time ---------------------------------------------------------------------

class Time
  include Comparable

  def self.now = new(__mb_fs("now"), false)
  def self.at(seconds, *) = new(seconds.to_f, false)

  def initialize(seconds = nil, utc = false)
    @t = seconds.nil? ? __mb_fs("now") : seconds.to_f
    @utc = utc
  end

  def utc = Time.new(@t, true)
  def getutc = utc
  def gmtime = utc
  def localtime = Time.new(@t, false)
  def utc? = @utc
  def to_i = @t.to_i
  def to_f = @t
  def strftime(format) = __mb_fs("strftime", format.to_s, @t, @utc)
  def year = strftime("%Y").to_i
  def month = strftime("%m").to_i
  def mon = month
  def day = strftime("%d").to_i
  def mday = day
  def hour = strftime("%H").to_i
  def min = strftime("%M").to_i
  def sec = strftime("%S").to_i
  def iso8601(*) = strftime(@utc ? "%Y-%m-%dT%H:%M:%SZ" : "%Y-%m-%dT%H:%M:%S%:z")
  def xmlschema(*) = iso8601
  def to_s = strftime(@utc ? "%Y-%m-%d %H:%M:%S UTC" : "%Y-%m-%d %H:%M:%S %z")
  def inspect = to_s
  def -(other) = other.is_a?(Time) ? @t - other.to_f : Time.new(@t - other.to_f, @utc)
  def +(other) = Time.new(@t + other.to_f, @utc)
  def <=>(other) = other.respond_to?(:to_f) ? @t <=> other.to_f : nil
  def to_date = self
end

# --- output -------------------------------------------------------------------

def ohai(title, *sput)
  puts "==> #{title}"
  puts sput unless sput.empty?
end

def oh1(title, **) = puts("==> #{title}")
def opoo(message) = warn("Warning: #{message}")
def onoe(message) = warn("Error: #{message}")
def odebug(*, **) = nil
def odeprecated(*, **) = nil
def odisabled(*, **) = nil
def odie(message) = raise(RuntimeError, message.to_s)
def verbose? = MISEBREW_VERBOSE
def debug? = false
def quiet? = false

# Kernel#which (Utils::Shell.which)
def which(cmd, path = ENV.fetch("PATH"))
  path.to_s.split(File::PATH_SEPARATOR).each do |entry|
    executable = File.expand_path(cmd.to_s, entry)
    return Pathname.new(executable) if File.file?(executable) && File.executable?(executable)
  end
  nil
end

def which_all(cmd, path = ENV.fetch("PATH"))
  path.to_s.split(File::PATH_SEPARATOR).filter_map do |entry|
    executable = File.expand_path(cmd.to_s, entry)
    Pathname.new(executable) if File.file?(executable) && File.executable?(executable)
  end.uniq
end

def with_env(hash)
  saved = {}
  hash.each do |k, v|
    saved[k.to_s] = ENV[k.to_s]
    ENV[k.to_s] = v&.to_s
  end
  yield
ensure
  saved&.each { |k, v| ENV[k] = v }
end

# Kernel#system-like helpers Homebrew defines on every object
def safe_system(cmd, *args, **)
  _, status = __mb_run([cmd, *args].flatten.map(&:to_s))
  raise ErrorDuringExecution, "Failure while executing; `#{[cmd, *args].join(" ")}` exited with #{status}." unless status.zero?
end

# Kernel#open on a file
def open(path, mode = "r", *rest, **kw, &) = File.open(path.to_s, mode, *rest, **kw, &)

def quiet_system(cmd, *args)
  _, status = __mb_run([cmd, *args].flatten.map(&:to_s), nil, "quiet")
  status.zero?
end

# --- files ------------------------------------------------------------------

# An open file: File.open's object. Writes are buffered and appended when it
# is flushed or closed.
class MisebrewIO
  attr_reader :path

  def initialize(path, mode = "r")
    @path = path.to_s
    @mode = mode.to_s
    @chunks = []
    @closed = false
    @pos = 0
    if @mode.start_with?("r")
      @data = __mb_fs("read", @path)
      __mb_fs("write", @path, "") if @mode.include?("+") && @mode.include?("w")
    elsif @mode.start_with?("w")
      __mb_fs("write", @path, "")
    else
      __mb_fs("append", @path, "")
    end
  end

  def write(*strings)
    strings.each { @chunks << it.to_s }
    strings.sum { it.to_s.bytesize }
  end

  def print(*strings) = (strings.each { @chunks << it.to_s }; nil)
  def printf(fmt, *args) = print(format(fmt, *args))
  def <<(string) = (@chunks << string.to_s; self)

  def puts(*lines)
    @chunks << "\n" if lines.empty?
    lines.flatten.each do |line|
      line = line.to_s
      @chunks << (line.end_with?("\n") ? line : "#{line}\n")
    end
    nil
  end

  def flush
    return self if @chunks.empty?

    __mb_fs("append", @path, @chunks.join)
    @chunks = []
    self
  end

  def close = (flush; @closed = true; nil)
  def close_write = flush
  def closed? = @closed
  def sync = true
  def sync=(_) = nil
  def binmode = self
  def fsync = (flush; 0)
  def to_path = @path
  def chmod(mode) = (flush; __mb_fs("chmod", mode, @path); 0)

  def read(length = nil)
    data = (@data || "")[@pos..] || ""
    data = data[0, length] if length
    @pos += data.length
    data
  end

  def gets
    rest = (@data || "")[@pos..]
    return nil if rest.nil? || rest.empty?

    line = rest[/\A[^\n]*\n?/]
    @pos += line.length
    line
  end

  def readline = gets || raise(EOFError, "end of file reached")
  def each_line(&) = read.each_line(&)
  def readlines = read.lines
  def eof? = @pos >= (@data || "").length
  def rewind = (@pos = 0)
end

class MisebrewStat
  attr_reader :mode, :size, :mtime

  def initialize(path, follow)
    @path = path.to_s
    @follow = follow
    @mode = __mb_fs(follow ? "mode" : "lmode", @path)
    @size = follow ? __mb_fs("size", @path) : 0
    @mtime = __mb_fs("mtime", @path) if follow
  end

  def file? = File.file?(@path)
  def directory? = File.directory?(@path)
  def symlink? = !@follow && File.symlink?(@path)
  def executable? = File.executable?(@path)
  def uid = 0
  def gid = 0
  def nlink = 1
end

# File's writing half: classMethod in rb_builtins.go sends File.x here when
# MisebrewFileOps defines x.
module MisebrewFileOps
  def self.write(path, data, offset = nil, mode: nil, **)
    __mb_fs(mode.to_s.start_with?("a") ? "append" : "write", path.to_s, data.to_s)
  end

  def self.binwrite(path, data, *) = __mb_fs("write", path.to_s, data.to_s)
  def self.binread(path, *) = __mb_fs("read", path.to_s)
  def self.new(path, mode = "r", *, **) = MisebrewIO.new(path, mode)

  def self.open(path, mode = "r", *rest, **kw, &block)
    mode = kw[:mode] if kw[:mode]
    io = MisebrewIO.new(path, mode)
    return io unless block

    begin
      yield io
    ensure
      io.close
    end
  end

  def self.atomic_write(path, *)
    io = MisebrewIO.new(path, "w")
    begin
      yield io
    ensure
      io.close
    end
  end

  def self.symlink(target, link) = __mb_fs("symlink_at", target.to_s, link.to_s)
  def self.rename(from, to) = __mb_fs("rename", from.to_s, to.to_s)
  def self.delete(*paths) = (paths.each { __mb_fs("rm", it.to_s) }; paths.length)
  def self.unlink(*paths) = delete(*paths)
  def self.chmod(mode, *paths) = (paths.each { __mb_fs("chmod", mode, it.to_s) }; paths.length)
  def self.lchmod(mode, *paths) = chmod(mode, *paths)
  def self.writable?(path) = __mb_fs("writable", path.to_s)
  def self.world_writable?(_path) = nil
  def self.stat(path) = MisebrewStat.new(path, true)
  def self.lstat(path) = MisebrewStat.new(path, false)
  def self.mtime(path) = __mb_fs("mtime", path.to_s)
  def self.utime(*paths) = paths.length - 2
  def self.identical?(a, b) = File.exist?(a) && File.exist?(b) && File.realpath(a) == File.realpath(b)
  def self.empty?(path) = File.directory?(path) ? Dir.empty?(path) : File.zero?(path)
  def self.ftype(path) = File.symlink?(path) ? "link" : (File.directory?(path) ? "directory" : "file")
  def self.chown(*) = 0
  def self.lchown(*) = 0
  def self.mkfifo(path) = __mb_run(["mkfifo", path.to_s])
end

module MisebrewDirOps
  def self.chdir(path = nil, &block)
    path = (path || ENV.fetch("HOME")).to_s
    old = __mb_fs("chdir", path)
    return 0 unless block

    begin
      yield path
    ensure
      __mb_fs("restore_dir", old)
    end
  end

  def self.glob(patterns, flags = 0, base: nil, sort: true, &block)
    patterns = patterns.is_a?(Array) ? patterns.flatten : [patterns]
    found = patterns.flat_map do |pattern|
      pattern = pattern.to_s
      if base && !pattern.start_with?("/")
        prefix = "#{base.to_s.chomp("/")}/"
        __mb_fs("glob", "#{prefix}#{pattern}").map { it.delete_prefix(prefix) }
      else
        __mb_fs("glob", pattern)
      end
    end
    return found unless block

    found.each(&block)
    nil
  end

  def self.[](*patterns, base: nil, sort: true) = glob(patterns, base:)
  def self.mkdir(path, *) = (__mb_fs("mkdir", path.to_s); 0)
  def self.rmdir(path) = (__mb_fs("rmdir", path.to_s); 0)
  def self.delete(path) = rmdir(path)
  def self.unlink(path) = rmdir(path)

  def self.mktmpdir(prefix = "d", tmpdir = nil, *, **, &block)
    prefix = prefix.first if prefix.is_a?(Array)
    dir = __mb_fs("mktmpdir", prefix.to_s, (tmpdir || HOMEBREW_TEMP).to_s)
    return dir unless block

    begin
      yield dir
    ensure
      __mb_fs("rm_rf", dir)
    end
  end
end

module FileUtils
  def misebrew_list(list) = (list.is_a?(Array) ? list.flatten : [list]).map(&:to_s)

  def mkdir_p(list, **) = (misebrew_list(list).each { __mb_fs("mkpath", it) }; misebrew_list(list))
  def makedirs(list, **) = mkdir_p(list)
  def mkpath(list, **) = mkdir_p(list)

  def mkdir(list, **)
    misebrew_list(list).each { __mb_fs("mkdir", it) }
    misebrew_list(list)
  end

  def rmdir(list, **) = misebrew_list(list).each { __mb_fs("rmdir", it) }
  def rm(list, force: nil, **) = misebrew_list(list).each { __mb_fs(force ? "rm_f" : "rm", it) }
  def rm_f(list, **) = rm(list, force: true)
  def remove(list, **) = rm(list)
  def safe_unlink(list, **) = rm_f(list)

  def rm_r(list, force: nil, **)
    misebrew_list(list).each { __mb_fs(force ? "rm_rf" : "rm_r", it) }
  end

  def rm_rf(list, **) = rm_r(list, force: true)
  def rmtree(list, **) = rm_rf(list)
  def remove_dir(path, force = false) = rm_r(path, force:)
  def remove_entry(path, force = false) = rm_r(path, force:)
  def remove_entry_secure(path, force = false) = rm_r(path, force:)

  def cp(src, dest, **)
    misebrew_list(src).each { __mb_fs("cp", it, dest.to_s) }
    nil
  end

  def copy(src, dest, **) = cp(src, dest)

  def cp_r(src, dest, remove_destination: nil, **)
    dest = dest.to_s
    misebrew_list(src).each do |s|
      if s.end_with?("/.")
        dir = s.delete_suffix("/.")
        __mb_fs("mkpath", dest)
        __mb_fs("children", dir).each { __mb_fs("cp_r", it, dest) }
      else
        __mb_fs("rm_rf", File.join(dest, File.basename(s))) if remove_destination && File.directory?(dest)
        __mb_fs("cp_r", s, dest)
      end
    end
    nil
  end

  def copy_entry(src, dest, *) = cp_r(src, dest)

  def mv(src, dest, force: nil, **)
    misebrew_list(src).each { __mb_fs("mv", it, dest.to_s) }
    0
  end

  def move(src, dest, **) = mv(src, dest)

  def ln_s(src, dest, force: nil, **)
    srcs = misebrew_list(src)
    srcs.each do |s|
      link = dest.to_s
      link = File.join(link, File.basename(s)) if srcs.length > 1 || (File.directory?(link) && !File.symlink?(link))
      __mb_fs("rm_f", link) if force
      __mb_fs("symlink_at", s, link)
    end
    nil
  end

  def ln_sf(src, dest, **) = ln_s(src, dest, force: true)
  def symlink(src, dest, **) = ln_s(src, dest)
  def ln(src, dest, force: nil, **) = (misebrew_list(src).each { __mb_run(["ln", *(force ? ["-f"] : []), it, dest.to_s]) }; nil)

  def touch(list, **) = (misebrew_list(list).each { __mb_fs("touch", it) }; nil)

  def chmod(mode, list, **)
    if mode.is_a?(Integer)
      misebrew_list(list).each { __mb_fs("chmod", mode, it) }
    else
      __mb_run(["chmod", mode.to_s, *misebrew_list(list)])
    end
    nil
  end

  def chmod_R(mode, list, **)
    mode = format("%o", mode) if mode.is_a?(Integer)
    __mb_run(["chmod", "-R", mode.to_s, *misebrew_list(list)])
    nil
  end

  def chown(*) = nil
  def chown_R(*) = nil

  def install(src, dest, mode: nil, **)
    misebrew_list(src).each do |s|
      target = File.directory?(dest.to_s) ? File.join(dest.to_s, File.basename(s)) : dest.to_s
      __mb_fs("rm_f", target)
      __mb_fs("cp", s, target)
      __mb_fs("chmod", mode, target) if mode
    end
    nil
  end

  def cd(dir, **, &) = Dir.chdir(dir.to_s, &)
  def chdir(dir, **, &) = Dir.chdir(dir.to_s, &)
  def pwd = Dir.pwd
  def compare_file(a, b) = File.read(a.to_s) == File.read(b.to_s)
  def identical?(a, b) = compare_file(a, b)
  def cmp(a, b) = compare_file(a, b)
  def uptodate?(new, olds) = File.exist?(new.to_s) && olds.all? { File.mtime(it.to_s) <= File.mtime(new.to_s) }

  extend self
end

# --- Pathname, writing -------------------------------------------------------

class Pathname
  include FileUtils

  def self.pwd = Pathname.new(Dir.pwd)
  def self.getwd = pwd

  def self.glob(pattern, flags = 0, base: nil, &block)
    list = Dir.glob(pattern.is_a?(Array) ? pattern.map(&:to_s) : pattern.to_s, base:).map { Pathname.new(it) }
    return list unless block

    list.each(&block)
    nil
  end

  def self.[](*patterns) = glob(patterns)

  def glob(pattern, &block)
    list = Dir.glob(pattern.to_s, base: @path).map { self / it }
    return list unless block

    list.each(&block)
    nil
  end

  def exist? = __mb_fs("exist", @path)
  def directory? = __mb_fs("dir", @path)
  def file? = __mb_fs("file", @path)
  def symlink? = __mb_fs("symlink", @path)
  def executable? = __mb_fs("executable", @path)
  def writable? = __mb_fs("writable", @path)
  def readable? = File.readable?(@path)
  def size = __mb_fs("size", @path)
  def size? = exist? && size.positive? ? size : nil
  def zero? = file? && size.zero?
  def empty? = directory? ? children.empty? : zero?
  def mtime = __mb_fs("mtime", @path)
  def stat = MisebrewStat.new(@path, true)
  def lstat = MisebrewStat.new(@path, false)
  def ftype = File.ftype(@path)
  def utime(*) = 1
  def chown(*) = 1

  def read(length = nil, *)
    data = __mb_fs("read", @path)
    length ? data[0, length] : data
  end

  def binread(*) = read
  def readlines(*, chomp: false) = chomp ? read.lines.map(&:chomp) : read.lines
  def each_line(*, &) = read.each_line(&)

  def write(content, offset = nil, mode: nil, **)
    # WriteMkpathExtension, which build.rb activates just before `install`
    # (test.rb and postinstall.rb from the start)
    raise "Will not overwrite #{self}" if $misebrew_write_guard && exist? && !offset && !mode.to_s.match?(/^a\+?$/)

    dirname.mkpath
    __mb_fs(mode.to_s.start_with?("a") ? "append" : "write", @path, content.to_s)
  end

  def binwrite(content, *) = __mb_fs("write", @path, content.to_s)

  def atomic_write(content)
    __mb_fs("atomic_write", @path, content.to_s)
  end

  def append_lines(content, **)
    raise "Cannot append file that doesn't exist: #{self}" unless exist?

    File.open(@path, "a") { |f| f.puts(content) }
  end

  def open(mode = "r", *rest, **kw, &) = File.open(@path, mode, **kw, &)
  def mkpath(**) = (__mb_fs("mkpath", @path); nil)
  def mkdir(*) = (__mb_fs("mkdir", @path); 0)
  def rmdir = (__mb_fs("rmdir", @path); 0)
  def rmtree(**) = (__mb_fs("rm_rf", @path); nil)
  def unlink = (directory? && !symlink? ? __mb_fs("rmdir", @path) : __mb_fs("rm", @path); 1)
  def delete = unlink
  def chmod(mode) = (__mb_fs("chmod", mode, @path); 1)
  def lchmod(mode) = chmod(mode)
  def rename(to) = (__mb_fs("rename", @path, to.to_s); 0)
  def make_symlink(old) = (__mb_fs("symlink_at", old.to_s, @path); 0)
  def make_link(old) = (__mb_run(["ln", old.to_s, @path]); 0)
  def realpath(*) = Pathname.new(__mb_fs("realpath", @path))
  def realdirpath(*) = exist? ? realpath : dirname.realpath / basename
  def readlink = Pathname.new(__mb_fs("readlink", @path))
  def opendir = Dir.children(@path)

  def children(with_directory = true)
    names = __mb_fs("children", @path).map { File.basename(it) }
    with_directory ? names.map { self / it } : names.map { Pathname.new(it) }
  end

  def entries = [Pathname.new("."), Pathname.new("..")] + children(false)
  def each_child(with_directory = true, &) = children(with_directory).each(&)
  def each_entry(&) = entries.each(&)
  def subdirs = children.select(&:directory?)

  # every path below (and including) self; Find.prune is not supported
  def find(ignore_error: true, &block)
    root = __mb_fs("realpath", @path) rescue File.expand_path(@path)
    abs = File.expand_path(@path)
    list = __mb_fs("find", @path).map do |p|
      rel = p.delete_prefix(abs).delete_prefix(root)
      rel.empty? ? self : Pathname.new("#{@path.chomp("/")}#{rel}")
    end
    return list unless block

    list.each(&block)
    nil
  end

  def expand_path(base = nil) = Pathname.new(File.expand_path(@path, base&.to_s))

  def relative_path_from(base)
    base = Pathname(base)
    a = absolute? ? @path : File.expand_path(@path)
    b = base.absolute? ? base.to_s : File.expand_path(base.to_s)
    Pathname.new(__mb_fs("relative", a, b))
  end

  def cleanpath(*)
    parts = []
    @path.split("/").each do |part|
      next if part.empty? || part == "."

      if part == ".." && !parts.empty? && parts.last != ".."
        parts.pop
      elsif part == ".." && absolute?
        next
      else
        parts << part
      end
    end
    s = parts.join("/")
    s = "/#{s}" if absolute?
    Pathname.new(s.empty? ? (absolute? ? "/" : ".") : s)
  end

  def ascend
    list = []
    p = self
    loop do
      list << p
      parent = p.dirname
      break if parent.to_s == p.to_s

      p = parent
    end
    return list unless block_given?

    list.each { yield it }
    nil
  end

  def descend(&) = block_given? ? ascend.reverse.each(&) : ascend.reverse
  def each_filename(&) = @path.split("/").reject(&:empty?).each(&)
  def root? = @path == "/"
  def mountpoint? = root?
  def sub_ext(ext) = Pathname.new(@path.delete_suffix(File.extname(@path)) + ext.to_s)
  def version = Version.parse(basename)
  def cd(&) = Dir.chdir(@path) { yield self }
  def resolved_path = symlink? ? dirname.join(readlink) : self
  def resolved_path_exists? = resolved_path.exist?
  def ensure_writable = yield
  def install_info = nil
  def uninstall_info = nil
  def binary_executable? = __mb_fs("binary", @path) && executable?
  def text_executable? = file? && !__mb_fs("binary", @path) && read(2) == "#!"
  def dylib? = @path.end_with?(".dylib") || @path.match?(/\.so(\.\d+)*\z/)
  def mach_o_bundle? = false
  def mach_o_executable? = Misebrew.macos? && binary_executable?
  def elf? = Misebrew.linux? && __mb_fs("binary", @path)
  def arch_compatible?(*) = true
  def rpaths = []
  def sha256 = __mb_digest("SHA256", @path, true)
  def abv = "#{find.count(&:file?)} files"
  def disk_usage = find.sum { it.file? ? it.size : 0 }
  def file_count = find.count(&:file?)

  def rmdir_if_possible
    rmdir
    true
  rescue SystemCallError
    false
  end

  def cp_path_sub(pattern, replacement)
    raise "#{self} does not exist" unless exist?

    dst = Pathname.new(@path.sub(pattern, replacement.to_s))
    if directory?
      dst.mkpath
    else
      dst.dirname.mkpath
      dst = yield(self, dst) if block_given?
      FileUtils.cp(self, dst)
    end
  end

  def install(*sources)
    sources.each do |src|
      case src
      when Resource
        src.stage(self)
      when Array
        if src.empty?
          opoo "Tried to install empty array to #{self}"
          break
        end
        src.each { |s| install_p(s, File.basename(s.to_s)) }
      when Hash
        if src.empty?
          opoo "Tried to install empty hash to #{self}"
          break
        end
        src.each { |s, new_basename| install_p(s, new_basename) }
      else
        install_p(src, File.basename(src.to_s))
      end
    end
  end

  def install_symlink(*sources)
    sources.each do |src|
      case src
      when Array
        src.each { |s| install_symlink_p(s, File.basename(s.to_s)) }
      when Hash
        src.each { |s, new_basename| install_symlink_p(s, new_basename) }
      else
        install_symlink_p(src, File.basename(src.to_s))
      end
    end
  end

  def install_p(src, new_basename)
    src = Pathname(src)
    raise Errno::ENOENT, "No such file or directory - #{src}" if !src.symlink? && !src.exist?

    dst = join(new_basename.to_s)
    dst = yield(src, dst) if block_given?
    return unless dst

    mkpath
    FileUtils.mv(src, dst)
  end

  def install_symlink_p(src, new_basename)
    mkpath
    dstdir = realpath
    src = Pathname(src).expand_path(dstdir)
    src = src.dirname.realpath / src.basename if src.dirname.exist?
    FileUtils.ln_sf(src.relative_path_from(dstdir), dstdir / new_basename.to_s)
  end

  def make_relative_symlink(src)
    dirname.mkpath
    File.symlink(Utils::Path.relative_path_from(src, dirname), @path)
  end

  def write_exec_script(*targets)
    targets = targets.flatten
    if targets.empty?
      opoo "Tried to write exec scripts to #{self} for an empty list of targets"
      return
    end
    mkpath
    targets.each do |target|
      target = Pathname.new(target)
      join(target.basename).write <<~SH
        #!/bin/bash
        exec "#{target}" "$@"
      SH
    end
  end

  def write_env_script(target, args_or_env, env = nil)
    args = if env.nil?
      raise ArgumentError, "#{args_or_env.inspect} is not a Hash" unless args_or_env.is_a?(Hash)

      env = args_or_env
      nil
    elsif args_or_env.is_a?(Array)
      args_or_env.join(" ")
    else
      args_or_env
    end
    env_export = env.map { |key, value| "#{key}=\"#{value}\" " }.join
    dirname.mkpath
    write <<~SH
      #!/bin/bash
      #{env_export}exec "#{target}" #{args} "$@"
    SH
    chmod 0555
  end

  def env_script_all_files(dst, env)
    dst.mkpath
    Pathname.glob("#{self}/*") do |file|
      next if file.directory?

      new_file = dst.join(file.basename)
      raise Errno::EEXIST, "File exists - #{new_file}" if new_file.exist?

      dst.install(file)
      file.write_env_script(new_file, env)
    end
  end

  def write_jar_script(target_jar, script_name, java_opts = "", java_version: nil)
    mkpath
    java_home = Language::Java.overridable_java_home_env(java_version)[:JAVA_HOME]
    (self / script_name).write <<~EOS
      #!/bin/bash
      export JAVA_HOME="#{java_home}"
      exec "${JAVA_HOME}/bin/java" #{java_opts} -jar "#{target_jar}" "$@"
    EOS
  end

  def install_metafiles(from = Pathname.pwd)
    Pathname(from).children.each do |p|
      next if p.directory?
      next if p.zero?
      next unless Metafiles.copy?(p.basename.to_s)

      filename = p.resolved_path
      next unless filename.exist?

      filename.chmod 0644
      install(filename)
    end
  end
end

module Metafiles
  LICENSES = %w[copying copyright license licence].freeze
  EXTENSIONS = %w[.adoc .asc .asciidoc .creole .html .markdown .md .mdown .mediawiki .mkdn .org .pod .rdoc .rst
                  .rtf .textile .txt .wiki].freeze
  BASENAMES = %w[about authors changelog changes history news notes notice readme todo].freeze

  def self.list?(file) = %w[.DS_Store INSTALL_RECEIPT.json].exclude?(file) && !copy?(file)

  def self.copy?(file)
    file = file.downcase
    license = file.split(/\.|-/).first
    return false unless license
    return true if LICENSES.include?(license)

    ext = File.extname(file)
    file = File.basename(file, ext) if EXTENSIONS.include?(ext)
    BASENAMES.include?(file)
  end
end

# --- Utils ------------------------------------------------------------------

module Utils
  def self.misebrew_popen(args, capture:, err: nil)
    env = nil
    args = args.dup
    env = args.shift if args.first.is_a?(Hash)
    args = args.flatten.map(&:to_s)
    out, status = __mb_run(args, nil, err == :out ? "merge" : "capture", env)
    [out, status]
  end

  def self.popen_read(*cmd, err: nil, **opts, &block)
    list = cmd
    list = [*list, *opts[:args]] if opts[:args]
    out, = misebrew_popen(list, capture: true, err:)
    block ? yield(out) : out
  end

  def self.safe_popen_read(*cmd, err: nil, **opts, &block)
    list = cmd
    list = [*list, *opts[:args]] if opts[:args]
    out, status = misebrew_popen(list, capture: true, err:)
    raise ErrorDuringExecution, "Failure while executing; `#{list.reject { it.is_a?(Hash) }.join(" ")}` exited with #{status}." unless status.zero?

    block ? yield(out) : out
  end

  def self.popen_read_text(*args, **opts, &) = popen_read(*args, **opts, &)
  def self.safe_popen_read_text(*args, **opts, &) = safe_popen_read(*args, **opts, &)

  def self.popen_write(*args, **)
    io = MisebrewPipe.new
    yield io
    out, = __mb_run(args.flatten.map(&:to_s), io.data, "capture")
    out
  end

  def self.safe_popen_write(*args, **)
    io = MisebrewPipe.new
    yield io
    out, status = __mb_run(args.flatten.map(&:to_s), io.data, "capture")
    raise ErrorDuringExecution, "Failure while executing; `#{args.join(" ")}` exited with #{status}." unless status.zero?

    out
  end

  def self.git_head(repo = Pathname.pwd, length: nil, safe: true)
    out, status = Dir.chdir(repo.to_s) { __mb_run(["git", "rev-parse", "--verify", "-q", "HEAD"], nil, "capture") }
    return nil unless status.zero?

    head = out.chomp
    length ? head[0, length] : head
  end

  def self.git_short_head(repo = Pathname.pwd, length: nil) = git_head(repo, length: length || 7)
  def self.git_branch(repo = Pathname.pwd, **) = Dir.chdir(repo.to_s) { __mb_run(%w[git rev-parse --abbrev-ref HEAD], nil, "capture").first.chomp }
  def self.name_from_full_name(name) = name.to_s.split("/").last
  def self.safe_filename(name) = name.to_s.gsub(/[<>:"|?*\\]/, "_")

  module Git
    # the commit `git archive` recorded in a tarball's pax header
    def self.get_tar_commit_id(file)
      file = Pathname(file)
      return unless file.file?

      name = file.basename.to_s
      script = if name.end_with?(".tar.gz", ".tgz")
        'gunzip -c -q -- "$1" | head -c 1024 | git get-tar-commit-id'
      elsif name.end_with?(".tar")
        'head -c 1024 -- "$1" | git get-tar-commit-id'
      end
      return unless script

      out, status = __mb_run(["/bin/sh", "-c", script, "sh", file.to_s], nil, "capture")
      status.zero? && !out.strip.empty? ? out.strip : nil
    end
    def self.set_name_email!(*) = nil
    def self.git_available? = true
  end

  module Path
    def self.formula_opt_prefix(name) = HOMEBREW_PREFIX / "opt" / Utils.name_from_full_name(name)
    def self.formula_opt_bin(name) = formula_opt_prefix(name) / "bin"
    def self.formula_opt_lib(name) = formula_opt_prefix(name) / "lib"
    def self.formula_opt_libexec(name) = formula_opt_prefix(name) / "libexec"
    def self.formula_opt_include(name) = formula_opt_prefix(name) / "include"
    def self.formula_any_version_installed?(name) = formula_opt_prefix(name).exist?
    def self.relative_path_from(path, base) = Pathname(path).expand_path.relative_path_from(Pathname(base).expand_path)
    def self.rmdir_if_possible(path) = Pathname(path).rmdir_if_possible
    def self.text_executable?(path) = Pathname(path).text_executable?
    def self.resolved_path(path) = Pathname(path).resolved_path
    def self.resolved_path_exists?(path) = Pathname(path).resolved_path_exists?
    def self.ensure_writable(path) = yield
    def self.cp_path_sub(path, pattern, replacement, &) = Pathname(path).cp_path_sub(pattern, replacement, &)

    def self.ensure_child_of!(parent, child, message: nil)
      p = Pathname(parent).expand_path.to_s
      c = Pathname(child).expand_path.to_s
      raise ArgumentError, message || "#{child} is not inside #{parent}" unless c == p || c.start_with?("#{p}/")
    end
  end

  module Inreplace
    class Error < RuntimeError; end

    def self.inreplace(paths, before = nil, after = nil, audit_result: true, global: true)
      paths = paths.is_a?(Array) ? paths.flatten : [paths]
      after = after.to_s unless after.nil?
      before = before.to_s if before.is_a?(Pathname)
      errors = {}
      errors["`paths` (first) parameter"] = ["`paths` was empty"] if paths.all?(&:blank?)
      paths.each do |path|
        str = File.binread(path)
        s = StringInreplaceExtension.new(str)
        if before.nil? && after.nil?
          raise ArgumentError, "Must supply a block or before/after params" unless block_given?

          yield s
        elsif before.nil? || after.nil?
          raise ArgumentError, "Must supply both before and after params"
        elsif global
          s.gsub!(before, after, audit_result:)
        else
          s.sub!(before, after, audit_result:)
        end
        errors[path] = s.errors unless s.errors.empty?
        Pathname(path).atomic_write(s.inreplace_string)
      end
      return if errors.empty?

      message = "inreplace failed\n" + errors.map { |path, errs| "#{path}:\n" + errs.map { |e| "  #{e}\n" }.join }.join
      raise Utils::Inreplace::Error, message
    end
  end

  module Shebang
    class RewriteInfo
      attr_reader :regex, :max_length, :replacement

      def initialize(regex, max_length, replacement)
        @regex = regex
        @max_length = max_length
        @replacement = replacement
      end
    end

    def rewrite_shebang(rewrite_info, *paths)
      paths.flatten.each do |f|
        f = Pathname(f)
        next unless f.file?
        next unless rewrite_info.regex.match?(f.read(rewrite_info.max_length))

        Utils::Inreplace.inreplace f.to_s, rewrite_info.regex, "#!#{rewrite_info.replacement}"
      end
    end

    extend self
  end

  module ShellCompletion
    def self.default_completion_shells(format)
      %i[cobra typer].include?(format) ? %i[bash zsh fish pwsh] : %i[bash zsh fish]
    end

    def self.completion_shell_parameter(format, shell, executable, env)
      shell_parameter = shell == :pwsh ? "powershell" : shell.to_s
      case format
      when nil then shell_parameter
      when :arg then "--shell=#{shell_parameter}"
      when :clap
        env["COMPLETE"] = shell_parameter
        nil
      when :click
        prog_name = File.basename(executable).upcase.tr("-", "_")
        env["_#{prog_name}_COMPLETE"] = "#{shell_parameter}_source"
        nil
      when :cobra then ["completion", shell_parameter]
      when :flag then "--#{shell_parameter}"
      when :none then nil
      when :typer
        env["_TYPER_COMPLETE_TEST_DISABLE_SHELL_DETECTION"] = "1"
        ["--show-completion", shell_parameter]
      else "#{format}#{shell}"
      end
    end

    def self.generate_completion_output(commands, shell_parameter, env, print_stderr: true)
      args = commands + Array(shell_parameter)
      Utils.safe_popen_read(env, *args)
    end
  end
end

# what Utils.popen_write and friends yield
class MisebrewPipe
  def initialize = @chunks = []
  def write(*s) = (s.each { @chunks << it.to_s }; nil)
  def puts(*s) = (s.flatten.each { @chunks << "#{it.to_s.chomp}\n" }; nil)
  def print(*s) = write(*s)
  def <<(s) = (@chunks << s.to_s; self)
  def close_write = nil
  def close = nil
  def data = @chunks.join
end

class StringInreplaceExtension
  attr_accessor :errors, :inreplace_string

  def initialize(string)
    @inreplace_string = string
    @errors = []
  end

  def sub!(before, after, audit_result: true)
    before = before.to_s if before.is_a?(Pathname)
    result = @inreplace_string.sub(before, after.to_s)
    changed = result != @inreplace_string
    @inreplace_string = result
    errors << "expected replacement of #{before.inspect} with #{after.inspect}" if audit_result && !changed
    changed ? @inreplace_string : nil
  end

  def gsub!(before, after, audit_result: true)
    before = before.to_s if before.is_a?(Pathname)
    result = @inreplace_string.gsub(before, after.to_s)
    changed = result != @inreplace_string
    @inreplace_string = result
    errors << "expected replacement of #{before.inspect} with #{after.inspect}" if audit_result && !changed
    changed ? @inreplace_string : nil
  end

  def change_make_var!(flag, new_value)
    return if gsub!(/^#{Regexp.escape(flag)}[ \t]*[\\?+:!]?=[ \t]*((?:.*\\\n)*.*)$/, "#{flag}=#{new_value}",
                    audit_result: false)

    errors << "expected to change #{flag.inspect} to #{new_value.inspect}"
  end

  def remove_make_var!(flags)
    Array(flags).each do |flag|
      next if gsub!(/^#{Regexp.escape(flag)}[ \t]*[\\?+:!]?=(?:.*\\\n)*.*$\n?/, "", audit_result: false)

      errors << "expected to remove #{flag.inspect}"
    end
  end

  def get_make_var(flag)
    @inreplace_string[/^#{Regexp.escape(flag)}[ \t]*[\\?+:!]?=[ \t]*((?:.*\\\n)*.*)$/, 1] ||
      raise(ArgumentError, "expected to find make variable #{flag.inspect}")
  end
end

# --- downloads, staging and patches -------------------------------------------

# what Resource#stage yields
class ResourceStageContext
  attr_reader :resource, :staging

  def initialize(resource, staging)
    @resource = resource
    @staging = staging
  end

  def to_s = "<#{self.class}: resource=#{resource} staging=#{staging}>"
end

class MisebrewStaging
  attr_reader :tmpdir

  def initialize(tmpdir) = @tmpdir = tmpdir
  def retain! = (@retain = true)
  def retain? = @retain == true
  def quiet! = nil
  def to_s = @tmpdir.to_s
end

class MisebrewDownloader
  attr_reader :cached_location, :basename

  def initialize(cached_location, basename)
    @cached_location = cached_location
    @basename = basename
  end

  def source_modified_time = nil
end

module Misebrew
  def self.building? = true
  def self.formula = $misebrew_formula
  def self.keep_tmp? = MISEBREW_KEEP_TMP

  def self.vcs?(using, url)
    %w[git svn hg bzr cvs fossil].include?(using.to_s) || url.to_s.end_with?(".git") ||
      url.to_s.start_with?("git://", "git+")
  end

  # the download (or checkout) for a resource or spec
  def self.fetch(owner, name)
    using = owner.using.to_s
    using = "git" if using.empty? && vcs?(using, owner.url) && owner.url.to_s.end_with?(".git")
    specs = {}
    owner.specs.each { |k, v| specs[k.to_s] = v.to_s unless k == :using || v.nil? }
    __mb_fetch(name.to_s, owner.url.to_s, using, owner.checksum&.to_s, specs, owner.mirrors)
  end

  def self.basename_for(url)
    File.basename(url.to_s.split("?").first.to_s.split("#").first.to_s)
  end

  # unpacks owner's download into a new temporary directory and returns
  # [root, the directory to work in] (UnpackStrategy#extract_nestedly and
  # AbstractDownloadStrategy#chdir)
  def self.unpack(owner, name, prefix, staging: nil, staged: false)
    file = fetch(owner, name)
    root = staging || if MISEBREW_DEBUG_SYMBOLS && owner.is_a?(SoftwareSpec)
      # Mktemp's retain_in_cache: --debug-symbols keeps the source
      dir = HOMEBREW_CACHE / "Sources/#{name.tr("@", "AT")}"
      dir.rmtree if dir.exist?
      dir.mkpath
      dir
    else
      Pathname.new(Dir.mktmpdir(prefix, HOMEBREW_TEMP))
    end
    unless staged
      if owner.using.to_s == "nounzip"
        FileUtils.cp(file, root / basename_for(owner.url))
      else
        __mb_extract(file, root.to_s, basename_for(owner.url))
      end
    end
    owner.instance_variable_set(:@misebrew_cached_download, Pathname.new(file))
    entries = Dir.glob("*", base: root.to_s)
    raise "Empty archive" if entries.empty? && !File.directory?(file)

    dir = entries.length == 1 && (root / entries.first).directory? ? root / entries.first : root
    [root, dir]
  end

  # SOURCE_DATE_EPOCH: when the source was staged, recorded in the staging
  # directory for the build that follows the fetch phase
  def self.source_modified_time(staging, staged, dir)
    file = staging && staging / ".source_modified_time"
    return file.read.to_i if staged && file.exist?

    # the download strategy's source_modified_time: a checkout's last
    # commit, or the newest file unpacked
    t = if (dir / ".git").exist?
      out, status = __mb_run(["git", "-C", dir.to_s, "log", "-1", "--format=%ct"], nil, "capture")
      status.zero? ? out.to_i : 0
    else
      __mb_fs("newest_mtime", dir.to_s).to_i
    end
    t = Time.now.to_i if t.zero?
    if file
      file.write t.to_s
      git = staging / ".git"
      if git.directory? && !git.symlink?
        (git / "info").mkpath
        File.open((git / "info/exclude").to_s, "a") { it.puts ".source_modified_time" }
      end
    end
    t
  end

  # Formula#with_logging: a phase's output also goes to logs/NN.name.log
  def self.with_logging(logs, name)
    logs.mkpath
    ohai "#{name}" if MISEBREW_VERBOSE
    yield
  end

  def self.apply_patches(patches, base = Pathname.pwd)
    patches.each { it.misebrew_apply(base) }
  end

  def self.patch_input(data, strip, dir)
    out, status = Dir.chdir(dir.to_s) do
      __mb_run(["patch", "-g", "0", "-f", "-#{strip}"], data.gsub("@@HOMEBREW_PREFIX@@", HOMEBREW_PREFIX.to_s), "merge")
    end
    return if status.zero?

    puts out
    raise BuildError, "Failed executing: patch -g 0 -f -#{strip}"
  end
end

class Resource
  attr_reader :owner

  def url(val = nil, specs = {}, **kw)
    return @url_value if val.nil?

    @url_value = val.to_s
    @specs = specs.merge(kw)
    @using = @specs[:using]
  end

  def checksum = @checksum
  def test? = false
  def cached_download = @misebrew_cached_download || Pathname.new(Misebrew.fetch(self, name))
  def fetch(*) = cached_download
  def clear_cache = nil
  def downloader = MisebrewDownloader.new(cached_download, Misebrew.basename_for(@url_value))
  def download_name = name
  def to_s = name.to_s

  def stage(target = nil, &block)
    cwd = Pathname.pwd
    formula = Misebrew.formula
    root, dir = Misebrew.unpack(self, name, "#{formula&.name}--#{name}")
    begin
      Dir.chdir(dir.to_s) do
        Misebrew.apply_patches(patches.compact)
        if block
          yield ResourceStageContext.new(self, MisebrewStaging.new(root))
        elsif target
          target = Pathname(target)
          target = cwd / target if target.relative?
          target.install Pathname.pwd.children
        end
      end
    ensure
      root.rmtree unless Misebrew.keep_tmp?
    end
  end

  def unpack(target = nil, &) = stage(target, &)
end

class Patch
  def misebrew_apply(base)
    dir = base
    dir /= @resource.directory if @resource&.directory.present?
    if @data || @string
      ohai "Applying #{@data ? "DATA" : "string patch"}"
      Misebrew.patch_input(@data ? MISEBREW_DATA : @string, @strip, dir)
    elsif @file
      formula = Misebrew.formula
      path = Pathname.new(MISEBREW_TAP_PATH.empty? ? File.dirname(MISEBREW_FORMULA_PATH) : MISEBREW_TAP_PATH) / @file
      __mb_formula("tap_file", path.to_s)
      ohai "Applying #{@file.to_s.delete_prefix("Patches/")}"
      Misebrew.patch_input(path.read, @strip, dir)
    else
      r = @resource
      root, patch_dir = Misebrew.unpack(r, "patch", "#{Misebrew.formula&.name}--patch")
      begin
        files = r.patch_files.dup
        if files.empty?
          children = patch_dir.children
          raise MissingApplyError, "There should be exactly one patch file in the staging directory unless the \"apply\" method was used one or more times in the patch-do block." if children.length != 1 || !children.first.file?

          files << children.first.basename
        end
        files.each do |file|
          ohai "Applying #{file}"
          Misebrew.patch_input((patch_dir / file).read, @strip, dir)
        end
      ensure
        root.rmtree unless Misebrew.keep_tmp?
      end
    end
  end
end

class SoftwareSpec
  def url_value = @url
  def misebrew_url = @url
  def checksum = @checksum
  def mirrors = @mirrors
end

# --- language helpers ---------------------------------------------------------

module Language
  module Python
    def self.major_minor_version(python)
      v = Utils.popen_read(python.to_s, "--version", err: :out).to_s[/(\d\.\d+)/, 1]
      v ? Version.new(v) : nil
    end

    def self.site_packages(python = "python3")
      return "site-packages" if %w[pypy pypy3].include?(python.to_s)

      "lib/python#{major_minor_version(python)}/site-packages"
    end

    def self.direct_dependency_paths(formula, pattern: /\Apython(?:@.+)?\z/, required: false)
      formula.deps.select { pattern.match?(Utils.name_from_full_name(it.name)) }.filter_map do |dependency|
        next if required && (dependency.build? || dependency.test? || dependency.optional?)

        name = Utils.name_from_full_name(dependency.name)
        [name, Utils::Path.formula_opt_bin(name) / name.delete("@")]
      end.to_h
    end

    module Shebang
      PYTHON_SHEBANG_REGEX = %r{\A#! ?(?:/usr/bin/(?:env )?)?python(?:[23](?:\.\d{1,2})?)?( |$)}
      PYTHON_SHEBANG_MAX_LENGTH = "#! /usr/bin/env pythonx.yyy ".length

      def python_shebang_rewrite_info(python_path)
        Utils::Shebang::RewriteInfo.new(PYTHON_SHEBANG_REGEX, PYTHON_SHEBANG_MAX_LENGTH, "#{python_path}\\1")
      end

      def detected_python_shebang(formula = self, use_python_from_path: false)
        python_path = if use_python_from_path
          "/usr/bin/env python3"
        else
          python_deps = Language::Python.direct_dependency_paths(formula, required: true)
          raise ShebangDetectionError, "Cannot detect Python shebang: formula does not depend on Python." if python_deps.empty?
          raise ShebangDetectionError, "Cannot detect Python shebang: formula has multiple Python dependencies." if python_deps.length > 1

          python_deps.values.first
        end
        python_shebang_rewrite_info(python_path)
      end
    end

    module Virtualenv
      def virtualenv_create(venv_root, python = "python", formula = self, system_site_packages: true, without_pip: true)
        venv = Language::Python::Virtualenv::Virtualenv.new(formula, venv_root, python)
        venv.create(system_site_packages:, without_pip:)
        pth_contents = []
        formula.deps.each do |dep|
          next if dep.build? || dep.test? || dep.optional? || dep.recommended?
          next if formula.python_names.include?(Utils.name_from_full_name(dep.name))
          next if dep.uses_from_macos?

          dep_site_packages = Utils::Path.formula_opt_prefix(dep.name) / Language::Python.site_packages(python)
          next unless dep_site_packages.exist?

          pth_contents << "import site; site.addsitedir('#{dep_site_packages}')\n"
        end
        (venv.site_packages / "homebrew_deps.pth").write pth_contents.join unless pth_contents.empty?
        venv
      end

      def needs_python?(python)
        deps.any? { |d| Utils.name_from_full_name(d.name) == python && !d.build? && !d.test? && !d.optional? }
      end

      def virtualenv_install_with_resources(using: nil, system_site_packages: true, without_pip: true,
                                            link_manpages: true, without: nil, start_with: nil, end_with: nil)
        python = using
        if python.nil?
          wanted = python_names.select { |py| needs_python?(py) }
          raise FormulaUnknownPythonError, "The formula #{name} needs a Python dependency to use virtualenv_install_with_resources" if wanted.empty?
          raise FormulaAmbiguousPythonError, "The formula #{name} depends on several Pythons" if wanted.size > 1

          python = wanted.first
          python = "python3" if python == "python"
        end
        venv_resources = if without.nil? && start_with.nil? && end_with.nil?
          resources
        else
          remaining = resources.to_h { |r| [r.name, r] }
          misebrew_slice = lambda do |names|
            Array(names).map do |n|
              remaining.delete(n) || raise(ArgumentError, "Resource \"#{n}\" is not defined in formula or is already used.")
            end
          end
          misebrew_slice.call(without)
          first = misebrew_slice.call(start_with)
          last = misebrew_slice.call(end_with)
          first + remaining.values + last
        end
        venv = virtualenv_create(libexec, python.delete("@"), system_site_packages:, without_pip:)
        venv.pip_install venv_resources.reject(&:test?)
        venv.pip_install_and_link(buildpath, link_manpages:)
        venv
      end

      def python_names = %w[python python3 pypy pypy3] + deps.map { Utils.name_from_full_name(it.name) }.select { it.start_with?("python@") }

      class Virtualenv
        def initialize(formula, venv_root, python)
          @formula = formula
          @venv_root = Pathname(venv_root)
          @python = python
        end

        def root = @venv_root
        def site_packages = @venv_root / Language::Python.site_packages(@python)

        def create(system_site_packages: true, without_pip: true)
          return if (@venv_root / "bin/python").exist?

          args = ["-m", "venv"]
          args << "--system-site-packages" if system_site_packages
          args << "--without-pip" if without_pip
          @formula.system @python, *args, @venv_root
          @venv_root.find do |f|
            next unless f.symlink?
            next unless f.readlink.expand_path.to_s.start_with?(HOMEBREW_CELLAR.to_s)

            rp = f.realpath.to_s
            m = rp.match(%r{^#{Regexp.escape(HOMEBREW_CELLAR.to_s)}/python@(.*?)/})
            version = m ? "@#{m[1]}" : ""
            new_target = rp.sub(%r{#{Regexp.escape(HOMEBREW_CELLAR.to_s)}/python#{Regexp.escape(version)}/[^/]+},
                                Utils::Path.formula_opt_prefix("python#{version}").to_s)
            f.unlink
            f.make_symlink new_target
          end
          Pathname.glob(@venv_root / "lib/python*/orig-prefix.txt").each do |prefix_file|
            prefix_path = prefix_file.read
            m = prefix_path.match(%r{^#{Regexp.escape(HOMEBREW_CELLAR.to_s)}/python@(.*?)/})
            version = m ? "@#{m[1]}" : ""
            prefix_path = prefix_path.sub(%r{^#{Regexp.escape(HOMEBREW_CELLAR.to_s)}/python#{Regexp.escape(version)}/[^/]+},
                                          Utils::Path.formula_opt_prefix("python#{version}").to_s)
            prefix_file.atomic_write prefix_path
          end
          lib64 = @venv_root / "lib64"
          lib64.make_symlink "lib" unless lib64.exist?
          if (cfg_file = @venv_root / "pyvenv.cfg").exist?
            cfg = cfg_file.read
            framework = "Frameworks/Python.framework/Versions"
            match = cfg.match(%r{= *(#{Regexp.escape(HOMEBREW_CELLAR.to_s)}/(python@[\d.]+)/[^/]+(?:/#{framework}/[\d.]+)?/bin)})
            if match && (python_formula = match[2])
              cfg = cfg.sub(match[1].to_s, Utils::Path.formula_opt_bin(python_formula).to_s)
              cfg_file.atomic_write cfg
            end
          end
          (@venv_root / "bin").glob("[Aa]ctivate*").each(&:unlink)
        end

        def pip_install(targets, build_isolation: true)
          targets = targets.is_a?(Array) ? targets : [targets]
          targets.each do |t|
            if t.is_a?(Resource)
              t.stage do
                target = Pathname.pwd
                target /= t.downloader.basename if t.url.to_s.match?("[.-]py3[^-]*-none-any.whl$")
                do_install(target, build_isolation:)
              end
            else
              t = t.lines.map(&:strip) if t.is_a?(String) && t.include?("\n")
              do_install(t, build_isolation:)
            end
          end
        end

        def pip_install_and_link(targets, link_manpages: true, build_isolation: true)
          bin_before = Dir[@venv_root / "bin/*"]
          man_before = Dir[@venv_root / "share/man/man*/*"] if link_manpages
          pip_install(targets, build_isolation:)
          bin_to_link = Dir[@venv_root / "bin/*"] - bin_before
          @formula.bin.install_symlink(bin_to_link)
          return unless link_manpages

          (Dir[@venv_root / "share/man/man*/*"] - man_before).each do |manpage|
            (@formula.man / Pathname.new(manpage).dirname.basename).install_symlink manpage
          end
        end

        def do_install(targets, build_isolation: true)
          targets = targets.is_a?(Array) ? targets : [targets]
          args = @formula.std_pip_args(prefix: false, build_isolation:)
          @formula.system @python, "-m", "pip", "--python=#{@venv_root}/bin/python", "install", *args, *targets
        end
      end
    end
  end

  module Node
    module Shebang
      NODE_SHEBANG_REGEX = %r{\A#! ?(?:/usr/bin/(?:env )?)?node( |$)}
      NODE_SHEBANG_MAX_LENGTH = "#! /usr/bin/env node ".length

      def detected_node_shebang(formula = self)
        node_deps = formula.deps.map(&:name).grep(/^node(@.+)?$/)
        raise ShebangDetectionError, "Cannot detect Node shebang: formula does not depend on Node." if node_deps.empty?
        raise ShebangDetectionError, "Cannot detect Node shebang: formula has multiple Node dependencies." if node_deps.length > 1

        Utils::Shebang::RewriteInfo.new(NODE_SHEBANG_REGEX, NODE_SHEBANG_MAX_LENGTH,
                                        "#{Utils::Path.formula_opt_bin(node_deps.first)}/node\\1")
      end
    end

    def self.npm_cache_config = "cache=#{HOMEBREW_CACHE}/npm_cache"

    # explicitly our npm and node-gyp, not the user's in
    # HOMEBREW_PREFIX/lib/node_modules (once)
    def self.setup_npm_environment
      return if @env_set

      @env_set = true
      node = Formula["node"].opt_libexec / "bin"
      ENV.prepend_path "PATH", node.to_s
    end

    # Delay packages published in the last day (RELEASE_COOLDOWN_DAYS)
    def self.npm_install_security_args(ignore_scripts: true)
      args = %W[--min-release-age=1 --#{npm_cache_config}]
      args << "--ignore-scripts" if ignore_scripts
      args
    end

    # a tarball, as npm install of a directory only links back to it
    def self.pack_for_installation
      package = Pathname("package.json")
      if package.exist?
        pkg_json = JSON.parse(package.read)
        removed = %w[prepare prepack postpack].map { pkg_json["scripts"]&.delete(it) }.any?
        package.atomic_write(JSON.pretty_generate(pkg_json)) if removed
      end
      output = Utils.popen_read("npm", "pack", "--ignore-scripts")
      raise "npm failed to pack #{Dir.pwd}" if !$CHILD_STATUS.exitstatus.zero? || output.lines.empty?

      output.lines.fetch(-1).chomp
    end

    def self.std_npm_install_args(libexec, ignore_scripts: true)
      setup_npm_environment
      pack = pack_for_installation
      (libexec / "lib").mkpath
      args = %w[--loglevel=silly --global --build-from-source] + npm_install_security_args(ignore_scripts:) +
             %W[--prefix=#{libexec} #{Dir.pwd}/#{pack}]
      args << "--unsafe-perm" if Process.uid.zero?
      args
    end

    def self.local_npm_install_args(ignore_scripts: true)
      setup_npm_environment
      %w[--loglevel=silly --build-from-source] + npm_install_security_args(ignore_scripts:)
    end

    def self.std_npm_args(*, **) = []
  end

  module Perl
    module Shebang
      PERL_SHEBANG_REGEX = %r{\A#! ?(?:/usr/bin/(?:env )?)?perl( |$)}
      PERL_SHEBANG_MAX_LENGTH = "#! /usr/bin/env perl ".length

      def detected_perl_shebang(formula = self)
        perl_deps = formula.deps.select { |dep| dep.name == "perl" }
        perl_path = if perl_deps.present?
          if perl_deps.any? { |dep| !dep.uses_from_macos? || !dep.use_macos_install? }
            Utils::Path.formula_opt_bin("perl") / "perl"
          else
            "/usr/bin/perl#{MacOS.preferred_perl_version}"
          end
        elsif Misebrew.macos?
          "/usr/bin/perl#{MacOS.preferred_perl_version}"
        else
          raise ShebangDetectionError, "Cannot detect Perl shebang: formula does not depend on Perl."
        end
        Utils::Shebang::RewriteInfo.new(PERL_SHEBANG_REGEX, PERL_SHEBANG_MAX_LENGTH, "#{perl_path}\\1")
      end
    end
  end

  module Java
    def self.java_home(version = nil)
      f = version ? "openjdk@#{version}" : "openjdk"
      Utils::Path.formula_opt_prefix(f) / (Misebrew.macos? ? "libexec/openjdk.jdk/Contents/Home" : "libexec")
    end

    def self.java_home_env(version = nil) = { JAVA_HOME: java_home(version).to_s }
    def self.overridable_java_home_env(version = nil) = { JAVA_HOME: "${JAVA_HOME:-#{java_home(version)}}" }
  end
end

# --- the formula, running ---------------------------------------------------------

# Tap (Library/Homebrew/tap.rb), as formula code sees it
class Tap
  attr_reader :user, :repo, :name

  def initialize(name)
    user, repo = name.to_s.downcase.split("/", 2)
    @user = %w[homebrew linuxbrew].include?(user) ? user.capitalize : user
    @repo = repo.to_s.delete_prefix("homebrew-")
    @name = "#{user}/#{@repo}"
  end

  def full_name = "#{@user}/homebrew-#{@repo}"
  def to_s = @name
  def to_str = @name
  def official? = @user == "Homebrew"
  def core_tap? = @name == "homebrew/core"
  def core_cask_tap? = @name == "homebrew/cask"
  def path = Pathname.new(MISEBREW_TAP_PATH.empty? ? "#{HOMEBREW_LIBRARY}/Taps/#{@user.downcase}/homebrew-#{@repo}" : MISEBREW_TAP_PATH)
  def ==(other) = other.to_s == @name
  def inspect = "#<Tap #{@name}>"
end

class BuildOptions
  def head? = MISEBREW_HEAD
  def stable? = !MISEBREW_HEAD
  def any_args_or_options? = false
  def used_options = []
  def unused_options = []
end

class FormulaReference
  def installed? = opt_prefix.exist?
  def any_version_installed? = opt_prefix.exist?
  def latest_version_installed? = opt_prefix.exist?
  def any_installed_version = installed? ? version : nil
  def keg_only? = false
  def linked? = (HOMEBREW_PREFIX / "var/homebrew/linked" / @name).exist?
  def installed_prefix = opt_prefix
  def deps = []
  def recursive_dependencies = []
  def runtime_dependencies = []
end

class Formula
  include FileUtils
  include Utils::Shebang
  include Language::Python::Shebang
  include Language::Python::Virtualenv
  include Language::Node::Shebang
  include Language::Perl::Shebang

  def method_missing(name, *args, &)
    raise NoMethodError, "undefined method '#{name}' for an instance of #{self.class.name}"
  end

  def respond_to_missing?(*) = false

  def buildpath = @buildpath
  def testpath = @testpath
  def tap = MISEBREW_FORMULA_TAP.empty? ? nil : Tap.new(MISEBREW_FORMULA_TAP)
  def logs = MISEBREW_LOGS.empty? ? HOMEBREW_LOGS / name : Pathname.new(MISEBREW_LOGS)
  def active_spec = MISEBREW_HEAD ? self.class.head_spec : self.class.stable_spec
  def active_spec_sym = MISEBREW_HEAD ? :head : :stable
  def head? = MISEBREW_HEAD
  def stable? = !MISEBREW_HEAD
  def build = BuildOptions.new
  def build=(_) = nil
  def bottle = nil
  def bottle_defined? = false
  def cached_download = active_spec_cached_download
  def active_spec_cached_download = @misebrew_cached_download || Pathname.new(Misebrew.fetch(active_spec, name))
  def time = ENV["SOURCE_DATE_EPOCH"].present? ? Time.at(ENV["SOURCE_DATE_EPOCH"].to_i).utc : Time.now.utc
  def source_modified_time = @source_modified_time
  def loader_path = Misebrew.macos? ? "@loader_path" : "$ORIGIN"
  def path = Pathname.new(MISEBREW_FORMULA_PATH)
  def specified_path = path
  def installed? = (rack / pkg_version.to_s).directory?
  def latest_version_installed? = installed?
  def any_version_installed? = rack.directory?
  def linked? = (HOMEBREW_PREFIX / "var/homebrew/linked" / name).exist?
  def optlinked? = opt_prefix.symlink?
  def keg_only_reason = self.class.keg_only_reason
  def resources = active_spec.resources.values
  def patchlist = active_spec.patches
  def options = []
  def recursive_dependencies(&) = deps
  def runtime_dependencies(*) = deps.reject { it.build? || it.test? }
  def requirements = active_spec.requirements
  def skip_clean?(*) = false
  def aliases = []
  def oldnames = []
  def versioned_formulae = []
  def test_fixtures(file) = HOMEBREW_LIBRARY_PATH / "test/support/fixtures" / file
  def to_s = name

  def version
    return Version.new(@misebrew_head_version || "HEAD") if MISEBREW_HEAD

    (stable || head)&.version
  end

  def prefix(v = nil)
    return rack / v.to_s if v
    return rack / MISEBREW_KEG_VERSION unless MISEBREW_KEG_VERSION.empty?

    rack / pkg_version.to_s
  end

  def resource(name = nil, &block)
    return self.class.resource(name, &block) if block

    active_spec.resources.fetch(name) { raise ArgumentError, "Resource \"#{name}\" is not defined" }
  end

  def resource_defined?(name) = active_spec.resources.key?(name)

  def deps(name = nil)
    list = active_spec.declared_deps.select do |d|
      next false if d.uses_from_macos? && d.use_macos_install?

      true
    end
    return Dependencies.new(list) if name.nil?

    Dependencies.new(list.select { name.is_a?(Regexp) ? name.match?(it.name) : it.name == name.to_s })
  end

  def man4 = man / "man4"
  def man6 = man / "man6"
  def bottle_prefix = prefix / ".bottle"
  def license = self.class.license
  def sh_quote(string) = Utils::Shell.sh_quote(string)
  def python3_interpreters = deps(/\Apython@3\.\d+\z/).map { |dep| Utils::Path.formula_opt_libexec(dep.name) / "bin/python" }.uniq
  def std_swift_args = ["--configuration", "release", "--jobs", ENV.make_jobs.to_s]
  def std_shards_args = ["--production", "--release", ENV.debug_symbols? ? "--debug" : "--no-debug"]

  def xcodebuild(*args)
    removed = {}
    %w[CC CXX LD CPP CFLAGS CXXFLAGS OBJCFLAGS OBJCXXFLAGS LDFLAGS CPPFLAGS].each do |k|
      removed[k] = ENV.delete(k)
    end
    begin
      system("xcodebuild", *args)
    ensure
      removed.each { |k, v| ENV[k] = v unless v.nil? }
    end
  end

  # Formula#deuniversalize_machos: keep only this machine's architecture
  def deuniversalize_machos(*targets)
    arch = Hardware::CPU.arch.to_s
    if targets.empty?
      targets = prefix.find.select do |f|
        f.file? && !f.symlink? && __mb_run(["lipo", "-info", f.to_s], nil, "capture").first.include?("Architectures in the fat file")
      end
    end
    raise "No universal binaries found to deuniversalize" if targets.empty?

    targets.compact.each do |target|
      target = Pathname(target)
      thin = target.dirname / ".#{target.basename}.thin"
      system "lipo", "-thin", arch, target, "-output", thin
      target.chmod 0644 unless target.writable?
      FileUtils.mv thin, target, force: true
    end
  end

  # Formula#mktemp (Mktemp#run): a temporary directory to work in
  def mktemp(prefix = name, retain: false, retain_in_cache: false)
    dir = Pathname.new(Dir.mktmpdir(prefix.to_s.tr("@", "AT"), HOMEBREW_TEMP))
    staging = MisebrewStaging.new(dir)
    staging.retain! if retain || Misebrew.keep_tmp?
    begin
      Dir.chdir(dir.to_s) { yield staging }
    ensure
      if staging.retain?
        ohai "Temporary files retained at:", dir.to_s
      else
        dir.rmtree
      end
    end
  end

  def rpath(source: bin, target: lib)
    unless target.to_s.start_with?(HOMEBREW_PREFIX.to_s)
      raise "rpath `target` should only be used for paths inside `$HOMEBREW_PREFIX`!"
    end

    "#{loader_path}/#{target.relative_path_from(source)}"
  end

  def mkdir(name, &block)
    result = FileUtils.mkdir_p(name)
    return result unless block

    FileUtils.chdir(name, &block)
  end

  def inreplace(paths, before = nil, after = nil, audit_result: true, global: true, &block)
    Utils::Inreplace.inreplace(paths, before, after, audit_result:, global:, &block)
  rescue Utils::Inreplace::Error => e
    onoe e.message
    raise BuildError, "Failed executing: inreplace #{Array(paths).join(" ")}"
  end

  def std_configure_args(prefix: self.prefix, libdir: "lib")
    libdir = Pathname(libdir).expand_path(prefix)
    ["--disable-debug", "--disable-dependency-tracking", "--prefix=#{prefix}", "--libdir=#{libdir}"]
  end

  def std_cmake_args(install_prefix: prefix, install_libdir: "lib", find_framework: "LAST")
    %W[
      -DCMAKE_INSTALL_PREFIX=#{install_prefix}
      -DCMAKE_INSTALL_LIBDIR=#{install_libdir}
      -DCMAKE_BUILD_TYPE=Release
      -DCMAKE_FIND_FRAMEWORK=#{find_framework}
      -DCMAKE_VERBOSE_MAKEFILE=ON
      -DCMAKE_PROJECT_TOP_LEVEL_INCLUDES=#{HOMEBREW_LIBRARY_PATH}/cmake/trap_fetchcontent_provider.cmake
      -Wno-author
      -DBUILD_TESTING=OFF
      -DCCACHE_FOUND=OFF
    ]
  end

  def std_meson_args(prefix: self.prefix, libdir: "lib")
    ["--prefix=#{prefix}", "--libdir=#{libdir}", "--buildtype=release", "--wrap-mode=nofallback"]
  end

  def fetch_defined? = respond_to?(:fetch)
  def std_cargo_fetch_args = ["--locked", "--target", "host-tuple"]

  def std_cargo_args(root: prefix, path: ".", features: nil)
    args = ["--jobs", ENV.make_jobs.to_s, "--locked", "--root=#{root}", "--path=#{path}"]
    args += ["--features=#{Array(features).join(",")}"] if features
    args << "--offline" if fetch_defined?
    args
  end

  def std_go_args(output: bin / name, ldflags: nil, gcflags: nil, tags: nil)
    case ldflags
    when :goreleaser
      built_by = tap&.user || "Homebrew"
      commit = if (revision = active_spec.specs[:revision])
        revision
      elsif cached_download.basename.to_s.end_with?(".tar", ".tar.gz", ".tgz")
        Utils::Git.get_tar_commit_id(cached_download)
      elsif (repo = buildpath)
        Utils.git_head(repo, safe: false)
      end
      commit ||= built_by
      ldflags = %W[
        -X 'main.version=#{version}'
        -X 'main.commit=#{commit}'
        -X 'main.date=#{time.iso8601}'
        -X 'main.builtBy=#{built_by}'
      ]
    when Symbol
      raise ArgumentError, "Invalid ldflags: #{ldflags.inspect}"
    end
    ldflags = ["-s", "-w"] + Array(ldflags) unless ENV.debug_symbols?
    args = ["-trimpath", "-o=#{output}"]
    args << "-tags=#{Array(tags).join(",")}" if tags
    args << "-ldflags=#{Array(ldflags).join(" ")}" if ldflags
    args << "-gcflags=#{Array(gcflags).join(" ")}" if gcflags
    args
  end

  def std_npm_args(prefix: libexec, ignore_scripts: true)
    return Language::Node.std_npm_install_args(Pathname(prefix), ignore_scripts:) if prefix

    Language::Node.local_npm_install_args(ignore_scripts:)
  end

  def std_pip_args(prefix: self.prefix, build_isolation: false)
    args = ["--verbose", "--no-deps", "--no-binary=:all:", "--ignore-installed", "--no-compile"]
    # Delay packages published in the last day (Homebrew::RELEASE_COOLDOWN_DAYS)
    args << "--uploaded-prior-to=P1D"
    args << "--prefix=#{prefix}" if prefix
    args << "--no-build-isolation" unless build_isolation
    args
  end

  def std_zig_args(prefix: self.prefix, release_mode: :fast, cpu: nil)
    raise ArgumentError, "Invalid Zig release mode: #{release_mode}" unless %i[safe fast small].include?(release_mode)

    cpu ||= Hardware.zig_cpu(ENV.effective_arch)
    ["--prefix", prefix.to_s, "--release=#{release_mode.to_s.downcase}",
     "-Doptimize=Release#{release_mode.to_s.capitalize}", "--summary", "all", "-Dcpu=#{cpu}"]
  end

  def std_cabal_v2_args(installdir: bin)
    args = ["--jobs=#{ENV.make_jobs}", "--max-backjumps=100000"]
    args += ["--install-method=copy", "--installdir=#{installdir}"] if installdir
    args
  end

  def system(cmd, *args)
    pretty_args = args.dup
    unless verbose?
      std = case cmd.to_s
      when "./configure" then std_configure_args
      when "cabal" then std_cabal_v2_args
      when "cargo" then std_cargo_args
      when "cmake" then std_cmake_args
      when "go" then std_go_args
      when "meson" then std_meson_args
      when "zig" then std_zig_args
      when %r{(?:^|/)(?:pip|python)(?:[23](?:\.\d{1,2})?)?$} then std_pip_args
      else []
      end
      pretty_args = pretty_args.reject { |a| std.include?(a.to_s) }
    end
    pretty_args = pretty_args.map { |a| a.to_s.start_with?("import setuptools") ? "import setuptools..." : a }
    ohai "#{cmd} #{pretty_args.join(" ")}".strip

    @exec_count = (@exec_count || 0) + 1
    logs.mkpath
    log = logs / format("%02d.%s.log", @exec_count, File.basename(cmd.to_s).split.first.to_s)
    __mb_fs("write", log.to_s, "#{Time.now}\n\n#{cmd}\n#{args.join("\n")}\n\n")
    _, status = __mb_run([cmd, *args].map(&:to_s), nil, "log", { "HOMEBREW_CC_LOG_PATH" => log.to_s }, log.to_s)
    return if status.zero?

    unless verbose?
      lines = log.read.lines
      puts lines.last(15).join
      puts
      puts "Error: #{name}: the full log is in #{log}" if lines.length > 15
    end
    raise BuildError, "Failed executing: #{cmd} #{args.map(&:to_s).join(" ")}"
  end

  def generate_completions_from_executable(*commands, base_name: nil, shell_parameter_format: nil,
                                           shells: nil)
    shells ||= Utils::ShellCompletion.default_completion_shells(shell_parameter_format)
    executable = commands.first.to_s
    base_name ||= File.basename(executable) if executable.start_with?(bin.to_s, sbin.to_s)
    base_name ||= name
    paths = {
      bash: bash_completion / base_name,
      zsh:  zsh_completion / "_#{base_name}",
      fish: fish_completion / "#{base_name}.fish",
      pwsh: pwsh_completion / "_#{base_name}.ps1",
    }
    shells.each do |shell|
      env = { "SHELL" => shell.to_s }
      parameter = Utils::ShellCompletion.completion_shell_parameter(shell_parameter_format, shell, executable, env)
      script_path = paths[shell]
      script_path.dirname.mkpath
      script_path.write Utils::ShellCompletion.generate_completion_output(commands, parameter, env)
    end
  end

  # --- test assertions (Homebrew::Assertions and Minitest's) ------------------

  def assertions = @assertions ||= 0

  def assert(test, msg = nil)
    @assertions = assertions + 1
    return true if test

    msg = msg.call if msg.respond_to?(:call)
    raise Minitest::Assertion, (msg || "Expected #{test.inspect} to be truthy.").to_s
  end

  def refute(test, msg = nil) = assert(!test, msg || "Expected #{test.inspect} to not be truthy.")

  def assert_equal(exp, act, msg = nil)
    message = "#{msg ? "#{msg}.\n" : ""}Expected: #{exp.inspect}\n  Actual: #{act.inspect}"
    raise ArgumentError, "Use assert_nil if expecting nil" if exp.nil? && false

    assert(exp == act, message)
  end

  def refute_equal(exp, act, msg = nil) = assert(exp != act, msg || "Expected #{act.inspect} to not be equal to #{exp.inspect}.")
  def assert_nil(obj, msg = nil) = assert(obj.nil?, msg || "Expected #{obj.inspect} to be nil.")
  def refute_nil(obj, msg = nil) = assert(!obj.nil?, msg || "Expected #{obj.inspect} to not be nil.")

  def assert_match(matcher, obj, msg = nil)
    matcher = Regexp.new(Regexp.escape(matcher)) if matcher.is_a?(String)
    assert(matcher.match?(obj.to_s), msg || "Expected #{matcher.inspect} to match #{obj.inspect}.")
  end

  def refute_match(matcher, obj, msg = nil)
    matcher = Regexp.new(Regexp.escape(matcher)) if matcher.is_a?(String)
    assert(!matcher.match?(obj.to_s), msg || "Expected #{matcher.inspect} to not match #{obj.inspect}.")
  end

  def assert_includes(collection, obj, msg = nil)
    assert(collection.include?(obj), msg || "Expected #{collection.inspect} to include #{obj.inspect}.")
  end

  def refute_includes(collection, obj, msg = nil)
    assert(!collection.include?(obj), msg || "Expected #{collection.inspect} to not include #{obj.inspect}.")
  end

  def assert_predicate(obj, meth, msg = nil)
    assert(obj.public_send(meth), msg || "Expected #{obj.inspect} to be #{meth}.")
  end

  def refute_predicate(obj, meth, msg = nil)
    assert(!obj.public_send(meth), msg || "Expected #{obj.inspect} to not be #{meth}.")
  end

  def assert_operator(o1, op, o2 = :__none__, msg = nil)
    return assert_predicate(o1, op, msg) if o2 == :__none__

    assert(o1.public_send(op, o2), msg || "Expected #{o1.inspect} to be #{op} #{o2.inspect}.")
  end

  def refute_operator(o1, op, o2 = :__none__, msg = nil)
    return refute_predicate(o1, op, msg) if o2 == :__none__

    assert(!o1.public_send(op, o2), msg || "Expected #{o1.inspect} to not be #{op} #{o2.inspect}.")
  end

  def assert_empty(obj, msg = nil) = assert(obj.empty?, msg || "Expected #{obj.inspect} to be empty.")
  def refute_empty(obj, msg = nil) = assert(!obj.empty?, msg || "Expected #{obj.inspect} to not be empty.")
  def assert_path_exists(path, msg = nil) = assert(File.exist?(path.to_s), msg || "Expected path '#{path}' to exist.")
  def refute_path_exists(path, msg = nil) = assert(!File.exist?(path.to_s), msg || "Expected path '#{path}' to not exist.")
  def assert_kind_of(cls, obj, msg = nil) = assert(obj.is_a?(cls), msg || "Expected #{obj.inspect} to be a kind of #{cls}.")
  def assert_instance_of(cls, obj, msg = nil) = assert(obj.instance_of?(cls), msg || "Expected #{obj.inspect} to be an instance of #{cls}.")
  def assert_respond_to(obj, meth, msg = nil) = assert(obj.respond_to?(meth), msg || "Expected #{obj.inspect} to respond to #{meth}.")
  def assert_same(exp, act, msg = nil) = assert(exp.equal?(act), msg || "Expected #{act.inspect} to be the same as #{exp.inspect}.")

  def assert_in_delta(exp, act, delta = 0.001, msg = nil)
    assert((exp - act).abs <= delta, msg || "Expected |#{exp} - #{act}| (#{(exp - act).abs}) to be <= #{delta}.")
  end

  def assert_raises(*classes)
    yield
  rescue Exception => e
    return e if classes.empty? || classes.any? { e.is_a?(it) }

    raise
  else
    raise Minitest::Assertion, "#{classes.map(&:to_s).join(", ")} expected but nothing was raised."
  end

  def flunk(msg = "Epic Fail!") = raise(Minitest::Assertion, msg)
  def pass(_msg = nil) = assert(true)

  def shell_output(cmd, result = 0)
    ohai cmd.to_s
    assert_path_exists cmd, "Pathname '#{cmd}' does not exist!" if cmd.is_a?(Pathname)
    argv = cmd.is_a?(Pathname) ? ["/bin/sh", "-c", 'exec "$1"', "shell_output", cmd.expand_path.to_s] : ["/bin/sh", "-c", cmd.to_s]
    output, status = __mb_run(argv, nil, "capture")
    begin
      assert_equal result, status
    rescue Minitest::Assertion
      puts output if verbose?
      raise
    end
    output
  end

  def pipe_output(cmd, input = nil, result = nil)
    ohai cmd.to_s
    assert_path_exists cmd, "Pathname '#{cmd}' does not exist!" if cmd.is_a?(Pathname)
    output, status = __mb_run(["/bin/sh", "-c", cmd.to_s], input.to_s, "capture") # stdout only, as IO.popen
    begin
      assert_equal result, status unless result.nil?
    rescue Minitest::Assertion
      puts output if verbose?
      raise
    end
    output
  end

  # Formula#free_port: a port nothing listens on
  def free_port
    server = TCPServer.new 0
    _, port, = server.addr
    server.close
    port
  end

  # Homebrew::Assertions#with_test_process: the process runs for the block,
  # then gets signal (its group's, for "-TERM"), a grace period and KILL
  def with_test_process(executable, *args, signal: "TERM", **spawn_options)
    signal_number = Signal.list.fetch(signal.delete_prefix("-").delete_prefix("SIG"), 0)
    raise ArgumentError, "Unsupported signal: #{signal.inspect}" if signal_number.zero?

    spawn_options = spawn_options.merge(pgroup: true) if signal.start_with?("-")
    pid = Process.spawn(executable.to_s, *args.map(&:to_s), **spawn_options)
    target = signal.start_with?("-") ? -pid : pid
    begin
      yield(pid)
    ensure
      reaped = misebrew_reap_test_process(pid, Process::WNOHANG)
      if target.negative? || !reaped
        begin
          Process.kill(signal_number, target)
        rescue Errno::ESRCH, Errno::EPERM => e
          raise if target.positive? && e.is_a?(Errno::EPERM)

          target = pid
        end
        deadline = Process.clock_gettime(Process::CLOCK_MONOTONIC) + 5
        loop do
          reaped ||= misebrew_reap_test_process(pid, Process::WNOHANG)
          break if reaped && target.positive?

          remaining = deadline - Process.clock_gettime(Process::CLOCK_MONOTONIC)
          break if remaining <= 0

          sleep [0.1, remaining].min
        end
        begin
          Process.kill("KILL", target) if target.negative?
        rescue Errno::ESRCH, Errno::EPERM
          nil
        end
        unless reaped
          begin
            Process.kill("KILL", pid)
          rescue Errno::ESRCH
            nil
          end
          misebrew_reap_test_process(pid)
        end
      end
    end
  end

  def misebrew_reap_test_process(pid, flags = 0)
    !Process.wait(pid, flags).nil?
  rescue Errno::ECHILD
    true
  end

  class << self
    def skip_clean(*paths) = (@skip_clean_paths ||= []).concat(paths.flatten)
    def skip_clean_paths = @skip_clean_paths || []
  end

  def skip_clean?(path)
    paths = self.class.skip_clean_paths
    return true if paths.include?(:all)
    return true if path.extname == ".la" && paths.include?(:la)

    paths.map(&:to_s).include?(path.relative_path_from(prefix).to_s)
  end

  # Library/Homebrew/cleaner.rb
  def misebrew_clean
    (lib / "charset.alias").unlink if (lib / "charset.alias").exist?
    [bin, sbin, lib].each do |directory|
      next unless directory.exist?

      directory.find do |path|
        next if skip_clean?(path) || path.directory?

        if [".la", ".tbd"].include?(path.extname) || %w[perllocal.pod .packlist].include?(path.basename.to_s)
          path.unlink
        elsif !path.symlink?
          path.chmod(path.text_executable? || path.executable? ? 0555 : 0444)
        end
      end
    end
    info.glob("**/dir").each do |info_dir_file|
      next unless info_dir_file.file?
      next if info_dir_file == info / name / "dir"
      next if skip_clean?(info_dir_file)

      info_dir_file.unlink
    end
    rewrites = [:detected_node_shebang, :detected_perl_shebang].filter_map do |detector|
      send(detector)
    rescue ShebangDetectionError
      nil
    end
    unless rewrites.empty?
      prefix.realpath.find do |path|
        next if skip_clean?(path) || path.directory? || path.symlink?

        rewrites.each { |rw| rewrite_shebang rw, path }
      end
    end
    prefix.realpath.find do |path|
      next if skip_clean?(path) || path.directory? || path.symlink?
      next if path.parent.extname != ".dist-info"

      case path.basename.to_s
      when "direct_url.json", "RECORD" then path.unlink
      when "INSTALLER" then path.atomic_write("brew\n")
      end
    end
    dirs = []
    symlinks = []
    prefix.find do |path|
      next if path.to_s == libexec.to_s || path.to_s.start_with?("#{libexec}/") || skip_clean?(path)

      if path.symlink?
        symlinks << path
      elsif path.directory?
        dirs << path
      end
    end
    dirs.reverse_each { |d| d.rmdir if d.children.empty? }
    symlinks.reverse_each { |l| l.unlink unless l.resolved_path_exists? }
  end

  # --- phases -------------------------------------------------------------

  def misebrew_run(phase)
    $misebrew_formula = self
    $misebrew_write_guard = %w[test post_install].include?(phase)
    case phase
    when "install" then misebrew_install
    when "post_install" then misebrew_post_install
    when "test" then misebrew_test
    when "fetch" then misebrew_fetch
    when "interactive" then misebrew_install(interactive: true)
    when "fetch_phase" then misebrew_install(fetch_phase: true)
    when "policy" then misebrew_policy
    else raise ArgumentError, "unknown phase #{phase}"
    end
  end

  # what the sandbox of each phase needs to know (FormulaInstaller's
  # network_access_allowed? and fetch_defined?)
  def misebrew_policy
    {
      "network" => Formula::SUPPORTED_NETWORK_ACCESS_PHASES.to_h { [it.to_s, self.class.network_access_allowed?(it)] },
      "fetch_defined" => respond_to?(:fetch), "version" => pkg_version.to_s, "prefix" => prefix.to_s,
      "compiler_failures" => self.class.compiler_failures.map(&:to_h),
      # what the SBOM records about the source (SBOM::Source)
      "source" => { "url" => active_spec.url.to_s, "checksum" => active_spec.checksum.to_s,
                    "version" => active_spec.version.to_s, "spec" => active_spec_sym.to_s },
      "patches" => active_spec.patches.each_with_index.filter_map do |patch, index|
        next unless patch.external?

        { "index" => index, "url" => patch.resource.url.to_s, "checksum" => patch.resource.checksum.to_s }
      end
    }
  end

  # Homebrew::PackageManagerCache: language package managers' caches,
  # shared between builds, inside HOMEBREW_CACHE
  MISEBREW_PACKAGE_MANAGER_CACHES = %w[
    bundler_cache cabal_cache cargo_cache composer_cache gclient_cache gem_cache glide_home go_cache
    go_mod_cache hex_cache java_cache npm_cache nuget_cache pip_cache pnpm_cache uv_cache yarn_cache zig_cache
  ].freeze

  def self.misebrew_package_manager_env
    c = ->(n) { (HOMEBREW_CACHE / n).to_s }
    {
      "_JAVA_OPTIONS" => "-Duser.home=#{c.("java_cache")}", "BUNDLE_GLOBAL_GEM_CACHE" => "true",
      "BUNDLE_USER_CACHE" => c.("bundler_cache"), "CABAL_DIR" => c.("cabal_cache"), "CARGO_HOME" => c.("cargo_cache"),
      "COMPOSER_CACHE_DIR" => c.("composer_cache"), "GEM_SPEC_CACHE" => c.("gem_cache"), "GOCACHE" => c.("go_cache"),
      "GOPATH" => c.("go_mod_cache"), "HEX_HOME" => c.("hex_cache"), "NPM_CONFIG_CACHE" => c.("npm_cache"),
      "NPM_CONFIG_STORE_DIR" => c.("pnpm_cache"), "NUGET_PACKAGES" => c.("nuget_cache"), "PIP_CACHE_DIR" => c.("pip_cache"),
      "UV_CACHE_DIR" => c.("uv_cache"), "YARN_CACHE_FOLDER" => c.("yarn_cache"), "ZIG_GLOBAL_CACHE_DIR" => c.("zig_cache")
    }
  end

  # Formula#common_sandbox_env
  def misebrew_sandbox_env(home)
    env = Formula.misebrew_package_manager_env
    env.merge(
      "_JAVA_OPTIONS" => [env["_JAVA_OPTIONS"], "-Djava.io.tmpdir=#{HOMEBREW_TEMP}"].compact.join(" "),
      "HOME" => home.to_s, "TMPDIR" => HOMEBREW_TEMP.to_s, "TEMP" => HOMEBREW_TEMP.to_s, "TMP" => HOMEBREW_TEMP.to_s,
      "GIT_CONFIG_GLOBAL" => File::NULL, "GIT_TERMINAL_PROMPT" => "0", "GOENV" => "off",
      "CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE" => "1 day", "BUNDLE_COOLDOWN" => "1",
      "PIP_CONFIG_FILE" => File::NULL, "NPM_CONFIG_USERCONFIG" => File::NULL,
      "CURL_HOME" => ENV.fetch("CURL_HOME") { home.to_s }, "PYTHONDONTWRITEBYTECODE" => "1",
      "XDG_CONFIG_HOME" => "#{home}/.config"
    )
  end

  # the stage environment: an isolated HOME (Formula#setup_home) with the
  # sandbox's variables, except for an interactive shell
  def misebrew_home(dir, sandbox: true)
    (dir / ".bazelrc").write "startup --output_user_root=#{dir}/_bazel" unless (dir / ".bazelrc").exist?
    env = { "HOMEBREW_TEMP" => HOMEBREW_TEMP.to_s, "HOMEBREW_PATH" => nil,
            "HOMEBREW_PREFIX" => HOMEBREW_PREFIX.to_s, "HOMEBREW_CELLAR" => HOMEBREW_CELLAR.to_s }
    sandbox ? env.merge(misebrew_sandbox_env(dir)) : env
  end

  # Formula#brew, Formula#stage and build.rb's install
  def misebrew_install(interactive: false, fetch_phase: false)
    spec = active_spec
    raise "#{name}: no #{MISEBREW_HEAD ? "head" : "stable"} URL" unless spec.url?

    # with a staging directory, the fetch phase unpacks and patches the
    # source there and runs the formula's `fetch`; the offline build that
    # follows reuses it (Resource#unpack's staging_path and staged)
    staging = MISEBREW_STAGING.empty? ? nil : Pathname.new(MISEBREW_STAGING)
    staged = staging && !fetch_phase
    root, dir = Misebrew.unpack(spec, name, "#{name}-#{spec.version}", staging:, staged:)
    @misebrew_cached_download = spec.instance_variable_get(:@misebrew_cached_download)
    @buildpath = dir
    if MISEBREW_HEAD
      head = Utils.git_head(dir, length: 7) if (dir / ".git").exist?
      @misebrew_head_version = head ? "HEAD-#{head}" : "HEAD"
    end
    epoch = Misebrew.source_modified_time(staging, staged, dir)
    env_home = dir / ".brew_home"
    env_home.mkpath
    (env_home / ".gitignore").write "*"
    begin
      Dir.chdir(dir.to_s) do
        with_env(misebrew_home(env_home, sandbox: !interactive).merge(
                   "HOMEBREW_FORMULA_PREFIX" => prefix.to_s, "HOMEBREW_FORMULA_BUILDPATH" => dir.to_s,
                   "SOURCE_DATE_EPOCH" => epoch.to_s, "TZ" => "UTC0"
                 )) do
          Misebrew.apply_patches(spec.patches, dir) unless staged
          if fetch_phase
            Misebrew.with_logging(logs, "fetch") { fetch } if respond_to?(:fetch)
            return { "version" => pkg_version.to_s, "prefix" => prefix.to_s, "source_modified_time" => epoch }
          end
          if interactive
            # build.rb's interactive mode: a shell in the patched source
            if MISEBREW_GIT
              system "git", "init"
              system "git", "add", "-A"
            end
            ohai "Entering interactive mode..."
            puts "Type `exit` to return and finalize the installation."
            puts "Install to this prefix: #{prefix}"
            __mb_run([ENV.fetch("SHELL", "/bin/sh")], nil, "interactive")
            return { "version" => pkg_version.to_s, "prefix" => prefix.to_s, "interactive" => true }
          end
          prefix.mkpath
          $misebrew_write_guard = true
          begin
            install
          ensure
            $misebrew_write_guard = false
            %w[config.log CMakeCache.txt CMakeConfigureLog.yaml meson-log.txt].each do |logfile|
              Dir["**/#{logfile}"].each do |logpath|
                destdir = logs / File.dirname(logpath)
                mkdir_p destdir
                cp logpath, destdir
              end
            end
          end
          prefix.install_metafiles dir
          if libexec.exist? && prefix.children.none? { |p| p.file? && Metafiles.copy?(p.basename.to_s) }
            prefix.install_metafiles libexec
          end
          misebrew_clean
        end
      end
    ensure
      if staging || MISEBREW_DEBUG_SYMBOLS
        nil # the staging directory outlives the phase; brew removes it
      elsif Misebrew.keep_tmp?
        ohai "Temporary files retained at:", root.to_s
      else
        root.rmtree
      end
    end
    { "version" => pkg_version.to_s, "prefix" => prefix.to_s, "source_modified_time" => epoch }
  end

  # `brew fetch --build-from-source`: the source, its resources and patches
  def misebrew_fetch
    spec = active_spec
    raise "#{name}: no #{MISEBREW_HEAD ? "head" : "stable"} URL" unless spec.url?

    paths = [Misebrew.fetch(spec, name)]
    patches = spec.patches.dup
    resources.each do |r|
      paths << Misebrew.fetch(r, r.name)
      patches.concat(r.patches.compact)
    end
    patches.each { |p| paths << Misebrew.fetch(p.resource, "patch") if p.external? }
    # the tap's own patch files, which a checkout of the tap would have
    patches.select(&:file).each do |p|
      path = Pathname.new(MISEBREW_TAP_PATH.empty? ? File.dirname(MISEBREW_FORMULA_PATH) : MISEBREW_TAP_PATH) / p.file
      __mb_formula("tap_file", path.to_s)
    end
    { "version" => pkg_version.to_s, "prefix" => prefix.to_s, "paths" => paths }
  end

  # Formula#run_post_install
  def misebrew_post_install
    home = Pathname.new(Dir.mktmpdir("#{name}-postinstall", HOMEBREW_TEMP))
    begin
      with_env(misebrew_home(home).merge("PATH" => ORIGINAL_PATHS.map(&:to_s).join(":"))) do
        Dir.chdir(home.to_s) do
          steps = self.class.post_install_steps_value
          Homebrew::InstallSteps::Runner.new(context: self).run(steps) if steps && !steps.empty?
          post_install if respond_to?(:post_install)
        end
      end
    ensure
      home.rmtree
    end
    { "version" => pkg_version.to_s, "prefix" => prefix.to_s }
  end

  # Formula#run_test
  def misebrew_test
    return { "no_test" => true } unless respond_to?(:test)

    dir = Pathname.new(Dir.mktmpdir("#{name}-test", HOMEBREW_TEMP))
    @testpath = dir
    (dir / ".gitconfig").write <<~GITCONFIG
      [user]
        name = Homebrew
        email = brew@example.com
    GITCONFIG
    begin
      # Formula#run_test's environment with test_sandbox_env
      env = misebrew_home(dir).merge(
        "TERM" => "dumb", "HOMEBREW_TERM" => ENV.fetch("TERM", nil),
        "PATH" => "#{ENV.fetch("PATH", "")}:#{HOMEBREW_PREFIX}/bin",
        "GIT_CONFIG_GLOBAL" => (dir / ".gitconfig").to_s
      )
      with_env(env) do
        Dir.chdir(dir.to_s) { test }
      end
    ensure
      Misebrew.keep_tmp? ? ohai("Temporary files retained at:", dir.to_s) : dir.rmtree
      @testpath = nil
    end
    { "version" => pkg_version.to_s, "prefix" => prefix.to_s }
  end
end

# --- InstallSteps (Library/Homebrew/install_steps.rb's Runner and
# install_steps/formula_actions.rb) ---------------------------------------------

module Homebrew
  module SimulateSystem
    def self.simulating_or_running_on_macos? = Misebrew.macos?
    def self.simulating_or_running_on_linux? = Misebrew.linux?
  end

  module InstallSteps
    class CommandResult
      attr_reader :stdout, :status

      def initialize(stdout, status)
        @stdout = stdout
        @status = status
      end

      def success? = @status.zero?
      def exit_status = @status
    end

    class Runner
      CONTENT_PATH_TOKENS = %w[
        prefix opt_prefix bin sbin lib libexec share pkgshare var etc pkgetc staged_path appdir caskroom_path
        temp rack bash_completion zsh_completion fish_completion pwsh_completion
      ].freeze

      def initialize(context:)
        @context = context
        @guard_results = {}
      end

      def run(steps, phase: :install, reset_guard_results: true)
        @guard_results = {} if reset_guard_results
        InstallStepsDSL.normalise_steps(steps).each do |step|
          if phase != :uninstall
            guards = step["guards"]
            next if guards && !guards.all? { |guard| guard_matches?(guard) }
          end
          phase == :uninstall ? run_uninstall_step(step) : run_install_step(step)
        end
      end

      def run_install_step(step)
        type = step.fetch("type")
        raise ArgumentError, "install step #{type} needs sudo, which mise-brew does not run" if step["sudo"] == true

        case type
        when "mkdir", "mkdir_p", "init_data_dir", "touch", "move", "move_children", "move_contents", "copy",
             "remove", "inreplace", "link_dir", "link_children", "symlink", "write"
          run_file_step(step)
        when "run" then run_serialised_command(step)
        when "terminate_process" then run_terminate_process(step)
        when "change_dylib_id"
          source = resolve_step_path(step, "source")
          source = source.realpath if step["resolve_source"] == true
          run_command "install_name_tool", "-id", expand_template_tokens(step_string(step, "id")), source.to_s
        when "warn" then opoo expand_template_tokens(step_string(step, "message"))
        when "configure_gcc_runtime" then run_configure_gcc_runtime
        when "install_gzipped_executable" then run_install_gzipped_executable(step)
        when "configure_glibc_runtime" then run_configure_glibc_runtime
        when "configure_clang_system" then run_configure_clang_system
        when "configure_php" then run_configure_php
        when "bootstrap_cpython" then run_bootstrap_cpython
        when "bootstrap_pypy" then run_bootstrap_pypy(step_string(step, "abi_version"))
        when "set_permissions" then run_set_permissions(step)
        when "set_ownership" then opoo "Not changing the ownership of #{existing_step_paths(step).join(", ")}"
        when "compile_gsettings_schemas"
          run_formula_tool("glib", "glib-compile-schemas", resolve_step_path(step, "path"))
        when "gio_querymodules"
          run_formula_tool("glib", "gio-querymodules", resolve_step_path(step, "path"))
        when "gdk_pixbuf_query_loaders"
          run_formula_tool("gdk-pixbuf", "gdk-pixbuf-query-loaders", "--update-cache")
        when "gtk_update_icon_cache"
          if Utils::Path.formula_any_version_installed?("gtk4")
            run_formula_tool("gtk4", "gtk4-update-icon-cache", "-q", "-t", "-f", resolve_step_path(step, "path"))
          else
            run_formula_tool("gtk+3", "gtk3-update-icon-cache", "-q", "-t", "-f", resolve_step_path(step, "path"))
          end
        when "update_mime_database"
          run_formula_tool("shared-mime-info", "update-mime-database", resolve_step_path(step, "path"))
        when "update_desktop_database"
          run_formula_tool("desktop-file-utils", "update-desktop-database", resolve_step_path(step, "path"))
        when "delete_keychain_certificate"
          opoo "Not deleting keychain certificates for #{step["name"]}"
        else
          raise ArgumentError, "unknown install step: #{type}"
        end
      end

      def run_file_step(step)
        case step.fetch("type")
        when "mkdir"
          resolve_step_path(step, "path").mkdir
        when "mkdir_p"
          resolve_step_path(step, "path").mkpath
        when "init_data_dir"
          run_init_data_dir(step)
        when "touch"
          path = resolve_step_path(step, "path")
          path.dirname.mkpath
          FileUtils.touch path
        when "move"
          source = resolve_step_source(step)
          target = resolve_step_path(step, "target")
          target.dirname.mkpath
          destination = step_destination(source, target)
          overwrite = step["overwrite"] == true || step["force"] == true
          raise Errno::EEXIST, "File exists - #{destination}" if step.key?("overwrite") && destination.exist? && !overwrite

          FileUtils.rm_rf destination if overwrite && destination != source && (source.exist? || source.symlink?)
          FileUtils.mv source, target
        when "move_children", "move_contents"
          source = resolve_step_path(step, "source")
          target = resolve_step_path(step, "target")
          target.mkpath
          children = source.children.reject { |child| child == target }
          return if children.empty?

          FileUtils.mv children, target
        when "copy"
          source = resolve_step_source(step)
          target = resolve_step_path(step, "target")
          target.dirname.mkpath
          destination = step_destination(source, target)
          overwrite = step["overwrite"] != false
          raise Errno::EEXIST, "File exists - #{destination}" if destination.exist? && !overwrite

          if step["recursive"] == true
            FileUtils.cp_r source, target, remove_destination: overwrite
          else
            FileUtils.rm_f destination if overwrite && destination.symlink?
            FileUtils.cp source, target
          end
        when "remove"
          paths = step_paths(step, "paths").flat_map { |path| expand_path_glob(path) }
          if step.key?("symlink_target_contains")
            paths = paths.select { |path| path.symlink? && path.readlink.to_s.include?(step_string(step, "symlink_target_contains")) }
          end
          if step.key?("content_contains")
            paths = paths.select { |path| path.file? && path.readable? && path.read.include?(step_string(step, "content_contains")) }
          end
          paths.each do |path|
            step["recursive"] == true ? FileUtils.rm_rf(path) : FileUtils.rm_f(path)
          end
        when "inreplace"
          path = resolve_step_path(step, "path")
          before = expand_template_tokens(step_string(step, "before"))
          after = expand_template_tokens(step_string(step, "after"))
          before = Regexp.new(before, step["regexp_options"] || 0) if step["regexp"] == true
          Utils::Inreplace.inreplace(path, before, after, audit_result: step["skip_audit"] != true,
                                                          global:       step["first_only"] != true)
        when "link_dir"
          source_dir = resolve_step_path(step, "source")
          target_dir = resolve_step_path(step, "target")
          source_dir.find do |source|
            link_target = target_dir / source.relative_path_from(source_dir)
            next if source.basename.to_s == ".DS_Store"
            next if link_target.directory? && !link_target.symlink?

            FileUtils.rm_f(link_target) if link_target.exist? || link_target.symlink?
            if source.symlink? || source.file?
              link_target.parent.install_symlink source
            elsif source.directory?
              link_target.mkpath
            end
          end
        when "link_children"
          target_dir = resolve_step_path(step, "target")
          target_dir.mkpath
          link_prefix = expand_template_tokens(step["prefix"].to_s)
          link_suffix = expand_template_tokens(step["suffix"].to_s)
          resolve_step_path(step, "source").each_child do |source|
            target_dir.install_symlink source => "#{link_prefix}#{source.basename}#{link_suffix}"
          end
        when "symlink"
          target = resolve_step_path(step, "target")
          if step["source_glob"] == true
            sources = expand_path_glob(step_path(step, "source"))
            return if sources.empty?

            if sources.length > 1 || target.directory?
              target.mkpath
              sources.each { |source| create_symlink(source, target / source.basename, step) }
            else
              create_symlink(sources.first, target, step)
            end
          else
            create_symlink(link_source(step_path(step, "source")), target, step)
          end
        when "write"
          content = step["content"]
          raise ArgumentError, "install step write requires content" if content.nil?

          path = resolve_step_path(step, "path")
          if step["overwrite"] == true || !path.exist?
            path.dirname.mkpath
            path.atomic_write(expand_template_tokens(content))
          end
        else
          raise ArgumentError, "unknown file step: #{step.fetch("type")}"
        end
      end

      def guard_matches?(guard)
        return @guard_results[guard] if @guard_results.key?(guard)

        matches = case guard.fetch("condition")
        when "if_exists" then path_spec_exists?(guard)
        when "unless_exists" then !path_spec_exists?(guard)
        when "on"
          case guard.fetch("value")
          when "macos" then Misebrew.macos?
          when "linux" then Misebrew.linux?
          else false
          end
        else false
        end
        @guard_results[guard] = matches
      end

      def run_serialised_command(step)
        command = resolve_command(step_path(step, "command"))
        args = (step["args"] || []).map { |arg| expand_template_tokens(arg) }
        environment = (step["env"] || {}).to_h { |k, v| [k, expand_template_tokens(v.to_s)] }
        input = step.key?("stdin_path") ? resolve_step_path(step, "stdin_path").read : nil
        mode = step.key?("stdout_path") || step["print_stdout"] != true ? "capture" : nil
        mode = "quiet" if mode == "capture" && step["suppress_stderr"] == true && !step.key?("stdout_path")
        out, status = if step.key?("chdir")
          Dir.chdir(resolve_step_path(step, "chdir").to_s) { __mb_run([command.to_s, *args], input, mode, environment) }
        else
          __mb_run([command.to_s, *args], input, mode, environment)
        end
        if !status.zero? && step["allow_failure"] != true
          raise ErrorDuringExecution, "Failure while executing; `#{[command, *args].join(" ")}` exited with #{status}."
        end
        return unless step.key?("stdout_path")
        return unless status.zero?

        output_path = resolve_step_path(step, "stdout_path")
        output_path.dirname.mkpath
        output_path.atomic_write(out)
      end

      def run_terminate_process(step)
        (step["notices"] || []).each { |notice| ohai expand_template_tokens(notice) }
        name = expand_template_tokens(step_string(step, "name"))
        argv = step["match"] == "full" ? ["pkill", "-f", name] : ["killall", name]
        _, status = __mb_run(argv, nil, "quiet")
        return if status.zero?

        opoo expand_template_tokens(step["failure_message"]) if step["failure_message"]
        raise ErrorDuringExecution, "Failure while executing; `#{argv.join(" ")}` exited with #{status}." if step["must_succeed"] == true
      end

      def create_symlink(source, target, step)
        target.dirname.mkpath
        FileUtils.rm_f target if step["force"] == true
        File.symlink source.to_s, target.to_s
      end

      def run_set_permissions(step)
        paths = existing_step_paths(step)
        return if paths.empty?

        args = step["non_recursive"] == true ? [] : ["-R"]
        run_command "chmod", *args, "--", step_string(step, "permissions"), *paths.map(&:to_s)
      end

      def run_uninstall_step(step)
        return if step.fetch("type") != "symlink"
        return if step["uninstall"] != true

        target = resolve_step_path(step, "target")
        return unless target.symlink?
        return if target.readlink.to_s != link_source(step_path(step, "source")).to_s

        FileUtils.rm_f target
      end

      def run_init_data_dir(step)
        using = step_string(step, "using")
        marker = case using
        when "postgresql_initdb" then "PG_VERSION"
        when "mysql_initialize" then "mysql/general_log.CSM"
        when "mariadb_install_db" then "mysql/user.frm"
        else raise ArgumentError, "unknown data directory initialiser: #{using}"
        end
        path = resolve_step_path(step, "path")
        path.mkpath
        return if ENV["HOMEBREW_GITHUB_ACTIONS"].present?
        return if (path / marker).exist?

        bin = context_path("bin")
        prefix = context_path("prefix")
        case using
        when "postgresql_initdb"
          run_command bin / "initdb", "--locale=#{step["locale"] || "en_US.UTF-8"}", "-E", "UTF-8", path
        when "mysql_initialize"
          with_env("TMPDIR" => nil) do
            run_command bin / "mysqld", "--initialize-insecure", "--user=#{ENV.fetch("USER")}", "--basedir=#{prefix}",
                        "--datadir=#{path}", "--tmpdir=/tmp"
          end
        when "mariadb_install_db"
          with_env("TMPDIR" => nil) do
            run_command bin / "mysql_install_db", "--verbose", "--user=#{ENV.fetch("USER")}", "--basedir=#{prefix}",
                        "--datadir=#{path}", "--tmpdir=/tmp"
          end
        end
      end

      def expand_template_tokens(content)
        content.to_s.gsub(/\{\{([A-Za-z_][\w.]*)\}\}/) do |match|
          token = match.delete_prefix("{{").delete_suffix("}}")
          value = case token
          when "HOMEBREW_BREW_FILE" then HOMEBREW_BREW_FILE
          when "HOMEBREW_CELLAR" then HOMEBREW_CELLAR
          when "HOMEBREW_PREFIX" then HOMEBREW_PREFIX
          when "formula_name" then context_value(:name)&.to_s
          when "name" then context_name
          when "arch" then nil
          when "token" then context_value(:token)&.to_s
          when "user" then ENV.fetch("USER", nil)
          when "version" then context_version
          when "version.major" then context_version_major
          when "version.major_minor" then context_version_major_minor
          else
            root_path(token, nil) if CONTENT_PATH_TOKENS.include?(token)
          end
          value.nil? ? match : value.to_s
        end
      end

      def step_path(step, key) = step.fetch(key)
      def step_paths(step, key) = step.fetch(key)
      def existing_step_paths(step) = step_paths(step, "paths").flat_map { |spec| expand_path_glob(spec) }.select(&:exist?)
      def resolve_step_path(step, key) = resolve_path(step_path(step, key))
      def step_string(step, key) = step.fetch(key).to_s

      def resolve_step_source(step)
        source_spec = step_path(step, "source")
        source = resolve_path(source_spec)
        return source if step["source_glob"] != true

        sources = expand_path_glob(source_spec).select { |path| path.exist? || path.symlink? }.uniq
        raise ArgumentError, "install step source glob must match exactly one path: #{source}" if sources.length != 1

        sources.first
      end

      def step_destination(source, target) = target.directory? ? target / source.basename : target

      def expand_path_glob(spec)
        base = spec["base"]
        base = "search_path" if base == "path"
        if base == "search_path"
          path = expand_template_tokens(spec.fetch("path"))
          return ENV.fetch("PATH", "").split(":").flat_map do |directory|
            candidate = Pathname(directory) / path
            candidate.to_s.match?(/[?*\[{]/) ? Pathname.glob(candidate.to_s) : [candidate]
          end
        end
        path = resolve_path(spec).expand_path
        return [path] unless path.to_s.match?(/[?*\[{]/)

        Pathname.glob(path.to_s)
      end

      def path_spec_exists?(spec) = expand_path_glob(spec).any?(&:exist?)
      def context_name = (context_value(:name) || context_value(:token))&.to_s
      def context_version = context_value(:version)&.to_s

      def context_version_major
        v = context_version
        v.blank? ? nil : Version.new(v).major&.to_s
      end

      def context_version_major_minor
        v = context_version
        v.blank? ? nil : Version.new(v).major_minor.to_s
      end

      def resolve_path(spec)
        path = Pathname(expand_template_tokens(spec.fetch("path")))
        base = spec["base"]
        return path.expand_path if base.blank? || base == "absolute"
        return path if base == "relative"

        root_path(base, spec["formula"]) / path
      end

      def resolve_command(spec)
        return expand_template_tokens(spec.fetch("path")) if spec["base"].blank? || spec["base"] == "relative"

        resolve_path(spec)
      end

      def link_source(spec)
        return expand_template_tokens(spec.fetch("path")) if spec["base"] == "relative"

        resolve_path(spec).to_s
      end

      def run_formula_tool(formula, executable, *args)
        tool = Utils::Path.formula_opt_bin(formula) / executable
        raise ArgumentError, "#{formula} is missing required executable: #{tool}" unless tool.executable?

        run_command tool, *args
      end

      def root_path(base, formula)
        case base
        when "home" then context_value(:home) ? context_path(base) : Pathname(Dir.home)
        when "temp" then context_value(:temp) ? context_path(base) : HOMEBREW_TEMP
        when "homebrew_prefix" then HOMEBREW_PREFIX
        when "formula_pkgetc"
          raise ArgumentError, "missing formula for install step base" if formula.blank?

          HOMEBREW_PREFIX / "etc" / Utils.name_from_full_name(formula)
        when "formula_opt_prefix"
          raise ArgumentError, "missing formula for install step base" if formula.blank?

          Utils::Path.formula_opt_prefix(formula)
        else context_path(base)
        end
      end

      def context_path(base)
        value = context_value(base.to_sym)
        raise ArgumentError, "unknown install step base: #{base}" if value.nil?

        Pathname(value.to_s)
      end

      def context_value(method) = @context.respond_to?(method) ? @context.public_send(method) : nil

      def run_command(command, *args, **)
        _, status = __mb_run([command.to_s, *args.map(&:to_s)])
        raise ErrorDuringExecution, "Failure while executing; `#{[command, *args].join(" ")}` exited with #{status}." unless status.zero?
      end

      def run_command_output(command, *args, **)
        out, status = __mb_run([command.to_s, *args.map(&:to_s)], nil, "capture")
        raise ErrorDuringExecution, "Failure while executing; `#{[command, *args].join(" ")}` exited with #{status}." unless status.zero?

        out
      end

      # --- install_steps/formula_actions.rb ---------------------------------

      def run_configure_gcc_runtime
        return unless Misebrew.linux?

        version_major = context_version_major
        raise ArgumentError, "GCC runtime configuration requires a version" if version_major.nil?

        gcc = context_path("bin") / "gcc-#{version_major}"
        libgcc = Pathname(run_command_output(gcc, "-print-libgcc-file-name").strip).dirname
        glibc_installed = Utils::Path.formula_any_version_installed?("glibc")
        glibc_lib = Utils::Path.formula_opt_lib("glibc")
        crtdir = if glibc_installed
          glibc_lib
        else
          Pathname(run_command_output("/usr/bin/cc", "-print-file-name=crti.o").strip).dirname
        end
        FileUtils.ln_sf Dir[crtdir / "*crt?.o"], libgcc
        specs = libgcc / "specs"
        ohai "Creating the GCC specs file: #{specs}"
        FileUtils.rm_f ["#{specs}.orig", specs]
        system_header_dirs = [HOMEBREW_PREFIX / "include"]
        if glibc_installed
          system_header_dirs << Utils::Path.formula_opt_include("glibc")
        else
          target = run_command_output(gcc, "-print-multiarch").strip
          system_header_dirs += [Pathname("/usr/include") / target, Pathname("/usr/include")]
        end
        specs_string = run_command_output(gcc, "-dumpspecs")
        Pathname("#{specs}.orig").write specs_string
        libdir = context_name == "gcc" ? HOMEBREW_PREFIX / "lib/gcc/current" : HOMEBREW_PREFIX / "lib/gcc" / version_major
        link_libgcc = glibc_installed ? "-nostdlib -L#{libgcc} -L#{glibc_lib}" : "+"
        homebrew_rpath = version_major.to_i >= 11
        include_flags = system_header_dirs.map { |p| "-idirafter #{p}" }.join(" ")
        rpath_flag = homebrew_rpath ? "" : " -rpath #{HOMEBREW_PREFIX}/lib"
        rpath_spec = homebrew_rpath ? "*homebrew_rpath:\n-rpath #{HOMEBREW_PREFIX}/lib\n" : ""
        specs_string += <<~EOS
          *cpp_unique_options:
          + -isysroot #{HOMEBREW_PREFIX}/nonexistent #{include_flags}

          *link_libgcc:
          #{link_libgcc} -L#{libdir} -L#{HOMEBREW_PREFIX}/lib

          *link:
          + --dynamic-linker #{HOMEBREW_PREFIX}/lib/ld.so -rpath #{libdir}#{rpath_flag}

          #{rpath_spec}
        EOS
        specs_string = specs_string.gsub(" %o ", "\\0%(homebrew_rpath) ") if homebrew_rpath
        specs.write specs_string
      end

      def run_install_gzipped_executable(step)
        source = resolve_path(step_path(step, "source"))
        return unless source.exist?

        target = resolve_path(step_path(step, "target"))
        target.dirname.mkpath
        temporary_target = target.dirname / ".#{target.basename}.install-step"
        FileUtils.rm_f temporary_target
        begin
          run_command "/bin/sh", "-c", 'gzip -dc "$1" > "$2"', "gunzip", source.to_s, temporary_target.to_s
          FileUtils.rm_f target
          FileUtils.mv temporary_target, target
          source.unlink
        ensure
          FileUtils.rm_f temporary_target
        end
        target.chmod 0755
      end

      def run_configure_glibc_runtime
        (context_path("lib") / "locale").mkpath
        legacy_formula = context_name != "glibc"
        locales = ENV.to_h.filter_map do |key, value|
          next unless key.match?(legacy_formula ? /^LANG$|^LC_/ : /^HOMEBREW_LANG$|^LANG$|^LC_/)
          next if value == "C" || (legacy_formula && value.start_with?("C."))

          value
        end
        locales = (locales + ["en_US.UTF-8"]).sort.uniq
        ohai "Installing locale data for #{locales.join(" ")}"
        locales.each do |locale|
          lang, charmap = locale.split(".", 2)
          next if lang.nil?

          if charmap.present?
            charmap = "UTF-8" if charmap == "utf8"
            run_command context_path("bin") / "localedef", "-i", lang, "-f", charmap, locale
          else
            run_command context_path("bin") / "localedef", "-i", lang, locale
          end
        end
        [[Pathname("/etc/localtime"), context_path("etc") / "localtime"],
         [Pathname("/usr/share/zoneinfo"), context_path("share") / "zoneinfo"]].each do |source, target|
          File.symlink source.to_s, target.to_s if source.exist? && !target.exist?
        end
      end

      # LLVM's clang.cfg files for this macOS (Utils::Clang.write_system_config_files)
      def run_configure_clang_system
        return unless Misebrew.macos?

        macos_version = MacOS.version.to_s
        kernel_version = OS.kernel_version.major.to_s
        raise ArgumentError, "Clang system configuration requires a kernel version" if kernel_version.empty?

        arch = Hardware::CPU.arch
        config_dir = context_path("etc") / "clang"
        arches = [:arm64, :x86_64, :aarch64, arch].uniq
        systems = ["darwin#{kernel_version}", "macosx#{macos_version}"]
        return if arches.all? { |a| systems.all? { |sys| (config_dir / "#{a}-apple-#{sys}.cfg").exist? } }

        config_dir.mkpath
        # MacOS.version > macos_version is never true for the running system
        sysroot = "#{MacOS::CLT::PKG_PATH}/SDKs/MacOSX#{macos_version}.sdk"
        sysroot = "#{MacOS::CLT::PKG_PATH}/SDKs/MacOSX.sdk" if macos_version.empty?
        { "darwin" => kernel_version, "macosx" => macos_version }.each do |system, version|
          arches.each do |target_arch|
            (config_dir / "#{target_arch}-apple-#{system}#{version}.cfg").atomic_write "-isysroot #{sysroot}\n"
          end
        end
      end

      def run_configure_php
        pear_prefix = context_path("pkgshare") / "pear"
        channels = [pear_prefix / ".channels", pear_prefix / ".channels/.alias"]
        channels.select(&:directory?).each { |directory| FileUtils.chmod 0755, directory }
        pear_files = %w[.depdblock .filemap .depdb .lock].map { |file| pear_prefix / file }.select(&:file?)
        pear_files.concat(channels.flat_map { |d| d.directory? ? d.children.select(&:file?) : [] })
        FileUtils.chmod 0644, pear_files unless pear_files.empty?
        pecl_path = HOMEBREW_PREFIX / "lib/php/pecl"
        pecl_path.mkpath
        prefix_pecl = context_path("prefix") / "pecl"
        prefix_pecl.unlink if prefix_pecl.symlink?
        File.symlink pecl_path.to_s, prefix_pecl.to_s unless prefix_pecl.exist?
        php_basename = File.basename(run_command_output(context_path("bin") / "php-config", "--extension-dir").strip)
        (pecl_path / php_basename).mkpath
        version_major_minor = context_version_major_minor
        raise ArgumentError, "PHP configuration requires a version" if version_major_minor.nil?

        pear_dir = context_name == "php" ? "pear" : "pear@#{version_major_minor}"
        pear_path = HOMEBREW_PREFIX / "share" / pear_dir
        FileUtils.cp_r "#{pear_prefix}/.", pear_path
        php_ext_dir = context_path("opt_prefix") / "lib/php" / php_basename
        {
          "php_ini"  => context_path("etc") / "php/#{version_major_minor}/php.ini",
          "php_dir"  => pear_path,
          "doc_dir"  => pear_path / "doc",
          "ext_dir"  => pecl_path / php_basename,
          "bin_dir"  => context_path("opt_prefix") / "bin",
          "data_dir" => pear_path / "data",
          "cfg_dir"  => pear_path / "cfg",
          "www_dir"  => pear_path / "htdocs",
          "man_dir"  => HOMEBREW_PREFIX / "share/man",
          "test_dir" => pear_path / "test",
          "php_bin"  => context_path("opt_prefix") / "bin/php",
        }.each do |key, value|
          value.mkpath if key.end_with?("_dir") && !%w[bin_dir man_dir].include?(key)
          run_command context_path("bin") / "pear", "config-set", key, value, "system"
        end
        run_command context_path("bin") / "pear", "update-channels"
        conf_d_path = context_path("etc") / "php/#{version_major_minor}/conf.d"
        conf_d_path.mkpath
        return unless (php_ext_dir / "opcache.so").exist?

        ext_config_path = conf_d_path / "ext-opcache.ini"
        zend_extension_line = "zend_extension=\"#{php_ext_dir}/opcache.so\""
        if ext_config_path.exist?
          Utils::Inreplace.inreplace(ext_config_path, /^\s*zend_extension\s*=.*$/, zend_extension_line)
        else
          ext_config_path.atomic_write "[opcache]\n#{zend_extension_line}\n"
        end
      end

      def run_bootstrap_cpython
        ENV.delete("PYTHONPATH")
        version_major_minor = context_version_major_minor
        raise ArgumentError, "CPython bootstrap requires a version" if version_major_minor.nil?

        site_packages = HOMEBREW_PREFIX / "lib/python#{version_major_minor}/site-packages"
        lib_cellar = if Misebrew.macos?
          context_path("frameworks") / "Python.framework/Versions/#{version_major_minor}/lib/python#{version_major_minor}"
        else
          context_path("lib") / "python#{version_major_minor}"
        end
        site_packages_cellar = lib_cellar / "site-packages"
        site_packages.mkpath
        FileUtils.rm_rf site_packages_cellar
        site_packages_cellar.parent.install_symlink site_packages
        FileUtils.rm_r Dir[site_packages / "sitecustomize.py[co]"], force: true
        %w[setuptools distribute pip wheel].each do |package|
          FileUtils.rm_r Dir[site_packages / "#{package}[-_.][0-9]*", site_packages / package], force: true
        end
        python = context_path("bin") / "python#{version_major_minor}"
        run_command python, "-Im", "ensurepip"
        bundled = lib_cellar / "ensurepip/_bundled"
        wheels = [
          bundled / "setuptools-*-py3-none-any.whl",
          bundled / "pip-*-py3-none-any.whl",
          context_path("libexec") / "wheel-*-py3-none-any.whl",
        ].map do |pattern|
          matches = Pathname.glob(pattern)
          raise ArgumentError, "CPython bootstrap wheel must match exactly one path: #{pattern}" unless matches.length == 1

          matches.first
        end
        run_command python, "-Im", "pip", "install", "-v", "--no-deps", "--no-index", "--upgrade", "--isolated",
                    "--target=#{site_packages}", *wheels
        FileUtils.mv (site_packages / "bin").children, context_path("bin")
        (site_packages / "bin").rmdir
        FileUtils.rm_r context_path("bin").glob("pip{,3}"), force: true
        FileUtils.mv context_path("bin") / "wheel", context_path("bin") / "wheel#{version_major_minor}"
        {
          "pip"    => "pip#{version_major_minor}",
          "pip3"   => "pip#{version_major_minor}",
          "wheel"  => "wheel#{version_major_minor}",
          "wheel3" => "wheel#{version_major_minor}",
        }.each do |short_name, long_name|
          (context_path("libexec") / "bin").install_symlink (context_path("bin") / long_name).realpath => short_name
        end
        (HOMEBREW_PREFIX / "bin").install_symlink [context_path("bin") / "wheel#{version_major_minor}",
                                                   context_path("bin") / "pip#{version_major_minor}"]
        FileUtils.chmod "u+w", lib_cellar.glob("venv/scripts/**/*").select(&:file?)
      end

      def run_bootstrap_pypy(abi_version)
        pypy = context_path("bin") / "pypy#{abi_version}"
        %w[_sqlite3 _curses syslog gdbm _tkinter].each do |module_name|
          __mb_run([pypy.to_s, "-c", "import #{module_name}"], nil, "quiet")
        end
        site_packages = HOMEBREW_PREFIX / "lib/pypy#{abi_version}/site-packages"
        libexec_site_packages = context_path("libexec") / "lib/pypy#{abi_version}/site-packages"
        scripts_folder = HOMEBREW_PREFIX / "share/pypy#{abi_version}"
        site_packages.mkpath
        FileUtils.touch site_packages / ".keepme"
        FileUtils.rm_rf libexec_site_packages
        libexec_site_packages.parent.install_symlink site_packages
        scripts_folder.mkpath
        (libexec_site_packages.parent / "distutils/distutils.cfg").atomic_write "[install]\ninstall-scripts=#{scripts_folder}\n"
        %w[setuptools pip].each do |package|
          archive = context_path("libexec") / "post-install-resources/#{package}.tar.gz"
          raise ArgumentError, "PyPy bootstrap archive is missing: #{archive}" unless archive.file?

          Dir.mktmpdir("homebrew-pypy-#{package}", HOMEBREW_TEMP) do |temporary_directory|
            temporary_path = Pathname(temporary_directory)
            run_command "tar", "-xf", archive, "-C", temporary_path
            children = temporary_path.children
            source_path = children.length == 1 && children.first.directory? ? children.first : temporary_path
            Dir.chdir(source_path.to_s) do
              run_command pypy, "-s", "setup.py", "--no-user-cfg", "install", "--force", "--verbose"
            end
          end
        end
        context_path("bin").install_symlink scripts_folder / "pip#{abi_version}" => "pip_pypy#{abi_version}"
        prefix_links = [context_path("bin") / "pip_pypy#{abi_version}"]
        if context_name == "pypy3"
          context_path("bin").install_symlink "pip_pypy#{abi_version}" => "pip_pypy3"
          prefix_links << (context_path("bin") / "pip_pypy3")
        end
        (HOMEBREW_PREFIX / "bin").install_symlink prefix_links
      end
    end
  end
end

# --- processes: spawn, fork { exec }, Process, IO.popen, Open3, PTY -------------

class MisebrewExec < Exception; end

# a pipe end (rb_proc.go's __mb_io)
class MisebrewProcIO
  attr_reader :id

  def initialize(id) = @id = id
  def read(length = nil, *) = __mb_io("read", @id, length) || (length ? nil : "")
  def readpartial(length, *) = __mb_io("readpartial", @id, length)
  def read_nonblock(length, *, exception: true) = readpartial(length)
  def gets(*) = __mb_io("gets", @id)
  def readline(*) = gets || raise(EOFError, "end of file reached")
  def readlines(*) = read.lines
  def each_line(*)
    while (line = gets)
      yield line
    end
    self
  end

  def each(*, &) = each_line(&)

  # characters and bytes as they arrive (a PTY's end raises Errno::EIO, as on Linux)
  def each_char
    loop do
      chunk = begin
        __mb_io("readpartial", @id, 4096)
      rescue EOFError
        break
      end
      chunk.each_char { yield it }
    end
    self
  end

  def each_byte(&) = each_char { |c| c.each_byte(&) }
  def chars = (out = []; each_char { out << it }; out)
  def readchar = read(1) || raise(EOFError, "end of file reached")
  def getbyte = read(1)&.ord
  def readbyte = readchar.ord
  def getc = read(1)
  def write(*strings) = strings.sum { __mb_io("write", @id, it.to_s) }
  def print(*strings) = (write(*strings); nil)
  def <<(string) = (write(string); self)
  def puts(*lines) = (write(*(lines.empty? ? ["\n"] : lines.flatten.map { "#{it.to_s.chomp}\n" })); nil)
  def printf(fmt, *args) = print(format(fmt, *args))
  def flush = self
  def sync = true
  def sync=(_) = nil
  def winsize = @misebrew_winsize || [24, 80]
  def winsize=(size)
    @misebrew_winsize = size
    __mb_io("winsize", @id, size[0].to_i, size[1].to_i)
  end
  def close_write = __mb_io("close_write", @id)
  def close = (__mb_io("close", @id) rescue nil)
  def eof? = __mb_io("eof", @id)
  def eof = eof?
  def to_io = self
  def fileno = __mb_io("fileno", @id)
  def to_i = fileno

  # IO#expect (require "expect"): reads until pattern; [buffer, *captures],
  # or nil at a timeout or end of file
  def expect(pattern, timeout = 9_999_999)
    buffer = +""
    deadline = __mb_proc("clock") + timeout.to_f
    loop do
      left = deadline - __mb_proc("clock")
      return nil if left <= 0

      begin
        chunk = __mb_io("readpartial", @id, 1, left)
      rescue EOFError
        return nil
      end
      return nil if chunk.nil?

      buffer += chunk
      if pattern.is_a?(Regexp)
        if (m = buffer.match(pattern))
          result = [buffer, *m.captures]
          return block_given? ? yield(result) : result
        end
      elsif buffer.end_with?(pattern.to_s)
        return block_given? ? yield([buffer]) : [buffer]
      end
    end
  end
end

# what IO.popen yields: the child's stdin and stdout in one object
class MisebrewPopenIO < MisebrewProcIO
  attr_reader :pid

  def initialize(pid, writer, reader)
    @pid = pid
    @writer = writer
    @reader = reader
    super(reader&.id)
  end

  def read(*) = @reader ? @reader.read(*) : raise(IOError, "not opened for reading")
  def readpartial(*) = @reader.readpartial(*)
  def gets(*) = @reader&.gets
  def write(*strings) = @writer ? @writer.write(*strings) : raise(IOError, "not opened for writing")
  def close_write = @writer&.close_write
  def eof? = @reader.nil? || @reader.eof?

  def close
    @writer&.close
    @reader&.close
    Process.wait(@pid)
    nil
  end
end

class MisebrewWaitThread
  attr_reader :pid

  def initialize(pid) = @pid = pid

  def value
    @value ||= begin
      Process.wait(@pid)
      $?
    end
  end

  def join(*) = (value; self)
  def alive? = (f = MISEBREW_FORKS[@pid]) ? (f.thread.alive? || (f.pid && __mb_proc("alive", f.pid))) : __mb_proc("alive", @pid)
  def [](key) = key.to_s == "pid" ? @pid : nil
end

def misebrew_redirect(value)
  case value
  when nil then nil
  when :close, File::NULL then "null"
  when :out, 1, $stdout then "out"
  when Array
    return "out" if value == [:child, :out]

    value.first.to_s
  when MisebrewProcIO then "io:#{value.id}"
  else value.to_s
  end
end

# Kernel#spawn's options as __mb_spawn's
def misebrew_spawn_options(opts)
  out = {}
  opts.each do |key, value|
    case key
    when :out, 1, $stdout then out["out"] = misebrew_redirect(value)
    when :err, 2, $stderr then out["err"] = misebrew_redirect(value) == "out" ? "out" : misebrew_redirect(value)
    when :in, 0, $stdin then out["in"] = misebrew_redirect(value)
    when Array
      target = misebrew_redirect(value)
      both = key.any? { [:out, 1].include?(it) } && key.any? { [:err, 2].include?(it) }
      key.each do |k|
        out["out"] = target if [:out, 1].include?(k)
        out["err"] = (both || target == "out" ? "out" : target) if [:err, 2].include?(k)
      end
    when :chdir then out["chdir"] = value.to_s
    when :pgroup then out["pgroup"] = "1" if value
    when MisebrewProcIO then out["keep"] = [out["keep"], key.id].compact.join(",") # io => io
    end
  end
  out
end

def misebrew_spawn(args, opts = {}, pipes = {})
  args = args.dup
  env = args.first.is_a?(Hash) ? args.shift : nil
  opts = opts.merge(args.pop) if args.last.is_a?(Hash)
  env = env&.to_h { |k, v| [k.to_s, v&.to_s] }
  __mb_spawn(args.flatten.map(&:to_s), env, misebrew_spawn_options(opts).merge(pipes))
end

def spawn(*args, **opts) = misebrew_spawn(args, opts).first

# Kernel#fork: the block runs beside the caller (on a thread, as mise-brew
# has no process to copy); an exec in it starts the command, which the
# fork's pid then stands for in Process.wait and Process.kill
MISEBREW_FORKS = {}

class MisebrewFork
  attr_accessor :pid, :thread, :exit_status
end

def fork(&block)
  raise NotImplementedError, "mise-brew can't run fork without a block" unless block

  f = MisebrewFork.new
  id = 2_000_000_000 + MISEBREW_FORKS.size
  MISEBREW_FORKS[id] = f
  f.thread = Thread.new do
    Thread.current[:misebrew_fork] = { redirects: {} }
    begin
      block.call
      f.exit_status = 0
    rescue MisebrewExec
      ctx = Thread.current[:misebrew_fork]
      f.pid = misebrew_spawn(ctx[:exec], ctx[:redirects]).first
    rescue SystemExit => e
      f.exit_status = e.message[/\d+/].to_i
    end
  end
  # a child that execs at once has started its command when fork returns
  f.thread.join(0.2)
  id
end

def exec(*args)
  if (ctx = Thread.current[:misebrew_fork])
    ctx[:exec] = args
    raise MisebrewExec, "exec"
  end
  _, status = __mb_run(args.flatten.map(&:to_s))
  raise SystemExit, "exit #{status}"
end

# $stdout.reopen / $stderr.reopen inside a fork block
module MisebrewSTDOUTOps
  def self.reopen(target, *)
    ctx = Thread.current[:misebrew_fork]
    ctx[:redirects][:out] = target if ctx
    $stdout
  end

  def self.sync=(_) = nil
  def self.flush = $stdout
end

module MisebrewSTDERROps
  def self.reopen(target, *)
    ctx = Thread.current[:misebrew_fork]
    ctx[:redirects][:err] = target if ctx
    $stderr
  end

  def self.sync=(_) = nil
  def self.flush = $stderr
end

module MisebrewProcessOps
  def self.spawn(*args, **opts) = misebrew_spawn(args, opts).first

  def self.kill(signal, *pids)
    pids.each do |pid|
      if (f = MISEBREW_FORKS[pid.to_i.abs])
        deadline = __mb_proc("clock") + 5
        sleep 0.01 while f.pid.nil? && f.thread.alive? && __mb_proc("clock") < deadline
        if f.pid
          __mb_proc("kill", pid.to_i.negative? ? -f.pid : f.pid, signal)
        else
          f.thread.kill
        end
      else
        __mb_proc("kill", pid.to_i, signal)
      end
    end
    pids.length
  end

  def self.wait(pid = -1, flags = 0)
    if (f = MISEBREW_FORKS[pid.to_i])
      return nil if flags != 0 && f.thread.alive?

      f.thread.join
      if f.pid
        status = __mb_proc("wait", f.pid, flags != 0)
        return status.nil? ? nil : pid
      end
      __mb_proc("status", f.exit_status.to_i)
      return pid
    end
    status = __mb_proc("wait", pid, flags != 0)
    status.nil? ? nil : (pid.positive? ? pid : pid)
  end

  def self.waitpid(pid = -1, flags = 0) = wait(pid, flags)
  def self.wait2(pid = -1, flags = 0) = (w = wait(pid, flags)) && [w, $?]
  def self.waitpid2(pid = -1, flags = 0) = wait2(pid, flags)
  def self.detach(pid) = MisebrewWaitThread.new(pid)
  def self.clock_gettime(*) = __mb_proc("clock")
  def self.getpgid(pid) = pid
end

module MisebrewIOOps
  def self.popen(cmd, mode = "r", **opts)
    args = cmd.is_a?(Array) ? cmd : [cmd.to_s]
    mode = mode.to_s
    pipes = { "out" => mode.include?("r") || mode.include?("+") ? "pipe" : "inherit" }
    pipes["in"] = "pipe" if mode.include?("w") || mode.include?("+")
    pid, stdin, stdout, = misebrew_spawn(args, opts, pipes)
    io = MisebrewPopenIO.new(pid, stdin && MisebrewProcIO.new(stdin), stdout && MisebrewProcIO.new(stdout))
    return io unless block_given?

    begin
      yield io
    ensure
      io.close
    end
  end

  def self.copy_stream(src, dst, *)
    data = src.respond_to?(:read) ? src.read : File.read(src.to_s)
    dst.respond_to?(:write) ? dst.write(data) : File.write(dst.to_s, data)
  end
end

module Open3
  def self.misebrew_popen(cmd, opts, pipes)
    stdin_data = opts.delete(:stdin_data)
    pid, i, o, e = misebrew_spawn(cmd, opts, pipes)
    ios = [i, o, e].map { it && MisebrewProcIO.new(it) }
    if stdin_data
      ios[0].write(stdin_data)
      ios[0].close_write
    end
    [ios, MisebrewWaitThread.new(pid)]
  end

  def self.popen3(*cmd, **opts)
    ios, t = misebrew_popen(cmd, opts, { "in" => "pipe", "out" => "pipe", "err" => "pipe" })
    i, o, e = ios
    return [i, o, e, t] unless block_given?

    begin
      yield i, o, e, t
    ensure
      [i, o, e].each(&:close)
      t.value
    end
  end

  def self.popen2(*cmd, **opts)
    ios, t = misebrew_popen(cmd, opts, { "in" => "pipe", "out" => "pipe" })
    i, o = ios
    return [i, o, t] unless block_given?

    begin
      yield i, o, t
    ensure
      [i, o].each(&:close)
      t.value
    end
  end

  def self.popen2e(*cmd, **opts)
    ios, t = misebrew_popen(cmd, opts, { "in" => "pipe", "out" => "pipe", "err" => "out" })
    i, o = ios
    return [i, o, t] unless block_given?

    begin
      yield i, o, t
    ensure
      [i, o].each(&:close)
      t.value
    end
  end

  def self.capture3(*cmd, stdin_data: nil, **opts)
    ios, t = misebrew_popen(cmd, opts.merge(stdin_data: stdin_data || ""), { "in" => "pipe", "out" => "pipe", "err" => "pipe" })
    i, o, e = ios
    out = o.read
    err = e.read
    [out, err, t.value]
  end

  def self.capture2(*cmd, stdin_data: nil, **opts)
    ios, t = misebrew_popen(cmd, opts.merge(stdin_data: stdin_data || ""), { "in" => "pipe", "out" => "pipe" })
    i, o = ios
    [o.read, t.value]
  end

  def self.capture2e(*cmd, stdin_data: nil, **opts)
    ios, t = misebrew_popen(cmd, opts.merge(stdin_data: stdin_data || ""), { "in" => "pipe", "out" => "pipe", "err" => "out" })
    i, o = ios
    [o.read, t.value]
  end
end

module PTY
  class ChildExited < RuntimeError; end

  def self.spawn(*cmd)
    cmd = cmd.flatten
    env = cmd.first.is_a?(Hash) ? cmd.shift : nil
    cmd = [cmd.first] if cmd.length == 1
    pid, stdin, stdout, = misebrew_spawn([*(env ? [env] : []), *cmd], {}, { "in" => "pipe", "out" => "pipe", "err" => "out", "pty" => "1" })
    r = MisebrewProcIO.new(stdout)
    w = MisebrewProcIO.new(stdin)
    return [r, w, pid] unless block_given?

    begin
      yield r, w, pid
    ensure
      r.close
      w.close
    end
  end

  def self.check(pid, raise_on_exit = false)
    status = __mb_proc("wait", pid, true)
    return nil if status.nil?
    raise ChildExited, "pty - exited: #{pid}" if raise_on_exit

    $?
  end

  def self.open = raise(NotImplementedError, "mise-brew can't open a bare PTY")
end

module Signal
  LIST = { "EXIT" => 0, "HUP" => 1, "INT" => 2, "QUIT" => 3, "KILL" => 9, "USR1" => 10, "USR2" => 12,
           "PIPE" => 13, "ALRM" => 14, "TERM" => 15, "CHLD" => 17, "CONT" => 18, "STOP" => 19 }.freeze
  def self.list = LIST
  def self.trap(*) = nil
end

# --- sockets, Timeout, Digest, SecureRandom ----------------------------------------

class TCPServer
  def self.open(*args, &) = new(*args, &)

  def initialize(host = nil, port = nil)
    host, port = nil, host if port.nil?
    @host = host.to_s.empty? ? "127.0.0.1" : host.to_s
    @host = "127.0.0.1" if @host == "localhost"
    @id, @port = __mb_net("listen", @host, port || 0)
  end

  def addr(*) = ["AF_INET", @port, @host, @host]
  def local_address = Addrinfo.new(@host, @port)
  def accept = MisebrewProcIO.new(__mb_net("accept", @id))
  def close = __mb_net("close", @id)
  def closed? = false
end

class Addrinfo
  attr_reader :ip_address, :ip_port

  def initialize(host, port)
    @ip_address = host
    @ip_port = port
  end
end

class TCPSocket < MisebrewProcIO
  def self.open(host, port, *)
    socket = new(host, port)
    return socket unless block_given?

    begin
      yield socket
    ensure
      socket.close
    end
  end

  def initialize(host, port, *)
    super(__mb_net("connect", host.to_s == "localhost" ? "127.0.0.1" : host.to_s, port))
  end
end

class Socket
  def self.gethostname = __mb_run(["hostname"], nil, "capture").first.chomp
  def self.tcp(host, port, *, &) = TCPSocket.open(host, port, &)
end

module Timeout
  class Error < RuntimeError; end
  class ExitException < Exception; end

  def self.timeout(seconds, klass = nil, message = nil)
    return yield(seconds) if seconds.nil? || seconds.zero?

    previous = __mb_deadline(seconds)
    begin
      yield seconds
    rescue Timeout::Error => e
      raise klass, (message || "execution expired") if klass

      raise e
    ensure
      previous.nil? ? __mb_deadline(nil) : __mb_deadline(nil, previous)
    end
  end
end

module Digest
  class Base
    def self.hexdigest(data) = __mb_digest(name.split("::").last, data.to_s)
    def self.file(path) = new(__mb_digest(name.split("::").last, path.to_s, true))
    def self.digest(data) = [hexdigest(data)].pack("H*")

    def initialize(hex = nil) = @hex = hex
    def hexdigest = @hex
    def to_s = @hex
    def ==(other) = other.to_s == @hex
  end

  class SHA256 < Base; end
  class SHA512 < Base; end
  class SHA384 < Base; end
  class SHA1 < Base; end
  class MD5 < Base; end
end

module SecureRandom
  def self.hex(n = 16) = __mb_random(n)
  def self.random_number(n = 0) = n.is_a?(Integer) && n.positive? ? __mb_random(8).to_i(16) % n : __mb_random(7).to_i(16) / 72_057_594_037_927_936.0
  def self.alphanumeric(n = 16) = __mb_random(n).chars.each_slice(2).map { |a, b| ("A".."Z").to_a.concat(("a".."z").to_a, ("0".."9").to_a)[(a + b).to_i(16) % 62] }.join

  def self.uuid
    h = __mb_random(16)
    "#{h[0, 8]}-#{h[8, 4]}-4#{h[13, 3]}-#{(h[16, 1].to_i(16) & 3 | 8).to_s(16)}#{h[17, 3]}-#{h[20, 12]}"
  end

  def self.base64(n = 16) = [[__mb_random(n)].pack("H*")].pack("m0")
end

class Random
  def self.rand(*args) = Kernel.rand(*args)
  def self.new_seed = __mb_random(8).to_i(16)
  def initialize(*) = nil
  def rand(*args) = Kernel.rand(*args)
  def bytes(n) = [__mb_random(n)].pack("H*")
end

module Superenv
  def self.shims_path = Pathname.new(MISEBREW_SHIMS_PATH)
  def self.bin = shims_path
end

module Utils
  module Gzip
    # gzip -n: reproducible, without the name and time stamp
    def self.compress(*paths, reproducible: true, mtime: nil)
      paths.flatten.map do |path|
        __mb_run(["gzip", "-n", "-9", "-f", path.to_s])
        Pathname.new("#{path}.gz")
      end
    end

    def self.compress_with_options(path, output: "#{path}.gz", **)
      __mb_run(["/bin/sh", "-c", 'gzip -n -9 -c "$1" > "$2" && rm -f "$1"', "gzip", path.to_s, output.to_s])
      Pathname.new(output)
    end
  end
end

HOMEBREW_MACOS_OLDEST_SUPPORTED = "14"
HOMEBREW_MACOS_OLDEST_ALLOWED = "14"

# MacOS::CLT and MacOS::Xcode (os/mac/xcode.rb)
module MisebrewMacOSCLT
  PKG_PATH = "/Library/Developer/CommandLineTools"

  def self.installed? = Misebrew.macos? && File.directory?("#{PKG_PATH}/usr/bin")
  def self.sdk_path(*) = installed? && File.directory?("#{PKG_PATH}/SDKs/MacOSX.sdk") ? Pathname.new("#{PKG_PATH}/SDKs/MacOSX.sdk") : nil

  def self.version
    return Version.new("0") unless installed?

    out, = __mb_run(["pkgutil", "--pkg-info=com.apple.pkg.CLTools_Executables"], nil, "capture")
    Version.new(out[/version: (\S+)/, 1] || "0")
  end

  def self.provides_sdk? = !sdk_path.nil?
end

module MisebrewMacOSXcode
  def self.prefix
    return nil unless Misebrew.macos?

    out, status = __mb_run(["xcode-select", "-p"], nil, "capture")
    path = out.chomp
    return nil if !status.zero? || path.empty? || path.start_with?(MisebrewMacOSCLT::PKG_PATH)

    Pathname.new(path)
  end

  def self.installed? = !prefix.nil?
  def self.sdk_path(*) = installed? ? prefix / "Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk" : nil
  def self.toolchain_path = installed? ? prefix / "Toolchains/XcodeDefault.xctoolchain" : nil

  def self.version
    return Version.new("0") unless installed?

    out, = __mb_run(["xcodebuild", "-version"], nil, "capture")
    Version.new(out[/Xcode (\S+)/, 1] || "0")
  end
end

# MachO::Tools (ruby-macho), through otool and install_name_tool
module MachO
  module Tools
    def self.dylibs(filename)
      out, = __mb_run(["otool", "-L", filename.to_s], nil, "capture")
      id, = __mb_run(["otool", "-D", filename.to_s], nil, "capture")
      own = id.lines[1]&.strip
      out.lines.drop(1).filter_map { |l| l[/^\s+(\S.*?) \(compatibility/, 1] }.reject { it == own }
    end

    def self.dylib_id(filename)
      out, = __mb_run(["otool", "-D", filename.to_s], nil, "capture")
      out.lines[1]&.strip
    end

    def self.change_install_name(filename, old_name, new_name, **) = misebrew_tool(filename, "-change", old_name, new_name)
    def self.change_dylib_id(filename, new_id, **) = misebrew_tool(filename, "-id", new_id)
    def self.add_rpath(filename, path, **) = misebrew_tool(filename, "-add_rpath", path)
    def self.delete_rpath(filename, path, **) = misebrew_tool(filename, "-delete_rpath", path)
    def self.change_rpath(filename, old, new, **) = misebrew_tool(filename, "-rpath", old, new)

    def self.misebrew_tool(filename, *args)
      _, status = __mb_run(["install_name_tool", *args.map(&:to_s), filename.to_s], nil, "merge")
      raise ErrorDuringExecution, "install_name_tool #{args.join(" ")} #{filename} failed" unless status.zero?

      __mb_run(["codesign", "--sign", "-", "--force", "--preserve-metadata=entitlements,requirements,flags,runtime", filename.to_s], nil, "quiet") if Hardware::CPU.arm?
    end
  end
end

class Formula
  # Homebrew::InstallSteps.change_dylib_id, as a formula method
  def change_dylib_id(source, id, resolve_source: false)
    source = Pathname(source)
    source = source.realpath if resolve_source
    MachO::Tools.change_dylib_id(source, id.to_s)
  end
end

module Encoding
  UTF_8 = "UTF-8"
  ASCII_8BIT = "ASCII-8BIT"
  BINARY = "ASCII-8BIT"
  US_ASCII = "US-ASCII"
end

module MisebrewIOWaitReadable; end

# --- threads (rb_thread.go) ---------------------------------------------------

MISEBREW_THREADS = {}

class Thread
  attr_accessor :report_on_exception, :abort_on_exception, :name, :priority

  def self.start(*args, &) = new(*args, &)
  def self.fork(*args, &) = new(*args, &)
  def self.current = (id = __mb_thread("current")) ? MISEBREW_THREADS[id] : main
  def self.main = @misebrew_main ||= MisebrewMainThread.new
  def self.pass = nil
  def self.list = [main, *MISEBREW_THREADS.values.select(&:alive?)]
  def self.report_on_exception=(_) = nil
  def self.abort_on_exception=(_) = nil

  def initialize(*args, &block)
    raise ThreadError, "must be called with a block" unless block

    @locals = {}
    @report_on_exception = true
    @id = __mb_thread("new") { block.call(*args) }
    MISEBREW_THREADS[@id] = self
    __mb_thread("start", @id)
  end

  def join(limit = nil) = __mb_thread("join", @id, limit) ? self : nil
  def value = __mb_thread("value", @id)
  def kill = (__mb_thread("kill", @id); self)
  def terminate = kill
  def exit = kill
  def alive? = __mb_thread("alive", @id)
  def stop? = !alive?
  def status = alive? ? "run" : false
  def [](key) = @locals[key.to_sym]
  def []=(key, value)
    @locals[key.to_sym] = value
  end
  def key?(key) = @locals.key?(key.to_sym)
  def thread_variable_get(key) = self[key]
  def thread_variable_set(key, value) = (self[key] = value)
  def wakeup = self
  def run = self
end

class MisebrewMainThread < Thread
  def initialize = @locals = {}
  def join(*) = self
  def value = nil
  def kill = raise(ThreadError, "can't kill the main thread")
  def alive? = true
end

class Mutex
  def initialize = @locked = false
  def lock = (@locked = true; self)
  def unlock = (@locked = false; self)
  def try_lock = @locked ? false : (@locked = true)
  def locked? = @locked
  def owned? = @locked

  def synchronize
    sleep 0.01 while @locked
    @locked = true
    begin
      yield
    ensure
      @locked = false
    end
  end
end

class ClosedQueueError < StopIteration; end

class Queue
  def initialize(items = []) = (@items = items.to_a.dup; @closed = false)
  def push(item) = (raise(ClosedQueueError, "queue closed") if @closed; @items << item; self)
  def <<(item) = push(item)
  def enq(item) = push(item)
  def close = (@closed = true; self)
  def closed? = @closed
  def size = @items.size
  def length = size
  def empty? = @items.empty?
  def clear = @items.clear
  def num_waiting = 0

  def pop(non_block = false, timeout: nil)
    deadline = timeout && (__mb_proc("clock") + timeout)
    while @items.empty?
      raise ThreadError, "queue empty" if non_block
      return nil if @closed
      return nil if deadline && __mb_proc("clock") >= deadline

      sleep 0.01
    end
    @items.shift
  end

  def shift(*, **) = pop(*, **)
  def deq(*, **) = pop(*, **)
end

SizedQueue = Queue

# --- YAML (rb_stdlib.go) ------------------------------------------------------

module Psych
  class Exception < RuntimeError; end
  class SyntaxError < Psych::Exception; end
  class DisallowedClass < Psych::Exception; end
  class BadAlias < Psych::Exception; end

  def self.load(yaml, permitted_classes: [], permitted_symbols: [], aliases: false, filename: nil,
                fallback: nil, symbolize_names: false, freeze: false, **)
    yaml = yaml.read if yaml.respond_to?(:read)
    __mb_yaml("load", yaml.to_s, symbolize_names)
  end

  def self.safe_load(yaml, *, **kw) = load(yaml, **kw)
  def self.unsafe_load(yaml, **kw) = load(yaml, **kw)
  def self.load_file(path, **kw) = load(File.read(path.to_s), **kw)
  def self.safe_load_file(path, **kw) = load_file(path, **kw)
  def self.unsafe_load_file(path, **kw) = load_file(path, **kw)
  def self.parse(yaml) = load(yaml)

  def self.load_stream(yaml)
    docs = yaml.to_s.split(/^---\s*$/).reject { it.strip.empty? }.map { load(it) }
    block_given? ? docs.each { yield it } : docs
  end

  def self.dump(object, io = nil, **)
    out = __mb_yaml("dump", object)
    return out unless io

    io.write(out)
    io
  end

  def self.safe_dump(object, *, **) = dump(object)
end

YAML = Psych

module MisebrewObjectExt
  def to_yaml(**) = YAML.dump(self)
end

# --- REXML (rb_stdlib.go) -----------------------------------------------------

module REXML
  class ParseException < RuntimeError; end

  def self.misebrew_node(id)
    return nil if id.nil?

    __mb_xml("is_text", id) ? Text.new(id) : Element.new(id)
  end

  class Text
    attr_reader :misebrew_id

    def initialize(id) = @misebrew_id = id
    def value = __mb_xml("string", @misebrew_id)
    def to_s = value
    def parent = REXML.misebrew_node(__mb_xml("parent", @misebrew_id))
    def ==(other) = other.is_a?(Text) ? other.misebrew_id == @misebrew_id : value == other.to_s
    def inspect = value.inspect
    def node_type = :text
  end

  class Attribute
    attr_reader :name, :value

    def initialize(name, value)
      @name = name
      @value = value
    end

    def to_s = @value
    def to_string = "#{@name}='#{@value}'"
    def prefix = @name.include?(":") ? @name.split(":").first : ""
    def expanded_name = @name
    def ==(other) = other.is_a?(Attribute) ? other.name == @name && other.value == @value : @value == other
    def inspect = "#{@name}='#{@value}'"
    def node_type = :attribute
  end

  class Attributes
    include Enumerable

    def initialize(hash) = @hash = hash
    def [](name) = @hash[name.to_s]
    def get_attribute(name) = @hash.key?(name.to_s) ? Attribute.new(name.to_s, @hash[name.to_s]) : nil
    def each(&) = @hash.each(&)
    def each_attribute = @hash.each { |k, v| yield Attribute.new(k, v) }
    def key?(name) = @hash.key?(name.to_s)
    def size = @hash.size
    def length = size
    def empty? = @hash.empty?
    def to_h = @hash.dup
    def keys = @hash.keys
    def values = @hash.values
  end

  module XPath
    def self.match(node, path, namespaces = nil, _variables = {})
      kind, values = __mb_xml("xpath", node.misebrew_id, path.to_s, namespaces || {})
      case kind
      when "string" then values
      when "attrs" then values.map { Attribute.new(path.to_s.split("@").last, it) }
      else values.map { REXML.misebrew_node(it) }
      end
    end

    def self.first(node, path, namespaces = nil, variables = {}) = match(node, path, namespaces, variables).first
    def self.each(node, path, namespaces = nil, variables = {}, &) = match(node, path, namespaces, variables).each(&)
  end

  class Elements
    include Enumerable

    def initialize(element) = @element = element

    def [](index, name = nil)
      if index.is_a?(Integer)
        list = name ? to_a(name) : @element.misebrew_elements
        index.positive? ? list[index - 1] : nil
      else
        to_a(index).first
      end
    end

    def to_a(xpath = nil) = xpath ? XPath.match(@element, xpath).grep(Element) : @element.misebrew_elements
    def each(xpath = nil, &) = to_a(xpath).each(&)
    def size = @element.misebrew_elements.size
    def length = size
    def empty? = size.zero?
    def first = to_a.first
    def collect(xpath = nil, &) = to_a(xpath).map(&)
    def inject(xpath = nil, initial = nil, &) = to_a(xpath).inject(initial, &)
  end

  class Element
    attr_reader :misebrew_id

    def initialize(id) = @misebrew_id = id
    def name = __mb_xml("local", @misebrew_id)
    def prefix = __mb_xml("prefix", @misebrew_id)
    def expanded_name = __mb_xml("name", @misebrew_id)
    def namespace(_prefix = nil) = __mb_xml("namespace", @misebrew_id)
    def attributes = Attributes.new(__mb_xml("attributes", @misebrew_id))
    def attribute(name, _namespace = nil) = attributes.get_attribute(name)
    def [](name) = name.is_a?(Integer) ? children[name] : attributes[name]
    def text(path = nil) = path ? elements[path]&.text : __mb_xml("text", @misebrew_id)
    def get_text(path = nil)
    return elements[path]&.get_text if path

    id = __mb_xml("nodes", @misebrew_id).find { __mb_xml("is_text", it) }
    id && Text.new(id)
  end
    def texts = __mb_xml("nodes", @misebrew_id).select { __mb_xml("is_text", it) }.map { Text.new(it) }
    def elements = Elements.new(self)
    def misebrew_elements = __mb_xml("children", @misebrew_id).map { Element.new(it) }
    def children = __mb_xml("nodes", @misebrew_id).map { REXML.misebrew_node(it) }
    def each_element(xpath = nil, &) = elements.each(xpath, &)
    def get_elements(xpath) = XPath.match(self, xpath).grep(Element)
    def each_recursive(&block)
      misebrew_elements.each do |e|
        block.call(e)
        e.each_recursive(&block)
      end
    end
    def each_element_with_attribute(key, value = nil, max = 0, name = nil)
      found = elements.to_a(name).select { |e| e.attributes.key?(key) && (value.nil? || e.attributes[key] == value) }
      found = found.first(max) if max.positive?
      found.each { yield it }
    end
    def has_elements? = !misebrew_elements.empty?
    def has_text? = !text.to_s.empty?
    def has_attributes? = !attributes.empty?
    def parent = (id = __mb_xml("parent", @misebrew_id)) && Element.new(id)
    def root = (p = parent) && p.parent ? p.root : self
    def document = (p = parent) ? p.document : self
    def ==(other) = other.is_a?(Element) && other.misebrew_id == @misebrew_id
    def to_s = "<#{expanded_name}/>"
    def inspect = "<#{expanded_name}#{attributes.map { |k, v| " #{k}='#{v}'" }.join}> ... </>"
    def node_type = :element
    def xpath = "/#{expanded_name}"
  end

  class Document < Element
    def initialize(source = nil, _context = {})
      source = source.read if source.respond_to?(:read)
      super(__mb_xml("parse", source.to_s))
    end

    def root = misebrew_elements.first
    def name = ""
    def expanded_name = ""
    def document = self
    def version = "1.0"
    def encoding = "UTF-8"
    def node_type = :document
  end
end

# --- OpenSSL::X509 (rb_stdlib.go) ---------------------------------------------

module OpenSSL
  class OpenSSLError < StandardError; end

  module PKey
    class PKeyError < OpenSSL::OpenSSLError; end

    class PKey
      def initialize(der) = @der = der
      def public_to_der = @der
      def to_der = @der
      def public_to_pem = "-----BEGIN PUBLIC KEY-----\n#{[@der].pack("m0").scan(/.{1,64}/).join("\n")}\n-----END PUBLIC KEY-----\n"
    end
  end

  module X509
    class CertificateError < OpenSSL::OpenSSLError; end

    class Name
      def initialize(name) = @name = name
      def to_s(*) = @name
      def to_a = @name.split("/").drop(1).map { it.split("=", 2) }
      def ==(other) = other.to_s == @name
    end

    class Certificate
      def self.load_file(path) = load(File.read(path.to_s))
      def self.load(data) = __mb_x509("load", data.to_s).map { new(it) }

      def initialize(data = nil)
        @cert = data.is_a?(Hash) ? data : __mb_x509("load", data.to_s, true).first
      end

      def to_pem = @cert["pem"]
      def to_s = to_pem
      def to_der = @cert["der"]
      def public_key = OpenSSL::PKey::PKey.new(@cert["spki"])
      def subject = Name.new(@cert["subject"])
      def issuer = Name.new(@cert["issuer"])
      def not_before = Time.at(@cert["not_before"]).utc
      def not_after = Time.at(@cert["not_after"]).utc
      def serial = @cert["serial"].to_i
      def ==(other) = other.is_a?(Certificate) && other.to_der == to_der
    end
  end
end

# --- Date (on Time) -----------------------------------------------------------

class Date
  include Comparable

  class Error < ArgumentError; end

  ABBR_DAYNAMES = %w[Sun Mon Tue Wed Thu Fri Sat].freeze
  DAYNAMES = %w[Sunday Monday Tuesday Wednesday Thursday Friday Saturday].freeze
  ABBR_MONTHNAMES = [nil, *%w[Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec]].freeze
  MONTHNAMES = [nil, *%w[January February March April May June July August September October November December]].freeze

  def self.today = new(*Time.now.strftime("%Y %m %d").split.map(&:to_i))

  def self.parse(string, *)
    t = __mb_fs("parse_time", string.to_s, true)
    raise Date::Error, "invalid date" if t.nil?

    misebrew_at(t)
  end

  def self.iso8601(string, *) = parse(string)
  def self.strptime(string, *) = parse(string)
  def self.valid_date?(y, m, d) = (Date.new(y, m, d).day == d rescue false)
  def self.misebrew_at(t) = new(*Time.at(t).utc.strftime("%Y %m %d %H %M %S").split.map(&:to_i))

  def initialize(year = -4712, month = 1, day = 1, hour = 0, minute = 0, second = 0, *)
    @t = __mb_fs("mktime", year, month, day, hour, minute, second, true)
  end

  def misebrew_t = @t
  def to_time = Time.at(@t)
  def strftime(format = "%F") = __mb_fs("strftime", format.to_s, @t, true)
  def year = strftime("%Y").to_i
  def month = strftime("%m").to_i
  def mon = month
  def day = strftime("%d").to_i
  def mday = day
  def wday = strftime("%w").to_i
  def yday = strftime("%j").to_i
  def iso8601 = strftime("%Y-%m-%d")
  def xmlschema = iso8601
  def to_s = iso8601
  def inspect = "#<Date: #{self}>"
  def to_date = Date.new(year, month, day)
  def jd = (@t / 86_400).floor + 2_440_588
  def +(other) = Date.misebrew_at(@t + (other.to_f * 86_400))
  def -(other) = other.is_a?(Date) ? ((@t - other.misebrew_t) / 86_400).round : self + -other
  def >>(other) = Date.new(year + ((month - 1 + other) / 12), ((month - 1 + other) % 12) + 1, day)
  def <<(other) = self >> -other
  def next_day(n = 1) = self + n
  def prev_day(n = 1) = self - n
  def next_month(n = 1) = self >> n
  def prev_month(n = 1) = self << n
  def next_year(n = 1) = self >> (12 * n)
  def prev_year(n = 1) = self << (12 * n)
  def <=>(other) = other.is_a?(Date) ? @t <=> other.misebrew_t : nil
  def ==(other) = other.is_a?(Date) && @t == other.misebrew_t
  def eql?(other) = self == other
  def hash = @t.hash
  def leap? = (year % 4).zero? && (!(year % 100).zero? || (year % 400).zero?)
  def saturday? = wday == 6
  def sunday? = wday.zero?
end

class DateTime < Date
  def self.now = misebrew_at(Time.now.to_f)
  def hour = strftime("%H").to_i
  def minute = strftime("%M").to_i
  def min = minute
  def second = strftime("%S").to_i
  def sec = second
  def iso8601 = strftime("%Y-%m-%dT%H:%M:%S+00:00")
  def to_s = iso8601
  def to_date = Date.new(year, month, day)
end

class Time
  def self.parse(string, *)
    t = __mb_fs("parse_time", string.to_s, false)
    raise ArgumentError, "no time information in #{string.inspect}" if t.nil?

    new(t, false)
  end

  def self.iso8601(string) = parse(string)
  def self.mktime(year, month = 1, day = 1, hour = 0, minute = 0, second = 0) = new(__mb_fs("mktime", year, month, day, hour, minute, second, false), false)
  def self.local(*) = mktime(*)
  def self.utc(year, month = 1, day = 1, hour = 0, minute = 0, second = 0) = new(__mb_fs("mktime", year, month, day, hour, minute, second, true), true)
  def self.gm(*) = utc(*)
  def to_date = Date.new(year, month, day)
  def wday = strftime("%w").to_i
  def yday = strftime("%j").to_i
end

# --- URI and ERB::Util (rb_stdlib.go) -----------------------------------------

module URI
  class Error < StandardError; end
  class InvalidURIError < URI::Error; end
  class InvalidComponentError < URI::Error; end

  class Generic
    attr_accessor :scheme, :host, :port, :path, :query, :fragment, :user, :password, :opaque

    def initialize(string)
      @string = string.to_s
      parts = __mb_url("parse", @string)
      @scheme = parts["scheme"]
      @host = parts["host"]
      @port = parts["port"]
      @path = parts["path"].to_s
      @query = parts["query"]
      @fragment = parts["fragment"]
      @user = parts["user"]
      @password = parts["password"]
      @opaque = parts["opaque"]
    end

    def hostname = @host
    def userinfo = @user && (@password ? "#{@user}:#{@password}" : @user)
    def request_uri = @query ? "#{@path.empty? ? "/" : @path}?#{@query}" : (@path.empty? ? "/" : @path)
    def absolute? = !@scheme.nil?
    def relative? = @scheme.nil?
    def default_port = { "http" => 80, "https" => 443, "ftp" => 21 }[@scheme]

    def to_s
      s = +""
      s << "#{@scheme}:" if @scheme
      if @opaque
        s << @opaque
      else
        if @host
          s << "//"
          s << "#{userinfo}@" if userinfo
          s << (@host.include?(":") ? "[#{@host}]" : @host)
          s << ":#{@port}" if @port && @port != default_port
        end
        s << @path.to_s
      end
      s << "?#{@query}" if @query
      s << "##{@fragment}" if @fragment
      s
    end

    def to_str = to_s
    def inspect = "#<#{self.class.name} #{self}>"
    def ==(other) = other.to_s == to_s
    def +(other) = URI.join(to_s, other.to_s)
    def merge(other) = self + other
    def route_to(other) = URI.parse(other.to_s)
    def dup = URI.parse(to_s)
  end

  class HTTP < Generic; end
  class HTTPS < HTTP; end
  class FTP < Generic; end

  def self.parse(string)
    klass = { "http" => HTTP, "https" => HTTPS, "ftp" => FTP, "file" => Generic }[string.to_s[/\A([a-z][a-z0-9+.-]*):/i, 1]&.downcase]
    (klass || Generic).new(string)
  end

  def self.join(base, *rest)
    rest.inject(parse(base)) { |uri, ref| parse(__mb_url("join", uri.to_s, ref.to_s)) }
  end

  def self.encode_www_form_component(string, *) = __mb_url("form_escape", string.to_s)
  def self.decode_www_form_component(string, *) = __mb_url("form_unescape", string.to_s)
  def self.encode_uri_component(string, *) = __mb_url("form_escape", string.to_s).gsub("+", "%20")
  def self.decode_uri_component(string, *) = __mb_url("unescape", string.to_s)
  def self.decode_www_form(query, *, **) = __mb_url("decode_form", query.to_s)

  def self.encode_www_form(form, *)
    form.map do |k, v|
      next encode_www_form_component(k) if v.nil?

      Array(v).map { "#{encode_www_form_component(k)}=#{encode_www_form_component(it)}" }.join("&")
    end.join("&")
  end

  def self.extract(string, schemes = nil)
    found = string.to_s.scan(%r{[a-z][a-z0-9+.-]*://[^\s<>"]+}i)
    schemes ? found.select { Array(schemes).include?(it[/\A[^:]+/]) } : found
  end

  def self.regexp(*) = %r{[a-z][a-z0-9+.-]*://[^\s<>"]+}i
  def self.open(*) = raise(NotImplementedError, "mise-brew can't run open-uri; use curl")

  module DEFAULT_PARSER
    def self.escape(string, *) = __mb_url("escape", string.to_s).gsub(/%(2F|3A|40|3F|3D|26|2B|24|2C|3B|23|5B|5D|21|27|28|29|2A)/) { [Regexp.last_match(1)].pack("H*") }
    def self.unescape(string, *) = __mb_url("unescape", string.to_s)
    def self.parse(string) = URI.parse(string)
    def self.make_regexp(*) = URI.regexp
  end

  RFC2396_PARSER = DEFAULT_PARSER
end

def URI(string) = string.is_a?(URI::Generic) ? string : URI.parse(string)

class ERB
  module Util
    def self.url_encode(string) = __mb_url("escape", string.to_s)
    def self.u(string) = url_encode(string)
    def self.html_escape(string) = string.to_s.gsub("&", "&amp;").gsub("<", "&lt;").gsub(">", "&gt;").gsub('"', "&quot;").gsub("'", "&#39;")
    def self.h(string) = html_escape(string)
  end

  def initialize(*, **) = raise(NotImplementedError, "mise-brew can't run ERB templates")
end

module CGI
  def self.escape(string) = __mb_url("form_escape", string.to_s)
  def self.unescape(string) = __mb_url("form_unescape", string.to_s)
  def self.escapeHTML(string) = ERB::Util.html_escape(string)
  def self.escape_html(string) = escapeHTML(string)
  def self.unescapeHTML(string) = string.to_s.gsub("&lt;", "<").gsub("&gt;", ">").gsub("&quot;", '"').gsub("&#39;", "'").gsub("&amp;", "&")
end

# --- Set ----------------------------------------------------------------------

class Set
  include Enumerable

  def self.[](*items) = new(items)

  def initialize(items = nil, &block)
    @hash = {}
    return if items.nil?

    items.each { |item| add(block ? block.call(item) : item) }
  end

  def add(item) = (@hash[item] = true; self)
  def <<(item) = add(item)
  def add?(item) = include?(item) ? nil : add(item)
  def delete(item) = (@hash.delete(item); self)
  def delete?(item) = include?(item) ? delete(item) : nil
  def delete_if = (to_a.each { delete(it) if yield(it) }; self)
  def select!(&) = (to_a.each { delete(it) unless yield(it) }; self)
  def reject!(&) = delete_if(&)
  def keep_if(&) = select!(&)
  def include?(item) = @hash.key?(item)
  def member?(item) = include?(item)
  def ===(item) = include?(item)
  def contain?(item) = include?(item)
  def each(&block)
    return to_a.each unless block

    @hash.each_key(&block)
    self
  end
  def size = @hash.size
  def length = size
  def count(*args, &) = args.empty? && !block_given? ? size : to_a.count(*args, &)
  def empty? = @hash.empty?
  def any?(*args, &) = args.empty? && !block_given? ? !empty? : to_a.any?(*args, &)
  def to_a = @hash.keys
  def to_set = self
  def dup = Set.new(to_a)
  def clear = (@hash.clear; self)
  def merge(*enums) = (enums.each { |e| e.each { add(it) } }; self)
  def |(other) = dup.merge(other)
  def union(other) = self | other
  def +(other) = self | other
  def &(other) = Set.new(to_a.select { other.include?(it) })
  def intersection(other) = self & other
  def -(other) = Set.new(to_a.reject { other.include?(it) })
  def difference(other) = self - other
  def ^(other) = (self | other) - (self & other)
  def subset?(other) = all? { other.include?(it) }
  def <=(other) = subset?(other)
  def superset?(other) = other.all? { include?(it) }
  def >=(other) = superset?(other)
  def proper_subset?(other) = subset?(other) && size < other.size
  def proper_superset?(other) = superset?(other) && size > other.size
  def intersect?(other) = other.any? { include?(it) }
  def disjoint?(other) = !intersect?(other)
  def ==(other) = other.is_a?(Set) && size == other.size && subset?(other)
  def eql?(other) = self == other
  def hash = to_a.sort_by(&:to_s).hash
  def map!(&block) = (items = to_a.map(&block); clear; merge(items))
  def collect!(&) = map!(&)
  def freeze = self
  def to_s = "#<Set: {#{to_a.map(&:inspect).join(", ")}}>"
  def inspect = to_s
  def first(*n) = n.empty? ? to_a.first : to_a.first(*n)
  def min(*, &) = to_a.min(*, &)
  def max(*, &) = to_a.max(*, &)
  def sort(&) = to_a.sort(&)
  def sort_by(&) = to_a.sort_by(&)
end

SortedSet = Set

module MisebrewEnumerableExt
  def to_set(&) = Set.new(self, &)
end

# --- Find ---------------------------------------------------------------------

module Find
  class MisebrewPrune < Exception; end

  def self.prune = raise(MisebrewPrune)

  def self.find(*paths, ignore_error: true, &block)
    unless block
      found = []
      find(*paths, ignore_error:) { found << it }
      return found
    end

    paths.each do |path|
      start = path.to_s
      raise Errno::ENOENT, start unless File.exist?(start) || File.symlink?(start)

      stack = [start]
      until stack.empty?
        file = stack.shift
        pruned = false
        begin
          block.call(file.dup)
        rescue MisebrewPrune
          pruned = true
        end
        next if pruned
        next if !File.directory?(file) || File.symlink?(file)

        children = begin
          Dir.children(file).sort
        rescue SystemCallError
          raise unless ignore_error

          []
        end
        stack = children.map { File.join(file, it) } + stack
      end
    end
    nil
  end

  def find(*paths, **, &) = Find.find(*paths, **, &)
  def prune = Find.prune
end

# --- UNIX sockets (rb_net.go) ---------------------------------------------------

class UNIXSocket < MisebrewProcIO
  def self.open(path)
    socket = new(path)
    return socket unless block_given?

    begin
      yield socket
    ensure
      socket.close
    end
  end

  def initialize(path, *)
    @path = path.to_s
    super(__mb_net("connect_unix", @path))
  end

  def path = @path
  def sendmsg(data, *) = write(data.to_s)
  def send(data, *) = write(data.to_s)
  def recv(length, *) = readpartial(length)
  def recvmsg(length = 4096, *) = [readpartial(length)]
end

class UNIXServer
  def initialize(path)
    @path = path.to_s
    @id = __mb_net("listen_unix", @path)
  end

  def path = @path
  def accept = MisebrewProcIO.new(__mb_net("accept", @id))
  def close = __mb_net("close", @id)
end

# --- ruby-macho's MachO.open (rb_stdlib.go) -----------------------------------

module MachO
  class MachOError < RuntimeError; end
  class MagicError < MachOError; end

  def self.open(path)
    info = __mb_macho(path.to_s)
    info["fat"] ? FatFile.new(path.to_s, info["machos"]) : MachOFile.new(path.to_s, info["machos"].first)
  end

  class MachOFile
    attr_reader :filename

    def self.new_from_bin(*) = raise(NotImplementedError, "mise-brew can't read Mach-O data from memory")

    def initialize(filename, info = nil)
      @filename = filename.to_s
      @info = info || __mb_macho(@filename)["machos"].first
    end

    def filetype = @info["filetype"]
    def cputype = @info["cputype"]
    def cpusubtype = @info["cpusubtype"]
    def magic = @info["magic"]
    def flags = @info["flags"]
    def dylib_id = @info["dylib_id"]
    def linked_dylibs = @info["linked_dylibs"]
    def rpaths = @info["rpaths"]
    def object? = filetype == :object
    def executable? = filetype == :execute
    def dylib? = filetype == :dylib
    def bundle? = filetype == :bundle
    def dylinker? = filetype == :dylinker
    def kext? = filetype == :kext_bundle
    def dsym? = filetype == :dsym
    def core? = filetype == :core
    def magic64? = [0xfeedfacf, 0xcffaedfe].include?(magic)
    def magic32? = !magic64?
    def alignment = magic64? ? 8 : 4
    def change_dylib_id(id, *) = (MachO::Tools.change_dylib_id(@filename, id); @info = MachO.open(@filename).instance_variable_get(:@info))
    def change_install_name(old, new, *) = MachO::Tools.change_install_name(@filename, old, new)
    def add_rpath(path, *) = MachO::Tools.add_rpath(@filename, path)
    def delete_rpath(path, *) = MachO::Tools.delete_rpath(@filename, path)
    def write! = nil
  end

  class FatFile
    attr_reader :filename, :machos

    def initialize(filename, machos = nil)
      @filename = filename.to_s
      @machos = (machos || __mb_macho(@filename)["machos"]).map { MachOFile.new(@filename, it) }
    end

    def filetype = @machos.first&.filetype
    def dylib_id = @machos.first&.dylib_id
    def linked_dylibs = @machos.flat_map(&:linked_dylibs).uniq
    def rpaths = @machos.flat_map(&:rpaths).uniq
    def object? = filetype == :object
    def executable? = filetype == :execute
    def dylib? = filetype == :dylib
    def bundle? = filetype == :bundle
    def write! = nil
  end
end

# --- other formulae: Formula["name"], Keg, Tab, CoreTap, dependency walks -----

module Dependable
  PRUNE = :prune
  SKIP = :skip
  KEEP_BUT_PRUNE_RECURSIVE_DEPS = :keep_but_prune_recursive_deps
end

class Dependency
  include Dependable

  def required? = !optional? && !recommended?
  def runtime? = !build? && !test?
  def dup_with_formula_name(formula) = self.class.new(formula.name, tags)
  def installed? = to_formula.installed?
  def satisfied?(*) = installed?
  def eql?(other) = self == other
  def hash = [name, tags].hash
  def inspect = "#<#{self.class.name}: #{name.inspect} #{tags.inspect}>"

  def self.prune = throw(:prune, Dependable::PRUNE)
  def self.skip = throw(:prune, Dependable::SKIP)
  def self.keep_but_prune_recursive_deps = throw(:prune, Dependable::KEEP_BUT_PRUNE_RECURSIVE_DEPS)

  # Dependency.expand: depth first, each dependency after its own; a block
  # returning Dependable::PRUNE drops a dependency and what it needs, SKIP
  # drops it but keeps what it needs, KEEP_BUT_PRUNE_RECURSIVE_DEPS keeps it
  # alone; by default optional and recommended ones are pruned
  def self.expand(dependent, deps = dependent.deps, stack = [], &block)
    stack.push(dependent.name)
    expanded = []
    deps.each do |dep|
      next if dependent.name == dep.name

      action = if block
        block.call(dependent, dep)
      elsif dep.optional? || dep.recommended?
        Dependable::PRUNE
      end
      case action
      when Dependable::PRUNE
        next
      when Dependable::SKIP
        next if stack.include?(dep.name)

        expanded.concat(expand(dep.to_formula, dep.to_formula.deps, stack, &block))
      when Dependable::KEEP_BUT_PRUNE_RECURSIVE_DEPS
        expanded << dep
      else
        next if stack.include?(dep.name)

        formula = dep.to_formula
        expanded.concat(expand(formula, formula.deps, stack, &block))
        expanded << dep.dup_with_formula_name(formula)
      end
    end
    merged = []
    expanded.each do |dep|
      if (same = merged.index { it.name == dep.name })
        kept = merged[same]
        tags = kept.tags & dep.tags
        merged[same] = kept.class.new(kept.name, tags)
      else
        merged << dep
      end
    end
    merged
  ensure
    stack.pop
  end
end

class FormulaReference
  def initialize(name)
    @name = name.to_s.split("/").last
    @name = misebrew_info["name"] if misebrew_info["name"]
  end

  def misebrew_info = @misebrew_info ||= (__mb_formula("info", @name) || {})
  def misebrew_known? = !misebrew_info.empty?

  def misebrew_dep_list(key, tags)
    Array(misebrew_info[key]).map { Dependency.new(it.is_a?(Hash) ? it.keys.first : it, tags) }
  end

  def deps
    list = misebrew_dep_list("build_dependencies", [:build]) +
           misebrew_dep_list("dependencies", []) +
           misebrew_dep_list("test_dependencies", [:test]) +
           misebrew_dep_list("recommended_dependencies", [:recommended]) +
           misebrew_dep_list("optional_dependencies", [:optional])
    unless Misebrew.macos?
      Array(misebrew_info["uses_from_macos"]).each do |u|
        name, tags = u.is_a?(Hash) ? [u.keys.first, Array(u.values.first).map(&:to_sym)] : [u, []]
        list << Dependency.new(name, tags)
      end
    end
    Dependencies.new(list)
  end

  def dep(name)
    matches = deps.to_a.select { name.is_a?(Regexp) ? name.match?(it.name) : it.name == name.to_s || it.name.start_with?("#{name}@") }.uniq(&:name)
    return matches.first if matches.size == 1

    raise "`#{@name}` must declare exactly one dependency matching #{name.inspect}; found #{matches.map(&:name).join(", ").then { it.empty? ? "none" : it }}."
  end

  def recursive_dependencies(&) = Dependency.expand(self, deps, &)
  def runtime_dependencies(*) = recursive_dependencies.reject { it.build? || it.test? }
  def aliases = Array(misebrew_info["aliases"])
  def oldnames = Array(misebrew_info["oldnames"])
  def versioned_formulae = Array(misebrew_info["versioned_formulae"]).map { FormulaReference.new(it) }
  def versioned_formula? = @name.include?("@")
  def keg_only? = !misebrew_info["keg_only"].nil? && misebrew_info["keg_only"] != false
  def desc = misebrew_info["desc"]
  def homepage = misebrew_info["homepage"]
  def license = misebrew_info["license"]
  def tap = Tap.new(misebrew_info["tap"] || "homebrew/core")
  def full_name = misebrew_info["full_name"] || @name
  def stable = (v = misebrew_info.dig("versions", "stable")) && MisebrewOtherSpec.new(v)
  def revision = misebrew_info["revision"].to_i
  def pkg_version = PkgVersion.new(version, revision)
  def rack = HOMEBREW_CELLAR / @name
  def installed_kegs = rack.directory? ? rack.children.select(&:directory?).map { Keg.new(it) } : []
  def installed? = opt_prefix.exist?
  def any_version_installed? = !installed_kegs.empty? || installed?
  def latest_version_installed? = installed?
  def any_installed_keg = installed_kegs.max_by(&:version)
  def any_installed_version = any_installed_keg&.version
  def linked? = (HOMEBREW_PREFIX / "var/homebrew/linked" / @name).exist?
  def linked_keg = HOMEBREW_PREFIX / "var/homebrew/linked" / @name
  def optlinked? = opt_prefix.symlink?
  def installed_prefix = opt_prefix
  def ==(other) = other.respond_to?(:name) && other.name.to_s == @name
  def eql?(other) = self == other
  def hash = @name.hash
  def <=>(other) = @name <=> other.name.to_s
  def inspect = "#<Formula #{@name}>"
  def sbin = opt_sbin
  def plist_name = "homebrew.mxcl.#{@name}"
  def service_name = Misebrew.macos? ? plist_name : "homebrew.#{@name}"
  def launchd_service_path = HOMEBREW_PREFIX / "opt" / @name / "#{plist_name}.plist"
  def systemd_service_path = HOMEBREW_PREFIX / "opt" / @name / "#{service_name}.service"
  def bash_completion = opt_prefix / "etc/bash_completion.d"
  def zsh_completion = opt_share / "zsh/site-functions"
  def fish_completion = opt_share / "fish/vendor_completions.d"
  def man = opt_share / "man"

  def python3
    py = deps.to_a.map(&:name).grep(/\Apython@3\.\d+\z/).uniq
    raise "`#{full_name}` must have exactly one `python@3.x` dependency to use `python3`; found #{py.empty? ? "none" : py.join(", ")}." if py.length != 1

    FormulaReference.new(py[0]).opt_bin / "python#{py[0].delete_prefix("python@")}"
  end

  def python3_interpreters = deps.to_a.map(&:name).grep(/\Apython@3\.\d+\z/).uniq.map { FormulaReference.new(it).opt_libexec / "bin/python" }
end

class MisebrewOtherSpec
  attr_reader :version

  def initialize(version) = @version = Version.new(version)
end

class Keg
  KEG_LINK_DIRECTORIES = %w[bin etc include lib sbin share var].freeze

  attr_reader :path, :name, :rack

  def self.keg_link_directories = KEG_LINK_DIRECTORIES

  def self.for(path)
    original = Pathname(path)
    path = original.exist? ? original.realpath : original
    until path.root?
      return new(path) if path.parent.parent == HOMEBREW_CELLAR.realpath || path.parent.parent == HOMEBREW_CELLAR

      path = path.parent.realpath
    end
    raise NotAKegError, "#{original} is not inside a keg"
  end

  def initialize(path)
    @path = Pathname(path)
    @name = @path.parent.basename.to_s
    @rack = @path.parent
  end

  def to_s = @path.to_s
  def to_path = @path.to_s
  def inspect = "#<Keg:#{@path}>"
  def ==(other) = other.respond_to?(:path) && other.path.to_s == @path.to_s
  def eql?(other) = self == other
  def hash = @path.to_s.hash
  def version = PkgVersion.parse(@path.basename.to_s)
  def version_s = @path.basename.to_s
  def to_formula = FormulaReference.new(@name)
  def linked? = misebrew_points_here?(HOMEBREW_PREFIX / "var/homebrew/linked" / @name)
  def optlinked? = misebrew_points_here?(HOMEBREW_PREFIX / "opt" / @name)
  def misebrew_points_here?(link) = link.exist? && link.realpath.to_s == @path.realpath.to_s
  def opt_record = HOMEBREW_PREFIX / "opt" / @name
  def tab = Tab.for_keg(@path)
  def exist? = @path.exist?
  def directory? = @path.directory?
  def /(other) = @path / other
  def join(*) = @path.join(*)
  def find(*, &) = @path.find(*, &)
  def lib = @path / "lib"
  def bin = @path / "bin"
  def include = @path / "include"
  def share = @path / "share"
  def libexec = @path / "libexec"
  def runtime_dependencies = tab.runtime_dependencies
end

class NotAKegError < RuntimeError; end

class Tab
  FILENAME = "INSTALL_RECEIPT.json"

  attr_reader :tabfile

  def self.for_keg(path)
    file = Pathname(path) / FILENAME
    new(file.exist? ? JSON.parse(file.read) : {}, file)
  end

  def self.for_formula(formula)
    keg = [formula.opt_prefix, formula.respond_to?(:any_installed_keg) ? formula.any_installed_keg&.path : nil].compact.find(&:directory?)
    keg ? for_keg(keg.realpath) : new({}, nil)
  end

  def self.for_name(name) = for_formula(FormulaReference.new(name))
  def self.empty = new({}, nil)

  def initialize(attributes, tabfile)
    @attributes = attributes
    @tabfile = tabfile
  end

  def misebrew_attr(key) = @attributes[key]
  def built_as_bottle = misebrew_attr("built_as_bottle") || false
  def built_as_bottle? = built_as_bottle
  def poured_from_bottle = misebrew_attr("poured_from_bottle") || false
  def poured_from_bottle? = poured_from_bottle
  def installed_as_dependency = misebrew_attr("installed_as_dependency") || false
  def installed_on_request = misebrew_attr("installed_on_request") || false
  def loaded_from_api = misebrew_attr("loaded_from_api") || false
  def time = misebrew_attr("time")
  def changed_files = Array(misebrew_attr("changed_files")).map { Pathname(it) }
  def source_modified_time = misebrew_attr("source_modified_time").to_i
  def compiler = misebrew_attr("compiler") || "clang"
  def stdlib = misebrew_attr("stdlib")
  def aliases = Array(misebrew_attr("aliases"))
  def homebrew_version = misebrew_attr("homebrew_version")
  def arch = misebrew_attr("arch")
  def built_on = misebrew_attr("built_on") || {}
  def source = misebrew_attr("source") || {}
  def tap = (t = source["tap"]) && Tap.new(t)
  def spec = source["spec"]&.to_sym
  def head? = spec == :head
  def stable? = spec == :stable
  def stable_version = (v = source.dig("versions", "stable")) && Version.new(v)
  def head_version = (v = source.dig("versions", "head")) && Version.new(v)
  def version_scheme = source.dig("versions", "version_scheme").to_i
  def used_options = Array(misebrew_attr("used_options"))
  def unused_options = Array(misebrew_attr("unused_options"))
  def with?(name) = used_options.include?("--with-#{name}")
  def without?(name) = !with?(name)
  def runtime_dependencies = misebrew_attr("runtime_dependencies")
  def to_json(*) = @attributes.to_json
  def to_h = @attributes
end

class CoreTap < Tap
  def self.instance = @instance ||= new
  def self.ensure_installed! = nil

  def initialize = super("homebrew/core")
  def formula_names = __mb_formula("names")
  def formula_files = formula_names.map { path / "Formula" / it[0] / "#{it}.rb" }
  def alias_table = {}
  def installed? = true
  def core_tap? = true
end

class CoreCaskTap < Tap
  def self.instance = @instance ||= new

  def initialize = super("homebrew/cask")
end

class Formula
  def self.misebrew_lookup_names = __mb_formula("names")
  def pypi_packages_info = self.class.pypi_packages_info
end

# --- Checksum -----------------------------------------------------------------

class Checksum
  attr_reader :hexdigest

  def initialize(hexdigest) = @hexdigest = hexdigest.to_s.downcase
  def to_s = @hexdigest
  def empty? = @hexdigest.empty?
  def ==(other) = other.is_a?(Checksum) ? other.hexdigest == @hexdigest : other.to_s.downcase == @hexdigest
  def length = @hexdigest.length
end

class Pathname
  def verify_checksum(expected)
    raise ChecksumMissingError if expected.nil? || expected.to_s.empty?

    actual = sha256
    return if Checksum.new(actual) == expected

    raise ChecksumMismatchError, "SHA-256 mismatch\nExpected: #{expected}\n  Actual: #{actual}\n    File: #{self}"
  end
end

class ChecksumMissingError < ArgumentError; end

# --- ENV, Hardware, MacOS, Process, Etc, IO.pipe (superenv and system facts) -

module MisebrewENVOps
  CC_FLAG_VARS = %w[CFLAGS CXXFLAGS OBJCFLAGS OBJCXXFLAGS].freeze
  FC_FLAG_VARS = %w[FCFLAGS FFLAGS].freeze

  def self.cflags = ENV["CFLAGS"]
  def self.cxxflags = ENV["CXXFLAGS"]
  def self.cppflags = ENV["CPPFLAGS"]
  def self.ldflags = ENV["LDFLAGS"]
  def self.fflags = ENV["FFLAGS"]
  def self.fcflags = ENV["FCFLAGS"]
  def self.fc = ENV["FC"]
  def self.objc = ENV["OBJC"]
  def self.objcxx = ENV["OBJCXX"]
  def self.cc_flag_vars = CC_FLAG_VARS
  def self.effective_arch
    return (MISEBREW_BOTTLE_ARCH.empty? ? Hardware.oldest_cpu : MISEBREW_BOTTLE_ARCH.to_sym) if MISEBREW_BUILD_BOTTLE

    Misebrew.macos? ? Hardware.oldest_cpu : :native
  end
  def self.append_to_rustflags(flags) = ENV.append("RUSTFLAGS", flags.to_s)
  def self.append_to_cccfg(value) = ENV.append("HOMEBREW_CCCFG", value.to_s, "")
  def self.exclude?(key) = !ENV.key?(key.to_s)
  def self.build_bottle? = MISEBREW_BUILD_BOTTLE
  def self.bottle_arch = MISEBREW_BOTTLE_ARCH.empty? ? nil : MISEBREW_BOTTLE_ARCH
  def self.debug_symbols? = MISEBREW_DEBUG_SYMBOLS
  def self.sensitive?(key) = key.to_s.match?(/(cookie|key|token|password|passphrase|auth)/i)

  def self.delete_if
    ENV.to_h.each { |k, v| ENV.delete(k) if yield(k, v) }
    ENV
  end

  def self.reject!(&) = delete_if(&)

  def self.keep_if
    ENV.to_h.each { |k, v| ENV.delete(k) unless yield(k, v) }
    ENV
  end

  def self.select!(&) = keep_if(&)

  def self.fortran
    fc = ENV["FC"].to_s.empty? ? "gfortran" : ENV["FC"]
    ENV["FC"] = fc
    ENV["F77"] = fc if ENV["F77"].to_s.empty?
    FC_FLAG_VARS.each { ENV[it] = ENV["CFLAGS"].to_s if ENV[it].to_s.empty? }
    nil
  end

  def self.remove_cc_etc
    %w[CC CXX OBJC OBJCXX LD CPP CFLAGS CXXFLAGS OBJCFLAGS OBJCXXFLAGS LDFLAGS CPPFLAGS].to_h { [it, ENV.delete(it)] }
  end

  def self.remove_macosxsdk(*)
    %w[CFLAGS CXXFLAGS OBJCFLAGS OBJCXXFLAGS CPPFLAGS LDFLAGS].each do |key|
      value = ENV[key]
      ENV[key] = value.gsub(/-isysroot\s*\S+|-mmacosx-version-min=\S+/, "").squeeze(" ").strip if value
    end
    %w[SDKROOT HOMEBREW_SDKROOT CPATH].each { ENV.delete(it) }
    nil
  end

  def self.macosxsdk(*) = nil

  def self.misebrew_compiler(cc, c, cxx)
    ENV["HOMEBREW_CC"] = cc
    ENV["CC"] = ENV["OBJC"] = c
    ENV["CXX"] = ENV["OBJCXX"] = cxx
    nil
  end

  def self.clang = misebrew_compiler("clang", "clang", "clang++")
  def self.llvm_clang = misebrew_compiler("llvm_clang", "clang", "clang++")
  def self.gcc = misebrew_compiler("gcc", "gcc", "g++")
end

module MisebrewHardwareCPUOps
  INTEL_64BIT_OLDEST_CPU = :core2

  def self.arm64? = Hardware::CPU.arm?
  def self.x86_64? = Hardware::CPU.intel?
  def self.bits = 64
  def self.is_64_bit? = true
  def self.is_32_bit? = false
  def self.little_endian? = true
  def self.big_endian? = false
  def self.ppc32? = false
  def self.ppc64? = false
  def self.ppc64le? = false
  def self.virtualized? = false
  def self.misebrew_flags = @misebrew_flags ||= __mb_sys("cpu_flags")
  def self.features = misebrew_flags.map(&:to_sym)
  def self.feature?(name) = misebrew_flags.include?(name.to_s)
  def self.avx? = feature?("avx")
  def self.avx2? = feature?("avx2")
  def self.sse3? = feature?("pni") || feature?("sse3")
  def self.ssse3? = feature?("ssse3")
  def self.sse4? = feature?("sse4_1")
  def self.sse4_2? = feature?("sse4_2")
  def self.popcnt? = feature?("popcnt")
  def self.aes? = feature?("aes")
  def self.altivec? = false
  def self.arch_flag(arch) = Misebrew.linux? && Hardware::CPU.arm? && arch.to_s != "native" ? "-mcpu=#{arch}" : "-march=#{arch}"

  def self.optimization_flags
    {
      dunno: "", native: arch_flag("native"), ivybridge: "-march=ivybridge", sandybridge: "-march=sandybridge",
      westmere: "-march=westmere", nehalem: "-march=nehalem", core2: "-march=core2", core: "-march=prescott",
      arm_vortex_tempest: "", armv6: "-march=armv6", armv8: "-march=armv8-a", ppc64: "-mcpu=powerpc64",
      ppc64le: "-mcpu=powerpc64le"
    }
  end
end

module MisebrewHardwareOps
  def self.oldest_cpu(version = nil)
    if Misebrew.macos?
      return :arm_vortex_tempest if Hardware::CPU.arm?

      version = version ? MacOSVersion.new(version.to_s) : MacOSVersion.new(MacOS.version.to_s)
      version >= :ventura ? :westmere : :nehalem
    else
      Hardware::CPU.intel? ? :core2 : :armv8
    end
  end

  def self.rustflags_target_cpu(arch)
    cpu = case arch
    when :core then :prescott
    when :native, :ivybridge, :sandybridge, :westmere, :nehalem, :core2 then arch
    end
    cpu && "--codegen target-cpu=#{cpu}"
  end

  def self.zig_cpu(arch)
    case arch
    when :arm_vortex_tempest then :apple_m1
    when :armv6 then :arm1136j_s
    when :armv8 then :xgene1
    when :core then :prescott
    when :dunno then :baseline
    else arch.to_s.tr("-", "_").to_sym
    end
  end

  def self.cores_as_words
    { 1 => "single", 2 => "dual", 4 => "quad", 6 => "hexa", 8 => "octa", 10 => "deca", 12 => "dodeca" }.fetch(Hardware::CPU.cores, Hardware::CPU.cores.to_s)
  end
end

class MisebrewSDK
  attr_reader :path, :source

  def initialize(path, source = :clt)
    @path = Pathname.new(path)
    @source = source
  end

  def version
    v = @path.basename.to_s[/MacOSX(\d+(?:\.\d+)*)\.sdk/, 1] || MacOS.misebrew_xcrun("--show-sdk-version")
    MacOSVersion.new(v.to_s)
  end

  def to_s = @path.to_s
end

class MisebrewSDKLocator
  def all_sdks = [MacOS.sdk].compact
  def sdk_for(*) = MacOS.sdk
  def sdk_if_applicable(*) = MacOS.sdk
  def source = :clt
end

module MisebrewMacOSOps
  def self.misebrew_xcrun(*args)
    return nil unless Misebrew.macos?

    out, status = __mb_run(["xcrun", *args], nil, "capture")
    status.zero? && !out.strip.empty? ? out.strip : nil
  end

  def self.sdk_path(*) = (p = misebrew_xcrun("--show-sdk-path")) && Pathname.new(p)
  def self.sdk_path_if_needed(*) = sdk_path
  def self.sdk(*) = (p = sdk_path) && MisebrewSDK.new(p, p.to_s.include?("Xcode") ? :xcode : :clt)
  def self.sdk_for_formula(*) = sdk
  def self.sdk_locator = MisebrewSDKLocator.new
  def self.sdk_root_needed? = false

  def self.active_developer_dir
    return "" unless Misebrew.macos?

    out, status = __mb_run(["xcode-select", "-p"], nil, "capture")
    status.zero? ? out.strip : "/Library/Developer/CommandLineTools"
  end
end

MisebrewOSMacOps = MisebrewMacOSOps

module MisebrewProcessOps
  def self.uid = __mb_sys("uid")
  def self.euid = __mb_sys("euid")
  def self.gid = __mb_sys("gid")
  def self.egid = __mb_sys("egid")
  def self.pid = __mb_sys("pid")
  def self.ppid = __mb_sys("ppid")
  def self.setsid = __mb_sys("setsid")
  def self.getpgrp = __mb_sys("pid")
  def self.groups = [gid]
end

module MisebrewProcessStatusOps
  def self.wait(pid = -1, flags = 0)
    Process.wait(pid, flags)
    $CHILD_STATUS
  end
end

class MisebrewEtcEntry
  def initialize(hash) = @hash = hash
  def method_missing(name, *) = @hash.key?(name.to_s) ? @hash[name.to_s] : super
  def respond_to_missing?(name, *) = @hash.key?(name.to_s)
  def to_h = @hash.transform_keys(&:to_sym)
  def [](key) = @hash[key.to_s]
end

module MisebrewEtcOps
  def self.getpwuid(uid = __mb_sys("uid")) = (h = __mb_sys("getpwuid", uid)) && MisebrewEtcEntry.new(h)
  def self.getpwnam(name) = (h = __mb_sys("getpwnam", name.to_s)) ? MisebrewEtcEntry.new(h) : raise(ArgumentError, "can't find user for #{name}")
  def self.getgrgid(gid = __mb_sys("gid")) = (h = __mb_sys("getgrgid", gid)) && MisebrewEtcEntry.new(h)
  def self.getgrnam(name) = (h = __mb_sys("getgrnam", name.to_s)) ? MisebrewEtcEntry.new(h) : raise(ArgumentError, "can't find group for #{name}")
  def self.getlogin = getpwuid&.name
end

module MisebrewRbConfigOps
  def self.ruby
    return ENV["HOMEBREW_RUBY_PATH"] unless ENV["HOMEBREW_RUBY_PATH"].to_s.empty?

    dir = ENV["PATH"].to_s.split(File::PATH_SEPARATOR).find { File.executable?(File.join(it, "ruby")) }
    dir ? File.join(dir, "ruby") : "/usr/bin/ruby"
  end
end

module Utils
  def self.pluralize(stem, count, plural: "s", singular: "", include_count: false)
    case stem
    when "formula" then plural = "e"
    when "dependency", "try"
      stem = stem.delete_suffix("y")
      plural = "ies"
      singular = "y"
    end
    "#{include_count ? "#{count} " : ""}#{stem}#{count == 1 ? singular : plural}"
  end

  def self.binary_linked_to_library?(binary, library)
    library = library.to_s
    library = File.realpath(library) if library.start_with?(HOMEBREW_PREFIX.to_s) && File.exist?(library)
    __mb_sys("linked", binary.to_s).any? do |dll|
      dll = File.realpath(dll) if dll.start_with?(HOMEBREW_PREFIX.to_s) && File.exist?(dll)
      dll == library
    end
  end
end

class Pathname
  def dynamically_linked_libraries(*) = __mb_sys("linked", to_s)
end

module MisebrewIOOps
  def self.pipe
    reader, writer = __mb_sys("pipe").map { MisebrewProcIO.new(it) }
    return [reader, writer] unless block_given?

    begin
      yield reader, writer
    ensure
      reader.close
      writer.close
    end
  end
end

# --- Net::HTTP (rb_stdlib.go) ---------------------------------------------------

module Net
  class HTTPResponse
    attr_reader :code, :body

    def self.misebrew_for(status, body, headers)
      klass = case status
      when 200..299 then HTTPSuccess
      when 300..399 then HTTPRedirection
      when 400..499 then HTTPClientError
      else HTTPServerError
      end
      klass.new(status, body, headers)
    end

    def initialize(status, body, headers)
      @code = status.to_s
      @body = body
      @headers = headers
    end

    def [](name) = @headers[name.to_s.downcase]
    def to_hash = @headers.transform_values { [it] }
    def each_header(&) = @headers.each(&)
    def content_type = self["content-type"]&.split(";")&.first
    def message = ""
    def value = (raise HTTPError, "#{@code}" unless is_a?(HTTPSuccess))
    def read_body = @body
  end

  class HTTPSuccess < HTTPResponse; end
  class HTTPOK < HTTPSuccess; end
  class HTTPRedirection < HTTPResponse; end
  class HTTPClientError < HTTPResponse; end
  class HTTPNotFound < HTTPClientError; end
  class HTTPServerError < HTTPResponse; end
  class HTTPError < StandardError; end
  class OpenTimeout < StandardError; end
  class ReadTimeout < StandardError; end

  class HTTPGenericRequest
    attr_reader :path, :method
    attr_accessor :body

    def initialize(path, headers = nil)
      @path = path.to_s
      @headers = (headers || {}).transform_keys(&:to_s)
    end

    def []=(key, value)
      @headers[key.to_s] = value.to_s
    end

    def [](key) = @headers[key.to_s]
    def misebrew_headers = @headers
    def set_form_data(params) = (@body = URI.encode_www_form(params); @headers["Content-Type"] = "application/x-www-form-urlencoded")
    def basic_auth(user, password) = @headers["Authorization"] = "Basic #{["#{user}:#{password}"].pack("m0")}"
  end

  class HTTP
    class Get < HTTPGenericRequest
      def method = "GET"
    end

    class Head < HTTPGenericRequest
      def method = "HEAD"
    end

    class Post < HTTPGenericRequest
      def method = "POST"
    end

    class Put < HTTPGenericRequest
      def method = "PUT"
    end

    class Delete < HTTPGenericRequest
      def method = "DELETE"
    end

    attr_accessor :use_ssl, :read_timeout, :open_timeout, :verify_mode

    def self.misebrew_request(method, url, headers = {}, body = nil)
      status, data, response_headers = __mb_url("http", method, url.to_s, headers, body)
      HTTPResponse.misebrew_for(status, data, response_headers)
    end

    def self.get_response(uri_or_host, path = nil, port = nil)
      url = path ? "http://#{uri_or_host}:#{port || 80}#{path}" : uri_or_host.to_s
      misebrew_request("GET", url)
    end

    def self.get(uri_or_host, path = nil, port = nil) = get_response(uri_or_host, path, port).body
    def self.post_form(uri, params) = misebrew_request("POST", uri.to_s, { "Content-Type" => "application/x-www-form-urlencoded" }, URI.encode_www_form(params))
    def self.post(uri, data, headers = {}) = misebrew_request("POST", uri.to_s, headers, data)

    def self.start(host, port = nil, *, use_ssl: nil, **)
      http = new(host, port)
      http.use_ssl = use_ssl.nil? ? port == 443 : use_ssl
      block_given? ? yield(http) : http
    end

    def initialize(host, port = nil)
      @host = host
      @port = port
    end

    def start = block_given? ? yield(self) : self
    def finish = nil
    def started? = true

    def request(req, body = nil)
      scheme = use_ssl || @port == 443 ? "https" : "http"
      port = @port && ![80, 443].include?(@port) ? ":#{@port}" : ""
      HTTP.misebrew_request(req.method, "#{scheme}://#{@host}#{port}#{req.path}", req.misebrew_headers, body || req.body)
    end

    def get(path, headers = {}) = request(Get.new(path, headers))
    def head(path, headers = {}) = request(Head.new(path, headers))
    def post(path, data, headers = {}) = request(Post.new(path, headers), data)
  end
end
