//! What the client accepts (`--accept`): a gap that it does not mind, or a fact of the machine that it does not want compared.
//!
//! A gap or a fact is written `kind: text`. An accept without ": " is a kind, and takes all of that kind (`moved`). Any other
//! takes its very text alone (`host: cpus`), or, where it ends with `*`, each text that begins with what stands before the `*`
//! (`moved: /proc/meminfo: *`). No other beginning counts: `network: 127.0.0.1:5432` does not take
//! `network: 127.0.0.1:54321: …`. The recorder has the same rule (`observer::accept`), and a test holds the two together.
//!
//! An accept that took nothing while a text began with it is the line of a person who meant that beginning. The run names it
//! ([`unfit`]), so that such a line does not stop working in silence.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::{Mutex, PoisonError};

/// What the accepts of this process took; for an accept that did not take it, the first text that began with it; and which
/// of those were told.
#[derive(Default)]
struct Tally {
    took: BTreeSet<String>,
    began: BTreeMap<String, String>,
    told: BTreeSet<String>,
}

static TALLY: Mutex<Tally> = Mutex::new(Tally { took: BTreeSet::new(), began: BTreeMap::new(), told: BTreeSet::new() });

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

/// Whether one of these takes `what`.
pub fn accepts(accepted: &[String], what: &str) -> bool {
    accepted.iter().any(|one| fits(one, what))
}

/// The same for what the client accepts, and noted for [`unfit`].
pub fn takes(accepted: &[String], what: &str) -> bool {
    let took: Vec<&String> = accepted.iter().filter(|one| fits(one, what)).collect();
    let mut began = accepted.iter().filter(|one| begins(one, what)).peekable();
    if !took.is_empty() || began.peek().is_some() {
        let mut tally = TALLY.lock().unwrap_or_else(PoisonError::into_inner);
        tally.took.extend(took.iter().copied().cloned());
        for one in began {
            tally.began.entry(one.clone()).or_insert_with(|| what.to_owned());
        }
    }
    !took.is_empty()
}

/// Each accept that took nothing in this process, here or in the recorder, while a text began with it; with that text.
/// Each comes once in a process, which can do many runs.
pub fn unfit() -> Vec<(String, String)> {
    let mut tally = TALLY.lock().unwrap_or_else(PoisonError::into_inner);
    // Only the recorder's tally is added to them, and only where there is a recorder.
    #[cfg_attr(not(all(target_os = "linux", any(target_arch = "x86_64", target_arch = "aarch64"))), allow(unused_mut))]
    let (mut took, mut began) = (tally.took.clone(), tally.began.clone());
    #[cfg(all(target_os = "linux", any(target_arch = "x86_64", target_arch = "aarch64")))]
    {
        let seen = observer::accept::tally();
        took.extend(seen.took);
        for (one, what) in seen.began {
            began.entry(one).or_insert(what);
        }
    }
    let unfit: Vec<(String, String)> =
        began.into_iter().filter(|(one, _)| !took.contains(one) && !tally.told.contains(one)).collect();
    tally.told.extend(unfit.iter().map(|(one, _)| one.clone()));
    unfit
}

/// The line that names an accept that took nothing while a text began with it.
pub fn unfit_line(one: &str, what: &str) -> String {
    let with_star = format!("{one}*");
    format!(
        "--accept {one:?} took nothing in this run, and {what:?} begins with it. \
         An accept takes its very text, or a beginning where it ends with *: write {with_star:?} for that"
    )
}

#[cfg(test)]
mod tests {
    use super::{accepts, begins, fits};

    /// Cases of the rule, with whether the accept takes the text and whether the text only begins with it.
    const CASES: &[(&str, &str, bool, bool)] = &[
        ("host", "host: cpus", true, false),
        ("host", "host", true, false),
        ("host", "hosts: cpus", false, false),
        ("lock", "lock: a: whether", true, false),
        ("host: cpus", "host: cpus", true, false),
        ("host: cpus", "host: cpus: 2", false, true),
        ("host: /work: how much*", "host: /work: how much space is free", true, false),
        ("host: /work: how much", "host: /work: how much space is free", false, true),
        ("host: /work: how much*", "host: /other: how much space is free", false, false),
        ("file: lib/*", "file: lib/a.txt", true, false),
        ("file: lib/*", "file: lib", false, false),
        ("file: lib", "file: lib/a.txt", false, true),
        ("file: b", "file: b.txt", false, true),
        ("network: 127.0.0.1:5432: *", "network: 127.0.0.1:5432: what it answers is not in the record", true, false),
        ("network: 127.0.0.1:5432", "network: 127.0.0.1:5432: what it answers is not in the record", false, true),
        ("network: 127.0.0.1:5432", "network: 127.0.0.1:54321: what it answers is not in the record", false, true),
        ("network: 127.0.0.1:5432: *", "network: 127.0.0.1:54321: what it answers is not in the record", false, false),
        ("moved: /proc/meminfo", "moved: /proc/meminfo: its content changed while the work ran", false, true),
        ("plug-in", "plug-in: its arguments", true, false),
    ];

    #[test]
    fn a_client_accepts_by_kind_by_the_very_text_or_by_a_beginning_that_ends_with_a_star() {
        for (one, what, does, only_begins) in CASES {
            assert_eq!(fits(one, what), *does, "{one} {what}");
            assert_eq!(begins(one, what), *only_begins, "{one} {what}");
        }
        let accepted = ["host: cpus", "lock", "host: /work: how much*", "network: 127.0.0.1:5432"].map(str::to_owned);
        for what in
            ["host: cpus", "lock: a: whether", "lock", "host: /work: how much space is free", "network: 127.0.0.1:5432"]
        {
            assert!(accepts(&accepted, what), "{what}");
        }
        for what in ["host: uname", "host", "locks: a", "host: cpus: 2", "network: 127.0.0.1:5432: what it answers"] {
            assert!(!accepts(&accepted, what), "{what}");
        }
    }

    /// The engine and the recorder each decide what an accept takes; they must decide the same.
    #[cfg(all(target_os = "linux", any(target_arch = "x86_64", target_arch = "aarch64")))]
    #[test]
    fn the_engine_and_the_recorder_have_the_same_rule() {
        for (one, what, _, _) in CASES {
            assert_eq!(fits(one, what), observer::accept::fits(one, what), "{one} {what}");
            assert_eq!(begins(one, what), observer::accept::begins(one, what), "{one} {what}");
        }
    }
}
