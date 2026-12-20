// The harness shared by the tests that run the real Oh My Pi binary (each plugin's `*-omp.test.ts`):
// a stand-in server that is the model gateway and whatever else a test answers, a profile whose
// every model role is that stand-in, one `omp --mode rpc` child with only the caller's extensions
// loaded, one interactive `omp` under a pseudo-terminal whose screen a test reads as an operator
// sees it (`spawnInteractive`), and the Legion pane runner (`runLegionPane`) that puts those
// together as one Legion pane against a stand-in daemon and listener. The jj and git binaries a
// test links into a pane's `bin` are `@legion/test-fixtures/version-control-tools`'s. The profile
// format, the flags and the RPC stream are the Oh My Pi pin's (the repository's .omp-pin), so a pin
// bump that changes one is fixed here once.
import { createHash } from "node:crypto";
import {
  closeSync,
  existsSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  statSync,
  writeSync,
} from "node:fs";
import { cp, mkdir, readdir, readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { deliverSubject, type RelayReply } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers";
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import type { DeliveryAnswer } from "@legion/envoy-client/transport";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { readStandinBody } from "@legion/test-fixtures/standin-body";
import { settled, span, timeLeft, until } from "@legion/test-fixtures/wait";
import { Terminal } from "@xterm/headless";
import { z } from "zod";
import { childTempEnv, linkOmpNatives } from "./omp-natives";
import {
  keepParseCache,
  keptParseCache,
  seedParseCache,
  switchParseCache,
} from "./omp-parse-cache";
import { ompScratch } from "./test-paths";

export interface Request {
  readonly path: string;
  readonly body: Record<string, unknown>;
}

export type Block =
  | { readonly type: "text"; readonly text: string }
  | { readonly type: "tool_use"; readonly name: string; readonly input: Record<string, unknown> };

/**
 * One scripted reply: the blocks, or a function of the Messages request it answers, so a reply can
 * be built from the previous turn's tool result (`toolResultsIn(request).at(-1)`).
 */
export type Reply = readonly Block[] | ((request: Request) => readonly Block[]);

/** What a test undoes after each case, run last first. */
export type Cleanup = (() => Promise<void>)[];

/**
 * Where a run keeps a pane's evidence past its cleanup, when `OMP_TEST_EVIDENCE_DIR` names a
 * directory: a directory of its own per scratch root, named as the directory that holds `home` is
 * (`ompRoot`'s `<prefix>XXXXXX`), with each omp child's stderr as `omp-<pid>.stderr` (`spawnRpc`)
 * and the home's omp log directory as `logs/` (`ompRoot`). A case's cleanup removes the scratch
 * root, and with it the only record of what a host that failed, at its startup or later, did.
 * Unset, nothing is kept.
 */
function paneEvidence(home: string): string | undefined {
  const { OMP_TEST_EVIDENCE_DIR: kept } = process.env;
  if (kept === undefined || kept === "") return undefined;
  return path.join(kept, path.basename(path.dirname(home)));
}

/**
 * A scratch root with the profile's home, the session's workspace and its transcript directory.
 * The home's Oh My Pi natives are hardlinks to `binary`'s one cached copy (omp-natives.ts), so
 * a case writes none of them, and its extension loader's parse cache starts as the fullest one an
 * earlier home of the same binary left (omp-parse-cache.ts), so a start parses no extension source
 * an earlier start parsed. The home leaves its own parse cache for the next once the case's later
 * cleanup steps, which stop its Oh My Pi, have run.
 *
 * The root's path holds no '?' or '\': Bun, which Oh My Pi runs on, loads no module from a path
 * that holds a '?', in any form, and reads a '\' as a separator, so under such a root Oh My Pi loads
 * neither its natives nor an extension a case writes there. It is under os.tmpdir() when that
 * holds no '?' or '\', else under its closest ancestor that holds neither, else under this
 * package's .cache/test-omp, else /tmp; the case fails naming what each base answered when none
 * takes one (`ompScratch`, test-paths.ts). A base on
 * another filesystem than the natives cache takes symlinks to it in place of hardlinks
 * (omp-natives.ts's `linkTree`).
 */
export async function ompRoot(
  binary: string,
  prefix: string,
  cleanup: Cleanup
): Promise<{
  readonly home: string;
  readonly workspace: string;
  readonly sessions: string;
  readonly root: string;
}> {
  const root = ompScratch(prefix);
  cleanup.push(() => rm(root, { recursive: true, force: true }));
  const home = path.join(root, "home");
  const workspace = path.join(root, "workspace");
  const sessions = path.join(root, "sessions");
  const evidence = paneEvidence(home);
  // Pushed after the root's removal, so it runs before it (a `Cleanup` runs last first), and
  // after the kill of every child the case starts later, so each log is whole.
  if (evidence !== undefined) {
    cleanup.push(async () => {
      try {
        await cp(path.join(home, ".omp", "logs"), path.join(evidence, "logs"), { recursive: true });
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
      }
    });
  }
  for (const directory of [path.join(home, ".omp", "agent"), workspace, sessions]) {
    await mkdir(directory, { recursive: true });
  }
  await linkOmpNatives(binary, home);
  const kept = await keptParseCache(binary);
  await seedParseCache(kept, home);
  // After the root's removal in the list, so it runs before it, and after every step a later call
  // pushes, which stop the home's Oh My Pi.
  cleanup.push(() => keepParseCache(kept, home));
  return { root, home, workspace, sessions };
}

/**
 * Serves every request with `answer`, recording each first. `answer` gets the request's parsed JSON
 * body, empty for a GET, and the request itself, whose `signal` aborts when the client gives the
 * request up. Returns the recorded requests and the server's base URL. The server answers behind
 * Dispatch's keyed layer (`keyedLayer`), so each 2xx to a request that carries an
 * `Idempotency-Key` names that key back, as Dispatch's own answers do: the client takes no 2xx
 * that names no key as its write's answer, so a stand-in of a keyed write (a delivery's accept,
 * a reply) whose answer left it out would never be accepted.
 */
export function serveStandin(
  cleanup: Cleanup,
  answer: (
    url: URL,
    body: Record<string, unknown>,
    request: globalThis.Request
  ) => Response | Promise<Response>,
  options?: {
    readonly idleTimeout?: number;
    readonly responseHeaders?: () => Readonly<Record<string, string>>;
  }
): { readonly requests: Request[]; readonly base: string } {
  const requests: Request[] = [];
  const { responseHeaders, ...serveOptions } = options ?? {};
  const server = Bun.serve({
    port: 0,
    // An address of its own, out of reach of a client of another test that still dials this port
    // at 127.0.0.1 (`loopbackHost`); the clients' URLs are built from `base` below.
    hostname: loopbackHost(),
    ...serveOptions,
    fetch: keyedLayer(async (request: globalThis.Request) => {
      const url = new URL(request.url);
      // A body that is no JSON object is refused by name, and is neither recorded nor handed to
      // `answer` (`readStandinBody`).
      const { body, refusal } = await readStandinBody(request);
      if (refusal !== undefined) return refusal;
      requests.push({ path: url.pathname, body });
      if (responseHeaders === undefined) return answer(url, body, request);
      const response = await answer(url, body, request);
      for (const [name, value] of Object.entries(responseHeaders()))
        response.headers.set(name, value);
      return response;
    }),
  });
  cleanup.push(async () => {
    await server.stop(true);
  });
  return { requests, base: server.url.origin };
}

/** The stream the stand-in listener's answers and relay frames name, one for every case here. */
export const STANDIN_STREAM_ID = "standin-stream";

/**
 * What a registration answer carries beyond the interest: the consumer, on
 * `/v1/interests/subscribe`, and nothing on any other listener route, which answers an interest
 * alone. The session is the one the request names, `fallbackSessionID` when it names none. The
 * answer itself is `@legion/envoy-client/test/subscribe-answer`'s, which every stand-in listener
 * in this repository builds its consumer answer with, so none of them drifts from what the
 * client accepts: a registration answered without one is refused in the client
 * (`parseSubscribeAnswer`), as the listener's own refusal is, and leaves the session deaf until
 * a later registration is accepted.
 */
export function deliveryFor(
  pathname: string,
  body: { readonly session_id?: unknown } | undefined,
  fallbackSessionID: string
): { readonly delivery?: DeliveryAnswer } {
  if (pathname !== "/v1/interests/subscribe") return {};
  const named = typeof body?.session_id === "string" ? body.session_id : fallbackSessionID;
  return {
    delivery: consumerDelivery(named === "" ? fallbackSessionID : named, {
      streamID: STANDIN_STREAM_ID,
    }),
  };
}

/** What a relay frame needs of a NATS connection; `nats`'s `NatsConnection` is one. Its options,
 * and their `headers`, are optional as `nats`'s own `request` declares them, which is what lets
 * that connection, whose options take a fuller header set, be one; `sendRelayFrame` always
 * sends both. */
export interface RelayConnection {
  request(
    subject: string,
    payload: Uint8Array,
    options?: { readonly timeout: number; readonly headers?: RelayFrameHeaders }
  ): Promise<{ readonly data: Uint8Array }>;
}

/** What a relay frame needs of a NATS header set; `nats`'s `headers()` makes one. */
export interface RelayFrameHeaders {
  set(name: string, value: string): void;
}

/** One frame of the stand-in stream, as `sendRelayFrame` sends it. */
export interface RelayFrame {
  readonly connection: RelayConnection;
  /** Makes an empty header set; `nats`'s `headers` is one. */
  readonly newHeaders: () => RelayFrameHeaders;
  /** The session the listener relays to, which the deliver subject names. */
  readonly sessionID: string;
  /** The subject the stream stored the message on, which the frame carries. */
  readonly subject: string;
  readonly payload: Uint8Array;
  /** Where the stream stored it; one case is one stream, so its frames are ordered by this. */
  readonly seq: number;
  /** When the stream stored it, RFC 3339; now by default. */
  readonly storedAt?: string;
  /** Which delivery of the frame this is; the first by default. */
  readonly delivered?: number;
  /** How long, on the send's own clock, the frame is offered before this fails. Absent, the sends
   *  end at the row's deadline instead (`@legion/test-fixtures/wait`). */
  readonly withinMs?: number;
  /** A run that ended: its error fails the send rather than the deadline does. Without `withinMs`
   *  it does so at once, even while a request waits; with it, when the next request fails. */
  readonly stopped?: { readonly error?: unknown };
}

/**
 * What a session's first answer to a relay frame says about that frame: for each word the
 * protocol holds, whether the session took it, and what the word means there
 * (`createConsumerDelivery`, packages/envoy-client/src/consumer-delivery.ts). `received` is the
 * one word that is a take, since a session sends it as soon as the frame decodes and before it
 * decides what to do with it; every other word is a refusal, and a word this table does not hold
 * is a refusal too, so a word nobody has met yet is never read as a take by default.
 *
 * This is the one place those meanings are written. A reader that spelled them itself read a
 * `nak` as a take, then a second reader did, then this helper read a first `done` as one, so the
 * table and the one case per row that drives it are what make the next word a row rather than a
 * round.
 */
export const relayFirstAnswers = {
  received: { takes: true, means: "the frame decoded, so the session took it" },
  progress: {
    takes: false,
    means: "the session holds a frame unwritten, which no frame is answered with first",
  },
  done: {
    takes: false,
    means: "a frame the session could not decode and dropped, when it comes first",
  },
  nak: { takes: false, means: "the session cannot take the frame" },
} as const satisfies Readonly<
  Record<RelayReply, { readonly takes: boolean; readonly means: string }>
>;

/**
 * The words of that table a frame is taken by, derived from the table itself rather than written
 * again: a row added with `takes: true` is a take here the moment it is added, and a row the
 * producing client's `RelayReply` does not hold is a compile error. Today that is `received`
 * alone.
 */
export type RelayTake = {
  [Word in keyof typeof relayFirstAnswers]: (typeof relayFirstAnswers)[Word]["takes"] extends true
    ? Word
    : never;
}[keyof typeof relayFirstAnswers];

/** What the table says of `word`, which holds no row for a word outside the protocol. */
function relayAnswerMeaning(
  word: string
): { readonly takes: boolean; readonly means: string } | undefined {
  return (
    relayFirstAnswers as Readonly<
      Record<string, { readonly takes: boolean; readonly means: string }>
    >
  )[word];
}

/** Whether `word`, a session's first answer, is one of those, read from the table alone. */
function relayTakes(word: string): word is RelayTake {
  return relayAnswerMeaning(word)?.takes === true;
}

/** Whether `error` is nats.js's own request timeout (its `ErrorCode.Timeout`, `"TIMEOUT"`): the
 * request's own timer ran out before any answer came. */
function isRequestTimeout(error: unknown): boolean {
  return (error as { readonly code?: unknown } | undefined)?.code === "TIMEOUT";
}

/** The header set one send of `frame` carries: the stored subject, sequence, stream, delivery and
 *  time (`decodeRelayFrame`). */
function relayFrameHeaders(frame: RelayFrame): RelayFrameHeaders {
  const headers = frame.newHeaders();
  headers.set(RelayHeader.subject, frame.subject);
  headers.set(RelayHeader.streamSeq, String(frame.seq));
  headers.set(RelayHeader.streamID, STANDIN_STREAM_ID);
  headers.set(RelayHeader.delivered, String(frame.delivered ?? 1));
  headers.set(RelayHeader.storedAt, frame.storedAt ?? new Date().toISOString());
  return headers;
}

/** `answered`, the session's first word to `frame`, as the take it is; a word that takes no frame
 *  throws, naming what it means (`relayFirstAnswers`). */
function relayTake(frame: RelayFrame, answered: string): RelayTake {
  if (relayTakes(answered)) return answered;
  const means = relayAnswerMeaning(answered)?.means ?? "a word the relay protocol does not hold";
  throw new Error(
    `${frame.sessionID} answered ${JSON.stringify(answered)} on ${frame.subject}: ${means}, so it took no frame`
  );
}

/**
 * Sends one frame as the listener's relay of a session's consumer sends it: the stored subject,
 * sequence, stream and time in its headers (`decodeRelayFrame`), on the session's deliver
 * subject. Sent as a request, whose answer is the session's own word: until that session has
 * subscribed the subject the server reports no responder, so the frame goes again, as the one
 * frame it is, and a copy of a frame the session already holds is answered and never shown twice
 * (`createConsumerDelivery`). Most sends are made before the session subscribes its deliver
 * subject, so the sends wait out a real Oh My Pi's start and registration, and end at the row's
 * deadline (`@legion/test-fixtures/wait`); each request may wait as long as the row has left. A
 * frame that names `withinMs` is sent on a bound of its own instead (`sendRelayFrameWithin`).
 *
 * Answers the word the session took the frame with, which is `RelayTake`, the take rows of
 * `relayFirstAnswers` derived from the table itself rather than named again here. What each word
 * a session can answer first means, and which of them is a take, is that table, and this reads
 * the answer through it: a caller that awaits a send would otherwise read a frame the session
 * dropped, or one it refused, as a frame it took.
 */
export async function sendRelayFrame(frame: RelayFrame): Promise<RelayTake> {
  if (frame.withinMs !== undefined) return await sendRelayFrameWithin(frame, frame.withinMs);
  // Whether a request is out, and its outcome once it has one, which each of the wait's asks
  // reads rather than awaits, so a run that ended (`stopped`) fails the send at once even while a
  // request waits; and the error the last request met from the server, which a send that reaches
  // the deadline names.
  let requested = false;
  let reply: { readonly answered: string } | { readonly error: unknown } | undefined;
  let lastError: unknown;
  const send = () => {
    // nats.js refuses a timeout below 1 at once, with an error of its own ("timeout",
    // ErrorCode.InvalidOption), and takes 0 as its default of a second. So each request is given
    // the whole milliseconds the row has left, and none is made once less than one is left, which
    // leaves the deadline to end the wait with the server's last answer as its cause.
    const left = Math.floor(timeLeft());
    if (left < 1) return;
    const request = frame.connection.request(deliverSubject(frame.sessionID), frame.payload, {
      timeout: left,
      headers: relayFrameHeaders(frame),
    });
    requested = true;
    void request.then(
      (answer) => {
        reply = { answered: new TextDecoder().decode(answer.data) };
      },
      (error: unknown) => {
        reply = { error };
      }
    );
  };
  let taken: { readonly answered: string };
  try {
    taken = await until(`${frame.sessionID} to answer a relay frame on ${frame.subject}`, () => {
      if (frame.stopped?.error !== undefined) throw frame.stopped.error;
      if (reply === undefined) {
        if (!requested) send();
        return undefined;
      }
      if ("answered" in reply) return reply;
      // A request's own timeout is the row's deadline arriving (each request waits as long as the
      // row has left), not an answer: the request stands unanswered, nothing is sent again, and the
      // error kept is the server's last answer. Taken as an error, a timeout that fired before the
      // 503 of a send made just ahead of the deadline came back would name the deadline as the
      // cause, and a loaded machine would decide which of the two a no-responders send names.
      if (isRequestTimeout(reply.error)) return undefined;
      // Any other error, a 503 while the session has not subscribed its deliver subject among
      // them, sends the frame again: such a session emits no signal, and only the next send finds
      // it subscribed.
      lastError = reply.error;
      reply = undefined;
      requested = false;
      return undefined;
    });
  } catch (error) {
    if (frame.stopped?.error !== undefined && error === frame.stopped.error) throw error;
    // A send whose deadline came while a request was out names that, and the error the request
    // before it met as well: which of the two the deadline found depends on scheduling, while the
    // error an earlier request met (a 503 with no responder) is the fact the send stopped on. With
    // no request out, it names the error the last request met, or, where none met one, what ended
    // the wait.
    const unanswered = "its last send was still unanswered";
    const cause = requested
      ? lastError === undefined
        ? unanswered
        : `${unanswered}, and the one before it met ${String(lastError)}`
      : String(lastError ?? error);
    throw new Error(`${frame.sessionID} took no relay frame on ${frame.subject}: ${cause}`, {
      cause: error,
    });
  }
  return relayTake(frame, taken.answered);
}

/**
 * `sendRelayFrame` for a frame that names a bound of its own: each request waits a second, and a
 * request that fails is sent again a tenth of a second later, until the session takes the frame
 * or `within` ms have passed on the real clock since the first.
 */
async function sendRelayFrameWithin(frame: RelayFrame, within: number): Promise<RelayTake> {
  const deadline = Date.now() + within;
  for (;;) {
    const headers = relayFrameHeaders(frame);
    let answered: string;
    try {
      const reply = await frame.connection.request(deliverSubject(frame.sessionID), frame.payload, {
        timeout: 1_000,
        headers,
      });
      answered = new TextDecoder().decode(reply.data);
    } catch (error) {
      if (frame.stopped?.error !== undefined) throw frame.stopped.error;
      if (Date.now() > deadline) {
        throw new Error(
          `${frame.sessionID} took no relay frame on ${frame.subject} within ` +
            `${within} ms: ${String(error)}`
        );
      }
      // A real clock, deliberately: a session that has not yet subscribed its deliver subject
      // emits no signal here — the server only answers the next send with no responder.
      await Bun.sleep(100);
      continue;
    }
    return relayTake(frame, answered);
  }
}

/** A message published to the role topic `topic`, as the listener's role lane forwards it to the
 * holder's own subject: the envelope keeps the role topic, and its key is minted from `label` as
 * the lane mints one. It is the payload a case hands `sendRelayFrame` for a role message
 * (extensions/card-delivery-omp.test.ts in packages/pi-envoy builds the same). */
export function roleLaneEnvelope(topic: string, summary: string, label: string): string {
  const minted = createHash("sha256").update(label).digest("hex").slice(0, 32);
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "envoy",
    source_event_id: `source-${label}`,
    topic,
    dedupe_key: `envoy.role.forward.publish.${minted}`,
    issued_at: Date.now(),
    payload_summary: summary,
    trace_id: `trace-${label}`,
  });
}

