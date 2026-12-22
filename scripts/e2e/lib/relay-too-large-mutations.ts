import { discoveryMutations } from "./relay-too-large-discovery-mutations";
import { MANIFEST } from "./relay-too-large-files";
import { EXPECTED_KEYS, FIXTURE_ROWS } from "./relay-too-large-fixtures";
import {
  CODEX_INBOX_HEADER,
  endedLines,
  LEGACY_WARN,
  NOTICE_SUMMARY,
  NOTICE_WARN,
} from "./relay-too-large-formats";
import {
  type Change,
  drop,
  edit,
  exchange,
  fixtureText,
  gone,
  type Mutation,
  manifestOf,
  other,
  plusOne,
  relines,
  rewrite,
  setJson,
  swap,
  swapAll,
  twice,
} from "./relay-too-large-mutation";

// Each fault the fixture check must catch (MUTATIONS), one section of the fixtures to a function,
// in the order the check tries them. The faults of the check's discovery are
// relay-too-large-discovery-mutations.ts's.

/** A missing shape: each fixture, its source and its expected value. */
function missingShapeMutations(): Mutation[] {
  const list: Mutation[] = [];
  for (const { row, files } of FIXTURE_ROWS) {
    for (const name of files) {
      list.push({
        name: `no ${name}`,
        expect: `fixture ${name} (${row}) is missing`,
        apply: (copy) => {
          if (!copy.delete(name)) throw new Error(`the fixtures hold no ${name}`);
        },
      });
    }
  }
  for (const key of EXPECTED_KEYS) {
    const expect = `manifest.json holds no expected value for ${key}`;
    const change = setJson(["expected", key], gone);
    list.push(edit(`no expected value for ${key}`, expect, MANIFEST, change));
  }
  for (const name of ["pi-notice.jsonl", "baseline-admitted.body"]) {
    const expect = `manifest.json names no source for fixture ${name}`;
    list.push(edit(`no source for ${name}`, expect, MANIFEST, setJson(["files", name], gone)));
  }
  return list;
}

/** LABEL's transcript, FILE: its lines are the notice, a bookkeeping record, the later message
 *  and the calibration. */
function transcriptMutations(file: string, label: "pi" | "cc"): Mutation[] {
  const who = `${label} transcript`;
  const changes: [string, string, Change][] = [
    ["no notice record", `${who} holds 0 notice records`, drop(1)],
    ["the notice record twice", `${who} holds 2 notice records`, twice(1)],
    ["no later-message record", `${who} holds 0 later-message records`, drop(3)],
    ["the later-message record twice", `${who} holds 2 later-message records`, twice(3)],
    [
      "the later message before the notice",
      `${who}'s notice (line 3) does not come before its later message (line 1)`,
      exchange(1, 3),
    ],
    [
      "a line that is not JSON",
      `line 5 of the ${label} transcript is not JSON`,
      (text) => `${text}{"type":\n`,
    ],
  ];
  return [
    ...changes.map(([what, expect, change]) => edit(`${label}: ${what}`, expect, file, change)),
    {
      name: `${label}: a probe's text reaches the session`,
      expect: `${who} holds 1 probe records`,
      apply: (copy) => {
        const { calibrationLine, probeLine } = manifestOf(copy).head.clients[label];
        const calibration = endedLines(fixtureText(copy, file))[3];
        const probe = calibration.replace(calibrationLine, probeLine);
        rewrite(copy, file, (text) => `${text}${probe}\n`);
      },
    },
    {
      name: `${label}: the notice names another event`,
      expect: `${who} holds 1 records reading "${NOTICE_SUMMARY}" that name no`,
      apply: (copy) => {
        const { injectEventId } = manifestOf(copy).head.clients[label];
        rewrite(copy, file, swapAll(injectEventId, `${injectEventId.slice(0, -2)}zz`));
      },
    },
  ];
}

/** The fields of a Codex rollout record the mutations below read or change: a queued turn's
 *  item, or a hook record's content. */
interface RolloutRecord {
  type: string;
  payload: {
    item: { type: string; id: string; content: { text: string }[] };
    content: { text: string }[];
  };
}

/** A change of line LINE of a JSON lines file: the record CHANGE makes of the one it reads
 *  there. */
function recordAt(line: number, change: (record: RolloutRecord) => unknown): Change {
  return relines((lines) => {
    return lines.map((text, index) => {
      return index === line - 1 ? JSON.stringify(change(JSON.parse(text))) : text;
    });
  });
}

