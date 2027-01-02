//! Two units that change one place that is no output of the unit that looks there. A look at what a unit changed itself is in no
//! question of its record, so the engine has to find out whether another unit was there in between ([`Own`]).
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Complete, Ended, Own, Ran, Unit, Why};
use incremental::races::{Raced, Races, nanos};
use incremental::reason::{Excluded, Gap, NotUsed};
use serde_json::json;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::os::unix::fs::symlink;
use std::time::SystemTime;

/// What a unit says of its own places. A path of `outputs` is one of its outputs.
#[derive(Clone, Copy, Default)]
struct Says {
    changed: &'static [&'static str],
    seen: &'static [&'static str],
    listed: &'static [&'static str],
    outputs: &'static [&'static str],
    /// When it ran, where it says so, in milliseconds after `since`.
    time: Option<(u64, u64)>,
}

/// `since` is a moment before the unit was given out, in nanoseconds.
fn own(says: Says, since: u64) -> Option<Box<Own>> {
    let all = |paths: &[&str]| paths.iter().map(|path| (*path).to_owned()).collect();
    let at = |ms: u64| since + ms * 1_000_000;
    Some(Box::new(Own {
        changed: all(says.changed),
        seen: all(says.seen),
        listed: all(says.listed),
        lists: None,
        began: says.time.map(|(began, _)| at(began)),
        ended: says.time.map(|(_, ended)| at(ended)),
        changed_at: Default::default(),
    }))
}

/// The run of a unit that says this.
fn run(scratch: &Scratch, name: &str, says: Says, since: u64) -> Ran {
    let mut ran = Ran { own: own(says, since), ..done(name, Vec::new()) };
    for path in says.outputs {
        scratch.write(path, name);
        ran = with_path(ran, path, path);
    }
    ran
}

fn why(other: &str, path: &str) -> Why {
    let what =
        format!("{other} changed {path} while it ran, where it looked once more after it had changed that itself");
    let gap = Gap::Raced { path: path.to_owned(), unit: other.to_owned(), others: Vec::new() };
    Why::Excluded(Excluded::new(NotUsed::Incomplete(gap), format!("its record may miss something: {what}")))
}

/// Runs `a` and `b`, which nothing orders, from nothing, and gives of which of them the run says that the next one starts it, and
/// why. That run then starts them and no other, for that reason, and the one after it keeps both.
fn raced(a: Says, b: Says, order: [&str; 2], slowest: Option<&str>) -> BTreeMap<String, Why> {
    let scratch = Scratch::new();
    std::fs::create_dir_all(scratch.path("r")).unwrap();
    symlink("r", scratch.path("l")).unwrap();
    // Long after both are given out, as the engine reads no unit's end before that.
    let since = nanos(SystemTime::now()) + 1_000_000_000;
    let does = |name: &str| run(&scratch, name, if name == "a" { a } else { b }, since);
    let mut plugin = Closures::new(order.map(unit).into(), |_, asked| yes(asked), does);
    plugin.takes = 2;
    plugin.slowest = slowest.map(str::to_owned);
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    assert!(ends.values().all(|end| matches!(end, End::Ran(Why::NoRecord, _))), "{ends:?}");
    let started = plugin.started.borrow().iter().flatten().count();
    assert_eq!(started, 2, "a unit started twice in one run");
    // Alone, so that nothing runs beside it, whatever it says.
    for (name, why) in &later {
        plugin.units = vec![unit(name)];
        the_next_run_starts(&scratch, &mut plugin, name, why);
    }
    plugin.units = order.map(unit).into();
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{later:?}: {ends:?}");
    later
}

