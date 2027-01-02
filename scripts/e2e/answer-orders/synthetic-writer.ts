#!/usr/bin/env bun
// SYNTHETIC STAND-IN WRITER. It posts one keyed Dispatch reply on the wire of the real writers
// (answer_key, answer_recipient, answer_delivery, attempt, actor, body; and target on a comment),
// for runner development and negative controls only. It is never a result: everything it writes
// says "synthetic": true, answer-orders.ts marks the case's trace.json synthetic, and
// verify_orders.py reads such a case as UNKNOWN (scripts/e2e/docs/answer-orders.md).
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { parseArgs } from "node:util";

const usage = `usage: bun scripts/e2e/answer-orders/synthetic-writer.ts --dispatch URL --token-file FILE --origin JSON --attempt N --session ID --body TEXT --out FILE [--times N] [--no-key]`;

export type AnswerOrigin = { recipient: string; delivery: string; route: string; origin: string };

/** listenerwire.AnswerKey: hex of the first 16 bytes of SHA-256 over the compact JSON array. */
export function answerKey({ recipient, delivery, route, origin }: AnswerOrigin): string {
  const words = JSON.stringify(["answer/v1", recipient, delivery, route, origin]);
  return createHash("sha256").update(words).digest("hex").slice(0, 32);
}

export function replyRequest(origin: AnswerOrigin, attempt: number, session: string, body: string, keyed = true) {
  const comment = origin.route === "dispatch.comment_reply";
  if (!comment && origin.route !== "dispatch.message_reply") throw new Error(`${origin.route} is no Dispatch reply route`);
  const path = `/api/v1/${comment ? "comments" : "messages"}/${encodeURIComponent(origin.origin)}/reply`;
  return {
    path,
    body: {
      actor: { kind: "session", id: session },
      attempt,
      body,
      ...(comment && { target: origin.recipient }),
      ...(keyed && {
        answer_recipient: origin.recipient,
        answer_delivery: origin.delivery,
        answer_key: answerKey(origin),
      }),
    },
  };
}

if (import.meta.main) {
  const { values } = parseArgs({
    options: {
      dispatch: { type: "string" },
      "token-file": { type: "string" },
      origin: { type: "string" },
      attempt: { type: "string" },
      session: { type: "string" },
      body: { type: "string" },
      out: { type: "string" },
      times: { type: "string", default: "1" },
      "no-key": { type: "boolean" },
    },
  });
  const { dispatch, origin, attempt, session, body, out } = values;
  if (!dispatch || !values["token-file"] || !origin || !attempt || !session || !body || !out) {
    console.error(usage);
    process.exit(2);
  }
  const token = readFileSync(values["token-file"], "utf8").trim();
  const request = replyRequest(JSON.parse(origin), Number(attempt), session, body, !values["no-key"]);
  const posts = [];
  for (let i = 0; i < Number(values.times); i++) {
    const answer = await fetch(`${dispatch}${request.path}`, {
      method: "POST",
      headers: { authorization: `Bearer ${token}`, "content-type": "application/json" },
      body: JSON.stringify(request.body),
    });
    posts.push({
      synthetic: true,
      path: request.path,
      request: request.body,
      status: answer.status,
      replayed: answer.headers.get("Dispatch-Answer-Replayed"),
      response: await answer.text(),
    });
  }
  writeFileSync(out, `${JSON.stringify({ synthetic: true, writer: "synthetic-stand-in", posts }, null, 2)}\n`);
}
