import { describe, expect, test } from "bun:test";
import { resolve } from "node:path";
import { BROKER_VARIABLES } from "@legion/cipher-client/environment";
import { dispatchCommandEnv } from "@legion/envoy-client/codex-command-env";
import { SESSION_VARIABLES } from "@legion/envoy-client/dispatch-session-directory";

const CALLING_THREAD = "thread-owner-1111";
const OTHER_THREAD = "thread-victim-9999";

import { dispatchToolRefusal } from "@legion/envoy-client/codex-dispatch-tool";

describe("dispatchToolRefusal and dispatchCommandEnv", () => {
  // If this test fails because it is brittle, delete it.
  test("refuses unknown subcommands, prototype keys, refused subcommands, and refused options", () => {
    expect(dispatchToolRefusal([])).toBeUndefined();
    expect(dispatchToolRefusal(["--help"])).toBeUndefined();
    expect(dispatchToolRefusal(["whoami"])).toBeUndefined();
    expect(dispatchToolRefusal(["api", "--path", "/api/v1/whoami"])).toBeUndefined();
    expect(dispatchToolRefusal(["result", "--issue", "DSP-1", "--check", "k1"])).toBeUndefined();
    expect(
      dispatchToolRefusal(["issue", "blocker", "add", "--issue", "DSP-1", "--blocked-by", "DSP-2"])
    ).toBeUndefined();
    expect(dispatchToolRefusal(["issue", "blocker", "remove", "--issue", "DSP-1"])).toBeUndefined();
    expect(
      dispatchToolRefusal(["issue", "--project", "DSP", "--title", "Blocker"])
    ).toBeUndefined();
    expect(dispatchToolRefusal(["issue", "blocker", "move", "--issue", "DSP-1"])).toContain(
      '"issue blocker move"'
    );
    expect(dispatchToolRefusal(["issue", "blocker"])).toContain('"issue blocker"');
    for (const name of ["issue close", "plan register", "task take"]) {
      expect(dispatchToolRefusal([...name.split(" "), "--issue", "DSP-1"])).toMatch(
        new RegExp(`"${name}" is not allowed .* key of a process that Legion started`)
      );
    }

    expect(dispatchToolRefusal(["proxy", "--socket", "/tmp/x.sock", "--", "true"])).toContain(
      '"proxy"'
    );
    expect(dispatchToolRefusal(["login", "--device"])).toContain('"login"');
    expect(dispatchToolRefusal(["resend", "/tmp/saved/key.json"])).toContain("not supported");
    expect(dispatchToolRefusal(["agent"])).toBeUndefined();
    expect(dispatchToolRefusal(["start-task"])).toContain("task start");
    expect(dispatchToolRefusal(["task start"])).toContain("separate element");
    expect(dispatchToolRefusal(["task start", "extra"])).toContain("separate element");
    expect(dispatchToolRefusal(["task", "start"])).toBeUndefined();
    expect(dispatchToolRefusal(["task"])).toContain("not supported");
    expect(dispatchToolRefusal(["task", "read"])).toContain("not supported");
    expect(dispatchToolRefusal(["task", "start", "extra"])).toContain(
      "does not accept extra arguments"
    );
    expect(dispatchToolRefusal(["task", "start", "--flag"])).toContain(
      "does not accept extra arguments"
    );
    expect(dispatchToolRefusal(["declare-wait", "my-key"])).toBeUndefined();
    expect(dispatchToolRefusal(["logout"])).toContain('"logout"');
    expect(dispatchToolRefusal(["exec", "sh"])).toContain('"exec"');
    expect(dispatchToolRefusal(["constructor"])).toContain('"constructor"');
    expect(dispatchToolRefusal(["toString"])).toContain('"toString"');
    expect(dispatchToolRefusal(["--dry-run", "whoami"])).toContain('"--dry-run"');

    expect(dispatchToolRefusal(["api", "--method", "POST", "--path", "/api/v1/issues"])).toContain(
      "--method"
    );
    expect(
      dispatchToolRefusal(["api", "--method=DELETE", "--path", "/api/v1/comments/c-1"])
    ).toContain("--method");
    expect(
      dispatchToolRefusal(["api", "--method-file", "-", "--path", "/api/v1/issues"])
    ).toContain("--method-file");
    expect(
      dispatchToolRefusal(["api", "--method-file=/etc/method", "--path", "/api/v1/issues"])
    ).toContain("--method-file");
    expect(dispatchToolRefusal(["result", "--project", "DSP"])).toContain("--project");
    expect(dispatchToolRefusal(["result", "--project=DSP"])).toContain("--project");
    expect(dispatchToolRefusal(["result", "--project-file", "-"])).toContain("--project-file");
  });

  // If this test fails because it is brittle, delete it.
  test("strips every SESSION_VARIABLES entry from the base environment and binds CODEX_THREAD_ID", () => {
    const poisoned: Record<string, string> = {
      CLAUDE_CODE_SESSION_ID: "claude-other",
      CODEX_THREAD_ID: OTHER_THREAD,
      DISPATCH_HOST: "claude",
      DISPATCH_SESSION_ID: "omp-other",
      ENVOY_SESSION_ID: "qa-other",
      KEEP_ME: "yes",
    };
    const env = dispatchCommandEnv(poisoned, {
      configFilePath: "/tmp/envoy.json",
      home: "/tmp/codex-home",
      sessionId: CALLING_THREAD,
    });
    for (const variable of SESSION_VARIABLES) {
      if (variable === "CODEX_THREAD_ID") {
        expect(env[variable]).toBe(CALLING_THREAD);
      } else {
        expect(env[variable]).toBeUndefined();
      }
    }
    expect(env["DISPATCH_HOST"]).toBe("codex");
    expect(env["CODEX_HOME"]).toBe("/tmp/codex-home");
    expect(env["ENVOY_CONFIG_FILE"]).toBe("/tmp/envoy.json");
  });

  // If this test fails because it is brittle, delete it.
  test("credential and sign-in file paths keep the server's cwd, including every broker path variable", () => {
    const paths = [
      ...BROKER_VARIABLES.filter((name) => name === "HOME" || /(?:_FILE|_DIR|_HOME)$/.test(name)),
      "DISPATCH_TOKEN_FILE",
      "DISPATCH_BROKER_TOKEN_FILE",
      "DISPATCH_BROKER_DPOP_KEY_FILE",
      "DISPATCH_STATE_DIR",
      "ENVOY_TOKEN_FILE",
      "SSL_CERT_FILE",
      "SSL_CERT_DIR",
      "NODE_EXTRA_CA_CERTS",
    ];
    const base = Object.fromEntries(paths.map((name) => [name, `credentials/${name}`]));
    const env = dispatchCommandEnv(base, {
      configFilePath: null,
      home: "/codex-home",
      sessionId: CALLING_THREAD,
    });
    for (const name of paths) expect(env[name]).toBe(resolve(`credentials/${name}`));
    const spaced = dispatchCommandEnv(
      {
        AGENT_SECRETS_DEVICE_LOGIN_FILE: "  credentials/login.json  ",
        DISPATCH_TOKEN_FILE: " credentials/token ",
      },
      { configFilePath: null, home: "/codex-home", sessionId: CALLING_THREAD }
    );
    expect(spaced["AGENT_SECRETS_DEVICE_LOGIN_FILE"]).toBe(resolve("credentials/login.json"));
    expect(spaced["DISPATCH_TOKEN_FILE"]).toBe(resolve(" credentials/token "));
  });

  // If this test fails because it is brittle, delete it.
  test("PATH keeps only its absolute entries, in order, else a fixed system PATH", () => {
    const options = { configFilePath: null, home: "/codex-home", sessionId: CALLING_THREAD };
    const mixed = ":.:bin:/opt/tools/bin::node_modules/.bin:/usr/bin:~/bin:";
    expect(dispatchCommandEnv({ PATH: mixed }, options)["PATH"]).toBe("/opt/tools/bin:/usr/bin");
    for (const path of [undefined, "", ":", ".:bin:node_modules/.bin"]) {
      expect(dispatchCommandEnv({ PATH: path }, options)["PATH"]).toBe(
        "/usr/local/bin:/usr/bin:/bin"
      );
    }
  });
});
