//! A record has the same questions whichever way the recorder watched, and also where it began in the middle of a run to trace
//! a process for its signals. A question that is missing would keep a result that does not hold any more.

mod common;

use common::{Lists, Scratch, Worker};
use observer::{Settings, Way};
use std::collections::BTreeSet;
use std::ffi::OsString;
use std::sync::Mutex;
use std::sync::atomic::{AtomicUsize, Ordering::Relaxed};

/// Every question of a run with its answer, and the gaps.
fn record(words: &[&str], way: Way) -> (BTreeSet<String>, Vec<String>) {
    static NEXT: AtomicUsize = AtomicUsize::new(0);
    let scratch = Scratch::new(&format!("ways-{}", NEXT.fetch_add(1, Relaxed)));
    std::fs::create_dir(scratch.at.join("below")).unwrap();
    let command: Vec<OsString> =
        [common::program(env!("CARGO_BIN_EXE_odd"))].iter().chain(words).map(OsString::from).collect();
    let settings =
        Settings { root: scratch.at.clone(), way, variables: vec!["PATH".to_owned()], ..common::settings(&scratch.at) };
    let env = [("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
    let mut watched = observer::start(&command, &scratch.at, &env, &settings, false).expect("it starts");
    assert_eq!(watched.wait().expect("it ends"), 0);
    let seen = watched.whole(&[]);
    (common::all(&seen).iter().map(|fact| format!("{fact:?}")).collect(), seen.gaps)
}

fn ways() -> Vec<Way> {
    if observer::can_notify() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] }
}

/// What belongs to no unit has no begin and no end. A directory on its way that a stranger moves for a while is seen when the record is
/// made, by its times.
#[test]
fn a_whole_program_is_not_kept_where_a_directory_was_moved_away_for_a_while() {
    for way in ways() {
        for (what, is_moved) in [("d/s", true), ("d", true), ("d/s", false)] {
            let scratch = Scratch::new("whole-away");
            let at = |name: &str| scratch.at.join(name);
            for (dir, text) in [("d/s", "mine"), ("w", "another"), ("w/s", "another")] {
                std::fs::create_dir_all(at(dir)).expect("a directory");
                std::fs::write(at(dir).join("x"), text).expect("a file");
            }
            std::thread::sleep(std::time::Duration::from_millis(20)); // so that the next change has another time
            let settings = Settings { way, ..common::settings(&scratch.at) };
            let line = "while read next; do read text < d/s/x; echo $text; done";
            let mut worker = Worker::start(&["/bin/sh", "-c", line], &scratch.at, &settings);
            assert_eq!(worker.ask("go"), "mine");
            if is_moved {
                std::fs::rename(at(what), at("old"))
                    .and_then(|()| std::fs::rename(at("w"), at(what)))
                    .expect("it moves");
                assert_eq!(worker.ask("go"), "another");
                std::fs::rename(at(what), at("w"))
                    .and_then(|()| std::fs::rename(at("old"), at(what)))
                    .expect("it comes back");
            }
            assert_eq!(worker.ask("go"), "mine");
            let seen = worker.watched.whole(&[]);
            let gaps: Vec<_> = seen.gaps.iter().filter(|gap| gap.starts_with("moved: ")).collect();
            assert_eq!(gaps.len(), usize::from(is_moved), "{way:?}, {what}, moved {is_moved}: {gaps:?}");
            worker.end();
        }
    }
}

/// How many filters a thread has, where the kernel says it. The path is that of a process or of a thread.
fn filters(of: &str) -> Option<u32> {
    let text = std::fs::read_to_string(format!("{of}/status")).ok()?;
    text.lines().find_map(|line| line.strip_prefix("Seccomp_filters:")?.trim().parse().ok())
}