/** One page of JetStream's `$JS.API.STREAM.NAMES` answer, or its error. */
const StreamNamesPage = z.object({
  total: z.number().optional(),
  streams: z.array(z.string()).nullable().optional(),
  error: z.object({ code: z.number(), description: z.string() }).optional(),
});

/** JetStream's `$JS.API.STREAM.DELETE.<name>` answer, or its error. */
const StreamDeleted = z.object({
  success: z.boolean().optional(),
  error: z
    .object({ code: z.number(), err_code: z.number().optional(), description: z.string() })
    .optional(),
});

/** JetStream's error code for a stream it does not hold (`JSStreamNotFoundErr`), which its
 * answer carries with code 404 and "stream not found". */
const STREAM_NOT_FOUND = 10059;

/** The streams on the server that capture a session's relay subject, by JetStream's own match. */
async function relayCapturingStreams(connection: RelayConnection): Promise<string[]> {
  const subject = deliverSubject("*");
  const names: string[] = [];
  for (;;) {
    let reply: { readonly data: Uint8Array };
    try {
      reply = await connection.request(
        "$JS.API.STREAM.NAMES",
        new TextEncoder().encode(JSON.stringify({ subject, offset: names.length })),
        { timeout: 5_000 }
      );
    } catch (error) {
      // nats.js names the server's no-responders status "503": a server without JetStream holds
      // no stream, so none captures the subject.
      if (names.length === 0 && error instanceof Error && "code" in error && error.code === "503") {
        return names;
      }
      throw new Error(`list the NATS server's streams on ${subject}: ${String(error)}`);
    }
    const page = StreamNamesPage.parse(JSON.parse(new TextDecoder().decode(reply.data)));
    if (page.error !== undefined) {
      throw new Error(`list the NATS server's streams on ${subject}: ${page.error.description}`);
    }
    const streams = page.streams ?? [];
    names.push(...streams);
    if (streams.length === 0 || names.length >= (page.total ?? 0)) return names;
  }
}

