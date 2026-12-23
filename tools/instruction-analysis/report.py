from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
from hashlib import file_digest, sha256
import json
import os
from pathlib import Path
import random
import re
import subprocess
import sys
from urllib.parse import urlsplit

from classify import classify_all, jev_key, questions_for, replay_probabilities, solve_file
from episodes import build_episodes
from kinds import OUTSIDE_CODEBOOK, Codebook, Kind, closed_read, episode_state, freeze_codebook
from labels import read_labels, read_review_cases, review_effects
from models import Gateway, JEV, OPUS, SOL, gateway_opus_classifier, typesafe_jev
from pull import Word, pull_words
from sources import SourceError, artifact_writer, instant, read_rows, utc, write_json, write_rows

AUDIT_SIZE = 100
AUDIT_SEED = 60417
PHASES = ('full', 'prepare', 'jev', 'finish')
CASE_LINK = re.compile(r'\[episode\]\(([^()\s]+)\)')
CLASSIFIERS = {
    'jev': 'Jev',
    'gateway-opus': 'Claude Opus 5.5 (gateway fallback; model-estimated probabilities)',
    'staged-opus': 'Claude Opus 5.5 (staged model-estimated probabilities)',
}
NOT_A_KIND = {'no_failure', OUTSIDE_CODEBOOK}
FROZEN_CLASSIFIER = 'frozen-opus'


def _named_predictions(result):
    proposed = {label['kind'] for label in result['labels']} - NOT_A_KIND
    fields = {'named_predictions', 'unresolved_kinds', 'missing_citations'}
    if not fields & result.keys():
        return proposed
    if not fields <= result.keys():
        raise ValueError('incomplete frozen decision fields')
    frozen = set(result['named_predictions'])
    unresolved = set(result['unresolved_kinds'])
    missing = set(result['missing_citations'])
    if (frozen & (NOT_A_KIND | unresolved) or proposed & missing or frozen != proposed | missing
            or (frozen and any(label['kind'] in NOT_A_KIND for label in result['labels']))):
        raise ValueError('the labels and missing citations do not match the frozen decisions')
    return frozen


def _counted_kinds(result, reviews):
    # A kind whose proposal the counted reviewer dismissed leaves the counts. A named prediction
    # with no cited proposal has no case to review, so it stays.
    dismissed = {label['kind'] for label in result['labels'] if reviews is not None and reviews.dismisses(label)}
    return _named_predictions(result) - dismissed


def episode_index(out_dir):
    episodes = {}
    for episode in read_rows(out_dir / 'episodes.jsonl'):
        identity = episode['id']
        if identity in episodes:
            raise ValueError(f'duplicate episode ID: {identity}')
        episodes[identity] = episode
    return episodes


def write_cases(output, episodes):
    cases = output / 'episodes'
    cases.mkdir(mode=0o700)
    for i, episode in enumerate(episodes, 1):
        write_json(cases / f'{i:06d}.json', episode)


def _correction_key(episode):
    event = episode['message'].get('event') or {}
    broadcast = (event.get('payload') or {}).get('broadcast_id')
    return ('broadcast', broadcast) if broadcast else ('episode', episode['id'])


def _rows(episodes, results, start, end, reviews=None):
    in_window = {e['id']: e for e in episodes
                 if e['status'] == 'linked' and instant(start) <= instant(e['message']['ts']) < instant(end)}
    by_kind = defaultdict(list)
    for result in results:
        if result['status'] != 'classified' or result['episode_id'] not in in_window:
            continue
        episode = in_window[result['episode_id']]
        for name in _counted_kinds(result, reviews):
            by_kind[name].append(episode)
    return by_kind


def _audit(results, audit):
    pipeline = {r['episode_id']: _named_predictions(r) | {label['kind'] for label in r['labels']
                                                        if label['kind'] == OUTSIDE_CODEBOOK}
                for r in results if r['status'] == 'classified'}
    cases = [row for row in audit if row['status'] == 'read' and row['episode_id'] in pipeline]
    per_kind = defaultdict(Counter)
    agree = 0
    for row in cases:
        a, b = pipeline[row['episode_id']], set(row['kinds'])
        agree += a == b
        for name in a | b:
            per_kind[name]['either'] += 1
            per_kind[name]['disagree'] += name not in a or name not in b
    return agree, len(cases), per_kind


