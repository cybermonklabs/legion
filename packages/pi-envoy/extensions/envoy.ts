import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, delimiter, dirname, join, resolve } from "node:path";
import { setImmediate } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_WATCH_INTERVAL_MS,
  type AgentStreamCommand,
  type AgentStreamControlMessage,
  type AgentStreamInterruptAnswer,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  DELIVERY_CAPABILITIES,
  type DeliveryCapability,
  GITHUB_TOPIC_PREFIX,
  githubNamedOnlyKind,
  LISTENER_CALL_ATTEMPTS,
  LISTENER_CALL_RETRY_DELAY_MS,
  LISTENER_CALL_TIMEOUT_MS,
  legacyAgentSubject,
  legacyTwin,
  normalizeSubscriptionTopic,
  type OpenAsk,
  type OpenAsksResponse,
  parseAgentStreamHistoryRequest,
  parseAgentStreamInterrupt,
  ROLE_TOPIC_PREFIX,
  SHELL_INPUT_CAPABILITY,
  slackTopicChannel,
  topicForms,
  topicNamesGithubKind,
  zodSchemaApi,
} from "@legion/contracts";
import { MOVED_ACCEPTED_SEND_REPLY, shellCommandFrom } from "@legion/contracts/agent-stream";
import { goTrimSpace } from "@legion/contracts/go-blank";
import {
  type BrokerSessionName,
  forgetBrokerSession,
} from "@legion/envoy-client/broker-credential";
import {
  type CloseRefusal,
  type ConsumerDelivery,
  type ConsumerFrame,
  type ConsumerGapNotice,
  createConsumerDelivery,
  FOLLOW_CLOCK_ALLOWANCE_MS,
  gapNoticeText,
  type RefusalClass,
} from "@legion/envoy-client/consumer-delivery";
import {
  createDeliveryDedupe,
  type DedupeIdentity,
  DedupeIdentitySchema,
  type DeliveryClaim,
  type DeliveryReplyArgs,
  type DispatchDelivery,
  inboundTimestamp,
  postDeliveryReply,
  type RenderInboundResult,
  renderInbound,
  renderWithWholeBody,
  senderLabel,
  WHOLE_BODY_TIMEOUT_MS,
  type WholeBody,
  wholeCarriedBody,
} from "@legion/envoy-client/delivery";
import {
  closeReplayedRemoval,
  createDeliveryLedger,
  type DeliveryLedger,
  envoyNoticeText,
  failureNoticeFields,
  ledgerIdentity,
  releasedOnResume,
  storedText,
} from "@legion/envoy-client/delivery-ledger";
import {
  type ActiveDispatchConfig,
  activeDispatchSettings,
} from "@legion/envoy-client/dispatch-config";
import { defaultExec } from "@legion/envoy-client/dispatch-cwd";
import {
  dispatchFirstSkillFile,
  readDispatchFirstContext,
} from "@legion/envoy-client/dispatch-first";
import {
  DispatchServiceError,
  DispatchWriteLandedError,
  stillRunningText,
  writeStillRunning,
} from "@legion/envoy-client/dispatch-http";
import { forgetShownPictures, shownPictures } from "@legion/envoy-client/dispatch-picture-tools";
import { pictureAddresses } from "@legion/envoy-client/dispatch-pictures";
import {
  sessionDirectory as dispatchSessionDirectory,
  sessionStateRoot,
  writeAtomically,
} from "@legion/envoy-client/dispatch-session-directory";
import {
  readResultsSince,
  resultsEnd,
  writeSessionTitle,
} from "@legion/envoy-client/dispatch-session-state";
import { askNudgeSetting, type SessionSwitchSetting } from "@legion/envoy-client/envoy-config";
import {
  DEFAULT_TMUX_PLACE_CACHE_MS,
  MIN_PASS_DEADLINE_MS,
  REGISTRATION_SETTLE_MS,
  SHUTDOWN_SETTLE_MS,
} from "@legion/envoy-client/envoy-settings";
import {
  hasErrnoCode,
  LoggableError,
  messageFor,
  natsFailureReason,
} from "@legion/envoy-client/errors";
import type { InboundSubscription } from "@legion/envoy-client/inbound-connection";
import {
  type InboundUnavailable,
  inboundRestoredNoticeText,
  inboundUnavailable,
  inboundUnavailableNoticeText,
  UNREACHED_RETRY_TEXT,
} from "@legion/envoy-client/inbound-outage";
import { connectListenerRelay } from "@legion/envoy-client/listener-relay";
import { lostAnswers } from "@legion/envoy-client/lost-answer";
import { machineID } from "@legion/envoy-client/machine";
import {
  clientBuild,
  clientConnectionName,
  connectNats,
  NATS_DIAL_PLAN,
  NATS_DIAL_TOKEN_DROPPED,
  type NatsDialHooks,
  type NatsDialPlan,
  natsConnectionOptions,
  natsDialBudget,
} from "@legion/envoy-client/nats-connection";
import { followNatsCredential, keepNatsCredential } from "@legion/envoy-client/nats-credential";
import {
  type RegistrationLane,
  type RegistrationSend,
  RegistrationSessionChangedError,
  type RegistrationVisit,
  registrationLane,
} from "@legion/envoy-client/registration-lane";
import {
  NoRelaySubjectError,
  RegistrationStoppingError,
  refusedTopicsNoticeText,
  registerWithRelay,
} from "@legion/envoy-client/relay-registration";
import {
  type SessionSettings,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionSettings,
} from "@legion/envoy-client/session-settings";
import { postSlackReply } from "@legion/envoy-client/slack-post";
import { openAskAge, sanitizeAskQuestionHead } from "@legion/envoy-client/stale-asks";
import {
  namedShortRegistryRemovals,
  reachesPrivateStreamSubject,
  registrySubscriptionTopics,
  rememberedTopics,
  replayFollowedSubjects,
  shortKeysForRetry,
  subjectsOverlap,
  warningsForNamedTopics,
} from "@legion/envoy-client/stream-topics";
import { readTmuxPlace } from "@legion/envoy-client/tmux-place";
import { createTmuxPlaceCache } from "@legion/envoy-client/tmux-place-cache";
import {
  EnvoyToolOperation,
  envoyToolSpecs,
  keyTakenDetails,
  keyTakenText,
  type MessageMetadataArguments,
  parseEnvoyToolArguments,
  publishConfirmationText,
  publishResultDetails,
  sendConfirmationText,
  sessionsOnMachine,
  toMessageMetadata,
} from "@legion/envoy-client/tool-contract";
import {
  createEnvoyClient,
  EnvoyApiError,
  EnvoyUnansweredError,
  EnvoyUnreachedError,
  expandableSubscriptionTopic,
  expandSubscriptionTopics,
  holderStateOf,
  type Interest,
  isBusUnanswered,
  isTaskSubagentAddress,
  mayActOnRoleRecord,
  mergeInterestSources,
  type SubscribeResult,
  taskSubagentAddress,
  withoutCredentialOncePerSession,
} from "@legion/envoy-client/transport";
import {
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  isUserTurnCandidate,
} from "@legion/pi-shared/accept-user-turn";
import {
  AgentStreamPublisher,
  type AgentStreamSettingsState,
  type DispatchMessageCardDetails,
  modelReference,
} from "@legion/pi-shared/agent-stream";
import { isHandoffPrompt, isSideTurn } from "@legion/pi-shared/context-request";
import {
  liveContext,
  transcriptPictures,
  withDeliveredPictures,
} from "@legion/pi-shared/delivery-pictures";
import { currentSessionID } from "@legion/pi-shared/dispatch-session-id";
import {
  type AcceptedUserTurn,
  HANDLED_ATTEMPT_ENTRY,
  handledAttemptKey,
  handledAttempts,
  handledMessages,
  MOVED_BTW_REFUSAL,
  MOVED_COMMAND_REFUSAL,
  slashCommandFrom,
  type TypedInputOutcome,
  typedInputReply,
} from "@legion/pi-shared/dispatch-user-turn";
import { hostAgentRegistry } from "@legion/pi-shared/host-agent-registry";
import {
  dropInjectedUserTurn,
  endInjectedUserTurns,
  forgetInjectedUserTurns,
  matchInjectedUserTurn,
  messageTag,
  noteInjectedUserTurn,
  noteTypedUserTurn,
} from "@legion/pi-shared/injected-user-turns";
import {
  type EnvoyPluginInterface,
  LOCAL_ENVOY_NOTICE,
  publishEnvoyPluginInterface,
} from "@legion/pi-shared/interface";
import type {
  AgentEndEvent,
  ContentBlock,
  ContextEvent,
  ContextEventResult,
  ContextUsage,
  ImageContent,
  PiApi,
  SessionContext,
  SessionSwitchReason,
  SideTurn,
  ToolResult,
} from "@legion/pi-shared/pi-types";
import { storedTag } from "@legion/pi-shared/read-once";
import {
  type LegionNoticeSubscription,
  type LegionRoleClaim,
  type LegionRoleClaimInstance,
  legionRoleClaimBridge,
  RoleNotHeldError,
} from "@legion/pi-shared/role-claim-bridge";
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping";
import { everyRowSkills } from "@legion/pi-shared/role-skills";
import { dispatchCommandHead } from "@legion/pi-shared/shell-command";
import { CONTROLLER_START_TAG } from "@legion/pi-shared/startup-turn";
import {
  hostAgentRoster,
  type LiveAgentSession,
  liveAgentSession,
  type SessionIdentityContext,
  subagentSessionCheck,
} from "@legion/pi-shared/subagent-session";
import { toolFailure, toolSuccess } from "@legion/pi-shared/tool-result";
import type { UserInputBuiltinCommand } from "@oh-my-pi/pi-coding-agent/extensibility/extensions/send-user-input-handler";
import { logger as hostLogger, postmortem, procmgr, VERSION } from "@oh-my-pi/pi-utils";
import { encode } from "@toon-format/toon";
import { connect, Events, StringCodec } from "nats";
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
};
import { CARD_DELIVERED_ENTRY, CardAges, readCardTimesAhead } from "../src/card-age";
import {
  CardWake,
  cardWakeRecord,
  type EnvoyCardMarker,
  STARTUP_TURN_CAP_MS,
  startupTurnCap,
} from "../src/card-wake";
import { declareNoCarry } from "../src/carry-rules";
import { controllerInbound } from "../src/controller-inbound";
import {
  COMMAND_RECEIPT_ENTRY,
  type CommandAddress,
  type CommandReceipt,
  commandReceipts,
  readLateCommandReceipt,
  recordLateCommandReceipt,
} from "../src/dispatch-command-receipts";
import { withDispatchFirst } from "../src/dispatch-first";
import { sessionDispatchClient } from "../src/dispatch-session";
import {
  createWorkerDirectReplyLink,
  reattachWorkerDirectReplyTarget,
  recordEnvoySession,
  resolveEnvoySession,
  resolveSubagentTopicRelay,
  type SubagentTopicRelay,
  type SubagentTopicTarget,
  type WorkerDirectReplyLink,
} from "../src/envoy-session";
import { INBOUND_RESTORED_LINES, INBOUND_UNAVAILABLE_LINES } from "../src/inbound-outage-lines";
import { listenerRoleKey } from "../src/listener-role-name";
import {
  CONSUMER_STATE_ENTRY,
  consumerSnapshot,
  ENVOY_MESSAGE,
  heldReplayNotices,
  newestReplayState,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
  replaySnapshot,
} from "../src/missed-messages";
import { opensAsk } from "../src/opens-ask";
import { registrationProofStore } from "../src/registration-proof";
import {
  createRegistrationState,
  type DialLimit,
  type RegistrationInput,
  type RegistrationState,
  type TaskHandle,
} from "../src/registration-state";
import {
  createRoleTopicFollows,
  FOLLOWED_FOR_OTHER_SESSION,
  ROLE_TOPICS_VAR,
  type RoleTopicFollows,
  readRoleTopics,
} from "../src/role-topics";
import { scrubbedHost, scrubbedLogger } from "../src/scrubbed-host";
import { ServerClock } from "../src/server-clock";
import { bindServiceRequester } from "../src/service-requester";
import { type SessionInbound, sessionInbound } from "../src/session-inbound";
import {
  deregisterAndDrain,
  SHUTDOWN_DEADLINE_MS,
  SHUTDOWN_RELEASE_MS,
} from "../src/session-shutdown";
import { sideTurn } from "../src/side-turn";
import { registerStaleAsksStop, STALE_ASKS_PROMPTED_ENTRY } from "../src/stale-asks-stop";
import { followBoundMs, startTradeBoundMs } from "../src/start-bound";
import { gatedLogger } from "../src/stop-gates";
import { STOP_WITHDRAWN_ENTRY, type StopWithdrawn } from "../src/stop-withdrawn";
import { refuseStep, stepWasRefused, taskWasAbandoned } from "../src/task-queue";
import {
  AGENT_STREAM_BRANCH_ENTRY,
  type TranscriptBranchPosition,
  type TranscriptBranchRebuild,
  transcriptBranchDecision,
  transcriptBranchId,
  transcriptBranchLeaf,
  transcriptHistoryStart,
  transcriptMayHaveHistory,
} from "../src/transcript-branch";
import {
  DISPATCH_FIRST_ENTRY,
  isControllerStartTurn,
  journalMessageFingerprint,
  journalUserTurn,
  keptBranchProjection,
  type LegionTurnOrigin,
  type NativeUserTurn,
  nativeMessageFingerprint,
  nativeRuntimeContext,
  nativeUserTurn,
  ordinaryStreamMessage,
  RUNTIME_CONTEXT_ENTRY,
  runtimeTranscriptOrder,
  transcriptEntryId,
  transcriptMessage,
  transcriptMessages,
  USER_TURN_ORIGIN_ENTRY,
  type UserTurnOrigin,
  type UserTurnOriginRecord,
  UserTurnOrigins,
} from "../src/transcript-messages";
import { TypedPictures } from "../src/typed-pictures";
import {
  runShellCommand,
  SHELL_COMMAND_LATE_REPLY,
  shellCommandBusyReport,
  shellCommandMessage,
  shellCommandMovedReport,
  shellCommandReport,
  shellCommandShutdownReport,
  shellCommandWithheldReport,
} from "../src/typed-shell";
import { MESSAGE_TAKEN_ENTRY, messageTaken } from "../src/untaken-messages";
import { type CardDelivery, UnwrittenFrames } from "../src/unwritten-frames";
import { registerEnvoyMessageRenderer } from "./envoy-message-renderer";
import { registerEnvoyWhoamiCommand } from "./envoy-whoami-command";

let hostBuiltinCommands: (() => readonly UserInputBuiltinCommand[]) | undefined;
void import("@oh-my-pi/pi-coding-agent/extensibility/extensions/send-user-input-handler").then(
  (module) => {
    hostBuiltinCommands = module.listUserInputBuiltinCommands;
  },
  () => undefined
);

type NativeSessionEvents = {
  subscribe(listener: (event: { type: string; message?: unknown }) => void): () => void;
};

function liveSessionSettings(live: LiveAgentSession | undefined): AgentStreamSettingsState {
  if (
    live === undefined ||
    !("model" in live) ||
    typeof live.configuredThinkingLevel !== "function" ||
    typeof live.getAvailableModels !== "function" ||
    typeof live.getAvailableEffortSelectors !== "function"
  ) {
    return { reported: false };
  }
  const model = modelReference(live.model?.provider, live.model?.id);
  const levels = live.getAvailableEffortSelectors();
  return {
    ...(model !== undefined && { model }),
    models: live.getAvailableModels().flatMap((available) => {
      const listed = modelReference(available.provider, available.id);
      return listed === undefined ? [] : [listed];
    }),
    reported: true,
    thinking:
      levels.length === 0 ? null : { level: live.configuredThinkingLevel() ?? null, levels },
  };
}

const codec = StringCodec();

const NATS_CONNECT = Symbol.for("legion.pi-envoy.nats-connect");

interface NatsDialStandIn {
  readonly connect: typeof connect;
  readonly plan: NatsDialPlan;
  readonly waits: Pick<NatsDialHooks, "delay" | "random">;
}

interface GlobalNatsConnect {
  [key: symbol]: NatsDialStandIn | undefined;
}

const natsConnectStore = globalThis as unknown as GlobalNatsConnect;

const DIAL_ONCE: NatsDialPlan = { firstDelayMs: 0, maxDelayMs: 0, budgetMs: 0 };

export function setNatsConnectForTests(
  dial: typeof connect,
  plan: NatsDialPlan = DIAL_ONCE,
  waits: Pick<NatsDialHooks, "delay" | "random"> = {}
): void {
  natsConnectStore[NATS_CONNECT] = { connect: dial, plan, waits };
}

export function resetNatsConnectForTests(): void {
  delete natsConnectStore[NATS_CONNECT];
}

const LISTENER_RETRY_DELAY = Symbol.for("legion.pi-envoy.listener-retry-delay");

interface GlobalListenerRetryDelay {
  [key: symbol]: number | undefined;
}

const listenerRetryDelayStore = globalThis as unknown as GlobalListenerRetryDelay;

export function setListenerRetryDelayForTests(delayMs: number): void {
  listenerRetryDelayStore[LISTENER_RETRY_DELAY] = delayMs;
}

export function resetListenerRetryDelayForTests(): void {
  delete listenerRetryDelayStore[LISTENER_RETRY_DELAY];
}

const MODULE_DIRECTORY = dirname(fileURLToPath(import.meta.url));

let buildSource: { readonly stamp: string; readonly packed: boolean } = {
  stamp: join(MODULE_DIRECTORY, "build-commit"),
  packed: basename(MODULE_DIRECTORY) === "dist",
};

export function setBuildSourceForTests(source: {
  readonly stamp: string;
  readonly packed: boolean;
}): void {
  buildSource = source;
}

function connectionBuild(): string | undefined {
  return clientBuild(
    buildSource.stamp,
    buildSource.packed ? { name: packageName, version: packageVersion } : undefined
  );
}

const SESSION_ROLE_LOGGED = Symbol.for("legion.pi-envoy.session-role-logged");

interface GlobalSessionRoleLogged {
  [key: symbol]: true | undefined;
}

const sessionRoleLoggedStore = globalThis as unknown as GlobalSessionRoleLogged;

export function resetSessionRoleLoggedForTests(): void {
  delete sessionRoleLoggedStore[SESSION_ROLE_LOGGED];
}

const NATS_RETRY_INTERVAL_MS = 15_000;
const RELAY_CONNECTION_CLOSED = "the NATS connection closed";
const DELIVERY_PICTURES_TIMEOUT_MS = 20_000;
const BTW_EVENTS_LIMIT = 1_000;
const LATE_BTW_NOTE =
  "This BTW was asked while this session was not taking messages. It is shown for your " +
  "information only: it runs no side turn and needs no answer. Dispatch shows whether it was " +
  "answered.";
const CONTROLLER_UNMATCHED_REQUEST =
  "The message was not sent: it does not match the request Dispatch stored for this controller.";
const PENDING_SHELL_MAX_AGE_MS = 60_000;

function commandReply(
  body: string,
  outcome: DeliveryReplyArgs["command_outcome"]
): DeliveryReplyArgs {
  return { body, ...(outcome === undefined ? {} : { command_outcome: outcome }) };
}

function typedInputAnswer(
  turn: AcceptedUserTurn,
  result: TypedInputOutcome
): DeliveryReplyArgs | undefined {
  const body = typedInputReply(turn.body, result);
  if (body === undefined) return undefined;
  const command = slashCommandFrom(turn.body);
  if (command === undefined) return { body };
  if (
    "error" in result ||
    "hostVersion" in result ||
    result.handled === "terminal-only" ||
    result.handled === "unavailable"
  ) {
    return { body, command_outcome: "refused" };
  }
  const name = command.split(":", 1)[0];
  if (name === "/model" || name === "/models" || name === "/effort") {
    if (result.handled !== "command") return { body };
    const querying = turn.body.slice(name.length).replace(/^:/, "").trim() === "";
    if (name === "/effort") {
      if (body.startsWith("Unknown thinking level: ")) return commandReply(body, "refused");
      const ran =
        /^Thinking set to .+\.$/s.test(body) ||
        (querying && /^Thinking: [^\r\n]+\nAvailable: [^\r\n]+$/.test(body));
      return commandReply(body, ran ? "ran" : undefined);
    }
    if (body.startsWith("Failed to set model: ") || body.startsWith("Unknown model: ")) {
      return commandReply(body, "refused");
    }
    const ran =
      /^Model set to .+\.$/s.test(body) || (querying && body.startsWith("Current model: "));
    return commandReply(body, ran ? "ran" : undefined);
  }
  return commandReply(body, "ran");
}

const CAPABILITIES_WITHOUT_BTW: readonly DeliveryCapability[] = DELIVERY_CAPABILITIES.filter(
  (capability) => capability !== "btw"
);

const REGISTRATION_CAPABILITIES = {
  withBtw: {
    modes: DELIVERY_CAPABILITIES,
    withShell: [...DELIVERY_CAPABILITIES, SHELL_INPUT_CAPABILITY],
  },
  withoutBtw: {
    modes: CAPABILITIES_WITHOUT_BTW,
    withShell: [...CAPABILITIES_WITHOUT_BTW, SHELL_INPUT_CAPABILITY],
  },
} as const;

const ClaimIdentitySchema = DedupeIdentitySchema.extend({
  event_id: DedupeIdentitySchema.shape.event_id.catch(undefined),
  dedupe_key: DedupeIdentitySchema.shape.dedupe_key.catch(undefined),
  source: DedupeIdentitySchema.shape.source.catch(undefined),
  source_event_id: DedupeIdentitySchema.shape.source_event_id.catch(undefined),
});

const ROLE_CLAIM_ENTRY = "envoy-role-claim";

const OPEN_ASKS_TIMEOUT_MS = 3_000;

const LEGION_MANAGED_ENTRY = "legion-managed-session";

const ASK_REMINDER_MESSAGE = "dispatch-ask-reminder";

const ANSWERS_SENT_ENTRY = "envoy-answers-sent";

const ENVOY_ENTRY_KINDS = [
  ENVOY_MESSAGE,
  ASK_REMINDER_MESSAGE,
  ANSWERS_SENT_ENTRY,
  AGENT_STREAM_BRANCH_ENTRY,
  CARD_DELIVERED_ENTRY,
  COMMAND_RECEIPT_ENTRY,
  CONSUMER_STATE_ENTRY,
  DISPATCH_FIRST_ENTRY,
  HANDLED_ATTEMPT_ENTRY,
  LEGION_MANAGED_ENTRY,
  MESSAGE_TAKEN_ENTRY,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
  ROLE_CLAIM_ENTRY,
  RUNTIME_CONTEXT_ENTRY,
  STALE_ASKS_PROMPTED_ENTRY,
  STOP_WITHDRAWN_ENTRY,
  USER_TURN_ORIGIN_ENTRY,
];

const ASK_SELF_CHECK_PROMPT = (
  asks: readonly Pick<OpenAsk, "question" | "age_seconds">[]
): string => {
  const askLimit = 5;
  const promptAsks =
    asks.length === 0
      ? "You have no open asks in Dispatch."
      : [
          "Your open asks in Dispatch:",
          ...asks
            .slice(0, askLimit)
            .map(
              (ask) => `- ${openAskAge(ask.age_seconds)} · ${sanitizeAskQuestionHead(ask.question)}`
            ),
          ...(asks.length > askLimit ? [`+${asks.length - askLimit} more`] : []),
        ].join("\n");

  return (
    "Your run has just ended. " +
    `${promptAsks}\n\n` +
    "Are you right now waiting on a human for anything none of those asks covers? " +
    "Answer with exactly one word and nothing else: WAITING or PROCEEDING. " +
    "WAITING — you stopped because you need a decision, an approval, or information from a human " +
    "that none of those asks covers and that is not already on its way; something they put off " +
    "for later, or promised and then did not send, is not on its way. " +
    "PROCEEDING — you finished, you will carry on by yourself, or you are waiting only on open " +
    "asks, tools, subagents, or events, including a message, an answer, or an event a human " +
    "already said they will send and that is on its way: a reply on its way is an event, not an " +
    "open question."
  );
};

const WAITING_VERDICT = /^\W*WAITING\b/;

const ECHOED_CHOICE = /\bPROCEEDING\b/;

const isWaitingVerdict = (reply: string): boolean =>
  WAITING_VERDICT.test(reply) && !ECHOED_CHOICE.test(reply);

const ASK_SELF_CHECK_TIMEOUT_MS = 60_000;

const ASK_CHECKS_PER_PERIOD = 5;

const UNASKED_WAIT_REMINDER =
  "You just said you are waiting on a human for something no open ask in Dispatch covers. " +
  "Open it now: an ask block in the document it concerns (dispatch doc-edit), or " +
  "dispatch ask for a to-do only a human can do, naming exactly what you need and from whom.";

interface AskAwarenessState {
  readonly session_id: string;
  readonly period: number;
  readonly baseline_as_of: string | null;
  readonly check_due: boolean;
  readonly checks: number;
}

interface AskSettle {
  readonly context: SessionContext;
  readonly ask: SideTurn;
  readonly seenRun: number;
  readonly generation: number;
}

interface LegionManagedEntry {
  readonly type: "custom";
  readonly customType: typeof LEGION_MANAGED_ENTRY;
  readonly data: { readonly session_id: string };
}

function isLegionManagedEntry(entry: unknown): entry is LegionManagedEntry {
  if (typeof entry !== "object" || entry === null) return false;
  if (!("type" in entry) || entry.type !== "custom") return false;
  if (!("customType" in entry) || entry.customType !== LEGION_MANAGED_ENTRY) return false;
  if (!("data" in entry) || typeof entry.data !== "object" || entry.data === null) return false;
  return "session_id" in entry.data && typeof entry.data.session_id === "string";
}

interface RoleClaimEntry {
  readonly type: "custom";
  readonly customType: typeof ROLE_CLAIM_ENTRY;
  readonly data: {
    readonly role: string | null;
    readonly session_id?: string;
    readonly client_instance_id?: string;
    readonly launch_role?: string;
  };
}

class SessionLeftError extends Error {}

class RegistrationError extends Error {}

class InboundError extends Error {
  readonly decided: boolean;
  constructor(message: string, decided: boolean, options?: ErrorOptions) {
    super(message, options);
    this.decided = decided;
  }
}

function isRoleClaimEntry(entry: unknown): entry is RoleClaimEntry {
  if (typeof entry !== "object" || entry === null) return false;
  if (!("type" in entry) || entry.type !== "custom") return false;
  if (!("customType" in entry) || entry.customType !== ROLE_CLAIM_ENTRY) return false;
  if (!("data" in entry) || typeof entry.data !== "object" || entry.data === null) return false;
  if (!("role" in entry.data)) return false;
  if (!(entry.data.role === null || typeof entry.data.role === "string")) return false;
  if ("session_id" in entry.data && typeof entry.data.session_id !== "string") return false;
  if ("client_instance_id" in entry.data && typeof entry.data.client_instance_id !== "string") {
    return false;
  }
  if ("launch_role" in entry.data && typeof entry.data.launch_role !== "string") return false;
  return true;
}

const PACKED_SKILLS_DIRECTORY = resolve(MODULE_DIRECTORY, "skills");

function resolveSkillsDirectory(): string {
  const candidates = [PACKED_SKILLS_DIRECTORY, resolve(MODULE_DIRECTORY, "../../../skills")];
  const found = candidates.find((directory) => existsSync(directory));
  if (!found) {
    throw new Error(`legion skills directory not found; tried: ${candidates.join(", ")}`);
  }
  return found;
}
const SKILLS_DIRECTORY = resolveSkillsDirectory();
let checkoutEnvoySkills: string | undefined;

function envoySkillsDirectory(): string {
  if (SKILLS_DIRECTORY === PACKED_SKILLS_DIRECTORY) return PACKED_SKILLS_DIRECTORY;
  if (checkoutEnvoySkills !== undefined) return checkoutEnvoySkills;

  const legion = new Set(everyRowSkills().legion);
  const directory = mkdtempSync(join(tmpdir(), "envoy-skills-"));
  try {
    for (const name of readdirSync(SKILLS_DIRECTORY)) {
      const skill = join(SKILLS_DIRECTORY, name);
      if (!legion.has(name) && existsSync(join(skill, "SKILL.md"))) {
        symlinkSync(skill, join(directory, name), "dir");
      }
    }
  } catch (error) {
    rmSync(directory, { recursive: true, force: true });
    throw error;
  }
  process.once("exit", () => rmSync(directory, { recursive: true, force: true }));
  checkoutEnvoySkills = directory;
  return directory;
}

const DISPATCH_FIRST_CONTEXT = readDispatchFirstContext(dispatchFirstSkillFile(SKILLS_DIRECTORY));

const PLUGIN_BIN = resolve(dirname(fileURLToPath(import.meta.url)), "..", "bin");
const pluginBinOnPath = (process.env.PATH ?? "").split(delimiter).some((entry) => {
  try {
    return entry !== "" && realpathSync(entry) === PLUGIN_BIN;
  } catch {
    return false;
  }
});
if (!pluginBinOnPath) {
  process.env.PATH = `${PLUGIN_BIN}${delimiter}${process.env.PATH ?? ""}`;
}
process.env.DISPATCH_HOST = "omp";
const CONFIG_FILE = sessionConfigFile("omp", process.env);
if (CONFIG_FILE.path !== null) process.env.ENVOY_CONFIG_FILE = CONFIG_FILE.path;
const PI_ENVOY_USER_AGENT = `pi-envoy/${packageVersion}`;
const timedDispatchClient = async (ms: number, session: () => string = currentSessionID) =>
  (
    await sessionDispatchClient(
      CONFIG_FILE,
      process.cwd(),
      { deadlineMs: ms },
      session,
      PI_ENVOY_USER_AGENT
    )
  )?.client;

const scrubbedHostLogger = scrubbedLogger(hostLogger);

const serviceRequesterUnnamed = bindServiceRequester();
if (serviceRequesterUnnamed !== undefined) {
  scrubbedHostLogger.warn(
    "envoy: OMP_SERVICE_REQUESTER cannot name this process, so agent-secrets-helper signs for none of the services Oh My Pi's service broker runs for this session",
    { detail: messageFor(serviceRequesterUnnamed) }
  );
}

const STOPPING_UNSUBSCRIBES_NOTHING = "this session is stopping, so it unsubscribes nothing";

const busUnansweredRemoval = (what: string): string =>
  `envoy: the listener's message bus did not answer a request to take ${what} out of the registry. ` +
  "The registry may already be without them. " +
  "The session's next registration sets its consumer's filter to the topics the registry holds.";

const controllerSlackMention = (topic: string): boolean => {
  const segments = topic.split(".");
  return (
    segments.length === 5 && segments[4] === "mention" && slackTopicChannel(topic) !== undefined
  );
};

function recordLatest<K>(latest: Map<K, Promise<void>>, key: K, pending: Promise<unknown>): void {
  const settled = pending.then(
    () => undefined,
    () => undefined
  );
  latest.set(key, settled);
  void settled.then(() => {
    if (latest.get(key) === settled) latest.delete(key);
  });
}

const AGENT_STREAM_STOP_REPLY_LIMIT = 16;
const NO_AGENT_STREAM_ABORT = "This Oh My Pi build gives its extensions no abort.";

type AgentStreamStopReply = {
  readonly transport: SessionInbound;
  readonly subject: string;
};

interface RelayDeliveryClaim extends DeliveryClaim {
  releaseReservation(): void;
  handoff(work: () => Promise<void>): Promise<void>;
}

interface PendingDispatchInput {
  readonly address: CommandAddress;
  readonly identity: DedupeIdentity | undefined;
  readonly cancellation: AbortController;
  readonly withdrawn: Promise<undefined>;
  readonly claim: RelayDeliveryClaim;
  state: "reserved" | "accepted" | "handed";
}

type AgentStreamTurn = {
  readonly id: string;
  readonly session: string;
  stop?: {
    readonly replies: (AgentStreamStopReply & { readonly expiresAt: number })[];
    readonly withdrawn: string[];
    phase: "withdrawing" | "ended" | "waiting";
    timer?: NodeJS.Timeout;
    failure?: string;
  };
};

interface EnvoyExtensionState {
  shuttingDown: boolean;
  connection: SessionInbound | undefined;
  stopInboundKeeper: () => void;
  sessionDirectory: string;
  sessionID: string;
  recordedSessionKey: string | undefined;
  extraTick: (() => void) | undefined;
  announced:
    | { readonly from: string; readonly reason: SessionSwitchReason | undefined }
    | undefined;
  runUnderAnnouncement: EnvoyExtensionState["announced"];
  activeSessionContext: SessionContext | undefined;
  askAwareness: AskAwarenessState;
  awarenessGeneration: number;
  settledDuringCheck: AskSettle | undefined;
  askCheckAbort: AbortController | undefined;
  legionManagedTranscript: boolean;
  handledDispatchAttempts: Set<string>;
  dispatchCommands: Map<string, CommandReceipt>;
  stopDirectRosterWatch: (() => void) | undefined;
  hasRelayedSubagentTopics: boolean;
  recoveringInterests: { readonly owner: string; invalidated: boolean } | undefined;
  shortRegistry: { sessionID: string; keys: Map<string, string> } | undefined;
  relay: Relay | undefined;
  listenerAdvertisedSubagentDirect: boolean;
  passFailure: { readonly sessionID: string; readonly text: string } | undefined;
  projectionWitness: ProjectionWitness | undefined;
  interestRowCheck: string;
  unsubscribeRuntime: (() => void) | undefined;
  agentStreamControl: InboundSubscription | undefined;
  agentStreamControlSession: string;
  agentStreamCommandsRefreshedOnWatchAt: number;
  agentStreamViewerAttached: boolean;
  agentStreamTurn: AgentStreamTurn | undefined;
  lastHeard: string;
  parentTopicRelay: SubagentTopicRelay | undefined;
  subagentID: string;
  workerDirectReply: WorkerDirectReplyLink | undefined;
}

function newEnvoyExtensionState(): EnvoyExtensionState {
  return {
    shuttingDown: false,
    connection: undefined,
    stopInboundKeeper: (): void => {},
    sessionDirectory: "",
    sessionID: "",
    recordedSessionKey: undefined,
    extraTick: undefined,
    announced: undefined,
    runUnderAnnouncement: undefined,
    activeSessionContext: undefined,
    askAwareness: {
      session_id: "",
      period: 0,
      baseline_as_of: null,
      check_due: false,
      checks: 0,
    },
    awarenessGeneration: 0,
    settledDuringCheck: undefined,
    askCheckAbort: undefined,
    legionManagedTranscript: false,
    handledDispatchAttempts: new Set<string>(),
    dispatchCommands: new Map<string, CommandReceipt>(),
    stopDirectRosterWatch: undefined,
    hasRelayedSubagentTopics: false,
    recoveringInterests: undefined,
    shortRegistry: undefined,
    relay: undefined,
    listenerAdvertisedSubagentDirect: false,
    passFailure: undefined,
    projectionWitness: undefined,
    interestRowCheck: "",
    unsubscribeRuntime: undefined,
    agentStreamControl: undefined,
    agentStreamControlSession: "",
    agentStreamCommandsRefreshedOnWatchAt: -Infinity,
    agentStreamViewerAttached: false,
    agentStreamTurn: undefined,
    lastHeard: "",
    parentTopicRelay: undefined,
    subagentID: "",
    workerDirectReply: undefined,
  };
}

interface EnvoyExtensionSetup {
  readonly pi: PiApi;
  readonly logger: typeof scrubbedHostLogger;
  readonly notify: (
    context: Pick<SessionContext, "ui"> | undefined,
    message: string,
    level: "info" | "warning"
  ) => void;
  readonly publishedInterface: EnvoyPluginInterface | undefined;
  readonly atStart: SessionSettings;
  readonly envoy: SessionSettings["envoy"];
  readonly dispatchConfigFor: (session: BrokerSessionName) => Promise<ActiveDispatchConfig>;
  readonly inbound: boolean;
  readonly startNotice: string;
  readonly askNudge: SessionSwitchSetting;
}

interface EnvoyExtensionLater {
  typedPictures: TypedPictures;
  cardWake: CardWake;
  unwritten: UnwrittenFrames;
  parentFollowSince: Map<string, number>;
  clearProjectRefusals: (owner?: string) => void;
  clearSubagentTopics: () => void;
  undoPendingFollows: () => void;
  PASS_AFTER_DIAL_MS: number;
  unanswered: Set<SessionInbound>;
  transcriptSessionID: () => string | undefined;
  ledger: DeliveryLedger | undefined;
  relayOpen: (owner: Relay) => boolean;
  closedRelayRefusal: () => CloseRefusal;
  renewRelayEpoch: () => void;
  agentStreamOf: (session: string) => AgentStreamPublisher;
  matchStreamTurn: (session: string, message: unknown, daemonRpc: boolean) => string | undefined;
  refreshAgentStreamBranch: (
    session: string,
    context: SessionContext,
    known?: {
      readonly branch: readonly unknown[];
      readonly live: readonly unknown[];
      readonly entries: readonly unknown[];
    },
    navigated?: boolean
  ) => void;
  bindStreamRuntimeContext: (context: SessionContext) => void;
  refreshAgentStreamSettings: (session: string) => void;
  publishAgentStreamTurn: (session: string, turnId?: string) => void;
  settleAgentStreamTurn: () => void;
  hostSessionID: () => string;
  sessionOpen: (id: string) => boolean;
  narrowSavedOpening: (id: string, subjects: readonly string[]) => void;
  refuseOpeningSubjects: (id: string, subjects: readonly string[]) => void;
  roleTopicFollows: RoleTopicFollows;
  heldRoleSubjects: (id: string) => readonly string[];
  openingWants: (id: string, subject: string) => boolean;
  registrationState: RegistrationState;
  deregisterSession: (id: string, settleMs?: number, endsAt?: number) => Promise<void>;
  inboundOutage: InboundUnavailable;
  registrations: RegistrationLane<SubscribeResult>;
  registerSession: () => Promise<SubscribeResult>;
  ensureHeartbeat: (context: SessionContext) => void;
  restartFollows: (previousSessionID: string, context: SessionContext) => void;
  followRecordedTopics: (entries: readonly unknown[]) => void;
  transcriptRoleRecord: (branch: readonly unknown[]) => RoleClaimEntry["data"] | undefined;
  recordedRole: (id: string, branch: readonly unknown[]) => string | null | undefined;
  sharedInterestTurns: Map<string, Promise<void>>;
  inTopicTurns: <T>(
    topics: readonly string[],
    subscribe: () => Promise<T>,
    turns?: Map<string, Promise<void>>
  ) => Promise<T>;
  makeSubagentTopicRelay: (parentID: string) => SubagentTopicRelay;
  releaseSubagentInterests: (parentID: string, topics: readonly string[]) => Promise<void>;
  subagentWrites: Map<string, { written: () => void; close: () => void }>;
  carriesSession: (reason: SessionSwitchReason | undefined) => boolean;
  armAskAwarenessForPersonInput: (
    context: SessionContext | undefined,
    expectedSession?: string
  ) => Promise<void>;
  execute: (
    operation: EnvoyToolOperation,
    rawParameters: Record<string, unknown>,
    context: SessionContext
  ) => Promise<ToolResult>;
}

async function dispatchConfigForSession(session: BrokerSessionName): Promise<ActiveDispatchConfig> {
  const resolution = (
    await sessionDispatchSettings(CONFIG_FILE, process.env, {
      cwd: process.cwd(),
      session,
    })
  ).dispatch;
  const config = activeDispatchSettings(resolution);
  if (config === null) {
    throw new Error(
      `Dispatch is no longer configured: ${resolution.enabled ? "" : resolution.notice}`
    );
  }
  return config;
}

function askNudgeSettingFor(): SessionSwitchSetting | Promise<SessionSwitchSetting> {
  const configFile = CONFIG_FILE.error === null ? CONFIG_FILE : null;
  return configFile === null ? { enabled: true, error: null } : askNudgeSetting(configFile.path);
}

export default async function envoyExtension(hostApi: PiApi): Promise<void> {
  const pi = scrubbedHost(hostApi);
  const vars = newEnvoyExtensionState();
  const logger = gatedLogger(() => vars.shuttingDown, scrubbedHostLogger);
  const notify = (
    context: Pick<SessionContext, "ui"> | undefined,
    message: string,
    level: "info" | "warning"
  ): void => {
    if (!vars.shuttingDown) context?.ui.notify(message, level);
  };
  logger.debug("extension instance loaded", { extension: import.meta.url });
  const publishedInterface = publishEnvoyPluginInterface(import.meta.url);
  const atStart = await sessionSettings(CONFIG_FILE, process.env, {
    cwd: process.cwd(),
    session: currentSessionID,
  });
  const { envoy } = atStart;
  const dispatchConfigFor = (session: BrokerSessionName) => dispatchConfigForSession(session);
  const inbound = envoy.enabled && !("off" in envoy.inbound);
  const startNotice = atStart.notice ?? "";
  const askNudgeRead = askNudgeSettingFor();
  const askNudge = askNudgeRead instanceof Promise ? await askNudgeRead : askNudgeRead;
  const setup: EnvoyExtensionSetup = {
    pi,
    logger,
    notify,
    publishedInterface,
    atStart,
    envoy,
    dispatchConfigFor,
    inbound,
    startNotice,
    askNudge,
  };
  const later = {} as EnvoyExtensionLater;
  const askNudgeSettingsPart = installAskNudgeSettings(setup);
  const envoyClientPart = installEnvoyClient(setup, vars);
  const askAwarenessPart = installAskAwareness(vars);
  const legionManagedPart = installLegionManaged(vars);
  const dispatchTurnsAndAsksPart = installDispatchTurnsAndAsks(setup, vars);
  const markLegionManagedPart = installMarkLegionManaged(setup, vars);
  const shownPicturesPart = installShownPictures();
  const sessionRestorePart = installSessionRestore(
    {
      ...setup,
      ...envoyClientPart,
      ...askAwarenessPart,
      ...dispatchTurnsAndAsksPart,
      ...shownPicturesPart,
    },
    vars,
    later
  );
  const dispatchSessionPart = installDispatchSession(setup);
  installSkills(setup);
  const inboundDialPart = installInboundDial({ ...setup, ...envoyClientPart }, vars, later);
  const dispatchReplyPart = installDispatchReply(setup, vars, later);
  const cardsPart = installCards({ ...setup, ...envoyClientPart }, vars, later);
  const messageTakenPart = installMessageTaken(setup, later);
  const unwrittenFramesPart = installUnwrittenFrames(
    {
      ...setup,
      ...envoyClientPart,
      ...dispatchReplyPart,
      ...cardsPart,
      ...messageTakenPart,
    },
    vars,
    later
  );
  const personTurnsPart = installPersonTurns(
    {
      ...setup,
      ...dispatchTurnsAndAsksPart,
      ...inboundDialPart,
      ...dispatchReplyPart,
      ...messageTakenPart,
      ...unwrittenFramesPart,
    },
    vars,
    later
  );
  const controllerRequestsPart = installControllerRequests(
    { ...setup, ...inboundDialPart, ...dispatchReplyPart },
    later
  );
  const deliveryPart = installDelivery(
    {
      ...setup,
      ...envoyClientPart,
      ...dispatchTurnsAndAsksPart,
      ...shownPicturesPart,
      ...inboundDialPart,
      ...dispatchReplyPart,
      ...cardsPart,
      ...messageTakenPart,
      ...unwrittenFramesPart,
      ...personTurnsPart,
      ...controllerRequestsPart,
    },
    vars,
    later
  );
  const agentStreamPublishersPart = installAgentStreamPublishers(setup, vars, later);
  const managedStreamSessionPart = installManagedStreamSession(legionManagedPart, vars);
  const agentStreamPart = installAgentStream(
    {
      ...setup,
      ...legionManagedPart,
      ...shownPicturesPart,
      ...inboundDialPart,
      ...dispatchReplyPart,
      ...cardsPart,
      ...messageTakenPart,
      ...unwrittenFramesPart,
      ...personTurnsPart,
      ...deliveryPart,
      ...agentStreamPublishersPart,
      ...managedStreamSessionPart,
    },
    vars,
    later
  );
  const hostSessionPart = installHostSession(vars, later);
  const roleClaimErrorsPart = installRoleClaimErrors(hostSessionPart, vars);
  const bridgeStopGuardPart = installBridgeStopGuard(hostSessionPart, vars);
  const registrationPart = installRegistration(
    {
      ...setup,
      ...envoyClientPart,
      ...inboundDialPart,
      ...unwrittenFramesPart,
      ...deliveryPart,
      ...hostSessionPart,
    },
    vars,
    later
  );
  const dispatchTitlePart = installDispatchTitle(setup);
  const reconcilePart = installReconcile(
    {
      ...setup,
      ...envoyClientPart,
      ...sessionRestorePart,
      ...dispatchSessionPart,
      ...inboundDialPart,
      ...unwrittenFramesPart,
      ...deliveryPart,
      ...agentStreamPublishersPart,
      ...agentStreamPart,
      ...registrationPart,
      ...dispatchTitlePart,
    },
    vars,
    later
  );
  const roleClaimBridgePart = installRoleClaimBridge(
    {
      ...markLegionManagedPart,
      ...inboundDialPart,
      ...deliveryPart,
      ...roleClaimErrorsPart,
      ...bridgeStopGuardPart,
      ...registrationPart,
      ...reconcilePart,
    },
    vars
  );
  const topicTurnsPart = installTopicTurns(later);
  const roleClaimInstancePart = installRoleClaimInstance({
    ...setup,
    ...hostSessionPart,
    ...roleClaimBridgePart,
    ...topicTurnsPart,
  });
  const subagentRelaysPart = installSubagentRelays(
    {
      ...setup,
      ...envoyClientPart,
      ...deliveryPart,
      ...hostSessionPart,
      ...registrationPart,
      ...topicTurnsPart,
    },
    vars,
    later
  );
  installSessionLifecycle(
    {
      ...setup,
      ...askNudgeSettingsPart,
      ...envoyClientPart,
      ...dispatchTurnsAndAsksPart,
      ...sessionRestorePart,
      ...dispatchSessionPart,
      ...cardsPart,
      ...personTurnsPart,
      ...deliveryPart,
      ...agentStreamPublishersPart,
      ...agentStreamPart,
      ...hostSessionPart,
      ...registrationPart,
      ...reconcilePart,
      ...roleClaimInstancePart,
      ...subagentRelaysPart,
    },
    vars,
    later
  );
  const envoyToolsAndCardTimesPart = installEnvoyToolsAndCardTimes(
    { ...setup, ...subagentRelaysPart },
    later
  );
  installContextHook(
    { ...setup, ...cardsPart, ...agentStreamPart, ...envoyToolsAndCardTimesPart },
    vars
  );
  installRunHooks(
    {
      ...setup,
      ...askNudgeSettingsPart,
      ...askAwarenessPart,
      ...legionManagedPart,
      ...dispatchTurnsAndAsksPart,
      ...dispatchSessionPart,
      ...cardsPart,
      ...unwrittenFramesPart,
      ...agentStreamPart,
      ...dispatchTitlePart,
      ...subagentRelaysPart,
    },
    vars,
    later
  );
  installEnvoyToolExecute(
    {
      ...envoyClientPart,
      ...inboundDialPart,
      ...deliveryPart,
      ...hostSessionPart,
      ...roleClaimErrorsPart,
      ...registrationPart,
      ...reconcilePart,
      ...topicTurnsPart,
      ...subagentRelaysPart,
    },
    vars,
    later
  );
}

function installAskNudgeSettings(scope: EnvoyExtensionSetup) {
  const { askNudge } = scope;
  const askNudgeEnvironment = process.env.ENVOY_ASK_NUDGE?.trim() ?? "";
  const askNudgeEnabled = askNudge.enabled && askNudgeEnvironment !== "off";
  const askNudgeState = askNudgeEnabled
    ? "the run-end self-check stays on"
    : askNudgeEnvironment === "off"
      ? "ENVOY_ASK_NUDGE=off turns the run-end self-check off"
      : "askNudge.enabled=false turns the run-end self-check off";
  const askNudgeEnvironmentError =
    askNudgeEnvironment === "" || askNudgeEnvironment === "on" || askNudgeEnvironment === "off"
      ? null
      : `ENVOY_ASK_NUDGE=${JSON.stringify(askNudgeEnvironment)} is not read; accepted values are off, on, or empty`;
  return { askNudgeEnabled, askNudgeState, askNudgeEnvironmentError };
}

type AskNudgeSettingsPart = ReturnType<typeof installAskNudgeSettings>;

function installEnvoyClient(scope: EnvoyExtensionSetup, vars: EnvoyExtensionState) {
  const { logger, envoy } = scope;
  const serverClock = new ServerClock(() => Date.now());
  const active = envoy.enabled
    ? {
        settings: envoy,
        client: createEnvoyClient({
          baseUrl: envoy.url,
          fetch: serverClock.observing(fetch),
          retryDelayMs: listenerRetryDelayStore[LISTENER_RETRY_DELAY],
          credential: envoy.credential,
          noCredential: envoy.noCredential,
          withoutCredential: withoutCredentialOncePerSession(
            (line) => logger.warn(`envoy: ${line}`),
            () => vars.sessionID
          ),
          stopping: () => vars.shuttingDown,
        }),
      }
    : undefined;
  const requireEnvoy = (): NonNullable<typeof active> => {
    if (active === undefined) {
      throw new Error(
        `Envoy is off for this session: ${envoy.enabled ? "" : (envoy.error ?? envoy.notice)}`
      );
    }
    return active;
  };
  const passDeadlineMs = (): number => active?.settings.passDeadlineMs ?? MIN_PASS_DEADLINE_MS;
  const delivered = createDeliveryDedupe();
  const registrationProof = registrationProofStore();
  const recordOwner = {};
  const continues = new Map<string, string>();
  const continuedBy = (id: string): readonly string[] => {
    const lineage = [id];
    for (let at = continues.get(id); at !== undefined && !lineage.includes(at); ) {
      lineage.push(at);
      at = continues.get(at);
    }
    return lineage;
  };
  const notifiedSessions = new Set<string>();
  const inbox: {
    event_id: string;
    at: string;
    from: string;
    summary: string;
  }[] = [];

  return {
    serverClock,
    active,
    requireEnvoy,
    passDeadlineMs,
    delivered,
    registrationProof,
    recordOwner,
    continues,
    continuedBy,
    notifiedSessions,
    inbox,
  };
}

type EnvoyClientPart = ReturnType<typeof installEnvoyClient>;

function installAskAwareness(vars: EnvoyExtensionState) {
  const takeSettledDuringCheck = (): AskSettle | undefined => {
    const settle = vars.settledDuringCheck;
    vars.settledDuringCheck = undefined;
    return settle;
  };
  const abortSelfCheck = (reason: string): void => {
    vars.askCheckAbort?.abort(new Error(reason));
    vars.askCheckAbort = undefined;
  };
  return { takeSettledDuringCheck, abortSelfCheck };
}

type AskAwarenessPart = ReturnType<typeof installAskAwareness>;

function installLegionManaged(vars: EnvoyExtensionState) {
  const legionManaged = (id: string): boolean =>
    vars.legionManagedTranscript || legionRoleClaimBridge().managedSessions.has(id);
  return { legionManaged };
}

type LegionManagedPart = ReturnType<typeof installLegionManaged>;

function installDispatchTurnsAndAsks(scope: EnvoyExtensionSetup, vars: EnvoyExtensionState) {
  const { pi, logger, notify } = scope;
  const acceptingDispatchAttempts = new Map<
    string,
    Promise<AcceptedUserTurnDelivery | "withdrawn" | undefined>
  >();
  const movedSendReplies = new Set<Promise<void>>();
  const notedSessionIDs = new Set<string>();

  const availabilityWarningSessionIDs = new Set<string>();

  const warnAskAvailability = (context: SessionContext, error: unknown): void => {
    const sessionID = context.sessionManager.getSessionId();
    if (availabilityWarningSessionIDs.has(sessionID)) return;
    availabilityWarningSessionIDs.add(sessionID);
    notify(
      context,
      `envoy: Dispatch open-ask check unavailable (${messageFor(error)}); the stop-time ask reminder is off until it recovers`,
      "warning"
    );
  };

  const overriddenTimeout = Number(process.env.ENVOY_SELF_CHECK_TIMEOUT_MS);
  const selfCheckTimeoutMs =
    Number.isFinite(overriddenTimeout) && overriddenTimeout > 0
      ? overriddenTimeout
      : ASK_SELF_CHECK_TIMEOUT_MS;
  const selfCheckWarningSessionIDs = new Set<string>();

  const logSelfCheckFailure = (failedSessionID: string, error: unknown): void => {
    if (selfCheckWarningSessionIDs.has(failedSessionID)) return;
    selfCheckWarningSessionIDs.add(failedSessionID);
    logger.warn("envoy: run-end waiting self-check failed; no reminder was sent", {
      sessionID: failedSessionID,
      error: messageFor(error),
    });
  };

  const queryOpenAsks = async (
    requestedSessionID: string,
    since?: string
  ): Promise<OpenAsksResponse | null> => {
    const dispatch = await timedDispatchClient(OPEN_ASKS_TIMEOUT_MS);
    if (dispatch === undefined) return null;
    const snapshot = await dispatch.openAsks(requestedSessionID, since);
    availabilityWarningSessionIDs.delete(requestedSessionID);
    return snapshot;
  };

  registerStaleAsksStop(pi, {
    readOpenAsks: async (session, signal) => {
      const dispatch = await sessionDispatchClient(
        CONFIG_FILE,
        process.cwd(),
        { signal, deadlineMs: OPEN_ASKS_TIMEOUT_MS },
        () => session,
        PI_ENVOY_USER_AGENT
      );
      if (dispatch === undefined) return null;
      return {
        snapshot: await dispatch.client.openAsks(session),
        linkBase: dispatch.linkBase,
      };
    },
    shuttingDown: () => vars.shuttingDown,
    env: process.env,
    now: Date.now,
    logger,
  });

  return {
    acceptingDispatchAttempts,
    movedSendReplies,
    notedSessionIDs,
    warnAskAvailability,
    selfCheckTimeoutMs,
    logSelfCheckFailure,
    queryOpenAsks,
  };
}

type DispatchTurnsAndAsksPart = ReturnType<typeof installDispatchTurnsAndAsks>;

function installMarkLegionManaged(scope: EnvoyExtensionSetup, vars: EnvoyExtensionState) {
  const { pi } = scope;
  const markLegionManagedSession = (targetSessionID: string): void => {
    legionRoleClaimBridge().managedSessions.add(targetSessionID);
    if (vars.legionManagedTranscript || vars.shuttingDown) return;
    vars.legionManagedTranscript = true;
    pi.appendEntry(LEGION_MANAGED_ENTRY, { session_id: targetSessionID });
  };

  return { markLegionManagedSession };
}

type MarkLegionManagedPart = ReturnType<typeof installMarkLegionManaged>;

function installShownPictures() {
  const markPicturesShown = (shown: Set<string>, addresses: readonly string[]): void => {
    for (const address of addresses) shown.add(address);
  };

  return { markPicturesShown };
}

type ShownPicturesPart = ReturnType<typeof installShownPictures>;

function settleAgentStreamTurnForRestore(scope: {
  readonly vars: EnvoyExtensionState;
  readonly settleAgentStreamTurn: EnvoyExtensionLater["settleAgentStreamTurn"];
  readonly starting: boolean;
  readonly previousSessionID: string;
}): boolean {
  const { vars, settleAgentStreamTurn, starting, previousSessionID } = scope;
  const resetTurn =
    starting ||
    (previousSessionID !== vars.sessionID && vars.agentStreamTurn?.session !== vars.sessionID);
  if (resetTurn) settleAgentStreamTurn();
  return resetTurn;
}

function resetAskAwarenessForSession(
  scope: Pick<AskAwarenessPart, "abortSelfCheck"> & { readonly vars: EnvoyExtensionState }
): void {
  const { vars, abortSelfCheck } = scope;
  if (vars.askAwareness.session_id !== vars.sessionID) {
    abortSelfCheck(
      `session changed from ${vars.askAwareness.session_id || "none"} to ${vars.sessionID}`
    );
    vars.askAwareness = {
      session_id: vars.sessionID,
      period: 0,
      baseline_as_of: null,
      check_due: false,
      checks: 0,
    };
    vars.awarenessGeneration++;
  }
}

function restoreLegionManagedTranscript(scope: {
  readonly vars: EnvoyExtensionState;
  readonly branch: readonly unknown[];
}): void {
  const { vars, branch } = scope;
  vars.legionManagedTranscript = branch.some(isLegionManagedEntry);
}

function restoreDispatchTranscript(scope: {
  readonly vars: EnvoyExtensionState;
  readonly refreshAgentStreamBranch: EnvoyExtensionLater["refreshAgentStreamBranch"];
  readonly bindStreamRuntimeContext: EnvoyExtensionLater["bindStreamRuntimeContext"];
  readonly context: SessionContext;
  readonly branch: readonly unknown[];
  readonly entries: readonly unknown[];
}): readonly unknown[] {
  const { vars, refreshAgentStreamBranch, bindStreamRuntimeContext, context, branch, entries } =
    scope;
  vars.handledDispatchAttempts = handledAttempts(entries);
  vars.dispatchCommands = commandReceipts(entries, vars.sessionID);
  const live = liveContext(branch);
  refreshAgentStreamBranch(vars.sessionID, context, { branch, live, entries });
  bindStreamRuntimeContext(context);
  return live;
}

function forgetDispatchSession(
  scope: Pick<DispatchTurnsAndAsksPart, "notedSessionIDs"> & {
    readonly vars: EnvoyExtensionState;
    readonly typedPictures: TypedPictures;
    readonly previousSessionID: string;
  }
): void {
  const { vars, notedSessionIDs, typedPictures, previousSessionID } = scope;
  forgetShownPictures(previousSessionID);
  if (notedSessionIDs.delete(previousSessionID)) forgetInjectedUserTurns(previousSessionID);
  typedPictures.dropOtherSessions(vars.sessionID);
}

function installSessionRestore(
  scope: EnvoyExtensionSetup &
    EnvoyClientPart &
    AskAwarenessPart &
    DispatchTurnsAndAsksPart &
    ShownPicturesPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const { logger, recordOwner, abortSelfCheck, notedSessionIDs, markPicturesShown } = scope;
  const clearSubagentTopics: EnvoyExtensionLater["clearSubagentTopics"] = (...args) =>
    later.clearSubagentTopics(...args);
  const undoPendingFollows: EnvoyExtensionLater["undoPendingFollows"] = (...args) =>
    later.undoPendingFollows(...args);
  const clearProjectRefusals: EnvoyExtensionLater["clearProjectRefusals"] = (...args) =>
    later.clearProjectRefusals(...args);
  const restartFollows: EnvoyExtensionLater["restartFollows"] = (...args) =>
    later.restartFollows(...args);
  const followRecordedTopics: EnvoyExtensionLater["followRecordedTopics"] = (...args) =>
    later.followRecordedTopics(...args);
  const refreshAgentStreamBranch: EnvoyExtensionLater["refreshAgentStreamBranch"] = (...args) =>
    later.refreshAgentStreamBranch(...args);
  const bindStreamRuntimeContext: EnvoyExtensionLater["bindStreamRuntimeContext"] = (...args) =>
    later.bindStreamRuntimeContext(...args);
  const publishAgentStreamTurn: EnvoyExtensionLater["publishAgentStreamTurn"] = (...args) =>
    later.publishAgentStreamTurn(...args);
  const settleAgentStreamTurn: EnvoyExtensionLater["settleAgentStreamTurn"] = (...args) =>
    later.settleAgentStreamTurn(...args);
  const deregisterSession: EnvoyExtensionLater["deregisterSession"] = (...args) =>
    later.deregisterSession(...args);
  const makeSubagentTopicRelay: EnvoyExtensionLater["makeSubagentTopicRelay"] = (...args) =>
    later.makeSubagentTopicRelay(...args);
  const restoreLocalSessionState = (context: SessionContext, starting = false): void => {
    const previousSessionID = vars.sessionID;
    vars.sessionDirectory = context.cwd;
    vars.sessionID = context.sessionManager.getSessionId();
    if (previousSessionID !== vars.sessionID) {
      clearProjectRefusals();
      undoPendingFollows();
      restartFollows(previousSessionID, context);
      clearSubagentTopics();
      vars.hasRelayedSubagentTopics = false;
      later.parentFollowSince.clear();
      if (vars.projectionWitness?.sessionID === vars.sessionID) vars.projectionWitness = undefined;
    }
    const resetTurn = settleAgentStreamTurnForRestore({
      vars,
      settleAgentStreamTurn,
      starting,
      previousSessionID,
    });
    vars.recordedSessionKey = recordEnvoySession({
      previousKey: vars.recordedSessionKey,
      sessionFile: context.sessionManager.getSessionFile(),
      sessionID: vars.sessionID,
      hostRoster: hostAgentRoster,
      owner: recordOwner,
      topicRelay: makeSubagentTopicRelay(vars.sessionID),
    });
    vars.activeSessionContext = context;
    if (resetTurn) publishAgentStreamTurn(vars.sessionID);
    const branch = context.sessionManager.getBranch?.() ?? [];
    resetAskAwarenessForSession({ vars, abortSelfCheck });
    restoreLegionManagedTranscript({ vars, branch });
    const entries = context.sessionManager.getEntries();
    const live = restoreDispatchTranscript({
      vars,
      refreshAgentStreamBranch,
      bindStreamRuntimeContext,
      context,
      branch,
      entries,
    });
    later.ledger?.restore(replaySnapshot(entries));
    later.unwritten.requeueNotices(heldReplayNotices(entries));
    markPicturesShown(shownPictures(vars.sessionID), transcriptPictures(live));
    if (previousSessionID !== vars.sessionID) {
      followRecordedTopics(entries);
      forgetDispatchSession({
        vars,
        notedSessionIDs,
        typedPictures: later.typedPictures,
        previousSessionID,
      });
      later.unwritten.releaseOtherSessions(vars.sessionID);
      if (previousSessionID !== "") {
        void deregisterSession(previousSessionID).catch((error: unknown) => {
          logger.warn("envoy: the session this process left could not be deregistered", {
            sessionID: previousSessionID,
            detail: messageFor(error),
          });
        });
      }
    }
  };

  return { restoreLocalSessionState };
}

type SessionRestorePart = ReturnType<typeof installSessionRestore>;

function installDispatchSession(scope: EnvoyExtensionSetup) {
  const { logger } = scope;
  let dispatchLedger: { readonly sessionID: string; offset: number } | undefined;

  const bindDispatchSession = (id: string): void => {
    process.env.DISPATCH_STATE_DIR ||= sessionStateRoot(process.env);
    if (id === "") {
      process.env.DISPATCH_SESSION_ID = "";
      dispatchLedger = undefined;
      return;
    }
    process.env.DISPATCH_SESSION_ID = id;
    dispatchLedger = {
      sessionID: id,
      offset: resultsEnd(dispatchSessionDirectory(process.env, id)),
    };
  };

  const readNewDispatchResults = () => {
    const id = process.env.DISPATCH_SESSION_ID;
    if (id === undefined || id === "") return [];
    const dir = dispatchSessionDirectory(process.env, id);
    if (dispatchLedger?.sessionID !== id) {
      dispatchLedger = { sessionID: id, offset: resultsEnd(dir) };
      return [];
    }
    const read = readResultsSince(dir, dispatchLedger.offset, (problem) =>
      logger.warn(`envoy: ${problem}`)
    );
    dispatchLedger.offset = read.offset;
    return read.entries;
  };

  return { bindDispatchSession, readNewDispatchResults };
}

type DispatchSessionPart = ReturnType<typeof installDispatchSession>;

function installSkills(scope: EnvoyExtensionSetup) {
  const { pi } = scope;
  pi.on("resources_discover", async () => ({ skillPaths: [envoySkillsDirectory()] }));
}

function installInboundDial(
  scope: EnvoyExtensionSetup & EnvoyClientPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const { pi, logger, notify, requireEnvoy, passDeadlineMs } = scope;
  const renewRelayEpoch: EnvoyExtensionLater["renewRelayEpoch"] = (...args) =>
    later.renewRelayEpoch(...args);
  registerEnvoyMessageRenderer(pi);
  declareNoCarry(pi, ENVOY_ENTRY_KINDS, (message, detail) => logger.warn(message, detail));

  const requireInbound = () => {
    const { inbound } = requireEnvoy().settings;
    if ("off" in inbound) {
      throw new LoggableError(`inbound messages are off for this session: ${inbound.off}`);
    }
    return inbound;
  };

  const dialInbound = async (limit?: DialLimit): Promise<SessionInbound> => {
    const inbound = requireInbound();
    if ("relaySetting" in inbound) {
      const boundMs = startTradeBoundMs(passDeadlineMs());
      const leftMs =
        limit === undefined
          ? boundMs
          : limit.deadlineAt - performance.now() - later.PASS_AFTER_DIAL_MS;
      const socket = await connectListenerRelay(
        {
          url: requireEnvoy().settings.url,
          session: () => vars.sessionID,
          credential: inbound.relayCredential,
          outage: later.inboundOutage,
          log: (line) => logger.warn(`envoy: ${line}`),
          stopping: () => vars.shuttingDown,
        },
        AbortSignal.timeout(Math.max(0, Math.min(boundMs, leftMs)))
      );
      return sessionInbound(socket, {
        name: "relay socket",
        liveView: false,
        follow: (followMs) => socket.follow(followMs),
        keep: () => () => undefined,
      });
    }
    const { natsUrls, natsCredential } = inbound;
    const broker = natsCredential.kind === "broker" ? natsCredential.broker : undefined;
    if (broker !== undefined) {
      await broker.ready({
        waitForReady: true,
        boundMs: startTradeBoundMs(passDeadlineMs()),
      });
    }
    const standIn = natsConnectStore[NATS_CONNECT];
    const plan = standIn?.plan ?? NATS_DIAL_PLAN;
    const left = limit === undefined ? Infinity : limit.deadlineAt - performance.now();
    const nats = await connectNats(
      standIn?.connect ?? connect,
      natsConnectionOptions({
        servers: natsUrls,
        name: clientConnectionName(`omp-${vars.sessionID || "unknown"}`, connectionBuild()),
        credential: natsCredential,
      }),
      { ...plan, budgetMs: natsDialBudget(left, later.PASS_AFTER_DIAL_MS, plan) },
      {
        ...standIn?.waits,
        firstBoundMs: left,
        stopped: () => vars.shuttingDown || limit?.stopped() === true,
        credential: natsCredential,
        onTokenDropped: (_error, attempt) =>
          logger.warn(`envoy: NATS dial ${attempt}: ${NATS_DIAL_TOKEN_DROPPED}`),
        onRetry: (error, delayMs, attempt) =>
          logger.warn(
            `envoy: NATS dial ${attempt} failed (${natsFailureReason(error)}); dialing again in ${delayMs} ms, unless the pass stops or runs out of time first`
          ),
      }
    );
    return sessionInbound(nats, {
      name: "NATS connection",
      liveView: true,
      follow: async (followMs) => {
        if (broker !== undefined) await followNatsCredential(nats, broker, followMs);
      },
      keep: () =>
        broker === undefined
          ? () => undefined
          : keepNatsCredential(nats, broker, (text) => {
              logger.warn(`envoy: ${text}`);
              notify(vars.activeSessionContext, `envoy: ${text}`, "warning");
            }),
    });
  };

  const ensureConnection = async (
    dial: () => Promise<SessionInbound> = dialInbound
  ): Promise<SessionInbound> => {
    if (vars.connection?.isClosed() === false) return vars.connection;
    const dialled = await dial();
    if (vars.shuttingDown || vars.connection?.isClosed() === false) {
      await dialled.close().catch(() => {});
      if (!vars.shuttingDown && vars.connection?.isClosed() === false) return vars.connection;
      throw new LoggableError(
        `the session shut down while its ${dialled.name} was being opened; the connection it opened was closed`
      );
    }
    vars.connection = dialled;
    void watchReconnects(dialled);
    vars.stopInboundKeeper();
    vars.stopInboundKeeper = dialled.keep();
    return vars.connection;
  };

  const watchReconnects = async (watched: SessionInbound): Promise<void> => {
    try {
      for await (const status of watched.status()) {
        if (vars.connection !== watched) return;
        if (status.type !== Events.Reconnect) continue;
        later.unanswered.delete(watched);
        renewRelayEpoch();
      }
    } catch (error) {
      logger.warn(`envoy: the ${watched.name}'s status reader failed`, {
        error: natsFailureReason(error),
      });
    }
  };

  const heldSessions = new Map<string, number>();
  const holdSession = (session: string): void => {
    heldSessions.set(session, (heldSessions.get(session) ?? 0) + 1);
  };
  const releaseSession = (session: string): void => {
    const remaining = (heldSessions.get(session) ?? 1) - 1;
    if (remaining > 0) heldSessions.set(session, remaining);
    else heldSessions.delete(session);
  };
  const underWay = async <T>(session: string, call: () => Promise<T>): Promise<T> => {
    holdSession(session);
    try {
      return await call();
    } finally {
      releaseSession(session);
    }
  };

  return {
    requireInbound,
    dialInbound,
    ensureConnection,
    heldSessions,
    holdSession,
    releaseSession,
    underWay,
  };
}

type InboundDialPart = ReturnType<typeof installInboundDial>;

function installDispatchReply(
  scope: EnvoyExtensionSetup,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const { pi, logger, dispatchConfigFor } = scope;
  const sessionOpen: EnvoyExtensionLater["sessionOpen"] = (...args) => later.sessionOpen(...args);
  const lost = lostAnswers((notice, session) => {
    if (!vars.shuttingDown && sessionOpen(session)) later.unwritten.sendNotice(notice);
  });
  const postReply = async (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    replySessionID: string
  ): Promise<DispatchWriteLandedError | undefined> => {
    if (!sessionOpen(replySessionID)) {
      logger.warn("envoy: a reply is signed as the session its message reached, which is closed", {
        addressed: replySessionID,
        open: vars.sessionID,
      });
    }
    try {
      await postDeliveryReply(
        await dispatchConfigFor(replySessionID),
        replySessionID,
        delivery,
        result,
        PI_ENVOY_USER_AGENT
      );
      return undefined;
    } catch (error) {
      if (!(error instanceof DispatchWriteLandedError)) throw error;
      logger.warn("envoy: a reply landed on Dispatch, which gave no copy of its answer", {
        resource: delivery.resource,
        id: delivery.id,
        attempt: delivery.attempt,
        error: error.message,
      });
      return error;
    }
  };
  const postDispatchReply = async (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    replySessionID: string
  ): Promise<void> => {
    const landed = await postReply(delivery, result, replySessionID);
    if (landed !== undefined) lost.tell(delivery, result, replySessionID, landed);
  };

  const typedPictures = new TypedPictures();
  later.typedPictures = typedPictures;
  pi.on("input", async (event, context) => {
    later.cardWake.noteIfIdle(context);
    later.unwritten.handNotices();
    if (event.source !== "extension") return undefined;
    const images = typedPictures.handOver(event.text);
    return images === undefined ? undefined : { images: [...(event.images ?? []), ...images] };
  });

  const postAnswer: typeof postDispatchReply = (delivery, result, session) =>
    lost.watch(delivery, result, session, postDispatchReply(delivery, result, session));

  return { postReply, postDispatchReply, postAnswer, tellLost: lost.tell, typedPictures };
}

type DispatchReplyPart = ReturnType<typeof installDispatchReply>;

function installCards(
  scope: EnvoyExtensionSetup & EnvoyClientPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const { pi, logger, publishedInterface, serverClock } = scope;
  const hostSessionID: EnvoyExtensionLater["hostSessionID"] = (...args) =>
    later.hostSessionID(...args);
  const sessionOpen: EnvoyExtensionLater["sessionOpen"] = (...args) => later.sessionOpen(...args);
  const cardWake = new CardWake({
    now: () => Date.now(),
    sendMessage: (message, options) => pi.sendMessage(message, options),
    startupTurn: () => publishedInterface?.startupTurn,
    isOwnSession: (session) => sessionOpen(session),
    startupTurnCapMs: startupTurnCap(process.env, (text) => logger.warn(`envoy: ${text}`)),
    record: cardWakeRecord(process.env),
  });
  later.cardWake = cardWake;

  const cardAges = new CardAges({
    now: () => Date.now(),
    clockOffset: () => serverClock.offset(),
    record: (session, entry) => {
      try {
        pi.appendEntry(CARD_DELIVERED_ENTRY, entry);
      } catch (error) {
        logger.warn(
          `envoy: the time card ${entry.event_id} reached session ${session} could not be recorded in the session file`,
          { error: messageFor(error) }
        );
      }
    },
  });

  const handCard = (
    content: string | readonly ContentBlock[],
    deliverAs: CardDelivery,
    identity: DedupeIdentity | undefined,
    dispatchMessageId: string | undefined
  ): void => {
    const known = {
      ...(identity === undefined ? {} : ledgerIdentity(identity)),
      ...(dispatchMessageId === undefined
        ? {}
        : ({ dispatchMessageId } satisfies DispatchMessageCardDetails)),
    };
    if (deliverAs === "inert") {
      void pi.sendMessage(
        {
          customType: "envoy-message",
          content,
          display: true,
          details: { ...known, handOver: "inert" } satisfies Pick<EnvoyCardMarker, "handOver">,
        },
        { deliverAs: "steer", triggerTurn: false }
      );
      return;
    }
    const { details, ...options } = cardWake.deliveryFor(
      deliverAs === "aside",
      vars.activeSessionContext
    );
    void pi.sendMessage(
      { customType: "envoy-message", content, display: true, details: { ...known, ...details } },
      options
    );
  };

  const hostSettled = (): boolean => {
    const hostContext = vars.activeSessionContext;
    return (
      hostContext?.isIdle?.() === true &&
      hostContext.hasPendingMessages?.() === false &&
      !vars.shuttingDown &&
      hostSessionID() === vars.sessionID
    );
  };

  const cardNotShown = (card: string, identity: DedupeIdentity | undefined): void => {
    logger.warn("envoy: a card was not shown here; the session it names is closed", {
      addressed: card,
      eventID: identity?.event_id,
      open: vars.sessionID,
    });
  };

  return { cardWake, cardAges, handCard, hostSettled, cardNotShown };
}

type CardsPart = ReturnType<typeof installCards>;

function installMessageTaken(scope: EnvoyExtensionSetup, later: EnvoyExtensionLater) {
  const { pi, logger } = scope;
  const transcriptSessionID: EnvoyExtensionLater["transcriptSessionID"] = (...args) =>
    later.transcriptSessionID(...args);
  const hostSessionID: EnvoyExtensionLater["hostSessionID"] = (...args) =>
    later.hostSessionID(...args);
  const recordTake = (session: string, messageId: string, message?: unknown): void => {
    if (transcriptSessionID() !== session) {
      logger.warn(
        "envoy: a person's Dispatch message this session took was not recorded: the host is on another session",
        { addressed: session, messageID: messageId, open: hostSessionID() }
      );
      return;
    }
    try {
      pi.appendEntry(MESSAGE_TAKEN_ENTRY, messageTaken(session, messageId, message));
    } catch (error) {
      logger.warn(
        "envoy: a person's Dispatch message this session took could not be recorded in the session file",
        { error: messageFor(error), messageID: messageId }
      );
    }
  };

  return { recordTake };
}

type MessageTakenPart = ReturnType<typeof installMessageTaken>;

function withdrawDispatchTurn(
  scope: Pick<DispatchReplyPart, "typedPictures"> & {
    readonly turnSessionID: string;
    readonly messageID: string;
  }
): void {
  const { typedPictures, turnSessionID, messageID } = scope;
  dropInjectedUserTurn(turnSessionID, messageID);
  typedPictures.withdraw(messageID);
}

function installUnwrittenFrames(
  scope: EnvoyExtensionSetup & EnvoyClientPart & DispatchReplyPart & CardsPart & MessageTakenPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const { pi, logger, delivered, typedPictures, handCard, hostSettled, cardNotShown, recordTake } =
    scope;
  const matchStreamTurn: EnvoyExtensionLater["matchStreamTurn"] = (...args) =>
    later.matchStreamTurn(...args);
  const hostSessionID: EnvoyExtensionLater["hostSessionID"] = (...args) =>
    later.hostSessionID(...args);
  const unwritten = new UnwrittenFrames({
    sessionID: () => vars.sessionID,
    hostIsOn: (card) => hostSessionID() === card,
    settled: hostSettled,
    recordDelivered: async (card, identity) => {
      await later.ledger?.recordDeliveredFor(card, identity);
    },
    handCard,
    cardNotShown,
    recordTake,
    handNotice: (content) => {
      void pi.sendMessage(
        { customType: "envoy-message", content, display: true, details: LOCAL_ENVOY_NOTICE },
        { deliverAs: "steer", triggerTurn: false }
      );
    },
    matchTurn: (message) => matchStreamTurn(vars.sessionID, message, false),
    turnWithdrawn: (turnSessionID, messageID) =>
      withdrawDispatchTurn({ typedPictures, turnSessionID, messageID }),
    handBackFailed: (identity, error) => {
      logger.warn("envoy: a card waiting for a settled host could not be handed", {
        eventID: identity.event_id,
        error: messageFor(error),
      });
    },
    handNoticeFailed: (error) => {
      logger.warn("envoy: a replay notice waiting for a settled host could not be handed", {
        error: messageFor(error),
      });
    },
    recordNotice: (id, content) => {
      if (hostSessionID() !== vars.sessionID) throw new Error("the host is on another session");
      pi.appendEntry(REPLAY_NOTICE_ENTRY, { id, content });
    },
    noticeHanded: (id) => {
      pi.appendEntry(REPLAY_NOTICE_ENTRY, { id, handed: true });
    },
    recordNoticeFailed: (error) => {
      logger.warn("envoy: a held replay notice could not be recorded in the session file", {
        error: messageFor(error),
      });
    },
  });
  later.unwritten = unwritten;
  const sendNotice = (content: string): void => {
    if (!vars.shuttingDown) unwritten.sendNotice(content);
  };

  const showReplayCard = (
    session: string,
    content: string,
    envelope: unknown,
    deliverAs: CardDelivery = "card"
  ): "shown" | "queued" | "failed" => {
    const parsed = ClaimIdentitySchema.safeParse(envelope);
    const identity = parsed.success ? parsed.data : undefined;
    const claim = delivered.claim(identity);
    if (
      claim === undefined &&
      identity !== undefined &&
      (delivered.pending(identity) || unwritten.waitsOnCard(identity))
    ) {
      return "queued";
    }
    const outcome = unwritten.sendCard(session, content, deliverAs, identity, claim);
    return outcome === "closed" ? "failed" : outcome;
  };

  return { unwritten, sendNotice, showReplayCard };
}

type UnwrittenFramesPart = ReturnType<typeof installUnwrittenFrames>;

type PendingCommand = Extract<CommandReceipt, { state: "pending" }>;

interface PendingCommandHandoff {
  readonly receipt: PendingCommand;
  readonly delivery: DispatchDelivery;
  readonly kind: "shell" | "slash";
  answer?: Promise<boolean>;
}

type MovedBtwReceipt = "pending" | "answered";

function releaseWaitingHandoff(scope: {
  readonly owner: Relay;
  readonly held: DeliveryClaim;
}): boolean {
  const { owner, held } = scope;
  return owner.waitingHandoffs.delete(held);
}

function holdWaitingHandoff(scope: {
  readonly owner: Relay;
  readonly held: DeliveryClaim;
  readonly onReturn: (() => void) | undefined;
}): void {
  const { owner, held, onReturn } = scope;
  owner.waitingHandoffs.set(held, onReturn);
}

function pendingCommandOf(scope: {
  readonly owner: Relay;
  readonly key: string;
}): PendingCommandHandoff | undefined {
  const { owner, key } = scope;
  return owner.pendingCommands.get(key);
}

function holdsPendingCommand(scope: { readonly owner: Relay; readonly key: string }): boolean {
  const { owner, key } = scope;
  return owner.pendingCommands.has(key);
}

function holdPendingCommand(scope: {
  readonly owner: Relay;
  readonly key: string;
  readonly handoff: PendingCommandHandoff;
}): void {
  const { owner, key, handoff } = scope;
  owner.pendingCommands.set(key, handoff);
}

function releasePendingCommand(scope: { readonly owner: Relay; readonly key: string }): void {
  const { owner, key } = scope;
  owner.pendingCommands.delete(key);
}

function pendingInputCount(scope: { readonly owner: Relay }): number {
  const { owner } = scope;
  return owner.pendingInputs.size;
}

function reservePendingInput(scope: {
  readonly owner: Relay;
  readonly held: DeliveryClaim;
  readonly reserved: PendingDispatchInput;
}): void {
  const { owner, held, reserved } = scope;
  owner.pendingInputs.set(held, reserved);
}

function installPersonTurns(
  scope: EnvoyExtensionSetup &
    DispatchTurnsAndAsksPart &
    InboundDialPart &
    DispatchReplyPart &
    MessageTakenPart &
    UnwrittenFramesPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    movedSendReplies,
    notedSessionIDs,
    holdSession,
    releaseSession,
    underWay,
    postReply,
    postDispatchReply,
    postAnswer,
    tellLost,
    typedPictures,
    recordTake,
    unwritten,
  } = scope;
  const transcriptSessionID: EnvoyExtensionLater["transcriptSessionID"] = (...args) =>
    later.transcriptSessionID(...args);
  const relayOpen: EnvoyExtensionLater["relayOpen"] = (...args) => later.relayOpen(...args);
  const closedRelayRefusal: EnvoyExtensionLater["closedRelayRefusal"] = (...args) =>
    later.closedRelayRefusal(...args);
  const agentStreamOf: EnvoyExtensionLater["agentStreamOf"] = (...args) =>
    later.agentStreamOf(...args);
  const refreshAgentStreamSettings: EnvoyExtensionLater["refreshAgentStreamSettings"] = (...args) =>
    later.refreshAgentStreamSettings(...args);
  const hostSessionID: EnvoyExtensionLater["hostSessionID"] = (...args) =>
    later.hostSessionID(...args);
  const sessionOpen: EnvoyExtensionLater["sessionOpen"] = (...args) => later.sessionOpen(...args);
  const btwEvents = new Set<string>();
  const noteBtw = (eventID: string | undefined): void => {
    if (eventID === undefined) return;
    btwEvents.delete(eventID);
    btwEvents.add(eventID);
    if (btwEvents.size > BTW_EVENTS_LIMIT) {
      const oldest = btwEvents.values().next();
      if (oldest.done !== true) btwEvents.delete(oldest.value);
    }
  };

  const SHELL_COMMAND_LIMIT_MS = Number(process.env.ENVOY_SHELL_COMMAND_LIMIT_MS ?? "") || 120_000;

  const runningShellCommands = new Map<
    string,
    { readonly command: string; readonly finished: Promise<void>; stop: () => void }
  >();

  const postTypedInputReply = async (
    delivery: DispatchDelivery,
    replySessionID: string,
    result: DeliveryReplyArgs,
    post = postAnswer
  ): Promise<void> => {
    try {
      await post(delivery, result, replySessionID);
    } catch (error) {
      if (
        !(error instanceof DispatchServiceError) ||
        !error.fromDispatch ||
        error.status >= 500 ||
        error.status === 429
      ) {
        throw error;
      }
      await postReply(
        delivery,
        { ...result, body: `Dispatch refused the command report: ${error.message}` },
        replySessionID
      );
      tellLost(delivery, result, replySessionID, error);
    }
  };

  type CommandReportAddress = CommandAddress &
    Pick<Exclude<CommandReceipt, PendingCommand>, "command_outcome">;

  const answeringCommands = new Map<string, Promise<true>>();
  const commandAnswerKey = (address: CommandAddress): string =>
    `${address.session_id}\0${handledAttemptKey(address.message_id, address.attempt)}`;
  const answerCommand = (
    address: CommandReportAddress,
    post: () => Promise<void>,
    privateReceipt = false
  ): Promise<true> => {
    const key = commandAnswerKey(address);
    const existing = answeringCommands.get(key);
    if (existing !== undefined) return existing;
    const { promise, resolve, reject } = Promise.withResolvers<true>();
    answeringCommands.set(key, promise);
    void underWay(address.session_id, async () => {
      await post();
      try {
        markCommand(address, "answered", privateReceipt);
      } catch (error) {
        logger.warn("envoy: Dispatch answered a command but Pi could not record its receipt", {
          attempt: address.attempt,
          error: messageFor(error),
          messageID: address.message_id,
        });
      }
    }).then(
      () => {
        answeringCommands.delete(key);
        resolve(true);
      },
      (error: unknown) => {
        answeringCommands.delete(key);
        reject(error);
      }
    );
    return promise;
  };

  const refuseCommand = (
    delivery: DispatchDelivery,
    address: CommandAddress,
    state: "refuse" | "shell-too-late"
  ): Promise<true> => {
    const confirmed = { ...address, command_outcome: "not_sent" } as const;
    return answerCommand(
      confirmed,
      async () => {
        markCommand(confirmed, state);
        if (state === "shell-too-late") {
          typedPictures.withdraw(address.message_id);
          await postTypedInputReply(
            delivery,
            address.session_id,
            commandReply(SHELL_COMMAND_LATE_REPLY, confirmed.command_outcome),
            postDispatchReply
          );
        } else {
          await postDispatchReply(
            delivery,
            commandReply(MOVED_COMMAND_REFUSAL, confirmed.command_outcome),
            address.session_id
          );
        }
      },
      true
    );
  };

  const replyToReturnedCommand = async (
    delivery: DispatchDelivery,
    address: CommandAddress,
    state: "refuse" | "shell-too-late"
  ): Promise<void> => {
    try {
      await refuseCommand(delivery, address, state);
    } catch (error) {
      logger.warn("envoy: could not reply to a command returned by a closed relay", {
        attempt: address.attempt,
        error: messageFor(error),
        messageID: address.message_id,
      });
    }
  };

  const returnedCommandReplies = new Set<Promise<void>>();
  const startReturnedCommandReply = (
    { delivery, receipt }: PendingCommandHandoff,
    state: "refuse" | "shell-too-late"
  ): void => {
    const reply = replyToReturnedCommand(delivery, receipt, state).finally(() =>
      returnedCommandReplies.delete(reply)
    );
    returnedCommandReplies.add(reply);
  };

  const returnedShells = new Map<
    string,
    { readonly receipt: PendingCommand; readonly timer: NodeJS.Timeout }
  >();
  const pendingShellTimeLeft = (receipt: PendingCommand): number =>
    receipt.confirmed_at_ms + PENDING_SHELL_MAX_AGE_MS - Date.now();
  const cancelReturnedShell = (key: string): void => {
    const returned = returnedShells.get(key);
    if (returned === undefined) return;
    returnedShells.delete(key);
    clearTimeout(returned.timer);
    releaseSession(returned.receipt.session_id);
  };
  const returnPendingCommand = (owner: Relay, key: string): void => {
    const command = pendingCommandOf({ owner, key });
    if (command === undefined) return;
    releasePendingCommand({ owner, key });
    if (command.kind === "slash") {
      startReturnedCommandReply(command, "refuse");
      return;
    }
    if (vars.shuttingDown) return;
    const scoped = commandAnswerKey(command.receipt);
    const remaining = pendingShellTimeLeft(command.receipt);
    if (remaining <= 0) {
      startReturnedCommandReply(command, "shell-too-late");
      return;
    }
    holdSession(command.receipt.session_id);
    const timer = setTimeout(
      () => {
        startReturnedCommandReply(command, "shell-too-late");
        cancelReturnedShell(scoped);
      },
      Math.min(remaining, PENDING_SHELL_MAX_AGE_MS)
    );
    timer.unref();
    returnedShells.set(scoped, { receipt: command.receipt, timer });
  };

  const resumeShellCommandTurn = async (
    delivery: DispatchDelivery,
    owner: Relay,
    receipt: PendingCommand,
    command: string
  ): Promise<boolean> => {
    const key = handledAttemptKey(receipt.message_id, receipt.attempt);
    const scoped = commandAnswerKey(receipt);
    while (relayOpen(owner)) {
      const answering = answeringCommands.get(scoped);
      if (answering !== undefined) return answering;
      const current = vars.dispatchCommands.get(key);
      if (current?.state === "answered") return true;
      if (current?.state !== "pending") return false;
      if (!holdsPendingCommand({ owner, key })) return false;
      const running = runningShellCommands.get(owner.sessionID);
      if (running === undefined) {
        releasePendingCommand({ owner, key });
        return runShellCommandTurn(delivery, owner, current, command);
      }
      await running.finished;
    }
    return false;
  };

  const runShellCommandTurn = (
    delivery: DispatchDelivery,
    owner: Relay,
    receipt: PendingCommand,
    command: string
  ): Promise<true> => {
    const messageId = receipt.message_id;
    typedPictures.withdraw(messageId);
    const session = owner.sessionID;
    return answerCommand(receipt, async () => {
      const running = runningShellCommands.get(session);
      const line = receipt.body;
      let refusal: string | undefined;
      let outcome: "not_sent" | "refused" = "not_sent";
      if (vars.shuttingDown) {
        refusal = shellCommandShutdownReport(line);
      } else if (!relayOpen(owner)) {
        refusal = shellCommandMovedReport(line);
      } else if (running !== undefined) {
        refusal = shellCommandBusyReport(line, running.command);
        outcome = "refused";
      }
      if (refusal !== undefined) {
        markCommand({ ...receipt, command_outcome: outcome }, "shell-refused");
        await postTypedInputReply(delivery, session, commandReply(refusal, outcome));
        return;
      }
      const cwd = vars.sessionDirectory || process.cwd();
      markCommand(receipt, "shell-launching");
      const finished = Promise.withResolvers<void>();
      const claim = { command, finished: finished.promise, stop: () => {} };
      runningShellCommands.set(session, claim);
      let report: string;
      let started = false;
      try {
        const result = await runShellCommand(command, {
          cwd,
          limitMs: SHELL_COMMAND_LIMIT_MS,
          started: (stop) => {
            started = true;
            claim.stop = stop;
            try {
              markCommand(receipt, "shell-started");
            } catch (error) {
              logger.warn("envoy: Pi launched a shell command but could not record its receipt", {
                attempt: receipt.attempt,
                error: messageFor(error),
                messageID: messageId,
              });
            }
          },
        });
        const handed = sessionOpen(session);
        const printed = shellCommandReport(line, result);
        report = handed ? printed : shellCommandWithheldReport(printed);
        if (session !== "") {
          agentStreamOf(session).record(
            agentStreamFramesSubject(session),
            {
              content: [{ text: report, type: "text" }],
              role: "user",
              tag: messageId,
              timestamp: Date.now(),
            },
            false,
            messageId,
            undefined,
            false
          );
        }
        if (handed) {
          try {
            void pi.sendMessage(
              {
                content: shellCommandMessage(report),
                customType: "envoy-message",
                details: {
                  ...LOCAL_ENVOY_NOTICE,
                  ...({ dispatchMessageId: messageId } satisfies DispatchMessageCardDetails),
                },
                display: true,
              },
              { deliverAs: "nextTurn", triggerTurn: false }
            );
          } catch (error) {
            logger.warn("envoy: the agent did not take a copy of a shell command report", {
              error: messageFor(error),
              messageID: messageId,
            });
          }
        }
      } finally {
        if (runningShellCommands.get(session) === claim) runningShellCommands.delete(session);
        finished.resolve();
      }
      await postTypedInputReply(
        delivery,
        session,
        commandReply(report, started ? "ran" : "refused")
      );
    });
  };

  const runTypedInput = (
    sendUserInput: NonNullable<PiApi["sendUserInput"]>,
    delivery: DispatchDelivery,
    replySessionID: string,
    turn: AcceptedUserTurn,
    content: string | readonly ContentBlock[],
    pictureAddresses: readonly string[],
    input: PendingDispatchInput | undefined
  ): void => {
    const images =
      typeof content === "string"
        ? []
        : content.filter((block): block is ImageContent => block.type === "image");
    const noted = vars.sessionID;
    if (images.length > 0) {
      typedPictures.admit(turn.messageId, {
        addresses: pictureAddresses,
        body: turn.body,
        images,
        sessionID: noted,
      });
    }
    noteTypedUserTurn(noted, turn.messageId);
    notedSessionIDs.add(noted);
    const send = async () =>
      sendUserInput(turn.body, {
        ...(turn.mode === "aside" && { deliverAs: "aside" as const }),
        tag: turn.messageId,
      });
    void underWay(replySessionID, () =>
      send()
        .then(
          (result) => {
            if (input?.cancellation.signal.aborted) return undefined;
            const submitted = result.handled === "prompt" || result.handled === "skill";
            if (submitted) {
              typedPictures.inputPassed(turn.messageId);
              unwritten.turnSubmitted(turn.messageId);
              logger.info("envoy: typed input submitted", {
                messageID: turn.messageId,
                sessionID: replySessionID,
              });
            } else {
              dropInjectedUserTurn(noted, turn.messageId);
              typedPictures.withdraw(turn.messageId);
              void unwritten.turnHandled(turn.messageId);
            }
            const answer = typedInputAnswer(turn, result);
            if (
              answer === undefined &&
              result.handled === "command" &&
              slashCommandFrom(turn.body) !== undefined
            ) {
              recordTake(replySessionID, turn.messageId);
            }
            return answer;
          },
          (error: unknown) => {
            if (input?.cancellation.signal.aborted) return undefined;
            dropInjectedUserTurn(noted, turn.messageId);
            typedPictures.withdraw(turn.messageId);
            void unwritten.turnHandled(turn.messageId);
            return typedInputAnswer(turn, { error: messageFor(error) });
          }
        )
        .then(async (reply) => {
          if (input?.cancellation.signal.aborted) return;
          refreshAgentStreamSettings(hostSessionID());
          if (reply === undefined) return;
          await postTypedInputReply(delivery, replySessionID, reply);
          if (slashCommandFrom(turn.body) !== undefined && reply.command_outcome === undefined) {
            recordTake(replySessionID, turn.messageId);
          }
        })
        .catch((error: unknown) => {
          logger.warn("envoy: the reply to a person's typed input did not reach Dispatch", {
            attempt: delivery.attempt,
            error: messageFor(error),
            messageID: delivery.id,
          });
        })
    );
  };

  const isHumanDispatchCard = (rendered: RenderInboundResult): boolean => {
    const actor = rendered.dispatchActor;
    return actor?.kind === "user" && actor.act === undefined;
  };

  const commandKind = (body: string): "shell" | "slash" | undefined => {
    if (pi.sendUserInput !== undefined && shellCommandFrom(body) !== undefined) return "shell";
    if (slashCommandFrom(body) !== undefined) return "slash";
    return undefined;
  };

  const acceptedUserTurn = (
    rendered: RenderInboundResult & { readonly delivery: DispatchDelivery },
    owner: Relay,
    address: CommandAddress,
    frame: ConsumerFrame
  ): Promise<AcceptedUserTurnDelivery | "withdrawn" | undefined> =>
    acceptUserTurn({
      actorId: owner.sessionID,
      checkRecipient: () => {
        if (relayOpen(owner)) return;
        if (commandKind(rendered.delivery.body) !== undefined) markCommand(address, "refuse");
        throw new Error("the accepting session's relay is closed");
      },
      dispatch: (timeoutMs) => timedDispatchClient(timeoutMs, () => owner.sessionID),
      frame,
      handle: (key, delivery) => {
        vars.handledDispatchAttempts.add(key);
        pi.appendEntry(HANDLED_ATTEMPT_ENTRY, {
          attempt: delivery.attempt,
          message_id: delivery.id,
        });
        const open = hostSessionID();
        if (open !== owner.sessionID) {
          logger.warn("envoy: a handled attempt was written to another session's transcript", {
            addressed: owner.sessionID,
            attempt: delivery.attempt,
            messageID: delivery.id,
            open,
          });
        }
      },
      handled: (key) => vars.handledDispatchAttempts.has(key),
      rendered,
      warn: (refusal) => {
        const fields = { attempt: refusal.delivery.attempt, messageID: refusal.delivery.id };
        if (refusal.reason === "handled") {
          logger.warn(
            "envoy: a frame names a Dispatch attempt this session already delivered; it arrives as a card",
            fields
          );
          return;
        }
        if (refusal.reason === "withdrawn") {
          logger.warn(
            "envoy: Dispatch refused the take of a direct message because a Stop of this session withdrew it; it is dropped",
            fields
          );
          return;
        }
        if (refusal.reason === "no-body") {
          logger.warn(
            "envoy: Dispatch accepted a direct message without the stored body and mode to inject; it arrives as a card",
            fields
          );
          return;
        }
        if (refusal.reason === "landed") {
          logger.warn(
            "envoy: Dispatch recorded this session's accept of a direct message and gave no copy of its answer, so no turn follows; it arrives as a card",
            { ...fields, error: refusal.error.message }
          );
          return;
        }
        logger.warn(
          "envoy: Dispatch did not accept a direct message as this session's turn; it arrives as a card",
          { ...fields, error: messageFor(refusal.error) }
        );
      },
    });

  const rememberCommand = (key: string, mark: CommandReceipt, privateReceipt = false): void => {
    const transcriptOpen = transcriptSessionID() === mark.session_id;
    if (
      mark.state === "refuse" ||
      mark.state === "shell-too-late" ||
      ((privateReceipt || !transcriptOpen) && (mark.state === "spent" || mark.state === "answered"))
    ) {
      const { session_id, message_id, attempt, state, command_outcome } = mark;
      if (transcriptOpen && state === "answered") vars.dispatchCommands.set(key, mark);
      recordLateCommandReceipt(process.env, {
        session_id,
        message_id,
        attempt,
        state,
        ...(command_outcome === undefined ? {} : { command_outcome }),
      });
      if (transcriptOpen && state !== "answered") vars.dispatchCommands.set(key, mark);
    } else if (transcriptOpen) {
      if (mark.state === "pending" || mark.state === "answered")
        vars.dispatchCommands.set(key, mark);
      pi.appendEntry(COMMAND_RECEIPT_ENTRY, mark);
      if (mark.state !== "pending" && mark.state !== "answered")
        vars.dispatchCommands.set(key, mark);
    } else {
      throw new Error("the command's transcript is no longer open");
    }
  };

  const markCommand = (
    address: CommandReportAddress,
    state: Exclude<CommandReceipt["state"], "pending">,
    privateReceipt = false
  ): void => {
    const { session_id, message_id, attempt, command_outcome } = address;
    rememberCommand(
      handledAttemptKey(message_id, attempt),
      {
        session_id,
        message_id,
        attempt,
        state,
        ...(command_outcome === undefined ? {} : { command_outcome }),
      },
      privateReceipt
    );
  };

  const replyToMovedSend = (owner: Relay, delivery: DispatchDelivery): void => {
    const reply = underWay(owner.sessionID, () =>
      postDispatchReply(delivery, { body: MOVED_ACCEPTED_SEND_REPLY }, owner.sessionID)
    )
      .catch((error: unknown) => {
        logger.warn("envoy: could not reply to an accepted message returned by a closed relay", {
          attempt: delivery.attempt,
          error: messageFor(error),
          messageID: delivery.id,
        });
      })
      .finally(() => movedSendReplies.delete(reply));
    movedSendReplies.add(reply);
  };

  const movedBtwFile = (session: string, event: string): string =>
    join(
      dispatchSessionDirectory(process.env, session),
      "moved-btw",
      createHash("sha256").update(event).digest("hex")
    );
  const movedBtwReplies = new Map<string, Promise<boolean>>();
  const unwrittenBtwReceipts = new Map<string, MovedBtwReceipt>();
  const readMovedBtw = (file: string): MovedBtwReceipt | undefined => {
    const unwritten = unwrittenBtwReceipts.get(file);
    if (unwritten !== undefined) return unwritten;
    try {
      return readFileSync(file, "utf8") === "answered" ? "answered" : "pending";
    } catch (error) {
      if (!hasErrnoCode(error, "ENOENT")) throw error;
      return undefined;
    }
  };
  const rememberMovedBtw = (file: string, state: MovedBtwReceipt): void => {
    try {
      if (state === "pending") mkdirSync(dirname(file), { recursive: true, mode: 0o700 });
      writeAtomically(file, state);
      unwrittenBtwReceipts.delete(file);
    } catch (error) {
      unwrittenBtwReceipts.set(file, state);
      logger.warn("envoy: could not record a moved BTW", { error: messageFor(error) });
    }
  };
  const replyToMovedBtw = (session: string, delivery: DispatchDelivery, file: string) => {
    const inFlight = movedBtwReplies.get(file);
    if (inFlight !== undefined) return inFlight;
    const reply = underWay(session, async () => {
      await postDispatchReply(delivery, { error: MOVED_BTW_REFUSAL }, session);
      rememberMovedBtw(file, "answered");
      return true;
    })
      .catch((error: unknown) => {
        logger.warn("envoy: could not refuse a BTW returned by a closed relay", {
          attempt: delivery.attempt,
          error: messageFor(error),
          messageID: delivery.id,
        });
        return false;
      })
      .finally(() => movedBtwReplies.delete(file));
    movedBtwReplies.set(file, reply);
    return reply;
  };
  const settleMovedBtw = async (
    owner: Relay,
    frame: ConsumerFrame,
    answered: Promise<boolean>
  ): Promise<void> => {
    frame.release();
    if (!(await answered)) {
      frame.nak(relayOpen(owner) ? "other" : closedRelayRefusal());
      return;
    }
    frame.done();
    if (relayOpen(owner)) owner.delivery.persist();
  };

  const acceptForHandoff = async (
    owner: Relay,
    rendered: RenderInboundResult & { readonly delivery: DispatchDelivery },
    address: CommandAddress,
    key: string,
    held: DeliveryClaim,
    frame: ConsumerFrame
  ): Promise<AcceptedUserTurnDelivery | "withdrawn" | undefined> => {
    const accepted = await acceptedUserTurn(rendered, owner, address, frame);
    if (accepted === undefined || accepted === "withdrawn") return accepted;
    const { turn, delivery } = accepted;
    if (turn.messageId !== address.message_id) {
      logger.warn("envoy: Dispatch's accept answered for another message", {
        messageID: address.message_id,
      });
      return undefined;
    }
    const kind = commandKind(turn.body);
    if (kind === undefined) {
      if (relayOpen(owner))
        holdWaitingHandoff({ owner, held, onReturn: () => replyToMovedSend(owner, delivery) });
      else replyToMovedSend(owner, delivery);
      return accepted;
    }

    if (relayOpen(owner)) {
      const receipt: PendingCommand = {
        ...address,
        state: "pending",
        body: turn.body,
        confirmed_at_ms: Date.now(),
        mode: turn.mode,
      };
      holdPendingCommand({ owner, key, handoff: { receipt, delivery, kind } });
      rememberCommand(key, receipt);
    } else if (kind === "slash") {
      await replyToReturnedCommand(delivery, address, "refuse");
    } else {
      const confirmed = { ...address, command_outcome: "not_sent" } as const;
      markCommand(confirmed, "refuse");
      try {
        const body = vars.shuttingDown
          ? shellCommandShutdownReport(turn.body)
          : shellCommandMovedReport(turn.body);
        await answerCommand(confirmed, () =>
          postDispatchReply(delivery, commandReply(body, "not_sent"), address.session_id)
        );
      } catch (error) {
        logger.warn("envoy: a person's shell command from Dispatch was not answered", {
          attempt: address.attempt,
          error: messageFor(error),
          messageID: address.message_id,
        });
      }
    }
    return accepted;
  };

  return {
    btwEvents,
    noteBtw,
    runningShellCommands,
    answeringCommands,
    commandAnswerKey,
    answerCommand,
    refuseCommand,
    returnedCommandReplies,
    returnedShells,
    pendingShellTimeLeft,
    cancelReturnedShell,
    returnPendingCommand,
    resumeShellCommandTurn,
    runShellCommandTurn,
    runTypedInput,
    isHumanDispatchCard,
    commandKind,
    markCommand,
    movedBtwFile,
    movedBtwReplies,
    readMovedBtw,
    rememberMovedBtw,
    replyToMovedBtw,
    settleMovedBtw,
    acceptForHandoff,
  };
}

type PersonTurnsPart = ReturnType<typeof installPersonTurns>;

function installControllerRequests(
  scope: EnvoyExtensionSetup & InboundDialPart & DispatchReplyPart,
  later: EnvoyExtensionLater
) {
  const { logger, publishedInterface, underWay, postDispatchReply } = scope;
  const relayOpen: EnvoyExtensionLater["relayOpen"] = (...args) => later.relayOpen(...args);
  const closedRelayRefusal: EnvoyExtensionLater["closedRelayRefusal"] = (...args) =>
    later.closedRelayRefusal(...args);
  const refuseControllerTarget = (
    owner: Relay,
    relayed: ConsumerFrame,
    held: DeliveryClaim,
    delivery: DispatchDelivery,
    error: string,
    session: string
  ): void => {
    releaseWaitingHandoff({ owner, held });
    relayed.release();
    void underWay(session, async () => {
      held.release();
      await postDispatchReply(delivery, { error }, session);
      relayed.done();
    }).catch((failure: unknown) => {
      held.release();
      logger.warn("envoy: a controller's refusal of a targeted message did not reach Dispatch", {
        error: messageFor(failure),
        messageID: delivery.id,
      });
      relayed.done();
    });
  };

  const checkControllerRequest = async (
    owner: Relay,
    relayed: ConsumerFrame,
    held: DeliveryClaim,
    person: string,
    delivery: DispatchDelivery
  ): Promise<WholeBody | undefined> => {
    const session = owner.sessionID;
    const sendAgain = (refusal: RefusalClass): undefined => {
      releaseWaitingHandoff({ owner, held });
      held.release();
      relayed.nak(refusal);
      return undefined;
    };
    const retry = (error: unknown): undefined => {
      logger.warn("envoy: the controller request is still pending in the relay", {
        request: delivery.id,
        error: messageFor(error),
      });
      return sendAgain("other");
    };
    const refuse = (error: string): undefined => {
      refuseControllerTarget(owner, relayed, held, delivery, error, session);
      return undefined;
    };
    if (!relayOpen(owner)) return sendAgain(closedRelayRefusal());
    const readStored = async () => {
      const client = await timedDispatchClient(WHOLE_BODY_TIMEOUT_MS, () => session);
      if (client === undefined) throw new Error("the controller cannot read the Dispatch request");
      if (delivery.resource === "message") {
        const thread = await client.getMessageThread(delivery.id, session);
        const stored =
          thread.message.id === delivery.id
            ? thread.message
            : thread.replies?.find((message) => message.id === delivery.id);
        return { stored, replacedSession: thread.replaced_session };
      }
      const thread = await client.getComment(
        delivery.id,
        {},
        { session, target: delivery.replyFields.target, attempt: delivery.attempt },
        delivery.direct === true ? session : undefined
      );
      const stored =
        thread.comment.id === delivery.id
          ? thread.comment
          : thread.replies?.find((comment) => comment.id === delivery.id);
      return { stored, replacedSession: thread.replaced_session };
    };
    const read = await readStored().then(
      (found) => ({ found, error: undefined }),
      (error: unknown) => ({ found: undefined, error })
    );
    if (read.found === undefined) {
      const { error } = read;
      if (
        error instanceof DispatchServiceError &&
        error.fromDispatch &&
        (error.status === 403 || error.status === 404)
      ) {
        return refuse("The controller could not read your request in Dispatch.");
      }
      return retry(error);
    }
    const { stored, replacedSession } = read.found;
    if (
      stored === undefined ||
      stored.deleted_at != null ||
      stored.author.kind !== "user" ||
      stored.author.act != null ||
      `user:${stored.author.id}` !== person ||
      !stored.deliveries?.some(
        (item) =>
          (item.session_id === session ||
            (replacedSession !== undefined && item.session_id === replacedSession)) &&
          item.attempt === delivery.attempt &&
          item.delivery === delivery.mode &&
          (delivery.resource === "message" ||
            ("target" in item && item.target === delivery.replyFields.target))
      )
    ) {
      return refuse(CONTROLLER_UNMATCHED_REQUEST);
    }
    if (!relayOpen(owner)) return sendAgain(closedRelayRefusal());
    const startup = publishedInterface?.startupTurn;
    if (
      delivery.mode !== "btw" &&
      startup?.session === session &&
      (startup.sentAt === undefined || Date.now() - startup.sentAt < STARTUP_TURN_CAP_MS)
    ) {
      return sendAgain("startup_deferral");
    }
    const { body, edited_at: editedAt } = stored;
    return editedAt == null ? { body } : { body, editedAt };
  };

  return { checkControllerRequest };
}

type ControllerRequestsPart = ReturnType<typeof installControllerRequests>;

interface DirectSubagent {
  target: SubagentTopicTarget | undefined;
  readonly childID: string;
  readonly agentID: string | undefined;
  readonly sessionFile: string | null | undefined;
  opening: Promise<string | undefined> | undefined;
}

interface PendingFollow {
  readonly visit: RegistrationVisit;
  readonly owner: string;
  readonly subjects: Set<string>;
  readonly claimed: Set<string>;
  readonly already: Set<string>;
  readonly accepted: Set<string>;
}

interface ProjectRefusalTransfer {
  readonly owner: string;
  readonly visit: RegistrationVisit;
  readonly subjects: Set<string>;
  applied: boolean;
}

interface Relay {
  readonly sessionID: string;
  readonly delivery: ConsumerDelivery;
  handoff: Promise<void>;
  readonly waitingHandoffs: Map<DeliveryClaim, (() => void) | undefined>;
  readonly pendingCommands: Map<string, PendingCommandHandoff>;
  readonly pendingInputs: Map<DeliveryClaim, PendingDispatchInput>;
  subscription: InboundSubscription | undefined;
  subagentDirect: boolean | undefined;
  missing: string | undefined;
}

interface ProjectionWitness {
  readonly role: string;
  readonly sessionID: string;
  readonly visit: RegistrationVisit;
  readonly recordedRole: string | null | undefined;
  readonly subjects: ReadonlySet<string>;
}

function movedBtwDelivered(
  scope: Pick<PersonTurnsPart, "readMovedBtw" | "movedBtwFile"> & {
    readonly id: string;
    readonly identity: Parameters<DeliveryLedger["delivered"]>[0];
  }
): boolean {
  const { readMovedBtw, movedBtwFile, id, identity } = scope;
  if (identity.source !== "dispatch" || identity.event_id === undefined) return true;
  try {
    return readMovedBtw(movedBtwFile(id, `event:${identity.event_id}`)) !== "pending";
  } catch {
    return false;
  }
}

function movedBtwFor(
  scope: Pick<PersonTurnsPart, "movedBtwFile"> & {
    readonly rendered: RenderInboundResult;
    readonly identity: DedupeIdentity | undefined;
    readonly relayed: ConsumerFrame;
    readonly session: string;
  }
): { readonly btw: DispatchDelivery | undefined; readonly btwFile: string | undefined } {
  const { movedBtwFile, rendered, identity, relayed, session } = scope;
  const btw = !rendered.skip && rendered.delivery?.mode === "btw" ? rendered.delivery : undefined;
  const eventID = identity?.event_id;
  const btwFile =
    btw === undefined
      ? undefined
      : movedBtwFile(
          session,
          eventID === undefined
            ? `frame:${relayed.streamID}:${relayed.streamSeq}`
            : `event:${eventID}`
        );
  return { btw, btwFile };
}

function movedBtwReceiptStep(
  scope: Pick<PersonTurnsPart, "readMovedBtw" | "replyToMovedBtw" | "settleMovedBtw"> & {
    readonly logger: EnvoyExtensionSetup["logger"];
    readonly owner: Relay;
    readonly relayed: ConsumerFrame;
    readonly session: string;
    readonly btw: DispatchDelivery | undefined;
    readonly btwFile: string | undefined;
  }
): { readonly result: Promise<void> | undefined } | undefined {
  const {
    readMovedBtw,
    replyToMovedBtw,
    settleMovedBtw,
    logger,
    owner,
    relayed,
    session,
    btw,
    btwFile,
  } = scope;
  if (btw !== undefined && btwFile !== undefined) {
    let receipt: MovedBtwReceipt | undefined;
    try {
      receipt = readMovedBtw(btwFile);
    } catch (error) {
      logger.warn("envoy: could not read a moved BTW receipt", { error: messageFor(error) });
      relayed.nak("other");
      return { result: undefined };
    }
    if (receipt === "answered") {
      relayed.done();
      owner.delivery.persist();
      return { result: undefined };
    }
    if (receipt === "pending") {
      return { result: settleMovedBtw(owner, relayed, replyToMovedBtw(session, btw, btwFile)) };
    }
  }
  return undefined;
}

function movedBtwReturn(
  scope: Pick<PersonTurnsPart, "rememberMovedBtw" | "replyToMovedBtw" | "settleMovedBtw"> & {
    readonly relayOpen: (owner: Relay) => boolean;
    readonly owner: Relay;
    readonly relayed: ConsumerFrame;
    readonly session: string;
    readonly held: DeliveryClaim | undefined;
    readonly repeat: boolean;
    readonly btw: DispatchDelivery | undefined;
    readonly btwFile: string | undefined;
  }
): (() => boolean) | undefined {
  const {
    rememberMovedBtw,
    replyToMovedBtw,
    settleMovedBtw,
    relayOpen,
    owner,
    relayed,
    session,
    held,
    repeat,
    btw,
    btwFile,
  } = scope;
  return held !== undefined &&
    !repeat &&
    btw !== undefined &&
    btwFile !== undefined &&
    !relayed.late
    ? () => {
        if (relayOpen(owner)) return false;
        if (releaseWaitingHandoff({ owner, held })) {
          rememberMovedBtw(btwFile, "pending");
          held.release();
          void settleMovedBtw(owner, relayed, replyToMovedBtw(session, btw, btwFile));
        }
        return true;
      }
    : undefined;
}

function controllerRequestCheck(
  scope: Pick<ControllerRequestsPart, "checkControllerRequest"> & {
    readonly publishedInterface: EnvoyExtensionSetup["publishedInterface"];
    readonly owner: Relay;
    readonly relayed: ConsumerFrame;
    readonly held: DeliveryClaim | undefined;
    readonly repeat: boolean;
    readonly rendered: RenderInboundResult;
  }
): Promise<WholeBody | undefined> | undefined {
  const { checkControllerRequest, publishedInterface, owner, relayed, held, repeat, rendered } =
    scope;
  const person =
    !repeat &&
    publishedInterface?.roleClaim.controllerProcess === true &&
    controllerInbound(rendered).kind === "person"
      ? rendered.dispatchActor?.id
      : undefined;
  if (held !== undefined && person !== undefined && rendered.delivery !== undefined) {
    return checkControllerRequest(owner, relayed, held, `user:${person}`, rendered.delivery);
  }
  return undefined;
}

function* awaited<T>(value: T): Generator<T, Awaited<T>, unknown> {
  return (yield value) as Awaited<T>;
}

interface PersonTurnOutcome {
  accepted: AcceptedUserTurnDelivery | undefined;
  withdrawnPost: string | undefined;
  input: PendingDispatchInput | undefined;
}

function* acceptPersonTurn(
  scope: Pick<DispatchTurnsAndAsksPart, "acceptingDispatchAttempts"> &
    Pick<InboundDialPart, "underWay"> &
    Pick<DispatchReplyPart, "postDispatchReply"> &
    Pick<
      PersonTurnsPart,
      | "commandAnswerKey"
      | "returnedShells"
      | "pendingShellTimeLeft"
      | "cancelReturnedShell"
      | "commandKind"
      | "acceptForHandoff"
    > & {
      readonly vars: EnvoyExtensionState;
      readonly relayOpen: (owner: Relay) => boolean;
      readonly closedRelayRefusal: () => CloseRefusal;
      readonly owner: Relay;
      readonly relayed: ConsumerFrame;
      readonly rendered: RenderInboundResult;
      readonly identity: DedupeIdentity | undefined;
      readonly session: string;
      readonly held: DeliveryClaim | undefined;
      readonly claim: RelayDeliveryClaim | undefined;
      readonly repeat: boolean;
    }
): Generator<
  unknown,
  | {
      readonly outcome: PersonTurnOutcome;
      readonly acceptance: Promise<void> | undefined;
      readonly resumedCommand: CommandReceipt | undefined;
    }
  | undefined,
  unknown
> {
  const {
    acceptingDispatchAttempts,
    underWay,
    postDispatchReply,
    commandAnswerKey,
    returnedShells,
    pendingShellTimeLeft,
    cancelReturnedShell,
    commandKind,
    acceptForHandoff,
    vars,
    relayOpen,
    closedRelayRefusal,
    owner,
    relayed,
    rendered,
    identity,
    session,
    held,
    claim,
    repeat,
  } = scope;
  const outcome: PersonTurnOutcome = {
    accepted: undefined,
    withdrawnPost: undefined,
    input: undefined,
  };
  let resumedCommand: CommandReceipt | undefined;
  let acceptance: Promise<void> | undefined;
  if (held !== undefined && claim !== undefined && !repeat && isUserTurnCandidate(rendered)) {
    const address = {
      session_id: session,
      message_id: rendered.delivery.id,
      attempt: rendered.delivery.attempt,
    };
    const key = handledAttemptKey(address.message_id, address.attempt);
    const scoped = commandAnswerKey(address);
    const inFlight = acceptingDispatchAttempts.get(scoped);
    if (inFlight !== undefined) yield* awaited(inFlight);
    if (relayOpen(owner)) {
      resumedCommand = vars.dispatchCommands.get(key) ?? returnedShells.get(scoped)?.receipt;
      if (resumedCommand?.state !== "answered" && resumedCommand?.state !== "spent") {
        const late = readLateCommandReceipt(process.env, address);
        if (late !== undefined) {
          vars.dispatchCommands.set(key, late);
          resumedCommand = late;
        }
      }
      if (resumedCommand === undefined) {
        const canWithdraw = typeof vars.activeSessionContext?.withdrawQueued === "function";
        const reserve = (): PendingDispatchInput | undefined => {
          if (pendingInputCount({ owner }) >= AGENT_STREAM_LIMITS.withdrawnMessages)
            return undefined;
          const cancellation = new AbortController();
          const withdrawn = Promise.withResolvers<undefined>();
          cancellation.signal.addEventListener("abort", () => withdrawn.resolve(undefined), {
            once: true,
          });
          const reserved: PendingDispatchInput = {
            address,
            identity,
            cancellation,
            withdrawn: withdrawn.promise,
            state: "reserved",
            claim,
          };
          reservePendingInput({ owner, held, reserved });
          return reserved;
        };
        const delivery = rendered.delivery;
        const refuseAtBound = async (): Promise<void> => {
          releaseWaitingHandoff({ owner, held });
          held.release();
          relayed.release();
          await underWay(session, () =>
            postDispatchReply(
              delivery,
              {
                error: `This session already holds ${AGENT_STREAM_LIMITS.withdrawnMessages} pending Dispatch messages. Please resend later.`,
              },
              session
            )
          );
          relayed.done();
        };
        const needsReservation = canWithdraw && !vars.handledDispatchAttempts.has(key);
        let storedShell = false;
        if (needsReservation && commandKind(rendered.delivery.body) === "shell") {
          const dispatch = yield* awaited(
            timedDispatchClient(WHOLE_BODY_TIMEOUT_MS, () => session)
          );
          const body =
            dispatch === undefined
              ? undefined
              : yield* awaited(wholeCarriedBody(dispatch, rendered.delivery, session));
          if (!relayOpen(owner)) {
            releaseWaitingHandoff({ owner, held });
            held.release();
            relayed.nak(closedRelayRefusal());
            return undefined;
          }
          storedShell = body !== undefined && commandKind(body.body) === "shell";
        }
        if (needsReservation && !storedShell) {
          outcome.input = reserve();
          if (outcome.input === undefined) {
            yield* awaited(refuseAtBound());
            return undefined;
          }
        }
        const accepting = acceptForHandoff(owner, rendered, address, key, held, relayed);
        acceptingDispatchAttempts.set(scoped, accepting);
        acceptance = accepting
          .finally(() => acceptingDispatchAttempts.delete(scoped))
          .then(async (result) => {
            if (result === "withdrawn") outcome.withdrawnPost = address.message_id;
            else outcome.accepted = result;
            if (
              outcome.accepted === undefined ||
              commandKind(outcome.accepted.turn.body) === "shell"
            ) {
              claim.releaseReservation();
              outcome.input = undefined;
            } else if (outcome.input !== undefined && relayOpen(owner)) {
              outcome.input.state = "accepted";
            }
            if (relayOpen(owner) && holdsPendingCommand({ owner, key })) {
              await vars.activeSessionContext?.sessionManager.ensureOnDisk();
            }
          });
        void acceptance.catch(() => undefined);
      } else if (
        resumedCommand.state === "pending" &&
        commandKind(resumedCommand.body) === "shell" &&
        !holdsPendingCommand({ owner, key }) &&
        pendingShellTimeLeft(resumedCommand) > 0
      ) {
        holdPendingCommand({
          owner,
          key,
          handoff: {
            receipt: resumedCommand,
            delivery: rendered.delivery,
            kind: "shell",
          },
        });
        vars.dispatchCommands.set(key, resumedCommand);
        cancelReturnedShell(scoped);
      }
    }
  }
  return { outcome, acceptance, resumedCommand };
}

function dispatchRefusalFor(
  scope: Pick<DispatchReplyPart, "postDispatchReply"> & {
    readonly held: DeliveryClaim;
    readonly relayed: ConsumerFrame;
    readonly session: string;
  }
): (delivery: DispatchDelivery, error: string) => Promise<void> {
  const { postDispatchReply, held, relayed, session } = scope;
  return async (delivery: DispatchDelivery, error: string): Promise<void> => {
    held.release();
    await postDispatchReply(delivery, { error }, session);
    relayed.done();
  };
}

function commandFinishFor(scope: {
  readonly logger: EnvoyExtensionSetup["logger"];
  readonly owner: Relay;
  readonly held: DeliveryClaim;
  readonly claim: RelayDeliveryClaim;
  readonly rendered: RenderInboundResult;
  readonly taken: () => Promise<void>;
}): (answer: Promise<boolean>) => void {
  const { logger, owner, held, claim, rendered, taken } = scope;
  return (answer: Promise<boolean>): void => {
    void answer
      .then(async (answered) => {
        if (answered) await taken();
        else claim.release();
      })
      .catch((error: unknown) => {
        logger.warn("envoy: a command from Dispatch could not be settled", {
          error: messageFor(error),
          messageID: rendered.delivery?.id,
        });
        claim.release();
      })
      .finally(() => releaseWaitingHandoff({ owner, held }));
  };
}

function dispatchCommandStep(
  scope: Pick<
    PersonTurnsPart,
    | "answeringCommands"
    | "commandAnswerKey"
    | "answerCommand"
    | "commandKind"
    | "refuseCommand"
    | "cancelReturnedShell"
    | "returnPendingCommand"
    | "runShellCommandTurn"
    | "resumeShellCommandTurn"
  > &
    Pick<DispatchReplyPart, "postDispatchReply"> &
    Pick<MessageTakenPart, "recordTake"> &
    Pick<InboundDialPart, "underWay"> & {
      readonly vars: EnvoyExtensionState;
      readonly relayOpen: (owner: Relay) => boolean;
      readonly noteInbox: (envelope: NonNullable<RenderInboundResult["envelope"]>) => void;
      readonly owner: Relay;
      readonly held: DeliveryClaim;
      readonly session: string;
      readonly rendered: RenderInboundResult;
      readonly envelope: RenderInboundResult["envelope"];
      readonly accepted: AcceptedUserTurnDelivery | undefined;
      readonly resumedCommand: CommandReceipt | undefined;
      readonly input: PendingDispatchInput | undefined;
      readonly goBack: () => void;
      readonly taken: () => Promise<void>;
      readonly finishCommand: (answer: Promise<boolean>) => void;
    }
):
  | "handled"
  | Promise<void>
  | { readonly commandKey: string | undefined; readonly command: CommandReceipt | undefined } {
  const {
    answeringCommands,
    commandAnswerKey,
    answerCommand,
    commandKind,
    refuseCommand,
    cancelReturnedShell,
    returnPendingCommand,
    runShellCommandTurn,
    resumeShellCommandTurn,
    postDispatchReply,
    recordTake,
    underWay,
    vars,
    relayOpen,
    noteInbox,
    owner,
    held,
    session,
    rendered,
    envelope,
    accepted,
    resumedCommand,
    input,
    goBack,
    taken,
    finishCommand,
  } = scope;
  if (input?.cancellation.signal.aborted) return "handled";
  const direct = rendered.delivery;
  const commandKey =
    (accepted !== undefined || resumedCommand !== undefined) && direct !== undefined
      ? handledAttemptKey(direct.id, direct.attempt)
      : undefined;
  const command =
    commandKey === undefined
      ? undefined
      : (vars.dispatchCommands.get(commandKey) ?? resumedCommand);
  if (commandKey !== undefined && command?.session_id === session && direct !== undefined) {
    if (!relayOpen(owner)) {
      returnPendingCommand(owner, commandKey);
      releaseWaitingHandoff({ owner, held });
      goBack();
      return "handled";
    }
    const answering = answeringCommands.get(commandAnswerKey(command));
    if (answering !== undefined) {
      finishCommand(answering);
      return "handled";
    }
    if (command.state === "spent" || command.state === "answered") {
      releaseWaitingHandoff({ owner, held });
      return taken();
    }
    const pendingKind = command.state === "pending" ? commandKind(command.body) : undefined;
    let reply: string | undefined;
    if (command.state === "shell-started") {
      reply =
        "Pi launched the shell for this command. The original delivery ended before Dispatch confirmed its result. The result is unknown. Pi did not run the command again.";
    } else if (command.state === "shell-launching") {
      reply =
        "Pi could not confirm whether the shell command started. The result is unknown. Pi did not run the command again.";
    } else if (command.state === "shell-too-late") {
      reply = SHELL_COMMAND_LATE_REPLY;
    } else if (command.state === "shell-refused") {
      reply = "The shell command was not run.";
    } else if (command.state === "refuse") {
      reply = MOVED_COMMAND_REFUSAL;
    }
    if (command.state !== "pending" && reply !== undefined) {
      const result = commandReply(reply, command.command_outcome);
      finishCommand(
        answerCommand(
          command,
          async () => {
            await postDispatchReply(direct, result, session);
            if (result.command_outcome === undefined) recordTake(session, direct.id);
          },
          command.state === "refuse" || command.state === "shell-too-late"
        )
      );
      return "handled";
    }
    if (command.state === "pending" && pendingKind === "shell") {
      const shell = shellCommandFrom(command.body);
      if (shell === undefined) throw new Error("a pending shell command has no command text");
      if (envelope !== undefined) noteInbox(envelope);
      const pending = pendingCommandOf({ owner, key: commandKey });
      if (pending === undefined) {
        const answer = refuseCommand(direct, command, "shell-too-late");
        cancelReturnedShell(commandAnswerKey(command));
        finishCommand(answer);
        return "handled";
      }
      if (resumedCommand === undefined) {
        releasePendingCommand({ owner, key: commandKey });
        finishCommand(runShellCommandTurn(direct, owner, command, shell));
      } else {
        pending.answer ??= underWay(session, () =>
          resumeShellCommandTurn(direct, owner, command, shell)
        );
        finishCommand(pending.answer);
      }
      return "handled";
    }
    if (command.state === "pending" && resumedCommand !== undefined) {
      finishCommand(refuseCommand(direct, command, "refuse"));
      return "handled";
    }
  }
  return { commandKey, command };
}

function refusedDispatchDelivery(scope: {
  readonly logger: EnvoyExtensionSetup["logger"];
  readonly publishedInterface: EnvoyExtensionSetup["publishedInterface"];
  readonly rendered: RenderInboundResult;
  readonly claim: RelayDeliveryClaim;
  readonly offWorker: (work: () => Promise<void>) => void;
  readonly refuse: (delivery: DispatchDelivery, error: string) => Promise<void>;
}): boolean {
  const { logger, publishedInterface, rendered, claim, offWorker, refuse } = scope;
  if (rendered.rejectedDelivery !== undefined) {
    logger.warn(
      `envoy: rejecting malformed Dispatch targeted delivery ${rendered.rejectedDelivery.id}`
    );
    const rejected = rendered.rejectedDelivery;
    offWorker(() => refuse(rejected, "Invalid Dispatch targeted delivery frame"));
  } else if (
    rendered.malformedDelivery === true &&
    publishedInterface?.roleClaim.controllerProcess !== true
  ) {
    logger.warn("envoy: dropping malformed Dispatch targeted delivery without a reply address");
    claim.settle();
  } else {
    return false;
  }
  return true;
}

function showLateBtw(
  scope: Pick<PersonTurnsPart, "noteBtw"> &
    Pick<UnwrittenFramesPart, "unwritten"> & {
      readonly vars: EnvoyExtensionState;
      readonly held: DeliveryClaim;
      readonly relayed: ConsumerFrame;
      readonly rendered: RenderInboundResult;
      readonly identity: DedupeIdentity | undefined;
      readonly claim: RelayDeliveryClaim;
      readonly cardSession: () => string;
    }
): void {
  const { noteBtw, unwritten, vars, held, relayed, rendered, identity, claim, cardSession } = scope;
  if (vars.shuttingDown) {
    held.release();
    relayed.nak("shutdown");
    return;
  }
  noteBtw(identity?.event_id);
  unwritten.sendCard(
    cardSession(),
    `${storedText(rendered.content, relayed.storedAt)}\n${LATE_BTW_NOTE}`,
    "inert",
    identity,
    claim,
    rendered.delivery
  );
}

function startBtwSideTurn(
  scope: Pick<DispatchReplyPart, "postDispatchReply"> &
    Pick<MessageTakenPart, "recordTake"> & {
      readonly vars: EnvoyExtensionState;
      readonly logger: EnvoyExtensionSetup["logger"];
      readonly held: DeliveryClaim;
      readonly relayed: ConsumerFrame;
      readonly session: string;
      readonly envelope: RenderInboundResult["envelope"];
      readonly delivery: DispatchDelivery;
      readonly offWorker: (work: () => Promise<void>) => void;
      readonly refuse: (delivery: DispatchDelivery, error: string) => Promise<void>;
      readonly taken: () => Promise<void>;
    }
): void {
  const {
    postDispatchReply,
    recordTake,
    vars,
    logger,
    held,
    relayed,
    session,
    envelope,
    delivery,
    offWorker,
    refuse,
    taken,
  } = scope;
  const answer = sideTurn(vars.activeSessionContext);
  if (answer === undefined) {
    offWorker(() => refuse(delivery, "This OMP host does not support BTW delivery"));
  } else {
    offWorker(async () => {
      try {
        const reply = await answer({ prompt: delivery.body });
        await postDispatchReply(delivery, { body: reply.replyText }, session);
        recordTake(session, delivery.id);
        await taken();
      } catch (error) {
        if (writeStillRunning(error)) {
          logger.warn(`envoy: a BTW's reply ${stillRunningText(error.running.told)} on Dispatch`, {
            eventID: envelope?.event_id,
            key: error.key,
          });
          held.release();
          relayed.done();
          return;
        }
        await refuse(delivery, messageFor(error));
      }
    });
  }
}

function cardPictures(scope: {
  readonly vars: EnvoyExtensionState;
  readonly rendered: RenderInboundResult;
  readonly session: string;
}): ReturnType<typeof withDeliveredPictures> {
  const { vars, rendered, session } = scope;
  return withDeliveredPictures(
    rendered.content,
    rendered.pictures ?? [],
    () => timedDispatchClient(DELIVERY_PICTURES_TIMEOUT_MS, () => session),
    true,
    shownPictures(vars.sessionID)
  );
}

function* askArmingFor(
  scope: Pick<PersonTurnsPart, "isHumanDispatchCard"> & {
    readonly vars: EnvoyExtensionState;
    readonly rendered: RenderInboundResult;
    readonly cardSession: () => string;
    readonly armAskAwarenessForPersonInput: EnvoyExtensionLater["armAskAwarenessForPersonInput"];
  }
): Generator<ReturnType<EnvoyExtensionLater["armAskAwarenessForPersonInput"]>, void, unknown> {
  const { isHumanDispatchCard, vars, rendered, cardSession, armAskAwarenessForPersonInput } = scope;
  if (isHumanDispatchCard(rendered)) {
    let destination = cardSession();
    yield armAskAwarenessForPersonInput(vars.activeSessionContext, destination);
    while (cardSession() !== destination) {
      destination = cardSession();
      yield armAskAwarenessForPersonInput(vars.activeSessionContext, destination);
    }
  }
}

function inputWithdrawn(scope: {
  readonly input: PendingDispatchInput | undefined;
}): boolean | undefined {
  const { input } = scope;
  return input?.cancellation.signal.aborted;
}

function personTurnPictures(scope: {
  readonly relayOpen: (owner: Relay) => boolean;
  readonly owner: Relay;
  readonly turn: AcceptedUserTurn;
  readonly session: string;
  readonly input: PendingDispatchInput | undefined;
}): Promise<Awaited<ReturnType<typeof withDeliveredPictures>> | undefined> | undefined {
  const { relayOpen, owner, turn, session, input } = scope;
  const pictures = relayOpen(owner)
    ? withDeliveredPictures(
        turn.body,
        pictureAddresses(turn.body),
        () => timedDispatchClient(DELIVERY_PICTURES_TIMEOUT_MS, () => session),
        false,
        shownPictures(session)
      )
    : undefined;
  return pictures === undefined
    ? undefined
    : input === undefined
      ? pictures
      : Promise.race([pictures, input.withdrawn]);
}

function handPersonTurn(
  scope: Pick<PersonTurnsPart, "returnPendingCommand" | "markCommand" | "runTypedInput"> &
    Pick<DispatchReplyPart, "postDispatchReply"> &
    Pick<DispatchTurnsAndAsksPart, "notedSessionIDs"> &
    Pick<ShownPicturesPart, "markPicturesShown"> &
    Pick<UnwrittenFramesPart, "unwritten"> & {
      readonly pi: EnvoyExtensionSetup["pi"];
      readonly logger: EnvoyExtensionSetup["logger"];
      readonly vars: EnvoyExtensionState;
      readonly owner: Relay;
      readonly session: string;
      readonly identity: DedupeIdentity | undefined;
      readonly claim: RelayDeliveryClaim;
      readonly accepted: AcceptedUserTurnDelivery;
      readonly turn: AcceptedUserTurn;
      readonly input: PendingDispatchInput | undefined;
      readonly commandKey: string | undefined;
      readonly command: CommandReceipt | undefined;
      readonly delivery: Awaited<ReturnType<typeof withDeliveredPictures>> | undefined;
      readonly returnSend: (() => void) | undefined;
      readonly open: boolean;
      readonly sendUserInput: EnvoyExtensionSetup["pi"]["sendUserInput"];
      readonly goBack: () => void;
      readonly offWorker: (work: () => Promise<void>) => void;
      readonly taken: () => Promise<void>;
    }
): void {
  const {
    returnPendingCommand,
    markCommand,
    runTypedInput,
    postDispatchReply,
    notedSessionIDs,
    markPicturesShown,
    unwritten,
    pi,
    logger,
    vars,
    owner,
    session,
    identity,
    claim,
    accepted,
    turn,
    input,
    commandKey,
    command,
    delivery,
    returnSend,
    open,
    sendUserInput,
    goBack,
    offWorker,
    taken,
  } = scope;
  if (delivery === undefined || !open) {
    if (commandKey !== undefined) returnPendingCommand(owner, commandKey);
    returnSend?.();
    goBack();
    return;
  }
  if (commandKey !== undefined && command?.state === "pending") {
    releasePendingCommand({ owner, key: commandKey });
    markCommand(command, "spent");
  }
  if (input !== undefined) input.state = "handed";
  if (sendUserInput === undefined) {
    const refusal = typedInputAnswer(turn, { hostVersion: VERSION });
    if (refusal !== undefined) {
      offWorker(async () => {
        await postDispatchReply(accepted.delivery, refusal, session);
        await taken();
      });
      return;
    }
    const injectionSessionID = vars.sessionID;
    noteInjectedUserTurn(injectionSessionID, turn.body, turn.messageId);
    notedSessionIDs.add(injectionSessionID);
    void Promise.resolve(
      pi.sendUserMessage(delivery.content, {
        ...(turn.mode === "aside" && { deliverAs: "aside" as const }),
      })
    ).catch((error: unknown) =>
      logger.warn(`envoy: Oh My Pi dropped the message ${turn.messageId} before its turn began`, {
        error: messageFor(error),
      })
    );
    markPicturesShown(shownPictures(injectionSessionID), delivery.shown);
    unwritten.awaitTurn(turn.messageId, {
      sessionID: injectionSessionID,
      identity,
      claim,
      via: "text",
    });
  } else {
    unwritten.awaitTurn(turn.messageId, {
      sessionID: vars.sessionID,
      identity,
      claim,
      via: "typed",
    });
    runTypedInput(
      sendUserInput,
      accepted.delivery,
      session,
      turn,
      delivery.content,
      delivery.shown,
      input
    );
  }
}

function btwEventSeen(
  scope: Pick<PersonTurnsPart, "btwEvents"> & { readonly eventID: string }
): boolean {
  const { btwEvents, eventID } = scope;
  return btwEvents.has(eventID);
}

function installDelivery(
  scope: EnvoyExtensionSetup &
    EnvoyClientPart &
    DispatchTurnsAndAsksPart &
    ShownPicturesPart &
    InboundDialPart &
    DispatchReplyPart &
    CardsPart &
    MessageTakenPart &
    UnwrittenFramesPart &
    PersonTurnsPart &
    ControllerRequestsPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    notify,
    publishedInterface,
    inbound,
    active,
    delivered,
    recordOwner,
    inbox,
    acceptingDispatchAttempts,
    notedSessionIDs,
    markPicturesShown,
    ensureConnection,
    underWay,
    postDispatchReply,
    postAnswer,
    cardNotShown,
    recordTake,
    unwritten,
    sendNotice,
    showReplayCard,
    btwEvents,
    noteBtw,
    answeringCommands,
    commandAnswerKey,
    answerCommand,
    refuseCommand,
    returnedShells,
    pendingShellTimeLeft,
    cancelReturnedShell,
    returnPendingCommand,
    resumeShellCommandTurn,
    runShellCommandTurn,
    runTypedInput,
    isHumanDispatchCard,
    commandKind,
    markCommand,
    movedBtwFile,
    readMovedBtw,
    rememberMovedBtw,
    replyToMovedBtw,
    settleMovedBtw,
    acceptForHandoff,
    checkControllerRequest,
  } = scope;
  const hostSessionID: EnvoyExtensionLater["hostSessionID"] = (...args) =>
    later.hostSessionID(...args);
  const sessionOpen: EnvoyExtensionLater["sessionOpen"] = (...args) => later.sessionOpen(...args);
  const registerSession: EnvoyExtensionLater["registerSession"] = (...args) =>
    later.registerSession(...args);
  const inTopicTurns: EnvoyExtensionLater["inTopicTurns"] = (...args) =>
    later.inTopicTurns(...args);
  const armAskAwarenessForPersonInput: EnvoyExtensionLater["armAskAwarenessForPersonInput"] = (
    ...args
  ) => later.armAskAwarenessForPersonInput(...args);
  const narrowSavedOpening: EnvoyExtensionLater["narrowSavedOpening"] = (...args) =>
    later.narrowSavedOpening(...args);
  const refuseOpeningSubjects: EnvoyExtensionLater["refuseOpeningSubjects"] = (...args) =>
    later.refuseOpeningSubjects(...args);
  const heldRoleSubjects: EnvoyExtensionLater["heldRoleSubjects"] = (...args) =>
    later.heldRoleSubjects(...args);
  const openingWants: EnvoyExtensionLater["openingWants"] = (...args) =>
    later.openingWants(...args);
  const createRelayDeliveryClaim = (
    owner: Relay,
    relayed: ConsumerFrame,
    held: DeliveryClaim
  ): RelayDeliveryClaim => {
    let handing = false;
    let releasedWhileHanding = false;
    let finished = false;
    const releaseReservation = (): void => {
      owner.pendingInputs.delete(held);
    };
    return {
      releaseReservation,
      settle: () => {
        releaseReservation();
        if (finished) return;
        finished = true;
        held.settle();
        relayed.done();
        owner.delivery.persist();
      },
      release: () => {
        releaseReservation();
        if (finished) return;
        finished = true;
        held.release();
        if (handing) releasedWhileHanding = true;
        else relayed.nak("claim_release");
      },
      handoff: async (work) => {
        handing = true;
        try {
          await work();
        } catch (error) {
          releasedWhileHanding = false;
          throw error;
        } finally {
          handing = false;
          if (releasedWhileHanding) relayed.nak("claim_release");
        }
      },
    };
  };

  const renderFrame = (raw: string, session: string, subject: string, wholeBody?: WholeBody) =>
    renderInbound(raw, session, subject, wholeBody, {
      skipNothing: publishedInterface?.roleClaim.controllerProcess === true,
    });

  const deliver = async (owner: Relay, relayed: ConsumerFrame): Promise<void> => {
    const session = owner.sessionID;
    const subject = relayed.subject;
    const raw = relayed.data;
    let rendered = renderFrame(raw, session, subject);
    const dedupeIdentity = ClaimIdentitySchema.safeParse(rendered.envelope);
    const identity = dedupeIdentity.success ? dedupeIdentity.data : undefined;
    const { btw, btwFile } = movedBtwFor({ movedBtwFile, rendered, identity, relayed, session });
    const movedBtw = movedBtwReceiptStep({
      readMovedBtw,
      replyToMovedBtw,
      settleMovedBtw,
      logger,
      owner,
      relayed,
      session,
      btw,
      btwFile,
    });
    if (movedBtw !== undefined) return movedBtw.result;
    const held = rendered.skip ? undefined : delivered.claim(identity);
    const claim = held === undefined ? undefined : createRelayDeliveryClaim(owner, relayed, held);
    const repeat =
      held !== undefined && identity !== undefined && ledger?.delivered(identity) === true;
    const returnBtw = movedBtwReturn({
      rememberMovedBtw,
      replyToMovedBtw,
      settleMovedBtw,
      relayOpen,
      owner,
      relayed,
      session,
      held,
      repeat,
      btw,
      btwFile,
    });
    if (held !== undefined) owner.waitingHandoffs.set(held, returnBtw);
    try {
      const checking = controllerRequestCheck({
        checkControllerRequest,
        publishedInterface,
        owner,
        relayed,
        held,
        repeat,
        rendered,
      });
      if (checking !== undefined) {
        const checked = await checking;
        if (checked === undefined) return;
        rendered = renderFrame(raw, session, subject, checked);
      }
      const turnSteps = acceptPersonTurn({
        acceptingDispatchAttempts,
        underWay,
        postDispatchReply,
        commandAnswerKey,
        returnedShells,
        pendingShellTimeLeft,
        cancelReturnedShell,
        commandKind,
        acceptForHandoff,
        vars,
        relayOpen,
        closedRelayRefusal,
        owner,
        relayed,
        rendered,
        identity,
        session,
        held,
        claim,
        repeat,
      });
      let step = turnSteps.next();
      while (step.done !== true) {
        let sent: unknown;
        try {
          sent = await step.value;
        } catch (error) {
          step = turnSteps.throw(error);
          continue;
        }
        step = turnSteps.next(sent);
      }
      if (step.value === undefined) return;
      const { outcome, acceptance, resumedCommand } = step.value;
      const handoff = owner.handoff.then(async () => {
        await acceptance;
        if (returnBtw?.() === true) return;
        if (outcome.withdrawnPost !== undefined && held !== undefined && claim !== undefined) {
          owner.waitingHandoffs.delete(held);
          await unwritten.withdrawUnhanded(outcome.withdrawnPost, {
            sessionID: session,
            identity,
            claim,
          });
          return;
        }
        if (
          rendered.delivery === undefined &&
          rendered.envelope?.source === "dispatch" &&
          relayOpen(owner)
        ) {
          await closeRemovedSubscriptions(relayed);
        }
        if (outcome.accepted === undefined && resumedCommand === undefined && !relayOpen(owner)) {
          if (held !== undefined) {
            owner.waitingHandoffs.delete(held);
            held.release();
          }
          relayed.nak(closedRelayRefusal());
          if (!vars.shuttingDown && held !== undefined && rendered.delivery !== undefined) {
            cardNotShown(session, identity);
          }
          return;
        }
        if (held === undefined || claim === undefined) {
          relayed.done();
          return;
        }
        if (
          outcome.accepted === undefined &&
          resumedCommand === undefined &&
          returnBtw === undefined
        )
          owner.waitingHandoffs.delete(held);
        if (repeat) {
          held.settle();
          relayed.done();
          owner.delivery.persist();
          return;
        }
        return handDelivery(
          owner,
          relayed,
          rendered,
          identity,
          held,
          claim,
          outcome.accepted,
          resumedCommand,
          returnBtw,
          outcome.input
        );
      });
      owner.handoff = handoff.catch(() => undefined);
      relayed.release();
      await handoff;
    } catch (error) {
      if (held !== undefined) {
        owner.waitingHandoffs.delete(held);
        claim?.releaseReservation();
        held.release();
      }
      logger.warn(`envoy: failed to deliver envelope ${rendered.envelope?.event_id ?? "unknown"}`, {
        error: messageFor(error),
      });
      throw error;
    }
  };

  const handDelivery = async (
    owner: Relay,
    relayed: ConsumerFrame,
    initial: RenderInboundResult,
    identity: DedupeIdentity | undefined,
    held: DeliveryClaim,
    claim: RelayDeliveryClaim,
    accepted: AcceptedUserTurnDelivery | undefined,
    resumedCommand: CommandReceipt | undefined,
    returnBtw: (() => boolean) | undefined,
    input: PendingDispatchInput | undefined
  ): Promise<void> => {
    const session = owner.sessionID;
    let rendered = initial;
    const cardSession = (): string => (rendered.delivery !== undefined ? session : hostSessionID());
    const envelope = rendered.envelope;
    if (rendered.payloadShownAsText !== undefined) {
      logger.warn(
        "envoy: a message's payload is shown as its text; the card could not lay it out",
        {
          event_id: rendered.envelope?.event_id ?? "unknown",
          error: rendered.payloadShownAsText,
        }
      );
    }
    const recordTaken = async (frame: DedupeIdentity): Promise<void> => {
      if (
        ledger === undefined ||
        ((vars.relay === owner || stoppedRelay === owner) &&
          (await ledger.recordDeliveredFor(session, frame)))
      ) {
        return;
      }
      logger.warn("envoy: a delivery was not recorded in the session it was addressed to", {
        addressed: session,
        eventID: frame.event_id,
        open: vars.sessionID,
      });
    };
    const taken = async (): Promise<void> => {
      if (identity !== undefined) await recordTaken(identity);
      claim.settle();
    };
    const goBack = (): void => {
      logger.warn("envoy: a delivery was not taken here; the session it names is closed", {
        addressed: session,
        eventID: envelope?.event_id,
        open: vars.sessionID,
      });
      claim.release();
    };
    const refuse = dispatchRefusalFor({ postDispatchReply: postAnswer, held, relayed, session });
    const offWorker = (work: () => Promise<void>): void => {
      void underWay(session, work).catch((error: unknown) => {
        held.release();
        logger.warn(`envoy: failed to deliver envelope ${envelope?.event_id ?? "unknown"}`, {
          error: messageFor(error),
        });
        relayed.done();
      });
    };
    const finishCommand = commandFinishFor({ logger, owner, held, claim, rendered, taken });
    return claim.handoff(async () => {
      const commandStep = dispatchCommandStep({
        answeringCommands,
        commandAnswerKey,
        answerCommand,
        commandKind,
        refuseCommand,
        cancelReturnedShell,
        returnPendingCommand,
        runShellCommandTurn,
        resumeShellCommandTurn,
        postDispatchReply,
        recordTake,
        underWay,
        vars,
        relayOpen,
        noteInbox,
        owner,
        held,
        session,
        rendered,
        envelope,
        accepted,
        resumedCommand,
        input,
        goBack,
        taken,
        finishCommand,
      });
      if (commandStep === "handled") return;
      if (commandStep instanceof Promise) {
        await commandStep;
        return;
      }
      const { commandKey, command } = commandStep;
      const cut = accepted === undefined ? rendered.cutItem : undefined;
      const wasOpen = sessionOpen(session);
      if (accepted === undefined) {
        rendered = await renderWithWholeBody(
          rendered,
          session,
          (ms) => timedDispatchClient(ms, () => session),
          (whole) => renderFrame(relayed.data, session, relayed.subject, whole)
        );
      }
      if (returnBtw?.() === true) return;
      if (envelope !== undefined && accepted === undefined) {
        noteInbox(envelope);
      }
      if (
        refusedDispatchDelivery({ logger, publishedInterface, rendered, claim, offWorker, refuse })
      )
        return;
      if (rendered.delivery?.mode === "btw" && relayed.late === true) {
        showLateBtw({
          noteBtw,
          unwritten,
          vars,
          held,
          relayed,
          rendered,
          identity,
          claim,
          cardSession,
        });
      } else if (rendered.delivery?.mode === "btw") {
        noteBtw(identity?.event_id);
        if (identity?.event_id !== undefined) {
          await recordTaken({ event_id: identity.event_id });
        }
        if (returnBtw?.() === true) return;
        owner.waitingHandoffs.delete(held);
        const delivery = rendered.delivery;
        startBtwSideTurn({
          postDispatchReply: postAnswer,
          recordTake,
          vars,
          logger,
          held,
          relayed,
          session,
          envelope,
          delivery,
          offWorker,
          refuse,
          taken,
        });
      } else if (
        cut !== undefined &&
        rendered.delivery !== undefined &&
        wasOpen &&
        !sessionOpen(session)
      ) {
        goBack();
      } else {
        if (rendered.malformedDelivery === true) {
          logger.warn(
            "envoy: showing a Legion controller a malformed Dispatch targeted delivery without a reply address"
          );
        }
        if (accepted === undefined) {
          const card = await cardPictures({ vars, rendered, session });
          for (const arming of askArmingFor({
            isHumanDispatchCard,
            vars,
            rendered,
            cardSession,
            armAskAwarenessForPersonInput,
          }))
            await arming;
          if (vars.shuttingDown) {
            held.release();
            relayed.nak("shutdown");
            return;
          }
          const destination = cardSession();
          const outcome = unwritten.sendCard(
            destination,
            card.content,
            rendered.delivery?.mode === "aside" ? "aside" : "card",
            identity,
            claim,
            rendered.delivery
          );
          if (outcome !== "closed") markPicturesShown(shownPictures(destination), card.shown);
        } else {
          const { turn } = accepted;
          if (inputWithdrawn({ input })) return;
          const pictures = personTurnPictures({ relayOpen, owner, turn, session, input });
          const delivery = pictures === undefined ? undefined : await pictures;
          if (inputWithdrawn({ input })) return;
          const returnSend = owner.waitingHandoffs.get(held);
          owner.waitingHandoffs.delete(held);
          const open = relayOpen(owner);
          if (open && envelope !== undefined) noteInbox(envelope);
          const sendUserInput = pi.sendUserInput;
          handPersonTurn({
            returnPendingCommand,
            markCommand,
            runTypedInput,
            postDispatchReply: postAnswer,
            notedSessionIDs,
            markPicturesShown,
            unwritten,
            pi,
            logger,
            vars,
            owner,
            session,
            identity,
            claim,
            accepted,
            turn,
            input,
            commandKey,
            command,
            delivery,
            returnSend,
            open,
            sendUserInput,
            goBack,
            offWorker,
            taken,
          });
        }
      }
    });
  };

  const RESUBSCRIBE_DELAY_MS = Number(process.env.ENVOY_RESUBSCRIBE_DELAY_MS ?? "") || 5_000;

  const followed = new Set<string>();
  const subagentTargets = new Set<SubagentTopicTarget>();
  const directSubagents = new Map<string, DirectSubagent>();
  const parentFollowSince = new Map<string, number>();
  later.parentFollowSince = parentFollowSince;
  const pendingSubagentRemovals = new Set<string>();
  const pendingSubscriptions = new Map<PendingFollow, string[]>();
  const pendingFollows = new Set<PendingFollow>();
  let projectRefusals: ProjectRefusalTransfer | undefined;
  const invalidateRecovery = (owner: string): void => {
    if (vars.recoveringInterests?.owner === owner) {
      vars.recoveringInterests.invalidated = true;
      vars.interestRowCheck = owner;
    }
  };
  const refusalScope = (owner: string): ProjectRefusalTransfer | undefined =>
    projectRefusals?.owner === owner && projectRefusals.visit === later.registrations.visit()
      ? projectRefusals
      : undefined;
  const projectRefused = (owner: string, topic: string): boolean => {
    const scope = refusalScope(owner);
    return (
      scope !== undefined &&
      expandSubscriptionTopics([topic]).some((subject) => scope.subjects.has(subject))
    );
  };
  const replaceProjectRefusals = (scope: ProjectRefusalTransfer | undefined): void => {
    if (projectRefusals !== undefined) invalidateRecovery(projectRefusals.owner);
    projectRefusals = scope;
    if (scope !== undefined) invalidateRecovery(scope.owner);
  };
  const clearProjectRefusals = (owner?: string): void => {
    if (owner === undefined || projectRefusals?.owner === owner) replaceProjectRefusals(undefined);
  };
  later.clearProjectRefusals = clearProjectRefusals;
  const acquireRefusedSubjects = (owner: string, subjects: readonly string[]): void => {
    const scope = refusalScope(owner);
    if (scope === undefined) return;
    let changed = false;
    for (const subject of subjects) changed = scope.subjects.delete(subject) || changed;
    if (changed) invalidateRecovery(owner);
  };
  const consumeProjectRefusals = (
    scope: ProjectRefusalTransfer | undefined,
    handle: TaskHandle,
    host: string,
    failure?: { readonly error: unknown }
  ): void => {
    if (
      scope === undefined ||
      !scope.applied ||
      refusalScope(host) !== scope ||
      !handle.acting() ||
      (failure !== undefined &&
        !(failure.error instanceof EnvoyApiError && !failure.error.notSent) &&
        !(failure.error instanceof EnvoyUnansweredError))
    )
      return;
    clearProjectRefusals(host);
  };
  const childRemovalsOnWire = new Map<string, Promise<void>>();
  const childTopicHeld = (topic: string): boolean => {
    const interest = legacyTwin(topic) ?? topic;
    if (directSubagents.has(interest)) return true;
    for (const target of subagentTargets) {
      for (const candidate of target.topics.keys()) {
        if ((legacyTwin(candidate) ?? candidate) === interest) return true;
      }
    }
    return false;
  };
  const parentTopicHeld = (topic: string, topics: Iterable<string> = followed): boolean => {
    if (topics === followed && followed.has(topic)) return true;
    const interest = legacyTwin(topic) ?? topic;
    for (const candidate of topics) {
      if ((legacyTwin(candidate) ?? candidate) === interest) return true;
    }
    return false;
  };
  function* registrationFollows(): Iterable<string> {
    yield* followed;
    for (const target of subagentTargets) {
      if (target.open()) yield* target.topics.keys();
    }
  }
  const clearSubagentTopics = (): void => {
    for (const target of subagentTargets) target.topics.clear();
    subagentTargets.clear();
    directSubagents.clear();
    vars.stopDirectRosterWatch?.();
    vars.stopDirectRosterWatch = undefined;
    pendingSubagentRemovals.clear();
  };
  later.clearSubagentTopics = clearSubagentTopics;
  const shortRegistryKeysFor = (id: string) =>
    vars.shortRegistry?.sessionID === id ? vars.shortRegistry.keys : undefined;

  const followNew = (topic: string): string[] => {
    const added: string[] = [];
    for (const subject of expandSubscriptionTopics([topic])) {
      if (followed.has(subject)) continue;
      followed.add(subject);
      if (vars.hasRelayedSubagentTopics) parentFollowSince.set(subject, Date.now());
      added.push(subject);
    }
    return added;
  };
  const follow = (topic: string): boolean => followNew(topic).length > 0;
  const dropFollow = (subject: string): boolean => {
    parentFollowSince.delete(subject);
    return followed.delete(subject);
  };
  const owe = (owner: string, subjects: readonly string[]): void => {
    if (subjects.length === 0) return;
    const owed = owedFollows.get(owner) ?? new Set<string>();
    const cancelled = leftRecords.get(owner)?.cancelled;
    for (const subject of subjects) {
      owed.add(subject);
      cancelled?.delete(subject);
    }
    owedFollows.set(owner, owed);
  };
  const acceptedFollows = (owner: string): Set<string> => {
    const accepted = new Set(owedFollows.get(owner));
    const cancelled = leftRecords.get(owner)?.cancelled;
    for (const pending of pendingFollows) {
      if (pending.owner === owner) {
        for (const subject of pending.accepted) {
          if (!cancelled?.has(subject)) accepted.add(subject);
        }
      }
    }
    return accepted;
  };
  const settleFollows = (
    pending: PendingFollow,
    subjects: Iterable<string>,
    accepted: boolean
  ): boolean => {
    const settled: string[] = [];
    for (const subject of subjects) {
      const followedHere = pending.subjects.delete(subject);
      const alreadyFollowed = pending.already.delete(subject);
      const claimed = pending.claimed.delete(subject);
      if (accepted) {
        if (claimed || followedHere || alreadyFollowed) settled.push(subject);
      } else {
        const credited = pending.accepted.delete(subject);
        if (claimed || followedHere || alreadyFollowed || credited) settled.push(subject);
      }
    }
    if (accepted) {
      if (pendingSubscriptions.has(pending)) {
        for (const subject of settled) {
          pending.accepted.add(subject);
        }
      } else {
        owe(pending.owner, settled);
      }
    }
    if (
      pending.subjects.size === 0 &&
      pending.claimed.size === 0 &&
      pending.already.size === 0 &&
      pending.accepted.size === 0
    )
      pendingFollows.delete(pending);
    if (settled.length > 0) invalidateRecovery(pending.owner);
    return settled.length > 0;
  };
  const disown = (owner: string, subjects: readonly string[]): string[] => {
    let saved = leftRecords.get(owner);
    const recorded = owner === vars.sessionID ? ledger?.state().topics : undefined;
    const owed = owedFollows.get(owner);
    const operations = [...pendingFollows].filter((pending) => pending.owner === owner);
    const owned = subjects.filter(
      (subject) =>
        recorded?.includes(subject) ||
        saved?.local.has(subject) ||
        saved?.own.has(subject) ||
        owed?.has(subject) ||
        saved?.cancelled.has(subject) ||
        operations.some(
          (pending) =>
            pending.subjects.has(subject) ||
            pending.claimed.has(subject) ||
            pending.already.has(subject) ||
            pending.accepted.has(subject)
        )
    );
    if (owned.length > 0 && saved === undefined) {
      saved = sessionRecord(owner);
    }
    for (const subject of owned) {
      saved?.local.delete(subject);
      saved?.own.delete(subject);
      saved?.cancelled.add(subject);
    }
    for (const subject of subjects) owed?.delete(subject);
    if (owed?.size === 0) owedFollows.delete(owner);
    if (owned.length > 0) invalidateRecovery(owner);
    for (const pending of operations) settleFollows(pending, subjects, false);
    return owned;
  };
  const settlePendingFollows = (
    represented: readonly PendingFollow[],
    carried: readonly string[],
    accepted: boolean
  ): void => {
    let ended = false;
    for (const pending of represented) {
      if (pendingFollows.has(pending) && settleFollows(pending, carried, accepted)) ended = true;
    }
    if (!ended || !accepted) return;
    ledgerFollowedChanged().catch((error: unknown) => {
      logger.warn(
        "envoy: the topics a registration of this visit carried stay out of the ledger until it is written next",
        { error: messageFor(error) }
      );
    });
  };
  const undoPendingFollows = (): void => {
    const notices = new Set(later.registrationState.pluginRoleSubjects());
    for (const pending of pendingFollows) {
      for (const subject of [...pending.subjects, ...pending.claimed]) {
        if (notices.has(subject) || openingWants(pending.owner, subject)) {
          if (openingWants(pending.owner, subject)) later.roleTopicFollows.releaseOwn(subject);
        } else {
          dropFollow(subject);
        }
      }
      pending.subjects.clear();
      pending.claimed.clear();
      pending.already.clear();
      if (pending.accepted.size === 0) pendingFollows.delete(pending);
    }
  };
  later.undoPendingFollows = undoPendingFollows;

  const unfollow = (topic: string): boolean => {
    let dropped = false;
    for (const subject of expandSubscriptionTopics([topic])) {
      if (dropFollow(subject)) dropped = true;
    }
    return dropped;
  };

  const SUBSCRIBE_FLUSH_TIMEOUT_MS =
    Number(process.env.ENVOY_SUBSCRIBE_FLUSH_TIMEOUT_MS ?? "") || 10_000;

  const PASS_AFTER_DIAL_MS =
    SUBSCRIBE_FLUSH_TIMEOUT_MS +
    LISTENER_CALL_ATTEMPTS * LISTENER_CALL_TIMEOUT_MS +
    (LISTENER_CALL_ATTEMPTS - 1) * LISTENER_CALL_RETRY_DELAY_MS;
  later.PASS_AFTER_DIAL_MS = PASS_AFTER_DIAL_MS;

  const unanswered = new Set<SessionInbound>();
  later.unanswered = unanswered;

  const within = async <T>(promise: Promise<T>, ms: number, what: string): Promise<T> => {
    const expired = Promise.withResolvers<never>();
    const timer = setTimeout(
      () => expired.reject(new LoggableError(`${what} timed out after ${ms} ms`)),
      ms
    );
    try {
      return await Promise.race([promise, expired.promise]);
    } finally {
      clearTimeout(timer);
    }
  };

  const BACKGROUND_CONFIRM_CAP_MS = 10 * 60_000;

  const confirmSubscribed = async (connection: SessionInbound, what: string): Promise<void> => {
    if (unanswered.has(connection)) return;
    try {
      await within(connection.flush(), SUBSCRIBE_FLUSH_TIMEOUT_MS, `confirming ${what}`);
    } catch (error) {
      if (vars.shuttingDown || connection.isClosed()) throw error;
      unanswered.add(connection);
      void confirmInBackground(connection, what);
    }
  };

  const confirmInBackground = async (connection: SessionInbound, what: string): Promise<void> => {
    const until = Date.now() + BACKGROUND_CONFIRM_CAP_MS;
    try {
      while (!vars.shuttingDown && !connection.isClosed() && Date.now() < until) {
        await new Promise((resolve) => setTimeout(resolve, RESUBSCRIBE_DELAY_MS));
        if (vars.shuttingDown || connection.isClosed()) return;
        try {
          await within(connection.flush(), SUBSCRIBE_FLUSH_TIMEOUT_MS, `confirming ${what}`);
          return;
        } catch {}
      }
    } finally {
      unanswered.delete(connection);
    }
  };

  const noteInbox = (envelope: NonNullable<RenderInboundResult["envelope"]>): void => {
    inbox.unshift({
      event_id: envelope.event_id ?? "unknown",
      at: inboundTimestamp(envelope.issued_at),
      from: senderLabel(envelope),
      summary: envelope.payload_summary ?? "unknown",
    });
    if (inbox.length > 50) inbox.pop();
  };

  const followedSubjects = (): string[] => {
    if (vars.sessionID === "") return [];
    const own = new Set([
      ...(ledger?.state().topics ?? []),
      ...(owedFollows.get(vars.sessionID) ?? []),
    ]);
    const cancelled = leftRecords.get(vars.sessionID)?.cancelled;
    const openingHere = later.roleTopicFollows.role()?.sessionID === vars.sessionID;
    const noticesHere =
      later.registrationState.holdSessionID() === vars.sessionID
        ? later.registrationState.pluginRoleSubjects()
        : undefined;
    return replayFollowedSubjects(
      legacyAgentSubject(vars.sessionID),
      [...own].filter((subject) => !cancelled?.has(subject)),
      (subject) =>
        noticesHere?.includes(subject) === true ||
        (openingHere && later.roleTopicFollows.roleOnly(subject))
    );
  };

  const closeRemovedSubscriptions = async (frame: ConsumerFrame): Promise<void> => {
    const id = vars.sessionID;
    const cancelled: string[] = [];
    const closed = await closeReplayedRemoval(frame, {
      sessionID: vars.sessionID,
      relay:
        vars.relay?.sessionID === vars.sessionID
          ? {
              followedBefore: (topic, storedAtMs) => {
                const since = parentFollowSince.get(topic);
                return since === undefined
                  ? (vars.relay?.delivery.followedBefore(topic, storedAtMs) ?? false)
                  : storedAtMs >= since - FOLLOW_CLOCK_ALLOWANCE_MS;
              },
            }
          : undefined,
      close: (topic) => {
        const expanded = expandSubscriptionTopics([topic]);
        refuseOpeningSubjects(id, expanded);
        narrowSavedOpening(id, expanded);
        disown(id, expanded);
        cancelled.push(...expanded);
        return unfollow(topic);
      },
      unregister: (topics) => {
        const expanded = expandSubscriptionTopics(topics);
        return inTopicTurns(
          expanded,
          async () => {
            if (vars.shuttingDown || !sessionOpen(id)) return;
            const removed = expanded.filter(
              (topic) => !parentTopicHeld(topic) && !childTopicHeld(topic)
            );
            if (removed.length === 0) return;
            invalidateRecovery(id);
            await active?.client
              .unsubscribe({
                sessionID: id,
                topics: removed,
                exactTopics: true,
                shortRegistryKeys: shortRegistryKeysFor(id),
              })
              .then(
                () => {
                  invalidateRecovery(id);
                  return sessionOpen(id) ? ledger?.released(removed) : undefined;
                },
                (error: unknown) =>
                  logger.warn(
                    isBusUnanswered(error)
                      ? busUnansweredRemoval("the topics of a subscription removal")
                      : "envoy: a subscription removal was not taken out of the registry",
                    { topics: removed, error: messageFor(error) }
                  )
              );
          },
          later.sharedInterestTurns
        );
      },
      followedChanged: () => ledgerFollowedChanged(cancelled),
    });
    if (closed.length === 0) {
      if (cancelled.length > 0 && sessionOpen(id)) await ledgerFollowedChanged(cancelled);
      return;
    }
    void Promise.resolve()
      .then(() => registerSession())
      .catch(() => undefined);
  };

  const transcriptSessionID = (): string | undefined => {
    const host = hostSessionID();
    return host !== "" && host === vars.sessionID ? host : undefined;
  };
  later.transcriptSessionID = transcriptSessionID;

  const tellGapNotice = (notice: ConsumerGapNotice): void => {
    logger.warn(`envoy: ${notice.message}`);
    sendNotice(gapNoticeText(notice));
  };

  const ledger: DeliveryLedger | undefined =
    active === undefined || !inbound
      ? undefined
      : createDeliveryLedger({
          host: {
            sessionID: () => (vars.shuttingDown ? undefined : transcriptSessionID()),
            writeSessionID: transcriptSessionID,
            followedSubjects,
            showFailureNotice: async (addressed, notice) => {
              const outcome = showReplayCard(
                addressed,
                envoyNoticeText(failureNoticeFields(notice)),
                notice.envelope,
                btwEventSeen({ btwEvents, eventID: notice.eventId }) ? "inert" : "card"
              );
              if (outcome === "failed") throw new Error("the session it names is closed");
              return outcome;
            },
            failureNoticeFailed: (notice, error) => {
              logger.warn("envoy: a message this session was not shown could not be reported", {
                eventID: notice.eventId,
                error: messageFor(error),
              });
              notify(
                vars.activeSessionContext,
                `envoy: message ${notice.eventId} from ${notice.sender} was not shown, nor was the notice naming it (${messageFor(error)})`,
                "warning"
              );
            },
            log: (message, error) =>
              logger.warn(
                `envoy: ${message}`,
                error === undefined ? undefined : { error: messageFor(error) }
              ),
            write: (change) => {
              for (const entry of change.delivered) pi.appendEntry(REPLAY_DELIVERED_ENTRY, entry);
              if (change.state !== undefined) pi.appendEntry(REPLAY_STATE_ENTRY, change.state);
            },
          },
        });
  later.ledger = ledger;

  const ledgerOpen = (): boolean =>
    !vars.shuttingDown &&
    vars.sessionID !== "" &&
    later.registrationState.inboundOpenVisit() === later.registrations.visit();
  const owedFollows = new Map<string, Set<string>>();
  const confirmOwed = (id: string): void => {
    const owed = owedFollows.get(id);
    const written = newestReplayState(vars.activeSessionContext?.sessionManager.getEntries() ?? []);
    if (written === undefined) return;
    for (const topic of written.topics) owed?.delete(normalizeSubscriptionTopic(topic));
    if (owed?.size === 0) owedFollows.delete(id);
    const cancelled = leftRecords.get(id)?.cancelled;
    if (cancelled !== undefined) {
      for (const subject of cancelled) {
        if (
          !written.topics.includes(subject) &&
          (written.unfollowed?.includes(subject) ||
            reachesPrivateStreamSubject(legacyAgentSubject(id), subject))
        )
          cancelled.delete(subject);
      }
    }
  };
  interface OpeningProof {
    readonly role: string;
    readonly subjects: Set<string>;
    contradicted: boolean;
  }
  const leftRecords = new Map<
    string,
    {
      readonly local: Set<string>;
      readonly own: Set<string>;
      readonly cancelled: Set<string>;
      opening: OpeningProof | undefined;
      readonly cleanup: Set<string>;
    }
  >();
  const sessionRecord = (id: string) => {
    let saved = leftRecords.get(id);
    if (saved === undefined) {
      saved = {
        local: new Set<string>(),
        own: new Set<string>(),
        cancelled: new Set<string>(),
        opening: undefined,
        cleanup: new Set<string>(),
      };
      leftRecords.set(id, saved);
    }
    return saved;
  };
  const roleOnlyIn = (id: string): ((subject: string) => boolean) => {
    const own = id === vars.sessionID ? new Set(ledger?.state().topics) : leftRecords.get(id)?.own;
    const accepted = acceptedFollows(id);
    const cancelled = leftRecords.get(id)?.cancelled;
    return (subject) =>
      cancelled?.has(subject) === true || (!own?.has(subject) && !accepted.has(subject));
  };
  const liveFollowRights = (id: string): ReadonlySet<string> => {
    const visit = later.registrations.visit();
    const saved = leftRecords.get(id);
    const rights = new Set<string>();
    for (const subject of [
      ...(id === vars.sessionID ? (ledger?.state().topics ?? []) : (saved?.own ?? [])),
      ...(owedFollows.get(id) ?? []),
    ]) {
      if (!saved?.cancelled.has(subject)) rights.add(subject);
    }
    for (const pending of pendingFollows) {
      if (pending.owner !== id) continue;
      if (pending.visit === visit) {
        for (const subject of [...pending.subjects, ...pending.claimed, ...pending.already])
          rights.add(subject);
      }
      for (const subject of pending.accepted) {
        if (!saved?.cancelled.has(subject)) rights.add(subject);
      }
    }
    for (const subject of heldRoleSubjects(id)) rights.add(subject);
    return rights;
  };
  const ledgerFollowedChanged = async (
    unfollowed?: readonly string[],
    exactShortKeys?: readonly string[]
  ): Promise<void> => {
    const writing = transcriptSessionID();
    if (ledger === undefined || vars.shuttingDown || writing === undefined) return;
    const pending = new Set([
      ...(unfollowed ?? []),
      ...(leftRecords.get(vars.sessionID)?.cancelled ?? []),
      ...directSubagents.keys(),
    ]);
    for (const target of subagentTargets) {
      for (const topic of target.topics.keys()) {
        if (!followed.has(topic)) pending.add(topic);
      }
    }
    invalidateRecovery(writing);
    await ledger.followedChanged([...pending], exactShortKeys);
    if (writing === transcriptSessionID()) confirmOwed(writing);
    invalidateRecovery(writing);
  };

  let stoppedRelay: Relay | undefined;
  const relayOpen = (owner: Relay): boolean =>
    !vars.shuttingDown && vars.relay === owner && sessionOpen(owner.sessionID);
  later.relayOpen = relayOpen;
  const closedRelayRefusal = (): CloseRefusal => (vars.shuttingDown ? "shutdown" : "switch");
  later.closedRelayRefusal = closedRelayRefusal;

  const deliverRelayed = async (delivery: ConsumerDelivery, frame: ConsumerFrame) => {
    const owner = vars.relay;
    if (owner?.delivery !== delivery || !relayOpen(owner)) {
      frame.nak(closedRelayRefusal());
      return;
    }
    await underWay(owner.sessionID, async () => {
      const subject = legacyTwin(frame.subject) ?? frame.subject;
      const agentPrefix = legacyAgentSubject("");
      if (
        subject.startsWith(agentPrefix) &&
        isTaskSubagentAddress(subject.slice(agentPrefix.length))
      ) {
        const route = directSubagents.get(subject);
        const rendered = renderInbound(frame.data, subject.slice(agentPrefix.length), subject);
        const claimed = ClaimIdentitySchema.safeParse(rendered.envelope);
        const identity = claimed.success ? claimed.data : undefined;
        if (
          route !== undefined &&
          !rendered.skip &&
          rendered.delivery === undefined &&
          rendered.envelope?.source === "agent" &&
          rendered.envelope.role === undefined &&
          (identity === undefined || ledger?.delivered(identity) !== true)
        ) {
          frame.release();
          try {
            if (route.target === undefined && route.agentID !== undefined) {
              const parentSessionFile = vars.activeSessionContext?.sessionManager.getSessionFile();
              if (parentSessionFile !== undefined) {
                await pi.agents?.ensureLive(route.agentID, { parentSessionFile });
                if (route.target === undefined && relayOpen(owner)) {
                  reattachWorkerDirectReplyTarget(route.childID, recordOwner);
                }
              }
            }
            if (!relayOpen(owner)) {
              frame.nak(closedRelayRefusal());
              return;
            }
            const target = route.target;
            if (target === undefined || !target.open()) {
              throw new Error("the task subagent could not take its direct Envoy message");
            }
            await target.deliver(frame, rendered);
            if (identity !== undefined) await ledger?.recordDeliveredFor(owner.sessionID, identity);
          } catch (error) {
            if (frame.delivered === 1) {
              logger.warn("envoy: a task subagent could not take its direct Envoy message", {
                subject,
                error: messageFor(error),
              });
            }
            frame.nak();
            return;
          }
        }
        frame.done();
        owner.delivery.persist();
        return;
      }
      if (vars.hasRelayedSubagentTopics) {
        const forms = topicForms(frame.subject);
        const namedOnly = forms.map(githubNamedOnlyKind).find((kind) => kind !== undefined);
        const sinceLimit = frame.storedAtMs + FOLLOW_CLOCK_ALLOWANCE_MS;
        const reaches = (topic: string): boolean =>
          (namedOnly === undefined || topicNamesGithubKind(topic, namedOnly)) &&
          topicForms(topic).some((pattern) =>
            forms.some((subject) => subjectsOverlap(pattern, subject))
          );
        let forParent = forms.includes(legacyAgentSubject(owner.sessionID));
        if (!forParent) {
          for (const topic of followed) {
            if ((parentFollowSince.get(topic) ?? 0) <= sinceLimit && reaches(topic)) {
              forParent = true;
              break;
            }
          }
        }
        let pending: Promise<void>[] | undefined;
        if (!reachesPrivateStreamSubject("", frame.subject)) {
          for (const target of subagentTargets) {
            if (!target.open()) continue;
            for (const [topic, since] of target.topics) {
              if (since > sinceLimit || !reaches(topic)) continue;
              const writing = target.deliver(frame);
              if (writing !== undefined) {
                pending ??= [];
                pending.push(writing);
              }
              break;
            }
          }
        }
        const childrenSettled = pending === undefined ? undefined : Promise.allSettled(pending);
        if (!forParent) {
          if (childrenSettled !== undefined) {
            frame.release();
            await childrenSettled;
          }
          frame.done();
          owner.delivery.persist();
          return;
        }
        if (childrenSettled !== undefined) {
          try {
            await deliver(owner, {
              ...frame,
              done: () => {
                void childrenSettled.then(() => {
                  frame.done();
                  if (relayOpen(owner)) owner.delivery.persist();
                });
              },
              nak: (refusal) => {
                void childrenSettled.then(() => frame.nak(refusal));
              },
            });
          } catch (error) {
            await childrenSettled;
            throw error;
          }
          return;
        }
      }
      await deliver(owner, frame);
    });
  };
  const createRelay = (id: string, entries: readonly unknown[], ledger: DeliveryLedger): Relay => {
    let persistedFollows = "";
    const delivery: ConsumerDelivery = createConsumerDelivery({
      sessionID: id,
      ledger: {
        liveFailed: ledger.liveFailed,
        delivered: (identity) => {
          if (subagentTargets.size > 0) return false;
          if (!ledger.delivered(identity)) return false;
          return movedBtwDelivered({ readMovedBtw, movedBtwFile, id, identity });
        },
      },
      host: {
        deliver: (frame) => deliverRelayed(delivery, frame),
        gap: tellGapNotice,
        log: (message, error) =>
          logger.warn(
            `envoy: ${message}`,
            error === undefined ? undefined : { error: messageFor(error) }
          ),
      },
      publish: (reply, body) => {
        if (vars.connection === undefined) throw new Error("no NATS connection");
        vars.connection.publish(reply, codec.encode(body));
      },
      persist: (snapshot) => {
        if (vars.relay?.delivery !== delivery || transcriptSessionID() !== id) return false;
        const follows = JSON.stringify(snapshot.follows);
        pi.appendEntry(CONSUMER_STATE_ENTRY, {
          session_id: id,
          ...(snapshot.resume === undefined ? {} : { resume: snapshot.resume }),
          ...(follows === persistedFollows ? {} : { follows: snapshot.follows }),
        });
        persistedFollows = follows;
        return true;
      },
    });
    const restored = consumerSnapshot(entries, id);
    if (restored !== undefined) delivery.restore(restored);
    persistedFollows = JSON.stringify(delivery.snapshot().follows);
    return {
      sessionID: id,
      delivery,
      handoff: Promise.resolve(),
      waitingHandoffs: new Map(),
      pendingCommands: new Map(),
      pendingInputs: new Map(),
      subscription: undefined,
      subagentDirect: undefined,
      missing: undefined,
    };
  };

  const subscribeRelay = async (
    owner: Relay,
    connect: () => Promise<SessionInbound> = ensureConnection
  ): Promise<void> => {
    if (owner.subscription !== undefined) return;
    let connected: SessionInbound;
    try {
      connected = await connect();
    } catch (error) {
      if (vars.relay === owner && !stepWasRefused(error) && !taskWasAbandoned(error)) {
        owner.missing = natsFailureReason(error);
      }
      throw error;
    }
    if (vars.relay !== owner || owner.subscription !== undefined) return;
    const subscription = connected.subscribe(owner.delivery.subject);
    owner.subscription = subscription;
    owner.missing = undefined;
    owner.delivery.beginEpoch();
    void pumpRelay(owner, subscription, connected);
    try {
      await confirmSubscribed(connected, `the relay subscription for ${owner.sessionID}`);
    } catch (error) {
      if (owner.subscription === subscription) {
        owner.subscription = undefined;
        owner.missing = natsFailureReason(error);
      }
      subscription.unsubscribe();
      throw error;
    }
  };

  const openRelay = async (
    context: SessionContext,
    id: string,
    connect: () => Promise<SessionInbound>
  ): Promise<void> => {
    if (ledger === undefined) return;
    if (vars.relay?.sessionID !== id) {
      closeRelay();
      vars.relay = createRelay(id, context.sessionManager.getEntries(), ledger);
    }
    await subscribeRelay(vars.relay, connect);
  };

  const closeRelay = (): void => {
    const owner = vars.relay;
    if (owner === undefined) return;
    vars.relay = undefined;
    if (vars.shuttingDown) stoppedRelay = owner;
    for (const key of owner.pendingCommands.keys()) returnPendingCommand(owner, key);
    for (const [claim, onReturn] of owner.waitingHandoffs) {
      onReturn?.();
      (owner.pendingInputs.get(claim)?.claim ?? claim).release();
    }
    owner.waitingHandoffs.clear();
    for (const input of owner.pendingInputs.values()) input.claim.release();
    owner.delivery.close(closedRelayRefusal());
    const subscription = owner.subscription;
    owner.subscription = undefined;
    subscription?.unsubscribe();
  };

  const pumpRelay = async (
    owner: Relay,
    subscription: InboundSubscription,
    connected: SessionInbound
  ): Promise<void> => {
    let failure: unknown;
    try {
      for await (const message of subscription) {
        owner.delivery.receive(message);
      }
    } catch (error) {
      failure = error;
    }
    if (owner.subscription !== subscription) return;
    owner.subscription = undefined;
    if (failure !== undefined) owner.missing = natsFailureReason(failure);
    else if (connected.isClosed()) {
      owner.missing = RELAY_CONNECTION_CLOSED;
      void connected.closed().then((closedWith) => {
        if (!(closedWith instanceof Error) || vars.relay !== owner) return;
        if (owner.subscription === undefined && owner.missing === RELAY_CONNECTION_CLOSED) {
          owner.missing = natsFailureReason(closedWith);
        }
      });
    }
    if (!vars.shuttingDown && vars.relay === owner) retryRelay(owner, RESUBSCRIBE_DELAY_MS);
  };

  const retryRelay = (owner: Relay, delayMs: number): void => {
    setTimeout(() => {
      if (vars.shuttingDown || vars.relay !== owner || owner.subscription !== undefined) return;
      subscribeRelay(owner).then(
        () =>
          void Promise.resolve()
            .then(() => registerSession())
            .catch(() => undefined),
        () => retryRelay(owner, NATS_RETRY_INTERVAL_MS)
      );
    }, delayMs);
  };

  const renewRelayEpoch = (): void => {
    if (
      vars.shuttingDown ||
      vars.relay?.subscription === undefined ||
      vars.relay.sessionID !== vars.sessionID
    )
      return;
    vars.relay.delivery.beginEpoch();
    void Promise.resolve()
      .then(() => registerSession())
      .catch(() => undefined);
  };
  later.renewRelayEpoch = renewRelayEpoch;

  const takeDeliveryAnswer = (
    registeredSession: string,
    asked: Relay,
    result: SubscribeResult
  ): void => {
    if (vars.sessionID !== registeredSession || vars.relay !== asked) return;
    vars.listenerAdvertisedSubagentDirect ||= result.subagentDirect === true;
    asked.subagentDirect = vars.listenerAdvertisedSubagentDirect;
    asked.delivery.answered(result.delivery);
  };

  return {
    RESUBSCRIBE_DELAY_MS,
    followed,
    subagentTargets,
    directSubagents,
    parentFollowSince,
    pendingSubagentRemovals,
    pendingSubscriptions,
    pendingFollows,
    invalidateRecovery,
    refusalScope,
    projectRefused,
    replaceProjectRefusals,
    clearProjectRefusals,
    acquireRefusedSubjects,
    consumeProjectRefusals,
    childRemovalsOnWire,
    childTopicHeld,
    parentTopicHeld,
    registrationFollows,
    clearSubagentTopics,
    shortRegistryKeysFor,
    followNew,
    follow,
    dropFollow,
    owe,
    acceptedFollows,
    disown,
    settlePendingFollows,
    unfollow,
    unanswered,
    within,
    confirmSubscribed,
    noteInbox,
    ledger,
    ledgerOpen,
    owedFollows,
    leftRecords,
    sessionRecord,
    roleOnlyIn,
    liveFollowRights,
    ledgerFollowedChanged,
    openRelay,
    closeRelay,
    takeDeliveryAnswer,
  };
}

type DeliveryPart = ReturnType<typeof installDelivery>;

function publishOnConnection(scope: {
  readonly vars: EnvoyExtensionState;
  readonly subject: string;
  readonly payload: string;
}): ReturnType<SessionInbound["publish"]> | undefined {
  const { vars, subject, payload } = scope;
  return vars.connection?.publish(subject, codec.encode(payload));
}

function liveViewOff(scope: { readonly vars: EnvoyExtensionState }): boolean {
  const { vars } = scope;
  return vars.connection?.liveView === false;
}

function installAgentStreamPublishers(
  scope: EnvoyExtensionSetup,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const { logger } = scope;
  const agentStreams = new Map<string, AgentStreamPublisher>();
  const restoredAgentStreams = new Map<string, TranscriptBranchPosition>();
  const agentStreamTip = new WeakMap<AgentStreamPublisher, string>();
  const agentStreamUserOrigins = new WeakMap<AgentStreamPublisher, UserTurnOrigins>();
  const agentStreamDispatchFirst = new WeakSet<AgentStreamPublisher>();
  const pruneAgentStreams = (...kept: string[]): void => {
    for (const [session, ring] of agentStreams) {
      if (kept.includes(session) || ring.watched) continue;
      agentStreams.delete(session);
      restoredAgentStreams.delete(session);
    }
  };
  const agentStreamOf = (session: string): AgentStreamPublisher => {
    let ring = agentStreams.get(session);
    if (ring === undefined) {
      pruneAgentStreams(vars.agentStreamControlSession);
      ring = new AgentStreamPublisher({
        now: () => Date.now(),
        journalOrder: true,
        publish: (subject, payload) => publishOnConnection({ vars, subject, payload }),
        failed: (error) =>
          logger.warn("envoy: the agent stream could not order the whole transcript", {
            error: messageFor(error),
            sessionID: session,
          }),
      });
      agentStreamUserOrigins.set(ring, new UserTurnOrigins());
      agentStreams.set(session, ring);
    }
    return ring;
  };
  later.agentStreamOf = agentStreamOf;
  return {
    agentStreams,
    restoredAgentStreams,
    agentStreamTip,
    agentStreamUserOrigins,
    agentStreamDispatchFirst,
    pruneAgentStreams,
    agentStreamOf,
  };
}

type AgentStreamPublishersPart = ReturnType<typeof installAgentStreamPublishers>;

function installManagedStreamSession(scope: LegionManagedPart, vars: EnvoyExtensionState) {
  const { legionManaged } = scope;
  const managedStreamSession = (session: string, readBranch: () => readonly unknown[]): boolean =>
    session === vars.sessionID
      ? legionManaged(session)
      : legionRoleClaimBridge().managedSessions.has(session) ||
        readBranch().some(isLegionManagedEntry);

  return { managedStreamSession };
}

type ManagedStreamSessionPart = ReturnType<typeof installManagedStreamSession>;

function noteSubagentWrite(scope: {
  readonly vars: EnvoyExtensionState;
  readonly subagentWrites: EnvoyExtensionLater["subagentWrites"];
  readonly host: string;
  readonly message: unknown;
}): void {
  const { vars, subagentWrites, host, message } = scope;
  if (
    vars.subagentID === host &&
    typeof message === "object" &&
    message !== null &&
    "role" in message &&
    message.role === "custom" &&
    "customType" in message &&
    message.customType === "envoy-message" &&
    "details" in message &&
    typeof message.details === "object" &&
    message.details !== null &&
    "subagentDelivery" in message.details &&
    typeof message.details.subagentDelivery === "string"
  ) {
    subagentWrites.get(message.details.subagentDelivery)?.written();
  }
}

function pendingInputsIn(scope: {
  readonly owner: Relay | undefined;
}): Iterable<[DeliveryClaim, PendingDispatchInput]> {
  const { owner } = scope;
  return owner?.pendingInputs ?? [];
}

function pendingCommandIn(scope: {
  readonly owner: Relay | undefined;
  readonly key: string;
}): PendingCommandHandoff | undefined {
  const { owner, key } = scope;
  return owner?.pendingCommands.get(key);
}

function relayFor(scope: {
  readonly vars: EnvoyExtensionState;
  readonly session: string;
}): Relay | undefined {
  const { vars, session } = scope;
  return vars.relay?.sessionID === session ? vars.relay : undefined;
}

function dropWaitingHandoff(scope: {
  readonly owner: Relay | undefined;
  readonly held: DeliveryClaim;
}): void {
  const { owner, held } = scope;
  owner?.waitingHandoffs.delete(held);
}

function dropPendingCommand(scope: {
  readonly owner: Relay | undefined;
  readonly key: string;
}): void {
  const { owner, key } = scope;
  owner?.pendingCommands.delete(key);
}

function natsConnectionReplaced(scope: {
  readonly vars: EnvoyExtensionState;
  readonly transport: SessionInbound;
}): boolean {
  const { vars, transport } = scope;
  return vars.connection !== transport;
}

function installAgentStream(
  scope: EnvoyExtensionSetup &
    LegionManagedPart &
    ShownPicturesPart &
    InboundDialPart &
    DispatchReplyPart &
    CardsPart &
    MessageTakenPart &
    UnwrittenFramesPart &
    PersonTurnsPart &
    DeliveryPart &
    AgentStreamPublishersPart &
    ManagedStreamSessionPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    legionManaged,
    markPicturesShown,
    ensureConnection,
    typedPictures,
    cardWake,
    cardAges,
    recordTake,
    unwritten,
    markCommand,
    RESUBSCRIBE_DELAY_MS,
    confirmSubscribed,
    agentStreams,
    restoredAgentStreams,
    agentStreamTip,
    agentStreamUserOrigins,
    agentStreamDispatchFirst,
    pruneAgentStreams,
    agentStreamOf,
    managedStreamSession,
  } = scope;
  const hostSessionID: EnvoyExtensionLater["hostSessionID"] = (...args) =>
    later.hostSessionID(...args);
  const sessionOpen: EnvoyExtensionLater["sessionOpen"] = (...args) => later.sessionOpen(...args);
  const matchStreamTurn = (session: string, message: unknown, daemonRpc: boolean) => {
    const tag = storedTag(message);
    if (tag === CONTROLLER_START_TAG) return undefined;
    if (daemonRpc && tag === undefined && nativeUserTurn(message)) return undefined;
    return matchInjectedUserTurn(session, message);
  };
  later.matchStreamTurn = matchStreamTurn;

  const recordedDispatchTurn = (handled: ReadonlySet<string>, message: unknown) => {
    const tag = storedTag(message);
    return tag !== undefined && tag !== CONTROLLER_START_TAG && handled.has(tag) ? tag : undefined;
  };

  const writeUserTurnOrigin = (
    context: SessionContext,
    session: string,
    data: UserTurnOriginRecord
  ): void => {
    if (vars.shuttingDown || context.sessionManager.getSessionId() !== session) return;
    try {
      pi.appendEntry(USER_TURN_ORIGIN_ENTRY, data);
    } catch (error) {
      logger.warn("envoy: could not record the user turn origin", {
        error: messageFor(error),
        sessionID: session,
      });
    }
  };

  const legionTurnOrigin = (
    stream: AgentStreamPublisher,
    context: SessionContext,
    session: string,
    entry: unknown,
    turn: NativeUserTurn,
    daemonRpc: boolean,
    dispatch: boolean
  ): LegionTurnOrigin | undefined => {
    const origin = agentStreamUserOrigins
      .get(stream)
      ?.originOf(entry, turn, (data) => writeUserTurnOrigin(context, session, data), dispatch);
    if (origin === "legion-controller" || origin === "legion-daemon") return origin;
    return origin === undefined && daemonRpc ? "legion-daemon" : undefined;
  };

  const streamTurnOrigins = (
    stream: AgentStreamPublisher,
    branch: readonly unknown[],
    context: SessionContext,
    session: string,
    dispatchIdOf: (message: unknown) => string | undefined
  ): ((entry: unknown) => LegionTurnOrigin | undefined) => {
    const daemonRpc = context.mode === "rpc" && managedStreamSession(session, () => branch);
    return (entry) => {
      const turn = journalUserTurn(entry);
      if (turn === undefined) return undefined;
      return legionTurnOrigin(
        stream,
        context,
        session,
        entry,
        turn,
        daemonRpc,
        dispatchIdOf(turn) !== undefined
      );
    };
  };

  const projectStreamBranch = (
    stream: AgentStreamPublisher,
    branch: readonly unknown[],
    live: readonly unknown[],
    context: SessionContext,
    session: string,
    dispatchIdOf: (message: unknown) => string | undefined
  ): unknown[] => {
    const { hasDispatchFirst, messages } = transcriptMessages(
      branch,
      live,
      streamTurnOrigins(stream, branch, context, session, dispatchIdOf)
    );
    if (hasDispatchFirst) agentStreamDispatchFirst.add(stream);
    else agentStreamDispatchFirst.delete(stream);
    return messages;
  };
  const restoreAgentStream = (
    session: string,
    context: SessionContext,
    { branch, kind, position }: TranscriptBranchRebuild,
    known?: { readonly live: readonly unknown[]; readonly entries: readonly unknown[] }
  ): void => {
    const manager = context.sessionManager;
    const replace = kind !== "initial";
    const { historyStart, resetId } = position;
    const ring = agentStreamOf(session);
    const subject = agentStreamFramesSubject(session);
    if (replace) {
      ring.resetConversation();
      ring.replaceConversation(subject, undefined, undefined, false);
    }
    const entries = known?.entries ?? manager.getEntries();
    agentStreamUserOrigins
      .get(ring)
      ?.restore(entries, context.mode === "tui" && legionManaged(session));
    const handled = handledMessages(entries);
    const dispatchIdOf = (message: unknown) => recordedDispatchTurn(handled, message);
    const live = known?.live ?? liveContext(branch);
    const liveStart = Math.max(historyStart, branch.length - live.length);
    let whole: (() => Iterable<unknown> | undefined) | undefined;
    if (manager.getBranch !== undefined) {
      let conversationId: string;
      if (kind === "navigation") {
        const id = crypto.randomUUID();
        pi.appendEntry(AGENT_STREAM_BRANCH_ENTRY, { id });
        conversationId = `branch:${id}`;
        position.leaf =
          manager.getLeafId === undefined
            ? transcriptBranchLeaf(manager.getBranch())
            : manager.getLeafId();
      } else {
        conversationId =
          transcriptBranchId(branch, historyStart) ?? resetId ?? `session:${session}`;
      }
      ring.setConversation(subject, conversationId, replace);
      const hasEarlier = transcriptMayHaveHistory(branch, historyStart, liveStart);
      const projection = keptBranchProjection((hasDispatchFirst) => {
        if (hasDispatchFirst) agentStreamDispatchFirst.add(ring);
        else agentStreamDispatchFirst.delete(ring);
      });
      const readActive = <T>(
        project: (
          active: readonly unknown[],
          start: number,
          origins: (entry: unknown) => LegionTurnOrigin | undefined
        ) => T
      ): T | undefined => {
        const current = vars.activeSessionContext?.sessionManager;
        if (!sessionOpen(session) || current?.getBranch === undefined) return undefined;
        const active = current.getBranch();
        const start = transcriptHistoryStart(active);
        let activeHandled: ReadonlySet<string> | undefined;
        const dispatchIdOf = (message: unknown) => {
          activeHandled ??= handledMessages(current.getEntries());
          return recordedDispatchTurn(activeHandled, message);
        };
        return project(
          active,
          start,
          streamTurnOrigins(ring, active, context, session, dispatchIdOf)
        );
      };
      if (hasEarlier) whole = () => readActive(projection.read);
      ring.attachHistory(
        session,
        {
          read: () => {
            const messages = readActive(projection.messages);
            if (messages === undefined) return undefined;
            let handledOnBranch: ReadonlySet<string> | undefined;
            return {
              messages,
              dispatchMessageIdOf: (message) => {
                handledOnBranch ??= handledMessages(manager.getEntries());
                return recordedDispatchTurn(handledOnBranch, message);
              },
              withMessageBodies: (use) => use(async (message) => message),
            };
          },
        },
        () => hasEarlier
      );
    }
    restoredAgentStreams.set(session, position);
    const tip = transcriptEntryId(branch.at(-1));
    if (tip !== undefined) agentStreamTip.set(ring, tip);
    else agentStreamTip.delete(ring);
    const announced = ring.restore(
      projectStreamBranch(ring, branch, branch.slice(liveStart), context, session, dispatchIdOf),
      dispatchIdOf,
      whole
    );
    if (replace && !announced) ring.publishReplacement(subject);
  };

  const refreshAgentStreamBranch = (
    session: string,
    context: SessionContext,
    known?: {
      readonly branch: readonly unknown[];
      readonly live: readonly unknown[];
      readonly entries: readonly unknown[];
    },
    navigated = false
  ): void => {
    if (session === "") return;
    const manager = context.sessionManager;
    const previous = restoredAgentStreams.get(session);
    if (known === undefined && (previous === undefined || manager.getBranch === undefined)) return;
    const decision = transcriptBranchDecision(manager, previous, known?.branch, navigated);
    if (decision === undefined) return;
    if (decision.kind === "continued") {
      if (previous !== undefined) previous.leaf = decision.leaf;
    } else {
      restoreAgentStream(session, context, decision, known);
    }
  };
  later.refreshAgentStreamBranch = refreshAgentStreamBranch;

  const recordStreamBranchEvents = (
    session: string,
    context: SessionContext,
    readBranch = () => context.sessionManager.getBranch?.() ?? [],
    settled = false
  ): void => {
    if (
      vars.sessionID === "" ||
      session === "" ||
      context.sessionManager.getSessionId() !== session
    ) {
      return;
    }
    try {
      const stream = agentStreamOf(session);
      const previous = agentStreamTip.get(stream);
      if (previous !== undefined && previous === context.sessionManager.getLeafId?.()) return;
      const branch = readBranch();
      const tip = transcriptEntryId(branch.at(-1));
      if (tip === previous) return;
      const from =
        previous === undefined
          ? -1
          : branch.findLastIndex((entry) => transcriptEntryId(entry) === previous);
      let replace = previous !== undefined && from === -1;
      for (let index = from + 1; !replace && index < branch.length; index += 1) {
        const entry = branch[index];
        replace =
          entry !== null &&
          typeof entry === "object" &&
          "type" in entry &&
          entry.type === "reset_boundary";
      }
      if (replace) {
        refreshAgentStreamBranch(session, context, {
          branch,
          live: liveContext(branch),
          entries: context.sessionManager.getEntries(),
        });
        return;
      }
      const subject = agentStreamFramesSubject(session);
      const order = runtimeTranscriptOrder(branch, from + 1, settled);
      const end = order?.end ?? branch.length;
      const managed = managedStreamSession(session, () => branch);
      const daemonRpc = managed && context.mode === "rpc";
      let handled: ReadonlySet<string> | undefined;
      if (from === -1) {
        const entries = context.sessionManager.getEntries();
        handled = handledMessages(entries);
        agentStreamUserOrigins.get(stream)?.restore(entries, managed && context.mode === "tui");
      }
      const dispatchIdOf = (message: unknown) => {
        const live = matchStreamTurn(session, message, daemonRpc);
        const tag = storedTag(message);
        if (live !== undefined || tag === undefined || tag === CONTROLLER_START_TAG) return live;
        handled ??= handledMessages(context.sessionManager.getEntries());
        return recordedDispatchTurn(handled, message);
      };
      if (from === -1) {
        const inspectedBranch = end === branch.length ? branch : branch.slice(0, end);
        const messages = projectStreamBranch(
          stream,
          inspectedBranch,
          liveContext(inspectedBranch),
          context,
          session,
          dispatchIdOf
        );
        for (const message of messages) {
          stream.record(subject, message, false, dispatchIdOf(message), "journal");
        }
      } else {
        for (let index = from + 1; index < end; index += 1) {
          const entry = order === undefined ? branch[index] : order.entries[index - from - 1];
          const turn = journalUserTurn(entry);
          const dispatch = turn === undefined ? undefined : dispatchIdOf(turn);
          const origin =
            turn === undefined
              ? undefined
              : legionTurnOrigin(
                  stream,
                  context,
                  session,
                  entry,
                  turn,
                  daemonRpc,
                  dispatch !== undefined
                );
          const message = transcriptMessage(entry, origin);
          if (message === undefined) continue;
          stream.record(
            subject,
            message,
            false,
            turn === undefined ? dispatchIdOf(message) : dispatch,
            "journal"
          );
        }
      }
      const inspected = end === branch.length ? tip : transcriptEntryId(branch[end - 1]);
      if (inspected === undefined) agentStreamTip.delete(stream);
      else agentStreamTip.set(stream, inspected);
    } catch (error) {
      logger.warn("envoy: could not stream agent conversation events", {
        error: messageFor(error),
        sessionID: session,
      });
    }
  };

  let runtimeSession: LiveAgentSession | undefined;
  const bindStreamRuntimeContext = (context: SessionContext): void => {
    const live = liveAgentSession(context.sessionManager.getSessionId());
    if (live === runtimeSession) return;
    vars.unsubscribeRuntime?.();
    vars.unsubscribeRuntime = undefined;
    runtimeSession = live;
    if (live === undefined || !("subscribe" in live) || typeof live.subscribe !== "function") {
      return;
    }
    let prior: { session: string; leaf: string | undefined; message: unknown } | undefined;
    vars.unsubscribeRuntime = (live as LiveAgentSession & NativeSessionEvents).subscribe(
      (event) => {
        if (event.type !== "message_end" || vars.shuttingDown) return;
        const current = vars.activeSessionContext ?? context;
        const manager = current.sessionManager;
        const session = live.sessionManager.getSessionId();
        if (session === "" || session !== manager.getSessionId()) return;
        const note = nativeRuntimeContext(event.message);
        if (note === undefined) {
          prior = { session, leaf: manager.getLeafId?.() ?? undefined, message: event.message };
          return;
        }
        try {
          const branch = manager.getBranch?.() ?? [];
          let after: string | undefined;
          if (prior?.session === session) {
            const preceding = nativeMessageFingerprint(prior.message);
            if (preceding !== undefined) {
              const boundary = prior.leaf;
              const index =
                boundary === undefined
                  ? 0
                  : branch.findLastIndex((entry) => transcriptEntryId(entry) === boundary);
              if (index !== -1) {
                after = preceding;
                for (let position = branch.length - 1; position >= index; position -= 1) {
                  if (journalMessageFingerprint(branch[position]) !== preceding) continue;
                  after = undefined;
                  break;
                }
              }
            }
          }
          pi.appendEntry(RUNTIME_CONTEXT_ENTRY, after === undefined ? note : { ...note, after });
        } catch (error) {
          logger.warn("envoy: could not record a runtime context event", {
            error: messageFor(error),
            sessionID: session,
          });
        }
      }
    );
  };
  later.bindStreamRuntimeContext = bindStreamRuntimeContext;

  const recordStreamDispatchFirst = (session: string, context: SessionContext): void => {
    const stream = agentStreamOf(session);
    if (agentStreamDispatchFirst.has(stream)) return;
    if (context.sessionManager.getSessionId() !== session) return;
    try {
      pi.appendEntry(DISPATCH_FIRST_ENTRY, { content: DISPATCH_FIRST_CONTEXT });
      agentStreamDispatchFirst.add(stream);
      recordStreamBranchEvents(session, context);
    } catch (error) {
      logger.warn("envoy: could not stream the Dispatch instructions origin", {
        error: messageFor(error),
        sessionID: session,
      });
    }
  };

  let agentStreamContextRefreshedAt = -Infinity;
  let agentStreamContextInterval = 0;
  let agentStreamContextTrailing: Timer | undefined;
  let agentStreamContextHeld:
    | {
        readonly session: string;
        readonly usage: ContextUsage | undefined;
        readonly readAt: number;
      }
    | undefined;

  const refreshAgentStreamCommands = (session: string): void => {
    if (typeof pi.sendUserInput !== "function") return;
    const builtins = hostBuiltinCommands?.() ?? [];
    const reserved = new Set(builtins.flatMap((builtin) => [builtin.name, ...builtin.aliases]));
    const live = liveAgentSession(session);
    const commands: AgentStreamCommand[] = builtins.map((builtin) => ({
      description: builtin.description,
      name: builtin.name,
      source: "builtin",
      ...(builtin.terminalOnly && { terminalOnly: true as const }),
    }));
    for (const command of [
      ...(pi.getCommands?.() ?? []),
      ...[...(live?.slashCommands ?? []), ...(live?.promptTemplates ?? [])].map((file) => ({
        description: file.description,
        name: file.name,
        source: "prompt" as const,
      })),
    ]) {
      if (reserved.has(command.name)) continue;
      const description =
        typeof command.description === "string" ? { description: command.description } : {};
      commands.push({
        name: command.name,
        source: command.source,
        ...description,
      });
    }
    agentStreamOf(session).setCommands(agentStreamFramesSubject(session), commands);
  };

  const refreshAgentStreamSettings = (session: string): void => {
    if (session === "") return;
    try {
      agentStreamOf(session).setSettings(
        agentStreamFramesSubject(session),
        liveSessionSettings(liveAgentSession(session))
      );
    } catch (error) {
      logger.warn("envoy: could not refresh agent stream settings", {
        error: messageFor(error),
        sessionID: session,
      });
    }
  };
  later.refreshAgentStreamSettings = refreshAgentStreamSettings;

  const CONTEXT_FRAME_INTERVAL_MS =
    Number(process.env.ENVOY_CONTEXT_FRAME_INTERVAL_MS ?? "") || 2_000;
  const publishAgentStreamContext = (
    session: string,
    usage: ContextUsage | undefined,
    readAt: number,
    at: number,
    sentAt: number
  ): void => {
    const since = at - agentStreamContextRefreshedAt;
    agentStreamContextInterval += Number.isFinite(since)
      ? Math.floor(since / CONTEXT_FRAME_INTERVAL_MS)
      : 1;
    agentStreamContextRefreshedAt = sentAt;
    try {
      agentStreamOf(session).setContext(agentStreamFramesSubject(session), usage, {
        interval: agentStreamContextInterval,
        at,
        readAt,
      });
    } catch (error) {
      logger.warn("envoy: could not publish the agent stream's context frame", {
        error: messageFor(error),
        sessionID: session,
      });
    }
  };
  const refreshAgentStreamContext = (session: string): void => {
    if (session === "") return;
    const context = vars.activeSessionContext;
    if (context === undefined || typeof context.getContextUsage !== "function") return;
    let usage: ContextUsage | undefined;
    try {
      usage = context.getContextUsage();
    } catch (error) {
      logger.warn("envoy: could not refresh agent stream context", {
        error: messageFor(error),
        sessionID: session,
      });
      return;
    }
    const now = Date.now();
    const dueAt = agentStreamContextRefreshedAt + CONTEXT_FRAME_INTERVAL_MS;
    if (now >= dueAt) {
      clearTimeout(agentStreamContextTrailing);
      agentStreamContextTrailing = undefined;
      agentStreamContextHeld = undefined;
      publishAgentStreamContext(session, usage, now, now, now);
      return;
    }
    agentStreamContextHeld = { session, usage, readAt: now };
    if (agentStreamContextTrailing !== undefined) return;
    agentStreamContextTrailing = setTimeout(() => {
      agentStreamContextTrailing = undefined;
      const held = agentStreamContextHeld;
      agentStreamContextHeld = undefined;
      if (held === undefined) return;
      publishAgentStreamContext(
        held.session,
        held.usage,
        held.readAt,
        dueAt,
        Math.max(Date.now(), dueAt)
      );
    }, dueAt - now);
    agentStreamContextTrailing.unref?.();
  };

  const forgetAgentStreamContext = (): void => {
    clearTimeout(agentStreamContextTrailing);
    agentStreamContextTrailing = undefined;
    agentStreamContextHeld = undefined;
    agentStreamContextRefreshedAt = -Infinity;
  };

  const answerAgentStreamHistory = async (
    subscription: InboundSubscription,
    session: string,
    transport: SessionInbound,
    before: string,
    reply: string
  ): Promise<void> => {
    const context = vars.activeSessionContext;
    const ring = agentStreams.get(session);
    const branch = restoredAgentStreams.get(session);
    if (
      context?.sessionManager.getBranch === undefined ||
      ring === undefined ||
      branch === undefined
    ) {
      return;
    }
    const current = (): boolean => {
      if (
        vars.shuttingDown ||
        vars.agentStreamControl !== subscription ||
        vars.agentStreamControlSession !== session ||
        natsConnectionReplaced({ vars, transport }) ||
        transport.isClosed() ||
        vars.activeSessionContext !== context ||
        !sessionOpen(session) ||
        agentStreams.get(session) !== ring ||
        restoredAgentStreams.get(session) !== branch ||
        !ring.watched
      ) {
        return false;
      }
      const decision = transcriptBranchDecision(context.sessionManager, branch);
      return decision === undefined || decision.kind === "continued";
    };
    if (!current()) return;
    const answer = await ring.history(session, before);
    if (answer !== undefined && current()) {
      transport.publish(reply, codec.encode(JSON.stringify(answer)));
    }
  };

  const publishAgentStreamTurn = (session: string, turnId?: string): void => {
    if (vars.shuttingDown || session === "" || liveViewOff({ vars })) return;
    try {
      agentStreamOf(session).setTurn(agentStreamFramesSubject(session), {
        ...(turnId === undefined
          ? { running: false as const }
          : { running: true as const, turnId }),
        ...(typeof vars.activeSessionContext?.abort === "function"
          ? { stoppable: true as const }
          : { stoppable: false as const, reason: NO_AGENT_STREAM_ABORT }),
      });
    } catch (error) {
      logger.warn("envoy: could not publish the agent stream's turn frame", {
        error: messageFor(error),
        sessionID: session,
      });
    }
  };
  later.publishAgentStreamTurn = publishAgentStreamTurn;

  const encodeAgentStreamInterruptAnswer = (answer: AgentStreamInterruptAnswer): Uint8Array =>
    codec.encode(JSON.stringify(answer));

  const answerAgentStreamInterrupt = (
    session: string,
    { transport, subject }: AgentStreamStopReply,
    data: Uint8Array
  ): void => {
    try {
      transport.publish(subject, data);
    } catch (error) {
      logger.warn("envoy: could not publish the agent stream's stop answer", {
        error: messageFor(error),
        sessionID: session,
      });
    }
  };

  const expireAgentStreamInterrupts = (
    turn: AgentStreamTurn,
    stop: NonNullable<AgentStreamTurn["stop"]>
  ): void => {
    const now = performance.now();
    while (stop.replies[0] !== undefined && stop.replies[0].expiresAt <= now) {
      stop.replies.shift();
      logger.warn(
        "envoy: an agent stream stop reply expired",
        stop.withdrawn.length === 0
          ? { sessionID: turn.session }
          : { sessionID: turn.session, withdrawn: [...stop.withdrawn] }
      );
    }
  };

  const timeAgentStreamInterrupts = (
    turn: AgentStreamTurn,
    stop: NonNullable<AgentStreamTurn["stop"]>
  ): void => {
    const next = stop.replies[0];
    if (stop.timer !== undefined || next === undefined) return;
    stop.timer = setTimeout(
      () => {
        stop.timer = undefined;
        expireAgentStreamInterrupts(turn, stop);
        timeAgentStreamInterrupts(turn, stop);
      },
      Math.max(0, Math.ceil(next.expiresAt - performance.now()))
    );
  };

  const settleAgentStreamTurn = (): void => {
    const turn = vars.agentStreamTurn;
    if (turn === undefined) return;
    if (turn.stop !== undefined && turn.stop.phase !== "waiting") {
      turn.stop.phase = "ended";
      return;
    }
    vars.agentStreamTurn = undefined;
    if (turn.stop?.timer !== undefined) clearTimeout(turn.stop.timer);
    if (vars.shuttingDown) return;
    publishAgentStreamTurn(turn.session);
    if (turn.stop === undefined) return;
    expireAgentStreamInterrupts(turn, turn.stop);
    if (turn.stop.replies.length === 0) return;
    const answer = encodeAgentStreamInterruptAnswer({
      v: AGENT_STREAM_PROTOCOL,
      outcome: "stopped",
      withdrawn: turn.stop.withdrawn,
    });
    for (const reply of turn.stop.replies) answerAgentStreamInterrupt(turn.session, reply, answer);
  };
  later.settleAgentStreamTurn = settleAgentStreamTurn;

  const withdrawForStop = (
    context: SessionContext | undefined,
    turn: AgentStreamTurn
  ): Map<string, PendingDispatchInput | undefined> => {
    const removed = new Map<string, PendingDispatchInput | undefined>();
    try {
      if (typeof context?.withdrawQueued !== "function") return removed;
      const owner = relayFor({ vars, session: turn.session });
      const typed = unwritten.typedTurns(turn.session);
      const inputs = [...pendingInputsIn({ owner })].filter(
        ([, input]) =>
          input.state === "accepted" ||
          (input.state === "handed" && typed.includes(input.address.message_id))
      );
      const tags = [...new Set([...inputs.map(([, input]) => input.address.message_id), ...typed])];
      const withdrawn = new Set(
        context.withdrawQueued(tags, { forInterrupt: true }).withdrawn.map(({ tag }) => tag)
      );
      for (const [held, input] of inputs) {
        const messageID = input.address.message_id;
        if (input.state === "handed" && !withdrawn.has(messageID)) continue;
        removed.set(messageID, input.state === "accepted" ? input : undefined);
        input.cancellation.abort();
        input.claim.releaseReservation();
        dropWaitingHandoff({ owner, held });
      }
      for (const messageID of typed) {
        if (withdrawn.has(messageID) && !removed.has(messageID)) removed.set(messageID, undefined);
      }
    } catch (error) {
      logger.warn("envoy: could not withdraw queued Dispatch inputs for Stop", {
        error: messageFor(error),
        sessionID: turn.session,
      });
    }
    return removed;
  };

  const finishStopWithdrawal = (
    turn: AgentStreamTurn,
    removed: ReadonlyMap<string, PendingDispatchInput | undefined>,
    aborted: boolean
  ): void => {
    const failed = (messageID: string, error: unknown): void => {
      logger.warn("envoy: a withdrawn Dispatch input could not be recorded or released", {
        error: messageFor(error),
        messageID,
        sessionID: turn.session,
      });
    };
    for (const [messageID, input] of removed) {
      try {
        if (!aborted) {
          if (input === undefined) unwritten.releaseTurn(messageID);
          else input.claim.release();
          continue;
        }
        if (input !== undefined) {
          const owner = relayFor({ vars, session: turn.session });
          const key = handledAttemptKey(messageID, input.address.attempt);
          const command = pendingCommandIn({ owner, key });
          if (command !== undefined) {
            dropPendingCommand({ owner, key });
            try {
              markCommand(command.receipt, "spent");
            } catch (error) {
              failed(messageID, error);
            }
          }
        }
        const recorded =
          input === undefined
            ? unwritten.turnWithdrawn(messageID)
            : unwritten.withdrawUnhanded(messageID, {
                sessionID: turn.session,
                identity: input.identity,
                claim: input.claim,
              });
        void recorded.catch((error: unknown) => failed(messageID, error));
      } catch (error) {
        failed(messageID, error);
      }
    }
    if (!aborted || removed.size === 0) return;
    try {
      pi.appendEntry(STOP_WITHDRAWN_ENTRY, {
        turnId: turn.id,
        messageIds: [...removed.keys()],
        at: Date.now(),
      } satisfies StopWithdrawn);
    } catch (error) {
      logger.warn("envoy: could not record queued Dispatch inputs withdrawn by Stop", {
        error: messageFor(error),
        sessionID: turn.session,
      });
    }
  };

  const interruptAgentStreamTurn = (
    session: string,
    turnId: string,
    reply: AgentStreamStopReply
  ): void => {
    const context = vars.activeSessionContext;
    if (vars.agentStreamTurn?.session === session && context?.isIdle?.() === true) {
      settleAgentStreamTurn();
    }
    const turn = vars.agentStreamTurn;
    if (turn?.session !== session || turn.id !== turnId) {
      answerAgentStreamInterrupt(
        session,
        reply,
        encodeAgentStreamInterruptAnswer({ v: AGENT_STREAM_PROTOCOL, outcome: "nothing_to_stop" })
      );
      return;
    }
    const abort = context?.abort;
    const failure = turn.stop?.failure;
    if (typeof abort !== "function" || failure !== undefined) {
      answerAgentStreamInterrupt(
        session,
        reply,
        encodeAgentStreamInterruptAnswer({
          v: AGENT_STREAM_PROTOCOL,
          outcome: "cannot_stop",
          reason: failure ?? NO_AGENT_STREAM_ABORT,
        })
      );
      return;
    }
    const abortCalled = turn.stop !== undefined;
    turn.stop ??= { replies: [], withdrawn: [], phase: "withdrawing" };
    const stop = turn.stop;
    expireAgentStreamInterrupts(turn, stop);
    if (stop.replies.length === AGENT_STREAM_STOP_REPLY_LIMIT) {
      stop.replies.shift();
      logger.warn("envoy: dropped the oldest agent stream stop reply", { sessionID: session });
    }
    stop.replies.push({
      ...reply,
      expiresAt:
        performance.now() +
        AGENT_STREAM_INTERRUPT_ANSWER_MS +
        AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS,
    });
    timeAgentStreamInterrupts(turn, stop);
    if (abortCalled) return;
    const withdrawal = withdrawForStop(context, turn);
    stop.withdrawn.push(...withdrawal.keys());
    try {
      const pending = abort.call(context);
      finishStopWithdrawal(turn, withdrawal, true);
      const ended = stop.phase === "ended";
      stop.phase = "waiting";
      if (ended) settleAgentStreamTurn();
      if (pending !== undefined) {
        void pending.catch((error: unknown) => {
          logger.warn("envoy: Oh My Pi's abort rejected", {
            error: messageFor(error),
            sessionID: session,
          });
        });
      }
    } catch (error) {
      finishStopWithdrawal(turn, withdrawal, false);
      stop.withdrawn.length = 0;
      const ended = stop.phase === "ended";
      stop.phase = "waiting";
      clearTimeout(stop.timer);
      stop.timer = undefined;
      stop.replies.length = 0;
      const reason = `Oh My Pi's abort failed: ${messageFor(error)}`;
      let end = 0;
      let chars = 0;
      for (const char of reason) {
        if (chars === AGENT_STREAM_LIMITS.stopReasonChars) break;
        end += char.length;
        chars += 1;
      }
      stop.failure = reason.slice(0, end);
      answerAgentStreamInterrupt(
        session,
        reply,
        encodeAgentStreamInterruptAnswer({
          v: AGENT_STREAM_PROTOCOL,
          outcome: "cannot_stop",
          reason: stop.failure,
        })
      );
      if (ended) settleAgentStreamTurn();
    }
  };

  const pumpAgentStreamControl = async (
    subscription: InboundSubscription,
    session: string,
    transport: SessionInbound
  ): Promise<void> => {
    let firstWatch = true;
    const warn = (error: unknown): void => {
      logger.warn("envoy: agent stream control message failed", {
        error: messageFor(error),
        sessionID: session,
      });
    };
    try {
      for await (const message of subscription) {
        try {
          const parsed: unknown = JSON.parse(codec.decode(message.data));
          if (typeof parsed !== "object" || parsed === null) continue;
          const interrupt = parseAgentStreamInterrupt(parsed);
          if (interrupt !== null) {
            if (
              !vars.shuttingDown &&
              vars.agentStreamControl === subscription &&
              sessionOpen(session) &&
              message.reply !== undefined &&
              message.reply !== ""
            ) {
              interruptAgentStreamTurn(session, interrupt.turnId, {
                transport,
                subject: message.reply,
              });
            }
            continue;
          }
          const history = parseAgentStreamHistoryRequest(parsed);
          if (history !== null) {
            const reply = message.reply;
            if (reply !== undefined && reply !== "") {
              void answerAgentStreamHistory(
                subscription,
                session,
                transport,
                history.before,
                reply
              ).catch(warn);
            }
            continue;
          }
          const request = parsed as AgentStreamControlMessage;
          if (request.type !== "replay" && request.type !== "watch") continue;
          if (vars.agentStreamControlSession !== session) continue;
          if (vars.activeSessionContext !== undefined && sessionOpen(session)) {
            refreshAgentStreamBranch(session, vars.activeSessionContext);
          }
          refreshAgentStreamSettings(session);
          const attached = vars.agentStreamViewerAttached;
          if (
            request.type === "replay" ||
            !attached ||
            Date.now() - vars.agentStreamCommandsRefreshedOnWatchAt >=
              AGENT_STREAM_WATCH_INTERVAL_MS
          ) {
            try {
              refreshAgentStreamCommands(session);
            } catch (error) {
              logger.warn("envoy: could not refresh agent stream commands", {
                error: messageFor(error),
                sessionID: session,
              });
            }
            if (request.type === "watch" && attached) {
              vars.agentStreamCommandsRefreshedOnWatchAt = Date.now();
            }
          }
          const ring = agentStreamOf(session);
          if (vars.activeSessionContext !== undefined) {
            recordStreamBranchEvents(session, vars.activeSessionContext);
          }
          const reply = message.reply;
          const answer =
            request.type === "replay" && reply !== undefined
              ? JSON.stringify(ring.replay(session))
              : undefined;
          const arming = !ring.watched;
          ring.noteViewer();
          vars.agentStreamViewerAttached = true;
          const subject = agentStreamFramesSubject(session);
          if (arming) ring.publishState(subject);
          if (arming || firstWatch) ring.publishReplacement(subject);
          firstWatch = false;
          if (answer === undefined || reply === undefined) continue;
          transport.publish(reply, codec.encode(answer));
        } catch (error) {
          warn(error);
        }
      }
    } catch {}
    if (vars.agentStreamControl === subscription) vars.agentStreamControl = undefined;
    if (vars.shuttingDown || vars.agentStreamControlSession !== session) return;
    setTimeout(() => {
      if (vars.shuttingDown || vars.agentStreamControlSession !== session) return;
      void watchAgentStream(session).catch(() => undefined);
    }, RESUBSCRIBE_DELAY_MS);
  };

  const watchAgentStream = async (
    session: string,
    connect: () => Promise<SessionInbound> = ensureConnection
  ): Promise<void> => {
    if (liveViewOff({ vars })) return;
    if (vars.agentStreamControlSession === session && vars.agentStreamControl !== undefined) return;
    vars.agentStreamControl?.unsubscribe();
    vars.agentStreamControl = undefined;
    if (vars.agentStreamControlSession !== session) {
      pruneAgentStreams(session);
      vars.agentStreamViewerAttached = false;
      vars.agentStreamCommandsRefreshedOnWatchAt = -Infinity;
      forgetAgentStreamContext();
    }
    vars.agentStreamControlSession = session;
    const connected = await connect();
    if (vars.agentStreamControlSession !== session || vars.agentStreamControl !== undefined) return;
    const subscription = connected.subscribe(agentStreamControlSubject(session));
    vars.agentStreamControl = subscription;
    void pumpAgentStreamControl(subscription, session, connected);
    try {
      await confirmSubscribed(connected, `the agent stream control subscription for ${session}`);
    } catch (error) {
      if (vars.agentStreamControl === subscription) vars.agentStreamControl = undefined;
      subscription.unsubscribe();
      throw error;
    }
  };

  const recordAgentStreamMessage = (
    message: unknown,
    streaming: boolean,
    host: string,
    context: SessionContext,
    source?: "update"
  ): boolean => {
    if (vars.sessionID === "" || host === "") return false;
    const userTurn = nativeUserTurn(message) ? message : undefined;
    const ordinary = ordinaryStreamMessage(message);
    if (!ordinary && userTurn === undefined) {
      if (
        typeof message === "object" &&
        message !== null &&
        "role" in message &&
        message.role === "custom"
      ) {
        matchStreamTurn(host, message, false);
      }
      return false;
    }
    const stream = agentStreamOf(host);
    const controllerStart = userTurn !== undefined && isControllerStartTurn(userTurn);
    const daemonRpc =
      userTurn !== undefined &&
      !controllerStart &&
      context.mode === "rpc" &&
      managedStreamSession(host, () => context.sessionManager.getBranch?.() ?? []);
    const dispatch = matchStreamTurn(host, message, daemonRpc);
    if (userTurn !== undefined) {
      let origin: UserTurnOrigin = "ordinary";
      if (dispatch !== undefined) origin = "dispatch";
      else if (controllerStart) origin = "legion-controller";
      else if (daemonRpc) origin = "legion-daemon";
      else if (context.mode === "tui") origin = "interactive";
      else if (context.mode === "rpc") origin = "rpc";
      agentStreamUserOrigins.get(stream)?.observe(userTurn, origin);
    }
    recordStreamBranchEvents(host, context);
    if (ordinary && (dispatch !== undefined || (!controllerStart && !daemonRpc))) {
      stream.record(agentStreamFramesSubject(host), message, streaming, dispatch, source);
    }
    return true;
  };
  const eventSessionID = (context: SessionContext | undefined): string =>
    context?.sessionManager.getSessionId() ?? hostSessionID();

  pi.on("message_start", async (event, context) => {
    const shown = typedPictures.started(event.message);
    if (shown !== undefined) markPicturesShown(shownPictures(vars.sessionID), shown);
    const session = eventSessionID(context);
    if (vars.activeSessionContext !== undefined && sessionOpen(session)) {
      refreshAgentStreamBranch(session, vars.activeSessionContext);
    }
    recordAgentStreamMessage(event.message, true, session, context);
  });
  pi.on("message_update", async (event, context) => {
    recordAgentStreamMessage(event.message, true, eventSessionID(context), context, "update");
  });

  pi.on("message_end", async (event, context) => {
    const { message } = event;
    if (!vars.shuttingDown) cardWake.messageEnd(message, context);
    const host = eventSessionID(context);
    noteSubagentWrite({ vars, subagentWrites: later.subagentWrites, host, message });
    const userTurn = nativeUserTurn(message) ? message : undefined;
    const mayMatchDispatch =
      userTurn === undefined ||
      messageTag(message) !== undefined ||
      context.mode !== "rpc" ||
      !managedStreamSession(host, () => context.sessionManager.getBranch?.() ?? []);
    const recorded = recordAgentStreamMessage(message, false, host, context);
    const dispatchMessage = matchStreamTurn(host, message, !mayMatchDispatch);
    if (dispatchMessage !== undefined && messageTag(message) === undefined) {
      recordTake(host, dispatchMessage, message);
    }
    const stream = userTurn === undefined ? undefined : agentStreams.get(host);
    const origins = stream === undefined ? undefined : agentStreamUserOrigins.get(stream);
    if (origins !== undefined && userTurn !== undefined) {
      const write = (data: UserTurnOriginRecord) => writeUserTurnOrigin(context, host, data);
      const readBranch = () => context.sessionManager.getBranch?.() ?? [];
      if (
        context.sessionManager.getSessionId() === host &&
        !origins.bindIfCommitted(userTurn, readBranch, write)
      ) {
        await setImmediate();
        if (context.sessionManager.getSessionId() === host) {
          const branch = readBranch();
          recordStreamBranchEvents(host, context, () => branch);
          origins.bindIfCommitted(userTurn, () => branch, write);
        }
      }
      origins.finish(userTurn);
    } else if (!recorded) {
      if (nativeRuntimeContext(message) !== undefined) recordStreamBranchEvents(host, context);
      await setImmediate();
      recordStreamBranchEvents(host, context);
    }
    refreshAgentStreamContext(host);
    cardAges.written(
      message,
      context.sessionManager.getSessionId(),
      () => context.sessionManager.getBranch?.() ?? []
    );
    if (mayMatchDispatch) await unwritten.written(message);
  });
  pi.on("session_compact", async (_event, context) => {
    const session = eventSessionID(context);
    if (vars.agentStreamTurn?.session === session && context.isIdle?.() === true) {
      settleAgentStreamTurn();
    }
    cardWake.noteIfIdle(context);
    recordStreamBranchEvents(session, context);
    refreshAgentStreamContext(session);
    const shown = shownPictures(session);
    shown.clear();
    markPicturesShown(
      shown,
      transcriptPictures(liveContext(context.sessionManager.getBranch?.() ?? []))
    );
  });
  pi.on("auto_compaction_end", async (_event, context) => {
    refreshAgentStreamContext(eventSessionID(context));
  });

  pi.on("turn_start", async (_event, context) => {
    const host = eventSessionID(context);
    refreshAgentStreamSettings(host);
    refreshAgentStreamContext(host);
  });
  pi.on("retry_fallback_applied", async (_event, context) => {
    refreshAgentStreamSettings(eventSessionID(context));
  });

  return {
    refreshAgentStreamBranch,
    recordStreamBranchEvents,
    recordStreamDispatchFirst,
    forgetAgentStreamContext,
    publishAgentStreamTurn,
    settleAgentStreamTurn,
    watchAgentStream,
    eventSessionID,
  };
}

type AgentStreamPart = ReturnType<typeof installAgentStream>;

function installHostSession(vars: EnvoyExtensionState, later: EnvoyExtensionLater) {
  const hostSessionID = (): string =>
    vars.activeSessionContext?.sessionManager.getSessionId() ?? vars.sessionID;
  later.hostSessionID = hostSessionID;
  const sessionOpen = (id: string): boolean => vars.sessionID === id && hostSessionID() === id;
  later.sessionOpen = sessionOpen;
  return { hostSessionID, sessionOpen };
}

type HostSessionPart = ReturnType<typeof installHostSession>;

function installRoleClaimErrors(scope: HostSessionPart, vars: EnvoyExtensionState) {
  const { hostSessionID } = scope;
  const sessionLeftDuringClaim = (
    from: string,
    role: string,
    claimAdopted: boolean
  ): SessionLeftError =>
    new SessionLeftError(
      claimAdopted
        ? `the session moved from ${from} to ${hostSessionID()} while its claim of role ${role} was in flight; the next pass keeps the hold for the session the host is on, or hands it back`
        : `the session moved from ${from} to ${hostSessionID()} while its claim of role ${role} ran; nothing was claimed`
    );

  const refuseClaimWhileStopping = (role: string): void => {
    if (vars.shuttingDown) throw new RoleClaimStoppingError(role);
  };

  return { sessionLeftDuringClaim, refuseClaimWhileStopping };
}

type RoleClaimErrorsPart = ReturnType<typeof installRoleClaimErrors>;

function installBridgeStopGuard(scope: HostSessionPart, vars: EnvoyExtensionState) {
  const { hostSessionID } = scope;
  const refuseBridgeWhileStopping = (targetSessionID: string, role: string, call: string): void => {
    if (!vars.shuttingDown) return;
    if (targetSessionID === hostSessionID()) throw new RoleClaimStoppingError(role);
    throw new Error(`Envoy has no active session for Legion ${call}: ${targetSessionID}`);
  };

  return { refuseBridgeWhileStopping };
}

type BridgeStopGuardPart = ReturnType<typeof installBridgeStopGuard>;

function installRegistration(
  scope: EnvoyExtensionSetup &
    EnvoyClientPart &
    InboundDialPart &
    UnwrittenFramesPart &
    DeliveryPart &
    HostSessionPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    notify,
    active,
    requireEnvoy,
    passDeadlineMs,
    registrationProof,
    continuedBy,
    dialInbound,
    ensureConnection,
    sendNotice,
    followed,
    subagentTargets,
    directSubagents,
    pendingSubscriptions,
    pendingFollows,
    invalidateRecovery,
    refusalScope,
    projectRefused,
    replaceProjectRefusals,
    clearProjectRefusals,
    childRemovalsOnWire,
    childTopicHeld,
    registrationFollows,
    shortRegistryKeysFor,
    followNew,
    follow,
    dropFollow,
    settlePendingFollows,
    leftRecords,
    sessionRecord,
    roleOnlyIn,
    liveFollowRights,
    ledgerFollowedChanged,
    takeDeliveryAnswer,
    hostSessionID,
    sessionOpen,
  } = scope;
  const ensureHeartbeat: EnvoyExtensionLater["ensureHeartbeat"] = (...args) =>
    later.ensureHeartbeat(...args);
  const transcriptRoleRecord: EnvoyExtensionLater["transcriptRoleRecord"] = (...args) =>
    later.transcriptRoleRecord(...args);
  const recordedRole: EnvoyExtensionLater["recordedRole"] = (...args) =>
    later.recordedRole(...args);
  const inTopicTurns: EnvoyExtensionLater["inTopicTurns"] = (...args) =>
    later.inTopicTurns(...args);
  const sessionRole = goTrimSpace(process.env.ENVOY_SESSION_ROLE ?? "") || undefined;
  const sessionRoleSession = process.env.ENVOY_SESSION_ROLE_SESSION?.trim() || undefined;
  const roleTopics = readRoleTopics(process.env[ROLE_TOPICS_VAR]);
  if (roleTopics.error !== undefined) logger.warn(`envoy: ${roleTopics.error}`);
  const clearSavedOpening = (id: string, role: string): void => {
    const saved = leftRecords.get(id);
    if (
      saved?.opening === undefined ||
      listenerRoleKey(saved.opening.role) !== listenerRoleKey(role)
    )
      return;
    saved.opening = undefined;
  };
  const narrowSavedOpening = (id: string, subjects: readonly string[]): void => {
    const opening = leftRecords.get(id)?.opening;
    if (opening === undefined) return;
    for (const subject of subjects) opening.subjects.delete(subject);
    invalidateRecovery(id);
  };
  later.narrowSavedOpening = narrowSavedOpening;
  const clearWitness = (id: string, role: string): void => {
    if (
      vars.projectionWitness?.sessionID !== id ||
      listenerRoleKey(vars.projectionWitness.role) !== listenerRoleKey(role)
    )
      return;
    vars.projectionWitness = undefined;
  };
  const clearOpeningProof = (id: string, role: string): void => {
    clearSavedOpening(id, role);
    clearWitness(id, role);
    invalidateRecovery(id);
  };
  const endOpening = (id: string, role: string): void => {
    roleTopicFollows.ended(role, id);
    clearOpeningProof(id, role);
  };
  const endHostOpenings = (id: string, keepRole: string | undefined): void => {
    roleTopicFollows.endedFor(id, keepRole);
    invalidateRecovery(id);
    const saved = leftRecords.get(id)?.opening;
    if (
      saved !== undefined &&
      (keepRole === undefined || listenerRoleKey(saved.role) !== listenerRoleKey(keepRole))
    )
      clearSavedOpening(id, saved.role);
    const witness = vars.projectionWitness;
    if (
      witness?.sessionID === id &&
      (keepRole === undefined || listenerRoleKey(witness.role) !== listenerRoleKey(keepRole))
    )
      clearWitness(id, witness.role);
  };
  const observeOpening = (id: string, role: string): void => {
    const saved = leftRecords.get(id)?.opening;
    if (saved !== undefined && listenerRoleKey(saved.role) === listenerRoleKey(role))
      saved.contradicted = false;
    invalidateRecovery(id);
  };
  const contradictOpening = (id: string, role: string): void => {
    registrationState.withdrawHoldTopics(id, role);
    const saved = leftRecords.get(id)?.opening;
    if (saved !== undefined && listenerRoleKey(saved.role) === listenerRoleKey(role))
      saved.contradicted = true;
    const opened = roleTopicFollows.role();
    if (opened?.sessionID === id && listenerRoleKey(opened.role) === listenerRoleKey(role)) {
      const closed = roleTopicFollows.close();
      for (const subject of removableRoleSubjects(id, closed, noSurvivingSubjects, "parent"))
        dropFollow(subject);
    }
    clearWitness(id, role);
  };
  const saveOpening = (
    id: string,
    role: string,
    subjects: readonly string[],
    mode: "replace" | "merge"
  ): void => {
    const record = sessionRecord(id);
    const replaced = record.opening;
    const sameRole =
      replaced !== undefined && listenerRoleKey(replaced.role) === listenerRoleKey(role)
        ? replaced
        : undefined;
    if (replaced !== undefined && sameRole === undefined) endOpening(id, replaced.role);
    record.opening = {
      role,
      subjects: new Set([
        ...(mode === "merge" && sameRole !== undefined ? sameRole.subjects : []),
        ...subjects,
      ]),
      contradicted: false,
    };
  };
  const refuseOpeningSubjects = (id: string, subjects: readonly string[]): void => {
    const addresses = new Map<string, { readonly role: string; readonly subjects: Set<string> }>();
    const include = (role: string, authority: readonly string[]): void => {
      const matching = subjects.filter((subject) => authority.includes(subject));
      if (matching.length === 0) return;
      const key = listenerRoleKey(role);
      let address = addresses.get(key);
      if (address === undefined) {
        address = { role, subjects: new Set<string>() };
        addresses.set(key, address);
      }
      for (const subject of matching) address.subjects.add(subject);
    };
    const held = registrationState.heldRole();
    if (held !== undefined) include(held, heldRoleSubjects(id));
    const saved = leftRecords.get(id)?.opening;
    if (saved !== undefined) include(saved.role, [...saved.subjects]);
    const opened = roleTopicFollows.role();
    if (opened?.sessionID === id) include(opened.role, roleTopicFollows.subjects());
    for (const address of addresses.values())
      roleTopicFollows.refuse(address.role, id, [...address.subjects]);
  };
  later.refuseOpeningSubjects = refuseOpeningSubjects;
  const roleTopicFollows = createRoleTopicFollows({
    roleTopics,
    follow: (topic, id) => (id === vars.sessionID ? followNew(topic) : FOLLOWED_FOR_OTHER_SESSION),
    owns: (id, subject) => !roleOnlyIn(id)(subject),
    admits: (_role, id, topic) => !projectRefused(id, topic),
    changed: (previous, opened) => {
      if (previous !== undefined) {
        invalidateRecovery(previous.sessionID);
        if (
          opened === undefined ||
          opened.sessionID !== previous.sessionID ||
          listenerRoleKey(opened.role) !== listenerRoleKey(previous.role)
        )
          clearWitness(previous.sessionID, previous.role);
      }
      if (opened !== undefined) {
        const record = sessionRecord(opened.sessionID);
        const saved = record.opening;
        if (
          opened.authority !== "unconfirmed" &&
          registrationState.holdTopicsAuthorized(opened.sessionID, opened.role)
        ) {
          saveOpening(opened.sessionID, opened.role, opened.subjects, "replace");
        } else if (
          saved !== undefined &&
          listenerRoleKey(saved.role) === listenerRoleKey(opened.role)
        ) {
          for (const subject of saved.subjects) {
            if (!opened.subjects.includes(subject)) saved.subjects.delete(subject);
          }
        } else if (saved !== undefined) {
          endOpening(opened.sessionID, saved.role);
        }
        invalidateRecovery(opened.sessionID);
      }
    },
  });
  later.roleTopicFollows = roleTopicFollows;
  const heldTopicsOpen = (): boolean => {
    const held = registrationState.heldRole();
    const holdID = registrationState.holdSessionID();
    const opened = roleTopicFollows.role();
    return (
      held !== undefined &&
      holdID !== undefined &&
      opened !== undefined &&
      opened.authority !== "unconfirmed" &&
      opened.sessionID === holdID &&
      listenerRoleKey(opened.role) === listenerRoleKey(held) &&
      registrationState.holdTopicsAuthorized(holdID, held)
    );
  };
  const heldTopicsWithheld = (id: string, role: string): boolean =>
    registrationState.holdTopicsAuthorized(id, role) && !heldTopicsOpen();
  const replacementReady = (id: string, role: string): boolean => {
    const cleanup = leftRecords.get(id)?.cleanup;
    if (cleanup === undefined || cleanup.size === 0) return true;
    const target = expandSubscriptionTopics(roleTopics.topicsFor(role));
    return [...cleanup].every((subject) => target.includes(subject));
  };
  const roleReady = (id: string, role: string): boolean =>
    (id === registrationState.holdSessionID() &&
      registrationState.holdsRoleTopic(ROLE_TOPIC_PREFIX + role) &&
      heldTopicsOpen()) ||
    replacementReady(id, role);
  const heldRoleSubjects = (id: string): readonly string[] => {
    const held = registrationState.heldRole();
    if (held === undefined || !registrationState.holdTopicsAuthorized(id, held)) return [];
    return roleTopicFollows.prepare(held, id, "continuing").subjects;
  };
  later.heldRoleSubjects = heldRoleSubjects;
  const sessionWitness = (id: string, role: string | null | undefined) => {
    const witness = vars.projectionWitness;
    if (witness === undefined || witness.sessionID !== id) return undefined;
    const recordedMatches =
      typeof role === "string" && typeof witness.recordedRole === "string"
        ? listenerRoleKey(role) === listenerRoleKey(witness.recordedRole)
        : role === witness.recordedRole;
    return recordedMatches ? witness : undefined;
  };
  const witnessCovers = (
    witness: ProjectionWitness,
    id: string,
    opened: { readonly role: string; readonly sessionID: string } | undefined
  ): boolean => {
    const installed = roleTopicFollows.role();
    return (
      opened !== undefined &&
      installed !== undefined &&
      opened.sessionID === id &&
      installed.sessionID === id &&
      listenerRoleKey(witness.role) === listenerRoleKey(opened.role) &&
      listenerRoleKey(installed.role) === listenerRoleKey(opened.role) &&
      roleTopicFollows.subjects().every((subject) => witness.subjects.has(subject))
    );
  };
  const witnessMatches = (
    id: string,
    opened: { readonly role: string; readonly sessionID: string } | undefined,
    visit: RegistrationVisit,
    role: string | null | undefined
  ): boolean => {
    const witness = sessionWitness(id, role);
    return witness !== undefined && witness.visit === visit && witnessCovers(witness, id, opened);
  };
  const projectionCurrent = (id: string): boolean => {
    const opened = roleTopicFollows.role();
    if (opened?.sessionID !== id || hostSessionID() !== id) return false;
    const role = recordedRole(id, vars.activeSessionContext?.sessionManager.getBranch?.() ?? []);
    if (heldTopicsOpen() && registrationState.holdContinues(id, role, continuedBy(id))) return true;
    return witnessMatches(id, opened, registrations.visit(), role);
  };
  const movedProjectionCurrent = (id: string): boolean => {
    const opened = roleTopicFollows.role();
    if (opened?.sessionID !== id) return false;
    const role = recordedRole(id, vars.activeSessionContext?.sessionManager.getBranch?.() ?? []);
    if (heldTopicsOpen() && registrationState.holdContinues(id, role, continuedBy(id))) return true;
    const witness = sessionWitness(id, role);
    return (
      witness !== undefined &&
      witnessCovers(witness, id, opened) &&
      leftRecords.get(id)?.opening?.contradicted !== true
    );
  };
  const admittedProjectionSubjects = (id: string): ReadonlySet<string> =>
    projectionCurrent(id) ? new Set(roleTopicFollows.subjects()) : new Set();
  const noSurvivingSubjects: ReadonlySet<string> = new Set();
  const removableRoleSubjects = (
    id: string,
    subjects: readonly string[],
    surviving: ReadonlySet<string>,
    domain: "parent" | "listener"
  ): string[] => {
    const rights = liveFollowRights(id);
    const notices =
      registrationState.holdSessionID() === id ? registrationState.pluginRoleSubjects() : [];
    return subjects.filter(
      (subject) =>
        !rights.has(subject) &&
        !notices.includes(subject) &&
        !surviving.has(subject) &&
        (domain === "parent" || id !== vars.sessionID || !childTopicHeld(subject))
    );
  };
  const roleRemovalShortKeys = (id: string, subjects: readonly string[]) => {
    const keys = shortRegistryKeysFor(id);
    if (keys === undefined) return undefined;
    const removed = new Set(subjects);
    return new Map([...keys].filter(([subject]) => removed.has(subject)));
  };
  const openingDecisionCurrent = (id: string): boolean => {
    const opened = roleTopicFollows.role();
    if (opened?.sessionID !== id || hostSessionID() !== id) return true;
    const rights = liveFollowRights(id);
    if (
      !roleTopicFollows
        .subjects()
        .some(
          (subject) =>
            followed.has(subject) && roleTopicFollows.roleOnly(subject) && !rights.has(subject)
        )
    )
      return true;
    return projectionCurrent(id);
  };
  const checkOpeningForCapture = (id: string): void => {
    if (openingDecisionCurrent(id)) return;
    const record = sessionRecord(id);
    const rights = liveFollowRights(id);
    for (const subject of roleTopicFollows.subjects()) {
      if (!roleTopicFollows.roleOnly(subject) || rights.has(subject)) continue;
      record.cleanup.add(subject);
      dropFollow(subject);
      if (vars.relay?.sessionID === id && !childTopicHeld(subject))
        vars.relay.delivery.unfollow([subject]);
    }
    vars.interestRowCheck = id;
    throw new Error("Envoy must recover the changed role opening before registering it");
  };
  const openingWants = (id: string, subject: string): boolean =>
    roleTopicFollows.role()?.sessionID === id && roleTopicFollows.has(subject);
  later.openingWants = openingWants;
  const sessionRoleNotified = new Set<string>();
  const sessionRoleElsewhere = (id: string, role: string): boolean =>
    sessionRole !== undefined &&
    listenerRoleKey(role) === listenerRoleKey(sessionRole) &&
    id !== sessionRoleSession;
  const sessionRoleRefusal = (id: string, role: string): string | undefined => {
    if (!sessionRoleElsewhere(id, role)) return undefined;
    const refusal = `envoy: ENVOY_SESSION_ROLE ${sessionRole} belongs to session ${sessionRoleSession ?? "none"}; this session ${id} claims nothing`;
    if (sessionRoleLoggedStore[SESSION_ROLE_LOGGED] === undefined) {
      sessionRoleLoggedStore[SESSION_ROLE_LOGGED] = true;
      logger.warn(refusal);
    }
    if (!sessionRoleNotified.has(id)) {
      sessionRoleNotified.add(id);
      notify(
        vars.activeSessionContext,
        sessionRoleSession === undefined
          ? `envoy: role ${sessionRole} is the pod's, but the pod names no session for it, so no session claims it; messages to the role are not delivered here`
          : `envoy: role ${sessionRole} stays with the pod's session ${sessionRoleSession}; messages to the role are not delivered here. /resume ${sessionRoleSession} takes it back`,
        "warning"
      );
    }
    return refusal;
  };
  const requireSessionRoleFor = (id: string, role: string): void => {
    const refusal = sessionRoleRefusal(id, role);
    if (refusal !== undefined) throw new Error(refusal);
  };

  const registrationState = createRegistrationState({
    client: () => requireEnvoy().client,
    sessionOpen,
    visit: () => registrations.visit(),
    stopping: () => vars.shuttingDown,
    deadlineMs: passDeadlineMs,
    roleEnded: clearOpeningProof,
    roleObserved: observeOpening,
    holdTopicsReady: roleReady,
    notify: (message, level) => notify(vars.activeSessionContext, message, level),
    log: logger,
    appendRoleClaimEntry: ({ role, sessionID: claimedFor, clientInstanceID }) => {
      if (vars.shuttingDown) return;
      const newest =
        sessionRole !== undefined && listenerRoleKey(role) === listenerRoleKey(sessionRole)
          ? transcriptRoleRecord(vars.activeSessionContext?.sessionManager.getBranch?.() ?? [])
          : undefined;
      const recorded =
        newest !== undefined &&
        newest.role !== null &&
        listenerRoleKey(newest.role) === listenerRoleKey(role) &&
        newest.session_id === claimedFor &&
        newest.client_instance_id === clientInstanceID;
      if (!recorded) {
        const movedOffLaunch =
          sessionRole !== undefined &&
          claimedFor === sessionRoleSession &&
          listenerRoleKey(role) !== listenerRoleKey(sessionRole);
        pi.appendEntry(ROLE_CLAIM_ENTRY, {
          role,
          session_id: claimedFor,
          client_instance_id: clientInstanceID,
          ...(movedOffLaunch ? { launch_role: sessionRole } : {}),
        });
        invalidateRecovery(claimedFor);
      }
      if (vars.activeSessionContext !== undefined) ensureHeartbeat(vars.activeSessionContext);
    },
    dial: dialInbound,
    connect: ensureConnection,
    subscribeTopic: async (topic) => follow(topic),
    closeSubjects: (held, subjects) => {
      const id = held === "" ? vars.sessionID : held;
      const expanded = expandSubscriptionTopics(subjects);
      if (expanded.length === 0 || id === "") return;
      const localRemoved = removableRoleSubjects(
        vars.sessionID,
        expanded,
        admittedProjectionSubjects(vars.sessionID),
        "parent"
      );
      const selected = removableRoleSubjects(
        id,
        expanded,
        admittedProjectionSubjects(id),
        "listener"
      );
      for (const subject of localRemoved) dropFollow(subject);
      invalidateRecovery(id);
      void inTopicTurns(
        expanded,
        async () => {
          const removed = removableRoleSubjects(
            id,
            selected,
            admittedProjectionSubjects(id),
            "listener"
          );
          if (removed.length === 0) return;
          invalidateRecovery(id);
          await active?.client
            .unsubscribe({
              sessionID: id,
              topics: removed,
              exactTopics: true,
              shortRegistryKeys: roleRemovalShortKeys(id, removed),
            })
            .then(
              () => {
                invalidateRecovery(id);
                const rights = liveFollowRights(id);
                const reregister = removed.some(
                  (topic) =>
                    rights.has(topic) ||
                    (id === vars.sessionID && (followed.has(topic) || childTopicHeld(topic)))
                );
                return reregister
                  ? registerSession().then(
                      () => undefined,
                      (error: unknown) =>
                        logger.warn(
                          `envoy: a followed subject was not registered again; ${registrations.retryingText("the next heartbeat does it")}`,
                          { sessionID: id, error: messageFor(error) }
                        )
                    )
                  : undefined;
              },
              (error: unknown) =>
                logger.warn(
                  isBusUnanswered(error)
                    ? busUnansweredRemoval("a role's notice subjects or topics")
                    : "envoy: a role's notice subjects or topics were not taken out of the registry",
                  { topics: removed, sessionID: id, error: messageFor(error) }
                )
            );
        },
        later.sharedInterestTurns
      );
    },
    roleTopics: roleTopicFollows,
  });
  later.registrationState = registrationState;

  const deregisterSession = async (
    id: string,
    settleMs: number = REGISTRATION_SETTLE_MS,
    endsAt?: number
  ): Promise<void> => {
    if (id === "" || active === undefined) return;
    clearProjectRefusals(id);
    await registrations.deregister(
      id,
      () =>
        registrationState.deregister(id, endsAt === undefined ? undefined : endsAt - Date.now()),
      settleMs
    );
  };
  later.deregisterSession = deregisterSession;

  const inboundOutage = inboundUnavailable(
    (outage) => {
      const lines = INBOUND_UNAVAILABLE_LINES[outage.kind];
      const retrying = registrations.retryingText(UNREACHED_RETRY_TEXT);
      logger.warn(lines.log(outage.why));
      notify(vars.activeSessionContext, lines.pane(outage.why, retrying), "warning");
      sendNotice(inboundUnavailableNoticeText(outage, retrying));
    },
    {
      restored: ({ kind }) => {
        const lines = INBOUND_RESTORED_LINES[kind];
        logger.info(lines.log);
        notify(vars.activeSessionContext, lines.pane, "info");
        sendNotice(inboundRestoredNoticeText(kind));
      },
      held: (relayMissing) => {
        logger.warn(
          `envoy: a registration found that this session holds no relay subject${relayMissing === undefined ? "" : `, because its relay subject could not be opened: ${relayMissing}`}`
        );
      },
      stopping: () => vars.shuttingDown,
    }
  );
  later.inboundOutage = inboundOutage;

  const registrations = registrationLane<SubscribeResult>({
    session: () => vars.sessionID,
    register: (sent) => sendRegistration(registrationState.refreshRegistration, sent),
    schedule: (run, delayMs) => {
      vars.activeSessionContext?.setTimeout(run, delayMs);
      return undefined;
    },
    extraTick: () => vars.extraTick?.(),
  });
  later.registrations = registrations;

  const tmuxPlaces = createTmuxPlaceCache({
    read: () => readTmuxPlace(process.env, defaultExec),
    lifetimeMs: () => active?.settings.tmuxPlaceCacheMs ?? DEFAULT_TMUX_PLACE_CACHE_MS,
    onFailure: (error) =>
      logger.debug("envoy: the tmux place reading failed", { error: messageFor(error) }),
  });

  const sendRegistrationNow = async (
    send: (input: RegistrationInput) => Promise<SubscribeResult>,
    sent: RegistrationSend,
    relayMissing?: string
  ): Promise<SubscribeResult> => {
    if (vars.shuttingDown) throw new RegistrationStoppingError();
    sent.check();
    const registeringFor = vars.sessionID;
    checkOpeningForCapture(registeringFor);
    const place = tmuxPlaces.place();
    const visit = registrations.visit();
    let refused: Set<string> | undefined;
    let carried: readonly string[] = [];
    let represented: readonly PendingFollow[] = [];
    let opening = roleTopicFollows.role();
    let contributed: readonly string[] = [];
    let proof: string | undefined;
    try {
      proof = registrationProof.current(registeringFor);
    } catch {
      logger.warn("envoy: could not read the session's registration proof file");
    }
    const asking =
      vars.relay?.sessionID === registeringFor && vars.relay.subscription !== undefined
        ? vars.relay
        : undefined;
    const role = registrationState.heldRole();
    const roles = role === undefined ? [] : [role];
    return await registerWithRelay({
      relay: asking?.delivery,
      relayMissing:
        relayMissing ??
        (asking !== undefined
          ? undefined
          : vars.relay?.sessionID === registeringFor && vars.relay.missing !== undefined
            ? vars.relay.missing
            : vars.passFailure?.sessionID === registeringFor
              ? vars.passFailure.text
              : undefined),
      ownAgentSubject: legacyAgentSubject(registeringFor),
      followed: () => {
        try {
          checkOpeningForCapture(registeringFor);
        } catch (error) {
          if (
            refused !== undefined &&
            refused.size > 0 &&
            registeringFor === vars.sessionID &&
            visit === registrations.visit()
          ) {
            replaceProjectRefusals({
              owner: registeringFor,
              visit,
              subjects: new Set([...(refusalScope(registeringFor)?.subjects ?? []), ...refused]),
              applied: false,
            });
          }
          throw error;
        }
        refused = undefined;
        return registrationFollows();
      },
      subagentTopics: () => directSubagents.keys(),
      roles,
      outage: inboundOutage,
      counts: sent.counts,
      send: (topics, delivery) => {
        const acceptedSubjects = [...topics];
        for (const subject of followed) {
          if (reachesPrivateStreamSubject(legacyAgentSubject(registeringFor), subject, roles))
            acceptedSubjects.push(subject);
        }
        carried = acceptedSubjects;
        opening = roleTopicFollows.role();
        const offered =
          opening?.sessionID === registeringFor
            ? roleTopicFollows
                .subjects()
                .filter((subject) => followed.has(subject) && acceptedSubjects.includes(subject))
            : [];
        contributed = offered.length > 0 && projectionCurrent(registeringFor) ? offered : [];
        represented = [...pendingFollows].filter((pending) => pending.visit === visit);
        return send({
          sessionID: registeringFor,
          directory: vars.sessionDirectory,
          ...(proof === undefined ? {} : { registrationProof: proof }),
          topics,
          exactTopics: vars.hasRelayedSubagentTopics,
          port: 0,
          title: vars.activeSessionContext?.sessionManager.getSessionName?.() ?? "",
          capabilities:
            REGISTRATION_CAPABILITIES[
              sideTurn(vars.activeSessionContext) === undefined ? "withoutBtw" : "withBtw"
            ][pi.sendUserInput === undefined ? "modes" : "withShell"],
          driving: false,
          selfSubscribed: true,
          plugin: { name: packageName, version: packageVersion },
          delivery,
          ...(place === undefined ? {} : { place }),
          fenced: sent.fenced,
        });
      },
      answered: (result) => {
        if (
          result.registrationProofOrder !== undefined &&
          !vars.shuttingDown &&
          registeringFor === vars.sessionID &&
          registeringFor === vars.activeSessionContext?.sessionManager.getSessionId() &&
          result.session_id === registeringFor
        ) {
          try {
            registrationProof.record(
              registeringFor,
              result.registrationProof,
              result.registrationProofOrder
            );
          } catch {
            logger.warn("envoy: could not update the session's registration proof file");
          }
        }
        if (asking !== undefined) takeDeliveryAnswer(registeringFor, asking, result);
        if (
          !vars.shuttingDown &&
          opening !== undefined &&
          registeringFor === vars.sessionID &&
          hostSessionID() === registeringFor &&
          visit === registrations.visit() &&
          witnessMatches(
            registeringFor,
            opening,
            visit,
            recordedRole(
              registeringFor,
              vars.activeSessionContext?.sessionManager.getBranch?.() ?? []
            )
          )
        ) {
          const subjects = roleTopicFollows
            .subjects()
            .filter((subject) => contributed.includes(subject));
          if (subjects.length > 0) saveOpening(registeringFor, opening.role, subjects, "merge");
        }
        invalidateRecovery(registeringFor);
        settlePendingFollows(represented, carried, true);
      },
      drop: (topics, reason) => {
        const operations = new Set(represented);
        for (const [pending, dropped] of pendingSubscriptions) {
          dropped.push(...topics);
          operations.add(pending);
        }
        settlePendingFollows([...operations], topics, false);
        invalidateRecovery(registeringFor);
        if (vars.sessionID !== registeringFor) return;
        refused ??= new Set<string>();
        for (const topic of topics) refused.add(topic);
        refuseOpeningSubjects(registeringFor, topics);
        const stillFollowed = topics.filter(dropFollow);
        for (const topic of topics) directSubagents.delete(legacyTwin(topic) ?? topic);
        for (const target of subagentTargets) {
          for (const topic of topics) target.topics.delete(topic);
        }
        if (stillFollowed.length === 0) return;
        ledgerFollowedChanged().catch((error: unknown) => {
          logger.warn(
            "envoy: the topics the listener refused stay in the ledger until it is written next",
            { error: messageFor(error) }
          );
        });
        notify(
          vars.activeSessionContext,
          `envoy: the listener refused ${stillFollowed.join(", ")} for this session's projects (${reason}); the session no longer follows them`,
          "warning"
        );
        sendNotice(refusedTopicsNoticeText(stillFollowed, reason));
      },
      log: (line) => logger.warn(`envoy: ${line}`),
      stopping: () => vars.shuttingDown || sent.fenced(),
    });
  };

  const sendRegistration = (
    send: (input: RegistrationInput) => Promise<SubscribeResult>,
    sent: RegistrationSend,
    relayMissing?: string
  ): Promise<SubscribeResult> => {
    const id = vars.sessionID;
    const removing = childRemovalsOnWire.get(id);
    if (removing === undefined) return sendRegistrationNow(send, sent, relayMissing);
    return removing.then(() => {
      if (vars.shuttingDown || !sessionOpen(id)) throw new RegistrationStoppingError();
      sent.check();
      return sendRegistrationNow(send, sent, relayMissing);
    });
  };

  const registerSession = () => registrations.register();
  later.registerSession = registerSession;

  return {
    sessionRole,
    sessionRoleSession,
    roleTopics,
    clearSavedOpening,
    endHostOpenings,
    observeOpening,
    contradictOpening,
    roleTopicFollows,
    heldTopicsOpen,
    heldTopicsWithheld,
    roleReady,
    heldRoleSubjects,
    projectionCurrent,
    movedProjectionCurrent,
    admittedProjectionSubjects,
    noSurvivingSubjects,
    removableRoleSubjects,
    roleRemovalShortKeys,
    openingDecisionCurrent,
    openingWants,
    sessionRoleElsewhere,
    sessionRoleRefusal,
    requireSessionRoleFor,
    registrationState,
    deregisterSession,
    registrations,
    tmuxPlaces,
    sendRegistration,
    registerSession,
  };
}

type RegistrationPart = ReturnType<typeof installRegistration>;

function installDispatchTitle(scope: EnvoyExtensionSetup) {
  const { logger } = scope;
  let writtenTitle: { readonly sessionID: string; readonly title: string } | undefined;
  const writeDispatchTitle = (context: SessionContext): void => {
    const id = process.env.DISPATCH_SESSION_ID;
    if (id === undefined || id === "") return;
    const title = context.sessionManager.getSessionName?.() ?? "";
    if (title === "") return;
    if (writtenTitle?.sessionID === id && writtenTitle.title === title) return;
    writeSessionTitle(dispatchSessionDirectory(process.env, id), title);
    writtenTitle = { sessionID: id, title };
  };

  const dispatchTitleWriter = (): ((context: SessionContext) => void) => {
    let notified = false;
    return (context: SessionContext): void => {
      try {
        writeDispatchTitle(context);
      } catch (error) {
        if (notified) return;
        notified = true;
        logger.warn(
          `envoy: could not write the session title for the dispatch command (${messageFor(error)}); the dispatch command's writes carry no session title`
        );
      }
    };
  };

  return { dispatchTitleWriter };
}

type DispatchTitlePart = ReturnType<typeof installDispatchTitle>;

function rebindDispatchSession(
  scope: Pick<DispatchSessionPart, "bindDispatchSession"> & { readonly host: string }
): void {
  const { bindDispatchSession, host } = scope;
  if ((process.env.DISPATCH_SESSION_ID ?? "") !== host) {
    bindDispatchSession(host);
    procmgr.refreshShellConfigCache();
  }
}

function leaveAgentStream(
  scope: Pick<AgentStreamPublishersPart, "pruneAgentStreams"> &
    Pick<AgentStreamPart, "forgetAgentStreamContext"> & {
      readonly vars: EnvoyExtensionState;
      readonly host: string;
    }
): void {
  const { vars, pruneAgentStreams, forgetAgentStreamContext, host } = scope;
  if (vars.agentStreamControlSession !== "" && vars.agentStreamControlSession !== host) {
    vars.agentStreamControl?.unsubscribe();
    vars.agentStreamControl = undefined;
    pruneAgentStreams(host);
    vars.agentStreamControlSession = "";
    vars.agentStreamViewerAttached = false;
    vars.agentStreamCommandsRefreshedOnWatchAt = -Infinity;
    forgetAgentStreamContext();
  }
}

function agentStreamControlClosed(scope: {
  readonly vars: EnvoyExtensionState;
  readonly host: string;
}): boolean {
  const { vars, host } = scope;
  return vars.agentStreamControlSession === host && vars.agentStreamControl === undefined;
}

function installReconcile(
  scope: EnvoyExtensionSetup &
    EnvoyClientPart &
    SessionRestorePart &
    DispatchSessionPart &
    InboundDialPart &
    UnwrittenFramesPart &
    DeliveryPart &
    AgentStreamPublishersPart &
    AgentStreamPart &
    RegistrationPart &
    DispatchTitlePart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    notify,
    publishedInterface,
    inbound,
    requireEnvoy,
    passDeadlineMs,
    continues,
    continuedBy,
    notifiedSessions,
    restoreLocalSessionState,
    bindDispatchSession,
    heldSessions,
    unwritten,
    followed,
    pendingSubagentRemovals,
    pendingFollows,
    invalidateRecovery,
    refusalScope,
    projectRefused,
    consumeProjectRefusals,
    childTopicHeld,
    parentTopicHeld,
    registrationFollows,
    followNew,
    dropFollow,
    owe,
    acceptedFollows,
    disown,
    unfollow,
    ledger,
    owedFollows,
    leftRecords,
    sessionRecord,
    liveFollowRights,
    ledgerFollowedChanged,
    openRelay,
    closeRelay,
    pruneAgentStreams,
    forgetAgentStreamContext,
    watchAgentStream,
    sessionRole,
    sessionRoleSession,
    roleTopics,
    clearSavedOpening,
    endHostOpenings,
    observeOpening,
    contradictOpening,
    roleTopicFollows,
    heldTopicsWithheld,
    roleReady,
    heldRoleSubjects,
    admittedProjectionSubjects,
    noSurvivingSubjects,
    removableRoleSubjects,
    roleRemovalShortKeys,
    openingDecisionCurrent,
    openingWants,
    sessionRoleElsewhere,
    sessionRoleRefusal,
    registrationState,
    registrations,
    sendRegistration,
    registerSession,
    dispatchTitleWriter,
  } = scope;
  const inTopicTurns: EnvoyExtensionLater["inTopicTurns"] = (...args) =>
    later.inTopicTurns(...args);
  const releaseSubagentInterests: EnvoyExtensionLater["releaseSubagentInterests"] = (...args) =>
    later.releaseSubagentInterests(...args);
  const carriesSession: EnvoyExtensionLater["carriesSession"] = (...args) =>
    later.carriesSession(...args);
  let heartbeatRegistered = false;
  const ensureHeartbeat = (context: SessionContext): void => {
    if (heartbeatRegistered) return;
    let heartbeatOutageNotified = false;
    let stallNotified = false;
    let registrationFailed = false;
    let healing = false;
    let refreshing = false;
    const writeHeartbeatTitle = dispatchTitleWriter();
    const noteStall = (detail: string): void => {
      if (stallNotified) return;
      stallNotified = true;
      logger.warn("envoy: reconcile pass stalled", {
        detail,
        sessionID: context.sessionManager.getSessionId(),
      });
      notify(
        context,
        `envoy: a reconcile pass has stalled (${detail}); the session registration is being refreshed on its own, and recovers once the pass settles`,
        "warning"
      );
    };
    const tick = (fromRetry: boolean): void => {
      if (vars.shuttingDown) return;
      if (context.sessionManager.getSessionId() === "") return;
      writeHeartbeatTitle(context);
      unwritten.handBackWithdrawn();
      if (healing) {
        const refreshMs = requireEnvoy().settings.heartbeatMs;
        if (refreshing || registrationState.registrationFresherThan(vars.sessionID, refreshMs))
          return;
        noteStall(
          "a pass has not settled a whole refresh interval after the last accepted registration"
        );
        const refreshingSession = vars.sessionID;
        refreshing = true;
        void registerSession()
          .then(
            (result) =>
              logger.info("envoy: registration refreshed after reconcile pass stalled", {
                sessionID: result.session_id,
                topics: result.topics,
              }),
            (error: unknown) =>
              logger.warn("envoy: registration refresh failed after reconcile pass stalled", {
                sessionID: refreshingSession,
                ...(error instanceof EnvoyApiError ? { status: error.details.status } : {}),
                error: messageFor(error),
              })
          )
          .finally(() => {
            refreshing = false;
          });
        return;
      }
      healing = true;
      const settleHeartbeat = registrations.heartbeatBegan();
      let registrationReachedNothing = false;
      const afterOutage = registrationFailed;
      const settled = (decided: boolean) => {
        if (decided) registrationFailed = false;
        heartbeatOutageNotified = false;
        stallNotified = false;
        settleHeartbeat();
      };
      void reconcile(context, { heartbeat: true, afterOutage })
        .then(
          async (decided) => {
            settled(decided);
            if (pendingSubagentRemovals.size === 0) return;
            const parentID = vars.sessionID;
            const topics = [...pendingSubagentRemovals];
            await inTopicTurns(
              topics,
              () => releaseSubagentInterests(parentID, topics),
              later.sharedInterestTurns
            ).catch((error: unknown) =>
              logger.warn("envoy: could not release stopped subagent interests", {
                error: messageFor(error),
              })
            );
          },
          (error: unknown) => {
            if (error instanceof InboundError) return settled(error.decided);
            if (taskWasAbandoned(error)) {
              registrationFailed = true;
              noteStall(messageFor(error));
              return;
            }
            if (error instanceof RegistrationError) {
              registrationFailed = true;
              registrationReachedNothing = error.cause instanceof EnvoyUnreachedError;
            }
            throw error instanceof RegistrationError ? error.cause : error;
          }
        )
        .catch((error) => {
          if (vars.shuttingDown) return;
          if (!fromRetry) registrations.heartbeatFailed(registrationReachedNothing);
          if (heartbeatOutageNotified) return;
          heartbeatOutageNotified = true;
          notify(
            context,
            `envoy: registry heartbeat failed (${messageFor(error)}); ${registrations.retryingText("retrying at the next heartbeat")}`,
            "warning"
          );
        })
        .finally(() => {
          healing = false;
        });
    };
    vars.extraTick = () => tick(true);
    context.setInterval(() => tick(false), requireEnvoy().settings.heartbeatMs);
    heartbeatRegistered = true;
  };
  later.ensureHeartbeat = ensureHeartbeat;

  const sessionTopics = (
    id: string,
    entries: readonly unknown[],
    registered: readonly string[]
  ) => {
    const written = newestReplayState(entries);
    const cancelled = leftRecords.get(id)?.cancelled;
    const state =
      cancelled === undefined || cancelled.size === 0
        ? written
        : {
            ...written,
            topics: (written?.topics ?? []).filter((topic) => !cancelled.has(topic)),
            unfollowed: [...new Set([...(written?.unfollowed ?? []), ...cancelled])],
          };
    const remembered = [
      ...rememberedTopics(state?.topics).map(normalizeSubscriptionTopic),
      ...acceptedFollows(id),
    ];
    const own = new Set(remembered);
    const agentSubject = legacyAgentSubject(id);
    const controllerRetires = publishedInterface?.roleClaim.controllerProcess === true;
    const fate = (topic: string): "lane" | "role" | "retired" | "follow" =>
      topic === agentSubject || topic.startsWith(ROLE_TOPIC_PREFIX)
        ? "lane"
        : own.has(topic)
          ? "follow"
          : roleTopics.names(topic)
            ? "role"
            : controllerRetires &&
                (topic.startsWith(GITHUB_TOPIC_PREFIX) || controllerSlackMention(topic))
              ? "retired"
              : "follow";
    const fates = new Map(
      [...new Set([...registered, ...remembered])].map((topic) => [topic, fate(topic)] as const)
    );
    const notRememberedAsOwn = new Set(state?.unfollowed);
    const follows = (topic: string, released: readonly string[]): boolean =>
      fates.get(topic) === "follow" &&
      !cancelled?.has(topic) &&
      !released.includes(topic) &&
      !(notRememberedAsOwn.has(topic) && !own.has(topic)) &&
      !(childTopicHeld(topic) && !parentTopicHeld(topic, own) && !parentTopicHeld(topic));
    return { state, own, fates, follows };
  };

  const restartFollows = (previousSessionID: string, context: SessionContext): void => {
    if (previousSessionID !== "") invalidateRecovery(previousSessionID);
    const held = registrationState.heldRole();
    const continues = registrationState.holdContinues(
      vars.sessionID,
      held !== undefined && sessionRoleElsewhere(vars.sessionID, held)
        ? null
        : recordedRole(vars.sessionID, context.sessionManager.getBranch?.() ?? []),
      continuedBy(vars.sessionID)
    );
    const agentPrefix = legacyAgentSubject("");
    const sessionAgents = [...followed].filter(
      (subject) =>
        subject.startsWith(agentPrefix) && knownSessions.has(subject.slice(agentPrefix.length))
    );
    if (previousSessionID !== "") {
      const saved = leftRecords.get(previousSessionID);
      const cancelled = saved?.cancelled ?? new Set<string>();
      const own = new Set(ledger?.state().topics.filter((subject) => !cancelled.has(subject)));
      const accepted = owedFollows.get(previousSessionID);
      leftRecords.set(previousSessionID, {
        ...sessionRecord(previousSessionID),
        local: new Set(
          [...followed].filter(
            (subject) =>
              (own.has(subject) || accepted?.has(subject)) &&
              !roleTopics.names(subject) &&
              !registrationState.isRoleBound(subject) &&
              !sessionAgents.includes(subject) &&
              reachesPrivateStreamSubject(
                legacyAgentSubject(previousSessionID),
                subject,
                held === undefined ? [] : [held]
              )
          )
        ),
        own,
        cancelled,
      });
    }
    const heldID = registrationState.holdSessionID();
    const heldSubjects = heldID === undefined ? [] : heldRoleSubjects(heldID);
    const kept = [
      ...sessionAgents,
      ...(continues ? heldSubjects : []),
      ...registrationState.pluginRoleSubjects(),
    ].filter((subject) => followed.has(subject));
    followed.clear();
    for (const subject of leftRecords.get(vars.sessionID)?.local ?? []) {
      if (!roleTopics.names(subject)) followed.add(subject);
    }
    for (const subject of [...kept, ...acceptedFollows(vars.sessionID)]) followed.add(subject);
  };
  later.restartFollows = restartFollows;

  const followRecordedTopics = (entries: readonly unknown[]): void => {
    if (!leftRecords.has(vars.sessionID)) return;
    const { fates, follows } = sessionTopics(vars.sessionID, entries, []);
    for (const topic of fates.keys()) {
      if (follows(topic, []) && expandableSubscriptionTopic(topic)) followNew(topic);
    }
  };
  later.followRecordedTopics = followRecordedTopics;

  const recoverRegisteredInterests = async (handle: TaskHandle): Promise<void> => {
    const id = vars.sessionID;
    handle.check();
    const recovery = { owner: id, invalidated: false };
    vars.recoveringInterests = recovery;
    vars.interestRowCheck = id;
    const record = sessionRecord(id);
    let refreshing = false;
    let addressed: ProjectRefusalTransfer | undefined;
    const current = (): boolean => {
      handle.check();
      return !recovery.invalidated;
    };
    try {
      refresh: for (;;) {
        refreshing ||= recovery.invalidated;
        recovery.invalidated = false;
        addressed = refusalScope(id);
        const registry = await handle.readInterest(id);
        if (!current()) continue;
        if (refreshing && !registry.known) {
          throw new Error("Envoy could not refresh interests after ownership changed");
        }
        const { topics: registered, shortKeys } = registrySubscriptionTopics(
          registry.known ? registry.row?.topics : undefined
        );
        const branch = vars.activeSessionContext?.sessionManager.getBranch?.() ?? [];
        const roleAtRead = recordedRole(id, branch);
        const wanted = await desiredRole(
          handle,
          id,
          branch,
          registry.known ? (registry.row ?? false) : false
        );
        if (!current()) continue;
        let restoreOpening = false;
        let holderKnown = false;
        if (typeof wanted === "string") {
          const holder = await handle.readRoleHolder(wanted);
          if (!current()) continue;
          holderKnown = holder.known;
          const knownOtherHolder =
            holder.known && holder.holder !== undefined && holder.holder !== id;
          const left = leftRecords.get(id);
          const preservesOpening =
            !holder.known &&
            registry.known &&
            left?.opening !== undefined &&
            left.opening.contradicted !== true &&
            listenerRoleKey(left.opening.role) === listenerRoleKey(wanted) &&
            expandSubscriptionTopics(roleTopics.topicsFor(wanted)).every(
              (subject) => left.opening?.subjects.has(subject) && registered.includes(subject)
            );
          if (holder.known) {
            if (!knownOtherHolder) observeOpening(id, wanted);
            else contradictOpening(id, wanted);
            recovery.invalidated = false;
          }
          restoreOpening =
            (holder.known && (holder.holder === undefined || holder.holder === id)) ||
            preservesOpening ||
            (!holder.known && heldTopicsWithheld(id, wanted));
        }
        if (registry.known) {
          vars.shortRegistry =
            shortKeys === undefined ? undefined : { sessionID: id, keys: shortKeys };
        }
        let { state, own, fates, follows } = sessionTopics(
          id,
          vars.activeSessionContext?.sessionManager.getEntries() ?? [],
          registered
        );
        if (refreshing && registry.known) {
          const releasedTopics =
            state?.unfollowed?.filter(
              (topic) => !registered.includes(topic) && !shortKeys?.has(topic)
            ) ?? [];
          const releasedKeys =
            state?.unreleasedShortKeys?.filter(
              (key) => shortKeys?.get(normalizeSubscriptionTopic(key)) !== key
            ) ?? [];
          if (releasedTopics.length > 0 || releasedKeys.length > 0) {
            if (!current()) continue;
            await ledger?.released(releasedTopics, releasedKeys);
            if (!current()) continue;
            ({ state, own, fates, follows } = sessionTopics(
              id,
              vars.activeSessionContext?.sessionManager.getEntries() ?? [],
              registered
            ));
          }
        }
        const opening =
          restoreOpening && typeof wanted === "string"
            ? roleTopicFollows.prepare(
                wanted,
                id,
                registrationState.holdTopicsAuthorized(id, wanted) &&
                  registrationState.holdContinues(id, roleAtRead, continuedBy(id))
                  ? "continuing"
                  : "unconfirmed"
              )
            : undefined;
        const openingSubjects = opening?.subjects ?? [];
        const retired = registered.filter(
          (topic) => fates.get(topic) === "retired" && !childTopicHeld(topic)
        );
        if (retired.length > 0) {
          await inTopicTurns(
            expandSubscriptionTopics(retired),
            async () => {
              if (!current()) return;
              const removal = expandSubscriptionTopics(retired).filter(
                (topic) =>
                  !parentTopicHeld(topic, own) && !parentTopicHeld(topic) && !childTopicHeld(topic)
              );
              if (removal.length === 0) return;
              await handle.unregisterTopics(
                id,
                removal,
                {
                  failed: "envoy: could not unregister a resumed controller's stale topics",
                  busUnanswered: busUnansweredRemoval("a resumed controller's stale topics"),
                },
                { exactTopics: true, shortRegistryKeys: shortKeys }
              );
            },
            later.sharedInterestTurns
          );
          if (!current()) continue;
        }
        const released = releasedOnResume(
          [
            ...registered.filter((topic) => !retired.includes(topic)),
            ...(shortKeys === undefined ? [] : expandSubscriptionTopics([...shortKeys.keys()])),
          ],
          state,
          registrationFollows()
        ).filter(
          (topic) =>
            !openingSubjects.includes(topic) &&
            !parentTopicHeld(topic, own) &&
            !parentTopicHeld(topic) &&
            !childTopicHeld(topic)
        );
        const pendingShortKeys = registry.known ? state?.unreleasedShortKeys : undefined;
        if (released.length > 0 || (pendingShortKeys?.length ?? 0) > 0) {
          const exactShortKeys = shortKeysForRetry(pendingShortKeys, shortKeys);
          await inTopicTurns(
            [...released, ...exactShortKeys.map(normalizeSubscriptionTopic)],
            async () => {
              if (!current()) return;
              const removal = released.filter(
                (topic) =>
                  !parentTopicHeld(topic, own) && !parentTopicHeld(topic) && !childTopicHeld(topic)
              );
              const needsRelease = removal.length > 0 || exactShortKeys.length > 0;
              if (
                needsRelease &&
                !(await handle.unregisterTopics(
                  id,
                  removal,
                  {
                    failed:
                      "envoy: could not release the topics this session unfollowed; the next resume releases them",
                    busUnanswered: busUnansweredRemoval("the topics this session unfollowed"),
                  },
                  { exactTopics: true, shortRegistryKeys: shortKeys, exactShortKeys }
                ))
              ) {
                return;
              }
              if (!current()) return;
              for (const topic of removal) shortKeys?.delete(topic);
              for (const key of exactShortKeys) shortKeys?.delete(normalizeSubscriptionTopic(key));
              if (needsRelease || (pendingShortKeys?.length ?? 0) > 0)
                await ledger?.released(removal, pendingShortKeys);
            },
            later.sharedInterestTurns
          );
          if (!current()) continue;
        }
        const provisional = new Set<string>();
        for (const pending of pendingFollows) {
          if (pending.owner === id) {
            for (const subject of pending.accepted) provisional.add(subject);
          }
        }
        for (const subject of [...(state?.topics ?? []), ...(owedFollows.get(id) ?? [])])
          provisional.delete(subject);
        for (const topic of fates.keys()) {
          if (!current()) continue refresh;
          if (!follows(topic, released) || projectRefused(id, topic)) continue;
          await handle.subscribe(topic);
          if (!current()) continue refresh;
          owe(
            id,
            expandSubscriptionTopics([topic]).filter((subject) => !provisional.has(subject))
          );
          if (openingWants(id, topic)) roleTopicFollows.claimOwn(topic);
        }
        if (opening !== undefined) {
          if (!current()) continue;
          const eligible = (): boolean => {
            if (!current()) return false;
            if (opening.current()) return true;
            invalidateRecovery(id);
            return false;
          };
          const cleanup = [...new Set([...record.cleanup, ...opening.dropped])].filter(
            (subject) => !openingSubjects.includes(subject)
          );
          if (cleanup.length > 0)
            await dropRoleSubjects(handle, id, cleanup, new Set(openingSubjects), eligible);
          if (!eligible()) continue;
          if (!opening.commit()) continue;
          const installed = roleTopicFollows.role();
          if (installed !== undefined) {
            vars.projectionWitness = {
              role: installed.role,
              sessionID: installed.sessionID,
              visit: registrations.visit(),
              recordedRole: roleAtRead,
              subjects: new Set(roleTopicFollows.subjects()),
            };
          }
          for (const subject of openingSubjects) record.cleanup.delete(subject);
          recovery.invalidated = false;
        } else {
          if (record.cleanup.size > 0) {
            await dropRoleSubjects(handle, id, [...record.cleanup], noSurvivingSubjects, current);
            if (!current()) continue;
          }
          const opened = roleTopicFollows.role();
          if (
            opened?.sessionID === id &&
            registrationState.heldRole() === undefined &&
            (registry.known || !openingDecisionCurrent(id))
          ) {
            const rights = liveFollowRights(id);
            for (const subject of roleTopicFollows.close()) {
              if (!rights.has(subject)) dropFollow(subject);
            }
          }
          if (registry.known && !holderKnown && typeof wanted === "string")
            clearSavedOpening(id, wanted);
        }
        if (!current()) continue;
        roleRowCheck = id;
        vars.interestRowCheck = registry.known && record.cleanup.size === 0 ? "" : id;
        return;
      }
    } finally {
      if (vars.recoveringInterests === recovery) vars.recoveringInterests = undefined;
      if (addressed !== undefined && refusalScope(id) === addressed && handle.acting())
        addressed.applied = true;
    }
  };
  let roleRowCheck = "";

  const dropRoleSubjects = async (
    handle: TaskHandle,
    host: string,
    subjects: readonly string[],
    surviving: ReadonlySet<string>,
    current?: () => boolean
  ): Promise<boolean> => {
    if (current !== undefined && !current()) return false;
    const cleanup =
      current === undefined || subjects.length === 0
        ? leftRecords.get(host)?.cleanup
        : sessionRecord(host).cleanup;
    if (current !== undefined) for (const subject of subjects) cleanup?.add(subject);
    const expanded = expandSubscriptionTopics(subjects);
    const localRemoved = removableRoleSubjects(
      vars.sessionID,
      expanded,
      host === vars.sessionID ? surviving : admittedProjectionSubjects(vars.sessionID),
      "parent"
    );
    const selected = removableRoleSubjects(host, expanded, surviving, "listener");
    for (const subject of localRemoved) dropFollow(subject);
    return await inTopicTurns(
      expanded,
      async () => {
        handle.check();
        if (current !== undefined && !current()) return false;
        const removed = removableRoleSubjects(
          host,
          selected,
          current === undefined ? admittedProjectionSubjects(host) : surviving,
          "listener"
        );
        if (removed.length === 0) {
          for (const subject of [...subjects, ...expanded]) cleanup?.delete(subject);
          return false;
        }
        const removedAtListener = await handle.unregisterTopics(
          host,
          removed,
          {
            failed:
              "envoy: could not unregister the role topics of a role this session does not hold",
            busUnanswered: busUnansweredRemoval(
              "the role topics of a role this session does not hold"
            ),
          },
          {
            exactTopics: true,
            shortRegistryKeys: roleRemovalShortKeys(host, removed),
          }
        );
        handle.check();
        const unfinished = removedAtListener
          ? []
          : removableRoleSubjects(host, removed, surviving, "listener");
        if (unfinished.length > 0 && current !== undefined) {
          for (const subject of unfinished) cleanup?.add(subject);
          vars.interestRowCheck = host;
          throw new Error("Envoy could not finish the previous role opening's cleanup");
        }
        if (current !== undefined && !current()) return false;
        for (const subject of [...subjects, ...expanded]) cleanup?.delete(subject);
        return removed.some((subject) => followed.has(subject) || childTopicHeld(subject));
      },
      later.sharedInterestTurns
    );
  };

  interface RoleDecision {
    readonly role: string | undefined;
    readonly revision: number;
  }
  const settleRoleTopics = async (
    handle: TaskHandle,
    host: string,
    decision: RoleDecision | undefined
  ): Promise<void> => {
    const row = roleRowCheck === host ? await handle.readInterest(host) : undefined;
    handle.check();
    if (decision !== undefined && decision.revision !== registrationState.roleDecisionRevision())
      return;
    const opened = roleTopicFollows.role();
    if (decision !== undefined) endHostOpenings(host, decision.role);
    if ((leftRecords.get(host)?.cleanup.size ?? 0) > 0) return;
    const unregister = new Set<string>();
    if (
      opened !== undefined &&
      registrationState.heldRole() === undefined &&
      (opened.sessionID !== host ||
        (decision !== undefined &&
          (decision.role === undefined ||
            listenerRoleKey(opened.role) !== listenerRoleKey(decision.role))))
    ) {
      for (const subject of roleTopicFollows.close()) unregister.add(subject);
    }
    if (row?.known === true) {
      roleRowCheck = "";
      for (const topic of row.row?.topics ?? []) {
        if (roleTopics.names(topic) && !followed.has(topic)) unregister.add(topic);
      }
    }
    const baseLeft = await dropRoleSubjects(
      handle,
      host,
      [...unregister],
      admittedProjectionSubjects(host)
    );
    if (baseLeft || roleTopicFollows.owed()) {
      await registerAgain(handle, host, "the subjects the session follows");
    }
  };

  const transcriptRoleRecord = (branch: readonly unknown[]): RoleClaimEntry["data"] | undefined =>
    branch.findLast(isRoleClaimEntry)?.data;
  later.transcriptRoleRecord = transcriptRoleRecord;

  const launchRoleOver = (
    id: string,
    record: RoleClaimEntry["data"] | undefined
  ): string | undefined => {
    if (sessionRole === undefined || id !== sessionRoleSession || record === undefined) {
      return undefined;
    }
    if (record.role !== null && listenerRoleKey(record.role) === listenerRoleKey(sessionRole)) {
      return undefined;
    }
    const movedUnderLaunch =
      record.session_id === id &&
      record.launch_role !== undefined &&
      listenerRoleKey(record.launch_role) === listenerRoleKey(sessionRole);
    if (movedUnderLaunch) return undefined;
    const held = registrationState.heldRole();
    return held !== undefined && listenerRoleKey(held) === listenerRoleKey(sessionRole)
      ? held
      : sessionRole;
  };

  const recordedRole = (id: string, branch: readonly unknown[]): string | null | undefined => {
    const record = transcriptRoleRecord(branch);
    if (record === undefined) return undefined;
    const mayAct = mayActOnRoleRecord(
      record.client_instance_id,
      registrationState.clientInstanceID,
      registrationState.heldRole() !== undefined
    );
    if (!mayAct) return undefined;
    return launchRoleOver(id, record) ?? record.role;
  };
  later.recordedRole = recordedRole;

  const ROLE_READ_FAILED = Symbol("the role read failed");

  const desiredRole = async (
    handle: TaskHandle,
    id: string,
    branch: readonly unknown[],
    rows: boolean | Interest | undefined
  ): Promise<string | undefined | typeof ROLE_READ_FAILED> => {
    const want = (role: string) => {
      const refused = registrationState.refusalFor(id);
      if (refused !== undefined && listenerRoleKey(refused) === listenerRoleKey(role))
        return undefined;
      return sessionRoleRefusal(id, role) === undefined ? role : undefined;
    };
    const record = transcriptRoleRecord(branch);
    const recorded = recordedRole(id, branch);
    if (recorded === null) return undefined;
    if (recorded !== undefined) {
      return launchRoleOver(id, record) === recorded ? recorded : want(recorded);
    }
    const held = registrationState.heldRole();
    const holdID = registrationState.holdSessionID();
    const lineage = continuedBy(id);
    const heldHere =
      held !== undefined && holdID !== undefined && lineage.includes(holdID) ? held : undefined;
    if (heldHere !== undefined && record !== undefined) return want(heldHere);
    if (sessionRole !== undefined && sessionRoleRefusal(id, sessionRole) === undefined) {
      return sessionRole;
    }
    if (heldHere !== undefined) return want(heldHere);
    const laneRole = (row: Interest | undefined): string | undefined => {
      const topic = row?.topics.find((candidate) => candidate.startsWith(ROLE_TOPIC_PREFIX));
      return topic?.slice(ROLE_TOPIC_PREFIX.length);
    };
    if (rows !== true) {
      const lane = laneRole(rows === false ? undefined : rows);
      return lane === undefined ? undefined : want(lane);
    }
    let readFailed = false;
    for (const source of lineage) {
      const read = await handle.readInterest(source);
      handle.check();
      if (!read.known) {
        readFailed = true;
        continue;
      }
      const lane = laneRole(read.row);
      if (lane !== undefined) return want(lane);
    }
    return readFailed ? ROLE_READ_FAILED : undefined;
  };

  const tellIdChanged = (current: string): void => {
    const previous = continues.get(current);
    if (previous === undefined || previous === current || notifiedSessions.has(current)) return;
    notifiedSessions.add(current);
    const content = encode({
      envoy: {
        notice: "session id changed",
        previous_session_id: previous,
        session_id: current,
        detail:
          "This conversation now lives under a new session id. Any identity you shared earlier (envoy_whoami output, session ids named in messages) is stale, and peers using the old id cannot reach you. Re-run envoy_whoami before identifying yourself and re-announce the new id to peers you already introduced yourself to.",
      },
    });
    if (vars.shuttingDown) return;
    void pi.sendMessage(
      {
        customType: "envoy-message",
        content,
        display: true,
        details: LOCAL_ENVOY_NOTICE,
      },
      { deliverAs: "steer", triggerTurn: false }
    );
  };

  const noteMove = (host: string, reason?: { readonly kind: SessionSwitchReason | undefined }) => {
    if (host === "") return;
    if (vars.announced !== undefined && host === vars.announced.from) {
      if (reason !== undefined) vars.announced = undefined;
      return;
    }
    const from = vars.announced?.from ?? vars.sessionID;
    const told = vars.announced !== undefined || reason !== undefined;
    const kind = vars.announced !== undefined ? vars.announced.reason : reason?.kind;
    vars.announced = undefined;
    if (from !== "" && from !== host) {
      if (told) {
        if (carriesSession(kind)) continues.set(host, from);
        else continues.delete(host);
      } else if (!knownSessions.has(host)) {
        continues.set(host, from);
      }
      knownSessions.add(from);
      leftSessions.add(from);
    }
    knownSessions.add(host);
  };

  const knownSessions = new Set<string>();

  const leftSessions = new Set<string>();

  interface PassCause {
    readonly heartbeat?: boolean;
    readonly afterOutage?: boolean;
    readonly registeredSince?: number;
  }

  const reconcile = (context: SessionContext, cause: PassCause = {}): Promise<boolean> =>
    registrationState.passes
      .run((handle) => reconcileNow(context, cause, handle))
      .then((decided) => decided ?? false);

  const reconcileNow = async (
    context: SessionContext,
    cause: PassCause,
    handle: TaskHandle
  ): Promise<boolean> => {
    if (vars.shuttingDown) return false;
    const host = context.sessionManager.getSessionId();
    noteMove(host);
    if (vars.sessionID !== host) restoreLocalSessionState(context);
    handle.actFor(host);
    if (registrationState.establishedFor() !== host) {
      rebindDispatchSession({ bindDispatchSession, host });
      tellIdChanged(host);
      if (host !== vars.lastHeard) vars.lastHeard = "";
    }
    for (const other of handle.forgetOtherAgentSessions(host)) {
      const subject = legacyAgentSubject(other);
      unfollow(subject);
      const owners = new Set([
        ...owedFollows.keys(),
        ...leftRecords.keys(),
        ...[...pendingFollows].map((pending) => pending.owner),
      ]);
      for (const owner of owners) disown(owner, [subject]);
      leftSessions.add(other);
    }
    if (vars.relay !== undefined && vars.relay.sessionID !== host) closeRelay();
    leaveAgentStream({ vars, pruneAgentStreams, forgetAgentStreamContext, host });
    if (host === "") {
      handle.markEstablished(host);
      ensureHeartbeat(context);
      return true;
    }
    let inboundFailure: unknown;
    const visit = registrations.visit();
    const opening = inbound && registrationState.inboundOpenVisit() !== visit;
    if (
      opening ||
      (inbound &&
        ((vars.relay?.sessionID === host && vars.relay.subscription === undefined) ||
          agentStreamControlClosed({ vars, host })))
    ) {
      try {
        if (opening) {
          handle.markAgentSessionOpen(host);
          const connected = await handle.connect();
          await connected.follow(followBoundMs(passDeadlineMs()));
          await handle.subscribe(legacyAgentSubject(host));
        }
        await openRelay(context, host, handle.connect);
        await watchAgentStream(host, handle.connect);
        if (opening) {
          if ((context.sessionManager.getBranch?.() ?? []).length > 0 || leftRecords.has(host)) {
            await recoverRegisteredInterests(handle);
          }
          handle.markInboundOpen(visit);
        }
      } catch (error) {
        inboundFailure = error;
      }
    }
    if (!opening && vars.interestRowCheck === host) {
      try {
        await recoverRegisteredInterests(handle);
      } catch (error) {
        inboundFailure ??= error;
      }
    }
    handle.check();
    if (owedFollows.has(host) || (leftRecords.get(host)?.cancelled.size ?? 0) > 0) {
      await ledgerFollowedChanged();
      handle.check();
    }
    const failureText =
      inboundFailure === undefined ? undefined : natsFailureReason(inboundFailure);
    vars.passFailure =
      failureText === undefined ? undefined : { sessionID: host, text: failureText };
    const refusals = refusalScope(host);
    const registration = await registrations
      .register({
        send: (sent) => sendRegistration(handle.register, sent, failureText),
        fence: () => {
          handle.check();
          if (
            cause.registeredSince !== undefined &&
            registrations.acceptedAfter(cause.registeredSince)
          ) {
            refuseStep("a registration of this session was accepted since its start began");
          }
        },
      })
      .then(
        () => undefined,
        (error: unknown) => ({ error })
      );
    consumeProjectRefusals(refusals, handle, host, registration);
    if (registration !== undefined && stepWasRefused(registration.error)) throw registration.error;
    handle.check();
    if (vars.shuttingDown) return false;
    if (registration === undefined) handle.markEstablished(host);
    ensureHeartbeat(context);

    const decision = await registrationState.roleMoves.run((move) =>
      settleRole(context, host, cause, registration === undefined, move)
    );
    handle.check();
    await settleRoleTopics(handle, host, decision);
    leftSessions.delete(host);
    for (const other of leftSessions) {
      if (heldSessions.has(other)) continue;
      forgetBrokerSession(other);
      leftSessions.delete(other);
    }
    if (registration !== undefined) {
      const refused = messageFor(registration.error);
      throw new RegistrationError(
        failureText === undefined || registration.error instanceof NoRelaySubjectError
          ? refused
          : `${refused}, because its relay subject could not be opened: ${failureText}`,
        { cause: registration.error }
      );
    }
    if (failureText !== undefined) {
      throw new InboundError(failureText, decision !== undefined);
    }
    return decision !== undefined;
  };

  let unsettledPredecessor:
    | { readonly host: string; readonly role: string; readonly previous: string }
    | undefined;
  const registerRoleTopics = async (handle: TaskHandle, host: string): Promise<void> => {
    if (roleTopicFollows.owed()) await registerAgain(handle, host, "the held role's topics");
  };
  const registerAgain = async (handle: TaskHandle, host: string, what: string): Promise<void> => {
    const refusals = refusalScope(host);
    try {
      await registrations.register({
        send: (sent) => sendRegistration(handle.register, sent),
        fence: handle.check,
      });
      consumeProjectRefusals(refusals, handle, host);
    } catch (error) {
      consumeProjectRefusals(refusals, handle, host, { error });
      handle.check();
      logger.warn(
        `envoy: ${what} were not registered; ${registrations.retryingText("the next heartbeat does it")}`,
        {
          role: registrationState.heldRole(),
          sessionID: host,
          error: messageFor(error),
        }
      );
    }
  };

  const settleRole = async (
    context: SessionContext,
    host: string,
    cause: PassCause,
    registered: boolean,
    handle: TaskHandle
  ): Promise<RoleDecision | undefined> => {
    handle.actFor(host);
    const branch = context.sessionManager.getBranch?.() ?? [];
    const settled = registrationState.roleSettledSession();
    const readRows = settled !== host && (branch.length > 0 || settled !== "");
    const read = await desiredRole(handle, host, branch, readRows);
    const roleUnknown = read === ROLE_READ_FAILED;
    const desired = roleUnknown ? undefined : read;
    const decide = (): RoleDecision => ({
      role: desired,
      revision: registrationState.roleDecisionRevision(),
    });
    const unheard = vars.lastHeard !== host;
    const held = registrationState.heldRole();
    if (
      held !== undefined &&
      (desired === undefined || listenerRoleKey(held) !== listenerRoleKey(desired))
    ) {
      await handle.handBackHeldRole(unheard);
    }
    if ((await handle.settleEndedHolds(desired)) && unheard && desired !== undefined) {
      handle.noteNoticesClosed(desired);
    }
    if (!registered) return undefined;
    if (desired === undefined) {
      if (roleUnknown) return undefined;
      handle.markRoleSettled(host);
      return decide();
    }
    const launched =
      sessionRole !== undefined &&
      listenerRoleKey(desired) === listenerRoleKey(sessionRole) &&
      host === sessionRoleSession;
    if (
      !launched &&
      !registrationState.holdIsUnconfirmed() &&
      registrationState.holdsRoleTopic(ROLE_TOPIC_PREFIX + desired) &&
      registrationState.holdSessionID() === host
    ) {
      handle.markRoleSettled(host);
      if (cause.heartbeat !== true) return decide();
      const checked = await handle.reassertRole(desired, cause.afterOutage === true);
      const { regain } = checked;
      if (vars.shuttingDown) return undefined;
      const regained = regain === undefined ? undefined : legionRoleClaimBridge().regained;
      if (regain !== undefined && regained !== undefined) {
        void Promise.resolve()
          .then(() => regained(desired, regain))
          .catch((error: unknown) => {
            logger.warn("envoy: role regain hook failed", {
              role: desired,
              reason: regain,
              error: messageFor(error),
            });
          });
      }
      return checked.decided ? decide() : undefined;
    }
    if (!inbound) {
      handle.markRoleSettled(host);
      return decide();
    }
    const holdID = registrationState.holdSessionID();
    let supersedes =
      registrationState.holdsRoleTopic(ROLE_TOPIC_PREFIX + desired) &&
      holdID !== undefined &&
      holdID !== ""
        ? holdID
        : undefined;
    if (
      !launched &&
      supersedes === undefined &&
      unsettledPredecessor?.host === host &&
      listenerRoleKey(unsettledPredecessor.role) === listenerRoleKey(desired)
    ) {
      supersedes = unsettledPredecessor.previous;
    }
    const lineage = continuedBy(host);
    if (!launched && supersedes === undefined && lineage.length > 1) {
      const named = await handle.readRoleHolder(desired);
      const holder = named.known ? named.holder : undefined;
      if (holder !== undefined && holder !== host && lineage.includes(holder)) supersedes = holder;
    }
    if (!roleReady(host, desired)) return undefined;
    let roleSettled = true;
    try {
      const claimed = await handle.claimRole(
        desired,
        launched ? {} : { soft: true, previousSessionID: supersedes }
      );
      if (
        unsettledPredecessor?.host === host &&
        listenerRoleKey(unsettledPredecessor.role) === listenerRoleKey(desired)
      ) {
        unsettledPredecessor = undefined;
      }
      if (claimed.claimed && unheard) handle.noteNoticesClosed(desired);
      const refused = registrationState.refusalFor(host);
      roleSettled =
        claimed.claimed ||
        (refused !== undefined && listenerRoleKey(refused) === listenerRoleKey(desired));
    } catch (error) {
      roleSettled = false;
      if (!launched && supersedes !== undefined) {
        unsettledPredecessor = { host, role: desired, previous: supersedes };
      }
      handle.check();
      logger.warn("envoy: role reclaim failed", {
        role: desired,
        sessionID: host,
        error: messageFor(error),
      });
    }
    await registerRoleTopics(handle, host);
    if (roleSettled) handle.markRoleSettled(host);
    return decide();
  };

  return { recordedRole, noteMove, reconcile, reconcileNow, registerRoleTopics };
}

type ReconcilePart = ReturnType<typeof installReconcile>;

function installRoleClaimBridge(
  scope: MarkLegionManagedPart &
    InboundDialPart &
    DeliveryPart &
    RoleClaimErrorsPart &
    BridgeStopGuardPart &
    RegistrationPart &
    ReconcilePart,
  vars: EnvoyExtensionState
) {
  const {
    markLegionManagedSession,
    requireInbound,
    followNew,
    dropFollow,
    sessionLeftDuringClaim,
    refuseClaimWhileStopping,
    refuseBridgeWhileStopping,
    requireSessionRoleFor,
    registrationState,
    registerSession,
    reconcile,
    registerRoleTopics,
  } = scope;
  const establishForBridge = (context: SessionContext): Promise<void> =>
    reconcile(context).then(
      () => undefined,
      (error: unknown) => {
        if (!(error instanceof InboundError)) throw error;
      }
    );

  const claim: LegionRoleClaim = async (
    targetSessionID,
    role,
    callerContext,
    replaces,
    retryState
  ) => {
    refuseBridgeWhileStopping(targetSessionID, role, "role claim");
    const context = callerContext ?? vars.activeSessionContext;
    if (context === undefined || context.sessionManager.getSessionId() !== targetSessionID) {
      throw new Error(`Envoy has no active session for Legion role claim: ${targetSessionID}`);
    }
    markLegionManagedSession(targetSessionID);
    requireInbound();
    requireSessionRoleFor(targetSessionID, role);
    if (registrationState.establishedFor() !== targetSessionID) {
      await establishForBridge(context);
    }
    refuseClaimWhileStopping(role);
    await registerSession();
    let claimAdopted = false;
    const claimed = await registrationState.roleMoves.run(
      async (handle) => {
        handle.actFor(targetSessionID);
        await handle.claimRole(role, {
          previousSessionID: replaces,
          ...(retryState ? { retryUnansweredConditionally: true, retryState } : {}),
        });
        await registerRoleTopics(handle, targetSessionID);
        return true;
      },
      (refusal) => {
        claimAdopted = refusal.claimAdopted;
      }
    );
    if (claimed === undefined) {
      refuseClaimWhileStopping(role);
      throw sessionLeftDuringClaim(targetSessionID, role, claimAdopted);
    }
  };

  const subscribeNoticeNow: LegionNoticeSubscription = async (
    targetSessionID,
    topic,
    callerContext,
    whileHolding
  ) => {
    refuseBridgeWhileStopping(targetSessionID, whileHolding, "notice subscription");
    const context = callerContext ?? vars.activeSessionContext;
    if (context === undefined || context.sessionManager.getSessionId() !== targetSessionID) {
      throw new Error(
        `Envoy has no active session for Legion notice subscription: ${targetSessionID}`
      );
    }
    requireInbound();
    if (registrationState.establishedFor() !== targetSessionID) {
      try {
        await establishForBridge(context);
      } catch (error) {
        refuseClaimWhileStopping(whileHolding);
        throw error;
      }
    }
    await registrationState.roleMoves.settled();
    refuseClaimWhileStopping(whileHolding);
    if (!registrationState.holdsRoleTopic(ROLE_TOPIC_PREFIX + whileHolding)) {
      throw new RoleNotHeldError(targetSessionID, whileHolding);
    }
    const marked = registrationState.markRoleBoundSubjects(
      expandSubscriptionTopics([topic]),
      whileHolding
    );
    const endsBefore = registrationState.roleEndCount();
    const followedHere = followNew(topic);
    try {
      await registerSession();
    } catch (error) {
      if (registrationState.roleEndCount() === endsBefore) {
        for (const subject of followedHere) dropFollow(subject);
        registrationState.unmarkRoleBoundSubjects(marked);
      }
      refuseClaimWhileStopping(whileHolding);
      throw error;
    }
  };

  return { claim, subscribeNoticeNow };
}

type RoleClaimBridgePart = ReturnType<typeof installRoleClaimBridge>;

function installTopicTurns(later: EnvoyExtensionLater) {
  const subscriptionTurns = new Map<string, Promise<void>>();
  const sharedInterestTurns = new Map<string, Promise<void>>();
  later.sharedInterestTurns = sharedInterestTurns;

  const inTopicTurns = <T>(
    topics: readonly string[],
    subscribe: () => Promise<T>,
    turns = subscriptionTurns
  ): Promise<T> => {
    topics = [...new Set(topics.map((topic) => legacyTwin(topic) ?? topic))];
    const before = topics.flatMap((topic) => {
      const turn = turns.get(topic);
      return turn === undefined ? [] : [turn];
    });
    const subscribing = before.length === 0 ? subscribe() : Promise.all(before).then(subscribe);
    for (const topic of topics) recordLatest(turns, topic, subscribing);
    return subscribing;
  };
  later.inTopicTurns = inTopicTurns;

  return { sharedInterestTurns, inTopicTurns };
}

type TopicTurnsPart = ReturnType<typeof installTopicTurns>;

function installRoleClaimInstance(
  scope: EnvoyExtensionSetup & HostSessionPart & RoleClaimBridgePart & TopicTurnsPart
) {
  const { publishedInterface, hostSessionID, claim, subscribeNoticeNow, inTopicTurns } = scope;
  const subscribeNotice: LegionNoticeSubscription = (
    targetSessionID,
    topic,
    callerContext,
    whileHolding
  ) =>
    inTopicTurns(expandSubscriptionTopics([topic]), () =>
      subscribeNoticeNow(targetSessionID, topic, callerContext, whileHolding)
    );

  const claimInstance: LegionRoleClaimInstance = {
    claim,
    subscribe: subscribeNotice,
    sessionID: hostSessionID,
  };
  if (publishedInterface !== undefined) publishedInterface.roleClaim.instances.push(claimInstance);

  return { claimInstance };
}

type RoleClaimInstancePart = ReturnType<typeof installRoleClaimInstance>;

function installSubagentRelays(
  scope: EnvoyExtensionSetup &
    EnvoyClientPart &
    DeliveryPart &
    HostSessionPart &
    RegistrationPart &
    TopicTurnsPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    active,
    delivered,
    subagentTargets,
    directSubagents,
    pendingSubagentRemovals,
    invalidateRecovery,
    childRemovalsOnWire,
    childTopicHeld,
    parentTopicHeld,
    shortRegistryKeysFor,
    noteInbox,
    ledger,
    ledgerOpen,
    ledgerFollowedChanged,
    sessionOpen,
    registrations,
    registerSession,
    sharedInterestTurns,
    inTopicTurns,
  } = scope;
  const isSubagent = subagentSessionCheck();

  const releaseDirectSubagent = async (parentID: string, topic: string, route: DirectSubagent) => {
    if (directSubagents.get(topic) !== route || !sessionOpen(parentID) || vars.shuttingDown) return;
    directSubagents.delete(topic);
    pendingSubagentRemovals.add(topic);
    await releaseSubagentInterests(parentID, [topic]);
  };

  const subagentRef = (childID: string) =>
    hostAgentRoster().find((agent) => agent.session?.sessionManager.getSessionId() === childID);

  const watchDirectSubagents = (parentID: string) => {
    vars.stopDirectRosterWatch ??= hostAgentRegistry?.global().onChange?.((event) => {
      const detached = event.type === "status_changed" && !event.ref.session;
      const parked = detached && event.ref.status === "parked";
      if (event.type !== "removed" && !(detached && event.ref.status === "aborted") && !parked) {
        return;
      }
      for (const [topic, child] of directSubagents) {
        if (event.ref.id !== child.agentID || event.ref.sessionFile !== child.sessionFile) continue;
        if (parked && pi.agents !== undefined) {
          child.target = undefined;
          continue;
        }
        void inTopicTurns(
          [topic],
          () => releaseDirectSubagent(parentID, topic, child),
          sharedInterestTurns
        ).catch((error: unknown) =>
          logger.warn("envoy: could not release a removed subagent's reply address", {
            error: messageFor(error),
          })
        );
      }
    });
  };

  const directAddressError = "Envoy could not register the task subagent's direct reply address";

  const makeSubagentTopicRelay = (parentID: string): SubagentTopicRelay => ({
    directAddress: async (target, childID) => {
      const parentID = vars.sessionID;
      const parentOpen = () => !vars.shuttingDown && parentID !== "" && sessionOpen(parentID);
      if (!parentOpen()) return undefined;
      if (!target.open()) throw new Error(directAddressError);
      if (vars.relay?.subagentDirect === false) return parentID;
      if (vars.relay?.subscription === undefined && !vars.listenerAdvertisedSubagentDirect)
        return parentID;
      if (!vars.relay?.subagentDirect || !ledgerOpen()) {
        throw new Error(directAddressError);
      }
      const address = taskSubagentAddress(parentID, childID);
      if (address === undefined) throw new Error(directAddressError);
      const topic = legacyAgentSubject(address);
      const existing = directSubagents.get(topic);
      if (existing !== undefined) {
        return existing.opening ?? address;
      }
      const ref = subagentRef(childID);
      const child: DirectSubagent = {
        target,
        childID,
        agentID: ref?.id,
        sessionFile: ref?.sessionFile,
        opening: undefined,
      };
      directSubagents.set(topic, child);
      invalidateRecovery(parentID);
      if (ref !== undefined) watchDirectSubagents(parentID);
      child.opening = inTopicTurns(
        [topic],
        async () => {
          try {
            await ledgerFollowedChanged();
            if (parentOpen() && target.open()) {
              const answer = await registerSession();
              if (parentOpen() && target.open() && directSubagents.get(topic) === child) {
                if (answer.subagentDirect && answer.topics.includes(topic)) return address;
              }
            }
          } catch (error) {
            logger.warn("envoy: could not register the task subagent's reply address", {
              error: messageFor(error),
            });
          }
          await releaseDirectSubagent(parentID, topic, child).catch((error: unknown) =>
            logger.warn("envoy: could not release the task subagent's reply address", {
              error: messageFor(error),
            })
          );
          throw new Error(directAddressError);
        },
        sharedInterestTurns
      ).finally(() => {
        child.opening = undefined;
      });
      return child.opening;
    },
    attachDirect: (target, childID) => {
      if (vars.shuttingDown || !sessionOpen(vars.sessionID)) return;
      const address = taskSubagentAddress(vars.sessionID, childID);
      if (address === undefined) return;
      const child = directSubagents.get(legacyAgentSubject(address));
      if (child !== undefined) child.target = target;
    },
    detachDirect: async (target, childID) => {
      const parentID = vars.sessionID;
      const address = taskSubagentAddress(parentID, childID);
      if (address === undefined) return;
      const topic = legacyAgentSubject(address);
      const child = directSubagents.get(topic);
      if (child?.target !== target) return;
      const parked = hostAgentRoster().some(
        (agent) =>
          agent.id === child.agentID &&
          agent.sessionFile === child.sessionFile &&
          agent.status === "parked"
      );
      if (parked && pi.agents !== undefined) {
        child.target = undefined;
        return;
      }
      await inTopicTurns(
        [topic],
        async () => {
          if (child.target === target) await releaseDirectSubagent(parentID, topic, child);
        },
        sharedInterestTurns
      );
    },
    subscribe: (target, topics) =>
      inTopicTurns(
        topics,
        async () => {
          if (topics.length === 0) throw new Error("no topics were given");
          if (!target.open() || !ledgerOpen() || !sessionOpen(parentID)) {
            throw new Error("the parent session has no open Envoy relay");
          }
          if (
            topics.some(
              (topic) =>
                topic.startsWith(ROLE_TOPIC_PREFIX) || reachesPrivateStreamSubject("", topic)
            )
          ) {
            throw new Error("a task subagent cannot subscribe to a private Envoy topic");
          }
          const added = topics.filter((topic) => !target.topics.has(topic));
          const already = topics.filter((topic) => target.topics.has(topic));
          const now = Date.now();
          for (const topic of added) target.topics.set(topic, now);
          subagentTargets.add(target);
          vars.hasRelayedSubagentTopics = true;
          invalidateRecovery(parentID);
          try {
            await ledgerFollowedChanged();
            if (!target.open() || !sessionOpen(parentID))
              throw new Error("the subscribing session closed");
            const answer = await registerSession();
            if (!target.open() || !sessionOpen(parentID))
              throw new Error("the subscribing session closed");
            return {
              answer,
              added: added.filter((topic) => target.topics.has(topic)),
              already: already.filter((topic) => target.topics.has(topic)),
              refused: topics.filter((topic) => !target.topics.has(topic)),
            };
          } catch (error) {
            await removeSubagentTopics(target, added).catch((failure: unknown) => {
              logger.warn("envoy: could not release a failed subagent subscription", {
                error: messageFor(failure),
              });
            });
            throw error;
          }
        },
        sharedInterestTurns
      ),
    unsubscribe: (target, topics) =>
      inTopicTurns(
        expandSubscriptionTopics(topics),
        () => removeSubagentTopics(target, topics),
        sharedInterestTurns
      ),
  });
  later.makeSubagentTopicRelay = makeSubagentTopicRelay;

  const removeSubagentTopics = async (
    target: SubagentTopicTarget,
    topics: readonly string[]
  ): Promise<string[]> => {
    if (!subagentTargets.has(target)) return [];
    const parentID = vars.sessionID;
    const removed = topics.filter((topic) => target.topics.delete(topic));
    if (target.topics.size === 0) subagentTargets.delete(target);
    if (removed.length === 0 || vars.shuttingDown || !sessionOpen(parentID)) return removed;
    invalidateRecovery(parentID);
    for (const topic of removed) pendingSubagentRemovals.add(topic);
    await releaseSubagentInterests(parentID, removed);
    return removed;
  };

  const releaseSubagentInterests = async (
    parentID: string,
    topics: readonly string[]
  ): Promise<void> => {
    await registrations.onWire(parentID);
    if (vars.shuttingDown || !sessionOpen(parentID) || active === undefined) return;
    const release = topics.filter(
      (topic) =>
        pendingSubagentRemovals.has(topic) && !parentTopicHeld(topic) && !childTopicHeld(topic)
    );
    if (release.length > 0) {
      invalidateRecovery(parentID);
      const previous = childRemovalsOnWire.get(parentID);
      const removing = active.client.unsubscribe({
        sessionID: parentID,
        topics: release,
        exactTopics: true,
        shortRegistryKeys: shortRegistryKeysFor(parentID),
      });
      recordLatest(
        childRemovalsOnWire,
        parentID,
        previous === undefined ? removing : Promise.allSettled([previous, removing])
      );
      await removing;
      invalidateRecovery(parentID);
    }
    if (vars.shuttingDown || !sessionOpen(parentID)) return;
    for (const topic of topics) pendingSubagentRemovals.delete(topic);
    if (release.length > 0) {
      vars.relay?.delivery.unfollow(release);
      await ledger?.released(release);
    }
  };
  later.releaseSubagentInterests = releaseSubagentInterests;

  const subagentWrites = new Map<string, { written: () => void; close: () => void }>();
  later.subagentWrites = subagentWrites;
  const subagentTopicTarget: SubagentTopicTarget = {
    topics: new Map(),
    open: () => !vars.shuttingDown,
    deliver: (frame, direct) => {
      const rendered = direct ?? renderInbound(frame.data, vars.subagentID, frame.subject);
      if (rendered.skip || rendered.delivery !== undefined) return;
      const parsed = ClaimIdentitySchema.safeParse(rendered.envelope);
      const identity = parsed.success
        ? parsed.data
        : { event_id: `${frame.streamID}:${frame.streamSeq}` };
      if (direct && delivered.pending(identity)) {
        throw new Error("the task subagent is still writing this direct Envoy message");
      }
      const claim = delivered.claim(identity);
      if (claim === undefined) return;
      const subagentDelivery = `${frame.streamID}:${frame.streamSeq}`;
      const written = Promise.withResolvers<void>();
      subagentWrites.set(subagentDelivery, {
        written: written.resolve,
        close: direct
          ? () => written.reject(new Error("the task subagent closed before writing the message"))
          : written.resolve,
      });
      try {
        const sending = pi.sendMessage(
          {
            customType: "envoy-message",
            content: rendered.content,
            display: true,
            details: { subagentDelivery },
          },
          { deliverAs: "aside", triggerTurn: true }
        );
        if (sending === undefined) written.resolve();
        else void sending.catch(written.reject);
      } catch (error) {
        written.reject(error);
      }
      return written.promise
        .then(
          () => {
            claim.settle();
            if (rendered.envelope !== undefined && !vars.shuttingDown) noteInbox(rendered.envelope);
          },
          (error: unknown) => {
            if (direct) {
              claim.release();
              throw error;
            }
            claim.settle();
            if (!vars.shuttingDown) {
              logger.warn("envoy: a topic event could not be written to its subagent", {
                sessionID: vars.subagentID,
                subject: frame.subject,
                error: messageFor(error),
              });
            }
          }
        )
        .finally(() => subagentWrites.delete(subagentDelivery));
    },
  };

  const replyAddress = async (
    context: SessionIdentityContext,
    liveSessionID = "",
    subagent?: boolean
  ): Promise<string> => {
    if (vars.sessionID !== "") return liveSessionID || vars.sessionID;
    if (!(subagent ?? (await isSubagent(context)))) return liveSessionID;
    if (vars.workerDirectReply !== undefined) return vars.workerDirectReply.address();
    vars.parentTopicRelay ??= resolveSubagentTopicRelay(
      context.sessionManager.getSessionFile(),
      vars.subagentID
    );
    return (await vars.parentTopicRelay?.directAddress(subagentTopicTarget, vars.subagentID)) ?? "";
  };

  return { isSubagent, subagentWrites, subagentTopicTarget, replyAddress };
}

type SubagentRelaysPart = ReturnType<typeof installSubagentRelays>;

function notifyAskNudgeProblems(
  scope: Pick<EnvoyExtensionSetup, "notify" | "askNudge"> &
    Pick<AskNudgeSettingsPart, "askNudgeState" | "askNudgeEnvironmentError"> & {
      readonly context: SessionContext;
    }
): void {
  const { notify, askNudge, askNudgeState, askNudgeEnvironmentError, context } = scope;
  if (askNudge.error !== null) {
    notify(context, `envoy: ${askNudge.error}; ${askNudgeState}`, "warning");
  }
  if (askNudgeEnvironmentError !== null) {
    notify(context, `envoy: ${askNudgeEnvironmentError}; ${askNudgeState}`, "warning");
  }
}

function refreshAgentStreamOnRebind(
  scope: Pick<
    AgentStreamPart,
    "refreshAgentStreamBranch" | "settleAgentStreamTurn" | "publishAgentStreamTurn"
  > & {
    readonly host: string;
    readonly context: SessionContext;
    readonly reason: SessionSwitchReason | undefined;
  }
): void {
  const {
    refreshAgentStreamBranch,
    settleAgentStreamTurn,
    publishAgentStreamTurn,
    host,
    context,
    reason,
  } = scope;
  refreshAgentStreamBranch(host, context);
  if (reason !== undefined) {
    settleAgentStreamTurn();
    publishAgentStreamTurn(host);
  }
}

function refreshAgentStreamOnTree(
  scope: Pick<HostSessionPart, "sessionOpen"> &
    Pick<AgentStreamPart, "refreshAgentStreamBranch" | "recordStreamBranchEvents"> & {
      readonly vars: EnvoyExtensionState;
      readonly context: SessionContext;
    }
): void {
  const { vars, sessionOpen, refreshAgentStreamBranch, recordStreamBranchEvents, context } = scope;
  if (!vars.shuttingDown) {
    const session = context.sessionManager.getSessionId();
    if (sessionOpen(session)) refreshAgentStreamBranch(session, context, undefined, true);
    recordStreamBranchEvents(session, context);
  }
}

function stopRuntimeSubscription(scope: { readonly vars: EnvoyExtensionState }): void {
  const { vars } = scope;
  vars.unsubscribeRuntime?.();
  vars.unsubscribeRuntime = undefined;
}

function stopShellCommands(
  scope: Pick<PersonTurnsPart, "returnedShells" | "cancelReturnedShell" | "runningShellCommands">
): void {
  const { returnedShells, cancelReturnedShell, runningShellCommands } = scope;
  for (const key of returnedShells.keys()) cancelReturnedShell(key);
  for (const running of runningShellCommands.values()) running.stop();
}

function moveClaimInstanceFirst(
  scope: Pick<EnvoyExtensionSetup, "publishedInterface"> &
    Pick<RoleClaimInstancePart, "claimInstance">
): void {
  const { publishedInterface, claimInstance } = scope;
  if (publishedInterface !== undefined) {
    const { instances } = publishedInterface.roleClaim;
    const bound = instances.indexOf(claimInstance);
    if (bound !== -1) instances.unshift(...instances.splice(bound, 1));
  }
}

function dispatchRepliesSettled(
  scope: Pick<DispatchTurnsAndAsksPart, "acceptingDispatchAttempts" | "movedSendReplies"> &
    Pick<PersonTurnsPart, "movedBtwReplies" | "returnedCommandReplies">
): Promise<PromiseSettledResult<unknown>[]> {
  const { acceptingDispatchAttempts, movedSendReplies, movedBtwReplies, returnedCommandReplies } =
    scope;
  return Promise.allSettled(acceptingDispatchAttempts.values()).then(() =>
    Promise.allSettled([
      ...movedSendReplies,
      ...movedBtwReplies.values(),
      ...returnedCommandReplies,
    ])
  );
}

function forgetAgentStreams(
  scope: Pick<AgentStreamPublishersPart, "agentStreams" | "restoredAgentStreams"> &
    Pick<AgentStreamPart, "forgetAgentStreamContext"> & {
      readonly vars: EnvoyExtensionState;
      readonly context: SessionContext;
    }
): void {
  const { vars, agentStreams, restoredAgentStreams, forgetAgentStreamContext, context } = scope;
  vars.agentStreamControl = undefined;
  vars.agentStreamControlSession = "";
  const liveSessionID = context.sessionManager.getSessionId();
  forgetAgentStreamContext();
  agentStreams.clear();
  restoredAgentStreams.clear();
  forgetShownPictures(vars.sessionID);
  if (liveSessionID !== vars.sessionID) forgetShownPictures(liveSessionID);
}

function dropClaimInstance(
  scope: Pick<EnvoyExtensionSetup, "publishedInterface"> &
    Pick<HostSessionPart, "hostSessionID"> &
    Pick<RoleClaimInstancePart, "claimInstance">
): void {
  const { publishedInterface, hostSessionID, claimInstance } = scope;
  if (publishedInterface !== undefined && hostSessionID() === "") {
    const bound = publishedInterface.roleClaim.instances.indexOf(claimInstance);
    if (bound !== -1) publishedInterface.roleClaim.instances.splice(bound, 1);
  }
}

function installSessionLifecycle(
  scope: EnvoyExtensionSetup &
    AskNudgeSettingsPart &
    EnvoyClientPart &
    DispatchTurnsAndAsksPart &
    SessionRestorePart &
    DispatchSessionPart &
    CardsPart &
    PersonTurnsPart &
    DeliveryPart &
    AgentStreamPublishersPart &
    AgentStreamPart &
    HostSessionPart &
    RegistrationPart &
    ReconcilePart &
    RoleClaimInstancePart &
    SubagentRelaysPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    notify,
    publishedInterface,
    inbound,
    startNotice,
    askNudge,
    askNudgeState,
    askNudgeEnvironmentError,
    active,
    recordOwner,
    continuedBy,
    acceptingDispatchAttempts,
    movedSendReplies,
    restoreLocalSessionState,
    bindDispatchSession,
    cardWake,
    runningShellCommands,
    returnedCommandReplies,
    returnedShells,
    cancelReturnedShell,
    movedBtwReplies,
    followed,
    parentFollowSince,
    invalidateRecovery,
    clearSubagentTopics,
    unanswered,
    within,
    closeRelay,
    agentStreams,
    restoredAgentStreams,
    refreshAgentStreamBranch,
    recordStreamBranchEvents,
    forgetAgentStreamContext,
    publishAgentStreamTurn,
    settleAgentStreamTurn,
    hostSessionID,
    sessionOpen,
    roleTopics,
    sessionRoleRefusal,
    registrationState,
    deregisterSession,
    registrations,
    tmuxPlaces,
    recordedRole,
    noteMove,
    reconcile,
    reconcileNow,
    claimInstance,
    isSubagent,
    subagentWrites,
    subagentTopicTarget,
  } = scope;
  pi.on("session_start", async (_event, context) => {
    if (await isSubagent(context)) {
      vars.subagentID = context.sessionManager.getSessionId();
      const sessionFile = context.sessionManager.getSessionFile();
      vars.parentTopicRelay = resolveSubagentTopicRelay(sessionFile, vars.subagentID);
      vars.workerDirectReply = createWorkerDirectReplyLink(
        sessionFile,
        vars.subagentID,
        subagentTopicTarget
      );
      vars.parentTopicRelay?.attachDirect(subagentTopicTarget, vars.subagentID);
      return;
    }
    cancelStopAtExit ??= postmortem.register("pi-envoy-session-stop", () => stopSession(context), {
      exitOnly: true,
    });
    bindDispatchSession(context.sessionManager.getSessionId());
    restoreLocalSessionState(context, true);
    vars.lastHeard = context.sessionManager.getSessionId();
    if (startNotice !== "") notify(context, `envoy: ${startNotice}`, "warning");
    notifyAskNudgeProblems({ notify, askNudge, askNudgeState, askNudgeEnvironmentError, context });
    if (roleTopics.error !== undefined) notify(context, `envoy: ${roleTopics.error}`, "warning");
    if (!inbound) return;
    const began = registrations.sent();
    let failedAtRegistration = false;
    try {
      const completed = await registrationState.passes.run((handle) =>
        reconcileNow(context, {}, handle)
      );
      if (completed !== undefined || registrations.acceptedAfter(began)) return;
      failedAtRegistration = true;
    } catch (error) {
      if (vars.shuttingDown) return;
      notify(
        context,
        `envoy: this session is not registered (${messageFor(error)}); retrying in the background`,
        "warning"
      );
      failedAtRegistration = error instanceof RegistrationError;
    }
    if (vars.shuttingDown) return;
    let established = false;
    let attempting = false;
    const accepted = (): boolean => failedAtRegistration && registrations.acceptedAfter(began);
    const registered = (): void => {
      established = true;
      notify(context, "envoy: this session is registered", "warning");
    };
    context.setInterval(() => {
      if (established || attempting || vars.shuttingDown) return;
      if (accepted()) {
        registered();
        return;
      }
      attempting = true;
      void registrationState.passes
        .run((handle) =>
          reconcileNow(context, failedAtRegistration ? { registeredSince: began } : {}, handle)
        )
        .then((completed) => {
          if (failedAtRegistration ? accepted() : completed !== undefined) {
            registered();
          }
        })
        .catch(() => undefined)
        .finally(() => {
          attempting = false;
        });
    }, NATS_RETRY_INTERVAL_MS);
  });

  const carriesSession = (reason: SessionSwitchReason | undefined): boolean =>
    reason !== "new" && reason !== "resume";
  later.carriesSession = carriesSession;

  const rebind = async (
    reason: SessionSwitchReason | undefined,
    context: SessionContext,
    subagent?: boolean
  ): Promise<void> => {
    cardWake.cancel();
    if (vars.shuttingDown || (subagent ?? (await isSubagent(context))) || vars.shuttingDown) return;
    const host = context.sessionManager.getSessionId();
    invalidateRecovery(host);
    noteMove(host, { kind: reason });
    vars.lastHeard = host;
    registrationState.clearRefusal(host);
    if (vars.relay !== undefined && vars.relay.sessionID !== host) closeRelay();
    if (vars.sessionID !== host) {
      restoreLocalSessionState(context);
    } else {
      vars.activeSessionContext = context;
      refreshAgentStreamOnRebind({
        refreshAgentStreamBranch,
        settleAgentStreamTurn,
        publishAgentStreamTurn,
        host,
        context,
        reason,
      });
    }
    const held = registrationState.heldRole();
    const launchRoleRefused = held !== undefined && sessionRoleRefusal(host, held) !== undefined;
    registrationState.endUnwantedRole(
      host,
      launchRoleRefused ? null : recordedRole(host, context.sessionManager.getBranch?.() ?? []),
      continuedBy(host)
    );
    if (!inbound) return;
    try {
      await reconcile(context);
    } catch (error) {
      notify(
        context,
        `envoy: rebind failed (${messageFor(error)}); ${registrations.retryingText("will recover on reconnect")}`,
        "warning"
      );
    }
  };

  const rebindDispatch = async (
    reason: SessionSwitchReason | undefined,
    context: SessionContext
  ): Promise<void> => {
    const subagent = vars.shuttingDown ? undefined : await isSubagent(context);
    if (subagent === false && !vars.shuttingDown) {
      bindDispatchSession(context.sessionManager.getSessionId());
    }
    await rebind(reason, context, subagent);
  };
  pi.on("session_switch", (event, context) => {
    cardWake.noteIfIdle(context);
    return rebindDispatch(event.reason, context);
  });
  pi.on("session_branch", (_event, context) => rebindDispatch(undefined, context));
  pi.on("session_tree", (_event, context) => {
    refreshAgentStreamOnTree({
      vars,
      sessionOpen,
      refreshAgentStreamBranch,
      recordStreamBranchEvents,
      context,
    });
    return rebind(undefined, context);
  });
  const announce = (reason: SessionSwitchReason | undefined, context: SessionContext): void => {
    cardWake.cancel();
    const from = context.sessionManager.getSessionId();
    noteMove(from);
    if (from === "" || vars.sessionID === "") return;
    vars.announced = { from, reason };
  };
  pi.on("session_before_switch", async (event, context) => announce(event.reason, context));
  pi.on("session_before_branch", async (_event, context) => announce(undefined, context));

  const releaseRoleClaims = async (): Promise<void> => {
    if (active === undefined) return;
    try {
      await within(
        registrationState.handBackAllHolds(scrubbedHostLogger),
        SHUTDOWN_RELEASE_MS,
        "the release of this session's role claims"
      );
    } catch (error) {
      scrubbedHostLogger.warn(
        "envoy: the listener did not answer the release of the role claims in time",
        { sessionID: vars.sessionID, error: messageFor(error) }
      );
    }
  };

  let stopping: Promise<void> | undefined;
  let cancelStopAtExit: (() => void) | undefined;
  const stopSession = (context: SessionContext): Promise<void> => {
    stopping ??= shutDownSession(context);
    return stopping;
  };

  const shutDownSession = async (context: SessionContext): Promise<void> => {
    cancelStopAtExit?.();
    cancelStopAtExit = undefined;
    stopRuntimeSubscription({ vars });
    vars.shuttingDown = true;
    registrations.stop();
    clearSubagentTopics();
    settleAgentStreamTurn();
    tmuxPlaces.shutDown();
    cardWake.cancel();
    stopShellCommands({ returnedShells, cancelReturnedShell, runningShellCommands });
    moveClaimInstanceFirst({ publishedInterface, claimInstance });
    vars.recordedSessionKey = recordEnvoySession({
      previousKey: vars.recordedSessionKey,
      sessionFile: undefined,
      sessionID: "",
      hostRoster: hostAgentRoster,
      owner: recordOwner,
    });
    closeRelay();
    vars.stopInboundKeeper();
    const deadline = Promise.withResolvers<void>();
    const endsAt = Date.now() + SHUTDOWN_DEADLINE_MS;
    const timer = setTimeout(deadline.resolve, SHUTDOWN_DEADLINE_MS);
    try {
      const open = vars.connection;
      const released = releaseRoleClaims();
      const deregistered = deregisterAndDrain({
        sessionID: vars.sessionID,
        deregistration: released.then(() =>
          deregisterSession(vars.sessionID, SHUTDOWN_SETTLE_MS, endsAt)
        ),
        draining: released.then(() => open?.drain()),
        deadline: deadline.promise,
        warn: (message, context) => scrubbedHostLogger.warn(message, context),
      });
      const replies = dispatchRepliesSettled({
        acceptingDispatchAttempts,
        movedSendReplies,
        movedBtwReplies,
        returnedCommandReplies,
      });
      await Promise.all([deregistered, Promise.race([replies, deadline.promise])]);
    } finally {
      clearTimeout(timer);
      vars.connection = undefined;
      vars.activeSessionContext = undefined;
      followed.clear();
      parentFollowSince.clear();
      unanswered.clear();
      forgetAgentStreams({
        vars,
        agentStreams,
        restoredAgentStreams,
        forgetAgentStreamContext,
        context,
      });
      dropClaimInstance({ publishedInterface, hostSessionID, claimInstance });
    }
  };

  pi.on("session_shutdown", async (_event, context) => {
    const stopped = stopSession(context);
    for (const pending of subagentWrites.values()) pending.close();
    const worker = vars.workerDirectReply;
    vars.workerDirectReply = undefined;
    if (worker !== undefined) {
      await worker.close().catch((error: unknown) =>
        scrubbedHostLogger.warn("envoy: could not release a worker's reply address", {
          error: messageFor(error),
        })
      );
    }
    const parent = vars.parentTopicRelay;
    vars.parentTopicRelay = undefined;
    if (parent !== undefined) {
      await parent
        .unsubscribe(subagentTopicTarget, [...subagentTopicTarget.topics.keys()])
        .catch((error: unknown) =>
          scrubbedHostLogger.warn("envoy: could not unregister a stopped subagent's topics", {
            error: messageFor(error),
          })
        );
      await parent.detachDirect(subagentTopicTarget, vars.subagentID).catch((error: unknown) =>
        scrubbedHostLogger.warn("envoy: could not release a stopped subagent's reply address", {
          error: messageFor(error),
        })
      );
    }
    await stopped;
  });
}

function installEnvoyToolsAndCardTimes(
  scope: EnvoyExtensionSetup & SubagentRelaysPart,
  later: EnvoyExtensionLater
) {
  const { pi, envoy, replyAddress } = scope;
  const execute: EnvoyExtensionLater["execute"] = (...args) => later.execute(...args);
  if (envoy.enabled) {
    for (const spec of envoyToolSpecs) {
      pi.registerTool({
        name: spec.name,
        label: spec.name,
        description: spec.description,
        parameters: schemaFor(pi, spec.operation),
        lenientArgValidation: true,
        execute: async (_id, parameters, _signal, _onUpdate, context) =>
          execute(spec.operation, parameters, context),
      });
    }
    registerEnvoyWhoamiCommand(pi, replyAddress);
  }

  let readingAhead: Promise<void> = Promise.resolve();
  const readRequestAhead = (readBranch: () => readonly unknown[] | undefined): Promise<void> => {
    readingAhead = readingAhead
      .then(async () => {
        const branch = readBranch();
        if (branch !== undefined) await readCardTimesAhead(branch);
      })
      .catch(() => undefined);
    return readingAhead;
  };

  return { readRequestAhead };
}

type EnvoyToolsAndCardTimesPart = ReturnType<typeof installEnvoyToolsAndCardTimes>;

function withDispatchFirstContext(
  scope: Pick<AgentStreamPart, "recordStreamDispatchFirst"> & {
    readonly event: ContextEvent;
    readonly context: SessionContext;
    readonly id: string;
    readonly mainContext: boolean;
    readonly aged: ReturnType<CardAges["annotate"]>;
  }
): ContextEventResult | undefined {
  const { recordStreamDispatchFirst, event, context, id, mainContext, aged } = scope;
  const withSkill = withDispatchFirst(aged ?? event.messages, DISPATCH_FIRST_CONTEXT);
  if (mainContext && withSkill !== undefined) recordStreamDispatchFirst(id, context);
  const result = withSkill ?? aged;
  return result === undefined ? undefined : { messages: result };
}

function installContextHook(
  scope: EnvoyExtensionSetup & CardsPart & AgentStreamPart & EnvoyToolsAndCardTimesPart,
  vars: EnvoyExtensionState
) {
  const {
    pi,
    atStart,
    inbound,
    cardAges,
    recordStreamBranchEvents,
    recordStreamDispatchFirst,
    readRequestAhead,
  } = scope;
  if (atStart.dispatch.enabled || inbound) {
    pi.on("context", async (event, context) => {
      const id = context.sessionManager.getSessionId();
      const mainContext =
        vars.sessionID !== "" &&
        id !== "" &&
        !isSideTurn(event.messages) &&
        !isHandoffPrompt(event.messages);
      let branch: readonly unknown[] | undefined;
      let branchLeaf: string | null | undefined;
      const readBranch = () => {
        if (branch === undefined) {
          branchLeaf = context.sessionManager.getLeafId?.();
          branch = context.sessionManager.getBranch?.() ?? [];
        }
        return branch;
      };
      if (mainContext) {
        recordStreamBranchEvents(id, context, readBranch);
        await readRequestAhead(() => {
          if (context.sessionManager.getSessionId() !== id) return undefined;
          if (branchLeaf === undefined || branchLeaf !== context.sessionManager.getLeafId?.()) {
            branch = undefined;
          }
          return readBranch();
        });
        if (context.sessionManager.getSessionId() !== id) return undefined;
      }
      const aged = cardAges.annotate(event.messages, readBranch, id, context.models?.current());
      if (!atStart.dispatch.enabled) return aged === undefined ? undefined : { messages: aged };
      return withDispatchFirstContext({
        recordStreamDispatchFirst,
        event,
        context,
        id,
        mainContext,
        aged,
      });
    });
  }
}

function startEnvoyRun(
  scope: Pick<CardsPart, "cardWake"> & {
    readonly vars: EnvoyExtensionState;
    readonly session: string;
  }
): void {
  const { vars, cardWake, session } = scope;
  cardWake.agentStart();
  vars.runUnderAnnouncement = vars.announced?.from === session ? vars.announced : undefined;
}

function endRunAnnouncement(scope: {
  readonly vars: EnvoyExtensionState;
  readonly event: AgentEndEvent;
  readonly id: string;
  readonly lastReply: NonNullable<AgentEndEvent["messages"]>[number] | undefined;
}): void {
  const { vars, event, id, lastReply } = scope;
  if (vars.runUnderAnnouncement !== undefined && event.willContinue !== true) {
    if (
      vars.announced === vars.runUnderAnnouncement &&
      vars.announced.from === id &&
      lastReply !== undefined &&
      lastReply.stopReason !== "aborted"
    ) {
      vars.announced = undefined;
    }
    vars.runUnderAnnouncement = undefined;
  }
}

function installRunHooks(
  scope: EnvoyExtensionSetup &
    AskNudgeSettingsPart &
    AskAwarenessPart &
    LegionManagedPart &
    DispatchTurnsAndAsksPart &
    DispatchSessionPart &
    CardsPart &
    UnwrittenFramesPart &
    AgentStreamPart &
    DispatchTitlePart &
    SubagentRelaysPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    askNudgeEnabled,
    takeSettledDuringCheck,
    abortSelfCheck,
    legionManaged,
    warnAskAvailability,
    selfCheckTimeoutMs,
    logSelfCheckFailure,
    queryOpenAsks,
    readNewDispatchResults,
    cardWake,
    unwritten,
    recordStreamBranchEvents,
    publishAgentStreamTurn,
    settleAgentStreamTurn,
    eventSessionID,
    dispatchTitleWriter,
    isSubagent,
  } = scope;
  let armingPersonInput: { readonly session: string; readonly generation: number } | undefined;
  let askCheckInFlight = false;
  let runSeq = 0;
  later.armAskAwarenessForPersonInput = armAskAwarenessForPersonInput;
  pi.on("before_agent_start", async (event, context) => {
    if (event.prompt.trim() === "") return undefined;
    await armAskAwarenessForPersonInput(context);
    return undefined;
  });

  pi.on("agent_start", async (_event, context) => {
    const session = eventSessionID(context);
    if (
      !vars.shuttingDown &&
      vars.sessionID !== "" &&
      session !== "" &&
      vars.agentStreamTurn?.session !== session
    ) {
      settleAgentStreamTurn();
      vars.agentStreamTurn = { id: crypto.randomUUID(), session };
      publishAgentStreamTurn(session, vars.agentStreamTurn.id);
    }
    runSeq += 1;
    startEnvoyRun({ vars, cardWake, session });
  });

  function armAskAwareness(id: string, asOf: string): void {
    vars.askAwareness = {
      session_id: id,
      period: (vars.askAwareness.session_id === id ? vars.askAwareness.period : 0) + 1,
      baseline_as_of: asOf,
      check_due: true,
      checks: 0,
    };
  }

  async function armAskAwarenessForPersonInput(
    context: SessionContext | undefined,
    expectedSession?: string
  ): Promise<void> {
    const id = context?.sessionManager.getSessionId() ?? "";
    if (
      !askNudgeEnabled ||
      context === undefined ||
      id === "" ||
      (expectedSession !== undefined && id !== expectedSession) ||
      !context.hasUI ||
      sideTurn(context) === undefined ||
      legionManaged(id)
    ) {
      return;
    }
    if (await isSubagent(context)) return;
    const generation = ++vars.awarenessGeneration;
    abortSelfCheck("a new person turn superseded the self-check");
    armingPersonInput = { session: id, generation };
    try {
      const open = await queryOpenAsks(id);
      if (
        open !== null &&
        generation === vars.awarenessGeneration &&
        context.sessionManager.getSessionId() === id
      ) {
        armAskAwareness(id, open.as_of);
      }
    } catch (error) {
      warnAskAvailability(context, error);
    } finally {
      if (armingPersonInput?.generation === generation) armingPersonInput = undefined;
    }
  }

  pi.on("agent_end", async (event, context) => {
    void setImmediate().then(() => unwritten.handNotices());
    const id = eventSessionID(context);
    if (
      vars.agentStreamTurn?.session === id &&
      (event.willContinue !== true || event.awaitingAsyncWork === true)
    ) {
      settleAgentStreamTurn();
    }
    cardWake.agentEnd(context);
    recordStreamBranchEvents(id, context, undefined, true);
    const lastReply = event.messages?.findLast((message) => message.role === "assistant");
    if (lastReply?.stopReason === "aborted") unwritten.runAborted();
    endInjectedUserTurns(vars.sessionID);
    await unwritten.textTurnsEnded();
    endRunAnnouncement({ vars, event, id, lastReply });
    const ask = sideTurn(context);
    if (
      event.willContinue === true ||
      lastReply?.stopReason !== "stop" ||
      !context.hasUI ||
      id === "" ||
      ask === undefined ||
      !checkOwed(id)
    ) {
      return;
    }
    const settle: AskSettle = {
      context,
      ask,
      seenRun: runSeq,
      generation: vars.awarenessGeneration,
    };
    if (askCheckInFlight) {
      vars.settledDuringCheck = settle;
      return;
    }
    askCheckInFlight = true;
    context.setTimeout(() => checkFromSettle(id, settle), 0);
  });

  async function checkFromSettle(id: string, first: AskSettle): Promise<void> {
    try {
      let settle: AskSettle | undefined = first;
      while (settle !== undefined) {
        await checkAtSettle(id, settle);
        settle = takeSettledDuringCheck();
      }
    } finally {
      askCheckInFlight = false;
      vars.settledDuringCheck = undefined;
    }
  }

  function checkOwed(id: string): boolean {
    return !(
      vars.shuttingDown ||
      (armingPersonInput !== undefined &&
        armingPersonInput.session === id &&
        armingPersonInput.generation === vars.awarenessGeneration) ||
      legionManaged(id) ||
      vars.askAwareness.session_id !== id ||
      vars.askAwareness.period === 0 ||
      !vars.askAwareness.check_due ||
      vars.askAwareness.checks >= ASK_CHECKS_PER_PERIOD ||
      vars.askAwareness.baseline_as_of === null
    );
  }

  async function checkAtSettle(id: string, settle: AskSettle): Promise<void> {
    const { context, ask, seenRun, generation } = settle;
    const period = vars.askAwareness.period;
    const baseline = vars.askAwareness.baseline_as_of;
    const stale = (): boolean =>
      vars.shuttingDown ||
      generation !== vars.awarenessGeneration ||
      context.sessionManager.getSessionId() !== id ||
      legionManaged(id) ||
      vars.askAwareness.session_id !== id ||
      vars.askAwareness.period !== period ||
      !vars.askAwareness.check_due;
    if (baseline === null || !checkOwed(id) || stale() || runSeq !== seenRun) return;
    let open: OpenAsksResponse | null;
    try {
      open = await queryOpenAsks(id, baseline);
    } catch (error) {
      if (generation === vars.awarenessGeneration) warnAskAvailability(context, error);
      return;
    }
    if (open === null || stale()) return;
    if (runSeq !== seenRun) return;
    const abort = new AbortController();
    vars.askCheckAbort = abort;
    const answered = ask({
      prompt: ASK_SELF_CHECK_PROMPT(open.asks ?? []),
      signal: abort.signal,
    }).then(
      (reply): string | undefined => reply.replyText,
      (error: unknown): string | undefined => {
        if (!abort.signal.aborted) logSelfCheckFailure(id, error);
        return undefined;
      }
    );
    const expiry = Promise.withResolvers<undefined>();
    const expire = setTimeout(() => {
      const timedOut = new Error(`self-check timed out after ${selfCheckTimeoutMs} ms`);
      abort.abort(timedOut);
      logSelfCheckFailure(id, timedOut);
      expiry.resolve(undefined);
    }, selfCheckTimeoutMs);
    let verdict: string | undefined;
    try {
      verdict = await Promise.race([answered, expiry.promise]);
    } finally {
      clearTimeout(expire);
      if (vars.askCheckAbort === abort) vars.askCheckAbort = undefined;
    }
    if (stale()) {
      abort.abort(new Error("the self-check was superseded before its verdict arrived"));
      return;
    }
    const superseded = runSeq !== seenRun;
    vars.askAwareness = {
      ...vars.askAwareness,
      check_due: superseded,
      checks: vars.askAwareness.checks + 1,
      baseline_as_of: open.as_of,
    };
    if (superseded) return;
    if (verdict === undefined || !isWaitingVerdict(verdict.trim())) return;
    void pi.sendMessage(
      { customType: ASK_REMINDER_MESSAGE, content: UNASKED_WAIT_REMINDER, display: false },
      { deliverAs: "steer", triggerTurn: true }
    );
  }

  const writeToolCallTitle = dispatchTitleWriter();
  pi.on("tool_call", async (_event, context) => {
    if (context.agent?.kind !== "main") return undefined;
    writeToolCallTitle(context);
    return undefined;
  });

  pi.on("tool_result", async (event, context) => {
    const entries = readNewDispatchResults();
    if (event.isError) return;
    if (
      vars.askAwareness.session_id !== context.sessionManager.getSessionId() ||
      vars.askAwareness.period === 0
    ) {
      return;
    }
    const openedAsk = entries.some(
      (entry) =>
        entry.details !== undefined && opensAsk({ toolName: entry.tool, details: entry.details })
    );
    const bashRanDispatchAlone =
      event.toolName === "bash" && dispatchCommandHead(event.input.command) !== undefined;
    const owesNoCheck = entries.length > 0 && (bashRanDispatchAlone || event.toolName === "eval");
    if (openedAsk) {
      vars.askAwareness = { ...vars.askAwareness, check_due: false };
      abortSelfCheck("the agent opened the ask itself");
    } else if (!owesNoCheck) {
      vars.askAwareness = { ...vars.askAwareness, check_due: true };
    }
  });
}

function installEnvoyToolExecute(
  scope: EnvoyClientPart &
    InboundDialPart &
    DeliveryPart &
    HostSessionPart &
    RoleClaimErrorsPart &
    RegistrationPart &
    ReconcilePart &
    TopicTurnsPart &
    SubagentRelaysPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    requireEnvoy,
    inbox,
    requireInbound,
    followed,
    pendingSubagentRemovals,
    pendingSubscriptions,
    pendingFollows,
    invalidateRecovery,
    acquireRefusedSubjects,
    childTopicHeld,
    parentTopicHeld,
    shortRegistryKeysFor,
    followNew,
    dropFollow,
    owe,
    acceptedFollows,
    disown,
    ledger,
    leftRecords,
    ledgerFollowedChanged,
    hostSessionID,
    sessionOpen,
    sessionLeftDuringClaim,
    refuseClaimWhileStopping,
    endHostOpenings,
    roleTopicFollows,
    heldTopicsOpen,
    projectionCurrent,
    movedProjectionCurrent,
    openingWants,
    requireSessionRoleFor,
    registrationState,
    registrations,
    sendRegistration,
    registerSession,
    registerRoleTopics,
    sharedInterestTurns,
    inTopicTurns,
    isSubagent,
    subagentTopicTarget,
    replyAddress,
  } = scope;
  later.execute = execute;
  async function execute(
    operation: EnvoyToolOperation,
    rawParameters: Record<string, unknown>,
    context: SessionContext
  ): Promise<ToolResult> {
    try {
      const parameters: Record<string, unknown> = parseEnvoyToolArguments(operation, rawParameters);
      const { client } = requireEnvoy();
      switch (operation) {
        case EnvoyToolOperation.subscribe: {
          requireInbound();
          const named = namedTopicsFor(parameters) ?? [];
          const requested = expandSubscriptionTopics(named);
          if (vars.sessionID === "" && (await isSubagent(context))) {
            vars.parentTopicRelay ??= resolveSubagentTopicRelay(
              context.sessionManager.getSessionFile(),
              context.sessionManager.getSessionId()
            );
            if (vars.parentTopicRelay === undefined)
              throw new Error("no parent Envoy relay was found");
            const { answer, added, already, refused } = await vars.parentTopicRelay.subscribe(
              subagentTopicTarget,
              requested
            );
            return subscribedTopics(added, already, refused, warningsForNamedTopics(answer, named));
          }
          const visit = registrations.visit();
          const asking = hostSessionID();
          const subscribe = async () => {
            if (registrations.visit() !== visit) {
              return subscribedTopics(
                [],
                [],
                [],
                [],
                messageFor(new RegistrationSessionChangedError())
              );
            }
            acquireRefusedSubjects(asking, requested);
            const added: string[] = [];
            const already: string[] = [];
            const pending: PendingFollow = {
              visit,
              owner: asking,
              subjects: new Set(),
              claimed: new Set(),
              already: new Set(),
              accepted: new Set(),
            };
            for (const topic of requested) {
              const subjects = followNew(topic);
              (subjects.length > 0 ? added : already).push(topic);
              for (const subject of subjects) pending.subjects.add(subject);
              if (openingWants(asking, topic)) {
                for (const subject of roleTopicFollows.claimOwn(topic))
                  pending.claimed.add(subject);
              }
              for (const subject of expandSubscriptionTopics([topic])) {
                if (!pending.subjects.has(subject) && !pending.claimed.has(subject))
                  pending.already.add(subject);
              }
            }
            const claimed = pending.claimed.size > 0;
            if (requested.length > 0) pendingFollows.add(pending);
            if (requested.length > 0) invalidateRecovery(asking);
            if (requested.length > 0 && asking !== vars.sessionID)
              invalidateRecovery(vars.sessionID);
            let warnings: readonly string[] = [];
            let registrationError: string | undefined;
            const dropped: string[] = [];
            let accepted = false;
            pendingSubscriptions.set(pending, dropped);
            try {
              const answer = await registrations.register({
                send: (sent) => sendRegistration(registrationState.refreshRegistration, sent),
              });
              if (registrations.visit() !== visit) throw new RegistrationSessionChangedError(true);
              warnings = warningsForNamedTopics(answer, named);
            } catch (error) {
              registrationError = messageFor(error);
            } finally {
              pendingSubscriptions.delete(pending);
              accepted = pending.accepted.size > 0;
              owe(pending.owner, [...pending.accepted]);
              pending.accepted.clear();
              if (accepted) invalidateRecovery(pending.owner);
              if (
                pending.subjects.size === 0 &&
                pending.claimed.size === 0 &&
                pending.already.size === 0
              )
                pendingFollows.delete(pending);
            }
            if (registrations.visit() !== visit) {
              return subscribedTopics([], already, [], [], registrationError);
            }
            const refused = added.filter((topic) =>
              expandSubscriptionTopics([topic]).some((subject) => dropped.includes(subject))
            );
            const kept = added.filter((topic) => !refused.includes(topic));
            if (added.length > 0 || claimed || accepted) await ledgerFollowedChanged();
            return subscribedTopics(kept, already, refused, warnings, registrationError);
          };
          return await inTopicTurns(requested, subscribe);
        }
        case EnvoyToolOperation.unsubscribe: {
          if (vars.shuttingDown) throw new Error(STOPPING_UNSUBSCRIBES_NOTHING);
          if (vars.sessionID === "" && (await isSubagent(context))) {
            if (vars.parentTopicRelay === undefined)
              throw new Error("no parent Envoy relay was found");
            const removed = await vars.parentTopicRelay.unsubscribe(
              subagentTopicTarget,
              topicsFor(parameters, [...subagentTopicTarget.topics.keys()])
            );
            return toolSuccess(`Unsubscribed: ${removed.join(", ") || "(none)"}`, { removed });
          }
          const target = vars.sessionID;
          const asking = hostSessionID();
          const inbox = legacyAgentSubject(target);
          const named = namedTopicsFor(parameters);
          const own =
            asking === target
              ? new Set([...followed, ...(ledger?.state().topics ?? [])])
              : (leftRecords.get(asking)?.own ?? []);
          const local = leftRecords.get(asking)?.local ?? [];
          const opening = leftRecords.get(asking)?.opening?.subjects ?? [];
          const pending = [...pendingFollows].filter((each) => each.owner === asking);
          const candidates = [
            ...new Set(
              named === undefined
                ? [
                    ...own,
                    ...local,
                    ...opening,
                    ...acceptedFollows(asking),
                    ...pending.flatMap((each) => [
                      ...each.subjects,
                      ...each.claimed,
                      ...each.already,
                    ]),
                  ]
                : expandSubscriptionTopics(named)
            ),
          ].filter((subject) => subject !== inbox && subject !== legacyAgentSubject(asking));
          return await inTopicTurns(
            candidates,
            async () => {
              if (vars.shuttingDown) throw new Error(STOPPING_UNSUBSCRIBES_NOTHING);
              if (target !== vars.sessionID)
                throw new LoggableError("the session changed before unsubscribing");
              const cancelled = disown(asking, candidates);
              const notices = new Set(registrationState.pluginRoleSubjects());
              const openingAdmitted =
                asking === target ? projectionCurrent(asking) : movedProjectionCurrent(asking);
              const keeps = (subject: string): boolean =>
                notices.has(subject) || (openingAdmitted && openingWants(asking, subject));
              const kept = candidates.filter(keeps);
              const released = kept.filter(
                (subject) =>
                  openingAdmitted &&
                  openingWants(asking, subject) &&
                  roleTopicFollows.releaseOwn(subject)
              );
              const removed = candidates.filter((subject) => !keeps(subject)).filter(dropFollow);
              if (removed.length > 0) invalidateRecovery(target);
              const publicRemoved = removed.filter((topic) => !topic.startsWith(ROLE_TOPIC_PREFIX));
              const registryRemoved = publicRemoved.filter((topic) => !childTopicHeld(topic));
              const observed = shortRegistryKeysFor(target);
              const registryOnly = namedShortRegistryRemovals(
                named === undefined
                  ? undefined
                  : candidates.filter((subject) => !keeps(subject) && !childTopicHeld(subject)),
                removed,
                observed
              );
              const exactShortKeys = registryOnly === undefined ? [] : [...registryOnly.values()];
              if (
                removed.length > 0 ||
                released.length > 0 ||
                registryOnly !== undefined ||
                (asking === target && cancelled.length > 0)
              )
                await ledgerFollowedChanged(publicRemoved, exactShortKeys);
              let registrationError: string | undefined;
              if (registryRemoved.length > 0 || exactShortKeys.length > 0) {
                try {
                  if (target !== vars.sessionID)
                    throw new LoggableError("the session changed before unsubscribing");
                  invalidateRecovery(target);
                  await client.unsubscribe({
                    sessionID: target,
                    topics: registryRemoved,
                    exactTopics: vars.hasRelayedSubagentTopics,
                    shortRegistryKeys: observed,
                    exactShortKeys,
                  });
                  invalidateRecovery(target);
                  if (observed !== undefined) {
                    for (const topic of vars.hasRelayedSubagentTopics
                      ? registryRemoved
                      : expandSubscriptionTopics(registryRemoved))
                      observed.delete(topic);
                    for (const topic of registryOnly?.keys() ?? []) observed.delete(topic);
                  }
                  if (registryOnly !== undefined) removed.push(...registryOnly.keys());
                  if (target === vars.sessionID) {
                    await ledger?.released(registryRemoved, exactShortKeys);
                    if (registryRemoved.length > 0) await registerSession();
                  }
                } catch (error) {
                  registrationError = messageFor(error);
                }
              }
              const unsubscribed = `Unsubscribed: ${removed.join(", ") || "(none)"}`;
              const held = registrationState.heldRole();
              const lastsFor =
                held !== undefined
                  ? `holds role ${held}`
                  : `claims role ${roleTopicFollows.role()?.role}`;
              return toolSuccess(
                kept.length === 0
                  ? unsubscribed
                  : `${unsubscribed}\nKept (they last while this session ${lastsFor}): ${kept.join(", ")}`,
                {
                  removed,
                  ...(kept.length === 0 ? {} : { kept }),
                  ...(registrationError === undefined ? {} : { registrationError }),
                }
              );
            },
            sharedInterestTurns
          );
        }
        case EnvoyToolOperation.listInterests: {
          if (vars.sessionID === "" && (await isSubagent(context))) {
            const topics = [...subagentTopicTarget.topics.keys()];
            return toolSuccess(JSON.stringify({ topics }, null, 2), {
              interests: topics.map((topic) => ({ topic, source: "live" })),
            });
          }
          const registry = await client.getInterest(vars.sessionID);
          const agentPrefix = legacyAgentSubject("");
          const registryTopics = registry.topics.filter((topic) => {
            const subject = legacyTwin(topic) ?? topic;
            return !(
              subject.startsWith(agentPrefix) &&
              isTaskSubagentAddress(subject.slice(agentPrefix.length))
            );
          });
          const interests = mergeInterestSources(
            vars.hasRelayedSubagentTopics
              ? registryTopics.filter(
                  (topic) =>
                    parentTopicHeld(topic) ||
                    (!childTopicHeld(topic) && !parentTopicHeld(topic, pendingSubagentRemovals))
                )
              : registryTopics,
            [...followed]
          );
          return toolSuccess(
            JSON.stringify({ ...registry, topics: [...interests.keys()] }, null, 2),
            {
              interests: [...interests].map(([topic, source]) => ({ topic, source })),
            }
          );
        }
        case EnvoyToolOperation.inbox:
          return toolSuccess(JSON.stringify(inbox, null, 2), { count: inbox.length });
        case EnvoyToolOperation.send: {
          const targetSessionID = stringFor(parameters, "session_id");
          const idempotencyKey = parameters.idempotency_key;
          const result = await client.send({
            sourceSessionID: await replyAddress(context),
            targetSessionID,
            message: stringFor(parameters, "message"),
            ...(typeof idempotencyKey === "string" ? { idempotencyKey } : {}),
            ...toMessageMetadata(parameters as MessageMetadataArguments),
          });
          if (result.keyTaken !== undefined) {
            return toolSuccess(keyTakenText(result, "envoy_send"), keyTakenDetails(result));
          }
          return toolSuccess(sendConfirmationText(result), {
            event_id: result.envelope.event_id,
            recipient: result.recipient,
            recipient_state: result.recipientState,
            confirmed: result.confirmed,
            state: result.state,
            ...(result.lastSeen === undefined ? {} : { last_seen: result.lastSeen }),
          });
        }
        case EnvoyToolOperation.publish: {
          const topic = stringFor(parameters, "topic");
          const inSubagent = await isSubagent(context);
          const source = inSubagent
            ? await resolveEnvoySession(
                context.sessionManager.getSessionFile(),
                context.sessionManager.getSessionId()
              )
            : vars.sessionID;
          const result = await client.publish({
            sourceSessionID: source,
            topic,
            message: stringFor(parameters, "message"),
            ...toMessageMetadata(parameters as MessageMetadataArguments),
          });
          if (result.keyTaken !== undefined) {
            return toolSuccess(keyTakenText(result, "envoy_publish"), keyTakenDetails(result));
          }
          const undelivered =
            result.kept !== true && source !== "" && result.holder === source && inSubagent;
          const published = publishConfirmationText(result, { senderNamed: source !== "" });
          return toolSuccess(
            undelivered
              ? `${published}\nNot delivered: that holder is the session this subagent sends as, and the listener drops a message whose source session is its recipient, so the agent that spawned you did not receive it. Reach it with a write to its agent:// address instead.`
              : published,
            {
              event_id: result.envelope.event_id,
              topic,
              ...publishResultDetails(result),
              ...(undelivered ? { undelivered_echo: true } : {}),
            }
          );
        }
        case EnvoyToolOperation.setRole: {
          const role = stringFor(parameters, "role");
          refuseClaimWhileStopping(role);
          let target = vars.sessionID;
          let claimAdopted = false;
          const moved = await registrationState.roleMoves.run(
            async (handle) => {
              refuseClaimWhileStopping(role);
              target = vars.sessionID;
              handle.actFor(target);
              requireSessionRoleFor(target, role);
              const held = registrationState.heldRole();
              const moving = held !== undefined && listenerRoleKey(held) !== listenerRoleKey(role);
              const bound = registrationState.pluginRoleSubjects();
              if (moving && bound.length > 0) {
                throw new Error(
                  `This session holds role ${held}, and ${bound.join(", ")} lasts only while it does; envoy_role_set does not move it to ${role}`
                );
              }
              const claimed = await handle.claimRole(role);
              if (
                claimed.claimed &&
                sessionOpen(target) &&
                registrationState.holdSessionID() === target &&
                registrationState.holdsRoleTopic(ROLE_TOPIC_PREFIX + role)
              )
                endHostOpenings(target, role);
              await registerRoleTopics(handle, target).catch((error: unknown) => {
                if (!claimed.claimed || !stepWasRefused(error)) throw error;
              });
              return {
                released: moving ? held : undefined,
                warnings: claimed.claimed ? claimed.warnings : [],
                following: heldTopicsOpen() ? roleTopicFollows.subjects() : [],
              };
            },
            (refusal) => {
              claimAdopted = refusal.claimAdopted;
            }
          );
          if (moved === undefined) {
            refuseClaimWhileStopping(role);
            throw sessionLeftDuringClaim(target, role, claimAdopted);
          }
          const { released, warnings, following } = moved;
          const held =
            released === undefined
              ? `Now holding role: ${role}`
              : `Now holding role: ${role} (released role ${released})`;
          return toolSuccess(
            [
              held,
              ...(following.length === 0
                ? []
                : [
                    `Following while it holds the role (${ROLE_TOPICS_VAR}): ${following.join(", ")}`,
                  ]),
              ...warnings.map((warning) => `Listener warning: ${warning}`),
            ].join("\n"),
            {
              role,
              ...(released === undefined ? {} : { released }),
              ...(warnings.length === 0 ? {} : { warnings }),
              ...(following.length === 0 ? {} : { following }),
            }
          );
        }
        case EnvoyToolOperation.getRole: {
          const role = await client.getRole(stringFor(parameters, "role"));
          const held = { ...role, holder_state: holderStateOf(role) };
          return toolSuccess(JSON.stringify(held, null, 2), held);
        }
        case EnvoyToolOperation.whoami: {
          const inSubagent = await isSubagent(context);
          const address = await replyAddress(context, "", inSubagent);
          const direct = isTaskSubagentAddress(address);
          const subagent = inSubagent
            ? {
                session_id: context.sessionManager.getSessionId(),
                note: direct
                  ? "Replies to session_id reach this task subagent directly."
                  : address === ""
                    ? "This task subagent has no reply address. Use the host's agent:// address to message it from this process."
                    : "This session is a task subagent and registers no Envoy session of its own; a reply to session_id reaches the agent that spawned it, which relays it with a write to your agent:// address. Your own envoy_publish never reaches that agent — use a write to its agent:// address for that hop.",
              }
            : undefined;
          return toolSuccess(
            JSON.stringify(
              {
                session_id: address,
                machine_id: machineID(),
                dir: vars.sessionDirectory || context.cwd,
                ...(subagent === undefined ? {} : { subagent }),
              },
              null,
              2
            ),
            {
              sessionID: address,
              topics: inSubagent ? [...subagentTopicTarget.topics.keys()] : [...followed],
              ...(subagent === undefined ? {} : { subagent }),
            }
          );
        }
        case EnvoyToolOperation.listSessions: {
          const machine = optionalStringFor(parameters, "machine");
          const directory = optionalStringFor(parameters, "dir");
          const title = optionalStringFor(parameters, "title");
          const sessions = await client.listSessions({
            directory,
            title,
            include: "unresponsive",
          });
          const result = sessionsOnMachine(sessions, machine);
          return toolSuccess(JSON.stringify(result, null, 2), {
            count: result.length,
            unresponsive: result.filter((session) => session.state === "unresponsive").length,
            machine,
            dir: directory,
            title,
          });
        }
        case EnvoyToolOperation.slackPost: {
          const posted = await postSlackReply({
            channel: stringFor(parameters, "channel"),
            threadTs: optionalStringFor(parameters, "thread_ts"),
            text: stringFor(parameters, "text"),
          });
          return toolSuccess(
            posted.threadTs === undefined
              ? `posted ${posted.ts} in ${posted.channel}`
              : `posted ${posted.ts} in ${posted.channel}, thread ${posted.threadTs}`,
            {
              channel: posted.channel,
              ...(posted.threadTs === undefined ? {} : { thread_ts: posted.threadTs }),
              ts: posted.ts,
            }
          );
        }
      }
    } catch (error) {
      return toolFailure(error);
    }
  }
}

function schemaFor(pi: PiApi, operation: EnvoyToolOperation): unknown {
  const spec = envoyToolSpecs.find((candidate) => candidate.operation === operation);
  if (spec === undefined) throw new Error(`missing Envoy tool specification for ${operation}`);
  return pi.zod.object(spec.arguments(zodSchemaApi(pi.zod)));
}

function stringFor(parameters: Record<string, unknown>, key: string): string {
  const value = parameters[key];
  if (typeof value !== "string") throw new TypeError(`${key} must be a string`);
  return value;
}

function optionalStringFor(parameters: Record<string, unknown>, key: string): string | undefined {
  const value = parameters[key];
  if (value === undefined) return undefined;
  if (typeof value !== "string") throw new TypeError(`${key} must be a string`);
  return value;
}

function isStringArray(value: unknown): value is readonly string[] {
  return Array.isArray(value) && value.every((entry: unknown) => typeof entry === "string");
}

function namedTopicsFor(parameters: Record<string, unknown>): readonly string[] | undefined {
  const value = parameters.topics;
  if (value === undefined) return undefined;
  if (!isStringArray(value)) throw new TypeError("topics must be strings");
  return value;
}

function topicsFor(
  parameters: Record<string, unknown>,
  fallback: readonly string[]
): readonly string[] {
  const named = namedTopicsFor(parameters);
  return named === undefined ? fallback : expandSubscriptionTopics(named);
}

function subscribedTopics(
  added: string[],
  already: string[],
  refused: string[],
  warnings: readonly string[],
  registrationError?: string
): ToolResult {
  const lines = [
    registrationError === undefined
      ? `Subscribed: ${added.join(", ") || "(none new)"}`
      : `Could not register subscriptions: ${registrationError}`,
  ];
  if (refused.length > 0) {
    lines.push(`Refused by the listener for this session's projects: ${refused.join(", ")}`);
  }
  if (warnings.length > 0) lines.push(`Warnings: ${warnings.join("; ")}`);
  return toolSuccess(lines.join("\n"), {
    added,
    already,
    ...(refused.length === 0 ? {} : { refused }),
    ...(warnings.length === 0 ? {} : { warnings }),
    ...(registrationError === undefined ? {} : { registrationError }),
  });
}