/// Each case in both orders of the two units, and with either one's end heard long after the other's record was written.
#[test]
fn a_unit_that_looked_where_another_one_changed_its_own_place_is_for_the_next_run() {
    const MINE: Says = Says { changed: &["r/x"], seen: &["r/x"], listed: &[], outputs: &[], time: None };
    const LISTS: Says = Says { changed: &["r/", "r/x"], seen: &[], listed: &["r"], outputs: &[], time: None };
    const NOTHING: Says = Says { changed: &[], seen: &[], listed: &[], outputs: &[], time: None };
    let changes = |changed| Says { changed, ..NOTHING };
    let gives = |outputs| Says { outputs, ..NOTHING };
    // What the case is, what both say, what `b` changed of `a`, and what `a` changed of `b`.
    type Case = (&'static str, Says, Says, Option<&'static str>, Option<&'static str>);
    let cases: Vec<Case> = vec![
        ("the same path", MINE, changes(&["r/x"]), Some("r/x"), None),
        ("both looked", MINE, MINE, Some("r/x"), Some("r/x")),
        ("nobody looked", changes(&["r/x"]), changes(&["r/x"]), None, None),
        ("nobody else says anything", MINE, NOTHING, None, None),
        ("its neighbour", MINE, changes(&["r/y"]), None, None),
        ("one whose name begins the same", MINE, changes(&["r/x2"]), None, None),
        ("what is below it", MINE, changes(&["r/x/y"]), None, None),
        ("the directory is another one", MINE, changes(&["r"]), Some("r"), None),
        ("the directory was only made", MINE, changes(&["r/"]), None, None),
        ("a new entry", LISTS, changes(&["r/new"]), Some("r/new"), None),
        ("a new directory", LISTS, changes(&["r/new/"]), Some("r/new"), None),
        ("an entry further below", LISTS, changes(&["r/new/one"]), None, None),
        ("the listed directory is another one", LISTS, changes(&["r"]), Some("r"), None),
        ("an output", MINE, gives(&["r/x"]), Some("r/x"), None),
        ("an output through a link", MINE, gives(&["l/x"]), Some("r/x"), None),
        ("an output beside it", MINE, gives(&["r/y"]), None, None),
    ];
    for (what, a, b, of_a, of_b) in cases {
        for order in [["a", "b"], ["b", "a"]] {
            for slowest in [None, Some("a"), Some("b")] {
                let of = |unit: &str, other, path: Option<&str>| path.map(|path| (unit.to_owned(), why(other, path)));
                let wanted: BTreeMap<String, Why> = of("a", "b", of_a).into_iter().chain(of("b", "a", of_b)).collect();
                assert_eq!(raced(a, b, order, slowest), wanted, "{what}, {order:?}, {slowest:?} ends last");
            }
        }
    }
}

/// One process runs two units one after the other, and the engine hears of the end of the first when the second has begun. Where
/// the units say when they ran, that counts. The control says nothing of it.
#[test]
fn units_that_say_that_one_ran_after_the_other_do_not_disturb_each_other() {
    let says = |time| Says { changed: &["r/x"], seen: &["r/x"], time, ..Says::default() };
    let both = |a, b| raced(says(a), says(b), ["a", "b"], None).into_keys().collect::<Vec<_>>();
    assert_eq!(both(Some((10, 20)), Some((20, 30))), [""; 0]);
    assert_eq!(both(Some((20, 30)), Some((10, 20))), [""; 0]);
    assert_eq!(both(Some((10, 21)), Some((20, 30))), ["a", "b"]);
    assert_eq!(both(Some((10, 40)), Some((20, 30))), ["a", "b"]);
    assert_eq!(both(None, None), ["a", "b"]);
}

/// `b` fails after it changed `r/x`. It changed the place all the same, so `a` is for the next run. `b` has nothing to lose.
#[test]
fn a_unit_that_failed_changed_the_place_all_the_same() {
    for (path, wanted) in [("r/x", vec!["a"]), ("r/y", vec![])] {
        let scratch = Scratch::new();
        let does = |name: &str| {
            let says = if name == "a" {
                Says { changed: &["r/x"], seen: &["r/x"], ..Says::default() }
            } else {
                Says { changed: if path == "r/x" { &["r/x"] } else { &["r/y"] }, ..Says::default() }
            };
            let ran = run(&scratch, name, says, 0);
            if name == "a" { ran } else { Ran { ended: Ended::Failed, word: Some("it broke".to_owned()), ..ran } }
        };
        for order in [["a", "b"], ["b", "a"]] {
            let mut plugin = Closures::new(order.map(unit).into(), |_, asked| yes(asked), does);
            plugin.takes = 2;
            let scratch = Scratch::new();
            let (ends, later) = drive_and_later(&scratch, &mut plugin);
            assert!(matches!(&ends["b"], End::Failed(..)), "{ends:?}");
            assert_eq!(later.keys().collect::<Vec<_>>(), wanted, "{path}, {order:?}: {later:?}");
        }
    }
}

/// `b` is kept, and its output `r/x` is put back once `c` ended, while `a` runs, which made `r/x` and looks there. It comes over another
/// file, or to a place where nothing is.
#[test]
fn an_output_that_is_put_back_while_a_unit_runs_counts_as_changed() {
    for (looks, is_free) in [(true, true), (true, false), (false, true), (false, false)] {
        let scratch = Scratch::new();
        let races = Cell::new(false);
        for name in ["a", "b", "c"] {
            scratch.write(&format!("{name}.in"), "one");
        }
        let does = |name: &str| {
            let input = file(&format!("{name}.in"));
            let asked = vec![got(input, &incremental::world::digest(scratch.read(&format!("{name}.in")).as_bytes()))];
            let ran = done(name, asked);
            if name == "b" {
                scratch.write("r/x", &scratch.read("b.in"));
                return with_path(ran, "x", "r/x");
            }
            let seen: &[&str] = if looks { &["r/x"] } else { &[] };
            let says = Says { changed: &["r/x"], seen, ..Says::default() };
            Ran { own: if races.get() && name == "a" { own(says, 0) } else { None }, ..ran }
        };
        let units = vec![unit("a"), needs("b", &["c"]), unit("c")];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), does);
        plugin.takes = 2;
        let kept_after = |plugin: &mut Closures| {
            scratch.drive(plugin);
            std::thread::sleep(std::time::Duration::from_millis(70));
        };
        kept_after(&mut plugin);
        scratch.write("b.in", "two");
        kept_after(&mut plugin);
        for (name, text) in [("a", "two"), ("b", "one"), ("c", "two")] {
            scratch.write(&format!("{name}.in"), text);
        }
        if is_free {
            std::fs::remove_file(scratch.path("r/x")).unwrap();
        }
        races.set(true);
        plugin.slowest = Some("a".to_owned());
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        assert_eq!(ends["b"], RESTORED, "{ends:?}");
        let wanted: BTreeMap<String, Why> = looks.then(|| ("a".to_owned(), why("b", "r/x"))).into_iter().collect();
        assert_eq!(later, wanted, "{ends:?}");
        for (name, why) in &later {
            the_next_run_starts(&scratch, &mut plugin, name, why);
        }
    }
}