def _cell(value):
    return str(value).replace('\n', ' ').replace('\r', ' ').replace('|', r'\|')


BEFORE_CONTEXT_PREFIX = 'Before-context shortened'


def _before_context_count(episodes):
    n = sum(e.get('before_window', {}).get('cut') is not None for e in episodes)
    return f'{BEFORE_CONTEXT_PREFIX} to the last 200,000 characters in {n} episodes.'


def render_report(out_dir, book, metadata, exclusions, audit, passages=None, *, reviews=None):
    episodes = list(episode_index(out_dir).values())
    start, end = map(instant, (metadata['start'], metadata['end']))
    in_window = {e['id'] for e in episodes if start <= instant(e['message']['ts']) < end}
    results = [r for r in read_rows(out_dir / 'labels.jsonl') if r['episode_id'] in in_window]
    grouped = _rows(episodes, results, metadata['start'], metadata['end'], reviews)
    outside = {r['episode_id']: label['reason'] for r in results if r['status'] == 'classified'
               for label in r['labels'] if label['kind'] == OUTSIDE_CODEBOOK
               and (reviews is None or not reviews.dismisses(label))}
    definitions = {kind.id: kind for kind in book.kinds}
    links = {e['id']: f'episodes/{i:06d}.json' for i, e in enumerate(episodes, 1)}
    audit = [r for r in audit if r['episode_id'] in in_window]
    agreement, compared, contested = _audit(results, audit)
    started = metadata['started_at']
    model_names = ', '.join(f'`{_cell(model)}`' for model in metadata['models'])
    text = ['# Instruction analysis: diagnosis', '',
            f'Window: `{metadata["start"]}` inclusive to `{metadata["end"]}` exclusive.',
            f'Source commit: `{metadata["commit"]}`.', f'Codebook: `{book.version}`.',
            f'Model versions: {model_names}.', f'Run started: `{started}`.',
            f'Elapsed: {metadata["wall_seconds"]:.2f} seconds.', '', '## Coverage', '',
            f'Owner messages: {len(in_window)}. Classified: {sum(r["status"] == "classified" for r in results)}.',
            'Counts describe the messages read in this window, not a causal comparison.',
            'For each kind, a broadcast sent to several sessions counts as one correction.',
            f'Eligible for independent reading: {sum(e["status"] == "linked" and e["id"] in in_window for e in episodes)} linked messages.',
            '',
            '## Exclusions and gaps', '', '| Reason | Count |', '| --- | ---: |']
    if 'classifier' in metadata:
        classifier = metadata['classifier']
        description = ('Claude Opus 5.5 with focused Fable adjudication of undecided cells'
                       if classifier == FROZEN_CLASSIFIER else CLASSIFIERS[classifier])
        text.insert(6, f'Classifier: {description}.')
        if classifier == FROZEN_CLASSIFIER:
            text.insert(text.index('## Exclusions and gaps') - 1,
                        'Counts preserve the frozen rule’s named predictions even when a citation is unavailable. '
                        'Unresolved cells do not emit a positive label.')
    if reviews and reviews.dismissed:
        text.insert(text.index('## Exclusions and gaps') - 1,
                    f'Authenticated page reviews rejected {len(reviews.dismissed)} proposed labels. '
                    'The counts exclude them; the independent reading compares the original classifier.')
    if any('before_window' in episode for episode in episodes):
        text.insert(text.index('## Exclusions and gaps') - 1,
                    _before_context_count(e for e in episodes if e['id'] in in_window))
    text.extend(f'| {_cell(key.replace("_", " "))} | {value} |' for key, value in sorted(exclusions.items()))
    if coverage := metadata.get('source_coverage'):
        text += ['', '## Source coverage', '',
                 f'Legion PostgreSQL raw journal: {coverage["raw_legion_postgres"]}.']
        if unread := coverage['raw_journal_unread_episodes']:
            text.append(f'Raw-only fields are UNKNOWN in {unread} episodes.')
        if hosts := coverage['normalized_legion_hosts']:
            text.append('Used normalized transcript evidence for these Legion hosts: '
                        + ', '.join(f'`{_cell(host)}`' for host in hosts) + '.')
        if stale := coverage['stale_transcript_hosts']:
            text += ['Transcript coverage through the end of the window is UNKNOWN for these hosts:']
            text.extend(f'- `{_cell(host)}`: last import `{_cell(stamp)}`.'
                        if stamp else f'- `{_cell(host)}`: no observed import.'
                        for host, stamp in sorted(stale.items()))
        if coverage['raw_legion_postgres'] == 'UNKNOWN' or stale:
            text.append('The report counts the evidence read. It does not establish the frequency of omitted cases.')
    header = ['', '| Kind | Corrections | Sessions | Examples | Evidence | Definition |',
              '| --- | ---: | ---: | --- | --- | --- |']
    text += ['', '## Recurring in three or more sessions'] + header
    rare = []
    for name, rows in sorted(grouped.items(), key=lambda item: (-len(item[1]), item[0])):
        distinct = {row['id']: row for row in rows}
        sessions = {}
        for e in distinct.values():
            sessions.setdefault(e['session_id'], e['id'])
        corrections = len({_correction_key(e) for e in distinct.values()})
        prefix = f'| `{name}` | {corrections} | {len(sessions)} |'
        definition = _cell(definitions[name].definition)
        if len(sessions) < 3:
            rare.append(f'{prefix} — | Not attributed | {definition} |')
            continue
        link_base = metadata.get('link_base', '')
        examples = ', '.join(f'[episode]({link_base}{links[eid]})' for eid in list(sessions.values())[:2])
        candidates = (passages or {}).get(name, [])
        evidence = 'Cause unknown; no passage assessed in this diagnosis.'
        if candidates:
            if any(p['evidence'] not in {'suspect', 'cause unknown'} for p in candidates):
                raise ValueError('diagnosis without held-out reruns cannot declare a cause')
            evidence = '; '.join(f'{_cell(p["passage"])} ({_cell(p["file"])}, '
                                 f'{_cell(p["version"])}, {_cell(p["evidence"])})' for p in candidates)
        text.append(f'{prefix} {examples} | {evidence} | {definition} |')
    text += ['', '## Fewer than three sessions'] + header + rare
    if reviews and reviews.reopened:
        text += ['', '## Definitions to reopen', '',
                 '| Week starting UTC | Kind | Disagreements |', '| --- | --- | ---: |']
        for (week, kind), cases in reviews.reopened.items():
            text.append(f'| {week} | `{kind}` | {len(cases)} |')
    if outside:
        text += ['', '## Corrections outside the codebook', '',
                 'These corrections did not match a frozen kind. They are listed separately, without attribution.', '',
                 '| Case | Reviewer’s reason |', '| --- | --- |']
        for identity, reason in outside.items():
            text.append(f'| `{links[identity]}` | {_cell(reason)} |')
    unfrozen = [kind for kind in metadata.get('assessed_kinds', []) if kind['id'] not in definitions]
    if unfrozen:
        text += ['', '## Observed in discovery, not frozen', '',
                 'These are discovery observations, not counts for the full window.', '',
                 '| Kind | Messages | Sessions | Reader agreement |',
                 '| --- | ---: | ---: | --- |']
        for kind in unfrozen:
            alpha = 'unknown' if kind['alpha'] is None else f'{kind["alpha"]:.2f}'
            text.append(f'| `{kind["id"]}` | {kind["observed_messages"]} | {kind["observed_sessions"]} '
                        f'| {alpha} across {kind["compared"]} compared messages |')
    text += ['', '## Independent reading', '',
             f'Exact kind-set agreement: {agreement} of {compared} comparable messages '
             f'({len(audit)} sampled before codebook discovery).',
             'Per-kind denominators count messages where either reader applied that kind.', '',
             '| Kind | Disagreements | Compared | Result |', '| --- | ---: | ---: | --- |']
    if contested[OUTSIDE_CODEBOOK]['either']:
        text.insert(-4, f'Outside the codebook: {contested[OUTSIDE_CODEBOOK]["disagree"]} disagreements '
                        f'of {contested[OUTSIDE_CODEBOOK]["either"]} cases identified by either reader.')
    for name in sorted(definitions):
        counts = contested[name]
        outcome = ('unknown' if not counts['either'] else 'unreliable' if 2 * counts['disagree'] > counts['either']
                   else 'not flagged')
        text.append(f'| `{name}` | {counts["disagree"]} | {counts["either"]} | {outcome} |')
    return '\n'.join(text) + '\n'


