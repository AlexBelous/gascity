package scripts_test

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type ciCriticalPathWorkflow struct {
	Jobs map[string]ciCriticalPathJob `yaml:"jobs"`
}

type ciCriticalPathJob struct {
	TimeoutMinutes  string                    `yaml:"timeout-minutes"`
	Name            string                    `yaml:"name"`
	If              string                    `yaml:"if"`
	RunsOn          string                    `yaml:"runs-on"`
	Needs           ciCriticalPathNeeds       `yaml:"needs"`
	Outputs         map[string]string         `yaml:"outputs"`
	Steps           []ciCriticalPathStep      `yaml:"steps"`
	Strategy        ciCriticalPathJobStrategy `yaml:"strategy"`
	ContinueOnError bool                      `yaml:"continue-on-error"`
}

type ciCriticalPathJobStrategy struct {
	MaxParallel int                     `yaml:"max-parallel"`
	FailFast    *bool                   `yaml:"fail-fast"`
	Matrix      ciCriticalPathJobMatrix `yaml:"matrix"`
}

type ciCriticalPathJobMatrix struct {
	Expression string                      `yaml:"-"`
	Include    []ciCriticalPathMatrixEntry `yaml:"include"`
	Shard      []int                       `yaml:"shard"`
	Keys       []string                    `yaml:"-"`
}

type ciCriticalPathMatrixEntry struct {
	ShardName string `yaml:"shard_name"`
	Command   string `yaml:"command"`
}

type ciCriticalPathNeeds []string

type ciCriticalPathStep struct {
	Name            string            `yaml:"name"`
	ID              string            `yaml:"id"`
	If              string            `yaml:"if"`
	Run             string            `yaml:"run"`
	Uses            string            `yaml:"uses"`
	ContinueOnError bool              `yaml:"continue-on-error"`
	Env             map[string]string `yaml:"env"`
	With            map[string]string `yaml:"with"`
}

const cmdGCProcessExtraTestEnv = `GO_TEST_TIMING_FILE="$${GO_TEST_TIMING_FILE}" GO_TEST_TIMING_NAME="$${GO_TEST_TIMING_NAME}" GO_TEST_TIMING_VARIANT="$${GO_TEST_TIMING_VARIANT}" GO_TEST_RUNNER_LABEL="$${GO_TEST_RUNNER_LABEL}" GC_TEST_FAILURE_ARTIFACT_DIR="$${GC_TEST_FAILURE_ARTIFACT_DIR}" GITHUB_SHA="$${GITHUB_SHA}" GITHUB_WORKFLOW="$${GITHUB_WORKFLOW}" GITHUB_RUN_ID="$${GITHUB_RUN_ID}" GITHUB_RUN_ATTEMPT="$${GITHUB_RUN_ATTEMPT}" GITHUB_JOB="$${GITHUB_JOB}" RUNNER_NAME="$${RUNNER_NAME}" RUNNER_OS="$${RUNNER_OS}" RUNNER_ARCH="$${RUNNER_ARCH}"`