/**
 * Deletes every JetStream stream on the server `connection` reaches that captures a session's
 * relay subject (`deliverSubject`), and answers their names. Every case that sends frames with
 * `sendRelayFrame` calls it once it holds its connection, before its first frame. The
 * connection's `request` rejects a request nobody answers with an error whose `code` is "503", as
 * nats.js does: a server without JetStream holds no stream, and nothing is deleted there.
 *
 * A stream whose subjects take a relay subject answers each frame itself, with its publish ack
 * (`{"stream":"ENVOY_NOTIFICATIONS","seq":2}`), beside the session that holds the subject, and a
 * request takes whichever answer comes first: that ack reads as "a word the relay protocol does
 * not hold", and a frame to a subject nobody holds is answered where it should meet no responder.
 * Envoy's own stream never takes one (`DeliverSubjectPrefix`, packages/envoy/internal/bus/stream.go:
 * a relay frame travels over core NATS). The daemon's Go tests make ENVOY_NOTIFICATIONS on all of
 * `notifications.>`, and on a server both suites share (LEGION_TEST_NATS_URL in a pod with no
 * Docker) a stream a Go test leaves there stays for the Bun tests that run next. Deleting it is
 * what testnats.URL does to every stream on that server for each Go test; this deletes only the
 * streams that capture a relay subject, and fails naming any it could not.
 *
 * Two cases can call it at once (pi-legion's `bun test --parallel` runs files side by side), both
 * list the same stream, and the one whose delete comes second is answered "stream not found". A
 * stream that is gone is what that call wanted, so the answer counts as deleted; the list read
 * again after the deletes is what proves none is left, and it fails naming any stream it finds.
 */
export async function deleteRelayCapturingStreams(
  connection: RelayConnection
): Promise<readonly string[]> {
  const found = await relayCapturingStreams(connection);
  for (const name of found) {
    const reply = await connection.request(`$JS.API.STREAM.DELETE.${name}`, new Uint8Array(), {
      timeout: 5_000,
    });
    const deleted = StreamDeleted.parse(JSON.parse(new TextDecoder().decode(reply.data)));
    if (deleted.success === true || deleted.error?.err_code === STREAM_NOT_FOUND) continue;
    throw new Error(
      `delete the NATS server's stream ${name}, which captures a relay subject: ${deleted.error?.description ?? "no success in its answer"}`
    );
  }
  const left = await relayCapturingStreams(connection);
  if (left.length > 0) {
    throw new Error(
      `the NATS server still holds streams that capture a relay subject: ${left.join(", ")}`
    );
  }
  return found;
}

/** One provider the stand-in serves and the models it offers under it. Every provider is the same
 * stand-in at the same base URL, so a case that needs two models tells them apart by the `model`
 * of the Messages request it is answering. */
export interface StandinProvider {
  /** The provider key, as a selector's first half (`standin` in `standin/standin-model`). */
  readonly provider: string;
  /** The model ids, in the order the profile lists them; the first of the first provider is what
   * every model role names. */
  readonly models: readonly string[];
  /** The models also take images, which makes snapcompact a compaction method they can run; text
   * only by default. */
  readonly images?: boolean;
  /** The API the provider speaks: Anthropic Messages under `${base}/anthropic` by default, or
   * OpenAI Chat Completions under `${base}/openai` (`${base}/openai/chat/completions`), the API
   * of Oh My Pi's OpenRouter and Vercel AI Gateway models, whose compat routing is the only one
   * that carries an `@upstream` pin (`OpenAICompat.openRouterRouting`,
   * `packages/ai/src/providers/openai-shared.ts:741-760` at the pinned tag). The pane's own
   * gateway answers only Messages requests; a case answers the others from `answer`. */
  readonly api?: "openai-completions";
}

/** What `writeStandinProfile` writes when a caller names no providers: the one model every pane
 * that needs no chain runs on. */
export const DEFAULT_STANDIN_PROVIDERS: readonly StandinProvider[] = [
  { provider: "standin", models: ["standin-model"] },
];

/** The model roles a stand-in profile maps to its first model. A pane that asks for another role,
 * such as `deep`, adds it. */
export const STANDIN_MODEL_ROLES: readonly string[] = [
  "default",
  "smol",
  "slow",
  "plan",
  "task",
  "commit",
  "tiny",
  "vision",
  "advisor",
];

/** The models.yml of a stand-in profile: each provider at `base`, keyed by a literal like a plain
 * API-key caller, with its models. */
export function standinModelsYml(
  base: string,
  providers: readonly StandinProvider[] = DEFAULT_STANDIN_PROVIDERS
): string {
  return [
    "providers:",
    ...providers.flatMap(({ provider, models, images, api }) => [
      `  ${provider}:`,
      `    baseUrl: ${base}/${api === "openai-completions" ? "openai" : "anthropic"}`,
      "    auth: apiKey",
      `    api: ${api ?? "anthropic-messages"}`,
      "    apiKey: standin-key",
      "    models:",
      ...models.flatMap((id) => [
        `      - id: ${id}`,
        `        name: Stand-in ${id}`,
        "        reasoning: false",
        `        input: ${images === true ? "[text, image]" : "[text]"}`,
        "        contextWindow: 200000",
        "        maxTokens: 8000",
        "        cost: {input: 0, output: 0, cacheRead: 0, cacheWrite: 0}",
      ]),
    ]),
    "",
  ].join("\n");
}

/**
 * Writes the profile under `home`: the stand-in at `base` as its providers, each keyed by a
 * literal like a plain API-key caller, every model role on the first model of the first provider,
 * and every provider a devbox or runner could answer from without it disabled, so no turn reaches
 * a real model. `config` lines are appended to config.yml. The option `providers` names what the
 * case's own models are — a fallback chain needs a second model to step to — and defaults to the
 * single `standin/standin-model` every other case runs on. The option `registered` names the
 * providers a case's own extension registers at runtime (`pi.registerProvider`): models.yml
 * carries none of them, but `enabledModels` must still name each, or the session lists none of its
 * models and `set_model` answers "Model not found".
 */
export async function writeStandinProfile(
  home: string,
  base: string,
  config: readonly string[] = [],
  {
    providers = DEFAULT_STANDIN_PROVIDERS,
    registered = [],
  }: { providers?: readonly StandinProvider[]; registered?: readonly string[] } = {}
): Promise<void> {
  const agent = path.join(home, ".omp", "agent");
  const first = providers[0];
  const firstModel = first?.models[0];
  if (first === undefined || firstModel === undefined) {
    throw new Error("a stand-in profile needs at least one provider with one model");
  }
  // What every model role names: the first model of the first provider.
  const role = `${first.provider}/${firstModel}`;
  await writeFile(path.join(agent, "models.yml"), standinModelsYml(base, providers));
  await writeFile(
    path.join(agent, "config.yml"),
    [
      "enabledModels:",
      ...providers.map(({ provider }) => `  - ${provider}/*`),
      ...registered.map((provider) => `  - ${provider}/*`),
      "disabledProviders: [amazon-bedrock, bedrock-mantle, google, google-vertex, ollama, llama.cpp, lm-studio]",
      "modelRoles:",
      ...STANDIN_MODEL_ROLES.map((name) => `  ${name}: ${role}`),
      ...config,
      "",
    ].join("\n")
  );
}

type RpcReply = {
  readonly promise: Promise<Record<string, unknown>>;
  resolve(value: Record<string, unknown>): void;
  reject(error: unknown): void;
};

export interface Rpc {
  /** Writes one RPC command to omp's stdin. */
  send(command: Record<string, unknown>): void;
  /** Sends a command and awaits its own response, rejecting an RPC refusal with its body. */
  command(command: Record<string, unknown>): Promise<Record<string, unknown>>;
  /**
   * Sends a prompt and awaits its own `prompt_result` frame, which the host writes once all the
   * work the prompt caused has settled: an extension command's handler, which the host's response
   * to the prompt does not wait for (it answers once the command is routed), and a turn's yield
   * (`rpc-prompt-results.ts` of the pinned Oh My Pi). A prompt the host answers with
   * `agentInvoked: false` is owed no such frame, and that answer is its result. Rejects an RPC
   * refusal with its body, as `command` does; a result's own status is the caller's to read.
   */
  prompt(message: string): Promise<Record<string, unknown>>;
  /** Closes omp's stdin and waits for it to exit. */
  end(): Promise<void>;
  /**
   * Rejects, naming omp's stderr, once omp closes its RPC stream, as it does when it exits. Race it
   * against a step's own settle; it carries a handler, so a case that has settled never sees it.
   */
  readonly closed: Promise<never>;
  /**
   * The status omp exited with, for a case whose proposition is the exit itself: the stall
   * watch's last step ends the worker with a status the daemon reads as a death
   * (`pi-legion/extensions/legion-stall-watchdog-omp.test.ts`). It settles only when omp has
   * exited, so a case that expects it alive races it against its own clock.
   */
  readonly exited: Promise<number>;
  /** The process id of the omp it started: the one process whose own steps a timer record a
   *  case hands it through the environment is read for. */
  readonly pid: number;
}

/** The optional session keys a `get_state` response actually reports. */
export function rpcSessionState(data: unknown): { sessionFile?: string; sessionId?: string } {
  const state: { sessionFile?: string; sessionId?: string } = {};
  if (typeof data !== "object" || data === null) return state;
  if ("sessionFile" in data && typeof data.sessionFile === "string")
    state.sessionFile = data.sessionFile;
  if ("sessionId" in data && typeof data.sessionId === "string") state.sessionId = data.sessionId;
  return state;
}

/**
 * RPC protocol v2's reassembly (`RpcFrameDecoder` in the host's `rpc-frame.ts`): `push` takes each
 * parsed physical line and answers the logical frame it completes, nothing while a chunked frame
 * is still arriving, and throws on a broken chunk sequence.
 */
export interface RpcFrameDecoder {
  push(value: unknown): object | undefined;
}

/**
 * Starts `omp --mode rpc` in `workspace` with only `extensions` loaded — absolute paths, since this
 * module lives in another package than its callers (pass `path.join(import.meta.dir, …)`) — no
 * skills, rules, LSP or title call, its transcripts under `sessions`, `home` as HOME and `bin`, when
 * given, first on PATH. With `skills` omp discovers skills as a session does, from `home`,
 * `workspace` and the loaded extensions: `--no-skills` leaves the session no skill at all, so a
 * `skill://` URL names no file for any tool. `args` go on the command line after those flags,
 * which is where a second life of one pane names `--resume <session>`. `onFrame` gets each RPC
 * frame omp prints, in order: with `decoder`, a frame protocol v2 sends in chunks reaches it once,
 * reassembled. Both of omp's streams are read to the end, so a full pipe never blocks it, and the
 * child is killed at cleanup.
 */