def verify_report(text, out_dir, start, end, *, link_base='', reviews=None):
    expected = defaultdict(dict)
    episodes = episode_index(out_dir)
    lo, hi = instant(start), instant(end)
    in_window = {e['id'] for e in episodes.values() if lo <= instant(e['message']['ts']) < hi}
    classified = 0
    for result in read_rows(out_dir / 'labels.jsonl'):
        e = episodes[result['episode_id']]
        if result['status'] == 'classified' and e['status'] == 'linked' and e['id'] in in_window:
            classified += 1
            for name in _counted_kinds(result, reviews):
                expected[name][e['id']] = e['session_id']
    lines = text.splitlines()
    if [line for line in lines if line.startswith('Owner messages:')] != [
        f'Owner messages: {len(in_window)}. Classified: {classified}.',
    ]:
        raise ValueError('report coverage differs from episodes and labels')
    if any('before_window' in episode for episode in episodes.values()):
        if [line for line in lines if line.startswith(BEFORE_CONTEXT_PREFIX)] != [
            _before_context_count(episodes[identity] for identity in in_window),
        ]:
            raise ValueError('report before-context count differs from episodes')
    found, links = set(), 0
    section = None
    for line in lines:
        if line.startswith('## '):
            section = line[3:]
        if section not in {'Recurring in three or more sessions', 'Fewer than three sessions'}:
            continue
        if not (m := re.match(r'^\| `([a-z][a-z0-9_-]*)` \| (\d+) \| (\d+) \|', line)):
            continue
        name, corrections, sessions = m.groups()
        if name not in expected or name in found:
            raise ValueError(f'report has an extra or duplicate kind: {name}')
        found.add(name)
        record = expected[name]
        n = len(set(record.values()))
        corrections_count = len({_correction_key(episodes[identity]) for identity in record})
        if (int(corrections), int(sessions)) != (corrections_count, n):
            raise ValueError(f'report count differs from labels: {name}')
        running = section == 'Recurring in three or more sessions'
        examples = CASE_LINK.findall(line)
        if running != (n >= 3) or len(examples) != (2 if running else 0):
            raise ValueError(f'report class or example count is wrong: {name}')
        example_sessions = set()
        for link in examples:
            if not link.startswith(link_base):
                raise ValueError(f'episode link points outside the result prefix: {link}')
            link = link[len(link_base):]
            if not re.fullmatch(r'episodes/[0-9]{6}\.json', link):
                raise ValueError(f'episode link has an invalid path: {link}')
            try:
                case = json.loads((out_dir / link).read_text())
                if case != episodes[case['id']]:
                    raise ValueError('episode file content differs from source')
                example_sessions.add(record[case['id']])
            except (OSError, ValueError, KeyError) as exc:
                raise ValueError(f'report episode link is not valid for {name}: {link}') from exc
            links += 1
        if len(examples) != len(example_sessions):
            raise ValueError(f'report examples repeat a session: {name}')
    if found != expected.keys():
        raise ValueError('report left out counted kinds')
    return {'kinds': len(found), 'links': links}


