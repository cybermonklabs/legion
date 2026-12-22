import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions, shellQuote } from "./script-functions";

const wrapper = scriptFunctions(join(import.meta.dir, "../workflow-production.sh"));
const proof = scriptFunctions(join(import.meta.dir, "tmux-proof.sh"));
const makeDirectory = temporaryDirectories("workflow-production-controls-test");

// The release fixture declares the supported controls independently of the wrapper. In particular,
// the two stale-completion assignments are on separate lines, without changing what Bash runs.
const releaseControls = [
  [
    "exclusive-ownership",
    "unplanned-takeover",
    "queued admission gave an independent reservation while take-in held it",
  ],
  [
    "plan-before-start",
    "unplanned-takeover",
    "started an independent default pipeline before its owner selected a plan",
  ],
  ["silent-holder", "unplanned-takeover", "silent-holder ownership: take_in gave"],
  ["live-manager", "unplanned-takeover", "live-manager ownership: take_in gave"],
  [
    "fresh-adoption",
    "handover",
    "handover preservation: saved position, branch, attempt or verdict changed",
  ],
  [
    "management-fence",
    "handover",
    "handover management fence: the old manager's late register_plan was not refused",
  ],
  [
    "skip-acknowledgement",
    "handover",
    "handover acknowledgement: a live manager without acknowledgement did not prevent reservation",
  ],
  [
    "forget-skipped",
    "handover",
    "handover fresh architect: the taken issue's next architect start resumed the old session",
  ],
  ["issue-wide", "subset", "subset scope: the source manager or its other worker lost control"],
  ["both-schedulers", "subset", "subset single execution: b ran on more than one agent or twice"],
  [
    "stale-completion",
    "subset",
    "subset completion: a completion without the current task claim was accepted",
  ],
  [
    "parent-approval",
    "subset",
    "subset approval: a pending-approval source task started on the parent's approval",
  ],
  ["access-bypass", "subset", "subset access: an unauthorized contributor started the task"],
] as const;

type Control = (typeof releaseControls)[number][0];
type Receipt = { control: string; assertion: string; complete: unknown; failing_status: unknown };

function receipt(control: Control, override: Partial<Receipt> = {}): string {
  const assertion = releaseControls.find(([name]) => name === control)?.[2];
  return JSON.stringify({ control, assertion, failing_status: 1, complete: true, ...override });
}

function runControls({
  omitted,
  nonzero,
  banner = false,
  identityCapture = true,
  receipts = {},
}: {
  omitted?: Control;
  nonzero?: Control;
  banner?: boolean;
  identityCapture?: boolean;
  receipts?: Partial<Record<Control, string | null>>;
} = {}) {
  const dir = makeDirectory();
  const release = join(dir, "release");
  const work = join(dir, "work");
  const evidence = join(dir, "evidence");
  const driver = join(release, "scripts/e2e/composed-workflows.sh");
  for (const path of [dirname(driver), work, join(evidence, "logs"), join(evidence, "checks")]) {
    mkdirSync(path, { recursive: true });
  }
  const cases = releaseControls
    .filter(([control]) => control !== omitted)
    .map(([control, scenario, assertion]) => {
      const separator = control === "stale-completion" ? "\n      " : "; ";
      return `    ${control})\n      control_case=${scenario}${separator}assertion=${shellQuote(assertion)} ;;`;
    })
    .join("\n");
  const overrides = Object.entries(receipts)
    .map(([control, text]) => {
      const command = text === null ? ":" : `printf '%s\\n' ${shellQuote(text)} >"$4/control.json"`;
      return `  ${control}) ${command} ;;`;
    })
    .join("\n");
  writeFileSync(
    driver,
    `set -euo pipefail
[[ "$#" == 4 && "$1" == --control && "$3" == --evidence-dir ]] || exit 98
control=$2
# A control subprocess may read stdin, but it cannot consume the remaining required names.
if [[ "$control" == exclusive-ownership ]]; then cat >/dev/null; fi
case "$control" in
${cases}
    *) printf 'composed-workflows: unknown control %s\\n' "$control" >&2; exit 2 ;;
esac
mkdir -p -- "$4"
case "$control" in
${overrides}
    *) jq -n --arg control "$control" --arg assertion "$assertion" \\
         '{control:$control, assertion:$assertion, failing_status:1, complete:true}' >"$4/control.json" ;;
esac
${banner ? 'printf "CONTROL %s: observed required behavioral failure\\n" "$control"' : ""}
[[ "$control" != ${shellQuote(nonzero ?? "")} ]] || exit 2
`
  );

  // Run the real wrapper loop, receipt check, and verdict. Only the release driver and database
  // are fixtures; the release is a clean Git tree at its own commit, not the production pin.
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
release=$1 work=$2 evidence=$3 root=$PWD
release_variable=WORKFLOW_PRODUCTION_RELEASE_TREE
proof_name='workflow production controls'
declare -A outcome=()
unset LEGION_TEST_PG_DSN
start_postgres() { pg_url=postgres://legion@127.0.0.1:5432; }
go() { return 98; }
legion-testpg() { return 98; }
bun() {
  if [ "\${1:-}" = install ]; then return 0; fi
  [[ "$#" == 4 && "$2" == --identity-control && "$3" == --capture && -n "$4" ]] || return 2
  printf '%s\\n' '{"control":"identity","assertion":"copied work and unverified close were refused","complete":true,"mutations":{"copied-work":"wrong work ID","unverified-close":"closed with no pass"}}'
}
${["begin", "note", "pass", "fail", "proof_verdict"].map(proof).join("\n")}
${["composed_controls", "controls_mode"].map(wrapper).join("\n")}
git -C "$release" init -q --template= &&
  git -C "$release" add scripts/e2e/composed-workflows.sh &&
  git -C "$release" -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm fixture &&
controls_mode`,
      "workflow-production-controls-test",
      release,
      work,
      "evidence",
    ],
    {
      cwd: dir,
      stdin: "ignore",
      env: {
        HOME: dir,
        PATH: `${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
        GIT_CONFIG_NOSYSTEM: "1",
        WORKFLOW_PRODUCTION_IDENTITY_CAPTURE: identityCapture ? dir : "",
      },
    }
  );
  const outcome = join(evidence, "outcomes.txt");
  const stdout = run.stdout.toString();
  const stderr = run.stderr.toString();
  if (!existsSync(outcome)) {
    throw new Error(`Missing control verdict (exit ${run.exitCode}):\n${stdout}${stderr}`);
  }
  return {
    exit: run.exitCode,
    rows: readFileSync(outcome, "utf8").trimEnd().split("\n"),
    stderr,
    evidence,
  };
}

