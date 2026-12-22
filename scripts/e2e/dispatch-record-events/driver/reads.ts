// What alice reads of Dispatch: an issue's events, the whole events log, the issue listing and the
// steps read, and the read mark that turns her unread dot off.
import { type Json, listOf, must } from "./http";
import { options } from "./options";
import { sessions } from "./state";

export async function issueEvents(key: string, version: 1 | 2 = 1): Promise<Json[]> {
  const out: Json[] = [];
  let after = 0;
  for (;;) {
    const page = listOf(
      await must("GET", `/api/v${version}/issues/${key}/events?after=${after}&limit=200`, {
        cookie: sessions.alice,
      })
    );
    out.push(...page);
    if (page.length < 200) return out;
    after = page[page.length - 1].seq;
  }
}

export async function logAfter(afterId: number): Promise<Json[]> {
  const out: Json[] = [];
  let after = afterId;
  for (;;) {
    const page = listOf(
      await must("GET", `/api/v1/events/log?after=${after}&limit=1000`, {
        cookie: sessions.alice,
      })
    );
    out.push(...page);
    if (page.length < 1000) return out;
    after = page[page.length - 1].id;
  }
}

export async function logHead(): Promise<number> {
  const all = await logAfter(0);
  return all.length ? all[all.length - 1].id : 0;
}

export async function listed(key: string): Promise<Json | undefined> {
  return listOf(
    await must("GET", `/api/v1/issues?project=${options.project}`, { cookie: sessions.alice })
  ).find((row) => row.key === key);
}

export async function lastSeq(key: string): Promise<number> {
  return (await listed(key))?.last_seq ?? -1;
}

export async function markRead(key: string, seq: number): Promise<void> {
  await must(
    "PUT",
    `/api/v1/me/issues/${key}/state`,
    { cookie: sessions.alice },
    { last_read_seq: seq }
  );
}

export async function stepRecord(key: string, id: string): Promise<Json | undefined> {
  const steps = await must("GET", `/api/v1/issues/${key}/steps`, { cookie: sessions.alice });
  for (const task of steps.tasks ?? [])
    for (const run of task.steps ?? []) if (run.id === id) return run;
  return undefined;
}

export const withoutChanged = (payload: Json) => {
  const { changed: _changed, ...rest } = payload ?? {};
  return rest;
};

export const withoutAudience = (answer: Json | undefined) => {
  const { write_recipients: _audience, ...rest } = answer ?? {};
  return rest;
};