/// `a` and `b` both make something at `r/x`. `a` begins while the engine copies the file of `b` back there: it writes its own, and once it
/// looks, that of `b` lies there. From nothing it would find its own. So its record is not used, and the next run starts it. `a` begins
/// once the copy is under way, which the half that the engine builds beside `r/x` shows: one that began before the engine noted the put
/// ran beside it in any case. One that wrote `r/x` after the note but before the copy began was found without the repair too, not known
/// by what.
#[test]
fn a_unit_that_began_while_the_file_of_another_came_back_runs_again() {
    // On a busy machine `a` may begin only once that file is whole.
    assert!((0..10).any(began_while_a_file_came_back), "--> UNKNOWN: `a` never saw the file of `b`");
}

/// Whether `a` saw the file of `b`, if it begins so many milliseconds after the copy of that one began.
fn began_while_a_file_came_back(after: u64) -> bool {
    use std::time::Duration;
    let scratch = Scratch::new();
    let place = scratch.path("r/x");
    // It takes a while to copy.
    let of_b = |text: &str| text.repeat(32 << 20 >> 3);
    let says = Says { changed: &["r/x"], seen: &["r/x"], ..Says::default() };
    let asks = |name: &str| {
        let input = format!("{name}.in");
        vec![got(file(&input), &incremental::world::digest(scratch.read(&input).as_bytes()))]
    };
    let sees = |text: &str| scratch.write("out/a", &format!("it saw {}", &text[..text.len().min(8)]));
    let does = |name: &str| {
        let ran = done(name, asks(name));
        match name {
            "a" => {
                scratch.write("r/x", "mine now");
                sees(&scratch.read("r/x"));
                with_path(Ran { own: own(says, 0), ..ran }, "saw", "out/a")
            }
            "b" => {
                scratch.write("r/x", &of_b(&scratch.read("b.in")));
                with_path(ran, "x", "r/x")
            }
            _ => ran,
        }
    };
    type Seen = (String, SystemTime, SystemTime);
    let ran: std::sync::Mutex<Option<std::thread::JoinHandle<Seen>>> = std::sync::Mutex::new(None);
    let units = vec![unit("a"), needs("b", &["c"]), unit("c")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), does);
    ["a", "c"].iter().for_each(|name| scratch.write(&format!("{name}.in"), "one"));
    scratch.write("b.in", "b's text");
    scratch.drive(&mut plugin);
    ["a", "c"].iter().for_each(|name| scratch.write(&format!("{name}.in"), "two"));
    std::fs::remove_dir_all(scratch.path("r")).unwrap();

    // `a` is given out with `c`, and begins later: a process that runs one unit after the other says so. `b` comes back once `c` ended.
    plugin.comes_back = Some((
        "b".to_owned(),
        Box::new(|| {
            let place = place.clone();
            *ran.lock().unwrap() = Some(std::thread::spawn(move || {
                let dir = place.parent().unwrap().to_owned();
                let is_copying = || {
                    let mut halves = std::fs::read_dir(&dir).into_iter().flatten().flatten();
                    halves.any(|one| one.file_name().to_string_lossy().starts_with(".incremental-"))
                };
                let since = SystemTime::now();
                while !is_copying() && since.elapsed().is_ok_and(|waited| waited < Duration::from_secs(3)) {
                    std::hint::spin_loop();
                }
                std::thread::sleep(Duration::from_millis(after));
                let began = SystemTime::now();
                std::fs::create_dir_all(place.parent().unwrap()).unwrap();
                std::fs::write(&place, "mine now").unwrap();
                let looks = || std::fs::read_to_string(&place).unwrap_or_default();
                let mut seen = looks();
                while !seen.starts_with("b's text")
                    && began.elapsed().is_ok_and(|waited| waited < Duration::from_secs(3))
                {
                    std::thread::sleep(Duration::from_millis(1));
                    seen = looks();
                }
                (seen, began, SystemTime::now())
            }));
        }),
    ));
    plugin.takes = 2;
    plugin.slowest = Some("a".to_owned());
    plugin.at_last = Some(Box::new(|ran_a| {
        let (seen, began, ended) = ran.lock().unwrap().take().expect("b comes back").join().unwrap();
        sees(&seen);
        let own = ran_a.own.as_mut().unwrap();
        (own.began, own.ended) = (Some(nanos(began)), Some(nanos(ended)));
    }));
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    assert_eq!(ends["b"], RESTORED, "{ends:?}");
    if scratch.read("out/a") != "it saw b's text" {
        return false;
    }
    (plugin.comes_back, plugin.at_last, plugin.slowest) = (None, None, None);
    let next = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("out/a"), "it saw mine now", "--> WRONG KEEP: {next:?}");
    assert_eq!(later, BTreeMap::from([("a".to_owned(), why("b", "r/x"))]));
    true
}