function expectedRows(failures: readonly (Control | "identity")[] = []): string[] {
  return ["identity" as const, ...releaseControls.map(([control]) => control)]
    .map((control) => `control-${control} ${failures.includes(control) ? "fail" : "ok"}`)
    .sort();
}

test("runs the identity control and thirteen release controls despite split assignments", () => {
  const run = runControls();
  expect(run.rows).toEqual(expectedRows());
  expect(run.exit).toBe(0);
});

test("the release controls cannot pass the run without an identity capture", () => {
  const run = runControls({ identityCapture: false });
  expect(run.rows).toEqual(expectedRows(["identity"]));
  expect(run.exit).toBe(1);
  expect(run.stderr).toContain("FAIL control-identity: exit 2;");
});

test("runs and fails the required stale-completion row when the release omits it", () => {
  const run = runControls({ omitted: "stale-completion", banner: true });
  expect(run.rows).toEqual(expectedRows(["stale-completion"]));
  expect(run.exit).toBe(1);
  expect(run.stderr).toContain("FAIL control-stale-completion: exit 2;");
  expect(readFileSync(join(run.evidence, "logs/control-stale-completion.log"), "utf8")).toContain(
    "unknown control stale-completion"
  );
});

test("a success banner cannot pass bad receipts or a nonzero exit", () => {
  const receipts = {
    "exclusive-ownership": null,
    "plan-before-start": "not JSON",
    "silent-holder": receipt("silent-holder", { complete: false }),
    "live-manager": receipt("live-manager", { control: "silent-holder" }),
    "fresh-adoption": receipt("fresh-adoption", { assertion: "fixture setup failed" }),
    "management-fence": receipt("management-fence", { failing_status: 0 }),
    "skip-acknowledgement": receipt("skip-acknowledgement", { failing_status: 1.5 }),
    "forget-skipped": receipt("forget-skipped", { failing_status: "1" }),
    "issue-wide": `null\n${receipt("issue-wide")}`,
  } satisfies Partial<Record<Control, string | null>>;
  const run = runControls({ receipts, nonzero: "both-schedulers", banner: true });
  const invalid = Object.keys(receipts) as (keyof typeof receipts)[];
  expect(run.rows).toEqual(expectedRows([...invalid, "both-schedulers"]));
  expect(run.exit).toBe(1);
  for (const control of invalid) {
    expect(run.stderr).toContain(`FAIL control-${control}: missing or invalid receipt`);
  }
  expect(run.stderr).toContain("FAIL control-both-schedulers: exit 2;");
});
