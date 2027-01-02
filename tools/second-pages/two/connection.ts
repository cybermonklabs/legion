import { DOCUMENT_TOO_LARGE_CLOSE_REASON } from "@legion/contracts/dispatch-api-limits";
import type {
  ConnectionCallbacks,
  ConnectionStatus,
  DocumentConnection,
  PendingState,
  RefusalOutcome,
} from "@legion/proof-editor/transport";

import { reconnectDelayMs } from "../../api/live-socket";
import { webSocketParameters } from "../../api/request-context";
import { readColorToken } from "../../theme/color-tokens";
import { importWhenOnline } from "../shell/DeploymentResilience";

const PRESENCE_COLOR_TOKENS = [
  "--color-presence-1",
  "--color-presence-2",
  "--color-presence-3",
  "--color-presence-4",
  "--color-presence-5",
  "--color-presence-6",
] as const;

export const SCHEMA_REFUSAL_DELAYS_MS = [0, 1_000, 2_000, 4_000, 8_000] as const;

export type ConnectionState = ConnectionStatus | "failed";
function savedEdits(count: number): string {
  return count === 1 ? "1 edit" : `${count} edits`;
}

export type ShownPending = PendingState & {
  refused?: number;
  refusedKept?: number;
  refusedKeptInTab?: number;
};

function keptWords(refused: number, kept: number, inTab: number): string {
  if (kept === 0) {
    if (refused === 1) {
      return "It could not be kept in this browser.";
    }
    return refused === 2
      ? "Neither could be kept in this browser."
      : "None could be kept in this browser.";
  }
  if (inTab > 0 && inTab < kept) {
    const inBrowser = kept - inTab;
    return `${inBrowser} of them ${inBrowser === 1 ? "is" : "are"} kept in this browser and ${inTab} in this tab.`;
  }
  const place = inTab === 0 ? "this browser" : "this tab";
  if (kept < refused) {
    return `${kept} of them ${kept === 1 ? "is" : "are"} kept in ${place}.`;
  }
  if (refused === 1) {
    return `It is kept in ${place}.`;
  }
  return refused === 2 ? `Both are kept in ${place}.` : `All are kept in ${place}.`;
}

function refusedNotice(
  pending: Pick<ShownPending, "refused" | "refusedKept" | "refusedKeptInTab">,
  cause = "it holds content this document does not take."
): string | undefined {
  const refused = pending.refused ?? 0;
  if (refused === 0) {
    return undefined;
  }
  const later = refused - 1;
  const kept = Math.min(pending.refusedKept ?? refused, refused);
  const words = [
    `Your last edit was not saved: ${cause}`,
    later === 0
      ? undefined
      : later === 1
        ? "1 later edit that builds on it was not saved either."
        : `${later} later edits that build on it were not saved either.`,
    keptWords(refused, kept, Math.min(pending.refusedKeptInTab ?? 0, kept)),
  ];
  return words.filter((sentence) => sentence !== undefined).join(" ");
}

export type RefusedEdits = Pick<RefusalOutcome, "dropped" | "kept" | "keptInTab" | "reason">;

export function refusalNotice(outcome: RefusedEdits): string | undefined {
  const tooLarge = outcome.reason === DOCUMENT_TOO_LARGE_CLOSE_REASON;
  const notice = refusedNotice(
    {
      refused: outcome.dropped,
      refusedKept: outcome.kept,
      refusedKeptInTab: outcome.keptInTab,
    },
    tooLarge ? "with it, this document would be over its limit of 1 MB." : undefined
  );
  return notice === undefined || !tooLarge
    ? notice
    : `${notice} To add more, shorten the text or split the document.`;
}

export function awaitsAcknowledgement(
  connection: ConnectionState,
  pending: PendingState | undefined
): boolean {
  return (
    connection === "connected" && pending?.stored === true && pending.count > 0 && !pending.readOnly
  );
}

export function readOnlyNotice(pending: PendingState | undefined): string | undefined {
  return pending?.readOnly && pending.count > 0
    ? `${savedEdits(pending.count)} ${pending.stored ? "saved in this browser" : "kept only in this tab"} can't be sent: this document is read-only.`
    : undefined;
}

export function unconfirmedNotice(pending: PendingState): string {
  return `${savedEdits(pending.count)} saved in this browser, not confirmed by Dispatch yet.`;
}

export function unstoredNotice(pending: PendingState | undefined): string | undefined {
  return pending === undefined || pending.readOnly || pending.stored
    ? undefined
    : "Edits typed now will not survive a reload.";
}

function standingNotice(pending: ShownPending): string | undefined {
  return pending.readOnly ? readOnlyNotice(pending) : unstoredNotice(pending);
}

export function pendingNotice(
  connection: ConnectionState,
  pending: ShownPending | undefined,
  acknowledgementLate = false
): string | undefined {
  if (pending === undefined) {
    return undefined;
  }
  const refusal = refusedNotice(pending);
  const standing = standingNotice(pending);
  if (standing !== undefined) {
    return refusal === undefined ? standing : `${standing} ${refusal}`;
  }
  if (
    (pending.count > 0 && (connection === "offline" || connection === "connecting")) ||
    (awaitsAcknowledgement(connection, pending) && acknowledgementLate)
  ) {
    return unconfirmedNotice(pending);
  }
  return refusal;
}

export function connectionLabel(
  connection: ConnectionState,
  notice: string | undefined = undefined
): string {
  let label: string;
  switch (connection) {
    case "connecting":
      label = "Connecting to the document…";
      break;
    case "failed":
      label = "The document could not load";
      break;
    default:
      label = connection;
  }
  return notice === undefined ? label : `${label} · ${notice}`;
}

export type ConnectDocument = (
  artifactId: string,
  callbacks: ConnectionCallbacks
) => DocumentConnection;

export function colorForLogin(login: string): string {
  let hash = 0;
  for (const character of login) {
    hash = (hash * 31 + character.charCodeAt(0)) | 0;
  }
  return readColorToken(
    PRESENCE_COLOR_TOKENS[Math.abs(hash) % PRESENCE_COLOR_TOKENS.length] ?? PRESENCE_COLOR_TOKENS[0]
  );
}

export function wsUrl(artifactId: string): string {
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${protocol}//${window.location.host}/ws/doc/${encodeURIComponent(artifactId)}`;
}

export async function loadDocumentTransport(): Promise<ConnectDocument> {
  const { createDocumentConnection } = await importWhenOnline(
    () => import("@legion/proof-editor/transport")
  );
  return (artifactId, callbacks) =>
    createDocumentConnection({
      artifactId,
      callbacks,
      parameters: webSocketParameters(),
      reconnectDelayMs,
      url: wsUrl(artifactId),
    });
}
