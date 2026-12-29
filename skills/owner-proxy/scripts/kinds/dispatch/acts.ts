import { isDeepStrictEqual } from "node:util";
import { linkedGitHubItem, linkedReceiptMatches } from "../../lib/act-linked.ts";
import type { ActCheck, ActContext, ActWrite, PreparedAct } from "../../lib/act-types.ts";
import { dispatchAskTarget, readAsk } from "../../lib/dispatch-ask.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import { documentHead, documentVersions } from "./act-documents.ts";
import { dispatchAnswerEvent } from "./act-event.ts";
import { askItem } from "./shape.ts";
import { readAsDispatchOwner } from "./transport.ts";

type Read = (path: string) => Promise<unknown>;

export async function dispatchActRouteFailure(
  kind: string,
  origin: string,
  get: Read
): Promise<string | undefined> {
  const approval = kind === "approvals";
  const indexes = [
    {
      path: "/api/v1",
      rows: "routes",
      required: [
        "GET /api/v1/asks/{id}",
        "GET /api/v1/events/log",
        ...(approval
          ? ["GET /api/v1/artifacts/{id}", "GET /api/v1/artifacts/{id}/reviews"]
          : ["POST /api/v1/asks/{id}/answer"]),
      ],
    },
    {
      path: "/api/v2",
      rows: "items",
      required: [
        "GET /api/v2/events/{id}",
        ...(approval ? ["POST /api/v2/artifacts/{id}/approval-request-reviews"] : []),
      ],
    },
  ];
  for (const { path, rows, required } of indexes) {
    const index = await get(path).catch(() => undefined);
    const entries = field(index, rows);
    if (
      !Array.isArray(entries) ||
      !entries.length ||
      (rows === "items" &&
        (field(index, "offset") !== 0 || field(index, "total") !== entries.length))
    ) {
      return `Dispatch at ${origin} did not provide a complete route list at GET ${path}.`;
    }
    const served = new Set(
      entries.map((entry) => `${stringField(entry, "method")} ${stringField(entry, "path")}`)
    );
    const missing = required.filter((route) => !served.has(route));
    if (missing.length) return `Dispatch at ${origin} does not serve ${missing.join(", ")}.`;
  }
}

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

export async function verifyDispatchAct(
  ctx: ActContext,
  get: Read = (path) => readAsDispatchOwner(ctx.config, path)
): Promise<ActCheck> {
  const target = targetOf(ctx);
  const envelope = asObject(await get(`/api/v1/asks/${target.id}`));
  const ask = asObject(field(envelope, "ask"));
  const unknown = {
    status: "unknown",
    reason: "The source did not show this session and credential's act",
  } as const;
  if (!ask || ask.id !== target.id) return unknown;
  const expectedToken = stringField(ctx.entry, "token_id");
  const found = new Map<string, { at: string; answer: unknown; tokenId: string }>();
  const history = envelope?.answers;
  for (const answer of [ask.answer, ...(Array.isArray(history) ? history : [])]) {
    const at = stringField(answer, "at");
    const act = field(answer, "act");
    const tokenId = stringField(act, "token_id");
    if (
      Number.isFinite(Date.parse(at)) &&
      field(answer, "text") === ctx.text &&
      stringField(answer, "user").toLowerCase() === ctx.config.owner.email.toLowerCase() &&
      tokenId.trim() &&
      (!expectedToken || tokenId === expectedToken) &&
      ownsAct(ctx, act, tokenId)
    ) {
      const key = JSON.stringify([at, tokenId]);
      if (!found.has(key)) found.set(key, { at, answer, tokenId });
    }
  }
  const [match] = found.values();
  if (found.size !== 1 || !match) return unknown;
  const { at: acted_at, answer, tokenId } = match;
  const source_event_id = await dispatchAnswerEvent(ctx, target.id, acted_at, tokenId, get);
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
          field(review, "reason") === ctx.text &&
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
      link: ctx.entry.item ?? "",
      read_back: { ask, answer, reviews, heads },
    },
  };
}