/// `b` is kept, and its many outputs come back at once, once `c` ended, while `a` runs, which changes those places itself and looks
/// there, but begins only once all of them are back, as a process that runs one unit after the other says. Nothing there changed
/// while it ran, so its record is used: this run starts it once, and the next one keeps all. The other side of the scene above.
#[test]
fn a_unit_that_began_once_the_outputs_of_another_were_back_is_kept() {
    const COUNT: usize = 50;
    let places: Vec<String> = (0..COUNT).map(|number| format!("r/x{number}")).collect();
    let scratch = Scratch::new();
    let looked = Cell::new(false);
    for name in ["a", "b", "c"] {
        scratch.write(&format!("{name}.in"), "one");
    }
    let does = |name: &str| {
        let input = format!("{name}.in");
        let ran = done(name, vec![got(file(&input), &incremental::world::digest(scratch.read(&input).as_bytes()))]);
        if name != "b" {
            return ran;
        }
        places.iter().fold(ran, |ran, path| {
            scratch.write(path, &scratch.read("b.in"));
            with_path(ran, path, path)
        })
    };
    let units = vec![unit("a"), needs("b", &["c"]), unit("c")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), does);
    plugin.takes = 2;
    scratch.drive(&mut plugin);
    scratch.write("b.in", "two");
    scratch.drive(&mut plugin);
    for (name, text) in [("a", "two"), ("b", "one"), ("c", "two")] {
        scratch.write(&format!("{name}.in"), text);
    }
    plugin.slowest = Some("a".to_owned());
    plugin.at_last = Some(Box::new(|ran_a| {
        let began = SystemTime::now();
        looked.set(places.iter().all(|path| scratch.read(path) == "one"));
        ran_a.own = Some(Box::new(Own {
            changed: places.clone(),
            seen: places.clone(),
            listed: Vec::new(),
            lists: None,
            began: Some(nanos(began)),
            ended: Some(nanos(SystemTime::now())),
            changed_at: Default::default(),
        }));
    }));
    plugin.started.borrow_mut().clear();
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    assert!(looked.get(), "--> UNKNOWN: `a` did not find the outputs of `b` back: {ends:?}");
    assert_eq!(ends["b"], RESTORED, "{ends:?}");
    let started = plugin.started.borrow().iter().flatten().filter(|one| one.unit == "a").count();
    assert_eq!((started, later), (1, BTreeMap::new()), "--> NEEDLESS START: {ends:?}");
    (plugin.at_last, plugin.slowest) = (None, None);
    runs_nothing(&scratch, &mut plugin);
}

