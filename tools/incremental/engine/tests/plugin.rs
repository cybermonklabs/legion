//! The messages, the order of the runs, and the files in the store.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive, rerun, status};
use incremental::engine::Engine;
use incremental::message::{
    Answer, Asked, Asker, Before, Complete, Ended, Full, Given, Kept, Observer, Question, Unit, Verdict, Why,
};
use incremental::plugin::{Event, Plugin, Program};
use incremental::store::{InUse, Keeps, LOOKED_AT, Maker, Since, Store, Used, Withdrawal};
use incremental::world::{Moment, NO_DIRECTORY, World};
use serde_json::{Value, json};
use std::cell::Cell;
use std::collections::BTreeMap;
use std::ffi::OsString;
use std::fs;
use std::io::{BufReader, Write};
use std::os::unix::net::UnixStream;
use std::sync::mpsc::{Receiver, Sender, channel};
use std::sync::{Arc, Mutex};
use std::time::Duration;

/// The plug-in of `tests/programs/plugin.rs`, which behaves like this and can have so many requests open.
fn program(behaves: &str, takes: usize) -> Vec<OsString> {
    let greeting = json!({"speaks": 3, "name": "program", "version": "1", "takes": takes, "numbers": takes == 3});
    vec![env!("CARGO_BIN_EXE_test-plugin").into(), behaves.into(), greeting.to_string().into()]
}

fn run(scratch: &Scratch, command: Vec<OsString>, jobs: usize) -> incremental::Result<Vec<(String, End)>> {
    let mut plugin = Program::start(command, scratch.path(""))?;
    let mut engine = Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), Maker::default())?;
    let ends = drive(&mut engine, &[], jobs)?;
    drop(engine);
    plugin.end()?;
    Ok(ends.into_iter().collect())
}

#[test]
fn the_toy_runs_what_changed_and_stops_at_an_equal_output() {
    let scratch = Scratch::new();
    let toy = || run(&scratch, vec![env!("CARGO_BIN_EXE_toy-plugin").into()], 4).unwrap();
    let text = || own("line", "1");
    scratch.write("lines.txt", "one\ntwo\n");
    assert!(toy().iter().all(|(_, end)| *end == End::Ran(Why::NoRecord, None)));
    assert!(toy().iter().all(|(_, end)| *end == KEPT));
    scratch.write("lines.txt", "ONE\ntwo\n");
    let ends = toy();
    assert_eq!(ends[0], ("count".to_owned(), KEPT), "upper.txt came out equal");
    assert!(ran_for(&ends[1].1, &text()) && ran_for(&ends[2].1, &file("lines.txt")), "{ends:?}");
    scratch.write("lines.txt", "ONE\ntwo\nthree\n");
    let ends = toy();
    assert!(ran_for(&ends[0].1, &Question::Output("upper".to_owned(), "text".to_owned())), "{ends:?}");
    assert_eq!(ends[1], ("first".to_owned(), KEPT));
    scratch.write("lines.txt", "");
    assert!(matches!(&toy()[1].1, End::Failed(_, word) if word == "lines.txt has no line"));
}

/// The unit of the toy that uses one name of a file, through the messages.
#[test]
fn the_toy_runs_a_unit_again_when_the_name_that_it_used_changed() {
    let scratch = Scratch::new();
    let greet = || {
        let ends = run(&scratch, vec![env!("CARGO_BIN_EXE_toy-plugin").into()], 4).unwrap();
        ends.into_iter().find(|(unit, _)| unit == "greet").unwrap().1
    };
    let ran = |end: &End| {
        let is_names = |question: &Question| *question == file("names.txt");
        matches!(end, End::Ran(Why::Used { question, key: Some(_), .. }, _) if is_names(question))
    };
    scratch.write("lines.txt", "one\n");
    scratch.write("names.txt", "who=world\nwhere=here\n");
    assert_eq!(greet(), End::Ran(Why::NoRecord, None));
    assert_eq!(greet(), KEPT);
    scratch.write("names.txt", "where=there\nwhen=now\nwho=world\n");
    assert_eq!(greet(), KEPT);
    scratch.write("names.txt", "where=there\nwho=moon\n");
    assert!(ran(&greet()));
    scratch.write("names.txt", "where=there\n");
    assert!(ran(&greet()));
    scratch.write("names.txt", "where=there\nwho=\n");
    assert!(ran(&greet()));
}

/// The edit goes before the forced run, so that no older record holds after it.
#[test]
fn run_force_runs_each_unit_and_the_next_run_keeps_what_it_made() {
    let scratch = Scratch::new();
    let engine = |args: &[&str]| {
        let mut command = engine_program();
        command.args(args).arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        command.args(["--", env!("CARGO_BIN_EXE_toy-plugin")]);
        command.output().unwrap()
    };
    let text = |bytes: &[u8]| String::from_utf8_lossy(bytes).into_owned();
    let is_each = |done: &std::process::Output, how: &str| {
        let said = text(&done.stdout);
        done.status.success() && said.lines().count() == 3 && said.lines().all(|line| line.starts_with(how))
    };
    scratch.write("lines.txt", "one\n");
    assert!(engine(&["run"]).status.success());
    scratch.write("lines.txt", "two\n");
    for says in ["lines.txt", "it was asked to run"] {
        let status = engine(&["status", "--force"]);
        assert!(text(&status.stdout).contains(says), "{}{}", text(&status.stdout), text(&status.stderr));
        let done = engine(&["run", "--force"]);
        assert!(is_each(&done, "ran "), "{}{}", text(&done.stdout), text(&done.stderr));
    }
    let next = engine(&["run"]);
    assert!(is_each(&next, "kept "), "{}{}", text(&next.stdout), text(&next.stderr));
}

#[test]
fn several_requests_are_open_at_once_and_a_unit_that_ends_frees_what_needs_it() {
    let scratch = Scratch::new();
    let ends = run(&scratch, program("side by side", 3), 3).unwrap();
    assert!(ends.iter().all(|(_, end)| *end == End::Ran(Why::NoRecord, None)), "{ends:?}");
    let store = scratch.store();
    let notes: Vec<(Question, Answer)> = store.records("d")[0]
        .notes
        .iter()
        .flat_map(|list| list.iter())
        .map(|note| (store.facts.question(*note).clone(), store.facts.notes.get(*note).answer.clone()))
        .collect();
    assert_eq!(notes[2..], [(file("x"), Answer::Absent), (own("k", "v"), Answer::Found("one".to_owned()))]);
}

#[test]
fn a_plug_in_hears_when_it_has_all_units_that_can_run_now() {
    for (takes, rounds) in [(8, "a b c d e\nlast\n"), (1, "a\nb\nc\nd\ne\nlast\n")] {
        let scratch = Scratch::new();
        let greeting = json!({"speaks": 3, "name": "program", "version": "1", "takes": takes, "all_out": true});
        let command = vec![env!("CARGO_BIN_EXE_test-plugin").into(), "all out".into(), greeting.to_string().into()];
        let ends = run(&scratch, command, 8).unwrap();
        assert!(ends.iter().all(|(_, end)| *end == End::Ran(Why::NoRecord, None)), "{ends:?}");
        assert_eq!(fs::read_to_string(scratch.path("rounds")).unwrap(), rounds, "{takes} requests at a time");
    }
}

#[test]
fn a_unit_that_takes_too_long_fails_and_the_others_go_on() {
    let scratch = Scratch::new();
    let ends = run(&scratch, program("slow", 3), 3).unwrap();
    assert!(ends[0].1.is_good() && ends[1].1.is_good(), "{ends:?}");
    assert!(matches!(&ends[2].1, End::Failed(_, word) if word.contains("300 ms")), "{ends:?}");
}

