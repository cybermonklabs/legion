// The rows on how a session gives back a role: the warning when a role's notice subjects are not
// taken out of the registry, and the release of the role claim at `session_shutdown`. They have a
// file of their own, which holds the rows of this subject and stays under 1,000 lines. Their
// `describe` is "envoy OMP extension", the one `envoy.test.ts` uses, so a row's full name is the
// same in every file. Both files share one harness (`../test/extension-harness`).
import { describe, expect, test } from "bun:test";
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { settled } from "@legion/test-fixtures/wait";
import type { EnvoyModule } from "../test/envoy-module";
import {
  ANY_CLIENT_INSTANCE,
  createPi,
  rowLogSink,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  busOutageAnswer,
  inRow,
  response,
  responseWithRegistration,
} from "../test/listener-stand-in";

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
          // Load after the harness reset, with a fresh module singleton for this case.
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

  // A clean stop gives back the role claim this process holds before it deletes the session's
  // record, so the session's next process claims the role at once rather than being refused it
  // for the stopped process's live window. The release names this process, so the listener frees
  // only the claim this process made. The SIGTERM rows, in which Oh My Pi's RPC mode emits no
  // `session_shutdown`, are `stopping-session.test.ts`.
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
      // The DELETE names the same process the release does.
      const instance = new URLSearchParams(deletions[0]).get("client_instance_id");
      expect(instance).toEqual(ANY_CLIENT_INSTANCE);
      expect(releases).toEqual([
        {
          session_id: "ses_shutdown",
          topics: ["notifications.role.reviewer"],
          client_instance_id: instance,
        },
      ]);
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
      // Each row needs a fresh extension instance after the harness resets its host state.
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
        // Load after the harness reset, with a fresh module singleton for this holder.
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
