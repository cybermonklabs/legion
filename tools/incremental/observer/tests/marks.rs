//! That a process which does one unit at a time can say which use is whose, and that nothing is guessed where it cannot.
//!
//! Nobody had tried this before, so each case here is one way in which a worker can be awkward.

mod common;

use common::{Lists, Map, Scratch, Worker, asked, copy_program, files, settings, time};
use observer::{Ask, Got, Seen, Settings, Way, answer};
use std::path::PathBuf;
use std::sync::LazyLock;

/// For the toy worker: starts a helper that has only its second thread by the time of its first answer. Of such a process the
/// kernel says that it has ended.
static STARTS_ANOTHER_THREAD: LazyLock<String> = LazyLock::new(|| format!("starts {} answers", *ODD));

/// The toy worker.
fn worker() -> PathBuf {
    PathBuf::from(common::program(env!("CARGO_BIN_EXE_toy-worker")))
}

/// A scratch directory with files to read, and marks in it.
fn ready(name: &str) -> (Scratch, Settings) {
    ready_in(Scratch::new(name))
}

fn ready_in(scratch: Scratch) -> (Scratch, Settings) {
    for (name, what) in [("a.txt", "a\n"), ("b.txt", "b\n"), ("c.txt", "c\n"), ("d.txt", "d\n")] {
        scratch.write(name, what);
    }
    let mut settings = settings(&scratch.at);
    settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
    settings.mark = Some(scratch.at.join("marks"));
    (scratch, settings)
}

static ODD: LazyLock<&str> = LazyLock::new(|| common::program(env!("CARGO_BIN_EXE_odd")));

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

