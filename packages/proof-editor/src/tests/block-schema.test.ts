import { test } from './harness.js';
import { DISPATCH_BLOCK_POINTER_VALUES } from '@legion/contracts';
import { Schema } from '@milkdown/kit/prose/model';
import { EditorState } from '@milkdown/kit/prose/state';

import { minutesValueProblem, typedBlockSpec, validateBlockSchema, type BlockSchema, type BlockTypeSchema } from '../block-schema.js';
import { createHeadlessProof } from '../lib-headless.js';
import { createTypedBlockCommands } from '../typed-block-commands.js';

function assert(condition: boolean, message: string): asserts condition {
  if (!condition) throw new Error(message);
}

const blockSchema = {
  version: 1,
  types: [
    {
      name: 'callout',
      content: 'paragraph+',
      render: 'host',
      attributes: {
        kind: { kind: 'enum', choices: ['note', 'warning'], default: 'note' },
        title: { kind: 'string', default: '' },
      },
    },
    {
      name: 'transcript',
      content: 'block+',
      render: 'host',
      attributes: {},
    },
    {
      name: 'ask',
      content: 'paragraph+ bullet_list?',
      render: 'host',
      attributes: {},
    },
  ],
} as const;

console.log('\n=== Block schema ===');

await test('headless Proof registers a typed block and round-trips its remark-directive form', async () => {
  let id = 0;
  const proof = await createHeadlessProof({ blockId: () => `b-${++id}`, blockSchema });
  const markdown = ':::callout{#callout-1 kind="warning" title="Read this"}\nBody text.\n:::\n';
  const doc = proof.parseMarkdown(markdown);
  const callout = doc.child(0);
  assert(callout.type.name === 'callout', `parsed node type = ${callout.type.name}`);
  assert(callout.attrs.blockId === 'callout-1', `callout id = ${callout.attrs.blockId}`);
  assert(callout.attrs.kind === 'warning', `callout kind = ${callout.attrs.kind}`);
  assert(callout.attrs.title === 'Read this', `callout title = ${callout.attrs.title}`);
  assert(proof.serializeMarkdown(doc) === markdown, 'typed block markdown did not round-trip');
});

await test('a host drawing of a headless typed block keeps the block\'s copy attributes', async () => {
  const proof = await createHeadlessProof({
    blockId: () => 'callout-id',
    blockSchema,
    renderBlock: () => ['section', {}, ['header', {}, 'H'], ['div', { 'data-proof-block-content': '' }, 0]] as never,
  });
  const node = proof.parseMarkdown(':::callout{kind="warning" title="Risk"}\nCareful.\n:::').child(0);
  assert(node.type.name === 'callout', `parsed node type = ${node.type.name}`);
  assert(node.attrs.blockId === 'callout-id', `callout id = ${node.attrs.blockId}`);
  const drawn = JSON.stringify(proof.schema.nodes.callout.spec.toDOM!(node));
  const expected = JSON.stringify([
    'section',
    {
      'data-proof-block-attr-kind': 'warning',
      'data-proof-block-attr-title': 'Risk',
      'data-block-id': node.attrs.blockId,
    },
    ['header', {}, 'H'],
    ['div', { 'data-proof-block-content': '' }, 0],
  ]);
  assert(drawn === expected, `host-drawn toDOM = ${drawn}`);
});

const serverOwnedSchema = {
  version: 1,
  types: [
    {
      name: 'ask',
      content: 'paragraph+',
      render: 'host',
      attributes: {
        state: { kind: 'enum', choices: ['open', 'answered', 'resolved'], default: 'open', server: true },
        answered_by: { kind: 'actor', server: true },
        answered_at: { kind: 'timestamp', server: true },
        selected: { kind: 'string[]', server: true },
        answer: { kind: 'string', server: true },
      },
    },
  ],
} as const;

await test('headless Proof preserves explicitly supplied server-owned attributes', async () => {
  const proof = await createHeadlessProof({ blockSchema: serverOwnedSchema });
  const markdown = [
    ':::ask{#ask-1 state="answered" answered_by="actor-1" answered_at="2026-09-12T13:00:00Z" selected="[]" answer="Ship it"}',
    'Which option?',
    ':::',
    '',
  ].join('\n');
  const doc = proof.parseMarkdown(markdown);
  const ask = doc.child(0);
  assert(ask.attrs.state === 'answered', `ask state = ${ask.attrs.state}`);
  assert(ask.attrs.answered_by === 'actor-1', `answered_by = ${ask.attrs.answered_by}`);
  assert(ask.attrs.answered_at === '2026-09-12T13:00:00Z', `answered_at = ${ask.attrs.answered_at}`);
  assert(JSON.stringify(ask.attrs.selected) === '[]', `selected = ${JSON.stringify(ask.attrs.selected)}`);
  assert(ask.attrs.answer === 'Ship it', `answer = ${ask.attrs.answer}`);
  assert(proof.serializeMarkdown(doc) === markdown, 'server-owned attributes did not round-trip');
});

await test('headless Proof round-trips non-empty server-owned string arrays', async () => {
  const proof = await createHeadlessProof({ blockSchema: serverOwnedSchema });
  const paragraph = proof.schema.nodes.paragraph.create(null, proof.schema.text('Which option?'));
  const ask = proof.schema.nodes.ask.create({
    blockId: 'ask-1',
    state: 'answered',
    answered_by: 'actor-1',
    answered_at: '2026-09-12T13:00:00Z',
    selected: ['Ship'],
    answer: 'Ship it',
  }, paragraph);
  const markdown = proof.serializeMarkdown(proof.schema.nodes.doc.create(null, ask));
  const parsed = proof.parseMarkdown(markdown).child(0);
  assert(JSON.stringify(parsed.attrs.selected) === '["Ship"]', `selected = ${JSON.stringify(parsed.attrs.selected)}`);
  assert(proof.serializeMarkdown(proof.parseMarkdown(markdown)) === markdown, 'server string array did not round-trip');
});

