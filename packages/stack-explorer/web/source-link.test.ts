import { expect, test } from "bun:test";
import { githubSourceLink } from "./source-link";

const commit = "1234567890abcdef1234567890abcdef12345678";
const template = `https://github.com/example/engine/blob/${commit}/{file}#L{line}`;

test("GitHub links encode the file path without changing the repository, commit or line range", () => {
  expect(githubSourceLink(template, commit, "src/part #?%.ts", 4, 8)).toBe(
    `https://github.com/example/engine/blob/${commit}/src/part%20%23%3F%25.ts#L4-L8`
  );
});

test("source links omit destinations without a valid GitHub repository, pinned commit and file", () => {
  expect(
    githubSourceLink(template.replace("github.com", "example.invalid"), commit, "src/a.ts")
  ).toBeUndefined();
  expect(githubSourceLink(template, "main", "src/a.ts")).toBeUndefined();
  expect(githubSourceLink(template, commit, "../a.ts")).toBeUndefined();
  expect(
    githubSourceLink(template.replace("/engine/", "/../"), commit, "src/a.ts")
  ).toBeUndefined();
  expect(githubSourceLink(template, commit, "src/\ud800.ts")).toBeUndefined();
});
