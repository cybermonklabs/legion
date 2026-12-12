// Copy the controller's own sends from the batch's scratch JetStream before it is stopped.
import { type Envelope, EnvelopeSchema } from "@legion/contracts";
import { writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { natsFailureReason } from "@legion/envoy-client/errors";
import { jetstreamManager, type StoredMsg } from "@nats-io/jetstream";
import { connect } from "@nats-io/transport-node";
import type { EnvoySentLine } from "./scored-runs-contracts";
import { session, sessionId } from "./transcript";

const STREAM = "ENVOY_NOTIFICATIONS";
const REQUEST_TIMEOUT_MS = 5_000;
const SNAPSHOT_TIMEOUT_MS = 30_000;

async function connectBatch(url: string) {
  try {
    const endpoint = new URL(url.includes("://") ? url : `nats://${url}`);
    if (!endpoint.hostname || !["nats:", "tls:"].includes(endpoint.protocol)) {
      throw new Error("expected a NATS endpoint");
    }
    // nats.js takes user info in options rather than from the server string. Use only what
    // the batch URL gives us, never credentials from the operator's Envoy configuration.
    const user = decodeURIComponent(endpoint.username);
    const pass = decodeURIComponent(endpoint.password);
    const auth = pass ? { user, pass } : user ? { token: user } : {};
    return await connect({
      servers: endpoint.host,
      tls: endpoint.protocol === "tls:" ? {} : undefined,
      ...auth,
      timeout: REQUEST_TIMEOUT_MS,
      reconnect: false,
      ignoreClusterUpdates: true,
    });
  } catch (error) {
    throw new Error(`cannot connect to the batch's ENVOY_NATS_URL: ${natsFailureReason(error)}`);
  }
}

function ownSend(
  message: StoredMsg,
  sourceSession: string,
  startedMs: number
): EnvoySentLine | undefined {
  let body: Partial<Envelope> | null;
  try {
    body = message.json<Partial<Envelope> | null>();
  } catch {
    throw new Error(`${STREAM} sequence ${message.seq} does not hold JSON`);
  }
  // The stream also holds inbound notifications and listener records, not only agent sends.
  if (body?.source !== "agent" || body.source_session !== sourceSession) return undefined;
  const envelope = EnvelopeSchema.safeParse(body);
  if (!envelope.success)
    throw new Error(`${STREAM} sequence ${message.seq} is not an Envoy envelope`);
  const { issued_at, topic, payload, payload_summary } = envelope.data;
  if (issued_at < startedMs) return undefined;
  return {
    at: new Date(issued_at).toISOString(),
    subject: topic,
    sourceSession,
    text: payload ?? payload_summary,
  };
}

async function capture(url: string, sourceSession: string, startedMs: number): Promise<string> {
  const nc = await connectBatch(url);
  try {
    const deadline = performance.now() + SNAPSHOT_TIMEOUT_MS;
    const { streams } = await jetstreamManager(nc, {
      checkAPI: false,
      timeout: REQUEST_TIMEOUT_MS,
    });
    const { state } = await streams.info(STREAM).catch((error) => {
      throw new Error(`cannot snapshot ${STREAM}: ${natsFailureReason(error)}`);
    });
    const { messages, first_seq, last_seq } = state;
    if (!Number.isSafeInteger(messages) || messages < 0)
      throw new Error(`${STREAM} did not report a snapshot message count`);
    const rows: string[] = [];
    let seq = first_seq;
    // The count and end sequence are from one snapshot. Next-by-subject skips existing holes;
    // a missing read or a newer sequence before the count is met means the snapshot is incomplete.
    for (let seen = 0; seen < messages; seen++) {
      if (performance.now() >= deadline)
        throw new Error(`${STREAM} snapshot did not finish within ${SNAPSHOT_TIMEOUT_MS / 1000}s`);
      const query = { seq, next_by_subj: ">" };
      const message = await streams.getMessage(STREAM, query).catch((error) => {
        throw new Error(`cannot read ${STREAM} from sequence ${seq}: ${natsFailureReason(error)}`);
      });
      // nats.js answers a sequence the stream holds no message at or after with none.
      if (message === null)
        throw new Error(`cannot read ${STREAM} from sequence ${seq}: it holds no message there`);
      if (message.seq < seq || message.seq > last_seq)
        throw new Error(`${STREAM} changed before the capture read its snapshot`);
      seq = message.seq + 1;
      const row = ownSend(message, sourceSession, startedMs);
      if (row) rows.push(`${JSON.stringify(row)}\n`);
    }
    return rows.join("");
  } finally {
    await nc.close();
  }
}

async function main() {
  const [runDir, start, output, ...extra] = Bun.argv.slice(2);
  if (!runDir || !start || !output || extra.length > 0)
    throw new Error("usage: bun envoy-sent.ts <run-dir> <start-epoch-ms> <output>");
  const startedMs = Number(start);
  if (!/^\d+$/.test(start) || !Number.isSafeInteger(startedMs))
    throw new Error("the start time must be an epoch timestamp in whole milliseconds");
  const url = Bun.env.ENVOY_NATS_URL;
  if (!url) throw new Error("ENVOY_NATS_URL must name the batch's scratch NATS");
  let sourceSession: string | undefined;
  try {
    sourceSession = sessionId(session(runDir));
  } catch {
    throw new Error(`cannot read the run's Oh My Pi transcript under ${runDir}/sessions`);
  }
  if (!sourceSession) throw new Error(`no Oh My Pi session header under ${runDir}/sessions`);
  writeAtomically(output, await capture(url, sourceSession, startedMs));
}

if (import.meta.main) {
  try {
    await main();
  } catch (error) {
    console.error(`envoy-sent: ${error instanceof Error ? error.message : error}`);
    process.exitCode = 1;
  }
}
