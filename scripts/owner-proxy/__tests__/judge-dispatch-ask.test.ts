import { expect, test } from "bun:test";
import { mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  decisionReadPath,
  requiredDecisionRead,
} from "../../../skills/owner-proxy/scripts/lib/decision-read-answer.ts";
import * as dispatchAsks from "../../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { readJudgeFacts } from "../../../skills/owner-proxy/scripts/lib/judge-files.ts";
import { writeJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import {
  describeDispatchItem,
  dispatchArgument,
  dispatchAskTarget,
  dispatchFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { withJudgeRead } from "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const project = "EXAMPLE";
const issue = `${project}-12`;
const askId = "843b4aec-2804-42a5-9459-c60603000001";
const artifact = "843b4aec-2804-42a5-9459-c60603000003";
const slug = "notes-md";
const at = "2026-04-01T01:00:00Z";
const askPath = `/api/v2/asks/${askId}`;
const artifactPath = `/api/v2/artifacts/${artifact}`;
const issuePath = `/api/v2/issues/${issue}`;
const issueComments = `/api/v2/comments?issue=${issue}`;
const artifactComments = `/api/v2/comments?artifact=${artifact}`;
const issueRef = `dispatch://${issue}/ask/${askId}`;
const ask = { id: askId, kind: "question", created_at: at, ref: issueRef };

function commentPage(comments: readonly Record<string, unknown>[] = []) {
  const items = comments.map((row) => ({
    issue_key: issue,
    artifact_id: null,
    ask_id: null,
    reply_to: null,
    ...row,
  }));
  return { items, total: items.length, next: null };
}

function observedAt(path: string, body: unknown, cut?: string) {
  if (cut === undefined) return body;
  const url = new URL(path, "http://dispatch.test");
  url.searchParams.set("as_of", cut);
  return dispatchAsks.dispatchReadBody(`${url.pathname}${url.search}`, {
    code: 0,
    stdout: JSON.stringify(body),
    stderr: `Left out at ${cut}: nothing`,
    timedOut: false,
  });
}

const queuedConfig = JSON.stringify({
  owner: { email: "owner@example.org", github: "fixture-owner" },
  model: "fixture/model",
  ledger: "./ledger.md",
  report_to: "file:./notices.jsonl",
  kinds: { approvals: "off", questions: "shadow", code_owner_reviews: "off", deployments: "off" },
});

const httpError = (status: number) => `printf 'dispatch: status: ${status}\\n' >&2\nexit 1`;

interface InitialReadFixture {
  response: string;
  state: string;
  retry?: boolean;
  seed?: boolean;
  reasonText?: string;
}

const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");

// The worker thread gives each case private state and still launches the real judgement process.
const queuedJudgeEntry = `
import { loadConfig } from ${JSON.stringify(join(lib, "config.ts"))};
import { withJudgeRead } from ${JSON.stringify(join(lib, "judge-read-failures.ts"))};
import { startJudge } from ${JSON.stringify(join(lib, "judge-runtime.ts"))};
import { readWork } from ${JSON.stringify(join(lib, "judge-work.ts"))};
const input = workerData;
const spawn = Bun.spawn;
Bun.spawn = (command, options) => Array.isArray(command)
  ? spawn(command, { ...options, env: options?.env ?? process.env })
  : spawn({ ...command, env: command.env ?? process.env });
const config = loadConfig(input.configPath);
const work = readWork(input.work);
const outcome = {};
if (input.seedFailureAt) {
  const failure = new Error("Fixture transport error");
  outcome.seed = await withJudgeRead(
    config,
    work,
    input.read,
    async () => {
      throw failure;
    },
    () => new Date(input.seedFailureAt)
  ).then(
    () => "resolved",
    (error) => (error === failure ? "rejected" : "other: " + String(error))
  );
}
// startJudge unreferences the worker; this keeps the entry alive until the worker exits.
const keepAlive = setInterval(() => {}, 60_000);
try {
  const running = await startJudge(work, config);
  outcome.completion = await running.completion;
} catch (error) {
  outcome.rejection = error instanceof Error ? { message: error.message } : { value: String(error) };
} finally {
  clearInterval(keepAlive);
}
parentPort.postMessage(outcome);
`;

const initialReadFixtures: InitialReadFixture[] = [
  { response: httpError(503), state: "first failure", retry: true },
  { response: httpError(503), state: "persistent failure", seed: true },
  { response: "printf '{}\\n'", state: "missing ask" },
  { response: "printf '{'", state: "malformed body", retry: true },
  {
    response: `printf '%s\\n' '${JSON.stringify({ ...ask, id: artifact, issue_key: issue })}'`,
    state: "different ask",
    reasonText: "other than the requested item",
  },
  ...[404, 410].map((status) => ({
    response: httpError(status),
    state: `HTTP ${status}`,
    seed: true,
    reasonText: String(status),
  })),
  ...[401, 403, 408, 429].map((status) => ({
    response: httpError(status),
    state: `HTTP ${status}`,
    retry: true,
  })),
];

test.each(initialReadFixtures)(
  "a queued judgement handles an initial Dispatch read with $state",
  async ({ response, state, retry, seed, reasonText }) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-required-ask-"));
    try {
      const configPath = join(directory, "config.json");
      const ledgerPath = join(directory, "ledger.md");
      const log = join(directory, "reads");
      const reading = join(directory, "state", "legion", "owner-proxy", "judge-reads");
      const first = new Date(Date.now() - 31 * 60_000).toISOString();
      const ledger = openLedger(ledgerPath);
      const found = newEntry({
        type: "found",
        state: "open",
        kind: "questions",
        project,
        item: `dispatch://${issue}/ask/${askId}`,
        arrived: at,
        revision: null,
        mode: "shadow",
        session: "fixture",
        actor: "fixture",
      });
      await Promise.all([
        writeFile(ledgerPath, insertInDay("", at.slice(0, 10), found.kind, renderEntry(found))),
        writeFile(configPath, queuedConfig),
        writeFile(
          join(directory, "dispatch"),
          `#!/bin/sh
printf '%s\\n' "$3" >> '${log}'
[ "$3" = '${askPath}' ] || exit 77
${response}
`,
          { mode: 0o700 }
        ),
      ]);
      const outcome = await runInPrivateJudgeWorker<{
        seed?: string;
        completion?: { exitCode: number };
        rejection?: { message?: string; value?: string };
      }>(queuedJudgeEntry, privateJudgeEnvironment(directory), {
        configPath,
        work: { ...found, entry_id: found.id, free_at: null },
        read: askPath,
        seedFailureAt: seed ? first : undefined,
      });
      if (seed) expect(outcome.seed).toBe("rejected");
      if (retry) {
        expect(outcome.rejection?.message).toContain(`Could not read ${askPath}`);
      } else {
        expect(outcome.rejection).toBeUndefined();
        expect(outcome.completion).toMatchObject({ exitCode: 0 });
      }
      expect((await Bun.file(log).text()).trim().split("\n")).toEqual([askPath]);
      const rows = await ledger.readDays();
      if (retry) {
        expect(rows.map((row) => row.type)).toEqual(["found"]);
        expect((await readdir(reading)).filter((name) => name.endsWith(".json"))).toHaveLength(1);
        return;
      }

      expect(rows.map((row) => row.type)).toEqual([
        "found",
        "judging",
        "verdict_before",
        "verdict",
      ]);
      const verdict = rows.at(-1);
      expect(verdict).toMatchObject({ verdict: "cannot_judge", cost: 0 });
      const reason = verdict?.cannot_judge_reason;
      expect(reason).toContain(askPath);
      if (reasonText) expect(reason).toContain(reasonText);
      if (state === "persistent failure") {
        expect(reason).toContain(`since ${first}, most recently at`);
        const [history] = (await readdir(reading)).filter((name) => name.endsWith(".json"));
        const last = (await Bun.file(join(reading, history)).json()).last_failure_at;
        expect(reason).toContain(`most recently at ${last}.`);
      } else if (seed) {
        expect((await readdir(reading)).filter((name) => name.endsWith(".json"))).toEqual([]);
      }
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test("binds an issue ask to the issue and its project", async () => {
  const ref = `dispatch://${issue}/ask/${askId}`;
  const get = async (path: string) => {
    expect(path).toBe(askPath);
    return { ...ask, issue_key: issue };
  };
  expect(dispatchAskTarget(ref)).toEqual({ issue, project, id: askId });
  expect(await describeDispatchItem(ref, get)).toMatchObject({ issue, project, item: ref });
  const documentRef = `dispatch://${issue}/artifact/${slug}/ask/${askId}`;
  expect(await describeDispatchItem(documentRef, get)).toMatchObject({
    issue,
    project,
    artifact: slug,
    item: documentRef,
  });
  await expect(describeDispatchItem(`dispatch://${project}-13/ask/${askId}`, get)).rejects.toThrow(
    "Dispatch returned an ask other than the requested item"
  );
});

test("a single ask preserves its wire ref and accepts an unnamed recipient", async () => {
  const body = { ...ask, issue_key: issue };
  const result = await dispatchAsks.readAsk({ project, issue, id: askId }, async (path) => {
    expect(path).toBe(`/api/v2/asks/${askId}`);
    return body;
  });
  expect(result.ask.ref).toBe(`dispatch://${issue}/ask/${askId}`);
  expect(result.envelope).toEqual(body);
  expect(dispatchAsks.waitingOnPerson(result.ask)).toBeNull();
  expect(dispatchAsks.waitingOnPerson({ ...body, waiting_on_person: "owner@example.org" })).toBe(
    "owner@example.org"
  );
});

test("a v1 ask wrapper is refused even when its nested ask has the expected ID", () => {
  expect(() => dispatchAsks.matchingAsk({ ask }, askId, askPath)).toThrow(
    dispatchAsks.UnreadableDispatchFact
  );
});

const secondAsk = {
  id: artifact,
  ref: `dispatch://${project}/artifact/${slug}/ask/${artifact}`,
  waiting_on_person: "owner@example.org",
};

test("reads two live v2 pages with overlap and keeps the second page's ref and recipient", async () => {
  const boundaryId = "843b4aec-2804-42a5-9459-c60603000002";
  const boundary = { id: boundaryId, ref: `dispatch://${issue}/ask/${boundaryId}` };
  const earlier = Array.from({ length: 198 }, (_, index) => {
    const id = `843b4aec-2804-42a5-9459-${(index + 10).toString(16).padStart(12, "0")}`;
    return { id, ref: `dispatch://${issue}/ask/${id}` };
  });
  const offsets: number[] = [];
  const list = await dispatchAsks.listOpenAsks(project, {
    get: async (path) => {
      const url = new URL(path, "http://dispatch.test");
      expect(url.pathname).toBe("/api/v2/asks");
      expect(url.searchParams.get("project")).toBe(project);
      expect(url.searchParams.get("state")).toBe("open");
      expect(url.searchParams.get("sort")).toBe("created_at");
      expect(url.searchParams.get("limit")).toBe("200");
      const offset = Number(url.searchParams.get("offset"));
      offsets.push(offset);
      if (offset === 0)
        return { items: [ask, ...earlier, boundary], count: 201, offset, total: 201, limit: 200 };
      if (offset === 199)
        return { items: [boundary, secondAsk], count: 201, offset, total: 201, limit: 200 };
      throw new Error(`Unexpected open ask offset ${offset}`);
    },
  });
  expect(offsets).toEqual([0, 199]);
  expect(list).toHaveLength(201);
  expect(list[199]?.ref).toBe(`dispatch://${issue}/ask/${boundaryId}`);
  expect(list[200]?.ref).toBe(`dispatch://${project}/artifact/${slug}/ask/${artifact}`);
  expect(list[200]?.waiting_on_person).toBe("owner@example.org");
});

test.each([
  { count: undefined },
  { count: 0 },
  { offset: undefined },
  { total: undefined },
  { limit: undefined },
])("refuses an open v2 ask page with invalid paging metadata (%j)", async (invalid) => {
  await expect(
    dispatchAsks.listOpenAsks(project, {
      get: async () => ({ items: [ask], count: 1, offset: 0, total: 1, limit: 200, ...invalid }),
    })
  ).rejects.toThrow("incomplete ask page");
});

test.each([false, true])(
  "checks the live page boundary when membership changes (persistent: %s)",
  async (persistent) => {
    const thirdId = "843b4aec-2804-42a5-9459-c60603000002";
    const thirdAsk = { id: thirdId, ref: `dispatch://${issue}/ask/${thirdId}` };
    const offsets: number[] = [];
    let scans = 0;
    const result = dispatchAsks.listOpenAsks(project, {
      get: async (path) => {
        const offset = Number(new URL(path, "http://dispatch.test").searchParams.get("offset"));
        offsets.push(offset);
        if (offset === 0) scans++;
        const moved = scans === 1 || persistent;
        const firstPage = moved ? [ask, secondAsk] : [ask, thirdAsk];
        const items = offset === 0 ? firstPage : [thirdAsk, secondAsk];
        return {
          count: 3,
          total: 3,
          offset,
          limit: 2,
          items,
        };
      },
    });
    if (persistent) {
      await expect(result).rejects.toThrow(dispatchAsks.UnreadableDispatchFact);
      expect(offsets).toEqual([0, 1, 0, 1, 0, 1]);
    } else {
      expect((await result).map(({ id }) => id)).toEqual([askId, thirdId, artifact]);
      expect(offsets).toEqual([0, 1, 0, 1]);
    }
  }
);

test.each([
  { name: "a different as_of", asOf: "2026-04-01T01:00:00.000001Z" },
  { name: "no as_of", asOf: undefined },
])("refuses a historical second page with $name", async ({ asOf }) => {
  const calls: URL[] = [];
  const result = dispatchAsks.listOpenAsks(project, {
    at,
    get: async (path) => {
      const url = new URL(path, "http://dispatch.test");
      calls.push(url);
      return url.searchParams.get("offset") === "1"
        ? { items: [secondAsk], count: 2, offset: 1, total: 2, limit: 1, as_of: asOf }
        : {
            items: [ask],
            count: 2,
            offset: 0,
            total: 2,
            limit: 1,
            as_of: "2026-04-01T01:00:00.000000Z",
          };
    },
  });
  await expect(result).rejects.toThrow(dispatchAsks.UnreadableDispatchFact);
  expect(calls.map((url) => url.searchParams.get("as_of"))).toEqual([at, at]);
});

test("a rejected past-time request never returns present-day asks or a partial list", async () => {
  const calls: URL[] = [];
  const result = dispatchAsks.listOpenAsks(project, {
    at,
    get: async (path) => {
      const url = new URL(path, "http://dispatch.test");
      calls.push(url);
      if (!url.searchParams.has("as_of"))
        return { items: [secondAsk], count: 1, offset: 0, total: 1, limit: 1 };
      if (url.searchParams.get("offset") === "1") throw new Error("HTTP 400 QUERY_KEY_UNKNOWN");
      return { items: [ask], count: 2, offset: 0, total: 2, limit: 1, as_of: at };
    },
  });
  await expect(result).rejects.toThrow(dispatchAsks.UnreadableDispatchFact);
  expect(calls.map((url) => url.searchParams.get("as_of"))).toEqual([at, at]);
});

test("the decision reader admits and tracks the exact v2 ask path", () => {
  const canonical = dispatchAsks.askPath(askId);
  const dated = decisionReadPath(`${canonical}?include=thread&as_of=override`, at);
  expect(dated).toBe(`${askPath}?include=thread&as_of=${encodeURIComponent(at)}`);
  expect(requiredDecisionRead(dated, new Set([canonical]))).toBe(true);
  expect(requiredDecisionRead(dated, new Set([dispatchAsks.askPath(artifact)]))).toBe(false);
  expect(
    requiredDecisionRead(`/api/v2/issues/${issue}`, new Set([`/api/v1/issues/${issue}`]))
  ).toBe(false);
});

test.each([
  `/api/v1/asks/${askId}`,
  "/api/v2/asks",
  `/api/v2/asks/${askId}/state`,
  `/api/v2/asks/other/../${askId}`,
  `/api/v2/asks/${"a".repeat(36)}`,
  `https://dispatch.test/api/v2/asks/${askId}`,
])("the decision reader refuses unsupported ask route %s", (path) => {
  expect(() => decisionReadPath(path, at)).toThrow("Use a Dispatch");
});

test("a dated single ask refused by Dispatch is never retried at the present", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-ask-past-"));
  try {
    const log = join(directory, "reads");
    const dated = `${askPath}?as_of=${encodeURIComponent(at)}`;
    await writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh
printf '%s\\n' "$3" >> '${log}'
if [ "$3" = '${askPath}' ]; then
  printf '%s\\n' '${JSON.stringify({ ...ask, issue_key: issue })}'
  exit 0
fi
printf '%s\\n' 'QUERY_KEY_UNKNOWN: this route does not declare as_of'
${httpError(400)}
`,
      { mode: 0o700 }
    );
    const result = await runInPrivateJudgeWorker<{ unreadable: boolean }>(
      `
import { readAsk, UnreadableDispatchFact } from ${JSON.stringify(join(lib, "dispatch-ask.ts"))};
try {
  await readAsk(workerData.target, undefined, undefined, workerData.at);
  parentPort.postMessage({ unreadable: false });
} catch (error) {
  parentPort.postMessage({ unreadable: error instanceof UnreadableDispatchFact });
}`,
      privateJudgeEnvironment(directory),
      { target: { project, issue, id: askId }, at }
    );
    expect(result.unreadable).toBe(true);
    expect((await Bun.file(log).text()).trim().split("\n")).toEqual([dated]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each([
  {
    name: "names the recipient",
    reader: "single",
    notice: "the person an ask waits on by its project's default",
    missing: "waiting_on_person",
  },
  {
    name: "leaves the recipient unnamed",
    reader: "single",
    notice: "the revision of each ask's parts, the ids of ask options",
    missing: null,
  },
  {
    name: "names approval documents",
    reader: "single",
    notice: "the documents of each approval request",
    missing: "approval.documents",
  },
  {
    name: "names approval documents on the next page",
    reader: "list",
    notice: "the documents of each approval request",
    missing: "approval.documents",
  },
  {
    name: "names the recipient through the owner transport",
    reader: "owner",
    notice: "the person an ask waits on by its project's default",
    missing: "waiting_on_person",
  },
])("historical ask notice $name", async ({ reader, notice, missing }) => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-ask-absent-"));
  try {
    const log = join(directory, "reads");
    const body =
      missing === "approval.documents"
        ? { ...ask, issue_key: issue, kind: "approval", approval: { artifact_id: artifact } }
        : { ...ask, issue_key: issue };
    const secondPage = {
      as_of: at,
      items: [{ ...secondAsk, kind: body.kind }],
      count: 2,
      offset: 1,
      total: 2,
      limit: 1,
    };
    const firstPage = { as_of: at, items: [ask], count: 2, offset: 0, total: 2, limit: 1 };
    await writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh
for path; do :; done
printf '%s\\n' "$path" >> '${log}'
case "$path" in
  *'&offset=0') printf '%s\\n' '${JSON.stringify(firstPage)}'; exit 0 ;;
  *'&offset=1') printf '%s\\n' '${JSON.stringify(secondPage)}' ;;
  *) printf '%s\\n' '${JSON.stringify(body)}' ;;
esac
printf '%s\\n' "Left out at 2026-04-01T01:00:00.000000Z: ${notice}" >&2
`,
      { mode: 0o700 }
    );
    await writeFile(
      join(directory, "agent-secrets"),
      '#!/bin/sh\nwhile [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done\nshift\nexec "$@"\n',
      { mode: 0o700 }
    );
    const result = await runInPrivateJudgeWorker<{
      recipient?: string | null;
      unreadable?: boolean;
      reason?: string;
    }>(
      `
import { dispatchGet, listOpenAsks, readAsk, UnreadableDispatchFact, waitingOnPerson } from ${JSON.stringify(join(lib, "dispatch-ask.ts"))};
import { readAsDispatchOwner } from ${JSON.stringify(join(lib, "../kinds/dispatch/transport.ts"))};
const { reader, target, at } = workerData;
try {
  if (reader === "list") {
    await listOpenAsks(target.project, { get: dispatchGet, at });
    parentPort.postMessage({});
  } else {
    const get = reader === "owner" ? (path, cut) => readAsDispatchOwner({
      owner: { email: "owner@example.org" },
      credentials: { dispatch: "FIXTURE_READER", grant_ttl: 60_000 },
    }, path + "?as_of=" + encodeURIComponent(cut), cut) : dispatchGet;
    const result = await readAsk(target, get, undefined, at);
    parentPort.postMessage({ recipient: waitingOnPerson(result.ask) });
  }
} catch (error) {
  parentPort.postMessage({ unreadable: error instanceof UnreadableDispatchFact, reason: error.message });
}`,
      privateJudgeEnvironment(directory, { DISPATCH_URL: "http://127.0.0.1:1" }),
      { reader, target: { project, issue, id: askId }, at }
    );
    if (missing === null) expect(result).toEqual({ recipient: null });
    else {
      expect(result.unreadable).toBe(true);
      expect(result.reason).toContain(missing);
    }
    const paths = (await Bun.file(log).text()).trim().split("\n");
    expect(
      paths.map((path) => new URL(path, "http://dispatch.test").searchParams.get("as_of"))
    ).toEqual(reader === "list" ? [at, at] : [at]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("binds a project-document ask to the artifact ID or slug within its project", async () => {
  const get = async (path: string) => {
    switch (path) {
      case askPath:
        return {
          ...ask,
          issue_key: null,
          artifact_id: artifact,
          question: "Publish these notes?",
          ref: `dispatch://${project}/artifact/${slug}/ask/${askId}`,
        };
      case artifactPath:
        return {
          id: artifact,
          project,
          issue_key: null,
          slug,
          name: "notes.md",
          latest_version: 2,
        };
      case `${artifactPath}/versions/2`:
        return { number: 2, markdown: "A fact from the document." };
      case artifactComments:
        return commentPage();
      default:
        throw new Error(`Unexpected read ${path}`);
    }
  };
  const ref = `dispatch://${project}/artifact/${artifact}/ask/${askId}`;
  expect(dispatchAskTarget(ref)).toEqual({ project, artifact, id: askId });
  const read = async (path: string, cut?: string) => observedAt(path, await get(path), cut);
  const described = await describeDispatchItem(ref, read);
  expect(described).toMatchObject({ project, id: askId, item: ref });
  expect(await dispatchFacts(described, "owner", read)).toEqual({
    subject: "Answer the Dispatch question.",
    evidence: [
      {
        link: `dispatch://${project}/artifact/${artifact}@v2`,
        text: "A fact from the document.",
      },
    ],
  });
  const withoutHistory = async (path: string, cut?: string) => {
    const result = await get(path);
    const body = path === artifactPath && cut ? { ...result, latest_version: 0 } : result;
    return observedAt(path, body, cut);
  };
  const dated = { ...described, evidence_at: "2026-04-01T00:59:59.999Z" };
  expect(await dispatchFacts(dated, "owner", withoutHistory)).toEqual({
    subject: "Answer the Dispatch question.",
    evidence: [],
    cannotRead: "Cannot read the version of the question's project document",
  });
  expect(await dispatchArgument(dated, withoutHistory)).toBe("Publish these notes?");
  for (const message of ["Dispatch returned 503", "The Dispatch command reached its time limit"]) {
    const failure = new Error(message);
    await expect(
      dispatchFacts(dated, "owner", async (path, cut) => {
        if (path === `${artifactPath}/versions/2`) throw failure;
        return read(path, cut);
      })
    ).rejects.toBe(failure);
  }
  const state = await mkdtemp(join(tmpdir(), "owner-proxy-persistent-read-"));
  try {
    const config = {
      path: join(state, "config.json"),
      owner: { email: "owner@example.org", github: "example-owner" },
    };
    const version = `${artifactPath}/versions/2`;
    const failure = new Error("Synthetic transport details must not reach the verdict");
    const factsAt = (when: string, answered = false) =>
      dispatchFacts(dated, config.owner.email, async (path, cut) =>
        path === version
          ? withJudgeRead(
              config,
              dated,
              version,
              () => (answered ? read(path, cut) : Promise.reject(failure)),
              () => new Date(when)
            )
          : read(path, cut)
      );
    await expect(factsAt("2026-04-01T01:00:00Z")).rejects.toBe(failure);
    await expect(factsAt("2026-04-01T01:29:59Z")).rejects.toBe(failure);
    const persistent = await factsAt("2026-04-01T01:30:00Z");
    expect(persistent.cannotRead).toContain(version);
    expect(persistent.cannotRead).toContain("2026-04-01T01:00:00.000Z");
    expect(persistent.cannotRead).toContain("2026-04-01T01:30:00.000Z");
    expect(persistent.cannotRead).not.toContain(failure.message);
    expect((await factsAt("2026-04-01T01:31:00Z", true)).cannotRead).toBeUndefined();
    await expect(factsAt("2026-04-01T01:32:00Z")).rejects.toBe(failure);
  } finally {
    await rm(state, { recursive: true, force: true });
  }
  const slugRef = `dispatch://${project}/artifact/${slug}/ask/${askId}`;
  expect(await describeDispatchItem(slugRef, get)).toMatchObject({ project, item: slugRef });
  for (const [owner, document] of [
    ["OTHER", artifact],
    [project, "wrong-document"],
  ]) {
    await expect(
      describeDispatchItem(`dispatch://${owner}/artifact/${document}/ask/${askId}`, get)
    ).rejects.toThrow("Dispatch returned an ask other than the requested item");
  }
  expect(() => dispatchAskTarget(`dispatch://${project}/ask/${askId}`)).toThrow();
});

test.each([
  "Which build should run? Recommendation: choose B because it is faster.",
  "Which build should run? I would choose B because it is faster.",
])("withholds the entire free-text question before judgement: %s", async (question) => {
  const ref = `dispatch://${issue}/ask/${askId}`;
  const get = async (path: string, cut?: string) => {
    if (path === askPath)
      return {
        ...ask,
        issue_key: issue,
        question,
        options: [{ label: "A", description: "The asker recommends A instead." }, { label: "B" }],
      };
    if (path === issuePath)
      return observedAt(path, { key: issue, title: "Build selection", status: "active" }, cut);
    if (path === issueComments) return observedAt(path, commentPage(), cut);
    throw new Error(`Unexpected read ${path}`);
  };
  const work = await describeDispatchItem(ref, get);
  const facts = await dispatchFacts(work, "owner", get);
  expect(facts.subject).toBe("Answer the Dispatch question.");
  expect(facts).not.toHaveProperty("options");
  expect(facts).not.toHaveProperty("multiple");
  expect(facts.evidence[0]?.text).toContain("Build selection");
  expect(JSON.stringify(facts)).not.toContain("faster");
  expect(JSON.stringify(facts)).not.toContain("recommends");
  expect(await dispatchArgument(work, get)).toBe(
    `${question}\n\nOffered options (choose one)\n- A: The asker recommends A instead.\n- B`
  );
});

test("refuses a dated question whose wording is absent from the historical response", async () => {
  const ref = `dispatch://${issue}/ask/${askId}`;
  const cuts: (string | undefined)[] = [];
  const get = async (path: string, cut?: string) => {
    expect(path).toBe(askPath);
    cuts.push(cut);
    return {
      ...ask,
      issue_key: issue,
      state: "answered",
      ...(cut === undefined ? { question: "Later restored wording" } : {}),
    };
  };
  const work = await describeDispatchItem(ref, get);
  await expect(dispatchArgument(work, get)).rejects.toThrow(
    "The dated Dispatch question has no readable wording"
  );
  expect(cuts).toEqual([undefined, at]);
});

test("the parent packet reuses a previously bound ask and still checks its identity", async () => {
  const item = {
    id: askId,
    item: `dispatch://${issue}/ask/${askId}`,
    kind: "questions" as const,
    issue,
    project,
    arrived: at,
    revision: null,
    documents: [],
  };
  const read = async (path: string, cut?: string) => {
    if (path === issuePath)
      return observedAt(
        path,
        { key: issue, title: "Build selection", resolved_repo: "fixture/repo" },
        cut
      );
    if (path === issueComments) return observedAt(path, commentPage(), cut);
    throw new Error(`The parent already read ${path}`);
  };
  const saved = { ...ask, issue_key: issue, question: "Sensitive wording" };
  const facts = await dispatchFacts(item, "owner", { read, ask: saved });
  expect(facts.evidence).toEqual([
    {
      link: `dispatch://${issue}`,
      text: '{"title":"Build selection","resolved_repo":"fixture/repo"}',
    },
  ]);
  expect(facts.cannotRead).toBeUndefined();
  const wrong = await dispatchFacts(item, "owner", { read, ask: { ...saved, id: artifact } });
  expect(wrong.cannotRead).toContain(`other than the requested item at ${askPath}`);
});

test.each([
  {
    name: "the artifact belongs to the issue",
    artifactIssue: issue,
    returnedId: artifact,
    included: true,
  },
  {
    name: "the artifact belongs to another issue",
    artifactIssue: `${project}-13`,
    returnedId: artifact,
  },
  { name: "the artifact belongs to the project alone", artifactIssue: null, returnedId: artifact },
  {
    name: "Dispatch returned another artifact in the issue",
    artifactIssue: issue,
    returnedId: askId,
  },
])(
  "issue packet binds a null-issue anchored reply when $name",
  async ({ artifactIssue, returnedId, included }) => {
    const cut = "2026-04-01T00:59:59.999999Z";
    const ownerComment = {
      issue_key: null,
      artifact_id: artifact,
      author: { kind: "user", id: "owner" },
    };
    const root = "843b4aec-2804-42a5-9459-c60603000004";
    const reply = "843b4aec-2804-42a5-9459-c60603000005";
    const judgedRoot = "843b4aec-2804-42a5-9459-c60603000006";
    const judgedReply = "843b4aec-2804-42a5-9459-c60603000007";
    const body = "Keep a copy of the deployment report.";
    const first = commentPage([
      { ...ownerComment, id: root, body: "Deployment record", anchor: { block_id: "deployment" } },
      { ...ownerComment, id: judgedRoot, body: "Judged wording", ask_id: askId },
    ]);
    const second = commentPage([
      { ...ownerComment, id: reply, body, reply_to: root },
      { ...ownerComment, id: judgedReply, body: "Judged reply", reply_to: judgedRoot },
    ]);
    const next = `${issueComments}&page_token=second`;
    const item = {
      id: askId,
      item: issueRef,
      kind: "questions" as const,
      issue,
      project,
      arrived: at,
      revision: null,
      documents: [],
    };
    const metadataCuts: (string | undefined)[] = [];
    const read = async (path: string, asOf?: string) => {
      if (path === issuePath) return observedAt(path, { key: issue, title: "Deployment" }, asOf);
      if (path === issueComments)
        return observedAt(
          path,
          {
            ...first,
            total: 4,
            next: `${next}&as_of=${encodeURIComponent(cut)}`,
          },
          asOf
        );
      if (path === next) return observedAt(path, { ...second, total: 4 }, asOf);
      if (path === artifactPath) {
        metadataCuts.push(asOf);
        return observedAt(
          path,
          { id: returnedId, issue_key: artifactIssue, project, kind: "doc" },
          asOf
        );
      }
      throw new Error(`Unexpected read ${path}`);
    };
    const facts = await dispatchFacts(item, "owner", { read, ask: { ...ask, issue_key: issue } });
    expect(metadataCuts).toEqual([cut]);
    if (included) {
      expect(facts.cannotRead).toBeUndefined();
      expect(facts.evidence.slice(1)).toEqual([
        { link: `dispatch://${issue}/comment/${root}`, text: "Deployment record" },
        { link: `dispatch://${issue}/comment/${reply}`, text: body },
      ]);
    } else {
      expect(facts.cannotRead).toContain("outside the requested scope");
      expect(facts.evidence.slice(1)).toEqual([]);
    }
  }
);

test.each([
  { name: "a different key", key: `${project}-13` },
  { name: "no key", key: undefined },
])("issue facts with $name cannot supply a guidance repository", async ({ key }) => {
  const read = async (path: string, cut?: string) => {
    if (path === askPath) return { ...ask, issue_key: issue };
    if (path === issuePath)
      return observedAt(
        path,
        { key, title: "Unbound issue facts", resolved_repo: "unrelated/repo" },
        cut
      );
    if (path === issueComments) return observedAt(path, commentPage(), cut);
    throw new Error(`Unexpected read ${path}`);
  };
  const item = await describeDispatchItem(`dispatch://${issue}/ask/${askId}`, read);
  const facts = await dispatchFacts(item, "owner", read);
  expect(facts.evidence).toEqual([]);
  expect(facts.cannotRead).toContain(issuePath);
});

test.each([
  { name: "edited", editedAt: "2026-04-01T03:00:00.000Z", askedOfAt: null },
  {
    name: "re-asked after its edit",
    editedAt: "2026-04-01T01:30:00.000Z",
    askedOfAt: "2026-04-01T03:00:00.000Z",
  },
])(
  "a question $name serves only evidence available before the revised request",
  async ({ editedAt, askedOfAt }) => {
    const ref = `dispatch://${issue}/ask/${askId}`;
    const created = "2026-04-01T01:00:00.000Z";
    const comments = [
      {
        id: "before-request",
        created_at: "2026-04-01T02:00:00.000Z",
        author: { id: "owner" },
        body: "Use B.",
      },
      {
        id: "at-request",
        created_at: "2026-04-01T03:00:00.000Z",
        author: { id: "owner" },
        body: "Use C.",
      },
      {
        id: "after-request",
        created_at: "2026-04-01T04:00:00.000Z",
        author: { id: "owner" },
        body: "Use D.",
      },
    ];
    const get = async (path: string, cut?: string) => {
      if (path === askPath)
        return {
          ...ask,
          issue_key: issue,
          created_at: created,
          edited_at: editedAt,
          asked_of_at: askedOfAt,
        };
      if (path === issuePath)
        return observedAt(path, { key: issue, title: "Build selection", status: "active" }, cut);
      if (path === issueComments) {
        const page = commentPage(
          comments.filter(
            (comment) => cut === undefined || Date.parse(comment.created_at) <= Date.parse(cut)
          )
        );
        return observedAt(path, page, cut);
      }
      throw new Error(`Unexpected read ${path}`);
    };
    const work = await describeDispatchItem(ref, get);
    expect(work.revision).toBe(editedAt);
    const facts = await dispatchFacts(work, "owner", get);
    expect(facts.cannotRead).toBeUndefined();
    const links = facts.evidence.map((evidence) => evidence.link);
    expect(links).toContain(`dispatch://${issue}/comment/before-request`);
    expect(links).not.toContain(`dispatch://${issue}/comment/at-request`);
    expect(links).not.toContain(`dispatch://${issue}/comment/after-request`);
  }
);

const microsecondCreation = "2026-04-01T01:00:00.123450Z";
const microsecondEdit = "2026-04-01T01:00:00.123453Z";
const microsecondReask = "2026-04-01T01:00:00.123456Z";
const creationWithoutTrailingZero = "2026-04-01T01:00:00.12345Z";
const creationWithExtraZero = "2026-04-01T01:00:00.1234500Z";

test.each([
  {
    name: "a later re-ask",
    editedAt: microsecondEdit,
    askedOfAt: microsecondReask,
    arrived: microsecondReask,
    requestTime: microsecondReask,
    evidenceCut: "2026-04-01T01:00:00.123455Z",
  },
  {
    name: "an edit later than the re-ask",
    editedAt: microsecondReask,
    askedOfAt: microsecondEdit,
    arrived: microsecondReask,
    requestTime: microsecondReask,
    evidenceCut: "2026-04-01T01:00:00.123455Z",
  },
  {
    name: "an edit tied with creation",
    editedAt: creationWithoutTrailingZero,
    askedOfAt: null,
    arrived: creationWithoutTrailingZero,
    requestTime: microsecondCreation,
    evidenceCut: "2026-04-01T01:00:00.123449Z",
  },
  {
    name: "a re-ask tied with the edit and creation",
    editedAt: creationWithoutTrailingZero,
    askedOfAt: creationWithExtraZero,
    arrived: creationWithExtraZero,
    requestTime: microsecondCreation,
    evidenceCut: "2026-04-01T01:00:00.123449Z",
  },
])(
  "a question selects $name at microsecond precision",
  async ({ editedAt, askedOfAt, arrived, requestTime, evidenceCut }) => {
    const comments = [
      { id: "latest-sibling", created_at: evidenceCut, body: "Keep the existing queue." },
      { id: "at-request", created_at: requestTime, body: "The request just changed." },
      { id: "after-request", created_at: "2026-04-01T01:00:00.123457Z", body: "Use a new queue." },
    ];
    let commentsCut: string | undefined;
    const get = async (path: string, cut?: string) => {
      if (path === askPath)
        return {
          ...ask,
          issue_key: issue,
          created_at: microsecondCreation,
          edited_at: editedAt,
          asked_of_at: askedOfAt,
        };
      if (path === issuePath)
        return observedAt(path, { key: issue, title: "Build selection", status: "active" }, cut);
      if (path === issueComments) {
        commentsCut = cut;
        const visible = comments
          .filter((comment) => cut === undefined || comment.created_at <= cut)
          .map((comment) => ({ ...comment, author: { id: "owner" } }));
        return observedAt(path, commentPage(visible), cut);
      }
      throw new Error(`Unexpected read ${path}`);
    };
    const work = await describeDispatchItem(`dispatch://${issue}/ask/${askId}`, get);
    const facts = await dispatchFacts(work, "owner", get);
    expect(facts.cannotRead).toBeUndefined();
    expect(work.revision).toBe(editedAt);
    expect({
      arrived: work.arrived,
      commentsCut,
      links: facts.evidence.map(({ link }) => link),
    }).toEqual({
      arrived,
      commentsCut: evidenceCut,
      links: [`dispatch://${issue}`, `dispatch://${issue}/comment/latest-sibling`],
    });
  }
);

test("dated no-Spec instructions use configured principles and ignore legacy ledger lines", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-dated-instructions-"));
  try {
    const configPath = join(directory, "config.json");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.test", github: "fixture-owner" },
        model: "fixture/model",
        ledger: join(directory, "ledger.md"),
        report_to: "file:./notices.jsonl",
        principles: { text: "Retain a tested rollback route." },
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const fields = {
      type: "principle_line",
      kind: "proxy",
      session: "learning-session",
      actor: "learning-session",
      project,
    };
    const prior = newEntry({
      ...fields,
      at: "2026-04-01T01:00:00.123455Z",
      line: "Use the existing queue.",
    });
    const later = newEntry({
      ...fields,
      at: "2026-04-01T01:00:00.123456Z",
      line: "Move to the new queue.",
    });
    await writeJudgeInstructions(
      directory,
      loadConfig(configPath),
      project,
      [prior, later],
      prior.at
    );
    const instructions = await Bun.file(join(directory, "instructions.json")).json();
    expect(instructions.guidance).toEqual([]);
    expect(instructions.principles).toEqual({
      source: `${configPath}#principles.text`,
      text: "Retain a tested rollback route.",
    });
    expect(instructions.learned).toBeUndefined();
  } finally {
    await rm(directory, { recursive: true });
  }
});

test("a saved question packet cannot expose the asker's prose to the early reader", async () => {
  const packetDir = await mkdtemp(join(tmpdir(), "owner-proxy-old-question-"));
  try {
    const item = {
      item: `dispatch://${issue}/ask/${askId}`,
      kind: "questions" as const,
      project,
      arrived: at,
      revision: null,
    };
    const job = {
      checkout: packetDir,
      configPath: join(packetDir, "config.yaml"),
      ledger: join(packetDir, "ledger.md"),
      session: askId,
      standalone: false,
      started: at,
      work: {
        ...item,
        packetDir,
        entry_id: null,
        arrived: at,
        free_at: null,
        mode: "shadow" as const,
      },
    };
    const path = join(packetDir, "facts.json");
    const packet = {
      item,
      facts: { subject: "I would choose B because it is faster.", evidence: [] },
      withheld: [],
    };
    await writeFile(path, JSON.stringify(packet));
    await expect(readJudgeFacts(job)).rejects.toThrow(
      "The question facts packet contains an unsealed subject"
    );
    const facts = { ...packet.facts, subject: "Answer the Dispatch question." };
    await writeFile(path, JSON.stringify({ ...packet, facts }));
    await expect(readJudgeFacts(job)).rejects.toThrow("does not use the decision evidence cutoff");
    const dated = { ...packet, item: { ...item, evidence_at: "2026-04-01T00:59:59.999Z" }, facts };
    for (const field of ["options", "option_labels"]) {
      await writeFile(
        path,
        JSON.stringify({ ...dated, facts: { ...facts, [field]: ["Choose B"] } })
      );
      await expect(readJudgeFacts(job)).rejects.toThrow("contains withheld options");
    }
    await writeFile(path, JSON.stringify(dated));
    expect((await readJudgeFacts(job)).facts.subject).toBe("Answer the Dispatch question.");
  } finally {
    await rm(packetDir, { recursive: true });
  }
});
