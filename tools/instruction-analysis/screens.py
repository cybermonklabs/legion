"""Screen instruction passages on a discovery half. Screen evidence is not causal."""

from bisect import bisect_left
from collections import Counter, defaultdict
from dataclasses import dataclass
from datetime import datetime, timedelta
import hashlib
import json
from math import sqrt
from pathlib import Path
import re
import sys

from ledger import read_artifact_rows, verify_artifacts
from sources import WITHHELD_FIELD, SourceError, instant, read_rows, utc, write_json, write_rows


STATES = ('loaded', 'not_loaded', 'unknown')
DEFAULT_ROWS = {'@prompt': 'prompt', '@skill': 'skill'}
OUTCOMES = ('yes', 'no', 'UNKNOWN')
SCOPES = ('prompt', 'skill')
CATALOG_SCOPES = (*SCOPES, 'both')
LEDGER_FILES = ('catalog.jsonl', 'turns.jsonl', 'passages.jsonl', 'observations.jsonl')
DATE_BASIS = 'first_discovery_exposure'
ECHO_WORDS = 4
CHANGE_WINDOW = timedelta(days=7)
RUBRIC = 'https://github.com/mattpocock/skills/blob/main/skills/productivity/writing-for-agents/SKILL.md'
WORDS = re.compile(r'[^\W_]+', re.UNICODE)
INSTRUCTION_LINES = re.compile(r'^\s*(?:[-*+]\s+|\d+[.)]\s+)(.*\S)')
LINK = re.compile(r'\[[^\]\n]+\]\([^\s)]+\)|`(?:skill://|[^`\s]*/)[^`\n]+`')

# Fixed before reading any outcomes. These screens nominate suspects for a
# separate experiment. They do not select an effect size or establish a cause.
METHOD = {
    'split': 'Sort by SHA-256 of [seed, host, session_id]. Use the floor half of distinct episode sessions.',
    'unit': 'One exact decisive action per kind and host/session/raw file/line.',
    'rank': 'Positive screens only. Sort by loaded failing sessions, then loaded failing turns, then ID.',
    'echo': 'Match four contiguous words in one action segment. Compare loaded yes and no actions without intervals.',
    'propensity': 'Estimate P(loaded) within strata of host, exact turn number and recorded session role '
                  'before exposure. Null role is a separate stratum.',
    'overlap': 'Use strata with a known outcome on each side. Weight loaded by 1-p and known absent by p.',
    'uncertainty': 'Approximate 95% intervals cluster by host/session and condition on the fitted weights and cohorts.',
    'version': "Use seven days on each side of the incoming version's exact Git commit time when supported, "
               'otherwise its first recorded exposure in the incoming run on a discovery host.',
    'comparison': 'Compare hosts that switch versions with hosts that keep one version on every discovery turn '
                  'in the same periods. Check unlabelled ledger turns and decisive actions from every failure kind. '
                  'A missing dated ledger turn leaves exposure unknown; no action date leaves host chronology unknown. '
                  'Both periods must fit the ledger and analysis dates.',
    'limitations': [
        'Known outcomes and exposure are not assumed representative of missing outcomes and exposure.',
        'The propensity model does not control for unmeasured differences or effects of exposure on earlier turns.',
        'A Git commit time is not an exposure time, and a first observation is not an edit time. '
        'The version screen does not establish parallel trends.',
        'A slot is a recorded position in a file, not proof that two passages give the same instruction.',
        'Intervals do not account for host-level shocks or selection of the most promising passages.',
        'Rubric counts point a human to text to read. They do not diagnose writing faults.',
        'A Git reconstruction can suggest an echo to read; it does not measure whether a passage was loaded.',
    ],
}


@dataclass(frozen=True)
class Action:
    key: tuple
    ts: datetime | None
    segments: tuple[str, ...]


@dataclass(slots=True)
class Turn:
    number: int | None
    ts: datetime | None
    defaults: dict
    states: dict | None = None
    role: str | None = None

    def default(self, scope):
        if scope == 'both':
            return 'not_loaded' if all(self.default(s) == 'not_loaded' for s in SCOPES) else 'unknown'
        return self.defaults.get(scope, 'unknown')

    def state(self, pid, scope):
        if self.states is not None and pid in self.states:
            return self.states[pid]
        return self.default(scope)


NO_LEDGER_TURN = Turn(None, None, {})


@dataclass(frozen=True)
class Case:
    action: Action
    turn: Turn
    outcome: str

    @property
    def identity(self):
        return self.action.key[:2]

    @property
    def stratum(self):
        return self.action.key[0], self.turn.number, self.turn.role


@dataclass(frozen=True, slots=True)
class VersionChange:
    previous: tuple[str, str]
    current: tuple[str, str]
    boundary: datetime
    date_basis: str
    first_observed: datetime
    # None when ordered observations establish the change without a window check.
    window_witnesses: frozenset[str] | None


def split_sessions(identities, seed):
    def draw(identity):
        encoded = json.dumps([seed, *identity], ensure_ascii=False, separators=(',', ':')).encode()
        return hashlib.sha256(encoded).digest(), identity

    ordered = sorted(set(identities), key=draw)
    half = len(ordered) // 2
    return set(ordered[:half]), set(ordered[half:])


def _key(row):
    return row.get('host'), row.get('session_id'), row.get('raw_file')


def _identity(key):
    return all(isinstance(value, str) and value for value in key)


def _number(value):
    return type(value) is int and value > 0


def _timestamp(value):
    return instant(value) if isinstance(value, str) and value else None


def _in_window(ts, window):
    return window is None or (ts is not None and window[0] <= ts < window[1])


def _action_segments(row):
    text = row.get('text')
    if isinstance(text, str) and text.strip() and WITHHELD_FIELD not in text:
        return [text]
    raw = row.get('raw')
    if not isinstance(raw, dict) or raw.get('role') != 'assistant':
        return []
    content = raw.get('content')
    if isinstance(content, str):
        content = [{'type': 'text', 'text': content}]
    if not isinstance(content, list):
        return []
    segments = []
    for part in content:
        if not isinstance(part, dict):
            continue
        if part.get('type') == 'text':
            value = part.get('text')
        elif part.get('type') in ('toolCall', 'tool_use'):
            value = json.dumps([part.get('name'), part.get('arguments', part.get('input'))], ensure_ascii=False)
        else:
            continue
        if isinstance(value, str) and value.strip() and WITHHELD_FIELD not in value:
            segments.append(value)
    return segments