await test('headless Proof omits unset server-owned attributes that have no schema default', async () => {
  const proof = await createHeadlessProof({ blockSchema: serverOwnedSchema });
  const markdown = [
    ':::ask{#ask-1 state="open"}',
    'Which option?',
    ':::',
    '',
  ].join('\n');
  const ask = proof.parseMarkdown(markdown).child(0);
  assert(ask.attrs.answered_by === undefined, `answered_by = ${ask.attrs.answered_by}`);
  assert(ask.attrs.answered_at === undefined, `answered_at = ${ask.attrs.answered_at}`);
  assert(ask.attrs.selected === undefined, `selected = ${JSON.stringify(ask.attrs.selected)}`);
  assert(ask.attrs.answer === undefined, `answer = ${ask.attrs.answer}`);
  assert(proof.serializeMarkdown(proof.parseMarkdown(markdown)) === markdown, 'unset server attrs did not round-trip');
});
await test('headless Proof round-trips a typed block with arbitrary block children', async () => {
  let id = 0;
  const proof = await createHeadlessProof({ blockId: () => `b-${++id}`, blockSchema });
  const markdown = [
    ':::transcript{#transcript-1}',
    'Opening paragraph.',
    '',
    '* First point',
    '* Second point',
    '',
    '```ts',
    'const answer = 42;',
    '```',
    '',
    '> Quoted context.',
    ':::',
    '',
  ].join('\n');
  const doc = proof.parseMarkdown(markdown);
  const transcript = doc.child(0);
  assert(transcript.type.name === 'transcript', `parsed node type = ${transcript.type.name}`);
  const serialized = proof.serializeMarkdown(doc);
  assert(serialized === markdown, `block+ typed block markdown did not round-trip: ${JSON.stringify(serialized)}`);
});

await test('headless Proof accepts a paragraph sequence followed by an optional bullet list', async () => {
  let id = 0;
  const proof = await createHeadlessProof({ blockId: () => `b-${++id}`, blockSchema });
  const markdown = [
    ':::ask{#ask-1}',
    'Which option?',
    '',
    '* First option',
    '* Second option',
    ':::',
    '',
  ].join('\n');
  const doc = proof.parseMarkdown(markdown);
  const ask = doc.child(0);
  assert(ask.type.name === 'ask', `parsed node type = ${ask.type.name}`);
  const serialized = proof.serializeMarkdown(doc);
  assert(serialized === markdown, `paragraph+ bullet_list? typed block markdown did not round-trip: ${JSON.stringify(serialized)}`);
});

await test('headless Proof round-trips directive-like content in fenced code blocks', async () => {
  const proof = await createHeadlessProof({ blockSchema });
  for (const markdown of [
    '```md\n::: {.callout}\n```\n',
    '```md\n:::callout{#callout-1 kind="warning" title="Read this"}\n```\n',
  ]) {
    assert(
      proof.serializeMarkdown(proof.parseMarkdown(markdown)) === markdown,
      `fenced directive-like code did not round-trip: ${JSON.stringify(markdown)}`,
    );
  }
});
await test('headless Proof accepts directive-like content in indented code blocks', async () => {
  const proof = await createHeadlessProof({ blockSchema });
  const doc = proof.parseMarkdown('    ::: {.callout}\n');
  assert(doc.child(0).type.name === 'code_block', `parsed node type = ${doc.child(0).type.name}`);
});
await test('headless Proof rejects Pandoc fenced div syntax outside code blocks', async () => {
  const proof = await createHeadlessProof({ blockSchema });
  let thrown: unknown;
  try {
    proof.parseMarkdown('::: {.callout}\nBody text.\n:::\n');
  } catch (error) {
    thrown = error;
  }
  assert(thrown instanceof Error, 'Pandoc fenced div syntax did not fail');
  assert(
    thrown instanceof Error
      && thrown.message === 'line 1: typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported',
    `Pandoc fenced div error = ${(thrown as Error).message}`,
  );
});
await test('headless Proof reads directive-shaped prose inside a line back as literal text', async () => {
  const proof = await createHeadlessProof({ blockSchema });
  const cases = [
    ['held since 16:25Z\n', 'held since 16:25Z'],
    ['see :note[value] here\n', 'see :note[value] here'],
    [':note[value] opens the line\n', ':note[value] opens the line'],
    ['ratio a:b, lines :176-177\n', 'ratio a:b, lines :176-177'],
  ] as const;
  for (const [markdown, text] of cases) {
    const doc = proof.parseMarkdown(markdown);
    assert(doc.childCount === 1, `${JSON.stringify(markdown)} parsed to ${doc.childCount} blocks`);
    assert(doc.child(0).type.name === 'paragraph', `${JSON.stringify(markdown)} parsed to ${doc.child(0).type.name}`);
    assert(doc.textContent === text, `${JSON.stringify(markdown)} text = ${JSON.stringify(doc.textContent)}`);
  }
  const strong = proof.parseMarkdown('held since **16:25Z**\n').child(0).child(1);
  assert(strong.text === '16:25Z', `strong text = ${JSON.stringify(strong.text)}`);
  assert(strong.marks.some((mark) => mark.type.name === 'strong'), 'inline marks survive around the colon');
});
await test('headless Proof rejects line-start leaf and text directives the way the document service does', async () => {
  const proof = await createHeadlessProof({ blockSchema });
  const cases = [
    ['::note{value}\n', 'line 1: leaf directives (::name) are not supported'],
    ['text\n::note\nmore\n', 'line 2: leaf directives (::name) are not supported'],
    [':callout{#block-1}\n', 'line 1: text directives (:name{...}) are not supported'],
    ['- ::note\n', 'line 1: leaf directives (::name) are not supported'],
  ] as const;
  for (const [markdown, message] of cases) {
    let thrown: unknown;
    try {
      proof.parseMarkdown(markdown);
    } catch (error) {
      thrown = error;
    }
    assert(thrown instanceof Error, `unsupported directive ${JSON.stringify(markdown)} did not fail`);
    assert(
      thrown instanceof Error && thrown.message === message,
      `unsupported directive ${JSON.stringify(markdown)} error = ${(thrown as Error).message}`,
    );
  }
});

