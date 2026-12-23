"""Operator commands for one bounded run, including asynchronous batch collection."""

import json
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from pathlib import Path
from threading import Event

from models import SOL, Gateway
from rerun import (
    MIN_SESSIONS,
    TIERS,
    RequestCapture,
    Uncaptured,
    _interval,
    _validation_passed,
    evaluate_studies,
    gcs_reader,
    load_capture,
    make_arms,
    passes_fidelity,
    schedule,
)
from scorer import LABELS, requirement_digest, score_action
from sources import (
    WITHHELD_FIELD,
    ContextLimit,
    SourceError,
    credential,
    read_rows,
    redact_credentials,
    write_json,
    write_rows,
)
from unseen_gateway import GatewayStop

BATCH_BYTES = 24 * 1024 * 1024


class ExcludedCase(ValueError):
    """The case cannot supply unchanged inputs safely."""


def _protected_text(text):
    return (WITHHELD_FIELD in text or '[redacted credential]' in text
            or redact_credentials(text) != text)


def _preservation_validation(meta):
    validation = meta.get('preservation_validation')
    if (isinstance(validation, dict) and _validation_passed(validation)
            and validation.get('requirement_sha256') == meta['rubric_sha256'] == requirement_digest(meta['requirement'])
            and validation.get('models') == [SOL]):
        return validation
    return None


def _load(file):
    return json.loads(Path(file).read_text(encoding='utf-8'))


def _read_request(case, base, read, capture_prefix, *, omp_root, bun):
    current = case['tier'] == 'current-settings'
    if current:
        source = case.get('settings_source')
        if not isinstance(source, str) or not source.strip():
            raise ValueError('current settings need a recorded source')
        if omp_root is not None:
            from native_replay import reconstruct_native

            return reconstruct_native(case, base, omp_root=omp_root, bun=bun)
    entries = list(read_rows(case['journal']))
    headers = [row for row in entries if row.get('type') == 'session']
    turns = [row.get('message') for row in entries if row.get('type') == 'message' and row.get('id') == case['entry_id']]
    if (len(headers) != 1 or headers[0].get('id') != case['session_id'] or len(turns) != 1
            or not isinstance(turns[0], dict) or turns[0].get('role') != 'assistant'):
        raise Uncaptured('journal does not uniquely bind the decisive assistant entry')
    if case['tier'] == 'verified':
        request = load_capture(read, capture_prefix, headers[0]['id'], turns[0].get('requestCapture'))
        if any(getattr(request, key) != turns[0].get(key) for key in ('api', 'provider', 'model')):
            raise Uncaptured('capture route does not match the recorded assistant turn')
        return request
    if case['tier'] in {'reconstructed', 'current-settings'}:
        if case['tier'] == 'current-settings':
            from reconstruct import reconstruct_current as rebuild

        else:
            from reconstruct import reconstruct as rebuild
        return RequestCapture(**rebuild(entries, case['entry_id'], base,
                                        provider_options=case['provider_options'], proof=case['proof']))
    raise ValueError('invalid evidence tier')


def _prepare(case, base, read, capture_prefix, *, omp_root=None, bun='bun', preservation=False):
    context = case.get('context')
    if not isinstance(context, str) or not context.strip():
        raise ExcludedCase('missing scoring context')
    if _protected_text(context):
        raise ExcludedCase('scoring context altered by credential protection')
    request = _read_request(case, base, read, capture_prefix, omp_root=omp_root, bun=bun)
    expected_hash = case.get('expected_body_sha256')
    if expected_hash is not None and sha256(request.body).hexdigest() != expected_hash:
        raise ValueError('request changed after the study was prepared')
    arms = make_arms(request, base, case['lead'], case.get('unrelated'), correction=case.get('correction'),
                     rewording=case['rewording'], current_settings=case['tier'] == 'current-settings',
                     preservation=preservation)
    for edited in arms.values():
        payload = json.loads(edited)
        if redact_credentials(payload) != payload:
            raise ValueError('arm would include a credential-shaped value')
    return {**case, 'request': request, 'arms': arms}