def _decisive(episode, key, line):
    if not _number(line):
        return None
    rows = [row for row in episode['before'] if _key(row) == key and row.get('raw_line') == line
            and (row.get('kind') == 'tool_call'
                 or (row.get('kind') == 'assistant' and row.get('role') == 'assistant'))]
    if not rows:
        return None
    # A cut inside this line leaves evidence that the turn exists, but not a
    # complete action. Do not put that action in either echo denominator.
    cut = (episode.get('before_window') or {}).get('cut') or {}
    segments = () if cut.get('raw_line') == line else tuple(
        sorted({segment for row in rows for segment in _action_segments(row)}))
    timestamps = [ts for row in rows if (ts := _timestamp(row.get('ts'))) is not None]
    return Action((*key, line), min(timestamps, default=None), segments)


def _census(path, hosts, window):
    records = {}
    counts = Counter()
    for row in read_rows(path):
        counts['episode_rows'] += 1
        host, session, file = _key(row)
        if row.get('status') != 'linked' or not _identity((host, session, file)):
            counts['unlinked_or_unavailable_episodes'] += 1
        elif hosts and host not in hosts:
            counts['episodes_outside_hosts'] += 1
        elif not _in_window(_timestamp(row.get('message', {}).get('ts')), window):
            counts['episodes_outside_window_or_undated'] += 1
        elif row['id'] in records:
            raise SourceError('duplicate linked episode ID')
        else:
            # Do not retain action text in the census.
            records[row['id']] = (host, session, file)
    return records, counts


def _actions(episode_path, label_path, episodes, discovery, window, counts):
    labels = defaultdict(dict)
    exclusions = defaultdict(Counter)
    for row in read_rows(label_path):
        episode_id = row['episode_id']
        episode_key = episodes.get(episode_id)
        if episode_key is None:
            counts['labels_without_scoped_episode'] += 1
            continue
        if episode_key[:2] not in discovery:
            continue
        kind = row['kind']
        if not _identity((kind,)):
            raise SourceError('discovery label has no failure kind')
        counts['discovery_label_rows'] += 1
        if kind in labels[episode_id]:
            raise SourceError('duplicate discovery label for an episode and kind')
        labels[episode_id][kind] = row
    joined = defaultdict(dict)
    undated = set()
    for episode in read_rows(episode_path):
        episode_id = episode['id']
        if episode_id not in labels or episode.get('status') != 'linked' or _key(episode) != episodes[episode_id]:
            continue
        for kind, label in sorted(labels.pop(episode_id).items()):
            reasons = exclusions[kind]
            if _key(label) != _key(episode):
                reasons['episode_key_mismatch'] += 1
                continue
            action = _decisive(episode, _key(label), label.get('decisive_raw_line'))
            if action is None:
                reasons['no_exact_action'] += 1
                continue
            if not _in_window(action.ts, window):
                reasons['actions_outside_window_or_undated'] += 1
                if action.ts is None:
                    # This action cannot supply a dated outcome, but an
                    # incomplete record must still disqualify a clean window.
                    undated.add(action.key)
                continue
            outcome = label.get('outcome')
            if outcome not in OUTCOMES:
                if outcome is not None:
                    reasons['invalid_outcome'] += 1
                outcome = 'UNKNOWN'
            prior = joined[kind].get(action.key)
            if prior is not None:
                reasons['duplicate_decisive_turn'] += 1
                # Repeated labels on the same provider call cannot make new
                # observations. A disagreement never turns into a control.
                other_action, other_outcome = prior
                if outcome != other_outcome:
                    outcome = 'UNKNOWN'
                    reasons['conflicting_outcomes'] += 1
                dates = [ts for ts in (action.ts, other_action.ts) if ts is not None]
                action = Action(action.key, min(dates, default=None),
                                tuple(sorted(set(action.segments) | set(other_action.segments))))
            joined[kind][action.key] = (action, outcome)
    if labels:
        raise SourceError('episode input changed between census and action selection')
    return joined, exclusions, undated


def _turn_number(row):
    return row.get('host'), row.get('session_id'), row.get('turn')


def _baseline_role(row):
    baseline = row.get('baseline')
    role = baseline.get('role') if isinstance(baseline, dict) else None
    return role if isinstance(role, str) and role.strip() else None


