//! A version of a plug-in hears or checks something that an earlier one could miss. Each unit that this can have touched
//! starts once more, and no other one.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::ability::{ABILITIES, Ability, Sign};
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::message::{
    Answer, Asked, Complete, Full, Given, Observer, Output, Question, Ran, Seen, Unit, Used, Why,
};
use incremental::plugin::Program;
use incremental::reason::NotUsed;
use incremental::store::{LOOKED_AT, Maker, Store};
use incremental::world::World;
use serde_json::json;
use std::collections::BTreeMap;
use std::fs;
use std::sync::Mutex;
use std::time::Duration;

/// What the engine said since the last call. The tests of this program take turns.
fn told() -> Vec<String> {
    static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());
    incremental::aside::tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    std::mem::take(&mut TOLD.lock().unwrap())
}

static TURN: Mutex<()> = Mutex::new(());

fn sign(asked: &str, has: &str, answered: &str) -> Sign {
    Sign { asked: asked.to_owned(), has: has.to_owned(), answered: answered.to_owned() }
}

fn lacks(name: &str) -> String {
    format!("an earlier version could miss what {name} finds")
}

fn ability(name: &str, concerns: &[Sign]) -> Ability {
    Ability { name: name.to_owned(), lacks: lacks(name), concerns: concerns.to_vec(), observed_by: None }
}

const UNITS: [&str; 4] = ["opened", "looked", "listed", "asked nothing"];

/// The version stays and the plug-in learns to name one more input of its unit. The list of inputs that the version before gave is kept
/// for a next run, and the run that the ability starts must not take it: its record would lack that input for good.
#[test]
fn a_list_of_inputs_from_before_an_ability_is_asked_anew() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let root = scratch.path("");
    let asks = Question::Asks("one".into());
    let plugin = |knows_b: bool| {
        let names: &[&str] = if knows_b { &["a", "b"] } else { &["a"] };
        let asks: Vec<_> = names.iter().map(|name| file(name)).collect();
        let answer = move |_: Option<&str>, question: &Question| match question {
            Question::Asks(_) => Given::Full(Full {
                value: Some(json!({"asks": asks, "complete": true})),
                rests_on: vec![file("recipe")],
                complete: Complete::Yes,
                ..full()
            }),
            _ => yes(question),
        };
        let root = root.clone();
        let run = move |name: &str| {
            let text = ["a", "b"].map(|name| fs::read_to_string(root.join(name)).unwrap()).concat();
            let outputs = BTreeMap::from([("text".to_owned(), Output::Text(text))]);
            Ran { complete: Complete::Unsaid, outputs, ..done(name, vec![]) }
        };
        let mut plugin = Closures::new(vec![unit("one")], answer, run);
        plugin.abilities = if knows_b { vec![ability("b", &[Sign::default()])] } else { Vec::new() };
        plugin
    };
    for name in ["a", "b", "recipe"] {
        scratch.write(name, "1");
    }
    std::thread::sleep(Duration::from_millis(30)); // so that an answer that rests on them is kept
    let mut before = plugin(false);
    scratch.drive(&mut before);
    assert_eq!(before.times(&asks), 1);
    let mut same = plugin(false);
    assert_eq!(scratch.drive(&mut same)["one"], KEPT);
    assert_eq!(same.times(&asks), 0, "UNKNOWN: no list is kept from run to run, so this shows nothing");

    let mut after = plugin(true);
    assert!(matches!(scratch.drive(&mut after)["one"], End::Ran(..)));
    assert_eq!(after.times(&asks), 1, "the list of the version before was taken");
    // Only once.
    let mut again = plugin(true);
    assert_eq!(scratch.drive(&mut again)["one"], KEPT);
    assert_eq!(again.times(&asks), 0);
    scratch.write("b", "2");
    let ends = scratch.drive(&mut plugin(true));
    assert!(matches!(ends["one"], End::Ran(..)), "WRONG KEEP: {ends:?}");
    // Two checkouts with one store, one with each: neither takes the other's list.
    for knows_b in [false, true] {
        let mut one = plugin(knows_b);
        scratch.drive(&mut one);
        assert_eq!(one.times(&asks), 1, "knows b: {knows_b}");
    }
}

