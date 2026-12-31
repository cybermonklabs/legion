import { appendFileSync as appendChildSaveProof } from "node:fs";
import { type InboundEnvelope, senderLabel } from "@legion/envoy-client/delivery";
import { type HandledIdentity, MAY_BE_A_REPEAT, namesOf } from "@legion/envoy-client/host/identity";
import { encode } from "@toon-format/toon";

export const ENDED_SUBAGENT_MAIL_ENTRY = "envoy-ended-subagent-mail";

export const MOST_COPIES = 2;

export type ChildRefusal = "at-work" | "had-twice" | "stopped-unanswered";

const CHILD_REFUSALS: Readonly<Record<ChildRefusal, string>> = {
  "at-work": "the task subagent still works on the message",
  "had-twice": "the task subagent had the message twice and its model answered neither",
  "stopped-unanswered": "the task subagent stopped before the message was saved and answered",
};

export const isChildRefusal = (value: unknown): value is ChildRefusal =>
  typeof value === "string" && Object.hasOwn(CHILD_REFUSALS, value);

export class ChildRefusedError extends Error {
  override readonly name = "ChildRefusedError";

  constructor(
    readonly childRefusal: ChildRefusal,
    readonly end?: Promise<unknown>,
    options?: ErrorOptions
  ) {
    super(CHILD_REFUSALS[childRefusal], options);
  }
}

export function childRefusalOf(error: unknown): ChildRefusal | undefined {
  if (!(error instanceof Error && "childRefusal" in error)) return undefined;
  return isChildRefusal(error.childRefusal) ? error.childRefusal : undefined;
}

export const subagentMailKey = (identity: HandledIdentity): string =>
  JSON.stringify(namesOf(identity).map(({ text }) => text));

const SUBAGENT_LIMIT_MS = 30_000;

export const LISTENER_LONGEST_WAIT_MS = 30_000;

const QUIET_MS = 2 * LISTENER_LONGEST_WAIT_MS;

const GATHER_MS = 1_000;

const NOTICE = { rows: 100, chars: 6_000 };
const LATER_LINE = { rows: 20, chars: 600 };
const TITLE_CHARS = 40;

export interface SubagentMessage {
  readonly key: string;
  readonly identity: HandledIdentity;
  readonly from: string;
  readonly title: string | undefined;
  readonly text: string;
}

export function subagentMessage(
  envelope: InboundEnvelope,
  identity: HandledIdentity
): SubagentMessage {
  const key = subagentMailKey(identity);
  const summary = envelope.payload_summary ?? "";
  const payload = envelope.payload ?? "";
  const repeatsSummary = payload.trimStart().startsWith(summary.replace(/…$/, ""));
  return {
    key,
    identity,
    from: senderLabel({ ...envelope, sender: undefined }),
    title: envelope.sender?.title,
    text: payload === "" ? summary : repeatsSummary ? payload : `${summary}\n${payload}`,
  };
}

const endOfHold = (error: unknown): Promise<unknown> | undefined =>
  childRefusalOf(error) === "at-work" &&
  error instanceof Error &&
  "end" in error &&
  error.end instanceof Promise
    ? error.end
    : undefined;

function cut(text: string, most: number): string {
  if (text.length <= most) return text;
  return `${text.slice(0, Math.max(0, most - 1)).replace(/[\uD800-\uDBFF]$/, "")}…`;
}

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

interface EndedSubagentNotice {
  readonly text: string;
  readonly cutMessages: readonly SubagentMessage[];
}

export function endedSubagentNotice(mail: {
  readonly subagent: string;
  readonly messages: readonly SubagentMessage[];
  readonly told: boolean;
  readonly sessionFile: string | undefined;
  readonly mayBeRepeat?: boolean;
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
      notice: told ? "more mail that a subagent did not take" : "mail that a subagent did not take",
      subagent,
      ...(mail.mayBeRepeat ? { repeat: MAY_BE_A_REPEAT } : {}),
      ...(told
        ? {}
        : {
            detail:
              "The subagent did not take these messages, so they are yours now. Their senders were not told: answer with envoy_send those that still matter.",
          }),
      ...(cutMessages.length === 0
        ? {}
        : {
            whole: `${cutMessages.length} of ${messages.length} messages are cut or left out here. Their whole text is in this session's file${sessionFile === undefined ? "" : ` ${sessionFile}`}, in its "${ENDED_SUBAGENT_MAIL_ENTRY}" entries.`,
          }),
      messages: rows.map(({ from, title, text }) => ({
        from: title === undefined ? from : `${from} (${cut(title, TITLE_CHARS)})`,
        text: cut(text, most),
      })),
    },
  });
  return { text, cutMessages };
}

