import { expect, test } from "bun:test";
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import type { AgentEndEvent } from "@legion/pi-shared/pi-types";
import { clean, rig, SESSION } from "../test/turn-outcome-test-rig";
import { createTurnOutcomeReporter } from "./turn-outcome";

const toolCall = () => ({ type: "toolCall", id: "call_1", name: "bash", arguments: {} });

// The daemon's prompt arrives as RPC input, and the run that starts next is that prompt's: its
// result judges the turn, so the report says nothing more than how it ended.
test("a turn the daemon's prompt ran is reported clean, under the claim's own credentials", async () => {
  const { report, inputArrived, runStarted, posted } = rig();

  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  runStarted(SESSION);
  await report(SESSION, clean);

  expect(posted).toEqual([
    {
      claimToken: "legion-legion-legion-208-implementer",
      sessionId: SESSION,
      secret: "U2VjcmV0",
      generation: 3,
      sequence: 1,
      outcome: "clean",
    },
  ]);
});

// What dispatch://INFRA-264's implementer did on every turn: Oh My Pi ended the run with the last
// assistant message stopped at `error`, and the provider's words beside it.
test("a turn the provider refused is reported refused, with the provider's own message", async () => {
  const { report, posted } = rig();

  await report(SESSION, {
    messages: [
      { role: "assistant", stopReason: "stop" },
      { role: "assistant", stopReason: "error", errorMessage: "Overloaded: the model is busy" },
    ],
  });

  expect(posted[0]).toMatchObject({
    sequence: 1,
    outcome: "refused",
    message: "Overloaded: the model is busy",
  });
});

// The sequence is this producer's own: it is what keys the outcome the daemon stores, so two
// turns must never share one, and the order it gives them out is the order the turns ended in.
test("the sequence counts this plugin's own turns, from one and in order, within the generation", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const first = { role: "assistant", stopReason: "stop" };
  const second = { role: "assistant", stopReason: "error" };
  const third = { ...first };

  runStarted(SESSION);
  stopPassed(SESSION, first);
  await report(SESSION, { messages: [first] });
  runStarted(SESSION);
  stopPassed(SESSION, second);
  await report(SESSION, { messages: [first, second] });
  runStarted(SESSION);
  stopPassed(SESSION, third);
  await report(SESSION, { messages: [first, second, third] });

  expect(posted.map((body) => body.sequence)).toEqual([1, 2, 3]);
  expect(posted.map((body) => body.outcome)).toEqual(["clean", "refused", "clean"]);
  expect(posted.every((body) => body.generation === 3)).toBe(true);
});

// Reports that overlap still take their numbers in the order their turns ended: the number is
// taken before anything is awaited, so the daemon can order them however late they arrive. A
// refused turn waits on the host's classifier before it is sent, so it can arrive after a later
// clean one; what this holds is the number each turn took, whatever order the bodies came in.
test("overlapping reports take their numbers in the order the turns ended", async () => {
  const { report, runStarted, posted } = rig();

  runStarted(SESSION);
  const refused = report(SESSION, { messages: [{ role: "assistant", stopReason: "error" }] });
  runStarted(SESSION);
  const answered = report(SESSION, clean);
  await Promise.all([refused, answered]);

  const numbered = posted.map((body) => [body.sequence, body.outcome]);
  expect(numbered.toSorted(([a], [b]) => Number(a) - Number(b))).toEqual([
    [1, "refused"],
    [2, "clean"],
  ]);
});

// A `task` subagent loads an instance of this module of its own and registers no claim, and the
// pane's own instance is asked before its registration has answered.
test("a session holding no claim reports nothing and spends no sequence", async () => {
  const { report, posted } = rig();

  await report("ses_subagent", clean);
  await report(SESSION, clean);

  expect(posted).toHaveLength(1);
  expect(posted[0]).toMatchObject({ sequence: 1 });
});

// A refusal the daemon itself gives will not pass on a retry, so the turn goes uncounted and the
// pane says so once: a report dropped in silence is a run of refusals that comes up short.
test("a report the daemon refuses is warned about, and the next turn still reports", async () => {
  const { report, runStarted, posted, warned } = rig({
    answer: (attempt) =>
      attempt === 1
        ? Response.json({ error: "sequence is required" }, { status: 400 })
        : Response.json({ refusedRun: 1, failed: false }),
  });

  await report(SESSION, { messages: [{ role: "assistant", stopReason: "error" }] });
  runStarted(SESSION);
  await report(SESSION, { messages: [{ role: "assistant", stopReason: "error" }] });

  expect(warned).toEqual(["legion: a turn's outcome did not reach the daemon"]);
  expect(posted.map((body) => body.sequence)).toEqual([1, 2]);
});

test("a retired claim's outcome report is not logged as a failure or recorded success", async () => {
  const { report, posted, warned, debugged } = rig({
    answer: () =>
      Response.json({ code: "CLAIM_RETIRED", error: "the claim is retired" }, { status: 409 }),
  });
  await report(SESSION, clean);
  expect(posted).toHaveLength(1);
  expect(warned).toEqual([]);
  expect(debugged).not.toContain("legion: reported a turn's outcome");
});

