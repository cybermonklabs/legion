import {
  agentStreamControlSubject,
  agentStreamFramesSubject,
  roleClaimKey,
} from "@legion/contracts";
import type { RoleReleaseMode } from "@legion/contracts/envoy-native";
import type { NativeBuild } from "@legion/envoy-client/host/native-build";
import type {
  RoleName,
  SessionMailOpening,
  TakeOrder,
  TokenPathRequest,
  TopicChange,
} from "@legion/envoy-client/host/session-transport";
import type { NatsToken } from "@legion/envoy-client/nats-credential";
import { pathToken } from "@legion/envoy-client/test/path-token";
import { type RoleAnswer, StandInLibrary } from "@legion/envoy-client/test/stand-in-library";
import { natsState, publish } from "./listener-stand-in";
import type { RoleStore } from "./role-store";

export class PublishingLibrary extends StandInLibrary {
  readonly #early: Parameters<TakeOrder>[] = [];
  closesAfter: Promise<void> | undefined;
  onChange: (changes: readonly TopicChange[]) => void = () => undefined;
  #takesOrders = false;

  constructor(
    options: SessionMailOpening,
    roleAnswer: () => RoleAnswer | undefined,
    readonly list: Set<string>,
    readonly roles: RoleStore | undefined
  ) {
    super(options, () => (roles === undefined ? roleAnswer() : undefined));
  }

  // The host drops an order that comes before its connection stands, and a server sends none then.
  readonly takeOrder: TakeOrder = (...order) => {
    if (this.#takesOrders) this.order(...order);
    else this.#early.push(order);
  };

  override onOrder(take: TakeOrder): void {
    super.onOrder(take);
    void this.signedIn.then(() => {
      this.#takesOrders = true;
      for (const order of this.#early.splice(0)) take(...order);
    });
  }

  #askStore(role: RoleName, soft: boolean, previous?: string): void {
    const { host, process, session } = this.options;
    const isClosed = () => this.isClosed;
    void this.roles?.ask(
      { role: roleClaimKey(role.project, role.role), session, process, soft, previous },
      {
        get isClosed() {
          return isClosed();
        },
        tell: (answer) => host.tell(role, answer),
      }
    );
  }

  override want(role: RoleName, previous?: string): void {
    super.want(role, previous);
    this.#askStore(role, true, previous);
  }

  override take(role: RoleName, seen?: bigint): void {
    super.take(role, seen);
    this.#askStore(role, false);
  }

  override async release(role: RoleName, mode: RoleReleaseMode): Promise<"taken" | "going-on"> {
    const { process, session } = this.options;
    const answer = await super.release(role, mode);
    const name = roleClaimKey(role.project, role.role);
    return (await this.roles?.release({ role: name, session, process })) ?? answer;
  }

  override change(changes: readonly TopicChange[]): void {
    super.change(changes);
    this.onChange(changes);
    for (const { kind, topic } of changes) {
      if (kind === "follow") this.list.add(topic);
      else this.list.delete(topic);
    }
  }

  override followed(): ReadonlySet<string> {
    return this.list;
  }

  override async close(): Promise<void> {
    await super.close();
    this.roles?.lapse(this.options.process, this.options.session);
    await this.closesAfter;
  }

  override sendFrame(frame: Uint8Array): boolean {
    const isSent = super.sendFrame(frame);
    if (isSent) publish(agentStreamFramesSubject(this.options.session), frame);
    return isSent;
  }
}

export class StandInEnvoy {
  readonly libraries: StandInLibrary[] = [];
  readonly requests: TokenPathRequest[] = [];
  readonly #lists = new Map<string, Set<string>>();
  roleAnswer: RoleAnswer | undefined = { kind: "held" };
  roles: RoleStore | undefined;
  session = "";
  storesLists = false;
  onChange: (session: string, changes: readonly TopicChange[]) => void = () => undefined;
  #held: NatsToken | undefined;
  #tokens = 0;
  #scope = "named";
  #tradesAfter: Promise<void> | undefined;

  constructor(
    readonly path: "native" | "legacy" = "native",
    readonly carriesOutRemovals = true
  ) {}

  get nativePath(): NativeBuild {
    return {
      removalRequestsAndReports: this.carriesOutRemovals,
      openSessionMail: (options) => {
        const list = this.listOf(options.session);
        const library = new PublishingLibrary(options, () => this.roleAnswer, list, this.roles);
        library.onChange = (changes) => this.onChange(options.session, changes);
        this.libraries.push(library);
        natsState.libraries.push(library);
        if (this.storesLists) library.listStored();
        return library;
      },
      broker: (request, asked) => {
        let hasAsked = false;
        const session = this.session === "" ? asked : this.session;
        return {
          trade: async () => {
            if (!hasAsked) this.requests.push(request);
            hasAsked = true;
            if (this.#tradesAfter !== undefined) await this.#tradesAfter;
            const held = this.#heldBy(session) ?? this.#newToken(session);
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

  listOf(session: string): Set<string> {
    const list = this.#lists.get(session) ?? new Set();
    this.#lists.set(session, list);
    return list;
  }

  #heldBy(session: string): NatsToken | undefined {
    return this.#held?.session === session ? this.#held : undefined;
  }

  #newToken(session: string): NatsToken {
    const { token, ...made } = pathToken(this.#nextToken(), this.path);
    const authority = token.authority && { ...token.authority, scope: this.#scope };
    return { ...made, token: { ...token, authority }, session };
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

  order(data: string, inbox?: string): void {
    const controls = natsState.controls.get(
      agentStreamControlSubject(this.library.options.session)
    );
    controls?.push(data, inbox);
  }

  async signInAgain(scope = "named", after?: Promise<void>): Promise<void> {
    this.#scope = scope;
    this.#tradesAfter = after;
    this.#held = undefined;
    await this.library.signIn();
  }
}