/** The Codex rollout codex-notice.jsonl: line 1 its session_meta, 3 the harness's first prompt
 *  queued, 5 and 6 the notice's user copy and its UserMessage, 8 the hook record carrying the later
 *  message, 9 and 10 the assistant's answer, 11 and 12 the calibration's user copy and its
 *  UserMessage; and codex-notice-hook.jsonl, whose line 5 is one hook record carrying the notice,
 *  then the later message. */
function codexTranscriptMutations(): Mutation[] {
  const file = "codex-notice.jsonl";
  const who = "codex transcript";
  const recordOf = (copy: Map<string, string>, line: number): RolloutRecord =>
    JSON.parse(endedLines(fixtureText(copy, file))[line - 1]);
  // Appends the queued UserMessage of LINE as another item, holding the text TEXT makes of its own.
  const queued = (copy: Map<string, string>, line: number, text: (own: string) => string) => {
    const record = recordOf(copy, line);
    record.payload.item.id = other(record.payload.item.id);
    record.payload.item.content[0].text = text(record.payload.item.content[0].text);
    rewrite(
      copy,
      file,
      relines((lines) => [...lines, JSON.stringify(record)])
    );
  };
  return [
    edit(
      "codex: the notice's UserMessage gone, its user copy kept",
      `${who} holds 0 notice records`,
      file,
      drop(6)
    ),
    edit(
      "codex: an AgentMessage echo in place of the notice's UserMessage",
      `${who} holds 0 notice records`,
      file,
      recordAt(6, (record) => {
        record.payload.item.type = "AgentMessage";
        return record;
      })
    ),
    edit(
      "codex: an assistant message echo in place of the notice's UserMessage",
      `${who} holds 0 notice records`,
      file,
      recordAt(6, (record) => ({
        ...record,
        type: "response_item",
        payload: {
          type: "message",
          role: "assistant",
          content: [{ type: "output_text", text: record.payload.item.content[0].text }],
        },
      }))
    ),
    {
      name: "codex: the notice delivered twice",
      expect: `${who} holds 2 notice records`,
      apply: (copy) => queued(copy, 6, (own) => own),
    },
    {
      name: "codex: the later message by both routes",
      expect: `${who} holds 2 later-message records`,
      apply: (copy) => {
        const hook = recordOf(copy, 8).payload.content[0].text;
        queued(copy, 6, () => hook.slice(`${CODEX_INBOX_HEADER}\n\n`.length));
      },
    },
    edit(
      "codex: a hook record without the inbox header",
      `${who} holds 0 later-message records`,
      file,
      swap(CODEX_INBOX_HEADER, "Context a hook added:")
    ),
    edit(
      "codex: a developer record of another content kind",
      `${who} holds 0 later-message records`,
      file,
      swap(
        '"content_item_kinds":["hooks.additional_context"]',
        '"content_item_kinds":["user.text"]'
      )
    ),
    {
      name: "codex: a probe's text reaches the session",
      expect: `${who} holds 1 probe records`,
      apply: (copy) => {
        const { calibrationLine, probeLine } = manifestOf(copy).codex.head;
        queued(copy, 12, (own) => own.replace(calibrationLine, probeLine));
      },
    },
    {
      name: "codex: the rollout of another session",
      expect: (m) => {
        const id = m.codex.head.sessionId;
        return `the codex transcript is the rollout of session ${other(id)}, not ${id}`;
      },
      apply: (copy) => {
        const { sessionId } = manifestOf(copy).codex.head;
        rewrite(copy, file, swap(`"id":"${sessionId}"`, `"id":"${other(sessionId)}"`));
      },
    },
    edit(
      "codex: no session_meta record first",
      "the codex transcript does not open with its session_meta record",
      file,
      drop(1)
    ),
    edit(
      "codex: the later message before the notice",
      `${who}'s notice (line 8, character`,
      file,
      exchange(6, 8)
    ),
    edit(
      "codex: the later message before the notice in one hook record",
      `does not come before its later message (line 5, character`,
      "codex-notice-hook.jsonl",
      recordAt(5, (record) => {
        const [header, notice, later] = record.payload.content[0].text.split("\n\n");
        record.payload.content[0].text = [header, later, notice].join("\n\n");
        return record;
      })
    ),
    {
      name: "codex: the notice names another event",
      expect: `${who} holds 1 records reading "${NOTICE_SUMMARY}" that name no`,
      apply: (copy) => {
        const { injectEventId } = manifestOf(copy).codex.head;
        rewrite(copy, file, swapAll(injectEventId, `${injectEventId.slice(0, -2)}zz`));
      },
    },
  ];
}

