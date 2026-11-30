"""Write the per-text and per-plan results of the plan-workflow model as Markdown.

    MODELS_JAVA=1 python3 tests/models/plan-workflow/gen/report.py <out.md> [<unit>...] [--budget SECONDS]
        [--sim-samples N] [--sim-steps N]

A unit is the main module of a depth (`ci`: `plan_workflow.qnt`; `deep`: `deep.qnt`; `sim_deep`: `sim_deep.qnt`) or
a corpus plan file name without `.qnt` (`INFRA-1232-normal`); with no unit given, `ci` and every corpus plan. Each
unit runs once for each text, `approved`, `variant` and `variant2`: a main module with its plans and setups of that
text, a corpus plan alone with one failed report for each step and no other act of the environment or the owner. For
each run, TLC checks the hold invariants of the manifest entry (`measureDecreases` among them) together (each alone
after a violation) and each violate invariant alone, each within the budget (default 1800 seconds). A corpus unit
skips the `*OnFixtures` properties, which read only the fixture setups marked for them. Once a TLC check does not end
within the budget, TLC checks nothing more of that run, and Quint's Rust simulator checks each invariant of the run
that TLC neither proved nor broke (the hold invariants together), with seed 0x6542 and `--sim-samples` samples
(default 500) of `--sim-steps` steps (default 200), within three times the budget. `sim_deep`, the deeper run's
simulator, runs no TLC: the simulator checks each of its invariants with the seed, samples and steps of the manifest's
`depths.deep.simulate`.
Each counterexample, TLC's or the simulator's, is printed step by step: the paths of the state whose value changed,
except `measured`, a function of the rest of the state. TLC runs only with MODELS_JAVA=1, in CI or in a build Job, as
models.py says (tests/models/README.md)."""
import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
import time
from pathlib import Path

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE.parent))
import models  # noqa: E402

TEXTS = ('approved', 'variant', 'variant2')
SEED = '--seed=0x6542'
SAMPLES, STEPS = 500, 200
# The main module of each depth, a unit of its own.
MAINS = {'ci': 'plan_workflow.qnt', 'deep': 'deep.qnt', 'sim_deep': 'sim_deep.qnt'}
DECIDED = ('holds', 'counterexample')
TOKEN = re.compile(r'\s*(\|->|:>|@@|<<|>>|"(?:[^"\\]|\\.)*"|-?\d+|[A-Za-z_][A-Za-z0-9_]*|[\[\](){},])')


def module_name(name):
    return re.sub(r'[^A-Za-z0-9_]', '_', name)


def workflow_import(plans, text, drop='', witness_flags='false'):
    """The lines of a generated module that import `workflow` for one text, with no setup."""
    return ['  import plan_form.REDUCE_ALL from "./plan_form"',
            f'  import workflow(PLANS = {plans}, TEXTS = Set("{text}"), SETUPS = [], DROP = "{drop}", FOCUS = "",',
            '    REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,',
            f'    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = {witness_flags}) as wf from "./workflow"']


def plan_entry():
    """The manifest entry of the plan-workflow model."""
    return next(m for m in models.load_manifest(models.ROOT)['models'] if m['id'] == 'plan-workflow')


def unit_module(name, unit, text, props):
    """Write the Quint module `name` of one unit and one text into the model's directory."""
    if unit in MAINS:
        src = (HERE / MAINS[unit]).read_text()
        for pattern, repl in ((r'module \w+ \{', f'module {name} {{'),
                              (r'TEXTS = Set\([^)]*\)', f'TEXTS = Set("{text}")'),
                              (r'SETUPS = ([^,]*?\)),', rf'SETUPS = (\1).select(s => s.text == "{text}"),')):
            src, count = re.subn(pattern, repl, src)
            if count != 1:
                raise RuntimeError(f'{MAINS[unit]}: {pattern!r} matches {count} times, not once')
    else:
        lines = [f'module {name} {{',
                 f'  import corpus_{module_name(unit)} as P from "./corpus/{unit}"',
                 *workflow_import('[P::PLAN]', text),
                 '  action init = wf::init',
                 '  action step = wf::step']
        lines += [f"  {'temporal' if p.get('temporal') else 'val'} {p['name']} = wf::{p['name']}" for p in props]
        src = '\n'.join(lines + ['}', ''])
    (HERE / f'{name}.qnt').write_text(src)


