import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  parseAsOfAbsent,
} from "../../packages/contracts/src/dispatch-api-limits";
import {
  type Actor,
  type Cursor,
  compareTime,
  type DispatchKind,
  dispatchInbox,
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
            `${required(doc.artifact_id, "approval artifact")}:${id(doc.version, "approval version")}`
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
    const identity = object((await this.client.get("/api/v1/whoami")).body, "Dispatch identity");
    const login =
      identity.kind === "user" ? identity.login : identity.kind === "agent" ? identity.owner : null;
    if (!matching(login, this.config.owner)) throw new SourceError("Dispatch owner mismatch");
    if (identity.cut != null)
      throw new SourceError("Dispatch identity is restricted to a historical cut");
  }

  async waiting(cut?: string): Promise<Snapshot> {
    const waiting: Snapshot = Object.fromEntries(dispatchKinds.map((kind) => [kind, []]));
    for (const ask of rows((await this.client.get(dispatchInbox, cut)).body, "Dispatch Inbox")) {
      const kind = kindOf(ask.kind);
      if (!matching(ask.waiting_on_person, this.config.owner))
        throw new SourceError("Dispatch Inbox returned a row without the requested owner");
      if (ask.state !== "open" || (ask.waiting_on !== "human" && ask.waiting_on !== "agent")) {
        throw new SourceError(
          "Dispatch Inbox returned a row without its open state and waiting turn"
        );
      }
      if (ask.waiting_on === "human") waiting[kind]?.push(itemOf(ask, this.config.owner));
    }
    return waiting;
  }

  async anchor(cut: string): Promise<DispatchEvent | undefined> {
    let [newest] = await this.page(0, 1, cut);
    if (newest === undefined) return undefined;
    let upper = newest.id;
    for (;;) {
      const [next] = await this.page(upper, 1, cut);
      if (next === undefined) break;
      newest = next;
      upper = Math.max(next.id, upper * 2);
      if (!Number.isSafeInteger(upper))
        throw new SourceError("Dispatch initial cursor exceeds the safe integer bound");
    }
    while (upper > newest.id) {
      const [next] = await this.page(Math.floor((newest.id + upper) / 2), 1, cut);
      if (next === undefined) upper = Math.floor((newest.id + upper) / 2);
      else newest = next;
    }
    return newest;
  }

  async poll(
    cursor: Cursor,
    active: ReadonlyMap<string, HistoryEvent | EvidenceItem>,
    start: string,
    end: string | null
  ) {
    const events: HistoryEvent[] = [];
    const waiting = new Map(active);
    let after = cursor.dispatch;
    let through = cursor.dispatch_at;
    let count = 0;
    for (;;) {
      const page = await this.page(after, pageSize);
      count += page.length;
      for (const event of page) {
        after = event.id;
        if (through === null || compareTime(event.at, through) > 0) through = event.at;
        if (compareTime(event.at, start) <= 0 || (end !== null && compareTime(event.at, end) > 0))
          continue;
        const normalized = await this.lifecycle(event, waiting);
        if (normalized !== undefined) {
          events.push(normalized);
          if (normalized.action === "arrival") waiting.set(normalized.item, normalized);
          else waiting.delete(normalized.item);
        }
      }
      if (page.length < pageSize) return { events, count, after, through };
    }
  }

  private async page(after: number, limit: number, cut?: string): Promise<DispatchEvent[]> {
    const { body } = await this.client.get(`${dispatchLog}?after=${after}&limit=${limit}`, cut);
    const page = rows(body, "Dispatch event page");
    if (page.length > limit)
      throw new SourceError("Dispatch event page exceeded its requested limit");
    let previous = after;
    return page.map((row) => {
      const event = {
        id: id(row.id, "Dispatch event id"),
        type: required(row.type, "Dispatch event type"),
        at: time(row.created_at, "Dispatch event time"),
        row,
      };
      if (event.id <= previous)
        throw new SourceError("Dispatch event ids did not advance in source order");
      previous = event.id;
      return event;
    });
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
    const act = answer?.act == null ? null : object(answer.act, "Dispatch answer act");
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
        ? {
            answer_act:
              act === null
                ? null
                : {
                    session: text(act.session),
                    token_id: text(act.token_id),
                    has_personal_token: act.token_id != null || act.token_name != null,
                  },
          }
        : {}),
    };
  }
}
