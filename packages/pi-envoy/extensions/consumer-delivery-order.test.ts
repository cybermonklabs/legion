// The extension's consumer-delivery rows on strict order: a frame the host refuses holds every
// frame after it, a frame refused until the bound is undeliverable and its sender is answered,
// also by the session's next process, and the work the host runs after it placed a frame is posted
// again rather than sending the frame back to the stream. They are apart from
// `consumer-delivery.test.ts` so that each file stays under 1,000 lines, and share its `describe`
// "consumer delivery", its boot (`../test/consumer-delivery-session`) and the clock rules its
// header gives: a row that reads a held frame's replies whole relays on the test's clock
// (`onPassClock`), and waits with `wait` for work that reads the session's envoy.json files.
import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { until } from "@legion/test-fixtures/wait";
import { COMMAND_RECEIPT_ENTRY } from "../src/dispatch-command-receipts";
import { AGENT, bootConsumer, peer, SESSION, STREAM } from "../test/consumer-delivery-session";
import {
  onPassClock,
  rowProbe,
  targetedDispatchEnvelope,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow, response } from "../test/listener-stand-in";

useExtensionHarness();

describe("consumer delivery", () => {
  // Past the bound, a deferred request is undeliverable like any refused frame, and the host
  // answers its attempt with an error, so Dispatch records the attempt failed and its person
  // reads that; the frame after it goes to the host then. The start turn is marked sent a second
  // after the request arrives, so the controller still defers the request at its last hand-off, 30
  // s after its first refusal (`STARTUP_TURN_CAP_MS` from the send); the card wake's own hold of a
  // sent mark is shortened to 1 ms (`ENVOY_STARTUP_TURN_CAP_MS`), so the cards written after the
  // bound - the frame after it, and the notice of the undeliverable one - are held by no start
  // mark. A mark still unsent then would hold those cards and poll for the mark each second, which
  // this harness runs at once.
  test(
    "a person's request a controller holds back past the bound is undeliverable, and its attempt gets an error reply",
    inRow(async () => {
      const message = "11111111-1111-4111-8111-111111111111";
      // The extension reads the cap as it is made, so the variable is set for the boot alone.
      const session = await (async () => {
        const cap = process.env.ENVOY_STARTUP_TURN_CAP_MS;
        process.env.ENVOY_STARTUP_TURN_CAP_MS = "1";
        try {
          return await bootConsumer("consumer-refusal-startup-bound", {
            dispatch: (url) =>
              url.pathname.endsWith(`/messages/${message}`)
                ? response({
                    message: {
                      id: message,
                      body: "Delivery aside refusal-startup-bound",
                      author: { kind: "user", id: "alice" },
                      deleted_at: null,
                      deliveries: [{ session_id: SESSION, attempt: 1, delivery: "aside" }],
                    },
                    replies: [],
                  })
                : undefined,
          });
        } finally {
          if (cap === undefined) delete process.env.ENVOY_STARTUP_TURN_CAP_MS;
          else process.env.ENVOY_STARTUP_TURN_CAP_MS = cap;
        }
      })();
      const plugin = envoyPluginInterface();
      plugin.roleClaim.controllerProcess = true;
      const envelope = targetedDispatchEnvelope("aside", "refusal-startup-bound");
      // The answers to undeliverable frames' senders the session file owed, entry by entry, as the
      // state entries that carry them write them.
      const owedStates = () =>
        session.fixture.entries
          .filter((entry) => entry.customType === "envoy-consumer-state")
          .map((entry) => entry.data as Record<string, unknown>)
          .filter((state) => "owed" in state)
          .map((state) => state.owed);
      await onPassClock(async (clock) => {
        plugin.startupTurn = { session: SESSION, sentAt: clock.now() + 1_000 };
        const deferred = session.relay(1, envelope);
        const next = session.relay(2, peer("after-bound"));
        // Refused at 0, 1, 3, 7, 15 and 30 s: the last wait is cut to the 15 s left to the bound,
        // and the refusal at the bound makes the request undeliverable.
        for (const [wait, refusals] of [
          [0, 1],
          [1_000, 2],
          [2_000, 3],
          [4_000, 4],
          [8_000, 5],
          [15_000, 6],
        ] as const) {
          await clock.advance(wait);
          await clock.wait(
            `refusal ${refusals}`,
            () =>
              session.replies(deferred).filter((word) => word === "refused:startup_deferral")
                .length === refusals
          );
        }
        await clock.wait("the next frame's done", () => session.replies(next).includes("done"));
        await clock.wait("the attempt's error reply", () => session.dispatchReplies.length === 1);
        await clock.wait("the answer no longer owed", () => owedStates().length === 2);

        expect(session.replies(deferred)).toEqual([
          "received",
          ...Array.from({ length: 5 }, () => "refused:startup_deferral"),
          // The request is held past the 20 s heartbeat, which goes on while it waits.
          "progress",
          "refused:startup_deferral",
          "refusal:undeliverable:30000:30000:6:startup_deferral",
          "undeliverable",
          "done",
        ]);
        expect(session.replies(next)).toEqual(["received", "progress", "done"]);
        expect(session.dispatchReplies).toEqual([`/api/v1/messages/${message}/reply`]);
        // The session file owed the answer before the frame was answered, and owes nothing once
        // it went.
        expect(owedStates()).toEqual([
          [{ key: `${STREAM}:1`, subject: AGENT, data: envelope }],
          [],
        ]);
      });
      // The session file holds the frame's key, so the session's next process answers a copy of
      // it undeliverable and hands it to nobody.
      await session.stop();
      plugin.startupTurn = undefined;
      const restarted = await bootConsumer("consumer-refusal-startup-bound-restarted", {
        entries: session.entries(),
      });
      const copy = restarted.relay(1, envelope, { delivered: 2 });
      await until(
        "the copy's answer",
        rowProbe(() => restarted.replies(copy).includes("done"))
      );
      expect(restarted.replies(copy)).toEqual(["received", "undeliverable", "done"]);
      expect(restarted.cards("dispatch-refusal-startup-bound")).toEqual([]);
      expect(restarted.dispatchReplies).toEqual([]);
    })
  );

  // The answer to an undeliverable frame's sender is the one word that sender gets, so a session
  // whose process ended before the answer went owes it in its session file, and its next process
  // posts it before any frame comes. Dispatch's own refusal of the reply (the attempt answered or
  // gone) is final, so it ends what is owed as a reply that went does.
  test(
    "a session restarted owing the answer to an undeliverable frame's sender posts it, and then owes nothing",
    inRow(async () => {
      const message = "11111111-1111-4111-8111-111111111111";
      const envelope = targetedDispatchEnvelope("aside", "owed-restart");
      const owing = {
        type: "custom",
        customType: "envoy-consumer-state",
        data: {
          session_id: SESSION,
          resume: { stream_id: STREAM, seq: 1 },
          follows: {},
          undeliverable: [`${STREAM}:1`],
          owed: [{ key: `${STREAM}:1`, subject: AGENT, data: envelope }],
        },
      };
      const rows = [
        { name: "consumer-owed-restart", reply: () => undefined },
        {
          name: "consumer-owed-restart-refused",
          reply: () =>
            Response.json(
              { code: "INVALID_REPLY", error: "the attempt is answered already" },
              { status: 400 }
            ),
        },
      ];
      for (const { name, reply } of rows) {
        const session = await bootConsumer(name, { entries: [owing], reply });
        const owedStates = () =>
          session.fixture.entries
            .filter((entry) => entry.customType === "envoy-consumer-state")
            .map((entry) => entry.data as Record<string, unknown>)
            .filter((state) => "owed" in state)
            .map((state) => state.owed);
        await until(
          `the owed answer of ${name}`,
          rowProbe(() => session.dispatchReplies.length === 1 && owedStates().length === 1)
        );

        expect(session.dispatchReplies).toEqual([`/api/v1/messages/${message}/reply`]);
        expect(owedStates()).toEqual([[]]);
        await session.stop();
      }
    })
  );

  // While the host refuses frame N, it is handed no later frame of the session: the relay client
  // holds N+1 and gives N to the host again, and the host releases a frame only once it placed it,
  // at the end of its handoff, so N+1's handoff never waits behind N's to run when N's fails.
  test(
    "places nothing after a refused frame: the handoff of N fails after N+1 arrived, and N+1 is written only after N",
    inRow(async () => {
      let refusing = true;
      const session = await bootConsumer("consumer-hold-refused", {
        refuseCard: (message) => refusing && message.details?.event_id === "evt-held-n",
      });
      await onPassClock(async (clock) => {
        const n = session.relay(1, peer("held-n"));
        const next = session.relay(2, peer("held-next"));
        await clock.hold("N's refusal", () => session.replies(n).includes("refused:busy"));
        expect(session.replies(next)).toEqual(["received"]);
        expect(session.events.filter((event) => event.endsWith(" evt-held-next"))).toEqual([]);

        refusing = false;
        await clock.advance(1_000);
        await clock.hold("N+1's done", () => session.replies(next).includes("done"));

        // The frames' own cards, in the order the host wrote them; the wake's nudge after each
        // card is no frame.
        expect(session.events.filter((event) => event.startsWith("written evt-"))).toEqual([
          "written evt-held-n",
          "written evt-held-next",
        ]);
        expect(session.replies(n)).toEqual([
          "received",
          "refused:busy",
          "refusal:taken:1000:0:1:busy",
          "done",
        ]);
        expect(session.replies(next)).toEqual(["received", "done"]);
      });
    })
  );

  // Work the host runs after it placed a frame - a command's answer, a moved side question's
  // refusal - answers no `nak` when Dispatch does not take its post: the frame after it went to
  // the host already, and the server would send this one again after it. The post is made again
  // on the listener's retry steps while the relay stays open, with the frame held and its
  // progress going. Dispatch refuses the first five posts (a definitive answer, which the client
  // does not ask again itself): posted at 0, 1, 3, 7 and 15 s, taken at 31 s, past the 20 s
  // heartbeat. The posts first read the session's envoy.json files from disk, so the row waits
  // for each with `wait`.
  const refusedPosts = (_url: URL, count: number) =>
    count <= 5
      ? Response.json(
          { code: "INVALID_REPLY", error: "Dispatch did not store it" },
          { status: 400 }
        )
      : undefined;
  const postsAgain = [
    [1_000, 2],
    [2_000, 3],
    [4_000, 4],
    [8_000, 5],
    [16_000, 6],
  ] as const;

  test(
    "work after placement: a command's answer Dispatch refuses is posted again on the relay's steps, with progress and no nak, while the frames after it go on",
    inRow(async () => {
      const messageID = "44444444-4444-4444-8444-444444444444";
      const person = { id: "alice", kind: "user" };
      // A person's direct Send from the Agents page, whose attempt this session refused before
      // the command ran: its stored receipt says so, and the frame is answered from it.
      const send = JSON.stringify({
        dedupe_key: "command-answer-again",
        event_id: "dispatch-command-answer-again",
        issued_at: 1,
        payload: JSON.stringify({
          event: {
            actor: person,
            issue_key: null,
            payload: {
              author: person,
              body: "/compact",
              created_at: "2026-09-30T00:00:00Z",
              deliveries: [],
              id: messageID,
              in_reply_to: null,
              issue_key: null,
              target: `session:${SESSION}`,
            },
            type: "message.created",
          },
          delivery: { attempt: 1, mode: "steer" },
        }),
        payload_summary: "/compact",
        source: "dispatch",
        source_event_id: "1",
        topic: AGENT,
        trace_id: "command-answer-again",
      });
      const session = await bootConsumer("consumer-command-answer-again", {
        entries: [
          {
            type: "custom",
            customType: COMMAND_RECEIPT_ENTRY,
            data: {
              session_id: SESSION,
              message_id: messageID,
              attempt: 1,
              state: "refuse",
              command_outcome: "not_sent",
            },
          },
        ],
        reply: refusedPosts,
      });
      await onPassClock(async (clock) => {
        const command = session.relay(1, send);
        await clock.wait("the first answer", () => session.dispatchReplies.length === 1);
        const next = session.relay(2, peer("after-command"));
        await clock.hold("the next frame's done", () => session.replies(next).includes("done"));
        for (const [wait, posts] of postsAgain) {
          await clock.advance(wait);
          await clock.wait(`answer ${posts}`, () => session.dispatchReplies.length === posts);
        }
        await clock.wait("the command's done", () => session.replies(command).includes("done"));

        expect(session.replies(command)).toEqual(["received", "progress", "done"]);
        expect(session.replies(next)).toEqual(["received", "done"]);

        // A copy of the command's frame after the later frame was placed reaches no host and
        // posts no answer again. The session's ledger holds the command it took, so the copy is
        // answered done: `undeliverable` would tell a sender a message was lost that was taken.
        const copy = session.relay(1, send, { delivered: 2 });
        await clock.hold("the copy's answer", () => session.replies(copy).includes("done"));
        expect(session.replies(copy)).toEqual(["received", "done"]);
        expect(session.dispatchReplies).toHaveLength(6);
      });
    })
  );

  test(
    "work after placement: a moved side question's refusal Dispatch refuses is posted again on the relay's steps, with progress and no nak, and a copy after a later frame is undeliverable",
    inRow(async () => {
      const session = await bootConsumer("consumer-moved-btw-again", { reply: refusedPosts });
      // The side question's relay closed before Dispatch had its refusal: its receipt is pending.
      const receipt = join(
        sessionDirectory(process.env, SESSION),
        "moved-btw",
        createHash("sha256").update("event:dispatch-moved-btw-again").digest("hex")
      );
      mkdirSync(dirname(receipt), { recursive: true });
      writeFileSync(receipt, "pending");
      await onPassClock(async (clock) => {
        const btw = session.relay(1, targetedDispatchEnvelope("btw", "moved-btw-again"));
        await clock.wait("the first post", () => session.dispatchReplies.length === 1);
        const next = session.relay(2, peer("after-moved-btw"));
        await clock.hold("the next frame's done", () => session.replies(next).includes("done"));
        for (const [wait, posts] of postsAgain) {
          await clock.advance(wait);
          await clock.wait(`post ${posts}`, () => session.dispatchReplies.length === posts);
        }
        await clock.wait("the side question's done", () => session.replies(btw).includes("done"));

        expect(session.replies(btw)).toEqual(["received", "progress", "done"]);
        expect(session.replies(next)).toEqual(["received", "done"]);

        // No ledger of this session holds a moved side question, so its copy after the later
        // frame was placed is undeliverable, and reaches no host.
        const copy = session.relay(1, targetedDispatchEnvelope("btw", "moved-btw-again"), {
          delivered: 2,
        });
        await clock.hold("the copy's answer", () => session.replies(copy).includes("done"));
        expect(session.replies(copy)).toEqual(["received", "undeliverable", "done"]);
        expect(session.dispatchReplies).toHaveLength(6);
      });
    })
  );
});
