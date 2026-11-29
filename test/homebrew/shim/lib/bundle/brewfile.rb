# frozen_string_literal: true

require "bundle"

module Homebrew
  module Bundle
    # Bundle::Brewfile.path backed by brewfile.Path. ENV, Dir and File lookups
    # are made here, in Ruby, so the spec's mocks of them reach the Go code.
    module Brewfile
      def self.path(dash_writes_to_stdout: false, global: false, file: nil)
        reply = MisebrewShim.call(op: "brewfile_path", file: file.to_s, global:, dash: dash_writes_to_stdout) do |kind, arg|
          case kind
          when "getenv" then ENV.fetch(arg, nil)
          when "home" then Dir.home
          when "cwd" then Dir.pwd
          when "file_exist" then File.exist?(arg)
          when "dir_exist" then Dir.exist?(arg)
          end
        end
        raise RuntimeError, reply["error"]["message"] if reply["error"]

        Pathname.new(reply["result"])
      end

      def self.method_missing(name, *) = MisebrewShim.na!("Bundle::Brewfile.#{name}")
      def self.respond_to_missing?(*) = false
    end
  end
end
