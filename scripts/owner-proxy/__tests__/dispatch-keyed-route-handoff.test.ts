import { afterEach, beforeEach, expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import {
  type DispatchCreateAttempt,
  recoverDispatchCreate,
  savedDispatchCreateAttempts,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-create-attempt.ts";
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

test("a different login cannot replay a recorded key", async () => {
  await seedPrevious();
  const transport = watchPosts(() => created);
  await expect(
    recover({ ...transport, readReceipt: absent, login: "other-login" })
  ).rejects.toThrow(/login/);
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

test("a fresh final 422 KEY_REUSED remains a typed refusal", async () => {
  const transport = watchPosts(() => keyReused);
  const reads: DispatchCreateAttempt[] = [];
  const options = {
    ...transport,
    async readReceipt(attempt: DispatchCreateAttempt) {
      reads.push(attempt);
      return "comment-9";
    },
  };
  for (let wake = 0; wake < 2; wake++) {
    await expect(recover(options)).rejects.toMatchObject({
      name: "DispatchCreateRefused",
      code: "KEY_REUSED",
    });
  }
  expect(transport.sent).toEqual([
    { endpoint: finalPath, key: uuidKey, body: proposed, actor: currentActor },
  ]);
  expect(reads).toEqual([]);
});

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
  expect([...before!.keys()]).toEqual([key]);
  expect(before?.get(key)).toMatchObject({ path: previousPath, request: { body: previousBody } });

  const transport = watchPosts((attempt) =>
    attempt.endpoint === previousPath ? routeEnded : keyReused
  );
  await recover({
    ...transport,
    readReceipt: async (attempt) => (attempt.endpoint === finalPath ? null : ""),
  });
  const after = await savedDispatchCreateAttempts(finalPath, scope, store);
  expect([...after!.keys()]).toEqual([key]);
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
        return { kind: "readback_required" } as const;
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
