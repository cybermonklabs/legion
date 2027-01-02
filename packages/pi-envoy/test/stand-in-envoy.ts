import { agentStreamControlSubject, agentStreamFramesSubject } from "@legion/contracts";
import type { NativeBuild } from "@legion/envoy-client/host/native-build";
import type {
  SessionMailOpening,
  TokenPathRequest,
  TopicChange,
} from "@legion/envoy-client/host/session-transport";
import type { NatsToken } from "@legion/envoy-client/nats-credential";
import { pathToken } from "@legion/envoy-client/test/path-token";
import { type RoleAnswer, StandInLibrary } from "@legion/envoy-client/test/stand-in-library";
import { natsState, publish } from "./listener-stand-in";

class PublishingLibrary extends StandInLibrary {
  constructor(
    options: SessionMailOpening,
    roleAnswer: () => RoleAnswer | undefined,
    readonly list: Set<string>
  ) {
    super(options, roleAnswer);
  }

  override change(changes: readonly TopicChange[]): void {
    super.change(changes);
    for (const { kind, topic } of changes) {
      if (kind === "follow") this.list.add(topic);
      else this.list.delete(topic);
    }
  }

  override followed(): ReadonlySet<string> {
    return this.list;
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
  session = "";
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
        const list = this.#lists.get(options.session) ?? new Set();
        this.#lists.set(options.session, list);
        const library = new PublishingLibrary(options, () => this.roleAnswer, list);
        this.libraries.push(library);
        natsState.libraries.push(library);
        return library;
      },
      broker: (request, asked) => {
        this.requests.push(request);
        const session = this.session === "" ? asked : this.session;
        return {
          trade: async () => {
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