await test('headless Proof rejects a content rule naming an unknown node type', async () => {
  let thrown: unknown;
  try {
    await createHeadlessProof({
      // A content rule off the wire is not one of the three the shape declares, which is what
      // this case is: the editor is held to refusing it when the schema is built.
      blockSchema: {
        version: 1,
        types: [{
          name: 'invalid',
          content: 'unknown_block+',
          render: 'host',
          attributes: {},
        }],
      } as unknown as BlockSchema,
    });
  } catch (error) {
    thrown = error;
  }
  assert(thrown instanceof Error, 'unknown content rule did not fail schema creation');
  assert(
    thrown instanceof Error && thrown.message.includes("No node type or group 'unknown_block'"),
    `unknown content rule error = ${(thrown as Error).message}`,
  );
});

const decision: BlockTypeSchema = {
  name: 'ask',
  content: 'paragraph+',
  render: 'host',
  attributes: {
    urgency: { kind: 'enum', choices: ['low', 'med', 'high'], default: 'med' },
    multiple: { kind: 'bool', default: false },
    state: { kind: 'enum', choices: ['open', 'answered'], default: 'open', server: true },
    selected: { kind: 'string[]', default: [], server: true },
  },
};

function typedSchema(type: BlockTypeSchema, renderBlock?: Parameters<typeof typedBlockSpec>[1]) {
  return new Schema({
    nodes: {
      doc: { content: 'block+' },
      paragraph: { content: 'text*', group: 'block', toDOM: () => ['p', 0] },
      text: {},
      [type.name]: typedBlockSpec(type, renderBlock),
    },
  });
}

function outerAttrs(spec: unknown): Record<string, unknown> {
  assert(Array.isArray(spec) && typeof spec[1] === 'object', `toDOM = ${JSON.stringify(spec)}`);
  return (spec as [string, Record<string, unknown>])[1];
}

function section(attrs: Record<string, string>) {
  return { getAttribute: (name: string) => attrs[name] ?? null } as unknown as HTMLElement;
}

await test('a typed block carries its client-owned attributes through HTML, and never its server-owned ones', async () => {
  const host = (node: { type: { name: string } }) => ['section', { 'data-proof-block-type': node.type.name, class: 'host' }, ['header', {}, 'chrome'], ['div', {}, 0]] as never;
  for (const renderBlock of [undefined, host]) {
    const schema = typedSchema(decision, renderBlock);
    const node = schema.nodes.ask.create(
      { urgency: 'high', multiple: true, state: 'answered', selected: ['A'], blockId: 'decision' },
      schema.nodes.paragraph.create(null, schema.text('Which one?')),
    );
    const attrs = outerAttrs(schema.nodes.ask.spec.toDOM!(node));
    const label = renderBlock ? 'host renderer' : 'default renderer';
    assert(attrs['data-proof-block-attr-urgency'] === 'high', `${label}: urgency DOM attr = ${JSON.stringify(attrs)}`);
    assert(attrs['data-proof-block-attr-multiple'] === 'true', `${label}: multiple DOM attr = ${JSON.stringify(attrs)}`);
    assert(!('data-proof-block-attr-state' in attrs) && !('data-proof-block-attr-selected' in attrs), `${label}: server-owned attrs reached the DOM: ${JSON.stringify(attrs)}`);
    assert(attrs['data-block-id'] === 'decision', `${label}: block id DOM attr = ${JSON.stringify(attrs)}`);
  }

  const rule = typedSchema(decision).nodes.ask.spec.parseDOM![0] as { getAttrs: (dom: HTMLElement) => Record<string, unknown> | false | null };
  const parsed = rule.getAttrs(section({
    'data-proof-block-attr-urgency': 'high',
    'data-proof-block-attr-multiple': 'true',
    'data-proof-block-attr-state': 'answered',
    'data-proof-block-attr-selected': '["A"]',
  }));
  assert(parsed !== false && parsed !== null, 'the typed block rule did not match its own section');
  assert(parsed!.urgency === 'high' && parsed!.multiple === true, `parsed client attrs = ${JSON.stringify(parsed)}`);
  assert(!('state' in parsed!) && !('selected' in parsed!), `parsed server-owned attrs from HTML: ${JSON.stringify(parsed)}`);
  const bare = rule.getAttrs(section({}));
  assert(bare !== false && bare !== null && !('urgency' in bare), `a section with no attrs parsed as ${JSON.stringify(bare)}`);
  assert(rule.getAttrs(section({ 'data-proof-block-attr-urgency': 'urgent' })) === false, 'a value the schema refuses was parsed as the typed block');
});

