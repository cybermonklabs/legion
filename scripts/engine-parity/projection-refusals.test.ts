import { expect, test } from "bun:test";
import { stableJSON } from "./canonical.ts";
import type { JSONNode } from "./engine.ts";
import { projectionRows, readingOf, tally } from "./projection-refusals.ts";

const same = (left: JSONNode, right: JSONNode) => stableJSON(left) === stableJSON(right);
const projection: JSONNode = {
  type: "doc",
  content: [
    {
      type: "paragraph",
      content: [{ type: "text", text: " ", marks: [{ type: "strike_through" }] }],
    },
  ],
};
const code: JSONNode = { type: "doc", content: [{ type: "code_block" }] };

test("equal recorded Go refusals do not stand in for the browser or head read-back", () => {
  const treeID = "inherited:projection-read-error:example";
  const textID = "inherited:projection-read-error-written:example";
  const rows = projectionRows(
    [
      {
        id: "example",
        family: "placements",
        projectionTree: projection,
        headBrowserWriting: "~~~~&#x20;\n",
        headGoReadError: "recorded refusal",
      },
    ],
    {
      main: [
        {
          id: treeID,
          write: { markdown: "~~~~&#x20;\n", read_back: { refusal: { message: "base refusal" } } },
        },
        { id: textID, reads: { parse: { refusal: { message: "base refusal" } } } },
      ],
      head: [
        { id: treeID, write: { markdown: "~~~~ \n", read_back: { tree: code } } },
        {
          id: textID,
          reads: {
            parse: { refusal: { message: "head refusal" } },
            display_latest: { tree: code },
          },
        },
      ],
      browser: [{ id: textID, reads: { parse: { tree: projection } } }],
      headBrowser: [{ id: textID, reads: { parse: { tree: code } } }],
    },
    same
  );
  expect(rows).toHaveLength(1);
  const [row] = rows;
  expect(row?.main.write?.readBack?.reading).toBe("refused");
  expect(row?.head.write?.readBack?.reading).toBe("a code block");
  expect(row?.head.write?.markdown).toBe("~~~~ \n");
  expect(row?.head.reads.parse).toEqual({ reading: "refused", refusal: "head refusal" });
  expect(row?.head.reads.display_latest?.reading).toBe("a code block");
  expect(row?.browser?.reads.parse?.reading).toBe("projection");
  expect(tally(rows).get("browser at main\tparse of the recorded bytes\tprojection")).toBe(1);
  expect(row?.headBrowser?.reads.parse?.reading).toBe("a code block");
  expect(tally(rows).get("head\twrite\ta tilde run, other bytes, read back as a code block")).toBe(
    1
  );
});

test("a missing answer and an unrelated changed tree are not successful reads", () => {
  expect(readingOf(undefined, projection, same)).toEqual({ reading: "no answer" });
  const changed: JSONNode = { type: "doc", content: [{ type: "paragraph" }] };
  expect(readingOf({ tree: changed }, projection, same).reading).toBe("another tree");
  expect(readingOf({ tree: projection }, projection, same).reading).toBe("projection");
});

test("the projection report rejects missing dump arguments", () => {
  const run = Bun.spawnSync(
    ["bun", new URL("./projection-refusals.ts", import.meta.url).pathname],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect(run.exitCode).toBe(2);
  expect(run.stderr.toString()).toContain("usage:");
});
