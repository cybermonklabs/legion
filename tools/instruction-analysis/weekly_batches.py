"""Submit and collect weekly Message Batches using private append-only receipts."""

import json
from contextlib import contextmanager
from hashlib import sha256
from time import monotonic, sleep

from unseen_batch_sdk import open_batches
from unseen_gateway import (
    _BATCH_ID,
    _BATCHES,
    _CUSTOM_ID,
    GatewayStop,
    _batch_payload,
    _checked,
    _json_object,
    _processing_status,
    _without_reflected_credential,
)

_MAX_REQUESTS = 500
_MAX_BODY_BYTES = 16 * 1024 * 1024
_BODY_OVERHEAD = len(b'{"requests": []}')
_RUN_SECONDS = 24 * 60 * 60
_POLL_SECONDS = 30
_HTTP_SECONDS = 180
_DEFINITE_REJECTIONS = {400, 401, 403, 404, 413, 422}


def _json_bytes(value, reason):
    try:
        return json.dumps(value, sort_keys=True, ensure_ascii=True, allow_nan=False).encode('ascii')
    except (TypeError, ValueError, RecursionError):
        pass
    raise GatewayStop(reason)


def _chunks(requests):
    """Validate all requests before submitting and hash each ordered group."""
    groups = []
    seen = set()
    group, size, digest = {}, _BODY_OVERHEAD, sha256()
    for request in requests:
        if (not isinstance(request, dict) or request.keys() != {'custom_id', 'params'}
                or not isinstance(request['params'], dict)):
            raise GatewayStop('invalid_request')
        ident = _checked(request['custom_id'], _CUSTOM_ID, 'invalid_custom_id')
        if ident in seen:
            raise GatewayStop('duplicate_custom_id')
        seen.add(ident)
        encoded = _json_bytes(request, 'invalid_request')
        if _BODY_OVERHEAD + len(encoded) > _MAX_BODY_BYTES:
            raise GatewayStop('batch_request_too_large')
        added = len(encoded) + (2 if group else 0)
        if len(group) == _MAX_REQUESTS or size + added > _MAX_BODY_BYTES:
            groups.append((digest.hexdigest(), group))
            group, size, digest = {}, _BODY_OVERHEAD, sha256()
            added = len(encoded)
        # No literal newline occurs in an encoded JSON value.
        digest.update(encoded)
        digest.update(b'\n')
        group[ident] = encoded
        size += added
    if group:
        groups.append((digest.hexdigest(), group))
    return groups


def _remaining(deadline):
    remaining = deadline - monotonic()
    if remaining <= 0:
        raise GatewayStop('batch_deadline')
    return remaining


def _timeout(deadline):
    return min(_HTTP_SECONDS, _remaining(deadline))


def _check_member(result):
    if not isinstance(result, dict):
        raise GatewayStop('invalid_response')
    kind = result.get('type')
    if kind == 'succeeded':
        message = result.get('message')
        valid = (isinstance(message, dict) and message.get('type') == 'message'
                 and message.get('role') == 'assistant' and isinstance(message.get('model'), str)
                 and isinstance(message.get('content'), list) and 'error' not in result)
    elif kind == 'errored':
        error = result.get('error')
        if isinstance(error, dict) and error.get('type') == 'error':
            error = error.get('error')
        valid = (isinstance(error, dict) and isinstance(error.get('type'), str)
                 and isinstance(error.get('message'), str) and 'message' not in result)
    else:
        valid = kind in ('canceled', 'expired') and 'message' not in result and 'error' not in result
    if not valid:
        raise GatewayStop('invalid_response')