func TestWorkerCorePhase2RunsUnderBazel(t *testing.T) {
	makefile, err := os.ReadFile(filepath.Join(repoRoot(t), "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}

	recipe := regexp.MustCompile(`(?m)^test-worker-core-phase2-all:\n((?:\t[^\n]+\n?)+)`).FindStringSubmatch(string(makefile))
	if len(recipe) != 2 {
		t.Fatal("Makefile has no test-worker-core-phase2-all target")
	}
	lines := strings.Split(strings.TrimSuffix(recipe[1], "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimPrefix(lines[i], "\t")
	}
	wantCommands := []string{
		`$(TEST_ENV) PROFILE="$${PROFILE-}" GC_WORKER_REPORT_DIR="$${GC_WORKER_REPORT_DIR-}" go test -count=1 ./internal/worker/workertest ./internal/runtime/tmux -run '^TestPhase2'`,
		`$(TEST_ENV) PROFILE="$${PROFILE-}" GC_WORKER_REPORT_DIR="$${GC_WORKER_REPORT_DIR-}" go test -count=1 -tags integration ./cmd/gc -run '^TestPhase2(StartupMaterialization|InitialInputDelivery|InputResultFailureClassification|WorkerCoreRealTransportProof)$$'`,
	}
	if !slices.Equal(lines, wantCommands) {
		t.Fatalf("test-worker-core-phase2-all commands:\n%q\nwant exactly:\n%q", lines, wantCommands)
	}

	// CI runs the conformance under Bazel only, with PROFILE unset so every
	// profile runs (see the note in ci.yml where the per-profile jobs were).
	wf := readCriticalPathWorkflow(t, "ci.yml")
	for name, job := range wf.Jobs {
		for _, step := range job.Steps {
			if strings.Contains(step.Run, "make test-worker-core") {
				t.Errorf("ci.yml job %s runs %q; worker-core conformance runs under Bazel", name, strings.TrimSpace(step.Run))
			}
		}
		if strings.Contains(job.Name, "Worker core") {
			t.Errorf("ci.yml job %s (%q) is a per-profile worker-core job", name, job.Name)
		}
	}
}

// cmd/gc's process suite runs under Bazel only, for every PR, fork ones
// included: //cmd/gc:gc_test in //test:integration_packages
// (tools/bazel/integration_suite.py lists it), which bazel.yml's gating
// integration-packages lane runs under --config=integration
// (GC_FAST_UNIT=0). No go-test cmd-gc-process job remains (ga-96smfk.50).
func TestCmdGCProcessSuiteRunsInTheBazelIntegrationLane(t *testing.T) {
	root := repoRoot(t)
	if _, ok := readCriticalPathWorkflow(t, "ci.yml").Jobs["cmd-gc-process"]; ok {
		t.Error("CI workflow has a cmd-gc-process go-test job again; bazel.yml's integration-packages lane runs that suite for every PR")
	}
	bazelrc, err := os.ReadFile(filepath.Join(root, ".bazelrc"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^test:integration --test_env=GC_FAST_UNIT=0$`).Match(bazelrc) {
		t.Error(".bazelrc test:integration does not set GC_FAST_UNIT=0; gc_test would skip the process suite")
	}
	bazelYML, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "bazel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bazelYML), `"cmd":"test --config=ci --config=integration-packages --keep_going //test:integration_packages`) {
		t.Error("bazel.yml has no integration-packages lane running //test:integration_packages under --config=integration-packages")
	}
	if !regexp.MustCompile(`(?m)^test:integration-packages --config=integration$`).Match(bazelrc) {
		t.Error(".bazelrc test:integration-packages does not include --config=integration; the lane would skip the process suite")
	}
}

func TestProductMetricsTesthookProfileIsFocusedAndRequired(t *testing.T) {
	root := repoRoot(t)
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	const owners = "TestProductMetricsTaggedBinaryProcessContracts|TestProductMetricsTesthookEndpointAcceptsOnlyLoopbackHTTPS|TestProductMetricsTaggedRunnerReadsInjectionOnlyAtInvocation|TestProductMetricsTesthookCAReadIsBounded|TestProductMetricsTaggedProcessFixtureIsEnabled|TestProductMetricsTestOnlyCensusEscapeIsNarrow"
	focusedRecipe := regexp.MustCompile(`(?m)^test-productmetrics-testhook:\n\t([^\n]+)$`).FindStringSubmatch(string(makefile))
	if len(focusedRecipe) != 2 {
		t.Fatal("Makefile has no single-command test-productmetrics-testhook target")
	}
	for _, marker := range []string{
		"scripts/go-test-observable test-productmetrics-testhook --",
		"-tags productmetrics_testhook",
		"-count=1",
		"-run '^(" + owners + ")$$'",
		"./cmd/gc",
	} {
		if !strings.Contains(focusedRecipe[1], marker) {
			t.Errorf("test-productmetrics-testhook recipe missing %q:\n%s", marker, focusedRecipe[1])
		}
	}
	serialRecipe := regexp.MustCompile(`(?m)^test-cmd-gc-process:\n((?:\t[^\n]+\n)+)`).FindStringSubmatch(string(makefile))
	if len(serialRecipe) != 2 || !strings.Contains(serialRecipe[1], "$(MAKE) test-productmetrics-testhook") {
		t.Errorf("serial test-cmd-gc-process must retain the focused tagged profile")
	}

	localRunner, err := os.ReadFile(filepath.Join(root, "scripts", "test-local-parallel"))
	if err != nil {
		t.Fatal(err)
	}
	localText := string(localRunner)
	if !strings.Contains(localText, `add_job "productmetrics-testhook" "make test-productmetrics-testhook"`) {
		t.Error("local parallel runner has no focused productmetrics-testhook jobspec")
	}
	if got := strings.Count(localText, "add_productmetrics_testhook_job"); got != 3 {
		t.Errorf("local productmetrics-testhook helper references = %d, want definition plus cmd-gc-process and full", got)
	}

	// CI runs the profile under Bazel only (bazel.yml's unit lane, fork PRs
	// included): gc_test built with the tag, selecting exactly the Makefile's
	// owners.
	wf := readCriticalPathWorkflow(t, "ci.yml")
	for name, job := range wf.Jobs {
		for _, step := range job.Steps {
			if strings.Contains(step.Run, "test-productmetrics-testhook") {
				t.Errorf("ci.yml job %s runs %q; the tagged profile is //cmd/gc:gc_productmetrics_testhook_test", name, strings.TrimSpace(step.Run))
			}
		}
	}
	build, err := os.ReadFile(filepath.Join(root, "cmd", "gc", "BUILD.bazel"))
	if err != nil {
		t.Fatal(err)
	}
	rule := regexp.MustCompile(`(?ms)^go_variant_test\(\n    name = "gc_productmetrics_testhook_test",\n.*?^\)`).FindString(string(build))
	for _, want := range []string{
		`test = ":gc_test",`,
		`gotags = ["productmetrics_testhook"],`,
		`args = ["-test.run=^(` + owners + `)$$"],`,
	} {
		if !strings.Contains(rule, want) {
			t.Errorf("gc_productmetrics_testhook_test lacks %s:\n%s", want, rule)
		}
	}
	if strings.Contains(rule, "manual") {
		t.Errorf("gc_productmetrics_testhook_test must run in //...:\n%s", rule)
	}

	macJob := readCriticalPathWorkflow(t, "mac-regression.yml").Jobs["mac-cmd-gc-process"]
	var macTaggedSteps []ciCriticalPathStep
	for _, step := range macJob.Steps {
		if strings.Contains(step.Run, "make test-productmetrics-testhook") {
			macTaggedSteps = append(macTaggedSteps, step)
		}
	}
	if len(macTaggedSteps) != 1 || macTaggedSteps[0].If != "${{ matrix.shard == 6 }}" {
		t.Errorf("Mac tagged profile steps = %v, want one execution on historical shard 6", macTaggedSteps)
	}
	if len(macTaggedSteps) == 1 {
		step := macTaggedSteps[0]
		const wantRun = "source .github/workflows/scripts/mac_process_sampler.sh\nmac_process_sampler_start\nmake test-productmetrics-testhook"
		if strings.TrimSpace(step.Run) != wantRun || step.Env["MAC_PROCESS_DIAGNOSTICS"] != "${{ github.repository_owner_id != '255961667' && '1' || '' }}" {
			t.Errorf("Mac tagged profile sampler or command changed: %+v", step)
		}
	}
}

func TestCmdGCProcessTimingEnvCrossesMakeIsolation(t *testing.T) {
	fixture := newGoTestShardFixture(t)
	timingDir := filepath.Join(fixture.tmpDir, "timing artifacts")
	if err := os.Mkdir(timingDir, 0o755); err != nil {
		t.Fatalf("create timing directory: %v", err)
	}
	timingFile := filepath.Join(timingDir, "cmd gc process.json")

	cmd := makeCommand(
		"test-cmd-gc-process-shard",
		"CMD_GC_PROCESS_SHARD=1",
		"CMD_GC_PROCESS_TOTAL=2",
		"EXTRA_TEST_ENV="+cmdGCProcessExtraTestEnv,
	)
	cmd.Dir = fixture.repoRoot
	cmd.Env = []string{
		"PATH=" + fixture.binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + fixture.homeDir,
		"SHELL=/bin/sh",
		"LANG=C.UTF-8",
		"TMPDIR=" + fixture.tmpDir,
		"GC_TEST_NO_SLICE=1",
		"SYS_USR_CGO_FALLBACK=0",
		"GO_TEST_TIMING_FILE=" + timingFile,
		"GO_TEST_TIMING_NAME=cmd-gc-process-1-of-2",
		"GO_TEST_TIMING_VARIANT=linux default",
		"GO_TEST_RUNNER_LABEL=blacksmith 32 vcpu",
		"GO_TEST_RUNNER_CPU_COUNT=99",
		"GITHUB_SHA=abc123",
		"GITHUB_WORKFLOW=CI workflow with spaces",
		"GITHUB_RUN_ID=77",
		"GITHUB_RUN_ATTEMPT=2",
		"GITHUB_JOB=cmd gc process",
		"RUNNER_NAME=runner name with spaces",
		"RUNNER_OS=Linux",
		"RUNNER_ARCH=X64",
	}
	status, output := runShardCommand(t, cmd)
	if status == 0 || !strings.Contains(string(output), "Error 23") {
		t.Fatalf("make status = %d, want product failure 23 to remain authoritative\n%s", status, output)
	}

	data, err := os.ReadFile(timingFile)
	if err != nil {
		t.Fatalf("read timing artifact after Make isolation: %v\n%s", err, output)
	}
	var artifact observableTimingArtifact
	if err := json.Unmarshal(data, &artifact); err != nil {
		t.Fatalf("decode timing artifact after Make isolation: %v\n%s", err, data)
	}
	if artifact.ShardID != "cmd-gc-process-1-of-2" || artifact.Variant != "linux default" {
		t.Fatalf("timing identity after Make isolation = shard %q variant %q", artifact.ShardID, artifact.Variant)
	}
	if artifact.CommitSHA != "abc123" || artifact.Workflow != "CI workflow with spaces" || artifact.RunID != "77" || artifact.RunAttempt != "2" || artifact.Job != "cmd gc process" {
		t.Fatalf("timing run metadata after Make isolation = %+v", artifact)
	}
	wantRunner := observableTimingRunner{
		Label: "blacksmith 32 vcpu", Name: "runner name with spaces", OS: "Linux", Arch: "X64", CPUCount: 16,
	}
	if artifact.Runner != wantRunner {
		t.Fatalf("timing runner after Make isolation = %+v, want %+v", artifact.Runner, wantRunner)
	}
}

func TestPRTestJobsInstallOnlyRuntimeDependencies(t *testing.T) {
	wf := readCriticalPathWorkflow(t, advisoryProbesWorkflowFile)

	for _, jobName := range []string{
		"contract-radar-bd-head",
	} {
		job, ok := wf.Jobs[jobName]
		if !ok {
			t.Fatalf("%s has no %s job", advisoryProbesWorkflowFile, jobName)
		}
		for _, step := range job.Steps {
			if !strings.Contains(step.Uses, "setup-gascity-ubuntu") {
				continue
			}
			if step.With["install-claude-cli"] != "false" {
				t.Errorf("%s installs a live Claude CLI even though PR tests use controlled providers", jobName)
			}
		}
	}
}

func TestAcceptanceJobsUseOnlyTheirHermeticProviderSetup(t *testing.T) {
	probes := readCriticalPathWorkflow(t, advisoryProbesWorkflowFile)

	// The prev/current bd contract cells run under Bazel
	// (scripts/bd_contract_pins_test.go); the advisory bd main HEAD radar is
	// the one contract job left in a workflow, advisory-probes.yml.
	providerSetupMarker := map[string]string{
		"contract-radar-bd-head": "go -C \"$src\" build",
	}
	for _, jobName := range []string{"contract-radar-bd-head"} {
		job, ok := probes.Jobs[jobName]
		if !ok {
			t.Fatalf("%s has no %s job", advisoryProbesWorkflowFile, jobName)
		}
		var hasSetupGo bool
		providerSetupIndex := -1
		acceptanceIndex := -1
		for i, step := range job.Steps {
			if strings.Contains(step.Uses, "setup-gascity-ubuntu") {
				t.Errorf("%s uses full-stack setup even though Tier A selects file, subprocess, and skipped-Dolt providers", jobName)
			}
			if strings.Contains(step.Uses, "actions/setup-go") {
				hasSetupGo = true
			}
			if strings.Contains(step.Run, providerSetupMarker[jobName]) {
				providerSetupIndex = i
			}
			if strings.Contains(step.Run, "make test-bd-cli-contract") {
				acceptanceIndex = i
			}
			if strings.TrimSpace(step.Run) == "make test-acceptance-go" {
				t.Errorf("%s step %q repeats broad Tier A instead of the focused bd contract", jobName, step.Name)
			}
		}
		if !hasSetupGo {
			t.Errorf("%s must install the pinned Go toolchain", jobName)
		}
		if providerSetupIndex < 0 {
			t.Errorf("%s does not prepare its bd contract provider", jobName)
		}
		if acceptanceIndex < 0 {
			t.Errorf("%s does not run the Tier A acceptance contract", jobName)
		} else if providerSetupIndex > acceptanceIndex {
			t.Errorf("%s prepares bd at step %d after acceptance at step %d, allowing contract tests to skip", jobName, providerSetupIndex, acceptanceIndex)
		}
	}

	// Tier A runs under Bazel only: bazel.yml's acceptance lane
	// (//test/acceptance:acceptance_test and :acceptance_solo_tests) and its
	// untagged helpers in the unit lane.
	for _, file := range []string{"ci.yml", advisoryProbesWorkflowFile} {
		for jobName, job := range readCriticalPathWorkflow(t, file).Jobs {
			for _, step := range job.Steps {
				if strings.Contains(step.Run, "test-acceptance") {
					t.Errorf("%s %s step %q runs %q; Tier A is bazel.yml's acceptance lane", file, jobName, step.Name, strings.TrimSpace(step.Run))
				}
			}
		}
	}
}

func TestAcceptanceTargetsSeparateTierAFromExternalBdContracts(t *testing.T) {
	root := repoRoot(t)
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	makeText := string(makefile)
	if !strings.Contains(makeText, "test-bd-cli-contract:") {
		t.Fatal("Makefile has no focused test-bd-cli-contract target")
	}
	wantTests := []string{"TestBdBasicCRUD", "TestBdDependencies", "TestBdDestructive", "TestBdWorkflow"}
	for _, testName := range wantTests {
		if !strings.Contains(makeText, testName) {
			t.Errorf("focused bd contract target does not name %s", testName)
		}
	}
	for _, marker := range []string{
		"command -v bd",
		"-tags acceptance_bd_contract",
		"-count=1",
		"-run '^(TestBdBasicCRUD|TestBdDependencies|TestBdDestructive|TestBdWorkflow)$$'",
		"./test/acceptance",
	} {
		if !strings.Contains(makeText, marker) {
			t.Errorf("focused bd contract target is missing %q", marker)
		}
	}

	contractTest, err := os.ReadFile(filepath.Join(root, "test", "acceptance", "beads_cli_contract_test.go"))
	if err != nil {
		t.Fatalf("read beads CLI contract test: %v", err)
	}
	firstLine, _, _ := strings.Cut(string(contractTest), "\n")
	if firstLine != "//go:build acceptance_bd_contract" {
		t.Fatalf("beads CLI contract build constraint = %q, want focused acceptance_bd_contract tag", firstLine)
	}
	matches := regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\)`).FindAllStringSubmatch(string(contractTest), -1)
	gotTests := make([]string, 0, len(matches))
	for _, match := range matches {
		gotTests = append(gotTests, match[1])
	}
	if !slices.Equal(gotTests, wantTests) {
		t.Fatalf("bd contract tests = %v, want focused manifest %v", gotTests, wantTests)
	}
}

func TestMacAcceptanceRetainsExternalBdContract(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "mac-regression.yml")
	job := wf.Jobs["mac-acceptance"]
	var runsTierA, runsBDContract bool
	for _, step := range job.Steps {
		runsTierA = runsTierA || strings.TrimSpace(step.Run) == "make test-acceptance-go"
		runsBDContract = runsBDContract || strings.TrimSpace(step.Run) == "make test-bd-cli-contract"
	}
	if !runsTierA {
		t.Error("Mac acceptance must retain hermetic Tier A")
	}
	if !runsBDContract {
		t.Error("Mac acceptance must retain the external bd CLI contract split from Tier A")
	}
}

// TestMacRegressionGateCentralizesTierRouting asserts the new centralized
// `gate` job (ga-hd99jq D1 / ga-n7ef4e): it always runs (no `if:`, so an
// all-skipped workflow run can no longer happen), computes one reason string
// plus the three tier booleans other jobs key off of, and mirrors
// review-formulas.yml's own paths-filter + decision-step shape.
func TestMacRegressionGateCentralizesTierRouting(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "mac-regression.yml")

	gate, ok := wf.Jobs["gate"]
	if !ok {
		t.Fatal("mac-regression workflow has no centralized gate job")
	}
	if !slices.Contains(gate.Needs, "runner-policy") {
		t.Errorf("gate needs = %v, want runner-policy", gate.Needs)
	}
	if strings.TrimSpace(gate.If) != "" {
		t.Errorf("gate if = %q, want no condition — the gate itself must always run so every tier job and the summary can read its outputs", strings.TrimSpace(gate.If))
	}
	const gateRunner = "${{ needs.runner-policy.outputs.runner_2vcpu }}"
	if gate.RunsOn != gateRunner {
		t.Errorf("gate runs-on = %q, want %q (routing decision is cheap, keep it off macOS runners)", gate.RunsOn, gateRunner)
	}

	wantOutputs := map[string]string{
		"run_smoke":           "${{ steps.gate.outputs.run_smoke }}",
		"run_full":            "${{ steps.gate.outputs.run_full }}",
		"run_review_formulas": "${{ steps.gate.outputs.run_review_formulas }}",
		"reason":              "${{ steps.gate.outputs.reason }}",
	}
	for name, want := range wantOutputs {
		if got := gate.Outputs[name]; got != want {
			t.Errorf("gate output %s = %q, want %q", name, got, want)
		}
	}

	var filterStep, decideStep, checkoutStep ciCriticalPathStep
	var hasFilter, hasDecide, hasCheckout bool
	for _, step := range gate.Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") {
			checkoutStep, hasCheckout = step, true
		}
		switch step.ID {
		case "filter":
			filterStep, hasFilter = step, true
		case "gate":
			decideStep, hasDecide = step, true
		}
	}
	if !hasCheckout {
		t.Fatal("gate job has no checkout step")
	}
	wantCheckoutWith := map[string]string{
		"repository":          "${{ inputs.head_repo || github.repository }}",
		"ref":                 "${{ inputs.head_sha || github.sha }}",
		"persist-credentials": "false",
	}
	for name, want := range wantCheckoutWith {
		if got := checkoutStep.With[name]; got != want {
			t.Errorf("gate checkout with.%s = %q, want %q (every other mac-regression job pins the same head ref/repo and disables credential persistence; the gate job must not be the odd one out)", name, got, want)
		}
	}
	if !hasFilter {
		t.Fatal("gate job has no paths-filter step (id: filter)")
	}
	if !strings.Contains(filterStep.Uses, "dorny/paths-filter") {
		t.Errorf("gate filter step uses = %q, want dorny/paths-filter (same tool review-formulas.yml uses)", filterStep.Uses)
	}
	// The filter's classification (docs-only or not) is pinned by
	// TestMacRegressionGateClassifiesDocsOnlyDiffs.
	if !hasDecide {
		t.Fatal("gate job has no routing-decision step (id: gate)")
	}

	wantDecideEnv := map[string]string{
		"EVENT_NAME":   "${{ github.event_name }}",
		"SUITE_INPUT":  "${{ inputs.suite }}",
		"PR_HEAD_REPO": "${{ github.event.pull_request.head.repo.full_name }}",
		"PR_DRAFT":     "${{ github.event.pull_request.draft }}",
		"NEEDS_LABEL":  "${{ contains(github.event.pull_request.labels.*.name, 'needs-mac') }}",
	}
	for name, want := range wantDecideEnv {
		if got := decideStep.Env[name]; got != want {
			t.Errorf("gate decision step env %s = %q, want %q", name, got, want)
		}
	}

	// Every trigger path the exit_contract enumerates must be handled so the
	// refactor preserves today's per-job run/skip outcome exactly.
	for _, marker := range []string{
		`"$EVENT_NAME" == "schedule"`,
		`run_smoke=true; run_full=true; run_review_formulas=true`,
		`"$EVENT_NAME" == "workflow_dispatch"`,
		`case "$SUITE_INPUT" in`,
		`needs-mac)`,
		`"$EVENT_NAME" == "pull_request"`,
		`"$PR_HEAD_REPO" != "${{ github.repository }}"`,
		`"$PR_DRAFT" == "true"`,
		`"$NEEDS_LABEL" == "true"`,
		`echo "run_smoke=$run_smoke"`,
		`echo "run_full=$run_full"`,
		`echo "run_review_formulas=$run_review_formulas"`,
		`echo "reason=$reason"`,
	} {
		if !strings.Contains(decideStep.Run, marker) {
			t.Errorf("gate decision step run script missing %q", marker)
		}
	}

	// An unrecognized (or default) $SUITE_INPUT on a manual dispatch must
	// still run the smoke tier, not silently run nothing — run_smoke must
	// be set unconditionally before the case statement, not only inside
	// specific case branches, so the catch-all `*)` arm inherits it too.
	const dispatchMarker = `"$EVENT_NAME" == "workflow_dispatch" ]]; then`
	dispatchIdx := strings.Index(decideStep.Run, dispatchMarker)
	if dispatchIdx < 0 {
		t.Fatal("gate decision step run script missing workflow_dispatch branch")
	}
	afterDispatch := decideStep.Run[dispatchIdx+len(dispatchMarker):]
	caseIdx := strings.Index(afterDispatch, `case "$SUITE_INPUT" in`)
	if caseIdx < 0 {
		t.Fatal("gate decision step run script missing case statement in workflow_dispatch branch")
	}
	if preCase := afterDispatch[:caseIdx]; !strings.Contains(preCase, "run_smoke=true") {
		t.Errorf("gate decision step workflow_dispatch branch does not set run_smoke=true before the case statement (preamble %q) — an unrecognized suite input must still default to the smoke tier", preCase)
	}
}

func TestMacQualityPreservesOwnerTimeout(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "mac-regression.yml")
	canonical := wf.Jobs["mac-quality"]
	if canonical.If != "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id == '255961667'" || canonical.TimeoutMinutes != "${{ github.repository_owner_id == '255961667' && 35 || 350 }}" {
		t.Fatalf("canonical quality routing or timeout changed: %+v", canonical)
	}
	var canonicalCache ciCriticalPathStep
	for _, step := range canonical.Steps {
		if step.Name == "Restore golangci-lint cache" {
			canonicalCache = step
		}
	}
	if canonicalCache.Uses != "actions/cache@0057852bfaa89a56745cba8c7296529d2fc39830" {
		t.Errorf("canonical cache action changed: %+v", canonicalCache)
	}
	forkA := wf.Jobs["mac-quality-fork-a"]
	if forkA.Outputs["lint_failed"] != "${{ steps.fork-lint.outputs.lint_failed }}" {
		t.Errorf("fork A Make failure marker is not exposed: %+v", forkA.Outputs)
	}
	for _, tc := range []struct{ job, flag string }{
		{"mac-quality-fork-a", "--enable-only=staticcheck,unused"},
		{"mac-quality-fork-b", "--disable=staticcheck,unused"},
	} {
		job := wf.Jobs[tc.job]
		if job.TimeoutMinutes != "350" {
			t.Errorf("%s timeout = %q", tc.job, job.TimeoutMinutes)
		}
		var lint, cache ciCriticalPathStep
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Name, "Fork lint ") {
				lint = step
			}
			if step.Name == "Restore golangci-lint cache (read only)" {
				cache = step
			}
		}
		if cache.Uses != "actions/cache/restore@0057852bfaa89a56745cba8c7296529d2fc39830" || cache.With["restore-keys"] != "" || cache.With["key"] != canonicalCache.With["key"] || cache.With["path"] != canonicalCache.With["path"] {
			t.Errorf("%s cache must be exact-key restore only: %+v", tc.job, cache)
		}
		if tc.job == "mac-quality-fork-a" && lint.ID != "fork-lint" {
			t.Errorf("fork A lint step id = %q", lint.ID)
		}
		command := "LINT_GOMEMLIMIT=4GiB GOMAXPROCS=1 make lint-golangci"
		if tc.job == "mac-quality-fork-b" {
			command = "LINT_GOMEMLIMIT=4GiB GOMAXPROCS=1 python3 .github/workflows/scripts/mac_quality_split.py"
		}
		if !strings.Contains(lint.Run, "GL_DEBUG=goanalysis") || !strings.Contains(lint.Run, "--concurrency=2 "+tc.flag) || !strings.Contains(lint.Run, command) {
			t.Errorf("%s lint command changed: %s", tc.job, lint.Run)
		}
	}
	b := wf.Jobs["mac-quality-fork-b"]
	const bIf = "${{ always() && !cancelled() && needs.runner-policy.result == 'success' && needs.gate.result == 'success' && needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id != '255961667' && (needs.mac-quality-fork-a.result == 'success' || (needs.mac-quality-fork-a.result == 'failure' && needs.mac-quality-fork-a.outputs.lint_failed == 'true')) }}" //nolint:misspell // GitHub Actions spells the function cancelled().
	if !slices.Contains(b.Needs, "mac-quality-fork-a") || b.If != bIf {
		t.Errorf("fork B admission changed: %+v", b)
	}
	post := wf.Jobs["mac-quality-fork-post"]
	var postCache ciCriticalPathStep
	for _, step := range post.Steps {
		if step.Name == "Restore golangci-lint cache (read only)" {
			postCache = step
		}
	}
	if postCache.Uses != "actions/cache/restore@0057852bfaa89a56745cba8c7296529d2fc39830" || postCache.With["key"] != canonicalCache.With["key"] || postCache.With["path"] != canonicalCache.With["path"] || postCache.With["restore-keys"] != "" {
		t.Errorf("fork post cache changed: %+v", postCache)
	}
	postCommands := map[string]bool{"make fmt-check": false, "make vet-go": false, "make check-docs-go": false}
	for _, step := range post.Steps {
		if _, ok := postCommands[strings.TrimSpace(step.Run)]; ok {
			postCommands[strings.TrimSpace(step.Run)] = true
		}
	}
	for command, found := range postCommands {
		if !found {
			t.Errorf("fork post missing %s", command)
		}
	}
	if post.TimeoutMinutes != "350" || !slices.Contains(post.Needs, "mac-quality-fork-a") || !slices.Contains(post.Needs, "mac-quality-fork-b") || !strings.Contains(post.If, "needs.mac-quality-fork-a.result == 'success'") || !strings.Contains(post.If, "needs.mac-quality-fork-b.result == 'success'") {
		t.Errorf("fork post gate changed: %+v", post)
	}
}

// TestMacQualityForkLintPasses exercises each physical job's command and
// keeps actual nonzero exit statuses rather than converting them to success.
func TestMacQualityForkLintPasses(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "mac-regression.yml")
	for _, tc := range []struct {
		name, job, flag, rc string
		want                int
	}{
		{"canonical", "mac-quality", "", "0", 0},
		{"A success", "mac-quality-fork-a", "--enable-only=staticcheck,unused", "0", 0},
		{"A failure", "mac-quality-fork-a", "--enable-only=staticcheck,unused", "7", 7},
		{"A timeout", "mac-quality-fork-a", "--enable-only=staticcheck,unused", "124", 124},
		{"A sampler failure", "mac-quality-fork-a", "--enable-only=staticcheck,unused", "0", 7},
		{"B success", "mac-quality-fork-b", "--disable=staticcheck,unused", "0", 0},
		{"B comment and setting change", "mac-quality-fork-b", "--disable=staticcheck,unused", "0", 0},
		{"B added linter", "mac-quality-fork-b", "--disable=staticcheck,unused", "0", 0},
		{"B quoted formatter refused", "mac-quality-fork-b", "--disable=staticcheck,unused", "0", 1},
		{"B failure", "mac-quality-fork-b", "--disable=staticcheck,unused", "9", 9},
		{"B killed", "mac-quality-fork-b", "--disable=staticcheck,unused", "137", 137},
		{"B second failure", "mac-quality-fork-b", "--disable=staticcheck,unused", "0,9", 9},
		{"B both failures", "mac-quality-fork-b", "--disable=staticcheck,unused", "7,9", 7},
		{"B signal", "mac-quality-fork-b", "--disable=staticcheck,unused", "signal,0", 137},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var script string
			for _, step := range wf.Jobs[tc.job].Steps {
				if (tc.job == "mac-quality" && step.Name == "Lint") || strings.HasPrefix(step.Name, "Fork lint ") {
					script = step.Run
				}
			}
			if script == "" {
				t.Fatal("missing lint command")
			}
			f := newGoTestShardFixture(t)
			dir := filepath.Join(f.tmpDir, "repo with spaces")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			sampler := filepath.Join(dir, ".github", "workflows", "scripts")
			if err := os.MkdirAll(sampler, 0o755); err != nil {
				t.Fatal(err)
			}
			samplerScript := "mac_process_sampler_start() { :; }\n"
			if tc.name == "A sampler failure" {
				samplerScript = "mac_process_sampler_start() { return 7; }\n"
			}
			if err := os.WriteFile(filepath.Join(sampler, "mac_process_sampler.sh"), []byte(samplerScript), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.job == "mac-quality-fork-b" {
				for _, name := range []string{".golangci.yml", ".github/workflows/scripts/mac_quality_split.py"} {
					data, err := os.ReadFile(filepath.Join(repoRoot(t), name))
					if err != nil {
						t.Fatal(err)
					}
					if tc.name == "B comment and setting change" && name == ".golangci.yml" {
						data = []byte(strings.ReplaceAll(string(data), "# The default linters (errcheck, govet, ineffassign, staticcheck, unused)", "# Revised selector explanation"))
						data = []byte(strings.ReplaceAll(string(data), "locale: US", "locale: UK"))
					}
					if name == ".golangci.yml" && tc.name == "B added linter" {
						data = []byte(strings.Replace(string(data), "    - unparam\n", "    - unparam\n    - asciicheck\n", 1))
					}
					if name == ".golangci.yml" && tc.name == "B quoted formatter refused" {
						data = []byte(strings.Replace(string(data), "    - goimports\n", "    - goimports\n    - \"gofmt\"\n", 1))
					}
					if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			fake := `#!/bin/sh
