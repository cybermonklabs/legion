import { expect, onTestFinished, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import * as legionApi from "@legion/contracts/legion-api";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { z } from "zod";
import {
  createLegionDaemonClient,
  LegionDaemonApiError,
  type LegionDaemonClient,
  LegionDaemonContractError,
} from "./daemon-client";
import { toolFailure } from "./tool-result";

function daemonFixture(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name), "utf8")
  );
}

function without(body: Record<string, unknown>, key: string): Record<string, unknown> {
  return Object.fromEntries(Object.entries(body).filter(([name]) => name !== key));
}

interface Recorded {
  readonly method: string;
  readonly url: string;
  readonly body: unknown;
}

function daemon(respond: (url: URL) => Response): {
  readonly fetch: typeof fetch;
  readonly requests: Recorded[];
} {
  const requests: Recorded[] = [];
  const stub = (async (input, init) => {
    const url = new URL(input.toString());
    requests.push({
      method: init?.method ?? "GET",
      url: url.toString(),
      body: init?.body == null ? undefined : JSON.parse(init.body.toString()),
    });
    return respond(url);
  }) as typeof fetch;
  return { fetch: stub, requests };
}

const CONTRACT = 60;

const CLAIM_SECRET = fixtureSecret("claim");
const BOOT_TOKEN = fixtureSecret("boot");
const READER = { claimToken: "legion-legion-controller", secret: CLAIM_SECRET };

const registration = {
  bootToken: BOOT_TOKEN,
  sessionId: "ses_controller",
  ompSessionFile: "/state/home/.omp/agent/sessions/ses_controller.jsonl",
  agentId: "ses_controller",
  pluginContract: 1,
};

const READY = {
  claimToken: READER.claimToken,
  sessionId: registration.sessionId,
  secret: CLAIM_SECRET,
  generation: 3,
};

test("refuses a registration answer that drops a field the daemon API contract requires, without quoting its secret", async () => {
  const registered = daemonFixture("register-controller.json");

  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(without(registered, "claimToken"))).fetch,
  });

  const refused = client.registerController(registration);
  await expect(refused).rejects.toBeInstanceOf(LegionDaemonContractError);
  await expect(refused).rejects.toThrow("POST /legion/v1/claims/register answered 200");
  await refused.catch((error: Error) => {
    expect(error.message).toContain("claimToken");
    expect(error.message).not.toContain(String(registered.secret));
  });
});

test("a refusal carries its status and the daemon's sentence", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(daemonFixture("error.json"), { status: 409 })).fetch,
  });

  const refused = await client.registerController(registration).catch((error: unknown) => error);
  expect(refused).toBeInstanceOf(LegionDaemonApiError);
  expect(refused).toMatchObject({
    status: 409,
    detail: "Worker respawn must resume the same agent session",
    message:
      "POST /legion/v1/claims/register failed with 409: Worker respawn must resume the same agent session",
  });
});

test("a refusal whose body is not the daemon's refusal shape keeps its status and says so", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => new Response("upstream timed out", { status: 504 })).fetch,
  });

  const refused = await client.registerController(registration).catch((error: unknown) => error);
  expect(refused).toBeInstanceOf(LegionDaemonApiError);
  expect(refused).toMatchObject({ status: 504 });
  expect((refused as LegionDaemonApiError).detail).toContain("a body of 18 bytes");
  expect((refused as LegionDaemonApiError).detail).not.toContain("upstream timed out");
  expect((refused as LegionDaemonApiError).detail).toContain("not the daemon's refusal");
});

test("ready posts the claim wire's request and accepts only the empty 204", async () => {
  const { fetch, requests } = daemon(() => new Response(null, { status: 204 }));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });

  await expect(client.ready(READY)).resolves.toBeUndefined();
  expect(requests).toEqual([
    { method: "POST", url: "http://daemon.test/legion/v1/claims/ready", body: READY },
  ]);

  const talkative = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json({})).fetch,
  });
  await expect(talkative.ready(READY)).rejects.toBeInstanceOf(LegionDaemonContractError);
});

