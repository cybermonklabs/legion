// The rule's own rows, and its run over the repository: bun test scripts/text-readers.test.ts, and
// TEXT_READERS_STALE=1 bun test scripts/text-readers.test.ts for the stale mode.
import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import {
  CASES,
  type Entry,
  FIXTURE_DIRECTORIES,
  HISTORY_DIRECTORIES,
  HISTORY_NAMES,
  judge,
  MESSAGES,
  READ_GO_ROOTS,
  READ_KINDS,
  rawTextReads,
  serverMessages,
  staleMode,
  TEXT_READERS,
  type TextRead,
  treeFiles,
} from "./text-readers.ts";

const REPO_ROOT = resolve(import.meta.dir, "..");
const SERVER_MESSAGES = serverMessages(readFileSync(resolve(REPO_ROOT, MESSAGES), "utf8"));

/** The reads of one tree, each as `<path>:<line>`. */
function readsOf(files: Record<string, string>): string[] {
  return rawTextReads(new Map(Object.entries(files)), SERVER_MESSAGES).map(
    ({ path, line }) => `${path}:${line}`
  );
}

function described(reads: readonly TextRead[]): string[] {
  return reads.map(({ path, line, text }) => `${path}:${line}: ${text}`);
}

test("a raw read of the server's lines in a script, a document, a README, a TypeScript test, a daemon Go test, packages/envoy/infra's Go, a JSON or YAML file and a script without an extension is reported, in each spelling, beside a read of the Cloud form too", () => {
  expect(
    readsOf({
      "scripts/e2e/probe.sh": `addr=$(grep -o 'msg="dispatch: listening" addr=[^ ]*' "$log")\n`,
      "scripts/e2e/escaped.sh": `grep -c "msg=\\"dispatch: request\\"" "$log"\n`,
      "scripts/e2e/bare.py": "started = 'msg=dispatch:' in out\n",
      "scripts/e2e/filter.sh": `gcloud logging read 'textPayload:"msg=\\"dispatch: listening\\""'\n`,
      "scripts/e2e/bus.sh": `grep -c 'msg="envoy nats connected"' "$log"\n`,
      "scripts/e2e/routes.sh": `grep -c 'method=GET route=/api/v1/issues' "$log"\n`,
      "scripts/e2e/refused.sh": `grep 'dispatch: request' "$log" | grep -c ' status=5'\n`,
      "scripts/e2e/sign-in.sh": `grep -c 'route=/auth/start' "$log"\n`,
      "scripts/e2e/healthz.sh": `grep -c 'path=/healthz' "$log"\n`,
      "scripts/e2e/unmatched.sh": `grep -c 'route=unmatched' "$1"\n`,
      "scripts/e2e/escaped-slash.sh": `grep -c 'route=\\/api\\/v1\\/issues' "$1"\n`,
      "scripts/e2e/bounded-route.sh": String.raw`grep -c '\broute=/api/' "$1"` + "\n",
      "scripts/e2e/nonboundary-path.sh": String.raw`grep -E '\Bpath=/api/' "$log"` + "\n",
      "scripts/e2e/anchored-route.sh": String.raw`grep -E '\Aroute=refused' "$log"` + "\n",
      "scripts/e2e/bounded-method.sh":
        String.raw`grep -E 'dispatch: request.*\bmethod=GET' "$log"` + "\n",
      "scripts/e2e/bounded-status.sh":
        String.raw`grep -E 'dispatch: request.*\Bstatus=[45]' "$log"` + "\n",
      "scripts/e2e/status-pattern.sh":
        String.raw`grep -c -E 'dispatch: request.*status=[45]' "$1"` + "\n",
      "scripts/e2e/status-wildcard.sh":
        String.raw`grep -E 'dispatch: request.*status=\d{3}' "$log"` + "\n",
      "scripts/e2e/status-alternation.sh":
        String.raw`grep -E 'dispatch: request.*status=(400|500)' "$log"` + "\n",
      "scripts/e2e/class-escape-msg.sh":
        String.raw`grep -cP '\smsg="dispatch: listening"' "$1"` + "\n",
      "scripts/e2e/class-escape-route.sh":
        String.raw`grep -cP '\sroute=/api/v1/issues' "$1"` + "\n",
      "scripts/e2e/quantified-route.sh": `grep -cE 'method=GET.+route=/api/v1/issues' "$1"\n`,
      "scripts/e2e/quantified-status.sh": `grep -cE 'dispatch: request.+status=[0-9]{3}' "$1"\n`,
      "scripts/e2e/stamped.sh": `grep -c -E 'time=2[^ ]* level=INFO msg="dispatch: listening"' "$1"\n`,
      "scripts/e2e/both.sh": `grep -E 'msg="dispatch: listening"|"message":"dispatch: listening"' "$log"\n`,
      "scripts/e2e/cloud-comment.sh": `grep -F 'msg="dispatch: listening"' "$1" # jsonPayload.message\n`,
      "docs/both.md":
        'The filter is `textPayload:"msg=\\"dispatch: listening\\"" OR jsonPayload.message="dispatch: listening"`.\n',
      "scripts/e2e/bin/probe": `#!/bin/sh\ngrep -q 'msg="dispatch: listening"' "$1"\n`,
      "docs/reading.md": 'Its pass is the line `msg="ci reconcile pass"`.\n',
      "packages/daemon/README.md":
        'Wait for its listening line, `msg="dispatch: listening" addr=127.0.0.1:<port>`.\n',
      "packages/dispatch/e2e/__tests__/listening.test.ts":
        'const listening = /msg=\\\\?"dispatch: listening" addr=(\\S+)/;\n',
      "packages/dispatch/e2e/__tests__/bounded.test.ts":
        'const listening = /\\bmsg="dispatch: listening"/;\n',
      "packages/daemon/internal/daemon/scratch_dispatch_test.go":
        'if strings.Contains(out, `level=INFO msg="dispatch: request"`) {\n',
      "packages/envoy/infra/aws/alarm.go":
        '{"pool-filter", "[t, l=%^level=ERROR$%, m=%^msg=.dispatch:$%, w2=second]"},\n' +
        '{"dropped-filter", "[t, l=%^level=WARN$%, m=%^msg=.envoy$%, w2=nats, w3=stream, w4=subj*, ...]"},\n',
      "packages/envoy/loadtest/open-docs.json":
        '    "query": "resource.type=\\"k8s_container\\" AND textPayload:\\"route=/ws/doc/{room}\\"",\n',
      ".github/workflows/probe.yaml": `        run: grep -c 'msg="dispatch: listening"' "$log"\n`,
    })
  ).toEqual([
    ".github/workflows/probe.yaml:1",
    "docs/both.md:1",
    "docs/reading.md:1",
    "packages/daemon/README.md:1",
    "packages/daemon/internal/daemon/scratch_dispatch_test.go:1",
    "packages/dispatch/e2e/__tests__/bounded.test.ts:1",
    "packages/dispatch/e2e/__tests__/listening.test.ts:1",
    "packages/envoy/infra/aws/alarm.go:1",
    "packages/envoy/infra/aws/alarm.go:2",
    "packages/envoy/loadtest/open-docs.json:1",
    "scripts/e2e/anchored-route.sh:1",
    "scripts/e2e/bare.py:1",
    "scripts/e2e/bin/probe:2",
    "scripts/e2e/both.sh:1",
    "scripts/e2e/bounded-method.sh:1",
    "scripts/e2e/bounded-route.sh:1",
    "scripts/e2e/bounded-status.sh:1",
    "scripts/e2e/bus.sh:1",
    "scripts/e2e/class-escape-msg.sh:1",
    "scripts/e2e/class-escape-route.sh:1",
    "scripts/e2e/cloud-comment.sh:1",
    "scripts/e2e/escaped-slash.sh:1",
    "scripts/e2e/escaped.sh:1",
    "scripts/e2e/filter.sh:1",
    "scripts/e2e/healthz.sh:1",
    "scripts/e2e/nonboundary-path.sh:1",
    "scripts/e2e/probe.sh:1",
    "scripts/e2e/quantified-route.sh:1",
    "scripts/e2e/quantified-status.sh:1",
    "scripts/e2e/refused.sh:1",
    "scripts/e2e/routes.sh:1",
    "scripts/e2e/sign-in.sh:1",
    "scripts/e2e/stamped.sh:1",
    "scripts/e2e/status-alternation.sh:1",
    "scripts/e2e/status-pattern.sh:1",
    "scripts/e2e/status-wildcard.sh:1",
    "scripts/e2e/unmatched.sh:1",
  ]);
});