printf '%s|%s|%s|%s|%s\n' "$*" "$LINT_FLAGS" "$GL_DEBUG" "$LINT_GOMEMLIMIT" "$GOMAXPROCS" >> "$CAPTURE"
if [ "$CHECK_EXTRA" = 1 ]; then
  cfg=${LINT_FLAGS##*--config=}
  case "$cfg" in
    .golangci-mac-rest-*) grep -q '^    - asciicheck$' "$cfg" || exit 80 ;;
    .golangci-mac-goimports-*) ! grep -q '^    - asciicheck$' "$cfg" || exit 81 ;;
  esac
fi
case "$LINT_FLAGS" in
  *--config=.golangci-mac-rest-*) rc=${FAKE_RC%%,*} ;;
  *--config=.golangci-mac-goimports-*) rc=${FAKE_RC##*,} ;;
  *) rc=$FAKE_RC ;;
esac
[ "$rc" = signal ] && kill -9 $$
exit "$rc"
`
			if err := os.WriteFile(filepath.Join(f.binDir, "make"), []byte(fake), 0o700); err != nil {
				t.Fatal(err)
			}
			capture := filepath.Join(dir, "lint-calls")
			output := filepath.Join(dir, "github-output")
			env := map[string]string{"PATH": f.binDir + ":" + os.Getenv("PATH"), "CAPTURE": capture, "LINT_FLAGS": "--verbose", "FAKE_RC": tc.rc, "GITHUB_OUTPUT": output, "FORK_LINT": "false", "GL_DEBUG": "", "LINT_GOMEMLIMIT": "", "GOMAXPROCS": ""}
			if tc.name == "B added linter" {
				env["CHECK_EXTRA"] = "1"
			}
			out, err := runWorkflowStepScript(t, dir, script, env)
			if got := exitCode(err); got != tc.want {
				t.Fatalf("exit %d want %d: %s", got, tc.want, out)
			}
			marker, markerErr := os.ReadFile(output)
			if markerErr != nil && !os.IsNotExist(markerErr) {
				t.Fatal(markerErr)
			}
			wantMarker := ""
			if tc.job == "mac-quality-fork-a" && tc.rc != "0" {
				wantMarker = "lint_failed=true\n"
			}
			if string(marker) != wantMarker {
				t.Errorf("failure marker %q, want %q", marker, wantMarker)
			}
			if tc.name == "A sampler failure" || tc.name == "B quoted formatter refused" {
				if _, err := os.Stat(capture); !os.IsNotExist(err) {
					t.Fatalf("Make unexpectedly invoked or capture unreadable: %v", err)
				}
				return
			}
			data, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			want := "lint-golangci|--verbose --concurrency=2 " + tc.flag + "|goanalysis|4GiB|1"
			if tc.job == "mac-quality" {
				want = "lint-golangci|--verbose|||"
			}
			if tc.job == "mac-quality-fork-b" {
				lines := strings.Split(strings.TrimSpace(string(data)), "\n")
				if len(lines) != 2 {
					t.Fatalf("expected both lint calls: %q", data)
				}
				for i, prefix := range []string{"rest", "goimports"} {
					extra := ""
					if prefix == "rest" {
						extra = " --disable=errcheck"
					}
					pattern := `^lint-golangci\|--verbose --concurrency=2 --disable=staticcheck,unused` + extra + ` --config=\.golangci-mac-` + prefix + `-[^/ ]+\.yml\|goanalysis\|4GiB\|1$`
					if ok, err := regexp.MatchString(pattern, lines[i]); err != nil || !ok {
						t.Errorf("unexpected call %q: %v", lines[i], err)
					}
				}
				return
			}
			if got := strings.TrimSpace(string(data)); got != want {
				t.Errorf("command %q want %q", got, want)
			}
		})
	}
}

func TestMacProcessPreservesShardBudget(t *testing.T) {
	job := readCriticalPathWorkflow(t, "mac-regression.yml").Jobs["mac-cmd-gc-process"]
	const want = "${{ (inputs.go_test_count || '1') != '1' && 90 || github.repository_owner_id != '255961667' && 180 || 20 }}"
	if job.TimeoutMinutes != want {
		t.Errorf("process timeout = %q, want %q", job.TimeoutMinutes, want)
	}
	if !slices.Equal(job.Strategy.Matrix.Shard, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}) {
		t.Errorf("process shards = %v, want all twelve", job.Strategy.Matrix.Shard)
	}
	found := false
	for _, step := range job.Steps {
		if strings.Contains(step.Run, "make test-cmd-gc-process-shard") {
			found = strings.Contains(step.Run, "timeout=20m") && strings.Contains(step.Run, "timeout=80m") && strings.Contains(step.Run, "CMD_GC_PROCESS_TOTAL=12") && strings.Contains(step.Run, "CMD_GC_PROCESS_COUNT=")
		}
	}
	if !found {
		t.Error("process shard lost its count or 20m/80m inner timeout")
	}
}

func TestBazelForkLocalUnitTimeoutScope(t *testing.T) {
	var wf struct {
		Jobs map[string]struct {
			TimeoutMinutes string `yaml:"timeout-minutes"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readFile(t, repoRoot(t), ".github/workflows/bazel.yml")), &wf); err != nil {
		t.Fatal(err)
	}
	job, ok := wf.Jobs["lane"]
	if !ok {
		t.Fatal("Bazel lane job is missing")
	}
	const want = "${{ github.repository_owner_id != '255961667' && needs.rbe.outputs.mode == 'local' && matrix.lane == 'unit' && 195 || 90 }}"
	if job.TimeoutMinutes != want {
		t.Errorf("Bazel lane timeout = %q, want %q", job.TimeoutMinutes, want)
	}
}

