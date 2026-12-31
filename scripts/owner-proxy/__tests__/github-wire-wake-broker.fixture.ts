import { runGitHubReadWorker } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import {
  type GithubArchitectureReplies,
  replyGithubArchitecture,
} from "./github-wire-architecture.fixture.ts";
import { sendDispatchCall } from "./github-wire-dispatch-relay.fixture.ts";
import { githubWireFetch, sendToWireFixture } from "./github-wire-wake-http.fixture.ts";
import { runFixtureProcess } from "./github-wire-wake-process.fixture.ts";

const spawn = Bun.spawn;
let architecture: Promise<GithubArchitectureReplies> | undefined;
Bun.spawn = ((...args: unknown[]) => {
  const [options] = args;
  if (
    options === null ||
    typeof options !== "object" ||
    !("cmd" in options) ||
    !Array.isArray(options.cmd)
  ) {
    return Reflect.apply(spawn, Bun, args);
  }
  const command = options.cmd;
  const architecturePath = process.env.GITHUB_WIRE_WAKE_ARCHITECTURE;
  if (command[0] === "gh" && architecturePath) {
    return runFixtureProcess(async () => {
      architecture ??= Bun.file(architecturePath).json();
      return replyGithubArchitecture(command.slice(1), await architecture);
    });
  }
  const socket = process.env.GITHUB_WIRE_WAKE_DISPATCH_SOCKET;
  if (command[0] === "dispatch" && socket) {
    const stdin = "stdin" in options ? options.stdin : undefined;
    if (stdin !== "ignore" && !(stdin instanceof Blob)) {
      throw new Error("The Dispatch relay requires a body blob or ignored stdin");
    }
    return runFixtureProcess(async (signal) =>
      sendDispatchCall(
        socket,
        {
          args: command.slice(1),
          origin: process.env.GITHUB_WIRE_WAKE_ORIGIN ?? "",
          run: Number(process.env.GITHUB_WIRE_WAKE_RUN),
          stdin: stdin === "ignore" ? "" : await stdin.text(),
        },
        signal,
        sendToWireFixture
      )
    );
  }
  if (
    command[0] !== "agent-secrets" ||
    command[1] !== "WIRE_GITHUB=OWNER_PROXY_GITHUB_READ_TOKEN"
  ) {
    return Reflect.apply(spawn, Bun, args);
  }
  const separator = command.indexOf("--");
  const [binary, script, ...requestArgs] = command.slice(separator + 1);
  if (
    separator < 0 ||
    binary !== process.execPath ||
    script !== process.env.GITHUB_WIRE_WAKE_TRANSPORT ||
    requestArgs.length !== 3
  ) {
    throw new Error("Unexpected GitHub wire broker command");
  }
  const env = "env" in options ? options.env : undefined;
  if (typeof env !== "object" || env === null) throw new Error("Missing GitHub wire environment");
  return runFixtureProcess(async (signal) => {
    const send = Object.assign(
      (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
        const request = new Request(input, init);
        return githubWireFetch(request, { signal: AbortSignal.any([signal, request.signal]) });
      },
      { preconnect: githubWireFetch.preconnect }
    );
    const { body, exitCode } = await runGitHubReadWorker(
      requestArgs,
      { ...env, OWNER_PROXY_GITHUB_READ_TOKEN: process.env.GITHUB_WIRE_WAKE_BEARER },
      send
    );
    return { stdout: `${JSON.stringify(body)}\n`, stderr: "", exitCode };
  });
}) as typeof Bun.spawn;
