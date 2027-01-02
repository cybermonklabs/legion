import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync, truncateSync, utimesSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { legacyDispatchIssueSubject } from "@legion/contracts";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { logger } from "@oh-my-pi/pi-utils";
import { decode } from "@toon-format/toon";
import { KEPT_CARDS_PER_SESSION } from "../src/card-room";
import { REPLAY_DELIVERED_ENTRY } from "../src/missed-messages";
import { AGENT, bootConsumer, peer, SESSION } from "../test/consumer-delivery-session";
import {
  ledgerSeam,
  onPassClock,
  type PassClock,
  rowLogSink,
  rowProbe,
  sessionContext,
  settle,
  targetedDispatchEnvelope,
  UNRACED_PASS_DEADLINE_MS,
  useExtensionHarness,
  withEnvoyTimings,
} from "../test/extension-harness";
import { inRow, response, rowCheck } from "../test/listener-stand-in";

useExtensionHarness();

describe("consumer delivery", () => {
  // If this test fails because it is brittle, delete it.
  test(
    "a late BTW is shown as a card that starts no turn and asks for no answer, and runs no side turn",
    inRow(async () => {
      let sideTurns = 0;
      const session = await bootConsumer("consumer-late-btw", {
        dispatch: (url) =>
          url.pathname.includes("/messages/")
            ? response({
                message: { body: "Can this ship?", id: "11111111-1111-4111-8111-111111111111" },
                replies: [],
              })
            : undefined,
        runEphemeralTurn: async () => {
          sideTurns += 1;
          return { replyText: "too late" };
        },
      });

      const question = JSON.stringify({
        ...JSON.parse(targetedDispatchEnvelope("btw", "late-btw")),
        expects_reply: "required",
      });
      const inbox = session.relay(9, question, { delivered: 2 });
      await until(
        "the late BTW's done",
        rowProbe(() => session.replies(inbox).includes("done"))
      );

      const cards = session.cards("dispatch-late-btw");
      expect(cards).toHaveLength(1);
      expect(cards[0]?.content).toContain("runs no side turn");
      expect(cards[0]?.content).not.toMatch(/^ *(?:expects_reply|reply_with):/m);
      expect(cards[0]?.options).toEqual({ deliverAs: "steer", triggerTurn: false });
      expect(cards[0]?.details).toMatchObject({ handOver: "inert" });
      expect(session.events.indexOf("written dispatch-late-btw")).toBeLessThan(
        session.events.indexOf(`${inbox} done`)
      );
      expect(sideTurns).toBe(0);
      expect(session.dispatchReplies).toHaveLength(0);
    })
  );

  test(
    "shows no late BTW card when the host left inside the read of its body, and naks the frame",
    inRow(async () => {
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });
      const move: { fire?: () => Promise<void> } = {};
      let moved = false;
      try {
        const session = await bootConsumer("consumer-late-btw-moved", {
          dispatch: async (url) => {
            if (!url.pathname.includes("/messages/")) return undefined;
            if (!moved) {
              moved = true;
              await move.fire?.();
            }
            return response({
              message: { body: "Can this ship?", id: "11111111-1111-4111-8111-111111111111" },
              replies: [],
            });
          },
        });
        move.fire = async () => {
          await session.fixture.handlers.get("session_switch")?.(
            { reason: "new" },
            {
              ...sessionContext("ses_after_btw"),
              hasPendingMessages: () => false,
              isIdle: () => true,
            }
          );
        };

        await onPassClock(async (clock) => {
          const inbox = session.relay(
            9,
            targetedDispatchEnvelope("btw", "late-btw-moved", { bodyTruncated: true }),
            { delivered: 2 }
          );
          await clock.wait("the late BTW's nak", () => session.replies(inbox).includes("nak"));

          expect(moved).toBe(true);
          expect(session.cards("dispatch-late-btw-moved")).toHaveLength(0);
          expect(warnings).toContain(
            "envoy: a card was not shown here; the session it names is closed"
          );
          expect(session.replies(inbox)).toEqual([
            "received",
            "refusal:closed:0:0:1:switch",
            "refused:switch",
            "nak",
          ]);
        });
      } finally {
        stopSink();
      }
    })
  );

  test(
    "holds a give-up's notice to the session its frame was relayed to, showing the conversation the host moved to nothing of it",
    inRow(async () => {
      const ownRow = rowCheck();
      const moved = "ses_moved_notice";
      const warnings: logger.LogEvent[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry);
      });
      try {
        const session = await bootConsumer("consumer-notice-addressed", {
          refuseCard: (message) =>
            String(message.details?.event_id ?? "").startsWith("evt-notice-") &&
            !message.content.includes("message not shown"),
        });
        await onPassClock(async (clock) => {
          const givenUp = async (seq: number, label: string): Promise<string[]> => {
            let inbox = "";
            for (const delivered of [1, 2, 3]) {
              inbox = session.relay(seq, peer(label), { delivered });
              await clock.hold(
                `the answer to delivery ${delivered} of ${label}`,
                () => session.replies(inbox).length > 1
              );
            }
            return session.replies(inbox);
          };

          expect(await givenUp(9, "notice-shown")).toEqual(["received", "done"]);
          const shown = session.cards("evt-notice-shown");
          expect(shown).toHaveLength(1);
          expect(shown[0]?.content).toContain("notice: message not shown");

          ledgerSeam.beforeFailureNotice = async () => {
            ledgerSeam.beforeFailureNotice = undefined;
            await session.fixture.handlers.get("session_switch")?.(
              { reason: "new" },
              { ...sessionContext(moved), hasPendingMessages: () => false, isIdle: () => true }
            );
          };
          expect(await givenUp(10, "notice-moved")).toEqual([
            "received",
            "refusal:closed:0:0:7:busy+switch",
            "refused:switch",
            "nak",
          ]);

          expect(session.cards("evt-notice-moved")).toHaveLength(0);
          expect(
            session.fixture.deliveries.filter((delivery) =>
              JSON.stringify(delivery).includes("evt-notice-moved")
            )
          ).toEqual([]);
          expect(
            warnings
              .filter(
                (entry) =>
                  entry.message ===
                  "envoy: a card was not shown here; the session it names is closed"
              )
              .map((entry) => entry.context)
          ).toEqual([{ addressed: SESSION, eventID: "evt-notice-moved", open: moved }]);
          expect(session.cards("evt-notice-shown")).toHaveLength(1);
        });
      } finally {
        if (ownRow()) ledgerSeam.beforeFailureNotice = undefined;
        stopSink();
      }
    })
  );

  test(
    "a BTW whose side turn is still running delays neither the next frame's received nor its card",
    inRow(async () => {
      const answering = Promise.withResolvers<{ replyText: string }>();
      let sideTurns = 0;
      const session = await bootConsumer("consumer-btw-off-worker", {
        runEphemeralTurn: () => {
          sideTurns += 1;
          return answering.promise;
        },
      });

      await onPassClock(async (clock) => {
        const btw = session.relay(1, targetedDispatchEnvelope("btw", "btw-running"));
        await clock.hold("the BTW's side turn", () => sideTurns === 1);
        const next = session.relay(2, peer("after-btw"));
        await clock.hold("the next frame's done", () => session.replies(next).includes("done"));

        expect(session.replies(next)).toEqual(["received", "done"]);
        expect(session.cards("evt-after-btw")).toHaveLength(1);
        expect(session.replies(btw)).toEqual(["received"]);

        answering.resolve({ replyText: "the answer" });
        await clock.wait("the BTW's done", () => session.replies(btw).includes("done"));
        expect(session.dispatchReplies).toHaveLength(1);
        expect(session.cards("dispatch-btw-running")).toHaveLength(0);
      });
    })
  );

  test(
    "a card Escape cleared from the queue between received and done is shown once afterwards, and done only after that write",
    inRow(async () => {
      const session = await bootConsumer("consumer-queue-cleared", { turn: "streaming" });

      await onPassClock(async (clock) => {
        const inbox = session.relay(5, peer("cleared"));
        const handed = () => session.cards("evt-cleared").length > 0;
        await clock.hold("the frame's card, handed to the streaming turn", handed);
        expect(session.replies(inbox)).toEqual(["received"]);

        await clock.run("the interrupt", session.interrupt());
        expect(session.replies(inbox)).toEqual(["received"]);
        const naming = session
          .entries()
          .map((entry) => JSON.stringify(entry))
          .filter((entry) => entry.includes("evt-cleared"));
        expect(naming.filter((entry) => !entry.includes('"kind":"hand-over"'))).toEqual([]);

        await session.tick(clock);
        await clock.hold("the frame's done", () => session.replies(inbox).includes("done"));

        expect(session.events.filter((event) => event === "written evt-cleared")).toHaveLength(1);
        expect(session.events.indexOf("written evt-cleared")).toBeLessThan(
          session.events.indexOf(`${inbox} done`)
        );
        expect(session.replies(inbox)).toEqual(["received", "done"]);
        await session.tick(clock);
        expect(session.events.filter((event) => event === "written evt-cleared")).toHaveLength(1);
      });
    })
  );

  describe("relay receipts during a card burst", () => {
    const endOfStub = "the last line of the oversized GitHub event";

    const burst = async (label: string, clock: PassClock) => {
      const stubId = `evt-${label}-stub`;
      let savedAtHandoff: string | undefined;
      const session = await bootConsumer(label, {
        clock,
        turn: "streaming",
        refuseCard: (message) => {
          if (message.details?.event_id !== stubId) return false;
          const { envoy } = decode(message.content) as { envoy: { note?: string } };
          const path = /the whole card is in (.+)\]$/.exec(envoy.note ?? "")?.[1];
          if (path !== undefined) savedAtHandoff = readFileSync(path, "utf8");
          return false;
        },
      });
      const cards = [
        { name: "stub", source: "github", body: `${"a".repeat(70_000)}\n${endOfStub}` },
        { name: "mail-a", source: "agent", body: "b".repeat(65_000) },
        { name: "mail-b", source: "agent", body: "c".repeat(65_000) },
        { name: "waiting-a", source: "github", body: "d".repeat(8_000) },
        { name: "waiting-b", source: "github", body: "e".repeat(8_000) },
        { name: "barrier", source: "agent", body: "last frame in the burst" },
      ].map(({ name, source, body }, n) => {
        const key = `${label}-${name}`;
        const inbox = session.relay(
          n + 1,
          JSON.stringify({
            ...JSON.parse(peer(key)),
            source,
            ...(source === "github" && { source_session: undefined }),
            payload: JSON.stringify(body),
          })
        );
        return { id: `evt-${key}`, inbox };
      });
      const [stub, mailA, mailB, firstWaiting, secondWaiting, barrier] = cards;
      if (!stub || !mailA || !mailB || !firstWaiting || !secondWaiting || !barrier) {
        throw new Error("the receipt fixture requires six frames");
      }
      await clock.hold("the last frame has passed the budget-held cards", () =>
        session.events.includes(`handed ${barrier.id}`)
      );
      expect(session.cards(stub.id)).toHaveLength(1);
      expect(Buffer.byteLength(session.cards(stub.id)[0]?.content ?? "")).toBeLessThanOrEqual(
        2_048
      );
      for (const mail of [mailA, mailB]) {
        expect(Buffer.byteLength(session.cards(mail.id)[0]?.content ?? "")).toBeGreaterThan(65_000);
      }
      const handovers = session
        .entries()
        .map((entry) => JSON.stringify(entry))
        .filter((entry) => entry.includes('"kind":"hand-over"'));
      for (const waiting of [firstWaiting, secondWaiting]) {
        expect(session.cards(waiting.id)).toHaveLength(0);
        expect(handovers.some((entry) => entry.includes(JSON.stringify(waiting.id)))).toBe(true);
      }
      expect(cards.map(({ inbox }) => session.replies(inbox))).toEqual(
        cards.map(() => ["received"])
      );
      expect(session.events.filter((event) => event.startsWith("written "))).toEqual([]);
      return { session, cards, stub, firstWaiting, secondWaiting, savedAtHandoff };
    };

    test(
      "a relay stub's full text exists at handoff while its receipt and the budget-held receipts wait",
      inRow(async () => {
        await onPassClock(async (clock) => {
          const { session, stub, savedAtHandoff } = await burst("receipts-held", clock);
          try {
            expect(savedAtHandoff).toContain(endOfStub);
            expect(session.cards(stub.id)[0]?.content).not.toContain(endOfStub);
          } finally {
            await session.stop();
          }
        });
      })
    );

    test(
      "the relay sends done once for a stub and a deferred card after each card's own write",
      inRow(async () => {
        await onPassClock(async (clock) => {
          const { session, stub, firstWaiting, secondWaiting } = await burst(
            "receipts-written",
            clock
          );
          try {
            await clock.run("writing the host's first batch", session.take());
            await clock.hold("the stub's receipt", () =>
              session.replies(stub.inbox).includes("done")
            );
            await clock.hold("both deferred cards reach the host", () =>
              [firstWaiting, secondWaiting].every(({ id }) =>
                session.events.includes(`handed ${id}`)
              )
            );
            expect(session.replies(stub.inbox)).toEqual(["received", "done"]);
            for (const card of [firstWaiting, secondWaiting]) {
              expect(session.replies(card.inbox)).toEqual(["received"]);
              expect(session.events).not.toContain(`written ${card.id}`);
            }
            await clock.run("writing the deferred batch", session.take());
            await clock.hold("both deferred receipts", () =>
              [firstWaiting, secondWaiting].every(({ inbox }) =>
                session.replies(inbox).includes("done")
              )
            );
            for (const { id, inbox } of [stub, firstWaiting, secondWaiting]) {
              expect(session.replies(inbox)).toEqual(["received", "done"]);
              const phases = [`handed ${id}`, `written ${id}`, `${inbox} done`];
              expect(session.events.filter((event) => phases.includes(event))).toEqual(phases);
            }
          } finally {
            await session.stop();
          }
        });
      })
    );

    test(
      "closing the relay negatively acknowledges unwritten stubs and budget-held cards",
      inRow(async () => {
        await onPassClock(async (clock) => {
          const { session, cards } = await burst("receipts-shutdown", clock);
          await session.stop();
          for (const { id, inbox } of cards) {
            const settlements = session
              .replies(inbox)
              .filter((reply) => reply === "done" || reply === "nak");
            expect(settlements).toEqual(["nak"]);
            expect(session.events).not.toContain(`written ${id}`);
          }
        });
      })
    );
  });

  describe("the relay's whole-card store", () => {
    const scratch = temporaryDirectories("relay-whole-cards");

    async function relaySpill(
      session: {
        relay(sequence: number, raw: string): string;
        replies(inbox: string): readonly string[];
        cards(id: string): readonly { readonly content: string }[];
      },
      clock: PassClock,
      sequence: number,
      label: string,
      source: "agent" | "github"
    ): Promise<{ readonly note: string; readonly content: string }> {
      const id = `evt-${label}`;
      const receipt = session.relay(
        sequence,
        JSON.stringify({
          ...JSON.parse(peer(label)),
          source,
          ...(source === "github" && { source_session: undefined }),
          payload: JSON.stringify(`${"x".repeat(70_000)}\nthe end of ${label}`),
        })
      );
      await clock.hold(`${id} is written and acknowledged`, () =>
        session.replies(receipt).includes("done")
      );
      const content = session.cards(id)[0]?.content;
      if (content === undefined) throw new Error(`the relay did not show ${id}`);
      const { envoy } = decode(content) as { envoy: { note: string } };
      return { note: envoy.note, content };
    }

    function keptPath(note: string): string {
      const path = /the whole card is in (.+)\]$/.exec(note)?.[1];
      if (path === undefined) throw new Error(`no path in the stub note: ${note}`);
      return path;
    }

    test(
      "a relay stub names the full store when its whole card cannot be saved",
      inRow(async () => {
        const restore = captureEnvironment(["TMPDIR"]);
        process.env.TMPDIR = scratch();
        try {
          await onPassClock(async (clock) => {
            const session = await bootConsumer("relay-whole-store-full", { clock });
            try {
              const seed = await relaySpill(session, clock, 1, "store-seed", "github");
              truncateSync(keptPath(seed.note), 256 * 1024 * 1024);
              const stub = await relaySpill(session, clock, 2, "store-failure", "github");
              expect(Buffer.byteLength(stub.content)).toBeLessThanOrEqual(2_048);
              expect(stub.note).toContain(
                "the whole card of event evt-store-failure was not saved because the Envoy card store of this session is full"
              );
            } finally {
              await session.stop();
            }
          });
        } finally {
          restore();
        }
      })
    );

    test(
      "the relay keeps an agent's whole text while pruning GitHub spill files",
      inRow(async () => {
        const restore = captureEnvironment(["TMPDIR"]);
        process.env.TMPDIR = scratch();
        try {
          await onPassClock(async (clock) => {
            const session = await bootConsumer("relay-agent-spill-retention", { clock });
            try {
              const agent = await relaySpill(session, clock, 1, "agent-long-message", "agent");
              expect(Buffer.byteLength(agent.content)).toBeLessThanOrEqual(2_048);
              expect(decode(agent.content)).toMatchObject({ envoy: { from: "ses_peer" } });
              const agentFile = keptPath(agent.note);
              const whole = readFileSync(agentFile, "utf8");
              expect(whole).toContain("the end of agent-long-message");
              const day = 24 * 60 * 60_000;
              const older = new Date(Date.now() - 3 * day);
              utimesSync(agentFile, older, older);
              const directory = dirname(agentFile);
              for (let n = 0; n < KEPT_CARDS_PER_SESSION - 1; n++) {
                const file = join(directory, `github-${n}.txt`);
                const at = new Date(older.getTime() + day + n);
                writeFileSync(file, "an older GitHub event");
                utimesSync(file, at, at);
              }
              const event = await relaySpill(session, clock, 2, "new-github-event", "github");
              expect(existsSync(agentFile)).toBe(true);
              expect(readFileSync(agentFile, "utf8")).toBe(whole);
              expect(existsSync(join(directory, "github-0.txt"))).toBe(false);
              expect(readFileSync(keptPath(event.note), "utf8")).toContain(
                "the end of new-github-event"
              );
            } finally {
              await session.stop();
            }
          });
        } finally {
          restore();
        }
      })
    );
  });

  // If this test fails because it is brittle, delete it.
  test(
    "a message whose payload is nested 9,999 deep is shown as its text in a stub, taken, and logged once with its id",
    inRow(async () => {
      const warnings: { readonly message: string; readonly context?: unknown }[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn")
          warnings.push({ message: entry.message, context: entry.context });
      });
      const session = await bootConsumer("consumer-deep-payload");
      try {
        const nested = `${'{"a":'.repeat(9_999)}1${"}".repeat(9_999)}`;
        await onPassClock(async (clock) => {
          const inbox = session.relay(
            1,
            JSON.stringify({ event_id: "evt-deep", source: "agent", topic: AGENT, payload: nested })
          );
          await clock.hold(
            "the frame's settling answer",
            () => session.replies(inbox).includes("done") || session.replies(inbox).includes("nak")
          );

          expect(session.replies(inbox)).toEqual(["received", "done"]);
          const shown = session.cards("evt-deep");
          expect(shown).toHaveLength(1);
          const stub = String(shown[0]?.content);
          expect(Buffer.byteLength(stub)).toBeLessThanOrEqual(2_048);
          const { envoy } = decode(stub) as {
            envoy: { id: string; topic: string; preview: string; note: string };
          };
          expect(envoy).toMatchObject({
            id: "evt-deep",
            topic: AGENT,
            preview: expect.stringContaining(`\n  message: "{\\"a\\":{\\"a\\":`),
          });
          const kept = /the whole card is in (.+)\]$/.exec(envoy.note)?.[1];
          expect(kept).toBeDefined();
          expect(readFileSync(kept ?? "", "utf8")).toContain(
            `\n  message: ${JSON.stringify(nested)}`
          );
          expect(warnings.filter(({ message }) => message.includes("shown as its text"))).toEqual([
            {
              message:
                "envoy: a message's payload is shown as its text; the card could not lay it out",
              context: {
                event_id: "evt-deep",
                error: "its layout is larger than the 1048576 bytes a card holds",
              },
            },
          ]);
        });
      } finally {
        stopSink();
        await session.stop();
      }
    })
  );

  describe("the time a card reached the session", () => {
    test(
      "a card the host writes hours after its send shows every model request when it was delivered and how long it waited",
      inRow(async () => {
        const session = await bootConsumer("card-age-late", { turn: "streaming" });
        await onPassClock(async (clock) => {
          const sentAt = Date.now() - (5 * 3_600_000 + 30_000);
          const frame = JSON.stringify({ ...JSON.parse(peer("card-age-late")), issued_at: sentAt });

          session.relay(1, frame);
          await clock.hold(
            "the card, handed to the streaming turn",
            () => session.cards("evt-card-age-late").length > 0
          );
          await clock.run("the take", session.take());
          const [card] = session.cards("evt-card-age-late");
          if (card === undefined) throw new Error("the card was not handed");
          const written = {
            role: "custom",
            customType: card.customType,
            content: card.content,
            display: true,
            details: card.details,
            timestamp: sentAt,
          };
          const context = sessionContext(SESSION);
          const contextHandler = session.fixture.handlers.get("context");
          if (contextHandler === undefined) throw new Error("no context handler was registered");
          const first = JSON.stringify(
            await clock.waitOn(
              "the first request",
              contextHandler({ messages: [written] }, context)
            )
          );
          const second = JSON.stringify(
            await clock.waitOn(
              "the second request",
              contextHandler({ messages: [written] }, context)
            )
          );

          expect(first).toMatch(/\\n {2}delivered: \\"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ\\"\\n/);
          expect(first).toContain(
            "waited: \\\"5 h 0 min between at and delivered; delivered is this machine's clock " +
              "and at the sending server's, and at is when it was sent, not the present time\\\""
          );
          expect(second).toBe(first);
          expect(card.content).not.toContain("delivered:");
        });
      })
    );

    // If this test fails because it is brittle, delete it.
    test(
      "a card from a listener whose clock runs hours behind this machine's says so, and states no wait",
      inRow(async () => {
        const behind = 4 * 3_600_000 + 45 * 60_000;
        const session = await bootConsumer("card-age-clocks", {
          turn: "streaming",
          listenerClock: () => Date.now() - behind,
        });
        const sentAt = Date.now() - behind - 1_000;
        const frame = JSON.stringify({ ...JSON.parse(peer("card-age-clocks")), issued_at: sentAt });

        session.relay(1, frame);
        await until(
          "the relayed card",
          rowProbe(() => session.cards("evt-card-age-clocks").length > 0)
        );
        await session.take();
        const [card] = session.cards("evt-card-age-clocks");
        if (card === undefined) throw new Error("the card was not handed");
        const written = {
          role: "custom",
          customType: card.customType,
          content: card.content,
          display: true,
          details: card.details,
          timestamp: Date.now(),
        };
        const contextHandler = session.fixture.handlers.get("context");
        if (contextHandler === undefined) throw new Error("no context handler was registered");
        const request = JSON.stringify(
          await contextHandler({ messages: [written] }, sessionContext(SESSION))
        );

        expect(request).not.toContain("waited:");
        expect(request).toContain(
          "clocks: \\\"this machine's clock runs 4 h 45 min ahead of the Envoy listener's, read from the listener's replies; delivered is this machine's clock and at the sending server's\\\""
        );
      })
    );

    // If this test fails because it is brittle, delete it.
    test(
      "an event in the session the host moved to reads that session's own delivery time",
      inRow(async () => {
        await withEnvoyTimings({ passDeadlineMs: UNRACED_PASS_DEADLINE_MS }, async () => {
          const session = await bootConsumer("card-age-moved", { turn: "streaming" });
          session.relay(1, peer("card-age-moved"));
          await until(
            "the relayed card",
            rowProbe(() => session.cards("evt-card-age-moved").length > 0)
          );
          await session.take();

          const mark = session.fixture.entries.length;
          const movedFile = () => session.fixture.entries.slice(mark);
          const resumed = sessionContext("ses_moved");
          const movedContext = {
            ...resumed,
            sessionManager: {
              ...resumed.sessionManager,
              getBranch: movedFile,
              getEntries: movedFile,
            },
          };
          await session.fixture.handlers.get("session_switch")?.(
            { reason: "resume" },
            movedContext
          );
          await settle();

          const [card] = session.cards("evt-card-age-moved");
          if (card === undefined) throw new Error("the card was not handed");
          const written = {
            role: "custom",
            customType: card.customType,
            content: card.content,
            display: true,
            details: card.details,
            timestamp: 1,
          };
          const contextHandler = session.fixture.handlers.get("context");
          if (contextHandler === undefined) throw new Error("no context handler was registered");
          const movedWithoutRecord =
            JSON.stringify(await contextHandler({ messages: [written] }, movedContext)) ?? "";

          const movedAt = Math.floor((Date.now() - 90_000) / 1_000) * 1_000;
          const movedIso = `${new Date(movedAt).toISOString().slice(0, 19)}Z`;
          const recorded = {
            ...movedContext,
            sessionManager: {
              ...movedContext.sessionManager,
              getBranch: () => [
                ...movedFile(),
                {
                  type: "custom",
                  customType: REPLAY_DELIVERED_ENTRY,
                  data: { event_id: "evt-card-age-moved", at: movedAt },
                },
              ],
            },
          };
          const movedWithRecord = JSON.stringify(
            await contextHandler({ messages: [written] }, recorded)
          );
          const live = JSON.stringify(
            await contextHandler({ messages: [written] }, sessionContext(SESSION))
          );
          const liveAgain = JSON.stringify(
            await contextHandler({ messages: [written] }, sessionContext(SESSION))
          );

          expect(movedWithoutRecord).not.toContain("delivered:");
          expect(movedWithRecord).toContain(`delivered: \\"${movedIso}\\"`);
          expect(live).toMatch(/\\n {2}delivered: \\"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ\\"\\n/);
          expect(live).not.toContain(movedIso);
          expect(liveAgain).toBe(live);
        });
      })
    );

    // If this test fails because it is brittle, delete it.
    test(
      "a card's write records its delivery in the session once",
      inRow(async () => {
        const session = await bootConsumer("card-age-recorded", { turn: "streaming" });
        session.relay(1, peer("card-age-recorded"));
        await until(
          "the relayed card",
          rowProbe(() => session.cards("evt-card-age-recorded").length > 0)
        );
        await session.take();
        const [card] = session.cards("evt-card-age-recorded");
        if (card === undefined) throw new Error("the card was not handed");
        const { customType, content, details } = card;
        const written = {
          role: "custom",
          customType,
          content,
          display: true,
          details,
          timestamp: 1,
        };
        const contextHandler = session.fixture.handlers.get("context");
        if (contextHandler === undefined) throw new Error("no context handler was registered");
        await contextHandler({ messages: [written] }, sessionContext(SESSION));
        await contextHandler({ messages: [written] }, sessionContext(SESSION));

        const recorded = session.fixture.entries.filter(
          (entry) => entry.customType === "envoy-card-delivered"
        );
        expect(recorded.map((entry) => entry.data)).toEqual([
          { event_id: "evt-card-age-recorded", at: expect.any(Number) },
        ]);
      })
    );
  });

  describe("a body an event carried only in part", () => {
    const CUT_COMMENT = "44444444-4444-4444-8444-444444444444";
    const CARRIED = "The first paragraph.";
    const WHOLE = `${CARRIED}\n\nThe second paragraph, past where the event stopped.`;
    const LEFT_OUT = `suggestion; read the comment whole with GET /api/v1/comments/${CUT_COMMENT}`;
    const CUT_TOPIC = legacyDispatchIssueSubject("INFRA-370", ">");
    const CUT_SUBJECT = legacyDispatchIssueSubject("INFRA-370", "comment.created");

    function commentPayload(omitted: boolean): Record<string, unknown> {
      const named = {
        id: CUT_COMMENT,
        issue_key: "INFRA-370",
        author: { kind: "user", id: "alice" },
        created_at: "2026-11-02T00:00:00Z",
      };
      return omitted
        ? { ...named, payload_omitted: true, left_out: LEFT_OUT }
        : {
            ...named,
            artifact_id: null,
            body: CARRIED,
            body_truncated: true,
            anchor: null,
            reply_to: null,
            ask_id: null,
            turn: null,
            resolved: false,
            resolved_by: null,
            resolved_at: null,
            edited_at: null,
            suggestion: null,
            mentions: [],
            deliveries: [],
            artifact_name: "",
          };
    }

    function cutCommentEnvelope(topic: string, omitted: boolean): string {
      return JSON.stringify({
        event_id: "dispatch-cut-1",
        source: "dispatch",
        source_event_id: "1",
        topic,
        dedupe_key: "dispatch-cut-1",
        issued_at: 1,
        payload_summary: "INFRA-370 comment created",
        payload: JSON.stringify({
          id: 1,
          seq: 1,
          issue_key: "INFRA-370",
          type: "comment.created",
          actor: { kind: "user", id: "alice" },
          notify: true,
          quiet: false,
          created_at: "2026-11-02T00:00:00Z",
          payload: commentPayload(omitted),
        }),
        trace_id: "dispatch-cut-1",
      });
    }

    async function cardForCutComment(
      name: string,
      read: (path: string) => Response | undefined,
      omitted = false
    ): Promise<string> {
      const session = await bootConsumer(name);
      await session.follow(CUT_TOPIC);
      await settle();
      const listener = globalThis.fetch;
      globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) =>
        read(new URL(input.toString()).pathname) ?? (await listener(input, init))) as typeof fetch;

      await onPassClock(async (clock) => {
        const inbox = session.relay(1, cutCommentEnvelope(CUT_SUBJECT, omitted), {
          subject: CUT_SUBJECT,
        });
        await clock.wait("the cut comment's done", () => session.replies(inbox).includes("done"));
      });
      const card = session.cards("dispatch-cut-1")[0]?.content;
      if (card === undefined) throw new Error("no card was delivered for the cut comment");
      return card;
    }

    test(
      "a person's Dispatch card bypasses a full relay budget while an agent's Dispatch event waits",
      inRow(async () => {
        const session = await bootConsumer("dispatch-actor-budget", { turn: "streaming" });
        try {
          await session.follow(CUT_TOPIC);
          await settle();
          const makeComment = (
            n: number,
            eventId: string,
            kind: "session" | "user",
            tail: string
          ) => {
            const actor = { kind, id: kind === "user" ? "reader" : "ses_author" };
            const envelope = JSON.parse(cutCommentEnvelope(CUT_SUBJECT, false));
            const event = JSON.parse(envelope.payload);
            return JSON.stringify({
              ...envelope,
              event_id: eventId,
              source_event_id: String(n),
              dedupe_key: eventId,
              payload: JSON.stringify({
                ...event,
                id: n,
                seq: n,
                actor,
                payload: {
                  ...commentPayload(false),
                  author: actor,
                  body: `${"x".repeat(70_000)}\n${tail}`,
                  body_truncated: false,
                },
              }),
            });
          };
          await onPassClock(async (clock) => {
            for (const n of [1, 2]) {
              session.relay(
                n,
                JSON.stringify({
                  ...JSON.parse(peer(`actor-budget-${n}`)),
                  payload: JSON.stringify("b".repeat(65_000)),
                })
              );
            }
            const agent = session.relay(
              3,
              makeComment(3, "dispatch-agent-event", "session", "the agent comment ending"),
              { subject: CUT_SUBJECT }
            );
            session.relay(
              4,
              makeComment(4, "dispatch-person-card", "user", "the person comment ending"),
              { subject: CUT_SUBJECT }
            );
            session.relay(5, peer("actor-budget-last"));
            await clock.hold("the last relay frame to reach the host", () =>
              session.events.includes("handed evt-actor-budget-last")
            );
            expect(session.cards("dispatch-agent-event")).toHaveLength(0);
            const person = session.cards("dispatch-person-card").map(({ content }) => content);
            expect(person).toEqual([expect.stringContaining("the person comment ending")]);
            expect(Buffer.byteLength(person[0] ?? "")).toBeGreaterThan(65_536);
            expect(session.replies(agent)).toEqual(["received"]);
            await clock.run("writing the cards holding the relay budget", session.take());
            await clock.hold("the agent's card to reach the host", () =>
              session.events.includes("handed dispatch-agent-event")
            );
            const stub = session.cards("dispatch-agent-event")[0]?.content ?? "";
            expect(Buffer.byteLength(stub)).toBeLessThanOrEqual(2_048);
            expect(decode(stub)).toMatchObject({ envoy: { id: "dispatch-agent-event" } });
            expect(session.replies(agent)).toEqual(["received"]);
          });
        } finally {
          await session.stop();
        }
      })
    );

    function targetedComment(
      n: number,
      label: string,
      actor: { readonly kind: string; readonly id: string }
    ): string {
      const comment = `22222222-2222-4222-8222-${String(n).padStart(12, "0")}`;
      return JSON.stringify({
        event_id: label,
        source: "dispatch",
        source_event_id: String(n),
        topic: "notifications.agent.ses_delivery",
        dedupe_key: label,
        issued_at: 1,
        payload_summary: `Comment ${label}`,
        trace_id: label,
        payload: JSON.stringify({
          event: {
            id: n,
            seq: n,
            actor,
            issue_key: "CORE-1",
            type: "comment.created",
            payload: {
              artifact_id: null,
              artifact_name: "spec.md",
              artifact_slug: "spec",
              author: actor,
              body: `${"x".repeat(71_000)}\nend of ${label}`,
              created_at: "2026-09-12T00:00:00Z",
              deliveries: [],
              mentions: [],
              id: comment,
              issue_key: "CORE-1",
              project_key: "CORE",
              reply_to: null,
              ask_id: null,
            },
          },
          delivery: {
            attempt: 1,
            mode: "aside",
            comment_id: comment,
            target: "session:ses_delivery",
          },
        }),
      });
    }

    test(
      "targeted Dispatch comments from agents are cut or wait while a targeted person's comment goes whole",
      inRow(async () => {
        const session = await bootConsumer("dispatch-targeted-actor", { turn: "streaming" });
        try {
          const inboxes = [1, 2, 3, 4].map((n) => {
            const kind = n === 4 ? "user" : "session";
            const actor = { kind, id: kind === "user" ? "reader" : "ses_writer" };
            return session.relay(n, targetedComment(n, `dispatch-targeted-${kind}-${n}`, actor));
          });
          await until(
            "every targeted comment's received",
            rowProbe(() => inboxes.every((inbox) => session.replies(inbox).includes("received")))
          );
          await settle();
          const bytesOf = (label: string) =>
            session
              .cards(label)
              .reduce((total, { content }) => total + Buffer.byteLength(content), 0);
          for (const n of [1, 2, 3]) {
            expect(bytesOf(`dispatch-targeted-session-${n}`)).toBeLessThanOrEqual(2_048);
          }
          const person = session.cards("dispatch-targeted-user-4").map(({ content }) => content);
          expect(person).toEqual([expect.stringContaining("end of dispatch-targeted-user-4")]);
          expect(Buffer.byteLength(person[0] ?? "")).toBeGreaterThan(65_536);
        } finally {
          await session.stop();
        }
      })
    );

    test(
      "a Dispatch card whose actor cannot be read goes whole past a full relay budget",
      inRow(async () => {
        const session = await bootConsumer("dispatch-unread-actor", { turn: "streaming" });
        try {
          const inboxes = [1, 2].map((n) =>
            session.relay(
              n,
              JSON.stringify({
                ...JSON.parse(peer(`unread-actor-${n}`)),
                payload: JSON.stringify("b".repeat(65_000)),
              })
            )
          );
          const label = "dispatch-unread-actor";
          inboxes.push(
            session.relay(
              3,
              JSON.stringify({
                event_id: label,
                source: "dispatch",
                source_event_id: "3",
                topic: "notifications.agent.ses_delivery",
                dedupe_key: label,
                issued_at: 1,
                payload_summary: `${"x".repeat(71_000)}\nend of ${label}`,
                trace_id: label,
              })
            )
          );
          await until(
            "every frame's received",
            rowProbe(() => inboxes.every((inbox) => session.replies(inbox).includes("received")))
          );
          await settle();
          const card = session.cards(label).map(({ content }) => content);
          expect(card).toEqual([expect.stringContaining(`end of ${label}`)]);
          expect(Buffer.byteLength(card[0] ?? "")).toBeGreaterThan(65_536);
        } finally {
          await session.stop();
        }
      })
    );

    test(
      "node.changed notices from agents are cut or wait while a person's notice goes whole",
      inRow(async () => {
        const nodeSubject = legacyDispatchIssueSubject("CORE-1", "node.changed");
        const nodeFrame = (n: number, actor: { readonly kind: string; readonly id: string }) => {
          const label = `node-changed-${n}`;
          const nodes = Array.from({ length: 4 }, (_, index) => ({
            address: `dispatch://CORE-1/requirement/11111111-1111-4111-8111-${String(n * 10 + index).padStart(12, "0")}`,
            kind: "requirement",
            text: "界".repeat(7_000),
            act: "proposed",
            state_before: null,
            state_after: "proposed",
            author: actor,
          }));
          return JSON.stringify({
            event_id: label,
            dedupe_key: label,
            topic: nodeSubject,
            source: "dispatch",
            source_event_id: String(n),
            trace_id: label,
            issued_at: 1,
            payload_summary: "spec changed",
            payload: JSON.stringify({
              id: n,
              seq: n,
              issue_key: "CORE-1",
              type: "node.changed",
              actor,
              notify: true,
              created_at: "2026-11-02T00:00:00Z",
              payload: { nodes, by_person: actor.kind === "user" },
            }),
          });
        };
        const session = await bootConsumer("dispatch-node-changed", { turn: "streaming" });
        try {
          await session.follow(nodeSubject);
          await settle();
          const agent = { kind: "session", id: "ses_node_writer" };
          const inboxes = [1, 2, 3, 4].map((n) =>
            session.relay(n, nodeFrame(n, agent), { subject: nodeSubject })
          );
          inboxes.push(
            session.relay(5, nodeFrame(5, { kind: "user", id: "reader_person" }), {
              subject: nodeSubject,
            })
          );
          await until(
            "every notice's received",
            rowProbe(() => inboxes.every((inbox) => session.replies(inbox).includes("received")))
          );
          await settle();
          const agentCards = session
            .cards("On CORE-1, ses_node_writer proposed")
            .map(({ content }) => Buffer.byteLength(content));
          expect(agentCards.length).toBeGreaterThan(0);
          for (const bytes of agentCards) expect(bytes).toBeLessThanOrEqual(2_048);
          const person = session
            .cards("On CORE-1, reader_person proposed")
            .map(({ content }) => content);
          expect(person).toHaveLength(1);
          expect(Buffer.byteLength(person[0] ?? "")).toBeGreaterThan(65_536);
        } finally {
          await session.stop();
        }
      })
    );

    test(
      "is prompted with the body the comment route answers",
      inRow(async () => {
        const reads: string[] = [];
        const card = await cardForCutComment("cut-comment-read", (path) => {
          if (path !== `/api/v1/comments/${CUT_COMMENT}`) return undefined;
          reads.push(path);
          return response({
            comment: { id: CUT_COMMENT, issue_key: "INFRA-370", body: WHOLE },
            replies: [],
          });
        });

        expect(reads).toEqual([`/api/v1/comments/${CUT_COMMENT}`]);
        expect(card).toContain(`body: ${JSON.stringify(WHOLE)}`);
        expect(card).not.toContain("first part only");
      })
    );

    test(
      "keeps the part it carried, and the note, when that read fails",
      inRow(async () => {
        const card = await cardForCutComment("cut-comment-read-fails", (path) =>
          path === `/api/v1/comments/${CUT_COMMENT}`
            ? new Response(JSON.stringify({ code: "INTERNAL", error: "down" }), { status: 500 })
            : undefined
        );

        expect(card).toContain(CARRIED);
        expect(card).not.toContain("The second paragraph");
        expect(card).toContain(
          `the body is its first part only; read it whole with GET /api/v1/comments/${CUT_COMMENT}`
        );
      })
    );

    test(
      "is prompted with that body for a stand-in the bus left with no body at all",
      inRow(async () => {
        const reads: string[] = [];
        const card = await cardForCutComment(
          "omitted-comment-read",
          (path) => {
            if (path !== `/api/v1/comments/${CUT_COMMENT}`) return undefined;
            reads.push(path);
            return response({
              comment: { id: CUT_COMMENT, issue_key: "INFRA-370", body: WHOLE },
              replies: [],
            });
          },
          true
        );

        expect(reads).toEqual([`/api/v1/comments/${CUT_COMMENT}`]);
        expect(card).toContain(`body: ${JSON.stringify(WHOLE)}`);
        expect(card).not.toContain("too large for the bus");
        expect(card).toContain(`left_out: ${LEFT_OUT}`);
      })
    );

    test(
      "gives the note for a stand-in whose read fails, having no body to keep",
      inRow(async () => {
        const card = await cardForCutComment(
          "omitted-comment-read-fails",
          (path) =>
            path === `/api/v1/comments/${CUT_COMMENT}`
              ? new Response(JSON.stringify({ code: "INTERNAL", error: "down" }), { status: 500 })
              : undefined,
          true
        );

        expect(card).not.toContain("The second paragraph");
        expect(card).toContain(
          `this event carries no body: it was too large for the bus; read it whole with GET /api/v1/comments/${CUT_COMMENT}`
        );
        expect(card).toContain(`left_out: ${LEFT_OUT}`);
      })
    );

    test(
      "is prompted with the deleted line for a comment deleted since",
      inRow(async () => {
        const card = await cardForCutComment("cut-comment-deleted", (path) =>
          path === `/api/v1/comments/${CUT_COMMENT}`
            ? response({
                comment: {
                  id: CUT_COMMENT,
                  issue_key: "INFRA-370",
                  body: "",
                  deleted_at: "2026-11-03T00:00:00Z",
                  deleted_by: { kind: "user", id: "alice" },
                },
                replies: [],
              })
            : undefined
        );

        expect(card).toContain(
          `body_note: ${JSON.stringify("Deleted by user alice at 2026-11-03T00:00:00Z")}`
        );
        expect(card).not.toContain("body: ");
        expect(card).not.toContain(CARRIED);
        expect(card).not.toContain("first part only");
      })
    );

    test(
      "is prompted with the words an edit wrote and the edited mark for a comment edited since",
      inRow(async () => {
        const card = await cardForCutComment("cut-comment-edited", (path) =>
          path === `/api/v1/comments/${CUT_COMMENT}`
            ? response({
                comment: {
                  id: CUT_COMMENT,
                  issue_key: "INFRA-370",
                  body: "The paragraph as edited.\n\nAnd a second one.",
                  edited_at: "2026-11-03T00:00:00Z",
                },
                replies: [],
              })
            : undefined
        );

        expect(card).toContain(
          `body: ${JSON.stringify("The paragraph as edited.\n\nAnd a second one.")}`
        );
        expect(card).toContain(`body_note: ${JSON.stringify("edited 2026-11-03T00:00:00Z")}`);
        expect(card).not.toContain(CARRIED);
        expect(card).not.toContain("first part only");
      })
    );
  });

  test(
    "an untagged host's event cards and their records read its live journal view when they are handed, not a copy of the journal",
    inRow(async () => {
      const label = "hand-reads-view";
      const session = await bootConsumer(label, { turn: "streaming" });
      const manager = session.context.sessionManager as {
        getEntries: () => readonly unknown[];
        getEntriesView?: () => readonly unknown[];
      };
      const journal = manager.getEntries.bind(manager);
      let views = 0;
      let copies = 0;
      manager.getEntriesView = () => {
        views += 1;
        return journal();
      };
      manager.getEntries = () => {
        copies += 1;
        return journal();
      };
      try {
        const ids = Array.from({ length: 12 }, (_, n) => {
          const key = `${label}-${n}`;
          session.relay(
            n + 1,
            JSON.stringify({
              ...JSON.parse(peer(key)),
              source: "github",
              source_session: undefined,
              payload: JSON.stringify(`checks settled on pull request ${n}`),
            })
          );
          return `evt-${key}`;
        });
        await until(
          "every event card handed",
          rowProbe(() => ids.every((id) => session.events.includes(`handed ${id}`)))
        );

        expect(views).toBeGreaterThanOrEqual(ids.length);
        expect(copies).toBe(0);
      } finally {
        await session.stop();
      }
    })
  );
});