// TestMacRegressionTierJobsGateOnCentralizedOutputs asserts every tier job
// collapses its duplicated multi-line if: into a single check against the
// gate job's own output (ga-hd99jq D1) — a refactor of how the decision is
// computed, not a change to which jobs run when.
func TestMacRegressionTierJobsGateOnCentralizedOutputs(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "mac-regression.yml")

	tests := []struct {
		job    string
		wantIf string
	}{
		{"mac-quality", "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id == '255961667'"},
		{"mac-quality-fork-a", "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id != '255961667'"},
		{"mac-unit", "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id == '255961667'"},
		{"mac-unit-plan", "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id != '255961667'"},
		{"mac-unit-fork", "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id != '255961667' && needs.mac-unit-plan.result == 'success'"},
		{"mac-cmd-gc-process", "needs.gate.outputs.run_smoke == 'true'"},
		{"mac-acceptance", "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id == '255961667'"},
		{"mac-acceptance-plan", "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id != '255961667'"},
		{"mac-acceptance-fork", "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id != '255961667' && needs.mac-acceptance-plan.result == 'success'"},
		{"mac-acceptance-contracts", "needs.gate.outputs.run_smoke == 'true' && github.repository_owner_id != '255961667'"},
		{"mac-cover", "needs.gate.outputs.run_full == 'true'"},
		{"mac-integration-packages", "needs.gate.outputs.run_full == 'true'"},
		{"mac-integration-bdstore", "needs.gate.outputs.run_full == 'true'"},
		{"mac-integration-rest", "needs.gate.outputs.run_full == 'true'"},
		{"mac-integration-review-formulas", "needs.gate.outputs.run_review_formulas == 'true'"},
	}
	fork := wf.Jobs["mac-acceptance-fork"]
	if !slices.Contains(fork.Needs, "mac-acceptance-plan") || fork.Strategy.Matrix.Expression != "${{ fromJSON(needs.mac-acceptance-plan.outputs.matrix) }}" {
		t.Errorf("fork matrix must come from the required inventory job: needs=%v matrix=%q", fork.Needs, fork.Strategy.Matrix.Expression)
	}
	unitPlan := wf.Jobs["mac-unit-plan"]
	unitFork := wf.Jobs["mac-unit-fork"]
	if !slices.Contains(unitFork.Needs, "mac-unit-plan") || unitFork.Strategy.Matrix.Expression != "${{ fromJSON(needs.mac-unit-plan.outputs.matrix) }}" || unitPlan.Outputs["matrix"] != "${{ steps.plan.outputs.matrix }}" {
		t.Error("fork unit matrix must come from the required catalog job's plan step")
	}
	unitProducer := false
	for _, step := range unitPlan.Steps {
		if step.ID == "plan" && strings.Contains(step.Run, "go list ./...") && strings.Contains(step.Run, "mac_unit_plan.py") && strings.Contains(step.Run, `echo "matrix=$matrix" >> "$GITHUB_OUTPUT"`) {
			unitProducer = true
		}
	}
	if !unitProducer {
		t.Error("fork unit catalog must generate and publish the consumed matrix")
	}
	plan, ok := wf.Jobs["mac-acceptance-plan"]
	if !ok || plan.Outputs["matrix"] != "${{ steps.plan.outputs.matrix }}" {
		t.Fatalf("inventory output must expose plan step matrix: %+v", plan.Outputs)
	}
	producer := false
	for _, step := range plan.Steps {
		if step.ID == "plan" && strings.Contains(step.Run, "mac_acceptance_plan.py") && strings.Contains(step.Run, `echo "matrix=$matrix" >> "$GITHUB_OUTPUT"`) {
			producer = true
		}
	}
	if !producer {
		t.Error("inventory plan must generate and publish the consumed matrix")
	}
	for _, tt := range tests {
		t.Run(tt.job, func(t *testing.T) {
			job, ok := wf.Jobs[tt.job]
			if !ok {
				t.Fatalf("mac-regression workflow has no %s job", tt.job)
			}
			if !slices.Contains(job.Needs, "gate") {
				t.Errorf("%s needs = %v, want gate", tt.job, job.Needs)
			}
			if got := strings.TrimSpace(job.If); got != tt.wantIf {
				t.Errorf("%s if = %q, want exactly %q (single gate-output check, not a duplicated inline expression)", tt.job, got, tt.wantIf)
			}
		})
	}
}