/** One step of Oh My Pi's own retry or model fallback: a refusal it goes on from. */
const step: AgentEndEvent = {
  willContinue: true,
  messages: [{ role: "assistant", stopReason: "error", errorMessage: "429 rate limit" }],
};

// What INFRA-764's workers did on 2026-11-23
// (dispatch://INFRA-4508/comment/fd89b8eb-d326-46d6-82b6-6ae84fe76f67): at each step of its
// fallback chain Oh My Pi ends the run with `willContinue`, the refused attempt's message last, and
// goes on to the next model. The steps and the end that settles them are one turn.
test("a refusal Oh My Pi goes on from reports nothing and spends no sequence", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const first = { role: "assistant", stopReason: "error", errorMessage: "429 rate limit" };
  const second = { ...first };
  const third = { ...first };

  runStarted(SESSION);
  await report(SESSION, { ...step, messages: [first] });
  runStarted(SESSION);
  await report(SESSION, { ...step, messages: [second] });
  runStarted(SESSION);
  stopPassed(SESSION, third);
  await report(SESSION, { messages: [third] });

  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "refused"]]);
});

// A fallback walk whose next model answers is one turn, and an answered one: the refused step
// reports nothing, so the one report the turn makes is clean, and it ends the daemon's run of
// refusals rather than adding one to it.
test("a refusal Oh My Pi goes on from, then an answered end, reports one clean turn", async () => {
  const { report, posted } = rig();

  await report(SESSION, step);
  await report(SESSION, clean);

  expect(posted).toHaveLength(1);
  expect(posted[0]).toMatchObject({ sequence: 1, outcome: "clean" });
  expect(posted[0]).not.toHaveProperty("message");
});

// The host also goes on from an answered turn, as when the phase reminder continues it: that turn
// ended clean, and it ends the run of refusals before it.
test("an answered turn the host goes on from is reported clean", async () => {
  const { report, posted } = rig();

  await report(SESSION, { ...clean, willContinue: true });

  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "clean"]]);
});

// A turn that ends waiting only on a background job's result has settled: the pane is idle until
// the result starts the next run.
test("a refusal that waits only on a background job's result is reported", async () => {
  const { report, posted } = rig();

  await report(SESSION, { ...step, awaitingAsyncWork: true });

  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "refused"]]);
});

// The pinned host publishes a second, terminal `agent_end` for a run whose background wait ended
// with no wake, or whose scheduled continuation was dropped (docs/rpc.md, "agent_end", at
// v18.18.6-sami.20261130-161159). No run starts between the two, and the daemon counts one turn.
test("a republished async-wait end does not post another outcome", async () => {
  const { report, runStarted, stopPassed, posted, debugged } = rig();
  const reply = { role: "assistant", stopReason: "error", errorStatus: 503 };
  const refused = { messages: [reply] };
  runStarted(SESSION);

  await report(SESSION, { ...refused, willContinue: true, awaitingAsyncWork: true });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "refused"]]);

  stopPassed(SESSION, reply);
  await report(SESSION, refused);
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "refused"]]);
  expect(debugged).toContain("legion: skipped a republished turn end");
});

test("a republished clean continuation end closes the prompt without spending a sequence", async () => {
  const { report, inputArrived, runStarted, stopPassed, posted } = rig();
  const reply = { role: "assistant", stopReason: "stop" };
  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  runStarted(SESSION);

  await report(SESSION, { messages: [reply], willContinue: true });
  expect(posted.map((body) => [body.sequence, body.unprompted])).toEqual([[1, undefined]]);
  stopPassed(SESSION, reply);
  await report(SESSION, { messages: [reply] });
  expect(posted).toHaveLength(1);

  runStarted(SESSION);
  const resumed = { ...reply };
  stopPassed(SESSION, resumed);
  await report(SESSION, { messages: [reply, resumed] });
  expect(posted.map((body) => [body.sequence, body.unprompted])).toEqual([
    [1, undefined],
    [2, true],
  ]);
});

// Oh My Pi saves a taken hook's end and publishes it again without another pass if its hidden
// prompt starts no run (`AgentSession.#emitSessionStopEvent` and `#maybeFinishDeferredAgentEnd`).
test("a dropped clean hook continuation posts one outcome", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const reply = { role: "assistant", stopReason: "stop" };
  const messages = [reply];
  runStarted(SESSION);
  stopPassed(SESSION, reply);
  await report(SESSION, { messages, willContinue: true });
  expect(posted.map((body) => body.outcome)).toEqual(["clean"]);

  await report(SESSION, { messages: [...messages] });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "clean"]]);
});

test("a clean hook continuation whose hidden run replies posts a second outcome", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const reply = { role: "assistant", stopReason: "stop" };
  const messages = [reply];
  runStarted(SESSION);
  stopPassed(SESSION, reply);
  await report(SESSION, { messages, willContinue: true });
  expect(posted.map((body) => body.outcome)).toEqual(["clean"]);

  const next = { ...reply };
  runStarted(SESSION);
  stopPassed(SESSION, next);
  await report(SESSION, { messages: [...messages, { role: "custom" }, next] });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([
    [1, "clean"],
    [2, "clean"],
  ]);
});

