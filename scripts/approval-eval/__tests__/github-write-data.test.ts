import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { SIGNATURE } from "../owner-eval";

// Execute the shipped recipe, not a parallel copy of its quoting expression. The curl stub
// captures data locally; this test neither asks for a grant nor makes a network request.
test("the documented GitHub recipe round-trips signed, quoted multiline text as data", async () => {
  const directory = temporaryDirectory("github-write-data-");
  const reference = await Bun.file(
    join(import.meta.dir, "../../../skills/owner-proxy/references/never-decide.md")
  ).text();
  const scripts = [...reference.matchAll(/```sh\n([\s\S]*?)\n```/g)].map((match) => match[1]);
  expect(scripts).toHaveLength(2);
  const json = join(directory, "body with spaces.json");
  const text = join(directory, "signed text.txt");
  const meta = join(directory, "metadata.json");
  const capture = join(directory, "capture.json");
  const signed = `${SIGNATURE}\nQuoted evidence: \"keep this\"; a literal apostrophe: '.\nLiteral shell-looking text: $EXAMPLE and $(example), never commands.\n`;
  await Bun.write(text, signed);
  await Bun.write(meta, JSON.stringify({ commit_id: "1234567", event: "APPROVE" }));
  await Bun.write(
    join(directory, "curl"),
    `#!${process.execPath}\nconst args = process.argv.slice(2);\nconst body = args[args.indexOf('--data-binary') + 1];\nconst header = await Bun.stdin.text();\nawait Bun.write(process.env.CAPTURE, JSON.stringify({args, header, body: await Bun.file(body.slice(1)).json()}));\n`
  );
  await chmod(join(directory, "curl"), 0o700);
  const env = {
    ...process.env,
    PATH: `${directory}:${process.env.PATH ?? ""}`,
    json,
    text,
    meta,
    CAPTURE: capture,
    TEST_TOKEN: fixtureSecret("github"),
  };
  const build = Bun.spawn(["sh", "-c", scripts[0]], { env, stdout: "pipe", stderr: "pipe" });
  expect(await build.exited, await new Response(build.stderr).text()).toBe(0);
  const grant = /^sh -c '([^\n]+)' sh <json-file> <path>$/.exec(scripts[1]);
  expect(grant).not.toBeNull();
  if (!grant) throw new Error("The shipped recipe has no fixed grant program");
  const send = Bun.spawn(
    [
      "sh",
      "-c",
      grant[1].replaceAll("$<NAME>", "$TEST_TOKEN"),
      "sh",
      json,
      "repos/example/repository/pulls/1/reviews",
    ],
    { env, stdout: "pipe", stderr: "pipe" }
  );
  expect(await send.exited, await new Response(send.stderr).text()).toBe(0);
  const recorded = await Bun.file(capture).json();
  expect(recorded.body).toEqual({ commit_id: "1234567", event: "APPROVE", body: signed });
  expect(recorded.header).toBe(`Authorization: Bearer ${env.TEST_TOKEN}`);
  expect(recorded.args.join(" ")).not.toContain(env.TEST_TOKEN);
  expect(recorded.args.join(" ")).not.toContain(signed);
  expect(await new Response(send.stdout).text()).toBe("");
});