interface EndedSubagentMailHost {
  sessionFile(): string | undefined;
  tell(notice: EndedSubagentNotice, messages: readonly SubagentMessage[]): Promise<boolean>;
  delivered(identity: HandledIdentity): boolean;
  mayBeRepeat?(identity: HandledIdentity): boolean;
  connectedEpoch(): object | undefined;
  release(topic: string): void;
}

interface SubagentDelivery {
  readonly topic: string;
  readonly name: string;
  readonly message: SubagentMessage;
  readonly subagent:
    | {
        readonly wake: () => Promise<void>;
        readonly attached: () => boolean;
        readonly write: (
          writtenLate: (saved: Promise<void>) => Promise<void>,
          mayBeRepeat: boolean
        ) => Promise<void>;
      }
    | undefined;
  readonly sessionOpen: () => boolean;
  readonly failed: (error: unknown) => void;
  readonly taken: () => void;
  readonly refuse: () => void;
}

interface SubagentMail {
  readonly topic: string;
  name: string;
  readonly waiting: Map<string, SubagentMessage>;
  readonly held: Map<string, SubagentDelivery[]>;
  card: ReadonlySet<string>;
  ended: boolean;
  told: boolean;
  refusedUntil: number;
  writing: number;
  endsOnceWritten: boolean;
  finished: boolean;
  step: "limit" | "gather" | "telling" | "quiet" | undefined;
  timer: ReturnType<typeof setTimeout> | undefined;
}

interface CopyAtSubagent {
  readonly topic: string;
  state: "at-work" | "answered" | "stopped";
}

const newMail = (topic: string, name: string): SubagentMail => ({
  topic,
  name,
  waiting: new Map(),
  held: new Map(),
  card: new Set(),
  ended: false,
  told: false,
  refusedUntil: 0,
  writing: 0,
  endsOnceWritten: false,
  finished: false,
  step: undefined,
  timer: undefined,
});

export class EndedSubagentMail {
  readonly #host: EndedSubagentMailHost;
  readonly #mail = new Map<string, SubagentMail>();
  readonly #keptForParent = new Map<string, SubagentMail>();
  readonly #toldAfterReturn = new Set<SubagentMail>();
  readonly #writtenAfterClose = new Set<string>();
  readonly #possibleCopies = new Map<string, number>();
  readonly #atSubagent = new Map<string, CopyAtSubagent>();

  constructor(host: EndedSubagentMailHost) {
    this.#host = host;
  }

  ended(topic: string): boolean {
    return this.#mail.get(topic)?.ended === true;
  }

  writtenAfterClose(key: string): boolean {
    return this.#writtenAfterClose.has(key);
  }

  rememberWrittenAfterClose(key: string): void {
    this.#writtenAfterClose.add(key);
  }

  forgetWrittenAfterClose(key: string): void {
    this.#writtenAfterClose.delete(key);
  }

  async deliver(delivery: SubagentDelivery): Promise<void> {
    const { topic, name, subagent } = delivery;
    if (this.#notForSubagent(delivery)) return;
    if (subagent === undefined) {
      this.end(topic, name);
      this.#hold(this.#mailOf(topic, name), delivery);
      return;
    }
    this.#record(delivery);
    try {
      await subagent.wake();
      if (!delivery.sessionOpen()) {
        delivery.refuse();
        return;
      }
      if (this.#notForSubagent(delivery)) return;
      await this.#write(delivery, subagent.write);
    } catch (error) {
      this.#failed(delivery, error);
      return;
    }
    delivery.taken();
  }

  end(topic: string, name: string): void {
    this.#endOnceWritten(this.#mailOf(topic, name));
  }

  endsWithMail(topic: string): boolean {
    const kept = this.#keptForParent.get(topic);
    const mail = kept === undefined ? this.#mail.get(topic) : this.#mailOf(topic, kept.name);
    if (mail === undefined || (kept === undefined && mail.waiting.size === 0)) return false;
    mail.finished = true;
    this.#endOnceWritten(mail);
    return true;
  }

  back(topic: string, name: string): void {
    for (const [key, copy] of this.#atSubagent) {
      if (copy.topic !== topic || copy.state === "answered") continue;
      this.#stopped(key, copy);
      this.#atSubagent.delete(key);
    }
    const mail = this.#mail.get(topic);
    if (mail === undefined) return;
    mail.name = name;
    if (!mail.ended) {
      mail.endsOnceWritten = false;
      mail.finished = false;
      this.#stop(mail);
      return;
    }
    this.#mail.delete(topic);
    if (mail.step === "telling") this.#toldAfterReturn.add(mail);
    else this.#stop(mail);
    this.#handOver(mail);
  }

  clear(): void {
    for (const mail of [
      ...this.#mail.values(),
      ...this.#toldAfterReturn,
      ...this.#keptForParent.values(),
    ]) {
      this.#stop(mail);
      mail.waiting.clear();
      mail.held.clear();
    }
    this.#mail.clear();
    this.#toldAfterReturn.clear();
    this.#keptForParent.clear();
    this.#possibleCopies.clear();
    this.#atSubagent.clear();
  }

  #mailOf(topic: string, name: string): SubagentMail {
    let mail = this.#mail.get(topic);
    if (mail === undefined) {
      mail = newMail(topic, name);
      this.#mail.set(topic, mail);
    }
    return mail;
  }

  #record({ topic, name, message }: SubagentDelivery): SubagentMail {
    const mail = this.#mailOf(topic, name);
    mail.waiting.set(message.key, message);
    return mail;
  }

