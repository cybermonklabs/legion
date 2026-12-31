import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";

export interface ActContext {
  config: ProxyConfig;
  entry: ProxyEntry;
  records: readonly ProxyEntry[];
  text: string;
}

export interface ActWrite {
  path: string;
  method: "POST" | "PUT";
  body: Record<string, unknown>;
}

export type PreparedAct =
  | { status: "ready"; write: ActWrite }
  | { status: "wait" | "changed" | "answered"; reason: string; linked_item?: string }
  | { status: "rerun"; reason: string; observed_attempt: number };

export interface ActReceipt {
  source_id: string;
  source_id_kind?: "native" | "event" | "intent_marker";
  source_event_id?: number;
  acted_at?: string;
  token_id?: string;
  link: string;
  decision?: string;
  read_back: Record<string, unknown>;
}

export type ActCheck =
  | { status: "confirmed"; receipt: ActReceipt; reason?: string }
  | { status: "unknown"; reason: string; read_back?: Record<string, unknown> }
  | { status: "stale"; receipt: ActReceipt; reason: string; undo?: ActWrite };

export interface UndoCheck {
  confirmed: boolean;
  dismissed_by?: string;
  read_back?: Record<string, unknown>;
}
