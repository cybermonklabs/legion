//! The rule. `Incremental/Rule.lean` states it and proves what it gives.

use crate::message::Answer;

/// An earlier result with its notes, newest first in a list of them.
pub struct Entry<'a, Q, R> {
    /// Why it may not be used, whatever is found today.
    pub excluded: Option<R>,
    /// Each question that its run asked, with the answer that the run got, in the order in which they are compared.
    pub notes: &'a [(Q, Answer)],
}

/// What is wrong with an entry.
#[derive(Debug, PartialEq, Eq)]
pub enum Failure<'a, Q, R> {
    /// Its own reason.
    Excluded(R),
    /// The first note that is not found the same today.
    Changed(&'a (Q, Answer)),
}

/// What the rule gives.
#[derive(Debug, PartialEq, Eq)]
pub enum Verdict<'a, Q, R> {
    /// Use the entry at this place.
    Reuse(usize),
    /// Run, because of what is wrong with the first entry. `None` where there is no entry.
    Run(Option<Failure<'a, Q, R>>),
}

/// Whether the same is found today. What is not known, then or today, never matches.
pub fn holds(then: &Answer, now: &Answer) -> bool {
    *then != Answer::Unknown && then == now
}

/// Use the first entry with which nothing is wrong.
pub fn decide<'a, Q, R>(
    entries: impl IntoIterator<Item = Entry<'a, Q, R>>,
    mut today: impl FnMut(&Q) -> Answer,
) -> Verdict<'a, Q, R> {
    let mut why = None;
    for (place, entry) in entries.into_iter().enumerate() {
        let failure = match entry.excluded {
            Some(reason) => Some(Failure::Excluded(reason)),
            None => entry.notes.iter().find(|(question, then)| !holds(then, &today(question))).map(Failure::Changed),
        };
        match failure {
            None => return Verdict::Reuse(place),
            Some(failure) => why = why.or(Some(failure)),
        }
    }
    Verdict::Run(why)
}
