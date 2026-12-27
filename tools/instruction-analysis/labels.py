from dataclasses import dataclass
import json
from pathlib import Path
import subprocess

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