// TestMacRegressionSummaryAlwaysRunsAndReadsGateResult is the core
// signal-integrity fix (ga-wecoe1, ga-hd99jq F1/F2): the summary job must
// never itself be skipped, or an all-skipped run reports green. Its if:
// becomes bare always(), and it must read the gate job's own result/outputs
// rather than re-evaluating the trigger — the fleet's D5 rule.
func TestMacRegressionSummaryAlwaysRunsAndReadsGateResult(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "mac-regression.yml")
	job, ok := wf.Jobs["mac-regression-summary"]
	if !ok {
		t.Fatal("mac-regression workflow has no mac-regression-summary job")
	}

	if got := strings.TrimSpace(job.If); got != "always()" {
		t.Errorf("mac-regression-summary if = %q, want bare always() so the summary itself is never skipped (D5: an all-skipped run must not report green)", got)
	}
	if !slices.Contains(job.Needs, "gate") {
		t.Errorf("mac-regression-summary needs = %v, want gate", job.Needs)
	}

	var summarize ciCriticalPathStep
	var found bool
	for _, step := range job.Steps {
		if step.Name == "Summarize" {
			summarize, found = step, true
		}
	}
	if !found {
		t.Fatal("mac-regression-summary has no Summarize step")
	}

	wantEnv := map[string]string{
		"GATE_RESULT": "${{ needs.gate.result }}",
		"RUN_SMOKE":   "${{ needs.gate.outputs.run_smoke }}",
		"REASON":      "${{ needs.gate.outputs.reason }}",
	}
	for name, want := range wantEnv {
		if got := summarize.Env[name]; got != want {
			t.Errorf("Summarize env %s = %q, want %q", name, got, want)
		}
	}

	for _, marker := range []string{
		`"${GATE_RESULT}" != "success"`,
		`"${RUN_SMOKE}" != "true"`,
		`Mac Regression: not requested`,
	} {
		if !strings.Contains(summarize.Run, marker) {
			t.Errorf("Summarize run script missing %q (gate-failed / not-requested branch from the exit_contract)", marker)
		}
	}
}

