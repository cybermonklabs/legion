"""Pack canonical session rows into byte-bounded, consecutive review windows."""

from bisect import bisect_right
from itertools import accumulate
import json


_REDACTION = '[redacted credential]'


def _json_bytes(value):
    return len(json.dumps(value, ensure_ascii=False, separators=(',', ':')).encode('utf-8'))


def _fragment_cut(text, start, stop, room, *, suffix=False):
    # Each code point needs at least one byte. Measure only candidate substrings,
    # counting JSON escapes as well as the bytes of the unescaped text.
    widths = range(1, min(room, stop - start) + 1)
    if suffix:
        cut = stop - bisect_right(widths, room, key=lambda n: _json_bytes(text[stop - n:stop]) - 2)
    else:
        cut = start + bisect_right(widths, room, key=lambda n: _json_bytes(text[start:start + n]) - 2)
    # Only a marker that straddles the proposed cut can match in this range.
    marker = text.find(_REDACTION, max(start, cut - len(_REDACTION) + 1),
                       min(stop, cut + len(_REDACTION) - 1))
    if marker != -1:
        return marker + len(_REDACTION) if suffix else marker
    return cut


def _split_row(row, limit, head_limits, tail_limits):
    text = row['text']
    fragment = {**row, 'text': '', 'fragment': 1}
    base = _json_bytes(fragment) - 1  # All metadata except the fragment number's digits.
    # Reserving room for neighbors can add fragments. Do it only if even the
    # largest possible fragment number still leaves room for any indivisible text.
    if limit - base - len(str(len(text))) < len(_REDACTION):
        head_limits, tail_limits = (), ()
    start, number = 0, 1
    while start < len(text):
        overhead = base + len(str(number))
        end = start
        if number == 1:
            for head in sorted(head_limits):
                end = _fragment_cut(text, start, len(text), head - overhead)
                if end > start:
                    break
        if end == start:
            end = _fragment_cut(text, start, len(text), limit - overhead)
        if end == start:
            raise ValueError(f'line {row["line"]} cannot fit a complete text fragment in the packet limit')
        size = overhead + _json_bytes(text[start:end]) - 2
        if end == len(text):
            for tail in sorted(tail_limits):
                if size <= tail:
                    break
                next_overhead = base + len(str(number + 1))
                cut = _fragment_cut(text, start, end, tail - next_overhead, suffix=True)
                if cut < end:
                    # The remainder now fits with the neighbor as the next fragment.
                    end = cut
                    size = overhead + _json_bytes(text[start:end]) - 2
                    break
        yield {**fragment, 'text': text[start:end], 'fragment': number}, size
        start, number = end, number + 1
    if number == 1:
        raise ValueError(f'line {row["line"]} has metadata larger than the packet limit')


def _scopes(rows):
    """Yield inclusive row intervals to keep together, not findings of causation."""
    calls, pending = {}, []
    for i, row in enumerate(rows):
        role, call_id = row['role'], row.get('tool_call_id')
        if role == 'call' and call_id:
            calls[call_id] = i
        elif role == 'tool':
            call = calls.get(call_id)
            if call is None and i and rows[i - 1]['role'] == 'call':
                if not (call_id and rows[i - 1].get('tool_call_id')):
                    call = i - 1
            if call is not None:
                yield call, i
            pending.append((call, i))
        elif role == 'assistant' and row['text'] and not row['text'].isspace():
            for call, result in pending:
                yield result, i
                if call is not None:
                    yield call, i
            pending.clear()


def _edge_limits(scopes, sizes, prefix, limit):
    """Leave space for one split endpoint next to the complete rest of a scope."""
    heads, tails = {}, {}
    for first, last in scopes:
        if sizes[last] > limit and (head := limit - (prefix[last] - prefix[first])) > 0:
            heads.setdefault(last, set()).add(head)
        if sizes[first] > limit and (tail := limit - (prefix[last + 1] - prefix[first + 1])) > 0:
            tails.setdefault(first, set()).add(tail)
    return heads, tails


def pack_windows(rows: list[dict], *, max_bytes: int) -> list[list[dict]]:
    """Return consecutive slices of canonical rows, or [] for no rows.

    The limit counts compact JSON with unescaped Unicode encoded as UTF-8,
    including the list brackets, commas, and every field. Oversized rows are
    replaced by 1-based text fragments with the same line and metadata. A
    fragment's metadata, each code point, and the redaction marker are indivisible:
    raise ValueError rather than drop text if one cannot fit in an empty packet.

    Adjacent windows overlap when the last emitted item and the next unseen item
    fit together. A call, result and the next assistant text can share a window
    only if their entire span, including intervening rows, fits. Otherwise keep
    feasible call/result and result/assistant spans, or the facing fragments of
    split endpoints where they fit. A quote crossing fragments is not a quote
    from any single fragment.
    """
    if max_bytes < 2:
        raise ValueError('the packet limit must fit the JSON list brackets')
    if not rows:
        return []

    # Prefix lengths include one comma per row. Subtract the final comma and
    # add both list brackets: a nonempty slice takes 1 + prefix[end] - prefix[start].
    capacity = max_bytes - 1
    row_limit = max_bytes - 2
    # A text with more code points than the byte limit is already too large.
    # Avoid serializing it whole just to find out by how much.
    sizes = [_json_bytes(row) if len(row['text']) <= row_limit else max_bytes for row in rows]
    prefix = list(accumulate((size + 1 for size in sizes), initial=0))
    if prefix[-1] <= capacity:
        return [list(rows)]

    scopes = list(_scopes(rows))
    if any(size > row_limit for size in sizes):
        heads, tails = _edge_limits(scopes, sizes, prefix, row_limit)
        parts, starts, prefix = [], [], [0]
        for i, (row, size) in enumerate(zip(rows, sizes)):
            starts.append(len(parts))
            entries = (_split_row(row, row_limit, heads.get(i, ()), tails.get(i, ()))
                       if size > row_limit else ((row, size),))
            for part, part_size in entries:
                parts.append(part)
                prefix.append(prefix[-1] + part_size + 1)
        starts.append(len(parts))
    else:
        parts, starts = rows, range(len(rows) + 1)

    required_ends = [0] * len(parts)
    for first, last in scopes:
        left, right = starts[first], starts[last + 1]
        if prefix[right] - prefix[left] > capacity:
            left, right = starts[first + 1] - 1, starts[last] + 1
            if prefix[right] - prefix[left] > capacity:
                continue
        required_ends[left] = max(required_ends[left], right)

    turn_starts = [start for row, start in zip(rows, starts) if row['role'] == 'user']
    packets = []
    start = covered = carry = 0
    while covered < len(parts):
        furthest = bisect_right(prefix, prefix[start] + capacity, lo=start + 1) - 1
        end = furthest
        if furthest < len(parts):
            turn = bisect_right(turn_starts, furthest) - 1
            # Don't cut a scope that starts at the window's first row: its start
            # cannot be carried forward without re-emitting the same window.
            earliest = max(covered + 1, required_ends[start], min(start + 2, furthest))
            if turn >= 0 and turn_starts[turn] >= earliest:
                end = turn_starts[turn]
        packets.append(parts[start:end])
        covered = end
        if end == len(parts):
            break

        # Reuse the earliest start of any feasible scope crossing this cut.
        # Each expired start is visited once, since packet ends only advance.
        while carry < end and required_ends[carry] <= end:
            carry += 1
        if carry < end:
            start = carry
        elif end - 1 > start and prefix[end + 1] - prefix[end - 1] <= capacity:
            start = end - 1
        else:
            start = end
    return packets
