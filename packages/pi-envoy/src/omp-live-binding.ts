export interface OmpLiveLeft {
  readonly left: string;
  readonly at: number;
  readonly file?: string;
}

export interface OmpLiveAgent {
  readonly kind?: "main" | "sub";
  readonly id?: string;
  readonly parentId?: string;
}

export interface OmpLiveProgress {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly partialResult: unknown;
  readonly at: number;
}

export interface OmpLiveBinding {
  sessionStarted(
    agent: OmpLiveAgent | undefined,
    session: string,
    subagent: boolean,
    entries?: () => readonly unknown[] | undefined,
    openedAt?: () => number | undefined,
    entry?: (entryId: string) => unknown
  ): void;
  beforeSwitch(
    agent: OmpLiveAgent | undefined,
    session: string,
    branch: boolean,
    at: number,
    file?: string
  ): void;
  switched(
    agent: OmpLiveAgent | undefined,
    session: string,
    reason: unknown
  ): OmpLiveLeft | undefined;
  branched(agent: OmpLiveAgent | undefined, session: string): OmpLiveLeft | undefined;
  served(agent: OmpLiveAgent | undefined, session: string): void;
  toolStarted(
    agent: OmpLiveAgent | undefined,
    session: string,
    event: { readonly toolCallId: string }
  ): void;
  toolUpdated(
    agent: OmpLiveAgent | undefined,
    session: string,
    event: {
      readonly toolCallId: string;
      readonly toolName: unknown;
      readonly partialResult: unknown;
    }
  ): void;
  toolEnded(
    agent: OmpLiveAgent | undefined,
    session: string,
    event: { readonly toolCallId: string }
  ): void;
  beforeAgentStart(agent: OmpLiveAgent | undefined, event: { readonly reason?: unknown }): void;
  agentStarted(agent: OmpLiveAgent | undefined, session: string): void;
  agentEnded(
    agent: OmpLiveAgent | undefined,
    event: {
      readonly willContinue?: unknown;
      readonly messages?: readonly {
        readonly role?: unknown;
        readonly stopReason?: unknown;
        readonly completedAt?: unknown;
        readonly content?: unknown;
      }[];
    }
  ): void;
  frame(data: unknown, at: number, hostFile?: string): void;
  messageEnded(agent: OmpLiveAgent | undefined, message: unknown): void;
  dropped(session: string): void;
  cut(
    left: OmpLiveLeft,
    jobs: readonly {
      readonly id: string;
      readonly agentId?: string;
      readonly status: string;
      readonly startTime?: number;
    }[]
  ): void;
  stop(): void;
}
