"""Classify a closed UTC week and audit a sealed draw of its corrections."""

import json
import os
import re
import subprocess
import sys
from collections import Counter
from datetime import UTC, date, datetime, timedelta
from pathlib import Path
from random import Random
from tempfile import TemporaryDirectory

from export import build_packet, review_receipt, write_packet
from kinds import ID
from labels import label_time, read_labels
from models import JEV, OPUS, SOL, Gateway, typesafe_jev
from report import _prepare_sources
from sources import SourceError, instant, read_rows, redact_credentials
from unseen_gateway import GatewayStop
from weekly_audit import draw, rates
from weekly_models import (
    BatchReader,
    classify,
    discover,
    model_audit,
    question,
    trusted_directions,
)
from weekly_store import Store, digest, encode, read_pinned
from weekly_usage import aggregate_trace, usage_summary

AUDIT_SIZE = 20


def configure(parser):
    parser.add_argument('--week-start', type=date.fromisoformat, required=True, help='Monday of a closed UTC week')
    parser.add_argument('--codebook', required=True, help='Sealed Tier A/B codebook (local file or gs:// object)')
    parser.add_argument('--codebook-sha256', required=True)
    parser.add_argument('--trust', required=True, help='Sealed direction-specific Jev trust table')
    parser.add_argument('--trust-sha256', required=True)
    parser.add_argument('--output', required=True, help='Private output prefix unique to this week')
    parser.add_argument('--dataset', required=True, help='Unique review page dataset slug')
    parser.add_argument('--seed', required=True, type=int, help='Seed sealed before reading weekly results')
    parser.add_argument('--audit-reviewer', required=True, help='Verified page reviewer login')
    parser.add_argument('--page-labels', help='Read-only page label store')
    parser.add_argument('--page-logs', help='Protected prefix for the page’s .eval logs')
    parser.add_argument('--review-batches', help='Protected prefix for the page’s review batch receipts')
    parser.add_argument('--prepare-review', action='store_true', help='Publish the draw without evaluating its audit')
    parser.add_argument('--dispatch-issue', help='Attach the checked weekly report to this Dispatch issue')
    parser.add_argument('--fixture', type=Path, help='Local synthetic episode and model replies; disallows cloud writes')


def window(monday, now):
    end = monday + timedelta(days=7)
    if monday.weekday() != 0 or end > now.astimezone(UTC).date():
        raise ValueError('the week must start on a Monday and already be closed in UTC')
    return monday.isoformat() + 'T00:00:00Z', end.isoformat() + 'T00:00:00Z'


def _episodes(rows, start, end):
    selected = {}
    for row in rows:
        ident = row['id']
        if ident in selected or not instant(start) <= instant(row['message']['ts']) < instant(end):
            raise SourceError('duplicate or out-of-week correction in the weekly corpus')
        selected[ident] = row
    # Model output never changes the denominator. In particular, a correction
    # with unavailable evidence must still contribute unknown cells.
    return selected


def _store_json(store, name):
    data = store.read(name)
    return None if data is None else json.loads(data)


def _checkpoint(store, name, build):
    data = _store_json(store, name)
    if data is not None:
        return data
    data = encode(redact_credentials(build()))
    store.seal(name, data)
    return json.loads(data)


def _indexed_kinds(codebook):
    kinds = codebook['kinds']
    result = {row['id']: row for row in kinds}
    if (not result or len(result) != len(kinds) or any(not ID.fullmatch(name) for name in result)
            or any(row['tier'] not in ('A', 'B') for row in kinds)):
        raise SourceError('invalid Tier A/B kind inventory')
    return result


def _from_gateway(reader, expected):
    def read(purpose, prompt, state):
        response = reader(purpose, prompt, state)
        if response.get('_model') != expected:
            raise SourceError('weekly gateway served a different model')
        return response

    return read


def _live_group(store, reader, name):
    def read(stage, jobs):
        def build():
            answers = {}
            for ident, (prompt, state) in jobs.items():
                try:
                    answers[ident] = reader(stage, prompt, state)
                except SourceError:
                    continue
            return answers

        return _checkpoint(store, f'live/{name}/{stage}-{digest(encode(jobs))}.json', build)

    return read


