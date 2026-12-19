import { HANDLED_ATTEMPT_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import type { HistoryFence } from "@legion/pi-shared/pi-types";
import { CARD_DELIVERED_ENTRY, cardTimesReducer } from "./card-age";
import { cardReadsReducer } from "./card-wake";
import { COMMAND_RECEIPT_ENTRY, commandReceiptsReducer } from "./dispatch-command-receipts";
import {
  CONSUMER_STATE,
  CONSUMER_STATE_ENTRY,
  heldNoticesReducer,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
  replayLedgerReducer,
} from "./missed-messages";
import { ANSWERS_SENT_ENTRY, answersReducer } from "./session-answers-context";
import {
  ASK_REMINDER_MESSAGE,
  BRANCH_STARTED,
  handledAttemptsReducer,
  LEGION_MANAGED,
  LEGION_MANAGED_ENTRY,
  ROLE_CLAIM_ENTRY,
  ROLE_RECORD,
} from "./session-records";
import { STOP_WITHDRAWN_ENTRY } from "./stop-withdrawn";
import {
  AGENT_STREAM_BRANCH_ENTRY,
  DISPATCH_FIRST_ENTRY,
  liveContextReducer,
  RUNTIME_CONTEXT_ENTRY,
  USER_TURN_ORIGIN_ENTRY,
  userTurnOriginsReducer,
} from "./transcript-messages";

/** Custom types read by the delivery and conversation reducers, and types older builds wrote that no reader reads. */
export const ENVOY_UNCARRIED = [
  ROLE_CLAIM_ENTRY,
  LEGION_MANAGED_ENTRY,
  ASK_REMINDER_MESSAGE,
  ENVOY_MESSAGE,
  HANDLED_ATTEMPT_ENTRY,
  COMMAND_RECEIPT_ENTRY,
  CARD_DELIVERED_ENTRY,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_STATE_ENTRY,
  REPLAY_NOTICE_ENTRY,
  CONSUMER_STATE_ENTRY,
  ANSWERS_SENT_ENTRY,
  STOP_WITHDRAWN_ENTRY,
  AGENT_STREAM_BRANCH_ENTRY,
  DISPATCH_FIRST_ENTRY,
  RUNTIME_CONTEXT_ENTRY,
  USER_TURN_ORIGIN_ENTRY,
  // Older builds wrote AskGate's verdicts and records; no reader remains, and a long session still holds them.
  "advisor-gate",
  "advisor-gate-record",
] as const;

/** The delivery and conversation reducers, using the caller's canonical history-fence error. */
export function envoySessionReducers(fence: HistoryFence) {
  return {
    role: ROLE_RECORD,
    started: BRANCH_STARTED,
    managed: LEGION_MANAGED,
    handled: handledAttemptsReducer(fence),
    commands: commandReceiptsReducer(fence),
    replay: replayLedgerReducer(fence),
    notices: heldNoticesReducer(fence),
    consumer: CONSUMER_STATE,
    cards: cardTimesReducer(fence),
    answers: answersReducer(fence),
    live: liveContextReducer(fence),
    reads: cardReadsReducer(fence),
    origins: userTurnOriginsReducer(fence),
  };
}
