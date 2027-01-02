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
  publicForm,
  ROLE_TOPIC_PREFIX,
  SHELL_INPUT_CAPABILITY,
  slackTopicChannel,
  topicForms,
  zodSchemaApi,
} from "@legion/contracts";
import { MOVED_ACCEPTED_SEND_REPLY, shellCommandFrom } from "@legion/contracts/agent-stream";
import { ENVOY_PRESENCE_PROTOCOL, type EnvoyPresence } from "@legion/contracts/envoy-native";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { outage } from "@legion/contracts/http-status";
import {
  type BrokerSessionName,
  forgetBrokerSession,
} from "@legion/envoy-client/broker-credential";
import {
  type CloseRefusal,
  type ConsumerDelivery,
  type ConsumerDeliveryHost,
  type ConsumerFrame,
  type ConsumerGapNotice,
  createConsumerDelivery,
  gapNoticeText,
  type RefusalClass,
} from "@legion/envoy-client/consumer-delivery";
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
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
  createDeliveryLedger,
  type DeliveryLedger,
  envoyNoticeText,
  FOLLOW_NOT_SAVED,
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
  type DispatchClientOptions,
  DispatchServiceError,
  DispatchWriteLandedError,
  refusedForGood,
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
  type PathServers,
  REGISTRATION_SETTLE_MS,
  SHUTDOWN_SETTLE_MS,
} from "@legion/envoy-client/envoy-settings";
import {
  hasErrnoCode,
  LoggableError,
  messageFor,
  natsFailureReason,
} from "@legion/envoy-client/errors";
import {
  type DispatchAnswerEnd,
  sendDispatchAnswer,
} from "@legion/envoy-client/host/dispatch-answer";
import {
  type FollowTool,
  followRefusal,
  inboundOffText,
  NO_LONGER_LISTED,
  RefusedFollows,
  type SubscribeAnswer,
  subscribeAnswer,
  type UnsubscribeAnswer,
  unsubscribeAnswer,
} from "@legion/envoy-client/host/follow-answers";
import {
  endedTopics,
  FollowedTopics,
  removalTopics,
} from "@legion/envoy-client/host/followed-topics";
import {
  FOLLOW_CLOCK_ALLOWANCE_MS,
  type Follow,
  isFollowedMail,
  isForMainConversation,
  type StoredMail,
} from "@legion/envoy-client/host/follows";
import { frameIdentity } from "@legion/envoy-client/host/frame-identity";
import { type HeldMessages, heldMessagesOfSessions } from "@legion/envoy-client/host/held-messages";
import {
  decideDelivery,
  type HandledIdentity,
  heldAs,
  isSameAttempt,
  isSameMessage,
  MAY_BE_A_REPEAT,
  mayRepeat,
  repeats,
  STILL_HELD,
  wordsKey,
} from "@legion/envoy-client/host/identity";
import { decideCommand, queuedCommand } from "@legion/envoy-client/host/legacy-takeover";
import {
  type NativeBuild,
  nativeWayServers,
  releasedNative,
  signInOnDemand,
} from "@legion/envoy-client/host/native-build";
import {
  createNativeRegistry,
  type NativeRegistry,
} from "@legion/envoy-client/host/native-registry";
import {
  type BeginCommand,
  COMMAND_LATE_REPLY,
  COMMAND_START_LIMIT_MS,
  isStartLate,
  StartRefusedError,
  type StartWait,
} from "@legion/envoy-client/host/record-delivery";
import {
  gapEvent,
  noticeIdentity,
  type RecordRuntime,
} from "@legion/envoy-client/host/record-runtime";
import type { DeliveryWork, RecordView } from "@legion/envoy-client/host/records";
import { type RecordsOutage, recordsOutage } from "@legion/envoy-client/host/records-outage";
import {
  createRemovals,
  createTopicTurns,
  type OwnRemoval,
  type RemovalHost,
  type RemovalRequest,
  type RemovalResult,
  type Removals,
  removalRequest,
  removeTopics,
  savedRemovals,
  type UnfollowAnswer,
  unfollowRefusal,
} from "@legion/envoy-client/host/removals";
import {
  type PullRequestFollowToRestore,
  pullRequestCloseShown,
  pullRequestReopenSeen,
  restorePullRequestChecks,
  retainedPullRequestCloses,
  retryPullRequestCloses,
  retryUnsavedPullRequestRemoval,
} from "@legion/envoy-client/host/saved-card";
import {
  ASKED_FILE_VAR,
  type SavedFollows,
  savedFollows,
  takeFollowsOfEnvoyAgent,
} from "@legion/envoy-client/host/saved-follows";
import { createSessionInbox } from "@legion/envoy-client/host/session-inbox";
import type {
  HandedOn,
  SessionMailHarness,
  StoppedMessage,
} from "@legion/envoy-client/host/session-mail-host";
import { wishesOnRelay } from "@legion/envoy-client/host/session-mail-news";
import { createToldSilences } from "@legion/envoy-client/host/session-outage";
import type {
  RegistrationAnswer,
  SessionRegistry,
} from "@legion/envoy-client/host/session-registry";
import type {
  NativeRemovalHost,
  NativeSession,
  SessionTransport,
} from "@legion/envoy-client/host/session-transport";
import { noPathYet, relayAlone } from "@legion/envoy-client/host/transport-path";
import type { InboundSubscription } from "@legion/envoy-client/inbound-connection";
import {
  type InboundUnavailable,
  inboundUnavailableNoticeText,
  inboundUnavailableWithTopics,
  UNREACHED_RETRY_TEXT,
} from "@legion/envoy-client/inbound-outage";
import { connectListenerRelay } from "@legion/envoy-client/listener-relay";
import { machineID, machineLabel } from "@legion/envoy-client/machine";
import { systemClock } from "@legion/envoy-client/native/clock";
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
import {
  brokerNatsCredential,
  followNatsCredential,
  keepNatsCredential,
} from "@legion/envoy-client/nats-credential";
import { logNatsOutages } from "@legion/envoy-client/nats-outage";
import {
  pullRequestFollowBase,
  pullRequestMemoryOf,
  pullRequestReopenKey,
} from "@legion/envoy-client/pull-request-view";
import {
  type RegistrationLane,
  type RegistrationSend,
  RegistrationSessionChangedError,
  type RegistrationVisit,
  registrationLane,
  settledWithin,
} from "@legion/envoy-client/registration-lane";
import {
  NoRelaySubjectError,
  RegistrationStoppingError,
  refusedTopicsNoticeText,
  registerWithRelay,
} from "@legion/envoy-client/relay-registration";
import { ServerClock } from "@legion/envoy-client/server-clock";
import {
  handedConfigFile,
  type SessionSettings,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionSettings,
} from "@legion/envoy-client/session-settings";
import {
  createCommandScope,
  SHELL_COMMAND_LIMIT_MS as DEFAULT_SHELL_COMMAND_LIMIT_MS,
  type RunningShellCommand,
} from "@legion/envoy-client/shell-host";
import { postSlackReply } from "@legion/envoy-client/slack-post";
import { openAskAge, sanitizeAskQuestionHead } from "@legion/envoy-client/stale-asks";
import {
  isInboxOrRoleTopic,
  namedShortRegistryRemovals,
  reachesPrivateStreamSubject,
  refusingEmptyTopics,
  registrationTopics,
  registrySubscriptionTopics,
  rememberedTopics,
  replayFollowedSubjects,
  shortKeysForRetry,
  warningsForNamedTopics,
} from "@legion/envoy-client/stream-topics";
import { readTmuxPlace } from "@legion/envoy-client/tmux-place";
import { createTmuxPlaceCache } from "@legion/envoy-client/tmux-place-cache";
import {
  EnvoyToolOperation,
  envoyToolSpecs,
  heldRoleText,
  keyTakenDetails,
  keyTakenText,
  legionRoleStaysText,
  lostRoleText,
  type MessageMetadataArguments,
  parseEnvoyToolArguments,
  publishConfirmationText,
  publishResultDetails,
  sendConfirmationText,
  sessionsOnMachine,
  toMessageMetadata,
} from "@legion/envoy-client/tool-contract";
import { isOperatorCredentialFailure } from "@legion/envoy-client/trade-failure";
import {
  createEnvoyClient,
  EnvoyApiError,
  EnvoyUnreachedError,
  expandSubscriptionTopics,
  holderStateOf,
  type Interest,
  isBusUnanswered,
  isTaskSubagentAddress,
  LATE_ROLE_CLAIM_MS,
  listenerRoleKey,
  mayActOnRoleRecord,
  mergeInterestSources,
  roleClaimMayLand,
  type SubscribeResult,
  taskSubagentAddress,
  taskSubagentParts,
  withoutCredentialOncePerSession,
} from "@legion/envoy-client/transport";
import {
  type AcceptedUserTurnDelivery,
  isUserTurnCandidate,
  type UserTurnRefusal,
} from "@legion/pi-shared/accept-user-turn";
import {
  AgentStreamPublisher,
  type AgentStreamSettingsState,
  type DispatchMessageCardDetails,
  modelReference,
} from "@legion/pi-shared/agent-stream";
import { AgentStreamChildren } from "@legion/pi-shared/agent-stream-children";
import { isHandoffPrompt, isSideTurn } from "@legion/pi-shared/context-request";
import {
  liveContext,
  transcriptPictures,
  withDeliveredPictures,
} from "@legion/pi-shared/delivery-pictures";
import { currentSessionID } from "@legion/pi-shared/dispatch-session-id";
import {
  type AcceptedUserTurn,
  handledAttemptKey,
  handledMessages,
  isTargetedPost,
  MOVED_BTW_REFUSAL,
  MOVED_COMMAND_REFUSAL,
  SHOWN_BEFORE_UPDATE_REFUSAL,
  slashCommandFrom,
  type TypedInputOutcome,
  typedInputReply,
} from "@legion/pi-shared/dispatch-user-turn";
import { hostAgentRegistry } from "@legion/pi-shared/host-agent-registry";
import { withoutHostIntent } from "@legion/pi-shared/host-intent";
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
import { storedTag, stringField } from "@legion/pi-shared/read-once";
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
  acceptUnlessStopped,
  isBeforeStop,
  OMP_STOP_NOT_KNOWN,
  readAttempt,
  returnsLog,
  type ShownAttempt,
  STOP_NOT_SAVED,
  STOP_NOT_SAVED_COMMAND,
  type StoppedUserTurn,
  StopUnreadError,
  stopOutcome,
  tellUnmarkedWithdrawn,
  type UntoldWithdrawals,
  type UntoldWithdrawalsHost,
  untoldStops,
  untoldWithdrawals,
  type WithdrawnAttempts,
  withdrawnNatively,
} from "@legion/pi-shared/stop-told";
import {
  confirmSessionSave,
  hostAgentRoster,
  type LiveAgentSession,
  liveAgentSession,
  type SessionIdentityContext,
  subagentSessionCheck,
} from "@legion/pi-shared/subagent-session";
import { TaskReportStore } from "@legion/pi-shared/task-report-store";
import { toolFailure, toolSuccess } from "@legion/pi-shared/tool-result";
import { connect } from "@nats-io/transport-node";
import type { UserInputBuiltinCommand } from "@oh-my-pi/pi-coding-agent/extensibility/extensions/send-user-input-handler";
import { logger as hostLogger, postmortem, procmgr, VERSION } from "@oh-my-pi/pi-utils";
import { encode } from "@toon-format/toon";
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
};
import {
  type SessionWork as ActorSessionWork,
  type ActorWorkWatch,
  joinActorWork,
  watchActorWork,
} from "../src/actor-work";
import { AdmissionGate, type AdmissionStatus, serveAdmissionSocket } from "../src/admission-socket";
import {
  endsEval,
  PLAN_REREAD_MS,
  runsTodoCommand,
  SessionWork,
  SUBAGENT_LIFECYCLE,
  SUBAGENT_PROGRESS,
} from "../src/agent-stream-work";
import {
  type AskedRole,
  type EndedRoleNote,
  type LeftRole,
  lastRoleNote,
  type OpenRoleNote,
  openRoleNote,
  ROLE_ASKED_ENTRY,
  type RoleAsked,
  roleNoteAfterEnd,
  rolesLeftBefore,
} from "../src/asked-role";
import {
  BORROWED_FOLLOWS_ENTRY,
  type BorrowedFollows,
  borrowedFollows,
  NOTHING_BORROWED,
  ownFollows,
  unlistedFollows,
  withoutFollowed,
} from "../src/borrowed-follows";
import { CARD_DELIVERED_ENTRY, CardAges, readCardTimesAhead } from "../src/card-age";
import {
  CardStoreFullError,
  cardStoreRoot,
  dispatchByPerson,
  isEventCardIdentity,
  STUB_BYTES,
  saveWholeCard,
} from "../src/card-room";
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
  commandReceipts,
  readLateCommandReceipt,
  startedReceipt,
} from "../src/dispatch-command-receipts";
import { withDispatchFirst } from "../src/dispatch-first";
import { sessionDispatchClient } from "../src/dispatch-session";
import {
  childRefusalOf,
  ENDED_SUBAGENT_MAIL_ENTRY,
  EndedSubagentMail,
  type SubagentMessage,
  subagentMailKey,
  subagentMessage,
} from "../src/ended-subagent-mail";
import {
  createWorkerDirectReplyLink,
  reattachWorkerDirectReplyTarget,
  recordEnvoySession,
  resolveEnvoySession,
  resolveSubagentTopicRelay,
  type SubagentTopicFrame,
  type SubagentTopicRelay,
  type SubagentTopicTarget,
  type WorkerDirectReplyLink,
} from "../src/envoy-session";
import { FollowSaves } from "../src/follow-saves";
import { appendOrHold, type HeldEntries, writeHeldEntries } from "../src/held-entries";
import {
  cardIdentity,
  type HandledOutcome,
  isCardTag,
  isUnreadRow,
  newCardTag,
} from "../src/host-records";
import { INBOUND_RESTORED_LINES, INBOUND_UNAVAILABLE_LINES } from "../src/inbound-outage-lines";
import {
  type ControllerWord,
  createMailHarness,
  type MailHarnessHost,
  type PreparedContent,
  type TypedInputEnd,
} from "../src/mail-harness";
import {
  ENVOY_MESSAGE,
  REPLAY_NOTICE_ENTRY,
  replayNotices,
  withRepeatNote,
} from "../src/missed-messages";
import { hostJob } from "../src/omp-job-ends";
import { ompToolDescriber, readToolStartsAhead } from "../src/omp-tool-kinds";
import { opensAsk } from "../src/opens-ask";
import { createPiShellAdapter } from "../src/pi-shell-adapter";
import {
  PROGRAM_SOCKET_VAR,
  type ProgramBeside,
  programBesideAt,
  registryBeside,
  subscribeNoticeBeside,
  unsubscribeBeside,
} from "../src/program-beside";
import { createEntryRuntime, noticeDetails } from "../src/record-runtime";
import { registrationProofStore } from "../src/registration-proof";
import {
  createRegistrationState,
  type DialLimit,
  type RegistrationInput,
  type RegistrationState,
  type RegistrationStateDeps,
  type RoleClaimOutcome,
  type TaskHandle,
} from "../src/registration-state";
import {
  REPLACED_SESSIONS_ENTRY,
  type ReplacedSessions,
  replacedSessionsIn,
} from "../src/replaced-sessions";
import {
  createRoleTopicFollows,
  ROLE_TOPICS_VAR,
  type RoleTopicFollows,
  readRoleTopics,
} from "../src/role-topics";
import { scrubbedHost, scrubbedLogger } from "../src/scrubbed-host";
import { bindServiceRequester } from "../src/service-requester";
import { type SessionInbound, sessionInbound } from "../src/session-inbound";
import { recordBeside, wasOnNative } from "../src/session-record";
import {
  deregisterAndDrain,
  SHUTDOWN_DEADLINE_MS,
  SHUTDOWN_RELEASE_MS,
} from "../src/session-shutdown";
import {
  countedInterval,
  passiveInterval,
  passiveTimeout,
  plainTimers,
} from "../src/session-timers";
import { openSessionWay, relayLease, type SessionWay } from "../src/session-way";
import { sideTurn } from "../src/side-turn";
import { registerStaleAsksStop } from "../src/stale-asks-stop";
import { followBoundMs, startTradeBoundMs } from "../src/start-bound";
import { gatedLogger } from "../src/stop-gates";
import { SubagentInbox, showSubagentNotice } from "../src/subagent-inbox";
import { SubagentTranscripts } from "../src/subagent-transcripts";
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
  replyFailure,
  runtimeTranscriptOrder,
  transcriptEntryId,
  transcriptMessage,
  transcriptMessages,
  USER_TURN_ORIGIN_ENTRY,
  type UserTurnOrigin,
  type UserTurnOriginRecord,
  UserTurnOrigins,
} from "../src/transcript-messages";
import { createTranscriptSources } from "../src/transcript-sources";
import { TypedPictures } from "../src/typed-pictures";
import {
  shellCommandMessage,
  shellCommandMovedReport,
  shellCommandShutdownReport,
} from "../src/typed-shell";
import {
  type CardDelivery,
  type FrameClaim,
  type HandedTurn,
  STOP_SAVE_WAIT_MS,
  type StoppedFrame,
  type TurnClaim,
  UnwrittenFrames,
} from "../src/unwritten-frames";
import { CHECK_IN_MESSAGE, CheckInReminders } from "./check-in-reminders";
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

const encoder = new TextEncoder();
const decoder = new TextDecoder();
const codec = {
  encode: (text: string) => encoder.encode(text),
  decode: (bytes: Uint8Array) => decoder.decode(bytes),
};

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
const FIRST_LIST_WITHIN_MS = 10_000;
const WAY_LEAVES_WITHIN_MS = 5_000;
const RELAY_CONNECTION_CLOSED = "the NATS connection closed";
const DELIVERY_PICTURES_TIMEOUT_MS = 20_000;
const BTW_EVENTS_LIMIT = 1_000;
const LATE_BTW_NOTE =
  "This BTW was asked while this session was not taking messages. It is shown for your " +
  "information only: it runs no side turn and needs no answer. Dispatch shows whether it was " +
  "answered.";
const CONTROLLER_UNMATCHED_REQUEST =
  "The message was not sent: it does not match the request Dispatch stored for this controller.";

function commandReply(
  body: string,
  outcome: DeliveryReplyArgs["command_outcome"]
): DeliveryReplyArgs {
  return {
    body,
    ...(outcome === undefined ? {} : { command_outcome: outcome }),
  };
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

const ROLE_CLAIM_ENTRY = "envoy-role-claim";

const OPEN_ASKS_TIMEOUT_MS = 3_000;

const LEGION_MANAGED_ENTRY = "legion-managed-session";

const ASK_REMINDER_MESSAGE = "dispatch-ask-reminder";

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

class RecordsUnavailableError extends LoggableError {}

function needsOperatorNotice(error: unknown): boolean {
  if (error instanceof RegistrationError) {
    const cause = error.cause;
    if (cause instanceof LoggableError) return isOperatorCredentialFailure(cause.cause);
    if (cause instanceof EnvoyApiError) {
      const status = cause.details.status;
      return status >= 400 && status < 500 && !outage(status);
    }
    return false;
  }
  if (error instanceof InboundError) {
    const loggable = error.cause;
    if (!(loggable instanceof LoggableError)) return false;
    return isOperatorCredentialFailure(loggable.cause);
  }
  return false;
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

const NATIVE_ASK_OFF =
  "Dispatch is set up in this session, so Oh My Pi's ask tool is off: ask a person with `dispatch ask`. If that cannot post the question, ask the person in your reply.";

async function dispatchSetUpInAgentShell(cwd: string): Promise<boolean> {
  const env = Object.fromEntries(Object.entries(process.env).filter(([, value]) => value));
  const session = env.DISPATCH_SESSION_ID;
  if (session === undefined) return false;
  const file = handedConfigFile(env) ?? sessionConfigFile("omp", env);
  const { dispatch } = await sessionDispatchSettings(file, env, {
    cwd,
    session,
    tokenFiles: true,
  });
  return dispatch.enabled || dispatch.error !== null;
}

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
const timedDispatchClient = async (
  ms: number,
  session: () => string = currentSessionID,
  prefer: { readonly brokerFirst?: boolean } = {}
) =>
  (
    await sessionDispatchClient(
      CONFIG_FILE,
      process.cwd(),
      { deadlineMs: ms },
      session,
      PI_ENVOY_USER_AGENT,
      prefer
    )
  )?.client;
const ownDispatchClient = (ms: number, session: () => string) =>
  timedDispatchClient(ms, session, { brokerFirst: true });

const scrubbedHostLogger = scrubbedLogger(hostLogger);

const serviceRequesterUnnamed = bindServiceRequester();
if (serviceRequesterUnnamed !== undefined) {
  scrubbedHostLogger.warn(
    "envoy: OMP_SERVICE_REQUESTER cannot name this process, so agent-secrets-helper signs for none of the services Oh My Pi's service broker runs for this session",
    { detail: messageFor(serviceRequesterUnnamed) }
  );
}

interface FollowRelease
  extends Pick<OwnRemoval, "topics">,
    Partial<Pick<OwnRemoval, "shortKeys" | "isFollowed" | "cleared">> {
  readonly warnings?: { readonly failed: string; readonly what: string };
}

interface FollowReleased extends RemovalResult {
  readonly error?: unknown;
}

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

interface AgentStreamStopReply {
  readonly send: (answer: Uint8Array) => void;
}

interface AgentStreamOrder {
  readonly stopsUnanswered: boolean;
  readonly data: Uint8Array;
  readonly reply: AgentStreamStopReply | undefined;
  readonly isCurrent: () => boolean;
  readonly canAnswer: () => boolean;
}

interface AgentStreamView {
  isFirstWatch: boolean;
}

const refusedOutcome = (reason: string): HandledOutcome => ({
  kind: "refused",
  shown: false,
  reason,
});

const failedOutcome = (reason: string): HandledOutcome => ({
  kind: "failed",
  shown: false,
  reason,
});

const COMMAND_NOT_KNOWN_REPLY =
  "This session cannot tell whether the command ran before, so its result is unknown. Pi did not run it now. Ask the session first, since it may have the output. To run the command again, send it as a new message.";

class FrameReturnedError extends Error {
  constructor(readonly refusal: RefusalClass) {
    super("the frame went back to the stream");
  }
}

class CommandLateError extends Error {
  override readonly name = "CommandLateError";

  constructor() {
    super("the session could not start the command in time");
  }
}

interface HandledFrame extends Omit<ConsumerFrame, "done"> {
  readonly savedKind: Promise<string | undefined>;
  complete(outcome: HandledOutcome): void;
  correct(told: Promise<HandledOutcome>): void;
}

interface RelayDeliveryClaim extends TurnClaim {
  releaseReservation(): void;
  handoff(work: () => Promise<void>): Promise<void>;
}

const relayClaims = new WeakSet<FrameClaim>();

const WITHDRAWN_UNHANDED = "a Stop withdrew the message before Oh My Pi took it";

type CommandKind = "shell" | "slash";
type StartCommand = (kind: CommandKind, text: string) => Promise<void>;

type ControllerRequest =
  | { readonly kind: "found"; readonly whole: WholeBody }
  | { readonly kind: "refused"; readonly error: string }
  | { readonly kind: "later"; readonly error: unknown };

interface ShellTurnEnd {
  readonly report: string;
  readonly outcome: "ran" | "refused" | "not_sent";
  readonly failure?: string;
}

interface HandoffAcceptance extends AcceptedUserTurnDelivery {
  readonly resumed?: true;
}

interface FrameCommand {
  readonly isCommand: boolean;
  readonly start: StartCommand;
}

interface MovableBtw {
  readonly delivery: DispatchDelivery;
  readonly file: string;
}

type PossibleRepeat = "no" | "until-read" | "yes";

interface PendingDispatchInput {
  readonly address: CommandAddress;
  readonly cancellation: AbortController;
  readonly withdrawn: Promise<undefined>;
  readonly claim: RelayDeliveryClaim;
  readonly identity: HandledIdentity;
  readonly delivery: DispatchDelivery;
  readonly work: DeliveryWork<unknown>;
  mayBeRepeat: PossibleRepeat;
  isShell: boolean;
  startWait: StartWait;
  state: "reserved" | "accepted" | "handed";
  takeEnded?: () => void;
}

type AgentStreamTurn = {
  readonly id: string;
  readonly session: string;
  stop?: {
    readonly replies: (AgentStreamStopReply & { readonly expiresAt: number })[];
    withdrawn: () => WithdrawnAttempts;
    openWithdrawals: number;
    hasEnded: boolean;
    timer?: NodeJS.Timeout;
    failure?: string;
  };
};

function isBeingStopped({ stop }: AgentStreamTurn): boolean {
  return stop !== undefined && stop.failure === undefined;
}

function abortFailure(error: unknown): string {
  const reason = `Oh My Pi's abort failed: ${messageFor(error)}`;
  let end = 0;
  let chars = 0;
  for (const char of reason) {
    if (chars === AGENT_STREAM_LIMITS.stopReasonChars) break;
    end += char.length;
    chars += 1;
  }
  return reason.slice(0, end);
}

interface EnvoyExtensionState {
  shuttingDown: boolean;
  connection: SessionInbound | undefined;
  stopInboundKeeper: () => void;
  sessionDirectory: string;
  sessionID: string;
  recordedSessionKey: string | undefined;
  extraTick: (() => void) | undefined;
  announced:
    | {
        readonly from: string;
        readonly reason: SessionSwitchReason | undefined;
      }
    | undefined;
  runUnderAnnouncement: EnvoyExtensionState["announced"];
  activeSessionContext: SessionContext | undefined;
  askAwareness: AskAwarenessState;
  awarenessGeneration: number;
  settledDuringCheck: AskSettle | undefined;
  askCheckAbort: AbortController | undefined;
  legionManagedTranscript: boolean;
  heldEntries: HeldEntries;
  olderCommands: ReadonlyMap<string, CommandReceipt>;
  stopDirectRosterWatch: (() => void) | undefined;
  hasRelayedSubagentTopics: boolean;
  shortRegistry: { sessionID: string; keys: Map<string, string> } | undefined;
  relay: Relay | undefined;
  listReadFor: RegistrationVisit | undefined;
  stoppedRelay: Relay | undefined;
  openingRecords: RecordRuntime | undefined;
  topicsUnreadOf: string | undefined;
  releasedStart:
    | { readonly sessionID: string; readonly opened: Promise<string | undefined> }
    | undefined;
  way: SessionWay | undefined;
  nativeMail: NativeMail | undefined;
  readonly nativeSessions: Set<string>;
  listenerAdvertisedSubagentDirect: boolean;
  passFailure:
    | { readonly sessionID: string; readonly text: string; readonly error: unknown }
    | undefined;
  unsubscribeRuntime: (() => void) | undefined;
  agentStreamControl: InboundSubscription | undefined;
  agentStreamControlSession: string;
  agentStreamCommandsRefreshedOnWatchAt: number;
  agentStreamViewerAttached: boolean;
  agentStreamTurn: AgentStreamTurn | undefined;
  lastHeard: string;
  parentTopicRelay: SubagentTopicRelay | undefined;
  subagentID: string;
  subagentContext: SessionContext | undefined;
  workerDirectReply: WorkerDirectReplyLink | undefined;
  /** When input last reached this session, on `process.hrtime.bigint()`'s clock. */
  lastInputAt: bigint | undefined;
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
    heldEntries: new Map(),
    olderCommands: new Map<string, CommandReceipt>(),
    stopDirectRosterWatch: undefined,
    hasRelayedSubagentTopics: false,
    shortRegistry: undefined,
    relay: undefined,
    listReadFor: undefined,
    stoppedRelay: undefined,
    openingRecords: undefined,
    topicsUnreadOf: undefined,
    releasedStart: undefined,
    way: undefined,
    nativeMail: undefined,
    nativeSessions: new Set(),
    listenerAdvertisedSubagentDirect: false,
    passFailure: undefined,
    unsubscribeRuntime: undefined,
    agentStreamControl: undefined,
    agentStreamControlSession: "",
    agentStreamCommandsRefreshedOnWatchAt: -Infinity,
    agentStreamViewerAttached: false,
    agentStreamTurn: undefined,
    lastHeard: "",
    parentTopicRelay: undefined,
    subagentID: "",
    subagentContext: undefined,
    workerDirectReply: undefined,
    lastInputAt: undefined,
  };
}

interface EnvoyExtensionSetup {
  readonly nativePath: NativeBuild;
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
  readonly program: ProgramBeside | undefined;
  readonly startNotice: string;
  readonly askNudge: SessionSwitchSetting;
  readonly admission: AdmissionGate;
}

interface EnvoyExtensionLater {
  typedPictures: TypedPictures;
  cardWake: CardWake;
  checkIns: CheckInReminders;
  unwritten: UnwrittenFrames;
  leaveSubagentTopics: () => void;
  undoPendingFollows: () => void;
  pendingFollowSubjects: () => {
    readonly undone: readonly string[];
    readonly owed: readonly string[];
  };
  moveOwnFollows: (isContinued: boolean) => void;
  PASS_AFTER_DIAL_MS: number;
  unanswered: Set<SessionInbound>;
  disconnected: WeakSet<SessionInbound>;
  transcriptSessionID: () => string | undefined;
  ledger: DeliveryLedger | undefined;
  relayOpen: (owner: SubagentMailOwner) => boolean;
  closedRelayRefusal: () => CloseRefusal;
  renewRelayEpoch: () => void;
  commandKind: (body: string) => "shell" | "slash" | undefined;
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
  settleAgentStreamTurn: (unseen?: string) => void;
  agentStreamWork: SessionWork;
  rereadPlanSoon: (context: SessionContext) => void;
  hostSessionID: () => string;
  sessionOpen: (id: string) => boolean;
  roleTopicFollows: RoleTopicFollows;
  registrationState: RegistrationState;
  deregisterSession: (id: string, settleMs?: number, endsAt?: number) => Promise<void>;
  inboundOutage: InboundUnavailable;
  registrations: RegistrationLane<RegistrationAnswer>;
  registerSession: () => Promise<RegistrationAnswer>;
  pathMoved: (context: SessionContext) => Promise<void>;
  ensureHeartbeat: (context: SessionContext) => void;
  /** Takes the topics that the agent followed by itself off what is there only for a role or a subagent. */
  followedByItself: (records: RecordRuntime, followed: readonly string[]) => Promise<void>;
  transcriptRoleRecord: (branch: readonly unknown[]) => RoleClaimEntry["data"] | undefined;
  sharedInterestTurns: Map<string, Promise<void>>;
  inTopicTurns: <T>(
    topics: readonly string[],
    subscribe: () => Promise<T>,
    turns?: Map<string, Promise<void>>,
    saves?: FollowSaves
  ) => Promise<T>;
  makeSubagentTopicRelay: (parentID: string) => SubagentTopicRelay;
  removeSubagentTopics: (
    target: SubagentTopicTarget,
    topics: readonly string[]
  ) => Promise<string[]>;
  releaseSubagentInterests: (
    parentID: string,
    topics: readonly string[],
    saves?: FollowSaves
  ) => Promise<void>;
  releaseEndedSubagent: (topic: string) => void;
  nameDirectSubagent: (route: DirectSubagent) => void;
  subagentInbox: SubagentInbox;
  carriesSession: (reason: SessionSwitchReason | undefined) => boolean;
  admission: {
    readonly started: (context: SessionContext, subagent: boolean) => Promise<void>;
    readonly switched: (context: SessionContext) => void;
    readonly stopped: () => void;
  };
  armAskAwarenessForPersonInput: (
    context: SessionContext | undefined,
    expectedSession?: string
  ) => Promise<void>;
  execute: (
    operation: EnvoyToolOperation,
    rawParameters: Record<string, unknown>,
    context: SessionContext,
    signal: AbortSignal | undefined,
    closedCard?: {
      readonly issuedAt: number | undefined;
      readonly isPending?: (() => Promise<boolean>) | undefined;
    }
  ) => Promise<ToolResult>;
}

async function dispatchConfigForSession(session: BrokerSessionName): Promise<ActiveDispatchConfig> {
  const resolution = (
    await sessionDispatchSettings(CONFIG_FILE, process.env, {
      cwd: process.cwd(),
      session,
      namesPath: true,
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

const processCommands = new Map<string, RunningShellCommand>();

export default async function envoyExtension(
  hostApi: PiApi,
  nativePath: NativeBuild = releasedNative
): Promise<void> {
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
  const later = {} as EnvoyExtensionLater;
  const atStart = await sessionSettings(CONFIG_FILE, process.env, {
    cwd: process.cwd(),
    session: currentSessionID,
    relayAlone: relayAlone({
      tell(text) {
        if (!vars.shuttingDown) later.unwritten.sendNotice(envoyNoticeText({ notice: text }));
      },
      async wasNative() {
        const manager = vars.activeSessionContext?.sessionManager;
        return manager !== undefined && (await wasOnNative(manager));
      },
      waits: false,
    }),
  });
  const { envoy } = atStart;
  const dispatchConfigFor = (session: BrokerSessionName) => dispatchConfigForSession(session);
  const inbound = envoy.enabled && !("off" in envoy.inbound);
  const program =
    envoy.enabled && "off" in envoy.inbound && envoy.inbound.chosen === true
      ? programBesideAt(process.env[PROGRAM_SOCKET_VAR] ?? "")
      : undefined;
  const startNotice = atStart.notice ?? "";
  const askNudgeRead = askNudgeSettingFor();
  const askNudge = askNudgeRead instanceof Promise ? await askNudgeRead : askNudgeRead;
  const setup: EnvoyExtensionSetup = {
    nativePath,
    pi,
    logger,
    notify,
    publishedInterface,
    atStart,
    envoy,
    dispatchConfigFor,
    inbound,
    program,
    startNotice,
    askNudge,
    admission: new AdmissionGate((error) =>
      logger.warn("envoy: turn admission could not hold or let go", { error: messageFor(error) })
    ),
  };
  const askNudgeSettingsPart = installAskNudgeSettings(setup);
  const envoyClientPart = installEnvoyClient(setup, vars);
  const askAwarenessPart = installAskAwareness(vars);
  const legionManagedPart = installLegionManaged(vars);
  later.checkIns = new CheckInReminders({
    pi,
    logger,
    ownDispatchClient,
    cardDelivery: () => later.cardWake.deliveryFor(false, vars.activeSessionContext),
    ...legionManagedPart,
  });
  const dispatchTurnsAndAsksPart = installDispatchTurnsAndAsks(setup, vars);
  const markLegionManagedPart = installMarkLegionManaged({ ...setup, ...envoyClientPart }, vars);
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
  const writtenMessagesPart = installWrittenMessages(setup);
  const unwrittenFramesPart = installUnwrittenFrames(
    { ...setup, ...dispatchReplyPart, ...cardsPart },
    vars,
    later
  );
  const personTurnsPart = installPersonTurns(
    {
      ...setup,
      ...dispatchTurnsAndAsksPart,
      ...inboundDialPart,
      ...dispatchReplyPart,
      ...unwrittenFramesPart,
    },
    vars,
    later
  );
  const controllerRequestsPart = installControllerRequests(
    { ...setup, ...inboundDialPart, ...dispatchReplyPart, ...personTurnsPart },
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
      ...envoyClientPart,
      ...legionManagedPart,
      ...shownPicturesPart,
      ...inboundDialPart,
      ...dispatchReplyPart,
      ...cardsPart,
      ...writtenMessagesPart,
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
      ...agentStreamPublishersPart,
      ...hostSessionPart,
    },
    vars,
    later
  );
  const dispatchTitlePart = installDispatchTitle(setup);
  const mailHarnessPart = installMailHarness(
    {
      ...setup,
      ...shownPicturesPart,
      ...inboundDialPart,
      ...dispatchReplyPart,
      ...unwrittenFramesPart,
      ...personTurnsPart,
      ...controllerRequestsPart,
      ...deliveryPart,
    },
    vars,
    later
  );
  const sessionWaysPart = installSessionWays(
    {
      ...setup,
      ...envoyClientPart,
      ...inboundDialPart,
      ...unwrittenFramesPart,
      ...personTurnsPart,
      ...deliveryPart,
      ...agentStreamPart,
      ...registrationPart,
      ...mailHarnessPart,
    },
    vars,
    later
  );
  const reconcilePart = installReconcile(
    {
      ...setup,
      ...envoyClientPart,
      ...sessionRestorePart,
      ...dispatchSessionPart,
      ...inboundDialPart,
      ...dispatchReplyPart,
      ...unwrittenFramesPart,
      ...deliveryPart,
      ...agentStreamPublishersPart,
      ...agentStreamPart,
      ...registrationPart,
      ...sessionWaysPart,
      ...dispatchTitlePart,
    },
    vars,
    later
  );
  const roleClaimBridgePart = installRoleClaimBridge(
    {
      ...setup,
      ...markLegionManagedPart,
      ...inboundDialPart,
      ...deliveryPart,
      ...hostSessionPart,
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
      ...sessionWaysPart,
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
    {
      ...setup,
      ...cardsPart,
      ...agentStreamPart,
      ...envoyToolsAndCardTimesPart,
    },
    vars
  );
  const runHooksPart = installRunHooks(
    {
      ...setup,
      ...askNudgeSettingsPart,
      ...askAwarenessPart,
      ...legionManagedPart,
      ...dispatchTurnsAndAsksPart,
      ...dispatchSessionPart,
      ...cardsPart,
      ...writtenMessagesPart,
      ...unwrittenFramesPart,
      ...agentStreamPart,
      ...dispatchTitlePart,
      ...subagentRelaysPart,
    },
    vars,
    later
  );
  installAdmissionSocket(
    {
      ...setup,
      ...inboundDialPart,
      ...unwrittenFramesPart,
      ...runHooksPart,
      ...subagentRelaysPart,
    },
    vars,
    later
  );
  installEnvoyToolExecute(
    {
      ...setup,
      ...envoyClientPart,
      ...markLegionManagedPart,
      ...inboundDialPart,
      ...deliveryPart,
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
  const { logger, envoy, program } = scope;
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
  const inbound = active?.settings.inbound;
  const brokerServers = nativeWayServers(inbound);
  const lacksRelay = (): boolean => brokerServers !== undefined && vars.way?.relay === undefined;
  const beside = program && registryBeside(program, () => vars.sessionID);
  const sessionRegistry = (): SessionRegistry => {
    if (beside !== undefined) return beside;
    if (!lacksRelay()) return requireEnvoy().client;
    const native = nativeOf(vars);
    if (native === undefined) throw withoutPath(vars);
    return native.registry;
  };
  const passDeadlineMs = (): number => active?.settings.passDeadlineMs ?? MIN_PASS_DEADLINE_MS;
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
  const inbox = createSessionInbox();

  return {
    serverClock,
    active,
    requireEnvoy,
    brokerServers,
    lacksRelay,
    sessionRegistry,
    passDeadlineMs,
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
    Promise<AcceptedUserTurnDelivery | StoppedUserTurn | undefined>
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

function installMarkLegionManaged(
  scope: EnvoyExtensionSetup & EnvoyClientPart,
  vars: EnvoyExtensionState
) {
  const { pi, continuedBy } = scope;
  const markLegionManagedSession = (targetSessionID: string): void => {
    legionRoleClaimBridge().managedSessions.add(targetSessionID);
    if (vars.legionManagedTranscript || vars.shuttingDown) return;
    vars.legionManagedTranscript = true;
    appendOrHold(
      (customType, data) => pi.appendEntry(customType, data),
      vars.heldEntries,
      targetSessionID,
      LEGION_MANAGED_ENTRY,
      { session_id: targetSessionID }
    );
  };

  const legionRoles = new Map<string, string>();
  const noteLegionRole = (targetSessionID: string, role: string): void => {
    legionRoles.set(targetSessionID, role);
  };
  const refuseLegionRoleMove = (targetSessionID: string, role: string): void => {
    const given = continuedBy(targetSessionID)
      .map((id) => legionRoles.get(id))
      .find((known) => known !== undefined);
    if (given === undefined || listenerRoleKey(given) === listenerRoleKey(role)) return;
    throw new Error(legionRoleStaysText(given));
  };

  return { markLegionManagedSession, noteLegionRole, refuseLegionRoleMove };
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
  scope: Pick<AskAwarenessPart, "abortSelfCheck"> & {
    readonly vars: EnvoyExtensionState;
  }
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
  vars.olderCommands = commandReceipts(entries, vars.sessionID);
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
  const { logger, recordOwner, continues, abortSelfCheck, notedSessionIDs, markPicturesShown } =
    scope;
  const undoPendingFollows: EnvoyExtensionLater["undoPendingFollows"] = (...args) =>
    later.undoPendingFollows(...args);
  const moveOwnFollows: EnvoyExtensionLater["moveOwnFollows"] = (...args) =>
    later.moveOwnFollows(...args);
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
      undoPendingFollows();
      const continuing =
        previousSessionID === "" || continues.get(vars.sessionID) === previousSessionID;
      moveOwnFollows(continuing);
      if (!continuing) later.inboundOutage.sessionChanged();
      later.leaveSubagentTopics();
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
    let read: readonly unknown[] | undefined;
    const readBranch = () => (read ??= context.sessionManager.getBranch?.() ?? []);
    later.agentStreamWork.restore(readBranch, starting || previousSessionID !== vars.sessionID);
    const branch = readBranch();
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
    later.ledger?.restore({ ledger: [] });
    later.unwritten.restoreNotices(replayNotices(entries));
    markPicturesShown(shownPictures(vars.sessionID), transcriptPictures(live));
    if (previousSessionID !== vars.sessionID) {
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
  pi.on("resources_discover", async () => ({
    skillPaths: [envoySkillsDirectory()],
  }));
}

function installInboundDial(
  scope: EnvoyExtensionSetup & EnvoyClientPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const { pi, logger, notify, requireEnvoy, lacksRelay, passDeadlineMs } = scope;
  const renewRelayEpoch: EnvoyExtensionLater["renewRelayEpoch"] = (...args) =>
    later.renewRelayEpoch(...args);
  registerEnvoyMessageRenderer(pi);

  const requireInbound = () => {
    const { inbound } = requireEnvoy().settings;
    if ("off" in inbound) {
      throw new LoggableError(inboundOffText(inbound.off));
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
    const { way } = vars;
    const relay = way?.relay;
    const tokens = relay?.tokens;
    const natsCredential =
      way === undefined || tokens === undefined
        ? inbound.natsCredential
        : ({
            kind: "broker",
            broker: brokerNatsCredential(process.env, way.sessionID, undefined, undefined, tokens),
          } as const);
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
        servers: relay?.servers.urls ?? inbound.natsUrls,
        name: clientConnectionName(`omp-${vars.sessionID || "unknown"}`, connectionBuild()),
        credential: natsCredential,
      }),
      {
        ...plan,
        budgetMs: natsDialBudget(left, later.PASS_AFTER_DIAL_MS, plan),
      },
      {
        ...standIn?.waits,
        firstBoundMs: left,
        stopped: () => vars.shuttingDown || limit?.stopped() === true,
        credential: natsCredential,
        onTokenDropped: (_error, attempt) =>
          logger.warn(`envoy: NATS dial ${attempt}: ${NATS_DIAL_TOKEN_DROPPED}`),
        onRetry: (error, delayMs, attempt) => {
          logger.warn(
            `envoy: NATS dial ${attempt} failed (${natsFailureReason(error)}); dialing again in ${delayMs} ms, unless the pass stops or runs out of time first`
          );
          limit?.redialed?.();
        },
      }
    );
    return sessionInbound(nats, {
      name: "NATS connection",
      liveView: true,
      follow: async (followMs) => {
        if (broker !== undefined) await followNatsCredential(nats, broker, followMs);
      },
      keep: () => {
        const log = (text: string): void => logger.warn(`envoy: ${text}`);
        const stopOutages = logNatsOutages(nats, { session: () => vars.sessionID, log });
        if (broker === undefined) return stopOutages;
        const warn = (text: string): void => {
          log(text);
          notify(vars.activeSessionContext, `envoy: ${text}`, "warning");
        };
        const stopKeeper = keepNatsCredential(nats, broker, warn, log);
        return () => {
          stopOutages();
          stopKeeper();
        };
      },
    });
  };

  const ensureConnection = async (
    dial: () => Promise<SessionInbound> = dialInbound
  ): Promise<SessionInbound> => {
    if (vars.connection?.isClosed() === false) return vars.connection;
    if (lacksRelay()) throw new LoggableError(NO_RELAY);
    const dialled = await dial();
    if (vars.shuttingDown || vars.connection?.isClosed() === false) {
      await dialled.close().catch(() => {});
      if (!vars.shuttingDown && vars.connection?.isClosed() === false) return vars.connection;
      throw new LoggableError(
        `the session shut down while its ${dialled.name} was being opened; the connection it opened was closed`
      );
    }
    vars.connection = dialled;
    vars.way?.relay?.connection(true);
    later.checkIns.connected();
    void watchReconnects(dialled);
    vars.stopInboundKeeper();
    vars.stopInboundKeeper = dialled.keep();
    return vars.connection;
  };

  const disconnected = new WeakSet<SessionInbound>();
  later.disconnected = disconnected;

  const watchReconnects = async (watched: SessionInbound): Promise<void> => {
    void watched.closed().then(() => {
      if (vars.connection === watched) vars.way?.relay?.connection(false);
    });
    try {
      for await (const status of watched.status()) {
        if (vars.connection !== watched) return;
        if (status.type === "disconnect") {
          disconnected.add(watched);
          vars.way?.relay?.connection(false);
        }
        if (status.type !== "reconnect") continue;
        later.checkIns.connected();
        disconnected.delete(watched);
        vars.way?.relay?.connection(true);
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
  const postReply = async (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    replySessionID: string,
    client?: DispatchClientOptions
  ): Promise<void> => {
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
        PI_ENVOY_USER_AGENT,
        client
      );
    } catch (error) {
      if (error instanceof DispatchWriteLandedError) {
        logger.warn("envoy: a reply landed on Dispatch, which gave no copy of its answer", {
          resource: delivery.resource,
          id: delivery.id,
          attempt: delivery.attempt,
          error: error.message,
        });
      }
      throw error;
    }
  };
  const postDispatchReply = async (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    replySessionID: string
  ): Promise<void> => {
    try {
      await postReply(delivery, result, replySessionID);
    } catch (error) {
      if (!(error instanceof DispatchWriteLandedError)) throw error;
    }
  };

  const typedPictures = new TypedPictures();
  later.typedPictures = typedPictures;
  pi.on("input", async (event, context) => {
    vars.lastInputAt = process.hrtime.bigint();
    later.cardWake.noteIfIdle(context);
    later.unwritten.handNotices();
    if (runsTodoCommand(event.text)) later.rereadPlanSoon(context);
    if (event.source !== "extension") return undefined;
    const images = typedPictures.handOver(event.text);
    return images === undefined ? undefined : { images: [...(event.images ?? []), ...images] };
  });

  const stopping = new AbortController();
  const sessionsAwaited = new Map<string, PromiseWithResolvers<void>>();
  const untilOpen = async (session: string): Promise<void> => {
    while (!sessionOpen(session)) {
      stopping.signal.throwIfAborted();
      const back = sessionsAwaited.get(session) ?? Promise.withResolvers<void>();
      sessionsAwaited.set(session, back);
      await back.promise;
    }
  };
  const sessionBack = (session: string): void => {
    sessionsAwaited.get(session)?.resolve();
    sessionsAwaited.delete(session);
  };
  const stopAnswers = (): void => {
    stopping.abort(new Error("the process is stopping"));
    for (const session of [...sessionsAwaited.keys()]) sessionBack(session);
  };
  const sendAnswer = (
    delivery: DispatchDelivery,
    session: string,
    result: DeliveryReplyArgs
  ): Promise<DispatchAnswerEnd> =>
    sendDispatchAnswer({
      delivery,
      result,
      post: (client) => postReply(delivery, result, session, client),
      signal: stopping.signal,
      tell: async ({ id, text, beforeRecord }) => {
        if (beforeRecord) await untilOpen(session);
        if (vars.shuttingDown || !sessionOpen(session)) {
          throw new Error("the session that Dispatch's refusal concerns is closed");
        }
        if (!later.unwritten.sendNotice(text, id)) {
          throw new Error("the session could neither show nor save the notice");
        }
      },
      log: (line) => logger.warn(`envoy: ${line}`),
    });

  return { postReply, postDispatchReply, sendAnswer, sessionBack, stopAnswers, typedPictures };
}

type DispatchReplyPart = ReturnType<typeof installDispatchReply>;

function keepWholeCard(
  logger: EnvoyExtensionSetup["logger"],
  sessionID: string,
  identity: HandledIdentity,
  text: string
): string | undefined {
  try {
    const file = saveWholeCard(
      cardStoreRoot(),
      sessionID,
      identity.eventId ?? createHash("sha256").update(text).digest("hex"),
      text,
      undefined,
      isEventCardIdentity(identity) ? "event" : "message"
    );
    return Buffer.byteLength(JSON.stringify(file)) <= STUB_BYTES / 2
      ? file
      : `${basename(dirname(dirname(file)))}/${basename(dirname(file))}/${basename(file)} under the system temporary directory`;
  } catch (error) {
    if (error instanceof CardStoreFullError) throw error;
    logger.warn("envoy: a cut card could not be saved whole", {
      sessionID,
      eventID: identity.eventId,
      error: messageFor(error),
    });
    return undefined;
  }
}

function installCards(
  scope: EnvoyExtensionSetup & EnvoyClientPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const { pi, logger, publishedInterface, serverClock, admission } = scope;
  const hostSessionID: EnvoyExtensionLater["hostSessionID"] = (...args) =>
    later.hostSessionID(...args);
  const sessionOpen: EnvoyExtensionLater["sessionOpen"] = (...args) => later.sessionOpen(...args);
  const cardWake = new CardWake({
    now: () => Date.now(),
    sendMessage: (message, options) => {
      const session = hostSessionID();
      const isLeft = (): boolean => vars.shuttingDown || hostSessionID() !== session;
      void admission
        .admit(() => (isLeft() ? undefined : pi.sendMessage(message, options)))
        .catch((error: unknown) =>
          logger.warn("envoy: Oh My Pi refused the wake for unread Envoy messages", {
            error: messageFor(error),
          })
        );
    },
    startupTurn: () => publishedInterface?.startupTurn,
    isOwnSession: (session) => sessionOpen(session),
    startupTurnCapMs: startupTurnCap(process.env, (text) => logger.warn(`envoy: ${text}`)),
    record: cardWakeRecord(process.env),
    cardTypes: [ENVOY_MESSAGE, CHECK_IN_MESSAGE],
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
    identity: HandledIdentity,
    dispatchMessageId: string | undefined,
    tag: string | undefined
  ): void | Promise<void> => {
    const known = {
      ...ledgerIdentity({
        event_id: identity.eventId,
        dedupe_key: identity.dedupeKey,
        source: identity.source,
        source_event_id: identity.sourceEventId,
      }),
      envoyIdentity: identity,
      ...(deliverAs === "notice" ? LOCAL_ENVOY_NOTICE : {}),
      ...(dispatchMessageId === undefined
        ? {}
        : ({ dispatchMessageId } satisfies DispatchMessageCardDetails)),
    };
    const { details, ...options } =
      deliverAs === "inert" || deliverAs === "notice"
        ? {
            details: { handOver: "inert" } satisfies Pick<EnvoyCardMarker, "handOver">,
            deliverAs: "steer" as const,
            triggerTurn: false,
          }
        : cardWake.deliveryFor(deliverAs === "aside", vars.activeSessionContext);
    const message = {
      customType: ENVOY_MESSAGE,
      content,
      display: true,
      details: { ...known, ...details },
      ...(tag === undefined ? {} : { tag }),
    };
    return pi.sendMessage(message, options);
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

  const cardNotShown = (card: string, identity: HandledIdentity): void => {
    logger.warn("envoy: a card was not shown here; the session it names is closed", {
      addressed: card,
      eventID: identity.eventId,
      open: vars.sessionID,
    });
  };

  return { cardWake, cardAges, handCard, hostSettled, cardNotShown };
}

type CardsPart = ReturnType<typeof installCards>;

function installWrittenMessages(scope: EnvoyExtensionSetup) {
  const { logger } = scope;
  const settleWritten = (session: string, writing: Promise<void>): void => {
    writing.catch((error: unknown) => {
      logger.warn("envoy: a written message could not be settled", {
        error: messageFor(error),
        sessionID: session,
      });
    });
  };

  return { settleWritten };
}

type WrittenMessagesPart = ReturnType<typeof installWrittenMessages>;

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

type KeyedPost = (
  identity: HandledIdentity,
  error: string,
  post: (key: string) => Promise<void>
) => Promise<void>;

function stopNoticePoster(): KeyedPost {
  const refusals = new Map<string, number>();
  return async (identity, error, post) => {
    const name = JSON.stringify([wordsKey(identity), error]);
    const refused = refusals.get(name) ?? 0;
    const key = createHash("sha256").update(`stop-notice:${refused}:${name}`).digest("hex");
    try {
      await post(key);
    } catch (failure) {
      if (refusedForGood(failure)) refusals.set(name, refused + 1);
      throw failure;
    }
  };
}

async function tellStoppedTurn(
  scope: Pick<DispatchReplyPart, "postDispatchReply"> & {
    readonly vars: EnvoyExtensionState;
    readonly commandKind: EnvoyExtensionLater["commandKind"];
    readonly postKeyed: KeyedPost;
    readonly identity: HandledIdentity;
    readonly delivery: DispatchDelivery;
    readonly stopped: string;
    readonly withdrawn: boolean;
    readonly isCard: boolean;
  }
): Promise<HandledOutcome> {
  const { postDispatchReply, postKeyed, vars, commandKind, identity, delivery } = scope;
  const { stopped, withdrawn, isCard } = scope;
  const records = recordsFor({ vars, session: stopped });
  if (records === undefined) throw new Error("the records of its session are closed");
  if (!withdrawn && !isCard) {
    const placed = await records.shown(identity);
    if (placed !== undefined) return placed;
  }
  const error = !withdrawn
    ? OMP_STOP_NOT_KNOWN
    : commandKind(delivery.body) === undefined
      ? STOP_NOT_SAVED
      : STOP_NOT_SAVED_COMMAND;
  await postKeyed(identity, error, (key) => postDispatchReply(delivery, { error, key }, stopped));
  return { kind: "stop-not-known", shown: false, answer: records.answered(delivery) };
}

function installUnwrittenFrames(
  scope: EnvoyExtensionSetup & DispatchReplyPart & CardsPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    envoy,
    postDispatchReply,
    typedPictures,
    handCard,
    hostSettled,
    cardNotShown,
  } = scope;
  const matchStreamTurn: EnvoyExtensionLater["matchStreamTurn"] = (...args) =>
    later.matchStreamTurn(...args);
  const hostSessionID: EnvoyExtensionLater["hostSessionID"] = (...args) =>
    later.hostSessionID(...args);
  const commandKind: EnvoyExtensionLater["commandKind"] = (...args) => later.commandKind(...args);
  const postKeyed = stopNoticePoster();
  const unwritten = new UnwrittenFrames({
    sessionID: () => vars.sessionID,
    hostIsOn: (card) => !vars.shuttingDown && hostSessionID() === card,
    settled: hostSettled,
    scheduleHandBack: (run) => {
      const context = vars.activeSessionContext;
      if (vars.shuttingDown || !envoy.enabled || context === undefined) return undefined;
      return countedInterval(context, run, envoy.heartbeatMs);
    },
    admitsTurns: () => !vars.shuttingDown && !scope.admission.closed,
    recordsAnswer: () => recordsFor({ vars, session: vars.sessionID })?.answering() === true,
    handCard,
    cardNotShown,
    handNotice: (notice) =>
      pi.sendMessage(
        {
          customType: "envoy-message",
          content: notice.content,
          display: true,
          details: noticeDetails(vars.sessionID, notice),
        },
        { deliverAs: "steer", triggerTurn: false }
      ),
    matchTurn: (message) => matchStreamTurn(vars.sessionID, message, false),
    turnWithdrawn: (turnSessionID, messageID) =>
      withdrawDispatchTurn({ typedPictures, turnSessionID, messageID }),
    cardOf: (message) =>
      typeof message === "object" && message !== null
        ? cardIdentity(vars.sessionID, message)
        : undefined,
    written: async (identity) => {
      const records = recordsFor({ vars, session: identity.sessionId });
      if (records === undefined) throw new Error("the records of its session are closed");
      return records.written(identity);
    },
    takesCardsBack: () => takesCardsBack(vars),
    cardTag: () => (takesCardsBack(vars) ? newCardTag() : undefined),
    keepWholeCard: (session, identity, text) => keepWholeCard(logger, session, identity, text),
    withdraw: (tag, forStop) => {
      const asked = vars.activeSessionContext?.withdrawQueued?.([tag], { forInterrupt: forStop });
      if (asked?.taken.includes(tag) === true) return "taken";
      return asked?.withdrawn.some((queued) => queued.tag === tag) === true ? "given-back" : "gone";
    },
    linesUnder: (tag) => {
      const entries = vars.activeSessionContext?.sessionManager.getEntries() ?? [];
      return tag === undefined ? entries : entries.filter((entry) => storedTag(entry) === tag);
    },
    tellStopped: ({ identity, delivery, sessionID: stopped, isCard }, withdrawn) =>
      tellStoppedTurn({
        postDispatchReply,
        postKeyed,
        vars,
        commandKind,
        identity,
        delivery,
        stopped,
        withdrawn,
        isCard: isCard === true,
      }),
    tellUnreadStopped: ({ identity, delivery, sessionID: stopped }) =>
      postKeyed(identity, OMP_STOP_NOT_KNOWN, (key) =>
        postDispatchReply(delivery, { error: OMP_STOP_NOT_KNOWN, key }, stopped)
      ),
    tellStoppedFailed: (messageID, error) => {
      logger.warn("envoy: Dispatch was not told that a stopped message's outcome is not known", {
        error: messageFor(error),
        messageID,
      });
    },
    handBackFailed: (identity, error) => {
      logger.warn("envoy: a waiting message could not be taken back or handed again", {
        eventID: identity.eventId,
        error: messageFor(error),
      });
    },
    handNoticeFailed: (error) => {
      logger.warn("envoy: a replay notice waiting for a settled host could not be handed", {
        error: messageFor(error),
      });
    },
    recordNotice: ({ id, content, once }) => {
      if (hostSessionID() !== vars.sessionID) throw new Error("the host is on another session");
      pi.appendEntry(REPLAY_NOTICE_ENTRY, { id, content, ...(once ? { once } : {}) });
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
  const sendNotice = (content: string, onceAs?: string) => {
    if (!vars.shuttingDown) return unwritten.sendNotice(content, onceAs);
  };

  return { unwritten, sendNotice };
}

type UnwrittenFramesPart = ReturnType<typeof installUnwrittenFrames>;

type MovedBtwReceipt = "pending" | "answered";

function releaseWaitingHandoff(scope: {
  readonly owner: Relay;
  readonly claim: FrameClaim;
}): boolean {
  const { owner, claim } = scope;
  return owner.waitingHandoffs.delete(claim);
}

function holdWaitingHandoff(scope: {
  readonly owner: Relay;
  readonly claim: FrameClaim;
  readonly onReturn: (() => void) | undefined;
}): void {
  const { owner, claim, onReturn } = scope;
  owner.waitingHandoffs.set(claim, onReturn);
}

function takeWaitingHandoff(scope: {
  readonly owner: Relay;
  readonly claim: FrameClaim;
}): (() => void) | undefined {
  const { owner, claim } = scope;
  const onReturn = owner.waitingHandoffs.get(claim);
  owner.waitingHandoffs.delete(claim);
  return onReturn;
}

function pendingInputCount(scope: { readonly owner: Relay }): number {
  const { owner } = scope;
  let count = 0;
  for (const input of owner.pendingInputs.values()) {
    if (!input.isShell) count += 1;
  }
  return count;
}

function reservePendingInput(scope: {
  readonly owner: Relay;
  readonly claim: FrameClaim;
  readonly reserved: PendingDispatchInput;
}): void {
  const { owner, claim, reserved } = scope;
  owner.pendingInputs.set(claim, reserved);
}

function installPersonTurns(
  scope: EnvoyExtensionSetup &
    DispatchTurnsAndAsksPart &
    InboundDialPart &
    DispatchReplyPart &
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
    postDispatchReply,
    sendAnswer,
    typedPictures,
    unwritten,
  } = scope;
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
  const sessionStays = (owner: Relay): boolean =>
    owner.isMoved && !vars.shuttingDown && sessionOpen(owner.sessionID);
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

  const SHELL_COMMAND_LIMIT_MS =
    Number(process.env.ENVOY_SHELL_COMMAND_LIMIT_MS ?? "") || DEFAULT_SHELL_COMMAND_LIMIT_MS;

  const shellScope = createCommandScope(processCommands);

  const sendCommandOutcome = async (
    delivery: DispatchDelivery,
    session: string,
    result: DeliveryReplyArgs
  ): Promise<HandledOutcome | undefined> => {
    const end = await sendAnswer(delivery, session, result);
    if (end.kind === "stored") return undefined;
    await postDispatchReply(
      delivery,
      { ...result, body: `Dispatch refused the command report: ${end.error.message}` },
      session
    ).catch((error: unknown) => {
      logger.warn("envoy: the person was not told that Dispatch refused a command report", {
        attempt: delivery.attempt,
        error: messageFor(error),
        messageID: delivery.id,
      });
    });
    return failedOutcome(messageFor(end.error));
  };

  const answers = new Map<string, Promise<HandledOutcome>>();
  const answerKey = (address: CommandAddress): string =>
    `${address.session_id}\0${handledAttemptKey(address.message_id, address.attempt)}`;
  const answerOnce = (
    address: CommandAddress,
    post: () => Promise<HandledOutcome>
  ): Promise<HandledOutcome> => {
    const key = answerKey(address);
    const existing = answers.get(key);
    if (existing !== undefined) return existing;
    const owner = relayOf({ vars, session: address.session_id });
    const answer = underWay(address.session_id, post);
    answers.set(key, answer);
    const forget = (): void => {
      answers.delete(key);
    };
    answer.then(() => {
      if (owner !== undefined && relayOpen(owner)) forget();
    }, forget);
    return answer;
  };

  const typedCommands = new Map<
    string,
    { readonly identity: HandledIdentity; readonly outcome: Promise<HandledOutcome> }
  >();
  const keyOf = ({ sessionId, person }: HandledIdentity): string | undefined =>
    person && answerKey({ session_id: sessionId, message_id: person.id, attempt: person.attempt });
  const rememberTyped = (
    owner: Relay,
    identity: HandledIdentity,
    typed: Promise<HandledOutcome | undefined>
  ): void => {
    const key = keyOf(identity);
    if (key === undefined) return;
    const outcome = typed.then((ended) => {
      if (ended === undefined) throw new Error("the command has no outcome of its own");
      return ended;
    });
    typedCommands.set(key, { identity, outcome });
    const forget = (): void => {
      if (typedCommands.get(key)?.outcome === outcome) typedCommands.delete(key);
    };
    outcome.then(() => {
      if (relayOpen(owner)) forget();
    }, forget);
  };
  const keepTypedCommands = (owner: Relay): void => {
    for (const { identity, end } of unwritten.takeCommands(owner.sessionID))
      rememberTyped(owner, identity, end);
  };
  const stillHandling = (identity: HandledIdentity): Promise<HandledOutcome> | undefined => {
    const key = keyOf(identity);
    if (key === undefined) return undefined;
    const typed = typedCommands.get(key);
    const isItsText = typed !== undefined && isSameMessage(typed.identity, identity);
    return answers.get(key) ?? (isItsText ? typed.outcome : undefined);
  };

  const refuseCommand = (
    delivery: DispatchDelivery,
    address: CommandAddress,
    body: string,
    outcome: DeliveryReplyArgs["command_outcome"]
  ): Promise<HandledOutcome> =>
    answerOnce(address, async () => {
      typedPictures.withdraw(address.message_id);
      const failed = await sendCommandOutcome(
        delivery,
        address.session_id,
        commandReply(body, outcome)
      );
      return failed ?? refusedOutcome(body);
    });

  const returnedCommandReplies = new Set<Promise<void>>();
  const refuseReturnedCommand = (
    delivery: DispatchDelivery,
    address: CommandAddress,
    body: string
  ): Promise<void> => {
    const reply: Promise<void> = refuseCommand(delivery, address, body, "not_sent")
      .then(
        () => undefined,
        (error: unknown) => {
          logger.warn("envoy: could not reply to a command returned by a closed relay", {
            attempt: address.attempt,
            error: messageFor(error),
            messageID: address.message_id,
          });
        }
      )
      .finally(() => returnedCommandReplies.delete(reply));
    returnedCommandReplies.add(reply);
    return reply;
  };

  const returnedShells = new Map<
    string,
    { readonly sessionID: string; readonly timer: NodeJS.Timeout }
  >();
  const commandTimeLeft = (owner: Relay, address: CommandAddress): number => {
    const acceptedAt = owner.attempts.get(handledAttemptKey(address.message_id, address.attempt));
    return (acceptedAt ?? 0) + COMMAND_START_LIMIT_MS - Date.now();
  };
  const checkCommandTime = (owner: Relay, input: PendingDispatchInput | undefined): void => {
    if (input === undefined) return;
    if (isStartLate(owner.records.hold, input.startWait)) throw new CommandLateError();
  };
  const cancelReturnedShell = (key: string): void => {
    const returned = returnedShells.get(key);
    if (returned === undefined) return;
    returnedShells.delete(key);
    clearTimeout(returned.timer);
    releaseSession(returned.sessionID);
  };
  const returnCommand = (
    owner: Relay,
    delivery: DispatchDelivery,
    address: CommandAddress,
    kind: CommandKind
  ): void => {
    if (sessionStays(owner)) return;
    if (kind === "slash") {
      void refuseReturnedCommand(delivery, address, MOVED_COMMAND_REFUSAL);
      return;
    }
    if (vars.shuttingDown) return;
    const remaining = commandTimeLeft(owner, address);
    if (remaining <= 0) {
      void refuseReturnedCommand(delivery, address, COMMAND_LATE_REPLY);
      return;
    }
    const scoped = answerKey(address);
    holdSession(address.session_id);
    const timer = setTimeout(
      () => {
        void refuseReturnedCommand(delivery, address, COMMAND_LATE_REPLY);
        cancelReturnedShell(scoped);
      },
      Math.min(remaining, COMMAND_START_LIMIT_MS)
    );
    timer.unref();
    returnedShells.set(scoped, { sessionID: address.session_id, timer });
  };
  const holdCommand = (
    owner: Relay,
    claim: FrameClaim,
    delivery: DispatchDelivery,
    address: CommandAddress,
    kind: CommandKind
  ): void =>
    holdWaitingHandoff({
      owner,
      claim,
      onReturn: () => returnCommand(owner, delivery, address, kind),
    });

  const runShellTurn = async (turn: {
    readonly session: string;
    readonly identity: HandledIdentity;
    readonly records: Pick<RecordRuntime, "hold" | "save">;
    readonly messageID: string;
    readonly line: string;
    readonly command: string;
    readonly closed: () => string | undefined;
    readonly hasMoved: () => boolean;
    readonly start: BeginCommand;
  }): Promise<ShellTurnEnd> => {
    const { session, identity, records, messageID, line, command, closed, hasMoved, start } = turn;
    const before = closed();
    if (before !== undefined) return { report: before, outcome: "not_sent" };
    let isLate = false;
    const wait = { since: Date.now(), waitedMs: 0 };
    const startAfterMove = async (error: unknown): Promise<void> => {
      const wasLate = error instanceof Error && error.name === "CommandLateError";
      const isFinal = error instanceof StartRefusedError || wasLate;
      if (isFinal || closed() !== undefined || !hasMoved()) throw error;
      await records.save("command-state", { identity, command: line, state: "started" });
      isLate = isStartLate(records.hold, wait);
    };
    const adapter = createPiShellAdapter(
      {
        sessionId: () => session,
        isShuttingDown: () => vars.shuttingDown,
        isSessionOpen: () => sessionOpen(session),
        isSessionCurrent: () => closed() === undefined && !isLate,
        workingDirectory: () => vars.sessionDirectory || process.cwd(),
      },
      {
        beforeExecute: async () => {
          await start(line)
            .catch(startAfterMove)
            .catch((error: unknown) => {
              if (closed() === undefined || error instanceof StartRefusedError) throw error;
            });
        },
        onReport: (sid, report, mid) => {
          if (sid !== "") {
            agentStreamOf(sid).record(
              agentStreamFramesSubject(sid),
              {
                content: [{ text: report, type: "text" }],
                role: "user",
                tag: mid,
                timestamp: Date.now(),
              },
              false,
              mid,
              undefined,
              false
            );
          }
        },
        warn: (message) => logger.warn(message),
        onContextInject: async (_sid, report, mid) => {
          await pi.sendMessage(
            {
              content: shellCommandMessage(report),
              customType: "envoy-message",
              details: {
                ...LOCAL_ENVOY_NOTICE,
                ...({ dispatchMessageId: mid } satisfies DispatchMessageCardDetails),
              },
              display: true,
            },
            { deliverAs: "nextTurn", triggerTurn: false }
          );
        },
      }
    );
    const result = await shellScope.executeCommand(adapter, session, command, line, {
      limitMs: SHELL_COMMAND_LIMIT_MS,
      messageId: messageID,
    });
    if (result.refusal === "busy") return { report: result.report, outcome: "refused" };
    if (result.refusal !== undefined) {
      const late = isLate && result.refusal === "stale";
      return {
        report: closed() ?? (late ? COMMAND_LATE_REPLY : result.report),
        outcome: "not_sent",
      };
    }
    return result.started
      ? { report: result.report, outcome: "ran" }
      : { report: result.report, outcome: "refused", failure: "the shell did not start" };
  };

  const answerShellCommand = async (
    { answered }: Pick<RecordRuntime, "answered">,
    delivery: DispatchDelivery,
    session: string,
    { report, outcome, failure }: ShellTurnEnd
  ): Promise<HandledOutcome> => {
    const failed = await sendCommandOutcome(delivery, session, commandReply(report, outcome));
    if (failed !== undefined) return failed;
    if (failure !== undefined) return failedOutcome(failure);
    if (outcome !== "ran") return refusedOutcome(report);
    return {
      kind: "answered-command",
      shown: false,
      answer: { ...answered(delivery), commandOutcome: "completed" },
    };
  };

  const runShellCommandTurn = async (
    owner: Relay,
    identity: HandledIdentity,
    waiting: FrameClaim,
    { delivery, turn, resumed }: HandoffAcceptance,
    command: string,
    start: StartCommand,
    input: PendingDispatchInput | undefined
  ): Promise<HandledOutcome | undefined> => {
    const session = owner.sessionID;
    while (resumed === true && relayOpen(owner)) {
      const running = shellScope.getRunning(session);
      if (running === undefined) break;
      await running.finished;
      if (inputWithdrawn({ input })) return undefined;
    }
    const onReturn = takeWaitingHandoff({ owner, claim: waiting });
    if (!relayOpen(owner)) {
      onReturn?.();
      return undefined;
    }
    const { messageId, body: line } = turn;
    typedPictures.withdraw(messageId);
    const address = { session_id: session, message_id: messageId, attempt: delivery.attempt };
    return await answerOnce(address, async () => {
      const closed = (): string | undefined =>
        vars.shuttingDown
          ? shellCommandShutdownReport(line)
          : relayOpen(owner) || sessionStays(owner)
            ? undefined
            : shellCommandMovedReport(line);
      const end = await runShellTurn({
        session,
        identity,
        records: owner.records,
        messageID: messageId,
        line,
        command,
        closed,
        hasMoved: () => !relayOpen(owner),
        start: (text) => start("shell", text),
      });
      return await answerShellCommand(owner.records, delivery, session, end);
    });
  };

  const typeInput = async (
    sendUserInput: NonNullable<PiApi["sendUserInput"]>,
    session: string,
    turn: AcceptedUserTurn,
    prepared: PreparedContent,
    isWithdrawn: () => boolean
  ): Promise<TypedInputEnd | undefined> => {
    const { messageId, body, mode } = turn;
    const { content, pictures } = prepared;
    const images =
      typeof content === "string"
        ? []
        : content.filter((block): block is ImageContent => block.type === "image");
    const noted = vars.sessionID;
    if (images.length > 0) {
      typedPictures.admit(messageId, { addresses: pictures, body, images, sessionID: noted });
    }
    noteTypedUserTurn(noted, messageId);
    notedSessionIDs.add(noted);
    const send = async () =>
      sendUserInput(body, {
        ...(mode === "aside" && { deliverAs: "aside" as const }),
        tag: messageId,
      });
    const result: TypedInputOutcome = await send().catch((error: unknown) => ({
      error: messageFor(error),
    }));
    if (isWithdrawn()) return undefined;
    const handled = "handled" in result ? result.handled : undefined;
    const isSubmitted = handled === "prompt" || handled === "skill";
    if (isSubmitted) {
      const typeAgain = async (): Promise<void> => {
        const end = await typeInput(sendUserInput, session, turn, prepared, isWithdrawn);
        if (end?.isSubmitted === false && end.reply !== undefined) throw new Error(end.reply.body);
      };
      typedPictures.inputPassed(messageId);
      unwritten.turnSubmitted(messageId, handled === "skill" ? typeAgain : undefined);
      logger.info("envoy: typed input submitted", { messageID: messageId, sessionID: session });
    } else {
      dropInjectedUserTurn(noted, messageId);
      typedPictures.withdraw(messageId);
    }
    refreshAgentStreamSettings(hostSessionID());
    return { isSubmitted, handled, reply: typedInputAnswer(turn, result) };
  };

  const runTypedInput = (
    owner: Relay,
    sendUserInput: NonNullable<PiApi["sendUserInput"]>,
    identity: HandledIdentity,
    delivery: DispatchDelivery,
    turn: AcceptedUserTurn,
    prepared: PreparedContent,
    input: PendingDispatchInput | undefined
  ): void => {
    const replySessionID = owner.sessionID;
    const command = slashCommandFrom(turn.body) !== undefined;
    const isWithdrawn = () => input?.cancellation.signal.aborted === true;
    const address = {
      session_id: replySessionID,
      message_id: delivery.id,
      attempt: delivery.attempt,
    };
    const typed = underWay(replySessionID, async (): Promise<HandledOutcome | undefined> => {
      const end = await typeInput(sendUserInput, replySessionID, turn, prepared, isWithdrawn);
      if (end === undefined) return undefined;
      const { isSubmitted: submitted, handled, reply } = end;
      if (reply === undefined) {
        if (submitted) return undefined;
        const unanswered: HandledOutcome = {
          kind: handled === "withdrawn" ? "withdrawn" : "passed-over",
          shown: false,
          reason: `Oh My Pi handled the input as ${handled ?? "nothing"} and had no answer`,
        };
        await unwritten.turnEnded(turn.messageId, unanswered);
        return handled === "withdrawn" ? undefined : unanswered;
      }
      let outcome: HandledOutcome;
      try {
        if (submitted) {
          await sendCommandOutcome(delivery, replySessionID, reply);
          return undefined;
        }
        outcome = await answerOnce(address, async () => {
          const failed = await sendCommandOutcome(delivery, replySessionID, reply);
          if (failed !== undefined) return failed;
          const said = reply.body ?? "Oh My Pi did not run the input";
          if (!command) return failedOutcome(said);
          if (reply.command_outcome === "refused") return refusedOutcome(said);
          return {
            kind: "answered-command",
            shown: false,
            answer: {
              ...owner.records.answered(delivery),
              commandOutcome: reply.command_outcome === "ran" ? "completed" : "not-known",
            },
          };
        });
      } catch (error) {
        logger.warn("envoy: the reply to a person's typed input did not reach Dispatch", {
          attempt: delivery.attempt,
          error: messageFor(error),
          messageID: delivery.id,
        });
        if (!submitted) unwritten.releaseTurn(turn.messageId);
        return undefined;
      }
      await unwritten.turnEnded(turn.messageId, outcome);
      return outcome;
    });
    if (command) rememberTyped(owner, identity, typed);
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
  later.commandKind = commandKind;

  const heldByRecords = async <T>(
    owner: Relay,
    input: PendingDispatchInput,
    wait: () => Promise<T>
  ): Promise<T> => {
    const alreadyHeld = owner.heldInputs.has(input.claim);
    owner.heldInputs.set(input.claim, input);
    const unheld = owner.held.holds(input.claim);
    try {
      return await wait();
    } finally {
      unheld();
      if (!alreadyHeld) owner.heldInputs.delete(input.claim);
    }
  };

  const relayDispatch = (owner: SubagentMailOwner, timeoutMs: number) => {
    if (!relayOpen(owner)) throw new Error("this way of the session to Envoy is closed");
    return timedDispatchClient(timeoutMs, () => owner.sessionID);
  };

  const shownAttemptOf = (
    owner: Relay,
    delivery: DispatchDelivery
  ): Promise<ShownAttempt | undefined> =>
    readAttempt(async (timeoutMs) => relayDispatch(owner, timeoutMs), owner.sessionID, delivery);

  const warnNotTaken = (refusal: UserTurnRefusal): void => {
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
  };

  const acceptedUserTurn = (
    rendered: RenderInboundResult & { readonly delivery: DispatchDelivery },
    owner: Relay,
    input: PendingDispatchInput,
    frame: HandledFrame
  ): Promise<AcceptedUserTurnDelivery | StoppedUserTurn | undefined> =>
    acceptUnlessStopped({
      actorId: owner.sessionID,
      checkRecipient: () => {
        if (relayOpen(owner)) return;
        throw new Error("the accepting session's relay is closed");
      },
      dispatch: async (timeoutMs) =>
        input.cancellation.signal.aborted
          ? undefined
          : timedDispatchClient(timeoutMs, () => owner.sessionID),
      frame,
      handle: async (key) => {
        const acceptedAt = Date.now();
        input.startWait = { ...input.startWait, since: acceptedAt };
        await heldByRecords(owner, input, () =>
          owner.records.save("acceptance-attempt", { identity: input.identity, acceptedAt })
        );
        owner.attempts.set(key, acceptedAt);
        owner.asking.add(key);
      },
      handled: (key) => owner.attempts.has(key),
      stoppedAt: () => owner.stoppedAt,
      rendered,
      warn: warnNotTaken,
    });

  const replyToMovedSend = (owner: Relay, delivery: DispatchDelivery): void => {
    if (sessionStays(owner)) return;
    const reply = underWay(owner.sessionID, async () => {
      const end = await sendAnswer(delivery, owner.sessionID, { body: MOVED_ACCEPTED_SEND_REPLY });
      if (end.kind === "refused") throw end.error;
    })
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
      logger.warn("envoy: could not record a moved BTW", {
        error: messageFor(error),
      });
    }
  };
  const replyToMovedBtw = (session: string, delivery: DispatchDelivery, file: string) => {
    const inFlight = movedBtwReplies.get(file);
    if (inFlight !== undefined) return inFlight;
    const reply = underWay(session, async () => {
      await sendAnswer(delivery, session, { error: MOVED_BTW_REFUSAL });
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
    input: PendingDispatchInput,
    frame: HandledFrame
  ): Promise<HandoffAcceptance | StoppedUserTurn | undefined> => {
    const { address, claim, identity } = input;
    const accepted = await acceptedUserTurn(rendered, owner, input, frame).finally(() =>
      owner.asking.delete(handledAttemptKey(address.message_id, address.attempt))
    );
    if (accepted === undefined || "stopped" in accepted) return accepted;
    const { turn, delivery } = accepted;
    if (turn.messageId !== address.message_id) {
      logger.warn("envoy: Dispatch's accept answered for another message", {
        messageID: address.message_id,
      });
      return undefined;
    }
    owner.records.took(identity);
    const kind = commandKind(turn.body);
    if (kind === undefined) {
      if (relayOpen(owner))
        holdWaitingHandoff({ owner, claim, onReturn: () => replyToMovedSend(owner, delivery) });
      else replyToMovedSend(owner, delivery);
      return accepted;
    }

    const isQueued = await heldByRecords(owner, input, () =>
      owner.records.save("command-state", { identity, command: turn.body, state: "queued" })
    ).then(
      () => true,
      (error: unknown) => {
        if (relayOpen(owner)) throw error;
        return false;
      }
    );
    if (input.cancellation.signal.aborted) return undefined;
    if (isQueued && relayOpen(owner)) {
      holdCommand(owner, claim, delivery, address, kind);
      return accepted;
    }
    if (sessionStays(owner)) return accepted;
    await refuseReturnedCommand(
      delivery,
      address,
      kind === "slash"
        ? MOVED_COMMAND_REFUSAL
        : vars.shuttingDown
          ? shellCommandShutdownReport(turn.body)
          : shellCommandMovedReport(turn.body)
    );
    return accepted;
  };

  const olderReceiptOf = (address: CommandAddress): CommandReceipt | undefined => {
    const receipt =
      readLateCommandReceipt(process.env, address) ??
      vars.olderCommands.get(handledAttemptKey(address.message_id, address.attempt));
    return receipt?.host_records === true ? undefined : receipt;
  };

  const olderRefusalOf = (
    receipt: CommandReceipt | undefined
  ):
    | { readonly body: string; readonly outcome: DeliveryReplyArgs["command_outcome"] }
    | undefined => {
    switch (receipt?.state) {
      case "refuse":
        return { body: MOVED_COMMAND_REFUSAL, outcome: receipt.command_outcome };
      case "shell-too-late":
        return { body: COMMAND_LATE_REPLY, outcome: receipt.command_outcome };
      case "shell-refused":
        return { body: "The shell command was not run.", outcome: receipt.command_outcome };
      case "pending":
        if (commandKind(receipt.body) === "slash")
          return { body: MOVED_COMMAND_REFUSAL, outcome: "not_sent" };
        return receipt.confirmed_at_ms + COMMAND_START_LIMIT_MS <= Date.now()
          ? { body: COMMAND_LATE_REPLY, outcome: "not_sent" }
          : undefined;
      default:
        return undefined;
    }
  };

  const recoverCommand = async (
    owner: Relay,
    delivery: DispatchDelivery | undefined
  ): Promise<HandledOutcome> => {
    if (delivery === undefined) throw new Error("a recorded command names no Dispatch message");
    const address = {
      session_id: owner.sessionID,
      message_id: delivery.id,
      attempt: delivery.attempt,
    };
    const answered: HandledOutcome = {
      kind: "answered-command",
      shown: false,
      answer: owner.records.answered(delivery),
    };
    try {
      const answering = answers.get(answerKey(address));
      if (answering !== undefined) return await answering;
      const older = olderReceiptOf(address);
      if (older?.state === "answered") return answered;
      const refusal = olderRefusalOf(older);
      if (refusal !== undefined)
        return await refuseCommand(delivery, address, refusal.body, refusal.outcome);
      const shown = await shownAttemptOf(owner, delivery);
      const stopped =
        shown === undefined ? undefined : stopOutcome(shown, owner.sessionID, delivery);
      if (stopped !== undefined) return stopped;
      if (shown?.delivery.reply_id != null) return answered;
      return await answerOnce(
        address,
        async () =>
          (await sendCommandOutcome(delivery, owner.sessionID, {
            body: COMMAND_NOT_KNOWN_REPLY,
            followUp: true,
          })) ?? {
            kind: "answered-command",
            shown: false,
            answer: { ...owner.records.answered(delivery), commandOutcome: "not-known" },
          }
      );
    } catch (error) {
      if (error instanceof StopUnreadError) throw error;
      logger.warn("envoy: a command from Dispatch could not be settled", {
        error: messageFor(error),
        messageID: delivery.id,
      });
      throw new FrameReturnedError("other");
    }
  };

  return {
    btwEvents,
    noteBtw,
    shellScope,
    stopRunningShellCommands: () => shellScope.stopAll(),
    answers,
    answerKey,
    answerOnce,
    keepTypedCommands,
    stillHandling,
    refuseCommand,
    sendCommandOutcome,
    returnedCommandReplies,
    returnedShells,
    commandTimeLeft,
    checkCommandTime,
    cancelReturnedShell,
    holdCommand,
    runShellTurn,
    answerShellCommand,
    runShellCommandTurn,
    typeInput,
    runTypedInput,
    isHumanDispatchCard,
    commandKind,
    heldByRecords,
    relayDispatch,
    shownAttemptOf,
    movedBtwFile,
    movedBtwReplies,
    readMovedBtw,
    rememberMovedBtw,
    replyToMovedBtw,
    settleMovedBtw,
    warnNotTaken,
    sessionStays,
    acceptForHandoff,
    recoverCommand,
  };
}

type PersonTurnsPart = ReturnType<typeof installPersonTurns>;

function installControllerRequests(
  scope: EnvoyExtensionSetup &
    InboundDialPart &
    DispatchReplyPart &
    Pick<PersonTurnsPart, "answerOnce">,
  later: EnvoyExtensionLater
) {
  const { logger, publishedInterface, underWay, sendAnswer, answerOnce } = scope;
  const relayOpen: EnvoyExtensionLater["relayOpen"] = (...args) => later.relayOpen(...args);
  const closedRelayRefusal: EnvoyExtensionLater["closedRelayRefusal"] = (...args) =>
    later.closedRelayRefusal(...args);
  const readControllerRequest = async (
    session: string,
    person: string,
    delivery: DispatchDelivery
  ): Promise<ControllerRequest> => {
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
    let found: Awaited<ReturnType<typeof readStored>>;
    try {
      found = await readStored();
    } catch (error) {
      const isGone =
        error instanceof DispatchServiceError &&
        error.fromDispatch &&
        (error.status === 403 || error.status === 404);
      return isGone
        ? { kind: "refused", error: "The controller could not read your request in Dispatch." }
        : { kind: "later", error };
    }
    const { stored, replacedSession } = found;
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
      return { kind: "refused", error: CONTROLLER_UNMATCHED_REQUEST };
    }
    const { body, edited_at: editedAt } = stored;
    return { kind: "found", whole: editedAt == null ? { body } : { body, editedAt } };
  };
  const isStartupTurn = (session: string): boolean => {
    const startup = publishedInterface?.startupTurn;
    return (
      startup?.session === session &&
      (startup.sentAt === undefined || Date.now() - startup.sentAt < STARTUP_TURN_CAP_MS)
    );
  };

  const checkControllerRequest = async (
    owner: Relay,
    relayed: HandledFrame,
    claim: FrameClaim,
    person: string,
    delivery: DispatchDelivery,
    input: PendingDispatchInput | undefined
  ): Promise<WholeBody | undefined> => {
    const session = owner.sessionID;
    const sendAgain = (refusal: RefusalClass): undefined => {
      releaseWaitingHandoff({ owner, claim });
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
      refuseOffWorker({
        answerOnce,
        sendAnswer,
        underWay,
        logger,
        owner,
        relayed,
        claim,
        delivery,
        error,
      });
      return undefined;
    };
    if (!relayOpen(owner)) return sendAgain(closedRelayRefusal());
    const request = await readControllerRequest(session, person, delivery);
    if (inputWithdrawn({ input })) return undefined;
    if (request.kind === "refused") return refuse(request.error);
    if (request.kind === "later") return retry(request.error);
    if (!relayOpen(owner)) return sendAgain(closedRelayRefusal());
    if (delivery.mode !== "btw" && isStartupTurn(session)) return sendAgain("startup_deferral");
    return request.whole;
  };

  return { readControllerRequest, isStartupTurn, checkControllerRequest };
}

type ControllerRequestsPart = ReturnType<typeof installControllerRequests>;

const CHILD_TOOK_MAIL = "a task subagent took this message";
const PARENT_WAS_TOLD = "the parent of the subagent was told of this message";
const CHILD_OR_PARENT_HAS_MAIL = "a task subagent took this message, or its parent was told of it";

interface SubagentMailAnswer {
  readonly isFirst: boolean;
  readonly taken: () => void;
  readonly refuse: () => void;
}

function subagentAddressIn(subject: string): string | undefined {
  const agentPrefix = legacyAgentSubject("");
  const address = subject.startsWith(agentPrefix) ? subject.slice(agentPrefix.length) : "";
  return isTaskSubagentAddress(address) ? address : undefined;
}

function subagentEnvelope({
  skip,
  delivery,
  envelope,
}: RenderInboundResult): RenderInboundResult["envelope"] {
  return !skip &&
    delivery === undefined &&
    envelope?.source === "agent" &&
    envelope.role === undefined
    ? envelope
    : undefined;
}

const isStillSaving = (result: PromiseSettledResult<void>): boolean =>
  result.status === "rejected" && childRefusalOf(result.reason) === "at-work";

interface DirectSubagent {
  target: SubagentTopicTarget | undefined;
  readonly childID: string;
  agentID: string | undefined;
  sessionFile: string | null | undefined;
  opening: Promise<string | undefined> | undefined;
}

interface PendingFollow {
  readonly visit: RegistrationVisit;
  readonly subjects: Set<string>;
  readonly claimed: Set<string>;
}

interface SeenAttempt {
  readonly madeAt: number | undefined;
  copiesNotWithdrawn: number;
}

type SeenAttempts = Map<string, Map<number, SeenAttempt>>;

function holdAttempt(
  seen: SeenAttempts,
  { id, attempt }: { readonly id: string; readonly attempt: number },
  madeAt: number | undefined
): () => void {
  const attempts = seen.get(id) ?? new Map<number, SeenAttempt>();
  seen.set(id, attempts);
  const held = attempts.get(attempt) ?? { madeAt, copiesNotWithdrawn: 0 };
  attempts.set(attempt, held);
  held.copiesNotWithdrawn += 1;
  return () => {
    held.copiesNotWithdrawn -= 1;
  };
}

function seenAttemptsOf(view: RecordView): SeenAttempts {
  const seen: SeenAttempts = new Map();
  for (const { payload } of view.attempts.values()) {
    const { person } = payload.identity;
    if (isTargetedPost(person)) holdAttempt(seen, person, undefined)();
  }
  for (const { identity, outcome } of view.completions) {
    const { person } = identity;
    if (!isTargetedPost(person)) continue;
    const end = holdAttempt(seen, person, undefined);
    if (outcome.kind === "withdrawn") end();
  }
  return seen;
}

interface EarlierHandOvers {
  readonly cards: readonly HandledIdentity[];
  readonly attempts: readonly HandledIdentity[];
}

function earlierHandOvers(view: RecordView): EarlierHandOvers {
  const isOpen = (identity: HandledIdentity): boolean =>
    decideDelivery(view, identity, undefined, Date.now()).kind === "unseen";
  const attempts = [...view.attempts.values()].map(({ payload: { identity } }) => identity);
  return {
    cards: view.handOvers.filter(isOpen),
    attempts: attempts.filter((identity) => isTargetedPost(identity.person) && isOpen(identity)),
  };
}

interface SubagentMailOwner {
  readonly sessionID: string;
  readonly records: RecordRuntime;
  readonly earlier: Pick<EarlierHandOvers, "cards">;
  readonly directMail: Map<string, { readonly identity: HandledIdentity; ended: boolean }>;
  readonly passOver: (identity: HandledIdentity, reason: string) => Promise<void>;
  readonly tellUntold: UntoldWithdrawals;
}

interface NativeMail extends SubagentMailOwner {
  readonly earlier: { readonly cards: HandledIdentity[] };
  readonly session: NativeSession;
  readonly registry: NativeRegistry;
  isAttached: boolean;
}

const LIST_HAS_GAPS =
  "A session that is missing from this list can still be live: the listener does not know every session.";
const NO_RELAY = "this session's messages do not come over the relay";

function nativeOf({ way, nativeMail }: EnvoyExtensionState): NativeMail | undefined {
  return nativeMail !== undefined &&
    way?.hasLeft === false &&
    way.transport.native() === nativeMail.session
    ? nativeMail
    : undefined;
}

function withoutPath({ way }: EnvoyExtensionState): LoggableError {
  return noPathYet(way?.transport.status());
}

function mailOwner(vars: EnvoyExtensionState): SubagentMailOwner | undefined {
  return vars.relay ?? nativeOf(vars);
}

interface Relay extends SubagentMailOwner {
  readonly delivery: ConsumerDelivery;
  readonly restored: SavedFollows;
  unlisted: SavedFollows["state"];
  untoldFollows: readonly string[];
  readonly closing: AbortController;
  readonly removals: Removals;
  readonly followsBack: PromiseWithResolvers<void>;
  retryClosedFollows(): Promise<void>;
  readonly attempts: Map<string, number>;
  readonly seen: SeenAttempts;
  readonly stoppedAttempts: Set<string>;
  readonly earlier: EarlierHandOvers;
  readonly asking: Set<string>;
  stoppedAt: number | undefined;
  handoff: Promise<void>;
  readonly waitingHandoffs: Map<FrameClaim, (() => void) | undefined>;
  readonly pendingInputs: Map<FrameClaim, PendingDispatchInput>;
  readonly heldInputs: Map<FrameClaim, PendingDispatchInput>;
  readonly held: HeldMessages;
  readonly works: WeakSet<DeliveryWork<unknown>>;
  subscription: InboundSubscription | undefined;
  subagentDirect: boolean | undefined;
  missing: string | undefined;
  isMoved: boolean;
  /** The epoch of the registration the listener accepted last, until a refusal or a new epoch. */
  attachedEpoch: ReturnType<ConsumerDelivery["epoch"]> | undefined;
}

function mayRepeatCard(owner: SubagentMailOwner, identity: HandledIdentity): boolean {
  return owner.earlier.cards.some((card) => mayRepeat(card, identity));
}

function earlierAttempts(
  { attempts, earlier }: Pick<Relay, "attempts" | "earlier">,
  identity: HandledIdentity
): readonly number[] {
  const { person } = identity;
  if (person === undefined) return [];
  const isKept = attempts.has(handledAttemptKey(person.id, person.attempt));
  return earlier.attempts.flatMap((held) =>
    held.person !== undefined &&
    ((isKept && isSameAttempt(held, identity)) ||
      (held.person.attempt < person.attempt && mayRepeat(held, identity)))
      ? [held.person.attempt]
      : []
  );
}

interface OpenedRecords {
  readonly records: RecordRuntime;
  readonly view: RecordView;
  readonly startsFirst: boolean;
}

interface RelayScope {
  readonly vars: EnvoyExtensionState;
  readonly session: string;
}

function relayOf(scope: RelayScope): Relay | undefined {
  const { vars, session } = scope;
  return [vars.relay, vars.stoppedRelay].find((owner) => owner?.sessionID === session);
}

function recordsFor(scope: RelayScope): RecordRuntime | undefined {
  const { way } = scope.vars;
  return way?.sessionID === scope.session ? way.records : relayOf(scope)?.records;
}

function sessionRecords(scope: RelayScope): RecordRuntime | undefined {
  const opening = scope.vars.openingRecords;
  return recordsFor(scope) ?? (opening?.binding.sessionId === scope.session ? opening : undefined);
}

function movedBtwFor(
  scope: Pick<PersonTurnsPart, "movedBtwFile"> & {
    readonly rendered: RenderInboundResult;
    readonly relayed: ConsumerFrame;
    readonly session: string;
  }
): MovableBtw | undefined {
  const { movedBtwFile, rendered, relayed, session } = scope;
  if (rendered.skip || rendered.delivery?.mode !== "btw") return undefined;
  const eventID = rendered.envelope?.event_id;
  const file = movedBtwFile(
    session,
    eventID === undefined ? `frame:${relayed.streamID}:${relayed.streamSeq}` : `event:${eventID}`
  );
  return { delivery: rendered.delivery, file };
}

function movedBtwReceiptStep(
  scope: Pick<PersonTurnsPart, "readMovedBtw" | "replyToMovedBtw" | "settleMovedBtw"> & {
    readonly logger: EnvoyExtensionSetup["logger"];
    readonly owner: Relay;
    readonly relayed: ConsumerFrame;
    readonly session: string;
    readonly movable: MovableBtw | undefined;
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
    movable,
  } = scope;
  if (movable !== undefined) {
    const { delivery, file } = movable;
    let receipt: MovedBtwReceipt | undefined;
    try {
      receipt = readMovedBtw(file);
    } catch (error) {
      logger.warn("envoy: could not read a moved BTW receipt", {
        error: messageFor(error),
      });
      relayed.nak("other");
      return { result: undefined };
    }
    if (receipt === "answered") {
      relayed.done();
      owner.delivery.persist();
      return { result: undefined };
    }
    if (receipt === "pending") {
      return { result: settleMovedBtw(owner, relayed, replyToMovedBtw(session, delivery, file)) };
    }
  }
  return undefined;
}

function movedBtwReturn(
  scope: Pick<PersonTurnsPart, "rememberMovedBtw" | "replyToMovedBtw"> & {
    readonly relayOpen: (owner: Relay) => boolean;
    readonly sessionStays: (owner: Relay) => boolean;
    readonly owner: Relay;
    readonly relayed: HandledFrame;
    readonly session: string;
    readonly claim: RelayDeliveryClaim | undefined;
    readonly movable: MovableBtw | undefined;
  }
): (() => boolean) | undefined {
  const {
    rememberMovedBtw,
    replyToMovedBtw,
    relayOpen,
    sessionStays,
    owner,
    relayed,
    session,
    claim,
    movable,
  } = scope;
  return claim !== undefined && movable !== undefined && !relayed.late
    ? () => {
        if (relayOpen(owner)) return false;
        if (releaseWaitingHandoff({ owner, claim }) && !sessionStays(owner)) {
          rememberMovedBtw(movable.file, "pending");
          void replyToMovedBtw(session, movable.delivery, movable.file);
        }
        return true;
      }
    : undefined;
}

function controllerPerson(
  publishedInterface: EnvoyExtensionSetup["publishedInterface"],
  rendered: RenderInboundResult
): string | undefined {
  return publishedInterface?.roleClaim.controllerProcess === true &&
    controllerInbound(rendered).kind === "person"
    ? `user:${rendered.dispatchActor?.id}`
    : undefined;
}

function controllerRequestCheck(
  scope: Pick<ControllerRequestsPart, "checkControllerRequest"> & {
    readonly publishedInterface: EnvoyExtensionSetup["publishedInterface"];
    readonly owner: Relay;
    readonly relayed: HandledFrame;
    readonly claim: RelayDeliveryClaim | undefined;
    readonly rendered: RenderInboundResult;
    readonly input: PendingDispatchInput | undefined;
  }
): Promise<WholeBody | undefined> | undefined {
  const { checkControllerRequest, publishedInterface, owner, relayed, claim, rendered, input } =
    scope;
  const person = controllerPerson(publishedInterface, rendered);
  if (claim !== undefined && person !== undefined && rendered.delivery !== undefined) {
    return checkControllerRequest(owner, relayed, claim, person, rendered.delivery, input);
  }
  return undefined;
}

function* awaited<T>(value: T): Generator<T, Awaited<T>, unknown> {
  return (yield value) as Awaited<T>;
}

interface PersonTurnOutcome {
  accepted: HandoffAcceptance | undefined;
  input: PendingDispatchInput | undefined;
  settledHere: boolean;
}

function newPendingInput(scope: {
  readonly session: string;
  readonly delivery: DispatchDelivery;
  readonly identity: HandledIdentity;
  readonly claim: RelayDeliveryClaim;
  readonly work: DeliveryWork<unknown>;
  readonly mayBeRepeat: PossibleRepeat;
}): PendingDispatchInput {
  const { session, delivery, identity, claim, work } = scope;
  const cancellation = new AbortController();
  const withdrawn = Promise.withResolvers<undefined>();
  cancellation.signal.addEventListener("abort", () => withdrawn.resolve(undefined), {
    once: true,
  });
  return {
    address: { session_id: session, message_id: delivery.id, attempt: delivery.attempt },
    cancellation,
    withdrawn: withdrawn.promise,
    claim,
    identity,
    delivery,
    work,
    mayBeRepeat: scope.mayBeRepeat,
    isShell: false,
    startWait: { since: Date.now(), waitedMs: 0 },
    state: "reserved",
  };
}

function takesCardsBack({ activeSessionContext }: EnvoyExtensionState): boolean {
  return activeSessionContext?.withdrawsQueuedCards === true;
}

function handedTurn(input: PendingDispatchInput, via: HandedTurn["via"]): HandedTurn {
  const { address, claim, identity, delivery, mayBeRepeat } = input;
  return {
    sessionID: address.session_id,
    claim,
    identity,
    delivery,
    via,
    mayBeRepeat: mayBeRepeat !== "no",
  };
}

const LINE_OF_UNKNOWN_ATTEMPT: HandledOutcome = {
  kind: "passed-over",
  shown: false,
  reason: "the conversation holds this message, and Dispatch does not say in which attempt",
};

function* acceptPersonTurn(
  scope: Pick<DispatchTurnsAndAsksPart, "acceptingDispatchAttempts"> &
    Pick<InboundDialPart, "underWay"> &
    Pick<UnwrittenFramesPart, "unwritten"> &
    Pick<DispatchReplyPart, "sendAnswer"> &
    Pick<
      PersonTurnsPart,
      | "answers"
      | "answerKey"
      | "answerOnce"
      | "refuseCommand"
      | "holdCommand"
      | "commandTimeLeft"
      | "cancelReturnedShell"
      | "commandKind"
      | "shownAttemptOf"
      | "recoverCommand"
      | "acceptForHandoff"
    > & {
      readonly logger: EnvoyExtensionSetup["logger"];
      readonly vars: EnvoyExtensionState;
      readonly relayOpen: (owner: Relay) => boolean;
      readonly closedRelayRefusal: () => CloseRefusal;
      readonly owner: Relay;
      readonly relayed: HandledFrame;
      readonly rendered: RenderInboundResult;
      readonly identity: HandledIdentity;
      readonly session: string;
      readonly held: PendingDispatchInput | undefined;
      readonly claim: RelayDeliveryClaim | undefined;
      readonly command: FrameCommand;
    }
): Generator<
  unknown,
  | {
      readonly outcome: PersonTurnOutcome;
      readonly acceptance: Promise<void> | undefined;
    }
  | undefined,
  unknown
> {
  const {
    acceptingDispatchAttempts,
    underWay,
    sendAnswer,
    answers,
    answerKey,
    answerOnce,
    refuseCommand,
    holdCommand,
    commandTimeLeft,
    cancelReturnedShell,
    commandKind,
    shownAttemptOf,
    recoverCommand,
    acceptForHandoff,
    unwritten,
    logger,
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
    command: { isCommand },
  } = scope;
  const outcome: PersonTurnOutcome = {
    accepted: undefined,
    input: undefined,
    settledHere: false,
  };
  let acceptance: Promise<void> | undefined;
  if (claim !== undefined && held !== undefined && isUserTurnCandidate(rendered)) {
    const { address } = held;
    const { delivery } = rendered;
    const key = handledAttemptKey(address.message_id, address.attempt);
    const scoped = answerKey(address);
    const canWithdraw = typeof vars.activeSessionContext?.withdrawQueued === "function";
    const endAs = (ended: HandledOutcome): void => {
      releaseWaitingHandoff({ owner, claim });
      void claim.settle(ended);
    };
    const readRecorded = async () => {
      const mayOwnLine = await owner.records.mayOwnLine(identity);
      const shown = await shownAttemptOf(owner, delivery).catch((error: unknown) => {
        if (mayOwnLine && error instanceof StopUnreadError && error.refused) return undefined;
        throw error;
      });
      const view = await owner.records.view();
      if (!mayOwnLine) return { shown, view };
      if (shown === undefined) return { shown, view, ended: LINE_OF_UNKNOWN_ATTEMPT };
      if (shown.delivery.accepted_at == null) return { shown, view };
      owner.records.took(identity);
      const isTyped = !isCommand && queuedCommand(view, identity) === undefined;
      return { shown, view, ended: isTyped ? await owner.records.shown(identity) : undefined };
    };
    const launches = (view: RecordView): boolean =>
      isCommand || decideCommand(view, identity, rendered.envelope?.issued_at).kind === "launch";
    const finishCommand = (answer: Promise<HandledOutcome>): void => {
      relayed.release();
      commandFinishFor({ logger, owner, claim, rendered, input: held })(answer);
    };
    const takeCommand = (accepted: HandoffAcceptance, kind: CommandKind): void => {
      outcome.accepted = accepted;
      holdCommand(owner, claim, accepted.delivery, address, kind);
      if (!canWithdraw) return;
      held.isShell = kind === "shell";
      held.state = "accepted";
      outcome.input = held;
      reservePendingInput({ owner, claim, reserved: held });
    };
    const inFlight = acceptingDispatchAttempts.get(scoped);
    if (inFlight !== undefined && !answers.has(scoped)) yield* awaited(inFlight);
    if (held.cancellation.signal.aborted) return undefined;
    const answering = answers.get(scoped);
    if (answering !== undefined) {
      finishCommand(answering);
      return undefined;
    }
    const earlier = earlierAttempts(owner, identity);
    const wasTaken = ({ accepted }: ShownAttempt): boolean =>
      earlier.some((attempt) => accepted.includes(attempt));
    if (
      relayOpen(owner) &&
      !owner.attempts.has(key) &&
      held.mayBeRepeat === "until-read" &&
      earlier.length > 0
    ) {
      const shown = yield* awaited(shownAttemptOf(owner, delivery).catch(() => undefined));
      if (held.cancellation.signal.aborted) return undefined;
      held.mayBeRepeat = shown === undefined || wasTaken(shown) ? "yes" : "no";
    }
    if (relayOpen(owner) && owner.attempts.has(key)) {
      const { shown, view, ended } = yield* awaited(readRecorded());
      if (held.cancellation.signal.aborted) return undefined;
      const endedAs =
        ended ?? (shown === undefined ? undefined : stopOutcome(shown, session, delivery));
      if (shown !== undefined && held.mayBeRepeat !== "yes") {
        held.mayBeRepeat = wasTaken(shown) ? "yes" : "no";
      }
      if (endedAs !== undefined) {
        endAs(endedAs);
        return undefined;
      }
      if (owner.stoppedAttempts.has(key)) {
        if (shown?.delivery.reply_id != null) {
          endAs({ kind: "withdrawn", shown: false, reason: WITHDRAWN_UNHANDED });
          return undefined;
        }
        releaseWaitingHandoff({ owner, claim });
        relayed.release();
        yield* awaited(
          unwritten.tellWithdrawn(address.message_id, {
            sessionID: session,
            claim,
            identity,
            delivery,
            via: "typed",
            mayBeRepeat: held.mayBeRepeat === "yes",
          })
        );
        return undefined;
      }
      const queued = queuedCommand(view, identity);
      const taken = shown?.delivery.accepted_at != null ? shown.body : undefined;
      const body = queued?.command ?? taken ?? delivery.body;
      const kind = commandKind(body);
      const notAccepted = shown !== undefined && taken === undefined && queued === undefined;
      if (notAccepted && !owner.earlier.cards.some((card) => isSameAttempt(card, identity))) {
        owner.attempts.delete(key);
      }
      if (kind !== undefined && !notAccepted) {
        const replying = answers.get(scoped);
        cancelReturnedShell(scoped);
        if (replying !== undefined) {
          finishCommand(replying);
        } else if (shown?.delivery.reply_id != null) {
          releaseWaitingHandoff({ owner, claim });
          void claim.settle({
            kind: "answered-command",
            shown: false,
            answer: owner.records.answered(delivery),
          });
        } else if (queued === undefined && taken === undefined) {
          return { outcome, acceptance };
        } else if (!launches(view)) {
          releaseWaitingHandoff({ owner, claim });
          finishCommand(recoverCommand(owner, delivery));
        } else if (commandTimeLeft(owner, address) <= 0) {
          finishCommand(refuseCommand(delivery, address, COMMAND_LATE_REPLY, "not_sent"));
        } else {
          const waitedMs = COMMAND_START_LIMIT_MS - commandTimeLeft(owner, address);
          held.startWait = { since: Date.now(), waitedMs };
          const mode = queued?.identity.person?.mode ?? delivery.mode;
          takeCommand(
            {
              delivery,
              turn: { messageId: delivery.id, body, mode: mode === "aside" ? "aside" : "steer" },
              resumed: true,
            },
            kind
          );
          return { outcome, acceptance };
        }
        return undefined;
      }
    }
    if (relayOpen(owner)) {
      const needsReservation = canWithdraw && !owner.attempts.has(key);
      let storedShell = false;
      if (needsReservation && commandKind(delivery.body) === "shell") {
        const dispatch = yield* awaited(timedDispatchClient(WHOLE_BODY_TIMEOUT_MS, () => session));
        const body =
          dispatch === undefined
            ? undefined
            : yield* awaited(wholeCarriedBody(dispatch, delivery, session));
        if (held.cancellation.signal.aborted) return undefined;
        if (!relayOpen(owner)) {
          releaseWaitingHandoff({ owner, claim });
          relayed.nak(closedRelayRefusal());
          return undefined;
        }
        storedShell = body !== undefined && commandKind(body.body) === "shell";
      }
      if (needsReservation) {
        const isFull = pendingInputCount({ owner }) >= AGENT_STREAM_LIMITS.withdrawnMessages;
        if (isFull && !storedShell) {
          const error = `This session already holds ${AGENT_STREAM_LIMITS.withdrawnMessages} pending Dispatch messages. Please resend later.`;
          refuseOffWorker({
            answerOnce,
            sendAnswer,
            underWay,
            logger,
            owner,
            relayed,
            claim,
            delivery,
            error,
          });
          return undefined;
        }
        held.isShell = storedShell;
        outcome.input = held;
        reservePendingInput({ owner, claim, reserved: held });
      }
      const accepting = acceptForHandoff(owner, rendered, held, relayed);
      acceptingDispatchAttempts.set(scoped, accepting);
      acceptance = (async () => {
        try {
          const result = await accepting;
          if (held.cancellation.signal.aborted) {
            outcome.settledHere = true;
            return;
          }
          if (result !== undefined && "stopped" in result) {
            outcome.settledHere = true;
            endAs(result.stopped);
            return;
          }
          outcome.accepted = result;
          if (result === undefined) {
            claim.releaseReservation();
            owner.heldInputs.set(claim, held);
            outcome.input = undefined;
          } else if (outcome.input !== undefined && relayOpen(owner)) {
            outcome.input.isShell = commandKind(result.turn.body) === "shell";
            outcome.input.state = "accepted";
          }
        } finally {
          acceptingDispatchAttempts.delete(scoped);
          held.takeEnded?.();
        }
        const { accepted } = outcome;
        if (held.cancellation.signal.aborted) {
          outcome.settledHere = true;
          return;
        }
        if (accepted === undefined || commandKind(accepted.turn.body) === undefined) return;
        if (!relayOpen(owner)) return;
        const launched = launches(await owner.records.view());
        if (launched || held.cancellation.signal.aborted) return;
        outcome.settledHere = true;
        releaseWaitingHandoff({ owner, claim });
        finishCommand(recoverCommand(owner, accepted.delivery));
      })();
      void acceptance.catch(() => undefined);
    }
  }
  return { outcome, acceptance };
}

type RefusalScope = Pick<DispatchReplyPart, "sendAnswer"> &
  Pick<PersonTurnsPart, "answerOnce"> & { readonly session: string };

function postRefusal(
  { answerOnce, sendAnswer, session }: RefusalScope,
  delivery: DispatchDelivery,
  error: string
): Promise<HandledOutcome> {
  const address = { session_id: session, message_id: delivery.id, attempt: delivery.attempt };
  return answerOnce(address, async () => {
    const end = await sendAnswer(delivery, session, { error });
    return end.kind === "refused" ? failedOutcome(messageFor(end.error)) : refusedOutcome(error);
  });
}

function dispatchRefusalFor(
  scope: RefusalScope & { readonly claim: FrameClaim }
): (delivery: DispatchDelivery, error: string) => Promise<void> {
  return async (delivery: DispatchDelivery, error: string): Promise<void> => {
    void scope.claim.settle(await postRefusal(scope, delivery, error));
  };
}

function refuseOffWorker(
  scope: Pick<DispatchReplyPart, "sendAnswer"> &
    Pick<PersonTurnsPart, "answerOnce"> &
    Pick<InboundDialPart, "underWay"> & {
      readonly logger: EnvoyExtensionSetup["logger"];
      readonly owner: Relay;
      readonly relayed: HandledFrame;
      readonly claim: FrameClaim;
      readonly delivery: DispatchDelivery;
      readonly error: string;
    }
): void {
  const { answerOnce, sendAnswer, underWay, logger, owner, relayed, claim, delivery, error } =
    scope;
  const session = owner.sessionID;
  releaseWaitingHandoff({ owner, claim });
  relayed.release();
  const refuse = dispatchRefusalFor({ answerOnce, sendAnswer, claim, session });
  void underWay(session, () => refuse(delivery, error)).catch((failure: unknown) => {
    logger.warn("envoy: the refusal of a person's message did not reach Dispatch", {
      error: messageFor(failure),
      messageID: delivery.id,
    });
    claim.release();
  });
}

function commandFinishFor(scope: {
  readonly logger: EnvoyExtensionSetup["logger"];
  readonly owner: Relay;
  readonly claim: RelayDeliveryClaim;
  readonly rendered: RenderInboundResult;
  readonly input: PendingDispatchInput | undefined;
}): (answer: Promise<HandledOutcome | undefined>) => void {
  const { logger, owner, claim, rendered, input } = scope;
  return (answer: Promise<HandledOutcome | undefined>): void => {
    void answer
      .then((outcome) => {
        if (outcome !== undefined) void claim.settle(outcome);
        else if (!inputWithdrawn({ input })) claim.release();
      })
      .catch((error: unknown) => {
        logger.warn("envoy: a command from Dispatch could not be settled", {
          error: messageFor(error),
          messageID: rendered.delivery?.id,
        });
        claim.release();
      })
      .finally(() => releaseWaitingHandoff({ owner, claim }));
  };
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
    void claim.settle({
      kind: "passed-over",
      shown: false,
      reason: "the targeted delivery names no reply address",
    });
  } else {
    return false;
  }
  return true;
}

async function sideQuestionAnswered(session: string, delivery: DispatchDelivery): Promise<boolean> {
  try {
    const shown = await readAttempt(
      (timeoutMs) => timedDispatchClient(timeoutMs, () => session),
      session,
      delivery
    );
    return shown?.delivery.reply_id != null;
  } catch (error) {
    if (error instanceof StopUnreadError && error.refused) return false;
    throw error;
  }
}

function showLateBtw(
  scope: Pick<PersonTurnsPart, "noteBtw"> & {
    readonly vars: EnvoyExtensionState;
    readonly relayed: HandledFrame;
    readonly rendered: RenderInboundResult;
    readonly envelope: RenderInboundResult["envelope"];
    readonly showCard: (
      content: string | readonly ContentBlock[],
      deliverAs: CardDelivery
    ) => "queued" | "closed";
  }
): void {
  const { noteBtw, vars, relayed, rendered, envelope, showCard } = scope;
  if (vars.shuttingDown) {
    relayed.nak("shutdown");
    return;
  }
  noteBtw(envelope?.event_id);
  showCard(`${storedText(rendered.content, relayed.storedAt)}\n${LATE_BTW_NOTE}`, "inert");
}

function startBtwSideTurn(
  scope: Pick<DispatchReplyPart, "sendAnswer"> &
    Pick<PersonTurnsPart, "answerOnce"> & {
      readonly vars: EnvoyExtensionState;
      readonly owner: Relay;
      readonly claim: RelayDeliveryClaim;
      readonly session: string;
      readonly delivery: DispatchDelivery;
      readonly noted: Promise<boolean>;
      readonly offWorker: (work: () => Promise<void>) => void;
      readonly refuse: (delivery: DispatchDelivery, error: string) => Promise<void>;
    }
): void {
  const {
    answerOnce,
    sendAnswer,
    vars,
    owner,
    claim,
    session,
    delivery,
    noted,
    offWorker,
    refuse,
  } = scope;
  const answer = sideTurn(vars.activeSessionContext);
  if (answer === undefined) {
    offWorker(() => refuse(delivery, "This OMP host does not support BTW delivery"));
  } else {
    offWorker(async () => {
      const address = {
        session_id: session,
        message_id: delivery.id,
        attempt: delivery.attempt,
      };
      const answering = answerOnce(address, async () => {
        if (!(await noted))
          throw new Error("the session was left before its side question was asked");
        const ask = sideTurn(vars.activeSessionContext) ?? answer;
        const result = await ask({ prompt: delivery.body }).then(
          ({ replyText }) => ({ body: replyText }),
          (error: unknown) => ({ error: messageFor(error) })
        );
        const end = await sendAnswer(delivery, session, result);
        if (end.kind === "refused") return failedOutcome(messageFor(end.error));
        if ("error" in result) return refusedOutcome(result.error);
        return {
          kind: "answered-side-question",
          shown: true,
          answer: owner.records.answered(delivery),
        };
      });
      if (await noted.catch(() => false)) void claim.settle(await answering);
    });
  }
}

function cardPictures(scope: {
  readonly rendered: RenderInboundResult;
  readonly session: string;
}): ReturnType<typeof withDeliveredPictures> {
  const { rendered, session } = scope;
  return withDeliveredPictures(
    rendered.content,
    rendered.pictures ?? [],
    () => timedDispatchClient(DELIVERY_PICTURES_TIMEOUT_MS, () => session),
    true,
    shownPictures(session)
  );
}

function* askArmingFor(
  scope: Pick<PersonTurnsPart, "isHumanDispatchCard"> & {
    readonly vars: EnvoyExtensionState;
    readonly rendered: RenderInboundResult;
    readonly session: string;
    readonly armAskAwarenessForPersonInput: EnvoyExtensionLater["armAskAwarenessForPersonInput"];
  }
): Generator<ReturnType<EnvoyExtensionLater["armAskAwarenessForPersonInput"]>, void, unknown> {
  const { isHumanDispatchCard, vars, rendered, session, armAskAwarenessForPersonInput } = scope;
  if (isHumanDispatchCard(rendered)) {
    yield armAskAwarenessForPersonInput(vars.activeSessionContext, session);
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

function* handPersonTurn(
  scope: Pick<PersonTurnsPart, "commandKind" | "runTypedInput" | "sendCommandOutcome"> &
    Pick<DispatchTurnsAndAsksPart, "notedSessionIDs"> &
    Pick<ShownPicturesPart, "markPicturesShown"> &
    Pick<UnwrittenFramesPart, "unwritten"> & {
      readonly pi: EnvoyExtensionSetup["pi"];
      readonly logger: EnvoyExtensionSetup["logger"];
      readonly relayOpen: (owner: Relay) => boolean;
      readonly owner: Relay;
      readonly session: string;
      readonly identity: HandledIdentity;
      readonly claim: RelayDeliveryClaim;
      readonly accepted: AcceptedUserTurnDelivery;
      readonly turn: AcceptedUserTurn;
      readonly input: PendingDispatchInput | undefined;
      readonly mayBeRepeat: boolean;
      readonly startCommand: StartCommand;
      readonly delivery: Awaited<ReturnType<typeof withDeliveredPictures>> | undefined;
      readonly returnSend: (() => void) | undefined;
      readonly open: boolean;
      readonly sendUserInput: EnvoyExtensionSetup["pi"]["sendUserInput"];
      readonly goBack: () => void;
      readonly offWorker: (work: () => Promise<void>) => void;
    }
): Generator<Promise<void>, void, unknown> {
  const {
    commandKind,
    runTypedInput,
    sendCommandOutcome,
    notedSessionIDs,
    markPicturesShown,
    unwritten,
    pi,
    logger,
    relayOpen,
    owner,
    session,
    identity,
    claim,
    accepted,
    turn,
    input,
    mayBeRepeat,
    startCommand,
    delivery,
    returnSend,
    open,
    sendUserInput,
    goBack,
    offWorker,
  } = scope;
  if (delivery === undefined || !open) {
    returnSend?.();
    goBack();
    return;
  }
  if (sendUserInput !== undefined && commandKind(turn.body) === "slash") {
    holdWaitingHandoff({ owner, claim, onReturn: returnSend });
    yield startCommand("slash", turn.body);
    if (inputWithdrawn({ input })) return;
    const onReturn = takeWaitingHandoff({ owner, claim });
    if (!relayOpen(owner)) {
      onReturn?.();
      goBack();
      return;
    }
  }
  owner.heldInputs.delete(claim);
  if (input !== undefined) input.state = "handed";
  const isCommand = commandKind(turn.body) !== undefined;
  const isRepeat = mayBeRepeat && !isCommand;
  const said = isRepeat ? `${turn.body}\n${MAY_BE_A_REPEAT}` : turn.body;
  const content = isRepeat ? withRepeatNote(delivery.content) : delivery.content;
  if (sendUserInput === undefined) {
    const refusal = typedInputAnswer(turn, { hostVersion: VERSION });
    if (refusal !== undefined) {
      offWorker(async () => {
        const failed = await sendCommandOutcome(accepted.delivery, session, refusal);
        void claim.settle(
          failed ?? refusedOutcome(refusal.body ?? "this host cannot run commands")
        );
      });
      return;
    }
    noteInjectedUserTurn(session, said, turn.messageId);
    notedSessionIDs.add(session);
    void Promise.resolve(
      pi.sendUserMessage(content, {
        ...(turn.mode === "aside" && { deliverAs: "aside" as const }),
      })
    ).catch((error: unknown) =>
      logger.warn(`envoy: Oh My Pi dropped the message ${turn.messageId} before its turn began`, {
        error: messageFor(error),
      })
    );
    markPicturesShown(shownPictures(session), delivery.shown);
    unwritten.awaitTurn(turn.messageId, {
      sessionID: session,
      identity,
      claim,
      via: "text",
      delivery: accepted.delivery,
      mayBeRepeat,
    });
  } else {
    unwritten.awaitTurn(turn.messageId, {
      sessionID: session,
      identity,
      claim,
      via: "typed",
      delivery: accepted.delivery,
      mayBeRepeat,
      isCommand,
    });
    runTypedInput(
      owner,
      sendUserInput,
      identity,
      accepted.delivery,
      isRepeat ? { ...turn, body: said } : turn,
      { content, pictures: delivery.shown },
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
    UnwrittenFramesPart &
    PersonTurnsPart &
    ControllerRequestsPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    continuedBy,
    pi,
    logger,
    notify,
    publishedInterface,
    inbound,
    active,
    requireEnvoy,
    sessionRegistry,
    recordOwner,
    inbox,
    acceptingDispatchAttempts,
    notedSessionIDs,
    markPicturesShown,
    ensureConnection,
    underWay,
    postDispatchReply,
    sendAnswer,
    stopAnswers,
    sendCommandOutcome,
    cardNotShown,
    unwritten,
    sendNotice,
    btwEvents,
    noteBtw,
    answers,
    answerKey,
    answerOnce,
    refuseCommand,
    commandTimeLeft,
    checkCommandTime,
    cancelReturnedShell,
    holdCommand,
    runShellCommandTurn,
    runTypedInput,
    isHumanDispatchCard,
    commandKind,
    heldByRecords,
    relayDispatch,
    shownAttemptOf,
    movedBtwFile,
    readMovedBtw,
    rememberMovedBtw,
    replyToMovedBtw,
    settleMovedBtw,
    sessionStays,
    acceptForHandoff,
    recoverCommand,
    checkControllerRequest,
  } = scope;
  const heldMessagesOf = heldMessagesOfSessions();
  const heldBy = (sessionID: string): HeldMessages =>
    heldMessagesOf({
      sessionID,
      dispatch: async (timeoutMs) =>
        hostSessionID() === sessionID ? timedDispatchClient(timeoutMs, () => sessionID) : undefined,
      log: (message, detail) => logger.warn(message, detail),
      startTimer: (run, delayMs) => plainTimers.setTimeout(run, delayMs),
    });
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
  const createRelayDeliveryClaim = (owner: Relay, relayed: HandledFrame): RelayDeliveryClaim => {
    let handing = false;
    let releasedWhileHanding = false;
    let finished = false;
    let correction: PromiseWithResolvers<HandledOutcome> | undefined;
    const claim: RelayDeliveryClaim = {
      releaseReservation: () => {
        owner.pendingInputs.delete(claim);
        owner.heldInputs.delete(claim);
      },
      settle: async (outcome) => {
        claim.releaseReservation();
        correction?.resolve(outcome);
        if (!finished) {
          finished = true;
          relayed.complete(outcome);
        }
        return (await relayed.savedKind) === outcome.kind;
      },
      reopen: () => {
        correction = Promise.withResolvers<HandledOutcome>();
        relayed.correct(correction.promise);
      },
      release: () => {
        claim.releaseReservation();
        correction?.reject(new FrameReturnedError("claim_release"));
        if (finished) return;
        finished = true;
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
    relayClaims.add(claim);
    return claim;
  };

  const followsOf = (session: string): readonly string[] | undefined =>
    session === vars.sessionID ? [...followed] : undefined;
  const endFollowsAsTool = async (
    context: SessionContext | undefined,
    topics: readonly string[],
    closedAt: number | undefined,
    isPending?: () => Promise<boolean>
  ): Promise<void> => {
    if (context === undefined) throw new LoggableError("the session has no context yet");
    const { content, details, isError } = await later.execute(
      EnvoyToolOperation.unsubscribe,
      { topics: [...topics] },
      context,
      undefined,
      { issuedAt: closedAt, isPending }
    );
    const [answer] = content;
    const thrown = answer?.type === "text" ? answer.text : "";
    const error = isError === true ? thrown : details.registration_error;
    if (error !== undefined) throw new LoggableError(messageFor(error));
    if (details.saved === false) throw new LoggableError(FOLLOW_NOT_SAVED);
  };
  const endSessionFollows = async (
    session: string,
    topics: readonly string[],
    closedAt: number | undefined,
    isPending?: () => Promise<boolean>
  ): Promise<void> => {
    if (session !== vars.sessionID) throw new LoggableError("the session was left");
    await endFollowsAsTool(vars.activeSessionContext, topics, closedAt, isPending);
  };
  const followAskedAt = (topic: string): number | undefined =>
    topicTurns.ownAskAt(topic, Number.POSITIVE_INFINITY);
  const restoreSessionFollows = async (
    session: string,
    topics: readonly PullRequestFollowToRestore[]
  ): Promise<void> => {
    await inTopicTurns(
      topics.map(({ topic }) => topic),
      async () => {
        if (!sessionOpen(session)) throw new LoggableError("the session was left");
        const native = nativeOf(vars);
        await native?.registry.sync();
        if (!sessionOpen(session)) throw new LoggableError("the session was left");
        const willing = topics.filter(({ topic }) => !followed.blockedPullRequestBases.has(topic));
        for (const { topic, askedAt } of willing) {
          if (!followed.has(topic)) followAnew(topic, askedAt ?? 0, topicTurns.newest());
        }
        followed.ask(willing.filter(({ named }) => named === true).map(({ topic }) => topic));
        if ((await ledgerFollowedChanged()) === false) throw new LoggableError(FOLLOW_NOT_SAVED);
        if (!sessionOpen(session)) throw new LoggableError("the session was left");
        await registerSession();
      }
    );
  };

  const renderFrame = (
    { data, subject, late }: Pick<ConsumerFrame, "data" | "subject" | "late">,
    session: string,
    wholeBody?: WholeBody,
    reofferChecks?: (raw: string) => void
  ) =>
    renderInbound(data, session, subject, wholeBody, {
      skipNothing: publishedInterface?.roleClaim.controllerProcess === true,
      late,
      follows: followsOf(session),
      currentFollows: () => followsOf(session),
      reofferChecks,
      askedFollows: session === vars.sessionID ? followed.asked() : undefined,
      followedAfter: session === vars.sessionID ? topicTurns.isFollowedAfterClose : undefined,
    });

  const wentBack = returnsLog((line) => logger.warn(`envoy: ${line}`));
  const deliver = async (
    owner: Relay,
    relayed: ConsumerFrame,
    reoffered?: string
  ): Promise<void> => {
    const session = owner.sessionID;
    later.checkIns.inbound(relayed.data, session);
    const rendered = renderFrame(relayed, session, undefined, (raw) => {
      if (!relayOpen(owner)) return;
      const id = `reinstated-check:${crypto.randomUUID()}`;
      void deliver(
        owner,
        {
          ...relayed,
          data: raw,
          done: () => undefined,
          nak: () => undefined,
          release: () => undefined,
          claimFirstHandling: undefined,
        },
        id
      ).catch((error: unknown) =>
        logger.warn(`envoy: a reinstated check settlement was not shown: ${messageFor(error)}`)
      );
    });
    const reopen = pullRequestReopenSeen(rendered);
    if (reopen !== undefined) {
      await owner.records.save("native-session", { pullRequestReopened: reopen });
      await owner.retryClosedFollows();
    }
    const eventID = rendered.envelope?.event_id;
    const movable = movedBtwFor({ movedBtwFile, rendered, relayed, session });
    const movedBtw = movedBtwReceiptStep({
      readMovedBtw,
      replyToMovedBtw,
      settleMovedBtw,
      logger,
      owner,
      relayed,
      session,
      movable,
    });
    const endCopy = isTargetedPost(rendered.delivery)
      ? holdAttempt(owner.seen, rendered.delivery, rendered.envelope?.issued_at)
      : undefined;
    if (movedBtw !== undefined) return movedBtw.result;
    const identity =
      reoffered === undefined
        ? frameIdentity(session, rendered, relayed)
        : noticeIdentity(session, reoffered, rendered.content);
    const onNative = vars.way?.transport.untilEnded(identity);
    if (onNative !== undefined) {
      relayed.release();
      await onNative;
    }
    const placed = Promise.withResolvers<void>();
    const admitted = Promise.withResolvers<void>();
    const effect = Promise.withResolvers<HandledOutcome>();
    for (const { promise } of [admitted, effect]) promise.catch(() => undefined);
    let handed = false;
    let ended = false;
    let corrected: Promise<void> | undefined;
    const fail = (error: unknown): void => {
      ended = true;
      admitted.reject(error);
      effect.reject(error);
    };
    let begin: BeginCommand | undefined;
    const command: FrameCommand = {
      isCommand:
        !rendered.skip &&
        isUserTurnCandidate(rendered) &&
        commandKind(rendered.delivery.body) !== undefined,
      start: async (kind, text) => {
        const { delivery } = rendered;
        if (delivery === undefined || begin === undefined)
          throw new Error("only a person's message starts a command");
        const address = {
          session_id: session,
          message_id: delivery.id,
          attempt: delivery.attempt,
        };
        checkCommandTime(owner, input);
        await begin(text);
        if (kind === "shell") claim?.releaseReservation();
        await owner.records.saveEntry(COMMAND_RECEIPT_ENTRY, startedReceipt(address, kind));
        checkCommandTime(owner, input);
      },
    };
    const handOver = (begins: BeginCommand): DeliveryWork<HandledOutcome> => {
      begin = begins;
      if (!ended) {
        void underWay(session, () =>
          handFrame(owner, frame, rendered, identity, claim, input, movable, command)
        ).then(() => {
          handed = true;
          frame.release();
          placed.resolve();
        }, fail);
      }
      return { admitted: admitted.promise, effect: effect.promise };
    };
    let savedClose = false;
    const work = owner.records.deliver({
      identity,
      signal: owner.closing.signal,
      effect: handOver,
      facts: (outcome) => {
        const close =
          outcome.kind === "conversation"
            ? pullRequestCloseShown(rendered, {
                askedFollows: () => followed.asked(),
                followAskedAt,
              })
            : undefined;
        savedClose = close !== undefined;
        return {
          pullRequestClose: close,
          pullRequestChecks: rendered.pullRequestChecksEvidence?.(),
        };
      },
      waitsForRecords: () =>
        input === undefined ? () => undefined : owner.held.holds(input.claim),
      ...(command.isCommand && {
        command: {
          text: rendered.delivery?.body ?? "",
          authoritativeCreatedAt: rendered.envelope?.issued_at,
          withStart: async (reserve: () => Promise<void>) => handOver(reserve),
        },
      }),
      recoverCommand: () => ({
        admitted: Promise.resolve(),
        effect: recoverCommand(owner, rendered.delivery),
      }),
      ...(isUserTurnCandidate(rendered) && {
        tellHidden: () =>
          postRefusal(
            { answerOnce, sendAnswer, session },
            rendered.delivery,
            SHOWN_BEFORE_UPDATE_REFUSAL
          ),
      }),
    });
    void work.effect.then(
      ({ kind }) => {
        rendered.discardPullRequestCard?.();
        if (kind === "withdrawn") endCopy?.();
        if (kind === "conversation" && savedClose)
          void owner.retryClosedFollows().catch(() => undefined);
      },
      () => {
        rendered.discardPullRequestCard?.();
        endCopy?.();
      }
    );
    const frame: HandledFrame = {
      ...relayed,
      savedKind: work.effect.then(
        ({ kind }) => kind,
        () => undefined
      ),
      release: () => admitted.resolve(),
      complete: (outcome) => {
        ended = true;
        admitted.resolve();
        effect.resolve(outcome);
        if (vars.stoppedRelay === owner && transcriptSessionID() === session) {
          void owner.records.complete(identity, outcome).catch(() => undefined);
        }
      },
      correct: (told) => {
        told.catch(() => undefined);
        corrected = work.effect.then(async ({ kind }) => {
          if (kind === "withdrawn") await owner.records.complete(identity, await told);
        });
        corrected.catch(() => undefined);
      },
      nak: (refusal = "other") => {
        relayed.nak(refusal);
        fail(new FrameReturnedError(refusal));
      },
    };
    const claim = rendered.skip ? undefined : createRelayDeliveryClaim(owner, frame);
    let input: PendingDispatchInput | undefined;
    if (claim !== undefined && isUserTurnCandidate(rendered)) {
      const { delivery } = rendered;
      input = newPendingInput({
        session,
        delivery,
        identity,
        claim,
        work,
        mayBeRepeat: mayRepeatCard(owner, identity)
          ? "yes"
          : earlierAttempts(owner, identity).length > 0
            ? "until-read"
            : "no",
      });
      if (!owner.works.has(work)) {
        owner.heldInputs.set(claim, input);
        const unqueued = owner.held.queued(claim);
        void admitted.promise.then(unqueued, unqueued);
        void work.effect.then(unqueued, unqueued);
      }
    }
    owner.works.add(work);
    relayed.release();
    void work.effect
      .finally(() => {
        if (claim !== undefined) owner.heldInputs.delete(claim);
      })
      .then(() => corrected)
      .then(
        () => {
          failedFrames.delete(eventID ?? "");
          relayed.done();
          if (handed) owner.delivery.persist();
          placed.resolve();
        },
        (error: unknown) => {
          if (owner.closing.signal.aborted) relayed.nak(closedRelayRefusal());
          else if (error instanceof FrameReturnedError) relayed.nak(error.refusal);
          else if (error instanceof StopUnreadError && !error.refused) {
            wentBack(session, error);
            relayed.nak("other");
          } else if (handed) relayed.nak("other");
          else {
            failedFrames.set(eventID ?? "", identity);
            placed.reject(error);
            return;
          }
          placed.resolve();
        }
      );
    await placed.promise;
  };

  const handFrame = async (
    owner: Relay,
    relayed: HandledFrame,
    first: RenderInboundResult,
    identity: HandledIdentity,
    claim: RelayDeliveryClaim | undefined,
    held: PendingDispatchInput | undefined,
    movable: MovableBtw | undefined,
    command: FrameCommand
  ): Promise<void> => {
    const session = owner.sessionID;
    let rendered = first;
    const returnBtw = movedBtwReturn({
      rememberMovedBtw,
      replyToMovedBtw,
      relayOpen,
      sessionStays,
      owner,
      relayed,
      session,
      claim,
      movable,
    });
    if (claim !== undefined) owner.waitingHandoffs.set(claim, returnBtw);
    try {
      const checking = controllerRequestCheck({
        checkControllerRequest,
        publishedInterface,
        owner,
        relayed,
        claim,
        rendered,
        input: held,
      });
      if (checking !== undefined) {
        const checked = await checking;
        if (inputWithdrawn({ input: held })) return;
        if (checked === undefined) {
          if (claim !== undefined) owner.heldInputs.delete(claim);
          return;
        }
        rendered = renderFrame(relayed, session, checked);
      }
      const turnSteps = acceptPersonTurn({
        acceptingDispatchAttempts,
        underWay,
        sendAnswer,
        answers,
        answerKey,
        answerOnce,
        refuseCommand,
        holdCommand,
        commandTimeLeft,
        cancelReturnedShell,
        commandKind,
        shownAttemptOf,
        recoverCommand,
        acceptForHandoff,
        unwritten,
        logger,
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
        command,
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
      if (step.value === undefined) {
        if (claim !== undefined) owner.heldInputs.delete(claim);
        return;
      }
      const { outcome, acceptance } = step.value;
      const removal = removalIn(rendered, relayed);
      if (removal !== undefined) {
        relayed.release();
        await owner.followsBack.promise;
      }
      const handoff = owner.handoff.then(async () => {
        await acceptance;
        if (outcome.settledHere) return;
        if (returnBtw?.() === true) return;
        if (removal !== undefined && relayOpen(owner)) await owner.removals.carryOut(removal);
        if (outcome.accepted === undefined && !relayOpen(owner)) {
          if (claim !== undefined) owner.waitingHandoffs.delete(claim);
          relayed.nak(closedRelayRefusal());
          if (!vars.shuttingDown && claim !== undefined && rendered.delivery !== undefined) {
            cardNotShown(session, identity);
          }
          return;
        }
        if (claim === undefined) {
          relayed.complete({
            kind: "passed-over",
            shown: false,
            reason: "the event shows to nobody in this session",
          });
          return;
        }
        if (outcome.accepted === undefined && returnBtw === undefined)
          owner.waitingHandoffs.delete(claim);
        return handDelivery(
          owner,
          relayed,
          rendered,
          identity,
          claim,
          outcome.accepted,
          command.start,
          returnBtw,
          outcome.input,
          held,
          held === undefined ? mayRepeatCard(owner, identity) : held.mayBeRepeat === "yes"
        );
      });
      owner.handoff = handoff.catch(() => undefined);
      relayed.release();
      await handoff;
    } catch (error) {
      if (claim !== undefined) {
        owner.waitingHandoffs.delete(claim);
        claim.releaseReservation();
      }
      logger.warn(`envoy: failed to deliver envelope ${rendered.envelope?.event_id ?? "unknown"}`, {
        error: messageFor(error),
      });
      throw error;
    }
  };

  const handDelivery = async (
    owner: Relay,
    relayed: HandledFrame,
    initial: RenderInboundResult,
    identity: HandledIdentity,
    claim: RelayDeliveryClaim,
    accepted: HandoffAcceptance | undefined,
    startCommand: StartCommand,
    returnBtw: (() => boolean) | undefined,
    input: PendingDispatchInput | undefined,
    held: PendingDispatchInput | undefined,
    mayBeRepeat: boolean
  ): Promise<void> => {
    const session = owner.sessionID;
    let rendered = initial;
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
    const goBack = (): void => {
      logger.warn("envoy: a delivery was not taken here; the session it names is closed", {
        addressed: session,
        eventID: envelope?.event_id,
        open: vars.sessionID,
      });
      claim.release();
    };
    const showCard = (
      content: string | readonly ContentBlock[],
      deliverAs: CardDelivery
    ): "queued" | "closed" => {
      if (!relayOpen(owner)) {
        cardNotShown(session, identity);
        claim.release();
        return "closed";
      }
      return unwritten.sendCard(
        session,
        content,
        deliverAs,
        identity,
        claim,
        rendered.delivery,
        isUserTurnCandidate(rendered),
        {
          topic: envelope?.topic ?? publicForm(relayed.subject),
          byPerson: dispatchByPerson(rendered),
          turn: held === undefined || !takesCardsBack(vars) ? undefined : handedTurn(held, "card"),
          isCurrent: () => relayOpen(owner),
        }
      );
    };
    const untilAnswering = (): Promise<void> =>
      owner.records.untilAnswering().catch((error: unknown) => {
        if (relayOpen(owner)) throw error;
      });
    const refuse = dispatchRefusalFor({ answerOnce, sendAnswer, claim, session });
    const offWorker = (work: () => Promise<void>): void => {
      void underWay(session, work).catch((error: unknown) => {
        logger.warn(`envoy: failed to deliver envelope ${envelope?.event_id ?? "unknown"}`, {
          error: messageFor(error),
        });
        claim.release();
      });
    };
    const finishCommand = commandFinishFor({ logger, owner, claim, rendered, input });
    const endRefusedStart = async (
      error: unknown,
      delivery: DispatchDelivery
    ): Promise<HandledOutcome | undefined> => {
      const isRefused = error instanceof StartRefusedError;
      if (!isRefused && !(error instanceof CommandLateError)) throw error;
      if (isRefused && error.isTakenBack && inputWithdrawn({ input })) return undefined;
      claim.releaseReservation();
      releaseWaitingHandoff({ owner, claim });
      if (isRefused && error.isTakenBack)
        return { kind: "withdrawn", shown: false, reason: WITHDRAWN_UNHANDED };
      if (isRefused) return await recoverCommand(owner, delivery);
      const address = { session_id: session, message_id: delivery.id, attempt: delivery.attempt };
      return await refuseCommand(delivery, address, COMMAND_LATE_REPLY, "not_sent");
    };
    return claim.handoff(async () => {
      if (inputWithdrawn({ input })) return;
      const shell =
        accepted !== undefined && commandKind(accepted.turn.body) === "shell"
          ? shellCommandFrom(accepted.turn.body)
          : undefined;
      if (accepted !== undefined && shell !== undefined) {
        if (!relayOpen(owner)) {
          takeWaitingHandoff({ owner, claim })?.();
          goBack();
          return;
        }
        if (envelope !== undefined) noteInbox(envelope);
        finishCommand(
          underWay(session, () =>
            runShellCommandTurn(owner, identity, claim, accepted, shell, startCommand, input)
          ).catch((error: unknown) => endRefusedStart(error, accepted.delivery))
        );
        return;
      }
      const cut = accepted === undefined ? rendered.cutItem : undefined;
      const wasOpen = sessionOpen(session);
      if (accepted === undefined) {
        rendered = await renderWithWholeBody(
          rendered,
          session,
          (ms) => timedDispatchClient(ms, () => session),
          (whole) => renderFrame(relayed, session, whole)
        );
        if (!relayOpen(owner)) {
          cardNotShown(session, identity);
          claim.release();
          return;
        }
        if (inputWithdrawn({ input: held })) return;
        await untilAnswering();
        if (inputWithdrawn({ input: held })) return;
      }
      if (returnBtw?.() === true) return;
      if (envelope !== undefined && accepted === undefined) {
        noteInbox(envelope);
      }
      if (
        refusedDispatchDelivery({
          logger,
          publishedInterface,
          rendered,
          claim,
          offWorker,
          refuse,
        })
      )
        return;
      const isAnswering =
        rendered.delivery !== undefined &&
        answers.has(
          answerKey({
            session_id: session,
            message_id: rendered.delivery.id,
            attempt: rendered.delivery.attempt,
          })
        );
      if (rendered.delivery?.mode === "btw" && relayed.late === true && !isAnswering) {
        if (relayOpen(owner) && (await sideQuestionAnswered(session, rendered.delivery))) {
          void claim.settle({
            kind: "answered-side-question",
            shown: true,
            answer: owner.records.answered(rendered.delivery),
          });
          return;
        }
        if (inputWithdrawn({ input: held })) return;
        await owner.records.save("hand-over", { identity });
        if (inputWithdrawn({ input: held })) return;
        showLateBtw({
          noteBtw,
          vars,
          relayed,
          rendered,
          envelope,
          showCard: (content, deliverAs) =>
            showCard(mayBeRepeat ? withRepeatNote(content) : content, deliverAs),
        });
        owner.heldInputs.delete(claim);
      } else if (rendered.delivery?.mode === "btw") {
        const delivery = rendered.delivery;
        const noteSideQuestion = async (): Promise<boolean> => {
          await owner.records.save("hand-over", { identity }).catch((error: unknown) => {
            if (relayOpen(owner)) throw error;
          });
          return sessionStays(owner) || returnBtw?.() !== true;
        };
        const noted =
          isAnswering || sideTurn(vars.activeSessionContext) === undefined
            ? Promise.resolve(true)
            : noteSideQuestion();
        startBtwSideTurn({
          answerOnce,
          sendAnswer,
          vars,
          owner,
          claim,
          session,
          delivery,
          noted,
          offWorker,
          refuse,
        });
        if (!(await noted)) return;
        noteBtw(envelope?.event_id);
        owner.waitingHandoffs.delete(claim);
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
          const card = await cardPictures({ rendered, session });
          if (inputWithdrawn({ input: held })) return;
          for (const arming of askArmingFor({
            isHumanDispatchCard,
            vars,
            rendered,
            session,
            armAskAwarenessForPersonInput,
          })) {
            await arming;
            if (inputWithdrawn({ input: held })) return;
          }
          const note = () => owner.records.save("hand-over", { identity });
          const noted = held === undefined ? note() : heldByRecords(owner, held, note);
          await noted.catch((error: unknown) => {
            if (relayOpen(owner)) throw error;
          });
          if (inputWithdrawn({ input: held })) return;
          if (vars.shuttingDown) {
            relayed.nak("shutdown");
            return;
          }
          const handoff = rendered.pullRequestCardAtHandoff;
          const prepared = handoff === undefined ? card.content : handoff(rendered.content);
          const content = prepared instanceof Promise ? await prepared : prepared;
          if (inputWithdrawn({ input: held })) return;
          if (content === undefined) {
            await claim.settle({
              kind: "passed-over",
              shown: false,
              reason: "the check settlement changed before display",
            });
            return;
          }
          const outcome = showCard(
            mayBeRepeat ? withRepeatNote(content) : content,
            rendered.startsTurn === false
              ? "inert"
              : rendered.delivery?.mode === "aside"
                ? "aside"
                : "card"
          );
          if (outcome !== "closed") owner.heldInputs.delete(claim);
          if (outcome !== "closed") markPicturesShown(shownPictures(session), card.shown);
        } else {
          const { turn } = accepted;
          if (inputWithdrawn({ input })) return;
          const pictures = personTurnPictures({
            relayOpen,
            owner,
            turn,
            session,
            input,
          });
          const delivery = pictures === undefined ? undefined : await pictures;
          await untilAnswering();
          if (inputWithdrawn({ input })) return;
          const returnSend = owner.waitingHandoffs.get(claim);
          owner.waitingHandoffs.delete(claim);
          const open = relayOpen(owner);
          if (open && envelope !== undefined) noteInbox(envelope);
          const sendUserInput = pi.sendUserInput;
          try {
            for (const saving of handPersonTurn({
              commandKind,
              runTypedInput,
              sendCommandOutcome,
              notedSessionIDs,
              markPicturesShown,
              unwritten,
              pi,
              logger,
              relayOpen,
              owner,
              session,
              identity,
              claim,
              accepted,
              turn,
              input,
              mayBeRepeat,
              startCommand,
              delivery,
              returnSend,
              open,
              sendUserInput,
              goBack,
              offWorker,
            }))
              await saving;
          } catch (error) {
            const isRefused =
              error instanceof StartRefusedError || error instanceof CommandLateError;
            if (!isRefused) throw error;
            finishCommand(endRefusedStart(error, accepted.delivery));
          }
        }
      }
    });
  };

  const RESUBSCRIBE_DELAY_MS = Number(process.env.ENVOY_RESUBSCRIBE_DELAY_MS ?? "") || 5_000;

  const followed = new FollowedTopics(
    [],
    (topic) => isOpening() && ledger?.state().asked?.includes(topic) === true
  );
  const subagentTargets = new Map<SubagentTopicTarget, string>();
  const openTargets = (): readonly SubagentTopicTarget[] => {
    const lineage = continuedBy(vars.sessionID);
    return [...subagentTargets].flatMap(([target, parentID]) =>
      lineage.includes(parentID) ? [target] : []
    );
  };
  const directSubagents = new Map<string, DirectSubagent>();
  const attachedSubagents = new Map<string, SubagentTopicTarget>();
  const parentFollowSince = new Map<string, number>();
  const pendingSubagentRemovals = new Set<string>();
  const refusedFollows = new RefusedFollows();
  const pendingFollows = new Set<PendingFollow>();
  const releasesOnWire = new Map<string, Promise<void>>();
  const releaseAtListener = async (
    id: string,
    topics: readonly string[],
    exactShortKeys: readonly string[] = [],
    warnings?: FollowRelease["warnings"]
  ): Promise<{ readonly answer: UnfollowAnswer; readonly error?: unknown }> => {
    if (active === undefined) return { answer: "unanswered" };
    const observed = shortRegistryKeysFor(id);
    const isNative = nativeOf(vars)?.sessionID === id;
    try {
      const release = sessionRegistry().unsubscribe({
        sessionID: id,
        topics: isNative ? [...new Set(topics.flatMap(topicForms))] : topics,
        exactTopics: true,
        shortRegistryKeys: observed,
        exactShortKeys,
      });
      recordLatest(releasesOnWire, id, Promise.allSettled([releasesOnWire.get(id), release]));
      await release;
    } catch (error) {
      if (warnings !== undefined) {
        logger.warn(
          isBusUnanswered(error) ? busUnansweredRemoval(warnings.what) : warnings.failed,
          { topics, sessionID: id, error: messageFor(error) }
        );
      }
      return { answer: unfollowRefusal(error), error };
    }
    for (const topic of [...topics, ...exactShortKeys]) {
      observed?.delete(normalizeSubscriptionTopic(topic));
    }
    return { answer: "committed" };
  };
  const releasedFollows = async (
    id: string,
    topics: readonly string[],
    shortKeys?: readonly string[],
    saves = new FollowSaves()
  ): Promise<void> => {
    if (!sessionOpen(id)) return;
    const held = new Set(registrationFollows());
    vars.relay?.delivery.unfollow(topics.filter((topic) => !held.has(topic)));
    await saves.settle(ledger?.released(topics, shortKeys));
  };
  const releaseFollows = async (
    id: string,
    { warnings, ...removal }: FollowRelease,
    saves = new FollowSaves()
  ): Promise<FollowReleased> => {
    let error: unknown;
    const released = await removeTopics(topicTurns, {
      isFollowed: (topic) =>
        id === vars.sessionID &&
        (parentTopicHeld(topic) || childTopicHeld(topic) || topicTurns.isAwaited(topic)),
      cleared: (topics) => releasedFollows(id, topics, removal.shortKeys, saves),
      ...removal,
      send: async (topics) => {
        const sent = await releaseAtListener(id, topics, removal.shortKeys, warnings);
        error = sent.error;
        return sent.answer;
      },
    });
    return { ...released, error };
  };
  const childTopicHeld = (topic: string): boolean => {
    const interest = legacyTwin(topic) ?? topic;
    if (directSubagents.has(interest)) return true;
    for (const target of openTargets()) {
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
    for (const topic of drainingFollows) if (!followed.has(topic)) yield topic;
    for (const target of openTargets()) {
      if (target.open()) yield* target.topics.keys();
    }
  }
  const releaseReturned = (id: string, row: readonly string[]): void => {
    if (vars.shuttingDown || !sessionOpen(id)) return;
    const returned = topicTurns.returned(row);
    const isFollowed = (topic: string): boolean =>
      childTopicHeld(topic) || parentTopicHeld(topic, registrationFollows());
    if (returned.every(isFollowed)) return;
    const warnings = {
      failed:
        "envoy: could not take out topics that came back after the session left them; the next resume takes them out",
      what: "topics that came back after the session left them",
    };
    later
      .inTopicTurns(
        returned,
        async () => {
          await later.registrations.onWire(id);
          if (vars.shuttingDown || !sessionOpen(id)) return;
          await releaseFollows(id, { topics: returned, isFollowed, warnings });
        },
        later.sharedInterestTurns
      )
      .catch((error: unknown) => logger.warn(warnings.failed, { error: messageFor(error) }));
  };
  function* parentFollows(delivery?: ConsumerDelivery): Iterable<Follow> {
    for (const topic of followed) yield [topic, { since: parentFollowSince.get(topic) ?? 0 }];
    if (delivery === undefined || drainingFollows.size === 0) return;
    const { follows, ended } = delivery.snapshot();
    for (const topic of drainingFollows) {
      const since = follows[topic];
      if (since !== undefined) yield [topic, { since, until: ended?.[topic] }];
    }
  }
  function* subagentFollows({ topics }: SubagentTopicTarget): Iterable<Follow> {
    for (const [topic, { since }] of topics) yield [topic, { since }];
  }
  const endedOfSubagent = (
    { topics }: SubagentTopicTarget,
    named: readonly string[],
    askedAt = Number.POSITIVE_INFINITY
  ): readonly string[] =>
    endedTopics(named, (topic) => topics.get(topic)?.isAsked === true, topics.keys()).filter(
      (topic) => {
        const followedAt = topics.get(topic)?.askedAt ?? Number.NEGATIVE_INFINITY;
        return askedAt >= followedAt - FOLLOW_CLOCK_ALLOWANCE_MS;
      }
    );
  const followingSubagents = (mail: StoredMail): readonly SubagentTopicTarget[] =>
    reachesPrivateStreamSubject("", mail.subject)
      ? []
      : openTargets().filter(
          (target) => target.open() && isFollowedMail(subagentFollows(target), mail)
        );
  const leaveSubagentTopics = (): void => {
    directSubagents.clear();
    subagentMail.clear();
    vars.stopDirectRosterWatch?.();
    vars.stopDirectRosterWatch = undefined;
    pendingSubagentRemovals.clear();
    vars.hasRelayedSubagentTopics = openTargets().length > 0;
    parentFollowSince.clear();
  };
  const clearSubagentTopics = (): void => {
    for (const target of subagentTargets.keys()) target.topics.clear();
    subagentTargets.clear();
    leaveSubagentTopics();
  };
  later.leaveSubagentTopics = leaveSubagentTopics;
  const shortRegistryKeysFor = (id: string) =>
    vars.shortRegistry?.sessionID === id ? vars.shortRegistry.keys : undefined;

  const topicTurns = createTopicTurns();
  const drainingFollows = new Set<string>();
  const askedFollowSince = (subject: string): number | undefined => {
    if (vars.relay === undefined || !drainingFollows.has(subject)) return undefined;
    const { follows, ended } = vars.relay.delivery.snapshot();
    return ended?.[subject] === undefined ? follows[subject] : undefined;
  };
  const followOnly = (subject: string, at?: number, asked?: number): boolean => {
    const since = askedFollowSince(subject) ?? Date.now();
    topicTurns.follow([subject], at ?? since, asked);
    if (drainingFollows.delete(subject)) vars.relay?.delivery.resumeFollows([subject]);
    if (followed.has(subject)) return false;
    followed.add(subject);
    if (vars.hasRelayedSubagentTopics) parentFollowSince.set(subject, Math.min(at ?? since, since));
    return true;
  };
  const followSaved = (subject: string, saved: SavedFollows | undefined): void => {
    const since = saved?.position?.follows[subject] ?? 0;
    followOnly(subject, since);
    const askedAt = saved?.lastAskAt.get(subject);
    if (askedAt !== undefined)
      topicTurns.follow([subject], Math.max(since, Math.min(askedAt, Date.now())));
  };
  const followNew = (topic: string): readonly string[] =>
    expandSubscriptionTopics([topic]).filter((subject) => followOnly(subject));
  const follow = (topic: string): boolean => followNew(topic).length > 0;
  const dropFollow = (subject: string): boolean => {
    parentFollowSince.delete(subject);
    for (const pending of pendingFollows) pending.subjects.delete(subject);
    return followed.delete(subject);
  };
  const followAnew = (subject: string, at: number, asked: number): boolean => {
    const lasts =
      followed.has(subject) ||
      drainingFollows.has(subject) ||
      childTopicHeld(subject) ||
      savedWhileOpening().includes(subject);
    if (!lasts) vars.relay?.delivery.unfollow([subject]);
    const isNew = followOnly(subject, at, asked);
    if (isNew) vars.relay?.delivery.adoptFollows([subject], at);
    return isNew;
  };
  const moveOwnFollows = (isContinued: boolean): void => {
    if (!isContinued) topicTurns.forgetFollowTimes();
    topicTurns.moveTo(vars.sessionID, isContinued);
    if (isContinued) return;
    const notices = new Set(later.registrationState.pluginRoleSubjects());
    for (const subject of [...followed]) {
      followed.unask(subject);
      if (notices.has(subject)) later.registrationState.releaseNotice(subject);
      else if (later.roleTopicFollows.has(subject)) later.roleTopicFollows.releaseOwn(subject);
      else dropFollow(subject);
    }
  };
  later.moveOwnFollows = moveOwnFollows;
  const settlePendingFollows = (visit: RegistrationVisit, carried: readonly string[]): void => {
    let ended = false;
    for (const pending of pendingFollows) {
      if (pending.visit !== visit) continue;
      for (const subject of carried) {
        if (pending.subjects.delete(subject)) ended = true;
        if (pending.claimed.delete(subject)) ended = true;
      }
      if (pending.subjects.size === 0 && pending.claimed.size === 0) pendingFollows.delete(pending);
    }
    if (!ended) return;
    ledgerFollowedChanged().catch((error: unknown) => {
      logger.warn(
        "envoy: the topics a registration of this visit carried stay out of the ledger until it is written next",
        { error: messageFor(error) }
      );
    });
  };
  const undoPendingFollows = (): void => {
    const notices = new Set(later.registrationState.pluginRoleSubjects());
    const undone = [...pendingFollows].flatMap(({ subjects, claimed }) => [
      ...subjects,
      ...claimed,
    ]);
    for (const subject of [...undone, ...topicTurns.leftToWaiting()]) {
      followed.unask(subject);
      if (notices.has(subject)) later.registrationState.releaseNotice(subject);
      else if (later.roleTopicFollows.has(subject)) later.roleTopicFollows.releaseOwn(subject);
      else dropFollow(subject);
    }
    pendingFollows.clear();
  };
  later.undoPendingFollows = undoPendingFollows;
  later.pendingFollowSubjects = () => {
    const notices = new Set(later.registrationState.pluginRoleSubjects());
    const undone = [...pendingFollows].flatMap(({ subjects, claimed }) => [
      ...subjects,
      ...claimed,
    ]);
    return {
      undone,
      owed: undone.filter(
        (subject) => !notices.has(subject) && !later.roleTopicFollows.has(subject)
      ),
    };
  };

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
    inbox.note(envelope, senderLabel(envelope));
  };

  const followedSubjects = (): string[] => {
    if (vars.sessionID === "") return [];
    const leftToWaiting = new Set(topicTurns.leftToWaiting());
    return replayFollowedSubjects(
      legacyAgentSubject(vars.sessionID),
      followed,
      (subject) => leftToWaiting.has(subject) || later.registrationState.isRoleBound(subject)
    );
  };

  const removalIn = (
    { delivery, envelope }: RenderInboundResult,
    frame: Pick<ConsumerFrame, "data" | "storedAtMs">
  ): RemovalRequest | undefined =>
    delivery === undefined && envelope?.source === "dispatch"
      ? removalRequest(frame, vars.sessionID, (line) => logger.warn(`envoy: ${line}`))
      : undefined;

  const nativeRemovals = (id: string): NativeRemovalHost => ({
    dispatch: (timeoutMs) => timedDispatchClient(timeoutMs, () => id),
    followed,
    turns: topicTurns,
    isFollowed: (topic) => parentTopicHeld(topic) || childTopicHeld(topic),
    isFollowedAfter: (topic, askedAt) => topicTurns.isFollowedAfter(topic, askedAt),
    async takeOut(topics, named, askedAt) {
      followed.blockRemovedPullRequestBases(named, topics, askedAt);
      for (const topic of topics) dropFollow(topic);
      for (const target of openTargets()) {
        const ends = endedOfSubagent(target, named, askedAt);
        const held = ends.filter((topic) => target.topics.has(topic));
        if (held.length === 0) continue;
        later.removeSubagentTopics(target, held).catch((error: unknown) => {
          logger.warn("envoy: a subagent's follow was not taken out of the registry", {
            topics: held,
            error: messageFor(error),
          });
        });
        if (!target.open()) continue;
        const ended = held.filter((topic) => !held.includes(`${topic}.>`)).join(", ");
        target.notice?.(
          envoyNoticeText({ notice: `A person ended your subscription to ${ended}.` })
        );
      }
      await ledgerFollowedChanged(topics);
      void Promise.resolve()
        .then(() => registerSession())
        .catch(() => undefined);
    },
    inTurn: (topics, ask) =>
      inTopicTurns(
        topics,
        async () => {
          await later.registrations.onWire(id);
          return await ask();
        },
        later.sharedInterestTurns
      ),
    log: (line) => logger.warn(`envoy: ${line}`),
  });

  const removalHost = (
    id: string,
    records: RecordRuntime,
    signal: AbortSignal,
    followsBack: Promise<void>
  ): RemovalHost => ({
    ...nativeRemovals(id),
    sessionID: id,
    signal,
    followsBack,
    async claim(request, isKept) {
      await ledgerFollowedChanged();
      return await records.claimRemoval(request, isKept);
    },
    save: (removal) => records.saveRemoval(removal),
    async unfollow(topics) {
      if (!sessionOpen(id)) return "unanswered";
      const { answer } = await releaseAtListener(id, topics, undefined, {
        failed: "envoy: a subscription removal was not taken out of the registry",
        what: "the topics of a subscription removal",
      });
      return answer;
    },
    cleared: (topics) => releasedFollows(id, topics),
    async tell(text, eventId) {
      if (!sendNotice(envoyNoticeText({ notice: text }), `removal-refused.${eventId}`)) {
        throw new Error("the session could neither show nor save the notice of a refusal");
      }
    },
  });

  const transcriptSessionID = (): string | undefined => {
    const host = hostSessionID();
    return host !== "" && host === vars.sessionID ? host : undefined;
  };
  later.transcriptSessionID = transcriptSessionID;

  const tellGapNotice = (notice: ConsumerGapNotice): "stored" | undefined => {
    logger.warn(`envoy: ${notice.message}`);
    const outcome = sendNotice(
      gapNoticeText(notice),
      notice.key === undefined ? notice.id : gapEvent(notice.key)
    );
    return outcome === "stored" ? outcome : undefined;
  };

  const ledger: DeliveryLedger | undefined =
    active === undefined || !inbound
      ? undefined
      : createDeliveryLedger({
          host: {
            sessionID: () => (vars.shuttingDown ? undefined : transcriptSessionID()),
            followedSubjects,
            askedSubjects: () => followed.asked(),
            blockedPullRequestBases: () => followed.blockedPullRequestBases,
            relayedSubjects: () => [
              ...pendingSubagentRemovals,
              ...openTargets().flatMap(({ topics }) => [...topics.keys()]),
            ],
            showFailureNotice: async (addressed, notice) => {
              await scope.admission.wait();
              if (vars.shuttingDown) throw new Error("the session is stopping");
              const identity = failedFrames.get(notice.envelope.event_id ?? "");
              if (identity === undefined) throw new Error("the message it names is not known here");
              const saved = Promise.withResolvers<void>();
              saved.promise.catch(() => undefined);
              const outcome = unwritten.sendCard(
                addressed,
                envoyNoticeText(failureNoticeFields(notice)),
                btwEventSeen({ btwEvents, eventID: notice.eventId }) ? "inert" : "card",
                identity,
                {
                  settle: async () => {
                    saved.resolve();
                    return true;
                  },
                  release: () => saved.reject(new Error("the notice came back unsaved")),
                }
              );
              if (outcome === "closed") throw new Error("the session it names is closed");
              await saved.promise;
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
            write: async (change) => {
              if (change.state === undefined || nativeOf(vars) !== undefined) return undefined;
              const records = recordsFor({ vars, session: vars.sessionID });
              if (records === undefined) throw new Error("this session's records are not open");
              return await records.saveFollows(change.state);
            },
          },
        });
  later.ledger = ledger;

  const ledgerOpen = (): boolean =>
    !vars.shuttingDown &&
    vars.sessionID !== "" &&
    later.registrationState.inboundOpenVisit() === later.registrations.visit();
  const isListUnread = (): boolean =>
    vars.listReadFor !== later.registrations.visit() && ledger?.state().rowTaken !== true;
  let savedBorrowed: { readonly sessionID: string; readonly words: string } | undefined;
  const saveBorrowed = async (records: RecordRuntime, borrowed: BorrowedFollows): Promise<void> => {
    const { sessionId: sessionID } = records.binding;
    if (savedBorrowed?.sessionID !== sessionID) {
      const entries = vars.activeSessionContext?.sessionManager.getEntries() ?? [];
      savedBorrowed = { sessionID, words: JSON.stringify(borrowedFollows(entries, sessionID)) };
    }
    const words = JSON.stringify(borrowed);
    if (savedBorrowed.words === words) return;
    await records.saveEntry(BORROWED_FOLLOWS_ENTRY, { sessionID, ...borrowed });
    savedBorrowed = { sessionID, words };
  };
  later.followedByItself = async (records, followed) => {
    const entries = vars.activeSessionContext?.sessionManager.getEntries() ?? [];
    const borrowed = borrowedFollows(entries, records.binding.sessionId);
    await saveBorrowed(records, withoutFollowed(borrowed, followed));
  };
  const nativeFollowedChanged = async ({ records, session }: NativeMail): Promise<void> => {
    const own = new Set(followedSubjects());
    const bySubagents = openTargets()
      .flatMap(({ topics }) => [...topics.keys()])
      .filter((topic) => !own.has(topic));
    const byRole = [...followed].filter((topic) => later.registrationState.isRoleBound(topic));
    await saveBorrowed(records, {
      bySubagents: [...new Set(bySubagents)].sort(),
      byRole: byRole.sort(),
    });
    await session.saveAsked(followed.asked());
  };
  const isOpening = (): boolean =>
    !vars.shuttingDown &&
    vars.sessionID !== "" &&
    vars.relay?.sessionID === vars.sessionID &&
    !ledgerOpen();
  const savedWhileOpening = (): readonly string[] =>
    isOpening() ? (ledger?.state().topics ?? []) : [];
  const ledgerFollowedChanged = async (
    unfollowed?: readonly string[],
    exactShortKeys?: readonly string[]
  ): Promise<boolean | undefined> => {
    if (ledger === undefined || !ledgerOpen()) return undefined;
    const native = nativeOf(vars);
    if (native === undefined) return await saveRelayFollows(unfollowed, exactShortKeys);
    await nativeFollowedChanged(native);
    return undefined;
  };
  const saveRelayFollows = async (
    unfollowed?: readonly string[],
    exactShortKeys?: readonly string[]
  ): Promise<boolean | undefined> => {
    if (ledger === undefined) return undefined;
    const isSaved = await ledger.followedChanged(unfollowed, exactShortKeys);
    const records = recordsFor({ vars, session: vars.sessionID });
    if (isSaved && records !== undefined) await saveBorrowed(records, NOTHING_BORROWED);
    return isSaved;
  };
  const saveFollows = async (
    saves: FollowSaves,
    unfollowed?: readonly string[],
    exactShortKeys?: readonly string[]
  ): Promise<void> => {
    if (ledger === undefined || ledgerOpen()) {
      await saves.settle(ledgerFollowedChanged(unfollowed, exactShortKeys));
    } else if (unfollowed !== undefined && isOpening()) {
      await saves.settle(ledger.unfollow(unfollowed, exactShortKeys));
    } else saves.recordsAreShut();
  };
  const saveRepeatedFollows = async (
    saves: FollowSaves,
    relay: Relay | undefined,
    topics: readonly string[],
    named: readonly string[]
  ): Promise<void> => {
    if (relay === undefined || topics.length === 0) return;
    if (vars.relay !== relay || !ledgerOpen()) {
      saves.recordsAreShut();
      return;
    }
    const saving = relay.records.followAlways(topics, named, () => relay.delivery.snapshot());
    await saves.settle(
      saving.then(
        () => true,
        (error: unknown) => {
          logger.warn("envoy: a repeated follow was not saved", { error: messageFor(error) });
          return false;
        }
      )
    );
  };

  const failedFrames = new Map<string, HandledIdentity>();
  const relayOpen = (owner: SubagentMailOwner): boolean =>
    !vars.shuttingDown && mailOwner(vars) === owner && sessionOpen(owner.sessionID);
  later.relayOpen = relayOpen;
  const closedRelayRefusal = (): CloseRefusal => (vars.shuttingDown ? "shutdown" : "switch");
  later.closedRelayRefusal = closedRelayRefusal;

  const endSubagentMail = async (
    owner: SubagentMailOwner,
    key: string,
    reason: string
  ): Promise<void> => {
    const mail = owner.directMail.get(key);
    if (mail === undefined) return;
    await owner.passOver(mail.identity, reason);
    mail.ended = true;
  };

  const childTookMail = async (owner: SubagentMailOwner, key: string): Promise<void> => {
    try {
      await endSubagentMail(owner, key, CHILD_TOOK_MAIL);
    } catch (error) {
      if (relayOpen(owner)) throw error;
      subagentMail.rememberWrittenAfterClose(key);
    }
  };

  const subagentMail = new EndedSubagentMail({
    sessionFile: () => vars.activeSessionContext?.sessionManager.getSessionFile(),
    delivered: (identity) =>
      mailOwner(vars)?.directMail.get(subagentMailKey(identity))?.ended === true,
    mayBeRepeat: (identity) => {
      const owner = mailOwner(vars);
      return owner !== undefined && mayRepeatCard(owner, identity);
    },
    tell: async ({ text, cutMessages }, messages) => {
      const owner = mailOwner(vars);
      if (owner === undefined || !relayOpen(owner)) return false;
      const { sessionID: session, records } = owner;
      if (transcriptSessionID() !== session) return false;
      const stands = Promise.withResolvers<boolean>();
      try {
        if (cutMessages.length > 0) {
          await records.saveEntry(ENDED_SUBAGENT_MAIL_ENTRY, {
            messages: cutMessages.map(({ identity, from, title, text }) => ({
              event_id: identity.eventId,
              from,
              title,
              text,
            })),
          });
        }
        const identities = messages.map(({ identity }) => identity);
        for (const identity of identities) await records.save("hand-over", { identity });
        const eventId = `ended-subagent.${createHash("sha256")
          .update(JSON.stringify(identities.map(subagentMailKey).sort()))
          .digest("hex")}`;
        unwritten.sendCard(
          session,
          text,
          "card",
          { ...noticeIdentity(session, eventId, text), endedSubagentMessages: identities },
          {
            settle: async () => {
              stands.resolve(true);
              return true;
            },
            release: () => stands.resolve(false),
          }
        );
        if (!(await stands.promise)) return false;
        for (const { key } of messages) {
          await endSubagentMail(owner, key, PARENT_WAS_TOLD);
        }
        return true;
      } catch (error) {
        logger.warn("envoy: the mail of an ended subagent could not be shown; it is tried again", {
          error: messageFor(error),
        });
        return false;
      }
    },
    connectedEpoch: () => {
      const native = nativeOf(vars);
      if (native !== undefined) {
        return vars.way?.transport.status().kind === "connected" &&
          later.registrationState.establishedFor() === vars.sessionID
          ? native.session
          : undefined;
      }
      const { connection, relay } = vars;
      return connection !== undefined &&
        !later.disconnected.has(connection) &&
        relay?.subscription !== undefined &&
        later.registrationState.establishedFor() === vars.sessionID
        ? relay.delivery.epoch()
        : undefined;
    },
    release: (topic) => later.releaseEndedSubagent(topic),
  });

  const deliverToSubagent = async (
    owner: SubagentMailOwner,
    frame: SubagentTopicFrame,
    topic: string,
    rendered: RenderInboundResult,
    message: SubagentMessage,
    { isFirst, taken, refuse }: SubagentMailAnswer
  ): Promise<void> => {
    const { identity } = message;
    let isEnded: boolean;
    try {
      const view = await owner.records.view();
      isEnded = decideDelivery(view, identity, undefined, Date.now()).kind === "handled";
      if (!isEnded && subagentMail.writtenAfterClose(message.key)) {
        await owner.passOver(identity, CHILD_TOOK_MAIL);
        subagentMail.forgetWrittenAfterClose(message.key);
        isEnded = true;
      }
      if (!isEnded && (await owner.records.shown(identity)) !== undefined) {
        await owner.passOver(identity, PARENT_WAS_TOLD);
        isEnded = true;
      }
    } catch (error) {
      if (relayOpen(owner)) throw error;
      refuse();
      return;
    }
    if (isEnded) {
      taken();
      return;
    }
    if (!owner.directMail.has(message.key)) {
      owner.directMail.set(message.key, { identity, ended: false });
    }
    const address = topic.slice(legacyAgentSubject("").length);
    const route = directSubagents.get(topic);
    await subagentMail.deliver({
      topic,
      name: route?.agentID ?? address,
      message,
      subagent: route && {
        wake: async () => {
          if (route.agentID === undefined) return;
          await scope.admission.wait();
          if (!relayOpen(owner)) throw new Error("the parent closed before the child woke");
          const parentSessionFile = vars.activeSessionContext?.sessionManager.getSessionFile();
          try {
            await pi.agents?.ensureLive(route.agentID, { parentSessionFile });
          } catch (error) {
            if (route.target?.open() !== true) throw error;
          }
          if (route.target === undefined && relayOpen(owner)) {
            reattachWorkerDirectReplyTarget(route.childID, recordOwner);
          }
        },
        attached: () => route.target?.open() === true,
        write: async (writtenLate, mayBeRepeat) => {
          await scope.admission.wait();
          if (route.target === undefined || !route.target.open()) {
            throw new Error("the task subagent could not take its direct Envoy message");
          }
          await owner.records.save("hand-over", { identity });
          if (!relayOpen(owner))
            throw new Error("the parent closed before the child took its message");
          await route.target.deliver(
            frame,
            { ...rendered, subagentIdentity: identity, mayBeRepeat },
            () =>
              writtenLate(childTookMail(owner, message.key)).catch((error: unknown) =>
                logger.warn("envoy: a child message written late could not be recorded", {
                  error: messageFor(error),
                })
              )
          );
          await childTookMail(owner, message.key);
        },
      },
      sessionOpen: () => relayOpen(owner),
      failed: (error) => {
        if (!isFirst) return;
        logger.warn("envoy: a task subagent could not take its direct Envoy message", {
          subject: topic,
          error: messageFor(error),
        });
      },
      taken,
      refuse,
    });
  };

  const deliverRelayed = async (
    delivery: ConsumerDelivery,
    relayed: ConsumerFrame
  ): Promise<void> => {
    const owner = vars.relay;
    if (owner?.delivery !== delivery || !relayOpen(owner)) {
      relayed.nak(closedRelayRefusal());
      return;
    }
    const answered = Promise.withResolvers<void>();
    const answer = (send: () => void): void => {
      send();
      answered.resolve();
    };
    const frame: ConsumerFrame = {
      ...relayed,
      done: () => answer(relayed.done),
      nak: (refusal) => answer(() => relayed.nak(refusal)),
    };
    const routed = routeRelayed(owner, frame);
    owner.records.waits(routed.then(() => answered.promise));
    await routed;
  };

  const routeRelayed = async (owner: Relay, frame: ConsumerFrame): Promise<void> => {
    await underWay(owner.sessionID, async () => {
      const subject = legacyTwin(frame.subject) ?? frame.subject;
      const reopen = !frame.isFollowed() ? pullRequestReopenKey(frame.data, subject) : undefined;
      const restores =
        reopen !== undefined &&
        retainedPullRequestCloses(await owner.records.view(), Date.now()).some(
          ({ key }) => key === reopen
        );
      if (reopen !== undefined && !restores && !vars.hasRelayedSubagentTopics) {
        frame.done();
        owner.delivery.persist();
        return;
      }
      const address = subagentAddressIn(subject);
      if (address !== undefined) {
        const rendered = renderInbound(frame.data, address, subject);
        const envelope = subagentEnvelope(rendered);
        if (envelope !== undefined) {
          frame.release();
          const message = subagentMessage(
            envelope,
            frameIdentity(owner.sessionID, rendered, frame)
          );
          await deliverToSubagent(owner, frame, subject, rendered, message, {
            isFirst: frame.delivered === 1,
            taken: () => {
              frame.done();
              if (relayOpen(owner)) owner.delivery.persist();
            },
            refuse: () => frame.nak(relayOpen(owner) ? undefined : closedRelayRefusal()),
          });
          return;
        }
        frame.done();
        owner.delivery.persist();
        return;
      }
      if (vars.hasRelayedSubagentTopics) {
        const mail = {
          subject: publicForm(frame.subject),
          storedAtMs: frame.storedAtMs,
        };
        const forParent =
          restores || isForMainConversation(owner.sessionID, parentFollows(owner.delivery), mail);
        let pending: Promise<void>[] | undefined;
        for (const target of followingSubagents(mail)) {
          const writing = target.deliver(frame);
          if (writing !== undefined) {
            pending ??= [];
            pending.push(writing);
          }
        }
        const childrenSettled = pending === undefined ? undefined : Promise.allSettled(pending);
        const answer = async (): Promise<void> => {
          if ((await childrenSettled)?.some(isStillSaving)) {
            frame.nak(relayOpen(owner) ? undefined : closedRelayRefusal());
            return;
          }
          frame.done();
          if (!forParent || relayOpen(owner)) owner.delivery.persist();
        };
        if (!forParent) {
          if (childrenSettled !== undefined) frame.release();
          await answer();
          return;
        }
        if (childrenSettled !== undefined) {
          try {
            await deliver(owner, {
              ...frame,
              done: () => void answer(),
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
  const handOnNative = (
    owner: NativeMail,
    {
      identity,
      subject: given,
      role,
      body,
      storedAt,
      lines,
    }: Parameters<NonNullable<SessionMailHarness["handOn"]>>[0]
  ): HandedOn | undefined => {
    const subject = legacyTwin(given) ?? given;
    const frame = {
      data: body,
      subject,
      streamID: `native:${identity.eventId}`,
      streamSeq: 1,
    };
    const address = subagentAddressIn(subject);
    if (address !== undefined) {
      const { cards } = owner.earlier;
      if (lines.length > 0 && !cards.some(({ eventId }) => eventId === identity.eventId)) {
        cards.push(identity);
      }
      const rendered = renderInbound(body, address, subject);
      const envelope = subagentEnvelope(rendered);
      if (envelope === undefined) {
        return {
          showsHere: false,
          taken: Promise.resolve("a task subagent takes no such message"),
        };
      }
      if (!directSubagents.has(subject)) restoreDirectSubagent(owner.sessionID, subject);
      const taken = Promise.withResolvers<string>();
      void underWay(owner.sessionID, () =>
        deliverToSubagent(owner, frame, subject, rendered, subagentMessage(envelope, identity), {
          isFirst: lines.length === 0,
          taken: () => taken.resolve(CHILD_OR_PARENT_HAS_MAIL),
          refuse: () => taken.reject(new Error("the subagent's message came back")),
        })
      ).catch(taken.reject);
      return { showsHere: false, taken: taken.promise };
    }
    if (role !== undefined) return undefined;
    if (!vars.hasRelayedSubagentTopics) return undefined;
    const mail = { subject, storedAtMs: storedAt };
    const written = followingSubagents(mail).map(async (target) => target.deliver(frame));
    if (written.length === 0) return undefined;
    const showsHere = isForMainConversation(owner.sessionID, parentFollows(), mail);
    const taken = Promise.allSettled(written).then((results) => {
      if (results.some(isStillSaving)) throw new Error("a task subagent still saves this message");
      return "this message was for the task subagents that follow its topic";
    });
    return { showsHere, taken };
  };

  const restoreDirectSubagent = (id: string, topic: string): void => {
    const address = subagentAddressIn(topic);
    const parts = address === undefined ? undefined : taskSubagentParts(address);
    if (address === undefined || parts?.parent !== id) return;
    const route: DirectSubagent = {
      target: undefined,
      childID: parts.child,
      agentID: undefined,
      sessionFile: undefined,
      opening: undefined,
    };
    later.nameDirectSubagent(route);
    if (route.agentID !== undefined) route.target = attachedSubagents.get(parts.child);
    directSubagents.set(topic, route);
    if (route.target === undefined) subagentMail.end(topic, route.agentID ?? address);
  };

  const untoldHost = (
    session: string,
    records: RecordRuntime,
    owner: () => SubagentMailOwner
  ): UntoldWithdrawalsHost => ({
    sessionId: session,
    dispatch: async (timeoutMs) => relayDispatch(owner(), timeoutMs),
    isCommand: (body) => commandKind(body) !== undefined,
    tell: (delivery, error) => postDispatchReply(delivery, { error }, session),
    save: (identity, outcome) => records.complete(identity, outcome),
    failed: (messageID, error) => {
      if (!relayOpen(owner())) return;
      logger.warn("envoy: a person was not told of what an earlier Stop did to a message", {
        error: messageFor(error),
        messageID,
      });
    },
  });

  const stopsUntoldIn = (
    session: string,
    records: RecordRuntime,
    owner: () => SubagentMailOwner
  ): UntoldWithdrawals =>
    untoldStops({
      ...untoldHost(session, records, owner),
      view: records.view,
      now: () => Date.now(),
      wasUnnamed: ({ id, attempt }) =>
        vars.way?.unnamedStops.has(handledAttemptKey(id, attempt)) === true,
      notKnown: OMP_STOP_NOT_KNOWN,
    });

  let savesUntoldLogged = false;
  const createRelay = (
    id: string,
    records: RecordRuntime,
    view: RecordView,
    ledger: DeliveryLedger
  ): Relay => {
    restorePullRequestChecks(pullRequestMemoryOf(id), view);
    const entries = vars.activeSessionContext?.sessionManager.getEntries() ?? [];
    const borrowed = borrowedFollows(entries, id);
    const restored = ownFollows(savedFollows(view), borrowed);
    const unlisted = unlistedFollows(view, borrowed);
    for (const base of (restored.state ?? unlisted)?.blockedPullRequestBases ?? [])
      followed.blockedPullRequestBases.add(base);
    ledger.restore({
      ledger: [],
      ...(restored.state === undefined ? {} : { state: restored.state }),
    });
    if (!records.tellsSaves && !savesUntoldLogged) {
      savesUntoldLogged = true;
      logger.info(
        "envoy: this Oh My Pi cannot say when a line is saved, so each line of this session counts as saved once it is written"
      );
    }
    let gapRegistrationPending = false;
    const showNotice = (identity: HandledIdentity, content: string): Promise<HandledOutcome> => {
      const shown = Promise.withResolvers<HandledOutcome>();
      unwritten.sendCard(id, content, "notice", identity, {
        settle: async (outcome) => {
          shown.resolve(outcome);
          return true;
        },
        release: () => shown.reject(new Error("the notice came back unwritten")),
      });
      return shown.promise;
    };
    const durableGap: ConsumerDeliveryHost["durableGap"] = async (notice) => {
      logger.warn(`envoy: ${notice.message}`);
      await records.gap(notice, showNotice);
      gapRegistrationPending = true;
      owner.removals.ask();
    };
    const tellingFailure = new Set<HandledIdentity>();
    const isTelling = (identity: HandledIdentity): boolean =>
      [...tellingFailure].some((told) => repeats(heldAs(told, STILL_HELD), identity, 0));
    const delivery: ConsumerDelivery = createConsumerDelivery({
      sessionID: id,
      ledger: {
        delivered: () => false,
        liveFailed: async (addressed, envelope, error) => {
          const identity = failedFrames.get(envelope.event_id ?? "");
          if (identity === undefined) return await ledger.liveFailed(addressed, envelope, error);
          if (isTelling(identity)) return false;
          tellingFailure.add(identity);
          try {
            if (!(await ledger.liveFailed(addressed, envelope, error))) return false;
            await records.complete(identity, failedOutcome(messageFor(error)));
          } finally {
            tellingFailure.delete(identity);
          }
          failedFrames.delete(envelope.event_id ?? "");
          return true;
        },
      },
      host: {
        deliver: (frame) => {
          vars.lastInputAt = process.hrtime.bigint();
          return deliverRelayed(delivery, frame);
        },
        withheld: () => {
          vars.lastInputAt = process.hrtime.bigint();
        },
        gap: (notice) => {
          owner.removals.ask();
          return tellGapNotice(notice);
        },
        isForSubagent: (mail) => followingSubagents(mail).length > 0,
        mayHandleUnfollowed: ({ data, subject }) =>
          pullRequestReopenKey(data, subject) !== undefined,
        mayBeListed(mail) {
          const left = ledger?.state().unfollowed ?? [];
          return (
            isListUnread() &&
            !isFollowedMail(
              left.map((topic): Follow => [topic, { since: 0 }]),
              mail
            )
          );
        },
        durableGap,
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
        const saved = records.savePosition(snapshot);
        if (gapRegistrationPending) {
          gapRegistrationPending = false;
          void registerSession().catch(() => undefined);
        }
        return snapshot.waiting_gap === undefined ? true : saved;
      },
    });
    if (scope.admission.closed) delivery.hold();
    if (restored.position !== undefined) delivery.restore(restored.position);
    drainingFollows.clear();
    for (const topic of Object.keys(restored.position?.ended ?? {})) drainingFollows.add(topic);
    for (const topic of Object.keys(restored.position?.follows ?? {})) {
      if (!directSubagents.has(topic)) restoreDirectSubagent(id, topic);
    }
    const closing = new AbortController();
    const followsBack = Promise.withResolvers<void>();
    closing.signal.addEventListener("abort", () => followsBack.resolve(), { once: true });
    const retryCloses = retryPullRequestCloses(
      (topics, closedAt, isPending) => endSessionFollows(id, topics, closedAt, isPending),
      systemClock,
      closing.signal,
      (id) => records.save("native-session", { pullRequestCloseDone: id }),
      records.view,
      (line) => logger.warn(line),
      {
        restore: (topics) => restoreSessionFollows(id, topics),
        save: (id) => records.save("native-session", { pullRequestRestored: id }),
      }
    );
    const owner: Relay = {
      sessionID: id,
      records,
      passOver: (identity, reason) =>
        records.complete(identity, { kind: "passed-over", shown: false, reason }),
      restored: { ...restored, state: restored.state ?? unlisted },
      unlisted,
      untoldFollows: [],
      closing,
      removals: createRemovals(
        removalHost(id, records, closing.signal, followsBack.promise),
        savedRemovals(view)
      ),
      followsBack,
      async retryClosedFollows() {
        retryCloses(await records.view());
      },
      attempts: new Map(
        [...view.attempts.values()].flatMap(({ payload: { identity, acceptedAt } }) => {
          const { person } = identity;
          return isTargetedPost(person)
            ? [[handledAttemptKey(person.id, person.attempt), acceptedAt] as const]
            : [];
        })
      ),
      seen: seenAttemptsOf(view),
      earlier: earlierHandOvers(view),
      stoppedAttempts: new Set(
        [...view.attempts.values()].flatMap(({ payload: { identity, stoppedAt } }) => {
          const { person } = identity;
          return isTargetedPost(person) && stoppedAt !== undefined
            ? [handledAttemptKey(person.id, person.attempt)]
            : [];
        })
      ),
      directMail: new Map(),
      asking: new Set(),
      stoppedAt: undefined,
      delivery,
      handoff: Promise.resolve(),
      waitingHandoffs: new Map(),
      pendingInputs: new Map(),
      heldInputs: new Map(),
      held: vars.way?.sessionID === id ? vars.way.held : heldBy(id),
      works: new WeakSet(),
      subscription: undefined,
      subagentDirect: undefined,
      missing: undefined,
      isMoved: false,
      attachedEpoch: undefined,
      tellUntold:
        view.native.connectedAt === undefined
          ? untoldWithdrawals(
              view,
              Date.now(),
              untoldHost(id, records, () => owner)
            )
          : stopsUntoldIn(id, records, () => owner),
    };
    void followsBack.promise.then(() => owner.retryClosedFollows()).catch(() => undefined);
    return owner;
  };

  let cancelTelling: (() => void) | undefined;
  const stopTelling = (): void => {
    cancelTelling?.();
    cancelTelling = undefined;
  };
  const tellAgain = (): void => {
    const owner = mailOwner(vars);
    if (owner === undefined) stopTelling();
    else tellUntold(owner);
  };
  const tellUntold = (owner: SubagentMailOwner): void => {
    const follow = (): void => {
      if (mailOwner(vars) !== owner) return;
      const context = vars.activeSessionContext;
      if (vars.shuttingDown || context === undefined || !owner.tellUntold.untold()) stopTelling();
      else
        cancelTelling ??= countedInterval(context, tellAgain, requireEnvoy().settings.heartbeatMs);
    };
    follow();
    void owner.tellUntold().finally(follow);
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
    owner.removals.connected();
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

  const closeRelay = (): void => {
    if (vars.shuttingDown || nativeOf(vars) === undefined) stopTelling();
    if (vars.shuttingDown) stopAnswers();
    vars.openingRecords?.close();
    vars.openingRecords = undefined;
    const owner = vars.relay;
    if (owner === undefined) return;
    vars.relay = undefined;
    if (owner.held !== vars.way?.held) owner.held.end();
    if (vars.shuttingDown) vars.stoppedRelay = owner;
    for (const [claim, onReturn] of owner.waitingHandoffs) {
      onReturn?.();
      owner.pendingInputs.get(claim)?.claim.release();
    }
    owner.waitingHandoffs.clear();
    for (const input of owner.pendingInputs.values()) input.claim.release();
    const refusal = closedRelayRefusal();
    owner.delivery.close(refusal);
    owner.closing.abort(new Error("the relay closed"));
    if (!vars.shuttingDown) owner.records.close();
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
    else {
      if (connected.isClosed()) owner.missing = RELAY_CONNECTION_CLOSED;
      const { missing } = owner;
      void connected.closed().then((closedWith) => {
        if (vars.relay !== owner || owner.subscription !== undefined || owner.missing !== missing)
          return;
        owner.missing =
          closedWith instanceof Error ? natsFailureReason(closedWith) : RELAY_CONNECTION_CLOSED;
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
    vars.relay.removals.connected();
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
    followsOf,
    endFollowsAsTool,
    endSessionFollows,
    followAskedAt,
    restoreSessionFollows,
    followedAfter: topicTurns.isFollowedAfterClose,
    openTargets,
    subagentTargets,
    directSubagents,
    attachedSubagents,
    subagentMail,
    parentFollowSince,
    pendingSubagentRemovals,
    refusedFollows,
    pendingFollows,
    releasesOnWire,
    releaseFollows,
    releasedFollows,
    childTopicHeld,
    parentTopicHeld,
    registrationFollows,
    clearSubagentTopics,
    endedOfSubagent,
    shortRegistryKeysFor,
    topicTurns,
    drainingFollows,
    askedFollowSince,
    followOnly,
    followSaved,
    followAnew,
    followNew,
    follow,
    dropFollow,
    settlePendingFollows,
    releaseReturned,
    unfollow,
    unanswered,
    within,
    confirmSubscribed,
    noteInbox,
    ledger,
    ledgerOpen,
    isListUnread,
    isOpening,
    savedWhileOpening,
    ledgerFollowedChanged,
    saveFollows,
    saveRelayFollows,
    saveRepeatedFollows,
    handOnNative,
    nativeRemovals,
    stopsUntoldIn,
    createRelay,
    tellUntold,
    subscribeRelay,
    closeRelay,
    heldBy,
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
  const { way } = vars;
  if (nativeOf(vars) === undefined) return vars.connection?.publish(subject, codec.encode(payload));
  if (way !== undefined && subject === agentStreamFramesSubject(way.sessionID)) {
    way.transport.sendFrame(codec.encode(payload));
  }
  return undefined;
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
  const { logger, pi } = scope;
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
  const transcriptSources = createTranscriptSources({
    changed: (session) => {
      try {
        agentStreams.get(session)?.publishState(agentStreamFramesSubject(session));
      } catch (error) {
        logger.warn("envoy: could not tell a viewer which sessions the transcript comes from", {
          error: messageFor(error),
        });
      }
      if (vars.sessionID !== session) return;
      later.registerSession().catch((error: unknown) => {
        logger.warn("envoy: could not register again with the sessions the transcript comes from", {
          error: messageFor(error),
        });
      });
    },
    files: () => pi.pi,
    session: () => vars.activeSessionContext?.sessionManager,
  });
  const agentStreamOf = (session: string): AgentStreamPublisher => {
    let ring = agentStreams.get(session);
    if (ring === undefined) {
      pruneAgentStreams(vars.agentStreamControlSession);
      ring = new AgentStreamPublisher({
        now: () => Date.now(),
        describeFailure: replyFailure,
        describeTools: ompToolDescriber({
          branch: () => {
            const manager = vars.activeSessionContext?.sessionManager;
            return manager?.getSessionId() === session ? manager.getBranch?.() : undefined;
          },
        }),
        journalOrder: true,
        publish: (subject, payload) => publishOnConnection({ vars, subject, payload }),
        transcriptSources: () => transcriptSources.current(session),
        failed: (error, work) =>
          logger.warn(
            work === "starts"
              ? "envoy: the agent stream could not send again the calls that started"
              : "envoy: the agent stream could not order the whole transcript",
            { error: messageFor(error), sessionID: session }
          ),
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
    transcriptSources,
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

function pendingInputsIn(scope: {
  readonly owner: Relay | undefined;
}): Iterable<PendingDispatchInput> {
  const { owner } = scope;
  return owner?.pendingInputs.values() ?? [];
}

function heldInputsIn(scope: {
  readonly owner: Relay | undefined;
}): Iterable<PendingDispatchInput> {
  const { owner } = scope;
  return owner?.heldInputs.values() ?? [];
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
  readonly claim: FrameClaim;
}): void {
  const { owner, claim } = scope;
  owner?.waitingHandoffs.delete(claim);
}

function natsConnectionReplaced(scope: {
  readonly vars: EnvoyExtensionState;
  readonly transport: SessionInbound;
}): boolean {
  const { vars, transport } = scope;
  return vars.connection !== transport;
}

interface RemovedAttempt {
  readonly delivery: DispatchDelivery;
  readonly from: PendingDispatchInput | { readonly tag: string };
}

interface StopWithdrawal {
  readonly owner: Relay | undefined;
  readonly pressedAt: number;
  readonly removed: RemovedAttempt[];
  readonly unplaced: string[];
  readonly saved: DispatchDelivery[];
}

const NOTHING_WITHDRAWN: WithdrawnAttempts = { attempts: [], names: [] };

function withdrawnAttempts(
  seen: SeenAttempts | undefined,
  { pressedAt, saved }: Pick<StopWithdrawal, "pressedAt" | "saved">,
  onNative: readonly StoppedMessage[]
): WithdrawnAttempts {
  const attempts = [
    ...withdrawnNatively(onNative).attempts,
    ...saved.filter(({ id, attempt }) => seen?.get(id)?.get(attempt)?.copiesNotWithdrawn === 0),
  ];
  const isNewest = ({ id, attempt }: DispatchDelivery): boolean =>
    !onNative.some(({ delivery }) => delivery.id === id && delivery.attempt > attempt) &&
    ![...(seen?.get(id) ?? [])].some(
      ([other, { madeAt }]) => other > attempt && isBeforeStop(madeAt, pressedAt)
    );
  const named = new Set(attempts.filter(isNewest).map(({ id }) => id));
  const names = [...named].slice(0, AGENT_STREAM_LIMITS.withdrawnMessages);
  return { attempts, names };
}

function takeBack(owner: Relay | undefined, input: PendingDispatchInput): void {
  owner?.records.takeBack(input.work);
  input.cancellation.abort();
  input.claim.releaseReservation();
  dropWaitingHandoff({ owner, claim: input.claim });
}

function installAgentStream(
  scope: EnvoyExtensionSetup &
    EnvoyClientPart &
    LegionManagedPart &
    ShownPicturesPart &
    InboundDialPart &
    DispatchReplyPart &
    CardsPart &
    WrittenMessagesPart &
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
    postDispatchReply,
    typedPictures,
    cardWake,
    cardAges,
    settleWritten,
    unwritten,
    tellUntold,
    shellScope,
    answers,
    answerKey,
    within,
    RESUBSCRIBE_DELAY_MS,
    confirmSubscribed,
    agentStreams,
    restoredAgentStreams,
    agentStreamTip,
    agentStreamUserOrigins,
    agentStreamDispatchFirst,
    pruneAgentStreams,
    transcriptSources,
    agentStreamOf,
    managedStreamSession,
    serverClock,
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
    known?: {
      readonly live: readonly unknown[];
      readonly entries: readonly unknown[];
    }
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
    const jobs = context.getAsyncJobSnapshot?.();
    if (jobs) ring.hostJobs(subject, () => [...jobs.recent, ...jobs.running].map(hostJob), true);
    const announced = ring.restore(
      projectStreamBranch(ring, branch, branch.slice(liveStart), context, session, dispatchIdOf),
      dispatchIdOf,
      whole
    );
    if (replace && !announced) ring.publishReplacement(subject);
    if (vars.agentStreamTurn?.session !== session && context.isIdle?.() === true) {
      ring.turnEnded(subject);
    }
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
    readBranch = () =>
      context.sessionManager.getBranchView?.() ?? context.sessionManager.getBranch?.() ?? [],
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
        const held = branch.slice();
        refreshAgentStreamBranch(session, context, {
          branch: held,
          live: liveContext(held),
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
        const inspectedBranch = branch.slice(0, end);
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
          prior = {
            session,
            leaf: manager.getLeafId?.() ?? undefined,
            message: event.message,
          };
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

  const agentStreamChildren = new AgentStreamChildren({
    describeFailure: replyFailure,
    describeTools: () => ompToolDescriber({ branch: () => undefined }),
    ended: (record) =>
      hostAgentRegistry !== undefined &&
      !hostAgentRoster().some(
        (agent) => agent.sessionFile === record && agent.status === "running"
      ),
  });
  const sessionFile = () => vars.activeSessionContext?.sessionManager.getSessionFile();
  const subagentTranscripts = new SubagentTranscripts({
    sessionFile,
    sources: (signs) => transcriptSources.subagent(signs),
    storage: () => vars.activeSessionContext?.sessionManager.getStorage?.(),
  });
  const agentStreamWork = new SessionWork({
    publish: (plan, subagents, children = []) => {
      const session = vars.sessionID;
      if (session === "") return;
      const ring = agentStreamOf(session);
      ring.setPlan(agentStreamFramesSubject(session), plan);
      ring.noteSubagents(children);
      ring.setSubagents(agentStreamFramesSubject(session), subagents);
    },
    sessionFile,
    hostMoved: () => !sessionOpen(vars.sessionID),
    failed: (action, error) =>
      logger.warn(
        action === "read"
          ? "envoy: could not read the session's to-do list and subagents for the agent stream"
          : "envoy: could not publish the agent stream's to-do list and subagents",
        { error: messageFor(error), sessionID: vars.sessionID }
      ),
    transcriptCursor: (file) => agentStreamChildren.cursor(file, subagentTranscripts.source(file)),
    cleared: () => {
      agentStreamChildren.clear();
      subagentTranscripts.clear();
    },
    agents: () => hostAgentRoster().filter(({ kind }) => kind === "sub"),
    settledJobs: () => vars.activeSessionContext?.getAsyncJobSnapshot?.()?.recent ?? [],
  });
  later.agentStreamWork = agentStreamWork;
  const rereadPlanSoon = (context: SessionContext): void => {
    const session = context.sessionManager.getSessionId();
    passiveTimeout(
      () => {
        if (!sessionOpen(session)) return;
        agentStreamWork.refresh(() => context.sessionManager.getBranch?.() ?? []);
      },
      PLAN_REREAD_MS,
      (error) =>
        logger.warn("envoy: could not reread the session's to-do list for the agent stream", {
          error: messageFor(error),
          sessionID: session,
        })
    );
  };
  later.rereadPlanSoon = rereadPlanSoon;
  const subagentEvents = [SUBAGENT_LIFECYCLE, SUBAGENT_PROGRESS].map((channel) =>
    pi.events?.on(channel, (data) => {
      const parent = vars.subagentID === "" ? undefined : vars.parentTopicRelay;
      if (parent?.subagentEvent === undefined) agentStreamWork.heard(channel, data);
      else parent.subagentEvent(channel, data);
    })
  );
  const stopAgentStreamWork = (): void => {
    agentStreamWork.stop();
    for (const off of subagentEvents) off?.();
  };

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
    const settled = () => (context?.getAsyncJobSnapshot?.()?.recent ?? []).map(hostJob);
    for (const [id, ring] of agentStreams) ring.hostJobs(agentStreamFramesSubject(id), settled);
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
    agentStreamContextTrailing = passiveTimeout(
      () => {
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
      },
      dueAt - now,
      (error) =>
        logger.warn("envoy: could not publish agent stream context", {
          error: messageFor(error),
          sessionID: session,
        })
    );
  };

  const forgetAgentStreamContext = (): void => {
    clearTimeout(agentStreamContextTrailing);
    agentStreamContextTrailing = undefined;
    agentStreamContextHeld = undefined;
    agentStreamContextRefreshedAt = -Infinity;
  };

  const answerAgentStreamHistory = async (
    session: string,
    before: string,
    { send }: AgentStreamStopReply,
    canAnswer: () => boolean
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
        !canAnswer() ||
        vars.agentStreamControlSession !== session ||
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
    const answer = agentStreamChildren.owns(before)
      ? await agentStreamChildren.history(session, before)
      : await ring.history(session, before);
    if (answer !== undefined && current()) {
      send(codec.encode(JSON.stringify(answer)));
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
    reply: AgentStreamStopReply | undefined,
    data: Uint8Array
  ): void => {
    try {
      reply?.send(data);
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
      const withdrawn = stop.withdrawn().names;
      logger.warn(
        "envoy: an agent stream stop reply expired",
        withdrawn.length === 0
          ? { sessionID: turn.session }
          : { sessionID: turn.session, withdrawn }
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

  const answerStop = (turn: AgentStreamTurn, stop: NonNullable<AgentStreamTurn["stop"]>): void => {
    if (!stop.hasEnded || stop.openWithdrawals > 0) return;
    clearTimeout(stop.timer);
    if (vars.shuttingDown) return;
    expireAgentStreamInterrupts(turn, stop);
    const { attempts, names } = stop.withdrawn();
    const answer = encodeAgentStreamInterruptAnswer({
      v: AGENT_STREAM_PROTOCOL,
      outcome: "stopped",
      withdrawn: names,
    });
    for (const reply of stop.replies) answerAgentStreamInterrupt(turn.session, reply, answer);
    if (!takesCardsBack(vars)) return;
    void tellUnmarkedWithdrawn(
      {
        tell: (delivery, error) => postDispatchReply(delivery, { error }, turn.session),
        failed: (messageID, error) =>
          logger.warn("envoy: could not tell Dispatch of an attempt that a Stop withdrew", {
            error: messageFor(error),
            messageID,
            sessionID: turn.session,
          }),
      },
      attempts,
      names
    );
  };

  const settleAgentStreamTurn = (unseen?: string): void => {
    const turn = vars.agentStreamTurn;
    if (turn === undefined) {
      if (unseen !== undefined)
        agentStreams.get(unseen)?.turnEnded(agentStreamFramesSubject(unseen));
      return;
    }
    vars.agentStreamTurn = undefined;
    agentStreamWork.turnEnded();
    agentStreams.get(turn.session)?.turnEnded(agentStreamFramesSubject(turn.session));
    if (!vars.shuttingDown) publishAgentStreamTurn(turn.session);
    if (turn.stop === undefined) return;
    turn.stop.hasEnded = true;
    answerStop(turn, turn.stop);
  };
  later.settleAgentStreamTurn = settleAgentStreamTurn;

  const withdrawForStop = (
    context: SessionContext | undefined,
    turn: AgentStreamTurn
  ): StopWithdrawal => {
    const owner = relayFor({ vars, session: turn.session });
    const pressedAt = Date.now() - (serverClock.offset() ?? 0);
    const withdrawal: StopWithdrawal = { owner, pressedAt, removed: [], unplaced: [], saved: [] };
    const { removed, unplaced } = withdrawal;
    try {
      if (typeof context?.withdrawQueued !== "function") return withdrawal;
      if (owner !== undefined) owner.stoppedAt = pressedAt;
      const tagged = unwritten.taggedTurns(turn.session);
      const pending = [...pendingInputsIn({ owner })];
      const held = [...heldInputsIn({ owner })];
      const inputs = new Set([
        ...pending.filter(
          (input) =>
            input.state === "accepted" ||
            (input.state === "handed" && tagged.has(input.address.message_id))
        ),
        ...held.filter(
          ({ address, work }) =>
            !answers.has(answerKey(address)) &&
            owner?.asking.has(handledAttemptKey(address.message_id, address.attempt)) !== true &&
            owner?.records.takeBack(work) === true
        ),
      ]);
      const tags = [
        ...new Set([...[...inputs].map((input) => input.address.message_id), ...tagged.keys()]),
      ];
      const queue = context.withdrawQueued(tags, { forInterrupt: true });
      const withdrawn = new Set(queue.withdrawn.map(({ tag }) => tag));
      for (const input of inputs) {
        const { message_id: tag } = input.address;
        if (input.state === "handed" && !withdrawn.has(tag)) continue;
        const from = input.state === "handed" ? { tag } : input;
        removed.push({ delivery: input.delivery, from });
        takeBack(owner, input);
      }
      for (const [tag, { delivery, via }] of tagged) {
        if (removed.some(({ from }) => "tag" in from && from.tag === tag)) continue;
        const isTaken = queue.taken.includes(tag);
        const isBack = withdrawn.has(tag) && !(via === "card" && isTaken);
        if (isBack) removed.push({ delivery, from: { tag } });
        else if (via === "typed" || isTaken) unplaced.push(tag);
      }
    } catch (error) {
      logger.warn("envoy: could not withdraw queued Dispatch inputs for Stop", {
        error: messageFor(error),
        sessionID: turn.session,
      });
    }
    return withdrawal;
  };

  const saveStop = async (
    owner: Relay,
    { identity, delivery }: Pick<PendingDispatchInput, "identity" | "delivery">,
    stoppedAt: number
  ): Promise<void> => {
    const acceptedAt = owner.attempts.get(handledAttemptKey(delivery.id, delivery.attempt));
    try {
      await owner.records.save("acceptance-attempt", {
        identity,
        acceptedAt: acceptedAt ?? stoppedAt,
        stoppedAt,
      });
    } catch (error) {
      logger.warn("envoy: a Stop was not saved on the message it met", {
        error: messageFor(error),
        messageID: delivery.id,
        sessionID: owner.sessionID,
      });
    }
  };

  const stopSaver =
    (owner: Relay | undefined, pressedAt: number) =>
    async (met: Pick<StoppedFrame, "identity" | "delivery">): Promise<void> => {
      if (owner === undefined) return;
      owner.stoppedAttempts.add(handledAttemptKey(met.delivery.id, met.delivery.attempt));
      await within(saveStop(owner, met, pressedAt), STOP_SAVE_WAIT_MS, "saving a Stop").catch(
        () => undefined
      );
    };

  const finishStopWithdrawal = (
    turn: AgentStreamTurn,
    withdrawal: StopWithdrawal,
    aborted: boolean
  ): Promise<void> => {
    const { owner, pressedAt, removed, unplaced, saved } = withdrawal;
    const failed = (messageID: string, error: unknown): void => {
      logger.warn("envoy: a withdrawn Dispatch input could not be recorded or released", {
        error: messageFor(error),
        messageID,
        sessionID: turn.session,
      });
    };
    const save = stopSaver(owner, pressedAt);
    const saves = (aborted ? unplaced : []).map((tag) => unwritten.turnStopped(tag, save));
    for (const { delivery, from } of removed) {
      const messageID = delivery.id;
      try {
        if (!aborted) {
          if ("tag" in from) unwritten.releaseTurn(from.tag);
          else from.claim.release();
          continue;
        }
        const recorded =
          "tag" in from
            ? unwritten.turnWithdrawn(from.tag, WITHDRAWN_UNHANDED, save)
            : unwritten.withdrawUnhanded(
                messageID,
                handedTurn(from, "typed"),
                WITHDRAWN_UNHANDED,
                save
              );
        saves.push(
          recorded.then(
            (isSaved) => {
              if (isSaved) saved.push(delivery);
            },
            (error: unknown) => failed(messageID, error)
          )
        );
      } catch (error) {
        failed(messageID, error);
      }
    }
    return Promise.all(saves).then(() => undefined);
  };

  const interruptAgentStreamTurn = (
    session: string,
    turnId: string,
    reply: AgentStreamStopReply | undefined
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
        encodeAgentStreamInterruptAnswer({
          v: AGENT_STREAM_PROTOCOL,
          outcome: "nothing_to_stop",
        })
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
    const abortCalled = isBeingStopped(turn);
    turn.stop ??= {
      replies: [],
      withdrawn: () => NOTHING_WITHDRAWN,
      openWithdrawals: 1,
      hasEnded: false,
    };
    const stop = turn.stop;
    expireAgentStreamInterrupts(turn, stop);
    if (stop.replies.length === AGENT_STREAM_STOP_REPLY_LIMIT) {
      stop.replies.shift();
      logger.warn("envoy: dropped the oldest agent stream stop reply", {
        sessionID: session,
      });
    }
    if (reply !== undefined) {
      stop.replies.push({
        ...reply,
        expiresAt:
          performance.now() +
          AGENT_STREAM_INTERRUPT_ANSWER_MS +
          AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS,
      });
    }
    timeAgentStreamInterrupts(turn, stop);
    if (abortCalled) return;
    const closeWithdrawal = (): void => {
      stop.openWithdrawals -= 1;
      answerStop(turn, stop);
    };
    const failStop = (error: unknown): void => {
      stop.withdrawn = () => NOTHING_WITHDRAWN;
      stop.openWithdrawals = 0;
      clearTimeout(stop.timer);
      stop.timer = undefined;
      stop.replies.length = 0;
      stop.failure = abortFailure(error);
      answerAgentStreamInterrupt(
        session,
        reply,
        encodeAgentStreamInterruptAnswer({
          v: AGENT_STREAM_PROTOCOL,
          outcome: "cannot_stop",
          reason: stop.failure,
        })
      );
    };
    const abortTurn = (): void => {
      const pending = abort.call(context);
      unwritten.unreadStopped(session);
      shellScope.getRunning(session)?.stopStart();
      void pending
        ?.catch((error: unknown) => {
          stop.failure = abortFailure(error);
          logger.warn("envoy: Oh My Pi's abort rejected", {
            error: messageFor(error),
            sessionID: session,
          });
        })
        .then(() => {
          const now = vars.agentStreamTurn;
          if (now !== turn && now?.stop !== undefined) return;
          const hasEnded = now === turn && isBeingStopped(turn);
          if (hasEnded || context?.isIdle?.() === true) settleAgentStreamTurn();
        });
    };
    let isAborted = true;
    const unnamedStops = vars.way?.unnamedStops;
    const stoppedNatively = (
      ends: Promise<readonly StoppedMessage[]>,
      teller: SubagentMailOwner | undefined
    ): Promise<readonly StoppedMessage[]> =>
      ends.then(
        (messages) => {
          const unsure = messages.filter(({ end }) => end === "not-known");
          for (const { delivery } of unsure) {
            unnamedStops?.add(handledAttemptKey(delivery.id, delivery.attempt));
          }
          if (unsure.length > 0 && teller !== undefined) tellUntold(teller);
          return messages;
        },
        (error: unknown) => {
          logger.warn("envoy: a Stop could not take this session's messages back", {
            error: messageFor(error),
            sessionID: session,
          });
          return [];
        }
      );
    const namesIfAborted = (withdrawn: WithdrawnAttempts): WithdrawnAttempts =>
      isAborted ? withdrawn : { ...withdrawn, names: [] };
    const native = nativeOf(vars);
    if (native !== undefined) {
      const pressedAt = Date.now();
      const seen = native.records.view().then(seenAttemptsOf, (): SeenAttempts => new Map());
      const ends = stoppedNatively(native.session.stop(), native);
      const stopped = ends.then(async (messages) => {
        if (messages.every(({ end }) => end === "not-known")) return;
        const withdrawn = withdrawnAttempts(await seen, { pressedAt, saved: [] }, messages);
        stop.withdrawn = () => namesIfAborted(withdrawn);
      });
      try {
        abortTurn();
        void stopped.then(closeWithdrawal);
      } catch (error) {
        isAborted = false;
        failStop(error);
      }
      return;
    }
    const unfinished = vars.way?.transport.stopUnfinished();
    const withdrawal = withdrawForStop(context, turn);
    const { owner, pressedAt } = withdrawal;
    stop.withdrawn = () => withdrawnAttempts(owner?.seen, withdrawal, []);
    const onNative =
      unfinished &&
      stoppedNatively(unfinished, owner).then((messages) => {
        stop.withdrawn = () => namesIfAborted(withdrawnAttempts(owner?.seen, withdrawal, messages));
      });
    const taking = [...pendingInputsIn({ owner })].filter(
      (input) => input.state === "reserved" && input.takeEnded === undefined
    );
    for (const input of taking) {
      stop.openWithdrawals += 1;
      input.takeEnded = () => {
        if (input.state !== "accepted" || owner?.pendingInputs.get(input.claim) !== input) {
          closeWithdrawal();
          return;
        }
        takeBack(owner, input);
        const removed = [{ delivery: input.delivery, from: input }];
        const late = { ...withdrawal, removed, unplaced: [] };
        void finishStopWithdrawal(turn, late, true).then(closeWithdrawal);
      };
    }
    try {
      abortTurn();
      const saved = finishStopWithdrawal(turn, withdrawal, true);
      if (owner !== undefined) for (const input of taking) void saveStop(owner, input, pressedAt);
      const cards = unwritten.cardsStopped(session, stopSaver(owner, pressedAt));
      const { removed, unplaced } = withdrawal;
      if (onNative === undefined && removed.length + unplaced.length + cards.length === 0)
        closeWithdrawal();
      else void Promise.all([saved, onNative, ...cards]).then(closeWithdrawal);
    } catch (error) {
      isAborted = false;
      void finishStopWithdrawal(turn, withdrawal, false);
      for (const input of taking) delete input.takeEnded;
      failStop(error);
    }
  };

  const takeAgentStreamOrder = (
    session: string,
    { stopsUnanswered, data, reply, isCurrent, canAnswer }: AgentStreamOrder,
    view: AgentStreamView
  ): void => {
    const warn = (error: unknown): void => {
      logger.warn("envoy: agent stream control message failed", {
        error: messageFor(error),
        sessionID: session,
      });
    };
    try {
      const parsed: unknown = JSON.parse(codec.decode(data));
      if (typeof parsed !== "object" || parsed === null) return;
      const interrupt = parseAgentStreamInterrupt(parsed);
      if (interrupt !== null) {
        const isCarriedOut = reply !== undefined || stopsUnanswered;
        if (!vars.shuttingDown && isCurrent() && sessionOpen(session) && isCarriedOut) {
          interruptAgentStreamTurn(session, interrupt.turnId, reply);
        }
        return;
      }
      const history = parseAgentStreamHistoryRequest(parsed);
      if (history !== null) {
        if (reply !== undefined) {
          void answerAgentStreamHistory(session, history.before, reply, canAnswer).catch(warn);
        }
        return;
      }
      const request = parsed as AgentStreamControlMessage;
      if (request.type !== "replay" && request.type !== "watch") return;
      if (vars.agentStreamControlSession !== session) return;
      if (vars.activeSessionContext !== undefined && sessionOpen(session)) {
        refreshAgentStreamBranch(session, vars.activeSessionContext);
      }
      refreshAgentStreamSettings(session);
      const attached = vars.agentStreamViewerAttached;
      if (
        request.type === "replay" ||
        !attached ||
        Date.now() - vars.agentStreamCommandsRefreshedOnWatchAt >= AGENT_STREAM_WATCH_INTERVAL_MS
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
      const live = vars.activeSessionContext;
      if (sessionOpen(session) && live !== undefined) {
        agentStreamWork.refresh(() => live.sessionManager.getBranch?.() ?? []);
      }
      const ring = agentStreamOf(session);
      if (vars.activeSessionContext !== undefined) {
        recordStreamBranchEvents(session, vars.activeSessionContext);
      }
      const arming = !ring.watched;
      if (arming) {
        refreshAgentStreamContext(session);
      }
      const answer =
        request.type === "replay" && reply !== undefined
          ? JSON.stringify(ring.replay(session))
          : undefined;
      ring.noteViewer();
      vars.agentStreamViewerAttached = true;
      const subject = agentStreamFramesSubject(session);
      if (arming) ring.publishState(subject);
      if (arming || view.isFirstWatch) ring.publishReplacement(subject);
      view.isFirstWatch = false;
      if (answer === undefined || reply === undefined) return;
      reply.send(codec.encode(answer));
      ring.publishWork(subject);
    } catch (error) {
      warn(error);
    }
  };

  const pumpAgentStreamControl = async (
    subscription: InboundSubscription,
    session: string,
    transport: SessionInbound
  ): Promise<void> => {
    const view: AgentStreamView = { isFirstWatch: true };
    const isCurrent = (): boolean => vars.agentStreamControl === subscription;
    const canAnswer = (): boolean =>
      isCurrent() && !natsConnectionReplaced({ vars, transport }) && !transport.isClosed();
    try {
      for await (const { data, reply: subject } of subscription) {
        const reply =
          subject === undefined || subject === ""
            ? undefined
            : { send: (answer: Uint8Array) => transport.publish(subject, answer) };
        const order = { stopsUnanswered: false, data, reply, isCurrent, canAnswer };
        takeAgentStreamOrder(session, order, view);
      }
    } catch {}
    if (vars.agentStreamControl === subscription) vars.agentStreamControl = undefined;
    if (vars.shuttingDown || vars.agentStreamControlSession !== session) return;
    setTimeout(() => {
      if (vars.shuttingDown || vars.agentStreamControlSession !== session) return;
      void watchAgentStream(session).catch(() => undefined);
    }, RESUBSCRIBE_DELAY_MS);
  };

  const enterAgentStream = (session: string): void => {
    vars.agentStreamControl?.unsubscribe();
    vars.agentStreamControl = undefined;
    if (vars.agentStreamControlSession !== session) {
      pruneAgentStreams(session);
      vars.agentStreamViewerAttached = false;
      vars.agentStreamCommandsRefreshedOnWatchAt = -Infinity;
      forgetAgentStreamContext();
    }
    vars.agentStreamControlSession = session;
  };

  const takeNativeOrders = (way: SessionWay, native: NativeMail): void => {
    const { sessionID: session } = way;
    const view: AgentStreamView = { isFirstWatch: true };
    const isCurrent = (): boolean => nativeOf(vars) === native;
    way.transport.onOrder((data, answer) => {
      const reply =
        answer === undefined
          ? undefined
          : {
              send: (given: Uint8Array) => {
                if (answer(given)) return;
                logger.info("envoy: an answer to the live view was dropped: no connection stands", {
                  sessionID: session,
                });
              },
            };
      takeAgentStreamOrder(
        session,
        { stopsUnanswered: true, data, reply, isCurrent, canAnswer: isCurrent },
        view
      );
    });
  };

  const watchAgentStream = async (
    session: string,
    connect: () => Promise<SessionInbound> = ensureConnection
  ): Promise<void> => {
    if (liveViewOff({ vars })) return;
    if (vars.agentStreamControlSession === session && vars.agentStreamControl !== undefined) return;
    enterAgentStream(session);
    if (nativeOf(vars) !== undefined) return;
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

  pi.on("before_provider_request", async (_event, context) => {
    unwritten.requestSent(eventSessionID(context));
  });

  pi.on("session_clear", async (_event, context) => {
    const session = eventSessionID(context);
    if (vars.subagentID !== "" && session === vars.subagentID) {
      later.subagentInbox.contextCleared();
      return;
    }
    const reset = context?.sessionManager
      .getEntries()
      .findLast((entry) => stringField(entry, "type") === "reset_boundary");
    const resetAtMs = Date.parse(stringField(reset, "timestamp") ?? "");
    unwritten.contextCleared(session, Number.isNaN(resetAtMs) ? undefined : resetAtMs);
  });

  pi.on("message_start", async (event, context) => {
    transcriptSources.grew();
    const shown = typedPictures.started(event.message);
    if (shown !== undefined) markPicturesShown(shownPictures(vars.sessionID), shown);
    const session = eventSessionID(context);
    if (stringField(event.message, "role") === "assistant") unwritten.requestSent(session);
    if (vars.activeSessionContext !== undefined && sessionOpen(session)) {
      refreshAgentStreamBranch(session, vars.activeSessionContext);
    }
    recordAgentStreamMessage(event.message, true, session, context);
  });
  pi.on("message_update", async (event, context) => {
    recordAgentStreamMessage(event.message, true, eventSessionID(context), context, "update");
  });
  pi.on("tool_execution_start", async (event, context) => {
    const session = eventSessionID(context);
    agentStreams.get(session)?.toolStarted(agentStreamFramesSubject(session), event.toolCallId);
  });

  pi.on("message_end", async (event, context) => {
    const { message } = event;
    if (!vars.shuttingDown) cardWake.messageEnd(message, context);
    const host = eventSessionID(context);
    if (!vars.shuttingDown && host === vars.sessionID) agentStreamWork.messageEnded(message);
    if (endsEval(message)) rereadPlanSoon(context);
    if (vars.subagentID === host) later.subagentInbox.written(message, context);
    const userTurn = nativeUserTurn(message) ? message : undefined;
    const mayMatchDispatch =
      userTurn === undefined ||
      messageTag(message) !== undefined ||
      context.mode !== "rpc" ||
      !managedStreamSession(host, () => context.sessionManager.getBranch?.() ?? []);
    const recorded = recordAgentStreamMessage(message, false, host, context);
    matchStreamTurn(host, message, !mayMatchDispatch);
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
    if (mayMatchDispatch) settleWritten(host, unwritten.written(message));
    const tag = storedTag(message);
    if (tag !== undefined && !isCardTag(tag)) {
      void recordsFor({ vars, session: host })
        ?.confirmLateRows()
        .catch(() => undefined);
    }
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
    enterAgentStream,
    takeNativeOrders,
    refreshAgentStreamBranch,
    recordStreamBranchEvents,
    refreshAgentStreamContext,
    recordStreamDispatchFirst,
    forgetAgentStreamContext,
    publishAgentStreamTurn,
    settleAgentStreamTurn,
    watchAgentStream,
    eventSessionID,
    agentStreamWork,
    stopAgentStreamWork,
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
  ): SessionLeftError => {
    const host = hostSessionID();
    if (host === from) {
      return new SessionLeftError(
        `session ${from} was left and opened again while its claim of role ${role} ran; the next pass hands the claim back, or keeps it if this session's records name the role`
      );
    }
    return new SessionLeftError(
      claimAdopted
        ? `the session moved from ${from} to ${host} while its claim of role ${role} was in flight; the next pass keeps the hold for the session the host is on, or hands it back`
        : `the session moved from ${from} to ${host} while its claim of role ${role} ran; nothing was claimed`
    );
  };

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
    AgentStreamPublishersPart &
    HostSessionPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    notify,
    program,
    active,
    sessionRegistry,
    lacksRelay,
    requireEnvoy,
    passDeadlineMs,
    registrationProof,
    dialInbound,
    ensureConnection,
    sendNotice,
    openTargets,
    directSubagents,
    refusedFollows,
    releasesOnWire,
    releaseFollows,
    topicTurns,
    registrationFollows,
    followed,
    drainingFollows,
    followNew,
    follow,
    dropFollow,
    settlePendingFollows,
    releaseReturned,
    ledgerFollowedChanged,
    takeDeliveryAnswer,
    transcriptSources,
    continuedBy,
    hostSessionID,
    sessionOpen,
  } = scope;
  const ensureHeartbeat: EnvoyExtensionLater["ensureHeartbeat"] = (...args) =>
    later.ensureHeartbeat(...args);
  const transcriptRoleRecord: EnvoyExtensionLater["transcriptRoleRecord"] = (...args) =>
    later.transcriptRoleRecord(...args);
  const inTopicTurns: EnvoyExtensionLater["inTopicTurns"] = (...args) =>
    later.inTopicTurns(...args);
  const sessionRole = goTrimSpace(process.env.ENVOY_SESSION_ROLE ?? "") || undefined;
  const sessionRoleSession = process.env.ENVOY_SESSION_ROLE_SESSION?.trim() || undefined;
  const roleTopics = readRoleTopics(
    program === undefined ? process.env[ROLE_TOPICS_VAR] : undefined
  );
  if (roleTopics.error !== undefined) logger.warn(`envoy: ${roleTopics.error}`);
  const roleTopicFollows = createRoleTopicFollows({
    roleTopics,
    follow: followNew,
  });
  later.roleTopicFollows = roleTopicFollows;
  const endRoleFollows = (subjects: readonly string[]): readonly string[] => {
    for (const subject of subjects) dropFollow(subject);
    const delivery = vars.relay?.sessionID === vars.sessionID ? vars.relay.delivery : undefined;
    if (delivery === undefined) return subjects;
    delivery.endFollowsAt(
      subjects.filter((subject) => roleTopics.names(subject)),
      Date.now()
    );
    const ended = delivery.snapshot().ended ?? {};
    return subjects.filter((subject) => {
      if (ended[subject] === undefined) return true;
      drainingFollows.add(subject);
      return false;
    });
  };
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

  const appendRoleClaimEntry: RegistrationStateDeps["appendRoleClaimEntry"] = ({
    role,
    sessionID: claimedFor,
    clientInstanceID,
  }) => {
    if (vars.shuttingDown) return;
    const newest =
      sessionRole !== undefined && listenerRoleKey(role) === listenerRoleKey(sessionRole)
        ? transcriptRoleRecord(vars.activeSessionContext?.sessionManager.getBranch?.() ?? [])
        : undefined;
    const recorded =
      newest?.role === role &&
      newest.session_id === claimedFor &&
      newest.client_instance_id === clientInstanceID;
    if (recorded) {
      vars.heldEntries.delete(ROLE_CLAIM_ENTRY);
    } else {
      const movedOffLaunch =
        sessionRole !== undefined &&
        claimedFor === sessionRoleSession &&
        listenerRoleKey(role) !== listenerRoleKey(sessionRole);
      appendOrHold(
        (customType, data) => pi.appendEntry(customType, data),
        vars.heldEntries,
        claimedFor,
        ROLE_CLAIM_ENTRY,
        {
          role,
          session_id: claimedFor,
          client_instance_id: clientInstanceID,
          ...(movedOffLaunch ? { launch_role: sessionRole } : {}),
        }
      );
    }
    if (vars.activeSessionContext !== undefined) ensureHeartbeat(vars.activeSessionContext);
  };

  const registrationState = createRegistrationState({
    client: sessionRegistry,
    subscribe: (input) => requireEnvoy().client.subscribe(input),
    sessionOpen,
    mayContinue: (id) => {
      const host = hostSessionID();
      return host !== vars.sessionID || continuedBy(host).includes(id);
    },
    visit: () => registrations.visit(),
    stopping: () => vars.shuttingDown,
    deadlineMs: passDeadlineMs,
    notify: (message, level) => notify(vars.activeSessionContext, message, level),
    log: logger,
    appendRoleClaimEntry,
    dial: dialInbound,
    connect: ensureConnection,
    subscribeTopic: async (topic) => follow(topic),
    closeSubjects: (held, closed) => {
      const id = held === "" ? vars.sessionID : held;
      const subjects =
        id === vars.sessionID
          ? endRoleFollows(closed)
          : closed.filter((subject) => !roleTopics.names(subject));
      for (const subject of closed) dropFollow(subject);
      if (subjects.length === 0 || id === "") return;
      topicTurns.removeUnawaited(subjects);
      void inTopicTurns(
        subjects,
        () =>
          releaseFollows(id, {
            topics: subjects,
            warnings: {
              failed:
                "envoy: a role's notice subjects or topics were not taken out of the registry",
              what: "a role's notice subjects or topics",
            },
          }),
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
    if (id === "" || active === undefined || vars.nativeSessions.has(id)) return;
    await registrations.deregister(
      id,
      () =>
        registrationState.deregister(id, endsAt === undefined ? undefined : endsAt - Date.now()),
      settleMs
    );
  };
  later.deregisterSession = deregisterSession;

  const inboundOutage = inboundUnavailableWithTopics(
    (outage, telling) => {
      const lines = INBOUND_UNAVAILABLE_LINES[outage.kind];
      const retrying = registrations.retryingText(UNREACHED_RETRY_TEXT);
      logger.warn(lines.log(outage.why));
      if (outage.kind === "github_withheld") {
        if (!sendNotice(inboundUnavailableNoticeText(outage, retrying))) telling.rearm();
      }
    },
    {
      restored: (ended) => {
        const lines = INBOUND_RESTORED_LINES[ended.kind];
        logger.info(lines.log);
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

  const registrations = registrationLane<RegistrationAnswer>({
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
      logger.debug("envoy: the tmux place reading failed", {
        error: messageFor(error),
      }),
  });

  const registerNative = async (
    { registry }: NativeMail,
    sent: RegistrationSend
  ): Promise<RegistrationAnswer> => {
    const registeringFor = vars.sessionID;
    const visit = registrations.visit();
    await registry.sync();
    if (vars.shuttingDown || !sessionOpen(registeringFor)) throw new RegistrationStoppingError();
    sent.check();
    const role = registrationState.heldRole();
    const topics = [
      ...registrationTopics(
        legacyAgentSubject(registeringFor),
        registrationFollows(),
        role === undefined ? [] : [role],
        followed.blockedPullRequestBases
      ),
      ...directSubagents.keys(),
    ];
    const answer = await registrationState.registering(
      { sessionID: registeringFor, topics },
      async () => {
        await ledgerFollowedChanged();
        return await registry.follow(topics);
      }
    );
    if (sent.counts()) inboundOutage.accepted();
    settlePendingFollows(visit, topics);
    return answer;
  };

  const registeredByProgram = (): Promise<RegistrationAnswer> => {
    const { sessionID } = vars;
    return registrationState.registering({ sessionID, topics: [] }, () =>
      sessionRegistry().getInterest(sessionID)
    );
  };

  const tellFollows = (relay: Relay, warnings: SubscribeResult["warnings"]): void => {
    if (vars.relay !== relay) return;
    const { lines } = wishesOnRelay(relay.untoldFollows, () => false, warnings);
    relay.untoldFollows = [];
    if (lines.length === 0) return;
    sendNotice([envoyNoticeText({ notice: "Envoy topic warnings" }), ...lines].join("\n"));
  };

  const sendRegistrationNow = (
    send: (input: RegistrationInput) => Promise<SubscribeResult>,
    sent: RegistrationSend,
    relayMissing?: string
  ): Promise<RegistrationAnswer> => {
    if (vars.shuttingDown) return Promise.reject(new RegistrationStoppingError());
    if (program !== undefined) return registeredByProgram();
    const native = nativeOf(vars);
    if (native !== undefined) return registerNative(native, sent);
    if (lacksRelay()) return Promise.reject(withoutPath(vars));
    const place = tmuxPlaces.place();
    const registeringFor = vars.sessionID;
    const visit = registrations.visit();
    let carried: readonly string[] = [];
    let sentEpoch: string | undefined;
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
    return registerWithRelay({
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
      followed: registrationFollows,
      subagentTopics: () => directSubagents.keys(),
      roles: role === undefined ? [] : [role],
      blockedPullRequestBases: () => followed.blockedPullRequestBases,
      outage: inboundOutage,
      counts: sent.counts,
      send: (topics, delivery) => {
        carried = topics;
        sentEpoch = delivery.epoch;
        return send({
          sessionID: registeringFor,
          directory: vars.sessionDirectory,
          ...(proof === undefined ? {} : { registrationProof: proof }),
          topics,
          exactTopics: true,
          port: 0,
          title: vars.activeSessionContext?.sessionManager.getSessionName?.() ?? "",
          capabilities:
            REGISTRATION_CAPABILITIES[
              sideTurn(vars.activeSessionContext) === undefined ? "withoutBtw" : "withBtw"
            ][pi.sendUserInput === undefined ? "modes" : "withShell"],
          driving: false,
          selfSubscribed: true,
          plugin: { name: packageName, version: packageVersion },
          transcriptSources: transcriptSources.current(registeringFor),
          delivery,
          ...(place === undefined ? {} : { place }),
          fenced: sent.fenced,
          onUnanswered: () => topicTurns.expectLateCall(registeringFor, topics),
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
        if (asking !== undefined) {
          takeDeliveryAnswer(registeringFor, asking, result);
          tellFollows(asking, result.warnings);
          asking.records.followsAnswered(carried).catch((error: unknown) => {
            logger.warn("envoy: the listener's answer to a follow was not saved", {
              error: messageFor(error),
            });
          });
        }
        if (
          asking !== undefined &&
          vars.relay === asking &&
          vars.sessionID === registeringFor &&
          sentEpoch === asking.delivery.epoch().id
        ) {
          asking.attachedEpoch = asking.delivery.epoch();
        }
        settlePendingFollows(visit, carried);
        releaseReturned(registeringFor, result.topics);
      },
      drop: (topics, reason) => {
        if (asking !== undefined) asking.attachedEpoch = undefined;
        refusedFollows.refuse(topics, reason);
        if (vars.sessionID !== registeringFor) return;
        const stillFollowed = topics.filter(dropFollow);
        for (const topic of topics) {
          drainingFollows.delete(topic);
          directSubagents.delete(legacyTwin(topic) ?? topic);
        }
        const relayed = openTargets().flatMap((target) =>
          topics.filter((topic) => target.topics.delete(topic))
        );
        roleTopicFollows.refuse(topics);
        if (stillFollowed.length === 0 && relayed.length === 0) return;
        ledgerFollowedChanged().catch((error: unknown) => {
          logger.warn(
            "envoy: the topics the listener refused stay in the ledger until it is written next",
            {
              error: messageFor(error),
            }
          );
        });
        if (stillFollowed.length === 0) return;
        notify(
          vars.activeSessionContext,
          `envoy: the listener refused ${stillFollowed.join(", ")} for this session's projects (${reason}); the session no longer follows them`,
          "warning"
        );
        sendNotice(refusedTopicsNoticeText(stillFollowed, reason));
      },
      log: (line) => logger.warn(`envoy: ${line}`),
      stopping: () => vars.shuttingDown || sent.fenced(),
    }).catch((error: unknown) => {
      if (asking !== undefined && asking.attachedEpoch?.id === sentEpoch) {
        asking.attachedEpoch = undefined;
      }
      throw error;
    });
  };

  const savingRoleTopics = (id: string, saves: FollowSaves): Promise<void> | undefined => {
    const { relay } = vars;
    if (relay?.sessionID !== id || saves.isLate || !roleTopicFollows.owed()) return undefined;
    relay.delivery.adoptFollows(roleTopicFollows.subjects(), Date.now());
    return relay.records.timesSaving();
  };

  const sendRegistration = (
    send: (input: RegistrationInput) => Promise<SubscribeResult>,
    sent: RegistrationSend,
    relayMissing?: string,
    saves = new FollowSaves()
  ): Promise<RegistrationAnswer> => {
    const id = vars.sessionID;
    const removing = releasesOnWire.get(id);
    const reading = transcriptSources.reading();
    const saving = savingRoleTopics(id, saves);
    if (removing === undefined && reading === undefined && saving === undefined) {
      return sendRegistrationNow(send, sent, relayMissing);
    }
    return Promise.all([removing, reading, saves.settle(saving)]).then(() => {
      if (vars.shuttingDown || !sessionOpen(id)) throw new RegistrationStoppingError();
      sent.check();
      return savingRoleTopics(id, saves) === undefined
        ? sendRegistrationNow(send, sent, relayMissing)
        : sendRegistration(send, sent, relayMissing, saves);
    });
  };

  const registerSession = () => registrations.register();
  later.registerSession = registerSession;

  return {
    sessionRole,
    sessionRoleSession,
    roleTopics,
    roleTopicFollows,
    endRoleFollows,
    sessionRoleRefusal,
    requireSessionRoleFor,
    appendRoleClaimEntry,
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
  scope: Pick<DispatchSessionPart, "bindDispatchSession"> & {
    readonly host: string;
  }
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

function installMailHarness(
  scope: EnvoyExtensionSetup &
    ShownPicturesPart &
    InboundDialPart &
    DispatchReplyPart &
    UnwrittenFramesPart &
    PersonTurnsPart &
    ControllerRequestsPart &
    DeliveryPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    publishedInterface,
    markPicturesShown,
    underWay,
    postReply,
    sendAnswer,
    unwritten,
    answers,
    answerKey,
    answerOnce,
    commandKind,
    runShellTurn,
    answerShellCommand,
    typeInput,
    isHumanDispatchCard,
    warnNotTaken,
    readControllerRequest,
    isStartupTurn,
    handOnNative,
    noteInbox,
    stillHandling,
    followed,
    followsOf,
    endSessionFollows,
    followAskedAt,
    restoreSessionFollows,
    followedAfter,
  } = scope;
  const isController = (): boolean => publishedInterface?.roleClaim.controllerProcess === true;

  const controllerWord = async (
    session: string,
    rendered: RenderInboundResult
  ): Promise<ControllerWord | undefined> => {
    const { delivery } = rendered;
    const person = controllerPerson(publishedInterface, rendered);
    if (delivery === undefined || person === undefined) return undefined;
    if (delivery.mode !== "btw" && isStartupTurn(session)) {
      return { kind: "later", reason: "the controller's first turn has not ended" };
    }
    const read = await readControllerRequest(session, person, delivery);
    return read.kind === "later" ? { kind: "later", reason: messageFor(read.error) } : read;
  };

  const harnessFor = (session: string, records: RecordRuntime): SessionMailHarness => {
    const native = (): NativeMail | undefined => {
      const mail = nativeOf(vars);
      return mail?.sessionID === session && later.sessionOpen(session) ? mail : undefined;
    };
    const dispatch = (timeoutMs: number) => timedDispatchClient(timeoutMs, () => session);
    const readWhole: MailHarnessHost["readWhole"] = async ({ rendered, subject }, whole) => {
      const { envelope } = rendered;
      if (envelope === undefined) return rendered;
      const again = (body: WholeBody): RenderInboundResult =>
        renderInbound(JSON.stringify(envelope), session, subject, body, {
          skipNothing: isController(),
          namesRoleProject: true,
          follows: followsOf(session),
          askedFollows: session === vars.sessionID ? followed.asked() : undefined,
          followedAfter: session === vars.sessionID ? followedAfter : undefined,
        });
      const known = whole === undefined ? rendered : again(whole);
      return await renderWithWholeBody(known, session, dispatch, again);
    };
    return createMailHarness({
      sessionId: session,
      records,
      unwritten,
      showsEveryEvent: isController,
      follows: () => followsOf(session) ?? [],
      askedFollows: () => (session === vars.sessionID ? followed.asked() : []),
      followedAfter: (topic, at) => session === vars.sessionID && followedAfter(topic, at),
      followAskedAt: (topic) => (session === vars.sessionID ? followAskedAt(topic) : undefined),
      restoreFollows: (topics) => restoreSessionFollows(session, topics),
      endFollows: (topics, closedAt, isPending) =>
        endSessionFollows(session, topics, closedAt, isPending),
      requireHere() {
        if (!later.sessionOpen(session)) throw withoutPath(vars);
      },
      isUnread(row) {
        const context = vars.activeSessionContext;
        if (!later.sessionOpen(session) || context?.isIdle?.() !== true) return false;
        return isUnreadRow(context.sessionManager.getBranch?.() ?? [], row);
      },
      handOn(message) {
        const mail = native();
        if (mail === undefined) throw withoutPath(vars);
        return handOnNative(mail, message);
      },
      post: (delivery, result, client) =>
        underWay(session, () => postReply(delivery, result, session, client)),
      stillHandling,
      commandKind,
      dispatch,
      controllerWord: (rendered) => controllerWord(session, rendered),
      accept: (rendered, isNew) =>
        acceptUnlessStopped({
          actorId: session,
          checkRecipient: () => {
            if (native() === undefined) throw withoutPath(vars);
          },
          dispatch,
          frame: undefined,
          handle: async () => undefined,
          handled: () => false,
          stoppedAt: () => undefined,
          resumesTake: isNew,
          rendered,
          warn: warnNotTaken,
        }),
      readWhole,
      async prepareCard(message, whole) {
        const rendered = await readWhole(message, whole);
        const { content, shown } = await cardPictures({ rendered, session });
        for (const arming of askArmingFor({
          isHumanDispatchCard,
          vars,
          rendered,
          session,
          armAskAwarenessForPersonInput: later.armAskAwarenessForPersonInput,
        })) {
          await arming;
        }
        return { content, pictures: shown };
      },
      async prepareTurn({ body }) {
        const { content, shown } = await withDeliveredPictures(
          body,
          pictureAddresses(body),
          () => dispatch(DELIVERY_PICTURES_TIMEOUT_MS),
          false,
          shownPictures(session)
        );
        return { content, pictures: shown };
      },
      received({ envelope }) {
        if (envelope !== undefined) noteInbox(envelope);
      },
      picturesShown: (pictures) => markPicturesShown(shownPictures(session), pictures),
      async typeInput(turn, prepared) {
        const { sendUserInput } = pi;
        const end =
          sendUserInput === undefined
            ? undefined
            : await typeInput(sendUserInput, session, turn, prepared, () => false);
        if (end === undefined) throw new LoggableError("Oh My Pi took no typed input");
        return end;
      },
      async runShell({ delivery, identity }, begin) {
        const { id, attempt, body } = delivery;
        const command = shellCommandFrom(body);
        if (command === undefined) throw new LoggableError("the message holds no shell command");
        const { way } = vars;
        const mail = native();
        const isLeft = (): boolean => way?.hasLeft === true || !later.sessionOpen(session);
        const isHeard = (): boolean =>
          mail === undefined ? isLeft() : way?.transport.native() === mail.session;
        const address = { session_id: session, message_id: id, attempt };
        const reply = Promise.withResolvers<DeliveryReplyArgs>();
        const answer = answerOnce(address, async () => {
          const end = await runShellTurn({
            session,
            identity,
            records,
            messageID: id,
            line: body,
            command,
            closed: () =>
              vars.shuttingDown
                ? shellCommandShutdownReport(body)
                : isLeft()
                  ? shellCommandMovedReport(body)
                  : undefined,
            hasMoved: () => !isHeard(),
            start: begin,
          });
          if (!isHeard()) return await answerShellCommand(records, delivery, session, end);
          reply.resolve(commandReply(end.report, end.outcome));
          return { kind: "answered-command", shown: false, answer: records.answered(delivery) };
        });
        const heard = await Promise.race([reply.promise, answer.then(() => undefined)]);
        if (heard === undefined) throw withoutPath(vars);
        answers.delete(answerKey(address));
        return heard;
      },
      sideTurn: () => sideTurn(vars.activeSessionContext),
      async sendBeside(delivery, reply) {
        const end = await sendAnswer(delivery, session, reply);
        if (end.kind === "refused") throw end.error;
      },
    });
  };

  return { harnessFor };
}

type MailHarnessPart = ReturnType<typeof installMailHarness>;

function installSessionWays(
  scope: EnvoyExtensionSetup &
    EnvoyClientPart &
    InboundDialPart &
    UnwrittenFramesPart &
    Pick<PersonTurnsPart, "keepTypedCommands"> &
    DeliveryPart &
    AgentStreamPart &
    RegistrationPart &
    MailHarnessPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    nativePath,
    pi,
    logger,
    requireEnvoy,
    brokerServers,
    passDeadlineMs,
    continuedBy,
    serverClock,
    sendNotice,
    within,
    followNew,
    dropFollow,
    drainingFollows,
    childTopicHeld,
    openTargets,
    refusedFollows,
    ledgerFollowedChanged,
    tellUntold,
    keepTypedCommands,
    closeRelay,
    heldBy,
    enterAgentStream,
    takeNativeOrders,
    nativeRemovals,
    stopsUntoldIn,
    roleTopicFollows,
    registrationState,
    tmuxPlaces,
    harnessFor,
  } = scope;
  const toldIn = createToldSilences();
  const outages = new Map<string, RecordsOutage>();
  const outageOf = (session: string): RecordsOutage => {
    let outage = outages.get(session);
    if (outage === undefined) {
      outage = recordsOutage({
        show: (text) => sendNotice(text),
        stopping: () => vars.shuttingDown || !later.sessionOpen(session),
      });
      outages.set(session, outage);
    }
    return outage;
  };

  const openRecords = async (
    context: SessionContext,
    host: string,
    handle: TaskHandle,
    openPath: (opened: OpenedRecords) => void | Promise<void>
  ): Promise<void> => {
    const manager = context.sessionManager;
    const records = createEntryRuntime({
      host: pi,
      manager,
      log: (message, detail) => logger.warn(message, detail),
      outage: outageOf(host),
    });
    const isFirstStart = (): boolean => !manager.getEntries().some(isConversation);
    let startsFirst: boolean | undefined;
    const opening = Promise.withResolvers<string | undefined>();
    let failure: string | undefined;
    const endOpening = (): void => {
      if (vars.openingRecords === records) vars.openingRecords = undefined;
    };
    vars.openingRecords = records;
    try {
      const opened = await records.open(() => {
        startsFirst ??= isFirstStart();
        if (handle.releaseStart()) {
          vars.releasedStart = { sessionID: host, opened: opening.promise };
        }
      });
      if (opened.kind !== "found") {
        throw new RecordsUnavailableError(
          `the records of this session cannot be read: ${opened.kind === "unavailable" ? opened.reason : "its journal lists none"}`
        );
      }
      handle.check();
      if (process.env[ASKED_FILE_VAR] !== undefined) vars.topicsUnreadOf = host;
      const isListNew = await takeFollowsOfEnvoyAgent(opened.value, {
        file: process.env[ASKED_FILE_VAR],
        session: host,
        row: async () => {
          startsFirst ??= isFirstStart();
          handle.releaseStart();
          vars.releasedStart = { sessionID: host, opened: opening.promise };
          const row = await requireEnvoy()
            .client.getInterest(host)
            .catch((error: unknown) => {
              if (error instanceof EnvoyApiError && error.details.status === 404) return undefined;
              throw error;
            });
          handle.check();
          return row?.topics;
        },
        save: async (follows, followed) => {
          await later.followedByItself(records, followed);
          await records.save("follow-change", follows);
        },
        log: (message, error) => logger.warn(`envoy: ${message}`, { error: messageFor(error) }),
      });
      const view = isListNew ? await records.view() : opened.value;
      handle.check();
      vars.topicsUnreadOf = undefined;
      endOpening();
      await openPath({
        records,
        view,
        startsFirst: startsFirst ?? isFirstStart(),
      });
    } catch (error) {
      endOpening();
      records.close();
      failure = messageFor(error);
      throw error;
    } finally {
      if (vars.releasedStart?.opened === opening.promise) vars.releasedStart = undefined;
      opening.resolve(failure);
    }
  };

  let awaited: SessionWay | undefined;
  let replaced: SessionTransport | undefined;
  let ending: Promise<void> = Promise.resolve();

  const pathMoved = (way: SessionWay): void => {
    const context = vars.activeSessionContext;
    if (vars.way !== way || awaited === way || context === undefined || vars.shuttingDown) return;
    later.pathMoved(context).catch((error: unknown) => {
      logger.warn("envoy: the session was not registered on its new path to Envoy", {
        error: messageFor(error),
        sessionID: way.sessionID,
      });
    });
  };

  const endRelay = (): void => {
    closeRelay();
    vars.agentStreamControl?.unsubscribe();
    vars.agentStreamControl = undefined;
    vars.stopInboundKeeper();
    const { connection } = vars;
    vars.connection = undefined;
    connection?.close().catch((error: unknown) => {
      logger.warn("envoy: the relay's connection was not closed", { error: messageFor(error) });
    });
  };

  const changedElsewhere = (change: () => void): void => {
    change();
    ledgerFollowedChanged().catch((error: unknown) => {
      logger.warn("envoy: a change of the session's topics was not saved", {
        error: messageFor(error),
      });
    });
  };

  const nativeMailOf = (
    { sessionID, records }: Pick<SessionWay, "sessionID" | "records">,
    session: NativeSession
  ): NativeMail => {
    const mail: NativeMail = {
      sessionID,
      records,
      session,
      isAttached: false,
      earlier: { cards: [] },
      directMail: new Map(),
      passOver: async () => undefined,
      tellUntold: stopsUntoldIn(sessionID, records, () => mail),
      registry: createNativeRegistry({
        sessionID,
        clientInstanceID: registrationState.clientInstanceID,
        native: session,
        view: records.view,
        directory: () => vars.sessionDirectory,
        listener: requireEnvoy().client,
        wasNative: (other) => vars.nativeSessions.has(other),
        isSubagentAddress: (topic) => subagentAddressIn(topic) !== undefined,
        clock: systemClock,
        began: (topics) =>
          changedElsewhere(() => {
            for (const topic of topics) if (!childTopicHeld(topic)) followNew(topic);
          }),
        ended: (topics) =>
          changedElsewhere(() => {
            refusedFollows.refuse(topics, NO_LONGER_LISTED);
            for (const topic of topics) dropFollow(topic);
            for (const target of openTargets()) {
              for (const topic of topics) target.topics.delete(topic);
            }
            roleTopicFollows.refuse(topics);
          }),
        roleMoved: (isHeld) => {
          if (isHeld) registrationState.clearRefusal(sessionID);
          if (vars.way?.sessionID === sessionID) pathMoved(vars.way);
        },
      }),
    };
    return mail;
  };

  const presenceOf = (sessionID: string, takes: readonly DeliveryCapability[]): EnvoyPresence => {
    const place = tmuxPlaces.place();
    const label = machineLabel();
    return {
      protocol: ENVOY_PRESENCE_PROTOCOL,
      session_id: sessionID,
      client_instance_id: registrationState.clientInstanceID,
      instance_missing: false,
      plugin: packageName,
      plugin_version: packageVersion,
      machine_id: machineID(),
      host: machineID(),
      ...(label === undefined ? {} : { machine_label: label }),
      dir: vars.sessionDirectory,
      title: vars.activeSessionContext?.sessionManager.getSessionName?.() ?? "",
      capabilities: pi.sendUserInput === undefined ? takes : [...takes, SHELL_INPUT_CAPABILITY],
      ...(place === undefined ? {} : { tmux_place: place }),
    };
  };

  const openWay = (
    context: SessionContext,
    sessionID: string,
    { records, view, startsFirst }: OpenedRecords,
    { removalRequestsAndReports, ...path }: NativeBuild,
    servers: PathServers
  ): SessionWay => {
    const manager = context.sessionManager;
    const takesPlaceOf = replaced;
    replaced = undefined;
    const way: SessionWay = openSessionWay({
      ...path,
      sessionId: sessionID,
      process: registrationState.clientInstanceID,
      records,
      held: heldBy(sessionID),
      openedView: view,
      capabilities: {
        durableRecords: true,
        confirmsDurableWrites: records.tellsSaves,
        removalRequestsAndReports,
        listenerSocket: false,
        takesBackQueued: takesCardsBack(vars) && pi.sendUserInput !== undefined,
      },
      servers,
      deliveryModes: {
        kind: "known",
        takes: sideTurn(context) === undefined ? CAPABILITIES_WITHOUT_BTW : DELIVERY_CAPABILITIES,
      },
      harness: harnessFor(sessionID, records),
      removals: nativeRemovals(sessionID),
      turnAdmission: {
        get closed() {
          return scope.admission.closed;
        },
        enter() {
          vars.lastInputAt = process.hrtime.bigint();
          return scope.admission.closed ? scope.admission.wait() : undefined;
        },
      },
      told: toldIn(sessionID),
      clock: systemClock,
      clockOffset: () => serverClock.offset(),
      log: (level, text) => logger[level](`envoy: ${text}`),
      startsFirst,
      recordOf: (other) =>
        recordBeside(
          {
            sessionFile: manager.getSessionFile(),
            storage: manager.getStorage?.(),
            findSessionFiles: pi.pi?.findSessionFiles,
          },
          other
        ),
      replacedBefore: async () => replacedSessionsIn(manager.getEntries(), sessionID),
      ...(takesPlaceOf === undefined
        ? {}
        : {
            replaces: {
              session: takesPlaceOf,
              roles: [],
            },
          }),
      signIn: (tokens, chosen) =>
        signInOnDemand({
          env: process.env,
          session: () => sessionID,
          ...(tokens === undefined ? {} : { tokens }),
          servers: chosen,
          connectionName: clientConnectionName(`omp-${sessionID}`, connectionBuild()),
          warn: (text) => logger.warn(`envoy: ${text}`),
          dial: natsConnectStore[NATS_CONNECT]?.connect ?? connect,
        }),
      presence: (takes) => presenceOf(sessionID, takes),
      opened(session) {
        const mail = nativeMailOf({ sessionID, records }, session);
        void session.ready.then(
          () => {
            mail.isAttached = true;
          },
          () => undefined
        );
        vars.nativeMail = mail;
        vars.nativeSessions.add(sessionID);
        drainingFollows.clear();
        enterAgentStream(sessionID);
        takeNativeOrders(way, mail);
        tellUntold(mail);
        pathMoved(way);
      },
      roleAnswered(role, isHeld) {
        if (vars.nativeMail?.sessionID === sessionID) {
          vars.nativeMail.registry.roleAnswered(role, isHeld);
        }
      },
      relayBegins() {
        vars.nativeSessions.delete(sessionID);
        pathMoved(way);
      },
      relayEnds: async () => {
        if (vars.way !== way || vars.shuttingDown) return;
        if (vars.relay !== undefined) {
          vars.relay.isMoved = true;
          keepTypedCommands(vars.relay);
        }
        endRelay();
      },
    });
    return way;
  };

  const endInTurn = (what: string, end: () => Promise<unknown>): void => {
    ending = Promise.all([
      ending,
      end().catch((error: unknown) => {
        logger.warn(`envoy: ${what}`, { error: messageFor(error) });
      }),
    ]).then(() => undefined);
  };
  const closeTransport = (transport: SessionTransport): void =>
    endInTurn("the way of a session that was left was not closed", () => transport.close());

  const forgetWay = (host: string): void => {
    const { way, nativeMail } = vars;
    if (way === undefined) return;
    if (way.relay !== undefined) endRelay();
    way.held.end();
    vars.way = undefined;
    vars.nativeMail = undefined;
    const isLeft = way.sessionID !== host;
    if (isLeft && way.isReplaced) {
      way.keepView();
      way.records.close();
      if (replaced !== undefined) closeTransport(replaced);
      replaced = way.transport;
      return;
    }
    const givesBack = isLeft && !continuedBy(host).includes(way.sessionID);
    const roles = givesBack ? (nativeMail?.registry.roles() ?? []) : [];
    endInTurn("the way of a session that was left was not closed", async () => {
      const releases = roles.map((role) => nativeMail?.session.releaseRole(role, "release"));
      await within(
        Promise.all(releases),
        WAY_LEAVES_WITHIN_MS,
        "the release of the left session's roles"
      ).catch((error: unknown) => {
        logger.warn("envoy: a left session's roles were not given back", {
          error: messageFor(error),
          sessionID: way.sessionID,
        });
      });
      way.records.close();
      await way.transport.close();
    });
  };

  const startOf = async (way: SessionWay): Promise<void> => {
    awaited = way;
    try {
      await within(
        way.started,
        startTradeBoundMs(passDeadlineMs()),
        "the start of the session's way to Envoy"
      );
    } catch (error) {
      logger.warn("envoy: the session has no path to Envoy yet", {
        error: messageFor(error),
        sessionID: way.sessionID,
      });
    } finally {
      if (awaited === way) awaited = undefined;
    }
  };

  const wayFor = async (
    context: SessionContext,
    handle: TaskHandle
  ): Promise<SessionWay | undefined> => {
    if (brokerServers === undefined) return undefined;
    const host = context.sessionManager.getSessionId();
    const { way } = vars;
    if (way === undefined || way.sessionID !== host || way.hasLeft) {
      forgetWay(host);
      if (replaced?.sessionId === host) {
        closeTransport(replaced);
        replaced = undefined;
      }
      await ending;
      handle.check();
      await openRecords(context, host, handle, (opened) => {
        vars.way = openWay(context, host, opened, nativePath, brokerServers);
        return startOf(vars.way);
      });
    } else await startOf(way);
    handle.check();
    return vars.way;
  };

  const leaveWay = async (): Promise<void> => {
    if (vars.way === undefined) return;
    vars.way.held.end();
    await within(vars.way.leave(), WAY_LEAVES_WITHIN_MS, "the end of the session's mail").catch(
      (error: unknown) => {
        logger.warn("envoy: the session's mail had not stopped before the switch", {
          error: messageFor(error),
          sessionID: vars.sessionID,
        });
      }
    );
  };

  const closeWays = async (): Promise<void> => {
    if (replaced !== undefined) closeTransport(replaced);
    if (vars.way !== undefined) closeTransport(vars.way.transport);
    await ending;
  };

  return { openRecords, wayFor, forgetWay, leaveWay, closeWays };
}

type SessionWaysPart = ReturnType<typeof installSessionWays>;

const CONVERSATION_ENTRIES: ReadonlySet<unknown> = new Set([
  "message",
  "custom_message",
  "compaction",
]);

function isConversation(entry: unknown): boolean {
  return (
    typeof entry === "object" &&
    entry !== null &&
    "type" in entry &&
    CONVERSATION_ENTRIES.has(entry.type)
  );
}

function installReconcile(
  scope: EnvoyExtensionSetup &
    EnvoyClientPart &
    SessionRestorePart &
    DispatchSessionPart &
    InboundDialPart &
    DispatchReplyPart &
    UnwrittenFramesPart &
    DeliveryPart &
    AgentStreamPublishersPart &
    AgentStreamPart &
    RegistrationPart &
    SessionWaysPart &
    DispatchTitlePart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    publishedInterface,
    inbound,
    requireEnvoy,
    brokerServers,
    openRecords,
    wayFor,
    forgetWay,
    passDeadlineMs,
    continues,
    continuedBy,
    notifiedSessions,
    restoreLocalSessionState,
    bindDispatchSession,
    heldSessions,
    sessionBack,
    sendNotice,
    followed,
    pendingSubagentRemovals,
    releaseFollows,
    topicTurns,
    childTopicHeld,
    parentTopicHeld,
    registrationFollows,
    drainingFollows,
    askedFollowSince,
    followSaved,
    dropFollow,
    unfollow,
    ledger,
    isListUnread,
    saveRelayFollows,
    createRelay,
    tellUntold,
    subscribeRelay,
    closeRelay,
    pruneAgentStreams,
    forgetAgentStreamContext,
    watchAgentStream,
    sessionRole,
    sessionRoleSession,
    roleTopics,
    roleTopicFollows,
    endRoleFollows,
    sessionRoleRefusal,
    appendRoleClaimEntry,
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
  let cancelHeartbeat: (() => void) | undefined;
  let followReports: (() => void) | undefined;
  const stopHeartbeat = (): void => {
    cancelHeartbeat?.();
    cancelHeartbeat = undefined;
    followReports = undefined;
    vars.extraTick = undefined;
  };
  const ensureHeartbeat = (context: SessionContext): void => {
    if (vars.shuttingDown) return;
    if (followReports !== undefined) {
      followReports();
      return;
    }
    let stallNotified = false;
    let heldInOutage: string | undefined;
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
    };
    const tick = (fromRetry: boolean): void => {
      if (vars.shuttingDown) return;
      if (context.sessionManager.getSessionId() === "") return;
      writeHeartbeatTitle(context);
      const owesTelling = vars.way !== undefined && vars.way.unnamedStops.size > 0;
      const teller = nativeOf(vars) ?? (owesTelling ? vars.relay : undefined);
      if (teller !== undefined) tellUntold(teller);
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
      const settled = (decided: boolean) => {
        if (decided) heldInOutage = undefined;
        stallNotified = false;
        settleHeartbeat();
      };
      void reconcile(context, { heartbeat: true, heldInOutage })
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
              heldInOutage = registrationState.heldRole();
              noteStall(messageFor(error));
              return;
            }
            if (error instanceof RecordsUnavailableError) {
              throw error;
            }
            if (error instanceof RegistrationError) {
              heldInOutage = registrationState.heldRole();
              registrationReachedNothing = error.cause instanceof EnvoyUnreachedError;
            }
            throw error instanceof RegistrationError ? error.cause : error;
          }
        )
        .catch((error) => {
          if (vars.shuttingDown) return;
          if (!fromRetry) registrations.heartbeatFailed(registrationReachedNothing);
          const line = `envoy: registry heartbeat failed (${messageFor(error)}); ${registrations.retryingText("retrying at the next heartbeat")}`;
          if (error instanceof RecordsUnavailableError) {
            logger.info(line);
          } else {
            logger.warn(line);
          }
        })
        .finally(() => {
          healing = false;
        });
    };
    const heartbeatMs = requireEnvoy().settings.heartbeatMs;
    let reports:
      | {
          readonly session: string;
          readonly store: TaskReportStore | undefined;
          readonly unwatch: (() => void) | undefined;
        }
      | undefined;
    let cancelTick: (() => void) | undefined;
    let countsForReport: boolean | undefined;
    // The heartbeat keeps the registration fresh and owes nothing, so it runs on a plain timer that
    // Oh My Pi's pendingWork() does not count. While a saved task report of the session can be
    // replayed, its tick is owed: the registration recovers the role whose regain replays the
    // report, so it counts then.
    const schedule = (pending: boolean): void => {
      if (countsForReport === pending) return;
      const beat = (): void => {
        update();
        tick(false);
      };
      const stop = pending
        ? countedInterval(context, beat, heartbeatMs)
        : passiveInterval(beat, heartbeatMs, (error) =>
            logger.warn("envoy: the registry heartbeat failed", {
              sessionID: context.sessionManager.getSessionId(),
              error: messageFor(error),
            })
          );
      cancelTick?.();
      cancelTick = stop;
      countsForReport = pending;
    };
    const update = (): void => {
      const session = context.sessionManager.getSessionId();
      if (reports?.session !== session) {
        reports?.unwatch?.();
        let store: TaskReportStore | undefined;
        try {
          store = session === "" ? undefined : new TaskReportStore(process.env, session);
        } catch (error) {
          logger.warn("envoy: could not find the session's saved task reports", {
            sessionID: session,
            error: messageFor(error),
          });
        }
        reports = { session, store, unwatch: store?.onPendingChange(update) };
      }
      let pending: boolean;
      try {
        pending = reports.store?.hasReplayablePending() ?? false;
      } catch (error) {
        logger.warn("envoy: could not read pending task reports", {
          sessionID: session,
          error: messageFor(error),
        });
        pending = true;
      }
      schedule(pending);
    };
    update();
    cancelHeartbeat = () => {
      reports?.unwatch?.();
      cancelTick?.();
    };
    followReports = update;
    vars.extraTick = () => tick(true);
  };
  later.ensureHeartbeat = ensureHeartbeat;

  let openedOver: object | undefined;
  const nativeState = async (
    context: SessionContext,
    { sessionID, records }: NativeMail
  ): Promise<SavedFollows["state"]> => {
    const borrowed = borrowedFollows(context.sessionManager.getEntries(), sessionID);
    const view = await records.view();
    return ownFollows(savedFollows(view), borrowed).state ?? unlistedFollows(view, borrowed);
  };

  const listFollows = async (handle: TaskHandle, relay: Relay): Promise<void> => {
    const { unlisted } = relay;
    if (unlisted === undefined) return;
    handle.check();
    for (const topic of unlisted.topics) {
      followSaved(topic, relay.restored);
      roleTopicFollows.claimOwn(topic);
    }
    followed.ask(unlisted.asked ?? []);
    await new FollowSaves().settle(saveRelayFollows(unlisted.unfollowed));
    handle.check();
    relay.unlisted = undefined;
    relay.untoldFollows = unlisted.topics;
  };

  const recoverRegisteredInterests = async (
    handle: TaskHandle,
    context: SessionContext,
    native: NativeMail | undefined
  ): Promise<boolean> => {
    let judged = topicTurns.newest();
    const registry = await handle.readInterest(vars.sessionID);
    const controllerRetires = publishedInterface?.roleClaim.controllerProcess === true;
    const { topics: registered, shortKeys } = registrySubscriptionTopics(
      registry.known ? registry.row?.topics : undefined
    );
    if (registry.known) {
      handle.check();
      vars.shortRegistry =
        shortKeys === undefined ? undefined : { sessionID: vars.sessionID, keys: shortKeys };
    }
    const savedNow = async () =>
      native === undefined ? ledger?.state() : await nativeState(context, native);
    const state = await savedNow();
    const remembered = rememberedTopics(state?.topics).map(normalizeSubscriptionTopic);
    const own = new Set(remembered);
    const isLeft = (topic: string): boolean =>
      topicTurns.isLeftSince(topic, judged) ||
      (!own.has(topic) && parentTopicHeld(topic, pendingSubagentRemovals));
    const agentSubject = legacyAgentSubject(vars.sessionID);
    const fate = (topic: string): "lane" | "role" | "gone" | "follow" => {
      if (topic === agentSubject || topic.startsWith(ROLE_TOPIC_PREFIX)) return "lane";
      if (own.has(topic)) return "follow";
      if (roleTopics.names(topic)) return "role";
      if (isLeft(topic)) return "gone";
      if (state?.unfollowed?.includes(topic)) return "gone";
      const base = pullRequestFollowBase(topic);
      if (state?.rowTaken && (base === undefined || !followed.blockedPullRequestBases.has(base)))
        return isInboxOrRoleTopic(topic) ? "lane" : "gone";
      const isRetired =
        controllerRetires &&
        (topic.startsWith(GITHUB_TOPIC_PREFIX) || controllerSlackMention(topic));
      return isRetired ? "gone" : "follow";
    };
    const fates = new Map(
      [...new Set([...registered, ...remembered])].map((topic) => [topic, fate(topic)] as const)
    );
    const isFollowed = (topic: string): boolean =>
      parentTopicHeld(topic, own) ||
      parentTopicHeld(topic) ||
      childTopicHeld(topic) ||
      topicTurns.isAwaited(topic);
    const gone = registered.filter((topic) => fates.get(topic) === "gone" && !isFollowed(topic));
    const released = releasedOnResume(
      [
        ...registered.filter((topic) => !gone.includes(topic)),
        ...(shortKeys === undefined ? [] : expandSubscriptionTopics([...shortKeys.keys()])),
        ...(registry.known ? (state?.unfollowed ?? []) : []),
      ],
      state,
      registrationFollows()
    ).filter((topic) => !isFollowed(topic));
    const pendingShortKeys = registry.known ? (state?.unreleasedShortKeys ?? []) : [];
    const topics = [...new Set([...expandSubscriptionTopics(gone), ...released])];
    if (topics.length > 0 || pendingShortKeys.length > 0) {
      const id = vars.sessionID;
      const exactShortKeys = shortKeysForRetry(pendingShortKeys, shortKeys);
      const settled = async (left: readonly string[]): Promise<void> => {
        handle.check();
        await new FollowSaves().settle(ledger?.released(left, pendingShortKeys));
      };
      topicTurns.expectLateCall(id, topics);
      topicTurns.removeUnawaited(topics);
      judged = topicTurns.newest();
      await inTopicTurns(
        [...topics, ...exactShortKeys.map(normalizeSubscriptionTopic)],
        async () => {
          handle.check();
          const { went } = await releaseFollows(id, {
            topics,
            shortKeys: exactShortKeys,
            isFollowed,
            cleared: settled,
            warnings: {
              failed:
                "envoy: could not take out the topics this session does not follow; the next resume takes them out",
              what: "the topics this session does not follow",
            },
          });
          if (went.length === 0 && exactShortKeys.length === 0 && pendingShortKeys.length > 0) {
            await settled([]);
          }
        },
        later.sharedInterestTurns
      );
    }
    handle.check();
    const restored =
      native === undefined ? vars.relay?.restored : savedFollows(await native.records.view());
    const still = await savedNow();
    handle.check();
    const stillOwn = new Set(rememberedTopics(still?.topics).map(normalizeSubscriptionTopic));
    const notRememberedAsOwn = new Set(still?.unfollowed);
    for (const base of still?.blockedPullRequestBases ??
      restored?.state?.blockedPullRequestBases ??
      [])
      followed.blockedPullRequestBases.add(base);
    for (const [topic, decided] of fates) {
      if (decided !== "follow" || released.includes(topic)) continue;
      const isGone = own.has(topic) || notRememberedAsOwn.has(topic) || isLeft(topic);
      if (isGone && !stillOwn.has(topic)) continue;
      if (childTopicHeld(topic) && !parentTopicHeld(topic, stillOwn) && !parentTopicHeld(topic))
        continue;
      if (followed.blockedPullRequestBases.has(topic)) continue;
      const base = pullRequestFollowBase(topic);
      if (base !== undefined && !followed.blockedPullRequestBases.has(base)) {
        if (!followed.has(base)) followSaved(base, restored);
        roleTopicFollows.claimOwn(base);
      }
      if (!followed.has(topic)) followSaved(topic, restored);
      roleTopicFollows.claimOwn(topic);
    }
    followed.ask(still?.asked ?? []);
    const branch = vars.activeSessionContext?.sessionManager.getBranch?.() ?? [];
    const saved = vars.relay?.delivery.snapshot();
    const record = transcriptRoleRecord(branch);
    const former =
      record?.session_id === undefined || continuedBy(vars.sessionID).includes(record.session_id)
        ? (record?.role ?? undefined)
        : undefined;
    if (
      former !== undefined &&
      !expandSubscriptionTopics(roleTopics.topicsFor(former)).some(
        (topic) => saved?.ended?.[topic] !== undefined
      )
    ) {
      roleTopicFollows.open(launchSpelling(former), vars.sessionID);
    }
    const claimedAt = Date.parse(stringField(branch.findLast(isRoleClaimEntry), "timestamp") ?? "");
    for (const [topic, since] of Object.entries(saved?.follows ?? {})) {
      if (!roleTopics.names(topic) || followed.has(topic) || drainingFollows.has(topic)) continue;
      if (released.includes(topic) || notRememberedAsOwn.has(topic)) continue;
      vars.relay?.delivery.endFollowsAt([topic], claimedAt >= since ? claimedAt : Date.now());
      drainingFollows.add(topic);
    }
    vars.relay?.delivery.adoptFollows(
      expandSubscriptionTopics([...fates.keys()]).filter((topic) => followed.has(topic))
    );
    const wanted = await desiredRole(
      handle,
      vars.sessionID,
      branch,
      registry.known ? (registry.row ?? false) : false
    );
    if (typeof wanted === "string" && roleTopicFollows.role()?.role !== wanted) {
      const holder = await handle.readRoleHolder(wanted);
      handle.check();
      if (holder.known && (holder.holder === undefined || holder.holder === vars.sessionID)) {
        const dropped = roleTopicFollows.open(wanted, vars.sessionID);
        if (dropped.length > 0)
          await dropRoleSubjects(handle, vars.sessionID, endRoleFollows(dropped));
      }
    }
    roleRowCheck = vars.sessionID;
    const isLeftMeanwhile = registered.some(
      (topic) =>
        topicTurns.isLeftSince(topic, judged) && !topics.includes(topic) && !isFollowed(topic)
    );
    return registry.known && !isLeftMeanwhile;
  };
  let roleRowCheck = "";

  const dropRoleSubjects = async (
    handle: TaskHandle,
    host: string,
    subjects: readonly string[]
  ): Promise<void> => {
    for (const subject of subjects) dropFollow(subject);
    topicTurns.removeUnawaited(subjects);
    await inTopicTurns(
      subjects,
      async () => {
        handle.check();
        await releaseFollows(host, {
          topics: subjects,
          warnings: {
            failed:
              "envoy: could not unregister the role topics of a role this session does not hold",
            what: "the role topics of a role this session does not hold",
          },
        });
      },
      later.sharedInterestTurns
    );
  };

  const settleRoleTopics = async (
    handle: TaskHandle,
    host: string,
    wanted: string | undefined
  ): Promise<void> => {
    const row = roleRowCheck === host ? await handle.readInterest(host) : undefined;
    handle.check();
    const opened = roleTopicFollows.role();
    const unregister = new Set<string>();
    if (
      opened !== undefined &&
      registrationState.heldRole() === undefined &&
      (opened.sessionID !== host || opened.role !== wanted)
    ) {
      const holder =
        opened.sessionID === host ? await handle.readRoleHolder(opened.role) : undefined;
      handle.check();
      const ended =
        opened.sessionID !== host ||
        registrationState.refusalFor(host) === opened.role ||
        (holder?.known === true && holder.holder !== undefined && holder.holder !== host);
      if (ended) {
        const closed = roleTopicFollows.close();
        const left = opened.sessionID === host ? endRoleFollows(closed) : closed;
        for (const subject of left) unregister.add(subject);
      }
    }
    if (row?.known === true) {
      roleRowCheck = "";
      for (const topic of row.row?.topics ?? []) {
        if (roleTopics.names(topic) && !followed.has(topic) && !drainingFollows.has(topic)) {
          unregister.add(topic);
        }
      }
    }
    await dropRoleSubjects(handle, host, [...unregister]);
    if (roleTopicFollows.owed()) {
      await registerAgain(handle, host, "the subjects the session follows");
    }
  };

  const transcriptRoleRecord = (branch: readonly unknown[]): RoleClaimEntry["data"] | undefined =>
    branch.findLast(isRoleClaimEntry)?.data;
  later.transcriptRoleRecord = transcriptRoleRecord;

  const launchSpelling = (role: string): string => {
    if (sessionRole === undefined || listenerRoleKey(role) !== listenerRoleKey(sessionRole)) {
      return role;
    }
    const held = registrationState.heldRole();
    return held !== undefined && listenerRoleKey(held) === listenerRoleKey(sessionRole)
      ? held
      : sessionRole;
  };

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
    return launchSpelling(sessionRole);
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
    return (
      launchRoleOver(id, record) ?? (record.role === null ? null : launchSpelling(record.role))
    );
  };

  const ROLE_READ_FAILED = Symbol("the role read failed");

  const desiredRole = async (
    handle: TaskHandle,
    id: string,
    branch: readonly unknown[],
    rows: boolean | Interest | undefined
  ): Promise<string | undefined | typeof ROLE_READ_FAILED> => {
    const want = (role: string) =>
      registrationState.refusalFor(id) === role || sessionRoleRefusal(id, role) !== undefined
        ? undefined
        : role;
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
      return launchSpelling(sessionRole);
    }
    if (heldHere !== undefined) return want(heldHere);
    const left = openNote(id, branch, false)?.left ?? [];
    const leftKeys = new Set(left.map(({ role }) => listenerRoleKey(role)));
    const laneRole = (row: Interest | undefined): string | undefined =>
      row?.topics
        .filter((topic) => topic.startsWith(ROLE_TOPIC_PREFIX))
        .map((topic) => topic.slice(ROLE_TOPIC_PREFIX.length))
        .find((role) => !leftKeys.has(listenerRoleKey(role)));
    if (rows !== true) {
      const lane = laneRole(rows === false ? undefined : rows);
      return lane === undefined ? undefined : want(lane);
    }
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
      if (vars.way?.sessionID === from) vars.way.isReplaced = kind === "new";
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

  const openedSessions = new Set<string>();

  interface PassCause {
    readonly heartbeat?: boolean;
    readonly heldInOutage?: string;
    readonly registeredSince?: number;
  }

  const reconcile = (context: SessionContext, cause: PassCause = {}): Promise<boolean> =>
    registrationState.passes
      .run((handle) => reconcileNow(context, cause, handle))
      .then((decided) => decided ?? false);

  later.pathMoved = async (context) => {
    await reconcile(context, { heartbeat: true });
  };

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
      unfollow(legacyAgentSubject(other));
      leftSessions.add(other);
    }
    if (vars.relay !== undefined && vars.relay.sessionID !== host) closeRelay();
    leaveAgentStream({
      vars,
      pruneAgentStreams,
      forgetAgentStreamContext,
      host,
    });
    if (host === "") {
      forgetWay(host);
      handle.markEstablished(host);
      ensureHeartbeat(context);
      return true;
    }
    const way = brokerServers === undefined ? undefined : await wayFor(context, handle);
    const native = nativeOf(vars);
    const path = native ?? way?.relay;
    if (way !== undefined && path === undefined) {
      sessionBack(host);
      ensureHeartbeat(context);
      return false;
    }
    if (inbound && ledger !== undefined && native === undefined && vars.relay?.sessionID !== host) {
      closeRelay();
      const beginRelay = ({ records, view }: Omit<OpenedRecords, "startsFirst">): void => {
        handle.check();
        vars.relay = createRelay(host, records, view, ledger);
        followAskedTopics(vars.relay, context);
        void records.confirmLateRows().catch(() => undefined);
        tellUntold(vars.relay);
        vars.relay.removals.start();
      };
      if (way === undefined) await openRecords(context, host, handle, beginRelay);
      else beginRelay({ records: relayLease(way.records), view: await way.records.view() });
    }
    sessionBack(host);
    let inboundFailure: unknown;
    const visit = registrations.visit();
    const opening =
      inbound && (registrationState.inboundOpenVisit() !== visit || openedOver !== path);
    const readsList = opening || (inbound && native === undefined && isListUnread());
    if (
      readsList ||
      (inbound &&
        ((vars.relay?.sessionID === host && vars.relay.subscription === undefined) ||
          (native === undefined && agentStreamControlClosed({ vars, host }))))
    ) {
      try {
        if (opening) {
          handle.markAgentSessionOpen(host);
          if (native === undefined) {
            const connected = await handle.connect();
            await connected.follow(followBoundMs(passDeadlineMs()));
          }
          await handle.subscribe(legacyAgentSubject(host));
        }
        if (vars.relay?.sessionID === host) await subscribeRelay(vars.relay, handle.connect);
        await watchAgentStream(host, handle.connect);
        if (readsList) {
          let isRowRead = true;
          const isReopened = native === undefined && openedSessions.has(host);
          openedSessions.add(host);
          if (isReopened || (context.sessionManager.getBranch?.() ?? []).length > 0) {
            if (native === undefined && vars.relay !== undefined)
              await listFollows(handle, vars.relay);
            isRowRead = await recoverRegisteredInterests(handle, context, native);
          }
          handle.markInboundOpen(visit);
          openedOver = path;
          if (isRowRead && native === undefined) {
            vars.listReadFor = visit;
            void ledger?.rowTaken();
          }
        }
      } catch (error) {
        inboundFailure = error;
      }
    }
    handle.check();
    if (registrationState.inboundOpenVisit() === visit) vars.relay?.followsBack.resolve();
    const failureText =
      inboundFailure === undefined ? undefined : natsFailureReason(inboundFailure);
    vars.passFailure =
      failureText === undefined
        ? undefined
        : { sessionID: host, text: failureText, error: inboundFailure };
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
    if (registration !== undefined && stepWasRefused(registration.error)) throw registration.error;
    handle.check();
    if (vars.shuttingDown) return false;
    if (registration === undefined) handle.markEstablished(host);
    ensureHeartbeat(context);

    const moved = await registrationState.roleMoves.run((move) =>
      settleRole(context, host, cause, registration === undefined, move)
    );
    const decided = moved?.decided ?? false;
    handle.check();
    await settleRoleTopics(
      handle,
      host,
      moved?.decided === true ? moved.role : roleTopicFollows.role()?.role
    );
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
      throw new InboundError(failureText, decided, { cause: inboundFailure });
    }
    return decided;
  };

  let unsettledPredecessor:
    | {
        readonly host: string;
        readonly role: string;
        readonly previous: string;
      }
    | undefined;
  const registerRoleTopics = async (handle: TaskHandle, host: string): Promise<void> => {
    if (roleTopicFollows.owed()) await registerAgain(handle, host, "the held role's topics");
  };
  const registerAgain = async (handle: TaskHandle, host: string, what: string): Promise<void> => {
    try {
      await registrations.register({
        send: (sent) => sendRegistration(handle.register, sent),
        fence: handle.check,
      });
    } catch (error) {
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

  let restoredRole: string | undefined;

  const appendRoleNote = (
    { asked, left }: Pick<RoleAsked, "asked" | "left">,
    asker: { readonly sessionID: string; readonly askedBy: string }
  ): void => {
    const entry: RoleAsked = {
      asked,
      left,
      session_id: asker.sessionID,
      client_instance_id: asker.askedBy,
    };
    pi.appendEntry(ROLE_ASKED_ENTRY, entry);
  };

  const openNote = (
    host: string,
    branch: readonly unknown[],
    holdsRole: boolean
  ): OpenRoleNote | undefined =>
    openRoleNote(branch, {
      lineage: continuedBy(host),
      clientInstanceID: registrationState.clientInstanceID,
      holdsRole,
    });

  const holdsOwnRole = (): boolean => {
    const held = registrationState.heldRole();
    return held !== undefined && held !== restoredRole;
  };

  const branchOf = (context: SessionContext | undefined): readonly unknown[] =>
    context?.sessionManager.getBranch?.() ?? [];

  const branchOrWholeJournal = (context: SessionContext | undefined): readonly unknown[] => {
    try {
      return branchOf(context);
    } catch {
      return context?.sessionManager.getEntries() ?? [];
    }
  };

  const followAskedTopics = (relay: Relay, context: SessionContext): void => {
    const asked = openNote(relay.sessionID, branchOrWholeJournal(context), false)?.asked;
    if (asked === undefined) return;
    const topics = expandSubscriptionTopics(roleTopics.topicsFor(asked.role));
    relay.delivery.resumeFollows(topics);
    relay.delivery.adoptFollows(topics, asked.since);
    for (const topic of topics) drainingFollows.add(topic);
  };

  const endAskedFollows = (): void => {
    endRoleFollows([...drainingFollows].filter((topic) => askedFollowSince(topic) !== undefined));
  };

  const closeRoleNote = (host: string, ended: EndedRoleNote, owed: readonly LeftRole[]): void => {
    if (vars.shuttingDown || !later.sessionOpen(host)) return;
    const saved = lastRoleNote(branchOrWholeJournal(vars.activeSessionContext));
    const { asked, left } = roleNoteAfterEnd(saved, ended, owed);
    if (saved !== undefined && asked !== null) {
      appendRoleNote(
        { asked, left },
        { sessionID: saved.session_id, askedBy: saved.client_instance_id }
      );
      return;
    }
    restoredRole = undefined;
    endAskedFollows();
    appendRoleNote(
      { asked, left },
      { sessionID: host, askedBy: registrationState.clientInstanceID }
    );
  };

  const followRoleTopics = async (
    handle: TaskHandle,
    host: string,
    since: number
  ): Promise<void> => {
    vars.relay?.delivery.adoptFollows(roleTopicFollows.subjects(), since);
    await registerRoleTopics(handle, host);
  };

  const roleToLeave = (
    host: string,
    branch: readonly unknown[],
    role: string
  ): LeftRole | undefined => {
    const held = registrationState.heldRole();
    const left = held ?? recordedRole(host, branch) ?? undefined;
    if (left === undefined || listenerRoleKey(left) === listenerRoleKey(role)) return undefined;
    if (held === undefined) {
      return registrationState.refusalFor(host) === left
        ? undefined
        : { role: left, session_id: host };
    }
    return {
      role: left,
      session_id: registrationState.holdSessionID() || host,
      left_by: registrationState.clientInstanceID,
    };
  };

  const giveBackLeft = async (
    handle: TaskHandle,
    context: SessionContext | undefined,
    left: readonly LeftRole[],
    wanted: string | undefined
  ): Promise<readonly LeftRole[]> => {
    const own = registrationState.clientInstanceID;
    const claims = branchOrWholeJournal(context).filter(isRoleClaimEntry);
    const owed: LeftRole[] = [];
    for (const item of left) {
      const key = listenerRoleKey(item.role);
      if (wanted !== undefined && listenerRoleKey(wanted) === key) continue;
      const { until } = item;
      const mayLand = until !== undefined && Date.now() < until;
      const claimedBy =
        item.left_by === own || until !== undefined
          ? item.left_by
          : claims.findLast(
              ({ data }) =>
                data.role !== null &&
                listenerRoleKey(data.role) === key &&
                data.session_id === item.session_id
            )?.data.client_instance_id;
      const given = await handle.giveBackLeft({
        role: item.role,
        sessionID: item.session_id,
        leftBy: claimedBy === own || claimedBy === item.left_by ? claimedBy : undefined,
        unanswered: until !== undefined,
      });
      if (!given || mayLand) owed.push(item);
    }
    return owed;
  };

  const claimNotedRole = async (
    handle: TaskHandle,
    host: string,
    role: string,
    options?: Parameters<TaskHandle["claimRole"]>[1]
  ): Promise<{ readonly released: string | undefined; readonly warnings: readonly string[] }> => {
    handle.check();
    const context = vars.activeSessionContext;
    const branch = branchOrWholeJournal(context);
    const since = Date.now();
    const leaves = roleToLeave(host, branch, role);
    const left = rolesLeftBefore(role, leaves, openNote(host, branch, holdsOwnRole()));
    let owed = left;
    appendRoleNote(
      { asked: { role, since, ...(leaves === undefined ? {} : { leaves }) }, left: [...left] },
      { sessionID: host, askedBy: registrationState.clientInstanceID }
    );
    try {
      if (context !== undefined) {
        await confirmSessionSave(context.sessionManager).catch((error: unknown) => {
          throw new Error(
            `role ${role} was not asked for: the session file did not save the request first: ${messageFor(error)}`,
            { cause: error }
          );
        });
      }
      const claimed = await handle.claimRole(role, options).catch((error: unknown) => {
        if (roleClaimMayLand(error) || taskWasAbandoned(error)) {
          owed = [
            ...left.filter((each) => listenerRoleKey(each.role) !== listenerRoleKey(role)),
            {
              role,
              session_id: host,
              left_by: registrationState.clientInstanceID,
              until: Date.now() + LATE_ROLE_CLAIM_MS,
            },
          ];
        }
        throw error;
      });
      if (leaves !== undefined) owed = [...left, leaves];
      await followRoleTopics(handle, host, since);
      owed = await giveBackLeft(handle, context, owed, role);
      return { released: leaves?.role, warnings: claimed.claimed ? claimed.warnings : [] };
    } finally {
      closeRoleNote(host, { asked: { role, since }, left }, owed);
    }
  };

  const claimForLegion = async (
    handle: TaskHandle,
    host: string,
    role: string,
    options: Parameters<TaskHandle["claimRole"]>[1]
  ): Promise<void> => {
    const branch = branchOrWholeJournal(vars.activeSessionContext);
    const mayLeaveRole =
      roleToLeave(host, branch, role) !== undefined ||
      openNote(host, branch, holdsOwnRole()) !== undefined;
    if (mayLeaveRole) {
      await claimNotedRole(handle, host, role, options);
      return;
    }
    await handle.claimRole(role, options);
    await registerRoleTopics(handle, host);
  };

  const recordsRole = (context: SessionContext, host: string, role: string): boolean => {
    const record = transcriptRoleRecord(branchOf(context));
    return (
      record !== undefined &&
      record.role !== null &&
      record.session_id === host &&
      listenerRoleKey(record.role) === listenerRoleKey(role)
    );
  };

  const claimAskedRole = async (
    handle: TaskHandle,
    context: SessionContext,
    host: string,
    asked: AskedRole,
    left: readonly LeftRole[]
  ): Promise<SettledRole | undefined> => {
    const { role, since, leaves, sessionID, askedBy } = asked;
    const tellRefused = (why: string): void => {
      sendNotice(
        `This session asked for the role ${role} just before Envoy's plugin stopped, and does not have it: ${why}.`
      );
    };
    const endRefused = (owed: readonly LeftRole[]): void => {
      closeRoleNote(host, { asked, left }, owed);
      if (leaves !== undefined && !recordsRole(context, host, leaves.role)) {
        appendRoleClaimEntry({
          role: leaves.role,
          sessionID: host,
          clientInstanceID: leaves.left_by ?? askedBy,
        });
      }
    };
    if (sessionRoleRefusal(host, role) !== undefined) {
      const isOwed = left.some((each) => listenerRoleKey(each.role) === listenerRoleKey(role));
      tellRefused(`the launch gives it to ${sessionRoleSession ?? "no session"}`);
      endRefused(isOwed ? left : [...left, { role, session_id: sessionID }]);
      return undefined;
    }
    const held = registrationState.heldRole();
    let isHeld = held !== undefined && listenerRoleKey(held) === listenerRoleKey(role);
    if (!isHeld) {
      let claimed: RoleClaimOutcome;
      try {
        claimed = await handle.claimRole(role, {
          soft: true,
          keepsHeldRole: true,
          previousSessionID: sessionID,
        });
      } catch (error) {
        handle.check();
        logger.warn(
          "envoy: the role this session asked for before a restart could not be claimed; the next pass asks again",
          { role, sessionID: host, error: messageFor(error) }
        );
        return undefined;
      }
      isHeld = claimed.claimed;
      if (!claimed.claimed && claimed.holder !== host) {
        if (nativeOf(vars) === undefined) tellRefused(`${claimed.holder} holds it`);
        endRefused(left);
        return undefined;
      }
    }
    if (isHeld) {
      await followRoleTopics(handle, host, since);
    } else {
      await handle.handBackHeldRole(false);
      handle.check();
      if (!recordsRole(context, host, role)) {
        appendRoleClaimEntry({ role, sessionID: host, clientInstanceID: askedBy });
      }
    }
    await handle.settleEndedHolds(role);
    const leaving = leaves === undefined ? left : [...left, leaves];
    const owed = await giveBackLeft(handle, context, leaving, role);
    handle.check();
    if (leaves !== undefined) {
      const text = heldRoleText(role, leaves.role);
      const native = nativeOf(vars);
      if (native === undefined) sendNotice(text);
      else native.registry.tellGrant(role, text);
    }
    if (isHeld) {
      closeRoleNote(host, { asked, left }, owed);
      handle.markRoleSettled(host);
    } else if (leaves !== undefined || owed.length < left.length) {
      appendRoleNote({ asked: { role, since }, left: [...owed] }, { sessionID, askedBy });
    }
    return { decided: true, role };
  };

  interface SettledRole {
    readonly decided: boolean;
    readonly role: string | undefined;
  }

  const isLaunchRole = (host: string, role: string): boolean =>
    sessionRole !== undefined &&
    listenerRoleKey(role) === listenerRoleKey(sessionRole) &&
    host === sessionRoleSession;

  const settleRole = async (
    context: SessionContext,
    host: string,
    cause: PassCause,
    registered: boolean,
    handle: TaskHandle
  ): Promise<SettledRole> => {
    handle.actFor(host);
    const note = openNote(host, branchOf(context), holdsOwnRole());
    const asked = note?.asked;
    const asksFirst = asked !== undefined && !isLaunchRole(host, asked.role);
    const claimAsked = async (): Promise<SettledRole | undefined> =>
      note === undefined || asked === undefined || !registered || !inbound || vars.shuttingDown
        ? undefined
        : await claimAskedRole(handle, context, host, asked, note.left);
    let settled: SettledRole;
    try {
      const first = asksFirst ? await claimAsked() : undefined;
      settled = first ?? (await settleRecordedRole(context, host, cause, registered, handle));
      if (!asksFirst) settled = (await claimAsked()) ?? settled;
    } finally {
      if (later.sessionOpen(host)) {
        const isOpen =
          note !== undefined &&
          lastRoleNote(branchOrWholeJournal(context))?.client_instance_id !==
            registrationState.clientInstanceID;
        restoredRole = isOpen ? registrationState.heldRole() : undefined;
      }
    }
    if (asked !== undefined) return settled;
    endAskedFollows();
    if (note === undefined || !registered || !inbound || vars.shuttingDown) return settled;
    const owed = await giveBackLeft(handle, context, note.left, settled.role);
    handle.check();
    if (owed.length < note.left.length) closeRoleNote(host, note, owed);
    return settled;
  };

  const settleRecordedRole = async (
    context: SessionContext,
    host: string,
    cause: PassCause,
    registered: boolean,
    handle: TaskHandle
  ): Promise<SettledRole> => {
    const branch = context.sessionManager.getBranch?.() ?? [];
    const settled = registrationState.roleSettledSession();
    const readRows = settled !== host && (branch.length > 0 || settled !== "");
    const read = await desiredRole(handle, host, branch, readRows);
    const roleUnknown = read === ROLE_READ_FAILED;
    const desired = roleUnknown ? undefined : read;
    const unheard = vars.lastHeard !== host;
    const held = registrationState.heldRole();
    if (held !== undefined && held !== desired) {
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
    const launched = isLaunchRole(host, desired);
    if (
      !launched &&
      !registrationState.holdIsUnconfirmed() &&
      registrationState.heldRole() === desired &&
      registrationState.holdSessionID() === host
    ) {
      handle.markRoleSettled(host);
      if (cause.heartbeat !== true) return { decided: true, role: desired };
      const checked = await handle.reassertRole(desired, cause.heldInOutage === desired);
      const { regain, lostTo } = checked;
      if (vars.shuttingDown) return { decided: false, role: desired };
      if (lostTo !== undefined && nativeOf(vars) === undefined)
        sendNotice(lostRoleText(desired, lostTo));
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
      return { decided: checked.decided, role: desired };
    }
    if (!inbound) {
      handle.markRoleSettled(host);
      return { decided: true, role: desired };
    }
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
      roleSettled = claimed.claimed || registrationState.refusalFor(host) === desired;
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
    return { decided: true, role: desired };
  };

  return {
    recordedRole,
    noteMove,
    reconcile,
    reconcileNow,
    claimForLegion,
    claimNotedRole,
    stopHeartbeat,
  };
}

type ReconcilePart = ReturnType<typeof installReconcile>;

function installRoleClaimBridge(
  scope: EnvoyExtensionSetup &
    MarkLegionManagedPart &
    InboundDialPart &
    DeliveryPart &
    HostSessionPart &
    RoleClaimErrorsPart &
    BridgeStopGuardPart &
    RegistrationPart &
    ReconcilePart,
  vars: EnvoyExtensionState
) {
  const {
    logger,
    program,
    markLegionManagedSession,
    noteLegionRole,
    requireInbound,
    followed,
    followNew,
    dropFollow,
    sessionOpen,
    sessionLeftDuringClaim,
    refuseClaimWhileStopping,
    refuseBridgeWhileStopping,
    requireSessionRoleFor,
    registrationState,
    registerSession,
    reconcile,
    claimForLegion,
  } = scope;
  const establishForBridge = (context: SessionContext): Promise<void> =>
    reconcile(context).then(
      () => undefined,
      (error: unknown) => {
        if (!(error instanceof InboundError)) throw error;
      }
    );

  const claimNow: LegionRoleClaim = async (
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
    if (program === undefined) requireInbound();
    requireSessionRoleFor(targetSessionID, role);
    noteLegionRole(targetSessionID, role);
    if (registrationState.establishedFor() !== targetSessionID) {
      await establishForBridge(context);
    }
    refuseClaimWhileStopping(role);
    await registerSession().catch((error: unknown) => {
      if (sessionOpen(targetSessionID)) throw error;
      throw sessionLeftDuringClaim(targetSessionID, role, false);
    });
    let claimAdopted = false;
    const claimed = await registrationState.roleMoves.run(
      async (handle) => {
        handle.actFor(targetSessionID);
        await claimForLegion(handle, targetSessionID, role, {
          previousSessionID: replaces,
          ...(retryState ? { retryUnansweredConditionally: true, retryState } : {}),
        });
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

  const claim: LegionRoleClaim = (targetSessionID, role, ...rest) =>
    claimNow(targetSessionID, role, ...rest).catch((error: unknown) => {
      if (sessionOpen(targetSessionID)) refuseClaimWhileStopping(role);
      throw error;
    });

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
    if (program === undefined) requireInbound();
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
      whileHolding,
      (subject) => followed.has(subject)
    );
    const endsBefore = registrationState.roleEndCount();
    const followedHere = followNew(topic);
    try {
      if (program === undefined) await registerSession();
      else {
        const fault = await subscribeNoticeBeside(program, topic);
        if (fault !== undefined) {
          logger.warn("envoy: a notice topic waits for its registration", { topic, error: fault });
        }
      }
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
    turns = subscriptionTurns,
    saves = new FollowSaves()
  ): Promise<T> => {
    topics = [...new Set(topics.map((topic) => legacyTwin(topic) ?? topic))];
    const before = topics.flatMap((topic) => {
      const turn = turns.get(topic);
      return turn === undefined ? [] : [turn];
    });
    const subscribing =
      before.length === 0 ? subscribe() : saves.untilTurn(Promise.all(before)).then(subscribe);
    const ended = Promise.allSettled([...before, subscribing]);
    for (const topic of topics) recordLatest(turns, topic, ended);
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
    refusedFollows,
    within,
    continuedBy,
    openTargets,
    subagentTargets,
    directSubagents,
    attachedSubagents,
    subagentMail,
    pendingSubagentRemovals,
    releaseFollows,
    topicTurns,
    childTopicHeld,
    endedOfSubagent,
    parentTopicHeld,
    drainingFollows,
    noteInbox,
    ledger,
    ledgerOpen,
    ledgerFollowedChanged,
    sessionOpen,
    registrations,
    registerSession,
    sharedInterestTurns,
    inTopicTurns,
    endFollowsAsTool,
  } = scope;
  const isSubagent = subagentSessionCheck();

  const releaseDirectSubagent = async (
    parentID: string,
    topic: string,
    route: DirectSubagent,
    saves?: FollowSaves
  ) => {
    if (directSubagents.get(topic) !== route || !sessionOpen(parentID) || vars.shuttingDown) return;
    if (subagentMail.endsWithMail(topic)) return;
    directSubagents.delete(topic);
    pendingSubagentRemovals.add(topic);
    await releaseSubagentInterests(parentID, [topic], saves);
  };

  const releaseOnceOpen = async (parentID: string, topic: string, route: DirectSubagent) => {
    if (!scope.admission.closed) return await releaseDirectSubagent(parentID, topic, route);
    const ended = route.target;
    void scope.admission.wait().then(() => {
      if (route.target === ended) releaseInTurn(parentID, topic, route);
    });
  };

  const releaseInTurn = (parentID: string, topic: string, route: DirectSubagent): void => {
    void inTopicTurns(
      [topic],
      () => releaseOnceOpen(parentID, topic, route),
      sharedInterestTurns
    ).catch((error: unknown) =>
      logger.warn("envoy: could not release a removed subagent's reply address", {
        error: messageFor(error),
      })
    );
  };
  later.releaseEndedSubagent = (topic) => {
    const route = directSubagents.get(topic);
    if (route !== undefined) releaseInTurn(vars.sessionID, topic, route);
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
        releaseInTurn(parentID, topic, child);
      }
    });
  };
  later.nameDirectSubagent = (route) => {
    if (route.agentID !== undefined) return;
    const ref = subagentRef(route.childID);
    if (ref === undefined) return;
    route.agentID = ref.id;
    route.sessionFile = ref.sessionFile;
    watchDirectSubagents(vars.sessionID);
  };

  const directAddressError = "Envoy could not register the task subagent's direct reply address";

  const makeSubagentTopicRelay = (parentID: string): SubagentTopicRelay => ({
    subagentEvent: (channel, data) => later.agentStreamWork.heard(channel, data),
    directAddress: async (target, childID, saves = new FollowSaves()) => {
      const parentID = vars.sessionID;
      const parentOpen = () => !vars.shuttingDown && parentID !== "" && sessionOpen(parentID);
      if (!parentOpen()) return undefined;
      if (!target.open()) throw new Error(directAddressError);
      const native = nativeOf(vars);
      if (native === undefined) {
        if (vars.relay?.subagentDirect === false) return parentID;
        if (vars.relay?.subscription === undefined && !vars.listenerAdvertisedSubagentDirect)
          return parentID;
        if (!vars.relay?.subagentDirect) throw new Error(directAddressError);
      } else {
        await within(native.session.ready, FIRST_LIST_WITHIN_MS, "Envoy's first answer").catch(
          (error: unknown) => {
            throw new Error(directAddressError, { cause: error });
          }
        );
      }
      if (!parentOpen() || !target.open() || !ledgerOpen()) throw new Error(directAddressError);
      const address = taskSubagentAddress(parentID, childID);
      if (address === undefined) throw new Error(directAddressError);
      const topic = legacyAgentSubject(address);
      const existing = directSubagents.get(topic);
      if (existing !== undefined && !subagentMail.ended(topic)) {
        return existing.opening ?? address;
      }
      const child: DirectSubagent = {
        target,
        childID,
        agentID: undefined,
        sessionFile: undefined,
        opening: undefined,
      };
      later.nameDirectSubagent(child);
      subagentMail.back(topic, child.agentID ?? address);
      directSubagents.set(topic, child);
      child.opening = inTopicTurns(
        [topic],
        async () => {
          try {
            await saves.settle(ledgerFollowedChanged());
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
          await releaseDirectSubagent(parentID, topic, child, saves).catch((error: unknown) =>
            logger.warn("envoy: could not release the task subagent's reply address", {
              error: messageFor(error),
            })
          );
          throw new Error(directAddressError);
        },
        sharedInterestTurns,
        saves
      ).finally(() => {
        child.opening = undefined;
      });
      return child.opening;
    },
    attachDirect: (target, childID) => {
      attachedSubagents.set(childID, target);
      if (vars.shuttingDown || !sessionOpen(vars.sessionID)) return;
      const address = taskSubagentAddress(vars.sessionID, childID);
      if (address === undefined) return;
      const topic = legacyAgentSubject(address);
      const child = directSubagents.get(topic);
      if (child === undefined) return;
      child.target = target;
      later.nameDirectSubagent(child);
      subagentMail.back(topic, child.agentID ?? address);
    },
    detachDirect: async (target, childID) => {
      if (attachedSubagents.get(childID) === target) attachedSubagents.delete(childID);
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
          if (child.target === target) await releaseOnceOpen(parentID, topic, child);
        },
        sharedInterestTurns
      );
    },
    subscribe: (target, named, saves = new FollowSaves(), askedAt = Date.now()) => {
      const topics = expandSubscriptionTopics(named);
      const names = new Set(named.map(normalizeSubscriptionTopic));
      const subscribe = async (refused: ReadonlyMap<string, string>) => {
        if (topics.length === 0) throw new Error("no topics were given");
        const openID = vars.sessionID;
        await nativeOf(vars)?.registry.sync();
        const isParentOpen = sessionOpen(openID) && continuedBy(openID).includes(parentID);
        if (!target.open() || !ledgerOpen() || !isParentOpen) {
          throw new Error("the parent session has no open Envoy relay");
        }
        if (
          topics.some(
            (topic) => topic.startsWith(ROLE_TOPIC_PREFIX) || reachesPrivateStreamSubject("", topic)
          )
        ) {
          throw new Error("a task subagent cannot subscribe to a private Envoy topic");
        }
        const added = topics.filter((topic) => !target.topics.has(topic));
        const already = topics.filter((topic) => target.topics.has(topic));
        const since = Date.now();
        const repeated = [...target.topics]
          .filter(([topic]) => already.includes(topic))
          .map(([, follow]) => ({ follow, before: follow.askedAt }));
        for (const { follow } of repeated) follow.askedAt = askedAt;
        for (const topic of added) target.topics.set(topic, { since, askedAt, isAsked: false });
        const newlyAsked = [...target.topics].filter(
          ([topic, { isAsked }]) => names.has(topic) && !isAsked
        );
        for (const [, follow] of newlyAsked) follow.isAsked = true;
        subagentTargets.set(target, parentID);
        vars.hasRelayedSubagentTopics = true;
        try {
          await saves.settle(ledgerFollowedChanged());
          if (!target.open() || !sessionOpen(openID))
            throw new Error("the subscribing session closed");
          const answer = await registerSession();
          if (!target.open() || !sessionOpen(openID))
            throw new Error("the subscribing session closed");
          return {
            answer,
            added: added.filter((topic) => target.topics.has(topic)),
            already: already.filter((topic) => target.topics.has(topic)),
            refused: new Map([...refused].filter(([topic]) => topics.includes(topic))),
          };
        } catch (error) {
          for (const { follow, before } of repeated) follow.askedAt = before;
          for (const [, follow] of newlyAsked) follow.isAsked = false;
          const uncovered = newlyAsked.flatMap(([topic]) =>
            target.topics.has(`${topic}.>`) ? [] : [topic]
          );
          const ended = [...added, ...uncovered];
          await removeSubagentTopics(target, ended, saves).catch((failure: unknown) => {
            logger.warn("envoy: could not release a failed subagent subscription", {
              error: messageFor(failure),
            });
          });
          throw error;
        }
      };
      return inTopicTurns(
        topics,
        () => refusedFollows.during(subscribe),
        sharedInterestTurns,
        saves
      );
    },
    unsubscribe(target, named, saves, close) {
      return inTopicTurns(
        expandSubscriptionTopics(named),
        () => {
          const ended = endedOfSubagent(target, named);
          const issuedAt = close?.issuedAt;
          const topics =
            issuedAt === undefined
              ? ended
              : ended.filter(
                  (topic) => (target.topics.get(topic)?.askedAt ?? -Infinity) <= issuedAt
                );
          return removeSubagentTopics(target, topics, saves, close !== undefined);
        },
        sharedInterestTurns,
        saves
      );
    },
  });
  later.makeSubagentTopicRelay = makeSubagentTopicRelay;

  const removeSubagentTopics = async (
    target: SubagentTopicTarget,
    topics: readonly string[],
    saves?: FollowSaves,
    retryClose = false
  ): Promise<string[]> => {
    if (!subagentTargets.has(target)) return [];
    const parentID = vars.sessionID;
    const isOpen = openTargets().includes(target);
    const removed = topics.filter((topic) => target.topics.delete(topic));
    if (target.topics.size === 0) subagentTargets.delete(target);
    if (removed.length === 0 || vars.shuttingDown || !isOpen || !sessionOpen(parentID))
      return removed;
    for (const topic of removed) pendingSubagentRemovals.add(topic);
    const release = () => releaseSubagentInterests(parentID, removed, saves);
    if (retryClose) {
      void retryUnsavedPullRequestRemoval(
        () => inTopicTurns(removed, release, sharedInterestTurns),
        () => !vars.shuttingDown && sessionOpen(parentID)
      ).catch((error: unknown) =>
        logger.warn("envoy: the follows of a closed pull request stay", {
          error: messageFor(error),
        })
      );
    } else await release();
    return removed;
  };

  const releaseSubagentInterests = async (
    parentID: string,
    topics: readonly string[],
    saves = new FollowSaves()
  ): Promise<void> => {
    await registrations.onWire(parentID);
    if (vars.shuttingDown || !sessionOpen(parentID)) return;
    const isFollowed = (topic: string): boolean =>
      parentTopicHeld(topic) ||
      parentTopicHeld(topic, drainingFollows) ||
      childTopicHeld(topic) ||
      topicTurns.isAwaited(topic);
    const owed = topics.filter((topic) => pendingSubagentRemovals.has(topic));
    topicTurns.remove(owed.filter((topic) => !isFollowed(topic)));
    const { stayed, error } = await releaseFollows(parentID, {
      topics: owed,
      isFollowed,
      cleared: async (released) => {
        if (vars.shuttingDown || !sessionOpen(parentID)) return;
        for (const topic of released) pendingSubagentRemovals.delete(topic);
        vars.relay?.delivery.unfollow(released);
        await saves.settle(ledger?.released(released));
      },
    });
    if (error !== undefined) throw error;
    if (!sessionOpen(parentID)) return;
    for (const topic of stayed) {
      if (!topicTurns.isAwaited(topic)) pendingSubagentRemovals.delete(topic);
    }
  };
  later.releaseSubagentInterests = releaseSubagentInterests;
  later.removeSubagentTopics = removeSubagentTopics;

  const subagentInbox = new SubagentInbox({
    context: () => vars.subagentContext,
    open: () => !vars.shuttingDown,
    appendChecks: (type, evidence) => pi.appendEntry(type, evidence),
    keepWhole: (identity, text) => keepWholeCard(logger, identity.sessionId, identity, text),
    send: (content, details, startsTurn) =>
      pi.sendMessage(
        { customType: ENVOY_MESSAGE, content, display: true, details },
        {
          deliverAs: !startsTurn && vars.subagentContext?.isIdle?.() !== false ? "steer" : "aside",
          triggerTurn: startsTurn,
        }
      ),
    notice: (content) => showSubagentNotice(pi, vars.subagentContext, content),
    log: (message) => logger.info(message),
  });
  later.subagentInbox = subagentInbox;
  const subagentTopicTarget: SubagentTopicTarget = {
    topics: new Map(),
    open: () => !vars.shuttingDown,
    notice: (text) => showSubagentNotice(pi, vars.subagentContext, text),
    deliver: async (frame, direct) => {
      const topics = [...subagentTopicTarget.topics];
      const follows = topics.map(([topic]) => topic);
      const askedFollows = topics.flatMap(([topic, { isAsked }]) => (isAsked ? [topic] : []));
      const rendered =
        direct ??
        renderInbound(frame.data, vars.subagentID, frame.subject, undefined, {
          follows,
          pullRequests: subagentInbox.pullRequests,
          currentFollows: () => [...subagentTopicTarget.topics.keys()],
          reofferChecks: () => {
            if (!subagentTopicTarget.open()) return;
            void Promise.resolve(subagentTopicTarget.deliver(frame)).catch((error: unknown) =>
              logger.warn(
                `envoy: a reinstated check settlement was not shown: ${messageFor(error)}`
              )
            );
          },
          askedFollows,
          followedAfter: (topic, at) =>
            (subagentTopicTarget.topics.get(topic)?.askedAt ?? -Infinity) > at,
        });
      if (rendered.skip || rendered.delivery !== undefined) return;
      const identity = direct?.subagentIdentity ?? frameIdentity(vars.subagentID, rendered, frame);
      try {
        const shown = await subagentInbox.deliver(
          identity,
          rendered.content,
          direct && { mayBeRepeat: direct.mayBeRepeat === true },
          frame.subject,
          dispatchByPerson(rendered),
          rendered
        );
        if (!shown) return;
        if (rendered.envelope !== undefined && !vars.shuttingDown) noteInbox(rendered.envelope);
        const ended = rendered.afterPullRequestCardShown?.();
        if (ended !== undefined) {
          endFollowsAsTool(vars.subagentContext, ended, rendered.envelope?.issued_at).catch(
            (error: unknown) => {
              logger.warn("envoy: the follows of a closed pull request stay", {
                topics: ended,
                sessionID: vars.subagentID,
                error: messageFor(error),
              });
            }
          );
        }
      } catch (error) {
        if (direct !== undefined || childRefusalOf(error) === "at-work") throw error;
        scrubbedHostLogger.warn("envoy: a topic event could not be written to its subagent", {
          sessionID: vars.subagentID,
          subject: frame.subject,
          error: messageFor(error),
        });
      } finally {
        rendered.discardPullRequestCard?.();
      }
    },
  };

  const replyAddress = async (
    context: SessionIdentityContext,
    liveSessionID = "",
    subagent?: boolean,
    signal?: AbortSignal
  ): Promise<string> => {
    if (vars.sessionID !== "") return liveSessionID || vars.sessionID;
    if (!(subagent ?? (await isSubagent(context)))) return liveSessionID;
    if (vars.workerDirectReply !== undefined) return vars.workerDirectReply.address();
    vars.parentTopicRelay ??= resolveSubagentTopicRelay(
      context.sessionManager.getSessionFile(),
      vars.subagentID
    );
    const address = await vars.parentTopicRelay?.directAddress(
      subagentTopicTarget,
      vars.subagentID,
      new FollowSaves(signal)
    );
    return address ?? "";
  };

  return { isSubagent, subagentInbox, subagentTopicTarget, replyAddress };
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
    if (sessionOpen(session)) {
      sessionRecords({ vars, session })?.branchMoved();
      refreshAgentStreamBranch(session, context, undefined, true);
    }
    recordStreamBranchEvents(session, context);
  }
}

function stopRuntimeSubscription(scope: { readonly vars: EnvoyExtensionState }): void {
  const { vars } = scope;
  vars.unsubscribeRuntime?.();
  vars.unsubscribeRuntime = undefined;
}

function stopShellCommands(
  scope: Pick<
    PersonTurnsPart,
    "returnedShells" | "cancelReturnedShell" | "stopRunningShellCommands"
  >
): Promise<void> {
  const { returnedShells, cancelReturnedShell, stopRunningShellCommands } = scope;
  for (const key of returnedShells.keys()) cancelReturnedShell(key);
  return stopRunningShellCommands();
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
    Pick<PersonTurnsPart, "movedBtwReplies" | "returnedCommandReplies" | "answers">
): Promise<PromiseSettledResult<unknown>[]> {
  const { acceptingDispatchAttempts, movedSendReplies, movedBtwReplies, returnedCommandReplies } =
    scope;
  return Promise.allSettled(acceptingDispatchAttempts.values()).then(() =>
    Promise.allSettled([
      ...movedSendReplies,
      ...movedBtwReplies.values(),
      ...returnedCommandReplies,
      ...scope.answers.values(),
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
    SessionWaysPart &
    RoleClaimInstancePart &
    SubagentRelaysPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
    notify,
    publishedInterface,
    inbound,
    startNotice,
    askNudge,
    askNudgeState,
    askNudgeEnvironmentError,
    active,
    lacksRelay,
    brokerServers,
    leaveWay,
    closeWays,
    recordOwner,
    continuedBy,
    acceptingDispatchAttempts,
    movedSendReplies,
    restoreLocalSessionState,
    bindDispatchSession,
    cardWake,
    answers,
    stopRunningShellCommands,
    returnedCommandReplies,
    returnedShells,
    cancelReturnedShell,
    movedBtwReplies,
    followed,
    parentFollowSince,
    clearSubagentTopics,
    unanswered,
    within,
    closeRelay,
    agentStreams,
    restoredAgentStreams,
    transcriptSources,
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
    reconcileNow,
    stopHeartbeat,
    claimInstance,
    isSubagent,
    subagentInbox,
    subagentTopicTarget,
    agentStreamWork,
    stopAgentStreamWork,
  } = scope;
  let cancelStartupRetry: (() => void) | undefined;
  const stopStartupRetry = (): void => {
    cancelStartupRetry?.();
    cancelStartupRetry = undefined;
  };

  const reportRegistrationFailure = (
    context: SessionContext,
    error: unknown,
    phase: "start" | "rebind"
  ): void => {
    const line = (reason: string) =>
      phase === "start"
        ? `envoy: this session is not registered (${reason}); retrying in the background`
        : `envoy: rebind failed (${reason}); ${registrations.retryingText("will recover on reconnect")}`;
    const warnOperator = (text: string) => {
      logger.warn(text);
      notify(context, text, "warning");
    };
    if (needsOperatorNotice(error)) {
      warnOperator(line(messageFor(error)));
      return;
    }
    if (error instanceof RegistrationError && error.cause instanceof NoRelaySubjectError) {
      const pass = vars.passFailure;
      if (pass === undefined || pass.sessionID !== vars.sessionID) {
        logger.info(line(messageFor(error)));
        return;
      }
      const text = line(`because its relay subject could not be opened: ${pass.text}`);
      if (!(pass.error instanceof LoggableError)) logger.warn(text);
      else if (isOperatorCredentialFailure(pass.error.cause)) warnOperator(text);
      else logger.info(text);
      return;
    }
    const text = line(messageFor(error));
    if (
      error instanceof RecordsUnavailableError ||
      (error instanceof InboundError && error.cause instanceof LoggableError)
    )
      logger.info(text);
    else if (phase === "rebind" || error instanceof InboundError) logger.warn(text);
    else logger.info(text);
  };

  const registerAtStart = async (context: SessionContext, released: () => void): Promise<void> => {
    const { session } = registrations.visit();
    const began = registrations.sent();
    let failedAtRegistration = false;
    try {
      const completed = await registrationState.passes.run((handle) => {
        handle.onStartReleased(released);
        return reconcileNow(context, {}, handle);
      });
      if (completed !== undefined || registrations.acceptedAfter(began)) return;
      failedAtRegistration = true;
    } catch (error) {
      if (vars.shuttingDown || registrations.visit().session !== session) return;
      reportRegistrationFailure(context, error, "start");
      failedAtRegistration = error instanceof RegistrationError;
    }
    if (vars.shuttingDown || registrations.visit().session !== session) return;
    let established = false;
    let attempting = false;
    const accepted = (): boolean => failedAtRegistration && registrations.acceptedAfter(began);
    const registered = (): void => {
      if (vars.shuttingDown) return;
      established = true;
      stopStartupRetry();
      logger.info("envoy: this session is registered");
    };
    stopStartupRetry();
    // Until the session is registered, its inbound route is owed, so this retry counts in
    // Oh My Pi's pendingWork() until a registration is accepted.
    cancelStartupRetry = countedInterval(
      context,
      () => {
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
      },
      NATS_RETRY_INTERVAL_MS
    );
  };

  pi.on("session_start", async (_event, context) => {
    if (await isSubagent(context)) {
      vars.subagentID = context.sessionManager.getSessionId();
      vars.subagentContext = context;
      const sessionFile = context.sessionManager.getSessionFile();
      subagentInbox.restoreChecks(context);
      vars.parentTopicRelay = resolveSubagentTopicRelay(sessionFile, vars.subagentID);
      vars.workerDirectReply = createWorkerDirectReplyLink(
        sessionFile,
        vars.subagentID,
        subagentTopicTarget
      );
      vars.parentTopicRelay?.attachDirect(subagentTopicTarget, vars.subagentID);
      void later.admission.started(context, true);
      return;
    }
    writeHeldEntries(
      (customType, data) => pi.appendEntry(customType, data),
      vars.heldEntries,
      context.sessionManager.getSessionId(),
      (customType, error) =>
        logger.warn("envoy: a held session entry could not be written", {
          customType,
          error: messageFor(error),
        })
    );
    void later.admission.started(context, false);
    cancelStopAtExit ??= postmortem.register("pi-envoy-session-stop", () => stopSession(context), {
      exitOnly: true,
    });
    bindDispatchSession(context.sessionManager.getSessionId());
    restoreLocalSessionState(context, true);
    later.checkIns.start(context);
    transcriptSources.began(context.sessionManager);
    vars.lastHeard = context.sessionManager.getSessionId();
    if (startNotice !== "") notify(context, `envoy: ${startNotice}`, "warning");
    notifyAskNudgeProblems({ notify, askNudge, askNudgeState, askNudgeEnvironmentError, context });
    if (roleTopics.error !== undefined) notify(context, `envoy: ${roleTopics.error}`, "warning");
    if (!inbound) return;
    const session = context.sessionManager.getSessionId();
    const releasing = Promise.withResolvers<boolean>();
    const registering = registerAtStart(context, () => releasing.resolve(false));
    try {
      if (await Promise.race([registering.then(() => true), releasing.promise])) return;
    } finally {
      if (!vars.shuttingDown && context.sessionManager.getSessionId() === session)
        later.cardWake.resumed(context, session);
    }
    void registering.catch((error: unknown) =>
      logger.warn("envoy: the start's registration failed after the start ended", {
        error: messageFor(error),
      })
    );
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
    noteMove(host, { kind: reason });
    vars.lastHeard = host;
    registrationState.clearRefusal(host);
    const openingFor = vars.openingRecords?.binding.sessionId;
    if (
      (vars.relay !== undefined && vars.relay.sessionID !== host) ||
      (openingFor !== undefined && openingFor !== host)
    )
      closeRelay();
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
      agentStreamWork.restore(() => context.sessionManager.getBranch?.() ?? [], false);
    }
    const held = registrationState.heldRole();
    const launchRoleRefused = held !== undefined && sessionRoleRefusal(host, held) !== undefined;
    registrationState.endUnwantedRole(
      host,
      launchRoleRefused ? null : recordedRole(host, context.sessionManager.getBranch?.() ?? []),
      continuedBy(host)
    );
    if (!inbound) return;
    if (reason === "resume") cardWake.resumed(context, host);
    const { session } = registrations.visit();
    const releasing = Promise.withResolvers<void>();
    let released = false;
    const reconciling = registrationState.passes
      .run((handle) => {
        handle.onStartReleased(() => {
          released = true;
          releasing.resolve();
        });
        return reconcileNow(context, {}, handle);
      })
      .then(
        () => undefined,
        (error: unknown) => {
          if (released && (vars.shuttingDown || registrations.visit().session !== session)) return;
          reportRegistrationFailure(context, error, "rebind");
        }
      );
    await Promise.race([reconciling, releasing.promise]);
  };

  const rebindDispatch = async (
    reason: SessionSwitchReason | undefined,
    context: SessionContext
  ): Promise<void> => {
    const subagent = vars.shuttingDown ? undefined : await isSubagent(context);
    if (subagent === false && !vars.shuttingDown) {
      bindDispatchSession(context.sessionManager.getSessionId());
      later.checkIns.start(context);
    }
    await rebind(reason, context, subagent);
  };
  let replacing: readonly string[] = [];
  const noteReplaced = ({ sessionManager }: SessionContext): void => {
    const note = { session_id: sessionManager.getSessionId(), replaced: [...replacing] };
    replacing = [];
    if (note.replaced.length === 0) return;
    try {
      pi.appendEntry(REPLACED_SESSIONS_ENTRY, note satisfies ReplacedSessions);
    } catch (error) {
      logger.warn("envoy: the new session does not name the one that it replaces", {
        error: messageFor(error),
        sessionID: note.session_id,
      });
    }
  };
  pi.on("session_switch", (event, context) => {
    later.admission.switched(context);
    if (event.reason === "new") {
      transcriptSources.began(context.sessionManager);
      noteReplaced(context);
    }
    cardWake.noteIfIdle(context);
    return rebindDispatch(event.reason, context);
  });
  pi.on("session_branch", (_event, context) => {
    transcriptSources.branched(context.sessionManager);
    return rebindDispatch(undefined, context);
  });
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
    agentStreamWork.switching(reason);
    cardWake.cancel();
    const from = context.sessionManager.getSessionId();
    noteMove(from);
    if (from === "" || vars.sessionID === "") return;
    vars.announced = { from, reason };
  };
  const lastFollowsSaved = ({
    undone,
    owed,
  }: Partial<ReturnType<EnvoyExtensionLater["pendingFollowSubjects"]>> = {}): Promise<void> =>
    settledWithin(Promise.resolve(later.ledger?.leave(undone, owed)), SHUTDOWN_SETTLE_MS);
  pi.on("session_before_switch", async (event, context) => {
    const { sessionManager } = context;
    const from = sessionManager.getSessionId();
    replacing =
      event.reason === "new" && brokerServers !== undefined && from !== ""
        ? [from, ...replacedSessionsIn(sessionManager.getEntries(), from)]
        : [];
    const saved = lastFollowsSaved(later.pendingFollowSubjects());
    announce(event.reason, context);
    await Promise.all([saved, leaveWay()]);
  });
  pi.on("session_before_branch", async (_event, context) => {
    const saved = lastFollowsSaved(later.pendingFollowSubjects());
    announce(undefined, context);
    await Promise.all([saved, leaveWay()]);
  });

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
    vars.way?.held.end();
    later.checkIns.stop();
    const saved = lastFollowsSaved();
    cancelStopAtExit?.();
    cancelStopAtExit = undefined;
    stopAgentStreamWork();
    stopRuntimeSubscription({ vars });
    vars.shuttingDown = true;
    stopStartupRetry();
    stopHeartbeat();
    later.unwritten.stopHandBack();
    registrations.stop();
    clearSubagentTopics();
    settleAgentStreamTurn();
    tmuxPlaces.shutDown();
    cardWake.cancel();
    const shells = stopShellCommands({
      returnedShells,
      cancelReturnedShell,
      stopRunningShellCommands,
    });
    moveClaimInstanceFirst({ publishedInterface, claimInstance });
    vars.recordedSessionKey = recordEnvoySession({
      previousKey: vars.recordedSessionKey,
      sessionFile: undefined,
      sessionID: "",
      hostRoster: hostAgentRoster,
      owner: recordOwner,
    });
    const isRegistered = !lacksRelay();
    closeRelay();
    scope.admission.open();
    vars.stopInboundKeeper();
    const deadline = Promise.withResolvers<void>();
    const endsAt = Date.now() + SHUTDOWN_DEADLINE_MS;
    const timer = setTimeout(deadline.resolve, SHUTDOWN_DEADLINE_MS);
    try {
      const open = vars.connection;
      const released = isRegistered ? releaseRoleClaims() : Promise.resolve();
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
        answers,
        acceptingDispatchAttempts,
        movedSendReplies,
        movedBtwReplies,
        returnedCommandReplies,
      });
      const closed = deregistered.then(closeWays).catch((error: unknown) =>
        scrubbedHostLogger.warn("envoy: the session's way to Envoy was not closed", {
          error: messageFor(error),
        })
      );
      await Promise.all([
        deregistered,
        Promise.race([Promise.all([shells, replies, closed]), deadline.promise]),
        saved,
      ]);
    } finally {
      clearTimeout(timer);
      vars.way?.records.close();
      vars.way = undefined;
      vars.nativeMail = undefined;
      vars.stoppedRelay?.records.close();
      vars.stoppedRelay = undefined;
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
    later.admission.stopped();
    await subagentInbox.close();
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
      pi.registerTool(
        withoutHostIntent({
          name: spec.name,
          label: spec.name,
          description: spec.description,
          parameters: schemaFor(pi, spec.operation),
          lenientArgValidation: true,
          execute: async (_id, parameters, signal, _onUpdate, context) =>
            execute(spec.operation, parameters, context, signal),
        })
      );
    }
    registerEnvoyWhoamiCommand(pi, replyAddress);
  }

  let readingAhead: Promise<void> = Promise.resolve();
  const readRequestAhead = (readBranch: () => readonly unknown[] | undefined): Promise<void> => {
    readingAhead = readingAhead
      .then(async () => {
        const branch = readBranch();
        if (branch === undefined) return;
        await readCardTimesAhead(branch);
        await readToolStartsAhead(branch);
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
    readonly logger: EnvoyExtensionSetup["logger"];
    readonly session: string;
  }
): void {
  const { vars, logger, cardWake, session } = scope;
  cardWake.agentStart();
  vars.runUnderAnnouncement = vars.announced?.from === session ? vars.announced : undefined;
  void sessionRecords({ vars, session })
    ?.begin()
    .catch((error: unknown) => {
      logger.warn("envoy: could not record this session's first run", {
        error: messageFor(error),
        sessionID: session,
      });
    });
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
    WrittenMessagesPart &
    UnwrittenFramesPart &
    AgentStreamPart &
    DispatchTitlePart &
    SubagentRelaysPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    pi,
    logger,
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
    settleWritten,
    unwritten,
    recordStreamBranchEvents,
    refreshAgentStreamContext,
    publishAgentStreamTurn,
    settleAgentStreamTurn,
    eventSessionID,
    agentStreamWork,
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
    const turn = vars.agentStreamTurn;
    if (
      !vars.shuttingDown &&
      vars.sessionID !== "" &&
      session !== "" &&
      (turn?.session !== session || isBeingStopped(turn))
    ) {
      settleAgentStreamTurn();
      vars.agentStreamTurn = { id: crypto.randomUUID(), session };
      publishAgentStreamTurn(session, vars.agentStreamTurn.id);
      if (session === vars.sessionID) {
        agentStreamWork.turnStarted(() => context.sessionManager.getBranch?.() ?? []);
      }
    }
    runSeq += 1;
    vars.lastInputAt = process.hrtime.bigint();
    startEnvoyRun({ vars, logger, cardWake, session });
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
      (vars.agentStreamTurn === undefined || vars.agentStreamTurn.session === id) &&
      (event.willContinue !== true || event.awaitingAsyncWork === true)
    ) {
      settleAgentStreamTurn(id);
    }
    cardWake.agentEnd(context);
    recordStreamBranchEvents(id, context, undefined, true);
    refreshAgentStreamContext(id);
    const lastReply = event.messages?.findLast((message) => message.role === "assistant");
    if (lastReply?.stopReason === "aborted") unwritten.runAborted();
    endInjectedUserTurns(vars.sessionID);
    settleWritten(id, unwritten.textTurnsEnded());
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
    const moved = (): boolean =>
      vars.shuttingDown ||
      generation !== vars.awarenessGeneration ||
      context.sessionManager.getSessionId() !== id ||
      legionManaged(id) ||
      vars.askAwareness.session_id !== id ||
      vars.askAwareness.period !== period;
    const stale = (): boolean => moved() || !vars.askAwareness.check_due;
    if (baseline === null || !checkOwed(id) || stale() || runSeq !== seenRun) return;
    await scope.admission.wait();
    if (stale() || runSeq !== seenRun) return;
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
    await scope.admission.wait();
    // The verdict has spent this check (check_due is false now), so only a change of session,
    // period or run while admission was closed cancels the reminder.
    if (moved() || runSeq !== seenRun) return;
    void pi.sendMessage(
      {
        customType: ASK_REMINDER_MESSAGE,
        content: UNASKED_WAIT_REMINDER,
        display: false,
      },
      { deliverAs: "steer", triggerTurn: true }
    );
  }

  const writeToolCallTitle = dispatchTitleWriter();
  pi.on("tool_call", async (event, context) => {
    if (event.toolName === "ask" && (await dispatchSetUpInAgentShell(context.cwd))) {
      return { block: true, reason: NATIVE_ASK_OFF };
    }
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

  return { askCheckBusy: () => askCheckInFlight };
}

type RunHooksPart = ReturnType<typeof installRunHooks>;

interface HostPendingWork {
  readonly turnRunning: boolean;
  readonly backgroundJobs: number;
  readonly earliestWakeup: string | null;
}

type PendingWorkContext = SessionContext & { readonly pendingWork?: () => HostPendingWork };

/**
 * Serves turn admission at `AGENT_ADMISSION_SOCKET` from the top-level session. A subagent
 * session's instance reports its own work to it instead: Envoy starts a subagent's turns only
 * through the mail of the top-level session, so holding that mail holds them too.
 */
function installAdmissionSocket(
  scope: EnvoyExtensionSetup &
    InboundDialPart &
    UnwrittenFramesPart &
    RunHooksPart &
    SubagentRelaysPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
): void {
  const { pi, logger, admission, heldSessions, unwritten, askCheckBusy } = scope;
  const path = process.env.AGENT_ADMISSION_SOCKET ?? "";
  if (path === "") {
    later.admission = { started: async () => undefined, switched: () => {}, stopped: () => {} };
    return;
  }
  admission.watch({
    closed: () => vars.relay?.delivery.hold(),
    opened: () => {
      vars.relay?.delivery.resume();
      if (!vars.shuttingDown) unwritten.handBackWithdrawn();
    },
  });
  let root: PendingWorkContext | undefined;
  let children: ActorWorkWatch | undefined;
  let stop: (() => void) | undefined;
  let leave: (() => void) | undefined;

  const mailboxAttached = (): boolean => {
    const native = nativeOf(vars);
    if (native !== undefined)
      return (
        native.isAttached &&
        native.session.hasRights() &&
        vars.way?.transport.status().kind === "connected"
      );
    const { relay: owner, connection } = vars;
    return (
      owner !== undefined &&
      later.relayOpen(owner) &&
      owner.subscription !== undefined &&
      owner.attachedEpoch !== undefined &&
      owner.attachedEpoch === owner.delivery.epoch() &&
      connection !== undefined &&
      !connection.isClosed() &&
      !later.disconnected.has(connection)
    );
  };

  const envoyBusy = (): boolean => {
    const forRequest = unwritten.waitingForRequest();
    const identities = new Set(forRequest.map(({ identity }) => identity));
    const onRelay = forRequest.filter(({ claim }) => relayClaims.has(claim)).length;
    return (
      heldSessions.size > 0 ||
      (vars.relay?.delivery.unsettled() ?? 0) > onRelay ||
      (nativeOf(vars)?.session.unsettled((identity) => identities.has(identity)) ?? 0) > 0 ||
      unwritten.waiting() > forRequest.length ||
      askCheckBusy() ||
      admission.waiting > 0
    );
  };

  const status = async (): Promise<AdmissionStatus | undefined> => {
    const context = root;
    const agents = pi.agents;
    if (context?.pendingWork === undefined || agents === undefined) return undefined;
    const own = context.pendingWork();
    const roster = agents.list();
    const reports = await children?.read(roster);
    if (reports === undefined) return undefined;
    const works: readonly HostPendingWork[] = [own, ...reports];
    const wakes: number[] = [];
    for (const work of works) {
      if (typeof work.turnRunning !== "boolean") return undefined;
      if (!Number.isSafeInteger(work.backgroundJobs) || work.backgroundJobs < 0) return undefined;
      if (work.earliestWakeup === null) continue;
      const at = Date.parse(work.earliestWakeup);
      if (!Number.isSafeInteger(at) || at <= 0) return undefined;
      wakes.push(at);
    }
    const closedAt = admission.closedAt;
    const inputs = [
      vars.lastInputAt,
      ...reports.map((report) => (report.inputAt === null ? undefined : BigInt(report.inputAt))),
    ];
    return {
      turn_running:
        works.some((work) => work.turnRunning) ||
        roster.some((agent) => agent.kind !== "main" && agent.status === "running") ||
        envoyBusy(),
      // The top-level session counts the jobs of every agent on its job manager; a subagent counts
      // its own. The larger of the two is the actor's count whether or not they share a manager.
      background_jobs: Math.max(
        own.backgroundJobs,
        reports.reduce((sum, report) => sum + report.backgroundJobs, 0)
      ),
      earliest_wakeup: wakes.length === 0 ? null : Math.min(...wakes),
      mailbox_attached: mailboxAttached(),
      input_since_close:
        closedAt !== undefined && inputs.some((at) => at !== undefined && at > closedAt),
    };
  };

  const childWork = (context: PendingWorkContext): ActorSessionWork | null => {
    if (context.pendingWork === undefined) return null;
    const work = context.pendingWork();
    return {
      turnRunning: work.turnRunning,
      backgroundJobs: work.backgroundJobs,
      earliestWakeup: work.earliestWakeup,
      inputAt: vars.lastInputAt === undefined ? null : String(vars.lastInputAt),
    };
  };

  later.admission = {
    started: async (context, subagent) => {
      if (subagent) {
        leave ??= joinActorWork(context.agent?.id, () => childWork(context));
        return;
      }
      root = context;
      if (stop !== undefined || vars.shuttingDown) return;
      children ??= watchActorWork((line) => logger.warn(line));
      try {
        stop = await serveAdmissionSocket({
          path,
          gate: admission,
          status,
          onError: (error) =>
            logger.warn("envoy: the admission socket could not answer", {
              error: messageFor(error),
            }),
        });
      } catch (error) {
        logger.warn("envoy: the admission socket could not listen", { error: messageFor(error) });
      }
    },
    switched: (context) => {
      if (root !== undefined) root = context;
    },
    stopped: () => {
      stop?.();
      stop = undefined;
      leave?.();
      leave = undefined;
      children?.close();
      children = undefined;
      admission.open();
    },
  };
}

const RECORDS_WAIT_MS = 30_000;

async function untilRecordsOpen(
  vars: EnvoyExtensionState,
  opened: Promise<string | undefined>,
  signal: AbortSignal | undefined
): Promise<void> {
  const ended = Promise.withResolvers<string | undefined>();
  const late = setTimeout(
    () =>
      ended.resolve(
        vars.openingRecords === undefined
          ? undefined
          : `the records of this session were still being read after ${RECORDS_WAIT_MS / 1_000} s; try again`
      ),
    RECORDS_WAIT_MS
  );
  const stop = (): void => ended.reject(signal?.reason);
  signal?.addEventListener("abort", stop, { once: true });
  if (signal?.aborted === true) stop();
  void opened.then(ended.resolve);
  try {
    const failure = await ended.promise;
    if (failure !== undefined) throw new Error(failure);
  } finally {
    clearTimeout(late);
    signal?.removeEventListener("abort", stop);
  }
}

function installEnvoyToolExecute(
  scope: EnvoyExtensionSetup &
    EnvoyClientPart &
    MarkLegionManagedPart &
    InboundDialPart &
    DeliveryPart &
    RoleClaimErrorsPart &
    RegistrationPart &
    ReconcilePart &
    TopicTurnsPart &
    SubagentRelaysPart,
  vars: EnvoyExtensionState,
  later: EnvoyExtensionLater
) {
  const {
    logger,
    program,
    requireEnvoy,
    requireInbound,
    sessionRegistry,
    inbox,
    followed,
    pendingSubagentRemovals,
    releaseFollows,
    releasedFollows,
    refusedFollows,
    pendingFollows,
    childTopicHeld,
    parentTopicHeld,
    shortRegistryKeysFor,
    topicTurns,
    followAnew,
    dropFollow,
    isOpening,
    isListUnread,
    savedWhileOpening,
    ledgerFollowedChanged,
    saveFollows,
    saveRepeatedFollows,
    sessionLeftDuringClaim,
    refuseClaimWhileStopping,
    roleTopicFollows,
    requireSessionRoleFor,
    refuseLegionRoleMove,
    registrationState,
    registrations,
    sendRegistration,
    registerSession,
    claimNotedRole,
    sharedInterestTurns,
    inTopicTurns,
    isSubagent,
    subagentTopicTarget,
    replyAddress,
  } = scope;
  const refuseFollow = (tool: FollowTool): void => {
    const { inbound } = requireEnvoy().settings;
    const off = "off" in inbound ? inbound.off : undefined;
    const refusal = followRefusal(tool, {
      stopping: vars.shuttingDown,
      off,
      topicsUnread: vars.topicsUnreadOf !== undefined && vars.topicsUnreadOf === vars.sessionID,
    });
    if (refusal !== undefined) throw new LoggableError(refusal);
  };
  const programFor = async (context: SessionContext): Promise<ProgramBeside | undefined> =>
    (await isSubagent(context)) ? undefined : program;
  later.execute = execute;
  async function execute(
    operation: EnvoyToolOperation,
    rawParameters: Record<string, unknown>,
    context: SessionContext,
    signal: AbortSignal | undefined,
    closedCard?: Parameters<EnvoyExtensionLater["execute"]>[4]
  ): Promise<ToolResult> {
    const askedAt = Date.now();
    try {
      const parameters: Record<string, unknown> = parseEnvoyToolArguments(operation, rawParameters);
      const { client } = requireEnvoy();
      const { releasedStart } = vars;
      if (
        releasedStart !== undefined &&
        releasedStart.sessionID === context.sessionManager.getSessionId()
      ) {
        await untilRecordsOpen(vars, releasedStart.opened, signal);
      }
      switch (operation) {
        case EnvoyToolOperation.subscribe: {
          const beside = program && (await programFor(context));
          if (beside === undefined || vars.shuttingDown) refuseFollow("envoy_subscribe");
          const saves = new FollowSaves(signal);
          const { named, refusals } = refusingEmptyTopics(namedTopicsFor(parameters) ?? []);
          const requested = expandSubscriptionTopics(named);
          if (beside !== undefined) {
            const answer = await beside.subscribe(requested, signal);
            return subscribedTopics(
              { ...answer, warnings: [...refusals, ...answer.warnings] },
              saves
            );
          }
          if (vars.sessionID === "" && (await isSubagent(context))) {
            vars.parentTopicRelay ??= resolveSubagentTopicRelay(
              context.sessionManager.getSessionFile(),
              context.sessionManager.getSessionId()
            );
            if (vars.parentTopicRelay === undefined)
              throw new Error("no parent Envoy relay was found");
            const waiting = topicTurns.wait(named, askedAt);
            try {
              const { answer, added, already, refused } = await vars.parentTopicRelay.subscribe(
                subagentTopicTarget,
                named,
                saves,
                askedAt
              );
              return subscribedTopics(
                subscribeAnswer({
                  requested: [...added, ...already, ...refused.keys()],
                  followedBefore: new Set(already),
                  refused,
                  warnings: [...refusals, ...warningsForNamedTopics(answer, named)],
                }),
                saves
              );
            } finally {
              waiting.end();
            }
          }
          const visit = registrations.visit();
          const waiting = topicTurns.wait(named, askedAt);
          const leftSession = (error: string | undefined): ToolResult =>
            subscribedTopics(
              subscribeAnswer({
                requested: [],
                followedBefore: new Set(),
                warnings: refusals,
                error,
              }),
              saves
            );
          const subscribe = async (refused: ReadonlyMap<string, string>) => {
            await nativeOf(vars)?.registry.sync();
            refuseFollow("envoy_subscribe");
            if (registrations.visit() !== visit) {
              return leftSession(messageFor(new RegistrationSessionChangedError()));
            }
            const followedBefore = new Set<string>();
            const pending: PendingFollow = { visit, subjects: new Set(), claimed: new Set() };
            const overtaken = requested.filter(waiting.isOvertaken);
            const following = followed
              .expand(named, askedAt)
              .filter((topic) => !overtaken.includes(topic));
            const leftToWaiting = new Set(topicTurns.leftToWaiting());
            for (const topic of following) {
              const isNew = followAnew(topic, askedAt, waiting.turn);
              if (!isNew) followedBefore.add(topic);
              if (isNew || leftToWaiting.has(topic)) pending.subjects.add(topic);
              for (const subject of roleTopicFollows.claimOwn(topic)) pending.claimed.add(subject);
              for (const subject of registrationState.claimNotices(topic)) {
                pending.claimed.add(subject);
              }
            }
            const isNewlyAsked = followed.ask(
              named.filter((topic) => !waiting.isOvertaken(topic)),
              waiting.turn,
              askedAt
            );
            const isChanged = pending.subjects.size > 0 || pending.claimed.size > 0;
            if (isChanged) pendingFollows.add(pending);
            const notes = [
              ...refusals,
              ...overtaken.map(
                (topic) => `${topic} was unsubscribed while this subscribe waited: not followed`
              ),
            ];
            let warnings: readonly string[] = notes;
            let error: string | undefined;
            const { relay } = vars;
            const saving = (
              isChanged || isNewlyAsked ? saveFollows(saves) : Promise.resolve()
            ).then(() => {
              const repeated = [...followedBefore].filter((topic) => !waiting.isOvertaken(topic));
              return saveRepeatedFollows(saves, relay, repeated, named);
            });
            saving.catch(() => undefined);
            try {
              const answer = await registrations.register({
                send: (sent) => sendRegistration(registrationState.refreshRegistration, sent),
              });
              if (registrations.visit() !== visit) throw new RegistrationSessionChangedError(true);
              warnings = [...notes, ...warningsForNamedTopics(answer, named)];
            } catch (failure) {
              error = messageFor(failure);
            }
            if (registrations.visit() !== visit) return leftSession(error);
            const savedAgain = pendingFollows.delete(pending) ? ledgerFollowedChanged() : undefined;
            await saving;
            await saves.settle(savedAgain);
            return subscribedTopics(
              subscribeAnswer({ requested: following, followedBefore, refused, warnings, error }),
              saves
            );
          };
          return await inTopicTurns(
            requested,
            () => refusedFollows.during(subscribe),
            undefined,
            saves
          ).finally(() => {
            const topics = waiting.end();
            if (topics.length === 0 || registrations.visit() !== visit) return;
            const { sessionID } = vars;
            void execute(EnvoyToolOperation.unsubscribe, { topics }, context, undefined).then(
              ({ content: [answer], details, isError }) => {
                const thrown = answer?.type === "text" ? answer.text : "";
                const error = isError === true ? thrown : details.registration_error;
                if (error === undefined) return;
                logger.warn("envoy: could not take out the topics of a follow that was stopped", {
                  topics,
                  sessionID,
                  error,
                });
              }
            );
          });
        }
        case EnvoyToolOperation.unsubscribe: {
          refuseFollow("envoy_unsubscribe");
          const saves = new FollowSaves(signal);
          const named = namedTopicsFor(parameters);
          const isNewerFollow = (topic: string): boolean =>
            closedCard?.issuedAt !== undefined &&
            topicTurns.isFollowedAfterClose(topic, closedCard.issuedAt);
          if (vars.sessionID === "" && (await isSubagent(context))) {
            if (vars.parentTopicRelay === undefined)
              throw new Error("no parent Envoy relay was found");
            const removed = await vars.parentTopicRelay.unsubscribe(
              subagentTopicTarget,
              named ?? [...subagentTopicTarget.topics.keys(), ...topicTurns.awaited()],
              saves,
              closedCard
            );
            return unsubscribedTopics({ removed, kept: [] }, saves);
          }
          const beside = program && (await programFor(context));
          if (beside !== undefined) {
            const notices = registrationState.pluginRoleSubjects();
            const answer = await unsubscribeBeside(beside, named, notices, signal);
            const held = registrationState.heldRole();
            return unsubscribedTopics(answer, saves, {
              inbox: legacyAgentSubject(vars.sessionID),
              lastsFor: held === undefined ? "holds its role" : `holds role ${held}`,
            });
          }
          const asked = topicTurns.askToUnfollow();
          const native = nativeOf(vars);
          if (native !== undefined) await native.registry.sync();
          const target = vars.sessionID;
          const inbox = legacyAgentSubject(target);
          const candidates =
            named === undefined
              ? [...new Set([...followed, ...savedWhileOpening(), ...topicTurns.awaited()])]
              : closedCard === undefined
                ? removalTopics(named)
                : named;
          return await inTopicTurns(
            candidates,
            async () => {
              refuseFollow("envoy_unsubscribe");
              if (target !== vars.sessionID)
                throw new LoggableError("the session changed before unsubscribing");
              const isUnread = vars.relay !== undefined && isListUnread();
              const notices = new Set(registrationState.pluginRoleSubjects());
              const keeps = (subject: string): boolean =>
                notices.has(subject) || roleTopicFollows.has(subject);
              const ended =
                named === undefined
                  ? candidates
                  : closedCard === undefined
                    ? followed.endedBy(named)
                    : (await closedCard.isPending?.()) === false
                      ? []
                      : named.filter((topic) => !isNewerFollow(topic));
              const ending = ended.filter((subject) => subject !== inbox);
              const releaseBeforeSaving =
                closedCard !== undefined && native === undefined && vars.relay !== undefined;
              if (releaseBeforeSaving) {
                const staying = [...followed].filter((topic) => !ending.includes(topic));
                const exact = ending.filter(
                  (topic) =>
                    !keeps(topic) &&
                    !isInboxOrRoleTopic(topic) &&
                    !parentTopicHeld(topic, staying) &&
                    !childTopicHeld(topic)
                );
                if (exact.length > 0)
                  await sessionRegistry().unsubscribe({
                    sessionID: target,
                    topics: exact,
                    exactTopics: true,
                    shortRegistryKeys: shortRegistryKeysFor(target),
                  });
              }
              const followedForRole = ending.filter(keeps);
              const leaving = topicTurns.unfollow(ending, named ?? ending, asked);
              const left = ending.filter((subject) => !leaving.includes(subject));
              for (const subject of left) followed.unask(subject, asked);
              const leavingRole = leaving.filter(keeps);
              const released = leavingRole.filter(
                (subject) =>
                  roleTopicFollows.releaseOwn(subject) || registrationState.releaseNotice(subject)
              );
              for (const subject of leavingRole) followed.unask(subject);
              const saved = savedWhileOpening();
              const removed = leaving
                .filter((subject) => !keeps(subject))
                .filter((subject) => dropFollow(subject) || saved.includes(subject));
              const publicRemoved = removed.filter((topic) => !topic.startsWith(ROLE_TOPIC_PREFIX));
              const unregistering =
                closedCard === undefined
                  ? expandSubscriptionTopics(publicRemoved)
                  : ending.filter((topic) => !keeps(topic) && !isInboxOrRoleTopic(topic));
              const registryRemoved = unregistering.filter(
                (topic) => !parentTopicHeld(topic) && !childTopicHeld(topic)
              );
              const retryingCloseTopics = closedCard === undefined ? [] : registryRemoved;
              const unlisted = isUnread
                ? leaving.filter(
                    (topic) =>
                      !removed.includes(topic) && !keeps(topic) && !isInboxOrRoleTopic(topic)
                  )
                : [];
              const observed = shortRegistryKeysFor(target);
              const registryOnly = namedShortRegistryRemovals(
                named === undefined
                  ? undefined
                  : leaving.filter((subject) => !keeps(subject) && !childTopicHeld(subject)),
                removed,
                observed
              );
              const exactShortKeys = registryOnly === undefined ? [] : [...registryOnly.values()];
              if (
                removed.length > 0 ||
                released.length > 0 ||
                left.length > 0 ||
                unlisted.length > 0 ||
                retryingCloseTopics.length > 0 ||
                registryOnly !== undefined
              )
                await saveFollows(
                  saves,
                  [...new Set([...publicRemoved, ...unlisted, ...retryingCloseTopics])],
                  exactShortKeys
                );
              const held = registrationState.heldRole();
              let error: string | undefined;
              if (registryRemoved.length > 0 || exactShortKeys.length > 0) {
                try {
                  if (target !== vars.sessionID)
                    throw new LoggableError("the session changed before unsubscribing");
                  if (releaseBeforeSaving) {
                    await releasedFollows(target, registryRemoved, exactShortKeys);
                  } else {
                    const sent = await releaseFollows(
                      target,
                      {
                        topics: registryRemoved,
                        shortKeys: exactShortKeys,
                        isFollowed: (topic) => parentTopicHeld(topic) || childTopicHeld(topic),
                      },
                      saves
                    );
                    if (sent.error !== undefined) throw sent.error;
                  }
                  if (registryOnly !== undefined) removed.push(...registryOnly.keys());
                  if (target === vars.sessionID && registryRemoved.length > 0 && !isOpening()) {
                    await registerSession();
                  }
                } catch (failure) {
                  error = messageFor(failure);
                }
              }
              return unsubscribedTopics(
                unsubscribeAnswer({
                  named: named === undefined ? undefined : ended,
                  removed,
                  inbox,
                  role: held,
                  followedForRole,
                  warnings:
                    isUnread && (named === undefined || unlisted.length > 0)
                      ? [FOLLOWED_TOPICS_NOT_READ]
                      : [],
                  error,
                }),
                saves,
                {
                  inbox,
                  lastsFor:
                    held !== undefined
                      ? `holds role ${held}`
                      : `claims role ${roleTopicFollows.role()?.role}`,
                }
              );
            },
            sharedInterestTurns,
            saves
          );
        }
        case EnvoyToolOperation.listInterests: {
          if (vars.sessionID === "" && (await isSubagent(context))) {
            const topics = [...subagentTopicTarget.topics.keys()];
            return toolSuccess(JSON.stringify({ topics }, null, 2), {
              interests: topics.map((topic) => ({ topic, source: "live" })),
            });
          }
          const beside = program && (await programFor(context));
          if (beside !== undefined) {
            const { session, topics, ...row } = await beside.session(signal);
            return toolSuccess(
              JSON.stringify(
                { session_id: session, ...row, topics: topics.map(({ topic }) => topic) },
                null,
                2
              ),
              { interests: topics }
            );
          }
          await nativeOf(vars)?.registry.sync();
          const listed = vars.sessionID;
          const registry = await sessionRegistry().getInterest(listed);
          if (vars.sessionID !== listed)
            throw new LoggableError("the session changed while its topics were read");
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
              interests: [...interests].map(([topic, source]) => ({
                topic,
                source,
              })),
            }
          );
        }
        case EnvoyToolOperation.inbox: {
          const beside = program && (await programFor(context));
          const deliveries = beside === undefined ? inbox.deliveries() : await beside.inbox(signal);
          return toolSuccess(JSON.stringify(deliveries, null, 2), { count: deliveries.length });
        }
        case EnvoyToolOperation.send: {
          const targetSessionID = stringFor(parameters, "session_id");
          const idempotencyKey = parameters.idempotency_key;
          const result = await client.send({
            sourceSessionID: await replyAddress(context, "", undefined, signal),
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
          const published = publishConfirmationText(result, {
            senderNamed: source !== "",
          });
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
          const beside = program && (await programFor(context));
          if (program !== undefined && beside === undefined) requireInbound();
          const target = vars.sessionID;
          let claimAdopted = false;
          const moved = await registrationState.roleMoves.run(
            async (handle) => {
              refuseClaimWhileStopping(role);
              handle.actFor(target);
              requireSessionRoleFor(target, role);
              refuseLegionRoleMove(target, role);
              const held = registrationState.heldRole();
              const moving = held !== undefined && listenerRoleKey(held) !== listenerRoleKey(role);
              const bound = registrationState.pluginRoleSubjects();
              if (moving && bound.length > 0) {
                throw new Error(
                  `This session holds role ${held}, and ${bound.join(", ")} lasts only while it does; envoy_role_set does not move it to ${role}`
                );
              }
              if (beside !== undefined) {
                const taken = await beside.takeRole(role, signal);
                await handle.claimRole(role);
                return { released: taken.released, warnings: taken.warnings, following: [] };
              }
              const claimed = await claimNotedRole(handle, target, role);
              return { ...claimed, following: roleTopicFollows.subjects() };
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
          return toolSuccess(
            [
              heldRoleText(role, released),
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
          const native = nativeOf(vars)?.registry;
          const name = stringFor(parameters, "role");
          const note = native?.claimUnderWay(name);
          if (note !== undefined) {
            const claim = { role: name, note };
            return toolSuccess(JSON.stringify(claim, null, 2), claim);
          }
          const role = await (native ?? client).getRole(name);
          const held = { ...role, holder_state: holderStateOf(role) };
          return toolSuccess(JSON.stringify(held, null, 2), held);
        }
        case EnvoyToolOperation.whoami: {
          const inSubagent = await isSubagent(context);
          const address = await replyAddress(context, "", inSubagent, signal);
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
          const listed = JSON.stringify(result, null, 2);
          const text = nativeOf(vars) === undefined ? listed : `${listed}\n\n${LIST_HAS_GAPS}`;
          return toolSuccess(text, {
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

function subscribedTopics(answer: SubscribeAnswer, { isLate }: FollowSaves): ToolResult {
  const { added, already, refused, warnings, registration_error: error } = answer;
  const lines =
    error === undefined
      ? [`Subscribed: ${added.join(", ") || "(none new)"}`]
      : [
          `Could not register subscriptions: ${error}`,
          ...(added.length === 0 ? [] : [`To register at the next try: ${added.join(", ")}`]),
        ];
  if (already.length > 0) lines.push(`Already subscribed: ${already.join(", ")}`);
  if (refused.length > 0) {
    const topics = refused.map(({ topic, reason }) => `${topic} (${reason})`);
    lines.push(`Refused by the listener for this session's projects: ${topics.join(", ")}`);
  }
  if (warnings.length > 0) lines.push(`Warnings: ${warnings.join("; ")}`);
  if (isLate) lines.push(FOLLOW_NOT_SAVED);
  return toolSuccess(lines.join("\n"), { ...answer, ...(isLate && { saved: false }) });
}

const FOLLOWED_TOPICS_NOT_READ =
  "Envoy has not answered yet which topics this session follows. A topic that you named ends once it has answered. A topic that you did not name can still be followed afterwards: unsubscribe from it again later.";

function unsubscribedTopics(
  answer: UnsubscribeAnswer,
  { isLate }: FollowSaves,
  keeps?: { readonly inbox: string; readonly lastsFor: string }
): ToolResult {
  const { removed, kept, warnings = [], registration_error: error } = answer;
  const lines = [`Unsubscribed: ${removed.join(", ") || "(none)"}`];
  const forRole = kept.filter((topic) => topic !== keeps?.inbox);
  if (forRole.length < kept.length) lines.push(`Kept (this session's own inbox): ${keeps?.inbox}`);
  if (forRole.length > 0) {
    lines.push(`Kept (they last while this session ${keeps?.lastsFor}): ${forRole.join(", ")}`);
  }
  if (warnings.length > 0) lines.push(`Warnings: ${warnings.join("; ")}`);
  if (error !== undefined) lines.push(`Could not register the removal: ${error}`);
  if (isLate) lines.push(FOLLOW_NOT_SAVED);
  return toolSuccess(lines.join("\n"), { ...answer, ...(isLate && { saved: false }) });
}
