#!/usr/bin/env python3
"""Prepare a source-only rebind of the retained task153 inventory.

Usage: python3 rebind_inventory.py INPUT_INVENTORY_DIR H B OUT_DIR WORKSPACE
       python3 rebind_inventory.py INPUT_INVENTORY_DIR C1 B OUT_DIR WORKSPACE --tooling-smoke

Python 3.9+ and Git are sufficient. No dependencies, shell execution, working-tree
reads, ref resolution, census searches, test runs, or publication are performed.
H and B must be full, locally available SHA-1 commit object IDs. OUT_DIR must not
exist and must be beneath this helper's directory. Exit 0 means preparation
succeeded, NOT that citations, capture refresh, semantics, or publication passed.
Pending decisions and exact unexecuted capture argv are written to rebind-report.json.

Schema assumptions: the four task153 JSON/Markdown files; summary.binding matches
evidence.{head,base}; citation_rebinding contains 279 occurrences/1298 lines;
historical_captures has 28 entries; historical_citation_rebinding has 279 entries;
sources[revision][path] contains exit/stdout/sha256; citations start B: or H:.
citation, canonical_line and row_text/historical_row_text keep the original ledger
identity. current_citation/current_row_text and lines[].new_* are the new projection.
Old source fields stay original; previous_* becomes the retained input binding.
Deleted historical mappings are not resurrected by searching for similar text.
Changed Go source maps only within a unique identical top-level declaration,
using bidirectionally agreeing equal blocks and unique exact context windows.
Other changed source or ambiguous regions require adjudication. No rename guess.
"""

import argparse
import collections
import copy
import difflib
import fnmatch
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shlex
import subprocess
import sys

FILES = ('inventory.md', 'semantic-summary.json', 'evidence.json', 'correction-record.json')
HISTORY_KEYS = ('historical_captures', 'historical_citation_rebinding',
                'historical_semantic_review', 'historical_semantic_review_status',
                'binding_history', 'input_documents', 'task153_correction_sources',
                'task153_capture_refresh', 'task153_citation_line_changes', 'task153_source_delta')
SHA = re.compile(r'[0-9a-f]{40}\Z')
CITATION = re.compile(r'(?:(?P<side>[BH]):)?(?P<path>(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\.(?:go|sql|bzl|ts|jsonl)):(?P<ranges>\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)')
TOKEN = re.compile(
    CITATION.pattern
    + r'|(?<![A-Za-z0-9/])(?:(?P<short_side>[BH])\s*)?:(?P<short_ranges>\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)'
    + r'|\b(?P<label>call|matches|match|changed|assignment)(?P<label_ranges>\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)')
MENTION = re.compile(r'(?<![A-Za-z0-9_./-])((?:[A-Za-z0-9_.-]+/)*[A-Za-z0-9_.-]+\.(?:go|sql|bzl|ts|jsonl))\b')
DECLARATION = re.compile(r'^(?:func\s+(?:\([^\n]*?\)\s+)?[A-Za-z_]\w*|(?:type|var|const)\s+[A-Za-z_]\w*)\b')
STATUS = 'Prepared source-binding delta only; pending parent and independent review; do not publish'


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def canonical_hash(value):
    return digest(json.dumps(value, sort_keys=True, ensure_ascii=False, separators=(',', ':')).encode())


def save_json(path, value):
    path.write_text(json.dumps(value, indent=2, ensure_ascii=False) + '\n', encoding='utf-8')


def safe_path(path):
    require(isinstance(path, str) and path and '\x00' not in path and '\n' not in path,
            'Invalid repository path')
    p = PurePosixPath(path)
    require(not p.is_absolute() and all(part not in ('.', '..') for part in p.parts)
            and not path.startswith('-'), 'Unsafe repository path: ' + path)
    return path


def expand_ranges(text):
    result = []
    for part in text.split(','):
        bounds = [int(x) for x in part.split('-')]
        lo, hi = bounds[0], bounds[-1]
        require(0 < lo <= hi and hi - lo < 100000, 'Invalid citation range: ' + text)
        result.extend(range(lo, hi + 1))
    return result


def ranges(numbers):
    numbers = sorted(set(numbers))
    groups = []
    for number in numbers:
        if groups and groups[-1][-1] + 1 == number:
            groups[-1].append(number)
        else:
            groups.append([number])
    return ','.join(str(g[0]) if len(g) == 1 else '%d-%d' % (g[0], g[-1]) for g in groups)


