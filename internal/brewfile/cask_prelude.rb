# Homebrew's Cask DSL, run by mise-brew's own Ruby interpreter after
# formula_prelude.rb (whose Pathname, Version, OnSystem, Misebrew and friends
# it uses). It follows Library/Homebrew/cask (dsl.rb, artifact/*, dsl/*) and
# install_steps.rb closely enough that $misebrew_cask.to_api_hash matches the
# cask JSON Homebrew publishes (test/homebrew compares every homebrew-cask
# cask).

HOMEBREW_CASK_APPDIR_PLACEHOLDER = "$APPDIR"

# Cask::DSL::Version: a String with version helpers
class CaskVersion
  DIVIDERS = { "." => :dots, "-" => :hyphens, "_" => :underscores }.freeze
  MAJOR_MINOR_PATCH_REGEX = /^([^.,:]+)(?:.([^.,:]+)(?:.([^.,:]+))?)?/

  def initialize(raw) = @s = raw.to_s
  def to_s = @s
  def to_str = @s
  def inspect = @s.inspect
  def to_json(*) = @s.to_json
  def ==(other) = @s == other.to_s
  def eql?(other) = self == other
  def hash = @s.hash
  def latest? = @s == "latest"
  def empty? = @s.empty?

  def v
    return self if @s.empty? || latest?

    CaskVersion.new(yield.to_s)
  end

  def major = v { @s[MAJOR_MINOR_PATCH_REGEX, 1] }
  def minor = v { @s[MAJOR_MINOR_PATCH_REGEX, 2] }
  def patch = v { @s[MAJOR_MINOR_PATCH_REGEX, 3] }
  def major_minor = v { [major, minor].map(&:to_s).reject(&:empty?).join(".") }
  def major_minor_patch = v { [major, minor, patch].map(&:to_s).reject(&:empty?).join(".") }
  def minor_patch = v { [minor, patch].map(&:to_s).reject(&:empty?).join(".") }
  def csv = @s.split(",").map { CaskVersion.new(it) }
  def before_comma = v { @s.split(",", 2).first }
  def after_comma = v { @s.split(",", 2)[1] }
  def no_dividers = v { @s.gsub(/(?:\.|-|_)/, "") }
  def chomp(sep = nil) = v { sep ? @s.chomp(sep) : @s.chomp }

  DIVIDERS.each do |d, name|
    define_method(:"no_#{name}") { v { @s.delete(d) } }
    (DIVIDERS.keys - [d]).each do |to|
      define_method(:"#{name}_to_#{DIVIDERS[to]}") { v { @s.gsub(d, to) } }
    end
  end

  def method_missing(name, *args, &) = @s.send(name, *args, &)
end


# --- caveats (Cask::DSL::Caveats) ---------------------------------------------

