package core

import (
	"io"
	"time"
)

type ImportSpec struct {
	Name string
	Path string
}

type GoBlock struct {
	SourcePath string
	Code       string

	Imports   []ImportSpec
	TypeDecls []string
	VarDecls  []string
	Consts    []string
	Helpers   []FuncSnippet
	// Methods are package-level methods (have receivers). Emitted outside the test
	// function so they can implement interfaces and reference local-named types.
	Methods []FuncSnippet
	Setup   *FuncSnippet
	Run     *FuncSnippet
	Assert  *FuncSnippet

	Types map[string]bool
}

type FuncSnippet struct {
	Name string
	// Recv is the receiver field list string (e.g. "f *fakeRunner"). Empty for
	// plain functions. When set, the snippet is a method and must be emitted at
	// package level (not as a func literal).
	Recv    string
	Params  string
	Results string
	// ResultTypes holds return types only (no names), for valid func-literal signatures.
	ResultTypes string
	// ClosureResults holds the result signature rendered for a func literal:
	// names preserved (so bodies that assign to named returns compile) and
	// parenthesized whenever there is more than one result or any named result,
	// because bare multi-name results like "port, alt int" are invalid syntax
	// outside parentheses.
	ClosureResults string
	Body           string
}

type SetupDocument struct {
	Path    string
	GoBlock *GoBlock
}

type AssertDocument struct {
	Path        string
	GoBlock     GoBlock
	Frontmatter AssertFrontmatter
}

type TreeCase struct {
	Name        string
	Path        string
	SetupFiles  []SetupDocument
	AssertFile  AssertDocument
	Labels      []string
	Explanation string

	// Capture marks a case generated for `doctest data`: the test runs the
	// setup chain and writes the session data to DOCTEST_CAPTURE_OUT instead
	// of calling Run and Assert. See libdoc/capture.
	Capture bool
}

// SkippedCase records a labeled leaf omitted from a discovery-mode test run.
type SkippedCase struct {
	Name        string
	Path        string
	Labels      []string
	Explanation string
	DisplayPath string
	Reason      string
}

type ColorMode int

const (
	ColorAuto ColorMode = iota
	ColorAlways
	ColorNever
)

