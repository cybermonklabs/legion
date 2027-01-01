import { listOf, numberOf, recordOf, stringOf } from "./corpus-io";

export interface AgentRequest {
  arm: "with-skill" | "no-skill";
  caseId: string;
  home: string;
  directory: string;
  prompt: string;
  model?: string;
  tools?: string;
  environment?: Record<string, string>;
  skillName?: string;
  thinking?: string;
}
export interface AgentAnswer {
  text: string;
  model: string | null;
  latencyMs: number;
  failure: string | null;
  transcript?: string;
  rateLimit?: { resetAtMs: number };
}

export function answerOf(stdout: string): { text: string; model: string | null } {
  let text = "",
    model: string | null = null;
  for (const line of stdout.split("\n")) {
    let value: unknown;
    try {
      value = JSON.parse(line);
    } catch {
      continue;
    }
    const message = recordOf(recordOf(value)?.message);
    if (message?.role !== "assistant") continue;
    const parts = listOf(message.content)
      .flatMap((value) => {
        const block = recordOf(value);
        return block?.type === "text" && typeof block.text === "string" ? [block.text] : [];
      })
      .join("\n")
      .trim();
    if (parts) {
      text = parts;
      model = stringOf(message.model);
    }
  }
  return { text, model };
}

function terminalRateLimit(stdout: string): AgentAnswer["rateLimit"] {
  let limited: AgentAnswer["rateLimit"];
  for (const line of stdout.split("\n")) {
    let event: Record<string, unknown> | null;
    try {
      event = recordOf(JSON.parse(line));
    } catch {
      continue;
    }
    const message = recordOf(event?.message);
    if (message?.role === "assistant") {
      if (message.stopReason === "error") {
        const delay = numberOf(message.errorRetryAfterMs);
        limited =
          message.errorStatus === 429
            ? {
                resetAtMs:
                  (numberOf(message.timestamp) ?? Date.now()) +
                  (delay !== null && delay >= 0 ? delay : 1000),
              }
            : undefined;
      } else if (
        listOf(message.content).some((part) => {
          const block = recordOf(part);
          return block?.type === "text" && stringOf(block.text)?.trim();
        })
      )
        limited = undefined;
    }
    if (event?.type === "auto_retry_end") {
      if (event.success === true) limited = undefined;
      else {
        const resetAtMs = numberOf(event.resetAtMs);
        if (limited && resetAtMs !== null && resetAtMs >= 0) limited = { resetAtMs };
      }
    }
  }
  return limited;
}

export type AgentTransport = (
  omp: string,
  request: AgentRequest
) => Promise<{ transcript: string; error: string; code: number }>;

const spawnAgent: AgentTransport = async (omp, request) => {
  const child = Bun.spawn({
    cmd: [
      omp,
      "--profile",
      "fresh",
      "--cwd",
      request.directory,
      "--model",
      request.model ?? "claude-opus-5-5",
      "--thinking",
      request.thinking ?? "high",
      "--tools",
      request.tools ?? "read",
      "--no-extensions",
      "--no-rules",
      "--no-lsp",
      ...(request.arm === "no-skill"
        ? ["--no-skills"]
        : request.skillName
          ? ["--skills", request.skillName]
          : []),
      "--no-context-files",
      "--no-session",
      "--mode",
      "json",
      "-p",
    ],
    cwd: request.directory,
    env: request.environment ?? { HOME: request.home, PATH: process.env.PATH ?? "/usr/bin:/bin" },
    stdin: new Blob([request.prompt]),
    stdout: "pipe",
    stderr: "pipe",
    timeout: 300_000,
  });
  const [transcript, error, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { transcript, error, code };
};

export async function askAgent(
  omp: string,
  request: AgentRequest,
  transport: AgentTransport = spawnAgent
): Promise<AgentAnswer> {
  const start = Date.now();
  try {
    const { transcript, error, code } = await transport(omp, request);
    const answer = answerOf(transcript);
    const rateLimit = terminalRateLimit(transcript);
    return {
      ...answer,
      transcript,
      ...(rateLimit ? { rateLimit } : {}),
      latencyMs: Date.now() - start,
      failure:
        code !== 0 || !answer.text
          ? `the agent exited ${code}${answer.text ? "" : " with no answer"}: ${error.trim() || "no answer"}`
          : null,
    };
  } catch (error) {
    return {
      text: "",
      model: null,
      transcript: "",
      latencyMs: Date.now() - start,
      failure: `the agent could not be started: ${error instanceof Error ? error.message : "unknown error"}`,
    };
  }
}
