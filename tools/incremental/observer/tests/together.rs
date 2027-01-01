//! Processes that end together with the first one, in a file of their own: with two recorders in one program an orphan of
//! another test would be of this work.

mod common;

use common::Scratch;
use observer::{Settings, Way};

/// Whether the recorder said that a process of the work was still running at its end.
fn lives_on(way: Way, line: &str) -> bool {
    let scratch = Scratch::new("together");
    let settings = Settings { way, ..common::settings(&scratch.at) };
    let (ended, seen) = common::run(&scratch.at, &settings, line);
    assert_eq!(ended, 0, "{line}: {:?}", seen.gaps);
    seen.gaps.iter().any(|gap| gap.contains("still running at its end"))
}

/// The children of this process that have ended and that nobody buried.
fn unburied() -> Vec<i32> {
    let me = std::process::id().to_string();
    let is_unburied = |stat: &str| {
        let mut rest = stat[stat.rfind(')').map_or(0, |at| at + 1)..].split_ascii_whitespace();
        rest.next() == Some("Z") && rest.next() == Some(me.as_str())
    };
    let entries = std::fs::read_dir("/proc").unwrap().flatten();
    let ended =
        entries.filter(|entry| std::fs::read_to_string(entry.path().join("stat")).is_ok_and(|stat| is_unburied(&stat)));
    ended.filter_map(|entry| entry.file_name().to_str()?.parse().ok()).collect()
}

/// The last children of a work can end together with its first process, and are then given to the recorder. It buries them
/// before it says whether a process of the work lives on: on Linux 6.6 one that nobody buried still holds the filter, and on
/// 6.18 it would stay a child of this process.
#[test]
fn what_ends_together_with_the_first_process_does_not_live_on() {
    for (way, rounds) in observer::can_notify().then_some((Way::Notify, 1500)).into_iter().chain([(Way::Trace, 500)]) {
        for round in 0..rounds {
            assert!(!lives_on(way, "true & true & true & true &"), "{way:?}, round {round}");
        }
        assert_eq!(unburied(), Vec::<i32>::new(), "{way:?}: what the recorder was given is buried");
        assert!(lives_on(way, "sleep 1 > /dev/null 2>&1 &"), "{way:?}: a process that runs on is seen");
    }
}
