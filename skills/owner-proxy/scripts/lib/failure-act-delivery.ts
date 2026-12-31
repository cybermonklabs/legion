import {
  type CommandResult,
  captureCommand,
  captureKeyedDispatchCreate,
  dispatchCreateKey,
} from "./commands.ts";
import { decodeDispatchCreateOutcome } from "./dispatch-create-outcome.ts";
import type { ActNoticeDelivery } from "./failure-act-report.ts";
import { type NativeNoticeReceipt, sendNativeNotice } from "./failure-native-notice.ts";
import { field, stringField } from "./json.ts";

export class ReportDocumentCreateRefused extends Error {
  override name = "ReportDocumentCreateRefused";

  constructor(readonly code: string) {
    super(`Dispatch refused to create the report document (${code})`);
  }
}

async function run(command: string[], stdin?: string): Promise<string> {
  const result = await captureCommand(command, { timeoutMs: 30_000, stdin });
  return commandOutput(command, result);
}

function commandOutput(command: string[], result: CommandResult): string {
  if (result.envoyStubbed) throw new Error("Envoy notice delivery is unavailable");
  if (result.code === 0) return result.stdout;
  if (
    command[0] === "envoy" &&
    command.at(-1)?.startsWith("notifications.role.") &&
    /answered POST .* with HTTP 202,/.test(result.stderr)
  )
    return result.stdout;
  const detail = (result.stderr || result.stdout).trim();
  throw new Error(
    `${command[0]} ${command[1]} ${result.timedOut ? "timed out" : `exited ${result.code}`}${detail ? `: ${detail}` : ""}`
  );
}

async function documentId(project: string | undefined, readOnly: boolean): Promise<string> {
  if (!project) throw new Error("The Inbox notice requires a configured report project");
  const name = "owner-proxy-reports.md";
  const slug = "owner-proxy-reports-md";
  const path = `/api/v1/projects/${encodeURIComponent(project)}/artifacts`;
  const query = ["dispatch", "api", "--path", `${path}/${slug}`];
  let artifact: unknown;
  if (readOnly) {
    artifact = JSON.parse(await run(query));
  } else {
    const result = await captureKeyedDispatchCreate(
      path,
      dispatchCreateKey("report-document", project, slug),
      { name },
      { timeoutMs: 30_000, keyedOutcome: true }
    );
    const outcome = decodeDispatchCreateOutcome(result);
    if (outcome.status === "created" || outcome.status === "replayed") {
      artifact = field(outcome.receipt, "artifact");
    } else if (outcome.status === "committed_no_receipt") {
      artifact = JSON.parse(await run(query));
    } else if (outcome.status === "refused") {
      try {
        artifact = JSON.parse(await run(query));
      } catch {
        throw new ReportDocumentCreateRefused(outcome.code);
      }
      if (field(artifact, "kind") !== "doc" || !stringField(artifact, "id"))
        throw new ReportDocumentCreateRefused(outcome.code);
    } else {
      throw new Error(
        outcome.status === "uncertain"
          ? outcome.detail
          : "Dispatch is still creating the report document"
      );
    }
  }
  const id = stringField(artifact, "id");
  if (field(artifact, "kind") !== "doc" || !id)
    throw new Error(`Dispatch artifact ${project}/${slug} is not a document`);
  return id;
}

export async function sendActNotice(
  delivery: ActNoticeDelivery
): Promise<NativeNoticeReceipt | undefined> {
  switch (delivery.channel) {
    case "comment": {
      const issue = /^(?:dispatch:\/\/)?([A-Z][A-Z0-9]*-\d+)$/.exec(delivery.issue)?.[1];
      if (!issue) throw new Error("An owner report requires a Dispatch issue key");
      const path = `/api/v1/issues/${issue}/comments`;
      return sendNativeNotice({
        notice: delivery.notice,
        path,
        body: delivery.body,
        recipient: delivery.owner,
        operation: "comment",
      });
    }
    case "ask": {
      const id = await documentId(
        delivery.project,
        Boolean(delivery.notice.source) || delivery.documentReadOnly
      );
      return sendNativeNotice({
        notice: delivery.notice,
        path: `/api/v1/artifacts/${encodeURIComponent(id)}/asks`,
        body: delivery.body,
        recipient: delivery.asked_of,
        operation: "ask",
      });
    }
    case "session":
      await run(["envoy", "send", "--message-file", "-", delivery.session], delivery.body);
      break;
    case "role":
      await run(
        ["envoy", "send", "--message-file", "-", `notifications.role.${delivery.role}`],
        delivery.body
      );
      break;
  }
  return undefined;
}
