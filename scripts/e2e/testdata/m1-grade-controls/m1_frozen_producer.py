"""Verbatim segments of the frozen M1 producer, for the hosted-runner diagnostic of the grade controls.

Generated, never edited by hand. Each "# ---- frozen:" line opens one segment: the exact text of
one statement, class, function or method of the frozen producer. frozen-provenance.json beside
this file names each segment's lines here, its lines there and its SHA-256, and
m1_grade_controls.py holds this file and every segment to those before it imports it. The text
outside the segments is this file's own: the imports the segments read, the pin of forced-go.sh v3
without the private storage location the producer fetched it from, and the class statement that
holds the producer's methods.
"""
import datetime
import hashlib
import json
import os
import re
import traceback
from pathlib import Path

# forced-go.sh v3 by its bytes: the frozen pin less its storage object and generation.
FORCED_GO = {'artifact': 'forced-go-sh', 'version': 3, 'bytes': 18746,
             'sha256': 'b0ae04321278ee8d85cd89d5af416d331082d2a8dd68ec12e871a6c287e3350f'}


# ---- frozen: assign FORCED_GO_STATUS (producer lines 209-209, sha256 be8968d3d2f3a08d670dc0f4ed01b81c1133e9e7b4b23bf491ccea346e580605)
FORCED_GO_STATUS = {'missing-ownership': 1, 'owned': 0}


# ---- frozen: assign SURFACES (producer lines 252-252, sha256 4921927b567d532dd910a2da8dca1e56bf6199f4e782124da389a7c09f106472)
SURFACES = ('builds', 'grade')


# ---- frozen: assign TREES (producer lines 253-253, sha256 acee28f6c8207c79825b4532568ffd2c5ef6b46ba31355f48b352cf9d31558e9)
TREES = ('B', 'F')


# ---- frozen: assign RUNS (producer lines 255-255, sha256 1793cac78690133eb1034fa4820329a29de0e11920af526db4e3c46264cc3352)
RUNS = (1, 2, 3)


# ---- frozen: assign GO_VERSION (producer lines 256-256, sha256 2bb004d5baeb0b191b21870bb77f8fcde8dfeeffb99eb5ca51491af9ddb19219)
GO_VERSION = 'go1.27.3'


# ---- frozen: assign RUN_TIMEOUT (producer lines 257-257, sha256 b27dda7ab43c28ad8465086ce6d1f3fb46c07dd4e34d2be7b5087b9b6b1933bb)
RUN_TIMEOUT = '10m'


# ---- frozen: assign RUN_SECONDS (producer lines 258-258, sha256 ec49b9306de59091917f69736fc9324dc126ff586645ad0dcb739c9d8448a579)
RUN_SECONDS = 600


# ---- frozen: assign EVENT_FIELDS (producer lines 259-259, sha256 22d46e1e6065d81a1c59f4cfe72f0adf2d394890e28d731266176f7715b9d104)
EVENT_FIELDS = ['observation', 'tree', 'case', 'variant', 'run', 'seq', 'event', 'mono_ns', 'frame', 'deadline', 'detail']


# ---- frozen: assign EVENTS_FILE (producer lines 260-260, sha256 d48eaa3cc10b7429513d352e3ee1a83e89260cc01e6a25952f5b1996effa2851)
EVENTS_FILE = 'm1-ownership-events.v1.jsonl'


# ---- frozen: assign EVENTS_SCHEMA (producer lines 261-261, sha256 85523100e239d0a8c0021dacac5c0947f7e18a852f851da3274f5e0e3e51b8bc)
EVENTS_SCHEMA = {'schema': 'm1-ownership-events', 'version': 1}


# ---- frozen: assign FORCED_AHEAD_NS (producer lines 262-262, sha256 5717c5b9db0d9fca225b568c56966bc7432ba7a5b278269852a41b81faef321b)
FORCED_AHEAD_NS = 29 * 1000 * 1000 * 1000


# ---- frozen: assign RESUME_WRITE_NS (producer lines 263-263, sha256 b1f7c72d9786fd1b919626d52616f29fdabac94c40e8c59a06b98f1e52035a63)
RESUME_WRITE_NS = 10 * 1000 * 1000 * 1000


# ---- frozen: assign FORBIDDEN (producer lines 264-264, sha256 ef26bc517a7d12ed06d32c70f30505035c54209722968c063618c363595a08f3)
FORBIDDEN = ('--- SKIP', '[build failed]', '[setup failed]', 'testing: warning: no tests to run', 'panic: test timed out')


# ---- frozen: assign COMMIT (producer lines 284-284, sha256 d39b9aa0d75eb459772a5cf37c7f0c06522d0ad01d8015fa74ae8a9b5856d412)
COMMIT = re.compile(r'^[0-9a-f]{40}$')


# ---- frozen: assign LISTED_KINDS (producer lines 289-289, sha256 8fe9cd82c55072f9c2a46fb55e89d86b4849d67939c6184f93504cba819be573)
LISTED_KINDS = {('100644', 'blob'), ('100755', 'blob'), ('120000', 'blob'), ('160000', 'commit')}


# ---- frozen: assign EXPECTED/CONTRARY/UNKNOWN/NOT_RUN/PASS/FAIL (producer lines 291-291, sha256 df64c0ddb644b9a4a76c436a3389d37ba13eb33c6a1940137d62546b7ea3836f)
EXPECTED, CONTRARY, UNKNOWN, NOT_RUN, PASS, FAIL = 'EXPECTED', 'CONTRARY', 'UNKNOWN', 'NOT-RUN', 'PASS', 'FAIL'


# ---- frozen: assign INTERRUPTED (producer lines 293-293, sha256 d84ad4bfc85f63526d399cefdd605e34ffe6cc04c5c61a5bdad3fe9e192099b8)
INTERRUPTED = 'INTERRUPTED'


# ---- frozen: assign GOOD (producer lines 294-294, sha256 982767b58457507a685db50c3470f4a87fbf822ee38dc7c56dddcd77e6aaa2b0)
GOOD = (EXPECTED, PASS)


# ---- frozen: assign OWNED/MISSING (producer lines 295-295, sha256 e754250e0c553bbe162b3be24e0943653b1fd9dc886bead4133852c52fe2ac07)
OWNED, MISSING = 'owned', 'missing-ownership'


