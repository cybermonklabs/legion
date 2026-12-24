package linequery_test

import "testing"

// The TestTheFanOutNumbers tests run the fan-out files over a measured day and the 72 hours before
// it: recipients.sql's histogram and fanout_bytes.sql with the notices to a sender,
// absent_population.sql, and native_day_flags.sql, which the TestTheQueryFiles tests do not run,
// over recorded answer classes and live head reads. Each case's controls run copies as the
// TestTheQueryFiles tests' do. The cases are split between seven tests so that each Bazel part of
// them stays short.
func TestTheFanOutNumbersOfHistogramAndNotices(t *testing.T) {
	fanOutRecipients(t)
}

func TestTheFanOutNumbersOfAbsentPopulation(t *testing.T) {
	fanOutAbsentPopulation(t)
}

func TestTheFanOutNumbersOfNativeDayLivePairedStores(t *testing.T) {
	fanOutNativePairedStores(t)
}

func TestTheFanOutNumbersOfNativeDayLiveAccountReads(t *testing.T) {
	fanOutNativeLive(t)
}

func TestTheFanOutNumbersOfNativeDayRecordedAnswerClasses(t *testing.T) {
	fanOutNativeAnswers(t)
}

func TestTheFanOutNumbersOfNativeDaySevenCandidateDays(t *testing.T) {
	fanOutNativeBoundaries(t)
}

func TestTheFanOutNumbersOfNativeDayTerminalAndGapRules(t *testing.T) {
	fanOutNativeTiming(t)
}
