import { type Envelope, SUBJECT_MAX_BYTES } from "@legion/contracts";
import {
  type CatchupRefusalCode,
  type CatchupRefusalReason,
  isSubjectToken,
  NATS_MSG_ID_HEADER,
} from "@legion/contracts/envoy-native";
import { MsgHdrsImpl } from "@nats-io/nats-core/internal";
import { natsFailureReason } from "../errors";
import { type CatchupClient, isRetryRefusal } from "./catchup-client";
import type { NativePeriods } from "./clock";
import { readEnvelope } from "./envelope";
import { type RandomBytes, type RandomId128, randomId128 } from "./ids";
import type { ContextInbox, InboxOutcome } from "./inbox";
import { type PubAck, pubAckAnswer } from "./kv-record";

/**
 * A session context's sends: each one message published straight into ENVOY_NOTIFICATIONS
 * through the session account's import, on the context's own connection, as a request on the
 * context inbox whose answer is the stream's acknowledgement. Nothing relays it.
 *
 * - A send is prepared once (`NativeSends.prepare`), and its subject and body are read there: a
 *   subject that no notification has (`subject`), an empty body
 *   (`empty`), and one no recipient can read (`envelope`: bytes that are no UTF-8, no JSON, or no
 *   envelope the contracts' `EnvelopeSchema` takes, which refuses a `payload_summary` that is only
 *   white space), fail to the sender before anything is charged or published, so no empty
 *   message reaches a recipient. A body that passes gets its publication id, 128 random bits
 *   drawn once (`randomId128`) and published as the message's `Nats-Msg-Id`. The caller names no
 *   id and draws none: every `publish()` of the prepared send, a retry after a lost
 *   acknowledgement among them, goes under that one id, so the stream stores the message once.
 * - The sender budget: each publish of a send whose envelope's source is `agent` first takes one
 *   charge of the sender's budget through catch-up's `charge`, under a request id of 128 random
 *   bits, with the source. The library does not know whether the deployment sets a rate, which
 *   only catch-up knows: with none, catch-up answers the charge uncounted, and the send goes on.
 *   A publish again of the same send takes a charge of its own, a retry after a lost
 *   acknowledgement or a lost charge answer among them, and no outcome of the send gives a charge
 *   back. A charge that gets no answer within `chargeWaitMs` answers `unavailable` with the
 *   unavailable interval and publishes nothing; a charge refused `unavailable` answers
 *   `unavailable` with its `retry_after_ms`, and with its `reason` where it names one, and
 *   publishes nothing. The sender's empty budget is such a refusal: `unavailable` with the reason
 *   `sender_rate_limited` and the wait until the budget holds one message again, after which a
 *   publish again of the same send is decided again. Any other refusal, `transfer_pending` for a
 *   sender whose profile is not native among them, answers `charge_refused` with its code and its
 *   `retry_after_ms` where it carries one, and publishes nothing. A send of another source takes
 *   no charge, and neither does a send the library refuses before it publishes.
 * - The stream's refusal of a message past ENVOY_NOTIFICATIONS' `max_msg_size`, the source
 *   admission limit, and the refusal of one past the server's max payload, which nats.js would
 *   refuse before sending it and the library refuses before its charge, are the too-large
 *   refusal. A stream at one of its limits that discards new messages (its bytes, its messages,
 *   or one subject's messages) refuses the message as `store_full`, naming that limit, and drops
 *   nothing it holds: the library sends it no more, and a publish again of the same send once the
 *   stream has room is stored under the send's id. Any other failure nats.js reports carries its
 *   error's name.
 */

/** Why a send cannot be made, found before anything is charged or published. */
export type NativePrepareRefusal =
  /** A subject that no notification has: what it is not. The library offers no role send, whose
   *  subject is the role service's. */
  | { readonly reason: "subject"; readonly detail: string }
  /** A body of no bytes. */
  | { readonly reason: "empty" }
  /** A body that holds no envelope a recipient can read, a blank `payload_summary` among them:
   *  what it is not. */
  | { readonly reason: "envelope"; readonly detail: string };

/** A limit of a stream that discards new messages: its bytes (`max_bytes`), its messages
 *  (`max_msgs`), or one subject's messages (`max_msgs_per_subject` with
 *  `discard_new_per_subject`). */
export type NativeStoreLimit = "bytes" | "messages" | "messages_per_subject";