class Git:
    BASE = ['git', '--no-optional-locks', '--literal-pathspecs', '-c', 'core.fsmonitor=false',
            '-c', 'core.quotePath=false']

    def __init__(self, workspace):
        self.workspace = str(workspace)
        self.reads = []
        self.blobs = {}
        self.batch = None
        self.env = dict(os.environ, GIT_OPTIONAL_LOCKS='0', GIT_NO_REPLACE_OBJECTS='1',
                        GIT_NO_LAZY_FETCH='1', GIT_TERMINAL_PROMPT='0', GIT_PAGER='cat')
        for key in ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_COMMON_DIR',
                    'GIT_OBJECT_DIRECTORY', 'GIT_ALTERNATE_OBJECT_DIRECTORIES'):
            self.env.pop(key, None)

    def run(self, argv, allowed=(0,)):
        command = self.BASE + argv
        p = subprocess.run(command, cwd=self.workspace, env=self.env,
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120)
        record = {'argv': argv, 'command': shlex.join(command), 'cwd': self.workspace,
                  'exit': p.returncode, 'stdout_sha256': digest(p.stdout),
                  'stderr_sha256': digest(p.stderr)}
        self.reads.append(record)
        require(p.returncode in allowed, '%s failed (%s): %s' %
                (shlex.join(command), p.returncode, p.stderr.decode('utf-8', 'replace')))
        return p.stdout, p.stderr, record

    def commit(self, revision):
        require(SHA.fullmatch(revision), 'Expected a full 40-character commit SHA, not a ref: ' + revision)
        raw, _, read = self.run(['cat-file', 'commit', revision])
        headers = raw.split(b'\n\n', 1)[0].splitlines()
        tree = next(line[5:].decode('ascii') for line in headers if line.startswith(b'tree '))
        parents = [line[7:].decode('ascii') for line in headers if line.startswith(b'parent ')]
        return {'commit': revision, 'tree': tree, 'parents': parents, 'object_read': read}

    def blob(self, revision, path):
        """Read revision:path through one cat-file --batch process; absence is recorded, not raised."""
        safe_path(path)
        key = (revision, path)
        if key not in self.blobs:
            require(SHA.fullmatch(revision), 'Blob revision must be an immutable SHA')
            if self.batch is None:
                self.batch = subprocess.Popen(self.BASE + ['cat-file', '--batch'], cwd=self.workspace,
                                              env=self.env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                              stderr=subprocess.DEVNULL)
            spec = (revision + ':' + path).encode('utf-8')
            self.batch.stdin.write(spec + b'\n')
            self.batch.stdin.flush()
            header = self.batch.stdout.readline()
            require(header.endswith(b'\n'), 'git cat-file --batch stopped before answering ' + spec.decode())
            if header == spec + b' missing\n':
                raw, present = b'', False
            else:
                fields = header.split()
                require(len(fields) == 3 and fields[1] == b'blob',
                        'Not a blob: ' + header.decode('utf-8', 'replace').strip())
                raw = self.batch.stdout.read(int(fields[2]))
                require(len(raw) == int(fields[2]) and self.batch.stdout.read(1) == b'\n',
                        'Short git cat-file --batch read: ' + spec.decode())
                present = True
            record = {'argv': ['cat-file', '--batch'], 'object': spec.decode(),
                      'command': shlex.join(self.BASE + ['cat-file', '--batch']),
                      'equivalent_command': shlex.join(['git', 'cat-file', 'blob', spec.decode()]),
                      'cwd': self.workspace, 'exit': 0 if present else None, 'present': present,
                      'stdout_sha256': digest(raw), 'stderr_sha256': None}
            self.reads.append(record)
            self.blobs[key] = dict(record, stdout=raw.decode('utf-8'), stderr=None, sha256=digest(raw))
        return self.blobs[key]

    def close(self):
        if self.batch is not None:
            self.batch.stdin.close()
            require(self.batch.wait(timeout=60) == 0, 'git cat-file --batch failed')
            self.batch = None

    def changes(self, before, after):
        raw, _, _ = self.run(['diff', '--no-ext-diff', '--no-textconv', '--no-renames',
                              '--name-status', '-z', before, after, '--'])
        parts = raw.decode('utf-8').split('\x00')
        require(parts[-1] == '', 'Unexpected git diff name-status framing')
        parts.pop()
        require(len(parts) % 2 == 0, 'Unexpected git diff name-status shape')
        return [{'status': parts[i], 'path': safe_path(parts[i + 1])} for i in range(0, len(parts), 2)]


def declarations(lines):
    starts = [(i, line) for i, line in enumerate(lines) if DECLARATION.match(line)]
    result = collections.defaultdict(list)
    for n, (start, key) in enumerate(starts):
        end = starts[n + 1][0] if n + 1 < len(starts) else len(lines)
        result[key].append((start, end))
    return result




def equal_alignment(a, b):
    result = {}
    for tag, i, end, j, other_end in difflib.SequenceMatcher(None, a, b, autojunk=False).get_opcodes():
        if tag == 'equal':
            result.update((i + k, j + k) for k in range(end - i))
    return result


class SourceMap:
    def __init__(self, old_text, new_text, path, new_exists=True):
        self.old = old_text.splitlines()
        self.new = new_text.splitlines()
        self.mapping = {}
        self.reasons = {}
        if not new_exists:
            self.reasons = dict.fromkeys(range(1, len(self.old) + 1), 'file_deleted')
            return
        if old_text == new_text:
            self.mapping = {i: i for i in range(1, len(self.old) + 1)}
            return
        self.reasons = dict.fromkeys(range(1, len(self.old) + 1), 'unresolved_changed_source')
        if not path.endswith('.go'):
            return
        old_scopes, new_scopes = declarations(self.old), declarations(self.new)
        for key, old_matches in old_scopes.items():
            if len(old_matches) != 1 or len(new_scopes.get(key, [])) != 1:
                for start, end in old_matches:
                    self.reasons.update(dict.fromkeys(range(start + 1, end + 1), 'scope_deleted_replaced_or_ambiguous'))
                continue
            start, end = old_matches[0]
            new_start, new_end = new_scopes[key][0]
            a, b = self.old[start:end], self.new[new_start:new_end]
            if a == b:
                self.mapping.update((start + k + 1, new_start + k + 1) for k in range(len(a)))
                continue
            if len(a) * len(b) > 1000000:
                continue
            window_counts = {}
            for size in range(3, min(12, len(a) + 1)):
                window_counts[size] = (
                    collections.Counter(tuple(a[k:k + size]) for k in range(len(a) - size + 1)),
                    collections.Counter(tuple(b[k:k + size]) for k in range(len(b) - size + 1)))
            forward, backward = equal_alignment(a, b), equal_alignment(b, a)
            for i, j in forward.items():
                if backward.get(j) != i:
                    continue
                proven = False
                for size in range(3, min(12, len(a) + 1)):
                    for lo in range(max(0, i - size + 1), min(i, len(a) - size) + 1):
                        target_lo = j - (i - lo)
                        window = a[lo:lo + size]
                        if (target_lo >= 0 and b[target_lo:target_lo + size] == window
                                and window_counts[size][0][tuple(window)] == 1
                                and window_counts[size][1][tuple(window)] == 1
                                and any(len(re.sub(r'\W', '', line)) >= 12 for line in window)):
                            proven = True
                            break
                    if proven:
                        break
                if proven:
                    self.mapping[start + i + 1] = new_start + j + 1

    def line(self, number):
        require(isinstance(number, int) and 0 < number <= len(self.old),
                'Citation outside retained source: ' + str(number))
        target = self.mapping.get(number)
        if target is not None:
            require(self.old[number - 1] == self.new[target - 1], 'Non-equal source mapping')
            return target, 'equal'
        return None, self.reasons.get(number, 'ambiguous_context')


