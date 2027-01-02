import { expect, test } from "bun:test";
import { appendFile, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { collectProcess } from "../../../skills/owner-proxy/scripts/lib/command-process.ts";
import {
  artifactPostDestination,
  type BrokerDispatchArtifactOptions,
  brokerDispatchArtifactPost,
  readDispatchArtifactLogin,
  type SessionDispatchArtifactOptions,
  sessionDispatchArtifactPost,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-keyed-artifact.ts";
import {
  createDispatchKeyedRuntime,
  DispatchDestinationRefused,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-keyed-command.ts";
import { classifyDispatchKeyedPost } from "../../../skills/owner-proxy/scripts/lib/dispatch-keyed-post.ts";
import { withVisibleDispatchWrite } from "../../../skills/owner-proxy/scripts/lib/dispatch-visible-write.ts";
import {
  checkWakeDeadline,
  remainingWakeMs,
  WakeDeadlineExceeded,
  withIndependentWakeDeadline,
} from "../../../skills/owner-proxy/scripts/lib/wake-deadline.ts";

const worker = fileURLToPath(
  new URL("../../../skills/owner-proxy/scripts/lib/dispatch-keyed-artifact.ts", import.meta.url)
);
const owner = "owner@example.test";
const scope = { kind: "agent", person: owner, session: "broker-session", service: null };
const fingerprint =
  '{"kind":"agent","person":"owner@example.test","session":"broker-session","service":null,"grantAlias":"FIXTURE"}';
const bearer = "local-artifact-fixture";
const issue = "/api/v2/artifacts?issue=LAB-4";
const artifactId = "8d4d61db-841c-4b01-919a-ee4bbbfacf32";
const edits = `/api/v2/artifacts/${artifactId}/edits`;
const approvalRequests = `/api/v2/artifacts/${artifactId}/approval-requests`;
const project = "/api/v2/artifacts?project=LAB";
const key = "owner-proxy:Saved.Key_7";
const raw =
  '{ "content": "# Révision\\n", "name":"note.md", "precondition": { "document": "sha256:previous-version" } }\r\n';
const ledgerBody = JSON.stringify({
  content: "# Owner proxy record 2026-11-10\n",
  name: "owner-proxy-record-2026-11-10.md",
  actor: { kind: "session", id: "saved-session" },
});
const broker = `#!/bin/sh
[ "$#" -eq 13 ] || [ "$#" -eq 16 ] || exit 90
[ "$1" = FIXTURE=DISPATCH_TOKEN ] && [ "$2" = --reason ] && [ "$3" = 'Write fixture artifact.' ] || exit 91
[ "$4" = --ttl ] && [ "$5" = 10s ] && [ "$6" = --wait ] && [ "$7" = 0s ] || exit 92
[ "$8" = -- ] && [ "$9" = "$FIXTURE_BUN" ] && [ "\${10}" = "$FIXTURE_WORKER" ] || exit 93
[ "$PWD" = "$FIXTURE_CWD" ] && [ -z "\${DISPATCH_TOKEN+x}" ] || exit 94
[ "\${11}" = "$FIXTURE_ORIGIN" ] && [ "\${12}" = owner@example.test ] || exit 95
if [ "$#" -eq 13 ]; then
  [ "\${13}" = login ] || exit 96
  printf 'login\\n' >> "$FIXTURE_TRACE"
else
  [ "\${14}" = owner-proxy:Saved.Key_7 ] || exit 97
  printf '%s %s %s\\n' "\${13}" "\${15}" "\${16}" >> "$FIXTURE_TRACE"
fi
shift 8
DISPATCH_TOKEN="$FIXTURE_BEARER" exec "$@"
`;

const dispatch = `import { appendFile, chmod, readFile, stat } from "node:fs/promises";
const [command, ...args] = process.argv.slice(2);
if (process.env.DISPATCH_TOKEN || process.env.DISPATCH_TOKEN_FILE ||
    process.env.DISPATCH_TOKEN_BROKER !== "1" || process.env.DISPATCH_URL !== process.env.FIXTURE_ORIGIN)
  process.exit(90);
const log = (entry) => appendFile(process.env.FIXTURE_TRACE, JSON.stringify(entry) + "\\n");
if (command === "proxy") {
  const [flag, socket, separator, ...child] = args;
  if (flag !== "--socket" || separator !== "--") process.exit(91);
  const server = Bun.serve({
    unix: socket,
    async fetch(request) {
      await log({ method: request.method, path: new URL(request.url).pathname });
      return Response.json(JSON.parse(await readFile(process.env.FIXTURE_IDENTITY, "utf8")));
    },
  });
  await chmod(socket, 0o600);
  try {
    process.exitCode = await Bun.spawn(child, {
      env: { ...process.env, DISPATCH_PROXY_SOCKET: socket },
      stdout: "inherit", stderr: "inherit",
    }).exited;
  } finally {
    server.stop(true);
  }
} else if (command === "artifact") {
  const [scopeFlag, scope, nameFlag, name, pathFlag, path, ...tail] = args;
  if (nameFlag !== "--name" || pathFlag !== "--path") process.exit(92);
  await log({ scopeFlag, scope, name, path, tail, content: await readFile(path, "utf8"),
    mode: (await stat(path)).mode & 0o777, ledger: process.env.OWNER_PROXY_SESSION_ARTIFACT_LEDGER ?? null });
  if (process.env.OWNER_PROXY_SESSION_ARTIFACT_LEDGER === "1") {
    console.log("Fixture document created");
  } else {
    console.error("Fixture ambiguous session outcome");
    process.exitCode = 2;
  }
} else if (command === "doc-edit" || command === "request-approval") {
  await log({ command, args, stdin: await Bun.stdin.text() });
  console.log(command === "doc-edit" ? "Fixture edit accepted" : "Fixture request stands");
} else process.exit(93);
`;

function fixtureRuntime(collect = collectProcess) {
  return createDispatchKeyedRuntime({
    collectProcess: collect,
    withVisibleWrite: withVisibleDispatchWrite,
    checkDeadline: checkWakeDeadline,
    remainingMs: remainingWakeMs,
  });
}

interface HttpCall {
  method: string;
  path: string;
  key: string | null;
  body: string;
}

interface Fixture {
  attested?: boolean;
  identity?(count: number): Response;
  reply?(count: number): Response;
}

async function fixture(
  config: Fixture,
  check: (options: BrokerDispatchArtifactOptions, calls: HttpCall[], trace: string) => Promise<void>
) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-artifact-"));
  const calls: HttpCall[] = [];
  let identities = 0;
  let posts = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      calls.push({
        method: request.method,
        path: url.pathname + url.search,
        key: request.headers.get("Idempotency-Key"),
        body: await request.text(),
      });
      if (request.headers.get("Authorization") !== `Bearer ${bearer}`)
        return new Response(null, { status: 401 });
      if (url.pathname === "/api/v2/me") {
        return config.identity?.(++identities) ?? Response.json(scope);
      }
      return (
        config.reply?.(++posts) ?? Response.json({ artifact: {}, version: {} }, { status: 201 })
      );
    },
  });
  try {
    const trace = join(directory, "trace");
    const attestation = join(directory, "attested-origin");
    await writeFile(trace, "", { mode: 0o600 });
    if (config.attested !== false)
      await writeFile(attestation, `${server.url.origin}\n`, { mode: 0o600 });
    await writeFile(join(directory, "agent-secrets"), broker, { mode: 0o700 });
    await check(
      {
        origin: server.url.href,
        secret: "FIXTURE",
        expectedOwner: owner,
        grantTtlMs: 10_000,
        timeoutMs: 3_000,
        reason: "Write fixture artifact.",
        cwd: directory,
        runtime: fixtureRuntime(),
        env: {
          PATH: `${directory}:/usr/bin:/bin`,
          DISPATCH_URL: server.url.origin,
          OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attestation,
          DISPATCH_TOKEN: "wrong-ambient-fixture",
          FIXTURE_BEARER: bearer,
          FIXTURE_BUN: process.execPath,
          FIXTURE_CWD: directory,
          FIXTURE_ORIGIN: server.url.origin,
          FIXTURE_TRACE: trace,
          FIXTURE_WORKER: worker,
        },
      },
      calls,
      trace
    );
  } finally {
    server.stop(true);
    await rm(directory, { recursive: true, force: true });
  }
}

