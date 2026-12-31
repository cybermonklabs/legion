import { expect, test } from "bun:test";
import { dispatchRequestLine, requestNumber, wholeRequestLine } from "./dispatch-request-line";

const agent = "dispatch/21.41.1 (@sjawhar/pi-envoy) status=500";
const text = `time=2026-12-18T17:42:40.802Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues/{key}/comments path=/api/v1/issues/ACME-7/comments caller_kind=session caller="" user_agent=${JSON.stringify(agent)} status=201 elapsed_ms=387 bytes=651`;
const json = JSON.stringify({
  time: "2026-12-18T17:42:40.80290986Z",
  severity: "INFO",
  message: "dispatch: request",
  method: "POST",
  route: "/api/v1/issues/{key}/comments",
  path: "/api/v1/issues/ACME-7/comments",
  caller_kind: "session",
  caller: "",
  user_agent: agent,
  status: 201,
  elapsed_ms: 387,
  bytes: 651,
});

test("A request line reads the same members in the JSON form and in slog's text form", () => {
  for (const line of [text, json]) {
    const request = dispatchRequestLine(line);
    expect(wholeRequestLine(line)).toEqual(request);
    expect({
      method: request?.method,
      route: request?.route,
      path: request?.path,
      caller: request?.caller,
      user_agent: request?.user_agent,
      status: requestNumber(request?.status),
      elapsed_ms: requestNumber(request?.elapsed_ms),
      bytes: requestNumber(request?.bytes),
    }).toEqual({
      method: "POST",
      route: "/api/v1/issues/{key}/comments",
      path: "/api/v1/issues/ACME-7/comments",
      caller: "",
      user_agent: agent,
      status: 201,
      elapsed_ms: 387,
      bytes: 651,
    });
  }
});

test("A request line that lost its front, or stands behind another writer's partial line, reads what is left", () => {
  for (const line of [text, json]) {
    for (const damaged of [
      line.slice(12),
      `  ✓  1 [chromium] › e2e/doc-li${line}`,
      `{"time":"2026-12-18T17:42:40Z","severity":"INFO","message":"dispatch: li${line}`,
      `time=2026-12-18T17:42:40Z level=INFO msg=dispatch: ${line}`,
    ]) {
      const request = dispatchRequestLine(damaged);
      expect(request, damaged).toMatchObject({
        method: "POST",
        path: "/api/v1/issues/ACME-7/comments",
        caller: "",
        user_agent: agent,
      });
      expect(requestNumber(request?.status), damaged).toBe(201);
      if (line === json) expect(wholeRequestLine(damaged), damaged).toBeUndefined();
    }
  }
});

test("Only a line whose message is the request's whole is a request line", () => {
  for (const line of [
    'time=2026-12-18T17:42:41Z level=WARN msg="dispatch: request used the previous shared token" route=/api/v1/issues status=200',
    JSON.stringify({
      time: "2026-12-18T17:42:41Z",
      severity: "WARNING",
      message: "dispatch: request used the previous shared token",
      status: 200,
    }),
    'level=WARN msg="dispatch: request authenticated with a previous shared agent token" method=POST status=200',
    JSON.stringify({
      message: "dispatch: request authenticated with a previous shared agent token",
      method: "POST",
      status: 200,
    }),
    'level=INFO msg="dispatch: listening" user_agent="msg=\\"dispatch: request\\" status=500"',
    'time=2026-12-18T17:42:41Z level=INFO msg="dispatch: block index" documents=0 bytes=4040',
    json.slice(0, -1),
    `pane wrote ${JSON.stringify(json).slice(1, -1)}`,
    `${JSON.stringify({ message: "dispatch: listening", user_agent: json }).slice(4)}`,
    ':41Z","severity":"WARNING","message":"dispatch: request used the previous shared token","status":200}',
    "",
  ]) {
    expect(dispatchRequestLine(line)).toBeUndefined();
    expect(wholeRequestLine(line)).toBeUndefined();
  }
  expect(requestNumber("2x")).toBeUndefined();
  expect(requestNumber(1.5)).toBeUndefined();
});
