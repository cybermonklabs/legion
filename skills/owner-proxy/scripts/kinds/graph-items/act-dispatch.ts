import { shadowAskAct } from "../../lib/ask-marker.ts";
import type { GraphConfig } from "../../lib/graph-config.ts";
import { stringField } from "../../lib/json.ts";
import { recordSlug } from "../../lib/record-doc.ts";
import type { ActDeps } from "./act.ts";
import { TRACKED_BY } from "./args.ts";
import type { GraphAct, GraphEntry } from "./entry.ts";
import type { GraphWorkItem } from "./listing.ts";

export class ActRefused extends Error {}

export class ActUnconfirmed extends Error {}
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
  const command = `dispatch ${argv[0]}`;
  if (code === 2) {
    throw new ActRefused(`${command} exited 2, a usage error, so it made nothing: ${said}`);
  }
  const found = code === 0 || made !== ANY ? made.exec(stdout) : null;
  if (found !== null && code === 0) return found.at(-1) as string;
  if (found !== null) {
    throw new ActUnconfirmed(`${command} named what it made and exited ${code}: ${said}`);
  }
  if (code === 0) {
    throw new ActUnconfirmed(`${command} exited 0 and named nothing it made: ${said}`);
  }
  const what = said === "" ? "and said nothing" : `: ${said}`;
  throw new ActUnconfirmed(
    `${command} exited ${code}, which Dispatch gives when it refused, failed or was not reached, ${what}`
  );
}

export async function handOn(
  act: Extract<GraphAct, { type: "hand_on" }>,
  answer: GraphEntry,
  item: GraphWorkItem,
  project: string,
  config: GraphConfig,
  deps: ActDeps,
  calling: () => Promise<unknown>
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
    await calling();
    await dispatched(deps, ["comment", "--issue", key, "--body-file", "-"], body, ANY);
    return { ...act, tracked_by: act.url };
  }
  const title = item.title.replace(/\s+/g, " ").trim() || item.item;
  const holder = act.to === "legion" ? ["--label", "legion"] : ["--assignee", act.to];
  await calling();
  const url = await dispatched(
    deps,
    ["issue", "--project", project, "--title", title, ...holder, "--spec-file", "-"],
    body,
    CREATED
  );
  return { ...act, url, tracked_by: url };
}

export async function ask(
  act: Extract<GraphAct, { type: "ask" }>,
  item: GraphWorkItem,
  config: GraphConfig,
  deps: ActDeps,
  dryRun: boolean,
  calling: () => Promise<unknown>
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
    const { code, stdout } = await deps.dispatch([...argv, "--dry-run"], question);
    const said = stdout.trim().slice(0, MAX_SAID);
    if (code !== 0) throw new ActRefused(`dispatch ask --dry-run exited ${code}: ${said}`);
    return act;
  }
  await calling();
  const id = await dispatched(deps, argv, question, ASKED);
  return { ...act, ask_id: id, tracked_by: `dispatch://${project}/artifact/${slug}/ask/${id}` };
}
