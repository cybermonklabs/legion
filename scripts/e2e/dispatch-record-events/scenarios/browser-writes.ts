// The writes of run.sh's browser mode, which browser.ts beside acc.ts runs as phases around what
// alice's Chromium shows: the dashboard's seed, a live step write, and bob's live message.
import { iso } from "../driver/clock";
import { asDaemon, type Json, req, signIn } from "../driver/http";
import { lastSeq, listed, markRead } from "../driver/reads";
import { check } from "../driver/report";
import { loadState, saveState, sessions } from "../driver/state";
import { identity, makeProject, newIssue } from "../driver/writes";

export async function browserSeed(): Promise<void> {
  sessions.alice = await signIn("alice");
  sessions.bob = await signIn("bob");
  await makeProject("Dashboard");
  const quiet = await newIssue("Record writes only");
  const loud = await newIssue("A message too");
  for (const key of [quiet, loud]) await markRead(key, await lastSeq(key));
  const run = crypto.randomUUID();
  const writes = [
    await asDaemon("PUT", `/api/v1/issues/${quiet}/plans/${crypto.randomUUID()}`, {
      generation: 1,
      source: "default",
      tasks: [{ id: "default", needs: [], steps: ["implementer", "tester"] }],
    }),
    await asDaemon("PUT", `/api/v1/issues/${quiet}/steps/${run}`, {
      ...identity(1, "implementer", "implementation"),
      agent: "i",
      started_at: iso(),
    }),
    await asDaemon("PUT", `/api/v1/issues/${quiet}/steps/${run}`, {
      ...identity(1, "implementer", "implementation"),
      ended_at: iso(),
      model: "m",
      result: "failed",
      returned_to: 1,
    }),
  ];
  const message = await req(
    "POST",
    `/api/v1/issues/${loud}/messages`,
    { cookie: sessions.bob },
    { body: "bob's message" }
  );
  check(
    "the dashboard seed's writes land",
    writes.every((write) => write.status === 200) && message.status < 300,
    [...writes.map((write) => write.status), message.status]
  );
  const state: Json = { keys: { loud, quiet } };
  for (const key of [quiet, loud]) state[key] = { title: (await listed(key))?.title };
  saveState(state);
}

export async function browserLive(): Promise<void> {
  sessions.alice = await signIn("alice");
  const state = loadState();
  const write = await asDaemon(
    "PUT",
    `/api/v1/issues/${state.keys.quiet}/steps/${crypto.randomUUID()}`,
    { ...identity(2, "tester", "testing"), agent: "t", started_at: iso() }
  );
  check("the live step write lands", write.status === 200, write.status);
}

export async function browserLoud(): Promise<void> {
  sessions.bob = await signIn("bob");
  const state = loadState();
  const message = await req(
    "POST",
    `/api/v1/issues/${state.keys.quiet}/messages`,
    { cookie: sessions.bob },
    { body: "bob, while alice's board is open" }
  );
  check("the live message lands", message.status < 300, message.status);
}
