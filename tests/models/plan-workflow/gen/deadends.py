"""Count the states where no work can happen, with the reductions R1 and R2 and without them.

    MODELS_JAVA=1 python3 tests/models/plan-workflow/gen/deadends.py [--budget SECONDS]

R1 (a CI pass that no CI failure can follow lands at the task's last step) and R2 (the witness-only flags behind
`WITNESS_FLAGS`) are sound only if they keep every state where no work can happen: each property that the model
checks fails at such a state or carries into one (README.md, "Reductions"). A reduced run is a run of the unreduced
model, so its such states are a subset of the unreduced model's; equal counts mean equal sets. For INFRA-1232 normal
and for the plans of `plans/ci_shape_1232_sample.qnt`, each text, with one failed report for each step and every other
bound 0, TLC counts the distinct states of a module whose step, where no work can happen, moves to one marked copy of
the state (forgetting the CI result of each task that is not running, at its last step or merging, and the
witness-only flags), and of the same module
without that move. The difference is the count of such states. Prints one line for each count and exits 1 when a count
with the reductions differs from the count without them. TLC runs only with MODELS_JAVA=1, in CI or in a build Job.
"""
import argparse
import os
import re
import sys

from report import HERE, Runner

CONFIGS = {
    'INFRA-1232-normal': ('import corpus_INFRA_1232_normal as C from "./corpus/INFRA-1232-normal"', '[C::PLAN]'),
    'ci_shape_1232_sample': ('import plans_ci_shape_1232_sample as F from "./plans/ci_shape_1232_sample"', 'F::PLANS'),
}
MODES = {'reduced': ('', 'false'), 'unreduced': ('reduction-r1', 'true')}


def write_module(name, config, text, mode, marked):
    imp, plans = CONFIGS[config]
    drop, flags = MODES[mode]
    lines = [f'module {name} {{',
             f'  {imp}',
             f'  import workflow(PLANS = {plans}, TEXTS = Set("{text}"), SETUPS = [], DROP = "{drop}", FOCUS = "",',
             '    REDUCE = true, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0,',
             f'    DEFECTS = 0, WITNESS_FLAGS = {flags}) as wf from "./workflow"',
             '  var fin: bool',
             "  action init = all { wf::init, fin' = false }"]
    if marked:
        lines += ["  action step = if (wf::workEnabled(wf::state)) all { wf::step, fin' = false }",
                  "    else all { wf::state' = {",
                  "      val forgot = wf::state.with(\"ci\", wf::state.info.tasks.mapBy(t =>",
                  '        if (wf::started(wf::state, t)) wf::state.ci.get(t) else "none"))',
                  '        .with("tookHead", false).with("joinedReturn", false).with("nextChanged", false)',
                  '      forgot.with("measured", wf::measure(forgot)) },',
                  "      wf::viol' = wf::viol, fin' = true }"]
    else:
        lines += ["  action step = all { wf::step, fin' = false }"]
    (HERE / f'{name}.qnt').write_text('\n'.join(lines + ['}', '']))


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    parser.add_argument('--budget', type=int, default=1800)
    args = parser.parse_args()
    if os.environ.get('MODELS_JAVA') != '1':
        print('deadends.py runs TLC: set MODELS_JAVA=1 only in CI or in a build Job (tests/models/README.md)')
        return 3
    runner = Runner(args.budget, 1, 1)
    differ = False
    try:
        for config in CONFIGS:
            for text in ('approved', 'variant'):
                counts = {}
                for mode in MODES:
                    sizes = {}
                    for marked in (True, False):
                        name = f"deadends_{re.sub(r'[^A-Za-z0-9]', '_', config)}_{text}_{mode}_{int(marked)}"
                        write_module(name, config, text, mode, marked)
                        verdict, secs, states, _ = runner.tlc(name, ['--no-invariant'])
                        (HERE / f'{name}.qnt').unlink()
                        sizes[marked] = int(states.replace(',', '')) if verdict == 'holds' and states else None
                        print(f'{config} {text} {mode} marked={marked}: {verdict}, {states} distinct states, '
                              f'{secs:.0f} s', flush=True)
                    counts[mode] = (sizes[True] - sizes[False]) if None not in sizes.values() else None
                    print(f'{config} {text} {mode}: {counts[mode]} states where no work can happen', flush=True)
                same = counts['reduced'] is not None and counts['reduced'] == counts['unreduced']
                differ = differ or not same
                print(f"{config} {text}: {'equal' if same else 'NOT EQUAL'}", flush=True)
    finally:
        runner.config.unlink(missing_ok=True)
    return 1 if differ else 0


if __name__ == '__main__':
    sys.exit(main())
