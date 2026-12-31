#!/usr/bin/env bun
const { readFileSync, writeFileSync } = require('node:fs');
const { basename, dirname, relative, resolve } = require('node:path');
const { isDeepStrictEqual } = require('node:util');
const quint = require('@informalsystems/quint/dist/src/cliCommands.js');
const { parseJsonBig } = require('@informalsystems/quint/dist/src/jsonHelper.js');
const { rustEvaluatorReplacer } = require('@informalsystems/quint/dist/src/rust/helpers.js');
const json = require('json-bigint');
const yargs = require('yargs/yargs');

const version = require('@informalsystems/quint/package.json').version;

function simulationArgs(argv) {
  const args = yargs(argv).exitProcess(false).strictOptions()
    .option('backend', { choices: ['rust'], default: 'rust' })
    .option('main', { type: 'string', demandOption: true })
    .option('init', { type: 'string', default: 'init' })
    .option('step', { type: 'string', default: 'step' })
    .option('invariants', { type: 'array', string: true, default: [] })
    .option('witnesses', { type: 'array', string: true, default: [] })
    .option('seed', { type: 'string', coerce: BigInt, default: '0' })
    .option('max-samples', { type: 'number', default: 1 })
    .option('max-steps', { type: 'number', default: 20 })
    .option('n-threads', { type: 'number', default: 1 })
    .option('verbosity', { type: 'number', default: 3 }).parseSync();
  if (args._.length !== 1) throw new Error('expected one model file');
  return { ...args, input: resolve(String(args._[0])), nTraces: 1, mbt: false };
}

function entry(args) {
  const { main, init, step, invariants, witnesses } = args;
  return { file: basename(args.input), main, init, step, invariants, witnesses };
}

async function loadModel(args) {
  let result = await quint.load(args);
  for (const stage of [quint.parse, quint.typecheck]) {
    if (result.isLeft()) return result;
    result = await stage(result.value);
  }
  return result;
}

async function prepare(output, args) {
  const result = await loadModel(args);
  if (result.isLeft()) return quint.outputResult(result);
  const stage = result.value;
  const prepared = await quint.runSimulator(stage, { prepareOnly: true });
  if (prepared.isLeft()) return quint.outputResult(prepared);
  const base = dirname(stage.path);
  const modelPath = path => path.startsWith('/') ? relative(base, path) : path;
  const locations = [...stage.sourceMap].map(([id, loc]) => [String(id), { ...loc, source: modelPath(loc.source) }]);
  const sources = [...stage.sourceCode].map(([path, source]) => [modelPath(path), source]);
  const invariantLocations = prepared.value.parsed.invariants.map(expr => {
    const id = stage.resolver.table.get(expr.id)?.id;
    const loc = stage.sourceMap.get(id);
    return loc && { ...loc, source: modelPath(loc.source) };
  });
  const artifact = { version, entry: entry(args), locations, sources, invariantLocations, prepared: prepared.value };
  writeFileSync(output, json.stringify(artifact, rustEvaluatorReplacer));
}

async function replay(file, args) {
  const artifact = parseJsonBig(readFileSync(file, 'utf8'));
  if (artifact.version !== version || !isDeepStrictEqual({ ...artifact.entry }, entry(args))) {
    throw new Error('prepared model input does not match the current Quint version and model arguments');
  }
  const sourceMap = new Map(artifact.locations.map(([id, loc]) => [BigInt(id), loc]));
  const sourceCode = new Map(artifact.sources);
  for (const [path, expected] of sourceCode) {
    if (readFileSync(resolve(dirname(args.input), path), 'utf8') !== expected) {
      throw new Error(`prepared Quint input does not match ${path}`);
    }
  }
  const prev = { args, path: args.input, modules: [{ name: args.main }], sourceMap, sourceCode };
  const result = await quint.runSimulator(prev, {
    prepared: artifact.prepared,
    loadModel: () => loadModel(args),
  });
  if (result.isLeft() && result.value.stage.status === 'violation') {
    for (const loc of artifact.invariantLocations) {
      if (loc) console.error(`Invariant declared at ${loc.source}:${loc.start.line + 1}:${loc.start.col + 1}`);
    }
  }
  quint.outputResult(result);
}

const [mode, ...argv] = process.argv.slice(2);
async function main() {
  const [, pinnedVersion] = readFileSync(process.env.QUINT_ROW, 'utf8').trim().split(/\s+/);
  if (pinnedVersion !== version) throw new Error(`prepared Quint version ${version} differs from pin ${pinnedVersion}`);
  switch (mode) {
    case 'prepare': return prepare(argv[0], simulationArgs(argv.slice(1)));
    case 'run': return replay(process.env.QUINT_PREPARED_INPUT, simulationArgs(argv));
    default: throw new Error('expected prepare or run');
  }
}
main().catch(error => {
  console.error(error.message);
  process.exitCode = 1;
});