def _ledger(path, receipt, discovery, window, decisive, counts):
    catalog = {}
    for row in read_artifact_rows(path, 'catalog.jsonl', receipt):
        pid = row['passage_id']
        if pid in catalog:
            raise SourceError('catalog has a duplicate passage')
        catalog[pid] = {field: row[field] for field in ('passage_id', 'file', 'content_hash', 'text')}

    # A passage row lacks the raw file and line. Its host, session and turn
    # number must identify exactly one raw call, even across different files.
    ledger, by_number = {}, {}
    for row in read_artifact_rows(path, 'turns.jsonl', receipt):
        source = _key(row)
        if source[:2] not in discovery:
            continue
        key = (*source, row.get('raw_line'))
        if not _identity(source) or not _number(key[-1]) or not _number(row.get('turn')):
            counts['invalid_ledger_turn_keys'] += 1
            continue
        ts = _timestamp(row.get('ts'))
        number = _turn_number(row)
        if number in by_number:
            counts['ambiguous_ledger_turn_numbers'] += by_number[number] is not None
            prior = by_number[number]
            if prior is not None:
                ledger[prior].number = None
            by_number[number] = None
        else:
            by_number[number] = key
        if key in ledger:
            counts['duplicate_ledger_turn_keys'] += 1
            ledger[key].number = None
        else:
            ledger[key] = Turn(row['turn'] if by_number[number] is not None else None, ts, {},
                               {} if key in decisive else None, _baseline_role(row))
    counts['discovery_ledger_turns_in_scope'] = sum(_in_window(turn.ts, window) for turn in ledger.values())

    # Keep explicit exposure maps only for the exact actions being screened.
    # Other turns need absence defaults and sparse invalid-state exceptions
    # for the version coverage check, not an in-memory copy of every prompt.
    exceptions = defaultdict(dict)
    for row in read_artifact_rows(path, 'passages.jsonl', receipt):
        number = _turn_number(row)
        if number[:2] not in discovery:
            continue
        key = by_number.get(number)
        if key is None or ledger[key].number is None:
            counts['passage_rows_without_unique_turn'] += 1
            continue
        turn = ledger[key]
        if not _in_window(turn.ts, window):
            continue
        pid = row['passage_id']
        state = row.get('state')
        if scope := DEFAULT_ROWS.get(pid):
            if state not in ('not_loaded', 'unknown') or scope in turn.defaults:
                counts['invalid_or_missing_ledger_defaults'] += 1
                state = 'unknown'
            turn.defaults[scope] = state
            continue
        if pid not in catalog:
            counts['passage_rows_without_catalog'] += 1
            continue
        if state not in STATES or (state == 'loaded' and (not row.get('content_hash')
                or row['content_hash'] != catalog[pid]['content_hash'] or row.get('file') != catalog[pid]['file'])):
            counts['invalid_passage_states_or_hashes'] += 1
            state = 'unknown'
        if turn.states is not None:
            if pid in turn.states and turn.states[pid] != state:
                counts['conflicting_passage_states'] += 1
                state = 'unknown'
            turn.states[pid] = state
        elif state != 'loaded':
            exceptions[key][pid] = state

    for turn in ledger.values():
        if turn.number is not None and _in_window(turn.ts, window):
            counts['invalid_or_missing_ledger_defaults'] += len(SCOPES) - len(turn.defaults)
    return catalog, ledger, by_number, exceptions


def _read_origins(path, receipt, catalog, ledger, by_number, exceptions, window):
    for row in read_artifact_rows(path, 'observations.jsonl', receipt):
        key = by_number.get(_turn_number(row))
        if key is None or ledger[key].number is None or not _in_window(ledger[key].ts, window):
            continue
        pid = row['passage_id']
        if pid not in catalog:
            continue
        states = ledger[key].states
        if states is not None and states.get(pid) != 'loaded':
            # The origin describes a recorded exposure, not a clean control.
            if pid not in states:
                states[pid] = 'unknown'
            continue
        if pid in exceptions.get(key, ()):
            continue
        for origin in row['origins']:
            scope, version, slot = (origin[field] for field in ('scope', 'version', 'slot'))
            observed = _timestamp(origin.get('observed_at'))
            if (scope in SCOPES and _identity((version,)) and (slot is None or _identity((slot,)))
                    and origin.get('evidence') in ('recorded', 'digest-match')):
                commit = origin.get('git_commit')
                try:
                    commit_at = _timestamp(origin.get('git_commit_at')) if _identity((commit,)) else None
                except ValueError:
                    commit_at = None
                if observed is None or (commit_at is not None and commit_at > observed):
                    commit_at = None
                yield key, pid, (scope, version, slot), observed, commit, commit_at


def _provenance(origins):
    metadata = defaultdict(dict)
    first_seen = {}
    for _, pid, origin, observed, commit, _ in origins:
        previous = metadata[pid].get(origin)
        if previous is None or (observed is not None and (previous[0] is None or observed < previous[0])):
            metadata[pid][origin] = observed, commit
        elif previous[0] == observed and previous[1] != commit:
            metadata[pid][origin] = observed, None
        if observed is not None and (pid not in first_seen or observed < first_seen[pid]):
            first_seen[pid] = observed
    return metadata, first_seen


def _discovery_catalog(catalog, metadata):
    result = {}
    for pid, origins in metadata.items():
        fields = list(origins)
        scopes = {scope for scope, _, _ in fields}
        versions = {version for _, version, _ in fields}
        slots = {slot for _, _, slot in fields}
        commits = {commit for _, commit in origins.values()}
        result[pid] = {**catalog[pid], 'scope': next(iter(scopes)) if len(scopes) == 1 else 'both',
                       'slot': next(iter(slots)) if len(slots) == 1 else None,
                       'version': next(iter(versions)) if len(versions) == 1 else None,
                       'git_commit': next(iter(commits)) if len(commits) == 1 else None,
                       'document_versions': [
                           dict(scope=scope, version=version, slot=slot,
                                first_observed=utc(ts.isoformat()) if ts is not None else None, git_commit=commit)
                           for (scope, version, slot), (ts, commit) in sorted(
                               origins.items(), key=lambda item: (item[0][0], item[0][1], item[0][2] or ''))
                       ]}
    return result


def _phrase_set(text):
    words = WORDS.findall(text.casefold())
    return set(zip(*(words[i:] for i in range(ECHO_WORDS))))


def _echo(case_list, phrases, action_phrases):
    counts = {outcome: {'actions': 0, 'matches': 0} for outcome in OUTCOMES[:2]}
    examples = {outcome: [] for outcome in counts}
    missing = Counter()
    for case in case_list:
        if case.outcome == 'UNKNOWN':
            continue
        if not case.action.segments:
            missing[case.outcome] += 1
            continue
        key = (case.action.key, case.action.segments)
        if key not in action_phrases:
            action_phrases[key] = set().union(*map(_phrase_set, case.action.segments))
        counts[case.outcome]['actions'] += 1
        words = action_phrases[key]
        if not phrases.isdisjoint(words):
            counts[case.outcome]['matches'] += 1
            if len(examples[case.outcome]) < 2:
                examples[case.outcome].append({
                    **_citation(case.action.key), 'matched_phrase': ' '.join(min(phrases & words)),
                })
    yes, no = counts['yes'], counts['no']
    diff = None
    if not phrases:
        status = 'no_passage_phrase'
    elif not yes['actions']:
        status = 'no_failing_action'
    elif not no['actions']:
        status = 'no_clean_action'
    else:
        status = 'estimated'
        diff = yes['matches'] / yes['actions'] - no['matches'] / no['actions']
    return {'status': status, **counts, 'missing_action_text': dict(missing),
            'example_echoes': examples, 'risk_difference': diff}