class Runner:
    def __init__(self, entry, budget, samples=SAMPLES, steps=STEPS):
        self.budget = budget
        self.sim = [f'--max-samples={samples}', f'--max-steps={steps}', SEED]
        self.tools = models.install_tools(models.ROOT, True)
        self.env = dict(os.environ, **self.tools, NO_COLOR='1')
        models.prepend_path(self.env, Path(self.tools['QUINT']).parent)
        models.prepend_path(self.env, Path(self.tools['JAVA_HOME']) / 'bin')
        bounds = entry['depths']['ci']['exhaustive']
        fd, config = tempfile.mkstemp(prefix='report-tlc-', suffix='.json')
        with os.fdopen(fd, 'w') as file:
            file.write(json.dumps({'workers': bounds['workers'], 'maxHeap': '-Xmx' + bounds['heap']}))
        self.config = Path(config)

    def quint(self, args, timeout):
        """Run Quint in its own session: a timeout kills the TLC and the Apalache server it started too."""
        start = time.monotonic()
        output = models.capture([self.tools['QUINT'], *args], HERE, self.env, timeout, split_stderr=True)
        if output.problem and not output.problem.startswith('timed out'):
            raise RuntimeError(f'quint {args[0]}: {output.problem}')
        code = 'timeout' if output.problem else output.code
        return output.text + output.stderr, code, time.monotonic() - start

    def tlc(self, module, flags):
        out, code, secs = self.quint(['verify', f'{module}.qnt', '--main', module, '--backend=tlc', '--apalache-version',
                                      self.tools['APALACHE_VERSION'], '--tlc-config', str(self.config),
                                      '--verbosity=3', *flags], self.budget)
        if re.search(r'^Error: (?:Invariant \S+ is violated|Temporal propert(?:y \S+ was|ies were) violated)', out, re.M):
            verdict = 'counterexample'
        elif models.tlc_completed(out):
            verdict = 'holds'
        else:
            verdict = 'does not fit the budget' if code == 'timeout' else f'no result (exit {code})'
        states = re.findall(r'^([\d,]+) distinct states found', out, re.M) or re.findall(
            r'([\d,]+) distinct states found', out)
        return verdict, secs, states[-1] if states else '', out

    def simulate(self, module, names, sim):
        """The simulator's verdict on `names`, its time, and the trace of a violation (or None)."""
        fd, itf = tempfile.mkstemp(prefix='report-trace-', suffix='.itf.json')
        os.close(fd)
        try:
            out, code, secs = self.quint(['run', f'{module}.qnt', '--main', module, '--backend=rust', '--n-threads=1',
                                          *sim, '--verbosity=3', '--invariants', *names, f'--out-itf={itf}'],
                                         3 * self.budget)
            found = re.findall(r'^\s*❌\s+(\S+)\s*$', out, re.M)
            if found:
                return 'counterexample: ' + ', '.join(found), secs, itf_trace(json.loads(Path(itf).read_text()))
            if re.search(r'^\[(?:ok|warning)\] No violation found', out, re.M):
                return 'no violation found', secs, None
            return f'no result (exit {code})', secs, None
        finally:
            Path(itf).unlink(missing_ok=True)


def parse_value(toks, i):
    tok = toks[i]
    if tok in ('[', '(', '{', '<<'):
        close = {'[': ']', '(': ')', '{': '}', '<<': '>>'}[tok]
        i += 1
        rec, items = {}, []
        while toks[i] != close:
            if tok == '[':
                name = toks[i]
                value, i = parse_value(toks, i + 2)
                rec[name] = value
            elif tok == '(':
                key, i = parse_value(toks, i)
                value, i = parse_value(toks, i + 1)
                rec[show(key)] = value
            else:
                value, i = parse_value(toks, i)
                items.append(show(value))
            if toks[i] in (',', '@@'):
                i += 1
        if tok in ('[', '('):
            return rec, i + 1
        return ('{%s}' if tok == '{' else '<<%s>>') % ', '.join(sorted(items) if tok == '{' else items), i + 1
    if tok.startswith('"'):
        return tok[1:-1], i + 1
    if re.fullmatch(r'-?\d+', tok):
        return int(tok), i + 1
    return {'TRUE': True, 'FALSE': False}.get(tok, tok), i + 1