#[test]
fn a_plugin_that_breaks_the_messages_ends_the_engine_with_its_name() {
    let one = |reply: &str| run(&Scratch::new(), program(reply, 1), 1).unwrap_err().to_string();
    for (reply, words) in [
        (r#"{"answers": []}"#, "0 answers to 1 questions"),
        (r#"{"answers": [{"value": [{"unit": "a"}, {"unit": "a"}]}]}"#, "listed twice"),
        (r#"{"answers": [{"value": [{"unit": "a", "need": ["b"]}]}]}"#, "need"),
        (r#"{"answers": [{"value": [{"unit": "a", "needs": ["b"]}]}]}"#, "no unit b"),
        (r#"{"answers": [{"by_asker": true}]}"#, "has no value"),
        (r#"{"answers": [{"first": [{"units": null}]}]}"#, "first needs"),
        (r#"{"answers": [true]}"#, "no reply"),
        (r#"{"answers": [{"answer": "a", "rest_on": []}]}"#, "no reply"),
        (r#"{"answers": [{"complete": true}]}"#, "no answer and no value"),
        (
            r#"{"ran": {"unit": "a", "ended": "done", "parts": [{"files": [], "asked": [], "start": "yes"}]}}"#,
            "a boolean",
        ),
        (
            r#"{"ran": {"unit": "a", "ended": "done", "parts": [{"files": [], "asked": [], "starts": true}]}}"#,
            "`starts`",
        ),
        (r#"{"failed": "a reason"}"#, "a reason"),
        (r#"{"done": 7}"#, "no request"),
    ] {
        let error = one(reply);
        assert!(error.contains(words), "{reply}: {error}");
    }
    let mut old = program("ends", 1);
    old[2] = r#"{"speaks": 1, "name": "old", "version": "1"}"#.into();
    let error = run(&Scratch::new(), old, 1).unwrap_err();
    assert!(error.to_string().contains("speaks version 1"), "{error}");
    let error = one("ends");
    assert!(error.contains("program: it ended before"), "{error}");
}

#[test]
fn a_value_comes_back_while_its_layer_holds() {
    let scratch = Scratch::new();
    for name in ["a", "b"] {
        scratch.write(&format!("{name}/one"), "1");
    }
    let asked = Cell::new(0);
    let answer = |_: Option<&str>, question: &Question| {
        let Question::Own(kind, of) = question else { return yes(question) };
        match kind.as_str() {
            "package" => {
                asked.set(asked.get() + 1);
                let path = format!("{of}/one");
                let (value, file) =
                    if of == "a" { (Some(json!({"sum": of})), None) } else { (None, Some(path.clone().into())) };
                Given::Full(Full { value, file, rests_on: vec![file_of(&path)], complete: Complete::Yes, ..full() })
            }
            _ => Given::First { first: vec![own("package", "a"), own("package", "b")] },
        }
    };
    fn file_of(path: &str) -> Question {
        Question::File(path.to_owned())
    }
    let mut plugin = Closures::new(vec![unit("u")], answer, |name| done(name, vec![got(own("sum", "all"), "2")]));
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let error = engine.hold(&[unit("u")]).unwrap_err();
    assert!(error.to_string().contains("first needs"), "it asks again though it has the values: {error}");
    drop(engine);
    let handed = plugin.handed.take();
    assert_eq!(handed.len(), 2);
    assert_eq!(handed[0].value.as_deref(), Some(&json!({"sum": "a"})));
    assert_eq!(fs::read_to_string(handed[1].file.as_ref().unwrap()).unwrap(), "1");
    drop(plugin);
    assert_eq!(asked.get(), 2);
}

/// A plug-in with one asker, which sees `view` of `all`. `says` is whether it says that only the ends of units change them.
fn sees<'a>(all: &'a Cell<&'a str>, view: &'a Cell<&'a str>, says: bool) -> Closures<'a> {
    let made = move |text: &str, by_asker| {
        let answer = Some(Answer::Found(text.to_owned()));
        let full = Full { answer, by_asker, ..full() };
        let rests_on = vec![Question::Made(())];
        Given::Full(if says { Full { rests_on, complete: Complete::Yes, ..full } } else { full })
    };
    let answer = move |asker: Option<&str>, question: &Question| match (question, asker) {
        (Question::Own(kind, _), _) if kind == "view" => steady(view.get()),
        (Question::Own(..), None) => made(all.get(), true),
        (Question::Own(..), Some(_)) => made(view.get(), false),
        _ => yes(question),
    };
    let run = |name: &str| done(name, vec![got(own("who gives", "C"), view.get())]);
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }];
    Closures::new(units, answer, run)
}

fn asked_for_an_asker(plugin: &Closures) -> usize {
    plugin.asked.borrow().iter().filter(|(asker, _)| asker.is_some()).count()
}

#[test]
fn a_standpoint_spares_the_questions_of_an_asker() {
    let scratch = Scratch::new();
    let (all, view) = (Cell::new("x y"), Cell::new("x"));
    let mut plugin = sees(&all, &view, true);
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(asked_for_an_asker(&plugin), 0, "the standpoint and the answer for all are the same");
    all.set("x y z");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(asked_for_an_asker(&plugin), 1, "the answer for all changed, and the one for the asker did not");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(asked_for_an_asker(&plugin), 1, "the record has today's answer for all since it was kept");
    let count = || names(&scratch.store_dir().join("records")).len();
    assert_eq!((count(), scratch.store().records("u").len()), (2, 1));
    view.set("x z");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &own("who gives", "C")));
    assert_eq!(asked_for_an_asker(&plugin), 2);
}

#[test]
fn an_answer_for_all_that_does_not_say_what_changes_it_spares_nothing() {
    let scratch = Scratch::new();
    let (all, view) = (Cell::new("x y"), Cell::new("x"));
    let mut plugin = sees(&all, &view, false);
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(asked_for_an_asker(&plugin), 2, "once for each time that it is kept");
}

#[test]
fn a_record_that_was_stated_anew_goes_with_the_record_of_its_run() {
    let scratch = Scratch::new();
    let (all, view) = (Cell::new("1"), Cell::new("x"));
    let mut plugin = sees(&all, &view, true);
    scratch.drive(&mut plugin);
    let first = scratch.store().records("u")[0].id.clone();
    all.set("2");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    let again = scratch.store().records("u")[0].clone();
    assert_eq!((again.first(), again.id == first, again.took_ms), (first.as_str(), false, 1));
    scratch.store().withdraw(&Withdrawal::Record { id: first, why: "a doubt".to_owned() }).unwrap();
    assert!(ran_without(&scratch.drive(&mut plugin)["u"], "withdrawn", "a doubt"));
}

#[test]
fn a_reason_has_the_text_of_what_this_process_was_told() {
    let scratch = Scratch::new();
    let now = Cell::new("1");
    let said = |text: &str| (Some(Answer::Found(format!("digest of {text}"))), Some(format!("{text} lines")));
    let answer = |_: Option<&str>, question: &Question| match question {
        Question::Own(..) => {
            let (answer, text) = said(now.get());
            Given::Full(Full { answer, text, ..full() })
        }
        _ => yes(question),
    };
    let run = |name: &str| {
        let (answer, text) = said(now.get());
        done(name, vec![Asked::Said(own("size", "f"), answer.unwrap(), text.unwrap())])
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    now.set("2");
    let ends = scratch.drive(&mut plugin);
    let End::Ran(Why::Changed { then_text, now_text, .. }, _) = &ends["u"] else { panic!("{ends:?}") };
    assert_eq!((then_text.as_deref(), now_text.as_deref()), (None, Some("2 lines")));
}

#[test]
fn a_unit_gets_the_outputs_of_its_newest_result() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| {
        scratch.write("out", &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    scratch.write("in", "2");
    fs::remove_file(scratch.path("out")).unwrap();
    scratch.drive(&mut plugin);
    let started = plugin.started.take();
    assert!(started[0][0].outputs.is_empty());
    let Before::Path(path) = &started[1][0].outputs["text"] else { panic!("no path") };
    assert_eq!(fs::read_to_string(path).unwrap(), "made of 1");
}

#[test]
fn a_unit_that_another_one_stopped_is_asked_for_again() {
    let scratch = Scratch::new();
    let crashed = Cell::new(false);
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        if name == "crashes" {
            ran.ended = Ended::Failed;
            crashed.set(true);
        } else if !crashed.get() || name == "never" {
            ran.ended = Ended::NotRun;
        }
        ran
    };
    let units = vec![asker("a", "P"), asker("crashes", "P"), asker("never", "P")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    assert!(ends["a"].is_good());
    assert!(matches!(ends["crashes"], End::Failed(..)));
    assert!(matches!(&ends["never"], End::CannotRun(why) if why.contains("ran nothing")), "{ends:?}");
}

#[test]
fn units_run_beside_no_more_than_they_say() {
    let scratch = Scratch::new();
    run(&scratch, program("beside", 8), 8).unwrap();
    let store = scratch.store();
    let most = |unit: &str| store.records(unit)[0].outputs["most"].clone();
    assert_eq!(most("alone"), incremental::message::Kept::Text("1".to_owned()));
    assert!(["a", "b", "c"].iter().any(|unit| most(unit) != incremental::message::Kept::Text("1".to_owned())));
}

/// What a host says and hears, without a plug-in.
#[test]
fn a_host_that_holds_the_order_itself() {
    let scratch = Scratch::new();
    let host = |lines: &[Value]| {
        let mut engine = Engine::new(World::new(scratch.path("")), scratch.store(), None, Maker::default()).unwrap();
        let said: String = lines.iter().map(|line| format!("{line}\n")).collect();
        let mut heard = Vec::new();
        incremental::host::serve(&mut engine, std::io::Cursor::new(said.into_bytes()), &mut heard).unwrap();
        String::from_utf8(heard)
            .unwrap()
            .lines()
            .map(|line| serde_json::from_str(line).unwrap())
            .collect::<Vec<Value>>()
    };
    let found = |text: &str| json!({"found": {"asker": null, "facts": [[{"may_keep": "u"}, "yes"], [0, text]]}});
    let names = json!({"names": [{"own": ["k", "v"]}]});
    let hold = json!({"hold": {"units": [{"unit": "u"}]}});
    scratch.write("out", "made");
    // A host that says that a unit ended waits until the clock moved after the unit's writes.
    std::thread::sleep(2 * TICK);
    let ran = json!({"ran": {"unit": "u", "ended": "done", "outputs": {"o": {"path": "out"}}, "shared": ["s"], "complete": true, "observed_by": "plug-in"}});
    let shared = json!({"shared": {"name": "s", "asked": [[0, "1"]]}});
    let first = host(&[names.clone(), found("1"), hold.clone(), ran, shared, json!("done")]);
    assert_eq!(
        first,
        [json!({"verdict": {"unit": "u", "verdict": {"run": "no_record"}}}), json!("done"), json!("done")]
    );
    scratch.write("out", "edited");
    let give = json!({"give": {"units": ["u"]}});
    let again = host(&[names.clone(), found("1"), hold.clone(), give]);
    assert!(again[0]["verdict"]["verdict"]["restore"].is_object(), "{again:?}");
    assert!(again[2]["verdict"]["verdict"]["keep"].is_object(), "{again:?}");
    assert_eq!(scratch.read("out"), "made");
    let changed = host(&[names.clone(), found("2"), hold.clone()]);
    assert_eq!(changed[0]["verdict"]["verdict"]["run"]["changed"]["question"], json!({"own": ["k", "v"]}));
    let unsaid = host(&[names, hold]);
    assert_eq!(unsaid[0]["verdict"]["verdict"]["run"]["changed"]["question"], json!({"may_keep": "u"}));
}

/// The longest tick of a kernel's clock.
const TICK: Duration = Duration::from_millis(10);

/// What the engine tells a host. It waits in its first flush until `open` says so, and tells `waits` that it waits there.
struct Gate {
    heard: Arc<Mutex<Vec<u8>>>,
    waits: Option<Sender<()>>,
    open: Receiver<()>,
}

impl Write for Gate {
    fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
        self.heard.lock().unwrap().extend_from_slice(bytes);
        Ok(bytes.len())
    }

    fn flush(&mut self) -> std::io::Result<()> {
        if let Some(waits) = self.waits.take() {
            waits.send(()).unwrap();
            self.open.recv().unwrap();
        }
        Ok(())
    }
}

/// A host says that `u` ran while the engine is still busy with its answer to `hold`. Before the engine takes that line,
/// somebody edits the output. The control edits it after the engine took the line, which puts it back the next time.
#[test]
fn an_output_that_changed_after_the_host_said_that_its_unit_ended_and_before_the_engine_took_the_line() {
    for (what, early) in [("edited before the engine takes the line", true), ("control: edited after it", false)] {
        let scratch = Scratch::new();
        let found = json!({"found": {"asker": null, "facts": [[{"may_keep": "u"}, "yes"], [0, "1"]]}});
        let (names, hold) = (json!({"names": [{"own": ["k", "v"]}]}), json!({"hold": {"units": [{"unit": "u"}]}}));
        let ran = json!({"ran": {"unit": "u", "ended": "done", "outputs": {"o": {"path": "out"}}, "shared": ["s"], "complete": true, "observed_by": "plug-in"}});
        let shared = json!({"shared": {"name": "s", "asked": [[0, "1"]]}});
        let (root, store) = (scratch.path(""), scratch.store_dir());
        let (mut host, from) = UnixStream::pair().unwrap();
        let ((waits, waiting), (open, gate)) = (channel(), channel());
        let heard = Arc::new(Mutex::new(Vec::new()));
        let to = Gate { heard: Arc::clone(&heard), waits: Some(waits), open: gate };
        let engine = std::thread::spawn(move || {
            let mut engine =
                Engine::new(World::new(root), Store::open(&store).unwrap(), None, Maker::default()).unwrap();
            incremental::host::serve(&mut engine, BufReader::new(from), to).map_err(|error| error.to_string())
        });
        for line in [&names, &found, &hold] {
            writeln!(host, "{line}").unwrap();
        }
        waiting.recv().unwrap();
        // The engine said to run `u`, and waits for the host to hear it. The unit runs, and the host waits for the clock.
        scratch.write("out", "made");
        std::thread::sleep(2 * TICK);
        for line in [&ran, &shared, &json!("done")] {
            writeln!(host, "{line}").unwrap();
        }
        // Long enough for a thread that reads the lines to have this one.
        std::thread::sleep(20 * TICK);
        if early {
            scratch.write("out", "edited");
        }
        open.send(()).unwrap();
        host.shutdown(std::net::Shutdown::Write).unwrap();
        engine.join().unwrap().unwrap();
        if !early {
            scratch.write("out", "edited");
        }
        let said = String::from_utf8(heard.lock().unwrap().clone()).unwrap();
        assert!(said.contains(r#"{"run":"no_record"}"#), "{what}: {said}");
        let mut engine = scratch.engine_of_host();
        let lines: String = [names, found, hold].iter().map(|line| format!("{line}\n")).collect();
        let mut again = Vec::new();
        incremental::host::serve(&mut engine, std::io::Cursor::new(lines.into_bytes()), &mut again).unwrap();
        let again: Value = serde_json::from_str(String::from_utf8(again).unwrap().lines().next().unwrap()).unwrap();
        let verdict = &again["verdict"]["verdict"];
        if early {
            assert!(verdict["run"].is_object() || verdict["run"].is_string(), "{what}: {again}");
        } else {
            assert!(verdict["restore"].is_object(), "{what}: {again}");
        }
    }
}

/// A plug-in that says that a unit ended right after it wrote its output leaves records that say so, and the check lists their
/// units. One that waits for the clock leaves none.
#[test]
fn a_check_finds_a_plug_in_that_does_not_wait_for_the_clock() {
    // How many of eight units the check finds.
    let found = |how: &str| {
        let scratch = Scratch::new();
        let units: Vec<String> = (0..8).map(|n| format!("u{n}={how}:in{n}")).collect();
        for n in 0..8 {
            scratch.write(&format!("in{n}"), "text");
        }
        let engine = |command: &str| {
            let mut engine = engine_program();
            engine.args([command, "--store"]).arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
            engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(&units).output().unwrap()
        };
        assert!(engine("run").status.success());
        let checked = engine("check");
        let said = String::from_utf8_lossy(&checked.stdout).into_owned();
        let found = said.lines().filter(|line| line.contains(r#""unwaited""#)).count();
        let told = String::from_utf8_lossy(&checked.stderr).into_owned();
        assert_eq!(checked.status.code(), Some(i32::from(found > 0)), "{how}: {said} {told}");
        assert!(told.contains("8 units have a record"), "{how}: {told}");
        found
    };
    (0..10).for_each(|_| assert_eq!(found("copy"), 0));
    // A tick of the clock can come between a write and its line, and then nobody can tell. So this goes on until a line came
    // in the tick of the write.
    assert!((0..100).any(|_| found("hasty") > 0), "no line came in the tick of the write, in 100 runs of 8 units");
}

#[test]
fn a_flipped_bit_or_a_missing_end_refuses_the_whole_file() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let question = own("text", "in");
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == question { layer("1", &[file("in")]) } else { yes(asked) }
    };
    let run = |name: &str| done(name, vec![got(question.clone(), "1")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    let records = scratch.store_dir().join("records");
    std::thread::sleep(Duration::from_millis(60));
    scratch.drive(&mut plugin);
    let dir = scratch.store_dir();
    let layers = dir.join("layers");
    let paths = [records.join(&names(&records)[0]), layers.join(&names(&layers)[0]), dir.join("stamps")];
    for (kind, path) in paths.iter().enumerate() {
        let whole = fs::read(path).unwrap();
        let flips = (0..whole.len() * 8).map(|bit| {
            let mut bytes = whole.clone();
            bytes[bit / 8] ^= 1 << (bit % 8);
            bytes
        });
        let cuts = (0..whole.len()).map(|size| whole[..size].to_vec());
        let more = std::iter::once([&whole[..], b"\0"].concat());
        let mut count = 0;
        for bytes in flips.chain(cuts).chain(more) {
            fs::write(path, bytes).unwrap();
            let mut store = scratch.store();
            let maker = Maker { plugin: "closures".to_owned(), version: "1".to_owned(), ..Maker::default() };
            let layers = store.layers(&maker, |_| 0).unwrap();
            let there = [!store.records("u").is_empty(), !layers.is_empty(), !store.stamps().unwrap().files.is_empty()];
            assert_eq!(store.refused.len(), 1);
            assert_eq!(there, [0, 1, 2].map(|other| other != kind));
            count += 1;
        }
        assert_eq!(count, whole.len() * 9 + 1);
        fs::write(path, &whole).unwrap();
        assert!(scratch.store().refused.is_empty());
    }
}

#[test]
fn the_engine_names_no_language_and_no_tool() {
    let sources = concat!(env!("CARGO_MANIFEST_DIR"), "/src");
    let mut count = 0;
    for name in names(sources.as_ref()) {
        let text = fs::read_to_string(format!("{sources}/{name}")).unwrap();
        count += text.lines().count();
        for (number, line) in text.lines().enumerate() {
            for word in line.split(|c: char| !c.is_alphanumeric()) {
                let lower = word.to_lowercase();
                let named = ["golang", "python", "pivot", "lake", "bazel", "olean", "pytest", "typescript", "bun"];
                let named =
                    named.iter().any(|name| lower.contains(name)) || ["Go", "GO", "Lean", "LEAN"].contains(&word);
                assert!(!named, "{name}:{}: {line}", number + 1);
            }
        }
    }
    assert!(count > 1000, "read only {count} lines");
}

#[test]
fn a_verdict_reads_as_its_message() {
    let why = Why::Changed {
        question: own("k", "v"),
        then: Answer::Absent,
        now: Answer::Unknown,
        then_text: None,
        now_text: None,
    };
    let changed = json!({"run": {"changed": {"question": {"own": ["k", "v"]}, "then": false, "now": null}}});
    assert_eq!(serde_json::to_value(Verdict::Run(why)).unwrap(), changed);
    let mut plugin = Closures::new(Vec::new(), |_, asked| yes(asked), |name| done(name, Vec::new()));
    assert_eq!(plugin.takes(), 1);
    assert_eq!(plugin.answer(None, Vec::new(), Vec::new()).unwrap(), []);
}

#[test]
fn the_oldest_record_is_found_by_the_known_answers_where_they_are_all() {
    let scratch = Scratch::new();
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) => value(json!({"asks": [{"file": "in"}], "complete": unit == "known"})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("known"), unit("seen")], answer, |name| done(name, Vec::new()));
    for text in 0..20 {
        scratch.write("in", &text.to_string());
        assert!(scratch.drive(&mut plugin).values().all(|end| matches!(end, End::Ran(..))));
    }
    scratch.write("in", "0");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["known"], KEPT);
    assert_eq!(ends["seen"], KEPT, "the known questions find it, also where they are not all");
}

#[test]
fn an_answer_that_depends_on_who_asks_is_not_known_to_a_unit_that_names_no_asker() {
    let scratch = Scratch::new();
    let question = own("who gives", "C");
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked != question {
            return yes(asked);
        }
        Given::Full(Full { answer: Some(Answer::Found("x".to_owned())), by_asker: true, ..full() })
    };
    let run = |name: &str| done(name, vec![got(question.clone(), "x")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &question), "{ends:?}");
}

#[test]
fn a_file_is_read_again_only_when_its_stamp_changed() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    std::thread::sleep(Duration::from_millis(60));
    let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let mut stamps = scratch.store().stamps().unwrap();
    let known = stamps.files.get_mut(&scratch.path("in")).expect("the file is among the stamps");
    known.content = Some("planted".to_owned());
    scratch.store().keep_stamps(&stamps).unwrap();
    let ends = scratch.drive(&mut plugin);
    let planted = Answer::Found("planted".to_owned());
    assert!(matches!(&ends["u"], End::Ran(Why::Changed { now, .. }, _) if *now == planted), "it was read: {ends:?}");
    scratch.write("in", "1");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "the older record holds");
}

/// An earlier engine asked less before it kept a digest for a stamp, so its digests can be wrong. It wrote them under an earlier number.
#[test]
fn the_digests_that_an_earlier_engine_kept_for_stamps_do_not_count() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    std::thread::sleep(Duration::from_millis(60));
    let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let mut stamps = scratch.store().stamps().unwrap();
    stamps.files.get_mut(&scratch.path("in")).expect("the file is among the stamps").content =
        Some(incremental::world::digest(b"2"));
    scratch.store().keep_stamps(&stamps).unwrap();
    let path = scratch.store_dir().join("stamps");
    let kept = fs::read(&path).unwrap();
    let end = kept.iter().position(|byte| *byte == b'\n').unwrap();
    let (first, rest) = (std::str::from_utf8(&kept[..end]).unwrap(), &kept[end..]);
    let (_, content) = first.rsplit_once(' ').unwrap();
    for earlier in ["1", "2"] {
        fs::write(&path, [format!("incremental stamps {earlier} {content}").as_bytes(), rest].concat()).unwrap();
        assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "the file holds what the unit read, and it is read again");
    }
    fs::write(&path, &kept).unwrap();
    assert!(
        matches!(scratch.drive(&mut plugin)["u"], End::Ran(Why::Changed { .. }, _)),
        "the same with the number of now"
    );
}

/// Settles all units with a new engine whose store keeps its stamps in this file of the host's ([`Store::keep_stamps_in`]).
fn drive_with_stamps_in(scratch: &Scratch, plugin: &mut Closures, stamps: &std::path::Path) -> BTreeMap<String, End> {
    plugin.root = Some(scratch.path(""));
    let mut store = scratch.store();
    store.keep_stamps_in(stamps.to_path_buf());
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(plugin), Maker::default()).unwrap();
    drive(&mut engine, &[], 4).unwrap()
}

/// The store of `scratch`, keeping its stamps in this file of the host's.
fn store_with_stamps_in(scratch: &Scratch, stamps: &std::path::Path) -> Store {
    let mut store = scratch.store();
    store.keep_stamps_in(stamps.to_path_buf());
    store
}

/// A project whose unit `u` reads the file `in`, its plug-in, and the file of the host's for its stamps, in a directory
/// beside the project and the store, as a host's state directory is.
fn reads_in<'a>(scratch: &'a Scratch) -> (Closures<'a>, std::path::PathBuf) {
    let state = scratch.store_dir().with_file_name("state");
    fs::create_dir_all(&state).unwrap();
    scratch.write("in", "1");
    // So the file's stamp is old enough to be kept
    std::thread::sleep(Duration::from_millis(60));
    let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
    (Closures::new(vec![unit("u")], |_, asked| yes(asked), run), state.join("stamps"))
}

#[test]
fn the_stamps_go_to_the_file_that_the_host_names_and_are_read_from_there() {
    let scratch = Scratch::new();
    let (mut plugin, host) = reads_in(&scratch);
    assert_eq!(drive_with_stamps_in(&scratch, &mut plugin, &host)["u"], End::Ran(Why::NoRecord, None));
    assert_eq!(drive_with_stamps_in(&scratch, &mut plugin, &host)["u"], KEPT);
    assert!(!scratch.store_dir().join("stamps").exists(), "the store holds no stamps");
    let beside: Vec<_> =
        fs::read_dir(host.parent().unwrap()).unwrap().map(|entry| entry.unwrap().file_name()).collect();
    assert_eq!(beside, [OsString::from("stamps")], "nothing is left beside the file");
    // A stamp that the host's file holds is believed while the file's own stamp holds: it is read from there.
    let mut stamps = store_with_stamps_in(&scratch, &host).stamps().unwrap();
    let known = stamps.files.get_mut(&scratch.path("in")).expect("the file is among the stamps");
    known.content = Some("planted".to_owned());
    store_with_stamps_in(&scratch, &host).keep_stamps(&stamps).unwrap();
    let ends = drive_with_stamps_in(&scratch, &mut plugin, &host);
    let planted = Answer::Found("planted".to_owned());
    assert!(matches!(&ends["u"], End::Ran(Why::Changed { now, .. }, _) if *now == planted), "it was read: {ends:?}");
    // The store's own stamps are not read where the host names a file.
    scratch.write("in", "1");
    std::thread::sleep(Duration::from_millis(60));
    drive_with_stamps_in(&scratch, &mut plugin, &host);
    let mut planted_in_store = scratch.store().stamps().unwrap();
    planted_in_store.files = store_with_stamps_in(&scratch, &host).stamps().unwrap().files;
    for known in planted_in_store.files.values_mut() {
        known.content = Some("planted".to_owned());
    }
    scratch.store().keep_stamps(&planted_in_store).unwrap();
    assert_eq!(drive_with_stamps_in(&scratch, &mut plugin, &host)["u"], KEPT, "the store's stamps are not read");
}

#[test]
fn a_file_of_stamps_that_is_gone_damaged_or_of_another_checkout_is_as_none() {
    let other = Scratch::new();
    let (mut plugin, foreign) = reads_in(&other);
    runs_then_keeps(&other, &mut plugin);
    drive_with_stamps_in(&other, &mut plugin, &foreign);
    assert!(foreign.exists());
    for case in ["gone", "damaged", "foreign"] {
        let scratch = Scratch::new();
        let (mut plugin, host) = reads_in(&scratch);
        assert_eq!(drive_with_stamps_in(&scratch, &mut plugin, &host)["u"], End::Ran(Why::NoRecord, None), "{case}");
        match case {
            "gone" => fs::remove_file(&host).unwrap(),
            "damaged" => fs::write(&host, b"no stamps").unwrap(),
            // Another checkout's file of stamps, its stamp of `in` even under this checkout's path, with a content that
            // would make `u` run where it were believed: another file never has the whole stamp of this one.
            _ => {
                let mut stamps = store_with_stamps_in(&other, &foreign).stamps().unwrap();
                let mut known = stamps.files.remove(&other.path("in")).expect("the other's file is among its stamps");
                known.content = Some("planted".to_owned());
                stamps.files.insert(scratch.path("in"), known);
                store_with_stamps_in(&scratch, &host).keep_stamps(&stamps).unwrap();
            }
        }
        assert_eq!(drive_with_stamps_in(&scratch, &mut plugin, &host)["u"], KEPT, "{case}: no error, and kept");
        let stamps = store_with_stamps_in(&scratch, &host).stamps().unwrap();
        let read = stamps.files.get(&scratch.path("in")).and_then(|known| known.content.clone());
        assert_eq!(read, Some(incremental::world::digest(b"1")), "{case}: the file was read again and stamped");
    }
}

#[test]
fn a_file_of_stamps_that_can_not_be_written_is_no_error() {
    let scratch = Scratch::new();
    let (mut plugin, _) = reads_in(&scratch);
    let host = scratch.store_dir().with_file_name("no such directory").join("stamps");
    assert_eq!(drive_with_stamps_in(&scratch, &mut plugin, &host)["u"], End::Ran(Why::NoRecord, None));
    assert_eq!(drive_with_stamps_in(&scratch, &mut plugin, &host)["u"], KEPT);
    assert!(!host.exists());
    assert!(!scratch.store_dir().join("stamps").exists(), "nor do they go into the store");
}

#[test]
fn collecting_removes_what_nothing_names_and_no_more() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/text", &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    for text in 0..18 {
        scratch.write("in", &text.to_string());
        scratch.drive(&mut plugin);
    }
    let count = |part: &str| names(&scratch.store_dir().join(part)).len();
    let month = Duration::from_secs(30 * 24 * 60 * 60);
    assert_eq!((count("records"), count("objects")), (18, 36));
    scratch.store().collect(month, LOOKED_AT).unwrap();
    assert_eq!((count("records"), count("objects")), (16, 36), "a new object stays for a day");
    for object in fs::read_dir(scratch.store_dir().join("objects")).unwrap() {
        let object = fs::File::options().write(true).open(object.unwrap().path()).unwrap();
        object.set_modified(std::time::SystemTime::now() - Duration::from_secs(2 * 24 * 60 * 60)).unwrap();
    }
    scratch.store().collect(month, LOOKED_AT).unwrap();
    assert_eq!((count("records"), count("objects")), (16, 32));
    scratch.write("in", "2");
    fs::remove_dir_all(scratch.path("out")).unwrap();
    assert_eq!(scratch.drive(&mut plugin)["u"], RESTORED, "the oldest that stayed");
    fs::write(scratch.store_dir().join("records/later"), "incremental records 2 …").unwrap();
    assert!(scratch.store().collect(Duration::ZERO, LOOKED_AT).unwrap_err().to_string().contains("nothing is removed"));
    fs::remove_file(scratch.store_dir().join("records/later")).unwrap();
    scratch.store().collect(Duration::ZERO, LOOKED_AT).unwrap();
    assert_eq!((count("records"), count("objects")), (0, 0));
}

