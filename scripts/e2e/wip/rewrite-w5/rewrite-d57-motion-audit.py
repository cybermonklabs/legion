#!/usr/bin/env python3
import base64
import json
import sys
import tarfile

TITLE = "a decision block's question keeps its place when a streamed Rewrite is refused, reduced motion"
MEASURES = ("options", "answer", "scrollY", "pane", "question", "height", "holder")


def specs(suite):
    yield from suite.get("specs", [])
    for child in suite.get("suites", []):
        yield from specs(child)


def row_samples(archive, member):
    with tarfile.open(archive) as packed:
        source = packed.extractfile(member)
        if source is None:
            raise ValueError(f"missing browser report {member}")
        report = json.load(source)
    cases = [case for suite in report['suites'] for case in specs(suite) if case['title'] == TITLE]
    if len(cases) != 1:
        raise ValueError(f"expected one reduced-motion refusal, read {len(cases)}")
    results = [result for test in cases[0]['tests'] for result in test['results']]
    if len(results) != 1:
        raise ValueError(f"expected one browser attempt, read {len(results)}")
    attachments = [item for item in results[0]['attachments'] if item['name'] == 'rewrite-samples']
    if len(attachments) != 1:
        raise ValueError(f"expected one raw frame attachment, read {len(attachments)}")
    return results[0]['status'], json.loads(base64.b64decode(attachments[0]['body'], validate=True))


def option_gap(frame):
    return frame['options'] - frame['question'] + frame['scrollY'] + (frame['pane'] or 0)


def analyze(rows, badge, handback, last):
    moves = [i for i in range(badge, last + 1) if abs(option_gap(rows[i]) - option_gap(rows[i - 1])) > 1]
    largest = max(
        (abs((rows[i][key] or 0) - (rows[i - 1][key] or 0)), key, i)
        for i in range(1, last + 1) for key in MEASURES
    )
    return {'original_exactly_one_move_at_handback': moves == [handback], 'original_move_frames': moves,
            'stationary_within_1_px': largest[0] <= 1, 'largest_step_px': round(largest[0], 2),
            'largest_step_field': largest[1], 'largest_step_frame': largest[2]}


def control(rows, at):
    return [dict(frame, options=frame['options'] + (10 if i >= at else 0)) for i, frame in enumerate(rows)]


def main():
    status, rows = row_samples(sys.argv[1], sys.argv[2])
    if len(rows) < 30 or not all(row['options'] is not None and row['question'] is not None and
                                 row['holder'] is not None and row['answer'] is not None and
                                 row['height'] and row['visible'] for row in rows):
        raise ValueError('too few frames or absent question, height, text, options or answer')
    badge = next(i for i, row in enumerate(rows) if row['badge'] == 'Rewrite failed')
    if badge == 0 or not any(row['original'] for row in rows[:badge]):
        raise ValueError('no sampled draft before refusal')
    handback = next(i for i in range(badge, len(rows)) if not rows[i]['original'])
    end = rows[badge]['t'] + 5000
    if end >= rows[-1]['t'] or rows[handback]['t'] + 1000 >= end:
        raise ValueError('not enough recorded time after the badge or hand-back')
    last = max(i for i, row in enumerate(rows) if row['t'] <= end)
    gap = max(rows[i]['t'] - rows[i - 1]['t'] for i in range(1, last + 1))
    if gap > 50:
        raise ValueError(f'frame gap {gap:.2f} ms exceeds the 50 ms limit')
    one = {'original_exactly_one_move_at_handback': False, 'stationary_within_1_px': False}
    measured = analyze(rows, badge, handback, last)
    if not measured['original_move_frames']:
        one = analyze(control(rows, handback), badge, handback, last)
        early = analyze(control(rows, badge if badge < handback else handback + 1), badge, handback, last)
        assert one['original_exactly_one_move_at_handback'] and not one['stationary_within_1_px'], one
        assert not early['original_exactly_one_move_at_handback'] and not early['stationary_within_1_px'], early
        print(json.dumps({'control_same_frame_10_px': one, 'control_wrong_frame_10_px': early}))
    print(json.dumps({'browser_result': status, 'frames': len(rows), 'judged_frames': last + 1,
                      'badge_frame': badge, 'handback_frame': handback, 'max_gap_ms': round(gap, 2),
                      'draft_peak_content_px': max(row['content'] or 0 for row in rows[:handback]),
                      'saved_box_height_px': rows[handback]['height'], **measured}))


if __name__ == '__main__':
    try:
        main()
    except (ValueError, StopIteration, KeyError) as error:
        sys.exit(f'UNKNOWN: {error}')