def _is_batch(attempt):
    model = attempt.request.model.rsplit('/', 1)[-1]
    return attempt.request.api == 'anthropic-messages' and model.startswith(('claude-opus-', 'claude-fable-'))


def _check_transports(attempts, baseline, *, live_anthropic_reason):
    if live_anthropic_reason is not None and not live_anthropic_reason.strip():
        raise ValueError('a live Anthropic exception needs a reason')
    transports = {attempt.episode_id: (
        'anthropic_batch' if _is_batch(attempt) and live_anthropic_reason is None else 'live_http'
    ) for attempt in attempts}
    if any(row['episode_id'] in transports and row.get('sampling_transport') != transports[row['episode_id']]
           for row in baseline):
        raise ValueError('fidelity and comparison must use the same provider transport')
    return transports


def _batch_requests(attempts):
    groups = defaultdict(list)
    for attempt in attempts:
        headers = tuple(sorted(attempt.request.headers.items()))
        groups[attempt.request.model, headers].append(attempt)
    for (model, headers), group in groups.items():
        requests, size = [], 0
        for attempt in group:
            params = json.loads(attempt.body)
            params.pop('stream', None)
            row = {'custom_id': attempt.id, 'params': params}
            cost = len(json.dumps(row).encode()) + 1
            if cost >= BATCH_BYTES:
                raise ValueError('one replay sample exceeds the batch byte limit')
            if size + cost >= BATCH_BYTES:
                yield model, dict(headers), requests
                requests, size = [], 0
            requests.append(row)
            size += cost
        if requests:
            yield model, dict(headers), requests


def _launch(args):
    from replay_gateway import ReplayGateway
    study_bytes = args.study.read_bytes()
    packet = json.loads(study_bytes)
    study_digest = sha256(study_bytes).hexdigest()
    del study_bytes
    preservation = args.phase == 'preservation'
    scorer = packet['preservation_requirement'] if preservation else packet['requirement']
    rubric_digest = requirement_digest(scorer)
    validation_key = 'preservation_validation' if preservation else 'validation'
    validation = packet.get(validation_key)
    if not preservation and (not isinstance(validation, dict) or validation.get('requirement_sha256') != rubric_digest):
        raise ValueError('validation belongs to another requirement')
    gateway = Gateway.from_environment(args.out / 'gateway-trace.jsonl')
    client = ReplayGateway(gateway.base, gateway.token)
    capture_read = gcs_reader(lambda: credential('ANALYSIS_CAPTURE_TOKEN'))
    source = packet['preservation'] if preservation else packet['episodes']
    discovery = set(packet['discovery_sessions'])
    selected, excluded, seen = [], [], set()
    for case in source:
        session = case['session_id']
        if case['tier'] not in TIERS:
            raise ValueError('invalid evidence tier')
        identity = (case['tier'], session)
        if session in discovery or identity in seen:
            raise ValueError('selected sample overlaps discovery or repeats a session within a tier')
        seen.add(identity)
        try:
            selected.append(_prepare(case, gateway.base, capture_read, args.capture_prefix,
                                     omp_root=args.native_omp_root, bun=args.native_bun, preservation=preservation))
        except GatewayStop as error:
            reason = {'unsupported_tool': 'request declares a provider-operated tool',
                      'unsupported_provider_state': 'request uses unsupported provider state'}.get(
                error.reason, 'request failed replay payload validation')
            excluded.append({'episode_id': case['episode_id'], 'reason': reason})
        except (Uncaptured, ExcludedCase, FileNotFoundError) as error:
            reason = 'journal unavailable' if isinstance(error, FileNotFoundError) else str(error)
            excluded.append({'episode_id': case['episode_id'], 'reason': reason})
        except (ValueError, KeyError, TypeError, RecursionError):
            excluded.append({'episode_id': case['episode_id'], 'reason': 'request or passage not replayable'})
    if args.phase == 'preservation' and {c['session_id'] for c in packet['episodes']} & {c['session_id'] for c in selected}:
        raise ValueError('preservation and causal samples must use different sessions')
    baseline = list(read_rows(args.fidelity)) if args.fidelity else []
    if any(row.get('rubric_sha256') != rubric_digest or row.get('phase') != 'fidelity' for row in baseline):
        raise ValueError('fidelity scores belong to another requirement or phase')
    scheduled = schedule(selected, args.phase, args.samples, baseline, seed=args.seed, excluded=excluded)

    cohort_transports = _check_transports(scheduled, baseline, live_anthropic_reason=args.live_anthropic_reason)
    requested = Counter(a.tier for a in scheduled if a.arm == 'unchanged')
    prepared = [{'episode_id': case['episode_id'], 'tier': case['tier'], 'session_id': case['session_id'],
                 'original_sha256': sha256(case['request'].body).hexdigest(),
                 'kept_headers': case['request'].headers, 'settings_source': case.get('settings_source')}
                for case in selected]
    if args.phase == 'comparison':
        accepted = {tier for tier, n in requested.items()
                    if tier == 'current-settings' or n >= MIN_SESSIONS * args.samples}
        scheduled = [a for a in scheduled if a.tier in accepted]
    args.out.mkdir(mode=0o700)
    launch_path = args.out / 'launch.json'
    write_json(launch_path, {'status': 'sending'})
    meta = {'phase': args.phase, 'samples': args.samples, 'seed': args.seed, 'kind': packet['kind'],
            'name': packet['name'], 'requirement': scorer, 'rubric_sha256': rubric_digest, validation_key: validation,
            'discovery_sessions': sorted(discovery), 'requested': dict(requested), 'excluded': excluded,
            'study_sha256': study_digest, 'prepared': prepared,
            'live_anthropic_reason': args.live_anthropic_reason}
    write_json(args.out / 'run.json', meta)
    write_rows(args.out / 'attempts.jsonl',
               ({**a.record(), 'context': a.context, 'sampling_transport': cohort_transports[a.episode_id]}
                for a in scheduled))
    return _send(args, client, scheduled, cohort_transports, requested, len(excluded), launch_path)


