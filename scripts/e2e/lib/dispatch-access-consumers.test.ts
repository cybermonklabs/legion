import { expect, test } from "bun:test";
import { dispatchLogRefusals, type HistoryProbeRecord } from "./live-conversation-check";
import { oldPluginRefusals } from "./live-conversation-codex";
import { paneDelivery } from "./live-conversation-sender-origin";

const session = "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c";
const history = `/api/v1/agents/${session}/stream/history`;
const agent = 'probe status=503 level=ERROR path="/another-path"';

for (const encoding of ["text", "json"] as const) {
  test(`conversation refusals read the status member, not quoted fields: ${encoding}`, () => {
    const good =
      encoding === "text"
        ? `level=INFO msg="dispatch: request" method=GET user_agent=${JSON.stringify(agent)} status=200`
        : JSON.stringify({ message: "dispatch: request", user_agent: agent, status: 200 });
    const refused =
      encoding === "text"
        ? 'level=INFO msg="dispatch: request" method=GET status=409'
        : JSON.stringify({ message: "dispatch: request", status: 409 });
    expect(dispatchLogRefusals(`${good}\n${refused}`)).toEqual([refused]);
  });
}

const cut = (severity: string) =>
  `{"time":"2026-12-30T09:00:00Z","severity":"${severity}","message":"dispatch: stream wri`;
const served = (status: number) =>
  JSON.stringify({
    time: "2026-12-30T09:00:00Z",
    severity: "INFO",
    message: "dispatch: request",
    method: "GET",
    path: history,
    user_agent: agent,
    status,
    elapsed_ms: 3,
  });

test("conversation refusals judge another writer's partial line in front of a request, and the request", () => {
  const refused = [
    cut("ERROR") + served(200),
    `level=ERROR msg="x${served(200)}`,
    `${cut("ERROR")}time=2026-12-30T09:00:00Z level=INFO msg="dispatch: request" method=GET status=200`,
    cut("INFO") + served(503),
  ];
  expect(dispatchLogRefusals([...refused, cut("INFO") + served(200)].join("\n"))).toEqual(refused);
});

test("one recorded history-probe refusal excuses one request in a mixed log", () => {
  const url = `http://dispatch.example.test${history}?before=probe`;
  const page: HistoryProbeRecord = {
    session,
    errors: ["the probe answered 409"],
    historyProbeErrors: ["the probe answered 409"],
    historyProbeResponses: [{ url, status: 409, probeHeader: false }],
    historyProbeFailures: [],
  };
  const text = `level=INFO msg="dispatch: request" method=GET path=${history} status=409`;
  const json = JSON.stringify({
    message: "dispatch: request",
    method: "GET",
    path: history,
    status: 409,
  });
  expect(oldPluginRefusals(`${text}\n${json}`, true, page)).toEqual([json]);
  const damaged = cut("ERROR") + served(409);
  expect(oldPluginRefusals(damaged, true, page)).toEqual([damaged]);
  expect(oldPluginRefusals(json, false, page)).toEqual([json]);
  expect(oldPluginRefusals(json, true, { ...page, historyProbeFailures: [url] })).toEqual([json]);
});

test("pane accepts read complete request paths and numeric statuses in both encodings", () => {
  const path = `/api/v1/messages/${session}/deliveries/`;
  const text = `msg="dispatch: request" method=POST path=${path}1/accept user_agent="status=500" status=200`;
  const json = JSON.stringify({
    message: "dispatch: request",
    method: "POST",
    path: `${path}2/accept`,
    status: 409,
  });
  const warning = JSON.stringify({
    message: "dispatch: request authenticated with a previous shared agent token",
    method: "POST",
    path: `${path}3/accept`,
    status: 500,
  });
  const other = JSON.stringify({
    message: "dispatch: request",
    method: "POST",
    path: `${path}4/accept/extra`,
    status: 500,
  });
  expect(paneDelivery(session, [], [text, json, warning, other].join("\n"), 2)).toEqual({
    deliveryId: session,
    bridgeDeliveries: 0,
    accepts: [
      [1, 200],
      [2, 409],
    ],
    transcriptRows: 2,
  });
});
