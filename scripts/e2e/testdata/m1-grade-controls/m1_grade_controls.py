#!/usr/bin/env python3
"""One arm of the launcher's budget-owner controls on a GitHub-hosted runner. A diagnostic, never merged.

The controls are private overlays. go's -overlay lays one control file and one observation edit over
a tree's own test files, the same control bytes at the base and at the head. A control parent runs
one selected original test in a child, forces that test's one budget read to fail, and reads whether
what the test had acquired was ended by the test's own end: at the base the parent fails by name
(missing ownership), at the head it passes (owned). The fourteen variants of this round make a
PID namespace through the tests' own `sudo -n unshare`, which takes a full kernel and passwordless
sudo, and that is why they run here.

This file runs one arm, the base (B) or the head (F), which arm.json beside it names, and nothing
else: no retry, no other test, no service. In the frozen order it makes

  B  42 control observations: each of the 14 variants compiled once with its overlay, then run 1, 2, 3;
  F  the same 42 at the head, and then the 5 ordinary roots of the round once each, from the
     head's own test binary, compiled with no overlay.

What it reuses, unchanged. m1_frozen_producer.py and m1_frozen_runner.py hold the frozen producer's
and its step runner's own text for every step and every judgement: the step with its session and
lost-child accounting, the overlay with both sides absolute, the compile, the precompiled run through
`go tool test2json`, the replay of the run's native stream through forced-go.sh v3, the reading of
the parent's events, of the child's output and of the child's ownership events, and the ordinary
root's reading. frozen-provenance.json pins each segment, and this file holds both modules to it
before it imports them. controls/ holds the frozen manifest's projection for this arm, with each
overlay and each instrumented source at the SHA-256 the manifest pins.

What is this file's own, because a hosted runner has no pod, no object storage and no staged
archive: the binding of the checkout to the pinned commit and tree (bind_checkout), the children's
environment (prepare_environment), the probes, the steps around one observation (observe, the
frozen producer's in its order, with a record where the producer stored a receipt), the record
itself (persist) and the tally (finish). It starts no PostgreSQL and no NATS server and hands the
children no address of one: the selected tests and the controls name neither.

Binding. The checkout's commit must be one commit whose only parent is the pinned commit, and its
tree, without the paths this diagnostic adds and with the proof list at its pinned blob, must
rebuild the pinned tree. Every file on disk must be the blob that tree lists. Any difference stops
the run before its first step.

Judgement, the frozen producer's. EXPECTED is every premise in place and the verdict the manifest
declares for this tree: at B the parent's native exit is 1 with `M1 missing ownership: `, and
forced-go.sh v3 gives 1; at F the native exit is 0 with `M1CONTROL verdict=owned`, and v3 gives 0.
EXPECTED at B is therefore a failing run, read as the failure the control predicts, never a pass.
CONTRARY is every premise in place with the other verdict. Anything else is UNKNOWN: a skip, a build
or setup failure, an alarm, a lost child process, a wrong frame, a missing record. An observation
that is not EXPECTED (or PASS for an ordinary root) is recorded and then stops the run: no later
observation starts, and none is run again.

Evidence, all under the evidence directory, written as the run goes:
  context.json         the arm, the checkout's binding, the tools, the children's environment, the
                       hashes of the manifest, of every control file, of forced-go.sh and of the
                       frozen segments, and the plan; written before the first step
  raw/<step>/          each step's stdout.log, stderr.log and record.json (argv, working directory,
                       added environment, exit, wall time, lost children)
  evidence/<key>/      a control run's own files: the child's record and output, its ownership
                       events, native-stream.log (the run's stdout then stderr, byte for byte) and
                       classification.json
  overlays/<arm>/      each overlay as go was handed it
  observations/<key>.json  one record per observation and per setup or compile step, with the
                       SHA-256 of each file above that belongs to it
  ledger.jsonl         one line per record, in order, each naming the record before it
  summary.json         the tally: every planned observation of this arm by its record, read back
                       and held to its hashes, and the verdict; written last
These are files of a CI run. Nothing here is a storage receipt, and a passing run is this arm's
runs read, not credit for the candidate: that needs both arms' logs read by a person or a role.

Exit: 0 only when every planned observation of this arm has a verified record of its expected
outcome, with no error and no signal; 1 for a contrary or failed observation; 2 otherwise.

Usage: m1_grade_controls.py --root <checkout> --evidence <directory> --work <new directory>
       m1_grade_controls.py --root <checkout> --plan [--checkout]
--plan binds the controls, prints the plan and runs nothing; with --checkout it binds the checkout
too, which needs the diagnostic committed.
"""

import argparse
import hashlib
import importlib
import json
import os
import platform
import pwd
import shutil
import signal
import stat
import subprocess
import sys
import traceback
from pathlib import Path, PurePosixPath

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent


def load_frozen():
    """Holds the two modules of verbatim frozen segments to frozen-provenance.json, file by file and
    segment by segment, and only then imports them."""
    try:
        stated = json.loads((HERE / 'frozen-provenance.json').read_text(encoding='utf-8'))
        for name, info in stated['modules'].items():
            data = (HERE / name).read_bytes()
            if len(data) != info['bytes'] or hashlib.sha256(data).hexdigest() != info['sha256']:
                raise ValueError(f'{name} is not the bytes frozen-provenance.json pins')
            lines = data.split(b'\n')
            for segment in info['segments']:
                first, last = segment['lines']
                text = b'\n'.join(lines[first - 1:last]) + b'\n'
                if hashlib.sha256(text).hexdigest() != segment['sha256']:
                    raise ValueError(f"{name}: the segment {segment['name']} is not its pinned text")
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f'FINAL UNKNOWN: the frozen segments are not their pinned bytes: {type(error).__name__}: {error}', flush=True)
        raise SystemExit(2)
    sys.path.insert(0, str(HERE))
    return importlib.import_module('m1_frozen_runner'), importlib.import_module('m1_frozen_producer'), stated


m2, frozen, PROVENANCE = load_frozen()
from m1_frozen_producer import (  # noqa: E402
    COMMIT, CONTRARY, EVENT_FIELDS, FAIL, FORCED_GO, GO_VERSION, GOOD, HOLD, INTERRUPTED, MISSING, NOT_RUN, OBSERVING,
    OWNED, PASS, RUNS, STOP, TREES, UNKNOWN, Interrupted, Persistence, Stop, Unknown, compare, encode_json, file_info,
    git_object_id, parse_lstree, sha256_bytes, sha256_file, tree_id, utc)

SCHEMA = 'm1-grade-ci/1'
CONTEXT_SCHEMA = 'm1-grade-ci-context/1'
RECORD_SCHEMA = 'm1-grade-ci-record/1'
LEDGER_SCHEMA = 'm1-grade-ci-ledger/1'
SUMMARY_SCHEMA = 'm1-grade-ci-summary/1'
PROJECTION_SCHEMA = 'm1-grade-ci-projection/1'
ARM_SCHEMA = 'm1-grade-ci-arm/1'
SURFACE = 'grade'
SIDES = {'B': 'b', 'F': 'f'}
# The grade surface's share of the round of review 6283807630: its variants and roots by name.
GRADE_VARIANTS = ('drain193-left-around-a-held-child', 'drain206-left-around-a-held-child', 'orphan287-drains-pass',
                  'orphan287-orphan-reapers-pass', 'orphan299-drains-pass', 'orphan299-orphan-reapers-pass',
                  'reaper1317-spares-every-managers-generation', 'zombie1308-first-of-the-loop',
                  'zombie1372-orphan-reapers-pass', 'zombie1372-drains-pass', 'zombie1373-orphan-reapers-pass',
                  'zombie1373-drains-pass', 'zombie1418-controller-drain', 'zombie1419-controller-drain')
