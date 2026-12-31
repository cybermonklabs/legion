import { isDeepStrictEqual } from "node:util";
import type { ActContext } from "../../lib/act-types.ts";
import { isDispatchEventId } from "../../lib/dispatch-answer-receipt.ts";
import { field, stringField } from "../../lib/json.ts";
import { EVENT_PAGE_SIZE, readDispatchEventIndex } from "./source.ts";

type Get = (path: string) => Promise<unknown>;

const maxEventPages = 4;

function matchingAct(ctx: ActContext, act: unknown, tokenId: string) {
  return field(act, "session") === ctx.entry.judge_session && field(act, "token_id") === tokenId;
}

export async function dispatchAnswerEvent(
  ctx: ActContext,
  ask: string,
  at: string,
  readBack: unknown,
  tokenId: string,
  get: Get
) {
  const kind = ctx.entry.kind === "questions" ? "ask" : "approval";
  const project = ctx.entry.project ?? "";
  const matching: number[] = [];
  const check = async (id: number) => {
    const query = new URLSearchParams({ assignee: "me", kind, project });
    const event = await get(`/api/v2/events/${id}?${query}`);
    const actor = field(event, "actor");
    const payload = field(event, "payload");
    const answer = field(payload, "answer");
    if (
      field(event, "id") === id &&
      field(event, "type") === "ask.answered" &&
      field(event, "project") === project &&
      (field(payload, "id") === ask || field(payload, "ask_id") === ask) &&
      field(payload, "restored") !== true &&
      field(answer, "at") === at &&
      field(actor, "kind") === "user" &&
      stringField(actor, "id").toLowerCase() === ctx.config.owner.email.toLowerCase() &&
      field(answer, "text") === ctx.text &&
      isDeepStrictEqual(field(answer, "selected") ?? [], field(readBack, "selected") ?? []) &&
      matchingAct(ctx, field(actor, "act"), tokenId) &&
      matchingAct(ctx, field(answer, "act"), tokenId)
    )
      matching.push(id);
  };
  if (ctx.entry.write_event_ids !== undefined) {
    const ids = ctx.entry.write_event_ids;
    if (!Array.isArray(ids) || !ids.every(isDispatchEventId)) return;
    for (const id of new Set(ids)) await check(id);
    return matching.length === 1 ? matching[0] : undefined;
  }
  const head = ctx.entry.source_event_head;
  if (head !== 0 && !isDispatchEventId(head)) return;
  let after = head;
  for (let page = 0; page < maxEventPages; page++) {
    const events = await readDispatchEventIndex(ctx.config, after, (_, path) => get(path));
    for (const event of events) {
      if (
        event.type === "ask.answered" &&
        event.project === project &&
        event.kind === (kind === "ask" ? "question" : kind)
      )
        await check(event.id);
    }
    if (matching.length || events.length < EVENT_PAGE_SIZE) break;
    after = events.at(-1)?.id ?? after;
  }
  return matching.length === 1 ? matching[0] : undefined;
}
