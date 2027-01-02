import { describe, expect, test } from "bun:test";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { claimEnvoyRole } from "@legion/pi-shared/role-claim-bridge";
import { until } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  ANY_CLIENT_INSTANCE,
  createPi,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";
import { natsState, responseWithRegistration } from "../test/listener-stand-in";

useExtensionHarness();

const NOT_READY =
  "Extension runtime not initialized. Action methods cannot be called during extension loading.";

async function loadedSession(label: string, refusal: (customType: string) => Error | undefined) {
  const sessionID = `ses_${label}`;
  const role = "legion-acme-controller";
  globalThis.fetch = async (input, init) => responseWithRegistration(input, init, {});
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${label}`);
  const fixture = createPi();
  let ready = false;
  const refused: string[] = [];
  const written: { readonly customType: string; readonly data: unknown }[] = [];
  await envoyExtension({
    ...fixture.pi,
    appendEntry: (customType, data) => {
      const error = ready ? undefined : refusal(customType);
      if (error !== undefined) {
        refused.push(customType);
        throw error;
      }
      if (customType !== HOST_RECORD_ENTRY) written.push({ customType, data });
      fixture.pi.appendEntry(customType, data);
    },
  });
  const context = sessionContext(sessionID);
  return {
    sessionID,
    role,
    refused,
    written,
    switched: fixture.handlers.get("session_switch")?.({ reason: "resume" }, context),
    claim: () => claimEnvoyRole(sessionID, role, context),
    runtimeReady: async () => {
      ready = true;
      await fixture.handlers.get("session_start")?.({}, context);
    },
  };
}

describe("envoy OMP extension", () => {
  test("a role claim made before the extensions' runtime is ready lands once it is, and its entries are written once", async () => {
    const session = await loadedSession("role-claim-before-runtime", () => new Error(NOT_READY));

    const claim = session.claim();
    await until("the session's first record meets the runtime that is not ready", () =>
      session.refused.includes(HOST_RECORD_ENTRY)
    );
    expect(session.refused).toContain("legion-managed-session");
    expect(session.written).toEqual([]);
    expect(natsState.roles.asks).toEqual([]);

    await session.runtimeReady();
    await claim;
    await session.switched;
    expect(natsState.roles.holders.get(session.role)).toBe(session.sessionID);
    await session.runtimeReady();

    expect(session.written).toEqual([
      { customType: "legion-managed-session", data: { session_id: session.sessionID } },
      {
        customType: "envoy-role-claim",
        data: {
          role: session.role,
          session_id: session.sessionID,
          client_instance_id: ANY_CLIENT_INSTANCE,
        },
      },
    ]);
  });

  test("a role claim still fails when its entry cannot be written for any other reason", async () => {
    const session = await loadedSession("role-claim-entry-refused", (customType) =>
      customType === HOST_RECORD_ENTRY ? undefined : new Error("the session file is read-only")
    );
    await session.switched;

    await expect(session.claim()).rejects.toThrow("the session file is read-only");
    expect(natsState.roles.asks).toEqual([]);
  });
});