GRADE_ROOTS = ('TestTheControllerPodsDrainLeavesARunningHeldChildToFinish', 'TestTheGuardsReapTakesAnOrphanOfAHeldChildsGroup',
               'TestTheReaperSparesEveryManagersGenerationAndReapsTheRest', 'TestTheGuardsReapLeavesItsChildrenToTheirWaits',
               'TestTheControllerPodsDrainLeavesTheGuardsChildrenToTheirWaits')
ROUND = 'review-6283807630'
GRADE = {'variants': len(GRADE_VARIANTS), 'ordinary_roots': len(GRADE_ROOTS)}
# A row of the tally that belongs to the other arm's run.
OTHER_ARM = 'OTHER-ARM'
# The three settings both frozen Jobs gave their steps. The frozen step runner reads them from its
# Job's environment; a hosted run has no such Job, so they are stated here.
JOB_SETTINGS = {'GOFLAGS': '-p=1', 'GOGC': '50', 'GOMAXPROCS': '2'}
PUBLIC_GOPROXY = 'https://proxy.golang.org,direct'
# What a child inherits of the runner's own environment, by name and only where it is set, as the
# frozen producer inherits of its pod's: none of these holds a credential.
ALLOWED = ('LANG', 'LC_ALL', 'LC_CTYPE', 'TZ', 'USER', 'LOGNAME', 'SHELL')
# The toolchain files whose hashes the frozen support module records.
TOOLCHAIN_FILES = ('VERSION', 'go.env', 'bin/go', 'pkg/tool/linux_amd64/compile', 'pkg/tool/linux_amd64/link',
                   'pkg/tool/linux_amd64/asm', 'pkg/tool/linux_amd64/vet', 'pkg/tool/linux_amd64/cgo',
                   'src/cmd/go/internal/envcmd/env.go', 'src/cmd/go/internal/work/exec.go',
                   'src/cmd/go/internal/cache/hash.go', 'src/cmd/go/internal/cache/cache.go')
# What the selected tests and forced-go.sh start by name: the tests' /bin/sh, sleep and setsid, the
# PID-1 children's sudo, unshare and env, the fixtures' git, and forced-go.sh's bash and python3.
TOOLS = ('bash', 'git', 'sh', 'sleep', 'python3', 'sudo', 'unshare', 'env', 'setsid')
# The run's budget in seconds. The frozen step runner keeps 600 of them for the end and starts no
# step once the rest is spent: 125 minutes, inside the 150 the row of .github/e2e-scripts.json allows.
DEFAULT_BUDGET = 8100
# What this run makes in the evidence directory, which must hold none of them beforehand.
OWN_NAMES = ('context.json', 'ledger.jsonl', 'summary.json', 'terminal-stop.json', 'raw', 'evidence', 'overlays',
             'observations')
# The run's public identity, where a GitHub runner sets it.
IDENTITY = ('GITHUB_REPOSITORY', 'GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT', 'GITHUB_RUN_NUMBER', 'GITHUB_WORKFLOW',
            'GITHUB_WORKFLOW_REF', 'GITHUB_WORKFLOW_SHA', 'GITHUB_JOB', 'GITHUB_EVENT_NAME', 'GITHUB_REF', 'GITHUB_SHA',
            'RUNNER_NAME', 'RUNNER_OS', 'RUNNER_ARCH', 'ImageOS', 'ImageVersion')


