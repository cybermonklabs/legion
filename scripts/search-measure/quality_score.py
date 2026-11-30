"""Statistics for search-quality scores."""

import random
from collections import Counter


def weighted_kappa(a, b):
    """Return linear weighted kappa, or None when expected disagreement is zero."""
    if len(a) != len(b):
        raise ValueError("weighted kappa requires paired grades")
    if not a:
        return None
    counts_a, counts_b = Counter(a), Counter(b)
    observed = sum(abs(x - y) for x, y in zip(a, b))
    expected = sum(abs(x - y) * nx * ny for x, nx in counts_a.items() for y, ny in counts_b.items())
    # The scale factor 1/3 cancels in the ratio of observed to expected disagreement.
    return 1 - observed * len(a) / expected if expected else None


def boot_ci(values, n=2000, seed=7):
    """Return the mean and the 95% percentile interval over query resamples."""
    values = [value for value in values if value is not None]
    if not values:
        return None, None, None
    rng = random.Random(seed)
    size = len(values)
    means = sorted(sum(values[rng.randrange(size)] for _ in values) / size for _ in range(n))
    return sum(values) / size, means[int(0.025 * n)], means[int(0.975 * n) - 1]
