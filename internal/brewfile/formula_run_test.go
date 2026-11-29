package brewfile

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tarball writes dir's files as name/... into a .tar.gz and returns its path
// and sha256.
func tarball(t *testing.T, root, name string, files map[string]string) (string, string) {
	t.Helper()
	src := filepath.Join(root, "src", name)
	for p, body := range files {
		full := filepath.Join(src, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(root, name+".tar.gz")
	cmd := exec.Command("tar", "-czf", out, "-C", filepath.Join(root, "src"), name)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tar: %v\n%s", err, b)
	}
	data, _ := os.ReadFile(out)
	sum := sha256.Sum256(data)
	return out, hex.EncodeToString(sum[:])
}

func localRun(t *testing.T, root, phase, version string, stdout *bytes.Buffer) FormulaRun {
	return FormulaRun{
		Phase: phase, Version: version, Temp: filepath.Join(root, "tmp"), LogDir: filepath.Join(root, "logs"),
		Stdout: stdout, Stderr: stdout,
		Fetch: func(r FetchRequest) (string, error) {
			p := strings.TrimPrefix(r.URL, "file://")
			data, err := os.ReadFile(p)
			if err != nil {
				return "", err
			}
			sum := sha256.Sum256(data)
			if r.SHA256 != "" && hex.EncodeToString(sum[:]) != r.SHA256 {
				t.Errorf("%s: checksum mismatch", r.Name)
			}
			return p, nil
		},
		Extract: func(file, dir, base string) error {
			if strings.HasSuffix(file, ".tar.gz") {
				return exec.Command("tar", "-xf", file, "-C", dir).Run()
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, base), data, 0o644)
		},
	}
}