def configure(parser):
    parser.add_argument('--start', required=True, help='Inclusive UTC window start')
    parser.add_argument('--end', required=True, help='Exclusive UTC window end')
    parser.add_argument('--output', type=Path, default=os.environ.get('ANALYSIS_OUTPUT'),
                        help='Private output directory (or ANALYSIS_OUTPUT)')
    parser.add_argument('--phase', choices=('full', 'prepare', 'jev', 'finish'),
                        default=os.environ.get('ANALYSIS_DIAGNOSE_PHASE', 'full'))
    parser.add_argument('--resume-prepare', action='store_true',
                        help='Resume model discovery in the same private prepared output directory')
    parser.add_argument('--workers', type=int, default=4)
    parser.add_argument('--classifier', choices=tuple(CLASSIFIERS), default='jev',
                        help='Use Jev, live gateway Opus 5.5, or staged Opus 5.5 results')
    parser.add_argument('--comparison-results', type=Path,
                        help='Probability vectors from the other staged classifier; the reader decides disagreements')
    parser.add_argument('--page-labels', default=os.environ.get('ANALYSIS_PAGE_LABELS'))
    parser.add_argument('--counted-identity', default=os.environ.get('ANALYSIS_LABEL_IDENTITY'))
    parser.add_argument('--review-batches', default=os.environ.get('ANALYSIS_REVIEW_BATCHES'),
                        help='Review-batch receipts (a directory or gs:// prefix) that export wrote')
    parser.add_argument('--passages', type=Path, help='Optional supporting passage evidence by kind')
    parser.add_argument('--link-base', default=os.environ.get('ANALYSIS_LINK_BASE', ''),
                        help='Authenticated HTTPS URL of the published result directory')


