import { randomUUID } from "node:crypto";
import type {
  DeliveryReplyArgs,
  DispatchDelivery,
  PullRequestCardHandoff,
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
  SkippedChecksCard,
} from "@legion/envoy-client/host/session-mail-host";
import type { AcceptedUserTurnDelivery } from "@legion/pi-shared/accept-user-turn";
import type { AcceptedUserTurn } from "@legion/pi-shared/dispatch-user-turn";
import type { ContentBlock, SideTurn } from "@legion/pi-shared/pi-types";
import {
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
  readonly follows: () => readonly string[];
  readonly askedFollows: () => readonly string[];
  readonly followedAfter: NonNullable<SessionMailHarness["followedAfter"]>;
  readonly followAskedAt: NonNullable<SessionMailHarness["followAskedAt"]>;
  readonly restoreFollows: NonNullable<SessionMailHarness["restoreFollows"]>;
  readonly endFollows: NonNullable<SessionMailHarness["endFollows"]>;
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
    origin?: { readonly topic: string; readonly byPerson: boolean },
    handoff?: PullRequestCardHandoff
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
        const prepared =
          handoff === undefined ? content : handoff(typeof content === "string" ? content : "");
        const shown = prepared instanceof Promise ? await prepared : prepared;
        if (work.isTaken()) return;
        if (shown === undefined) throw new SkippedChecksCard();
        const sent = unwritten.sendCard(
          sessionId,
          shown,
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
      { topic: message.subject, byPerson: dispatchByPerson(rendered) },
      rendered.pullRequestCardAtHandoff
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

  const typeInput = (
    message: PersonMessage,
    mode: AcceptedUserTurn["mode"],
    begin: BeginCommand
  ): Placed<PersonEnd> => {
    const { delivery, identity, lines } = message;
    const { id, body } = delivery;
    return place<PersonEnd>(
      async (work) => {
        const claim = lineClaim((effect) => work.end({ kind: "conversation", effect }), work.fail);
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
        unwritten.forgetTurn(id);
        if (reply === undefined)
          throw new NeverShownError(`Oh My Pi handled the input as ${handled ?? "nothing"}`);
        work.end({ kind: "answered-command", result: reply });
      },
      async (forStop) => unwritten.takeBackTagged(id, forStop)
    );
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
    follows: host.follows,
    askedFollows: host.askedFollows,
    followedAfter: host.followedAfter,
    followAskedAt: host.followAskedAt,
    restoreFollows: host.restoreFollows,
    endFollows: host.endFollows,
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
    isUnread: async ({ row }) => host.isUnread(row),
    stillHandling: host.stillHandling,
  };
}