# ---- frozen: assign STOP/OBSERVING/HOLD/TERMINAL (producer lines 299-299, sha256 2e89933c708d4db86ed105ff60d8b9a5b8f980102632f1460bf3a751941dedf2)
STOP, OBSERVING, HOLD, TERMINAL = 'stop', 'observing', 'hold', 'terminal'


# ---- frozen: class Unknown (producer lines 302-303, sha256 f8b2d8fc968359a6e7a527b1057de80662aa78bcdc576e9fd197eca91ec5bbde)
class Unknown(Exception):
    """A prerequisite, a binding or a run gives no verdict."""


# ---- frozen: class Interrupted (producer lines 306-307, sha256 4059c81c0db3d6289fa4d9cb5b983d3539dfbf4c00657a3775142308f0060e84)
class Interrupted(BaseException):
    """SIGTERM or SIGINT reached the producer."""


# ---- frozen: class Stop (producer lines 310-312, sha256 534d19af5b4c87d6aae987879d01b987034d5e81a6def5e993ed51c6e6566f3e)
class Stop(BaseException):
    """The run ends here and no later observation starts. It is no Exception, so no guarded loop of a
    reused module can take it for a phase's failure and go on."""


# ---- frozen: class Persistence (producer lines 315-316, sha256 c88b330f775b7610af36bfa6c79c489dbeb515054a24ea564899620877bd21af)
class Persistence(Stop):
    """An observation's evidence or its receipt could not be made durable and read back."""


# ---- frozen: function utc (producer lines 319-320, sha256 e0e287a5ee080554e5d0e78243f02318cf7e7869747b7a06df07aac357183046)
def utc():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


# ---- frozen: function sha256_bytes (producer lines 334-335, sha256 33608a63d64aa387af1c7a3b82dcec5a126cf32a5edc35fccdadfedc6e4c9e8a)
def sha256_bytes(data):
    return hashlib.sha256(data).hexdigest()


# ---- frozen: function sha256_file (producer lines 338-340, sha256 4f8467a7662e4bf9d3c0ee52d9dc598a6dc8661ef0eebc08dbc8f418b2be058e)
def sha256_file(path):
    with open(path, 'rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


# ---- frozen: function file_info (producer lines 343-344, sha256 41d77be8fb449d8758d3c2a4f82e0e9a701940ccc3d3b7817a94b0c09de0956d)
def file_info(path):
    return {'sha256': sha256_file(path), 'size': os.path.getsize(path)}


# ---- frozen: function write_json (producer lines 347-349, sha256 288a1c344867104cdca43da01659dad77a9886e771d28b0ca43bdab855d49680)
def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True, default=str) + '\n', encoding='utf-8')


# ---- frozen: function encode_json (producer lines 352-353, sha256 13d235bf22f1120c9892026a18cf7b3d8c757bdc2e53cc7c7e16150c5eca9185)
def encode_json(value):
    return (json.dumps(value, indent=2, sort_keys=True, default=str) + '\n').encode('utf-8')


# ---- frozen: function git_object_id (producer lines 356-357, sha256 d45c398190d1e4bba8e7b89d67b1d7b322e66ce0135fbe1706089857f2ec9380)
def git_object_id(kind, data):
    return hashlib.sha1(b'%s %d\0' % (kind, len(data)) + data, usedforsecurity=False).hexdigest()


# ---- frozen: function parse_lstree (producer lines 360-375, sha256 f8aeea931960ad76e27e5e80978b54ababad5e26ef648bf02517d224384ffaa2)
def parse_lstree(raw):
    """path bytes -> (mode, type, id) of `git ls-tree -r -z --full-tree` output."""
    if not raw.endswith(b'\0'):
        raise Unknown('the tree listing is not NUL-terminated `git ls-tree -z` output')
    entries = {}
    for item in raw[:-1].split(b'\0'):
        meta, tab, path = item.partition(b'\t')
        fields = meta.split(b' ')
        if not tab or len(fields) != 3:
            raise Unknown('a tree listing record is not <mode> <type> <id> TAB <path>')
        mode, kind, oid = (field.decode('ascii', 'replace') for field in fields)
        if ((mode, kind) not in LISTED_KINDS or COMMIT.fullmatch(oid) is None
                or any(part in (b'', b'.', b'..') for part in path.split(b'/')) or path in entries):
            raise Unknown('the tree listing holds an entry that Git does not write')
        entries[path] = (mode, kind, oid)
    return entries


# ---- frozen: function tree_id (producer lines 378-403, sha256 8112fb55a809ec9c13c741bfcb1a2da07d8994d7af97c31f6be1588f3fe9df51)
def tree_id(entries):
    """The id of the Git tree the listed entries make, built as Git builds tree objects."""
    root = {}
    for path, (mode, _kind, oid) in entries.items():
        *directories, name = path.split(b'/')
        node = root
        for directory in directories:
            node = node.setdefault(directory, {})
            if not isinstance(node, dict):
                raise Unknown('a tree listing path runs through a file')
        if name in node:
            raise Unknown('a tree listing path is both a file and a directory')
        node[name] = (mode, oid)

    def write(node):
        items = []
        for name, child in node.items():
            if isinstance(child, dict):
                items.append((name + b'/', b'40000', name, write(child)))
            else:
                items.append((name, child[0].encode('ascii'), name, child[1]))
        items.sort(key=lambda item: item[0])
        body = b''.join(mode + b' ' + name + b'\0' + bytes.fromhex(oid) for _, mode, name, oid in items)
        return git_object_id(b'tree', body)

    return write(root)


# ---- frozen: function compare (producer lines 430-436, sha256 656fc40b6facffa0b3ea5d0dbe47cdab55cd3ce4c9e82dfe28b78f9ca93db0f6)
def compare(found, wanted):
    missing = sorted(set(wanted) - set(found))
    extra = sorted(set(found) - set(wanted))
    differ = sorted(path for path in set(found) & set(wanted) if found[path] != wanted[path])
    return {'paths': len(found), 'listed': len(wanted), 'missing': missing[:50], 'extra': extra[:50],
            'differ': differ[:50], 'counts': {'missing': len(missing), 'extra': len(extra), 'differ': len(differ)},
            'equal': not (missing or extra or differ)}


# ---- frozen: function test_name (producer lines 461-463, sha256 dfb7348a19987a37cbb84775897a9a90a61b88e9605d7039ff56d16d0ca7be98)
def test_name(*levels):
    """A test's name as go test prints it: each space an underscore."""
    return '/'.join(re.sub(r'\s', '_', level) for level in levels)


