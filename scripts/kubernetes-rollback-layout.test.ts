import { afterEach, expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { GIT_DEADLINE, git, OLD, STUBS } from "./kubernetes-guide-test-fixtures.ts";
import {
  GUIDE,
  type Layout,
  normalizeRollbackLayout,
  resolveCanonicalDestinations,
  splitGuide,
} from "./kubernetes-rollback-layout.ts";

const scratchDirectories: string[] = [];

afterEach(async () => {
  await Promise.all(
    scratchDirectories.splice(0).map((directory) => rm(directory, { recursive: true, force: true }))
  );
});

function pointer(path: string, anchor: string): string {
  return `This section is a file of its own: [\`${path}\`](${path.slice("docs/".length)}#${anchor}).`;
}

function guide(title: string, body: string): string {
  return `# Legion on Kubernetes

#### ${title}

${body}
`;
}

test("a carry destination map takes a canonical pointer over fallback ownership", () => {
  const title = "Rolling back idle release";
  const anchor = "rolling-back-idle-release";
  const destination = "docs/rollbacks/sections/canonical-idle-release.md";

  const destinations = resolveCanonicalDestinations([
    { guide: guide(title, "Stop the daemon."), pages: new Map() },
    { guide: guide(title, pointer(destination, anchor)), pages: new Map() },
  ]);

  expect(destinations.get(anchor)).toBe(destination);
});

test("a carry destination map refuses distinct canonical pointers for one anchor", () => {
  const title = "Rolling back idle release";
  const anchor = "rolling-back-idle-release";

  expect(() =>
    resolveCanonicalDestinations([
      {
        guide: guide(title, pointer("docs/rollbacks/sections/first-idle-release.md", anchor)),
        pages: new Map(),
      },
      {
        guide: guide(title, pointer("docs/rollbacks/sections/second-idle-release.md", anchor)),
        pages: new Map(),
      },
    ])
  ).toThrow("canonical destinations");
});

test("the layout refuses a procedure stored in an unsupported subsection", () => {
  const title = "Rolling back idle release";
  const anchor = "rolling-back-idle-release";
  const archived = "docs/rollbacks/sections/archive/idle.md";

  expect(() => splitGuide(guide(title, pointer(archived, anchor)))).toThrow(
    new RegExp(`the working tree.*${archived.replaceAll(".", "\\.")}`)
  );
});

test("two read-only pointers may name one canonical page", () => {
  const first = "Rolling back idle release";
  const second = "Rolling back the release that records each step";
  const destination = "docs/rollbacks/sections/shared-procedure.md";
  const input = `# Legion on Kubernetes

#### ${first}

${pointer(destination, "rolling-back-idle-release")}

#### ${second}

${pointer(destination, "rolling-back-the-release-that-records-each-step")}
`;

  const layout = splitGuide(input);

  expect(layout.guide).toBe(input);
  expect([...layout.files]).toEqual([]);
});

test("a plain split relinks a canonical page snapshot to its moved procedure", () => {
  const title = "Rolling back idle release";
  const anchor = "rolling-back-idle-release";
  const destination = "docs/rollbacks/20261120210000_issue_release_committed.md";
  const related = "docs/rollbacks/sections/related.md";
  const page = `# Related

See [the rollback](../../kubernetes.md#${anchor}).
Keep [the directory](./), [this page](.), and [the other page](./other.md).
`;

  const layout = splitGuide(
    guide(title, pointer(destination, anchor)),
    new Set([title]),
    new Map([[related, page]])
  );

  expect(layout.files.get(related)).toBe(
    `# Related

See [the rollback](../20261120210000_issue_release_committed.md#${anchor}).
Keep [the directory](./), [this page](.), and [the other page](./other.md).
`
  );
});

test("a section pointer is its destination when primary history would choose a migration page", () => {
  const title = "Rolling back idle release";
  const anchor = "rolling-back-idle-release";
  const destination = `docs/rollbacks/sections/${anchor}.md`;
  const input = guide(title, pointer(destination, anchor)).replace(
    "# Legion on Kubernetes\n\n",
    "# Legion on Kubernetes\n\n20261120210000_issue_release_committed\n\n"
  );

  const layout = splitGuide(input);

  expect(layout.guide).toBe(input);
  expect([...layout.files]).toEqual([]);
});

test("a page whose heading matches inline content is its destination", () => {
  const title = "Rolling back idle release";
  const anchor = "rolling-back-idle-release";
  const destination = "docs/rollbacks/sections/destination-from-page.md";
  const page = `# ${title}\n\nStop the daemon.\n`;

  const layout = normalizeRollbackLayout(
    guide(title, "Stop the daemon."),
    new Map([[destination, page]]),
    "source",
    false,
    false
  );

  expect([...layout.files]).toEqual([[destination, page]]);
  expect(layout.guide).toContain(pointer(destination, anchor));
});

test("a heading inside example code does not assign a rollback to that page", () => {
  const title = "Rolling back idle release";
  const anchor = "rolling-back-idle-release";
  const destination = "docs/rollbacks/sections/idle.md";
  const example = "docs/rollbacks/sections/example.md";
  const pages = new Map([
    [destination, `# ${title}\n\nStop the daemon.\n`],
    [example, `# Read the restart log\n\n\`\`\`sh\n# ${title}\nprintf 'example\\n'\n\`\`\`\n`],
  ]);

  const destinations = resolveCanonicalDestinations([
    { guide: guide(title, "Stop the daemon."), pages },
  ]);

  expect(destinations.get(anchor)).toBe(destination);
});
test("two pages that name one rollback heading are refused", () => {
  const title = "Rolling back a release named twice";
  const page = `# ${title}\n\nStop the daemon.\n`;

  expect(() =>
    normalizeRollbackLayout(
      guide(title, "Stop the daemon."),
      new Map([
        ["docs/rollbacks/sections/first.md", page],
        ["docs/rollbacks/sections/second.md", page],
      ]),
      "source",
      false,
      false
    )
  ).toThrow("two pages");
});

test("a section without a pointer or matching page uses one canonical section destination", () => {
  const title = "Rolling back a new standalone release";
  const anchor = "rolling-back-a-new-standalone-release";

  const layout = splitGuide(guide(title, "Stop the daemon."));

  expect([...layout.files.keys()]).toEqual([`docs/rollbacks/sections/${anchor}.md`]);
});

test("legacy split input normalizes at the carry boundary without retaining a legacy page", () => {
  const title = "Rolling back a legacy release";
  const anchor = "rolling-back-a-legacy-release";
  const legacy = `docs/kubernetes/rollback/${anchor}.md`;
  const canonical = `docs/rollbacks/sections/${anchor}.md`;
  const page = `# ${title}\n\nStop the daemon.\n`;
  const input = guide(
    title,
    `This section is a file of its own: [\`${legacy}\`](kubernetes/rollback/${anchor}.md).`
  );

  const layout = normalizeRollbackLayout(input, new Map([[legacy, page]]), "source", false, false);

  expect(layout.removed).toEqual(new Set([legacy]));
  expect([...layout.files]).toEqual([[canonical, page]]);
  expect(layout.guide).toContain(pointer(canonical, anchor));
  expect(layout.guide).not.toContain(legacy);
});

test("the former split can combine two procedures on one canonical section page", () => {
  const first = "Rolling back release one";
  const second = "Rolling back release two";
  const firstAnchor = "rolling-back-release-one";
  const secondAnchor = "rolling-back-release-two";
  const firstLegacy = `docs/kubernetes/rollback/${firstAnchor}.md`;
  const secondLegacy = `docs/kubernetes/rollback/${secondAnchor}.md`;
  const page = "docs/rollbacks/sections/shared.md";
  const legacy = (name: string, anchor: string) =>
    `This section is a file of its own: [\`${name}\`](kubernetes/rollback/${anchor}.md).`;
  const source = guide(
    first,
    `${legacy(firstLegacy, firstAnchor)}\n\n#### ${second}\n\n${legacy(secondLegacy, secondAnchor)}`
  );
  const target = guide(
    first,
    `${pointer(page, firstAnchor)}\n\n#### ${second}\n\n${pointer(page, secondAnchor)}`
  );
  const pages = new Map([
    [firstLegacy, `# ${first}\n\nRestore the original image.\n`],
    [secondLegacy, `# ${second}\n\nCheck that the store is ready.\n`],
  ]);
  const destinations = resolveCanonicalDestinations([
    { guide: source, pages, includeLegacy: true },
    { guide: target, pages: new Map() },
  ]);

  const layout = normalizeRollbackLayout(source, pages, "source", false, false, destinations);

  expect(layout.removed).toEqual(new Set([firstLegacy, secondLegacy]));
  expect([...layout.files]).toEqual([
    [
      page,
      `# ${first}\n\nRestore the original image.\n\n# ${second}\n\nCheck that the store is ready.\n`,
    ],
  ]);
});

test("a bold procedure title ends the refusal region", () => {
  const identifier =
    "The `20261111225552` is the identifier of `20261111225552_phase_entry.up.sql`.";
  const stray = "20990101000009_ninth is named here in passing.";
  const split = splitGuide(OLD, STUBS).guide;
  const guideWithBoldBoundary = split.replace(
    identifier,
    `${identifier}\n\n**Rolling back or recovering controller publication.**\n${stray}`
  );

  expect(guideWithBoldBoundary).not.toBe(split);
  expect(() => splitGuide(guideWithBoldBoundary, STUBS)).not.toThrow();
});

test("a bold title in an example does not end the refusal region", () => {
  const identifier =
    "The `20261111225552` is the identifier of `20261111225552_phase_entry.up.sql`.";
  const stray = "20990101000009_ninth is named here in passing.";
  const split = splitGuide(OLD, STUBS).guide;
  const example = split.replace(
    identifier,
    `${identifier}\n\n\`\`\`markdown\n**Rolling back or recovering controller publication.**\n\`\`\`\n\n${stray}`
  );

  expect(() => splitGuide(example, STUBS)).toThrow(stray);
});

test("a rollback section moves to a file named for its anchor, and its heading stays in the guide", () => {
  const layout = splitGuide(OLD, STUBS);
  const file = "docs/rollbacks/sections/rolling-back-the-release-that-records-each-step.md";
  expect(layout.files.get(file)).toBe(`# Rolling back the release that records each step

Run this, as [the e2e README](../../../scripts/e2e/README.md) says:

\`\`\`sql
-- [not a link](#idle-release)
delete from outbox where kind = 'step_record';
\`\`\`
`);
  expect(layout.guide).toContain(
    "#### Rolling back the release that records each step\n\n" +
      "This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-records-each-step.md`](rollbacks/sections/rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step).\n\n" +
      "### Pinning a release"
  );
  expect(layout.guide).not.toContain("delete from outbox");
});

test("a link to a moved section names its file, and a link out of a moved file names the guide", () => {
  const layout = splitGuide(OLD, STUBS);
  expect(
    layout.files.get("docs/rollbacks/sections/rolling-back-idle-release.md")
  ).toBe(`# Rolling back idle release

Re-pin the earlier image, then see [Idle release](../../kubernetes.md#idle-release).
The next release's own steps are in [Rolling back the release that records each step](rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step).
`);
  expect(layout.files.get("docs/rollbacks/20990101000002_second.md")).toContain(
    "[its section](sections/rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step)."
  );
});

test("a section the split keeps no heading for leaves nothing of itself in the guide", () => {
  const layout = splitGuide(OLD, new Set(["Rolling back idle release"]));
  expect(
    layout.files.has("docs/rollbacks/sections/rolling-back-the-release-that-records-each-step.md")
  ).toBe(true);
  expect(layout.guide).not.toContain("Rolling back the release that records each step\n");
  expect(layout.guide).toContain("#### Rolling back idle release\n");
});

test("each entry of the migration list, and each later way back, moves to its migration's file", () => {
  const layout = splitGuide(OLD, STUBS);
  expect(layout.files.get("docs/rollbacks/20990101000001_first.md")).toBe(
    "20990101000001_first adds a column and touches none of the six, so the block holds over it.\n\n" +
      "`20990101000001_first.up.sql`, of #5278's release, carries no way back.\n"
  );
  expect(layout.files.get("docs/rollbacks/20990101000002_second.md")).toBe(
    "20990101000002_second adds a table and touches none of the six.\n" +
      "So the block holds over it, and a rollback past it takes the steps of [its section](sections/rolling-back-the-release-that-records-each-step.md#rolling-back-the-release-that-records-each-step).\n\n" +
      "A rollback of a store that #4903's release migrated runs the way back in the header of `20990101000002_second.up.sql` first.\n"
  );
  expect(layout.guide).not.toMatch(/^2099/m);
  expect(layout.guide).not.toContain("The migrations recorded above this one are these.");
  expect(layout.guide).toContain(
    "The test runs no way back but the two blocks.\n" +
      "A later release whose rollback runs a way back before the two blocks says so in its migration's file in [`docs/rollbacks/`](rollbacks/README.md).\n\n"
  );
  expect(layout.guide).toContain(
    "Each migration recorded above the phase entry has its entry in a file of its own in [`docs/rollbacks/`](rollbacks/README.md), named for the migration.\n" +
      "The `20261111225552` is the identifier of"
  );
});

test("splitting a split guide changes nothing", () => {
  const once = splitGuide(OLD, STUBS);
  const twice = splitGuide(once.guide, STUBS);
  expect(twice.guide).toBe(once.guide);
  expect([...twice.files.keys()]).toEqual([]);
});

test("two rollback sections of one heading are refused, since both would be one file", () => {
  const twice = OLD.replace(
    "### Pinning a release",
    "#### Rolling back idle release\n\nA second section of that heading.\n\n### Pinning a release"
  );
  expect(() => splitGuide(twice, STUBS)).toThrow('two sections headed "Rolling back idle release"');
});

test("a rollback section of a moved section's heading is refused, since its file holds that section", () => {
  const again = splitGuide(OLD, STUBS).guide.replace(
    "### Pinning a release",
    "#### Rolling back idle release\n\nOne line.\n\n### Pinning a release"
  );
  expect(() => splitGuide(again, STUBS)).toThrow('two sections headed "Rolling back idle release"');
});

/** The pointer line the split leaves after "The test runs no way back but the two blocks.". */
const LEDGER_POINTER =
  "A later release whose rollback runs a way back before the two blocks says so in its migration's file in [`docs/rollbacks/`](rollbacks/README.md).";

/** A ways-back line of a migration no file has yet, written the old way. */
const LATE_LINE =
  "A rollback of a store that #9999's release migrated runs the way back in the header of `20990101000009_ninth.up.sql` first.";

// A ways-back line written into a split guide moves to its migration's file wherever it stands
// after "The test runs no way back but the two blocks.", and the pointer stays in the guide, once.
for (const [place, from, to] of [
  [
    "just below the sentence, above the pointer",
    `The test runs no way back but the two blocks.\n${LEDGER_POINTER}`,
    `The test runs no way back but the two blocks.\n${LATE_LINE}\n${LEDGER_POINTER}`,
  ],
  [
    "below the pointer",
    `The test runs no way back but the two blocks.\n${LEDGER_POINTER}`,
    `The test runs no way back but the two blocks.\n${LEDGER_POINTER}\n${LATE_LINE}`,
  ],
] as const) {
  test(`a ways-back line written ${place} moves to its migration's file and leaves the pointer`, () => {
    const split = splitGuide(OLD, STUBS).guide;
    expect(split).toContain(from);
    const layout = splitGuide(split.replace(from, to), STUBS);
    expect([...layout.files]).toEqual([
      ["docs/rollbacks/20990101000009_ninth.md", `${LATE_LINE}\n`],
    ]);
    expect(layout.guide).toBe(split);
  });
}

test("a list entry written into a split guide, after the pointer to the files, moves to its file", () => {
  const split = splitGuide(OLD, STUBS).guide;
  const entry = "20990101000009_ninth adds an index and touches none of the six.";
  const end = "The `20261111225552` is the identifier of";
  const layout = splitGuide(split.replace(end, `${entry}\n${end}`), STUBS);
  expect([...layout.files]).toEqual([["docs/rollbacks/20990101000009_ninth.md", `${entry}\n`]]);
  expect(layout.guide).toBe(split);
});

test("the carry layout drops only the superseded cutoff notice from an inline migration list", () => {
  const split = splitGuide(OLD, STUBS).guide;
  const entry = "20990101000009_ninth adds an index and touches none of the six.";
  const notice =
    "Each migration recorded after 20261202072600_task_copies has its entry in a file of its own, [`docs/rollbacks/<migration>.md`](rollbacks/README.md), and those files, in name order, are the rest of this list.";
  const end = "The `20261111225552` is the identifier of";
  const layout = splitGuide(split.replace(end, `${entry}\n${notice}\n\n${end}`), STUBS);
  expect(layout.files.get("docs/rollbacks/20990101000009_ninth.md")).toBe(`${entry}\n`);
  expect(layout.guide).toBe(split);
});

test("a migration entry linking an inline procedure keeps it with the first linked migration", () => {
  const listing = "The migrations recorded above this one are these.";
  const first = "20990101000007_seventh";
  const second = "20990101000008_eighth";
  const heading = "Rolling back a new release";
  const anchor = "rolling-back-a-new-release";
  const guide = OLD.replace(
    "### Pinning a release",
    `#### ${heading}\n\nStop the daemon.\n\n### Pinning a release`
  ).replace(
    listing,
    `${listing}\n${second} adds a column. [${heading}](#${anchor}).\n${first} adds a table. [${heading}](#${anchor}).`
  );
  const { files } = splitGuide(guide, STUBS);
  expect(files.get(`docs/rollbacks/${first}.md`)).toContain(`# ${heading}\n\nStop the daemon.`);
  expect(files.get(`docs/rollbacks/${second}.md`)).toContain(`](${first}.md#${anchor})`);
  expect(files.has(`docs/rollbacks/sections/${anchor}.md`)).toBe(false);
});

test("migrations in a shared guide entry each receive a rollback file", () => {
  const first = "20990101000004_first_shared";
  const second = "20990101000005_second_shared";
  const end = "The `20261111225552` is the identifier of";
  const guide = OLD.replace(end, `${first} and ${second}: reverse both first.\n${end}`);
  const { files } = splitGuide(guide, STUBS);
  expect(files.get(`docs/rollbacks/${second}.md`)).toContain(`${first}.md`);
  expect(files.get(`docs/rollbacks/${first}.md`)).toContain(`[${second}](${second}.md)`);
  expect(files.get(`docs/rollbacks/${first}.md`)).toContain("reverse both first.");
});

// A line of either form anywhere else in the section, which the split would otherwise leave in the
// guide unseen or move with the prose after it, is refused, naming it, and nothing of the guide
// moves: the ledger runs from "The test runs no way back but the two blocks." to the end of its
// paragraph, and the list from its pointer to "The `20261111225552` is the identifier of".
const OTHER_FORM =
  "On a store that #9999's release migrated, run the way back in the header of `20990101000009_ninth.up.sql` first.";
for (const [place, from, to, line] of [
  [
    "after the list's identifier line, amid the prose of its paragraph",
    "The `20261111225552` is the identifier of `20261111225552_phase_entry.up.sql`.",
    "The `20261111225552` is the identifier of `20261111225552_phase_entry.up.sql`.\n" +
      `${LATE_LINE}\nThe SQL was run on a scratch database.`,
    LATE_LINE,
  ],
  [
    "before the list's pointer, amid the prose of its paragraph",
    "To roll a release at contract 94 back to contract 87, stop the daemon.",
    "To roll a release at contract 94 back to contract 87, stop the daemon.\n" +
      "20990101000009_ninth adds an index and touches none of the six.",
    "20990101000009_ninth adds an index and touches none of the six.",
  ],
  [
    "before the ledger's sentence, in its paragraph",
    "The test runs no way back but the two blocks.",
    `${LATE_LINE}\nThe test runs no way back but the two blocks.`,
    LATE_LINE,
  ],
  [
    "as a paragraph of its own after the ledger's pointer",
    LEDGER_POINTER,
    `${LEDGER_POINTER}\n\n${LATE_LINE}`,
    LATE_LINE,
  ],
  [
    "in the other form, after the ledger's pointer",
    LEDGER_POINTER,
    `${LEDGER_POINTER}\n${OTHER_FORM}`,
    OTHER_FORM,
  ],
] as const) {
  test(`a line of the ledger's or the list's form written ${place} is refused, naming it`, () => {
    const split = splitGuide(OLD, STUBS).guide;
    expect(split).toContain(from);
    expect(() => splitGuide(split.replace(from, to), STUBS)).toThrow(line);
  });
}

/** The message `run` throws, or "" where it throws none. */
function thrown(run: () => unknown): string {
  try {
    run();
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
  return "";
}

// Every such line is named in the one refusal, with each way out, so an author who fixes them
// meets no second refusal for a line the first did not name.
test("every line of the ledger's or the list's form outside them is named in one refusal", () => {
  const split = splitGuide(OLD, STUBS).guide;
  const planted = split
    .replace(LEDGER_POINTER, `${LEDGER_POINTER}\n\n${LATE_LINE}`)
    .replace(
      "The `20261111225552` is the identifier of `20261111225552_phase_entry.up.sql`.",
      `$&\n${OTHER_FORM}`
    );
  const message = thrown(() => splitGuide(planted, STUBS));
  expect(message).toContain(LATE_LINE);
  expect(message).toContain(OTHER_FORM);
  expect(message).toContain("or, if it is not a ways-back line, reword its opening");
});

// A ways-back line that opens on a release, not on a migration, joins the file its table names.
test("a ways-back line the table names goes to the table's migration", () => {
  const line =
    "A rollback of a store that the release that counts each step's models migrated runs its way back, which deletes the row of 20990101000001, before every other way back here.";
  const layout = splitGuide(
    OLD.replace("The test runs no way back but the two blocks.\n", `$&${line}\n`),
    STUBS
  );
  expect(layout.files.get("docs/rollbacks/20261125171320_launch_model_totals.md")).toBe(
    `${line}\n`
  );
});

// A link of the text the guide keeps that names a moved section names that section's file, and a
// link inside a code span is left as it is.
test("a link of the kept guide to a moved section names the section's file", () => {
  const layout = splitGuide(
    OLD.replace(
      "An issue pod that no role is using is released.",
      "$&\nSee [the rollback](#rolling-back-idle-release), and `[a span](#rolling-back-idle-release)` stays."
    ),
    STUBS
  );
  expect(layout.guide).toContain(
    "See [the rollback](rollbacks/sections/rolling-back-idle-release.md#rolling-back-idle-release), and `[a span](#rolling-back-idle-release)` stays."
  );
});

test("legacy directory links normalize at the carry input boundary", () => {
  const legacyGuide = OLD.replace(
    "An issue pod that no role is using is released.",
    "$&\nSee [migrations](kubernetes/migrations/) and [procedures](kubernetes/rollback/)."
  );
  const layout = normalizeRollbackLayout(legacyGuide, new Map(), "source", false, false);
  expect(layout.guide).toContain(
    "See [migrations](rollbacks/README.md) and [procedures](rollbacks/README.md)."
  );
});

test("carry relinks an old migration page from a canonical page that stays in place", () => {
  const reference = "docs/rollbacks/sections/release-notes.md";
  const body =
    "# Release notes\n\n" +
    "See [the first migration](../../kubernetes/migrations/20990101000001_first.md).\n";
  const layout = normalizeRollbackLayout(OLD, new Map([[reference, body]]), "source", false, false);

  expect(layout.files.get(reference)).toBe(
    "# Release notes\n\nSee [the first migration](../20990101000001_first.md).\n"
  );
});
/** A scratch repository whose `base` commit holds `base` and whose branches `a` and `b` each hold
 * one layout over it; the exit code of `git merge-tree --write-tree a b` and what it names. */
async function mergeOf(base: Layout, a: Layout, b: Layout) {
  const directory = await mkdtemp(join(tmpdir(), "kubernetes-guide-entries-"));
  scratchDirectories.push(directory);
  git(directory, "init", "-q", "-b", "base");
  const commit = async (layout: Layout) => {
    git(directory, "rm", "-r", "-q", "--ignore-unmatch", "docs");
    await Bun.write(join(directory, GUIDE), layout.guide);
    for (const [path, text] of layout.files) await Bun.write(join(directory, path), text);
    git(directory, "add", "-A");
    git(directory, "commit", "-q", "--allow-empty", "-m", "layout");
  };
  await commit(base);
  for (const [branch, layout] of [
    ["a", a],
    ["b", b],
  ] as const) {
    git(directory, "checkout", "-q", "-b", branch, "base");
    await commit(layout);
  }
  return git(directory, "merge-tree", "--write-tree", "--name-only", "a", "b");
}

/** The old guide with a new rollback section after the last one and a new migration's entry at
 * the end of the list: what a release adds. */
function withRelease(name: string, heading: string) {
  return OLD.replace(
    "### Pinning a release",
    `#### ${heading}\n\nRun ${name}'s way back.\n\n### Pinning a release`
  ).replace(
    "The `20261111225552` is",
    `${name} adds a column and touches none of the six, so the block holds over it.\nThe \`20261111225552\` is`
  );
}

test(
  "two releases that each add a rollback section and a migration conflict in the old guide and merge clean split",
  async () => {
    const a = withRelease("20990101000003_third", "Rolling back the release that rates each plan");
    const b = withRelease(
      "20990101000004_fourth",
      "Rolling back the release that pauses a project"
    );
    const asWritten = (guide: string): Layout => ({ guide, files: new Map() });
    const old = await mergeOf(asWritten(OLD), asWritten(a), asWritten(b));
    expect(old.exitCode).toBe(1);
    expect(old.stdout).toContain(GUIDE);
    // Each side as the split gives it: the base's sections keep their headings, and a section a side
    // adds keeps none, as a section added after the split has none.
    const split = (guide: string) => splitGuide(guide, STUBS);
    const merged = await mergeOf(split(OLD), split(a), split(b));
    expect(merged.stderr).toBe("");
    expect(merged.exitCode).toBe(0);
  },
  GIT_DEADLINE
);