test("does not replay a registration when the recipient redirects to a refused connection", async () => {
  const refused = refusingOrigin();
  const requests: string[] = [];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: async (request) => {
      requests.push(new URL(request.url).pathname);
      if (requests.length === 1) {
        await request.json();
        return Response.redirect(refused, 307);
      }
      return Response.json(daemonFixture("register-controller.json"));
    },
  });
  onTestFinished(() => server.stop(true));
  const client = createLegionDaemonClient(server.url.origin, { pluginContract: CONTRACT });

  await expect(client.registerController(registration)).rejects.toMatchObject({ status: 307 });
  expect(requests).toEqual(["/legion/v1/claims/register"]);
});

test("reads the daemon's state over a bodyless GET", async () => {
  const state = daemonFixture("state.json");
  const { fetch, requests } = daemon(() => Response.json(state));

  await expect(
    createLegionDaemonClient("http://daemon.test", { pluginContract: CONTRACT, fetch }).state(
      READER
    )
  ).resolves.toEqual(state as never);
  expect(requests).toEqual([
    { method: "GET", url: "http://daemon.test/legion/v1/state", body: undefined },
  ]);
});

function credentialRecorder(answer: (url: URL) => Response): {
  readonly fetch: typeof fetch;
  readonly seen: { path: string; authorization: string | null; claim: string | null }[];
} {
  const seen: { path: string; authorization: string | null; claim: string | null }[] = [];
  const stub = (async (input, init) => {
    const url = new URL(input.toString());
    const headers = new Headers(init?.headers);
    seen.push({
      path: `${init?.method ?? "GET"} ${url.pathname}`,
      authorization: headers.get("Authorization"),
      claim: headers.get("Legion-Claim"),
    });
    return answer(url);
  }) as typeof fetch;
  return { fetch: stub, seen };
}

test("the state read presents the reader's secret with its claim, and no other request does", async () => {
  const { fetch, seen } = credentialRecorder((url) => {
    if (url.pathname === "/legion/v1/state") return Response.json(PARED_STATE);
    if (url.pathname === "/healthz") return Response.json({ project: "legion" });
    return new Response(null, { status: 204 });
  });
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });

  await client.state(READER);
  await client.health();
  await client.ready(READY);

  expect(seen).toEqual([
    {
      path: "GET /legion/v1/state",
      authorization: `Bearer ${READER.secret}`,
      claim: READER.claimToken,
    },
    { path: "GET /healthz", authorization: null, claim: null },
    { path: "POST /legion/v1/claims/ready", authorization: null, claim: null },
  ]);
});

test("a state from a daemon a release ahead parses without its unknown top-level and nested fields", async () => {
  const state = daemonFixture("state.json") as { issues: Record<string, unknown> };
  const record = state.issues["LEGION-208"] as Record<string, unknown>;
  const ahead = {
    ...state,
    runnerPools: [{ name: "gvisor", size: 4 }],
    issues: { ...state.issues, "LEGION-208": { ...record, reparentedAt: "2026-10-30T09:00:00Z" } },
  };
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(ahead)).fetch,
  });

  await expect(client.state(READER)).resolves.toEqual(state as never);
});