test("a captured line is passed over inside a test file alone, and a placeholder stamp in a test's template literal alone: in a script, a document or a test's other string it is a read", () => {
  const captured =
    "const line = 'time=2026-12-18T17:50:21.603Z level=INFO msg=\"dispatch: request\" status=200';\n";
  expect(
    readsOf({
      "scripts/e2e/captured.ts": captured,
      "docs/captured.md":
        'It logs `time=2026-12-18T17:50:21Z level=INFO msg="dispatch: listening" addr=127.0.0.1:8080`.\n',
      "scripts/e2e/stamp-placeholder.sh": `stamp=2026\ngrep "time=\${stamp} level=INFO msg=\\"dispatch: listening\\"" "$1"\n`,
      "scripts/e2e/stamp_test.sh": `grep "time=\${stamp} level=INFO msg=\\"dispatch: listening\\"" "$1"\n`,
      "scripts/e2e/captured.test.ts":
        captured +
        `const later = \`time=\${stamp} level=WARN msg="dispatch: request used the previous shared token" route=\${route}\`;\n` +
        `const entry = '{"textPayload":"time=2026-12-18T17:50:21Z level=INFO msg=\\\\"dispatch: listening\\\\""}';\n`,
    })
  ).toEqual([
    "docs/captured.md:1",
    "scripts/e2e/captured.ts:1",
    "scripts/e2e/captured.ts:1",
    "scripts/e2e/stamp-placeholder.sh:2",
    "scripts/e2e/stamp_test.sh:1",
  ]);
});

