# frozen_string_literal: true

# Loaded instead of Homebrew's spec_helper when ../run.sh runs Homebrew's own
# spec files. The files under lib/ stand in for the Homebrew classes those
# specs `require`, forwarding to mise-brew's Go code through ../helper.
#
# Each example ends up as one of:
#   passed  - mise-brew behaves as Homebrew's spec expects
#   failed  - it does not
#   pending - it needs API mise-brew does not have (Version#major, URL version
#             detection, ...), only exercised the shim and not mise-brew, or
#             is a known, documented difference (KNOWN_DIFFERENCES below)

require "rspec"
require "sorbet-runtime"
require_relative "misebrew"

# Bits of Homebrew's own spec support the selected specs use.
module Test
  module Helper
    module TestEach
      def test_each(iter, &) = iter.each(&)
      def test_each_hash(hash, &) = hash.each(&)
    end
  end
end

class Object
  def self.const_missing(name)
    return super unless name.start_with?("HOMEBREW_")

    MisebrewShim.na!(name.to_s)
  end

  def blank? = respond_to?(:empty?) ? !!empty? : !self
  def present? = !blank?
end

# Examples whose difference from Homebrew is deliberate, with the reason.
KNOWN_DIFFERENCES = {}.freeze

RSpec.configure do |config|
  config.extend Test::Helper::TestEach
  config.expect_with(:rspec) { |c| c.max_formatted_output_length = 400 }

  config.before do |example|
    reason = KNOWN_DIFFERENCES[example.full_description]
    pending(reason) if reason
  end

  config.around do |example|
    MisebrewShim.reset!
    example.run
    ex = example.example
    reason = if MisebrewShim.not_applicable
      "not implemented by mise-brew: #{MisebrewShim.not_applicable}"
    elsif MisebrewShim.calls.zero? && ex.exception.nil? && ex.execution_result.pending_message.nil?
      "exercises only the shim, not mise-brew"
    end
    if reason
      ex.instance_variable_set(:@exception, nil)
      ex.execution_result.pending_message = reason
    end
  end
end
