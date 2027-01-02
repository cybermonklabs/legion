import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  parseAsOfAbsent,
} from "../../packages/contracts/src/dispatch-api-limits";
import { listWaitingAsks, readEventPage } from "./dispatch-source.ts";
import {
  type Actor,
  type Cursor,
  compareTime,
  type DispatchKind,
  dispatchArtifactReviewOutcome,
  dispatchIdentity,
  dispatchKinds,
  dispatchLog,
  type EvidenceItem,
  type HistoryEvent,
  id,
  matching,
  object,
  ReadClient,
  type ReadConfig,
  type Row,
  recordTime,
  required,
  rows,
  type Snapshot,
  SourceError,
  text,
  time,
} from "./record-model.ts";
import { dispatchUUID } from "./request-evidence.ts";

const pageSize = 1000;
const askEvents = new Set([
  "ask.opened",
  "ask.edited",
  "ask.answered",
  "ask.resolved",
  "ask.asked_of",
  "ask.handed_back",
]);

interface DispatchEvent {
  id: number;
  type: string;
  at: string;
  row: Row;
}

function answerAct(value: unknown) {
  if (value == null) return null;
  const act = object(value, "Dispatch answer act");
  return {
    session: text(act.session),
    token_id: text(act.token_id),
    has_personal_token: act.token_id != null || act.token_name != null,
  };
}

function kindOf(value: unknown): DispatchKind {
  switch (value) {
    case "approval":
      return "approvals";
    case "question":
    case "decision":
      return "questions";
    default:
      throw new SourceError("Dispatch ask carried an unknown kind");
  }
}

function itemOf(ask: Row, target: string): EvidenceItem {
  const opened = ask.opened_event_id;
  let revision =
    typeof ask.revision === "number"
      ? String(id(ask.revision, "ask revision"))
      : text(ask.edited_at);
  if (ask.kind === "approval" && ask.approval != null) {
    const approval = object(ask.approval, "approval request");
    if (Array.isArray(approval.documents) && approval.documents.length > 0) {
      revision = rows(approval.documents, "approval documents")
        .map(
          (doc) =>
            `${required(doc.artifact_id, "approval artifact")}:${id(
              doc.requested_version ?? doc.version,
              "approval version"
            )}`
        )
        .sort()
        .join(",");
    } else if (typeof approval.version === "number") {
      revision = String(id(approval.version, "approval version"));
    }
  }
  return {
    item: required(ask.id, "ask id"),
    target,
    revision,
    source_at: ask.created_at == null ? null : time(ask.created_at, "ask creation"),
    event_id: opened == null ? null : String(id(opened, "opened event id")),
  };
}

export class DispatchRecorder {
  private client: ReadClient;

  constructor(private config: ReadConfig) {
    this.client = new ReadClient(config, "dispatch");
  }

  async checkIdentity(): Promise<void> {
    const identity = object((await this.client.get(dispatchIdentity)).body, "Dispatch identity");
    if (
      (identity.kind !== "user" && identity.kind !== "agent") ||
      !matching(identity.person, this.config.owner)
    ) {
      throw new SourceError("Dispatch owner mismatch");
    }
    if (identity.cut !== null)
      throw new SourceError("Dispatch identity did not confirm unrestricted current reads");
  }

  async waiting(cut?: string): Promise<Snapshot> {
    const waiting: Snapshot = Object.fromEntries(dispatchKinds.map((kind) => [kind, []]));
    const { items: asks } = await listWaitingAsks(this.client.get.bind(this.client), {
      waitingOn: this.config.owner,
      asOf: cut,
    });
    for (const ask of asks) {
      if (ask.waiting_on === "human") {
        waiting[kindOf(ask.kind)]?.push({
          ...itemOf(ask, this.config.owner),
          last_reply_at: ask.last_reply?.created_at ?? null,
        });
      }
    }
    return waiting;
  }

  async anchor(cut: string): Promise<DispatchEvent | undefined> {
    const { items } = await readEventPage(this.client.get.bind(this.client), {
      sort: "-id",
      limit: 1,
      asOf: cut,
    });
    const [row] = items;
    return row ? { id: row.id, type: row.type, at: row.created_at, row } : undefined;
  }

  async poll(
    cursor: Cursor,
    active: ReadonlyMap<string, HistoryEvent | EvidenceItem>,
    start: string,
    end: string | null
  ) {
    const events: HistoryEvent[] = [];
    const reviews: Row[] = [];
    const waiting = new Map(active);
    let after = cursor.dispatch;
    let through = cursor.dispatch_at;
    let count = 0;
    for (;;) {
      const page = await readEventPage(this.client.get.bind(this.client), {
        after,
        limit: pageSize,
      });
      count += page.items.length;
      for (const row of page.items) {
        const event = { id: row.id, type: row.type, at: row.created_at, row };
        after = event.id;
        if (through === null || compareTime(event.at, through) > 0) through = event.at;
        if (compareTime(event.at, start) <= 0 || (end !== null && compareTime(event.at, end) > 0))
          continue;
        const review = this.artifactReview(event);
        if (review) reviews.push(review);
        const normalized = await this.lifecycle(event, waiting);
        if (normalized !== undefined) {
          events.push(normalized);
          if (normalized.action === "arrival") waiting.set(normalized.item, normalized);
          else waiting.delete(normalized.item);
        }
      }
      if (page.next != null) {
        const query = new URLSearchParams(page.next.slice(dispatchLog.length + 1));
        if (
          [...query.keys()].some((key) => key !== "after" && key !== "limit" && key !== "sort") ||
          query.getAll("sort").some((sort) => sort !== "id")
        ) {
          throw new SourceError("Dispatch event continuation changed its scope or order");
        }
        const values = query.getAll("after");
        const next = values.length === 1 && /^[0-9]+$/.test(values[0]) ? Number(values[0]) : NaN;
        if (page.items.length === 0 || next !== after)
          throw new SourceError(
            "Dispatch event continuation did not match the last observed event"
          );
      } else if (page.next === null || page.items.length < pageSize) {
        return { events, reviews, count, after, through };
      }
    }
  }

