import { isDeepStrictEqual } from "node:util";
import { linkedGitHubItem, linkedReceiptMatches } from "../../lib/act-linked.ts";
import { attestedDispatchOrigin } from "../../lib/act-request.ts";
import { matchesActText } from "../../lib/act-state.ts";
import type { ActCheck, ActContext, ActWrite, PreparedAct } from "../../lib/act-types.ts";
import {
  dispatchAnswerDecision,
  dispatchAnswerEventLink,
} from "../../lib/dispatch-answer-receipt.ts";
import { dispatchAskTarget, readAsk } from "../../lib/dispatch-ask.ts";
import { asObject, field, isStrings, stringField } from "../../lib/json.ts";
import { documentHead, documentVersions } from "./act-documents.ts";
import { dispatchAnswerEvent } from "./act-event.ts";
import { askItem } from "./shape.ts";
import { readAsDispatchOwner } from "./transport.ts";

export { dispatchActRouteFailure } from "./act-routes.ts";

type Read = (path: string) => Promise<unknown>;

export type DispatchActCheck = ActCheck | { status: "missing"; reason: string };

function targetOf({ entry }: ActContext) {
  const target = dispatchAskTarget(entry.item ?? "");
  if (entry.project !== target.project) throw new Error("The act project does not match the ask");
  return target;
}

export function guardedApprovalWrite(ctx: ActContext): ActWrite {
  const target = targetOf(ctx);
  if (ctx.entry.action !== "approve" && ctx.entry.action !== "request_changes")
    throw new Error("An approval act must approve or request changes");
  const documents = documentVersions(ctx);
  const anchor = documents[0]?.artifact_id;
  if (!anchor) throw new Error("The guarded approval needs a document");
  return {
    path: `/api/v2/artifacts/${anchor}/approval-request-reviews`,
    method: "POST",
    body: {
      ask_id: target.id,
      expected_waiting_on_person: ctx.config.owner.email,
      documents,
      state: ctx.entry.action === "approve" ? "approved" : "changes_requested",
      reason: ctx.text,
      actor: { kind: "session", id: ctx.entry.judge_session },
    },
  };
}

export async function prepareDispatchAct(ctx: ActContext, get: Read): Promise<PreparedAct> {
  const target = targetOf(ctx);
  const { ask } = await readAsk(target, get);
  const kind = ctx.entry.kind === "approvals" ? "approval" : "question";
  if (ask.kind !== kind) return { status: "changed", reason: "The Dispatch item kind changed" };
  if (
    ask.state !== "open" ||
    ask.answer != null ||
    stringField(ask, "waiting_on_person").toLowerCase() !== ctx.config.owner.email.toLowerCase()
  ) {
    return { status: "answered", reason: "The ask no longer waits for the owner" };
  }
  const { keys, revision } = askItem(ask, kind);
  if (!isDeepStrictEqual(revision, ctx.entry.revision))
    return { status: "changed", reason: "The Dispatch item revision changed" };
  const held = ctx.config.always_ask.find((key) => keys?.includes(key));
  if (held) return { status: "wait", reason: `The owner's always_ask list names ${held}` };
  if (kind === "approval") {
    for (const { artifact_id, version } of documentVersions(ctx)) {
      if ((await documentHead(artifact_id, get)) !== version)
        return { status: "changed", reason: `Approval document ${artifact_id} changed` };
    }
    return { status: "ready", write: guardedApprovalWrite(ctx) };
  }
  if (ctx.entry.action !== "answer") throw new Error("A question act must answer the ask");
  const linked = linkedGitHubItem(stringField(ask, "question"));
  if (
    linked &&
    !ctx.records.some(
      (row) =>
        row.id === (ctx.entry.confirms_act ?? ctx.entry.confirms_review) &&
        linkedReceiptMatches(row, linked)
    )
  ) {
    return {
      status: "wait",
      reason: "The linked GitHub act must be confirmed before answering",
      linked_item: linked,
    };
  }
  const selected: unknown = ctx.entry.selected ?? [];
  const offered = new Set(
    Array.isArray(ask.options) ? ask.options.map((value) => field(value, "label")) : []
  );
  if (
    !Array.isArray(selected) ||
    new Set(selected).size !== selected.length ||
    selected.some((value) => typeof value !== "string" || !offered.has(value)) ||
    (selected.length > 1 && ask.multiple !== true)
  ) {
    throw new Error("The verdict selected options the ask cannot accept");
  }
  return {
    status: "ready",
    write: {
      path: `/api/v1/asks/${target.id}/answer`,
      method: "POST",
      body: {
        expected_edited_at: ctx.entry.revision,
        expected_waiting_on_person: ctx.config.owner.email,
        selected,
        text: ctx.text,
        actor: { kind: "session", id: ctx.entry.judge_session },
      },
    },
  };
}

function ownsAct(ctx: ActContext, act: unknown, tokenId: string) {
  return field(act, "token_id") === tokenId && field(act, "session") === ctx.entry.judge_session;
}

