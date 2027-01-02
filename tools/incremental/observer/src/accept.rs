//! What the client accepts: a gap that it does not mind, or a fact of the machine that it does not want compared.
//!
//! A gap or a fact is written `kind: text`. An accept without ": " is a kind, and takes all of that kind (`moved`). Any other
//! takes its very text alone (`network: 127.0.0.1:5432: what it answers is not in the record`), or, where it ends with `*`,
//! each text that begins with what stands before the `*` (`moved: /proc/meminfo: *`). No other beginning counts:
//! `network: 127.0.0.1:5432` does not take `network: 127.0.0.1:54321: …`, and `file: lib` does not take `file: lib/a.txt`.
//!
//! An accept that took nothing while a text began with it is the line of a person who meant that beginning, so this
//! process keeps a [`tally`] of both for the client to name.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::{Mutex, PoisonError};

/// What the accepts of this process took, and what only began with them.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Tally {
    /// Each accept that took a gap or a fact.
    pub took: BTreeSet<String>,
    /// For an accept that did not take it, the first text that began with it.
    pub began: BTreeMap<String, String>,
}

impl Tally {
    /// Each accept that took nothing, with a text that began with it.
    pub fn unfit(&self) -> Vec<(String, String)> {
        let unfit = self.began.iter().filter(|(one, _)| !self.took.contains(*one));
        unfit.map(|(one, text)| (one.clone(), text.clone())).collect()
    }
}

static TALLY: Mutex<Tally> = Mutex::new(Tally { took: BTreeSet::new(), began: BTreeMap::new() });

/// Whether `one` takes `what`, a gap or a fact written `kind: text`.
pub fn fits(one: &str, what: &str) -> bool {
    if let Some(start) = one.strip_suffix('*') {
        return what.starts_with(start);
    }
    if one.contains(": ") { one == what } else { what.split_once(": ").map_or(what, |(kind, _)| kind) == one }
}

/// Whether `what` begins with `one` and `one` does not take it: a text that needs a `*` to take a beginning.
pub fn begins(one: &str, what: &str) -> bool {
    one.contains(": ") && !one.ends_with('*') && what.len() > one.len() && what.starts_with(one)
}

/// Whether one of these takes `what`, a gap or a fact written `kind: text`. Notes it in the [`tally`].
pub fn takes<'a>(accepted: impl IntoIterator<Item = &'a String>, what: &str) -> bool {
    let (mut took, mut began) = (Vec::new(), Vec::new());
    for one in accepted {
        if fits(one, what) {
            took.push(one);
        } else if begins(one, what) {
            began.push(one);
        }
    }
    if !took.is_empty() || !began.is_empty() {
        let mut tally = TALLY.lock().unwrap_or_else(PoisonError::into_inner);
        tally.took.extend(took.iter().copied().cloned());
        for one in began {
            tally.began.entry(one.clone()).or_insert_with(|| what.to_owned());
        }
    }
    !took.is_empty()
}

/// What the accepts of this process took so far, and what only began with them.
pub fn tally() -> Tally {
    TALLY.lock().unwrap_or_else(PoisonError::into_inner).clone()
}

#[cfg(test)]
mod tests {
    use super::{begins, fits, takes, tally};

    #[test]
    fn an_accept_takes_its_kind_its_very_text_or_a_beginning_that_ends_with_a_star() {
        for (one, what) in [
            ("host", "host: cpus"),
            ("host", "host"),
            ("host: cpus", "host: cpus"),
            ("host: /work: how much*", "host: /work: how much space is free"),
            ("file: lib/*", "file: lib/a.txt"),
            ("network: 127.0.0.1:5432: *", "network: 127.0.0.1:5432: what it answers is not in the record"),
        ] {
            assert!(fits(one, what), "{one} {what}");
            assert!(!begins(one, what), "{one} {what}");
        }
        for (one, what, began) in [
            ("host", "hosts: cpus", false),
            ("host: cpus", "host: cpus2", true),
            ("host: /work: how much", "host: /work: how much space is free", true),
            ("file: lib", "file: lib/a.txt", true),
            ("file: lib/*", "file: lib", false),
            ("network: 127.0.0.1:5432", "network: 127.0.0.1:54321: what it answers is not in the record", true),
            ("network: 127.0.0.1:5432", "network: 127.0.0.1:5432: what it answers is not in the record", true),
            ("moved: /proc/meminfo", "moved: /proc/meminfo: its content changed while the work ran", true),
        ] {
            assert!(!fits(one, what), "{one} {what}");
            assert_eq!(begins(one, what), began, "{one} {what}");
        }
    }

    #[test]
    fn an_accept_that_took_nothing_and_with_which_a_text_began_is_in_the_tally() {
        let accepted = ["moved: /made/up/one", "moved: /made/up/two: *", "moved: /made/up/three"].map(str::to_owned);
        assert!(!takes(&accepted, "moved: /made/up/one: it changed"));
        assert!(takes(&accepted, "moved: /made/up/two: it changed"));
        assert!(!takes(&accepted, "moved: /made/up/three: it changed"));
        assert!(takes(&accepted, "moved: /made/up/three"));
        let unfit = tally().unfit();
        let ours: Vec<_> = unfit.iter().filter(|(one, _)| one.starts_with("moved: /made/up/")).collect();
        let one = ("moved: /made/up/one".to_owned(), "moved: /made/up/one: it changed".to_owned());
        assert_eq!(ours, [&one], "{unfit:?}");
    }
}