class CaskCaveats
  CONDITIONAL = %i[requires_rosetta files_in_usr_local].freeze

  def initialize(cask)
    @cask = cask
    @built_in = {} # [name, *args] => text, as Homebrew keys built-in caveats
    @custom = []
    @invoked = []
  end

  def cask = @cask.token
  def token = @cask.token
  def version = @cask.version
  def staged_path = @cask.staged_path
  def appdir = @cask.appdir
  def caskroom_path = @cask.caskroom_path
  def language = @cask.language
  def arch = @cask.arch
  def invoked?(name) = @invoked.include?(name)
  def discontinued? = false
  def to_s = (@custom + @built_in.values).join("\n")
  def to_s_without_conditional = (@custom + @built_in.reject { |k, _| CONDITIONAL.include?(k.first) }.values).join("\n")

  def puts(*args)
    @custom += args
    :built_in_caveat
  end

  def eval_caveats(&block)
    result = instance_eval(&block)
    return unless result
    return if result == :built_in_caveat

    @custom << result.to_s.sub(/\s*\z/, "\n")
  end

  def self.caveat(name, &body)
    define_method(name) do |*args|
      @invoked << name
      text = instance_exec(*args, &body)
      @built_in[[name, *args]] = text if text
      :built_in_caveat
    end
  end

  def self.preference_pane(access)
    nav = Misebrew.macos_matches?(:monterey, :or_older) ? "System Preferences → Security & Privacy → Privacy" : "System Settings → Privacy & Security"
    "#{nav} → #{access}"
  end

  caveat :kext do
    next unless Misebrew.macos_matches?(:sonoma, :or_newer)

    <<~EOS
      #{cask} requires a kernel extension to work.
      If the installation fails, retry after you enable it in:
        System Settings → Privacy & Security

      For more information, refer to vendor documentation or this Apple Technical Note:
        #{Formatter.url("https://developer.apple.com/library/content/technotes/tn2459/_index.html")}
    EOS
  end

  caveat :unsigned_accessibility do |access = "Accessibility"|
    next unless Misebrew.macos?

    access = "Accessibility" if access.nil?
    <<~EOS
      #{cask} is not signed and requires Accessibility access,
      so you will need to re-grant Accessibility access every time the app is updated.

      Enable or re-enable it in:
        #{CaskCaveats.preference_pane(access)}
      To re-enable, untick and retick #{cask}.app.
    EOS
  end

  caveat :path_environment_variable do |path|
    <<~EOS
      To use #{cask}, you may need to add the #{path} directory
      to your PATH environment variable, e.g. (for Bash shell):
        export PATH=#{path}:"$PATH"
    EOS
  end

  caveat :zsh_path_helper do |path|
    <<~EOS
      To use #{cask}, zsh users may need to add the following line to their
      ~/.zprofile. (Among other effects, #{path} will be added to the
      PATH environment variable):
        eval `/usr/libexec/path_helper -s`
    EOS
  end

  caveat :files_in_usr_local do
    next unless HOMEBREW_PREFIX.to_s.downcase.start_with?("/usr/local")

    <<~EOS
      Cask #{cask} installs files under /usr/local. The presence of such
      files can cause warnings when running `brew doctor`, which is considered
      to be a bug in Homebrew's cask handling.
    EOS
  end

  caveat :depends_on_java do |java_version = :any|
    if java_version == :any
      <<~EOS
        #{cask} requires Java. You can install the latest version with:
          brew install --cask temurin
      EOS
    elsif java_version.to_s.include?("+")
      <<~EOS
        #{cask} requires Java #{java_version}. You can install the latest version with:
          brew install --cask temurin
      EOS
    else
      <<~EOS
        #{cask} requires Java #{java_version}. You can install it with:
          brew install --cask temurin@#{java_version}
      EOS
    end
  end

  caveat :requires_rosetta do
    next unless Misebrew.macos?
    next unless Misebrew.arm?

    <<~EOS
      #{cask} is built for Intel macOS and so requires Rosetta 2 to be installed.
      You can install Rosetta 2 with:
        softwareupdate --install-rosetta --agree-to-license
      Note that it is very difficult to remove Rosetta 2 once it is installed.
    EOS
  end

  caveat :logout do
    <<~EOS
      You must log out and log back in for the installation of #{cask} to take effect.
    EOS
  end

  caveat :reboot do
    <<~EOS
      You must reboot for the installation of #{cask} to take effect.
    EOS
  end

  caveat :license do |web_page|
    <<~EOS
      Installing #{cask} means you have AGREED to the license at:
        #{Formatter.url(web_page.to_s)}
    EOS
  end

  caveat :free_license do |web_page|
    <<~EOS
      The vendor offers a free license for #{cask} at:
        #{Formatter.url(web_page.to_s)}
    EOS
  end

  def method_missing(name, *args, &) = @cask.send(name, *args, &)
end

# --- the cask DSL -------------------------------------------------------------