def _review_draw(episodes, rows, kinds, seed, dataset, scope):
    linked = sorted(key for key, row in episodes.items() if row['status'] == 'linked')
    draw_seed = int(digest(encode(['weekly-review', seed])), 16)
    sampled = sorted(Random(draw_seed).sample(linked, min(AUDIT_SIZE, len(linked))))
    by_cell = {(row['episode_id'], row['kind']): row for row in rows}
    batch, memberships = [], {}
    for key in sampled:
        proposals = []
        for kind in sorted(kinds):
            row = by_cell[key, kind]
            definition = kinds[kind]
            case_id = 'weekly-' + digest(encode([dataset, key, kind]))[:32]
            revision = digest(encode([scope, episodes[key], definition, row, 'review-kind-applies']))
            # The reviewer always answers whether the kind applies. Do not
            # show the prediction or its supporting rationale.
            proposal = {'case_id': case_id, 'sample_commit': revision, 'kind': kind, 'lines': [],
                        'reason': f'{definition["definition"]} Include: {definition["include"]} '
                                  f'Exclude: {definition["exclude"]}'}
            proposals.append(proposal)
            memberships[case_id] = {'episode_id': key, 'kind': kind, 'sample_commit': revision}
        batch.append((episodes[key], {'labels': proposals}))
    return sampled, batch, memberships


def _publish_draw(store, args, root, batch, members):
    if not batch:
        return
    filename = args.dataset + '.eval'
    data = store.read(filename)
    if data is None:
        packet = build_packet(batch, args.dataset)
        receipt = review_receipt(packet, args.week_start, args.seed)
        if {(r['case_id'], r['sample_commit']) for r in receipt['cases']} != {
                (case, row['sample_commit']) for case, row in members.items()}:
            raise SourceError('review export membership did not match the sealed draw')
        path = root / filename
        write_packet(path, packet)
        data = path.read_bytes()
        if not store.create(filename, data):
            data = store.read(filename)
    from inspect_ai.log import read_eval_log

    if data is None:
        raise SourceError('persisted review packet disappeared')
    path = root / filename
    path.write_bytes(data)
    try:
        packet = read_eval_log(str(path))
        packet_members = {(sample.id, sample.metadata['sample_commit']) for sample in packet.samples}
    except (KeyError, OSError, TypeError, ValueError):
        raise SourceError('could not read the sealed review packet') from None
    if (packet.eval.dataset.name != args.dataset or len(packet.samples) != len(members)
            or packet_members != {(case, row['sample_commit']) for case, row in members.items()}):
        raise SourceError('persisted review packet did not match its draw')
    if args.page_logs:
        Store(args.page_logs).seal(filename, data)
    receipt = {'dataset': args.dataset, 'week_start': args.week_start.isoformat(), 'seed': args.seed,
               'cases': [{'case_id': case, 'sample_commit': row['sample_commit']} for case, row in members.items()],
               'packet_sha256': digest(data)}
    review = encode(receipt)
    store.seal('review-receipt.json', review)
    if args.review_batches:
        Store(args.review_batches).seal(args.dataset + '.json', review)


def _page_review(labels, dataset, members, reviewer):
    verdicts, included = {}, []
    for label in labels:
        expected = members.get(label.case_id)
        if (label.dataset != dataset or label.author != reviewer or label.identity_source != 'tailscale'
                or expected is None or expected['sample_commit'] != label.sample_commit
                or label.verdict not in ('agree', 'disagree') or label_time(label.at) is None):
            continue
        answer = 'yes' if label.verdict == 'agree' else 'no'
        verdicts[expected['episode_id'], expected['kind']] = answer
        included.append([label.case_id, label.sample_commit, label.verdict])
    return verdicts, sorted(included)