await test('a pasted rendered typed block reads its content hole, not its header', async () => {
  const header = { textContent: 'ask urgency med multiple false' } as unknown as HTMLElement;
  const content = { textContent: 'Which one?' } as unknown as HTMLElement;
  const rendered = {
    children: [header, content],
    querySelector: (selector: string) => selector === '[data-proof-block-content]' ? content : null,
  } as unknown as HTMLElement;
  const legacy = {
    querySelector: () => null,
  } as unknown as HTMLElement;
  const rule = typedSchema(decision).nodes.ask.spec.parseDOM![0] as {
    contentElement?: (dom: HTMLElement) => HTMLElement;
  };
  assert(typeof rule.contentElement === 'function', 'the typed block parse rule has no contentElement');
  assert(rule.contentElement!(rendered) === content, 'the pasted typed block read its header as content');
  assert(rule.contentElement!(legacy) === legacy, 'a typed block without a content hole did not read its section');
});

const pointerSchema = {
  version: 1,
  types: [
    { name: 'requirement', content: 'paragraph+', render: 'host', attributes: {} },
    {
      name: 'claim',
      content: 'paragraph+',
      render: 'host',
      attributes: { serves: { kind: 'block[]', targets: ['requirement'] } },
    },
    blockSchema.types[0],
  ],
} as const;

/** A plan task whose `needs` and `parent` are `block[]` attributes, as Dispatch's manifest declares them. */
const planTaskSchema = {
  version: 1,
  types: [
    {
      name: 'plan_task',
      content: 'paragraph+',
      render: 'host',
      attributes: { needs: { kind: 'block[]', targets: ['plan_task'] }, parent: { kind: 'block[]' } },
    },
  ],
} as const;

function thrownBy(run: () => unknown): Error | undefined {
  try {
    run();
  } catch (error) {
    return error as Error;
  }
  return undefined;
}

await test('a block pointer attribute reads and writes exactly the values the shared table accepts', async () => {
  const tasks = await createHeadlessProof({ blockSchema: planTaskSchema });
  for (const { value, ok, why, problem, items, attribute } of DISPATCH_BLOCK_POINTER_VALUES) {
    // A row that names an attribute tests that attribute's own rule, on a plan task; every other
    // row holds for any block[] attribute, tested on a claim's serves. A row's items are the item
    // kinds its attribute declares, as the Go reader takes them.
    const name = attribute ?? 'serves';
    const proof = attribute === undefined
      ? await createHeadlessProof({ blockSchema: {
        ...pointerSchema,
        types: pointerSchema.types.map((type) => type.name === 'claim' ? {
          ...type, attributes: { serves: { kind: 'block[]' as const, targets: ['requirement'], items } },
        } : type),
      } })
      : tasks;
    const markdown = attribute === undefined ? `:::claim{#c1 serves="${value}"}\nBody.\n:::\n` : `:::plan_task{#t2 ${name}="${value}"}\nBody.\n:::\n`;
    if (ok) {
      const block = proof.parseMarkdown(markdown).child(0);
      const want = value === '' ? [] : value.split(' ');
      assert(JSON.stringify(block.attrs[name]) === JSON.stringify(want), `${why}: ${name} = ${JSON.stringify(block.attrs[name])}`);
      // The editor writes an empty attribute as its bare name, which the server reads as `=""`
      // (pmdoc directive.go); every other value is written back exactly as it was read.
      const expected = value === '' ? markdown.replace(`${name}=""`, name) : markdown;
      const written = proof.serializeMarkdown(proof.parseMarkdown(markdown));
      assert(written === expected, `${why}: wrote ${JSON.stringify(written)}, want ${JSON.stringify(expected)}`);
      assert(proof.serializeMarkdown(proof.parseMarkdown(written)) === written, `${why}: ${JSON.stringify(written)} did not read back`);
    } else {
      const error = thrownBy(() => proof.parseMarkdown(markdown));
      assert(error !== undefined, `${why}: ${JSON.stringify(value)} was accepted`);
      assert(error!.message.includes(`"${name}"`), `${why}: refusal = ${error!.message}`);
      assert(problem === undefined || error!.message.includes(problem), `${why}: refusal = ${error!.message}, want it to say ${problem}`);
    }
  }
});