  private artifactReview(event: DispatchEvent): Row | undefined {
    if (dispatchArtifactReviewOutcome(event.type) === undefined) return;
    const a = object(event.row.actor, "Dispatch review actor");
    if (a.kind !== "user" || a.proven !== true || !matching(a.id, this.config.owner)) return;
    const payload = object(event.row.payload, "Dispatch artifact review event payload");
    if (payload.kind !== "person" || payload.ask_id !== null || payload.carries_version !== null)
      return;
    const item = dispatchUUID(payload.artifact_id);
    const version = id(payload.version, "Dispatch artifact review version");
    if (!item || version === 0 || (event.row.artifact_id != null && event.row.artifact_id !== item))
      throw new SourceError("Dispatch standalone review did not name a valid artifact and version");
    const actorId = required(a.id, "Dispatch review actor ID");
    return {
      type: "dispatch_artifact_review",
      source: "dispatch",
      transport: dispatchLog,
      scope: this.config.owner,
      item,
      version,
      event_id: String(event.id),
      source_type: event.type,
      source_at: event.at,
      observed_at: recordTime(),
      actor: { kind: "user", id: actorId, proven: true },
      answer_at: event.at,
      answer_by: actorId,
      answer_act: answerAct(a.act),
    };
  }

  private async lifecycle(
    event: DispatchEvent,
    waiting: ReadonlyMap<string, HistoryEvent | EvidenceItem>
  ): Promise<HistoryEvent | undefined> {
    if (!askEvents.has(event.type)) return undefined;
    const payload = object(event.row.payload, "Dispatch ask event payload");
    const item = required(payload.id, "Dispatch event ask id");
    const kind = kindOf(payload.kind);
    const prior = waiting.get(item);
    const terminal = event.type === "ask.answered" || event.type === "ask.resolved";
    if (
      terminal &&
      (prior === undefined || payload.previous_answer != null || payload.restored === true)
    )
      return undefined;
    let evidence = payload;
    let action: HistoryEvent["action"] = "close";
    let capture = prior;
    if (!terminal) {
      let absent: string[] = [];
      if (text(payload.waiting_on) === null || text(payload.waiting_on_person) === null) {
        const path = `/api/v2/asks/${encodeURIComponent(item)}`;
        const { body, headers } = await this.client.get(path, event.at);
        evidence = object(body, "historical Dispatch ask");
        if (evidence.id !== item || evidence.kind !== payload.kind) {
          throw new SourceError("historical Dispatch ask did not match the event item and kind");
        }
        absent = parseAsOfAbsent(headers.get(DISPATCH_AS_OF_ABSENT_HEADER));
      }
      if (
        event.type === "ask.edited" &&
        (evidence.state === "answered" || evidence.state === "resolved")
      )
        return undefined;
      if (
        evidence.state !== "open" ||
        (evidence.waiting_on !== "agent" && evidence.waiting_on !== "human")
      ) {
        throw new SourceError(
          "historical Dispatch ask has no authoritative open state and waiting turn"
        );
      }
      if (evidence.waiting_on === "human" && absent.includes("/waiting_on_person")) {
        throw new SourceError("historical Dispatch waiting person was unavailable at the cut");
      }
      if (
        evidence.waiting_on === "human" &&
        evidence.waiting_on_person !== undefined &&
        (typeof evidence.waiting_on_person !== "string" || evidence.waiting_on_person.trim() === "")
      ) {
        throw new SourceError("historical Dispatch waiting person was invalid");
      }
      const eligible =
        evidence.waiting_on === "human" && matching(evidence.waiting_on_person, this.config.owner);
      if (eligible) {
        if (kind === "approvals" && absent.includes("/approval/documents")) {
          throw new SourceError(
            "historical Dispatch approval documents were unavailable at the cut"
          );
        }
        capture = itemOf(evidence, this.config.owner);
        if (
          prior !== undefined &&
          (event.type !== "ask.edited" ||
            capture.revision === null ||
            capture.revision === prior.revision)
        )
          return undefined;
        action = "arrival";
      } else if (prior === undefined) return undefined;
    }
    const a = object(event.row.actor, "Dispatch actor");
    const actor: Actor = {
      id: required(a.id, "Dispatch actor id"),
      kind: required(a.kind, "Dispatch actor kind"),
    };
    if (typeof a.proven === "boolean") actor.proven = a.proven;
    const actingOwner = text(a.owner);
    if (actingOwner !== null) actor.owner = actingOwner;
    const answer = payload.answer == null ? null : object(payload.answer, "Dispatch event answer");
    return {
      ...capture,
      item,
      revision: capture?.revision ?? null,
      target: this.config.owner,
      type: "event",
      source: "dispatch",
      transport: dispatchLog,
      scope: this.config.owner,
      event_id: String(event.id),
      source_at: event.at,
      observed_at: recordTime(),
      source_type: event.type,
      kind,
      action,
      actor,
      source_ref: `${dispatchLog}?after=${event.id - 1}&limit=1`,
      ...(text(answer?.at) ? { answer_at: time(answer?.at, "Dispatch answer time") } : {}),
      ...(text(answer?.user) ? { answer_by: required(answer?.user, "Dispatch answer actor") } : {}),
      ...(event.type === "ask.answered" && answer !== null
        ? { answer_act: answerAct(answer.act) }
        : {}),
    };
  }
}
