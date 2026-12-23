import { envoyPluginInterface } from "./interface";

export type SentUserTurn =
  | { readonly via: "typed"; readonly messageId: string }
  | { readonly via: "text"; readonly messageId: string; readonly body: string };

export interface SessionUserTurns {
  readonly sent: SentUserTurn[];
  readonly found: Map<string, string>;
}

function userMessageText(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  const pieces: string[] = [];
  for (const part of content) {
    if (typeof part !== "object" || part === null) continue;
    if ("type" in part && part.type === "text" && "text" in part && typeof part.text === "string") {
      pieces.push(part.text);
    }
  }
  return pieces.join("\n");
}

function sessionTurns(sessionID: string): SessionUserTurns {
  const turns = envoyPluginInterface().injectedUserTurns;
  const session: SessionUserTurns = turns.get(sessionID) ?? { found: new Map(), sent: [] };
  turns.set(sessionID, session);
  return session;
}

export function noteInjectedUserTurn(sessionID: string, body: string, messageId: string): void {
  sessionTurns(sessionID).sent.push({ body, messageId, via: "text" });
}

export function noteTypedUserTurn(sessionID: string, messageId: string): void {
  sessionTurns(sessionID).sent.push({ messageId, via: "typed" });
}

export function dropInjectedUserTurn(sessionID: string, messageId: string): void {
  const session = envoyPluginInterface().injectedUserTurns.get(sessionID);
  if (session === undefined) return;
  const index = session.sent.findIndex((sent) => sent.messageId === messageId);
  if (index !== -1) session.sent.splice(index, 1);
}

export function matchInjectedUserTurn(sessionID: string, message: unknown): string | undefined {
  if (typeof message !== "object" || message === null) return undefined;
  if (!("role" in message) || (message.role !== "user" && message.role !== "custom")) {
    return undefined;
  }
  if (!("timestamp" in message) || typeof message.timestamp !== "number") return undefined;
  const session = envoyPluginInterface().injectedUserTurns.get(sessionID);
  if (session === undefined) return undefined;
  const tag = messageTag(message);
  const memo = tag === undefined ? `${message.timestamp}` : `${message.timestamp}:${tag}`;
  const known = session.found.get(memo);
  if (known !== undefined) return known;
  let index = tag === undefined ? -1 : session.sent.findIndex((sent) => sent.messageId === tag);
  if (index === -1 && message.role === "user") {
    const text = userMessageText("content" in message ? message.content : undefined);
    index = session.sent.findIndex((sent) => sent.via === "text" && sent.body === text);
  }
  const sent = session.sent[index];
  if (sent === undefined) return undefined;
  session.sent.splice(index, 1);
  session.found.set(memo, sent.messageId);
  return sent.messageId;
}

export function messageTag(message: unknown): string | undefined {
  if (typeof message !== "object" || message === null || !("tag" in message)) return undefined;
  const { tag } = message;
  return typeof tag === "string" ? tag : undefined;
}

export function endInjectedUserTurns(sessionID: string): void {
  const turns = envoyPluginInterface().injectedUserTurns;
  const typed = turns.get(sessionID)?.sent.filter((sent) => sent.via === "typed") ?? [];
  if (typed.length === 0) turns.delete(sessionID);
  else turns.set(sessionID, { found: new Map(), sent: typed });
}

export function forgetInjectedUserTurns(sessionID: string): void {
  envoyPluginInterface().injectedUserTurns.delete(sessionID);
}
