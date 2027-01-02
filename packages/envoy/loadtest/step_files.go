package main

import (
	"path"
	"slices"
	"strings"
)

const cpuProfileFileName = "cpu.pprof"

const stepFileNotListed = "its name is not on the list of files that may go to the log"

var stepFilesForLog = []string{
	afterHourFile, "after-ready.json", agentSessionsFile, "arrivals.json", attributionPassesFile,
	backgroundBaseFile, backgroundBeforeFile, backgroundDrainFile, backgroundEndFile, backgroundHeldFile, backgroundStartFile, busStreamFile,
	"census-*.md", "cgroup-readings.jsonl.gz", ciLaneFile, connectionMemoryStatesFile, copyRecordFile,
	disturbedPodsFileName, effectsFaultsFile, fleetFile, shapeGraphsWarmFile,
	"hub-store-readings.jsonl.gz", hubStoreFile, imagesFileName, judgeInputFile,
	judgedMixFile, keptLinesFile, keptLinesGzFile, keptPeriodsFile, layoutFileName, meaningGraphsNoteFile, "meta.json", migrateJobsFile,
	shapeNeighbourFile, networkLimitFile, "notifications.json", outboxDumpFile, podCPUFileName, "pods.json", podsWindowDeletedFile, "postgres-window.json",
	"prewarm.json", "prewarm-arm.json", "prewarm-end.json", shapePrewarmLogFile, "prewarm-rate.json", prewindowFile, processesWindowFile,
	queueCountFile, "rank-*.json", "reconnects.json", relatedChecksFile, replayPreparedFile, rolloutFileName, routeAnswersFile, roundTripAfterFile, roundTripBeforeFile,
	campaignMeasuredFile, searchPreparedPlanFile, searchRecordsFile, serverSpeedFile, shapeInstanceFile, shapeRecordFile, shapeRunRecordFile,
	standInsFileName, "stand-ins-served-before.json", "stand-ins-served-end.json", standInsServedStartFile, summaryFileName, "swap-index.json", treeFillWaitFile, "verbs.json", "warmup-from", webhooksFile,
}

type stepFilesHeld struct {
	holds string
	names []string
}

var stepFilesKeptBack = []stepFilesHeld{
	{"the files of the pre-window phase's replay", []string{prewindowWritesDir}},
	{"a Dispatch pod's whole log", []string{finalLogPrefix + "*" + finalLogSuffix, afterHourLogPrefix + "*.log", swapLogPrefix + "*.log"}},
	{"the lines of a program, which may quote what it read or was answered", []string{"*.log", "loadgen.out"}},
	{"the pods' whole specifications, with their settings", []string{podsWindowStartFile, podsWindowEndFile, "pods-watch.*"}},
	{"statement texts", []string{pgStatementsFileName, "index-upkeep.json", "neighbour-profile.json"}},
	{"the operator's own queries of the copy and the rows that they read", []string{"db-readings", dbReadingsFileName}},
	{"the queries that read production's busiest hour", []string{productionPeakFile}},
	{"ids of what the copy holds", []string{conditionalPrimeFile, openDocsListsDocs, openDocsListsFallback, "owners.jsonl", "phase-rooms", effectsInputFile, failedRequestsFile, lostPairsName,
		prSubscribersFile, prewindowRoomsFile, "relay-frames.csv", "roster-sessions.json", routeSeedIDsFile, seedReadersFile, windowRequestsFile}},
	{"an intake run's deliveries by their ids, and what its queues and servers did", []string{"accepted.jsonl", "backlog-ci.json", "backlog-other.json", "failed.jsonl", "handled.jsonl", "instants.jsonl", "unaccepted.jsonl"}},
	{"the words of an error or of a refusal", []string{"accept-backlog.json", "cgroup.json", "cgroup.jsonl", "cgroup-step.jsonl.gz", copyStepsFile, githubFakeFile, mergesFile,
		outboxHealthzFile, outboxWatchFile, "phase-probes", podClocksFile, prewindowLegionFile, "samples.json", "step-failed.json"}},
	{"a dump's private projects and its places", []string{dumpSourcePart, restoreManifestFile}},
	{"a process's profile", []string{cpuProfileFileName, "goroutines*.txt", "heap*.pprof", "heap*.txt"}},
	{"an input of the run", []string{"agent-sessions-of-the-hour.json", "graph-kinds.json", "hot-set-relations.txt", "mix-*.json", "mix-hour-*", "mix-items-*", "MIX-WEEK-*.md", "mix-top-up-*", "phase-mix", "plan", "production-answers.json", "production-tables.json", "query-delays.txt", "schedule", "schedule-*", "search-profile-*", "webhook-rates.json"}},
	{"readings that a failed run's diagnosis does not need", []string{judgeProcessesFile, pgSizeFileName, probeFile, copyVectorsBeforeFile, copyVectorsAfterFile}},
	{"what a judge wrote, from files that go to the log", []string{cloudsqlCPUFileName, cloudsqlIOFileName, connectionMemoryFile, reportFile, reportMarkdownFile, "route-cost.json", searchTimesFile}},
	{"a mark that the run's parts leave each other", []string{"answer", "asked", "fix-room", "warmup-done", "window-end", "yield"}},
	{"a record that no shape writes", []string{"containers-*.tsv", "copy-meta.json", "derive.json", "envoy-dispatch.json", "last-reset.json", "reset.json"}},
	{"a file half written", []string{"*.new", "*.tmp"}},
}

func stepFileKeptBack(name string) string {
	parts := strings.Split(name, "/")
	if len(parts) < 3 {
		return stepFileNotListed
	}
	for _, part := range parts[2:] {
		for _, kept := range stepFilesKeptBack {
			if slices.ContainsFunc(kept.names, func(pattern string) bool { return matchesName(pattern, part) }) {
				return stepFileNotListed + ": it holds " + kept.holds
			}
		}
	}
	step, file := parts[1], parts[2]
	if len(parts) == 3 && slices.ContainsFunc(stepFilesForLog, func(listed string) bool {
		return matchesName(listed, file) || shapeStepFile(listed, step) == file
	}) {
		return ""
	}
	return stepFileNotListed
}

func matchesName(pattern, name string) bool {
	matched, err := path.Match(pattern, name)
	return err == nil && matched
}
