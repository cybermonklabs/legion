import { listOf, recordOf, stringOf } from "./corpus-io";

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

export async function askAgent(omp: string, request: AgentRequest): Promise<AgentAnswer> {
  const start = Date.now();
  try {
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
    const answer = answerOf(transcript);
    return {
      ...answer,
      transcript,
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
