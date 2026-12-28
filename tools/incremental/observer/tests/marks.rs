//! That a process which does one unit at a time can say which use is whose, and that nothing is guessed where it cannot.
//!
//! Nobody had tried this before, so each case here is one way in which a worker can be awkward.

mod common;

use common::{Lists, Scratch, Worker, asked, files, settings};
use observer::{Ask, Fact, Got, Seen, Settings, answer};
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
    let one = worker.watched.seen("one", &[], &[], &[]);
    let one_all = lists.all(&one);
    let two = worker.watched.seen("two", &[], &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[], &[]);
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
    let two = worker.watched.seen("two", &[], &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[], &[]);
    let one_all = lists.all(&one);
    let two = worker.watched.seen("two", &[], &[], &[]);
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
    // The first thread of this one has ended, and another one goes on.
    let starts = format!("starts {} alone answers", env!("CARGO_BIN_EXE_odd"));
    for order in ["begin two", &starts, "ask a.txt", "end two"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    for unit in ["one", "two"] {
        let gaps = worker.watched.seen(unit, &[], &[], &[]).gaps;
        assert!(gaps.iter().any(|gap| gap.contains("left the process")), "{unit}: {gaps:?}");
    }
    worker.end();
}

#[test]
fn what_a_thread_reads_after_the_end_mark_is_shared_and_not_the_units() {
    let (scratch, settings) = ready("thread-over");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "thread c.txt", "end one"] {
        worker.ask(order);
    }
    // As the engine does: it takes what a unit used as soon as it hears that the unit ended.
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[], &[], &[]);
    let one_all = lists.all(&one);
    for order in ["wait", "begin two", "read b.txt", "end two"] {
        worker.ask(order);
    }
    assert!(!files(&one_all).contains(&"c.txt".to_owned()), "what comes after the end is not in it: {one_all:?}");
    let two = worker.watched.seen("two", &[], &[], &[]);
    let two_all = lists.all(&two);
    // The thread read c.txt after the end mark: that is in no span, so it is shared and counts for the units after it.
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
    let one = worker.watched.seen("one", &[], &[], &[]);
    let one_all = lists.all(&one);
    assert!(!one.names.is_empty(), "a unit names every shared list up to its end");
    assert!(files(&one_all).contains(&"a.txt".to_owned()), "{:?}", files(&one_all));
    worker.ask("read c.txt");
    worker.ask("begin two");
    worker.ask("end two");
    let two = worker.watched.seen("two", &[], &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[], &[]);
    let _ = lists.all(&one);
    let two = worker.watched.seen("two", &[], &[], &[]);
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
    let two = worker.watched.seen("two", &[], &[], &[]);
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
        let one = worker.watched.seen("one", &[], &[], &[]);
        let used = files(&lists.all(&one));
        for (file, counts) in [("a.txt", !accepts), ("b.txt", !accepts), ("c.txt", true), ("d.txt", true)] {
            assert_eq!(used.contains(&file.to_owned()), counts, "{file}, accepts {accepts}: {used:?}");
        }
        assert_eq!(one.accepted.iter().any(|what| what.starts_with("plug-in: ")), accepts, "{:?}", one.accepted);
        assert_eq!(one.gaps, Vec::<String>::new());
        // Then a unit that nobody marked has no record, since it can have been done by a process that is left out.
        let two = worker.watched.seen("two", &[], &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[], &[]);
    assert!(one.gaps.iter().any(|gap| gap.starts_with("lock: ")), "{:?}", one.gaps);
    let one = worker.watched.seen("one", &[], &[scratch.at.join("tool")], &[]);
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
        let one = worker.watched.seen("one", &[], &[], &[]);
        assert_eq!(one.gaps, Vec::<String>::new());
        let named = one.accepted.iter().any(|what| what.contains("a program that the plug-in started, at unix"));
        assert_eq!(named, accepts, "{:?}", one.accepted);
        assert!(!files(&one.asked).contains(&"theirs".to_owned()), "its name says nothing: {:?}", files(&one.asked));
        let two = worker.watched.seen("two", &[], &[], &[]);
        assert!(two.gaps.iter().any(|gap| gap.contains("another unit of this process started it")), "{:?}", two.gaps);
        worker.end();
    }
}

