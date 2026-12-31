import { expect, test } from "bun:test";

const api = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-github-api.ts",
  import.meta.url
);

test("a Dispatch issue's resolved repository takes precedence over its project default", async () => {
  const script = `
    import { resolveItemRepository } from ${JSON.stringify(api.href)};
    const spawn = Bun.spawn;
    Bun.spawn = (options, ...args) => {
      if (Array.isArray(options)) return spawn(options, ...args);
      const cmd = options.cmd;
      if (!Array.isArray(cmd) || cmd.join(' ') !== 'dispatch api --path /api/v1/projects')
        throw new Error('Unexpected command: ' + cmd);
      return { stdout: new Response('[{"key":"SMOKE","default_repo":"example/default"}]').body,
        stderr: new Response('').body, exited: Promise.resolve(0) };
    };
    const issue = 'dispatch://SMOKE-297/ask/139736cc-b6cf-47b5-91b1-45792f5318fa';
    const artifact = 'dispatch://SMOKE/artifact/policy-md/ask/139736cc-b6cf-47b5-91b1-45792f5318fa';
    const resolved = await resolveItemRepository(issue, 'SMOKE', () => 'example/override');
    const fallback = await resolveItemRepository(artifact, 'SMOKE');
    let refused;
    try {
      await resolveItemRepository(issue, 'SMOKE', () => { throw new Error('Could not read SMOKE-297'); });
    } catch (error) { refused = String(error); }
    console.log(JSON.stringify({ resolved, fallback, refused }));
  `;
  const child = Bun.spawn([process.execPath, "-e", script], { stdout: "pipe", stderr: "pipe" });
  const [exit, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(exit, stderr).toBe(0);
  expect(JSON.parse(stdout)).toEqual({
    resolved: "example/override",
    fallback: "example/default",
    refused: expect.stringContaining("SMOKE-297"),
  });
});
