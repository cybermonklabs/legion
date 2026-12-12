import { afterEach, expect, mock, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { LegionControllerRegisterResponse } from "@legion/contracts/legion-api";
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
import type { CommandContext, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import {
  type ControllerNoticeReading,
  legionRoleClaimBridge,
} from "@legion/pi-shared/role-claim-bridge";
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import pkg from "../package.json";
import { controllerNoticeReader } from "./controller-notice-reader";

// The controller session loads `@legion/pi-shared/subagent-session`, which imports the host's
// agent registry once, as it loads, so the stand-in for it (`@legion/pi-shared/test/host-registry`)
// comes before the import below: a `bun test` that runs every file in one process reads it
// whichever file loads that module first.
mock.module("@oh-my-pi/pi-coding-agent/registry/agent-registry", () => hostAgentRegistryMock);

const { createControllerSession } = await import("./controller-session");

restoreEnvironment([
  "LEGION_CONTROLLER",
  "LEGION_ROLE_PROFILE",
  "LEGION_TREE",
  "LEGION_BOOT_TOKEN",
  "LEGION_BOOT_TOKEN_FILE",
  "LEGION_PROJECT",
  "LEGION_SLACK_CHANNELS",
  "LEGION_DAEMON_URL",
  "LEGION_CONTROLLER_START_MESSAGE",
  "LEGION_CONTROLLER_SECRET",
  "LEGION_CONTROLLER_SECRET_FILE",
]);
afterEach(() => resetEnvoyPluginInterfaceForTests());

/** The contract the stand-in daemon's plugin speaks. */
const CONTRACT = daemonContract(pkg, import.meta.dir);
const SESSION = "ses_controller_notices";
const TRANSCRIPT = "/sessions/-legion-default/2026-11-30T05-00-00-000Z_controller.jsonl";

function daemonFixture(name: string): string {
  return readFileSync(
    path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name),
    "utf8"
  );
}

/** The secret the daemon's registration of the controller issues (`register-controller.json`). */
const REGISTERED_SECRET = LegionControllerRegisterResponse.parse(
  JSON.parse(daemonFixture("register-controller.json"))
).secret;

/** The one notice the stand-in daemon published to this project's controller: the wake the
 *  daemon's own golden pins, whose reason is the daemon's and in no Envoy hint. */
const PUBLISHED: Record<string, unknown> = {
  ...(JSON.parse(
    readFileSync(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-notice/controller-wake.json"),
      "utf8"
    )
  ) as Record<string, unknown>),
  reason: "the daemon's own tick",
};
const PUBLISHED_KEY = String(PUBLISHED.key);

const json = (body: unknown, init: ResponseInit = {}): Response =>
  new Response(typeof body === "string" ? body : JSON.stringify(body), {
    ...init,
    headers: { "content-type": "application/json", ...init.headers },
  });

/**
 * A daemon that answers its health stating `stated` as its contract (none where undefined), the
 * controller's registration and its grants with the registration's secret, and the read-back of
 * its one published notice (`PUBLISHED`) for the grant it minted, `NOTICE_NOT_FOUND` for any other
 * key. `noRoute` makes it a daemon that has no handler for the read-back, which answers it as its
 * catch-all answers every unrouted request. Every route it was asked is recorded, with the body
 * of each read-back.
 */
function standInDaemon(options: { readonly stated?: number; readonly noRoute?: boolean } = {}) {
  const asked: string[] = [];
  const reads: unknown[] = [];
  const grantId = "grant-controller-notice";
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: (async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
      const route = new URL(input instanceof Request ? input.url : input).pathname;
      asked.push(route);
      const body = init?.body == null ? undefined : JSON.parse(init.body.toString());
      const stating =
        options.stated === undefined
          ? {}
          : { headers: { "Legion-Daemon-Contract": String(options.stated) } };
      if (route === "/healthz") return json(daemonFixture("health.json"), stating);
      if (route === "/legion/v1/claims/register") {
        return json(daemonFixture("register-controller.json"), stating);
      }
      if (route === "/legion/v1/grants") {
        return body?.secret === REGISTERED_SECRET
          ? json({ grantId }, stating)
          : json({ code: "GRANT_UNAVAILABLE", error: "no such registration" }, { status: 403 });
      }
      if (route === "/legion/v1/controller/notice") {
        reads.push(body);
        if (options.noRoute === true) return json({ error: "no route" }, { status: 404 });
        if (body?.grantId !== grantId) {
          return json(
            { code: "GRANT_UNAVAILABLE", error: "grant is unavailable" },
            { status: 403 }
          );
        }
        return body.key === PUBLISHED_KEY
          ? json({ issue: "LEGION", notice: PUBLISHED }, stating)
          : json(
              { code: "NOTICE_NOT_FOUND", error: "no notice of this project's controller" },
              { status: 404 }
            );
      }
      return new Response(null, { status: 204 });
    }) as typeof fetch,
  });
  const grant = () => client.controllerGrant({ sessionId: SESSION, secret: REGISTERED_SECRET });
  return { client, grant, asked, reads, grantId };
}