func TestRunFormulaInstallPostInstallTest(t *testing.T) {
	if _, err := exec.LookPath("patch"); err != nil {
		t.Skip("patch is not installed")
	}
	root := t.TempDir()
	prefix := filepath.Join(root, "prefix")
	_ = os.MkdirAll(filepath.Join(root, "tmp"), 0o755)
	main, mainSHA := tarball(t, root, "hello-1.0", map[string]string{
		"Makefile":    "install:\n\tmkdir -p $(PREFIX)/bin\n\tcp hello.sh.in $(PREFIX)/bin/hello\n\tchmod +x $(PREFIX)/bin/hello\n",
		"hello.sh.in": "#!/bin/sh\necho \"@GREETING@, world\"\n",
		"README.md":   "read me\n",
		"COPYING":     "license\n",
		"NOTES.build": "not a metafile\n",
	})
	extra, extraSHA := tarball(t, root, "extra-2.0", map[string]string{"data.txt": "data\n"})
	src := `class Hello < Formula
  desc "Says hello"
  url "file://` + main + `"
  sha256 "` + mainSHA + `"
  license "MIT"

  resource "extra" do
    url "file://` + extra + `"
    sha256 "` + extraSHA + `"
  end

  patch :DATA

  post_install_steps do
    mkdir_p "hello", base: :var
    write "hello/state", "ready", base: :var
  end

  def install
    inreplace "hello.sh.in", "@GREETING@", "Hello"
    system "make", "install", "PREFIX=#{prefix}"
    resource("extra").stage { pkgshare.install "data.txt" }
    bin.install_symlink bin/"hello" => "hi"
    (share/"hello/info.txt").write "v#{version} #{Dir.pwd == buildpath.to_s}\n"
    mkdir "sub" do
      touch "inside"
      (prefix/"from_sub").write Dir["*"].join(",")
    end
  end

  test do
    assert_equal "Hello, world!\n", shell_output("#{bin}/hello")
    assert_match "world", shell_output("#{bin}/hi")
    (testpath/"x").write "y"
    assert_path_exists testpath/"x"
  end
end
__END__
--- a/hello.sh.in
+++ b/hello.sh.in
@@ -1,2 +1,2 @@
 #!/bin/sh
-echo "@GREETING@, world"
+echo "@GREETING@, world!"
`
	o := FormulaOptions{Name: "hello", Path: filepath.Join(root, "hello.rb"), Prefix: prefix, Cellar: filepath.Join(prefix, "Cellar")}
	var out bytes.Buffer
	res, err := RunFormula([]byte(src), o, localRun(t, root, "install", "", &out))
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	keg := filepath.Join(prefix, "Cellar", "hello", "1.0")
	if res.Version != "1.0" || res.Prefix != keg {
		t.Errorf("result = %+v", res)
	}
	for p, want := range map[string]string{
		"bin/hello":            "#!/bin/sh\necho \"Hello, world!\"\n",
		"share/hello/data.txt": "data\n",
		"share/hello/info.txt": "v1.0 true\n",
		"README.md":            "read me\n",
		"COPYING":              "license\n",
		"from_sub":             "inside",
	} {
		b, err := os.ReadFile(filepath.Join(keg, p))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", p, b, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(keg, "NOTES.build")); err == nil {
		t.Error("NOTES.build should not be installed as a metafile")
	}
	if l, err := os.Readlink(filepath.Join(keg, "bin", "hi")); err != nil || l != "hello" {
		t.Errorf("bin/hi -> %q, %v", l, err)
	}
	if !strings.Contains(out.String(), "==> make install PREFIX="+keg) {
		t.Errorf("no ohai for the make command:\n%s", out.String())
	}
	if logs, _ := filepath.Glob(filepath.Join(root, "logs", "01.make.log")); len(logs) != 1 {
		t.Errorf("no log for make")
	}
	if left, _ := os.ReadDir(filepath.Join(root, "tmp")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}

	out.Reset()
	if _, err := RunFormula([]byte(src), o, localRun(t, root, "post_install", "1.0", &out)); err != nil {
		t.Fatalf("post_install: %v\n%s", err, out.String())
	}
	if b, err := os.ReadFile(filepath.Join(prefix, "var", "hello", "state")); err != nil || string(b) != "ready\n" {
		t.Errorf("var/hello/state = %q, %v", b, err)
	}

	out.Reset()
	if _, err := RunFormula([]byte(src), o, localRun(t, root, "test", "1.0", &out)); err != nil {
		t.Fatalf("test: %v\n%s", err, out.String())
	}

	// a failing assertion is reported as one
	bad := strings.Replace(src, `"Hello, world!\n"`, `"Goodbye"`, 1)
	out.Reset()
	_, err = RunFormula([]byte(bad), o, localRun(t, root, "test", "1.0", &out))
	var fe *FormulaError
	if err == nil || !errorsAs(err, &fe) || fe.Class != "Minitest::Assertion" || !strings.Contains(fe.Msg, `Expected: "Goodbye"`) {
		t.Errorf("failing test: %#v", err)
	}
}

func TestRunFormulaFailedCommand(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "prefix")
	_ = os.MkdirAll(filepath.Join(root, "tmp"), 0o755)
	main, sha := tarball(t, root, "broken-1.0", map[string]string{"configure": "echo checking...; echo oops >&2; exit 3\n"})
	src := `class Broken < Formula
  url "file://` + main + `"
  sha256 "` + sha + `"
  def install
    system "sh", "./configure", *std_configure_args
  end
end
`
	var out bytes.Buffer
	_, err := RunFormula([]byte(src), FormulaOptions{Name: "broken", Prefix: prefix, Cellar: filepath.Join(prefix, "Cellar")}, localRun(t, root, "install", "", &out))
	var fe *FormulaError
	if err == nil || !errorsAs(err, &fe) || fe.Class != "BuildError" || !strings.HasPrefix(fe.Msg, "Failed executing: sh ./configure --disable-debug") {
		t.Fatalf("err = %#v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "checking...\noops\n") {
		t.Errorf("the log's tail is not shown:\n%s", out.String())
	}
}

func errorsAs(err error, target **FormulaError) bool { return errors.As(err, target) }

