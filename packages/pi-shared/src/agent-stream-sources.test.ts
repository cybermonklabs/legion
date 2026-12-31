import { expect, test } from "bun:test";
import {
  AGENT_STREAM_HISTORY_PROBE,
  type AgentStreamFrame,
  type AgentStreamReplayNeededFrame,
  type TranscriptSources,
} from "@legion/contracts";
import { assistant, materializedHistory, SESSION } from "../test/history-pages";
import { AgentStreamPublisher } from "./agent-stream";

const SUBJECT = "agentstream.session.frames";
const FORK: TranscriptSources = { kind: "sessions", sessions: ["parent", "root"] };
const UNTOLD: TranscriptSources = { kind: "incomplete", sessions: ["parent"] };

type Published = AgentStreamFrame | AgentStreamReplayNeededFrame;

function session(from: TranscriptSources) {
  const published: Published[] = [];
  const host = { sources: from };
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
    transcriptSources: () => host.sources,
  });
  const told = () =>
    published
      .splice(0)
      .map((frame) => [
        frame.kind,
        "transcriptSources" in frame ? frame.transcriptSources : undefined,
      ]);
  return { host, published, stream, told };
}

test("each frame of the state, the replay and each history answer name what the transcript comes from as it is then", async () => {
  const { host, stream, told } = session(FORK);
  stream.attachHistory(
    SESSION,
    { read: () => materializedHistory([assistant(1, "one"), assistant(2, "two")]) },
    () => true
  );
  stream.restore([assistant(2, "two")]);
  stream.setConversation(SUBJECT, "first");
  stream.setTurn(SUBJECT, { running: false, stoppable: false, reason: "idle" });
  stream.setSettings(SUBJECT, { reported: false });
  stream.setContext(SUBJECT, { contextWindow: 10, percent: 10, tokens: 1 });
  stream.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
  expect(stream.replay(SESSION)).toEqual({
    frames: [],
    session_id: SESSION,
    transcriptSources: FORK,
    v: 1,
  });

  stream.noteViewer();
  stream.publishState(SUBJECT);
  expect(told()).toEqual([
    ["conversation", FORK],
    ["turn", FORK],
    ["settings", FORK],
    ["context", FORK],
    ["commands", FORK],
    ["replay-needed", FORK],
  ]);
  expect(stream.replay(SESSION).transcriptSources).toEqual(FORK);
  expect((await stream.history(SESSION, AGENT_STREAM_HISTORY_PROBE))?.transcriptSources).toEqual(
    FORK
  );

  host.sources = UNTOLD;
  const { earlier, transcriptSources } = stream.replay(SESSION);
  expect(transcriptSources).toEqual(UNTOLD);
  if (typeof earlier !== "string") throw new Error("the replay gave no cursor to page from");
  expect((await stream.history(SESSION, earlier))?.transcriptSources).toEqual(UNTOLD);
  stream.publishState(SUBJECT);
  expect(told()).toEqual([
    ["conversation", UNTOLD],
    ["turn", UNTOLD],
    ["settings", UNTOLD],
    ["context", UNTOLD],
    ["commands", UNTOLD],
  ]);
});

test("each piece of a picture names what the transcript comes from, or what the record it is read from does", async () => {
  const picture = {
    content: [{ data: "QUJD", mimeType: "image/png", type: "image" }],
    role: "user",
    timestamp: 1,
  };
  const secret = new Uint8Array(32);
  const { host, published, stream } = session(FORK);
  stream.attachHistory(
    SESSION,
    { read: () => materializedHistory<unknown>([picture]) },
    undefined,
    secret
  );
  stream.noteViewer();
  stream.record(SUBJECT, picture, false);
  const cursor = published
    .flatMap((frame) => (frame.kind === "message" ? (frame.message.images ?? []) : []))
    .at(0)?.cursor;
  if (cursor === undefined) throw new Error("the message lists no picture");
  const piece = async (from: AgentStreamPublisher) => {
    const page = await from.history(SESSION, cursor);
    return [page?.image?.data, page?.transcriptSources];
  };
  expect(await piece(stream)).toEqual(["QUJD", FORK]);
  host.sources = UNTOLD;
  expect(await piece(stream)).toEqual(["QUJD", UNTOLD]);

  const asked = piece(stream);
  stream.resetConversation();
  host.sources = FORK;
  expect(await asked).toEqual(["QUJD", UNTOLD]);

  const { stream: record } = session(UNTOLD);
  record.attachHistory(
    SESSION,
    {
      read: () => ({
        ...materializedHistory<unknown>([picture]),
        transcriptSources: () => FORK,
      }),
    },
    undefined,
    secret
  );
  record.noteViewer();
  expect(await piece(record)).toEqual(["QUJD", FORK]);
});

test("each change of the state that a viewer hears names what the transcript comes from", () => {
  const { host, stream, told } = session({ kind: "none" });
  stream.setConversation(SUBJECT, "first");
  stream.noteViewer();

  host.sources = FORK;
  stream.setConversation(SUBJECT, "second", true);
  stream.setTurn(SUBJECT, { running: true, stoppable: true, turnId: "turn" });
  stream.setSettings(SUBJECT, { reported: false });
  stream.setContext(SUBJECT, { contextWindow: 10, percent: 10, tokens: 1 });
  stream.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
  expect(told()).toEqual([
    ["conversation", FORK],
    ["turn", FORK],
    ["settings", FORK],
    ["context", FORK],
    ["commands", FORK],
  ]);
});

test.each([
  ["publishState", ["settings", "plan", "subagents", "replay-needed"]],
  ["publishSources", ["settings", "replay-needed"]],
] as const)("%s states sources without changing its work ordering", (method, kinds) => {
  const { published, stream } = session(FORK);
  stream.attachHistory(SESSION, {
    read: () => materializedHistory([assistant(1, "one")]),
  });
  stream.setSettings(SUBJECT, { reported: false });
  stream.setPlan(SUBJECT, [{ content: "Private work", status: "pending" }]);
  stream.setSubagents(SUBJECT, [{ id: "scout", title: "Private scout", state: "running" }]);
  stream.noteViewer();
  stream[method](SUBJECT);
  expect(published.map(({ kind }) => kind)).toEqual([...kinds]);
  for (const frame of published) {
    expect("transcriptSources" in frame ? frame.transcriptSources : undefined).toEqual(FORK);
  }
});
