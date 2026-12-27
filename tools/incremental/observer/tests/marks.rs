//! That a process which does one unit at a time can say which use is whose, and that nothing is guessed where it cannot.
//!
//! Nobody had tried this before, so each case here is one way in which a worker can be awkward.

mod common;

use common::{Lists, Scratch, Worker, files, settings};
use observer::Settings;
use std::path::PathBuf;

/// The toy worker, which `cargo` builds beside the tests.
fn worker() -> PathBuf {
    let mut at = std::env::current_exe().expect("this test");
    at.pop();
    if at.ends_with("deps") {
        at.pop();
    }
    at.join("toy-worker")
}

/// A scratch directory with three files to read, and marks in it.
fn ready(name: &str) -> (Scratch, Settings) {
    let scratch = Scratch::new(name);
    for (name, what) in [("a.txt", "a\n"), ("b.txt", "b\n"), ("c.txt", "c\n")] {
        scratch.write(name, what);
    }
    let mut settings = settings(&scratch.at);
    settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
    settings.mark = Some(scratch.at.join("marks"));
    (scratch, settings)
}

fn start(settings: &Settings, root: &std::path::Path) -> Worker {
    Worker::start(&[worker().to_str().expect("its path")], root, settings)
}

#[test]
fn what_a_unit_used_between_its_marks_is_its_own() {
    let (scratch, settings) = ready("one-at-a-time");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "read a.txt", "end one", "begin two", "read b.txt", "end two"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[]);
    let one_all = lists.all(&one);
    let two = worker.watched.seen("two", &[]);
    let two_all = lists.all(&two);
    assert_eq!(one.gaps, Vec::<String>::new());
    assert_eq!(two.gaps, Vec::<String>::new());
    assert_eq!(files(&one.asked), vec!["a.txt".to_owned()]);
    assert_eq!(files(&two.asked), vec!["b.txt".to_owned()]);
    // What the worker read before the first mark is shared, and counts for both.
    let shared = files(&one_all);
    assert!(shared.iter().any(|path| path.contains("toy-worker")), "{shared:?}");
    assert!(!files(&two_all).contains(&"a.txt".to_owned()), "{:?}", files(&two_all));
    worker.end();
}

#[test]
fn a_unit_whose_end_mark_is_missing_has_no_record() {
    let (scratch, settings) = ready("no-end");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "read a.txt"] {
        worker.ask(order);
    }
    let one = worker.watched.seen("one", &[]);
    assert!(one.gaps.iter().any(|gap| gap.contains("end mark")), "{:?}", one.gaps);
    worker.end();
}

#[test]
fn a_unit_that_never_marked_itself_has_no_record_where_others_did() {
    let (scratch, settings) = ready("no-begin");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "read a.txt", "end one"] {
        worker.ask(order);
    }
    let two = worker.watched.seen("two", &[]);
    assert!(two.gaps.iter().any(|gap| gap.contains("begin mark")), "{:?}", two.gaps);
    worker.end();
}

#[test]
fn two_units_at_once_in_one_process_share_everything_and_guess_nothing() {
    let (scratch, settings) = ready("two-at-once");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "begin two", "read a.txt", "end one", "read b.txt", "end two"] {
        worker.ask(order);
    }
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[]);
    let one_all = lists.all(&one);
    let two = worker.watched.seen("two", &[]);
    let two_all = lists.all(&two);
    // a.txt was read while both were open, so it is shared and counts for both. b.txt was read when only `two` was open.
    assert!(!files(&one.asked).contains(&"a.txt".to_owned()), "{:?}", files(&one.asked));
    assert!(files(&one_all).contains(&"a.txt".to_owned()), "{:?}", files(&one_all));
    assert!(files(&two_all).contains(&"a.txt".to_owned()), "{:?}", files(&two_all));
    assert_eq!(files(&two.asked), vec!["b.txt".to_owned()]);
    assert_eq!(one.gaps, Vec::<String>::new());
    worker.end();
}

#[test]
fn a_process_that_outlives_its_unit_is_named_and_its_unit_has_no_record() {
    let (scratch, settings) = ready("child-over");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "child c.txt", "end one", "wait"] {
        worker.ask(order);
    }
    let one = worker.watched.seen("one", &[]);
    assert!(one.gaps.iter().any(|gap| gap.contains("left the process")), "{:?}", one.gaps);
    worker.end();
}