// A plan task's size is a duration in minutes (R18 of the issue tree's spec), whose rule
// minutesValueProblem holds in pmdoc's wording: a whole number of hours, a whole number of
// minutes, or both with the hours first, up to 10,000 minutes, kept as its author wrote it. `1h90m`
// is both numbers with the hours first, which R18 admits. Its skills and docs are `string[]`
// attributes, written as JSON arrays of strings.
await test('a parent names one conversation item or block, a size is minutes, and a needs names no conversation', async () => {
  const comment = 'dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111';
  const parent = { kind: 'block[]', items: ['ask', 'comment', 'message'] } as const;
  const schema = { version: 7, types: [
    { name: 'criterion', content: 'paragraph+', render: 'host', attributes: { parent } },
    { name: 'plan_task', content: 'paragraph+', render: 'host', attributes: {
      needs: { kind: 'block[]', targets: ['plan_task'], items: ['issue'] },
      size: { kind: 'minutes' },
      skills: { kind: 'string[]' },
      docs: { kind: 'string[]' },
      parent,
    } },
  ] } as const;
  const proof = await createHeadlessProof({ blockSchema: schema });
  const sized = (size: string) => `:::plan_task{#t1 size="${size}"}\nDo it.\n:::\n`;
  for (const markdown of [
    `:::criterion{#k1 parent="${comment}"}\nI want it.\n:::\n`,
    `:::criterion{#k1 parent="${comment}#b-b1"}\nI want it.\n:::\n`,
    `:::plan_task{#t1 needs="dispatch://CORE-2" size="45m"}\nDo it.\n:::\n`,
    `:::plan_task{#t1 size="1h30m" skills="[&#x22;writing-plans&#x22;,&#x22;dispatch&#x22;]" docs="[&#x22;docs/testing.md&#x22;]"}\nDo it.\n:::\n`,
    ...['1m', '2h', '1h90m', '10000m', '166h40m'].map(sized),
  ]) {
    assert(proof.serializeMarkdown(proof.parseMarkdown(markdown)) === markdown, `${JSON.stringify(markdown)} did not round-trip`);
  }
  const shape = 'is not a duration: a whole number of hours, a whole number of minutes, or both with the hours first';
  const past = 'is more than 10000 minutes';
  const refusals: ReadonlyArray<readonly [string, string]> = [
    [`:::criterion{#k1 parent="${comment} ${comment}#b-b1"}\nI want it.\n:::\n`, 'a block has one parent'],
    [`:::criterion{#k1 parent="${comment}@v2"}\nI want it.\n:::\n`, 'is not a comment as Dispatch writes one'],
    [`:::plan_task{#t1 needs="${comment}#b-b1"}\nDo it.\n:::\n`, 'is a block of a comment'],
    ...([['10001m', past], ['166h41m', past], ['100000m', past], ['99999999999999999999h', past],
      ['0m', shape], ['1h0m', shape], ['-5m', shape], ['-1h', shape], ['2d', shape], ['1.5h', shape],
      ['90', shape], ['30m1h', shape], ['045m', shape]] as const).map(([size, why]) => [sized(size), why] as const),
  ];
  for (const [markdown, reason] of refusals) {
    const error = thrownBy(() => proof.parseMarkdown(markdown));
    assert(error?.message.includes(reason) === true, `${JSON.stringify(markdown)}: refusal = ${error?.message}, want ${reason}`);
  }
  assert(minutesValueProblem('') !== undefined, 'the empty string was taken as a duration');
  let state = EditorState.create({ schema: proof.schema, doc: proof.parseMarkdown(':::criterion{#k1}\nI want it.\n:::\n\n:::plan_task{#t1}\nDo it.\n:::\n') });
  const commands = createTypedBlockCommands({ blockSchema: schema, getState: () => state, dispatch: (tr) => { state = state.apply(tr); } });
  assert(commands.setBlockAttributes('k1', { parent: [comment] }), 'the command refused one parent');
  assert(thrownBy(() => commands.setBlockAttributes('k1', { parent: [comment, `${comment}#b-b1`] }))?.message.includes('a block has one parent') === true, 'the command took two parents');
  assert(commands.setBlockAttributes('t1', { size: '1h30m' }), 'the command refused a size of 1h30m');
  assert(thrownBy(() => commands.setBlockAttributes('t1', { size: '1.5' }))?.message.includes(shape) === true, 'the command took a size in days');
  assert(thrownBy(() => commands.setBlockAttributes('t1', { size: '10001m' }))?.message.includes(past) === true, 'the command took a size past 10,000 minutes');
  assert(commands.setBlockAttributes('t1', { skills: ['writing-plans'], docs: ['docs/testing.md'] }), 'the command refused skills and docs');
  assert(thrownBy(() => commands.setBlockAttributes('t1', { needs: [comment] }))?.message.includes('"needs"') === true, 'the command let a needs name a comment');
  for (const attribute of [
    { kind: 'block[]', items: ['ask', 'ask'] },
    { kind: 'block[]', items: ['artifact'] },
    { kind: 'string', items: ['comment'] },
  ]) {
    const refused = { version: 7, types: [{ name: 'claim', content: 'paragraph+', render: 'host', attributes: { parent: attribute } }] };
    assert(thrownBy(() => validateBlockSchema(refused as unknown as BlockSchema)) !== undefined, `${JSON.stringify(attribute)} was accepted`);
  }
});

await test('an editor writes an issue into a needs only from the version that creates that item kind', async () => {
  const needs = { kind: 'block[]', targets: ['plan_task'], items: ['issue'], item_versions: { issue: { since: 6, creatable_since: 7 } } } as const;
  const atVersion = (version: number) => ({ version, types: [{ name: 'plan_task', content: 'paragraph+', render: 'host', attributes: { needs } }] }) as unknown as BlockSchema;
  for (const [version, takesIssue] of [[6, false], [7, true]] as const) {
    const schema = atVersion(version);
    const proof = await createHeadlessProof({ blockSchema: schema });
    let state = EditorState.create({ schema: proof.schema, doc: proof.parseMarkdown(':::plan_task{#t1}\nFirst.\n:::\n\n:::plan_task{#t2}\nThen.\n:::\n') });
    const commands = createTypedBlockCommands({ blockSchema: schema, getState: () => state, dispatch: (tr) => { state = state.apply(tr); } });
    assert(commands.setBlockAttributes('t2', { needs: ['dispatch://CORE-1/spec#b-t1'] }), `an editor of version ${version} refused a plan task's needs`);
    const issue = thrownBy(() => commands.setBlockAttributes('t2', { needs: ['dispatch://CORE-2'] }));
    assert(takesIssue ? issue === undefined : issue?.message.includes('cannot write') === true,
      `an editor of version ${version} writing an issue into needs: ${issue?.message}, want ${takesIssue ? 'it written' : 'it refused'}`);
  }
});