/// Sets the file of each record of `unit` back by `days`, as time would.
fn age_records(scratch: &Scratch, unit: &str, days: u64) {
    for record in scratch.store().records(unit) {
        let name = record.id.split(':').next().unwrap_or_default().to_owned();
        let path = scratch.store_dir().join("records").join(&name);
        let file = fs::File::options().write(true).open(&path).unwrap();
        file.set_modified(std::time::SystemTime::now() - Duration::from_secs(days * 24 * 60 * 60)).unwrap();
    }
}

#[test]
fn collecting_keeps_as_many_newest_records_of_a_unit_as_the_caller_asks_for() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/text", &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    for text in 0..20 {
        scratch.write("in", &text.to_string());
        scratch.drive(&mut plugin);
    }
    let count = |part: &str| names(&scratch.store_dir().join(part)).len();
    let month = Duration::from_secs(30 * 24 * 60 * 60);
    assert_eq!((count("records"), count("objects")), (20, 40));
    scratch.store().collect(month, 100).unwrap();
    assert_eq!(count("records"), 20, "a caller that keeps a hundred results loses none of twenty");
    scratch.store().collect(month, LOOKED_AT).unwrap();
    assert_eq!(count("records"), 16, "the caller asked for sixteen");
    for object in fs::read_dir(scratch.store_dir().join("objects")).unwrap() {
        let object = fs::File::options().write(true).open(object.unwrap().path()).unwrap();
        object.set_modified(std::time::SystemTime::now() - Duration::from_secs(2 * 24 * 60 * 60)).unwrap();
    }
    scratch.store().collect(month, LOOKED_AT).unwrap();
    assert_eq!((count("records"), count("objects")), (16, 32), "what only the four dropped records named is gone");
}

#[test]
fn only_complete_records_count_towards_the_newest_the_caller_asks_for() {
    let scratch = Scratch::new();
    let whole = Cell::new(true);
    let run = |name: &str| {
        scratch.write("out/text", &format!("made of {}", scratch.read("in")));
        let mut ran = with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out");
        if !whole.get() {
            ran.complete = Complete::No("it read something nobody can see".into());
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let mut once = |text: &str| {
        scratch.write("in", text);
        scratch.drive(&mut plugin);
    };
    // Three complete runs with sixteen that are not complete between them: a decision that rests on an earlier record
    // rests on the complete ones, so the sixteen may not push the first of the three out of the store.
    once("a");
    whole.set(false);
    for text in 0..16 {
        once(&format!("b{text}"));
    }
    whole.set(true);
    once("c");
    once("d");
    let count = |part: &str| names(&scratch.store_dir().join(part)).len();
    let month = Duration::from_secs(30 * 24 * 60 * 60);
    assert_eq!(count("records"), 19);
    scratch.store().collect(month, 3).unwrap();
    let complete = scratch.store().records("u").iter().filter(|record| record.complete == Complete::Yes).count();
    assert_eq!(complete, 3, "the three complete records stay, whatever stands between them");
    scratch.store().collect(Duration::ZERO, 3).unwrap();
    assert_eq!(count("records"), 0, "nobody used this unit for the age, so all of it goes together");
}

#[test]
fn a_unit_that_was_used_keeps_its_old_records_and_one_that_nobody_used_goes() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("out/{name}"), &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    // One unit to a run, because one run writes ONE file of records for all the units in it, and the age is read from
    // that file: a file two units share could not say that only one of them was used.
    let mut lives = Closures::new(vec![unit("live")], |_, asked| yes(asked), run);
    let mut stands = Closures::new(vec![unit("still")], |_, asked| yes(asked), run);
    scratch.write("in", "0");
    scratch.drive(&mut stands);
    scratch.drive(&mut lives);
    scratch.write("in", "1");
    scratch.drive(&mut lives);
    let count = |part: &str| names(&scratch.store_dir().join(part)).len();
    assert_eq!((count("records"), scratch.store().records("live").len()), (3, 2));
    // Every record is a month old, and only `live` was used since.
    age_records(&scratch, "live", 30);
    age_records(&scratch, "still", 30);
    let youngest = scratch.store().records("live")[0].id.split(':').next().unwrap_or_default().to_owned();
    let path = scratch.store_dir().join("records").join(&youngest);
    fs::File::options().write(true).open(&path).unwrap().set_modified(std::time::SystemTime::now()).unwrap();

    scratch.store().collect(Duration::from_secs(24 * 60 * 60), 16).unwrap();

    let left = |unit: &str| scratch.store().records(unit).len();
    assert_eq!(left("live"), 2, "a unit that was used keeps the older record too, however old it is");
    assert_eq!(left("still"), 0, "nobody wrote or used any record of this unit for the age");
}

/// The file of the newest record of `unit`.
fn file_of_newest(scratch: &Scratch, unit: &str) -> std::path::PathBuf {
    let name = scratch.store().records(unit)[0].id.split(':').next().unwrap_or_default().to_owned();
    scratch.store_dir().join("records").join(name)
}

/// Sets the file of the newest record of `unit` to have been used at `moment`, and gives the moment as the file system
/// keeps it, which may be coarser.
fn used_at(scratch: &Scratch, unit: &str, moment: std::time::SystemTime) -> std::time::SystemTime {
    let path = file_of_newest(scratch, unit);
    fs::File::options().write(true).open(&path).unwrap().set_modified(moment).unwrap();
    fs::metadata(&path).unwrap().modified().unwrap()
}

/// A caller that read its clock before the collection did gives the moment itself ([`Since::At`]): a unit whose file of
/// records was written or used at exactly that moment stays, and one used a nanosecond before it goes, however late the
/// collection reads its own clock. The moment is two hours ago and between two seconds, which no age in whole seconds says.
#[test]
fn a_collection_from_a_moment_keeps_a_unit_used_at_it_and_drops_one_used_a_nanosecond_before() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("out/{name}"), &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.write("in", "0");
    scratch.drive(&mut plugin);
    let moment = std::time::SystemTime::now() - Duration::from_secs(2 * 60 * 60) + Duration::from_nanos(123_456_789);
    let at = used_at(&scratch, "u", moment);
    let after = at + Duration::from_nanos(1);
    let would = |since: Since| scratch.store().would_collect(since, LOOKED_AT, None, &InUse::new()).unwrap().records;
    assert_eq!((would(Since::At(at)), would(Since::At(after))), (0, 1), "a dry run counts as the collection does");

    scratch.store().collect_by(Since::At(at), LOOKED_AT, None, &InUse::new()).unwrap();

    assert_eq!(scratch.store().records("u").len(), 1, "a unit used at the moment stays");
    let used = fs::metadata(file_of_newest(&scratch, "u")).unwrap().modified().unwrap();
    assert_eq!(used, at, "the collection did not mark the unit as used");

    scratch.store().collect_by(Since::At(after), LOOKED_AT, None, &InUse::new()).unwrap();

    assert_eq!(scratch.store().records("u").len(), 0, "a unit used a nanosecond before the moment goes");
}

