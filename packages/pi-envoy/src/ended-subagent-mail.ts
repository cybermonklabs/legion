import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import {
  type DedupeIdentity,
  type InboundEnvelope,
  senderLabel,
} from "@legion/envoy-client/delivery";
import { encode } from "@toon-format/toon";

export const ENDED_SUBAGENT_MAIL_ENTRY = "envoy-ended-subagent-mail";

export const SUBAGENT_LIMIT_MS = 30_000;

/** The listener waits up to this long before it sends a refused message again. An edge listener has
 *  only 16 messages out at once, refused ones included, so until then new mail can come one by one. */
const LISTENER_WAIT_MS = 30_000;

/** A shorter time without mail does not show that none waits at the listener. */
const QUIET_MS = 2 * LISTENER_WAIT_MS;

const GATHER_MS = 1_000;

const NOTICE = { rows: 100, chars: 6_000 };
const LATER_LINE = { rows: 20, chars: 600 };
const SENDER_CHARS = 80;

export interface SubagentMessage {
  readonly key: string;
  readonly identity: DedupeIdentity;
  readonly from: string;
  readonly text: string;
}

export function subagentMessage(
  frame: Pick<ConsumerFrame, "streamID" | "streamSeq">,
  envelope: InboundEnvelope
): SubagentMessage {
  const key = envelope.event_id || `${frame.streamID}:${frame.streamSeq}`;
  const summary = envelope.payload_summary ?? "";
  const payload = envelope.payload ?? "";
  const repeatsSummary = payload.trimStart().startsWith(summary.replace(/…$/, ""));
  return {
    key,
    identity: {
      event_id: key,
      dedupe_key: envelope.dedupe_key,
      source: envelope.source,
      source_event_id: envelope.source_event_id,
    },
    from: senderLabel(envelope),
    text: payload === "" ? summary : repeatsSummary ? payload : `${summary}\n${payload}`,
  };
}

function cut(text: string, most: number): string {
  if (text.length <= most) return text;
  // A model request with half a surrogate pair in it is refused.
  return `${text.slice(0, Math.max(0, most - 1)).replace(/[\uD800-\uDBFF]$/, "")}…`;
}

/** The longest text that lets all of them fit in `chars`, where short ones leave their room to the
 *  long ones. */
function longestText(messages: readonly SubagentMessage[], chars: number): number {
  const lengths = messages.map(({ text }) => text.length).sort((a, b) => a - b);
  let left = chars;
  for (const [index, length] of lengths.entries()) {
    const share = Math.floor(left / (lengths.length - index));
    if (length > share) return share;
    left -= length;
  }
  return Number.POSITIVE_INFINITY;
}

export interface EndedSubagentNotice {
  readonly text: string;
  readonly cutMessages: readonly SubagentMessage[];
}

export function endedSubagentNotice(mail: {
  readonly subagent: string;
  readonly messages: readonly SubagentMessage[];
  readonly told: boolean;
  readonly sessionFile: string | undefined;
}): EndedSubagentNotice {
  const { subagent, messages, told, sessionFile } = mail;
  const bound = told ? LATER_LINE : NOTICE;
  const rows = messages.slice(0, bound.rows);
  const most = longestText(rows, bound.chars);
  const cutMessages = messages.filter(
    ({ text }, index) => index >= rows.length || text.length > most
  );
  const text = encode({
    envoy: {
      notice: told ? "more mail for an ended subagent" : "mail for an ended subagent",
      subagent,
      ...(told
        ? {}
        : {
            detail:
              "No subagent takes mail at this address any more, so the messages it did not get come to you, and the address is given up. Their senders were not told: answer with envoy_send those that still matter.",
          }),
      ...(cutMessages.length === 0
        ? {}
        : {
            whole: `${cutMessages.length} of ${messages.length} messages are cut or left out here. Their whole text is in this session's file${sessionFile === undefined ? "" : ` ${sessionFile}`}, in its "${ENDED_SUBAGENT_MAIL_ENTRY}" entries.`,
          }),
      messages: rows.map((message) => ({
        from: cut(message.from, SENDER_CHARS),
        text: cut(message.text, most),
      })),
    },
  });
  return { text, cutMessages };
}

export interface EndedSubagentMailHost {
  sessionFile(): string | undefined;
  /** Resolves true once the notice stands in the conversation and its messages are recorded as
   *  delivered, and false when it will not stand. */
  tell(notice: EndedSubagentNotice, messages: readonly SubagentMessage[]): Promise<boolean>;
  delivered(identity: DedupeIdentity): boolean;
  /** The open subscription a registration of this session feeds, by identity. */
  reader(): object | undefined;
  release(topic: string): void;
}

/** One subagent address's mail that no conversation has yet. */
export interface SubagentMail {
  readonly topic: string;
  readonly name: string;
  readonly waiting: Map<string, SubagentMessage>;
  readonly held: Map<string, (() => void)[]>;
  ended: boolean;
  told: boolean;
  /** Until this `performance.now()` a message refused before the end can still be at the listener. */
  refusedUntil: number;
  /** Deliveries an open subagent has taken and not yet written. */
  writing: number;
  /** The address ends when the last of them fails. */
  due: boolean;
  step: "limit" | "gather" | "telling" | "quiet" | undefined;
  timer: ReturnType<typeof setTimeout> | undefined;
}

export class EndedSubagentMail {
  readonly #host: EndedSubagentMailHost;
  readonly #mail = new Map<string, SubagentMail>();
  /** Mail of an address whose subagent came back while its parent was being told. */
  readonly #leaving = new Set<SubagentMail>();