/// The C library makes calls of its own while it holds a lock. If such a call of a thread of the recorder stopped at the filter,
/// the thread that has to answer it could wait for that lock.
#[test]
fn no_thread_of_the_recorder_has_the_filter_of_the_work() {
    for way in ways() {
        let scratch = Scratch::new("own-threads");
        let before = filters("/proc/thread-self");
        let settings = Settings { way, ..common::settings(&scratch.at) };
        let mut worker = Worker::start(&["/bin/sh", "-c", "echo ok; read stop"], &scratch.at, &settings);
        assert_eq!(worker.hear(), "ok");
        let work = filters(&format!("/proc/{}", worker.watched.pid()));
        assert_eq!(work, before.map(|many| many + 1), "{way:?}: the work has it");
        let threads = std::fs::read_dir("/proc/self/task").unwrap().map(|one| one.unwrap().path());
        // One can have ended since the listing.
        let more: Vec<_> =
            threads.filter(|one| filters(one.to_str().unwrap()).is_some_and(|many| Some(many) != before)).collect();
        assert!(more.is_empty(), "{way:?}: {more:?} have another number of filters than {before:?}");
        worker.end();
    }
}

/// The descriptors above the first three, by what they lead to. Of this process only those that a program it starts gets too.
fn open_beside(list: &str) -> BTreeSet<String> {
    let lines = list.lines().filter_map(|line| line.split_once(" -> ")).map(|(one, to)| (one.rsplit(' ').next(), to));
    lines.filter(|(one, _)| !["0", "1", "2"].map(Some).contains(one)).map(|(_, to)| to.to_owned()).collect()
}

