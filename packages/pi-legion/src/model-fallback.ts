import { messageFor } from "@legion/envoy-client/errors";
import type {
  AgentEndEvent,
  AgentEndMessage,
  HostModel,
  SessionContext,
} from "@legion/pi-shared/pi-types";
import {
  classifyProviderTurn,
  classifyTurnEnd,
  lastAssistantMessage,
  type ProviderTurnOutcome,
} from "@legion/pi-shared/provider-refusal";
import { createRunEnds, turnGoesOn } from "./turn-end";

export interface ModelFallbackContext {
  readonly models?: SessionContext["models"];
}

export interface ModelFallbackDeps {
  readonly log: {
    readonly warn: (message: string, context?: Record<string, unknown>) => void;
  };
}

export interface ModelFallback {
  readonly runStarted: () => void;
  readonly replyFinalized: (reply: AgentEndMessage, ctx: ModelFallbackContext) => void;
  readonly stopPassed: (lastAssistantMessage: unknown) => void;
  readonly turnSettled: (event: AgentEndEvent, ctx: ModelFallbackContext) => void;
}

const KEPT_REFUSED_ROUTES = 16;

const replyKey = (reply: AgentEndMessage): string =>
  `${reply.provider}/${reply.model}@${reply.timestamp}`;

const recordable = (
  outcome: ProviderTurnOutcome
): outcome is Extract<ProviderTurnOutcome, { kind: "content-filter" }> =>
  outcome.kind === "content-filter" && outcome.category !== "cyber_policy";

export function createModelFallback(deps: ModelFallbackDeps): ModelFallback {
  const runEnds = createRunEnds();
  let lastEndSettled = false;
  const refusedRoutes = new Map<string, HostModel>();

  const settled = (event: AgentEndEvent, ctx: ModelFallbackContext): void => {
    const outcome = classifyTurnEnd(event);
    if (!recordable(outcome)) return;
    const reply = lastAssistantMessage(event);
    const key = reply === undefined ? undefined : replyKey(reply);
    const route = key === undefined ? undefined : refusedRoutes.get(key);
    if (key !== undefined) refusedRoutes.delete(key);
    const models = ctx.models;
    if (models?.recordFailure === undefined) {
      deps.log.warn("legion: a content filter refused this turn and this host records no failure");
      return;
    }
    if (route === undefined) {
      deps.log.warn("legion: a content filter refused this turn and the host showed no route");
      return;
    }
    const text = reply?.errorMessage?.trim();
    const category = outcome.category === undefined ? "" : ` (${outcome.category})`;
    models.recordFailure(route, {
      reason: text === undefined || text === "" ? `content filter${category}` : text,
    });
  };

  return {
    runStarted: runEnds.started,
    replyFinalized: (reply, ctx) => {
      if (ctx.models?.recordFailure === undefined) return;
      if (!recordable(classifyProviderTurn(reply))) return;
      const route = ctx.models.current();
      if (route === undefined) return;
      refusedRoutes.set(replyKey(reply), route);
      const oldest = refusedRoutes.keys().next().value;
      if (refusedRoutes.size > KEPT_REFUSED_ROUTES && oldest !== undefined) {
        refusedRoutes.delete(oldest);
      }
    },
    stopPassed: runEnds.stopPassed,
    turnSettled: (event, ctx) => {
      const end = runEnds.ended(event);
      if (end === "republished" && lastEndSettled) return;
      const goesOn = turnGoesOn(event);
      lastEndSettled = !goesOn;
      if (goesOn || end === "no-reply") return;
      try {
        settled(event, ctx);
      } catch (error) {
        deps.log.warn("legion: the model fallback runner failed to record a refusal", {
          error: messageFor(error),
        });
      }
    },
  };
}
