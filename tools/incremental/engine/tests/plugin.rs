//! The messages, the order of the runs, and the files in the store.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::message::{Answer, Asked, Before, Ended, Full, Given, Question, Unit, Verdict, Why};
use incremental::plugin::{Plugin, Program};
use incremental::store::{Maker, Store};
use incremental::world::World;
use serde_json::{Value, json};
use std::cell::Cell;
use std::ffi::OsString;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::PathBuf;

const TOY: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/examples/toy.py");

/// A plug-in in Python, with this text after its first lines. `say` writes a line, and `ask` reads one.
fn python(scratch: &Scratch, greeting: Value, text: &str) -> Vec<OsString> {
    let path = scratch.store_dir().with_file_name("plugin.py");
    let head = format!(
        "#!/usr/bin/env python3\nimport json, os, pathlib, sys, threading, time\nlock = threading.Lock()\n\
         def say(reply):\n    with lock:\n        print(json.dumps(reply), flush=True)\n\
         def ask():\n    line = sys.stdin.readline()\n    return json.loads(line) if line else sys.exit()\n\
         say({{'plugin': json.loads('''{greeting}''')}})\n"
    );
    fs::write(&path, head + text).unwrap();
    fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
    vec![path.into()]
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
    let toy = || run(&scratch, vec![TOY.into()], 4).unwrap();
    let text = || own("line", "1");
    scratch.write("lines.txt", "one\ntwo\n");
    assert!(toy().iter().all(|(_, end)| *end == End::Ran(Why::NoRecord, None)));
    assert!(toy().iter().all(|(_, end)| *end == End::Kept));
    scratch.write("lines.txt", "ONE\ntwo\n");
    let ends = toy();
    assert_eq!(ends[0], ("count".to_owned(), End::Kept), "upper.txt came out equal");
    assert!(ran_for(&ends[1].1, &text()) && ran_for(&ends[2].1, &file("lines.txt")), "{ends:?}");
    scratch.write("lines.txt", "ONE\ntwo\nthree\n");
    let ends = toy();
    assert!(ran_for(&ends[0].1, &Question::Output("upper".to_owned(), "text".to_owned())), "{ends:?}");
    assert_eq!(ends[1], ("first".to_owned(), End::Kept));
    scratch.write("lines.txt", "");
    assert!(matches!(&toy()[1].1, End::Failed(_, word) if word == "lines.txt has no line"));
}

/// Four units, `d` after `a`. Each run waits for a file that another run writes, so that only runs side by side end.
const SIDE_BY_SIDE: &str = "
UNITS = [{'unit': 'a'}, {'unit': 'b'}, {'unit': 'c'}, {'unit': 'd', 'needs': ['a']}]
names = []
def name(question):
    return names[question] if isinstance(question, int) else question
def answer(question):
    kind, of = next(iter(name(question).items()))
    return {'value': UNITS} if kind == 'units' else 'yes' if kind == 'may_keep' else {'value': {}}
def work(run):
    unit = run['units'][0]['unit']
    waits_for = {'a': 'b', 'b': 'a', 'c': 'd'}.get(unit)
    pathlib.Path(unit).write_text(unit)
    until = time.time() + 20
    while waits_for and not os.path.exists(waits_for) and time.time() < until:
        time.sleep(0.002)
    ended = 'done' if not waits_for or os.path.exists(waits_for) else 'failed'
    say({'ran': {'unit': unit, 'ended': ended, 'asked': [2, 0], 'complete': True}})
    say({'done': run['id']})
say({'names': [{'file': 'x'}, {'own': ['k', 'v']}]})
say({'facts': [[1, 'one'], {'variable': 'PATH'}]})
say({'facts': [[0, False]]})
while True:
    request = ask()
    if 'names' in request:
        names += request['names']
    elif 'answer' in request:
        assert all(isinstance(question, int) for question in request['answer']['questions'])
        say({'answers': [answer(question) for question in request['answer']['questions']]})
    else:
        threading.Thread(target=work, args=[request['run']]).start()
";