// Test blocks start servers and talk to programs: spawn, fork { exec },
// Process.kill/wait, IO.popen, Open3 and PTY.
func TestRunFormulaProcesses(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "prefix")
	keg := filepath.Join(prefix, "Cellar", "procs", "1.0")
	_ = os.MkdirAll(filepath.Join(root, "tmp"), 0o755)
	_ = os.MkdirAll(keg, 0o755)
	src := `class Procs < Formula
  url "file:///nonexistent/procs-1.0.tar.gz"
  test do
    pid = spawn "sleep", "30"
    assert_nil Process.wait(pid, Process::WNOHANG)
    Process.kill "TERM", pid
    Process.wait pid
    refute_predicate $?, :success?

    pid = fork do
      $stdout.reopen(testpath/"forked.txt")
      exec "echo", "from fork"
    end
    Process.wait(pid)
    assert_equal "from fork\n", (testpath/"forked.txt").read

    # a fork that doesn't exec runs beside the caller
    pid = fork do
      sleep 0.3
      touch testpath/"late"
    end
    refute_path_exists testpath/"late"
    Process.wait(pid)
    assert_path_exists testpath/"late"
    assert_predicate $?, :success?

    pid = spawn "sh", "-c", "echo out; echo err >&2", [:out, :err] => (testpath/"both.txt").to_s
    Process.wait(pid)
    assert_equal "out\nerr\n", (testpath/"both.txt").read

    assert_equal "HELLO\n", IO.popen(["tr", "a-z", "A-Z"], "r+") { |io| io.write("hello\n"); io.close_write; io.read }
    out, err, status = Open3.capture3("sh", "-c", "cat; echo e >&2; exit 3", stdin_data: "in")
    assert_equal ["in", "e\n", 3], [out, err, status.exitstatus]
    Open3.popen3("cat") do |stdin, stdout, _, wait|
      stdin.puts "line"
      stdin.close
      assert_equal "line\n", stdout.read
      assert_predicate wait.value, :success?
    end

    PTY.spawn("sh", "-c", "test -t 0 && echo tty; read x; echo got $x") do |r, w, pid|
      assert r.expect("tty", 5)
      w.write "it\n"
      assert r.expect(/got (\w+)/, 5)
      Process.wait(pid)
    end
    # without a block the command keeps running; its terminal ends in EIO
    r, w, pid = PTY.spawn("sh", "-c", "stty size; echo started; sleep 0.2")
    r.winsize = [30, 100]
    assert r.expect("started", 5)
    Process.wait(pid)
    w.close
    assert_raises(Errno::EIO) { loop { r.readpartial(1024) } } if OS.linux?
    assert_kind_of Float, Process.clock_gettime(Process::CLOCK_MONOTONIC)

    server = TCPServer.new("127.0.0.1", 0)
    port = server.addr[1]
    TCPSocket.open("localhost", port) { |s| s.write("ping\n") }
    assert_equal "ping\n", server.accept.gets
    server.close
    assert_raises(Errno::ECONNREFUSED) { TCPSocket.new("127.0.0.1", port) }

    assert_raises(Timeout::Error) { Timeout.timeout(0.2) { loop { 1 + 1 } } }
    assert_raises(Timeout::Error) { Timeout.timeout(0.2) { Process.wait(spawn("sleep", "5")) } }
    assert_equal 2, Timeout.timeout(5) { 1 + 1 }
    assert_equal 64, Digest::SHA256.hexdigest("x").length
    assert_equal 32, SecureRandom.hex.length
  end
end
`
	var out bytes.Buffer
	o := FormulaOptions{Name: "procs", Prefix: prefix, Cellar: filepath.Join(prefix, "Cellar")}
	if _, err := RunFormula([]byte(src), o, localRun(t, root, "test", "1.0", &out)); err != nil {
		t.Fatalf("test: %v\n%s", err, out.String())
	}
}

