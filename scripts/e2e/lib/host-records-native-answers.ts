import { readFileSync } from "node:fs";
import { nkeyAuthenticator } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { type Json, record } from "./host-records-runtime";

const TEXT_MAX = 400;

/** An answer without the mail in it: each plain value, the length of each list, and the start of each object. */
const brief = (value: Json): Json =>
  Object.fromEntries(
    Object.entries(value).map(([name, held]) => {
      if (Array.isArray(held)) return [name, `${held.length} of them`];
      return [name, typeof held === "object" && held !== null ? JSON.stringify(held).slice(0, TEXT_MAX) : held];
    })
  );

/** Each wait that an answer names, at any depth. */
const waitsIn = (value: unknown): readonly number[] => {
  if (Array.isArray(value)) return value.flatMap(waitsIn);
  if (typeof value !== "object" || value === null) return [];
  return Object.entries(value).flatMap(([name, held]) => (name === "retry_after_ms" ? [Number(held)] : waitsIn(held)));
};

/** A text that is no JSON is noted as such, and ends nothing. */
const read = (text: string): Json => {
  try {
    return JSON.parse(text) as Json;
  } catch {
    return { unreadable: text.slice(0, TEXT_MAX) };
  }
};

/**
 * Notes each call of a session to the read service, each answer with the wait that it names, and the first live copy of each message that `words` finds.
 * One connection stands at each server and goes to no other, so a stopped server ends one of them alone. A row is the first sight of its message.
 */
export async function watchesTheAnswers(
  services: { readonly nativeServers?: string; readonly clientsSeedFile?: string },
  session: string,
  file: string,
  words: RegExp
): Promise<() => Promise<Json>> {
  const servers = (services.nativeServers ?? "").split(",").filter((each) => each !== "");
  const seed = new TextEncoder().encode(readFileSync(services.clientsSeedFile ?? "", "utf8").trim());
  const seen = new Set<string>();
  const counts = new Map<string, number>();
  const notes = (key: string, row: () => Json): void => {
    if (seen.has(key)) return;
    seen.add(key);
    const noted: Json = { at: Date.now(), ...row() };
    const what = String(noted.what);
    counts.set(what, (counts.get(what) ?? 0) + 1);
    record(file, noted);
  };
  const connections = await Promise.all(
    servers.map((server) =>
      connect({
        servers: [server],
        name: "host-records-answers",
        timeout: 10_000,
        authenticator: nkeyAuthenticator(seed),
        ignoreClusterUpdates: true,
        maxReconnectAttempts: -1,
        reconnectTimeWait: 250,
        reconnectJitter: 0,
      })
    )
  );
  for (const [place, connection] of connections.entries()) {
    void (async () => {
      for await (const { type } of connection.status()) record(file, { at: Date.now(), what: "watcher", server: place + 1, type });
    })().catch(() => undefined);
    const follows = (subject: string, takes: (subject: string, text: string) => void): void =>
      void connection.subscribe(subject, {
        callback: (error, message) => {
          if (error) record(file, { at: Date.now(), what: "no-right", server: place + 1, error: String(error).slice(0, TEXT_MAX) });
          else takes(message.subject, message.string());
        },
      });
    follows("envoy.catchup.v1.>", (subject, text) => {
      if (!subject.includes(session)) return;
      const call = read(text);
      const verb = subject.split(".")[3];
      notes(`call ${verb} ${call.request_id ?? text}`, () => ({ what: `call-${verb}`, server: place + 1, id: call.request_id, said: brief(call) }));
    });
    follows(`_INBOX_envoy.session.${session}.>`, (subject, text) => {
      const answer = read(text);
      notes(`answer ${subject} ${text}`, () => ({ what: "answer", server: place + 1, subject: subject.split(".").slice(4).join("."), bytes: text.length, id: answer.request_id, waits: waitsIn(answer), said: brief(answer) }));
    });
    follows(`envoy.live.session.${session}.>`, (_subject, text) => {
      const found = text.match(words)?.[0];
      if (found !== undefined) notes(`live ${found}`, () => ({ what: "live", server: place + 1, words: found }));
    });
  }
  await Promise.all(connections.map((connection) => connection.flush()));
  return async () => {
    await Promise.all(connections.map((connection) => connection.close().catch(() => undefined)));
    return Object.fromEntries(counts);
  };
}