test("a level alone, the daemon's own lines and keys, a flag, a metric's labels, a shell's assignment and its status, a route that names no path, a query's status, a format of a status, a JSON member and a CloudWatch filter whose words make none of the server's messages are no read of the server's text form", () => {
  expect(
    readsOf({
      "packages/daemon/internal/intake/giveup_test.go":
        'requireLogLine(t, logs, "level=WARN", `msg="outbox row failed"`)\n',
      "packages/daemon/internal/registrywrite/registrywrite_test.go":
        'log.lines("level=WARN", "refused", "method=POST path=/v1/legion/agents status=500")\n',
      "packages/daemon/cmd/legion/gh_test.go":
        '{[]string{"api", "--method=GET", "repos/acme/widgets/pulls"}},\n',
      "scripts/e2e/metrics.sh": `grep -c '_count{method="GET",route="/api/v1/issues"' "$metrics"\n`,
      "packages/dispatch/e2e/acceptance/production.sh":
        'readonly route=/api/v1/priorities\npath=/api/v1/issues\n  path="/ws/doc/x"\n',
      "scripts/e2e/github_mix.py":
        "filters = [base + ' AND jsonPayload.msg=\"checks settlement published\"']\n",
      "packages/envoy/infra/aws/listener_alarm.go":
        '{"listener-filter", "[t, l=%^level=WARN$%, m=%^msg=.envoy$%, w2=listener, w3=stopped*, ...]"},\n',
      ".github/scripts/ci-route.test.sh": `assert_eq "$(ci_route)" 'route="group"'\nrun || echo "status=$?"\n`,
      "docs/queries.md": "Open `https://dispatch.example/api/v1/issues?status=open`.\n",
      "packages/daemon/cmd/legion/gh_reads_test.go":
        't.Fatalf("status=%d", got)\nwant := "GET path=/v1/repos/acme/widgets status=200"\n',
      "scripts/e2e/request-exclusions.sh":
        'echo "dispatch: request status=$?"\n' +
        'printf "dispatch: request status=%d" "$status"\n' +
        'printf "dispatch: request status=%[1]03d" "$status"\n' +
        'printf "dispatch: request status=%+5.2f" "$status"\n' +
        'grep "dispatch: request jsonPayload.status=500" "$log"\n' +
        'grep "dispatch: request --status=500" "$log"\n' +
        `grep -F 'dispatch: request' "$log" | wc -l; status=("\${PIPESTATUS[@]}")\n`,
    })
  ).toEqual([]);
});

