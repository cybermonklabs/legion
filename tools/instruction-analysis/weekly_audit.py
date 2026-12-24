"""Discovery and design-based audit for one sealed week."""

from collections import Counter
from math import comb
from random import Random

from kinds import ID, MAX_KIND_ID, MAX_KIND_TEXT_BYTES, OUTSIDE_CODEBOOK, _bounded_text
from sources import SourceError

OUTCOMES = {'yes', 'no', 'unknown'}


def draw(episodes, outcomes, seed):
    """Keep unlabelled episodes as a census, not as part of the random 100."""
    labelled = {row['episode_id'] for row in outcomes if row['outcome'] == 'yes'}
    linked = {key for key, row in episodes.items() if row['status'] == 'linked'}
    other = sorted(linked & labelled)
    return sorted(linked - labelled), sorted(Random(seed).sample(other, min(100, len(other))))


def provisional_kinds(groups, proposals, frozen):
    """Validate the complete grouping and count distinct corrections per new kind."""
    seen, names, provisional = set(), set(), {}
    for group in groups:
        name, members = group['id'], group['members']
        if (not isinstance(name, str) or not ID.fullmatch(name) or len(name) > MAX_KIND_ID
                or name in names or name in {'no_failure', OUTSIDE_CODEBOOK}):
            raise SourceError('invalid or duplicate free-label group name')
        if (not isinstance(members, list) or not members or len(set(members)) != len(members)
                or any(member not in proposals or member in seen for member in members)):
            raise SourceError('invalid or duplicate free-label group member')
        fields = {key: group[key] for key in ('definition', 'include', 'exclude')}
        if not all(_bounded_text(value, MAX_KIND_TEXT_BYTES) for value in fields.values()):
            raise SourceError('invalid free-label definition')
        names.add(name)
        seen.update(members)
        episodes = sorted({proposals[member] for member in members})
        if name not in frozen and len(episodes) >= 3:
            provisional[name] = {'id': name, **fields, 'discovery_episodes': episodes}
    if seen != proposals.keys():
        raise SourceError('free-label grouping omitted proposals')
    return provisional


def _exact_endpoints(size, drawn, minimum_yes, maximum_yes, strata):
    """Invert hypergeometric tails with integer counts of possible draws."""
    denominator = comb(size, drawn)
    inverse_tail_alpha = 40 * strata

    def enough(positive, counts):
        ways = sum(comb(positive, k) * comb(size - positive, drawn - k) for k in counts)
        return ways * inverse_tail_alpha > denominator

    low, high = 0, size
    while low < high:
        k = (low + high) // 2
        if enough(k, range(minimum_yes, drawn + 1)):
            high = k
        else:
            low = k + 1
    first = low
    low, high = 0, size
    while low < high:
        k = (low + high + 1) // 2
        if enough(k, range(maximum_yes + 1)):
            low = k
        else:
            high = k - 1
    return first / size, low / size


def estimate(strata):
    """Poststratify a simple random episode draw, with nonresponse bounds.

    Invert the exact without-replacement draw in each stratum. Allocate
    the error across strata and allow unresolved sampled answers to be all
    negative or all positive before combining the weighted bounds.
    """
    size = sum(n for n, _ in strata.values())
    if not size:
        return {'rate': None, 'interval95': None, 'checked': 0, 'drawn': 0, 'strata': {}}
    strata_count = sum(n > 0 for n, _ in strata.values())
    details, lower, upper, point = {}, 0., 0., 0.
    for name, (n, answers) in strata.items():
        draw_size = len(answers)
        if not 0 <= draw_size <= n or any(a not in {'yes', 'no', None, 'unknown'} for a in answers):
            raise ValueError('audit answers do not match their population')
        if not n:
            continue
        yes = answers.count('yes')
        checked = yes + answers.count('no')
        unknown = draw_size - checked
        if not draw_size:
            low, high = 0., 1.
        elif n == draw_size:
            low, high = yes / n, (yes + unknown) / n
        else:
            low, high = _exact_endpoints(n, draw_size, yes, yes + unknown, strata_count)
        lower += n * low
        upper += n * high
        if checked and point is not None:
            point += n * yes / checked
        else:
            point = None
        details[name] = {'population': n, 'drawn': draw_size, 'checked': checked, 'accepted_yes': yes}
    return {'rate': None if point is None else point / size, 'interval95': [lower / size, upper / size],
            'checked': sum(s['checked'] for s in details.values()),
            'drawn': sum(s['drawn'] for s in details.values()), 'strata': details}


def rates(episodes, rows, sampled, reviewed):
    index = {(row['episode_id'], row['kind']): row['outcome'] for row in rows}
    kinds = sorted({row['kind'] for row in rows})
    if len(index) != len(rows) or len(index) != len(kinds) * len(episodes):
        raise SourceError('classification ledger is not one cell per episode and kind')
    linked = {key for key, row in episodes.items() if row['status'] == 'linked'}
    if len(sampled) != len(set(sampled)) or set(sampled) - linked:
        raise SourceError('weekly audit sample is not a subset of linked episodes')
    result = {}
    for kind in kinds:
        n, samples = Counter(), {outcome: [] for outcome in OUTCOMES}
        for key in episodes:
            outcome = index[key, kind] if key in linked else 'unlinked'
            n[outcome] += 1
        for key in sampled:
            samples[index[key, kind]].append(reviewed.get((key, kind)))
        strata = {outcome: (n[outcome], samples[outcome]) for outcome in sorted(OUTCOMES)}
        r = estimate(strata)
        if n['unlinked']:
            all_population = estimate({**strata, 'unlinked': (n['unlinked'], [])})
        else:
            all_population = r
        result[kind] = {**r, 'raw_positive': n['yes'], 'population': len(linked), 'raw_unknown': n['unknown'],
                        'unlinked': n['unlinked'], 'all_episodes_interval95': all_population['interval95']}
    return result
