/**
 * How the reads of the parts of comments and questions compare. The build before reads them from its seven tables and
 * this one from text_editions, so the two statements of a read have other columns. A shape names what both say.
 */
type Row = { key: string; said: Record<string, string>; from?: string };
type Shape = { before: Row; after: Row; anew?: string };
type Item = Record<string, string | null>;

const wordsBefore = (kind: string, item: string, part: string) =>
  `(select t.text from ${kind}_block_texts t where t.${kind}_id::text = ${item}::text and t.block_id = ${part} and t.text is not null
    order by t.revision desc limit 1)`;

const node = (kind: string): Shape => ({
  before: {
    key: "c1",
    said: {
      words: wordsBefore(kind, "c8", "c2"),
      made_at: "c4",
      changed_revision: "c5",
      changed_at: "c6",
      removed_at: "c7",
      item: "c8",
      maker: "c13",
      part_type: "c14",
    },
  },
  after: {
    key: "c1",
    said: {
      words: "c4",
      made_at: "c6",
      changed_revision: "c7",
      changed_at: "c8",
      removed_at: "c9",
      item: "c10",
      maker: "c16",
      part_type: "c17",
    },
  },
  anew: "c4 is null and c5 is not null",
});
const words: Shape = {
  before: { key: "1", said: { words: "c1" }, from: "c1 <> ''" },
  after: { key: "1", said: { words: "c3" }, from: "coalesce(c3, c4, '') <> ''" },
  anew: "c3 is null and c4 is not null",
};
/** A read at an edition that the item never had names the present edition, and its words are refused by both builds. */
const atEdition = (kind: string, edition: number): Shape => ({
  before: {
    key: "1",
    said: {
      present_edition: "c1",
      words: `case when c1 >= ${edition} then c2 end`,
      removed_edition: `case when not exists (select from ${kind}_blocks b where b.node_id = :node and b.position is not null) then c3 end`,
    },
  },
  after: {
    key: "1",
    said: {
      present_edition: "c1",
      words: `case when c1 >= ${edition} then c3 end`,
      removed_edition: "c5",
    },
  },
  anew: "c3 is null and c4 is not null",
});
const answered = (kind: string): Shape => ({
  before: {
    key: "c1",
    said: {
      node: "c2",
      part: "c3",
      words: wordsBefore(kind, "c6", "c3"),
      removed: "c5",
      item: "c6",
    },
  },
  after: { key: "c1", said: { node: "c2", part: "c3", words: "c5", removed: "c7", item: "c8" } },
  anew: "c5 is null and c6 is not null",
});

const shapes: Record<string, Shape> = {
  "the parts of a comment": {
    before: {
      key: "1",
      said: {
        revision: "c2",
        words_sum: "c4",
        parts: "coalesce(c5, '{}')",
        part_types: "coalesce(c6, '{}')",
        changed_revisions: "coalesce(c9, '{}')",
        changed_at: "coalesce(c10, '{}')",
      },
      from: "c2 is not null",
    },
    after: {
      key: "1",
      said: {
        revision: "c2",
        words_sum: "c4",
        parts: "c5",
        part_types: "c6",
        changed_revisions: "c9",
        changed_at: "c10",
      },
      from: "c2 is not null",
    },
  },
  "the parts of questions that replies answer": answered("ask"),
  "the parts of comments that replies answer": answered("comment"),
  "a part of a comment": node("comment"),
  "a part of a comment (2)": words,
  "a part of a comment at its first edition": atEdition("comment", 1),
  "a part of a comment at its second edition": atEdition("comment", 2),
  "a removed part of a comment": node("comment"),
  "a removed part of a comment (2)": atEdition("comment", 1),
  "a removed part of a comment (3)": node("comment"),
  "a part of a question": node("ask"),
  "a part of a question (2)": words,
  "a part of a question at its first edition": atEdition("ask", 1),
};

export const isPartRead = (read: string) => read in shapes;

const row = (side: string, shape: Row, item: Item) => {
  const said = Object.entries(shape.said).map(([name, value]) => `(${value})::text as ${name}`);
  return `select ${shape.key} as key, ${said.join(", ")} from ${side}_raw${shape.from ? ` where ${shape.from}` : ""}`.replaceAll(
    ":node",
    `'${(item.node ?? "").replaceAll("'", "''")}'`
  );
};

/** The select that counts what differs between before_raw and after_raw, each with its columns named c1, c2 and so on. */
export const comparedParts = (read: string, item: Item, before: string, after: string) => {
  const shape = shapes[read] as Shape;
  const anew = shape.anew ? `(${shape.anew})` : "false";
  const names = Object.keys(shape.before.said);
  const differs = names.map(
    (name) =>
      `'${name}', count(*) filter (where before.${name} is distinct from after.${name}${name === "words" ? " and not after.anew" : ""})`
  );
  return `with before_raw as materialized (${before}), after_raw as materialized (${after}),
  before as (${row("before", shape.before, item)}),
  after as (${row("after", shape.after, item).replace(" as key,", ` as key, ${anew} as anew,`)})
  select json_build_object('before', (select count(*) from before), 'after', (select count(*) from after),
    'gone', (select count(*) from before where not exists (select from after where after.key::text = before.key::text)),
    'come', (select count(*) from after where not exists (select from before where before.key::text = after.key::text)),
    'anew', (select count(*) from after where anew),
    'differs', (select json_build_object(${differs.join(", ")}) from before join after on after.key::text = before.key::text));`;
};