class CaskArtifact
  # Cask::Artifact::AbstractArtifact#sort_order
  ORDER = [
    %i[preflight_steps], %i[uninstall_preflight_steps], %i[preflight], %i[uninstall], %i[generated_script],
    %i[installer], %i[pkg],
    %i[app app_image suite artifact colorpicker prefpane qlplugin mdimporter dictionary font service input_method
       internet_plugin keyboard_layout audio_unit_plugin vst_plugin vst3_plugin screen_saver],
    %i[binary command_wrapper], %i[manpage], %i[bash_completion zsh_completion fish_completion pwsh_completion],
    %i[generate_completions_from_executable], %i[postflight_steps], %i[uninstall_postflight_steps], %i[postflight],
    %i[zap]
  ].each_with_index.flat_map { |keys, i| keys.map { [it, i] } }.to_h

  attr_reader :key, :args, :target, :seq

  def initialize(key, args, target, seq)
    @key = key
    @args = args
    @target = target
    @seq = seq
  end

  def order = ORDER.fetch(@key, 99)

  def to_api
    h = { @key.to_s => @args }
    h["target"] = @target.to_s if @target
    h
  end
end

class CaskDSL
  include OnSystem

  DIRS = {
    app: "/Applications", app_image: "~/Applications", suite: "/Applications", keyboard_layout: "/Library/Keyboard Layouts",
    colorpicker: "~/Library/ColorPickers", prefpane: "~/Library/PreferencePanes", qlplugin: "~/Library/QuickLook",
    mdimporter: "~/Library/Spotlight", dictionary: "~/Library/Dictionaries", font: "~/Library/Fonts",
    service: "~/Library/Services", input_method: "~/Library/Input Methods",
    internet_plugin: "~/Library/Internet Plug-Ins", audio_unit_plugin: "~/Library/Audio/Plug-Ins/Components",
    vst_plugin: "~/Library/Audio/Plug-Ins/VST", vst3_plugin: "~/Library/Audio/Plug-Ins/VST3",
    screen_saver: "~/Library/Screen Savers"
  }.freeze
  MOVED = %i[app app_image suite artifact colorpicker prefpane qlplugin mdimporter dictionary font service
             input_method internet_plugin keyboard_layout audio_unit_plugin vst_plugin vst3_plugin screen_saver].freeze
  ORDINARY = (MOVED + %i[installer binary command_wrapper generated_script manpage pkg stage_only
                         bash_completion zsh_completion fish_completion pwsh_completion uninstall zap]).freeze
  STEPS = %i[preflight_steps postflight_steps uninstall_preflight_steps uninstall_postflight_steps].freeze

  attr_reader :token

  def to_s = @token

  def initialize(token)
    @token = token
    @name = []
    @artifacts = []
    @seq = 0
    @depends_on = {}
    @rename = []
    @languages = []
    @caveats = CaskCaveats.new(self)
    @livecheck = Livecheck.new
  end

  def name(*args) = args.empty? ? @name : @name.concat(args.flatten)
  def desc(v = nil) = v.nil? ? @desc : (@desc = v)
  def homepage(url = nil, browsed: nil) = url.nil? ? @homepage : (@homepage_browsed = browsed; @homepage = url)
  def auto_updates(v = nil) = v.nil? ? @auto_updates : (@auto_updates = v)

  def url(uri = nil, verified: nil, using: nil, tag: nil, branch: nil, revisions: nil, revision: nil, trust_cert: nil,
          cookies: nil, referer: nil, header: nil, user_agent: nil, data: nil, only_path: nil)
    return @url if uri.nil?

    @url = uri.to_s
    @url_verified = verified
    specs = { using:, tag:, branch:, revisions:, revision:, trust_cert:, cookies:, referer:, header:, user_agent:,
              data:, only_path: }.compact
    case specs[:user_agent]
    when :default then specs.delete(:user_agent)
    when Symbol then specs[:user_agent] = ":#{specs[:user_agent]}"
    end
    specs[:using] = specs[:using].to_s if specs[:using]
    @url_specs = specs
  end

  def version(arg = nil)
    return @version if arg.nil?
    raise ArgumentError, "invalid 'version' value: #{arg.inspect}" if !arg.is_a?(String) && arg != :latest

    @version = CaskVersion.new(arg)
    @version_symbol = arg.is_a?(Symbol)
    @no_autobump_message ||= "latest_version" if @version.latest?
    @version
  end

  def sha256(arg = nil, arm: nil, intel: nil, x86_64: nil, x86_64_linux: nil, arm64_linux: nil)
    return @sha256 if arg.nil? && arm.nil? && intel.nil? && x86_64.nil? && x86_64_linux.nil? && arm64_linux.nil?

    x86_64 ||= intel
    misebrew_mark_on_system if arm || x86_64 || x86_64_linux || arm64_linux
    val = arg || (Misebrew.macos? ? (Misebrew.arm? ? arm : x86_64) : (Misebrew.arm? ? arm64_linux : x86_64_linux))
    @sha256 = val.nil? ? nil : val.to_s.downcase
  end

  def arch(arm: nil, intel: nil)
    return @arch if arm.nil? && intel.nil?

    misebrew_mark_on_system
    @arch = Misebrew.arm? ? arm : intel
  end

  def os(macos: nil, linux: nil)
    return @os if macos.nil? && linux.nil?

    misebrew_mark_on_system
    @os = Misebrew.macos? ? macos : linux
  end

  def depends_on(arg = nil, **kwargs)
    if arg == :macos then kwargs[:macos] = :any
    elsif arg == :linux then kwargs[:linux] = :any
    elsif arg then raise ArgumentError, "invalid 'depends_on' value: #{arg.inspect}"
    end
    kwargs.each do |key, value|
      case key
      when :formula, :cask then (@depends_on[key] ||= []).concat(Array(value))
      when :macos, :maximum_macos
        req = cask_macos_requirement(Array(value), key == :macos ? ">=" : "<=")
        next if key == :macos && value == :any && @depends_on[:macos] && !@depends_on[:macos].empty?

        @depends_on[key] = req
      when :linux then @depends_on[:linux] = {}
      when :arch
        @depends_on[:arch] ||= []
        Array(value).each do |a|
          a = a.to_s.downcase.sub(/^:/, "").tr("-", "_").to_sym
          @depends_on[:arch] << ({ intel: { type: :intel, bits: 64 }, x86_64: { type: :intel, bits: 64 },
                                   arm64: { type: :arm, bits: 64 } }.fetch(a))
        end
      else raise ArgumentError, "invalid depends_on key: '#{key.inspect}'"
      end
    end
    @depends_on
  end

  # MacOSRequirement.parse(...).to_h
  def cask_macos_requirement(args, comparator)
    first = args.first
    return {} if first == :any
    return { "==" => args.map { MacOSVersion.from_symbol(it).to_s } } if args.length > 1
    if first.is_a?(Array)
      return { "==" => first.map { MacOSVersion.from_symbol(it).to_s } }
    end
    return { comparator => [MacOSVersion.from_symbol(first).to_s] } if first.is_a?(Symbol)

    if (m = first.to_s.match(/^\s*(<|>|[=<>]=)\s*:(\S+)\s*$/))
      return { m[1] => [MacOSVersion.from_symbol(m[2].to_sym).to_s] }
    end
    if (m = first.to_s.match(/^\s*(<|>|[=<>]=)\s*(\S+)\s*$/))
      return { m[1] => [m[2]] }
    end

    { "==" => [MacOSVersion.from_symbol(first).to_s] }
  end

  def conflicts_with(**kwargs)
    return @conflicts_with if kwargs.empty?

    @conflicts_with ||= {}
    kwargs.each { |k, v| (@conflicts_with[k] ||= []).concat(Array(v)) }
    @conflicts_with
  end

  def container(nested: nil, type: nil)
    return @container if nested.nil? && type.nil?

    @container = { nested:, type: type&.to_s }.compact
  end

  def rename(from = nil, to = nil)
    return @rename if from.nil?

    @rename << { "from" => from, "to" => to }
  end

  def language(*args, default: false, &block)
    return @language_eval if args.empty?

    @languages.concat(args)
    @default_language_block = block if default
    wanted = MISEBREW_CASK_LANGUAGE.to_s
    if !wanted.empty? && !@language_explicit && args.any? { |a| a == wanted || wanted.start_with?("#{a}-") }
      @language_eval = block.call
      @language_explicit = true
    elsif default && !@language_explicit
      @language_eval = block.call
    end
    nil
  end

  def caveats(*strings, &block)
    if block
      @caveats.eval_caveats(&block)
    else
      strings.each { |s| @caveats.eval_caveats { s } }
    end
    @caveats
  end

  def livecheck(&block)
    return @livecheck unless block

    @livecheck_defined = true
    __misebrew_ignoring_gaps do
      @livecheck.instance_eval(&block)
    rescue StandardError
      nil
    end
    @no_autobump_message ||= "extract_plist" if @livecheck.strategy_value == :extract_plist
    @livecheck
  end

  def no_autobump!(because:) = @no_autobump_message = because.to_s

  def deprecate!(date:, because:, replacement: nil, replacement_formula: nil, replacement_cask: nil)
    formula = replacement_formula || replacement
    cask = replacement_cask || replacement
    @deprecate_args = { date:, because:, replacement_formula:, replacement_cask: }
    @deprecation_date = date
    if date.to_s <= Misebrew.today
      mark_deprecated(because, formula, cask)
    else
      @deprecated = false
    end
  end

  def disable!(date:, because:, replacement: nil, replacement_formula: nil, replacement_cask: nil)
    because = :fails_gatekeeper_check if because == :unsigned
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

  def caskroom_path = HOMEBREW_PREFIX / "Caskroom" / @token
  def staged_path = caskroom_path / (@version || "unknown").to_s
  def appdir = MISEBREW_API_MODE ? HOMEBREW_CASK_APPDIR_PLACEHOLDER : CASK_DIRS[:app]
  def os_version = nil

  def expand_home(p) = p.start_with?("~") ? p.sub("~", ENV.fetch("HOME", "")) : p

  def resolve_dir(key) = Pathname.new(expand_home(DIRS.fetch(key)))

  # Relocated#target for each artifact class
  def artifact_target(key, source, target)
    t = target.to_s
    base_name = File.basename(source.to_s)
    case key
    when *MOVED
      path = t.empty? ? base_name : t
      return Pathname.new(expand_home(path)) if path.start_with?("~")
      return Pathname.new(path) if path.start_with?("/")
      return Pathname.new("#{resolve_dir(:app_image)}/#{path}") if key == :app_image
      return Pathname.new(path) if key == :artifact

      resolve_dir(key) / path
    when :binary, :command_wrapper
      path = t.empty? ? base_name : t
      return Pathname.new(expand_home(path)) if path.start_with?("~", "/")

      HOMEBREW_PREFIX / "bin" / path
    when :manpage
      section = source.to_s[/\.([1-8]|n|l)(?:\.gz)?$/, 1]
      HOMEBREW_PREFIX / "share/man" / "man#{section}" / (t.empty? ? base_name : t)
    when :bash_completion
      n = t.empty? ? base_name : t
      HOMEBREW_PREFIX / "etc/bash_completion.d" / File.basename(n, File.extname(n))
    when :zsh_completion
      n = t.empty? ? base_name : t
      HOMEBREW_PREFIX / "share/zsh/site-functions" / (n.start_with?("_") ? n : "_#{File.basename(n, ".*")}")
    when :fish_completion
      n = t.empty? ? base_name : t
      HOMEBREW_PREFIX / "share/fish/vendor_completions.d" / (n.end_with?(".fish") ? n : "#{File.basename(n, ".*")}.fish")
    when :pwsh_completion
      n = t.empty? ? base_name : t
      HOMEBREW_PREFIX / "share/pwsh/completions" / (n.start_with?("_") && n.end_with?(".ps1") ? n : "_#{File.basename(n, ".*")}.ps1")
    end
  end

  def add_artifact(key, args, target = nil)
    @seq += 1
    @artifacts << CaskArtifact.new(key, args, target, @seq)
  end

  def self.compact_blank(args)
    args.map { it.is_a?(Hash) ? it.reject { |_, v| InstallStepsDSL.blank?(v) } : it }
        .reject { InstallStepsDSL.blank?(it) }
  end

  ORDINARY.each do |key|
    define_method(key) do |*args, **kwargs|
      all = kwargs.empty? ? args : [*args, kwargs]
      target = nil
      case key
      when *MOVED, :binary, :manpage, :bash_completion, :zsh_completion, :fish_completion, :pwsh_completion
        target = artifact_target(key, args.first, kwargs[:target])
      when :command_wrapper
        target = artifact_target(key, args.first, nil)
        opts = { content: kwargs[:content] }
        unless kwargs[:content]
          opts = { executable: kwargs[:executable] }
          opts[:args] = Array(kwargs[:args]) if kwargs[:args] && !Array(kwargs[:args]).empty?
          opts[:env] = kwargs[:env] if kwargs[:env] && !kwargs[:env].empty?
        end
        all = [args.first, opts]
      when :generated_script
        all = [args.first, { content: kwargs[:content] }]
      when :installer
        # Installer.from_args: `script: "x", args: [...]` is `script: { executable: "x", args: [...] }`
        if kwargs.key?(:script) && !kwargs[:script].is_a?(Hash)
          rest = kwargs.reject { |k, _| k == :script }
          all = [{ script: { executable: kwargs[:script], **rest } }]
        end
      when :uninstall, :zap
        all = all.reject { it.is_a?(Symbol) } # zap :not_required
        # an uninstall stanza that unloads a kernel extension adds the kext caveat
        @caveats.eval_caveats { kext } if key == :uninstall && kwargs.key?(:kext)
      end
      add_artifact(key, CaskDSL.compact_blank(all), target)
    end
  end

  def generate_completions_from_executable(*args, base_name: nil, shell_parameter_format: nil, shells: nil)
    shells ||= %i[cobra typer].include?(shell_parameter_format) ? %i[bash zsh fish pwsh] : %i[bash zsh fish]
    opts = { base_name:, shell_parameter_format: shell_parameter_format&.to_s, shells: shells.map(&:to_s) }
    add_artifact(:generate_completions_from_executable, [*args.map(&:to_s), opts])
  end

  STEPS.each do |key|
    define_method(key) do |steps = nil, **kwargs, &block|
      steps = if block
        InstallStepsDSL.build(default_base: :staged_path, default_source_base: :staged_path,
                              default_target_base: :staged_path, &block)
      else
        InstallStepsDSL.normalise_steps([kwargs[:steps] || steps].flatten.compact)
      end
      add_artifact(key, [{ "steps" => steps }])
    end
  end

  %i[preflight postflight uninstall_preflight uninstall_postflight].each do |key|
    define_method(key) { |&_b| add_artifact(key.to_s.delete_prefix("uninstall_").to_sym, nil) }
  end

  def method_missing(name, *_args, &) = raise(NoMethodError, "undefined method '#{name}' for Cask '#{@token}'")

  # what `brew audit` needs beyond the API hash
  def misebrew_audit_hash
    lc = @livecheck
    sym = ->(v) { v.is_a?(Symbol) ? ":#{v}" : v&.to_s }
    lc_url = lc.url
    {
      "version" => @version&.to_s, "version_symbol" => !!@version_symbol, "sha256" => @sha256,
      "url" => @url, "url_verified" => @url_verified, "homepage" => @homepage,
      "homepage_browsed" => @homepage_browsed&.to_s, "name" => @name, "desc" => @desc,
      "languages" => @languages.flatten.map(&:to_s), "auto_updates" => @auto_updates,
      "artifacts" => @artifacts.map { { "key" => it.key.to_s, "source" => (it.args.is_a?(Array) ? it.args.first : nil).then { |a| a.is_a?(String) ? a : nil }, "target" => it.target&.to_s, "args" => it.args } },
      "requires_rosetta" => @caveats.invoked?(:requires_rosetta), "caveats" => @caveats.to_s,
      "depends_on_macos" => @depends_on.key?(:macos), "depends_on_linux" => @depends_on.key?(:linux),
      "deprecate_because" => @deprecate_args && sym.call(@deprecate_args[:because]),
      "disable_because" => @disable_args && sym.call(@disable_args[:because]),
      "livecheck_defined" => !!@livecheck_defined, "livecheck_skip" => lc.skip?,
      "livecheck_strategy" => lc.strategy_value&.to_s, "livecheck_url" => sym.call(lc_url),
      "livecheck_items_block" => lc.strategy_block&.parameters&.first == [:opt, :items],
      "livecheck_throttle" => lc.throttle
    }
  end

  def to_api_hash
    caveats = @caveats.to_s_without_conditional.gsub(/\e\[[0-9;]*m/, "")
    caveats = nil if caveats.strip.empty?
    s = ->(v) { v.is_a?(Symbol) ? v.to_s : v }
    args = ->(a) { a&.to_h { |k, v| [k.to_s, s.call(v)] } }
    {
      "token" => @token, "full_token" => MISEBREW_CASK_FULL_TOKEN, "tap" => MISEBREW_CASK_TAP,
      "name" => @name, "desc" => @desc, "homepage" => @homepage, "url" => @url, "url_specs" => @url_specs || {},
      "version" => @version&.to_s, "autobump" => @no_autobump_message.nil?, "no_autobump_message" => @no_autobump_message,
      "skip_livecheck" => @livecheck.skip?, "sha256" => @sha256,
      "artifacts" => @artifacts.sort_by { [it.order, it.seq] }.map(&:to_api),
      "caveats" => caveats, "caveats_rosetta" => @caveats.invoked?(:requires_rosetta) || nil,
      "depends_on" => @depends_on, "conflicts_with" => @conflicts_with, "container" => @container,
      "rename" => @rename, "auto_updates" => @auto_updates,
      "deprecated" => !!@deprecated, "deprecation_date" => @deprecation_date,
      "deprecation_reason" => s.call(@deprecation_reason),
      "deprecation_replacement_formula" => @deprecation_replacement_formula,
      "deprecation_replacement_cask" => @deprecation_replacement_cask, "deprecate_args" => args.call(@deprecate_args),
      "disabled" => !!@disabled, "disable_date" => @disable_date, "disable_reason" => s.call(@disable_reason),
      "disable_replacement_formula" => @disable_replacement_formula,
      "disable_replacement_cask" => @disable_replacement_cask, "disable_args" => args.call(@disable_args),
      "languages" => @languages, "misebrew_on_system_blocks" => misebrew_on_system?
    }
  end
end

CASK_DIRS = CaskDSL::DIRS

class Livecheck
  def strategy(val = nil, &block) = val ? (@strategy_value = val; @strategy_block = block) : @strategy_value
  def strategy_value = @strategy_value
  def strategy_block = @strategy_block
end

def cask(token, &block)
  $misebrew_cask = CaskDSL.new(token)
  $misebrew_cask.instance_eval(&block)
  $misebrew_cask
end