test("posts every controller request through its matching route", async () => {
  type WorkflowClient = {
    readonly freshSession: (body: object) => Promise<unknown>;
    readonly compact: (body: object) => Promise<unknown>;
    readonly stopAgent: (body: object) => Promise<unknown>;
    readonly retryAgent: (body: object) => Promise<unknown>;
    readonly issuePodUpdate: (body: object) => Promise<unknown>;
    readonly projectPause: (body: object) => Promise<unknown>;
    readonly projectResume: (body: object) => Promise<unknown>;
    readonly intakeReplay: (body: object) => Promise<unknown>;
    readonly intakeDiscard: (body: object) => Promise<unknown>;
  };
  const calls: ReadonlyArray<readonly [keyof WorkflowClient, string, object, string]> = [
    [
      "freshSession",
      "/legion/v1/claims/fresh-session",
      { grantId: "grant-208", claim: "legion-legion-legion-209-implementer" },
      "fresh-session.json",
    ],
    [
      "compact",
      "/legion/v1/claims/compact",
      { grantId: "grant-208", claim: "legion-legion-legion-209-implementer" },
      "compact.json",
    ],
    [
      "stopAgent",
      "/legion/v1/agents/stop",
      { grantId: "grant-208", claim: "legion-legion-legion-209-implementer" },
      "agent-stop.json",
    ],
    [
      "retryAgent",
      "/legion/v1/agents/retry",
      { grantId: "grant-208", claim: "legion-legion-legion-209-implementer" },
      "agent-retry.json",
    ],
    [
      "issuePodUpdate",
      "/legion/v1/issues/pod-update",
      { grantId: "grant-208", issue: "LEGION-209" },
      "issue-pod-update.json",
    ],
    [
      "projectPause",
      "/legion/v1/project/pause",
      { grantId: "grant-208", reason: "the model provider is refusing every turn" },
      "project-pause.json",
    ],
    ["projectResume", "/legion/v1/project/resume", { grantId: "grant-208" }, "project-resume.json"],
    [
      "intakeReplay",
      "/legion/v1/intake/replay",
      { grantId: "grant-208", giveUp: 41 },
      "intake-replay.json",
    ],
    [
      "intakeDiscard",
      "/legion/v1/intake/discard",
      {
        grantId: "grant-208",
        consumer: "legion-go-LEGION-dispatch",
        throughSeq: 6044896,
        reason: "the listener published a non-JSON body",
      },
      "intake-discard.json",
    ],
  ];
  const { fetch, requests } = daemon((url) => {
    const call = calls.find(([, route]) => route === url.pathname);
    return Response.json(call === undefined ? { error: "no route" } : daemonFixture(call[3]));
  });
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  }) as unknown as WorkflowClient;

  for (const [operation, route, body, fixture] of calls) {
    expect(client[operation], `${operation} is available`).toBeDefined();
    await expect(client[operation](body)).resolves.toEqual(daemonFixture(fixture));
    expect(requests.at(-1)).toEqual({
      method: "POST",
      url: `http://daemon.test${route}`,
      body,
    });
  }
});

test("a refusal is shown with the daemon's own code and sentence after one request", async () => {
  const sentence = "LEGION-209 has an update round open; this request changed nothing";
  const { fetch, requests } = daemon(() =>
    Response.json({ code: "POD_UPDATE_BUSY", error: sentence }, { status: 409 })
  );
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });

  const refused = await client
    .issuePodUpdate({ grantId: "grant-208", issue: "LEGION-209" })
    .catch((error: unknown) => error);
  const message = `POST /legion/v1/issues/pod-update failed with 409 POD_UPDATE_BUSY: ${sentence}`;
  expect(refused).toMatchObject({ code: "POD_UPDATE_BUSY", detail: sentence, message });
  expect(requests).toHaveLength(1);
  expect(toolFailure(refused)).toEqual({
    content: [{ type: "text", text: message }],
    details: {},
    isError: true,
  });
});