type Options struct {
	GenDir     string
	Verbose    bool
	Stderr     io.Writer
	Stdout     io.Writer
	RemoveTemp bool
	Count      int
	// Timeout is the go test -timeout when set. nil means omit the flag (go
	// default 10m). non-nil zero means -timeout=0 (disable). Use **T parse via
	// less-flags Duration so unset and zero stay distinct (go-best-practice).
	Timeout               *time.Duration
	SubDir                string
	Color                 ColorMode
	SuppressResultSummary bool
	ChangedOnly           bool
	ExplicitLeaf          bool
	LabelExprs            []string
	// LabelAll, when true, runs labeled leaves under discovery (tree root or
	// ./...). Mutually exclusive with LabelExprs at the CLI. Explicit leaf
	// paths already run labeled leaves without this flag.
	LabelAll bool
	// MetricsOn enables suite metrics JSONL recording (CLI: --metrics-on).
	// Metrics are off by default (opt-in).
	MetricsOn bool
	// MetricsRoot is the cache root for metrics files
	// ($MetricsRoot/doctest/metrics/<project_id>/runs/*.jsonl). Empty means
	// use os.UserCacheDir() (or DOCTEST_METRICS_ROOT when set by the CLI).
	MetricsRoot string
	// MetricsNestSink is the nest JSONL path for this invocation (optional).
	// When set, nested RunTest writes phases here and go test children inherit
	// DOCTEST_METRICS_NEST_SINK via cmd.Env (no mid-run process Setenv).
	MetricsNestSink string
	// MetricsParentLeaf attributes nested phases to this outer leaf path.
	// Prefer explicit Options over process env (parallel-safe).
	MetricsParentLeaf string
	// ProgressEvents is a JSONL file the run appends one line per case to as the
	// suite reports it (CLI: --progress-events FILE). Unlike metrics, which
	// records whole suites for later analysis, these lines are written
	// unbuffered so another process can tail the file and show the run in flight.
	// Empty turns the log off.
	ProgressEvents string

	// GenerateOnly stops after writing generated packages (no go test).
	// Used to prepare trees for a multi-root workspace suite run.
	GenerateOnly bool

	// BypassGoTest skips host-driven go test exec after generate and after
	// workspace/hub write+tidy (DOCTEST_DEBUG=bypass-go-test=1). Prepare and
	// fan-in still run. Not a public CLI flag.
	BypassGoTest bool

	// GenPlan prints generate plan/result hierarchy trees on stderr
	// (DOCTEST_DEBUG=gen-plan=1). Not a public CLI flag.
	GenPlan bool

	// ColdCache enables doctest test --cold-cache: wipe mapping gen root on
	// startup, force -count=1 when unset, and isolate GOCACHE for the run.
	ColdCache bool
	// GoCache is an isolated GOCACHE directory for go test (set by --cold-cache).
	// Empty means inherit the process GOCACHE. Passed to child go tool cmds via
	// cmd.Env key-replace only (never process os.Setenv).
	GoCache string

	// SessionID is the DOCTEST_SESSION_ID for this CLI invocation. Set once at
	// Test entry (inherit from process when nested, else mint). Threaded into
	// child go test via cmd.Env key-replace; never written with os.Setenv.
	// Unrelated to gen wipe / orphan prune (see GenBatch).
	SessionID string

	// Capture builds the suite for `doctest data`: every selected case runs
	// only its setup chain and writes a snapshot instead of calling Run/Assert.
	// It replaces the process-wide DOCTEST_CAPTURE env that discovery used to
	// read, so an in-process capture cannot switch unrelated work into capture
	// mode.
	Capture bool

	// CaptureOut is the directory the generated capture tests write
	// snapshot.json into. Threaded into the child go test via cmd.Env
	// key-replace (DOCTEST_CAPTURE_OUT), never written with os.Setenv.
	// Ignored unless Capture is set.
	CaptureOut string

	// CaptureEnv are extra KEY=value overrides for the child go test during a
	// capture (e.g. GOTOOLCHAIN selected from the project's go constraints).
	// Merged onto the same extraEnv list the project's test.config.json uses,
	// so capture never needs a process-wide os.Setenv. Ignored unless Capture
	// is set.
	CaptureEnv []string

	// GenBatch tracks throwaway-gen wipe-once (-a) and desired emit paths for
	// orphan prune. Pointer is shared across multi-tree PrepareTree copies.
	// Set once per CLI Run; library multi-tree tests should share one pointer.
	// Unrelated to SessionID.
	GenBatch *GenBatch

	// ForceWithFlagA is CLI -a: hard force for this run — superset of -count=1
	// when Count is unset, wipe gen root once per GenBatch/genRoot, regenerate,
	// disable leaf-cache skip, and forward -a to go test.
	// Does not switch gen root or isolate GOCACHE (see ColdCache).
	ForceWithFlagA bool

	// Go test profiling / cover flags (forwarded to go test).
	// Path fields are abs-resolved at CLI parse time when relative.
	// Rate fields use *int so zero is distinguishable from unset.
	CPUProfile           string
	MemProfile           string
	MemProfileRate       *int
	BlockProfile         string
	BlockProfileRate     *int
	MutexProfile         string
	MutexProfileFraction *int
	Trace                string
	OutputDir            string
	CoverProfile         string
	Cover                bool
	// CoverMode is go test -covermode (set|count|atomic). Empty = omit.
	// When set, implies coverage analysis (forward -cover).
	CoverMode string
	// CoverPkg is go test -coverpkg patterns (comma-separated). Empty = omit.
	// When set, implies coverage analysis (forward -cover).
	CoverPkg string
	// Race forwards -race to go test (data race detector). Opt-in; slower and
	// often disables go testcache hits. Nested child doctest processes do not
	// inherit this unless their Args pass -race.
	Race bool

	// Execution / build flags forwarded to go test (allowlist).
	// Name-based selectors (-run, -skip, -bench, …) are rejected at parse time.
	Short    bool   // -short
	FailFast bool   // -failfast
	// Parallel is go test -parallel N. nil = omit; non-nil including 0 = forward.
	Parallel *int
	// Shuffle is go test -shuffle value (on|off|seed). Empty = omit.
	Shuffle string
	Tags    string // -tags
	Gcflags string // -gcflags
	Ldflags string // -ldflags

	// GoCmd is the --go-cmd policy: "", "auto", "xgo", or "go".
	// Empty and "auto" mean: detect transitive xgo/runtime/mock usage and
	// choose xgo vs go. Force "xgo"/"go" ignore detection. Invalid values
	// are rejected at parse time.
	GoCmd string

	// Overlay is the absolute path to a user-supplied Go overlay JSON
	// (doctest test -overlay/--overlay). Empty means no user overlay.
	// Relative paths are abs-resolved at CLI parse time (same class as
	// profile path fields). Merged as a seed with internal pre_test /
	// vendor-gomod overlay layers into a single -overlay= go test flag.
	Overlay string
}

// LeafCacheMeasureNoSkip reports whether cover/race measurement flags require
// every leaf to execute (disable programmatic leaf-cache skip).
func (o Options) LeafCacheMeasureNoSkip() bool {
	return o.Cover ||
		o.CoverProfile != "" ||
		o.CoverMode != "" ||
		o.CoverPkg != "" ||
		o.Race
}

type ValidationError struct {
	Path string
	Msg  string
}