class GradeCI(frozen.FrozenM1):
    def __init__(self, checkout, evidence, work, budget):
        self.checkout, self.out, self.work, self.budget = checkout, evidence, work, budget
        # The frozen methods read these two. A hosted run has no storage module, and says so: the
        # frozen safe() skips a support module that is None.
        self.support, self.m2 = None, m2
        self.surface = SURFACE
        self.signals, self.held, self.signal_log, self.finishing = STOP, None, [], False
        self.arm = self.pin = self.manifest = self.controls = self.forced_go = self.trees = None
        self.go = self.child_path = self.context_pin = self.last_record = None
        self.primaries, self.items, self.records, self.carried, self.interrupted_records = [], {}, {}, {}, {}
        self.variants, self.roots, self.ordinary_binaries = {}, {}, {}
        self.ledger, self.verdict_errors = 0, 0
        # The frozen step runner appends each step to its own record: it is this run's record.
        self.record = m2.record
        self.record.update({
            'schema': SCHEMA, 'verdict': 'unknown', 'reason': 'the run has not completed', 'started_at': utc(),
            'steps': [], 'errors': [], 'observations': [], 'retries': 0,
            'identity': {name: os.environ.get(name) for name in IDENTITY},
        })

    def support_key(self, *parts):
        return '.'.join(('support', self.surface, 'ci') + parts)

    def relative(self, path):
        return Path(path).relative_to(self.checkout).as_posix()

    # ----- signals -----

    def interrupted(self, signum, _frame):
        """The SIGTERM and SIGINT handler: the frozen producer's, without its last state, which
        stands for a stored index a hosted run does not have. Every signal is recorded. While an
        ended observation's record is written the first signal is held, and the frozen release()
        acts on it; otherwise the signal stops the run, and during an observation it starts the hold."""
        self.signal_log.append({'signal': signum, 'at': utc(), 'state': self.signals, 'finishing': self.finishing})
        if self.signals == HOLD:
            if self.held is None:
                self.held = signum
            if self.finishing:
                self.record['errors'].append({'phase': 'finish', 'at': utc(),
                                              'error': f'received signal {signum} while the run ended'})
            return
        if self.signals == OBSERVING:
            self.signals = HOLD
        raise Interrupted(f'received signal {signum}')

    # ----- the system and the work root -----

    def check_system(self):
        uname = platform.uname()
        os_release = {}
        try:
            for line in Path('/etc/os-release').read_text().splitlines():
                name, found, value = line.partition('=')
                if found:
                    os_release[name] = value.strip('"')
        except OSError:
            pass
        self.record['system'] = {
            'uname': dict(zip(('system', 'node', 'release', 'version', 'machine'), uname[:5])),
            'python': platform.python_version(), 'python_executable': sys.executable, 'cpu_count': os.cpu_count(),
            'uid': os.getuid(), 'euid': os.geteuid(), 'gid': os.getgid(), 'pid': os.getpid(), 'os_release': os_release}
        if uname.system != 'Linux':
            raise Unknown('the controls run only on Linux')
        if 'gvisor' in uname.release.lower():
            raise Unknown('the grade controls make PID namespaces of their own, which takes a full kernel, and this kernel is gVisor')
        if os.geteuid() == 0:
            raise Unknown('the run is root: the controls take root only through their own sudo, and their tests start as another user')
        if sys.version_info < (3, 11):
            raise Unknown('Python 3.11 or later is required')

    def make_root(self):
        root = self.work
        if not root.is_absolute() or os.path.lexists(root):
            raise Unknown(f'{root} is not absolute or already exists: this run writes its work only into a directory it makes')
        if not self.out.is_absolute() or not self.out.is_dir():
            raise Unknown(f'{self.out} is not an absolute path of a directory: the evidence directory must exist')
        taken = [name for name in OWN_NAMES if os.path.lexists(self.out / name)]
        if taken:
            raise Unknown(f'the evidence directory already holds {taken}: this run writes only what it makes')
        # The frozen step runner reads these names when it is called, so its steps and their output
        # land under this run's own directories.
        m2.ROOT = root
        m2.INPUTS, m2.BIN, m2.OUT = root / 'in', root / 'bin', self.out
        m2.RAW, m2.OV = m2.OUT / 'raw', m2.OUT / 'overlays'
        for path in (root, m2.BIN, m2.RAW, m2.OV, m2.OUT / 'evidence', m2.OUT / 'observations'):
            path.mkdir(parents=True)
        m2.BUDGET = float(self.budget)
        self.record['work_root'] = str(root)
        self.record['budget_seconds'] = self.budget

    # ----- the controls -----

    def bind_controls(self):
        try:
            pin = json.loads((HERE / 'arm.json').read_text(encoding='utf-8'))
            path = HERE / 'controls' / 'manifest.json'
            manifest = json.loads(path.read_text(encoding='utf-8'))
        except (OSError, ValueError) as error:
            raise Unknown('the arm pin or the projected manifest cannot be read: ' + type(error).__name__)
        if not isinstance(pin, dict) or pin.get('schema') != ARM_SCHEMA or pin.get('arm') not in SIDES:
            raise Unknown('arm.json names no arm')
        if not isinstance(manifest, dict):
            raise Unknown('the projected manifest is no object')
        if HERE != self.checkout / str(pin.get('directory')):
            raise Unknown(f'this file is not in {pin.get("directory")} of the checkout')
        self.arm, self.pin, self.controls, self.manifest = pin['arm'], pin, HERE / 'controls', manifest
        self.record['arm'] = pin
        self.record['manifest'] = {'path': self.relative(path), **file_info(path), 'schema': manifest.get('schema'),
                                   'projected_from': manifest.get('projected_from')}
        self.check_manifest()
        try:
            self.bind_backing()
            self.forced_go = HERE / 'forced-go.sh'
            found = file_info(self.forced_go)
        except (OSError, ValueError) as error:
            raise Unknown('a control file cannot be read: ' + type(error).__name__)
        if found != {'sha256': FORCED_GO['sha256'], 'size': FORCED_GO['bytes']} or self.forced_go.is_symlink():
            raise Unknown("forced-go.sh is not v3's bytes")
        self.record['forced_go'] = dict(FORCED_GO, path=self.relative(self.forced_go))
        adapter = {}
        for path in (Path(__file__).resolve(), HERE / 'arm.json', HERE / 'frozen-provenance.json',
                     self.checkout / pin['script']):
            adapter[self.relative(path)] = file_info(path) if path.is_file() else None
        self.record['adapter'] = adapter
        self.record['frozen'] = {
            'origins': PROVENANCE['origins'],
            'modules': {name: {'sha256': info['sha256'], 'bytes': info['bytes'], 'segments': len(info['segments'])}
                        for name, info in PROVENANCE['modules'].items()}}

    def check_manifest(self):
        manifest, arm, pin, problems = self.manifest, self.arm, self.pin, []
        if manifest.get('schema') != PROJECTION_SCHEMA:
            problems.append('the manifest is not ' + PROJECTION_SCHEMA)
        if manifest.get('arm') != arm:
            problems.append("the manifest is another arm's projection")
        pins = manifest.get('pins') or {}
        if pins.get('forced_go') != FORCED_GO:
            problems.append('the manifest does not pin forced-go.sh v3 by its bytes')
        if (pins.get('go') or {}).get('version') != GO_VERSION:
            problems.append('the manifest does not pin ' + GO_VERSION)
        side = pins.get(SIDES[arm]) or {}
        tree = (manifest.get('trees') or {}).get(arm) or {}
        if COMMIT.fullmatch(str(pin.get('commit'))) is None or COMMIT.fullmatch(str(pin.get('tree'))) is None:
            problems.append('arm.json does not pin its arm by a commit and a tree')
        if any(held.get(key) != pin.get(key) for held in (side, tree) for key in ('commit', 'tree')):
            problems.append('arm.json, the manifest\'s pin and the tree its anchors were derived from are not one commit and tree')
        if set(manifest.get('trees') or {}) != {arm}:
            problems.append('the manifest binds another tree than this arm\'s')
        problems += self.check_lineage(pins)
        problems += self.recompute_population(manifest)
        if (manifest.get('events') or {}).get('fields') != EVENT_FIELDS:
            problems.append('the manifest names other event fields than the frozen reader holds')
        if problems:
            raise Unknown('; '.join(problems))
        self.record['pins'] = pins

    def recompute_population(self, manifest):
        """The grade surface's population, counted again from the manifest's own variants and roots, as
        the frozen producer counts its round: exactly the 14 variants of GRADE_VARIANTS, each planned at
        exactly {B, F} x {1, 2, 3} and bound here at this arm's tree alone, with the verdict the plan
        expects of it; exactly the 5 ordinary roots of GRADE_ROOTS, each once at F; the manifest's scope
        naming the round; and the order, each variant's runs 1 to 3 with B before F, then the roots."""
        problems, arm = [], self.arm
        variants, roots = manifest.get('variants'), manifest.get('ordinary_roots')
        if not isinstance(variants, list) or not isinstance(roots, list):
            return ['the manifest holds no list of variants and roots']
        registered = manifest.get('base_registers_the_consumers_stop')
        ids, order = set(), []
        for entry in variants:
            ident = entry.get('id') if isinstance(entry, dict) else None
            if not isinstance(ident, str) or ident in ids or entry.get('surface') != SURFACE:
                problems.append(f'the variant {ident!r} is repeated, unnamed or of another surface')
                continue
            ids.add(ident)
            wanted = [{'observation': f'control.{ident}.{tree}.run{run}', 'tree': tree, 'run': run} for run in RUNS for tree in TREES]
            if entry.get('observations') != wanted or set(entry.get('trees') or {}) != {arm}:
                problems.append(f'{ident} is not planned at exactly {{B, F}} x {{1, 2, 3}} and bound at {arm} alone')
            verdict = (((entry.get('trees') or {}).get(arm) or {}).get('expected') or {}).get('verdict')
            plan = MISSING if arm == 'B' and not (registered is True and entry.get('package') == 'intake') else OWNED
            if verdict != plan:
                problems.append(f'{ident} at {arm} expects {verdict!r}, and the plan expects {plan}')
            order += [item['observation'] for item in wanted]
        names = set()
        for root in roots:
            name = root.get('root') if isinstance(root, dict) else None
            if (not isinstance(name, str) or name in names or root.get('observation') != f'ordinary.{name}'
                    or root.get('surface') != SURFACE or root.get('tree') != 'F'):
                problems.append(f'the ordinary root {name!r} is repeated, unnamed, keyed otherwise or not the surface\'s at F')
                continue
            names.add(name)
            order.append(root['observation'])
        counted = {'variants': len(ids), 'ordinary_roots': len(names)}
        stated = manifest.get('counts') or {}
        if counted != GRADE or counted != {'variants': (stated.get('variants_by_surface') or {}).get(SURFACE),
                                           'ordinary_roots': (stated.get('ordinary_by_surface') or {}).get(SURFACE)}:
            problems.append('the manifest\'s own variants and roots count ' + json.dumps(counted, sort_keys=True)
                            + ', and the grade surface holds ' + json.dumps(GRADE, sort_keys=True))
        if ids != set(GRADE_VARIANTS) or names != set(GRADE_ROOTS) or (manifest.get('scope') or {}).get('round') != ROUND:
            problems.append(f'the manifest\'s variants and roots are not the grade surface\'s share of the round {ROUND}')
        if manifest.get('order') != order:
            problems.append('the manifest\'s order is not each variant\'s runs 1 to 3, B before F, then the roots')
        self.record['population'] = dict(counted, control_observations_of_the_surface=len(ids) * len(TREES) * len(RUNS),
                                         control_observations_of_this_arm=len(ids) * len(RUNS),
                                         ordinary_roots_of_this_arm=len(names) if arm == 'F' else 0)
        return problems

    @staticmethod
    def check_lineage(pins):
        """B is one of F's parents, or pins.f.lineage is the first-parent chain from F down to the merge
        whose parents hold B: each commit but the last has one parent, the next of the chain, only the
        last holds B, and the chain begins at F with F's parents. The private producer holds each of
        those commits to its raw object; this run binds its own checkout to F."""
        b, f = (pins.get('b') or {}).get('commit'), pins.get('f') or {}
        chain = f.get('lineage')
        if b in (f.get('parents') or []):
            return [] if chain is None else ['the manifest names a lineage of F, and B is one of its parents']
        if not isinstance(chain, list) or len(chain) < 2:
            return ["the manifest's B is not a parent of its F, and it names no lineage of F down to B's merge"]
        problems = []
        for index, link in enumerate(chain):
            parents = link.get('parents') if isinstance(link, dict) else None
            if (not isinstance(link, dict) or set(link) != {'commit', 'parents'} or COMMIT.fullmatch(str(link['commit'])) is None
                    or not isinstance(parents, list) or not parents or any(COMMIT.fullmatch(str(p)) is None for p in parents)):
                return [f'the lineage of F, at {index}, is not a commit and its parents']
            last = index == len(chain) - 1
            if not last and parents != [chain[index + 1].get('commit') if isinstance(chain[index + 1], dict) else None]:
                problems.append(f'the lineage of F, at {index}, does not have the next commit of the chain as its one parent')
            if (b in parents) != last:
                problems.append("B is not among the parents of the lineage's last commit alone")
        if chain[0].get('commit') != f.get('commit') or chain[0].get('parents') != f.get('parents'):
            problems.append("the lineage of F does not begin at F with F's parents")
        return problems

    def bind_backing(self):
        """Every file an overlay reads, and each overlay, is the manifest's, and the control directory
        holds no other file."""
        arm, controls, checked = self.arm, self.controls, {}
        wanted = {'manifest.json', 'projection.json', 'd-w-derivation.json'}
        for entry in self.manifest['variants']:
            bound = entry['trees'][arm]
            names = [bound['overlay']['path']] + [item['backing'] for item in bound['replace'].values()]
            if any(PurePosixPath(name).is_absolute() or '..' in PurePosixPath(name).parts for name in names):
                raise Unknown(f'the manifest names a control file of {entry["id"]} outside the control directory')
            overlay = controls / bound['overlay']['path']
            if sha256_file(overlay) != bound['overlay']['sha256']:
                raise Unknown(f'the overlay of {entry["id"]} at {arm} is not its pinned bytes')
            stated = json.loads(overlay.read_text(encoding='utf-8')).get('Replace')
            if stated != {path: item['backing'] for path, item in bound['replace'].items()}:
                raise Unknown(f'the overlay of {entry["id"]} at {arm} is not the manifest\'s replacements')
            for item in bound['replace'].values():
                if item['backing'] not in checked:
                    checked[item['backing']] = sha256_file(controls / item['backing'])
                if checked[item['backing']] != item['sha256']:
                    raise Unknown(f'{item["backing"]} is not its pinned bytes')
            wanted.update(names)
        if json.loads((controls / 'd-w-derivation.json').read_text(encoding='utf-8')) != self.manifest.get('d_w_derivation'):
            raise Unknown('d-w-derivation.json is not the manifest\'s derivation')
        held = {path.relative_to(controls).as_posix() for path in controls.rglob('*') if path.is_symlink() or not path.is_dir()}
        linked = sorted(path.relative_to(controls).as_posix() for path in controls.rglob('*') if path.is_symlink())
        if held != wanted or linked:
            raise Unknown(f'the control directory is not the files the manifest names: {sorted(held ^ wanted)[:10]} {linked[:10]}')
        self.record['control_files'] = {'source_files': len(checked), 'overlays': len(self.manifest['variants']),
                                        'files': {name: file_info(controls / name) for name in sorted(wanted)}}

    # ----- the checkout -----

    def git(self, *args):
        done = subprocess.run(['git', '-C', str(self.checkout)] + list(args), stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, check=False)
        if done.returncode != 0:
            raise Unknown(f'git {args[0]} did not hold in the checkout: exit {done.returncode}')
        return done.stdout

    def disk_entries(self):
        """The frozen producer's disk_entries over the checkout, without the directories a checkout
        holds beyond its tree: .git, a colocated clone's .jj, and this run's evidence directory where it
        is inside the checkout."""
        root = str(self.checkout)
        skip = {os.path.join(root, '.git'), os.path.join(root, '.jj')}
        if self.out.is_relative_to(self.checkout):
            skip.add(str(self.out))
        found, directories = {}, set()
        for dirpath, dirnames, filenames in os.walk(root):
            dirnames[:] = [name for name in dirnames if os.path.join(dirpath, name) not in skip]
            directories.add(os.path.relpath(dirpath, root))
            names = [name for name in filenames if os.path.join(dirpath, name) not in skip]
            for name in list(dirnames):
                if os.path.islink(os.path.join(dirpath, name)):
                    dirnames.remove(name)
                    names.append(name)
            for name in names:
                path = os.path.join(dirpath, name)
                details = os.lstat(path)
                if stat.S_ISLNK(details.st_mode):
                    entry = ('120000', git_object_id(b'blob', os.fsencode(os.readlink(path))))
                elif stat.S_ISREG(details.st_mode):
                    with open(path, 'rb') as stream:
                        entry = ('100755' if details.st_mode & 0o111 else '100644', git_object_id(b'blob', stream.read()))
                else:
                    entry = ('neither-file-nor-symlink', '')
                found[os.path.relpath(path, root)] = entry
        return found, directories

    def bind_checkout(self):
        """The checkout is one commit on the pinned commit; its tree, without the paths this
        diagnostic adds and with the proof list at its pinned blob, is the pinned tree; every file
        on disk is the blob that tree lists; and the files the manifest's anchors were derived from
        are the manifest's."""
        pin, root, arm = self.pin, self.checkout, self.arm
        head = self.git('rev-parse', 'HEAD').decode('ascii', 'replace').strip()
        raw = self.git('cat-file', 'commit', 'HEAD')
        header = raw.partition(b'\n\n')[0].split(b'\n')
        trees = [line[5:].decode('ascii', 'replace') for line in header if line.startswith(b'tree ')]
        parents = [line[7:].decode('ascii', 'replace') for line in header if line.startswith(b'parent ')]
        bound = {'commit': pin['commit'], 'tree': pin['tree'],
                 'checkout': {'head': head, 'object_id': git_object_id(b'commit', raw), 'trees': trees, 'parents': parents,
                              'github_sha': os.environ.get('GITHUB_SHA')}}
        self.record['trees'] = {arm: bound}
        if bound['checkout']['object_id'] != head or len(trees) != 1:
            raise Unknown("the checkout's raw commit object is not its HEAD, or names no single tree")
        if os.environ.get('GITHUB_SHA') not in (None, '', head):
            raise Unknown("the checkout's HEAD is not the commit this run was started for (GITHUB_SHA)")
        if parents != [pin['commit']]:
            raise Unknown(f"the checkout's commit has the parents {parents}, and this arm runs one commit whose only parent is "
                          f"{pin['commit']}")
        entries = parse_lstree(self.git('ls-tree', '-r', '-z', '--full-tree', 'HEAD'))
        if tree_id(entries) != trees[0]:
            raise Unknown("the tree listing does not rebuild the checkout commit's tree")
        script, directory = pin['script'].encode('utf-8'), pin['directory'].encode('utf-8') + b'/'
        registry = pin['registry']['path'].encode('utf-8')
        added = {path for path in entries if path == script or path.startswith(directory)}
        source = {path: entry for path, entry in entries.items() if path not in added}
        held = source.get(registry)
        if script not in entries or held is None or held[1] != 'blob':
            raise Unknown("the checkout's tree lacks the diagnostic's script or the proof list")
        source[registry] = (held[0], held[1], pin['registry']['blob'])
        rebuilt = tree_id(source)
        bound['tree_listing'] = {'entries': len(entries), 'diagnostic_paths': len(added), 'rebuilt_tree': rebuilt,
                                 'proof_list': {'path': pin['registry']['path'], 'checkout_blob': held[2],
                                                'pinned_blob': pin['registry']['blob']}}
        if rebuilt != pin['tree']:
            raise Unknown(f"the checkout's tree, without the diagnostic's paths and with the proof list at its pinned blob, "
                          f"rebuilds {rebuilt}, and {arm}'s tree is {pin['tree']}")
        blobs = {path.decode('utf-8', 'surrogateescape'): (mode, oid)
                 for path, (mode, kind, oid) in entries.items() if kind == 'blob'}
        gitlinks = sorted(path.decode('utf-8', 'surrogateescape')
                          for path, (_mode, kind, _oid) in entries.items() if kind == 'commit')
        found, directories = self.disk_entries()
        ancestors = {'.'} | set(gitlinks)
        for path in list(blobs) + gitlinks:
            ancestors.update(str(parent) for parent in PurePosixPath(path).parents)
        on_disk = compare(found, blobs)
        stray = sorted(directory for directory in directories if directory not in ancestors)
        on_disk.update(root=str(root), stray_directories=stray[:50])
        bound['checkout_files'] = on_disk
        if not on_disk['equal'] or stray:
            raise Unknown(f"the checkout on disk is not its commit's tree: {json.dumps(on_disk['counts'])}, "
                          f'{len(stray)} directories of no listed path')
        pinned = {}
        for relative, info in self.manifest['trees'][arm]['files'].items():
            listed = blobs.get(info['path'])
            if listed is None or listed[1] != info['git_blob'] or sha256_file(root / info['path']) != info['sha256']:
                raise Unknown(f'{info["path"]} at {arm} is not the file the manifest\'s anchors were derived from')
            pinned[relative] = info
        bound['manifest_files'] = pinned
        self.trees = {arm: root}
        print(f'{arm} VERIFIED {pin["commit"]} tree {pin["tree"]}: {len(blobs) - len(added)} files, and '
              f'{len(added)} of the diagnostic, at the checkout {head}', flush=True)

    # ----- tools and the children's environment -----

    def bind_tools(self):
        found = shutil.which('go')
        if found is None:
            raise Unknown('there is no go on PATH')
        self.go = Path(found).resolve()
        goroot = self.go.parent.parent
        try:
            version = (goroot / 'VERSION').read_text().split('\n', 1)[0]
        except OSError as error:
            raise Unknown('the installed Go has no VERSION file to read: ' + type(error).__name__)
        if version != GO_VERSION:
            raise Unknown(f'{goroot}/VERSION says {version!r}, want {GO_VERSION}')
        toolchain = {name: sha256_file(goroot / name) if (goroot / name).is_file() else None for name in TOOLCHAIN_FILES}
        self.child_path = str(self.go.parent) + ':' + os.environ.get('PATH', '')
        tools = {'go': {'path': found, 'realpath': str(self.go), **file_info(self.go), 'goroot': str(goroot),
                        'toolchain_sha256': toolchain}}
        for name in TOOLS:
            where = shutil.which(name, path=self.child_path)
            if where is None:
                raise Unknown(f'there is no {name} on PATH')
            real = Path(where).resolve()
            tools[name] = {'path': where, 'realpath': str(real), **file_info(real)}
        jj = shutil.which('jj', path=self.child_path)
        tools['jj'] = {'path': jj, 'realpath': str(Path(jj).resolve()), **file_info(Path(jj).resolve())} if jj else None
        interpreter = Path(sys.executable).resolve()
        tools['adapter_python'] = {'path': sys.executable, 'realpath': str(interpreter), **file_info(interpreter)}
        self.record['tools'] = tools

    def prepare_environment(self):
        """A child is given an explicit environment and none of the runner's: the frozen step
        runner's own settings, the frozen producer's, the runner's PATH and the variables ALLOWED
        names, and what a step names. The frozen runs also named a PostgreSQL and a NATS server of
        their own; this run starts neither, and names neither."""
        root = self.work
        dirs = {'TMPDIR': root / 't', 'HOME': root / 'home', 'GOCACHE': root / 'cache/go-build',
                'GOMODCACHE': root / 'cache/go-mod', 'GOPATH': root / 'cache/go-path',
                'BUN_INSTALL_CACHE_DIR': root / 'cache/bun', 'XDG_CACHE_HOME': root / 'cache/xdg',
                'XDG_CONFIG_HOME': root / 'config', 'XDG_STATE_HOME': root / 'state', 'XDG_DATA_HOME': root / 'data'}
        for path in dirs.values():
            path.mkdir(parents=True, exist_ok=True)
        env = {key: str(value) for key, value in dirs.items()}
        env.update(JOB_SETTINGS)
        env.update(GOTMPDIR=str(root / 't'), GOTOOLCHAIN='local', GOENV='off', GOTELEMETRY='off', GIT_TERMINAL_PROMPT='0')
        env.update(PATH=self.child_path, TMP=env['TMPDIR'], TEMP=env['TMPDIR'], GOPROXY=PUBLIC_GOPROXY, GOSUMDB='sum.golang.org')
        inherited = [name for name in ALLOWED if os.environ.get(name)]
        env.update({name: os.environ[name] for name in inherited})
        user = pwd.getpwuid(os.getuid()).pw_name
        env.setdefault('USER', user)
        env.setdefault('LOGNAME', user)
        m2.ENV.clear()
        m2.ENV.update(env)
        self.record['environment'] = {
            'child': env, 'inherited_from_the_runner': ['PATH (after the Go toolchain\'s bin)'] + inherited,
            'job_settings': JOB_SETTINGS,
            'not_named': ['LEGION_TEST_PG_DSN', 'LEGION_TEST_NATS_URL', 'LEGION_TEST_NATS_MONITOR_URL'],
            'made_by': "the frozen step runner's own keys but the three service addresses, then the frozen producer's "
                       'settings and the runner\'s nonsecret variables it names; a step adds only the variables its '
                       'record names',
            'sha256': sha256_bytes(encode_json(env))}

    # ----- the plan of this arm -----

    def plan(self):
        manifest, arm = self.manifest, self.arm
        variants = {item['observation']: (entry, item) for entry in manifest['variants'] for item in entry['observations']}
        roots = {root['observation']: root for root in manifest['ordinary_roots']}
        for key in manifest['order']:
            if key in variants:
                entry, item = variants[key]
                here = item['tree'] == arm
                planned = {'key': key, 'kind': 'control', 'surface': entry['surface'], 'variant': entry['id'],
                           'case': entry['case'], 'tree': item['tree'], 'run': item['run'], 'package': entry['package']}
                if here:
                    expected = entry['trees'][arm]['expected']
                    planned.update(expected=expected['verdict'], expected_label=expected.get('label'))
            else:
                root = roots[key]
                here = arm == 'F'
                planned = {'key': key, 'kind': 'ordinary', 'surface': root['surface'], 'root': root['root'], 'tree': 'F',
                           'package': root['package'], 'expected': 'pass'}
            planned.update(here=here, verdict=NOT_RUN if here else OTHER_ARM,
                           reasons=['not reached'] if here else ["the other arm's run holds it"])
            self.items[key] = planned
            if here:
                self.primaries.append(planned)
        self.variants = {entry['id']: entry for entry in manifest['variants']}
        self.roots = roots
        wanted = len(manifest['variants']) * len(RUNS) + (len(roots) if arm == 'F' else 0)
        if len(self.primaries) != wanted or len(self.items) != len(manifest['order']):
            raise Unknown(f'the plan holds {len(self.primaries)} observations of this arm, and the population holds {wanted}')
        self.record['planned'] = {'arm': arm, 'observations': [item['key'] for item in self.primaries],
                                  'of_this_arm': len(self.primaries), 'whole_surface': len(self.items)}
        for item in self.primaries:
            print(f"PLANNED {item['key']} expects {item['expected']}", flush=True)

    def write_context(self):
        record = self.record
        context = {
            'schema': CONTEXT_SCHEMA, 'surface': self.surface, 'arm': self.pin, 'started_at': record['started_at'],
            'identity': record['identity'], 'system': record['system'], 'work_root': record['work_root'],
            'budget_seconds': record['budget_seconds'], 'manifest': record['manifest'], 'pins': record['pins'],
            'population': record['population'], 'control_files': record['control_files'], 'forced_go': record['forced_go'],
            'adapter': record['adapter'], 'frozen': record['frozen'], 'trees': record['trees'], 'tools': record['tools'],
            'environment': record['environment'], 'planned': record['planned'],
            'reads_as': 'what this run bound before its first step; a file of a CI run, not a storage receipt',
        }
        data = encode_json(context)
        path = self.out / 'context.json'
        with open(path, 'xb') as stream:
            stream.write(data)
        if path.read_bytes() != data:
            raise Unknown('the context read back is not the context written')
        self.context_pin = {'path': 'context.json', 'bytes': len(data), 'sha256': sha256_bytes(data)}
        print(f'CONTEXT {json.dumps(self.context_pin, sort_keys=True)}', flush=True)

    # ----- one observation and its record -----

    def observe(self, item, action):
        """Runs one observation to its record: the frozen producer's observe, step for step in its
        order, with this run's record where the producer stored a receipt, and with no Job ordinal
        and no pod UID to note. Whatever the observation's end, its record is written first; an end
        that is not the expected one then stops the run. An observation a signal cut short has no
        outcome: its record is written uncounted, and the signal then stops the run."""
        key = item['key']
        before = len(self.record['steps'])
        item.update(verdict=UNKNOWN, reasons=['started, with no outcome recorded'], started_at=utc(), files=[])
        self.record['observations'].append(item)
        print(f'OBSERVATION {key} start', flush=True)
        try:
            try:
                self.signals = OBSERVING
                verdict, reasons = action(item)
            finally:
                # The observation has ended, however it ended: a signal is now held until its record
                # is written (interrupted, release).
                self.signals = HOLD
                item['steps'] = [step['name'] for step in self.record['steps'][before:]]
        except (Unknown, m2.Blocked) as error:
            verdict, reasons = UNKNOWN, [str(error)]
        except Interrupted as error:
            item.update(verdict=INTERRUPTED, reasons=[f'cut short: {error}'], finished_at=utc())
            print(f'OBSERVATION {key} {INTERRUPTED} {error}', flush=True)
            self.persist(item, counted=False)
            raise
        except Exception as error:
            self.error('observation ' + key, error)
            verdict, reasons = UNKNOWN, ['the observation raised ' + self.safe(error)]
        except BaseException as error:
            item.update(verdict=UNKNOWN, reasons=['stopped: ' + self.safe(error)], finished_at=utc())
            self.persist(item)
            raise
        item.update(verdict=verdict, reasons=reasons, finished_at=utc())
        print(f"OBSERVATION {key} {verdict} {'; '.join(reasons)[:600]}", flush=True)
        self.persist(item)
        self.release()
        if verdict not in GOOD:
            raise Stop(f'{key} is {verdict}: its record is written, and no later observation starts')

    def persist(self, item, counted=True):
        """The barrier between two observations, in place of the frozen producer's upload: the
        observation's record, with the SHA-256 of each of its files, is written create-only and read
        back, and then one line of the ledger names it and the record before it. An observation a
        signal cut short gets a record that is not counted. Any failure here stops the run."""
        key = item['key']
        try:
            paths = []
            for step in item.get('steps', []):
                paths += sorted(path for path in (m2.RAW / step).rglob('*') if path.is_file() and not path.is_symlink())
            for extra in item.get('files', []):
                extra = Path(extra)
                if extra.is_dir():
                    paths += sorted(path for path in extra.rglob('*') if path.is_file() and not path.is_symlink())
                elif extra.is_file():
                    paths.append(extra)
            files = {path.relative_to(self.out).as_posix(): file_info(path) for path in paths}
            data = encode_json({
                'schema': RECORD_SCHEMA, 'observation': item, 'surface': self.surface, 'arm': self.arm, 'counted': counted,
                'identity': self.record['identity'], 'context': self.context_pin, 'previous_record': self.last_record,
                'manifest': self.record.get('manifest'),
                'environment_sha256': (self.record.get('environment') or {}).get('sha256'),
                'steps': [step for step in self.record['steps'] if step['name'] in item.get('steps', [])],
                'files': files})
            noted = self.out / 'observations' / f'{key}.json'
            with open(noted, 'xb') as stream:
                stream.write(data)
                stream.flush()
                os.fsync(stream.fileno())
            if noted.read_bytes() != data:
                raise RuntimeError('the record read back is not the record written')
            pin = {'path': noted.relative_to(self.out).as_posix(), 'bytes': len(data), 'sha256': sha256_bytes(data)}
            line = {'schema': LEDGER_SCHEMA, 'seq': self.ledger + 1, 'observation': key, 'kind': item.get('kind'),
                    'arm': self.arm, 'verdict': item['verdict'], 'expected': item.get('expected'), 'counted': counted,
                    'record': pin, 'previous_record': self.last_record, 'written_at': utc()}
            with open(self.out / 'ledger.jsonl', 'ab') as stream:
                stream.write((json.dumps(line, sort_keys=True) + '\n').encode('utf-8'))
                stream.flush()
                os.fsync(stream.fileno())
            self.ledger += 1
        except BaseException as error:
            item['persistence_error'] = self.safe(error)
            self.error('durable observation ' + key, error)
            raise Persistence(f'{key} could not be made durable: {self.safe(error)}')
        # The frozen compile and setup steps read a storage receipt of their step. There is none here.
        item.update(receipt=None)
        if not counted:
            item.update(interrupted_record=pin)
            self.interrupted_records[key] = pin
            print(f'INTERRUPTED RECORD {key} {json.dumps(pin, sort_keys=True)}', flush=True)
            return
        item.update(record=pin)
        self.records[key] = {'verdict': item['verdict'], 'expected': item.get('expected'), 'pin': pin}
        self.last_record = pin
        print(f'RECORD {key} {json.dumps(pin, sort_keys=True)}', flush=True)

    # ----- setup -----

    def probes(self, item):
        """The runner as it is, and the prerequisites the children probe for themselves: the
        tests' own `sudo -n unshare` prefix (pidNamespace) over /bin/true, and, as the runner's own
        user, the unprivileged user namespace the role-namespace tests make (requireRoleNamespaces).
        A runner that cannot make either namespace stops the run here, before any observation."""
        seen = {}
        namespace = ['sudo', '-n', 'unshare', '--pid', '--fork', '--mount-proc', '--kill-child', '--setuid',
                     str(os.getuid()), '--setgid', str(os.getgid()), '/bin/true']
        for label, argv in (('uname', ['uname', '-a']), ('nproc', ['nproc']), ('meminfo', ['cat', '/proc/meminfo']),
                            ('id', ['id']), ('go-version', ['go', 'version']), ('go-env', ['go', 'env', '-json']),
                            ('git-version', ['git', '--version']), ('sudo-version', ['sudo', '--version']),
                            ('unshare-version', ['unshare', '--version']), ('pid-namespace', namespace),
                            ('user-namespace', ['unshare', '--user', '--map-root-user', 'true'])):
            rec = m2.run_step(self.support_key('probe', label), argv, self.trees[self.arm])
            if not m2.ok(rec):
                return UNKNOWN, [f'the probe {label} did not hold; see raw/{rec["name"]}/']
            seen[label] = m2.stdout_text(rec).strip()
        item['probes'] = {key: value[:600] for key, value in seen.items() if key not in ('meminfo', 'go-env')}
        if GO_VERSION not in seen['go-version']:
            return UNKNOWN, [f'go version says {seen["go-version"]!r}, want {GO_VERSION}']
        return PASS, []

    # ----- the controls of this arm -----

    def control_run(self, item, entry, binary):
        """The frozen run of one control, and one line of what the run itself returned."""
        try:
            return self.run_control(item, entry, binary)
        finally:
            forced = item.get('forced_go') or {}
            print(f"NATIVE {item['key']} native_exit={item.get('exit')} forced_go_status={forced.get('status')} "
                  f"wanted={item.get('expected')} audit={(item.get('classification') or {}).get('observed')}", flush=True)
            print(f"FORCED-GO {item['key']} {forced.get('last_line')}", flush=True)

    def controls_of_arm(self):
        """Each variant: this arm's control binary, then its runs 1 to 3. This is the frozen
        producer's loop over one tree."""
        arm = self.arm
        for entry in self.manifest['variants']:
            pending = [item for item in entry['observations'] if item['tree'] == arm]
            binary = self.compile_control(entry, arm)
            for held in pending:
                item = self.items[held['observation']]
                self.observe(item, lambda item, entry=entry, binary=binary: self.control_run(item, entry, binary))
            os.unlink(binary['path'])

    # ----- the run and its end -----

    def execute(self):
        self.check_system()
        self.make_root()
        self.bind_controls()
        self.bind_checkout()
        self.bind_tools()
        self.prepare_environment()
        self.plan()
        self.write_context()
        self.setup_observation(('probes',), 'setup', self.probes)
        self.ordinary_binaries = {}
        for package in dict.fromkeys(item['package'] for item in self.primaries if item['kind'] == 'ordinary'):
            self.head_setup(package)
        self.controls_of_arm()
        self.ordinary_of_surface()

    def plan_only(self, checkout):
        try:
            self.bind_controls()
            if checkout:
                self.bind_checkout()
            self.plan()
        except Unknown as error:
            print(f'PLAN REFUSED: {error}', flush=True)
            return 2
        print('PLAN ' + json.dumps({'arm': self.pin, 'population': self.record['population'],
                                    'of_this_arm': self.record['planned']['of_this_arm'],
                                    'whole_surface': self.record['planned']['whole_surface'],
                                    'checkout_bound': checkout}, sort_keys=True), flush=True)
        return 0

    def verified(self, key):
        """An observation's verdict by its record, read back and held to its own hashes and to the
        hashes of the files it names; NOT-RUN with no record."""
        held = self.records.get(key)
        if held is None:
            return NOT_RUN, None, None
        pin = held['pin']
        try:
            data = (self.out / pin['path']).read_bytes()
            if len(data) != pin['bytes'] or sha256_bytes(data) != pin['sha256']:
                return UNKNOWN, pin, 'its record is no longer the bytes written'
            stated = json.loads(data)
            for name, info in stated['files'].items():
                if file_info(self.out / name) != info:
                    return UNKNOWN, pin, f'{name} is no longer the bytes its record names'
            if stated['observation'].get('verdict') != held['verdict']:
                return UNKNOWN, pin, 'its record holds another verdict than the run kept'
        except (OSError, ValueError, KeyError, TypeError) as error:
            return UNKNOWN, pin, 'its record cannot be read back: ' + type(error).__name__
        return held['verdict'], pin, None

    def aggregate(self):
        """Every observation of the surface: this arm's by its verified record, the other arm's by name."""
        rows, counts = [], {}
        for key, planned in self.items.items():
            if planned.get('kind') not in ('control', 'ordinary'):
                continue
            row = {'observation': key, 'kind': planned['kind'], 'tree': planned['tree'], 'here': planned['here'],
                   'expected': planned.get('expected')}
            if not planned['here']:
                rows.append(dict(row, verdict=OTHER_ARM))
                continue
            verdict, pin, problem = self.verified(key)
            counts[verdict] = counts.get(verdict, 0) + 1
            row.update(verdict=verdict, record=pin, record_problem=problem, native_exit=planned.get('exit'),
                       interrupted_record=self.interrupted_records.get(key))
            if planned['kind'] == 'control':
                row.update(forced_go_status=(planned.get('forced_go') or {}).get('status'),
                           audit=(planned.get('classification') or {}).get('observed'))
            rows.append(row)
        return rows, counts

    def conclude(self, rows):
        own = [row for row in rows if row['here']]
        if any(row['verdict'] in (CONTRARY, FAIL) for row in own):
            outcome = 'fail'
        elif own and len(own) == len(self.primaries) and all(row['verdict'] in GOOD for row in own):
            outcome = 'pass'
        else:
            outcome = 'unknown'
        signalled = bool(self.signal_log)
        verdict = 'unknown' if outcome == 'pass' and (self.record['errors'] or signalled) else outcome
        if verdict == 'pass':
            reason = f'every planned observation of arm {self.arm} has a verified record of its expected outcome'
        elif verdict == 'fail':
            reason = 'contrary or failed: ' + ', '.join(row['observation'] for row in own if row['verdict'] in (CONTRARY, FAIL))
        elif signalled:
            reason = f'the run was signalled: {json.dumps(self.signal_log[:3])}'
        elif self.record['errors']:
            reason = f"{self.record['errors'][0]['phase']}: {self.record['errors'][0]['error']}"
        else:
            reason = 'not every planned observation of this arm was run'
        return outcome, verdict, reason

    def terminal_stop(self, verdict, reason):
        """An end that is not the summary's: an error or a signal after the verdict was taken. This
        file supersedes summary.json."""
        stop = {'schema': SUMMARY_SCHEMA, 'supersedes': 'summary.json', 'arm': self.arm, 'verdict': verdict, 'reason': reason,
                'signals': list(self.signal_log), 'errors': list(self.record['errors']), 'at': utc()}
        try:
            with open(self.out / 'terminal-stop.json', 'xb') as stream:
                stream.write(encode_json(stop))
            line = f'FINAL {verdict.upper()}: terminal-stop.json supersedes summary.json: {reason[:600]}'
        except BaseException as error:
            verdict = 'unknown'
            line = f'FINAL UNKNOWN: the terminal stop was not written ({type(error).__name__}); summary.json is not this outcome'
        print(line, flush=True)
        print(f'M1 GRADE {self.arm} CI {verdict.upper()}', flush=True)
        return 1 if verdict == 'fail' else 2

    def finish(self):
        """The end, in the frozen producer's order: signals are held and recorded, the count of errors
        the verdict rests on is taken before the verdict, the tally is written and read back, and an
        error or a signal after the count ends the run through a terminal stop, never as a pass."""
        self.signals, self.finishing = HOLD, True
        if self.held is not None:
            self.record['errors'].append({'phase': 'run', 'at': utc(), 'error': (
                f"signal {self.held}, held over an ended observation's record, was not acted on: "
                'the run stopped on the error before it')})
        self.record['finished_at'] = utc()
        if self.context_pin is None:
            reason = (self.record['errors'] or [{'error': 'no context was written'}])[0]['error']
            self.record.update(verdict='unknown', reason=reason)
            print(f'FINAL UNKNOWN: the run ended before its context was written, so no step ran: {reason[:600]}', flush=True)
            print(f'M1 GRADE {self.arm or "?"} CI UNKNOWN', flush=True)
            return 2
        try:
            rows, counts = self.aggregate()
        except BaseException as error:
            self.error('aggregate the records', error)
            rows, counts = [], {}
        self.verdict_errors = len(self.record['errors'])
        outcome, verdict, reason = self.conclude(rows)
        own = [row for row in rows if row['here']]
        natives = {}
        for row in own:
            name = f"{row['kind']}:{row['native_exit']}"
            natives[name] = natives.get(name, 0) + 1
        self.record.update(items_verdict=outcome, verdict=verdict, reason=reason, counts=counts)
        summary = {
            'schema': SUMMARY_SCHEMA, 'surface': self.surface, 'arm': self.pin, 'verdict': verdict, 'items_verdict': outcome,
            'reason': reason, 'counts': counts, 'planned_of_this_arm': len(self.primaries), 'native_exits': natives,
            'observations': rows,
            'support_observations': [{'observation': key, 'verdict': held['verdict'], 'record': held['pin']}
                                     for key, held in self.records.items() if key.startswith('support.')],
            'context': self.context_pin, 'last_record': self.last_record, 'ledger_lines': self.ledger,
            'identity': self.record['identity'], 'errors': list(self.record['errors']),
            'errors_at_verdict': self.verdict_errors, 'signals': list(self.signal_log), 'retries': 0,
            'started_at': self.record['started_at'], 'finished_at': self.record['finished_at'],
            'reads_as': ('this arm\'s planned observations by their records. EXPECTED at B is a run whose parent failed by '
                         'name as the control predicts (native exit 1, forced-go.sh v3 status 1), not a pass; EXPECTED at F '
                         'is native exit 0 and v3 status 0; PASS is an ordinary root by its own name. Rows marked '
                         f'{OTHER_ARM} belong to the other arm\'s run. These are a CI run\'s files, not storage receipts, '
                         'and a passing arm is no credit by itself'),
        }
        try:
            data = encode_json(summary)
            with open(self.out / 'summary.json', 'xb') as stream:
                stream.write(data)
            if (self.out / 'summary.json').read_bytes() != data:
                raise RuntimeError('the summary read back is not the summary written')
            pin = {'path': 'summary.json', 'bytes': len(data), 'sha256': sha256_bytes(data)}
        except BaseException as error:
            self.error('final summary', error)
            print('FINAL UNKNOWN: the summary was not written and read back', flush=True)
            print(f'M1 GRADE {self.arm} CI UNKNOWN', flush=True)
            return 2
        late = self.record['errors'][self.verdict_errors:]
        if self.held is not None or late:
            return self.terminal_stop('fail' if verdict == 'fail' else 'unknown',
                                      'a signal or an error after the verdict was taken: '
                                      + json.dumps({'held_signal': self.held, 'errors': late}, default=str)[:600])
        print(f'FINAL {verdict.upper()} arm={self.arm} planned={len(self.primaries)} counts={json.dumps(counts, sort_keys=True)} '
              f'native_exits={json.dumps(natives, sort_keys=True)} reason={reason[:600]} summary={json.dumps(pin, sort_keys=True)}',
              flush=True)
        print(f'M1 GRADE {self.arm} CI {verdict.upper()}', flush=True)
        return {'pass': 0, 'fail': 1}.get(verdict, 2)