// The Ruby standard library and Homebrew internals formula code reaches
// for: threads, YAML, REXML, X.509 certificates, Date, URI, Set, Find, UNIX
// sockets, Checksum, and other formulae through Keg, Tab, CoreTap and
// dependency walks.
func TestRunFormulaStdlib(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "prefix")
	cellar := filepath.Join(prefix, "Cellar")
	keg := filepath.Join(cellar, "libs", "1.0")
	pyKeg := filepath.Join(cellar, "python@3.14", "3.14.1")
	for _, d := range []string{filepath.Join(root, "tmp"), keg, filepath.Join(pyKeg, "bin"), filepath.Join(prefix, "opt")} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = os.WriteFile(filepath.Join(pyKeg, "bin", "python3.14"), []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(filepath.Join(pyKeg, "INSTALL_RECEIPT.json"), []byte(`{"built_as_bottle":true,"poured_from_bottle":true,"source":{"spec":"stable"}}`), 0o644)
	_ = os.Symlink(pyKeg, filepath.Join(prefix, "opt", "python@3.14"))
	certPEM := testCertificate(t)
	_ = os.WriteFile(filepath.Join(root, "certs.pem"), []byte(certPEM+certPEM), 0o644)
	sum := sha256.Sum256([]byte("payload"))
	src := `class Libs < Formula
  url "file:///nonexistent/libs-1.0.tar.gz"
  pypi_packages extra_packages: %w[a b]

  test do
    # threads: a server answering while the main thread connects
    server = TCPServer.new("127.0.0.1", 0)
    port = server.addr[1]
    responder = Thread.new do
      socket = server.accept
      line = socket.gets
      socket.print "echo #{line}"
      socket.close
    end
    reply = TCPSocket.open("127.0.0.1", port) { |s| s.write("hi\n"); s.read }
    assert_equal "echo hi\n", reply
    assert responder.join(5)
    refute_predicate responder, :alive?
    assert_equal 42, Thread.new(40) { |n| n + 2 }.value
    sleeper = Thread.new { sleep }
    sleeper.kill
    refute_predicate sleeper.join(5), :alive?
    assert_raises(RuntimeError) { Thread.new { raise "boom" }.join }
    output = +""
    reader = Thread.new do
      IO.popen(["sh", "-c", "echo one; sleep 0.2; echo two"]) { |io| output << io.read }
    end
    started = Process.clock_gettime(Process::CLOCK_MONOTONIC)
    sleep 0.1
    assert_operator Process.clock_gettime(Process::CLOCK_MONOTONIC) - started, :>=, 0.1
    reader.join
    assert_equal "one\ntwo\n", output
    # IO.pipe handed to commands: as stdout, and at its own descriptor
    assert_equal "hi\n", IO.pipe { |r, w| pid = spawn("echo", "hi", out: w); w.close; Process.wait(pid); r.read }
    fd_out = IO.pipe do |r, w|
      pid = spawn("sh", "-c", "echo fd >&#{w.fileno}", w => w)
      w.close
      Process.wait(pid)
      r.read
    end
    assert_equal "fd\n", fd_out
    assert_equal "ok\n", IO.popen(["sh", "-c", "echo ok"], &:read)
    q = Queue.new
    Thread.new { q << 1; q << 2 }
    assert_equal [1, 2], [q.pop, q.pop]

    # Kernel: which, catch/throw
    assert_equal "/bin/sh", which("sh", "/nonexistent:/bin").to_s
    assert_nil which("no-such-tool-here")
    assert_equal 7, catch(:done) { [1, 2].each { throw :done, 7 }; 0 }
    assert_raises(UncaughtThrowError) { throw :nobody }

    # YAML
    data = YAML.safe_load(<<~YAML)
      name: demo
      count: 3
      ratio: 1.5
      on: true
      list: [a, b]
      nested:
        key: ~
    YAML
    assert_equal({ "name" => "demo", "count" => 3, "ratio" => 1.5, "on" => true, "list" => %w[a b], "nested" => { "key" => nil } }, data)
    (testpath/"c.yml").write({ "a" => [1, "two"], "b" => { "c" => true } }.to_yaml)
    assert_equal({ "a" => [1, "two"], "b" => { "c" => true } }, YAML.load_file(testpath/"c.yml"))
    assert_equal({ a: 1 }, YAML.load("a: 1", symbolize_names: true))

    # REXML
    doc = REXML::Document.new(<<~XML)
      <?xml version="1.0"?>
      <project xmlns="http://maven.apache.org/POM/4.0.0">
        <version>1.2.3</version>
        <files><directory name="src"/><directory name="lib"/></files>
        <linescore away="3"><inning n="1"/><inning n="2"/></linescore>
      </project>
    XML
    assert_equal "project", doc.root.name
    assert_equal "src", doc.root.elements["files/directory"].attributes["name"]
    assert_equal 2, doc.root.elements.to_a("linescore/inning").size
    assert_equal "3", doc.root.elements["linescore"].attributes["away"]
    assert_equal "1.2.3", REXML::XPath.first(doc, "string(/pom:project/pom:version)", "pom" => "http://maven.apache.org/POM/4.0.0")
    assert_equal %w[src lib], REXML::XPath.match(doc, "//directory").map { it.attributes["name"] }
    assert_equal "1.2.3", doc.root.elements["version"].text

    # OpenSSL::X509
    certs = OpenSSL::X509::Certificate.load_file("` + filepath.Join(root, "certs.pem") + `")
    assert_equal 2, certs.size
    assert_equal 64, Digest::SHA256.hexdigest(certs.first.public_key.public_to_der).length
    assert_equal certs.first.to_pem, certs.last.to_pem
    assert_match "CN=mise-brew test", certs.first.subject.to_s

    # Date, URI, ERB::Util, Set, Find
    assert_match(/\A\d{4}-\d{2}-\d{2}\z/, Date.today.iso8601)
    assert_equal "20250722", Date.parse("22 Jul 2025").strftime("%Y%m%d")
    assert_equal 1, Date.new(2024, 3, 1) - Date.new(2024, 2, 29)
    assert_equal "1700000000", DateTime.parse("2023-11-14T22:13:20Z").strftime("%s")
    uri = URI("https://example.com:8443/a/b?x=1&y=two#frag")
    assert_equal ["https", "example.com", 8443, "/a/b", "frag"], [uri.scheme, uri.host, uri.port, uri.path, uri.fragment]
    assert_equal({ "x" => "1", "y" => "two" }, URI.decode_www_form(uri.query).to_h)
    assert_equal "https://example.com/c/d", URI.join("https://example.com/a/b", "/c/d").to_s
    assert_equal "a%20b%2Fc", ERB::Util.url_encode("a b/c")
    set = Set.new([1, 2])
    set << 2 << 3
    assert_equal [1, 2, 3], set.to_a
    assert_includes set, 3
    assert_equal Set[1, 2], [2, 1, 1].to_set
    (testpath/"tree/a/skip").mkpath
    (testpath/"tree/b").mkpath
    touch testpath/"tree/a/skip/x"
    touch testpath/"tree/a/y"
    seen = []
    Find.find(testpath/"tree") do |path|
      Find.prune if File.basename(path) == "skip"
      seen << path.delete_prefix("#{testpath}/")
    end
    assert_equal %w[tree tree/a tree/a/y tree/b], seen

    # UNIXSocket (UNIX_BEGIN)
    unix = UNIXServer.new(testpath/"s.sock")
    got = Thread.new { unix.accept.read }
    sock = UNIXSocket.new(testpath/"s.sock")
    assert_equal 5, sock.sendmsg("hello")
    sock.close
    assert_equal "hello", got.value
    # UNIX_END

    # Checksum
    (testpath/"payload").write "payload"
    (testpath/"payload").verify_checksum Checksum.new("` + hex.EncodeToString(sum[:]) + `")
    assert_raises(ChecksumMismatchError) { (testpath/"payload").verify_checksum Checksum.new("00") }

    # other formulae
    python = Keg.for(HOMEBREW_PREFIX/"opt/python@3.14/bin/python3.14").to_formula
    assert_equal "python@3.14", python.name
    assert_equal %w[python@3.13], python.versioned_formulae.map(&:name)
    assert_equal Formula["python3"], python
    assert Tab.for_formula(python).built_as_bottle
    refute Tab.for_formula(Formula["missing"]).built_as_bottle
    assert_includes Keg.keg_link_directories, "share"
    assert_equal %w[libs mpdecimal python@3.14], CoreTap.instance.formula_names.sort
    pruned = []
    names = Formula["libs"].recursive_dependencies do |_, dep|
      next Dependable::PRUNE if dep.build?

      pruned << dep.name
    end.map(&:name)
    assert_equal %w[mpdecimal python@3.14], names
    assert_equal "python@3.14", Formula["libs"].dep("python").name
    assert_equal %w[a b], pypi_packages_info.extra_packages
  end
end
`
	// probe at a path as long as the test's own socket (testpath is
	// root/tmp/libs-test-NNNNNNNNNN): macOS caps socket paths at 104 bytes
	probeDir := filepath.Join(root, "tmp", "libs-test-0000000000")
	_ = os.MkdirAll(probeDir, 0o755)
	l, err := net.Listen("unix", filepath.Join(probeDir, "s.sock"))
	_ = os.RemoveAll(probeDir)
	if err != nil {
		t.Logf("UNIX sockets are not permitted here: %v", err)
		i, j := strings.Index(src, "    # UNIXSocket (UNIX_BEGIN)"), strings.Index(src, "    # UNIX_END\n")
		src = src[:i] + src[j:]
	} else {
		l.Close()
	}
	infos := map[string]string{
		"libs":        `{"name":"libs","aliases":[],"versions":{"stable":"1.0"},"dependencies":["python@3.14"],"build_dependencies":["cmake"]}`,
		"python@3.14": `{"name":"python@3.14","aliases":["python3"],"versions":{"stable":"3.14.1"},"versioned_formulae":["python@3.13"],"dependencies":["mpdecimal"]}`,
		"python@3.13": `{"name":"python@3.13","versions":{"stable":"3.13.9"}}`,
		"mpdecimal":   `{"name":"mpdecimal","versions":{"stable":"4.0"}}`,
		"cmake":       `{"name":"cmake","versions":{"stable":"4.1"},"dependencies":["never-reached"]}`,
	}
	run := localRun(t, root, "test", "1.0", &bytes.Buffer{})
	var out bytes.Buffer
	run.Stdout, run.Stderr = &out, &out
	run.Lookup = func(name string) string {
		if name == "python3" {
			name = "python@3.14"
		}
		return infos[name]
	}
	run.FormulaNames = func() []string { return []string{"python@3.14", "libs", "mpdecimal"} }
	o := FormulaOptions{Name: "libs", Prefix: prefix, Cellar: cellar}
	if _, err := RunFormula([]byte(src), o, run); err != nil {
		t.Fatalf("test: %v\n%s", err, out.String())
	}
}

