package cli

import "testing"

func TestRemoveStanzaBlockAndRevision(t *testing.T) {
	src := "class Foo < Formula\n  desc \"x\"\n  url \"u\"\n  license \"MIT\"\n\n  bottle do\n    sha256 all: \"a\"\n  end\n\n  def install\n  end\nend\n"
	got := removeStanzaBlock(src, "bottle")
	if want := "class Foo < Formula\n  desc \"x\"\n  url \"u\"\n  license \"MIT\"\n\n  def install\n  end\nend\n"; got != want {
		t.Fatalf("got\n%q", got)
	}
	got = addStanzaAfter(got, []string{"include", "desc", "homepage", "url", "mirror", "version", "sha256", "license"}, "  revision 1\n")
	if want := "class Foo < Formula\n  desc \"x\"\n  url \"u\"\n  license \"MIT\"\n  revision 1\n\n  def install\n  end\nend\n"; got != want {
		t.Fatalf("got\n%q", got)
	}
}
