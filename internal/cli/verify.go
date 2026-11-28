package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew verify` (dev-cmd/verify.rb, attestation.rb): each bottle's build
// provenance checked with `gh attestation verify`, as Homebrew does when it
// hasn't prefetched the attestation bundles.

const (
	coreAttestationRepo     = "Homebrew/homebrew-core"
	backfillAttestationRepo = "trailofbits/homebrew-brew-verify"
)

var backfillCutoff = time.Date(2024, 3, 14, 0, 0, 0, 0, time.UTC)

type attestationError struct{ kind, msg string }

func (e *attestationError) Error() string { return e.msg }

// osArchTags are the bottle tags --os/--arch (or --bottle-tag) ask for,
// best tag first for each combination.
func osArchTags(o Opts) [][]string {
	if t, ok := o.Val("bottle-tag"); ok {
		return [][]string{{t, "all"}}
	}
	osv, _ := o.Val("os")
	arch, _ := o.Val("arch")
	if osv == "" {
		osv = map[bool]string{true: "macos", false: "linux"}[runtime.GOOS == "darwin"]
	}
	if arch == "" {
		arch = map[bool]string{true: "arm64", false: "x86_64"}[runtime.GOARCH == "arm64"]
	}
	oses := []string{osv}
	if osv == "all" {
		oses = []string{"macos", "linux"}
	}
	arches := []string{arch}
	if arch == "all" {
		arches = []string{"arm64", "x86_64"}
	}
	var out [][]string
	for _, os := range oses {
		for _, a := range arches {
			var tags []string
			if os == "linux" {
				tags = []string{a + "_linux"}
			} else {
				major := homebrew.CurrentMacOSMajor()
				if major == 0 || runtime.GOOS != "darwin" {
					major = 27
				}
				for m := major; m >= 10; m-- {
					if n := homebrew.MacosCodename(m); n != "" && (m >= 11 || m == 10) {
						if a == "arm64" {
							tags = append(tags, "arm64_"+n)
						} else {
							tags = append(tags, n)
						}
					}
				}
			}
			out = append(out, append(tags, "all"))
		}
	}
	return out
}

func ghAttestationVerify(file, repo string) ([]map[string]any, error) {
	gh, err := exec.LookPath("gh")
	if err != nil {
		return nil, &attestationError{"gh", "verifying attestations requires the GitHub CLI: brew install gh"}
	}
	token := homebrew.GitHubToken()
	if token == "" {
		return nil, &attestationError{"auth", "missing credentials"}
	}
	cmd := exec.Command(gh, "attestation", "verify", file, "--repo", repo, "--format", "json")
	cmd.Env = append(os.Environ(), "GH_TOKEN="+token, "GH_HOST=github.com")
	cmd.Dir = buildTemp()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		stderr := errb.String()
		code := exitCode(err)
		switch {
		case code == 1 && strings.Contains(stderr, "unknown command"):
			return nil, &attestationError{"incompatible", "gh CLI is incompatible with attestations"}
		case code == 4 || strings.Contains(stderr, "HTTP 401: Bad credentials"):
			return nil, &attestationError{"auth", "invalid credentials"}
		case regexp.MustCompile(`HTTP (?:403|429)\b.*(?:API rate limit exceeded|exceeded a secondary rate limit)`).MatchString(stderr):
			return nil, &attestationError{"ratelimit", "GitHub API rate limit exceeded: " + strings.TrimSpace(stderr)}
		case strings.Contains(stderr, "HTTP 404: Not Found") || regexp.MustCompile(`: no attestations found\r?\n`).MatchString(stderr):
			return nil, &attestationError{"missing", "attestation not found: " + strings.TrimSpace(stderr)}
		}
		return nil, &attestationError{"invalid", "attestation verification failed: " + strings.TrimSpace(stderr)}
	}
	var list []map[string]any
	if err := json.Unmarshal(out.Bytes(), &list); err != nil {
		return nil, &attestationError{"invalid", "attestation verification returned malformed JSON"}
	}
	return list, nil
}

// checkAttestation is Attestation.check_attestation.
func checkAttestation(file, digest, filename, tag, repo, subject string) (map[string]any, error) {
	list, err := ghAttestationVerify(file, repo)
	if err != nil {
		return nil, err
	}
	if subject == "" {
		subject = filename
	}
	allRe := regexp.MustCompile(`\A` + regexp.QuoteMeta(strings.SplitN(filename, ".", 2)[0]) + `\.[^.]+\.bottle(?:\.\d+)?\.tar\.gz\z`)
	for _, a := range list {
		vr, _ := a["verificationResult"].(map[string]any)
		st, _ := vr["statement"].(map[string]any)
		subs, _ := st["subject"].([]any)
		for _, s := range subs {
			c, _ := s.(map[string]any)
			d, _ := c["digest"].(map[string]any)
			if d["sha256"] != digest {
				continue
			}
			name := fmt.Sprint(c["name"])
			if (tag == "all" && repo != backfillAttestationRepo && allRe.MatchString(name)) || name == subject {
				return a, nil
			}
		}
	}
	return nil, &attestationError{"invalid", "no attestation matches subject: " + subject}
}

// checkCoreAttestation is Attestation.check_core_attestation, with its
// backfill fallback and retries.
func checkCoreAttestation(file, digest, filename, tag, url string) (map[string]any, error) {
	for retry := 0; ; retry++ {
		a, err := checkAttestation(file, digest, filename, tag, coreAttestationRepo, "")
		var ae *attestationError
		if errors.As(err, &ae) && ae.kind == "missing" {
			ui.Odebug("falling back on backfilled attestation for %s", filename)
			h := sha256.Sum256([]byte(url))
			a, err = checkAttestation(file, digest, filename, tag, backfillAttestationRepo, hex.EncodeToString(h[:])+"--"+filename)
			if err == nil {
				vr, _ := a["verificationResult"].(map[string]any)
				ts, _ := vr["verifiedTimestamps"].([]any)
				var stamp string
				if len(ts) > 0 {
					if m, ok := ts[0].(map[string]any); ok {
						stamp, _ = m["timestamp"].(string)
					}
				}
				if stamp == "" {
					err = &attestationError{"invalid", "backfill attestation is missing verified timestamp"}
				} else if t, perr := time.Parse(time.RFC3339, stamp); perr == nil && t.After(backfillCutoff) {
					err = &attestationError{"invalid", "backfill attestation post-dates cutoff"}
				}
			}
		}
		if errors.As(err, &ae) && ae.kind == "invalid" && retry < 5 {
			sleep := time.Duration(1)
			for i := 0; i < retry; i++ {
				sleep *= 3
			}
			ui.Opoo("Failed to verify attestation. Retrying in %ds...", int(sleep))
			if os.Getenv("HOMEBREW_TESTS") == "" {
				time.Sleep(sleep * time.Second)
			}
			continue
		}
		return a, err
	}
}

func cmdVerify(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if _, ok := o.Val("bottle-tag"); ok {
		if _, a := o.Val("os"); a {
			ui.Odie("Options --os and --bottle-tag are mutually exclusive.")
		}
		if _, a := o.Val("arch"); a {
			ui.Odie("Options --arch and --bottle-tag are mutually exclusive.")
		}
	}
	if len(o.Pos) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 formula argument.")
	}
	var bucket []*homebrew.Formula
	seen := map[string]bool{}
	add := func(f *homebrew.Formula) {
		if f != nil && !seen[f.Name] {
			seen[f.Name] = true
			bucket = append(bucket, f)
		}
	}
	for _, n := range o.Pos {
		f := resolvePackage(n, o.withFlag("formula", "")).f
		add(f)
		if o.Has("deps") {
			for _, d := range recursiveDeps(f, depFilter{}) {
				add(homebrew.LookupFormula(d))
			}
		}
	}
	var results []any
	failed := false
	for _, f := range bucket {
		for _, tags := range osArchTags(o) {
			tag := ""
			for _, t := range tags {
				if _, ok := f.Bottle.Stable.Files[t]; ok {
					tag = t
					break
				}
			}
			if tag == "" {
				ui.Opoo("Bottle for tag %q is unavailable.", ":"+tags[0])
				continue
			}
			b := f.Bottle.Stable.Files[tag]
			filename, _, _ := bottleFilename(f.Name, f.PkgVersion(), tag, f.Bottle.Stable.Rebuild)
			dst := bottleDownloadPath(f, tag)
			if !fetchOne(b.URL, dst, b.SHA256, true, o.Has("force")) {
				failed = true
				continue
			}
			digest := fileSHA(dst)
			var a map[string]any
			var err error
			if !strings.EqualFold(digest, b.SHA256) {
				err = &attestationError{"invalid", filename + " does not match its formula checksum"}
			} else if f.Tap != "" && f.Tap != "homebrew/core" {
				if homebrew.TapRemote(f.Tap) != "" {
					err = &attestationError{"unsupported", fmt.Sprintf("%s is from %s, which uses a non-default remote and cannot be attested safely.", homebrew.QualifiedFormulaName(f), f.Tap)}
				} else {
					owner, repo := homebrew.TapRepo(f.Tap)
					a, err = checkAttestation(dst, digest, filename, tag, owner+"/"+repo, "")
				}
			} else {
				a, err = checkCoreAttestation(dst, digest, filename, tag, b.URL)
			}
			if err != nil {
				var ae *attestationError
				if errors.As(err, &ae) && (ae.kind == "auth" || ae.kind == "gh" || ae.kind == "incompatible") {
					ui.Odie("%v", err) // GhAuthNeeded, GhAuthInvalid, GhIncompatible aren't rescued
				}
				failed = true
				ui.Onoe("Failed to verify %s with tag %s due to error:\n\n%v", filename, tag, err)
				continue
			}
			if !o.Has("json") {
				ui.Oh1("%s has a valid attestation", filename)
			}
			results = append(results, a)
		}
	}
	if o.Has("json") {
		b, _ := json.Marshal(results)
		fmt.Println(string(b))
	}
	if failed {
		ui.Exit(1)
	}
}
