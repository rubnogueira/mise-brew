package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew benchmark` (dev-cmd/benchmark.rb): hyperfine runs of this brew's
// install and fetch workloads, with HOMEBREW_PHASE_TIMINGS phase totals
// (internal/phase; mise's own work is its "mise" phase).

var benchmarkPhases = []string{"startup", "cli_parse", "command_load", "api_metadata_load", "formula_inflation",
	"dependency_resolution", "download_enqueue", "curl_headers", "curl_body", "checksum", "pour", "link"}

var benchmarkEnv = []string{"HOMEBREW_NO_ANALYTICS=1", "HOMEBREW_NO_AUTO_UPDATE=1", "HOMEBREW_NO_AUTOREMOVE=1",
	"HOMEBREW_NO_ENV_HINTS=1", "HOMEBREW_NO_INSTALLED_DEPENDENTS_CHECK=1", "HOMEBREW_NO_INSTALL_CLEANUP=1"}

type benchScenario struct {
	operation, workload string
	formulae            []string
}

type benchSample struct {
	Iteration       int            `json:"iteration"`
	Operation       string         `json:"operation"`
	Workload        string         `json:"workload"`
	BatchSize       int            `json:"batch_size"`
	WallTimeSeconds float64        `json:"wall_time_seconds"`
	PhaseTotals     map[string]int `json:"phase_totals_microseconds"`
}

// brewBang is benchmark's brew!: system_command! with the benchmark env and
// stderr hidden; it returns stdout.
func brewBang(args ...string) string {
	cmd := exec.Command(brewFile(), args...)
	cmd.Env = append(os.Environ(), benchmarkEnv...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := fmt.Sprintf("Failure while executing; `%s %s` exited with %d.", brewFile(), strings.Join(args, " "), exitCode(err))
		if s := strings.TrimSpace(errb.String()); s != "" {
			msg += " Here's the output:\n" + s
		}
		ui.Odie("%s", msg)
	}
	return out.String()
}

func shellJoin(args []string) string {
	safe := regexp.MustCompile(`^[A-Za-z0-9_\-.,:+/@=%]+$`)
	out := make([]string, len(args))
	for i, a := range args {
		if a == "" {
			out[i] = "''"
		} else if safe.MatchString(a) {
			out[i] = a
		} else {
			out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(out, " ")
}

func cmdBenchmark(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	runs, hasRuns := o.Val("runs")
	if o.Has("exec") && hasRuns {
		ui.Odie("Options --exec and --runs are mutually exclusive.")
	}
	if len(o.Pos) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 formula argument.")
	}
	hyperfine, err := exec.LookPath("hyperfine")
	if err != nil {
		hyperfine = filepath.Join(paths.BrewPrefix(), "bin", "hyperfine")
	}
	if fi, err := os.Stat(hyperfine); err != nil || fi.Mode()&0o111 == 0 {
		ui.Ohai("Installing hyperfine...")
		cmd := exec.Command(brewFile(), "install", "--formula", "hyperfine")
		cmd.Env = append(os.Environ(), benchmarkEnv...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			ui.Odie("Failure while executing; `%s install --formula hyperfine` exited with %d.", brewFile(), exitCode(err))
		}
		if fi, err := os.Stat(hyperfine); err != nil || fi.Mode()&0o111 == 0 {
			ui.Odie("`%s` is missing: try `brew link hyperfine`.", hyperfine)
		}
	}
	if o.Has("exec") {
		ui.Odie("%v", syscall.Exec(hyperfine, append([]string{hyperfine}, o.Pos...), os.Environ()))
	}
	if !hasRuns {
		runs = "3"
	}
	if !regexp.MustCompile(`\A[1-9]\d*\z`).MatchString(runs) {
		ui.Odie("Invalid usage: `--runs` must be a positive integer.")
	}
	n, _ := strconv.Atoi(runs)
	formulae := o.Pos
	install := formulae[0]
	cmd := exec.Command(brewFile(), append([]string{"list", "--versions", "--formula"}, formulae...)...)
	cmd.Env = append(os.Environ(), benchmarkEnv...)
	out, _ := cmd.Output()
	if inst := strings.Fields(strings.TrimSpace(string(out))); len(inst) > 0 {
		var lines []string
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			lines = append(lines, l)
		}
		ui.Odie("Invalid usage: Formulae must be uninstalled: %s", strings.Join(lines, ", "))
	}
	brewBang("install", "--only-dependencies", "--formula", install)

	var scenarios []benchScenario
	for _, w := range []string{"metadata_cold", "archive_cold", "archive_warm", "fully_warm"} {
		scenarios = append(scenarios, benchScenario{"install", w, formulae[:1]})
	}
	for _, w := range []string{"metadata_cold", "archive_cold", "archive_warm"} {
		for _, b := range []int{1, 10, 50, 100} {
			if b <= len(formulae) {
				scenarios = append(scenarios, benchScenario{"fetch", w, formulae[:b]})
			}
		}
	}
	remove := func() { brewBang("uninstall", "--force", "--ignore-dependencies", "--formula", install) }
	commandArgs := func(s benchScenario) []string {
		return append([]string{s.operation, "--formula"}, s.formulae...)
	}
	var samples []benchSample
	tmp, err := os.MkdirTemp("", "brew-benchmark")
	if err != nil {
		ui.Odie("%v", err)
	}
	func() {
		defer os.RemoveAll(tmp)
		defer remove()
		for it := 0; it < n; it++ {
			run := it + 1
			k := it % len(scenarios)
			rotated := append(append([]benchScenario{}, scenarios[k:]...), scenarios[:k]...)
			for _, s := range rotated {
				ui.Ohai("%s %s\nrun %d, %d formulae", strings.ReplaceAll(s.workload, "_", " "), s.operation, run, len(s.formulae))
				// prepare
				if s.workload == "fully_warm" {
					brewBang(commandArgs(s)...)
				} else {
					remove()
					switch s.workload {
					case "metadata_cold":
						brewBang(append([]string{"fetch", "--formula"}, s.formulae...)...)
						_ = os.RemoveAll(paths.ApiDir())
					case "archive_cold":
						for _, f := range strings.Split(strings.TrimSpace(brewBang(append([]string{"--cache", "--formula"}, s.formulae...)...)), "\n") {
							if f != "" {
								_ = os.Remove(f)
							}
						}
					case "archive_warm":
						brewBang(append([]string{"fetch", "--formula"}, s.formulae...)...)
					}
				}
				seq := len(samples) + 1
				hfOut := filepath.Join(tmp, fmt.Sprintf("hyperfine-%d.json", seq))
				phOut := filepath.Join(tmp, fmt.Sprintf("phases-%d.json", seq))
				inner := append(append([]string{"/usr/bin/env"}, benchmarkEnv...), "HOMEBREW_PHASE_TIMINGS="+phOut, brewFile())
				inner = append(inner, commandArgs(s)...)
				hc := exec.Command(hyperfine, "--warmup", "0", "--runs", "1", "--export-json", hfOut,
					"--command-name", fmt.Sprintf("%s:%s:%d", s.operation, s.workload, len(s.formulae)), shellJoin(inner))
				hc.Stdout, hc.Stderr = os.Stdout, os.Stderr
				if err := hc.Run(); err != nil {
					ui.Odie("Failure while executing; `%s` exited with %d.", hyperfine, exitCode(err))
				}
				totals := map[string]int{}
				for _, p := range benchmarkPhases {
					totals[p] = 0
				}
				var ph struct {
					Events []struct {
						Phase    string `json:"phase"`
						Duration int    `json:"duration"`
					} `json:"events"`
				}
				b, _ := os.ReadFile(phOut)
				_ = json.Unmarshal(b, &ph)
				for _, e := range ph.Events {
					totals[e.Phase] += e.Duration
				}
				// hyperfine 1.x exports results[0].mean; 2.x moved it to
				// results[0].summary.time_wall_clock.mean
				var hf struct {
					Results []struct {
						Mean    *float64 `json:"mean"`
						Summary struct {
							Wall struct {
								Mean float64 `json:"mean"`
							} `json:"time_wall_clock"`
						} `json:"summary"`
					} `json:"results"`
				}
				b, _ = os.ReadFile(hfOut)
				_ = json.Unmarshal(b, &hf)
				wall := 0.0
				if len(hf.Results) > 0 {
					wall = hf.Results[0].Summary.Wall.Mean
					if hf.Results[0].Mean != nil {
						wall = *hf.Results[0].Mean
					}
				}
				samples = append(samples, benchSample{run, s.operation, s.workload, len(s.formulae), wall, totals})
			}
		}
	}()

	output, _ := filepath.Abs(filepath.Join("benchmark", "results.json"))
	_ = os.MkdirAll(filepath.Dir(output), 0o755)
	report := om{{"schema_version", 1}, {"generated_at", time.Now().UTC().Format("2006-01-02T15:04:05Z")},
		{"brew_version", homebrewVersion()}, {"runs", n}, {"formulae", formulae}, {"phases", benchmarkPhases},
		{"samples", samples}}
	b, _ := json.MarshalIndent(report, "", "  ")
	if err := os.WriteFile(output, append(b, '\n'), 0o644); err != nil {
		ui.Odie("%v", err)
	}
	ui.Ohai("Benchmark results")
	fmt.Printf("%-10s%-15s%5s%10s  slowest phases\n", "operation", "workload", "batch", "wall")
	type key struct {
		op, w string
		b     int
	}
	var order []key
	groups := map[key][]benchSample{}
	for _, s := range samples {
		k := key{s.Operation, s.Workload, s.BatchSize}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], s)
	}
	for _, k := range order {
		ss := groups[k]
		phases := append([]string{}, benchmarkPhases...)
		for _, s := range ss {
			var extra []string
			for p := range s.PhaseTotals {
				if !contains(phases, p) && !contains(extra, p) {
					extra = append(extra, p)
				}
			}
			sort.Strings(extra)
			phases = append(phases, extra...)
		}
		type pm struct {
			name string
			mean int
		}
		var means []pm
		for _, p := range phases {
			sum := 0
			for _, s := range ss {
				sum += s.PhaseTotals[p]
			}
			if m := sum / len(ss); m != 0 {
				means = append(means, pm{p, m})
			}
		}
		sort.SliceStable(means, func(i, j int) bool { return means[i].mean > means[j].mean })
		if len(means) > 3 {
			means = means[:3]
		}
		var slow []string
		for _, m := range means {
			slow = append(slow, fmt.Sprintf("%s %dms", m.name, m.mean/1000))
		}
		wall := 0.0
		for _, s := range ss {
			wall += s.WallTimeSeconds
		}
		wall /= float64(len(ss))
		fmt.Printf("%-10s%-15s%5d%10s  %s\n", k.op, strings.ReplaceAll(k.w, "_", " "), k.b, fmt.Sprintf("%.3fs", wall), strings.Join(slow, ", "))
	}
	ui.Ohai("Full results written to %s", output)
}
