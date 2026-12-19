// The live view's replay answer (`pumpAgentStreamControl`) through a real nats-server, on the
// session's own connection authenticated as a session user holding the grant the NATS auth
// service gives a session (`sessionGrantConfig`, `natsgrant.Session` itself): publish its replies
// under `_INBOX.*.<session id>.>` alone. The scenario is the one claude-envoy's row runs too
// (`runReplayGrantScenario`): a replay asked on a reply subject naming the session is answered;
// one asked on nats.go's own request inbox is refused by the
// server and reaches nobody; the session then answers on its own prefix again. This row keeps the
// extension's own boot, connection and shutdown, on the harness `envoy.test.ts` boots its rows on
// (`../test/extension-harness`).
// Docker-backed: //packages/pi-envoy:bun_test_reply_grant runs this file with LEGION_E2E=1, on the
// NATS image that target loads into the test Docker (requires-docker), in ci.yaml's test-x86_64
// leg. It is apart from `envoy.test.ts` so that bun_test, which runs that file, starts no container.
import { afterAll, beforeAll, describe, test } from "bun:test";
import { natsConnectionOptions } from "@legion/envoy-client/nats-connection";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServerWithConfig,
  sessionGrantConfig,
  useNatsServerDirectory,
} from "@legion/envoy-client/test/nats-server";
import { runReplayGrantScenario } from "@legion/envoy-client/test/replay-grant-scenario";
import { nkeys, connect as realConnect } from "nats";
import type { EnvoyModule } from "../test/envoy-module";
import { createPi, sessionContext, useExtensionHarness } from "../test/extension-harness";
import { natsState, responseWithRegistration } from "../test/listener-stand-in";

// The NATS stand-in, the host mocks and the reset every row starts and ends with.
useExtensionHarness();

const replyGrantServerDirectory = useNatsServerDirectory();

describe.skipIf(process.env.LEGION_E2E !== "1")(
  "the replay answer under a session's own NATS grant",
  () => {
    const SESSION = "ses_reply_grant";
    const sessionUser = nkeys.createUser();
    const requesterUser = nkeys.createUser();
    const server = natsServerWithConfig(
      replyGrantServerDirectory,
      sessionGrantConfig({
        sessionID: SESSION,
        sessionKey: sessionUser.getPublicKey(),
        requesterKey: requesterUser.getPublicKey(),
      })
    );

    beforeAll(() => server.start(natsHookDeadline(NATS_START_HOOK_MS)), NATS_START_HOOK_MS);
    afterAll(() => server.stop(natsHookDeadline(NATS_STOP_HOOK_MS)), NATS_STOP_HOOK_MS);

    test("answers a replay asked on its own reply prefix, and nothing on nats.go's request inbox", async () => {
      const decoder = new TextDecoder();
      const originalSeed = process.env.NATS_NKEY_SEED;
      process.env.ENVOY_NATS_URL = server.url;
      process.env.NATS_NKEY_SEED = decoder.decode(sessionUser.getSeed());
      globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) =>
        responseWithRegistration(input, init, [])) as typeof fetch;
      natsState.realConnect = true;
      const requester = await realConnect({
        ...natsConnectionOptions({
          servers: [server.url],
          name: "pi-envoy-reply-grant-requester",
          credential: {
            kind: "seed",
            seed: {
              value: decoder.decode(requesterUser.getSeed()),
              source: "the row's requester user",
            },
          },
        }),
        reconnect: false,
      });
      // A module instance of its own, as every row of the extension's files takes one: the
      // extension keeps its session's state, so a static import would share it with other rows.
      const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?reply-grant");
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const context = sessionContext(SESSION);
      try {
        await fixture.handlers.get("session_start")?.({}, context);
        await runReplayGrantScenario({ requester, server, sessionID: SESSION });
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
        await requester.close();
        if (originalSeed === undefined) delete process.env.NATS_NKEY_SEED;
        else process.env.NATS_NKEY_SEED = originalSeed;
      }
    }, 60_000);
  }
);