#[test]
fn a_listing_has_what_an_earlier_unit_made_or_took_away_before_it() {
    let (scratch, settings) = ready("listed-later");
    scratch.write("dir/a", "");
    scratch.write("dir/b", "");
    let mut worker = start(&settings, &scratch.at);
    let orders =
        ["begin one", "list dir", "make dir/made", "take dir/a", "end one", "begin two", "list dir", "end two"];
    for order in orders {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let list = |names: &[&str]| {
        let names: Vec<_> = names.iter().map(|name| (name.as_bytes().to_vec(), libc::S_IFREG)).collect();
        Got::Found(answer::list(&names))
    };
    let one = worker.watched.seen("one", &[], &[], &[]);
    let ask = Ask::Dir("dir".to_owned(), vec!["a".to_owned(), "made".to_owned()]);
    assert_eq!(asked(&one.asked, &ask), Some(list(&["b"])), "{:?}", one.asked);
    assert!(files(&one.asked).contains(&"dir/a".to_owned()), "what it took away has its own question: {:?}", one.asked);
    let two = worker.watched.seen("two", &[], &[], &[]);
    let ask = Ask::Dir("dir".to_owned(), Vec::new());
    assert_eq!(asked(&two.asked, &ask), Some(list(&["b", "made"])), "it saw what `one` left there");
    assert_eq!((one.gaps, two.gaps), (Vec::new(), Vec::new()));
    worker.end();
}

#[test]
fn a_unit_asks_for_what_is_in_a_directory_that_belongs_to_no_unit() {
    let (scratch, settings) = ready("in-shared");
    let mut worker = start(&settings, &scratch.at);
    // The process makes `out` for all units. `one` puts a file there; `two` lists it, and looks for one that is not there.
    let orders = ["dir out", "begin one", "make out/a", "end one", "begin two", "list out", "read out/none", "end two"];
    for order in orders {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let two = worker.watched.seen("two", &[], &[], &[]);
    let names = answer::list(&[(b"a".to_vec(), libc::S_IFREG)]);
    assert_eq!(asked(&two.asked, &Ask::Dir("out".to_owned(), Vec::new())), Some(Got::Found(names)), "{:?}", two.asked);
    assert_eq!(asked(&two.asked, &Ask::File("out/none".to_owned())), Some(Got::Absent), "{:?}", two.asked);
    worker.end();
}

#[test]
fn a_change_by_somebody_else_counts_for_the_unit_that_saw_the_old_answer() {
    let (scratch, settings) = ready("outsider");
    scratch.write("dir/a", "");
    // Older than one tick of the clock.
    std::thread::sleep(std::time::Duration::from_millis(50));
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "read a.txt", "list dir"] {
        worker.ask(order);
    }
    // Neither process of the work does this.
    scratch.write("a.txt", "other");
    scratch.write("dir/b", "");
    for order in ["end one", "begin two", "read a.txt", "list dir", "end two"] {
        worker.ask(order);
    }
    let one = worker.watched.seen("one", &[], &[], &[]);
    assert_eq!(one.gaps.iter().filter(|gap| gap.starts_with("moved: ")).count(), 2, "{:?}", one.gaps);
    let two = worker.watched.seen("two", &[], &[], &[]);
    assert_eq!(two.gaps, Vec::<String>::new(), "it saw only what is there now");
    assert_eq!(asked(&two.asked, &Ask::File("a.txt".to_owned())), Some(Got::Found(answer::digest(b"other"))));
    worker.end();
}

#[test]
fn what_is_shared_and_read_again_after_a_change_has_both_answers() {
    let (scratch, settings) = ready("shared-again");
    std::thread::sleep(std::time::Duration::from_millis(50));
    let mut worker = start(&settings, &scratch.at);
    let mut lists = Lists::default();
    for order in ["read a.txt", "begin one", "end one"] {
        worker.ask(order);
    }
    lists.all(&worker.watched.seen("one", &[], &[], &[]));
    scratch.write("a.txt", "other");
    for order in ["read a.txt", "begin two", "end two"] {
        worker.ask(order);
    }
    // So a record of `two` never holds, whichever of the two is there.
    let two = lists.all(&worker.watched.seen("two", &[], &[], &[]));
    let ask = Ask::File("a.txt".to_owned());
    let got: Vec<&Got> = two.iter().filter(|(one, _)| *one == ask).map(|(_, got)| got).collect();
    assert_eq!(got.len(), 2, "{got:?}");
    assert_ne!(got[0], got[1]);
    worker.end();
}

#[test]
fn what_moved_and_is_accepted_by_its_name_is_no_question() {
    for (accepted, is_question, is_whole) in
        [("moved: /proc/uptime", false, true), ("moved", true, true), ("host", true, false)]
    {
        let (scratch, mut settings) = ready(&format!("accepted-{}", accepted.len()));
        settings.accepted = vec![accepted.to_owned()];
        let mut worker = start(&settings, &scratch.at);
        for order in ["begin one", "read /proc/uptime", "wait", "end one"] {
            worker.ask(order);
        }
        let one = worker.watched.seen("one", &[], &[], &[]);
        let ask = Ask::File("/proc/uptime".to_owned());
        assert_eq!(asked(&one.asked, &ask).is_some(), is_question, "{accepted}: {:?}", one.asked);
        assert_eq!(one.gaps.is_empty(), is_whole, "{accepted}: {:?}", one.gaps);
        assert_eq!(one.accepted.iter().any(|what| what.starts_with("moved: /proc/uptime")), is_whole, "{accepted}");
        worker.end();
    }
}

#[test]
fn a_file_that_the_client_does_not_want_compared_is_named_as_in_the_record() {
    let (scratch, mut settings) = ready("not-compared");
    // A path, and not the start of one: `b` is not `b.txt`.
    settings.accepted = ["file: a.txt", "file: b", "file: /proc/self/cgroup"].map(str::to_owned).to_vec();
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "read a.txt", "read b.txt", "read /proc/self/cgroup", "end one"] {
        worker.ask(order);
    }
    let one = worker.watched.seen("one", &[], &[], &[]);
    assert_eq!(files(&one.asked), ["b.txt"]);
    // No name of the scratch directory: the record holds where the project is at another place.
    let accepted: Vec<&str> = one.accepted.iter().map(String::as_str).collect();
    assert_eq!(accepted, ["file: /proc/self/cgroup", "file: a.txt"]);
    assert_eq!(one.gaps, Vec::<String>::new());
    worker.end();
}

#[test]
fn a_unit_that_lists_the_directory_that_it_made_for_its_result_has_a_question_for_the_others_there() {
    let (scratch, settings) = ready("own-result-dir");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "read out", "dir out", "make out/a", "list out", "end one"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let one = worker.watched.seen("one", &[scratch.at.join("out/a")], &[], &[]);
    // Its result is there after the run, so that `out` was absent is no question. What anybody else puts there is one.
    assert!(!files(&one.asked).contains(&"out".to_owned()), "{:?}", one.asked);
    let ask = Ask::Others("out".to_owned(), vec!["a".to_owned()]);
    assert_eq!(asked(&one.asked, &ask), Some(Got::Found(answer::list(&[]))), "{:?}", one.asked);
    worker.end();
}

