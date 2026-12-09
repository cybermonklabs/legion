// Command bazel-shards plans what each build and test job of ci.yaml runs: ci.yaml's first job
// (changes) runs `plan`, which writes the shard plan, and each shard, browser and lint job runs
// `run`, which runs the configuration groups of its entry of that plan. The browser-report job
// runs `report-skips`, which counts the database skips of the shards' Go tests.
//
// Usage, from the root of the checkout, or through `bazel run`, which names the checkout
// ($BUILD_WORKSPACE_DIRECTORY) and the directory relative paths start from
// ($BUILD_WORKING_DIRECTORY):
//
//	bazel-shards plan --configurations <file> --workflow <file> --cold-seconds <file> --shards-x64 <n>
//	                  --shards-arm64 <n> --out <file> (--base <commit> | --no-base)
//	                  --registry-mode <head|merged-range> [--event-name <event>]
//	                  [--event-path <payload>] [--summary <file>]
//	                  [--dispatch-mode <mode>] [--requested-job <job>] [--replaces-plan <file>]
//	                  [--two-builds-previous <commit or tag>] [--github-output <file>]
//	                  [--root <checkout>] [--bazel <command>]
//	bazel-shards run --plan <file> --job <shard|browser|lint> --entry <name> --keep <dir>
//	                  --results <dir> --cache <dir> [--disk-cache <dir>] [--audit]
//	                  [--root <checkout>] [--bazel <command>]
//	                  (exits 1 where a group or its collection failed, else 3 where a target is
//	                  incomplete, else 0)
//	bazel-shards tagged-tests --tag <memory|multiprocess|serverchange|natslive|twobuild>
//	                  [--root <checkout>] <target or directory>...
//	bazel-shards report-skips --plan <file> --configurations <file> --workflow <file> --results <dir>
//	                  [--event-name <event>] [--dispatch-mode <mode>] [--requested-job <job>]
//	                  [--replaces-plan <file> --replaces-run <id> --source <id>=<dir>...]
//	                  [--root <checkout>]
//	bazel-shards browser-legs --configurations <file> --workflow <file>
//
// # plan
//
// plan reads the configuration file (.github/ci/configurations.json) and the workflow (--workflow),
// applies the run's policy and queries each configuration that keeps a pattern set.
// It writes the shard plan and each query's timing. A test configuration queries tests() of its
// targets. A build configuration queries the targets themselves, using the planned pattern sets
// whole, with their own subtractions. A target tagged manual is left out unless a pattern of its
// configuration names it, as bazel test and bazel build leave out a manual target a wildcard
// matches and run one a pattern names: so the compile-only targets, which `bazel build //...` and
// `bazel test //...` leave out, compile in the build configuration that names them, and a manual
// check runs in the configuration that names it and in none whose wildcard alone matches it. A
// configuration whose query gives no target fails the run, but in a request and the release
// comparison (below). The log names each configuration's planned pattern sets by their from.
//
// Run policy changes membership alone, never the flags or tagged filter of a target that remains
// requested: a tag's filter is read from all of its configuration's patterns, whichever sets the
// run plans. With --event-name=pull_request each pattern set of a source job held_back_suites
// names is omitted before querying, whatever labels the payload carries: no lane:<suffix>, full-ci
// or large-pr label enables one, and the log names for each omitted set the request of its source
// at the pull request's head that plans it. A pull_request_review must be a trusted approval of a
// non-draft large-pr (the existing large-pr-lanes.yaml gate); it requests every held-back suite.
// Neither event requests a pattern set that declares full_runs_only: no label or approval adds
// one, and none is a held-back suite's. Merge groups, schedules, dispatches of main and local plans
// with no event name request all targets, those of full_runs_only sets among them, and read no
// label. A source request, such as worker-image, plans that source's sets, including full_runs_only.
// A workflow_dispatch whose payload's input formal-models-deep is true (a JSON true or "true";
// another value but false, "false" or null is refused) requests none: such a run runs the formal models alone at
// the depth deep, in ci.yaml's formal-models-deep job, and its shard, browser and lint jobs skip.
// The event and payload are explicit flags: no changed path selects a target.
//
// A workflow_dispatch requires --dispatch-mode, the normalized mode the changes job's admission
// (.github/scripts/ci-request.sh) or replacement selector (.github/scripts/ci-replacement.sh)
// published, in lower case. Any other event, and a local plan with no event, refuse it,
// --requested-job and --replaces-plan, so a local plan reads no GitHub variable and keeps its full
// plan. Each refusal of a flag is before any query and writes no plan.
//
//	all          every target (a dispatch of main); --requested-job is refused.
//	request      only the pattern sets of the source job --requested-job names, a held-back one
//	             too, in each configuration that holds one; a job no pattern set's from names and
//	             --two-builds-previous are refused.
//	release      the release comparison: only the pattern sets of dispatch-two-builds and lint,
//	             with the previous build --two-builds-previous names, which it requires;
//	             --requested-job is refused.
//	replacement  the lost unit --requested-job names of the run whose plan --replaces-plan names,
//	             with its label files beside it as the shard-plan artifact holds them: for
//	             shard:<entry>, browser:<entry> or lint:<entry>, that plan with that entry alone,
//	             exactly as it was, and no query; for browser-report and priority-conflicts, that
//	             plan with no entry; for changes, which takes no --replaces-plan, every target. The
//	             replaced plan must be of this run's head, base and registry mode and hold the
//	             entry, or the replacement is refused (exit 1, no plan). --two-builds-previous is
//	             refused.
//	deep         no query and no entry: the empty plan of the head, base and registry mode.
//	             Off main --requested-job names formal-models; main names none and retains
//	             priority-conflicts and pr-title.
//	refused      no query, entry or ancillary work.
//
// In a request and the release comparison, a configuration whose planned sets give no target to
// run plans no entry and fails nothing: a full run's query of the whole configuration is the one
// that must give a target. A request whose queries all succeed and give no target to run (only
// manual targets no pattern names, or none) is the planner's refusal, not a failure: the run
// writes the empty plan of its head, base and registry mode, publishes the refusal (below),
// naming them and the job, and exits 0. A query that fails, and a tagged filter that cannot be
// read, still fail the run. A release comparison that gives no target fails. The Dispatch
// compatibility evidence (dispatch_admission, below) is complete in each run that queries,
// whatever the run plans.
//
// Shard configurations without entry split their (configuration, label) items over their
// architecture's numbered entries (--shards-x64 and --shards-arm64), longest processing time
// first. Items sort by cold seconds descending, then label, then configuration; each goes to the
// entry with the fewest seconds so far, the lowest-numbered on a tie. A configuration with entry
// goes whole to that named entry, after its architecture's numbered entries in name order.
// Configurations sharing an entry each supply one group. Empty entries are omitted.
// Each label costs its cold-seconds row, else its configuration's median row, else its
// architecture's median row; plan prints how many labels have no row. Browser configurations go
// whole to their browser entry (alone, multiprocess, embedder, visual), and lint to its entry.
// plan prints each entry's summed predicted cold Bazel seconds and appends them as a Markdown
// table with --summary. The serialized plan holds none of these seconds.
//
// A request's entries are request_<source job>_<configuration>_<n>, each the one group of one
// configuration: a shard configuration's own labels, sorted, each once, split over its
// architecture's shard entries in contiguous runs of equal count, the first runs one longer (by
// their order, not by their cold seconds), n counting the runs from 1 in decimal with no padding,
// an empty run left out; a browser or lint configuration whole, as n 1. So no other
// configuration, source, head or run changes a requested entry's name or labels. Requested
// shard entries are in the order of their architectures, then of their configurations' names, and
// requested browser entries in their browser jobs' order, then of their configurations' names.
//
// With --github-output, plan appends to that file ($GITHUB_OUTPUT), in GitHub's file-command
// format, the scheduling outputs of the plan it wrote, each once and all read from that plan:
// shard, browser and lint, each the JSON array of its matrix's entries' entry, architecture,
// runs_on and optional restores in the plan's order, [] for none; the six _planned outputs, true or false, each the
// start of one job of ci.yaml, which shard, browser and lint are exactly where their matrix holds
// an entry, browser_report where the plan holds a browser entry or a shard group of a
// configuration report-skips counts and for a replacement of browser-report, and
// priority_conflicts and pr_title on every event but a workflow_dispatch, on a dispatch of all
// and on main's deep dispatch (which names no job), priority_conflicts also for the release
// comparison and a replacement of priority-conflicts or changes; and, as delimited text,
// dispatch_mode, requested_job and refusal, which is empty but for a request's refusal.
// A run that fails writes none of them.
// They are not in the shard plan, whose shape is below.
//
// The base commit of a base-reading check is the commit --base names: the one
// .github/scripts/edited-migrations-base.sh printed in the changes job, whose header gives the rule
// for each event (a pull request's and a schedule's first parent, a merge group's merge base with
// main, a dispatch's migration-base, else its merge base with main off main). A full commit is
// written as it is; another name must resolve in the checkout. A run without a base never reaches
// plan: the base helper keeps its existing failure for a dispatch of main with no migration-base.
// A configuration reads the base where its flags pass --test_env=CI_BASE_SHA, and plan keeps no
// list of the configurations that do.
//
// --no-base is a local plan's, with no base: it is refused beside --base, given even empty, and
// beside any nonempty --event-name, so every event of CI keeps its base and a plan of one without
// --base is refused as before; plan takes no event or base from the GitHub environment and has no
// event name for a local run. Such a plan resolves and invents no base. It plans every
// configuration a local plan plans, those that read the base among them, and in each group of a
// configuration that reads the base it puts --test_env=CI_COMPARISON_KIND=none where the
// configuration has --test_env=CI_BASE_SHA: the explicit no-base fact, a fixed value in the
// tests' environment and keys, by which each check applies its own missing-base behaviour. The
// plan holds comparison {"kind": "none", "commit": null} in place of ci_base_sha, names those
// configurations in no_base_configurations, and marks each of their groups with the same
// comparison, which a shard entry's part of a split configuration keeps.
//
// --registry-mode is the normalized check operation, not another base: merged-range for a merge
// group and a dispatch of main, head for every other run. Only that check's configuration declares
// its value.
// A dispatch's two-builds-previous input reaches the
// plan as --two-builds-previous: the plan refuses a name that is no commit of the checkout, a
// commit outside the history of the checked-out commit and one older than the release
// legion-envoy-v30.11.0, the oldest either two-build test can run as the earlier side
// (packages/envoy/scripts/build-dispatch-build.sh's header says why), so the checkout must hold
// main's history and the release tags; then it downloads GitHub's archive of the commit once and
// writes the commit and the archive's SHA-256. The event policy reads no base, registry mode or
// previous-build input: those reach the plan only as their flags, never from the payload or
// GitHub environment. A pull-request run, merge-group run and dispatch of one commit plan the
// same keys for the same base and normalized registry mode.
//
// # The configuration file
//
// One JSON object, {"about": "<text>", "held_back_suites": {"<source job>": "<lane suffix>"},
// "configurations": [<configuration>, ...]}. held_back_suites names the source jobs an ordinary
// pull request holds back (above); each value is the source's old lane label suffix, which the
// file keeps and no label enables. Each configuration:
//
//	{
//	  "name": "arm64-race-1800",   lower-case letters, digits and dashes, unique
//	  "architecture": "arm64",     x86-64 or arm64: the runner the configuration runs on in every run
//	  "job": "shard",              shard, browser or lint
//	  "browser_job": "alone",      a browser configuration's job: alone, multiprocess, embedder or visual
//	  "entry": "<name>",           optional, on a shard: the entry that runs it whole
//	  "command": "test",           test, or build for targets that compile and run nothing
//	  "startup_flags": [...],      Bazel startup options (optional)
//	  "flags": [...],              the flags after --config=ci, which the job puts first
//	  "tag": "memory",             optional: a Go build tag whose tests alone run (tagged-tests below)
//	  "run_under": "<path>",       optional: a wrapper each test runs under, from the checkout's root
//	  "git_reads": ["order"],      optional: what its tests read of git that a depth-1 checkout lacks
//	  "restores": ["airlock-fuzz"], optional, on a shard: the Actions caches its shard entry restores
//	  "database_skips": "broker",  optional: the database skip report of its Go tests (report-skips)
//	  "pattern_sets": [{"from": "<job>/<unit>", "patterns": ["//a/...", "-//a/b:all"]}, ...]
//	}
//
// Each pattern set holds the target patterns of one of the units of the workflows the
// configuration was made from (or the step that ran them, which "from" names), read left to right
// as a command line reads them, a leading - subtracting; a configuration's targets are the union
// of its sets. A configuration's flags are fixed strings, the same in every run: a flag that takes
// its value from the workflow (`${{ ... }}`) is refused, a bare --test_env passes only a variable
// the job sets that names a service, a tool or the runner (the same string on every runner of one
// architecture), and a tag's --test_filter is not written but computed (a --test_filter beside a
// tag is refused). Each shard configuration states --test_timeout, one whole number of seconds or
// Bazel's four comma-separated ones (short, moderate, long, eternal), each under the shard job's
// `timeout-minutes` in the supplied workflow, converted to seconds, so Bazel ends a hung test before
// the runner ends the job. A shard configuration that states none, has a value at or above that
// bound, or has a value that is no whole number is refused.
//
// A build pattern set may give target_tag, one exact Bazel target tag, to restrict its query to
// generated outputs under wildcard packages. A new generated command is then requested without
// adding its label, while normal binaries are excluded.
//
// A shard configuration may give entry, a lower-case letter/digit/dash name other than a
// numbered <architecture>-<n> entry. Configurations may share a dedicated entry only on the same
// architecture. Browser and lint configurations cannot declare entry.
//
// A configuration states what its tests need besides their targets and flags in fields it
// declares, so no shared step or script names a configuration or a unit:
//
//   - git_reads names, each once, order, the checked-out commit's whole history and main's,
//     which the daemon API's contract entries' merge order reads, and stamp, that order as
//     scripts/daemon-contract-order.sh --stamp prints it from the history order fetches. Each
//     group of the configuration carries it into the shard plan, where ci.yaml's history step
//     (.github/scripts/ci-entry-history.sh) reads it beside the groups' flags.
//   - restores names, each once, on a shard configuration, the Actions cache restores of ci.yaml's
//     shard job that its tests read: airlock-fuzz, the airlock model's Go fuzz corpus, which the
//     job restores before Bazel runs. Each shard entry that holds a group of the configuration
//     carries it once, where the shard job reads it off the entry's matrix entry: the job's setup
//     step runs before the plan is downloaded. An entry whose restores name no airlock-fuzz
//     restores no fuzz corpus.
//   - database_skips names the report of report-skips (below) that reads the configuration's Go
//     test logs, broker or dispatch-api, on a shard configuration, and each report on one
//     configuration at most.
//   - A pattern set's "full_runs_only": true leaves the set out of pull_request and approval plans
//     (the run policy above), not out of source requests. A held-back suite's source cannot declare
//     it, since a trusted approval must request every held-back suite.
//   - A pattern set's "dispatch_admission": true makes its tests part of the Dispatch
//     compatibility suite, which the shard plan records as dispatch_admission (below).
//
// A git read, a restore or a report of any other name, a git read or a restore named twice, the
// git read stamp without order, a restore or database_skips on a browser or lint configuration,
// database_skips on two configurations of one report, and full_runs_only on a held-back suite's
// set are refused.
//
// # The cold-seconds file
//
// The file --cold-seconds names (.github/ci/cold-seconds.tsv) is text: each line that starts
// with # is a comment, the first other line is the header, the four words configuration, label,
// seconds and source separated by tabs, and each line after it is a row of those four fields: a
// configuration of the configuration file, a label, the label's cold seconds in that
// configuration (a number of 0 or more: the Bazel seconds it adds to its entry in a run that reads
// no cache) and where they were read. The file's comments say how its seconds were measured. plan
// refuses, before any query, a file it cannot read, a row of any other shape, a configuration the
// configuration file does not hold, a second row of one (configuration, label), and a file with
// no row of an architecture a configuration runs on, whose median a label could need.
//
// # The shard plan
//
// The file --out names, one JSON object:
//
//	{
//	  "head": "<the checked-out commit>",
//	  "ci_base_sha": "<the base commit of a base-reading check>",   absent with --no-base
//	  "comparison": {"kind": "none", "commit": null},                with --no-base alone
//	  "no_base_configurations": ["<name>", ...],                     with --no-base alone
//	  "registry_mode": "<head or merged-range>",
//	  "two_builds_previous": {"named": "<dispatch input or checkout pin>", "commit": "<40 hex>", "sha256": "<64 hex>"},
//	  "dispatch_admission": {"schema_version": 1, "inputs": ["<repository path>", ...],
//	    "configurations": [{"configuration": "<name>", "architecture": "<architecture>",
//	      "startup_flags": [...], "flags": [...], "run_under": "<optional wrapper>",
//	      "labels": ["<compatibility test label>", ...]}, ...]},
//	  "query_seconds": <the time the queries took>,
//	  "shard": [<entry>, ...],
//	  "browser": [<entry>, ...],
//	  "lint": [<entry>, ...]
//	}
//
// dispatch_admission is present when a pattern set of the configuration file declares
// dispatch_admission: of each configuration, the tests of those sets. It records the full suite
// even when a pull request holds it back. Its inputs are Bazel's source-file and build-file
// dependency closure, including the module definition and lock that define external
// repositories. It selects no CI work and proves no test passed. In these plans,
// two_builds_previous records the effective previous build, from the dispatch input or the
// checkout's pin. Older plans omit it unless --two-builds-previous was given. The plan of a
// replacement of a unit but changes keeps both as the replaced plan has them, and the empty plan
// of a deep or refused dispatch or of a request's refusal holds neither.
// A plan with a base holds neither comparison nor no_base_configurations, so it has the bytes
// the plans before --no-base had and their readers read; run and report-skips read such a plan
// as one with that base, which must be a whole commit. They refuse a comparison of another kind
// than none or commit (the whole commit ci_base_sha names), a comparison of kind none beside a
// ci_base_sha, and a plan whose no_base_configurations are not the configurations of the groups
// marked with the no-base fact, or whose groups pass CI_COMPARISON_KIND or the base otherwise
// than above. Each entry is one job of a matrix:
//
//	{
//	  "entry": "x86-64-1",         x86-64-<n> or arm64-<n> for a shard, the entry name a shard
//	                               configuration gives itself, the browser job's name, or lint;
//	                               request_<job>_<configuration>_<n> in a request
//	  "architecture": "x86-64",
//	  "runs_on": "ubuntu-24.04",   the runner label: ubuntu-24.04 for x86-64, ubuntu-24.04-arm for arm64
//	  "restores": [...],           a shard entry's: its groups' configurations' restores, once and sorted, absent for none
//	  "groups": [{
//	    "configuration": "<name>",
//	    "command": "test",
//	    "startup_flags": [...],
//	    "flags": [...],            the configuration's flags, then a tag's --test_filter=<filter>
//	    "run_under": "<path>",     absent for none
//	    "git_reads": [...],        the configuration's git_reads, absent for none
//	    "comparison": {"kind": "none", "commit": null},   with --no-base, on a base-reading configuration's group alone
//	    "labels_file": "shard-plan-labels/x86-64-1/<name>.txt",
//	    "count": <the number of labels>
//	  }, ...]
//	}
//
// The groups of an entry are in the order of their configurations' names. labels_file is relative
// to the plan's directory: the plan writes the label files into a directory beside itself, named
// after it (<stem>-labels for <stem>.json), which must not hold any file yet; each holds the
// group's labels, sorted, one a line.
//
// # run
//
// run reads the plan and runs each group of the entry --entry names in the matrix --job names, in
// the root of the checkout, one after another, as
//
//	bazel <startup_flags> <command> --config=ci <flags> --target_pattern_file=<plan directory>/<labels_file>
//
// with --config=audit and final --disk_cache=, --noremote_accept_cached and (for tests)
// --nocache_test_results after all configuration flags where --audit is given.
// CI first stages real copies of the driver and collector outside Bazel outputs, retaining the
// driver invocation's native files and UUID. Before each audited group, run synchronously cleans
// the same output base without expunge, keeping fetched repositories and toolchain caches.
// Shard groups also write timestamped available-memory and free-disk samples to live stderr
// before work and every 15 seconds while groups run, and join the sampler before returning.
// A run_under adds --run_under='//bazel/tools:with_tools <checkout>/<run_under>', since a second
// --run_under replaces .bazelrc's; a test command adds --nozip_undeclared_test_outputs. Each
// invocation writes its build events and its compact execution log into a directory of its own,
// <keep>/<configuration>-0000/ (bep.json and execution-log.binpb.zst: the invocation token, the
// group's configuration and its one command's ordinal), so no invocation replaces another's.
// After each command, including a failure, bep.Bundle collects its native files, report
// associations and local disk cache into <results>/<token> and <cache>/<token>, as much of the
// disk cache as bep.CacheScopeOf gives the run's GITHUB_EVENT_NAME and GITHUB_REF: the whole of it,
// or the entries of the test actions the invocation executed and the blobs they name.
// A job uploads those two parent directories once each. Its S3 request record belongs only at
// the results root, not in any invocation. A collection error fails the job but leaves later
// groups to run. Each command's environment holds CI_BASE_SHA=<ci_base_sha>,
// which a configuration whose tests read the base passes with --test_env=CI_BASE_SHA, and no
// CI_COMPARISON_KIND; in a plan with no base it holds CI_COMPARISON_KIND=none and no CI_BASE_SHA,
// whatever the job's environment holds, and the groups that read the base pass the fact as
// --test_env=CI_COMPARISON_KIND=none. It also
// holds REGISTRY_MODE=<registry_mode> and REGISTRY_HEAD_SHA=<head>, forwarded only by the registry
// check's configuration: intermediate commit history is an input even when final trees match. Where
// two_builds_previous is present, run first writes its commit and sha256, one a line, into
// packages/envoy/scripts/dispatch-previous-build-commit.txt, so the previous build's key follows
// the commit. A group whose command fails leaves the others to run.
//
// Bazel's test result has only pass and fail, so a target that can say neither, as ShellCheck's
// check of a plan with no base (.github/scripts/check-shellcheck.sh), passes and marks itself
// incomplete beside its exit status, in its test annotations: a *.part file it writes into
// TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR holding a line that starts with INCOMPLETE:, the rest of
// the line its reason. Bazel joins the *.part files into the test's
// test.outputs_manifest/ANNOTATIONS, which the TestResult names test.outputs_manifest__ANNOTATIONS
// among its testActionOutput; it lies in the test's testlogs directory, so a served test's reaches
// the runner too, as .github/actions/setup-bazel/remote-cache.sh's
// --remote_download_regex=.*testlogs/.* downloads it. After each group's collection, whatever the
// status of its command, run reads the copy in <results>/<token> of each annotations file the
// group's build events name, for any target that writes one and from no list of targets, and
// prints each incomplete target, one line each: its configuration, its label and its reason. A
// result that names no annotations has no marker; an annotations file run cannot read, or whose
// copy is no file, is a collection failure.
// run then names each failed group and exits 1 where a group's command or collection failed;
// else it exits 3 where a target is incomplete, which is no pass; else 0. A plan of CI always has
// a base, so no CI run is incomplete.
//
// # tagged-tests
//
// tagged-tests prints the --test_filter that runs only the tests one Go build tag adds, read from
// the Go files with no go command: for each
// directory, its *_test.go files directly in it whose `//go:build` line is the bare tag, and their
// top-level Test, Fuzz and Example functions but TestMain, as the anchored alternation `^(A|B)$`
// of the names sorted. A target names its package's directory, and a directory is taken from the
// root of the checkout. The filters of several directories, in the order given and once each, are
// joined by commas, as the tag jobs joined that script's output for several packages; a
// directory with no *_test.go file at all (a job's step files) adds nothing. It refuses, printing
// nothing on standard output: a directory that does not exist; a recursive pattern (`...`), a
// subtraction or another repository's target; a constraint that names the tag in any shape but the
// bare one; a directory whose test files hold none of the tag's; tagged files that declare no
// test. plan computes each tag's filter the same way, from its configuration's patterns.
//
// # report-skips
//
// report-skips runs the two database skip reports that the envoy-go and envoy-go-race-api jobs
// ran before the shard plan, each with packages/envoy/scripts/database-skips.sh --report, the
// module's one skip counter, and runs no test. Each report reads the Go test logs of the shard
// configuration whose database_skips names it, and fails where no configuration names it. The
// broker report, envoy-go's before the plan, reads them in internal/cipher and every package
// under it, cmd/cipherd and internal/holdrecord, and hands the counter each package that has one,
// as ./<dir>. The dispatch-api report, envoy-go-race-api's before the plan, reads them in
// internal/dispatch/api, and hands it ./internal/dispatch/api/. Each report runs on its own, and
// a failure of one leaves the other to run.
//
// --results is the directory the shard jobs' results artifacts were downloaded into. With several
// matches, each artifact is in a directory of its name, bazel-results-shard-<entry>-<attempt>.
// With one match, the artifact is extracted into --results itself. Its invocation manifests must
// agree on the repository, run, job and attempt. Of each shard job, report-skips reads the newest
// attempt alone: a re-run of a run's failed jobs uploads theirs under the next attempt's number,
// and a job it did not re-run keeps its last one. A group of a report's configuration in the plan
// is read from the invocation run collected for it, <configuration>-0000, with bep.ReadArtifact.
// Its origin must name the plan's head, that job, that attempt and that token, and every invocation
// read must be of one run, but in a replacement's family (below).
//
// Of each label of a counted package that Bazel configured as a go_test, report-skips takes the
// test.log of the last attempt of each run and shard, a result the cache served among them, as the
// manifest associates it with its TestResult. It makes go test -json events of them with
// `go tool test2json -p <import path>`, the import path read from packages/envoy/go.mod, and hands
// those events to the counter.
//
// A report fails where a group's artifact or invocation is missing or the reader refuses it, and
// where a counted go_test label has no such log. It fails where its build events end before
// Bazel's last message, and where the counter refuses the count. Outside a replacement's family, a
// report whose group did not pass counts nothing and passes: the shard job's own failure is the
// verdict, as the old reports ran only after their legs passed. The broker report with no counted
// log prints database_skips=NONE; the dispatch-api report fails.
//
// What a report whose configuration no group of the plan runs answers depends on the plan, which
// --event-name, --dispatch-mode and --requested-job name as plan takes them (each optional; with
// no event, the reading of a pull request's plan). A pull request's plan leaves out, of the
// configurations a report reads, only one whose every pattern set it holds back, so there the
// report passes only where the configuration file names it as a shard configuration and holds
// back each of its sets. A request, the release comparison and a deep or refused dispatch plan only
// what they name, so a configuration they leave out ran nothing, and the report passes. Every other
// plan is a whole one, which leaves out no configuration a report reads that gives a target, so the
// report fails.
//
// A replacement of a unit but changes (Decision 36) runs the one unit its replaced merge-group run
// lost, so the work the reports owe is the replaced run's plan, --replaces-plan, and its
// evidence is spread over the replacement's family: the replaced run, --replaces-run, and each of
// its validated replacements, this run among them, every one at the replaced run's head. The
// workflow lists the family by run name, takes a run only after it validates that run's own
// record, head and replaces-run, and downloads each run's shard results apart from every other's:
// this run's into --results and each other run's into its own --source <run id>=<dir>. This run's
// --plan must be the replay of the replaced plan that plan makes for its unit, and its results
// hold no other shard job. Each owed group is read from every run that holds it complete, the
// newest (highest run id) first: each invocation must be of that run and its event (merge_group
// for the replaced run, workflow_dispatch for a replacement), of the repository of every other,
// and configure every label of the owed group, or the report fails. A run that holds no artifact
// of the group's job, or holds the group without its invocation, with build events that end before
// Bazel's last message, or on Bazel's interruption, holds no complete source of it; a group no run
// holds complete is missing, and the report fails. Every complete source is counted, so no newer
// run hides an older one's skip that the counter refuses, and a group that did not pass in any run
// fails the report: a later run clears no test failure. A replacement of changes plans the whole
// work again, and reads its own run alone.
//
// The counter and go tool test2json run with the directory of each executable the binary's
// LEGION_TOOL_PATH names first on PATH (bazel/tools/defs.bzl, //bazel/tools:with_tools): under
// `bazel run`, the go of the Go SDK Bazel fetched. The counter's jq is the runner's, which
// setup-bazel's LEGION_RUNNER_TOOLS fingerprints.
//
// # browser-legs
//
// browser-legs reads the configurations with the same validity rules as plan, including the
// shard timeout of --workflow, and prints {"shards":[1,...],"browsers":["<configuration>",...]}.
// dispatch-browser.yaml's existing legs job uses these as its shard and browser matrices.
// Shards are the full-lane shard target numbers of x86-64-browser-full, sorted and required to
// be 1 to N. Browsers are every browser configuration, in browserJobs order and in configuration
// file order within a kind. An empty matrix is refused. No target is queried or run.
//
// Exit codes: 0 done, a request's refusal for no target to run among them; 1 a refusal (a refused
// replacement among them), a failure of git, the query, the download or a write, a group's Bazel
// command or collection that failed, or a report-skips report that failed; 2 a usage error, or an
// error of the configuration file or the cold-seconds file, a dispatch flag its event or mode
// refuses and a request of no source job among them; 3 run's incomplete result: no group's
// command or collection failed, and a target marked itself incomplete.
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

