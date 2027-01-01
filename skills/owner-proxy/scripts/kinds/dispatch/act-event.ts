import { isDeepStrictEqual } from "node:util";
import { matchesActText } from "../../lib/act-state.ts";
import type { ActContext } from "../../lib/act-types.ts";
import { isDispatchEventId } from "../../lib/dispatch-answer-receipt.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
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
  const check = async (id: number, indexed = false) => {
    const query = new URLSearchParams({ assignee: "me", kind, project });
    const value = await get(`/api/v2/events/${id}?${query}`);
    if (value === undefined) return true;
    const event = asObject(value);
    if (!event || event.id !== id || event.project !== project || typeof event.type !== "string")
      return false;
    if (event.type !== "ask.answered") return !indexed;
    const payload = asObject(event.payload);
    const askId = stringField(payload, "id") || stringField(payload, "ask_id");
    if (!askId) return false;
    if (askId !== ask || payload?.restored === true) return true;
    const answer = asObject(payload?.answer);
    const actor = asObject(event.actor);
    if (!answer || !actor || !Number.isFinite(Date.parse(stringField(answer, "at"))))
      return false;
    if (
      answer.at === at &&
      field(actor, "kind") === "user" &&
      stringField(actor, "id").toLowerCase() === ctx.config.owner.email.toLowerCase() &&
      matchesActText(field(answer, "text"), ctx.text) &&
      isDeepStrictEqual(field(answer, "selected") ?? [], field(readBack, "selected") ?? []) &&
      matchingAct(ctx, field(actor, "act"), tokenId) &&
      matchingAct(ctx, field(answer, "act"), tokenId)
    )
      matching.push(id);
    return true;
  };
  if (ctx.entry.write_event_ids !== undefined) {
    const ids = ctx.entry.write_event_ids;
    if (!Array.isArray(ids) || !ids.every(isDispatchEventId)) return;
    for (const id of new Set(ids)) if (!(await check(id))) return;
    return matching.length === 1 ? matching[0] : undefined;
  }
  const head = ctx.entry.source_event_head;
  if (head !== 0 && !isDispatchEventId(head)) return;
  let after = head;
  for (let page = 0; page < maxEventPages; page++) {
    const events = await readDispatchEventIndex(ctx.config, after, (_, path) => get(path));
    for (const event of events) {
      if (event.type !== "ask.answered") continue;
      if (!event.project || !event.kind) return;
      if (
        event.project === project &&
        event.kind === (kind === "ask" ? "question" : kind) &&
        !(await check(event.id, true))
      )
        return;
      if (matching.length > 1) return;
    }
    if (events.length < EVENT_PAGE_SIZE) return matching[0];
    after = events.at(-1)?.id ?? after;
  }
}