const identityGet = { method: "GET", path: "/api/v2/me", key: null, body: "" };
const request = { path: issue, key, body: raw, login: fingerprint };

function savedArtifactRequest(trace: string) {
  return {
    ...request,
    beforeSpawn: () => appendFile(trace, "request\n", { flush: true }),
  };
}

test("the broker refuses a keyed artifact POST without a durable start callback", async () => {
  await fixture({}, async (options, calls) => {
    const sent = await brokerDispatchArtifactPost(options)(request).then(
      () => true,
      () => false
    );
    expect(calls.filter(({ method }) => method === "POST")).toEqual([]);
    expect(sent).toBe(false);
  });
});

test("the saved login, key, document bytes and replacement token survive a replay", async () => {
  const receipt = {
    artifact: { id: "artifact-7", name: "note.md", latest_version: 2 },
    version: { number: 2, token: "sha256:replacement-version" },
  };
  let completedStarts = 0;
  const completedAtPost: number[] = [];
  await fixture(
    {
      reply(count) {
        completedAtPost.push(completedStarts);
        return Response.json(receipt, {
          status: 201,
          headers: count === 2 ? { "Idempotency-Replayed": "?1" } : {},
        });
      },
    },
    async (options, calls, trace) => {
      const login = await readDispatchArtifactLogin(options);
      expect(login).toBe(fingerprint);
      expect(calls).toEqual([identityGet]);
      const post = brokerDispatchArtifactPost({
        ...options,
        beforeSpawn: () => appendFile(trace, "factory\n"),
      });
      let starts = 0;
      const send = () =>
        post({
          ...request,
          login,
          async beforeSpawn() {
            expect(calls.at(-1)).toEqual(identityGet);
            expect(calls.filter(({ method }) => method === "POST")).toHaveLength(starts++);
            await appendFile(trace, "request\n");
            completedStarts++;
          },
        });
      const first = await send();
      const repeated = await send();
      expect(first).toMatchObject({ status: 201, body: receipt });
      expect(repeated).toEqual({
        status: 201,
        body: receipt,
        headers: { "idempotency-replayed": "?1" },
      });
      expect(classifyDispatchKeyedPost(repeated)).toMatchObject({ kind: "receipt", receipt });
      const write = { method: "POST", path: issue, key, body: raw };
      expect(calls).toEqual([identityGet, identityGet, write, identityGet, write]);
      expect(completedAtPost).toEqual([1, 2]);
      expect(await readFile(trace, "utf8")).toBe(
        `login\nfactory\n${issue} visible ${fingerprint}\nrequest\nfactory\n${issue} visible ${fingerprint}\nrequest\n`
      );
    }
  );
}, 10_000);