test("the shared readers, fixtures, a test's captured lines, history, packages/envoy's Go files and this rule's files are passed over", () => {
  const read = 'grep \'msg="dispatch: listening"\' "$log"\n';
  expect(
    readsOf({
      "scripts/e2e/lib/dispatch-log-line.ts": 'const TEXT = /level=(\\S+) msg="dispatch: /;\n',
      "packages/dispatch/e2e/acceptance/dispatch-lines.jq": 'test("msg=\\"dispatch: ")\n',
      "scripts/e2e/lib/testdata/dispatch-log/listening.txt": read,
      "packages/dispatch/e2e/acceptance/model-aid-timing.fixture/run.sh": read,
      "packages/dispatch/e2e/__tests__/fixtures/lines.json": `{"textPayload": "level=INFO msg=\\"dispatch: request\\""}\n`,
      "packages/daemon/request.stderr": 'level=INFO msg="dispatch: request" status=200\n',
      "scripts/e2e/captured.test.ts":
        "const line = 'time=2026-12-18T17:50:21.603Z level=INFO msg=\"dispatch: request\" status=200';\n" +
        `const later = \`time=\${stamp} level=WARN msg="dispatch: request used the previous shared token" route=\${route}\`;\n` +
        `const entry = '{"textPayload":"time=2026-12-18T17:50:21Z level=INFO msg=\\\\"dispatch: listening\\\\""}';\n`,
      "packages/daemon/internal/daemon/lines_test.go":
        'line := "time=2026-12-18T17:50:21Z level=INFO msg=\\"dispatch: listening\\" addr=127.0.0.1:1"\n',
      "docs/solutions/testing/listening.md": read,
      "docs/plans/listening.md": read,
      "packages/envoy/CHANGELOG.md": read,
      "packages/envoy/.changes/unreleased/added.yaml": read,
      "packages/envoy/cmd/dispatch/readyz_test.go": read,
      "scripts/text-readers.test.ts": read,
    })
  ).toEqual([]);
});

test("the tree's walk reads a script, a JSON and a YAML file and a script without an extension that starts with #!, and neither a file without an extension that does not, a fixture directory, history, a shared reader nor this rule's own files", () => {
  const root = mkdtempSync(join(tmpdir(), "text-readers-"));
  try {
    const read = 'grep -q \'msg="dispatch: listening"\' "$1"\n';
    for (const directory of [
      "bin",
      "testdata",
      "timing.fixture",
      "docs/plans",
      "packages/envoy/.changes",
      "scripts/e2e/lib",
    ])
      mkdirSync(join(root, directory), { recursive: true });
    writeFileSync(join(root, "probe.sh"), read);
    writeFileSync(join(root, "record.json"), read);
    writeFileSync(join(root, "workflow.yml"), read);
    writeFileSync(join(root, "bin/probe"), `#!/bin/sh\n${read}`);
    writeFileSync(join(root, "bin/NOTES"), read);
    writeFileSync(join(root, "testdata/probe.sh"), read);
    writeFileSync(join(root, "timing.fixture/probe.sh"), read);
    writeFileSync(join(root, "docs/plans/listening.md"), read);
    writeFileSync(join(root, "docs/plans/probe"), `#!/bin/sh\n${read}`);
    writeFileSync(join(root, "packages/envoy/CHANGELOG.md"), read);
    writeFileSync(join(root, "packages/envoy/.changes/added.yaml"), read);
    writeFileSync(join(root, "scripts/e2e/lib/dispatch-log-line.ts"), read);
    writeFileSync(join(root, "scripts/text-readers.ts"), read);
    expect([...treeFiles(root).keys()].sort()).toEqual([
      "bin/probe",
      "probe.sh",
      "record.json",
      "workflow.yml",
    ]);
  } finally {
    rmSync(root, { recursive: true });
  }
});

