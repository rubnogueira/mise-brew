# frozen_string_literal: true

# Homebrew's Version#<=> (Library/Homebrew/version.rb, run by Ruby) and
# mise-brew's version.Compare must agree on every pair of these versions.
VERSIONS = %w[
  0 0.1 0.1.0 1 1.0 1.0.0 1.0.0.1 1.0.1 1.1 1.2 1.10 1.2.3 1.2.10 2 2.0 10 20260901 20261022
  1.0a 1.0a1 1.0b 1.0b2 1.0beta 1.0beta2 1.0alpha 1.0alpha4 1.0pre 1.0pre1 1.0rc 1.0rc1 1.0rc10
  1.0p 1.0p1 1.0p12 1.0-p1 1.0.post1 1.0post1 1.0-1 1.0_1 1.0-dev 1.0dev 1.0.dev1
  1.2.3a 1.2.3b 1.2.3z 1.2.3alpha4 1.2.3beta2 1.2.3rc3 1.2.3-p34 1.2.3.4 1.2.3.4a
  R13B R15B01 R16B R16B-2 R16B01 R16B02-1 r1a OTP-17.0
  2.0.0-rc.1 2.0.0-beta.11 2.0.0+build 9e 9e1 9.9 v1.2 v1.10 1.0~beta 0.9.9-a
  HEAD HEAD-abcdef HEAD-fedcba 3.6.4 3.6.4a 1.1.1w 1.1.1za 2024.10.01 2024-10-01 5.0.0-alpha
  1.0.0-SNAPSHOT 8u292 11.0.11+9 1.21.0 1.3.1-1ubuntu1
].freeze

RSpec.describe "Version#<=> vs mise-brew" do
  VERSIONS.each do |a|
    it "orders #{a} against the others like Homebrew" do
      diffs = VERSIONS.filter_map do |b|
        want = Version.new(a) <=> Version.new(b)
        got = MisebrewShim.call(op: "version_cmp", a:, b:)["result"]
        "#{a} <=> #{b}: Homebrew #{want.inspect}, mise-brew #{got.inspect}" if got != want
      end
      expect(diffs).to be_empty, diffs.join("\n")
    end
  end
end
