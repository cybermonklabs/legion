"""The Anthropic Message Batches SDK, scoped to one gateway operation."""

from contextlib import contextmanager
import json
import logging
import os

from unseen_gateway import GatewayStop, _BEARER, _checked, _error_code, _gateway_signal, _url


def require_sdk():
    """Load the optional batch dependencies without opening a connection."""
    try:
        import anthropic
        import httpx2
    except ImportError:
        pass
    else:
        return anthropic, httpx2
    raise GatewayStop('batch_sdk_unavailable')


def dump_batch_payload(reply) -> dict:
    """Serialize an SDK model without reporting invalid fields' raw values."""
    try:
        return reply.model_dump(mode='json', exclude_unset=True, warnings='error')
    except (AttributeError, TypeError, ValueError):
        pass
    raise GatewayStop('invalid_response')


def _spend_tags_alone(headers: str) -> bool:
    """Whether ANTHROPIC_CUSTOM_HEADERS holds the line x-litellm-tags alone.

    That line names the spend tags of the call, which the gateway writes into its spend row, and it
    holds no credential. The tool shells of a Claude Code launch on Legion's model_key_command route
    inherit it, so a batch may run there. The SDK sends each line that has a colon as a header named
    by the text before the colon, so any other line would add a header that the batch request does
    not choose.
    """
    lines = [line for line in headers.split('\n') if line.strip()]
    return (len(lines) == 1 and ':' in lines[0]
            and lines[0].split(':', 1)[0].strip().lower() == 'x-litellm-tags')


@contextmanager
def open_batches(base_url, token, routes, scope):
    """Yield the SDK's batch methods. Each allowed (method, API path) may send once.

    Consume results inside this context. Allow both exact GET paths for results:
    the SDK first retrieves the batch, then follows its results URL.
    """
    _checked(token, _BEARER, 'invalid_credential')
    _url(base_url)


    headers = os.environ.get('ANTHROPIC_CUSTOM_HEADERS')
    if (headers and not _spend_tags_alone(headers) or os.environ.get('ANTHROPIC_LOG') == 'debug'
            or logging.getLogger('anthropic._base_client').isEnabledFor(logging.DEBUG)):
        raise GatewayStop('invalid_batch_sdk_environment')

    anthropic, httpx2 = require_sdk()
    try:
        base = httpx2.URL(base_url)
    except httpx2.InvalidURL:
        base = None
    if base is None or base.raw_path != b'/':
        raise GatewayStop('invalid_gateway_url')

    origin = (base.raw_scheme, base.raw_host, base.port)
    pending = {(method, path.encode('ascii')) for method, path in routes}
    results_routes = {route for route in pending if route[1].endswith(b'/results')}

    class ScopeEscape(anthropic.AnthropicError):
        pass

    def guard_url(request, call_next):

        url = request.options.url
        if ('?' in url or '#' in url or url.startswith('//')
                or not url.startswith(('/', 'http://', 'https://'))):
            raise ScopeEscape()
        return call_next(request)

    def guard_request(request):
        url = request.url
        route = (request.method, url.raw_path)
        if ((url.raw_scheme, url.raw_host, url.port) != origin or url.userinfo
                or url.fragment or route not in pending):
            raise ScopeEscape()
        pending.remove(route)

    def observe_response(response):
        scope['http_status'] = response.status_code

    code = None
    try:
        with httpx2.Client(
            follow_redirects=False, trust_env=False, timeout=180,
            event_hooks={'request': [guard_request], 'response': [observe_response]},
        ) as transport:
            sdk = anthropic.Anthropic(
                base_url=base, auth_token=token, max_retries=0, http_client=transport,
                timeout=180, open_telemetry=False, middleware=[guard_url],
                default_headers={'Anthropic-Version': '2023-06-01'},
                _strict_response_validation=True,
            )
            yield sdk.messages.batches
    except ScopeEscape:
        reason = 'invalid_batch_results_url'
    except anthropic.APIStatusError as exc:
        status = scope['http_status'] = exc.status_code
        reason = f'http_{status}'
        if 400 <= status < 600 and isinstance(exc.body, dict):
            code = _error_code(exc.body)
            if code and token in code:
                code = None
            if status in (400, 403, 413, 422):
                reason = _gateway_signal(exc.body) or reason
    except (anthropic.APIConnectionError, httpx2.RequestError, httpx2.StreamError):
        reason = 'transport_error'
    except (json.JSONDecodeError, UnicodeError, RecursionError):
        reason = 'invalid_json'
    except (httpx2.InvalidURL, KeyError, ValueError):

        reason = ('invalid_batch_results_url' if pending and pending <= results_routes
                  else 'invalid_response')
    except (anthropic.AnthropicError, TypeError, AttributeError):
        reason = 'invalid_response'
    else:
        return


    try:
        raise GatewayStop(reason, http_status=scope.get('http_status'), error_code=code) from None
    except GatewayStop as stop:
        stop.__context__ = None
        raise