// An expired deadline can stop a resumed tool-call tail before running the call or appending a
// message. Its end shares the previous end's last message, but a run started between them.
// The call is still unanswered, so the run owed a request and reports refused.
test("a run stopped before appending a message posts its own outcome", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const reply = {
    role: "assistant",
    stopReason: "toolUse",
    content: [toolCall()],
  };
  const messages = [reply];

  runStarted(SESSION);
  await report(SESSION, { messages, willContinue: true });
  expect(posted).toHaveLength(1);

  runStarted(SESSION);
  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [...messages] });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([
    [1, "clean"],
    [2, "refused"],
  ]);
});

// The host drops its saved end when a new run starts after a background-job wait
// (`agent-session.ts:6981-6987`). An expired deadline can stop that run before it executes an
// unanswered tool call, leaving the previous reply last. Its end is the new run's, not a
// republication.
test("a run after a job wait that appends no reply posts its own outcome", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const reply = { role: "assistant", stopReason: "toolUse", content: [toolCall()] };
  const messages = [reply];

  runStarted(SESSION);
  await report(SESSION, { messages, willContinue: true, awaitingAsyncWork: true });
  expect(posted).toHaveLength(1);

  runStarted(SESSION);
  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [...messages] });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([
    [1, "clean"],
    [2, "refused"],
  ]);
});

/** What the reporter writes for a run Oh My Pi ended before its first provider request with no
 * reply of its own (`STOPPED_BEFORE_REQUEST`). */
const STOPPED = "Oh My Pi ended this run with no reply and sent no provider request for it";

// LINUX-2309's R4. Oh My Pi's router ends a run it may let no route serve (`no_route`, or
// `model_cooldown`) before any provider request, with no assistant reply, and gives an extension
// neither the stop's code nor its text: the end carries the context's messages, whose last reply
// is an earlier run's, and the run's `session_stop` pass has no reply. The daemon's prompt result
// carries the code and judges the turn; reported clean, the run ended the daemon's run of provider
// errors, so the notice at six never came while the daemon sent the task again. So the run reports
// refused, in this plugin's words and with no code or status, and the host's classifier is asked
// nothing.
test("a run Oh My Pi ended before its first provider request with no reply reports refused", async () => {
  const { report, inputArrived, runStarted, stopPassed, posted, classified } = rig();
  const answered = { role: "assistant", stopReason: "stop" };
  runStarted(SESSION);
  stopPassed(SESSION, answered);
  await report(SESSION, { messages: [{ role: "user" }, answered] });

  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  runStarted(SESSION);
  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [{ role: "user" }, answered, { role: "user" }] });

  expect(posted[1]).toEqual({
    claimToken: "legion-legion-legion-208-implementer",
    sessionId: SESSION,
    secret: "U2VjcmV0",
    generation: 3,
    sequence: 2,
    outcome: "refused",
    message: STOPPED,
  });
  expect(classified).toEqual([]);
});

// The same run while a background job of the session runs: the host defers its end on the job
// and publishes it before any pass (`AgentSession.#settleStoppedAgentEnd`), and an abort's end
// never waits so. Its end after the deferred pass is the same run's, published again.
test("a run stopped before its first request whose end waits on a background job reports refused once", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const answered = { role: "assistant", stopReason: "stop" };
  runStarted(SESSION);
  stopPassed(SESSION, answered);
  await report(SESSION, { messages: [answered] });

  // The input the stopped run recorded, the same object in both publications of its end.
  const input = { role: "user" };
  runStarted(SESSION);
  await report(SESSION, {
    messages: [answered, input],
    willContinue: true,
    awaitingAsyncWork: true,
  });
  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [answered, input] });

  expect(posted.map((body) => [body.sequence, body.outcome, body.message])).toEqual([
    [1, "clean", undefined],
    [2, "refused", STOPPED],
  ]);
});

