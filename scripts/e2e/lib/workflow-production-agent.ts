type WorkflowTool = {
  name: string;
  label: string;
  description: string;
  parameters: {
    type: "object";
    additionalProperties: false;
    properties: Record<string, { type: "string" }>;
    required: string[];
  };
  execute(
    id: string,
    input: Record<string, string>,
    signal?: AbortSignal
  ): Promise<{ content: { type: "text"; text: string }[]; details: undefined }>;
};

export default function (pi: { registerTool(tool: WorkflowTool): void }) {
  const socket = process.env.WORKFLOW_PRODUCTION_AGENT_SOCKET;
  if (!socket) throw new Error("workflow agent socket is missing");

  function register(
    name: string,
    label: string,
    description: string,
    path: string,
    fields: string[]
  ) {
    pi.registerTool({
      name,
      label,
      description,
      parameters: {
        type: "object",
        additionalProperties: false,
        properties: Object.fromEntries(fields.map((field) => [field, { type: "string" as const }])),
        required: fields,
      },
      async execute(_id, input, signal) {
        const response = await fetch(`http://localhost/${path}`, {
          unix: socket,
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ ...input, pid: process.pid }),
          signal,
        });
        const text = await response.text();
        return { content: [{ type: "text", text }], details: undefined };
      },
    });
  }

  register(
    "workflow_receive",
    "Receive work",
    "Confirm this assignment and wait for its report facts.",
    "receive",
    ["task", "binding_id"]
  );
  register(
    "workflow_report",
    "Report work",
    "Submit the JSON report facts under this assignment's binding.",
    "report",
    ["binding_id", "facts_json"]
  );
}

async function launch() {
  const [omp, home, socket, model] = process.argv.slice(2);
  const key = process.env.ANTHROPIC_API_KEY;
  if (!omp || !home || !socket || !model || !key) return 2;
  const env: Record<string, string> = {
    HOME: home,
    PATH: process.env.PATH ?? "/usr/bin:/bin",
    ANTHROPIC_API_KEY: key,
    WORKFLOW_PRODUCTION_AGENT_SOCKET: socket,
  };
  for (const name of [
    "HTTPS_PROXY",
    "HTTP_PROXY",
    "NO_PROXY",
    "https_proxy",
    "http_proxy",
    "no_proxy",
    "SSL_CERT_FILE",
    "SSL_CERT_DIR",
    "NODE_EXTRA_CA_CERTS",
    "BUN_CONFIG_NO_GLOBAL_BIN_LINK",
  ]) {
    const value = process.env[name];
    if (value !== undefined) env[name] = value;
  }
  const agent = Bun.spawn(
    [
      omp,
      "--mode",
      "rpc",
      "--no-ui",
      "--no-session",
      "--model",
      model,
      "--thinking",
      "off",
      "--no-extensions",
      "--no-rules",
      "--no-skills",
      "--no-context-files",
      "--no-lsp",
      "--no-title",
      "--tools",
      "workflow_receive,workflow_report",
      "--extension",
      import.meta.path,
    ],
    { cwd: home, env, stdin: "pipe", stdout: "ignore", stderr: "ignore" }
  );
  const input = Bun.stdin.stream().getReader();
  async function forwardInput() {
    for (;;) {
      const next = await input.read();
      if (next.done) return;
      agent.stdin.write(next.value);
      await agent.stdin.flush();
    }
  }
  try {
    return await Promise.race([agent.exited, forwardInput().then(() => 0)]);
  } finally {
    if (agent.exitCode === null) agent.kill("SIGKILL");
    await agent.exited;
    await input.cancel();
  }
}

if (import.meta.main) {
  try {
    process.exit(await launch());
  } catch {
    process.exit(1);
  }
}