/// The engine writes for a while. A unit that began and looked within that time can have found what was there before, or what came.
/// One that ended before the write began, or began once it was done, cannot.
#[test]
fn a_unit_that_began_while_the_engine_wrote_ran_beside_that() {
    let step = || {
        std::thread::sleep(std::time::Duration::from_millis(5));
        SystemTime::now()
    };
    for when in ["within", "before", "after"] {
        let mut races = Races::default();
        races.starts("a");
        let at = [step(), step()];
        let (look, ended) = match when {
            // The write began before the look, and was done after it.
            "within" => {
                step();
                races.put("b", "/project/r/x".as_ref(), at[0]);
                (at[1], SystemTime::now())
            }
            // The unit looked and ended before the write began.
            "before" => {
                step();
                races.put("b", "/project/r/x".as_ref(), at[1]);
                (at[0], at[0])
            }
            // The write was done before the unit began.
            _ => {
                races.put("b", "/project/r/x".as_ref(), at[0]);
                let look = step();
                (look, step())
            }
        };
        let places = || vec!["r/x".to_owned()];
        let own = Own {
            changed: places(),
            seen: places(),
            listed: Vec::new(),
            lists: None,
            began: Some(nanos(look)),
            ended: Some(nanos(ended)),
            changed_at: Default::default(),
        };
        let raced = races.ends("a", &own, std::iter::empty(), |path| std::path::Path::new("/project").join(path));
        let (unit, other) = ("a".to_owned(), "b".to_owned());
        let other = Raced { unit, other, path: "/project/r/x".into(), broke_off: false };
        assert_eq!(raced, (when == "within").then_some(other).into_iter().collect::<Vec<_>>(), "{when}");
    }
}

