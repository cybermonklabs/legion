"""Summarize provider-reported tokens without guessing usage on unread calls."""

import json
from collections import Counter, defaultdict

from sources import read_rows

JEV_PRICE_SOURCE = 'https://docs.typesafe.ai/models.md'
CLAUDE_PRICE_SOURCE = 'https://platform.claude.com/docs/en/about-claude/pricing'
# Base list prices do not cover cached tokens.
PRICES = {
    ('jev-1.14.0', 'live'): (.042, 0, JEV_PRICE_SOURCE),
    ('claude-opus-5-5', 'batch'): (2, 10, CLAUDE_PRICE_SOURCE + '#batch-processing'),
    ('claude-opus-5-6', 'batch'): (2, 10, CLAUDE_PRICE_SOURCE + '#batch-processing'),
    ('claude-sonnet-5-5', 'batch'): (1, 5, CLAUDE_PRICE_SOURCE + '#batch-processing'),
    ('claude-sonnet-5-6', 'batch'): (1, 5, CLAUDE_PRICE_SOURCE + '#batch-processing'),
    ('claude-fable-5-2', 'live'): (8, 40, CLAUDE_PRICE_SOURCE + '#model-pricing'),
}
BATCH_STAGES = ('classify-frozen', 'classify-provisional', 'discover-free', 'audit-second')
RAW_STAGES = ('jev-frozen', 'jev-provisional', 'discovery-merge', 'audit-live')


def aggregate_trace(path):
    choices = defaultdict(Counter)
    if path.exists():
        for row in read_rows(path):
            model = row['served_model']
            for key, value in (row.get('usage') or {}).items():
                if type(value) is int and value >= 0:
                    choices[model][key] += value
    return {model: dict(tokens) for model, tokens in choices.items()}


def usage_summary(store):
    totals = defaultdict(Counter)
    for stage in BATCH_STAGES:
        payload = store.read('usage/' + stage + '.json')
        if payload is not None:
            row = json.loads(payload)
            totals[row['model'], 'batch'].update(row['tokens'])
    for stage in RAW_STAGES:
        payload = store.read('usage/' + stage + '.json')
        if payload is not None:
            for model, tokens in json.loads(payload).items():
                totals[model, 'live'].update(tokens)
    result = []
    for (model, mode), tokens in sorted(totals.items()):
        input_price, output_price, source = PRICES.get((model, mode), (None, None, None))
        complete = {'input_tokens', 'output_tokens'} <= tokens.keys()
        cache = any(count for field, count in tokens.items() if 'cache' in field)
        estimate = None
        if input_price is not None and complete and not cache:
            estimate = round((input_price * tokens['input_tokens'] + output_price * tokens['output_tokens']) / 1e6, 6)
        result.append({'model': model, 'mode': mode, 'tokens': dict(tokens), 'price_source': source,
                       'list_price_usd': estimate})
    return result
