import { getOk } from "./commands.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import type { DailyFactRead } from "./learning-daily-history-read.ts";
import { learningDispatchGet } from "./learning-dispatch-read.ts";
import { timestampMicros } from "./timestamp.ts";

export const getLearning = (path: string) => getOk(learningDispatchGet, path);
export const readLearning: DailyFactRead = async (path, decode) => decode(await getLearning(path));

const pageSize = 100;

type SourceEvent = Record<string, unknown> & { id: number; created_at: string };

async function eventPage(
  params: URLSearchParams,
  limit: number,
  read: DailyFactRead,
  verify: (rows: SourceEvent[]) => void = () => {},
  identity?: string
): Promise<SourceEvent[]> {
  params.set("limit", String(limit));
  return read(
    `/api/v2/events?${params}`,
    (body) => {
      const items = asObject(body)?.items;
      if (!Array.isArray(items) || items.length > limit)
        throw new UnreadableJudgeFact("Dispatch did not return a valid source event page");
      const rows = items.map((item) => {
        const event = asObject(item);
        const { id, created_at } = event ?? {};
        if (
          typeof id !== "number" ||
          !Number.isSafeInteger(id) ||
          id < 1 ||
          typeof created_at !== "string" ||
          timestampMicros(created_at) === undefined
        )
          throw new UnreadableJudgeFact("Dispatch returned an invalid source event");
        return { ...event, id, created_at };
      });
      verify(rows);
      return rows;
    },
    identity
  );
}

export async function learningEventHead(read = readLearning, minimum = 0) {
  const [last] = await eventPage(new URLSearchParams({ sort: "-id" }), 1, read, ([event]) => {
    const head = event?.id ?? 0;
    if (head < minimum || !Number.isSafeInteger(head + 1))
      throw new UnreadableJudgeFact(
        "The Dispatch source event head cannot extend the saved cursor"
      );
  });
  return last?.id ?? 0;
}

export async function* learningEvents(
  head: number,
  cursor: number | undefined,
  from: Date,
  read = readLearning
) {
  if ((cursor ?? 0) > head || !Number.isSafeInteger(head + 1))
    throw new Error("The Dispatch source event head cannot extend the saved cursor");
  if ((cursor ?? 0) === head) return;
  if (cursor === undefined) {
    // On the first day, use the existing recent-history window to seed the cursor.
    let before = head + 1;
    for (let pageIndex = 1; ; pageIndex++) {
      const page = await eventPage(
        new URLSearchParams({ sort: "-id", before: String(before) }),
        pageSize,
        read,
        (rows) => {
          if (before === head + 1 && rows[0]?.id !== head)
            throw new UnreadableJudgeFact("Dispatch did not return the captured source event");
          let previous = before;
          for (const { id } of rows) {
            if (id >= previous)
              throw new UnreadableJudgeFact("Dispatch returned source events out of order");
            previous = id;
          }
        },
        `/api/v2/events descending page ${pageIndex}`
      );
      let recent = false;
      for (const event of page) {
        before = event.id;
        if (Date.parse(event.created_at) < +from) continue;
        recent = true;
        yield event;
      }
      if (!recent || page.length < pageSize) return;
    }
  }
  let after = cursor;
  while (after < head) {
    const page = await eventPage(
      new URLSearchParams({ sort: "id", after: String(after), before: String(head + 1) }),
      pageSize,
      read,
      (rows) => {
        let previous = after;
        for (const { id } of rows) {
          if (id <= previous || id > head)
            throw new UnreadableJudgeFact(
              "Dispatch returned source events outside the requested ID range"
            );
          previous = id;
        }
        if (rows.length < pageSize && previous < head)
          throw new Error("Dispatch did not reach the captured source event");
      },
      `/api/v2/events ascending page after ${after}`
    );
    for (const event of page) {
      after = event.id;
      yield event;
    }
  }
}

export type ScopedLearningEvent = Record<string, unknown> & { id: number; seq: number };

async function scopedEventPage(
  root: string,
  query: string,
  limit: number,
  read: DailyFactRead,
  verify: (rows: ScopedLearningEvent[]) => void
) {
  return read(`${root}/events?${query}`, (values) => {
    if (!Array.isArray(values) || values.length > limit)
      throw new UnreadableJudgeFact(`Dispatch did not return a valid event page for ${root}`);
    const rows = values.map((value): ScopedLearningEvent => {
      const event = asObject(value);
      const { id, seq } = event ?? {};
      if (
        typeof id !== "number" ||
        !Number.isSafeInteger(id) ||
        id < 1 ||
        typeof seq !== "number" ||
        !Number.isSafeInteger(seq) ||
        seq < 1
      )
        throw new UnreadableJudgeFact(
          `Dispatch returned an invalid event ID or sequence for ${root}`
        );
      return { ...event, id, seq };
    });
    verify(rows);
    return rows;
  });
}

export async function scopedLearningEvent(
  root: string,
  id: number,
  read = readLearning,
  verify?: (event: ScopedLearningEvent | undefined) => void
) {
  const [event] = await scopedEventPage(root, `ids=${id}`, 1, read, ([result]) => {
    if (result && result.id !== id)
      throw new UnreadableJudgeFact(`Dispatch did not return event ${id} for ${root}`);
    verify?.(result);
  });
  return event;
}

export async function* scopedLearningEvents(
  root: string,
  from = 0,
  read = readLearning,
  through?: number,
  verify?: (event: ScopedLearningEvent) => void
) {
  let after = from;
  for (;;) {
    const page = await scopedEventPage(
      root,
      `after=${after}&order=asc&limit=${pageSize}`,
      pageSize,
      read,
      (rows) => {
        let previous = after;
        for (const event of rows) {
          const { seq, type } = event;
          if (seq <= previous)
            throw new UnreadableJudgeFact(`Dispatch returned events out of sequence for ${root}`);
          if (through !== undefined && seq <= through && typeof type !== "string")
            throw new UnreadableJudgeFact(
              `Dispatch omitted the event type at position ${seq} for ${root}`
            );
          if (through === undefined || seq <= through) verify?.(event);
          previous = seq;
        }
        if (
          through !== undefined &&
          (rows.length < pageSize || previous >= through) &&
          !rows.some(({ seq }) => seq === through)
        )
          throw new Error(`Dispatch did not return events through position ${through} for ${root}`);
      }
    );
    for (const event of page) {
      after = event.seq;
      yield event;
      if (after === through) return;
    }
    if (page.length < pageSize) return;
  }
}