def _model(gateway, name):
    try:
        provider, model = os.environ[name].split('/', 1)
    except (KeyError, ValueError):
        raise SourceError(f'{name} must name provider/model') from None
    return model, gateway.reader(provider, model)


def _source_commit():
    if packaged := os.environ.get('ANALYSIS_SOURCE_COMMIT'):
        return packaged
    cwd = str(Path(__file__).parent)
    if subprocess.check_output(['git', '-C', cwd, 'status', '--porcelain', '--', '.'], text=True).strip():
        raise SourceError('commit the diagnosis tool before analyzing live data')
    return subprocess.check_output(['git', '-C', cwd, 'rev-parse', 'HEAD'], text=True).strip()


def _episode_digest(output):
    with (output / 'episodes.jsonl').open('rb') as stream:
        return file_digest(stream, 'sha256').hexdigest()


def _prepare_sources(args, output):
    checkpoint = output / 'prepare-episodes.json'
    identity = dict(start=args.start, end=args.end, commit=_source_commit(),
                    adjudicator_route=os.environ.get('ANALYSIS_ADJUDICATOR_MODEL'))
    if getattr(args, 'resume_prepare', False):
        if not checkpoint.is_file():
            raise SourceError('no complete episode checkpoint to resume')
        inputs = json.loads(checkpoint.read_text())
        if any(inputs.get(key) != value for key, value in identity.items()):
            raise SourceError('prepared episode window, source commit, or adjudicator changed')
        if _episode_digest(output) != inputs['episodes_sha256']:
            raise SourceError('prepared episode bytes changed')
        return list(episode_index(output).values()), inputs

    started = datetime.now(timezone.utc).isoformat()
    receipt = pull_words(args.start, args.end, output)
    if any(status != 'read' for status in receipt.sources.values()) or not receipt.kept:
        raise SourceError('UNKNOWN: no usable message corpus; see pull-receipt.json')
    prior = json.loads((output / 'prior-dispatch.json').read_text())
    deliveries = json.loads((output / 'direct-deliveries.json').read_text())
    episodes = build_episodes([Word(**w) for w in read_rows(output / 'words.jsonl')], output,
                              start=args.start, end=args.end, prior_dispatch=prior, direct_deliveries=deliveries)
    records = list(episode_index(output).values())
    write_cases(output, records)
    loads = json.loads((output / 'episode-loads.json').read_text())
    end = instant(args.end)
    missing = episodes['postgres_sessions_missing']
    unread = episodes['raw_journal_unread_episodes']
    coverage = {
        'raw_legion_postgres': 'read' if episodes['postgres_sessions_read'] and not (missing or unread) else 'UNKNOWN',
        'raw_journal_unread_episodes': unread,
        'normalized_legion_hosts': sorted({record['host'] for record in records
                                          if record.get('source') == 'transcript-store'
                                          and record.get('host', '').startswith('legion-')}),
        'stale_transcript_hosts': {host: stamp for host, stamp in loads.items() if not stamp or instant(stamp) < end},
    }
    inputs = {**identity, 'started_at': started, 'episodes_sha256': _episode_digest(output),
              'source_coverage': coverage, 'exclusions': {**receipt.exclusions, **episodes}}
    write_json(checkpoint, inputs, replace=True)
    return records, inputs


