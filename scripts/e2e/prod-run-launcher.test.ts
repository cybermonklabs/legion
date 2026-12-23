import { expect, test } from "bun:test";
import { chmod, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

// The cold-launch prerequisites are stubbed; bash and the process ownership boundary remain real.
test.skipIf(process.platform !== "linux")(
  "the launcher enters the repository's process subreaper before it starts a build check",
  async () => {
    const dir = await mkdtemp(join(tmpdir(), "prod-run-launch"));
    try {
      const mark = join(dir, "mark");
      const files = {
        git: "#!/bin/sh\nexit 0\n",
        go: '#!/bin/sh\nprintf "%s\\n" "$LEGION_E2E_SUBREAPER" >"$RUN_MARK"\nexit 99\n',
        legion: "#!/bin/sh\nexit 99\n",
        dispatch: "#!/bin/sh\nexit 99\n",
        driver: "#!/bin/sh\nexit 99\n",
        "envoy-listener": "#!/bin/sh\nexit 99\n",
      };
      for (const [name, body] of Object.entries(files)) {
        const path = join(dir, name);
        await Bun.write(path, body);
        await chmod(path, 0o700);
      }
      const result = Bun.spawnSync(
        [
          "/bin/bash",
          join(import.meta.dir, "prod-run.sh"),
          "--scenario",
          "rehearsal",
          "--build-ref",
          "a".repeat(40),
          "--evidence-dir",
          join(dir, "evidence"),
        ],
        { env: { PATH: `${dir}:/usr/bin:/bin`, LIVE_RIG_PREBUILT: dir, RUN_MARK: mark } }
      );
      expect(result.exitCode).toBe(2);
      expect(result.stderr.toString()).toContain("cannot read legion build information");
      expect((await Bun.file(mark).text()).trim()).toMatch(/^\d+ \d+$/);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
);