/// Where a test runs into its time limit, or its program is never built, the unit ends without a mark. Its record is not used, so it does not
/// name what all the others used either: once that was 34 million answers for one test.
#[test]
fn a_unit_without_a_mark_does_not_get_what_others_used() {
    let (scratch, mut settings) = ready("cut-short");
    settings.accepted.push(observer::PLUG_IN.to_owned());
    scratch.write("cut.sh", "test -e marks/begin/cut\nread line < a.txt\n");
    scratch.write("whole.sh", "test -e marks/begin/whole\nread line < b.txt\ntest -e marks/end/whole\n");
    scratch.write("beside.sh", "read line < c.txt\n");
    let mut worker = start(&settings, &scratch.at);
    for order in ["read d.txt", "runs /bin/sh cut.sh", "runs /bin/sh whole.sh", "runs /bin/sh beside.sh"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let mut lists = Lists::default();
    let mut used = |unit: &str| {
        let seen = worker.watched.seen(unit, &[], &[]);
        let files: Vec<String> = files(&lists.all(&seen)).into_iter().filter(|name| name.ends_with(".txt")).collect();
        (files, seen.gaps.join("; "))
    };
    let (cut, why) = used("cut");
    assert!(why.contains("its end mark is missing"), "{why}");
    assert_eq!(cut, ["a.txt"]);
    let (none, why) = used("never-began");
    assert!(why.contains("its begin mark is missing"), "{why}");
    assert_eq!(none, Vec::<String>::new());
    assert_eq!(used("whole"), (vec!["b.txt".to_owned()], String::new()));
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

/// Does these orders, with the client's answer for what one program hands to another or without, and gives the files that count
/// for each of these units.
fn counted(name: &str, is_accepted: bool, orders: &[&str], units: &[&str]) -> Vec<Vec<String>> {
    let (scratch, mut settings) = ready(&format!("{name}-{is_accepted}"));
    settings.accepted.extend(is_accepted.then(|| observer::PLUG_IN.to_owned()));
    let mut worker = start(&settings, &scratch.at);
    for order in orders {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let mut lists = Lists::default();
    let all = units.iter().map(|unit| files(&lists.all(&worker.watched.seen(unit, &[], &[])))).collect();
    worker.end();
    all
}

#[test]
fn what_units_used_together_counts_for_no_other_where_the_client_answers_for_what_is_handed_on() {
    let together = ["begin one", "begin two", "read a.txt", "end one", "end two"];
    let orders = [&together[..], &["begin three", "read b.txt", "end three"]].concat();
    for is_accepted in [false, true] {
        let all = counted("together", is_accepted, &orders, &["one", "two", "three"]);
        let has = |path: &str| all.iter().map(|files| files.contains(&path.to_owned())).collect::<Vec<_>>();
        assert_eq!(has("a.txt"), [true, true, !is_accepted], "{all:?}");
        assert_eq!(has("b.txt"), [false, false, true], "{all:?}");
    }
}

#[test]
fn a_server_that_units_started_together_or_that_was_there_before_them_is_theirs() {
    let (scratch, mut settings) = ready("together-server");
    settings.accepted.push(observer::PLUG_IN.to_owned());
    let mut worker = start(&settings, &scratch.at);
    let all = ["serve before", "begin one", "begin two", "begin three", "call before", "serve ours", "call ours"];
    let fewer = ["end three", "call ours", "end two", "call ours", "end one", "begin four", "call ours", "end four"];
    for order in [&all[..], &fewer].concat() {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    for unit in ["one", "two", "three"] {
        let seen = worker.watched.seen(unit, &[], &[]);
        assert_eq!(seen.gaps, Vec::<String>::new(), "{unit}");
        assert!(!seen.accepted.iter().any(|what| what.contains("the plug-in started")), "{unit}: {:?}", seen.accepted);
    }
    let four = worker.watched.seen("four", &[], &[]);
    assert!(four.gaps.iter().any(|gap| gap.contains("another unit of this process started it")), "{:?}", four.gaps);
    worker.end();
}

#[test]
fn what_a_helper_read_for_units_that_were_open_together_counts_for_the_next() {
    let together = ["begin one", "begin two", "helper", "ask a.txt", "end one", "end two"];
    let orders = [&together[..], &["begin three", "ask b.txt", "end three"]].concat();
    for is_accepted in [false, true] {
        let all = counted("together-helper", is_accepted, &orders, &["three"]);
        assert!(all[0].contains(&"a.txt".to_owned()), "{is_accepted}: {all:?}");
    }
}

#[test]
fn a_process_that_outlives_its_unit_is_named_and_its_unit_has_no_record() {
    let (scratch, settings) = ready("child-over");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "child c.txt", "end one", "wait"] {
        worker.ask(order);
    }
    for order in ["begin two", &STARTS_ANOTHER_THREAD, "ask c.txt", "end two"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    for unit in ["one", "two"] {
        let gaps = worker.watched.seen(unit, &[], &[]).gaps;
        assert!(gaps.iter().any(|gap| gap.contains("left the process")), "{unit}: {gaps:?}");
    }
    worker.end();
}

/// What a unit leaves running can still change what the unit made, and by another thread than its first one as well. By the
/// first answer that one has ended, and so has the shell that started the process in the second scene.
#[test]
fn a_process_that_writes_after_its_unit_by_its_second_thread_is_named() {
    let its_number = |at: &std::path::Path| {
        let begin = std::time::Instant::now();
        loop {
            match std::fs::read_to_string(at).ok().and_then(|text| text.parse::<i32>().ok()) {
                Some(pid) => return pid,
                None => assert!(begin.elapsed().as_secs() < 20, "nobody wrote {at:?}"),
            }
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
    };
    for (by_a_child, name) in [(false, "writes-late"), (true, "writes-late-below")] {
        let (scratch, settings) = ready(name);
        // It has both ends of its input, so that has no end of its own.
        scratch.write("starts.sh", &format!("mkfifo in; {} writes <>in &\n", *ODD));
        let mut worker = start(&settings, &scratch.at);
        let writes = |worker: &mut Worker, file: &str| {
            match by_a_child {
                false => assert_eq!(worker.ask(&format!("ask {file}")), "ok"),
                true => std::fs::write(scratch.at.join("in"), format!("{file}\n")).unwrap(),
            }
            its_number(&scratch.at.join(file))
        };
        let starts = if by_a_child { "runs /bin/sh starts.sh".to_owned() } else { format!("starts {} writes", *ODD) };
        assert_eq!((worker.ask("begin one"), worker.ask(&starts)), ("ok".to_owned(), "ok".to_owned()));
        let pid = writes(&mut worker, "early.txt");
        assert_eq!(worker.ask("end one"), "ok");
        assert_eq!(writes(&mut worker, "late.txt"), pid, "{name}: it is at work after the unit");
        let gaps = worker.watched.seen("one", &[], &[]).gaps;
        unsafe { libc::kill(pid, libc::SIGKILL) };
        let left = format!("left the process {pid} running");
        assert!(gaps.iter().any(|gap| gap.contains(&left)), "{name}: {pid} is not named in {gaps:?}");
        worker.end();
    }
}

/// No process of the work is left, also none whose maker and whose first thread have ended.
#[test]
fn who_ends_the_work_ends_each_orphan_of_it() {
    use std::os::unix::fs::OpenOptionsExt;
    let (scratch, settings) = ready("ends-orphans");
    // It has both ends of its input, so that has no end of its own.
    let line = format!("mkfifo in; ({} answers <>in & echo $!); echo a.txt > in; read stop", *ODD);
    let mut worker = Worker::start(&["/bin/sh", "-c", &line], &scratch.at, &settings);
    let orphan: i32 = worker.hear().parse().expect("its number");
    assert_eq!(worker.hear(), "a");
    worker.watched.kill();
    let has_it = std::fs::File::options().write(true).custom_flags(libc::O_NONBLOCK).open(scratch.at.join("in"));
    unsafe { libc::kill(orphan, libc::SIGKILL) };
    assert_eq!(has_it.err().and_then(|error| error.raw_os_error()), Some(libc::ENXIO), "nobody has its input open");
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

/// Nothing is there, and once the link leads to the directory in which the unit makes that file, nothing is there either, but the
/// unit sees its own file then. So where the link leads is a question: for a look before that and after it, and also where the
/// place is the unit's own.
#[test]
fn where_a_link_on_the_way_leads_is_a_question_whatever_is_at_its_end() {
    for (name, orders, link, leads) in [
        ("link-before", ["read l/m", "make d2/m"], "l", "d1"),
        ("link-after", ["make d2/m", "read l/m"], "l", "d1"),
        ("link-twice", ["read ll/m", "make d2/m"], "l", "d1"),
        ("link-own", ["make d2/m", "read k/m"], "k", "d2"),
    ] {
        let (scratch, settings) = ready(name);
        for dir in ["d1", "d2"] {
            std::fs::create_dir(scratch.at.join(dir)).unwrap();
        }
        for (to, at) in [("d1", "l"), ("l", "ll"), ("d2", "k")] {
            std::os::unix::fs::symlink(to, scratch.at.join(at)).unwrap();
        }
        let mut worker = start(&settings, &scratch.at);
        for order in ["begin one", orders[0], orders[1], "end one"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let facts = Lists::default().all(&worker.watched.seen("one", &[], &[]));
        assert_eq!(asked(&facts, &Ask::Link(link.into())), Some(Got::Found(format!("link {leads}"))), "{name}");
        worker.end();
    }
}

/// Somebody turns a link on the way after the unit looked through it, and turns it back before the unit ends. The unit can have seen
/// the other place in between, and at the end only the link itself says so: it is another one. The next unit has a record again.
#[test]
fn a_link_that_somebody_turned_and_turned_back_while_a_unit_ran_is_a_gap_for_that_unit() {
    for (path, link, [there, elsewhere]) in
        [("l/m", "l", ["d1", "d2"]), ("ll/m", "ll", ["l", "d2"]), ("ll/m", "l", ["d1", "d2"])]
    {
        let (scratch, settings) = ready(&format!("turned-{}-{link}", path.replace('/', "-")));
        let at = |name: &str| scratch.at.join(name);
        for (dir, text) in [("d1", "1"), ("d2", "2")] {
            std::fs::create_dir(at(dir)).unwrap();
            std::fs::write(at(dir).join("m"), text).unwrap();
        }
        for (to, name) in [("d1", "l"), ("l", "ll")] {
            std::os::unix::fs::symlink(to, at(name)).unwrap();
        }
        let turn = |to: &str| {
            std::os::unix::fs::symlink(to, at("next")).unwrap();
            std::fs::rename(at("next"), at(link)).unwrap();
        };
        let mut worker = start(&settings, &scratch.at);
        let mut gaps_of = |unit: &str, turns: bool| {
            assert_eq!(worker.ask(&format!("begin {unit}")), "ok");
            assert_eq!(worker.ask(&format!("read {path}")), "ok");
            if turns {
                turn(elsewhere);
                turn(there);
            }
            assert_eq!(worker.ask(&format!("end {unit}")), "ok");
            worker.watched.seen(unit, &[], &[]).gaps
        };
        assert_eq!(gaps_of("one", false), Vec::<String>::new(), "{path} by {link}");
        let gap = format!("moved: {link}: what is at the path changed while the work ran");
        assert_eq!(gaps_of("two", true), [gap], "{path} by {link}");
        assert_eq!(gaps_of("three", false), Vec::<String>::new(), "{path} by {link}: nobody turned it");
        worker.end();
    }
}

/// Puts a new link in the place of the one at `at`, in one step.
fn turn(scratch: &Scratch, at: &str, to: &str) {
    std::os::unix::fs::symlink(to, scratch.at.join("next")).unwrap();
    std::fs::rename(scratch.at.join("next"), scratch.at.join(at)).unwrap();
}

/// Where a link leads is kept for its stamp, and each unit asks for that anew. The links here are old enough for it as the first unit
/// looks, and each new one says something of the same length.
#[test]
fn a_unit_is_told_where_a_link_leads_now_that_was_turned_since_another_unit_asked() {
    for (name, path, turned, to, now) in [
        ("turned-middle", "up/l/m", "up/l", "d2", [("up/l", "d2")].as_slice()),
        ("turned-first", "one/m", "one", "two2", &[("one", "two2"), ("two2", "up/d2")]),
        ("turned-second", "one/m", "two1", "up/d2", &[("one", "two1"), ("two1", "up/d2")]),
    ] {
        let (scratch, settings) = ready(name);
        for dir in ["d1", "d2"] {
            std::fs::create_dir_all(scratch.at.join("up").join(dir)).unwrap();
        }
        for (to, at) in [("d1", "up/l"), ("two1", "one"), ("up/d1", "two1"), ("up/d2", "two2")] {
            std::os::unix::fs::symlink(to, scratch.at.join(at)).unwrap();
        }
        std::thread::sleep(std::time::Duration::from_millis(100));
        let was = std::fs::read_link(scratch.at.join(turned)).unwrap().into_os_string().into_string().unwrap();
        let (mut worker, mut lists) = (start(&settings, &scratch.at), Lists::default());
        let mut unit = |name: &str, links: &[(&str, &str)]| {
            for order in [format!("begin {name}"), format!("read {path}"), format!("end {name}")] {
                assert_eq!(worker.ask(&order), "ok", "{order}");
            }
            let facts = lists.all(&worker.watched.seen(name, &[], &[]));
            for (at, leads) in links {
                let said = asked(&facts, &Ask::Link((*at).into()));
                assert_eq!(said, Some(Got::Found(format!("link {leads}"))), "{path}, {turned}, unit {name}: {at}");
            }
        };
        unit("one", &[(turned, &was)]);
        unit("two", &[(turned, &was)]);
        turn(&scratch, turned, to);
        unit("three", now);
        turn(&scratch, turned, &was);
        unit("four", &[(turned, &was)]);
        worker.end();
    }
}

/// A unit read a file by way of a link, and one beside it turns that link while the first still runs, or moves the directory in which the
/// link is. What the first one got is compared before that, and not at its end, where the path leads to another file or nowhere.
#[test]
fn what_a_unit_read_by_way_of_a_link_has_no_gap_where_a_unit_beside_it_turns_the_link() {
    for (link, turn) in [("l", "rm l; ln -s d2 l"), ("inner/l", "mv inner outer")] {
        let (scratch, settings) = with_a_link_of_its_own(&format!("turned-beside-{}", link.len()), "");
        std::fs::create_dir(scratch.at.join("inner")).unwrap();
        // By its whole path, so nothing but the link says that the way goes through this directory.
        std::os::unix::fs::symlink(scratch.at.join("d1"), scratch.at.join("inner/l")).unwrap();
        std::thread::sleep(std::time::Duration::from_millis(100));
        let waits = |name: &str| format!("while ! test -e {name}; do sleep 0.01; done");
        let unit = |name: &str, does: &str| {
            format!("sh -c 'test -e $INCREMENTAL_MARK/begin/{name}; {does}; test -e $INCREMENTAL_MARK/end/{name}'")
        };
        let one = unit("one", &format!("read x < {link}/m; : > has-read; {}", waits("turned")));
        let two = unit("two", &format!("{}; {turn}; : > turned", waits("has-read")));
        let line = format!("{one} & {two} & wait; echo ok; read stop");
        let mut worker = Worker::start(&["/bin/sh", "-c", &line], &scratch.at, &settings);
        assert_eq!(worker.hear(), "ok");
        let seen = worker.watched.seen("one", &[], &[]);
        println!("{turn}: {:?} {:?}", seen.gaps, seen.asked);
        let said = |ask: Ask| asked(&seen.asked, &ask);
        let path = format!("{link}/m");
        assert_eq!(said(Ask::File(path)), Some(Got::Found(answer::digest(b"1"))), "{turn}: {:?}", seen.asked);
        assert!(said(Ask::Link(link.into())).is_some(), "{turn}: {:?}", seen.asked);
        let is_of_it = |gap: &&String| gap.starts_with(&format!("moved: {link}"));
        assert_eq!(seen.gaps.iter().find(is_of_it), None, "{turn}: {:?}", seen.gaps);
        worker.end();
    }
}

/// A unit made a file, and another one found it by way of a link that somebody turned since. By that link the first one gets to another
/// place now, where nothing is of its own, so it asks for what is there.
#[test]
fn what_a_unit_made_is_not_its_own_by_way_of_a_link_that_leads_elsewhere_now() {
    let (scratch, settings) = ready("turned-from-its-own");
    for dir in ["d1", "d2"] {
        std::fs::create_dir_all(scratch.at.join("up").join(dir)).unwrap();
    }
    std::os::unix::fs::symlink("d1", scratch.at.join("up/l")).unwrap();
    let mut worker = start(&settings, &scratch.at);
    let mut all = |orders: &[&str]| orders.iter().for_each(|order| assert_eq!(worker.ask(order), "ok", "{order}"));
    all(&["begin two", "make up/d1/m", "works one", "ask up/l/m"]);
    turn(&scratch, "up/l", "d2");
    all(&["read up/l/m", "ask end", "end two"]);
    let facts = Lists::default().all(&worker.watched.seen("two", &[], &[]));
    let there = asked(&facts, &Ask::File("up/l/m".to_owned()));
    assert!(there.is_some(), "it asked for what is there now: {facts:?}");
    worker.end();
}

/// What a unit can do itself to the link `l`, which leads to the directory `d1` before and after. Each gives it another time.
const ITS_OWN: [&str; 8] = [
    "rm l; ln -s d1 l",
    "ln -s d1 next; mv -T next l",
    "touch -h l",
    "chown -h $(id -u) l",
    // Another name for the link itself, which goes again.
    "ln -P l k; rm k",
    "ln -P l k; mv -T k j; rm j",
    "ln -P l k; ln -s d1 j; mv -T j k; rm k",
    "cd up; rm l; ln -s d1 l",
];

/// A directory with that link, and with a second way to it.
fn with_a_link_of_its_own(name: &str, own: &str) -> (Scratch, Settings) {
    let (scratch, settings) = ready(name);
    scratch.write("d1/m", "1");
    scratch.write("d2/m", "2");
    scratch.write("own.sh", own);
    for (to, at) in [("d1", "l"), (".", "up")] {
        std::os::unix::fs::symlink(to, scratch.at.join(at)).unwrap();
    }
    (scratch, settings)
}

/// A tool can set its link anew in each run. What the unit does itself is no gap, however young its link is, and the answer is where the
/// link led before that. Somebody else can set it anew before the next unit: it leads where it led.
#[test]
fn what_a_unit_does_to_a_link_itself_is_no_gap() {
    use std::os::unix::fs::MetadataExt;
    for (number, own) in ITS_OWN.iter().enumerate() {
        let (scratch, settings) = with_a_link_of_its_own(&format!("own-link-{number}"), own);
        let link = || {
            let there = std::fs::symlink_metadata(scratch.at.join("l")).unwrap();
            (there.ino(), there.ctime(), there.ctime_nsec())
        };
        let (mut worker, mut lists) = (start(&settings, &scratch.at), Lists::default());
        for (number, orders) in [
            ["read l/m", "runs /bin/sh own.sh", "read l/m"].as_slice(),
            &["runs /bin/sh own.sh", "read l/m", "runs /bin/sh own.sh"],
            &["read l/m", "runs /bin/sh own.sh", "read l/m", "runs /bin/sh own.sh", "read l/m"],
            &["read up/l/m", "runs /bin/sh own.sh", "read up/l/m", "runs /bin/sh own.sh"],
        ]
        .iter()
        .enumerate()
        {
            let was = link();
            for order in std::iter::once(&*format!("begin {number}")).chain(orders.iter().copied()) {
                assert_eq!(worker.ask(order), "ok", "{own}: {order}");
            }
            assert_eq!(worker.ask(&format!("end {number}")), "ok");
            assert_ne!(was, link(), "{own}: the unit left the link as it was, so this shows nothing");
            let seen = worker.watched.seen(&number.to_string(), &[], &[]);
            assert_eq!(seen.gaps, Vec::<String>::new(), "{own}: {orders:?}");
            let facts = lists.all(&seen);
            // By whatever way it goes there, the unit is asked for the link by the name that has no other link in it.
            if orders[0] != "runs /bin/sh own.sh" {
                let said = asked(&facts, &Ask::Link("l".into()));
                assert_eq!(said, Some(Got::Found("link d1".to_owned())), "{own}: {orders:?}");
            }
            turn(&scratch, "l", "d1");
        }
        worker.end();
    }
}

/// The unit lists a directory by that link and then changes the link itself. A name that somebody else put there in between is a gap:
/// the listing is known by the directory's own name, so no change of the link ends it.
#[test]
fn a_name_that_came_to_a_directory_before_the_unit_changed_its_link_to_it_is_a_gap() {
    for (number, own) in ITS_OWN.iter().enumerate() {
        for comes in [false, true] {
            let (scratch, settings) = with_a_link_of_its_own(&format!("listed-by-its-link-{number}-{comes}"), own);
            std::thread::sleep(std::time::Duration::from_millis(50));
            let mut worker = start(&settings, &scratch.at);
            assert_eq!(worker.ask("begin one"), "ok");
            assert_eq!(worker.ask("list l"), "ok");
            if comes {
                scratch.write("d1/new", "");
            }
            assert_eq!(worker.ask("runs /bin/sh own.sh"), "ok");
            assert_eq!(worker.ask("end one"), "ok");
            let gaps = worker.watched.seen("one", &[], &[]).gaps;
            let is_told = gaps == ["moved: d1: its list of names changed while the work ran"];
            assert_eq!((is_told, gaps.is_empty()), (comes, !comes), "{own}: {gaps:?}");
            worker.end();
        }
    }
}

/// The same, and before that somebody else turned the link and turned it back. The unit can have seen the other place, and nobody looks
/// at that link again at the end, since the unit has made it another one itself.
#[test]
fn a_link_that_somebody_turned_and_turned_back_before_the_unit_changed_it_itself_is_a_gap() {
    for (number, own) in ITS_OWN.iter().enumerate() {
        let (scratch, settings) = with_a_link_of_its_own(&format!("turned-before-own-{number}"), own);
        let mut worker = start(&settings, &scratch.at);
        for (unit, turns) in [("one", false), ("two", true), ("three", false)] {
            assert_eq!(worker.ask(&format!("begin {unit}")), "ok");
            assert_eq!(worker.ask("read l/m"), "ok");
            if turns {
                turn(&scratch, "l", "d2");
                turn(&scratch, "l", "d1");
            }
            assert_eq!(worker.ask("runs /bin/sh own.sh"), "ok");
            assert_eq!(worker.ask(&format!("end {unit}")), "ok");
            let gaps = worker.watched.seen(unit, &[], &[]).gaps;
            let gap = "moved: l: what is at the path changed while the work ran".to_owned();
            assert_eq!((gaps.contains(&gap), gaps.is_empty()), (turns, !turns), "{own}: unit {unit}: {gaps:?}");
        }
        worker.end();
    }
}

/// The same for the names in the directory that the link leads to: by the end of the unit the link leads there no more, or has another
/// stamp by the unit itself.
#[test]
fn a_name_that_came_to_a_directory_before_the_unit_changed_the_link_to_it_itself_is_a_gap() {
    for (number, own) in ITS_OWN.iter().enumerate() {
        let (scratch, settings) = with_a_link_of_its_own(&format!("listed-before-own-{number}"), own);
        let mut worker = start(&settings, &scratch.at);
        for (unit, comes) in [("one", false), ("two", true), ("three", false)] {
            assert_eq!(worker.ask(&format!("begin {unit}")), "ok");
            assert_eq!(worker.ask("list l"), "ok");
            if comes {
                scratch.write("d1/new", "");
            }
            assert_eq!(worker.ask("runs /bin/sh own.sh"), "ok");
            assert_eq!(worker.ask(&format!("end {unit}")), "ok");
            let gaps = worker.watched.seen(unit, &[], &[]).gaps;
            let is_of_the_list = |gap: &String| gap.ends_with(": its list of names changed while the work ran");
            println!("{own}: unit {unit}: {gaps:?}");
            assert_eq!(
                (gaps.iter().any(is_of_the_list), gaps.is_empty()),
                (comes, !comes),
                "{own}: unit {unit}: {gaps:?}"
            );
        }
        worker.end();
    }
}

/// Of a path that is a link itself, one unit can ask where it leads and what is at its end. Another content there is seen where the
/// link stays as it is, by the next unit and at the end of a unit that is under way.
#[test]
fn what_is_behind_a_link_is_looked_at_again_where_somebody_asked_for_it() {
    let (scratch, settings) = ready("behind-a-link");
    std::os::unix::fs::symlink("a.txt", scratch.at.join("l")).unwrap();
    std::thread::sleep(std::time::Duration::from_millis(100));
    let path = scratch.at.join("l").into_os_string().into_encoded_bytes();
    let now = || answer::file(&path, &answer::stat(&path, true));
    let (mut worker, mut lists) = (start(&settings, &scratch.at), Lists::default());
    let mut contents = Vec::new();
    for (name, content) in [("one", "one"), ("two", "two"), ("three", "two")] {
        scratch.write("a.txt", content);
        for order in [format!("begin {name}"), "read l".to_owned()] {
            assert_eq!(worker.ask(&order), "ok", "{order}");
        }
        let there = now();
        if name == "three" {
            scratch.write("a.txt", "another one while the unit runs");
        }
        assert_eq!(worker.ask(&format!("end {name}")), "ok");
        let seen = worker.watched.seen(name, &[], &[]);
        let has_moved = seen.gaps.iter().any(|gap| gap.starts_with("moved") && gap.contains("its content changed"));
        assert_eq!(has_moved, name == "three", "{name}: {:?}", seen.gaps);
        let facts = lists.all(&seen);
        if !has_moved {
            assert_eq!(asked(&facts, &Ask::Link("l".into())), Some(Got::Found("link a.txt".to_owned())), "{name}");
            assert_eq!(asked(&facts, &Ask::File("l".into())), Some(there.clone()), "{name}");
        }
        contents.push(there);
    }
    assert_ne!(contents[0], contents[1]);
    worker.end();
}

/// What somebody can do to the file `a.txt` that is another one for a while, and how it comes back with what it held.
const FOR_A_WHILE: [(&str, &str, &str); 6] = [
    ("written", "echo z > a.txt", "echo a > a.txt"),
    (
        "written, with its old time",
        "touch -r a.txt old; echo z > a.txt; touch -r old a.txt",
        "echo a > a.txt; touch -r old a.txt",
    ),
    ("away", "mv a.txt old", "mv old a.txt"),
    ("another one in its place", "mv a.txt old; echo z > a.txt", "mv old a.txt"),
    ("a copy in its place", "cp -p a.txt old; echo z > next; mv next a.txt", "mv old a.txt"),
    ("behind a link in its place", "mv a.txt old; ln -s b.txt a.txt", "mv old a.txt"),
];

fn sh(at: &std::path::Path, line: &str) {
    assert!(
        std::process::Command::new("/bin/sh").args(["-c", line]).current_dir(at).status().unwrap().success(),
        "{line}"
    );
}

/// The unit can have read what the file held in between. At the end it holds what it held, and only its stamp says that somebody was
/// there. An earlier unit of the run read it too, so what it holds is known by then and nobody reads it again.
#[test]
fn a_file_that_was_another_one_for_a_while_is_a_gap_for_the_unit_that_ran() {
    for (number, (how, does, undoes)) in FOR_A_WHILE.iter().enumerate() {
        for is_known in [false, true] {
            let (scratch, settings) = ready(&format!("for-a-while-{number}-{is_known}"));
            std::thread::sleep(std::time::Duration::from_millis(100));
            let mut worker = start(&settings, &scratch.at);
            let mut gaps_of = |unit: &str, file: &str, changes: bool| {
                assert_eq!(worker.ask(&format!("begin {unit}")), "ok");
                assert_eq!(worker.ask(&format!("read {file}")), "ok");
                if changes {
                    sh(&scratch.at, does);
                    assert_eq!(worker.ask("runs /bin/cat a.txt"), "ok"); // whatever is there now
                    sh(&scratch.at, undoes);
                }
                assert_eq!(worker.ask(&format!("end {unit}")), "ok");
                worker.watched.seen(unit, &[], &[]).gaps
            };
            let first = if is_known { "a.txt" } else { "b.txt" };
            assert_eq!(gaps_of("one", first, false), Vec::<String>::new(), "{how}, known {is_known}");
            let gaps = gaps_of("two", "a.txt", true);
            assert!(gaps.iter().any(|gap| gap.starts_with("moved: a.txt: ")), "{how}, known {is_known}: {gaps:?}");
            assert_eq!(
                gaps_of("three", "a.txt", false),
                Vec::<String>::new(),
                "{how}, known {is_known}: nobody was there"
            );
            worker.end();
        }
    }
}

/// How a unit comes to a directory: where the worker starts, what it does before, and the call that goes from there.
const STANDS: [(&str, &str, &[&str], &str); 9] = [
    ("where it starts", "w", &[], "read b"),
    ("where it starts, by the kernel's link", "w", &[], "read /proc/self/cwd/b"),
    ("where it goes", ".", &["goes w"], "read b"),
    ("where it goes by a link", ".", &["goes way"], "read b"),
    ("what it opened", ".", &["hold w"], "read-held b"),
    ("what it opened by a link", ".", &["hold way"], "read-held b"),
    ("what it opened, by the kernel's link", ".", &["hold w"], "read-by-fd b"),
    ("what it opened to go on from there alone", ".", &["hold-path w"], "read-held b"),
    ("what it opened, and lists it", ".", &["hold w"], "list-held"),
];

/// Somebody moves the directory in which the unit is, or takes it away, and puts another one there. The unit goes on in the old one,
/// and a new run would be in the other one.
#[test]
fn a_directory_that_somebody_moves_while_the_work_is_in_it_is_a_gap() {
    let comes = [
        ("moved", "mv w old; mkdir w; echo N > w/b", ""),
        ("moved, and the unit asks for it by the new name too", "mv w old; mkdir w; echo N > w/b", "list {at}/old"),
        ("taken away", "rm -r w; mkdir w; echo N > w/b", ""),
        ("the one above moved", "mv up old; mkdir -p up/w; echo N > up/w/b", ""),
    ];
    for way in [Way::Notify, Way::Trace] {
        for (what, dir, before, order) in STANDS {
            for (nth, (how, line, also)) in comes.into_iter().enumerate() {
                let above = how.contains("above");
                for when in ["never", "in the unit", "before it"].into_iter().skip(nth.min(1)) {
                    let (scratch, mut settings) = ready("stands");
                    settings.way = way;
                    sh(&scratch.at, "mkdir -p up/w; echo W > up/w/b; ln -s w up/way");
                    let root = scratch.at.join("up");
                    let mut worker = start(&settings, &root.join(dir));
                    let mut run = |unit: &str, orders: &[&str]| {
                        assert_eq!(worker.ask(&format!("begin {unit}")), "ok");
                        orders.iter().for_each(|order| assert_eq!(worker.ask(order), "ok", "{order}"));
                    };
                    let change = || sh(if above { &scratch.at } else { &root }, line);
                    run("one", before);
                    let also = also.replace("{at}", root.to_str().unwrap());
                    let also = Some(also.as_str()).filter(|also| when != "never" && !also.is_empty());
                    if when == "in the unit" {
                        change();
                        also.iter().for_each(|order| assert_eq!(worker.ask(order), "ok", "{order}"));
                    }
                    assert_eq!(worker.ask(order), "ok");
                    assert_eq!(worker.ask("end one"), "ok");
                    let mut gaps = worker.watched.seen("one", &[], &[]).gaps;
                    if when == "before it" {
                        assert_eq!(gaps, Vec::<String>::new(), "{way:?}, {what}, {how}: nobody was there");
                        change();
                        for order in ["begin two"].into_iter().chain(also).chain([order, "end two"]) {
                            assert_eq!(worker.ask(order), "ok", "{order}");
                        }
                        gaps = worker.watched.seen("two", &[], &[]).gaps;
                    }
                    let is_named = gaps.iter().any(|gap| gap.starts_with("moved: "));
                    assert_eq!(is_named, when != "never", "{way:?}, {what}, {how}, {when}: {gaps:?}");
                    assert!(is_named || gaps.is_empty(), "{way:?}, {what}, {how}, {when}: {gaps:?}");
                    worker.end();
                }
            }
        }
    }
}

/// The unit has two directories, and somebody gives the second one the name that the first one had when the unit went from there. It reads
/// a file in the second one by that name, and a new run looks for it in the other one that has the second name now.
#[test]
fn a_directory_that_gets_the_name_of_one_that_the_unit_used_is_a_gap() {
    const COMES: &str = "mv one old; mv two one; mkdir two; echo N > two/b";
    const BACK: &str = "rm -r two; mv one two; mv old one; echo N > two/b";
    for way in [Way::Notify, Way::Trace] {
        let comes = [("nobody", "true", "true"), ("stays", COMES, "true"), ("goes back", COMES, BACK)];
        // Where it starts in the first one, no question is about that one itself.
        let first: [(&str, &[&str]); 2] = [(".", &["hold one", "read-held none"]), ("one", &["read none"])];
        for ((what, comes, goes), (dir, first)) in comes.into_iter().flat_map(|one| first.map(|first| (one, first))) {
            let (scratch, mut settings) = ready("stands-name");
            settings.way = way;
            sh(&scratch.at, "mkdir one two; echo E > two/b");
            let mut worker = start(&settings, &scratch.at.join(dir));
            // By way of the root, about which there is only the look at itself.
            let root = format!("goes {}", scratch.at.display());
            for order in ["begin unit"].iter().chain(first).chain(&[&root, "goes two"]) {
                assert_eq!(worker.ask(order), "ok", "{order}");
            }
            sh(&scratch.at, comes);
            assert_eq!(worker.ask("read b"), "ok");
            sh(&scratch.at, goes);
            assert_eq!(worker.ask("end unit"), "ok");
            let gaps = worker.watched.seen("unit", &[], &[]).gaps;
            assert_eq!(!gaps.is_empty(), what != "nobody", "{way:?}, {what}, from {dir}: {gaps:?}");
            let is_it = |gap: &String| gap.starts_with("moved: one: somebody else moved this directory");
            assert!(what != "stays" || gaps.iter().any(is_it), "{way:?}, from {dir}: {gaps:?}");
            worker.end();
        }
    }
}

/// Between two units somebody puts another directory at the name of one that the first unit used. The second unit comes to the new one
/// by that name, as a new run does.
#[test]
fn a_directory_that_was_replaced_before_the_unit_came_to_it_is_no_gap() {
    for way in [Way::Notify, Way::Trace] {
        // By a link nothing but the look through it says which directory is there now.
        let all = [("goes w", "read b"), ("hold w", "read-held b"), ("hold-path w", "read-held b")];
        for (comes, reads) in all.into_iter().chain([("goes way", "read b"), ("hold way", "read-held b")]) {
            let (scratch, mut settings) = ready("stands-replaced");
            settings.way = way;
            sh(&scratch.at, "mkdir w; echo W > w/b; ln -s w way");
            let mut worker = start(&settings, &scratch.at);
            for unit in ["one", "two"] {
                let orders =
                    [&format!("begin {unit}"), comes, reads, "goes /", &format!("goes {}", scratch.at.display())];
                for order in orders.into_iter().chain([&*format!("end {unit}")]) {
                    assert_eq!(worker.ask(order), "ok", "{order}");
                }
                let gaps = worker.watched.seen(unit, &[], &[]).gaps;
                assert_eq!(gaps, Vec::<String>::new(), "{way:?}, {comes}, unit {unit}");
                sh(&scratch.at, "mv w old; mkdir w; echo N > w/b");
            }
            worker.end();
        }
    }
}

/// The kernel gives the number of a directory that is gone to the next one. That one is not the old one under another name.
#[test]
fn a_directory_that_got_the_number_of_another_one_was_not_moved() {
    use std::os::unix::fs::MetadataExt;
    let (scratch, settings) = ready("stands-number");
    let number = |name: &str| std::fs::metadata(scratch.at.join(name)).unwrap().ino();
    let on = std::process::Command::new("stat").args(["-f", "-c", "%T"]).arg(&scratch.at).output().unwrap().stdout;
    let on = String::from_utf8(on).unwrap();
    if !["ext2/ext3", "btrfs", "xfs", "f2fs"].contains(&on.trim()) {
        println!("UNKNOWN: the recorder does not know whether {} gives a number again", on.trim());
        return;
    }
    let mut worker = start(&settings, &scratch.at);
    for turn in 0..50 {
        let (one, two) = (format!("one{turn}"), format!("two{turn}"));
        sh(&scratch.at, &format!("mkdir {one}"));
        let was = number(&one);
        for order in ["begin", "list", "end"].map(|word| format!("{word} {one}")) {
            assert_eq!(worker.ask(&order), "ok", "{order}");
        }
        sh(&scratch.at, &format!("rmdir {one}; mkdir {two}; echo b > {two}/b"));
        let is_again = number(&two) == was;
        for order in [&format!("begin {two}"), &format!("hold {two}"), "read-held b", &format!("end {two}")] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        assert_eq!(worker.watched.seen(&two, &[], &[]).gaps, Vec::<String>::new(), "the same number: {is_again}");
        if is_again {
            worker.end();
            return;
        }
    }
    println!("UNKNOWN: this file system gave no number again");
    worker.end();
}

/// Whether this is the test `name` in a process with mounts of its own. Where it is not, it runs the test in one, and says why it could not
/// where that is so.
fn has_its_own_mounts(name: &str) -> bool {
    const INSIDE: &str = "OBSERVER_TEST_HAS_ITS_OWN_MOUNTS";
    if std::env::var_os(INSIDE).is_some() {
        return true;
    }
    let mut alone = std::process::Command::new("unshare");
    alone
        .args(["-Urm", "--propagation", "unchanged"])
        .arg(std::env::current_exe().unwrap())
        .args(["--exact", name, "--nocapture"])
        .env(INSIDE, "yes");
    let done = alone.output().expect("a process with mounts of its own");
    let said = format!("{}{}", String::from_utf8_lossy(&done.stdout), String::from_utf8_lossy(&done.stderr));
    if let Some(why) = said.lines().find(|line| line.starts_with("UNKNOWN: ") || line.starts_with("unshare: ")) {
        println!("UNKNOWN: no test with an overlay here: {why}");
        return false;
    }
    assert!(done.status.success() && said.contains("1 passed"), "{said}");
    false
}

/// An overlay at `on/all` in the scratch directory, on a file system in memory. The files `below` are in the layer below, and those
/// `above` are made through the overlay, so only in the layer on top, each with the directories that it is in and its name as its
/// bytes. What changes after it gets a time of a later tick. Nothing where the kernel refuses one.
fn overlay(scratch: &Scratch, below: &[&str], above: &[&str]) -> Option<PathBuf> {
    let on = scratch.at.join("on");
    let mount = |kind: &std::ffi::CStr, at: &std::path::Path, options: &str| {
        let text = |it: &str| std::ffi::CString::new(it).unwrap();
        let (at, options) = (text(at.to_str().unwrap()), text(options));
        let done = unsafe { libc::mount(c"none".as_ptr(), at.as_ptr(), kind.as_ptr(), 0, options.as_ptr().cast()) };
        (done == 0).then_some(()).ok_or_else(|| println!("UNKNOWN: {kind:?}: {}", std::io::Error::last_os_error()))
    };
    let files = |at: &std::path::Path, all: &[&str]| {
        for name in all {
            std::fs::create_dir_all(at.join(name).parent().unwrap()).unwrap();
            std::fs::write(at.join(name), name).unwrap();
        }
    };
    std::fs::create_dir(&on).unwrap();
    mount(c"tmpfs", &on, "").ok()?;
    ["low", "up", "work", "all"].iter().for_each(|dir| std::fs::create_dir(on.join(dir)).unwrap());
    files(&on.join("low"), below);
    let layers = format!("lowerdir={0}/low,upperdir={0}/up,workdir={0}/work,userxattr", on.display());
    mount(c"overlay", &on.join("all"), &layers).ok()?;
    files(&on.join("all"), above);
    std::thread::sleep(std::time::Duration::from_millis(15));
    Some(on.join("all"))
}

/// Takes away what [`overlay`] mounted.
fn unmount(scratch: &Scratch) {
    for at in ["on/all", "on"] {
        let at = std::ffi::CString::new(scratch.at.join(at).to_str().unwrap()).unwrap();
        assert_eq!(unsafe { libc::umount2(at.as_ptr(), libc::MNT_DETACH) }, 0, "{}", std::io::Error::last_os_error());
    }
}

/// On an overlay the first write into a directory from below gives it a new time of birth. It is the same one, and has its name. And the
/// directory above it gets a new time of a change and keeps that of the last write, as after a move.
#[test]
fn a_directory_of_an_overlay_that_gets_its_first_write_was_not_moved() {
    if !has_its_own_mounts("a_directory_of_an_overlay_that_gets_its_first_write_was_not_moved") {
        return;
    }
    for way in [Way::Notify, Way::Trace] {
        let (scratch, mut settings) = ready("stands-overlay");
        settings.way = way;
        let Some(all) = overlay(&scratch, &["w/b"], &[]) else { return };
        let dir = all.join("w");
        let born = || std::fs::metadata(&dir).unwrap().created().unwrap();
        let was = born();
        let mut worker = start(&settings, &dir);
        for order in ["begin one", "read b", "hold .", "make c", "read b", "read-held b", "list-held", "end one"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        assert_ne!(born(), was, "it is as old as before, so this shows nothing");
        assert_eq!(worker.watched.seen("one", &[], &[]).gaps, Vec::<String>::new(), "{way:?}");
        worker.end();
        unmount(&scratch);
    }
}

/// What a stranger does on an overlay while the unit reads there is a gap: the first write into a directory from below, which the recorder
/// cannot tell from other rights, and a move of a directory away and back.
#[test]
fn a_directory_of_an_overlay_that_a_stranger_moved_or_wrote_in_from_below_is_a_gap() {
    use std::fs::{rename, write};
    use std::os::unix::fs::MetadataExt;
    if !has_its_own_mounts("a_directory_of_an_overlay_that_a_stranger_moved_or_wrote_in_from_below_is_a_gap") {
        return;
    }
    type Does = fn(&std::path::Path);
    let writes: Does = |all| write(all.join("v/y"), "y").unwrap();
    let moves: Does =
        |all| rename(all.join("m"), all.join("n")).and_then(|()| rename(all.join("n"), all.join("m"))).unwrap();
    // What the stranger does, to which directory, and the gap. What is below the directory in which the worker is comes from the list
    // of all units.
    let cases = [
        (
            "writes from below",
            writes,
            ".",
            "on/all: somebody else moved this directory or gave it other rights, or did so for a while, while the work used it",
        ),
        ("moves", moves, "m", "on/all/m/f: what belongs to no unit changed it while this one ran"),
    ];
    let mut ways = Vec::new();
    for way in [Way::Notify, Way::Trace] {
        let (scratch, mut settings) = ready(&format!("stands-overlay-stranger-{way:?}"));
        settings.way = way;
        // `m` is only in the layer on top.
        let Some(all) = overlay(&scratch, &["w/b", "v/u"], &["m/f"]) else { return };
        ways.push((scratch, settings, all));
    }
    // Both ways at once: most of the time each one waits for a program to start.
    std::thread::scope(|scope| {
        for (_, settings, all) in &ways {
            scope.spawn(move || {
                let mut worker = start(settings, all);
                for (unit, (what, does, dir, gap)) in ["one", "two"].into_iter().zip(cases) {
                    let times = || {
                        let it = std::fs::metadata(all.join(dir)).unwrap();
                        (it.ino(), (it.mtime(), it.mtime_nsec()), (it.ctime(), it.ctime_nsec()))
                    };
                    for order in [&format!("begin {unit}")[..], "read m/f", "read w/b"] {
                        assert_eq!(worker.ask(order), "ok", "{order}");
                    }
                    let was = times();
                    does(all);
                    let (number, written, changed) = times();
                    let way = settings.way;
                    assert!(
                        (number, written) == (was.0, was.1) && changed != was.2,
                        "{way:?}, {what}: this shows nothing"
                    );
                    for order in ["read m/f", "read w/b", &format!("end {unit}")] {
                        assert_eq!(worker.ask(order), "ok", "{order}");
                    }
                    let gaps = worker.watched.seen(unit, &[], &[]).gaps;
                    assert!(gaps.contains(&format!("moved: {gap}")), "{way:?}, {what}: {gaps:?}");
                }
                worker.end();
            });
        }
    });
    ways.iter().for_each(|(scratch, ..)| unmount(scratch));
}

/// What a unit does itself to a directory that it made is no gap.
#[test]
fn a_directory_that_the_unit_made_and_moves_is_no_gap() {
    for way in [Way::Notify, Way::Trace] {
        for last in ["runs /bin/mv {at}/own {at}/other", "runs /bin/rm -r {at}/own", "runs /bin/mv {at}/up {at}/other"]
        {
            let (scratch, mut settings) = ready("stands-own");
            settings.way = way;
            let mut worker = start(&settings, &scratch.at);
            let last = last.replace("{at}", scratch.at.to_str().unwrap());
            let own = if last.contains("/up") { "up/own" } else { "own" };
            let orders =
                ["begin one", "dir up", &format!("dir {own}"), &format!("goes {own}"), "make b", "hold .", &last];
            orders.iter().for_each(|order| assert_eq!(worker.ask(order), "ok", "{order}"));
            // To list a directory that is gone is a gap of its own.
            let lists = (!last.contains("/rm")).then_some("list-held");
            for order in ["read b", "read-held b"].into_iter().chain(lists).chain(["end one"]) {
                assert_eq!(worker.ask(order), "ok", "{order}");
            }
            assert_eq!(worker.watched.seen("one", &[], &[]).gaps, Vec::<String>::new(), "{way:?}, {last}");
            worker.end();
        }
    }
}

/// What a unit can do itself to the file `a.txt` that leaves what it holds. Each gives it another stamp.
const LEAVES_IT: [&str; 6] = [
    "ln a.txt k",
    "ln a.txt k; rm k",
    "ln a.txt k; mv k j; rm j",
    "ln a.txt k; echo b > j; mv j k; rm k",
    "touch a.txt",
    "chmod 644 a.txt",
];

/// A unit that links a file elsewhere and takes that away again comes to rest: what it does itself is no gap, whoever asked for the
/// file before and after it.
#[test]
fn what_a_unit_does_to_a_file_itself_that_leaves_what_it_holds_is_no_gap() {
    use std::os::unix::fs::MetadataExt;
    for (number, own) in LEAVES_IT.iter().enumerate() {
        let (scratch, settings) = ready(&format!("leaves-it-{number}"));
        scratch.write("own.sh", &format!("rm -f k j; {own}"));
        std::thread::sleep(std::time::Duration::from_millis(100));
        let changed = || {
            let there = std::fs::metadata(scratch.at.join("a.txt")).unwrap();
            (there.ctime(), there.ctime_nsec())
        };
        let (mut worker, mut lists) = (start(&settings, &scratch.at), Lists::default());
        for (number, orders) in [
            ["read a.txt"].as_slice(),
            &["read a.txt", "runs /bin/sh own.sh"],
            &["read a.txt", "runs /bin/sh own.sh", "read a.txt"],
            &["runs /bin/sh own.sh", "read a.txt", "runs /bin/sh own.sh"],
            &["read a.txt", "runs /bin/sh own.sh", "runs /bin/sh own.sh", "read a.txt"],
            &["read a.txt"],
        ]
        .iter()
        .enumerate()
        {
            let was = changed();
            for order in std::iter::once(&*format!("begin {number}")).chain(orders.iter().copied()) {
                assert_eq!(worker.ask(order), "ok", "{own}: {order}");
            }
            assert_eq!(worker.ask(&format!("end {number}")), "ok");
            assert_eq!(was != changed(), orders.len() > 1, "{own}, {orders:?}: this shows nothing");
            let seen = worker.watched.seen(&number.to_string(), &[], &[]);
            assert_eq!(seen.gaps, Vec::<String>::new(), "{own}, unit {number}: {orders:?}");
            if orders[0] == "read a.txt" {
                let there = answer::stat(scratch.at.join("a.txt").as_os_str().as_encoded_bytes(), true);
                let holds = answer::file(scratch.at.join("a.txt").as_os_str().as_encoded_bytes(), &there);
                let said = asked(&lists.all(&seen), &Ask::File("a.txt".into()));
                assert_eq!(said, Some(holds), "{own}, unit {number}: {orders:?}");
            }
        }
        worker.end();
    }
}

/// A unit can read a file by a descriptor that it had before it gave the file another name. No call names the file then, so it is compared
/// at the end of the unit as well, also where it holds again by then what it held, and where who wrote to it set its time back. The same where the unit takes that name, or the file
/// itself, away afterwards.
#[test]
fn a_file_that_a_unit_linked_and_still_holds_open_is_looked_at_again_at_its_end() {
    for (number, (after, then)) in
        [("", ""), ("rm k", ""), ("", "rm k"), ("", "rm a.txt"), ("", "mv a.txt n"), ("", "echo b > k")]
            .iter()
            .enumerate()
    {
        for (changes, goes_back, hides) in
            [(false, false, false), (true, false, false), (true, true, false), (true, false, true), (true, true, true)]
        {
            if hides && number > 0 {
                continue; // the same comparison, whatever the unit does
            }
            let (scratch, settings) = ready(&format!("holds-it-{number}-{changes}-{goes_back}-{hides}"));
            let until = |name: &str| format!("while ! test -e {name}; do sleep 0.01; done");
            let (go, on) = (until("go"), until("on"));
            scratch.write(
                "own.sh",
                &format!(
                    "exec 3<a.txt; ln a.txt k; {after}\n: > held; {go}; cat <&3 > got; : > has-read; {on}; {then}"
                ),
            );
            std::thread::sleep(std::time::Duration::from_millis(100));
            let mut worker = start(&settings, &scratch.at);
            assert_eq!(worker.ask("begin one"), "ok");
            std::thread::scope(|scope| {
                scope.spawn(|| {
                    let waits_for = |name: &str| {
                        while !scratch.at.join(name).exists() {
                            std::thread::sleep(std::time::Duration::from_millis(1));
                        }
                    };
                    let puts = |name: &str, what: &str| std::fs::write(scratch.at.join(name), what).unwrap();
                    waits_for("held");
                    let file = || std::fs::File::options().write(true).open(scratch.at.join("a.txt")).unwrap();
                    let was = file().metadata().unwrap().modified().unwrap();
                    if changes {
                        puts("a.txt", "z\n");
                    }
                    if hides {
                        file().set_modified(was).unwrap();
                    }
                    puts("go", "");
                    waits_for("has-read");
                    if goes_back {
                        puts("a.txt", "a\n");
                        if hides {
                            file().set_modified(was).unwrap();
                        }
                    }
                    puts("on", "");
                });
                assert_eq!(worker.ask("runs /bin/sh own.sh"), "ok");
            });
            assert_eq!(worker.ask("end one"), "ok");
            let read = std::fs::read_to_string(scratch.at.join("got")).unwrap();
            assert_eq!(read, if changes { "z\n" } else { "a\n" }, "{after}, {then}: this shows nothing");
            let gaps = worker.watched.seen("one", &[], &[]).gaps;
            let has_moved = gaps.iter().any(|gap| gap.starts_with("moved: a.txt: "));
            assert_eq!(has_moved, changes, "{after}, {then}, back {goes_back}, hides {hides}: {gaps:?}");
            worker.end();
        }
    }
}

/// A unit that gives a file another name asks for it once and not anew after each such call.
#[test]
fn a_file_that_a_unit_links_often_is_one_question() {
    let (scratch, settings) = ready("links-often");
    scratch.write("own.sh", "for n in 1 2 3 4 5 6 7 8; do ln a.txt k; cat a.txt; rm k; done");
    std::thread::sleep(std::time::Duration::from_millis(100));
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "runs /bin/sh own.sh", "end one"] {
        assert_eq!(worker.ask(order), "ok");
    }
    let seen = worker.watched.seen("one", &[], &[]);
    assert_eq!(seen.gaps, Vec::<String>::new());
    assert_eq!(files(&seen.asked).iter().filter(|name| *name == "a.txt").count(), 1);
    worker.end();
}

/// Units that run at the same time can give one file another stamp by turns, as clones of one repository do. The call of the one is on its
/// way while the other asks for the file, so that one finds the stamp from before it.
#[test]
fn units_that_link_the_same_file_at_the_same_time_have_no_gap() {
    let (scratch, mut settings) = ready("link-by-turns");
    settings.accepted.push(observer::PLUG_IN.to_owned()); // the shell that starts them reads for all
    std::thread::sleep(std::time::Duration::from_millis(100));
    let units = ["one", "two", "three", "four"];
    let line: String = units.iter().map(|unit| format!("{} links-often {unit} a.txt 300 & ", *ODD)).collect();
    let command = ["/bin/sh".into(), "-c".into(), std::ffi::OsString::from(format!("{line} wait"))];
    let mark = settings.mark.clone().unwrap().into_os_string();
    let env = [("PATH".to_owned(), "/usr/bin:/bin".into()), (observer::MARK.to_owned(), mark)];
    let mut watched = observer::start(&command, &scratch.at, &env, &settings, false).unwrap();
    assert_eq!(watched.wait().unwrap(), 0);
    let gaps: Vec<_> = units.iter().flat_map(|unit| watched.seen(unit, &[], &[]).gaps).collect();
    assert_eq!(gaps, Vec::<String>::new());
}

/// The same, and somebody else had other content in the file for a while before the unit did that. Nobody looks at the answer from before
/// it at the end, since the unit has given the file another stamp itself.
#[test]
fn a_file_that_was_another_one_before_the_unit_gave_it_another_stamp_itself_is_a_gap() {
    for (number, own, hides) in
        LEAVES_IT.iter().enumerate().flat_map(|one| [(one.0, one.1, false), (one.0, one.1, true)])
    {
        let (scratch, settings) = ready(&format!("before-its-own-{number}-{hides}"));
        scratch.write("own.sh", &format!("rm -f k j; {own}"));
        std::thread::sleep(std::time::Duration::from_millis(100));
        let mut worker = start(&settings, &scratch.at);
        for (unit, changes) in [("one", false), ("two", true), ("three", false)] {
            assert_eq!(worker.ask(&format!("begin {unit}")), "ok");
            assert_eq!(worker.ask("read a.txt"), "ok");
            if changes {
                sh(&scratch.at, "touch -r a.txt old; echo z > a.txt");
                assert_eq!(worker.ask("read a.txt"), "ok");
                sh(&scratch.at, if hides { "echo a > a.txt; touch -r old a.txt" } else { "echo a > a.txt" });
            }
            assert_eq!(worker.ask("runs /bin/sh own.sh"), "ok");
            assert_eq!(worker.ask(&format!("end {unit}")), "ok");
            let gaps = worker.watched.seen(unit, &[], &[]).gaps;
            let has_moved = gaps.iter().any(|gap| gap.starts_with("moved: a.txt: "));
            assert_eq!(
                (has_moved, gaps.is_empty()),
                (changes, !changes),
                "{own}, hides {hides}: unit {unit}: {gaps:?}"
            );
        }
        worker.end();
    }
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

/// Only the very text of the gap, or a beginning that ends with `*`: the path alone is the start of the text and takes nothing.
#[test]
fn what_moved_and_is_accepted_by_its_name_is_no_question() {
    let uuid = "moved: /proc/sys/kernel/random/uuid";
    for (accepted, is_question, is_whole) in
        [(&format!("{uuid}: *")[..], false, true), (uuid, true, false), ("moved", true, true), ("host", true, false)]
    {
        let (scratch, mut settings) = ready(&format!("accepted-{}", accepted.len()));
        settings.accepted = vec![accepted.to_owned()];
        let mut worker = start(&settings, &scratch.at);
        for order in ["begin one", "read /proc/sys/kernel/random/uuid", "wait", "end one"] {
            worker.ask(order);
        }
        let one = worker.watched.seen("one", &[], &[]);
        let ask = Ask::File("/proc/sys/kernel/random/uuid".to_owned());
        assert_eq!(asked(&one.asked, &ask).is_some(), is_question, "{accepted}: {:?}", one.asked);
        assert_eq!(one.gaps.is_empty(), is_whole, "{accepted}: {:?}", one.gaps);
        assert_eq!(
            one.accepted.iter().any(|what| what.starts_with("moved: /proc/sys/kernel/random/uuid")),
            is_whole,
            "{accepted}"
        );
        worker.end();
    }
}

#[test]
fn a_file_that_the_client_does_not_want_compared_is_named_as_in_the_record() {
    let (scratch, mut settings) = ready("not-compared");
    scratch.write("lib/one.txt", "one\n");
    scratch.write("doc/two.txt", "two\n");
    // A path, and not the start of one: `b` is not `b.txt`, and `doc` is not `doc/two.txt`. `lib/*` takes all below `lib`.
    let accepted = ["file: a.txt", "file: b", "file: /proc/self/cgroup", "file: lib/*", "file: doc"];
    settings.accepted = accepted.map(str::to_owned).to_vec();
    let mut worker = start(&settings, &scratch.at);
    let reads = ["read a.txt", "read b.txt", "read /proc/self/cgroup", "read lib/one.txt", "read doc/two.txt"];
    for order in [&["begin one"][..], &reads, &["end one"]].concat() {
        worker.ask(order);
    }
    let one = worker.watched.seen("one", &[], &[]);
    let files = files(&one.asked);
    assert!(files.contains(&"b.txt".to_owned()) && files.contains(&"doc/two.txt".to_owned()), "{files:?}");
    assert!(!files.iter().any(|file| ["a.txt", "lib/one.txt"].contains(&file.as_str())), "{files:?}");
    // No name of the scratch directory: the record holds where the project is at another place.
    let accepted: Vec<&str> = one.accepted.iter().map(String::as_str).collect();
    assert_eq!(accepted, ["file: /proc/self/cgroup", "file: a.txt", "file: lib/one.txt"]);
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
        &[&STARTS_ANOTHER_THREAD, "begin one", "ask a.txt", "end one", "begin two", "ask b.txt", "end two"],
        "helper-by-its-second-thread",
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

/// The kernel cuts the name of a program behind 15 bytes, also in the middle of a letter. What is no text then is still a
/// process, which can hold what it read.
#[test]
fn a_helper_whose_name_is_cut_in_the_middle_of_a_letter_counts_as_any_other() {
    for (program, name) in [("abcdefghijklmno", "helper-named"), ("abcdefghijklmn\u{e9}", "helper-cut")] {
        for is_first in [true, false] {
            let (scratch, settings) = ready(name);
            std::os::unix::fs::symlink("/bin/sh", scratch.at.join(program)).unwrap();
            let line = "while read what; do test -n \"$kept\" || read kept < $what; echo $kept; done";
            scratch.write("helper.sh", line);
            let mut worker = start(&settings, &scratch.at);
            let starts = format!("starts {} helper.sh", scratch.at.join(program).display());
            let begins = if is_first { [&*starts, "begin one"] } else { ["begin one", &*starts] };
            for order in begins.into_iter().chain(["ask a.txt", "end one", "begin two", "ask b.txt", "end two"]) {
                assert_eq!(worker.ask(order), "ok", "{order}");
            }
            let one = worker.watched.seen("one", &[], &[]);
            let runs_on = one.gaps.iter().any(|gap| gap.contains("left the process"));
            assert_eq!(runs_on, !is_first, "{program}: {:?}", one.gaps);
            let mut lists = Lists::default();
            drop(lists.all(&one));
            let two = worker.watched.seen("two", &[], &[]);
            let has = files(&lists.all(&two)).contains(&"a.txt".to_owned());
            assert!(has, "{program}, started first: {is_first}: `two` got what was in a.txt");
            worker.end();
        }
    }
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

/// A program that ends what it started looks at each process below it, and `stat` holds the priority too.
#[test]
fn the_priority_of_a_process_of_the_unit_is_a_question_and_that_of_another_one_a_gap() {
    let unit = |name: &str, work: &str| {
        format!("/bin/sh -c 'test -e $INCREMENTAL_MARK/begin/{name}; {work}; test -e $INCREMENTAL_MARK/end/{name}' $!")
    };
    let own = unit("own", "sleep 5 & cat /proc/$!/stat > /dev/null; kill $!; wait");
    let line =
        format!("sleep 5 & {}; {own}; kill $!; echo ok; read stop", unit("other", "cat /proc/$0/stat > /dev/null"));
    for accepts in [false, true] {
        let (_scratch, mut worker) = hand_out(&line, if accepts { "priority-family" } else { "priority-of" }, accepts);
        assert_eq!(worker.hear(), "ok");
        let own = worker.watched.seen("own", &[], &[]);
        assert_eq!(own.gaps, Vec::<String>::new());
        let nice = |asked: &[(Ask, Got)]| asked.iter().any(|(ask, _)| *ask == Ask::Host("nice".to_owned()));
        assert!(nice(&own.asked), "{:?}", own.asked);
        let other = worker.watched.seen("other", &[], &[]);
        assert_eq!(other.gaps, ["process: it asks for the priority of another process"], "accepts {accepts}");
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

/// Does these orders. Gives which of these files, below the project, the program of a unit used only to start, and the gaps
/// of the unit where the client answers for those. `is_accepted` says that it answers for what one program hands to another.
fn started(is_accepted: bool, orders: &[&str], unit: &str, files: &[&str]) -> (Vec<String>, Vec<String>) {
    static STARTED: std::sync::atomic::AtomicU32 = std::sync::atomic::AtomicU32::new(0);
    let number = STARTED.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
    let (scratch, mut settings) = ready(&format!("of-the-start-{number}"));
    settings.accepted.extend(is_accepted.then(|| observer::PLUG_IN.to_owned()));
    copy_program("/bin/true", &scratch.at.join("prog"));
    std::os::unix::fs::symlink("a.txt", scratch.at.join("link")).unwrap();
    std::fs::hard_link(scratch.at.join("a.txt"), scratch.at.join("other")).unwrap();
    scratch.write("tool/x", "x\n");
    scratch.write("tool/y", "y\n");
    scratch.write("look", "#!/bin/sh\ntest -e $INCREMENTAL_MARK/ready/one\n");
    std::fs::set_permissions(scratch.at.join("look"), std::os::unix::fs::PermissionsExt::from_mode(0o755)).unwrap();
    let mut worker = start(&settings, &scratch.at);
    for order in orders {
        assert_eq!(worker.ask(&order.replace("{d}", scratch.at.to_str().unwrap())), "ok", "{order}");
    }
    let files: Vec<PathBuf> = files.iter().map(|path| scratch.at.join(path)).collect();
    let at_start = worker.watched.at_start(unit, &files);
    let parts: Vec<PathBuf> = at_start.iter().map(|path| scratch.at.join(path)).collect();
    let gaps = worker.watched.seen(unit, &[], &parts).gaps;
    worker.end();
    (at_start, gaps)
}

#[test]
fn a_file_is_only_of_the_start_where_no_use_of_it_comes_after_the_look() {
    let cases: &[(&str, &[&str], &[&str])] = &[
        ("used before it only", &["begin one", "read a.txt", "ready one", "end one"], &["a.txt"]),
        ("the look never came", &["begin one", "read a.txt", "end one"], &[]),
        ("read again", &["begin one", "read a.txt", "read b.txt", "ready one", "read a.txt", "end one"], &["b.txt"]),
        ("read after it only", &["begin one", "ready one", "read a.txt", "end one"], &[]),
        ("only the first look counts", &["begin one", "ready one", "read a.txt", "ready one", "end one"], &[]),
        ("the program ran", &["begin one", "run ./prog", "ready one", "end one"], &["prog"]),
        ("the program runs once more", &["begin one", "run ./prog", "ready one", "run ./prog", "end one"], &[]),
        ("it is open", &["begin one", "hold a.txt", "ready one", "end one"], &[]),
        ("it was open", &["begin one", "hold a.txt", "let-go", "ready one", "end one"], &["a.txt"]),
        ("it is open by another name", &["begin one", "read a.txt", "hold other", "ready one", "end one"], &[]),
        (
            "a file of the kernel is open",
            &["begin one", "read a.txt", "hold /proc/self/stat", "ready one", "end one"],
            &[],
        ),
        ("a listing after it", &["begin one", "read a.txt", "ready one", "list .", "end one"], &["a.txt"]),
        (
            "read by the kernel's names",
            &["begin one", "read a.txt", "ready one", "read /proc/self/cwd/a.txt", "end one"],
            &[],
        ),
        ("the look of another unit", &["begin one", "read a.txt", "ready two", "end one"], &[]),
        ("a look before the begin", &["ready one", "begin one", "read a.txt", "end one"], &[]),
        ("a look from below", &["begin one", "read a.txt", "run ./look", "read b.txt", "end one"], &["a.txt"]),
        ("a look from above", &["begins one", "read a.txt", "ready one", "ask end"], &[]),
        ("the unit once more", &["begin one", "read a.txt", "begin one", "ready one", "end one"], &[]),
    ];
    for is_accepted in [false, true] {
        for (name, orders, wants) in cases {
            let (at_start, gaps) = started(is_accepted, orders, "one", &["a.txt", "b.txt", "prog"]);
            assert_eq!(at_start, *wants, "{name}, {is_accepted}");
            assert_eq!(gaps, Vec::<String>::new(), "{name}, {is_accepted}");
        }
    }
}

#[test]
fn what_the_program_used_before_the_unit_is_of_its_start_where_nobody_else_can_have_used_it() {
    let orders = ["read a.txt", "begin one", "ready one", "end one"];
    assert_eq!(started(true, &orders, "one", &["a.txt"]).0, ["a.txt"]);
    assert_eq!(started(false, &orders, "one", &["a.txt"]).0, Vec::<String>::new(), "it can be anybody's");
}

/// The same, where a unit beside it wrote that file just before. The client answers for the file as it was made, and the program
/// has what the other one wrote.
#[test]
fn what_the_program_used_before_the_unit_is_not_of_its_start_where_another_unit_wrote_it() {
    let writer = "#!/bin/sh\ntest -e $INCREMENTAL_MARK/begin/two\nwhile read one; do case $one in \
                  end) test -e $INCREMENTAL_MARK/end/two;; *) echo two > $one;; esac; echo; done\n";
    let cases: [(&str, &[&str], &[&str]); 3] = [
        ("it wrote before the use", &["ask a.txt", "read a.txt"], &[]),
        ("it wrote after the use", &["read a.txt", "ask a.txt"], &[]),
        ("it wrote another file", &["read a.txt"], &["a.txt"]),
    ];
    let mut bad = Vec::new();
    for (number, (name, orders, wants)) in cases.into_iter().enumerate() {
        let (scratch, mut settings) = ready(&format!("before-mark-{number}"));
        settings.accepted.push(observer::PLUG_IN.to_owned());
        scratch.write("writer", writer);
        let runs = std::os::unix::fs::PermissionsExt::from_mode(0o755);
        std::fs::set_permissions(scratch.at.join("writer"), runs).unwrap();
        let mut worker = start(&settings, &scratch.at);
        let (first, last) = (["starts ./writer", "ask b.txt"], ["begin one", "ready one", "end one", "ask end"]);
        for order in [&first[..], orders, &last].concat() {
            assert_eq!(worker.ask(order), "ok", "{name}: {order}");
        }
        let files = [scratch.at.join("a.txt")];
        let (at_start, unchanged) = (worker.watched.at_start("one", &files), worker.watched.unchanged("one", &files));
        if at_start != wants || unchanged != wants {
            bad.push(format!("{name}: of the start {at_start:?}, unchanged {unchanged:?}, wanted {wants:?}"));
        }
        worker.end();
    }
    assert_eq!(bad, Vec::<String>::new());
}

#[test]
fn a_program_that_reads_its_own_file_or_starts_itself_again_used_it_after_the_start() {
    let own = worker().canonicalize().unwrap();
    let own = own.to_str().unwrap();
    for (step, is_at_start) in [
        ("read b.txt".to_owned(), true),
        (format!("read {own}"), false),
        ("read /proc/self/exe".to_owned(), false),
        (format!("run {own}"), false),
        (format!("again {own}"), false),
    ] {
        let (at_start, _) = started(true, &["begin one", "ready one", &step, "end one"], "one", &[own]);
        assert_eq!(at_start, if is_at_start { vec![own.to_owned()] } else { Vec::new() }, "{step}");
    }
}

#[test]
fn a_file_is_of_the_start_for_no_unit_that_came_after_the_first_look_of_its_process() {
    let first = ["begin one", "read a.txt", "ready one", "end one"];
    let second = [&first[..], &["begin two", "read a.txt", "ready two", "end two"]].concat();
    let none = Vec::<String>::new();
    for is_accepted in [false, true] {
        assert_eq!(started(is_accepted, &second, "one", &["a.txt"]).0, ["a.txt"]);
        assert_eq!(started(is_accepted, &second, "two", &["a.txt"]).0, none, "the first unit's code ran before");
    }
    // A process that did something for the first unit is still there, and can hand it on.
    let left = ["helper", "begin one", "ask a.txt", "end one", "begin two", "read b.txt", "ready two", "end two"];
    assert_eq!(started(true, &left, "two", &["a.txt", "b.txt"]).0, none);
}

#[test]
fn units_that_are_open_together_have_one_start_once_each_of_them_said_that_it_is_over() {
    let cases: &[(&str, &[&str], &[&str])] = &[
        ("each said it", &["read a.txt", "ready one", "ready two"], &["a.txt"]),
        ("one did not", &["read a.txt", "ready one"], &[]),
        (
            "one used it after the first look",
            &["read a.txt", "read b.txt", "ready one", "read a.txt", "ready two"],
            &["b.txt"],
        ),
        (
            "one began after the first look",
            &["read a.txt", "ready one", "begin three", "ready two", "end three"],
            &["a.txt"],
        ),
        (
            "one had ended",
            &["begin three", "read a.txt", "end three", "read b.txt", "ready one", "ready two"],
            &["b.txt"],
        ),
    ];
    for (name, orders, wants) in cases {
        let orders = [&["begin one", "begin two"][..], orders, &["end one", "end two"]].concat();
        for unit in ["one", "two"] {
            assert_eq!(started(true, &orders, unit, &["a.txt", "b.txt"]).0, *wants, "{name}, {unit}");
            // Else what they used is shared by all.
            assert_eq!(started(false, &orders, unit, &["a.txt", "b.txt"]).0, Vec::<String>::new(), "{name}, {unit}");
        }
    }
}

#[test]
fn a_directory_is_only_of_the_start_with_all_that_was_used_below_it() {
    let of = |last| {
        let orders = ["begin one", "list tool", "read tool/x", "read tool/y", "ready one", last, "end one"];
        started(false, &orders, "one", &["tool"]).0
    };
    assert_eq!(of("read a.txt"), ["tool", "tool/x", "tool/y"]);
    assert_eq!(of("read tool/y"), ["tool/x"], "whoever names the directory means all below it");
}

#[test]
fn a_gap_about_a_file_of_the_start_is_none() {
    let gaps = |last| started(false, &["begin one", "lock a.txt", "ready one", last, "end one"], "one", &["a.txt"]).1;
    assert_eq!(gaps("read b.txt"), Vec::<String>::new());
    assert!(gaps("read a.txt").iter().any(|gap| gap.starts_with("lock: a.txt")));
}

/// Does these orders in a unit. Gives what of `tool` only these programs used. `{d}` stands for the project.
fn used_by(orders: &[&str], programs: &[&str]) -> Vec<String> {
    static STARTED: std::sync::atomic::AtomicU32 = std::sync::atomic::AtomicU32::new(0);
    let number = STARTED.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
    let (scratch, mut settings) = ready(&format!("used-by-{number}"));
    settings.accepted.push(observer::PLUG_IN.to_owned());
    let at = |path: &str| scratch.at.join(path);
    for (name, what) in [
        ("tool/x", "x\n"),
        ("tool/y", "y\n"),
        ("script", "#!/bin/sh\nread x < tool/x\n"),
        // The pipe opens for the process that it forks only once the shell itself is `cat`, and `cat` ends with that process.
        ("forks", "(read x < tool/x) > pipe & exec /bin/cat tool/y pipe\n"),
        ("tool/last", "ok\n"),
        ("tool/had/in", "in\n"),
        ("tool/had-1", "beside\n"),
        ("helper", "while read what; do read kept < $what; echo; done\n"),
    ] {
        scratch.write(name, what);
    }
    std::fs::set_permissions(at("script"), std::os::unix::fs::PermissionsExt::from_mode(0o755)).unwrap();
    copy_program("/bin/true", &at("tool/prog"));
    copy_program("/bin/cat", &at("tool/cat"));
    copy_program("/bin/sh", &at("mine"));
    std::os::unix::fs::symlink("/bin/cat", at("link")).unwrap();
    let pipe = std::ffi::CString::new(at("pipe").into_os_string().into_encoded_bytes()).unwrap();
    assert_eq!(unsafe { libc::mkfifo(pipe.as_ptr(), 0o600) }, 0);
    let here = |text: &str| text.replace("{d}", scratch.at.to_str().unwrap());
    let mut worker = start(&settings, &scratch.at);
    assert_eq!(worker.ask("begin one"), "ok");
    for order in orders {
        assert_eq!(worker.ask(&here(order)), "ok", "{order}");
    }
    if !orders.iter().any(|order| order.starts_with("becomes ")) {
        assert_eq!(worker.ask("end one"), "ok");
    }
    let programs: Vec<PathBuf> = programs.iter().map(|program| PathBuf::from(here(program))).collect();
    let used = worker.watched.used_by("one", &[at("tool")], &programs);
    worker.watched.seen("one", &[], &[]);
    let none = worker.watched.used_by("one", &[at("tool")], &programs);
    assert_eq!(none, Vec::<String>::new(), "nobody knows it any more once the record is made");
    worker.end();
    used
}

const CAT: &str = "/bin/cat";
const HEAD: &str = "/usr/bin/head";
const CP: &str = "/bin/cp";
const ENV: &str = "/usr/bin/env";
const LS: &str = "/bin/ls";
const SHELL: &str = "/bin/sh";

/// A name of the case, the orders, the programs, and what of `tool` only these used.
type ByCase = (&'static str, &'static [&'static str], &'static [&'static str], &'static [&'static str]);

fn check_used_by(cases: &[ByCase]) {
    for (name, orders, programs, wants) in cases {
        assert_eq!(used_by(orders, programs), *wants, "{name}");
    }
}

#[test]
fn a_file_is_of_its_programs_only_where_no_other_one_read_it_before_or_after() {
    check_used_by(&[
        ("the listed one alone", &["runs /bin/cat tool/x"], &[CAT], &["tool"]),
        ("another one alone", &["runs /usr/bin/head tool/x"], &[CAT], &[]),
        ("another one before", &["runs /usr/bin/head tool/x", "runs /bin/cat tool/x tool/y"], &[CAT], &["tool/y"]),
        ("another one after", &["runs /bin/cat tool/x tool/y", "runs /usr/bin/head tool/x"], &[CAT], &["tool/y"]),
        ("both are listed", &["runs /bin/cat tool/x tool/y", "runs /usr/bin/head tool/x"], &[CAT, HEAD], &["tool"]),
        ("the unit itself", &["read tool/x", "runs /bin/cat tool/x tool/y"], &[CAT], &["tool/y"]),
        ("another one below it", &["runs /bin/ls tool/had", "runs /bin/cat tool/had/in tool/had-1"], &[LS], &[]),
        ("another one beside it", &["runs /bin/ls tool/had", "runs /bin/cat tool/had-1"], &[LS], &["tool/had"]),
        ("another one lists it", &["runs /bin/cat tool/x", "list tool"], &[CAT], &["tool/x"]),
        (
            "used again after the start",
            &["runs /usr/bin/head tool/x", "ready one", "runs /bin/cat tool/x"],
            &[CAT],
            &[],
        ),
    ]);
}

/// What a unit made itself is no question, so what its program found there before that is all that stands in the way.
#[test]
fn a_file_is_of_its_programs_only_where_no_other_one_used_what_they_did_there() {
    const NEW: &str = "runs /bin/cp a.txt tool/new";
    const DIR: &str = "runs /bin/mkdir tool/dir";
    const IN_DIR: &str = "runs /bin/cp a.txt tool/dir/new";
    check_used_by(&[
        ("another one reads what it made", &[NEW, "runs /bin/cat tool/new"], &[CP], &[]),
        ("another one reads what it wrote to", &["runs /bin/cp a.txt tool/x", "runs /bin/cat tool/x"], &[CP], &[]),
        ("it reads that itself", &[NEW, "runs /bin/cp tool/new other"], &[CP], &["tool"]),
        ("another one made it", &["runs /usr/bin/touch tool/new", "runs /bin/cat tool/new"], &[CAT], &[]),
        ("below a new directory", &[DIR, IN_DIR, "runs /bin/cat tool/dir/new"], &["/bin/mkdir", CP], &[]),
        ("all are listed", &[DIR, IN_DIR, "runs /bin/cat tool/dir/new"], &["/bin/mkdir", CP, CAT], &["tool"]),
        ("another one sees that it is gone", &["runs /bin/rm tool/x", "read tool/x"], &["/bin/rm"], &[]),
    ]);
}

#[test]
fn a_process_that_was_only_forked_is_the_program_that_made_it_also_once_that_is_another_one() {
    check_used_by(&[
        ("what it became is listed", &["runs /bin/sh forks"], &[CAT], &["tool/y"]),
        ("what it was is listed", &["runs /bin/sh forks"], &[SHELL], &["tool/x"]),
    ]);
}

#[test]
fn what_a_started_program_uses_is_its_own_and_its_file_is_used_by_who_starts_it() {
    check_used_by(&[
        ("a program", &["runs /usr/bin/env /bin/cat tool/x"], &[ENV], &[]),
        ("that is listed too", &["runs /usr/bin/env /bin/cat tool/x"], &[ENV, CAT], &["tool"]),
        ("a script", &["runs /usr/bin/env ./script"], &[ENV], &[]),
        ("whose interpreter is listed too", &["runs /usr/bin/env ./script"], &[ENV, SHELL], &["tool"]),
        ("a file among these", &["runs /usr/bin/env tool/prog"], &[ENV], &["tool"]),
        ("which another one starts", &["runs tool/prog"], &[ENV], &[]),
    ]);
}

#[test]
fn a_program_counts_as_listed_only_with_its_bytes_in_the_record() {
    check_used_by(&[
        ("they are left out", &["runs /usr/bin/env tool/cat tool/x"], &[ENV, "{d}/tool/cat"], &["tool/cat"]),
        ("listed by a link", &["runs /bin/cat tool/x"], &["{d}/link"], &["tool"]),
        ("one that is not there", &["runs /bin/cat tool/x"], &[CAT, "{d}/none"], &["tool"]),
        ("it is still there", &["starts ./mine helper", "ask tool/x"], &["{d}/mine"], &["tool"]),
        ("it is gone", &["starts ./mine helper", "take mine", "ask tool/x"], &["{d}/mine"], &[]),
        ("another one is there", &["starts ./mine helper", "take mine", "make mine", "ask tool/x"], &["{d}/mine"], &[]),
    ]);
}

/// One thread starts another program while the first one looks at one path after the other.
#[test]
fn a_look_beside_the_start_of_another_program_is_of_the_right_one() {
    let own = worker().canonicalize().unwrap();
    for _ in 0..20 {
        // It sets no handler, for which the recorder would look at everything anew.
        let orders = ["becomes tool /bin/cat tool/last -"];
        let of_cat = used_by(&orders, &[CAT]);
        // The kernel ends the call in which the first thread is when the other program starts. Nobody gets an answer to it.
        let ended: Vec<&String> = of_cat.iter().filter(|path| *path != "tool/last").collect();
        assert!(of_cat.contains(&"tool/last".to_owned()) && ended.len() <= 1, "{of_cat:?}");
        let of_worker = used_by(&orders, &[own.to_str().unwrap()]);
        assert!(!of_worker.is_empty(), "it looked for some");
        assert!(!of_worker.iter().any(|path| ["tool", "tool/last"].contains(&path.as_str())), "{of_worker:?}");
    }
}

#[test]
fn nothing_is_of_a_program_where_the_client_does_not_answer_for_what_one_hands_to_another() {
    let (scratch, settings) = ready("used-by-nobody");
    scratch.write("tool/x", "x\n");
    let mut worker = start(&settings, &scratch.at);
    for order in ["begin one", "runs /bin/cat tool/x", "end one"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    assert_eq!(worker.watched.used_by("one", &[scratch.at.join("tool")], &[CAT.into()]), Vec::<String>::new());
    worker.end();
}

#[test]
fn a_file_that_somebody_still_holds_at_the_look_is_not_of_the_start() {
    let cases: &[(&str, &[&str], &[&str])] = &[
        ("it is mapped", &["map a.txt", "ready one"], &[]),
        ("it is mapped and has no name any more", &["read b.txt", "map a.txt", "take a.txt", "ready one"], &[]),
        ("it is on its way over a socket", &["send a.txt", "ready one"], &[]),
        (
            "an earlier unit sent it",
            &["begin two", "send a.txt", "end two", "begin one", "read a.txt", "ready one"],
            &[],
        ),
        ("a thread has it open in a table of its own", &["apart a.txt", "ready one"], &[]),
        // The recorder let that call go on, and it is open a moment later.
        ("a thread is opening one, and nobody can tell which", &["read a.txt", "opens pipe", "ready one"], &[]),
        ("the process that forked the one of the unit has it open", &["hold a.txt", "forks one", "let-go"], &[]),
        ("that one had it open", &["hold a.txt", "let-go", "forks one"], &["a.txt"]),
        ("another unit beside it has it open", &["read a.txt", "beside a.txt", "forks one"], &["a.txt"]),
    ];
    let mut bad = Vec::new();
    for is_accepted in [false, true] {
        for (name, orders, wants) in cases {
            let begins = orders.contains(&"begin one");
            let forks = orders.iter().any(|order| order.starts_with("forks"));
            // Without that the unit has nothing of what was used before it began.
            if forks && !is_accepted {
                continue;
            }
            let before: &[&str] = if forks || begins { &[] } else { &["begin one"] };
            let after: &[&str] = if forks { &[] } else { &["end one"] };
            let (at_start, _) = started(is_accepted, &[before, *orders, after].concat(), "one", &["a.txt", "b.txt"]);
            if at_start != *wants {
                bad.push(format!("{name}, {is_accepted}: {at_start:?}"));
            }
        }
    }
    // The program that the process runs is mapped too, and that alone says nothing.
    let program = worker().to_str().expect("its path").to_owned();
    let (at_start, _) = started(true, &["begin one", "ready one", "end one"], "one", &[&program]);
    if at_start != [program] {
        bad.push(format!("the program itself: {at_start:?}"));
    }
    assert_eq!(bad, Vec::<String>::new());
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
    let two = files(&lists.all(&worker.watched.seen("two", &[], &[])));
    assert!(two.contains(&"b.txt".to_owned()), "{two:?}");
    worker.end();
}

/// The same for a process below the one that makes the marks, which was at work for its unit before.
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
        let two = files(&lists.all(&worker.watched.seen("two", &[], &[])));
        assert!(two.contains(&"a.txt".to_owned()), "{:?}: {two:?}", settings.accepted);
        worker.end();
    }
}

fn script(scratch: &Scratch, name: &str, lines: &str) {
    scratch.write(name, &format!("#!/bin/sh\nM=$INCREMENTAL_MARK\n{lines}\n"));
    let mode = std::os::unix::fs::PermissionsExt::from_mode(0o755);
    std::fs::set_permissions(scratch.at.join(name), mode).expect("a program");
}

/// Does these orders. Gives whether the unit `one` looked at this path, and the same once its record is made.
fn looked_at(number: usize, orders: &[&str], file: &str, accepts: bool) -> (bool, bool) {
    let (scratch, mut settings) = ready(&format!("looked-at-{number}"));
    settings.accepted.extend(accepts.then(|| observer::PLUG_IN.to_owned()));
    let at = |path: &str| scratch.at.join(path);
    ["tool/x", "tool/y", "shut/x"].iter().for_each(|name| drop(scratch.write(name, "x\n")));
    std::os::unix::fs::symlink("tool", at("other")).unwrap();
    let set_mode = |mode| std::fs::set_permissions(at("shut"), std::os::unix::fs::PermissionsExt::from_mode(mode));
    set_mode(0).unwrap();
    let mut worker = start(&settings, &scratch.at);
    orders.iter().for_each(|order| assert_eq!(worker.ask(order), "ok", "{order}"));
    let files = [at("tool/never"), at(file)];
    let looked = worker.watched.looked_at("one", &files);
    worker.watched.seen("one", &[], &[]);
    let after = worker.watched.looked_at("one", &files);
    worker.end();
    set_mode(0o755).unwrap();
    (looked, after)
}

/// The recorder hears what the kernel gave for a `bind` behind the call, and the process can be about to end by then.
#[test]
fn an_address_counts_for_the_unit_whose_process_asked_for_it_and_ended_at_once() {
    for is_accepted in [false, true] {
        let (scratch, mut settings) = ready(&format!("binds-{is_accepted}"));
        settings.accepted.extend(is_accepted.then(|| observer::PLUG_IN.to_owned()));
        let mut worker = start(&settings, &scratch.at);
        let mut lists = Lists::default();
        for number in 0..20 {
            for order in ["begin", "binds 192.0.2.1:0 #", "end"] {
                assert_eq!(worker.ask(&format!("{order} {number}")), "ok", "{order}");
            }
            let seen = worker.watched.seen(&number.to_string(), &[], &[]);
            let asked = lists.all(&seen);
            let is_known = asked.iter().any(|(ask, _)| *ask == observer::Ask::Host("address 192.0.2.1".to_owned()));
            assert!(is_known || !seen.gaps.is_empty(), "{number}, {is_accepted}: {asked:?}");
        }
        worker.end();
    }
}

/// A client asks this to know whether a program can have taken the result of other work from its memory. A look that it is not
/// told of is a result that is kept wrongly.
#[test]
fn a_unit_looked_at_a_path_whoever_did_it_for_it_and_whatever_was_there() {
    let cases: [(&str, &[&str], &str, bool); 18] = [
        ("at another file", &["begin one", "runs /bin/cat tool/x", "end one"], "tool/y", false),
        ("a program that it started", &["begin one", "runs /bin/cat tool/x", "end one"], "tool/x", true),
        ("its own program", &["begin one", "read tool/x", "end one"], "tool/x", true),
        ("nothing is there", &["begin one", "read tool/none", "end one"], "tool/none", true),
        ("nor its directory", &["begin one", "read none/none", "end one"], "none/none", true),
        ("it may not look", &["begin one", "runs /bin/cat shut/x", "end one"], "shut/x", true),
        ("by a link to the directory", &["begin one", "read other/x", "end one"], "tool/x", true),
        ("the client names it by the link", &["begin one", "read tool/x", "end one"], "other/x", true),
        // What it made itself, and all below that, is no question.
        (
            "in its own directory",
            &["begin one", "dir tool/dir", "read tool/dir/none", "end one"],
            "tool/dir/none",
            true,
        ),
        (
            "in one from before it",
            &["dir tool/dir", "begin one", "read tool/dir/none", "end one"],
            "tool/dir/none",
            true,
        ),
        ("not in one from before it", &["dir tool/dir", "begin one", "end one"], "tool/dir/none", false),
        ("before it began", &["read tool/x", "begin one", "end one"], "tool/x", true),
        ("another unit", &["begin two", "read tool/x", "end two", "begin one", "end one"], "tool/x", false),
        ("two at once", &["begin one", "begin two", "read tool/x", "end two", "end one"], "tool/x", true),
        (
            "two at once, in a directory from before them",
            &["dir tool/dir", "begin one", "begin two", "read tool/dir/none", "end two", "end one"],
            "tool/dir/none",
            true,
        ),
        (
            "the first time that it ran",
            &["begin one", "dir tool/dir", "read tool/dir/none", "end one", "begin one", "end one"],
            "tool/dir/none",
            true,
        ),
        (
            "a helper of another unit, which lives on",
            &["begin two", "dir tool/dir", "helper", "ask tool/dir/none", "end two", "begin one", "end one"],
            "tool/dir/none",
            true,
        ),
        ("nobody marked it", &["begin two", "end two"], "tool/x", true),
    ];
    for (number, (name, orders, file, wants)) in cases.into_iter().enumerate() {
        assert_eq!(looked_at(number, orders, file, true), (wants, true), "{name}");
    }
    let nothing = ["begin one", "end one"];
    assert!(looked_at(99, &nothing, "tool/x", false).0, "what it made itself is not noted, so nobody can tell");
}

/// The kernel makes a call only once the recorder has taken it. With many units at once a call waits for that, and its
/// process can end meanwhile. Nobody can say then whose the call was, and it asked nothing.
#[test]
fn a_call_that_its_process_did_not_live_to_make_counts_for_nobody() {
    for is_accepted in [false, true] {
        let (scratch, mut settings) = ready(&format!("dies-{is_accepted}"));
        settings.accepted.extend(is_accepted.then(|| observer::PLUG_IN.to_owned()));
        let mut worker = start(&settings, &scratch.at);
        for order in ["begin one", "serve ours", "dies ours c.txt", "end one", "begin two", "read b.txt", "end two"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let mut lists = Lists::default();
        let [one, two] = ["one", "two"].map(|unit| worker.watched.seen(unit, &[], &[]));
        assert_eq!([&one.gaps, &two.gaps], [&Vec::<String>::new(); 2], "{is_accepted}");
        let [one, two] = [one, two].map(|seen| files(&lists.all(&seen)));
        assert!(one.contains(&"c.txt".to_owned()), "{is_accepted}: the calls that were made count: {one:?}");
        assert!(!two.contains(&"c.txt".to_owned()), "{is_accepted}: {two:?}");
        worker.end();
    }
}

/// The other side of that: a call that the kernel made counts, also where its process ended right after it, and where a signal
/// ended its wait and the kernel made it again.
#[test]
fn each_call_that_was_made_is_in_the_record_once() {
    const MANY: usize = 300;
    for (order, is_accepted) in ["leaves", "rings"].into_iter().flat_map(|order| [(order, false), (order, true)]) {
        let (scratch, mut settings) = ready(&format!("{order}-{is_accepted}"));
        settings.accepted.extend(is_accepted.then(|| observer::PLUG_IN.to_owned()));
        let mut wanted: Vec<String> = (0..MANY).map(|number| format!("many/{number}")).collect();
        wanted.sort();
        wanted.iter().for_each(|name| drop(scratch.write(name, "x\n")));
        let mut worker = start(&settings, &scratch.at);
        for order in ["begin one", &format!("{order} many {MANY}"), "end one"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let mut lists = Lists::default();
        let one = worker.watched.seen("one", &[], &[]);
        assert_eq!(one.gaps, Vec::<String>::new(), "{order} {is_accepted}");
        let used: Vec<String> = files(&lists.all(&one)).into_iter().filter(|path| path.starts_with("many/")).collect();
        assert_eq!(used, wanted, "{order} {is_accepted}");
        worker.end();
    }
}

/// A process can outlive the recorder of its work without a call that anybody heard. The unit that runs here meanwhile did not leave it.
#[test]
fn a_process_that_outlives_another_recorder_was_not_left_by_a_unit_here() {
    let (there, mut settings) = ready("outlives-there");
    settings.mark = None;
    let line = "mkfifo wait; exec 3<>wait; read go; (read end <&3 >/dev/null 2>&1 & echo ok); read stop";
    let mut other = Worker::start(&["/bin/sh", "-c", line], &there.at, &settings);
    let (here, settings) = ready("outlives-here");
    let mut worker = start(&settings, &here.at);
    assert_eq!(worker.ask("begin one"), "ok");
    assert_eq!(other.ask("go"), "ok");
    assert_eq!(other.end(), 1); // nobody told it to stop
    let lets_go = || {
        use std::{io::Write, os::unix::fs::OpenOptionsExt};
        let wait = std::fs::File::options().write(true).custom_flags(libc::O_NONBLOCK).open(there.at.join("wait"));
        wait.is_ok_and(|mut wait| wait.write_all(b"\n").is_ok())
    };
    for order in ["run /bin/true", "end one"] {
        assert_eq!(worker.ask(order), "ok", "{order}");
    }
    let gaps = worker.watched.seen("one", &[], &[]).gaps;
    assert!(lets_go(), "it has ended before, so this shows nothing");
    assert_eq!(gaps, Vec::<String>::new());
    worker.end();
}

/// The kernel gives the orphans of two works to the one program that records both. A unit left only those of its own.
#[test]
fn an_orphan_of_another_recorder_in_this_program_was_not_left_by_a_unit_here() {
    // The second orphan has the memory of its maker and only waits. A recorder that tells no processes apart hears no call of it.
    // Where the work starts a program, the copy of the shell that becomes this one says whose the memory is. So it starts none
    // the last time.
    let cases =
        [(false, false, true), (true, false, true), (false, true, true), (true, true, true), (false, true, false)];
    for (is_accepted, is_plain, starts) in cases {
        let (there, mut settings) = ready(&format!("orphan-there-{is_accepted}-{is_plain}-{starts}"));
        settings.mark = settings.mark.filter(|_| !is_plain);
        // It can only read from `wait`, so it ends with the shell that holds that open, also where this test fails.
        let wait = std::ffi::CString::new(there.at.join("wait").into_os_string().into_encoded_bytes()).unwrap();
        assert_eq!(unsafe { libc::mkfifo(wait.as_ptr(), 0o600) }, 0);
        let first = if starts { "(/bin/sh -c 'exec sleep 3' &); " } else { "" };
        let line =
            format!("exec 3<>wait; read go; {first}(exec 4<wait 3<&-; read end <&4 & echo ok); read stop; echo >&3");
        let mut other = Worker::start(&["/bin/sh", "-c", &line], &there.at, &settings);
        let (here, mut settings) = ready(&format!("orphan-here-{is_accepted}-{is_plain}-{starts}"));
        settings.accepted.extend(is_accepted.then(|| observer::PLUG_IN.to_owned()));
        here.write("leave.sh", "(sleep 3 >/dev/null &)\n");
        let mut worker = start(&settings, &here.at);
        assert_eq!(worker.ask("begin one"), "ok");
        assert_eq!(other.ask("go"), "ok");
        for order in ["run /bin/true", "end one", "begin two", "runs /bin/sh leave.sh", "end two"] {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let [one, two] = ["one", "two"].map(|unit| worker.watched.seen(unit, &[], &[]).gaps);
        assert_eq!(one, Vec::<String>::new(), "{is_accepted} {is_plain} {starts}");
        assert!(two.iter().any(|gap| gap.starts_with("mark: it left the process ")), "{is_accepted} {starts}: {two:?}");
        worker.end();
        other.end();
    }
}

/// What a file holds changes while a unit runs, and its time stays: the unit has no answer for it. That says nothing for the next
/// unit. It has none either where the same comes once more, and the content where nothing changes, while somebody still has the
/// file mapped for writing and once nobody has.
#[test]
fn a_file_without_an_answer_for_one_unit_is_looked_at_anew_for_the_next_one() {
    let (scratch, settings) = ready_in(Scratch::in_memory("no-answer"));
    let mut worker = start(&settings, &scratch.at);
    let path = scratch.at.join("a.txt");
    let map = Map::new(&path);
    let mut answer_of = |unit: &str, change: Option<u8>| {
        assert_eq!(worker.ask(&format!("begin {unit}")), "ok");
        assert_eq!(worker.ask("read a.txt"), "ok");
        change.into_iter().for_each(|letter| map.put(letter));
        assert_eq!(worker.ask(&format!("end {unit}")), "ok");
        asked(&worker.watched.seen(unit, &[], &[]).asked, &Ask::File("a.txt".to_owned()))
    };
    let before = time(&path);
    assert_eq!(answer_of("one", Some(b'1')), Some(Got::Unknown));
    assert_eq!(answer_of("two", Some(b'2')), Some(Got::Unknown), "it changed once more");
    let three = answer_of("three", None);
    assert!(matches!(three, Some(Got::Found(_))), "it did not change, and somebody still has it: {three:?}");
    drop(map);
    // A program that another test starts just now holds all that is open here until it has its own program.
    let began = std::time::Instant::now();
    while matches!(answer::hash(path.as_os_str().as_encoded_bytes()), Ok((_, true))) && began.elapsed().as_secs() < 10 {
        std::thread::sleep(std::time::Duration::from_millis(1));
    }
    let mut answer_of = |unit: &str| {
        for order in [format!("begin {unit}"), "read a.txt".to_owned(), format!("end {unit}")] {
            assert_eq!(worker.ask(&order), "ok", "{order}");
        }
        asked(&worker.watched.seen(unit, &[], &[]).asked, &Ask::File("a.txt".to_owned()))
    };
    assert_eq!(answer_of("four"), three, "nobody has it any more");
    assert_eq!(time(&path), before, "the time moved, so this shows nothing");
    worker.end();
}

/// Somebody maps a file for writing after a unit looked at it, and still has it when the unit ends. On ext4 a change through the map
/// moves the time of the file, so what it holds at the end is an answer where the time stayed. On tmpfs the time stays, and then the
/// unit can have read something else. A file that was mapped before the look too was read then, and both reads say the same.
#[test]
fn a_file_that_somebody_maps_after_the_look_has_an_answer_only_where_its_time_would_tell() {
    // As `mem::moves_with_a_map` has them: ext4, Btrfs, F2FS and XFS.
    const TELL: [i64; 4] = [0xEF53, 0x9123_683E, 0xF2F5_2010, 0x5846_5342];
    let mut stayed = 0;
    for dir in [std::env::temp_dir(), "/dev/shm".into()] {
        for (is_mapped_before, changes) in [(true, false), (false, false), (false, true)] {
            let (scratch, settings) = ready(&format!("mapped-late-{is_mapped_before}-{changes}"));
            let there = Scratch { at: dir.join(format!("observer-late-{}", std::process::id())) };
            std::fs::create_dir_all(&there.at).unwrap();
            let path = there.write("it", "b");
            let kind = unsafe {
                let mut of: libc::statfs = std::mem::zeroed();
                let name = std::ffi::CString::new(path.as_os_str().as_encoded_bytes()).unwrap();
                assert_eq!(libc::statfs(name.as_ptr(), &mut of), 0);
                of.f_type as i64
            };
            let _before = is_mapped_before.then(|| Map::new(&path));
            let mut worker = start(&settings, &scratch.at);
            let mut ask = |order: &str| assert_eq!(worker.ask(order), "ok", "{order}");
            ["begin one", &format!("read {}", path.display())].into_iter().for_each(&mut ask);
            let was = time(&path);
            let map = Map::only_read(&path);
            if changes {
                map.put(b'c');
            }
            ask("end one");
            let what = format!("{kind:#x}, mapped before: {is_mapped_before}, it changes: {changes}");
            stayed += u32::from(changes && time(&path) == was);
            println!("{what}: the time stayed: {}", time(&path) == was);
            let got = asked(&worker.watched.seen("one", &[], &[]).asked, &Ask::File(path.display().to_string()));
            let has_answer = is_mapped_before || !changes && TELL.contains(&kind);
            assert_eq!(matches!(got, Some(Got::Found(_))), has_answer, "{what}: {got:?}");
            assert!(got.is_some(), "{what}: the unit did not ask for it");
            worker.end();
        }
    }
    if stayed == 0 {
        println!("no change through a map left the time as it was here, so this shows only half");
    }
}

/// The answer that one unit got for a file that somebody has mapped is the one of the next unit only while the file holds the same: its
/// stamp says nothing of a change.
#[test]
fn an_answer_for_a_file_that_somebody_has_mapped_goes_to_the_next_unit_only_while_the_file_holds_that() {
    for changes in [false, true] {
        let (scratch, settings) = ready_in(Scratch::in_memory(&format!("answer-of-another-{changes}")));
        let mut worker = start(&settings, &scratch.at);
        let path = scratch.at.join("a.txt");
        let map = Map::new(&path);
        map.put(b'1');
        let before = time(&path);
        let mut answer_of = |unit: &str| {
            for order in [format!("begin {unit}"), "read a.txt".to_owned(), format!("end {unit}")] {
                assert_eq!(worker.ask(&order), "ok", "{order}");
            }
            asked(&worker.watched.seen(unit, &[], &[]).asked, &Ask::File("a.txt".to_owned()))
        };
        let now = || Some(Got::Found(answer::digest_at(path.as_os_str().as_encoded_bytes()).unwrap()));
        assert_eq!(answer_of("one"), now());
        if changes {
            map.put(b'2');
        }
        assert_eq!(answer_of("two"), now(), "it changes: {changes}");
        assert_eq!(time(&path), before, "the time moved, so this shows nothing");
        worker.end();
    }
}

/// Two units at once look at a file that somebody has mapped. It changes before the second one looks and is as before when that one
/// ends, and its time stays. So the look of the first one is none of the second one.
#[test]
fn a_unit_does_not_take_over_the_look_of_one_that_still_runs_at_a_file_that_somebody_has_mapped() {
    for changes in [false, true] {
        let (scratch, settings) = ready_in(Scratch::in_memory(&format!("look-of-another-{changes}")));
        let mut worker = start(&settings, &scratch.at);
        let path = scratch.at.join("a.txt");
        let map = Map::new(&path);
        map.put(b'1');
        let before = time(&path);
        let mut ask = |order: &str| assert_eq!(worker.ask(order), "ok", "{order}");
        ["works one", "ask a.txt"].into_iter().for_each(&mut ask);
        if changes {
            map.put(b'2');
        }
        ["begin two", "read a.txt"].into_iter().for_each(&mut ask);
        map.put(b'1');
        ["end two", "ask end"].into_iter().for_each(&mut ask);
        let got = |of: &str| asked(&worker.watched.seen(of, &[], &[]).asked, &Ask::File("a.txt".to_owned()));
        let two = got("two");
        assert_eq!(matches!(two, Some(Got::Found(_))), !changes, "it changes: {changes}: {two:?}");
        assert_eq!(time(&path), before, "the time moved, so this shows nothing");
        worker.end();
    }
}

/// A client leaves these out, because a memory gave the unit nothing there. A path among them at which the unit saw something is a
/// result that is kept wrongly.
#[test]
fn what_was_not_there_whenever_a_unit_looked_is_all_that_its_memory_did_not_give() {
    // The order `else` is somebody's who is not the work: it puts a file there.
    let cases: [(&str, &[&str], &[&str]); 10] = [
        ("nothing is there", &["read tool/none", "runs /bin/cat tool/no/in"], &["tool/no", "tool/no/in", "tool/none"]),
        ("something is", &["read tool/x"], &[]),
        ("it made it then", &["read tool/none", "make tool/none", "read tool/none"], &["tool/none"]),
        ("it took it away", &["read tool/x", "take tool/x", "read tool/x"], &[]),
        (
            "somebody else put it there, and it looked again",
            &["read tool/none", "else tool/none", "read tool/none"],
            &[],
        ),
        ("the same, and it wrote there", &["read tool/none", "else tool/none", "make tool/none"], &[]),
        ("nobody knows whether it looked again", &["read tool/none", "else tool/none"], &[]),
        (
            "a directory was not there, and what is in it was",
            &["read tool/new", "else tool/new/in", "read tool/new/in"],
            &[],
        ),
        ("the client wants it in each case", &["read tool/last", "read tool/none"], &["tool/none"]),
        ("the same by a link to the directory", &["read other/last"], &[]),
    ];
    for (number, (name, orders, wants)) in cases.into_iter().enumerate() {
        let (scratch, mut settings) = ready(&format!("missed-{number}"));
        settings.accepted.push(observer::PLUG_IN.to_owned());
        scratch.write("tool/x", "x\n");
        std::os::unix::fs::symlink("tool", scratch.at.join("other")).unwrap();
        let mut worker = start(&settings, &scratch.at);
        for order in [&["begin one"], orders, &["end one"]].concat() {
            match order.strip_prefix("else ") {
                Some(at) => drop(scratch.write(at, "else\n")),
                None => assert_eq!(worker.ask(order), "ok", "{name}: {order}"),
            }
        }
        let [files, but] =
            [["tool", "other"], ["tool/last", "tool/never"]].map(|all| all.map(|one| scratch.at.join(one)));
        assert_eq!(worker.watched.missed("one", &files, &but), wants, "{name}");
        worker.watched.seen("one", &[], &[]);
        assert_eq!(worker.watched.missed("one", &files, &but), Vec::<String>::new(), "{name}: its record is made");
        worker.end();
    }
}

/// The others that a record says it raced with, each with the place.
fn raced(seen: &Seen) -> Vec<(&str, &str)> {
    seen.raced.iter().map(|one| (&*one.path, &*one.unit)).collect()
}

/// What it is, the steps, the files that are handed out, and with whom the unit raced at which place.
type Beside<'a> = (&'a str, &'a [&'a str], &'a [&'a str], &'a [(&'a str, &'a str)]);

/// Two units at once use one memory. What the other one put there is no entry that the memory did not have for this one, before its
/// look and after it, since no order counts. It then stays with whom the unit raced.
#[test]
fn what_a_unit_beside_put_into_a_memory_was_there_for_the_other_one() {
    let (none, with_two): (&[&str], &[(&str, &str)]) = (&["tool/none"], &[("tool/none", "two")]);
    // The order `else` is somebody's who is no unit: it puts a file there.
    let cases: [Beside; 8] = [
        ("after its look", &["works one", "ask tool/none", "begin two", "make tool/none", "end two"], &[], with_two),
        (
            "and it looked again",
            &["works one", "ask tool/none", "begin two", "make tool/none", "end two", "ask tool/none"],
            &[],
            with_two,
        ),
        (
            "before its look, and it was gone by then",
            &["works one", "begin two", "make tool/none", "take tool/none", "ask tool/none", "end two"],
            &[],
            with_two,
        ),
        (
            "the same, and the other one was over by then",
            &["works one", "begin two", "make tool/none", "take tool/none", "end two", "ask tool/none"],
            none,
            &[],
        ),
        ("another entry", &["works one", "ask tool/none", "begin two", "make tool/new", "end two"], none, &[]),
        (
            "the other one only looked too",
            &["works one", "begin two", "read tool/none", "end two", "ask tool/none"],
            none,
            &[],
        ),
        (
            "the other one was over before",
            &["begin two", "make tool/none", "take tool/none", "end two", "works one", "ask tool/none"],
            none,
            &[],
        ),
        // Nobody can tell whether it was there in the moment of the look.
        (
            "somebody else put it there, and only the other one saw that",
            &["works one", "ask tool/none", "else tool/none", "begin two", "read tool/none", "end two"],
            &[],
            &[],
        ),
    ];
    for (number, (name, orders, wants, with)) in cases.into_iter().enumerate() {
        let (scratch, mut settings) = ready(&format!("missed-at-once-{number}"));
        settings.accepted.push(observer::PLUG_IN.to_owned());
        scratch.write("tool/x", "x\n");
        let mut worker = start(&settings, &scratch.at);
        for order in [orders, &["ask end"]].concat() {
            match order.strip_prefix("else ") {
                Some(at) => drop(scratch.write(at, "else\n")),
                None => assert_eq!(worker.ask(order), "ok", "{name}: {order}"),
            }
        }
        let missed = worker.watched.missed("one", &[scratch.at.join("tool")], &[]);
        assert_eq!(missed, wants, "{name}");
        let parts: Vec<_> = missed.iter().map(|path| scratch.at.join(path)).collect();
        let seen = worker.watched.seen("one", &[], &parts);
        assert_eq!(raced(&seen), with, "{name}: {seen:?}");
        worker.end();
    }
}

/// A client says what stands for the bytes of a program that a unit used again after its start. That holds only for the file that
/// started.
#[test]
fn a_file_of_the_start_is_unchanged_only_where_it_was_the_same_at_each_use() {
    // The order `else` is somebody's who is not the work: it writes there.
    let away = ["read d/a.txt", "ready one", "runs /bin/mv d e", "read d/a.txt", "runs /bin/mv e d"];
    let cases: [(&str, &[&str], &[&str]); 13] = [
        ("used to start alone", &["read a.txt", "ready one"], &["a.txt"]),
        // Then nobody can tell what was held at the look, which happens on a busy machine without any pipe.
        ("while a thread was opening one", &["read a.txt", "opens pipe", "ready one", "read a.txt"], &["a.txt"]),
        ("and it wrote there", &["read a.txt", "opens pipe", "ready one", "make a.txt", "read a.txt"], &[]),
        ("and read again", &["read a.txt", "ready one", "read a.txt"], &["a.txt"]),
        ("and by another program", &["read a.txt", "ready one", "runs /bin/cat a.txt"], &["a.txt"]),
        ("not used to start", &["ready one", "read a.txt"], &[]),
        ("it never said that its start was over", &["read a.txt", "read a.txt"], &[]),
        ("it wrote there", &["read a.txt", "ready one", "make a.txt", "read a.txt"], &[]),
        ("it put another one there", &["read a.txt", "ready one", "take a.txt", "make a.txt", "read a.txt"], &[]),
        ("somebody else wrote there", &["read a.txt", "ready one", "else a.txt", "read a.txt"], &[]),
        ("before it was over", &["read a.txt", "else a.txt", "ready one", "read a.txt"], &[]),
        ("in a directory", &["read d/a.txt", "ready one", "read d/a.txt"], &["d/a.txt"]),
        ("the directory was away at a use", &away, &[]),
    ];
    for (number, (name, orders, wants)) in cases.into_iter().enumerate() {
        let (scratch, settings) = ready(&format!("unchanged-{number}"));
        std::fs::create_dir(scratch.at.join("d")).unwrap();
        scratch.write("d/a.txt", "a\n");
        let mut worker = start(&settings, &scratch.at);
        for order in [&["begin one"], orders, &["end one"]].concat() {
            match order.strip_prefix("else ") {
                Some(at) => drop(scratch.write(at, "else\n")),
                None => assert_eq!(worker.ask(order), "ok", "{name}: {order}"),
            }
        }
        let files = ["a.txt", "b.txt", "d/a.txt", "."].map(|one| scratch.at.join(one));
        assert_eq!(worker.watched.unchanged("one", &files), wants, "{name}");
        worker.end();
    }
}

/// The same where somebody can write to the file with no call that names it. What is written after the last use counts too, whether or
/// not anybody can tell at the look what is open. Where the work opened it for writing, in the unit or before it, that alone says that
/// it may be another file.
#[test]
fn a_file_of_the_start_that_somebody_wrote_after_the_last_use_is_not_unchanged() {
    let same: &[&str] = &["a.txt"];
    let cases: [(&str, [&str; 2], &[&str]); 4] = [
        ("open", ["keep a.txt", "read b.txt"], same),
        ("open and written", ["keep a.txt", "write"], &[]),
        ("mapped", ["draw a.txt", "read b.txt"], same),
        ("written through a map, which moves no time", ["draw a.txt", "draw"], &[]),
    ];
    let mut bad = Vec::new();
    for (number, (name, [first, last], wants)) in cases.into_iter().enumerate() {
        for (who, told) in [("the unit", true), ("the work", true), ("a stranger", true), ("a stranger", false)] {
            // The kernel can write a mapped page out to the disk at any moment. The next letter moves the time then, and that shows nothing.
            let until = std::time::Instant::now() + std::time::Duration::from_secs(20);
            let shown = (0..).take_while(|_| std::time::Instant::now() < until).find_map(|attempt| {
                let (scratch, settings) =
                    ready(&format!("written-late-{number}-{}-{told}-{attempt}", who.replace(' ', "-")));
                let mut worker = start(&settings, &scratch.at);
                let mut stranger = (who == "a stranger").then(|| start(&settings, &scratch.at));
                let mut ask = |order: &str| {
                    let to = stranger.as_mut().filter(|_| [first, last].contains(&order)).unwrap_or(&mut worker);
                    assert_eq!(to.ask(order), "ok", "{name}, {who}: {order}");
                };
                let begin = if who == "the unit" { ["begin one", first] } else { [first, "begin one"] };
                begin.iter().for_each(|order| ask(order));
                ask("read a.txt");
                if !told {
                    ask("opens pipe");
                }
                ["ready one", "read a.txt"].iter().for_each(|order| ask(order));
                let at = scratch.at.join("a.txt");
                let before = time(&at);
                [last, "end one"].iter().for_each(|order| ask(order));
                let has_moved = time(&at) != before;
                let unchanged = worker.watched.unchanged("one", &[at]);
                worker.end();
                stranger.map(Worker::end);
                (has_moved == (last == "write")).then_some(unchanged)
            });
            let wants = if who == "a stranger" { wants } else { &[] };
            let shown = shown.expect("the time was another one than this scene needs, each time");
            if shown != wants {
                bad.push(format!("{name}, by {who}, somebody can tell: {told}: {shown:?}, not {wants:?}"));
            }
        }
    }
    assert!(bad.is_empty(), "{bad:#?}");
}

/// The same with a unit beside it that writes to the file: that is no one and the same file at each use, also where the write came
/// before the first use or after the last one, since no order counts.
#[test]
fn a_file_of_the_start_that_a_unit_beside_wrote_was_not_the_same_at_each_use() {
    let (same, with_two): (&[&str], &[(&str, &str)]) = (&["a.txt"], &[("a.txt", "two")]);
    // It uses the file as it starts and once more. `U` stands for that, and `V` for the same while `two` is open: the process is then
    // below both, so its start is over only once that was said for both.
    let uses = |ready| vec!["ask a.txt", ready, "ask a.txt"];
    let cases: [Beside; 6] = [
        ("before the first use", &["works one", "begin two", "make a.txt", "V", "end two"], &[], with_two),
        ("after the last use", &["works one", "U", "begin two", "make a.txt", "end two"], &[], with_two),
        ("another file", &["works one", "begin two", "make b.txt", "V", "make b.txt", "end two"], same, &[]),
        ("it only read it too", &["works one", "begin two", "read a.txt", "V", "read a.txt", "end two"], same, &[]),
        ("it was over before", &["begin two", "make a.txt", "end two", "works one", "U"], same, &[]),
        ("nobody is beside it", &["works one", "U"], same, &[]),
    ];
    for (number, (name, orders, wants, with)) in cases.into_iter().enumerate() {
        let (scratch, mut settings) = ready(&format!("unchanged-at-once-{number}"));
        settings.accepted.push(observer::PLUG_IN.to_owned());
        let mut worker = start(&settings, &scratch.at);
        let all = orders.iter().flat_map(|one| match *one {
            "U" => uses("ask ready"),
            "V" => uses("ask both"),
            one => vec![one],
        });
        for order in all.chain(["ask end"]) {
            assert_eq!(worker.ask(order), "ok", "{name}: {order}");
        }
        let unchanged = worker.watched.unchanged("one", &[scratch.at.join("a.txt")]);
        assert_eq!(unchanged, wants, "{name}");
        let parts: Vec<_> = unchanged.iter().map(|path| scratch.at.join(path)).collect();
        let seen = worker.watched.seen("one", &[], &parts);
        assert_eq!(raced(&seen), with, "{name}: {seen:?}");
        assert_eq!(
            worker.watched.unchanged("one", &[scratch.at.join("a.txt")]),
            Vec::<String>::new(),
            "{name}: its record is made"
        );
        worker.end();
    }
}

/// Somebody has a file open for writing and does not write while a unit runs. The unit has its content for an answer, also where the
/// last write was just before the look: that one waits until the next write has a later time.
#[test]
fn a_file_that_somebody_has_open_has_its_content_for_an_answer_also_just_after_a_write() {
    let (scratch, settings) = ready("written-now");
    let mut worker = start(&settings, &scratch.at);
    let path = scratch.at.join("a.txt");
    let writer = std::fs::File::options().write(true).open(&path).unwrap();
    for number in 0..50 {
        let unit = format!("one{number}");
        std::os::unix::fs::FileExt::write_all_at(&writer, format!("{number:02}").as_bytes(), 0).unwrap();
        for order in [format!("begin {unit}"), "read a.txt".to_owned(), format!("end {unit}")] {
            assert_eq!(worker.ask(&order), "ok", "{order}");
        }
        let got = asked(&worker.watched.seen(&unit, &[], &[]).asked, &Ask::File("a.txt".to_owned()));
        let is = answer::digest_at(path.as_os_str().as_encoded_bytes()).unwrap();
        assert_eq!(got, Some(Got::Found(is)), "{number}");
    }
    worker.end();
}

/// What a unit used only as it started goes out too, but not where a unit beside it changed that: the client answers for the file
/// as it was made, and nobody can say which one the start got.
#[test]
fn a_file_that_a_unit_beside_wrote_is_not_of_the_start() {
    let (same, with_two): (&[&str], &[(&str, &str)]) = (&["a.txt"], &[("a.txt", "two")]);
    let cases: [Beside; 4] = [
        ("before", &["works one", "begin two", "make a.txt", "ask a.txt", "ask both", "end two"], &[], with_two),
        ("after", &["works one", "ask a.txt", "ask ready", "begin two", "make a.txt", "end two"], &[], with_two),
        ("another file", &["works one", "ask a.txt", "ask ready", "begin two", "make b.txt", "end two"], same, &[]),
        ("nobody is beside it", &["works one", "ask a.txt", "ask ready"], same, &[]),
    ];
    let mut bad = Vec::new();
    for (number, (name, orders, wants, with)) in cases.into_iter().enumerate() {
        let (scratch, mut settings) = ready(&format!("start-at-once-{number}"));
        settings.accepted.push(observer::PLUG_IN.to_owned());
        let mut worker = start(&settings, &scratch.at);
        for order in [orders, &["ask end"]].concat() {
            assert_eq!(worker.ask(order), "ok", "{name}: {order}");
        }
        let at_start = worker.watched.at_start("one", &[scratch.at.join("a.txt")]);
        let parts: Vec<_> = at_start.iter().map(|path| scratch.at.join(path)).collect();
        let seen = worker.watched.seen("one", &[], &parts);
        if at_start != wants || raced(&seen) != with {
            bad.push(format!("{name}: of the start {at_start:?}, raced {:?}", raced(&seen)));
        }
        worker.end();
    }
    assert_eq!(bad, Vec::<String>::new());
}
