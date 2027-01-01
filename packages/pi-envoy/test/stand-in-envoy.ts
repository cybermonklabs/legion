import { agentStreamFramesSubject } from "@legion/contracts";
import type {
  HostWord,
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
import type { NativeBuild } from "../src/session-way";
import { natsState } from "./listener-stand-in";

type GivenMessage = Extract<
  Parameters<SessionMailOpening["host"]["give"]>[0],
  { readonly kind: "message" }
>;

type RoleAnswer = Parameters<SessionMailOpening["host"]["tell"]>[1] | "none";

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
  endsAfter: Promise<void> | undefined;
  order: TakeOrder = () => undefined;
  #claimed: RoleName | undefined;
  readonly #stored = Promise.withResolvers<void>();
  readonly ready = this.#stored.promise;
  readonly #life = new AbortController();
  readonly #connections: { readonly close: () => Promise<void> }[] = [];

  constructor(
    readonly options: SessionMailOpening,
    readonly roleAnswer: () => RoleAnswer
  ) {
    void this.signIn();
  }

  async signIn(): Promise<void> {
    const signedIn = await this.options.signIn(this.#life.signal).catch(() => undefined);
    if (signedIn === undefined) return;
    if (this.isClosed) await signedIn.connection.close();
    else this.#connections.push(signedIn.connection);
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

  answerClaim(answer: RoleAnswer): void {
    if (this.#claimed !== undefined && answer !== "none")
      this.options.host.tell(this.#claimed, answer);
  }

  #claim(role: RoleName): void {
    this.#claimed = role;
    this.answerClaim(this.roleAnswer());
  }

  want(role: RoleName, previous?: string): void {
    this.wanted.push({ role: role.role, previous });
    this.#claim(role);
  }

  take(role: RoleName): void {
    this.taken.push(role.role);
    this.#claim(role);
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
    await Promise.all(this.#connections.splice(0).map((connection) => connection.close()));
  }

  async end() {
    this.hasEnded = true;
    await this.endsAfter;
    await this.close();
    return { handled: [] };
  }

  give(
    id: string,
    raw: string,
    more: Partial<Pick<GivenMessage, "ciWithoutText" | "from">> = {}
  ): Promise<HostWord> {
    const answered = Promise.withResolvers<HostWord>();
    const envelope = JSON.parse(raw);
    void this.options.host.give({
      ...more,
      kind: "message",
      mail: {
        session: this.options.session,
        seq: 1n,
        before: 0n,
        log_id: "log-a",
        log_seq: 1n,
        list_seq: 0n,
        message_id: id,
        kind: "message",
        first_at: Date.now(),
        publication_digest: `digest-${id}`,
        publisher: "publisher-a",
        mention_dedupe_keys: new Map(),
        origin_subject: envelope.topic,
        origin_project: "project-a",
        body: raw,
      },
      envelope,
      answer: answered.resolve,
    });
    return answered.promise;
  }

  listStored(): void {
    this.#stored.resolve();
  }

  save(news: Partial<SessionNews>): Promise<void> {
    return this.options.host.save({ ...NOTHING_NEW, ...news });
  }
}

export class StandInEnvoy {
  readonly libraries: StandInLibrary[] = [];
  readonly requests: TokenPathRequest[] = [];
  readonly #answers = new Map<string, string[]>();
  roleAnswer: RoleAnswer = { kind: "held" };
  session = "";
  #path: "native" | "legacy";
  #held: NatsToken | undefined;
  #tokens = 0;

  constructor(
    path: "native" | "legacy" = "native",
    readonly carriesOutRemovals = true
  ) {
    this.#path = path;
  }

  get nativePath(): NativeBuild {
    return {
      removalRequestsAndReports: this.carriesOutRemovals,
      openSessionMail: (options) => {
        const library = new StandInLibrary(options, () => this.roleAnswer);
        this.libraries.push(library);
        return library;
      },
      broker: (request) => {
        this.requests.push(request);
        const { session } = this;
        return {
          trade: async () => {
            const held = this.#heldBy(session) ?? {
              ...pathToken(this.#nextToken(), this.#path),
              session,
            };
            this.#held = held;
            return held;
          },
          held: (asked) => this.#heldBy(asked),
          drop: () => {
            this.#held = undefined;
          },
          admitted: () => undefined,
        };
      },
    };
  }

  #heldBy(session: string): NatsToken | undefined {
    return this.#held?.session === session ? this.#held : undefined;
  }

  #nextToken(): string {
    this.#tokens += 1;
    return `token-${this.#tokens}`;
  }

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
    const { library } = this;
    library.order(
      new TextEncoder().encode(data),
      inbox === undefined
        ? undefined
        : (answer) => {
            if (library.isClosed || !library.isConnected) return false;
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

  async moveToNative(): Promise<void> {
    this.#path = "native";
    this.#held = undefined;
    await natsState.connections
      .at(-1)
      ?.reconnect()
      .catch(() => undefined);
  }
}
