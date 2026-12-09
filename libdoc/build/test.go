package build

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/doctest/libdoc/core"
	"github.com/xhd2015/doctest/libdoc/leafcache"
	"github.com/xhd2015/doctest/libdoc/progress"
	"github.com/xhd2015/dot-pkgs/go-pkgs/pathfmt"
)

func applyForceAOpts(opts *core.Options) {
	if opts == nil || !opts.ForceWithFlagA {
		return
	}
	if opts.Count == 0 {
		opts.Count = 1
	}
}

func Test(dir string, opts core.Options) error {
	_, err := TestWithStats(dir, opts)
	return err
}

func TestWithStats(dir string, opts core.Options) (stats TestRunStats, err error) {
	applyForceAOpts(&opts)
	// Ensure a GenBatch for emit-set orphan prune and -a wipe-once. Multi-tree
	// callers should pass a shared *GenBatch on Options so prepare unions emit
	// sets; runner always sets one for the CLI invocation.
	if opts.GenBatch == nil {
		opts.GenBatch = core.NewGenBatch()
	}
	w := opts.Stderr
	if w == nil {
		w = os.Stderr
	}

	absRoot, _ := filepath.Abs(dir)
	var phases []PhaseTiming
	track := func(name string, since time.Time) {
		phases = append(phases, PhaseTiming{Name: name, ElapsedNs: time.Since(since).Nanoseconds()})
	}

	// The live progress log opens here, as soon as the run set is known: a suite that
	// fails to generate or build has still started, and a reader must be able to see
	// that rather than an absent file.
	var prog *progress.Writer
	if opts.ProgressEvents != "" {
		pw, err := progress.Open(opts.ProgressEvents)
		if err != nil {
			return TestRunStats{Phases: phases}, err
		}
		prog = pw
		defer prog.Close()
	}
	logStarted := false
	startLog := func(cases int) error {
		if prog == nil || logStarted {
			return nil
		}
		logStarted = true
		return prog.RunStart(absRoot, cases)
	}

	// --- discover ---
	// SelectThenDeep: light scan (labels only) → filter → deep-parse run set.
	// Skipped labeled leaves are not fully parsed (default discovery speed).
	tDiscover := time.Now()
	allCases, err := core.DiscoverTreeCasesLight(dir)
	if err != nil {
		return TestRunStats{Phases: phases}, err
	}
	if opts.SubDir != "" {
		allCases = core.FilterBySubDir(allCases, dir, opts.SubDir)
	}

	var changedInfo core.ChangedRunInfo
	cases := allCases
	if opts.ChangedOnly {
		gitRoot, changedFiles, err := core.ChangedGitFiles(dir)
		if err != nil {
			track("discover", tDiscover)
			return TestRunStats{Phases: phases}, err
		}
		changedInfo = core.ChangedRunInfoForTree(allCases, dir, gitRoot, changedFiles)
		cases = core.FilterByChangedFiles(allCases, dir, gitRoot, changedFiles)
		if core.ShouldAnnounceChangedRun(changedInfo, opts.Verbose) {
			fmt.Fprintln(w, core.FormatDoctestAnnouncement(pathfmt.Short(dir), changedInfo, true, 0))
		}
		if len(cases) == 0 {
			track("discover", tDiscover)
			_ = startLog(0)
			return TestRunStats{NoTestsChanged: true, Phases: phases}, nil
		}
	}

	cases, skipped := core.FilterCasesByLabel(cases, opts)
	for i := range skipped {
		skipped[i].DisplayPath = SkippedDisplayPath(dir, skipped[i].Path)
	}
	if len(cases) > 0 {
		cases, err = core.HydrateTreeCases(dir, cases)
		if err != nil {
			track("discover", tDiscover)
			return TestRunStats{Phases: phases, Skipped: skipped}, err
		}
	}
	// Discovery no longer reads a process-wide capture env; the caller decides.
	// The assembler emits writeCaptureBlock per case from tc.Capture.
	if opts.Capture {
		for i := range cases {
			cases[i].Capture = true
		}
	}
	track("discover", tDiscover)
	if len(cases) == 0 {
		_ = startLog(0)
		if len(skipped) > 0 {
			stats := TestRunStats{Skipped: skipped, Phases: phases, Cases: nil}
			if !opts.SuppressResultSummary {
				sw := opts.Stdout
				if sw == nil {
					sw = os.Stdout
				}
				PrintSkippedSummaryTo(sw, skipped, opts.Verbose)
			}
			return stats, nil
		}
		return TestRunStats{Phases: phases}, fmt.Errorf("%s: no runnable test cases found", dir)
	}

	stats = TestRunStats{Total: len(cases), Skipped: skipped, Cases: cases}
	if err := startLog(len(cases)); err != nil {
		stats.Phases = phases
		return stats, err
	}

	// --- materialize ---
	tMat := time.Now()
	ctx, err := newGenerateContext(dir, opts, w, false, opts.Verbose)
	if err != nil {
		stats.Phases = phases
		return stats, err
	}
	track("materialize", tMat)
	ctx.installInterruptCleanup()
	defer func() {
		err = joinExposeCleanupErr(err, ctx.Close())
	}()

	if opts.Verbose {
		ctx.announceRoots()
		if opts.ChangedOnly {
			fmt.Fprintln(w)
		} else {
			fmt.Fprintf(w, "doctest: %s\n\n", pathfmt.Short(dir))
		}
		// Verbose re-walk is presentation only. Light→filter→Hydrate already
		// selected the run set; do not hard-fail prepare if full rediscover
		// hits intermediate dirs (or other paths) outside that set.
		_, _ = core.DiscoverTreeCasesVerbose(dir, w)
		fmt.Fprintf(w, "─── %d test cases\n\n", len(cases))
	} else if !opts.ChangedOnly {
		fmt.Fprintf(w, "doctest: %s (%d tests)\n", pathfmt.Short(dir), len(cases))
	}

	// --- generate ---
	tGen := time.Now()
	if err := ctx.writeCases(cases, false); err != nil {
		track("generate", tGen)
		stats.Phases = phases
		// Gen root is set so GenerateOnly callers (PrepareTree) can strip expose
		// after all trees finish. Close does not wipe the shared list on error.
		stats.GenRoot = ctx.genRoot
		stats.AbsRoot = absRoot
		stats.TreeRel = ctx.treeRel()
		stats.SuiteRel = ctx.suiteRel()
		stats.PathScoped = ctx.isPathScoped()
		stats.Unified = true
		return stats, err
	}
	track("generate", tGen)

	// Multi-root workspace prep: generate only; caller runs suite/workspace.
	// Always unified suite gen (layout A).
	if opts.GenerateOnly {
		stats.Phases = phases
		stats.GenRoot = ctx.genRoot
		stats.TreeRel = ctx.treeRel()
		stats.SuiteRel = ctx.suiteRel()
		stats.PathScoped = ctx.isPathScoped()
		stats.Unified = true
		stats.AbsRoot = absRoot
		stats.VendorBridges = append([]core.VendorBridgeMapping(nil), ctx.vendorBridges...)
		return stats, nil
	}

	// DOCTEST_DEBUG bypass-go-test: stop after generate (single-tree path).
	if opts.BypassGoTest {
		stats.Phases = phases
		stats.GenRoot = ctx.genRoot
		stats.TreeRel = ctx.treeRel()
		stats.SuiteRel = ctx.suiteRel()
		stats.PathScoped = ctx.isPathScoped()
		stats.Unified = true
		stats.AbsRoot = absRoot
		stats.GoTestBypassed = true
		// Planned leaves stay in Total; do not claim pass.
		stats.Passed = 0
		return stats, nil
	}

	var runDir string
	var packageArgs []string
	if ctx.isPathScoped() {
		// Path scope: cd gen && go test ./tree/mid/... (multi-package under prefix).
		// Nested go.mod under the prefix is handled by separate preps/cmds.
		runDir = ctx.genRoot
		packageArgs = []string{pathScopedGoTestPattern(ctx.suiteRel())}
	} else {
		// Full tree: one suite package under the tree.
		runDir = ctx.scopedMultiRunDir(absRoot)
		var pkgErr error
		packageArgs, pkgErr = ctx.packageArgsForCases(runDir, absRoot, cases)
		if pkgErr != nil {
			stats.Phases = phases
			return stats, pkgErr
		}
	}

	// Flags only — packages are appended per go-test invocation (and per shard).
	// Per-case logs need one leaf running at a time: go test -json attributes an
	// output line to the test that was writing when the line arrived, so concurrent
	// leaves land in each other's case. Ask for -parallel=1 only when the caller did
	// not choose a value — an explicit N > 1 is left exactly as given, and
	// emitLeafOutput stays off so no misattributed line is ever published. The flag
	// is set on the copy here rather than appended later, so a caller's own
	// -parallel can never end up as a second, shadowing flag.
	emitLeafOutput := prog != nil && (opts.Parallel == nil || *opts.Parallel == 1)
	if prog != nil && opts.Parallel == nil {
		one := 1
		opts.Parallel = &one
	}
	flagArgs := []string{"test", "-mod=mod"}
	flagArgs = appendOptsGoTestFlags(flagArgs, opts)

	if err := checkCoverProfilePackages(opts, packageArgs); err != nil {
		stats.Phases = phases
		return stats, err
	}

	// Resolve go vs xgo for this suite (--go-cmd=auto|xgo|go).
	goTestBin, err := resolveGoTestBinary(ctx.modRoot, cases, opts)
	if err != nil {
		stats.Phases = phases
		return stats, err
	}

	// When using xgo, apply project test.config.json (abs path under modRoot):
	// mock_rules → --mock-rule, flags/env, and include-as-main when suite ≠ project
	// (mapping-gen module is typically "testcase"). pre_test hooks share the same
	// single config load. User -overlay seeds the driver file before hooks.
	suiteModPath := suiteModulePath(runDir)
	xgoApply, preTestApply, err := applyProjectTestConfig(goTestBin, ctx.modRoot, ctx.modPath, suiteModPath, ctx.vendorBridges, opts.Overlay, captureGoToolchain(opts))
	if err != nil {
		stats.Phases = phases
		return stats, err
	}
	if len(xgoApply.Flags) > 0 {
		flagArgs = append(flagArgs, xgoApply.Flags...)
	}
	if len(preTestApply.GoFlags) > 0 {
		flagArgs = append(flagArgs, preTestApply.GoFlags...)
	} else {
		// No pre_test overlay flag: materialize user seed ∪ vendor-gomod into one
		// -overlay= (user-only, vendor-only, or both). Empty both → no flag.
		vendorPath := core.VendorGomodOverlayPath(ctx.genRoot)
		mat, merr := core.MaterializeUserVendorOverlay(opts.Overlay, vendorPath, ctx.genRoot)
		if merr != nil {
			stats.Phases = phases
			return stats, merr
		}
		if len(mat.GoFlags) > 0 {
			flagArgs = append(flagArgs, mat.GoFlags...)
			preTestApply = mat
		}
	}
	// product expose packages are overlay-only; default vet chdir fails.
	if core.NeedVetOff(ctx.genRoot) {
		flagArgs = append(flagArgs, "-vet=off")
	}
	if opts.Verbose && xgoApply.ConfigPath != "" {
		fmt.Fprintf(w, "doctest: xgo config %s\n", pathfmt.Short(xgoApply.ConfigPath))
		if xgoApply.IncludeAsMainModule != "" {
			fmt.Fprintf(w, "doctest: mock-rule-include-as-main-module=%s\n", xgoApply.IncludeAsMainModule)
		}
	}
	// Always-on (even non-verbose) when pre_test hooks and/or -overlay= active.
	printPreTestHookStatus(w, preTestApply)

	displayArgs := displayGoArgs(append(append([]string(nil), flagArgs...), packageArgs...))
	if len(xgoApply.ProgArgs) > 0 {
		displayArgs = append(displayArgs, "-args")
		displayArgs = append(displayArgs, xgoApply.ProgArgs...)
	}
	if opts.Verbose {
		fmt.Fprintf(w, "cd %s && %s %s\n\n", pathfmt.Short(runDir), goTestBin, strings.Join(displayArgs, " "))
	} else {
		fmt.Fprintf(w, "cd %s && %s %s\n", pathfmt.Short(runDir), goTestBin, strings.Join(displayArgs, " "))
	}

	sessionID := core.SessionIDFromOpts(opts)
	goCache := opts.GoCache
	// Prefer explicit nest sink on opts; else inherit process (suite child).
	if opts.MetricsNestSink == "" {
		if v := os.Getenv(envMetricsNestSink); v != "" {
			opts.MetricsNestSink = v
		}
	}

	// Programmatic leaf-cache: warm GetPass hits skip leaf bodies via suite env.
	// leafKeys + skipPaths also feed the JSON consumer for stream PutPass and
	// grey warm-skip progress dots (quiet + color).
	leafKeys, skipPaths := prepareLeafCache(absRoot, cases, opts)
	leafSkipEnv := leafcache.FormatSkipPaths(skipPaths)

	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}

	// go test rejects most profile/coverprofile/trace flags when multiple packages
	// are listed on one invocation. Run packages one-at-a-time when those flags are set.
	singlePkgInvocations := profileFlagsNeedSinglePackage(opts) && len(packageArgs) > 1

	// --- go_test ---
	// Always use go test -json for Pass/Fail/Run suite accounting. Verbose is
	// presentation only (stream more Output events); same counts as quiet.
	tGo := time.Now()
	style := newColorStyle(opts.Color, stdout)

	// A leaf the warm cache skipped emits its leaf_end up front, so a reader never
	// waits on a case that will not run in this invocation.
	if prog != nil {
		for _, token := range skipPaths {
			rel := token
			if i := strings.LastIndex(token, "\t"); i >= 0 {
				rel = token[i+1:]
			}
			if rel != "" {
				_ = prog.LeafEnd(absRoot, rel, "skip", 0, true, "")
			}
		}
	}
	var result goTestJSONResult
	var goTestErr error
	// Capture adds its own child env (snapshot output dir, toolchain override)
	// to the same list the project config produced. Both are cmd.Env
	// key-replace only: an in-process capture must not mutate the host env.
	if opts.Capture {
		captureEnv := make([]string, 0, len(opts.CaptureEnv)+1)
		if opts.CaptureOut != "" {
			captureEnv = append(captureEnv, "DOCTEST_CAPTURE_OUT="+opts.CaptureOut)
		}
		captureEnv = append(captureEnv, opts.CaptureEnv...)
		if len(captureEnv) > 0 {
			xgoApply.Env = append(append([]string(nil), xgoApply.Env...), captureEnv...)
		}
	}
	if singlePkgInvocations {
		result, goTestErr = runGoTestJSONPerPackage(goTestBin, runDir, flagArgs, packageArgs, sessionID, goCache, opts.MetricsNestSink, leafSkipEnv, xgoApply.Env, xgoApply.ProgArgs, leafKeys, stdout, style, opts.Verbose, emitLeafOutput, prog, absRoot, nil)
	} else {
		result, goTestErr = runGoTestJSONShards(goTestBin, runDir, flagArgs, packageArgs, sessionID, goCache, opts.MetricsNestSink, leafSkipEnv, xgoApply.Env, xgoApply.ProgArgs, leafKeys, stdout, style, opts.Verbose, emitLeafOutput, prog, absRoot, nil)
	}
	goTestElapsed := time.Since(tGo)
	track("go_test", tGo)
	// Drop session-generated expose facades from -coverprofile before Close
	// strips product expose files (downstream go tool cover / CI merge).
	stripExposeFromCoverProfileSoft(opts, []string{ctx.genRoot}, w)
	// Discovery planned count before Total is rewritten to actual_run.
	if stats.Planned == 0 {
		stats.Planned = stats.Total
	}
	if result.timeoutError != "" {
		stats.TimedOut = true
	}
	// Prefer JSON suite-leaf accounting when available. actual_run = pass+fail
	// (exclude runtime t.Skip from denominator). SkipCount is separate.
	// On timeout: never invent phantom passes from planned − failCount.
	// On build failed with no leaf events: do not treat package fail as 1 Run
	// or pre-planned leaf-cache skips as Cached.
	applyGoTestLeafStats(&stats, &result, len(cases), skipPaths, opts)
	if prog != nil {
		total := len(cases)
		if total == 0 {
			total = result.passCount + result.failCount + result.skipCount
		}
		exitOK := goTestErr == nil && result.failCount == 0 && !result.buildFailed
		_ = prog.RunEnd(absRoot, result.passCount, result.failCount, result.skipCount, total, exitOK, time.Since(tGo).Nanoseconds())
	}
	stats.LeafTimings = leafTimingsFromSubtests(cases, result, goTestElapsed)
	recordLeafCachePasses(leafKeys, result.suiteLeafFailed, goTestErr == nil && result.failCount == 0 && !result.buildFailed)

	// Quiet path: compact progress summary. Verbose already streamed Output events.
	// Progress stays finished-only (no Cancelled segment).
	if !opts.Verbose {
		fmt.Fprintln(stdout, formatSummary(style, result.passCount+result.failCount, result.passCount, result.failCount, result.cachedCount, goTestElapsed))
	}

	// Print order: progress → build diagnostics → package FAIL lines → fail
	// dumps → Error/hint → PASS/FAIL. Quiet buffers for post-run; verbose streams live.
	// build-output (compiler lines) before failLines matches plain go test order.
	if !opts.Verbose {
		for _, line := range result.buildOutputLines {
			fmt.Fprintln(stdout, line)
		}
		for _, line := range result.failLines {
			fmt.Fprintln(stdout, line)
		}
		for _, line := range result.detailLines {
			fmt.Fprintln(stdout, line)
		}
	} else if len(result.buildOutputLines) > 0 {
		// Verbose streams build-output live; residual buffer only in edge paths.
		for _, line := range result.buildOutputLines {
			fmt.Fprintln(stdout, line)
		}
	}
	if len(result.stderrData) > 0 {
		stdout.Write(result.stderrData)
	}
	// Timeout / VCS Error+hint on stdout (before FAIL) so user-facing order is correct.
	printGoTestTimeoutError(stdout, result, style)
	captureVCSStatusFromBuffers(&result)
	printGoTestVCSStatusError(stdout, result, style)

	if !opts.SuppressResultSummary {
		stats.Elapsed = goTestElapsed
		PrintSkippedSummaryTo(stdout, stats.Skipped, opts.Verbose)
		PrintResultSummary(opts, stats)
	}

	if goTestErr != nil {
		stats.Phases = phases
		return stats, fmt.Errorf("go test: %w", goTestErr)
	}

	if !opts.Verbose {
		fmt.Fprintln(w)
	}
	stats.Phases = phases
	return stats, nil
}