class Binder:
    def __init__(self, evidence, git, old_head, old_base, head, base):
        self.evidence, self.git = evidence, git
        self.old_head, self.old_base, self.head, self.base = old_head, old_base, head, base
        self.original_revisions = set(evidence['sources'])
        self.maps = {}
        self.pending = []
        self.semantic_refs = []

    def retained_source(self, revision, path):
        source = (self.evidence['sources'].get(revision, {}).get(path)
                  or self.evidence.get('rebind_sources', {}).get(revision, {}).get(path))
        if source is None:
            source = self.git.blob(revision, path)
            self.evidence.setdefault('rebind_sources', {}).setdefault(revision, {})[path] = source
        require(source['exit'] == 0, 'Retained source missing: ' + revision + ':' + path)
        require(digest(source['stdout'].encode()) == source['sha256'], 'Retained source hash mismatch: ' + path)
        return source

    def source_map(self, side, path):
        path = safe_path(path)
        before, after = (self.old_head, self.head) if side == 'H' else (self.old_base, self.base)
        key = (before, after, path)
        if key not in self.maps:
            old = self.retained_source(before, path)
            if before == after:
                new = old
            else:
                new = self.git.blob(after, path)
                bank = 'rebind_sources' if after in self.original_revisions else 'sources'
                self.evidence.setdefault(bank, {}).setdefault(after, {}).setdefault(path, new)
            self.maps[key] = SourceMap(old['stdout'], new['stdout'], path, new['exit'] == 0)
        return self.maps[key]

    def citation(self, side, path, numbers):
        mapping = self.source_map(side, path)
        mapped, missing = [], []
        for number in numbers:
            target, status = mapping.line(number)
            if target is None:
                missing.append({'previous_line': number, 'status': status})
            else:
                mapped.append(target)
        short = path.removeprefix('packages/daemon/internal/')
        text = side + ':' + short + ':' + (ranges(mapped) if mapped else '[no-established-mapping]')
        if missing:
            text += ' [unmapped previous ' + ranges([x['previous_line'] for x in missing]) + ']'
        return text, missing

    def ledger(self):
        for index, entry in enumerate(self.evidence['citation_rebinding']):
            side = entry['citation'].split(':', 1)[0]
            require(side in ('B', 'H'), 'Unrecognized canonical citation side')
            target = self.head if side == 'H' else self.base
            previous = entry['new_revision']
            require(previous == (self.old_head if side == 'H' else self.old_base), 'Unexpected active citation revision')
            entry['occurrence_id'] = index + 1
            entry['previous_revision'] = previous
            entry['previous_command'] = entry['new_command']
            entry['new_revision'] = target
            if target != previous:
                entry['new_command'] = 'git cat-file blob ' + shlex.quote(target + ':' + entry['path'])
                entry['new_read_method'] = 'git cat-file --batch; content is byte-identical to new_command output'
            mapping = self.source_map(side, entry['path'])
            current = []
            for line in entry['lines']:
                prior_number, prior_source, prior_status = line['new_line'], line['new_source'], line['status']
                line.update(previous_line=prior_number, previous_source=prior_source, previous_status=prior_status)
                if prior_number is None:
                    line.update(new_line=None, new_source=None, status='retained_unmapped_history',
                                resolution='Retained unmapped/deleted/replaced history; no source equality, current absence, or resurrection inferred at the new binding.')
                    self.pending.append({'kind': 'historical_null_not_revalidated', 'occurrence_id': index + 1,
                                         'path': entry['path'], 'old_line': line['old_line'],
                                         'previous_status': prior_status})
                    continue
                require(mapping.old[prior_number - 1] == prior_source, 'Retained ledger/source mismatch: ' + entry['citation'])
                number, status = mapping.line(prior_number)
                line.update(new_line=number, new_source=mapping.new[number - 1] if number is not None else None,
                            status=status, resolution=('Exact source equality within the same unique declaration or byte-identical file.'
                                                       if number is not None else 'No safe equal mapping. Manual source-citation adjudication required; no anchor guessed.'))
                if number is not None:
                    current.append(number)
                else:
                    self.pending.append({'kind': 'ledger_line', 'occurrence_id': index + 1,
                                         'path': entry['path'], 'previous_line': prior_number, 'status': status})
            short = entry['path'].removeprefix('packages/daemon/internal/')
            unresolved = sum(line['new_line'] is None for line in entry['lines'])
            entry['current_citation'] = side + ':' + short + ':' + (ranges(current) if current else '[no-established-mapping]')
            if unresolved:
                entry['current_citation'] += ' [%d unmapped historical lines]' % unresolved
            if 'current_disposition' in entry:
                entry['current_disposition_bound_to'] = previous
                entry['current_disposition_status'] = 'Semantic statement retained from the input binding; not re-adjudicated at the new binding.'
                if mapping.old != mapping.new:
                    self.pending.append({'kind': 'disposition_review', 'occurrence_id': index + 1,
                                         'path': entry['path'],
                                         'reason': 'Cited source path changed; the retained current_disposition needs review.'})
            entry['current_row_text'] = '| %d | `%s` | %s |' % (index + 1, entry['current_citation'],
                                                                      'pending source adjudication' if unresolved else 'source text equal; no semantic re-verdict')

    def refresh_summary(self, value, pointer='', inherited='H', inherited_path=None):
        if isinstance(value, list):
            return [self.refresh_summary(v, pointer + '/' + str(i), inherited, inherited_path) for i, v in enumerate(value)]
        if isinstance(value, dict):
            if {'revision', 'path', 'range', 'lines'} <= value.keys():
                side = 'H' if value['revision'] == self.old_head else 'B' if value['revision'] == self.old_base else None
                if side is None:
                    return copy.deepcopy(value)
                path = value['path']
                mapping = self.source_map(side, path)
                refreshed = copy.deepcopy(value)
                refreshed['previous_revision'] = value['revision']
                refreshed['revision'] = self.head if side == 'H' else self.base
                refreshed['command'] = 'git cat-file blob ' + shlex.quote(refreshed['revision'] + ':' + path)
                new_source = (self.evidence['sources'].get(refreshed['revision'], {}).get(path)
                              or self.evidence.get('rebind_sources', {}).get(refreshed['revision'], {}).get(path))
                refreshed['source_sha256'] = new_source['sha256']
                lines = []
                for line in value['lines']:
                    old_number = line['line']
                    require(mapping.old[old_number - 1] == line['source'], 'Summary source excerpt mismatch')
                    number, status = mapping.line(old_number)
                    lines.append({'previous_line': old_number, 'line': number,
                                  'source': mapping.new[number - 1] if number else None, 'status': status})
                    if number is None:
                        self.pending.append({'kind': 'summary_excerpt', 'json_pointer': pointer,
                                             'path': path, 'previous_line': old_number, 'status': status})
                refreshed['lines'] = lines
                mapped = [line['line'] for line in lines if line['line'] is not None]
                refreshed['range'] = ([min(mapped), max(mapped)] if len(mapped) == len(lines)
                                       and mapped == list(range(min(mapped), max(mapped) + 1)) else None)
                refreshed['mapped_ranges'] = ranges(mapped)
                return refreshed
            result = {}
            local_path = inherited_path
            for key in ('head', 'head_source', 'head_identity_types', 'base'):
                if isinstance(value.get(key), str):
                    match = CITATION.search(value[key])
                    if match:
                        local_path = self.full_path(match.group('path'))
                        break
            for key, item in value.items():
                side = 'B' if key == 'base' or key.startswith('base_') else inherited
                if key.startswith(('old_', 'historical_', 'previous_')) or key in ('diff_hunk', 'census'):
                    result[key] = copy.deepcopy(item)
                elif key == 'declaration_line' and isinstance(item, int) and local_path:
                    number, status = self.source_map('H', local_path).line(item)
                    result[key] = number
                    if number is None:
                        self.pending.append({'kind': 'summary_declaration', 'json_pointer': pointer + '/' + key,
                                             'path': local_path, 'previous_line': item, 'status': status})
                else:
                    result[key] = self.refresh_summary(item, pointer + '/' + key, side, local_path)
            return result
        if not isinstance(value, str):
            return value
        reference_path, reference_side = inherited_path, inherited

        def replace(match):
            nonlocal reference_path, reference_side
            original = match.group(0)
            if match.group('path'):
                reference_path = self.full_path(match.group('path'))
                reference_side = match.group('side') or inherited
                numbers = match.group('ranges')
                label = ''
            else:
                reference_side = match.group('short_side') or reference_side
                numbers = match.group('short_ranges') or match.group('label_ranges')
                label = (match.group('label') + ' ') if match.group('label') else ''
            side, path = reference_side, reference_path
            if path is None:
                current, missing = '[UNRESOLVED source citation: ' + original + ']', [{'reason': 'No unambiguous inherited source path'}]
            else:
                try:
                    current, missing = self.citation(side, path, expand_ranges(numbers))
                    current = label + current
                except ValueError as exc:
                    current, missing = '[UNRESOLVED source citation: ' + original + ']', [{'reason': str(exc)}]
            record = {'json_pointer': pointer, 'previous': original, 'current': current,
                      'side': side, 'path': path, 'unresolved': missing}
            self.semantic_refs.append(record)
            if missing:
                self.pending.append(dict(record, kind='summary_citation'))
            return current

        return TOKEN.sub(replace, value)

    @staticmethod
    def full_path(path):
        return path if path.startswith(('packages/', 'bazel/')) else 'packages/daemon/internal/' + path