await test('typed-block commands refuse a block pointer to a block of their document whose type it does not allow', async () => {
  const documentRef = 'dispatch://CORE-1/spec';
  const ref = (id: string) => `${documentRef}#b-${id}`;
  const proof = await createHeadlessProof({ blockSchema: pointerSchema });
  const { schema } = proof;
  const paragraph = (id: string | null, text: string) => schema.nodes.paragraph.create({ blockId: id }, schema.text(text));
  const doc = schema.nodes.doc.create(null, [
    schema.nodes.requirement.create({ blockId: 'r1' }, paragraph(null, 'Need.')),
    schema.nodes.callout.create({ blockId: 'k1' }, paragraph(null, 'Note.')),
    paragraph('p1', 'Prose.'),
    schema.nodes.claim.create({ blockId: 'c1' }, paragraph(null, 'Claim.')),
  ]);
  const commandsFor = (contextRef: string | undefined) => {
    let state = EditorState.create({ schema, doc });
    const commands = createTypedBlockCommands({
      blockSchema: pointerSchema,
      documentRef: contextRef,
      getState: () => state,
      dispatch: (tr) => {
        state = state.apply(tr);
      },
    });
    return { commands, state: () => state };
  };

  const allowed = commandsFor(documentRef);
  assert(allowed.commands.setBlockAttributes('c1', { serves: [ref('r1')] }), 'a pointer to a requirement was not set');
  const set = JSON.stringify(allowed.state().doc.child(3).attrs.serves);
  assert(set === JSON.stringify([ref('r1')]), `serves = ${set}`);

  for (const [target, type] of [['p1', 'paragraph'], ['k1', 'callout']]) {
    const { commands, state } = commandsFor(documentRef);
    const error = thrownBy(() => commands.setBlockAttributes('c1', { serves: [ref(target)] }));
    assert(error !== undefined, `a pointer to the ${type} ${target} was set`);
    for (const word of ['"serves"', `"${type}"`, 'requirement']) {
      assert(error!.message.includes(word), `refusal of ${target} = ${error!.message}, want it to name ${word}`);
    }
    assert(state().doc.eq(doc), `the refused pointer to ${target} changed the document`);
  }

  const elsewhere = commandsFor(documentRef);
  assert(elsewhere.commands.setBlockAttributes('c1', { serves: ['dispatch://CORE-1/artifact/notes-md#b-p1'] }), 'a pointer to another document was not set');

  const unknown = commandsFor(undefined);
  assert(unknown.commands.setBlockAttributes('c1', { serves: [ref('p1')] }), 'without documentRef, a pointer to p1 was not left to the server');

  const malformed = commandsFor(documentRef);
  const error = thrownBy(() => malformed.commands.setBlockAttributes('c1', { serves: ['dispatch://CORE-1/artifact/spec#b-r1'] }));
  assert(error !== undefined && error.message.includes('"serves"'), `a non-canonical pointer: ${error?.message}`);
  assert(malformed.state().doc.eq(doc), 'the refused non-canonical pointer changed the document');
});

await test('a retype into a type whose block pointer allows fewer targets refuses a pointer the old type held', async () => {
  const documentRef = 'dispatch://CORE-1/spec';
  const callout = `${documentRef}#b-k1`;
  const retypeSchema = {
    version: 1,
    types: [
      pointerSchema.types[0],
      { name: 'loose', content: 'paragraph+', render: 'host', attributes: { serves: { kind: 'block[]' } } },
      { name: 'claim', content: 'block+', render: 'host', attributes: { serves: { kind: 'block[]', targets: ['requirement'] } } },
      blockSchema.types[0],
    ],
  } as const;
  const proof = await createHeadlessProof({ blockSchema: retypeSchema });
  const { schema } = proof;
  const doc = schema.nodes.doc.create(null, [
    schema.nodes.callout.create({ blockId: 'k1' }, schema.nodes.paragraph.create(null, schema.text('Note.'))),
    schema.nodes.loose.create({ blockId: 'c1', serves: [callout] }, schema.nodes.paragraph.create(null, schema.text('Claim.'))),
  ]);
  let state = EditorState.create({ schema, doc });
  const commands = createTypedBlockCommands({
    blockSchema: retypeSchema,
    documentRef,
    getState: () => state,
    dispatch: (tr) => {
      state = state.apply(tr);
    },
  });
  const error = thrownBy(() => commands.retypeBlock('c1', 'claim', { serves: [callout] }));
  assert(error !== undefined, 'a retype into a claim kept its pointer at the callout');
  for (const word of ['"serves"', '"callout"', 'requirement']) {
    assert(error!.message.includes(word), `refusal = ${error!.message}, want it to name ${word}`);
  }
  assert(state.doc.eq(doc), 'the refused retype changed the document');
});

await test('a pasted typed block carrying a refused block pointer is not read as the typed block', async () => {
  const rule = typedSchema(pointerSchema.types[1]).nodes.claim.spec.parseDOM![0] as { getAttrs: (dom: HTMLElement) => Record<string, unknown> | false | null };
  const value = 'dispatch://CORE-1/spec#b-x dispatch://CORE/artifact/handbook-md#b-y';
  const parsed = rule.getAttrs(section({ 'data-proof-block-attr-serves': value }));
  assert(parsed !== false && parsed !== null && JSON.stringify(parsed.serves) === JSON.stringify(value.split(' ')), `parsed = ${JSON.stringify(parsed)}`);
  assert(rule.getAttrs(section({ 'data-proof-block-attr-serves': 'dispatch://CORE-1/artifact/spec#b-x' })) === false, 'a refused pointer was parsed as the typed block');
});