/// At its start the work has the recorder's descriptors for a moment. Its program has none of them.
#[test]
fn nothing_that_the_recorder_opened_is_open_in_the_work() {
    use std::os::fd::AsRawFd;
    let env = [("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
    for (way, piped) in ways().into_iter().flat_map(|way| [(way, true), (way, false)]) {
        let scratch = Scratch::new("open");
        // This process hands it on to each program that it starts, unless somebody closes it.
        let own = std::fs::File::create(scratch.at.join("own.txt")).unwrap();
        assert_eq!(unsafe { libc::fcntl(own.as_raw_fd(), libc::F_SETFD, 0) }, 0);
        // What a program has that this one starts by itself.
        let list = std::process::Command::new("/bin/ls").args(["-l", "/proc/self/fd"]).output().unwrap();
        let usual = open_beside(&String::from_utf8(list.stdout).unwrap());
        let settings = Settings { way, ..common::settings(&scratch.at) };
        let line = ["/bin/sh", "-c", "exec ls -l /proc/self/fd > open.txt"].map(OsString::from);
        let mut watched = observer::start(&line, &scratch.at, &env, &settings, piped).unwrap();
        drop(watched.pipes());
        assert_eq!(watched.wait().unwrap(), 0, "{way:?}, {piped}");
        let mut open = open_beside(&std::fs::read_to_string(scratch.at.join("open.txt")).unwrap());
        // `ls` has the directory open that it lists, and each has a number of its own.
        open.retain(|one| !one.ends_with("/fd"));
        println!("{way:?}, with pipes {piped}: {open:?}, usual {usual:?}");
        let has_own = open.iter().any(|one| one.ends_with("/own.txt"));
        assert_eq!(has_own, !piped, "{way:?}: without pipes the work has what this process has open");
        assert!(
            if piped { open.is_empty() } else { open.is_subset(&usual) },
            "{way:?}, {piped}: {open:?}, usual {usual:?}"
        );
    }
}

/// It asks before the recorder traces it, while that begins, and after it.
#[test]
fn a_process_that_is_traced_from_the_middle_of_a_run_loses_no_question() {
    let names: Vec<String> = (0..5)
        .flat_map(|at| (0..500).map(move |n| format!("across-{at}-{n}")))
        .chain(["before", "after", "below/in-another-directory", "below/child"].map(str::to_owned))
        .collect();
    let alike = record(&["moves", "restart"], ways()[0]);
    let bad = Mutex::new(Vec::new());
    let runs: Vec<_> = ways()
        .into_iter()
        .flat_map(|way| ["restart", "0"].map(|handler| (way, handler)))
        .flat_map(|(way, handler)| (0..20).map(move |round| (way, handler, round)))
        .collect();
    common::side_by_side(8, &runs, |(way, handler, round)| {
        let now = record(&["moves", handler], *way);
        let quoted: BTreeSet<&str> = now.0.iter().flat_map(|fact| fact.split('"').skip(1).step_by(2)).collect();
        let lost: Vec<_> = names.iter().filter(|name| !quoted.contains(name.as_str())).collect();
        let fewer: Vec<_> = alike.0.difference(&now.0).collect();
        let more: Vec<_> = now.0.difference(&alike.0).collect();
        if *round == 0 {
            println!("{way:?}, handler {handler}: {} questions, gaps {:?}", now.0.len(), now.1);
        }
        if !(lost.is_empty() && fewer.is_empty() && more.is_empty() && now.1.is_empty()) {
            let few = |all: &[&String]| (all.len(), all.iter().take(2).map(|one| (*one).clone()).collect::<Vec<_>>());
            bad.lock().unwrap().push(format!(
                "{way:?}, handler {handler}, round {round}: of {} names lost {:?}, fewer {:?}, more {:?}, gaps {:?}",
                names.len(),
                few(&lost),
                few(&fewer),
                few(&more),
                now.1
            ));
        }
    });
    let bad = bad.into_inner().unwrap();
    println!("{} of {} runs differ: {:#?}", bad.len(), runs.len(), bad.iter().step_by(7).collect::<Vec<_>>());
    assert!(bad.is_empty());
}

/// Two directories with a file of one name, and what a program says that goes from one to the other, with its record.
fn between(name: &str, words: &str, way: Way) -> (String, Vec<observer::Fact>, Vec<String>) {
    let scratch = Scratch::new(name);
    for dir in ["s", "t"] {
        scratch.write(&format!("{dir}/b"), dir);
    }
    let settings = Settings {
        way,
        results: vec![scratch.at.join("said")],
        variables: vec!["PATH".to_owned()],
        ..common::settings(&scratch.at)
    };
    let words = words.replace("{d}", scratch.at.to_str().unwrap());
    let (ended, seen) =
        common::run(&scratch.at, &settings, &format!("{} {words} > said", common::program(env!("CARGO_BIN_EXE_odd"))));
    assert_eq!(ended, 0, "{words}");
    (std::fs::read_to_string(scratch.at.join("said")).unwrap(), common::all(&seen), seen.gaps)
}

fn asks(facts: &[observer::Fact], file: &str) -> bool {
    facts.iter().any(|(ask, _)| *ask == observer::Ask::File(file.to_owned()))
}

/// The kernel takes the directory of the process when it makes the call, and that is after the recorder read it. While one thread waits
/// in such a call, nobody can say from which directory it goes.
#[test]
fn a_call_that_is_on_its_way_while_another_thread_changes_the_directory_is_asked_for_both() {
    for way in ways() {
        let (_, facts, gaps) = between("waits-beside", "waits-beside {d}/s {d}/t p reads", way);
        assert_eq!(gaps, Vec::<String>::new(), "{way:?}");
        assert!(asks(&facts, "t/p"), "{way:?}: {facts:?}");
        // Whether a file is the program's own depends on where it made it.
        let (_, _, gaps) = between("waits-beside-to-write", "waits-beside {d}/s {d}/t p writes", way);
        assert!(gaps.len() == 1 && gaps[0].contains("changed its directory while a call"), "{way:?}: {gaps:?}");
    }
}

/// What a program really read is in its record, though another thread, or a process with the same directory, changes that all the time.
#[test]
fn what_is_read_while_the_directory_changes_is_in_the_record() {
    let (mut bad, mut read_both) = (Vec::new(), BTreeSet::new());
    for (who, name) in ["thread", "process"].iter().flat_map(|who| [(who, "./b"), (who, "/proc/self/cwd/b")]) {
        for way in ways() {
            for round in 0..20 {
                let (said, facts, gaps) =
                    between("goes-beside", &format!("reads-beside {who} {{d}}/s {{d}}/t {name}"), way);
                let read = ["s", "t"].into_iter().find(|dir| said.trim() == *dir).expect("what it read");
                read_both.insert(read);
                if !asks(&facts, &format!("{read}/b")) || !gaps.is_empty() {
                    bad.push(format!("{name}, {who}, {way:?}, round {round}: read {read}/b, gaps {gaps:?}"));
                }
            }
        }
    }
    println!("{} of {} runs are wrong: {bad:#?}", bad.len(), ways().len() * 80);
    assert_eq!(read_both.len(), 2, "it always read the same one, so this shows nothing");
    assert!(bad.is_empty());
}

/// The whole record of each unit of a worker is the same by either way. That the work may begin in its directory is one of its
/// answers.
#[test]
fn a_unit_has_the_same_questions_by_either_way() {
    let mut bad = Vec::new();
    for accepted in [vec![], vec![observer::PLUG_IN.to_owned()]] {
        let mut by_way: Vec<Vec<BTreeSet<String>>> = Vec::new();
        for way in ways() {
            let scratch = Scratch::new("ways-unit");
            for name in ["early.txt", "a.txt", "b.txt"] {
                scratch.write(name, name);
            }
            let mut settings = common::settings(&scratch.at);
            settings.way = way;
            settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
            settings.mark = Some(scratch.at.join("marks"));
            settings.accepted = accepted.clone();
            let mut worker =
                Worker::start(&[common::program(env!("CARGO_BIN_EXE_toy-worker"))], &scratch.at, &settings);
            assert_eq!(worker.ask("read early.txt"), "ok");
            let mut lists = Lists::default();
            let mut units = Vec::new();
            for (unit, file) in [("one", "a.txt"), ("two", "b.txt")] {
                for order in ["begin", "read", "list", "run", "end"] {
                    let what = match order {
                        "read" => file,
                        "list" => ".",
                        "run" => "/bin/true",
                        _ => unit,
                    };
                    assert_eq!(worker.ask(&format!("{order} {what}")), "ok", "{order} {what}");
                }
                let seen = worker.watched.seen(unit, &[], &[]);
                let facts: BTreeSet<String> = lists.all(&seen).iter().map(|fact| format!("{fact:?}")).collect();
                let has = facts.iter().any(|fact| fact.contains("May(\".\", \"run\")"));
                println!(
                    "{way:?}, {accepted:?}, unit {unit}: {} questions, may begin {has}, gaps {:?}",
                    facts.len(),
                    seen.gaps
                );
                if !has || !seen.gaps.is_empty() {
                    bad.push(format!("{way:?}, {accepted:?}, unit {unit}: may begin {has}, gaps {:?}", seen.gaps));
                }
                units.push(facts);
            }
            worker.end();
            by_way.push(units);
        }
        for other in &by_way[1..] {
            for (unit, (one, other)) in by_way[0].iter().zip(other).enumerate() {
                let (fewer, more): (Vec<_>, Vec<_>) =
                    (one.difference(other).collect(), other.difference(one).collect());
                println!(
                    "{accepted:?}, unit {unit}: by trace {} questions fewer {fewer:?}, {} more {more:?}",
                    fewer.len(),
                    more.len()
                );
                if !(fewer.is_empty() && more.is_empty()) {
                    bad.push(format!("{accepted:?}, unit {unit}: by trace fewer {fewer:?}, more {more:?}"));
                }
            }
        }
    }
    assert!(bad.is_empty(), "{bad:#?}");
}