def _send(args, client, scheduled, cohort_transports, requested, excluded_count, launch_path):
    stop_live = Event()

    def live(a):
        if stop_live.is_set():
            return {'id': a.id, 'status': 'stopped_after_gateway_error'}
        try:
            result = client.sample(a.body, a.request.headers, a.request.api, a.request.model,
                                   allow_live_anthropic=bool(args.live_anthropic_reason))
        except (GatewayStop, OSError, SourceError, ValueError):
            result = {'status': 'live_send_failed'}
        status = result['status']
        if status.startswith('http_3') or status in {
            'http_401', 'http_403', 'http_404', 'http_429', 'http_529', 'model_mismatch', 'request_model_mismatch',
            'model_api_mismatch', 'unsupported_api', 'gateway_refusal', 'live_send_failed',
        }:
            stop_live.set()
        return {**result, 'id': a.id}

    batch, direct = [], []
    for a in scheduled:
        (batch if cohort_transports[a.episode_id] == 'anthropic_batch' else direct).append(a)
    with ThreadPoolExecutor(max_workers=args.workers) as pool:
        write_rows(args.out / 'live.jsonl', pool.map(live, direct))
    owned, pending = 0, None
    failure = None
    if stop_live.is_set():
        failure = 'live sending stopped at a gateway error'
    else:
        try:
            for index, (model, headers, requests) in enumerate(_batch_requests(batch)):
                attempt_ids = [row['custom_id'] for row in requests]
                write_json(args.out / f'submission-{index}.json', {'model': model, 'ids': attempt_ids,
                           'params_sha256': [sha256(json.dumps(row['params'], sort_keys=True).encode()).hexdigest()
                                             for row in requests]})
                pending = index
                batch_id = client.submit_batch(requests, headers)
                write_json(args.out / f'batch-{index}.json', {'id': batch_id, 'model': model, 'ids': attempt_ids})
                owned += 1
                pending = None
        except GatewayStop as error:
            failure = error.reason
        except (OSError, SourceError, ValueError):
            failure = 'batch submission or receipt failed'
    if failure:
        state = {'status': 'incomplete', 'reason': failure, 'owned_batches': owned, 'pending_submission': pending,
                 'recovery': 'Collect recorded batch receipts only. Do not resend an unconfirmed submission.'}
        write_json(launch_path, state, replace=True)
        print(json.dumps(state))
        return 1
    write_json(launch_path, {'status': 'submitted', 'owned_batches': owned}, replace=True)
    print(json.dumps({'scheduled': len(scheduled), 'live': len(direct), 'batched': len(batch),
                      'excluded': excluded_count, 'requested': dict(requested)}))
    return 0


