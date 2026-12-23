package mergebot

import "slices"

func retryTargetPassed(pair RetryPair, executed []ExecutedTarget, allowCache bool) bool {
	return slices.ContainsFunc(executed, func(target ExecutedTarget) bool {
		return target.Label == pair.Target && target.Status == "PASSED" && slices.ContainsFunc(target.Spawns, func(spawn ExecutedSpawn) bool {
			return spawn.Key == pair.Key && (!spawn.CacheHit || allowCache)
		})
	})
}

func retryPasses(pairs []RetryPair, run int64, executed []ExecutedTarget) []RetryPair {
	out := pairs
	copied := false
	for i, pair := range pairs {
		if run <= 0 || pair.PassedRun == run || !retryTargetPassed(pair, executed, false) {
			continue
		}
		if !copied {
			out = slices.Clone(pairs)
			copied = true
		}
		out[i].PassedRun = run
	}
	return out
}

func carriedRetry(push StagingPush) bool {
	return push.Reason == PushRunsAgain || push.Reason == PushOutsideCancel
}

func earlierRetryPass(staging Staging, push StagingPush, pair RetryPair) bool {
	if pair.PassedRun <= 0 || !carriedRetry(push) {
		return false
	}
	return slices.ContainsFunc(staging.Pushes, func(earlier StagingPush) bool {
		return earlier.N < push.N && earlier.Run == pair.PassedRun && !earlier.SentAt.IsZero()
	})
}

func unprovenRetryCache(staging Staging, push StagingPush, executed []ExecutedTarget) bool {
	if !carriedRetry(push) {
		return false
	}
	return slices.ContainsFunc(push.Retry, func(pair RetryPair) bool {
		return !retryTargetPassed(pair, executed, false) && retryTargetPassed(pair, executed, true) && !earlierRetryPass(staging, push, pair)
	})
}
