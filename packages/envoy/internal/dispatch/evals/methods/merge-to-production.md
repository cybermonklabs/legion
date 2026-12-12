**How it is measured.** For each UTC day, `measures.MergeToProductionDay` takes the population pull requests that merged that day. For each one that deployed and whose first deployment time is known, it takes the minutes from its merge to its deploy. A pull request's deploy is the first deploy whose commit holds its merge commit, read from its stored attribution (`delivery.DeliveryPullRequest.Deploy`). Its deploy time is that record's `deployed_at`. `measures.FoldLeadTime` merges the minutes of every day in a window. It answers their count, median, 90th percentile and maximum (`measures.Quantile`), and never the mean of the daily medians. The Delivery page, the Pipeline section and this eval call the same fold.

A population pull request is a merged pull request that the delivery measures count (`delivery.IsPopulationPR`): its author is a population author, its repository is not an excluded one, and it is not a task pull request of the deploy repository. It counts for the project of the issue it names. One that names no issue counts for each project whose published default repository is its repository, and for no project where none is. The Delivery page, which follows no project, counts it either way.

The target is under 45 minutes for every change, so it judges the maximum and the median.

**What it does not count.** Pull requests that have not deployed, pull requests outside the population, and the time before the merge.

A pull request merged before its repository's first known deploy still reads deployed when attributed, but its original first deployment time is unknown. The shared measure counts no lead time for it (`delivery.PullRequestDeploy.LeadTimed`).
