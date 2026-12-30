import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, until } from "./host-records-runtime";

const KNOWN = "KV_envoy_known_sessions";
const LOOK_MS = 150;

/** Writes each change of the listener's record of the session, of its expiry walk and of the session's consumer. */
export async function watchKnownSession(
  relay: Relay,
  session: string,
  dir: string
): Promise<{ confirmed: () => Promise<void>; stop: () => Promise<void> }> {
  const file = join(dir, "known-session.jsonl");
  const manager = await jetstreamManager(relay.connection);
  const last = new Map<string, string>();
  const put = (what: string, value: Json): void => {
    const text = JSON.stringify(value);
    if (last.get(what) === text) return;
    last.set(what, text);
    record(file, { at: Date.now(), what, ...value });
  };
  const entry = async (key: string): Promise<Json | undefined> => {
    const found = await manager.streams
      .getMessage(KNOWN, { last_by_subj: `$KV.envoy_known_sessions.${key}` })
      .catch(() => undefined);
    if (!found) return undefined;
    try {
      return { revision: found.seq, value: found.json<Json>() };
    } catch {
      return { revision: found.seq };
    }
  };
  const look = async (): Promise<void> => {
    const [own, walk] = [await entry(session), await entry("expiry.walk")];
    if (own) put("session", { revision: own.revision, expiry: own.value?.expiry ?? null });
    if (walk) put("walk", { through: walk.value?.through, knownFrom: walk.value?.known_from });
    const { state } = await manager.streams.info("ENVOY_NOTIFICATIONS");
    put("stream", { first: state.first_seq, last: state.last_seq });
    for await (const { name, config, delivered, ack_floor, created } of manager.consumers.list(
      "ENVOY_NOTIFICATIONS"
    )) {
      const subjects = config.filter_subjects ?? [config.filter_subject];
      if (subjects.some((subject) => subject?.includes(session)))
        put(`consumer ${name}`, { created, delivered: delivered.stream_seq, floor: ack_floor.stream_seq });
    }
  };
  let open = true;
  const loop = (async () => {
    while (open) {
      await look().catch((error: unknown) => put("look-failed", { error: String(error) }));
      await Bun.sleep(LOOK_MS);
    }
  })();
  return {
    confirmed: async () => {
      await until("the listener to hold no unconfirmed notice", async () => {
        const own = await entry(session);
        return own && (own.value?.expiry?.reports ?? []).length === 0 ? true : undefined;
      });
      record(file, { at: Date.now(), what: "driver", confirmedBeforeTheKill: true });
    },
    stop: async () => {
      open = false;
      await loop;
      const log = join(dirname(relay.evidence), "stack", "logs", "listener.log");
      if (!existsSync(log)) return put("log", { missing: log });
      writeFileSync(
        join(dir, "listener-expiry.log"),
        readFileSync(log, "utf8")
          .split("\n")
          .filter((line) => /expir|missing messages|gap|registration|relay/i.test(line))
          .join("\n")
      );
    },
  };
}
