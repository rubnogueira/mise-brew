package brewfile

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
)

func runLC(t *testing.T, src string, lo LivecheckOptions) map[string]any {
	t.Helper()
	out, _, err := RunLivecheck([]byte(src), false, FormulaOptions{Name: "foo", FullName: "foo", Tap: "homebrew/core",
		Path: "foo.rb", Prefix: t.TempDir()}, FormulaRun{}, lo)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return m
}

func TestLivecheckSkip(t *testing.T) {
	m := runLC(t, `class Foo < Formula
  url "https://example.com/foo-1.0.tar.gz"
  livecheck do
    skip "No longer developed"
  end
end
`, LivecheckOptions{JSON: true})
	if m["status"] != "skipped" || fmt.Sprint(m["messages"]) != "[No longer developed]" {
		t.Fatalf("%v", m)
	}
}

func TestLivecheckPageMatchBlock(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<a href="foo-1.0.tar.gz">1.0</a> <a href="foo-1.10.tar.gz">1.10</a> <a href="foo-2.0rc1.tar.gz">rc</a>`)
	}))
	defer srv.Close()
	m := runLC(t, `class Foo < Formula
  url "https://example.com/foo-1.0.tar.gz"
  livecheck do
    url "`+srv.URL+`/"
    regex(/href=.*?foo[._-]v?(\d+(?:\.\d+)+)\.t/i)
    strategy :page_match do |page, regex|
      page.scan(regex).map { |m| m[0] }
    end
  end
end
`, LivecheckOptions{JSON: true, Verbose: true})
	v, _ := m["version"].(map[string]any)
	if v["current"] != "1.0" || v["latest"] != "1.10" || v["outdated"] != true {
		t.Fatalf("%v", m)
	}
	meta, _ := m["meta"].(map[string]any)
	if meta["strategy"] != "PageMatch" {
		t.Fatalf("meta %v", meta)
	}
}