// TestMacRegressionHeaderCommentDescribesCentralizedGate asserts the file
// header (originally documenting "each job copies the expression; keep them
// in sync") is updated to describe the centralized-gate shape that removes
// that exact duplication.
func TestMacRegressionHeaderCommentDescribesCentralizedGate(t *testing.T) {
	path := filepath.Join(repoRoot(t), ".github", "workflows", "mac-regression.yml")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	content := string(body)
	if strings.Contains(content, "each job copies the") {
		t.Error("mac-regression.yml header comment still describes the old per-job duplicated if: expression — update it to describe the centralized gate job")
	}
	if !strings.Contains(content, "gate") {
		t.Error("mac-regression.yml header comment should describe the centralized gate job")
	}
}

// TestLintAndVetRunAsNogoInBazel pins where lint and vet gate: nogo
// (//tools/nogo) validates every Go compile in bazel.yml's lanes, so no ci.yml
// or advisory-probes.yml job runs golangci-lint or go vet a second time.
func TestLintAndVetRunAsNogoInBazel(t *testing.T) {
	for _, file := range []string{"ci.yml", advisoryProbesWorkflowFile} {
		for jobName, job := range readCriticalPathWorkflow(t, file).Jobs {
			for _, step := range job.Steps {
				run := step.Run
				for _, legacy := range []string{"make lint", "make vet", "golangci-lint", "go vet"} {
					if strings.Contains(run, legacy) {
						t.Errorf("%s %s step %q runs %q; lint and vet are nogo in the Bazel build", file, jobName, step.Name, legacy)
					}
				}
			}
		}
	}

	module, err := os.ReadFile(filepath.Join(repoRoot(t), "MODULE.bazel"))
	if err != nil {
		t.Fatalf("read MODULE.bazel: %v", err)
	}
	if !strings.Contains(string(module), "go_sdk.nogo(") || !strings.Contains(string(module), `nogo = "//tools/nogo"`) {
		t.Error(`MODULE.bazel must register //tools/nogo with go_sdk.nogo; without it lint and vet gate nowhere`)
	}
}

// TestCheckAndCIRequiredFanInTheGatingJobs: the main ruleset requires
// "Check" and branch protection (and the hotfix/release ruleset) "CI /
// required". With every suite under Bazel, both fan in exactly the jobs
// rbe-west cannot run, allowing only the path-gated ones to skip.
func TestCheckAndCIRequiredFanInTheGatingJobs(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "ci.yml")
	gating := []string{"runner-policy", "changes", "beads-origin", "credential-provider-windows", "pack-gate", "windows-lane", "windows-lane-test"}
	for jobName, want := range map[string]struct {
		name  string
		needs []string
	}{
		"check":       {"Check", gating},
		"ci-required": {"CI / required", append([]string{"check"}, gating...)},
	} {
		job, ok := wf.Jobs[jobName]
		if !ok {
			t.Errorf("ci.yml has no %s job", jobName)
			continue
		}
		if job.Name != want.name {
			t.Errorf("ci.yml %s name = %q, want the required check name %q", jobName, job.Name, want.name)
		}
		if got, wantNeeds := slices.Sorted(slices.Values(job.Needs)), slices.Sorted(slices.Values(want.needs)); !slices.Equal(got, wantNeeds) {
			t.Errorf("ci.yml %s needs = %v, want %v", jobName, got, wantNeeds)
		}
		if job.If != "${{ always() }}" {
			t.Errorf("ci.yml %s if = %q, want ${{ always() }} so a failed or skipped dependency is evaluated, never skipped into a pass", jobName, job.If)
		}
		var allowsPathGatedSkips bool
		for _, step := range job.Steps {
			if strings.Contains(step.Run, `allow_skipped = {"credential-provider-windows", "pack-gate"}`) {
				allowsPathGatedSkips = true
			}
		}
		if !allowsPathGatedSkips {
			t.Errorf("ci.yml %s must allow exactly the path-gated credential-provider-windows and pack-gate to skip", jobName)
		}
	}
}

