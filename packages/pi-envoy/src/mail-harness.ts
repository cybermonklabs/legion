import { randomUUID } from "node:crypto";
import type {
  DeliveryReplyArgs,
  DispatchDelivery,
  RenderInboundResult,
  WholeBody,
} from "@legion/envoy-client/delivery";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import { place } from "@legion/envoy-client/host/placed";
import type { BeginCommand } from "@legion/envoy-client/host/record-delivery";
import type { RecordRuntime } from "@legion/envoy-client/host/record-runtime";
import type { DurableEffect, RowReference } from "@legion/envoy-client/host/records";
import {
  type Acceptance,
  type HostMessage,
  NeverShownError,
  type PersonEnd,
  type PersonMessage,
  type Placed,
  type SessionMailHarness,
  type TakenBack,
} from "@legion/envoy-client/host/session-mail-host";
import type { AcceptedUserTurnDelivery } from "@legion/pi-shared/accept-user-turn";
import type { AcceptedUserTurn } from "@legion/pi-shared/dispatch-user-turn";
import type { ContentBlock, SideTurn } from "@legion/pi-shared/pi-types";
import {
  attemptShown,
  findAnswer,
  OMP_STOP_NOT_KNOWN,
  STOP_WITHDREW,
  type StoppedUserTurn,
} from "@legion/pi-shared/stop-told";
import { dispatchByPerson } from "./card-room";
import type { CardDelivery, TurnClaim, UnwrittenFrames } from "./unwritten-frames";

type Content = string | readonly ContentBlock[];

export interface PreparedContent {
  readonly content: Content;
  readonly pictures: readonly string[];
}

export interface TypedInputEnd {
  readonly isSubmitted: boolean;
  readonly handled: string | undefined;
  readonly reply: DeliveryReplyArgs | undefined;
}

export type ControllerWord =
  | { readonly kind: "found"; readonly whole: WholeBody }
  | { readonly kind: "refused"; readonly error: string }
  | { readonly kind: "later"; readonly reason: string };

export interface MailHarnessHost {
  readonly sessionId: string;
  readonly records: Pick<RecordRuntime, "answered" | "mayOwnLine" | "took">;
  readonly unwritten: Pick<
    UnwrittenFrames,
    "adopt" | "sendCard" | "awaitTurn" | "forgetTurn" | "takeBackTagged"
  >;
  readonly showsEveryEvent: () => boolean;
  readonly requireHere: () => void;
  readonly isUnread: (row: RowReference) => boolean;
  readonly handOn: NonNullable<SessionMailHarness["handOn"]>;
  readonly post: SessionMailHarness["post"];
  readonly stillHandling: SessionMailHarness["stillHandling"];
  readonly commandKind: (text: string) => "shell" | "slash" | undefined;
  readonly dispatch: (timeoutMs: number) => Promise<DispatchClient | undefined>;
  readonly controllerWord: (rendered: RenderInboundResult) => Promise<ControllerWord | undefined>;
  readonly accept: (
    rendered: RenderInboundResult & { readonly delivery: DispatchDelivery },
    isNew: () => Promise<boolean>
  ) => Promise<AcceptedUserTurnDelivery | StoppedUserTurn | undefined>;
  readonly readWhole: (
    message: Pick<HostMessage, "rendered" | "subject">,
    whole: WholeBody | undefined
  ) => Promise<RenderInboundResult>;
  readonly prepareCard: (
    message: HostMessage,
    whole: WholeBody | undefined
  ) => Promise<PreparedContent>;
  readonly prepareTurn: (delivery: DispatchDelivery) => Promise<PreparedContent>;
  readonly received: (rendered: RenderInboundResult) => void;
  readonly picturesShown: (pictures: readonly string[]) => void;
  readonly typeInput: (turn: AcceptedUserTurn, prepared: PreparedContent) => Promise<TypedInputEnd>;
  readonly runShell: (
    message: Pick<PersonMessage, "delivery" | "identity">,
    begin: BeginCommand
  ) => Promise<DeliveryReplyArgs>;
  readonly sideTurn: () => SideTurn | undefined;
  readonly sendBeside: (delivery: DispatchDelivery, reply: DeliveryReplyArgs) => Promise<void>;
}

function lineClaim(
  ended: (effect: DurableEffect) => void,
  fail: (error: unknown) => void
): TurnClaim {
  return {
    async settle(outcome) {
      if (outcome.kind === "conversation" && "effect" in outcome) ended(outcome.effect);
      else fail(new Error(`the message ended as ${outcome.kind}, without a saved line`));
      return true;
    },
    release: () => fail(new Error("Oh My Pi gave the message back unwritten")),
    reopen: () => undefined,
  };
}

