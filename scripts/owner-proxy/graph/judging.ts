import { mkdir, readFile, rename, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { readJudgeAnswer } from "./answer.ts";
import type { GraphEntry } from "./entry.ts";
import { FRONTMATTER } from "./frontmatter.ts";
import { isolationFault } from "../../../skills/owner-proxy/scripts/lib/graph-judge-output.ts";
import { type JudgeRun, packetsRootOf } from "../../../skills/owner-proxy/scripts/lib/graph-judge.ts";
import type { GraphWorkItem } from "./listing.ts";
import { type DispatchSearch, serveNeeds } from "./needs.ts";
import {
  buildPacket,
  type Packet,
  type PacketDeps,
  PacketUnreadable,
  packetText,
} from "./packet.ts";

export interface JudgingDeps {
  state: string;
  packet: PacketDeps;
  search: DispatchSearch;
  judge: (request: { dir: string; prompt: string }) => Promise<JudgeRun>;
  record: (entry: GraphEntry) => Promise<void>;
  reference: string;
  session: string;
  acts: ReadonlyMap<string, GraphEntry>;
  now: () => Date;
}

export function promptOf(input: {
  reference: string;
  packet: string;
  round: 1 | 2;
  now: Date;
  mode: GraphWorkItem["mode"];
}): string {
  const roundLine =
    input.round === 1
      ? "Round 1 of 2."
      : "Round 2 of 2: the results of your needs are in the packet. Choose now, with no needs.";
  const modeLine =
    input.mode === "shadow"
      ? "Mode: shadow. Your answer is recorded; nothing is written."
      : "Mode: decide. The act you choose is performed, and the record is written.";
  return [
    input.reference.trimEnd(),
    "",
    "---",
    "",
    modeLine,
    `Now: ${input.now.toISOString()}.`,
    roundLine,
    "",
    "The packet:",
    "",
    input.packet,
  ].join("\n");
}

export function reversalFault(last: GraphEntry | undefined, record: string): string | null {
  const claim = "the judge answered that the owner reversed the last act";
  if (last === undefined) return `${claim}, but the log holds no act of this item`;
  const line = `Reversed at the owner's word: owner proxy entry ${last.id}`;
  const body = record.replace(FRONTMATTER, "").split(/\r?\n/);
  return body.some((l) => l.trim().replace(/^[-*]\s+/, "") === line)
    ? null
    : `${claim}, but the record's body has no line "${line}"`;
}

function entryOf(work: GraphWorkItem, deps: JudgingDeps, over: Partial<GraphEntry>): GraphEntry {
  return {
    kind: "graph_items",
    id: work.entry_id,
    at: deps.now().toISOString(),
    session: deps.session,
    item: work.item,
    revision: work.revision,
    roles: work.roles,
    mode: work.mode,
    state: "in_progress",
    verdict: null,
    act: null,
    evidence: [],
    reason: `listed: ${work.reason}`,
    sha_after: null,
    sha_expected: null,
    reverse: null,
    ...over,
  };
}

async function keepRun(
  deps: JudgingDeps,
  work: GraphWorkItem,
  packet: Packet,
  round: 1 | 2,
  run: JudgeRun
): Promise<void> {
  const kept = {
    item: work.item,
    entry: work.entry_id,
    mode: work.mode,
    round,
    at: deps.now().toISOString(),
    ...run,
  };
  const file = join(deps.state, "judgements", `${basename(packet.dir)}-round-${round}.json`);
  await writeFile(`${file}.part`, `${JSON.stringify(kept, null, 2)}\n`);
  await rename(`${file}.part`, file);
}

export async function judgeGraphItem(
  work: GraphWorkItem,
  deps: JudgingDeps
): Promise<GraphEntry | null> {
  const begun = work.previous;
  if (begun !== null && begun.state === "in_progress" && begun.act !== null) return begun;
  await deps.record(entryOf(work, deps, {}));
  try {
    return await judgeListed(work, deps);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    await deps.record(
      entryOf(work, deps, { state: "retry", reason: `the judgement failed: ${why}` })
    );
    return null;
  }
}

async function judgeListed(work: GraphWorkItem, deps: JudgingDeps): Promise<GraphEntry | null> {
  let packet: Packet;
  try {
    packet = await buildPacket(work, deps.packet, packetsRootOf(deps.state));
  } catch (error) {
    if (!(error instanceof PacketUnreadable)) throw error;
    const reason = `the evidence could not be read: ${error.message}`;
    await deps.record(entryOf(work, deps, { state: "retry", reason }));
    return null;
  }
  const recorded = async (over: Partial<GraphEntry>): Promise<null> => {
    await deps.record(entryOf(work, deps, { revision: packet.revision, ...over }));
    return null;
  };
  const retry = (reason: string, session: string) => recorded({ state: "retry", session, reason });
  await mkdir(join(deps.state, "judgements"), { recursive: true });

  for (const round of [1, 2] as const) {
    const run = await deps.judge({
      dir: packet.dir,
      prompt: promptOf({
        reference: deps.reference,
        packet: await packetText(packet.dir),
        round,
        now: deps.now(),
        mode: work.mode,
      }),
    });
    await keepRun(deps, work, packet, round, run);
    const session = run.session ?? deps.session;
    if (run.failure !== null) return retry(run.failure, session);
    const fault = isolationFault(run);
    if (fault !== null) return retry(fault, session);
    const answer = readJudgeAnswer(run.text, work.item, deps.packet.recordsProject);
    switch (answer.kind) {
      case "refused":
      case "none":
        return retry(answer.reason, session);
      case "needs":
        if (round !== 1) {
          return retry(
            "the judge requested needs after round one, where no read serves them",
            session
          );
        }
        await serveNeeds(answer.searches, answer.issues, packet.dir, {
          search: deps.search,
          read: deps.packet.dispatchRead,
          projects: deps.packet.projects,
        });
        continue;
      case "reversed": {
        const record = await readFile(join(packet.dir, "record.md"), "utf8");
        const fault = reversalFault(deps.acts.get(work.item), record);
        if (fault !== null) return retry(fault, session);
        return recorded({ state: "reversed", session, reason: answer.reason });
      }
      case "act": {
        const { kind: _, ...judged } = answer;
        const final = entryOf(work, deps, {
          state: "final",
          session,
          revision: packet.revision,
          ...judged,
        });
        if (work.mode === "decide") return final;
        await deps.record(final);
        return null;
      }
    }
  }
  return retry("the judge chose no act in two rounds", deps.session);
}