class OwnedBatches:
    """Store one claim, accepted ID, and checked result per stage and request digest.

    A claim without an accepted ID blocks resubmission. The caller may rerun a
    timed-out collection with the same store and input. Use a token supplier for
    credentials that expire while the provider works.
    """

    def __init__(self, store, base_url, token):
        self._store = store
        self._base_url = base_url
        self._token = token

    def run(self, stage: str, requests: list[dict]) -> dict[str, dict]:
        """Collect each group serially; return the provider's member result by custom ID."""
        if not isinstance(stage, str) or not stage:
            raise GatewayStop('invalid_batch_stage')
        deadline = monotonic() + _RUN_SECONDS
        stage_digest = sha256(_json_bytes(stage, 'invalid_batch_stage')).hexdigest()
        outputs = {}
        for digest, group in _chunks(requests):
            name = f'weekly-batches/{stage_digest}/{digest}'
            attempt = 0
            while self._read(name + '/rejected.json') is not None:
                attempt += 1
                name = f'weekly-batches/{stage_digest}/{digest}/attempt-{attempt}'
            results = self._run_group(name, group, deadline)
            for ident in group:
                outputs[ident] = results[ident]
        return outputs

    def _read(self, name):
        try:
            return self._store.read(name)
        except Exception:  # noqa: BLE001
            raise GatewayStop('batch_store_read_failed') from None

    def _create(self, name, data):
        try:
            return self._store.create(name, data)
        except Exception:  # noqa: BLE001
            raise GatewayStop('batch_store_write_failed') from None

    def _credential(self):
        try:
            return self._token() if callable(self._token) else self._token
        except Exception:  # noqa: BLE001
            raise GatewayStop('invalid_credential') from None

    @contextmanager
    def _batches(self, *routes):
        token = self._credential()
        with _without_reflected_credential(token), open_batches(self._base_url, token, routes, {}) as batches:
            yield batches

    def _accepted_id(self, name):
        data = self._read(name + '/accepted.json')
        if data is None:
            return None
        receipt = _json_object(data, wrong_type='invalid_batch_receipt')
        if receipt.keys() != {'batch_id'}:
            raise GatewayStop('invalid_batch_receipt')
        return _checked(receipt['batch_id'], _BATCH_ID, 'invalid_batch_id')

    def _submit(self, name, group, deadline):
        _remaining(deadline)
        requests = [_json_object(encoded) for encoded in group.values()]
        claimed = False
        batch_id = None
        try:
            with self._batches(('POST', _BATCHES)) as batches:
                _remaining(deadline)
                # Only the first writer may send a create; a failed submit leaves the claim in place.
                claimed = self._create(name + '/submitting', b'submitting\n')
                if not claimed:
                    return None
                reply = _batch_payload(batches.create(requests=requests, timeout=_timeout(deadline)))
                batch_id = _checked(reply.get('id'), _BATCH_ID, 'invalid_batch_id')
                receipt = _json_bytes({'batch_id': batch_id}, 'invalid_batch_receipt')
                if not self._create(name + '/accepted.json', receipt) and self._accepted_id(name) != batch_id:
                    raise GatewayStop('batch_receipt_conflict')
                return batch_id
        except GatewayStop as stop:
            if not claimed or batch_id is not None:
                raise
            if stop.http_status in _DEFINITE_REJECTIONS:
                # A definitive HTTP refusal did not create a provider job.
                # Close this claim without deleting it. Only a later run may
                # acquire a new claim; ambiguous failures remain fenced.
                self._create(name + '/rejected.json', _json_bytes(
                    {'http_status': stop.http_status}, 'invalid_batch_receipt'))
                raise
            raise GatewayStop('batch_submission_uncertain', http_status=stop.http_status) from None

    def _run_group(self, name, group, deadline):
        batch_id = self._accepted_id(name)
        if batch_id is None:
            if self._read(name + '/submitting') is None:
                batch_id = self._submit(name, group, deadline)
            if batch_id is None:
                batch_id = self._accepted_id(name)
            if batch_id is None:
                raise GatewayStop('batch_submission_uncertain')

        result_name = name + '/results.json'
        saved = self._read(result_name)
        if saved is not None:
            results = _json_object(saved)
            if results.keys() != group.keys():
                raise GatewayStop('batch_result_ids_mismatch')
            for result in results.values():
                _check_member(result)
            return results

        results = self._collect(batch_id, group, deadline)
        encoded = _json_bytes(results, 'invalid_response')
        if not self._create(result_name, encoded) and self._read(result_name) != encoded:
            raise GatewayStop('batch_results_conflict')
        return results

    def _collect(self, batch_id, group, deadline):
        path = f'{_BATCHES}/{batch_id}'
        while True:
            _remaining(deadline)
            with self._batches(('GET', path)) as batches:
                reply = _batch_payload(batches.retrieve(batch_id, timeout=_timeout(deadline)))
            if reply.get('id') != batch_id:
                raise GatewayStop('invalid_batch_id')
            if reply.get('processing_status') in ('canceled', 'expired'):
                return {ident: {'type': reply['processing_status']} for ident in group}
            if _processing_status(reply) == 'ended':
                break
            sleep(min(_POLL_SECONDS, _remaining(deadline)))

        results = {}
        _remaining(deadline)
        with self._batches(('GET', path), ('GET', path + '/results')) as batches:
            for item in batches.results(batch_id, timeout=_timeout(deadline)):
                _remaining(deadline)
                row = _batch_payload(item)
                ident = row.get('custom_id')
                if not isinstance(ident, str) or ident not in group or ident in results:
                    raise GatewayStop('batch_result_ids_mismatch')
                member = row.get('result')
                _check_member(member)
                results[ident] = member
        if results.keys() != group.keys():
            raise GatewayStop('batch_result_ids_mismatch')
        return results
