//! That a process which does one unit at a time can say which use is whose, and that nothing is guessed where it cannot.
//!
//! Nobody had tried this before, so each case here is one way in which a worker can be awkward.

mod common;

use common::{Lists, Scratch, Worker, files, settings};
use observer::Settings;
use std::path::PathBuf;

/// The toy worker.
fn worker() -> PathBuf {
    PathBuf::from(env!("CARGO_BIN_EXE_toy-worker"))
}

/// A scratch directory with files to read, and marks in it.
fn ready(name: &str) -> (Scratch, Settings) {
    let scratch = Scratch::new(name);
    for (name, what) in [("a.txt", "a\n"), ("b.txt", "b\n"), ("c.txt", "c\n"), ("d.txt", "d\n")] {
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
    let one = worker.watched.seen("one", &[], &[]);
    let one_all = lists.all(&one);
    let two = worker.watched.seen("two", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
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
    let two = worker.watched.seen("two", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
    let one_all = lists.all(&one);
    let two = worker.watched.seen("two", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
    let _one_all = lists.all(&one);
    let two = worker.watched.seen("two", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
    let one_all = lists.all(&one);
    assert!(!one.names.is_empty(), "a unit names every shared list up to its end");
    assert!(files(&one_all).contains(&"a.txt".to_owned()), "{:?}", files(&one_all));
    worker.ask("read c.txt");
    worker.ask("begin two");
    worker.ask("end two");
    let two = worker.watched.seen("two", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
    let _ = lists.all(&one);
    let two = worker.watched.seen("two", &[], &[]);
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
    let two = worker.watched.seen("two", &[], &[]);
    assert!(files(&two.asked).contains(&"s.txt".to_owned()), "{:?}", files(&two.asked));
    worker.end();
}

/// The order in which a plug-in's own process hands out work: it reads, starts a helper that reads, and starts a worker.
fn hand_out(line: &str, name: &str, accepts: bool) -> (Scratch, Worker) {
    let (scratch, mut settings) = ready(name);
    if accepts {
        settings.accepted = vec![observer::PLUG_IN.to_owned()];
    }
    let line = line.replace("WORKER", worker().to_str().expect("its path"));
    let worker = Worker::start(&["/bin/sh", "-c", &line], &scratch.at, &settings);
    (scratch, worker)
}

#[test]
fn what_other_programs_do_outside_the_units_counts_unless_the_client_answers_for_it() {
    for accepts in [false, true] {
        let name = if accepts { "family" } else { "no-family" };
        let (_scratch, mut worker) = hand_out("read x < a.txt; cat b.txt > /dev/null; WORKER; true", name, accepts);
        for order in ["read c.txt", "begin one", "read d.txt", "end one"] {
            worker.ask(order);
        }
        let mut lists = Lists::default();
        let one = worker.watched.seen("one", &[], &[]);
        let used = files(&lists.all(&one));
        for (file, counts) in [("a.txt", !accepts), ("b.txt", !accepts), ("c.txt", true), ("d.txt", true)] {
            assert_eq!(used.contains(&file.to_owned()), counts, "{file}, accepts {accepts}: {used:?}");
        }
        assert_eq!(one.accepted.iter().any(|what| what.starts_with("plug-in: ")), accepts, "{:?}", one.accepted);
        assert_eq!(one.gaps, Vec::<String>::new());
        // Then a unit that nobody marked has no record, since it can have been done by a process that is left out.
        let two = worker.watched.seen("two", &[], &[]);
        assert!(two.gaps.iter().any(|gap| gap.contains("begin mark")), "{:?}", two.gaps);
        worker.end();
    }
}

#[test]
fn a_worker_that_was_only_forked_has_what_its_parent_read() {
    // The shell reads a.txt, and forks itself for the part in brackets, which marks the unit with a look of its own.
    let line = "read x < a.txt; (test -e $INCREMENTAL_MARK/begin/one; read y < b.txt; test -e $INCREMENTAL_MARK/end/one); \
                echo ok; read stop";
    let (_scratch, mut worker) = hand_out(line, "forked", true);
    assert_eq!(worker.hear(), "ok");
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[], &[]);
    let used = files(&lists.all(&one));
    assert!(used.contains(&"a.txt".to_owned()) && used.contains(&"b.txt".to_owned()), "{used:?}");
    assert_eq!(one.gaps, Vec::<String>::new());
    worker.end();
}

#[test]
fn a_child_that_makes_no_call_of_its_own_is_found_when_it_outlives_the_unit() {
    // The part in brackets only waits for its input: it opens nothing and starts nothing.
    let line = "exec 3<&0; test -e $INCREMENTAL_MARK/begin/one; (read stop <&3) & test -e $INCREMENTAL_MARK/end/one; echo ok; wait";
    let (_scratch, mut worker) = hand_out(line, "silent", false);
    assert_eq!(worker.hear(), "ok");
    let one = worker.watched.seen("one", &[], &[]);
    assert!(one.gaps.iter().any(|gap| gap.contains("left the process")), "{:?}", one.gaps);
    worker.end();
}

#[test]
fn a_gap_about_a_path_that_the_client_answers_for_is_none() {
    let (scratch, settings) = ready("parts");
    scratch.write("tool/lock", "");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "lock tool/lock", "end one"] {
        worker.ask(order);
    }
    let one = worker.watched.seen("one", &[], &[]);
    assert!(one.gaps.iter().any(|gap| gap.starts_with("lock: ")), "{:?}", one.gaps);
    let one = worker.watched.seen("one", &[], &[scratch.at.join("tool")]);
    assert_eq!(one.gaps, Vec::<String>::new());
    worker.end();
}

#[test]
fn a_server_of_the_plug_in_is_as_a_pipe_from_it_and_one_of_another_unit_is_a_gap() {
    // The plug-in's own process starts a worker that serves, and another one that does the units and calls it.
    let line = "(sleep 0.2; echo serve theirs; sleep 3) | WORKER > /dev/null & \
                while ! test -S theirs; do sleep 0.02; done; WORKER; true";
    for accepts in [false, true] {
        let (_scratch, mut worker) = hand_out(line, if accepts { "server" } else { "server-strict" }, accepts);
        for order in ["begin one", "call theirs", "serve ours", "end one", "begin two", "call ours", "end two"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let one = worker.watched.seen("one", &[], &[]);
        assert_eq!(one.gaps, Vec::<String>::new());
        let named = one.accepted.iter().any(|what| what.contains("a program that the plug-in started, at unix"));
        assert_eq!(named, accepts, "{:?}", one.accepted);
        assert!(!files(&one.asked).contains(&"theirs".to_owned()), "its name says nothing: {:?}", files(&one.asked));
        let two = worker.watched.seen("two", &[], &[]);
        assert!(two.gaps.iter().any(|gap| gap.contains("another unit of this process started it")), "{:?}", two.gaps);
        worker.end();
    }
}