/// What the plug-in itself said of its record stays, and a line without the field is as one before there was one.
#[test]
fn the_word_of_the_plug_in_comes_first_and_the_field_can_be_left_out() {
    let scratch = Scratch::new();
    let says = Says { changed: &["r/x"], seen: &["r/x"], ..Says::default() };
    let does = |name: &str| {
        let complete = if name == "a" { Complete::No("it left a process".into()) } else { Complete::Yes };
        Ran { complete, ..run(&scratch, name, says, 0) }
    };
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), does);
    plugin.takes = 2;
    let (_, later) = drive_and_later(&scratch, &mut plugin);
    let why = "its record may miss something: it left a process";
    assert_eq!(later["a"], Why::Excluded(Excluded::new(NotUsed::Incomplete(Gap::Said), why)));
    assert_eq!(later["b"], self::why("a", "r/x"));

    let line = |more: serde_json::Value| {
        let mut line = json!({"unit": "a", "ended": "done"});
        line.as_object_mut().unwrap().extend(more.as_object().unwrap().clone());
        serde_json::from_value::<Ran>(line)
    };
    assert_eq!(line(json!({})).unwrap().own, None);
    let full = json!({"changed": ["r/", "r/x"], "seen": ["r/x"], "listed": ["r"], "began": 1, "ended": 2});
    let ran = line(json!({"own": full})).unwrap();
    assert_eq!(serde_json::to_value(&ran).unwrap()["own"], full);
    assert!(line(json!({"own": {"looked": []}})).is_err());
}

/// Two units that run at once and look at a place that both change.
const BOTH: Says = Says { changed: &["r/x"], seen: &["r/x"], listed: &[], outputs: &[], time: None };

/// Lets the engine run these units again and again with nothing changed in between, until a run starts nothing, and gives the
/// units that each run started, request by request. A build that does not come to rest is a fault, and one that hangs too.
fn until_rest(plugin: &mut Closures, scratch: &Scratch, jobs: usize) -> Vec<Vec<Vec<String>>> {
    let mut runs = Vec::new();
    loop {
        plugin.started.borrow_mut().clear();
        drive(&mut scratch.engine(plugin), &[], jobs).unwrap();
        let names = |units: &Vec<incremental::message::Do>| units.iter().map(|one| one.unit.clone()).collect();
        let started: Vec<Vec<String>> = plugin.started.borrow().iter().map(names).collect();
        if started.is_empty() {
            return runs;
        }
        runs.push(started);
        assert!(runs.len() < 12, "it does not come to rest: {runs:?}");
    }
}

fn sorted(run: &[Vec<String>]) -> Vec<&str> {
    let mut names: Vec<&str> = run.iter().flatten().map(String::as_str).collect();
    names.sort_unstable();
    names
}

/// Ends the test program where this is not over in time. A build that hangs would else be a test that never ends.
struct Limit(std::sync::mpsc::Sender<()>);

impl Limit {
    fn new(seconds: u64) -> Self {
        let (over, wait) = std::sync::mpsc::channel::<()>();
        std::thread::spawn(move || {
            if wait.recv_timeout(std::time::Duration::from_secs(seconds))
                == Err(std::sync::mpsc::RecvTimeoutError::Timeout)
            {
                eprintln!("a build did not end within {seconds} s");
                std::process::exit(101);
            }
        });
        Self(over)
    }
}

impl Drop for Limit {
    fn drop(&mut self) {
        let _ = self.0.send(());
    }
}

