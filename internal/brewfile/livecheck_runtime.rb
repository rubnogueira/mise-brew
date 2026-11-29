# mise-brew's livecheck runtime: Homebrew's livecheck (livecheck.rb,
# livecheck/*.rb and livecheck/strategy/*.rb, BSD-2-Clause) on mise-brew's
# interpreter, loaded after the formula runtime (and, for casks, the cask
# prelude), before the formula or cask file is read. Requests go through
# __mb_livecheck: curl with Homebrew's arguments, git ls-remote, the GitHub
# REST API.

module Homebrew
  module Livecheck
    module Constants
      LATEST_VERSION = "<FORMULA_LATEST_VERSION>"
    end

    class Error < RuntimeError; end

    class Options
      ATTRS = %i[compressed cookies header homebrew_curl post_form post_json referer user_agent].freeze
      attr_accessor :compressed, :cookies, :header, :homebrew_curl, :post_form, :post_json, :referer, :user_agent

      def url_options
        { compressed:, cookies:, header:, homebrew_curl:, post_form:, post_json:, referer:, user_agent: }
      end

      def to_h = url_options.compact
      def to_hash = to_h.transform_keys(&:to_s)
      def empty? = to_h.empty?
      def present? = !empty?

      def dup_options
        o = Options.new
        ATTRS.each { |a| o.public_send(:"#{a}=", public_send(a)) }
        o
      end

      def merge(other)
        o = dup_options
        return o if other.nil? || other.empty?

        if other.post_form && other.post_json
          raise ArgumentError, "Cannot merge provided options using both `post_form` and `post_json`"
        end

        ATTRS.each do |a|
          v = other.public_send(a)
          o.public_send(:"#{a}=", v) unless v.nil?
        end
        if !other.post_form.nil?
          o.post_json = nil
        elsif !other.post_json.nil?
          o.post_form = nil
        end
        o
      end
    end

    # LivecheckVersion: a cask's version compared part by part (comma-separated)
    class LivecheckVersion
      include Comparable
      attr_reader :versions

      def self.create(package, version)
        versions = if Misebrew::LC.kind(package) == :cask
          version.to_s.split(",").map { Version.new(it) }
        else
          [version.is_a?(Version) ? version : Version.new(version.to_s)]
        end
        new(versions)
      end

      def initialize(versions) = @versions = versions

      def <=>(other)
        return unless other.is_a?(LivecheckVersion)

        lv = versions
        rv = other.versions
        max = [lv.count, rv.count].max
        l = r = 0
        while l < max
          a = lv[l]
          b = rv[r]
          if a.nil? && b.nil?
            l += 1
            r += 1
            next
          end
          return 1 if b.nil?
          return -1 if a.nil?

          cmp = a <=> b
          if cmp.zero?
            l += 1
            r += 1
            next
          end
          return cmp
        end
        0
      end
    end

    class BundleVersion
      include Comparable
      attr_reader :short_version, :version

      def initialize(short_version, version)
        short_version = short_version&.sub(/\s*\(#{Regexp.escape(version)}\)\Z/, "") if version
        @short_version = short_version.to_s.empty? ? nil : short_version
        @version = version.to_s.empty? ? nil : version
        return if @short_version || @version

        raise ArgumentError, "`short_version` and `version` cannot both be `nil` or empty"
      end

      def cmpv(a, b)
        return 0 if a.nil? && b.nil?
        return -1 if a.nil?
        return 1 if b.nil?

        Version.new(a) <=> Version.new(b)
      end

      def <=>(other)
        return unless other.is_a?(BundleVersion)

        d = cmpv(version, other.version)
        d = cmpv(short_version, other.short_version) if d.nil? || d.zero?
        d
      end

      def nice_version = nice_parts.join(",")

      def nice_parts
        sv = short_version
        v = version
        return [sv] if sv && sv == v

        if sv && v
          return [v] if v.match?(/\A\d+(\.\d+)+\Z/) && v.start_with?("#{sv}.")
          return [sv] if sv.match?(/\A\d+(\.\d+)+\Z/) && sv.start_with?("#{v}.")

          if sv.match?(/\A\d+(\.\d+)*\Z/) && v.match?(/\A\d+\Z/)
            return [sv] if sv.start_with?("#{v}.") || sv.end_with?(".#{v}")

            return [sv, v]
          end
        end
        [sv, v].compact
      end
    end

    module Strategy
      DEFAULT_PRIORITY = 5
      TARBALL_EXTENSION_REGEX = /\.t(?:ar(?:\.(?:bz2|gz|lz|lzma|lzo|xz|Z|zst))?|b2|bz2?|z2|az|gz|lz|lzma|xz|Z|aZ|zst)$/i
      INVALID_BLOCK_RETURN_VALUE_MSG = "Return value of a strategy block must be a string or array of strings."

      def self.all
        [Apache, Bitbucket, Cpan, Crate, ElectronBuilder, Git, GithubLatest, GithubReleases, Gnome, Gnu,
         Hackage, HeaderMatch, Json, Launchpad, Npm, PageMatch, Pypi, RubyGems, Sourceforge, Sparkle, Xml,
         Xorg, Yaml]
      end

      def self.symbol(strategy) = Misebrew::LC.underscore(strategy.name.to_s.split("::").last).to_sym
      def self.strategy_name(strategy) = strategy.name.to_s.split("::").last

      def self.from_symbol(sym)
        return if sym.nil?

        all.find { symbol(it) == sym }
      end

      def self.priority(strategy) = strategy.const_defined?(:PRIORITY) ? strategy::PRIORITY : DEFAULT_PRIORITY

      def self.from_url(url, livecheck_strategy: nil, regex_provided: false, block_provided: false)
        usable = all.select do |strategy|
          sym = symbol(strategy)
          if strategy == PageMatch
            next false if !regex_provided && !block_provided
          elsif [Json, Xml, Yaml].include?(strategy)
            next false if livecheck_strategy != sym || !block_provided
          elsif !priority(strategy).positive? && livecheck_strategy != sym
            next false
          end
          strategy.match?(url)
        end
        usable.sort_by { -priority(it) }
      end

      def self.page_content(url, options: Options.new)
        __mb_livecheck("page", url, options.to_h)
      end

      def self.page_headers(url, options: Options.new)
        __mb_livecheck("headers", url, options.to_h)
      end

      def self.handle_block_return(value)
        case value
        when String, Version
          [value.to_s]
        when Array
          value.compact.map(&:to_s).uniq
        when nil
          []
        else
          raise TypeError, INVALID_BLOCK_RETURN_VALUE_MSG
        end
      end

      def self.dash(s) = Regexp.escape(s.to_s).gsub("\\-", "-")

      class PageMatch
        PRIORITY = 0
        URL_MATCH_REGEX = %r{^https?://}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.versions_from_content(content, regex, &block)
          if block
            value = regex ? block.call(content, regex) : block.call(content)
            return Strategy.handle_block_return(value)
          end
          return [] if regex.nil?

          content.scan(regex).filter_map { it.is_a?(Array) ? it.first : it }.uniq
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          if regex.nil? && block.nil?
            raise ArgumentError, "PageMatch requires a regex or `strategy` block"
          end

          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          return match_data if url.to_s.empty?

          unless match_data[:cached]
            match_data.merge!(Strategy.page_content(url, options:))
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          versions_from_content(content, regex, &block).each do |text|
            match_data[:matches][text] = Version.new(text)
          end
          match_data
        end
      end

      # strategies that point PageMatch at a generated URL and regex
      module Generated
        def find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          generated = generate_input_values(url)
          PageMatch.find_versions(url: generated[:url], regex: regex || generated[:regex], content:, options:, &block)
        end
      end

      class Apache
        extend Generated
        URL_MATCH_REGEX = %r{^https?://(?:www\.apache\.org/dyn/.+(?:path|filename)=/?|archive\.apache\.org/dist/|dlcdn\.apache\.org/|downloads\.apache\.org/)(?<path>.+?)/(?<prefix>[^/]*?)v?\d+(?:\.\d+)+(?<suffix>/|[^/]*)}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.generate_input_values(url)
          values = {}
          match = url.match(URL_MATCH_REGEX)
          return values if match.nil?

          values[:url] = "https://archive.apache.org/dist/#{match[:path]}/"
          suffix = (match[:suffix] || "").sub(Strategy::TARBALL_EXTENSION_REGEX, ".t")
          values[:regex] = /href=["']?#{Strategy.dash(match[:prefix] || "")}v?(\d+(?:\.\d+)+)#{Strategy.dash(suffix)}/i
          values
        end
      end

      class Bitbucket
        extend Generated
        URL_MATCH_REGEX = %r{^https?://bitbucket\.org/(?<path>.+?)/(?<dl_type>get|downloads)/(?<prefix>(?:[^/]+?[_-])?)v?\d+(?:\.\d+)+(?<suffix>[^/]+)}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.generate_input_values(url)
          values = {}
          match = url.match(URL_MATCH_REGEX)
          return values if match.nil? || match[:prefix].nil? || match[:suffix].nil?

          prefix = Strategy.dash(match[:prefix])
          if match[:dl_type] == "get"
            values[:url] = "https://bitbucket.org/#{match[:path]}/downloads/?tab=tags&iframe=true&spa=0"
            values[:regex] = /<td[^>]*?class="name"[^>]*?>\s*#{prefix}v?(\d+(?:\.\d+)+)\s*?</im
          else
            values[:url] = "https://bitbucket.org/#{match[:path]}/downloads/?iframe=true&spa=0"
            suffix = Strategy.dash(match[:suffix].sub(Strategy::TARBALL_EXTENSION_REGEX, ".t"))
            values[:regex] = /href=.*?#{prefix}v?(\d+(?:\.\d+)+)#{suffix}/i
          end
          values
        end
      end

      class Cpan
        extend Generated
        URL_MATCH_REGEX = %r{^https?://(?:cpan\.metacpan\.org|www\.cpan\.org)(?<path>/authors/id(?:/[^/]+){3,}/)(?<prefix>[^/]+)-v?\d+(?:\.\d+)*(?<suffix>[^/]+)}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.generate_input_values(url)
          values = {}
          match = url.match(URL_MATCH_REGEX)
          return values if match.nil?

          values[:url] = "https://www.cpan.org#{match[:path]}"
          return values if match[:prefix].nil? || match[:suffix].nil?

          suffix = match[:suffix].sub(Strategy::TARBALL_EXTENSION_REGEX, ".t")
          values[:regex] = /href=.*?#{Strategy.dash(match[:prefix])}[._-]v?(\d+(?:\.\d+)*)#{Strategy.dash(suffix)}/i
          values
        end
      end

      class Gnu
        extend Generated
        URL_MATCH_REGEX = %r{^https?://(?:(?:[^/]+?\.)*gnu\.org/(?:gnu|software)/(?<project_name>[^/]+)/|ftpmirror\.gnu\.org/(?!non-gnu/)(?<project_name2>[^/]+)/|(?<project_name3>[^/]+)\.gnu\.org/?$)}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url) && !url.include?("savannah.")

        def self.generate_input_values(url)
          values = {}
          match = url.match(URL_MATCH_REGEX)
          return values if match.nil?

          name = match[:project_name] || match[:project_name2] || match[:project_name3]
          return values if name.to_s.empty?

          values[:url] = "https://ftpmirror.gnu.org/#{name}/"
          values[:regex] = %r{href=.*?#{Strategy.dash(name)}[._-]v?(\d+(?:\.\d+)*)(?:\.[a-z]+|/)}i
          values
        end
      end

      class Gnome
        URL_MATCH_REGEX = %r{^https?://download\.gnome\.org/sources/(?<package_name>[^/]+)/}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.generate_input_values(url)
          values = {}
          match = url.match(URL_MATCH_REGEX)
          return values if match.nil?

          name = match[:package_name]
          values[:url] = "https://download.gnome.org/sources/#{name}/cache.json"
          values[:regex] = /#{Strategy.dash(name)}-(\d+(?:\.\d+)*)\.t/i
          values
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          generated = generate_input_values(url)
          match_data = PageMatch.find_versions(url: generated[:url], regex: regex || generated[:regex], content:, options:, &block)
          if regex.nil?
            match_data[:matches].reject! do |_, version|
              next false if version.major.to_i >= 40
              next false if version.minor.nil?

              (version.minor.to_i.odd? || version.minor.to_i >= 90) ||
                (!version.patch.nil? && version.patch.to_i >= 90)
            end
          end
          match_data
        end
      end

      class Hackage
        extend Generated
        FILENAME_REGEX = /^(?<package_name>.+?)-\d+/i
        URL_MATCH_REGEX = %r{^https?://(?:downloads|hackage)\.haskell\.org(?:/[^/]+)+}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.generate_input_values(url)
          values = {}
          match = File.basename(url).match(FILENAME_REGEX)
          return values if match.nil?

          name = match[:package_name]
          values[:url] = "https://hackage.haskell.org/package/#{name}/src/"
          values[:regex] = %r{<h3>#{Strategy.dash(name)}-(.*?)/?</h3>}i
          values
        end
      end

      class Launchpad
        URL_MATCH_REGEX = %r{^https?://(?:[^/]+?\.)*launchpad\.net/(?<project_name>[^/]+)}i
        DEFAULT_REGEX = %r{class="[^"]*version[^"]*"[^>]*>\s*Latest version is (.+)\s*</}

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          match = url.match(URL_MATCH_REGEX)
          gen_url = match ? "https://launchpad.net/#{match[:project_name]}/" : nil
          PageMatch.find_versions(url: gen_url, regex: regex || DEFAULT_REGEX, content:, options:, &block)
        end
      end

      class Sourceforge
        URL_MATCH_REGEX = %r{^https?://(?:[^/]+?\.)*(?:sourceforge|sf)\.net(?:/projects?/(?<project_name>[^/]+)/|/p/(?<project_name2>[^/]+)/|(?::/cvsroot)?/(?<project_name3>[^/]+))}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.generate_input_values(url)
          values = {}
          m = url.match(URL_MATCH_REGEX)
          name = m && (m[:project_name] || m[:project_name2] || m[:project_name3])
          return values if name.to_s.empty?

          values[:url] = "https://sourceforge.net/projects/#{name}/rss" unless url.match?(%r{/rss(?:/?$|\?)})
          values[:regex] = %r{url=.*?/#{Strategy.dash(name)}/files/.*?[-_/](\d+(?:[-.]\d+)+)[-_/%.]}i
          values
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          generated = generate_input_values(url)
          PageMatch.find_versions(url: generated[:url] || url, regex: regex || generated[:regex], content:, options:, &block)
        end
      end

      class Xorg
        MODULE_REGEX = /(?<module_name>.+)-\d+/i
        URL_MATCH_REGEX = %r{^https?://(?:[^/]+?\.)*(?:x\.org/(?:[^/]+/)*individual|freedesktop\.org/(?:archive|dist|software)|archive\.mesa3d\.org)/(?:[^/]+/)*(?<module_name>.+)-\d+}i
        FILENAME_REGEX = /^(?<module_name>.+)-\d+/i
        @page_data = {}

        def self.match?(url) = URL_MATCH_REGEX.match?(url)
        def self.page_data = (@page_data ||= {})

        def self.generate_input_values(url)
          values = {}
          file_name = File.basename(url)
          match = file_name.match(FILENAME_REGEX)
          return values if match.nil? || match[:module_name].to_s.empty?

          values[:url] = url.sub("x.org/pub/", "x.org/archive/").delete_suffix(file_name)
          values[:regex] = /href=.*?#{Strategy.dash(match[:module_name])}[._-]v?(\d+(?:\.\d+)+)\.t/i
          values
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          generated = generate_input_values(url)
          gen_url = generated[:url]
          match_data = PageMatch.find_versions(url: gen_url, regex: regex || generated[:regex],
                                               content: content || page_data[gen_url], options:, &block)
          page_data[gen_url] = match_data[:content] unless match_data[:content].to_s.empty?
          match_data
        end
      end

      class Json
        PRIORITY = 0
        URL_MATCH_REGEX = %r{^https?://}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.parse_json(content)
          JSON.parse(content)
        rescue JSON::ParserError
          raise "Content could not be parsed as JSON."
        end

        def self.versions_from_content(content, regex = nil, &block)
          return [] if content.to_s.empty? || block.nil?

          json = parse_json(content)
          return [] if json.nil? || (json.respond_to?(:empty?) && json.empty?)

          value = block.arity == 2 ? block.call(json, regex) : block.call(json)
          Strategy.handle_block_return(value)
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          raise ArgumentError, "Json requires a `strategy` block" if block.nil?

          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          return match_data if url.to_s.empty?

          unless match_data[:cached]
            match_data.merge!(Strategy.page_content(url, options:))
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          versions_from_content(content, regex, &block).each { match_data[:matches][it] = Version.new(it) }
          match_data
        end
      end

      class Crate
        DEFAULT_REGEX = /^v?(\d+(?:\.\d+)+)$/i
        DEFAULT_BLOCK = proc do |json, regex|
          next if json["yanked"]
          next unless (m = json["vers"]&.match(regex))

          m[1]
        end
        URL_MATCH_REGEX = %r{^https?://static\.crates\.io/crates/(?<package>[^/]+)/.+\.crate}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.generate_input_values(url)
          values = {}
          return values unless (m = url.match(URL_MATCH_REGEX))

          pkg = m[:package].to_s.downcase
          dirs = if pkg.length < 3
            pkg.length.to_s
          elsif pkg.length == 3
            "#{pkg.length}/#{pkg[0]}"
          else
            "#{pkg[0..1]}/#{pkg[2..3]}"
          end
          values[:url] = "https://index.crates.io/#{dirs}/#{pkg}"
          values
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          generated = generate_input_values(url)
          return match_data if generated.empty?

          match_data[:url] = generated[:url]
          unless match_data[:cached]
            match_data.merge!(Strategy.page_content(match_data[:url], options:))
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          blk = block || DEFAULT_BLOCK
          content.each_line do |line|
            Json.versions_from_content(line, regex || DEFAULT_REGEX, &blk).each do |t|
              match_data[:matches][t] = Version.new(t)
            end
          end
          match_data
        end
      end

      class Npm
        DEFAULT_BLOCK = proc { |json| json["version"] }
        URL_MATCH_REGEX = %r{^https?://registry\.npmjs\.org/(?<package_name>.+?)/-/}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          m = url.match(URL_MATCH_REGEX)
          return match_data if m.nil?

          match_data[:url] = "https://registry.npmjs.org/#{URI.encode_www_form_component(m[:package_name])}/latest"
          unless match_data[:cached]
            match_data.merge!(Strategy.page_content(match_data[:url], options:))
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          Json.versions_from_content(content, regex, &(block || DEFAULT_BLOCK)).each do |t|
            match_data[:matches][t] = Version.new(t)
          end
          match_data
        end
      end

      class Pypi
        DEFAULT_BLOCK = proc do |json, regex|
          version = json.dig("info", "version")
          next if version.to_s.empty?

          regex ? version[regex, 1] : version
        end
        FILENAME_REGEX = /(?<package_name>.+)-.*?(?<suffix>\.tar\.[a-z0-9]+|\.[a-z0-9]+)$/i
        URL_MATCH_REGEX = %r{^https?://files\.pythonhosted\.org/packages(?:/[^/]+)+/(?<package_name>.+)-.*?(?<suffix>\.tar\.[a-z0-9]+|\.[a-z0-9]+)$}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          match_data = { matches: {}, regex:, url: }
          m = File.basename(url).match(FILENAME_REGEX)
          return match_data if m.nil?

          json_url = "https://pypi.org/pypi/#{m[:package_name].gsub(/%20|_/, "-")}/json"
          Json.find_versions(url: json_url, regex:, content:, options:, &(block || DEFAULT_BLOCK))
        end
      end

      class RubyGems
        DEFAULT_BLOCK = proc { |json| json["version"] }
        URL_MATCH_REGEX = %r{^https?://rubygems\.org/(?:downloads|gems/[^/]+/versions)/(?<gem_name>.+)-(?<version>\d+(?:\.[0-9A-Za-z]+)*)(?:-(?<platform>.+))?\.gem$}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          match_data = { matches: {}, regex:, url: }
          m = url.match(URL_MATCH_REGEX)
          return match_data if m.nil? || m[:gem_name].nil?

          json_url = "https://rubygems.org/api/v1/versions/#{URI.encode_www_form_component(m[:gem_name])}/latest.json"
          Json.find_versions(url: json_url, regex:, content:, options:, &(block || DEFAULT_BLOCK))
        end
      end

      class Xml
        PRIORITY = 0
        URL_MATCH_REGEX = %r{^https?://}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.parse_xml(content)
          tries = 0
          begin
            REXML::Document.new(content)
          rescue REXML::UndefinedNamespaceException => e
            prefix = e.to_s[/Undefined prefix ([^ ]+) found/i, 1]
            raise "Could not identify undefined prefix." if prefix.to_s.empty?

            tries += 1
            raise "Could not parse XML after removing undefined prefix." if tries > 1

            content = content.gsub(%r{(</?| )#{Regexp.escape(prefix)}:}, '\1')
            retry
          end
        end

        def self.element_text(element, child_path = nil)
          element = element.get_elements(child_path).first if child_path && !child_path.empty?
          return if element.nil?

          text = element.text
          return if text.to_s.strip.empty?

          text.strip
        end

        def self.versions_from_content(content, regex = nil, &block)
          return [] if content.to_s.empty? || block.nil?

          xml = parse_xml(content)
          value = if regex
            block.call(xml, regex)
          elsif block.arity == 2
            raise "Two arguments found in `strategy` block but no regex provided."
          else
            block.call(xml)
          end
          Strategy.handle_block_return(value)
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          raise ArgumentError, "Xml requires a `strategy` block" if block.nil?

          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          return match_data if url.to_s.empty?

          unless match_data[:cached]
            match_data.merge!(Strategy.page_content(url, options:))
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          versions_from_content(content, regex, &block).each { match_data[:matches][it] = Version.new(it) }
          match_data
        end
      end

      class Yaml
        PRIORITY = 0
        URL_MATCH_REGEX = %r{^https?://}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.parse_yaml(content)
          YAML.safe_load(content, permitted_classes: [Date, Time])
        rescue StandardError
          raise "Content could not be parsed as YAML."
        end

        def self.versions_from_content(content, regex = nil, &block)
          return [] if content.to_s.empty? || block.nil?

          yaml = parse_yaml(content)
          value = if regex
            block.call(yaml, regex)
          elsif block.arity == 2
            raise "Two arguments found in `strategy` block but no regex provided."
          else
            block.call(yaml)
          end
          Strategy.handle_block_return(value)
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          raise ArgumentError, "Yaml requires a `strategy` block" if block.nil?

          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          return match_data if url.to_s.empty?

          unless match_data[:cached]
            match_data.merge!(Strategy.page_content(url, options:))
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          versions_from_content(content, regex, &block).each { match_data[:matches][it] = Version.new(it) }
          match_data
        end
      end

      class ElectronBuilder
        PRIORITY = 0
        URL_MATCH_REGEX = %r{^https?://.+/[^/]+\.ya?ml(?:\?[^/?]+)?$}i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          if regex && block.nil?
            raise ArgumentError, "ElectronBuilder only supports a regex when using a `strategy` block"
          end

          Yaml.find_versions(url:, regex:, content:, options:, &(block || proc { |yaml| yaml["version"] }))
        end
      end

      class HeaderMatch
        PRIORITY = 0
        URL_MATCH_REGEX = %r{^https?://}i
        DEFAULT_HEADERS_TO_CHECK = ["content-disposition", "location"].freeze

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.versions_from_content(headers, regex = nil, &block)
          merged = {}
          headers.each { merged.merge!(it) }
          if block
            first = block.parameters[0]
            value = if first.nil? || [[:opt, :headers], [:req, :headers], [:rest], [:req]].include?(first)
              regex ? block.call(merged, regex) : block.call(merged)
            elsif [[:opt, :all_headers], [:req, :all_headers]].include?(first)
              regex ? block.call(headers, regex) : block.call(headers)
            else
              raise ArgumentError, "First argument of HeaderMatch `strategy` block must be `headers` or `all_headers`"
            end
            return Strategy.handle_block_return(value)
          end

          DEFAULT_HEADERS_TO_CHECK.filter_map do |name|
            value = merged[name]
            value = value.last if value.is_a?(Array)
            next if value.to_s.empty?

            if regex
              value[regex, 1]
            else
              v = Version.detect(value)
              v&.to_s
            end
          end.uniq
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          return match_data if url.to_s.empty?

          content = if content
            Json.parse_json(content)
          else
            match_data[:content] = Strategy.page_headers(url, options:)
          end
          return match_data if content.nil? || content.empty?

          versions_from_content(content, regex, &block).each { match_data[:matches][it] = Version.new(it) }
          match_data[:content] = JSON.generate(match_data[:content]) unless match_data[:cached]
          match_data
        end
      end

      class Git
        PRIORITY = 8
        TAG_REGEX = %r{^\h+\s+refs/tags/(.+?)(?:\^\{\})?$}
        DEFAULT_REGEX = /\D*(.+)/
        GITEA_INSTANCES = %w[codeberg.org gitea.com opendev.org tildegit.org].freeze
        GOGS_INSTANCES = %w[lolg.it].freeze

        def self.preprocess_url(url)
          uri = begin
            URI.parse(url)
          rescue StandardError
            return url
          end
          host = uri.host
          path = uri.path
          return url if host.nil? || path.to_s.empty?

          host = "github.com" if host == "github.s3.amazonaws.com"
          path = path.delete_prefix("/").delete_suffix(".git")
          scheme = uri.scheme
          processed = nil
          if host == "github.com"
            return url if path.match?(%r{/releases/latest/?$})

            owner, repo = path.delete_prefix("downloads/").split("/")
            processed = "#{scheme}://#{host}/#{owner}/#{repo}.git"
          elsif GITEA_INSTANCES.include?(host)
            return url if path.match?(%r{/releases/latest/?$})

            owner, repo = path.split("/")
            processed = "#{scheme}://#{host}/#{owner}/#{repo}.git"
          elsif GOGS_INSTANCES.include?(host)
            owner, repo = path.split("/")
            processed = "#{scheme}://#{host}/#{owner}/#{repo}.git"
          elsif host == "git.sr.ht"
            owner, repo = path.split("/")
            processed = "#{scheme}://#{host}/#{owner}/#{repo}"
          elsif path.include?("/-/archive/")
            processed = url.sub(%r{/-/archive/.*$}i, ".git")
          end
          processed || url
        end

        # DownloadStrategyDetector: a git URL
        def self.match?(url)
          url = preprocess_url(url)
          return true if url.match?(%r{^git://}) || url.match?(%r{^https?://.+\.git$}) || url.match?(%r{^git@})
          return true if url.match?(%r{^https?://git\.sr\.ht/[^/]+/[^/]+$})
          return true if url.match?(%r{^https?://(?:www\.)?(?:github|gitlab|codeberg)\.(?:com|org)/[^/]+/[^/]+\.git$})

          false
        end

        def self.ls_remote_tags(url) = __mb_livecheck("ls_remote", url)
        def self.tags_from_content(content) = content.scan(TAG_REGEX).flatten.uniq

        def self.versions_from_content(content, regex = nil, &block)
          tags = tags_from_content(content)
          return [] if tags.empty?

          if block
            value = if regex
              block.call(tags, regex)
            elsif block.arity == 2
              block.call(tags, DEFAULT_REGEX)
            else
              block.call(tags)
            end
            return Strategy.handle_block_return(value)
          end
          r = regex || DEFAULT_REGEX
          tags.filter_map { it[r, 1] }.uniq
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          return match_data if url.to_s.empty?

          unless match_data[:cached]
            match_data.merge!(ls_remote_tags(url))
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          versions_from_content(content, regex, &block).each do |t|
            next unless t.is_a?(String)

            match_data[:matches][t] = Version.new(t)
          end
          match_data
        end
      end

      class GithubReleases
        PRIORITY = 0
        URL_MATCH_REGEX = %r{^https?://github\.com/(?:downloads/)?(?<username>[^/]+)/(?<repository>[^/]+)}i
        DEFAULT_REGEX = /v?(\d+(?:\.\d+)+)/i

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.generate_input_values(url, path: "releases")
          values = {}
          m = url.delete_suffix(".git").match(URL_MATCH_REGEX)
          return values if m.nil?

          values[:url] = "https://api.github.com/repos/#{m[:username]}/#{m[:repository]}/#{path}"
          values
        end

        def self.versions_from_content(content, regex, &block)
          return [] if content.to_s.empty?

          json = Json.parse_json(content)
          return [] if json.nil? || (json.respond_to?(:empty?) && json.empty?)

          if block
            return Strategy.handle_block_return(block.call(json, regex))
          end

          json = [json] unless json.is_a?(Array)
          json.compact.filter_map do |release|
            next if !release.is_a?(Hash) || release.empty?
            next if release["draft"] || release["prerelease"]

            release["tag_name"]&.[](regex, 1)
          end.uniq
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          regex ||= DEFAULT_REGEX
          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          generated = generate_input_values(url)
          return match_data if generated.empty?

          match_data[:url] = generated[:url]
          unless match_data[:cached]
            if ENV["HOMEBREW_NO_GITHUB_API"].to_s != ""
              raise "GithubReleases cannot be used when `HOMEBREW_NO_GITHUB_API` is set"
            end

            match_data[:content] = __mb_livecheck("github", generated[:url])
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          versions_from_content(content, regex, &block).each { match_data[:matches][it] = Version.new(it) }
          match_data
        end
      end

      class GithubLatest
        PRIORITY = 0

        def self.match?(url) = GithubReleases.match?(url)

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          regex ||= GithubReleases::DEFAULT_REGEX
          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          generated = GithubReleases.generate_input_values(url, path: "releases/latest")
          return match_data if generated.empty?

          match_data[:url] = generated[:url]
          unless match_data[:cached]
            if ENV["HOMEBREW_NO_GITHUB_API"].to_s != ""
              raise "GithubLatest cannot be used when `HOMEBREW_NO_GITHUB_API` is set"
            end

            match_data[:content] = __mb_livecheck("github", generated[:url])
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          GithubReleases.versions_from_content(content, regex, &block).each { match_data[:matches][it] = Version.new(it) }
          match_data
        end
      end

      class Sparkle
        PRIORITY = 0
        URL_MATCH_REGEX = %r{^https?://}i
        APPCAST_MACOS_STRINGS = ["macos", "osx"].freeze

        class Item
          attr_accessor :title, :link, :channel, :release_notes_link, :pub_date, :os, :url, :bundle_version,
                        :minimum_system_version

          def initialize(**data) = data.each { |k, v| instance_variable_set(:"@#{k}", v) }
          def version = bundle_version&.version
          def short_version = bundle_version&.short_version
          def nice_version = bundle_version&.nice_version
        end

        def self.match?(url) = URL_MATCH_REGEX.match?(url)

        def self.items_from_content(content)
          xml = Xml.parse_xml(content)
          xml.get_elements("//rss//channel//item").filter_map do |item|
            enclosure = item.elements["enclosure"]
            url = short_version = version = os = nil
            if enclosure
              url = enclosure["url"]
              short_version = enclosure["sparkle:shortVersionString"] || enclosure["shortVersionString"]
              version = enclosure["sparkle:version"] || enclosure["version"]
              os = enclosure["sparkle:os"] || enclosure["os"]
            end
            title = Xml.element_text(item, "title")
            link = Xml.element_text(item, "link")
            url ||= link
            channel = Xml.element_text(item, "sparkle:channel") || Xml.element_text(item, "channel")
            release_notes_link = Xml.element_text(item, "sparkle:releaseNotesLink") || Xml.element_text(item, "releaseNotesLink")
            short_version ||= Xml.element_text(item, "sparkle:shortVersionString") || Xml.element_text(item, "shortVersionString")
            version ||= Xml.element_text(item, "sparkle:version") || Xml.element_text(item, "version")
            min_text = (Xml.element_text(item, "sparkle:minimumSystemVersion") || Xml.element_text(item, "minimumSystemVersion"))&.gsub(/\A\D+|\D+\z/, "")
            minimum_system_version = (MacOSVersion.new(min_text) rescue nil) if min_text && !min_text.empty?
            pub_date = Xml.element_text(item, "pubDate")&.then { |d| (Time.parse(d) rescue nil) }
            if (match = title&.match(/(\d+(?:\.\d+)*)\s*(\([^)]+\))?\Z/))
              short_version ||= match[1]
              version ||= match[2]
            end
            bundle_version = BundleVersion.new(short_version, version) if short_version || version
            data = { title:, link:, channel:, release_notes_link:, pub_date:, os:, url:, bundle_version:,
                     minimum_system_version: }.compact
            next if data.empty?

            data[:pub_date] ||= Time.at(0)
            Item.new(**data)
          end
        end

        def self.filter_items(items)
          items.select do |item|
            next false if item.os && APPCAST_MACOS_STRINGS.none?(item.os)

            true
          end
        end

        def self.sort_items(items)
          items.sort do |a, b|
            c = a.pub_date.to_i <=> b.pub_date.to_i
            c = ((a.bundle_version <=> b.bundle_version) || 0) if c.zero? && a.bundle_version && b.bundle_version
            c
          end.reverse
        end

        def self.versions_from_content(content, regex = nil, &block)
          items = sort_items(filter_items(items_from_content(content)))
          return [] if items.empty?

          item = items.first
          if block
            first = block.parameters[0]
            value = if first.nil? || [[:opt, :item], [:req, :item], [:rest], [:req]].include?(first)
              regex ? block.call(item, regex) : block.call(item)
            elsif [[:opt, :items], [:req, :items]].include?(first)
              regex ? block.call(items, regex) : block.call(items)
            else
              raise ArgumentError, "First argument of Sparkle `strategy` block must be `item` or `items`"
            end
            return Strategy.handle_block_return(value)
          end
          v = item.nice_version
          v.to_s.empty? ? [] : [v]
        end

        def self.find_versions(url:, regex: nil, content: nil, options: Options.new, &block)
          if regex && block.nil?
            raise ArgumentError, "Sparkle only supports a regex when using a `strategy` block"
          end

          match_data = { matches: {}, regex:, url: }
          match_data[:cached] = true if content
          return match_data if url.to_s.empty?

          unless match_data[:cached]
            match_data.merge!(Strategy.page_content(url, options:))
            content = match_data[:content]
          end
          return match_data if content.to_s.empty?

          versions_from_content(content, regex, &block).each { match_data[:matches][it] = Version.new(it) }
          match_data
        end
      end
    end

    NO_CURRENT_VERSION_MSG = "Unable to identify current version"
    NO_VERSIONS_MSG = "Unable to get versions"
    UNSTABLE_VERSION_KEYWORDS = %w[alpha beta bpo dev experimental prerelease preview rc].freeze

    def self.debug_puts(*lines) = lines.each { puts it }

    def self.livecheck_url_to_string(livecheck_url, pkg)
      kind = Misebrew::LC.kind(pkg)
      s = case livecheck_url
      when String then livecheck_url
      when :url then (kind == :cask || kind == :resource) ? Misebrew::LC.url(pkg) : nil
      when :head then kind == :formula ? pkg.head&.url : nil
      when :stable then kind == :formula ? pkg.stable&.url : nil
      when :homepage then kind == :resource ? nil : Misebrew::LC.homepage(pkg)
      end
      if livecheck_url.is_a?(Symbol) && s.nil?
        raise ArgumentError, "`url #{livecheck_url.inspect}` does not reference a checkable URL"
      end

      s
    end

    def self.checkable_urls(pkg)
      urls = []
      case Misebrew::LC.kind(pkg)
      when :formula
        if (stable = pkg.stable)
          urls << stable.url
          urls.concat(stable.mirrors)
        end
        urls << pkg.head.url if pkg.head
        urls << pkg.homepage if pkg.homepage
      when :cask
        urls << Misebrew::LC.url(pkg) if Misebrew::LC.url(pkg)
        urls << pkg.homepage if pkg.homepage
      when :resource
        urls << pkg.url
      end
      urls.compact.uniq
    end

    def self.filter_unstable_versions!(matches, livecheck_defined:)
      matches.delete_if do |_m, version|
        next true if version.nil?
        next false if livecheck_defined

        UNSTABLE_VERSION_KEYWORDS.any? { version.to_s.include?(it) }
      end
    end

    # every strategy's #find_versions takes url: (required), regex:, content:
    # and options:
    def self.find_versions_parameters(_strategy) = %i[url regex content options]

    def self.print_strategy_info(original_url:, url:, url_spec:, url_options:, strategies:, strategy:, regex:, verbose:)
      puts
      if url_spec.is_a?(Symbol)
        puts "URL (#{url_spec}):".ljust(18, " ") + original_url
      elsif original_url && original_url != "None"
        puts "URL:              #{original_url}"
      end
      puts "URL (processed):  #{url}" if url != original_url
      puts "URL Options:      #{url_options}" unless url_options.empty?
      if !strategies.empty? && verbose
        puts "Strategies:       #{strategies.map { Strategy.strategy_name(it) }.join(", ")}"
      end
      puts "Strategy:         #{Strategy.strategy_name(strategy)}" if strategy
      puts "Regex:            #{regex.inspect}" if regex
    end

    def self.print_strategy_result(url:, regex:, strategy_url:, final_url:, strategy_regex:, cached:)
      puts "URL (strategy):   #{strategy_url}" if strategy_url && strategy_url != url
      puts "URL (final):      #{final_url}" if final_url
      puts "Regex (strategy): #{strategy_regex.inspect}" if strategy_regex && strategy_regex != regex
      puts "Cached?:          Yes" if cached == true
    end

    def self.print_matches(matches, verbose:, heading: "Matched Versions")
      puts
      puts "#{heading}:"
      if verbose
        matches.each { |m, v| puts "#{m} => #{v.inspect}" }
      elsif !matches.empty?
        puts matches.values.join(", ")
      end
    end

    def self.url_metadata(original_url:, url:, url_symbol:, strategy_url:, final_url:, url_options:)
      { symbol: url_symbol, original: original_url, processed: (url if url != original_url),
        strategy: (strategy_url if strategy_url && strategy_url != url), final: final_url,
        options: (url_options.empty? ? nil : url_options) }.compact
    end

    def self.status_hash(pkg, status, messages = nil, full_name: false, verbose: false)
      h = {}
      case Misebrew::LC.kind(pkg)
      when :formula then h[:formula] = Misebrew::LC.name(pkg, full_name)
      when :cask then h[:cask] = Misebrew::LC.name(pkg, full_name)
      when :resource then h[:resource] = pkg.name
      end
      h[:status] = status
      h[:messages] = messages if messages.is_a?(Array)
      h[:meta] = { livecheck_defined: Misebrew::LC.livecheck_defined?(pkg) }
      h[:meta][:head_only] = true if Misebrew::LC.kind(pkg) == :formula && pkg.head_only?
      h
    end

    def self.throttle_allows_bump?(version, rate)
      version = Version.new(version.to_s) unless version.is_a?(Version)
      (version.patch.to_i % rate).zero?
    end

    def self.throttled_version(pkg, map, latest, rate: nil, days: nil, debug: false, verbose: false)
      throttled = rate ? map.select { |_m, v| throttle_allows_bump?(v, rate) } : {}
      elapsed = days && __mb_livecheck_throttle_elapsed(days)
      latest_throttled = if elapsed
        latest
      elsif (v = throttled.values.max_by { LivecheckVersion.create(pkg, it) })
        Version.new(v.to_s)
      end
      if debug
        print_matches(throttled, heading: "Matched Throttled Versions", verbose:)
        puts "#{latest_throttled} (throttle interval elapsed)" if latest_throttled == latest && throttled.empty?
      end
      latest_throttled
    end

    def self.__mb_livecheck_throttle_elapsed(days)
      return false if days <= 0

      ts = MISEBREW_LIVECHECK_LAST_UPDATED.to_i
      return false if ts.zero?

      Time.now.to_i - ts >= days * 86_400
    end

    def self.latest_version(pkg, referenced: nil, references: [], json: false, full_name: false, verbose: false,
                            debug: false)
      kind = Misebrew::LC.kind(pkg)
      livecheck_defined = Misebrew::LC.livecheck_defined?(pkg)
      livecheck = Misebrew::LC.livecheck(pkg)
      ref_lc = referenced && Misebrew::LC.livecheck(referenced)
      options = ref_lc ? ref_lc.options.merge(livecheck.options) : livecheck.options.dup_options
      url_options = options.to_h
      lc_url = livecheck.url || ref_lc&.url
      lc_regex = livecheck.regex || ref_lc&.regex
      lc_strategy = livecheck.strategy || ref_lc&.strategy
      lc_block = livecheck.strategy_block || ref_lc&.strategy_block
      lc_throttle = livecheck.throttle || ref_lc&.throttle
      lc_throttle_days = livecheck.throttle_days || ref_lc&.throttle_days
      ref_pkg = referenced || pkg
      url_string = livecheck_url_to_string(lc_url, ref_pkg) if lc_url
      urls = url_string ? [url_string] : checkable_urls(ref_pkg)

      if debug
        if kind == :formula
          puts "Formula:          #{Misebrew::LC.name(pkg, full_name)}"
          puts "Head only?:       true" if pkg.head_only?
        else
          puts "Cask:             #{Misebrew::LC.name(pkg, full_name)}"
        end
        puts "livecheck block?: #{livecheck_defined ? "Yes" : "No"}"
        if lc_throttle || lc_throttle_days
          items = []
          items << "#{lc_throttle} #{lc_throttle == 1 ? "version" : "versions"}" if lc_throttle
          items << "#{lc_throttle_days} #{lc_throttle_days == 1 ? "day" : "days"}" if lc_throttle_days
          puts "Throttle:         #{items.join(" or ")}"
        end
        references.each do |r|
          label = Misebrew::LC.kind(r) == :formula ? "Formula Ref:      " : "Cask Ref:         "
          puts "#{label}#{Misebrew::LC.name(r, full_name)}"
        end
      end

      checked = []
      urls.each_with_index do |original_url, i|
        url = original_url
        next if checked.include?(url)

        strategies = Strategy.from_url(url, livecheck_strategy: lc_strategy, regex_provided: !lc_regex.nil?,
                                            block_provided: !lc_block.nil?)
        strategy = Strategy.from_symbol(lc_strategy) || strategies.first
        next unless strategy

        name = Strategy.strategy_name(strategy)
        if strategy.respond_to?(:preprocess_url)
          url = strategy.preprocess_url(url)
          next if checked.include?(url)
        end

        if debug
          print_strategy_info(original_url:, url:, url_spec: lc_url, url_options:, strategies:, strategy:,
                              regex: lc_regex, verbose:)
        end

        unless lc_strategy.nil?
          if lc_url.nil?
            next # "#{name} strategy requires a URL"
          elsif lc_strategy != :page_match && !strategies.include?(strategy)
            next
          end
        end

        params = find_versions_parameters(strategy)
        kwargs = { cask: (kind == :cask ? pkg : nil), url:, regex: lc_regex, options: }.select { |k, v| params.include?(k) && !v.nil? }
        data = strategy.find_versions(**kwargs, &lc_block)
        map = data[:matches]
        regex = data[:regex]
        messages = data[:messages]
        checked << url

        if messages.is_a?(Array) && map.empty?
          puts messages unless json
          next if i + 1 < urls.length

          return status_hash(pkg, "error", messages, full_name:, verbose:)
        end

        if debug
          print_strategy_result(url:, regex: lc_regex, strategy_url: data[:url], final_url: data[:final_url],
                                strategy_regex: data[:regex], cached: data[:cached])
        end

        filter_unstable_versions!(map, livecheck_defined:)
        next if map.empty?

        print_matches(map, verbose:) if debug
        info = { latest: Version.new(map.values.max_by { LivecheckVersion.create(pkg, it) }.to_s) }
        if lc_throttle || lc_throttle_days
          info[:latest_throttled] = throttled_version(pkg, map, info[:latest], rate: lc_throttle,
                                                      days: lc_throttle_days, debug:, verbose:)
        end

        if json && verbose
          info[:meta] = {}
          unless references.empty?
            info[:meta][:references] = references.map do |r|
              Misebrew::LC.kind(r) == :formula ? { formula: Misebrew::LC.name(r, full_name) } : { cask: Misebrew::LC.name(r, full_name) }
            end
          end
          if url != "None"
            info[:meta][:url] = url_metadata(original_url:, url:,
                                             url_symbol: (lc_url if lc_url.is_a?(Symbol) && url_string),
                                             strategy_url: data[:url], final_url: data[:final_url], url_options:)
          end
          info[:meta][:strategy] = name
          info[:meta][:strategies] = strategies.map { Strategy.strategy_name(it) } unless strategies.empty?
          info[:meta][:regex] = regex.inspect if regex
          info[:meta][:cached] = true if data[:cached] == true
          info[:meta][:throttle] = lc_throttle if lc_throttle
          info[:meta][:throttle_days] = lc_throttle_days if lc_throttle_days
          info[:content] = data[:content] if data[:content] && %w[Crate Pypi].include?(name)
        end
        return info
      end
      nil
    end

    def self.resource_version(resource, formula_latest, json: false, full_name: false, debug: false, verbose: false)
      livecheck_defined = Misebrew::LC.livecheck_defined?(resource)
      if debug
        puts "\n\n"
        puts "Resource:         #{resource.name}"
        puts "livecheck block?: #{livecheck_defined ? "Yes" : "No"}"
      end
      info = {}
      livecheck = Misebrew::LC.livecheck(resource)
      options = livecheck.options.dup_options
      url_options = options.to_h
      reference = livecheck.formula
      lc_url = livecheck.url
      lc_regex = livecheck.regex
      lc_strategy = livecheck.strategy
      lc_block = livecheck.strategy_block
      url_string = livecheck_url_to_string(lc_url, resource) if lc_url
      urls = if reference == :parent
        ["None"]
      else
        url_string ? [url_string] : checkable_urls(resource)
      end
      checked = []
      urls.each_with_index do |original_url, i|
        url = original_url.gsub(Constants::LATEST_VERSION, formula_latest)
        next if checked.include?(url)

        strategies = Strategy.from_url(url, livecheck_strategy: lc_strategy, regex_provided: !lc_regex.nil?,
                                            block_provided: !lc_block.nil?)
        strategy = Strategy.from_symbol(lc_strategy) || strategies.first
        next if strategy.nil? && reference != :parent

        name = strategy && Strategy.strategy_name(strategy)
        if strategy.respond_to?(:preprocess_url)
          url = strategy.preprocess_url(url)
          next if checked.include?(url)
        end
        if debug
          print_strategy_info(original_url:, url:, url_spec: lc_url, url_options:, strategies:, strategy:,
                              regex: lc_regex, verbose:)
        end
        unless lc_strategy.nil?
          next if lc_strategy != :page_match && !strategies.include?(strategy)
        end
        data = nil
        if reference == :parent
          map = { formula_latest => Version.new(formula_latest) }
          cached = true
        else
          params = find_versions_parameters(strategy)
          kwargs = { url:, regex: lc_regex, options: }.select { |k, v| params.include?(k) && !v.nil? }
          data = strategy.find_versions(**kwargs, &lc_block)
          map = data[:matches]
          regex = data[:regex]
          messages = data[:messages]
          cached = data[:cached]
        end
        checked << url
        if messages.is_a?(Array) && map.empty?
          puts messages unless json
          next if i + 1 < urls.length

          return status_hash(resource, "error", messages, verbose:)
        end
        if debug
          print_strategy_result(url:, regex: lc_regex, strategy_url: data&.[](:url), final_url: data&.[](:final_url),
                                strategy_regex: data&.[](:regex), cached:)
        end
        filter_unstable_versions!(map, livecheck_defined:)
        next if map.empty?

        print_matches(map, verbose:) if debug
        current = resource.version
        return status_hash(resource, "error", [NO_CURRENT_VERSION_MSG], verbose:) if current.nil?

        latest = Version.new(map.values.max_by { LivecheckVersion.create(resource, it) }.to_s)
        info = {
          resource: resource.name,
          version: { current: current.to_s, latest: latest.to_s, outdated: current < latest,
                     newer_than_upstream: current > latest },
        }
        info[:meta] = { livecheck_defined: }
        info[:meta][:references] = [{ formula: Misebrew::LC.name(Misebrew::LC.owner, full_name), symbol: :parent }] if reference == :parent
        if url != "None"
          info[:meta][:url] = url_metadata(original_url:, url:,
                                           url_symbol: (lc_url if lc_url.is_a?(Symbol) && url_string),
                                           strategy_url: data&.[](:url), final_url: data&.[](:final_url), url_options:)
        end
        info[:meta][:strategy] = name if name
        info[:meta][:strategies] = strategies.map { Strategy.strategy_name(it) } unless strategies.empty?
        info[:meta][:regex] = regex.inspect if regex
        info[:meta][:cached] = true if cached == true
      rescue StandardError => e
        Misebrew::LC.failed!
        return status_hash(resource, "error", [e.to_s], verbose:) if json

        Misebrew::LC.report_error(resource.name, e)
        return {}
      end
      info
    end

    # SkipConditions
    module SkipConditions
      def self.skip_information(pkg, full_name: false, verbose: false, extract_plist: true)
        kind = Misebrew::LC.kind(pkg)
        defined = Misebrew::LC.livecheck_defined?(pkg)
        lc = Misebrew::LC.livecheck(pkg)
        stable_url = kind == :formula ? pkg.stable&.url : nil
        msg = if lc.skip_msg && !lc.skip_msg.empty?
          lc.skip_msg
        elsif !defined && stable_url
          if stable_url.match?(%r{https?://storage\.googleapis\.com/google-code-archive-downloads/}i)
            "Stable URL is from Google Code Archive"
          elsif stable_url.match?(%r{https?://web\.archive\.org/}i)
            "Stable URL is from Internet Archive"
          elsif stable_url.match?(%r{https?://gist\.github(?:usercontent)?\.com/}i)
            "Stable URL is a GitHub Gist"
          end
        end
        if lc.skip? || msg
          return Livecheck.status_hash(pkg, "skipped", msg ? [msg] : nil, full_name:, verbose:)
        end

        case kind
        when :formula
          if pkg.head_only? && !pkg.any_version_installed?
            return Livecheck.status_hash(pkg, "error", ["HEAD only formula must be installed to be checkable"], full_name:, verbose:)
          end
          return Livecheck.status_hash(pkg, "disabled", full_name:, verbose:) if !defined && pkg.misebrew_disabled?
          return Livecheck.status_hash(pkg, "deprecated", full_name:, verbose:) if pkg.misebrew_deprecated? && !defined
          return Livecheck.status_hash(pkg, "versioned", full_name:, verbose:) if pkg.versioned_formula? && !defined
        when :cask
          return Livecheck.status_hash(pkg, "disabled", full_name:, verbose:) if !defined && pkg.misebrew_disabled?
          if pkg.misebrew_deprecated? && !defined && !(pkg.misebrew_disable_date && pkg.misebrew_deprecation_reason == :fails_gatekeeper_check)
            return Livecheck.status_hash(pkg, "deprecated", full_name:, verbose:)
          end
          if !extract_plist && lc.strategy == :extract_plist
            return Livecheck.status_hash(pkg, "skipped", ["Use `--extract-plist` to enable checking multiple casks with ExtractPlist strategy"], full_name:, verbose:)
          end
          return Livecheck.status_hash(pkg, "latest", full_name:, verbose:) if pkg.version.to_s == "latest" && !defined
          return Livecheck.status_hash(pkg, "unversioned", full_name:, verbose:) if pkg.misebrew_url_unversioned? && !defined
        end
        {}
      end

      def self.referenced_skip_information(ref, original_name, full_name: false, verbose: false, extract_plist: true)
        info = skip_information(ref, full_name:, verbose:, extract_plist:)
        return if info.empty?

        ref_name = Misebrew::LC.name(ref, full_name)
        ref_type = Misebrew::LC.kind(ref)
        if info[:status] != "error" && !(info[:status] == "skipped" && Misebrew::LC.livecheck(ref).skip?)
          end_msg = info[:status] == "skipped" ? "automatically skipped" : "skipped as #{info[:status]}"
          raise "Referenced #{ref_type} (#{ref_name}) is #{end_msg}"
        end

        info[ref_type] = original_name
        info
      end
    end

    def self.resolve_reference(pkg, first = pkg, references = [], full_name: false, debug: false)
      lc = Misebrew::LC.livecheck(pkg)
      return [nil, references] if lc.formula.nil? && lc.cask.nil?

      ref = if lc.formula
        lc.formula == :parent ? nil : __mb_livecheck("load", "formula", lc.formula)
      else
        __mb_livecheck("load", "cask", lc.cask)
      end
      return [nil, references] if ref.nil?

      ref_name = Misebrew::LC.name(ref, true)
      if ref_name == Misebrew::LC.name(first, true) || ref_name == Misebrew::LC.name(pkg, true) ||
         references.any? { Misebrew::LC.name(it, true) == ref_name }
        if debug
          puts "Reference Chain:"
          puts Misebrew::LC.name(first, full_name)
          references << ref
          references.each { puts Misebrew::LC.name(it, full_name) }
        end
        raise "Circular formula/cask reference encountered"
      end
      references << ref
      nxt, refs = resolve_reference(ref, first, references, full_name:, debug:)
      [nxt || ref, refs]
    end

    # One package of run_checks: its info hash (or a skip/status hash), nil
    # when it prints nothing.
    def self.check(pkg, full_name: false, check_resources: false, json: false, newer_only: false,
                   extract_plist: false, debug: false, quiet: false, verbose: false)
      kind = Misebrew::LC.kind(pkg)
      name = Misebrew::LC.name(pkg, full_name)
      referenced, references = resolve_reference(pkg, full_name:, debug:)
      skip_info = if referenced
        SkipConditions.referenced_skip_information(referenced, name, full_name:, verbose:, extract_plist:)
      end
      skip_info ||= SkipConditions.skip_information(pkg, full_name:, verbose:, extract_plist:)
      unless skip_info.empty?
        return skip_info if json && !newer_only
        return { misebrew_print_skip: skip_info } if !newer_only && !quiet

        return
      end

      current = Misebrew::LC.current_version(pkg)
      if current.nil?
        raise Error, NO_CURRENT_VERSION_MSG unless json
        return if quiet

        return status_hash(pkg, "error", [NO_CURRENT_VERSION_MSG], full_name:, verbose:)
      end
      current_str = current.to_s
      current_v = LivecheckVersion.create(pkg, current)
      version_info = nil
      latest = if kind == :formula && pkg.head_only? && pkg.head
        c = __mb_livecheck("head_commit", pkg.head.url)
        c ? Version.new(c) : nil
      else
        version_info = latest_version(pkg, referenced:, references:, json:, full_name:, verbose:, debug:)
        version_info[:latest] if version_info && version_info[:latest]
      end

      resource_info = nil
      if check_resources && kind == :formula && !pkg.resources.empty?
        resource_info = pkg.resources.filter_map do |res|
          r_skip = SkipConditions.skip_information(res, verbose:)
          next r_skip unless r_skip.empty?

          r = resource_version(res, latest.to_s, json:, full_name:, debug:, verbose:)
          r.empty? ? status_hash(res, "error", [NO_VERSIONS_MSG], verbose:) : r
        end
        Misebrew::LC.failed! if resource_info.any? { it[:status] == "error" }
        resource_info.each { it.delete(:meta) } if json && !verbose
      end

      if latest.nil?
        raise Error, NO_VERSIONS_MSG unless json
        return if quiet
        return version_info if version_info.is_a?(Hash) && version_info[:status] && version_info[:messages]

        out = status_hash(pkg, "error", [NO_VERSIONS_MSG], full_name:, verbose:)
        out[:resources] = resource_info if resource_info
        return out
      end

      if (m = latest.to_s.match(/(.*)-release$/)) && !current_str.match?(/.*-release$/)
        latest = Version.new(m[1])
      end
      latest_str = latest.to_s
      latest_v = LivecheckVersion.create(pkg, latest)
      info = {}
      info[kind] = name
      outdated = kind == :formula && pkg.head_only? ? current_str != latest_str : (current_v <=> latest_v) == -1
      newer = (kind == :cask || (kind == :formula && !pkg.head_only?)) && (current_v <=> latest_v) == 1
      info[:version] = { current: current_str, latest: latest_str, latest_throttled: version_info&.[](:latest_throttled)&.to_s,
                         outdated:, newer_than_upstream: newer }.compact
      info[:meta] = { livecheck_defined: Misebrew::LC.livecheck_defined?(pkg) }
      info[:meta][:head_only] = true if kind == :formula && pkg.head_only?
      info[:meta].merge!(version_info[:meta]) if version_info.is_a?(Hash) && version_info.key?(:meta)
      info[:resources] = resource_info if resource_info
      return if newer_only && !info[:version][:outdated]

      info.delete(:meta) if json && !verbose
      info
    rescue StandardError => e
      Misebrew::LC.failed!
      return if quiet
      return status_hash(pkg, "error", [e.to_s], full_name:, verbose:) if json

      { misebrew_error: e.to_s, misebrew_error_class: e.class.name, misebrew_resources: resource_info }
    end
  end
end

# the livecheck DSL (livecheck.rb's Livecheck)
class Livecheck
  attr_reader :options, :skip_msg, :strategy_block, :throttle_days
  attr_accessor :misebrew_package

  def initialize(package = nil)
    @misebrew_package = package
    @options = Homebrew::Livecheck::Options.new
    @referenced_cask_name = nil
    @referenced_formula_name = nil
    @regex = nil
    @skip = false
    @skip_msg = nil
    @strategy = nil
    @strategy_block = nil
    @throttle = nil
    @throttle_days = nil
    @url = nil
  end

  def cask(name = nil)
    return @referenced_cask_name if name.nil?

    @referenced_cask_name = name if name.is_a?(String)
  end

  def formula(name = nil)
    return @referenced_formula_name if name.nil?

    @referenced_formula_name = name if name.is_a?(String) || name == :parent
  end

  def regex(pattern = nil)
    return @regex if pattern.nil?

    @regex = pattern if pattern.is_a?(Regexp)
  end

  def skip(msg = nil)
    @skip_msg = msg if msg.is_a?(String)
    @skip = true
  end

  def skip? = @skip

  def strategy(symbol = nil, &block)
    @strategy_block = block if block
    return @strategy if symbol.nil?

    @strategy = symbol if symbol.is_a?(Symbol)
  end

  def strategy_value = @strategy

  def throttle(rate = nil, days: nil)
    @throttle_days = days unless days.nil?
    return @throttle if rate.nil?

    @throttle = rate if rate.is_a?(Integer)
  end

  def url(url = nil, compressed: nil, cookies: nil, header: nil, homebrew_curl: nil, post_form: nil, post_json: nil,
          referer: nil, user_agent: nil)
    raise ArgumentError, "`compressed` option should only be `false` or omitted" if compressed == true
    raise ArgumentError, "`homebrew_curl` option should only be `true` or omitted" if homebrew_curl == false
    if (post_form && post_json) || (@options.post_form && post_json) || (@options.post_json && post_form)
      raise ArgumentError, "Only use `post_form` or `post_json`, not both"
    end

    @options.compressed = compressed unless compressed.nil?
    @options.cookies = cookies unless cookies.nil?
    @options.header = header unless header.nil?
    @options.homebrew_curl = homebrew_curl unless homebrew_curl.nil?
    @options.post_form = post_form unless post_form.nil?
    @options.post_json = post_json unless post_json.nil?
    @options.referer = referer unless referer.nil?
    @options.user_agent = user_agent unless user_agent.nil?
    case url
    when nil then @url
    when String, :head, :homepage, :stable, :url then @url = url
    when Symbol then raise ArgumentError, "#{url.inspect} is not a valid URL shorthand"
    end
  end

  def version = @misebrew_package.version
  def arch = @misebrew_package.respond_to?(:arch) ? @misebrew_package.arch : (Misebrew.arm? ? :arm64 : :x86_64)
  def os = Misebrew.macos? ? :macos : :linux
end

class Formula
  class << self
    def livecheck(&block)
      @livecheck_value ||= Livecheck.new(self)
      if block
        __misebrew_ignoring_gaps do
          @livecheck_value.instance_eval(&block)
        rescue StandardError
          nil
        end
      end
      @livecheck_value
    end
  end

  def livecheck = self.class.livecheck_value || (@misebrew_default_livecheck ||= Livecheck.new(self.class))
  def livecheck_defined? = !self.class.livecheck_value.nil?
  def stable = (s = self.class.stable_spec).url ? s : nil
  def head = (h = self.class.head_spec).url ? h : nil
  def homepage = self.class.homepage
  def head_only? = stable.nil? && !head.nil?
  def misebrew_deprecated? = !!self.class.instance_variable_get(:@deprecated)
  def misebrew_disabled? = !!self.class.instance_variable_get(:@disabled)
  def misebrew_full_name = @misebrew_full_name || full_name
end

class Resource
  def livecheck(&block)
    @livecheck ||= Livecheck.new(self)
    if block
      @livecheck_defined = true
      __misebrew_ignoring_gaps do
        @livecheck.instance_eval(&block)
      rescue StandardError
        nil
      end
    end
    @livecheck
  end

  def livecheck_defined? = !!@livecheck_defined
end

module Misebrew
  module LC
    @failed = false

    def self.failed! = (@failed = true)
    def self.failed? = @failed
    def self.owner = $misebrew_livecheck_owner

    def self.kind(pkg)
      return :resource if pkg.is_a?(Resource)
      return :formula if pkg.is_a?(Formula)

      :cask
    end

    def self.underscore(s) = s.gsub(/([A-Z]+)([A-Z][a-z])/, '\1_\2').gsub(/([a-z\d])([A-Z])/, '\1_\2').downcase

    def self.name(pkg, full_name)
      case kind(pkg)
      when :formula then full_name ? pkg.misebrew_full_name : pkg.misebrew_full_name.split("/").last
      when :cask then full_name ? pkg.misebrew_full_token : pkg.token
      else pkg.name.to_s
      end
    end

    def self.livecheck(pkg)
      case kind(pkg)
      when :cask
        lc = pkg.livecheck
        lc.misebrew_package ||= pkg
        lc
      else pkg.livecheck
      end
    end

    def self.livecheck_defined?(pkg) = pkg.livecheck_defined?
    def self.url(pkg) = kind(pkg) == :resource ? pkg.url : pkg.url&.to_s
    def self.homepage(pkg) = pkg.homepage

    def self.current_version(pkg)
      case kind(pkg)
      when :formula
        if pkg.head_only?
          v = MISEBREW_LIVECHECK_HEAD_VERSION
          v.empty? ? nil : Version.new(v.delete_prefix("HEAD-"))
        else
          pkg.stable&.version
        end
      when :cask then pkg.version.to_s.empty? ? nil : Version.new(pkg.version.to_s)
      else pkg.version
      end
    end

    def self.report_error(name, error)
      $stderr.puts "Error: #{name}: #{error}"
    end
  end
end

if defined?(CaskDSL)
  class CaskDSL
    def livecheck(&block)
      @livecheck.misebrew_package ||= self
      return @livecheck unless block

      @misebrew_livecheck_defined = true
      __misebrew_ignoring_gaps do
        @livecheck.instance_eval(&block)
      rescue StandardError
        nil
      end
      @no_autobump_message ||= "extract_plist" if @livecheck.strategy == :extract_plist
      @livecheck
    end

    def livecheck_defined? = !!@misebrew_livecheck_defined
    def misebrew_deprecated? = !!@deprecated
    def misebrew_disabled? = !!@disabled
    def misebrew_disable_date = @disable_date
    def misebrew_deprecation_reason = @deprecation_reason
    def misebrew_full_token = MISEBREW_CASK_FULL_TOKEN.empty? ? token : MISEBREW_CASK_FULL_TOKEN
    def misebrew_url_unversioned? = !@url.nil? && version.to_s != "latest" && !@url.to_s.include?(version.to_s)
  end
end
