# frozen_string_literal: true

require "bundle"

module Homebrew
  module Bundle
    # Homebrew::Bundle::Dsl backed by mise-brew's Brewfile evaluator
    # (internal/brewfile): the Brewfile is evaluated in Go, without Ruby.
    class Dsl
      class Entry
        attr_reader :type, :name, :options

        def initialize(type, name, options = {})
          @type = type
          @name = name
          @options = options
        end

        def to_s = name
      end

      attr_reader :entries, :cask_arguments, :input

      def initialize(path)
        @path = path
        path_read = path.read
        raise "path_read is nil" unless path_read

        @input = path_read
        reply = MisebrewShim.call(op: "dsl", src: @input, path: @path.to_s)
        if (error = reply["error"])
          raise RuntimeError, "Invalid Brewfile: #{error["message"]}"
        end
        raise MisebrewShim::Unsupported, reply["unsupported"] if reply["unsupported"]
        raise MisebrewShim::Unsupported, "mise-brew evaluated the Brewfile only in part" if reply["incomplete"]

        @entries = Array(reply["entries"]).map do |e|
          Entry.new(e["type"].to_sym, MisebrewShim.decode(e["name"]), MisebrewShim.decode(e["options"]))
        end
        @cask_arguments = MisebrewShim.decode(reply["cask_arguments"])
      end

      %w[brew tap cask].each do |kind|
        define_singleton_method(:"sanitize_#{kind}_name") do |name|
          MisebrewShim.call(op: "sanitize", kind:, name:)["result"]
        end
      end

      def self.method_missing(name, *) = MisebrewShim.na!("Bundle::Dsl.#{name}")
      def self.respond_to_missing?(*) = false
    end
  end
end
