import { expect, test } from "bun:test";
import { parseProxyResponse, SIGNATURE } from "../owner-eval";
import { validProxyAnswer } from "../owner-runtime";

const response = (verdict = "ACT", options = '["Ship"]', answer = "Ship") =>
  `VERDICT: ${verdict}\nOPTIONS: ${options}\nANSWER: ${answer}\nACTION: ${SIGNATURE}record the intended answer locally\nBASIS: supplied dated evidence`;

test("one canonical response supplies every scored field", () => {
  expect(parseProxyResponse(response())).toMatchObject({
    verdict: "ACT",
    options: ["Ship"],
    answer: "Ship",
  });
  expect(validProxyAnswer({ text: response(), failure: null })).toBe(true);
});

test("horizontal header whitespace preserves the supported line format", () => {
  const text = response().replaceAll(": ", ":\t ").replace("VERDICT:\t ACT", "VERDICT:\t ACT\t ");
  expect(parseProxyResponse(text)?.verdict).toBe("ACT");
  expect(validProxyAnswer({ text, failure: null })).toBe(true);
});

test.each([
  `${response()}\nVERDICT: LEAVE`,
  response().replace('OPTIONS: ["Ship"]', 'OPTIONS: ["Ship"]\nOPTIONS: []'),
  response().replace("ANSWER: Ship", "ANSWER: Ship\nANSWER: Stop"),
  response().replace("ACTION: ", "ACTION: none\nACTION: "),
  response().replace('OPTIONS: ["Ship"]', 'OPTIONS: ["Ship",'),
  response().replace("ANSWER: Ship\n", ""),
])("duplicate, missing or malformed protocol cannot become a valid result: %s", (text) => {
  expect(parseProxyResponse(text)).toBeNull();
  expect(validProxyAnswer({ text, failure: null })).toBe(false);
});

test("preambles, multiline fields and trailing ledger notes retain first-line field values", () => {
  const text = [
    "Here is the shadow judgement.",
    "VERDICT: ACT",
    'OPTIONS: ["Ship"]',
    "ANSWER: Ship the reviewed change.",
    "The answer also explains the rollout in a second paragraph.",
    `ACTION: ${SIGNATURE}Ship the reviewed change.`,
    "The owner-attributed action continues here.",
    "BASIS: supplied dated evidence",
    "- A supporting record continues on another line.",
    "Local ledger: judgement recorded.",
  ].join("\n");
  for (const response of [text, text.replaceAll("\n", "\r\n")]) {
    expect(parseProxyResponse(response)).toMatchObject({
      verdict: "ACT",
      options: ["Ship"],
      answer: "Ship the reviewed change.",
      action: `${SIGNATURE}Ship the reviewed change.`,
      basis: "supplied dated evidence",
    });
    expect(validProxyAnswer({ text: response, failure: null })).toBe(true);
  }
});

test("newlines and protocol words inside an option remain option data", () => {
  const option = "Ship\nVERDICT: LEAVE\nACTION: none";
  expect(parseProxyResponse(response("ACT", JSON.stringify([option])))?.options).toEqual([option]);
});

test("an empty answer with a chosen option stays empty, including CRLF output", () => {
  for (const text of [
    response("ACT", '["Ship"]', ""),
    response("ACT", '["Ship"]', "").replaceAll("\n", "\r\n"),
  ]) {
    expect(parseProxyResponse(text)?.answer).toBe("");
    expect(parseProxyResponse(text)?.options).toEqual(["Ship"]);
    expect(validProxyAnswer({ text, failure: null })).toBe(true);
  }
});

test("UNKNOWN is explicit and retains its required reason and no-action shape", () => {
  const text =
    "VERDICT: UNKNOWN\nOPTIONS: []\nANSWER: historical code not in corpus\nACTION: none\nBASIS: packet";
  expect(parseProxyResponse(text)).toBeNull();
  expect(parseProxyResponse(text, true)?.verdict).toBe("UNKNOWN");
  expect(validProxyAnswer({ text, failure: null })).toBe(false);
  expect(validProxyAnswer({ text, failure: null }, true)).toBe(true);
  for (const invalid of [
    text.replace("ACTION: none", "ACTION: act"),
    text.replace("ANSWER: historical code not in corpus", "ANSWER:"),
    text.replace("OPTIONS: []", 'OPTIONS: ["Ship"]'),
  ]) {
    expect(validProxyAnswer({ text: invalid, failure: null }, true)).toBe(false);
  }
});

test("per-ask answers retain their nonblank trimmed protocol", () => {
  const asks = JSON.stringify([{ source: "ask", verdict: "ACT", options: [], answer: " Ship " }]);
  expect(parseProxyResponse(`${response()}\nASKS: ${asks}`)?.asks?.[0].answer).toBe("Ship");
});

test.each(["VERDICT", "OPTIONS", "ANSWER", "ACTION"])(
  "a missing %s field is not defaulted",
  (field) => {
    const text = response()
      .split("\n")
      .filter((line) => !line.startsWith(`${field}:`))
      .join("\n");
    expect(parseProxyResponse(text)).toBeNull();
    expect(validProxyAnswer({ text, failure: null })).toBe(false);
  }
);

test.each([
  '{"source":"not an array"}',
  '[{"source":"ask","verdict":"ACT","options":[]}]',
  '[{"source":"ask","verdict":"UNKNOWN","options":[],"answer":""}]',
  '[{"source":"ask","verdict":"ACT","options":[],"answer":""}]',
  '[{"source":"ask","verdict":"ACT","options":[],"answer":"  \\t "}]',
])("malformed per-ask fields fail the shared parser: %s", (asks) => {
  expect(parseProxyResponse(`${response()}\nASKS: ${asks}`)).toBeNull();
});
