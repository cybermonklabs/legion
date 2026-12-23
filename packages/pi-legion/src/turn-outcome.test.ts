import { expect, test } from "bun:test";
import type { AgentEndEvent } from "@legion/pi-shared/pi-types";
import { settled } from "@legion/test-fixtures/wait";
import { clean, rig, SESSION } from "../test/turn-outcome-test-rig";

const toolCall = () => ({ type: "toolCall", id: "call_1", name: "bash", arguments: {} });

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

test("overlapping reports take their numbers in the order the turns ended", async () => {
  const classifierEntered = Promise.withResolvers<void>();
  const releaseClassifier = Promise.withResolvers<boolean>();
  const { report, runStarted, posted } = rig({
    cyberPolicyRefusal: () => {
      classifierEntered.resolve();
      return releaseClassifier.promise;
    },
  });

  runStarted(SESSION);
  const refused = report(SESSION, { messages: [{ role: "assistant", stopReason: "error" }] });
  try {
    await settled("the first refusal to reach the host classifier", classifierEntered.promise);
    runStarted(SESSION);
    await report(SESSION, clean);
    expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[2, "clean"]]);
  } finally {
    releaseClassifier.resolve(false);
    await refused;
  }

  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([
    [2, "clean"],
    [1, "refused"],
  ]);
});

test("a session holding no claim reports nothing and spends no sequence", async () => {
  const { report, posted } = rig();

  await report("ses_subagent", clean);
  await report(SESSION, clean);

  expect(posted).toHaveLength(1);
  expect(posted[0]).toMatchObject({ sequence: 1 });
});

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

const step: AgentEndEvent = {
  willContinue: true,
  messages: [{ role: "assistant", stopReason: "error", errorMessage: "429 rate limit" }],
};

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

test("a refusal Oh My Pi goes on from, then an answered end, reports one clean turn", async () => {
  const { report, posted } = rig();

  await report(SESSION, step);
  await report(SESSION, clean);

  expect(posted).toHaveLength(1);
  expect(posted[0]).toMatchObject({ sequence: 1, outcome: "clean" });
  expect(posted[0]).not.toHaveProperty("message");
});

test("an answered turn the host goes on from is reported clean", async () => {
  const { report, posted } = rig();

  await report(SESSION, { ...clean, willContinue: true });

  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "clean"]]);
});

test("a refusal that waits only on a background job's result is reported", async () => {
  const { report, posted } = rig();

  await report(SESSION, { ...step, awaitingAsyncWork: true });

  expect(posted.map((body) => [body.sequence, body.outcome])).toEqual([[1, "refused"]]);
});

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

const STOPPED = "Oh My Pi ended this run with no reply and sent no provider request for it";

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

test("a run stopped before its first request whose end waits on a background job reports refused once", async () => {
  const { report, runStarted, stopPassed, posted } = rig();
  const answered = { role: "assistant", stopReason: "stop" };
  runStarted(SESSION);
  stopPassed(SESSION, answered);
  await report(SESSION, { messages: [answered] });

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
  runStarted(SESSION);
  runStarted(SESSION);
  await report(SESSION, { ...emptyStop, willContinue: true });
  const before = posted.length;

  await report(SESSION, answered);
  expect(posted).toHaveLength(before + 1);
  expect(posted.at(-1)).toMatchObject({ outcome: "clean" });
});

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

// If this test fails because it is brittle, delete it.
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

test("input that is not the daemon's prompt leaves the run it starts unprompted", async () => {
  const { report, inputArrived, runStarted, posted } = rig();

  inputArrived(SESSION, { text: "What is the CI saying?", source: "extension" });
  runStarted(SESSION);
  await report(SESSION, clean);

  expect(posted[0]).toMatchObject({ outcome: "clean", unprompted: true });
});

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

const marksCyberRefusals = async (message: unknown) =>
  typeof message === "object" &&
  message !== null &&
  "errorMessage" in message &&
  typeof message.errorMessage === "string" &&
  message.errorMessage.includes("cyber_policy");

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

/** The phase reminder's carried delivery as a take (`PhaseReminder.turnCarried`): `card` puts a
 * delivery in, as a card's start does; each take answers it once and clears it. */
function carriedSource(): {
  readonly card: (id: string) => void;
  readonly take: () => string | undefined;
  readonly takes: () => number;
} {
  let held: string | undefined;
  let takes = 0;
  return {
    card: (id) => {
      held = id;
    },
    take: () => {
      takes += 1;
      const taken = held;
      held = undefined;
      return taken;
    },
    takes: () => takes,
  };
}

// A run the phase reminder's card started carries an answered task's delivery, and the report of
// that turn's settled end names it (`carried`), so a refusal of that turn alone takes the task
// back at the daemon. Oh My Pi retries a 429 or falls back to the next model within the turn: each
// step is a run of its own whose start can come before the end it retries, and the card's start
// comes only in the first. The delivery is taken once, at the settled end, after those steps.
test("a refused unprompted turn that carried a card reports carried, after the steps Oh My Pi went on from", async () => {
  const source = carriedSource();
  const { report, runStarted, posted } = rig({ carried: source.take });

  runStarted(SESSION);
  source.card("outbox:42");
  await report(SESSION, step);
  runStarted(SESSION);
  await report(SESSION, step);
  runStarted(SESSION);
  await report(SESSION, refusedWith(429));

  expect(posted).toHaveLength(1);
  expect(posted[0]).toMatchObject({ outcome: "refused", unprompted: true, carried: "outbox:42" });
  expect(source.takes()).toBe(1);
});

// Only a settled end takes the delivery, and only an unprompted turn's report names it: a turn the
// daemon's prompt ran is judged by that prompt's result, so its report names none, and its take
// leaves nothing for the next turn; the next settled turn, which carried no card, names none.
test("a prompted turn reports no carried delivery, and the next settled turn reports none", async () => {
  const source = carriedSource();
  const { report, inputArrived, runStarted, posted } = rig({ carried: source.take });

  inputArrived(SESSION, { text: "Continue the task.", source: "rpc" });
  runStarted(SESSION);
  source.card("outbox:42");
  await report(SESSION, refusedWith(503));
  runStarted(SESSION);
  await report(SESSION, refusedWith(503));

  expect(posted).toHaveLength(2);
  for (const body of posted) expect(body).not.toHaveProperty("carried");
  expect(posted[1]).toMatchObject({ unprompted: true });
});
