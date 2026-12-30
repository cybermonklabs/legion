import { agentStreamFramesSubject } from "@legion/contracts";
import type {
  HostWord,
  NativePath,
  RoleName,
  SessionMail,
  SessionMailOpening,
  SessionNews,
  TakeOrder,
  TokenPathRequest,
  TopicChange,
} from "@legion/envoy-client/host/session-transport";
import type { NatsToken } from "@legion/envoy-client/nats-credential";
import { pathToken } from "@legion/envoy-client/test/path-token";

const NOTHING_NEW: SessionNews = { answered: [], refused: [], takenOff: [], takenOn: [] };

export class StandInLibrary implements SessionMail {
  readonly changes: TopicChange[] = [];
  readonly frames: string[] = [];
  readonly wanted: { readonly role: string; readonly previous: string | undefined }[] = [];
  readonly taken: string[] = [];
  readonly released: string[] = [];
  isClosed = false;
  hasEnded = false;
  isConnected = true;
  order: TakeOrder = () => undefined;
  readonly #life = new AbortController();

  constructor(readonly options: SessionMailOpening) {
    void this.signIn();
  }

  async signIn(): Promise<void> {
    await this.options.signIn(this.#life.signal).catch(() => undefined);
  }

  change(changes: readonly TopicChange[]): void {
    this.changes.push(...changes);
  }

  status() {
    return { nothingMissingAt: new Map<string, number>() };
  }

  sendFrame(frame: Uint8Array): boolean {
    if (this.isConnected) this.frames.push(new TextDecoder().decode(frame));
    return this.isConnected;
  }

  onOrder(take: TakeOrder): void {
    this.order = take;
  }

  want({ role }: RoleName, previous?: string): void {
    this.wanted.push({ role, previous });
  }

  take(role: RoleName): void {
    this.taken.push(role.role);
    this.options.host.tell(role, { kind: "held" });
  }

  async release({ role }: RoleName): Promise<"taken"> {
    this.released.push(role);
    return "taken";
  }

  async holder(): Promise<"not-known"> {
    return "not-known";
  }

  async close(): Promise<void> {
    this.isClosed = true;
    this.#life.abort();
  }

  async end() {
    this.hasEnded = true;
    return { handled: [] };
  }

  give(id: string, raw: string): Promise<HostWord> {
    const answered = Promise.withResolvers<HostWord>();
    const envelope = JSON.parse(raw);
    void this.options.host.give({
      kind: "message",
      mail: {
        message_id: id,
        first_at: Date.now(),
        publication_digest: `digest-${id}`,
        origin_subject: envelope.topic,
        origin_project: "project-a",
        body: raw,
      },
      envelope,
      answer: answered.resolve,
    });
    return answered.promise;
  }

  save(news: Partial<SessionNews>): Promise<void> {
    return this.options.host.save({ ...NOTHING_NEW, ...news });
  }
}

export class StandInEnvoy {
  readonly libraries: StandInLibrary[] = [];
  readonly requests: TokenPathRequest[] = [];
  readonly #answers = new Map<string, string[]>();
  #path: "native" | "legacy";
  #held: NatsToken | undefined;
  #tokens = 0;

  constructor(path: "native" | "legacy" = "native") {
    this.#path = path;
  }

  readonly nativePath: NativePath = {
    openSessionMail: (options) => {
      const library = new StandInLibrary(options);
      this.libraries.push(library);
      return library;
    },
    broker: (request) => {
      this.requests.push(request);
      return {
        trade: async () => {
          this.#tokens += 1;
          this.#held = pathToken(`token-${this.#tokens}`, this.#path);
          return this.#held;
        },
        held: () => this.#held,
        drop: () => {
          this.#held = undefined;
        },
        admitted: () => undefined,
      };
    },
  };

  get library(): StandInLibrary {
    const library = this.libraries.at(-1);
    if (library === undefined) throw new Error("no library runs");
    return library;
  }

  isInUse(): boolean {
    return this.libraries.at(-1)?.isClosed === false;
  }

  order(data: string, inbox?: string): void {
    const answers: string[] = [];
    if (inbox !== undefined) this.#answers.set(inbox, answers);
    this.library.order(
      new TextEncoder().encode(data),
      inbox === undefined
        ? undefined
        : (answer) => {
            answers.push(new TextDecoder().decode(answer));
            return true;
          }
    );
  }

  sent(subject: string): readonly string[] {
    return [
      ...(this.#answers.get(subject) ?? []),
      ...this.libraries.flatMap(({ options, frames }) =>
        agentStreamFramesSubject(options.session) === subject ? frames : []
      ),
    ];
  }

  async moveToRelay(): Promise<void> {
    this.#path = "legacy";
    this.#held = undefined;
    await this.library.signIn();
  }
}