/// The promise for a text of the caller's key takes a moment too: a text whose unit was used at the moment keeps its newest
/// record, and one used a nanosecond before it does not. The unit counts as unused by the limit of all records, so that only
/// the promise can keep the record: a used unit keeps the one record that says what it left (the store's
/// `keep_who_left_something`).
#[test]
fn a_promise_from_a_moment_keeps_the_text_used_at_it_and_not_one_used_a_nanosecond_before() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/text", &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.write("in", "a0");
    drive_by(&scratch, &mut plugin, Some("a"));
    let moment = std::time::SystemTime::now() - Duration::from_secs(2 * 60 * 60) + Duration::from_nanos(987_654_321);
    let at = used_at(&scratch, "u", moment);
    let after = Since::At(at + Duration::from_nanos(1));
    let promise = |since: Since| Keeps { key: "project".to_owned(), of: [("a".to_owned(), (1, since))].into() };

    scratch.store().collect_by(after, 1, Some(&promise(Since::At(at))), &InUse::new()).unwrap();

    assert_eq!(projects_of(&scratch, "u"), ["a"], "a text used at the moment keeps its newest");

    scratch.store().collect_by(after, 1, Some(&promise(after)), &InUse::new()).unwrap();

    assert!(projects_of(&scratch, "u").is_empty(), "a text used a nanosecond before the moment keeps nothing");
}

/// A run's end prunes the units that it wrote to the caller's count ([`Store::prune`]): the oldest records of the caller's text
/// beyond that count go, and nothing else does: not a record of another unit, not one of another text of the key, not one
/// that a result in use names, and no object.
#[test]
fn a_prune_takes_only_the_callers_oldest_records_of_the_units_it_names() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("out-{name}"), &format!("{name} made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", &format!("out-{name}"))
    };
    let mut plugin = Closures::new(vec![unit("u"), unit("v")], |_, asked| yes(asked), run);
    for (project, text) in [("a", "a0"), ("b", "b0"), ("a", "a1"), ("a", "a2"), ("b", "b1"), ("a", "a3")] {
        scratch.write("in", text);
        drive_by(&scratch, &mut plugin, Some(project));
    }
    assert_eq!(projects_of(&scratch, "u"), ["a", "b", "a", "a", "b", "a"]);
    let objects = names(&scratch.store_dir().join("objects")).len();
    // a0, the oldest, is the result that a lock of `a` names
    let a0 = contents_of(&scratch, "u")[5].clone();
    let in_use = InUse::from([("u".to_owned(), vec![used(Some(&[("all", a0.as_str())]), &["a"])])]);
    let keeps = Keeps { key: "project".to_owned(), of: [("a".to_owned(), (2, Since::Age(Duration::ZERO)))].into() };

    let whole = scratch.store().prune(&["u".to_owned()].into(), 2, Some(&keeps), &in_use).unwrap();

    assert_eq!(
        projects_of(&scratch, "u"),
        ["a", "b", "a", "b", "a"],
        "a1 goes: a's two newest and the one in use stay"
    );
    assert_eq!(contents_of(&scratch, "u")[4], a0, "the record in use is the oldest");
    assert_eq!(scratch.store().records("v").len(), 6, "a unit that is not named keeps all");
    assert_eq!(names(&scratch.store_dir().join("objects")).len(), objects, "no object goes");
    assert_eq!(whole, 0, "each file of records holds a record of v too");
}

/// Settles all units with a new engine whose records say `project` under the key `project` of their maker's `by`, or say
/// nothing there.
fn drive_by(scratch: &Scratch, plugin: &mut Closures, project: Option<&str>) {
    plugin.root = Some(scratch.path(""));
    let by = project.map(|name| BTreeMap::from([("project".to_owned(), name.to_owned())])).unwrap_or_default();
    let maker = Maker { by, ..Maker::default() };
    let mut engine = Engine::new(World::new(scratch.path("")), scratch.store(), Some(plugin), maker).unwrap();
    drive(&mut engine, &[], 4).unwrap();
}

/// The texts of the key `project` of the records of a unit, the newest first; "" for a record without the key.
fn projects_of(scratch: &Scratch, unit: &str) -> Vec<String> {
    let records = scratch.store().records(unit).to_vec();
    records.iter().map(|record| record.maker.by.get("project").cloned().unwrap_or_default()).collect()
}

fn keeps(of: &[(&str, usize)]) -> Keeps {
    let month = Duration::from_secs(30 * 24 * 60 * 60);
    Keeps {
        key: "project".to_owned(),
        of: of.iter().map(|(text, newest)| ((*text).to_owned(), (*newest, Since::Age(month)))).collect(),
    }
}

#[test]
fn a_collection_keeps_the_newest_of_each_text_of_the_callers_key_by_itself() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/text", &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    for (project, text) in [("a", "a0"), ("a", "a1"), ("b", "b0"), ("b", "b1"), ("b", "b2")] {
        scratch.write("in", text);
        drive_by(&scratch, &mut plugin, Some(project));
    }
    assert_eq!(projects_of(&scratch, "u"), ["b", "b", "b", "a", "a"]);
    let month = Duration::from_secs(30 * 24 * 60 * 60);

    scratch.store().collect_by(month, 2, Some(&keeps(&[("a", 2), ("b", 2)])), &InUse::new()).unwrap();

    assert_eq!(projects_of(&scratch, "u"), ["b", "b", "a", "a"], "b's later runs push out none of a's two newest");
    // The control: counted together, the two newest of the unit are b's.
    scratch.store().collect(month, 2).unwrap();
    assert_eq!(projects_of(&scratch, "u"), ["b", "b"]);
}

#[test]
fn a_text_without_a_promise_and_a_record_without_the_key_are_counted_among_all() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/text", &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    for (project, text) in [(Some("gone"), "g0"), (None, "n0"), (None, "n1"), (Some("a"), "a0")] {
        scratch.write("in", text);
        drive_by(&scratch, &mut plugin, project);
    }
    assert_eq!(projects_of(&scratch, "u"), ["a", "", "", "gone"]);
    let month = Duration::from_secs(30 * 24 * 60 * 60);

    scratch.store().collect_by(month, 2, Some(&keeps(&[("a", 1)])), &InUse::new()).unwrap();

    // "gone" has no promise and counts among all; n1 is among the two newest of the unit, and n0 and "gone" are not.
    assert_eq!(projects_of(&scratch, "u"), ["a", ""]);
}

/// A maker that the caller does not answer for may be one that the caller does not know yet, which wrote a moment ago, as a
/// project that is not in a register yet: its records count among all of the unit, as those without the key do, while their
/// file was written or used within the last day. After that they go.
#[test]
fn a_text_without_a_promise_is_kept_among_all_for_a_day_and_then_goes() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/text", &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let runs = [(Some("a"), "a0"), (None, "n0"), (Some("new"), "w0"), (None, "n1"), (Some("a"), "a1")];
    for (project, text) in runs {
        scratch.write("in", text);
        drive_by(&scratch, &mut plugin, project);
    }
    assert_eq!(projects_of(&scratch, "u"), ["a", "", "new", "", "a"]);
    let month = Duration::from_secs(30 * 24 * 60 * 60);

    scratch.store().collect_by(month, 3, Some(&keeps(&[("a", 1)])), &InUse::new()).unwrap();

    // a keeps its newest; of all records of the unit, n1 and w0 are among the three newest, and n0 is not.
    assert_eq!(projects_of(&scratch, "u"), ["a", "", "new"]);
    // Nobody wrote or used the file of w0 for two days: it goes, and nothing else does.
    let records = scratch.store().records("u").to_vec();
    let new = records.iter().find(|record| record.maker.by.get("project").is_some_and(|text| text == "new")).unwrap();
    let path = scratch.store_dir().join("records").join(new.id.split(':').next().unwrap_or_default());
    let two_days_ago = std::time::SystemTime::now() - Duration::from_secs(2 * 24 * 60 * 60);
    fs::File::options().write(true).open(&path).unwrap().set_modified(two_days_ago).unwrap();
    scratch.store().collect_by(month, 3, Some(&keeps(&[("a", 1)])), &InUse::new()).unwrap();
    assert_eq!(projects_of(&scratch, "u"), ["a", ""]);
}

