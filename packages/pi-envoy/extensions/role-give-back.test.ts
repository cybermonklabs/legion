import { describe, expect, spyOn, test } from "bun:test";
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  rowShutdown,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  busOutageAnswer,
  currentRow,
  inRow,
  natsState,
  response,
  responseWithRegistration,
  rowScope,
  standInFetch,
} from "../test/listener-stand-in";

useExtensionHarness();

describe("envoy OMP extension", () => {
  test(
    "claiming another spelling of the held role leaves the claim held",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?role-alias");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const context = sessionContext();
      await fixture.handlers.get("session_start")?.({}, context);
      const set = fixture.tools.find((tool) => tool.name === "envoy_role_set");
      const get = fixture.tools.find((tool) => tool.name === "envoy_role_get");
      if (set === undefined || get === undefined) throw new Error("role tools were not registered");

      for (const role of ["alpha", "_.alpha", "alpha"]) {
        const result = await set.execute("", { role });
        expect(result.isError).toBeFalsy();
        expect(result.content[0]?.text).toContain(`Now holding role: ${role}`);
        for (const spelling of ["alpha", "_.alpha"]) {
          const lookup = await get.execute("", { role: spelling });
          expect(lookup.details).toMatchObject({ holder: "ses_omp" });
        }
        await subscribeLegionNotice("ses_omp", "notifications.slack.T1.C1.mention", context, role);
      }
      const refused = await set.execute("", { role: "PRIV.alpha" });
      expect(refused.isError).toBe(true);
      await claimEnvoyRole("ses_omp", "PRIV.alpha", context);
      const other = await get.execute("", { role: "PRIV.alpha" });
      expect(other.details).toMatchObject({ holder: "ses_omp" });
      expect(natsState.roles.holders.has("alpha")).toBe(false);
    })
  );

  test(
    "a role lookup that the listener fails is sent again after 125 to 250 ms",
    inRow(async () => {
      let lookups = 0;
      globalThis.fetch = async (input, init) => {
        const url = new URL(input.toString());
        if (url.pathname !== "/v1/roles/alpha") return responseWithRegistration(input, init, []);
        lookups += 1;
        return lookups % 2 === 1
          ? busOutageAnswer(500)
          : response({ role: "alpha", holder: "ses_omp", state: "live", last_seen: 1 });
      };
      const draw = spyOn(Math, "random");
      rowShutdown(() => draw.mockRestore());
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?role-lookup-retry-delay"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, sessionContext());
      const get = fixture.tools.find((tool) => tool.name === "envoy_role_get");
      if (get === undefined) throw new Error("role getter was not registered");
      const realSetTimeout = globalThis.setTimeout;
      const waits: (number | undefined)[] = [];
      globalThis.setTimeout = ((run: () => void, ms?: number, ...args: unknown[]) => {
        if (rowScope.getStore() !== currentRow) return realSetTimeout(run, ms, ...args);
        waits.push(ms);
        return realSetTimeout(run, 0, ...args);
      }) as unknown as typeof setTimeout;

      for (const drawn of [0, 1]) {
        draw.mockReturnValue(drawn);
        const found = await get.execute("", { role: "alpha" });
        expect(found.details).toMatchObject({ holder: "ses_omp" });
      }
      expect({ lookups, waits }).toEqual({ lookups: 4, waits: [125, 250] });
    })
  );
});