  #delivered({ key, identity }: SubagentMessage): boolean {
    return this.#writtenAfterClose.has(key) || this.#host.delivered(identity);
  }

  #notForSubagent(delivery: SubagentDelivery): boolean {
    const { topic, message } = delivery;
    if (this.#delivered(message)) {
      this.#forget(topic, message.key);
      delivery.taken();
      return true;
    }
    const own = this.#mail.get(topic);
    const kept = this.#keptForParent.get(topic);
    const mail =
      kept?.waiting.has(message.key) === true
        ? kept
        : own?.ended === true
          ? own
          : [...this.#toldAfterReturn].find(
              (told) => told.topic === topic && told.waiting.has(message.key)
            );
    if (mail !== undefined) this.#hold(mail, delivery);
    else if (this.#copiesOf(message.key) >= MOST_COPIES) this.#keepForParent(delivery);
    else return false;
    return true;
  }

  #keepForParent(delivery: SubagentDelivery): void {
    const { topic, name, message } = delivery;
    this.#forget(topic, message.key);
    let kept = this.#keptForParent.get(topic);
    if (kept === undefined) {
      kept = newMail(topic, name);
      this.#keptForParent.set(topic, kept);
    }
    this.#hold(kept, delivery);
  }

  #copiesOf(key: string): number {
    return this.#possibleCopies.get(key) ?? 0;
  }

  #refused(key: string, copy: CopyAtSubagent, error: unknown): void {
    const refusal = childRefusalOf(error);
    if (refusal === "had-twice") {
      this.#possibleCopies.set(key, MOST_COPIES);
      copy.state = "stopped";
    } else if (refusal === "stopped-unanswered") this.#stopped(key, copy);
  }

  #stopped(key: string, copy: CopyAtSubagent): void {
    if (copy.state !== "at-work") return;
    copy.state = "stopped";
    this.#possibleCopies.set(key, this.#copiesOf(key) + 1);
  }

  async #write(
    delivery: SubagentDelivery,
    write: NonNullable<SubagentDelivery["subagent"]>["write"]
  ): Promise<void> {
    const { topic, message } = delivery;
    const { key } = message;
    if (this.#atSubagent.has(key)) throw new ChildRefusedError("at-work");
    const copy: CopyAtSubagent = { topic, state: "at-work" };
    this.#atSubagent.set(key, copy);
    const letGo = () => {
      if (this.#atSubagent.get(key) === copy) this.#atSubagent.delete(key);
    };
    const mail = this.#record(delivery);
    mail.writing += 1;
    let end: Promise<unknown> | undefined;
    try {
      await write(
        async (saved) => {
          copy.state = "answered";
          mail.writing += 1;
          try {
            await saved;
            if (!delivery.sessionOpen()) this.#writtenAfterClose.add(key);
          } finally {
            mail.writing -= 1;
            if (mail.endsOnceWritten && delivery.sessionOpen()) this.#endOnceWritten(mail);
          }
        },
        this.#copiesOf(key) > 0 || this.#host.mayBeRepeat?.(message.identity) === true
      );
    } catch (error) {
      end = endOfHold(error);
      this.#refused(key, copy, error);
      throw error;
    } finally {
      mail.writing -= 1;
      if (end === undefined) letGo();
      else void end.catch((refusal: unknown) => this.#refused(key, copy, refusal)).then(letGo);
    }
    if (!delivery.sessionOpen()) {
      this.#writtenAfterClose.add(key);
      return;
    }
    if (mail.finished) {
      mail.waiting.delete(key);
      this.#endOnceWritten(mail);
      return;
    }
    mail.endsOnceWritten = false;
    this.#stop(mail);
    this.#forget(topic, key);
  }

  #failed(delivery: SubagentDelivery, error: unknown): void {
    if (!delivery.sessionOpen()) {
      delivery.refuse();
      return;
    }
    if (childRefusalOf(error) !== "at-work") delivery.failed(error);
    if (this.#mail.get(delivery.topic)?.endsOnceWritten === true) {
      this.#endOnceWritten(this.#record(delivery));
    }
    if (this.#notForSubagent(delivery)) return;
    const mail = this.#record(delivery);
    if (
      !mail.endsOnceWritten &&
      mail.step === undefined &&
      delivery.subagent?.attached() !== true
    ) {
      this.#arm(mail, "limit", SUBAGENT_LIMIT_MS, () => this.#endOnceWritten(mail));
    }
    delivery.refuse();
  }

  #forget(topic: string, key: string): void {
    const mail = this.#mail.get(topic);
    if (mail === undefined) return;
    mail.waiting.delete(key);
    if (mail.ended || mail.waiting.size > 0) return;
    this.#stop(mail);
    this.#mail.delete(topic);
  }

  #hold(mail: SubagentMail, delivery: SubagentDelivery): void {
    const { key } = delivery.message;
    mail.waiting.set(key, delivery.message);
    mail.held.set(key, [...(mail.held.get(key) ?? []), delivery]);
    this.#gather(mail);
  }

  #answer(mail: SubagentMail, { key }: SubagentMessage): void {
    mail.waiting.delete(key);
    for (const { taken } of mail.held.get(key) ?? []) taken();
    this.#possibleCopies.delete(key);
    mail.held.delete(key);
  }

  #handOver(mail: SubagentMail): void {
    for (const [key, message] of mail.waiting) {
      if (mail.card.has(key)) continue;
      this.#mailOf(mail.topic, mail.name).waiting.set(key, message);
      for (const { refuse } of mail.held.get(key) ?? []) refuse();
      mail.waiting.delete(key);
      mail.held.delete(key);
    }
  }

  #endOnceWritten(mail: SubagentMail): void {
    if (mail.ended) return;
    mail.endsOnceWritten = mail.writing > 0;
    if (mail.endsOnceWritten) return;
    mail.ended = true;
    mail.refusedUntil = performance.now() + LISTENER_LONGEST_WAIT_MS;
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
    for (const message of mail.waiting.values()) {
      if (this.#delivered(message)) this.#answer(mail, message);
    }
    let messages = [...mail.waiting.values()];
    const repeated = messages.filter(
      ({ identity, key }) =>
        this.#copiesOf(key) > 0 ||
        this.#atSubagent.has(key) ||
        this.#host.mayBeRepeat?.(identity)
    );
    if (repeated.length > 0) messages = repeated;
    mail.card = new Set(messages.map(({ key }) => key));
    let stands = true;
    if (messages.length > 0) {
      const notice = endedSubagentNotice({
        subagent: mail.name,
        messages,
        told: mail.told,
        sessionFile: this.#host.sessionFile(),
        mayBeRepeat: repeated.length > 0,
      });
      const childSaveProof = process.env.LEGION_HOST_RECORDS_PROOF_DIR;
      if (childSaveProof !== undefined) {
        try {
          appendChildSaveProof(`${childSaveProof}/child-save-groups.jsonl`, `${JSON.stringify({ at: Date.now(), pid: process.pid, step: "tell-group", topic: mail.topic, messages: messages.map(({ key, identity }) => ({ key, identity })) })}\n`);
        } catch {
          // A missing observer row refuses the fixture; it must not change the production tell.
        }
      }
      stands = await this.#host.tell(notice, messages);
      mail.told ||= stands;
    }
    if (stands) for (const message of messages) this.#answer(mail, message);
    mail.card = new Set();
    mail.step = undefined;
    const kept = this.#keptForParent.get(mail.topic) === mail;
    if (!kept && this.#mail.get(mail.topic) !== mail) {
      this.#toldAfterReturn.delete(mail);
      this.#handOver(mail);
    } else if (mail.waiting.size > 0) this.#gather(mail, stands ? undefined : SUBAGENT_LIMIT_MS);
    else if (kept) this.#keptForParent.delete(mail.topic);
    else this.#awaitQuiet(mail);
  }

  #awaitQuiet(mail: SubagentMail): void {
    const epoch = this.#host.connectedEpoch();
    this.#arm(mail, "quiet", QUIET_MS, () => {
      const quiet =
        epoch !== undefined &&
        this.#host.connectedEpoch() === epoch &&
        !this.#keptForParent.has(mail.topic);
      if (quiet) this.#host.release(mail.topic);
      else this.#awaitQuiet(mail);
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