#[test]
fn what_others_have_beside_the_own_is_nothing_where_nothing_is() {
    let scratch = Scratch::new("others");
    let ask = |path: &str| answer::now(&Ask::Others(scratch.at.join(path).display().to_string(), vec!["a".to_owned()]));
    let nobody = Got::Found(answer::list(&[]));
    assert_eq!(ask("out"), nobody);
    scratch.write("out/a", "");
    assert_eq!(ask("out"), nobody);
    scratch.write("out/b", "");
    assert_eq!(ask("out"), Got::Found(answer::list(&[(b"b".to_vec(), libc::S_IFREG)])));
    // A file is there, or on the way there: that is no empty directory.
    assert_eq!((ask("out/a"), ask("out/a/x")), (Got::Absent, Got::Absent));
}

/// A helper that is asked over a pipe tells `two` what it read for `one`.
fn asks_a_helper(orders: &[&str], name: &str) {
    let (scratch, settings) = ready(name);
    let mut worker = start(&settings, &scratch.at);
    for order in orders {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[], &[], &[]);
    assert!(files(&lists.all(&one)).contains(&"a.txt".to_owned()), "{:?}", one.asked);
    let two = worker.watched.seen("two", &[], &[], &[]);
    assert!(files(&lists.all(&two)).contains(&"a.txt".to_owned()), "{name}: `two` got what was in a.txt");
    worker.end();
}

#[test]
fn what_a_helper_read_for_one_unit_counts_for_the_next() {
    asks_a_helper(
        &["helper", "begin one", "ask a.txt", "end one", "begin two", "ask b.txt", "end two"],
        "helper-before",
    );
    asks_a_helper(
        &["begin one", "helper", "ask a.txt", "end one", "begin two", "ask b.txt", "end two"],
        "helper-by-one",
    );
    asks_a_helper(
        &["begin one", "begin two", "helper", "ask a.txt", "end one", "ask b.txt", "end two"],
        "helper-while-two",
    );
    // The first thread of this one has ended, and another one goes on.
    let starts = format!("starts {} alone answers", env!("CARGO_BIN_EXE_odd"));
    asks_a_helper(
        &[&starts, "begin one", "ask a.txt", "end one", "begin two", "ask b.txt", "end two"],
        "helper-without-its-first-thread",
    );
}

#[test]
fn a_helper_that_was_started_while_two_units_were_open_is_found_at_both_ends() {
    let (scratch, settings) = ready("two-open-helper");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "begin two", "helper", "end one", "end two"] {
        worker.ask(order);
    }
    for unit in ["one", "two"] {
        let seen = worker.watched.seen(unit, &[], &[], &[]);
        assert!(seen.gaps.iter().any(|gap| gap.contains("left the process")), "{unit}: {:?}", seen.gaps);
    }
    worker.end();
}

#[test]
fn eight_programs_side_by_side_are_eight_spans() {
    let unit = "/bin/sh -c 'test -e $INCREMENTAL_MARK/begin/u$0; read x < f$0; sleep 0.1; read x < g$0; \
                test -e $INCREMENTAL_MARK/end/u$0'";
    let line = format!("for n in 1 2 3 4 5 6 7 8; do {unit} $n & done; wait; echo ok; read stop");
    for accepts in [false, true] {
        let (scratch, mut worker) =
            hand_out("read x < a.txt; WORKER", if accepts { "eight-warm-family" } else { "eight-warm" }, accepts);
        drop(worker.ask("read a.txt"));
        worker.end();
        for n in 1..=8 {
            scratch.write(&format!("f{n}"), "f\n");
            scratch.write(&format!("g{n}"), "g\n");
        }
        let mut settings = settings(&scratch.at);
        settings.variables = vec!["PATH".to_owned()];
        settings.mark = Some(scratch.at.join("marks"));
        if accepts {
            settings.accepted = vec![observer::PLUG_IN.to_owned()];
        }
        let mut worker = Worker::start(&["/bin/sh", "-c", &line], &scratch.at, &settings);
        assert_eq!(worker.hear(), "ok");
        let mut lists = Lists::default();
        for n in 1..=8 {
            let seen = worker.watched.seen(&format!("u{n}"), &[], &[], &[]);
            assert_eq!(seen.gaps, Vec::<String>::new());
            assert_eq!(
                files(&seen.asked).iter().filter(|path| !path.starts_with('/')).collect::<Vec<_>>(),
                [&format!("f{n}"), &format!("g{n}")]
            );
            let all = files(&lists.all(&seen));
            let others = (1..=8).filter(|other| *other != n && all.contains(&format!("f{other}")));
            assert_eq!(others.count(), 0, "u{n}: {all:?}");
            assert_eq!(seen.gaps, Vec::<String>::new());
        }
        worker.end();
    }
}

#[test]
fn a_program_that_the_kernel_refused_changes_no_family() {
    let (scratch, mut settings) = ready("refused-exec");
    settings.accepted = vec![observer::PLUG_IN.to_owned()];
    let none = scratch.write("none", "\x7fELF and nothing more");
    std::fs::set_permissions(&none, std::os::unix::fs::PermissionsExt::from_mode(0o755)).expect("its mode");
    let mut worker = start(&settings, &scratch.at);
    for order in ["read a.txt", "refused one"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    // The process that did the unit still has the memory of the one that read a.txt.
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[], &[], &[]);
    let used = files(&lists.all(&one));
    assert!(used.contains(&"a.txt".to_owned()) && used.contains(&"b.txt".to_owned()), "{used:?} {:?}", one.gaps);
    worker.end();
}

