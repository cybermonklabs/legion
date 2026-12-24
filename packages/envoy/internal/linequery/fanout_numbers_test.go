package linequery_test

import "testing"

// TestTheFanOutNumbers runs the fan-out files over a measured day and the 72 hours before it:
// recipients.sql's histogram and fanout_bytes.sql with the notices to a sender,
// absent_population.sql, and native_day_flags.sql, which the TestTheQueryFiles tests do not run,
// over recorded answer classes and live head reads. Each case's controls run copies as the
// TestTheQueryFiles tests' do.
func TestTheFanOutNumbers(t *testing.T) {
	t.Run("histogram and notices", fanOutRecipients)
	t.Run("absent population", fanOutAbsentPopulation)
	t.Run("native day", fanOutNativeDay)
}