func main() {
	os.Exit(runWith(os.Args[1:], os.Stdout, os.Stderr, deps{}))
}

// deps is what a run reads besides the checkout's files and git; each field left zero is the real
// one.
type deps struct {
	// query runs one query expression and returns the targets it gives; nil runs `bazel query`
	// in the root of the checkout with the command --bazel names.
	query func(expr string) ([]target, error)
	// inputs returns repository inputs from Bazel's dependency and build-file graph.
	inputs func(labels []string) ([]string, error)
	// archiveURL is where GitHub serves the archive of a commit; nil is github.com's address.
	archiveURL func(commit string) string
	// retryWait is the wait before the first retry of a download, doubled at each; zero is a
	// second.
	retryWait time.Duration
}

const usage = "usage: bazel-shards plan --configurations <file> --workflow <file> --cold-seconds <file> --shards-x64 <n> --shards-arm64 <n> --out <file> (--base <commit> | --no-base) --registry-mode <head|merged-range> [--event-name <event>] [--event-path <payload>] [--summary <file>] [--dispatch-mode <all|request|release|replacement|deep|refused>] [--requested-job <job>] [--replaces-plan <file>] [--two-builds-previous <commit or tag>] [--github-output <file>] [--root <checkout>] [--bazel <command>]\n" +
	"       bazel-shards run --plan <file> --job <shard|browser|lint> --entry <name> --keep <dir> --results <dir> --cache <dir> [--disk-cache <dir>] [--audit] [--root <checkout>] [--bazel <command>]\n" +
	"                  (exits 1 where a group or its collection failed, else 3 where a target is incomplete, else 0)\n" +
	"       bazel-shards tagged-tests --tag <tag> [--root <checkout>] <target or directory>...\n" +
	"       bazel-shards report-skips --plan <file> --configurations <file> --workflow <file> --results <dir> [--event-name <event>] [--dispatch-mode <all|request|release|replacement|deep|refused>] [--requested-job <job>] [--replaces-plan <file> --replaces-run <id> --source <id>=<dir>...] [--root <checkout>]\n" +
	"       bazel-shards browser-legs --configurations <file> --workflow <file>\n"

func runWith(args []string, stdout, stderr io.Writer, d deps) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "plan":
		return runPlan(args[1:], stderr, d)
	case "run":
		return runRun(args[1:], stdout, stderr)
	case "tagged-tests":
		return runTaggedTests(args[1:], stdout, stderr)
	case "report-skips":
		return runReportSkips(args[1:], stdout, stderr)
	case "browser-legs":
		return runBrowserLegs(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "bazel-shards: unknown command %q\n%s", args[0], usage)
	return 2
}

// defaultRoot is the checkout: the one `bazel run` names, else the working directory.
func defaultRoot() string {
	if dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); dir != "" {
		return dir
	}
	return "."
}

// fromWorkingDirectory is a path as the command line gave it: relative to the directory `bazel run`
// was run in, or to the working directory.
func fromWorkingDirectory(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	if dir := os.Getenv("BUILD_WORKING_DIRECTORY"); dir != "" {
		return filepath.Join(dir, path)
	}
	return path
}
