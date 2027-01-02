import { describe, expect, test } from "bun:test";
import { claimEnvoyRole } from "@legion/pi-shared/role-claim-bridge";
import type { EnvoyModule } from "../test/envoy-module";
import {
  ANY_CLIENT_INSTANCE,
  createPi,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";
import { response, responseWithRegistration } from "../test/listener-stand-in";

useExtensionHarness();

const NOT_READY =
  "Extension runtime not initialized. Action methods cannot be called during extension loading.";

async function loadedSession(label: string, refusal: () => Error) {
  const sessionID = `ses_${label}`;
  const role = "legion-acme-controller";
  const roleClaims: unknown[] = [];
  globalThis.fetch = async (input, init) => {
    if (new URL(input.toString()).pathname === "/v1/roles/set") {
      roleClaims.push(JSON.parse(init?.body?.toString() ?? "{}"));
      return response({
        session_id: sessionID,
        machine_id: "test",
        dir: "/tmp/envoy-omp-test",
        topics: [`notifications.role.${role}`],
      });
    }
    return responseWithRegistration(input, init, {});
  };
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${label}`);
  const fixture = createPi();
  let ready = false;
  const written: { readonly customType: string; readonly data: unknown }[] = [];
  await envoyExtension({
    ...fixture.pi,
    appendEntry: (customType, data) => {
      if (!ready) throw refusal();
      written.push({ customType, data });
      fixture.pi.appendEntry(customType, data);
    },
  });
  const context = sessionContext(sessionID);
  await fixture.handlers.get("session_switch")?.({ reason: "resume" }, context);
  return {
    sessionID,
    role,
    roleClaims,
    written,
    context,
    claim: () => claimEnvoyRole(sessionID, role, context),
    runtimeReady: async () => {
      ready = true;
      await fixture.handlers.get("session_start")?.({}, context);
    },
  };
}

describe("envoy OMP extension", () => {
  test("a role claim that the listener takes before the extensions' runtime is ready lands, and its entries are written once at session_start", async () => {
    const session = await loadedSession("role-claim-before-runtime", () => new Error(NOT_READY));

    await session.claim();

    expect(session.roleClaims).toEqual([
      {
        session_id: session.sessionID,
        role: session.role,
        client_instance_id: ANY_CLIENT_INSTANCE,
      },
    ]);
    expect(session.written).toEqual([]);

    await session.runtimeReady();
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
    const session = await loadedSession(
      "role-claim-entry-refused",
      () => new Error("the session file is read-only")
    );

    await expect(session.claim()).rejects.toThrow("the session file is read-only");
    expect(session.roleClaims).toEqual([]);
  });
});