export function spawnRpc(
  binary: string,
  options: {
    readonly extensions: readonly string[];
    readonly home: string;
    readonly workspace: string;
    readonly sessions: string;
    readonly bin?: string;
    readonly skills?: boolean;
    readonly env: Record<string, string>;
    readonly args?: readonly string[];
    readonly onFrame: (frame: object) => void;
    /** This child's own v2 decoder, through which every line it prints passes (`protocolV2`). */
    readonly decoder?: RpcFrameDecoder;
  },
  cleanup: Cleanup
): Rpc {
  let nextCommand = 0;
  const pending = new Map<string, RpcReply>();
  /** The `prompt_result` frames owed to `prompt` calls, by the command id they carry. */
  const results = new Map<string, RpcReply>();
  const child = Bun.spawn(
    [binary, "--mode", "rpc", ...ompFlags(options), ...(options.args ?? [])],
    {
      cwd: options.workspace,
      env: { ...ompEnv(options), ...options.env },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  cleanup.push(async () => {
    child.kill("SIGKILL");
    await child.exited;
  });

  // omp's stderr, read to its end for `closed`'s message and, where a run keeps evidence
  // (`paneEvidence`), written there as it comes, so a child that never settles leaves it too.
  const evidence = paneEvidence(options.home);
  let kept: number | undefined;
  if (evidence !== undefined) {
    mkdirSync(evidence, { recursive: true });
    kept = openSync(path.join(evidence, `omp-${child.pid}.stderr`), "a");
  }
  const stderr = (async (): Promise<string> => {
    const chunks: Uint8Array[] = [];
    try {
      for await (const chunk of child.stderr) {
        chunks.push(chunk);
        if (kept !== undefined) writeSync(kept, chunk);
      }
    } finally {
      if (kept !== undefined) closeSync(kept);
    }
    return new TextDecoder().decode(Buffer.concat(chunks));
  })();
  const closed = (async (): Promise<never> => {
    const pieces: string[] = [];
    for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) {
      let start = 0;
      for (
        let newline = chunk.indexOf("\n");
        newline !== -1;
        newline = chunk.indexOf("\n", start)
      ) {
        pieces.push(chunk.slice(start, newline));
        const line: unknown = JSON.parse(pieces.join(""));
        pieces.length = 0;
        start = newline + 1;
        const frame = options.decoder === undefined ? line : options.decoder.push(line);
        if (typeof frame === "object" && frame !== null) {
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            const reply = pending.get(String(frame.id));
            if (reply !== undefined) {
              pending.delete(String(frame.id));
              if ("success" in frame && frame.success === false) {
                reply.reject(new Error(`omp refused RPC command: ${JSON.stringify(frame)}`));
              } else {
                reply.resolve(frame as Record<string, unknown>);
              }
            }
          }
          if ("type" in frame && frame.type === "prompt_result" && "id" in frame) {
            const result = results.get(String(frame.id));
            if (result !== undefined) {
              results.delete(String(frame.id));
              result.resolve(frame as Record<string, unknown>);
            }
          }
          options.onFrame(frame);
        }
      }
      if (start < chunk.length) pieces.push(chunk.slice(start));
    }
    throw new Error(`omp closed its RPC stream before the step settled:\n${await stderr}`);
  })();
  closed.catch(() => undefined);

  /** Writes `command` under a fresh id and awaits the host's response to that id. */
  const answer = async (
    command: Record<string, unknown>,
    id: string
  ): Promise<Record<string, unknown>> => {
    const { type } = command;
    const reply = Promise.withResolvers<Record<string, unknown>>();
    pending.set(id, reply);
    child.stdin.write(`${JSON.stringify({ ...command, id })}\n`);
    child.stdin.flush();
    try {
      return await settled(
        `omp to answer ${String(type)} (${id})`,
        Promise.race([reply.promise, closed])
      );
    } finally {
      pending.delete(id);
    }
  };

  return {
    send(command) {
      child.stdin.write(`${JSON.stringify(command)}\n`);
      child.stdin.flush();
    },
    command: (command) => answer(command, `harness-${++nextCommand}`),
    async prompt(message) {
      const id = `harness-${++nextCommand}`;
      // Registered before the prompt is written, so a result written at once is not missed.
      const result = Promise.withResolvers<Record<string, unknown>>();
      results.set(id, result);
      try {
        const admitted = await answer({ type: "prompt", message }, id);
        const { data } = admitted;
        if (
          typeof data === "object" &&
          data !== null &&
          "agentInvoked" in data &&
          data.agentInvoked === false
        ) {
          return admitted;
        }
        return await settled(
          `omp to report the result of its prompt (${id})`,
          Promise.race([result.promise, closed])
        );
      } finally {
        results.delete(id);
      }
    },
    async end() {
      child.stdin.end();
      await child.exited;
    },
    closed,
    exited: child.exited,
    pid: child.pid,
  };
}

/** The flags `spawnRpc` and `spawnInteractive` start omp with: only `extensions` loaded, and no
 *  skills unless `skills` is set. */
function ompFlags(options: {
  readonly extensions: readonly string[];
  readonly workspace: string;
  readonly sessions: string;
  readonly skills?: boolean;
}): string[] {
  return [
    "--no-extensions",
    ...options.extensions.flatMap((file) => ["-e", file]),
    ...(options.skills === true ? [] : ["--no-skills"]),
    "--no-rules",
    "--no-lsp",
    "--no-title",
    "--session-dir",
    options.sessions,
    "--cwd",
    options.workspace,
  ];
}

/** The size of each thread pool of a test's omp: the size CI's 4-CPU runners give it. */
const OMP_POOL_THREADS = "4";

/** The environment `spawnRpc` and `spawnInteractive` start omp with: `home` as HOME, `bin` first
 * on PATH, this process's temporary directory as TMPDIR, TMP and TEMP (`childTempEnv`), no XDG
 * variable, Bun's transpiler cache off, since omp transpiles each extension it loads and would
 * otherwise keep every one under `home` (408 files in one run of `dispatch-first-omp.test.ts`),
 * and each of omp's thread pools at `OMP_POOL_THREADS`. Left to itself, omp sizes each pool
 * from the machine's CPU count: on Linux and macOS its natives' two Tokio runtimes
 * (`TOKIO_WORKER_THREADS`) take one worker per CPU up to 64 each and Rayon's global pool
 * (`RAYON_NUM_THREADS`) one per CPU up to 16, the directory walker lists 8 directories at once
 * on Linux and 4 on macOS, at most one per CPU (`PI_WALK_WORKERS`), and Bun's work pool
 * (`UV_THREADPOOL_SIZE`) takes one thread per CPU. Before the natives capped their pools, one omp
 * on a 288-CPU machine held 1,333 threads, so a suite that runs a few at once passed a 4,096-task
 * limit there at any worker count. With each pool fixed, the threads a test's omp starts are the
 * same on every machine. */
function ompEnv(options: { readonly home: string; readonly bin?: string }): Record<string, string> {
  return {
    ...bunCacheOff,
    HOME: options.home,
    PATH: [options.bin, "/usr/local/bin:/usr/bin:/bin"].filter(Boolean).join(":"),
    ...childTempEnv(),
    TOKIO_WORKER_THREADS: OMP_POOL_THREADS,
    RAYON_NUM_THREADS: OMP_POOL_THREADS,
    PI_WALK_WORKERS: OMP_POOL_THREADS,
    UV_THREADPOOL_SIZE: OMP_POOL_THREADS,
  };
}

/** `file`, for a `--preload` word a case writes into a child's `BUN_OPTIONS`, in whichever form
 *  the case writes it. Bun splits `BUN_OPTIONS` on whitespace, so a path that holds any is refused,
 *  naming it, rather than handed to the child as two words. */
export function bunOptionsPath(file: string): string {
  if (/\s/.test(file)) throw new Error(`BUN_OPTIONS cannot carry the preload's path ${file}`);
  return file;
}

/** The transcript files under `sessions`, oldest first: one per life of a session, each named
 *  `<timestamp>_<sessionId>.jsonl`, which sorts chronologically. */
async function transcripts(sessions: string): Promise<string[]> {
  return (await readdir(sessions, { recursive: true }))
    .filter((file) => file.endsWith(".jsonl"))
    .sort()
    .map((file) => path.join(sessions, file));
}

/** The session a resume reopens (`--resume <id>` among `spawnRpc`'s `args`): the newest
 *  transcript's id under `sessions`, the `<sessionId>` of its name. */
export async function resumeId(sessions: string): Promise<string> {
  const newest = (await transcripts(sessions)).at(-1);
  if (newest === undefined) throw new Error(`no transcript to resume under ${sessions}`);
  const named = /^[^_]+_(.+)\.jsonl$/.exec(path.basename(newest));
  if (named?.[1] === undefined) throw new Error(`cannot read a session id from ${newest}`);
  return named[1];
}

export interface Interactive {
  /**
   * The screen as the terminal renders it now, scrollback included: one string, each row's
   * trailing blanks trimmed and the trailing empty rows dropped. It holds only what the emulator
   * has parsed so far, so a case polls it.
   */
  screen(): string;
  /** Types `data` at the terminal, as keystrokes: `\r` is Enter, a lone `\x1b` is Esc. */
  write(data: string): void;
  /**
   * Resolves with omp's exit code once it exits and the screen holds every byte read from the
   * terminal by then, so a case that fails on the exit can show what omp printed last.
   */
  readonly exited: Promise<number>;
}

/**
 * Starts interactive `omp` (the TUI, no `--mode`) under a pseudo-terminal of `cols` × `rows`
 * (120 × 40 by default), with `spawnRpc`'s flags and environment, then `args` on its command line
 * (an `--append-system-prompt <prompt>`, a positional word Oh My Pi runs once its startup is over).
 * TERM is `xterm-256color` and OMP_SKIP_SETUP skips the first-run setup wizard, so the TUI starts
 * straight into the session; `env` is spread last. Every byte omp writes to the terminal is fed to
 * a headless xterm of the same size, which `screen` reads. The child is killed at cleanup.
 */
export function spawnInteractive(
  binary: string,
  options: {
    readonly extensions: readonly string[];
    readonly home: string;
    readonly workspace: string;
    readonly sessions: string;
    readonly bin?: string;
    readonly env: Record<string, string>;
    readonly args: readonly string[];
    readonly cols?: number;
    readonly rows?: number;
  },
  cleanup: Cleanup
): Interactive {
  const { cols = 120, rows = 40 } = options;
  const emulator = new Terminal({ cols, rows, allowProposedApi: true });
  const terminal = new Bun.Terminal({
    cols,
    rows,
    data(_terminal, data) {
      emulator.write(data);
    },
  });
  const child = Bun.spawn([binary, ...ompFlags(options), ...options.args], {
    cwd: options.workspace,
    env: { ...ompEnv(options), TERM: "xterm-256color", OMP_SKIP_SETUP: "1", ...options.env },
    terminal,
  });
  cleanup.push(async () => {
    child.kill("SIGKILL");
    await child.exited;
    terminal.close();
    emulator.dispose();
  });

  return {
    screen() {
      const buffer = emulator.buffer.active;
      const lines: string[] = [];
      for (let row = 0; row < buffer.length; row++) {
        lines.push(buffer.getLine(row)?.translateToString(true) ?? "");
      }
      return lines.join("\n").replace(/\n+$/, "");
    },
    write(data) {
      terminal.write(data);
    },
    exited: child.exited.then(
      // The emulator parses what it is fed asynchronously; an empty write's callback runs once
      // everything before it is parsed.
      (code) => new Promise<number>((resolve) => emulator.write("", () => resolve(code)))
    ),
  };
}

