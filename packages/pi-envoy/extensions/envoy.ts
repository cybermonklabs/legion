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
import type { ConsumerDeliverySnapshot } from "@legion/envoy-client/consumer-delivery";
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
  type LedgerSnapshot,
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
import { askNudgeSetting } from "@legion/envoy-client/envoy-config";
import {
  DEFAULT_TMUX_PLACE_CACHE_MS,
  heartbeatRetryDelayMs,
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
  inboundRestoredNoticeText,
  inboundUnavailable,
  inboundUnavailableNoticeText,
} from "@legion/envoy-client/inbound-outage";
import { connectListenerRelay } from "@legion/envoy-client/listener-relay";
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
  NoRelaySubjectError,
  RegistrationStoppingError,
  refusedTopicsNoticeText,
  registerWithRelay,
} from "@legion/envoy-client/relay-registration";
import {
  readSessionAnswers,
  recoverSessionAnswersSnapshot,
  sessionAnswersFailureLine,
} from "@legion/envoy-client/session-answers";
import {
  sessionConfigFile,
  sessionDispatchSettings,
  sessionDispatchUrl,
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
  type AgentStreamHistoryRead,
  AgentStreamPublisher,
  type AgentStreamSettingsState,
  type DispatchMessageCardDetails,
  modelReference,
} from "@legion/pi-shared/agent-stream";
import { withDeliveredPictures } from "@legion/pi-shared/delivery-pictures";
import { currentSessionID } from "@legion/pi-shared/dispatch-session-id";
import {
  type AcceptedUserTurn,
  HANDLED_ATTEMPT_ENTRY,
  handledAttemptKey,
  MOVED_BTW_REFUSAL,
  MOVED_COMMAND_REFUSAL,
  slashCommandFrom,
  type TypedInputOutcome,
  typedInputReply,
} from "@legion/pi-shared/dispatch-user-turn";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import {
  dropInjectedUserTurn,
  endInjectedUserTurns,
  forgetInjectedUserTurns,
  matchInjectedUserTurn,
  messageTag,
  noteInjectedUserTurn,
  noteTypedUserTurn,
} from "@legion/pi-shared/injected-user-turns";
import { LOCAL_ENVOY_NOTICE, publishEnvoyPluginInterface } from "@legion/pi-shared/interface";
import type {
  ContentBlock,
  ContextUsage,
  ImageContent,
  PiApi,
  SessionContext,
  SessionSwitchReason,
  SideTurn,
  ToolResult,
} from "@legion/pi-shared/pi-types";
import { processResources } from "@legion/pi-shared/process-resources";
import {
  claimEnvoyRole,
  type LegionNoticeSubscription,
  type LegionRoleClaim,
  type LegionRoleClaimInstance,
  legionRoleClaimBridge,
  RoleNotHeldError,
  subscribeLegionNotice,
} from "@legion/pi-shared/role-claim-bridge";
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping";
import { everyRowSkills } from "@legion/pi-shared/role-skills";
import { historyFence, isHistoryNotLoaded, readHistory } from "@legion/pi-shared/session-history";
import { declareSessionReducers, readReducer } from "@legion/pi-shared/session-reducers";
import { dispatchCommandHead } from "@legion/pi-shared/shell-command";
import { CONTROLLER_START_TAG } from "@legion/pi-shared/startup-turn";
import {
  hostAgentRoster,
  type LiveAgentSession,
  liveAgentSession,
  liveSessionCompacting,
  type SessionIdentityContext,
  subagentSessionCheck,
} from "@legion/pi-shared/subagent-session";
import { toolFailure, toolSuccess } from "@legion/pi-shared/tool-result";
// The namespace, not named imports: a host without one of the exports read below leaves it
// undefined rather than failing the extension's load.
import * as ompHost from "@oh-my-pi/pi-coding-agent";
import type { UserInputBuiltinCommand } from "@oh-my-pi/pi-coding-agent/extensibility/extensions/send-user-input-handler";
import { logger as hostLogger, postmortem, procmgr, VERSION } from "@oh-my-pi/pi-utils";
import { encode } from "@toon-format/toon";
import { connect, Events, StringCodec } from "nats";
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
};
import { CARD_DELIVERED_ENTRY, CardAges, NO_CARD_TIMES } from "../src/card-age";
import {
  CardWake,
  cardWakeRecord,
  type EnvoyCardMarker,
  STARTUP_TURN_CAP_MS,
  startupTurnCap,
} from "../src/card-wake";
import { controllerInbound } from "../src/controller-inbound";
import {
  COMMAND_RECEIPT_ENTRY,
  type CommandAddress,
  type CommandReceipt,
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
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
  replayOmissions,
} from "../src/missed-messages";
import { opensAsk } from "../src/opens-ask";
import {
  createRegistrationState,
  type DialLimit,
  type RegistrationInput,
  type TaskHandle,
} from "../src/registration-state";
import { createRoleTopicFollows, ROLE_TOPICS_VAR, readRoleTopics } from "../src/role-topics";
import { scrubbedHost, scrubbedLogger } from "../src/scrubbed-host";
import { ServerClock } from "../src/server-clock";
import { bindServiceRequester } from "../src/service-requester";
import {
  ANSWERS_SENT_ENTRY,
  answersTakesReducer,
  type CarriedAnswers,
  carriedAnswers,
  isPrivateContextRequest,
  LEGACY_OMISSIONS,
  LeftSessionRead,
  type TranscriptReader,
  withoutSessionAnswers,
  withSessionAnswers,
} from "../src/session-answers-context";
import { type SessionInbound, sessionInbound } from "../src/session-inbound";
import {
  ASK_REMINDER_MESSAGE,
  LEGION_MANAGED_ENTRY,
  ROLE_CLAIM_ENTRY,
  type RoleClaimEntry,
} from "../src/session-records";
import { ENVOY_UNCARRIED, envoySessionReducers } from "../src/session-reducers";
import {
  deregisterAndDrain,
  SHUTDOWN_DEADLINE_MS,
  SHUTDOWN_RELEASE_MS,
} from "../src/session-shutdown";
import { sideTurn } from "../src/side-turn";
import { registerStaleAsksStop } from "../src/stale-asks-stop";
import { followBoundMs, startTradeBoundMs } from "../src/start-bound";
import { gatedLogger } from "../src/stop-gates";
import { STOP_WITHDRAWN_ENTRY, type StopWithdrawn } from "../src/stop-withdrawn";
import { stepWasRefused, taskWasAbandoned } from "../src/task-queue";
import {
  AGENT_STREAM_BRANCH_ENTRY,
  branchAfter,
  branchNewestFirst,
  DISPATCH_FIRST_ENTRY,
  isControllerStartTurn,
  journalMessageFingerprint,
  journalUserTurn,
  journalUserTurnIds,
  type LegionTurnOrigin,
  type NativeUserTurn,
  nativeMessageFingerprint,
  nativeRuntimeContext,
  nativeUserTurn,
  ordinaryStreamMessage,
  RUNTIME_CONTEXT_ENTRY,
  runtimeTranscriptOrder,
  type TranscriptBranchDecision,
  type TranscriptBranchPosition,
  type TranscriptBranchRebuild,
  type TranscriptBranchView,
  type TurnOrigins,
  transcriptBranchDecision,
  transcriptBranchLeaf,
  transcriptEntryId,
  transcriptHistoryStart,
  transcriptMessage,
  transcriptMessages,
  transcriptTags,
  transcriptViewBranch,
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
import {
  MESSAGE_TAKEN_ENTRY,
  messageTaken,
  NO_TAKES,
  type SessionTakes,
} from "../src/untaken-messages";
import { type CardDelivery, UnwrittenFrames } from "../src/unwritten-frames";
import { registerEnvoyMessageRenderer } from "./envoy-message-renderer";
import { registerEnvoyWhoamiCommand } from "./envoy-whoami-command";

const SESSION_REDUCERS = {
  ...envoySessionReducers(historyFence),
  takes: answersTakesReducer(historyFence),
};

// Oh My Pi's lock-free read of a stored transcript, through which a request reads the session the
// host left while it waited (`LeftSessionRead`), and its count of whole reads, where that read
// counts; undefined on a host without every export it uses.
const transcriptReader: TranscriptReader | undefined =
  typeof ompHost.loadEntriesFromFile === "function" &&
  typeof ompHost.migrateToCurrentVersion === "function" &&
  typeof ompHost.applyToolResultPrunes === "function" &&
  typeof ompHost.applyEntryPatches === "function" &&
  typeof ompHost.resolveSessionLeafId === "function" &&
  typeof ompHost.SessionManager === "function" &&
  typeof ompHost.SessionManager.historyFallbacks === "object"
    ? ompHost
    : undefined;

// The host's built-in slash commands, each marked when only its terminal runs it, which our fork
// exports beside `sendUserInput`. Loaded once and never awaited, through
// a dynamic import because a static one would fail the whole extension's load on a host without
// the module; such a host lists no built-ins.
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

// The model and thinking level the live session reports, read through the same getters the host's
// `/model` and `/effort` read: `model`, `getAvailableModels()`, `configuredThinkingLevel()` (what
// `/effort` reports, undefined for the model's default) and `getAvailableEffortSelectors()` (what
// `/effort` offers, empty for a model with no adjustable thinking). Unreported with no live session,
// or on a build that lacks any of the four. A model whose provider or id is empty is skipped.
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

/**
 * The dial `dialNats` opens this session's NATS connection with: nats.js's own `connect` with the
 * redials every plugin makes (`NATS_DIAL_PLAN`), unless a test put a stand-in in its place, which
 * dials once unless the test gives it a plan of its own. Production never sets one.
 *
 * The stand-in lives on `globalThis` under a process-wide symbol rather than in a binding of this
 * module, because a suite loads this entry many times over — each `import("./envoy.ts?<row>")` is
 * a module of its own, with a closure of its own — and one setter call has to reach every
 * instance. It is the rule the Envoy session record is kept under for the same reason
 * (`src/envoy-session.ts`).
 */
const NATS_CONNECT = Symbol.for("legion.pi-envoy.nats-connect");

interface NatsDialStandIn {
  readonly connect: typeof connect;
  readonly plan: NatsDialPlan;
  /** How the stand-in's dials wait between them, where its test sets that. */
  readonly waits: Pick<NatsDialHooks, "delay" | "random">;
}

interface GlobalNatsConnect {
  [key: symbol]: NatsDialStandIn | undefined;
}

const natsConnectStore = globalThis as unknown as GlobalNatsConnect;

/** A stand-in's plan unless its test gives one: one dial, so a row that holds NATS down fails
 *  each pass's dial at once. */
const DIAL_ONCE: NatsDialPlan = { firstDelayMs: 0, maxDelayMs: 0, budgetMs: 0 };

export function setNatsConnectForTests(
  dial: typeof connect,
  plan: NatsDialPlan = DIAL_ONCE,
  waits: Pick<NatsDialHooks, "delay" | "random"> = {}
): void {
  natsConnectStore[NATS_CONNECT] = { connect: dial, plan, waits };
}

// The slot outlives every instance of this entry in the process, so a file that set a stand-in
// clears it when it ends; otherwise every later file of the same `bun test` process dials that
// file's stand-in, with that file's state. Production callers never call this.
export function resetNatsConnectForTests(): void {
  delete natsConnectStore[NATS_CONNECT];
}

/** The directory of this module: `dist/` in a packed build (`dist/envoy.js`), `extensions/` when
 *  it runs from source. */
const MODULE_DIRECTORY = dirname(fileURLToPath(import.meta.url));

/**
 * What this plugin's NATS connection names as its build after its name (`clientConnectionName`),
 * which legacy-subjects-gate.sh reads from the hub's census of connections: the build-commit stamp
 * the worker image writes beside the packed bundle, else, for a packed build, the release version
 * its manifest carries, else none (a plugin run from its source). A test replaces it.
 */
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

/** This plugin's build as its NATS connection names it, read at each dial. */
function connectionBuild(): string | undefined {
  return clientBuild(
    buildSource.stamp,
    buildSource.packed ? { name: packageName, version: packageVersion } : undefined
  );
}

/**
 * Whether this process has logged that a session it decides for is not the one a session pod's
 * launch named for its role (`sessionRoleRefusal` in the entry). The line is logged once per
 * process, whichever extension instance of it decides first, and an instance may come from a
 * later load of this entry (each top-level session of an ACP host), so the mark lives on
 * `globalThis`, as the NATS stand-in above does.
 */
const SESSION_ROLE_LOGGED = Symbol.for("legion.pi-envoy.session-role-logged");

interface GlobalSessionRoleLogged {
  [key: symbol]: true | undefined;
}

const sessionRoleLoggedStore = globalThis as unknown as GlobalSessionRoleLogged;

// The mark outlives every instance of this entry in the process, so a suite clears it between
// rows, as it clears the NATS stand-in above. Production callers never call this.
export function resetSessionRoleLoggedForTests(): void {
  delete sessionRoleLoggedStore[SESSION_ROLE_LOGGED];
}

const NATS_RETRY_INTERVAL_MS = 15_000;
/** Why the session's relay subject went when nats.js closed its connection and named no error. */
const RELAY_CONNECTION_CLOSED = "the NATS connection closed";
/** How long a delivery waits for the pictures it embeds before it goes out as text alone. */
const DELIVERY_PICTURES_TIMEOUT_MS = 20_000;
/** The most BTW event ids an instance remembers, so a failure notice naming one stays inert. */
const BTW_EVENTS_LIMIT = 1_000;
/** The line a late BTW's card ends with: it runs nothing and asks for nothing. */
const LATE_BTW_NOTE =
  "This BTW was asked while this session was not taking messages. It is shown for your " +
  "information only: it runs no side turn and needs no answer. Dispatch shows whether it was " +
  "answered.";
/** What the sender of a person's targeted Dispatch request to a Legion controller is told when
 *  the request does not match the copy Dispatch stored (`checkControllerRequest`). */
const CONTROLLER_UNMATCHED_REQUEST =
  "The message was not sent: it does not match the request Dispatch stored for this controller.";
// Use Dispatch's accept window, measured from confirmation on Pi's clock.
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
  // Model and effort commands can be handled without changing a setting.
  // Only their recognized output reports a terminal outcome.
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

/**
 * Aside and Steer go through `pi.sendMessage` on every OMP build; BTW only where the host has a
 * side turn (`sideTurn` in src/side-turn.ts), so a host without one omits that mode.
 * Every registration of this extension advertises at least `aside` and `steer`,
 * and a plain send to its session never reads `no_receiver`: the listener gives that answer only
 * to a running session that advertises no delivery mode.
 */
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

/**
 * The identity a delivery is claimed under, each field read on its own by the shared rule for it
 * (`DedupeIdentitySchema`): a field the rule refuses identifies nothing, and a valid sibling still
 * does. `renderInbound` renders a frame whose `dedupe_key` is empty, and that frame's `event_id`
 * must still recognise its second copy.
 */
const ClaimIdentitySchema = DedupeIdentitySchema.extend({
  event_id: DedupeIdentitySchema.shape.event_id.catch(undefined),
  dedupe_key: DedupeIdentitySchema.shape.dedupe_key.catch(undefined),
  source: DedupeIdentitySchema.shape.source.catch(undefined),
  source_event_id: DedupeIdentitySchema.shape.source_event_id.catch(undefined),
});

const OPEN_ASKS_TIMEOUT_MS = 3_000;

/**
 * How long a person's direct message waits on Dispatch's acceptance before it arrives as a card
 * instead: the frames on the agent subject are delivered one at a time, so a hung Dispatch must
 * not hold every message behind this one for the client's own minute.
 */
const USER_TURN_ACCEPT_TIMEOUT_MS = 10_000;

/**
 * What the hidden self-check asks the agent, over a snapshot of its own conversation. It names
 * the session's own open asks, each with its age, then asks whether the agent is waiting on a
 * human for something those asks do not cover. With none it says the session has none, not that
 * Dispatch has none: another session's open ask can cover the wait, so the prompt must not deny
 * that such an ask exists. Each question is cut to its first line by the rule the turn-end
 * stale-ask check prints it by (`sanitizeAskQuestionHead`), so both prompts name one ask in the
 * same words.
 * One word comes back; only WAITING buys the visible turn.
 * A reply a human already said they will send and that is on its way, such as a go-ahead message
 * the user promised, is an event, so PROCEEDING: WAITING would buy a steer to ask for it.
 * Something a human put off for later ("I'll take a look later") or promised and then did not
 * send is not on its way, so it stays WAITING: an agent waits on a human only through an open
 * ask. WAITING excludes a wait the listed asks cover, and PROCEEDING counts a wait any open ask
 * covers, another session's included.
 */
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

/**
 * A verdict whose first word is WAITING, after any markdown emphasis or quoting — the reply
 * convention the Legion phase-stall follow-up already uses (`packages/pi-legion/src/phase-stall.ts`).
 * Case-sensitive and first-word-only on purpose: "NOT WAITING", "I am WAITING on Sami" and
 * "Waiting." are all PROCEEDING here, because a false WAITING is the expensive error — the
 * steer it buys asserts the agent said it is waiting, which sends it to page a human with a
 * question nobody had, while a false PROCEEDING is only the silence of the status quo.
 */
const WAITING_VERDICT = /^\W*WAITING\b/;

/** The other choice, named anywhere in the reply: the model echoing the question, not answering it. */
const ECHOED_CHOICE = /\bPROCEEDING\b/;

const isWaitingVerdict = (reply: string): boolean =>
  WAITING_VERDICT.test(reply) && !ECHOED_CHOICE.test(reply);

/**
 * Bound on the self-check, imposed by the extension's own clock rather than the host's: it is a
 * whole-context model call on the session's own model, so it costs what a short turn costs; a
 * minute is long enough for a large context on a slow provider and short enough that a wedged
 * one does not hold the stop window open all night. `ENVOY_SELF_CHECK_TIMEOUT_MS` moves it for a
 * deployment whose provider is slower than that — past the bound the check is simply silent, so
 * one set too low turns the nudge off rather than making it wrong.
 */
const ASK_SELF_CHECK_TIMEOUT_MS = 60_000;

/**
 * Most self-checks one armed period pays for. Work re-arms the check, so an unattended run that
 * keeps working would otherwise buy a hidden model call after every settle; five bounds that.
 */
const ASK_CHECKS_PER_PERIOD = 5;

const UNASKED_WAIT_REMINDER =
  "You just said you are waiting on a human for something no open ask in Dispatch covers. " +
  "Open it now: an ask block in the document it concerns (dispatch doc-edit), or " +
  "dispatch ask for a to-do only a human can do, naming exactly what you need and from whom.";

/**
 * One arming period of the run-end nudge. A person's typed input or Dispatch card arms a period.
 * `check_due` is the outstanding check, in the shape of the host's own todo reminder: arming owes
 * one, a completed check spends it, the agent's next real work — a successful tool call that ran
 * anything but `dispatch` commands the ledger records — owes another, and opening the ask itself
 * spends it, since the nudge has nothing left to say about that stop. A turn that only replies and
 * stops does no work, so the nudge's own continuation can never owe one, which is what keeps it
 * from nudging itself forever. `checks` counts the ones spent, capped at `ASK_CHECKS_PER_PERIOD`.
 *
 * `baseline_as_of` is the server clock the period's next Dispatch read asks from, and it moves
 * after every self-check to that snapshot's `as_of`. This keeps the check's view current while the
 * session works between settles.
 *
 * In-memory only, for the life of this process's session. A cold start or a session change begins
 * at period 0, which the stop guard refuses, so nothing nudges before the next person-authored
 * input arms a period — no transcript entry buys anything beyond that.
 */
interface AskAwarenessState {
  readonly session_id: string;
  readonly period: number;
  readonly baseline_as_of: string | null;
  readonly check_due: boolean;
  readonly checks: number;
}

/**
 * A settle the stop-time check is about: its context and the side turn that context offers, how
 * many runs had started by then, and the awareness generation then, so a user turn between the
 * settle and its check is caught.
 */
interface AskSettle {
  readonly context: SessionContext;
  readonly ask: SideTurn;
  readonly seenRun: number;
  readonly generation: number;
}

// A claim refused, or handed back, because the session it was decided for was no longer open:
// told apart from a claim that failed, since the session may be open again by the time its caller
// reads (a resume Oh My Pi rolled back during the hand-back).
class SessionLeftError extends Error {}

// A registration failure inside a reconcile pass, told apart from a failed role read: only the
// former warrants a `"reregistered"` regain on the next healthy tick.
class RegistrationError extends Error {}

// A subject this pass could not open (NATS unavailable). The registration needs the relay
// subject, so a pass that opened none fails its registration too and reports that instead
// (`RegistrationError`); this is left for a subject opened beside it, the agent-stream control
// subject, in a pass that did register the session and settle its role, as `decided` says: a
// bridge call goes on with its claim, a heartbeat counts the registration, and the next pass
// opens the subject.
class InboundError extends Error {
  readonly decided: boolean;
  constructor(message: string, decided: boolean, options?: ErrorOptions) {
    super(message, options);
    this.decided = decided;
  }
}

// Packed layout: this file is bundled to dist/envoy.js and prepack stages the repo skills/
// directory beside it at dist/skills.
const PACKED_SKILLS_DIRECTORY = resolve(MODULE_DIRECTORY, "skills");

function resolveSkillsDirectory(): string {
  const candidates = [
    PACKED_SKILLS_DIRECTORY,
    // Repo layout: this file runs from packages/pi-envoy/extensions/ and the
    // skills live at the repo root.
    resolve(MODULE_DIRECTORY, "../../../skills"),
  ];
  const found = candidates.find((directory) => existsSync(directory));
  if (!found) {
    throw new Error(`legion skills directory not found; tried: ${candidates.join(", ")}`);
  }
  return found;
}
const SKILLS_DIRECTORY = resolveSkillsDirectory();

function envoySkillsDirectory(): string {
  if (SKILLS_DIRECTORY === PACKED_SKILLS_DIRECTORY) return PACKED_SKILLS_DIRECTORY;
  return processResources(
    `legion.pi-envoy.skills.v1:${resolve(MODULE_DIRECTORY, "..")}:${packageVersion}`,
    createCheckoutEnvoySkills
  ).directory;
}

function createCheckoutEnvoySkills() {
  // Exclude Legion's partition: every skill a row of the role skill table names.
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
  return {
    directory,
    dispose: () => rmSync(directory, { recursive: true, force: true }),
  };
}

// Read once at load, so a plugin packed without the skill fails to load naming the file. A throw
// inside the `context` handler would not do that: Oh My Pi catches it and sends the request anyway.
const DISPATCH_FIRST_CONTEXT = readDispatchFirstContext(dispatchFirstSkillFile(SKILLS_DIRECTORY));

// The `dispatch` command this plugin ships: `bin/` is one directory above this module in both
// layouts (`<pkg>/dist/envoy.js` packed, `<pkg>/extensions/envoy.ts` in the repository). Oh My Pi
// snapshots `process.env` for its shell when it first runs one, after every extension has loaded,
// so `PATH`, `DISPATCH_HOST` and `ENVOY_CONFIG_FILE` below reach every shell command.
// The manifest's `omp.bin` has an Oh My Pi that supports it put `bin/` on `PATH` before this
// module loads, under the plugin's installed path. This module's own location is its realpath, and
// a realpath entry dies with its directory when a symlinked plugins root is re-pointed and the old
// target removed, so the plugin adds `bin/` itself only when no `PATH` entry already names it.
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
// The session's envoy.json, by Oh My Pi's rule: a named profile's `$PI_CODING_AGENT_DIR/envoy.json`,
// else the file `ENVOY_CONFIG_FILE` names, else the neutral file. The commands the session runs
// are handed the same file, so a `dispatch` command reads what this session reads. A location that
// cannot be worked out (a relative XDG_CONFIG_HOME, ENVOY_CONFIG_FILE or PI_CODING_AGENT_DIR) hands
// nothing on and turns both sections off.
const CONFIG_FILE = sessionConfigFile("omp", process.env);
if (CONFIG_FILE.path !== null) process.env.ENVOY_CONFIG_FILE = CONFIG_FILE.path;
/** What Dispatch requests this plugin makes on its own name it as: the program and the
 *  release it ships in. The `dispatch` command its sessions run names itself apart. */
const PI_ENVOY_USER_AGENT = `pi-envoy/${packageVersion}`;
/**
 * The session's Dispatch for one request of this extension's own, which has `ms` to answer: the
 * one builder (`sessionDispatchClient`), resolved again per call, so a Dispatch that moved takes
 * effect without a reload. Undefined when the session has no Dispatch configuration. `session` is
 * the session the request is made as, which is what a broker trade writes under: a caller acting
 * for one session hands that session in, since the live read moves to whichever session the host
 * is on by the time the request goes out.
 */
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

/** The host's logger, every message and field it is handed passing the scrub of the secrets this
 *  process holds (`../src/scrubbed-host`). Each extension instance writes through its own tell
 *  gate over it (`logger`, below), and only the stop's own lines are written to it directly
 *  (`releaseRoleClaims`). */
const scrubbedHostLogger = scrubbedLogger(hostLogger);

// Names this process in OMP_SERVICE_REQUESTER (`../src/service-requester`), over the value an omp
// started from another session's shell inherits, so each service this session asks Oh My Pi's
// service broker for names this process to agent-secrets-helper: Oh My Pi builds a service's
// environment from the shell's snapshot of `process.env` (above), which it takes after every
// extension has loaded and takes again from `process.env` at each refresh.
const serviceRequesterUnnamed = bindServiceRequester();
if (serviceRequesterUnnamed !== undefined) {
  scrubbedHostLogger.warn(
    "envoy: OMP_SERVICE_REQUESTER cannot name this process, so agent-secrets-helper signs for none of the services Oh My Pi's service broker runs for this session",
    { detail: messageFor(serviceRequesterUnnamed) }
  );
}

/** What `envoy_unsubscribe` answers once the session's stop has begun: it drops no topic. */
const STOPPING_UNSUBSCRIBES_NOTHING = "this session is stopping, so it unsubscribes nothing";

/**
 * The warning for a request to take `what` out of the listener's registry that the listener's
 * message bus did not answer (`isBusUnanswered`). The listener writes the record before it sets
 * the filter of the session's consumer, and it gives that answer also when only the filter update
 * met a NATS reconnect, so the record may already be without what the request named. The error
 * logged beside the warning says whether NATS was reconnecting. A registration sets the
 * consumer's filter to the topics it stores in the record (the listener's `registerPass`), so the
 * session's next one brings the filter in line with the record either way.
 */
const busUnansweredRemoval = (what: string): string =>
  `envoy: the listener's message bus did not answer a request to take ${what} out of the registry. ` +
  "The registry may already be without them. " +
  "The session's next registration sets its consumer's filter to the topics the registry holds.";

/**
 * Records `pending` as the latest promise of `key` in `latest`, settled either way, so whoever
 * waits for it waits for it to end without taking on its rejection. It leaves `latest` once it
 * has ended, unless a later one took its place by then.
 */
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

/** One frame claim, shared by its reservation and ordered handoff. */
interface RelayDeliveryClaim extends DeliveryClaim {
  releaseReservation(): void;
  handoff(work: () => Promise<void>): Promise<void>;
}

/** One delivery's Stop reservation, retained from accept through the host's unresolved answer.
 *  Continuations keep this object after withdrawal, not a process-wide set of message ids. */
interface PendingDispatchInput {
  readonly address: CommandAddress;
  readonly identity: DedupeIdentity | undefined;
  /** Aborted when Stop withdraws the input: the one mark of a withdrawal. */
  readonly cancellation: AbortController;
  /** Resolves when `cancellation` aborts, so a wait races it with no listener of its own. */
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

/** A rebuild of a session's ring (`restoreAgentStream`), with the Dispatch messages its view's
 *  live entries delivered and what the journal records of its live user turns. */
type AgentStreamRebuild = TranscriptBranchRebuild & {
  readonly handled: ReadonlySet<string>;
  readonly origins: TurnOrigins;
};

/** What a page of a session's older turns reads before it projects them (`restoreAgentStream`):
 *  the whole branch, its entries from its last `/clear`, the Dispatch messages those delivered and
 *  what the journal records of their user turns. */
interface AgentStreamPageRead {
  readonly active: readonly unknown[];
  readonly shown: readonly unknown[];
  readonly handled: ReadonlySet<string>;
  readonly origins: TurnOrigins;
}

type AgentStreamBranchRefreshCause = "navigation" | "arm";

/** What a branch refresh read before it changes anything (`readAgentStreamBranch`): the move the
 *  host made since the position the session's ring observed, a rebuild with the Dispatch messages
 *  its view's live entries delivered, and that position and its leaf as the read saw them, which
 *  a refresh that waited acts on only while the ring still observes both. */
interface AgentStreamBranchRead {
  readonly previous: TranscriptBranchPosition | undefined;
  readonly leaf: TranscriptBranchPosition["leaf"];
  readonly decision:
    | Exclude<TranscriptBranchDecision, TranscriptBranchRebuild>
    | AgentStreamRebuild;
}

/** The Dispatch messages the messages of `entries` delivered: of the tags those messages carry,
 *  the ones whose handled attempts the session records (`SESSION_REDUCERS.handled`). */
function handledLiveMessages(
  manager: SessionContext["sessionManager"],
  entries: readonly unknown[]
): ReadonlySet<string> {
  return readReducer(manager, SESSION_REDUCERS.handled, {
    attempts: [],
    messages: transcriptTags(entries),
  }).messages;
}

/** What the session's journal records of the user turns among `entries`
 *  (`SESSION_REDUCERS.origins`). */
function turnOriginsOf(
  manager: SessionContext["sessionManager"],
  entries: readonly unknown[]
): TurnOrigins {
  return readReducer(manager, SESSION_REDUCERS.origins, journalUserTurnIds(entries));
}

/** When a Stop reply expires: its own deadline, plus the late window while the stop's answer
 *  names withdrawals. The expiry and its timer both read this one rule. */
function stopReplyCutoff(
  stop: NonNullable<AgentStreamTurn["stop"]>,
  reply: { readonly expiresAt: number }
): number {
  return (
    reply.expiresAt + (stop.withdrawn.length === 0 ? 0 : AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS)
  );
}

function removeClaimBinding(
  instances: LegionRoleClaimInstance[],
  binding: LegionRoleClaimInstance
): void {
  const index = instances.indexOf(binding);
  if (index !== -1) instances.splice(index, 1);
  claimBindingFinalizer.unregister(binding);
}

const claimBindingFinalizer = new FinalizationRegistry<{
  readonly instances: LegionRoleClaimInstance[];
  readonly binding: LegionRoleClaimInstance;
}>(({ instances, binding }) => removeClaimBinding(instances, binding));

// Declaration-only loads have no shutdown event; only the host's hooks own their live factory.
function weakClaimBinding(
  weak: WeakRef<LegionRoleClaimInstance>,
  instances: LegionRoleClaimInstance[]
): LegionRoleClaimInstance {
  const binding: LegionRoleClaimInstance = {
    sessionID: () => weak.deref()?.sessionID() ?? "",
    claim: async (...args) => {
      const live = weak.deref();
      if (live !== undefined) return live.claim(...args);
      removeClaimBinding(instances, binding);
      return claimEnvoyRole(...args);
    },
    subscribe: async (...args) => {
      const live = weak.deref();
      if (live !== undefined) return live.subscribe(...args);
      removeClaimBinding(instances, binding);
      return subscribeLegionNotice(...args);
    },
  };
  return binding;
}

// A stopped route must remember its refusal without reaching the factory or its host manager.
function stoppedClaimBinding(sessionID: string): LegionRoleClaimInstance {
  const refuse = (target: string, role: string, call: string): never => {
    if (target === sessionID) throw new RoleClaimStoppingError(role);
    throw new Error(`Envoy has no active session for Legion ${call}: ${target}`);
  };
  return {
    sessionID: () => sessionID,
    claim: async (target, role) => refuse(target, role, "role claim"),
    subscribe: async (target, _topic, _context, role) =>
      refuse(target, role, "notice subscription"),
  };
}

export default async function envoyExtension(hostApi: PiApi): Promise<void> {
  // Every notice, tool answer and tool error this extension gives the host passes the scrub of
  // the secrets this process holds, the backstop under the rules that name no peer's text.
  const pi = scrubbedHost(hostApi);
  // Register synchronously before any hook can run or a resume snapshot can be admitted.
  declareSessionReducers(
    pi,
    [...ENVOY_UNCARRIED, MESSAGE_TAKEN_ENTRY],
    Object.values(SESSION_REDUCERS)
  );
  // Whether this session's stop has begun (`shutDownSession`), the one stop reading every gate
  // and every control-flow read below takes.
  let shuttingDown = false;
  // The stop gates (`../src/stop-gates`). Once the stop has begun,
  // the tell gate drops every pane notice (`notify`), held notice (`sendNotice`), notice to the
  // model and log line (`logger`) of this extension's own; the write gate refuses every ledger
  // entry and role record; and the client sends no call of the session's registration or role
  // state (`createEnvoyClient`'s `stopping`). Each reads `shuttingDown`. The stop's own lines go to
  // `scrubbedHostLogger`, which no gate holds. A relay frame already past `deliverRelayed`'s read
  // is a delivered message, not a notice: its card, its records and its answer pass no gate.
  const logger = gatedLogger(() => shuttingDown, scrubbedHostLogger);
  // A pane notice of the extension's own, through the tell gate: every `ui.notify` here goes
  // through this.
  const notify = (
    context: Pick<SessionContext, "ui"> | undefined,
    message: string,
    level: "info" | "warning"
  ): void => {
    if (!shuttingDown) context?.ui.notify(message, level);
  };
  logger.debug("extension instance loaded", { extension: import.meta.url });
  // The interface the Legion plugin reads (`@legion/pi-shared/interface`). `undefined` when an
  // Envoy entry at another interface version published first: that entry's object stays the one
  // Legion finds, and this instance pushes no claim instance onto it (first wins).
  const publishedInterface = publishEnvoyPluginInterface(import.meta.url);
  // Dispatch and Envoy as this session starts with them, each resolved on its own from the
  // session's envoy.json (`CONFIG_FILE`) and the variables over it. The dispatch-first context is
  // injected only where Dispatch is on at load. Dispatch's URL and token are re-read on every use
  // (`dispatchConfigFor`), so a Dispatch that moved - a new dispatch.serverUrl in envoy.json -
  // takes effect without /reload-plugins, and a file that has since broken fails with its own
  // error instead of quietly using the stale endpoint.
  const atStart = await sessionSettings(CONFIG_FILE, process.env, {
    cwd: process.cwd(),
    session: currentSessionID,
  });
  const { envoy } = atStart;
  // Dispatch for a caller acting as the session `session` names. The file and the variables are
  // read at this call, whoever the caller acts as, so only the session identity is pinned by the
  // name handed in: that name says which session a broker trade writes under, and the listener
  // answers 403 to a session presenting another's token. Every reply to a person's message
  // resolves through here for the session that reply names (`postDispatchReply`), so the actor a
  // reply names and the configuration it goes out under are one session and never two.
  const dispatchConfigFor = async (session: BrokerSessionName): Promise<ActiveDispatchConfig> => {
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
  };
  // Inbound messages arrive over NATS, or through the listener's relay socket where the settings
  // say `ENVOY_INBOUND=listener`: an Envoy with neither (no NATS server, a seed that was refused, or
  // a relay socket its settings cannot open) takes none, and its tools, which call the listener,
  // still work. The start notice says so (`sessionSettings`), with why a section is off, once, and
  // `envoy_subscribe` and the Legion interface's `claim` and `subscribe` refuse naming why
  // (`requireInbound`).
  const inbound = envoy.enabled && !("off" in envoy.inbound);
  const startNotice = atStart.notice ?? "";
  const configFile = CONFIG_FILE.error === null ? CONFIG_FILE : null;
  // Only the session's file can disable the run-end self-check, never a checkout's settings.
  const askNudge =
    configFile === null ? { enabled: true, error: null } : await askNudgeSetting(configFile.path);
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
  // The listener client exists only while Envoy is on. The listener calls and the NATS connection
  // reach it through `requireEnvoy`, which refuses, saying why Envoy is off, so this session
  // reaches no listener and no NATS server its configuration does not name. Tools, `/whoami`,
  // inbound messages and the heartbeat exist only with Envoy on, so only the Legion interface's
  // `claim` and `subscribe` can meet that refusal. Every reply's `Date` tells how far this
  // machine's clock runs from the listener's, which each card's age states (`../src/server-clock`).
  const serverClock = new ServerClock(() => Date.now());
  const active = envoy.enabled
    ? {
        settings: envoy,
        client: createEnvoyClient({
          baseUrl: envoy.url,
          fetch: serverClock.observing(fetch),
          credential: envoy.credential,
          noCredential: envoy.noCredential,
          // A listener that asks for no credential answers a request without one as it answers
          // any other, so the only record that this session's calls carry none is this line.
          withoutCredential: withoutCredentialOncePerSession(
            (line) => logger.warn(`envoy: ${line}`),
            () => sessionID
          ),
          // The stop gate of the session's listener calls: once the stop has begun, no call of
          // its registration or role state is sent, its own hand-back and DELETE apart.
          stopping: () => shuttingDown,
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
  // The deadline each queued task gets, read afresh at every task start. Tolerant of Envoy being
  // off, unlike `requireEnvoy`, which throws: the queues exist whatever the session resolved, and
  // a queue cannot answer a throw with a deadline.
  const passDeadlineMs = (): number => active?.settings.passDeadlineMs ?? MIN_PASS_DEADLINE_MS;
  const delivered = createDeliveryDedupe();
  let connection: SessionInbound | undefined;
  // Stops what keeps `connection` for its life (`SessionInbound.keep`: a NATS connection's broker
  // token keeper): one per connection, replaced with the connection and stopped at shutdown.
  let stopInboundKeeper = (): void => {};
  let sessionDirectory = "";
  let sessionID = "";
  // The key this instance last published its session under, so a switch that changes the id or
  // the transcript path leaves no entry behind for a subagent to resolve (`src/envoy-session.ts`).
  let recordedSessionKey: string | undefined;
  // This instance as the owner of what it publishes: its switch deletes only an entry it wrote, not
  // one another top-level session wrote since under the same transcript.
  const recordOwner = {};
  let heartbeatRegistered = false;
  // The session the host last announced it was leaving (`session_before_switch`,
  // `session_before_branch`) and why: read until the next pass sees where the host went, to learn
  // whether the session it went to continues the one it left, and by the frame drop meanwhile. A
  // session event ends it wherever it lands (a `/reload` lands on the session it announced
  // leaving), and so does a run that started on that session under it and ended unaborted there:
  // a switch that goes ahead aborts a run still going, so that switch was cancelled. (A run that
  // starts and ends while another extension's announcement handler still runs reads the same, and
  // no host event tells the two apart.)
  let announced:
    | { readonly from: string; readonly reason: SessionSwitchReason | undefined }
    | undefined;
  // The announcement the current run started under, on the session it announced leaving.
  let runUnderAnnouncement: typeof announced;
  // The session each host session continues, for a session a fork or a branch opened from another:
  // its records are a copy of that session's, so that session's role and listener rows are its
  // own when its own records name none. A session opened any other way (`/new`, a resume, or a
  // move the host made with no word) continues nothing.
  const continues = new Map<string, string>();
  // `id`, then the sessions it continues (a fork's or a branch's parent, and so on).
  const continuedBy = (id: string): readonly string[] => {
    const lineage = [id];
    for (let at = continues.get(id); at !== undefined && !lineage.includes(at); ) {
      lineage.push(at);
      at = continues.get(at);
    }
    return lineage;
  };
  // The sessions the agent was told it now lives under (`session id changed`), each once.
  const notifiedSessions = new Set<string>();
  let activeSessionContext: SessionContext | undefined;
  const inbox: {
    event_id: string;
    at: string;
    from: string;
    summary: string;
  }[] = [];

  let askAwareness: AskAwarenessState = {
    session_id: "",
    period: 0,
    baseline_as_of: null,
    check_due: false,
    checks: 0,
  };
  // Bumped by everything that invalidates a stop-time check already in flight: a new user turn,
  // and a session change. The period alone cannot carry that — a rebound session's restored
  // period may equal the one the pending check read.
  let awarenessGeneration = 0;
  // The person input whose open-asks read is still out, when it is the newest awareness
  // generation. A stop that lands in that read, on that session, belongs to a run the person's
  // input supersedes, so it owes no check: it would otherwise take the bumped generation with the
  // old period's `check_due` and pass every staleness test. A read a newer input or a session
  // change superseded holds nothing back, since the generation has moved past it.
  let armingPersonInput: { readonly session: string; readonly generation: number } | undefined;
  // One stop-time check at a time. `agent_end` handlers are not awaited by the host, so a second
  // stop can arrive while the first one's Dispatch round trip or self-check is open — it clears
  // every guard below, because `check_due` is not spent until both answers are back. The
  // re-checks after each await then make it silent, but only after it has spent a round trip and
  // a model call on an answer that can change nothing. This makes "one check per stop window"
  // the structure rather than an ordering a re-check happens to win: held from before the query
  // until after `check_due` is spent.
  let askCheckInFlight = false;
  // A settle that arrived while a check was open, and passed every guard but that one: its run
  // started after the check's settle, so the open check will not steer, and it runs again for
  // this settle once it is done. Dropped, the newer settle's check would be lost whenever that
  // run finished inside the check's window — the usual case for an agent that acts on a reply
  // and stops within seconds. It carries the run count read at its own settle: the loop drops
  // it when a run has started since, so the re-check pays no Dispatch read for a settle the
  // session has moved past, and `checkAtSettle` judges staleness against that settle rather
  // than trusting its caller to have done so.
  let settledDuringCheck: AskSettle | undefined;
  const takeSettledDuringCheck = (): AskSettle | undefined => {
    const settle = settledDuringCheck;
    settledDuringCheck = undefined;
    return settle;
  };
  // The self-check in flight, so whatever invalidates it can stop it. Dropping the verdict is
  // not enough: the call is a whole-context request on the session's own model, and one the
  // user superseded by typing competes with the turn they are waiting on for the same provider.
  let askCheckAbort: AbortController | undefined;
  const abortSelfCheck = (reason: string): void => {
    askCheckAbort?.abort(new Error(reason));
    askCheckAbort = undefined;
  };
  // Every run the session has started, which is what a stop-time check compares with the value
  // it read at its settle. A run that starts while the check is open — an Envoy delivery woke
  // the session, or another extension continued it — means the verdict no longer describes
  // where the session is, and any work that run does owes the period a check of its own.
  let runSeq = 0;
  // Whether this session's transcript records Legion driving it. Not matched against the id the
  // guard runs under: `/fork` and `/handoff` mint a new id and carry the transcript, and the
  // session stays Legion-driven across one — the role-claim reader beside it is id-agnostic for
  // the same reason. `/new` and `/resume` install a transcript that is their own, so an empty or
  // replaced branch still reads as not-managed.
  let legionManagedTranscript = false;
  /** The bridge set is the process-local record; the transcript is what a fresh process reads. */
  const legionManaged = (id: string): boolean =>
    legionManagedTranscript || legionRoleClaimBridge().managedSessions.has(id);
  // The attempts of a person's direct message this session delivered, as a card or as a turn
  // (`HANDLED_ATTEMPT_ENTRY`), and each attempt's newest command receipt: what this process
  // recorded, and what a frame's attempt read from every entry of the session file when the frame
  // arrived (`resolveAttemptHistory`), so a resume, a switch to another branch of the tree, or both
  // keep a delivered attempt from being accepted again.
  let handledDispatchAttempts = new Set<string>();
  let dispatchCommands = new Map<string, CommandReceipt>();
  // The attempts whose handled record and receipt were read from the session's entries since the
  // session was taken up (`resolveAttemptHistory`).
  let resolvedAttempts = new Set<string>();
  // A same-id return can receive the frame again before its former relay's accept answers.
  // Wait for that answer to be classified before deciding whether this copy can become a card.
  const acceptingDispatchAttempts = new Map<
    string,
    Promise<AcceptedUserTurnDelivery | undefined>
  >();
  const movedSendReplies = new Set<Promise<void>>();
  // The session ids this instance noted a person's turn under (`noteTypedUserTurn`,
  // `noteInjectedUserTurn`). The record is process-wide, and an ACP host serves several top-level
  // sessions in one process, each with its own instance: leaving an id forgets only the turns
  // this instance sent in there, never another instance's.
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

  /** A self-check that failed is silent by design; only the log says it happened. */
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

  // The turn-end stale-ask check (`../src/stale-asks-stop`): at each settled turn of the main
  // agent it reads the asks the session authored, as that session and within the bound of the
  // self-check's reads, and continues the turn once where one is old and due. It is registered
  // ahead of this extension's own `agent_start`, `agent_end` and `session_tree` handlers, which a
  // test host that keeps one handler per event then keeps in its place (`test/stand-in-host.ts`).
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
    shuttingDown: () => shuttingDown,
    env: process.env,
    now: Date.now,
    logger,
  });

  // The transcript's record that Legion drives this session, written through the write gate:
  // a stopping session writes none.
  const markLegionManagedSession = (targetSessionID: string): void => {
    legionRoleClaimBridge().managedSessions.add(targetSessionID);
    if (legionManagedTranscript || shuttingDown) return;
    legionManagedTranscript = true;
    pi.appendEntry(LEGION_MANAGED_ENTRY, { session_id: targetSessionID });
  };

  // Adds `addresses` to `shown`, a session's set of pictures it was shown (`shownPictures`),
  // which later reads and deliveries name instead of sending again: the pictures a delivery
  // showed once the host took it, and those the live context of the transcript the session moved
  // onto, or compacted, already shows.
  const markPicturesShown = (shown: Set<string>, addresses: readonly string[]): void => {
    for (const address of addresses) shown.add(address);
  };

  // Every ledger entry of session `restoredID`, which a restore from a bounded record left out
  // (`replayOmissions`): read once the session's older entries are loaded, and only while that
  // session is still the one open.
  const wholeReplayLedger = async (
    manager: SessionContext["sessionManager"],
    restoredID: string
  ): Promise<LedgerSnapshot> => {
    const reading = readHistory(
      manager,
      () => readReducer(manager, SESSION_REDUCERS.replay, "whole"),
      "pi-envoy replay ledger"
    );
    const whole = reading instanceof Promise ? await reading : reading;
    if (!sessionOpen(restoredID)) {
      throw new Error(`session ${restoredID} is no longer open to read its replay ledger`);
    }
    return whole;
  };

  const restoreLocalSessionState = (
    context: SessionContext,
    starting = false
  ): void | Promise<void> => {
    const manager = context.sessionManager;
    const restored = readHistory(
      manager,
      () => {
        const live = readReducer(manager, SESSION_REDUCERS.live, undefined);
        // The live context's pictures read its bodies: here, inside the read, so a fence on one
        // loads the older entries before the other readers and any effect.
        const { pictures } = live;
        return {
          managed: readReducer(manager, SESSION_REDUCERS.managed, undefined),
          replay: readReducer(manager, SESSION_REDUCERS.replay, "restore"),
          notices: readReducer(manager, SESSION_REDUCERS.notices, undefined),
          pictures,
          // The branch move the session's ring observes, read against the same live view.
          stream: readAgentStreamBranch(manager.getSessionId(), manager, {
            view: live.branch,
            handled: handledLiveMessages(manager, live.branch.live),
            origins: turnOriginsOf(manager, live.branch.live),
          }),
        };
      },
      "pi-envoy session restore"
    );
    if (restored instanceof Promise) {
      return restored.then(() => restoreLocalSessionState(context, starting));
    }
    const previousSessionID = sessionID;
    sessionDirectory = context.cwd;
    sessionID = context.sessionManager.getSessionId();
    if (previousSessionID !== sessionID) {
      clearSubagentTopics();
      hasRelayedSubagentTopics = false;
      parentFollowSince.clear();
    }
    // A host event can already have started a turn under the new id before the heartbeat
    // notices the move. Keep that turn. An explicit session start resets even the same id.
    const resetTurn =
      starting || (previousSessionID !== sessionID && agentStreamTurn?.session !== sessionID);
    if (resetTurn) settleAgentStreamTurn();
    // Only a top-level instance reaches here — a subagent's session_start and switch events
    // return early — so this publishes the session this process registered, whatever moved the
    // id: a start, a switch, or the heartbeat's drift heal. The subagent instances in this
    // process, on any thread, resolve it as their reply address (`resolveEnvoySession`).
    recordedSessionKey = recordEnvoySession({
      previousKey: recordedSessionKey,
      sessionFile: context.sessionManager.getSessionFile(),
      sessionID,
      hostRoster: hostAgentRoster,
      owner: recordOwner,
      topicRelay: makeSubagentTopicRelay(sessionID),
    });
    activeSessionContext = context;
    if (resetTurn) publishAgentStreamTurn(sessionID);
    // Only a genuine session change clears the armed period — a `/fork`, `/handoff`, resume or
    // switch, each of which mints a different id and leaves the period describing a
    // conversation this session is no longer in. Re-establishing the *same* session is not one:
    // the heartbeat's drift heal runs this for every fresh TUI once the host mints its id, and
    // the `session_start` NATS retry runs it every 15 s for the length of an Envoy outage.
    // Clearing on those would disable the nudge for fresh TUIs and sessions retrying NATS.
    if (askAwareness.session_id !== sessionID) {
      abortSelfCheck(`session changed from ${askAwareness.session_id || "none"} to ${sessionID}`);
      askAwareness = {
        session_id: sessionID,
        period: 0,
        baseline_as_of: null,
        check_due: false,
        checks: 0,
      };
      awarenessGeneration++;
    }
    legionManagedTranscript = restored.managed;
    // The attempts and receipts this session's process records from here on; a frame's attempt is
    // read from the session's entries when the frame arrives (`resolveAttemptHistory`).
    handledDispatchAttempts = new Set();
    dispatchCommands = new Map();
    resolvedAttempts = new Set();
    // The turns of the conversation the session's terminal shows, for a viewer who opens the
    // session: a process that takes a session up records none of them itself
    // (`restoreAgentStream`). That is its live context: Oh My Pi draws a resumed session from the
    // latest compaction's cut on (`display.collapseCompacted`, on by default), and no body before
    // the cut is read (`liveContext`). The branch it was read from is the reducer's view too, so
    // the conversation the ring names and the position it observes survive the cut.
    applyAgentStreamBranch(sessionID, context, restored.stream);
    bindStreamRuntimeContext(context);
    // The delivery ledger, from every entry of the session file as handled attempts are: what
    // this session was shown, on any branch, with the cards the host wrote, and the topics it
    // follows; a frame of what a bounded record left out is answered once every entry is read.
    // The notices it records held and not handed, which a
    // restart or a session change cut short, are held again for the first settled heartbeat.
    const restoredID = sessionID;
    const omitted = restored.replay.omitted;
    ledger?.restore(
      restored.replay,
      omitted === undefined
        ? undefined
        : replayOmissions(omitted, () => wholeReplayLedger(manager, restoredID))
    );
    unwritten.requeueNotices(restored.notices);
    // The pictures the live context of the transcript the session is now on already shows (a
    // fork's, a handoff's, a resume's, a restart's) are in the history every request sends, so
    // they count as shown; one a compaction or a `/clear` cut off is no longer sent, so it does
    // not, and no entry before that cut is read (`liveContext`). The id the session left is no
    // longer served: what it was shown is forgotten, and so are the turns this instance sent into
    // it (every match asks under the live id; another instance in the process may still serve the
    // id) and its typed turns already handed their pictures (`TypedPictures.dropOtherSessions`
    // says which survive).
    markPicturesShown(shownPictures(sessionID), restored.pictures);
    if (previousSessionID !== sessionID) {
      forgetShownPictures(previousSessionID);
      if (notedSessionIDs.delete(previousSessionID)) forgetInjectedUserTurns(previousSessionID);
      typedPictures.dropOtherSessions(sessionID);
      // What the session left was handed and has not written is no longer waited on.
      unwritten.releaseOtherSessions(sessionID);
      // A `/new`, a fork or a branch mints a new id, and nothing heartbeats the one it left from
      // here on. Left in the registry that id reads as live for the live window and as
      // unresponsive for the gone horizon after it, so peers go on sending to a session that no
      // longer exists. The DELETE goes out behind that id's own
      // registration (`deregisterSession`) and off this chain: no session event waits on it.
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

  // Where this instance has read the `dispatch` command's ledger to (`results.jsonl` in the
  // session's state directory, a line per call, none for `dispatch proxy` or `dispatch login`), so
  // the run-end check sees each call once.
  let dispatchLedger: { readonly sessionID: string; offset: number } | undefined;

  // Names the top-level session in the environment every later shell command takes, and starts
  // its ledger at the end, so a resumed or switched session never reads an earlier run's calls.
  // It also names the CLI state root (`DISPATCH_STATE_DIR`, unless it is already set), so a
  // command that changes HOME or XDG_STATE_HOME still finds the session's ledger. Oh My Pi
  // refreshes the shell's environment after `session_start`, `session_switch` and
  // `session_branch`; any other caller refreshes it itself.
  // A session with no id yet names none, as "" rather than a delete: a delete reaches
  // `process.env` alone, and the C environment the process started with keeps a value it
  // inherited (an omp started from another session's shell), which a child Oh My Pi starts in a
  // PTY begins from with the variables built from `Bun.env` laid over it. "" lies over that value,
  // and every reader takes "" as unset (the `dispatch` CLI, `legion git`, this file).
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

  // The ledger lines appended since the last read, under the id the `dispatch` command writes
  // under, which is the environment's and not a fresh `getSessionId()`. A line that is not JSON is
  // logged with its file and line number and skipped, so it never stalls the run-end check.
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

  pi.on("resources_discover", async () => ({ skillPaths: [envoySkillsDirectory()] }));
  registerEnvoyMessageRenderer(pi);

  // Refuses, saying why inbound messages are off (`inbound.off`: no NATS server, the seed's
  // refusal, or a relay socket the settings cannot open). A subscription and a Legion claim both
  // ask it first: nats.js dials 127.0.0.1:4222 when handed no server, which would attach this
  // session to whatever NATS runs there, and a role's every task and notice reaches its holder
  // only over its inbound connection.
  const requireInbound = () => {
    const { inbound } = requireEnvoy().settings;
    if ("off" in inbound) {
      throw new LoggableError(`inbound messages are off for this session: ${inbound.off}`);
    }
    return inbound;
  };

  // Opens this session's inbound connection and stores nothing: `ensureConnection` keeps the one
  // this session uses, and a queued task dials through its handle, which closes a connection the
  // task was refused while the dial was in flight rather than leave it dangling. Which of the two
  // it is is decided here, once, from the settings, and travels with the connection
  // (`SessionInbound`): its name, whether it carries a live view, how it follows the session the
  // host moves to, and what keeps it.
  //
  // Under `ENVOY_INBOUND=listener` it is the listener's relay socket for the session this process
  // runs now, presenting that session's broker token (`connectListenerRelay`), answered once a
  // socket is open within the same bound a NATS start's trade waits, and within what a queued
  // task (`limit`) has left before it must confirm a subscription and register; the socket opens
  // again on its own after a close, and a token the broker refuses is this session's inbound
  // outage, told once (`inboundOutage`).
  //
  // A NATS dial that fails is dialed again (`connectNats`): the hub closes a dial whose CONNECT the
  // host's busy start delayed past its 2 s authentication timeout, and answers the next one. A
  // queued task's dial (`limit`) redials only while the task can still confirm a subscription and
  // register after it (`PASS_AFTER_DIAL_MS`), and stops once the task stops acting.
  const dialInbound = async (limit?: DialLimit): Promise<SessionInbound> => {
    const inbound = requireInbound();
    if ("relaySetting" in inbound) {
      const boundMs = startTradeBoundMs(passDeadlineMs());
      const leftMs =
        limit === undefined ? boundMs : limit.deadlineAt - performance.now() - PASS_AFTER_DIAL_MS;
      const socket = await connectListenerRelay(
        {
          url: requireEnvoy().settings.url,
          session: () => sessionID,
          credential: inbound.relayCredential,
          outage: inboundOutage,
          log: (line) => logger.warn(`envoy: ${line}`),
          // A socket that closes once the stop has begun is not opened again: the stop drains
          // the connection only after its hand-back.
          stopping: () => shuttingDown,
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
    // A broker token is signed into the CONNECT itself, so a live one is taken before the dial.
    // The start has nothing to do until it holds one, so it waits for ready within its bound
    // (`TRADE_DEADLINE_MS`, or the pass deadline less the 10 s the rest of the pass needs where
    // that is shorter, or half a pass shorter than 20 s, `startTradeBoundMs`): a first trade's
    // prompt 503 is traded again inside it rather than costing the session its registration until
    // the next heartbeat, and a broker that never grants fails the start naming the trade's cause.
    const broker = natsCredential.kind === "broker" ? natsCredential.broker : undefined;
    if (broker !== undefined) {
      await broker.ready({
        waitForReady: true,
        boundMs: startTradeBoundMs(passDeadlineMs()),
      });
    }
    const standIn = natsConnectStore[NATS_CONNECT];
    const plan = standIn?.plan ?? NATS_DIAL_PLAN;
    // What the task has left once the token is held, which the wait for it spent from.
    const left = limit === undefined ? Infinity : limit.deadlineAt - performance.now();
    // nats.js re-subscribes existing subscriptions on its own once reconnected.
    const nats = await connectNats(
      standIn?.connect ?? connect,
      natsConnectionOptions({
        servers: natsUrls,
        name: clientConnectionName(`omp-${sessionID || "unknown"}`, connectionBuild()),
        credential: natsCredential,
      }),
      { ...plan, budgetMs: natsDialBudget(left, PASS_AFTER_DIAL_MS, plan) },
      {
        ...standIn?.waits,
        firstBoundMs: left,
        stopped: () => shuttingDown || limit?.stopped() === true,
        // A broker token the hub refuses twice is dropped and another trade started at once, once
        // for the session until a dial is admitted, as the keeper does once the connection is open.
        credential: natsCredential,
        // Said at the drop, so a drop at the last dial the pass can afford is logged too.
        onTokenDropped: (_error, attempt) =>
          logger.warn(`envoy: NATS dial ${attempt}: ${NATS_DIAL_TOKEN_DROPPED}`),
        // Said before the wait: a pass that stops, or runs out of time, during it dials no more,
        // so the line says the next dial waits on that.
        onRetry: (error, delayMs, attempt) =>
          logger.warn(
            `envoy: NATS dial ${attempt} failed (${natsFailureReason(error)}); dialing again in ${delayMs} ms, unless the pass stops or runs out of time first`
          ),
      }
    );
    return sessionInbound(nats, {
      name: "NATS connection",
      liveView: true,
      // The auth service grants a session's token that session's subjects alone, so a NATS
      // connection presenting a broker token is admitted again with the token of the session the
      // host switched to (`followNatsCredential`).
      follow: async (followMs) => {
        if (broker !== undefined) await followNatsCredential(nats, broker, followMs);
      },
      // Told as every other inbound outage is, in the log and as a notice: a token that cannot be
      // renewed, or that the server refuses, is a session that stops receiving. The keeper says
      // each cause once and again every 30 minutes while it lasts, so the notice does too.
      keep: () =>
        broker === undefined
          ? () => undefined
          : keepNatsCredential(nats, broker, (text) => {
              logger.warn(`envoy: ${text}`);
              notify(activeSessionContext, `envoy: ${text}`, "warning");
            }),
    });
  };

  // The session's one inbound connection, dialled if it has none. A queued task reaches it through
  // its handle's `connect`, which hands in the task's own fenced dial and checks the task again
  // once this whole call has answered: the wait below, after a dial another caller's connection
  // beat, is inside the step rather than after it.
  const ensureConnection = async (
    dial: () => Promise<SessionInbound> = dialInbound
  ): Promise<SessionInbound> => {
    if (connection?.isClosed() === false) return connection;
    const dialled = await dial();
    // Another pass can establish the connection, and the session's shutdown drop it, while this
    // dial is in flight: cleanup drains `connection` alone, and `maxReconnectAttempts: -1` keeps
    // anything else alive for the process's life. The loser of either race is this dial, closed
    // here rather than left dangling.
    if (shuttingDown || connection?.isClosed() === false) {
      await dialled.close().catch(() => {});
      if (!shuttingDown && connection?.isClosed() === false) return connection;
      throw new LoggableError(
        `the session shut down while its ${dialled.name} was being opened; the connection it opened was closed`
      );
    }
    connection = dialled;
    void watchReconnects(dialled);
    stopInboundKeeper();
    stopInboundKeeper = dialled.keep();
    return connection;
  };

  // nats.js resubscribes every subscription once it reconnects, and the relay socket takes every
  // one again on each socket it opens, but nothing published while it was away is kept for it:
  // each reconnect begins a new epoch and registers it at once, so the listener restarts the
  // session's relay at its ack floor and redelivers what the session never acknowledged
  // (`renewRelayEpoch`). The reader ends with the connection, and stops acting once another
  // connection replaced it.
  const watchReconnects = async (watched: SessionInbound): Promise<void> => {
    try {
      for await (const status of watched.status()) {
        if (connection !== watched) return;
        if (status.type !== Events.Reconnect) continue;
        // The connection answers again, and nats.js has sent every live subscription on it afresh,
        // so the next open pays its own bound rather than going on unconfirmed.
        unanswered.delete(watched);
        renewRelayEpoch();
      }
    } catch (error) {
      logger.warn(`envoy: the ${watched.name}'s status reader failed`, {
        error: natsFailureReason(error),
      });
    }
  };

  // The sessions a delivery is under way for, each with how many: a delivery's Dispatch calls -
  // the read of its body whole, the accept, the picture reads, the reply - resolve its session's
  // broker client and present that client's token, and the work between them (a person's
  // `!command`, a side turn, the host's run of a typed input) can outlast a move away from the
  // session. A pass that forgot the client meanwhile (`leftSessions`) would have the next call
  // trade again under a session this process has left. So the session a delivery is addressed to
  // is held from the delivery's start (`deliverRelayed`) until the last work it handed off ends
  // (`offWorker`, the shell and typed-input runners), and the pass leaves a held session in
  // `leftSessions` for a later pass, which forgets it once nothing holds it.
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

  // Posts one reply to a person's message, as the session `replySessionID` names and under the
  // Dispatch resolved here for that same session: the two halves of a reply - the actor it
  // names and the configuration it goes out under - are read from the one argument, so they
  // cannot name two different sessions.
  //
  // A reply names the session its message reached - the one the frame was addressed to, or,
  // for a frame that addressed none, the session that took it - whether or not the host still
  // has that session open: a configuration resolved for the session open when the reply goes
  // out would sign one person's answer with the conversation the host moved to. A session this
  // host has left is logged here, so every reply to one says so - twice for a reply whose
  // first text Dispatch refuses (`postTypedInputReply`) - since the broker may refuse a token
  // for a session this machine no longer runs and the refusal would otherwise read as a plain
  // reply failure.
  //
  // A reply Dispatch made and gave no copy of its answer for (`DispatchWriteLandedError`: `409
  // KEY_COMMITTED`, or a replay of an answer it kept none of) is posted: the attempt is answered
  // with it, so it resolves as any posted reply does, and its line says it landed. Every caller
  // then goes on as after a post - a BTW's side turn is taken, a person's turn is settled - and
  // none answers the same attempt again with an error, or says the delivery failed.
  const postDispatchReply = async (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    replySessionID: string
  ): Promise<void> => {
    if (!sessionOpen(replySessionID)) {
      logger.warn("envoy: a reply is signed as the session its message reached, which is closed", {
        addressed: replySessionID,
        open: sessionID,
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
    } catch (error) {
      if (!(error instanceof DispatchWriteLandedError)) throw error;
      logger.warn("envoy: a reply landed on Dispatch, which gave no copy of its answer", {
        resource: delivery.resource,
        id: delivery.id,
        attempt: delivery.attempt,
        error: error.message,
      });
    }
  };

  // A typed input's pictures, until the host's message carrying its Dispatch id starts
  // (`src/typed-pictures.ts`).
  const typedPictures = new TypedPictures();
  pi.on("input", async (event, context) => {
    // An input that finds the host idle is a prompt sent from idle: any run, one the host dropped
    // with no `agent_end` included, is over (`../src/card-wake`).
    cardWake.noteIfIdle(context);
    if (event.source !== "extension") return undefined;
    const images = typedPictures.handOver(event.text);
    return images === undefined ? undefined : { images: [...(event.images ?? []), ...images] };
  });

  // How a card that starts a turn goes, and the wake for one the host folds into the context with
  // no turn (`../src/card-wake`). A card the host's dispose flushes at shutdown wakes nothing. The
  // start-turn mark the Legion entry keeps, as published at this build's interface version, holds
  // an idle card back while it names the session open here (`sessionOpen`: this instance's own and
  // the host's live one), never a `task` subagent's.
  const cardWake = new CardWake({
    unreadCards: (context, cards, owed) => {
      const manager = context.sessionManager;
      return readHistory(
        manager,
        () => readReducer(manager, SESSION_REDUCERS.reads, { cards, owed }),
        "pi-envoy card wake"
      );
    },
    now: () => Date.now(),
    sendMessage: (message, options) => pi.sendMessage(message, options),
    startupTurn: () => publishedInterface?.startupTurn,
    isOwnSession: (session) => sessionOpen(session),
    // A sent start-turn mark's cap: STARTUP_TURN_CAP_MS, or the shorter one a test sets in
    // ENVOY_STARTUP_TURN_CAP_MS, which no deployment sets and which never lengthens it.
    startupTurnCapMs: startupTurnCap(process.env, (text) => logger.warn(`envoy: ${text}`)),
    // The tests' record of the startup phase, written only where ENVOY_CARD_WAKE_RECORD_FILE
    // names a file.
    record: cardWakeRecord(process.env),
  });

  // When each card reached each session this process serves, which every model request shows
  // beside the card's send time (`../src/card-age`): a card's delivery in a session is the one the
  // session records for it, else what that session's own `message_end`, ledger record or entry
  // position gives, so a session the host moves to reads when it was shown the card itself. The
  // listener's clock, from its replies, says how much of the gap this machine's clock made.
  const cardAges = new CardAges({
    now: () => Date.now(),
    clockOffset: () => serverClock.offset(),
    // The delivery a session first gives a card goes into its file, so every later request, and
    // the first of a process that resumes the session, shows the card with the same bytes.
    // `CardAges` calls this synchronously while the request or the card's `message_end` is
    // handled, so the session it names is the one the host is on and no guard is needed, unlike
    // the answers record, which is written after an await. A write that throws is logged; the
    // request still shows the card's time, and a process that resumes the session takes it from
    // the card's ledger record or its place in the session.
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

  const readCardTimes = (
    manager: SessionContext["sessionManager"],
    events: readonly string[],
    reason: string
  ) =>
    events.length === 0
      ? NO_CARD_TIMES
      : readHistory(manager, () => readReducer(manager, SESSION_REDUCERS.cards, events), reason);

  // A card's message: its `details` name the frame (`ledgerIdentity`), which the host keeps
  // on the message it writes, beside the wake's card marker, and the Dispatch message the card
  // delivers to the session, if it delivers one: the agent stream carries the card with that id,
  // so the live view checks its words against Dispatch's stored copy and places the message where
  // the session took it (`DispatchMessageCardDetails`). An `inert` card is a steer that starts no
  // turn on an idle host; a turn streaming when it is handed takes it and runs another model turn
  // for it, so `UnwrittenFrames` hands an inert card only to a settled host
  // (`hostSettled`). It carries `details` of its own all the same, the hand-over state `inert`, so
  // a reading of the stored transcripts says which state held every waiting card; it carries no
  // `envoyCard`, since the wake tracks no inert card and an id there would name nothing.
  // Every other card goes as the wake says (`CardWake.deliveryFor`): an aside with `triggerTurn`,
  // never a steer, so no card waits in the steering queue a person's typed message uses; the wake
  // records a startup card, which goes as a follow-up, before the host has it.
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
          customType: ENVOY_MESSAGE,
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
      activeSessionContext
    );
    void pi.sendMessage(
      { customType: ENVOY_MESSAGE, content, display: true, details: { ...known, ...details } },
      options
    );
  };

  // The host is idle, holds no message, is not shutting down, and is on the session this instance
  // serves: only then is an inert card handed, or a withdrawn card handed back (`UnwrittenFrames`).
  const hostSettled = (): boolean => {
    const hostContext = activeSessionContext;
    return (
      hostContext?.isIdle?.() === true &&
      hostContext.hasPendingMessages?.() === false &&
      !shuttingDown &&
      hostSessionID() === sessionID
    );
  };

  const cardNotShown = (card: string, identity: DedupeIdentity | undefined): void => {
    logger.warn("envoy: a card was not shown here; the session it names is closed", {
      addressed: card,
      eventID: identity?.event_id,
      open: sessionID,
    });
  };

  // Records in the session's file that it took the person's targeted Dispatch message
  // `messageId` (`MESSAGE_TAKEN_ENTRY`) where no message of its conversation names that message:
  // a `pi.sendUserMessage` turn (`message`, whose key the record keeps, so a request that carries
  // the turn as new input is known as one after a resume too), a BTW whose answer Dispatch took,
  // a command whose final reply Dispatch took naming no outcome, or a `/` command the host ran that
  // printed nothing, which posts no reply. A card's `details` and a typed turn's tag name their
  // message themselves, and are the record of their take. The list of what people wrote holds a
  // targeted message only once the session's file proves its take (`withSessionAnswers`). The entry
  // goes only to the transcript of `session`, the session the message was delivered to, while the
  // host and this instance are both on it (`transcriptSessionID`): a take that lands while the host
  // is on another session is not recorded, and the log says so; that session's list then leaves the
  // message out.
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

  const unwritten = new UnwrittenFrames({
    sessionID: () => sessionID,
    // Whether the host is on `card`, the conversation a card handed now reaches: a card for any
    // other session is handed to nobody. The host's live id alone, not `sessionOpen`'s two
    // halves: between the host's move and the switch event that tells this instance of it, a
    // frame addressed to the session the host moved to - a fork carries its parent's subject on
    // - is still that session's to be shown.
    hostIsOn: (card) => hostSessionID() === card,
    settled: hostSettled,
    recordDelivered: async (card, identity) => {
      await ledger?.recordDeliveredFor(card, identity);
    },
    handCard,
    // A card the host would be handed in the conversation it moved to: nothing was handed, and
    // nothing of the frame counts as shown. Only a Dispatch delivery is named for a session the
    // host can have left (`cardSession`), and that frame is sent to that session again: the
    // claim goes back with nothing recorded, so the relay answers `nak` and the listener hands
    // the frame to whoever takes the session next (`deliverRelayed`).
    cardNotShown,
    handNotice: (content) => {
      void pi.sendMessage(
        { customType: ENVOY_MESSAGE, content, display: true, details: LOCAL_ENVOY_NOTICE },
        { deliverAs: "steer", triggerTurn: false }
      );
    },
    matchTurn: (message) => matchStreamTurn(sessionID, message, false),
    turnWithdrawn: (turnSessionID, messageID) => {
      dropInjectedUserTurn(turnSessionID, messageID);
      typedPictures.withdraw(messageID);
    },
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
    // A held notice goes to the transcript of the session it was raised for, which the host is on
    // while this instance serves it.
    recordNotice: (id, content) => {
      if (hostSessionID() !== sessionID) throw new Error("the host is on another session");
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
  // A held notice of the extension's own (`UnwrittenFrames.sendNotice`), through the tell gate:
  // every replay, outage and refusal notice goes through this.
  const sendNotice = (content: string): void => {
    if (!shuttingDown) unwritten.sendNotice(content);
  };

  // Shows `session` a card the delivery ledger asked for (a failure notice naming a frame the
  // session was never shown) under a claim of that frame, so a live copy arriving meanwhile is
  // a repeat: `queued` while it waits to be written (`UnwrittenFrames.sendCard`), `shown` when
  // it does not wait, and `failed` when that session is closed, which is the word for a card
  // nobody was shown: nothing was handed and nothing is recorded, and the ledger reports it as
  // a notice that could not be shown (`failureNoticeFailed`). A frame the live path is
  // delivering now is that path's to show and record, and one whose card waits already is that
  // card's. A frame the dedupe let go of that the open session's ledger does not hold (one
  // shown before the host moved to this session, say) is handed with no claim, and waits on
  // its card's write all the same: nothing records it until the host writes it.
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

  // The event ids of BTW frames this process met, live or replayed, so a failure notice naming one
  // is inert too: a BTW never starts a turn. Bounded: the oldest is forgotten first.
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

  // How long a person's `!command` may run in this session before it is stopped, with what it
  // printed kept. Read inline, as this file's other knobs are.
  const SHELL_COMMAND_LIMIT_MS = Number(process.env.ENVOY_SHELL_COMMAND_LIMIT_MS ?? "") || 120_000;

  // The `!command` running now for each session, and the kill of its process group. The key is
  // the session the command was addressed to, which is the session it runs for and answers as:
  // one command runs for each session at a time, so a second `!` sent to the SAME session is
  // answered naming that session's running command rather than queued behind it, while a `!`
  // sent to another session runs on its own - the host moves between conversations (`/new`,
  // `/resume`) while a command runs, and the conversation it moved to is running nothing. A
  // single slot for the whole instance would answer a `!` to the session the host moved to with
  // the command of the session it left, which is neither that session's command nor a command
  // that session is running. The kill is what the shutdown stops each of them with, since a
  // command's group is its own and would otherwise outlive the session (`stop`, set as the
  // command starts).
  const runningShellCommands = new Map<
    string,
    { readonly command: string; readonly finished: Promise<void>; stop: () => void }
  >();

  // Posts the session's answer to a person's typed line, and falls back on Dispatch's own words
  // when Dispatch refuses it. Nothing cuts the reply here, so a reply Dispatch refuses - one
  // holding a block longer than it takes, or output it cannot store - would otherwise leave the
  // person who sent the line with no answer at all; Dispatch's words say why, and they are short
  // enough to post in its place. Both the typed path and the `!command` path post through here,
  // so the fallback exists once. Both texts name the one session, so the fallback is signed as
  // the reply it replaces was.
  const postTypedInputReply = async (
    delivery: DispatchDelivery,
    replySessionID: string,
    result: DeliveryReplyArgs
  ): Promise<void> => {
    try {
      await postDispatchReply(delivery, result, replySessionID);
    } catch (error) {
      if (
        !(error instanceof DispatchServiceError) ||
        !error.fromDispatch ||
        error.status >= 500 ||
        error.status === 429
      ) {
        throw error;
      }
      await postDispatchReply(
        delivery,
        { ...result, body: `Dispatch refused the command report: ${error.message}` },
        replySessionID
      );
    }
  };

  type PendingCommand = Extract<CommandReceipt, { state: "pending" }>;
  type CommandReportAddress = CommandAddress &
    Pick<Exclude<CommandReceipt, PendingCommand>, "command_outcome">;
  interface PendingCommandHandoff {
    readonly receipt: PendingCommand;
    readonly delivery: DispatchDelivery;
    readonly kind: "shell" | "slash";
    answer?: Promise<boolean>;
  }

  // A returned frame can join its attempt's reply even when it arrives on a different relay.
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
      // Without a follow-up, Dispatch returns the stored first reply if it already has one.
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
        // A failed reply can be retried; the command cannot become runnable again.
        markCommand(confirmed, state);
        if (state === "shell-too-late") {
          typedPictures.withdraw(address.message_id);
          await postTypedInputReply(
            delivery,
            address.session_id,
            commandReply(SHELL_COMMAND_LATE_REPLY, confirmed.command_outcome)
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
    const command = owner.pendingCommands.get(key);
    if (command === undefined) return;
    owner.pendingCommands.delete(key);
    if (command.kind === "slash") {
      startReturnedCommandReply(command, "refuse");
      return;
    }
    if (shuttingDown) return;
    const scoped = commandAnswerKey(command.receipt);
    const remaining = pendingShellTimeLeft(command.receipt);
    if (remaining <= 0) {
      startReturnedCommandReply(command, "shell-too-late");
      return;
    }
    // Keep the accepting session's credential until the command returns or its reply starts.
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

  // Wait outside the ordered host handoff. Another copy of this attempt may start or finish
  // while we wait, or the host may leave and return on a different relay.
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
      const current = dispatchCommands.get(key);
      if (current?.state === "answered") return true;
      if (current?.state !== "pending") return false;
      if (!owner.pendingCommands.has(key)) return false;
      const running = runningShellCommands.get(owner.sessionID);
      if (running === undefined) {
        owner.pendingCommands.delete(key);
        return runShellCommandTurn(delivery, owner, current, command);
      }
      await running.finished;
    }
    return false;
  };

  // Runs a person's `!command` for them (`../src/typed-shell`). The host is handed nothing: the
  // session runs the rest of the line under the host's own shell configuration, in its own
  // working directory (what still differs from the CLI's own bang command is listed in
  // `../src/typed-shell`'s header), and what it printed goes three ways - the live view's
  // conversation, as the person's own user message, since they ran it and the host wrote
  // nothing; their message on Dispatch, as its reply, which every
  // such message gets; and the agent's transcript, which it reads at its next turn with no turn
  // started for it. The command runs on this detached promise and never inside the queued delivery
  // task, which takes a pass deadline a two-minute command would blow, holding every other Dispatch
  // message for the session behind it.
  const runShellCommandTurn = (
    delivery: DispatchDelivery,
    owner: Relay,
    receipt: PendingCommand,
    command: string
  ): Promise<true> => {
    // The host is handed nothing, so this message's pictures are released, as every other
    // non-submitted typed input releases them.
    const messageId = receipt.message_id;
    typedPictures.withdraw(messageId);
    // The shell, report and reply all belong to the accepting session.
    const session = owner.sessionID;
    return answerCommand(receipt, async () => {
      // These checks and the spawn share a synchronous segment. Read the directory only
      // after the relay check proves it still belongs to the recipient.
      const running = runningShellCommands.get(session);
      const line = receipt.body;
      let refusal: string | undefined;
      let outcome: "not_sent" | "refused" = "not_sent";
      if (shuttingDown) {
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
      const cwd = sessionDirectory || process.cwd();
      // If Pi dies between this write and launch, we cannot tell whether the shell started.
      // Either way the returned frame must not launch it.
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
              // The launch receipt still prevents a repeat. Let the runner collect its result.
              logger.warn("envoy: Pi launched a shell command but could not record its receipt", {
                attempt: receipt.attempt,
                error: messageFor(error),
                messageID: messageId,
              });
            }
          },
        });
        // Whether the agent of the session the command was asked of is handed a copy: that
        // session counts as open only while this instance and the host alike still name it. A
        // host that moved on is handed nothing, and the report the person and the live view
        // read says so rather than leaving them to assume the agent read the output.
        const handed = sessionOpen(session);
        const printed = shellCommandReport(line, result);
        report = handed ? printed : shellCommandWithheldReport(printed);
        // The frame carries the Dispatch message id, so the live view re-keys it over the
        // person's Dispatch turn instead of drawing the line twice. The host writes no such
        // message to the transcript, so no page or restore finds it, and the conversation order
        // does not count it (`record`'s `written`).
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
        // The agent's copy names the person's message it answers: a host busy with a turn writes
        // it at its next prompt and fires `message_end` for it then, and the live view already
        // holds the report above, keyed on that message, so the stream leaves the copy out
        // (`DispatchMessageCardDetails`).
        if (handed) {
          try {
            void pi.sendMessage(
              {
                content: shellCommandMessage(report),
                customType: ENVOY_MESSAGE,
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
      // A reply is always signed as the recipient, even if the host has since switched.
      await postTypedInputReply(
        delivery,
        session,
        commandReply(report, started ? "ran" : "refused")
      );
    });
  };

  // Runs a person's accepted Send or Aside as if typed at the terminal (`pi.sendUserInput`): a
  // command, a skill, a template, or a prompt. Never awaited here: on an idle session the host
  // answers only once the run it starts ends, and the pump that called `deliver` must keep taking
  // frames meanwhile, the person's next Send included. What a command printed, or why it did not
  // run, is the session's reply on Dispatch, which the conversation shows. The turn is noted under
  // its tag before the send, and dropped once the host answers that the input submitted no message
  // (a command, a terminal-only built-in, a refusal, a failure): no message will carry its tag, so
  // the frame is done with then, and otherwise once the host writes the message that carries it.
  //
  // Shell commands run in `runShellCommandTurn`, not through the host's typed input.
  // The input handler leaves lines typed at the terminal in the host's own shell mode.
  const runTypedInput = (
    sendUserInput: NonNullable<PiApi["sendUserInput"]>,
    delivery: DispatchDelivery,
    // The session the reply below names and is signed as, however long the host takes to
    // answer the input: `postDispatchReply` reads both halves of the reply from it.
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
    const noted = sessionID;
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
    // Start the host call in the same run as the session check. The input and its reply can
    // outlast a move away from the addressed session, which they hold until the reply is posted.
    // The async wrapper also takes a synchronous throw through the input-failure path below.
    const send = async () =>
      sendUserInput(turn.body, {
        ...(turn.mode === "aside" && { deliverAs: "aside" as const }),
        tag: turn.messageId,
        // No `origin`: the person's own turn ends no cooldown of the session's. A fallback's
        // cooldown ends by its time alone.
      });
    void underWay(replySessionID, () =>
      send()
        .then(
          (result) => {
            if (input?.cancellation.signal.aborted) return undefined;
            const submitted = result.handled === "prompt" || result.handled === "skill";
            if (submitted) {
              // Every input handler has run: pictures never handed over never will be.
              typedPictures.inputPassed(turn.messageId);
              // In the host's queue from now on, unless its message was written already.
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
            // A `/` command the host ran that printed nothing has no reply to post, and reads
            // `not known` in the list, as a command not answered yet does: the host's answer that
            // it handled the command is the command's end, so the session records the take now.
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
          // A `/model` or `/effort` has run by now: the viewer's header shows its result before
          // the reply that names it reaches the page.
          refreshAgentStreamSettings(hostSessionID());
          if (reply === undefined) return;
          await postTypedInputReply(delivery, replySessionID, reply);
          // A command's final reply that names no outcome reads `not known` in the list, as a
          // command not answered yet does, so the session records the take once Dispatch has the
          // reply. One that names an outcome is the list's own proof.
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

  // A Dispatch actor is a person only when it has no `act`: Dispatch marks a credential that
  // acted for its person with the agent or personal token in that field. An agent-attributed
  // event must not buy a new nudge period.
  const isHumanDispatchCard = (rendered: RenderInboundResult): boolean => {
    const actor = rendered.dispatchActor;
    return actor?.kind === "user" && actor.act === undefined;
  };

  const commandKind = (body: string): "shell" | "slash" | undefined => {
    if (pi.sendUserInput !== undefined && shellCommandFrom(body) !== undefined) return "shell";
    if (slashCommandFrom(body) !== undefined) return "slash";
    return undefined;
  };

  // Reads from session `session`'s entries whether the attempt `key` names was handled and its
  // newest receipt, before anything acts on the frame that names it, and keeps the answers beside
  // what this process recorded since: the accept check (`handled`) and the receipt lookups that
  // follow read them synchronously. A read the session's older entries must serve loads them
  // first. A session the host left meanwhile keeps nothing.
  const resolveAttemptHistory = async (session: string, key: string): Promise<void> => {
    const manager = activeSessionContext?.sessionManager;
    if (manager === undefined || manager.getSessionId() !== session || resolvedAttempts.has(key)) {
      return;
    }
    const reading = readHistory(
      manager,
      () => ({
        handled: readReducer(manager, SESSION_REDUCERS.handled, { attempts: [key], messages: [] }),
        receipt: readReducer(manager, SESSION_REDUCERS.commands, { session, keys: [key] }).get(key),
      }),
      "pi-envoy accept check"
    );
    const { handled, receipt } = reading instanceof Promise ? await reading : reading;
    if (manager.getSessionId() !== session || sessionID !== session) return;
    resolvedAttempts.add(key);
    if (handled.attempts.has(key)) handledDispatchAttempts.add(key);
    if (receipt !== undefined && !dispatchCommands.has(key)) dispatchCommands.set(key, receipt);
  };

  // Ask Dispatch whether a direct Send or Aside is a user turn. The shared accept step
  // records the attempt before the POST. Without a confirmed answer, the frame stays a
  // card unless the recipient check recorded a command refusal.
  //
  // What this host puts into it: the attempts it holds in memory and writes to its transcript
  // (`HANDLED_ATTEMPT_ENTRY`, read back on every start, so a restart or a switch to another
  // branch of the tree keeps a delivered attempt from being accepted again), its Dispatch
  // bounded by `USER_TURN_ACCEPT_TIMEOUT_MS`, and these log lines. The entry goes to the
  // transcript the host has open, the only one this host can write. Every frame is addressed to
  // the session whose consumer relayed it, and that is that session's transcript:
  // `acceptUserTurn` calls `handle` before its first await, and `deliver` calls it in the same
  // run as its `sessionOpen` check. An entry that lands in another conversation all
  // the same, where that session's next start will not read it, is logged. A forged
  // frame can name an attempt before Dispatch's frame does and so spend it; what that costs is
  // the record's limit (`packages/pi-envoy/README.md`, "A person's message from Dispatch").
  const acceptedUserTurn = (
    rendered: RenderInboundResult & { readonly delivery: DispatchDelivery },
    owner: Relay,
    address: CommandAddress,
    frame: ConsumerFrame
  ): Promise<AcceptedUserTurnDelivery | undefined> =>
    acceptUserTurn({
      actorId: owner.sessionID,
      checkRecipient: () => {
        if (relayOpen(owner)) return;
        // The frame can only choose a refusal. Only Dispatch can authorize a command.
        if (commandKind(rendered.delivery.body) !== undefined) markCommand(address, "refuse");
        throw new Error("the accepting session's relay is closed");
      },
      // Asked as the session the accept names as its actor, never as the session open here: the
      // two halves of one accept must not name two sessions.
      dispatch: () => timedDispatchClient(USER_TURN_ACCEPT_TIMEOUT_MS, () => owner.sessionID),
      frame,
      handle: (key, delivery) => {
        handledDispatchAttempts.add(key);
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
      handled: (key) => handledDispatchAttempts.has(key),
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
    // A relay can close before the host changes transcripts. Keep moved refusals and their
    // answers together in private state, regardless of which transcript is open.
    if (
      mark.state === "refuse" ||
      mark.state === "shell-too-late" ||
      ((privateReceipt || !transcriptOpen) && (mark.state === "spent" || mark.state === "answered"))
    ) {
      const { session_id, message_id, attempt, state, command_outcome } = mark;
      if (transcriptOpen && state === "answered") dispatchCommands.set(key, mark);
      recordLateCommandReceipt(process.env, {
        session_id,
        message_id,
        attempt,
        state,
        ...(command_outcome === undefined ? {} : { command_outcome }),
      });
      if (transcriptOpen && state !== "answered") dispatchCommands.set(key, mark);
    } else if (transcriptOpen) {
      // A failed pending write must not expose the command as a card on retry. Once Dispatch
      // confirms an answer, an unsuccessful transcript write cannot undo it.
      if (mark.state === "pending" || mark.state === "answered") dispatchCommands.set(key, mark);
      pi.appendEntry(COMMAND_RECEIPT_ENTRY, mark);
      if (mark.state !== "pending" && mark.state !== "answered") dispatchCommands.set(key, mark);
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

  // Closing a consumer naks all its unfinished frames. Remember a moved BTW outside the
  // transcript, which the original session may no longer be able to write. Use its event,
  // not its attempt or dedupe key: a person's Retry can ask the same attempt in a new event.
  type MovedBtwReceipt = "pending" | "answered";
  const movedBtwFile = (session: string, event: string): string =>
    join(
      dispatchSessionDirectory(process.env, session),
      "moved-btw",
      createHash("sha256").update(event).digest("hex")
    );
  const movedBtwReplies = new Map<string, Promise<boolean>>();
  // Keep the disposition in this process if its private state directory cannot be written.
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
  ): Promise<AcceptedUserTurnDelivery | undefined> => {
    const accepted = await acceptedUserTurn(rendered, owner, address, frame);
    if (accepted === undefined) return undefined;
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
        owner.waitingHandoffs.set(held, () => replyToMovedSend(owner, delivery));
      else replyToMovedSend(owner, delivery);
      return accepted;
    }

    if (relayOpen(owner)) {
      // Install the close action before flushing the pending receipt. Closing does not wait
      // for that flush or for any earlier host write.
      const receipt: PendingCommand = {
        ...address,
        state: "pending",
        body: turn.body,
        confirmed_at_ms: Date.now(),
        mode: turn.mode,
      };
      owner.pendingCommands.set(key, { receipt, delivery, kind });
      rememberCommand(key, receipt);
    } else if (kind === "slash") {
      // The relay closed during the accept. Keep the reply in the promise shutdown awaits.
      await replyToReturnedCommand(delivery, address, "refuse");
    } else {
      // The accept was still out when this relay closed. That command cannot run on return.
      const confirmed = { ...address, command_outcome: "not_sent" } as const;
      markCommand(confirmed, "refuse");
      // Keep the shell's explicit refusal, even when the host has already left. If this
      // reply fails, the returned frame can retry the refusal, never the command.
      try {
        const body = shuttingDown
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

  /**
   * Refuses a targeted Dispatch message to a Legion controller with `error`, as `session`, the
   * session the caller captured when it took the frame. An error reply means the agent was not
   * handed the frame: the claim is released before the reply goes out, and the frame is done once
   * the reply is posted.
   */
  const refuseControllerTarget = (
    owner: Relay,
    relayed: ConsumerFrame,
    held: DeliveryClaim,
    delivery: DispatchDelivery,
    error: string,
    session: string
  ): void => {
    owner.waitingHandoffs.delete(held);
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

  /**
   * A person's targeted Dispatch message or comment to a Legion controller, before Dispatch's
   * accept spends its attempt. The stored item is read back as the addressed session and held to
   * `person`, the attempt, the mode and the recipient the frame names. A recipient the listener
   * replaced counts only as the successor the read names (`replaced_session`). The answer is the
   * stored body, or undefined once this has answered the frame itself: refused to its sender, or
   * released for the listener to send again. A read that did not settle releases the frame, so it
   * spends none of the relay's render failures.
   */
  const checkControllerRequest = async (
    owner: Relay,
    relayed: ConsumerFrame,
    held: DeliveryClaim,
    person: string,
    delivery: DispatchDelivery
  ): Promise<{ readonly body: string } | undefined> => {
    const session = owner.sessionID;
    const sendAgain = (refusal: RefusalClass): undefined => {
      owner.waitingHandoffs.delete(held);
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
        { session, target: delivery.replyFields.target, attempt: delivery.attempt }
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
    // Dispatch has not accepted the request as a user turn. Let the relay send it again after
    // startup instead of taking the controller's first turn slot.
    const startup = publishedInterface?.startupTurn;
    if (
      delivery.mode !== "btw" &&
      startup?.session === session &&
      (startup.sentAt === undefined || Date.now() - startup.sentAt < STARTUP_TURN_CAP_MS)
    ) {
      return sendAgain("startup_deferral");
    }
    return { body: stored.body };
  };

  // A reservation counts a possible model input, not a card or confirmed shell. Dropping only
  // that reservation leaves the frame claimed. The full claim answers done after recording,
  // or nak on release; a release during handoff waits so the consumer can count a throw first.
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
      // A throw belongs to the consumer's failure handling, not the deferred nak path.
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

  // A Legion controller is told every frame Envoy delivers to it, so the renderer skips none for
  // it (`skipNothing`): a quiet Dispatch event, its own, a follower change naming another session
  // and a frame that is no envelope are each a card. Every other session renders as before.
  const renderFrame = (raw: string, session: string, subject: string, wholeBody?: WholeBody) =>
    renderInbound(raw, session, subject, wholeBody, {
      skipNothing: publishedInterface?.roleClaim.controllerProcess === true,
    });

  // Validate, deduplicate and authorize in consumer order, under the fixed relayed recipient.
  // The ordered host work stays in the promise returned to the consumer, so a throw still goes
  // through the consumer's failure handling rather than acknowledging an unwritten frame.
  const deliver = async (owner: Relay, relayed: ConsumerFrame): Promise<void> => {
    const session = owner.sessionID;
    const subject = relayed.subject;
    const raw = relayed.data;
    let rendered = renderFrame(raw, session, subject);
    const dedupeIdentity = ClaimIdentitySchema.safeParse(rendered.envelope);
    const identity = dedupeIdentity.success ? dedupeIdentity.data : undefined;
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
    // A returned copy can reach a new relay while the POST is still out. Join it before
    // claiming the event or enqueuing any host work, even when this copy is now late.
    if (btw !== undefined && btwFile !== undefined) {
      let receipt: MovedBtwReceipt | undefined;
      try {
        receipt = readMovedBtw(btwFile);
      } catch (error) {
        logger.warn("envoy: could not read a moved BTW receipt", { error: messageFor(error) });
        relayed.nak("other");
        return;
      }
      if (receipt === "answered") {
        relayed.done();
        owner.delivery.persist();
        return;
      }
      if (receipt === "pending") {
        return settleMovedBtw(owner, relayed, replyToMovedBtw(session, btw, btwFile));
      }
    }
    // An in-memory claim cannot see a frame written before this process restored the transcript.
    // A ledger restored from a bounded record answers a frame that record left out only once
    // every entry is read (`DeliveryLedger.delivered`): before the claim or any other effect.
    let written = false;
    if (!rendered.skip && identity !== undefined && ledger !== undefined) {
      const known = ledger.delivered(identity);
      if (known instanceof Promise) {
        try {
          written = await known;
        } catch (error) {
          logger.warn("envoy: could not read the replay ledger for a frame; it comes again", {
            error: messageFor(error),
          });
          relayed.nak("other");
          return;
        }
        if (!relayOpen(owner)) {
          relayed.nak(closedRelayRefusal());
          return;
        }
      } else written = known;
    }
    const held = rendered.skip ? undefined : delivered.claim(identity);
    const claim = held === undefined ? undefined : createRelayDeliveryClaim(owner, relayed, held);
    const repeat = held !== undefined && written;
    // Keep a live BTW on the closing relay's list until it can start its side turn.
    const returnBtw =
      held !== undefined && !repeat && btw !== undefined && btwFile !== undefined && !relayed.late
        ? () => {
            if (relayOpen(owner)) return false;
            // The same callback fences the queued handoff and the full body read. Once closure
            // takes it, neither continuation can reply, even if the host returns to this id.
            if (owner.waitingHandoffs.delete(held)) {
              rememberMovedBtw(btwFile, "pending");
              held.release();
              void settleMovedBtw(owner, relayed, replyToMovedBtw(session, btw, btwFile));
            }
            return true;
          }
        : undefined;
    if (held !== undefined) owner.waitingHandoffs.set(held, returnBtw);
    try {
      // A Legion controller is told every event Envoy delivers to it, as it came, on the path
      // every other session takes. A person's targeted Dispatch request to it must also match the
      // copy Dispatch stored before Dispatch's accept spends its attempt (`checkControllerRequest`);
      // the person is the one its frame names.
      const person =
        !repeat &&
        publishedInterface?.roleClaim.controllerProcess === true &&
        controllerInbound(rendered).kind === "person"
          ? rendered.dispatchActor?.id
          : undefined;
      if (held !== undefined && person !== undefined && rendered.delivery !== undefined) {
        const checked = await checkControllerRequest(
          owner,
          relayed,
          held,
          `user:${person}`,
          rendered.delivery
        );
        if (checked === undefined) return;
        rendered = renderFrame(raw, session, subject, { body: checked.body });
      }
      let accepted: AcceptedUserTurnDelivery | undefined;
      let input: PendingDispatchInput | undefined;
      let resumedCommand: CommandReceipt | undefined;
      if (held !== undefined && claim !== undefined && !repeat && isUserTurnCandidate(rendered)) {
        const address = {
          session_id: session,
          message_id: rendered.delivery.id,
          attempt: rendered.delivery.attempt,
        };
        const key = handledAttemptKey(address.message_id, address.attempt);
        const scoped = commandAnswerKey(address);
        const inFlight = acceptingDispatchAttempts.get(scoped);
        if (inFlight !== undefined) await inFlight;
        await resolveAttemptHistory(session, key);
        if (relayOpen(owner)) {
          resumedCommand = dispatchCommands.get(key) ?? returnedShells.get(scoped)?.receipt;
          if (resumedCommand?.state !== "answered" && resumedCommand?.state !== "spent") {
            // A refusal or answer recorded after a switch may not be in the transcript.
            const late = readLateCommandReceipt(process.env, address);
            if (late !== undefined) {
              dispatchCommands.set(key, late);
              resumedCommand = late;
            }
          }
          if (resumedCommand === undefined) {
            const canWithdraw = typeof activeSessionContext?.withdrawQueued === "function";
            const reserve = (): PendingDispatchInput | undefined => {
              if (owner.pendingInputs.size >= AGENT_STREAM_LIMITS.withdrawnMessages)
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
              owner.pendingInputs.set(held, reserved);
              return reserved;
            };
            const delivery = rendered.delivery;
            const refuseAtBound = async (): Promise<void> => {
              owner.waitingHandoffs.delete(held);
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
            // Only Dispatch's read can exempt a shell-looking frame. Direct message bodies
            // cannot be edited, so this classification stays valid through accept. A failed
            // read keeps the reservation.
            const needsReservation = canWithdraw && !handledDispatchAttempts.has(key);
            let storedShell = false;
            if (needsReservation && commandKind(rendered.delivery.body) === "shell") {
              const dispatch = await timedDispatchClient(WHOLE_BODY_TIMEOUT_MS, () => session);
              const body =
                dispatch === undefined
                  ? undefined
                  : await wholeCarriedBody(dispatch, rendered.delivery, session);
              if (!relayOpen(owner)) {
                owner.waitingHandoffs.delete(held);
                held.release();
                relayed.nak(closedRelayRefusal());
                return;
              }
              storedShell = body !== undefined && commandKind(body.body) === "shell";
            }
            // Reserve before accept records the attempt. Skills and slash inputs can expand
            // to prompts, so only a confirmed shell bypasses the model-input bound.
            if (needsReservation && !storedShell) {
              input = reserve();
              if (input === undefined) {
                await refuseAtBound();
                return;
              }
            }
            const accepting = acceptForHandoff(owner, rendered, address, key, held, relayed);
            acceptingDispatchAttempts.set(scoped, accepting);
            try {
              accepted = await accepting;
            } finally {
              acceptingDispatchAttempts.delete(scoped);
            }
            if (accepted === undefined || commandKind(accepted.turn.body) === "shell") {
              claim.releaseReservation();
              input = undefined;
            } else if (input !== undefined && relayOpen(owner)) {
              input.state = "accepted";
            }
            // Flush only for the original handoff. A returned copy can use the close
            // disposition without waiting for the former relay's session file to be written.
            if (relayOpen(owner) && owner.pendingCommands.has(key)) {
              await activeSessionContext?.sessionManager.ensureOnDisk();
            }
          } else if (
            resumedCommand.state === "pending" &&
            commandKind(resumedCommand.body) === "shell" &&
            !owner.pendingCommands.has(key) &&
            pendingShellTimeLeft(resumedCommand) > 0
          ) {
            // A timely return owns the command now, even if the host handoff or shell slot is
            // still busy. A later move uses the same receipt and its original confirmation time.
            owner.pendingCommands.set(key, {
              receipt: resumedCommand,
              delivery: rendered.delivery,
              kind: "shell",
            });
            dispatchCommands.set(key, resumedCommand);
            cancelReturnedShell(scoped);
          }
        }
      }
      const handoff = owner.handoff.then(async () => {
        if (returnBtw?.() === true) return;
        // A removal can change the local follows even if it renders no card. Do not apply
        // removal from a closed relay to the conversation the host has since opened.
        if (
          rendered.delivery === undefined &&
          rendered.envelope?.source === "dispatch" &&
          relayOpen(owner)
        ) {
          await closeRemovedSubscriptions(relayed);
        }
        // An accepted turn or a returned command uses the ordered handoff's own move check.
        if (accepted === undefined && resumedCommand === undefined && !relayOpen(owner)) {
          if (held !== undefined) {
            owner.waitingHandoffs.delete(held);
            held.release();
          }
          relayed.nak(closedRelayRefusal());
          if (!shuttingDown && held !== undefined && rendered.delivery !== undefined) {
            cardNotShown(session, identity);
          }
          return;
        }
        if (held === undefined || claim === undefined) {
          relayed.done();
          return;
        }
        // A card already being prepared can finish across a move. An accepted turn cannot.
        if (accepted === undefined && resumedCommand === undefined && returnBtw === undefined)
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
          accepted,
          resumedCommand,
          returnBtw,
          input
        );
      });
      owner.handoff = handoff.catch(() => undefined);
      // release() can invoke deliver() again synchronously. Install the tail first. This only
      // frees the pump: the frames still hold their slots in the consumer until done or nak.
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

  // Every reply and read names the addressed session, even if the host moved while the frame
  // waited to be handed over. The current session is used only for a card with no fixed target.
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
    // The session a card of this frame is for, read as that card goes out. A Dispatch delivery
    // is the one frame held to the session it names: the person wrote to that session, and a
    // card handed to nobody leaves its claim released, so the relay naks the frame and the
    // listener sends it again to that session (`deliverRelayed`). Every other frame - a peer's
    // card, a Dispatch notification, a role forward - goes to the conversation the host has
    // open then, the one that took it: nobody addressed a session to hold such a frame to, and
    // the conversation the host wrote it into is the one whose transcript now records it
    // (`writtenCardIdentity`, in `../src/missed-messages`).
    const cardSession = (): string => (rendered.delivery !== undefined ? session : hostSessionID());
    const envelope = rendered.envelope;
    // A targeted message's delivery is the Dispatch message the card's `details` name
    // (`handCard`). A targeted comment is no message the session's message list holds.
    const deliveredMessage =
      rendered.delivery?.resource === "message" ? rendered.delivery.id : undefined;
    // A payload the card could not lay out is shown as the text its sender sent: said once, for
    // the frame this session is shown, and never for a repeat the checks above answered.
    if (rendered.payloadShownAsText !== undefined) {
      logger.warn(
        "envoy: a message's payload is shown as its text; the card could not lay it out",
        {
          event_id: rendered.envelope?.event_id ?? "unknown",
          error: rendered.payloadShownAsText,
        }
      );
    }
    // The host wrote the frame, or handled it without writing anything: the ledger records it,
    // so no redelivery shows it again, here or after a restart, and the claim is settled, so
    // nothing waits on it. The record reaches the transcript of the session
    // it was delivered in even while that session shuts down (`recordDeliveredFor`): a BTW
    // answered as the session stops must not come back from a redelivery after its resume.
    //
    // That write lands only while the addressed session is the one this process writes its
    // transcript to (`writeSessionID`); `recordDeliveredFor` makes that test itself, and answers
    // false when the write it queued did not reach the host - the host moved while the write
    // waited behind the writes before it, or the write failed - which would settle the claim
    // with nothing written: the session's transcript would lose the delivery, and its resume
    // would show the person's line again as a card. The write cannot be made from the
    // conversation the host moved to, so the loss is logged instead of settled in silence.
    const recordTaken = async (frame: DedupeIdentity): Promise<void> => {
      // With no ledger at all, no session's record loses anything.
      if (
        ledger === undefined ||
        ((relay === owner || stoppedRelay === owner) &&
          (await ledger.recordDeliveredFor(session, frame)))
      ) {
        return;
      }
      logger.warn("envoy: a delivery was not recorded in the session it was addressed to", {
        addressed: session,
        eventID: frame.event_id,
        open: sessionID,
      });
    };
    const taken = async (): Promise<void> => {
      if (identity !== undefined) await recordTaken(identity);
      claim.settle();
    };
    // A delivery the addressed session did not take goes back to that session.
    // Nothing is handed to the new session or marked as shown.
    const goBack = (): void => {
      logger.warn("envoy: a delivery was not taken here; the session it names is closed", {
        addressed: session,
        eventID: envelope?.event_id,
        open: sessionID,
      });
      claim.release();
    };
    // An error reply means the agent was not handed the frame: Dispatch records the attempt
    // failed, and a same-mode re-send of it must reach this session again, so the claim is
    // released before the reply goes out. A BTW side turn adds nothing to the transcript, so
    // running it again for that re-send repeats no work the session kept. A relay frame is done
    // once the reply is posted: the re-send is a new frame.
    const refuse = async (delivery: DispatchDelivery, error: string): Promise<void> => {
      held.release();
      await postDispatchReply(delivery, { error }, session);
      relayed.done();
    };
    // The ordered host handoff starts side turns and replies but does not wait for either.
    // Their work holds the addressed session (`underWay`). One that throws releases the claim
    // and is done (a BTW is in the ledger already, so its redelivery would be dropped).
    const offWorker = (work: () => Promise<void>): void => {
      void underWay(session, work).catch((error: unknown) => {
        held.release();
        logger.warn(`envoy: failed to deliver envelope ${envelope?.event_id ?? "unknown"}`, {
          error: messageFor(error),
        });
        relayed.done();
      });
    };
    // Keep the frame's claim open until Dispatch confirms the answer. A failed post uses the
    // listener's redelivery delay, not the consumer's give-up path for failed cards.
    const finishCommand = (answer: Promise<boolean>): void => {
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
        .finally(() => owner.waitingHandoffs.delete(held));
    };
    return claim.handoff(async () => {
      if (input?.cancellation.signal.aborted) return;
      const direct = rendered.delivery;
      const commandKey =
        (accepted !== undefined || resumedCommand !== undefined) && direct !== undefined
          ? handledAttemptKey(direct.id, direct.attempt)
          : undefined;
      // A second frame could have queued behind the first with the same pending receipt.
      // Read the current state again before handing anything to the host.
      const command =
        commandKey === undefined ? undefined : (dispatchCommands.get(commandKey) ?? resumedCommand);
      if (commandKey !== undefined && command?.session_id === session && direct !== undefined) {
        if (!relayOpen(owner)) {
          returnPendingCommand(owner, commandKey);
          owner.waitingHandoffs.delete(held);
          goBack();
          return;
        }
        const answering = answeringCommands.get(commandAnswerKey(command));
        if (answering !== undefined) {
          finishCommand(answering);
          return;
        }
        if (command.state === "spent" || command.state === "answered") {
          owner.waitingHandoffs.delete(held);
          await taken();
          return;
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
                // A final reply that names no outcome, as for a shell whose result is unknown,
                // reads `not known` in the list, as a command not answered yet does, so the
                // session records the take once Dispatch has the reply.
                if (result.command_outcome === undefined) recordTake(session, direct.id);
              },
              command.state === "refuse" || command.state === "shell-too-late"
            )
          );
          return;
        }
        if (command.state === "pending" && pendingKind === "shell") {
          const shell = shellCommandFrom(command.body);
          if (shell === undefined) throw new Error("a pending shell command has no command text");
          if (envelope !== undefined) noteInbox(envelope);
          const pending = owner.pendingCommands.get(commandKey);
          if (pending === undefined) {
            const answer = refuseCommand(direct, command, "shell-too-late");
            cancelReturnedShell(commandAnswerKey(command));
            finishCommand(answer);
            return;
          }
          if (resumedCommand === undefined) {
            owner.pendingCommands.delete(commandKey);
            finishCommand(runShellCommandTurn(direct, owner, command, shell));
          } else {
            // Copies on this relay share the wait for a free shell slot.
            pending.answer ??= underWay(session, () =>
              resumeShellCommandTurn(direct, owner, command, shell)
            );
            finishCommand(pending.answer);
          }
          return;
        }
        if (command.state === "pending" && resumedCommand !== undefined) {
          finishCommand(refuseCommand(direct, command, "refuse"));
          return;
        }
      }
      // Only a card or BTW needs the full body read. An accepted Send or Aside already has the
      // stored body from Dispatch. A read that fails leaves the card with what the event carried.
      // Whether the event cut the body is kept for the close check below.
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
      } else if (rendered.delivery?.mode === "btw" && relayed.late === true) {
        if (shuttingDown) {
          held.release();
          relayed.nak("shutdown");
          return;
        }
        // A BTW that arrives late (delivered before, or stored before this connection's epoch
        // began) never starts a side turn: it is one inert card, as a replayed BTW is, written to
        // the transcript and done then. Its answer, if any, is on Dispatch.
        noteBtw(identity?.event_id);
        unwritten.sendCard(
          cardSession(),
          `${storedText(rendered.content, relayed.storedAt)}\n${LATE_BTW_NOTE}`,
          "inert",
          identity,
          claim,
          deliveredMessage
        );
      } else if (rendered.delivery?.mode === "btw") {
        // A BTW is answered on Dispatch or refused there, never shown as a card: a redelivery
        // must never come back as a card that starts a turn. The ledger
        // records it by its event id alone before the side turn and before any reply is posted,
        // so it is never left unrecorded whatever happens after (a reply that fails, a
        // redelivery while the POST is in flight, the process ending mid-turn or mid-POST), and
        // the record reaches the transcript of the session it was delivered in even while that
        // session shuts down (`recordDeliveredFor`), so a resume of it passes the copy over too.
        // A same-mode Retry carries a new event id under the same dedupe key, and still reaches
        // the session once a refusal released the claim. The side turn and the reply run off the
        // caller: the next frame does not wait for the model.
        noteBtw(identity?.event_id);
        if (identity?.event_id !== undefined) {
          await recordTaken({ event_id: identity.event_id });
        }
        if (returnBtw?.() === true) return;
        owner.waitingHandoffs.delete(held);
        const delivery = rendered.delivery;
        const answer = sideTurn(activeSessionContext);
        if (answer === undefined) {
          offWorker(() => refuse(delivery, "This OMP host does not support BTW delivery"));
        } else {
          offWorker(async () => {
            try {
              const reply = await answer({ prompt: delivery.body });
              await postDispatchReply(delivery, { body: reply.replyText }, session);
              // The side turn's answer enters no conversation, so once Dispatch has it the
              // session records the take of the person's message.
              if (delivery.resource === "message") recordTake(session, delivery.id);
              await taken();
            } catch (error) {
              if (writeStillRunning(error)) {
                // A reply Dispatch holds settles this attempt when it finishes. A new error
                // reply could settle it first with a false failure, so only release the claim.
                logger.warn(
                  `envoy: a BTW's reply ${stillRunningText(error.running.told)} on Dispatch`,
                  { eventID: envelope?.event_id, key: error.key }
                );
                held.release();
                relayed.done();
                return;
              }
              await refuse(delivery, messageFor(error));
            }
          });
        }
      } else if (
        cut !== undefined &&
        rendered.delivery !== undefined &&
        wasOpen &&
        !sessionOpen(session)
      ) {
        goBack();
      } else {
        // A Legion controller is shown a malformed targeted delivery with no reply address as a
        // card of what its frame holds, where every other session drops it.
        if (rendered.malformedDelivery === true) {
          logger.warn(
            "envoy: showing a Legion controller a malformed Dispatch targeted delivery without a reply address"
          );
        }
        // The pictures the delivered text embeds reach the model beside it, read with the
        // addressed session's own Dispatch bearer, each picture once in this session. They count
        // as shown only once the host took the send: one that throws releases the claim, and the
        // delivery Dispatch retries must carry them again. `session` names the accept, the reads
        // and the replies. Read the current picture set at handoff, after the accept and after
        // earlier frames have been handed over. Mark nothing until this card or turn is handed
        // over too. A targeted card or turn still has to pass its own open-session check.
        if (accepted === undefined) {
          const card = await withDeliveredPictures(
            rendered.content,
            rendered.pictures ?? [],
            () => timedDispatchClient(DELIVERY_PICTURES_TIMEOUT_MS, () => session),
            true,
            shownPictures(sessionID)
          );
          // Only an event attributed directly to a person can make this card a fresh awareness
          // period. Dispatch marks an agent acting for a person in `actor.act`, so it shares the
          // bounded agent-card path instead. This runs after every picture is ready but before
          // the card's agent-initiated run can begin, for the session the card goes to: a frame
          // that is no delivery follows the conversation the host has open (`cardSession`), so a
          // `/new` or a `/resume` during the arming read arms the session it moved to as well.
          if (isHumanDispatchCard(rendered)) {
            let destination = cardSession();
            await armAskAwarenessForPersonInput(activeSessionContext, destination);
            while (cardSession() !== destination) {
              destination = cardSession();
              await armAskAwarenessForPersonInput(activeSessionContext, destination);
            }
          }
          // Settled once the host writes the card, or at once when nothing waits on that. How
          // the card goes, and why, is the wake's (`handCard`, `../src/card-wake`). The accept,
          // the picture load, or both, may have run across a `/new` or a `/resume`: a delivery's
          // card is then for a session open nowhere here, so it is handed to nobody (`closed`)
          // and its pictures stay unshown, which is what the copy the relay sends that session
          // again carries. A frame that is no delivery has its card in the conversation the
          // host moved to, the one that took it (`cardSession`).
          if (shuttingDown) {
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
            deliveredMessage
          );
          if (outcome !== "closed") markPicturesShown(shownPictures(destination), card.shown);
        } else {
          const { turn } = accepted;
          // Sent exactly as Enter, or an aside, at the terminal sends it, the person's pictures
          // beside their text.
          if (input?.cancellation.signal.aborted) return;
          const pictures = relayOpen(owner)
            ? withDeliveredPictures(
                turn.body,
                pictureAddresses(turn.body),
                () => timedDispatchClient(DELIVERY_PICTURES_TIMEOUT_MS, () => session),
                false,
                shownPictures(session)
              )
            : undefined;
          const delivery =
            pictures === undefined
              ? undefined
              : input === undefined
                ? await pictures
                : await Promise.race([pictures, input.withdrawn]);
          if (input?.cancellation.signal.aborted) return;
          const returnSend = owner.waitingHandoffs.get(held);
          owner.waitingHandoffs.delete(held);
          const open = relayOpen(owner);
          if (open && envelope !== undefined) noteInbox(envelope);
          const sendUserInput = pi.sendUserInput;
          if (delivery === undefined || !open) {
            if (commandKey !== undefined) returnPendingCommand(owner, commandKey);
            returnSend?.();
            goBack();
            return;
          }
          // Record the slash handoff before calling the host so a replay cannot run it again.
          if (commandKey !== undefined && command?.state === "pending") {
            owner.pendingCommands.delete(commandKey);
            markCommand(command, "spent");
          }
          if (input !== undefined) input.state = "handed";
          if (sendUserInput === undefined) {
            // Without typed input, refuse a slash command. Other text goes to the model.
            const refusal = typedInputAnswer(turn, { hostVersion: VERSION });
            if (refusal !== undefined) {
              offWorker(async () => {
                await postDispatchReply(accepted.delivery, refusal, session);
                await taken();
              });
              return;
            }
            // Noted right before the send, after the pictures load: a run that ends while they
            // load clears every text note (endInjectedUserTurns), and this turn must still be found.
            const injectionSessionID = sessionID;
            noteInjectedUserTurn(injectionSessionID, turn.body, turn.messageId);
            notedSessionIDs.add(injectionSessionID);
            // Oh My Pi rejects a prompt it dropped before its turn began
            // (`PiApi.sendUserMessage`): the drop is logged through the tell gate (`logger`), as
            // every warning of this delivery's own is.
            void Promise.resolve(
              pi.sendUserMessage(delivery.content, {
                ...(turn.mode === "aside" && { deliverAs: "aside" as const }),
                // No `origin`, as `runTypedInput` sends it: the person's turn ends no cooldown.
              })
            ).catch((error: unknown) =>
              logger.warn(
                `envoy: Oh My Pi dropped the message ${turn.messageId} before its turn began`,
                {
                  error: messageFor(error),
                }
              )
            );
            markPicturesShown(shownPictures(injectionSessionID), delivery.shown);
            // Done once the host writes the user message its text is found as, or at the run's
            // end, which stops that search (`endInjectedUserTurns`).
            unwritten.awaitTurn(turn.messageId, {
              sessionID: injectionSessionID,
              identity,
              claim,
              via: "text",
            });
          } else {
            unwritten.awaitTurn(turn.messageId, { sessionID, identity, claim, via: "typed" });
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
      }
    });
  };

  const RESUBSCRIBE_DELAY_MS = Number(process.env.ENVOY_RESUBSCRIBE_DELAY_MS ?? "") || 5_000;

  // The topics this session follows, as the concrete subjects a registration carries
  // (`expandSubscriptionTopics`). The listener relays every one of them from the session's own
  // durable consumer, so the plugin holds no NATS subscription on any of them: after a
  // registration its connection holds exactly its relay subject and its agent-stream control
  // subject.
  const followed = new Set<string>();
  const subagentTargets = new Set<SubagentTopicTarget>();
  interface DirectSubagent {
    target: SubagentTopicTarget | undefined;
    readonly childID: string;
    readonly agentID: string | undefined;
    readonly sessionFile: string | null | undefined;
    opening: Promise<string | undefined> | undefined;
  }
  const directSubagents = new Map<string, DirectSubagent>();
  let stopDirectRosterWatch: (() => void) | undefined;
  let hasRelayedSubagentTopics = false;
  const parentFollowSince = new Map<string, number>();
  const pendingSubagentRemovals = new Set<string>();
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
    stopDirectRosterWatch?.();
    stopDirectRosterWatch = undefined;
    pendingSubagentRemovals.clear();
  };
  let shortRegistry: { sessionID: string; keys: Map<string, string> } | undefined;
  const shortRegistryKeysFor = (id: string) =>
    shortRegistry?.sessionID === id ? shortRegistry.keys : undefined;

  // Follows `topic`; answers each subject it newly followed, so a caller registers only a change
  // and a role's claim knows which of its subjects the session did not follow already
  // (`createRoleTopicFollows`).
  const followNew = (topic: string): string[] => {
    const added: string[] = [];
    for (const subject of expandSubscriptionTopics([topic])) {
      if (followed.has(subject)) continue;
      followed.add(subject);
      if (hasRelayedSubagentTopics) parentFollowSince.set(subject, Date.now());
      added.push(subject);
    }
    return added;
  };
  const follow = (topic: string): boolean => followNew(topic).length > 0;
  const dropFollow = (subject: string): boolean => {
    parentFollowSince.delete(subject);
    return followed.delete(subject);
  };

  // Whether taking `subjects` out of the registry takes a subject the session still follows with
  // them: the client's unsubscribe expands a closed `X.>` to `X` too (`expandSubscriptionTopics` in
  // `transport.ts`), and `X` can be the session's own, which then needs registering again.
  const takesFollowedBase = (subjects: readonly string[]): boolean =>
    expandSubscriptionTopics(subjects).some(
      (subject) => followed.has(subject) || childTopicHeld(subject)
    );

  // Stops following `topic`; false when the session did not follow it, so nothing closed.
  const unfollow = (topic: string): boolean => {
    let dropped = false;
    for (const subject of expandSubscriptionTopics([topic])) {
      if (dropFollow(subject)) dropped = true;
    }
    return dropped;
  };

  // How long one open waits for the server to confirm it (the bound claude-envoy's handoff flush
  // uses for the same round trip), and the whole wait a pass pays: the first open that is not
  // answered within it marks the connection unanswered, and every later open on that connection
  // goes on without waiting (`unanswered`).
  const SUBSCRIBE_FLUSH_TIMEOUT_MS =
    Number(process.env.ENVOY_SUBSCRIBE_FLUSH_TIMEOUT_MS ?? "") || 10_000;

  // The time a pass may still need once its NATS dial answers: the first subscription's
  // confirmation, then one listener call for the registration with its retry. A dial's redials end
  // this long before the pass's deadline (`dialNats`), so a connection that answers late still
  // leaves the pass time to register. 10 + 2 x 5 + 0.25 = 20.25 s at the defaults.
  const PASS_AFTER_DIAL_MS =
    SUBSCRIBE_FLUSH_TIMEOUT_MS +
    LISTENER_CALL_ATTEMPTS * LISTENER_CALL_TIMEOUT_MS +
    (LISTENER_CALL_ATTEMPTS - 1) * LISTENER_CALL_RETRY_DELAY_MS;

  // The connections that have not answered a round trip since they last did. A background
  // confirmation asks each of them for that answer and clears the mark however it ends - on the
  // answer, on a connection closed for good, on a shutdown, or at its cap; a reconnect
  // clears it too (`watchReconnects`), since a reconnected connection answers again and nats.js
  // has sent every live subscription on it afresh. While a mark stands, an open on that connection
  // pays no bound at all: the reconcile pass opens this session's relay subject and its
  // agent-stream control subject one after another before it registers, so a bound paid per open
  // would hold the session's registration for ten seconds times the subjects it opened.
  const unanswered = new Set<SessionInbound>();

  // `promise`, or a rejection naming `what`, once `ms` pass. Its text is this plugin's own, so a
  // NATS failure notice prints it whole (`LoggableError`).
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

  // How long the background confirmation goes on asking a connection that answers nowhere; it
  // waits RESUBSCRIBE_DELAY_MS after each unanswered ask, and each ask waits up to
  // SUBSCRIBE_FLUSH_TIMEOUT_MS for its answer, so with the defaults one ask comes up to 15 s after
  // the one before. Reaching the cap ends the loop, which clears the connection's mark on its way
  // out as every other exit does, so the next open pays a bound of its own rather than going on
  // unconfirmed for the life of a connection that never answers.
  const BACKGROUND_CONFIRM_CAP_MS = 10 * 60_000;

  // The round trip that makes a subject this session opened live rather than merely written:
  // `connection.subscribe` only writes SUB into the connection's out buffer, and core NATS drops
  // a publish no subscription matches yet, so without it the registration can name this session's
  // relay subject — which the listener relays the session's consumer to at once — while the
  // server still has nothing to route to. The window is the whole gap between the write and the
  // next flush, when a `notifications.legion.<project>.controller` triage notice can be lost.
  // claude-envoy's channel flushes before every registration for the same reason.
  //
  // It is bounded, and the bound is paid once per connection, not once per open. A connection that
  // is reconnecting rejects every pending round trip (`resetOutbound`,
  // `nats/lib/nats-base-client/protocol.js`) and answers none until it is back, and with
  // `maxReconnectAttempts: -1` it is never closed, so a confirmation that waited such a rejection
  // out would wait for the whole outage — and the reconcile pass's own contract (above its
  // `openRelay` call) is that only opening the relay needs NATS, while the registration and the
  // role go over HTTP and an outage stops neither. So one bound is awaited:
  // answered, the caller registers a subject the server has, which is the ordering this file
  // exists for; unanswered, the subjects stay open — nats.js sends every live subscription again
  // on each connect (`sendSubscriptions`, before `flushPending`) — the caller goes on without
  // waiting for confirmation, and the confirmation runs on in the
  // background so the server's answer is still asked for, with nothing waiting on it. The
  // connection is marked unanswered meanwhile (`unanswered`), so a pass that opens both its
  // subjects waits once rather than once per subject. A notice published during the outage is
  // lost, as it is without a subscription confirmation.
  //
  // It throws only on a connection closed for good, or a session shutting down: either way this
  // connection carries nothing more, and the subjects it opened are the caller's to close.
  const confirmSubscribed = async (connection: SessionInbound, what: string): Promise<void> => {
    // This connection has not answered its last round trip, and the background confirmation is
    // already asking: waiting again would pay the bound once per open, where a pass pays it once.
    if (unanswered.has(connection)) return;
    try {
      await within(connection.flush(), SUBSCRIBE_FLUSH_TIMEOUT_MS, `confirming ${what}`);
    } catch (error) {
      if (shuttingDown || connection.isClosed()) throw error;
      // Marked before the loop starts, which is the order its own clear assumes: the loop clears
      // the mark however it ends, and this line is reached only with the connection open and the
      // session running, so its first sleep always comes before that clear.
      unanswered.add(connection);
      void confirmInBackground(connection, what);
    }
  };

  // Asks for the server's answer again, on a connection that has not given one, until it answers,
  // the connection is closed for good, the session shuts down, or BACKGROUND_CONFIRM_CAP_MS pass.
  // Nothing waits on it; what it is for is the entry in `unanswered` it clears, which is what lets
  // the open that failed, and every open after it, go on without paying the bound again. Once it
  // clears the entry the next open pays one bound of its own, which is how a connection that
  // started answering again is noticed.
  const confirmInBackground = async (connection: SessionInbound, what: string): Promise<void> => {
    const until = Date.now() + BACKGROUND_CONFIRM_CAP_MS;
    try {
      while (!shuttingDown && !connection.isClosed() && Date.now() < until) {
        await new Promise((resolve) => setTimeout(resolve, RESUBSCRIBE_DELAY_MS));
        if (shuttingDown || connection.isClosed()) return;
        try {
          await within(connection.flush(), SUBSCRIBE_FLUSH_TIMEOUT_MS, `confirming ${what}`);
          return;
        } catch {
          // Still no answer: ask again, until this connection is gone or the cap is reached.
        }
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

  // What the ledger persists, so a restart follows it again (`replayFollowedSubjects`): the
  // session's own agent subject and every followed topic the session wants for a reason of its
  // own (`registrationState.isRoleBound`). A subject only the held role wants is the role claim's
  // to open again, which a restored process without the role never does.
  const followedSubjects = (): string[] => {
    if (sessionID === "") return [];
    return replayFollowedSubjects(
      legacyAgentSubject(sessionID),
      followed,
      registrationState.isRoleBound
    );
  };

  // Acts on a `subscription.removed` naming this session, which the relay delivers like any
  // other frame: the topics it names are dropped locally, the same way envoy_unsubscribe does,
  // and taken out of the listener's registry, but only those this session followed before the
  // stream stored the frame (`closeReplayedRemoval`), so a removal the stream kept while the
  // session was away never closes a topic followed again since. Registered again without them,
  // the session's consumer stops relaying them at once.
  const closeRemovedSubscriptions = async (frame: ConsumerFrame): Promise<void> => {
    const id = sessionID;
    const closed = await closeReplayedRemoval(frame, {
      sessionID,
      relay:
        relay?.sessionID === sessionID
          ? {
              followedBefore: (topic, storedAtMs) => {
                const since = parentFollowSince.get(topic);
                return since === undefined
                  ? (relay?.delivery.followedBefore(topic, storedAtMs) ?? false)
                  : storedAtMs >= since - FOLLOW_CLOCK_ALLOWANCE_MS;
              },
            }
          : undefined,
      close: unfollow,
      // A removal names the parent, not the children using its relay.
      unregister: (topics) => {
        const expanded = expandSubscriptionTopics(topics);
        return inTopicTurns(
          expanded,
          async () => {
            if (shuttingDown || !sessionOpen(id)) return;
            const removed = expanded.filter(
              (topic) => !parentTopicHeld(topic) && !childTopicHeld(topic)
            );
            if (removed.length === 0) return;
            await active?.client
              .unsubscribe({
                sessionID: id,
                topics: removed,
                exactTopics: true,
                shortRegistryKeys: shortRegistryKeysFor(id),
              })
              .then(
                () => (sessionOpen(id) ? ledger?.released(removed) : undefined),
                (error: unknown) =>
                  logger.warn(
                    isBusUnanswered(error)
                      ? busUnansweredRemoval("the topics of a subscription removal")
                      : "envoy: a subscription removal was not taken out of the registry",
                    { topics: removed, error: messageFor(error) }
                  )
              );
          },
          sharedInterestTurns
        );
      },
      followedChanged: (topics) => ledgerFollowedChanged(expandSubscriptionTopics(topics)),
    });
    if (closed.length === 0) return;
    void Promise.resolve()
      .then(() => registerSession())
      .catch(() => undefined);
  };

  // The session this instance and the host are both on: an entry appended now lands in its
  // transcript.
  const transcriptSessionID = (): string | undefined => {
    const host = hostSessionID();
    return host !== "" && host === sessionID ? host : undefined;
  };

  // Tells the session a gap notice: a card held until the host is settled
  // (`UnwrittenFrames.sendNotice`), which the transcript records held, so a restart holds it
  // again.
  const tellGapNotice = (notice: ConsumerGapNotice): void => {
    logger.warn(`envoy: ${notice.message}`);
    sendNotice(gapNoticeText(notice));
  };

  // What this session was already shown, and the notice naming a frame it could not be shown
  // (`@legion/envoy-client/delivery-ledger`). Its sessions are this instance's: work started for
  // one session stops once the host, or this instance, is on another.
  const ledger: DeliveryLedger | undefined =
    active === undefined || !inbound
      ? undefined
      : createDeliveryLedger({
          host: {
            sessionID: () => (shuttingDown ? undefined : transcriptSessionID()),
            // A session shutting down starts no new work, but the host still writes its
            // transcript, so a refused BTW's record still reaches it (`recordDeliveredFor`).
            writeSessionID: transcriptSessionID,
            followedSubjects,
            // The notice goes to the session the ledger addresses it to, which is the session
            // the frame it names was relayed to; `showReplayCard` hands it to that session and
            // to no other (`UnwrittenFrames.sendCard`). One the open session is not handed is
            // thrown back at the ledger, which reports it as a notice that could not be shown
            // (`failureNoticeFailed`), as it does for a notice the host refused.
            showFailureNotice: async (addressed, notice) => {
              const outcome = showReplayCard(
                addressed,
                envoyNoticeText(failureNoticeFields(notice)),
                notice.envelope,
                btwEvents.has(notice.eventId) ? "inert" : "card"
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
                activeSessionContext,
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

  // The ledger's followed topics are written once a pass has opened the session's inbound: before
  // that, a topic restored from the transcript is not followed again yet, and the write would
  // drop it. A stopping session writes none (the write gate). `unfollowed` names the topics the
  // person unfollowed in this change, which the ledger records until the listener releases them
  // (`DeliveryLedger.followedChanged`).
  const ledgerOpen = (): boolean =>
    !shuttingDown && sessionID !== "" && registrationState.inboundOpenSession() === sessionID;
  const ledgerFollowedChanged = async (
    unfollowed?: readonly string[],
    exactShortKeys?: readonly string[]
  ): Promise<void> => {
    if (ledger === undefined || !ledgerOpen()) return;
    if (subagentTargets.size === 0 && directSubagents.size === 0) {
      await ledger.followedChanged(unfollowed, exactShortKeys);
      return;
    }
    // The listener merges registrations into its row. If this process dies before a child
    // closes its topics, the parent must release those interests, not adopt them on resume.
    const pending = new Set([...directSubagents.keys(), ...(unfollowed ?? [])]);
    for (const target of subagentTargets) {
      for (const topic of target.topics.keys()) {
        // An equivalent spelling keeps the listener's logical interest alive, but the child's
        // exact spelling must not become the parent's own when it restores its subscriptions.
        if (!followed.has(topic)) pending.add(topic);
      }
    }
    await ledger.followedChanged([...pending], exactShortKeys);
  };

  // Consumer delivery (`@legion/envoy-client/consumer-delivery`). While a pass holds the
  // session's inbound open, it holds the session's relay subject open, subscribed before any
  // registration, and every registration asks the listener for consumer delivery. The listener
  // relays the session's durable consumer on that subject — its agent subject and every followed
  // topic — each frame handed to `deliver` in stream order and answered `done` once written; a
  // registration it can give no consumer is refused, and the session has no inbound at all until
  // a later heartbeat's registration is answered.
  interface Relay {
    readonly sessionID: string;
    readonly delivery: ConsumerDelivery;
    // Ordered calls into the host, independent of the consumer's serial accept stage.
    handoff: Promise<void>;
    // Claims awaiting handoff or a command reply. Live BTWs and confirmed plain turns have
    // callbacks to reply when returned. Closure releases claims so the next relay can take them.
    readonly waitingHandoffs: Map<DeliveryClaim, (() => void) | undefined>;
    readonly pendingCommands: Map<string, PendingCommandHandoff>;
    // Per delivery attempt, not per message id: a retry must not replace a pending claim.
    readonly pendingInputs: Map<DeliveryClaim, PendingDispatchInput>;
    subscription: InboundSubscription | undefined;
    subagentDirect: boolean | undefined;
    /** Why the last open of the relay subject failed, or why its subscription ended, in words a
     *  notice may hold (`natsFailureReason`): a registration sent while the subject is missing
     *  names it, whoever sends it. */
    missing: string | undefined;
  }
  let relay: Relay | undefined;
  // A listener can roll back between two registrations. It cannot redirect an established
  // direct-reply client to the parent by omitting the capability on a later answer.
  let listenerAdvertisedSubagentDirect = false;
  // A stopped relay can still record refusals in its own transcript, but a replaced one cannot.
  let stoppedRelay: Relay | undefined;
  const relayOpen = (owner: Relay): boolean =>
    !shuttingDown && relay === owner && sessionOpen(owner.sessionID);
  // Why the host refuses a frame of a relay that is not open (`relayOpen`), or closes one: its
  // process is stopping, or it is no longer on the frame's session (a switch, a `/clear`).
  const closedRelayRefusal = (): CloseRefusal => (shuttingDown ? "shutdown" : "switch");
  /** Why the last pass could not open its session's inbound, for a registration sent outside a
   *  pass while that session has no relay yet (the start's dial failed before one existed). */
  let passFailure: { readonly sessionID: string; readonly text: string } | undefined;

  // A relay frame for a session the host is no longer on (a switch, before the next pass closes
  // its relay), or one that drains in while the session shuts down, is one the session cannot
  // take: `nak`, so the listener sends it again to whoever takes the session next.
  const deliverRelayed = async (delivery: ConsumerDelivery, frame: ConsumerFrame) => {
    const owner = relay;
    if (owner?.delivery !== delivery || !relayOpen(owner)) {
      frame.nak(closedRelayRefusal());
      return;
    }
    // The relay's own session, proven open on the line above: the frame is this session's and
    // every answer to it names that session, whatever the host does while it is delivered. The
    // session is held from here, in the same run as that check, until the delivery and the work
    // it hands off end (`underWay`).
    await underWay(owner.sessionID, async () => {
      const subject = legacyTwin(frame.subject) ?? frame.subject;
      const agentPrefix = legacyAgentSubject("");
      if (
        subject.startsWith(agentPrefix) &&
        isTaskSubagentAddress(subject.slice(agentPrefix.length))
      ) {
        // A private address must never fall through to the top-level inbox, even if its child
        // has since closed or this instance did not restore the address.
        const route = directSubagents.get(subject);
        const rendered = renderInbound(frame.data, subject.slice(agentPrefix.length), subject);
        if (
          route !== undefined &&
          !rendered.skip &&
          rendered.delivery === undefined &&
          rendered.envelope?.source === "agent" &&
          rendered.envelope.role === undefined
        ) {
          frame.release();
          try {
            if (route.target === undefined && route.agentID !== undefined) {
              const parentSessionFile = activeSessionContext?.sessionManager.getSessionFile();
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
      if (hasRelayedSubagentTopics) {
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
          // Child failures never change the parent's outcome. Do not answer the relay
          // while a sibling is still writing, even if the parent failed first.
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
  // The relay of session `id`, its snapshot restored from `entries` (before any `setFollowed`),
  // and every later change of it appended to the transcript of the session it is for
  // (`CONSUMER_STATE_ENTRY`): after a frame is written, after the followed topics change, after
  // a registration answer moves the stream, and as soon as a relay frame tells the session of a
  // gap or a replaced stream, so a restart resumes on the new stream and tells it nothing again.
  // The follows map goes with an entry only when it changed, so a written frame costs one resume
  // point beside the frame's own entries; what the relay restored is stored already and is not
  // appended again.
  const createRelay = (
    id: string,
    restored: ConsumerDeliverySnapshot | undefined,
    ledger: DeliveryLedger
  ): Relay => {
    let persistedFollows = "";
    const delivery: ConsumerDelivery = createConsumerDelivery({
      sessionID: id,
      ledger: {
        liveFailed: ledger.liveFailed,
        delivered: (identity) => {
          if (subagentTargets.size > 0) return false;
          // A live BTW records its event just before the side turn. If closure won while that
          // write was finishing, the returned frame must still wait for Dispatch's refusal.
          const settledBtw = (): boolean => {
            if (identity.source !== "dispatch" || identity.event_id === undefined) return true;
            try {
              return readMovedBtw(movedBtwFile(id, `event:${identity.event_id}`)) !== "pending";
            } catch {
              return false; // Let deliver read the receipt before answering the frame.
            }
          };
          const known = ledger.delivered(identity);
          return known instanceof Promise
            ? known.then((seen) => seen && settledBtw())
            : known && settledBtw();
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
        if (connection === undefined) throw new Error("no NATS connection");
        connection.publish(reply, codec.encode(body));
      },
      persist: (snapshot) => {
        // Another session's transcript is not this relay's to write to: the change is appended
        // once the host records in this session again.
        if (relay?.delivery !== delivery || transcriptSessionID() !== id) return false;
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

  // Subscribes the relay subject, unless it is open: a subscription on a connection the listener
  // has not been told of begins a new epoch, which the next registration carries. A queued task
  // hands in its own fenced `connect`, so a task the host outran opens no relay subject: the
  // acquisition refuses and this call throws out of the task.
  const subscribeRelay = async (
    owner: Relay,
    connect: () => Promise<SessionInbound> = ensureConnection
  ): Promise<void> => {
    if (owner.subscription !== undefined) return;
    let connected: SessionInbound;
    try {
      connected = await connect();
    } catch (error) {
      // A step the task refused (its pass was abandoned, or its session moved) is no reason the
      // subject is missing: the reason recorded before it stands.
      if (relay === owner && !stepWasRefused(error) && !taskWasAbandoned(error)) {
        owner.missing = natsFailureReason(error);
      }
      throw error;
    }
    if (relay !== owner || owner.subscription !== undefined) return;
    const subscription = connected.subscribe(owner.delivery.subject);
    owner.subscription = subscription;
    owner.missing = undefined;
    owner.delivery.beginEpoch();
    void pumpRelay(owner, subscription, connected);
    // The relay's own registration names this session's delivery subject the moment this returns,
    // and the listener publishes to it at once, so a SUB still in the out buffer costs the first
    // frames. A round trip this connection can still answer later does not fail the open, so only
    // a connection closed for good gets past the confirmation, and then this subject goes with it:
    // `retryRelay` bails while `owner.subscription` is set, and `pumpRelay` starts no retry of its
    // own for a subscription whose owner no longer names it, so the caller - the reconcile pass,
    // or `retryRelay` behind a later pump end - opens the relay again only because this throws
    // with the field cleared.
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

  // Opens session `id`'s relay subject, closing another session's relay first.
  const openRelay = async (
    context: SessionContext,
    id: string,
    connect: () => Promise<SessionInbound>
  ): Promise<void> => {
    if (ledger === undefined) return;
    if (relay?.sessionID !== id) {
      const state = readHistory(
        context.sessionManager,
        () => readReducer(context.sessionManager, SESSION_REDUCERS.consumer, id),
        "pi-envoy consumer restore"
      );
      const restored = state instanceof Promise ? await state : state;
      if (context.sessionManager.getSessionId() !== id || shuttingDown) return;
      closeRelay();
      relay = createRelay(id, restored, ledger);
    }
    await subscribeRelay(relay, connect);
  };

  // The session left (or shut down): its unsettled frames are answered `nak` and its relay
  // subject is closed. Nothing is relayed until the next registration is answered.
  const closeRelay = (): void => {
    const owner = relay;
    if (owner === undefined) return;
    relay = undefined;
    if (shuttingDown) stoppedRelay = owner;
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

  // Hands each relay message to the session's consumer delivery, which answers `received` at once
  // and queues the frame in stream order. A subscription that ends under the session (its
  // connection closed) is opened again after the resubscribe delay, on a new epoch, and
  // registered, so the listener restarts the relay at its ack floor.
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
      // Iterator failure falls through to the resubscribe path below.
      failure = error;
    }
    if (owner.subscription !== subscription) return;
    owner.subscription = undefined;
    if (failure !== undefined) owner.missing = natsFailureReason(failure);
    else if (connected.isClosed()) {
      // nats.js ends each subscription of a connection it closes with no error of its own, so the
      // close is why the subject went: in the plugin's own words at once, then in the close's own
      // error where it had one.
      owner.missing = RELAY_CONNECTION_CLOSED;
      void connected.closed().then((closedWith) => {
        if (!(closedWith instanceof Error) || relay !== owner) return;
        if (owner.subscription === undefined && owner.missing === RELAY_CONNECTION_CLOSED) {
          owner.missing = natsFailureReason(closedWith);
        }
      });
    }
    if (!shuttingDown && relay === owner) retryRelay(owner, RESUBSCRIBE_DELAY_MS);
  };

  const retryRelay = (owner: Relay, delayMs: number): void => {
    setTimeout(() => {
      if (shuttingDown || relay !== owner || owner.subscription !== undefined) return;
      subscribeRelay(owner).then(
        () =>
          void Promise.resolve()
            .then(() => registerSession())
            .catch(() => undefined),
        () => retryRelay(owner, NATS_RETRY_INTERVAL_MS)
      );
    }, delayMs);
  };

  // nats.js reconnected: the relay subscription is the same object, but the listener must restart
  // the relay at its ack floor, so a new epoch is registered at once.
  const renewRelayEpoch = (): void => {
    if (shuttingDown || relay?.subscription === undefined || relay.sessionID !== sessionID) return;
    relay.delivery.beginEpoch();
    void Promise.resolve()
      .then(() => registerSession())
      .catch(() => undefined);
  };

  // What a registration's answer says of consumer delivery, for the session it registered and
  // the relay it asked for. An answer for a session this instance has left, or for a relay since
  // closed, changes nothing.
  const takeDeliveryAnswer = (
    registeredSession: string,
    asked: Relay,
    result: SubscribeResult
  ): void => {
    if (sessionID !== registeredSession || relay !== asked) return;
    listenerAdvertisedSubagentDirect ||= result.subagentDirect === true;
    asked.subagentDirect = listenerAdvertisedSubagentDirect;
    asked.delivery.answered(result.delivery);
  };

  // The live agent conversation stream. This session's own turns, tool calls and
  // streamed output become frames on a core-NATS subject the notification stream does not
  // capture, so nothing is retained by the bus; the Dispatch relay forwards them to a human
  // watching the session and writes none of it down. The publisher stays silent unless a viewer
  // is attached, so a session nobody has open puts no conversation on the wire at all.
  //
  // Each session has a ring of its own, so a replay answers its session's turns alone, however
  // the host's moves and this process's passes interleave: a turn is kept in the ring of the
  // session the host records it under (`recordAgentStreamMessage`), and a control subject replays
  // and arms its own session's ring alone. A ring whose viewer still watches is kept after the
  // host moves on, so what that session still records (a person's shell command it ran) reaches
  // that viewer on its own subject; every other ring of a session this process no longer serves
  // is dropped (`pruneAgentStreams`) when a ring is made and when the control subject moves. So at
  // most the served session's, the host's live one and the rings still watched are held, and a
  // watch lapses within AGENT_STREAM_WATCH_TTL_MS of its viewer's last ping.
  const agentStreams = new Map<string, AgentStreamPublisher>();
  /** Last restored branch and last journal entry inspected are separate: a metadata refresh
   *  must not consume records before the live event projection sees them. */
  const restoredAgentStreams = new Map<string, TranscriptBranchPosition>();
  const agentStreamTip = new WeakMap<AgentStreamPublisher, string>();
  const agentStreamUserOrigins = new WeakMap<AgentStreamPublisher, UserTurnOrigins>();
  const agentStreamDispatchFirst = new WeakSet<AgentStreamPublisher>();
  /** Forgets the ring of every session but the `kept` ones, and those a viewer still watches. */
  const pruneAgentStreams = (...kept: string[]): void => {
    for (const [session, ring] of agentStreams) {
      if (kept.includes(session) || ring.watched) continue;
      agentStreams.delete(session);
      // The ring it was filled into is gone, so the session is filled again when it is taken up.
      restoredAgentStreams.delete(session);
    }
  };
  const agentStreamOf = (session: string): AgentStreamPublisher => {
    let ring = agentStreams.get(session);
    if (ring === undefined) {
      pruneAgentStreams(agentStreamControlSession);
      ring = new AgentStreamPublisher({
        now: () => Date.now(),
        journalOrder: true,
        publish: (subject, payload) => connection?.publish(subject, codec.encode(payload)),
      });
      agentStreamUserOrigins.set(ring, new UserTurnOrigins());
      agentStreams.set(session, ring);
    }
    return ring;
  };
  // A session other than this instance's own is Legion's when the bridge says so or its branch
  // holds the mark (`SESSION_REDUCERS.managed`, which keeps the mark however old).
  const managedStreamSession = (
    session: string,
    manager: SessionContext["sessionManager"]
  ): boolean =>
    session === sessionID
      ? legionManaged(session)
      : legionRoleClaimBridge().managedSessions.has(session) ||
        readReducer(manager, SESSION_REDUCERS.managed, undefined);

  // Neither an untagged daemon RPC prompt nor a tagged controller start may use the legacy
  // text matcher, even if a pending Send contains the same words.
  const matchStreamTurn = (session: string, message: unknown, daemonRpc: boolean) => {
    const tag = messageTag(message);
    if (tag === CONTROLLER_START_TAG) return undefined;
    if (daemonRpc && tag === undefined && nativeUserTurn(message)) return undefined;
    return matchInjectedUserTurn(session, message);
  };

  const recordedDispatchTurn = (handled: ReadonlySet<string>, message: unknown) => {
    const tag = messageTag(message);
    return tag !== undefined && tag !== CONTROLLER_START_TAG && handled.has(tag) ? tag : undefined;
  };

  const writeUserTurnOrigin = (
    context: SessionContext,
    session: string,
    data: UserTurnOriginRecord
  ): void => {
    if (shuttingDown || context.sessionManager.getSessionId() !== session) return;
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

  // `branch` is what `transcriptMessages` reads before `live` (`transcriptViewBranch`), and the
  // journal's record of every user turn of `live` was learned first (`UserTurnOrigins`).
  const projectStreamBranch = (
    stream: AgentStreamPublisher,
    branch: readonly unknown[],
    live: readonly unknown[],
    context: SessionContext,
    session: string,
    dispatchIdOf: (message: unknown) => string | undefined
  ): unknown[] => {
    const daemonRpc =
      context.mode === "rpc" && managedStreamSession(session, context.sessionManager);
    const { hasDispatchFirst, messages } = transcriptMessages(branch, live, (entry) => {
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
    });
    if (hasDispatchFirst) agentStreamDispatchFirst.add(stream);
    else agentStreamDispatchFirst.delete(stream);
    return messages;
  };
  // A session this process takes up with turns already in its transcript (its start on a session
  // it resumes: a pod's restart, `omp --continue`, `--resume`; a `/resume`; a fork) gets a ring
  // that initially holds none of them. Without restoration a viewer would replay none of what
  // its terminal shows. The ring a session is first given here is filled from its live
  // context (`liveContext`), as the process that ran those turns recorded them. A person's
  // Send the session took as its typed turn carries its Dispatch message as it did then: the
  // turn's tag, where the transcript records that the session handled that message
  // (`SESSION_REDUCERS.handled`), which is the turn `matchInjectedUserTurn` finds live. A session
  // whose ring is held already keeps it until the branch is replaced. Where the live context
  // starts after a compaction's cut, a message in it can belong after turns behind the cut, so the
  // ring is also handed the whole branch, which it reads only when a viewer first arms it
  // (`restore`'s `whole`): a session's start reads no message behind the cut. What a rebuild
  // reads of the branch is the reducers' view of it (`TranscriptBranchView`), so a session resumed
  // from its newest compaction rebuilds without its older entries; only a page and the arm's
  // `whole` read the whole branch, and each waits for those entries first.
  const restoreAgentStream = (
    session: string,
    context: SessionContext,
    { kind, position, view, handled, origins }: AgentStreamRebuild
  ): void => {
    const manager = context.sessionManager;
    const replace = kind !== "initial";
    const ring = agentStreamOf(session);
    const subject = agentStreamFramesSubject(session);
    if (replace) {
      ring.resetConversation();
      ring.replaceConversation(subject, undefined, undefined, false);
    }
    const userOrigins = agentStreamUserOrigins.get(ring);
    userOrigins?.restore(origins, context.mode === "tui" && legionManaged(session));
    const dispatchIdOf = (message: unknown) => recordedDispatchTurn(handled, message);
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
        conversationId = view.branchId ?? view.resetId ?? `session:${session}`;
      }
      ring.setConversation(subject, conversationId, replace);
      const { hasEarlier } = view;
      // The branch the session is on now, from its last `/clear`, which pages read: through
      // `current` alone, and only while it is the manager of the open session, with the Dispatch
      // messages its turns delivered and what the journal records of them. One that holds only
      // the entries from its newest compaction on throws the host's fence for it.
      const readActive = (
        current: SessionContext["sessionManager"]
      ): AgentStreamPageRead | undefined => {
        if (!sessionOpen(session) || activeSessionContext?.sessionManager !== current) {
          return undefined;
        }
        const active = current.getBranch?.();
        if (active === undefined) return undefined;
        const shown = active.slice(transcriptHistoryStart(active));
        return {
          active,
          shown,
          handled: handledLiveMessages(current, shown),
          origins: turnOriginsOf(current, shown),
        };
      };
      const historyRead = (
        read: AgentStreamPageRead | undefined
      ): AgentStreamHistoryRead<unknown> | undefined => {
        if (read === undefined) return undefined;
        userOrigins?.learn(read.origins);
        const dispatchMessageIdOf = (message: unknown) =>
          recordedDispatchTurn(read.handled, message);
        return {
          messages: projectStreamBranch(
            ring,
            read.active,
            read.shown,
            context,
            session,
            dispatchMessageIdOf
          ),
          dispatchMessageIdOf,
          withMessageBodies: (use) => use(async (message) => message),
        };
      };
      if (hasEarlier) {
        // Synchronous, so it answers that it cannot read a branch whose older entries are not
        // loaded; a viewer's watch or replay waits for them before it arms
        // (`readAgentStreamBranch`).
        whole = () => {
          const current = activeSessionContext?.sessionManager;
          if (current === undefined || current.isHistoryLoaded?.() === false) return undefined;
          return historyRead(readActive(current))?.messages;
        };
      }
      ring.attachHistory(
        session,
        {
          // A page the viewer asked for: the manager it reads from loads its older entries first
          // (`readHistory`), and the read after that load is again only that manager's.
          read: () => {
            const current = activeSessionContext?.sessionManager;
            if (current === undefined) return undefined;
            const read = readHistory(
              current,
              () => readActive(current),
              "pi-envoy agent stream history page"
            );
            return read instanceof Promise ? read.then(historyRead) : historyRead(read);
          },
        },
        () => hasEarlier
      );
    }
    restoredAgentStreams.set(session, position);
    if (typeof view.leaf === "string") agentStreamTip.set(ring, view.leaf);
    else agentStreamTip.delete(ring);
    ring.restore(
      projectStreamBranch(
        ring,
        transcriptViewBranch(view),
        view.live,
        context,
        session,
        dispatchIdOf
      ),
      dispatchIdOf,
      whole
    );
    if (replace) ring.publishReplacement(subject);
  };

  // The whole branch a viewer's arm orders a partly restored ring against (`restore`'s `whole`),
  // which a manager that holds only the entries from its newest compaction on cannot hand over
  // yet: the read throws the fence, as a reducer's read past its stored state does, so its caller
  // loads the older entries before it arms or rebuilds anything.
  const requireWholeBranch = (manager: SessionContext["sessionManager"]): void => {
    if (manager.isHistoryLoaded?.() === false) {
      throw historyFence(
        "read pi-envoy agent stream order (the whole branch a viewer's arm reads)",
        false
      );
    }
  };

  // What a branch refresh reads before it changes anything, through the session's reducers: the
  // move the host made since the position the session's ring observed (`transcriptBranchDecision`
  // over `SESSION_REDUCERS.live`'s branch view, which reads no message body), and for a rebuild
  // the Dispatch messages its live entries delivered (`SESSION_REDUCERS.handled`) and what the
  // journal records of its live user turns (`SESSION_REDUCERS.origins`); `known` is what the
  // session's restore already read. A read that needs the session's older entries throws the
  // fence before any effect, so `readHistory` loads them and reads again. A viewer's watch or
  // replay (`"arm"`), and a rebuild of a ring a viewer watches, also need the whole branch the arm
  // orders the ring against, so they wait for those entries too.
  const readAgentStreamBranch = (
    session: string,
    manager: SessionContext["sessionManager"],
    known?: {
      readonly view: TranscriptBranchView;
      readonly handled: ReadonlySet<string>;
      readonly origins: TurnOrigins;
    },
    cause?: AgentStreamBranchRefreshCause
  ): AgentStreamBranchRead | undefined => {
    if (session === "") return undefined;
    const previous = restoredAgentStreams.get(session);
    if (known === undefined && (previous === undefined || manager.getBranch === undefined)) {
      return undefined;
    }
    const decision = transcriptBranchDecision(
      manager,
      previous,
      () => known?.view ?? readReducer(manager, SESSION_REDUCERS.live, undefined).branch,
      cause === "navigation"
    );
    const ring = agentStreams.get(session);
    const leaf = previous?.leaf;
    if (decision === undefined || decision.kind === "continued") {
      if (cause === "arm" && ring?.ordersOnArm === true) requireWholeBranch(manager);
      return { previous, leaf, decision };
    }
    if ((cause === "arm" || ring?.watched === true) && decision.view.hasEarlier) {
      requireWholeBranch(manager);
    }
    const handled = known?.handled ?? handledLiveMessages(manager, decision.view.live);
    const origins = known?.origins ?? turnOriginsOf(manager, decision.view.live);
    return { previous, leaf, decision: { ...decision, handled, origins } };
  };

  // Acts on a branch read: a continuation moves the observed leaf, a rebuild refills the ring.
  const applyAgentStreamBranch = (
    session: string,
    context: SessionContext,
    read: AgentStreamBranchRead | undefined
  ): void => {
    if (read === undefined) return;
    const { decision, previous } = read;
    if (decision === undefined) return;
    if (decision.kind === "continued") {
      if (previous !== undefined) previous.leaf = decision.leaf;
      return;
    }
    restoreAgentStream(session, context, decision);
  };

  // Reads the branch move and acts on it, in one turn where the read needs no wait. Every read runs
  // only while the session is still the one open on this manager, which the host moves to another
  // session at any await: a refresh queued behind another's wait, and the read again after its own
  // wait, read and change nothing once the host has moved. One that waited for the session's older
  // entries acts only while that still holds and its ring still observes the position the read
  // saw; a change meanwhile has it read again.
  const refreshAgentStreamBranchNow = (
    session: string,
    context: SessionContext,
    cause?: AgentStreamBranchRefreshCause
  ): void | Promise<void> => {
    const manager = context.sessionManager;
    const read = readHistory(
      manager,
      () =>
        !shuttingDown && sessionOpen(session) && manager.getSessionId() === session
          ? readAgentStreamBranch(session, manager, undefined, cause)
          : undefined,
      "pi-envoy agent stream branch"
    );
    if (!(read instanceof Promise)) {
      applyAgentStreamBranch(session, context, read);
      return;
    }
    return read.then((loaded) => {
      if (shuttingDown || !sessionOpen(session) || manager.getSessionId() !== session) return;
      const current = restoredAgentStreams.get(session);
      if (current !== loaded?.previous || current?.leaf !== loaded?.leaf) {
        return refreshAgentStreamBranchNow(session, context, cause);
      }
      applyAgentStreamBranch(session, context, loaded);
    });
  };

  // Branch refreshes apply in the order the host's events and the viewer's controls asked for
  // them: one that waits for the session's older entries holds the ones after it, so none
  // classifies against a position an earlier one has yet to move, and no move appends its marker
  // or resets the ring twice. Cause `"navigation"` classifies a tree navigation
  // (`transcriptBranchDecision`); `"arm"` is a viewer's watch or replay, which arms the ring
  // once this settles.
  let agentStreamBranchWait: Promise<void> | undefined;
  const refreshAgentStreamBranch = (
    session: string,
    context: SessionContext,
    cause?: AgentStreamBranchRefreshCause
  ): void | Promise<void> => {
    const refresh = () => refreshAgentStreamBranchNow(session, context, cause);
    const waiting = agentStreamBranchWait;
    const refreshed = waiting === undefined ? refresh() : waiting.then(refresh, refresh);
    if (!(refreshed instanceof Promise)) return;
    const tracked = refreshed.finally(() => {
      if (agentStreamBranchWait === tracked) agentStreamBranchWait = undefined;
    });
    agentStreamBranchWait = tracked;
    return tracked;
  };

  /** Read new records in journal order. A branch move or reset replaces the conversation;
   *  a linear compaction adds its summary without republishing the turns already shown. The
   *  records after the last one inspected are read back from the branch's leaf to it
   *  (`branchAfter`), so no older entry is read. A ring that inspected none yet reads the
   *  reducers' view of the branch, as a restore does; where that read needs the session's older
   *  entries, it runs again once they are loaded. */
  const recordStreamBranchEvents = (
    session: string,
    context: SessionContext,
    settled = false
  ): void => {
    const manager = context.sessionManager;
    if (sessionID === "" || session === "" || manager.getSessionId() !== session) return;
    // A live-view failure must not change the context the hook returns to the host.
    const warn = (error: unknown): void => {
      logger.warn("envoy: could not stream agent conversation events", {
        error: messageFor(error),
        sessionID: session,
      });
    };
    try {
      const stream = agentStreamOf(session);
      const previous = agentStreamTip.get(stream);
      if (previous !== undefined && previous === manager.getLeafId?.()) return;
      const subject = agentStreamFramesSubject(session);
      const managed = managedStreamSession(session, manager);
      const daemonRpc = managed && context.mode === "rpc";
      let handled: ReadonlySet<string> | undefined;
      const dispatchIdOf = (read: readonly unknown[]) => (message: unknown) => {
        const live = matchStreamTurn(session, message, daemonRpc);
        const tag = messageTag(message);
        if (live !== undefined || tag === undefined || tag === CONTROLLER_START_TAG) return live;
        handled ??= handledLiveMessages(manager, read);
        return recordedDispatchTurn(handled, message);
      };
      if (previous === undefined) {
        const reading = readHistory(
          manager,
          () => {
            const view = readReducer(manager, SESSION_REDUCERS.live, undefined).branch;
            return {
              view,
              handled: handledLiveMessages(manager, view.live),
              origins: turnOriginsOf(manager, view.live),
            };
          },
          "pi-envoy agent stream records"
        );
        if (reading instanceof Promise) {
          void reading.then(() => recordStreamBranchEvents(session, context, settled)).catch(warn);
          return;
        }
        const { view, origins } = reading;
        handled = reading.handled;
        agentStreamUserOrigins.get(stream)?.restore(origins, managed && context.mode === "tui");
        const end = runtimeTranscriptOrder(view.live, 0, settled)?.end ?? view.live.length;
        const live = view.live.slice(0, end);
        const identify = dispatchIdOf(live);
        const messages = projectStreamBranch(
          stream,
          transcriptViewBranch({ ...view, live }),
          live,
          context,
          session,
          identify
        );
        for (const message of messages) {
          stream.record(subject, message, false, identify(message), "journal");
        }
        const inspected =
          end === view.live.length ? (view.leaf ?? undefined) : transcriptEntryId(live.at(-1));
        if (inspected === undefined) agentStreamTip.delete(stream);
        else agentStreamTip.set(stream, inspected);
        return;
      }
      const fresh = branchAfter(manager, previous);
      if (
        fresh === undefined ||
        fresh.some(
          (entry) =>
            entry !== null &&
            typeof entry === "object" &&
            "type" in entry &&
            entry.type === "reset_boundary"
        )
      ) {
        const refreshed = refreshAgentStreamBranch(session, context);
        if (refreshed instanceof Promise) refreshed.catch(warn);
        return;
      }
      if (fresh.length === 0) return;
      const order = runtimeTranscriptOrder(fresh, 0, settled);
      const end = order?.end ?? fresh.length;
      const identify = dispatchIdOf(fresh);
      for (let index = 0; index < end; index += 1) {
        const entry = order === undefined ? fresh[index] : order.entries[index];
        const turn = journalUserTurn(entry);
        const dispatch = turn === undefined ? undefined : identify(turn);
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
          turn === undefined ? identify(message) : dispatch,
          "journal"
        );
      }
      const inspected = end === 0 ? previous : transcriptEntryId(fresh[end - 1]);
      if (inspected === undefined) agentStreamTip.delete(stream);
      else agentStreamTip.set(stream, inspected);
    } catch (error) {
      warn(error);
    }
  };

  // The session listener runs before detached extension delivery, while this event still belongs
  // to the branch that admitted it. A later message can already be in the journal by the time
  // Envoy's extension callback runs. Earlier message ends can still be on the host's commit queue.
  let runtimeSession: LiveAgentSession | undefined;
  let unsubscribeRuntime: (() => void) | undefined;
  const bindStreamRuntimeContext = (context: SessionContext): void => {
    const live = liveAgentSession(context.sessionManager.getSessionId());
    if (live === runtimeSession) return;
    unsubscribeRuntime?.();
    unsubscribeRuntime = undefined;
    runtimeSession = live;
    if (live === undefined || !("subscribe" in live) || typeof live.subscribe !== "function") {
      return;
    }
    let prior: { session: string; leaf: string | undefined; message: unknown } | undefined;
    unsubscribeRuntime = (live as LiveAgentSession & NativeSessionEvents).subscribe((event) => {
      if (event.type !== "message_end" || shuttingDown) return;
      const current = activeSessionContext ?? context;
      const manager = current.sessionManager;
      const session = live.sessionManager.getSessionId();
      if (session === "" || session !== manager.getSessionId()) return;
      const note = nativeRuntimeContext(event.message);
      if (note === undefined) {
        prior = { session, leaf: manager.getLeafId?.() ?? undefined, message: event.message };
        return;
      }
      try {
        let after: string | undefined;
        if (prior?.session === session) {
          const preceding = nativeMessageFingerprint(prior.message);
          if (preceding !== undefined) {
            // Whether the preceding message is written yet, read back from the leaf no further
            // than the leaf its end saw (`branchNewestFirst`).
            const boundary = prior.leaf;
            let reached = boundary === undefined;
            let written = false;
            for (const entry of branchNewestFirst(manager)) {
              if (journalMessageFingerprint(entry) === preceding) {
                written = true;
                break;
              }
              if (boundary !== undefined && transcriptEntryId(entry) === boundary) {
                reached = true;
                break;
              }
            }
            if (reached && !written) after = preceding;
          }
        }
        pi.appendEntry(RUNTIME_CONTEXT_ENTRY, after === undefined ? note : { ...note, after });
      } catch (error) {
        logger.warn("envoy: could not record a runtime context event", {
          error: messageFor(error),
          sessionID: session,
        });
      }
    });
  };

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

  // The control subscription this session currently holds, and the id it was opened for.
  let agentStreamControl: InboundSubscription | undefined;
  let agentStreamControlSession = "";
  let agentStreamCommandsRefreshedOnWatchAt = -Infinity;
  // When this session last put its context usage on the wire, which bounds how often it sends
  // one, the number of the interval that publish opened, and the reading a turn's last message is
  // owed, waiting for that interval to be up (`refreshAgentStreamContext`).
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
  let agentStreamViewerAttached = false;

  // The slash commands a viewer can send this session, in its terminal picker's order
  // (`#rebuildSlashCommandAutocomplete` in the host's `modes/interactive-mode.ts`): the host's
  // built-ins, each marked when only the terminal runs it; its extension, custom and skill commands
  // (`pi.getCommands`); then the file commands and prompt templates the live session expands in
  // `prompt()`, read from the host's own `AgentSession` (`slashCommands`, `promptTemplates`); a
  // host that lists no live session under this id (`liveAgentSession`) lists none of the two.
  // The host runs a built-in by its name or any alias before anything else, so those names
  // are reserved first; a name repeated among the rest runs its first source, and the publisher
  // keeps the first. Only a host that can run typed input from an extension offers any; one that
  // cannot sends no list, and its viewer offers no completion.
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

  // The model and thinking level a viewer's header shows (`liveSessionSettings`). The host fires no
  // event when either is set (`/model`, `/effort`, its terminal's selector), so they are re-read on
  // every control message, on each turn's start, on a retry's fallback to another model, and after
  // a person's typed input runs. The reads are in-memory getters and the publisher sends only a
  // change, so nothing throttles them. A getter that throws must not suppress the replay answer, a
  // turn or a typed input's reply, so it is logged and the last frame stands.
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

  // How often one session may put its context usage on the wire. The figures move with every
  // message of a turn, and a viewer draws a ring from them, so a second or two of lag costs
  // nothing while a frame per message of a storm would be noise.
  const CONTEXT_FRAME_INTERVAL_MS =
    Number(process.env.ENVOY_CONTEXT_FRAME_INTERVAL_MS ?? "") || 2_000;
  // The context window's filling, as a viewer's ring shows it. The host fires no event
  // for it either, so it is re-read after each message of a turn, at each turn's start and after a
  // compaction, and put on the wire at most once per interval. The read is an in-memory getter
  // over the session's own breakdown; a host too old to have it (`getContextUsage`, read behind
  // the same guard the host's own callers use) publishes nothing. A getter that throws must not
  // fail the handler it runs under, so it is logged and the last frame stands.
  //
  // The interval holds the frame back, never the read: a reading a turn's last message is owed -
  // a short reply, a quick tool round - is taken here and published when the interval is up, so
  // the ring follows the turn rather than holding the figure before its last message for as long
  // as the session then stays idle.
  //
  // Each frame carries the session's own record of when it read and published: the number of the
  // interval it went out in (`interval`), when it went out under that number (`at`), and when its
  // reading was taken (`readAt`), which a reader checks the frames' order against without a clock
  // of its own. A frame that goes out at once is numbered on from the interval the last publish
  // opened by every whole interval since, so an interval that sent nothing is a number no frame
  // carries; the held reading goes out at the moment its interval is up, which its timer is armed
  // for, so it is the next interval's whatever the timer's own lateness. The next interval opens
  // when the frame went out (`sentAt`): at `at` for a frame that went out at once, and when the
  // timer ran for a held one, never before its interval was up. The count runs on across the
  // sessions this process serves, as the stream's `seq` does.
  const publishAgentStreamContext = (
    session: string,
    usage: ContextUsage | undefined,
    readAt: number,
    at: number,
    sentAt: number
  ): void => {
    // Infinite before this process's first publish, and after the session it served was left.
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
    const context = activeSessionContext;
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
    // The end of the interval the last publish opened.
    const dueAt = agentStreamContextRefreshedAt + CONTEXT_FRAME_INTERVAL_MS;
    if (now >= dueAt) {
      // A trailing frame still owed is due by now and holds the older reading: it is dropped
      // before this one goes out, or its callback would publish after this frame and leave a
      // session that then stays idle showing the earlier figure.
      clearTimeout(agentStreamContextTrailing);
      agentStreamContextTrailing = undefined;
      agentStreamContextHeld = undefined;
      publishAgentStreamContext(session, usage, now, now, now);
      return;
    }
    // Held rather than dropped, and the newest reading is the one that goes out.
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
    // A frame nobody is waiting on must not hold this process open at its end.
    agentStreamContextTrailing.unref?.();
  };

  // Drops the held reading and the frame it was owed: the session it was read from is no longer
  // the one this publisher serves, so its figures are no longer the ones a viewer would draw.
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
    const context = activeSessionContext;
    const ring = agentStreams.get(session);
    const branch = restoredAgentStreams.get(session);
    if (
      context?.sessionManager.getBranch === undefined ||
      ring === undefined ||
      branch === undefined
    ) {
      return;
    }
    const manager = context.sessionManager;
    const current = (): boolean => {
      if (
        shuttingDown ||
        agentStreamControl !== subscription ||
        agentStreamControlSession !== session ||
        connection !== transport ||
        transport.isClosed() ||
        activeSessionContext !== context ||
        !sessionOpen(session) ||
        agentStreams.get(session) !== ring ||
        restoredAgentStreams.get(session) !== branch ||
        !ring.watched
      ) {
        return false;
      }
      // `/clear` and tree navigation can move the leaf without changing the session id.
      // Check the attached branch without rebuilding it; watch/replay observes the move.
      const decision = transcriptBranchDecision(
        manager,
        branch,
        () => readReducer(manager, SESSION_REDUCERS.live, undefined).branch
      );
      return decision === undefined || decision.kind === "continued";
    };
    // A check whose view needs the session's older entries waits for them (`readHistory`) and is
    // made again once they are loaded, so the page is read, and published, in the same turn as a
    // check that passed.
    const checking = readHistory(manager, current, "pi-envoy agent stream history");
    if (!(checking instanceof Promise ? (await checking) && current() : checking)) return;
    const answer = await ring.history(session, before);
    if (answer === undefined) return;
    const checked = readHistory(manager, current, "pi-envoy agent stream history");
    if (!(checked instanceof Promise ? (await checked) && current() : checked)) return;
    transport.publish(reply, codec.encode(JSON.stringify(answer)));
  };

  let agentStreamTurn: AgentStreamTurn | undefined;

  const publishAgentStreamTurn = (session: string, turnId?: string): void => {
    if (shuttingDown || session === "" || connection?.liveView === false) return;
    try {
      agentStreamOf(session).setTurn(agentStreamFramesSubject(session), {
        ...(turnId === undefined
          ? { running: false as const }
          : { running: true as const, turnId }),
        ...(typeof activeSessionContext?.abort === "function"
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
    while (stop.replies[0] !== undefined && stopReplyCutoff(stop, stop.replies[0]) <= now) {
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
      Math.max(0, Math.ceil(stopReplyCutoff(stop, next) - performance.now()))
    );
  };

  const settleAgentStreamTurn = (): void => {
    const turn = agentStreamTurn;
    if (turn === undefined) return;
    if (turn.stop !== undefined && turn.stop.phase !== "waiting") {
      turn.stop.phase = "ended";
      return;
    }
    agentStreamTurn = undefined;
    if (turn.stop?.timer !== undefined) clearTimeout(turn.stop.timer);
    if (shuttingDown) return;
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

  // Host removal and cancellation happen before abort, with no durable disposition yet.
  // A withdrawal failure must never prevent the caller from making the actual abort call.
  const withdrawForStop = (
    context: SessionContext | undefined,
    turn: AgentStreamTurn
  ): Map<string, PendingDispatchInput | undefined> => {
    const removed = new Map<string, PendingDispatchInput | undefined>();
    try {
      if (typeof context?.withdrawQueued !== "function") return removed;
      const owner = relay?.sessionID === turn.session ? relay : undefined;
      const typed = unwritten.typedTurns(turn.session);
      const inputs = [...(owner?.pendingInputs ?? [])].filter(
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
        owner?.waitingHandoffs.delete(held);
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
          const owner = relay?.sessionID === turn.session ? relay : undefined;
          const key = handledAttemptKey(messageID, input.address.attempt);
          const command = owner?.pendingCommands.get(key);
          if (command !== undefined) {
            owner?.pendingCommands.delete(key);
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
    const context = activeSessionContext;
    if (agentStreamTurn?.session === session && context?.isIdle?.() === true) {
      settleAgentStreamTurn();
    }
    const turn = agentStreamTurn;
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
      expiresAt: performance.now() + AGENT_STREAM_INTERRUPT_ANSWER_MS,
    });
    if (abortCalled) {
      timeAgentStreamInterrupts(turn, stop);
      return;
    }
    const withdrawal = withdrawForStop(context, turn);
    stop.withdrawn.push(...withdrawal.keys());
    // Armed once the answer's withdrawals are known, so the timer reads the cutoff it expires at.
    timeAgentStreamInterrupts(turn, stop);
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

  // A viewer's watch or replay once the ring observes the branch the host is on: the settings and
  // commands it shows, the replay answer, and the arm. `firstWatch` is whether it is the first
  // this control subscription answers.
  const answerAgentStreamControl = (
    session: string,
    transport: SessionInbound,
    type: AgentStreamControlMessage["type"],
    reply: string | undefined,
    firstWatch: boolean
  ): void => {
    refreshAgentStreamSettings(session);
    const attached = agentStreamViewerAttached;
    if (
      type === "replay" ||
      !attached ||
      Date.now() - agentStreamCommandsRefreshedOnWatchAt >= AGENT_STREAM_WATCH_INTERVAL_MS
    ) {
      // A list is optional. A host getter or a third-party command with an invalid description
      // must not suppress the replay answer or leave this viewer unarmed.
      try {
        refreshAgentStreamCommands(session);
      } catch (error) {
        logger.warn("envoy: could not refresh agent stream commands", {
          error: messageFor(error),
          sessionID: session,
        });
      }
      if (type === "watch" && attached) {
        agentStreamCommandsRefreshedOnWatchAt = Date.now();
      }
    }
    // The answer is taken before this message arms anything, so a bare replay request
    // from a client that never attached a viewer gets an empty history, not the ring. It is
    // this session's own ring, which holds this session's turns alone.
    const ring = agentStreamOf(session);
    if (activeSessionContext !== undefined) {
      recordStreamBranchEvents(session, activeSessionContext);
    }
    const answer =
      type === "replay" && reply !== undefined ? JSON.stringify(ring.replay(session)) : undefined;
    // Arming a previously unwatched session sends its current state and can ask the view
    // to replay turns written before streaming resumed.
    const arming = !ring.watched;
    ring.noteViewer();
    agentStreamViewerAttached = true;
    const subject = agentStreamFramesSubject(session);
    if (arming) ring.publishState(subject);
    if (arming || firstWatch) ring.publishReplacement(subject);
    if (answer === undefined || reply === undefined) return;
    transport.publish(reply, codec.encode(answer));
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
    // The watch or replay whose answer waits for the session's older entries, if any: the ones
    // after it are answered behind it, in the order they came.
    let answering: Promise<void> | undefined;
    try {
      for await (const message of subscription) {
        // Everything a control message can do runs inside this guard. Any client on the bus can
        // publish here, and an unhandled throw ends the `for await` — nats.js unsubscribes, and
        // the session goes deaf to watch and replay until the resubscribe delay below. A `null`
        // payload parses cleanly and then throws on `.type`; a reply over the server's
        // max_payload throws out of the publish.
        try {
          const parsed: unknown = JSON.parse(codec.decode(message.data));
          if (typeof parsed !== "object" || parsed === null) continue;
          const interrupt = parseAgentStreamInterrupt(parsed);
          if (interrupt !== null) {
            // The host can already be on another session even if this subscription has
            // not yet closed. Never let its queued request abort the new conversation.
            if (
              !shuttingDown &&
              agentStreamControl === subscription &&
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
              // Transcript reads may wait for disk; do not hold the control pump while they run.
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
          // A message already queued when the control subject moved belongs to a session whose
          // ring was dropped: answered, it would make that ring again and arm it.
          if (agentStreamControlSession !== session) continue;
          // The ring first observes the branch the host is on. Where that read, or the arm's
          // read of the whole branch, waits for the session's older entries, the request is
          // answered once they are loaded, while this subscription still serves the session and,
          // where its refresh waited, the session is still the one open here: a refresh the host's
          // move cancelled leaves nothing of that session's to answer. The pump goes on meanwhile,
          // so a Stop is never held behind that load.
          const reply = message.reply;
          const refreshed =
            activeSessionContext !== undefined && sessionOpen(session)
              ? refreshAgentStreamBranch(session, activeSessionContext, "arm")
              : undefined;
          const answer = () => {
            answerAgentStreamControl(session, transport, request.type, reply, firstWatch);
            firstWatch = false;
          };
          if (answering === undefined && !(refreshed instanceof Promise)) {
            answer();
            continue;
          }
          const answered = Promise.all([answering, refreshed])
            .then(() => {
              if (
                shuttingDown ||
                agentStreamControl !== subscription ||
                agentStreamControlSession !== session ||
                (refreshed instanceof Promise && !sessionOpen(session))
              ) {
                return;
              }
              answer();
            })
            .catch(warn);
          answering = answered;
          void answered.then(() => {
            if (answering === answered) answering = undefined;
          });
        } catch (error) {
          warn(error);
        }
      }
    } catch {
      // A dead iterator is a dropped connection, handled by the resubscribe below.
    }
    if (agentStreamControl === subscription) agentStreamControl = undefined;
    if (shuttingDown || agentStreamControlSession !== session) return;
    setTimeout(() => {
      if (shuttingDown || agentStreamControlSession !== session) return;
      void watchAgentStream(session).catch(() => undefined);
    }, RESUBSCRIBE_DELAY_MS);
  };

  const watchAgentStream = async (
    session: string,
    connect: () => Promise<SessionInbound> = ensureConnection
  ): Promise<void> => {
    // The listener's relay socket carries no agent stream: it refuses the control subject
    // (`subject_not_granted`), and the frames would reach no viewer. A session whose inbound is
    // the socket opens no live view, which its start notice says (`sessionSettings`). The pass opens
    // the relay subject first, so the connection is held here.
    if (connection?.liveView === false) return;
    if (agentStreamControlSession === session && agentStreamControl !== undefined) return;
    agentStreamControl?.unsubscribe();
    agentStreamControl = undefined;
    // A different session under the same extension instance is a different conversation: its
    // ring is its own, and of the sessions this process served before only a ring a viewer still
    // watches is kept, so a viewer opening the new id is served the new conversation alone.
    if (agentStreamControlSession !== session) {
      pruneAgentStreams(session);
      agentStreamViewerAttached = false;
      agentStreamCommandsRefreshedOnWatchAt = -Infinity;
      forgetAgentStreamContext();
    }
    agentStreamControlSession = session;
    // A queued task connects through its handle: an acquisition its task outran refuses there,
    // and the task ends, so a newer pass's control subscription is never overwritten behind its
    // back.
    const connected = await connect();
    // Another open of this subject - the pass's, or the pump's own resubscribe - may have landed
    // while this one dialed, or the host may have moved to another session: either way this
    // open takes nothing, so one subscription answers each viewer.
    if (agentStreamControlSession !== session || agentStreamControl !== undefined) return;
    const subscription = connected.subscribe(agentStreamControlSubject(session));
    agentStreamControl = subscription;
    void pumpAgentStreamControl(subscription, session, connected);
    // A viewer's first ping is published as soon as the registration names this session, and one
    // sent before the server took this SUB would be dropped, leaving the viewer to retry. A round
    // trip this connection can still answer later does not fail the open, so only a connection
    // closed for good gets past the confirmation, and then this subject goes with it: this
    // function returns at once while `agentStreamControl` names the session, so clearing the field
    // is what lets the next pass - or `pumpAgentStreamControl`'s own end path, one resubscribe
    // delay later - open it again.
    try {
      await confirmSubscribed(connected, `the agent stream control subscription for ${session}`);
    } catch (error) {
      if (agentStreamControl === subscription) agentStreamControl = undefined;
      subscription.unsubscribe();
      throw error;
    }
  };

  /** One of this session's messages, on its way to whoever has the session open, tagged with the
   *  Dispatch message a user message delivered when it matches a person's turn this extension sent
   *  in. Only the top-level instance publishes: a `task` subagent's instance never learns a session
   *  id, and its work reaches the viewer as the parent's tool call anyway. `host` is the session
   *  the host records the message under, read from the event's own context: this instance's
   *  `sessionID` trails a move with no event (a rollback) until the next pass, and a message kept
   *  under it would be replayed to a viewer of a session it is not part of. */
  const recordAgentStreamMessage = (
    message: unknown,
    streaming: boolean,
    host: string,
    context: SessionContext,
    source?: "update"
  ): boolean => {
    if (sessionID === "" || host === "") return false;
    const userTurn = nativeUserTurn(message) ? message : undefined;
    const ordinary = ordinaryStreamMessage(message);
    if (!ordinary && userTurn === undefined) {
      // Retain the Send match for custom notifications whose journal entry has the typed shape.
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
      managedStreamSession(host, context.sessionManager);
    const dispatch = matchStreamTurn(host, message, daemonRpc);
    if (userTurn !== undefined) {
      let origin: UserTurnOrigin = "ordinary";
      if (dispatch !== undefined) origin = "dispatch";
      else if (controllerStart) origin = "legion-controller";
      else if (daemonRpc) origin = "legion-daemon";
      else if (context.mode === "tui") origin = "interactive";
      else if (context.mode === "rpc") origin = "rpc";
      // The ingress "input" event can be consumed or cancelled. Only emitted turns carry
      // a stamp that also reaches the journal. TUI and native RPC are different host modes.
      agentStreamUserOrigins.get(stream)?.observe(userTurn, origin);
    }
    // The host can add context after the context hook and before its first response snapshot.
    recordStreamBranchEvents(host, context);
    // Legion turns and typed skills have journal entry ids, not notification timestamp keys.
    if (ordinary && (dispatch !== undefined || (!controllerStart && !daemonRpc))) {
      stream.record(agentStreamFramesSubject(host), message, streaming, dispatch, source);
    }
    return true;
  };
  /** The session the host is on as an event reports it, else as this instance last saw it. */
  const eventSessionID = (context: SessionContext | undefined): string =>
    context?.sessionManager.getSessionId() ?? hostSessionID();

  pi.on("message_start", async (event, context) => {
    // A tagged message starts in the live session's transcript, so its pictures join that set.
    const shown = typedPictures.started(event.message);
    if (shown !== undefined) markPicturesShown(shownPictures(sessionID), shown);
    const session = eventSessionID(context);
    // The message joins the conversation of the branch it starts on, so a move it follows is
    // observed first, once any older entries that read needs are loaded.
    if (activeSessionContext !== undefined && sessionOpen(session)) {
      const refreshed = refreshAgentStreamBranch(session, activeSessionContext);
      if (refreshed instanceof Promise) await refreshed;
    }
    recordAgentStreamMessage(event.message, true, session, context);
  });
  pi.on("message_update", async (event, context) => {
    recordAgentStreamMessage(event.message, true, eventSessionID(context), context, "update");
  });

  // The host writes a message to the transcript as it ends it: a card or a person's turn handed to
  // it, idle or taken by a turn after it streamed, is shown from here on (`UnwrittenFrames`). A
  // card's write fixes when it reached this session in the order every request reads it too: the
  // delivery the session records for the card's event, else the time the session's entries give
  // the event (its ledger record, or the newest message time up to its first entry, which is the
  // older card's for a card a resumed process replays), else the time of this write
  // (`../src/card-age`). A card the host appended also arms the wake's check (`../src/card-wake`).
  pi.on("message_end", async (event, context) => {
    const { message } = event;
    if (!shuttingDown) cardWake.messageEnd(message, context);
    const host = eventSessionID(context);
    if (
      subagentID === host &&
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
    const userTurn = nativeUserTurn(message) ? message : undefined;
    const mayMatchDispatch =
      userTurn === undefined ||
      messageTag(message) !== undefined ||
      context.mode !== "rpc" ||
      !managedStreamSession(host, context.sessionManager);
    const recorded = recordAgentStreamMessage(message, false, host, context);
    // Unlike a typed turn or card, a sendUserMessage turn names no Dispatch message. Match it
    // at the actual write, independently of the delivery claim, which may already have settled
    // or have no identity. Earlier stream events only memoize this match; they prove no take.
    // A tagged controller start and an untagged daemon RPC prompt take no pending Send, even
    // one with the same words (`matchStreamTurn`).
    const dispatchMessage = matchStreamTurn(host, message, !mayMatchDispatch);
    if (dispatchMessage !== undefined && messageTag(message) === undefined) {
      recordTake(host, dispatchMessage, message);
    }
    const stream = userTurn === undefined ? undefined : agentStreams.get(host);
    const origins = stream === undefined ? undefined : agentStreamUserOrigins.get(stream);
    if (origins !== undefined && userTurn !== undefined) {
      const write = (data: UserTurnOriginRecord) => writeUserTurnOrigin(context, host, data);
      // The committed entry may already exist when the detached notification arrives.
      // Bind it before yielding, including when a branch read already advanced the cursor.
      if (
        context.sessionManager.getSessionId() === host &&
        !origins.bindIfCommitted(userTurn, branchNewestFirst(context.sessionManager), write)
      ) {
        // Otherwise give the host's separate persistence tail a turn to commit the message.
        await setImmediate();
        if (context.sessionManager.getSessionId() === host) {
          recordStreamBranchEvents(host, context);
          origins.bindIfCommitted(userTurn, branchNewestFirst(context.sessionManager), write);
        }
      }
      origins.finish(userTurn);
    } else if (!recorded) {
      // Runtime notes were already saved by the synchronous listener, even if the host has not
      // finished committing the inputs around them. The cursor holds any unresolved placement.
      if (nativeRuntimeContext(message) !== undefined) recordStreamBranchEvents(host, context);
      // Let the host's queued writes settle, even for an idle batch with no next request.
      await setImmediate();
      recordStreamBranchEvents(host, context);
    }
    // Every message of a turn moves the context window's filling, and this is where the host has
    // finished one.
    refreshAgentStreamContext(host);
    const manager = context.sessionManager;
    const deliveredTo = manager.getSessionId();
    const events = cardAges.writtenEvents(message, deliveredTo);
    const reading = readCardTimes(manager, events, "pi-envoy card delivery");
    const times = reading instanceof Promise ? await reading : reading;
    if (manager.getSessionId() !== deliveredTo) return;
    cardAges.written(message, deliveredTo, times);
    if (mayMatchDispatch) await unwritten.written(message);
  });
  // The host asks whether any extension handles `session_before_compact`, which turns its
  // background compaction off, but never these two: handling them changes nothing it does. A
  // compaction is the one moment the figures fall rather than climb, so both refresh the ring.
  // The host fires `session_compact` once the compaction entry is on the branch, and the pictures
  // the compaction cut off are no longer in any request: the session's shown set becomes what its
  // new live context shows (`liveContext`), replaced rather than added to, so a later read or
  // delivery sends such a picture again. It is the set of the session that compacted, the id its
  // own tool calls carry, which a task subagent's instance knows too.
  pi.on("session_compact", async (_event, context) => {
    const session = eventSessionID(context);
    if (agentStreamTurn?.session === session && context.isIdle?.() === true) {
      settleAgentStreamTurn();
    }
    cardWake.noteIfIdle(context);
    recordStreamBranchEvents(session, context);
    refreshAgentStreamContext(session);
    // The pictures read the live bodies inside the read, so a fence on one loads the older entries
    // before the set changes. The host can move its manager to another session while that load
    // waits, so the read, when it runs, and the change of the set after it, are made only while
    // the manager is still on the session that compacted: the id the event named, which a task
    // subagent's instance reads from its own manager as the host's does.
    const manager = context.sessionManager;
    const reading = readHistory(
      manager,
      () =>
        manager.getSessionId() === session
          ? readReducer(manager, SESSION_REDUCERS.live, undefined).pictures
          : undefined,
      "pi-envoy pictures after compaction"
    );
    const pictures = reading instanceof Promise ? await reading : reading;
    if (pictures === undefined || manager.getSessionId() !== session) return;
    const shown = shownPictures(session);
    shown.clear();
    markPicturesShown(shown, pictures);
  });
  pi.on("auto_compaction_end", async (_event, context) => {
    refreshAgentStreamContext(eventSessionID(context));
  });

  // A turn runs on the model and level set when it starts, and a retry's fallback moves the session
  // onto another model: either can follow a change no event announced. A subagent's instance knows
  // no session id and publishes nothing. Each frame goes to the ring of the session the host is on,
  // which this instance's `sessionID` trails after a move with no event.
  pi.on("turn_start", async (_event, context) => {
    const host = eventSessionID(context);
    refreshAgentStreamSettings(host);
    refreshAgentStreamContext(host);
  });
  pi.on("retry_fallback_applied", async (_event, context) => {
    refreshAgentStreamSettings(eventSessionID(context));
  });

  // The host's own session id. Oh My Pi moves its one session manager before it dispatches the
  // session event that moves `sessionID`, so between the two only this names the session open.
  const hostSessionID = (): string =>
    activeSessionContext?.sessionManager.getSessionId() ?? sessionID;
  // Whether `id` is the session open here, for this instance and the host alike: a role move
  // decided for `id` acts only while it is.
  const sessionOpen = (id: string): boolean => sessionID === id && hostSessionID() === id;
  // What a role move that decided nothing tells the plugin or the model: the session it was
  // decided for stopped being the open one. A claim the listener granted all the same is held
  // here under that session, and the next pass carries it or hands it back; one that never
  // landed claimed nothing. Both the plugin bridge's claim and the tool say the same sentence.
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

  // A role claim the model or a plugin asks for once this session's stop has begun is refused.
  // The stop hands back every role this process holds and deletes
  // the session's record next, and a move whose claim was in flight when the stop began keeps
  // nothing of it. The plugin bridge's claim, its role-bound notice subscription and the tool say
  // the same sentence (`RoleClaimStoppingError`), which the Legion boot and the Legion controller
  // read as their session's stop.
  const refuseClaimWhileStopping = (role: string): void => {
    if (shuttingDown) throw new RoleClaimStoppingError(role);
  };

  // During the stop the live instance still owns in-flight claims; once it ends, an id-only
  // entry keeps the same refusal without retaining that state (`stoppedClaimBinding`).
  const refuseBridgeWhileStopping = (targetSessionID: string, role: string, call: string): void => {
    if (!shuttingDown) return;
    if (targetSessionID === hostSessionID()) throw new RoleClaimStoppingError(role);
    throw new Error(`Envoy has no active session for Legion ${call}: ${targetSessionID}`);
  };

  // The Envoy role a session pod's launch named (`ENVOY_SESSION_ROLE`) and the one session it named
  // it for (`ENVOY_SESSION_ROLE_SESSION`, the id the pod starts the agent with; the deployment
  // repository's sessions workload sets both once t-e-32 lands). That session claims the role
  // itself, under its own credential, which the listener holds to that very session, at every
  // pass that registers it (`settleRole`). No other session claims it, by any path: not a process
  // the agent starts in the pod, such as an `omp -p` review, which gets the same environment; not
  // an ACP host's other session; not an id a `/new`, a `/fork` or a tree branch mints, though a
  // fork's or a branch's transcript carries the named session's record of the claim. Each pass
  // compares the session open then. Read when the instance is created; nothing takes them out of
  // the environment.
  const sessionRole = goTrimSpace(process.env.ENVOY_SESSION_ROLE ?? "") || undefined;
  const sessionRoleSession = process.env.ENVOY_SESSION_ROLE_SESSION?.trim() || undefined;
  // The topics the deployment names for each role (`ENVOY_ROLE_TOPICS`), which the session holding
  // that role follows for as long as it holds it, however it took it: a launch's role, a Legion
  // claim, `envoy_role_set`. A pod's launch sets the variable, as it sets the role, so the session
  // that takes the role after a relaunch follows them again. Read when the instance is created; a
  // value it refuses is logged here and said at each session start, and no role follows any of it.
  const roleTopics = readRoleTopics(process.env[ROLE_TOPICS_VAR]);
  if (roleTopics.error !== undefined) logger.warn(`envoy: ${roleTopics.error}`);
  const roleTopicFollows = createRoleTopicFollows({ roleTopics, follow: followNew });
  // The launch's role is the named session's alone. Compare claim keys so both spellings of the
  // same role have the same restriction.
  const sessionRoleNotified = new Set<string>();
  const sessionRoleRefusal = (id: string, role: string): string | undefined => {
    if (
      sessionRole === undefined ||
      listenerRoleKey(role) !== listenerRoleKey(sessionRole) ||
      id === sessionRoleSession
    ) {
      return undefined;
    }
    const refusal = `envoy: ENVOY_SESSION_ROLE ${sessionRole} belongs to session ${sessionRoleSession ?? "none"}; this session ${id} claims nothing`;
    if (sessionRoleLoggedStore[SESSION_ROLE_LOGGED] === undefined) {
      sessionRoleLoggedStore[SESSION_ROLE_LOGGED] = true;
      logger.warn(refusal);
    }
    if (!sessionRoleNotified.has(id)) {
      sessionRoleNotified.add(id);
      notify(
        activeSessionContext,
        sessionRoleSession === undefined
          ? `envoy: role ${sessionRole} is the pod's, but the pod names no session for it, so no session claims it; messages to the role are not delivered here`
          : `envoy: role ${sessionRole} stays with the pod's session ${sessionRoleSession}; messages to the role are not delivered here. /resume ${sessionRoleSession} takes it back`,
        "warning"
      );
    }
    return refusal;
  };
  // A claim the model or a plugin asks for refuses the launch's role to a session the launch did
  // not name, before it calls the listener.
  const requireSessionRoleFor = (id: string, role: string): void => {
    const refusal = sessionRoleRefusal(id, role);
    if (refusal !== undefined) throw new Error(refusal);
  };

  // The registration and role state the two serial queues write, the queues themselves and this
  // extension instance's client instance id, all private to `../src/registration-state`. That
  // module builds the queues from the generic serial queue of `../src/task-queue`, which holds
  // each task's deadline timer. A queued task writes none of it by hand: `run` hands it a handle
  // whose every step — a state write, a listener request, a NATS connection, a subscribe —
  // refuses once that task was abandoned at its deadline or the session it acts for stopped being
  // the open one, and a role move's once this session's stop has begun (`shuttingDown`). The
  // first refusal latches. Nothing here re-checks a fence before a step.
  // `handle.check()` is left at the two places that are not steps: where a catch-all would
  // otherwise swallow the refusal, and before an action outside the handle (a replay trigger, a
  // throw this pass reports) that a refused task must not take.
  const registrationState = createRegistrationState({
    client: () => requireEnvoy().client,
    sessionOpen,
    stopping: () => shuttingDown,
    deadlineMs: passDeadlineMs,
    notify: (message, level) => notify(activeSessionContext, message, level),
    log: logger,
    appendRoleClaimEntry: ({ role, sessionID: claimedFor, clientInstanceID }) => {
      // The transcript is the one thing `omp --resume` guarantees, so it is the durable record
      // of the claim: the listener drops a role lane when it stops a dead session's interest
      // row past the 15-minute allowance after the row's last write, keeping its subscriptions,
      // and releases the role claim separately, one session TTL after heartbeats stop (a role
      // claim is not an interest: see `ReapRoleClaims` in packages/envoy/internal/store/reaper.go),
      // and this process's memory dies with it. A session that holds a role heartbeats from here
      // on, whichever claim took it. The record names the session the claim was made for and this
      // process, so a second process reading the same
      // transcript — a continuation that resumed a live session's id — tells its own records
      // from this one's. The launch's role, in either spelling, is claimed again at every pass, so
      // a claim of it that the newest record on the branch already names — that role, for that
      // session, by this process — writes nothing. A stopping session writes no record at all (the
      // write gate).
      if (shuttingDown) return;
      const newest =
        sessionRole !== undefined &&
        listenerRoleKey(role) === listenerRoleKey(sessionRole) &&
        activeSessionContext !== undefined
          ? readReducer(activeSessionContext.sessionManager, SESSION_REDUCERS.role, undefined)
          : undefined;
      const recorded =
        newest?.role === role &&
        newest.session_id === claimedFor &&
        newest.client_instance_id === clientInstanceID;
      if (!recorded) {
        pi.appendEntry(ROLE_CLAIM_ENTRY, {
          role,
          session_id: claimedFor,
          client_instance_id: clientInstanceID,
        });
      }
      if (activeSessionContext !== undefined) ensureHeartbeat(activeSessionContext);
    },
    dial: dialInbound,
    connect: ensureConnection,
    subscribeTopic: async (topic) => follow(topic),
    closeSubjects: (held, subjects) => {
      // Each closed subject exactly: `unfollow` would expand a closed `X.>` back to `X` as well,
      // and `X` can be the session's own subject, which the role's end leaves followed.
      for (const subject of subjects) dropFollow(subject);
      const id = held === "" ? sessionID : held;
      if (subjects.length === 0 || id === "") return;
      void inTopicTurns(
        expandSubscriptionTopics(subjects),
        async () => {
          const removed =
            id === sessionID
              ? subjects.filter((topic) => !parentTopicHeld(topic) && !childTopicHeld(topic))
              : subjects;
          if (removed.length === 0) return;
          // A base the session still follows leaves the row with a closed `X.>` (`takesFollowedBase`),
          // so the session registers again, which puts back every subject it follows, as
          // `envoy_unsubscribe` does. Each step warns in its own words.
          const keptBase = takesFollowedBase(removed) && id === sessionID;
          await active?.client
            .unsubscribe({
              sessionID: id,
              topics: removed,
              exactTopics: hasRelayedSubagentTopics && id === sessionID,
              shortRegistryKeys: shortRegistryKeysFor(id),
            })
            .then(
              () =>
                keptBase
                  ? registerSession().then(
                      () => undefined,
                      (error: unknown) =>
                        logger.warn(
                          "envoy: a followed subject was not registered again; the next heartbeat does it",
                          { sessionID: id, error: messageFor(error) }
                        )
                    )
                  : undefined,
              (error: unknown) =>
                logger.warn(
                  isBusUnanswered(error)
                    ? busUnansweredRemoval("a role's notice subjects or topics")
                    : "envoy: a role's notice subjects or topics were not taken out of the registry",
                  { topics: removed, sessionID: id, error: messageFor(error) }
                )
            );
        },
        sharedInterestTurns
      );
    },
    roleTopics: roleTopicFollows,
  });

  /**
   * The registrations on the wire, by the session each registers. A `DELETE /v1/sessions/<id>`
   * that overtakes one is undone when it lands: the listener writes the record again, and a
   * session this process no longer heartbeats reads as live for the whole live window and as
   * unresponsive for the gone horizon after it, so peers wait an hour on a pane that has gone.
   * Every deregistration waits its session's registration out first.
   */
  const registrationsInFlight = new Map<string, Promise<void>>();

  /** Records `registering` as the registration of `id` on the wire, for a deregistration of that
   *  session to wait out, and answers it unchanged. Every registration this process makes passes
   *  through here: a pass's, through its handle, and the one outside any queue. */
  const trackRegistration = <T>(id: string, registering: Promise<T>): Promise<T> => {
    if (id === "") return registering;
    const previous = registrationsInFlight.get(id);
    // Removals must wait for every registration already on the wire, not only the newest
    // one: an older registration can finish last and put a removed topic back.
    recordLatest(
      registrationsInFlight,
      id,
      previous === undefined ? registering : Promise.allSettled([previous, registering])
    );
    return registering;
  };

  /** Deregisters a session this process has stopped heartbeating — its own at shutdown, the one
   *  it left at a `/new`, a fork or a branch — once that session's registration has settled or
   *  `settleMs` have passed. The DELETE carries this client instance's id
   *  (`registrationState.deregister`), so it removes only a record this instance's registration
   *  wrote. Where the caller must be done by `endsAt` (a shutdown), the DELETE gets what is left
   *  until then: its credential waits on that less the request's reserve, so a broker credential
   *  still waiting on a trade leaves the DELETE time to go without it. */
  const deregisterSession = async (
    id: string,
    settleMs: number = REGISTRATION_SETTLE_MS,
    endsAt?: number
  ): Promise<void> => {
    if (id === "" || active === undefined) return;
    const registering = registrationsInFlight.get(id);
    if (registering !== undefined) {
      const waited = Promise.withResolvers<void>();
      const timer = setTimeout(waited.resolve, settleMs);
      try {
        await Promise.race([registering, waited.promise]);
      } finally {
        clearTimeout(timer);
      }
    }
    await registrationState.deregister(id, endsAt === undefined ? undefined : endsAt - Date.now());
  };

  // Said once per outage: the listener refused this session's registration or may not have
  // recorded it, or the session holds no relay subject. The session still runs, and the heartbeat
  // registers again every tick until one is accepted. The outage's kind (`InboundOutageKind`,
  // which says what each kind means for what reaches the session) picks the log line and the pane
  // note (`INBOUND_UNAVAILABLE_LINES`), and `inboundUnavailableNoticeText` words the notice for
  // every host. A first relay open still being tried at the start, or a run of bus-outage 503s,
  // is told only once `INBOUND_FIRST_OPEN_BOUND_MS` has passed. The log does not wait for the
  // start race: the first registration that found no relay subject is logged at once, at warn
  // (`held`). That line says only what the registration found, and why, and makes no claim about
  // what the session receives. The notice, its card, its pane note and the warning that the
  // session receives nothing wait for the bound.
  // An accepted registration after a told outage tells the session once, by the same path, worded
  // for the kind of the last outage it was told (`INBOUND_RESTORED_LINES`). A session whose stop
  // has begun is told neither (`stopping`): the stop closed the relay on purpose, and the record
  // is deleted next. This report is the one choke point of those notices, and each of its tells
  // goes through the tell gate as well.
  const inboundOutage = inboundUnavailable(
    (outage) => {
      const lines = INBOUND_UNAVAILABLE_LINES[outage.kind];
      logger.warn(lines.log(outage.why));
      notify(activeSessionContext, lines.pane(outage.why), "warning");
      sendNotice(inboundUnavailableNoticeText(outage));
    },
    {
      restored: ({ kind }) => {
        const lines = INBOUND_RESTORED_LINES[kind];
        logger.info(lines.log);
        notify(activeSessionContext, lines.pane, "info");
        sendNotice(inboundRestoredNoticeText(kind));
      },
      held: (relayMissing) => {
        logger.warn(
          `envoy: a registration found that this session holds no relay subject${relayMissing === undefined ? "" : `, because its relay subject could not be opened: ${relayMissing}`}`
        );
      },
      stopping: () => shuttingDown,
    }
  );

  // Where this session's pane sits in tmux, so Dispatch can draw the machine's layout from what
  // the sessions themselves report. The reading runs between registrations, never inside one: a
  // registration takes what the cache holds in the turn it is built (`sendRegistration`), so a
  // tmux server driving a wall of panes delays no registration and leaves none in flight behind
  // a slow call. The cache reads once a `tmuxPlaceCacheMs` — on a timer of its own between the
  // heartbeats, which are three lifetimes apart — rather than once a registration, so a shared
  // server is asked once a lifetime by each of its sessions and the place a registration carries
  // is a lifetime old rather than a heartbeat old. A session shutting down stops that timer and
  // stops the reading already away from writing anything (`createTmuxPlaceCache`).
  const tmuxPlaces = createTmuxPlaceCache({
    read: () => readTmuxPlace(process.env, defaultExec),
    lifetimeMs: () => active?.settings.tmuxPlaceCacheMs ?? DEFAULT_TMUX_PLACE_CACHE_MS,
    onFailure: (error) =>
      logger.debug("envoy: the tmux place reading failed", { error: messageFor(error) }),
  });

  // One registration, whichever path sends it: `registrationState.refreshRegistration` outside a
  // queue, a queued task's own fenced `handle.register` inside one. The sequence every host
  // shares is `registerWithRelay`: the topics the listener will store for this session, the
  // relay's delivery request, the outage told once, and the answer's consumer taken
  // (`takeDeliveryAnswer`).
  //
  // The listener delivers nothing to a self-subscribed session (its own consumer's relay does),
  // so the registered topics are what that consumer is filtered on, which `registrationTopics`
  // decides for every host: every subject the session follows, a role-bound one included, since
  // a notice lane reaches this session from its own consumer and from nowhere else,
  // but one the listener would not store for it. They are read afresh at every registration.
  // `relayMissing` is why the pass could not open the relay, which the refusal of a registration
  // with none, and so the outage notice, names. A registration sent outside a pass while the
  // session's relay subject is missing names why it went (`Relay.missing`) instead. `dropped`, where
  // given, takes every topic an edge listener refused in this registration, for a caller that names
  // them by what its own registration was answered rather than by what the session follows after.
  //
  // A stopping session registers nothing. Its stop closes the
  // relay on purpose and deletes the record next, so a registration that a queued pass or a timer
  // makes once the stop began has nothing to ask for. It is refused here, before
  // `registerWithRelay`, with the error that function throws for it (`RegistrationStoppingError`):
  // a pass reads it as a pass that decided nothing (`reconcileNow`), and every other caller that
  // reports it reports the truth. A registration already on the wire when the stop begins is not
  // sent again (`stopping`): a project refusal answered after that drops no topic, and the
  // session is not told of it. The pass that sent it ends once it settles, accepted or not, with
  // no role move (`reconcileNow`).
  const sendRegistrationNow = (
    send: (input: RegistrationInput) => Promise<SubscribeResult>,
    relayMissing?: string,
    dropped?: string[]
  ): Promise<SubscribeResult> => {
    if (shuttingDown) return Promise.reject(new RegistrationStoppingError());
    // Taken in the turn this call starts, with no await ahead of it, so the whole body is built
    // and posted without a tmux call in between: the session the deregistration at shutdown
    // waits out is the one that reaches the wire, and no registration can resume behind the
    // DELETE. The cache answers the last reading, none while it has had
    // none, and starts the reading the registration after this one carries.
    const place = tmuxPlaces.place();
    const registeringFor = sessionID;
    const asking =
      relay?.sessionID === registeringFor && relay.subscription !== undefined ? relay : undefined;
    const role = registrationState.heldRole();
    return registerWithRelay({
      relay: asking?.delivery,
      relayMissing:
        relayMissing ??
        (asking !== undefined
          ? undefined
          : relay?.sessionID === registeringFor && relay.missing !== undefined
            ? relay.missing
            : passFailure?.sessionID === registeringFor
              ? passFailure.text
              : undefined),
      ownAgentSubject: legacyAgentSubject(registeringFor),
      followed: registrationFollows,
      subagentTopics: () => directSubagents.keys(),
      roles: role === undefined ? [] : [role],
      outage: inboundOutage,
      send: (topics, delivery) =>
        send({
          sessionID: registeringFor,
          directory: sessionDirectory,
          topics,
          exactTopics: hasRelayedSubagentTopics,
          port: 0,
          // Read at every registration: the heartbeat re-registers, which picks up
          // titles assigned after session_start and later renames.
          title: activeSessionContext?.sessionManager.getSessionName?.() ?? "",
          // The Send/Aside shell branch runs only when the host exposes typed input.
          capabilities:
            REGISTRATION_CAPABILITIES[
              sideTurn(activeSessionContext) === undefined ? "withoutBtw" : "withBtw"
            ][pi.sendUserInput === undefined ? "modes" : "withShell"],
          driving: false,
          selfSubscribed: true,
          plugin: { name: packageName, version: packageVersion },
          delivery,
          ...(place === undefined ? {} : { place }),
        }),
      // A registration the listener refused, for any of the reasons `ErrorWireSchema.reason`
      // lists, leaves the session with no consumer at all: the session is told once, at once, and
      // the heartbeat asks again. A registration the bus-outage 503 answered (`isBusUnanswered`)
      // is not recorded for certain, but its consumer may still deliver. That failure is held
      // for the bound first (`INBOUND_FIRST_OPEN_BOUND_MS`): the session is told once only when
      // such a failure comes at or after the bound's end, and an accepted registration inside
      // the bound ends the hold with nothing said.
      answered: (result) => {
        if (asking !== undefined) takeDeliveryAnswer(registeringFor, asking, result);
      },
      // An edge listener refused these topics for the projects of the session's token: they stop
      // being followed, here and in the ledger, so no later registration carries them and a
      // restore does not follow them again, and the session is told which, once, in the places
      // it is told an outage, whichever path registered. Registrations are not serialized, so one
      // that carried a topic another already dropped tells nothing of it again. A session the
      // host has since left keeps its own.
      drop: (topics, reason) => {
        dropped?.push(...topics);
        if (sessionID !== registeringFor) return;
        const stillFollowed = topics.filter(dropFollow);
        for (const topic of topics) directSubagents.delete(legacyTwin(topic) ?? topic);
        for (const target of subagentTargets) {
          for (const topic of topics) target.topics.delete(topic);
        }
        // A role's topic the edge refused leaves the role's and is not followed again for it
        // until the role ends, so `envoy_role_set` no longer names it and no heartbeat sends it.
        roleTopicFollows.refuse(topics);
        if (stillFollowed.length === 0) return;
        ledgerFollowedChanged().catch((error: unknown) => {
          logger.warn(
            "envoy: the topics the listener refused stay in the ledger until it is written next",
            {
              error: messageFor(error),
            }
          );
        });
        notify(
          activeSessionContext,
          `envoy: the listener refused ${stillFollowed.join(", ")} for this session's projects (${reason}); the session no longer follows them`,
          "warning"
        );
        sendNotice(refusedTopicsNoticeText(stillFollowed, reason));
      },
      log: (line) => logger.warn(`envoy: ${line}`),
      stopping: () => shuttingDown,
    });
  };

  // A registration may open a topic during a child's outstanding removal, through the
  // model, the role bridge, or a reconcile pass. Post the registration after the removal
  // so the listener cannot apply the older removal after acknowledging the new interest.
  const sendRegistration = (
    send: (input: RegistrationInput) => Promise<SubscribeResult>,
    relayMissing?: string,
    dropped?: string[]
  ): Promise<SubscribeResult> => {
    const id = sessionID;
    const removing = childRemovalsOnWire.get(id);
    if (removing === undefined) return sendRegistrationNow(send, relayMissing, dropped);
    return removing.then(() => {
      if (shuttingDown || !sessionOpen(id)) throw new RegistrationStoppingError();
      return sendRegistrationNow(send, relayMissing, dropped);
    });
  };

  // Registers the session outside any queue, carrying this instance's client instance id: a
  // registration moves the session's `last_seen` at the listener even when its answer is lost, so
  // the module first takes back every hold this process abandoned under that session, and times
  // the answer on the one clock the heartbeat's stall test reads. It is recorded as on the wire
  // for its session, so a deregistration of that session waits it out.
  // `dropped` as `sendRegistration`'s.
  const registerSession = (dropped?: string[]) =>
    trackRegistration(
      sessionID,
      sendRegistration(registrationState.refreshRegistration, undefined, dropped)
    );

  // The session title the `dispatch` command reads from the session's `title` file. A shell
  // command takes the environment Oh My Pi captured at the last session event, and a session is
  // named after it starts (the host's automatic title, a Legion pane's), so the name goes
  // through a file, rewritten whenever it changed: at each registration heartbeat while Envoy is
  // on, and at each tool call of the main agent, whatever the tool. A title the host changes
  // reaches the file at the next of those two, and the file is stale until then. The memo is
  // what keeps an unchanged session from writing the file again at every one of them.
  let writtenTitle: { readonly sessionID: string; readonly title: string } | undefined;
  /** Writes the host's live session name to the title file of the session the environment names.
   *  That id is the `dispatch` command's own (`DISPATCH_SESSION_ID`), not the registration's
   *  `sessionID`, which can differ from it, so both writers share one memo and one file: the one
   *  that command reads. Nothing is written while that name is unset, and nothing is written for
   *  an empty title, which would take the session's name away rather than leave it standing
   *  (`readSessionTitle` answers `undefined` for a file holding one). It throws what
   *  `sessionDirectory` throws for a session id that is not one plain path segment, and what the
   *  write itself throws; the writers `dispatchTitleWriter` builds swallow that for both of its
   *  call sites, since a cosmetic title must fail neither a heartbeat nor a tool call. */
  const writeDispatchTitle = (context: SessionContext): void => {
    const id = process.env.DISPATCH_SESSION_ID;
    if (id === undefined || id === "") return;
    const title = context.sessionManager.getSessionName?.() ?? "";
    if (title === "") return;
    if (writtenTitle?.sessionID === id && writtenTitle.title === title) return;
    writeSessionTitle(dispatchSessionDirectory(process.env, id), title);
    writtenTitle = { sessionID: id, title };
  };

  /** Builds one call site's title writer: it writes the file and swallows a failed write, saying
   *  so once. The flag is the writer's own closure variable, as this module's other
   *  once-per-episode flags are (`heartbeatOutageNotified`, `stallNotified`), so its lifetime is
   *  the writer's: each site builds a writer of its own — the heartbeat's, which lives as long as
   *  that heartbeat, and the main agent's tool call's, which lives as long as the session — and a
   *  site cannot be handed another site's flag by mistake. So a session whose writes fail at both
   *  sites still says one line per site, and says it once, since a write that fails fails the same
   *  way at every tick and every call. */
  const dispatchTitleWriter = (): ((context: SessionContext) => void) => {
    // Never cleared: a write that cannot reach the session's state directory fails the same way
    // at every tick and every call, and one line says it.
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

  const ensureHeartbeat = (context: SessionContext): void => {
    if (heartbeatRegistered) return;
    // Never let a heartbeat tick reject unhandled: OMP treats unhandled
    // rejections as fatal (postmortem exitAfterFatal), so a registry blip
    // would kill a live session. Warn once per outage; registration
    // self-heals on the next successful tick.
    let heartbeatOutageNotified = false;
    // Said once per stall episode, by whichever symptom shows first: a tick that had to refresh
    // the registration itself because a pass was still running, or a pass abandoned at its
    // deadline. One episode, one notification and one stall log line; cleared when a pass next settles.
    let stallNotified = false;
    // Set only by a failed registration, never by a failed role check afterwards: the listener
    // answers "no holder" for a session whose registry entry lapsed, not for a role read that
    // failed, and only the former warrants a `"reregistered"` regain on the next healthy tick.
    // Cleared only once a whole pass — registration and role — has decided, so a recovery tick
    // whose role read errors, or whose pass the host overtook, still owes the regain.
    let registrationFailed = false;
    let healing = false;
    // Whether the one extra call a failed tick buys is already owed. Armed by a failed interval
    // tick, spent by the call it schedules, and cleared by any pass that settles.
    let retryArmed = false;
    // This heartbeat's own title writer, which says a failed write once (`dispatchTitleWriter`):
    // a write that cannot reach the session's state directory fails the same way at every tick.
    const writeHeartbeatTitle = dispatchTitleWriter();
    // The pane hears about a stall as it hears about a registry outage, and for the same reason:
    // the session is at risk of being reaped by the listener while the pane runs on. A session
    // whose stop has begun hears of none (the tell gate): a pass
    // abandoned at its deadline after that point leaves nothing to recover, since the DELETE
    // follows it.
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
      // A shutting-down session is about to be deregistered: a tick past that point would put a
      // registration back on the wire behind the DELETE and leave the record standing.
      if (shuttingDown) return;
      // Sessions can be created lazily after session_start (a fresh TUI has no session yet); until
      // the host mints an id there is nothing to register.
      if (context.sessionManager.getSessionId() === "") return;
      // The session's title file, so a session that runs without a tool call of its own — a pane
      // waiting on a message, a session renamed after it started — still has the name the
      // `dispatch` command reads. Written here, synchronously, rather than in the registration
      // body: that body runs inside a promise this tick does not wait for, and a throw there
      // would fail the registration. A failure never fails a heartbeat, as `stampOnce` in
      // packages/claude-envoy/src/envoy-channel-server.ts holds for its own stamp; it is said
      // once, since a title write that fails fails the same way at every tick.
      writeHeartbeatTitle(context);
      // A held inert card or notice, or a card the host withdrew unwritten, is handed first,
      // while the host is settled (`hostSettled`).
      unwritten.handBackWithdrawn();
      if (healing) {
        // A pass that has not settled holds the queue, and with it the registration refresh that
        // is its last step. The age is measured from the last registration accepted for the
        // session running now: one accepted for an earlier session, which is what a `/new` during
        // a wedged pass leaves behind, counts as none at all, or the new session would sit out of
        // the listener's sessions for a whole interval while its pane runs. A session with no
        // accepted registration of its own counts as older than any age. A pass still running a
        // whole refresh interval later has already spent 90 s of the record's 300 s lifetime, so
        // the refresh goes out on its own, outside the queues, exactly as `envoy_subscribe` posts
        // it. A failure is logged and the next tick tries again.
        const refreshMs = requireEnvoy().settings.heartbeatMs;
        if (registrationState.registrationFresherThan(sessionID, refreshMs)) return;
        noteStall(
          "a pass has not settled a whole refresh interval after the last accepted registration"
        );
        const refreshingSession = sessionID;
        void registerSession().then(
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
        );
        return;
      }
      healing = true;
      const afterOutage = registrationFailed;
      const settled = (decided: boolean) => {
        if (decided) registrationFailed = false;
        heartbeatOutageNotified = false;
        stallNotified = false;
        // Back to the plain interval, and a pending extra call is dropped with it: the
        // registration it would refresh is fresh now, and a listener that is still slow is owed
        // nothing.
        retryArmed = false;
      };
      void reconcile(context, { heartbeat: true, afterOutage })
        .then(
          async (decided) => {
            settled(decided);
            if (pendingSubagentRemovals.size === 0) return;
            const parentID = sessionID;
            const topics = [...pendingSubagentRemovals];
            await inTopicTurns(
              topics,
              () => releaseSubagentInterests(parentID, topics),
              sharedInterestTurns
            ).catch((error: unknown) =>
              logger.warn("envoy: could not release stopped subagent interests", {
                error: messageFor(error),
              })
            );
          },
          (error: unknown) => {
            // NATS is down but the registration and the role went through: the session's start or
            // its session event warned of the outage, and every tick tries the agent subject again.
            if (error instanceof InboundError) return settled(error.decided);
            // The pass, or the role move inside it, was abandoned at its deadline. That is an
            // outage like a failed registration: the listener reaps a role claim whose holder left
            // the session registry after one record lifetime, so the next healthy tick re-asserts
            // the role and fires the regain hook (`"reregistered"`), which makes a Legion worker
            // known to its daemon again. One notification per episode, so it stops here rather
            // than becoming a second `registry heartbeat failed` line.
            if (taskWasAbandoned(error)) {
              registrationFailed = true;
              noteStall(messageFor(error));
              return;
            }
            if (error instanceof RegistrationError) registrationFailed = true;
            throw error instanceof RegistrationError ? error.cause : error;
          }
        )
        .catch((error) => {
          // A tick that fails once the stop has begun is no outage: no heartbeat follows it, and
          // the DELETE does, so the line would promise a retry that never comes. Nothing is
          // armed, and the tell gate drops what would be said.
          if (shuttingDown) return;
          // The extra call this failure buys, armed only from an interval tick: a retry that
          // fails is followed by the next tick, not by a second retry, so a listener that keeps
          // refusing sees one extra call per interval and no more.
          const retryIn = fromRetry ? undefined : armRetry();
          if (heartbeatOutageNotified) return;
          heartbeatOutageNotified = true;
          const retrying =
            retryIn === undefined
              ? "retrying at the next heartbeat"
              : `retrying once in ${Math.round(retryIn / 1000)} s, then every heartbeat`;
          notify(
            context,
            `envoy: registry heartbeat failed (${messageFor(error)}); ${retrying}`,
            "warning"
          );
        })
        .finally(() => {
          healing = false;
        });
    };
    /** Schedules the extra call a failed heartbeat buys and answers how far out it is, or
     *  nothing when one is already owed. The delay is the shared draw
     *  (`heartbeatRetryDelayMs`), the one claude-envoy's channel server retries on too, so the
     *  panes a slow listener failed together come back spread rather than in one burst. The
     *  timer is the host's, so it is cleared with the session. */
    const armRetry = (): number | undefined => {
      if (retryArmed) return undefined;
      retryArmed = true;
      const delayMs = heartbeatRetryDelayMs();
      context.setTimeout(() => {
        // A pass settled while the delay ran: the registration is fresh and the call is dropped.
        if (!retryArmed) return;
        retryArmed = false;
        tick(true);
      }, delayMs);
      return delayMs;
    };
    context.setInterval(() => tick(false), requireEnvoy().settings.heartbeatMs);
    heartbeatRegistered = true;
  };

  const recoverRegisteredInterests = async (handle: TaskHandle): Promise<void> => {
    // Registered interests are what the session's own consumer is filtered on, so a resumed
    // process must rebuild them or stay deaf to
    // topics it registered before it died (e.g. dispatch thread replies).
    // Quiet on failure like rebind: a brand-new session has no registry
    // entry, and a listener outage must not fail session start.
    // The role lanes (`notifications.role.<role>`) are not followed here: role deliveries arrive
    // on the agent subject, and a pass claims a role back once registered (`settleRole`).
    // A resumed Legion controller keeps every topic it subscribed to itself, as any other session
    // does, and retires only the stale topics of its stored row it did not subscribe to. The
    // session's own topics are the ones the ledger remembers (`rememberedTopics`): the ledger
    // records no subject the session followed only for its role (`registrationState.isRoleBound`),
    // such as the controller notice lane and the Slack mention topics pi-legion's controller
    // session subscribes through the bridge while it holds the role. In a controller of either
    // launch form (the bridge's `controllerProcess`), a stored GitHub topic that is not its own is
    // retired: an edge listener judges every GitHub topic of the row at each registration, so one
    // the edge cannot read would refuse the role claim and all other interests. In the
    // daemon-launched controller (the bridge's `slackRoleOwned`), a stored Slack topic that is not
    // its own is retired too: followed as the session's own, it would outlive the controller role,
    // and the controller hears its listed channels through the subscriptions its role owns.
    // The newest ledger state supplies remembered topics that an older listener reaped.
    // Current listeners can keep those interests for the next registration.
    //
    // `fate` decides each registered or remembered topic once, the first that fits:
    //  - A lane: the session's agent subject or a role lane, which this function never follows.
    //  - The role's: a topic the deployment names for a role (`ENVOY_ROLE_TOPICS`) that the
    //    ledger does not remember as the session's own. A process that ended never closed it
    //    (`session_shutdown` deregisters, and a kill runs nothing), so the row still holds it.
    //    It is not followed as the session's own; the role this session wants opens it below.
    //  - Retired: a GitHub topic in a controller of either launch form, or a Slack topic in the
    //    daemon-launched controller, that the ledger does not remember as the session's own.
    //  - Followed again, so the registration that ends this pass carries it and the session's
    //    consumer relays what the stream kept for it.
    // A topic of the row the person unfollowed, whose release the ledger still owes
    // (`releasedOnResume`), is released below and not followed again as the session's own; one
    // the role this session wants names is opened again below as that role's
    // (`roleTopicFollows.open`).
    const registry = await handle.readInterest(sessionID);
    const slackRetired = publishedInterface?.roleClaim.slackRoleOwned === true;
    const githubRetired = publishedInterface?.roleClaim.controllerProcess === true;
    const { topics: registered, shortKeys } = registrySubscriptionTopics(
      registry.known ? registry.row?.topics : undefined
    );
    if (registry.known) {
      handle.check();
      shortRegistry = shortKeys === undefined ? undefined : { sessionID, keys: shortKeys };
    }
    const state =
      activeSessionContext === undefined
        ? undefined
        : readReducer(activeSessionContext.sessionManager, SESSION_REDUCERS.replay, "state").state;
    const remembered = rememberedTopics(state?.topics).map(normalizeSubscriptionTopic);
    const own = new Set(remembered);
    const agentSubject = legacyAgentSubject(sessionID);
    const fate = (topic: string): "lane" | "role" | "retired" | "follow" =>
      topic === agentSubject || topic.startsWith(ROLE_TOPIC_PREFIX)
        ? "lane"
        : own.has(topic)
          ? "follow"
          : roleTopics.names(topic)
            ? "role"
            : (slackRetired && slackTopicChannel(topic) !== undefined) ||
                (githubRetired && topic.startsWith(GITHUB_TOPIC_PREFIX))
              ? "retired"
              : "follow";
    const fates = new Map(
      [...new Set([...registered, ...remembered])].map((topic) => [topic, fate(topic)] as const)
    );
    const retired = registered.filter(
      (topic) => fates.get(topic) === "retired" && !childTopicHeld(topic)
    );
    // A step of this pass, so a pass the host left behind unregisters nothing: the listener keeps
    // the retired topics until the pass the move queued reads the registry itself. The failure is
    // this branch's to name: the step warns under the sentences it is handed, one for a bus that
    // did not answer and one for any other failure.
    if (retired.length > 0) {
      const id = sessionID;
      await inTopicTurns(
        expandSubscriptionTopics(retired),
        async () => {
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
        sharedInterestTurns
      );
    }
    // The person's unfollows the entry still holds (`releasedOnResume`), released as a step of
    // this pass too. A release that lands forgets their records; one that fails keeps them, so
    // the next resume releases them, and they are not followed here either way.
    const released = releasedOnResume(
      [
        ...registered.filter((topic) => !retired.includes(topic)),
        ...(shortKeys === undefined ? [] : expandSubscriptionTopics([...shortKeys.keys()])),
      ],
      state,
      registrationFollows()
    ).filter(
      (topic) => !parentTopicHeld(topic, own) && !parentTopicHeld(topic) && !childTopicHeld(topic)
    );
    const pendingShortKeys = registry.known ? state?.unreleasedShortKeys : undefined;
    if (released.length > 0 || (pendingShortKeys?.length ?? 0) > 0) {
      const id = sessionID;
      const exactShortKeys = shortKeysForRetry(pendingShortKeys, shortKeys);
      await inTopicTurns(
        [...released, ...exactShortKeys.map(normalizeSubscriptionTopic)],
        async () => {
          const removal = released.filter(
            (topic) =>
              !parentTopicHeld(topic, own) && !parentTopicHeld(topic) && !childTopicHeld(topic)
          );
          // Raw keys are not followed. Retrying an exact key leaves its canonical follow alone.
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
          handle.check();
          for (const topic of removal) shortKeys?.delete(topic);
          for (const key of exactShortKeys) shortKeys?.delete(normalizeSubscriptionTopic(key));
          if (needsRelease || (pendingShortKeys?.length ?? 0) > 0)
            await ledger?.released(removal, pendingShortKeys);
        },
        sharedInterestTurns
      );
    }
    // A topic followed as the session's own is its own even where a role's claims are already in
    // place (a host move with no hold, or a pass whose move decided nothing): `follow` adds
    // nothing for a subject a role already follows, so it is claimed as the session's here, or
    // the role's end would drop it and the ledger would not record it.
    const notRememberedAsOwn = new Set(state?.unfollowed);
    for (const [topic, decided] of fates) {
      if (decided !== "follow" || released.includes(topic)) continue;
      if (notRememberedAsOwn.has(topic) && !own.has(topic)) continue;
      if (childTopicHeld(topic) && !parentTopicHeld(topic, own) && !parentTopicHeld(topic))
        continue;
      await handle.subscribe(topic);
      roleTopicFollows.claimOwn(topic);
    }
    // The topics of the role this session wants are opened before the pass's first
    // registration, after the session's own: a follow stamp a registration does not carry is
    // dropped, and the transcript restored each topic's stamp from before the process ended, so
    // a topic opened only at the claim would answer done every post the stream kept for it while
    // the session was down. A topic the session remembers as its own stays its own too.
    //
    // The role is the one the pass will claim, by the pass's own rule: `desiredRole` reads the
    // transcript, the launch and the rows, and the row this function already read is handed to
    // it, so neither reads it twice and a role it refuses is refused here too.
    //
    // They open only where the listener names this session or nobody as the role's holder: where
    // another session holds it, the stream's backlog on its topics is that session's to read, and
    // this session would be shown it before its claim was refused. A read that fails, or one
    // whose 404 names a lapsed holder that is another session, opens nothing for the same
    // reason: a lapsed holder was shown those posts, and a failed read says nothing about who
    // was. The pass's claim opens them where it lands, but a follow stamped at the claim answers
    // done every post the stream kept meanwhile, so those posts are lost to this session rather
    // than read twice by two. The pass drops them once a refusal names another holder
    // (`settleRoleTopics`), and keeps them through one naming this session's own id.
    const wanted = await desiredRole(
      handle,
      sessionID,
      activeSessionContext === undefined
        ? undefined
        : readReducer(activeSessionContext.sessionManager, SESSION_REDUCERS.role, undefined),
      registry.known ? (registry.row ?? false) : false
    );
    // `ROLE_READ_FAILED` opens nothing, as an unknown holder does: the pass reads the rows again
    // and decides, and its claim opens them where it lands.
    if (typeof wanted === "string") {
      const holder = await handle.readRoleHolder(wanted);
      handle.check();
      if (holder.known && (holder.holder === undefined || holder.holder === sessionID)) {
        const dropped = roleTopicFollows.open(wanted, sessionID);
        if (dropped.length > 0) await dropRoleSubjects(handle, sessionID, dropped);
      }
    }
    roleRowCheck = sessionID;
  };
  // The session whose row may still hold role topics a process that ended never closed, which
  // `settleRoleTopics` reads again after each pass until one read succeeds.
  let roleRowCheck = "";

  // Stops following each of `subjects` exactly and takes them out of `host`'s row, as a step of
  // the pass; answers whether that took a subject the session still follows with them
  // (`takesFollowedBase`), which the caller registers again.
  const dropRoleSubjects = async (
    handle: TaskHandle,
    host: string,
    subjects: readonly string[]
  ): Promise<boolean> => {
    for (const subject of subjects) dropFollow(subject);
    return await inTopicTurns(
      expandSubscriptionTopics(subjects),
      async () => {
        const removed =
          host === sessionID
            ? subjects.filter((topic) => !parentTopicHeld(topic) && !childTopicHeld(topic))
            : subjects;
        if (removed.length === 0) return false;
        await handle.unregisterTopics(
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
            exactTopics: hasRelayedSubagentTopics && host === sessionID,
            shortRegistryKeys: shortRegistryKeysFor(host),
          }
        );
        return takesFollowedBase(removed);
      },
      sharedInterestTurns
    );
  };

  // After a pass settles the role. The topics opened for a role no hold landed for are closed
  // once the pass no longer wants that role for this host, or the host is another session: a
  // refusal naming another holder, a release, a `/new`. They stay open where this pass still
  // wants the role it opened them for: a claim refused naming this session's own id, a claim
  // that threw, a move that reached no decision, and a row read that failed, each of which leaves
  // the role to the next pass. Once after a resume, the session's row loses every role topic
  // nothing follows, so its consumer stops relaying them and no later resume reads them as the
  // session's own. One registration then carries whatever changed.
  const settleRoleTopics = async (
    handle: TaskHandle,
    host: string,
    wanted: string | undefined
  ): Promise<void> => {
    // `wanted` is the role the pass decided to claim, never decided again here: once a host is
    // settled the rows are not read, so a role only a row's lane names would read as none and its
    // topics would close on the pass of an own-id refusal.
    //
    // The row is read where a resume left one to read, for the sweep alone: the role topics it
    // still holds that nothing follows, which a process that ended never closed.
    const row = roleRowCheck === host ? await handle.readInterest(host) : undefined;
    handle.check();
    const opened = roleTopicFollows.role();
    const unregister = new Set<string>();
    if (
      opened !== undefined &&
      registrationState.heldRole() === undefined &&
      (opened.sessionID !== host || opened.role !== wanted)
    ) {
      for (const subject of roleTopicFollows.close()) unregister.add(subject);
    }
    if (row?.known === true) {
      roleRowCheck = "";
      for (const topic of row.row?.topics ?? []) {
        if (roleTopics.names(topic) && !followed.has(topic)) unregister.add(topic);
      }
    }
    const baseLeft = await dropRoleSubjects(handle, host, [...unregister]);
    if (baseLeft || roleTopicFollows.owed()) {
      await registerAgain(handle, host, "the subjects the session follows");
    }
  };

  // What that record asks of this process: the role it claims, `null` for a release, and
  // `undefined` where this process acts on no record at all — which `mayActOnRoleRecord`, the
  // one rule both clients read, decides from the writer the record names. Two processes can
  // read one transcript when a continuation resumes a live session's id. A release another
  // instance wrote ends nothing here while this process holds a role, and a claim it wrote is
  // pressed only when there is no role to lose, where the listener decides the claim on the two
  // processes rather than this side guessing.
  const recordedRole = (record: RoleClaimEntry["data"] | undefined): string | null | undefined => {
    if (record === undefined) return undefined;
    return mayActOnRoleRecord(
      record.client_instance_id,
      registrationState.clientInstanceID,
      registrationState.heldRole() !== undefined
    )
      ? record.role
      : undefined;
  };

  // The role the host session `id` should hold:
  //  - The role its own branch records, where that record is this process's to act on
  //    (`recordedRole`): the transcript entry written at claim time is the durable record (it
  //    survives `omp --resume` after the listener has reaped a dead session's rows), and a
  //    recorded release is final. A fork's branch is a copy of its parent's, so it records its
  //    parent's role; a `/new` records none; a resume or branch records its own.
  //  - Otherwise, when `id` is the session the launch named for it, the role a session pod's
  //    launch named (`sessionRole`), which the pass claims outright (`settleRole`), so the
  //    listener never refuses it. A move the model makes with `envoy_role_set` is a record, which
  //    no pass undoes.
  //  - Otherwise the role this process holds, when its hold is under `id` or a session `id`
  //    continues (a tree navigation to before the claim, or a fork from before it).
  //  - Otherwise, when `rows` says to read them: `true` reads the listener's rows for `id` (a
  //    same-id resume inside the reap window) and for the sessions it continues, which is what a
  //    pass establishing a resumed or switched session does; a row hands in `id`'s own, already
  //    read by the caller, and is read for `id` alone.
  // None of them while the listener has refused that role to `id`, and never the launch's role
  // for a session the launch did not name (`sessionRoleRefusal`): a fork's branch records it, and
  // a fork is another session. The pass claims every role but the launch's softly (`settleRole`):
  // a session's records may be stale evidence (the parent of a fork whose role moved to the
  // child, a second process on the same transcript), and it must not take a role another live
  // session holds. The listener decides that atomically: a soft claim naming a predecessor takes
  // the role from that predecessor only when the predecessor has no live registry entry, when its
  // live entry carries this client instance's own instance id, or when either side carries no
  // instance id. A predecessor still live under another client instance keeps the role, and the
  // claim is refused naming it.
  // What `desiredRole` answers where a row read failed: the role is unknown, not absent, so no
  // caller may settle the session as wanting none (`settleRole`).
  const ROLE_READ_FAILED = Symbol("the role read failed");

  const desiredRole = async (
    handle: TaskHandle,
    id: string,
    record: RoleClaimEntry["data"] | undefined,
    // True reads the rows here; an `Interest | undefined` is `id`'s own row, already read by the
    // caller, so neither reads it twice; false reads none.
    rows: boolean | Interest | undefined
  ): Promise<string | undefined | typeof ROLE_READ_FAILED> => {
    const want = (role: string) =>
      registrationState.refusalFor(id) === role || sessionRoleRefusal(id, role) !== undefined
        ? undefined
        : role;
    const recorded = recordedRole(record);
    if (recorded === null) return undefined;
    if (recorded !== undefined) return want(recorded);
    if (sessionRole !== undefined && sessionRoleRefusal(id, sessionRole) === undefined) {
      return sessionRole;
    }
    const held = registrationState.heldRole();
    const holdID = registrationState.holdSessionID();
    const lineage = continuedBy(id);
    if (held !== undefined && holdID !== undefined && lineage.includes(holdID)) return want(held);
    // The role a row's lane names, if it holds one.
    const laneRole = (row: Interest | undefined): string | undefined => {
      const topic = row?.topics.find((candidate) => candidate.startsWith(ROLE_TOPIC_PREFIX));
      return topic?.slice(ROLE_TOPIC_PREFIX.length);
    };
    if (rows !== true) {
      const lane = laneRole(rows === false ? undefined : rows);
      return lane === undefined ? undefined : want(lane);
    }
    // A read that failed says nothing about its source: the walk goes on so a source whose read
    // fails does not hide a lane a later one names. Only where no lane was found at all does
    // the failure decide the answer:
    // answering none would settle the session as wanting no role, and a role only a row lane
    // names would lose its topics for good.
    let readFailed = false;
    for (const source of lineage) {
      const read = await handle.readInterest(source);
      if (!read.known) {
        readFailed = true;
        continue;
      }
      const lane = laneRole(read.row);
      if (lane !== undefined) return want(lane);
    }
    return readFailed ? ROLE_READ_FAILED : undefined;
  };

  // Says, once per session, that the agent now lives under a new id when a fork or a branch
  // carried its conversation over from another session: any identity already baked into that
  // carried context — envoy_whoami output, ids the agent named in sent messages — silently rots,
  // and peers who saved the old id can no longer reach this session. Told without starting a
  // turn, by the pass that converges to the session, while the host is on it, naming the session
  // it continues. A session a `/new` or resume opened, or one the host came back to, has a
  // transcript that matches its id, so it is told nothing.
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
    // A notice to the model, through the tell gate.
    if (shuttingDown) return;
    void pi.sendMessage(
      {
        customType: ENVOY_MESSAGE,
        content,
        display: true,
        details: LOCAL_ENVOY_NOTICE,
      },
      { deliverAs: "steer", triggerTurn: false }
    );
  };

  // Learns where the host went. An announcement made before the move (or, without one, the
  // switch's own event) names the reason: a session a fork or a branch opened continues the one
  // it left; one a `/new` or resume opened continues nothing. A move with no word to an id never
  // seen here (a fresh TUI's first id after another, a session file the host moved off) carries
  // the session on; one back to a session seen before
  // (a rollback) teaches nothing, since that session's lineage is how it was first opened. A pass
  // that finds the host still on the session it announced leaving keeps the announcement for the
  // move; a session event there ends it (a `/reload`, which lands back on its own session).
  const noteMove = (host: string, reason?: { readonly kind: SessionSwitchReason | undefined }) => {
    if (host === "") return;
    if (announced !== undefined && host === announced.from) {
      if (reason !== undefined) announced = undefined;
      return;
    }
    const from = announced?.from ?? sessionID;
    const told = announced !== undefined || reason !== undefined;
    const kind = announced !== undefined ? announced.reason : reason?.kind;
    announced = undefined;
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

  // Every session id this process has been on: a move with no word back to one is a rollback.
  const knownSessions = new Set<string>();

  // The sessions this process has left and still holds a broker client for: a key pair and the
  // token last traded for it (`CLIENTS`, @legion/envoy-client/broker-credential). A session goes
  // in when the host leaves it (`noteMove`, and the pass that closes its agent subject) and out
  // once a pass has run its role move (`settleRole`), whether or not that move decided anything,
  // and no delivery holds it (`underWay`) — so a process that moves between sessions all day holds
  // one client rather than one per session it ever bound. A pass fenced before that point, or a
  // session a delivery still holds, leaves its entry here for the next pass; a call that starts
  // for a session already forgotten trades again under that session's name.
  const leftSessions = new Set<string>();

  interface PassCause {
    // A heartbeat tick, which also checks the listener still resolves a held role.
    readonly heartbeat?: boolean;
    readonly afterOutage?: boolean;
  }

  // Converges this process to the host's session as it is now: that session's agent subject open
  // and registered and Dispatch bound to it, every other agent subject this process opened
  // closed, and the role that session's records name held for it (`settleRole`). Every session
  // event, every heartbeat tick and every bridge call runs one, one at a time; a pass that finds
  // the host moved after any await stops, and the pass the move queues converges. Answers whether
  // it decided the role: a pass that decided nothing, because it was abandoned at its deadline or
  // the host left it mid-pass, answers false.
  const reconcile = (context: SessionContext, cause: PassCause = {}): Promise<boolean> =>
    registrationState.passes
      .run((handle) => reconcileNow(context, cause, handle))
      .then((decided) => decided ?? false);

  const reconcileNow = async (
    context: SessionContext,
    cause: PassCause,
    handle: TaskHandle
  ): Promise<boolean> => {
    // A pass that starts once the stop has begun does nothing: its
    // first steps would deregister a session the host left, tell the agent of a new id, dial the
    // inbound and read the registry, and the stop deletes the record next. A pass the stop
    // overtakes ends at the read after its registration, below.
    if (shuttingDown) return false;
    const host = context.sessionManager.getSessionId();
    // Every write, listener call, dial and subscribe below is a step of this pass's handle, which
    // refuses it once the pass was abandoned at its deadline or the host moved out from under it:
    // a pass that no longer decides records nothing of what it opened, and the pass the move
    // queues converges from there.
    handle.actFor(host);
    noteMove(host);
    if (sessionID !== host) {
      const restoring = restoreLocalSessionState(context);
      if (restoring instanceof Promise) await restoring;
      handle.check();
    }
    if (registrationState.establishedFor() !== host) {
      // A move with no session event refreshed no shell environment: name the live id, and
      // refresh the snapshot the shell takes, as the host does after a session event.
      if ((process.env.DISPATCH_SESSION_ID ?? "") !== host) {
        bindDispatchSession(host);
        procmgr.refreshShellConfigCache();
      }
      tellIdChanged(host);
      // A session the host reaches with no event is one no plugin heard, the session last heard
      // included once the host has been elsewhere (a rollback to it).
      if (host !== lastHeard) lastHeard = "";
    }
    for (const other of handle.forgetOtherAgentSessions(host)) {
      unfollow(legacyAgentSubject(other));
      leftSessions.add(other);
    }
    // Another session's relay: its unsettled frames go back to the listener (`nak`).
    if (relay !== undefined && relay.sessionID !== host) closeRelay();
    // Another session's agent-stream control subject, closed here: a viewer of that session is
    // answered nothing more, which a failed move to this one never reaches `watchAgentStream` to
    // do. Its ring is kept only while that viewer still watches; this session's ring holds what
    // the host recorded under it.
    if (agentStreamControlSession !== "" && agentStreamControlSession !== host) {
      agentStreamControl?.unsubscribe();
      agentStreamControl = undefined;
      pruneAgentStreams(host);
      agentStreamControlSession = "";
      agentStreamViewerAttached = false;
      agentStreamCommandsRefreshedOnWatchAt = -Infinity;
      forgetAgentStreamContext();
    }
    if (host === "") {
      handle.markEstablished(host);
      ensureHeartbeat(context);
      return true;
    }
    // The relay subject and the agent-stream control subject are what need NATS, and the
    // registration needs the relay: a session is delivered to through its own consumer alone, so
    // a registration asks for one and the listener refuses one it cannot give. A
    // NATS outage therefore stops the registration, and with it the role claim that registers
    // first (a Legion claim through the bridge included); the pass reports it, and the next pass
    // opens the relay and registers again. A steady pass touches no NATS.
    let inboundFailure: unknown;
    // A session whose inbound this pass opens, and one a subject of whose inbound went after it
    // opened - its connection closed for good, or its subscription ended - while its own
    // resubscribe has not opened it again: the relay's waits NATS_RETRY_INTERVAL_MS after a dial
    // that failed, and the agent stream's gives up. Both take the one path below, so every
    // heartbeat restores what is missing, and a refused registration below names why it could not.
    const opening = inbound && registrationState.inboundOpenSession() !== host;
    if (
      opening ||
      (inbound &&
        ((relay?.sessionID === host && relay.subscription === undefined) ||
          (agentStreamControlSession === host && agentStreamControl === undefined)))
    ) {
      try {
        if (opening) {
          handle.markAgentSessionOpen(host);
          const connected = await handle.connect();
          // The connection was admitted as one session, and the host switched to another: it
          // follows the session the host runs now (`SessionInbound.follow`), bounded by the pass,
          // as the start's trade is (`followBoundMs`): a follow that outlasted a short pass
          // deadline would run on beside the pass after it.
          await connected.follow(followBoundMs(passDeadlineMs()));
          await handle.subscribe(legacyAgentSubject(host));
        }
        // The relay subject opens before any registration asks for consumer delivery, so the
        // listener's first relayed frame has a subscriber. A viewer's replay request and its watch
        // pings reach the session on the agent-stream control subject; opening it costs one core
        // subscription and publishes nothing, so a session nobody opens stays silent. Each opens
        // only what is not open already.
        await openRelay(context, host, handle.connect);
        await watchAgentStream(host, handle.connect);
        if (opening) {
          if (readReducer(context.sessionManager, SESSION_REDUCERS.started, undefined)) {
            await recoverRegisteredInterests(handle);
          }
          handle.markInboundOpen(host);
        }
      } catch (error) {
        inboundFailure = error;
      }
    }
    // A step this pass was refused ends it here: what it was refused is no NATS outage to
    // report, and the pass the move queued opens the subject.
    handle.check();
    // nats.js's own error can carry what the servers were set to (a resolver's error names the
    // host it looked up, a socket's the port, a password's digits included), so a notice carries
    // its code, the server's own text, or this plugin's own message (`natsFailureReason`).
    const failureText =
      inboundFailure === undefined ? undefined : natsFailureReason(inboundFailure);
    passFailure = failureText === undefined ? undefined : { sessionID: host, text: failureText };
    // Every session subscribes to its own agent subject, so every session is registered;
    // envoy_send treats an unregistered id as dead. The listener rejects a claim from a session it
    // does not currently know, so this comes before the role. A registration refused for want of
    // the relay names why the relay did not open, in the refusal and in the outage notice: it is
    // the cause a person can act on (a hub with no auth service under NATS_AUTH=broker says so and
    // what to unset), which the refusal alone hides.
    const registration = await trackRegistration(
      host,
      sendRegistration(handle.register, failureText)
    ).then(
      () => undefined,
      (error: unknown) => ({ error })
    );
    // The catch-all above turned whatever the registration threw into `registration.error`, a
    // refused step included: this says so rather than report a registration failure.
    handle.check();
    // Once the stop has begun, the pass ends here, whether the listener accepted the
    // registration or not. The stop hands the role back and
    // deletes the record next, and nothing asks again. So the pass makes no role move, fires no
    // regain hook and says nothing, as a pass whose session moved does. A registration the stop
    // refused (`sendRegistration`) ends the pass here too.
    if (shuttingDown) return false;
    // Established once the registration landed, which is what a bridge call asks before it runs
    // a pass of its own (`establishForBridge`): a pass this call queues reads the host as it
    // stands when its turn comes, so one queued for an established session would learn a session
    // the host has moved to meanwhile as a continuation of the one it was made for (`noteMove`),
    // and the role of that session would be claimed for it.
    if (registration === undefined) handle.markEstablished(host);
    // Armed whether or not this registration was accepted: a registration the listener refuses,
    // for any of the reasons `ErrorWireSchema.reason` lists, leaves the session with no consumer
    // and so no inbound at all, and the heartbeat is the path that asks again, which is what the
    // session was told (`inboundOutage`).
    ensureHeartbeat(context);

    // The nested move has its own queue and its own deadline: it is fenced by `roleMoves`, not
    // by this pass, and one that decided nothing leaves the role to the next pass. A stop that
    // begins while the move waits its turn or runs refuses its next step: the move claims
    // nothing, fires no regain hook, says nothing and decides nothing.
    const moved = await registrationState.roleMoves.run((move) =>
      settleRole(context, host, cause, registration === undefined, move)
    );
    const decided = moved?.decided ?? false;
    handle.check();
    // Every pass, not only a move that decided: a move decides nothing for a session that holds
    // no role and wants none, and the topics a resumed session opened must not outlive the host
    // move away from it. The role is the one this move decided to claim, handed back by it, so
    // the settle never decides it a second time with rows a settled host no longer reads; a move
    // that reached no decision answers nothing, and the role stays as the follows hold it, for
    // the next pass to decide.
    // Only a move that decided governs: one that reached no decision (its registration missing,
    // a stop begun, a row read that failed) says nothing about the role, so the topics stay as
    // the follows hold them for the next pass.
    await settleRoleTopics(
      handle,
      host,
      moved?.decided === true ? moved.role : roleTopicFollows.role()?.role
    );
    // The role move above was the last call for every session this process has left, so each
    // one's key pair and token go now (`leftSessions`), whether or not the move decided, but for
    // a session a delivery still holds (`underWay`), which stays for the next pass. The session
    // running now is never one of them: a rollback to a session this pass left behind keeps
    // trading under it.
    leftSessions.delete(host);
    for (const other of leftSessions) {
      if (heldSessions.has(other)) continue;
      forgetBrokerSession(other);
      leftSessions.delete(other);
    }
    if (registration !== undefined) {
      // A registration the listener refused while the open failed too names that failure here;
      // the client's own refusal of a session with no relay already names it.
      const refused = messageFor(registration.error);
      throw new RegistrationError(
        failureText === undefined || registration.error instanceof NoRelaySubjectError
          ? refused
          : `${refused}, because its relay subject could not be opened: ${failureText}`,
        { cause: registration.error }
      );
    }
    if (failureText !== undefined) {
      // No cause: nats.js's own error still carries what the text leaves out.
      throw new InboundError(failureText, decided);
    }
    return decided;
  };

  // The session the latest session event moved the host to: a pass that decides for a session no
  // event announced (a move with no event, a rollback) is the only one a plugin did not hear, so
  // only its role ends carry a warning.
  let lastHeard = "";

  // The predecessor a soft claim named when the claim threw, for the host session and role it
  // claimed: a `503` the listener answers when the claim stood but its handover record did not
  // store, or a failure that left the claim's outcome unknown. The next claim of that role for
  // that session names it again. Once the claim stands, the listener names this session the role's
  // holder, so a predecessor read off that holder would name none, and the listener would never
  // write the handover record that hands this session the predecessor's unread messages.
  let unsettledPredecessor:
    | { readonly host: string; readonly role: string; readonly previous: string }
    | undefined;
  // A hold that a role move landed followed topics the deployment names for its role
  // (`ENVOY_ROLE_TOPICS`) that no registration has carried yet: register now, inside the move,
  // so the session's consumer is filtered on them from the claim on rather than from the next
  // heartbeat, which can be minutes away. The pass that claimed registered before its claim,
  // since the listener takes no claim from a session it does not know. A registration that fails
  // here leaves them followed, and every later registration carries them.
  const registerRoleTopics = async (handle: TaskHandle, host: string): Promise<void> => {
    if (roleTopicFollows.owed()) await registerAgain(handle, host, "the held role's topics");
  };
  // Registers `host` again as a step of the pass. A registration that fails is warned, naming
  // `what` it was meant to carry, and left to the next heartbeat, which registers every subject
  // the session follows.
  const registerAgain = async (handle: TaskHandle, host: string, what: string): Promise<void> => {
    try {
      await trackRegistration(host, sendRegistration(handle.register));
    } catch (error) {
      handle.check();
      logger.warn(`envoy: ${what} were not registered; the next heartbeat does it`, {
        role: registrationState.heldRole(),
        sessionID: host,
        error: messageFor(error),
      });
    }
  };

  // The pass's role move: converge the role this process holds to the one the host session
  // should hold, for that session. It runs in its turn of the role moves, so a move the model or
  // a plugin made meanwhile is in the transcript by then, and it reads nothing until that turn. A
  // pass whose registration failed hands back what the session does not want and claims nothing,
  // since the listener takes no claim from a session it does not know.
  const settleRole = async (
    context: SessionContext,
    host: string,
    cause: PassCause,
    registered: boolean,
    handle: TaskHandle
    // Answers whether the move decided for this host, and the role it decided to claim, which the
    // settle of that role's topics takes rather than deciding a second time: once a host is
    // settled the rows are not read, so a role only a row's lane names would read as none there.
    // Handed back rather than kept in a variable of the extension, so a move that decided nothing
    // leaves no earlier pass's role behind for the settle to read as this one's.
  ): Promise<{ readonly decided: boolean; readonly role: string | undefined }> => {
    // Every write and listener call below is a step of this move's handle, which refuses it once
    // the move was abandoned at its deadline or the host moved: the move then decides nothing,
    // and the move the next pass queues converges from the state this one left. A step is never
    // preceded by a check here, because it checks itself.
    handle.actFor(host);
    const record = readReducer(context.sessionManager, SESSION_REDUCERS.role, undefined);
    // The rows are read until a pass has decided for this session, except for a brand-new first
    // session, which has none.
    const settled = registrationState.roleSettledSession();
    const readRows =
      settled !== host &&
      (readReducer(context.sessionManager, SESSION_REDUCERS.started, undefined) || settled !== "");
    // A refusal this session carries stands until a session event lands on it. The one refusal
    // that is never recorded is a claim the listener refused because this very session id holds
    // the role under another process, which it grants as soon as that process stops renewing
    // it: nothing latches it, so the pass below claims again.
    const read = await desiredRole(handle, host, record, readRows);
    // A row read that failed says nothing about the role, which is not the same as wanting none:
    // the move does its other work, then decides nothing and settles nothing, so the next pass
    // reads the rows again and the topics this session opened for a role only a row lane names
    // stay followed. Everything below reads `desired`, which is the role it knows of.
    const roleUnknown = read === ROLE_READ_FAILED;
    const desired = roleUnknown ? undefined : read;
    const unheard = lastHeard !== host;
    const held = registrationState.heldRole();
    if (held !== undefined && held !== desired) {
      // A role end after a move no session event announced is one no plugin heard: the hand-back
      // says so in the pane, and who claims it again.
      await handle.handBackHeldRole(unheard);
    }
    if ((await handle.settleEndedHolds(desired)) && unheard && desired !== undefined) {
      handle.noteNoticesClosed(desired);
    }
    if (!registered) return { decided: false, role: desired };
    if (desired === undefined) {
      if (roleUnknown) return { decided: false, role: undefined };
      handle.markRoleSettled(host);
      return { decided: true, role: undefined };
    }
    // The launch's role is claimed at every pass that registered the session the launch named,
    // below, rather than read as held between two registrations: the launch named this session
    // its holder.
    const launched =
      sessionRole !== undefined &&
      listenerRoleKey(desired) === listenerRoleKey(sessionRole) &&
      host === sessionRoleSession;
    if (
      !launched &&
      !registrationState.holdIsUnconfirmed() &&
      registrationState.heldRole() === desired &&
      registrationState.holdSessionID() === host
    ) {
      handle.markRoleSettled(host);
      if (cause.heartbeat !== true) return { decided: true, role: desired };
      // A heartbeat pass makes sure the listener still resolves this session as the role's live
      // holder, and fires Legion's regain hook for a role it had to take back.
      const checked = await handle.reassertRole(desired, cause.afterOutage === true);
      const { regain } = checked;
      // A stop that began since the re-assertion's last step fires no regain hook, and the move
      // decides nothing.
      if (shuttingDown) return { decided: false, role: desired };
      const regained = regain === undefined ? undefined : legionRoleClaimBridge().regained;
      if (regain !== undefined && regained !== undefined) {
        // Detached from the heartbeat chain: the hook is a daemon round-trip this side cannot
        // bound (`claims/ready`, retried on an outage or a transport failure), and the chain's
        // `healing` latch must release as soon as registration and the claim are settled, or the
        // next tick could never register. `Promise.resolve().then` also catches a synchronous
        // throw.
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
      return { decided: checked.decided, role: desired };
    }
    // A role a session holds by its records, with inbound messages off, is never claimed: every
    // task and notice reaches its holder over NATS.
    if (!inbound) {
      handle.markRoleSettled(host);
      return { decided: true, role: desired };
    }
    // The launch's role is claimed outright, last-claim-wins: a
    // holder that is another session is stale (an evicted pod's session the registry still lists
    // as live for minutes) or wrong, and a soft claim would leave the role with it. Every other
    // claim is soft and may supersede this process's own hold of the role, wherever the listener
    // names it, or else the predecessor a claim of this role for this session named when it threw
    // (`unsettledPredecessor`), or else whichever session the host session continues the listener
    // names (a fork's hold from this process or an earlier one).
    const holdID = registrationState.holdSessionID();
    let supersedes =
      registrationState.heldRole() === desired && holdID !== undefined && holdID !== ""
        ? holdID
        : undefined;
    if (
      !launched &&
      supersedes === undefined &&
      unsettledPredecessor?.host === host &&
      unsettledPredecessor.role === desired
    ) {
      supersedes = unsettledPredecessor.previous;
    }
    const lineage = continuedBy(host);
    if (!launched && supersedes === undefined && lineage.length > 1) {
      const named = await handle.readRoleHolder(desired);
      const holder = named.known ? named.holder : undefined;
      if (holder !== undefined && holder !== host && lineage.includes(holder)) supersedes = holder;
    }
    // A claim the listener refused naming this session's own id is another process's claim under
    // it, standing until its live window ends, and a claim that threw decided nothing: the role
    // is not settled in either case, so the next pass reads the rows again and claims afresh.
    // Settling it there would leave a role the session's row names on its lane alone claimed by
    // nobody in this process, since `desiredRole` reads no rows once a host is settled.
    let roleSettled = true;
    try {
      const claimed = await handle.claimRole(
        desired,
        launched ? {} : { soft: true, previousSessionID: supersedes }
      );
      if (unsettledPredecessor?.host === host && unsettledPredecessor.role === desired) {
        unsettledPredecessor = undefined;
      }
      if (claimed.claimed && unheard) handle.noteNoticesClosed(desired);
      // An own-id refusal latches nothing (`claimRole` returns before `endRole`), so it reads
      // as undecided; a refusal naming another holder latches the role, which is a decision.
      roleSettled = claimed.claimed || registrationState.refusalFor(host) === desired;
    } catch (error) {
      roleSettled = false;
      if (!launched && supersedes !== undefined) {
        unsettledPredecessor = { host, role: desired, previous: supersedes };
      }
      // This catch would otherwise swallow a step the handle refused: the check says so instead.
      // A move that was refused decided nothing, and the move or pass that replaced it does.
      // That is not a failure to report.
      handle.check();
      logger.warn("envoy: role reclaim failed", {
        role: desired,
        sessionID: host,
        error: messageFor(error),
      });
    }
    await registerRoleTopics(handle, host);
    if (roleSettled) handle.markRoleSettled(host);
    return { decided: true, role: desired };
  };

  // A bridge call for a session no pass has established yet runs one first. NATS being down does
  // not stop the call: a claim goes over HTTP, as the pass's registration did, and a subscription
  // fails on its own connect.
  const establishForBridge = (context: SessionContext): Promise<void> =>
    reconcile(context).then(
      () => undefined,
      (error: unknown) => {
        if (!(error instanceof InboundError)) throw error;
      }
    );

  // The bridge's state is read through `legionRoleClaimBridge()` at each use; only the instance
  // list is this instance's own entry on the object it published into. The claim names the
  // replaced session for handover. A worker's retry state conditions claims only after an
  // unanswered attempt; other bridge claims retain their existing rules.
  const claim: LegionRoleClaim = async (
    targetSessionID,
    role,
    callerContext,
    replaces,
    retryState
  ) => {
    // A stopping session claims no role, and is not marked as Legion's either.
    refuseBridgeWhileStopping(targetSessionID, role, "role claim");
    const context = callerContext ?? activeSessionContext;
    if (context === undefined || context.sessionManager.getSessionId() !== targetSessionID) {
      throw new Error(`Envoy has no active session for Legion role claim: ${targetSessionID}`);
    }
    // Legion drives this session from here on, and the run-end ask nudge stays out of it.
    // Recorded before the claim runs: a claim that fails midway leaves the session just as
    // Legion-driven as one that succeeds.
    markLegionManagedSession(targetSessionID);
    // The role's every task and notice reaches its holder over NATS: with inbound messages off,
    // a held role would take them all and deliver none, so the claim refuses before any listener
    // call registers the session or sets the role.
    requireInbound();
    requireSessionRoleFor(targetSessionID, role);
    if (registrationState.establishedFor() !== targetSessionID) {
      await establishForBridge(context);
    }
    // The listener rejects a claim from a session it does not currently know
    // (its registration may have expired), so register before claiming. A stop that began before
    // it is refused here in the claim's own words; one that begins while it is on the wire
    // refuses the move's first step, and the claim is refused below in the same words.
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
    // The move decided nothing, because the session's stop began, or because the session it was
    // decided for stopped being the open one: the plugin that asked hears that, as it hears a
    // claim that failed, and hears whether the listener granted the claim all the same.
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
    // A subscription through the bridge lasts while this session holds the role `whileHolding`
    // names, so it is part of that role's claim: once this session's stop has begun it is refused
    // in the claim's words (`RoleClaimStoppingError`), at its start as the claim is, and after
    // each wait and when a step fails, so the Legion controller reads it as its session's stop.
    // The stop hands the role back next.
    refuseBridgeWhileStopping(targetSessionID, whileHolding, "notice subscription");
    const context = callerContext ?? activeSessionContext;
    if (context === undefined || context.sessionManager.getSessionId() !== targetSessionID) {
      throw new Error(
        `Envoy has no active session for Legion notice subscription: ${targetSessionID}`
      );
    }
    // A notice lane reaches the session only over NATS, so a subscription with inbound off
    // would be one nothing is ever delivered on: it refuses before any listener call, as the
    // role claim does.
    requireInbound();
    if (registrationState.establishedFor() !== targetSessionID) {
      try {
        await establishForBridge(context);
      } catch (error) {
        refuseClaimWhileStopping(whileHolding);
        throw error;
      }
    }
    // A role move still in flight could end the role just after the subscription opens, so the
    // role is read once every move started before this call has landed.
    await registrationState.roleMoves.settled();
    refuseClaimWhileStopping(whileHolding);
    // A role-bound notice subscription can open only while this session still holds that role.
    if (!registrationState.holdsRoleTopic(ROLE_TOPIC_PREFIX + whileHolding)) {
      throw new RoleNotHeldError(targetSessionID, whileHolding);
    }
    // Marked before the subscription opens, so the registration it leads to already carries
    // them as the role's, which the role's end closes and unregisters together, and a move the
    // model starts from here on sees them.
    const marked = registrationState.markRoleBoundSubjects(
      expandSubscriptionTopics([topic]),
      whileHolding
    );
    // How many roles had ended once the subjects were marked, nothing awaited between the two: a
    // role that ends after it drops those marks itself.
    const endsBefore = registrationState.roleEndCount();
    // The subjects this call newly followed, which a failure takes back.
    const followedHere = followNew(topic);
    try {
      // The registration is what tells the listener this session follows the topic, so a
      // subscription is open only once it lands.
      await registerSession();
    } catch (error) {
      // Nothing opened, so nothing this call followed or marked may outlast it: it takes back the
      // subjects it newly followed and the ones it marked. A renewal of a subscription the session
      // already holds, as every claim of the Legion controller makes, followed and marked nothing,
      // so its failure leaves the working subscription followed and bound to its role. No later
      // subscription of this topic, through the bridge or the model's `envoy_subscribe`, has
      // started yet (`inTopicTurns`), so none of them followed what this takes back. A role that
      // ended meanwhile already dropped these marks, and a newer subscription may hold them now.
      if (registrationState.roleEndCount() === endsBefore) {
        for (const subject of followedHere) dropFollow(subject);
        registrationState.unmarkRoleBoundSubjects(marked);
      }
      refuseClaimWhileStopping(whileHolding);
      throw error;
    }
  };

  // The last subscription asked for each topic, a plugin's through the bridge (`subscribeNotice`)
  // or the model's `envoy_subscribe`, settled either way, until it has ended (`recordLatest`).
  const subscriptionTurns = new Map<string, Promise<void>>();
  // Parent unsubscriptions can finish during a parent registration. Only operations that
  // add or release a child's share wait for that unsubscription to settle.
  const sharedInterestTurns = new Map<string, Promise<void>>();

  // Subscriptions of one topic run one after the other, whether a plugin asked for them through
  // the bridge or the model through `envoy_subscribe`: each starts once every one asked before it
  // of any of its `topics` has ended, landed or failed, and is then the last asked of each. So what
  // a failed bridge subscription takes back (`subscribeNoticeNow`) is never a subject a later
  // subscription of that topic followed, and a later one follows the topic again after an earlier
  // one's failure dropped it. Subscriptions of different topics do not wait for each other, and one
  // asked while none of its topics runs starts at once.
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

  // A bridge subscription takes the turns of the subjects its topic expands to, as the model's
  // `envoy_subscribe` takes those of its expanded `topics`, so a wildcard `X.>` and a call naming
  // its base `X` wait for each other.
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
    // The host's id, already moved by the time any session event is dispatched; the module
    // `sessionID` follows only once this instance's own rebind has run.
    sessionID: hostSessionID,
  };
  let bridgeInstance: LegionRoleClaimInstance | undefined;

  // The host roster identifies a task subagent even if there is no transcript on disk.
  const isSubagent = subagentSessionCheck();

  const releaseDirectSubagent = async (parentID: string, topic: string, route: DirectSubagent) => {
    if (directSubagents.get(topic) !== route || !sessionOpen(parentID) || shuttingDown) return;
    directSubagents.delete(topic);
    pendingSubagentRemovals.add(topic);
    await releaseSubagentInterests(parentID, [topic]);
  };

  const subagentRef = (childID: string) =>
    hostAgentRoster().find((agent) => agent.session?.sessionManager.getSessionId() === childID);

  const watchDirectSubagents = (parentID: string) => {
    stopDirectRosterWatch ??= ompHost.AgentRegistry?.global().onChange?.((event) => {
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
      // Keep the owning instance, not its old ID, when that instance switches sessions.
      const parentID = sessionID;
      const parentOpen = () => !shuttingDown && parentID !== "" && sessionOpen(parentID);
      if (!parentOpen()) return undefined;
      if (!target.open()) throw new Error(directAddressError);
      if (relay?.subagentDirect === false) return parentID;
      // With no relay subscription the parent takes no frame for a direct address, so its own
      // session stays the subagent's reply address, unless a listener already advertised direct.
      if (relay?.subscription === undefined && !listenerAdvertisedSubagentDirect) return parentID;
      if (!relay?.subagentDirect || !ledgerOpen()) {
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
      if (shuttingDown || !sessionOpen(sessionID)) return;
      const address = taskSubagentAddress(sessionID, childID);
      if (address === undefined) return;
      const child = directSubagents.get(legacyAgentSubject(address));
      if (child !== undefined) child.target = target;
    },
    detachDirect: async (target, childID) => {
      const parentID = sessionID;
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
          hasRelayedSubagentTopics = true;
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

  const removeSubagentTopics = async (
    target: SubagentTopicTarget,
    topics: readonly string[]
  ): Promise<string[]> => {
    if (!subagentTargets.has(target)) return [];
    const parentID = sessionID;
    const removed = topics.filter((topic) => target.topics.delete(topic));
    if (target.topics.size === 0) subagentTargets.delete(target);
    if (removed.length === 0 || shuttingDown || !sessionOpen(parentID)) return removed;
    for (const topic of removed) pendingSubagentRemovals.add(topic);
    await releaseSubagentInterests(parentID, removed);
    return removed;
  };

  const releaseSubagentInterests = async (
    parentID: string,
    topics: readonly string[]
  ): Promise<void> => {
    // Registrations merge their topics into the listener's row. A registration already
    // on the wire must finish before a removal, or it could put a removed topic back.
    await registrationsInFlight.get(parentID);
    if (shuttingDown || !sessionOpen(parentID) || active === undefined) return;
    const release = topics.filter(
      (topic) =>
        pendingSubagentRemovals.has(topic) && !parentTopicHeld(topic) && !childTopicHeld(topic)
    );
    if (release.length > 0) {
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
    }
    if (shuttingDown || !sessionOpen(parentID)) return;
    for (const topic of topics) pendingSubagentRemovals.delete(topic);
    if (release.length > 0) {
      relay?.delivery.unfollow(release);
      await ledger?.released(release);
    }
  };

  let parentTopicRelay: SubagentTopicRelay | undefined;
  const subagentWrites = new Map<string, { written: () => void; close: () => void }>();
  const subagentTopicTarget: SubagentTopicTarget = {
    topics: new Map(),
    open: () => !shuttingDown,
    deliver: (frame, direct) => {
      const rendered = direct ?? renderInbound(frame.data, subagentID, frame.subject);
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
      // The send promise can run until the end of the next model turn. Wait for the card's
      // message_end instead, without holding up other conversations on the same relay.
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
            if (rendered.envelope !== undefined && !shuttingDown) noteInbox(rendered.envelope);
          },
          (error: unknown) => {
            if (direct) {
              claim.release();
              throw error;
            }
            claim.settle();
            if (!shuttingDown) {
              logger.warn("envoy: a topic event could not be written to its subagent", {
                sessionID: subagentID,
                subject: frame.subject,
                error: messageFor(error),
              });
            }
          }
        )
        .finally(() => subagentWrites.delete(subagentDelivery));
    },
  };
  let subagentID = "";

  let workerDirectReply: WorkerDirectReplyLink | undefined;
  const replyAddress = async (
    context: SessionIdentityContext,
    liveSessionID = "",
    subagent?: boolean
  ): Promise<string> => {
    if (sessionID !== "") return liveSessionID || sessionID;
    if (!(subagent ?? (await isSubagent(context)))) return liveSessionID;
    if (workerDirectReply !== undefined) return workerDirectReply.address();
    parentTopicRelay ??= resolveSubagentTopicRelay(
      context.sessionManager.getSessionFile(),
      subagentID
    );
    return (await parentTopicRelay?.directAddress(subagentTopicTarget, subagentID)) ?? "";
  };

  pi.on("session_start", async (_event, context) => {
    if (await isSubagent(context)) {
      subagentID = context.sessionManager.getSessionId();
      const sessionFile = context.sessionManager.getSessionFile();
      parentTopicRelay = resolveSubagentTopicRelay(sessionFile, subagentID);
      workerDirectReply = createWorkerDirectReplyLink(sessionFile, subagentID, subagentTopicTarget);
      parentTopicRelay?.attachDirect(subagentTopicTarget, subagentID);
      return;
    }
    // The host's exit stops this session as its `session_shutdown` does (`stopSession`): in RPC
    // mode a SIGTERM emits no `session_shutdown`. Once per instance, and never for a subagent's,
    // which registers nothing. `exitOnly` keeps a cleanup pass the process lives on from it.
    cancelStopAtExit ??= postmortem.register("pi-envoy-session-stop", () => stopSession(context), {
      exitOnly: true,
    });
    bindDispatchSession(context.sessionManager.getSessionId());
    const restoring = restoreLocalSessionState(context, true);
    if (restoring instanceof Promise) await restoring;
    lastHeard = context.sessionManager.getSessionId();
    if (startNotice !== "") notify(context, `envoy: ${startNotice}`, "warning");
    if (askNudge.error !== null) {
      notify(context, `envoy: ${askNudge.error}; ${askNudgeState}`, "warning");
    }
    if (askNudgeEnvironmentError !== null) {
      notify(context, `envoy: ${askNudgeEnvironmentError}; ${askNudgeState}`, "warning");
    }
    if (roleTopics.error !== undefined) notify(context, `envoy: ${roleTopics.error}`, "warning");
    if (!inbound) return;
    let established = false;
    const establish = async (): Promise<void> => {
      await reconcile(context);
      established = true;
    };
    try {
      await establish();
    } catch (error) {
      // A pass that fails once the stop has begun is no outage: the stop deletes the record next,
      // so the pane is told nothing and no retry is armed.
      if (shuttingDown) return;
      // Whatever the pass failed at: the NATS connection it dials, the relay subject it opens
      // for the session's consumer, or the registration the listener refused or may not have
      // recorded. The session runs either way. Until a pass gets through, a message reaches it
      // only from a consumer a registration already made whose relay subject is still open: the
      // consumer of an accepted registration, or the one the listener made before it answered a
      // bus-outage 503 (`isBusUnanswered`).
      notify(
        context,
        `envoy: this session is not registered (${messageFor(error)}); retrying in the background`,
        "warning"
      );
      let attempting = false;
      context.setInterval(() => {
        // A tick once the stop has begun starts no pass: the stop deletes the record next.
        if (established || attempting || shuttingDown) return;
        attempting = true;
        void establish()
          // A pass that ends once the stop began says nothing (the tell gate): it registered
          // nothing, or the stop deletes the record it wrote.
          .then(() => notify(context, "envoy: this session is registered", "warning"))
          // Quiet on purpose: the initial warning disclosed the outage, and a
          // fresh warning every retry tick would spam the session.
          .catch(() => undefined)
          .finally(() => {
            attempting = false;
          });
      }, NATS_RETRY_INTERVAL_MS);
    }
  });

  // Whether a switch carries the session on (a fork, a branch) rather than replace it (`/new`, a
  // resume): what the session it opens continues, and so what the frame drop delivers.
  const carriesSession = (reason: SessionSwitchReason | undefined): boolean =>
    reason !== "new" && reason !== "resume";

  // A session event: learn what the session the host is on continues, take its id at once (its
  // tools and messages name it from here on), end at once a role its records rule out, then
  // converge in a pass, which may claim again a role the listener refused that session before.
  // `subagent` is whether the context is a subagent's, when the caller already asked
  // (`rebindDispatch`): the check then runs once per event.
  const rebind = async (
    reason: SessionSwitchReason | undefined,
    context: SessionContext,
    subagent?: boolean
  ): Promise<void> => {
    // The cards a check was armed for belong to the session the host left.
    cardWake.cancel();
    // A session event once the stop has begun moves nothing: it
    // would deregister the session the host left, end a role and run a pass, and the stop hands
    // the roles back and deletes the record next. The stop is read before the subagent check too,
    // which can publish the transcript and log a failed publish outside the tell gate, and again
    // after its wait.
    if (shuttingDown || (subagent ?? (await isSubagent(context))) || shuttingDown) return;
    const host = context.sessionManager.getSessionId();
    noteMove(host, { kind: reason });
    lastHeard = host;
    registrationState.clearRefusal(host);
    // Close the old relay now, even if the registration pass waits behind another pass.
    if (relay !== undefined && relay.sessionID !== host) closeRelay();
    if (sessionID !== host) {
      const restoring = restoreLocalSessionState(context);
      if (restoring instanceof Promise) await restoring;
      if (context.sessionManager.getSessionId() !== host || shuttingDown) return;
    } else {
      activeSessionContext = context;
      const refreshed = refreshAgentStreamBranch(host, context);
      if (refreshed instanceof Promise) {
        await refreshed;
        if (context.sessionManager.getSessionId() !== host || shuttingDown) return;
      }
      if (reason !== undefined) {
        settleAgentStreamTurn();
        publishAgentStreamTurn(host);
      }
    }
    // Ends at once a role the host session's own records rule out, so the new session never
    // takes the old role's notices while an earlier pass finishes; the pass hands the hold back.
    // Only a record this process acts on ends anything (`recordedRole`): a release another
    // process wrote on this transcript ends no role this one holds. The launch's role ends here
    // too, as a recorded release would end it, when the launch did not name this session: a fork
    // or a branch carries the named session's record of it, and would otherwise follow its notice
    // subjects until its first pass, which waits on its registration.
    const held = registrationState.heldRole();
    const launchRoleRefused = held !== undefined && sessionRoleRefusal(host, held) !== undefined;
    registrationState.endUnwantedRole(
      host,
      launchRoleRefused
        ? null
        : recordedRole(readReducer(context.sessionManager, SESSION_REDUCERS.role, undefined)),
      continuedBy(host)
    );
    // With inbound messages off the session opens no agent subject; a heartbeat's pass, when a
    // claimed role runs one, registers it and hands back what the event ended.
    if (!inbound) return;
    try {
      await reconcile(context);
    } catch (error) {
      // A switch during a network outage must degrade, not fail the handler; the heartbeat's next
      // pass or the NATS client's own reconnect converges.
      notify(
        context,
        `envoy: rebind failed (${messageFor(error)}); will recover on reconnect`,
        "warning"
      );
    }
  };

  // Only a switch reports why the session changed; a branch or a tree
  // navigation carries no reason at all. A switch and a branch change the id the `dispatch`
  // command names; Oh My Pi refreshes the shell's environment after those two, and never after
  // a tree navigation, which keeps the session's id.
  const rebindDispatch = async (
    reason: SessionSwitchReason | undefined,
    context: SessionContext
  ): Promise<void> => {
    // The stop is read before the subagent check, as `rebind` reads it, and again after its wait.
    // The answer goes on to `rebind`, which asks nothing again.
    const subagent = shuttingDown ? undefined : await isSubagent(context);
    if (subagent === false && !shuttingDown) {
      bindDispatchSession(context.sessionManager.getSessionId());
    }
    await rebind(reason, context, subagent);
  };
  pi.on("session_switch", (event, context) => {
    cardWake.noteIfIdle(context);
    return rebindDispatch(event.reason, context);
  });
  pi.on("session_branch", (_event, context) => rebindDispatch(undefined, context));
  pi.on("session_tree", async (_event, context) => {
    if (!shuttingDown) {
      const session = context.sessionManager.getSessionId();
      if (sessionOpen(session)) {
        const refreshed = refreshAgentStreamBranch(session, context, "navigation");
        if (refreshed instanceof Promise) await refreshed;
      }
      recordStreamBranchEvents(session, context);
    }
    return rebind(undefined, context);
  });
  // Oh My Pi emits these before it moves its session manager: the session the host leaves and
  // why, which the next pass reads once the host has moved (`noteMove`). A subagent's instance and
  // a session the host has yet to give an id have nothing to leave. A switch another extension
  // cancels changes nothing: the host's id never moves, so the announcement teaches nothing.
  const announce = (reason: SessionSwitchReason | undefined, context: SessionContext): void => {
    cardWake.cancel();
    const from = context.sessionManager.getSessionId();
    // An earlier announcement whose move came with no event and no pass since is learned from now,
    // before this one replaces it.
    noteMove(from);
    if (from === "" || sessionID === "") return;
    announced = { from, reason };
  };
  pi.on("session_before_switch", async (event, context) => announce(event.reason, context));
  pi.on("session_before_branch", async (_event, context) => announce(undefined, context));

  // Gives back at the listener each role claim this process holds, before the stop deletes the
  // session's record, so the session's next process claims the role at once: the listener
  // grants a claim under this session id to another process only once this one's claim is no
  // longer renewed inside the live window. The release names this process
  // (`handBackAllHolds`), so it frees no claim another process made. It gets its share of the
  // stop (`SHUTDOWN_RELEASE_MS`); one that has not answered by then is left, and the stop goes
  // on to the DELETE. The claim then waits out the live window. Its lines are the stop's own, so
  // they go to the host's logger with no tell gate (`scrubbedHostLogger`), as the hand-back's do.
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
        { sessionID, error: messageFor(error) }
      );
    }
  };

  // The stop of this instance's session, run once (`stopSession`) whichever end of the host
  // reaches it first. One end is the host's `session_shutdown`. The other is the host's own exit
  // callbacks (`postmortem` of `@oh-my-pi/pi-utils`, the host's module), which Oh My Pi runs and
  // waits for on a SIGTERM, a SIGINT, a SIGHUP, a quit and a fatal error before the process
  // exits: `session_start` adds this stop to them (`cancelStopAtExit`). In RPC mode, which a
  // Legion pane runs, the exit disposes no session, so a SIGTERM emits no `session_shutdown`,
  // and this callback is the stop. The interactive mode disposes the session from an exit
  // callback of its own, so there both ends come together, and the second waits for the stop
  // the first began. A `/new`, a fork and a branch are no stop: they move this instance to
  // another session and reach neither end, so this stop and its release do not run for them.
  // The session the host left is deregistered on its own (`deregisterSession`, from
  // `restoreLocalSessionState`). A `task` subagent's instance runs this stop at its own
  // `session_shutdown`, but it holds no role and registered nothing, so it sends the listener
  // nothing: its hand-back finds no hold (`handBackAllHolds`), and its `sessionID` is empty, so
  // `deregisterSession` returns at once.
  let stopping: Promise<void> | undefined;
  let cancelStopAtExit: (() => void) | undefined;
  const stopSession = (context: SessionContext): Promise<void> => {
    stopping ??= shutDownSession(context);
    return stopping;
  };

  const shutDownSession = async (context: SessionContext): Promise<void> => {
    cancelStopAtExit?.();
    cancelStopAtExit = undefined;
    unsubscribeRuntime?.();
    unsubscribeRuntime = undefined;
    shuttingDown = true;
    const stoppedSessionID = claimInstance.sessionID();
    clearSubagentTopics();
    settleAgentStreamTurn();
    // A reading still away answers nobody from here on: the DELETE below is what the session
    // leaves behind, and a place written after it would be a registration the heartbeat has
    // stopped refreshing.
    tmuxPlaces.shutDown();
    cardWake.cancel();
    // A person's `!command` runs in a process group of its own, which outlives this process
    // unless something kills it: the session that was asked for it is going, so it goes too,
    // with what it printed never answered. Every one of them: this process serves one session
    // at a time, and a command of the session the host left runs on until it is killed here. A
    // `!` that arrives from here on is refused saying so (`runShellCommandTurn`).
    for (const key of returnedShells.keys()) cancelReturnedShell(key);
    for (const running of runningShellCommands.values()) running.stop();
    // Keep stopped routes ahead of live ones, so the bridge's last-entry fallback stays live.
    if (publishedInterface !== undefined && bridgeInstance !== undefined) {
      const { instances } = publishedInterface.roleClaim;
      const bound = instances.indexOf(bridgeInstance);
      if (bound !== -1) instances.unshift(...instances.splice(bound, 1));
    }
    // This session is about to deregister with the listener, so it stops being an address a
    // reply can reach: a subagent still running in this process must report none rather than
    // name it.
    recordedSessionKey = recordEnvoySession({
      previousKey: recordedSessionKey,
      sessionFile: undefined,
      sessionID: "",
      hostRoster: hostAgentRoster,
      owner: recordOwner,
    });
    // The relay's unsettled frames go back to the listener before the connection drains.
    closeRelay();
    // The token keeper stops before the drain: a renewal it ran on a draining connection would be
    // refused and warned about as a failure, at a stop nobody asked to be warned of.
    stopInboundKeeper();
    const deadline = Promise.withResolvers<void>();
    const endsAt = Date.now() + SHUTDOWN_DEADLINE_MS;
    const timer = setTimeout(deadline.resolve, SHUTDOWN_DEADLINE_MS);
    try {
      // The role claims go back first (`releaseRoleClaims`), and the record only after them: the
      // DELETE goes once the release answered or its share of the deadline ran out. The
      // heartbeat has stopped and every registration is refused (`shuttingDown`,
      // `sendRegistration`), so no new registration starts; one already on the wire is waited
      // out before the DELETE, or it would land behind it and leave the session registered with
      // nobody heartbeating it. That wait takes `SHUTDOWN_SETTLE_MS` here rather
      // than the whole of `REGISTRATION_SETTLE_MS`, which is longer than the deadline
      // below: the DELETE has to be on the wire before the host abandons this stop, since a
      // record left behind outlives the process by the gone horizon. The DELETE gets what is left
      // of the deadline once the release is done (`endsAt`), so a broker credential still waiting
      // on a trade leaves it time to go without one. The drain starts beside the deregistration:
      // it needs no listener call, and all of them share that deadline, which is what the host's
      // own limit on a shutdown handler leaves them. A DELETE that fails or is given up at the
      // deadline is logged at warn, naming the session (`deregisterAndDrain`), on the host's
      // logger with no tell gate, as the release's lines are: they are the stop's own.
      const open = connection;
      const released = releaseRoleClaims();
      const deregistered = deregisterAndDrain({
        sessionID,
        deregistration: released.then(() =>
          deregisterSession(sessionID, SHUTDOWN_SETTLE_MS, endsAt)
        ),
        draining: released.then(() => open?.drain()),
        deadline: deadline.promise,
        warn: (message, context) => scrubbedHostLogger.warn(message, context),
      });
      // An accept still in flight can discover another accepted message to answer. Give the
      // replies the same deadline as deregistration without waiting for any host handoff.
      const replies = Promise.allSettled(acceptingDispatchAttempts.values()).then(() =>
        Promise.allSettled([
          ...movedSendReplies,
          ...movedBtwReplies.values(),
          ...returnedCommandReplies,
        ])
      );
      await Promise.all([deregistered, Promise.race([replies, deadline.promise])]);
    } finally {
      clearTimeout(timer);
      connection = undefined;
      activeSessionContext = undefined;
      followed.clear();
      parentFollowSince.clear();
      unanswered.clear();
      agentStreamControl = undefined;
      agentStreamControlSession = "";
      // This process serves the session no longer, so what it was shown goes with it: the id this
      // instance registered, and the host's live one, which a task subagent's tool calls carried
      // (its instance never ran restoreLocalSessionState, so its `sessionID` stayed empty).
      const liveSessionID = context.sessionManager.getSessionId();
      forgetAgentStreamContext();
      agentStreams.clear();
      restoredAgentStreams.clear();
      forgetShownPictures(sessionID);
      if (liveSessionID !== sessionID) forgetShownPictures(liveSessionID);
      if (publishedInterface !== undefined && bridgeInstance !== undefined) {
        const { instances } = publishedInterface.roleClaim;
        const bound = instances.indexOf(bridgeInstance);
        claimBindingFinalizer.unregister(bridgeInstance);
        if (bound !== -1) {
          if (stoppedSessionID === "") instances.splice(bound, 1);
          else instances[bound] = stoppedClaimBinding(stoppedSessionID);
        }
      }
    }
  };

  pi.on("session_shutdown", async (_event, context) => {
    const stopped = stopSession(context);
    // A card still queued when this child closes no longer has a recipient.
    for (const pending of subagentWrites.values()) pending.close();
    const worker = workerDirectReply;
    workerDirectReply = undefined;
    if (worker !== undefined) {
      await worker.close().catch((error: unknown) =>
        scrubbedHostLogger.warn("envoy: could not release a worker's reply address", {
          error: messageFor(error),
        })
      );
    }
    const parent = parentTopicRelay;
    parentTopicRelay = undefined;
    if (parent !== undefined) {
      await parent
        .unsubscribe(subagentTopicTarget, [...subagentTopicTarget.topics.keys()])
        .catch((error: unknown) =>
          scrubbedHostLogger.warn("envoy: could not unregister a stopped subagent's topics", {
            error: messageFor(error),
          })
        );
      await parent.detachDirect(subagentTopicTarget, subagentID).catch((error: unknown) =>
        scrubbedHostLogger.warn("envoy: could not release a stopped subagent's reply address", {
          error: messageFor(error),
        })
      );
    }
    await stopped;
  });

  // An Envoy that is off registers no tool and no `/whoami`: there is no listener to reach. Every
  // tool validates its own arguments inside execute (one refusal naming every problem); the host's
  // schema check is bypassed so it cannot pre-empt that with its own wording.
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

  // Read only the answers addressed to this session. Task subagents share its reply address,
  // but their conversations are not the session those answers address.
  const sessionAnswersText = async (session: string): Promise<CarriedAnswers | undefined> => {
    if (session === "") return undefined;
    try {
      const read = await readSessionAnswers({
        session,
        dispatch: (
          await sessionDispatchSettings(CONFIG_FILE, process.env, {
            cwd: process.cwd(),
            commands: "kept",
            session: currentSessionID,
          })
        ).dispatch,
        env: process.env,
        userAgent: PI_ENVOY_USER_AGENT,
        includeSnapshot: true,
      });
      if (read.notice !== undefined) logger.warn(`envoy: ${read.notice}`);
      return carriedAnswers(read);
    } catch (error) {
      // Oh My Pi drops all a `context` handler returns when it throws, the dispatch-first skill
      // with it, so a read that throws instead of answering with its failure line still costs
      // only the list: it gives the failure line, with the error as its reason, which
      // `withSessionAnswers` appends after the last message unless the newest answers message
      // sent is a failure line already. The log says why through its failure episode
      // (`readFailed`), once per episode as for every failed read, so nothing is logged here.
      const reason = messageFor(error);
      return { text: sessionAnswersFailureLine(reason), reason };
    }
  };

  // Read the session's file-scoped take reducer, not getEntries on each request.
  // A dropped identity lifts that manager's history fence; unreadable files prove no take.
  const takesUnread = new Set<string>();
  const answersTakes = (
    session: string,
    manager: SessionContext["sessionManager"],
    ids: readonly string[],
    messages: readonly unknown[],
    left: LeftSessionRead
  ): SessionTakes | Promise<SessionTakes> => {
    if (session === "") return NO_TAKES;
    const failed = (error: unknown): SessionTakes => {
      if (isHistoryNotLoaded(error)) throw error;
      if (!takesUnread.has(session)) {
        takesUnread.add(session);
        logger.warn(
          `envoy: the people's Dispatch messages session ${session} took could not be read (${messageFor(error)}); targeted messages need a posted final command outcome, and every other item stays`
        );
      }
      return NO_TAKES;
    };
    try {
      const reading = readHistory(
        manager,
        () => {
          if (manager.getSessionId() !== session) {
            const moved = "the host moved to another session while the request waited on the read";
            const takes = left.takes({ session, ids, messages });
            return takes instanceof Promise
              ? takes.then((read) => read ?? failed(moved))
              : (takes ?? failed(moved));
          }
          const source =
            manager.readReducer !== undefined
              ? manager
              : {
                  getBranch: () => manager.getBranch?.() ?? [],
                  getEntries: () => {
                    const getter: unknown = Reflect.get(manager, "getEntries");
                    const entries: unknown =
                      typeof getter === "function" ? getter.call(manager) : undefined;
                    if (!Array.isArray(entries))
                      throw new Error("the session exposes no take-state reader");
                    return entries;
                  },
                };
          const takes = readReducer(source, SESSION_REDUCERS.takes, { session, ids, messages });
          takesUnread.delete(session);
          return takes;
        },
        "pi-envoy targeted-message takes"
      );
      return reading instanceof Promise ? reading.then((takes) => takes, failed) : reading;
    } catch (error) {
      return failed(error);
    }
  };

  if (atStart.dispatch.enabled || inbound) {
    // Every card in a request says when this session got it, beside when it was sent
    // (`../src/card-age`), so a reader whose inbox ran behind does not take a late card's stamp
    // for the present time. Every session that reaches Dispatch, Legion panes and `task` subagents
    // included, carries the dispatch-first skill. Side turns and handoffs replay the main loop's
    // safe answers messages without reading or recording them again, so the provider can reuse
    // its cached prefix. Oh My Pi hands this handler no abort
    // signal: it races the handler against the run's own and drops what an aborted handler
    // returns, and the handler goes on to its read, which it shares and which goes on to fill the
    // cache, and to its decision and its record, which come after those of every earlier request
    // of the session, so the request after it rebuilds what it recorded (`withSessionAnswers`).
    pi.on("context", async (event, context) => {
      // The host's own live id, as `message_end` reads it: this one process serves one session at
      // a time and moves between them, and a session that followed the same topic reads the same
      // event when its own host writes it, not when the session before it did (`../src/card-age`).
      // It is also the session the request is built from, as it began: the host can move to
      // another session while the read waits, and an answers message this request sent, like the
      // branch it reads again after the read, belongs to this one alone.
      const id = context.sessionManager.getSessionId();
      const mainContext = sessionID !== "" && id !== "" && !isPrivateContextRequest(event.messages);
      if (mainContext) recordStreamBranchEvents(id, context);
      // The model the request is built for, read with the id, before the card times' read waits.
      const model = context.models?.current();
      const events = cardAges.requestEvents(event.messages, id);
      const reading = readCardTimes(context.sessionManager, events, "pi-envoy request card times");
      const times = reading instanceof Promise ? await reading : reading;
      if (context.sessionManager.getSessionId() !== id) return undefined;
      const aged = cardAges.annotate(event.messages, times, id, model);
      if (!atStart.dispatch.enabled) return aged === undefined ? undefined : { messages: aged };
      const withSkill = withDispatchFirst(aged ?? event.messages, DISPATCH_FIRST_CONTEXT);
      if (mainContext && withSkill !== undefined) recordStreamDispatchFirst(id, context);
      const queryMessages = withSkill ?? aged ?? event.messages;
      if (await isSubagent(context)) {
        // A subagent carries no answers. It still takes off a list an older handler placed, at an
        // anchor its own answers reducer records.
        const manager = context.sessionManager;
        const reading = readHistory(
          manager,
          () =>
            manager.getSessionId() !== id
              ? undefined
              : readReducer(manager, SESSION_REDUCERS.answers, {
                  messages: queryMessages,
                  position: false,
                }),
          "pi-envoy answer anchors"
        );
        const onBranch = reading instanceof Promise ? await reading : reading;
        const clean = withoutSessionAnswers(queryMessages, onBranch?.records ?? []);
        const result = clean ?? withSkill ?? aged;
        return result === undefined ? undefined : { messages: result };
      }
      // Once the host serves another session, the request reads the stored transcript of the one
      // it was built from, at most once.
      const left = new LeftSessionRead({
        manager: context.sessionManager,
        id,
        answers: SESSION_REDUCERS.answers,
        takes: SESSION_REDUCERS.takes,
        reader: transcriptReader,
        failed: (error) =>
          logger.warn(
            "envoy: the session the host left could not be read for a request of people's answers that waited on it; the request decides without that read",
            { error: messageFor(error) }
          ),
      });
      // Every pure query lifts its owning manager's fence. After any load all readers run again.
      const messages = await withSessionAnswers(queryMessages, {
        branch: (messages, position, listed) => {
          const manager = context.sessionManager;
          return readHistory(
            manager,
            () =>
              manager.getSessionId() !== id
                ? undefined
                : readReducer(manager, SESSION_REDUCERS.answers, { messages, position, listed }),
            "pi-envoy answer anchors and Stop withdrawals"
          );
        },
        session: context.sessionManager,
        id,
        left,
        // Read off the live `AgentSession` after every await (`liveSessionCompacting`):
        // compaction may have started while Dispatch or a history load waited, and the host
        // may now serve another session. A session absent from the registry is not compacting.
        compacting: () => liveSessionCompacting(id),
        read: async () => sessionAnswersText(id),
        takes: (ids, messages) => answersTakes(id, context.sessionManager, ids, messages, left),
        legacySnapshot: async (text, reason) => {
          const url = await sessionDispatchUrl(CONFIG_FILE, process.env, { cwd: process.cwd() });
          if (url === undefined || id === "") return undefined;
          return recoverSessionAnswersSnapshot(text, {
            session: id,
            url,
            env: process.env,
            reason,
          });
        },
        legacyFallback: (source) =>
          logger.warn(
            source === "cache"
              ? "envoy: rebuilding an older extension copy's answers list from its exact matching local cache"
              : "envoy: no local cache matches the older extension copy's answers list; using the ordinary bounded ordered read",
            { sessionID: id }
          ),
        legacyOmitted: (cause) =>
          logger.warn(
            `envoy: ${LEGACY_OMISSIONS[cause].log}. This request omits only that list and keeps the current list, the omission notice or the failure line.`,
            { sessionID: id }
          ),
        // Never append into another session after a switch while the request waited.
        record: (entry) => {
          if (context.sessionManager.getSessionId() !== id) {
            logger.warn(
              "envoy: the message of people's answers this request sent was not recorded: the host moved to another session while the request waited on the read"
            );
            return;
          }
          try {
            pi.appendEntry(ANSWERS_SENT_ENTRY, entry);
          } catch (error) {
            logger.warn(
              "envoy: the message of people's answers this request sent could not be recorded in the session file",
              { error: messageFor(error) }
            );
            return;
          }
          if (mainContext) recordStreamBranchEvents(id, context);
        },
        // A failed read is logged once until Dispatch answers, whether its list was appended.
        readFailed: (reason, shown) =>
          logger.warn(
            shown
              ? `envoy: people's answers could not be read (${reason}); the request tells the model after its last message`
              : `envoy: people's answers could not be read (${reason}); the request keeps the answers messages sent, which do not name this read's failure`
          ),
      });
      const result = messages ?? withSkill ?? aged;
      return result === undefined ? undefined : { messages: result };
    });
  }

  // A typed user turn begins one nudge period. The shared arming path also handles a
  // person-authored Dispatch card before its agent-initiated run starts. The host runs
  // `before_agent_start` for a card's run too, with `reason: "wake"` and an empty prompt
  // (`#prepareTriggeredTurn` in `agent-session.ts`), so the guard below returns at once for it
  // and only the shared path arms that card.
  pi.on("before_agent_start", async (event, context) => {
    if (event.prompt.trim() === "") return undefined;
    await armAskAwarenessForPersonInput(context);
    return undefined;
  });

  // Every run the host starts, typed or not: the user's prompt, an Envoy delivery waking the
  // session, another extension's continuation. `agent_end` compares it with what it read at the
  // settle, so a verdict that arrives after the session has moved on steers nothing. A run that
  // starts on the session a switch announced leaving is marked, and its end tells whether that
  // switch went ahead (`runUnderAnnouncement`).
  pi.on("agent_start", async (_event, context) => {
    const session = eventSessionID(context);
    if (
      !shuttingDown &&
      sessionID !== "" &&
      session !== "" &&
      agentStreamTurn?.session !== session
    ) {
      settleAgentStreamTurn();
      agentStreamTurn = { id: crypto.randomUUID(), session };
      publishAgentStreamTurn(session, agentStreamTurn.id);
    }
    runSeq += 1;
    cardWake.agentStart();
    runUnderAnnouncement = announced?.from === session ? announced : undefined;
  });

  // Arms one nudge period. Its callers have already established that the input was authored by a
  // person: a nonempty typed prompt, or a Dispatch card with a `user` actor and no `act`. A
  // `triggerTurn` continuation of an agent-attributed custom message — which is what the nudge
  // below is — reaches neither caller, so the nudge cannot re-arm itself and one stop can produce
  // at most one of them.
  function armAskAwareness(id: string, asOf: string): void {
    askAwareness = {
      session_id: id,
      period: (askAwareness.session_id === id ? askAwareness.period : 0) + 1,
      baseline_as_of: asOf,
      check_due: true,
      checks: 0,
    };
  }

  /**
   * Gives a human-authored input the same safe arming transition, regardless of its host path.
   * `expectedSession` is the session a card is for: a card whose session the host is not on now
   * arms nothing, since the host hands that card to nobody. The period is armed only while the
   * generation and the host's session are those this call started under, so a session change or a
   * newer person input during the open-asks read leaves the state that change or input set.
   */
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
    // Memoized per instance once settled: one answer for the life of the session.
    if (await isSubagent(context)) return;
    // A person is about to start or has just caused a run that supersedes any previous stop.
    // This happens before the arming query, so a slow or failed query cannot leave a stale
    // self-check free to steer into the person's new work.
    const generation = ++awarenessGeneration;
    abortSelfCheck("a new person turn superseded the self-check");
    armingPersonInput = { session: id, generation };
    try {
      const open = await queryOpenAsks(id);
      if (
        open !== null &&
        generation === awarenessGeneration &&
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

  // The run-end nudge. `agent_end` is the bare stop signal — no message, no shape to read — so
  // Dispatch supplies the open asks the self-check names. The hidden self-check decides whether
  // the agent is waiting for something outside that list; only its WAITING verdict buys the
  // steer. The check itself is owed and spent like the host's own todo reminder: the arming turn
  // owes one, the check spends it whatever the verdict, opening the ask spends it too, and the
  // agent's next real work owes another (`tool_result` below), so a run that keeps working keeps
  // being checked without a new user turn. A settled turn that only replies does no work, so the
  // nudge's own continuation never owes a check and cannot nudge itself;
  // `ASK_CHECKS_PER_PERIOD` bounds the rest.
  //
  // A run with no UI (`omp -p`, and any other headless launch) never gets it: on OMP 18.2.9
  // the host disposes the session at the end of that one run, and its output is already printed,
  // so the steered continuation either races dispose and is recorded aborted with no provider
  // reply, or wins and bills a whole turn whose text nobody reads. An RPC
  // host — every Legion pane — carries a UI context and is nudged as a terminal is. So does an
  // ACP host, but a client that defers agent-initiated turns gets the steer queued as hidden
  // next-turn context instead of a turn of its own, consumed when the user next prompts.
  pi.on("agent_end", async (event, context) => {
    const id = eventSessionID(context);
    if (
      agentStreamTurn?.session === id &&
      (event.willContinue !== true || event.awaitingAsyncWork === true)
    ) {
      settleAgentStreamTurn();
    }
    cardWake.agentEnd(context);
    recordStreamBranchEvents(id, context, true);
    const lastReply = event.messages?.findLast((message) => message.role === "assistant");
    // An interrupted run may have taken back the cards it held (`UnwrittenFrames`): those handed
    // before its end are looked at by the next heartbeat.
    if (lastReply?.stopReason === "aborted") unwritten.runAborted();
    // A person's direct message sent through `pi.sendUserMessage` and not yet seen as a user
    // message by the end of the run is not looked for again; one sent as typed input is, by its tag,
    // since the host can run it as a turn of its own after this run
    // (`@legion/pi-shared/injected-user-turns`). The record is kept under this instance's own
    // `sessionID`, where `deliver` notes a turn and the stream recorder matches it, and not under
    // the host's live id, which a fresh terminal's differs from until the heartbeat heals it.
    endInjectedUserTurns(sessionID);
    // A `pi.sendUserMessage` turn no longer looked for is done with now, found or not.
    await unwritten.textTurnsEnded();
    // A run that started under a switch's announcement and ended with a reply it was not aborted
    // in, the host still on the session it announced leaving: that switch was cancelled. A fork's
    // run ends after the host moved, which keeps the announcement, and with it the parent's frames.
    if (runUnderAnnouncement !== undefined && event.willContinue !== true) {
      if (
        announced === runUnderAnnouncement &&
        announced.from === id &&
        lastReply !== undefined &&
        lastReply.stopReason !== "aborted"
      ) {
        announced = undefined;
      }
      runUnderAnnouncement = undefined;
    }
    // Only a run that settled normally is nudged: steering an interrupt (`aborted`), a provider
    // failure (`error`), a truncation, or a run with no reply of its own answers the user's cancel,
    // or a failure, with a turn nobody asked for.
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
    const settle: AskSettle = { context, ask, seenRun: runSeq, generation: awarenessGeneration };
    if (askCheckInFlight) {
      settledDuringCheck = settle;
      return;
    }
    askCheckInFlight = true;
    // The check runs after this handler returns, on the host's managed timer: a side turn
    // started while an event handler is still running inherits that handler's abort signal
    // (Oh My Pi 18.3), which the host fires at its 30 s handler budget, well inside the check's
    // own `selfCheckTimeoutMs`. The host does not await `agent_end`, so nothing waits on it.
    context.setTimeout(() => checkFromSettle(id, settle), 0);
  });

  // Every stop-time check owed from `first` on, with `askCheckInFlight` held throughout. Each
  // pass after the first needs another real settle during the last, and every check that
  // reaches the model counts against the period's cap, so this ends.
  async function checkFromSettle(id: string, first: AskSettle): Promise<void> {
    try {
      let settle: AskSettle | undefined = first;
      while (settle !== undefined) {
        await checkAtSettle(id, settle);
        settle = takeSettledDuringCheck();
      }
    } finally {
      askCheckInFlight = false;
      settledDuringCheck = undefined;
    }
  }

  // Whether this session's current period still owes a stop-time check.
  function checkOwed(id: string): boolean {
    return !(
      shuttingDown ||
      (armingPersonInput !== undefined &&
        armingPersonInput.session === id &&
        armingPersonInput.generation === awarenessGeneration) ||
      legionManaged(id) ||
      // The host's live id, never the module's `sessionID`: a fresh TUI mints its id after
      // `session_start`, so the two disagree until the registration heartbeat heals the drift
      // (up to `ENVOY_HEARTBEAT_MS`, 90 s by default). Comparing against the
      // module's id would leave a brand-new terminal unchecked for that whole window. The period
      // already carries the id that armed it, and a session change resets the period to 0 and bumps
      // the generation, so this is the discriminator —
      // `before_agent_start` and `tool_result` read the live id for the same reason. A `task`
      // subagent arms no period at all (it returns there), so it never reaches the check either.
      askAwareness.session_id !== id ||
      askAwareness.period === 0 ||
      !askAwareness.check_due ||
      askAwareness.checks >= ASK_CHECKS_PER_PERIOD ||
      askAwareness.baseline_as_of === null
    );
  }

  // One stop-time check for `settle`, run with `askCheckInFlight` held. Staleness is judged
  // against the run count and generation read at that settle, never at the start of this call.
  async function checkAtSettle(id: string, settle: AskSettle): Promise<void> {
    const { context, ask, seenRun, generation } = settle;
    const period = askAwareness.period;
    const baseline = askAwareness.baseline_as_of;
    // Both awaits below are windows in which a new user turn can arm another period, a
    // session change can move the session, or the agent's own next run can open the ask this
    // check is about — which clears the check it owed. The re-checks read one list, so they
    // cannot drift.
    const stale = (): boolean =>
      shuttingDown ||
      generation !== awarenessGeneration ||
      // Only the host's live id: see the guard above on the module's `sessionID`.
      context.sessionManager.getSessionId() !== id ||
      legionManaged(id) ||
      askAwareness.session_id !== id ||
      askAwareness.period !== period ||
      !askAwareness.check_due;
    // A settle is checked only while it is still current. The timer runs the first one a
    // macrotask after its stop, and one recorded while the last check was open waits for that
    // check: a run, a user turn, or a session change can have overtaken either meanwhile.
    // `baseline` is restated so the compiler sees it here.
    if (baseline === null || !checkOwed(id) || stale() || runSeq !== seenRun) return;
    let open: OpenAsksResponse | null;
    try {
      open = await queryOpenAsks(id, baseline);
    } catch (error) {
      if (generation === awarenessGeneration) warnAskAvailability(context, error);
      return;
    }
    if (open === null || stale()) return;
    // A run started while Dispatch answered: the conversation a self-check would read is past
    // this settle. Nothing is spent, so the newer run's own settle is where the check happens.
    if (runSeq !== seenRun) return;
    // Every normal settle takes the one path: Dispatch supplies the current open asks for the
    // prompt, not a reason to suppress it. `opened_since` remains part of the snapshot's
    // contract, but does not alter the self-check.
    // The self-check: one hidden, tool-free model call over a snapshot of this conversation
    // (`sideTurn`, the channel a targeted Dispatch BTW already uses), which adds nothing
    // to the transcript and which the user never sees. Only a WAITING verdict — the agent
    // saying it is waiting on a human for something its open asks do not cover — buys the visible
    // turn. PROCEEDING, any other answer, a timeout, and a failure are all silent, so an ordinary
    // settle costs one hidden call and shows nothing.
    //
    // The bound is the check's own clock, not the host's: the signal is still passed, so a
    // host that honours it stops paying for an answer nobody will read, but the await always
    // settles at `selfCheckTimeoutMs` whatever the host does. A host that ignored the signal
    // would otherwise hold `askCheckInFlight` — and with it every later check — for as long as
    // its call hung. A late answer is dropped; its rejection is already handled, so it can
    // never surface as an unhandled one.
    const abort = new AbortController();
    askCheckAbort = abort;
    const answered = ask({
      prompt: ASK_SELF_CHECK_PROMPT(open.asks ?? []),
      signal: abort.signal,
    }).then(
      (reply): string | undefined => reply.replyText,
      (error: unknown): string | undefined => {
        // An abort this extension made — a superseded check, or its own timeout, which logs
        // itself — is not a failure. Logging it would spend the once-per-session warning on
        // an ordinary event, such as the user typing, and silence the real failure after it.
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
      if (askCheckAbort === abort) askCheckAbort = undefined;
    }
    if (stale()) {
      // Whatever invalidated this check aborted it already if it could reach it; a host that
      // is still working on an answer nobody will read stops paying here.
      abort.abort(new Error("the self-check was superseded before its verdict arrived"));
      return;
    }
    // The check ran: it counts against the cap and moves the window on, whatever came back,
    // and it spends the period's outstanding check unless the session started another run
    // meanwhile — that run's own settle is where the check now belongs, and any work it did
    // owes one anyway.
    const superseded = runSeq !== seenRun;
    askAwareness = {
      ...askAwareness,
      check_due: superseded,
      checks: askAwareness.checks + 1,
      baseline_as_of: open.as_of,
    };
    // A verdict about a run the session has moved past is not steered into the one it is in:
    // "you just said you are waiting on a human" would describe a reply it has left behind.
    if (superseded) return;
    if (verdict === undefined || !isWaitingVerdict(verdict.trim())) return;
    void pi.sendMessage(
      { customType: ASK_REMINDER_MESSAGE, content: UNASKED_WAIT_REMINDER, display: false },
      { deliverAs: "steer", triggerTurn: true }
    );
  }

  // The title file again (`writeDispatchTitle`, above the heartbeat): the main agent's tool call
  // is the other moment it is written, whatever the tool, so a session whose Dispatch writes
  // come from any path at all carries its name, and a session with Dispatch on and Envoy off,
  // which has no heartbeat, has this as its only writer. A subagent writes nothing:
  // `DISPATCH_SESSION_ID` belongs to the process, so a subagent would put its own name in its
  // parent's file. The write is wrapped as the heartbeat's is: it runs before every tool call of
  // the main agent now, and a title the plugin cannot write — a session id that is no path
  // segment, a state directory it cannot reach — must fail none of them. Said once, since it
  // fails the same way at every call; this writer is built once per session, beside the handler
  // that is registered once per session, so its flag is that session's.
  const writeToolCallTitle = dispatchTitleWriter();
  pi.on("tool_call", async (_event, context) => {
    if (context.agent?.kind !== "main") return undefined;
    writeToolCallTitle(context);
    return undefined;
  });

  pi.on("tool_result", async (event, context) => {
    // Read, and the offset advanced, on every result, failed or not and armed period or not, so a
    // later result never counts the calls this one ran.
    const entries = readNewDispatchResults();
    if (event.isError) return;
    // The host's live id, never the module's `sessionID`, for the reason the stop guard reads
    // it: in a fresh TUI's drift window the two disagree, and the period is armed against the
    // live one, so a comparison against the module copy would match nothing for up to a
    // heartbeat.
    if (
      askAwareness.session_id !== context.sessionManager.getSessionId() ||
      askAwareness.period === 0
    ) {
      return;
    }
    const openedAsk = entries.some(
      (entry) =>
        entry.details !== undefined && opensAsk({ toolName: entry.tool, details: entry.details })
    );
    // A call that owes no check: a bash command that is one `dispatch` command and wrote to the
    // ledger, or any eval cell during which the ledger grew. The two differ on purpose: a bash
    // command's text is scanned, while an eval cell runs `dispatch` only through a shell its code
    // starts, which no scan reads, so for it the ledger growing is the only signal.
    const bashRanDispatchAlone =
      event.toolName === "bash" && dispatchCommandHead(event.input.command) !== undefined;
    const owesNoCheck = entries.length > 0 && (bashRanDispatchAlone || event.toolName === "eval");
    if (openedAsk) {
      // The agent asked the humans itself, so this stop has nothing left for the nudge to
      // say: it spends the check the period owed rather than ending the period, and aborts a
      // check in flight before its verdict can be used. Later real work can re-arm a fresh
      // check, whose prompt names the ask.
      askAwareness = { ...askAwareness, check_due: false };
      abortSelfCheck("the agent opened the ask itself");
    } else if (!owesNoCheck) {
      // Real work: it owes the period another check, the way finishing a step re-arms the
      // host's todo reminder. A `dispatch` command the ledger records is the agent talking to the
      // humans this nudge is about, not work, so it owes nothing — and a turn that only replies
      // calls no tool at all, which is what stops the nudge's own continuation from re-arming
      // itself.
      askAwareness = { ...askAwareness, check_due: true };
    }
  });

  async function execute(
    operation: EnvoyToolOperation,
    rawParameters: Record<string, unknown>,
    context: SessionContext
  ): Promise<ToolResult> {
    try {
      // The host hands raw arguments through (lenientArgValidation); this is the one
      // refusal, naming every problem, before anything reaches the listener.
      const parameters: Record<string, unknown> = parseEnvoyToolArguments(operation, rawParameters);
      const { client } = requireEnvoy();
      switch (operation) {
        case EnvoyToolOperation.subscribe: {
          // A followed topic reaches the session only through its own consumer's relay, which
          // needs NATS: with inbound off the session would follow a topic it can never receive
          // on, so the tool refuses here, saying why.
          requireInbound();
          const named = namedTopicsFor(parameters) ?? [];
          const requested = expandSubscriptionTopics(named);
          if (sessionID === "" && (await isSubagent(context))) {
            parentTopicRelay ??= resolveSubagentTopicRelay(
              context.sessionManager.getSessionFile(),
              context.sessionManager.getSessionId()
            );
            if (parentTopicRelay === undefined) throw new Error("no parent Envoy relay was found");
            const { answer, added, already, refused } = await parentTopicRelay.subscribe(
              subagentTopicTarget,
              requested
            );
            return subscribedTopics(added, already, refused, warningsForNamedTopics(answer, named));
          }
          // Every topic named here is followed, and the registration carries each one but a
          // private stream subject that is not this session's (`registrationTopics`), a topic
          // no stream subject this build was compiled with captures included: the listener
          // judges capture on the deployed stream's subjects. Its answer names, in a warning,
          // each topic it keeps that nothing captures yet and each topic it leaves out. The
          // result below shows the caller those warnings, except the uncaptured-topic warning
          // of a topic the caller did not name in this call: the base an `X.>` adds, or another
          // topic the session follows (`warningsForNamedTopics`). The tool registers on every
          // call, also one that adds no topic, so a caller that names a followed topic again is
          // shown its warning again, as claude-envoy's `follow` shows it.
          // It follows once each subscription already asked of its topics has ended, a plugin's
          // through the bridge or an earlier call of this tool, and is then the last asked of each
          // (`inTopicTurns`): so a bridge subscription that fails takes back no topic this call
          // reports followed.
          const subscribe = async () => {
            const added: string[] = [];
            const already: string[] = [];
            // A subject only the held role wanted is the session's own too from here on, so the
            // role's end leaves it followed and the ledger records it.
            let claimed = false;
            for (const topic of requested) {
              (follow(topic) ? added : already).push(topic);
              if (roleTopicFollows.claimOwn(topic)) claimed = true;
            }
            let warnings: readonly string[] = [];
            let registrationError: string | undefined;
            // The topics this call's own registration was refused, whatever another registration
            // or an unsubscribe did to what the session follows meanwhile.
            const dropped: string[] = [];
            try {
              warnings = warningsForNamedTopics(await registerSession(dropped), named);
            } catch (error) {
              registrationError = messageFor(error);
            }
            // A new follow is stamped now, so the session's consumer relays what is published
            // from here on and nothing the stream stored before it; a role's subject claimed as
            // the session's own is now recorded as its own.
            if (added.length > 0 || claimed) await ledgerFollowedChanged();
            // An edge listener refuses a topic of no project of the session's token, and the
            // registration drops it from what the session follows (`registerWithRelay`): the
            // caller asked for it by name, so it is told by name, not reported subscribed.
            const refused = added.filter((topic) =>
              expandSubscriptionTopics([topic]).some((subject) => dropped.includes(subject))
            );
            const kept = added.filter((topic) => !refused.includes(topic));
            return subscribedTopics(kept, already, refused, warnings, registrationError);
          };
          return await inTopicTurns(requested, subscribe);
        }
        case EnvoyToolOperation.unsubscribe: {
          // A stopping session drops no topic: the stop deletes
          // the session's record next, so the tool is refused before it changes anything, as the
          // client would refuse the removal and the ledger would take no write.
          if (shuttingDown) throw new Error(STOPPING_UNSUBSCRIBES_NOTHING);
          if (sessionID === "" && (await isSubagent(context))) {
            if (parentTopicRelay === undefined) throw new Error("no parent Envoy relay was found");
            const removed = await parentTopicRelay.unsubscribe(
              subagentTopicTarget,
              topicsFor(parameters, [...subagentTopicTarget.topics.keys()])
            );
            return toolSuccess(`Unsubscribed: ${removed.join(", ") || "(none)"}`, { removed });
          }
          // The session's own inbox is not a subscription the tool manages.
          // A role topic is followed through the independently-held role claim: drop the local
          // follow without unregistering that interest.
          const target = sessionID;
          const inbox = legacyAgentSubject(target);
          // Concrete subjects, a named `X.>` already expanded to `X.>` and `X`.
          const named = namedTopicsFor(parameters);
          const candidates = (
            named === undefined ? [...followed] : expandSubscriptionTopics(named)
          ).filter((subject) => subject !== inbox);
          return await inTopicTurns(
            candidates,
            async () => {
              if (shuttingDown) throw new Error(STOPPING_UNSUBSCRIBES_NOTHING);
              if (target !== sessionID)
                throw new LoggableError("the session changed before unsubscribing");
              // Role claims keep their own interests after the session gives up its claim.
              const notices = new Set(registrationState.pluginRoleSubjects());
              const keeps = (subject: string): boolean =>
                notices.has(subject) || roleTopicFollows.has(subject);
              const kept = candidates.filter(keeps);
              const released = kept.filter((subject) => roleTopicFollows.releaseOwn(subject));
              const removed = candidates.filter((subject) => !keeps(subject)).filter(dropFollow);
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
              // Record the unfollow before sending it, so a failed release survives resume.
              if (removed.length > 0 || released.length > 0 || registryOnly !== undefined)
                await ledgerFollowedChanged(publicRemoved, exactShortKeys);
              let registrationError: string | undefined;
              if (registryRemoved.length > 0 || exactShortKeys.length > 0) {
                try {
                  if (target !== sessionID)
                    throw new LoggableError("the session changed before unsubscribing");
                  await client.unsubscribe({
                    sessionID: target,
                    topics: registryRemoved,
                    exactTopics: hasRelayedSubagentTopics,
                    shortRegistryKeys: observed,
                    exactShortKeys,
                  });
                  if (observed !== undefined) {
                    for (const topic of hasRelayedSubagentTopics
                      ? registryRemoved
                      : expandSubscriptionTopics(registryRemoved))
                      observed.delete(topic);
                    for (const topic of registryOnly?.keys() ?? []) observed.delete(topic);
                  }
                  if (registryOnly !== undefined) removed.push(...registryOnly.keys());
                  if (target === sessionID) {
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
          if (sessionID === "" && (await isSubagent(context))) {
            const topics = [...subagentTopicTarget.topics.keys()];
            return toolSuccess(JSON.stringify({ topics }, null, 2), {
              interests: topics.map((topic) => ({ topic, source: "live" })),
            });
          }
          const registry = await client.getInterest(sessionID);
          const agentPrefix = legacyAgentSubject("");
          const registryTopics = registry.topics.filter((topic) => {
            const subject = legacyTwin(topic) ?? topic;
            return !(
              subject.startsWith(agentPrefix) &&
              isTaskSubagentAddress(subject.slice(agentPrefix.length))
            );
          });
          const interests = mergeInterestSources(
            hasRelayedSubagentTopics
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
            : sessionID;
          const result = await client.publish({
            sourceSessionID: source,
            topic,
            message: stringFor(parameters, "message"),
            ...toMessageMetadata(parameters as MessageMetadataArguments),
          });
          if (result.keyTaken !== undefined) {
            return toolSuccess(keyTakenText(result, "envoy_publish"), keyTakenDetails(result));
          }
          // The skip is the listener's own delivery: the role lane skips the holder it resolved
          // when that holder is the message's source, and the fanout skips every interest whose
          // session is that source. The session still gets its own publish from its own
          // consumer's relay, so its own publish, and a subagent's, does reach it. Only the
          // role lane, which its holder does not follow, actually goes undelivered: a
          // subagent's source is its parent, so a publish to a role that parent holds is
          // accepted, answers with that holder, and reaches nobody. Only the role case is
          // visible here: a plain topic's answer counts its subscribers and names none, since
          // the stream stores one copy each session's own consumer delivers. The listener's drop
          // of a role message whose holder is its source is the general rule
          // (skills/envoy/references/deliveries.md). A direct envoy_send is unaffected: the
          // agent-subject lane has no such skip.
          // A kept answer reached no session at all, so the echo rule cannot apply to it: the
          // holder it names is the session the resolution read, which never received the message.
          const undelivered =
            result.kept !== true && source !== "" && result.holder === source && inSubagent;
          // The listener sends a message for a kept copy no session took only to the publish's
          // source session, and a subagent whose parent cannot be resolved publishes from none.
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
          // A stopping session claims no role: refused here at once, and again when the move's
          // turn comes, before anything is said, for a call queued before the stop began.
          refuseClaimWhileStopping(role);
          // Read and checked inside the move, so a move landing first is the role this one leaves.
          // The session the move is decided for, read when its turn comes and kept for the
          // refusal below, which the session the host is on by then would misname.
          let target = sessionID;
          let claimAdopted = false;
          const moved = await registrationState.roleMoves.run(
            async (handle) => {
              refuseClaimWhileStopping(role);
              target = sessionID;
              handle.actFor(target);
              requireSessionRoleFor(target, role);
              const held = registrationState.heldRole();
              const moving = held !== undefined && listenerRoleKey(held) !== listenerRoleKey(role);
              // Moving off a role closes every subscription another plugin opened `whileHolding`
              // it, so the session would stop taking that role's notices without being told. The
              // model's tool never does that; the plugin that owns the role moves it by its claim.
              const bound = registrationState.pluginRoleSubjects();
              if (moving && bound.length > 0) {
                throw new Error(
                  `This session holds role ${held}, and ${bound.join(", ")} lasts only while it does; envoy_role_set does not move it to ${role}`
                );
              }
              const claimed = await handle.claimRole(role);
              await registerRoleTopics(handle, target);
              return {
                released: moving ? held : undefined,
                warnings: claimed.claimed ? claimed.warnings : [],
                following: roleTopicFollows.subjects(),
              };
            },
            (refusal) => {
              claimAdopted = refusal.claimAdopted;
            }
          );
          // The move decided nothing, because the session's stop began, or because the session
          // it was decided for stopped being the open one: the tool says so rather than report a
          // role it never took, and says which of the two the listener left behind.
          if (moved === undefined) {
            refuseClaimWhileStopping(role);
            throw sessionLeftDuringClaim(target, role, claimAdopted);
          }
          const { released, warnings, following } = moved;
          // The listener's warnings about the claim, each logged where the claim landed
          // (`claimRole`), go to the agent too: a handover of the replaced session it did not make
          // is something the agent that claimed must know. So does what this session now follows
          // of the topics the deployment names for the role, for as long as it holds it, so the
          // model knows why their messages arrive.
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
          // A listener that names only one of the two states still shows the model one answer:
          // what state the holder is in, and when it was last seen.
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
                // A subagent's instance stored no directory either (`restoreLocalSessionState`
                // never ran for it), so the host's live one answers for it.
                dir: sessionDirectory || context.cwd,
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
          // The stalled sessions are asked for by name: a peer that missed its heartbeats is
          // still running, and a list that leaves it out is read as the peer having died.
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
  if (publishedInterface !== undefined) {
    const { instances } = publishedInterface.roleClaim;
    bridgeInstance = weakClaimBinding(new WeakRef(claimInstance), instances);
    claimBindingFinalizer.register(
      claimInstance,
      { instances, binding: bridgeInstance },
      bridgeInstance
    );
    instances.push(bridgeInstance);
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

/** The topics the caller named, as it named them, or undefined when it named none. */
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