/** Malformed answers of the first probe, and its sizes. */
function physical413Mutations(): Mutation[] {
  return [
    edit(
      "physical-413: a malformed status line",
      "physical-413: the status line 'HTTP/1.1 4l3",
      "physical-413.headers",
      swap("HTTP/1.1 413 ", "HTTP/1.1 4l3 ")
    ),
    edit(
      "physical-413: a header line with no name",
      "physical-413: the header line ': x' has no name",
      "physical-413.headers",
      swap("\r\nContent-Type", "\r\n: x\r\nContent-Type")
    ),
    edit(
      "physical-413: a body that is not JSON",
      "physical-413: the body is not JSON",
      "physical-413.body",
      swap('{"error"', '["error"')
    ),
    edit(
      "physical-413: a cut body",
      "physical-413: the body is 138 bytes, and its Content-Length says 140",
      "physical-413.body",
      (text) => text.slice(0, -2)
    ),
    edit(
      "physical-413: another size",
      "with its headers; the probe's envelope and headers are 1048736",
      "physical-413.body",
      swap("a message of 1048736 bytes", "a message of 1048735 bytes")
    ),
    edit(
      "physical-413: another max payload",
      "was refused against a max payload of 1048577 bytes, not 1048576",
      "physical-413.body",
      swap("max payload of 1048576", "max payload of 1048577")
    ),
    {
      name: "physical-413: the relay frame's 413",
      expect: "is the first probe, and its 413 names a relay frame",
      apply: (copy) => {
        copy.set("physical-413.headers", fixtureText(copy, "relay-413.headers"));
        copy.set("physical-413.body", fixtureText(copy, "relay-413.body"));
      },
    },
  ];
}

/** Malformed answers of the last probe, and its sizes. */
function relay413Mutations(): Mutation[] {
  return [
    edit(
      "relay-413: another frame",
      "was refused for a relay frame of 1048738 bytes",
      "relay-413.body",
      swap("relay frame of 1048737", "relay frame of 1048738")
    ),
    edit(
      "relay-413: other words",
      "with an error that names neither a physical size nor a relay frame",
      "relay-413.body",
      swap("in a relay frame of", "in a relay grame of")
    ),
    edit(
      "relay-413: a cut body",
      "relay-413: the body is 200 bytes, and its Content-Length says 202",
      "relay-413.body",
      (text) => text.slice(0, -2)
    ),
    edit(
      "relay-413: answered 200",
      "(1048417 bytes) was answered 200, not 413",
      "relay-413.headers",
      swap("HTTP/1.1 413 Request Entity Too Large", "HTTP/1.1 200 OK")
    ),
    {
      name: "relay-413: the physical 413",
      expect: "is the last probe, and its 413 names no relay frame",
      apply: (copy) => {
        copy.set("relay-413.headers", fixtureText(copy, "physical-413.headers"));
        copy.set("relay-413.body", fixtureText(copy, "physical-413.body"));
      },
    },
  ];
}

/** A malformed answer of the later send, a later send answered other than 200, and one answered
 *  for another session. */
function laterSendMutations(): Mutation[] {
  const list: Mutation[] = [
    edit(
      "later-send: a malformed status line",
      "later-send: the status line 'HTTP/1.1 2OO OK' is no HTTP status line",
      "later-send.headers",
      swap("HTTP/1.1 200 OK", "HTTP/1.1 2OO OK")
    ),
    edit(
      "later-send: no empty line after the headers",
      "later-send: the response headers do not end with an empty line",
      "later-send.headers",
      (text) => text.slice(0, -2)
    ),
    edit(
      "later-send: a body that is not JSON",
      "later-send: the body is not JSON",
      "later-send.body",
      swap('{"event_id"', '["event_id"')
    ),
  ];
  const statuses: [string, string][] = [
    ["202", "HTTP/1.1 202 Accepted"],
    ["404", "HTTP/1.1 404 Not Found"],
    ["500", "HTTP/1.1 500 Internal Server Error"],
  ];
  for (const [status, line] of statuses) {
    const expect = `the later send to pi was answered ${status}, not 200`;
    const change = swap("HTTP/1.1 200 OK", line);
    list.push(edit(`later-send: answered ${status}`, expect, "later-send.headers", change));
  }
  list.push({
    name: "later-send: another recipient",
    expect: "the later send to pi answered recipient",
    apply: (copy) => {
      const { pi, cc } = manifestOf(copy).head.clients;
      const from = `"recipient":"${pi.sessionId}"`;
      rewrite(copy, "later-send.body", swap(from, `"recipient":"${cc.sessionId}"`));
    },
  });
  return list;
}

