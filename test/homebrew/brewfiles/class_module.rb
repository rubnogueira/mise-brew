module Packages
  CORE = %w[git jq].freeze
  WORK = { "awscli" => { link: true }, "terraform" => {} }.freeze

  def self.core = CORE
  def self.work_names = WORK.keys

  module Casks
    LIST = %w[firefox iterm2]
    def self.each(&) = LIST.each(&)
  end
end
Packages.core.each { |f| brew f }
Packages::WORK.each { |name, opts| brew name, **opts }
Packages::Casks.each { |c| cask c }
brew "count-#{Packages.work_names.size}"

module Helpers
  extend self
  def tool(n) = "tool-#{n}"
end
brew Helpers.tool("a")

module Fns
  module_function
  def x(n) = "fn-#{n}"
end
brew Fns.x(1)

class Machine
  attr_reader :role, :tags
  attr_accessor :extra
  ROLES = %i[home work].freeze

  def initialize(role, *tags)
    raise ArgumentError, "unknown role #{role}" unless ROLES.include?(role)
    @role = role
    @tags = tags
  end

  def work? = role == :work
  def to_s = "machine-#{role}"
  def <=>(other) = role <=> other.role
  include Comparable
end

m = Machine.new(:work, "gpu", "dev")
brew "work-only" if m.work?
brew m.to_s
brew "#{m}-interp"
m.extra = "x1"
brew "extra-#{m.extra}"
brew "tags-#{m.tags.join("-")}"
brew "cmp" if Machine.new(:home) < m
begin
  Machine.new(:moon)
rescue ArgumentError => e
  brew "caught-#{e.message.split.last}"
end

class Machine
  def gpu? = tags.include?("gpu")
end
brew "gpu" if m.gpu?
brew "is-machine" if m.is_a?(Machine)
brew "responds" if m.respond_to?(:gpu?)
brew "class-#{m.class.name.downcase}"
