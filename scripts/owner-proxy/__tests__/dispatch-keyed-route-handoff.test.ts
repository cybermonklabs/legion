import { afterEach, beforeEach, expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import {
  type DispatchCreateAttempt,
  recoverDispatchCreate,
  savedDispatchCreateAttempts,
  supersedeDispatchCreate,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-create-attempt.ts";
import { replacementDispatchCreateKey } from "../../../skills/owner-proxy/scripts/lib/dispatch-create-journal.ts";
import { matchesDispatchCreateActor } from "../../../skills/owner-proxy/scripts/lib/dispatch-create-outcome.ts";
import { requireDispatchKeySession } from "../../../skills/owner-proxy/scripts/lib/dispatch-key-credential.ts";
import {
  readReportRows,
  runReportPath,
  withRunReport,
} from "../../../skills/owner-proxy/scripts/lib/run-report-file.ts";

const store = { reportPath: runReportPath, readRows: readReportRows, withFile: withRunReport };

const origin = "https://dispatch.example.test";
const previousPath = "/api/v1/issues/LAB-9/comments";
const finalPath = "/api/v2/comments";
const key = "fixture:logical-key";
const uuidKey = expect.stringMatching(
  /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
);
const originalActor = "00000000-0000-4000-8000-000000000001";
const currentActor = "00000000-0000-4000-8000-000000000002";
const previousBody = { body: "Saved body\r\nSecond line" };
const finalBody = { body: previousBody.body, issue: "LAB-9", mentions: [] };
const proposed = { body: "New configuration", issue: "LAB-9", mentions: [] };
const routeEnded = { status: 410, code: "API_V1_ENDED", body: { code: "API_V1_ENDED" } };
const v2Ended = { status: 410, code: "API_ROUTE_ENDED", body: { code: "API_ROUTE_ENDED" } };
const login = JSON.stringify({
  kind: "session",
  person: "fixture-person",
  session: originalActor,
  service: null,
});
const keyReused = { status: 422, code: "KEY_REUSED", body: { code: "KEY_REUSED" } };
const inFlight = { status: 409, code: "KEY_IN_FLIGHT", body: { code: "KEY_IN_FLIGHT" } };
const created = { status: 201, body: { id: "comment-9" } };
const hour = 60 * 60_000;

const cutover = {
  previousPaths: [previousPath],
  finalBody: (attempt: DispatchCreateAttempt) => ({
    ...finalBody,
    body: String(attempt.body.body),
  }),
};

let directory: string;
let journal: string;
let original: Record<string, string | undefined>;
beforeEach(async () => {
  directory = await mkdtemp(join(tmpdir(), "owner-proxy-keyed-handoff-"));
  original = {
    XDG_STATE_HOME: process.env.XDG_STATE_HOME,
    DISPATCH_URL: process.env.DISPATCH_URL,
    OMP_SESSION_ID: process.env.OMP_SESSION_ID,
  };
  Object.assign(process.env, {
    XDG_STATE_HOME: directory,
    DISPATCH_URL: origin,
    OMP_SESSION_ID: currentActor,
  });
  journal = `${runReportPath()}.dispatch-creates.jsonl`;
  await mkdir(dirname(journal), { recursive: true, mode: 0o700 });
});
afterEach(async () => {
  for (const [name, value] of Object.entries(original)) {
    if (value === undefined) delete process.env[name];
    else process.env[name] = value;
  }
  await rm(directory, { recursive: true, force: true });
});

async function seedPrevious({
  age = hour,
  legacyOrigin = origin,
  path = previousPath,
  endpoint,
  body = previousBody,
  savedLogin = login,
}: {
  age?: number;
  legacyOrigin?: string;
  path?: string;
  endpoint?: string;
  body?: Record<string, unknown>;
  savedLogin?: string | null;
} = {}) {
  const identity = { origin: legacyOrigin, path, key };
  const rows = [
    { ...identity, type: "dispatch_create_attempt", session: originalActor, body },
    {
      ...identity,
      type: "dispatch_create_started",
      at: Date.now() - age,
      endpoint,
      login: savedLogin ?? undefined,
    },
  ];
  await writeFile(journal, rows.map((row) => `${JSON.stringify(row)}\n`).join(""), { mode: 0o600 });
}

interface Transmission {
  endpoint: string;
  key: string;
  body: Record<string, unknown>;
  actor: string;
}

function transmission({ endpoint, key, body, actor }: DispatchCreateAttempt): Transmission {
  return { endpoint, key, body, actor: actor.id };
}

function watchPosts<Answer>(respond: (attempt: DispatchCreateAttempt) => Answer | Promise<Answer>) {
  const sent: Transmission[] = [];
  return {
    sent,
    async post(attempt: DispatchCreateAttempt) {
      await attempt.beforeSpawn();
      sent.push(transmission(attempt));
      return respond(attempt);
    },
  };
}

const priorTransmission = { endpoint: previousPath, key, body: previousBody, actor: originalActor };
const handoffTransmission = { endpoint: finalPath, key, body: finalBody, actor: originalActor };
const directReceipt = (body: unknown) => (body === created.body ? "comment-9" : "");
const absent = async () => "";

const verifySession = async () => {};

function recover(recovery: Parameters<typeof recoverDispatchCreate>[3]) {
  return recoverDispatchCreate(
    finalPath,
    key,
    proposed,
    { cutover, login, verifySession, ...recovery },
    store
  );
}

test("the saved route serves a replay with the original key, body and actor", async () => {
  const savedEndpoint = "/api/v1/issues/LAB-8/comments";
  await seedPrevious({ endpoint: savedEndpoint });
  const transport = watchPosts(() => created);
  expect(await recover({ ...transport, readReceipt: absent, directReceipt })).toEqual({
    status: "sent",
    receipt: "comment-9",
    endpoint: savedEndpoint,
  });
  expect(transport.sent).toEqual([{ ...priorTransmission, endpoint: savedEndpoint }]);
});

test.each([
  { status: 410, code: "NOT_THE_ROUTE_CODE", body: routeEnded.body },
  {
    code: 1,
    stdout: '{"status":"refused","code":"API_ROUTE_ENDED"}',
    stderr: "410 API_ROUTE_ENDED",
    timedOut: false,
  },
])("a refusal without native 410 API_ROUTE_ENDED never changes a saved route", async (answer) => {
  await seedPrevious();
  const transport = watchPosts(() => answer);
  await expect(recover({ ...transport, readReceipt: absent })).rejects.toMatchObject({
    name: "DispatchCreateRefused",
    code: answer.code === "NOT_THE_ROUTE_CODE" ? answer.code : "API_ROUTE_ENDED",
  });
  expect(transport.sent).toEqual([priorTransmission]);
});

test("a route-ended code on another HTTP status cannot authorize a handoff", async () => {
  await seedPrevious();
  const transport = watchPosts(() => ({ ...routeEnded, status: 400 }));
  expect(await recover({ ...transport, readReceipt: absent })).toMatchObject({ status: "pending" });
  expect(transport.sent).toEqual([priorTransmission]);
});

test("a v2 retirement code cannot authorize handoff from a v1 address", async () => {
  await seedPrevious();
  const transport = watchPosts(() => v2Ended);
  await expect(recover({ ...transport, readReceipt: absent })).rejects.toMatchObject({
    name: "DispatchCreateRefused",
    code: "API_ROUTE_ENDED",
  });
  expect(transport.sent).toEqual([priorTransmission]);
});

test("a retired route hands off the same key, and an unreadable history keeps a held key pending", async () => {
  await seedPrevious();
  const priorRecord = await Bun.file(journal).text();
  const transport = watchPosts(async (attempt) => {
    if (attempt.endpoint === previousPath) return routeEnded;
    const saved = await Bun.file(journal).text();
    expect(saved.startsWith(priorRecord)).toBe(true);
    const added = saved
      .slice(priorRecord.length)
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(added).toContainEqual(
      expect.objectContaining({ code: "API_V1_ENDED", login, path: finalPath })
    );
    return keyReused;
  });
  expect(
    await recover({
      ...transport,
      readReceipt: async (attempt) => (attempt.endpoint === finalPath ? null : ""),
    })
  ).toMatchObject({
    status: "unknown",
    committed: false,
    endpoint: finalPath,
  });
  expect(transport.sent).toEqual([priorTransmission, handoffTransmission]);

  const reads: Transmission[] = [];
  expect(
    await recover({
      ...transport,
      async readReceipt(attempt) {
        reads.push(transmission(attempt));
        return "comment-9";
      },
    })
  ).toEqual({ status: "sent", receipt: "comment-9", endpoint: finalPath });
  expect(reads).toEqual([handoffTransmission]);
  expect(transport.sent).toEqual([priorTransmission, handoffTransmission]);
});

test("an interrupted final POST reopens the persisted handoff without transforming it again", async () => {
  await seedPrevious();
  const first = watchPosts((attempt) => {
    if (attempt.endpoint === previousPath) return routeEnded;
    throw new Error("final transport interrupted");
  });
  await expect(recover({ ...first, readReceipt: absent })).rejects.toThrow(
    "final transport interrupted"
  );
  expect(first.sent).toEqual([priorTransmission, handoffTransmission]);

  const second = watchPosts(() => keyReused);
  expect(
    await recover({
      ...second,
      readReceipt: async () => (second.sent.length ? null : ""),
      cutover: {
        ...cutover,
        finalBody: () => {
          throw new Error("handoff already saved");
        },
      },
    })
  ).toMatchObject({ status: "unknown", committed: false, endpoint: finalPath });
  expect(second.sent).toEqual([handoffTransmission]);
});

test("after 422 on a handed-off key, authoritative absence permits a fresh final key", async () => {
  await seedPrevious();
  const order: string[] = [];
  const transport = watchPosts((attempt) => {
    expect(attempt.login).toBe(login);
    order.push(attempt.key === key ? attempt.endpoint : "fresh final key");
    if (attempt.endpoint === previousPath) return routeEnded;
    return attempt.key === key ? keyReused : inFlight;
  });
  expect(
    await recover({
      ...transport,
      async readReceipt(attempt) {
        order.push(`history ${attempt.endpoint}`);
        return "";
      },
    })
  ).toMatchObject({ status: "pending" });
  expect(order).toEqual([
    `history ${previousPath}`,
    previousPath,
    finalPath,
    `history ${finalPath}`,
    "fresh final key",
  ]);
  expect(transport.sent[2]).toMatchObject({
    endpoint: finalPath,
    key: uuidKey,
    body: finalBody,
  });
  const restarted = watchPosts(() => created);
  expect(await recover({ ...restarted, readReceipt: absent, directReceipt })).toMatchObject({
    status: "sent",
  });
  expect(restarted.sent).toEqual([transport.sent[2]]);
});

test.each([1, 23, 24])("a loginless key aged %i hours is never replayed", async (age) => {
  await seedPrevious({ age: age * hour, savedLogin: null });
  const transport = watchPosts(() => created);
  const result = await recover({ ...transport, readReceipt: absent, directReceipt });
  if (age < 24) {
    expect(result).toMatchObject({ status: "unknown", committed: false });
    expect(transport.sent).toEqual([]);
  } else {
    expect(result).toMatchObject({ status: "sent", endpoint: finalPath });
    expect(transport.sent).toEqual([
      {
        endpoint: finalPath,
        body: finalBody,
        actor: currentActor,
        key: uuidKey,
      },
    ]);
  }
});

test("a different login can read the saved receipt but cannot replay its key", async () => {
  await seedPrevious();
  const transport = watchPosts(() => created);
  const reads: Transmission[] = [];
  expect(
    await recover({
      ...transport,
      login: "other-login",
      async readReceipt(attempt) {
        reads.push(transmission(attempt));
        return "";
      },
    })
  ).toMatchObject({ status: "unknown", committed: false });
  expect(reads).toEqual([priorTransmission]);
  expect(transport.sent).toEqual([]);
});

test.each([
  [24 * hour, null, "unknown"],
  [23 * hour, "", "pending"],
] as const)(
  "a saved key aged %i ms reads history without posting",
  async (age, receipt, status) => {
    await seedPrevious({ age });
    const transport = watchPosts(() => routeEnded);
    const reads: Transmission[] = [];
    expect(
      await recover({
        ...transport,
        async readReceipt(attempt) {
          reads.push(transmission(attempt));
          return receipt;
        },
      })
    ).toMatchObject({ status });
    expect(reads).toEqual([priorTransmission]);
    expect(transport.sent).toEqual([]);
  }
);

test("authoritative absence after expiry allows a single fresh key on the final route", async () => {
  await seedPrevious({ age: 24 * hour });
  const order: string[] = [];
  const transport = watchPosts(() => {
    order.push("post");
    return inFlight;
  });
  expect(
    await recover({
      ...transport,
      async readReceipt(attempt) {
        expect(transmission(attempt)).toEqual(priorTransmission);
        order.push("history");
        return "";
      },
    })
  ).toMatchObject({ status: "pending" });
  expect(order).toEqual(["history", "post"]);
  expect(transport.sent).toEqual([
    {
      endpoint: finalPath,
      key: uuidKey,
      body: finalBody,
      actor: currentActor,
    },
  ]);
  const retry = watchPosts(() => created);
  expect(await recover({ ...retry, readReceipt: absent, directReceipt })).toMatchObject({
    status: "sent",
  });
  expect(retry.sent).toEqual(transport.sent);
});

test.each([
  {},
  { path: "/api/v1/issues/LAB-7/comments" },
  { legacyOrigin: "https://other-dispatch.example.test" },
])(
  "a new v2 row posts to the final route and reopens with its original bytes",
  async (unrelated) => {
    if (Object.keys(unrelated).length) await seedPrevious(unrelated);
    const transport = watchPosts(() => inFlight);
    expect(await recover({ ...transport, readReceipt: absent })).toMatchObject({
      status: "pending",
    });
    const saved = await savedDispatchCreateAttempts(
      finalPath,
      {
        logicalKey: key,
        previousPaths: [],
      },
      store
    );
    expect(saved?.get(key)).toMatchObject({
      login,
      endpoint: finalPath,
      request: { body: proposed },
    });
    process.env.OMP_SESSION_ID = originalActor;
    const retry = watchPosts(() => created);
    expect(
      await recoverDispatchCreate(
        finalPath,
        key,
        { ...proposed, body: "Changed again" },
        {
          ...retry,
          cutover,
          login,
          verifySession,
          readReceipt: absent,
          directReceipt,
        },
        store
      )
    ).toEqual({ status: "sent", receipt: "comment-9", endpoint: finalPath });
    const expected = { endpoint: finalPath, key: uuidKey, body: proposed, actor: currentActor };
    expect(transport.sent).toEqual([expected]);
    expect(retry.sent).toEqual(transport.sent);
  }
);

test("independent sessions with the same login and logical ID have distinct durable wire keys", async () => {
  const otherDirectory = await mkdtemp(join(tmpdir(), "owner-proxy-second-key-journal-"));
  try {
    const first = watchPosts(() => inFlight);
    await recover({ ...first, readReceipt: absent });
    process.env.XDG_STATE_HOME = otherDirectory;
    process.env.OMP_SESSION_ID = originalActor;
    const other = watchPosts(() => inFlight);
    await recover({ ...other, readReceipt: absent });
    expect(first.sent[0]?.key).not.toBe(other.sent[0]?.key);
    expect(first.sent[0]?.key).toEqual(uuidKey);
    expect(other.sent[0]?.key).toEqual(uuidKey);

    const reopenOther = watchPosts(() => created);
    await recover({ ...reopenOther, readReceipt: absent, directReceipt });
    expect(reopenOther.sent).toEqual(other.sent);
    process.env.XDG_STATE_HOME = directory;
    const reopenFirst = watchPosts(() => created);
    await recover({ ...reopenFirst, readReceipt: absent, directReceipt });
    expect(reopenFirst.sent).toEqual(first.sent);
  } finally {
    await rm(otherDirectory, { recursive: true, force: true });
  }
});

test.each(["", "comment-9"])(
  "a first native 422 after beforeSpawn consults history for %j",
  async (receipt) => {
    const transport = watchPosts(() => keyReused);
    const reads: Transmission[] = [];
    const options = {
      ...transport,
      async readReceipt(attempt: DispatchCreateAttempt) {
        reads.push(transmission(attempt));
        expect(attempt.started).toBe(true);
        return receipt;
      },
    };
    const outcome = await recover(options);
    expect(outcome).toMatchObject(receipt ? { status: "sent", receipt } : { status: "pending" });
    expect(reads).toEqual(transport.sent);
    expect(transport.sent).toEqual([
      { endpoint: finalPath, key: uuidKey, body: proposed, actor: currentActor },
    ]);
    const saved = (await savedDispatchCreateAttempts(finalPath, undefined, store))?.get(key);
    expect(saved).toMatchObject({ keyHeld: true });
    expect(saved?.refusal).toBeUndefined();
  }
);

test("a handoff body cannot change the issue named by the saved POST address", async () => {
  await seedPrevious({ endpoint: "/api/v1/issues/LAB-8/comments" });
  const transport = watchPosts(() => routeEnded);
  await expect(recover({ ...transport, readReceipt: absent })).rejects.toThrow(/scope|destination/);
  expect(transport.sent).toEqual([
    { ...priorTransmission, endpoint: "/api/v1/issues/LAB-8/comments" },
  ]);
});

test("a saved issue comment linked to an ask migrates to that exact ask", async () => {
  const ask = "00000000-0000-4000-8000-000000000009";
  const path = "/api/v2/issues/LAB-9/comments";
  const old = { ...previousBody, ask_id: ask, mentions: [] };
  const final = { body: previousBody.body, ask, mentions: [] };
  await seedPrevious({ path, body: old });
  const transport = watchPosts((attempt) => (attempt.endpoint === path ? v2Ended : created));
  expect(
    await recoverDispatchCreate(
      finalPath,
      key,
      final,
      {
        ...transport,
        login,
        verifySession,
        cutover: {
          previousPaths: [path],
          finalBody(attempt) {
            const { body, ask_id, mentions } = attempt.body;
            return { body: String(body), ask: String(ask_id), mentions: mentions as unknown[] };
          },
        },
        readReceipt: absent,
        directReceipt,
      },
      store
    )
  ).toMatchObject({ status: "sent", endpoint: finalPath });
  expect(transport.sent).toEqual([
    { ...priorTransmission, endpoint: path, body: old },
    { ...handoffTransmission, body: final },
  ]);
});

test("a v2 start missing the actual POST address fails closed", async () => {
  const identity = { origin, path: finalPath, key };
  const rows = [
    { ...identity, type: "dispatch_create_attempt", session: originalActor, body: proposed },
    { ...identity, type: "dispatch_create_started", at: Date.now() - hour },
  ];
  await writeFile(journal, rows.map((row) => `${JSON.stringify(row)}\n`).join(""), { mode: 0o600 });
  const transport = watchPosts(() => created);
  await expect(recover({ ...transport, readReceipt: absent })).rejects.toThrow(
    /saved Dispatch create/
  );
  expect(transport.sent).toEqual([]);
});

test("an invalid new route never writes a record that blocks later valid recovery", async () => {
  const transport = watchPosts(() => created);
  await expect(
    recoverDispatchCreate(
      "/api/v2/../v1/issues/LAB-9/comments",
      key,
      proposed,
      {
        ...transport,
        readReceipt: absent,
      },
      store
    )
  ).rejects.toThrow(/Dispatch create path/);
  expect(await recover({ ...transport, readReceipt: absent, directReceipt })).toMatchObject({
    status: "sent",
    endpoint: finalPath,
  });
  expect(transport.sent).toEqual([
    { endpoint: finalPath, key: uuidKey, body: proposed, actor: currentActor },
  ]);
});

test("a lookup only returns the requested logical key and selects its held route", async () => {
  await seedPrevious();
  const other = watchPosts(() => inFlight);
  await recoverDispatchCreate(
    finalPath,
    "fixture:another-key",
    { ...proposed, issue: "LAB-7" },
    {
      ...other,
      login,
      verifySession,
      readReceipt: absent,
    },
    store
  );
  const scope = { logicalKey: key, previousPaths: [previousPath] };
  const before = await savedDispatchCreateAttempts(finalPath, scope, store);
  expect([...(before?.keys() ?? [])]).toEqual([key]);
  expect(before?.get(key)).toMatchObject({ path: previousPath, request: { body: previousBody } });

  const transport = watchPosts((attempt) =>
    attempt.endpoint === previousPath ? routeEnded : keyReused
  );
  await recover({
    ...transport,
    readReceipt: async (attempt) => (attempt.endpoint === finalPath ? null : ""),
  });
  const after = await savedDispatchCreateAttempts(finalPath, scope, store);
  expect([...(after?.keys() ?? [])]).toEqual([key]);
  expect(after?.get(key)).toMatchObject({
    path: finalPath,
    endpoint: finalPath,
    request: { body: finalBody },
    keyHeld: true,
    login,
  });
});

test.each(["LAB", "OTHER"])(
  "a saved project document only hands off to its original project (%s)",
  async (project) => {
    const path = "/api/v1/projects/LAB/artifacts";
    const endpoint = `/api/v2/artifacts?project=${project}`;
    const body = { name: "ledger.md", content: "# Ledger\n" };
    await seedPrevious({ path, body });
    const transport = watchPosts((attempt) => (attempt.endpoint === path ? routeEnded : created));
    const result = recoverDispatchCreate(
      endpoint,
      key,
      body,
      {
        ...transport,
        login,
        verifySession,
        cutover: { previousPaths: [path], finalBody: () => body },
        directReceipt,
        readReceipt: absent,
      },
      store
    );
    const original = { endpoint: path, key, body, actor: originalActor };
    if (project === "LAB") {
      expect(await result).toMatchObject({ status: "sent", endpoint });
      expect(transport.sent).toEqual([original, { ...original, endpoint }]);
    } else {
      await expect(result).rejects.toThrow(/destination/);
      expect(transport.sent).toEqual([original]);
    }
  }
);

test("a final document edit reopens with its exact ops, document token and wire key", async () => {
  const path = "/api/v2/artifacts/00000000-0000-4000-8000-000000000009/edits";
  const body = {
    ops: [{ op: "replace", quote: "old", with: "new" }],
    precondition: { document: `sha256:${"a".repeat(64)}` },
    summary: "Fix the ledger.",
  };
  const first = watchPosts(() => inFlight);
  expect(
    await recoverDispatchCreate(
      path,
      key,
      body,
      { ...first, login, verifySession, readReceipt: absent },
      store
    )
  ).toMatchObject({ status: "pending" });
  expect(first.sent[0]).toMatchObject({ endpoint: path, key: uuidKey, body });

  const retry = watchPosts(() => ({ ...created, status: 200 }));
  const changed = { ...body, precondition: { document: `sha256:${"b".repeat(64)}` } };
  expect(
    await recoverDispatchCreate(
      path,
      key,
      changed,
      {
        ...retry,
        login,
        verifySession,
        readReceipt: absent,
        directReceipt,
      },
      store
    )
  ).toMatchObject({ status: "sent", endpoint: path });
  expect(retry.sent).toEqual(first.sent);
});

test("a callback failure before the first POST leaves the same wire key for the next wake", async () => {
  let keyBeforeSpawn = "";
  await expect(
    recover({
      readReceipt: absent,
      async post(attempt) {
        keyBeforeSpawn = attempt.key;
        throw new Error("interrupted before the POST started");
      },
    })
  ).rejects.toThrow("interrupted before the POST started");
  expect(keyBeforeSpawn).toEqual(uuidKey);
  const retry = watchPosts(() => created);
  await recover({ ...retry, readReceipt: absent, directReceipt });
  expect(retry.sent[0]?.key).toBe(keyBeforeSpawn);
});

test.each(["present", "absent"])(
  "unkeyed artifact recovery preserves the document when history is %s",
  async (history) => {
    const path = "/api/v2/artifacts?project=LAB";
    const body = {
      name: "ledger.md",
      content: "# Saved ledger\n",
      precondition: { document: `sha256:${"a".repeat(64)}` },
    };
    let posts = 0;
    const options = {
      keyed: false as const,
      login,
      verifySession,
      async postUnkeyedArtifact(attempt: Omit<DispatchCreateAttempt, "key">) {
        expect(Object.hasOwn(attempt, "key")).toBe(false);
        expect(attempt.endpoint).toBe(path);
        expect(attempt.body).toEqual(body);
        await attempt.beforeSpawn();
        posts++;
        return {
          kind: "readback_required",
          command: { code: 1, stdout: "", stderr: "", timedOut: false },
        } as const;
      },
      async readReceipt() {
        return null;
      },
    };
    expect(await recoverDispatchCreate(path, key, body, options, store)).toMatchObject({
      status: "unknown",
    });
    const state = (await savedDispatchCreateAttempts(path, undefined, store))?.get(key);
    expect(state).toMatchObject({ endpoint: path, login, request: { keyed: false, body } });
    expect(state?.request?.requestKey).toBeUndefined();
    const changed = { ...body, precondition: { document: `sha256:${"b".repeat(64)}` } };
    expect(
      await recoverDispatchCreate(
        path,
        key,
        changed,
        {
          ...options,
          readReceipt: async () =>
            history === "absent" && posts === 1 ? "" : "artifact-version-9",
        },
        store
      )
    ).toMatchObject({ status: "sent", receipt: "artifact-version-9" });
    expect(posts).toBe(history === "absent" ? 2 : 1);
  }
);

test.each([false, true])(
  "a different authenticated session cannot POST (started=%s)",
  async (started) => {
    if (started) await seedPrevious();
    const transport = watchPosts(() => created);
    const verified: string[] = [];
    let reads = 0;
    await expect(
      recover({
        ...transport,
        async verifySession(expectedSession) {
          verified.push(expectedSession);
          requireDispatchKeySession(JSON.stringify({ session: "other-session" }), expectedSession);
        },
        async readReceipt() {
          reads++;
          return "";
        },
      })
    ).rejects.toThrow("Dispatch credential does not attest the saved writer session");
    expect(verified).toEqual([started ? originalActor : currentActor]);
    expect(transport.sent).toEqual([]);
    expect(reads).toBe(started ? 1 : 0);
  }
);

test("a new logical attempt cannot call the legacy CommandResult POST", async () => {
  const old = watchPosts(() => ({
    code: 0,
    stdout: '{"status":"created","receipt":{"id":"comment-9"}}',
    stderr: "",
    timedOut: false,
  }));
  expect(
    await recoverDispatchCreate(
      previousPath,
      key,
      previousBody,
      {
        ...old,
        readReceipt: absent,
      },
      store
    )
  ).toMatchObject({ status: "pending" });
  expect(old.sent).toEqual([]);
  expect(await savedDispatchCreateAttempts(previousPath, undefined, store)).toBeUndefined();
});

test("unreadable history allows only an exact same-key replay inside the margin", async () => {
  await seedPrevious();
  const transport = watchPosts(() => inFlight);
  expect(
    await recover({
      ...transport,
      readReceipt: async () => null,
    })
  ).toMatchObject({ status: "pending" });
  expect(transport.sent).toEqual([priorTransmission]);
});

test("a held key on a same-address retry reads history without issuing a fresh key", async () => {
  const first = watchPosts(() => inFlight);
  await recover({ ...first, readReceipt: absent });
  const retry = watchPosts(() => keyReused);
  let reads = 0;
  expect(
    await recover({
      ...retry,
      async readReceipt() {
        reads++;
        return "";
      },
    })
  ).toMatchObject({ status: "pending" });
  expect(retry.sent).toEqual(first.sent);
  expect(reads).toBe(2);
  expect(
    await recover({
      ...retry,
      readReceipt: async () => "comment-9",
    })
  ).toMatchObject({ status: "sent", receipt: "comment-9" });
  expect(retry.sent).toEqual(first.sent);
});

test("a proved user receipt only matches its recorded session without a token", () => {
  const act = { session: originalActor, session_proven: true };
  const author = { kind: "user", id: "fixture-person", act };
  expect(matchesDispatchCreateActor(author, originalActor)).toBe(true);
  expect(matchesDispatchCreateActor(author, currentActor)).toBe(false);
  expect(
    matchesDispatchCreateActor({ ...author, act: { session: originalActor } }, originalActor)
  ).toBe(false);
  expect(
    matchesDispatchCreateActor(
      { ...author, act: { ...act, token_id: "fixture-token" } },
      originalActor
    )
  ).toBe(false);
});

test.each([
  { age: hour, receipt: "edit-9", status: "sent", replace: false },
  { age: 24 * hour, receipt: "", status: "sent", replace: true },
  { age: 24 * hour, receipt: null, status: "unknown", replace: false },
])(
  "another login reads an interrupted edit before deciding whether to replace it ($status/$replace)",
  async ({ age, receipt, status, replace }) => {
    const path = "/api/v2/artifacts/00000000-0000-4000-8000-000000000009/edits";
    const body = {
      ops: [{ op: "replace", quote: "old", with: "new" }],
      precondition: { document: `sha256:${"a".repeat(64)}` },
    };
    process.env.OMP_SESSION_ID = originalActor;
    const interrupted = watchPosts(() => {
      throw new Error("response lost");
    });
    await expect(
      recoverDispatchCreate(
        path,
        key,
        body,
        {
          ...interrupted,
          login,
          verifySession,
          readReceipt: absent,
        },
        store
      )
    ).rejects.toThrow("response lost");
    const rows = (await Bun.file(journal).text())
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    for (const row of rows) {
      if (row.type === "dispatch_create_started") row.at = Date.now() - age;
    }
    await writeFile(journal, rows.map((row) => `${JSON.stringify(row)}\n`).join(""));

    process.env.OMP_SESSION_ID = currentActor;
    const retry = watchPosts(() => ({ ...created, status: 200 }));
    const reads: Transmission[] = [];
    const verified: string[] = [];
    const changed = { ...body, precondition: { document: `sha256:${"b".repeat(64)}` } };
    const outcome = await recoverDispatchCreate(
      path,
      key,
      changed,
      {
        ...retry,
        login: "other-login",
        directReceipt,
        async verifySession(session) {
          verified.push(session);
        },
        async readReceipt(attempt) {
          reads.push(transmission(attempt));
          return receipt;
        },
      },
      store
    );
    expect(outcome).toMatchObject({ status });
    expect(reads).toEqual(interrupted.sent);
    expect(verified).toEqual(replace ? [currentActor] : []);
    if (replace) {
      expect(retry.sent).toEqual([{ endpoint: path, key: uuidKey, body, actor: currentActor }]);
      expect(retry.sent[0]?.key).not.toBe(interrupted.sent[0]?.key);
    } else {
      expect(retry.sent).toEqual([]);
    }
  }
);

test("an approval request on the final path waits for authoritative history before repeating", async () => {
  const path = "/api/v2/artifacts/00000000-0000-4000-8000-000000000009/approval-requests";
  const body = { summary: "Review the recorded version." };
  const first = watchPosts(() => inFlight);
  expect(
    await recoverDispatchCreate(
      path,
      key,
      body,
      {
        ...first,
        login,
        verifySession,
        readReceipt: absent,
      },
      store
    )
  ).toMatchObject({ status: "pending" });
  expect(first.sent).toEqual([{ endpoint: path, key: uuidKey, body, actor: currentActor }]);
  const again = watchPosts(() => created);
  expect(
    await recoverDispatchCreate(
      path,
      key,
      { summary: "A later proposal." },
      {
        ...again,
        login,
        verifySession,
        readReceipt: async () => null,
      },
      store
    )
  ).toMatchObject({ status: "unknown", committed: false });
  expect(again.sent).toEqual([]);
  expect(
    await recoverDispatchCreate(
      path,
      key,
      body,
      {
        ...again,
        login,
        verifySession,
        readReceipt: absent,
        directReceipt,
      },
      store
    )
  ).toMatchObject({ status: "sent", endpoint: path });
  expect(again.sent).toEqual(first.sent);
});

test("an explicitly declared legacy approval route requires another history read before the final send", async () => {
  const path = "/api/v1/artifacts/00000000-0000-4000-8000-000000000009/approval-requests";
  const endpoint = "/api/v2/artifacts/00000000-0000-4000-8000-000000000009/approval-requests";
  const body = { summary: "Review the recorded version." };
  await seedPrevious({ path, body });
  const transport = watchPosts((attempt) => (attempt.endpoint === path ? routeEnded : created));
  const reads: string[] = [];
  expect(
    await recoverDispatchCreate(
      endpoint,
      key,
      body,
      {
        ...transport,
        login,
        verifySession,
        directReceipt,
        cutover: { previousPaths: [path], finalBody: () => body },
        async readReceipt(attempt) {
          reads.push(attempt.endpoint);
          return "";
        },
      },
      store
    )
  ).toMatchObject({ status: "sent", endpoint });
  const sent = { endpoint: path, key, body, actor: originalActor };
  expect(transport.sent).toEqual([sent, { ...sent, endpoint }]);
  expect(reads).toEqual([path, endpoint]);
});

test.each(["", null])(
  "successful unkeyed upload with receipt %j stays committed and unknown",
  async (receipt) => {
    const path = "/api/v2/artifacts?project=LAB";
    const body = { name: "ledger.md", content: "# Saved ledger\n" };
    let posts = 0;
    const options = {
      keyed: false as const,
      login,
      verifySession,
      async postUnkeyedArtifact(attempt: Omit<DispatchCreateAttempt, "key">) {
        await attempt.beforeSpawn();
        posts++;
        return {
          kind: "readback_required",
          command: { code: 0, stdout: "Uploaded.", stderr: "", timedOut: false },
        } as const;
      },
      async readReceipt() {
        return receipt;
      },
    };
    for (let wake = 0; wake < 2; wake++) {
      expect(await recoverDispatchCreate(path, key, body, options, store)).toMatchObject({
        status: "unknown",
        committed: true,
      });
    }
    expect(posts).toBe(1);
  }
);

test.each([
  {
    route: "edits",
    body: {
      ops: [{ op: "replace", quote: "old", with: "new" }],
      precondition: { document: `sha256:${"a".repeat(64)}` },
    },
  },
  { route: "approval-requests", body: { summary: "Approve the recorded version." } },
])(
  "successful session CLI $route still requires a matching final receipt",
  async ({ route, body }) => {
    const path = `/api/v2/artifacts/00000000-0000-4000-8000-000000000009/${route}`;
    let posts = 0;
    const options = {
      keyed: false as const,
      login,
      verifySession,
      async postUnkeyedArtifact(attempt: Omit<DispatchCreateAttempt, "key">) {
        expect(Object.hasOwn(attempt, "key")).toBe(false);
        expect(attempt.body).toEqual(body);
        await attempt.beforeSpawn();
        posts++;
        return {
          kind: "readback_required",
          command: { code: 0, stdout: "", stderr: "", timedOut: false },
        } as const;
      },
    };
    expect(
      await recoverDispatchCreate(
        path,
        key,
        body,
        {
          ...options,
          readReceipt: async () => null,
        },
        store
      )
    ).toMatchObject({ status: "unknown", committed: false });
    expect(
      await recoverDispatchCreate(
        path,
        key,
        body,
        {
          ...options,
          readReceipt: async () => "recorded-receipt",
        },
        store
      )
    ).toMatchObject({ status: "sent", receipt: "recorded-receipt" });
    expect(posts).toBe(1);
  }
);

test("a saved v1 approval can only POST through an explicitly declared final cutover", async () => {
  const path = "/api/v1/artifacts/00000000-0000-4000-8000-000000000009/approval-requests";
  const body = { summary: "Review the recorded version." };
  await seedPrevious({ path, body });
  const transport = watchPosts(() => created);
  expect(
    await recoverDispatchCreate(
      path,
      key,
      body,
      {
        ...transport,
        login,
        verifySession,
        readReceipt: absent,
      },
      store
    )
  ).toMatchObject({ status: "pending" });
  expect(transport.sent).toEqual([]);
});

const oldNotice = { path: finalPath, logicalKey: key, previousPaths: [previousPath] };
const newNotice = {
  path: finalPath,
  logicalKey: "fixture:new-notice",
  body: { issue: "LAB-10", body: "Notice for the next issue" },
  login: "next-login",
  session: currentActor,
};
const successor = { path: newNotice.path, logicalKey: newNotice.logicalKey };

test("expired notice supersession survives a restart before the verified successor POST", async () => {
  await seedPrevious({ age: 24 * hour });
  const reads: Transmission[] = [];
  const prepared = await supersedeDispatchCreate(
    oldNotice,
    newNotice,
    async (attempt) => {
      reads.push(transmission(attempt));
      return "";
    },
    store
  );
  expect(prepared).toEqual({ status: "prepared", next: successor });
  expect(reads).toEqual([priorTransmission]);
  const rows = (await Bun.file(journal).text())
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(rows.map((row) => row.type)).toEqual([
    "dispatch_create_attempt",
    "dispatch_create_started",
    "dispatch_create_superseded",
  ]);
  expect(
    await supersedeDispatchCreate(
      oldNotice,
      newNotice,
      async () => {
        throw new Error("an identical retry must use the durable transition");
      },
      store
    )
  ).toEqual(prepared);
  const old = await savedDispatchCreateAttempts(finalPath, oldNotice, store);
  expect(old?.get(key)?.supersededBy).toEqual(successor);
  const next = (await savedDispatchCreateAttempts(finalPath, undefined, store))?.get(
    newNotice.logicalKey
  );
  expect(next).toMatchObject({
    login: newNotice.login,
    request: { body: newNotice.body, session: currentActor, requestKey: uuidKey },
  });
  expect(next?.firstPostAt).toBeUndefined();
  const transport = watchPosts(() => created);
  expect(await recover({ ...transport, readReceipt: absent })).toEqual({
    status: "superseded",
    next: successor,
  });
  expect(
    await recoverDispatchCreate(
      previousPath,
      key,
      previousBody,
      {
        ...transport,
        login,
        readReceipt: absent,
      },
      store
    )
  ).toEqual({ status: "superseded", next: successor });
  await expect(
    recoverDispatchCreate(
      finalPath,
      newNotice.logicalKey,
      newNotice.body,
      {
        ...transport,
        login,
        verifySession,
        readReceipt: absent,
      },
      store
    )
  ).rejects.toThrow(/login/);
  expect(transport.sent).toEqual([]);
  expect(
    await recoverDispatchCreate(
      finalPath,
      newNotice.logicalKey,
      { ...newNotice.body, body: "Config changed" },
      {
        ...transport,
        login: newNotice.login,
        verifySession,
        readReceipt: absent,
        directReceipt,
      },
      store
    )
  ).toMatchObject({ status: "sent", endpoint: finalPath });
  expect(transport.sent).toMatchObject([
    {
      endpoint: finalPath,
      key: next?.request?.requestKey,
      body: newNotice.body,
      actor: currentActor,
    },
  ]);
});

test.each([
  { age: 23 * hour, receipt: "", reason: /24 hours/ },
  { age: 24 * hour, receipt: null, reason: /history/ },
  { age: 24 * hour, receipt: "found-notice", reason: undefined },
])(
  "notice supersession uses the expired original receipt lookup ($receipt)",
  async ({ age, receipt, reason }) => {
    await seedPrevious({ age });
    const before = await Bun.file(journal).text();
    const transition = supersedeDispatchCreate(
      oldNotice,
      newNotice,
      async (attempt) => {
        expect(transmission(attempt)).toEqual(priorTransmission);
        return receipt;
      },
      store
    );
    if (reason) {
      await expect(transition).rejects.toThrow(reason);
      expect(await Bun.file(journal).text()).toBe(before);
    } else {
      expect(await transition).toEqual({ status: "sent", receipt, endpoint: previousPath });
      expect(
        (await savedDispatchCreateAttempts(finalPath, oldNotice, store))?.get(key)?.confirmed
      ).toBe(true);
    }
    expect(
      (await savedDispatchCreateAttempts(finalPath, undefined, store))?.has(newNotice.logicalKey)
    ).not.toBe(true);
  }
);

test("a notice successor cannot reuse the original notice's next replacement identity", async () => {
  await seedPrevious({ age: 24 * hour });
  const before = await Bun.file(journal).text();
  await expect(
    supersedeDispatchCreate(
      oldNotice,
      { ...newNotice, logicalKey: replacementDispatchCreateKey(finalPath, key) },
      absent,
      store
    )
  ).rejects.toThrow(/supersession/);
  expect(await Bun.file(journal).text()).toBe(before);
});

const sessionEditPath = "/api/v2/artifacts/00000000-0000-4000-8000-000000000009/edits";
const savedEdit = {
  ops: [{ op: "replace", quote: "old", with: "new" }],
  precondition: { document: `sha256:${"a".repeat(64)}` },
  summary: "Fix the ledger.",
};

function sessionArtifactFixture() {
  const events: string[] = [];
  const receipts = new Map<string, string | null>();
  function run(
    session: string,
    code: number | null,
    {
      path = sessionEditPath,
      body = savedEdit,
      proposed = body,
      beforeSpawn,
      afterSpawn,
    }: {
      path?: string;
      body?: Parameters<typeof recoverDispatchCreate>[2];
      proposed?: Parameters<typeof recoverDispatchCreate>[2];
      beforeSpawn?(): void;
      afterSpawn?(): void;
    } = {}
  ) {
    const credential = JSON.stringify({
      kind: "agent",
      person: "fixture-person",
      session,
      service: null,
    });
    const request = { ...proposed, actor: { kind: "session", id: session } };
    return recoverDispatchCreate(
      path,
      key,
      request,
      {
        keyed: false,
        login: credential,
        async verifySession(writer) {
          requireDispatchKeySession(credential, writer);
        },
        async readReceipt(attempt) {
          expect(attempt.body).toEqual({ ...body, actor: attempt.actor });
          events.push(`read:${attempt.actor.id}`);
          return receipts.has(attempt.actor.id) ? (receipts.get(attempt.actor.id) ?? null) : "";
        },
        async postUnkeyedArtifact(attempt) {
          expect(attempt).not.toHaveProperty("key");
          expect(attempt.body).toEqual({ ...body, actor: { kind: "session", id: session } });
          expect(attempt.login).toBe(credential);
          beforeSpawn?.();
          await attempt.beforeSpawn();
          events.push(`send:${attempt.actor.id}`);
          afterSpawn?.();
          return {
            kind: "readback_required",
            command: {
              code,
              stdout: "",
              stderr: code === 1 ? "HTTP 409 PRECONDITION_FAILED" : "",
              timedOut: code === null,
            },
          };
        },
      },
      store
    );
  }
  return { events, receipts, run };
}

test.each([originalActor, currentActor])(
  "session edit retries after authoritative absence with writer %s",
  async (writer) => {
    const { events, receipts, run } = sessionArtifactFixture();
    expect(await run(originalActor, null)).toMatchObject({ status: "pending" });
    expect(
      await run(writer, 0, {
        proposed: { ...savedEdit, precondition: { document: "newer-token" }, summary: "Changed" },
        afterSpawn: () => {
          receipts.set(writer, "edited-version");
        },
      })
    ).toMatchObject({ status: "sent", receipt: "edited-version" });
    expect(events).toEqual([
      `send:${originalActor}`,
      `read:${originalActor}`,
      `read:${originalActor}`,
      `send:${writer}`,
      `read:${writer}`,
    ]);
  }
);

test.each([
  { suffix: "?project=LAB", body: { name: "ledger.md", content: "# Ledger\n" } },
  {
    suffix: "?project=LAB",
    body: {
      name: "ledger.md",
      content: "# Ledger\n",
      precondition: { document: "initial-token" },
      summary: "Update ledger.",
    },
  },
  {
    suffix: "/00000000-0000-4000-8000-000000000009/approval-requests",
    body: { summary: "Approve this version." },
  },
])("session artifact writer rotates on $suffix with the saved body", async ({ suffix, body }) => {
  const { events, receipts, run } = sessionArtifactFixture();
  const path = `/api/v2/artifacts${suffix}`;
  expect(await run(originalActor, null, { path, body })).toMatchObject({ status: "pending" });
  expect(
    await run(currentActor, 0, {
      path,
      body,
      proposed: "summary" in body ? { ...body, summary: "Changed" } : body,
      afterSpawn: () => {
        receipts.set(currentActor, "recorded-write");
      },
    })
  ).toMatchObject({ status: "sent", receipt: "recorded-write" });
  expect(events).toEqual([
    `send:${originalActor}`,
    `read:${originalActor}`,
    `read:${originalActor}`,
    `send:${currentActor}`,
    `read:${currentActor}`,
  ]);
});

test("session edit conflict reconciles a late original success without assigning it to the replacement", async () => {
  const { events, receipts, run } = sessionArtifactFixture();
  await run(originalActor, null);
  const outcome = await run(currentActor, 1, {
    afterSpawn() {
      receipts.set(currentActor, null);
      receipts.set(originalActor, "original-version");
    },
  });
  expect(outcome).toMatchObject({ status: "sent", receipt: "original-version" });
  expect(events).toEqual([
    `send:${originalActor}`,
    `read:${originalActor}`,
    `read:${originalActor}`,
    `send:${currentActor}`,
    `read:${currentActor}`,
    `read:${originalActor}`,
  ]);
  const attempts = await savedDispatchCreateAttempts(sessionEditPath, undefined, store);
  expect(attempts?.get(key)?.confirmed).toBe(true);
  expect(
    attempts?.get(replacementDispatchCreateKey(sessionEditPath, key))?.confirmed
  ).toBeUndefined();
  expect(await run(currentActor, 0)).toMatchObject({ status: "confirmed" });
  expect(events.filter((event) => event.startsWith("send:"))).toHaveLength(2);
});

test("unavailable original edit history prevents a replacement session from sending", async () => {
  const { events, receipts, run } = sessionArtifactFixture();
  await run(originalActor, null);
  receipts.set(originalActor, null);
  expect(await run(currentActor, 0)).toMatchObject({ status: "unknown", committed: false });
  expect(events).toEqual([
    `send:${originalActor}`,
    `read:${originalActor}`,
    `read:${originalActor}`,
  ]);
});

test("a prepared replacement can change writer before its first send", async () => {
  const { events, receipts, run } = sessionArtifactFixture();
  const laterActor = "00000000-0000-4000-8000-000000000003";
  await run(originalActor, null);
  await expect(
    run(currentActor, 0, {
      beforeSpawn() {
        throw new Error("stopped before the POST");
      },
    })
  ).rejects.toThrow("stopped before the POST");
  const replacement = replacementDispatchCreateKey(sessionEditPath, key);
  const paused = (await savedDispatchCreateAttempts(sessionEditPath, undefined, store))?.get(
    replacement
  );
  expect(paused?.request?.session).toBe(currentActor);
  expect(paused?.firstPostAt).toBeUndefined();
  expect(
    await run(laterActor, 0, {
      afterSpawn() {
        receipts.set(laterActor, "later-version");
      },
    })
  ).toMatchObject({ status: "sent", receipt: "later-version" });
  expect(events).toEqual([
    `send:${originalActor}`,
    `read:${originalActor}`,
    `read:${originalActor}`,
    `read:${originalActor}`,
    `send:${laterActor}`,
    `read:${laterActor}`,
  ]);
  const finished = (await savedDispatchCreateAttempts(sessionEditPath, undefined, store))?.get(
    replacement
  );
  expect(finished).toMatchObject({
    confirmed: true,
    request: { session: laterActor, keyed: false },
  });
  expect(finished?.request?.requestKey).toBeUndefined();
});

test("read-only reconciliation finds the old receipt behind an unstarted replacement", async () => {
  const { events, run } = sessionArtifactFixture();
  await run(originalActor, null);
  await expect(
    run(currentActor, 0, {
      beforeSpawn() {
        throw new Error("stopped before the POST");
      },
    })
  ).rejects.toThrow("stopped before the POST");
  expect(
    await recoverDispatchCreate(
      sessionEditPath,
      key,
      savedEdit,
      {
        keyed: false,
        async readReceipt(attempt) {
          expect(attempt.actor.id).toBe(originalActor);
          expect(attempt.body).toEqual({
            ...savedEdit,
            actor: { kind: "session", id: originalActor },
          });
          return "original-version";
        },
      },
      store
    )
  ).toMatchObject({ status: "sent", receipt: "original-version" });
  expect(events.filter((event) => event.startsWith("send:"))).toEqual([`send:${originalActor}`]);
});
