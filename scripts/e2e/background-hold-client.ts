/**
 * The plugin's own daemon client, driven against the live rig's daemon for the background-hold
 * proof: the reads `read_state` and `read_record` make and the activity report a session posts,
 * through `createLegionDaemonClient` (`packages/pi-shared/src/daemon-client.ts`) and its own
 * `@legion/contracts` parsers, so a field the client's parser drops is a field the proof does not
 * read. The Go drivers (`packages/daemon/internal/daemon/background_hold_live_test.go`, run by
 * `scripts/e2e/background-hold.sh`) run this script once per call:
 *
 *   BACKGROUND_HOLD_CLIENT_REQUEST='<json>' [BACKGROUND_HOLD_CLIENT_ROOT=<checkout>] bun scripts/e2e/background-hold-client.ts
 *
 * BACKGROUND_HOLD_CLIENT_ROOT names the checkout whose `packages/pi-shared` the client is imported
 * from, as `owner-steps-client.ts` chooses its tree: this script's own checkout by default, or a
 * tree of an earlier daemon API contract with its own `bun install --frozen-lockfile`, so that
 * tree's `@legion/contracts` parses the answer, never this checkout's.
 *
 * The request: `{ daemon, call, args }`. `daemon` is the daemon's base URL. `call` is one of:
 *   - `state` (args `issue`): `client.state()`, answering that issue of the state;
 *   - `record` (args `issue`): `client.record(issue)`, answering the issue's record;
 *   - `activity` (args `claimToken`, `sessionId`, `secret`, `activity`): `client.activity()`, the
 *     report a session posts as its claim, answering null.
 * It prints one JSON line: `{"ok":true,"answer":…,"served":…,"contract":…,"daemonContract":…}`,
 * where `answer` is what the client's parser returned and `served` the same issue as the daemon's
 * body held it before any parser read it, or `{"ok":false,"error":<class name>,"status":…,
 * "code":…,"message":…,"contract":…}`. `contract` is the contract the client stated and
 * `daemonContract` the one the daemon's answer named (`Legion-Daemon-Contract`). No part of the
 * request is printed: an activity call carries a claim's secret. Exit 0 for either line; exit 2
 * only when the request itself cannot be read.
 */
import { resolve } from "node:path";
// By path: the root package does not depend on @legion/contracts. It is the contract module of
// the checkout this script sits in, which counts the contract of whichever tree the client comes
// from, as owner-steps-client.ts counts it.
import { daemonContract } from "../../packages/contracts/src/daemon-contract";

interface Request {
  readonly daemon: string;
  readonly call: string;
  readonly args: Record<string, unknown>;
}

const raw = process.env.BACKGROUND_HOLD_CLIENT_REQUEST;
if (raw === undefined || raw === "") {
  console.error("background-hold-client: BACKGROUND_HOLD_CLIENT_REQUEST is unset");
  process.exit(2);
}
const request = JSON.parse(raw) as Request;
const root = resolve(process.env.BACKGROUND_HOLD_CLIENT_ROOT || resolve(import.meta.dir, "../.."));
// The client's tree is chosen at run time, so its modules cannot be imported statically.
const clientModule = await import(resolve(root, "packages/pi-shared/src/daemon-client.ts"));
// Each client states the contract its own tree's plugin speaks: that tree's manifest's
// `legion.daemonApiVersion` where it declares one, else its frozen list's greatest number plus
// its count of entry fixtures, counted from that tree's own `packages/pi-legion`. The daemon
// serves each caller the shape of the contract it states.
const manifest = await import(resolve(root, "packages/pi-legion/package.json"), {
  with: { type: "json" },
});
const contract = daemonContract(manifest.default, resolve(root, "packages/pi-legion"));

// The body the daemon answered, read before the client's parser does: a parser that drops a key
// would otherwise hide whether the daemon served it.
let servedText: string | undefined;
let servedContract: string | null = null;
const recording = (async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  const response = await fetch(input, init);
  servedContract = response.headers.get("Legion-Daemon-Contract");
  servedText = await response.clone().text();
  return response;
}) as typeof fetch;

const client = clientModule.createLegionDaemonClient(request.daemon, {
  pluginContract: contract,
  fetch: recording,
});
const args = request.args;

function servedIssue(issue: string, whole: boolean): unknown {
  if (servedText === undefined) return null;
  const body = JSON.parse(servedText) as { issues?: Record<string, unknown> };
  return whole ? body : (body.issues?.[issue] ?? null);
}

async function call(): Promise<{ answer: unknown; served: unknown }> {
  const issue = String(args.issue ?? "");
  switch (request.call) {
    case "state": {
      const state = await client.state();
      return { answer: state.issues[issue] ?? null, served: servedIssue(issue, false) };
    }
    case "record": {
      const record = await client.record(issue);
      return { answer: record ?? null, served: servedIssue(issue, true) };
    }
    case "activity":
      await client.activity({
        claimToken: args.claimToken,
        sessionId: args.sessionId,
        secret: args.secret,
        activity: args.activity,
      });
      return { answer: null, served: null };
    default:
      throw new Error(`background-hold-client: no call ${request.call}`);
  }
}

try {
  const { answer, served } = await call();
  console.log(
    JSON.stringify({ ok: true, answer, served, contract, daemonContract: servedContract })
  );
} catch (error) {
  const e = error as {
    name?: string;
    status?: number;
    code?: string;
    message?: string;
  };
  console.log(
    JSON.stringify({
      ok: false,
      error: e?.name ?? typeof error,
      status: e?.status ?? null,
      code: e?.code ?? null,
      message: e?.message ?? String(error),
      contract,
    })
  );
}