test.each([
  [409, "PRECONDITION_FAILED"],
  [428, "PRECONDITION_REQUIRED"],
] as const)("HTTP %i preserves the typed document refusal", async (status, code) => {
  const body = {
    code,
    error: "Document precondition refused",
    precondition: { document: "sha256:current" },
  };
  await fixture({ reply: () => Response.json(body, { status }) }, async (options, calls, trace) => {
    const answer = await brokerDispatchArtifactPost(options)(savedArtifactRequest(trace));
    expect(answer).toEqual({ status, code, body });
    expect(classifyDispatchKeyedPost(answer)).toEqual({ kind: "refused", status, code, body });
    expect(calls).toEqual([identityGet, { method: "POST", path: issue, key, body: raw }]);
  });
});

test("a different person or broker session cannot reuse the saved fingerprint", async () => {
  await fixture(
    {
      identity: (count) =>
        Response.json({ ...scope, person: count === 1 ? owner : "other@example.test" }),
    },
    async (options, calls) => {
      const login = await readDispatchArtifactLogin(options);
      let starts = 0;
      await expect(
        brokerDispatchArtifactPost(options)({
          ...request,
          login,
          async beforeSpawn() {
            starts++;
          },
        })
      ).rejects.toThrow();
      expect(starts).toBe(0);
      expect(calls).toEqual([identityGet, identityGet]);
    }
  );
  await fixture(
    { identity: () => Response.json({ ...scope, session: "new-broker-session" }) },
    async (options, calls, trace) => {
      await expect(
        brokerDispatchArtifactPost(options)(savedArtifactRequest(trace))
      ).rejects.toThrow();
      expect(calls).toEqual([identityGet]);
    }
  );
});