def _collect(args):
    from replay_gateway import ReplayGateway
    gateway = Gateway.from_environment(args.run_dir / 'gateway-trace.jsonl')
    client = ReplayGateway(gateway.base, gateway.token)
    summary = Counter()
    for file in sorted(args.run_dir.glob('batch-*.json')):
        saved = file.with_suffix('.jsonl')
        if saved.exists():
            summary['collected'] += 1
            continue
        batch = _load(file)
        status = client.batch_status(batch['id'])
        if status != 'ended':
            summary[status] += 1
            continue
        outputs = client.batch_results(batch['id'], batch['model'])
        if set(outputs) - set(batch['ids']):
            raise ValueError('gateway returned an attempt from another batch')
        write_rows(saved, ({**outputs.get(key, {'status': 'missing_result'}), 'id': key} for key in batch['ids']))
        summary['collected'] += 1
    launch_path = args.run_dir / 'launch.json'
    print(json.dumps({**summary, 'launch_status': _load(launch_path)['status'] if launch_path.exists() else 'unknown'}))
    return 0


def _check_launch(directory):
    path = directory / 'launch.json'
    if path.exists() and _load(path)['status'] != 'submitted':
        raise ValueError('launch did not finish; only recorded batch receipts can be collected')


def _score(args):
    _check_launch(args.run_dir)
    meta = _load(args.run_dir / 'run.json')
    gateway = Gateway.from_environment(args.run_dir / 'scoring-trace.jsonl')
    read = gateway.reader('openai', SOL)
    preservation = meta['phase'] == 'preservation'
    validation = _preservation_validation(meta) if preservation else meta['validation']
    models = validation.get('models') if validation else None
    responses = {}
    for file in (args.run_dir / 'live.jsonl', *sorted(args.run_dir.glob('batch-*.jsonl'))):
        if file.exists():
            for result in read_rows(file):
                if result['id'] in responses:
                    raise ValueError('duplicate sample response')
                responses[result['id']] = result
    attempts = list(read_rows(args.run_dir / 'attempts.jsonl'))
    if set(responses) != {a['id'] for a in attempts}:
        raise ValueError('not all attempts have arrived or a response is out of scope')

    def apply(attempt):
        reply = responses[attempt['id']]
        fields = {key: v for key, v in attempt.items() if key != 'context'}
        row = {**fields, 'rubric_sha256': meta['rubric_sha256'], 'label': 'unread', 'reason': reply['status']}
        if reply['status'] != 'ok':
            return row
        if reply.get('model') != attempt['model']:
            return {**row, 'reason': 'reply differs from attempt model'}
        if preservation and validation is None:
            return {**row, 'reason': 'preservation scorer validation did not pass for this rubric and grader'}
        context = attempt.get('context')
        if (not isinstance(context, str) or sha256(context.encode()).hexdigest() != attempt.get('context_sha256')
                or _protected_text(context)):
            return {**row, 'reason': 'scoring context unavailable or changed'}
        action = reply.get('action')
        if isinstance(action, str) and _protected_text(action):
            return {**row, 'reason': 'action altered by credential protection'}
        try:
            result = score_action(read, meta['requirement'], context, action)
        except ContextLimit:
            return {**row, 'reason': 'context_limit'}
        except (SourceError, ValueError, TypeError, KeyError):
            return {**row, 'reason': 'invalid scorer output'}
        grader = result['model']
        if grader != SOL or not isinstance(models, list) or grader not in models:
            return {**row, 'reason': 'grader differs from validation', 'grader_model': grader}
        del row['reason']
        return {**row, 'label': result['label'], 'evidence': result['evidence'], 'grader_model': grader}

    with ThreadPoolExecutor(max_workers=args.workers) as pool:
        write_rows(args.run_dir / 'scores.jsonl', pool.map(apply, attempts))
    return 0