#[test]
fn marks_by_another_program_than_the_worker_leave_no_record_that_may_be_used() {
    let line = "/usr/bin/test -e $INCREMENTAL_MARK/begin/one; read y < b.txt; /usr/bin/test -e $INCREMENTAL_MARK/end/one; echo ok; read stop";
    for accepts in [false, true] {
        let (_scratch, mut worker) = hand_out(line, if accepts { "split-family" } else { "split" }, accepts);
        assert_eq!(worker.hear(), "ok");
        let mut lists = Lists::default();
        let one = worker.watched.seen("one", &[], &[], &[]);
        assert_eq!(one.gaps.iter().any(|gap| gap.contains("two processes")), accepts, "{:?}", one.gaps);
        // Without families what is outside the marks counts for each unit, so nothing is lost.
        assert!(accepts || files(&lists.all(&one)).contains(&"b.txt".to_owned()));
        worker.end();
    }
}

#[test]
fn a_descriptor_that_the_client_left_open_by_accident_does_not_reach_the_work() {
    let (scratch, settings) = ready("left-open");
    let at = scratch.write("left.txt", "left");
    let at = std::ffi::CString::new(at.into_os_string().into_encoded_bytes()).expect("a path");
    // Without O_CLOEXEC, so every program that this one starts has it.
    let left = unsafe { libc::open(at.as_ptr(), libc::O_RDONLY) };
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "list /proc/self/fd", &format!("read /proc/self/fd/{left}"), "end one"] {
        worker.ask(order);
    }
    unsafe { libc::close(left) };
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[], &[], &[]);
    let used = files(&lists.all(&one));
    assert!(!used.contains(&"left.txt".to_owned()), "{used:?}");
    assert_eq!(one.gaps, Vec::<String>::new());
    worker.end();
}

#[test]
fn a_program_and_what_it_read_before_its_first_mark_count_for_its_units() {
    // A dynamic program, unlike the toy worker: the kernel opens its loader before it runs.
    let unit = "read x < a.txt; test -e $INCREMENTAL_MARK/begin/one; read y < b.txt; test -e $INCREMENTAL_MARK/end/one; \
                echo ok; read stop";
    let line = format!("read z < c.txt; /bin/bash -c '{unit}'; true");
    for accepts in [false, true] {
        let (_scratch, mut worker) = hand_out(&line, if accepts { "dynamic-family" } else { "dynamic" }, accepts);
        assert_eq!(worker.hear(), "ok");
        let mut lists = Lists::default();
        let one = worker.watched.seen("one", &[], &[], &[]);
        let used = files(&lists.all(&one));
        for (file, counts) in [("a.txt", true), ("b.txt", true), ("/bin/bash", true), ("c.txt", !accepts)] {
            assert_eq!(used.contains(&file.to_owned()), counts, "{file}, accepts {accepts}: {used:?}");
        }
        assert!(used.iter().any(|path| path.contains("ld-linux")), "its loader: {used:?}");
        worker.end();
    }
}

#[test]
fn a_unit_that_is_done_twice_has_what_it_used_both_times() {
    let (scratch, settings) = ready("twice");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "read a.txt", "end one", "begin one", "read b.txt", "end one"] {
        worker.ask(order);
    }
    let one = worker.watched.seen("one", &[], &[], &[]);
    assert_eq!(files(&one.asked), ["a.txt", "b.txt"]);
    assert_eq!(one.gaps, Vec::<String>::new());
    worker.end();
}

