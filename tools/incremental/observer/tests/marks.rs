//! That a process which does one unit at a time can say which use is whose, and that nothing is guessed where it cannot.
//!
//! Nobody had tried this before, so each case here is one way in which a worker can be awkward.

mod common;

use common::{Lists, Scratch, Worker, asked, files, settings};
use observer::{Ask, Got, Settings, answer};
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
    for order in ["begin one", "thread c.txt", "end one"] {
        worker.ask(order);
    }
    // As the engine does: it takes what a unit used as soon as it hears that the unit ended.
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[], &[]);
    let one_all = lists.all(&one);
    for order in ["wait", "begin two", "read b.txt", "end two"] {
        worker.ask(order);
    }
    assert!(!files(&one_all).contains(&"c.txt".to_owned()), "what comes after the end is not in it: {one_all:?}");
    let two = worker.watched.seen("two", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
    let ask = Ask::Dir("dir".to_owned(), vec!["a".to_owned(), "made".to_owned()]);
    assert_eq!(asked(&one.asked, &ask), Some(list(&["b"])), "{:?}", one.asked);
    assert!(files(&one.asked).contains(&"dir/a".to_owned()), "what it took away has its own question: {:?}", one.asked);
    let two = worker.watched.seen("two", &[], &[]);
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
    let two = worker.watched.seen("two", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
    assert_eq!(one.gaps.iter().filter(|gap| gap.starts_with("moved: ")).count(), 2, "{:?}", one.gaps);
    let two = worker.watched.seen("two", &[], &[]);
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
    lists.all(&worker.watched.seen("one", &[], &[]));
    scratch.write("a.txt", "other");
    for order in ["read a.txt", "begin two", "end two"] {
        worker.ask(order);
    }
    // So a record of `two` never holds, whichever of the two is there.
    let two = lists.all(&worker.watched.seen("two", &[], &[]));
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
        let one = worker.watched.seen("one", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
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
    let one = worker.watched.seen("one", &[scratch.at.join("out/a")], &[]);
    // Its result is there after the run, so that `out` was absent is no question. What anybody else puts there is one.
    assert!(!files(&one.asked).contains(&"out".to_owned()), "{:?}", one.asked);
    let ask = Ask::Others("out".to_owned(), vec!["a".to_owned()]);
    assert_eq!(asked(&one.asked, &ask), Some(Got::Found(answer::list(&[]))), "{:?}", one.asked);
    worker.end();
}

/// Whoever runs a unit makes room for its results, and can lock them once they are made. So that one of them may no more be
/// written to is no reason to make it again. For everybody else its right is a question, and so is that of the directory.
#[test]
fn whether_a_unit_may_write_to_its_own_result_is_no_question() {
    use std::os::unix::fs::PermissionsExt;
    let (scratch, settings) = ready("own-result-right");
    scratch.write("out/a", "before");
    let mut worker = start(&settings, &scratch.at);
    let orders = ["begin one", "make out/a", "make d.txt", "take out/b", "make out/b", "end one"];
    scratch.write("out/b", "before");
    for order in orders.into_iter().chain(["begin two", "make out/a", "end two"]) {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let may = |path: &str| Ask::May(path.to_owned(), "write".to_owned());
    let yes = Some(Got::Found("yes".to_owned()));
    let one = worker.watched.seen("one", &[scratch.at.join("out/a"), scratch.at.join("out/b")], &[]);
    assert_eq!(one.gaps, Vec::<String>::new());
    for (path, wants) in [("out/a", None), ("out/b", None), ("out", yes.clone()), ("d.txt", yes.clone())] {
        assert_eq!(asked(&one.asked, &may(path)), wants, "{path}: {:?}", one.asked);
    }
    let two = worker.watched.seen("two", &[], &[]);
    assert_eq!(asked(&two.asked, &may("out/a")), yes, "{:?}", two.asked);
    // They are locked. Nothing that `one` asked about a right is another now.
    for name in ["out/a", "out/b"] {
        std::fs::set_permissions(scratch.at.join(name), std::fs::Permissions::from_mode(0o444)).unwrap();
    }
    for (ask, got) in &one.asked {
        if let Ask::May(path, what) = ask {
            let now = answer::now(&Ask::May(scratch.at.join(path).display().to_string(), what.clone()));
            assert_eq!(now, *got, "{path}");
        }
    }
    worker.end();
}

/// The recorder looks at a path once and tells each unit that asks for it what it saw. A link into `/proc/self` leads it to
/// something else than the work, and that is so for the second unit too.
#[test]
fn a_link_into_what_a_process_has_is_a_gap_for_each_unit_that_uses_it() {
    let (scratch, settings) = ready("by-way-of-proc");
    for (at, to) in [("cwd", "/proc/self/cwd"), ("fd", "/proc/self/fd")] {
        std::os::unix::fs::symlink(to, scratch.at.join(at)).unwrap();
    }
    let mut worker = start(&settings, &scratch.at);
    for unit in ["one", "two"] {
        for order in ["begin", "read cwd/a.txt", "read fd/77/a.txt", "end"] {
            let order = if order.contains(' ') { order.to_owned() } else { format!("{order} {unit}") };
            assert_eq!(worker.ask(&order), "ok");
        }
    }
    for unit in ["one", "two"] {
        let gaps = worker.watched.seen(unit, &[], &[]).gaps;
        for path in ["cwd/a.txt", "fd/77/a.txt"] {
            let has = gaps.iter().any(|gap| gap.starts_with("process: ") && gap.contains(path));
            assert!(has, "{unit} has no gap for {path}: {gaps:?}");
        }
    }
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
    let no = || Got::Found(answer::NO_DIRECTORY.to_owned());
    assert_eq!((ask("out/a"), ask("out/a/x")), (no(), no()));
}

/// A helper that is asked over a pipe tells `two` what it read for `one`.
fn asks_a_helper(orders: &[&str], name: &str) {
    let (scratch, settings) = ready(name);
    let mut worker = start(&settings, &scratch.at);
    for order in orders {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let mut lists = Lists::default();
    let one = worker.watched.seen("one", &[], &[]);
    assert!(files(&lists.all(&one)).contains(&"a.txt".to_owned()), "{:?}", one.asked);
    let two = worker.watched.seen("two", &[], &[]);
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
}

#[test]
fn a_helper_that_was_started_while_two_units_were_open_is_found_at_both_ends() {
    let (scratch, settings) = ready("two-open-helper");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "begin two", "helper", "end one", "end two"] {
        worker.ask(order);
    }
    for unit in ["one", "two"] {
        let seen = worker.watched.seen(unit, &[], &[]);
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
            let seen = worker.watched.seen(&format!("u{n}"), &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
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
        let one = worker.watched.seen("one", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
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
        let one = worker.watched.seen("one", &[], &[]);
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
    let one = worker.watched.seen("one", &[], &[]);
    assert_eq!(files(&one.asked), ["a.txt", "b.txt"]);
    assert_eq!(one.gaps, Vec::<String>::new());
    worker.end();
}

/// The one call that a process makes in a unit is lost, and then it ends. So the recorder has seen no call of it in the
/// unit, of some of these processes it never saw any, and `/proc` has nothing of them any more.
#[test]
fn a_lost_call_is_a_gap_of_its_unit_also_where_it_was_the_only_one_of_its_process() {
    if !observer::can_notify() {
        return println!("not tried: no signal ends a call that a tracer watches");
    }
    let mut silent = Vec::new();
    for (shape, accepted) in ["stays", "rested", "thread", "below", "left", "replaced"]
        .iter()
        .flat_map(|shape| [vec![], vec![observer::PLUG_IN.to_owned()]].map(|accepted| (shape, accepted)))
    {
        let try_it = || {
            let (scratch, mut settings) = ready("only-one-lost");
            settings.accepted = accepted.clone();
            let mut worker = start(&settings, &scratch.at);
            let starts = format!("starts {} loses {shape} said", env!("CARGO_BIN_EXE_odd"));
            let mut gaps = |unit: &str, orders: [&str; 4]| {
                for order in orders.iter().filter(|order| !order.is_empty()) {
                    assert_eq!(worker.ask(order), "ok", "{shape}: {order}");
                }
                // At its end, as the engine does: what a process does that goes on after that counts for every unit.
                worker.watched.seen(unit, &[], &[]).gaps
            };
            let one = gaps("one", ["begin one", &starts, "ask it", "end one"]);
            let two = gaps("two", ["begin two", "ask-the-last it", "end two", ""]);
            worker.end();
            let was_ended = std::fs::read_to_string(scratch.at.join("said")).expect("it says that") == "ended";
            was_ended.then_some((one, two))
        };
        let (one, two) = std::iter::repeat_with(try_it).take(200).flatten().next().expect("a call was lost");
        let is_named = |gaps: &[String]| gaps.iter().any(|gap| gap.starts_with("signal: one ended a call"));
        if !is_named(&two) || is_named(&one) {
            silent.push((shape, accepted, one, two));
        }
    }
    assert!(silent.is_empty(), "not named, or for the wrong unit: {silent:#?}");
}
