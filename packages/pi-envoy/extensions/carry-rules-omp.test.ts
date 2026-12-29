import { expect, test } from "bun:test";
import { readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { foldReducer } from "@legion/pi-shared/session-reducers";
import { OLDER_ENTRIES_RULE } from "@legion/pi-shared/test/compacted-session";
import { newestMessage, writeStandinProfile } from "@legion/pi-shared/test/omp-harness";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { todoPlanReducer } from "../src/agent-stream-work";
import { STALE_ASK_LEDGERS } from "../src/stale-ask-ledgers";
import { records, withoutResume } from "../test/resume-host-fixture";
import {
  ASK_ID,
  at,
  binary,
  createStaleAskFixture,
  HOUR,
  isReminder,
  skipped,
  T,
} from "../test/stale-asks-omp-fixture";

const { staleSession } = createStaleAskFixture();
const makeDirectory = temporaryDirectories("carry-rules-omp");

const LEDGER = "envoy-stale-asks-prompted";
const FILLER = "carry-rules-filler";
const WITNESS = "carry-rules-witness";
const UNCARRIED_KINDS = ["advisor-gate", "advisor-gate-record", "envoy-host-record"];
const OTHER_SESSION = "another-session";
const TODO_LIST = [{ name: "Plan", tasks: [{ content: "Seed the ledgers", status: "completed" }] }];
const COMPACTION = [
  "compaction:",
  "  keepRecentTokens: 1",
  "  methodOrder: [soft]",
  "  enabled: false",
];

const seeder = `import { appendFileSync } from "node:fs";
export default function carryRulesSeeder(pi) {
  pi.registerCarryRule(${JSON.stringify(FILLER)}, "none");
  const seed = (name, append) =>
    pi.registerTool({
      name,
      label: name,
      description: "Append the case's entries to the session",
      parameters: pi.zod.object({}),
      execute: async (_id, _params, _signal, _onUpdate, context) => {
        append(context.sessionManager.getSessionId());
        return { content: [{ type: "text", text: "Seeded." }] };
      },
    });
  seed("seed_ledgers", (session) => {
    for (let index = 0; index < 20; index++) {
      pi.appendEntry(${JSON.stringify(FILLER)}, { index, text: "x".repeat(64 * 1024) });
    }
    pi.appendEntry(${JSON.stringify(LEDGER)}, { session_id: ${JSON.stringify(OTHER_SESSION)}, prompted: {} });
    pi.appendEntry(${JSON.stringify(LEDGER)}, { session_id: session, prompted: "no ledger" });
    pi.appendEntry("user_todo_edit", { phases: ${JSON.stringify(TODO_LIST)} });
  });
  seed("seed_uncarried_kinds", () => {
    pi.appendEntry("advisor-gate", { toolCallId: "call-1", tool: "dispatch", decision: "allow" });
    pi.appendEntry("advisor-gate-record", { toolCallId: "call-1", tool: "dispatch", recordError: "unavailable" });
    pi.appendEntry("envoy-host-record", { records: [] });
    pi.appendEntry(${JSON.stringify(WITNESS)}, { toolCallId: "call-1" });
  });
  pi.on("agent_start", (_event, context) => {
    appendFileSync(
      process.env.CARRY_RULES_LOADS,
      JSON.stringify(context.sessionManager.isHistoryLoaded?.() ?? null) + "\\n"
    );
  });
}
`;

interface ResumeRecord {
  readonly carried: readonly { readonly entry: Record<string, unknown> }[];
  readonly reducers: { readonly states: Readonly<Record<string, string>> };
}

function reducerState(record: ResumeRecord, id: string): unknown {
  const encoded = record.reducers.states[id];
  if (encoded === undefined) return undefined;
  return JSON.parse(
    Buffer.from(Bun.zstdDecompressSync(Buffer.from(encoded, "base64"))).toString("utf8")
  );
}

async function compactedSession(
  seeds: Readonly<Record<number, string>>,
  prompts: number,
  sessionReducerReads: 1 | "absent" = 1
) {
  const loads = path.join(makeDirectory("loads"), "history-loaded.jsonl");
  await writeFile(loads, "");
  const session = await staleSession(binary(), {
    extension: seeder,
    sessionReducerReads,
    env: { CARRY_RULES_LOADS: loads },
    reply: (step, turn) => {
      const tool = seeds[step];
      return turn === 0 && tool !== undefined
        ? [{ type: "tool_use", name: tool, input: {} }]
        : undefined;
    },
  });
  const id = String((await session.command({ type: "get_state" })).sessionId);
  for (let step = 1; step <= prompts; step++) {
    session.state.asOf = step === 1 ? T : step === 2 ? at(24 * HOUR) : undefined;
    await session.prompt(`Question ${step}.`);
  }
  await session.end();
  await writeStandinProfile(path.join(path.dirname(session.sessions), "home"), session.base, [
    ...COMPACTION,
  ]);
  await session.restart();
  await session.command({ type: "compact", customInstructions: "Keep the current task." });
  await session.end();

  const files = (await readdir(session.sessions, { recursive: true })).filter((file) =>
    file.endsWith(".jsonl")
  );
  expect(files).toHaveLength(1);
  const file = path.join(session.sessions, files[0] as string);
  const compacted = await readFile(file, "utf8");
  const entries = records(compacted);
  const compaction = entries.findLast((entry) => entry.type === "compaction");
  const record = compaction?.resume as ResumeRecord | undefined;
  if (record === undefined) throw new Error("the compaction wrote no resume record");
  const cut = entries.findIndex((entry) => entry.id === compaction?.firstKeptEntryId);
  return { session, id, file, loads, compacted, entries, record, cut };
}

async function ledgerSession(sessionReducerReads?: 1 | "absent") {
  const compacted = await compactedSession({ 3: "seed_ledgers" }, 4, sessionReducerReads);
  const { entries, id, cut } = compacted;
  const ledgers = entries.filter((entry) => entry.type === "custom" && entry.customType === LEDGER);
  expect(ledgers.map(({ data }) => data)).toEqual([
    { session_id: id, prompted: { [ASK_ID]: T } },
    { session_id: id, prompted: { [ASK_ID]: at(24 * HOUR) } },
    { session_id: OTHER_SESSION, prompted: {} },
    { session_id: id, prompted: "no ledger" },
  ]);
  for (const ledger of ledgers) expect(entries.indexOf(ledger)).toBeLessThan(cut);
  return compacted;
}

test.skipIf(skipped)(
  "a compaction's record carries no stale-ask ledger, and its reducer states hold each session's newest valid one and the newest to-do list",
  async () => {
    const { record, entries, cut, id } = await ledgerSession();
    const beforeCut = entries.slice(0, cut);

    expect(record.carried.filter(({ entry }) => entry.customType === LEDGER)).toEqual([]);
    const stored = reducerState(record, STALE_ASK_LEDGERS.id);
    expect(stored).toEqual(foldReducer(STALE_ASK_LEDGERS, beforeCut, beforeCut));
    expect(stored).toEqual({
      ledgers: { [id]: { [ASK_ID]: at(24 * HOUR) }, [OTHER_SESSION]: {} },
    });
    const todoPlan = todoPlanReducer((operation) => new Error(operation));
    const list = reducerState(record, todoPlan.id);
    expect(list).toEqual(foldReducer(todoPlan, beforeCut, beforeCut));
    expect(list).toMatchObject({ plan: [{ content: "Seed the ledgers", phase: "Plan" }] });
  }
);

async function resumeWith(
  { session, file, loads }: Awaited<ReturnType<typeof compactedSession>>,
  text: string
) {
  await writeFile(file, text);
  await writeFile(loads, "");
  await session.restart();
  const reminded: string[][] = [];
  for (const asOf of [at(25 * HOUR), at(48 * HOUR)]) {
    session.state.asOf = asOf;
    await session.prompt("Resumed question.");
    reminded.push(
      session
        .stepOf(session.state.step)
        .turns.filter(isReminder)
        .flatMap((turn) => (newestMessage(turn.request.body).includes(ASK_ID) ? [ASK_ID] : []))
    );
  }
  session.state.asOf = undefined;
  await session.prompt("Last question.");
  await session.end();
  const loaded = (await readFile(loads, "utf8"))
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as unknown);
  return { loaded, reminded };
}

