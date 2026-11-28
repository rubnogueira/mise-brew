class Base
  def initialize(name) = @name = name
  def label = "base-#{@name}"
  def self.build(n) = new(n)
end

class Child < Base
  def initialize(name, suffix)
    super(name)
    @suffix = suffix
  end

  def label = "#{super}-#{@suffix}"
end

class Other < Base
  def label
    super + "-other"
  end
end

brew Child.new("a", "z").label
brew Other.build("b").label
brew "anc-#{Child.ancestors.first(2).map(&:to_s).join("-").downcase}"

class ConfigError < StandardError; end
class MissingError < ConfigError; end

begin
  raise MissingError, "gone"
rescue ConfigError => e
  brew "rescued-#{e.class.name.downcase}-#{e.message}"
end

begin
  raise ConfigError
rescue => e
  brew "default-msg-#{e.message.downcase}"
end

class << Base
  def made = "class-method"
end
brew Base.made