/** The consumer's ack floor and identity. */
function consumerMutations(): Mutation[] {
  return [
    edit(
      "consumer-after: a floor short of the injection",
      "its ack floor 5 has not passed the injection's stream sequence 6",
      "consumer-after.json",
      setJson(["ack_floor", "stream_seq"], () => 5)
    ),
    edit(
      "consumer-before: a floor already at the injection",
      "its ack floor 6 is already at the injection's stream sequence 6",
      "consumer-before.json",
      setJson(["ack_floor", "stream_seq"], () => 6)
    ),
    edit(
      "consumer-after: no ack_floor",
      "consumer-after.json: the consumer info's ack_floor is not a JSON object",
      "consumer-after.json",
      setJson(["ack_floor"], gone)
    ),
    edit(
      "consumer-after: cut",
      "consumer-after.json: the consumer info is not JSON",
      "consumer-after.json",
      (text) => text.slice(0, 100)
    ),
    edit(
      "consumer-after: another consumer",
      "consumer-after.json names consumer s-another",
      "consumer-after.json",
      setJson(["name"], () => "s-another")
    ),
  ];
}

/** How many notice WARN lines each session has in shared-head.log, whose lines 2 and 4 are pi's
 *  and cc's, and the session each names. */
function sharedHeadSessionMutations(): Mutation[] {
  const log = "shared-head.log";
  return [
    edit("shared-head: no WARN line for pi", "0 notice WARN lines for session pi", log, drop(2)),
    edit("shared-head: no WARN line for cc", "0 notice WARN lines for session cc", log, drop(4)),
    edit("shared-head: pi's WARN line twice", "2 notice WARN lines for session pi", log, twice(2)),
    {
      name: "shared-head: a WARN line for no session of the run",
      expect: "no session of this run",
      apply: (copy) => {
        const { sessionId } = manifestOf(copy).head.clients.pi;
        rewrite(
          copy,
          log,
          swap(`"session_id":"${sessionId}"`, `"session_id":"${other(sessionId)}"`)
        );
      },
    },
    {
      name: "shared-head: pi's WARN line names cc's session",
      expect: "holds 2 notice WARN lines for session cc",
      apply: (copy) => {
        const { pi, cc } = manifestOf(copy).head.clients;
        rewrite(
          copy,
          log,
          swap(`"session_id":"${pi.sessionId}"`, `"session_id":"${cc.sessionId}"`)
        );
      },
    },
  ];
}

/** What pi's notice WARN line of shared-head.log names, main's silent-acknowledgement line beside
 *  it, and lines the log's reader refuses. */
function sharedHeadLineMutations(): Mutation[] {
  const log = "shared-head.log";
  return [
    edit(
      "shared-head: another stream sequence",
      "names stream sequence 7, not the injection's 6",
      log,
      swap('"stream_seq":6,', '"stream_seq":7,')
    ),
    {
      name: "shared-head: another event",
      expect: "pi's notice WARN line, names event",
      apply: (copy) => {
        const { injectEventId } = manifestOf(copy).head.clients.pi;
        rewrite(copy, log, swap(`"event_id":"${injectEventId}"`, `"event_id":"${injectEventId}x"`));
      },
    },
    {
      name: "shared-head: another topic",
      expect: "pi's notice WARN line, names topic",
      apply: (copy) => {
        const { subject } = manifestOf(copy).head.clients.pi;
        rewrite(copy, log, swap(`"topic":"${subject}"`, `"topic":"${subject}x"`));
      },
    },
    {
      name: "shared-head: main's silent-acknowledgement line",
      expect: "1 silent-acknowledgement WARN lines",
      apply: (copy) => {
        const notice = endedLines(fixtureText(copy, log))[1];
        const legacy = notice.replace(NOTICE_WARN, LEGACY_WARN).replace('"topic":', '"subject":');
        rewrite(copy, log, (text) => `${text}${legacy}\n`);
      },
    },
    edit(
      "shared-head: the notice WARN message at INFO",
      "line 2 of listener shared's log carries a relay's WARN message at level INFO",
      log,
      swap(`"level":"WARN","msg":"${NOTICE_WARN}"`, `"level":"INFO","msg":"${NOTICE_WARN}"`)
    ),
    edit(
      "shared-head: a line that is not JSON",
      "line 2 of listener shared's log is not JSON",
      log,
      relines((lines) => [lines[0], "not json", ...lines.slice(1)])
    ),
  ];
}