// applyProjectTestConfig loads test.config.json once per project root and
// applies both xgo config (when goTestBin is xgo) and generic pre_test hooks.
// Hook artifacts belong to the source project's durable mapping-gen root, not
// the generated suite directory that happens to invoke the hook.
// userOverlay is the optional abs path from doctest test -overlay/--overlay.
func applyProjectTestConfig(goTestBin, projectRoot, projectModPath, suiteModPath string, bridges []core.VendorBridgeMapping, userOverlay, goToolchain string) (core.XgoTestConfigApply, core.PreTestHookApply, error) {
	cfgPath := core.FindXgoTestConfigPath(projectRoot)
	var cfg *core.XgoTestConfig
	if cfgPath != "" {
		var err error
		cfg, err = core.LoadXgoTestConfig(cfgPath)
		if err != nil {
			return core.XgoTestConfigApply{}, core.PreTestHookApply{}, err
		}
	}
	// Enforce go.min/go.max before xgo flags and pre_test (xgo explorer parity).
	// Applies for both go and xgo drivers when the project declares constraints.
	// A capture may have already chosen the toolchain the child will use; the
	// check must judge that version, not the host's.
	if err := core.ValidateXgoTestConfigGoToolchain(cfg, "go", goToolchain); err != nil {
		return core.XgoTestConfigApply{}, core.PreTestHookApply{}, err
	}
	xgoApply, err := core.ApplyLoadedXgoTestConfig(goTestBin, cfgPath, cfg, projectRoot, projectModPath, suiteModPath)
	if err != nil {
		return core.XgoTestConfigApply{}, core.PreTestHookApply{}, err
	}
	preTestApply, err := applyLoadedPreTestHooks(projectRoot, cfg, bridges, userOverlay)
	if err != nil {
		return core.XgoTestConfigApply{}, core.PreTestHookApply{}, err
	}
	return xgoApply, preTestApply, nil
}