#[test]
fn a_store_of_records_without_the_key_is_collected_as_without_a_key() {
    let run_in = |scratch: &Scratch, keyed: bool| {
        let run = |name: &str| {
            scratch.write("out/text", &format!("made of {}", scratch.read("in")));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        for text in ["0", "1", "2", "3"] {
            scratch.write("in", text);
            drive_by(scratch, &mut plugin, None);
        }
        let month = Duration::from_secs(30 * 24 * 60 * 60);
        if keyed {
            scratch.store().collect_by(month, 2, Some(&keeps(&[("a", 5), ("b", 1)])), &InUse::new()).unwrap();
        } else {
            scratch.store().collect(month, 2).unwrap();
        }
        scratch.store().records("u").iter().map(|record| format!("{:?}", record.outputs)).collect::<Vec<_>>()
    };
    let (plain, keyed) = (Scratch::new(), Scratch::new());
    let before = run_in(&plain, false);
    assert_eq!(before.len(), 2);
    assert_eq!(run_in(&keyed, true), before, "promises for texts that no record has change nothing");
}

/// The content of the output `all` of each record of the unit, the newest first.
/// A result in use ([`Used`]): these outputs, or `None` where the caller can't tell which, of whoever says these texts.
fn used(outputs: Option<&[(&str, &str)]>, by: &[&str]) -> Used {
    Used {
        outputs: outputs
            .map(|all| all.iter().map(|(name, content)| ((*name).to_owned(), (*content).to_owned())).collect()),
        by: by.iter().map(|text| (*text).to_owned()).collect(),
    }
}

fn contents_of(scratch: &Scratch, unit: &str) -> Vec<String> {
    let records = scratch.store().records(unit).to_vec();
    let content = |record: &incremental::store::Record| match record.outputs.get("all") {
        Some(Kept::Path(_, content)) => content.clone(),
        other => panic!("the output `all` is {other:?}"),
    };
    records.iter().map(|record| content(record)).collect()
}

#[test]
fn a_record_in_use_stays_whatever_its_age_and_its_text_and_of_two_with_those_outputs_the_newer() {
    let scratch = Scratch::new();
    // Two inputs that begin alike give the same output.
    let run = |name: &str| {
        scratch.write("out/text", &format!("made of {}", &scratch.read("in")[..1]));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    for (project, text) in [("gone", "y0"), ("gone", "x0"), ("a", "x1"), ("a", "z0")] {
        scratch.write("in", text);
        drive_by(&scratch, &mut plugin, Some(project));
    }
    assert_eq!(projects_of(&scratch, "u"), ["a", "a", "gone", "gone"]);
    let [z, x1, x0, y] = <[String; 4]>::try_from(contents_of(&scratch, "u")).unwrap();
    assert_eq!((x1 == x0, z == x1, y == x1), (true, false, false));
    let one = |content: &str| used(Some(&[("all", content)]), &[]);
    let in_use = InUse::from([
        ("u".to_owned(), vec![one(&y), one(&x1), used(Some(&[]), &["a", "gone"])]),
        ("not a unit".to_owned(), vec![one(&z)]),
    ]);
    let month = Duration::from_secs(30 * 24 * 60 * 60);

    scratch.store().collect_by(month, 1, Some(&keeps(&[("a", 1)])), &in_use).unwrap();

    // "gone" has no promise, and its y is in use; of the two records with x, the newer one stays.
    assert_eq!(contents_of(&scratch, "u"), [z.clone(), x1.clone(), y.clone()]);
    assert_eq!(projects_of(&scratch, "u"), ["a", "a", "gone"]);

    // Whatever its age: a collection with no age and no promise keeps what is in use alone.
    scratch.store().collect_by(Duration::ZERO, 1, None, &in_use).unwrap();
    assert_eq!(contents_of(&scratch, "u"), [x1.clone(), y.clone()]);

    // A withdrawn record is not kept by it.
    let first = scratch.store().records("u")[1].first().to_owned();
    scratch.store().withdraw(&Withdrawal::Record { id: first, why: "a doubt".to_owned() }).unwrap();
    scratch.store().collect_by(Duration::ZERO, 1, None, &in_use).unwrap();
    assert_eq!(contents_of(&scratch, "u"), [x1]);

    // The control: nothing in use, nothing stays.
    scratch.store().collect_by(Duration::ZERO, 1, None, &InUse::new()).unwrap();
    assert!(contents_of(&scratch, "u").is_empty());
}

/// Where the caller can't tell which record of a unit is the result in use, as where the lock of a project is in other bytes than
/// those the record has or a writer has it open, every record of the unit stays that can be it: each one of a text that it names,
/// and each one without the key. Those of the other texts are kept as by their promise alone.
#[test]
fn a_result_in_use_that_no_record_has_keeps_every_record_of_its_unit_for_those_texts() {
    // Five records of one unit, each of another input, the newest first: "a" v, "b" z, "a" y, "a" x, and w without the key
    let five = || {
        let scratch = Scratch::new();
        let run = |name: &str| {
            scratch.write("out/text", &format!("made of {}", scratch.read("in")));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        for (project, text) in [(None, "w"), (Some("a"), "x"), (Some("a"), "y"), (Some("b"), "z"), (Some("a"), "v")] {
            scratch.write("in", text);
            drive_by(&scratch, &mut plugin, project);
        }
        drop(plugin);
        scratch
    };
    let all = contents_of(&five(), "u");
    assert_eq!(projects_of(&five(), "u"), ["a", "b", "a", "a", ""]);
    let month = Duration::from_secs(30 * 24 * 60 * 60);
    let collect = |in_use: &InUse| {
        let scratch = five();
        assert_eq!(contents_of(&scratch, "u"), all);
        scratch.store().collect_by(month, 1, Some(&keeps(&[("a", 1), ("b", 1)])), in_use).unwrap();
        (projects_of(&scratch, "u"), contents_of(&scratch, "u"))
    };

    // The control: the newest of each text stays, and the record without the key goes with the newest of the others.
    let control = collect(&InUse::new());
    assert_eq!(control, (vec!["a".to_owned(), "b".to_owned()], vec![all[0].clone(), all[1].clone()]));
    // Outputs that a record has keep that one alone.
    let named = collect(&InUse::from([("u".to_owned(), vec![used(Some(&[("all", all[3].as_str())]), &["a"])])]));
    assert_eq!(named.1, [all[0].clone(), all[1].clone(), all[3].clone()]);
    // Outputs that no record has, and no outputs: every record of the unit of the text "a" stays, and the one without the key.
    for outputs in [Some(&[("all", "no record has this")][..]), None] {
        let in_doubt = collect(&InUse::from([("u".to_owned(), vec![used(outputs, &["a"])])]));
        assert_eq!(in_doubt.0, ["a", "b", "a", "a", ""], "{outputs:?}");
        assert_eq!(in_doubt.1, all, "{outputs:?}");
    }
    // Of no text: only the one without the key stays beside what the promises keep.
    let of_nobody = collect(&InUse::from([("u".to_owned(), vec![used(None, &[])])]));
    assert_eq!(of_nobody.1, [all[0].clone(), all[1].clone(), all[4].clone()]);
    // An empty map of outputs keeps nothing.
    assert_eq!(collect(&InUse::from([("u".to_owned(), vec![used(Some(&[]), &["a"])])])), control);
}

/// Each file below `dir`, with its bytes and when it was written, and each directory with when it was written.
fn every_file(dir: &std::path::Path) -> BTreeMap<std::path::PathBuf, (Option<Vec<u8>>, std::time::SystemTime)> {
    let mut all = BTreeMap::new();
    let mut open = vec![dir.to_owned()];
    while let Some(at) = open.pop() {
        for entry in fs::read_dir(&at).unwrap() {
            let path = entry.unwrap().path();
            let there = fs::symlink_metadata(&path).unwrap();
            let bytes = if there.is_dir() {
                open.push(path.clone());
                None
            } else {
                Some(fs::read(&path).unwrap_or_default())
            };
            all.insert(path, (bytes, there.modified().unwrap()));
        }
        all.insert(at.clone(), (None, fs::metadata(&at).unwrap().modified().unwrap()));
    }
    all
}

/// A collection that would be ([`Store::would_collect`]) removes and writes nothing, and tells what the collection then
/// removes with the same promises: as many files of records, and each output that `outputs_named` gave and gives no more.
/// Two units, `u` and `v`, run together, so a file of records holds one record of each, and a result in use of one of them
/// keeps a part of a file. Each output is one file: the store gives no file for the content of a directory.
#[test]
fn a_collection_that_would_be_removes_nothing_and_tells_what_the_collection_removes() {
    let scene = || {
        let scratch = Scratch::new();
        let run = |name: &str| {
            scratch.write(&format!("out-{name}"), &format!("{name} made of {}", scratch.read("in")));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "all", &format!("out-{name}"))
        };
        let mut plugin = Closures::new(vec![unit("u"), unit("v")], |_, asked| yes(asked), run);
        for (project, text) in [(None, "w"), (Some("a"), "x"), (Some("a"), "y"), (Some("b"), "z"), (Some("a"), "v")] {
            scratch.write("in", text);
            drive_by(&scratch, &mut plugin, project);
        }
        drop(plugin);
        scratch
    };
    let all = contents_of(&scene(), "v");
    let month = Duration::from_secs(30 * 24 * 60 * 60);
    let in_use_v = InUse::from([("v".to_owned(), vec![used(Some(&[("all", all[3].as_str())]), &["a"])])]);
    let cases: Vec<(&str, Duration, usize, Option<Keeps>, InUse)> = vec![
        ("promises", month, 1, Some(keeps(&[("a", 1), ("b", 1)])), InUse::new()),
        ("a part of a file in use", month, 1, Some(keeps(&[("a", 1), ("b", 1)])), in_use_v),
        ("the newest two", month, 2, None, InUse::new()),
        ("no age", Duration::ZERO, 1, None, InUse::new()),
        ("all promised", month, LOOKED_AT, None, InUse::new()),
    ];
    let mut told_some = (false, false);
    for (case, age, newest, keeps, in_use) in cases {
        let scratch = scene();
        let mut store = scratch.store();
        let before = every_file(&scratch.store_dir());

        let would = store.would_collect(age, newest, keeps.as_ref(), &in_use).unwrap();

        assert_eq!(every_file(&scratch.store_dir()), before, "{case}: nothing is removed or written");
        let names: std::collections::BTreeSet<String> =
            would.outputs.iter().map(|(name, _, _)| name.clone()).chain(["all".to_owned()]).collect();
        let given: Vec<_> = names.iter().map(|name| scratch.store().outputs_named(name).unwrap()).collect();
        let collected = store.collect_by(age, newest, keeps.as_ref(), &in_use).unwrap();
        assert_eq!(would.records, collected.records, "{case}: the files of records that go");
        for (name, given) in names.iter().zip(given) {
            let left = scratch.store().outputs_named(name).unwrap();
            let gone: std::collections::BTreeSet<_> = given.difference(&left).cloned().collect();
            let told: std::collections::BTreeSet<_> = would
                .outputs
                .iter()
                .filter(|(of, _, _)| of == name)
                .map(|(_, unit, file)| (unit.clone(), file.clone()))
                .collect();
            assert_eq!(told, gone, "{case}: the outputs named {name} that go");
        }
        told_some.0 |= would.records > 0;
        told_some.1 |= !would.outputs.is_empty();
        if case == "all promised" {
            assert_eq!((would.records, would.outputs.len()), (0, 0), "the control: nothing goes");
        }
    }
    assert_eq!(told_some, (true, true), "the cases have files and outputs that go");
}

/// Two projects that share one store. A run writes at most one file of records for each maker: its own, where a unit of it
/// ran, and that of each record that it states anew, which keeps the maker that it had first. So a collection counts such a
/// record under the text of the project that ran it.
#[test]
fn a_record_stated_anew_in_a_run_of_another_project_keeps_its_first_maker_in_a_file_of_its_own() {
    let scratch = Scratch::new();
    let (all, view) = (Cell::new("1"), Cell::new("x"));
    let mut plugin = sees(&all, &view, true);
    let files = || names(&scratch.store_dir().join("records"));
    drive_by(&scratch, &mut plugin, Some("a"));
    let first = files();
    assert_eq!((first.len(), projects_of(&scratch, "u")), (1, vec!["a".to_owned()]));

    // The answer for all changes, and the run of `b` keeps `u`: it states a's record anew.
    all.set("2");
    drive_by(&scratch, &mut plugin, Some("b"));
    let stated = files();
    assert_eq!(stated.len(), 2, "one file, of a's maker");
    let again = scratch.store().records("u")[0].clone();
    assert!(again.of.is_some(), "the record was stated anew: {again:?}");
    assert_eq!(projects_of(&scratch, "u"), ["a"]);

    // The view changes, and `u` runs in b's run: one more file, of b's own maker.
    view.set("y");
    drive_by(&scratch, &mut plugin, Some("b"));
    assert_eq!(files().len(), 3);
    assert_eq!(projects_of(&scratch, "u"), ["b", "a"]);

    let month = Duration::from_secs(30 * 24 * 60 * 60);
    scratch.store().collect_by(month, 1, Some(&keeps(&[("a", 1), ("b", 1)])), &InUse::new()).unwrap();
    assert_eq!(projects_of(&scratch, "u"), ["b", "a"], "each keeps its newest");
    scratch.store().collect_by(month, 1, Some(&keeps(&[("b", 1)])), &InUse::new()).unwrap();
    assert_eq!(projects_of(&scratch, "u"), ["b"], "the record stated anew in b's run is a's");
}

#[test]
fn a_record_packed_without_the_callers_key_packs_again_to_the_same_file_after_a_pull() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/text", &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.write("in", "a0");
    drive_by(&scratch, &mut plugin, Some("a"));
    let with = scratch.store().packed("u").unwrap().unwrap();
    let packed = scratch.store().packed_without("u", &["project"]).unwrap().unwrap();
    // The control: the key is in the bytes where it goes along, so the next line can fail.
    assert!(String::from_utf8_lossy(&with.bytes).contains("project"));
    assert!(!String::from_utf8_lossy(&packed.bytes).contains("project"));
    assert_ne!(with.name, packed.name);

    // A pull on the same machine puts the packed file into the store.
    fs::write(scratch.store_dir().join("records").join(&packed.name), &packed.bytes).unwrap();
    let store = scratch.store();
    let again = store.packed_without("u", &["project"]).unwrap().unwrap();

    assert_eq!(store.records("u").len(), 1, "the record and its packed statement count once");
    assert_eq!((&again.name, &again.first), (&packed.name, &packed.first), "a second push sends the same file");
    assert_eq!(names(&scratch.store_dir().join("records")).len(), 2);
    // A withdrawal under its first name finds it, also as it came back.
    scratch.store().withdraw(&Withdrawal::Record { id: packed.first.clone(), why: "a doubt".to_owned() }).unwrap();
    let withdrawn = scratch.store().packed_without("u", &["project"]).unwrap().unwrap().withdrawn;
    assert_eq!(withdrawn.as_deref(), Some("a doubt"));
}

/// Linux 6.18 gives a file that somebody looked at another time with each change, so there no two texts have the time of one
/// tick, and only the second part can fail. On Linux 6.6 both can.
#[test]
fn a_file_that_changes_within_one_tick_or_keeps_its_time_is_read_again() {
    let scratch = Scratch::new();
    let world = World::new(scratch.path(""));
    let answer = || world.answer(&file("in")).unwrap();
    let mut told = 0;
    for _ in 0..50 {
        scratch.write("in", "a");
        let first = answer();
        scratch.write("in", "b");
        let second = answer();
        // A process that another test starts just now can have the file open for writing, and then there is no answer.
        assert!(first != second || second == Answer::Unknown, "the second text came within the same tick: {first:?}");
        told += u32::from(first != Answer::Unknown && second != Answer::Unknown);
    }
    assert!(told > 25, "only {told} of 50 were told apart");
    let answer = || std::iter::repeat_with(answer).find(|answer| *answer != Answer::Unknown).unwrap();
    std::thread::sleep(Duration::from_millis(60));
    let first = answer();
    let time = fs::metadata(scratch.path("in")).unwrap().modified().unwrap();
    scratch.write("in", "c");
    fs::File::options().write(true).open(scratch.path("in")).unwrap().set_modified(time).unwrap();
    assert_ne!(first, answer(), "the file has its old time and size");
}

#[test]
fn a_standpoint_that_is_not_known_spares_nothing() {
    let scratch = Scratch::new();
    let question = own("who gives", "C");
    let view = Cell::new("x");
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(kind, _), _) if kind == "view" => Given::Answer(Answer::Unknown),
        (Question::Own(..), None) => {
            Given::Full(Full { answer: Some(Answer::Found("x y".to_owned())), by_asker: true, ..full() })
        }
        (Question::Own(..), Some(_)) => found(view.get()),
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![got(question.clone(), view.get())]);
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }];
    let mut plugin = Closures::new(units, answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    view.set("y");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &question), "{ends:?}");
}

#[test]
fn collecting_leaves_the_file_that_holds_a_value() {
    let scratch = Scratch::new();
    scratch.write("large", "a value");
    let question = own("large", "value");
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked != question {
            return yes(asked);
        }
        Given::Full(Full { file: Some("large".into()), complete: Complete::Yes, ..full() })
    };
    let run = |name: &str| done(name, vec![got(question.clone(), "another")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let objects = scratch.store_dir().join("objects");
    assert_eq!(names(&objects).len(), 1);
    let object = fs::File::options().write(true).open(objects.join(&names(&objects)[0])).unwrap();
    object.set_modified(std::time::SystemTime::UNIX_EPOCH).unwrap();
    scratch.store().collect(Duration::from_secs(60), LOOKED_AT).unwrap();
    assert_eq!(names(&objects).len(), 1, "the layer names it");
    fs::remove_dir_all(scratch.store_dir().join("layers")).unwrap();
    scratch.store().collect(Duration::ZERO, LOOKED_AT).unwrap();
    assert_eq!(names(&objects).len(), 0);
}

#[test]
fn the_status_says_what_holds_and_changes_nothing() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| {
        scratch.write(name, "made");
        with_path(done(name, if name == "a" { vec![Asked::Alone(file("in"))] } else { Vec::new() }), "text", name)
    };
    let units = vec![unit("a"), needs("b", &["a"]), unit("c"), needs("d", &["b", "c"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    let now = |plugin: &mut Closures, wanted: &[&str]| {
        let wanted: Vec<String> = wanted.iter().map(|unit| (*unit).to_owned()).collect();
        let now = status(&mut scratch.engine(plugin), &wanted).unwrap();
        now.into_iter().map(|(unit, now)| format!("{unit}: {now:?}")).collect::<Vec<_>>().join(", ")
    };
    let first = r#"a: Runs(NoRecord), b: Waits("a"), c: Runs(NoRecord), d: Waits("b")"#;
    assert_eq!(now(&mut plugin, &[]), first);
    scratch.drive(&mut plugin);
    assert_eq!(now(&mut plugin, &[]), "a: Holds(PlugIn), b: Holds(PlugIn), c: Holds(PlugIn), d: Holds(PlugIn)");
    fs::remove_file(scratch.path("c")).unwrap();
    // The run puts `c` back, and `d` is decided by what it puts there.
    let restores = r#"a: Holds(PlugIn), b: Holds(PlugIn), c: Restores(PlugIn, ["text"], []), d: Holds(PlugIn)"#;
    assert_eq!(now(&mut plugin, &[]), restores);
    assert!(!scratch.path("c").exists());
    scratch.write("in", "2");
    let changed = now(&mut plugin, &["b"]);
    assert!(changed.starts_with("a: Runs(Changed") && changed.ends_with(r#"b: Waits("a")"#), "{changed}");
    assert_eq!(plugin.started.borrow().len(), 4);
}

#[test]
fn the_status_says_a_unit_runs_where_the_store_does_not_have_what_it_would_put_back() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(name, "made");
        with_path(done(name, Vec::new()), "text", name)
    };
    let mut plugin = Closures::new(vec![unit("c"), needs("d", &["c"])], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let now = |plugin: &mut Closures| {
        let now = status(&mut scratch.engine(plugin), &[]).unwrap();
        now.into_iter().map(|(unit, now)| format!("{unit}: {now:?}")).collect::<Vec<_>>().join(", ")
    };
    for lost in [true, false] {
        fs::remove_file(scratch.path("c")).unwrap();
        assert_eq!(now(&mut plugin), r#"c: Restores(PlugIn, ["text"], []), d: Holds(PlugIn)"#, "the store has it");
        let objects = fs::read_dir(scratch.store_dir().join("objects")).unwrap().map(|entry| entry.unwrap().path());
        let object = objects.filter(|path| fs::read(path).is_ok_and(|bytes| bytes == b"made")).collect::<Vec<_>>();
        assert_eq!(object.len(), 1, "the object of the output");
        fs::remove_file(&object[0]).unwrap();
        if !lost {
            fs::write(&object[0], "other").unwrap();
        }
        let how = if lost { "the store lost it" } else { "the store has other bytes for it" };
        assert_eq!(now(&mut plugin), r#"c: Runs(OutputLost("text")), d: Waits("c")"#, "{how}");
        assert!(!scratch.path("c").exists(), "the status puts nothing back");
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(&ends["c"], End::Ran(Why::OutputLost(name), _) if name == "text"), "the run: {ends:?}");
        assert_eq!(ends["d"], KEPT);
    }
}

#[test]
fn the_status_says_a_unit_runs_where_the_store_does_not_have_a_file_of_a_directory_that_it_would_put_back() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("{name}/inner"), "inner");
        with_path(done(name, Vec::new()), "text", name)
    };
    let mut plugin = Closures::new(vec![unit("e")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let now = |plugin: &mut Closures| format!("{:?}", status(&mut scratch.engine(plugin), &[]).unwrap());
    fs::remove_dir_all(scratch.path("e")).unwrap();
    assert_eq!(now(&mut plugin), r#"{"e": Restores(PlugIn, ["text"], [])}"#, "the store has it");
    let objects = fs::read_dir(scratch.store_dir().join("objects")).unwrap().map(|entry| entry.unwrap().path());
    let inner = objects.filter(|path| fs::read(path).is_ok_and(|bytes| bytes == b"inner")).collect::<Vec<_>>();
    assert_eq!(inner.len(), 1, "the object of the file in the directory");
    fs::remove_file(&inner[0]).unwrap();
    assert_eq!(now(&mut plugin), r#"{"e": Runs(OutputLost("text"))}"#, "the store lost a file of it");
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(&ends["e"], End::Ran(Why::OutputLost(name), _) if name == "text"), "the run: {ends:?}");
}

#[test]
fn the_check_finds_an_answer_that_rests_on_too_little() {
    let scratch = Scratch::new();
    scratch.write("tests", "a b");
    scratch.write("body", "1");
    let (whole, part) = (own("whole", "program"), own("part", "body"));
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == whole {
            layer(&scratch.read("tests"), &[file("tests"), file("body")])
        } else if *asked == part {
            layer(&scratch.read("body"), std::slice::from_ref(&whole))
        } else {
            yes(asked)
        }
    };
    let run = |name: &str| done(name, vec![got(part.clone(), &scratch.read("body"))]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    let check = |plugin: &mut Closures| {
        let mut engine = scratch.engine(plugin);
        let checked = engine.check().unwrap();
        engine.close().unwrap();
        checked
    };
    assert_eq!(check(&mut plugin), (2, Vec::new()));
    scratch.write("body", "2");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "the fault of this plug-in");
    let (count, differences) = check(&mut plugin);
    assert_eq!((count, differences.len()), (2, 1));
    let (kept, now) = (Answer::Found("1".to_owned()), Answer::Found("2".to_owned()));
    assert_eq!((&differences[0].question, &differences[0].kept, &differences[0].now), (&part, &kept, &now));
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &part), "the layer is dropped");
}

#[test]
fn an_older_record_that_somebody_vouches_for_is_kept_behind_a_newer_one_that_nobody_does() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let seen = Cell::new(true);
    let run = |name: &str| {
        let mut ran = done(name, vec![Asked::Alone(file("in"))]);
        ran.observed_by = seen.get().then_some(Observer::PlugIn);
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    seen.set(false);
    assert_eq!(rerun(&mut scratch.engine(&mut plugin), &[], 1, 1).unwrap(), (1, Vec::new()));
    assert_eq!(scratch.store().records("u")[0].observed_by, None, "the newest record has nobody who vouches");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "the older record holds");
}

#[test]
fn a_run_that_nobody_observed_is_never_kept_even_where_the_known_questions_are_all() {
    let scratch = Scratch::new();
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(json!({"asks": [], "complete": true})),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        ran.observed_by = None;
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_without(&ends["u"], "unseen", "nobody saw"), "{ends:?}");
    let says = |name: &str| {
        let mut ran = done(name, Vec::new());
        ran.observed_by = Some(Observer::Engine);
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), says);
    let error = drive(&mut scratch.engine(&mut plugin), &[], 1).unwrap_err();
    assert!(error.to_string().contains("only the engine can say"), "{error}");
}