  constructor(host: EndedSubagentMailHost) {
    this.#host = host;
  }

  ended(topic: string): boolean {
    return this.#mail.get(topic)?.ended === true;
  }

  arrived(topic: string, name: string, message: SubagentMessage): SubagentMail {
    const mail = this.#mailOf(topic, name);
    mail.waiting.set(message.key, message);
    return mail;
  }

  async write(
    mail: SubagentMail,
    message: SubagentMessage,
    deliver: () => void | Promise<void>
  ): Promise<void> {
    mail.writing += 1;
    try {
      await deliver();
    } finally {
      mail.writing -= 1;
    }
    mail.waiting.delete(message.key);
    mail.due = false;
    this.#stop(mail);
    if (mail.waiting.size === 0 && this.#mail.get(mail.topic) === mail) {
      this.#mail.delete(mail.topic);
    }
  }

  failed(mail: SubagentMail): void {
    if (mail.due) this.#endOnceWritten(mail);
    else if (!mail.ended && mail.step === undefined) {
      this.#arm(mail, "limit", SUBAGENT_LIMIT_MS, () => this.#endOnceWritten(mail));
    }
  }

  /** Keeps a message of an ended address for the next notice; `done` answers its frame. */
  hold(mail: SubagentMail, message: SubagentMessage, done: () => void): void {
    if (this.#host.delivered(message.identity)) {
      mail.waiting.delete(message.key);
      done();
      return;
    }
    mail.waiting.set(message.key, message);
    mail.held.set(message.key, [...(mail.held.get(message.key) ?? []), done]);
    this.#gather(mail);
  }

  /** Ends the address without its limit, for a subagent known to be gone. */
  end(topic: string, name: string): SubagentMail {
    const mail = this.#mailOf(topic, name);
    this.#endOnceWritten(mail);
    return mail;
  }

  /** Whether the address still has mail to tell, which releases it once that is told. */
  endsWithMail(topic: string): boolean {
    const mail = this.#mail.get(topic);
    if (mail === undefined || mail.waiting.size === 0) return false;
    this.#endOnceWritten(mail);
    return true;
  }

  back(topic: string): void {
    const mail = this.#mail.get(topic);
    if (mail?.ended !== true) return;
    this.#mail.delete(topic);
    if (mail.waiting.size === 0) this.#stop(mail);
    else this.#leaving.add(mail);
  }

  clear(): void {
    for (const mail of [...this.#mail.values(), ...this.#leaving]) {
      this.#stop(mail);
      mail.waiting.clear();
      mail.held.clear();
    }
    this.#mail.clear();
    this.#leaving.clear();
  }

  #mailOf(topic: string, name: string): SubagentMail {
    let mail = this.#mail.get(topic);
    if (mail === undefined) {
      mail = {
        topic,
        name,
        waiting: new Map(),
        held: new Map(),
        ended: false,
        told: false,
        refusedUntil: 0,
        writing: 0,
        due: false,
        step: undefined,
        timer: undefined,
      };
      this.#mail.set(topic, mail);
    }
    return mail;
  }

  #endOnceWritten(mail: SubagentMail): void {
    if (mail.ended) return;
    mail.due = mail.writing > 0;
    if (mail.due) return;
    mail.ended = true;
    mail.refusedUntil = performance.now() + LISTENER_WAIT_MS;
    if (mail.waiting.size > 0) void this.#tell(mail);
    else this.#awaitQuiet(mail);
  }

  #gather(
    mail: SubagentMail,
    afterMs = Math.max(GATHER_MS, mail.refusedUntil - performance.now())
  ): void {
    if (mail.step === "gather" || mail.step === "telling") return;
    this.#arm(mail, "gather", afterMs, () => void this.#tell(mail));
  }

  async #tell(mail: SubagentMail): Promise<void> {
    this.#stop(mail);
    mail.step = "telling";
    const messages = [...mail.waiting.values()];
    const notice = endedSubagentNotice({
      subagent: mail.name,
      messages,
      told: mail.told,
      sessionFile: this.#host.sessionFile(),
    });
    const stands = await this.#host.tell(notice, messages);
    if (stands) {
      mail.told = true;
      for (const { key } of messages) {
        mail.waiting.delete(key);
        for (const done of mail.held.get(key) ?? []) done();
        mail.held.delete(key);
      }
    }
    mail.step = undefined;
    if (mail.waiting.size > 0) this.#gather(mail, stands ? undefined : SUBAGENT_LIMIT_MS);
    else if (this.#mail.get(mail.topic) === mail) this.#awaitQuiet(mail);
    else this.#leaving.delete(mail);
  }

  #awaitQuiet(mail: SubagentMail): void {
    const reader = this.#host.reader();
    this.#arm(mail, "quiet", QUIET_MS, () => {
      if (reader === undefined || this.#host.reader() !== reader) this.#awaitQuiet(mail);
      else this.#host.release(mail.topic);
    });
  }

  #arm(
    mail: SubagentMail,
    step: "limit" | "gather" | "quiet",
    afterMs: number,
    then: () => void
  ): void {
    this.#stop(mail);
    mail.step = step;
    mail.timer = setTimeout(() => {
      mail.step = undefined;
      then();
    }, afterMs);
  }

  #stop(mail: SubagentMail): void {
    clearTimeout(mail.timer);
    mail.step = undefined;
  }
}
