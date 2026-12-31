//! How long a run holds a unit back behind one that runs, where nothing orders the two but that the record of the first read
//! where the other writes ([`Plan::let_go_of`](crate::plan::Plan::let_go_of)). The order saves the reader a start before the
//! writer ends. It may delay the reader, never for ever: the writer can wait in its own code for something that comes only
//! after the reader. So where nothing else in the run can start or end, the reader starts once the writer ran longer than it
//! may ([`Times::limit`]).

use std::time::Duration;

/// The variable that shortens the times of the rule, for a host's tests: a number above 0 and at most 1 that each time is
/// multiplied by, but for twice the writer's recorded time. Anything else counts as 1.
pub const SCALE: &str = "INCREMENTAL_HOLD_SCALE";

/// The times of the rule.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Times {
    /// The least time that a writer runs before its reader is let go.
    pub least: Duration,
    /// The time that a writer runs before that, where it has no recorded time.
    pub unknown: Duration,
    /// How long a reader is held before the run says so.
    pub said_after: Duration,
}

impl Times {
    /// The times of the rule: 30 s at least, 10 minutes where the writer has no recorded time, a word after 5 s. [`SCALE`]
    /// shortens them.
    pub fn of_rule() -> Self {
        Self::scaled(scale(std::env::var(SCALE).ok().as_deref()))
    }

    fn scaled(by: f64) -> Self {
        let of = |seconds: f64| Duration::from_secs_f64(seconds * by);
        Self { least: of(30.0), unknown: of(600.0), said_after: of(5.0) }
    }

    /// How long a writer runs before its reader is let go: twice the time that its last record took, and at least
    /// [`Times::least`]; [`Times::unknown`] where it has no record.
    pub fn limit(&self, took: Option<Duration>) -> Duration {
        took.map_or(self.unknown, |took| took.saturating_mul(2).max(self.least))
    }
}

impl Default for Times {
    fn default() -> Self {
        Self::of_rule()
    }
}

/// The number that [`SCALE`] gives: above 0 and at most 1, else 1. It can only shorten the times.
fn scale(text: Option<&str>) -> f64 {
    let number = text.and_then(|text| text.trim().parse::<f64>().ok());
    number.filter(|number| *number > 0.0 && *number <= 1.0).unwrap_or(1.0)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_variable_only_shortens_the_times() {
        for (text, by) in
            [(Some("0.01"), 0.01), (Some(" 1 "), 1.0), (Some("2"), 1.0), (Some("0"), 1.0), (Some("-1"), 1.0)]
        {
            assert_eq!(scale(text), by, "{text:?}");
        }
        for text in [None, Some(""), Some("x"), Some("NaN"), Some("inf")] {
            assert_eq!(scale(text), 1.0, "{text:?}");
        }
        let times = Times::scaled(0.01);
        assert_eq!(times.least, Duration::from_millis(300));
        assert_eq!(times.unknown, Duration::from_secs(6));
        assert_eq!(times.said_after, Duration::from_millis(50));
    }

    #[test]
    fn a_writer_may_run_twice_its_recorded_time_and_at_least_the_least() {
        let times = Times::scaled(1.0);
        assert_eq!(times.limit(None), Duration::from_secs(600));
        assert_eq!(times.limit(Some(Duration::from_secs(1))), Duration::from_secs(30));
        assert_eq!(times.limit(Some(Duration::from_secs(40))), Duration::from_secs(80));
    }
}
