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
    const noted = { at: Date.now(), ...row() };
    counts.set(noted.what, (counts.get(noted.what) ?? 0) + 1);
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
    const follows = (subject: string, takes: (subject: string, text: string) => void): void =>
      void connection.subscribe(subject, {
        callback: (error, message) => {
          if (error) record(file, { at: Date.now(), what: "no-right", server: place + 1, error: String(error).slice(0, TEXT_MAX) });
          else takes(message.subject, message.string());
        },
      });
    follows("envoy.catchup.v1.>", (subject, text) => {
      if (!subject.includes(session)) return;
      const call = JSON.parse(text) as Json;
      const verb = subject.split(".")[3];
      notes(`call ${call.request_id}`, () => ({ what: `call-${verb}`, server: place + 1, ...brief(call) }));
    });
    follows(`_INBOX_envoy.session.${session}.>`, (subject, text) => {
      if (!text.startsWith("{")) return;
      notes(`answer ${subject}`, () => ({ what: "answer", server: place + 1, bytes: text.length, ...brief(JSON.parse(text) as Json) }));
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