// testCertificate is a self-signed certificate, PEM-encoded.
func testCertificate(t *testing.T) string {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mise-brew test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// A formula's `fetch` runs in a fetch phase that stages the patched source
// in a staging directory; the build after it reuses that source as it is.
func TestRunFormulaFetchPhaseStaging(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "prefix")
	_ = os.MkdirAll(filepath.Join(root, "tmp"), 0o755)
	main, sha := tarball(t, root, "staged-1.0", map[string]string{"go.mod": "module x\n"})
	src := `class Staged < Formula
  url "file://` + main + `"
  sha256 "` + sha + `"
  deny_network_access! :build

  def fetch
    (buildpath/"fetched").write Dir.pwd
  end

  def install
    raise "not staged: #{Dir.pwd}" unless File.exist?("fetched") && File.exist?("go.mod")
    (prefix/"from").write File.read("fetched")
  end
end
`
	o := FormulaOptions{Name: "staged", Prefix: prefix, Cellar: filepath.Join(prefix, "Cellar")}
	var out bytes.Buffer
	pol, err := RunFormula([]byte(src), o, localRun(t, root, "policy", "", &out))
	if err != nil || !pol.FetchDefined || pol.Network["build"] || !pol.Network["test"] {
		t.Fatalf("policy = %+v, %v\n%s", pol, err, out.String())
	}
	staging := filepath.Join(root, "staging")
	_ = os.MkdirAll(staging, 0o755)
	run := localRun(t, root, "fetch_phase", "", &out)
	run.Staging = staging
	if _, err := RunFormula([]byte(src), o, run); err != nil {
		t.Fatalf("fetch phase: %v\n%s", err, out.String())
	}
	run.Phase = "install"
	if _, err := RunFormula([]byte(src), o, run); err != nil {
		entries, _ := os.ReadDir(staging)
		t.Fatalf("install: %v\n%s\nstaging: %v", err, out.String(), entries)
	}
	b, _ := os.ReadFile(filepath.Join(prefix, "Cellar", "staged", "1.0", "from"))
	if string(b) != filepath.Join(staging, "staged-1.0") {
		t.Errorf("fetch ran in %q", b)
	}
}
