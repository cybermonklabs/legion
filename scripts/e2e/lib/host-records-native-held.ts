import { strict as assert } from "node:assert";
import { readFileSync } from "node:fs";
import { arrives, asks, judged, type NativeSession, rowsWith } from "./host-records-native-checks";
import { LATE_COPY_MS, marker } from "./host-records-pi-real-native";
import { command, type Json, jsonl, Refusal, until } from "./host-records-runtime";

/** Dispatch hears of a waiting message after ten seconds. */
const TOLD_WITHIN_MS = 90_000;
const STAYS_SILENT_MS = 60_000;

/** The scratch database of this run's own Dispatch. */
function ofDispatch({ dispatchDatabaseFile }: NativeSession["rig"]): NodeJS.ProcessEnv {
  if (dispatchDatabaseFile === undefined) throw new Refusal("The stack names no scratch Dispatch database");
  const { hostname, port, username, password, pathname } = new URL(readFileSync(dispatchDatabaseFile, "utf8").trim());
  return { PATH: process.env.PATH, PGHOST: hostname, PGPORT: port || "5432", PGUSER: decodeURIComponent(username), PGPASSWORD: decodeURIComponent(password), PGDATABASE: pathname.slice(1) };
}

/**
 * The session's records can't be read, and then another agent sends a message, and later a person. Dispatch counts the person's message alone, for as long
 * as it waits, and no longer once it has come. Each of the two shows once.
 */
export async function tellsHowManyWait(session: NativeSession, silencesTheRecords: () => () => void): Promise<void> {
  const { relay, rig, log } = session;
  await session.begin();
  const id = session.id();
  // Once one project is private, Dispatch lists an agent to a person only where it knows a project of the agent. Nothing in this set-up writes that down, so the case does.
  await relay.ensureIssue("NAT", "The project of the session that waits");
  await command(["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", `insert into session_projects_filled default values on conflict do nothing; insert into session_projects (session_id, project_key) values ('${id}', 'NAT') on conflict do nothing`], undefined, ofDispatch(rig));
  await arrives(session, marker("handled-before-the-silence"));
  await asks(session);
  const from = Date.now();
  const seen: { afterMs: number; held: Json | null }[] = [];
  const answers: { afterMs: number; path: string; status: number; body: string }[] = [];
  const reads = async (path: string): Promise<{ readonly response: Response; readonly body: Json }> => {
    const response = await fetch(`${rig.dispatch}${path}`, { headers: { "X-Dispatch-User": "host-records-proof" }, signal: AbortSignal.timeout(10_000) });
    const text = await response.text();
    const last = answers.findLast((each) => each.path === path);
    if (last?.status !== response.status || last.body.length !== Math.min(text.length, 900)) answers.push({ afterMs: Date.now() - from, path, status: response.status, body: text.slice(0, 900) });
    return { response, body: JSON.parse(text) as Json };
  };
  // Dispatch lists no session that began on native, so the count is read from the row that its list would show.
  const held = async (): Promise<number> => {
    const [stored] = jsonl(await command(["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", `select row_to_json(t) from (select held_count as count, held_reason as reason from public.agent_sessions where id = '${id}') t`], undefined, ofDispatch(rig)));
    if (stored === undefined) throw new Error("Dispatch has no row for the session");
    const row = { afterMs: Date.now() - from, held: stored.count === null ? null : stored };
    if (seen.length === 0 || JSON.stringify(seen.at(-1)!.held) !== JSON.stringify(row.held)) seen.push(row);
    return Number(stored.count ?? 0);
  };
  const reaches = (count: number, ms: number): Promise<number | null> => {
    const since = Date.now();
    return until(`Dispatch to say that ${count} messages wait`, async () => ((await held().catch(() => undefined)) === count ? Date.now() - since : undefined), ms, log).catch(() => null);
  };
  const now = async (): Promise<number> => {
    let last: unknown;
    const answer = await until("Dispatch to answer for the session", () => held().catch(async (error: unknown) => {
      last = error;
      await Bun.sleep(500);
      return undefined;
    }), 120_000, log).catch(() => undefined);
    if (answer !== undefined) return answer;
    for (const path of ["/api/v1/agents", `/api/v1/agents/${id}`, "/api/v2/agents", "/api/v1/session"]) await reads(path).catch(() => undefined);
    judged(session, "how-many-wait.jsonl", "native-how-many-wait-unanswered", { id, last: String(last), answers });
    throw new Refusal(`Dispatch gives no state of the session: ${String(last).slice(0, 600)}; ${JSON.stringify(answers).slice(0, 2_500)}`);
  };
  const during = async (ms: number): Promise<readonly number[]> => {
    const counts: number[] = [];
    for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(1_000)) counts.push(await now());
    return counts;
  };
  const before = await now();
  const ofAPerson = marker("of-a-person-in-the-silence");
  const ofAnAgent = marker("of-an-agent-in-the-silence");
  const both = [ofAPerson, ofAnAgent];
  const speaksAgain = silencesTheRecords();
  let waitsAfterMs: number | null;
  let countsTheAgents: number;
  let countAtTheEnd: number;
  let cameInTheSilence: readonly number[];
  try {
    await relay.agent(id, ofAnAgent);
    countsTheAgents = Math.max(...(await during(STAYS_SILENT_MS)));
    await relay.person(id, ofAPerson);
    waitsAfterMs = await reaches(1, TOLD_WITHIN_MS);
    countAtTheEnd = Math.min(...(await during(STAYS_SILENT_MS)));
    cameInTheSilence = await Promise.all(both.map(async (words) => session.requests(words) + (await rowsWith(session, id, words))));
  } finally {
    speaksAgain();
  }
  const endedAt = Date.now();
  const readAfterMs = await until("the agent to read both messages", () => (both.every((words) => session.requests(words) > 0) ? Date.now() - endedAt : undefined), 180_000, log).catch(() => null);
  const goneAfterMs = await reaches(0, 120_000);
  await Bun.sleep(LATE_COPY_MS);
  await asks(session);
  const last = await now();
  const cards = await Promise.all(both.map((words) => rowsWith(session, id, words)));
  await session.capture("final-native");
  judged(session, "how-many-wait.jsonl", "native-how-many-wait", { before, countsTheAgents, waitsAfterMs, countAtTheEnd, cameInTheSilence, readAfterMs, goneAfterMs, last, seen, cards });
  if (cameInTheSilence.some((count) => count > 0)) throw new Refusal("A message came although the records could not be read, so nothing waited");
  assert.equal(before, 0, "Dispatch says that a message waits before the silence");
  assert.equal(countsTheAgents, 0, "Dispatch counts another agent's message");
  assert(waitsAfterMs !== null, "Dispatch never says that one message waits");
  assert.equal(countAtTheEnd, 1, "Dispatch no longer says that the message waits, and it still does");
  assert(seen.every((each) => Number(each.held?.count ?? 0) <= 1), "Dispatch counts the other agent's message too");
  assert(readAfterMs !== null, "The agent does not read both messages once the records can be read again");
  assert(goneAfterMs !== null && last === 0, "Dispatch still says that a message waits after it has come");
  assert.deepEqual(cards, [1, 1], "A message does not show once");
}