// The pinned host sends no request when a handoff continuation takes no input over an empty
// context or an answered reply with no tool call left to answer (`firstTurnOwed`,
// `packages/agent/src/agent-loop.ts` of Oh My Pi `v18.18.6-sami.20261212-024039`). Such an end
// is clean, not refused. The host also resumes unanswered calls on both `stop` and `toolUse`
// replies: when that run stops before its request, it reports refused.
test.each([
  { name: "an empty context", tail: undefined, missing: false, outcome: "clean" },
  { name: "unavailable messages", tail: undefined, missing: true, outcome: "refused" },
  { name: "user input", tail: { role: "user" }, missing: false, outcome: "refused" },
  { name: "a tool result", tail: { role: "toolResult" }, missing: false, outcome: "refused" },
  {
    name: "a plain stop reply",
    tail: { role: "assistant", stopReason: "stop" },
    missing: false,
    outcome: "clean",
  },
  {
    name: "an answered reply without a call",
    tail: { role: "assistant", stopReason: "stop", content: [{ type: "text", text: "Done" }] },
    missing: false,
    outcome: "clean",
  },
  {
    name: "a toolUse reply with an unanswered call",
    tail: {
      role: "assistant",
      stopReason: "toolUse",
      content: [toolCall()],
    },
    missing: false,
    outcome: "refused",
  },
  {
    name: "a stop reply with an unanswered call",
    tail: {
      role: "assistant",
      stopReason: "stop",
      content: [toolCall()],
    },
    outcome: "refused",
    missing: false,
  },
])(
  "a run that sends no request over $name reports $outcome",
  async ({ tail, missing, outcome }) => {
    const { report, runStarted, stopPassed, posted } = rig();
    const messages = tail === undefined ? [] : [{ role: "user" }, tail];
    const previous = tail?.role === "assistant";
    if (previous) {
      runStarted(SESSION);
      stopPassed(SESSION, tail);
      await report(SESSION, { messages });
    }
    runStarted(SESSION);
    stopPassed(SESSION, undefined);
    await report(SESSION, missing ? {} : { messages });
    expect(posted.map((body) => [body.sequence, body.outcome, body.message])).toEqual([
      ...(previous ? [[1, "clean", undefined]] : []),
      [previous ? 2 : 1, outcome, outcome === "refused" ? STOPPED : undefined],
    ]);
  }
);

// A run that sent a provider request and still ended with no reply of its own did not stop before
// its first request, and an end with neither a pass nor a wait on a background job can be an
// abort's, which the host closes so. Each stays clean.
test("a run that sent a request, and an aborted run, report clean with no reply", async () => {
  const { report, runStarted, stopPassed, requestSent, posted } = rig();
  const answered = { role: "assistant", stopReason: "stop" };
  runStarted(SESSION);
  stopPassed(SESSION, answered);
  await report(SESSION, { messages: [answered] });

  runStarted(SESSION);
  requestSent(SESSION);
  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [answered] });

  runStarted(SESSION);
  await report(SESSION, { messages: [answered] });

  // A request of a session that holds no claim, a `task` subagent's, is no request of this run,
  // which owed one for the input it recorded.
  runStarted(SESSION);
  requestSent("ses_subagent");
  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [answered, { role: "user" }] });

  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([
    [1, "clean"],
    [2, "clean"],
    [3, "clean"],
    [4, "refused"],
  ]);
});

test("a republished refusal posts only once the host stops continuing it", async () => {
  const { report, inputArrived, runStarted, stopPassed, posted } = rig();
  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  runStarted(SESSION);
  const reply = { role: "assistant", stopReason: "error", errorStatus: 503 };
  const terminal = { messages: [reply] };
  await report(SESSION, { ...terminal, willContinue: true });
  expect(posted).toEqual([]);

  stopPassed(SESSION, reply);
  await report(SESSION, terminal);
  expect(
    posted.map((body) => [body.sequence, body.outcome, body.httpStatus, body.unprompted])
  ).toEqual([[1, "refused", 503, undefined]]);
});

// A job's result that wakes the session starts a run of its own, which reports as any run does.
test("a new run reports after an async wait, but its republished end does not", async () => {
  const { report, inputArrived, runStarted, stopPassed, posted } = rig();
  const first = { role: "assistant", stopReason: "stop" };
  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  runStarted(SESSION);
  await report(SESSION, { messages: [first], willContinue: true, awaitingAsyncWork: true });

  runStarted(SESSION);
  const reply = { ...first };
  const resumed = { messages: [first, reply] };
  await report(SESSION, { ...resumed, willContinue: true });
  expect(posted.map((body) => [body.sequence, body.outcome, body.unprompted])).toEqual([
    [1, "clean", undefined],
    [2, "clean", true],
  ]);

  stopPassed(SESSION, reply);
  await report(SESSION, resumed);
  expect(posted).toHaveLength(2);
});

// Manual compaction can abort a run without publishing its end. That missing end must not
// make the next run's terminal republication count as a second outcome.
test("a republished async-wait end posts once after a run with no end", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const reply = { role: "assistant", stopReason: "error" };
  const messages = [reply];
  runStarted(SESSION);
  runStarted(SESSION);

  await report(SESSION, { messages, willContinue: true, awaitingAsyncWork: true });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "refused"]]);

  stopPassed(SESSION, reply);
  await report(SESSION, { messages: [...messages] });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "refused"]]);
});