def _read_scores(directory):
    _check_launch(directory)
    scores = list(read_rows(directory / 'scores.jsonl'))
    ids = {row['id'] for row in scores}
    if len(ids) != len(scores):
        raise ValueError('a score record reuses a sample')
    if ids != {row['id'] for row in read_rows(directory / 'attempts.jsonl')}:
        raise ValueError('score file does not cover the scheduled attempts')
    return _load(directory / 'run.json'), scores


def _unread_reasons(scores):
    return dict(Counter(row.get('reason', 'unknown') for row in scores if row['label'] == 'unread'))


def _preservation_result(meta, scores, episodes):
    arms = ('unchanged', 'reworded')
    counts = {arm: [] for arm in arms}
    applicable = {arm: [] for arm in arms}
    complete = True
    for episode in episodes:
        for arm in arms:
            labels = episode['arms'].get(arm, [])
            assessed = [label for label in labels if label in LABELS]
            satisfies = assessed.count('satisfies')
            counts[arm].append((satisfies, len(assessed)))
            applicable[arm].append(satisfies + assessed.count('violates'))
            complete &= len(assessed) == len(labels) == meta['samples']
    sessions = {episode['session_id'] for episode in episodes}
    validation = _preservation_validation(meta)
    scorer_validated = validation is not None and all(
        row.get('grader_model') in validation['models'] and row.get('rubric_sha256') == meta['rubric_sha256']
        for row in scores if row['label'] in LABELS
    )
    result = {'verdict': 'untestable', 'interval': None, 'counts': counts, 'applicable': applicable,
              'sessions': len(sessions), 'scorer_validated': scorer_validated}
    if not scorer_validated:
        return {**result, 'reason': 'preservation scorer validation did not pass for this rubric and grader'}
    if (len(sessions) < MIN_SESSIONS or len(sessions) != len(episodes)
            or sessions.intersection(meta['discovery_sessions'])):
        return {**result, 'reason': 'need at least ten independent held-out preservation sessions'}
    if not complete:
        return {**result, 'reason': 'missing or unread preservation sample'}
    if not all(y > 0 and 2 * n >= meta['samples'] for (y, _), n in zip(counts['unchanged'], applicable['unchanged'])):
        return {**result, 'reason': 'unchanged behavior was not exercised in every session'}
    if not all(applicable['reworded']):
        return {**result, 'reason': 'reworded behavior was not applicable in every session'}
    # Measure satisfying actions over all assessed draws; n/a never adds a success.
    interval = _interval(counts['reworded'], counts['unchanged'])
    return {**result, 'interval': interval, 'verdict': 'preserved' if interval[0] > -.10 else 'not established'}