test("a refused pause and a refused resume surface the daemon's code and sentence from its goldens", async () => {
  const refusals = [
    ["projectPause", "project-pause-refused.json", "PROJECT_ALREADY_PAUSED"],
    ["projectPause", "project-pause-no-workflow.json", "PAUSE_UNAVAILABLE"],
    ["projectResume", "project-resume-refused.json", "PROJECT_NOT_PAUSED"],
  ] as const;
  for (const [operation, fixture, code] of refusals) {
    const refusal = daemonFixture(fixture);
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: daemon(() => Response.json(refusal, { status: 409 })).fetch,
    });
    const refused = await (operation === "projectPause"
      ? client.projectPause({ grantId: "grant-208", reason: "the provider is down" })
      : client.projectResume({ grantId: "grant-208" })
    ).catch((error: unknown) => error);
    expect(refused, fixture).toBeInstanceOf(LegionDaemonApiError);
    expect(refused, fixture).toMatchObject({ status: 409, code, detail: refusal.error });
  }

  const { fetch, requests } = daemon(() => Response.json(daemonFixture("project-pause.json")));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  expect(() => client.projectPause({ grantId: "grant-208", reason: "" })).toThrow();
  expect(requests).toEqual([]);
});

test("a give-up selection of both forms or neither, and a discard with no reason, are refused before any request", () => {
  const { fetch, requests } = daemon(() => Response.json(daemonFixture("intake-replay.json")));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const both = {
    grantId: "grant-208",
    giveUp: 41,
    consumer: "legion-go-LEGION-dispatch",
    throughSeq: 6044896,
  };
  expect(() => client.intakeReplay(both as never)).toThrow();
  expect(() => client.intakeReplay({ grantId: "grant-208" } as never)).toThrow();
  expect(() => client.intakeDiscard({ grantId: "grant-208", giveUp: 41, reason: "" })).toThrow();
  expect(requests).toEqual([]);
});

test("a controller registers on the claim route with its capability and reads the controller's answer", async () => {
  const issued = daemonFixture("register-controller.json");
  const { fetch, requests } = daemon(() => Response.json(issued));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const controllerCapability = fixtureSecret("ctl");
  const capability = { ...registration, bootToken: controllerCapability };

  await expect(client.registerController(capability)).resolves.toEqual(issued as never);
  expect(requests).toEqual([
    { method: "POST", url: "http://daemon.test/legion/v1/claims/register", body: capability },
  ]);
  const claimAnswer = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(daemonFixture("register.json"))).fetch,
  });
  await expect(claimAnswer.registerController(capability)).rejects.toBeInstanceOf(
    LegionDaemonContractError
  );
});

test("the registered controller mints its grant with the session form that names no tree", async () => {
  const { fetch, requests } = daemon(() => Response.json(daemonFixture("grant.json")));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const registrationSecret = fixtureSecret("reg");

  await expect(
    client.controllerGrant({ sessionId: "ses_controller", secret: registrationSecret })
  ).resolves.toEqual(daemonFixture("grant.json") as never);
  expect(requests).toEqual([
    {
      method: "POST",
      url: "http://daemon.test/legion/v1/grants",
      body: { sessionId: "ses_controller", secret: registrationSecret },
    },
  ]);
});

test("the registration and the grant are read whole when each carries a key no schema names, and the key is not in the value", async () => {
  const registered = daemonFixture("register-controller.json");
  const granted = daemonFixture("grant.json");
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon((url) =>
      url.pathname === "/legion/v1/claims/register"
        ? Response.json({ ...registered, roleTokens: { reviewer: "t" } })
        : Response.json({ ...granted, scope: "repo" })
    ).fetch,
  });

  const claim = await client.registerController(registration);
  expect(claim).toEqual(registered as never);
  expect(claim).not.toHaveProperty("roleTokens");

  const grant = await client.controllerGrant({ sessionId: "ses_controller", secret: CLAIM_SECRET });
  expect(grant).toEqual(granted as never);
  expect(grant).not.toHaveProperty("scope");
});