/**
 * The Anthropic Messages stream for one scripted reply. `inputTokens` is the input usage its
 * `message_start` reports, which a caller raises to push the session past a compaction threshold.
 */
export function messageStream(blocks: readonly Block[], id: string, inputTokens = 5): string {
  const events: [string, unknown][] = [
    [
      "message_start",
      {
        type: "message_start",
        message: {
          id,
          type: "message",
          role: "assistant",
          model: "standin-model",
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: { input_tokens: inputTokens, output_tokens: 1 },
        },
      },
    ],
  ];
  blocks.forEach((block, index) => {
    if (block.type === "text") {
      events.push([
        "content_block_start",
        { type: "content_block_start", index, content_block: { type: "text", text: "" } },
      ]);
      events.push([
        "content_block_delta",
        { type: "content_block_delta", index, delta: { type: "text_delta", text: block.text } },
      ]);
    } else {
      events.push([
        "content_block_start",
        {
          type: "content_block_start",
          index,
          content_block: {
            type: "tool_use",
            id: `toolu_${id}_${index}`,
            name: block.name,
            input: {},
          },
        },
      ]);
      events.push([
        "content_block_delta",
        {
          type: "content_block_delta",
          index,
          delta: { type: "input_json_delta", partial_json: JSON.stringify(block.input) },
        },
      ]);
    }
    events.push(["content_block_stop", { type: "content_block_stop", index }]);
  });
  const stopReason = blocks.some((block) => block.type === "tool_use") ? "tool_use" : "end_turn";
  events.push([
    "message_delta",
    {
      type: "message_delta",
      delta: { stop_reason: stopReason, stop_sequence: null },
      usage: { output_tokens: 1 },
    },
  ]);
  events.push(["message_stop", { type: "message_stop" }]);
  return events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join("");
}

/** What one refusal says: the filter's category and explanation, and whatever the model sent
 * before it refused. */
export interface Refusal {
  /** The category Anthropic's `stop_details` names, which the host writes into the message's
   * error text as `Refusal (<category>): <explanation>`. */
  readonly category?: string;
  readonly explanation?: string;
  /** Text the model streamed before the refusal, committed by the time it came. The host sends a
   * refusal that follows no output to the same model up to two more times and then walks its own
   * fallback chain, and ends the turn where it is for one that follows text
   * (`coding-agent/src/session/turn-recovery.ts:2478-2512` and `:3920-3930` at the pinned tag:
   * committed text is replay-unsafe), so this is the one thing that decides which of the two
   * walks a case proves. */
  readonly text?: string;
}

/**
 * The Anthropic Messages stream of one refused turn: a `message_delta` whose `stop_reason` is
 * `refusal` and whose `stop_details` names the category
 * (`packages/ai/src/providers/anthropic.ts:3342-3350` at the pinned tag). The host reads it as an
 * assistant message with `stopReason: "error"`, `stopDetails.type: "refusal"` and an
 * `errorMessage` of `Refusal (<category>): <explanation>`, which is what
 * `classifyProviderTurn` (`@legion/pi-shared/provider-refusal`) calls a content filter. It
 * carries no `fallback_credit_token`: a refusal that carries one sends the host to the provider's
 * own server-side handoff instead of its chain.
 */