def _binary(counts):
    return {outcome: counts[outcome] for outcome in OUTCOMES[:2]}


def _interval(clusters, difference):
    count = len(clusters)
    if count < 4:
        return {'interval_95': None, 'interval_status': 'fewer_than_four_sessions', 'sessions': count}
    variance = count / (count - 1) * sum(score * score for score in clusters.values())
    if variance == 0:
        return {'interval_95': None, 'interval_status': 'no_cluster_variation', 'sessions': count}
    margin = 1.96 * sqrt(variance)
    return {'interval_95': [difference - margin, difference + margin], 'interval_status': 'conditional_cluster_wald',
            'sessions': count}


def _weighted_difference(groups, signs):
    rates, clusters = [], Counter()
    for observations, sign in zip(groups, signs):
        weight = sum(w for _, w in observations)
        rate = sum(w for row, w in observations if row.outcome == 'yes') / weight
        rates.append(rate)
        for row, w in observations:
            clusters[row.identity] += sign * w * ((row.outcome == 'yes') - rate) / weight
    diff = sum(rate * sign for rate, sign in zip(rates, signs))
    return rates, diff, _interval(clusters, diff)


def _propensity(pid, scope, strata, loaded, totals):
    arms = {state: [] for state in STATES[:2]}
    strata_details = []
    keys = {case.stratum for case in loaded if case.turn.number is not None}
    for key in sorted(keys, key=lambda key: (key[0], key[1], key[2] is None, key[2] or '')):
        groups = {state: [] for state in STATES[:2]}
        for case in strata[key]:
            exposure = case.turn.state(pid, scope)
            if exposure != 'unknown':
                groups[exposure].append(case)
        n_loaded = len(groups['loaded'])
        n_absent = len(groups['not_loaded'])
        propensity = n_loaded / (n_loaded + n_absent)
        eligible = {state: [case for case in groups[state] if case.outcome != 'UNKNOWN'] for state in arms}
        supported = all(eligible.values())
        strata_details.append({'host': key[0], 'turn': key[1], 'role': key[2], 'p_loaded': propensity,
                               'known_exposure': {s: len(groups[s]) for s in arms},
                               'known_outcome': {s: len(eligible[s]) for s in arms}, 'used': supported})
        if supported:
            arms['loaded'].extend((case, 1 - propensity) for case in eligible['loaded'])
            arms['not_loaded'].extend((case, propensity) for case in eligible['not_loaded'])
    used = {state: _binary(Counter(case.outcome for case, _ in observations))
            for state, observations in arms.items()}
    known = {state: sum(totals[state, outcome] for outcome in OUTCOMES[:2]) for state in arms}
    n_exposed = {state: known[state] + totals[state, 'UNKNOWN'] for state in arms}
    result = {'strata': strata_details, 'used': used, 'eligible': known, 'known_exposure': n_exposed,
              'outside_overlap': {state: known[state] - sum(used[state].values()) for state in arms},
              'risk_difference': None, 'interval_95': None, 'interval_status': 'no_estimate'}
    if not known['loaded']:
        result['status'] = 'no_known_loaded_outcome'
    elif not known['not_loaded']:
        result['status'] = 'no_known_absent_outcome'
    elif not all(arms.values()):
        result['status'] = 'no_overlap'
    else:
        rates, diff, interval = _weighted_difference(arms.values(), (1, -1))
        result.update(status='estimated', arm_rates=dict(zip(arms, rates)), risk_difference=diff, **interval)
    return result


def _slot_versions(catalog, metadata, exposed):
    slots = defaultdict(set)
    for pid, origins in metadata.items():
        for scope, version, slot in origins:
            if slot is not None:
                slots[scope, catalog[pid]['file'], slot].add((pid, version))
    return {slot: versions for slot, versions in slots.items()
            if len(versions) > 1 and any(pid in exposed for pid, _ in versions)}


def _session_spans(turns):
    active = last_turn = None
    for _, ts, origins in turns:
        if active is not None and len(origins) == 1 and active[1] in origins:
            start, revision, _, commit_at = active
            active = start, revision, ts, commit_at
        else:
            if active is not None:
                yield active
            active = None
            for revision, (observed, commit_at) in origins.items():
                # Restoring a saved origin restores its old clock. The new
                # run starts at the first turn that proves the return.
                start = ts if last_turn is not None and observed <= last_turn else observed
                span = start, revision, ts, commit_at
                if len(origins) == 1:
                    active = span
                else:
                    yield span
        last_turn = ts
    if active is not None:
        yield active


def _observation_runs(spans):
    # An origin can remain loaded on several turns. Overlapping exposure
    # spans on one host cannot establish the order of distinct versions.
    end = None
    for observed, revision, last_turn, commit_at in sorted(spans, key=lambda span: span[:2]):
        if end is None or observed > end:
            if end is not None:
                yield start, revisions, git_date, end, last_revision
            start, end, revisions, git_date, last_revision = observed, last_turn, {revision}, commit_at, revision
        else:
            if last_turn > end:
                end, last_revision = last_turn, revision
            elif last_turn == end and last_revision != revision:
                last_revision = None
            revisions.add(revision)
            if observed == start and git_date != commit_at:
                git_date = None
    if end is not None:
        yield start, revisions, git_date, end, last_revision