test("a body that drops a field the plugin reads, or carries one of a type the contract does not describe, is refused by the path of the field that is wrong", async () => {
  const state = daemonFixture("state.json");
  const issues = state.issues as Record<string, Record<string, unknown>>;

  const dropped = await createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(without(state, "issues"))).fetch,
  })
    .state(READER)
    .catch((error: unknown) => error);
  expect(dropped).toBeInstanceOf(LegionDaemonContractError);
  expect((dropped as Error).message).toContain("issues");

  const mistyped = await createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() =>
      Response.json({
        ...state,
        issues: { ...issues, "LEGION-208": { ...issues["LEGION-208"], generation: "three" } },
      })
    ).fetch,
  })
    .state(READER)
    .catch((error: unknown) => error);
  expect(mistyped).toBeInstanceOf(LegionDaemonContractError);
  expect((mistyped as Error).message).toContain("issues.LEGION-208.generation");
});

function refusing(status: number, code: string): LegionDaemonClient {
  return createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() =>
      Response.json(
        { code, error: "Dispatch refused the write", retryAfterSeconds: 30 },
        { status }
      )
    ).fetch,
  });
}

test("a 409 refusal keeps its stable code through a key no schema names", async () => {
  const refused = await refusing(409, "GATE_UNAPPROVED")
    .state(READER)
    .catch((error: unknown) => error);

  expect(refused).toBeInstanceOf(LegionDaemonApiError);
  expect(refused).toMatchObject({
    status: 409,
    code: "GATE_UNAPPROVED",
    detail: "Dispatch refused the write",
  });
});

test("a 502 refusal keeps its stable code through a key no schema names", async () => {
  const refused = await refusing(502, "DISPATCH_FAILED")
    .state(READER)
    .catch((error: unknown) => error);

  expect(refused).toBeInstanceOf(LegionDaemonApiError);
  expect(refused).toMatchObject({ status: 502, code: "DISPATCH_FAILED" });
});

function stating(body: unknown, contract: number | undefined, status = 200): typeof fetch {
  return (async (_input, _init) =>
    new Response(JSON.stringify(body), {
      status,
      headers: {
        "Content-Type": "application/json",
        ...(contract === undefined ? {} : { "Legion-Daemon-Contract": String(contract) }),
      },
    })) as typeof fetch;
}

const PARED_STATE = {
  daemon: { project: "legion" },
  issues: { "LEGION-208": { phase: "implementing" } },
};

test("an answer with every field no plugin code reads left out is read whole", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating(PARED_STATE, CONTRACT),
  });

  await expect(client.state(READER)).resolves.toEqual(PARED_STATE as never);

  const healthy = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ project: "legion" }, CONTRACT),
  });
  await expect(healthy.health()).resolves.toEqual({ project: "legion" });
});

test("an answer whose field carries a type the contract does not describe is refused", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ ...PARED_STATE, issues: { "LEGION-208": { phase: 7 } } }, CONTRACT),
  });

  const refused = await client.state(READER).catch((error: unknown) => error);
  expect(refused).toBeInstanceOf(LegionDaemonContractError);
  expect((refused as Error).message).toContain("issues.LEGION-208.phase");
  expect((refused as Error).message).toContain(
    "answered 200 with a body the daemon API contract does not describe"
  );
});

const BODY_SECRET = fixtureSecret("body");

// If this test fails because it is brittle, delete it.
test("a refused answer names this build's contract and quotes no part of the body", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ daemon: { project: "legion" }, secret: BODY_SECRET }, CONTRACT + 1),
  });
  const refused = await client.state(READER).catch((error: unknown) => error);

  expect(refused).toBeInstanceOf(LegionDaemonContractError);
  const { message } = refused as LegionDaemonContractError;
  expect(message).toContain("issues");
  expect(message).toContain(`This build speaks daemon API contract ${CONTRACT}.`);
  expect(message).not.toContain(BODY_SECRET);
});

