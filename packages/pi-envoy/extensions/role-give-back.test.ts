import { describe, expect, spyOn, test } from "bun:test";
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { settled, until } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  ANY_CLIENT_INSTANCE,
  createPi,
  rowLogSink,
  rowShutdown,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  busOutageAnswer,
  claimGranted,
  currentRow,
  inRow,
  response,
  responseWithRegistration,
  rowScope,
} from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

describe("envoy OMP extension", () => {
  for (const [name, answer, uncertain] of [
    ["bus outage", () => busOutageAnswer(503), true],
    ["server error", () => busOutageAnswer(500), false],
    [
      "network failure",
      (): Response => {
        throw new TypeError("fetch failed");
      },
      false,
    ],
  ] as const) {
    test(
      `warns after failing to remove a role's notice subject: ${name}`,
      inRow(async () => {
        const sessionID = "ses_notice";
        const role = "notice-owner";
        const lane = "notifications.slack.T01.C42.mention";
        let removalAttempts = 0;
        globalThis.fetch = async (input, init) => {
          const path = new URL(input.toString()).pathname;
          const body = JSON.parse(init?.body?.toString() ?? "{}");
          if (path === "/v1/roles/set") {
            const topics = [`notifications.role.${body.role}`];
            return response({ session_id: sessionID, machine_id: "test", dir: "/tmp", topics });
          }
          if (path === "/v1/interests/unsubscribe") {
            if (!body.topics.includes(lane)) return response({});
            removalAttempts += 1;
            return answer();
          }
          return responseWithRegistration(input, init, {});
        };
        const warning = Promise.withResolvers<{ message: string; context?: unknown }>();
        const stopSink = rowLogSink((entry) => {
          if (entry.level === "warn" && entry.message.includes("notice subjects")) {
            warning.resolve(entry);
          }
        });
        try {
          const { default: envoyExtension }: EnvoyModule = await import(
            `./envoy.ts?notice-removal-${encodeURIComponent(name)}`
          );
          const fixture = createPi();
          await envoyExtension(fixture.pi);
          const context = sessionContext(sessionID);
          await fixture.handlers.get("session_start")?.({}, context);
          await claimEnvoyRole(sessionID, role, context);
          await subscribeLegionNotice(sessionID, lane, context, role);
          await claimEnvoyRole(sessionID, "notice-other", context);

          const logged = await settled("the role notice removal warning", warning.promise);
          expect(removalAttempts).toBeGreaterThan(0);
          expect(logged.context).toMatchObject({
            sessionID,
            topics: expect.arrayContaining([lane]),
          });
          if (uncertain) {
            expect(logged.message).toContain("message bus did not answer");
            expect(logged.message).toContain("next registration");
          } else {
            expect(logged.message).toContain("not taken out of the registry");
          }
        } finally {
          stopSink();
        }
      })
    );
  }

  test(
    "session_shutdown gives back the role this process holds before it deletes the session's record",
    inRow(async () => {
      const requests: string[] = [];
      const releases: unknown[] = [];
      const deletions: string[] = [];
      globalThis.fetch = async (input, init) => {
        const url = new URL(input.toString());
        const body = init?.body === undefined ? undefined : JSON.parse(init.body.toString());
        requests.push(`${init?.method ?? "GET"} ${url.pathname}`);
        if (url.pathname === "/v1/interests/unsubscribe") releases.push(body);
        if (url.pathname === "/v1/sessions/ses_shutdown") deletions.push(url.search);
        if (url.pathname === "/v1/roles/set") {
          return response({
            session_id: "ses_shutdown",
            machine_id: "test",
            dir: "/tmp",
            topics: ["notifications.role.reviewer"],
          });
        }
        return responseWithRegistration(input, init, {});
      };
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?shutdown-gives-back-role"
      );
      const fixture = createPi();

      await envoyExtension(fixture.pi);
      const context = sessionContext("ses_shutdown");
      await fixture.handlers.get("session_start")?.({}, context);
      const claimed = await fixture.tools
        .find((tool) => tool.name === "envoy_role_set")
        ?.execute("", { role: "reviewer" }, undefined, undefined, context);
      expect(claimed?.isError).toBeUndefined();
      requests.length = 0;
      await fixture.handlers.get("session_shutdown")?.({}, context);

      expect(requests).toEqual([
        "POST /v1/interests/unsubscribe",
        "DELETE /v1/sessions/ses_shutdown",
      ]);
      const instance = new URLSearchParams(deletions[0]).get("client_instance_id");
      expect(instance).toEqual(ANY_CLIENT_INSTANCE);
      expect(releases).toEqual([
        {
          session_id: "ses_shutdown",
          topics: ["notifications.role.reviewer"],
          client_instance_id: instance,
          interest_order: expect.any(Number),
        },
      ]);
    })
  );

  test(
    "a role move whose hand-back of the old role the listener refuses as superseded says the old role was not released, the next heartbeat sends no hand-back of it, and the stop names it",
    inRow(async () => {
      const alpha = "notifications.role.alpha";
      const handBacks: (readonly string[])[] = [];
      let registrations = 0;
      let refusing = true;
      globalThis.fetch = async (input, init) => {
        const path = new URL(input.toString()).pathname;
        const body = init?.body === undefined ? {} : JSON.parse(init.body.toString());
        if (path === "/v1/roles/set") return claimGranted("ses_move", String(body.role));
        if (path === "/v1/interests/subscribe") registrations += 1;
        if (path === "/v1/interests/unsubscribe") {
          handBacks.push(body.topics);
          if (refusing && body.topics.includes(alpha)) {
            refusing = false;
            return Response.json(
              {
                error: "envoy: this session's interest record stores a newer interest order",
                reason: "interest_order_superseded",
              },
              { status: 409 }
            );
          }
          return response({});
        }
        return responseWithRegistration(input, init, {});
      };
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?superseded-role-move"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const heartbeats: (() => void)[] = [];
      const context: SessionContext = {
        ...sessionContext("ses_move"),
        setInterval: (callback) => heartbeats.push(callback),
      };
      await fixture.handlers.get("session_start")?.({}, context);
      const set = fixture.tools.find((tool) => tool.name === "envoy_role_set");
      if (set === undefined) throw new Error("envoy_role_set was not registered");
      await set.execute("", { role: "alpha" }, undefined, undefined, context);
      const moved = await set.execute("", { role: "beta" }, undefined, undefined, context);
      const beat = heartbeats[0];
      if (beat === undefined) throw new Error("the heartbeat was not scheduled");
      const before = registrations;
      beat();
      await until("the heartbeat's registration", () => registrations > before);
      await settle();
      const alphaBeforeStop = handBacks.filter((topics) => topics.includes(alpha)).length;
      const beforeStop = handBacks.length;
      await fixture.handlers.get("session_shutdown")?.({}, context);
      const text = moved.content[0]?.text ?? "";

      expect({
        saysReleased: text.includes("released role alpha"),
        namesTheRefusal: text.includes("alpha") && text.includes("refused"),
        alphaBeforeStop,
        stopNamesAlpha: handBacks.slice(beforeStop).some((topics) => topics.includes(alpha)),
      }).toEqual({
        saysReleased: false,
        namesTheRefusal: true,
        alphaBeforeStop: 1,
        stopNamesAlpha: true,
      });
    })
  );
  test(
    "claiming another spelling of the held role leaves the claim held",
    inRow(async () => {
      const claims = new Map<string, string>();
      const key = (role: string): string => (role === "_.alpha" ? "alpha" : role);
      globalThis.fetch = async (input, init) => {
        const url = new URL(input.toString());
        const body = JSON.parse(init?.body?.toString() ?? "{}") as {
          role?: string;
          session_id?: string;
          topics?: string[];
        };
        if (url.pathname === "/v1/roles/set") {
          const role = body.role ?? "";
          const session = body.session_id ?? "";
          claims.set(key(role), session);
          return response({ session_id: session, machine_id: "test", dir: "/tmp", topics: [] });
        }
        if (url.pathname === "/v1/interests/unsubscribe") {
          for (const topic of body.topics ?? []) {
            if (topic.startsWith("notifications.role.")) {
              claims.delete(key(topic.slice("notifications.role.".length)));
            }
          }
          return response({
            session_id: body.session_id,
            machine_id: "test",
            dir: "/tmp",
            topics: [],
          });
        }
        if (url.pathname.startsWith("/v1/roles/")) {
          const role = decodeURIComponent(url.pathname.slice("/v1/roles/".length));
          const holder = claims.get(key(role));
          return holder === undefined
            ? new Response(JSON.stringify({ error: "no holder", role, reason: "unclaimed" }), {
                status: 404,
                headers: { "content-type": "application/json" },
              })
            : response({ role, holder, state: "live", last_seen: 1 });
        }
        return responseWithRegistration(input, init, []);
      };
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
      expect(claims.has("alpha")).toBe(false);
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

  for (const holder of ["ses_omp", "ses_other"]) {
    test(
      `a refused explicit claim names the existing holder ${holder}`,
      inRow(async () => {
        globalThis.fetch = async (input, init) => {
          const url = new URL(input.toString());
          if (url.pathname === "/v1/roles/set") {
            return Response.json(
              { error: "role held by another process", role: "alpha", holder },
              { status: 409 }
            );
          }
          return responseWithRegistration(input, init, []);
        };
        const { default: envoyExtension }: EnvoyModule = await import(
          `./envoy.ts?refused-role-${holder}`
        );
        const fixture = createPi();
        await envoyExtension(fixture.pi);
        await fixture.handlers.get("session_start")?.({}, sessionContext());
        const set = fixture.tools.find((tool) => tool.name === "envoy_role_set");
        if (set === undefined) throw new Error("role setter was not registered");
        const result = await set.execute("", { role: "alpha" });
        expect(result.isError).toBe(true);
        expect(result.content[0]?.text).toContain(holder);
        expect(result.content[0]?.text).not.toContain("Now holding");
      })
    );
  }
});