# ---- frozen: function run_pattern (producer lines 466-468, sha256 8be61b62190d1177d3f905320a0fe2478d724e6b4dfea581ba592c6617939871)
def run_pattern(*levels):
    """The -test.run pattern the parents build for exactly that test (regexp.QuoteMeta of each level)."""
    return '/'.join('^' + re.sub(r'([\\.+*?()|\[\]{}^$])', r'\\\1', test_name(level)) + '$' for level in levels)


# ---- frozen: function go_quote (producer lines 471-473, sha256 c2c63fe0dee321ea2a581fad8ceaff22256cac8c6074322c68a053f063441a2f)
def go_quote(text):
    """text as Go's %q prints it, for the names of this inventory: printable ASCII."""
    return '"' + text.replace('\\', '\\\\').replace('"', '\\"') + '"'


# ---- frozen: function read_go_output (producer lines 476-494, sha256 fc7c649036333ee5d023ed259c5ae3a53107de5600a4daa6718a276821589fbd)
def read_go_output(data):
    """What a test2json stream says: its events, the alarm, and each test's and the package's outcome."""
    events = []
    for line in data.decode('utf-8', 'replace').splitlines():
        if line.startswith('{'):
            try:
                events.append(json.loads(line))
            except ValueError:
                pass
    text = ''.join(event.get('Output', '') for event in events if isinstance(event.get('Output'), str))
    outcomes = {}
    for event in events:
        if event.get('Action') in ('pass', 'fail', 'skip'):
            outcomes.setdefault(event.get('Test') or '', []).append(event['Action'])
    return {'events': len(events), 'alarm': 'panic: test timed out' in text, 'text': text,
            'failed': sorted(name for name, actions in outcomes.items() if name and 'fail' in actions),
            'passed': sorted(name for name, actions in outcomes.items() if name and actions == ['pass']),
            'skipped': sorted(name for name, actions in outcomes.items() if name and 'skip' in actions),
            'package': outcomes.get('', []), 'outcomes': outcomes}


# ---- frozen: function read_events (producer lines 508-533, sha256 8966fb9e4e01ea976d663ac51b81ce8f28aa7928032988fc83094e58325783a9)
def read_events(path):
    """Every line of an events file as the schema's eleven fields, and what is wrong with the file."""
    try:
        data = path.read_bytes()
    except OSError as error:
        return [], ['the events file cannot be read: ' + type(error).__name__]
    problems, records = [], []
    if not data.endswith(b'\n'):
        problems.append('the events file does not end with a newline')
    for number, line in enumerate(data.decode('utf-8', 'replace').split('\n')[:-1], 1):
        try:
            record = json.loads(line)
        except ValueError:
            problems.append(f'line {number} of the events is not JSON')
            continue
        if not isinstance(record, dict) or list(record) != EVENT_FIELDS:
            problems.append(f'line {number} of the events does not hold exactly the fields of the schema, in its order')
            continue
        typed = (all(isinstance(record[name], str) for name in ('observation', 'tree', 'case', 'variant', 'event', 'frame', 'deadline'))
                 and all(isinstance(record[name], int) and not isinstance(record[name], bool) for name in ('run', 'seq', 'mono_ns'))
                 and isinstance(record['detail'], dict))
        if not typed:
            problems.append(f'line {number} of the events holds a field of another type than the schema names')
            continue
        records.append(record)
    return records, problems


