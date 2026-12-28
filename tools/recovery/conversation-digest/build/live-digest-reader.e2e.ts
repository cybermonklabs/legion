/** @stack real */
import { readFileSync } from "node:fs";
import { expect, test, type APIResponse, type Page } from "@playwright/test";
import { setLiveSessions } from "./agents";
import { answerAsk, createAsk, createIssue, createProject, dashboardOrigin, e2eAgentToken, patchIssue } from "./api";
import { pressDone } from "./inbox-filter";
import { asSession, holdReadMarks, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { asUser } from "./users";

const oldText = "Keep ten committed rows.";
const newText = "Keep twelve committed rows.";
const headers = { Origin: dashboardOrigin };
type Authored = { id: string; ref: string; revision: string; text: string };
type Written = { address: string; state: string; revision: string };
type Snapshot = { revision: number; digest: string };
type GateRow = {
  id?: string;
  thread_id?: string;
  approval_gate?: { artifact_id: string; approval?: { state: string } }[];
};
type Wire = { type: string; event?: { id: number; type: string; issue_key?: string;
  payload?: { artifact_id?: string; content_sha256?: string } } };

async function body(response: APIResponse, status = 200) {
  expect(response.status(), (await response.text()).slice(0, 1400)).toBe(status);
  return await response.json();
}

async function track(page: Page, read: (url: URL) => boolean, issue?: string) {
  const reads: unknown[] = [];
  const frames: Wire["event"][] = [];
  const held: { forward: () => void; event: NonNullable<Wire["event"]> }[] = [];
  let armed = false;
  let starts = 0;
  page.on("response", async (response) => {
    if (response.request().method() === "GET" && read(new URL(response.url()))) {
      expect(response.status()).toBe(200);
      reads.push(await response.json());
    }
  });
  if (issue !== undefined) await page.routeWebSocket((url) => url.pathname === "/ws/live", (socket) => {
    const server = socket.connectToServer();
    server.onMessage((message) => {
      const frame = JSON.parse(String(message)) as Wire;
      if (frame.type === "events_start") starts++;
      if (armed && frame.type === "event" && frame.event !== undefined) {
        frames.push(frame.event);
        if (frame.event.issue_key === issue && frame.event.type === "artifact.digest") {
          held.push({ forward: () => socket.send(message), event: frame.event });
        }
        return;
      }
      socket.send(message);
    });
  });
  return {
    reads, frames, held, starts: () => starts,
    arm: () => { armed = true; },
    deliver: (digest: NonNullable<Wire["event"]>) => {
      const match = held.filter(({ event }) => event.id === digest.id);
      expect(match).toHaveLength(1);
      match[0]!.forward();
    },
  };
}

function gateState(read: unknown, row: string, artifact: string): string | undefined {
  if (typeof read !== "object" || read === null) return undefined;
  const rows = Array.isArray(read) ? read : "rows" in read ? read.rows : undefined;
  if (!Array.isArray(rows)) return undefined;
  const found: GateRow | undefined = rows.find((item: GateRow) => item.id === row || item.thread_id === row);
  return found?.approval_gate?.find((line) => line.artifact_id === artifact)?.approval?.state;
}

function authoredRow(read: unknown, id: string): Authored | undefined {
  if (typeof read !== "object" || read === null || !("nodes" in read) || !Array.isArray(read.nodes)) {
    return undefined;
  }
  return read.nodes.find((node: Authored) => node.id === id);
}

const askList = (url: URL) => url.pathname === "/api/v1/inbox";
const threadList = (state: string) => (url: URL) =>
  url.pathname === "/api/v1/me/replies" && url.searchParams.get("state") === state;
const authoredList = (issue: string) => (url: URL) =>
  url.pathname === `/api/v2/issues/${issue}/conversation-nodes`;
const last = <T>(items: T[]) => items.at(-1);

test("settled specification digest refreshes signed Spec and Inbox reads", async ({ browser }, testInfo) => {
  test.setTimeout(80_000);
  await resetDatabase();
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({ project: "CORE", title: "Digest target", spec: "# Target\n\nThe original memo.\n" });
  const control = await createIssue({ project: "CORE", title: "Independent control", spec: "# Control\n\nThe control memo.\n" });
  await patchIssue(target.key, { priority: 2 });
  await patchIssue(control.key, { priority: 2 });
  const writers = await asUser(browser, "alice");
  const readers = await asUser(browser, "alice");
  await withIssuePage(readers, "alice");
  try {
    const mark = (issue: string) => writers.request.post(`/api/v2/issues/${issue}/requirements-as-nodes`, { headers, data: {} });
    expect(await body(await mark(target.key), 503)).toMatchObject({ code: "BUILDS_ROLLING" });
    console.log(`mark refused before guard installation on ${target.key}`);
    const guard = readFileSync(process.env.DIGEST_SPEC_GUARD!, "utf8");
    await sql(`begin;\n${guard}\ncommit;`);
    const tree = process.env.DIGEST_TREE;
    expect(tree).toMatch(/^[0-9a-f]{40}$/);
    await expect.poll(async () => (await sql(`select p.commit from server_processes p join server_process_spec_query_heads using(instance) order by p.commit`)).trim()).toBe(tree);
    await expect.poll(async () => (await sql(`select commit from server_build_announcements order by seq desc limit 1`)).trim()).toBe(tree);
    expect(await body(await mark(target.key))).toMatchObject({ requirements_as_nodes: true });
    expect(await body(await mark(control.key))).toMatchObject({ requirements_as_nodes: true });
    console.log(`registered and announced ${tree}; mark accepted for ${target.key} and ${control.key}`);

    async function write(issue: string, op: object, actor?: { kind: "session"; id: string }): Promise<Written> {
      const answer = await body(await writers.request.post(`/api/v2/issues/${issue}/node-operations`, {
        headers: actor === undefined ? headers : { Authorization: `Bearer ${e2eAgentToken}` },
        data: { actor, ops: [op] },
      }));
      expect(answer.nodes).toHaveLength(1);
      expect(answer.nodes[0]).toMatchObject({ address: expect.any(String), revision: expect.any(String) });
      return answer.nodes[0];
    }
    async function authored(issue: string, ref: string): Promise<Authored> {
      const answer = await body(await writers.request.get(`/api/v2/issues/${issue}/conversation-nodes?kind=requirement`));
      const node = answer.nodes.find((row: Authored) => row.ref === ref);
      expect(node).toMatchObject({ id: expect.any(String), ref, revision: expect.any(String) });
      return node;
    }
    async function snapshot(issue: string): Promise<Snapshot> {
      return body(await writers.request.get(`/api/v2/issues/${issue}/requirements`));
    }
    async function seed(issue: typeof target, text: string) {
      const source = await createAsk(issue.key, { question: `Which rows does ${issue.key} retain?` });
      await answerAsk(source.id, { selected: [], text, expected_edited_at: null });
      const saved = await write(issue.key, {
        op: "create", kind: "requirement", under: `dispatch://${issue.key}/ask/${source.id}`, text,
      }, { kind: "session", id: "e2e-authoring" });
      const proposed = await authored(issue.key, saved.address);
      expect(proposed).toMatchObject({ revision: saved.revision, state: "proposed", parent: { kind: "ask", id: source.id } });
      await body(await writers.request.post(`/api/v1/issues/${issue.key}/nodes/${encodeURIComponent(proposed.ref)}/settle`, { headers, data: { revision: proposed.revision } }));
      const node = await authored(issue.key, proposed.ref);
      expect(node).toMatchObject({ id: proposed.id, state: "settled", parent: { kind: "ask", id: source.id }, text });
      expect(node.revision).not.toBe(proposed.revision);
      const current = await snapshot(issue.key);
      expect(current.digest).toMatch(/^[0-9a-f]{64}$/);
      const read = await body(await writers.request.post(`/api/v2/artifacts/${issue.primary_artifact_id}/reviews`, { headers, data: { state: "approved", query_revision: current.revision } }), 201);
      expect(read).toMatchObject({ query_revision: current.revision, content_sha256: current.digest });
      const ask = await createAsk(issue.key, { question: `Review ${issue.key}?` }, asSession());
      const thread = await seedCommentThread(issue.key, `Reply topic for ${issue.key}.`, "This thread is for Alice.");
      return { node, current, source: source.id, ask: ask.id, thread, artifact: issue.primary_artifact_id };
    }
    const original = await seed(target, oldText);
    const independent = await seed(control, "Keep three unrelated rows.");
    const dismissedThread = await seedCommentThread(target.key, "Dismiss this separate topic.", "Alice can return to this reply.");
    const seedPage = await readers.newPage();
    await holdReadMarks(seedPage);
    await seedPage.goto("/");
    const dismiss = seedPage.waitForResponse((response) => new URL(response.url()).pathname === "/api/v1/me/inbox/dismiss" && response.request().method() === "POST");
    await seedPage.locator(`[data-inbox-dismiss="${replyRowId(dismissedThread)}"]`).first().click();
    expect((await dismiss).ok()).toBe(true);
    await seedPage.close();

    const spec = await readers.newPage();
    const other = await readers.newPage();
    const inbox = await readers.newPage();
    const done = await readers.newPage();
    await holdReadMarks(inbox);
    await holdReadMarks(done);
    const specRead = await track(spec, authoredList(target.key), target.key);
    const otherRead = await track(other, authoredList(control.key), target.key);
    const askRead = await track(inbox, askList, target.key);
    const threadRead = await track(inbox, threadList("inbox"));
    const dismissedRead = await track(done, threadList("dismissed"), target.key);
    await spec.goto(`/issues/${target.key}/spec`);
    await other.goto(`/issues/${control.key}/spec`);
    await inbox.goto("/");
    await done.goto("/");
    await pressDone(done, "done");
    const targetRow = spec.locator(`[data-spec-statement][data-node-id="${original.node.id}"]`);
    const otherRow = other.locator(`[data-spec-statement][data-node-id="${independent.node.id}"]`);
    await expect(targetRow).toContainText(oldText);
    await expect(otherRow).toContainText(independent.node.text);
    const readSpecs = [
      { tracker: askRead, row: original.ask, name: "ask" },
      { tracker: threadRead, row: original.thread, name: "inbox reply" },
      { tracker: dismissedRead, row: dismissedThread, name: "dismissed reply" },
    ];
    for (const { tracker, row } of readSpecs) {
      await expect.poll(() => gateState(last(tracker.reads), row, original.artifact)).toBe("approved");
    }
    await expect.poll(() => gateState(last(askRead.reads), independent.ask, independent.artifact)).toBe("approved");
    await expect.poll(() => gateState(last(threadRead.reads), independent.thread, independent.artifact)).toBe("approved");
    await expect.poll(() => authoredRow(last(specRead.reads), original.node.id)).toMatchObject({ text: oldText });
    await expect.poll(() => authoredRow(last(otherRead.reads), independent.node.id)).toMatchObject({ text: independent.node.text });
    for (const watcher of [specRead, otherRead, askRead, dismissedRead]) {
      await expect.poll(watcher.starts).toBeGreaterThan(0);
      watcher.arm();
    }
    const beforeCounts = [specRead, otherRead, askRead, threadRead, dismissedRead].map(({ reads }) => reads.length);
    const before = await authored(target.key, original.node.ref);
    const identity = { id: original.node.id, state: "settled", parent: { kind: "ask", id: original.source } };
    expect(before).toMatchObject({ ...identity, text: oldText });
    await write(target.key, { op: "text", node: before.ref, revision: before.revision, text: newText });
    const after = await snapshot(target.key);
    expect(after.revision).toBeGreaterThan(original.current.revision);
    expect(after.digest).not.toBe(original.current.digest);
    await expect.poll(() => specRead.held.length).toBe(1);
    const digest = specRead.held[0]!.event;
    expect(digest).toMatchObject({ issue_key: target.key, payload: { artifact_id: original.artifact, content_sha256: after.digest } });
    await expect.poll(() => specRead.frames.some((event) => event?.issue_key === target.key && event.type === "issue.updated")).toBe(true);
    for (const watcher of [specRead, otherRead, askRead, dismissedRead]) {
      await expect.poll(() => watcher.held.some(({ event }) => event.id === digest.id)).toBe(true);
    }
    // Leave the real digest withheld longer than the query refresh scheduler’s one-second window.
    const hold = Promise.withResolvers<void>();
    setTimeout(hold.resolve, 1250);
    await hold.promise;
    await expect(targetRow).toContainText(oldText);
    expect([specRead, otherRead, askRead, threadRead, dismissedRead].map(({ reads }) => reads.length)).toEqual(beforeCounts);
    for (const { tracker, row } of readSpecs) expect(gateState(last(tracker.reads), row, original.artifact)).toBe("approved");

    for (const watcher of [specRead, otherRead, askRead, dismissedRead]) watcher.deliver(digest);
    await expect(targetRow).toContainText(newText);
    const latest = () => authoredRow(last(specRead.reads), original.node.id);
    await expect.poll(latest).toMatchObject({ ...identity, text: newText });
    expect(latest()?.revision).not.toBe(before.revision);
    for (const { tracker, row } of readSpecs) {
      await expect.poll(() => gateState(last(tracker.reads), row, original.artifact)).toBe("stale");
    }
    await expect(otherRow).toContainText(independent.node.text);
    expect(otherRead.reads.length).toBe(beforeCounts[1]);
    expect(gateState(last(askRead.reads), independent.ask, independent.artifact)).toBe("approved");
    expect(gateState(last(threadRead.reads), independent.thread, independent.artifact)).toBe("approved");
    const evidence = {
      tree, target: target.key, control: control.key, digest, before: original.current, after,
      requirement: identity, oldAuthoredRevision: before.revision, newAuthoredRevision: latest()?.revision,
      heldEvents: specRead.frames.map((event) => ({ id: event?.id, type: event?.type })),
      beforeCounts, afterCounts: [specRead, otherRead, askRead, threadRead, dismissedRead].map(({ reads }) => reads.length),
      gates: readSpecs.map(({ tracker, row, name }) => ({ name, row, state: gateState(last(tracker.reads), row, original.artifact) })),
    };
    console.log(`LIVE DIGEST WITNESS ${JSON.stringify(evidence)}`);
    await testInfo.attach("live-digest-witness", { body: JSON.stringify(evidence, null, 2), contentType: "application/json" });
  } finally {
    await readers.close();
    await writers.close();
  }
});
