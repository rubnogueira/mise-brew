package cli

import "testing"

func TestReplaceResourceStanzas(t *testing.T) {
	src := `class Foo < Formula
  include Language::Python::Virtualenv

  url "https://example.com/foo-1.0.tar.gz"

  depends_on "python@3.13"

  # RESOURCE-ERROR: Unable to resolve "old" (x)
  resource "a" do
    url "https://files.pythonhosted.org/packages/a-1.tar.gz"
    sha256 "1"
  end

  resource "b" do
    url "https://files.pythonhosted.org/packages/b-1.tar.gz"
    sha256 "2"
  end

  def install
    virtualenv_install_with_resources
  end
end
`
	section := "  resource \"a\" do\n    url \"https://files.pythonhosted.org/packages/a-2.tar.gz\"\n    sha256 \"3\"\n  end\n\n"
	got, ok := replaceResourceStanzas(src, section, true, true)
	want := `class Foo < Formula
  include Language::Python::Virtualenv

  url "https://example.com/foo-1.0.tar.gz"

  depends_on "python@3.13"

  resource "a" do
    url "https://files.pythonhosted.org/packages/a-2.tar.gz"
    sha256 "3"
  end

  def install
    virtualenv_install_with_resources
  end
end
`
	if !ok || got != want {
		t.Fatalf("got\n%s", got)
	}
	blocks := resourceBlocksFromFormula(src)
	if blocks["b"] != "resource \"b\" do\n    url \"https://files.pythonhosted.org/packages/b-1.tar.gz\"\n    sha256 \"2\"\n  end" {
		t.Fatalf("blocks %q", blocks["b"])
	}
}