#[test]
fn what_a_thread_reads_after_the_end_mark_is_shared_and_not_the_units() {
    let (scratch, settings) = ready("thread-over");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "thread c.txt", "end one", "wait", "begin two", "read b.txt", "end two"] {
        worker.ask(order);
    }
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[]);
    let _one_all = lists.all(&one);
    let two = worker.watched.seen("two", &[]);
    let two_all = lists.all(&two);
    // The thread read c.txt after the end mark: that is in no span, so it is shared and counts for the units after it.
    assert!(!files(&one.asked).contains(&"c.txt".to_owned()), "{:?}", files(&one.asked));
    assert!(files(&two_all).contains(&"c.txt".to_owned()), "{:?}", files(&two_all));
    worker.end();
}

#[test]
fn a_shared_list_counts_for_every_unit_that_came_after_it() {
    let (scratch, settings) = ready("shared-order");
    let mut worker = start(&settings, &scratch.at);
    for order in ["read a.txt", "begin one", "read b.txt", "end one"] {
        worker.ask(order);
    }
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[]);
    let one_all = lists.all(&one);
    assert!(!one.names.is_empty(), "a unit names every shared list up to its end");
    assert!(files(&one_all).contains(&"a.txt".to_owned()), "{:?}", files(&one_all));
    worker.ask("read c.txt");
    worker.ask("begin two");
    worker.ask("end two");
    let two = worker.watched.seen("two", &[]);
    let two_all = lists.all(&two);
    assert!(two_all.iter().any(|(ask, _)| *ask == observer::Ask::File("c.txt".to_owned())), "{:?}", files(&two_all));
    assert!(two.names.len() > one.names.len(), "a later unit names more lists: {:?} {:?}", one.names, two.names);
    worker.end();
}

#[test]
fn what_one_unit_made_is_an_input_of_the_next() {
    let (scratch, settings) = ready("made-by-another");
    let mut worker = start(&settings, &scratch.at);
    // `one` starts a shell that makes a file; `two` reads it. For `one` it is its own result and no input; for `two` it is
    // an input like any other, since a change to it changes what `two` does.
    for order in ["begin one", "make out.txt", "end one", "begin two", "read out.txt", "end two"] {
        worker.ask(order);
    }
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[]);
    let _ = lists.all(&one);
    let two = worker.watched.seen("two", &[]);
    assert!(files(&lists.all(&two)).contains(&"out.txt".to_owned()), "{:?}", files(&two.asked));
    worker.end();
}

#[test]
fn what_was_shared_and_one_unit_changed_is_an_input_of_the_next() {
    let (scratch, settings) = ready("changed-by-another");
    let mut worker = start(&settings, &scratch.at);
    for order in ["make s.txt", "begin one", "make s.txt", "end one", "begin two", "read s.txt", "end two"] {
        worker.ask(order);
    }
    let two = worker.watched.seen("two", &[]);
    assert!(files(&two.asked).contains(&"s.txt".to_owned()), "{:?}", files(&two.asked));
    worker.end();
}

#[test]
fn a_client_can_answer_for_what_the_first_process_does_outside_the_units() {
    let orders = ["read a.txt", "begin one", "read b.txt", "end one", "child c.txt", "wait", "begin two", "end two"];
    for accepts in [false, true] {
        let (scratch, mut settings) = ready(if accepts { "apart" } else { "not-apart" });
        if accepts {
            settings.accepted = vec![observer::PLUG_IN.to_owned()];
        }
        let mut worker = start(&settings, &scratch.at);
        for order in orders {
            worker.ask(order);
        }
        let mut lists = Lists::default();
        let one = worker.watched.seen("one", &[]);
        assert_eq!(files(&lists.all(&one)).contains(&"a.txt".to_owned()), !accepts);
        assert!(files(&one.asked).contains(&"b.txt".to_owned()), "what it does in a unit is that unit's");
        let two = lists.all(&worker.watched.seen("two", &[]));
        assert!(files(&two).contains(&"c.txt".to_owned()), "what it starts is still seen: {:?}", files(&two));
        assert_eq!(one.accepted.iter().any(|what| what.starts_with("plug-in: ")), accepts, "{:?}", one.accepted);
        // Then a unit that marks nothing has no record, since what it did could be what the client answers for.
        let three = worker.watched.seen("three", &[]);
        assert!(three.gaps.iter().any(|gap| gap.contains("begin mark")), "{:?}", three.gaps);
        worker.end();
    }
}
