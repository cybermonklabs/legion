"""Count the states where no work can happen, with the reductions R1 and R2 and without them.

    MODELS_JAVA=1 python3 tests/models/plan-workflow/gen/deadends.py [--budget SECONDS]

R1 (a CI pass that no CI failure can follow lands at the task's last step) and R2 (the witness-only flags behind
`WITNESS_FLAGS`) are sound only if they keep every state where no work can happen: each property that the model
checks fails at such a state or carries into one (README.md, "Reductions"). A run with R1 and R2 on is a run of the
model with both off, so its states where no work can happen are a subset of that model's; equal counts mean equal
sets. For INFRA-1232 normal and for the plans of `plans/ci_shape_1232_sample.qnt`, each text, with one failed report
for each step and every other bound 0, TLC counts the distinct states of a module whose step, where no work can
happen, moves to one marked copy of the state (forgetting the CI result of each task that is not running, at its last
step or merging, and the witness-only flags), and of the same module without that move. The difference is the count
of such states. Prints one line for each count and exits 1 when a count with the reductions differs from the count
without them or a TLC run gives no count. TLC runs only with MODELS_JAVA=1, in CI or in a build Job.
"""
import argparse
import os
import sys

from report import HERE, TEXTS, Runner, module_name, plan_entry, workflow_import

CONFIGS = {
    'INFRA-1232-normal': ('import corpus_INFRA_1232_normal as C from "./corpus/INFRA-1232-normal"', '[C::PLAN]'),
    'ci_shape_1232_sample': ('import plans_ci_shape_1232_sample as F from "./plans/ci_shape_1232_sample"', 'F::PLANS'),
}
# DROP and WITNESS_FLAGS: "reduction-r1" turns R1 off, true turns R2 off.
MODES = {'R1 and R2 on': ('', 'false'), 'R1 and R2 off': ('reduction-r1', 'true')}


def write_module(name, config, text, mode, marked):
    imp, plans = CONFIGS[config]
    drop, flags = MODES[mode]
    lines = [f'module {name} {{',
             f'  {imp}',
             *workflow_import(plans, text, drop, flags),
             '  var marked: bool',
             "  action init = all { wf::init, marked' = false }"]
    if marked:
        lines += ["  action step = if (wf::workEnabled(wf::state)) all { wf::step, marked' = false }",
                  "    else all { wf::state' = {",
                  "      val forgot = wf::state.with(\"ci\", wf::state.info.tasks.mapBy(t =>",
                  '        if (wf::started(wf::state, t)) wf::state.ci.get(t) else "none"))',
                  '        .with("tookHead", false).with("joinedReturn", false).with("nextChanged", false)',
                  '      forgot.with("measured", wf::measure(forgot)) },',
                  "      wf::viol' = wf::viol, marked' = true }"]
    else:
        lines += ["  action step = all { wf::step, marked' = false }"]
    (HERE / f'{name}.qnt').write_text('\n'.join(lines + ['}', '']))


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    parser.add_argument('--budget', type=int, default=1800)
    args = parser.parse_args()
    if os.environ.get('MODELS_JAVA') != '1':
        print('deadends.py runs TLC: set MODELS_JAVA=1 only in CI or in a build Job (tests/models/README.md)')
        return 3
    runner = Runner(plan_entry(), args.budget)
    differ = False
    try:
        for config in CONFIGS:
            for text in TEXTS:
                counts = {}
                for mode in MODES:
                    sizes = {}
                    for marked in (True, False):
                        name = f'deadends_{module_name(config)}_{text}_{module_name(mode)}_{int(marked)}'
                        try:
                            write_module(name, config, text, mode, marked)
                            verdict, secs, states, _ = runner.tlc(name, ['--no-invariant'])
                        finally:
                            (HERE / f'{name}.qnt').unlink(missing_ok=True)
                        sizes[marked] = int(states.replace(',', '')) if verdict == 'holds' and states else None
                        print(f'{config} {text} {mode} marked={marked}: {verdict}, {states} distinct states, '
                              f'{secs:.0f} s', flush=True)
                    counts[mode] = (sizes[True] - sizes[False]) if None not in sizes.values() else None
                    print(f'{config} {text} {mode}: {counts[mode]} states where no work can happen', flush=True)
                on, off = counts.values()
                same = on is not None and on == off
                differ = differ or not same
                print(f"{config} {text}: {'equal' if same else 'NOT EQUAL'}", flush=True)
    finally:
        runner.config.unlink(missing_ok=True)
    return 1 if differ else 0


if __name__ == '__main__':
    sys.exit(main())