// The shapes of this build's version-15 schema the rules below read, all read from version 12 and
// created from version 14: a decision and an ask that a reading closes, an ask attribute, and
// attributes markdown never carries.
const readingSchema = {
  version: 15,
  types: [
    {
      name: 'ask',
      content: 'paragraph+ bullet_list?',
      render: 'host',
      attributes: {
        state: { kind: 'enum', choices: ['open', 'answered', 'resolved'], default: 'open', server: true },
        invalid: { kind: 'string', server: true, markdown: false },
        shaped: { kind: 'block[]' },
      },
    },
    { name: 'callout', content: 'block+', render: 'host', attributes: {} },
    {
      name: 'decision',
      content: 'block+',
      render: 'host',
      attributes: {
        shaped: { kind: 'block[]' },
        from_ask: { kind: 'ask' },
        decided_by: { kind: 'actor', server: true, markdown: false },
      },
    },
    { name: 'reading', content: 'paragraph+', render: 'host', attributes: {}, parents: ['decision', 'ask'] },
  ],
} as const;

const askAddress = 'dispatch://CORE-1/ask/0b6f4c0e-3d1a-4f5e-9a7b-2c8d1e0f3a4b';

await test('an ask attribute names one ask of an issue, and never a part of one', async () => {
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const decision = proof.parseMarkdown(`:::decision{#d1 from_ask="${askAddress}"}\nWe ship on Friday.\n:::\n`).child(0);
  assert(decision.attrs.from_ask === askAddress, `from_ask = ${decision.attrs.from_ask}`);
  for (const [value, reason] of [
    [`${askAddress}#b-q1`, 'is a part of an ask'],
    ['dispatch://CORE-1/spec#b-x', 'is not an ask of an issue'],
    ['dispatch://CORE/artifact/handbook-md/ask/a1', 'is not an ask of an issue'],
    [`${askAddress}.`, 'is not an ask of an issue'],
  ] as const) {
    const error = thrownBy(() => proof.parseMarkdown(`:::decision{#d1 from_ask="${value}"}\nWe ship.\n:::\n`));
    assert(error !== undefined && error.message.includes('"from_ask"') && error.message.includes(reason), `${value}: ${error?.message}, want it refused as one that ${reason}`);
  }
});

await test('an attribute markdown never carries is neither written into markdown nor read from it', async () => {
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const claimed = proof.parseMarkdown(':::decision{#d1 decided_by="user:mallory"}\nWe ship.\n:::\n\n:::ask{#a1 invalid="forged"}\nWhich day?\n:::\n');
  assert(claimed.child(0).attrs.decided_by === undefined, `decided_by = ${claimed.child(0).attrs.decided_by}`);
  assert(claimed.child(1).attrs.invalid === undefined, `invalid = ${claimed.child(1).attrs.invalid}`);
  const { schema } = proof;
  const doc = schema.nodes.doc.create(null, [
    schema.nodes.decision.create({ blockId: 'd1', decided_by: 'user:alice' }, schema.nodes.paragraph.create(null, schema.text('We ship.'))),
    schema.nodes.ask.create({ blockId: 'a1', invalid: 'unreadable' }, schema.nodes.paragraph.create(null, schema.text('Which day?'))),
  ]);
  const markdown = proof.serializeMarkdown(doc);
  assert(!markdown.includes('decided_by') && !markdown.includes('invalid'), `markdown = ${markdown}`);
});

await test('a reading stands only after the content of a decision or an ask, and in no node group', async () => {
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const { schema } = proof;
  assert(schema.nodes.reading.spec.group === undefined, `reading group = ${schema.nodes.reading.spec.group}`);
  const paragraph = (text: string) => schema.nodes.paragraph.create(null, schema.text(text));
  const reading = () => schema.nodes.reading.create({ blockId: 'r1' }, paragraph('The agent reads it so.'));
  const list = () => schema.nodes.bullet_list.create(null, schema.nodes.list_item.create(null, paragraph('Friday')));
  schema.nodes.decision.createChecked({ blockId: 'd1' }, [paragraph('We ship.'), reading()]);
  schema.nodes.ask.createChecked({ blockId: 'a1' }, [paragraph('Which day?'), reading()]);
  schema.nodes.ask.contentMatch.matchFragment(
    schema.nodes.ask.create({ blockId: 'a1' }, [paragraph('Which day?'), list(), reading()]).content
  )?.validEnd || assert(false, 'an ask closing its options with a reading breaks its content rule');
  for (const [name, build] of [
    ['a callout', () => schema.nodes.callout.createChecked({ blockId: 'k1' }, [paragraph('A note.'), reading()])],
    ['the document', () => schema.nodes.doc.createChecked(null, [reading()])],
  ] as const) {
    assert(thrownBy(build) !== undefined, `a reading in ${name} was built`);
  }
  // A decision is built from a shared document whatever order its blocks stand in (the next
  // case), but its content rule still holds every local edit, paste and parse to it.
  const misordered = schema.nodes.decision.create({ blockId: 'd1' }, [reading(), paragraph('We ship.')]).content;
  assert(schema.nodes.decision.contentMatch.matchFragment(misordered)?.validEnd !== true, 'a decision opening with its reading keeps its content rule');
  const markdown = '::::decision{#d1}\nWe ship on Friday.\n\n:::reading{#r1}\nThe agent reads it so.\n:::\n::::\n';
  const parsed = proof.parseMarkdown(markdown);
  const decision = parsed.child(0);
  assert(decision.type.name === 'decision' && decision.lastChild?.type.name === 'reading', `parsed = ${parsed.toString()}`);
  assert(proof.serializeMarkdown(parsed) === markdown, `the decision did not round-trip: ${JSON.stringify(proof.serializeMarkdown(parsed))}`);
});

