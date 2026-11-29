"""Write the per-text and per-plan results of the plan-workflow model as Markdown.

    MODELS_JAVA=1 python3 tests/models/plan-workflow/gen/report.py <out.md> [<unit>...] [--budget SECONDS]
        [--sim-samples N] [--sim-steps N]

A unit is `ci` (the main module of the `ci` depth, `plan_workflow.qnt`) or a corpus plan file name without `.qnt`
(`INFRA-1232-normal`); with no unit given, every one. Each unit runs once for each text, `approved` and
`variant`: the `ci` unit with its setups of that text, a corpus plan alone with one failed report for each step and
no other act of the environment or the owner. For each run, TLC checks the hold invariants of the manifest entry in
one run (each alone after a violation), each violate invariant alone and `terminates`, each within the budget
(default 1800 seconds). Where a check does not end within the budget, Quint's Rust simulator checks the run's
invariants instead, with seed 0x6542 and `--sim-samples` samples (default 500) of `--sim-steps` steps (default 200),
within three times the budget. Each counterexample is printed step by step: the
paths of the state whose value changed. TLC runs only with MODELS_JAVA=1, in CI or in a build Job, as models.py
says (tests/models/README.md)."""
import argparse
import json
import os
import re
import subprocess
import sys
import time
from pathlib import Path

HERE = Path(__file__).resolve().parents[1]
ROOT = HERE.parents[2]
sys.path.insert(0, str(ROOT / 'tests/models'))
import models  # noqa: E402

TEXTS = ('approved', 'variant')
SEED = '--seed=0x6542'
TOKEN = re.compile(r'\s*(\|->|:>|@@|<<|>>|"(?:[^"\\]|\\.)*"|-?\d+|[A-Za-z_][A-Za-z0-9_]*|[\[\](){},])')


def module_name(name):
    return re.sub(r'[^A-Za-z0-9_]', '_', name)


def unit_module(unit, text, props):
    """The Quint module of one unit and one text, written into the model's directory."""
    name = f'report_{module_name(unit)}_{text}'
    if unit == 'ci':
        src = (HERE / 'plan_workflow.qnt').read_text()
        src = re.sub(r'module \w+ \{', f'module {name} {{', src, count=1)
        src = re.sub(r'TEXTS = Set\([^)]*\)', f'TEXTS = Set("{text}")', src, count=1)
        src = re.sub(r'SETUPS = ([^,]*?\))(,)', lambda m: f'SETUPS = ({m.group(1)}).select(s => s.text == "{text}"),',
                     src, count=1)
    else:
        lines = [f'module {name} {{',
                 f'  import corpus_{module_name(unit)} as P from "./corpus/{unit}"',
                 f'  import workflow(PLANS = [P::PLAN], TEXTS = Set("{text}"), SETUPS = [], DROP = "", FOCUS = "",',
                 '    REDUCE = true, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0,',
                 '    DEFECTS = 0, WITNESS_FLAGS = false) as wf from "./workflow"',
                 '  action init = wf::init',
                 '  action step = wf::step']
        lines += [f"  {'temporal' if p.get('temporal') else 'val'} {p['name']} = wf::{p['name']}" for p in props]
        src = '\n'.join(lines + ['}', ''])
    (HERE / f'{name}.qnt').write_text(src)
    return name


class Runner:
    def __init__(self, budget, samples, steps):
        self.budget = budget
        self.sim = [f'--max-samples={samples}', f'--max-steps={steps}', SEED]
        self.tools = models.install_tools(ROOT, True)
        self.env = dict(os.environ, **self.tools, NO_COLOR='1')
        self.env['PATH'] = os.pathsep.join([str(Path(self.tools['JAVA_HOME']) / 'bin'),
                                            str(Path(self.tools['QUINT']).parent), self.env['PATH']])
        self.config = HERE / '.report-tlc.json'
        self.config.write_text(json.dumps({'workers': 4, 'maxHeap': '-Xmx12G'}))

    def quint(self, args, timeout):
        start = time.monotonic()
        try:
            r = subprocess.run([self.tools['QUINT'], *args], cwd=HERE, env=self.env, capture_output=True, text=True,
                               timeout=timeout)
            out, code = r.stdout + r.stderr, r.returncode
        except subprocess.TimeoutExpired as err:
            out = err.stdout.decode(errors='replace') if isinstance(err.stdout, bytes) else (err.stdout or '')
            code = 'timeout'
        return out, code, time.monotonic() - start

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

    def simulate(self, module, names):
        out, code, secs = self.quint(['run', f'{module}.qnt', '--main', module, '--backend=rust', '--n-threads=1', *self.sim,
                                      '--verbosity=3', '--invariants', *names], 3 * self.budget)
        found = re.findall(r'^\s*❌\s+(\S+)\s*$', out, re.M)
        if found:
            return 'counterexample: ' + ', '.join(found), secs, out
        if re.search(r'^\[(?:ok|warning)\] No violation found', out, re.M):
            return 'no violation found', secs, out
        return f'no result (exit {code})', secs, out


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