test("missing credential scope fields cannot attest an attempt", async () => {
  await fixture(
    { identity: () => Response.json({ kind: "agent", person: owner }) },
    async (options, calls, trace) => {
      await expect(readDispatchArtifactLogin(options)).rejects.toThrow();
      await expect(
        brokerDispatchArtifactPost(options)(savedArtifactRequest(trace))
      ).rejects.toThrow();
      expect(calls).toEqual([identityGet, identityGet]);
    }
  );
});

test("an exact artifact edit sends the saved operations and document token once", async () => {
  const body =
    '{ "precondition": {"document":"sha256:edit-token"}, "ops": [{"op":"insert","after":"anchor","markdown":"Text"}] }\n';
  const receipt = {
    applied: 1,
    changed: true,
    lost_ops: [],
    version: 2,
    token: "sha256:new-edit-token",
  };
  await fixture({ reply: () => Response.json(receipt) }, async (options, calls, trace) => {
    expect(artifactPostDestination(edits, body)).toBe(`dispatch://artifact/${artifactId}`);
    expect(artifactPostDestination(`${edits}?extra=true`, body)).toBeUndefined();
    const noToken = '{"ops":[{"op":"insert","markdown":"Text"}]}';
    expect(artifactPostDestination(edits, noToken)).toBeUndefined();
    await expect(
      brokerDispatchArtifactPost(options)({ ...request, path: edits, body: noToken })
    ).rejects.toThrow();
    const edit = { ...savedArtifactRequest(trace), path: edits, body };
    await expect(
      brokerDispatchArtifactPost({ ...options, ledgerOnly: true })(edit)
    ).rejects.toThrow();
    expect(await brokerDispatchArtifactPost(options)(edit)).toEqual({ status: 200, body: receipt });
    expect(calls).toEqual([identityGet, { method: "POST", path: edits, key, body }]);
  });
});

test("a redirect from identity cannot receive a GET or lead to an artifact POST", async () => {
  await fixture(
    { identity: () => new Response(null, { status: 307, headers: { Location: "/redirected" } }) },
    async (options, calls, trace) => {
      await expect(
        brokerDispatchArtifactPost(options)(savedArtifactRequest(trace))
      ).rejects.toThrow();
      expect(calls).toEqual([identityGet]);
    }
  );
});

test("a redirect from the write never receives a second POST", async () => {
  await fixture(
    { reply: () => new Response(null, { status: 307, headers: { Location: "/redirected" } }) },
    async (options, calls, trace) => {
      expect(await brokerDispatchArtifactPost(options)(savedArtifactRequest(trace))).toMatchObject({
        status: 307,
      });
      expect(calls).toEqual([identityGet, { method: "POST", path: issue, key, body: raw }]);
    }
  );
});

test("unattested HTTP and a foreign target both fail before the broker starts", async () => {
  await fixture({ attested: false }, async (options, calls, trace) => {
    await expect(readDispatchArtifactLogin(options)).rejects.toThrow("attested loopback");
    await expect(brokerDispatchArtifactPost(options)(request)).rejects.toThrow("attested loopback");
    expect(calls).toEqual([]);
    expect(await readFile(trace, "utf8")).toBe("");
  });
  await fixture({}, async (options, calls, trace) => {
    const post = brokerDispatchArtifactPost(options);
    await expect(post({ ...request, path: `//example.test${issue}` })).rejects.toThrow();
    await expect(post({ ...request, login: undefined })).rejects.toThrow();
    expect(calls).toEqual([]);
    expect(await readFile(trace, "utf8")).toBe("");
  });
});