def matching_paths(path, pathspecs):
    positive, negative = [], []
    for spec in pathspecs:
        if spec.startswith(':!'):
            negative.append(spec[2:])
        elif spec.startswith(':'):
            return None
        else:
            positive.append(spec)
    def matches(spec):
        return path == spec or path.startswith(spec.rstrip('/') + '/') or fnmatch.fnmatchcase(path, spec)
    return (not positive or any(matches(spec) for spec in positive)) and not any(matches(spec) for spec in negative)


def prepare_captures(evidence, git, old_head, old_base, head, base, changed_head, changed_base,
                     head_presence_changes, base_presence_changes):
    plan, captures = [], []
    for original in evidence['captures']:
        argv = original['argv']
        require(isinstance(argv, list) and all(isinstance(a, str) for a in argv), 'Capture argv schema mismatch')
        require(SHA.fullmatch(old_head) and SHA.fullmatch(old_base), 'Invalid retained binding')
        row = {'id': original['id'], 'retained_command': original['command'],
               'retained_capture_sha256': canonical_hash(original)}
        if original['id'].startswith('CEA-H-'):
            row.update(action='retain_historical', reason='Task153 delta evidence remains bound to its original commits.')
            captures.append(original)
            plan.append(row)
            continue
        replacements = {old_head: head, old_base: base}
        new_argv = []
        for argument in argv:
            for before, after in replacements.items():
                if argument == before or argument.startswith(before + ':'):
                    argument = after + argument[len(before):]
                    break
            new_argv.append(argument)
        row.update(argv=new_argv, command=shlex.join(['git'] + new_argv), cwd=git.workspace,
                   executed=False)
        if argv == new_argv:
            row.update(action='reuse_immutable', reason='Every immutable revision in argv is unchanged; not re-executed.')
            captures.append(original)
        elif original['id'] in ('identities', 'merge-base'):
            row.update(action='binding_objects_recorded', reason='Actual commit objects and merge bases recorded by fixed safe reads in rebind.binding; original capture preserved as historical.')
            captures.append(dict(id=original['id'], argv=new_argv, command=row['command'],
                                 execution_status='not_executed', exit=None, stdout=None, stderr=None,
                                 binding_evidence='rebind.binding', retained_capture='retained/evidence.json'))
        else:
            affected = None
            if '--' in argv:
                specs = argv[argv.index('--') + 1:]
                changed = set(changed_head if any(a == old_head or a.startswith(old_head + ':') for a in argv) else [])
                if base != old_base and any(a == old_base or a.startswith(old_base + ':') for a in argv):
                    changed.update(changed_base)
                decisions = [(path, matching_paths(path, specs)) for path in sorted(changed)]
                if all(match is not None for _, match in decisions):
                    affected = [path for path, match in decisions if match]
                if argv[:3] == ['ls-tree', '-r', '--name-only']:
                    presence_changes = set(head_presence_changes if old_head in argv else [])
                    if base != old_base and old_base in argv:
                        presence_changes.update(base_presence_changes)
                    presence_decisions = [matching_paths(path, specs) for path in presence_changes]
                    if all(match is False for match in presence_decisions):
                        affected = []
                        row['path_presence_equivalence'] = 'Only content modifications occur in scope; name-only tree membership is unchanged.'
            elif len(argv) == 2 and argv[0] == 'show' and ':' in argv[1]:
                revision, path = new_argv[1].split(':', 1)
                safe_path(path)
                source = git.blob(revision, path)
                if source['present']:
                    row.update(action='refresh_static_blob', actual_read=source['equivalent_command'],
                               reason='Pinned blob read through git cat-file --batch; the capture argv from data was not executed.')
                    captures.append(dict(id=original['id'], argv=['cat-file', 'blob', revision + ':' + path],
                                         command=source['equivalent_command'], read_method=source['command'],
                                         cwd=git.workspace, exit=0, stdout=source['stdout'], stderr=None,
                                         stdout_sha256=source['sha256'], stderr_sha256=None,
                                         execution_status='static_blob_read'))
                    plan.append(row)
                    continue
                row['reason_detail'] = 'The pinned path is absent at the new revision.'
            if affected == []:
                row.update(action='reuse_identical_scope',
                           reason=(row.get('path_presence_equivalence') or 'Scoped source bytes and presence are unchanged.')
                                  + ' Retained command/output stay at their actual executed revision; not re-executed.',
                           affected_paths=[])
                captures.append(original)
            else:
                row.update(action='pending_parent_execution', affected_paths=affected,
                           reason=('Scope intersects changed source; the retained search/diff is not re-executed by this binding helper.'
                                   if affected is not None else 'Cannot safely prove static scope equivalence; no capture command is executed from data.'))
                captures.append(dict(id=original['id'], argv=new_argv, command=row['command'], cwd=git.workspace,
                                     exit=None, stdout=None, stderr=None, execution_status='pending_parent_execution',
                                     retained_capture='retained/evidence.json', reason=row['reason']))
        plan.append(row)
    return captures, plan


