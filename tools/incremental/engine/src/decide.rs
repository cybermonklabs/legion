//! The rule. `Incremental/Rule.lean` states it and proves what it gives.

use crate::message::Answer;

/// An earlier result, the newest first in a list of them.
pub struct Entry<F, R> {
    /// Why it may not be used, whatever is found today.
    pub excluded: Option<R>,
    /// Gives the first of its notes that does not hold today, in the order in which they are compared.
    pub changed: F,
}

/// What is wrong with an entry.
#[derive(Debug, PartialEq, Eq)]
pub enum Failure<N, R> {
    /// Its own reason.
    Excluded(R),
    /// The first note that is not found the same today.
    Changed(N),
}

/// What the rule gives.
#[derive(Debug, PartialEq, Eq)]
pub enum Decision<N, R> {
    /// Use the entry at this place.
    Reuse(usize),
    /// Run, because of what is wrong with the first entry. `None` where there is no entry.
    Run(Option<Failure<N, R>>),
}

/// Whether the same is found today. What is not known, then or today, never matches.
pub fn holds(then: &Answer, now: &Answer) -> bool {
    *then != Answer::Unknown && then == now
}

/// Use the first entry with which nothing is wrong.
pub fn decide<N, R, F: FnOnce() -> Option<N>>(entries: impl IntoIterator<Item = Entry<F, R>>) -> Decision<N, R> {
    let mut why = None;
    for (place, entry) in entries.into_iter().enumerate() {
        let failure = match entry.excluded {
            Some(reason) => Some(Failure::Excluded(reason)),
            None => (entry.changed)().map(Failure::Changed),
        };
        match failure {
            None => return Decision::Reuse(place),
            Some(failure) => why = why.or(Some(failure)),
        }
    }
    Decision::Run(why)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn what_nobody_knows_never_holds() {
        let found = Answer::Found("one".into());
        for (then, now, is_so) in [
            (&found, &found, true),
            (&Answer::Absent, &Answer::Absent, true),
            (&found, &Answer::Absent, false),
            (&found, &Answer::Unknown, false),
            (&Answer::Unknown, &found, false),
            (&Answer::Unknown, &Answer::Unknown, false),
        ] {
            assert_eq!(holds(then, now), is_so, "{then:?}, and now {now:?}");
        }
    }
}
