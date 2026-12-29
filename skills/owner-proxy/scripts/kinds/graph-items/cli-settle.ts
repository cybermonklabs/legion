import { isDispatchAct } from "./act.ts";
import { ArgsError, type Flags, parseFlags, shellArg, TRACKED_BY } from "./args.ts";
import { graphAskLine } from "../../lib/ask-marker.ts";
import type { GraphConfig, Mode } from "../../lib/graph-config.ts";
import { CoverageUnreadable, type GhGet, type PullRequest, reviewCoverage } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import type { GraphAct, GraphEntry } from "./entry.ts";
import { recordFacts } from "./frontmatter.ts";
import type { RecordChange } from "./record-edit.ts";
import type { DispatchGet } from "../../lib/commands.ts";
import { runWrite, type ShownRecord, showRecord, type WriteResult } from "./writer.ts";
import { answer, EXIT, type GraphCliDeps, usage } from "./cli.ts";

const CONFIRMED = "write confirmed by settle-unknown";
const REQUEUED = "write did not land; the next wake judges the item again";
const RESUMED = "write did not land; the next wake writes the act this entry holds again";
const MADE = "the act is made; the next wake writes its link";
const UNMADE = "the act was not made; the next wake judges the item again";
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
  if (last.state !== "unknown") return usage(`entry ${id} is ${last.state}, not unknown`);
  const at = deps.now().toISOString();
  const unwritten = last.sha_expected === last.revision;
  if (!unwritten && (where !== undefined || notMade)) {
    return usage(`entry ${id} holds a write to confirm, not an act: give --entry alone`);
  }
  if (unwritten && where === undefined && !notMade) {
    return usage(
      `entry ${id} holds an act Dispatch did not confirm: give --made <url or ask reference> or --not-made`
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
      reason: MADE,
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
    });
    return answer({ result: "requeued", item: last.item }, 0);
  }
  const shown = await showRecord(deps.run, last.item);
  if (!shown.ok)
    return answer({ result: "not_written", item: last.item }, EXIT.not_written as number);
  const confirmed = shown.sha256 === last.sha_expected;
  const held = isDispatchAct(last.act);
  await deps.appendEntry({
    ...last,
    at,
    state: confirmed ? "final" : held ? "in_progress" : "retry",
    sha_after: confirmed ? last.sha_expected : null,
    sha_expected: confirmed ? last.sha_expected : null,
    reverse: confirmed ? last.reverse : null,
    reason: confirmed ? CONFIRMED : held ? RESUMED : REQUEUED,
  });
  return answer(
    { result: confirmed ? "confirmed" : "requeued", item: last.item, sha_now: shown.sha256 },
    0
  );
}
