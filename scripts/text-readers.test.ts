// The rule's own rows, and its run over the repository: bun test scripts/text-readers.test.ts
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import {
  judge,
  MESSAGES,
  rawTextReads,
  serverMessages,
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

test("a raw read of the server's lines in a script, a document, a README, a TypeScript test, a daemon Go test and packages/envoy/infra's Go is reported, in each spelling", () => {
  expect(
    readsOf({
      "scripts/e2e/probe.sh": `addr=$(grep -o 'msg="dispatch: listening" addr=[^ ]*' "$log")\n`,
      "scripts/e2e/escaped.sh": `grep -c "msg=\\"dispatch: request\\"" "$log"\n`,
      "scripts/e2e/bare.py": "started = 'msg=dispatch:' in out\n",
      "scripts/e2e/filter.sh": `gcloud logging read 'textPayload:"msg=\\"dispatch: listening\\""'\n`,
      "scripts/e2e/bus.sh": `grep -c 'msg="envoy nats connected"' "$log"\n`,
      "scripts/e2e/routes.sh": `grep -c 'method=GET route=/api/v1/issues' "$log"\n`,
      "scripts/e2e/refused.sh": `grep 'dispatch: request' "$log" | grep -c ' status=5'\n`,
      "docs/reading.md": 'Its pass is the line `msg="ci reconcile pass"`.\n',
      "packages/daemon/README.md":
        'Wait for its listening line, `msg="dispatch: listening" addr=127.0.0.1:<port>`.\n',
      "packages/dispatch/e2e/__tests__/listening.test.ts":
        'const listening = /msg=\\\\?"dispatch: listening" addr=(\\S+)/;\n',
      "packages/daemon/internal/daemon/scratch_dispatch_test.go":
        'if strings.Contains(out, `level=INFO msg="dispatch: request"`) {\n',
      "packages/envoy/infra/aws/alarm.go":
        '{"pool-filter", "[t, l=%^level=ERROR$%, m=%^msg=.dispatch:$%, w2=second]"},\n',
    })
  ).toEqual([
    "docs/reading.md:1",
    "packages/daemon/README.md:1",
    "packages/daemon/internal/daemon/scratch_dispatch_test.go:1",
    "packages/dispatch/e2e/__tests__/listening.test.ts:1",
    "packages/envoy/infra/aws/alarm.go:1",
    "scripts/e2e/bare.py:1",
    "scripts/e2e/bus.sh:1",
    "scripts/e2e/escaped.sh:1",
    "scripts/e2e/filter.sh:1",
    "scripts/e2e/probe.sh:1",
    "scripts/e2e/refused.sh:1",
    "scripts/e2e/routes.sh:1",
  ]);
});

test("a level alone, the daemon's own lines and keys, a flag, a metric's labels, a shell's assignment and a JSON member are no read of the server's text form", () => {
  expect(
    readsOf({
      "packages/daemon/internal/intake/giveup_test.go":
        'requireLogLine(t, logs, "level=WARN", `msg="outbox row failed"`)\n',
      "packages/daemon/internal/registrywrite/registrywrite_test.go":
        'log.lines("level=WARN", "refused", "method=POST path=/v1/legion/agents status=500")\n',
      "packages/daemon/cmd/legion/gh_test.go":
        '{[]string{"api", "--method=GET", "repos/acme/widgets/pulls"}},\n',
      "scripts/e2e/metrics.sh": `grep -c '_count{method="GET",route="/api/v1/issues"' "$metrics"\n`,
      "packages/dispatch/e2e/acceptance/production.sh": "readonly route=/api/v1/priorities\n",
      "scripts/e2e/github_mix.py":
        "filters = [base + ' AND jsonPayload.msg=\"checks settlement published\"']\n",
    })
  ).toEqual([]);
});

test("the shared readers, fixtures, captured lines, a line beside the Cloud form, history, packages/envoy's Go files and this rule's files are passed over", () => {
  const read = 'grep \'msg="dispatch: listening"\' "$log"\n';
  expect(
    readsOf({
      "scripts/e2e/lib/dispatch-log-line.ts": 'const TEXT = /level=(\\S+) msg="dispatch: /;\n',
      "packages/dispatch/e2e/acceptance/dispatch-lines.jq": 'test("msg=\\"dispatch: ")\n',
      "scripts/e2e/lib/testdata/dispatch-log/listening.txt": read,
      "packages/dispatch/e2e/__tests__/fixtures/lines.json": `{"textPayload": "level=INFO msg=\\"dispatch: request\\""}\n`,
      "packages/daemon/request.stderr": 'level=INFO msg="dispatch: request" status=200\n',
      "scripts/e2e/captured.ts":
        "const line = 'time=2026-12-18T17:50:21.603Z level=INFO msg=\"dispatch: request\" status=200';\n" +
        `const later = \`time=\${stamp} level=WARN msg="dispatch: request used the previous shared token"\`;\n`,
      "scripts/e2e/both.sh": `grep -E 'msg="dispatch: listening"|"message":"dispatch: listening"' "$log"\n`,
      "docs/both.md":
        'The filter is `textPayload:"msg=\\"dispatch: listening\\"" OR jsonPayload.message="dispatch: listening"`.\n',
      "docs/solutions/testing/listening.md": read,
      "docs/plans/listening.md": read,
      "packages/envoy/CHANGELOG.md": read,
      "packages/envoy/.changes/unreleased/added.yaml": read,
      "packages/envoy/cmd/dispatch/readyz_test.go": read,
      "scripts/text-readers.test.ts": read,
    })
  ).toEqual([]);
});

test("a read the census admits is not reported, and an entry that admits no read is", () => {
  const reads = rawTextReads(
    new Map([
      [
        "scripts/e2e/probe.sh",
        'grep \'msg="dispatch: listening"\' "$log"\ngrep \'msg="dispatch: request"\' "$log"\n',
      ],
    ]),
    SERVER_MESSAGES
  );
  const { unadmitted, stale } = judge(reads, {
    "scripts/e2e/probe.sh": {
      'msg="dispatch: listening"': { class: 3, evidence: "the evidence" },
    },
    "scripts/e2e/gone.sh": { 'msg="ci reconcile pass"': { class: 1, evidence: "the evidence" } },
  });
  expect(described(unadmitted)).toEqual([
    `scripts/e2e/probe.sh:2: grep 'msg="dispatch: request"' "$log"`,
  ]);
  expect(stale).toEqual([{ path: "scripts/e2e/gone.sh", text: 'msg="ci reconcile pass"' }]);
});

test("the repository reads the server's lines through the shared readers, but for the reads TEXT_READERS admits", () => {
  const files = treeFiles(REPO_ROOT);
  // A walk that lost the tree to a wrong root reads nothing, and would pass.
  expect(files.size).toBeGreaterThan(10_000);
  const { unadmitted, stale } = judge(rawTextReads(files, SERVER_MESSAGES), TEXT_READERS);
  expect(described(unadmitted)).toEqual([]);
  expect(stale).toEqual([]);
  // The walk reads every file of the repository, which outlasts Bun's 5 s default on a loaded runner.
}, 600_000);