test("a non-success answer that is not the daemon's refusal names this build's contract and the body's length and quotes no part of it", async () => {
  const page = `<html>\n503 Service Unavailable</html>${"x".repeat(4000)}${BODY_SECRET}`;
  const proxied = (body: string): LegionDaemonClient =>
    createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: (async (_input, _init) =>
        new Response(body, {
          status: 503,
          headers: { "Content-Type": "text/html" },
        })) as typeof fetch,
    });

  const paged = await proxied(page)
    .state(READER)
    .catch((error: unknown) => error);
  expect(paged).toBeInstanceOf(LegionDaemonApiError);
  expect(paged).toMatchObject({ status: 503, code: undefined });
  const detail = (paged as LegionDaemonApiError).detail;
  expect(detail).toContain(`This build speaks daemon API contract ${CONTRACT}.`);
  expect(detail).toContain(`${new TextEncoder().encode(page).length} bytes`);
  expect(detail).toContain("not the daemon's refusal shape");
  expect(detail).not.toContain("<html>");
  expect(detail).not.toContain("Service Unavailable");
  expect(detail).not.toContain("x".repeat(8));
  expect(detail).not.toContain(BODY_SECRET);
  expect((paged as LegionDaemonApiError).message).not.toContain("\n");
  expect((paged as LegionDaemonApiError).message.length).toBeLessThan(400);

  const bare = `${"a".repeat(180)}${BODY_SECRET}`;
  const word = await proxied(bare)
    .state(READER)
    .catch((error: unknown) => error);
  expect(word).toBeInstanceOf(LegionDaemonApiError);
  const wordDetail = (word as LegionDaemonApiError).detail;
  expect(wordDetail).toContain(`a body of ${new TextEncoder().encode(bare).length} bytes`);
  expect(wordDetail).not.toContain("a".repeat(8));
  expect(wordDetail).not.toContain(BODY_SECRET);
});

test("every request states this build's contract, a GET included", async () => {
  const stated: { readonly method: string; readonly contract: string | null }[] = [];
  const recording = (async (input, init) => {
    stated.push({
      method: init?.method ?? "GET",
      contract: new Headers(init?.headers).get("Legion-Plugin-Contract"),
    });
    const url = new URL(input.toString());
    if (url.pathname === "/legion/v1/state") return Response.json(PARED_STATE);
    if (url.pathname === "/healthz") return Response.json({ project: "legion" });
    return new Response(null, { status: 204 });
  }) as typeof fetch;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: recording,
  });

  await client.state(READER);
  await client.health();
  await client.daemonContract();
  await client.ready(READY);

  expect(stated).toEqual([
    { method: "GET", contract: String(CONTRACT) },
    { method: "GET", contract: String(CONTRACT) },
    { method: "GET", contract: String(CONTRACT) },
    { method: "POST", contract: String(CONTRACT) },
  ]);
});

test("the daemon's contract is read from the header, and no body is parsed", async () => {
  const requests: string[] = [];
  const unreadable = (async (input) => {
    requests.push(new URL(input.toString()).pathname);
    return new Response("this is no JSON body", {
      status: 200,
      headers: { "Legion-Daemon-Contract": "61" },
    });
  }) as typeof fetch;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: unreadable,
  });

  await expect(client.daemonContract()).resolves.toBe(61);
  expect(requests).toEqual(["/healthz"]);
  await expect(client.health()).rejects.toBeInstanceOf(LegionDaemonContractError);

  const silent = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ project: "legion" }, undefined),
  });
  await expect(silent.daemonContract()).resolves.toBeUndefined();
});

function stateSettings(): z.ZodObject {
  let settings: z.core.$ZodType = legionApi.LegionStateResponse.shape.settings;
  if (settings instanceof z.ZodOptional) settings = settings.def.innerType;
  if (!(settings instanceof z.ZodObject)) {
    throw new Error("LegionStateResponse's settings is no object schema this test can read");
  }
  return settings;
}

test("legionSettings passes a key it does not name through, and keeps it whole", () => {
  const body = {
    review_round_cap: 1,
    worker_boot_timeout_seconds: 1,
    unknown_key: { nested: true },
  };
  const parsed = stateSettings().safeParse(body);
  expect(parsed.error).toBeUndefined();
  expect(parsed.data).toEqual(body);
});