test("a wake that expires during the durable hook stops a verified artifact before POST", async () => {
  await fixture({}, async (options, calls, trace) => {
    const deadlineMs = 30_000;
    let elapsed = 0;
    let calledCollector = false;
    const post = brokerDispatchArtifactPost({
      ...options,
      runtime: fixtureRuntime(async (...args) => {
        calledCollector = true;
        return collectProcess(...args);
      }),
    });
    await expect(
      withIndependentWakeDeadline({ deadlineMs, monotonicNow: () => elapsed }, () =>
        post({
          ...request,
          async beforeSpawn() {
            elapsed = deadlineMs;
          },
        })
      )
    ).rejects.toBeInstanceOf(WakeDeadlineExceeded);
    expect(calledCollector).toBe(true);
    expect(calls).toEqual([identityGet]);
    expect(await readFile(trace, "utf8")).toBe(`${issue} visible ${fingerprint}\n`);
  });
});

test("a failed durable hook stops a verified artifact before POST", async () => {
  await fixture({}, async (options, calls) => {
    let starts = 0;
    await expect(
      brokerDispatchArtifactPost(options)({
        ...request,
        async beforeSpawn() {
          starts++;
          throw new Error("Fixture journal write refused");
        },
      })
    ).rejects.toThrow();
    expect(starts).toBe(1);
    expect(calls).toEqual([identityGet]);
  });
});

test("a loopback attestation cannot admit a visible write to a different HTTPS origin", async () => {
  await fixture({}, async (options, calls, trace) => {
    const post = brokerDispatchArtifactPost({
      ...options,
      origin: "https://dispatch.example.test",
    });
    let starts = 0;
    await expect(
      post({
        ...request,
        async beforeSpawn() {
          starts++;
        },
      })
    ).rejects.toBeInstanceOf(DispatchDestinationRefused);
    expect(starts).toBe(0);
    expect(calls).toEqual([]);
    expect(await readFile(trace, "utf8")).toBe("");
  });
});

test("only an explicitly saved legacy artifact route reaches Dispatch and a 410 never falls back", async () => {
  const saved = "/api/v1/issues/LAB-4/artifacts";
  const body = { code: "API_V1_ENDED", error: "This request stored nothing" };
  await fixture(
    { reply: () => Response.json(body, { status: 410 }) },
    async (options, calls, trace) => {
      const old = {
        ...savedArtifactRequest(trace),
        path: saved,
        body: '{ "name":"note.md", "content": "Saved" }\n',
      };
      await expect(brokerDispatchArtifactPost(options)(old)).rejects.toThrow();
      const comment = "/api/v1/issues/LAB-4/comments";
      const post = brokerDispatchArtifactPost({ ...options, legacyPaths: [saved, comment] });
      await expect(post({ ...old, path: comment })).rejects.toThrow();
      expect(await post(old)).toEqual({ status: 410, code: "API_V1_ENDED", body });
      expect(calls).toEqual([identityGet, { method: "POST", path: saved, key, body: old.body }]);
      expect(await readFile(trace, "utf8")).toBe(`${saved} legacy ${fingerprint}\nrequest\n`);
    }
  );
});

test("an explicitly saved legacy edit uses its recorded address and token", async () => {
  const path = `/api/v1/artifacts/${artifactId}/edits`;
  const ops = '{ "ops": [{"op":"insert","after":"anchor","markdown":"Saved"}]';
  const body = `${ops}, "precondition": {"document":"sha256:legacy-edit-token"} }\n`;
  const receipt = { changed: true, version: 2, token: "sha256:new-edit-token" };
  await fixture({ reply: () => Response.json(receipt) }, async (options, calls, trace) => {
    const saved = { ...savedArtifactRequest(trace), path, body };
    await expect(brokerDispatchArtifactPost(options)(saved)).rejects.toThrow();
    const legacy = { ...options, legacyPaths: [path] };
    const post = brokerDispatchArtifactPost(legacy);
    await expect(post({ ...saved, body: `${ops}}` })).rejects.toThrow();
    await expect(
      brokerDispatchArtifactPost({ ...legacy, ledgerOnly: true })(saved)
    ).rejects.toThrow();
    expect(await post(saved)).toEqual({ status: 200, body: receipt });
    expect(calls).toEqual([identityGet, { method: "POST", path, key, body }]);
    expect(await readFile(trace, "utf8")).toBe(`${path} legacy ${fingerprint}\nrequest\n`);
  });
});