await test('an ask or a decision holding readings is built from a shared document whatever order they stand in', async () => {
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const { schema } = proof;
  const paragraph = (text: string) => schema.nodes.paragraph.create(null, schema.text(text));
  const reading = schema.nodes.reading.create({ blockId: 'r1' }, paragraph('The agent reads it so.'));
  // y-prosemirror deletes an element whose node createChecked refuses, so an ask or a decision a
  // collaborator's edit left with a paragraph after its reading must still be built, its reading
  // kept.
  for (const name of ['ask', 'decision'] as const) {
    const built = schema.nodes[name].createChecked({ blockId: 'b1' }, [paragraph('Which day?'), reading, paragraph('An afterthought.')]);
    assert(built.childCount === 3 && built.child(1).type.name === 'reading', `${name} = ${built.toString()}`);
  }
  // What it may hold is still the block group and its readings, so no inline node.
  assert(thrownBy(() => schema.nodes.decision.createChecked({ blockId: 'd1' }, [schema.text('loose')])) !== undefined, 'a decision holding text was built');
});

await test('a command and a paste refuse a shaped pointer or an ask of another issue than the document\'s', async () => {
  const documentRef = 'dispatch://CORE-1/spec';
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const { schema } = proof;
  const doc = schema.nodes.doc.create(null, [
    schema.nodes.decision.create({ blockId: 'd1' }, schema.nodes.paragraph.create({ blockId: 'p1' }, schema.text('We ship.'))),
  ]);
  const commandsFor = () => {
    let state = EditorState.create({ schema, doc });
    const commands = createTypedBlockCommands({
      blockSchema: readingSchema,
      documentRef,
      getState: () => state,
      dispatch: (tr) => {
        state = state.apply(tr);
      },
    });
    return { commands, state: () => state };
  };
  const own = commandsFor();
  assert(own.commands.setBlockAttributes('d1', { shaped: ['dispatch://CORE-1/artifact/notes-md#b-x'], from_ask: askAddress }), 'a pointer and an ask of the document\'s issue were not set');
  for (const [attrs, word] of [
    [{ shaped: ['dispatch://CORE-2/spec#b-x'] }, 'CORE-2'],
    [{ from_ask: 'dispatch://CORE-2/ask/a1' }, 'CORE-2'],
  ] as const) {
    const { commands, state } = commandsFor();
    const error = thrownBy(() => commands.setBlockAttributes('d1', attrs));
    assert(error !== undefined && error.message.includes(word) && error.message.includes('CORE-1'), `${JSON.stringify(attrs)}: ${error?.message}`);
    assert(state().doc.eq(doc), `the refused ${JSON.stringify(attrs)} changed the document`);
  }
  const rule = typedBlockSpec(readingSchema.types[2], undefined, 5, { documentRef }).parseDOM![0] as { getAttrs: (dom: HTMLElement) => Record<string, unknown> | false | null };
  assert(rule.getAttrs(section({ 'data-proof-block-attr-shaped': 'dispatch://CORE-1/spec#b-x' })) !== false, 'a pasted pointer of the document\'s issue was refused');
  assert(rule.getAttrs(section({ 'data-proof-block-attr-shaped': 'dispatch://CORE-2/spec#b-x' })) === false, 'a pasted pointer of another issue was read as the typed block');
  assert(rule.getAttrs(section({ 'data-proof-block-attr-from_ask': 'dispatch://CORE-2/ask/a1' })) === false, 'a pasted ask of another issue was read as the typed block');
  assert(rule.getAttrs(section({ 'data-proof-block-attr-from_ask': `${askAddress}#b-q1` })) === false, 'a pasted part of an ask was read as the typed block');
});

await test('a plan task command takes or refuses each attribute row of the shared table, and only a block[] attribute is a parent', async () => {
  const proof = await createHeadlessProof({ blockSchema: planTaskSchema });
  let state = EditorState.create({ schema: proof.schema, doc: proof.parseMarkdown(':::plan_task{#t2}\nDo it.\n:::\n') });
  const commands = createTypedBlockCommands({ blockSchema: planTaskSchema, getState: () => state, dispatch: (tr) => { state = state.apply(tr); } });
  const rows = DISPATCH_BLOCK_POINTER_VALUES.filter((row) => row.attribute !== undefined);
  assert(rows.length > 0, "the shared table holds no row of an attribute's own rule");
  for (const { attribute, value, ok, why, problem } of rows) {
    const pointers = value === '' ? [] : value.split(' ');
    if (ok) {
      assert(commands.setBlockAttributes('t2', { [attribute!]: pointers }), `${why}: the command refused it`);
    } else {
      const error = thrownBy(() => commands.setBlockAttributes('t2', { [attribute!]: pointers }));
      assert(error !== undefined && (problem === undefined || error.message.includes(problem)), `${why}: the command answered ${error?.message}`);
    }
  }
  for (const kind of ['string', 'string[]'] as const) {
    const refused = { version: 1, types: [{ name: 'plan_task', content: 'paragraph+', render: 'host', attributes: { parent: { kind } } }] };
    const invalid = thrownBy(() => validateBlockSchema(refused as unknown as BlockSchema));
    assert(invalid?.message.includes('places a block in its tree, so it must be a block[] attribute') === true, `a ${kind} parent: ${invalid?.message}`);
  }
});
