import { TRACKED_BY } from "./args.ts";
import { shadowAskAct } from "../../../skills/owner-proxy/scripts/lib/ask-marker.ts";
import type { GraphConfig } from "../../../skills/owner-proxy/scripts/lib/graph-config.ts";
import { type GraphAct, type GraphEntry, parseJudgedAct } from "./entry.ts";
import { stringField, stringsField } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import type { GraphWorkItem } from "./listing.ts";
import { itemProjectOf } from "./projects.ts";
import { recordSlug } from "../../../skills/owner-proxy/scripts/lib/record-doc.ts";

export interface ActDeps {
  graph: (argv: string[]) => Promise<{ code: number; json: Record<string, unknown> }>;
  dispatch: (argv: string[], stdin?: string) => Promise<{ code: number; stdout: string }>;
  appendEntry: (entry: GraphEntry) => Promise<void>;
  now: () => Date;
  repoProjects: ReadonlyMap<string, string>;
}

class ActRefused extends Error {}

class ActUnconfirmed extends Error {}

export function isDispatchAct(act: GraphAct | null): boolean {
  return act !== null && (act.type === "hand_on" || act.type === "ask");
}

const ISSUE_KEY = /(?:\/issues\/|^dispatch:\/\/)([A-Z][A-Z0-9]*-\d+)(?![\w-])/;
const CREATED = /^Created ([A-Z][A-Z0-9]*-\d+): .* → ((?:https|dispatch):\/\/\S*\1)(?=[;\s]|$)/m;
const ASKED = /^Asked ([0-9a-f-]{36}) on /m;
const ANY = /^/;
const MAX_SAID = 300;

async function dispatched(
  deps: ActDeps,
  argv: string[],
  stdin: string,
  made: RegExp
): Promise<string> {
  const { code, stdout } = await deps.dispatch(argv, stdin);
  const said = stdout.trim().slice(0, MAX_SAID);
  const found = made.exec(stdout);
  if (found !== null && code === 0) return found.at(-1) as string;
  if (found !== null) {
    throw new ActUnconfirmed(`dispatch ${argv[0]} named what it made and exited ${code}: ${said}`);
  }
  if (said === "") {
    throw new ActUnconfirmed(`dispatch ${argv[0]} exited ${code} and said nothing`);
  }
  if (code === 0) {
    throw new ActUnconfirmed(`dispatch ${argv[0]} exited 0 and named nothing it made: ${said}`);
  }
  throw new ActRefused(`dispatch ${argv[0]} refused the act (exit ${code}): ${said}`);
}

async function handOn(
  act: Extract<GraphAct, { type: "hand_on" }>,
  answer: GraphEntry,
  item: GraphWorkItem,
  project: string,
  config: GraphConfig,
  deps: ActDeps
): Promise<GraphAct> {
  if (answer.state === "in_progress" && act.url !== "") return act;
  const body = [
    answer.reason,
    `From the memory graph of ${config.person}: \`${item.item}\`.`,
    answer.evidence.map((source) => `- ${source}`).join("\n"),
  ].join("\n\n");
  if (act.via === "comment") {
    const key = TRACKED_BY.test(act.url) ? ISSUE_KEY.exec(act.url)?.[1] : undefined;
    if (key === undefined) {
      throw new ActRefused(`the comment's url names no Dispatch issue: ${act.url}`);
    }
    await dispatched(deps, ["comment", "--issue", key, "--body-file", "-"], body, ANY);
    return { ...act, tracked_by: act.url };
  }
  const title = item.title.replace(/\s+/g, " ").trim() || item.item;
  const holder = act.to === "legion" ? ["--label", "legion"] : ["--assignee", act.to];
  const url = await dispatched(
    deps,
    ["issue", "--project", project, "--title", title, ...holder, "--spec-file", "-"],
    body,
    CREATED
  );
  return { ...act, url, tracked_by: url };
}

async function ask(
  act: Extract<GraphAct, { type: "ask" }>,
  item: GraphWorkItem,
  config: GraphConfig,
  deps: ActDeps,
  dryRun: boolean
): Promise<GraphAct> {
  if (act.ask_id !== null) return act;
  const project = config.recordsProject;
  const slug = recordSlug(deps.now().toISOString().slice(0, 10));
  const drafts = act.drafts.filter((draft) => !act.question.includes(draft));
  const text = [act.question, ...drafts].join("\n\n");
  const question = stringField(shadowAskAct({ question: text }, item.item, project), "question");
  const place = ["--project", project, "--artifact", slug, "--question-file", "-"];
  const argv = ["ask", ...place, "--options-json", JSON.stringify(act.options)];
  if (dryRun) {
    await dispatched(deps, [...argv, "--dry-run"], question, ANY);
    return act;
  }
  const id = await dispatched(deps, argv, question, ASKED);
  return { ...act, ask_id: id, tracked_by: `dispatch://${project}/artifact/${slug}/ask/${id}` };
}

