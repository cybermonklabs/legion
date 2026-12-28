import { resolve } from "node:path";
import type { ConversationPage } from "./live-conversation-browser";
import { checkPhase, type Report } from "./live-conversation-check";
import {
  assistantControl,
  inventory,
  type NativeAttachmentInventoryEntry,
  nativeAttachment,
  withoutReceipts,
} from "./live-conversation-native";
import {
  type NativeMentionAdmission,
  nativeMentionControlPrompt,
  nativeMentionControlReply,
  nativeMentionEntries,
  nativeMentionMarkers,
  nativeMentionNames,
  nativeMentionPrompt,
  nativeMentionReply,
  nativeMentionWords,
} from "./live-conversation-native-inputs";
import { startNativeTerminal } from "./live-conversation-native-terminal";
import { fields, fixturePng, type TranscriptRow, waitFor } from "./live-conversation-runtime";
import { terminalEarlierTurns } from "./live-conversation-scenarios";

export async function nativeMentionScenario(
  view: ConversationPage,
  baseline: boolean,
  options: Omit<Parameters<typeof startNativeTerminal>[0], "signal" | "fixture">
): Promise<{
  cases: Report[];
  nativeInventory: NativeAttachmentInventoryEntry[];
  provider: NativeMentionAdmission;
}> {
  const terminal = await startNativeTerminal({
    ...options,
    fixture: "mentions",
    signal: view.signal,
  });
  try {
    const scope = (rows: TranscriptRow[]) =>
      rows.filter(
        (row) =>
          row.sessionId === terminal.id && row.isSidechain !== true && row.agentId === undefined
      );
    const paths = {
      fit: resolve(terminal.cwd, nativeMentionNames.fit),
      long: resolve(terminal.cwd, nativeMentionNames.long),
      directory: resolve(terminal.cwd, nativeMentionNames.directory),
      image: resolve(terminal.cwd, nativeMentionNames.image),
    };
    const refersTo = (kind: keyof typeof nativeMentionNames) => (row: TranscriptRow) =>
      fields(row.attachment)[kind === "directory" ? "path" : "filename"] === paths[kind];
    const checks = [
      ...(["fit", "long"] as const).map((kind) =>
        nativeAttachment(
          kind === "fit"
            ? "mention an inside text file at the exact public character cap"
            : "mention an outside text file beyond the public character cap",
          {
            kind: "file",
            source: "Claude Code file context",
            first: kind === "fit" ? nativeMentionMarkers.fitFirst : nativeMentionMarkers.longFirst,
            tail: kind === "fit" ? nativeMentionMarkers.fitTail : nativeMentionMarkers.longTail,
            fit: kind === "fit" ? "exact" : "truncated",
            withholdsMetadata: true,
            mention: {
              kind: "text",
              name: nativeMentionNames[kind],
              path: paths[kind],
              words: nativeMentionWords[kind],
            },
          },
          refersTo(kind)
        )
      ),
      nativeAttachment(
        "mention an outside directory with a folded listing",
        {
          kind: "directory",
          source: "Claude Code directory context",
          first: nativeMentionEntries[0],
          withholdsMetadata: true,
          mention: {
            kind: "directory",
            name: nativeMentionNames.directory,
            path: paths.directory,
            entries: nativeMentionEntries,
          },
        },
        refersTo("directory")
      ),
      nativeAttachment(
        "mention a PNG and show only its relative name and image placeholder",
        {
          kind: "file",
          source: "Claude Code file context",
          mention: {
            kind: "image",
            name: nativeMentionNames.image,
            path: paths.image,
            base64: fixturePng,
          },
        },
        refersTo("image")
      ),
    ];
    await view.open(terminal.id);
    for (const turn of ["before", "mentions", "after"] as const) {
      await terminal.submit(
        turn === "mentions"
          ? nativeMentionPrompt(terminal.id)
          : nativeMentionControlPrompt(terminal.id, turn)
      );
      const control = assistantControl(
        turn === "mentions" ? nativeMentionReply : nativeMentionControlReply(turn)
      );
      await waitFor(
        `the native mention ${turn} reply`,
        async () => control.select?.(scope(await terminal.journal.read())),
        60000,
        view.signal
      );
    }
    const phase = "Claude Code native terminal mentions";
    const mentionCases = [
      assistantControl(nativeMentionControlReply("before")),
      ...checks,
      assistantControl(nativeMentionReply),
      assistantControl(nativeMentionControlReply("after")),
    ];
    const globalPrivateValues = [...Object.values(paths), fixturePng];
    const cases = await checkPhase({
      baseline,
      journal: terminal.journal,
      view,
      scope,
      phase,
      mode: "frame",
      globalPrivateValues,
      cases: mentionCases,
    });
    const rows = scope(await terminal.journal.read());
    const ids = cases.flatMap(({ nativeAttachment }) => nativeAttachment?.wireId ?? []);
    if (
      ids.length !== 4 ||
      new Set(ids).size !== 4 ||
      Object.values(paths).some(
        (path) =>
          rows.filter(
            (row) =>
              row.type === "attachment" &&
              (fields(row.attachment).filename === path || fields(row.attachment).path === path)
          ).length !== 1
      )
    ) {
      cases.push({
        phase,
        kind: "distinct native mentions",
        operation: "join each fixture to exactly one native append UUID",
        baseline: "shown",
        failures: ["the four mentions did not each produce one distinct native attachment"],
      });
    }
    const url = new URL("/native-mentions", options.modelUrl);
    url.searchParams.set("session", terminal.id);
    const response = await fetch(url, { signal: view.signal });
    if (!response.ok) throw new Error("The provider saved no native mention admission receipt");
    const provider = (await response.json()) as NativeMentionAdmission;
    const admitted =
      provider.session === terminal.id &&
      provider.requests > 0 &&
      provider.accepted === true &&
      provider.fitText === true &&
      provider.longText === true &&
      provider.directory === true &&
      provider.directoryEntries === nativeMentionEntries.length &&
      provider.image === true &&
      provider.imageBlocks === 1;
    cases.push({
      phase,
      kind: "native model admission",
      operation: "require both authored files, every directory entry and the PNG in model input",
      baseline: "shown",
      verdict: admitted ? "shown" : undefined,
      failures: admitted ? [] : ["the provider did not admit all four authored fixtures"],
    });
    const ceiling = (await terminal.journal.read()).length;
    cases.push(
      ...withoutReceipts(
        await terminalEarlierTurns({
          view,
          terminal,
          scope,
          phase,
          phases: [
            {
              cases: mentionCases,
              failed: new Map(),
              scope: (rows) => scope(rows).filter((row) => row.line <= ceiling),
            },
          ],
          baseline,
          globalPrivateValues,
        })
      )
    );
    return { cases, nativeInventory: await inventory(terminal.journal, terminal.id), provider };
  } finally {
    await terminal.stop();
  }
}