test("ledger mode admits only the exact project-day bootstrap document", async () => {
  await fixture({}, async (options, calls, trace) => {
    const post = brokerDispatchArtifactPost({ ...options, ledgerOnly: true });
    const ledger = { ...savedArtifactRequest(trace), path: project, body: ledgerBody };
    for (const invalid of [
      { ...ledger, path: issue },
      { ...ledger, path: `${project}&free_name=true` },
      { ...ledger, body: ledgerBody.replace("saved-session", "") },
      { ...ledger, body: ledgerBody.replace("record 2026", "record 2025") },
      { ...ledger, body: ledgerBody.replace('session"', 'person"') },
      { ...ledger, body: ledgerBody.replace('"kind":', '"token_id":"other","kind":') },
      { ...ledger, body: ledgerBody.replace('"actor":', '"actor":{"token_id":"other"},"actor":') },
      { ...ledger, body: `${ledgerBody.slice(0, -1)},"summary":"added"}` },
      { ...ledger, body: `${ledgerBody.slice(0, -1)},"precondition":{"document":"old"}}` },
    ]) {
      await expect(post(invalid)).rejects.toThrow();
    }
    expect(calls).toEqual([]);
    expect(await readFile(trace, "utf8")).toBe("");
    expect(await post(ledger)).toMatchObject({ status: 201 });
    expect(calls).toEqual([identityGet, { method: "POST", path: project, key, body: ledgerBody }]);
    expect(await readFile(trace, "utf8")).toBe(`${project} ledger ${fingerprint}\nrequest\n`);
  });
});

test("the pure classifier recognizes each documented owner and rejects ambiguous requests", () => {
  const body = '{"name":"note.md","content":"Notes"}';
  expect(artifactPostDestination(issue, body)).toBe("dispatch://LAB-4");
  expect(artifactPostDestination(`${project}&free_name=true`, body)).toBe("dispatch://LAB");
  expect(artifactPostDestination("/api/v2/artifacts?agent=session%3Aone", body)).toBe(
    "dispatch://agent/session%3Aone"
  );
  for (const path of [
    "/api/v2/artifacts",
    `${issue}&issue=LAB-5`,
    `${issue}&project=LAB`,
    `${issue}&free_name=false`,
    `${issue}&free_name=true&free_name=true`,
    `${issue}&unlinked=true`,
    `${issue}#`,
    "/api/v2/artifacts?issue=LAB-4%0A",
    "/api/v2/artifacts?agent=",
  ]) {
    expect(artifactPostDestination(path, body)).toBeUndefined();
  }
  expect(artifactPostDestination(`${issue}&free_name=true`, raw)).toBeUndefined();
  for (const extension of [
    '"issue":"LAB-4"',
    '"project":"LAB"',
    '"slug":"note-md"',
    '"precondition":{"document":"previous","extra":true}',
  ]) {
    expect(artifactPostDestination(issue, `${body.slice(0, -1)},${extension}}`)).toBeUndefined();
  }
});

