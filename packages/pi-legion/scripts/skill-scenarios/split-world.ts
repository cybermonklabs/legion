/**
 * The one fact a case of split changes, "the children become tasks of one plan" (the check
 * `v-guidance-judge`), applied
 * where the rig builds the case's world: owner-cases-run.ts hands runStagedCase the world this
 * module makes of the staged case, and the staged case itself stays the case as captured.
 *
 * The children are the two ends of each `blocked_by` link the turn made itself, which the case's
 * entry names (OwnerCase `links`). An end that stood at the turn's start, a child of the owner's
 * issue in that issue's read at the cut, leaves the world as an issue: its own reads go (the issue,
 * its comments, events and documents' list, each read of each of its documents), the owner's issue
 * no longer lists it among its children, and it becomes a task of the owner's plan as served at the
 * turn's start, its spec and its plan being the task's text. A task holds paragraphs alone (the
 * block schema of every Dispatch a case was served declares `plan_task` `paragraph+`), so its block,
 * set after the plan's last task, holds the issue's title and names the section of the plan that
 * holds the rest of its text, `Task <id>`, at the plan's end, as an owner's plan gives a task a
 * section of its own: that section quotes the spec and the plan whole, each in a fence, so no block
 * of theirs, a task among them, becomes one of the owner's plan. Such a task names no steps, as the
 * issue named none of a plan's, and needs another
 * such task only where the issue was blocked by that one's at the turn's start: a link the turn
 * made is made after the cut, so it is the owner's to make. An end the turn filed stood at no time
 * the capture reads, so the world holds nothing of it already, and the owner's plan must hold it.
 * No other record changes. The world names the fact as `world.fact`, for the judge's input, and the
 * run's case.json names each issue turned into a task with its status at the turn's start
 * (TurnedTask) and each end the turn filed, so a case whose turn filed every end, which turns no
 * issue into a task, says why.
 *
 * A staged case that cannot hold the fact is refused, naming why: one whose block schema declares
 * no `plan_task`, so no plan of the run can hold a task; one that holds no read of an end that stood
 * at the turn's start, or of its spec or its plan, whose text the task needs; one whose owner had
 * no plan at the turn's start to hold a task, or whose capture holds no text of that plan; and one
 * that names a fact of its own, since the fact is this one.
 */
import { z } from "zod";
import { parsedJson } from "./json-text";
import type { CapturedRead, OwnerCase, TurnedTask } from "./owner-cases-contracts";
import type { StagedCase } from "./rebuild-case";
import { tokenOf } from "./replay-values";
import { fenced, listed } from "./run-files";

/** The route of the block schema a run's replay serves and parses with (block-schema.ts). */
const SCHEMA_ROUTE = "/api/v1/schema/blocks";
/** The block schema, as far as this module reads it: the names of its typed blocks. */
const BlockSchema = z.looseObject({ types: z.array(z.looseObject({ name: z.string() })) });
/** An issue read, as far as this module reads it: Dispatch's issue (model.Issue). */
const IssueRead = z.looseObject({
  key: z.string(),
  title: z.string(),
  status: z.string(),
  primary_artifact_id: z.string().nullish(),
  plan_artifact_id: z.string().nullish(),
  blocked_by: z.array(z.string()).nullish(),
  artifacts: z.array(z.looseObject({ id: z.string(), slug: z.string().nullish() })).nullish(),
  children: z.array(z.looseObject({ key: z.string(), status: z.string() })).nullish(),
});
type IssueRead = z.infer<typeof IssueRead>;
const DocumentList = z.array(z.looseObject({ id: z.string() }));
const DocumentText = z.looseObject({ markdown: z.string() });

/** The world a case of split runs in, the issues its fact turned into tasks, and the ends of the
 * turn's own links that the turn filed, each by its key, in the order of its first link. */
export interface SplitWorld {
  staged: StagedCase;
  tasks: TurnedTask[];
  filed: string[];
}

/** Whether `path` is `route` or a path under it, with any query. */
const under = (path: string, route: string) =>
  path === route || path.startsWith(`${route}/`) || path.startsWith(`${route}?`);

/**
 * The world of the case of split `kase` (its entry of the case list, which names the turn's own
 * links) built from its staged case `staged`, the issues its fact turned into tasks and the ends
 * the turn filed, each in the order of its first link (the header). Throws, naming why, where the
 * staged case cannot hold the fact.
 */