function withLines(content: Content, lines: readonly string[]): Content {
  if (lines.length === 0) return content;
  const text = lines.join("\n");
  return typeof content === "string" ? `${content}\n${text}` : [...content, { type: "text", text }];
}

export function createMailHarness(host: MailHarnessHost): SessionMailHarness {
  const { sessionId, records, unwritten } = host;

  const card = (
    identity: HandledIdentity,
    deliverAs: CardDelivery,
    prepare: () => PreparedContent | Promise<PreparedContent>,
    delivery?: DispatchDelivery,
    begin?: () => Promise<void>,
    origin?: { readonly topic: string; readonly byPerson: boolean }
  ): Placed<DurableEffect> => {
    let tag: string = randomUUID();
    return place(
      async (work) => {
        const claim = lineClaim(work.end, work.fail);
        const waiting = unwritten.adopt(identity, claim, tag);
        if (waiting !== undefined) {
          tag = waiting;
          work.hand();
          await begin?.();
          return;
        }
        const { content, pictures } = await prepare();
        if (work.isTaken()) return;
        await begin?.();
        if (work.isTaken()) return;
        const sent = unwritten.sendCard(
          sessionId,
          content,
          deliverAs,
          identity,
          claim,
          delivery,
          false,
          { tag, ...origin }
        );
        if (sent === "closed") return;
        work.hand();
        host.picturesShown(pictures);
      },
      async (forStop) => unwritten.takeBackTagged(tag, forStop)
    );
  };

  const show = (message: HostMessage, begin: () => Promise<void>): Placed<DurableEffect> => {
    const { identity, rendered, lines, startsTurn } = message;
    const wanted = rendered.delivery?.mode === "aside" ? "aside" : "card";
    return card(
      identity,
      startsTurn ? wanted : "inert",
      async () => {
        host.received(rendered);
        const word = await host.controllerWord(rendered);
        if (word?.kind === "later") throw new Error(word.reason);
        if (word?.kind === "refused") {
          if (rendered.delivery !== undefined) {
            await host.post(rendered.delivery, { error: word.error }, {});
          }
          throw new NeverShownError(word.error);
        }
        const { content, pictures } = await host.prepareCard(message, word?.whole);
        return { content: withLines(content, lines), pictures };
      },
      rendered.delivery,
      begin,
      { topic: message.subject, byPerson: dispatchByPerson(rendered) }
    );
  };

  const askAside = ({ delivery, rendered, subject }: PersonMessage): Placed<PersonEnd> =>
    place<PersonEnd>(
      async (work) => {
        const word = await host.controllerWord(rendered);
        if (work.isTaken()) return;
        if (word?.kind === "later") throw new Error(word.reason);
        const question =
          word?.kind === "refused"
            ? rendered
            : await host.readWhole({ rendered, subject }, word?.whole);
        if (work.isTaken()) return;
        host.requireHere();
        work.hand();
        const ask = host.sideTurn();
        const result =
          word?.kind === "refused"
            ? { error: word.error }
            : ask === undefined
              ? { error: "This OMP host does not support BTW delivery" }
              : await ask({ prompt: question.delivery?.body ?? delivery.body }).then(
                  ({ replyText }) => ({ body: replyText }),
                  (error: unknown) => ({ error: messageFor(error) })
                );
        work.end({ kind: "answered-side-question", result });
      },
      async () => "seen"
    );

  const runShell = (message: PersonMessage, begin: BeginCommand): Placed<PersonEnd> =>
    place<PersonEnd>(
      async (work) => {
        const result = await host.runShell(message, async (text) => {
          await begin(text);
          if (work.isTaken()) throw new Error("the command was taken back before it began");
          work.hand();
        });
        work.end({ kind: "answered-command", result });
      },
      async () => "seen"
    );

  const typedUnder = new Map<string, { isBack: boolean; sendings: number }>();
  const typeInput = (
    message: PersonMessage,
    mode: AcceptedUserTurn["mode"],
    begin: BeginCommand
  ): Placed<PersonEnd> => {
    const { delivery, identity, lines } = message;
    const { id, body } = delivery;
    let queue = { isBack: false, sendings: 0 };
    const leaveQueue = (): void => {
      if (typedUnder.get(id) === queue) typedUnder.delete(id);
    };
    const takeQueued = (forStop: boolean): TakenBack => {
      if (queue.isBack) return "taken";
      const word = unwritten.takeBackTagged(id, forStop);
      if (word !== "taken") return word;
      queue.isBack = true;
      leaveQueue();
      return word;
    };
    const placed = place<PersonEnd>(
      async (work) => {
        const claim = lineClaim((effect) => {
          leaveQueue();
          work.end({ kind: "conversation", effect });
        }, work.fail);
        const { content, pictures } = await host.prepareTurn(delivery);
        if (work.isTaken()) return;
        const isCommand = host.commandKind(body) !== undefined;
        if (isCommand) {
          host.requireHere();
          await begin(body);
          if (work.isTaken()) return;
        }
        host.requireHere();
        records.took(identity);
        queue = typedUnder.get(id) ?? queue;
        queue.sendings += 1;
        typedUnder.set(id, queue);
        unwritten.awaitTurn(id, {
          sessionID: sessionId,
          identity,
          claim,
          via: "typed",
          delivery,
          mayBeRepeat: lines.length > 0,
          isCommand,
          isNative: true,
        });
        const typed = host.typeInput(
          { messageId: id, body: [body, ...lines].join("\n"), mode },
          { content: withLines(content, lines), pictures }
        );
        work.hand();
        const { isSubmitted, handled, reply } = await typed;
        if (isSubmitted) {
          if (reply !== undefined) await host.sendBeside(delivery, reply);
          return;
        }
        leaveQueue();
        unwritten.forgetTurn(id);
        if (reply === undefined)
          throw new NeverShownError(`Oh My Pi handled the input as ${handled ?? "nothing"}`);
        work.end({ kind: "answered-command", result: reply });
      },
      async (forStop) => takeQueued(forStop)
    );
    return {
      ...placed,
      takeUnrun: async () => takeQueued(true) === "taken" && queue.sendings === 1,
    };
  };

  const accepted = async (
    rendered: RenderInboundResult & { readonly delivery: DispatchDelivery },
    signal: AbortSignal,
    isNew: () => Promise<boolean>
  ): Promise<Acceptance> => {
    const word = await host.controllerWord(rendered);
    signal.throwIfAborted();
    if (word?.kind === "later") throw new Error(word.reason);
    if (word?.kind === "refused") {
      await host.post(rendered.delivery, { error: word.error }, { signal });
      return { kind: "ended", outcome: { kind: "refused", shown: false, reason: word.error } };
    }
    const answer = await host.accept(rendered, isNew);
    if (answer === undefined) return { kind: "card" };
    if ("stopped" in answer) return { kind: "ended", outcome: answer.stopped };
    const { delivery, turn } = answer;
    return { kind: "taken", delivery: { ...delivery, body: turn.body, mode: turn.mode } };
  };

  return {
    stopWords: { "not-run": STOP_WITHDREW, "not-known": OMP_STOP_NOT_KNOWN },
    showsEveryEvent: host.showsEveryEvent,
    handOn: host.handOn,
    show,
    note: ({ identity, text }) => card(identity, "notice", () => ({ content: text, pictures: [] })),
    isCommand: (text) => host.commandKind(text) !== undefined,
    accept: (delivery, signal, rendered, isNew) =>
      accepted({ ...rendered, delivery }, signal, isNew),
    carryOut(message, begin) {
      const { body, mode } = message.delivery;
      host.received(message.rendered);
      if (mode === "btw") return askAside(message);
      return host.commandKind(body) === "shell"
        ? runShell(message, begin)
        : typeInput(message, mode, begin);
    },
    takeOver(identity) {
      let tag: string | undefined;
      const waiting = place<DurableEffect>(
        async (work) => {
          tag = unwritten.adopt(identity, lineClaim(work.end, work.fail), randomUUID());
          if (tag !== undefined) work.hand();
        },
        async (forStop) => (tag === undefined ? "taken" : unwritten.takeBackTagged(tag, forStop))
      );
      return tag === undefined ? undefined : waiting;
    },
    findAnswer: (delivery) =>
      findAnswer(host.dispatch, sessionId, delivery, () => records.answered(delivery)),
    post: host.post,
    mayHaveSeen: (identity) => records.mayOwnLine(identity),
    async mayHaveTaken(delivery, attempts) {
      const shown = await attemptShown(host.dispatch, sessionId, delivery).catch(() => undefined);
      return shown === undefined || attempts.some((attempt) => shown.accepted.includes(attempt));
    },
    isUnread: async ({ row }) => host.isUnread(row),
    stillHandling: host.stillHandling,
  };
}