def _slot_changes(by_host, undated, session_switches):
    changes = {}
    unclear = set().union(*undated.values())

    def record(previous, previous_seen, current, observed, commit_at, *, window_witness=None):
        if commit_at is not None and previous_seen < commit_at:
            boundary, basis = commit_at, 'git_commit'
        else:
            boundary, basis = observed, DATE_BASIS
        transition = boundary, previous, current, basis
        if transition not in changes:
            changes[transition] = observed, {window_witness} if window_witness is not None else None
        else:
            earliest, witnesses = changes[transition]
            if window_witness is None:
                witnesses = None
            elif witnesses is not None:
                witnesses.add(window_witness)
            changes[transition] = min(earliest, observed), witnesses

    # Earlier ambiguity on a host cannot erase a later switch observed in
    # one session. The comparison still checks the complete host window.
    for left, right in session_switches:
        record(left[1], left[0], right[1], right[0], right[3])

    for host, spans in by_host.items():
        if host in undated:
            unclear.update(revision for _, revision, _, _ in spans)
            continue
        previous = overlap_tail = None
        for observed, simultaneous, commit_at, end, last_revision in _observation_runs(spans):
            if len(simultaneous) != 1:
                unclear.update(simultaneous)
                previous = None
                overlap_tail = (end, last_revision) if last_revision is not None else None
                continue
            current = next(iter(simultaneous))
            if current == previous:
                continue
            if previous is not None:
                record(previous, previous_seen, current, observed, commit_at)
            elif overlap_tail is not None:
                # Earlier overlap leaves the order of exposures unclear, but
                # its last dated turn can anchor a later clean-window switch.
                prior_turn, prior_revision = overlap_tail
                if current != prior_revision:
                    record(prior_revision, prior_turn, current, observed, commit_at, window_witness=host)
            overlap_tail = None
            previous, previous_seen = current, observed
    return [
        VersionChange(previous, current, boundary, basis, observed,
                      None if witnesses is None else frozenset(witnesses))
        for (boundary, previous, current, basis), (observed, witnesses) in sorted(changes.items())
    ], unclear


def _slot_history(slots, origins, catalog, ledger):
    observations = defaultdict(dict)
    for key, pid, (scope, version, slot), observed, _, commit_at in origins:
        placement = scope, catalog[pid]['file'], slot
        if placement not in slots:
            continue
        versions = observations[placement].setdefault(key, {})
        revision = pid, version
        prior = versions.get(revision)
        if prior is None or (observed is not None and (prior[0] is None or observed < prior[0])):
            versions[revision] = observed, commit_at
        elif observed == prior[0] and commit_at != prior[1]:
            versions[revision] = observed, None

    histories, covered = {}, {}
    for slot, revisions in slots.items():
        sessions = defaultdict(list)
        undated = defaultdict(set)
        presence = {}
        for key, versions in observations.pop(slot, {}).items():
            turn = ledger[key]
            if turn.ts is not None:
                presence[key] = next(iter(versions)) if len(versions) == 1 else None
            if turn.ts is None or any(seen is None or seen > turn.ts for seen, _ in versions.values()):
                undated[key[0]].update(versions)
            else:
                sessions[key[:2]].append((turn.number, turn.ts, versions))
        spans = defaultdict(list)
        session_switches = []
        for (host, _), turns in sessions.items():
            turns.sort()
            if any(left[1] > right[1] for left, right in zip(turns, turns[1:])):
                for _, _, versions in turns:
                    undated[host].update(versions)
            else:
                observed = list(_session_spans(turns))
                spans[host].extend(observed)
                if host not in undated:
                    session_switches.extend((left, right) for left, right in zip(observed, observed[1:])
                                            if left[1] != right[1] and left[2] < right[0])
        changes, unclear = _slot_changes(spans, undated, session_switches)
        histories[slot] = revisions, changes, unclear
        if changes:
            covered[slot] = presence
    return histories, covered


def _version_change(cases, action_gaps, dated, dates, exceptions, slot, presence, pids, change,
                    full_turn_scope, coverage_window):
    previous, current, boundary = change.previous, change.current, change.boundary
    start, end = boundary - CHANGE_WINDOW, boundary + CHANGE_WINDOW
    periods = ('before', 'after')
    by_host = defaultdict(lambda: {period: Counter() for period in periods})
    versions = defaultdict(lambda: {period: set() for period in periods})
    scope, file, position = slot
    for i in range(bisect_left(dates, start), bisect_left(dates, end)):
        ts, key, turn = dated[i]
        host = key[0]
        period = 'before' if ts < boundary else 'after'
        revision = presence.get(key)
        if revision is not None:
            state = 'loaded'
            versions[host][period].add(revision)
        elif (key in presence or any(exceptions.get(key, {}).get(pid) == 'unknown'
                                     or (turn.states is not None and turn.states.get(pid) == 'unknown')
                                     for pid in pids)):
            state = 'unknown'
        else:
            state = turn.default(scope)
        by_host[host][period][state] += 1

    undated_hosts = set()
    for key, ts in action_gaps.items():
        host = key[0]
        if ts is None:
            undated_hosts.add(host)
        elif start <= ts < end:
            period = 'before' if ts < boundary else 'after'
            by_host[host][period]['unknown'] += 1

    by_action = defaultdict(lambda: {period: [] for period in periods})
    for case in cases:
        ts = case.turn.ts if case.turn.ts is not None else action_gaps[case.action.key]
        if ts is not None and start <= ts < end:
            period = 'before' if ts < boundary else 'after'
            by_action[case.identity[0]][period].append(case)
    coverage = {group: {period: Counter() for period in periods}
                for group in ('treated', 'comparison', 'unclassified')}
    cohorts = {group: {period: [] for period in periods} for group in ('treated', 'comparison')}
    hosts = {group: [] for group in cohorts}
    exclusions = Counter()
    window_supported = change.window_witnesses is None
    for host in sorted(by_host.keys() | undated_hosts):
        observed_periods = by_host[host]
        before, after = (versions[host][period] for period in periods)
        group = 'unclassified'
        if host in undated_hosts:
            exclusions['undated_action'] += 1
        elif not all(observed_periods.values()):
            exclusions['no_observations_on_both_sides'] += 1
        elif any(rows['unknown'] or rows['not_loaded'] for rows in observed_periods.values()):
            exclusions['unknown_or_absent_slot'] += 1
        elif before == {previous} and after == {current}:
            group = 'treated'
            if change.window_witnesses is not None and host in change.window_witnesses:
                window_supported = True
        elif before == after and len(before) == 1:
            group = 'comparison'
        else:
            exclusions['other_or_mixed_versions'] += 1
        actions = by_action[host]
        for period, rows in actions.items():
            coverage[group][period].update(observed_periods[period])
            coverage[group][period].update(case.outcome for case in rows)
        if group == 'unclassified':
            continue
        known = {period: [case for case in rows if case.outcome != 'UNKNOWN']
                 for period, rows in actions.items()}
        if not all(known.values()):
            exclusions['no_known_outcome_on_both_sides'] += 1
            continue
        hosts[group].append(host)
        for period, rows in known.items():
            cohorts[group][period].extend(rows)
    if not window_supported:
        return None
    counts = {group: {period: _binary(Counter(case.outcome for case in rows)) for period, rows in values.items()}
              for group, values in cohorts.items()}
    result = {
        'previous_passage_id': previous[0], 'current_passage_id': current[0],
        'previous_version': previous[1], 'current_version': current[1],
        'scope': scope, 'file': file, 'slot': position, 'date_basis': change.date_basis,
        'boundary_at': utc(boundary.isoformat()), 'first_observed': utc(change.first_observed.isoformat()),
        'window_start': utc(start.isoformat()),
        'window_end_exclusive': utc(end.isoformat()), **counts,
        'coverage': {
            group: {period: {**{state: c[state] for state in STATES}, 'known_outcome': _binary(c),
                             'unknown_outcome': c['UNKNOWN']} for period, c in values.items()}
            for group, values in coverage.items()
        },
        'hosts': hosts, 'excluded_hosts': dict(exclusions), 'risk_difference': None,
        'interval_95': None, 'interval_status': 'no_estimate',
    }
    if not full_turn_scope:
        result['status'] = 'partial_ledger_turn_scope'
    elif coverage_window is None or not (coverage_window[0] <= start and end <= coverage_window[1]):
        result['status'] = 'partial_version_window'
    elif not hosts['treated']:
        result['status'] = 'no_changing_series'
    elif not hosts['comparison']:
        result['status'] = 'no_comparison_series'
    else:
        observations = [[(case, 1) for case in rows] for values in cohorts.values() for rows in values.values()]
        _, diff, interval = _weighted_difference(observations, (-1, 1, 1, -1))
        result.update(status='estimated', risk_difference=diff, **interval)
    return result


