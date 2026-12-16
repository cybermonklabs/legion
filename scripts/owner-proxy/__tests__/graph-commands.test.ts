import { expect, test } from "bun:test";
import { dispatchApiAnswer, ghAnswer } from "../graph/commands.ts";

test("gh api --include gives its status and JSON body, after any line a wrapper printed first", () => {
  expect(
    ghAnswer(
      'a wrapper line\nHTTP/2.0 200 OK\nContent-Type: application/json\n\n{"state":"open"}\n'
    )
  ).toEqual({ status: 200, body: { state: "open" } });
  expect(ghAnswer("HTTP/2.0 404 Not Found\nX: y\n\n{}")).toEqual({ status: 404, body: {} });
});

test("gh output with no status line is a failure, never an empty answer", () => {
  expect(ghAnswer("").status).toBe(500);
});

test("dispatch api answers 200 with its body, and its error code names the status", () => {
  expect(dispatchApiAnswer(0, '{"asks":[]}', "")).toEqual({ status: 200, body: { asks: [] } });
  expect(dispatchApiAnswer(1, "", "NOT_FOUND: not found\n").status).toBe(404);
  expect(dispatchApiAnswer(1, "FORBIDDEN: no", "").status).toBe(403);
  expect(dispatchApiAnswer(1, "", "connection refused").status).toBe(500);
});
