// A stop or an owner's change of mode that arrives while an act's intent row is appended
// holds the write, and a true row replaces the intent row: the unknown row before a
// Dispatch call, and the in_progress row before the graph write.
import { expect, test } from "bun:test";
import { readGraphRecords } from "../../../skills/owner-proxy/scripts/kinds/graph-items/records.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fenced, LINK, openItem } from "./fixtures/graph-kind.ts";
import { PARENT, setMode } from "./fixtures/graph-poll.ts";
import {
  A,
  current,
  graphWork,
  judge,
  needEngineLedger,
  poll,
  usePolls,
  wake,
  writes,
} from "./fixtures/graph-poll-harness.ts";

usePolls();

const MADE = "https://dispatch.example/issues/ACME-9";
const HAND_ON = {
  verdict: "hand_on",
  act: { type: "hand_on", via: "issue", url: "", to: "legion", tracked_by: "" },
  evidence: [],
  reason: "Legion should hold the renewal.",
};
// The text each intent row puts in the day document.
const CALLED = "dispatch was called and its answer is not recorded";
const PLANNED = "reverse: `undo`";
const ofA = async () =>
  (await readGraphRecords(current.deps.dispatchGet, "REC")).filter((e) => e.item === A);
const rows = async () => (await ofA()).map((e) => `${e.state} ${e.mode} ${e.verdict}`);
const stop = async () => {
  await openLedger(current.ledgerPath).append(
    newEntry({ type: "stop", kind: "proxy", session: PARENT, actor: `agent:${PARENT}` })
  );
};
const shadow = async () => setMode(current, "shadow");

async function listed(answer: Record<string, unknown>): Promise<WorkItem> {
  poll("decide", { owner: [openItem(A, "2026-11-01")] });
  await needEngineLedger();
  const [work] = graphWork(await wake());
  current.answers.push(fenced(answer));
  return work as WorkItem;
}

// Runs `event` once, right after the first day-document append holding `marker` lands.
function during(marker: string, event: () => Promise<void>): void {
  let done = false;
  const { dispatchArtifact, dispatchDocEdit } = current.deps;
  const after = async <T>(text: string, sent: T): Promise<T> => {
    if (!done && text.includes(marker)) {
      done = true;
      await event();
    }
    return sent;
  };
  current.deps.dispatchArtifact = async (project, name, content) =>
    after(content, await dispatchArtifact(project, name, content));
  current.deps.dispatchDocEdit = async (edit) => after(edit.markdown, await dispatchDocEdit(edit));
}

const CASES = [
  ["the unknown row before the dispatch issue call", HAND_ON, CALLED, "unknown"],
  ["the in_progress row before the graph write", LINK, PLANNED, "in_progress"],
] as const;

test.each(CASES)(
  "a change to shadow while %s is appended holds the write, and the verdict is kept as a shadow one",
  async (_, answer, marker, intent) => {
    const work = await listed(answer);
    during(marker, shadow);
    await judge(work);
    expect(writes()).toEqual([]);
    expect(await rows()).toEqual([
      `${intent} decide ${answer.verdict}`,
      `final shadow ${answer.verdict}`,
    ]);
  }
);

test.each(CASES)(
  "a stop while %s is appended holds the write, and a retry row replaces the intent row",
  async (_, answer, marker, intent) => {
    const work = await listed(answer);
    during(marker, stop);
    await expect(judge(work)).rejects.toThrow("The proxy stopped before the graph kind's write");
    expect(writes()).toEqual([]);
    expect(await rows()).toEqual([`${intent} decide ${answer.verdict}`, "retry decide null"]);
  }
);

test.each([
  ["a change to shadow", shadow],
  ["a stop", stop],
])(
  "%s while the graph write's intent row is appended keeps an act already made in_progress",
  async (_, event) => {
    const work = await listed(HAND_ON);
    current.deps.dispatch = async (argv) => {
      current.calls.push(`dispatch ${argv.join(" ")}`);
      return { code: 0, stdout: `Created ACME-9: Renew a → ${MADE}\n` };
    };
    during(PLANNED, event);
    const run = Promise.resolve(judge(work));
    if (event === stop) await expect(run).rejects.toThrow("The proxy stopped");
    else await run;
    expect(writes().filter((c) => !c.startsWith("dispatch issue"))).toEqual([]);
    const kept = await ofA();
    expect(kept.map((e) => e.state)).toEqual([
      "unknown",
      "in_progress",
      "in_progress",
      "in_progress",
    ]);
    expect(kept.at(-1)).toMatchObject({ act: { url: MADE }, sha_expected: null, reverse: null });
  }
);
