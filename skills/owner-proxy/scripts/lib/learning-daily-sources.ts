import { askItem } from "../kinds/dispatch/shape.ts";
import { PROJECT_KEY, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { getLearning, learningEvents } from "./learning-daily-events.ts";
import {
  admitsDispatchRepairCorrection,
  dispatchAnswerText,
  dispatchLesson,
  learningAnswer,
} from "./learning-records.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import {
  admitsLearningSample,
  isGeneratedSampleAsk,
  isSelectedSample,
  readLearningSamples,
} from "./learning-samples.ts";

export { getLearning };

export const uuid = /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i;
const sourceLink = /^(?:dispatch:\/\/[\w@./#-]+|https:\/\/github\.com\/[\w@./#?=&%-]+)$/;

export interface OwnerWords {
  link: string;
  project: string;
  text: string;
  context?: string;
  selected?: string[];
}

async function ownerPostText(
  kind: "comment" | "message",
  path: string,
  post: Record<string, unknown>,
  owner: string
) {
  const { body, created_at } = post;
  if (typeof body !== "string") throw new Error("Dispatch did not return the owner's post text");
  if (post.body_truncated !== true) return body;
  if (typeof created_at !== "string" || !Number.isFinite(Date.parse(created_at)))
    throw new Error("Dispatch did not date the owner's post");
  const historical = asObject(await getLearning(`${path}?as_of=${encodeURIComponent(created_at)}`));
  const held = asObject(historical?.[kind]);
  const author = asObject(held?.author);
  if (
    !held ||
    held.id !== post.id ||
    held.created_at !== created_at ||
    held.issue_key !== post.issue_key ||
    held.artifact_id !== post.artifact_id ||
    author?.kind !== "user" ||
    typeof author.id !== "string" ||
    author.id.toLowerCase() !== owner ||
    author.act != null ||
    typeof held.body !== "string" ||
    held.body.length <= body.length ||
    !held.body.startsWith(body)
  ) {
    throw new Error("Dispatch did not prove the full text at the owner's post");
  }
  return held.body;
}

export async function ownerWords(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  from: Date,
  cursor: number | undefined,
  head: number,
  seen: ReadonlySet<string>,
  unavailable: (project: string, ref: string, error: unknown) => void,
  pending: { ids: ReadonlySet<string>; unreadableRoots: readonly string[] }
) {
  const owner = config.owner.email.toLowerCase();
  const words = new Map<string, OwnerWords>();
  const consumed = new Map<string, string>();
  const known = new Set(records.map(learningReviewAskId));
  const samples = await readLearningSamples(config, records);
  function ownAsk(value: unknown) {
    const ref = typeof value === "string" ? value.split("#")[0].toLowerCase() : "";
    const id = reviewAskId(ref);
    return (
      id !== undefined &&
      (known.has(id) ||
        pending.ids.has(id) ||
        pending.unreadableRoots.some((root) => ref.startsWith(`${root}/ask/`)))
    );
  }
  for (const row of records) {
    if (
      !learningAnswer(row, owner) ||
      !admitsDispatchRepairCorrection(row, records, owner) ||
      !admitsLearningSample(row, samples, records) ||
      ownAsk(row.item) ||
      ownAsk(row.link) ||
      !row.project ||
      !PROJECT_KEY.test(row.project) ||
      typeof row.link !== "string" ||
      !sourceLink.test(row.link) ||
      typeof row.answer !== "string"
    )
      continue;
    const event = Number(row.answer_event_id ?? row.event_id);
    const native = row.source === "dispatch" && Number.isSafeInteger(event) && event > 0;
    if (native && event > head) continue;
    const key = native ? `event:${event}` : row.link;
    if (seen.has(key)) continue;
    consumed.set(key, row.project);
    if (cursor === undefined && Date.parse(String(row.answered_at ?? row.observed_at)) < +from)
      continue;
    const decision = {
      link: row.link,
      project: row.project,
      text: row.answer,
      context: row.item,
      selected: isStrings(row.selected) ? row.selected : undefined,
    };
    words.set(key, decision);
  }
  for await (const event of learningEvents(head, cursor, from)) {
    const { id, type, actor, project, issue_key, artifact_id, payload, created_at } = event;
    const key = `event:${id}`;
    const writer = asObject(actor);
    if (
      seen.has(key) ||
      typeof project !== "string" ||
      !PROJECT_KEY.test(project) ||
      writer?.kind !== "user" ||
      writer.proven !== true ||
      writer.act != null ||
      typeof writer.id !== "string" ||
      writer.id.toLowerCase() !== owner
    )
      continue;
    const body = asObject(payload);
    const issue =
      typeof issue_key === "string" && /^[A-Z][A-Z0-9]*-\d+$/.test(issue_key)
        ? issue_key
        : undefined;
    const root = issue
      ? `dispatch://${issue}`
      : typeof artifact_id === "string" && uuid.test(artifact_id)
        ? `dispatch://${project}/artifact/${artifact_id}`
        : undefined;
    if (!root || typeof body?.id !== "string" || !uuid.test(body.id)) continue;
    const message = type === "message.answered" && issue !== undefined && body.issue_key === issue;
    if (message || type === "comment.created" || type === "comment.answered") {
      const ref =
        typeof body.ask_id === "string" && uuid.test(body.ask_id)
          ? `${root}/ask/${body.ask_id}`
          : root;
      if (ownAsk(ref) || isGeneratedSampleAsk(samples, ref)) continue;
      const kind = message ? "message" : "comment";
      const link = `${root}/${kind}/${body.id}`;
      if (seen.has(link) || words.has(link)) continue;
      try {
        const path = message
          ? `/api/v1/issues/${issue}/messages/${body.id}`
          : `/api/v1/comments/${body.id}`;
        const text = await ownerPostText(kind, path, body, owner);
        if (text.trim()) {
          words.set(link, { project, link, text, context: ref });
          consumed.set(link, project);
        }
      } catch (error) {
        unavailable(project, link, error);
      }
      continue;
    }
    if (type !== "ask.answered" || (body.kind !== "question" && body.kind !== "approval")) continue;
    const ref = `${root}/ask/${body.id}`;
    if (ownAsk(ref) || isGeneratedSampleAsk(samples, ref)) continue;
    const recorded = words.get(key);
    if (recorded) {
      if (typeof body.question === "string" && recorded.project === project)
        recorded.context = body.question;
      continue;
    }
    try {
      const item = askItem({ ...body, project, issue_key, artifact_id }, body.kind);
      const kind = body.kind === "question" ? "questions" : "approvals";
      if (item.item !== ref || isSelectedSample(samples, kind, item.item, item.revision)) continue;
      const answer = dispatchLesson(
        {
          id,
          at: created_at,
          state: "closed",
          item,
          ownerAnswer: body.answer,
          previousAnswer: body.previous_answer,
        },
        kind,
        owner,
        records
      );
      if (answer) {
        const fullText = dispatchAnswerText(asObject(body.answer)?.text);
        words.set(key, {
          link: answer.link,
          project,
          text: fullText ?? answer.answer,
          selected: answer.selected,
          context: typeof body.question === "string" ? body.question : ref,
        });
        consumed.set(key, project);
      }
    } catch (error) {
      unavailable(project, ref, error);
    }
  }
  return { words: [...words.values()], consumed };
}