def show(v):
    if isinstance(v, dict):
        if len(v) == 1 and list(v.values())[0] == {'tag': 'UNIT'}:
            return list(v)[0]
        return '{' + ', '.join(f'{k}: {show(x)}' for k, x in v.items()) + '}'
    return v if isinstance(v, str) and v[:1] in '{<' else repr(v)


def changes(a, b, path, out):
    if isinstance(a, dict) and isinstance(b, dict) and a.keys() == b.keys():
        for key in a:
            changes(a[key], b[key], path + [key], out)
    elif a != b:
        out.append(f"{'.'.join(path)}: {show(a)} -> {show(b)}")


def itf_value(v):
    """A value of an ITF trace as the TLC trace's parser gives it."""
    if isinstance(v, dict):
        if '#bigint' in v:
            return int(v['#bigint'])
        if '#set' in v:
            return '{' + ', '.join(sorted(show(itf_value(x)) for x in v['#set'])) + '}'
        if '#tup' in v:
            return '<<' + ', '.join(show(itf_value(x)) for x in v['#tup']) + '>>'
        if '#map' in v:
            return {show(itf_value(k)): itf_value(x) for k, x in v['#map']}
        if set(v) == {'tag', 'value'}:
            return v['tag'] if v['value'] in ({}, {'#tup': []}) else f"{v['tag']}({show(itf_value(v['value']))})"
        return {k: itf_value(x) for k, x in v.items()}
    if isinstance(v, list):
        return '<<' + ', '.join(show(itf_value(x)) for x in v) + '>>'
    return v


def steps(states):
    """States, each a map of variable to value, as the state-by-state changes that the report prints."""
    lines, prev = [], None
    for i, cur in enumerate(states, 1):
        # A function of the rest of the state (README.md) that changes at nearly every step.
        cur.get('state', {}).pop('measured', None)
        if prev is None:
            info = cur.get('state', {}).get('info', {})
            lines.append(f"State {i}: the run of {info.get('name')!r}, text {info.get('text')!r}")
        else:
            out = []
            for key in cur:
                changes(prev.get(key), cur[key], [key], out)
            lines.append(f'State {i}:')
            lines += ['  ' + line for line in out] or ['  (no change)']
        prev = cur
    return lines


def itf_trace(itf):
    """The simulator's trace (an ITF document), step by step."""
    return steps([{re.sub(r'^.*::', '', k): itf_value(v) for k, v in s.items() if not k.startswith('#')}
                  for s in itf['states']])


def trace(text):
    """The first TLC counterexample of a log, step by step."""
    start = re.search(r'^Error: The behavior up to this point is:', text, re.M)
    if not start:
        return ['(the log holds no trace)']
    chunk = text[start.end():]
    end = re.search(r'^[\d,]+ states generated', chunk, re.M)
    chunk = chunk[:end.start()] if end else chunk
    parts = re.split(r'^State (\d+):[^\n]*$', chunk, flags=re.M)
    states = []
    for i in range(1, len(parts), 2):
        body = re.split(r'^(?:Back to state|Stuttering)', parts[i + 1], flags=re.M)[0]
        cur = {}
        for part in re.split(r'^/\\ ', body.strip(), flags=re.M):
            name, _, rest = part.strip().partition(' = ')
            if name:
                cur[re.sub(r'^.*_wf_', '', name)] = parse_value(TOKEN.findall(rest), 0)[0]
        states.append(cur)
    lines = steps(states)
    loop = re.search(r'^(Back to state: ?\d+|Stuttering)', chunk, re.M)
    if loop:
        lines.append(loop.group(1))
    return lines


