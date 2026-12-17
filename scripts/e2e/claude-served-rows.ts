#!/usr/bin/env bun
// The driver of scripts/e2e/claude-served-rows.sh, which builds and starts the stack and runs
// this with its stack.json. It serves the Messages stand-in and the store proxy, opens Chromium,
// and runs each selected row under each pin, each row on sessions of its own. It writes the run's
// record (proof.jsonl), each row's evidence under rows/<row>-<pin>/, and report.json and
// report.md, each row's verdict with the values it was judged on.
//
//   bun scripts/e2e/claude-served-rows.ts --list-rows
//   bun scripts/e2e/claude-served-rows.ts --check-rows [--rows <row>[,<row>…]]
//   bun scripts/e2e/claude-served-rows.ts --control-rows <control>
//   bun scripts/e2e/claude-served-rows.ts --stack <stack.json> --pins <pin>[,<pin>] [--rows <row>[,<row>…]]
import { writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { join } from "node:path";
import type { BrowserType } from "../../packages/dispatch/node_modules/@playwright/test";
import {
  answerIdless,
  answerResumeOverlap,
  answerResumeOverlapOpen,
  answerResumePlain,
} from "./lib/served-rows-answer";
import {
  clock,
  holds,
  idleControls,
  idleUndecided,
  sendToHandoff,
} from "./lib/served-rows-durability";
import { heldUndecidedBehind } from "./lib/served-rows-held";
import { loadStream } from "./lib/served-rows-load";
import { goneNeverHanded, goneUndecided, undecidedLive } from "./lib/served-rows-notlost";
import { Provider } from "./lib/served-rows-provider";
import {
  unrecordedLocalStop,
  unrecordedRefused,
  unrecordedStopped,
} from "./lib/served-rows-refusals";
import { RowContext } from "./lib/served-rows-run";
import { transcriptSyncDisplay } from "./lib/served-rows-seams";
import {
  PERSON,
  pgUrl,
  RowFailure,
  RunRecord,
  readStack,
  rowDirectory,
} from "./lib/served-rows-stack";
import { StoreProxy } from "./lib/served-rows-store";
import { Dispatch } from "./lib/served-rows-view";

interface Row {
  name: string;
  check: string;
  // The row of the check's procedure (plan-mechanism, "Check procedures") the row runs.
  procedure: string;
  // Whether the timing of Claude Code's hooks matters to the row's claim. The stack runs no
  // daemon, so claude-envoy offers no legion_phase_hook tool and the role plugin's
  // UserPromptSubmit and Stop hooks fail at once (non-blocking), where a pod's hooks take as long
  // as the daemon's answer.
  hooks: string;
  run: (ctx: RowContext) => Promise<void>;
}

const ROWS: Row[] = [
  {
    name: "send-to-handoff",
    check: "c-output-durability",
    procedure: "Send to handoff",
    hooks:
      "the witness only: Claude Code's echo comes after its UserPromptSubmit hooks, so a slower hook raises the echo's bound, never the bridge's write; a pass stands",
    run: sendToHandoff,
  },
  {
    name: "idle-controls",
    check: "c-output-durability",
    procedure: "Idle controls",
    hooks: "no: every claim is judged after the turn's end, which the bridge's turns watch reports",
    run: idleControls,
  },
  {
    name: "idle-undecided",
    check: "c-output-durability",
    procedure: "Idle controls: Sends held behind an undecided input, from its 30 s bound",
    hooks: "no: Claude Code is frozen through every claim",
    run: idleUndecided,
  },
  {
    name: "clock",
    check: "c-output-durability",
    procedure: "Clock",
    hooks:
      "no: the clock runs from the provider's handoff to the draw, after the hooks of the prompt",
    run: clock,
  },
  {
    name: "holds",
    check: "c-output-durability",
    procedure: "Holds",
    hooks: "no: the hold is the capture's, on the answer's way from the provider to Claude Code",
    run: holds,
  },
  {
    name: "held-undecided-behind",
    check: "c-held-status-view",
    procedure: "L0 to L4, L-reason, L-count",
    hooks: "no: Claude Code is frozen through every held claim",
    run: heldUndecidedBehind,
  },
  {
    name: "unrecorded-refused",
    check: "c-unrecorded-refusals",
    procedure: "refused frame_unrecorded, held, no notice, once after the store returns",
    hooks: "no: the refusals are the bridge's, before any handoff",
    run: unrecordedRefused,
  },
  {
    name: "unrecorded-stopped",
    check: "c-unrecorded-refusals",
    procedure: "a Stop withdraws the Send refused unrecorded",
    hooks:
      "no: the Send is refused before any handoff, and the Stop is pressed while the answer is held",
    run: unrecordedStopped,
  },
  {
    name: "gone-undecided",
    check: "c-not-lost-local",
    procedure: "(13) the no-resume kill before take evidence",
    hooks: "no: Claude Code is frozen from before the handoff to the kill",
    run: goneUndecided,
  },
  {
    name: "gone-never-handed",
    check: "c-not-lost-local",
    procedure: "(13) the no-resume G row",
    hooks: "no: G waits in the bridge behind F's stalled answer until the kill",
    run: goneNeverHanded,
  },
  {
    name: "undecided-live",
    check: "c-not-lost-local",
    procedure: "(12) L2: undecided at its bound, through a reload and past the deadline",
    hooks: "no: Claude Code is frozen through every claim",
    run: undecidedLive,
  },
  {
    name: "answer-idless",
    check: "c-recovery-answer-live",
    procedure: "L1",
    hooks:
      "no: the claims are of what the page and Dispatch's history show once the answer is written",
    run: answerIdless,
  },
  {
    name: "answer-resume-plain",
    check: "c-recovery-answer-live",
    procedure: "L1's comparison: the resume with no fixture",
    hooks: "no: as L1",
    run: answerResumePlain,
  },
  {
    name: "answer-resume-overlap",
    check: "c-recovery-answer-live",
    procedure:
      "L1's comparison: the resume of a bridge killed alone, the old Claude Code still ending",
    hooks: "no: as L1",
    run: answerResumeOverlap,
  },
  {
    name: "answer-resume-overlap-open",
    check: "c-recovery-answer-live",
    procedure: "L1's comparison: as the overlap row, with the page kept open across the restart",
    hooks: "no: as L1",
    run: answerResumeOverlapOpen,
  },
  {
    name: "transcript-sync-display",
    check: "c-output-durability",
    procedure: "Transcript-sync: what the Send shows when every sync of the transcript fails",
    hooks: "no: what F shows follows the bridge's syncs and its take evidence",
    run: transcriptSyncDisplay,
  },
  {
    name: "unrecorded-local-stop",
    check: "c-unrecorded-refusals",
    procedure:
      "rows 5 and 6: the record in the local file alone, a Stop, a restart with the store down",
    hooks:
      "no: the Send is refused before any handoff, and the Stop is pressed while the answer is held",
    run: unrecordedLocalStop,
  },
  {
    name: "load-stream",
    check: "c-output-durability",
    procedure: "Load (b): 200 Sends taken by their echo while one delivery stays owed",
    hooks: "no: the sizes are the journal's, sampled between turns",
    run: loadStream,
  },
];

// Each control is a patch under claude-served-rows/controls/ that the shell applies to the
// checkout before it builds the stack, and the rows it must fail.
const CONTROLS: Record<string, string[]> = {
  "handoff-delay": ["send-to-handoff"],
  "undecided-unreasoned": ["held-undecided-behind"],
  "relay-counts-unrecorded": ["unrecorded-refused"],
  "stop-skips-unrecorded": ["unrecorded-stopped"],
  "no-handoff-record": ["gone-undecided"],
  "handoff-before-queue": ["gone-never-handed"],
  "unwritten-offers-retry": ["undecided-live", "gone-undecided"],
  "idless-rejected": ["answer-idless"],
  "idless-new-identity": ["answer-idless"],
  "recovery-active-leaf": ["answer-idless"],
  "idle-stop-offered": ["idle-controls", "idle-undecided"],
  "ended-turn-press-stops": ["idle-controls", "idle-undecided"],
  "capture-delay": ["clock"],
  "capture-never-holds": ["holds"],
  "capture-holds-later": ["holds"],
  "sync-error-ignored": ["transcript-sync-display"],
  "stop-names-before-durable": ["unrecorded-local-stop"],
  "rewrite-keeps-all": ["load-stream"],
};

function flag(args: string[], name: string): string | undefined {
  const at = args.indexOf(name);
  return at >= 0 ? args[at + 1] : undefined;
}

function selected(args: string[]): Row[] {
  const names = flag(args, "--rows")?.split(",") ?? ROWS.map((row) => row.name);
  const unknown = names.filter((name) => !ROWS.some((row) => row.name === name));
  if (unknown.length > 0)
    throw new Error(
      `no row ${unknown.join(", ")}; the rows are ${ROWS.map((row) => row.name).join(", ")}`
    );
  return ROWS.filter((row) => names.includes(row.name));
}

const args = process.argv.slice(2);
if (args.includes("--list-rows")) {
  for (const row of ROWS) console.log(`${row.name}\t${row.check}\t${row.procedure}`);
  process.exit(0);
}
if (args.includes("--check-rows")) {
  selected(args);
  process.exit(0);
}
const controlName = flag(args, "--control-rows");
if (controlName !== undefined) {
  const rows = CONTROLS[controlName];
  if (!rows) process.exit(1);
  console.log(rows.join(","));
  process.exit(0);
}

const stackPath = flag(args, "--stack");
const pins = flag(args, "--pins")?.split(",");
if (!stackPath || !pins) throw new Error("--stack and --pins are required");
const rows = selected(args);
const stack = readStack(stackPath);
const record = new RunRecord(join(stack.evidence, "proof.jsonl"));
const provider = new Provider(join(stack.evidence, "provider.jsonl"));
const storeUrl = pgUrl(stack.storeDsn);
const store = new StoreProxy(
  storeUrl.hostname === "localhost" ? "127.0.0.1" : storeUrl.hostname,
  Number(storeUrl.port || "5432"),
  join(stack.evidence, "store.jsonl")
);
const dispatch = new Dispatch(stack);
const require = createRequire(join(stack.root, "packages/dispatch/package.json"));
const { chromium }: { chromium: BrowserType } = require("@playwright/test");

interface Verdict {
  row: string;
  check: string;
  procedure: string;
  hooks: string;
  pin: string;
  verdict: "pass" | "fail";
  assertion?: string;
  error?: string;
  startedAt: number;
  endedAt: number;
  dir: string;
  facts: Record<string, unknown>;
}
const verdicts: Verdict[] = [];

provider.start();
await store.start();
const browser = await chromium.launch(stack.chromium ? { executablePath: stack.chromium } : {});
const context = await browser.newContext({
  extraHTTPHeaders: { "X-Dispatch-User": PERSON },
  viewport: { width: 1280, height: 1000 },
});
record.emit({
  kind: "run-start",
  head: stack.head,
  control: stack.control,
  pins,
  rows: rows.map((row) => ({ name: row.name, hooks: row.hooks })),
  departures: [
    "no daemon: claude-envoy offers no legion_phase_hook tool, so the role plugin's UserPromptSubmit and Stop hooks fail at once with 'Unsupported Envoy tool: legion_phase_hook' (exit 1, non-blocking); each row's hooks field says whether that timing matters to its claim",
  ],
  provider: provider.url,
  store: store.port,
});
try {
  for (const pin of pins) {
    for (const row of rows) {
      const dir = rowDirectory(stack, pin, row.name);
      const ctx = new RowContext(
        stack,
        pin,
        row.name,
        dir,
        record,
        provider,
        store,
        dispatch,
        context
      );
      const startedAt = Date.now();
      record.emit({ kind: "row-start", row: row.name, pin });
      let verdict: Verdict["verdict"] = "pass";
      let assertion: string | undefined;
      let error: string | undefined;
      try {
        await row.run(ctx);
      } catch (thrown) {
        verdict = "fail";
        if (thrown instanceof RowFailure) {
          assertion = thrown.assertion;
          ctx.facts.failed = thrown.detail;
        } else {
          error = thrown instanceof Error ? (thrown.stack ?? thrown.message) : String(thrown);
        }
      }
      await ctx
        .finish()
        .catch((finishError: unknown) =>
          record.emit({ kind: "row-finish-failed", row: row.name, pin, error: String(finishError) })
        );
      const result: Verdict = {
        row: row.name,
        check: row.check,
        procedure: row.procedure,
        hooks: row.hooks,
        pin,
        verdict,
        assertion,
        error,
        startedAt,
        endedAt: Date.now(),
        dir,
        facts: ctx.facts,
      };
      verdicts.push(result);
      // A failed row's values, cut short, so the run's log alone says what it was judged on.
      const detail = verdict === "fail" ? JSON.stringify(ctx.facts).slice(0, 4000) : undefined;
      record.emit({ kind: "row-end", row: row.name, pin, verdict, assertion, error, detail });
    }
  }
} finally {
  await context.close().catch(() => {});
  await browser.close().catch(() => {});
  provider.stop();
  store.stop();
}

writeFileSync(
  join(stack.evidence, "report.json"),
  `${JSON.stringify({ head: stack.head, control: stack.control, verdicts }, null, 2)}\n`
);
const lines = [
  `# Served rows at ${stack.head}${stack.control ? `, control ${stack.control}` : ""}`,
  "",
  "| row | check | procedure | pin | verdict | failed on | seconds | hook timing matters |",
  "| :--- | :--- | :--- | :--- | :--- | :--- | ---: | :--- |",
  ...verdicts.map(
    (v) =>
      `| ${v.row} | ${v.check} | ${v.procedure} | ${v.pin} | ${v.verdict} | ${(v.assertion ?? v.error?.split("\n")[0] ?? "").replaceAll("|", "/")} | ${Math.round((v.endedAt - v.startedAt) / 1000)} | ${v.hooks} |`
  ),
];
writeFileSync(join(stack.evidence, "report.md"), `${lines.join("\n")}\n`);
console.log(lines.join("\n"));
for (const v of verdicts)
  console.log(
    `served row ${v.row} on ${v.pin}: ${v.verdict.toUpperCase()}${v.assertion ? ` (${v.assertion})` : v.error ? ` (${v.error.split("\n")[0]})` : ""}`
  );
process.exit(verdicts.every((v) => v.verdict === "pass") ? 0 : 1);
