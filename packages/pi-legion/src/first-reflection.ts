import { randomUUID } from "node:crypto";
import { grownFold } from "@legion/pi-shared/grown-fold";
import { hostAgentRegistry } from "@legion/pi-shared/host-agent-registry";
import type {
  BeforeAgentStartResult,
  SessionContext,
  SessionReducer,
} from "@legion/pi-shared/pi-types";
import { readOnce } from "@legion/pi-shared/read-once";
import { readReducer } from "@legion/pi-shared/session-reducers";
import { logger } from "@oh-my-pi/pi-utils";

/** The entry that records the outcome of a session's first-task reflection. */
export const FIRST_REFLECTION_ENTRY = "legion-first-reflection";
const armAttribute = "legion.arms=";
// Both native reflect backends return this text when they have no result.
const emptyNativeReflection = "No relevant information found to reflect on.";

type ReflectionStatus = "ok" | "empty" | "error" | "timeout";

function reflectionRecord(status: ReflectionStatus, text = ""): BeforeAgentStartResult {
  return {
    message: {
      customType: FIRST_REFLECTION_ENTRY,
      content: status === "ok" ? JSON.stringify({ memoryReflection: text }) : "",
      details: { status },
      display: false,
      attribution: "agent",
    },
  };
}

export function hasMemoryArm(attributes: string | undefined): boolean {
  const member = attributes?.split(",").find((part) => part.startsWith(armAttribute));
  if (member === undefined) return false;
  try {
    return decodeURIComponent(member.slice(armAttribute.length))
      .split(",")
      .includes("memory:memory");
  } catch {
    return false;
  }
}

function hasTask(entry: unknown): boolean {
  if (!entry || typeof entry !== "object" || !("type" in entry)) return false;
  if (entry.type === "custom_message") {
    return (
      ("customType" in entry && entry.customType === FIRST_REFLECTION_ENTRY) ||
      ("startedTurn" in entry &&
        entry.startedTurn === true &&
        "attribution" in entry &&
        entry.attribution === "user")
    );
  }
  if (entry.type !== "message" || !("message" in entry)) return false;
  const { message } = entry;
  return !!message && typeof message === "object" && "role" in message && message.role === "user";
}

/** Whether the branch holds a task: a user message, a turn a person started, or the record of a first-task reflection. */
export const FIRST_TASK: SessionReducer<{ given: boolean }, boolean> = {
  id: "pi-legion.first-task",
  version: 1,
  scope: "path",
  retains:
    "whether the branch holds a user message, a turn a person started or a first-task reflection",
  init: () => ({ given: false }),
  step(state, entry) {
    if (!state.given) state.given = hasTask(entry);
  },
  read: (state) => state.given,
  validate: (state): state is { given: boolean } =>
    typeof state === "object" &&
    state !== null &&
    "given" in state &&
    typeof state.given === "boolean",
};

export function firstReflection() {
  let prepared:
    | { sessionId: string; prompt: string; result: Promise<BeforeAgentStartResult | undefined> }
    | undefined;
  return (prompt: string, context: SessionContext) => {
    const manager = context.sessionManager;
    if (!prompt.trim() || manager.getBranch === undefined) return undefined;
    if (readReducer(manager, FIRST_TASK, undefined)) {
      prepared = undefined;
      return undefined;
    }
    const sessionId = manager.getSessionId();
    if (prepared?.sessionId === sessionId && prepared.prompt === prompt) return prepared.result;
    const session = hostAgentRegistry
      ?.global()
      .list()
      .find(
        (agent) =>
          agent.kind === "main" && agent.session?.sessionManager.getSessionId() === sessionId
      )?.session;
    if (!session?.hasBuiltInTool?.("reflect")) return undefined;
    const tool = session.getToolForEvalBridge?.("reflect");
    if (!tool) return undefined;

    // Oh My Pi can discard and repeat preparation before committing a turn.
    // Reuse the result for that prompt until it appears in the session.
    const result = (async (): Promise<BeforeAgentStartResult | undefined> => {
      const signal = AbortSignal.timeout(25_000);
      try {
        const reply = await tool.execute(randomUUID(), { query: prompt }, signal);
        if (signal.aborted) return reflectionRecord("timeout");
        if (reply.isError) {
          logger.warn("Legion's first-task reflect tool reported an error");
          return reflectionRecord("error");
        }
        const text = reply.content
          .flatMap((block) => (block.type === "text" && block.text ? [block.text] : []))
          .join("\n")
          .trim();
        return !text || text === emptyNativeReflection
          ? reflectionRecord("empty")
          : reflectionRecord("ok", text);
      } catch (error) {
        const status = signal.aborted ? "timeout" : "error";
        logger.warn("Legion could not reflect on the first task", {
          status,
          error: error instanceof Error ? error.name : typeof error,
        });
        return reflectionRecord(status);
      }
    })();
    prepared = { sessionId, prompt, result };
    return result;
  };
}

interface ReflectionMessage {
  readonly role: "user";
  readonly attribution: "agent";
  readonly content: string;
  readonly timestamp: number;
}

interface ReflectionProjection {
  readonly message?: ReflectionMessage;
}

const projectReflection = readOnce<ReflectionProjection>((value) => {
  if (
    !("role" in value) ||
    value.role !== "custom" ||
    !("customType" in value) ||
    value.customType !== FIRST_REFLECTION_ENTRY
  ) {
    return undefined;
  }
  const details = "details" in value ? value.details : undefined;
  if (
    typeof details === "object" &&
    details !== null &&
    "status" in details &&
    details.status !== "ok"
  ) {
    return {};
  }
  const content = "content" in value ? value.content : undefined;
  const timestamp = "timestamp" in value ? value.timestamp : undefined;
  if (typeof content !== "string" || typeof timestamp !== "number") return {};
  // The host treats custom messages as developer instructions. Keep the journal
  // entry as it is and send the recalled text at conversation level.
  return { message: { role: "user", attribution: "agent", content, timestamp } };
});

const reflectionsIn = grownFold(
  () => ({
    index: 0,
    found: [] as { index: number; message: ReflectionMessage | undefined }[],
  }),
  (walk, value) => {
    const index = walk.index;
    walk.index += 1;
    if (typeof value !== "object" || value === null) return;
    const reflection = projectReflection(value);
    if (reflection) walk.found.push({ index, message: reflection.message });
  }
);

export function reflectionContext(messages: readonly unknown[], memoryArm: boolean) {
  const { found } = reflectionsIn(messages);
  if (found.length === 0) return undefined;
  const context = messages.slice();
  for (const { index, message } of found.toReversed()) {
    if (memoryArm && message) context[index] = message;
    else context.splice(index, 1);
  }
  return { messages: context };
}
