import { agentStreamFramesSubject } from "@legion/contracts";
import type { NativeBuild } from "@legion/envoy-client/host/native-build";
import type { TokenPathRequest } from "@legion/envoy-client/host/session-transport";
import type { NatsToken } from "@legion/envoy-client/nats-credential";
import { pathToken } from "@legion/envoy-client/test/path-token";
import { type RoleAnswer, StandInLibrary } from "@legion/envoy-client/test/stand-in-library";
import { natsState } from "./listener-stand-in";

export class StandInEnvoy {
  readonly libraries: StandInLibrary[] = [];
  readonly requests: TokenPathRequest[] = [];
  readonly #answers = new Map<string, string[]>();
  roleAnswer: RoleAnswer | undefined = { kind: "held" };
  session = "";
  place: number | null = null;
  #path: "native" | "legacy";
  #held: NatsToken | undefined;
  #tokens = 0;
  #scope = "named";
  #tradesAfter: Promise<void> | undefined;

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
    const { token, ...made } = pathToken(this.#nextToken(), this.#path, "", this.place);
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

  async signInAgain(scope = "named", after?: Promise<void>): Promise<void> {
    this.#scope = scope;
    this.#tradesAfter = after;
    this.#held = undefined;
    await this.library.signIn();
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
