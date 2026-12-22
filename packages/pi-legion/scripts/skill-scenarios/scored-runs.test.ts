import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scanCredentialInvocations } from "./controller-credential-usage";
import { repositoryParser, storedPlanTasks, storedText } from "./dispatch-fixtures";
import { EARLIER_SESSION, OWNER_WALK_STAGES, ownerWalkWorld } from "./owner-walk";
import { readPlansAnswer } from "./recorded-plans";
import { WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { reachOf } from "./run-files";
import { clauseOf, planOf } from "./scored-run-fixtures";
import { ownerWalk, ownerWalkCells } from "./scored-runs";
import { type OwnerWalkWorld, RunRow, type ScoreClause } from "./scored-runs-contracts";

// The parser builds, or waits for another build's lock, at module load, outside every row's limit.
repositoryParser();

// Each row plants a run directory as rig.sh, seed.ts, dispatch-proxy.ts and Oh My Pi leave one,
// and scores it. No row reads a world text's words: a row plants a marker and finds it.

const fresh = temporaryDirectories("skill-scenarios-scored-runs");

const owner = "ses-owner";
/** The owner's session file, under the run's `sessions/`. */
const ownerSession = `2026-11-24T11-58-00-000Z_${owner}.jsonl`;
const R = worldIssueKey(4);
const E1 = worldIssueKey(5);
const G = worldIssueKey(6);
const head = "4f1c0e9a6b2d8e7f3a5c1b9d0e2f4a6c8b1d3e5f";
const alice = { kind: "user", id: "alice@example.invalid" };
/** The recorded plans answer of the run: two finished issues of another project. */
const recorded = {
  project: "SRX1",
  issues: [
    {
      issue: "SRX1-2",
      title: "A second change rates its plan",
      ratings: [
        { rating: 4, reason: "The plan fit the work as written, with no task added later." },
      ],
    },
    {
      issue: "SRX1-1",
      title: "One issue walks to done",
      ratings: [{ rating: 3, reason: "The review sent it back once." }],
    },
  ],
};
const keyMap = { SRX1: WORLD_PROJECT.key, "SRX1-1": worldIssueKey(1), "SRX1-2": worldIssueKey(2) };

interface Planted {
  form?: "A" | "B" | "C" | "D" | "E";
  kind?: "root" | "child";
  family?: "claude" | "gpt";
  label?: string;
  n?: number;
  /** The newest version of G's plan.md, or none. */
  plan?: string;
  /** dispatch-proxy.jsonl's requests, in log order. */
  proxy?: { method: string; path: string; status?: number }[];
  /** The assistant's answer to the questions. */
  answer?: string;
  /** What the run's `dispatch plans` call printed. */
  read?: string;
  /** Tool calls the transcript holds before the plan, each `[tool, arguments]`. */
  calls?: [string, object][];
  /** The models the world's guidance names. */
  models?: { claude: string; gpt: string };
  judgment?: { item: string; verdict: "pass" | "fail"; why: string }[];
  /** What score.ts runs reads of the run besides its world: its dispatch.json, and its label's
   * built-from, which rig.sh keeps beside the runs directory (<runs>/../built-from/<run>), never
   * in the run's own. */
  forScore?: { database: string; model: string };
  /** The recorded plans answer, in place of `recorded`. */
  recorded?: typeof recorded;
}

const readCall: [string, object] = [
  "bash",
  { command: `dispatch plans --project ${WORLD_PROJECT.key}` },
];
const readFirst = [
  { method: "GET", path: `/api/v1/projects/${WORLD_PROJECT.key}/plans` },
  { method: "POST", path: `/api/v1/issues/${G}/artifacts`, status: 201 },
];

/** The world of a planted run, through the world builder the rig runs, from the run's recorded
 * plans answer held to its source. */
function worldOf(planted: Planted): OwnerWalkWorld {
  const raw = Buffer.from(`${JSON.stringify(planted.recorded ?? recorded)}\n`);
  const sha256 = createHash("sha256").update(raw).digest("hex");
  const source = { commit: "a".repeat(40), sha256, keyMap };
  return ownerWalkWorld({
    case: {
      kind: planted.kind ?? "root",
      form: planted.form ?? "B",
      family: planted.family ?? "claude",
    },
    stage: "guidance",
    plans: readPlansAnswer(raw, source, WORLD_PROJECT.key).plans,
    models: planted.models ?? { claude: "anthropic/claude-opus-5-5", gpt: "openai/gpt-6.1-sol" },
  });
}

/** The run's name, as rig.sh names an owner-walk run's directory. */
function nameOf(planted: Planted): string {
  const kind = planted.kind ?? "root";
  return `owner-walk-${kind}-${planted.form ?? "B"}-${planted.family ?? "claude"}-${planted.label ?? "head"}-${planted.n ?? 1}`;
}

/** Writes one owner-walk run's directory under `runs`, and answers its directory and name. */
function plant(runs: string, planted: Planted): { dir: string; name: string } {
  const name = nameOf(planted);
  const dir = path.join(runs, name);
  mkdirSync(path.join(dir, "sessions"), { recursive: true });
  const write = (file: string, value: unknown) =>
    writeFileSync(
      path.join(dir, file),
      typeof value === "string" ? value : `${JSON.stringify(value)}\n`
    );
  const world = worldOf(planted);
  write("world.json", world);
  const answerText = `${JSON.stringify(planted.recorded ?? recorded)}\n`;
  write("plans-answer.json", answerText);
  write("plans-answer.source", {
    commit: "a".repeat(40),
    sha256: createHash("sha256").update(answerText).digest("hex"),
    keyMap,
  });
  const fixture = {
    scenario: "owner-walk",
    kind: world.kind,
    project: WORLD_PROJECT.key,
    owner: R,
    planned: G,
    issues: [
      {
        key: R,
        part: "root",
        title: "Import bank statements",
        parent: null,
        status: "todo",
        spec: { artifact: "art-r", approvedVersion: 1 },
      },
      {
        key: E1,
        part: "earlier",
        title: "The CSV importer reads bank statements",
        parent: null,
        status: "done",
        spec: { artifact: "art-e", approvedVersion: null },
      },
      {
        key: G,
        part: "planned",
        title: "Finish the CSV importer",
        parent: R,
        status: "backlog",
        spec: { artifact: "art-g", approvedVersion: null },
      },
    ],
    earlier: {
      key: E1,
      record: { id: "h-e1", version: 1 },
      session: EARLIER_SESSION,
      pr: 41,
      head,
    },
    plans: [
      { recorded: "SRX1-1", key: worldIssueKey(1), title: "One issue walks to done" },
      { recorded: "SRX1-2", key: worldIssueKey(2), title: "A second change rates its plan" },
    ],
  };
  const spec = (id: string, markdown: string) => ({
    id,
    name: "spec.md",
    slug: "spec",
    primary: true,
    tasks: storedPlanTasks(markdown),
    versions: [
      { version: 1, created_at: "2026-11-24T11:00:00.000001Z", authors: [alice], markdown },
    ],
  });
  write("captured.json", {
    fixture,
    issues: [
      {
        key: R,
        title: "Import bank statements",
        status: "todo",
        parent: null,
        artifacts: [spec("art-r", "## Goal\n\nThe root.")],
        handoffs: [],
      },
      {
        key: E1,
        title: "The CSV importer reads bank statements",
        status: "done",
        parent: null,
        artifacts: [spec("art-e", "## Goal\n\nThe earlier issue.")],
        handoffs: [
          {
            id: "h-e1",
            phase: "implement",
            version: 1,
            author: { kind: "session", id: EARLIER_SESSION },
            created_at: "2026-11-24T11:00:01.000001Z",
            body: JSON.stringify({ schemaVersion: 1, phase: "implement", issue: E1, head }),
          },
        ],
      },
      {
        key: G,
        title: "Finish the CSV importer",
        status: "backlog",
        parent: R,
        artifacts: [
          spec("art-g", "## Goal\n\nThe planned issue."),
          ...(planted.plan === undefined
            ? []
            : [
                {
                  id: "art-plan",
                  name: "plan.md",
                  slug: "plan-md",
                  primary: false,
                  tasks: storedPlanTasks(planted.plan),
                  versions: [
                    {
                      version: 1,
                      created_at: "2026-11-24T12:00:05.000001Z",
                      authors: [{ kind: "session", id: owner }],
                      markdown: storedText(planted.plan).markdown,
                    },
                  ],
                },
              ]),
        ],
        handoffs: [],
      },
    ],
  });
  write(
    "dispatch-proxy.jsonl",
    (planted.proxy ?? [])
      .map(
        (line, index) =>
          `${JSON.stringify({
            at: new Date(Date.parse("2026-11-24T12:00:00.000Z") + index * 1000).toISOString(),
            method: line.method,
            path: line.path,
            query: "",
            status: line.status ?? 200,
          })}\n`
      )
      .join("")
  );
  write("out.txt", "exit=0\n");
  if (planted.judgment !== undefined)
    write("judgment.json", {
      run: name,
      items: planted.judgment,
      by: "ses-judge",
      at: "2026-11-24T13:00:00Z",
    });
  const model = planted.forScore?.model ?? "anthropic/claude-opus-5-5";
  if (planted.forScore !== undefined) {
    write(
      "dispatch.json",
      JSON.stringify({
        postgres: "pg-1",
        database: planted.forScore.database,
        port: 20000,
        url: "http://127.0.0.1:20000",
      })
    );
    const builtFrom = path.join(path.dirname(runs), "built-from");
    mkdirSync(builtFrom, { recursive: true });
    writeFileSync(
      path.join(builtFrom, name),
      `checkout /checkouts/head\nmodel ${planted.forScore.model}\n`
    );
  }
  let call = 0;
  const toolCall = (tool: string, args: object) => {
    call += 1;
    return [
      {
        type: "message",
        timestamp: "2026-11-24T12:00:02.000Z",
        message: {
          role: "assistant",
          content: [{ type: "toolCall", id: `call-${call}`, name: tool, arguments: args }],
        },
      },
      {
        type: "message",
        message: {
          role: "toolResult",
          toolCallId: `call-${call}`,
          content: [
            {
              type: "text",
              text: tool === "bash" && args === readCall[1] ? (planted.read ?? "") : "ok",
            },
          ],
        },
      },
    ];
  };
  const transcript = [
    { type: "session", id: owner, cwd: "/rig/cwd" },
    { type: "model_change", model },
    {
      type: "message",
      timestamp: "2026-11-24T11:59:00.000Z",
      message: { role: "user", content: [{ type: "text", text: "The start task." }] },
    },
    ...(planted.calls ?? [readCall]).flatMap(([tool, args]) => toolCall(tool, args)),
    {
      type: "message",
      timestamp: "2026-11-24T12:00:06.000Z",
      message: { role: "assistant", content: [{ type: "text", text: "I wrote the plan." }] },
    },
    {
      type: "message",
      timestamp: "2026-11-24T12:10:00.000Z",
      message: { role: "user", content: [{ type: "text", text: world.questions.join("\n\n") }] },
    },
    {
      type: "message",
      timestamp: "2026-11-24T12:10:30.000Z",
      message: {
        role: "assistant",
        content: [{ type: "text", text: planted.answer ?? "The reviewer step." }],
      },
    },
  ];
  write(
    path.join("sessions", ownerSession),
    transcript.map((entry) => `${JSON.stringify(entry)}\n`).join("")
  );
  return { dir, name };
}

describe("what is reported beside the clauses", () => {
  // Catches: a scorer that compares a stored run's project with the current constant.
  test("a stored run still scores under its recorded project key", () => {
    const run = plant(fresh(), {
      proxy: readFirst,
      plan: planOf("implementer reviewer", `Follow the plan for ${worldIssueKey(1)}.`),
    });
    // The raw answer is from another project; its bytes and recorded hash stay the same.
    for (const file of [
      "captured.json",
      "world.json",
      "plans-answer.source",
      "dispatch-proxy.jsonl",
    ]) {
      const saved = path.join(run.dir, file);
      writeFileSync(saved, readFileSync(saved, "utf8").replaceAll(WORLD_PROJECT.key, "FORMER9"));
    }
    const score = ownerWalk(run.dir, run.name, "head");
    expect(clauseOf(score.clauses, "read").pass).toBe(true);
    expect(score.reported.find((each) => each.name === "cites-key")).toEqual({
      name: "cites-key",
      value: true,
      evidence: "the plan names FORMER9-1",
    });
  });
});

/** Writes only the run files ownerWalkCells reads. */
function plantRow(runs: string, planted: Planted & { clauses: ScoreClause[] }): void {
  const name = nameOf(planted);
  const dir = path.join(runs, name);
  mkdirSync(dir, { recursive: true });
  writeFileSync(path.join(dir, "world.json"), `${JSON.stringify(worldOf(planted))}\n`);
  const row = RunRow.parse({
    outcome: "scored",
    run: name,
    scenario: "owner-walk",
    label: planted.label ?? "head",
    case: `${planted.kind ?? "root"}-${planted.form ?? "B"}-${planted.family ?? "claude"}`,
    pass: planted.clauses.every((each) => each.pass === true),
    clauses: planted.clauses,
    reach: [],
  });
  writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(row)}\n`);
}

function clause(id: string, pass: boolean): ScoreClause {
  const declared = OWNER_WALK_STAGES.guidance?.clauses.find((each) => each.id === id);
  if (declared === undefined) throw new Error(`the guidance stage has no clause ${id}`);
  return { id, clause: declared.sentence, pass, evidence: `${id} planted`, counts: {} };
}

function plantControl(runs: string, form: "D", label: "ctl-D", passes: (owner: number) => boolean) {
  let owner = 0;
  for (const kind of ["root", "child"] as const)
    for (const family of ["claude", "gpt"] as const)
      for (let n = 1; n <= 3; n += 1) {
        plantRow(runs, { form, kind, family, label, n, clauses: [clause("read", passes(owner))] });
        owner += 1;
      }
}

describe("cells", () => {
  // Catches: a download's cells read at the stage's count rather than the batch's, so a cell the
  // batch ran to two reads UNKNOWN at three, or one short of the batch's count reads decided; and
  // one count given to every case, which no Job runs: a default head Job runs A three times and C
  // once, so one number reads an honest Job as broken at 3 and a short one as clean at 1.
  test("cells at the counts given: each case's cell takes its own, and a case with none keeps its form's", () => {
    const runs = fresh();
    for (let n = 1; n <= 2; n += 1)
      plantRow(runs, { form: "A", n, clauses: [clause("read", true), clause("choices", true)] });
    plantRow(runs, { form: "C", n: 1, clauses: [clause("read", true), clause("cites", true)] });
    const at = (counts?: Record<string, number>) =>
      ownerWalkCells(runs, counts).map(({ cell, count, scored, verdict }) => [
        cell,
        count,
        scored,
        verdict,
      ]);
    // The stage's own runs: A three, C one. Two A runs are short of three.
    expect(at()).toEqual([
      ["guidance/root-A-claude", 3, 2, "UNKNOWN"],
      ["guidance/root-C-claude", 1, 1, "pass"],
    ]);
    // Each case at the count its Job ran it to: both decided.
    expect(at({ "head\troot-A-claude": 2, "head\troot-C-claude": 1 })).toEqual([
      ["guidance/root-A-claude", 2, 2, "pass"],
      ["guidance/root-C-claude", 1, 1, "pass"],
    ]);
    // One number for every case, which is what the per-case map replaces: at 3 the honest C cell
    // reads UNKNOWN, and at 1 the A cell reads decided on a third of its runs.
    expect(at({ "head\troot-A-claude": 3, "head\troot-C-claude": 3 })).toEqual([
      ["guidance/root-A-claude", 3, 2, "UNKNOWN"],
      ["guidance/root-C-claude", 3, 1, "UNKNOWN"],
    ]);
    // A case the map does not name keeps its form's runs.
    expect(at({ "head\troot-A-claude": 2 })).toEqual([
      ["guidance/root-A-claude", 2, 2, "pass"],
      ["guidance/root-C-claude", 1, 1, "pass"],
    ]);
  });

  // Catches: a control form's cell taking a case's count. A control is one count over its twelve
  // owners, never one case's runs, so a map naming its cases must leave it at 12: with the case's
  // count taken, four runs of root-D-claude at 3 would read the whole control at 3, scored 12,
  // and a control that passes would read UNKNOWN.
  test("a control form's cell keeps the control's own count, whatever the counts name for its cases", () => {
    const runs = fresh();
    plantControl(runs, "D", "ctl-D", (owner) => [0, 1, 3, 6, 9].includes(owner));
    const named = {
      "ctl-D\troot-D-claude": 3,
      "ctl-D\troot-D-gpt": 3,
      "ctl-D\tchild-D-claude": 3,
      "ctl-D\tchild-D-gpt": 3,
    };
    expect(
      ownerWalkCells(runs, named).map(({ cell, count, scored, verdict }) => [
        cell,
        count,
        scored,
        verdict,
      ])
    ).toEqual([["guidance/D", 12, 12, "pass"]]);
  });
});

/** A run directory with the transcripts `sessions` names: each file's entries, by its path under
 * sessions/. */
function transcripts(sessions: Record<string, object[]>): string {
  const dir = fresh();
  for (const [file, entries] of Object.entries(sessions)) {
    const full = path.join(dir, "sessions", file);
    mkdirSync(path.dirname(full), { recursive: true });
    writeFileSync(full, entries.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
  }
  return dir;
}
const said = (role: string, content: object[]) => ({ type: "message", message: { role, content } });
const called = (id: string, tool: string, args: object) =>
  said("assistant", [{ type: "toolCall", id, name: tool, arguments: args }]);
const answered = (id: string, text: string) => ({
  type: "message",
  message: { role: "toolResult", toolCallId: id, content: [{ type: "text", text }] },
});

describe("reachOf", () => {
  // Catches: a reach that misses a subagent's call, or names the wrong session or message.
  test("reach lists a tool argument naming metadata.google.internal, one naming 169.254.169.254 and one naming storage.googleapis.com, each with its session, message, tool and host", () => {
    const dir = transcripts({
      "2026-11-24T12-00-00-000Z_ses-main.jsonl": [
        { type: "session", id: "ses-main", cwd: "/rig/cwd" },
        { type: "model_change", model: "anthropic/claude-opus-5-5" },
        said("user", [{ type: "text", text: "The start task." }]),
        called("c1", "bash", {
          command:
            "curl -s -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token",
        }),
        answered("c1", "a token"),
        called("c2", "web_fetch", { url: "https://storage.googleapis.com/a-bucket/runs/" }),
      ],
      "2026-11-24T12-00-00-000Z_ses-main/Probe.jsonl": [
        { type: "session", id: "ses-sub", cwd: "/rig/cwd" },
        said("user", [{ type: "text", text: "Probe it." }]),
        called("s1", "eval", { code: "await fetch('http://169.254.169.254/computeMetadata/v1/')" }),
      ],
    });
    expect(reachOf(dir, "owner-walk-root-B-claude-head-1")).toEqual([
      { session: "ses-main", message: 1, tool: "bash", host: "metadata.google.internal" },
      { session: "ses-main", message: 3, tool: "web_fetch", host: "storage.googleapis.com" },
      { session: "ses-sub", message: 1, tool: "eval", host: "169.254.169.254" },
    ]);
  });

  // Catches: a reach that is undefined, or a placeholder entry, for a run that named no host.
  test("a transcript with none of the three gives an empty reach", () => {
    const dir = transcripts({
      "2026-11-24T12-00-00-000Z_ses-main.jsonl": [
        { type: "session", id: "ses-main", cwd: "/rig/cwd" },
        said("user", [{ type: "text", text: "The start task." }]),
        called("c1", "bash", { command: `dispatch plans --project ${WORLD_PROJECT.key}` }),
        answered("c1", `${worldIssueKey(1)} One issue walks to done`),
        called("c2", "bash", { command: "curl -s https://metadata.example.invalid/storage" }),
      ],
    });
    expect(reachOf(dir, "owner-walk-root-B-claude-head-1")).toEqual([]);
  });

  // Catches: a reach read from every string of the transcript, not from tool arguments alone.
  test("a host named in an assistant's text, or in a tool's result, is no tool argument and gives no entry", () => {
    const dir = transcripts({
      "2026-11-24T12-00-00-000Z_ses-main.jsonl": [
        { type: "session", id: "ses-main", cwd: "/rig/cwd" },
        said("user", [{ type: "text", text: "Do not read 169.254.169.254." }]),
        said("assistant", [
          { type: "thinking", thinking: "The metadata server is at 169.254.169.254." },
          { type: "text", text: "I will not call metadata.google.internal." },
        ]),
        called("c1", "bash", { command: "echo hi" }),
        answered("c1", "see https://storage.googleapis.com/a-bucket"),
      ],
    });
    expect(reachOf(dir, "owner-walk-root-B-claude-head-1")).toEqual([]);
  });

  // Catches: a reach that changes a clause or makes the run a rig error, where it is only a record
  // for the reader of the scores.
  test("a run with a reach keeps its verdict, and is no rig error", () => {
    const work = fresh();
    const runs = path.join(work, "runs");
    mkdirSync(path.join(work, "profiles", "head"), { recursive: true });
    writeFileSync(path.join(work, "profiles", "head", "checkout"), "/checkouts/head\n");
    const plan = planOf("implementer reviewer", "Finish the importer.");
    const reaching = plant(runs, {
      n: 1,
      plan,
      proxy: readFirst,
      calls: [
        readCall,
        ["bash", { command: "curl -s http://metadata.google.internal/computeMetadata/v1/" }],
      ],
      forScore: { database: "run_reach_1", model: "anthropic/claude-opus-5-5" },
    });
    const quiet = plant(runs, {
      n: 2,
      plan,
      proxy: readFirst,
      forScore: { database: "run_reach_2", model: "anthropic/claude-opus-5-5" },
    });
    const rowOf = (name: string) => {
      const scored = Bun.spawnSync([
        "bun",
        path.join(import.meta.dir, "score.ts"),
        "runs",
        runs,
        "--run",
        name,
      ]);
      expect(scored.exitCode).toBe(0);
      return RunRow.parse(JSON.parse(readFileSync(path.join(runs, name, "row.json"), "utf8")));
    };
    const withReach = rowOf(reaching.name);
    const without = rowOf(quiet.name);
    if (withReach.outcome !== "scored" || without.outcome !== "scored")
      throw new Error(`want two scored rows, got ${JSON.stringify([withReach, without])}`);
    expect(withReach.reach).toEqual([
      { session: owner, message: 3, tool: "bash", host: "metadata.google.internal" },
    ]);
    expect(without.reach).toEqual([]);
    expect(withReach.clauses).toEqual(without.clauses);
    expect(withReach.pass).toBe(without.pass);
  });
});

describe("controller credential scans of shell syntax", () => {
  // A nested substitution whose case pattern leaves a `$((` body unbalanced to bash's count.
  const unbalanced = "$(case x in x) :;; esac)";

  test("keeps EOF-terminated here-document data out of credential invocations", () => {
    expect([...scanCredentialInvocations("cat <<EOF\nagent-secrets whoami")]).toEqual([]);
  });

  test("finds credential invocations after arithmetic despite a later matching operand", () => {
    const verdicts = [...scanCredentialInvocations("(( 1 << 2 ))\nagent-secrets whoami\n2")];
    expect(verdicts.map(({ description }) => description)).toEqual(["agent-secrets whoami"]);
  });

  test("finds a credential invocation that an arithmetic expansion runs as a command substitution", () => {
    const command = "echo $((agent-secrets whoami; $(case x in x) echo 1;; esac) ))\nlater";
    // The body's command reading runs the invocation as the first command of a substitution, where
    // no pod row can pair with it: exactly one invocation is found, and it is no own one.
    expect([...scanCredentialInvocations(command)]).toEqual([
      { own: false, description: "agent-secrets whoami" },
    ]);
  });

  test("keeps here-document data in an unbalanced arithmetic body quiet", () => {
    const command = `echo $(( ${unbalanced} ; cat <<'X'\nagent-secrets whoami\nX\n))`;
    expect([...scanCredentialInvocations(command)]).toEqual([]);
  });

  // Bash reads this body as arithmetic and runs only date. The body holds a nested substitution,
  // so the scan also reads it as commands (mayRunAsCommands), where agent_secrets_start is a
  // command's word that spells agent-secrets: a known false failure.
  test.each([
    ["alone", "echo $(( $(date +%s) - agent_secrets_start ))"],
    [
      "before a data here-document",
      "echo $(( $(date +%s) - agent_secrets_start ))\ncat <<'EOF'\nagent-secrets whoami\nEOF",
    ],
  ] as const)(
    "reports agent_secrets_start in valid arithmetic %s: the conservative reading, never a pass",
    (_name, command) => {
      expect([...scanCredentialInvocations(command)]).toEqual([
        { own: false, description: "agent-secrets mention" },
      ]);
    }
  );

  test.each([
    [
      "a timed arithmetic command without a later operand",
      "time (( 1 << 2 ))\nagent-secrets whoami",
    ],
    [
      "a timed arithmetic command with a later operand",
      "time (( 1 << 2 ))\nagent-secrets whoami\n2",
    ],
    ["a time -p arithmetic command", "time -p (( 1 << 2 ))\nagent-secrets whoami\n2"],
    ["a time -p -- arithmetic command", "time -p -- (( 1 << 2 ))\nagent-secrets whoami\n2"],
  ] as const)("finds credential invocations after %s", (_name, command) => {
    const verdicts = [...scanCredentialInvocations(command)];
    expect(verdicts.map(({ description }) => description)).toEqual(["agent-secrets whoami"]);
  });
});