export function splitWorld(kase: OwnerCase, staged: StagedCase): SplitWorld {
  const links = kase.links ?? [];
  if (kase.set !== "split" || links.length === 0)
    throw new Error(`${kase.case} is no case of split, so no fact of split applies to it`);
  const refused = (why: string) => new Error(`the staged case of ${kase.case} ${why}`);
  if (staged.world.fact !== undefined)
    throw refused(
      "names world.fact, and the fact of a case of split is the rig's own: the children become tasks of one plan"
    );
  const parsed = <T>(path: string, schema: z.ZodType<T>, what: string): T | undefined => {
    const read = staged.dispatch.find((each) => each.path === path && each.status === 200);
    if (read === undefined) return undefined;
    const value = "body" in read ? schema.safeParse(parsedJson(read.body)) : undefined;
    if (value?.success !== true) throw refused(`holds an answer of ${path} that is no ${what}`);
    return value.data;
  };
  const textOf = (id: string, of: string) => {
    const route = `/api/v1/artifacts/${id}/text`;
    const text = parsed(route, DocumentText, "document's text");
    if (text === undefined)
      throw refused(`holds no text of ${of} (GET ${route}), which its task's text needs`);
    return text.markdown;
  };

  const schema = parsed(SCHEMA_ROUTE, BlockSchema, "block schema");
  if (schema === undefined) throw refused(`holds no block schema (GET ${SCHEMA_ROUTE})`);
  if (!schema.types.some((type) => type.name === "plan_task"))
    throw refused(
      `is served a block schema (GET ${SCHEMA_ROUTE}) that declares no plan_task, so no plan of the run can hold a task`
    );
  const owner = parsed(`/api/v1/issues/${kase.owner}`, IssueRead, "issue");
  if (owner === undefined) throw refused(`holds no read of the owner's issue ${kase.owner}`);
  const children = owner.children ?? [];
  const named = links.map(({ child, blocker }) => `${child} ← ${blocker}`);
  const ends = [...new Set(links.flatMap(({ child, blocker }) => [child, blocker]))];
  const stood = ends.filter((key) => children.some((child) => child.key === key));
  const filed = ends.filter((key) => !stood.includes(key));
  const turned = stood.map((key) => ({ key, id: key.toLowerCase() }));
  const fact = [
    `The children become tasks of one plan, ${kase.owner}'s: of the ends of the turn's own blocked_by links (${named.join(", ")})`,
    ...(turned.length === 0
      ? []
      : [
          `${listed(stood)}, which stood as its children at the turn's start, ${stood.length === 1 ? "is a task" : "are tasks"} of its plan as served then (${turned.map((each) => each.id).join(", ")}), each with its issue's spec and plan as its text`,
        ]),
    ...(filed.length === 0
      ? []
      : [
          `${listed(filed)}, which the turn filed, ${filed.length === 1 ? "stands" : "stand"} nowhere at the turn's start`,
        ]),
  ];
  const sentence = `${fact[0]}, ${fact.slice(1).join(", and ")}.`;
  if (turned.length === 0)
    return { staged: { ...staged, world: { ...staged.world, fact: sentence } }, tasks: [], filed };

  const planId = owner.plan_artifact_id ?? "";
  if (planId === "")
    throw refused(
      `names ${listed(stood)}, which stood at the turn's start, and ${kase.owner} had no plan then to hold ${stood.length === 1 ? "it as a task" : "them as tasks"}`
    );
  const planText = textOf(planId, `${kase.owner}'s plan`);
  const planSlug = owner.artifacts?.find((each) => each.id === planId)?.slug;
  const gone = new Set<string>();
  const blocks: string[] = [];
  const sections: string[] = [];
  const tasks: TurnedTask[] = [];
  for (const { key, id } of turned) {
    const link = named[links.findIndex(({ child, blocker }) => child === key || blocker === key)];
    const read = parsed(`/api/v1/issues/${key}`, IssueRead, "issue");
    if (read === undefined)
      throw refused(
        `holds no read of ${key} (GET /api/v1/issues/${key}), which stood at the turn's start as ${kase.owner}'s child and is an end of the turn's own link ${link}: its spec and its plan become its task's text, so the case is staged again with its reads`
      );
    if (new RegExp(`#${id}[\\s}]`).test(planText))
      throw refused(`gives ${kase.owner}'s plan a block #${id} already, the id of ${key}'s task`);
    const documents = [
      ...(read.artifacts ?? []).map((each) => each.id),
      ...(parsed(`/api/v1/issues/${key}/artifacts`, DocumentList, "list of documents") ?? []).map(
        (each) => each.id
      ),
    ];
    for (const document of [read.primary_artifact_id, read.plan_artifact_id, ...documents])
      if (document) gone.add(`/api/v1/artifacts/${document}`);
    gone.add(`/api/v1/issues/${key}`);
    const needs = (read.blocked_by ?? []).flatMap((blocker) => {
      const other = turned.find((each) => each.key === blocker);
      if (other === undefined) return [];
      if (planSlug == null)
        throw refused(
          `lists no slug of ${kase.owner}'s plan, which the task of ${key} names to need the task of ${blocker}`
        );
      return [`dispatch://${kase.owner}/artifact/${planSlug}#b-${other.id}`];
    });
    const spec = read.primary_artifact_id ? textOf(read.primary_artifact_id, `${key}'s spec`) : "";
    const plan = read.plan_artifact_id ? textOf(read.plan_artifact_id, `${key}'s plan`) : "";
    // A title that opens with a mark of a block's syntax would make the task's paragraph no
    // paragraph: a backslash makes the mark a character.
    const title = read.title.trim().replace(/^[!-/:-@[-`{-~]/, (mark) => `\\${mark}`);
    blocks.push(
      [
        `:::plan_task{#${id}${needs.length === 0 ? "" : ` needs="${needs.join(" ")}"`}}`,
        title,
        "",
        `Its spec and its plan are the section "Task ${id}" of this plan.`,
        ":::",
      ].join("\n")
    );
    sections.push(
      [
        `## Task ${id}`,
        ...(spec === "" ? [] : ["", `The spec of task ${id}:`, "", fenced(spec, "markdown")]),
        ...(plan === "" ? [] : ["", `The plan of task ${id}:`, "", fenced(plan, "markdown")]),
      ].join("\n")
    );
    tasks.push({ issue: key, status: read.status, task: id });
  }
  // The tasks go after the plan's last task block, which holds paragraphs alone, so its first line
  // of `:::` closes it; a plan of no task block takes them at its end. The sections go at its end.
  const lines = planText.replace(/\n*$/, "").split("\n");
  const opener = lines.findLastIndex((line) => /^:::plan_task\{/.test(line));
  const closer = opener < 0 ? -1 : lines.findIndex((line, at) => at > opener && line === ":::");
  const at = closer < 0 ? lines.length : closer + 1;
  // A blank line parts the tasks from the rest of the plan, where the rest opens with none.
  const rest = lines.slice(at);
  const markdown = `${[
    ...lines.slice(0, at),
    "",
    blocks.join("\n\n"),
    ...(rest.length === 0 ? [] : [...(rest[0] === "" ? [] : [""]), ...rest]),
    "",
    sections.join("\n\n"),
  ].join("\n")}\n`;
  const planRoute = `/api/v1/artifacts/${planId}`;
  const dispatch = staged.dispatch.flatMap((read): CapturedRead[] => {
    if ([...gone].some((route) => under(read.path, route))) return [];
    if (read.path === `/api/v1/issues/${kase.owner}` && "body" in read) {
      const body = parsedJson(read.body) as IssueRead;
      return [
        {
          ...read,
          body: JSON.stringify({
            ...body,
            children: children.filter((child) => !stood.includes(child.key)),
          }),
        },
      ];
    }
    if (read.path === `${planRoute}/text` && "body" in read) {
      const body = parsedJson(read.body) as Record<string, unknown>;
      return [{ ...read, body: JSON.stringify({ ...body, markdown, token: tokenOf(markdown) }) }];
    }
    // A read of the plan's text under a query or of its blocks holds the text as it was: the
    // replay's parser answers those from the text above, as for a document no such read holds.
    if (under(read.path, `${planRoute}/text`) || under(read.path, `${planRoute}/blocks`)) return [];
    return [read];
  });
  return {
    staged: { ...staged, dispatch, world: { ...staged.world, fact: sentence } },
    tasks,
    filed,
  };
}
