import { expect, test } from "bun:test";
import {
  type BlockContentVersions,
  type BlockSchema,
  creatable,
  validateBlockSchema,
} from "../src/block-schema.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

const version = serverBlockSchema.version;

/** The server's schema with `entries` as the content_versions of the typed block `name`. */
function onType(name: string, entries: unknown): BlockSchema {
  expect(serverBlockSchema.types.some((type) => type.name === name)).toBe(true);
  return {
    ...serverBlockSchema,
    types: serverBlockSchema.types.map((type) =>
      type.name === name ? { ...type, content_versions: entries as never } : type
    ),
  };
}

/** The server's schema with `entries` as the content_versions of the node `name`. */
function onNode(name: string, entries: unknown): BlockSchema {
  expect(serverBlockSchema.nodes?.some((node) => node.name === name)).toBe(true);
  return {
    ...serverBlockSchema,
    nodes: serverBlockSchema.nodes?.map((node) =>
      node.name === name ? { ...node, content_versions: entries as never } : node
    ),
  };
}

test("an entry without creatable_since is refused, naming it", () => {
  expect(() =>
    validateBlockSchema(onType("requirement", { "block+": { since: version } }))
  ).toThrow(
    'typed block "requirement" content_versions "block+": creatable_since is required; null means creation is off'
  );
  expect(() => validateBlockSchema(onNode("list_item", { "block+": { since: version } }))).toThrow(
    'node "list_item" content_versions "block+": creatable_since is required; null means creation is off'
  );
});

test("an entry whose creatable_since is null passes and keeps its null", () => {
  const schema = onType("requirement", { "block+": { since: version, creatable_since: null } });
  validateBlockSchema(schema);
  const entry = schema.types.find((type) => type.name === "requirement")?.content_versions?.[
    "block+"
  ];
  expect(entry).toEqual({ since: version, creatable_since: null });
  validateBlockSchema(onNode("list_item", { "block+": { since: version, creatable_since: null } }));
});

test("an entry ignores a member a later release adds", () => {
  validateBlockSchema(
    onType("reading", {
      "block+": { since: version, creatable_since: null, kept_when_read: false },
    })
  );
});

test("an entry's since is a whole schema version from 1 to the schema's own", () => {
  for (const since of [0, version + 1, 1.5, "1", null]) {
    expect(() =>
      validateBlockSchema(onType("check", { "block+": { since, creatable_since: null } }))
    ).toThrow(
      `typed block "check" content_versions "block+": since must be a whole schema version from 1 to ${version}`
    );
  }
  expect(() =>
    validateBlockSchema(onType("check", { "block+": { creatable_since: null } }))
  ).toThrow(`since must be a whole schema version from 1 to ${version}`);
  validateBlockSchema(onType("check", { "block+": { since: 1, creatable_since: null } }));
});

test("an entry's creatable_since is null or a whole schema version from its since on", () => {
  const since = version - 1;
  for (const creatableSince of [since - 1, 0, since + 0.5, `${since}`, undefined]) {
    expect(() =>
      validateBlockSchema(
        onType("plan_task", { "block+": { since, creatable_since: creatableSince } })
      )
    ).toThrow(
      `typed block "plan_task" content_versions "block+": creatable_since must be null or a whole schema version from ${since} on`
    );
  }
  for (const creatableSince of [since, since + 1, version + 5]) {
    validateBlockSchema(
      onType("plan_task", { "block+": { since, creatable_since: creatableSince } })
    );
  }
});

test("an entry is keyed by a content rule", () => {
  expect(() =>
    validateBlockSchema(
      onType("requirement", { "block*": { since: version, creatable_since: null } })
    )
  ).toThrow('typed block "requirement" content_versions key "block*" is no content rule');
  for (const rule of ["paragraph+", "block+", "paragraph+ bullet_list?"]) {
    validateBlockSchema(
      onType("requirement", { [rule]: { since: version, creatable_since: null } })
    );
  }
});

test("a mark carrying an entry is refused", () => {
  const schema: BlockSchema = {
    ...serverBlockSchema,
    marks: serverBlockSchema.marks?.map((mark) =>
      mark.name === "strong"
        ? ({
            ...mark,
            content_versions: { "block+": { since: version, creatable_since: null } },
          } as typeof mark)
        : mark
    ),
  };
  expect(serverBlockSchema.marks?.some((mark) => mark.name === "strong")).toBe(true);
  expect(() => validateBlockSchema(schema)).toThrow(
    'mark "strong" carries content_versions, which no mark may'
  );
});

test("of the nodes, list_item alone may carry an entry", () => {
  const entries = { "block+": { since: version, creatable_since: null } };
  expect(() => validateBlockSchema(onNode("paragraph", entries))).toThrow(
    'node "paragraph" carries content_versions, which no node but list_item may'
  );
  validateBlockSchema(onNode("list_item", entries));
});

test("a content version is not an element's numbers, which read an absent creatable_since as 1", () => {
  const entry: BlockContentVersions = { since: version, creatable_since: null };
  // @ts-expect-error creatable_since is number | null here, and creatable reads null as 1.
  expect(creatable(version, entry)).toBe(true);
});