/// Without the second half of the rule the two would run at once in each run, and no run would be the last one.
#[test]
fn two_units_that_raced_run_one_after_the_other_in_the_next_run_and_then_rest() {
    let _limit = Limit::new(60);
    let scratch = Scratch::new();
    // `c` disturbs nobody. It has no record that can be used, so it runs each time, and waits until those two have ended.
    let skips = Cell::new(true);
    let does = |name: &str| {
        let ran = run(&scratch, name, if name == "c" { Says::default() } else { BOTH }, 0);
        let is_open = name == "c" && skips.get();
        if is_open { Ran { complete: Complete::No("it skipped a part".into()), ..ran } } else { ran }
    };
    let mut plugin = Closures::new(["a", "b", "c"].map(unit).into(), |_, asked| yes(asked), does);
    plugin.takes = 3;
    let names = |plugin: &Closures| -> Vec<String> {
        plugin.started.borrow_mut().drain(..).flatten().map(|one| one.unit).collect()
    };
    let (_, later) = drive_and_later(&scratch, &mut plugin);
    assert_eq!(later.keys().collect::<Vec<_>>(), ["a", "b"]);
    assert_eq!(names(&plugin), ["a", "b", "c"]);
    let (_, later) = drive_and_later(&scratch, &mut plugin);
    assert_eq!(later, BTreeMap::new());
    assert_eq!(names(&plugin), ["a", "b", "c"], "nothing runs beside one that raced");
    skips.set(false);
    scratch.drive(&mut plugin);
    assert_eq!(names(&plugin), ["c"]);
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

/// Only `a` looked, so only its record names the two. `b` waits for it all the same, and it for `b`. Where the other one is
/// kept, or is no unit of the project any more, there is nobody to wait for.
#[test]
fn one_record_that_names_the_other_unit_is_enough_and_a_unit_that_does_not_run_holds_nobody_back() {
    let _limit = Limit::new(60);
    for order in [["a", "b"], ["b", "a"]] {
        for then in ["both", "kept", "gone"] {
            let scratch = Scratch::new();
            scratch.write("b.in", "one");
            let does = |name: &str| {
                let input = file("b.in");
                let digest = incremental::world::digest(scratch.read("b.in").as_bytes());
                let says = if name == "a" { BOTH } else { Says { changed: &["r/x"], ..Says::default() } };
                let asked = if name == "b" { vec![got(input, &digest)] } else { Vec::new() };
                Ran { own: own(says, 0), ..done(name, asked) }
            };
            let mut plugin = Closures::new(order.map(unit).into(), |_, asked| yes(asked), does);
            plugin.takes = 2;
            let (_, later) = drive_and_later(&scratch, &mut plugin);
            assert_eq!(later.keys().collect::<Vec<_>>(), ["a"]);
            std::thread::sleep(std::time::Duration::from_millis(70));
            match then {
                "both" => scratch.write("b.in", "two"),
                "gone" => plugin.units = vec![unit("a")],
                _ => {}
            }
            let runs = until_rest(&mut plugin, &scratch, 4);
            let wanted = if then == "both" { vec!["a", "b"] } else { vec!["a"] };
            assert_eq!(runs.iter().map(|run| sorted(run)).collect::<Vec<_>>(), [wanted], "{order:?}, {then}: {runs:?}");
        }
    }
}

/// Only the record of `a` names the two, and `b` is given out first, since `a` needs `x`. So nothing that runs says that `a` has
/// to wait: its own record does.
#[test]
fn the_record_of_the_unit_that_is_given_out_later_is_enough_too() {
    let _limit = Limit::new(60);
    let scratch = Scratch::new();
    scratch.write("b.in", "one");
    let does = |name: &str| {
        let digest = incremental::world::digest(scratch.read("b.in").as_bytes());
        match name {
            "a" => run(&scratch, name, BOTH, 0),
            "b" => {
                let says = Says { changed: &["r/x"], ..Says::default() };
                Ran { own: own(says, 0), ..done(name, vec![got(file("b.in"), &digest)]) }
            }
            _ => done(name, Vec::new()),
        }
    };
    let units = vec![unit("x"), needs("a", &["x"]), unit("b")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), does);
    plugin.takes = 2;
    plugin.slowest = Some("b".to_owned());
    let (_, later) = drive_and_later(&scratch, &mut plugin);
    assert_eq!(later.keys().collect::<Vec<_>>(), ["a"]);
    std::thread::sleep(std::time::Duration::from_millis(70));
    scratch.write("b.in", "two");
    let runs = until_rest(&mut plugin, &scratch, 4);
    assert_eq!(runs, [[["b"], ["a"]]], "`a` ran beside `b` again, or was given out before it");
}