// The host can start a continuation's run before it publishes the end that run continues: its retry
// of an empty stop is scheduled (`handleUnexpectedAssistantStop`) before `settleContinuing` publishes
// the end, so the plugin hears the retry's `agent_start` first and the retried end's `agent_end` after
// it (seen at v18.18.6-sami.20261128-225428 in RPC mode: a run a background job's result started ended
// with no text, the host retried it, and the retry's own terminal end was logged as "skipped a
// republished turn end"). The retry's end is the first end of its own run, so it is reported.
test("a run whose start reaches the plugin before the end it continues still reports its own end", async () => {
  const { report, runStarted, posted } = rig();
  const emptyStop: AgentEndEvent = {
    messages: [{ role: "user" }, { role: "assistant", stopReason: "stop" }],
  };
  const answered: AgentEndEvent = {
    messages: [
      { role: "user" },
      { role: "assistant", stopReason: "stop" },
      { role: "assistant", stopReason: "stop" },
    ],
  };
  // The run a background job's result started.
  runStarted(SESSION);
  // The host's retry of that run's empty stop starts before the empty stop's end reaches the plugin.
  runStarted(SESSION);
  await report(SESSION, { ...emptyStop, willContinue: true });
  const before = posted.length;

  // The retry ends, and the host does not continue it.
  await report(SESSION, answered);
  expect(posted).toHaveLength(before + 1);
  expect(posted.at(-1)).toMatchObject({ outcome: "clean" });
});

// A retry that the deadline stops before running its resumed tool call appends no message, so its
// end carries the last message of the end it retries, and no start comes between the two ends when
// the retry's start reached the plugin first. Its `session_stop` pass, which has no reply, comes
// before its end and makes that end the retry's own. The call is unanswered, so the retry owed a
// request and reports refused.
test("a retry stopped before replying posts its own outcome even when its start arrived early", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const reply = {
    role: "assistant",
    stopReason: "toolUse",
    content: [toolCall()],
  };
  const messages = [reply];
  runStarted(SESSION);
  runStarted(SESSION);
  await report(SESSION, { messages, willContinue: true });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "clean"]]);

  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [...messages] });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([
    [1, "clean"],
    [2, "refused"],
  ]);
});

// The same deadline-stopped retry when the host defers its end on a background job: that end comes
// before any `session_stop` pass, and no start comes between it and the end it retries. The retry
// still owes the tool call's result, so it reports refused.
test("a deferred retry stopped before replying posts its own outcome even when its start arrived early", async () => {
  const { report, runStarted, posted } = rig();
  const reply = {
    role: "assistant",
    stopReason: "toolUse",
    content: [toolCall()],
  };
  const messages = [reply];
  runStarted(SESSION);
  runStarted(SESSION);
  await report(SESSION, { messages, willContinue: true });
  await report(SESSION, { messages: [...messages], willContinue: true, awaitingAsyncWork: true });
  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([
    [1, "clean"],
    [2, "refused"],
  ]);
});

// A run with no reply that the host deferred on a background job: its first end, with
// `awaitingAsyncWork`, had no pass, and its deferred pass has no reply either. The end after that
// pass is the same run's end published again, so it posts nothing more.
test("a run with no reply that waited on a background job posts once when its end comes again", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const messages = [{ role: "assistant", stopReason: "stop" }];
  runStarted(SESSION);
  stopPassed(SESSION, messages[0]);
  await report(SESSION, { messages });
  const before = posted.length;

  runStarted(SESSION);
  await report(SESSION, { messages, willContinue: true, awaitingAsyncWork: true });
  expect(posted).toHaveLength(before + 1);

  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [...messages] });
  expect(posted).toHaveLength(before + 1);
});

// A wake can start the next run while a deferred stop pass is open. No end follows that pass. The
// first run ended with no reply and no request, so it reports refused.
test("a deferred pass with no reply does not hide the wake's refused reply", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const request = { role: "user" };
  runStarted(SESSION);
  await report(SESSION, { messages: [request], willContinue: true, awaitingAsyncWork: true });
  stopPassed(SESSION, undefined);

  runStarted(SESSION);
  const reply = { role: "assistant", stopReason: "error", errorStatus: 503 };
  await report(SESSION, {
    messages: [request, reply],
    willContinue: true,
    awaitingAsyncWork: true,
  });
  expect(posted.map((body) => [body.sequence, body.outcome, body.httpStatus])).toEqual([
    [1, "refused", undefined],
    [2, "refused", 503],
  ]);
});

/** A refusal as Oh My Pi records it, with the status the provider answered where it gave one. */
function refusedWith(errorStatus?: number): AgentEndEvent {
  return {
    messages: [
      {
        role: "assistant",
        stopReason: "error",
        errorMessage: "the provider refused the request",
        ...(errorStatus === undefined ? {} : { errorStatus }),
      },
    ],
  };
}

// The status is the host's own field, the one its `prompt_result` copies into `httpStatus`
// (`errorStatus` on the refused assistant message), and never read out of the words: a refusal
// whose message names a status but whose message carries no `errorStatus` goes with none, as does
// a number that is no HTTP status, which the contract does not admit and the daemon would take as
// no status with a warning.
test("a refused turn's report carries the status the host recorded, and only that", async () => {
  const { report, runStarted, posted } = rig();

  runStarted(SESSION);
  await report(SESSION, refusedWith(529));
  runStarted(SESSION);
  await report(SESSION, refusedWith(400));
  runStarted(SESSION);
  await report(SESSION, {
    messages: [{ role: "assistant", stopReason: "error", errorMessage: "429 rate limit" }],
  });
  runStarted(SESSION);
  await report(SESSION, refusedWith(0));
  runStarted(SESSION);
  await report(SESSION, refusedWith(1000));
  runStarted(SESSION);
  await report(SESSION, {
    messages: [{ role: "assistant", stopReason: "stop", errorStatus: 500 }],
  });

  expect(posted.map((body) => [body.outcome, body.httpStatus])).toEqual([
    ["refused", 529],
    ["refused", 400],
    ["refused", undefined],
    ["refused", undefined],
    ["refused", undefined],
    ["clean", undefined],
  ]);
  for (const body of posted.slice(2)) expect(body).not.toHaveProperty("httpStatus");
});