def _versions(cases, action_gaps, slots, dated, dates, exceptions, covered, exposed, full_turn_scope,
              coverage_window):
    comparisons = defaultdict(list)
    for slot, (revisions, changes, unclear) in sorted(slots.items()):
        pids = {pid for pid, _ in revisions}
        if pids.isdisjoint(exposed):
            continue
        compared = set()
        for change in changes:
            result = _version_change(cases, action_gaps, dated, dates, exceptions, slot, covered.get(slot, {}), pids,
                                     change, full_turn_scope, coverage_window)
            if result is None:
                continue
            compared.update((change.previous, change.current))
            for pid in {change.previous[0], change.current[0]}:
                comparisons[pid].append(result)
        unclear = unclear | (revisions - compared)
        if unclear:
            scope, file, position = slot
            result = {'status': 'insufficient_chronology', 'risk_difference': None,
                      'scope': scope, 'file': file, 'slot': position,
                      'observed_versions': [{'passage_id': p, 'version': v} for p, v in sorted(unclear)]}
            for pid in {p for p, _ in unclear}:
                comparisons[pid].append(result)
    return comparisons


def _kind_screens(cases, catalog, slots, dated, dates, exceptions, covered, action_phrases, action_gaps,
                  full_turn_scope, coverage_window):
    baseline = {scope: Counter((case.turn.default(scope), case.outcome) for case in cases)
                for scope in CATALOG_SCOPES}
    explicit = defaultdict(list)
    strata = defaultdict(list)
    for case in cases:
        strata[case.stratum].append(case)
        for pid, state in (case.turn.states or {}).items():
            if pid in catalog:
                explicit[pid].append((case, state))
    versions = _versions(cases, action_gaps, slots, dated, dates, exceptions, covered, explicit.keys(),
                         full_turn_scope, coverage_window)
    passages = []
    for pid in sorted(explicit.keys() | versions.keys()):
        passage = catalog[pid]
        scope = passage['scope']
        totals = baseline[scope].copy()
        loaded = []
        for case, state in explicit.get(pid, ()):
            totals[case.turn.default(scope), case.outcome] -= 1
            totals[state, case.outcome] += 1
            if state == 'loaded':
                loaded.append(case)
        failing_sessions = len({case.identity for case in loaded if case.outcome == 'yes'})
        scores = {state: {outcome: totals[state, outcome] for outcome in OUTCOMES[:2]} for state in STATES}
        propensity = _propensity(pid, scope, strata, loaded, totals)
        echo = _echo(loaded, _phrase_set(passage['text']), action_phrases)
        changes = versions.get(pid, [])
        signals = []
        if (echo['risk_difference'] or 0) > 0:
            signals.append('more_echoes_in_failing_actions')
        if (propensity['risk_difference'] or 0) > 0:
            signals.append('higher_failure_rate_when_loaded_in_overlap')
        if failing_sessions and any(
                change.get('previous_passage_id') != change.get('current_passage_id') and
                (change['risk_difference'] or 0) * (1 if change.get('current_passage_id') == pid else -1) > 0
                for change in changes):
            signals.append('higher_failure_rate_at_this_version_against_comparison')
        passages.append({**{field: passage[field] for field in ('passage_id', 'file', 'version', 'content_hash',
                                                               'scope', 'slot', 'document_versions')},
                         'evidence_level': 'suspect' if signals else 'not_nominated',
                         'signals': signals, 'loaded_failing_sessions': failing_sessions,
                         'exposure': {'known_outcome_counts': scores,
                                      'unknown_outcome_count': sum(totals[s, 'UNKNOWN'] for s in STATES),
                                      'unknown_outcome_by_exposure': {s: totals[s, 'UNKNOWN'] for s in STATES},
                                      'unadjusted_risk_difference': (
                                          scores['loaded']['yes'] / sum(scores['loaded'].values())
                                          - scores['not_loaded']['yes'] / sum(scores['not_loaded'].values())
                                          if all(sum(scores[state].values()) for state in STATES[:2]) else None),
                                      'propensity': propensity}, 'echo': echo,
                         'version_changes': {'status': ('estimated' if any(c['status'] == 'estimated' for c in changes)
                                                        else 'insufficient_chronology' if any(
                                                            c['status'] == 'insufficient_chronology' for c in changes)
                                                        else 'no_supported_change' if changes else 'no_observed_change'),
                                             'comparisons': changes}})
    return sorted(passages, key=lambda r: (r['evidence_level'] != 'suspect', -r['loaded_failing_sessions'],
                                           -r['exposure']['known_outcome_counts']['loaded']['yes'], r['passage_id']))


