import { expect, test } from "bun:test";
import { dispatchRequestLine, paneWriteCredential, requestNumber } from "./dispatch-request-line";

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
    "",
  ]) {
    expect(dispatchRequestLine(line)).toBeUndefined();
  }
  expect(requestNumber("2x")).toBeUndefined();
  expect(requestNumber(1.5)).toBeUndefined();
});

test("A pane's write credential is the shared token or a broker token naming its writer", () => {
  const line = `time=2026-12-18T17:42:41Z level=INFO msg="dispatch: request" method=PATCH route=/api/v1/issues/{key} path=/api/v1/issues/ACME-8 caller_kind=session caller=legion-acme-acme-7-architect credential=broker-token:service:legion-daemon status=403`;
  expect(paneWriteCredential(dispatchRequestLine(line)?.credential)).toBe(true);
  for (const credential of [
    "shared-token",
    "broker-token:sami@example.com",
    "broker-token:service:legion-daemon",
  ]) {
    expect(paneWriteCredential(credential)).toBe(true);
  }
  for (const credential of [
    "broker-token",
    "broker-token:",
    "broker-token: sami@example.com",
    "token:sami@example.com",
    "service:issuer/legion",
    "anonymous",
    "",
    undefined,
    403,
  ]) {
    expect(paneWriteCredential(credential)).toBe(false);
  }
});
