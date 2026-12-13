import { beforeEach, expect, spyOn, test } from "bun:test";
import { existsSync, readdirSync, realpathSync } from "node:fs";
import { join } from "node:path";
import type { PiApi } from "@legion/pi-shared/pi-types";
import {
  claimEnvoyRole,
  legionRoleClaimBridge,
  subscribeLegionNotice,
} from "@legion/pi-shared/role-claim-bridge";
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { until } from "@legion/test-fixtures/wait";
import { postmortem } from "@oh-my-pi/pi-utils";
import type legionExtension from "../../pi-legion/extensions/legion";
import {
  createPi,
  type PiFixture,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import type envoyExtension from "./envoy";

useExtensionHarness();
restoreEnvironment(["LEGION_ROLE", "LEGION_TREE", "LEGION_ISSUE", "LEGION_CONTROLLER"]);
beforeEach(() => {
  delete process.env.LEGION_ROLE;
  delete process.env.LEGION_TREE;
  delete process.env.LEGION_ISSUE;
  delete process.env.LEGION_CONTROLLER;
});

// Cache-busted imports exercise the host's fresh module evaluations.
async function envoy(tag: string): Promise<typeof envoyExtension> {
  return (await import(`./envoy.ts?lifetime-${tag}`)).default;
}

async function legion(tag: string): Promise<typeof legionExtension> {
  return (await import(`../../pi-legion/extensions/legion.ts?lifetime-${tag}`)).default;
}

async function skillPath(fixture: PiFixture): Promise<string> {
  const result = (await fixture.handlers.get("resources_discover")?.({}, sessionContext())) as {
    readonly skillPaths: readonly string[];
  };
  const directory = result.skillPaths[0];
  if (directory === undefined) throw new Error("The plugin returned no skill directory");
  return directory;
}

function cleanupRegistrations() {
  const registrations: {
    readonly callback: Parameters<typeof postmortem.register>[1];
    readonly cancel: () => void;
  }[] = [];
  const register = postmortem.register;
  const observation = spyOn(postmortem, "register").mockImplementation((id, callback, options) => {
    const cancel = register(id, callback, options);
    registrations.push({ callback, cancel });
    return cancel;
  });
  return {
    registrations,
    async close() {
      observation.mockRestore();
      for (const { callback, cancel } of registrations) {
        await callback("exit" as Parameters<typeof callback>[0]);
        cancel();
      }
    },
  };
}

for (const plugin of ["Legion", "Envoy"] as const) {
  test(
    `${plugin} fresh evaluations share exit-owned skills without removing a surviving consumer's paths`,
    inRow(async () => {
      const audit = cleanupRegistrations();
      const before = new Set(process.listeners("exit"));
      try {
        const first = createPi();
        const second = createPi();
        const load = plugin === "Legion" ? legion : envoy;
        await (await load(`${plugin}-first`))(first.pi);
        const directory = await skillPath(first);
        const exits = process.listenerCount("exit");
        const cleanups = audit.registrations.length;
        await (await load(`${plugin}-second`))(second.pi);
        expect(await skillPath(second)).toBe(directory);
        await load(`${plugin}-declaration`);
        expect(process.listenerCount("exit")).toBe(exits);
        expect(audit.registrations).toHaveLength(cleanups);
        expect(cleanups).toBe(1);

        const name = readdirSync(directory)[0];
        if (name === undefined) throw new Error("The skill collection is empty");
        const target = realpathSync(join(directory, name, "SKILL.md"));
        await first.handlers.get("session_shutdown")?.({}, sessionContext("ses_first"));
        expect(existsSync(join(directory, name, "SKILL.md"))).toBe(true);
        expect(await skillPath(second)).toBe(directory);
        await audit.registrations[0]?.callback("exit" as never);
        await audit.registrations[0]?.callback("exit" as never);
        expect(existsSync(directory)).toBe(false);
        expect(existsSync(target)).toBe(true);
        await second.handlers.get("session_shutdown")?.({}, sessionContext("ses_second"));
      } finally {
        await audit.close();
        for (const listener of process.listeners("exit")) {
          if (!before.has(listener)) {
            listener(0);
            process.removeListener("exit", listener);
          }
        }
      }
    })
  );
}

test(
  "a failed Envoy factory leaves no bridge instance and does not displace a live route",
  inRow(async () => {
    const asked: string[] = [];
    const { instances } = legionRoleClaimBridge();
    instances.push({
      claim: async (session) => {
        asked.push(session);
      },
      subscribe: async () => undefined,
      sessionID: () => "ses_live",
    });
    const fixture = createPi();
    const factory = await envoy("failed-factory");
    const host = new Proxy(fixture.pi, {
      get(target, property, receiver) {
        if (property === "registerTool")
          return () => {
            throw new Error("host refused tool registration");
          };
        return Reflect.get(target, property, receiver);
      },
    });
    await expect(factory(host)).rejects.toThrow("host refused tool registration");
    expect(instances).toHaveLength(1);
    await claimEnvoyRole("ses_unserved", "lifetime-role");
    expect(asked).toEqual(["ses_unserved"]);
  })
);

// Counted by a FinalizationRegistry, which keeps nothing alive: a WeakRef keeps its target until
// the job that made it ends. Each factory runs in a function of its own, whose frame ends with it,
// since the collector reads a live frame's registers conservatively.
const finalized = new Set<string>();
const finalization = new FinalizationRegistry<string>((name) => finalized.add(name));

async function collected(name: string): Promise<void> {
  await until(`${name} to be collected`, () => {
    Bun.gc(true);
    return finalized.has(name);
  });
}

async function stopEnvoySession(): Promise<void> {
  // The NATS stand-in's drain leaves its status readers open, which would hold this factory.
  delete process.env.ENVOY_URL;
  delete process.env.ENVOY_NATS_URL;
  const fixture = createPi();
  const context = sessionContext("ses_stopped_lifetime");
  await (await envoy("stopped"))(fixture.pi);
  const entry = legionRoleClaimBridge().instances.at(-1);
  if (entry === undefined) throw new Error("No Envoy instance was bound");
  finalization.register(entry, "the stopped session's bridge entry");
  finalization.register(fixture.pi, "the stopped session's host");
  await fixture.handlers.get("session_start")?.({}, context);
  await fixture.handlers.get("session_shutdown")?.({}, context);
}

test(
  "a completed Envoy stop retains only its refusal and keeps the live fallback",
  inRow(async () => {
    const asked: string[] = [];
    legionRoleClaimBridge().instances.push({
      claim: async (session) => {
        asked.push(session);
      },
      subscribe: async () => undefined,
      sessionID: () => "ses_live",
    });
    await stopEnvoySession();
    await expect(claimEnvoyRole("ses_stopped_lifetime", "stopped-role")).rejects.toBeInstanceOf(
      RoleClaimStoppingError
    );
    await expect(claimEnvoyRole("ses_stopped_lifetime", "stopped-role")).rejects.toThrow(
      "stopped-role"
    );
    await expect(
      subscribeLegionNotice("ses_stopped_lifetime", "notifications.test", undefined, "stopped-role")
    ).rejects.toBeInstanceOf(RoleClaimStoppingError);
    await claimEnvoyRole("ses_unserved", "live-role");
    expect(asked).toEqual(["ses_unserved"]);
    await collected("the stopped session's bridge entry");
    await collected("the stopped session's host");
  })
);

async function declareEnvoy(): Promise<WeakRef<PiApi>> {
  const fixture = createPi();
  await (await envoy("declaration-only"))(fixture.pi);
  return new WeakRef(fixture.pi);
}

// The call starts in the job whose collection freed the factory, before a finalization callback
// can take its entry off the bridge, so the call reaches the entry whose instance is gone.
async function onceCollected(host: WeakRef<PiApi>, call: () => Promise<void>): Promise<void> {
  await until("the declaration-only host to be collected", () => {
    Bun.gc(true);
    return host.deref() === undefined && call().then(() => true);
  });
}

test(
  "a never-started Envoy factory is collectible, and its entry passes a call to the live route",
  inRow(async () => {
    const asked: string[] = [];
    legionRoleClaimBridge().instances.push({
      claim: async (session) => {
        asked.push(session);
      },
      subscribe: async (session) => {
        asked.push(`subscribe ${session}`);
      },
      sessionID: () => "ses_live",
    });
    await onceCollected(await declareEnvoy(), () => claimEnvoyRole("ses_unserved", "live-role"));
    expect(asked).toEqual(["ses_unserved"]);
    await onceCollected(await declareEnvoy(), () =>
      subscribeLegionNotice("ses_unserved", "notifications.test", undefined, "live-role")
    );
    expect(asked).toEqual(["ses_unserved", "subscribe ses_unserved"]);
    expect(legionRoleClaimBridge().instances).toHaveLength(1);
  })
);