async function sessionFixture(
  check: (
    options: SessionDispatchArtifactOptions,
    calls: HttpCall[],
    trace: string,
    identity: string
  ) => Promise<void>
) {
  await fixture({}, async (options, calls, trace) => {
    const directory = options.cwd as string;
    const identity = join(directory, "session-identity.json");
    const script = join(directory, "fake-dispatch.ts");
    await writeFile(identity, JSON.stringify(scope), { mode: 0o600 });
    await writeFile(script, dispatch, { mode: 0o600 });
    await writeFile(
      join(directory, "dispatch"),
      '#!/bin/sh\nexec "$FIXTURE_BUN" "$FIXTURE_DISPATCH" "$@"\n',
      { mode: 0o700 }
    );
    const session: SessionDispatchArtifactOptions = {
      ...options,
      mode: "session" as const,
      env: {
        ...options.env,
        DISPATCH_TOKEN_FILE: "/untrusted/ambient-token",
        FIXTURE_DISPATCH: script,
        FIXTURE_IDENTITY: identity,
      },
    };
    await check(session, calls, trace, identity);
  });
}

test("session uploads recheck the scoped session and pass saved file bytes to the unkeyed CLI", async () => {
  await sessionFixture(async (session, calls, trace, identity) => {
    const login = await readDispatchArtifactLogin(session);
    const content = '# Saved Révision\n\n```example\nattr="two" other="one"\n```\n';
    const body = {
      name: "note.md",
      content,
      summary: "Keep summary",
      actor: { kind: "session", id: "broker-session" },
      precondition: { document: "sha256:previous-version" },
    };
    const post = sessionDispatchArtifactPost(session);
    await expect(
      post({ path: issue, login, body: { ...body, actor: { kind: "session", id: "different" } } })
    ).rejects.toThrow();
    const forwarded = await post({ path: issue, login, body });
    await writeFile(identity, JSON.stringify({ ...scope, session: "new-session" }));
    let durableStarts = 0;
    await expect(
      post({
        path: issue,
        login,
        body,
        beforeSpawn: async () => {
          durableStarts++;
        },
      })
    ).rejects.toThrow();
    expect(durableStarts).toBe(0);
    expect(forwarded).toEqual({
      kind: "readback_required",
      command: {
        code: 2,
        stdout: "",
        stderr: "Fixture ambiguous session outcome\n",
        timedOut: false,
      },
    });
    await writeFile(identity, JSON.stringify(scope));
    const ledger = {
      name: "owner-proxy-record-2026-11-10.md",
      content: "# Owner proxy record 2026-11-10\n",
      actor: body.actor,
    };
    const ledgerPost = sessionDispatchArtifactPost({
      ...session,
      ledgerOnly: true,
      runtime: createDispatchKeyedRuntime({
        collectProcess,
        checkDeadline: checkWakeDeadline,
        remainingMs: remainingWakeMs,
        async withVisibleWrite() {
          throw new Error("Ledger bootstrap must pass its project-only admission");
        },
      }),
    });
    for (const invalid of [
      { path: issue, login, body: ledger },
      { path: project, login, body: { ...ledger, content: "# Owner proxy record 2026-11-11\n" } },
      { path: project, login, body: { ...ledger, summary: "Not a bootstrap" } },
    ]) {
      await expect(ledgerPost(invalid)).rejects.toThrow();
    }
    await expect(ledgerPost({ path: project, login, body: ledger })).resolves.toEqual({
      kind: "readback_required",
      command: { code: 0, stdout: "Fixture document created\n", stderr: "", timedOut: false },
    });
    const lines = (await readFile(trace, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(lines).toEqual([
      { method: "GET", path: "/api/v2/me" },
      { method: "GET", path: "/api/v2/me" },
      {
        scopeFlag: "--issue",
        scope: "LAB-4",
        name: "note.md",
        path: expect.stringContaining("/op-artifact-"),
        content,
        mode: 0o600,
        ledger: null,
        tail: [
          "--summary",
          "Keep summary",
          "--force",
          "--precondition-json",
          '{"document":"sha256:previous-version"}',
        ],
      },
      { method: "GET", path: "/api/v2/me" },
      { method: "GET", path: "/api/v2/me" },
      {
        scopeFlag: "--project",
        scope: "LAB",
        name: ledger.name,
        path: expect.stringContaining("/op-artifact-"),
        content: ledger.content,
        mode: 0o600,
        ledger: "1",
        tail: [],
      },
    ]);
    await expect(readFile(lines[2].path)).rejects.toThrow();
    await expect(readFile(lines[5].path)).rejects.toThrow();
    expect(calls).toEqual([]);
  });
}, 15_000);

test("session document edits use the owner, the saved operations and the saved token", async () => {
  await sessionFixture(async (session, calls, trace) => {
    const login = await readDispatchArtifactLogin(session);
    const ops = [{ op: "insert", after: "anchor", markdown: "Saved révision\n" }];
    const body = {
      ops,
      precondition: { document: "sha256:previous-edit-token" },
      summary: "Describe the insertion",
      delete_count: 0,
      actor: { kind: "session", id: "broker-session" },
    };
    const edit = { path: edits, login, body };
    await expect(sessionDispatchArtifactPost(session)(edit)).rejects.toThrow();
    const owned = { ...session, owner: { project: "LAB" } };
    const post = sessionDispatchArtifactPost(owned);
    await expect(post({ ...edit, body: { ...body, precondition: undefined } })).rejects.toThrow();
    await expect(post({ ...edit, path: `${edits}?extra=true` })).rejects.toThrow();
    await expect(
      sessionDispatchArtifactPost({ ...owned, ledgerOnly: true })(edit)
    ).rejects.toThrow();
    const result = await post({
      ...edit,
      beforeSpawn: () => appendFile(trace, '{"recorded":"edit"}\n'),
    });
    expect(result).toEqual({
      kind: "readback_required",
      command: { code: 0, stdout: "Fixture edit accepted\n", stderr: "", timedOut: false },
    });
    expect(
      (await readFile(trace, "utf8"))
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
    ).toEqual([
      { method: "GET", path: "/api/v2/me" },
      { method: "GET", path: "/api/v2/me" },
      { recorded: "edit" },
      {
        command: "doc-edit",
        args: [
          "--project",
          "LAB",
          "--artifact",
          artifactId,
          "--ops-json-file",
          "-",
          "--precondition-json",
          '{"document":"sha256:previous-edit-token"}',
          "--summary",
          "Describe the insertion",
          "--delete-count",
          "0",
        ],
        stdin: '[{"op":"insert","after":"anchor","markdown":"Saved révision\\n"}]',
      },
    ]);
    expect(calls).toEqual([]);
  });
}, 10_000);

test("session approval sends only the owned document and summary under the saved session", async () => {
  await sessionFixture(async (session, calls, trace, identity) => {
    const login = await readDispatchArtifactLogin(session);
    const summary = "🌱".repeat(500);
    const actor = { kind: "session", id: "broker-session" };
    const approval = { path: approvalRequests, login, body: { summary, actor } };
    const post = sessionDispatchArtifactPost({ ...session, owner: { issue: "LAB-4" } });
    await expect(sessionDispatchArtifactPost(session)(approval)).rejects.toThrow();
    for (const invalid of [
      { summary: " \n\t", actor },
      { summary: `${summary}x`, actor },
      { summary, actor: { ...actor, id: "different" } },
      { summary, actor, include_verification: true },
    ]) {
      await expect(post({ ...approval, body: invalid })).rejects.toThrow();
    }
    expect(
      artifactPostDestination(approvalRequests, JSON.stringify(approval.body))
    ).toBeUndefined();
    const result = await post(approval);
    expect(result).toEqual({
      kind: "readback_required",
      command: { code: 0, stdout: "Fixture request stands\n", stderr: "", timedOut: false },
    });
    await writeFile(identity, JSON.stringify({ ...scope, session: "changed-session" }));
    await expect(
      post({
        ...approval,
        beforeSpawn: () => appendFile(trace, '{"recorded":"approval"}\n'),
      })
    ).rejects.toThrow();
    expect(
      (await readFile(trace, "utf8"))
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
    ).toEqual([
      { method: "GET", path: "/api/v2/me" },
      { method: "GET", path: "/api/v2/me" },
      {
        command: "request-approval",
        args: ["--issue", "LAB-4", "--artifact", artifactId, "--summary", summary],
        stdin: "",
      },
      { method: "GET", path: "/api/v2/me" },
    ]);
    expect(calls).toEqual([]);
  });
}, 10_000);