def split_patch(text, paths):
    sections, current = {}, None
    for line in text.splitlines(keepends=True):
        if line.startswith('diff --git '):
            current = next((p for p in paths if line.rstrip('\n') == 'diff --git a/%s b/%s' % (p, p)), None)
            require(current is not None and current not in sections, 'Unexpected diff header: ' + line.strip())
            sections[current] = []
        require(current is not None, 'Patch text before the first diff header')
        sections[current].append(line)
    require(set(sections) == set(paths), 'Patch lacks a changed path: ' + ', '.join(sorted(set(paths) - set(sections))))
    return {path: ''.join(lines) for path, lines in sections.items()}


def path_mentions(text):
    """Every source path or bare file name, cited by line, symbol or prose."""
    paths, basenames = set(), set()
    for match in MENTION.finditer(text):
        if '/' in match.group(1):
            paths.add(Binder.full_path(match.group(1)))
        else:
            basenames.add(match.group(1))
    return paths, basenames


def narrative_citations(text):
    result = []
    for number, line in enumerate(text.splitlines(), 1):
        paths, basenames = path_mentions(line)
        shorthand = [m.group(0) for m in TOKEN.finditer(line) if not m.group('path')]
        if paths or basenames or shorthand:
            result.append({'line': number, 'paths': sorted(paths), 'basenames': sorted(basenames),
                           'shorthand': shorthand})
    return result


def json_strings(value, pointer):
    if isinstance(value, dict):
        if {'revision', 'path', 'range', 'lines'} <= value.keys():
            return  # Binder.refresh_summary rebinds pinned excerpts line by line and flags unmapped lines.
        for key, item in value.items():
            yield from json_strings(item, pointer + '/' + key)
    elif isinstance(value, list):
        for index, item in enumerate(value):
            yield from json_strings(item, pointer + '/' + str(index))
    elif isinstance(value, str):
        yield pointer, value