#[test]
fn several_requests_are_open_at_once_and_a_unit_that_ends_frees_what_needs_it() {
    let scratch = Scratch::new();
    let plugin =
        python(&scratch, json!({"speaks": 2, "name": "p", "version": "1", "takes": 3, "numbers": true}), SIDE_BY_SIDE);
    let ends = run(&scratch, plugin, 3).unwrap();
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
fn a_unit_that_takes_too_long_fails_and_the_others_go_on() {
    let scratch = Scratch::new();
    let text = "
UNITS = [{'unit': 'slow', 'time_ms': 300}, {'unit': 'quick'}, {'unit': 'beside'}]
def answer(question):
    kind = next(iter(question))
    return {'value': UNITS} if kind == 'units' else 'yes' if kind == 'may_keep' else {'value': {}}
def work(run):
    unit = run['units'][0]['unit']
    if unit == 'slow' or unit == 'beside' and not os.path.exists('second'):
        pathlib.Path('second').write_text('')
        time.sleep(60)
    say({'ran': {'unit': unit, 'ended': 'done', 'complete': True}})
    say({'done': run['id']})
while True:
    request = ask()
    if 'answer' in request:
        say({'answers': [answer(question) for question in request['answer']['questions']]})
    else:
        threading.Thread(target=work, args=[request['run']], daemon=True).start()
";
    let plugin = python(&scratch, json!({"speaks": 2, "name": "p", "version": "1", "takes": 3}), text);
    let ends = run(&scratch, plugin, 3).unwrap();
    assert!(ends[0].1.is_good() && ends[1].1.is_good(), "{ends:?}");
    assert!(matches!(&ends[2].1, End::Failed(_, word) if word.contains("300 ms")), "{ends:?}");
}

#[test]
fn a_plugin_that_breaks_the_messages_ends_the_engine_with_its_name() {
    let greeting = || json!({"speaks": 2, "name": "broken", "version": "1"});
    let one = |reply: &str| {
        let scratch = Scratch::new();
        let command =
            python(&scratch, greeting(), &format!("while True:\n    ask()\n    say(json.loads('''{reply}'''))\n"));
        run(&scratch, command, 1).unwrap_err().to_string()
    };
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
        (r#"{"failed": "a reason"}"#, "a reason"),
        (r#"{"done": 7}"#, "no request"),
    ] {
        let error = one(reply);
        assert!(error.contains(words), "{reply}: {error}");
    }
    let scratch = Scratch::new();
    let error =
        run(&scratch, python(&scratch, json!({"speaks": 1, "name": "old", "version": "1"}), ""), 1).unwrap_err();
    assert!(error.to_string().contains("speaks version 1"), "{error}");
    let error = run(&scratch, python(&scratch, greeting(), "ask()\n"), 1).unwrap_err();
    assert!(error.to_string().contains("broken: it ended before"), "{error}");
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
                Given::Full(Full { value, file, rests_on: vec![file_of(&path)], complete: Yes, ..full() })
            }
            _ => Given::First { first: vec![own("package", "a"), own("package", "b")] },
        }
    };
    use incremental::message::Complete::Yes;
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

#[test]
fn a_standpoint_spares_the_questions_of_an_asker() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    let (all, view) = (Cell::new("x y"), Cell::new("x"));
    let answer = |asker: Option<&str>, question: &Question| match (question, asker) {
        (Question::Own(kind, _), _) if kind == "view" => found(view.get()),
        (Question::Own(..), None) => {
            Given::Full(Full { answer: Some(Answer::Found(all.get().to_owned())), by_asker: true, ..full() })
        }
        (Question::Own(..), Some(_)) => found(view.get()),
        _ => yes(question),
    };
    let question = own("who gives", "C");
    let run = |name: &str| done(name, vec![got(question.clone(), view.get()), Asked::Alone(file("a"))]);
    let units = vec![Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") }];
    let mut plugin = Closures::new(units, answer, run);
    let of_asker = |plugin: &Closures| plugin.asked.borrow().iter().filter(|(asker, _)| asker.is_some()).count();
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(of_asker(&plugin), 0, "the standpoint and the answer for all are the same");
    all.set("x y z");
    assert_eq!(scratch.drive(&mut plugin)["u"], End::Kept);
    assert_eq!(of_asker(&plugin), 1, "the answer for all changed, and the one for the asker did not");
    view.set("x z");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &question));
    assert_eq!(of_asker(&plugin), 2);
}

#[test]
fn a_reason_has_the_text_of_both_answers() {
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
    assert_eq!((then_text.as_deref(), now_text.as_deref()), (Some("1 lines"), Some("2 lines")));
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
    let text = "
UNITS = [{'unit': name, **({'beside': 1} if name == 'alone' else {})} for name in ['a', 'alone', 'b', 'c']]
running = 0
def answer(question):
    kind = next(iter(question))
    return {'value': UNITS} if kind == 'units' else 'yes' if kind == 'may_keep' else {'value': {}}
def work(run):
    global running
    unit = run['units'][0]['unit']
    with lock:
        running += 1
        count = running
    time.sleep(0.05)
    with lock:
        most = max(count, running)
        running -= 1
    say({'ran': {'unit': unit, 'ended': 'done', 'outputs': {'most': {'text': str(most)}}, 'complete': True}})
    say({'done': run['id']})
while True:
    request = ask()
    if 'answer' in request:
        say({'answers': [answer(question) for question in request['answer']['questions']]})
    else:
        threading.Thread(target=work, args=[request['run']]).start()
";
    let plugin = python(&scratch, json!({"speaks": 2, "name": "p", "version": "1", "takes": 8}), text);
    run(&scratch, plugin, 8).unwrap();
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
        incremental::host::serve(&mut engine, said.as_bytes(), &mut heard).unwrap();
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
    let ran = json!({"ran": {"unit": "u", "ended": "done", "outputs": {"o": {"path": "out"}}, "shared": ["s"], "complete": true}});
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
    let paths: [PathBuf; 2] = [records.join(&names(&records)[0]), scratch.store_dir().join("layers")];
    let refused = |store: &Store, layers: usize| store.refused.len() + layers;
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
            assert_eq!(refused(&store, 0), 1);
            assert!(if kind == 0 { store.records("u").is_empty() } else { layers.is_empty() });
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
