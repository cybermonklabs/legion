import { type CommandResult, captureCommand, captureDispatchNoticeCommand } from "./commands.ts";
import type { ActNoticeDelivery } from "./failure-act-report.ts";
import { type NativeNoticeReceipt, sendNativeNotice } from "./failure-native-notice.ts";
import { field } from "./json.ts";
import { recordName, recordSlug } from "./record-doc.ts";
import { sendWakeReportPost } from "./wake-report-limit.ts";

async function run(command: string[], stdin?: string): Promise<string> {
  const result = await captureCommand(command, { timeoutMs: 30_000, stdin });
  return commandOutput(command, result);
}

async function runNotice(
  command: ["dispatch", "api" | "comment", ...string[]],
  path: string,
  stdin?: string
): Promise<string> {
  const result = await captureDispatchNoticeCommand(command, path, { timeoutMs: 30_000, stdin });
  return commandOutput(command, result);
}

function commandOutput(command: string[], result: CommandResult): string {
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

async function documentId(
  delivery: Extract<ActNoticeDelivery, { channel: "ask" }>
): Promise<string> {
  const { project, document, at } = delivery;
  if (!project) throw new Error("A file ledger requires report_project when report_to is absent");
  const day = at.slice(0, 10);
  const slug = document ? (document.split("/").at(3) ?? recordSlug(day)) : "owner-proxy-reports-md";
  const query = [
    "dispatch",
    "api",
    "--path",
    `/api/v1/projects/${encodeURIComponent(project)}/artifacts/${encodeURIComponent(slug)}`,
  ];
  let artifact: unknown;
  try {
    artifact = JSON.parse(await run(query));
  } catch (error) {
    if (
      document?.includes("/artifact/") ||
      !(error instanceof Error) ||
      !error.message.includes("ARTIFACT_NOT_FOUND")
    )
      throw error;
    const created = await captureCommand(
      [
        "dispatch",
        "artifact",
        "--project",
        project,
        "--name",
        document ? recordName(day) : "owner-proxy-reports.md",
      ],
      { timeoutMs: 30_000 }
    );
    try {
      artifact = JSON.parse(await run(query));
    } catch (readError) {
      if (created.code !== 0)
        throw new AggregateError(
          [readError],
          `Cannot create the report document in ${project} (exit ${created.code})`
        );
      throw readError;
    }
  }
  const id = field(artifact, "id");
  if (field(artifact, "kind") !== "doc" || typeof id !== "string")
    throw new Error(`Dispatch artifact ${project}/${slug} is not a document`);
  return id;
}

export async function sendActNotice(
  delivery: ActNoticeDelivery
): Promise<string | NativeNoticeReceipt | undefined> {
  switch (delivery.channel) {
    case "comment": {
      const issue = /^(?:dispatch:\/\/)?([A-Z][A-Z0-9]*-\d+)$/.exec(delivery.issue)?.[1];
      if (!issue) throw new Error("An owner report requires a Dispatch issue key");
      const path = `/api/v1/issues/${issue}/comments`;
      const command: ["dispatch", "comment", ...string[]] = [
        "dispatch",
        "comment",
        "--ref",
        delivery.issue,
        "--mention-person",
        delivery.owner,
        "--body-file",
        "-",
      ];
      const summarize = async (count: number) => {
        const body = `${count} additional owner proxy reports were deferred.`;
        if (delivery.notice) await runNotice(command, path, body);
        else await run(command, body);
      };
      if (delivery.notice) {
        return sendNativeNotice(
          {
            notice: delivery.notice,
            path,
            body: delivery.body,
            recipient: delivery.owner,
            question: false,
          },
          async (readPath) => JSON.parse(await run(["dispatch", "api", "--path", readPath])),
          async (body, author) =>
            JSON.parse(
              await runNotice(
                ["dispatch", "api", "--method", "POST", "--path", path, "--body-file", "-"],
                path,
                JSON.stringify({
                  body,
                  mentions: [{ target: `person:${delivery.owner}` }],
                  actor: { kind: author.kind, id: author.id },
                })
              )
            ),
          summarize
        );
      }
      const sent = await sendWakeReportPost(async () => {
        await run(command, delivery.body);
      }, summarize);
      if (!sent) throw new Error("Dispatch notice deferred by the wake limit");
      break;
    }
    case "ask": {
      const issue = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)\//.exec(delivery.document ?? "")?.[1];
      const path = issue
        ? `/api/v1/issues/${encodeURIComponent(issue)}/asks`
        : `/api/v1/artifacts/${encodeURIComponent(await documentId(delivery))}/asks`;
      const post = async (body: string, actor?: { kind: string; id: string }): Promise<unknown> => {
        const command: ["dispatch", "api", ...string[]] = [
          "dispatch",
          "api",
          "--method",
          "POST",
          "--path",
          path,
          "--body-file",
          "-",
        ];
        const input = JSON.stringify({
          asked_of: delivery.asked_of,
          question: body,
          ...(actor && { actor: { kind: actor.kind, id: actor.id } }),
        });
        return JSON.parse(
          delivery.notice ? await runNotice(command, path, input) : await run(command, input)
        );
      };
      const summarize = async (count: number) => {
        await post(`${count} additional owner proxy reports were deferred.`);
      };
      if (delivery.notice) {
        return sendNativeNotice(
          {
            notice: delivery.notice,
            path,
            body: delivery.body,
            recipient: delivery.asked_of,
            question: true,
          },
          async (readPath) => JSON.parse(await run(["dispatch", "api", "--path", readPath])),
          post,
          summarize
        );
      }
      let id: unknown;
      const sent = await sendWakeReportPost(async () => {
        id = field(await post(delivery.body), "id");
      }, summarize);
      if (!sent) throw new Error("Dispatch notice deferred by the wake limit");
      if (typeof id !== "string")
        throw new Error("Dispatch returned no ask ID for the owner report");
      return id;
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