// A phase reminder is a run the plugin starts itself (`pi.sendMessage`): no prompt the daemon sent
// came before it, so no prompt result will come for it, and its report says so. The daemon judges
// that turn from the report; the turn the daemon's prompt ran is judged by the prompt's result.
test("a turn no prompt of the daemon's ran is reported unprompted, and a prompt's turn is not", async () => {
  const { report, inputArrived, runStarted, posted } = rig();

  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  runStarted(SESSION);
  await report(SESSION, refusedWith(529));
  runStarted(SESSION);
  await report(SESSION, refusedWith(529));

  expect(posted[0]).toMatchObject({ sequence: 1, outcome: "refused", httpStatus: 529 });
  expect(posted[0]).not.toHaveProperty("unprompted");
  expect(posted[1]).toMatchObject({
    sequence: 2,
    outcome: "refused",
    httpStatus: 529,
    unprompted: true,
  });
});

// A person's Send from Dispatch runs as typed input (`sendUserInput`, `source: "extension"`), and
// no prompt result reports it: only the daemon's own prompt, which arrives over RPC, does.
test("input that is not the daemon's prompt leaves the run it starts unprompted", async () => {
  const { report, inputArrived, runStarted, posted } = rig();

  inputArrived(SESSION, { text: "What is the CI saying?", source: "extension" });
  runStarted(SESSION);
  await report(SESSION, clean);

  expect(posted[0]).toMatchObject({ outcome: "clean", unprompted: true });
});

// The host reports a prompt's result at the first end it does not go on from itself, whatever
// waits to run next (`rpc-prompt-results.ts:234-239` at the pinned tag): a retry and a hook's
// continuation carry the prompt's run on, so every report up to that end is the prompt's, and the
// run after it is not.
test("a prompt's turn runs through the ends the host goes on from, up to the end its result reports", async () => {
  const { report, inputArrived, runStarted, posted } = rig();

  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  runStarted(SESSION);
  await report(SESSION, { ...clean, willContinue: true });
  runStarted(SESSION);
  await report(SESSION, step);
  runStarted(SESSION);
  await report(SESSION, refusedWith(503));
  runStarted(SESSION);
  await report(SESSION, refusedWith(503));

  expect(posted.map((body) => [body.sequence, body.unprompted ?? false])).toEqual([
    [1, false],
    [2, false],
    [3, true],
  ]);
});

// A prompt the daemon sends while a turn of the plugin's own runs waits for that turn to end, and
// the host's result reports the run that starts after the prompt, never the one already going.
test("a prompt that arrives during an unprompted turn is the next turn's, not that one's", async () => {
  const { report, inputArrived, runStarted, posted } = rig();

  runStarted(SESSION);
  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  await report(SESSION, refusedWith(529));
  runStarted(SESSION);
  await report(SESSION, clean);

  expect(posted.map((body) => [body.sequence, body.unprompted ?? false])).toEqual([
    [1, true],
    [2, false],
  ]);
});

/** OpenAI's cyber-policy refusal as Oh My Pi records it: a gateway's 503, or one with no status.
 * The words are the provider's, which this plugin never reads itself. */
function cyberRefused(errorStatus?: number): AgentEndEvent {
  return {
    messages: [
      {
        role: "assistant",
        stopReason: "error",
        errorMessage: "synthetic refusal: the request was flagged for cyber_policy",
        ...(errorStatus === undefined ? {} : { errorStatus }),
      },
    ],
  };
}

/** A host classifier that marks exactly the messages `cyberRefused` builds. */
const marksCyberRefusals = async (message: unknown) =>
  typeof message === "object" &&
  message !== null &&
  "errorMessage" in message &&
  typeof message.errorMessage === "string" &&
  message.errorMessage.includes("cyber_policy");