def _report(args, result):
    discovery = result['discovery']
    def percent(value):
        return 'unknown' if value is None else f'{value:.1%}'

    lines = [f'# Instruction analysis: week of {args.week_start.isoformat()} UTC', '',
             'Checked against ' + result['audit_source'] + '.',
             '', '| Kind | Raw positive / linked | Raw unknown | Audited linked rate | Linked 95% interval | All episodes 95% bounds | Checked / drawn |',
             '| --- | ---: | ---: | ---: | ---: | ---: | ---: |']
    for name, row in result['rates'].items():
        interval, all_episodes = row['interval95'], row['all_episodes_interval95']
        bounds = 'unknown' if interval is None else ' to '.join(map(percent, interval))
        all_bounds = 'unknown' if all_episodes is None else ' to '.join(map(percent, all_episodes))
        lines.append(f'| `{name}` | {row["raw_positive"]} / {row["population"]} | {row["raw_unknown"]} | '
                     f'{percent(row["rate"])} | {bounds} | {all_bounds} | {row["checked"]} / {row["drawn"]} |')
    lines += ['', ('Rates weight each classifier outcome by its population share, not by review response count. '
                   'The point estimate assumes checked and unchecked reviews within an outcome have the same rate. '
                   'The interval allows unresolved reviews to be all positive or all negative. '
                   'All-episode bounds also allow either outcome for episodes without linked evidence.'),
              '', '## Discovery', '', (f'{discovery["unlabelled"]} unlabelled and {discovery["random_labelled"]} '
                                       f'randomly drawn labelled corrections. Unavailable free reads: {discovery["unread"]}.')]
    lines.extend(f'- `{name}`: proposed from {len(kind["discovery_episodes"])} distinct episodes.'
                 for name, kind in discovery['provisional'].items())
    lines += ['', '## Codebook', '', f'Locked codebook SHA-256: `{args.codebook_sha256}`.']
    for name, stat in sorted(result['screening_tiers'].items()):
        if stat['tier'] == 'B' and stat.get('interval95'):
            low, high = stat['interval95']
            lines.append(f'- `{name}`: provisional tier B; agreement alpha {stat["alpha"]:.2f} '
                         f'(95% range {low:.2f} to {high:.2f}).')
    lines += ['', '## Routing and trust', '', f'Locked Jev trust table SHA-256: `{args.trust_sha256}`.']
    lines.extend(f'- {route}: {count}' for route, count in sorted(result['routing'].items()))
    lines.extend(f'- `{name}` trusted Jev directions: {", ".join(values) or "none"}'
                 for name, values in sorted(result['trust'].items()))
    for name, reason_counts in result['classifier_failures'].items():
        lines.extend(f'- {name} failure: {reason} ({n} cells)' for reason, n in sorted(reason_counts.items()))
    readers = result['model_audit_coverage']
    if readers:
        lines += ['', 'Model audit coverage by kind (definite first / second; paired; resolved by the third):']
        lines.extend(f'- `{name}`: {r["first_definite"]} / {r["second_definite"]}; {r["paired"]}; {r["third_checked"]}'
                     for name, r in sorted(readers.items()))
    source_coverage = result['source_coverage'].get('source_coverage', {})
    stale = source_coverage.get('stale_transcript_hosts', {})
    if stale:
        lines += ['', f'Coverage is incomplete: {len(stale)} transcript hosts had not reached the window end.']
    if source_coverage.get('raw_legion_postgres') == 'UNKNOWN':
        count = source_coverage['raw_journal_unread_episodes']
        lines += ['', f'Raw Legion PostgreSQL coverage is unknown; {count} episodes had unread raw journals.']
    lines += ['', '## Model use', '']
    usage = result['usage']
    if not usage:
        lines.append('No provider token counts are available.')
    for row in usage:
        count = sum(row['tokens'].get(key, 0) for key in ('input_tokens', 'output_tokens'))
        cost = 'unknown' if row['list_price_usd'] is None else f'${row["list_price_usd"]:.4f}'
        source_link = f' ([list price]({row["price_source"]}))' if row['price_source'] else ''
        lines.append(f'- `{row["model"]}` ({row["mode"]}): {count:,} input and output tokens; '
                     f'estimated cost: {cost}{source_link}.')
    return '\n'.join(lines) + '\n'


