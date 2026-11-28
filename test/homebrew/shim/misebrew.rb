# frozen_string_literal: true

require "json"
require "pathname"

# Client for ../helper: sends a request to mise-brew's Go code and decodes
# the Ruby-tagged reply. See spec_helper.rb for how results are classified.
module MisebrewShim
  # Raised for Homebrew API mise-brew has no equivalent of; the example is
  # then reported as pending, not failed.
  class NotApplicable < Exception # rubocop:disable Lint/InheritException
  end

  # mise-brew could not evaluate something Homebrew can: a real failure.
  class Unsupported < StandardError
  end

  class << self
    attr_accessor :calls, :not_applicable

    def reset!
      @calls = 0
      @not_applicable = nil
    end

    def na!(what)
      @not_applicable ||= what
      raise NotApplicable, "not implemented by mise-brew: #{what}"
    end

    def call(request)
      @calls = (@calls || 0) + 1
      io.puts(JSON.generate(request))
      loop do
        line = io.gets or raise "mise-brew helper exited"
        reply = JSON.parse(line)
        if reply.key?("callback")
          value = yield(reply["callback"], reply["arg"])
          io.puts(JSON.generate({ value: }))
          next
        end
        return reply
      end
    end

    def decode(value)
      case value
      when Array then value.map { |v| decode(v) }
      when Hash
        if value.key?("$sym") then value["$sym"].to_sym
        elsif value.key?("$float") then value["$float"].to_f
        elsif value.key?("$hash") then value["$hash"].to_h { |k, v| [decode(k), decode(v)] }
        else raise "unexpected #{value.inspect}"
        end
      else value
      end
    end

    private

    def io
      @io ||= IO.popen([ENV.fetch("MISEBREW_HB_HELPER")], "r+")
    end
  end
end