def _prepare(args, output, gateway, third):
    records, inputs = _prepare_sources(args, output)
    eligible = [e for e in records if e['status'] == 'linked']
    random.Random(AUDIT_SEED).shuffle(eligible)
    if len(eligible) < AUDIT_SIZE:
        raise SourceError(f'only {len(eligible)} linked messages; audit needs {AUDIT_SIZE}')
    held_out, discovery = eligible[:AUDIT_SIZE], eligible[AUDIT_SIZE:]
    sample = [episode['id'] for episode in held_out]
    sample_path = output / 'held-out.json'
    if sample_path.exists():
        if json.loads(sample_path.read_text()) != sample:
            raise SourceError('prepared held-out sample changed')
    else:
        write_json(sample_path, sample, replace=True)
    book = freeze_codebook(discovery, (gateway.reader('anthropic', OPUS), gateway.reader('openai', SOL)),
                           third, output, args.workers)
    if not book.kinds:
        raise SourceError('no kind qualified for the frozen codebook; see codebook.json')
    questions = questions_for(book)
    write_rows(output / 'jev-requests.jsonl',
               ({'key': jev_key(state := episode_state(e), questions), 'state': state, 'questions': questions}
                for e in eligible), replace=True)
    write_json(output / 'run-inputs.json', inputs, replace=True)


def _staged_comparison(path, model):
    rows = list(read_rows(path))
    compare = replay_probabilities(rows, model)
    digest = sha256()
    for row in sorted(rows, key=lambda record: record['key']):
        if row.get('context_limit'):
            outcome = {'context_limit': True}
        elif 'unread_reason' in row:
            outcome = {'unread_reason': row['unread_reason']}
        elif 'error' in row:
            outcome = {'error': row['error']}
        else:
            outcome = {'probabilities': row['probabilities']}
        digest.update(json.dumps([row['key'], outcome], sort_keys=True, separators=(',', ':')).encode())
        digest.update(b'\n')
    return compare, digest.hexdigest()


def _classifier_unread_counts(results):
    reasons = Counter(r['error'] for r in results if r['status'] == 'classifier_unread')
    return {'classifier_unread_malformed_response': reasons['malformed_response'],
            'classifier_unread_model_refusal': reasons['model refusal']}