function trackedBy(act: GraphAct): string[] {
  switch (act.type) {
    case "close":
      return [];
    case "link":
      return act.urls;
    case "hand_on":
      return [act.url];
    case "ask":
      return act.tracked_by === null ? [] : [act.tracked_by];
  }
}

function changeOf(act: GraphAct, answer: GraphEntry, front: unknown): string[] {
  const evidence = answer.evidence.length === 0 ? "" : ` Evidence: ${answer.evidence.join(", ")}`;
  const text = `Owner proxy entry ${answer.id}: ${answer.reason}${evidence}`;
  const note = ["--note", text.replace(/\s+/g, " ").trim()];
  if (act.type === "close") {
    const { quote, source, tier } = act.evidence;
    const claim = ["--quote", quote, "--source", source, "--tier", String(tier)];
    return ["--status", act.status, ...claim, ...note];
  }
  const urls = trackedBy(act);
  const linked = stringsField(front, "tracked_by");
  const links = urls.flatMap((url) => ["--tracked-by", url]);
  return urls.every((url) => linked.includes(url)) ? links : [...links, ...note];
}

export async function performAct(
  answer: GraphEntry,
  item: GraphWorkItem,
  config: GraphConfig,
  deps: ActDeps,
  options: { dryRunAsks: boolean }
): Promise<GraphEntry> {
  const { act: judged } = parseJudgedAct(answer);
  let made = answer.state === "in_progress" ? judged : null;
  const record = async (over: Partial<GraphEntry>): Promise<GraphEntry> => {
    const at = deps.now().toISOString();
    const entry = { ...answer, at, revision: item.revision, ...over };
    await deps.appendEntry(entry);
    return entry;
  };
  const unfinished = (reason: string) =>
    made === null
      ? record({ state: "retry", verdict: null, act: null, reason })
      : record({ state: "in_progress", verdict: made.type, act: made, reason });
  const parked = (reason: string) =>
    made === null
      ? record({ state: "retry", verdict: null, act: null, reason })
      : record({
          state: "unknown",
          verdict: made.type,
          act: made,
          sha_expected: item.revision,
          reason: `${reason}; the act Dispatch holds waits for a person`,
        });

  const read = await deps.graph(["read", "--path", item.item]);
  if (read.code !== 0) return unfinished(`graph.ts read exited ${read.code}`);
  if (stringField(read.json, "sha256") !== item.revision) {
    return unfinished("the record changed after it was listed");
  }

  let act = judged;
  try {
    const project = itemProjectOf(
      stringsField(read.json, "github"),
      deps.repoProjects,
      config.recordsProject
    );
    if (judged.type === "hand_on") {
      act = await handOn(judged, answer, item, project, config, deps);
    }
    if (judged.type === "ask") act = await ask(judged, item, config, deps, options.dryRunAsks);
  } catch (error) {
    if (error instanceof ActUnconfirmed) {
      return record({
        state: "unknown",
        act: judged,
        sha_expected: item.revision,
        reason: `${error.message}; nothing was written, so look for the act in Dispatch before settle-unknown judges the item again`,
      });
    }
    if (!(error instanceof ActRefused)) throw error;
    return unfinished(error.message);
  }
  if (act !== judged) {
    made = act;
    await record({ state: "in_progress", act });
  }

  const change = changeOf(act, answer, read.json.front);
  if (change.length === 0) return record({ state: "final", act });
  const guard = ["--path", item.item, "--expect-sha256", item.revision, "--entry", item.entry_id];
  const { code, json } = await deps.graph(["write", ...guard, ...change]);
  const reverse = stringField(json, "reverse") || null;
  switch (code) {
    case 0:
      return record({ state: "final", act, sha_after: stringField(json, "sha_after"), reverse });
    case 3:
      return unfinished("the record changed before the write");
    case 4:
      return parked(`the graph refused the write: ${stringsField(json, "findings").join("; ")}`);
    case 5:
      return unfinished("the write did not land");
    case 6:
      return record({
        state: "unknown",
        act,
        sha_expected: stringField(json, "sha_expected"),
        reverse,
      });
    default:
      return parked(`graph.ts write exited ${code}`);
  }
}