/** Why a publish left nothing of the send stored. */
export type NativeSendRefusal =
  /** Past ENVOY_NOTIFICATIONS' `max_msg_size`, the source admission limit, which the stream
   *  refused, or past the server's max payload, which the library or nats.js refused before
   *  sending. */
  | { readonly reason: "too_large"; readonly detail: string }
  /** The stream is at `limit` and discards new messages: a publish again of the same send once
   *  it has room is stored. */
  | { readonly reason: "store_full"; readonly limit: NativeStoreLimit }
  /** No stream captures the subject: the publish had no responder. */
  | { readonly reason: "not_captured" }
  /** The stream refused it for another reason: nats-server's error code and its words. */
  | { readonly reason: "stream_refused"; readonly errCode: number; readonly description: string }
  /** nats.js refused the publish before sending it: its error's name and the reason a log may
   *  print (`natsFailureReason`). */
  | { readonly reason: "publish_failed"; readonly name: string; readonly detail: string };

/**
 * What became of one `publish()` of a prepared send. Each outcome of a publish that went out says
 * in `counted` whether its charge took a token of the sender's budget: false for a send of a
 * source the library charges nothing for, or a charge catch-up answered uncounted.
 */
export type NativeSendOutcome =
  /** The stream stored the message at `seq`. */
  | {
      readonly type: "stored";
      readonly stream: string;
      readonly seq: number;
      readonly counted: boolean;
    }
  /**
   * The stream answered with the message it already holds at `seq` under this send's id. With
   * `resend`, an earlier publish of this send went out, and the answer may name what it stored;
   * without, no publish of this send went out before, so another publish took the id and nothing
   * of this send is stored.
   */
  | {
      readonly type: "duplicate";
      readonly stream: string;
      readonly seq: number;
      readonly resend: boolean;
      readonly counted: boolean;
    }
  /** No acknowledgement within `requestTimeoutMs`, or the session stopped first: the stream may
   *  hold the message. A publish again keeps its id. */
  | { readonly type: "unacknowledged"; readonly counted: boolean }
  | {
      readonly type: "refused";
      readonly refusal: NativeSendRefusal;
      readonly counted: boolean;
    }
  /**
   * The charge got no answer, or a refusal `unavailable`: nothing was published, and the send
   * keeps its publication id; publish again after `retryAfterMs`. `reason` is the refusal's, where
   * it names its cause: `sender_rate_limited` for the sender's empty budget, whose `retryAfterMs`
   * is the wait until the budget holds one message again.
   */
  | {
      readonly type: "unavailable";
      readonly retryAfterMs: number;
      readonly reason?: CatchupRefusalReason;
    }
  /** The catch-up service refused the charge with another code: nothing was published.
   *  `retryAfterMs` is the refusal's `retry_after_ms` where it carries one, as
   *  `transfer_pending` does; a publish again after it takes a charge again. */
  | {
      readonly type: "charge_refused";
      readonly code: CatchupRefusalCode;
      readonly retryAfterMs?: number;
    }
  /** The session has stopped: nothing was published. */
  | { readonly type: "closed" };

/** One send, prepared: its publication id is drawn, and every `publish()` goes under it. */
export interface PreparedSend {
  readonly subject: string;
  readonly publicationId: RandomId128;
  /** Publishes the send, or answers the outcome of the publish of it already under way. */
  publish(): Promise<NativeSendOutcome>;
}

/** What `NativeSends.prepare` made of a body. */
export type PreparedSendResult =
  | { readonly type: "prepared"; readonly send: PreparedSend }
  | { readonly type: "refused"; readonly refusal: NativePrepareRefusal };

export interface NativeSendsOptions {
  /** The context inbox of the connection that publishes. */
  readonly inbox: ContextInbox;
  /** The catch-up client on that inbox, which charges the sender's budget. */
  readonly client: CatchupClient;
  readonly periods: NativePeriods;
  readonly random: RandomBytes;
  /** False once the session stopped: a publish then answers `closed`. */
  readonly open: () => boolean;
}

/** nats-server's error code for a message larger than its stream's `max_msg_size`
 *  (JSStreamMessageExceedsMaximumErr), which nats.js names no constant for. */
const STREAM_MESSAGE_EXCEEDS_MAXIMUM = 10054;

/** nats-server's error code for a message its stream did not store (JSStreamStoreFailedF), whose
 *  description is the store's own error; nats.js names no constant for it. */
const STREAM_STORE_FAILED = 10077;