// TestCIWorkflowRunsNoBazelCoveredSuite: every build and test of this tree
// runs under Bazel (bazel.yml's lanes, bazel-nightly.yml). ci.yml keeps
// only the gating jobs rbe-west cannot run -- the Windows credential-provider
// tests (no Windows workers), the Windows lane's cross-compiles and native
// tests, and the pack gate's live registry checks --
// plus routing and the two required fan-ins; advisory-probes.yml holds the
// advisory live probes of upstream HEADs and their routing. A new job in
// either needs a reason it cannot be a Bazel target.
func TestCIWorkflowRunsNoBazelCoveredSuite(t *testing.T) {
	for file, want := range map[string][]string{
		"ci.yml": {
			"runner-policy", "changes", // routing
			"beads-origin",                // live tagged module provenance, not a hermetic Bazel action
			"credential-provider-windows", // no Windows workers
			"pack-gate",                   // live registry and pin provenance
			"windows-lane",                // GOOS=windows/darwin cross-compiles; rbe-west builds Linux only
			"windows-lane-test",           // no Windows workers
			"check", "ci-required",        // required fan-ins
		},
		advisoryProbesWorkflowFile: {
			"route",                              // routing
			"contract-radar-bd-head", "mcp-mail", // advisory live upstream probes
		},
	} {
		wf := readCriticalPathWorkflow(t, file)
		got := slices.Sorted(maps.Keys(wf.Jobs))
		if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Errorf("%s jobs = %v, want %v", file, got, slices.Sorted(slices.Values(want)))
		}
		for jobName, job := range wf.Jobs {
			for _, step := range job.Steps {
				for _, covered := range []string{
					"test-acceptance",        // bazel.yml acceptance lane
					"test-cover",             // bazel-nightly.yml coverage -> Codecov
					"test-integration-shard", // integration-packages/-smoke lanes, nightly integration
					"openapi-breaking",       // //cmd/openapi-breaking:openapi-breaking_test
					"goreleaser",             // //:goreleaser_check_test
				} {
					if strings.Contains(step.Run, covered) || strings.Contains(step.Uses, covered) {
						t.Errorf("%s %s step %q runs %q, which Bazel covers", file, jobName, step.Name, covered)
					}
				}
			}
		}
	}
	ci := readCriticalPathWorkflow(t, "ci.yml")
	for _, job := range []string{"credential-provider-windows", "windows-lane-test"} {
		if runner := ci.Jobs[job].RunsOn; runner != "${{ needs.runner-policy.outputs.runner_windows }}" {
			t.Errorf("%s runs-on = %q, want runner_policy.py's Blacksmith Windows runner", job, runner)
		}
	}
}

func (n *ciCriticalPathNeeds) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		*n = []string{node.Value}
		return nil
	}
	var values []string
	if err := node.Decode(&values); err != nil {
		return err
	}
	*n = values
	return nil
}

func (m *ciCriticalPathJobMatrix) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		if node.Value != "${{ fromJSON(needs.mac-acceptance-plan.outputs.matrix) }}" && node.Value != "${{ fromJSON(needs.mac-unit-plan.outputs.matrix) }}" && node.Value != "${{ fromJSON(needs.gate.outputs.test_matrix) }}" {
			return errors.New("unsupported scalar matrix expression")
		}
		m.Expression = node.Value
		return nil
	}
	type plainMatrix ciCriticalPathJobMatrix
	var decoded plainMatrix
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*m = ciCriticalPathJobMatrix(decoded)
	for i := 0; i+1 < len(node.Content); i += 2 {
		m.Keys = append(m.Keys, node.Content[i].Value)
	}
	return nil
}

func TestMacAcceptanceMatrixDecodesDynamicAndStatic(t *testing.T) {
	var dynamic ciCriticalPathJobMatrix
	if err := yaml.Unmarshal([]byte(`"${{ fromJSON(needs.mac-acceptance-plan.outputs.matrix) }}"`), &dynamic); err != nil || dynamic.Expression != "${{ fromJSON(needs.mac-acceptance-plan.outputs.matrix) }}" {
		t.Fatalf("dynamic matrix decode: %+v, %v", dynamic, err)
	}
	for _, scalar := range []string{`"arbitrary"`, `"${{ fromJSON(needs.mac-acceptance-plan.outputs.matrix) }"`, `"${{ fromJSON(needs.other.outputs.matrix) }}"`} {
		var invalid ciCriticalPathJobMatrix
		if err := yaml.Unmarshal([]byte(scalar), &invalid); err == nil {
			t.Errorf("unsupported scalar matrix %s was accepted", scalar)
		}
	}
	var static ciCriticalPathJobMatrix
	if err := yaml.Unmarshal([]byte("shard: [1, 2]\n"), &static); err != nil || static.Expression != "" || !slices.Equal(static.Shard, []int{1, 2}) || !slices.Equal(static.Keys, []string{"shard"}) {
		t.Fatalf("static matrix decode: %+v, %v", static, err)
	}
}

func TestForkVerifyRunsOnlyInForks(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "fork-verify.yml")
	job, ok := wf.Jobs["verify"]
	if !ok {
		t.Fatal("fork-verify workflow has no verify job")
	}

	const want = "${{ github.repository != 'gastownhall/gascity' }}"
	if strings.TrimSpace(job.If) != want {
		t.Fatalf("fork verify job condition = %q, want %q so canonical PRs do not duplicate CI", job.If, want)
	}
}

func TestPackGateAddsOnlyParallelPackCoverage(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "ci.yml")
	job, ok := wf.Jobs["pack-gate"]
	if !ok {
		t.Fatal("CI workflow has no pack-gate job")
	}

	for _, need := range []string{"runner-policy", "changes"} {
		if !slices.Contains(job.Needs, need) {
			t.Errorf("pack-gate needs = %v, want routing dependency %q", job.Needs, need)
		}
	}
	if slices.Contains(job.Needs, "check") {
		t.Errorf("pack-gate needs = %v: pack checks must run alongside preflight, not after it", job.Needs)
	}

	var checksBundledPin, smokesLiveRegistry bool
	for _, step := range job.Steps {
		if strings.Contains(step.Uses, "setup-gascity-ubuntu") {
			t.Errorf("pack-gate uses full-stack setup %q for Go-only focused checks", step.Uses)
		}
		if strings.Contains(step.Run, "make test-acceptance-go") {
			t.Errorf("pack-gate step %q repeats the required preflight acceptance suite", step.Name)
		}
		if strings.Contains(step.Run, "make install-tools") {
			t.Errorf("pack-gate step %q installs tools unused by its focused checks", step.Name)
		}
		if strings.Contains(step.Run, "update-bundled-gastown-pack --check") {
			checksBundledPin = true
		}
		if strings.Contains(step.Run, "make test-pack-registry-live") {
			smokesLiveRegistry = true
		}
	}
	if !checksBundledPin {
		t.Error("pack-gate must retain the bundled-pack provenance check")
	}
	if !smokesLiveRegistry {
		t.Error("pack-gate must retain the live registry/materialization smoke test")
	}
}

func TestGoReleaserOutputCannotDirtyReleaseBuilds(t *testing.T) {
	gitignorePath := filepath.Join(repoRoot(t), ".gitignore")
	body, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("read %s: %v", gitignorePath, err)
	}

	var ignoresRootDist bool
	for _, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) == "/dist/" {
			ignoresRootDist = true
			break
		}
	}
	if !ignoresRootDist {
		t.Fatal("root .gitignore must contain anchored /dist/ so GoReleaser metadata cannot set vcs.modified=true")
	}
}