def _rubric(text):
    lines = [line.strip() for line in text.splitlines() if line.strip()]
    steps = [match[1] for line in lines if (match := INSTRUCTION_LINES.match(line))]
    sentences = re.split(r'(?<=[.!?])\s+|\n', text)
    return {'words': len(WORDS.findall(text)), 'headings': sum(line.startswith('#') for line in lines),
            'list_items': len(steps), 'explicit_check_list_items': sum(bool(re.search(
                r'\b(?:done when|verify|confirm|check|passes only if)\b', step, re.I)) for step in steps),
            'pointer_syntax_count': len(LINK.findall(text)),
            'negative_openings': sum(bool(re.match(r"\s*(?:[-*+]\s+)?(?:avoid|never|do not|don't)\b", s, re.I))
                                     for s in sentences),
            'repeated_normalized_lines': len(lines) - len({' '.join(line.casefold().split()) for line in lines})}


def _citation(key):
    host, session, file, line = key
    return dict(host=host, session_id=session, raw_file=file, raw_line=line)


def _packets(cases, catalog, first_seen, kinds):
    exposed = defaultdict(dict)
    suspect_for = defaultdict(list)
    for case in cases.values():
        for pid, state in (case.turn.states or {}).items():
            if state == 'loaded':
                exposed[pid][case.action.key] = case
    for kind, result in kinds.items():
        for pid in result['suspects']:
            suspect_for[pid].append(kind)
    rank = sorted(exposed, key=lambda pid: (-len(exposed[pid]),
                  -len({case.identity for case in exposed[pid].values()}), pid))
    related = defaultdict(list)
    for pid in rank:
        passage = catalog[pid]
        related[passage['file']].append(pid)
    for n, pid in enumerate(rank, 1):
        passage = catalog[pid]
        seen = first_seen.get(pid)
        keys = sorted(exposed[pid])
        # Retain citations, not action text. Reviewers can read the exact
        # discovery records and compare other observed passages in the file.
        yield {**{field: passage.get(field) for field in ('passage_id', 'file', 'content_hash', 'text', 'scope',
                                                         'slot', 'version', 'git_commit', 'document_versions')},
               'first_observed': utc(seen.isoformat()) if seen is not None else None,
               'date_basis': DATE_BASIS, 'rank': n, 'loaded_decisive_turns': len(keys),
               'loaded_sessions': len({key[:2] for key in keys}), 'suspect_for': suspect_for[pid],
               'example_discovery_turns': [_citation(key) for key in keys[:5]],
               'other_exposed_passage_count_in_file': len(related[passage['file']]) - 1,
               'rubric': RUBRIC, 'rubric_observations': _rubric(passage['text']),
               'review_status': 'human_review_required'}


RECONSTRUCTION_FIELDS = ('passage_id', 'file', 'content_hash', 'version', 'source', 'git_commit')


def _reconstructions(path, decisive):
    files = {key[:3] for key in decisive}
    candidates = defaultdict(dict)
    if path is None or not files:
        return candidates
    for row in read_rows(path):
        key = _key(row)
        if key not in files or row.get('evidence') != 'reconstructed':
            continue
        identity = tuple(row.get(field) for field in RECONSTRUCTION_FIELDS)
        text = row.get('text')
        if not _identity((*identity, text)):
            raise SourceError('reconstructed candidate has no text or provenance')
        previous = candidates[key].setdefault(identity, text)
        if previous != text:
            raise SourceError('reconstructed candidate has conflicting text')
    return candidates


def _reconstruction_echoes(cases, candidates, action_phrases):
    by_candidate = defaultdict(list)
    for case in cases:
        for identity, text in candidates.get(case.action.key[:3], {}).items():
            by_candidate[identity, text].append(case)
    readings = []
    for (identity, text), cohort in sorted(by_candidate.items()):
        counts = Counter(case.outcome for case in cohort)
        readings.append({
            **dict(zip(RECONSTRUCTION_FIELDS, identity)), 'evidence': 'reconstructed',
            'sessions': len({case.identity for case in cohort}),
            'outcomes': {outcome: counts[outcome] for outcome in OUTCOMES},
            'echo': _echo(cohort, _phrase_set(text), action_phrases),
        })
    return sorted(readings, key=lambda row: -row['echo']['yes']['matches'])


def configure(parser):
    parser.add_argument('--ledger-dir', required=True, type=Path, help='Directory with the completed ledger and receipt')
    parser.add_argument('--episodes', required=True, type=Path, help='Raw episodes JSONL from the scoped corpus')
    parser.add_argument('--labels', required=True, type=Path, help='Locked episode and kind labels in JSONL')
    parser.add_argument('--reconstruction', type=Path, help='Optional JSONL of reconstructed, not loaded, passages')
    parser.add_argument('--out-dir', required=True, type=Path, help='Private directory for discovery results')
    parser.add_argument('--seed', required=True, help='Seed for the discovery split. Choose it before reading outcomes.')
    parser.add_argument('--start', help='Include episode and action times on or after this instant')
    parser.add_argument('--end', help='Exclude episode and action times on or after this instant')
    parser.add_argument('--host', action='append', help='Restrict the session census to this host. Repeat for more hosts.')