def _run(args, root):
    start, end = window(args.week_start, datetime.now(UTC))
    if (not re.fullmatch(r'[a-z0-9][a-z0-9_-]*', args.dataset)
            or not re.fullmatch(r'[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+', args.audit_reviewer)):
        raise ValueError('require an exact reviewer login and a lowercase dataset slug')
    if bool(args.page_logs) != bool(args.review_batches):
        raise ValueError('publish review logs and their receipts together')
    if args.fixture and any(str(loc).startswith('gs://') for loc in (args.output, args.page_logs, args.review_batches,
                                                                      args.page_labels, args.codebook, args.trust)):
        raise ValueError('synthetic fixtures cannot use cloud inputs or outputs')
    if args.fixture and args.dispatch_issue:
        raise ValueError('synthetic fixtures cannot publish to Dispatch')
    store = Store(args.output)
    kinds = _indexed_kinds(read_pinned(args.codebook, args.codebook_sha256))
    questions, directions = trusted_directions(kinds, read_pinned(args.trust, args.trust_sha256))
    scope = {'dataset': args.dataset, 'start': start, 'end': end, 'seed': args.seed, 'reviewer': args.audit_reviewer,
             'codebook': args.codebook_sha256, 'trust': args.trust_sha256, 'synthetic': bool(args.fixture)}
    if args.fixture:
        fixture = json.loads((args.fixture / 'responses.json').read_bytes())
        scope['fixture_responses_sha256'] = digest(encode(fixture))
        fixture_rows = list(read_rows(args.fixture / 'episodes.jsonl'))
        scope['fixture_episodes_sha256'] = digest(encode(fixture_rows))

        def corpus():
            return {'episodes': fixture_rows, 'sources': {'synthetic': True}}

        def jev(state, qs):
            return JEV, fixture['jev'][state['human_message']['text']]

        def batch(stage, jobs):
            return {key: fixture[stage][key] for key in jobs if key in fixture[stage]}

        def merge(purpose, prompt, state):
            return fixture['grouping']

        opus = free = first = second = third = batch
        audit_names = 'two model readers (synthetic)'
    else:
        from weekly_batches import OwnedBatches
        from weekly_dispatch import Dispatch

        dispatch = Dispatch()

        def corpus():
            args.start, args.end = start, end
            directory = root / 'source'
            directory.mkdir()
            episodes, inputs = _prepare_sources(args, directory, dispatch_get=dispatch.get)
            return {'episodes': episodes, 'sources': inputs}

        gateway = Gateway.from_environment(root / 'audit-calls.jsonl')
        merge_gateway = Gateway.from_environment(root / 'merge-calls.jsonl')
        audit_model = os.environ['ANALYSIS_WEEKLY_ANTHROPIC_AUDIT_MODEL']
        provider, separator, adjudicator_model = os.environ['ANALYSIS_ADJUDICATOR_MODEL'].partition('/')
        if not separator or provider not in {'openai', 'anthropic'} or not adjudicator_model.strip():
            raise ValueError('ANALYSIS_ADJUDICATOR_MODEL must name a supported provider/model')
        adjudicator = provider, adjudicator_model
        if len({audit_model, OPUS, SOL, adjudicator[1]}) != 4:
            raise ValueError('use distinct served models for Opus classification and the three audit readers')
        scope['models'] = [JEV, OPUS, audit_model, SOL, '/'.join(adjudicator)]
        source_commit = os.environ['ANALYSIS_SOURCE_COMMIT']
        if not re.fullmatch(r'[a-f0-9]{40}', source_commit):
            raise ValueError('ANALYSIS_SOURCE_COMMIT must be the full packaged Legion commit')
        scope['source_commit'] = source_commit
        token_file = Path(os.environ.get('ANALYSIS_WEEKLY_JEV_TOKEN_FILE', '/var/run/model-gateway/token'))

        def jev_token():
            try:
                token = token_file.read_text().strip()
            except OSError:
                raise SourceError('Jev gateway token unreadable') from None
            if not token:
                raise SourceError('Jev gateway token is empty')
            return token

        jev = typesafe_jev(root / 'jev-calls.jsonl', endpoint=gateway.base + '/v1/systemone', token=jev_token)
        client = OwnedBatches(store, gateway.base, gateway.token)
        opus = BatchReader(store, client, OPUS)
        free = second = BatchReader(store, client, audit_model)
        first = _live_group(store, _from_gateway(gateway.reader('openai', SOL), SOL), 'openai')
        merge = _from_gateway(merge_gateway.reader(*adjudicator), adjudicator[1])
        third = _live_group(store, _from_gateway(gateway.reader(*adjudicator), adjudicator[1]), 'third-reader')
        audit_names = f'two model readers ({SOL}, {audit_model}); disagreement reader: {adjudicator[1]}'
    store.seal('inputs.json', encode(scope))
    loaded = _checkpoint(store, 'corpus.json', corpus)
    episodes = _episodes(loaded['episodes'], start, end)

    def paid_classify(qs, accepted, stage):
        def checkpoint(score_all):
            path = root / 'jev-calls.jsonl'
            path.unlink(missing_ok=True)

            def score_with_usage():
                scores = score_all()
                return {'scores': scores, 'usage': aggregate_trace(path)}

            sealed = _checkpoint(store, f'jev-{stage}.json', score_with_usage)
            store.seal(f'usage/jev-{stage}.json', encode(sealed['usage']))
            return sealed['scores']

        return classify(episodes, qs, accepted, jev, opus, stage, checkpoint=checkpoint)

    frozen = _checkpoint(store, 'frozen-outcomes.json', lambda: paid_classify(questions, directions, 'frozen'))
    no_kind, random_labelled = draw(episodes, frozen, args.seed)
    discovery_episodes = {key: episodes[key] for key in no_kind + random_labelled}

    def discovery_run():
        cache = root / 'group-cache'
        cache.mkdir()
        additions, evidence = discover(discovery_episodes, kinds, free, merge, cache)
        return {'provisional': additions, 'evidence': evidence, 'unlabelled': len(no_kind),
                'random_labelled': len(random_labelled), 'unread': len(evidence['unread_free_labels']),
                'usage': aggregate_trace(root / 'merge-calls.jsonl')}

    discovery = _checkpoint(store, 'discovery.json', discovery_run)
    store.seal('usage/discovery-merge.json', encode(discovery['usage']))
    added = discovery['provisional']
    extra_questions = {name: question(kind) for name, kind in added.items()}
    extra_directions = {name: set() for name in added}
    provisional = _checkpoint(store, 'provisional-outcomes.json',
                              lambda: paid_classify(extra_questions, extra_directions, 'provisional') if added else [])
    rows = frozen + provisional
    sampled, batch, members = _review_draw(episodes, rows, {**kinds, **added}, args.seed, args.dataset, scope)
    store.seal('review-draw.json', encode({'sampled': sampled, 'members': members}))
    _publish_draw(store, args, root, batch, members)
    if args.prepare_review:
        return 0
    signed, accepted = _page_review(read_labels(args.page_labels), args.dataset, members, args.audit_reviewer)
    readers = {}
    if accepted:
        reference = (f'page labels from `{args.audit_reviewer}` ({len(accepted)} accepted cases in '
                     f'{len({episode for episode, _ in signed})} of {len(sampled)} drawn episodes)')
        reviewed = signed
    elif sampled:
        reference = audit_names

        def read_audit():
            results, coverage = model_audit({key: episodes[key] for key in sampled}, {**questions, **extra_questions},
                                            first, second, third)
            return {'outcomes': [[episode, kind, answer] for (episode, kind), answer in sorted(results.items())],
                    'coverage': coverage, 'usage': aggregate_trace(root / 'audit-calls.jsonl')}

        audited = _checkpoint(store, 'model-audit.json', read_audit)
        store.seal('usage/audit-live.json', encode(audited['usage']))
        reviewed = {(episode, kind): answer for episode, kind, answer in audited['outcomes']}
        readers = audited['coverage']
    else:
        reference = 'no reviewer: no linked episode was available for the draw'
        reviewed = {}
    checked = rates(episodes, rows, sampled, reviewed)
    counts = Counter(row['route'] for row in rows)
    trust = {name: sorted(ds) for name, ds in {**directions, **extra_directions}.items()}
    usage = usage_summary(store)
    failures = {name: dict(Counter(row[key] for row in rows if key in row))
                for name, key in (('Jev', 'jev_failure'), ('Opus', 'opus_failure'))}
    result = {'audit_source': reference, 'rates': checked, 'routing': dict(counts), 'trust': trust, 'usage': usage,
              'source_coverage': loaded['sources'], 'discovery': {k: v for k, v in discovery.items() if k != 'evidence'},
              'model_audit_coverage': readers, 'classifier_failures': failures,
              'screening_tiers': {name: {f: k[f] for f in ('tier', 'alpha', 'interval95') if f in k}
                                  for name, k in kinds.items()}}
    revision = ('human-' + digest(encode(accepted))[:16]) if accepted else 'model'
    report = _report(args, result)
    report_name = f'weekly-{revision}.md'
    report_sha = store.seal(report_name, report.encode())
    store.seal(f'weekly-{revision}.json', encode({**result, 'report_sha256': report_sha}))
    if args.dispatch_issue:
        filename = f'{args.dataset}-{revision}.md'
        marker = f'dispatch-{revision}.json'
        _checkpoint(store, marker, lambda: {'artifact_id': dispatch.publish(args.dispatch_issue, filename, report),
                                            'report_sha256': report_sha})
    print(f'{len(episodes)} corrections, {len(sampled)} episodes drawn; {store.location(report_name)}')
    return 0


def run(args):
    os.umask(0o077)
    try:
        with TemporaryDirectory(prefix='instruction-analysis-weekly-') as directory:
            return _run(args, Path(directory))
    except (SourceError, GatewayStop, ValueError, OSError, KeyError, subprocess.SubprocessError) as exc:
        print(f'weekly: {redact_credentials(str(exc))}', file=sys.stderr)
        return 2
