import { z } from "zod";
import { BLOCK_SCHEMA_ROUTE } from "./block-schema";
import { isV2 } from "./dispatch-v2";
import { parsedJson } from "./json-text";
import {
  type CapturedRead,
  DocumentText,
  type OwnerCase,
  type TurnedTask,
} from "./owner-cases-contracts";
import { PLANS_ROUTE } from "./planning-capture";
import type { StagedCase } from "./rebuild-case";
import { tokenOf } from "./replay-values";
import { fenced, listed } from "./run-files";

const BlockSchema = z.looseObject({ types: z.array(z.looseObject({ name: z.string() })) });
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
const DocumentList = z.array(z.looseObject({ id: z.string() }));

export interface SplitWorld {
  staged: StagedCase;
  tasks: TurnedTask[];
  filed: string[];
}

const under = (path: string, route: string) =>
  path === route || path.startsWith(`${route}/`) || path.startsWith(`${route}?`);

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

  const schema = parsed(BLOCK_SCHEMA_ROUTE, BlockSchema, "block schema");
  if (schema === undefined) throw refused(`holds no block schema (GET ${BLOCK_SCHEMA_ROUTE})`);
  if (!schema.types.some((type) => type.name === "plan_task"))
    throw refused(
      `is served a block schema (GET ${BLOCK_SCHEMA_ROUTE}) that declares no plan_task, so no plan of the run can hold a task`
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
  const lines = planText.replace(/\n*$/, "").split("\n");
  const opener = lines.findLastIndex((line) => /^:::plan_task\{/.test(line));
  const closer = opener < 0 ? -1 : lines.findIndex((line, at) => at > opener && line === ":::");
  const at = closer < 0 ? lines.length : closer + 1;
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
  const goneRoutes = [...gone];
  const dispatch = staged.dispatch.flatMap((read): CapturedRead[] => {
    if (PLANS_ROUTE.test(read.path)) return [read];
    if (isV2(read.path) || goneRoutes.some((route) => under(read.path, route))) return [];
    if (read.path === `/api/v1/issues/${kase.owner}` && "body" in read) {
      return [
        {
          ...read,
          body: JSON.stringify({
            ...owner,
            children: children.filter((child) => !stood.includes(child.key)),
          }),
        },
      ];
    }
    if (read.path === `${planRoute}/text` && "body" in read) {
      const body = DocumentText.parse(parsedJson(read.body));
      return [{ ...read, body: JSON.stringify({ ...body, markdown, token: tokenOf(markdown) }) }];
    }
    if (under(read.path, `${planRoute}/text`) || under(read.path, `${planRoute}/blocks`)) return [];
    return [read];
  });
  return {
    staged: { ...staged, dispatch, world: { ...staged.world, fact: sentence } },
    tasks,
    filed,
  };
}