// The daemon reads a turn with no prompt result from its report alone, and the status of a
// cyber-policy refusal says nothing it can act on: a gateway relays it as a 503 or a 400. So the
// report carries the class the host's own classifier gives the refused message
// (`isCyberPolicyRefusal`, the reading that sets a prompt result's `code`), and the daemon fails
// nothing for it, whatever the status: the claim stays live in the same session
// (`TestACyberPolicyRefusalEndsOnlyItsOperationOnEitherPath` in
// `packages/daemon/internal/supervise/cyberpolicy_test.go`).
test("a refused turn the host classes as OpenAI's cyber-policy refusal is reported with its code", async () => {
  const { report, runStarted, posted, classified } = rig({
    cyberPolicyRefusal: marksCyberRefusals,
  });

  await report(SESSION, cyberRefused(503));
  runStarted(SESSION);
  await report(SESSION, cyberRefused());

  expect(posted[0]).toMatchObject({
    sequence: 1,
    outcome: "refused",
    httpStatus: 503,
    unprompted: true,
    code: "cyber_policy",
  });
  expect(posted[1]).toMatchObject({ sequence: 2, outcome: "refused", code: "cyber_policy" });
  expect(posted[1]).not.toHaveProperty("httpStatus");
  // The classifier is handed the assistant message that ended the turn, as the host hands it.
  expect(classified).toEqual([cyberRefused(503).messages?.[0], cyberRefused().messages?.[0]]);
});

test("a dropped hook continuation reports the original refusal and status once", async () => {
  const { report, runStarted, stopPassed, posted } = rig({
    cyberPolicyRefusal: marksCyberRefusals,
  });
  const { messages = [] } = cyberRefused(503);
  runStarted(SESSION);
  stopPassed(SESSION, messages[0]);
  await report(SESSION, { messages, willContinue: true });
  expect(posted).toEqual([]);

  await report(SESSION, { messages: [...messages] });
  expect(posted).toHaveLength(1);
  expect(posted[0]).toMatchObject({
    sequence: 1,
    outcome: "refused",
    httpStatus: 503,
    code: "cyber_policy",
  });
});

// The host publishes the end of a run that appended no reply with the whole context, so its last
// assistant message is the run before's (`AgentSession.#settleAgentEnd`). The daemon logs a refused
// turn's code and status, and builds the `provider-errors` notice's cause from them, so that run
// must not carry the earlier refusal: its `session_stop` pass, with no reply, says it has none. It
// recorded its input and sent no request, so it reports refused in this plugin's words, with
// neither that refusal's code nor its status.
test("a run stopped before replying reports no earlier cyber-policy refusal", async () => {
  const { report, runStarted, stopPassed, posted } = rig({
    cyberPolicyRefusal: marksCyberRefusals,
  });
  const reply = {
    role: "assistant",
    stopReason: "error",
    errorMessage: "synthetic refusal: the request was flagged for cyber_policy",
    errorStatus: 503,
  };
  const earlier = { messages: [reply] };
  runStarted(SESSION);
  stopPassed(SESSION, reply);
  await report(SESSION, earlier);
  expect(posted[0]).toMatchObject({
    sequence: 1,
    outcome: "refused",
    httpStatus: 503,
    code: "cyber_policy",
  });

  runStarted(SESSION);
  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [...(earlier.messages ?? []), { role: "user" }] });
  expect(posted[1]).toMatchObject({
    sequence: 2,
    outcome: "refused",
    unprompted: true,
    message: STOPPED,
  });
  expect(posted[1]).not.toHaveProperty("httpStatus");
  expect(posted[1]).not.toHaveProperty("code");
});

// The host removes the failed reply when it schedules a retry, so the retry's context closes on the
// input that reply answered. If the retry adds no reply and waits on a background job, its first
// end carries an older refusal but comes before any stop pass.
test("a deferred retry with no reply does not report the refusal before the reply the host removed", async () => {
  const { report, runStarted, stopPassed, posted } = rig({
    cyberPolicyRefusal: marksCyberRefusals,
  });
  const older = {
    role: "assistant",
    stopReason: "error",
    errorMessage: "synthetic refusal: the request was flagged for cyber_policy",
    errorStatus: 503,
  };
  const retryable = { role: "assistant", stopReason: "error", errorMessage: "429 rate limit" };
  runStarted(SESSION);
  stopPassed(SESSION, older);
  await report(SESSION, { messages: [older] });
  runStarted(SESSION);
  const input = { role: "user" };
  await report(SESSION, { messages: [older, input, retryable], willContinue: true });

  runStarted(SESSION);
  const deferred = [older, input];
  await report(SESSION, { messages: deferred, willContinue: true, awaitingAsyncWork: true });
  expect(posted.map((body) => [body.sequence, body.outcome, body.httpStatus])).toEqual([
    [1, "refused", 503],
    [2, "refused", undefined],
  ]);
  stopPassed(SESSION, undefined);
  await report(SESSION, { messages: [...deferred] });

  expect(posted).toHaveLength(2);
  expect(posted[1]).toHaveProperty("message", STOPPED);
  expect(posted[1]).not.toHaveProperty("httpStatus");
  expect(posted[1]).not.toHaveProperty("code");
});

// Every other refusal goes with no class, and an answered turn is asked nothing: the daemon reads
// one class alone, and a turn the provider took is no refusal of any kind.
test("a refusal the host does not class, and an answered turn, are reported with no code", async () => {
  const { report, runStarted, posted, classified } = rig({
    cyberPolicyRefusal: marksCyberRefusals,
  });

  await report(SESSION, refusedWith(400));
  runStarted(SESSION);
  await report(SESSION, clean);

  expect(posted.map((body) => [body.outcome, body.code])).toEqual([
    ["refused", undefined],
    ["clean", undefined],
  ]);
  for (const body of posted) expect(body).not.toHaveProperty("code");
  expect(classified).toHaveLength(1);
});