/** The store's errors under STREAM_STORE_FAILED from a stream at a limit that discards new
 *  messages (nats-server's ErrMaxBytes, ErrMaxMsgs and ErrMaxMsgsPerSubject), by the limit each
 *  names. The code alone also answers a store that failed otherwise, a closed one among them. */
const FULL_STORE_LIMITS: ReadonlyMap<string, NativeStoreLimit> = new Map([
  ["maximum bytes exceeded", "bytes"],
  ["maximum messages exceeded", "messages"],
  ["maximum messages per subject exceeded", "messages_per_subject"],
]);

/** nats.js's words for a message past the server's max payload, which it refuses with an
 *  `InvalidArgumentError` before it sends anything (protocol.js `publish`). */
const MAX_PAYLOAD_EXCEEDED = "'payload' max_payload size exceeded";

/** The refusal of a message past the server's max payload. */
const PAST_MAX_PAYLOAD: NativeSendRefusal = {
  reason: "too_large",
  detail: "past the server's max payload",
};

/** Why `subject` is no notification's: a literal subject under `notifications.` that fits the
 *  contracts' bound. nats.js refuses some others only as it publishes, after the charge, and the
 *  server ends the connection of a client that sends one past its control line. */
function readSubject(subject: string): NativePrepareRefusal | undefined {
  const refused = (detail: string) => ({ reason: "subject", detail }) as const;
  if (Buffer.byteLength(subject) > SUBJECT_MAX_BYTES) {
    return refused(`the subject is longer than ${SUBJECT_MAX_BYTES} bytes`);
  }
  if (!subject.startsWith("notifications.")) {
    return refused("the subject is not under notifications.");
  }
  if (!subject.split(".").every(isSubjectToken)) {
    return refused(
      "the subject has an empty token, a wildcard, white space or a control character"
    );
  }
  return undefined;
}

/** The envelope `body` holds, or why no recipient could read it. A body of a format newer than
 *  this library reads is refused too: the library cannot check what it would publish. */
function readBody(
  body: Uint8Array
): { readonly envelope: Envelope } | { readonly refusal: NativePrepareRefusal } {
  if (body.length === 0) return { refusal: { reason: "empty" } };
  const read = readEnvelope(body);
  if ("envelope" in read) return read;
  const detail =
    "newerFormat" in read
      ? `the body names envelope format ${read.newerFormat}, newer than this library reads`
      : read.not;
  return { refusal: { reason: "envelope", detail } };
}

/** A refusal nats.js made before sending: too large where it names the max payload. */
function publishRefusal(error: unknown): NativeSendRefusal {
  const detail = natsFailureReason(error);
  if (!(error instanceof Error)) return { reason: "publish_failed", name: typeof error, detail };
  if (error.name === "InvalidArgumentError" && error.message === MAX_PAYLOAD_EXCEEDED) {
    return PAST_MAX_PAYLOAD;
  }
  return { reason: "publish_failed", name: error.name, detail };
}

/** The stream's refusal of a message: too large past its `max_msg_size`, full at a limit that
 *  discards new messages, or else its code and words. */
function streamRefusal(errCode: number, description: string): NativeSendRefusal {
  if (errCode === STREAM_MESSAGE_EXCEEDS_MAXIMUM) {
    return { reason: "too_large", detail: description };
  }
  const limit = errCode === STREAM_STORE_FAILED ? FULL_STORE_LIMITS.get(description) : undefined;
  if (limit !== undefined) return { reason: "store_full", limit };
  return { reason: "stream_refused", errCode, description };
}

/** A context's sends, on its inbox and its catch-up client. */
export class NativeSends {
  private readonly options: NativeSendsOptions;

  constructor(options: NativeSendsOptions) {
    this.options = options;
  }

  /** Reads `subject` and `body`, and draws the send's publication id when the one is a
   *  notification's and the other one a recipient can read. */
  prepare(subject: string, body: Uint8Array): PreparedSendResult {
    const subjectRefusal = readSubject(subject);
    if (subjectRefusal !== undefined) return { type: "refused", refusal: subjectRefusal };
    const read = readBody(body);
    if ("refusal" in read) return { type: "refused", refusal: read.refusal };
    const { options } = this;
    const charged = read.envelope.source === "agent" ? read.envelope.source : undefined;
    return { type: "prepared", send: new OneSend(options, subject, body, charged) };
  }
}