export function refusalStream(id: string, refusal: Refusal = {}): string {
  const { category = "cyber", explanation = "Declined", text } = refusal;
  const events: [string, unknown][] = [
    [
      "message_start",
      {
        type: "message_start",
        message: {
          id,
          type: "message",
          role: "assistant",
          model: "standin-model",
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: { input_tokens: 5, output_tokens: 1 },
        },
      },
    ],
  ];
  if (text !== undefined) {
    events.push([
      "content_block_start",
      { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
    ]);
    events.push([
      "content_block_delta",
      { type: "content_block_delta", index: 0, delta: { type: "text_delta", text } },
    ]);
    events.push(["content_block_stop", { type: "content_block_stop", index: 0 }]);
  }
  events.push([
    "message_delta",
    {
      type: "message_delta",
      delta: {
        stop_reason: "refusal",
        stop_sequence: null,
        stop_details: { type: "refusal", category, explanation },
      },
      usage: { output_tokens: 1 },
    },
  ]);
  events.push(["message_stop", { type: "message_stop" }]);
  return events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join("");
}

/**
 * Oh My Pi's date/cwd reminder (`packages/coding-agent/src/prompts/system/date-cwd-reminder.md` at
 * the pin) at the start of a text, with the newline or two the host puts between it and the
 * text it leads. The host sends the reminder in one of two forms (`DateCwdReminderInjector`,
 * `packages/coding-agent/src/session/date-cwd-reminder.ts`): ahead of a user turn that is new since
 * the session's previous request, or, when the local date or the working directory has changed
 * since then and the request holds no such turn, as a message of its own after the request's
 * newest message, where it stays in every later request.
 */
const DATE_CWD_REMINDER = /^<system-reminder>\nToday: [^\n]*\n<\/system-reminder>(\n\n?|$)/;

/** `message` without the host's date/cwd reminder: the reminder taken off the start of its text,
 *  and undefined when the reminder was the whole message. */
function withoutDateCwdReminder(message: unknown): unknown {
  if (typeof message !== "object" || message === null || !("content" in message)) return message;
  const { content } = message;
  if (typeof content === "string") {
    const rest = content.replace(DATE_CWD_REMINDER, "");
    if (rest === content) return message;
    return rest === "" ? undefined : { ...message, content: rest };
  }
  if (!Array.isArray(content)) return message;
  const [first, ...others] = content;
  if (typeof first !== "object" || first === null || !("text" in first)) return message;
  if (typeof first.text !== "string") return message;
  const rest = first.text.replace(DATE_CWD_REMINDER, "");
  if (rest === first.text) return message;
  const kept = rest === "" ? others : [{ ...first, text: rest }, ...others];
  return kept.length === 0 ? undefined : { ...message, content: kept };
}

/**
 * A Messages request's messages as the session sent them, without the host's date/cwd reminder in
 * either form (`DATE_CWD_REMINDER`), so a case that reads a request's newest message, or a message
 * by its place or its exact text, reads the same on a run that crosses midnight as on one that
 * does not. Measured in the stall watch's live proof
 * (`pi-legion/extensions/legion-stall-watchdog-omp.test.ts`): with the pane's local date moved on
 * between two requests, the second ended with the reminder as a message of its own, so a case that
 * took its last message for the one that started the turn waited for a turn that had already run,
 * as a case that runs across midnight UTC does.
 */
export function ownMessages(body: Record<string, unknown>): unknown[] {
  const { messages: listed } = body;
  const messages: unknown[] = Array.isArray(listed) ? listed : [];
  return messages.map(withoutDateCwdReminder).filter((message) => message !== undefined);
}

/** The line pi-envoy writes when it read no list to carry (`sessionAnswersFailureLine`, whose
 *  reason holds no line break). */
const ANSWERS_FAILURE_LINE =
  /^\[Dispatch: people's answers from the last 72 hours could not be read \([^\n]*\); run `dispatch answers`\.\]$/;

/** The sentence a list of people's answers ends with (`SESSION_ANSWERS_REPLACES`,
 *  packages/pi-envoy/src/session-answers-context.ts), as this file's own bytes. */
const ANSWERS_LIST_END =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";

/**
 * Whether `message` is people's answers as pi-envoy appends them after a request's newest message
 * (`withSessionAnswers`): a user message whose whole text, its string or its text blocks one per
 * line, is the failure line or a list from its marker (`SESSION_ANSWERS_MARKER`) to its closing
 * sentence. Any other message, one that only begins like them among them, is a message a turn can
 * start on.
 */
function isPeoplesAnswers(message: unknown): boolean {
  if (typeof message !== "object" || message === null || !("role" in message)) return false;
  if (message.role !== "user" || !("content" in message)) return false;
  const { content } = message;
  let text: string;
  if (typeof content === "string") {
    text = content;
  } else if (
    Array.isArray(content) &&
    content.length > 0 &&
    content.every(
      (block) =>
        typeof block === "object" &&
        block !== null &&
        "type" in block &&
        block.type === "text" &&
        "text" in block &&
        typeof block.text === "string"
    )
  ) {
    text = content.map((block: { text: string }) => block.text).join("\n");
  } else {
    return false;
  }
  return (
    ANSWERS_FAILURE_LINE.test(text) ||
    (text.startsWith(SESSION_ANSWERS_MARKER) && text.endsWith(ANSWERS_LIST_END))
  );
}

/**
 * The newest of a Messages request's own messages (`ownMessages`) that is not people's answers
 * (`isPeoplesAnswers`), as JSON: the message the turn the request asks for was started on.
 * pi-envoy reads people's answers before every model request and appends the list, or the line
 * saying it could not be read, after the request's newest message; a read that misses its 800 ms
 * (`SESSION_ANSWERS_DEADLINE_MS`) puts that line on whatever request it was. In the pr-10206 merge
 * group's run 50347992983 a stale-ask continuation's request ended with that line, after its
 * reminder.
 */
export function newestMessage(body: Record<string, unknown>): string {
  return JSON.stringify(
    ownMessages(body).findLast((message) => !isPeoplesAnswers(message)) ?? null
  );
}

/**
 * Whether a Messages request is a side turn rather than a turn. The host sends one as an
 * ordinary Messages request over a snapshot of the conversation whose newest message is the
 * `<btw>` block around the question, which pi-envoy adds for `ctx.runEphemeralTurn` — so the
 * stand-in answers it distinctly and nothing about it reaches the transcript.
 */
export function isSelfCheck(request: Request): boolean {
  return newestMessage(request.body).includes("<btw>");
}

/** A `tool_result` block as the host sent it back to the gateway. */
export interface ToolResult {
  readonly tool_use_id: string;
  readonly is_error: boolean;
  /** The result's string content, or its text blocks joined. */
  readonly text: string;
}

/** The `tool_result` blocks of a Messages request's user messages, in conversation order. */
export function toolResultsIn(request: Request): ToolResult[] {
  const { messages: listed } = request.body;
  const messages: unknown[] = Array.isArray(listed) ? listed : [];
  return messages.flatMap((message) => {
    if (typeof message !== "object" || message === null) return [];
    if (!("role" in message) || message.role !== "user") return [];
    if (!("content" in message) || !Array.isArray(message.content)) return [];
    return message.content.flatMap((block: unknown) => {
      if (typeof block !== "object" || block === null) return [];
      if (!("type" in block) || block.type !== "tool_result") return [];
      if (!("tool_use_id" in block) || typeof block.tool_use_id !== "string") return [];
      // The result's content is a string or content blocks, of which the text ones are its text.
      const content = "content" in block ? block.content : undefined;
      const text =
        typeof content === "string"
          ? content
          : (Array.isArray(content) ? content : [])
              .map((part: unknown) =>
                typeof part === "object" &&
                part !== null &&
                "type" in part &&
                part.type === "text" &&
                "text" in part &&
                typeof part.text === "string"
                  ? part.text
                  : ""
              )
              .join("");
      return [
        {
          tool_use_id: block.tool_use_id,
          is_error: "is_error" in block && block.is_error === true,
          text,
        },
      ];
    });
  });
}

/** A `tool_use` block calling tool `name` with `input`, and the one-line intent (`i`) every Oh My
 *  Pi tool requires, which no case reads. */
export function call(name: string, input: Record<string, unknown>): Block {
  return { type: "tool_use", name, input: { i: "Running the case's step", ...input } };
}

/** Whether a Messages request is one of a compaction's summary calls, which the host sends under
 *  their own system prompt: a host that rewords that prompt is fixed here. */
export function isSummarization(request: Request): boolean {
  const { system } = request.body;
  return JSON.stringify(system ?? null).includes(
    "Summarize user–AI coding-assistant conversations"
  );
}

/** The text of a Messages request's system prompt: its string, or its text blocks joined. */
export function systemText(request: Request): string {
  const { system } = request.body;
  if (typeof system === "string") return system;
  if (!Array.isArray(system)) return "";
  return system
    .map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : ""
    )
    .join("\n");
}

/** The `*.md` files under `directory`, at any depth; throws naming `directory` when it is missing
 *  or holds none, so a run without its prompts fails rather than compares an agent with nothing. */
function markdownFiles(directory: string): string[] {
  if (!existsSync(directory)) throw new Error(`${directory} does not exist`);
  const files = readdirSync(directory, { recursive: true, encoding: "utf8" })
    .filter((name) => name.endsWith(".md"))
    .map((name) => path.join(directory, name))
    .filter((file) => statSync(file).isFile());
  if (files.length === 0) throw new Error(`${directory} holds no *.md file`);
  return files;
}

/**
 * Whether a Messages request is the own request of a `task` subagent of the agent that
 * `agentFile` defines. Oh My Pi puts the body of an agent definition, below its frontmatter, in
 * the system prompt of that agent's subagent. The mark is the body's first nonblank line that is
 * not a Markdown heading and that no other agent definition or role prompt holds. The first body
 * line can be a heading that role prompts share, and a role's turn carries its role prompt, so a
 * line another prompt holds would take that prompt's requests for the subagent's. The mark tells
 * the subagent's requests from a role's turns and from its side requests (the task label, the
 * run-end self-check).
 *
 * Other prompts are the `*.md` files under `directories.agents` and `directories.roles`, at any
 * depth. A file under `agentFile`'s name is the agent's own, so a copy of a definition elsewhere
 * picks the mark the definition does. The prompts are read at each call, and the mark from the
 * file the pane loads, so a case holds no word of the definition, and a definition that is worded
 * anew is still told apart.
 *
 * `directories` defaults to the agent definitions and role prompts beside this module, resolved
 * when this function is called so a copy of the tree reads its own. A test gives other directories.
 * Throws naming a directory that is missing or holds no `*.md` file, and when no body line
 * qualifies.
 */
export function isRequestOf(
  agentFile: string,
  directories: { readonly agents: string; readonly roles: string } = {
    agents: path.resolve(import.meta.dir, "../../pi-legion/agents"),
    roles: path.resolve(import.meta.dir, "../../daemon/internal/prompts/roles"),
  }
): (request: Request) => boolean {
  const text = readFileSync(agentFile, "utf8");
  const frontmatter = /^---\n[\s\S]*?\n---\n/.exec(text);
  if (frontmatter === null) throw new Error(`${agentFile} has no frontmatter`);
  const name = path.basename(agentFile);
  const others = [
    ...markdownFiles(directories.agents).filter((file) => path.basename(file) !== name),
    ...markdownFiles(directories.roles),
  ].map((file) => readFileSync(file, "utf8"));
  const mark = text
    .slice(frontmatter[0].length)
    .split("\n")
    .map((line) => line.trim())
    .find(
      (line) =>
        line !== "" && !line.startsWith("#") && !others.some((other) => other.includes(line))
    );
  if (mark === undefined) {
    throw new Error(
      `${agentFile} has no body line that is not a heading and that no other agent definition or role prompt holds`
    );
  }
  return (request) => systemText(request).includes(mark);
}

/** The real binary and the NATS server one case runs against, as `ompNatsGuard().setup()`
 *  resolves them: `binary` is what `runLegionPane` spawns, `nats` what `LegionPaneOptions.nats`
 *  takes. */
export interface OmpNatsRun {
  /** `LEGION_TEST_OMP`: the Oh My Pi binary of the repository's .omp-pin. */
  readonly binary: string;
  /** `LEGION_TEST_NATS_URL`: the NATS server the pane's Envoy extension connects to. */
  readonly nats: string;
}

/** What `ompNatsGuard` hands a file that runs the real binary against a real NATS server. */
export interface OmpNatsGuard {
  /** What every case of the file passes `test.skipIf`. */
  readonly skip: boolean;
  /** Whether this run is on GitHub Actions (`GITHUB_ACTIONS`, not `CI`), for a file that needs a
   *  third thing of its host and so guards it the same way (a tmux on PATH, say). */
  readonly onActions: boolean;
  /** The binary and the server a case runs against; throws on GitHub Actions without them. */
  readonly setup: () => OmpNatsRun;
}

/**
 * The guard every real-Oh-My-Pi pane test opens with: `LEGION_TEST_OMP` names the binary and
 * `LEGION_TEST_NATS_URL` the NATS server each pane runs against, which `LegionPaneOptions.nats`
 * requires — a session whose `ENVOY_NATS_URL` reaches no server is given no consumer, and its
 * claim boot then ends the session, so a pane without a real server proves nothing.
 *
 * A run without either variable skips, since neither a binary nor a server is on every host.
 * On GitHub Actions it throws naming the variable instead: Actions is the host that ships the
 * change, its job supplies both, and a skip there would hide the only run of the check. The
 * switch is `GITHUB_ACTIONS === "true"`, not `CI`, which agent harnesses on the devbox export.
 */
export function ompNatsGuard(): OmpNatsGuard {
  const { LEGION_TEST_OMP: binary, LEGION_TEST_NATS_URL: nats, GITHUB_ACTIONS } = process.env;
  const onActions = GITHUB_ACTIONS === "true";
  return {
    skip: (binary === undefined || nats === undefined) && !onActions,
    onActions,
    setup: () => {
      if (binary === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      if (nats === undefined) throw new Error("LEGION_TEST_NATS_URL is unset on GitHub Actions");
      return { binary, nats };
    },
  };
}

/**
 * One step of a pane's life that is not the daemon's prompt: what a case does to the running
 * session from outside it, such as a relay frame of an Envoy message (`sendRelayFrame`) or a push
 * to the pane's origin. The life awaits the step and then settles as it settles after a prompt, so
 * a step must start a turn: a session that does nothing after it never settles. The step is given
 * every request the stand-in has served so far, which hold the session id the session registered
 * with the listener, the id a relay frame is addressed to.
 */
export type PaneStep = (requests: readonly Request[]) => Promise<void>;

/**
 * The transcript backend a real pane uses. SQL callers supply the actual host storage API,
 * not a filesystem walk of a directory where their sessions do not live. `config` holds the
 * lines the pane's config.yml carries to select it (`session.storage` and
 * `session.sql.dsnFile`, which the host reads when no environment variable names a store), so
 * no session-store variable is set for the child; the file backend carries none.
 */
export interface PaneTranscriptStorage {
  readonly config: readonly string[];
  list(sessions: string): Promise<readonly string[]>;
  read(file: string): Promise<string>;
  write(file: string, text: string): Promise<void>;
}

/** Per-process controls, also available for a resumed/preparation/baseline life. */
export interface LegionPaneLife {
  readonly env?: Readonly<Record<string, string>>;
  readonly beforePrompts?: (rpc: Rpc) => Promise<void>;
  readonly whileUp?: (rpc: Rpc) => Promise<void>;
  /** Another build of the host for this life alone, over the same pane: the home's natives are
   *  linked again from that build's own cache (`linkOmpNatives`) before it starts. */
  readonly binary?: string;
  /** End this life with a real process death after the callback and get_state, not shutdown hooks.
   * The callback must flush the fixture bytes it needs before returning. */
  readonly killAfterCallback?: boolean;
  /**
   * RPC protocol v2 for this life alone: the pane asks the host for it before its first
   * `get_state`, and reads this child's lines through a decoder `decoder` makes for it. A host that
   * does not answer version 2 fails the life. Every other life keeps protocol v1.
   */
  readonly protocolV2?: { readonly decoder: () => RpcFrameDecoder };
}

/** Which Legion pane `runLegionPane` runs, and what its stand-in answers beyond the runner's routes. */
export interface LegionPaneOptions {
  /**
   * Names every fixture string a case's assertions may meet: the scratch root's `legion-<name>-`
   * prefix, the grant ids `<name>-grant-<n>` the `legion` tool's own operations mint, the claim's
   * `<name>-secret`, the listener's `<name>-machine`, the boot token `<name>-boot`, the Dispatch
   * token `<name>-dispatch-token` and the claim token `legion-<name>-<issue>-<role>`, the issue
   * lower-cased.
   */
  readonly name: string;
  /**
   * The NATS server the pane runs against, as `ENVOY_NATS_URL`: a real one (the caller's
   * `LEGION_TEST_NATS_URL`), since the session's relay subject lives on it and a session without
   * one can register nothing and so claim nothing.
   */
  readonly nats: string;
  /** `LEGION_ROLE`. */
  readonly role: string;
  /** `LEGION_TREE`. */
  readonly tree: string;
  /** `LEGION_ISSUE`; the tree itself makes the pane the tree's root: a root architect's. */
  readonly issue: string;
  /** The daemon's assignment, sent as the RPC `prompt`. Several are sent one after another, each
   * once the run the one before it started has settled: a turn a refusal ended starts no
   * continuation of its own, so a case that needs a second turn names a second assignment. A
   * `PaneStep` among them runs in its place, once the run before it has settled. */
  readonly prompt: string | readonly (string | PaneStep)[];
  /**
   * False drops every `LEGION_*` variable, so the pane is an ordinary session: the Legion
   * extension stays inert and the Envoy extension's run-end ask nudge is not excluded.
   */
  readonly legion?: boolean;
  /** A daemon-launched controller uses its real launch markers rather than a worker's tree. */
  readonly controller?: boolean;
  /** Configures Dispatch against the stand-in: `DISPATCH_URL` is its base, `DISPATCH_TOKEN` the
   * name's token. The case answers Dispatch's routes through `answer`. */
  readonly dispatch?: boolean;
  /** Static extras spread into the pane's environment, last. */
  readonly env?: Readonly<Record<string, string>>;
  /** Words on omp's command line in the pane's first life, after the harness's own flags; a
   * resume passes none of them. A case names the daemon's settings overlay (`--config <file>`),
   * as a launch does, or a `--model <selector>` that names a selection the profile's model roles
   * do not, such as an aggregator's `@upstream` pin. A configured role resolves within
   * `enabledModels`, is held to that scope by its provider and id, and starts on the role's own
   * model, its `@upstream` pin included (`main.ts:1874-1895` of Oh My Pi at the pinned tag).
   * The build `18.18.6-sami.20261204-164134` starts such a role on the scoped model without the pin. */
  readonly args?: readonly string[];
  /** Extensions the pane loads before the Envoy and Legion entries: the tests' timer record
   *  (`@legion/test-fixtures/timer-record-preload`), first so it holds every timer they arm. */
  readonly extensions?: readonly string[];
  /** Extensions loaded after both real plugin entries, including the host's reducer observer. */
  readonly extensionsAfter?: readonly string[];
  /** Explicit actual entries for an isolated source-mutation control. */
  readonly entries?: { readonly envoy: string; readonly legion: string };
  /** A disposable backend the host selects through its own config.yml settings
   *  (`PaneTranscriptStorage.config`); the file backend under `sessions` when absent. */
  readonly storage?: PaneTranscriptStorage;
  /** Runs after actual startup and before the first prompt in the initial life. */
  readonly beforePrompts?: (rpc: Rpc) => Promise<void>;
  /** Lines appended to the profile's config.yml (`writeStandinProfile`), which is where a case
   * puts the settings its pane runs under — a fallback chain, say. */
  readonly config?: readonly string[];
  /** The providers and models the pane's profile offers (`writeStandinProfile`); the single
   * `standin/standin-model` by default. */
  readonly providers?: readonly StandinProvider[];
  /** Tried first for every request the stand-in serves; `undefined` falls through to the runner's
   * own routes (the gateway, the daemon's claim and grant routes, the Envoy listener). An answer
   * may be a promise, which the stand-in awaits before it replies. */
  readonly answer?: (
    url: URL,
    body: Record<string, unknown>
  ) => Response | Promise<Response> | undefined;
  /** Headers applied to every stand-in answer, including defaults; a fixture's own server clock. */
  readonly responseHeaders?: () => Readonly<Record<string, string>>;
  /** Seconds the stand-in keeps a connection open with nothing sent either way (`Bun.serve`'s
   *  `idleTimeout`, which is 10 when unset): 0 keeps a request the case holds open for as long as
   *  it holds it. */
  readonly standinIdleTimeout?: number;
  /** Runs once the scratch root, `bin` (first on the pane's PATH) and `state` exist, before the
   * profile is written and omp is spawned: what the pane's workspace must hold. */
  readonly prepare?: (paths: {
    readonly root: string;
    readonly home: string;
    readonly sessions: string;
    readonly workspace: string;
    readonly bin: string;
    readonly state: string;
  }) => Promise<void>;
  /**
   * Settle on the fact that ends the case's run instead of at the host's first terminal
   * `agent_end`: a turn the pane's own timer or the end of a background job starts, and a
   * `triggerTurn` steer sent from `agent_end`, come after that frame. The pane settles once `done`
   * holds over what the stand-in has served and the host has ended a run after the last turn the
   * gateway took. Where the case claims that nothing follows and no state of the pane shows it,
   * `quiet` holds a span after that, through the shared wait's `span` with its why.
   */
  readonly settledWhen?: {
    readonly what: string;
    readonly done: (pane: LegionPaneProgress) => boolean;
    readonly quiet?: { readonly ms: number; readonly why: string };
  };
  /** The one word the gateway answers the run-end self-check with; `PROCEEDING` by default. */
  readonly selfCheck?: string;
  /**
   * Lets the pane's omp discover skills, which `--no-skills` otherwise turns off for every test
   * here: a case about what the role's own plugin gives its session needs the real discovery
   * (`pi-legion/extensions/legion-role-skills-omp.test.ts`).
   */
  readonly skills?: boolean;
  /** Gets each RPC frame omp prints, in order, in every life of the pane, for a case that waits on
   * a frame of its own (a model change, a run's end that the host marks as not terminal). */
  readonly onFrame?: (frame: object) => void;
  /**
   * Runs in the first life once every prompt's run has settled, before that life ends, with its
   * RPC: a case that starts a run some other way than a prompt (an Envoy card, a background job's
   * result) or that sends a prompt whose run the host does not settle as terminal does it here.
   */
  readonly whileUp?: (rpc: Rpc) => Promise<void>;
}

/** What a pane has done so far, for `LegionPaneOptions.settledWhen`: the stand-in's records. */
export type LegionPaneProgress = Pick<LegionPane, "requests" | "turns" | "selfChecks">;

/** One custom entry of a pane's transcript: when the host wrote it, on the session's own clock
 *  (epoch ms), and its `data`. */
export interface TranscriptRecord {
  readonly at: number;
  readonly data: unknown;
}

/** The entries of `customType` among `entries` (each a transcript line parsed whole), in order:
 *  each an object, not null, whose `customType` is that one. */
function customEntriesIn(
  entries: readonly unknown[],
  customType: string
): Readonly<Record<string, unknown>>[] {
  return entries.filter(
    (entry): entry is Readonly<Record<string, unknown>> =>
      typeof entry === "object" &&
      entry !== null &&
      "customType" in entry &&
      entry.customType === customType
  );
}

/** The entries of `customType` among `entries` (a transcript's, parsed whole), in order, each with
 *  the moment the host wrote it, read from the entry's own `timestamp`. An entry of that type with
 *  no readable timestamp throws, naming it. */
export function transcriptRecordsIn(
  entries: readonly unknown[],
  customType: string
): TranscriptRecord[] {
  return customEntriesIn(entries, customType).map((entry) => {
    const { timestamp, data } = entry;
    const at = Date.parse(String(timestamp));
    if (!Number.isFinite(at)) {
      throw new Error(`a ${customType} entry carries no timestamp: ${JSON.stringify(entry)}`);
    }
    return { at, data };
  });
}

/** What a settled Legion pane left behind. */
export interface LegionPane {
  /** Every request the stand-in served: the model gateway's, the daemon's, and the listener's. */
  readonly requests: Request[];
  /** The Messages requests that were turns of the conversation, in order. */
  readonly turns: () => Request[];
  /** The Messages requests that were side turns (the self-check), in order. */
  readonly selfChecks: () => Request[];
  /** Every `tool_result` the host sent back to the gateway, in conversation order. */
  readonly toolResults: () => ToolResult[];
  /** Every entry of the persisted transcript, each life's file in turn, in the order omp wrote
   * them, each parsed whole: its `type`, its `timestamp` by the omp process's own clock, and the
   * rest of what omp wrote. */
  readonly transcript: () => Promise<unknown[]>;
  /** The persisted transcript's entries of `customType`, in order, each its `data`. */
  readonly transcriptEntries: (customType: string) => Promise<unknown[]>;
  /** The same entries, each with the moment the host wrote it (`at`, epoch ms, read from the
   *  entry's own `timestamp`): the session's own record of when it acted, on its own clock. */
  readonly transcriptRecords: (customType: string) => Promise<TranscriptRecord[]>;
  /**
   * Runs omp again over this pane's own transcript (`--resume <session>`), in the same scratch
   * root and against the same stand-in, and settles it as the first life settled: what the
   * daemon does when it relaunches a worker whose process is gone. `replies` are appended to the
   * script the first life left, and `prompt` is the assignment — or assignments and steps — the
   * second life is given.
   */
  readonly resume: (
    replies: readonly Reply[],
    prompt: string | readonly (string | PaneStep)[],
    life?: LegionPaneLife
  ) => Promise<void>;
  /** The pane's issue workspace. */
  readonly workspace: string;
  /** Isolated fixture paths and backend, for snapshots restored only while no child is alive. */
  readonly root: string;
  readonly home: string;
  readonly sessions: string;
  readonly storage: PaneTranscriptStorage;
  /** The actual host's get_state file and session id, never a filename-derived id. */
  readonly session: () => Promise<{ readonly file: string; readonly id: string }>;
}

/**
 * Runs one Legion pane on the real Oh My Pi until its run settles: the Legion and Envoy
 * extensions from this checkout, booted against a stand-in for the daemon's claim and grant
 * routes and the Envoy listener, and the NATS server `options.nats` names, with a stand-in model
 * gateway that answers the pane's turns from `replies`. The server is real: a session's only
 * inbound is the consumer the listener builds for it, which it is relayed on its own relay
 * subject, so a pane with no NATS server holds no relay subject, every registration of its fails
 * saying so, and its Legion claim fails with it. The daemon's assignment arrives as
 * the RPC `prompt`. Nothing in a pane runs `legion` from bash, so no stand-in
 * `legion` is on its PATH: `bin` holds what `prepare` put there.
 */
export async function runLegionPane(
  binary: string,
  replies: readonly Reply[],
  options: LegionPaneOptions,
  cleanup: Cleanup
): Promise<LegionPane> {
  const { name, role, tree, issue } = options;
  const claimToken = `legion-${name}-${issue.toLowerCase()}-${role}`;
  // The pane's secrets: the boot token its registration spends, the secret the stand-in daemon
  // answers it with, and its Dispatch bearer.
  const bootToken = fixtureSecret("boot");
  const claimSecret = fixtureSecret("claim");
  const dispatchToken = fixtureSecret("dsp");
  // The daemon's golden registration answer (`packages/daemon/internal/api`), so a field the
  // daemon adds to it reaches the stand-in's `claims/register`.
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );
  const { root, home, workspace, sessions } = await ompRoot(binary, `legion-${name}-`, cleanup);
  const state = path.join(root, "state");
  const bin = path.join(root, "bin");
  await mkdir(bin, { recursive: true });
  await mkdir(state, { recursive: true, mode: 0o700 });
  await options.prepare?.({ root, home, workspace, sessions, bin, state });
  const storage: PaneTranscriptStorage = options.storage ?? {
    config: [],
    list: transcripts,
    read: (file) => readFile(file, "utf8"),
    write: (file, text) => writeFile(file, text),
  };
  /** The build whose natives and parse cache the home holds: `ompRoot` gave it `binary`'s. */
  let nativesOf = binary;
  // Runs after every life's kill and before `ompRoot`'s step, which keeps the home's parse cache as
  // `binary`'s.
  cleanup.push(async () => {
    if (nativesOf === binary) return;
    await switchParseCache(await keptParseCache(nativesOf), await keptParseCache(binary), home);
  });
  let sessionFile: string | undefined;
  let sessionID: string | undefined;
  const session = async (): Promise<{ file: string; id: string }> => {
    if (sessionFile === undefined) throw new Error("the real host supplied no sessionFile");
    if (sessionID === undefined) throw new Error("the real host supplied no sessionId");
    return { file: sessionFile, id: sessionID };
  };

  const scripted: Reply[] = [...replies];
  let answered = 0;
  let selfChecks = 0;
  let grants = 0;
  const answerStandin = (url: URL, body: Record<string, unknown>): Response | Promise<Response> => {
    const own = options.answer?.(url, body);
    if (own !== undefined) return own;
    if (url.pathname === "/anthropic/v1/messages") {
      const request: Request = { path: url.pathname, body };
      // The self-check is not a turn: it consumes no scripted reply, and the conversation's
      // next turn is answered as if it had never happened — which is what the host's snapshot
      // makes true.
      if (isSelfCheck(request)) {
        selfChecks += 1;
        const verdict = options.selfCheck ?? "PROCEEDING";
        return new Response(messageStream([{ type: "text", text: verdict }], `btw_${selfChecks}`), {
          headers: { "content-type": "text/event-stream" },
        });
      }
      const reply = scripted[answered];
      answered += 1;
      if (reply === undefined) {
        return Response.json(
          {
            type: "error",
            error: { type: "invalid_request_error", message: "no reply scripted" },
          },
          { status: 400 }
        );
      }
      const blocks = typeof reply === "function" ? reply(request) : reply;
      return new Response(messageStream(blocks, `msg_${answered}`), {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken,
        tree,
        issue,
        role,
        generation: 1,
        secret: claimSecret,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({
        grantId: `${name}-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    // The Envoy listener, which serves `/v1/` and nothing else: registration, the role claim, and
    // any other `/v1/` read answer with an interest. A path outside it is a route this stand-in
    // does not serve, and it is refused. A case that needs another route, Dispatch's among them,
    // serves it from `answer`. A session takes its messages from its own consumer, relayed on its
    // own deliver subject: a registration answered without one leaves the session deaf, which the
    // plugin refuses rather than accept, and with it every claim the pane makes.
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    const { session_id: named } = body;
    const sessionID = typeof named === "string" ? named : "";
    return Response.json({
      session_id: sessionID,
      machine_id: `${name}-machine`,
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, sessionID),
    });
  };
  const { requests, base } = serveStandin(cleanup, answerStandin, {
    ...(options.standinIdleTimeout === undefined
      ? {}
      : { idleTimeout: options.standinIdleTimeout }),
    ...(options.responseHeaders === undefined ? {} : { responseHeaders: options.responseHeaders }),
  });
  /** The Messages requests that were turns of the conversation, and those that were side turns
   * (the self-check), each in order. */
  const turnRequests = (): Request[] =>
    requests.filter(
      (request) => request.path === "/anthropic/v1/messages" && !isSelfCheck(request)
    );
  const selfCheckRequests = (): Request[] =>
    requests.filter((request) => request.path === "/anthropic/v1/messages" && isSelfCheck(request));
  const progress: LegionPaneProgress = {
    requests,
    turns: turnRequests,
    selfChecks: selfCheckRequests,
  };
  await writeStandinProfile(
    home,
    base,
    [...(options.config ?? []), ...storage.config],
    options.providers === undefined ? {} : { providers: options.providers }
  );

  /**
   * One life of the pane: omp started with `args` on its command line, given each prompt of
   * `prompts` once the run the one before it started has settled, and left once the last has
   * settled. A `PaneStep` among them is awaited in place of a prompt, and the run it starts is
   * settled as a prompt's is. A run has settled when the RPC stream reports its terminal
   * agent_end: a continuation the host scheduled (the follow-up) starts its turn before that,
   * under the same run. A steer the extension sends from `agent_end`, and a turn the pane's own
   * timer or a background job's end starts, come after that frame instead, so a case whose run
   * goes on past it names the fact its run ends on (`settledWhen`).
   */
  const live = async (
    prompts: readonly (string | PaneStep)[],
    args: readonly string[],
    life: LegionPaneLife = {}
  ): Promise<void> => {
    let runEnded = Promise.withResolvers<void>();
    /** How many turns the gateway had taken when the host last ended a run. */
    let endedAtTurns = -1;
    const lifeBinary = life.binary ?? binary;
    if (lifeBinary !== nativesOf) {
      // Each build runs on the natives its own cache extracted and on its own parse cache; no
      // child is alive here.
      await rm(path.join(home, ".omp", "natives"), { recursive: true, force: true });
      await linkOmpNatives(lifeBinary, home);
      await switchParseCache(
        await keptParseCache(nativesOf),
        await keptParseCache(lifeBinary),
        home
      );
      nativesOf = lifeBinary;
    }
    const rpc = spawnRpc(
      lifeBinary,
      {
        extensions: [
          ...(options.extensions ?? []),
          // The Envoy entry is the sibling plugin's: a Legion pane loads both, and the Legion
          // entry refuses to run without it. The default Legion plugin is its package root, as a
          // pod passes it (bootgate.go, pluginRoot): Oh My Pi reads the root's manifest for its
          // extension and the root's agents/ for the task catalog, which the bare extension file
          // gives no session. Explicit entries let real-copy cases select their own pair.
          options.entries?.envoy ??
            path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
          options.entries?.legion ?? path.resolve(import.meta.dir, "../../pi-legion"),
          ...(options.extensionsAfter ?? []),
        ],
        home,
        workspace,
        sessions,
        bin,
        args,
        ...(options.skills === undefined ? {} : { skills: options.skills }),
        env: {
          ENVOY_URL: base,
          ENVOY_NATS_URL: options.nats,
          ...(options.dispatch ? { DISPATCH_URL: base, DISPATCH_TOKEN: dispatchToken } : {}),
          ...((options.legion ?? true)
            ? {
                LEGION_DAEMON_URL: base,
                ...(options.controller
                  ? { LEGION_CONTROLLER: "1", LEGION_ROLE: "controller" }
                  : {
                      LEGION_ROLE: role,
                      LEGION_TREE: tree,
                      LEGION_ISSUE: issue,
                      LEGION_GENERATION: "1",
                    }),
                LEGION_BOOT_TOKEN: bootToken,
                LEGION_STATE_DIR: state,
                LEGION_WORKSPACE: workspace,
              }
            : {}),
          ...options.env,
          ...life.env,
        },
        onFrame: (frame) => {
          options.onFrame?.(frame);
          if (
            "type" in frame &&
            frame.type === "agent_end" &&
            !("isTerminal" in frame && frame.isTerminal === false)
          ) {
            endedAtTurns = turnRequests().length;
            runEnded.resolve();
          }
        },
        ...(life.protocolV2 === undefined ? {} : { decoder: life.protocolV2.decoder() }),
      },
      cleanup
    );
    const adoptState = (data: unknown) => {
      const state = rpcSessionState(data);
      if (state.sessionFile !== undefined) sessionFile = state.sessionFile;
      if (state.sessionId !== undefined) sessionID = state.sessionId;
    };
    if (life.protocolV2 !== undefined) {
      // The host answers this request in v1 and writes every frame after the answer in v2.
      const negotiated = await rpc.command({ type: "negotiate_protocol", protocolVersion: 2 });
      const { data: negotiatedState } = negotiated;
      const version = z.object({ protocolVersion: z.literal(2) }).safeParse(negotiatedState);
      if (!version.success) {
        throw new Error(`omp did not take RPC protocol v2: ${JSON.stringify(negotiated)}`);
      }
    }
    const { data: openedState } = await rpc.command({ type: "get_state" });
    adoptState(openedState);
    if (life.beforePrompts !== undefined) {
      await Promise.race([life.beforePrompts(rpc), rpc.closed]);
    }
    for (const prompt of prompts) {
      // Each prompt waits for a run end of its own: a run end from the prompt before would
      // otherwise settle this prompt before its first turn.
      runEnded = Promise.withResolvers<void>();
      endedAtTurns = -1;
      if (typeof prompt === "string") rpc.send({ type: "prompt", message: prompt });
      else await Promise.race([prompt(requests), rpc.closed]);
      const settle = options.settledWhen;
      if (settle !== undefined) {
        await Promise.race([
          until(
            `${settle.what}, and the host to end a run after the last turn the gateway took`,
            () => settle.done(progress) && endedAtTurns === turnRequests().length
          ),
          rpc.closed,
        ]);
        if (settle.quiet !== undefined) await span(settle.quiet.ms, settle.quiet.why);
      } else {
        await settled(
          "the run the prompt started to settle",
          Promise.race([runEnded.promise, rpc.closed])
        );
      }
    }
    if (life.whileUp !== undefined) await Promise.race([life.whileUp(rpc), rpc.closed]);
    // A real branch/fork command can have changed both id and file during the callback.
    const { data: closingState } = await rpc.command({ type: "get_state" });
    adoptState(closingState);
    if (life.killAfterCallback) {
      process.kill(rpc.pid, "SIGKILL");
      const code = await rpc.exited;
      if (code === 0) throw new Error("the killed pane unexpectedly exited successfully");
    } else {
      await rpc.end();
    }
  };
  const prompts = typeof options.prompt === "string" ? [options.prompt] : options.prompt;
  await live(prompts, options.args ?? [], {
    ...(options.beforePrompts === undefined ? {} : { beforePrompts: options.beforePrompts }),
    ...(options.whileUp === undefined ? {} : { whileUp: options.whileUp }),
  });

  // Every line is parsed, the last one included: `rpc.end()` above awaited the child's exit,
  // so nothing is still appending and a trailing fragment is a defect that must throw rather
  // than be withheld.
  const transcript = async (): Promise<unknown[]> => {
    const entries: unknown[] = [];
    for (const file of await storage.list(sessions)) {
      for (const line of (await storage.read(file)).split("\n").filter(Boolean)) {
        entries.push(JSON.parse(line));
      }
    }
    return entries;
  };
  return {
    requests,
    turns: turnRequests,
    selfChecks: selfCheckRequests,
    toolResults: () => {
      // Every turn carries the whole conversation so far, so the first sighting of each id is
      // its place in the conversation.
      const seen = new Set<string>();
      const results: ToolResult[] = [];
      for (const turn of turnRequests()) {
        for (const result of toolResultsIn(turn)) {
          if (seen.has(result.tool_use_id)) continue;
          seen.add(result.tool_use_id);
          results.push(result);
        }
      }
      return results;
    },
    transcript,
    transcriptEntries: async (customType) =>
      customEntriesIn(await transcript(), customType).map(({ data }) => data),
    transcriptRecords: async (customType) => transcriptRecordsIn(await transcript(), customType),
    resume: async (more, prompt, life) => {
      scripted.push(...more);
      await live(
        typeof prompt === "string" ? [prompt] : prompt,
        ["--resume", (await session()).id],
        life
      );
    },
    workspace,
    root,
    home,
    sessions,
    storage,
    session,
  };
}
