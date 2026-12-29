import { captureCommand } from "./commands.ts";
import type { ReportDelivery } from "./failure-report.ts";
import { field } from "./json.ts";
import { recordName, recordSlug } from "./record-doc.ts";

async function run(command: string[], stdin?: string): Promise<string> {
  const result = await captureCommand(command, { timeoutMs: 30_000, stdin });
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

async function documentId(delivery: Extract<ReportDelivery, { channel: "ask" }>): Promise<string> {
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

export async function sendFailure(delivery: ReportDelivery): Promise<string | undefined> {
  switch (delivery.channel) {
    case "comment":
      await run(
        [
          "dispatch",
          "comment",
          "--ref",
          delivery.issue,
          "--mention-person",
          delivery.owner,
          "--body-file",
          "-",
        ],
        delivery.body
      );
      break;
    case "ask": {
      const issue = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)\//.exec(delivery.document ?? "")?.[1];
      const path = issue
        ? `/api/v1/issues/${encodeURIComponent(issue)}/asks`
        : `/api/v1/artifacts/${encodeURIComponent(await documentId(delivery))}/asks`;
      const output = await run(
        ["dispatch", "api", "--method", "POST", "--path", path, "--body-file", "-"],
        JSON.stringify({ asked_of: delivery.asked_of, question: delivery.body })
      );
      const id = field(JSON.parse(output), "id");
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
