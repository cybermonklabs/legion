//! A version of a plug-in hears or checks something that an earlier one could miss. Each unit that this can have touched starts once
//! more, and no other one.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::ability::{ABILITIES, Ability, Sign};
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::message::{Answer, Asked, Question, Why};
use incremental::plugin::Program;
use incremental::reason::NotUsed;
use incremental::store::Maker;
use incremental::world::World;
use serde_json::json;
use std::collections::BTreeMap;
use std::sync::Mutex;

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
    Ability { name: name.to_owned(), lacks: lacks(name), concerns: concerns.to_vec() }
}

const UNITS: [&str; 4] = ["opened", "looked", "listed", "asked nothing"];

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

/// Nothing of another version is used, whatever it could miss. That is no start for an ability, and the run says nothing of one.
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
        [(["one", "one"], "names the ability one twice"), (["one", "a b"], "has a space"), (["", "b"], "empty")]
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
        let behaves = "standpoint".to_owned();
        let command = [
            env!("CARGO_BIN_EXE_test-plugin").to_owned(),
            behaves,
            greeting.to_string(),
            json!({"own": ["view", "A"]}).to_string(),
        ];
        let mut plugin = Program::start(command.map(Into::into).into(), scratch.path("")).unwrap();
        let world = World::new(scratch.path(""));
        let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
        let ends = drive(&mut engine, &[], 1).unwrap();
        drop(engine);
        plugin.end().unwrap();
        ran(&ends).0.len()
    };
    scratch.write("view.txt", "A sees x");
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