#[test]
fn a_rerun_finds_a_record_that_misses_something() {
    let scratch = Scratch::new();
    scratch.write("noted", "1");
    scratch.write("missed", "1");
    let honest = Cell::new(false);
    let run = |name: &str| {
        let mut asked = vec![Asked::Alone(file("noted"))];
        if honest.get() {
            asked.push(Asked::Alone(file("missed")));
        }
        scratch.write(name, &scratch.read(if name == "bad" { "missed" } else { "noted" }));
        with_path(done(name, asked), "text", name)
    };
    let mut plugin = Closures::new(vec![unit("bad"), unit("good")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let again = |plugin: &mut Closures, count| rerun(&mut scratch.engine(plugin), &[], count, 1).unwrap();
    assert_eq!(again(&mut plugin, 10), (2, Vec::new()));
    assert_eq!(again(&mut plugin, 1).0, 1);
    assert_eq!(again(&mut plugin, 0).0, 0);
    scratch.write("missed", "2");
    honest.set(true);
    let (count, differ) = again(&mut plugin, 10);
    assert_eq!((count, differ.len()), (2, 1));
    assert_eq!((differ[0].unit.as_str(), &differ[0].new[..]), ("bad", &[file("missed")][..]));
    assert_ne!(differ[0].kept, differ[0].now);
}

#[test]
fn what_the_engine_answers_about_paths() {
    let scratch = Scratch::new();
    let world = World::new(scratch.path(""));
    let text = |question: Question| match world.answer(&question) {
        Some(Answer::Found(text)) => text,
        other => format!("{other:?}"),
    };
    scratch.write("d/file", "1");
    std::os::unix::fs::symlink("file", scratch.path("d/link")).unwrap();
    let link = |path: &str| Question::Link(path.to_owned());
    let dir = |path: &str| Question::Dir(path.to_owned());
    let without =
        |names: &[&str]| Question::DirWithout("d".to_owned(), names.iter().map(|name| (*name).to_owned()).collect());
    assert_eq!(text(file("d")), "directory");
    assert_eq!(text(file("/dev/null")), "character device");
    assert_eq!(text(file("d/file")), text(file("d/link")));
    assert_eq!((text(link("d/link")).as_str(), text(link("d/file")).as_str()), ("link file", "file"));
    for question in [file("none"), link("none"), dir("none"), file("none/below")] {
        assert_eq!(world.answer(&question), Some(Answer::Absent), "{question:?}");
    }
    // A program gets another error there than for what is missing (contract, test 43).
    for question in [file("d/file/below"), link("d/file/below"), dir("d/file/below"), dir("d/file")] {
        assert_eq!(text(question.clone()), NO_DIRECTORY, "{question:?}");
    }
    assert_eq!(world.answer(&own("k", "v")), None);
    let (both, one) = (text(dir("d")), text(without(&["made"])));
    assert_eq!(both, one);
    scratch.write("d/made", "");
    assert_ne!(both, text(dir("d")));
    assert_eq!(one, text(without(&["made"])));
    assert_ne!(one, text(without(&["made", "file"])));
    let all =
        [link("a"), without(&["x", "y"]), without(&[]), Question::Units(None), Question::Units(Some("u".to_owned()))];
    let run = |name: &str| done(name, all.iter().map(|one| got(one.clone(), "1")).collect());
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let store = scratch.store();
    let notes = store.records("u")[0].notes[0].clone();
    let read: Vec<Question> = notes[2..].iter().map(|note| store.facts.question(*note).clone()).collect();
    assert_eq!(read, all, "each kind is read from the file as it was written");
}

#[test]
fn a_result_is_written_while_another_unit_still_runs() {
    let scratch = Scratch::new();
    let ends = run(&scratch, program("long", 2), 2).unwrap();
    assert!(ends.iter().all(|(_, end)| end.is_good()), "{ends:?}");
}

/// The engine asks for the units again once a unit ran, as that one can have made others or taken them away. The answer is
/// what says whether they are others, and all that is compared.
#[test]
fn units_that_are_others_once_a_unit_ran_and_say_so_in_their_answer() {
    let scratch = Scratch::new();
    scratch.write("made", "one");
    let units = |text: &str| json!([unit("writes"), unit(text)]);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => Given::Full(Full {
            answer: Some(Answer::Found(scratch.read("made"))),
            value: Some(units(&scratch.read("made"))),
            ..full()
        }),
        _ => yes(asked),
    };
    let run = |name: &str| {
        if name == "writes" {
            scratch.write("made", "two");
        }
        done(name, Vec::new())
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    let ends = scratch.drive(&mut plugin);
    assert!(ends.contains_key("two"), "the units of the second answer are not settled: {ends:?}");
    assert!(ends.values().all(End::is_good), "{ends:?}");
}

#[test]
fn a_run_that_changes_which_units_there_are_and_what_they_need() {
    let scratch = Scratch::new();
    scratch.write("list", "a>;b>");
    scratch.write("next", "a>;b>c;c>a;d>b");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => {
            let units = scratch.read("list");
            let units = units.split(';').map(|unit| unit.split_once('>').unwrap());
            let units: Vec<Unit> = units
                .map(|(unit, need)| if need.is_empty() { needs(unit, &[]) } else { needs(unit, &[need]) })
                .collect();
            value(json!(units))
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        if name == "a" {
            scratch.write("list", &scratch.read("next"));
        }
        scratch.write(name, name);
        let asked = match name {
            "a" => vec![Asked::Alone(file("next"))],
            "b" => vec![Asked::Alone(file("c"))],
            _ => Vec::new(),
        };
        with_path(done(name, asked), "text", name)
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    let ends = scratch.drive(&mut plugin);
    let ran: Vec<String> = plugin.started.borrow().iter().flatten().map(|unit| unit.unit.clone()).collect();
    assert_eq!(ran, ["a", "b", "c", "b", "d"], "b ran before c, which it turned out to need");
    assert!(ends.len() == 4 && ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.len() == 4 && ends.values().all(|end| *end == KEPT), "{ends:?}");
}

#[test]
fn a_unit_can_need_the_one_that_made_it() {
    let scratch = Scratch::new();
    let made = |asked: &Question| matches!(asked, Question::Units(Some(_)));
    let answer = |_: Option<&str>, asked: &Question| {
        if made(asked) { value(json!([needs("made", &["maker"]), needs("last", &["made"])])) } else { yes(asked) }
    };
    let units = vec![Unit { makes: true, ..unit("maker") }, needs("after", &["maker"])];
    let mut plugin = Closures::new(units, answer, |name| done(name, Vec::new()));
    runs_then_keeps(&scratch, &mut plugin);
    let ran: Vec<String> = plugin.started.borrow().iter().flatten().map(|unit| unit.unit.clone()).collect();
    assert_eq!(ran, ["maker", "made", "last", "after"]);
}

#[test]
fn units_that_need_each_other_are_an_error() {
    let scratch = Scratch::new();
    let units = vec![needs("a", &["b"]), needs("b", &["a"]), unit("c")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| done(name, Vec::new()));
    let error = drive(&mut scratch.engine(&mut plugin), &[], 1).unwrap_err().to_string();
    assert!(error.contains("a waits for b"), "{error}");
}

#[test]
fn a_unit_that_takes_too_long_beside_others_of_its_asker() {
    let scratch = Scratch::new();
    let ends = run(&scratch, program("late", 1), 1).unwrap();
    let good: Vec<&str> = ends.iter().filter(|(_, end)| end.is_good()).map(|(unit, _)| unit.as_str()).collect();
    assert_eq!(good, ["free", "quick"], "{ends:?}");
}

#[test]
fn a_host_hears_that_what_it_was_given_is_withdrawn() {
    let scratch = Scratch::new();
    let mut engine = scratch.engine_of_host();
    let units = [unit("u")];
    let yes = || vec![(Question::MayKeep("u".to_owned()), found("yes"))];
    engine.found(None, yes());
    engine.hold(&units).unwrap();
    engine.hear(Event::Ran(done("u", Vec::new()))).unwrap();
    assert!(engine.finish_all().unwrap().is_empty());
    engine.found(None, yes());
    assert!(matches!(engine.hold(&units).unwrap()[..], [Verdict::Keep { .. }]));
    assert!(matches!(engine.give("u").unwrap(), Ok(Verdict::Keep { .. })));
    assert!(engine.finish_all().unwrap().is_empty());
    scratch.store().withdraw(&Withdrawal::Off { why: "a doubt".to_owned() }).unwrap();
    assert_eq!(engine.finish_all().unwrap(), ["u"]);
    assert!(engine.finish_all().unwrap().is_empty(), "it is told once");
}

#[test]
fn a_host_can_give_the_answer_for_an_asker_before_the_one_for_all() {
    let scratch = Scratch::new();
    let question = own("who gives", "C");
    let for_all = Given::Full(Full { answer: Some(Answer::Found("x".to_owned())), by_asker: true, ..full() });
    let facts = [(Some("A".to_owned()), found("x")), (None, for_all)];
    for order in [[0, 1], [1, 0]] {
        let mut engine = scratch.engine_of_host();
        for (asker, given) in order.map(|place| facts[place].clone()) {
            engine.found(asker, vec![(question.clone(), given)]);
        }
        engine.hold(&[asker("u", "A")]).unwrap();
    }
}

#[test]
fn a_unit_that_was_kept_before_another_one_made_what_it_reads() {
    let scratch = Scratch::new();
    scratch.write("made", "1");
    let is_new = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) if is_new.get() => value(json!([unit("reads"), unit("makes")])),
        _ => yes(asked),
    };
    let run = |name: &str| {
        if name == "makes" {
            scratch.write("made", "2");
            return with_path(done(name, Vec::new()), "text", "made");
        }
        scratch.write("copy", &scratch.read("made"));
        with_path(done(name, vec![Asked::Alone(file("made"))]), "text", "copy")
    };
    let mut plugin = Closures::new(vec![unit("reads")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    is_new.set(true);
    scratch.drive(&mut plugin);
    assert_eq!(scratch.read("copy"), "2", "the same run makes it right");
}

#[test]
fn an_answer_is_kept_over_one_that_only_the_ends_of_units_change() {
    let scratch = Scratch::new();
    let (graph, sees) = (own("graph", "m"), own("sees", "m"));
    let now = Cell::new("1");
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == graph {
            layer(now.get(), &[Question::Made(())])
        } else if *asked == sees {
            layer(now.get(), std::slice::from_ref(&graph))
        } else {
            yes(asked)
        }
    };
    let units = vec![Unit { standpoint: Some(sees.clone()), ..asker("m", "M") }];
    let mut plugin = Closures::new(units, answer, |name| done(name, Vec::new()));
    runs_then_keeps(&scratch, &mut plugin);
    let first = plugin.times(&sees);
    assert_eq!(scratch.drive(&mut plugin)["m"], KEPT);
    assert_eq!(plugin.times(&sees), first, "the graph is asked, and it is the same");
    now.set("2");
    scratch.drive(&mut plugin);
    assert_eq!(plugin.times(&sees), first + 1);
}

#[test]
fn the_answers_for_all_are_asked_once_for_many_records() {
    let scratch = Scratch::new();
    let question = own("who gives", "C");
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(kind, _), _) if kind == "view" => steady("the same"),
        (Question::Own(..), _) => {
            let (answer, rests_on) = (Some(Answer::Found("x".to_owned())), vec![Question::Made(())]);
            Given::Full(Full { answer, by_asker: asker.is_none(), rests_on, complete: Complete::Yes, ..full() })
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        std::thread::sleep(Duration::from_millis(30));
        done(name, vec![got(question.clone(), "x")])
    };
    let one = |number: usize| {
        let name = format!("u{number:02}");
        Unit { standpoint: Some(own("view", &name)), ..asker(&name, &name) }
    };
    let mut plugin = Closures::new((0..50).map(one).collect(), answer, run);
    scratch.drive(&mut plugin);
    assert_eq!(plugin.times(&question), 1);
    assert_eq!(names(&scratch.store_dir().join("records")).len(), 1);
}

#[test]
fn askers_are_asked_side_by_side_and_no_further_than_an_answer_that_differs() {
    let scratch = Scratch::new();
    let view = Cell::new("old");
    // `A` gets another third answer and nothing it knows behind that, `B` another 101st, and `C` the same as before.
    let sees = |asker: &str, place: usize| match (asker, place) {
        ("A", 2) | ("B", 100) => Answer::Found(view.get().to_owned()),
        ("A", 3..) if view.get() == "new" => Answer::Unknown,
        _ => Answer::Found("same".to_owned()),
    };
    let answer = |asker: Option<&str>, question: &Question| match (question, asker) {
        (Question::Own(kind, _), _) if kind == "view" => steady(view.get()),
        (Question::Own(..), None) => by_asker(),
        (Question::Own(_, place), Some(asker)) => Given::Answer(sees(asker, place.parse().unwrap())),
        _ => yes(question),
    };
    let run = |name: &str| {
        let asked = (0..200).map(|place| Asked::Got(own("q", &place.to_string()), sees(name, place)));
        done(name, asked.collect())
    };
    let one = |name: &str| Unit { standpoint: Some(own("view", name)), ..asker(name, name) };
    let mut plugin = Closures::new(["A", "B", "C"].map(one).into(), answer, run);
    scratch.drive(&mut plugin);
    view.set("new");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["A"], &own("q", "2")), "{ends:?}");
    assert!(ran_for(&ends["B"], &own("q", "100")), "{ends:?}");
    assert_eq!(ends["C"], KEPT);
    let round = |askers: &[&str], size| askers.iter().map(|asker| ((*asker).to_owned(), size)).collect::<Vec<_>>();
    // At the end of a run each unit that ran beside others is asked for what its run said, up to what that did not know. `C`
    // was kept before the two ended, by answers of which the plug-in does not say on what they rest: they are asked too.
    let first = round(&["A", "B", "C"], 200);
    let last = vec![("A".to_owned(), 3), ("B".to_owned(), 200), ("C".to_owned(), 200)];
    assert_eq!(*plugin.many.borrow(), [first, round(&["A", "B", "C"], 64), round(&["B", "C"], 136), last]);
}