// applyProjectPreTestHooks loads the generic pre_test section independently of
// xgo-specific config application, so the same hooks work with go test and
// xgo test. Prefer applyProjectTestConfig when both are needed.
func applyProjectPreTestHooks(projectRoot string, bridges ...[]core.VendorBridgeMapping) (core.PreTestHookApply, error) {
	configPath := core.FindXgoTestConfigPath(projectRoot)
	if configPath == "" {
		return core.PreTestHookApply{}, nil
	}
	config, err := core.LoadXgoTestConfig(configPath)
	if err != nil {
		return core.PreTestHookApply{}, err
	}
	var active []core.VendorBridgeMapping
	if len(bridges) > 0 {
		active = bridges[0]
	}
	return applyLoadedPreTestHooks(projectRoot, config, active, "")
}

func applyLoadedPreTestHooks(projectRoot string, config *core.XgoTestConfig, bridges []core.VendorBridgeMapping, userOverlay string) (core.PreTestHookApply, error) {
	if config == nil || len(config.PreTest) == 0 {
		return core.PreTestHookApply{}, nil
	}
	mappingGenRoot, _, err := core.CacheMappingGenRoot(projectRoot)
	if err != nil {
		return core.PreTestHookApply{}, err
	}
	return core.ApplyPreTestHooksWithUserOverlay(config, projectRoot, mappingGenRoot, userOverlay, bridges, runPreTestHook)
}

// printPreTestHookStatus emits always-on one-line status when pre_test hooks
// ran and/or a -overlay= Go flag was contributed. Quiet when neither applies.
func printPreTestHookStatus(w io.Writer, apply core.PreTestHookApply) {
	if w == nil {
		return
	}
	if apply.HookCount > 0 {
		fmt.Fprintf(w, "doctest: pre_test %d hook(s)\n", apply.HookCount)
	}
	for _, f := range apply.GoFlags {
		if strings.HasPrefix(f, "-overlay=") {
			fmt.Fprintf(w, "doctest: %s\n", f)
		}
	}
}