def trace(text):
    """The first TLC counterexample of a log, step by step."""
    start = re.search(r'^Error: The behavior up to this point is:', text, re.M)
    if not start:
        return ['(the log holds no trace)']
    chunk = text[start.end():]
    end = re.search(r'^[\d,]+ states generated', chunk, re.M)
    chunk = chunk[:end.start()] if end else chunk
    parts = re.split(r'^State (\d+):[^\n]*$', chunk, flags=re.M)
    lines, prev = [], None
    for i in range(1, len(parts), 2):
        body = re.split(r'^(?:Back to state|Stuttering)', parts[i + 1], flags=re.M)[0]
        cur = {}
        for part in re.split(r'^/\\ ', body.strip(), flags=re.M):
            name, _, rest = part.strip().partition(' = ')
            if name:
                cur[re.sub(r'^.*_wf_', '', name)] = parse_value(TOKEN.findall(rest), 0)[0]
        if prev is None:
            info = cur.get('state', {}).get('info', {})
            lines.append(f"State {parts[i]}: the run of {info.get('name')!r}, text {info.get('text')!r}")
        else:
            out = []
            for key in cur:
                changes(prev.get(key), cur[key], [key], out)
            lines.append(f'State {parts[i]}:')
            lines += ['  ' + line for line in out] or ['  (no change)']
        prev = cur
    loop = re.search(r'^(Back to state: ?\d+|Stuttering)', chunk, re.M)
    if loop:
        lines.append(loop.group(1))
    return lines


def report_unit(runner, unit, props, md):
    holds = [p['name'] for p in props if p['kind'] == 'hold' and not p.get('temporal')]
    others = [p for p in props if p['kind'] != 'hold' or p.get('temporal')]
    for text in TEXTS:
        module = unit_module(unit, text, props)
        md.append(f'### {unit}, {text}\n')
        md.append('| Property | Checker | Result | Distinct states | Time |')
        md.append('| --- | --- | --- | --- | --- |')
        traces = []

        def row(name, checker, verdict, states, secs, out):
            md.append(f'| `{name}` | {checker} | {verdict} | {states} | {secs:.0f} s |')
            if verdict == 'counterexample' and checker == 'TLC':
                traces.append((name, trace(out)))

        verdict, secs, states, out = runner.tlc(module, ['--invariants', *holds])
        row(f"the {len(holds)} hold invariants together", 'TLC', verdict, states, secs, out)
        fits = verdict != 'does not fit the budget'
        if verdict == 'counterexample':
            for name in holds:
                v, s, st, o = runner.tlc(module, [f'--invariant={name}'])
                row(name, 'TLC', v, st, s, o)
        for p in others:
            if not fits:
                break
            flag = 'temporal' if p.get('temporal') else 'invariant'
            v, s, st, o = runner.tlc(module, [f"--{flag}={p['name']}"])
            row(p['name'], 'TLC', v, st, s, o)
            fits = fits and (v != 'does not fit the budget' or p.get('temporal'))
        if not fits:
            for names in [holds] + [[p['name']] for p in others if not p.get('temporal')]:
                v, s, _ = runner.simulate(module, names)
                label = names[0] if len(names) == 1 else f'the {len(names)} hold invariants together'
                md.append(f"| `{label}` | Quint simulator, {' '.join(runner.sim)} | {v} | | {s:.0f} s |")
        md.append('')
        for name, lines in traces:
            md.append(f'Counterexample of `{name}`:\n')
            md.append('```')
            md += lines
            md.append('```\n')
        (HERE / f'{module}.qnt').unlink()


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    parser.add_argument('out')
    parser.add_argument('units', nargs='*')
    parser.add_argument('--budget', type=int, default=1800)
    parser.add_argument('--sim-samples', type=int, default=500)
    parser.add_argument('--sim-steps', type=int, default=200)
    args = parser.parse_args()
    if os.environ.get('MODELS_JAVA') != '1':
        print('report.py runs TLC: set MODELS_JAVA=1 only in CI or in a build Job (tests/models/README.md)')
        return 3
    entry = next(m for m in models.load_manifest(ROOT)['models'] if m['id'] == 'plan-workflow')
    props = [p for p in entry['properties'] if p['kind'] != 'witness'
             and (not p['name'].endswith('OnFixtures'))]
    units = args.units or ['ci'] + sorted(p.stem for p in (HERE / 'corpus').glob('INFRA-*.qnt'))
    runner = Runner(args.budget, args.sim_samples, args.sim_steps)
    head = subprocess.run(['git', 'rev-parse', 'HEAD'], cwd=ROOT, capture_output=True, text=True).stdout.strip()
    md = [f'Made by `gen/report.py` at commit {head or "(not a git checkout)"}, budget {args.budget} s for each TLC run, '
          f"Quint {runner.tools.get('QUINT_VERSION')}, Apalache {runner.tools.get('APALACHE_VERSION')}.\n"]
    try:
        for unit in units:
            ci_props = props if unit != 'ci' else [p for p in entry['properties'] if p['kind'] != 'witness']
            report_unit(runner, unit, ci_props, md)
            Path(args.out).write_text('\n'.join(md) + '\n')
    finally:
        runner.config.unlink(missing_ok=True)
    return 0


if __name__ == '__main__':
    sys.exit(main())
