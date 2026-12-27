import { randomUUID } from "node:crypto";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { type DispatchParser, isRefusal } from "./dispatch-blocks";
import { modelInteger, modelString } from "./dispatch-model";
import { postedComment, postedMessage } from "./issue-entries";
import type { RunMemory } from "./replay-memory";
import { isJson, type Json, text } from "./replay-values";
import {
  Answer,
  actorOf,
  NotAnswered,
  NotCaptured,
  parserRefused,
  refusal,
  refuseClosed,
} from "./write-route";

export function postComment(
  memory: RunMemory,
  parser: DispatchParser,
  key: string,
  input: Json
): Answer {
  const suggestion = input.suggestion !== undefined && input.suggestion !== null;
  const body = text(input.body);
  if (!suggestion && (body === undefined || goTrimSpace(body) === ""))
    throw refusal(400, "INVALID_COMMENT", "comment body is required");
  const issue = memory.known(key, "comment");
  if (suggestion) {
    refuseClosed(issue);
    throw new NotAnswered(
      "a comment's suggestion is a proposed edit, which the stand-in neither stores nor applies"
    );
  }
  const actor = actorOf(input);
  const id = randomUUID();
  const anchor = commentAnchor(memory, parser, key, input, id, actor);
  const replyTo = text(input.reply_to) ?? null;
  if (replyTo !== null && !memory.commentKnown(key, replyTo))
    throw new NotCaptured(
      `comment ${replyTo} of ${key}`,
      `neither the run nor a captured read holds comment ${replyTo} of ${key}, so the stand-in cannot tell the reply's answer`
    );
  const askId = text(input.ask_id) ?? null;
  if (askId !== null && !memory.askKnown(key, askId))
    throw new NotCaptured(
      `ask ${askId} of ${key}`,
      `neither the run nor a captured read holds ask ${askId} of ${key}, so the stand-in cannot tell the reply's answer`
    );
  const turn = text(input.turn) ?? (askId === null ? null : "human");
  const comment = postedComment(input, {
    anchor,
    askId,
    actor,
    body,
    created: memory.now(),
    id,
    key,
    replyTo,
    turn,
  });
  memory.addComment(key, comment);
  memory.countWrite(key);
  return new Answer(201, {
    ...comment,
    ...(askId === null ? {} : { ask_waiting_on: turn }),
    ...memory.advice(key),
  });
}

export function postMessage(memory: RunMemory, key: string, input: Json): Answer {
  const body = text(input.body);
  if (body === undefined || goTrimSpace(body) === "")
    throw refusal(400, "INVALID_MESSAGE", "message body is required");
  memory.known(key, "message");
  const message = postedMessage({
    actor: actorOf(input),
    body,
    created: memory.now(),
    id: randomUUID(),
    key,
  });
  memory.addMessage(key, message);
  memory.countWrite(key);
  return new Answer(201, { ...message, ...memory.advice(key) });
}

function commentAnchor(
  memory: RunMemory,
  parser: DispatchParser,
  key: string,
  input: Json,
  id: string,
  actor: Json
): Json | null {
  let anchor: Json | null = null;
  if (isJson(input.anchor)) {
    if (input.reply_to != null || input.ask_id != null)
      throw refusal(400, "INVALID_COMMENT", "replies cannot carry anchors");
    const artifactRef = goTrimSpace(text(input.anchor.artifact) ?? "");
    if (artifactRef === "") throw refusal(400, "INVALID_ANCHOR", "anchor artifact is required");
    const quote = text(input.anchor.quote);
    const mark = text(input.anchor.mark_id);
    const occurrence =
      typeof input.anchor.occurrence === "number" ? input.anchor.occurrence : undefined;
    const quotePath = quote !== undefined && mark === undefined;
    const markPath = quote === undefined && mark !== undefined && occurrence === undefined;
    if (!quotePath && !markPath)
      throw refusal(
        400,
        "INVALID_ANCHOR",
        "anchor must provide quote with optional occurrence or mark_id"
      );
    if (quote === "") throw refusal(400, "INVALID_ANCHOR", "anchor quote must not be empty");
    if (mark !== undefined && goTrimSpace(mark) === "")
      throw refusal(400, "INVALID_ANCHOR", "anchor mark_id must not be empty");
    const named = (artifact: Json) => artifact.id === artifactRef || artifact.slug === artifactRef;
    const held = memory.heldNamed(key, named);
    const artifact = held?.artifact ?? memory.capturedArtifact(named, key)?.artifact;
    if (artifact === undefined) throw refusal(404, "NOT_FOUND", "not found");
    if (artifact.kind !== "doc")
      throw refusal(400, "NOT_DOCUMENT", "anchors require a document artifact");
    if (quote === undefined)
      throw new NotAnswered("the stand-in holds no browser marks to verify an anchor's mark_id");
    const artifactId = modelString(
      artifact,
      "id",
      `the document the anchor names on issue ${key}`,
      "model.Artifact"
    );
    const live = held === undefined ? memory.capturedParsed(artifactId).text : held.text;
    const numbers =
      held?.versions.map((version) => version.number) ??
      (Array.isArray(artifact.versions) ? artifact.versions.filter(isJson) : []).map((version) =>
        modelInteger(
          version,
          "number",
          `a version of document ${artifactId} of issue ${key}`,
          "model.Version"
        )
      );
    const newest = numbers.at(-1);
    if (newest === undefined && live === undefined)
      throw new NotCaptured(
        `the text of ${artifact.name} on ${key}`,
        `the capture holds no text of ${artifact.name} on ${key}, a document with no version, whose quote Dispatch marks before it refuses the anchor`
      );
    if (newest === undefined && live !== undefined && isRefusal(live))
      throw new NotAnswered(
        `the case's parser (built from ${parser.build.commit}) reads no document of the captured text of ${artifact.name} on ${key}, a document with no version, so the stand-in cannot tell the quote's refusal from Dispatch's 404: ${live.body.error}`
      );
    const anchored =
      live === undefined || isRefusal(live)
        ? { quote, block_id: null }
        : parser.anchor(live, quote, occurrence, id, actor);
    if (isRefusal(anchored)) throw parserRefused(anchored);
    if (newest === undefined) throw refusal(404, "NOT_FOUND", "not found");
    anchor = {
      artifact_id: artifactId,
      block_id: anchored.block_id,
      mark_id: id,
      orphaned: false,
      quote: anchored.quote,
      version: newest,
    };
  }
  return anchor;
}