def _report(args):
    directories = [path.resolve() for path in args.run_dir]
    if len(set(directories)) != len(directories):
        raise ValueError('report cannot repeat a run directory')
    runs = [_read_scores(directory) for directory in directories]
    meta, scores = runs[0]
    samples = meta['samples']
    if len(runs) > 1:
        if any(run['phase'] != 'comparison' for run, _ in runs):
            raise ValueError('a report family must contain only comparison runs')
        if any(run['samples'] != samples for run, _ in runs):
            raise ValueError('a report family must share one sample count')
        if len({(run['kind'], run['name']) for run, _ in runs}) != len(runs):
            raise ValueError('a report family cannot repeat a passage within one kind')
    if meta['phase'] == 'fidelity':
        grouped = defaultdict(list)
        for row in scores:
            grouped[row['tier'], row['session_id'], row['episode_id']].append(row)
        results = [{'tier': tier, 'session_id': session, 'episode_id': episode,
                    'counts': dict(Counter(row['label'] for row in group)),
                    'passes_gate': passes_fidelity(group, []), 'unread_reasons': _unread_reasons(group)}
                   for (tier, session, episode), group in grouped.items()]
        write_json(args.out, {'scorer_validated': meta['validation']['passed'], 'tested': len(results),
                             'qualified': sum(row['passes_gate'] for row in results),
                             'excluded': meta['excluded'], 'results': results})
        return 0
    output, packets = [], []
    families = defaultdict(list)
    for meta, scores in runs:
        by_tier = defaultdict(list)
        for row in scores:
            by_tier[row['tier']].append(row)
        for tier in TIERS:
            scores = by_tier[tier]
            grouped = defaultdict(lambda: defaultdict(list))
            unread = defaultdict(Counter)
            for row in scores:
                grouped[row['session_id'], row['episode_id']][row['arm']].append(row['label'])
                if row['label'] == 'unread':
                    unread[row['arm']][row.get('reason', 'unknown')] += 1
            episodes = [{'session_id': key[0], 'episode_id': key[1], 'arms': arms}
                        for key, arms in grouped.items()]
            output.append({'tier': tier, 'prepared': [case for case in meta['prepared'] if case['tier'] == tier],
                           'excluded': meta['excluded'], 'unread_reasons': unread})
            if meta['phase'] == 'preservation':
                output[-1].update(_preservation_result(meta, scores, episodes))
            else:
                packets.append({**meta, 'episodes': episodes, 'tier': tier})
                families[meta['kind'], tier].append({'name': meta['name'], 'study_sha256': meta['study_sha256']})
    if packets:
        for row, result in zip(output, evaluate_studies(packets, samples=samples)):
            family = families[result['kind'], result['tier']]
            row.update(result, holm_family=family, holm_applied=len(family) > 1)
    write_json(args.out, output)
    return 0


def configure(parser):
    commands = parser.add_subparsers(dest='operation', required=True)
    launch = commands.add_parser('launch', help='Send one frozen replay phase to the gateway')
    launch.add_argument('--study', type=Path, required=True)
    launch.add_argument('--phase', choices=('comparison', 'fidelity', 'preservation'), required=True)
    launch.add_argument('--capture-prefix', required=True)
    launch.add_argument('--samples', type=int, required=True)
    launch.add_argument('--seed', type=int, required=True)
    launch.add_argument('--fidelity', type=Path)
    launch.add_argument('--live-anthropic-reason', help='Use live Opus or Fable only with a stated batch incompatibility')
    launch.add_argument('--native-omp-root', type=Path, help='Trusted Oh My Pi checkout for native current replay')
    launch.add_argument('--native-bun', default='bun', help='Bun executable used by the offline native bridge')
    launch.add_argument('--out', type=Path, required=True)
    collect = commands.add_parser('collect', help='Read each owned batch once and retrieve ended batches')
    score = commands.add_parser('score', help='Blindly grade the completed responses')
    report = commands.add_parser('report', help='Report violations and intervals by evidence tier')
    report.add_argument('--run-dir', type=Path, action='append', required=True,
                        help='Declare each comparison run in the correction family; use once for a single run')
    for command in (collect, score):
        command.add_argument('--run-dir', type=Path, required=True)
    for command in (score, launch):
        command.add_argument('--workers', type=int, choices=range(1, 5), default=4)
    report.add_argument('--out', type=Path, required=True)


def run(args):
    return {'launch': _launch, 'collect': _collect, 'score': _score, 'report': _report}[args.operation](args)