/// Each unit asks one question of its own or none, whose answer stays the same.
fn plugin(abilities: &[Ability]) -> Closures<'static> {
    let asked = |unit: &str| match unit {
        "opened" => Some((own("opens", "it"), "to read: yes")),
        "looked" => Some((own("opens", "nothing"), "to read: error 2")),
        "listed" => Some((own("used", r#"{"programs": ["cat"]}"#), "yes")),
        _ => None,
    };
    let answer = move |_: Option<&str>, question: &Question| {
        let known = UNITS.iter().filter_map(|unit| asked(unit)).find(|(one, _)| one == question);
        known.map_or_else(|| yes(question), |(_, text)| found(text))
    };
    let run =
        move |name: &str| done(name, asked(name).map(|(question, text)| got(question, text)).into_iter().collect());
    let mut plugin = Closures::new(UNITS.map(unit).into(), answer, run);
    plugin.abilities = abilities.to_vec();
    plugin
}

/// The units that ran, all for the same reason, which this gives too.
fn ran(ends: &BTreeMap<String, End>) -> (Vec<&str>, Option<Why>) {
    let ran = ends.iter().filter_map(|(unit, end)| match end {
        End::Ran(why, _) => Some((unit.as_str(), why.clone())),
        end => {
            assert_eq!(*end, KEPT, "{unit}");
            None
        }
    });
    let (units, whys): (Vec<_>, Vec<_>) = ran.unzip();
    assert!(whys.windows(2).all(|two| two[0] == two[1]), "{whys:?}");
    (units, whys.into_iter().next())
}

#[test]
fn a_unit_starts_once_more_where_an_earlier_version_could_miss_something_of_it() {
    let _turn = TURN.lock();
    let own_opens = r#"{"own":["opens","#;
    let cases: [(&[Sign], &[&str]); 8] = [
        (&[sign(own_opens, "", "to read: yes")], &["opened"]),
        (&[sign(own_opens, "", "")], &["looked", "opened"]),
        (&[sign(own_opens, "\"nothing\"", "")], &["looked"]),
        (&[sign(r#"{"own":["used","#, r#"\"programs\": [\""#, "")], &["listed"]),
        (&[sign("", "\"nothing\"", ""), sign("", "", "to read: yes")], &["looked", "opened"]),
        (&[sign(r#"{"file":"#, "", "")], &[]),
        (&[], &[]),
        (&[Sign::default()], &["asked nothing", "listed", "looked", "opened"]),
    ];
    for (concerns, wanted) in cases {
        let scratch = Scratch::new();
        assert_eq!(ran(&scratch.drive(&mut plugin(&[]))).0.len(), UNITS.len());
        told();
        let one = [ability("one", concerns)];
        let ends = scratch.drive(&mut plugin(&one));
        let (units, why) = ran(&ends);
        assert_eq!(units, wanted, "{concerns:?}");
        let line = match wanted.len() {
            0 => vec![],
            1 => vec![format!("1 unit started once more: {}", lacks("one"))],
            many => vec![format!("{many} units started once more: {}", lacks("one"))],
        };
        assert_eq!(told(), line, "one line for all of them");
        if let Some(why) = why {
            let Why::Excluded(why) = why else { panic!("{why:?}") };
            assert_eq!((why.kind, why.why), (NotUsed::Version, lacks("one")));
        }
        // The new record says that it was made with it. The others stay as they are.
        let store = scratch.store();
        for unit in UNITS {
            let names = store.records(unit)[0].maker.by.get(ABILITIES).cloned();
            assert_eq!(names, wanted.contains(&unit).then(|| "one".to_owned()), "{unit}");
        }
        assert_eq!((ran(&scratch.drive(&mut plugin(&one))).0, told()), (vec![], vec![]), "each starts once");
        // Another one comes later. A record has what it was made with, and lacks the new one alone.
        let two = [ability("two", &[sign(own_opens, "", "to read: yes")]), one[0].clone()];
        let (ends, told) = (scratch.drive(&mut plugin(&two)), told());
        assert_eq!(ran(&ends).0, ["opened"]);
        assert_eq!(told, [format!("1 unit started once more: {}", lacks("two"))]);
        assert_eq!(scratch.store().records("opened")[0].maker.by[ABILITIES], "one two");
        // A version that has none of them asks for none.
        assert_eq!(ran(&scratch.drive(&mut plugin(&[]))).0, Vec::<&str>::new());
    }
}

/// One that says by whom the run was observed concerns no other run. The runs here are all of a plug-in that vouches for them.
#[test]
fn an_ability_of_one_observer_concerns_no_run_that_another_one_observed() {
    let _turn = TURN.lock();
    for (observed_by, count) in [(Observer::Engine, 0), (Observer::User, 0), (Observer::PlugIn, UNITS.len())] {
        let scratch = Scratch::new();
        scratch.drive(&mut plugin(&[]));
        let one = Ability { observed_by: Some(observed_by), ..ability("one", &[Sign::default()]) };
        assert_eq!(ran(&scratch.drive(&mut plugin(&[one]))).0.len(), count, "{observed_by:?}");
    }
    told();
}

/// Nothing of another version is used, whatever it could miss. That is no start for an ability, and the run says nothing of
/// one.
#[test]
fn a_start_for_another_version_is_none_for_an_ability() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    scratch.drive(&mut plugin(&[]));
    told();
    let mut plugin = plugin(&[ability("one", &[Sign::default()])]);
    plugin.version = "another";
    assert_eq!(ran(&scratch.drive(&mut plugin)).0.len(), UNITS.len());
    assert_eq!(told(), Vec::<String>::new());
}

/// A status says the same as the run, and nothing of how many there are.
#[test]
fn a_status_says_which_unit_starts_once_more() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    scratch.drive(&mut plugin(&[]));
    told();
    let mut plugin = plugin(&[ability("one", &[sign(r#"{"own":["opens","#, "", "to read: yes")])]);
    let now = incremental::drive::status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    let would_run: Vec<_> = now.iter().filter(|(_, now)| !matches!(now, incremental::drive::Now::Holds(_))).collect();
    assert!(matches!(&would_run[..], [(unit, _)] if *unit == "opened"), "{would_run:?}");
    assert!(format!("{:?}", would_run[0].1).contains(&lacks("one")), "{would_run:?}");
    assert_eq!(told(), Vec::<String>::new());
}

#[test]
fn two_abilities_of_one_name_and_a_name_that_is_none_are_refused() {
    for (names, word) in
        [(["one", "one"], "the ability one is named twice"), (["one", "a b"], "has a space"), (["", "b"], "empty")]
    {
        let scratch = Scratch::new();
        let mut plugin = plugin(&names.map(|name| ability(name, &[])));
        let engine = Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), Maker::default());
        let error = engine.err().map(|error| error.to_string());
        assert!(error.as_ref().is_some_and(|error| error.contains(word)), "{names:?}: {error:?}");
    }
}

/// A plug-in that is a program names them in its first line.
#[test]
fn a_program_names_its_abilities_in_its_first_line() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let run = |abilities: Option<serde_json::Value>| {
        let mut greeting = json!({"speaks": 3, "name": "program", "version": "1"});
        if let Some(abilities) = abilities {
            greeting["abilities"] = abilities;
        }
        let command =
            [program_at(env!("CARGO_BIN_EXE_test-plugin")).to_owned(), "one".to_owned(), greeting.to_string()];
        let mut plugin = Program::start(command.map(Into::into).into(), scratch.path("")).unwrap();
        let world = World::new(scratch.path(""));
        let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
        let ends = drive(&mut engine, &[], 1).unwrap();
        drop(engine);
        plugin.end().unwrap();
        ran(&ends).0.len()
    };
    let units = run(None);
    assert!(units > 0);
    assert_eq!(run(None), 0);
    let all = json!([{"name": "one", "lacks": "an earlier version could miss it", "concerns": [{"asked": ""}]}]);
    assert_eq!((run(Some(all.clone())), run(Some(all))), (units, 0));
    told();
}

/// What was asked and answered only counts together: one question that fits, and the answer of another one.
#[test]
fn the_answer_counts_only_for_the_question_that_fits() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let two = || vec![got(own("opens", "it"), "error"), got(own("other", "it"), "to read: yes")];
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => {
            let known = two().into_iter().find_map(|one| match one {
                Asked::Got(question, Answer::Found(text)) if question == *asked => Some(text),
                _ => None,
            });
            found(&known.unwrap())
        }
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("both")], answer, |name| done(name, two()));
    scratch.drive(&mut plugin);
    plugin.abilities = vec![ability("one", &[sign(r#"{"own":["opens","#, "", "to read: yes")])];
    assert_eq!(scratch.drive(&mut plugin)["both"], KEPT);
    plugin.abilities = vec![ability("one", &[sign(r#"{"own":["other","#, "", "to read: yes")])];
    assert!(matches!(scratch.drive(&mut plugin)["both"], End::Ran(Why::Excluded(_), _)));
    told();
}

/// A unit that sees this in part. `maker` comes before it, which has an output and gives lists their names.
fn sees(name: &str, list: &[Seen]) -> Unit {
    Unit { sees: Some(list.to_vec()), ..needs(name, &["maker"]) }
}

fn with_answer(question: Question) -> Seen {
    Seen::Got(question, Answer::Found("to read: yes".to_owned()))
}

/// Each unit that sees something in part says that it used one key, and no two answers differ under any. So such a unit is kept
/// whatever its list has, and only an ability starts it once more.
fn seeing(units: Vec<Unit>) -> Closures<'static> {
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => found("to read: yes"),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        match name {
            "maker" => drop(ran.outputs.insert("names".to_owned(), Output::Text("1".to_owned()))),
            // It sees nothing in part, so it can have used nothing of that.
            "blind" => {}
            _ => ran.used = Some(Used { keys: vec![(vec![1], vec![1])], list: false }),
        }
        ran
    };
    let mut plugin = Closures::new(units, answer, run);
    plugin.differs = Box::new(|_| Some(Vec::new()));
    plugin
}

/// What a unit sees in part is in no question of its record, and counts as one: however its list has it, and where the run saw it
/// and the unit does not see it any more.
#[test]
fn what_a_unit_saw_in_part_counts_as_what_it_asked() {
    let _turn = TURN.lock();
    let other = || with_answer(own("other", "thing"));
    let view = |name: &str| Seen::Asked(Question::View(name.to_owned()));
    let names = || Question::Output("maker".to_owned(), "names".to_owned());
    let of_file = || sign(r#"{"file":"a.txt""#, "", "");
    let of_opens = || sign(r#"{"own":["opens","#, "", "to read: yes");
    // `near` names `far`, which has the file. Each has a file of its own too: a list that only names another one is that one.
    let maker = || {
        let files = |names: &[&str]| names.iter().map(|name| Seen::Asked(file(name))).collect::<Vec<_>>();
        let lists = [("near", [files(&["b.txt"]), vec![view("far")]].concat()), ("far", files(&["c.txt", "a.txt"]))];
        Unit { views: lists.map(|(name, list)| (name.to_owned(), list)).into(), ..unit("maker") }
    };
    // What `seer` sees as it runs, what it sees later, and which units the ability concerns.
    type Case = (&'static str, Sign, Vec<Seen>, Vec<Seen>, &'static [&'static str]);
    let same = |what, sign, list: Vec<Seen>, concerned: &'static [&'static str]| -> Case {
        (what, sign, list.clone(), list, concerned)
    };
    let cases: [Case; 7] = [
        same("a file", of_file(), vec![Seen::Asked(file("a.txt"))], &["beside", "seer"]),
        same("a question with its answer", of_opens(), vec![other(), with_answer(own("opens", "it"))], &["seer"]),
        same("an output", sign(r#"{"output":["maker","#, "", ""), vec![Seen::Asked(names())], &["seer"]),
        same("a list that a list names", of_file(), vec![view("near")], &["beside", "seer"]),
        ("only as it ran", of_opens(), vec![other(), with_answer(own("opens", "it"))], vec![other()], &["seer"]),
        same("another question", of_opens(), vec![with_answer(own("closes", "it"))], &[]),
        same("another answer", sign(r#"{"own":["other","#, "", "error"), vec![other()], &[]),
    ];
    // All are compared at once, so that one that fails hides no other one.
    let (mut started, mut expected) = (Vec::new(), Vec::new());
    for (what, sign, first, later, concerned) in cases {
        let scratch = Scratch::new();
        ["a.txt", "b.txt", "c.txt"].iter().for_each(|name| scratch.write(name, "1"));
        let units = |list: &[Seen]| vec![maker(), sees("seer", list), sees("beside", &[view("near")]), unit("blind")];
        let mut plugin = seeing(units(&first));
        assert_eq!(ran(&scratch.drive(&mut plugin)).0.len(), 4, "{what}");
        plugin.units = units(&later);
        assert_eq!(ran(&scratch.drive(&mut plugin)).0, [""; 0], "{what}: each holds without an ability");
        told();
        plugin.abilities = vec![ability("one", &[sign])];
        let ends = scratch.drive(&mut plugin);
        let (units, why) = ran(&ends);
        started.push((what, units.join(", ")));
        expected.push((what, concerned.join(", ")));
        if let Some(why) = why {
            assert!(matches!(&why, Why::Excluded(why) if why.why == lacks("one")), "{what}: {why:?}");
        }
        assert_eq!(ran(&scratch.drive(&mut plugin)).0, [""; 0], "{what}: each starts once");
    }
    assert_eq!(started, expected);
    told();
}

/// Without the list of what its run saw nobody can say that an ability does not concern a unit, so it does.
#[test]
fn an_ability_with_a_sign_concerns_a_unit_whose_list_the_store_lost() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let list = |of: &str| [with_answer(own("other", "thing")), with_answer(own("other", of))];
    let units = |of: &str| vec![unit("maker"), sees("seer", &list(of)), sees("same", &list("as before"))];
    let mut plugin = seeing(units("then"));
    assert_eq!(ran(&scratch.drive(&mut plugin)).0.len(), 3);
    // `seer` sees another list now, and a note says that its record holds by that one too.
    plugin.units = units("now");
    assert_eq!(ran(&scratch.drive(&mut plugin)).0, [""; 0]);
    let no_question = |has: &str| vec![ability("one", &[sign("", has, "")])];
    plugin.abilities = no_question("\"nobody asks this\"");
    assert_eq!(ran(&scratch.drive(&mut plugin)).0, [""; 0], "with the list it is known to concern none");
    let views = scratch.store_dir().join("views");
    let lists = names(&views);
    assert!(!lists.is_empty());
    lists.iter().for_each(|name| fs::remove_file(views.join(name)).unwrap());
    for abilities in [vec![], vec![ability("one", &[])]] {
        plugin.abilities = abilities;
        assert_eq!(ran(&scratch.drive(&mut plugin)).0, [""; 0], "nothing asks for the list");
    }
    told();
    plugin.abilities = no_question("\"nobody asks this\"");
    let ends = scratch.drive(&mut plugin);
    // What `same` sees now is what its run saw, so nobody has to read that.
    let (units, why) = ran(&ends);
    assert_eq!(units, ["seer"]);
    assert!(matches!(&why, Some(Why::Excluded(why)) if why.why == lacks("one")), "{why:?}");
    assert_eq!(ran(&scratch.drive(&mut plugin)).0, [""; 0]);
    told();
}

/// The lists of what units saw are many and large. Only a record that was made without an ability that has signs has its list
/// read.
#[test]
fn no_list_is_read_where_no_record_lacks_an_ability_with_signs() {
    let _turn = TURN.lock();
    const COUNT: usize = 40;
    let scratch = Scratch::new();
    let units = |also: &[Seen]| {
        let list = |no: usize| [&[with_answer(own("of", &no.to_string()))], also].concat();
        let seers = (0..COUNT).map(|no| sees(&format!("seer {no}"), &list(no)));
        std::iter::once(unit("maker")).chain(seers).collect::<Vec<_>>()
    };
    let signed = |name: &str| ability(name, &[sign("", "\"nobody asks this\"", "")]);
    let mut plugin = seeing(units(&[]));
    plugin.abilities = vec![signed("one")];
    // How many units ran, and how many lists were read.
    let counts = |plugin: &mut Closures| {
        let mut engine = scratch.engine(plugin);
        let ends = drive(&mut engine, &[], 1).unwrap();
        (ran(&ends).0.len(), engine.lists_taken_in())
    };
    assert_eq!(counts(&mut plugin), (COUNT + 1, 0));
    // Each sees another list from now on. So its first one is in the store alone, and each comparison reads it, once.
    plugin.units = units(&[with_answer(own("joins", "all"))]);
    assert_eq!(counts(&mut plugin), (0, COUNT));
    assert_eq!(counts(&mut plugin), (0, 0), "none lacks an ability");
    plugin.abilities.push(ability("two", &[]));
    assert_eq!(counts(&mut plugin), (0, 0), "one without a sign concerns none");
    plugin.abilities.push(signed("three"));
    assert_eq!(counts(&mut plugin), (0, COUNT), "so this count sees a list that is read");
    told();
}

/// A unit whose files went back stands on an older result, of which a decision reads no more than it looks at. What its run saw
/// in part says for each of these whether the ability concerns it, also where the unit sees something else today, which that
/// run did not use.
#[test]
fn an_older_result_counts_by_what_its_run_saw_in_part() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let units = |saw: &str| vec![unit("maker"), sees("seer", &[with_answer(own("at", saw))])];
    let mut plugin = seeing(units(""));
    plugin.run = Box::new(|name| {
        let asked = if name == "seer" { vec![Asked::Alone(file("a.txt"))] } else { Vec::new() };
        Ran { used: (name == "seer").then(Used::default), ..done(name, asked) }
    });
    let mut drive_at = |no: usize, saw: &str, abilities: &[Ability]| {
        scratch.write("a.txt", &no.to_string());
        (plugin.units, plugin.abilities) = (units(saw), abilities.to_vec());
        scratch.drive(&mut plugin).remove("seer").unwrap()
    };
    for no in 0..LOOKED_AT + 8 {
        assert!(matches!(drive_at(no, &format!("the {no}."), &[]), End::Ran(..)), "{no}");
    }
    assert_eq!(drive_at(0, "today", &[]), KEPT, "the oldest one holds again");
    let one = [ability("one", &[sign("", "\"the 1.\"", "")])];
    for no in [0, 2, 7, LOOKED_AT] {
        assert_eq!(drive_at(no, "today", &one), KEPT, "{no}: it saw another question");
    }
    let end = drive_at(1, "today", &one);
    assert!(matches!(end, End::Ran(..)), "{end:?}");
    assert_eq!(drive_at(1, "today", &one), KEPT);
    told();
}

/// The names in a record belong to the run that made it. Whoever writes the record on takes them along, and nobody gives it
/// those of the version that writes. So `opened`, which an earlier version ran, starts once whichever way its record went
/// before.
#[test]
fn whoever_writes_a_record_on_takes_along_with_what_it_was_made() {
    let _turn = TURN.lock();
    let names = |store: &Store, unit: &str| store.records(unit)[0].maker.by.get(ABILITIES).cloned();
    let of_opens = || [ability("one", &[sign(r#"{"own":["opens","#, "", "to read: yes")])];
    for way in ["the collection", "a copy for another machine", "another store that serves too"] {
        let scratch = Scratch::new();
        scratch.drive(&mut plugin(&[]));
        let first = scratch.store().records("opened")[0].id.clone();
        assert_eq!(first.split(':').next(), scratch.store().records("looked")[0].id.split(':').next(), "in one file");
        let mut plugin = plugin(&of_opens());
        plugin.root = Some(scratch.path(""));
        let store = match way {
            "the collection" => {
                // A newer record of `looked`, so that the older one goes and the others of its file stay.
                let mut engine = scratch.engine(&mut plugin);
                engine.force(["looked".to_owned()]);
                drive(&mut engine, &["looked".to_owned()], 1).unwrap();
                drop(engine);
                assert_eq!(names(&scratch.store(), "looked").as_deref(), Some("one"));
                scratch.store().collect(Duration::from_secs(1000), 1).unwrap();
                assert_eq!(scratch.store().records("looked").len(), 1, "the older one went");
                scratch.store()
            }
            "a copy for another machine" => {
                let packed = scratch.store().packed_without("opened", &[]).unwrap().unwrap();
                let records = scratch.path("carried/records");
                for name in ["records", "withdrawals"] {
                    fs::create_dir_all(scratch.path("carried").join(name)).unwrap();
                }
                fs::write(records.join(&packed.name), &packed.bytes).unwrap();
                Store::open(&scratch.path("carried")).unwrap()
            }
            _ => {
                let mut store = Store::open(&scratch.path("apart")).unwrap();
                store.also_from(&scratch.store_dir()).unwrap();
                store
            }
        };
        if way != "another store that serves too" {
            assert_ne!(store.records("opened")[0].id, first, "{way}: it was written into another file");
        }
        assert_eq!(names(&store, "opened"), None, "{way}");
        told();
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
        let ends = drive(&mut engine, &["opened".to_owned()], 1).unwrap();
        assert!(
            matches!(&ends["opened"], End::Ran(Why::Excluded(why), _) if why.why == lacks("one")),
            "{way}: {ends:?}"
        );
        let ends = drive(&mut engine, &["opened".to_owned()], 1).unwrap();
        assert_eq!(ends["opened"], KEPT, "{way}");
        drop(engine);
        assert_eq!(told(), [format!("1 unit started once more: {}", lacks("one"))], "{way}");
    }
}

/// A plug-in can name the project in its records, beside the names of its abilities. That says whose a record is, and nothing
/// of whether it holds: one of another project holds here too, and starts only for what its version lacked.
#[test]
fn the_project_that_a_record_names_does_not_decide_whether_it_holds() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let one = [ability("one", &[sign(r#"{"own":["opens","#, "", "to read: yes")])];
    let drive_of = |project: &str, abilities: &[Ability]| {
        let maker = Maker { by: [("root".to_owned(), project.to_owned())].into(), ..Maker::default() };
        let mut plugin = plugin(abilities);
        let mut engine = Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), maker).unwrap();
        drive(&mut engine, &[], 1).unwrap()
    };
    let ran = |ends: BTreeMap<String, End>| {
        ends.into_iter().filter(|(_, end)| *end != KEPT).map(|(unit, _)| unit).collect::<Vec<_>>()
    };
    let by = |unit: &str| scratch.store().records(unit)[0].maker.by.clone();
    assert_eq!(ran(drive_of("/a", &[])).len(), UNITS.len());
    assert_eq!(by("opened"), [("root".to_owned(), "/a".to_owned())].into());
    assert_eq!(ran(drive_of("/b", &[])), [""; 0], "the records of the other project hold");
    assert_eq!(ran(drive_of("/b", &one)), ["opened"]);
    let both = [("root".to_owned(), "/b".to_owned()), (ABILITIES.to_owned(), "one".to_owned())];
    assert_eq!(by("opened"), both.into(), "neither name takes the place of the other");
    assert_eq!(ran(drive_of("/a", &one)), [""; 0], "it was made with it, whichever project it is of");
    told();
}