def main():
    parser = argparse.ArgumentParser(description='One arm of the M1 grade controls on a GitHub-hosted runner.')
    parser.add_argument('--root', required=True, help='the checkout')
    parser.add_argument('--evidence', help='the evidence directory, which must exist')
    parser.add_argument('--work', help='the work root, which must not exist')
    parser.add_argument('--budget', type=int, default=DEFAULT_BUDGET, help='seconds before no further step starts')
    parser.add_argument('--plan', action='store_true', help='bind the controls, print the plan and run nothing')
    parser.add_argument('--checkout', action='store_true', help='with --plan: bind the checkout too')
    args = parser.parse_args()
    checkout = Path(args.root).resolve()
    if args.plan:
        run = GradeCI(checkout, checkout / 'e2e-evidence', None, args.budget)
        return run.plan_only(args.checkout)
    if not args.evidence or not args.work:
        parser.error('--evidence and --work are required without --plan')
    run = GradeCI(checkout, Path(args.evidence).resolve(), Path(args.work), args.budget)
    signal.signal(signal.SIGTERM, run.interrupted)
    signal.signal(signal.SIGINT, run.interrupted)
    try:
        try:
            run.execute()
        finally:
            # From here a signal is held and recorded, not raised: the tally and the evidence go on.
            run.signals, run.finishing = HOLD, True
    except BaseException as error:
        run.error('run', error)
    try:
        status = run.finish()
    except BaseException:
        traceback.print_exc()
        status = 2
    sys.stdout.flush()
    sys.stderr.flush()
    return status


if __name__ == '__main__':
    sys.exit(main())