def prepare(args):
    source = Path(args.input_inventory_dir).resolve()
    output = Path(args.out_dir).resolve()
    root = Path(__file__).resolve().parent
    workspace = Path(args.workspace).resolve()
    require(output != root and root in output.parents, 'OUT_DIR must be a new child of the helper output directory')
    require(not output.exists(), 'OUT_DIR already exists; refusing to overwrite: ' + str(output))
    require(source != output and source not in output.parents, 'Output cannot be inside the authority inventory')
    require(SHA.fullmatch(args.head) and SHA.fullmatch(args.base), 'H and B must be full 40-character commit SHAs, not refs')
    raw = {name: (source / name).read_bytes() for name in FILES}
    evidence = json.loads(raw['evidence.json'])
    summary = json.loads(raw['semantic-summary.json'])
    correction = json.loads(raw['correction-record.json'])
    require(summary['schema_version'] == 1, 'Only retained summary schema_version 1 is supported')
    require(len(evidence['historical_captures']) == 28 and len(evidence['historical_citation_rebinding']) == 279,
            'Historical capture/citation counts differ from the task153 contract')
    require(len(evidence['citation_rebinding']) == 279 and sum(len(e['lines']) for e in evidence['citation_rebinding']) == 1298,
            'Expected exactly 279 citation occurrences and 1298 cited lines')
    old_head, old_base = evidence['head'], evidence['base']
    require(summary['binding']['head'] == old_head and summary['binding']['base'] == old_base,
            'Input summary/evidence binding mismatch')
    require(correction['binding'] == summary['binding'], 'Input correction binding mismatch')
    mixed = evidence['task153_correction_sources']['mixed_coverage']
    require(len(mixed) == len(correction['preserved_mixed_coverage']) == 3,
            'All three mixed-coverage disclosures are required')
    require([m['classification'] for m in mixed] == correction['preserved_mixed_coverage'],
            'Full mixed-coverage classifications disagree between evidence and correction record')
    preserved = {key: canonical_hash(evidence[key]) for key in HISTORY_KEYS}
    old_source_hashes = {revision: canonical_hash(bank) for revision, bank in evidence['sources'].items()}
    old_summary_history = canonical_hash(summary['binding_history'])
    old_summary_delta = canonical_hash(summary['task153_delta'])
    old_correction = copy.deepcopy(correction)
    git = Git(workspace)
    head_object, base_object = git.commit(args.head), git.commit(args.base)
    bases_raw, _, _ = git.run(['merge-base', '--all', args.head, args.base])
    merge_bases = bases_raw.decode().splitlines()
    head_changes = git.changes(old_head, args.head)
    base_changes = git.changes(old_base, args.base) if args.base != old_base else []
    binding = dict(summary['binding'], head=args.head, head_tree=head_object['tree'],
                   base=args.base, base_tree=base_object['tree'], head_parents=head_object['parents'],
                   base_parents=base_object['parents'], merge_bases=merge_bases,
                   merge_base_equals_base=merge_bases == [args.base],
                   previous_head=old_head, previous_head_tree=evidence['head_tree'],
                   previous_base=old_base, previous_base_tree=evidence['base_tree'], publication_status=STATUS)
    binding.pop('head_parent', None)
    if len(head_object['parents']) == 1:
        binding['head_parent'] = head_object['parents'][0]
    binding['binding_evidence'] = ['rebind.binding.head_object', 'rebind.binding.base_object', 'rebind.binding.merge_bases']
    captures, capture_plan = prepare_captures(
        evidence, git, old_head, old_base, args.head, args.base,
        [r['path'] for r in head_changes], [r['path'] for r in base_changes],
        [r['path'] for r in head_changes if r['status'] != 'M'],
        [r['path'] for r in base_changes if r['status'] != 'M'])
    binder = Binder(evidence, git, old_head, old_base, args.head, args.base)
    binder.ledger()
    historical_categories = copy.deepcopy(summary['categories'])
    summary['categories'] = binder.refresh_summary(summary['categories'], '/categories')
    for category in summary['categories']:
        category['retained_semantic_status'] = 'Input semantic statements and counts retained without a new verdict. Citation equality is not semantic approval; changed-path and absence claims require parent and independent review.'
    for category in summary['categories']:
        if 'census' in category:
            category['historical_census'] = category.pop('census')
            category['census_status'] = 'Retained historical counts, not recomputed or asserted at this binding; see capture plan.'
    narrative = narrative_citations(raw['inventory.md'].decode('utf-8'))
    disclosure_groups = [(group, item) for group in ('mixed_coverage', 'prior_v2')
                         for item in evidence['task153_correction_sources'][group]]
    cited_paths = ({e['path'] for e in evidence['citation_rebinding']}
                   | {r['path'] for r in binder.semantic_refs if r['path']}
                   | {path for item in narrative for path in item['paths']}
                   | {src['path'] for _, item in disclosure_groups for src in item['sources']})
    scoped_paths = set(evidence['sources'][old_head]) | cited_paths
    scoped_changed = [row for row in head_changes if row['path'] in scoped_paths]
    base_scoped_changed = [row for row in base_changes if row['path'] in set(evidence['sources'][old_base]) | cited_paths]
    disclosure_status = []
    for group, item in disclosure_groups:
        for index, src in enumerate(item['sources']):
            side = 'H' if src['revision'] == old_head else 'B' if src['revision'] == old_base else None
            status = {'group': group, 'id': item['id'], 'source_index': index, 'path': src['path'],
                      'previous_revision': src['revision'], 'previous_range': src['range']}
            if side is None:
                status['status'] = 'historical_revision_only'
                disclosure_status.append(status)
                continue
            mapping = binder.source_map(side, src['path'])
            mapped, unmapped = [], []
            for line in src['lines']:
                require(mapping.old[line['line'] - 1] == line['source'], 'Disclosure source mismatch: ' + item['id'])
                number, line_status = mapping.line(line['line'])
                if number is None:
                    unmapped.append({'previous_line': line['line'], 'status': line_status})
                else:
                    mapped.append(number)
            changed = mapping.old != mapping.new
            status.update(side=side, new_revision=args.head if side == 'H' else args.base,
                          mapped_lines=ranges(mapped), unmapped_lines=unmapped, path_changed=changed,
                          status='changed_source_review_required' if changed else 'source_unchanged')
            disclosure_status.append(status)
            if changed:
                binder.pending.append({'kind': 'disclosure_review', 'group': group, 'id': item['id'],
                                       'source_index': index, 'path': src['path'], 'unmapped_lines': unmapped,
                                       'reason': 'Preserved disclosure stays history; its pinned source changed at the new binding and needs review.'})
    changed_any = {row['path'] for row in scoped_changed} | {row['path'] for row in base_scoped_changed}
    changed_basenames = {path.rsplit('/', 1)[-1] for path in changed_any}
    narrative_worklist = []
    for item in narrative:
        hits = sorted(set(item['paths']) & changed_any)
        basename_hits = sorted(set(item['basenames']) & changed_basenames)
        if hits or basename_hits or (changed_any and item['shorthand'] and not item['paths']):
            narrative_worklist.append(dict(item, changed_paths=hits, changed_basenames=basename_hits))
            binder.pending.append({'kind': 'narrative_citation', 'retained_markdown_line': item['line'],
                                   'changed_paths': hits, 'changed_basenames': basename_hits,
                                   'shorthand_without_path': not item['paths']})
    cited_pointers = {r['json_pointer'] for r in binder.semantic_refs if r['path'] in changed_any}
    for pointer, text in json_strings(historical_categories, '/categories'):
        paths, basenames = path_mentions(text)
        hits = sorted(paths & changed_any)
        basename_hits = sorted(basenames & changed_basenames)
        if (hits or basename_hits) and pointer not in cited_pointers:
            binder.pending.append({'kind': 'summary_path_mention', 'json_pointer': pointer, 'changed_paths': hits,
                                   'changed_basenames': basename_hits,
                                   'reason': 'Retained statement names a changed path without a rebound line citation; semantic review required.'})
    pending_captures = [p for p in capture_plan if p['action'] == 'pending_parent_execution']
    line_counts = dict(collections.Counter(line['status'] for e in evidence['citation_rebinding'] for line in e['lines']))
    patch_parts, source_delta = [], []
    for side, before, after, changed in (('H', old_head, args.head, scoped_changed),
                                         ('B', old_base, args.base, base_scoped_changed)):
        if not changed:
            continue
        paths = [row['path'] for row in changed]
        patch_raw, _, _ = git.run(['diff', '--no-ext-diff', '--no-textconv', '--no-renames', '--unified=3',
                                   before, after, '--'] + paths)
        side_patch = patch_raw.decode('utf-8')
        sections = split_patch(side_patch, paths)
        patch_parts.append('# %s %s -> %s\n%s' % (side, before, after, side_patch))
        bank = 'rebind_sources' if after in old_source_hashes else 'sources'
        for row in changed:
            path = row['path']
            old = evidence['sources'].get(before, {}).get(path) or git.blob(before, path)
            new = git.blob(after, path)
            evidence.setdefault(bank, {}).setdefault(after, {}).setdefault(path, new)
            hunks = [{'previous_start': int(m[1]), 'previous_count': int(m[2] or 1),
                      'new_start': int(m[3]), 'new_count': int(m[4] or 1)}
                     for m in re.finditer(r'^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@', sections[path], re.M)]
            source_delta.append(dict(row, side=side, previous_revision=before, new_revision=after,
                                     previous_sha256=old['sha256'] if old['exit'] == 0 else None,
                                     new_sha256=new['sha256'] if new['exit'] == 0 else None,
                                     hunks=hunks, semantic_verdict=None))
    git.close()
    patch = ''.join(patch_parts)
    affected_paths = {r['path'] for r in source_delta}
    affected_refs = [r for r in binder.semantic_refs if r['path'] in affected_paths or r['unresolved']]
    report = {'schema_version': 1, 'issue': 'INFRA-4113', 'task': 158,
              'mode': 'TOOLING_SMOKE_ONLY_NOT_FINAL_H_EVIDENCE' if args.tooling_smoke else 'PREPARED_REBIND_NOT_APPROVED',
              'publication_status': STATUS, 'runtime_verdict': None, 'semantic_verdict': None,
              'helper_sha256': digest(Path(__file__).read_bytes()),
              'input_inventory_dir': str(source), 'input_files': {name: digest(data) for name, data in raw.items()},
              'binding': {'head_object': head_object, 'base_object': base_object, 'merge_bases': merge_bases},
              'source_delta': source_delta, 'all_changed_paths': head_changes, 'base_changed_paths': base_changes,
              'outside_retained_source_paths': [row for row in head_changes if row['path'] not in scoped_paths],
              'affected_semantic_citations': affected_refs, 'citation_status_counts': line_counts,
              'disclosure_source_status': disclosure_status, 'narrative_citation_worklist': narrative_worklist,
              'pending_adjudications': binder.pending, 'pending_captures': pending_captures,
              'capture_action_counts': dict(collections.Counter(p['action'] for p in capture_plan)),
              'semantic_limit': 'Only citation source equality and exact source delta are recorded. Retained semantic statements are not re-verdicts; changed paths, negative/count claims, and all pending citations require parent and independent review.',
              'base_change_limit': 'A changed chosen B also rebinds B citations and prepares affected base captures; no previous base absence/count claim is a new-B verdict.',
              'history_invariants': preserved, 'retained_source_revision_hashes': old_source_hashes,
              'mixed_coverage_hash': canonical_hash(mixed),
              'retained_categories_hash': canonical_hash(historical_categories)}
    summary['binding'] = binding
    summary['source_method'] = 'Retained inventory plus bounded immutable-object source/citation rebind. Fixed cat-file, merge-base and explicit-commit diff reads only. Historical census commands were not re-executed. See rebind-report.json and capture-plan.json for unrun commands and pending adjudications.'
    summary['verification'] = 'Source-binding preparation only. No repository build, test, lint, formatter, control, compatibility verdict, semantic approval or publication.'
    summary['rebind'] = {'mode': report['mode'], 'report': 'rebind-report.json',
                         'citation_rebinding': 'evidence.json citation_rebinding',
                         'retained_category_semantics': 'retained/semantic-summary.json categories',
                         'citation_status_counts': line_counts, 'pending_adjudication_count': len(binder.pending),
                         'pending_capture_count': len(pending_captures), 'semantic_verdict': None,
                         'retained_semantic_claims_status': 'Not re-adjudicated; no new source/compatibility result'}
    summary['old_entry_preservation']['current_rebind_counts'] = line_counts
    summary['old_entry_preservation']['exact_equal_mapped_lines'] = line_counts.get('equal', 0)
    summary['old_entry_preservation']['record'] = 'All 279 original occurrences and 1298 source lines retained. Current source equality/status counts are in current_rebind_counts; no deleted, replaced, or unresolved line receives a guessed anchor. Original task153 counts/statements remain in retained/semantic-summary.json.'
    summary['outstanding'] = dict(summary['outstanding'], rebind_report='rebind-report.json',
                                  rebind_pending_adjudications=len(binder.pending), rebind_pending_captures=len(pending_captures))
    summary['outstanding']['unresolved_source_citations_or_claims'] = binder.pending
    correction['binding'] = binding
    correction['rebind'] = {'report': 'rebind-report.json', 'input_files': report['input_files'],
                            'source_delta': source_delta, 'pending_adjudications': binder.pending,
                            'pending_captures': pending_captures, 'disclosure_source_status': disclosure_status,
                            'semantic_verdict': None}
    correction['unresolved_source_citations_or_claims'] = binder.pending
    correction['limits'] = STATUS + '. Full task153 correction history is retained unchanged in retained/correction-record.json and preserved_* fields.'
    evidence.update(head=args.head, head_tree=head_object['tree'], base=args.base, base_tree=base_object['tree'],
                    previous_head=old_head, publication_status=STATUS, captures=captures, semantic_review=summary)
    evidence['outstanding'] = summary['outstanding']
    evidence['rebind'] = dict(summary['rebind'], binding=report['binding'], input_files=report['input_files'])
    for key, expected in preserved.items():
        require(canonical_hash(evidence[key]) == expected, 'Historical field changed: ' + key)
    for revision, expected in old_source_hashes.items():
        require(canonical_hash(evidence['sources'][revision]) == expected, 'Retained source revision changed: ' + revision)
    require(canonical_hash(summary['binding_history']) == old_summary_history, 'Summary binding history changed')
    require(canonical_hash(summary['task153_delta']) == old_summary_delta, 'Task153 semantic delta history changed')
    require(correction['preserved_mixed_coverage'] == old_correction['preserved_mixed_coverage'], 'Mixed coverage disclosure changed')
    require(correction['preserved_prior_v2'] == old_correction['preserved_prior_v2'], 'Prior v2 disclosures changed')
    markdown = [
        '# INFRA-4113 retained inventory — source-binding delta', '',
        '**' + report['mode'] + '**. ' + STATUS + '.', '',
        '- H: `' + args.head + '`; T: `' + head_object['tree'] + '`.',
        '- H parents (all, in object order): ' + (', '.join('`' + p + '`' for p in head_object['parents']) or '(root commit)') + '.',
        '- B: `' + args.base + '`; tree: `' + base_object['tree'] + '`.',
        '- B parents (all): ' + (', '.join('`' + p + '`' for p in base_object['parents']) or '(root commit)') + '.',
        '- Actual merge bases: ' + ', '.join('`' + p + '`' for p in merge_bases) + '.', '',
        'This is the affected binding/citation delta of task153, not a new historical census. The full original inventory and every historical evidence field are preserved. No semantic re-verdict, test result, compatibility result or publication approval is supplied.', '',
        '## Current citation projection', '',
        'In evidence.json, citation, canonical_line, row_text and historical_row_text keep the original ledger identity. current_citation, current_row_text and lines[].new_* are the projection below. Null mappings stay deleted, replaced or unresolved. New source lines appear only in source-delta.patch, never as invented historical occurrences.', '',
        '| Occurrence | Current source citation | Scope |', '|---|---|---|']
    for entry in evidence['citation_rebinding']:
        entry['output_markdown_line'] = len(markdown) + 1
        markdown.append(entry['current_row_text'])
    def cell(value):
        return str(value).replace('|', '\\|')
    markdown += ['', '## Affected source and semantic citation delta', '',
                 'Exact source hunks: `source-delta.patch`. Hunk coordinates, source hashes and pending decisions: `rebind-report.json`. Semantics remain for the parent and independent reviewer to decide.', '',
                 '| Side | Status | Path | Hunks |', '|---|---|---|---:|']
    markdown += ['| %s | %s | `%s` | %d |' % (r['side'], r['status'], cell(r['path']), len(r['hunks'])) for r in source_delta]
    markdown += ['', 'semantic-summary.json citations in changed or unresolved sources. Statements are retained; only citation fields are refreshed.', '',
                 '| JSON pointer | Previous citation | Current citation |', '|---|---|---|']
    markdown += ['| `%s` | `%s` | `%s` |' % (cell(r['json_pointer']), cell(r['previous']), cell(r['current'])) for r in affected_refs]
    markdown += ['', '## Preserved disclosures at the new binding', '',
                 'The three mixed-coverage disclosures and five prior corrections stay unchanged in evidence.json `task153_correction_sources` and correction-record.json `preserved_*`. This table says only whether each pinned source changed or still maps; it is not a new verdict.', '',
                 '| Disclosure | Source | Path | Status | Mapped lines | Unmapped lines |', '|---|---:|---|---|---|---|']
    markdown += ['| %s | %d | `%s` | %s | %s | %s |' % (d['id'], d['source_index'], cell(d['path']), d['status'],
                                                       d.get('mapped_lines', ''), ranges([u['previous_line'] for u in d.get('unmapped_lines', [])]))
                 for d in disclosure_status]
    markdown += ['', '## Retained narrative citations needing re-render', '',
                 'Line numbers refer to `retained/inventory.md`, reproduced verbatim at the end. A narrative citation of a path that is byte-identical on its side remains line-accurate. These lines cite a changed path, or use shorthand with no path on the same line.', '',
                 '| Retained line | Changed paths |', '|---:|---|']
    markdown += ['| %d | %s |' % (w['line'], ', '.join('`%s`' % cell(p) for p in w['changed_paths'] + w['changed_basenames'])
                                   or 'shorthand without a path')
                 for w in narrative_worklist]
    markdown += ['', '## Capture refresh', '',
                 'See `capture-plan.json`. Immutable base-only captures are unchanged. Affected captures have null exit/stdout/stderr until the parent executes the exact argv and records the real result. A reused capture keeps its actual old command and output; source-scope equivalence is stated in the plan, not presented as a new execution.', '',
                 '## Retained task153 narrative — historical binding only', '',
                 'Everything below this heading is verbatim input history. Its H/B names, line citations, counts, execution statements and conclusions refer ONLY to the task153 binding, not the current H/B above. The current citation projection and pending adjudications take precedence for the new binding.', '',
                 raw['inventory.md'].decode('utf-8')]
    markdown_text = '\n'.join(markdown) + '\n'
    evidence['inventory_markdown'] = markdown_text
    evidence['inventory_markdown_sha256'] = digest(markdown_text.encode())
    report['git_reads'] = git.reads
    report['invariants_checked'] = ['279 occurrences / 1298 lines', '28 historical captures / 279 historical citations',
                                     'All named historical fields unchanged', 'Every old source revision unchanged',
                                     'Full three mixed disclosures and source references unchanged',
                                     'Summary binding_history and task153_delta unchanged',
                                     'All current nonnull source lines exact-equal and scope-constrained']
    output.mkdir()
    (output / 'retained').mkdir()
    for name, data in raw.items():
        (output / 'retained' / name).write_bytes(data)
    (output / 'inventory.md').write_text(markdown_text, encoding='utf-8')
    (output / 'source-delta.patch').write_text(patch, encoding='utf-8')
    save_json(output / 'semantic-summary.json', summary)
    save_json(output / 'evidence.json', evidence)
    correction['rebind_output_files'] = {name: digest((output / name).read_bytes())
                                          for name in ('inventory.md', 'semantic-summary.json', 'evidence.json')}
    save_json(output / 'correction-record.json', correction)
    save_json(output / 'capture-plan.json', capture_plan)
    compact = [
        report['mode'], STATUS, '',
        'H ' + args.head, 'T ' + head_object['tree'],
        'H parents: ' + ', '.join(head_object['parents']),
        'B ' + args.base, 'B tree ' + base_object['tree'], '',
        'Citation occurrences/lines: 279/1298',
        'Citation statuses: ' + json.dumps(line_counts, sort_keys=True),
        'Pending source adjudications: ' + str(len(binder.pending)),
        'Pending capture commands: ' + str(len(pending_captures)), '',
        'Exact affected source delta (no semantic verdict):']
    compact += [r['side'] + ' ' + r['status'] + ' ' + r['path'] + ' (' + str(len(r['hunks'])) + ' hunks)' for r in source_delta]
    compact += ['', 'Preserved disclosure sources (statements unchanged; no verdict):']
    compact += ['%s source %d %s: %s' % (d['id'], d['source_index'], d['path'], d['status']) for d in disclosure_status]
    compact += ['', 'Retained narrative lines needing citation re-render: ' + str(len(narrative_worklist))]
    compact += ['Pending adjudications by kind: ' + json.dumps(dict(collections.Counter(p['kind'] for p in binder.pending)), sort_keys=True)]
    compact += ['', 'Pending capture IDs:'] + [r['id'] for r in pending_captures]
    compact += ['', 'Exact argv/reasons and source-citation decisions: rebind-report.json and capture-plan.json',
                'Full source delta: source-delta.patch; hashes: SHA256SUMS',
                'All named historical fields, old source banks, and the full three mixed-coverage disclosures were checked unchanged.',
                'No census commands, repository tests, builds, semantic approval, or publication were performed.']
    (output / 'report.txt').write_text('\n'.join(compact) + '\n', encoding='utf-8')
    report['output_files'] = {name: digest((output / name).read_bytes()) for name in
                              ('inventory.md', 'semantic-summary.json', 'evidence.json', 'correction-record.json',
                               'capture-plan.json', 'source-delta.patch', 'report.txt')}
    save_json(output / 'rebind-report.json', report)
    manifest_files = sorted(p for p in output.rglob('*') if p.is_file())
    (output / 'SHA256SUMS').write_text(''.join(digest(p.read_bytes()) + '  ' + p.relative_to(output).as_posix() + '\n'
                                               for p in manifest_files), encoding='utf-8')
    for name, data in raw.items():
        require((source / name).read_bytes() == data, 'Authority input changed during rebind: ' + name)
    print(json.dumps({'mode': report['mode'], 'out_dir': str(output), 'head': args.head,
                      'head_tree': head_object['tree'], 'head_parents': head_object['parents'],
                      'citations': 279, 'cited_lines': 1298, 'citation_status_counts': line_counts,
                      'changed_cited_paths': len(source_delta), 'pending_adjudications': len(binder.pending),
                      'pending_captures': len(pending_captures), 'capture_action_counts': report['capture_action_counts'],
                      'semantic_verdict': None, 'publication_approved': False}, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('input_inventory_dir')
    parser.add_argument('head', metavar='H')
    parser.add_argument('base', metavar='B')
    parser.add_argument('out_dir')
    parser.add_argument('workspace')
    parser.add_argument('--tooling-smoke', action='store_true', help='Label every output as tooling smoke only, never final-H evidence')
    args = parser.parse_args()
    try:
        prepare(args)
    except (ValueError, OSError, KeyError, IndexError, TypeError, subprocess.TimeoutExpired, UnicodeError) as exc:
        print('rebind_inventory: ' + str(exc), file=sys.stderr)
        return 2
    return 0


if __name__ == '__main__':
    sys.exit(main())