def run(args):
    try:
        return _run(args)
    except (SourceError, OSError, TypeError, ValueError, KeyError) as error:
        # Do not include a raw input value or private path in terminal output.
        message = str(error) if isinstance(error, SourceError) else type(error).__name__
        print(f'screens: {message}', file=sys.stderr)
        return 2


def _read_discovery(path, receipt, discovery, window, decisive, counts):
    catalog, ledger, by_number, exceptions = _ledger(path, receipt, discovery, window, decisive, counts)
    actions = {key: turn for key in decisive if (turn := ledger.get(key)) is not None
               and _in_window(turn.ts, window)}
    pending = {key: {pid for pid, state in turn.states.items() if state == 'loaded'}
               for key, turn in actions.items()}
    exposed = set()

    def origins():
        return _read_origins(path, receipt, catalog, ledger, by_number, exceptions, window)

    def discovery_origins():
        for row in origins():
            key, pid, *_ = row
            if key in pending:
                pending[key].discard(pid)
                exposed.add(pid)
            yield row

    metadata, first_seen = _provenance(discovery_origins())
    for key, missing in pending.items():
        for pid in missing:
            actions[key].states[pid] = 'unknown'
        counts['loaded_rows_without_discovery_origin'] += len(missing)
    scoped = _discovery_catalog(catalog, metadata)
    slots = _slot_versions(scoped, metadata, exposed)
    if not slots:
        return actions, scoped, first_seen, {}, [], [], {}, {}
    histories, covered = _slot_history(slots, origins(), catalog, ledger)
    dated = sorted((turn.ts, key, turn) for key, turn in ledger.items()
                   if turn.ts is not None and _in_window(turn.ts, window))
    return actions, scoped, first_seen, histories, dated, [ts for ts, _, _ in dated], exceptions, covered


def _version_coverage_window(receipt, analysis_window):
    try:
        start, end = _timestamp(receipt.get('start')), _timestamp(receipt.get('end'))
    except (ValueError, OverflowError):
        return None
    if start is None or end is None:
        return None
    if analysis_window is not None:
        start, end = max(start, analysis_window[0]), min(end, analysis_window[1])
    return start, end


def _run(args):
    if bool(args.start) != bool(args.end):
        raise SourceError('specify both --start and --end, or neither')
    window = (instant(args.start), instant(args.end)) if args.start else None
    if window is not None and window[0] >= window[1]:
        raise SourceError('--start must precede --end')
    episodes, counts = _census(args.episodes, set(args.host or ()), window)
    discovery, held = split_sessions((key[:2] for key in episodes.values()), args.seed)
    joined, exclusions, undated = _actions(args.episodes, args.labels, episodes, discovery, window, counts)
    receipt = verify_artifacts(args.ledger_dir, LEDGER_FILES)
    # The exact join already excludes held-out sessions. Use one date per
    # action for coverage, even if several failure kinds label that action.
    action_dates = dict.fromkeys(undated)
    for actions in joined.values():
        for key, (action, _) in actions.items():
            prior = action_dates.setdefault(key, action.ts)
            if action.ts is not None and (prior is None or action.ts < prior):
                action_dates[key] = action.ts
    decisive = action_dates.keys()
    if decisive:
        ledger, catalog, first_seen, slots, dated, dates, exceptions, covered = _read_discovery(
            args.ledger_dir, receipt, discovery, window, decisive, counts)
    else:
        ledger, catalog, first_seen, slots, exceptions, covered = {}, {}, {}, {}, {}, {}
        dated, dates = [], []
    action_gaps = {key: ts for key, ts in action_dates.items() if key not in ledger or ledger[key].ts is None}
    coverage_window = _version_coverage_window(receipt, window)
    reconstruction = _reconstructions(args.reconstruction, decisive)
    kinds, all_cases, action_phrases = {}, {}, {}
    for kind in sorted(exclusions):
        cases = [Case(action, ledger.get(key, NO_LEDGER_TURN), outcome)
                 for key, (action, outcome) in sorted(joined[kind].items())]
        for case in cases:
            all_cases[case.action.key] = case
        outcomes = Counter(case.outcome for case in cases)
        passages = _kind_screens(cases, catalog, slots, dated, dates, exceptions, covered, action_phrases,
                                 action_gaps, receipt.get('turn_scope') == 'all', coverage_window)
        suspects = [r['passage_id'] for r in passages if r['evidence_level'] == 'suspect']
        if not cases:
            status = 'no_exact_decisive_actions'
        elif not outcomes['yes']:
            status = 'no_known_failures'
        elif not outcomes['no']:
            status = 'no_known_clean_actions'
        else:
            status = 'suspects_ranked' if suspects else 'no_screen_signal'
        reasons = dict(exclusions[kind])
        reasons['no_ledger_turn'] = sum(case.turn is NO_LEDGER_TURN for case in cases)
        reasons['ambiguous_ledger_turn'] = sum(case.turn.number is None and case.turn is not NO_LEDGER_TURN
                                               for case in cases)
        kinds[kind] = {'status': status, 'outcomes': {o: outcomes[o] for o in OUTCOMES},
                       'exclusions': reasons, 'suspects': suspects, 'passages': passages,
                       'reconstructed_candidates': _reconstruction_echoes(cases, reconstruction, action_phrases)}
    report = {'status': ('no_discovery_sessions' if not discovery else 'no_discovery_labels' if not kinds
                         else 'discovery_screens_only'), 'method': METHOD,
              'scope': {'hosts': sorted(args.host or ()), 'start_inclusive': utc(args.start) if window else None,
                        'end_exclusive': utc(args.end) if window else None},
              'split': {'seed': args.seed, 'discovery_sessions': len(discovery), 'held_out_sessions': len(held)},
              'coverage': dict(counts), 'kinds': kinds}
    args.out_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    write_json(args.out_dir / 'held-out.json', [dict(host=h, session_id=s) for h, s in sorted(held)])
    write_rows(args.out_dir / 'passage-packets.jsonl', _packets(all_cases, catalog, first_seen, kinds))
    write_json(args.out_dir / 'screens.json', report)
    return 0