test("the reader answers the notice the daemon published under the key, read with the registration's grant", async () => {
  const daemon = standInDaemon({ stated: CONTRACT });
  const read = controllerNoticeReader({
    daemon: daemon.client,
    grant: daemon.grant,
    pluginContract: CONTRACT,
  });

  await expect(read(PUBLISHED_KEY)).resolves.toEqual({
    kind: "notice",
    notice: PUBLISHED,
    issue: "LEGION",
  });
  expect(daemon.reads).toEqual([{ grantId: daemon.grantId, key: PUBLISHED_KEY }]);
  // A key the daemon published nothing under for this controller is no notice, and a frame that
  // names no key is none either: this daemon marks every notice it publishes.
  await expect(read("legion-outbox:999")).resolves.toEqual({ kind: "none" });
  await expect(read(undefined)).resolves.toEqual({ kind: "none" });
  // The daemon's contract is read once for the reader's whole life.
  expect(daemon.asked.filter((route) => route === "/healthz")).toHaveLength(1);
});

// A daemon that states a contract below this build's, or none, may still serve the read-back: a
// lower number says only that some later change is missing, not this one. So the route decides.
// A daemon below the build's contract that serves the route answers the notice, a key it holds no
// notice under as none, and a frame that names no key as none once the route answered its probe.
// The negative control is the same daemon with no handler for the route: unsupported, and asked
// for no notice again once its catch-all answered.
for (const [name, options] of [
  ["states a contract below this build's", { stated: CONTRACT - 1 }],
  ["states no contract", {}],
] as const) {
  test(`the reader of a daemon that ${name} and serves the read-back reads notices back`, async () => {
    const daemon = standInDaemon(options);
    const read = controllerNoticeReader({
      daemon: daemon.client,
      grant: daemon.grant,
      pluginContract: CONTRACT,
    });

    await expect(read(undefined)).resolves.toEqual({ kind: "none" });
    await expect(read(PUBLISHED_KEY)).resolves.toEqual({
      kind: "notice",
      notice: PUBLISHED,
      issue: "LEGION",
    });
    await expect(read("legion-outbox:999")).resolves.toEqual({ kind: "none" });
    await expect(read(undefined)).resolves.toEqual({ kind: "none" });
    // One probe, for the first frame that named no key; every later answer comes from the route.
    expect(daemon.reads).toHaveLength(3);
    expect(daemon.asked.filter((route) => route === "/healthz")).toHaveLength(1);
  });

  test(`the reader of a daemon that ${name} and has no handler for the read-back answers unsupported`, async () => {
    const daemon = standInDaemon({ ...options, noRoute: true });
    const read = controllerNoticeReader({
      daemon: daemon.client,
      grant: daemon.grant,
      pluginContract: CONTRACT,
    });

    await expect(read(PUBLISHED_KEY)).resolves.toEqual({ kind: "unsupported" });
    await expect(read(undefined)).resolves.toEqual({ kind: "unsupported" });
    await expect(read(PUBLISHED_KEY)).resolves.toEqual({ kind: "unsupported" });
    expect(daemon.reads).toHaveLength(1);
  });
}

test("the reader of a daemon that has no handler for the read-back answers unsupported", async () => {
  const daemon = standInDaemon({ stated: CONTRACT, noRoute: true });
  const read = controllerNoticeReader({
    daemon: daemon.client,
    grant: daemon.grant,
    pluginContract: CONTRACT,
  });

  await expect(read(PUBLISHED_KEY)).resolves.toEqual({ kind: "unsupported" });
});