/** What a charge answered: whether it took a token, or the outcome the send answers with. */
type Charge = { readonly type: "charged"; readonly counted: boolean } | NativeSendOutcome;

class OneSend implements PreparedSend {
  readonly subject: string;
  readonly publicationId: RandomId128;
  private readonly options: NativeSendsOptions;
  private readonly body: Uint8Array;
  private readonly headers: MsgHdrsImpl;
  /** The bytes nats.js counts against the server's max payload: the body and its header block. */
  private readonly bytes: number;
  /** The source a charge names, for a charged send; undefined for a send charged nothing. */
  private readonly chargedSource: string | undefined;
  /** An earlier publish of this send went out, so a duplicate answer may name its message. */
  private published = false;
  private underWay: Promise<NativeSendOutcome> | undefined;

  constructor(
    options: NativeSendsOptions,
    subject: string,
    body: Uint8Array,
    chargedSource: string | undefined
  ) {
    this.options = options;
    this.subject = subject;
    this.body = body;
    this.chargedSource = chargedSource;
    this.publicationId = randomId128(options.random);
    this.headers = new MsgHdrsImpl();
    this.headers.set(NATS_MSG_ID_HEADER, this.publicationId);
    this.bytes = body.length + this.headers.encode().length;
  }

  publish(): Promise<NativeSendOutcome> {
    if (this.underWay !== undefined) return this.underWay;
    const underWay = this.attempt().finally(() => {
      this.underWay = undefined;
    });
    this.underWay = underWay;
    return underWay;
  }

  /** One publish: its charge where the send is charged, then the publish itself. A send charged
   *  nothing publishes before this returns its promise, and a send that nats.js would refuse as
   *  past the server's max payload is refused before its charge, so it takes none. */
  private async attempt(): Promise<NativeSendOutcome> {
    if (!this.options.open()) return { type: "closed" };
    const { inbox, periods } = this.options;
    if (!inbox.fits(this.bytes))
      return { type: "refused", refusal: PAST_MAX_PAYLOAD, counted: false };
    let counted = false;
    if (this.chargedSource !== undefined) {
      const charge = await this.charge(this.chargedSource);
      if (charge.type !== "charged") return charge;
      counted = charge.counted;
      if (!this.options.open()) return { type: "closed" };
    }
    const resend = this.published;
    let acknowledged: Promise<InboxOutcome<PubAck>>;
    try {
      acknowledged = inbox.request<PubAck>(
        this.subject,
        this.body,
        periods.requestTimeoutMs,
        pubAckAnswer,
        this.headers
      );
    } catch (error) {
      return { type: "refused", refusal: publishRefusal(error), counted };
    }
    this.published = true;
    const outcome = await acknowledged;
    switch (outcome.type) {
      case "answer": {
        const ack = outcome.value;
        if ("errCode" in ack) {
          const refusal = streamRefusal(ack.errCode, ack.description);
          return { type: "refused", refusal, counted };
        }
        if (!ack.duplicate) return { type: "stored", stream: ack.stream, seq: ack.seq, counted };
        return { type: "duplicate", stream: ack.stream, seq: ack.seq, resend, counted };
      }
      case "no_responders":
        return { type: "refused", refusal: { reason: "not_captured" }, counted };
      case "lost":
      case "closed":
        return { type: "unacknowledged", counted };
    }
  }

  private async charge(source: string): Promise<Charge> {
    const { client, periods } = this.options;
    const outcome = await client.send(
      "charge",
      client.newRequestId(),
      { source },
      periods.chargeWaitMs
    );
    switch (outcome.type) {
      case "answer": {
        const reply = outcome.value;
        if ("result" in reply) return { type: "charged", counted: reply.result.counted };
        const { refusal } = reply;
        if (refusal.code === "unavailable" && isRetryRefusal(refusal)) {
          const { retry_after_ms: retryAfterMs, reason } = refusal;
          return reason === undefined
            ? { type: "unavailable", retryAfterMs }
            : { type: "unavailable", retryAfterMs, reason };
        }
        const { code, retry_after_ms: retryAfterMs } = refusal;
        return retryAfterMs === undefined
          ? { type: "charge_refused", code }
          : { type: "charge_refused", code, retryAfterMs };
      }
      case "lost":
      case "no_responders":
        return { type: "unavailable", retryAfterMs: periods.unavailableRetryMs };
      case "closed":
        return { type: "closed" };
    }
  }
}