func runPreTestHook(workDir string, command []string) error {
	if len(command) == 0 || strings.TrimSpace(command[0]) == "" {
		return fmt.Errorf("empty command")
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = workDir
	output, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if len(output) == 0 {
		return err
	}
	return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
}

// UnifiedSuiteTestName is the go test function that iterates registered leaves.
const UnifiedSuiteTestName = "TestDoctestSuite"

// leafTimingsFromSubtests attributes go test -json subtest Elapsed under the
// unified suite (t.Run(encodedPath, …) → TestDoctestSuite/<path with / → __>).
// Workspace nested names are TestDoctestSuite/<tree>/<leaf>; the leaf segment
// (after the last "/") is used to match tree-relative case paths.
// When unmappable, elapsed stays 0 (do not clone suite wall onto every leaf).
func leafTimingsFromSubtests(cases []core.TreeCase, result goTestJSONResult, goTestWall time.Duration) []LeafTiming {
	out := make([]LeafTiming, 0, len(cases))
	byRel := map[string]int64{}
	prefix := UnifiedSuiteTestName + "/"
	for test, ns := range result.testElapsedNs {
		if !strings.HasPrefix(test, prefix) {
			continue
		}
		rel := test[len(prefix):]
		if rel == "" {
			continue
		}
		// Workspace: tree/leaf → keep leaf segment for case.Path match.
		if i := strings.LastIndex(rel, "/"); i >= 0 {
			rel = rel[i+1:]
		}
		// Decode suite subtest encoding: "/" was replaced with "__".
		rel = strings.ReplaceAll(rel, "__", "/")
		// Prefer the deepest subtest elapsed (leaf path); keep max if duplicates.
		if ns > byRel[rel] {
			byRel[rel] = ns
		}
	}
	// Single-leaf unified: if only package elapsed exists, fall back once.
	if len(cases) == 1 && len(byRel) == 0 {
		var ns int64
		for _, e := range result.pkgElapsedNs {
			if e > ns {
				ns = e
			}
		}
		if ns == 0 {
			ns = goTestWall.Nanoseconds()
		}
		return []LeafTiming{{Path: cases[0].Path, ElapsedNs: ns}}
	}
	for _, tc := range cases {
		lt := LeafTiming{Path: tc.Path}
		slash := filepath.ToSlash(tc.Path)
		if ns, ok := byRel[slash]; ok {
			lt.ElapsedNs = ns
		} else if ns, ok := byRel[tc.Path]; ok {
			lt.ElapsedNs = ns
		} else {
			// Match by suffix (absolute vs relative discovery paths).
			for rel, ns := range byRel {
				if slash == rel || strings.HasSuffix(slash, "/"+rel) || strings.HasSuffix(rel, "/"+slash) {
					lt.ElapsedNs = ns
					break
				}
			}
		}
		out = append(out, lt)
	}
	return out
}

type goTestJSONResult struct {
	passCount   int
	failCount   int
	skipCount   int // suite-leaf Action "skip" (t.Skip); not package-level
	cachedCount int
	failLines   []string
	detailLines []string
	// buildOutputLines holds compiler/link diagnostics from go test -json
	// Action "build-output" (Go 1.24+). These are not Action "output" and
	// usually do not appear on the child stderr pipe — quiet mode must dump
	// them after the progress line or users only see "[build failed]".
	buildOutputLines []string
	stderrData       []byte
	// timeoutError is a clear user-facing line when go test panics with
	// "test timed out after <d>" (JSON Output events are otherwise buffered
	// under the test name and dropped because timeout emits no per-test fail).
	timeoutError string
	// vcsStatusError is Error + hint lines when go reports
	// "error obtaining VCS status" (e.g. dubious ownership). Doctest does not
	// inject -buildvcs=false; this surfaces GOFLAGS guidance instead.
	vcsStatusError string
	// buildFailed is true when go test reported [build failed] and no suite
	// leaf subtests were observed (package never linked/ran leaves).
	buildFailed bool
	// suiteLeafEvents is pass+fail+skip countable suite leaves (for late
	// build-failed collapse; distinct from suiteLeafFailed which is fails only).
	suiteLeafEvents int
	pkgElapsedNs    map[string]int64 // import path -> package-level Elapsed from -json
	pkgCached       map[string]bool
	testElapsedNs   map[string]int64 // full test name (incl. subtests) -> Elapsed
	// suiteLeafFailed maps tree-relative leaf paths (slash form) that failed.
	suiteLeafFailed map[string]bool
}

func (r goTestJSONResult) anyPackageCached() bool {
	for _, c := range r.pkgCached {
		if c {
			return true
		}
	}
	return false
}

func mergeGoTestJSONResult(dst *goTestJSONResult, src goTestJSONResult) {
	dst.passCount += src.passCount
	dst.failCount += src.failCount
	dst.skipCount += src.skipCount
	dst.cachedCount += src.cachedCount
	dst.suiteLeafEvents += src.suiteLeafEvents
	if src.buildFailed {
		dst.buildFailed = true
	}
	// Any suite leaves in the merge ⇒ not a pure build-failed summary.
	if dst.suiteLeafEvents > 0 {
		dst.buildFailed = false
	}
	dst.failLines = append(dst.failLines, src.failLines...)
	dst.detailLines = append(dst.detailLines, src.detailLines...)
	dst.buildOutputLines = append(dst.buildOutputLines, src.buildOutputLines...)
	dst.stderrData = append(dst.stderrData, src.stderrData...)
	if dst.timeoutError == "" && src.timeoutError != "" {
		dst.timeoutError = src.timeoutError
	}
	if dst.vcsStatusError == "" && src.vcsStatusError != "" {
		dst.vcsStatusError = src.vcsStatusError
	}
	if src.pkgElapsedNs != nil {
		if dst.pkgElapsedNs == nil {
			dst.pkgElapsedNs = make(map[string]int64)
		}
		for k, v := range src.pkgElapsedNs {
			dst.pkgElapsedNs[k] = v
		}
	}
	if src.pkgCached != nil {
		if dst.pkgCached == nil {
			dst.pkgCached = make(map[string]bool)
		}
		for k, v := range src.pkgCached {
			dst.pkgCached[k] = v
		}
	}
	if src.suiteLeafFailed != nil {
		if dst.suiteLeafFailed == nil {
			dst.suiteLeafFailed = make(map[string]bool)
		}
		for k, v := range src.suiteLeafFailed {
			if v {
				dst.suiteLeafFailed[k] = true
			}
		}
	}
	if src.testElapsedNs != nil {
		if dst.testElapsedNs == nil {
			dst.testElapsedNs = make(map[string]int64)
		}
		for k, v := range src.testElapsedNs {
			dst.testElapsedNs[k] = v
		}
	}
}

// packageTestShards splits package paths across workers for concurrent go test
// processes (go test itself runs listed packages serially).
func packageTestShards(pkgs []string, workers int) [][]string {
	if len(pkgs) == 0 {
		return nil
	}
	if workers <= 1 || len(pkgs) == 1 {
		return [][]string{pkgs}
	}
	if workers > len(pkgs) {
		workers = len(pkgs)
	}
	shards := make([][]string, workers)
	for i, p := range pkgs {
		shards[i%workers] = append(shards[i%workers], p)
	}
	out := shards[:0]
	for _, s := range shards {
		if len(s) > 0 {
			out = append(out, s)
		}
	}
	return out
}

// profileFlagsNeedSinglePackage reports whether go test would reject the
// configured profile/cover/trace flags when multiple packages are listed.
func profileFlagsNeedSinglePackage(opts core.Options) bool {
	return opts.CPUProfile != "" ||
		opts.MemProfile != "" ||
		opts.BlockProfile != "" ||
		opts.MutexProfile != "" ||
		opts.Trace != "" ||
		opts.CoverProfile != "" ||
		opts.OutputDir != ""
}

// envMetricsNestSink matches metrics.EnvMetricsNestSink (avoid build→metrics import).
const envMetricsNestSink = "DOCTEST_METRICS_NEST_SINK"

// goTestEnv builds the environment for a child `go test` process, including
// DOCTEST_SESSION_ID, optional isolated GOCACHE, and nest sink when present.
// Nest sink is process-lifetime for the suite binary (leaves copy into
// d.Metrics.NestSink via read-only getenv); prefer opts.MetricsNestSink +
// goTestEnvFromOpts over mid-suite process env mutation.
func goTestEnv(sessionID, goCache string) []string {
	return goTestEnvFull(sessionID, goCache, "", "", "", nil)
}

// goTestEnvFull builds child env with key-replace (core.ChildEnv) so SESSION_ID,
// GOCACHE, nest sink, GOWORK, and leaf-skip paths override process values
// without blind append duplicates. extraEnv is KEY=value pairs (e.g. from
// project test.config.json) applied after built-in overrides.
func goTestEnvFull(sessionID, goCache, nestSink, goWork, leafSkipPaths string, extraEnv []string) []string {
	overrides := []string{core.DoctestSessionIDEnv + "=" + sessionID}
	if goCache != "" {
		overrides = append(overrides, "GOCACHE="+goCache)
	}
	if nestSink != "" {
		overrides = append(overrides, envMetricsNestSink+"="+nestSink)
	} else if v := os.Getenv(envMetricsNestSink); v != "" {
		// Inherit outer nest sink for nested go test (read-only).
		overrides = append(overrides, envMetricsNestSink+"="+v)
	}
	if goWork != "" {
		// Multi-module workspace hub (go.work). Empty means use process default / off.
		overrides = append(overrides, "GOWORK="+goWork)
	}
	if leafSkipPaths != "" {
		overrides = append(overrides, leafcache.EnvSkipPaths+"="+leafSkipPaths)
	}
	if len(extraEnv) > 0 {
		overrides = append(overrides, extraEnv...)
	}
	return core.ChildEnv(nil, overrides...)
}

func goTestEnvFromOpts(sessionID string, opts core.Options) []string {
	if sessionID == "" {
		sessionID = core.SessionIDFromOpts(opts)
	}
	return goTestEnvFull(sessionID, opts.GoCache, opts.MetricsNestSink, "", "", nil)
}

// runGoTestJSONPerPackage runs one go/xgo test process per package (serial) so
// profile flags that go rejects with multi-package lists still work.
func runGoTestJSONPerPackage(goTestBin, runDir string, flagArgs, packageArgs []string, sessionID, goCache, nestSink, leafSkipPaths string, extraEnv, progArgs []string, leafKeys map[string]string, stdout io.Writer, style colorStyle, verbose, emitLeafOutput bool, prog *progress.Writer, absRoot string, treeRoots map[string]string) (goTestJSONResult, error) {
	var merged goTestJSONResult
	var firstErr error
	for _, pkg := range packageArgs {
		res, err := runGoTestJSONOnce(goTestBin, runDir, flagArgs, []string{pkg}, sessionID, goCache, nestSink, "", leafSkipPaths, extraEnv, progArgs, leafKeys, stdout, style, verbose, emitLeafOutput, prog, absRoot, treeRoots)
		mergeGoTestJSONResult(&merged, res)
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return merged, firstErr
}

// goTestSlots bounds concurrent `go test` processes in this doctest process.
// Nested self-test subprocesses have their own pool (separate process).
var goTestSlots = make(chan struct{}, 4)

// goTestModRootMu serializes go test under the same module root so parallel
// ./... trees sharing one gen root (e.g. cold mapping-gen-cold) do not race.
var goTestModRootMu sync.Map // absModDir -> *sync.Mutex

func lockGoTestModule(runDir string) func() {
	modDir := runDir
	for {
		if _, err := os.Stat(filepath.Join(modDir, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(modDir)
		if parent == modDir {
			modDir = runDir
			break
		}
		modDir = parent
	}
	abs, err := filepath.Abs(modDir)
	if err != nil {
		abs = modDir
	}
	v, _ := goTestModRootMu.LoadOrStore(abs, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func runGoTestJSONShards(goTestBin, runDir string, flagArgs, packageArgs []string, sessionID, goCache, nestSink, leafSkipPaths string, extraEnv, progArgs []string, leafKeys map[string]string, stdout io.Writer, style colorStyle, verbose, emitLeafOutput bool, prog *progress.Writer, absRoot string, treeRoots map[string]string) (goTestJSONResult, error) {
	// Single go/xgo test process per tree. Package sharding multiplies nested
	// self-test fan-out and has raced go.mod; wall cut is tree concurrency +
	// suite-level t.Parallel.
	workers := 1
	shards := packageTestShards(packageArgs, workers)
	if len(shards) <= 1 {
		return runGoTestJSONOnce(goTestBin, runDir, flagArgs, packageArgs, sessionID, goCache, nestSink, "", leafSkipPaths, extraEnv, progArgs, leafKeys, stdout, style, verbose, emitLeafOutput, prog, absRoot, treeRoots)
	}

	// Multi-shard: readonly module mode so concurrent go tests share genDir safely.
	shardFlags := make([]string, 0, len(flagArgs))
	for _, a := range flagArgs {
		if a == "-mod=mod" {
			shardFlags = append(shardFlags, "-mod=readonly")
			continue
		}
		shardFlags = append(shardFlags, a)
	}

	var (
		mu       sync.Mutex
		merged   goTestJSONResult
		firstErr error
		wg       sync.WaitGroup
	)
	wg.Add(len(shards))
	for _, shard := range shards {
		shard := shard
		go func() {
			defer wg.Done()
			// Locked stdout keeps progress dots incremental and non-interleaved by byte.
			res, err := runGoTestJSONOnce(goTestBin, runDir, shardFlags, shard, sessionID, goCache, nestSink, "", leafSkipPaths, extraEnv, progArgs, leafKeys, &lockedWriter{w: stdout, mu: &mu}, style, verbose, emitLeafOutput, prog, absRoot, treeRoots)
			mu.Lock()
			defer mu.Unlock()
			mergeGoTestJSONResult(&merged, res)
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}()
	}
	wg.Wait()
	return merged, firstErr
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func runGoTestJSONOnce(goTestBin, runDir string, flagArgs, packageArgs []string, sessionID, goCache, nestSink, goWork, leafSkipPaths string, extraEnv, progArgs []string, leafKeys map[string]string, stdout io.Writer, style colorStyle, verbose, emitLeafOutput bool, prog *progress.Writer, absRoot string, treeRoots map[string]string) (goTestJSONResult, error) {
	goTestSlots <- struct{}{}
	defer func() { <-goTestSlots }()

	unlockMod := lockGoTestModule(runDir)
	defer unlockMod()

	if goTestBin == "" {
		goTestBin = "go"
	}

	// Always -json for suite accounting. Drop -v from the real invocation:
	// go test -json already emits Output for fmt.Print/t.Logf; combining -v
	// makes test2json re-parse framing lines and invent phantom fail events
	// when nested suites print "--- FAIL:" / "=== RUN" into a passing leaf.
	// Display still shows -v (flagArgs) so verbose-go-flag / user-facing cd
	// lines keep advertising presentation mode.
	// -json must stay before -args so it is not forwarded to the test binary.
	execArgs := goTestJSONArgs(flagArgs, packageArgs, progArgs)
	goTestCmd := exec.Command(goTestBin, execArgs...)
	goTestCmd.Dir = runDir
	goTestCmd.Env = goTestEnvFull(sessionID, goCache, nestSink, goWork, leafSkipPaths, extraEnv)

	stdoutPipe, err := goTestCmd.StdoutPipe()
	if err != nil {
		return goTestJSONResult{}, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrPipe, err := goTestCmd.StderrPipe()
	if err != nil {
		return goTestJSONResult{}, fmt.Errorf("stderr pipe: %w", err)
	}
	if err := goTestCmd.Start(); err != nil {
		return goTestJSONResult{}, fmt.Errorf("go test start: %w", err)
	}

	// Stream PutPass: open store once for this consumer so mid-run Ctrl-C still
	// leaves already-passed leaves durable. Fail never PutPass (only pass path).
	var streamStore *leafcache.Store
	if len(leafKeys) > 0 {
		if root, err := leafcache.ResolveStoreRoot(); err == nil {
			streamStore, _ = leafcache.NewStore(root)
		}
	}
	// This-run warm skip set (bare paths and/or FormatLeafIdentityEnv tokens).
	warmSkip := leafcache.ParseSkipPaths(leafSkipPaths)

	var res goTestJSONResult
	res.pkgElapsedNs = make(map[string]int64)
	res.pkgCached = make(map[string]bool)
	res.testElapsedNs = make(map[string]int64)
	res.suiteLeafFailed = make(map[string]bool)
	var stdoutWg sync.WaitGroup
	stdoutWg.Add(1)
	go func() {
		defer stdoutWg.Done()
		type goTestEvent struct {
			Action  string `json:"Action"`
			Package string `json:"Package"`
			// ImportPath is set on build-output / build-fail events (Go 1.24+);
			// Package is empty for those.
			ImportPath string  `json:"ImportPath"`
			Test       string  `json:"Test"`
			Output     string  `json:"Output"`
			Elapsed    float64 `json:"Elapsed"`
		}
		packageCached := make(map[string]bool)
		failedTests := make(map[string]bool)
		testOutputs := make(map[string][]string)
		// suiteLeaf* count progress + summary from unified suite subtests
		// (TestDoctestSuite/<leafPath>). When any leaf subtest is seen, skip
		// package-level dots and use leaf pass/fail/skip/cached for the summary
		// so one suite binary still reports one result per leaf (not 1 package).
		suiteLeafPass := 0
		suiteLeafFail := 0
		suiteLeafSkip := 0
		// Dedup suite leaves by package+name: multi-module go.work runs multiple
		// suite packages that often share leaf subtest names (e.g. "simple").
		// Keying only on test name collapsed those to one count.
		suiteLeafSeen := make(map[string]bool)
		testKey := func(pkg, test string) string { return pkg + "\x00" + test }
		// Suite leaf progress: per-tree suite uses flat TestDoctestSuite/<leaf>;
		// a workspace suite nests TestDoctestSuite/<tree>/<leaf>. Only the leaf
		// node itself counts — neither the tree parent nor a t.Run the leaf made.
		isCountableSuiteLeaf := func(pkg, test string) bool {
			return isSuiteLeafTest(pkg, test)
		}
		// outcome: "pass", "fail", or "skip"
		// Keyed by leaf identity, not by the raw go test name: a nested t.Run can
		// never key its own slot next to the leaf it belongs to. The identity keeps
		// the workspace tree segment, so same-named leaves in different trees stay
		// separate cases.
		countSuiteLeaf := func(pkg, test string, outcome string) {
			key := testKey(pkg, suiteLeafIdentity(pkg, test))
			if suiteLeafSeen[key] {
				return
			}
			suiteLeafSeen[key] = true
			switch outcome {
			case "fail":
				suiteLeafFail++
				if rel := suiteLeafPath(pkg, test); rel != "" {
					res.suiteLeafFailed[rel] = true
				}
			case "skip":
				suiteLeafSkip++
			default:
				suiteLeafPass++
			}
		}
		flushTestOutput := func(key string) {
			if failedTests[key] {
				return
			}
			failedTests[key] = true
			if buf := testOutputs[key]; len(buf) > 0 {
				res.detailLines = append(res.detailLines, buf...)
				delete(testOutputs, key)
			}
		}
		recordPkg := func(pkg string, elapsed float64, cached bool) {
			if pkg == "" {
				return
			}
			if elapsed > 0 {
				res.pkgElapsedNs[pkg] = int64(elapsed * float64(time.Second))
			}
			if cached {
				res.pkgCached[pkg] = true
				packageCached[pkg] = true
			}
		}
		recordTest := func(test string, elapsed float64) {
			if test == "" {
				return
			}
			// Keep max elapsed if the same name appears more than once.
			ns := int64(elapsed * float64(time.Second))
			if ns > res.testElapsedNs[test] {
				res.testElapsedNs[test] = ns
			}
		}
		// Stream PutPass for a countable suite-leaf pass (best-effort).
		// Fail never calls this. End-of-run recordLeafCachePasses remains as
		// idempotent reconcile for clean completions.
		streamPutPassLeaf := func(leafRel string) {
			if streamStore == nil || leafRel == "" || len(leafKeys) == 0 {
				return
			}
			if key := streamKeyForLeaf(leafKeys, leafRel); key != "" {
				_ = streamStore.PutPass(key)
			}
		}
		// A failing leaf's "--- FAIL:" line empties testOutputs before the fail
		// action arrives, so the tail a progress line carries is kept separately.
		const progressOutputCap = 8192
		progressOutput := make(map[string]string)
		appendProgressOutput := func(key, chunk string) {
			s := progressOutput[key] + chunk
			if len(s) > progressOutputCap {
				s = s[len(s)-progressOutputCap:]
			}
			progressOutput[key] = s
		}
		// Live progress log: one leaf_start when the leaf begins, one leaf_end when it
		// reports (an end without a seen start still writes the start first, so a
		// reader never receives an end it cannot place). Started leaves are keyed by
		// leaf identity, which keeps the workspace tree segment. A nested t.Run never
		// gets a slot: its own Action=run would otherwise open a second leaf_start for
		// the leaf, and its pass/fail would then be read as the leaf's verdict.
		progressStarted := make(map[string]bool)
		progressStart := func(pkg, test string) string {
			if !isSuiteLeafTest(pkg, test) {
				return ""
			}
			rel := suiteLeafPath(pkg, test)
			if rel == "" {
				return ""
			}
			key := suiteLeafIdentity(pkg, test)
			if progressStarted[key] {
				return rel
			}
			progressStarted[key] = true
			_ = prog.LeafStart(treeRootOf(pkg, test, absRoot, treeRoots), rel)
			return rel
		}
		// progressEnd deliberately does not go through progressStart: borrowing its
		// side effect is exactly how a nested subtest used to fabricate an end for
		// the leaf it lives in.
		progressEnd := func(pkg, test, result string, elapsed float64, cached bool, output string) {
			if !isSuiteLeafTest(pkg, test) {
				return
			}
			rel := suiteLeafPath(pkg, test)
			if rel == "" {
				return
			}
			progressStart(pkg, test)
			_ = prog.LeafEnd(treeRootOf(pkg, test, absRoot, treeRoots), rel, result, int64(elapsed*float64(time.Second)), cached, output)
		}
		// leafOutput is the per-case log channel. Unlike the verdict hooks it fires
		// for nested subtests too: their output is still this leaf's output, and a
		// reader showing one case wants to see it.
		leafOutput := func(pkg, test, chunk string) {
			if !emitLeafOutput || chunk == "" {
				return
			}
			if rel := suiteLeafPath(pkg, test); rel != "" {
				_ = prog.LeafOutput(treeRootOf(pkg, test, absRoot, treeRoots), rel, chunk)
			}
		}
		// Quiet progress dots only; verbose streams Output events instead.
		// Warm leaf-cache skips (identity in this-run skip set) print grey
		// when color is on; executed passes stay plain "."; fails stay red.
		writePassDot := func(leafRel string) {
			if verbose {
				return
			}
			if leafRel != "" && style.enabled && isWarmSkipLeaf(warmSkip, leafRel) {
				fmt.Fprint(stdout, style.gray("."))
				return
			}
			stdout.Write([]byte("."))
		}
		writeFailDot := func() {
			if !verbose {
				fmt.Fprint(stdout, style.red("."))
			}
		}
		decoder := json.NewDecoder(stdoutPipe)
		for {
			var ev goTestEvent
			if err := decoder.Decode(&ev); err != nil {
				if err != io.EOF {
					fmt.Fprintf(os.Stderr, "read go test json: %v\n", err)
				}
				break
			}
			switch ev.Action {
			case "run":
				// One suite leaf began. This is the only moment a reader can learn a
				// case is in flight; pass/fail/skip arrive minutes later on a slow leaf.
				if ev.Test != "" && isCountableSuiteLeaf(ev.Package, ev.Test) {
					progressStart(ev.Package, ev.Test)
				}
				continue
			case "build-output":
				// Compiler/linker diagnostics (Go 1.24+ go test -json). Not the same
				// as Action "output"; must not be dropped or quiet UX is only
				// "FAIL … [build failed]" with no line:col messages.
				if ev.Output == "" {
					continue
				}
				if res.vcsStatusError == "" {
					if msg := buildVCSStatusHint(ev.Output); msg != "" {
						res.vcsStatusError = msg
					}
				}
				if verbose {
					stdout.Write([]byte(ev.Output))
					continue
				}
				line := strings.TrimRight(ev.Output, "\n")
				if line != "" {
					res.buildOutputLines = append(res.buildOutputLines, line)
				}
			case "build-fail":
				// Package failed to compile/link; suite leaves never ran.
				res.buildFailed = true
			case "output":
				// Timeout panics are Output events under a Test name; go test then
				// only emits package-level fail (no per-test fail), so buffered
				// lines would be dropped — capture a clear Error line here.
				if res.timeoutError == "" {
					if msg := goTestTimeoutErrorLine(ev.Output); msg != "" {
						res.timeoutError = msg
					}
				}
				if res.vcsStatusError == "" {
					if msg := buildVCSStatusHint(ev.Output); msg != "" {
						res.vcsStatusError = msg
					}
				}
				// Failure tail for the leaf_end tooltip: leaf-level only, so a nested
				// subtest's output cannot masquerade as the leaf's failure evidence.
				if ev.Output != "" && ev.Test != "" && isCountableSuiteLeaf(ev.Package, ev.Test) {
					appendProgressOutput(testKey(ev.Package, ev.Test), ev.Output)
				}
				// Per-case log stream: fires for nested subtests too — that output
				// still belongs to the leaf the reader is looking at.
				if ev.Output != "" && ev.Test != "" {
					leafOutput(ev.Package, ev.Test, ev.Output)
				}
				// Verbose: stream raw Output (presentation only; counts from pass/fail).
				if verbose && ev.Output != "" {
					stdout.Write([]byte(ev.Output))
				}
				trimmed := strings.TrimSpace(ev.Output)
				if ev.Test == "" && (strings.HasPrefix(trimmed, "ok ") || strings.HasPrefix(trimmed, "ok\t")) {
					if strings.Contains(ev.Output, "(cached)") {
						packageCached[ev.Package] = true
					}
				}
				// Package never linked: go test prints "FAIL\tpkg [build failed]".
				// Mark early so package-level fail is not treated as 1 leaf Run.
				if strings.Contains(trimmed, "[build failed]") {
					res.buildFailed = true
				}
				// Quiet path buffers fail details for post-run print. Verbose already
				// streamed above — still track package FAIL lines for accounting paths.
				if !verbose {
					if ev.Test == "" && (strings.HasPrefix(trimmed, "FAIL\t") || strings.HasPrefix(trimmed, "FAIL ")) {
						res.failLines = append(res.failLines, trimmed)
					}
					if trimmed != "" && trimmed != "PASS" {
						if ev.Test != "" {
							key := testKey(ev.Package, ev.Test)
							line := strings.TrimRight(ev.Output, "\n")
							if strings.Contains(ev.Output, "--- FAIL:") {
								flushTestOutput(key)
								res.detailLines = append(res.detailLines, line)
							} else if failedTests[key] {
								res.detailLines = append(res.detailLines, line)
							} else {
								testOutputs[key] = append(testOutputs[key], line)
							}
						} else if !strings.HasPrefix(trimmed, "ok ") && !strings.HasPrefix(trimmed, "ok\t") &&
							!strings.HasPrefix(trimmed, "FAIL\t") && !strings.HasPrefix(trimmed, "FAIL ") {
							res.detailLines = append(res.detailLines, trimmed)
						}
					}
				}
			case "pass":
				if ev.Test != "" {
					recordTest(ev.Test, ev.Elapsed)
					delete(testOutputs, testKey(ev.Package, ev.Test))
					if isCountableSuiteLeaf(ev.Package, ev.Test) {
						before := suiteLeafPass + suiteLeafFail + suiteLeafSkip
						countSuiteLeaf(ev.Package, ev.Test, "pass")
						if suiteLeafPass+suiteLeafFail+suiteLeafSkip > before {
							leafRel := suiteLeafPath(ev.Package, ev.Test)
							// PutPass before the progress dot so interrupt-after-dots
							// harnesses (and Ctrl-C) observe a durable store entry
							// once a pass dot is visible.
							streamPutPassLeaf(leafRel)
							progressEnd(ev.Package, ev.Test, "pass", ev.Elapsed, packageCached[ev.Package], "")
							writePassDot(leafRel)
						}
					}
					continue
				}
				res.passCount++
				if packageCached[ev.Package] {
					res.cachedCount++
				}
				recordPkg(ev.Package, ev.Elapsed, packageCached[ev.Package])
				if suiteLeafPass+suiteLeafFail+suiteLeafSkip == 0 {
					writePassDot("")
				}
			case "fail":
				if ev.Test != "" {
					recordTest(ev.Test, ev.Elapsed)
					key := testKey(ev.Package, ev.Test)
					// The progress line carries the tail of what the leaf printed, so a
					// reader can show why a case went red without the run log.
					failOutput := progressOutput[key]
					flushTestOutput(key)
					if isCountableSuiteLeaf(ev.Package, ev.Test) {
						before := suiteLeafPass + suiteLeafFail + suiteLeafSkip
						countSuiteLeaf(ev.Package, ev.Test, "fail")
						if suiteLeafPass+suiteLeafFail+suiteLeafSkip > before {
							progressEnd(ev.Package, ev.Test, "fail", ev.Elapsed, false, failOutput)
							writeFailDot()
						}
					}
					continue
				}
				// Build-failed packages never ran suite leaves: keep failLines
				// for display but do not count package fail as a leaf Run.
				if res.buildFailed && suiteLeafPass+suiteLeafFail+suiteLeafSkip == 0 {
					recordPkg(ev.Package, ev.Elapsed, false)
					continue
				}
				res.failCount++
				recordPkg(ev.Package, ev.Elapsed, false)
				if suiteLeafPass+suiteLeafFail+suiteLeafSkip == 0 {
					writeFailDot()
				}
			case "skip":
				// Runtime t.Skip on suite leaves: count separately (not pass/fail).
				if ev.Test != "" {
					recordTest(ev.Test, ev.Elapsed)
					delete(testOutputs, testKey(ev.Package, ev.Test))
					if isCountableSuiteLeaf(ev.Package, ev.Test) {
						countSuiteLeaf(ev.Package, ev.Test, "skip")
						progressEnd(ev.Package, ev.Test, "skip", ev.Elapsed, false, "")
					}
					continue
				}
			}
		}
		// Prefer leaf-level counts for unified suite so multi-leaf trees report
		// N Run / N Pass instead of a single package result.
		leafN := suiteLeafPass + suiteLeafFail + suiteLeafSkip
		res.suiteLeafEvents = leafN
		if leafN > 0 {
			res.passCount = suiteLeafPass
			res.failCount = suiteLeafFail
			res.skipCount = suiteLeafSkip
			// Leaves ran — not a pure build-failed presentation.
			res.buildFailed = false
			anyCached := false
			for _, c := range packageCached {
				if c {
					anyCached = true
					break
				}
			}
			if anyCached {
				res.cachedCount = suiteLeafPass
			} else {
				res.cachedCount = 0
			}
		} else if res.buildFailed {
			// Honest zero: package did not execute any suite leaf.
			res.passCount = 0
			res.failCount = 0
			res.skipCount = 0
			res.cachedCount = 0
		}
	}()

	// Drain stderr concurrently with stdout JSON. Sequential ReadAll(stderr)
	// after/before a blocked stdout path can stall go test (full pipe buffers)
	// and batch progress dots until process exit — flaky under CI load.
	var stderrData []byte
	var stderrWg sync.WaitGroup
	stderrWg.Add(1)
	go func() {
		defer stderrWg.Done()
		stderrData, _ = io.ReadAll(stderrPipe)
	}()
	stdoutWg.Wait()
	stderrWg.Wait()
	err = goTestCmd.Wait()
	res.stderrData = stderrData
	// go test may also print the panic only on stderr in edge cases.
	if res.timeoutError == "" {
		if msg := goTestTimeoutErrorLine(string(stderrData)); msg != "" {
			res.timeoutError = msg
		}
	}
	// Build-failed marker may appear only on stderr / late fail lines.
	if res.suiteLeafEvents == 0 {
		if !res.buildFailed && bytes.Contains(stderrData, []byte("[build failed]")) {
			res.buildFailed = true
		}
		if !res.buildFailed {
			for _, line := range res.failLines {
				if strings.Contains(line, "[build failed]") {
					res.buildFailed = true
					break
				}
			}
		}
		if res.buildFailed {
			res.passCount = 0
			res.failCount = 0
			res.skipCount = 0
			res.cachedCount = 0
		}
	}
	// Avoid false suite-level timeout when nested fail dumps contain
	// "test timed out after" but this go test process succeeded (e.g. outer
	// harness leaf that asserts nested timeout messaging).
	if err == nil {
		res.timeoutError = ""
	}
	if err != nil {
		return res, err
	}
	return res, nil
}

// goTestJSONArgs builds a go/xgo test invocation with all Go-command flags
// before package patterns and all test-binary arguments after -args.
func goTestJSONArgs(flagArgs, packageArgs, progArgs []string) []string {
	execArgs := make([]string, 0, len(flagArgs)+1+len(packageArgs)+1+len(progArgs))
	for _, arg := range flagArgs {
		if arg != "-v" {
			execArgs = append(execArgs, arg)
		}
	}
	execArgs = append(execArgs, "-json")
	execArgs = append(execArgs, packageArgs...)
	if len(progArgs) > 0 {
		execArgs = append(execArgs, "-args")
		execArgs = append(execArgs, progArgs...)
	}
	return execArgs
}

// goTestTimeoutErrorLine returns a clear user-facing timeout message when s
// contains go test's "test timed out after <duration>" panic phrase.
// Example:
//
//	Error: go test timed out after 2s
//	hint: increase with -timeout=DURATION (e.g. -timeout=30m; -timeout=0 disables)
func goTestTimeoutErrorLine(s string) string {
	const marker = "test timed out after "
	idx := strings.Index(s, marker)
	if idx < 0 {
		return ""
	}
	rest := strings.TrimSpace(s[idx+len(marker):])
	if rest == "" {
		return ""
	}
	dur := rest
	if i := strings.IndexAny(rest, " \t\r\n"); i >= 0 {
		dur = rest[:i]
	}
	if dur == "" {
		return ""
	}
	return "Error: go test timed out after " + dur +
		"\nhint: increase with -timeout=DURATION (e.g. -timeout=30m; -timeout=0 disables)"
}

// printGoTestTimeoutError writes the surfaced timeout Error + hint lines (if any)
// to stdout so they appear before the end FAIL summary on the user-facing stream.
// When color is enabled: Error line red, hint line gray.
func printGoTestTimeoutError(stdout io.Writer, result goTestJSONResult, style colorStyle) {
	if result.timeoutError == "" || stdout == nil {
		return
	}
	printErrorHintLines(stdout, result.timeoutError, style)
}

// printGoTestVCSStatusError writes VCS stamping Error + hint lines (if any).
func printGoTestVCSStatusError(stdout io.Writer, result goTestJSONResult, style colorStyle) {
	if result.vcsStatusError == "" || stdout == nil {
		return
	}
	printErrorHintLines(stdout, result.vcsStatusError, style)
}

// captureVCSStatusFromBuffers fills vcsStatusError from buffered go test output
// when the marker only appeared in quiet-mode buffers / stderr (not live events).
func captureVCSStatusFromBuffers(res *goTestJSONResult) {
	if res == nil || res.vcsStatusError != "" {
		return
	}
	var b strings.Builder
	for _, line := range res.buildOutputLines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	for _, line := range res.failLines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	for _, line := range res.detailLines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if len(res.stderrData) > 0 {
		b.Write(res.stderrData)
	}
	if msg := buildVCSStatusHint(b.String()); msg != "" {
		res.vcsStatusError = msg
	}
}

// suiteLeafSegments splits a go test -json Test name into the segments that follow
// TestDoctestSuite/, or nil when the name is not under it.
func suiteLeafSegments(test string) []string {
	prefix := UnifiedSuiteTestName + "/"
	if !strings.HasPrefix(test, prefix) {
		return nil
	}
	rest := test[len(prefix):]
	if rest == "" {
		return nil
	}
	return strings.Split(rest, "/")
}

// suiteLeafDepth is how many leading segments of a suite test name identify the
// registered leaf: one for a single tree (TestDoctestSuite/<leaf>), two for a
// workspace/hub run (TestDoctestSuite/<tree>/<leaf>). Anything after that is a
// t.Run the leaf itself created.
func suiteLeafDepth(pkg string) int {
	if strings.Contains(pkg, "/"+core.WorkspaceDirName+"/") ||
		strings.HasSuffix(pkg, "/"+core.WorkspaceDirName+"/"+core.WorkspaceSuiteDirName) ||
		strings.Contains(pkg, core.WorkspaceDirName+"/"+core.WorkspaceSuitePkgName) ||
		strings.Contains(pkg, "__workspace") ||
		strings.Contains(pkg, "/"+HubDirName+"/") ||
		strings.HasPrefix(pkg, hubModulePath+"/") ||
		pkg == hubModulePath+"/suite" {
		return 2
	}
	return 1
}

// suiteLeafPath decodes a go test -json Test name into the registered leaf path
// it belongs to (reversing RunAll's "/" → "__" encoding).
//
// A leaf that calls t.Run("sub") internally still maps to the leaf: its output and
// its subtests are the leaf's own, and a reader shows them under one case. This is
// the answer for leaf_output. It is NOT the answer for verdicts — see
// isSuiteLeafTest, which additionally requires that no t.Run nesting is present,
// because a nested subtest reports its own pass/fail and must not be mistaken for
// the leaf's verdict.
// treeRootOf resolves the absolute tree root a suite leaf event belongs to.
//
// A single-tree run has one root and passes it directly. A workspace run
// interleaves trees, so RunAll nests each tree under a segment encoding its
// tree-relative path; the first identity segment decodes back to that path, and
// treeRoots maps it to the prepared tree's AbsRoot. Without this a runner cannot
// tell two trees' identically-named leaves apart.
//
// An empty result means "unplaceable": the caller writes the event with no root
// and a reader drops the line, which is the honest outcome for a line that names
// no tree.
func treeRootOf(pkg, test, absRoot string, treeRoots map[string]string) string {
	if len(treeRoots) == 0 {
		return absRoot
	}
	identity := suiteLeafIdentity(pkg, test)
	if identity == "" {
		return ""
	}
	seg := identity
	if i := strings.IndexByte(identity, '/'); i >= 0 {
		seg = identity[:i]
	}
	treeRel := strings.ReplaceAll(seg, "__", "/")
	return treeRoots[treeRel]
}

func suiteLeafPath(pkg, test string) string {
	segs := suiteLeafSegments(test)
	if len(segs) < suiteLeafDepth(pkg) {
		return ""
	}
	leafSeg := segs[suiteLeafDepth(pkg)-1]
	if leafSeg == "" {
		return ""
	}
	return strings.ReplaceAll(leafSeg, "__", "/")
}

// suiteLeafIdentity is the full identity of the leaf a test name belongs to: every
// segment up to and including the leaf, joined with "/". For a single tree that is
// the leaf path; for a workspace it keeps the tree segment, so six trees that each
// hold a leaf named "one" stay six cases rather than collapsing into one. It is the
// dedupe key for verdicts, and it is stable across a nested t.Run because the extra
// segments are cut off.
func suiteLeafIdentity(pkg, test string) string {
	segs := suiteLeafSegments(test)
	depth := suiteLeafDepth(pkg)
	if len(segs) < depth {
		return ""
	}
	return strings.Join(segs[:depth], "/")
}

// isSuiteLeafTest reports whether ev.Test names a registered leaf itself, rather
// than a t.Run the leaf created inside itself.
//
// The distinction is what keeps verdicts honest. A nested subtest emits its own
// Action=run/pass/fail before the enclosing leaf reports, so treating it as the
// leaf would write the subtest's pass as the leaf's verdict — and, because a
// finished verdict is never reopened, the leaf's later failure would be discarded.
// The leaf would read as passed in the UI and, worse, be stored as a pass in the
// leaf cache, which skips it on the next run.
func isSuiteLeafTest(pkg, test string) bool {
	segs := suiteLeafSegments(test)
	if len(segs) == 0 {
		return false
	}
	return len(segs) == suiteLeafDepth(pkg)
}

// streamKeyForLeaf resolves a store key for a suite leaf relative path.
// Single-tree prepareLeafCache keys by bare path; workspace keys use
// FormatLeafIdentity (NUL-separated). When multiple FormatLeafIdentity keys
// share the same bare leaf (multi-tree same relpath), returns "" so stream
// PutPass skips — end-of-run RecordPasses still reconciles uniquely.
func streamKeyForLeaf(leafKeys map[string]string, leafRel string) string {
	if len(leafKeys) == 0 || leafRel == "" {
		return ""
	}
	if k, ok := leafKeys[leafRel]; ok {
		return k
	}
	slash := filepath.ToSlash(leafRel)
	if k, ok := leafKeys[slash]; ok {
		return k
	}
	// Unique FormatLeafIdentity suffix match (treeRoot\x00leafRel).
	var found string
	n := 0
	needle := "\x00" + leafRel
	needleSlash := "\x00" + slash
	for id, k := range leafKeys {
		if id == leafRel || id == slash ||
			strings.HasSuffix(id, needle) || strings.HasSuffix(id, needleSlash) {
			found = k
			n++
			if n > 1 {
				return ""
			}
		}
	}
	if n == 1 {
		return found
	}
	return ""
}

// isWarmSkipLeaf reports whether leafRel is in this-run warm skip set.
// Skip tokens are bare paths (single-tree) and/or FormatLeafIdentityEnv
// (absRoot\tleafRel for workspace).
func isWarmSkipLeaf(warmSkip map[string]struct{}, leafRel string) bool {
	if len(warmSkip) == 0 || leafRel == "" {
		return false
	}
	if _, ok := warmSkip[leafRel]; ok {
		return true
	}
	slash := filepath.ToSlash(leafRel)
	if _, ok := warmSkip[slash]; ok {
		return true
	}
	suffix := "\t" + leafRel
	suffixSlash := "\t" + slash
	for p := range warmSkip {
		if strings.HasSuffix(p, suffix) || strings.HasSuffix(p, suffixSlash) {
			return true
		}
	}
	return false
}

// leafCachedSummary computes summary Cached for the leaf-cache product.
// When skip is disabled (-count / -a), always 0.
// Otherwise Cached is the leaf-skip count; full go package (cached) expands to
// all N leaves only when every leaf is also a warm GetPass hit.
func leafCachedSummary(nCases int, skipPaths []string, anyPkgCached, skipEnabled bool) int {
	if !skipEnabled {
		return 0
	}
	nSkip := len(skipPaths)
	if anyPkgCached && nCases > 0 && nSkip == nCases {
		return nCases
	}
	return nSkip
}

// applyGoTestLeafStats rewrites stats + result counts after go test -json.
// Build-failed packages (no suite leaves) must not report package fail as 1 Run
// or pre-planned leaf-cache skipPaths as Cached.
func applyGoTestLeafStats(stats *TestRunStats, result *goTestJSONResult, nCases int, skipPaths []string, opts core.Options) {
	if result.buildFailed && result.passCount+result.failCount+result.skipCount == 0 {
		// Consumer already zeroed package-level inflation when no leaves ran.
		stats.BuildFailed = true
		stats.Passed = 0
		stats.Total = 0
		stats.SkipCount = 0
		result.cachedCount = 0
		return
	}
	actualRun := result.passCount + result.failCount
	if stats.TimedOut {
		stats.Passed = result.passCount
		stats.Total = actualRun
		stats.SkipCount = result.skipCount
	} else if actualRun > 0 || result.skipCount > 0 {
		stats.Passed = result.passCount
		stats.Total = actualRun
		stats.SkipCount = result.skipCount
	} else {
		stats.Passed = passedCases(stats.Total, result.failCount)
	}
	result.cachedCount = leafCachedSummary(nCases, skipPaths, result.anyPackageCached(),
		leafcache.SkipEnabled(opts.Count, opts.ForceWithFlagA, opts.LeafCacheMeasureNoSkip()))
}

// prepareLeafCache computes leaf keys and warm skip paths for this tree run.
// Uses leafcache.PreparePassPlan, then remaps tree-qualified identities back to
// bare tree-relative paths so the suite skip env (DOCTEST_LEAF_CACHE_SKIP_PATHS)
// and suiteLeafFailed maps stay path-based for single-tree runs.
// Store I/O errors are ignored (best-effort; suite continues).
func prepareLeafCache(treeRoot string, cases []core.TreeCase, opts core.Options) (keys map[string]string, skipPaths []string) {
	keys = make(map[string]string, len(cases))
	if len(cases) == 0 {
		return keys, nil
	}
	storeRoot, err := leafcache.ResolveStoreRoot()
	if err != nil {
		return keys, nil
	}
	store, err := leafcache.NewStore(storeRoot)
	if err != nil {
		return keys, nil
	}
	goVer := runtime.Version()
	enabled := leafcache.SkipEnabled(opts.Count, opts.ForceWithFlagA, opts.LeafCacheMeasureNoSkip())
	leaves := make([]leafcache.LeafRef, 0, len(cases))
	idToPath := make(map[string]string, len(cases))
	for _, tc := range cases {
		leaves = append(leaves, leafcache.LeafRef{TreeRoot: treeRoot, LeafRel: tc.Path})
		idToPath[leafcache.FormatLeafIdentity(treeRoot, tc.Path)] = tc.Path
	}
	plan, err := leafcache.PreparePassPlan(store, leaves, goVer, enabled)
	if err != nil {
		return keys, nil
	}
	for id, key := range plan.Keys {
		if path, ok := idToPath[id]; ok {
			keys[path] = key
		}
	}
	for _, id := range plan.Skip {
		if path, ok := idToPath[id]; ok {
			skipPaths = append(skipPaths, path)
		}
	}
	sort.Strings(skipPaths)
	return keys, skipPaths
}

// recordLeafCachePasses writes PutPass for leaves that passed.
// When allPassed is true, every key is stored. Otherwise failed paths are skipped.
// Errors are ignored (best-effort). Keys/failed use bare tree-relative paths
// for single-tree (same identity scheme as prepareLeafCache returns).
func recordLeafCachePasses(keys map[string]string, failed map[string]bool, allPassed bool) {
	if len(keys) == 0 {
		return
	}
	storeRoot, err := leafcache.ResolveStoreRoot()
	if err != nil {
		return
	}
	store, err := leafcache.NewStore(storeRoot)
	if err != nil {
		return
	}
	leafcache.RecordPasses(store, keys, failed, allPassed)
}

func passedCases(total, failCount int) int {
	passed := total - failCount
	if passed < 0 {
		return 0
	}
	return passed
}

// displayGoArgs returns user-visible go command arguments, omitting internal flags.
func displayGoArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		switch a {
		case "-mod=mod", "-json":
			continue
		}
		out = append(out, a)
	}
	return out
}

// suiteModulePath returns the go.mod module path for runDir (gen suite or
// project). Empty when no go.mod is found.
func suiteModulePath(runDir string) string {
	_, modPath, ok := core.FindModuleRoot(runDir)
	if !ok {
		return ""
	}
	return modPath
}

// resolveGoTestBinary picks "go" or "xgo" from --go-cmd policy and (for auto)
// transitive mock detection from case entry imports under modRoot.
func resolveGoTestBinary(modRoot string, cases []core.TreeCase, opts core.Options) (string, error) {
	entries := core.EntryImportPathsFromCases(cases)
	cmd, _, err := core.ResolveAndEnsureGoTestCmd(opts.GoCmd, modRoot, entries)
	if err != nil {
		return "", err
	}
	return cmd, nil
}

// resolveWorkspaceGoTestBinary resolves go/xgo for a multi-tree workspace run.
// Under auto, any prep whose project module transitively imports xgo mock
// selects xgo.
func resolveWorkspaceGoTestBinary(preps []TreePrep, opts core.Options) (string, error) {
	mode := strings.TrimSpace(opts.GoCmd)
	if mode == "" {
		mode = "auto"
	}
	needsXgo := false
	if mode == "auto" {
		for _, p := range preps {
			modRoot, _, ok := core.FindModuleRoot(p.AbsRoot)
			if !ok || modRoot == "" {
				continue
			}
			entries := core.EntryImportPathsFromCases(p.Cases)
			yes, err := core.DetectXgoMockUsage(modRoot, entries)
			if err != nil {
				return "", err
			}
			if yes {
				needsXgo = true
				break
			}
		}
	}
	cmd, err := core.ResolveGoTestCmd(mode, needsXgo)
	if err != nil {
		return "", err
	}
	if err := core.EnsureGoTestCmdAvailable(cmd, ""); err != nil {
		return "", err
	}
	return cmd, nil
}

// captureGoToolchain returns the GOTOOLCHAIN a capture asked the child to run
// under, so the go.min/go.max check judges the version that will actually run
// instead of the host's.
func captureGoToolchain(opts core.Options) string {
	if !opts.Capture {
		return ""
	}
	for _, kv := range opts.CaptureEnv {
		if name, value, ok := strings.Cut(kv, "="); ok && name == "GOTOOLCHAIN" {
			return value
		}
	}
	return ""
}