def _finish(args, output, reader, third_version, audit_version, auditor, jev, compare=None, comparison=None):
    records = list(episode_index(output).values())
    data = json.loads((output / 'codebook.json').read_text())
    book = Codebook(data['version'], tuple(Kind(**kind) for kind in data['kinds']))
    inputs = json.loads((output / 'run-inputs.json').read_text())
    if (inputs['start'], inputs['end']) != (args.start, args.end):
        raise SourceError('staged run does not match the requested data window')
    classifier_path = output / 'classifier.json'
    classifier_config = {'classifier': args.classifier, 'adjudicator': os.environ['ANALYSIS_ADJUDICATOR_MODEL']}
    if comparison:
        classifier_config.update(comparison)
    if classifier_path.exists():
        if json.loads(classifier_path.read_text()) != classifier_config:
            raise SourceError('cannot resume a diagnosis using another classifier or adjudicator')
    else:
        if (output / 'labels.jsonl').exists():
            raise SourceError('cannot resume a diagnosis without saved classifier provenance')
        write_json(classifier_path, classifier_config)
    results = classify_all(records, book, jev, reader, output, args.workers, compare=compare)
    calls_path = output / 'model-calls.jsonl'
    audit_purpose = 'independent held-out audit'
    built_models = {r['served_model'] for r in read_rows(calls_path) if r['purpose'] != audit_purpose}
    built_models.update(r['classifier_model'] for r in results if r['status'] == 'classified')
    if comparison:
        built_models.add(comparison['comparison_model'])
    held_out = set(json.loads((output / 'held-out.json').read_text()))
    audit_path = output / 'audit.jsonl'
    audit_route = os.environ['ANALYSIS_AUDIT_MODEL']
    audited = {r['episode_id']: r for r in read_rows(audit_path) if r['status'] == 'read'} if audit_path.exists() else {}

    def audit(e):
        if e['id'] in audited:
            if audited[e['id']].get('requested_route') != audit_route:
                raise SourceError('cannot resume an audit using another model')
            if not audited[e['id']].get('served_model') or audited[e['id']]['served_model'] in built_models:
                raise SourceError('saved audit has no independent served model')
            return audited[e['id']]
        served = None

        def read(*arguments):
            nonlocal served
            reply = auditor(*arguments)
            served = reply['_model']
            if served in built_models:
                raise SourceError('audit model was used to build the labels')
            return reply

        for _ in range(3):
            try:
                kinds = sorted(closed_read(read, e, book.kinds, audit_purpose, allow_outside=True))
                return {'episode_id': e['id'], 'status': 'read', 'requested_model': audit_version,
                        'requested_route': audit_route, 'served_model': served, 'kinds': kinds}
            except SourceError as exc:
                error = str(exc)
                break
            except (ValueError, KeyError, TypeError) as exc:
                error = type(exc).__name__
        return {'episode_id': e['id'], 'status': 'audit_unknown', 'error': error}
    with ThreadPoolExecutor(max_workers=args.workers) as pool:
        write_rows(audit_path, pool.map(audit, (e for e in records if e['id'] in held_out)),
                   replace=audit_path.exists())
    checks = list(read_rows(audit_path))
    reviews = review_effects(results, read_labels(args.page_labels), args.counted_identity,
                             review_cases=read_review_cases(args.review_batches) if args.page_labels else {})
    exclusions = {**inputs['exclusions'],
                  **{key: data.get(key, 0) for key in ('discovery_unknown', 'discovery_bad_citations', 'freeze_read_unknown')},
                  'page_labels_other_or_unsigned': reviews.other_or_unsigned,
                  'page_labels_owner_stale_or_missing': reviews.stale,
                  'page_labels_owner': len(reviews.accepted),
                  'page_labels_synthetic_or_non_review': reviews.non_review,
                  'classification_unknown': sum(r['status'] == 'classification_unknown' for r in results),
                  'classifier_yes_disputed_by_reader': sum(len(r.get('disputed', ())) for r in results),
                  **_classifier_unread_counts(results),
                  'episode_model_context_limit': sum(r['status'] == 'episode_model_context_limit' for r in results),
                  'audit_unknown': AUDIT_SIZE - _audit(results, checks)[1]}
    inputs['wall_seconds'] = (datetime.now(timezone.utc) - instant(inputs['started_at'])).total_seconds()
    inputs['link_base'] = args.link_base
    inputs['assessed_kinds'] = data.get('assessed_kinds', [])
    inputs['classifier'] = args.classifier
    inputs['models'] = sorted({OPUS, SOL, third_version, audit_version}
                              | {r['served_model'] for r in read_rows(calls_path)} | built_models)
    if args.page_labels:
        inputs['review_effects'] = {
            'dismissed': sorted(reviews.dismissed),
            'reopened': [{'week_start': week, 'kind': kind, 'case_ids': cases}
                         for (week, kind), cases in reviews.reopened.items()],
        }
    write_json(output / 'run-receipt.json', {**inputs, 'exclusions': exclusions}, replace=True)
    passages = json.loads(args.passages.read_text()) if args.passages else None
    text = render_report(output, book, inputs, exclusions, checks, passages, reviews=reviews)
    receipt = verify_report(text, output, args.start, args.end, link_base=args.link_base, reviews=reviews)
    write_json(output / 'report-check.json', {**receipt, 'held_out': len(checks)}, replace=True)
    with artifact_writer(output / 'diagnosis-v0.md', replace=True) as stream:
        stream.write(text)
    print(f'{len(records)} owner messages; {receipt["kinds"]} kinds; {receipt["links"]} episode links checked')
    if exclusions['classification_unknown'] or exclusions['audit_unknown'] or len(checks) != AUDIT_SIZE:
        raise SourceError('diagnosis incomplete: some model judgments are UNKNOWN')