function completeAnswer(answer: unknown) {
  const row = asObject(answer);
  const act = asObject(row?.act);
  return (
    row !== null &&
    stringField(row, "user").trim() !== "" &&
    Number.isFinite(Date.parse(stringField(row, "at"))) &&
    (row.text == null || typeof row.text === "string") &&
    (row.selected == null || isStrings(row.selected)) &&
    (row.act == null ||
      (act !== null &&
        (act.session === undefined || typeof act.session === "string") &&
        (act.token_id === undefined || typeof act.token_id === "string")))
  );
}

function readAttestedDispatchAct({ config }: ActContext): Read {
  const origin = attestedDispatchOrigin();
  return (path) => {
    attestedDispatchOrigin(origin);
    return readAsDispatchOwner(config, path);
  };
}

export async function verifyDispatchAct(
  ctx: ActContext,
  get: Read = readAttestedDispatchAct(ctx)
): Promise<DispatchActCheck> {
  const target = targetOf(ctx);
  const path = `/api/v1/asks/${target.id}`;
  const envelope = asObject(await get(path));
  const ask = asObject(field(envelope, "ask"));
  const history = field(envelope, "answers");
  if (
    !ask ||
    ask.id !== target.id ||
    ask.issue_key !== (target.issue ?? null) ||
    ask.kind !== (ctx.entry.kind === "approvals" ? "approval" : "question") ||
    !["open", "answered", "resolved"].includes(stringField(ask, "state")) ||
    !Array.isArray(history) ||
    !(ask.answer === null ? ask.state !== "answered" : completeAnswer(ask.answer)) ||
    !history.every(completeAnswer)
  ) {
    return {
      status: "unknown",
      reason: "Dispatch did not return the complete requested ask and answer history",
    };
  }
  if (target.artifact)
    await readAsk(target, async (requested) => (requested === path ? envelope : get(requested)));
  const unknown = {
    status: "unknown",
    reason: "The Dispatch answer could not be attributed to this session and credential",
  } as const;
  const selected =
    ctx.entry.kind === "approvals"
      ? ctx.entry.action === "approve"
        ? ["Approve"]
        : ctx.entry.action === "request_changes"
          ? ["Request changes"]
          : undefined
      : (ctx.entry.selected ?? []);
  if (!isStrings(selected)) return unknown;
  const expectedToken = stringField(ctx.entry, "token_id");
  const expectedSession = stringField(ctx.entry, "judge_session");
  if (!expectedToken.trim() || !expectedSession.trim()) return unknown;
  const found = new Map<string, unknown>();
  for (const answer of [ask.answer, ...history]) {
    if (
      !matchesActText(field(answer, "text"), ctx.text) ||
      !isDeepStrictEqual(field(answer, "selected") ?? [], selected) ||
      stringField(answer, "user").toLowerCase() !== ctx.config.owner.email.toLowerCase()
    )
      continue;
    const act = field(answer, "act");
    const session = stringField(act, "session");
    const token = stringField(act, "token_id");
    if (session === expectedSession && token === expectedToken) {
      const at = stringField(answer, "at");
      if (!found.has(at)) found.set(at, answer);
    } else if (
      act &&
      (!session || session === expectedSession) &&
      (!token || token === expectedToken)
    ) {
      return unknown;
    }
  }
  if (found.size === 0) {
    return {
      status: "missing",
      reason: "Dispatch showed no matching answer in the requested ask's history",
    };
  }
  const [match] = found;
  if (found.size !== 1 || !match) return unknown;
  const [acted_at, answer] = match;
  const tokenId = expectedToken;
  const source_event_id = await dispatchAnswerEvent(ctx, target.id, acted_at, answer, tokenId, get);
  if (source_event_id === undefined)
    return { status: "unknown", reason: "No exact Dispatch answer event confirms the write" };
  const reviews: unknown[] = [];
  const heads: Record<string, number> = {};
  if (ctx.entry.kind === "approvals") {
    for (const { artifact_id, version } of documentVersions(ctx)) {
      const rows = await get(`/api/v1/artifacts/${artifact_id}/reviews`);
      if (!Array.isArray(rows)) return unknown;
      const own = rows.filter((review: unknown) => {
        const actor = field(review, "actor");
        return (
          field(review, "ask_id") === target.id &&
          field(review, "version") === version &&
          field(review, "state") ===
            (ctx.entry.action === "approve" ? "approved" : "changes_requested") &&
          matchesActText(field(review, "reason"), ctx.text) &&
          ownsAct(ctx, field(actor, "act"), tokenId) &&
          stringField(actor, "id").toLowerCase() === ctx.config.owner.email.toLowerCase()
        );
      });
      if (own.length !== 1) return unknown;
      reviews.push(own[0]);
      heads[artifact_id] = await documentHead(artifact_id, get);
    }
  }
  return {
    status: "confirmed",
    receipt: {
      source_id: String(source_event_id),
      acted_at,
      source_id_kind: "event",
      source_event_id,
      token_id: tokenId,
      link:
        dispatchAnswerEventLink(ctx.entry.item ?? "", ctx.entry.kind, source_event_id) ??
        ctx.entry.item ??
        "",
      decision: dispatchAnswerDecision(answer),
      read_back: { ask, answer, reviews, heads },
    },
  };
}