#[test]
fn a_record_is_stated_anew_where_only_one_of_its_answers_for_all_changed() {
    let scratch = Scratch::new();
    let all = Cell::new("x y");
    let answer = |asker: Option<&str>, question: &Question| match question {
        Question::Own(kind, _) if kind == "view" => steady("the same"),
        Question::Own(_, of) => {
            let text = if of == "moves" && asker.is_none() { all.get() } else { "x" };
            let (answer, rests_on) = (Some(Answer::Found(text.to_owned())), vec![Question::Made(())]);
            Given::Full(Full { answer, by_asker: asker.is_none(), rests_on, complete: Complete::Yes, ..full() })
        }
        _ => yes(question),
    };
    let run = |name: &str| done(name, ["moves", "stays"].map(|of| got(own("q", of), "x")).into());
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }];
    let mut plugin = Closures::new(units, answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    all.set("x y z");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(asked_for_an_asker(&plugin), 1, "only the one that changed for all");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(asked_for_an_asker(&plugin), 1, "the record has today's answers for all since it was kept");
}

/// Contract draft 29, condition 2, for a record that is stated anew. The answer for all of `q` is the text of `in`, and the
/// answer of `A` its first word; both say that they rest on `in`. Before the third run `in` becomes "q y z", so the answer
/// for all is another one and `A` is asked; while it is asked, `in` becomes "x k", and `A` says "x", as in the record: `u`
/// is kept. The engine looked at `in` before that edit. A record stated anew now would pair the answer for all of "q y z"
/// with `A`'s answer of "x k", and once `in` is "q y z" again it would keep `u` without asking `A`, who says "q".
#[test]
fn a_record_is_not_stated_anew_from_two_answers_that_saw_two_states_of_what_they_rest_on() {
    let scratch = Scratch::new();
    scratch.write("in", "x y");
    std::thread::sleep(Duration::from_millis(60));
    let edit = Cell::new(false);
    let q = own("q", "word");
    let first = || scratch.read("in").split(' ').next().unwrap_or_default().to_owned();
    let answer = |asker: Option<&str>, question: &Question| match question {
        Question::Own(kind, _) if kind == "view" => steady("the same"),
        _ if *question == q => {
            if asker == Some("A") && edit.replace(false) {
                scratch.write("in", "x k");
            }
            let text = if asker.is_none() { scratch.read("in") } else { first() };
            let (answer, rests_on) = (Some(Answer::Found(text)), vec![file("in")]);
            Given::Full(Full { answer, by_asker: asker.is_none(), rests_on, complete: Complete::Yes, ..full() })
        }
        _ => yes(question),
    };
    let run = |name: &str| {
        let word = first();
        scratch.write("u.out", &word);
        with_path(done(name, vec![got(q.clone(), &word)]), "text", "u.out")
    };
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }];
    let mut plugin = Closures::new(units, answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "q y z");
    std::thread::sleep(Duration::from_millis(60));
    edit.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(!edit.get() && ends["u"] == KEPT, "{ends:?}");
    scratch.write("in", "q y z");
    let next = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("u.out"), "q", "u is kept on a record of two states of `in`: {ends:?}, then {next:?}");
}

#[test]
fn each_asker_gets_its_own_answers_from_one_request() {
    let scratch = Scratch::new();
    let asks = [("A", vec!["x"]), ("B", vec!["x", "y", "z"]), ("C", vec!["y", "x"])];
    for askers in [true, false] {
        let mut command = program("askers", 1);
        let greeting = json!({"speaks": 3, "name": "program", "version": "1", "askers": askers});
        command[2] = greeting.to_string().into();
        let mut plugin = Program::start(command, scratch.path("")).unwrap();
        let ask = |(asker, asked): &(&str, Vec<&str>)| {
            let questions = asked.iter().map(|of| own("q", of)).collect();
            Asker { asker: (*asker).to_owned(), questions }
        };
        let given = plugin.answer_many(asks.iter().map(ask).collect()).unwrap();
        let how = if askers { "many" } else { "one" };
        let said = |(asker, asked): &(&str, Vec<&str>)| -> Vec<Given> {
            asked.iter().map(|of| found(&format!("{how} {asker:?} {of:?}"))).collect()
        };
        assert_eq!(given, asks.iter().map(said).collect::<Vec<_>>());
        plugin.end().unwrap();
    }
}

/// A plug-in that names a load may answer an asker from what it read at its start. The engine does not yet keep that apart
/// from its own look at a standpoint that it answers itself, so it refuses that pairing, and only that one.
#[test]
fn a_plugin_that_names_a_load_may_not_give_an_asker_a_standpoint_that_the_engine_answers() {
    let load = json!({"command": ["true"]});
    let cases = [
        (Some(load.clone()), json!({"file": "view.txt"}), false),
        (Some(load), json!({"own": ["view", "A"]}), true),
        (None, json!({"file": "view.txt"}), true),
    ];
    for (load, standpoint, is_allowed) in cases {
        let scratch = Scratch::new();
        scratch.write("view.txt", "A sees x");
        let mut greeting = json!({"speaks": 3, "name": "program", "version": "1"});
        if let Some(load) = &load {
            greeting["load"] = load.clone();
        }
        let command = vec![
            env!("CARGO_BIN_EXE_test-plugin").into(),
            "standpoint".into(),
            greeting.to_string().into(),
            standpoint.to_string().into(),
        ];
        let case = format!("load {load:?}, standpoint {standpoint}");
        match run(&scratch, command, 1) {
            Ok(ends) => assert!(is_allowed && ends.iter().any(|(unit, _)| unit == "u"), "{case}: {ends:?}"),
            Err(error) => assert!(
                !is_allowed && error.to_string().contains("does not support that pairing yet"),
                "{case}: {error}"
            ),
        }
    }
}

#[test]
fn a_record_is_not_stated_anew_where_the_answer_of_its_asker_does_not_say_what_changes_it() {
    let scratch = Scratch::new();
    let (all, says) = (Cell::new("x y"), Cell::new(true));
    let made = |text: &str, by_asker, says| {
        let full = Full { answer: Some(Answer::Found(text.to_owned())), by_asker, ..full() };
        let rests_on = vec![Question::Made(())];
        Given::Full(if says { Full { rests_on, complete: Complete::Yes, ..full } } else { full })
    };
    let answer = |asker: Option<&str>, question: &Question| match (question, asker) {
        (Question::Own(kind, _), _) if kind == "view" => steady("the same"),
        (Question::Own(..), None) => made(all.get(), true, true),
        (Question::Own(..), Some(_)) => made("x", false, says.get()),
        _ => yes(question),
    };
    let run = |name: &str| done(name, vec![got(own("who gives", "C"), "x")]);
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }];
    let mut plugin = Closures::new(units, answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    all.set("x y z");
    for (says_it, asked) in [(false, 1), (false, 2), (true, 3), (true, 3)] {
        says.set(says_it);
        assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
        assert_eq!(asked_for_an_asker(&plugin), asked, "the two answers belong together only where both say it");
    }
}

/// `reads` comes to need `makes` by an edit after the units were listed: itself, by a unit that it needs, or because a unit
/// that it comes to need made that one. So both run side by side, and it sees the old result. The answer for all is asked
/// after both, and says the new one. Where the edit is undone at once, that shows only later. In one case the edit shows only
/// in another answer that depends on the asker, so what is found for all says nothing of it.
#[test]
fn the_answer_for_all_is_no_word_for_a_unit_that_ran_beside_what_it_needs() {
    let ways = ["itself", "by another", "made", "by asker"];
    for (way, is_undone) in ways.into_iter().flat_map(|way| [(way, false), (way, true)]) {
        let scratch = Scratch::new();
        scratch.write("def", "alone");
        let (result, edits, sees) = (Cell::new("old"), Cell::new(true), own("result", "makes"));
        let (is_needed, shows) = (|| scratch.read("def") == "needs", own("def", "reads"));
        let makes = || needs("makes", &["first"]);
        let answer = |asker: Option<&str>, asked: &Question| match asked {
            Question::Units(None) => {
                let needed: &[&str] = if is_needed() { &["makes"] } else { &[] };
                let reads: &[&str] = match way {
                    "itself" | "by asker" => needed,
                    "made" if is_needed() => &["other", "maker"],
                    _ => &["other"],
                };
                let other = needs("other", if way == "by another" { needed } else { &[] });
                let view = Some(own("view", "A"));
                let reads = Unit { standpoint: view, asker: Some("A".to_owned()), ..needs("reads", reads) };
                let maker = Unit { makes: true, ..unit("maker") };
                // `makes` waits for a unit that starts later than what `reads` waits for.
                let units = [other, unit("first"), reads].into_iter();
                value(json!(units.chain([if way == "made" { maker } else { makes() }]).collect::<Vec<_>>()))
            }
            Question::Units(Some(_)) => value(json!([makes()])),
            Question::Asks(of) if of == "reads" => {
                if edits.take() {
                    scratch.write("def", "needs");
                }
                value(json!({"asks": if way == "by asker" { vec![] } else { vec![file("def")] }}))
            }
            Question::Own(kind, _) if kind == "view" => steady("the same"),
            _ if *asked == shows => {
                let (answer, rests_on) = (Some(Answer::Found(scratch.read("def"))), vec![file("def")]);
                Given::Full(Full { answer, by_asker: asker.is_none(), rests_on, complete: Complete::Yes, ..full() })
            }
            Question::Own(..) => {
                let (answer, rests_on) = (Some(Answer::Found(result.get().to_owned())), vec![Question::Made(())]);
                Given::Full(Full { answer, by_asker: asker.is_none(), rests_on, complete: Complete::Yes, ..full() })
            }
            _ => yes(asked),
        };
        let run = |name: &str| {
            if name == "makes" {
                result.set("new");
                if is_undone {
                    scratch.write("def", "alone");
                }
            }
            if name != "reads" {
                return done(name, Vec::new());
            }
            let saw = if is_needed() { result.get() } else { "nothing" };
            scratch.write("seen", saw);
            let mut asked = if is_needed() { vec![got(sees.clone(), saw)] } else { Vec::new() };
            if way == "by asker" {
                asked.insert(0, got(shows.clone(), &scratch.read("def")));
            }
            with_path(done(name, asked), "text", "seen")
        };
        let mut plugin = Closures::new(Vec::new(), answer, run);
        let mut ends = drive(&mut scratch.engine(&mut plugin), &[], 1).unwrap();
        if is_undone {
            scratch.drive(&mut plugin);
            assert_eq!(scratch.read("seen"), "nothing");
            scratch.write("def", "needs");
            ends = scratch.drive(&mut plugin);
        }
        assert_eq!(scratch.read("seen"), "new", "{way}, undone {is_undone}: {ends:?}");
        let order: Vec<String> = plugin.started.borrow().iter().flatten().map(|one| one.unit.clone()).collect();
        let place = |name: &str| order.iter().position(|one| one == name).unwrap();
        assert!(place("reads") < place("makes"), "else it saw the new one at once: {order:?}");
    }
}

