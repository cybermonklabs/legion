from sources import WITHHELD_FIELD


def _evidence_field(row):
    return 'raw' if 'raw' in row else 'text'


def _chars(value):
    if isinstance(value, str):
        return len(value)
    if isinstance(value, dict):
        return sum(map(_chars, value.values()))
    if isinstance(value, list):
        return sum(map(_chars, value))
    return 0


def evidence_chars(row) -> int:
    """Count text characters, not row metadata, JSON keys, or other scalars."""
    return _chars(row[_evidence_field(row)])


def _clip_text(source, safe, source_limit, stored_limit):
    if (safe.startswith(WITHHELD_FIELD)
            and safe.count('\n') == len(safe) - len(WITHHELD_FIELD) and source != safe):
        # This receipt replaces the whole field; it does not cite any source characters.
        return (WITHHELD_FIELD if len(WITHHELD_FIELD) <= stored_limit else ''), 0
    drop = max(len(source) - source_limit, len(safe) - stored_limit)
    if source == safe or (drop < min(len(source), len(safe)) and source.startswith(safe[:drop])):
        return safe[drop:], len(source) - drop

    # The redactor does not return offsets. If it changed the cut's prefix,
    # keep only the tail that can be matched back to the complete safe field.
    width = min(source_limit, stored_limit)
    shared = 0
    for original, redacted in zip(reversed(source), reversed(safe)):
        if shared == width or original != redacted:
            break
        shared += 1
    return safe[len(safe) - shared:], shared


def _clip_payload(source, safe, source_limit, stored_limit):
    """Keep the JSON structure while cutting string values in reverse source order."""
    source_kept = stored_kept = 0
    cut = False

    def keep(original, scrubbed):
        nonlocal source_kept, stored_kept, cut
        if isinstance(original, str):
            if cut:
                return ''
            source_chars = len(original)
            source_left, stored_left = source_limit - source_kept, stored_limit - stored_kept
            if source_chars > source_left or len(scrubbed) > stored_left:
                scrubbed, source_chars = _clip_text(original, scrubbed, source_left, stored_left)
                cut = True
            source_kept += source_chars
            stored_kept += len(scrubbed)
        elif isinstance(original, dict):
            scrubbed = scrubbed.copy()
            for (_, value), (safe_key, safe_value) in zip(reversed(original.items()), reversed(scrubbed.items()),
                                                         strict=True):
                scrubbed[safe_key] = keep(value, safe_value)
        elif isinstance(original, list):
            scrubbed = scrubbed.copy()
            for i in range(len(original) - 1, -1, -1):
                scrubbed[i] = keep(original[i], scrubbed[i])
        return scrubbed

    clipped = keep(source, safe)
    return clipped, source_kept, stored_kept


def _position(row, offset):
    cut = dict(raw_line=row['raw_line'], source_chars_before_cut_in_row=offset)
    if 'seq' in row:
        cut['seq'] = row['seq']
    return cut


def before_window(rows, redact, *, limit=200_000) -> tuple[list[dict], dict]:
    """Keep the latest source and stored evidence within the character limit.

    Rows are chronological. Evidence is normalized ``text`` or the string
    values inside ``raw`` (dictionary insertion order, then list order).
    Location metadata does not count. ``redact`` scrubs complete rows without
    changing their structure. The cut cites the offset in the original row,
    not in the rewritten text. Rows outside the window are only counted.
    """
    if limit < 0:
        raise ValueError('before-context limit must be nonnegative')

    retained = []
    original_chars = retained_chars = source_kept = 0
    cut = None
    for row in reversed(rows):
        source_chars = evidence_chars(row)
        original_chars += source_chars
        if cut is not None:
            continue

        source_left, stored_left = limit - source_kept, limit - retained_chars
        if source_chars and (source_left == 0 or stored_left == 0):
            cut = _position(retained[-1], 0) if retained else _position(row, source_chars)
            continue

        field = _evidence_field(row)
        scrubbed = redact(row)
        safe = scrubbed[field]
        stored_chars = _chars(safe)
        if source_chars > source_left or stored_chars > stored_left:
            clipped, kept, stored_chars = _clip_payload(row[field], safe, source_left, stored_left)
            cut = _position(row, source_chars - kept)
            scrubbed = {**scrubbed, field: clipped}
            source_chars = kept
        retained.append(scrubbed)
        source_kept += source_chars
        retained_chars += stored_chars

    retained.reverse()
    return retained, dict(original_chars=original_chars, retained_chars=retained_chars, cut=cut)
