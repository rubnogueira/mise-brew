begin
  raise ArgumentError, "bad"
rescue ArgumentError => e
  brew "rescued-#{e.message}"
end
begin
  ENV.fetch("NOPE_NOT_SET_EITHER")
rescue KeyError
  brew "keyerror"
ensure
  brew "ensured"
end
x = (Integer("zz") rescue 42)
brew "r#{x}"
def risky
  yield
rescue => e
  brew "caught-#{e.class}"
end
risky { raise "x" }