/// While `reads` runs, somebody edits what `makes` made, and puts it back. The answer for all is asked after that. The edit
/// comes right after `reads` was decided. A time of another clock than that of the file system can tell it from what `makes`
/// wrote only where a tick of that clock came in between, which here was so in about 94 of 100 attempts. So it is done many
/// times.
#[test]
fn the_answer_for_all_is_no_word_for_an_output_that_was_edited_and_put_back() {
    for (attempt, rests_on) in (0..250).flat_map(|attempt| {
        [Question::Output("makes".to_owned(), "text".to_owned()), file("made")].map(|rests_on| (attempt, rests_on))
    }) {
        let scratch = Scratch::new();
        let (sees, edits) = (own("sees", "makes"), Cell::new(true));
        let answer = |asker: Option<&str>, asked: &Question| match asked {
            Question::Own(kind, _) if kind == "view" => steady("the same"),
            Question::Own(..) => {
                let (answer, rests_on) = (Some(Answer::Found(scratch.read("made"))), vec![rests_on.clone()]);
                Given::Full(Full { answer, by_asker: asker.is_none(), rests_on, complete: Complete::Yes, ..full() })
            }
            _ => yes(asked),
        };
        let run = |name: &str| {
            if name == "makes" {
                scratch.write("made", "right");
                return with_path(done(name, Vec::new()), "text", "made");
            }
            let is_edited = edits.take();
            if is_edited {
                scratch.write("made", "wrong");
            }
            let saw = scratch.read("made");
            scratch.write("made", "right");
            scratch.write("seen", &saw);
            with_path(done(name, vec![got(sees.clone(), &saw)]), "text", "seen")
        };
        let reads =
            Unit { standpoint: Some(own("view", "A")), asker: Some("A".to_owned()), ..needs("reads", &["makes"]) };
        let mut plugin = Closures::new(vec![unit("makes"), reads], answer, run);
        scratch.drive(&mut plugin);
        assert_eq!(scratch.read("seen"), "wrong");
        let ends = scratch.drive(&mut plugin);
        assert_eq!(scratch.read("seen"), "right", "attempt {attempt}, {rests_on:?}: {ends:?}");
        assert_eq!(scratch.drive(&mut plugin)["reads"], KEPT, "attempt {attempt}, {rests_on:?}");
    }
}

#[test]
fn an_older_record_whose_questions_no_newer_one_has_is_found_for_an_asker() {
    let scratch = Scratch::new();
    let way = Cell::new("left");
    let answer = |asker: Option<&str>, question: &Question| match (question, asker) {
        (Question::Own(..), None) => by_asker(),
        (Question::Own(_, of), Some(_)) => found(if of == "way" { way.get() } else { "x" }),
        _ => yes(question),
    };
    let run = |name: &str| done(name, vec![got(own("q", "way"), way.get()), got(own("q", way.get()), "x")]);
    let mut plugin = Closures::new(vec![asker("u", "A")], answer, run);
    scratch.drive(&mut plugin);
    way.set("right");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &own("q", "way")));
    way.set("left");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "only the older record asks what is on the left");
}

#[test]
fn units_whose_records_no_one_can_use_do_not_run_once_for_each_level() {
    for (makes_a_name, most) in [(false, 1), (true, 2)] {
        let scratch = Scratch::new();
        scratch.write("data/first", "");
        let names: Vec<String> = (0..8).map(|level| format!("s{level}")).collect();
        let units = names.iter().enumerate().map(|(level, name)| match level {
            0 => unit(name),
            _ => needs(name, &[&names[level - 1]]),
        });
        let run = |name: &str| {
            let path = format!("data/{name}");
            scratch.write(&path, name);
            let mut ran = with_path(done(name, vec![Asked::Alone(Question::Dir(String::new()))]), "text", &path);
            // The listing of the root is another one for all that ran before this.
            if makes_a_name && name == "s7" {
                scratch.write("new", "");
            }
            ran.complete = Complete::No("a reason".into());
            ran
        };
        let mut plugin = Closures::new(units.collect(), |_, asked| yes(asked), run);
        for _ in 0..2 {
            plugin.started.borrow_mut().clear();
            assert!(scratch.drive(&mut plugin).values().all(End::is_good));
            let started: Vec<String> = plugin.started.borrow().iter().flatten().map(|unit| unit.unit.clone()).collect();
            for name in &names {
                let count = started.iter().filter(|one| *one == name).count();
                assert!((1..=most).contains(&count), "{name} ran {count} times: {started:?}");
            }
        }
    }
}

#[test]
fn a_check_asks_for_the_units_before_anything_else() {
    let scratch = Scratch::new();
    let question = own("text", "in");
    let listed = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| {
        listed.set(listed.get() || matches!(asked, Question::Units(None)));
        match asked {
            _ if *asked != question => yes(asked),
            // It learns from its units what this is.
            _ if listed.get() => layer("1", &[]),
            _ => Given::Answer(Answer::Unknown),
        }
    };
    let run = |name: &str| done(name, vec![got(question.clone(), "1")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    listed.set(false);
    assert_eq!(scratch.engine(&mut plugin).check().unwrap(), (1, Vec::new()));
}

#[test]
fn two_units_that_never_settle_end_the_run() {
    let scratch = Scratch::new();
    let count = |name: &str| fs::read_to_string(scratch.path(name)).map_or(0, |text| text.parse::<u32>().unwrap());
    let runs = Cell::new(0);
    let run = |name: &str| {
        runs.set(runs.get() + 1);
        assert!(runs.get() < 20, "they run for ever");
        let other = if name == "a" { "b" } else { "a" };
        scratch.write(name, &(count(other) + 1).to_string());
        with_path(done(name, vec![Asked::Alone(file(other))]), "text", name)
    };
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), run);
    // One after the other, and then both at once.
    for takes in [1, 1, 1, 2, 2, 2] {
        plugin.takes = takes;
        runs.set(0);
        let ends = scratch.drive(&mut plugin);
        assert!(runs.get() <= 4 && ends.values().all(End::is_good), "each at most twice: {} {ends:?}", runs.get());
    }
}

/// `reads` was kept, and then ran at the same time as a unit that nobody knew when the run began. It goes back after each of
/// the two. After the first it starts, and after the second it stays, since it ran: the next run starts it.
#[test]
fn a_unit_goes_back_after_it_was_kept_and_again_after_it_ran() {
    let scratch = Scratch::new();
    scratch.write("d/first", "");
    scratch.write("list", "reads");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => {
            // `late` waits for `early`, so that `reads` is decided before it.
            let one = |name| if name == "late" { needs(name, &["early"]) } else { unit(name) };
            value(json!(scratch.read("list").split(' ').map(one).collect::<Vec<_>>()))
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        if name == "reads" {
            scratch.write("seen", &names(&scratch.path("d")).join(" "));
            return with_path(done(name, vec![Asked::Alone(Question::Dir("d".to_owned()))]), "text", "seen");
        }
        if name == "early" {
            scratch.write("list", "reads early late");
        }
        scratch.write(&format!("d/{name}"), "");
        with_path(done(name, Vec::new()), "text", &format!("d/{name}"))
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("list", "reads early");
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    assert_eq!(scratch.read("seen"), "early first", "{ends:?}");
    let started: Vec<String> = plugin.started.borrow().iter().flatten().map(|one| one.unit.clone()).collect();
    assert_eq!(started, ["reads", "early", "reads", "late"]);
    assert_eq!(later.keys().collect::<Vec<_>>(), ["reads"], "{ends:?}");
    the_next_run_starts(&scratch, &mut plugin, "reads", &later["reads"]);
    assert_eq!(scratch.read("seen"), "early first late");
}

/// Units that another one makes: `maker` makes one for each word in `list`.
fn made_units(scratch: &Scratch) -> Closures<'_> {
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(_)) => value(json!(scratch.read("made").split(' ').map(unit).collect::<Vec<_>>())),
        _ => yes(asked),
    };
    let run = |name: &str| {
        if name != "maker" {
            return done(name, Vec::new());
        }
        scratch.write("made", &scratch.read("list"));
        with_path(done(name, Vec::new()), "text", "made")
    };
    Closures::new(vec![Unit { makes: true, ..unit("maker") }, unit("other")], answer, run)
}

#[test]
fn a_unit_that_another_one_makes_can_be_asked_for_and_checked() {
    let scratch = Scratch::new();
    scratch.write("list", "one two");
    let mut plugin = made_units(&scratch);
    let ends = drive(&mut scratch.engine(&mut plugin), &["two".to_owned()], 1).unwrap();
    assert_eq!(ends.keys().map(String::as_str).collect::<Vec<_>>(), ["maker", "one", "two"]);
    let error = drive(&mut scratch.engine(&mut plugin), &["three".to_owned()], 1).unwrap_err();
    assert_eq!(error.to_string(), "there is no unit three");
    scratch.drive(&mut plugin);
    assert_eq!(rerun(&mut scratch.engine(&mut plugin), &[], 10, 1).unwrap(), (4, Vec::new()));
    // The maker did not say that it reads the list, so it is kept, and then makes others.
    scratch.write("list", "one");
    let (count, differ) = rerun(&mut scratch.engine(&mut plugin), &[], 10, 1).unwrap();
    assert_eq!((count, differ.len(), differ[0].unit.as_str()), (3, 1, "maker"), "`two` is gone");
}

#[test]
fn a_check_compares_no_answer_that_it_did_not_ask_for() {
    let scratch = Scratch::new();
    for name in ["d/a", "d/b"] {
        scratch.write(name, "1");
    }
    std::thread::sleep(Duration::from_millis(60));
    let is_layered = Cell::new(false);
    let words = |name: &str| own("words", name);
    // One answer over those for each file of a directory, which have a layer only later.
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(kind, of) if kind == "words" => {
            let text = fs::read_to_string(scratch.path(of)).unwrap_or_default();
            if is_layered.get() { layer(&text, &[file(of)]) } else { found(&text) }
        }
        Question::Own(..) => {
            let files = names(&scratch.path("d")).into_iter().map(|name| words(&format!("d/{name}")));
            let rests_on: Vec<Question> = std::iter::once(Question::Dir("d".to_owned())).chain(files).collect();
            layer(&rests_on.len().to_string(), &rests_on)
        }
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![got(own("all", "d"), &names(&scratch.path("d")).len().to_string())]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    is_layered.set(true);
    fs::remove_file(scratch.path("d/b")).unwrap();
    std::thread::sleep(Duration::from_millis(60));
    let (_, differences) = scratch.engine(&mut plugin).check().unwrap();
    assert_eq!(differences, [], "each answer is the same");
}

/// The host runs `makes` while it asks about `sees`. The plug-in answers for all, then that unit ends, and then it answers
/// what that rests on.
#[test]
fn a_layer_over_what_units_make_while_a_host_runs_one() {
    for others_run in [false, true] {
        let scratch = Scratch::new();
        let now = Cell::new("1");
        let (all, graph) = (own("all", "C"), own("graph", ""));
        let answer = |_: Option<&str>, asked: &Question| {
            if *asked == all {
                let answer = layer(now.get(), std::slice::from_ref(&graph));
                now.set("2");
                answer
            } else if *asked == graph {
                layer(now.get(), &[Question::Made(())])
            } else {
                yes(asked)
            }
        };
        let mut plugin = Closures::new(Vec::new(), answer, |name| done(name, Vec::new()));
        let mut engine = scratch.engine(&mut plugin);
        engine.others_run(others_run);
        let sees = Unit { standpoint: Some(all.clone()), ..asker("sees", "A") };
        engine.hold(&[sees]).unwrap();
        let (_, wrong) = engine.check().unwrap();
        assert_eq!(wrong.len(), usize::from(!others_run), "the old answer is not kept over the new graph: {wrong:?}");
    }
}

#[test]
fn an_answer_that_says_wrongly_that_only_units_change_it() {
    for (says, end) in [(true, "kept"), (false, "ran")] {
        let scratch = Scratch::new();
        let (all, view) = (Cell::new("1"), Cell::new("1"));
        let made = |text: &str, by_asker| {
            let full = Full { answer: Some(Answer::Found(text.to_owned())), by_asker, ..full() };
            let rests_on = vec![Question::Made(())];
            Given::Full(if says { Full { rests_on, complete: Complete::Yes, ..full } } else { full })
        };
        let answer = |asker: Option<&str>, question: &Question| match (question, asker) {
            (Question::Own(kind, _), _) if kind == "view" => steady("the same"),
            (Question::Own(..), None) => made(all.get(), true),
            (Question::Own(..), Some(_)) => made(view.get(), false),
            _ => yes(question),
        };
        let run = |name: &str| {
            let saw = view.get();
            // A person edits a file that both answers are read from, while the record waits to be written.
            all.set("2");
            view.set("2");
            done(name, vec![got(own("who gives", "C"), saw)])
        };
        let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }];
        let mut plugin = Closures::new(units, answer, run);
        scratch.drive(&mut plugin);
        let ended = &scratch.drive(&mut plugin)["u"];
        assert_eq!(if *ended == KEPT { "kept" } else { "ran" }, end, "left out it only costs a question: {ended:?}");
    }
}

#[test]
fn an_answer_is_asked_anew_and_compared_where_it_says_that_nothing_changed() {
    let rests: [(&str, Option<Vec<Question>>, bool); 5] = [
        ("only units change it", Some(vec![Question::Made(())]), true),
        ("another file", Some(vec![file("other")]), true),
        ("nothing at all", Some(Vec::new()), true),
        ("the file that it reads", Some(vec![file("read")]), false),
        ("it does not say", None, false),
    ];
    for (says, rests_on, is_found) in rests {
        let scratch = Scratch::new();
        for name in ["read", "other"] {
            scratch.write(name, "1");
        }
        std::thread::sleep(Duration::from_millis(60));
        let question = own("text", "read");
        let answer = |asker: Option<&str>, asked: &Question| match (asked, &rests_on) {
            (asked, _) if *asked != question => yes(asked),
            _ if asker.is_none() => by_asker(),
            (_, None) => found(&scratch.read("read")),
            (_, Some(rests_on)) => layer(&scratch.read("read"), rests_on),
        };
        let run = |name: &str| done(name, vec![got(question.clone(), &scratch.read("read"))]);
        let mut plugin = Closures::new(vec![asker("u", "A")], answer, run);
        scratch.drive(&mut plugin);
        let mut engine = scratch.engine(&mut plugin);
        status(&mut engine, &[]).unwrap();
        let asked = engine.asked();
        assert_eq!(asked.iter().collect::<Vec<_>>(), [&(Some("A".to_owned()), question.clone())]);
        let before = engine.anew(&asked).unwrap();
        let moment = Moment::now(engine.store().tick().unwrap());
        engine.anew(&asked).unwrap();
        assert_eq!(engine.unsaid(&before, moment), [], "{says}: nothing changed yet");
        scratch.write("read", "2");
        engine.anew(&asked).unwrap();
        let found = engine.unsaid(&before, moment);
        let texts = |one: &incremental::today::Difference| (one.kept.clone(), one.now.clone());
        let (one, two) = (Answer::Found("1".to_owned()), Answer::Found("2".to_owned()));
        let expected = if is_found { vec![(one, two)] } else { Vec::new() };
        assert_eq!(found.iter().map(texts).collect::<Vec<_>>(), expected, "{says}");
    }
}

/// The layers only save time, so somebody can remove them at any moment, also with their directory.
#[test]
fn a_run_during_which_the_layers_are_removed_ends_well() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let layers = scratch.store_dir().join("layers");
    let run = |name: &str| {
        fs::remove_dir_all(&layers).unwrap();
        done(name, vec![Asked::Alone(file("in"))])
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(names(&layers).len(), 1);
}