test("a read the census admits is not reported, a read beyond its entry's count is, and an entry that admits fewer reads than its count is reported in the stale mode alone", () => {
  const reads = rawTextReads(
    new Map([
      [
        "scripts/e2e/probe.sh",
        'grep \'msg="dispatch: listening"\' "$log"\ngrep \'msg="dispatch: request"\' "$log"\n' +
          'grep -c \'msg="dispatch: listening"\' "$log"\ngrep \'msg="dispatch: starting"\' "$log"\n',
      ],
    ]),
    SERVER_MESSAGES
  );
  const census: Record<string, Record<string, Entry>> = {
    "scripts/e2e/probe.sh": {
      'msg="dispatch: listening"': { class: 3, evidence: "the evidence", reads: 1 },
      'msg="dispatch: starting"': { class: 3, evidence: "the evidence", reads: 2 },
      'msg="dispatch: open database': { class: 3, evidence: "the evidence", reads: 1 },
    },
    "scripts/e2e/gone.sh": {
      'msg="ci reconcile pass"': { class: 1, evidence: "the evidence", reads: 1 },
    },
  };
  for (const stale of [false, true]) {
    expect(described(judge(reads, census, stale).unadmitted)).toEqual([
      `scripts/e2e/probe.sh:2: grep 'msg="dispatch: request"' "$log"`,
      `scripts/e2e/probe.sh:3: grep -c 'msg="dispatch: listening"' "$log"`,
    ]);
  }
  expect(judge(reads, census, false).stale).toEqual([]);
  expect(judge(reads, census, true).stale).toEqual([
    { path: "scripts/e2e/probe.sh", text: 'msg="dispatch: starting"', held: 1 },
    { path: "scripts/e2e/probe.sh", text: 'msg="dispatch: open database', held: 0 },
    { path: "scripts/e2e/gone.sh", text: 'msg="ci reconcile pass"', held: 0 },
  ]);
});

test("an entry counts reads, not lines: a second read of its text on a line it admits a read of is reported, and its text over two keys of one read is one read", () => {
  const reads = rawTextReads(
    new Map([
      [
        "scripts/e2e/probe.sh",
        'grep -q \'msg="dispatch: listening"\' "$a" && grep -q \'msg="dispatch: listening"\' "$b"\n' +
          "grep -c 'method=PATCH route=/api/v1/issues/{key} path=/api/v1/issues/' \"$log\"\n",
      ],
    ]),
    SERVER_MESSAGES
  );
  const census: Record<string, Record<string, Entry>> = {
    "scripts/e2e/probe.sh": {
      'msg="dispatch: listening"': { class: 3, evidence: "the evidence", reads: 1 },
      "route=/api/v1/issues/{key} path=/api/v1/issues/": {
        class: 3,
        evidence: "the evidence",
        reads: 1,
      },
    },
  };
  const { unadmitted, stale } = judge(reads, census, true);
  expect(unadmitted.map(({ path, line, at }) => `${path}:${line}:${at}`)).toEqual([
    "scripts/e2e/probe.sh:1:53",
  ]);
  expect(stale).toEqual([]);
});

test("TEXT_READERS_STALE=1 turns the stale mode on, unset or empty leaves it off, and any other value is refused", () => {
  expect(staleMode(undefined)).toBe(false);
  expect(staleMode("")).toBe(false);
  expect(staleMode("1")).toBe(true);
  expect(() => staleMode("true")).toThrow();
});

test("each case of the analyzer's testdata/cases.txt is a raw read or none as it says, judged as a line of a test's script", () => {
  const cases = readFileSync(resolve(REPO_ROOT, CASES), "utf8")
    .split("\n")
    .filter((line) => line !== "" && !line.startsWith("#"));
  expect(cases.length).toBeGreaterThan(30);
  const misjudged = cases.flatMap((line) => {
    const tab = line.indexOf("\t");
    const kind = line.slice(0, tab);
    if (tab < 0 || (kind !== "read" && kind !== "none"))
      throw new Error(`${CASES}: no "read" or "none", a tab and a value: ${line}`);
    const read = readsOf({ "scripts/case_test.sh": line.slice(tab + 1) }).length > 0;
    return read === (kind === "read") ? [] : [line];
  });
  expect(misjudged).toEqual([]);
});