class FrozenM1:
    """The frozen producer's methods the hosted run reuses, each as the producer has it. A subclass
    supplies the attributes they read (m1_grade_controls.GradeCI)."""

    # ---- frozen: method M1Proof.safe (producer lines 558-567, sha256 54bc2a295d5fb2723531495565b65a8141dc9078fe2077bec630fb927cfcf23c)
    def safe(self, error):
        """Fixed and storage messages in full; any other exception by its type, so no stray detail is kept."""
        known = [Unknown, Interrupted, Stop, RuntimeError]
        for module, names in ((self.support, ('Refuse',)), (self.m2, ('Blocked',))):
            if module is not None:
                known += [getattr(module, name) for name in names]
        if isinstance(error, tuple(known)):
            return f'{type(error).__name__}: {error}'
        suffix = f' (errno {error.errno})' if isinstance(error, OSError) and error.errno else ''
        return type(error).__name__ + suffix

    # ---- frozen: method M1Proof.error (producer lines 569-575, sha256 41c8e488a2fee9a16878dffe9248a586911d885ce595b1491d7aa18c8a58b84d)
    def error(self, phase, error):
        entry = {'phase': phase, 'error': self.safe(error), 'at': utc()}
        frames = traceback.extract_tb(error.__traceback__)
        if frames:
            entry['where'] = f'{Path(frames[-1].filename).name}:{frames[-1].lineno} in {frames[-1].name}'
        self.record['errors'].append(entry)
        print(f"PHASE {phase} stopped: {entry['error']}", flush=True)

    # ---- frozen: method M1Proof.release (producer lines 605-614, sha256 66f273cb6ba714c8ae8da1efa98389f723814737c8da54176670f931d2bb3f98)
    def release(self, state=STOP):
        """Ends HOLD once an observation's receipt is verified, or (state TERMINAL) once the index is
        stored and verified. A signal held until now stops the run here, before another observation
        can start, or before the final line."""
        self.signals = state
        signum, self.held = self.held, None
        if signum is not None:
            self.record['held_stop_honoured'] = {'signal': signum, 'at': utc(), 'state': state}
            raise Interrupted(f'received signal {signum} while an ended observation or the index was made durable; '
                              'acted on once it was verified')

    # ---- frozen: method M1Proof.setup_observation (producer lines 1474-1479, sha256 beb391792049611a236eecff82d2ca0c784cb41ebb0116980e9c6f9ce5d46dc0)
    def setup_observation(self, parts, kind, action, **fields):
        """One setup or compile observation of this Job: unknown unless it held, and then the run stops."""
        item = dict(fields, key=self.support_key(*parts), kind=kind, surface=self.surface, expected='pass')
        self.items[item['key']] = item
        self.observe(item, action)
        return item

    # ---- frozen: method M1Proof.step_holds (producer lines 1481-1485, sha256 6c36996076762cd2062c7dd4ee8eed4cba8a1ad64b20fa39ed64d4b1e50b2c04)
    def step_holds(self, rec, what):
        verdict, reasons = self.m2.exit_judgement(rec)
        if verdict != PASS:
            return UNKNOWN, [f'{what} did not hold: ' + '; '.join(reasons)]
        return PASS, []

    # ---- frozen: method M1Proof.module_step (producer lines 1583-1586, sha256 437aa792c180c0e128866b7ee1b11a5e33071aa61cf19da16bd4627b1e2002dc)
    def module_step(self, item, what, argv):
        rec = self.m2.run_step(item['key'], argv, self.trees['F'] / 'packages/daemon', cap=3600, kind=item['kind'])
        item.update(argv=rec['argv'], cwd=rec['cwd'], exit=rec['exit'], seconds=rec.get('seconds'))
        return self.step_holds(rec, what)

    # ---- frozen: method M1Proof.head_setup (producer lines 1588-1606, sha256 b6febf75f146d73a8e331168de144d1a7f14bfa35dabb784ee3bbbb067aeb33d)
    def head_setup(self, package):
        """F's package as it is, with no overlay: built, vetted and its test binary compiled, each a
        step of its own. The binary is the one the package's ordinary roots run."""
        target = f'./internal/{package}/'
        self.setup_observation(('F', 'build', package), 'setup',
                               lambda item: self.module_step(item, f'go build {target}', ['go', 'build', target]))
        self.setup_observation(('F', 'vet', package), 'setup',
                               lambda item: self.module_step(item, f'go vet {target}', ['go', 'vet', target]))
        binary = self.m2.BIN / f'F.ordinary.{package}.test'

        def compile_it(item):
            verdict, reasons = self.module_step(item, f'go test -c {target}', ['go', 'test', '-c', '-o', binary, target])
            if verdict == PASS:
                item['binary'] = {'path': str(binary), **file_info(binary)}
            return verdict, reasons

        compiled = self.setup_observation(('F', 'compile', 'ordinary', package), 'compile', compile_it, tree='F', package=package)
        self.ordinary_binaries[package] = {'path': binary, 'sha256': compiled['binary']['sha256'], 'compile': compiled['key'],
                                           'compile_receipt': compiled['receipt']}

    # ---- frozen: method M1Proof.effective_overlay (producer lines 1610-1628, sha256 64eb7fd6c733c8de5b430ef77125f7314212701ce63ce9193ea644999e207fdc)
    def effective_overlay(self, entry, tree):
        """The manifest's overlay with both sides absolute, which is the file go test is handed."""
        bound = entry['trees'][tree]
        module = self.trees[tree] / self.manifest['layout']['module']
        replace = {}
        for path, item in sorted(bound['replace'].items()):
            backing = self.controls / item['backing']
            if sha256_file(backing) != item['sha256']:
                raise Unknown(f'{item["backing"]} is not its pinned bytes')
            target = module / path
            if item['kind'] == 'added':
                if os.path.lexists(target):
                    raise Unknown(f'{target} exists: an added control file must be new to the tree')
            elif sha256_file(target) != item['original']['sha256']:
                raise Unknown(f'{target} is not the file the overlay was derived from')
            replace[str(target)] = str(backing)
        path = self.m2.OV / tree / (entry['id'] + '.json')
        write_json(path, {'Replace': replace})
        return path

    # ---- frozen: method M1Proof.compile_control (producer lines 1630-1655, sha256 a810a981830be376388d6f97c6ddafe1df0554d96c157e0911de73bfb1bcbd61)
    def compile_control(self, entry, tree):
        package = entry['package']
        binary = self.m2.BIN / f'{tree}.{entry["id"]}.test'

        def compile_it(item):
            overlay = self.effective_overlay(entry, tree)
            bound = entry['trees'][tree]
            item['overlay'] = {'manifest': bound['overlay'], 'effective': {'path': str(overlay), **file_info(overlay)},
                               'replace': {path: {'kind': held['kind'], 'sha256': held['sha256'], 'backing': held['backing'],
                                                  'original_sha256': (held.get('original') or {}).get('sha256')}
                                           for path, held in bound['replace'].items()}}
            item['files'].append(str(overlay))
            rec = self.m2.run_step(item['key'], ['go', 'test', '-c', '-vet=off', '-overlay', overlay, '-o', binary,
                                                 f'./internal/{package}/'],
                                   self.trees[tree] / 'packages/daemon', cap=3600, kind='compile')
            item.update(argv=rec['argv'], cwd=rec['cwd'], exit=rec['exit'], seconds=rec.get('seconds'),
                        declared_argv=bound['precompiled']['compile'])
            verdict, reasons = self.step_holds(rec, 'the compile of the control binary')
            if verdict == PASS:
                item['binary'] = {'path': str(binary), **file_info(binary)}
            return verdict, reasons

        compiled = self.setup_observation((tree, 'compile', entry['id']), 'compile', compile_it, tree=tree, variant=entry['id'],
                                          package=package)
        return {'path': binary, 'sha256': compiled['binary']['sha256'], 'size': compiled['binary']['size'],
                'compile': compiled['key'], 'compile_receipt': compiled['receipt'], 'overlay': compiled['overlay']}

    # ---- frozen: method M1Proof.test2json (producer lines 1657-1660, sha256 0071497c6ad3ae575a20101be443e5e7a82a90e7b4f02d87b9e8d1ee1524a236)
    def test2json(self, import_path, binary, name):
        """M2's precompiled argv for one test of one package's binary."""
        self.m2.PKG = import_path
        return self.m2.test2json_argv(binary, name, RUN_TIMEOUT)

    # ---- frozen: method M1Proof.run_control (producer lines 1662-1690, sha256 22d58e18cc3805b372c0b843a6f7881df0d1351b9836dc76453751e15aa2383b)
    def run_control(self, item, entry, binary):
        m2, tree, key = self.m2, item['tree'], item['key']
        bound = entry['trees'][tree]
        if sha256_file(binary['path']) != binary['sha256']:
            raise Unknown('the control binary changed after its compile')
        evidence = self.out / 'evidence' / key
        evidence.mkdir(parents=True)
        extra = {'LEGION_TEST_M1_OBSERVATION': key, 'LEGION_TEST_M1_RUN': str(item['run']),
                 'LEGION_TEST_M1_EVIDENCE': str(evidence)}
        argv = self.test2json(entry['import_path'], binary['path'], entry['parent'])
        cwd = self.trees[tree] / self.manifest['layout']['module'] / self.manifest['packages'][entry['package']]['dir']
        item.update(env_delta=extra, declared_argv=bound['argv'], precompiled_argv=bound['precompiled']['run'],
                    binary={key: str(value) if key == 'path' else value for key, value in binary.items()},
                    selection=bound['selection'], expected_outcome=bound['expected'], failure=bound['failure'],
                    evidence=evidence.relative_to(self.out).as_posix(), tree_commit=self.record['trees'][tree]['commit'])
        item['files'].append(str(evidence))
        rec = m2.run_step(key, argv, cwd, extra=extra, cap=RUN_SECONDS + 180, kind='control')
        item.update(argv=rec['argv'], cwd=rec['cwd'], exit=rec['exit'], timed_out=rec['timed_out'],
                    lost_children=rec['lost_children'], seconds=rec.get('seconds'), timing=m2.go_timing(rec, entry['parent']))
        forced = self.forced_go_read(item, bound, rec, evidence)
        item['forced_go'] = forced
        verdict, reasons, classification = self.classify_control(item, entry, rec, evidence, forced)
        noted = evidence / 'classification.json'
        write_json(noted, classification)
        item['classification'] = {key: classification[key] for key in ('wanted', 'observed', 'verdict', 'unknown', 'parent', 'child',
                                                                       'forced_go')}
        if sha256_file(binary['path']) != binary['sha256']:
            verdict, reasons = UNKNOWN, reasons + ['the control binary changed during its run']
        return verdict, reasons

    # ---- frozen: method M1Proof.forced_go_read (producer lines 1692-1722, sha256 a09d4c296178c6448298b5b9b6869b2626c766428d2f3e5d58cf52dbf7fc134c)
    def forced_go_read(self, item, bound, rec, evidence):
        """forced-go.sh v3's own reading of the run: its replay form over the run's native stream (its
        stdout then its stderr, byte for byte, kept as native-stream.log in the evidence) and the run's
        native exit (FORCED_GO_EXIT). The script is held to v3's SHA-256 before each use. Its status is
        read as v3 defines it: 0, 1 or 2 from its own exit, which its last line must state; None where
        v3 gave no status (it did not run, ran past its cap, lost a child or stated another one)."""
        m2 = self.m2
        stream = evidence / 'native-stream.log'
        with stream.open('xb') as out:
            for name in ('stdout.log', 'stderr.log'):
                path = m2.RAW / rec['name'] / name
                if path.is_file():
                    out.write(path.read_bytes())
        read = {'pin': FORCED_GO, 'native_stream': {'path': stream.relative_to(self.out).as_posix(), **file_info(stream)},
                'native_exit': rec['exit'], 'names': bound['forced_go']['names'], 'status': None}
        if type(rec['exit']) is not int:
            read['reason'] = 'the run has no native exit, so forced-go.sh v3 gives no status'
            return read
        if sha256_file(self.forced_go) != FORCED_GO['sha256']:
            raise Unknown("forced-go.sh is not v3's bytes where it is used")
        argv = [str(self.forced_go) if word == '<forced-go.sh>' else word for word in bound['forced_go']['argv']]
        step = m2.run_step(item['key'] + '.forced-go-v3', argv, self.trees[item['tree']] / self.manifest['layout']['module'],
                           extra={'FORCED_GO_EVENTS': stream, 'FORCED_GO_EXIT': rec['exit']}, cap=300, kind='forced-go')
        lines = m2.stdout_text(step).strip().splitlines()
        stated = re.fullmatch(r'forced-go: exit ([012]): (.*)', lines[-1] if lines else '')
        read.update(argv=step['argv'], step=step['name'], exit=step['exit'], reason=stated.group(2) if stated else None,
                    last_line=(lines[-1] if lines else '')[:500])
        if (stated and step['exit'] == int(stated.group(1)) and not step['timed_out'] and not step['error']
                and not step['lost_children']):
            read['status'] = step['exit']
        return read

    # ---- frozen: method M1Proof.classify_control (producer lines 1724-1956, sha256 0f472faabad6a0242d3c917f84a3ecd2d69ff402980fc199c9a04602449741c9)
    def classify_control(self, item, entry, rec, evidence, forced):
        """Holds one control observation to the manifest. It reads the parent's test2json events, the
        child's own output and exit, the child's ownership events and forced-go.sh v3's status of the
        run's native stream, and answers EXPECTED, CONTRARY or UNKNOWN with every reason. v3 must give
        1 where the parent shows missing ownership and 0 where it shows owned; any other status (2, or
        none) leaves the run UNKNOWN."""
        m2, tree, key = self.m2, item['tree'], item['key']
        bound = entry['trees'][tree]
        expected, selection, failure = bound['expected'], bound['selection'], bound['failure']
        wanted = expected['verdict']
        unknown = []
        if expected.get('forced_go_status') != FORCED_GO_STATUS.get(wanted):
            unknown.append(f"the manifest expects forced-go.sh v3 status {expected.get('forced_go_status')!r} for {wanted}, "
                           f'and v3 gives {FORCED_GO_STATUS.get(wanted)} for it')

        # The command itself.
        if rec['error']:
            unknown.append('the command did not launch: ' + rec['error'])
        if rec['timed_out']:
            unknown.append(f"the command ran past its cap of {rec['cap_seconds']}s")
        if rec['lost_children']:
            unknown.append(f"{len(rec['lost_children'])} processes of the run outlived the command")
        if rec['exit'] is None or rec['exit'] < 0:
            unknown.append(f"the command ended with status {rec['exit']}, by a signal or not at all")

        # The parent: its test2json events.
        stdout = m2.stdout_text(rec)
        reading = read_go_output(stdout.encode('utf-8', 'replace'))
        text = reading['text'] + '\n' + m2.raw_text(rec)[len(stdout):]
        parent, parent_test = entry['parent'], expected['parent_test']
        stray = [line[:300] for line in stdout.splitlines() if line.strip() and not line.startswith('{')]
        tests = sorted(name for name in reading['outcomes'] if name)
        facts = {'exit': rec['exit'], 'tests': tests, 'package': reading['package'],
                 'outcomes': {name: reading['outcomes'].get(name) for name in (parent, parent_test)},
                 'stray_lines': stray[:20]}
        if stray:
            unknown.append(f'{len(stray)} lines of the command\'s output are no test2json event')
        for marker in FORBIDDEN:
            if marker in text:
                unknown.append(f'the parent printed {marker!r}')
        if set(tests) - {parent, parent_test}:
            unknown.append(f'tests other than the parent ran: {sorted(set(tests) - {parent, parent_test})[:5]}')
        if f'=== RUN   {parent}\n' not in text:
            unknown.append('no === RUN line of the parent')
        identity = (f'M1CONTROL observation={key} tree={tree} case={go_quote(entry["case"])} '
                    f'variant={go_quote(entry["variant"])} run={item["run"]}')
        if identity not in text:
            unknown.append('the parent did not name this observation, tree, case, variant and run')
        for line in text.splitlines():
            if 'M1 unknown:' in line:
                unknown.append('the parent read the run as unknown: ' + line.strip()[:500])
                break

        def parent_shows(verdict):
            outcomes = reading['outcomes']
            if verdict == OWNED:
                return (rec['exit'] == 0 and outcomes.get(parent) == ['pass'] and outcomes.get(parent_test) == ['pass']
                        and reading['package'] == ['pass'] and 'M1CONTROL verdict=owned' in text
                        and 'M1 missing ownership: ' not in text)
            return (rec['exit'] == 1 and outcomes.get(parent) == ['fail'] and outcomes.get(parent_test) == ['fail']
                    and reading['package'] == ['fail'] and 'M1 missing ownership: ' in text)

        # The child: its own exit and output, kept apart by the parent.
        child, child_out, child_err = {}, '', ''
        try:
            child = json.loads((evidence / 'child.json').read_text(encoding='utf-8'))
            child_out = (evidence / 'child-stdout.log').read_text(encoding='utf-8', errors='replace')
            child_err = (evidence / 'child-stderr.log').read_text(encoding='utf-8', errors='replace')
        except (OSError, ValueError) as error:
            unknown.append('the child\'s own record or output is missing: ' + type(error).__name__)
        levels = [parent, entry['original']] + entry['subtests']
        child_fail = test_name(*levels)
        fails = re.findall(r'^\s*--- FAIL: (\S+) \(', child_out, re.M)
        named = re.compile(r'^\s+' + re.escape(failure['file']) + ':' + str(failure['line']) + ': ' + failure['regex'], re.M)
        child_facts = {'exit': child.get('exit'), 'failed': fails, 'named_failure': bool(named.search(child_out)),
                       'child_fail': child_fail, 'timeout': child.get('timeout')}
        if child.get('exit') != expected['child_exit']:
            unknown.append(f"the child exited {child.get('exit')}, want {expected['child_exit']}: it fails at its forced read in both trees")
        if '-test.run=' + run_pattern(*levels) not in (child.get('argv') or []):
            unknown.append('the child was not started for exactly its selected original')
        for marker in FORBIDDEN:
            if marker in child_out or marker in child_err:
                unknown.append(f'the child printed {marker!r}')
        if child_fail not in fails:
            unknown.append('the child printed no --- FAIL of its selected original')
        strangers = [name for name in fails if name != child_fail and not child_fail.startswith(name + '/')]
        if strangers:
            unknown.append(f'the child failed tests other than its selected original: {strangers[:5]}')
        if not child_facts['named_failure']:
            unknown.append(f"the child did not fail by name at {failure['file']}:{failure['line']}")

        # The child's ownership events.
        records, problems = read_events(evidence / EVENTS_FILE)
        unknown += problems
        by_event, last_mono = {}, None
        for index, record in enumerate(records, 1):
            if (record['observation'] != key or record['tree'] != tree or record['case'] != entry['case']
                    or record['variant'] != entry['variant'] or record['run'] != item['run'] or record['seq'] != index):
                unknown.append(f'event {index} is not this observation\'s, or is out of sequence')
                break
            if last_mono is not None and record['mono_ns'] < last_mono:
                unknown.append(f'event {index} is earlier on the monotonic clock than the event before it')
            last_mono = record['mono_ns']
            by_event.setdefault(record['event'], []).append(record)

        def only(event):
            found = by_event.get(event, [])
            return found[0] if len(found) == 1 else None

        if not records or records[0]['event'] != 'schema' or records[0]['detail'] != EVENTS_SCHEMA:
            unknown.append('the events do not begin with the schema m1-ownership-events v1')
        selected = only('child.selected')
        if selected is None:
            unknown.append('the events hold no single child.selected')
        else:
            stated = [{'reader': read.get('reader'), 'ordinal': read.get('ordinal'), 'same_deadline_as': read.get('same_deadline_as'),
                       'chain': read.get('chain')} for read in selected['detail'].get('reads') or []]
            if stated != selection['reads'] or selected['detail'].get('kind') != selection['kind']:
                unknown.append('the child selected other reads than the manifest declares')
        for refusal in ('gate.failed', 'observer.failed'):
            for record in by_event.get(refusal, []):
                unknown.append(f"{refusal}: {record['detail'].get('reason') or record['detail'].get('error')}")
        forced_reads = [record for record in by_event.get('forced.read', []) if record['detail'].get('primary') is True]
        primary = forced_reads[0] if len(forced_reads) == 1 else None
        want_read = selection['reads'][0]
        outer = want_read['chain'][-1]
        if primary is None:
            unknown.append(f'the selected read was forced {len(forced_reads)} times, want exactly once')
        else:
            function, _, where = primary['frame'].partition(' ')
            ahead, spare = primary['detail'].get('ahead_ns'), primary['detail'].get('spare_ns')
            if primary['detail'].get('reader') != want_read['reader'] or primary['detail'].get('ordinal') != want_read['ordinal']:
                unknown.append('the forced read came through another reader or ordinal than the manifest declares')
            if where != f"{outer['file']}:{outer['line']}" or not (function == outer['function'] or function.startswith(outer['function'] + '.')):
                unknown.append(f"the forced read's frame is {primary['frame']!r}, want {outer['function']} at {outer['file']}:{outer['line']}")
            if not primary['deadline']:
                unknown.append('the forced read records no deadline')
            if want_read['reader'] == 'Bounded':
                if not (isinstance(ahead, int) and isinstance(spare, int) and 0 < ahead < spare):
                    unknown.append('the forced Bounded read is not inside its spare')
            elif ahead != FORCED_AHEAD_NS:
                unknown.append('the forced deadline is not 29 s ahead of the read')
        audit, verdict_event, done = only('audit'), only('audit.verdict'), only('child.observer.done')
        acquired = by_event.get('resource.acquired', [])
        completed = by_event.get('resource.completed', [])
        if audit is None or verdict_event is None:
            unknown.append('the events hold no single audit and no single verdict of it')
        elif primary is not None and not (primary['seq'] < audit['seq'] < verdict_event['seq']):
            unknown.append('the forced read, the audit and its verdict are not in that order')
        if done is None or not records or records[-1]['event'] != 'child.observer.done':
            unknown.append('the observer did not write its end as its last event')
        elif done['detail'].get('clean') is not True:
            unknown.append(f"the observer left {done['detail'].get('left')} behind")
        if verdict_event is not None:
            for reason in verdict_event['detail'].get('reasons') or []:
                unknown.append(f'the audit: {reason}')
            for record in by_event.get('dispose', []):
                if record['seq'] < verdict_event['seq']:
                    unknown.append('the observer ended a resource before it wrote its verdict')
                    break
        if primary is not None:
            before = [record for record in acquired if record['seq'] < primary['seq']]
            entries = [record for record in by_event.get('entry', []) if record['seq'] < primary['seq']]
            if selection['acquire'] == 'before-read' and (not before or not entries):
                unknown.append('no resource was acquired, or no entry of its worker was seen, before the forced read')
            if selection['acquire'] == 'never' and (acquired or any(held.get('state') != 'absent' for held in (
                    (audit['detail'].get('resources') or []) if audit is not None else []))):
                unknown.append('this tree\'s read is declared ahead of the acquisition, and a resource was acquired')
        resources = {held.get('resource'): held for held in ((audit['detail'].get('resources') or []) if audit else [])}
        live = sorted(name for name, held in resources.items() if held.get('state') == 'live')
        observed = verdict_event['detail'].get('verdict') if verdict_event else None

        def completion(name):
            return [record for record in completed if record['detail'].get('resource') == name]

        if observed == OWNED and audit is not None and primary is not None:
            if live:
                unknown.append(f'the audit says owned with {live} live')
            held_any = [name for name, held in resources.items() if held.get('state') != 'absent']
            if selection['acquire'] == 'before-read' and not held_any:
                unknown.append('the audit says owned and lists no resource the case acquired before the read')
            for name, held in resources.items():
                if held.get('state') == 'absent':
                    continue
                if held.get('state') != 'completed':
                    unknown.append(f'{name} is {held.get("state")} in an audit that says owned')
                elif held.get('kind') in ('goroutine', 'operation') and not any(
                        primary['seq'] < record['seq'] < audit['seq'] for record in completion(name)):
                    unknown.append(f'{name} is completed with no completion written between the forced read and the audit')
                elif held.get('kind') == 'process' and (held.get('evidence') or {}).get('same_process_still_there') is not False:
                    unknown.append(f'{name} is completed and its process is still in /proc')
        if observed == MISSING and audit is not None:
            for name in live:
                if any(record['seq'] < audit['seq'] for record in completion(name)):
                    unknown.append(f'{name} is live in the audit and had written its completion before it')
            if wanted == MISSING and not set(entry['live_at_base']) <= set(live):
                unknown.append(f"the audit's live resources {live} are not the ones the inventory names for the base: {entry['live_at_base']}")
        if audit is not None and primary is not None:
            unknown += self.kind_rules(entry, tree, by_event, primary, audit, resources, observed)

        if observed not in (OWNED, MISSING) and not unknown:
            unknown.append(f'the audit\'s verdict is {observed!r}')
        status = forced.get('status')
        if unknown:
            verdict = UNKNOWN
        elif observed == wanted and parent_shows(wanted) and status == FORCED_GO_STATUS[wanted]:
            verdict = EXPECTED
        elif observed != wanted and parent_shows(observed) and status == FORCED_GO_STATUS[observed]:
            verdict = CONTRARY
            unknown = []
        elif not parent_shows(observed):
            verdict = UNKNOWN
            unknown.append(f"the parent's own exit and outcome do not show the audit's verdict {observed}: exit {rec['exit']}, "
                           f"{json.dumps(facts['outcomes'])}")
        else:
            verdict = UNKNOWN
            unknown.append(f'forced-go.sh v3 read the native run as status {status!r} ({forced.get("reason")}), where the '
                           f'audit\'s verdict {observed} needs {FORCED_GO_STATUS[observed]}')
        reasons = list(unknown)
        if verdict == CONTRARY:
            reasons = [f'every premise held and the audit says {observed}, where {tree} is expected to show {wanted}']
        classification = {
            'observation': key, 'wanted': wanted, 'label': expected.get('label'), 'observed': observed, 'verdict': verdict,
            'unknown': unknown, 'reasons': reasons, 'parent': facts, 'child': child_facts, 'child_record': child,
            'events': {'count': len(records), 'by_event': {name: len(found) for name, found in sorted(by_event.items())},
                       'forced_read': primary, 'audit': audit, 'audit_verdict': verdict_event, 'observer_done': done,
                       'acquired': acquired, 'completed': completed, 'entries': by_event.get('entry', []),
                       'owner_cleanup': by_event.get('owner.cleanup', []), 'holds': by_event.get('hold.armed', [])
                       + by_event.get('hold.parked', []) + by_event.get('hold.released', []),
                       'disposed': by_event.get('dispose', []), 'after_return': by_event.get('after.return', [])},
            'live': live, 'resources': resources, 'forced_go': forced,
        }
        return verdict, reasons, classification

    # ---- frozen: method M1Proof.kind_rules (producer lines 1958-2027, sha256 7dfcc2000d2a0294d5a8506c90ceb5bf163bbc2f6f803f2a32fa0c09afa63b0b)
    def kind_rules(self, entry, tree, by_event, primary, audit, resources, observed):
        """What a case's own events must show beyond the common record: the pause cases' observer and
        the head's join, and the consumer cases' stop."""
        problems, kind = [], entry['kind']
        cleanups = {record['detail'].get('step'): record for record in by_event.get('owner.cleanup', [])}
        acquired = {record['detail'].get('resource'): record for record in by_event.get('resource.acquired', [])}
        completed = {record['detail'].get('resource'): record for record in by_event.get('resource.completed', [])}
        if kind in ('stop', 'resume'):
            lock, operation = acquired.get('observer-lock'), acquired.get('operation')
            evidence = (resources.get('operation') or {}).get('evidence') or {}
            observer = evidence.get('observer') or {}
            if audit['detail'].get('boundary') != 'pre-pool':
                problems.append('the pause audit is not the pre-pool cleanup')
            if lock is None or operation is None or lock['detail'].get('rows') != 1 or not lock['seq'] < operation['seq'] < primary['seq']:
                problems.append('the observer did not take its one-row lock before the operation started and the read')
            if observer.get('transaction_still_open') is not True:
                problems.append('the observer\'s transaction was not the same one at the audit: its lock was not held until then')
            released = [record for record in by_event.get('dispose', []) if record['detail'].get('resource') == 'observer-lock']
            if len(released) != 1 or released[0]['detail'].get('closed') is not True:
                problems.append('the observer was not released once, after the verdict, and closed')
            if kind == 'resume' and not by_event.get('bound'):
                problems.append('Resume was not handed its write bound')
            answer = (completed.get('operation') or {}).get('detail') or {}
            if observed == MISSING and len(observer.get('blocked_backends') or []) != 1:
                problems.append('the live operation is not the one backend that waits on the observer at the audit')
            if observed == OWNED:
                steps = [cleanups.get(step) for step in ('cancel', 'join-begins', 'join-ended')]
                done = completed.get('operation')
                if any(step is None for step in steps) or done is None:
                    problems.append('the head\'s cancel, join and the operation\'s return are not all written')
                elif not (primary['seq'] < steps[0]['seq'] < steps[1]['seq'] < done['seq'] < steps[2]['seq'] < audit['seq']
                          if kind == 'resume' else
                          primary['seq'] < steps[0]['seq'] < done['seq'] < steps[2]['seq'] < audit['seq']):
                    problems.append('the read, the head\'s cancel, its join, the operation\'s return and the audit are not in order')
                elif steps[2]['detail'].get('how') != 'returned':
                    problems.append('the head\'s join did not end on the operation\'s return')
                if kind == 'stop' and answer.get('errors_is_context_canceled') is not True:
                    problems.append('the stop did not answer an error that wraps context.Canceled')
                if kind == 'resume':
                    teardown = [record for record in by_event.get('forced.read', [])
                                if record['detail'].get('reader') == 'teardownDeadlineOf']
                    if len(teardown) != 1 or teardown[0]['deadline'] != primary['deadline']:
                        problems.append('the join\'s teardown read was not forced to the read\'s own deadline D')
                    if (answer.get('errors_is_context_deadline_exceeded') is not True or answer.get('begun_write_error') is not True
                            or answer.get('errors_is_context_canceled') is not False):
                        problems.append('Resume did not answer context.DeadlineExceeded on a begun write')
                    if not isinstance(answer.get('elapsed_ns'), int) or answer['elapsed_ns'] < RESUME_WRITE_NS:
                        problems.append('Resume returned before its write bound W had passed')
                    if steps[1] is not None and steps[1]['detail'].get('operation_returned') is not False:
                        problems.append('Resume had returned when the head\'s join began')
        if kind == 'consumer':
            if audit['detail'].get('boundary') != 'owner-boundary':
                problems.append('the consumer audit is not at the owner\'s boundary')
            if entry['options'].get('entry') == 'handler-signal' and not any(
                    record['seq'] < primary['seq'] for record in by_event.get('signal.received', [])):
                problems.append('the handler\'s entered signal was not received before the read')
            if entry['options'].get('hold') == 'consume':
                armed = [record for record in by_event.get('hold.armed', []) if record['seq'] < primary['seq']]
                freed = by_event.get('hold.released', [])
                if len(armed) != 1 or len(freed) != 1 or freed[0]['seq'] < primary['seq']:
                    problems.append('the consumers\' lock was not held from before the read and let go once after it')
            if observed == OWNED:
                stop, joined, done = cleanups.get('stop-requested'), cleanups.get('joined'), completed.get('consumer-run')
                if stop is None or joined is None or done is None:
                    problems.append('the head\'s stop, its join and the run\'s return are not all written')
                elif not primary['seq'] < stop['seq'] < done['seq'] < joined['seq'] < audit['seq']:
                    problems.append('the read, the head\'s stop, the run\'s return, its join and the audit are not in order')
                elif stop['detail'].get('run_returned') is not False:
                    problems.append('the run had returned before the head\'s stop began')
        return problems

    # ---- frozen: method M1Proof.run_ordinary (producer lines 2047-2065, sha256 84e1ff84e8175543d56900d3727d86d229ffeb857b109996a6bd462b346cef3a)
    def run_ordinary(self, item):
        m2, root = self.m2, self.roots[item['key']]
        binary = self.ordinary_binaries[root['package']]
        if sha256_file(binary['path']) != binary['sha256']:
            raise Unknown('the ordinary test binary changed after its compile')
        argv = self.test2json(root['import_path'], binary['path'], root['root'])
        cwd = self.trees['F'] / self.manifest['layout']['module'] / self.manifest['packages'][root['package']]['dir']
        item.update(declared_argv=root['argv'], precompiled_argv=root['precompiled']['run'], declared_in=root['declared_in'],
                    binary={key: str(value) if key == 'path' else value for key, value in binary.items()},
                    tree_commit=self.record['trees']['F']['commit'], env_delta={})
        rec = m2.run_step(item['key'], argv, cwd, cap=RUN_SECONDS + 180, kind='ordinary')
        item.update(argv=rec['argv'], cwd=rec['cwd'], exit=rec['exit'], timed_out=rec['timed_out'],
                    lost_children=rec['lost_children'], seconds=rec.get('seconds'), timing=m2.go_timing(rec, root['root']))
        verdict, reasons = m2.named_judgement(root['root'], rec)
        reading = read_go_output(m2.stdout_text(rec).encode('utf-8', 'replace'))
        item['reading'] = {key: reading[key] for key in ('events', 'alarm', 'failed', 'skipped', 'package')}
        if verdict == PASS and (reading['skipped'] or reading['outcomes'].get(root['root']) != ['pass']):
            verdict, reasons = UNKNOWN, [f"the root did not pass by its own name with no skip: skipped {reading['skipped'][:5]}"]
        return verdict, reasons

    # ---- frozen: method M1Proof.ordinary_of_surface (producer lines 2067-2070, sha256 ce6f905b67ca713227e89a74ddd8ed6f1cb3396a7c3800cedd7e86797eff079e)
    def ordinary_of_surface(self):
        for item in self.primaries:
            if item['kind'] == 'ordinary' and item['key'] not in self.carried:
                self.observe(item, self.run_ordinary)