/** natscli's acknowledgement of the injection. */
function storedPublishMutations(): Mutation[] {
  const ack = "stored-publish.stderr";
  return [
    edit(
      "stored-publish: another stream",
      "in stream ENVOY_OTHER, not ENVOY_NOTIFICATIONS",
      ack,
      swap("Stream: ENVOY_NOTIFICATIONS", "Stream: ENVOY_OTHER")
    ),
    edit(
      "stored-publish: another sequence",
      "at sequence 7; the stream holds it at 6",
      ack,
      swap("Sequence: 6", "Sequence: 7")
    ),
    edit(
      "stored-publish: no acknowledgement",
      "natscli printed no 'Stored in Stream",
      ack,
      drop(3)
    ),
    edit(
      "stored-publish: the acknowledgement twice",
      "natscli printed 2 'Stored in Stream' lines",
      ack,
      twice(3)
    ),
    edit(
      "stored-publish: a sequence that is no number",
      "natscli's sequence 'six' is no stream sequence",
      ack,
      swap("Sequence: 6", "Sequence: six")
    ),
  ];
}

/** The stream's copy of the later message, and the probes' sizes. */
function laterStoredAndProbeMutations(): Mutation[] {
  return [
    edit(
      "later-stored: another sequence",
      "the stored later message of pi has stream sequence 8, not 7",
      "later-stored.json",
      swap('"seq": 7,', '"seq": 8,')
    ),
    edit(
      "later-stored: data that is not base64",
      "later-stored.json: the stored message's data is not base64",
      "later-stored.json",
      swap('"data": "', '"data": "!')
    ),
    edit(
      "probes: the band probe off the ladder",
      "pi/probe-08 is 1048418 bytes, where 8 steps of 20 below pi/probe-00's 1048577 make 1048417",
      MANIFEST,
      setJson(["sides", "head", "probes", "last", "dataBytes"], plusOne)
    ),
  ];
}

/** The baseline: main's counts of its WARN line, and its 200. */
function baselineMutations(): Mutation[] {
  return [
    edit(
      "baseline: one silent-acknowledgement line too few",
      "session pi has 1 silent-acknowledgement WARN lines after the probes, where main writes 1 + k = 2",
      "shared-baseline.log",
      drop(8)
    ),
    edit(
      "baseline: k recorded as 0",
      "session pi has 2 silent-acknowledgement WARN lines after the probes, where main writes 1 + k = 1",
      MANIFEST,
      setJson(["sides", "baseline", "admitted_band_probes", "pi"], () => 0)
    ),
    edit(
      "baseline: the band probe refused",
      'the head\'s criteria reject the baseline without "was answered 200, not 413"',
      "baseline-admitted.headers",
      swap("HTTP/1.1 200 OK", "HTTP/1.1 413 Request Entity Too Large")
    ),
    {
      name: "baseline: main's WARN lines read as notices",
      expect:
        'the head\'s criteria reject the baseline without "0 notice WARN lines for session pi"',
      apply: (copy) => {
        rewrite(copy, "shared-baseline.log", swapAll(LEGACY_WARN, NOTICE_WARN));
        rewrite(copy, "shared-baseline.log", swapAll('"subject":', '"topic":'));
      },
    },
    {
      name: "baseline: a notice in main's Codex rollout",
      expect:
        'the head\'s criteria reject the baseline without "codex transcript holds 0 notice records"',
      apply: (copy) => {
        const { injectEventId, subject, injectBytes } = manifestOf(copy).codex.baseline;
        const summary = `${NOTICE_SUMMARY} ${injectEventId} on ${subject}, ${injectBytes} bytes`;
        const file = "codex-baseline.jsonl";
        const later: RolloutRecord = JSON.parse(endedLines(fixtureText(copy, file))[5]);
        later.payload.item.id = other(later.payload.item.id);
        later.payload.item.content[0].text = `summary: "${summary}"`;
        const notice = JSON.stringify(later);
        rewrite(
          copy,
          file,
          relines((lines) => [...lines.slice(0, 5), notice, ...lines.slice(5)])
        );
      },
    },
  ];
}

/** Each fault the fixture check must catch. */
export const MUTATIONS: readonly Mutation[] = [
  ...missingShapeMutations(),
  ...transcriptMutations("pi-notice.jsonl", "pi"),
  ...transcriptMutations("claude-notice.jsonl", "cc"),
  ...codexTranscriptMutations(),
  ...physical413Mutations(),
  ...relay413Mutations(),
  ...laterSendMutations(),
  ...consumerMutations(),
  ...sharedHeadSessionMutations(),
  ...sharedHeadLineMutations(),
  ...storedPublishMutations(),
  ...discoveryMutations(),
  ...laterStoredAndProbeMutations(),
  ...baselineMutations(),
];