test("a read that cannot reach the daemon fails, and the next read asks the daemon's contract again", async () => {
  let healthy = false;
  const daemon = standInDaemon({ stated: CONTRACT });
  const read = controllerNoticeReader({
    daemon: {
      ...daemon.client,
      daemonContract: async (options) => {
        if (!healthy) throw new Error("connect ECONNREFUSED daemon.test");
        return daemon.client.daemonContract(options);
      },
    },
    grant: daemon.grant,
    pluginContract: CONTRACT,
  });

  const failed: ControllerNoticeReading = await read(PUBLISHED_KEY);
  expect(failed).toEqual({ kind: "failed", why: "connect ECONNREFUSED daemon.test" });
  healthy = true;
  await expect(read(PUBLISHED_KEY)).resolves.toMatchObject({ kind: "notice", issue: "LEGION" });
});

/**
 * A controller session of one launch form against the stand-in daemon, whose Envoy instance reads
 * a notice back the moment the controller's role claim lands, as a notice the role's lane carries
 * would be: what that read answered is `readAtClaim`.
 */
function controllerOfForm(form: "daemon" | "operator") {
  process.env.LEGION_ROLE_PROFILE = "rebuilt";
  process.env.LEGION_CONTROLLER = "1";
  process.env.LEGION_PROJECT = "legion";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  process.env.LEGION_SLACK_CHANNELS = "";
  delete process.env.LEGION_TREE;
  delete process.env.LEGION_BOOT_TOKEN_FILE;
  delete process.env.LEGION_CONTROLLER_SECRET_FILE;
  if (form === "daemon") {
    delete process.env.LEGION_CONTROLLER_SECRET;
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    process.env.LEGION_BOOT_TOKEN = fixtureSecret("boot");
  } else {
    delete process.env.LEGION_BOOT_TOKEN;
    process.env.LEGION_CONTROLLER_SECRET = fixtureSecret("ctl");
    process.env.LEGION_CONTROLLER_START_MESSAGE = "Run the controller's start procedure.";
  }
  const daemon = standInDaemon({ stated: CONTRACT });
  const readAtClaim: ControllerNoticeReading[] = [];
  legionRoleClaimBridge().instances.push({
    claim: async () => {
      const read = legionRoleClaimBridge().readControllerNotice;
      readAtClaim.push(
        read === undefined
          ? { kind: "failed", why: "no reader at the role claim" }
          : await read(PUBLISHED_KEY)
      );
    },
    subscribe: async () => undefined,
    sessionID: () => SESSION,
  });
  const controller = createControllerSession({
    daemon: () => daemon.client,
    persistedTranscript: async () => ({ sessionFile: TRANSCRIPT, agentId: SESSION }),
    pi: {
      sendMessage: () => undefined,
      sendUserMessage: () => undefined,
    } as unknown as PiApi,
    exitProcess: () => undefined as never,
    hostStop: () => undefined,
  });
  const context = {
    sessionManager: { getSessionId: () => SESSION, getSessionFile: () => TRANSCRIPT },
    ui: { notify: () => undefined, setWidget: () => undefined },
  } as unknown as SessionContext & CommandContext;
  const claim = (): Promise<void> =>
    form === "daemon" ? controller.handleSessionStart(context) : controller.startCommand(context);
  return { claim, daemon, readAtClaim };
}

// Either launch form installs the read-back of its registration before its role claim lands, so a
// notice the role's lane carries at once is read back with that registration's grant. The control
// is the process before its claim, which reads nothing back.
for (const form of ["daemon", "operator"] as const) {
  test(`a controller the ${form} launched reads back its daemon's notice from the moment its role claim lands`, async () => {
    const run = controllerOfForm(form);
    expect(legionRoleClaimBridge().readControllerNotice).toBeUndefined();

    await run.claim();

    const notice: ControllerNoticeReading = { kind: "notice", notice: PUBLISHED, issue: "LEGION" };
    expect(run.readAtClaim).toEqual([notice]);
    expect(run.daemon.reads).toEqual([{ grantId: run.daemon.grantId, key: PUBLISHED_KEY }]);
    await expect(
      legionRoleClaimBridge().readControllerNotice?.("legion-outbox:999")
    ).resolves.toEqual({ kind: "none" });
  });
}