test.skipIf(skipped)(
  "a session resumed from its newest compaction makes the turn-end reminder a full read makes, without loading the entries before the cut",
  async () => {
    const compacted = await ledgerSession();
    const resumed = await resumeWith(compacted, compacted.compacted);
    expect(compacted.session.extensionErrors, OLDER_ENTRIES_RULE).toEqual([]);
    const full = await resumeWith(compacted, withoutResume(compacted.compacted));

    expect(resumed.loaded[0]).toBe(false);
    expect(full.loaded[0]).toBe(true);
    expect(full.reminded).toEqual([[], [ASK_ID]]);
    expect(resumed.reminded).toEqual(full.reminded);
    expect(resumed.loaded).not.toContain(true);
  }
);

test.skipIf(skipped)(
  "on a host that does not read through session reducers, the record holds nothing of the extension's and a resumed session loads whole before its hooks",
  async () => {
    const compacted = await ledgerSession("absent");
    const { record, session } = compacted;
    expect(record.carried.filter(({ entry }) => entry.customType === LEDGER)).toEqual([]);
    expect(Object.keys(record.reducers.states).filter((id) => id.startsWith("pi-"))).toEqual([]);

    const resumed = await resumeWith(compacted, compacted.compacted);
    expect(session.extensionErrors).toEqual([]);
    expect(resumed.loaded).not.toContain(false);
    expect(resumed.reminded).toEqual([[], [ASK_ID]]);
  }
);

test.skipIf(skipped)(
  "a compaction's record carries no copy of a host record or of the legacy advisor-gate entries",
  async () => {
    const { entries, record, cut } = await compactedSession({ 1: "seed_uncarried_kinds" }, 2);
    const seeded = entries.filter(
      (entry) =>
        entry.type === "custom" && [...UNCARRIED_KINDS, WITNESS].includes(String(entry.customType))
    );
    expect(seeded.map(({ customType }) => customType)).toEqual([...UNCARRIED_KINDS, WITNESS]);
    for (const entry of seeded) expect(entries.indexOf(entry)).toBeLessThan(cut);
    const carried = record.carried.map(({ entry }) => entry.customType);
    expect(carried).toContain(WITNESS);

    expect(carried.filter((kind) => UNCARRIED_KINDS.includes(String(kind)))).toEqual([]);
  }
);