/// Does these orders, and gives what the record of a unit says of these files, which its program uses to start.
fn started(name: &str, orders: &[&str], unit: &str, starts: &[&str]) -> (Seen, Vec<Fact>) {
    let (scratch, settings) = ready(name);
    std::fs::copy("/bin/true", scratch.at.join("prog")).expect("a program");
    std::os::unix::fs::symlink("a.txt", scratch.at.join("link")).expect("a link");
    std::fs::hard_link(scratch.at.join("a.txt"), scratch.at.join("other")).expect("another name");
    scratch.write("tool/x", "x\n");
    scratch.write("tool/y", "y\n");
    let mut worker = start(&settings, &scratch.at);
    for order in orders {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let starts: Vec<PathBuf> = starts.iter().map(|path| scratch.at.join(path)).collect();
    let mut lists = Lists::default();
    let seen = worker.watched.seen(unit, &[], &[], &starts);
    let all = lists.all(&seen);
    worker.end();
    (seen, all)
}

#[test]
fn a_file_is_only_of_the_start_where_no_use_of_it_comes_after_the_look() {
    let all = ["a.txt", "b.txt", "prog"];
    let cases: &[(&str, &[&str], &[&str])] = &[
        ("used before it only", &["begin one", "read a.txt", "ready one", "end one"], &["a.txt"]),
        ("the look never came", &["begin one", "read a.txt", "end one"], &[]),
        ("read again", &["begin one", "read a.txt", "read b.txt", "ready one", "read a.txt", "end one"], &["b.txt"]),
        ("read after it only", &["begin one", "ready one", "read a.txt", "end one"], &[]),
        ("only the first look counts", &["begin one", "ready one", "read a.txt", "ready one", "end one"], &[]),
        ("the program runs once more", &["begin one", "run ./prog", "ready one", "run ./prog", "end one"], &[]),
        ("it is open", &["begin one", "hold a.txt", "ready one", "end one"], &[]),
        ("it was open", &["begin one", "hold a.txt", "let-go", "ready one", "end one"], &["a.txt"]),
        ("a file is open under another name", &["begin one", "read a.txt", "hold other", "ready one", "end one"], &[]),
        ("a listing after it", &["begin one", "read a.txt", "ready one", "list .", "end one"], &["a.txt"]),
        ("opened to be locked", &["begin one", "read a.txt", "ready one", "lock a.txt", "end one"], &[]),
        // What the process used before the unit began is the start of the process.
        ("used before the unit", &["read a.txt", "begin one", "ready one", "end one"], &["a.txt"]),
        ("the look of another unit", &["begin one", "read a.txt", "ready two", "end one"], &[]),
        ("a look before the begin", &["ready one", "begin one", "read a.txt", "end one"], &[]),
        (
            "the unit once more",
            &["begin one", "read a.txt", "ready one", "begin one", "ready one", "end one"],
            &["a.txt"],
        ),
        (
            "the unit once more, after a use of the first time",
            &["begin one", "ready one", "read a.txt", "begin one", "ready one", "end one"],
            &[],
        ),
    ];
    for (name, orders, wants) in cases {
        let (seen, _) = started("of-the-start", orders, "one", &all);
        assert_eq!(seen.at_start, *wants, "{name}");
        assert_eq!(seen.gaps.iter().filter(|gap| !gap.starts_with("lock: ")).count(), 0, "{name}: {:?}", seen.gaps);
    }
}

/// It can be read from then on with no call that stops.
#[test]
fn a_file_that_somebody_still_holds_at_the_look_is_not_of_the_start() {
    let own = "/proc/self/cgroup";
    let cases: &[(&str, &[&str], &[&str])] = &[
        ("nobody holds it", &["read a.txt", "read /proc/self/cgroup", "ready one"], &[own, "a.txt"]),
        ("it is mapped", &["map a.txt", "ready one"], &[]),
        ("it is on its way over a socket", &["send a.txt", "ready one"], &[]),
        ("an orphan has it open", &["orphan a.txt", "ready one", "orphan-ends"], &[]),
        ("an orphan had it open", &["orphan a.txt", "orphan-ends", "ready one"], &["a.txt"]),
        ("a thread has it open in a table of its own", &["apart a.txt", "ready one"], &[]),
        // The kernel makes it up for each process, so it is another file for the recorder.
        ("a file of /proc is open", &["read a.txt", "hold /proc/self/cgroup", "ready one"], &["a.txt"]),
        ("the same in another file of it", &["read /proc/self/cgroup", "hold /proc/self/mountinfo", "ready one"], &[]),
    ];
    for (name, orders, wants) in cases {
        let orders = [&["begin one"], *orders, &["end one"]].concat();
        let (seen, _) = started("held", &orders, "one", &["a.txt", own]);
        assert_eq!(seen.at_start, *wants, "{name}");
        assert_eq!(seen.gaps, Vec::<String>::new(), "{name}");
    }
}

/// A process above the unit can read it and answer over a pipe. Only where the client answers for that, it counts for nothing.
#[test]
fn a_file_that_a_process_above_the_unit_holds_is_of_the_start_only_where_the_client_answers_for_that_process() {
    let unit = "test -e $INCREMENTAL_MARK/begin/one; read x < a.txt; test -e $INCREMENTAL_MARK/ready/one; \
                test -e $INCREMENTAL_MARK/end/one";
    for (above, accepts, wants) in [
        ("exec 7< a.txt", false, &[][..]),
        ("exec 7< a.txt", true, &["a.txt"]),
        ("exec 7< a.txt 7<&-", false, &["a.txt"]),
    ] {
        let line = format!("{above}; /bin/sh -c '{unit}' 7<&-; echo ok; read stop");
        let (scratch, mut worker) = hand_out(&line, "above", accepts);
        assert_eq!(worker.hear(), "ok");
        let seen = worker.watched.seen("one", &[], &[], &[scratch.at.join("a.txt")]);
        assert_eq!(seen.at_start, wants, "{above}, accepts {accepts}");
        worker.end();
    }
}

/// A shell has a handler after which the kernel does not make a call again, and a program that it becomes has not.
#[test]
fn a_call_that_the_kernel_makes_again_is_no_gap_in_a_program_that_a_shell_started() {
    for accepted in [vec![], vec![observer::PLUG_IN.to_owned()]] {
        let (scratch, mut settings) = ready("from-a-shell");
        settings.accepted = accepted;
        let lose = format!("{} lose usr1 again '' said", env!("CARGO_BIN_EXE_odd"));
        // The shell has a handler, and so has each process that it forks until that becomes another program.
        script(&scratch, "shell", &format!("(exec /bin/true)\nexec {lose}"));
        // And a thread of the old program makes calls until the new one is there.
        script(&scratch, "beside", &format!("exec {} beside {lose}", env!("CARGO_BIN_EXE_odd")));
        let mut worker = start(&settings, &scratch.at);
        for by in ["shell", "beside"] {
            for order in ["begin one", &format!("run ./{by}"), "end one"] {
                assert_eq!(worker.ask(order), "ok", "{order}");
            }
            assert_eq!(std::fs::read_to_string(scratch.at.join("said")).unwrap(), "", "no call was ended for good");
            let gaps = worker.watched.seen("one", &[], &[], &[]).gaps;
            assert_eq!(gaps, Vec::<String>::new(), "{by}, {:?}", settings.accepted);
        }
        worker.end();
    }
}

fn script(scratch: &Scratch, name: &str, lines: &str) {
    scratch.write(name, &format!("#!/bin/sh\nM=$INCREMENTAL_MARK\n{lines}\n"));
    let mode = std::os::unix::fs::PermissionsExt::from_mode(0o755);
    std::fs::set_permissions(scratch.at.join(name), mode).expect("a program");
}

#[test]
fn a_fact_of_the_machine_is_only_of_the_start_where_no_question_about_it_comes_after_the_look() {
    let cases: &[(&str, &[&str], &[&str])] = &[
        ("asked before it only", &["begin one", "cpus", "ready one", "end one"], &["cpus"]),
        ("asked again", &["begin one", "cpus", "ready one", "cpus", "end one"], &[]),
        ("asked after it only", &["begin one", "ready one", "cpus", "end one"], &[]),
        ("the look never came", &["begin one", "cpus", "end one"], &[]),
        ("asked before the unit", &["cpus", "begin one", "ready one", "end one"], &["cpus"]),
        ("another unit asked after the look", &["begin a", "ready a", "cpus", "end a", "begin one", "end one"], &[]),
    ];
    for (name, orders, wants) in cases {
        let (seen, all) = started("facts", orders, "one", &[]);
        // Those that hold whether a program asks or not, such as its limits, are never among them.
        assert_eq!(seen.facts_at_start.iter().collect::<Vec<_>>(), *wants, "{name}");
        // What another unit asked is no question of this one. But some C libraries ask it as a program starts.
        let is_asked = all.iter().any(|(ask, _)| *ask == Ask::Host("cpus".to_owned()));
        assert!(is_asked || name.starts_with("another"), "{name}: the record has the question all the same");
    }
}

/// Whose use it is what a thread does changes where another process ends the unit that its own began.
#[test]
fn what_a_process_does_after_another_one_ended_its_unit_counts_for_the_next() {
    let (scratch, settings) = ready("ended-by-another");
    script(&scratch, "end", "test -e $M/end/one");
    let mut worker = start(&settings, &scratch.at);
    // It uses something in its first unit, so that it is known whose its uses are. And the unit of a process below it is still
    // open when the first one ends, since else nobody has to ask whose a use is.
    for order in ["begin one", "read c.txt", "begins three", "run ./end", "read b.txt", "begin two", "end two"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let mut lists = Lists::default();
    let two = files(&lists.all(&worker.watched.seen("two", &[], &[], &[])));
    assert!(two.contains(&"b.txt".to_owned()), "{two:?}");
    worker.end();
}

/// The same for a process below the one that makes the marks, which was at work for its unit before. What a unit used goes to
/// the later ones only once, at its end, so what this process does later must not count for the unit that has ended.
#[test]
fn what_a_helper_does_in_the_next_unit_counts_for_that_one() {
    for accepted in [vec![], vec![observer::PLUG_IN.to_owned()]] {
        let (scratch, mut settings) = ready("helper-goes-on");
        settings.accepted = accepted;
        let mut worker = start(&settings, &scratch.at);
        for order in ["reader", "begin one", "ask c.txt", "end one", "begin two", "ask a.txt", "end two"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let mut lists = Lists::default();
        let two = files(&lists.all(&worker.watched.seen("two", &[], &[], &[])));
        assert!(two.contains(&"a.txt".to_owned()), "{:?}: {two:?}", settings.accepted);
        worker.end();
    }
}

/// A process has a handler after which the kernel does not make an ended call again. `left`: it forks another one and ends. That
/// one has the handler too, but nothing tells any more from whom. `alone`: its first thread ends, so `/proc` says that it is dead,
/// and a second one goes on. The first unit left it, and it loses a call while the second one runs.
#[test]
fn a_call_that_is_lost_by_what_an_earlier_unit_left_is_a_gap_of_the_unit_that_runs_then() {
    for (order, shape, accepted) in [("leaves", "left"), ("starts", "alone")].iter().flat_map(|(order, shape)| {
        [vec![], vec![observer::PLUG_IN.to_owned()]].map(|accepted| (order, shape, accepted))
    }) {
        let try_it = || {
            let (scratch, mut settings) = ready("left-loses");
            settings.accepted = accepted.clone();
            let mut worker = start(&settings, &scratch.at);
            let starts = format!("{order} {} lose usr1 no {shape} said", env!("CARGO_BIN_EXE_odd"));
            for order in ["begin one", &starts, "ask it", "end one", "begin two", "ask it", "end two"] {
                assert_eq!(worker.ask(order), "ok", "{order}");
            }
            let mut lists = Lists::default();
            let two = worker.watched.seen("two", &[], &[], &[]);
            let ended = std::fs::read_to_string(scratch.at.join("said")).expect("it says which looks were ended");
            let files = files(&lists.all(&two));
            worker.end();
            // The kernel can also have ended a look that the recorder took (`cce436aafc2`). Then it is a question of the record.
            let is_question = ended.lines().any(|look| files.iter().any(|path| path.contains(look)));
            (!ended.is_empty(), is_question, two.gaps)
        };
        let (was_ended, _, gaps) =
            std::iter::repeat_with(try_it).take(5).find(|(_, is_question, _)| !is_question).expect("a call was lost");
        assert_eq!(was_ended, observer::can_notify(), "{shape}, {accepted:?}");
        let is_named = gaps.iter().any(|gap| gap.starts_with("signal: one ended a call"));
        assert_eq!(is_named, was_ended, "{shape}, {accepted:?}: {gaps:?}");
    }
}

/// The first call that a process makes after a mark is lost, and then it ends. So when the recorder looks into that, it has seen no
/// call of this process in the unit, and `/proc` has little or nothing of it any more.
#[test]
fn a_call_that_is_lost_as_the_only_one_of_a_process_in_a_unit_is_a_gap_of_that_unit() {
    let mut silent = Vec::new();
    for (order, shape) in [("starts", "stays"), ("starts", "alone"), ("starts", "refused"), ("leaves", "left")] {
        let try_it = || {
            let (scratch, settings) = ready("first-lost");
            let mut worker = start(&settings, &scratch.at);
            let starts = format!("{order} {} loses-its-first {shape} said", env!("CARGO_BIN_EXE_odd"));
            for order in ["begin one", &starts, "ask it", "end one", "begin two", "ask-the-last it", "end two"] {
                assert_eq!(worker.ask(order), "ok", "{shape}: {order}");
            }
            let two = worker.watched.seen("two", &[], &[], &[]);
            let files = files(&Lists::default().all(&two));
            worker.end();
            let was_ended = std::fs::read_to_string(scratch.at.join("said")).expect("it says that") == "ended";
            was_ended.then_some((files, two.gaps))
        };
        let Some((files, gaps)) = std::iter::repeat_with(try_it).take(100).flatten().next() else {
            assert!(!observer::can_notify(), "{shape}: no call was lost");
            continue;
        };
        // The kernel can also have ended it after the recorder took it (`cce436aafc2`). Then it is a question of the record.
        let is_question = files.iter().any(|path| path.contains("/none"));
        if !is_question && !gaps.iter().any(|gap| gap.starts_with("signal: one ended a call")) {
            silent.push((shape, gaps));
        }
    }
    assert!(silent.is_empty(), "nothing says that a call was lost: {silent:?}");
}

/// A process that marked the begin of a unit ends without its end mark, and leaves another one running.
#[test]
fn what_an_unended_unit_left_running_counts_for_every_later_one() {
    for accepted in [vec![], vec![observer::PLUG_IN.to_owned()]] {
        let (scratch, mut settings) = ready("unended");
        settings.accepted = accepted;
        // The one that stays makes a first call while its parent is there, and goes on when it is told to.
        let stays = "(test -e first; : > called; read x < go; read x < a.txt; : > done) &";
        script(&scratch, "crash", &format!("test -e $M/begin/one\n{stays}\nuntil test -e called; do :; done"));
        let go = std::ffi::CString::new(scratch.at.join("go").as_os_str().as_encoded_bytes()).unwrap();
        assert_eq!(unsafe { libc::mkfifo(go.as_ptr(), 0o600) }, 0);
        let mut worker = start(&settings, &scratch.at);
        assert_eq!(worker.ask("run ./crash"), "ok");
        scratch.write("go", "\n");
        let by = std::time::Instant::now() + std::time::Duration::from_secs(20);
        while !scratch.at.join("done").exists() {
            assert!(std::time::Instant::now() < by, "it did not go on");
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        for order in ["begin two", "read b.txt", "end two"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let mut lists = Lists::default();
        let two = files(&lists.all(&worker.watched.seen("two", &[], &[], &[])));
        assert!(two.contains(&"a.txt".to_owned()), "{:?}: {two:?}", settings.accepted);
        worker.end();
    }
}

/// One program can watch two works at once, and it is given the orphans of both.
#[test]
fn what_another_work_left_running_is_not_at_work_for_a_unit_of_this_one() {
    let (left, settings) = ready("left-by-another");
    let mut other = start(&settings, &left.at);
    let (scratch, settings) = ready("beside-another");
    std::fs::remove_file(scratch.at.join("a.txt")).unwrap();
    std::fs::hard_link(left.at.join("a.txt"), scratch.at.join("a.txt")).unwrap();
    let mut worker = start(&settings, &scratch.at);
    assert_eq!(worker.ask("begin one"), "ok");
    assert_eq!(other.ask("orphan a.txt"), "ok");
    for order in ["read a.txt", "run /bin/true", "ready one", "end one"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let seen = worker.watched.seen("one", &[], &[], &[scratch.at.join("a.txt")]);
    assert_eq!((seen.gaps, seen.at_start), (vec![], vec!["a.txt".to_owned()]));
    assert_eq!(other.ask("orphan-ends"), "ok");
    other.end();
    worker.end();
}

/// The recorder lets a call go on, and the look of another thread comes before the kernel has done it.
#[test]
fn a_file_that_a_thread_is_about_to_open_at_the_look_is_not_of_the_start() {
    for round in 0..25 {
        let (scratch, settings) = ready("race");
        (0..6).for_each(|at| drop(scratch.write(&format!("race/{at}"), "x\n")));
        let mut worker = start(&settings, &scratch.at);
        for order in ["begin one", "race one", "end one"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        // Each of them is read after the look.
        let starts: Vec<PathBuf> = (0..6).map(|at| scratch.at.join(format!("race/{at}"))).collect();
        assert_eq!(worker.watched.seen("one", &[], &[], &starts).at_start, Vec::<String>::new(), "round {round}");
        worker.end();
    }
}

#[test]
fn another_way_to_a_file_after_the_look_has_a_question_that_nothing_hides() {
    // By a link, the question is about the link. By `/proc/self/root`, it is about the file.
    for (way, asks, wants) in [
        ("read link", "link", &["a.txt"][..]),
        ("read other", "other", &["a.txt"]),
        ("read /proc/self/root{d}/a.txt", "a.txt", &[]),
        ("read /proc/self/cwd/a.txt", "a.txt", &[]),
    ] {
        let (scratch, settings) = ready("another-way");
        std::os::unix::fs::symlink("a.txt", scratch.at.join("link")).unwrap();
        std::fs::hard_link(scratch.at.join("a.txt"), scratch.at.join("other")).unwrap();
        let mut worker = start(&settings, &scratch.at);
        let way = way.replace("{d}", scratch.at.to_str().unwrap());
        for order in ["begin one", "read a.txt", "ready one", &way, "end one"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let seen = worker.watched.seen("one", &[], &[], &[scratch.at.join("a.txt")]);
        assert_eq!(seen.at_start, wants, "{way}");
        assert!(files(&seen.asked).contains(&asks.to_owned()), "{way}: {:?}", files(&seen.asked));
        worker.end();
    }
}

#[test]
fn a_program_that_reads_its_own_file_or_starts_itself_again_used_it_after_the_start() {
    let own = worker().canonicalize().unwrap();
    let own = own.to_str().unwrap();
    for (name, step, is_at_start) in [
        ("neither", "read b.txt".to_owned(), true),
        ("its file", format!("read {own}"), false),
        ("its file as /proc/self/exe", "read /proc/self/exe".to_owned(), false),
        ("a child", format!("run {own}"), false),
        ("the same process", format!("again {own}"), false),
    ] {
        let (scratch, settings) = ready("itself");
        let mut worker = start(&settings, &scratch.at);
        for order in ["begin one", "ready one", &step, "end one"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let seen = worker.watched.seen("one", &[], &[], &[PathBuf::from(own)]);
        let wants = if is_at_start { vec![own.to_owned()] } else { Vec::new() };
        assert_eq!((seen.at_start, seen.gaps), (wants, vec![]), "{name}");
        worker.end();
    }
}

#[test]
fn the_look_counts_only_from_the_process_that_began_the_unit_or_from_one_below_it() {
    // A process below the worker began the unit, and the worker makes the look.
    let orders = ["begins one", "ready one", "ask end"];
    assert_eq!(started("a-stranger's-look", &orders, "one", &["a.txt"]).0.at_start, Vec::<String>::new());
    // The worker began it, and a process below it makes the look.
    let (scratch, settings) = ready("look-from-below");
    scratch.write("look", "#!/bin/sh\ntest -e $INCREMENTAL_MARK/ready/one\n");
    std::fs::set_permissions(scratch.at.join("look"), std::os::unix::fs::PermissionsExt::from_mode(0o755)).unwrap();
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "read a.txt", "run ./look", "read b.txt", "end one"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let starts = ["a.txt", "b.txt"].map(|name| scratch.at.join(name));
    assert_eq!(worker.watched.seen("one", &[], &[], &starts).at_start, ["a.txt"]);
    worker.end();
}

#[test]
fn only_the_first_look_of_a_process_counts_also_for_its_later_units() {
    let orders = ["begin one", "ready one", "end one", "begin two", "read a.txt", "ready two", "end two"];
    let (seen, all) = started("two-units", &orders, "two", &["a.txt"]);
    assert_eq!(seen.at_start, Vec::<String>::new(), "the code of the first unit ran before the second one's look");
    assert!(files(&all).contains(&"a.txt".to_owned()));
}

#[test]
fn units_that_run_together_are_told_apart_from_the_start_by_the_first_look() {
    let orders = ["begin one", "begin two", "read a.txt", "ready one", "read b.txt", "ready two", "end one", "end two"];
    for unit in ["one", "two"] {
        let (seen, all) = started("together", &orders, unit, &["a.txt", "b.txt"]);
        assert_eq!(seen.at_start, ["a.txt"], "{unit}");
        // The recorder leaves nothing out. That is the engine's to do.
        assert!(files(&all).contains(&"a.txt".to_owned()) && files(&all).contains(&"b.txt".to_owned()), "{all:?}");
    }
}

/// Two programs that do units, each with a start of its own. What the code of the first one's unit used stays a use of a
/// unit's code, however late the second one looks.
#[test]
fn what_the_code_of_a_unit_used_is_never_of_the_start_of_another_program() {
    for (name, first, orders, unit) in [
        (
            "the same unit once more",
            "test -e $M/begin/one; test -e $M/ready/one; read x < a.txt; test -e $M/end/one",
            &["run ./first", "begin one", "read b.txt", "ready one", "end one"][..],
            "one",
        ),
        (
            "two units that are open together",
            "test -e $M/ready/one; read x < a.txt",
            &["begin one", "begin two", "run ./first", "read b.txt", "ready two", "end one", "end two"],
            "two",
        ),
    ] {
        let (scratch, settings) = ready("two-programs");
        scratch.write("first", &format!("#!/bin/sh\nM=$INCREMENTAL_MARK; {first}\n"));
        std::fs::set_permissions(scratch.at.join("first"), std::os::unix::fs::PermissionsExt::from_mode(0o755))
            .unwrap();
        let mut worker = start(&settings, &scratch.at);
        for order in orders {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let starts = ["a.txt", "b.txt"].map(|name| scratch.at.join(name));
        let at_start = worker.watched.seen(unit, &[], &[], &starts).at_start;
        assert!(!at_start.contains(&"a.txt".to_owned()), "{name}: {at_start:?}");
        assert_eq!(at_start.contains(&"b.txt".to_owned()), unit == "one", "{name}: {at_start:?}");
        worker.end();
    }
}

#[test]
fn a_directory_is_only_of_the_start_with_all_that_was_used_below_it() {
    let orders = |last| ["begin one", "list tool", "read tool/x", "read tool/y", "ready one", last, "end one"];
    let of = |last| started("a-directory", &orders(last), "one", &["tool"]).0.at_start;
    assert_eq!(of("read a.txt"), ["tool", "tool/x", "tool/y"]);
    assert_eq!(of("read tool/y"), ["tool/x"], "the engine leaves out all below a path that is named");
}

#[test]
fn a_gap_about_a_file_of_the_start_is_none() {
    let orders = |last| ["begin one", "lock a.txt", "ready one", last, "end one"];
    let of = |last| started("a-gap-of-the-start", &orders(last), "one", &["a.txt"]).0.gaps;
    assert_eq!(of("read b.txt"), Vec::<String>::new());
    assert!(of("read a.txt").iter().any(|gap| gap.starts_with("lock: a.txt")));
}