test("text_reader_files.bzl, the test's data under Bazel, takes the kinds, the Go roots and the fixture directories the walk takes, and passes over the history it passes over", () => {
  const bzl = readFileSync(resolve(REPO_ROOT, "scripts/text_reader_files.bzl"), "utf8");
  const list = (name: string) => {
    const body = bzl.match(new RegExp(`^${name} = \\[([^\\]]*)\\]`, "m"))?.[1];
    if (body === undefined) throw new Error(`text_reader_files.bzl holds no list ${name}`);
    return [...body.matchAll(/"([^"]*)"/g)].map(([, item]) => item).sort();
  };
  expect(list("READ_KINDS")).toEqual([...READ_KINDS].sort());
  expect(list("READ_GO_ROOTS")).toEqual([...READ_GO_ROOTS].sort());
  expect(list("FIXTURE_DIRECTORIES")).toEqual([...FIXTURE_DIRECTORIES].sort());
  expect(list("HISTORY_DIRECTORIES")).toEqual([...HISTORY_DIRECTORIES].sort());
  expect(list("HISTORY_NAMES")).toEqual([...HISTORY_NAMES].sort());
});

/**
 * One file of the tree for each kind the walk reads, outside the fixture directories, so a walk or a
 * Bazel filter that drops a kind fails; a kind no such file of the tree has today is null, and
 * skipped.
 */
const KIND_WITNESSES: Record<string, string | null> = {
  ".sh": "packages/dispatch/e2e/acceptance/ci-reconcile-reads.sh",
  ".bash": null,
  ".py": "scripts/e2e/github_mix.py",
  ".ts": "scripts/bundled-dependencies.ts",
  ".tsx": "packages/design/consumer/main.tsx",
  ".mts": null,
  ".cts": null,
  ".js": null,
  ".jsx": null,
  ".mjs": ".github/actions/remote-cache-drain/main.mjs",
  ".cjs": "packages/dispatch/e2e/tools/module-timing-preload.cjs",
  ".md": "AGENTS.md",
  ".mdx": "docs/site/src/content/docs/index.mdx",
  ".jq": ".github/scripts/workflow-run-pages.jq",
  ".json": "packages/envoy/loadtest/open-docs-2026-11-30.json",
  ".yaml": ".github/workflows/ci.yaml",
  ".yml": ".github/actions/architecture-check/action.yml",
};
/** One file of each other kind the walk reads: a script without an extension, and each Go root's. */
const OTHER_WITNESSES = [
  ".github/scripts/ci-log-command",
  "packages/daemon/cmd/legion/main.go",
  "packages/envoy/infra/aws/dispatch_service.go",
];

test("the repository reads the server's lines through the shared readers, but for the reads TEXT_READERS admits", () => {
  const files = treeFiles(REPO_ROOT);
  // A walk that lost the tree to a wrong root reads nothing, and would pass; a walk or a Bazel
  // filter that drops a kind passes every read of that kind.
  expect(files.size).toBeGreaterThan(10_000);
  expect(Object.keys(KIND_WITNESSES).sort()).toEqual([...READ_KINDS].sort());
  expect(
    [...Object.values(KIND_WITNESSES), ...OTHER_WITNESSES].filter(
      (path) => path !== null && !files.has(path)
    )
  ).toEqual([]);
  const { unadmitted, stale } = judge(
    rawTextReads(files, SERVER_MESSAGES),
    TEXT_READERS,
    staleMode(process.env.TEXT_READERS_STALE)
  );
  expect(described(unadmitted)).toEqual([]);
  expect(stale).toEqual([]);
  // The walk reads every file of the tree, which outlasts Bun's 5 s default; under Bazel the
  // target's short timeout, 60 s, bounds the whole run, so this one stays below it.
}, 50_000);
