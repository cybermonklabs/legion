import { getOk } from "./commands.ts";
import { asObject } from "./json.ts";
import { learningDispatchGet } from "./learning-dispatch-create.ts";
import { timestampMicros } from "./timestamp.ts";

export const getLearning = (path: string) => getOk(learningDispatchGet, path);

const pageSize = 100;

type SourceEvent = Record<string, unknown> & { id: number; created_at: string };

async function eventPage(params: URLSearchParams, limit: number): Promise<SourceEvent[]> {
  params.set("limit", String(limit));
  const items = asObject(await getLearning(`/api/v2/events?${params}`))?.items;
  if (!Array.isArray(items) || items.length > limit)
    throw new Error("Dispatch did not return a valid source event page");
  return items.map((item) => {
    const event = asObject(item);
    const { id, created_at } = event ?? {};
    if (
      typeof id !== "number" ||
      !Number.isSafeInteger(id) ||
      id < 1 ||
      typeof created_at !== "string" ||
      timestampMicros(created_at) === undefined
    ) {
      throw new Error("Dispatch returned an invalid source event");
    }
    return { ...event, id, created_at };
  });
}

export async function learningEventHead() {
  const [last] = await eventPage(new URLSearchParams({ sort: "-id" }), 1);
  return last?.id ?? 0;
}

export async function* learningEvents(head: number, cursor: number | undefined, from: Date) {
  if ((cursor ?? 0) > head || !Number.isSafeInteger(head + 1))
    throw new Error("The Dispatch source event head cannot extend the saved cursor");
  if ((cursor ?? 0) === head) return;
  if (cursor === undefined) {
    // On the first day, use the existing recent-history window to seed the cursor.
    let before = head + 1;
    for (;;) {
      const page = await eventPage(
        new URLSearchParams({ sort: "-id", before: String(before) }),
        pageSize
      );
      if (before === head + 1 && page[0]?.id !== head)
        throw new Error("Dispatch did not return the captured source event");
      let recent = false;
      for (const event of page) {
        if (event.id >= before) throw new Error("Dispatch returned source events out of order");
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
      pageSize
    );
    for (const event of page) {
      if (event.id <= after || event.id > head)
        throw new Error("Dispatch returned source events outside the requested ID range");
      after = event.id;
      yield event;
    }
    if (page.length < pageSize && after < head)
      throw new Error("Dispatch did not reach the captured source event");
  }
}

type ScopedLearningEvent = Record<string, unknown> & { id: number; seq: number };

async function scopedEventPage(root: string, query: string, limit: number) {
  const values = await getLearning(`${root}/events?${query}`);
  if (!Array.isArray(values) || values.length > limit)
    throw new Error(`Dispatch did not return a valid event page for ${root}`);
  return values.map((value): ScopedLearningEvent => {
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
      throw new Error(`Dispatch returned an invalid event ID or sequence for ${root}`);
    return { ...event, id, seq };
  });
}

export async function scopedLearningEvent(root: string, id: number) {
  const [event] = await scopedEventPage(root, `ids=${id}`, 1);
  if (event && event.id !== id) throw new Error(`Dispatch did not return event ${id} for ${root}`);
  return event;
}

export async function* scopedLearningEvents(root: string, from = 0) {
  let after = from;
  for (;;) {
    const page = await scopedEventPage(
      root,
      `after=${after}&order=asc&limit=${pageSize}`,
      pageSize
    );
    for (const event of page) {
      if (event.seq <= after)
        throw new Error(`Dispatch returned events out of sequence for ${root}`);
      after = event.seq;
      yield event;
    }
    if (page.length < pageSize) return;
  }
}
