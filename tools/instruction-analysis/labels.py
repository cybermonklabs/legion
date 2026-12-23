from collections import defaultdict
from dataclasses import dataclass
from datetime import timedelta
import json
from pathlib import Path
from random import Random
import subprocess

from kinds import OUTSIDE_CODEBOOK
from sources import SourceError, instant, read_rows


@dataclass(frozen=True)
class Label:
    case_id: str
    author: str
    identity_source: str
    verdict: str
    at: str
    notes: str = ''
    sample_commit: str | None = None


def _records(store):
    if str(store).startswith('gs://'):
        result = subprocess.run(['gcloud', 'storage', 'cat', str(store).rstrip('/') + '/**.json'],
                                capture_output=True, text=True)
        if result.returncode:
            if (not result.stdout and result.stderr.strip() ==
                    'ERROR: (gcloud.storage.cat) One or more URLs matched no objects.'):
                return
            raise SourceError(f'page labels: gcloud storage cat exited {result.returncode}')
        # Object writers need not put a newline after the JSON object.
        decoder = json.JSONDecoder()
        index = 0
        data = result.stdout
        while index < len(data):
            if data[index].isspace():
                index += 1
                continue
            record, index = decoder.raw_decode(data, index)
            yield record
    else:
        store = Path(store)
        if store.is_dir():
            for file in sorted(store.rglob('*.json')):
                yield json.loads(file.read_text(encoding='utf-8'))
        else:
            yield from read_rows(store)


def read_labels(store, counted_identity=None) -> list[Label]:
    if not store:
        return []
    latest = {}
    for r in _records(store):
        label = Label(r['case_id'], r['labeler'], r['identity_source'], r['verdict'], r['at'],
                      r.get('notes', ''), r.get('sample_commit'))
        key = label.case_id, label.author, label.identity_source, label.sample_commit
        if key not in latest or instant(latest[key].at) < instant(label.at):
            latest[key] = label
    labels = list(latest.values())
    return labels if counted_identity is None else owner_labels(labels, counted_identity)


def owner_labels(labels, owner, identity_source='tailscale'):
    return [label for label in labels if label.author == owner and label.identity_source == identity_source]


@dataclass(frozen=True)
class ReviewEffects:
    accepted: tuple[Label, ...]
    other_or_unsigned: int
    stale: int
    dismissed: frozenset[tuple[str, str]]
    reopened: dict[tuple[str, str], tuple[str, ...]]

    def dismisses(self, proposal):
        return (proposal.get('case_id'), proposal.get('sample_commit')) in self.dismissed


def review_effects(results, edits, counted_identity):
    edits = list(edits)
    signed = owner_labels(edits, counted_identity) if counted_identity else []
    if not signed:
        return ReviewEffects((), len(edits), 0, frozenset(), {})
    proposals = {}
    for result in results:
        if result['status'] == 'classified':
            for proposal in result['labels']:
                if case_id := proposal.get('case_id'):
                    if case_id in proposals:
                        raise ValueError('duplicate case ID in classified proposals')
                    proposals[case_id] = proposal
    latest = {}
    stale = 0
    for label in signed:
        proposal = proposals.get(label.case_id)
        if not label.sample_commit or not proposal or proposal.get('sample_commit') != label.sample_commit:
            stale += 1
            continue
        current = latest.get(label.case_id)
        if current is None or instant(label.at) > instant(current.at):
            latest[label.case_id] = label
    dismissed = set()
    by_week = defaultdict(set)
    for label in latest.values():
        if label.verdict != 'disagree':
            continue
        dismissed.add((label.case_id, label.sample_commit))
        kind = proposals[label.case_id]['kind']
        if kind not in {'no_failure', OUTSIDE_CODEBOOK}:
            day = instant(label.at).date()
            monday = (day - timedelta(days=day.weekday())).isoformat()
            by_week[monday, kind].add(label.case_id)
    return ReviewEffects(tuple(latest.values()), len(edits) - len(signed), stale, frozenset(dismissed),
                         {key: tuple(sorted(ids)) for key, ids in sorted(by_week.items()) if len(ids) >= 2})


def weekly_batch(episodes, results, week_start, *, seed):
    if week_start.weekday() != 0:
        raise ValueError('review week must start on a UTC Monday')
    end = week_start + timedelta(days=7)
    classified = {r['episode_id']: r for r in results if r['status'] == 'classified' and r['labels']}
    eligible = {e['id']: e for e in episodes if e['status'] == 'linked' and e['id'] in classified
                and week_start <= instant(e['message']['ts']).date() < end}
    selected = Random(seed).sample(sorted(eligible), min(20, len(eligible)))
    return [(eligible[ident], classified[ident]) for ident in selected]