def run(args):
    try:
        return _run(args)
    except (SourceError, OSError, TypeError, KeyError, ValueError, subprocess.CalledProcessError) as exc:
        print(f'diagnose: {exc}', file=sys.stderr)
        return 2


def _run(args):
    args.start, args.end = utc(args.start), utc(args.end)
    if args.phase not in PHASES:
        raise ValueError('phase must be full, prepare, jev or finish')
    if instant(args.start) >= instant(args.end) or args.output is None or args.workers < 1:
        raise ValueError('require start < end, a private --output directory, and at least one worker')
    os.umask(0o077)
    if args.link_base:
        base = urlsplit(args.link_base)
        if base.scheme != 'https' or not base.netloc or base.query or base.fragment or base.username:
            raise ValueError('--link-base must be an authenticated HTTPS directory URL')
        args.link_base = args.link_base.rstrip('/') + '/'
    if args.page_labels and not args.counted_identity:
        raise ValueError('--counted-identity is required when reading page labels')
    if args.page_labels and not args.review_batches:
        raise ValueError('--review-batches is required when reading page labels')
    output = args.output
    if args.resume_prepare and args.phase != 'prepare':
        raise ValueError('--resume-prepare requires --phase prepare')
    if args.phase == 'jev' and args.classifier != 'jev':
        raise ValueError('--phase jev requires --classifier jev')
    if args.classifier == 'staged-opus' and args.phase != 'finish':
        raise ValueError('--classifier staged-opus requires --phase finish')
    if args.comparison_results and (args.phase != 'finish' or args.classifier == 'gateway-opus'):
        raise ValueError('--comparison-results requires a staged classifier in --phase finish')
    if args.phase == 'jev':
        jev = typesafe_jev(output / 'jev-calls.jsonl')
        path = output / 'jev-results.jsonl'
        solve_file(output / 'jev-requests.jsonl', path, jev, args.workers)
        errors = sum('error' in r for r in read_rows(path))
        if errors:
            raise SourceError(f'{errors} Jev requests are UNKNOWN; repeat this phase to retry them')
        return 0
    jev = None
    if args.phase == 'full' and args.classifier == 'jev':
        jev = typesafe_jev(output / 'jev-calls.jsonl')
    if args.phase in {'full', 'prepare'} and not args.resume_prepare:
        output.mkdir(mode=0o700)
    gateway = Gateway.from_environment(output / 'model-calls.jsonl')
    third_version, third = _model(gateway, 'ANALYSIS_ADJUDICATOR_MODEL')
    if third_version in {OPUS, SOL}:
        raise ValueError('the adjudicator must not be either discovery reader')
    if args.phase in {'full', 'prepare'}:
        _prepare(args, output, gateway, third)
    if args.phase == 'prepare':
        return 0
    audit_version, auditor = _model(gateway, 'ANALYSIS_AUDIT_MODEL')
    compare_model = (OPUS if args.classifier == 'jev' else JEV) if args.comparison_results else None
    if audit_version in {OPUS, SOL, third_version, compare_model}:
        raise ValueError('the audit reader must not have built the labels')
    compare = comparison = None
    if args.comparison_results:
        compare, comparison_sha256 = _staged_comparison(args.comparison_results, compare_model)
        comparison = {'comparison_sha256': comparison_sha256, 'comparison_model': compare_model}
    if args.classifier == 'gateway-opus':
        jev = gateway_opus_classifier(gateway)
    elif args.phase == 'finish':
        filename, model = ('opus-results.jsonl', OPUS) if args.classifier == 'staged-opus' else ('jev-results.jsonl', JEV)
        jev = replay_probabilities(read_rows(output / filename), model)
    _finish(args, output, third, third_version, audit_version, auditor, jev, compare=compare, comparison=comparison)
    return 0
