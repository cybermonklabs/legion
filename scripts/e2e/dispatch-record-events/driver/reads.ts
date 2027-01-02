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
  const query = `project=${options.project}&key=${key}`;
  const [issue] = listOf(
    await must("GET", `/api/v2/issues?${query}`, { cookie: sessions.alice })
  );
  return issue;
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

export async function stepRecords(key: string): Promise<Json[]> {
  const page = await must("GET", `/api/v2/issues/${key}/step-tasks?limit=200`, {
    cookie: sessions.alice,
  });
  const tasks: Json[] = page.items ?? [];
  if (page.total > tasks.length)
    throw new Error(`${key} has ${page.total} step tasks, more than one page holds`);
  return tasks.flatMap((task) => task.steps ?? []);
}

export async function stepRecord(key: string, id: string): Promise<Json | undefined> {
  return (await stepRecords(key)).find((run) => run.id === id);
}

export const withoutChanged = (payload: Json) => {
  const { changed: _changed, ...rest } = payload ?? {};
  return rest;
};

export const withoutAudience = (answer: Json | undefined) => {
  const { write_recipients: _audience, ...rest } = answer ?? {};
  return rest;
};