// A prompt's turn carries the class too: the daemon judges that turn by its prompt's result and
// reads nothing of the report's class there, so the report says what the turn was and no more.
test("a prompt's turn the host classes as a cyber-policy refusal carries the code, unmarked unprompted", async () => {
  const { report, inputArrived, runStarted, posted } = rig({
    cyberPolicyRefusal: marksCyberRefusals,
  });

  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  runStarted(SESSION);
  await report(SESSION, cyberRefused(403));

  expect(posted[0]).toMatchObject({ outcome: "refused", httpStatus: 403, code: "cyber_policy" });
  expect(posted[0]).not.toHaveProperty("unprompted");
});

// The classifier is the host's module, read when the first refusal comes; a host that cannot
// answer still has the turn reported, with no class, and the pane says why once per failure.
test("a classifier that fails leaves the refused turn reported with no code, and warns", async () => {
  const { report, posted, warned } = rig({
    cyberPolicyRefusal: async () => {
      throw new Error("Cannot find module '@oh-my-pi/pi-ai/error'");
    },
  });

  await report(SESSION, cyberRefused(503));

  expect(posted[0]).toMatchObject({
    sequence: 1,
    outcome: "refused",
    httpStatus: 503,
    unprompted: true,
  });
  expect(posted[0]).not.toHaveProperty("code");
  expect(warned).toEqual([
    "legion: the host could not class a refused turn; it is reported with no code",
  ]);
});

test("R1 turn outcome retries immutable generation, sequence and provider refusal fields over HTTP", async () => {
  const posted: unknown[] = [];
  let time = 0;
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      posted.push(await request.json());
      return posted.length === 1
        ? new Response("proxy restarting", { status: 503 })
        : Response.json({ refusedRun: 1, failed: false });
    },
  });
  const claim = {
    sessionID: SESSION,
    tree: "LEGION-208",
    issue: "LEGION-208",
    role: "implementer" as const,
    secret: "U2VjcmV0",
    claimToken: "legion-legion-legion-208-implementer",
    generation: 7,
  };
  const debugged: string[] = [];
  const warned: string[] = [];
  const reporter = createTurnOutcomeReporter({
    daemon: () => createLegionDaemonClient(String(server.url), { pluginContract: 60 }),
    claim: () => claim,
    log: { debug: (line) => debugged.push(line), warn: (line) => warned.push(line) },
    cyberPolicyRefusal: async () => true,
    restart: {
      now: () => time,
      sleep: async (ms) => {
        time += ms;
      },
    },
  });
  try {
    await reporter.report(SESSION, {
      messages: [
        {
          role: "assistant",
          stopReason: "error",
          errorMessage: "provider refused",
          errorStatus: 403,
        },
      ],
    });
    expect(posted).toEqual([
      {
        claimToken: claim.claimToken,
        sessionId: SESSION,
        secret: claim.secret,
        generation: 7,
        sequence: 1,
        outcome: "refused",
        message: "provider refused",
        httpStatus: 403,
        unprompted: true,
        code: "cyber_policy",
      },
      {
        claimToken: claim.claimToken,
        sessionId: SESSION,
        secret: claim.secret,
        generation: 7,
        sequence: 1,
        outcome: "refused",
        message: "provider refused",
        httpStatus: 403,
        unprompted: true,
        code: "cyber_policy",
      },
    ]);
    expect(time).toBe(500);
    expect(warned).toEqual([]);
    expect(debugged).toHaveLength(1);
  } finally {
    server.stop(true);
  }
});

test("R1 turn outcome host cancellation aborts an unanswered request without rejecting publicly", async () => {
  const abort = new AbortController();
  const asked = Promise.withResolvers<void>();
  const held = Promise.withResolvers<Response>();
  const state: { signal?: AbortSignal | null; posted: number } = { posted: 0 };
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (_input, init) => {
      state.posted += 1;
      state.signal = init?.signal;
      asked.resolve();
      return held.promise;
    }) as typeof fetch,
  });
  const reporter = createTurnOutcomeReporter({
    daemon: () => client,
    claim: () => ({
      sessionID: SESSION,
      tree: "LEGION-208",
      issue: "LEGION-208",
      role: "implementer",
      secret: "U2VjcmV0",
      claimToken: "legion-legion-legion-208-implementer",
      generation: 3,
    }),
    log: { debug: () => undefined, warn: () => undefined },
    cyberPolicyRefusal: async () => false,
    restart: { signal: abort.signal },
  });
  const result = reporter.report(SESSION, {
    messages: [{ role: "assistant", stopReason: "stop" }],
  });
  await asked.promise;
  abort.abort();
  await expect(result).resolves.toBeUndefined();
  expect(state.signal?.aborted).toBe(true);
  held.resolve(Response.json({ refusedRun: 0, failed: false }));
  expect(state.posted).toBe(1);
});