def report_unit(runner, unit, props, md, sim):
    holds = [p['name'] for p in props if p['kind'] == 'hold' and not p.get('temporal')]
    others = [p for p in props if p['kind'] != 'hold' or p.get('temporal')]
    for text in TEXTS:
        module = f'report_{module_name(unit)}_{text}'
        try:
            unit_module(module, unit, text, props)
            md.append(f'### {unit}, {text}\n')
            md.append('| Property | Checker | Result | Distinct states | Time |')
            md.append('| --- | --- | --- | --- | --- |')
            traces = []

            def row(name, verdict, secs, states, out):
                md.append(f'| `{name}` | TLC | {verdict} | {states} | {secs:.0f} s |')
                if verdict == 'counterexample':
                    traces.append((f'`{name}` (TLC)', trace(out)))

            undecided, fits = [holds], unit != 'sim_deep'
            if fits:
                verdict, secs, states, out = runner.tlc(module, ['--invariants', *holds])
                row(f'the {len(holds)} hold invariants together', verdict, secs, states, out)
                undecided = [] if verdict in DECIDED else [holds]
                fits = verdict != 'does not fit the budget'
                if verdict == 'counterexample':
                    for name in holds:
                        row(name, *runner.tlc(module, [f'--invariant={name}']))
            for p in others:
                verdict = None
                if fits:
                    flag = 'temporal' if p.get('temporal') else 'invariant'
                    verdict, secs, states, out = runner.tlc(module, [f"--{flag}={p['name']}"])
                    row(p['name'], verdict, secs, states, out)
                    fits = verdict != 'does not fit the budget' or p.get('temporal')
                if verdict not in DECIDED and not p.get('temporal'):
                    undecided.append([p['name']])
            if not fits:
                for names in undecided:
                    v, s, lines = runner.simulate(module, names, sim)
                    label = names[0] if len(names) == 1 else f'the {len(names)} hold invariants together'
                    md.append(f"| `{label}` | Quint simulator, {' '.join(sim)} | {v} | | {s:.0f} s |")
                    if lines:
                        traces.append((f'`{label}` (the simulator)', lines))
            md.append('')
            for name, lines in traces:
                md.append(f'Counterexample of {name}:\n')
                md.append('```')
                md += lines
                md.append('```\n')
        finally:
            (HERE / f'{module}.qnt').unlink(missing_ok=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    parser.add_argument('out')
    parser.add_argument('units', nargs='*')
    parser.add_argument('--budget', type=int, default=1800)
    parser.add_argument('--sim-samples', type=int, default=SAMPLES)
    parser.add_argument('--sim-steps', type=int, default=STEPS)
    args = parser.parse_args()
    if os.environ.get('MODELS_JAVA') != '1':
        print('report.py runs TLC: set MODELS_JAVA=1 only in CI or in a build Job (tests/models/README.md)')
        return 3
    entry = plan_entry()
    props = [p for p in entry['properties'] if p['kind'] != 'witness']
    units = args.units or ['ci'] + sorted(p.stem for p in (HERE / 'corpus').glob('INFRA-*.qnt'))
    deep = entry['depths']['deep']['simulate']
    runner = Runner(entry, args.budget, args.sim_samples, args.sim_steps)
    try:
        head = subprocess.run(['git', 'rev-parse', 'HEAD'], cwd=models.ROOT, capture_output=True,
                              text=True).stdout.strip()
        md = [f'Made by `gen/report.py` at commit {head or "(not a git checkout)"}, budget {args.budget} s for each '
              f"TLC run, Quint {runner.tools['QUINT_VERSION']}, Apalache {runner.tools['APALACHE_VERSION']}.\n"]
        for unit in units:
            unit_props = props if unit in MAINS else [p for p in props if not p['name'].endswith('OnFixtures')]
            sim = runner.sim if unit != 'sim_deep' else [f"--max-samples={deep['samples']}",
                                                          f"--max-steps={deep['steps']}", f"--seed={deep['seed']}"]
            report_unit(runner, unit, unit_props, md, sim)
            Path(args.out).write_text('\n'.join(md) + '\n')
    finally:
        runner.config.unlink(missing_ok=True)
    return 0


if __name__ == '__main__':
    sys.exit(main())