/// Units of one asker go in one request, and the plug-in can run them side by side. So two of them that raced go in two.
#[test]
fn two_units_of_one_request_that_raced_go_in_two() {
    let _limit = Limit::new(60);
    let scratch = Scratch::new();
    let does = |name: &str| run(&scratch, name, if name == "c" { Says::default() } else { BOTH }, 0);
    let of_one = |name: &str| Unit { asker: Some("module".to_owned()), ..unit(name) };
    let mut plugin = Closures::new(["a", "b"].map(of_one).into(), |_, asked| yes(asked), does);
    plugin.takes = 4;
    let runs = until_rest(&mut plugin, &scratch, 4);
    assert_eq!(runs, [vec![vec!["a".to_owned(), "b".to_owned()]], vec![vec!["a".to_owned()], vec!["b".to_owned()]]]);
}

/// A unit that raced runs alone the next time. Were it only kept apart from those with which it raced, four units, of which two
/// run at once, would meet another one in each run, and many units would take as many runs.
#[test]
fn units_of_which_only_some_run_at_once_rest_too() {
    let _limit = Limit::new(120);
    for count in 2..=6 {
        for jobs in 2..=4 {
            let scratch = Scratch::new();
            let names: Vec<String> = (0..count).map(|number| format!("u{number}")).collect();
            let does = |name: &str| run(&scratch, name, BOTH, 0);
            let units = names.iter().map(|name| unit(name)).collect();
            let mut plugin = Closures::new(units, |_, asked| yes(asked), does);
            plugin.takes = jobs;
            let runs = until_rest(&mut plugin, &scratch, jobs);
            assert_eq!(runs.len(), 2, "{count} units, {jobs} at once: {runs:?}");
        }
    }
}

/// Made-up projects: which places each unit changes and looks at, who asks for it, whom it needs, how many may run beside it.
/// Each comes to rest, and none hangs.
#[test]
fn no_project_hangs_because_a_unit_waits_for_the_one_with_which_it_raced() {
    let _limit = Limit::new(240);
    const PLACES: [&[&str]; 5] = [&[], &["r/x"], &["r/y"], &["r/x", "r/y"], &["r/z"]];
    for seed in 0..300_u64 {
        let mut state = seed.wrapping_mul(0x9e37_79b9_7f4a_7c15) | 1;
        let mut next = |below: usize| {
            state ^= state << 13;
            state ^= state >> 7;
            state ^= state << 17;
            usize::try_from(state >> 33).unwrap() % below
        };
        let count = 2 + next(5);
        let jobs = 1 + next(4);
        let mut says = BTreeMap::new();
        let mut units = Vec::new();
        for number in 0..count {
            let name = format!("u{number}");
            let changed = PLACES[next(5)];
            let seen = if next(3) == 0 { &[] } else { changed };
            says.insert(name.clone(), Says { changed, seen, ..Says::default() });
            let need = (number > 0 && next(4) == 0).then(|| format!("u{}", next(number)));
            let needs = needs(&name, &need.iter().map(String::as_str).collect::<Vec<_>>());
            let asker = (next(3) == 0).then(|| format!("m{}", next(2)));
            let beside = (next(4) == 0).then(|| 1 + next(3));
            units.push(Unit { asker, beside, ..needs });
        }
        let scratch = Scratch::new();
        let does = |name: &str| run(&scratch, name, says[name], 0);
        let mut plugin = Closures::new(units, |_, asked| yes(asked), does);
        plugin.takes = jobs;
        plugin.slowest = (next(2) == 0).then(|| format!("u{}", next(count)));
        until_rest(&mut plugin, &scratch, jobs);
    }
}
