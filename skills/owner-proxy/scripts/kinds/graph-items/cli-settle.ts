import { isDispatchAct, PARKED } from "./act.ts";
import { ArgsError, parseFlags, TRACKED_BY } from "./args.ts";
import { answer, EXIT, type GraphCliDeps, usage } from "./cli-io.ts";
import type { GraphAct, GraphEntry } from "./entry.ts";
import { showRecord } from "./writer.ts";

const CONFIRMED = "write confirmed by settle-unknown";
const REQUEUED = "write did not land; the next wake judges the item again";
const RESUMED = "write did not land; the next wake writes the act this entry holds again";
const MADE = "the act is made; the next wake writes its link";
const UNMADE = "the act was not made; the next wake judges the item again";
const CHANGED = "the record changed after the write; the next wake judges the item again";
const KEPT =
  "the record changed after the write; the act Dispatch holds is kept, and nothing is written over the change";
const ASK_ID = /\/ask\/([0-9a-f-]{36})$/;

function actMadeAt(act: GraphAct | null, where: string): GraphAct {
  if (!TRACKED_BY.test(where)) {
    throw new ArgsError(`--made takes an https:// or dispatch:// reference, not ${where}`);
  }
  if (act?.type === "hand_on") return { ...act, url: where, tracked_by: where };
  if (act?.type === "ask") {
    const id = ASK_ID.exec(where)?.[1];
    if (id === undefined) {
      throw new ArgsError(`--made takes the ask's dispatch:// reference, not ${where}`);
    }
    return { ...act, ask_id: id, tracked_by: where };
  }
  throw new ArgsError("--made answers a hand_on or an ask; this entry holds neither");
}

export async function settleCommand(argv: string[], deps: GraphCliDeps): Promise<number> {
  const found = parseFlags(argv, ["--entry", "--made"], ["--not-made"]);
  const id = found.one("--entry");
  if (id === undefined) return usage("--entry is required");
  const where = found.one("--made");
  const notMade = found.has("--not-made");
  if (where !== undefined && notMade)
    return usage("--made and --not-made are two answers; give one");
  const last = (await deps.readEntry(id)).at(-1);
  if (last === undefined) return usage(`no entry ${id}`);
  // An unknown row, or an in_progress row whose planned graph write no later row settled.
  const planned = last.state === "in_progress" && last.sha_expected !== null;
  if (last.state !== "unknown" && !planned) {
    return usage(`entry ${id} is ${last.state}, not unknown or a planned write`);
  }
  const at = deps.now().toISOString();
  const unwritten = last.sha_expected === last.revision;
  if (!unwritten && (where !== undefined || notMade)) {
    return usage(`entry ${id} holds a write to confirm, not an act: give --entry alone`);
  }
  if (unwritten && last.cause?.endsWith(PARKED) && where === undefined) {
    return usage(
      `entry ${id} holds an act Dispatch made and the graph did not take its write, so --not-made would lose that act: give --made <its url or ask reference>, and the next wake writes its link again`
    );
  }
  if (unwritten && where === undefined && !notMade) {
    return usage(
      `entry ${id} holds an act whose dispatch answer is not known: find it in Dispatch, then give --made <url or ask reference> if it exists, or --not-made if it does not`
    );
  }
  if (where !== undefined) {
    const act = actMadeAt(last.act, where);
    const made = { ...last, at, state: "in_progress" as const, act };
    await deps.appendEntry({
      ...made,
      sha_after: null,
      sha_expected: null,
      reverse: null,
      cause: MADE,
    });
    return answer({ result: "made", item: last.item, tracked_by: where }, 0);
  }
  if (notMade) {
    const again = { ...last, at, state: "retry" as const, verdict: null, act: null };
    await deps.appendEntry({
      ...again,
      sha_after: null,
      sha_expected: null,
      reverse: null,
      reason: UNMADE,
      cause: null,
    });
    return answer({ result: "requeued", item: last.item }, 0);
  }
  const shown = await showRecord(deps.run, last.item);
  if (!shown.ok)
    return answer({ result: "not_written", item: last.item }, EXIT.not_written as number);
  const confirmed = shown.sha256 === last.sha_expected;
  const changed = !confirmed && shown.sha256 !== last.revision;
  const held = isDispatchAct(last.act);
  const none = { sha_after: null, sha_expected: null, reverse: null, cause: null };
  // A row that keeps the act keeps the judgement's reason; a retry row is judged again.
  const row: GraphEntry = confirmed
    ? { ...last, at, state: "final", sha_after: last.sha_expected, cause: CONFIRMED }
    : !held
      ? { ...last, ...none, at, state: "retry", reason: changed ? CHANGED : REQUEUED }
      : changed
        ? { ...last, ...none, at, state: "final", revision: shown.sha256, cause: KEPT }
        : { ...last, ...none, at, state: "in_progress", cause: RESUMED };
  await deps.appendEntry(row);
  const result = confirmed ? "confirmed" : row.state === "final" ? "kept" : "requeued";
  return answer({ result, item: last.item, sha_now: shown.sha256 }, 0);
}