func TestReleasePipelinesVerifyExactBinaryMetadata(t *testing.T) {
	tests := []struct {
		name               string
		workflow           string
		job                string
		wantCommitResolver string
		wantVersionArg     string
	}{
		{
			name:               "release",
			workflow:           "release.yml",
			job:                "release",
			wantCommitResolver: `git rev-parse "${GITHUB_REF_NAME}^{commit}"`,
			wantVersionArg:     `"${GITHUB_REF_NAME#v}"`,
		},
		{
			name:               "rc gate snapshot",
			workflow:           "rc-gate.yml",
			job:                "ubuntu_goreleaser_snapshot",
			wantCommitResolver: "git rev-parse HEAD",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wf := readCriticalPathWorkflow(t, tt.workflow)
			job, ok := wf.Jobs[tt.job]
			if !ok {
				t.Fatalf("workflow %s has no %s job", tt.workflow, tt.job)
			}

			goreleaserIndex := -1
			ignoreCheckIndex := -1
			metadataCheckIndex := -1
			var metadataCheck ciCriticalPathStep
			for i, step := range job.Steps {
				if strings.HasPrefix(step.Uses, "goreleaser/goreleaser-action@") {
					goreleaserIndex = i
				}
				if strings.Contains(step.Run, "make check-release-dist-ignore") {
					ignoreCheckIndex = i
				}
				if step.Name == "Verify release binary metadata" {
					metadataCheckIndex = i
					metadataCheck = step
				}
			}

			if goreleaserIndex < 0 {
				t.Fatal("GoReleaser step not found")
			}
			if ignoreCheckIndex < 0 || ignoreCheckIndex >= goreleaserIndex {
				t.Fatalf("release-output ignore check index = %d, want before GoReleaser index %d", ignoreCheckIndex, goreleaserIndex)
			}
			if metadataCheckIndex <= goreleaserIndex {
				t.Fatalf("binary metadata check index = %d, want after GoReleaser index %d", metadataCheckIndex, goreleaserIndex)
			}
			if metadataCheck.ContinueOnError {
				t.Fatal("binary metadata verification must block release progression")
			}
			if !strings.Contains(metadataCheck.Run, "scripts/verify-release-binary-metadata.sh") {
				t.Fatal("binary metadata verification must use the shared checker")
			}
			if !strings.Contains(metadataCheck.Run, tt.wantCommitResolver) {
				t.Errorf("binary metadata verification does not resolve the expected commit with %q", tt.wantCommitResolver)
			}
			if tt.wantVersionArg != "" && !strings.Contains(metadataCheck.Run, tt.wantVersionArg) {
				t.Errorf("binary metadata verification does not require release version %s", tt.wantVersionArg)
			}
			if want := goreleaserGCDistPath(t); !strings.Contains(metadataCheck.Run, want) {
				t.Errorf("binary metadata verification does not check %s, where GoReleaser writes the gc build", want)
			}
		})
	}
}

// goreleaserGCDistPath returns where GoReleaser writes the linux/amd64 gc
// binary. GoReleaser names a build's dist directory after its id (defaulting
// to the project name), so renaming the gc build id silently moves the binary
// out from under the release verifiers.
func goreleaserGCDistPath(t *testing.T) string {
	t.Helper()

	path := filepath.Join(repoRoot(t), ".goreleaser.yml")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cfg struct {
		ProjectName string `yaml:"project_name"`
		Builds      []struct {
			ID     string `yaml:"id"`
			Binary string `yaml:"binary"`
		} `yaml:"builds"`
	}
	if err := yaml.Unmarshal(body, &cfg); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	project := cfg.ProjectName
	if project == "" {
		project = "gascity"
	}
	for _, b := range cfg.Builds {
		if b.Binary != "gc" {
			continue
		}
		id := b.ID
		if id == "" {
			id = project
		}
		return "dist/" + id + "_linux_amd64_v1/gc"
	}
	t.Fatalf("%s has no build producing the gc binary", path)
	return ""
}

func readCriticalPathWorkflow(t *testing.T, name string) ciCriticalPathWorkflow {
	t.Helper()

	path := filepath.Join(repoRoot(t), ".github", "workflows", name)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	var wf ciCriticalPathWorkflow
	if err := yaml.Unmarshal(body, &wf); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return wf
}

// Fork main branches receive every upstream fast-forward, but they do not and
// should not carry the canonical repository's cross-repository dispatch token.
// Keep that expected fork run green while preserving a hard failure if the
// canonical publisher loses its secret or dispatch permission.
func TestNotifyImageRebuildsRunsOnlyInCanonicalRepository(t *testing.T) {
	wf := readCriticalPathWorkflow(t, "notify-image-build.yaml")
	notify, ok := wf.Jobs["notify"]
	if !ok {
		t.Fatal("notify-image-build workflow has no notify job")
	}
	if got, want := notify.If, "github.repository == 'gastownhall/gascity'"; got != want {
		t.Fatalf("notify job if = %q, want %q", got, want)
	}
}

// TestBazelForkUnitCommandScope exercises the actual workflow shell with fake
// commands, including the timeout exit statuses, without starting Bazel.
func TestBazelForkUnitCommandScope(t *testing.T) {
	wf := readMultiLaneWorkflow(t)
	var script, heap string
	for _, step := range wf.Jobs["lane"].Steps {
		if step.ID == "test" {
			script = step.Run
		}
		if step.Name == "Bazel client heap" {
			heap = step.Run
		}
	}
	if script == "" || heap == "" {
		t.Fatal("missing command or heap step")
	}
	cases := []struct {
		name, fork, mode, lane, bazelRC, timeoutRC string
		wrapped                                    bool
		want                                       int
	}{
		{"fork local unit", "true", "local", "unit", "0", "0", true, 0},
		{"bazel failure", "true", "local", "unit", "7", "0", true, 7},
		{"timeout", "true", "local", "unit", "0", "124", true, 124},
		{"kill", "true", "local", "unit", "0", "137", true, 137},
		{"canonical", "false", "local", "unit", "0", "0", false, 0},
		{"cache", "true", "cache", "unit", "0", "0", false, 0},
		{"other lane", "true", "local", "integration", "0", "0", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			capture := filepath.Join(dir, "capture")
			bin := filepath.Join(dir, "bin")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			fakeBazel := `#!/bin/sh
printf 'bazel %s\n' "$*" >> "$CAPTURE"
exit "$BAZEL_RC"
`
			fakeTimeout := `#!/bin/sh
printf 'timeout %s\n' "$*" >> "$CAPTURE"
if [ "$TIMEOUT_RC" != 0 ]; then exit "$TIMEOUT_RC"; fi
if [ "$1" = --signal=KILL ]; then shift 2; else shift 3; fi
exec "$@"
`
			for name, body := range map[string]string{"bazel": fakeBazel, "timeout": fakeTimeout} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			env := map[string]string{
				"PATH": bin + ":" + os.Getenv("PATH"), "CAPTURE": capture, "BAZEL_RC": tc.bazelRC,
				"TIMEOUT_RC": tc.timeoutRC, "FORK_REPO": tc.fork, "MODE": tc.mode, "LANE": tc.lane,
				"EVIDENCE_ONLY": "false", "CMD": "test --config=ci --keep_going //...", "RUNNER_TEMP": dir,
				"GITHUB_STEP_SUMMARY": filepath.Join(dir, "summary"),
			}
			output, err := runWorkflowStepScript(t, dir, script, env)
			rc := exitCode(err)
			if rc != tc.want {
				t.Errorf("exit %d want %d: %s", rc, tc.want, output)
			}
			data, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			if strings.Contains(text, "timeout --signal=INT --kill-after=30s 180m bazel ") != tc.wrapped {
				t.Errorf("wrapper mismatch: %q", text)
			}
			if tc.timeoutRC == "0" {
				for _, want := range []string{"test --config=ci --keep_going //...", "--profile=", "--build_event_json_file=", "--execution_log_compact_file=", "--experimental_build_event_upload_strategy=local"} {
					if !strings.Contains(text, want) {
						t.Errorf("missing %s: %s", want, text)
					}
				}
			}
			if tc.wrapped && !strings.Contains(text, "--jobs=1 --local_test_jobs=1") {
				t.Errorf("missing local limits: %s", text)
			}
			if !tc.wrapped && strings.Contains(text, "--jobs=1 --local_test_jobs=1") {
				t.Errorf("unexpected local limits: %s", text)
			}
			if tc.timeoutRC != "0" {
				return
			}
			if err := os.Remove(capture); err != nil {
				t.Fatal(err)
			}
			env["BAZEL_RC"] = "0"
			env["TIMEOUT_RC"] = "0"
			if out, err := runWorkflowStepScript(t, dir, heap, env); err != nil {
				t.Fatalf("heap: %v: %s", err, out)
			}
			data, err = os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			text = string(data)
			if strings.Contains(text, "timeout --signal=KILL 30s bazel --noblock_for_lock info ") != tc.wrapped {
				t.Errorf("heap scope mismatch: %s", text)
			}
			if tc.wrapped {
				env["TIMEOUT_RC"] = "124"
				if out, err := runWorkflowStepScript(t, dir, heap, env); err != nil {
					t.Errorf("heap timeout must remain advisory: %v: %s", err, out)
				}
			}
		})
	}
}
