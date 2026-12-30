//! The engine decides as the rule of `Incremental/Rule.lean`, for which it is proved that a result that is used again is the
//! one a run today would give.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::engine::Engine;
use incremental::facts::{Note, NoteNo, Notes};
use incremental::message::{Answer, Asks, Complete, Ended, Full, Given, Kept, Observer, Question, Unit, Verdict, Why};
use incremental::store::{Maker, Record, Store, Withdrawal};
use incremental::world::World;
use serde_json::{Value, json};
use std::collections::{BTreeMap, HashMap};
use std::io::Write;
use std::process::Stdio;
use std::rc::Rc;

const CASES: &str = include_str!("../../cases.json");

fn answer(value: &Value) -> Answer {
    serde_json::from_value(value.clone()).unwrap()
}

fn pairs(value: &Value) -> Vec<(String, Answer)> {
    let pairs = value.as_array().unwrap().iter();
    pairs.map(|pair| (pair[0].as_str().unwrap().to_owned(), answer(&pair[1]))).collect()
}

/// A record of a unit whose one output is its place among the entries, with notes in these lists.
fn record(store: &mut Store, unit: &str, place: usize, notes: Vec<Notes>) -> Record {
    let may = store.facts.note(Question::MayKeep(unit.to_owned()), Answer::Found("yes".to_owned()));
    let asks = store.facts.note(Question::Asks(unit.to_owned()), Answer::Found(String::new()));
    let lists = std::iter::once(Notes::from([may, asks])).chain(notes);
    Record {
        id: String::new(),
        of: None,
        unit: unit.to_owned(),
        maker: Rc::default(),
        at_ms: 0,
        standpoint: None,
        under: 0,
        took_ms: 0,
        ended: Ended::Done,
        complete: Complete::Yes,
        observed_by: Some(Observer::PlugIn),
        outputs: BTreeMap::from([("place".to_owned(), Kept::Text(place.to_string()))]),
        notes: lists.collect(),
        sees: None,
        carried: Vec::new(),
    }
}

/// Writes a verdict as `cases.json` does.
fn written(verdict: &Verdict) -> Value {
    match verdict {
        Verdict::Keep { outputs, .. } => {
            let Kept::Text(place) = &outputs["place"] else { panic!("the place is no text") };
            json!({"reuse": place.parse::<usize>().unwrap()})
        }
        Verdict::Run(Why::NoRecord) => json!({"run": null}),
        Verdict::Run(Why::Excluded(why)) => {
            assert_eq!(kind_of(why), "withdrawn");
            json!({"run": {"excluded": why.why.strip_prefix("it was withdrawn: ").unwrap()}})
        }
        Verdict::Run(Why::Changed { question: Question::Own(_, of), then, .. }) => {
            json!({"run": {"changed": [of, then]}})
        }
        other => panic!("{other:?} is no verdict of the rule"),
    }
}

/// What the engine says when a host gives it all answers of a case.
fn by_host(case: &Value) -> Value {
    let scratch = Scratch::new();
    let mut store = scratch.store();
    let maker = Rc::new(Maker::default());
    let entries = case["entries"].as_array().unwrap();
    for (place, entry) in entries.iter().enumerate().rev() {
        let notes = pairs(&entry["notes"]).into_iter().map(|(of, answer)| store.facts.note(own("case", &of), answer));
        let notes: Vec<NoteNo> = notes.collect();
        let record = record(&mut store, "u", place, vec![notes.into()]);
        store.write(&maker, vec![record]).unwrap();
        if let Some(why) = entry["excluded"].as_str() {
            let id = store.records("u")[0].id.clone();
            store.withdraw(&Withdrawal::Record { id, why: why.to_owned() }).unwrap();
        }
    }
    let mut engine = Engine::new(World::new(scratch.path("")), scratch.store(), None, Maker::default()).unwrap();
    let mut facts = vec![(Question::MayKeep("u".to_owned()), found("yes"))];
    facts.extend(pairs(&case["found"]).into_iter().map(|(of, answer)| (own("case", &of), Given::Answer(answer))));
    engine.found(None, facts);
    match engine.hold(&[unit("u")]) {
        Ok(verdicts) => written(&verdicts[0]),
        Err(error) => {
            assert!(error.to_string().contains("two answers"), "{error}");
            json!("refused")
        }
    }
}

#[test]
fn each_case_has_the_verdict_that_it_says() {
    let cases: Value = serde_json::from_str(CASES).unwrap();
    let rule = cases["rule"].as_array().unwrap().iter().map(|case| (&case["name"], case));
    let mistakes = cases["tool"].as_array().unwrap().iter();
    let mistakes = mistakes.flat_map(|case| ["right", "wrong"].map(|side| (&case["name"], &case[side])));
    let mut count = 0;
    for (name, case) in rule.chain(mistakes) {
        assert_eq!(by_host(case), case["verdict"], "{name}");
        count += 1;
    }
    assert_eq!(count, 37 + 2 * 8);
}

/// Numbers that look random and are the same in each run.
struct Random(u64);

impl Random {
    fn below(&mut self, limit: usize) -> usize {
        self.0 = self.0.wrapping_add(0x9e37_79b9_7f4a_7c15);
        let mut mixed = self.0;
        mixed = (mixed ^ (mixed >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);
        mixed = (mixed ^ (mixed >> 27)).wrapping_mul(0x94d0_49bb_1331_11eb);
        ((mixed ^ (mixed >> 31)) % limit as u64) as usize
    }

    fn answer(&mut self) -> Answer {
        match self.below(8) {
            0 => Answer::Unknown,
            1 => Answer::Absent,
            2 => Answer::Found(String::new()),
            other => Answer::Found(["a", "b"][other % 2].to_owned()),
        }
    }
}

const QUESTIONS: usize = 6;
const ASKERS: usize = 3;

/// What is so at one moment. A question may depend on who asks, and then its answer comes from what the asker can see and
/// from the answer for all, and from nothing else.
struct Moment {
    for_all: Vec<Answer>,
    standpoints: Vec<Answer>,
}

impl Moment {
    fn new(random: &mut Random) -> Self {
        let for_all = (0..QUESTIONS).map(|_| random.answer()).collect();
        Self { for_all, standpoints: (0..ASKERS).map(|_| random.answer()).collect() }
    }

    /// The same, but for a few answers.
    fn later(&self, random: &mut Random) -> Self {
        let mut later = Self { for_all: self.for_all.clone(), standpoints: self.standpoints.clone() };
        for answer in later.for_all.iter_mut().chain(&mut later.standpoints) {
            if random.below(6) == 0 {
                *answer = random.answer();
            }
        }
        later
    }

    fn by_asker(question: usize) -> bool {
        question % 2 == 1
    }

    fn answer(&self, asker: usize, question: usize) -> Answer {
        let for_all = &self.for_all[question];
        if !Self::by_asker(question) || *for_all == Answer::Unknown || self.standpoints[asker] == Answer::Unknown {
            return for_all.clone();
        }
        match format!("{:?}{for_all:?}", self.standpoints[asker]).len() % 3 {
            0 => Answer::Absent,
            1 => for_all.clone(),
            _ => Answer::Found(format!("{:?} sees {for_all:?}", self.standpoints[asker])),
        }
    }
}

/// Generated units with their records, what the engine says of them, and the same as cases of the rule.
fn generated(seed: u64, units: usize) -> Vec<(Value, Value)> {
    let mut random = Random(seed);
    let scratch = Scratch::new();
    let mut store = scratch.store();
    let maker = Rc::new(Maker { plugin: "closures".to_owned(), version: "1".to_owned(), by: BTreeMap::new() });
    let mut moments = vec![Moment::new(&mut random)];
    let mut cases: Vec<Value> = (0..units).map(|_| json!({"entries": []})).collect();
    for place in (0..3).rev() {
        let then = moments.last().unwrap();
        let mut records = Vec::new();
        let mut withdrawn = Vec::new();
        let mut shared: HashMap<usize, Vec<(Notes, Value)>> = HashMap::new();
        for (number, case) in cases.iter_mut().enumerate() {
            let asker = number % ASKERS;
            if random.below(4) == 0 {
                continue;
            }
            let mut list = |store: &mut Store| {
                let mut told = Vec::new();
                let mut notes = Vec::new();
                for _ in 0..random.below(4) {
                    let question = random.below(QUESTIONS);
                    let odd = random.below(12) == 0;
                    let answer = if odd { random.answer() } else { then.answer(asker, question) };
                    let for_all = Some(then.for_all[question].clone());
                    let for_all = for_all.filter(|one| Moment::by_asker(question) && *one != Answer::Unknown && !odd);
                    told.push(json!([question.to_string(), answer]));
                    let question = store.facts.questions.number(own("q", &question.to_string()));
                    notes.push(store.facts.notes.number(Note { question, answer, for_all }));
                }
                (Notes::from(notes), Value::from(told))
            };
            let first = list(&mut store);
            let second = list(&mut store);
            let known = shared.entry(asker).or_default();
            known.push(second);
            let second = known[random.below(known.len())].clone();
            let lists = [first, second];
            let notes: Vec<Value> = lists.iter().flat_map(|(_, told)| told.as_array().unwrap().clone()).collect();
            let entries = case["entries"].as_array_mut().unwrap();
            let mut entry = json!({"notes": notes});
            if random.below(10) == 0 {
                entry["excluded"] = json!(format!("doubt {number}"));
                withdrawn.push((number, format!("doubt {number}")));
            }
            entries.insert(0, entry);
            let mut record =
                record(&mut store, &number.to_string(), 0, lists.into_iter().map(|(list, _)| list).collect());
            let standpoint = own("standpoint", &asker.to_string());
            record.standpoint = Some(store.facts.note(standpoint, then.standpoints[asker].clone()));
            record.outputs.insert("made in round".to_owned(), Kept::Text(place.to_string()));
            records.push(record);
        }
        store.write(&maker, records).unwrap();
        for (number, why) in withdrawn {
            let id = store.records(&number.to_string())[0].id.clone();
            store.withdraw(&Withdrawal::Record { id, why }).unwrap();
        }
        let next = moments.last().unwrap().later(&mut random);
        moments.push(next);
    }
    let today = moments.pop().unwrap();
    let answer = |asker: Option<&str>, question: &Question| {
        let Question::Own(kind, of) = question else {
            return match question {
                Question::Asks(_) => {
                    let value = Some(serde_json::to_value(Asks::default()).unwrap());
                    Given::Full(Full { answer: Some(Answer::Found(String::new())), value, ..full() })
                }
                _ => yes(question),
            };
        };
        let of: usize = of.parse().unwrap();
        if kind == "standpoint" {
            return Given::Answer(today.standpoints[of].clone());
        }
        match asker {
            Some(asker) => Given::Answer(today.answer(asker.parse().unwrap(), of)),
            None if Moment::by_asker(of) => {
                Given::Full(Full { answer: Some(today.for_all[of].clone()), by_asker: true, ..full() })
            }
            None => Given::Answer(today.for_all[of].clone()),
        }
    };
    let listed: Vec<Unit> = (0..units)
        .map(|number| Unit {
            standpoint: Some(own("standpoint", &(number % ASKERS).to_string())),
            ..asker(&number.to_string(), &(number % ASKERS).to_string())
        })
        .collect();
    let mut plugin = Closures::new(Vec::new(), answer, |name| done(name, Vec::new()));
    let mut engine =
        Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
    // the lists are short, so that the engine asks for them in parts too
    engine.ask_first([1, 2, 64][seed as usize % 3]);
    let verdicts = engine.hold(&listed).unwrap();
    let mut all = Vec::with_capacity(units);
    for (number, (mut case, verdict)) in cases.into_iter().zip(verdicts).enumerate() {
        let found =
            (0..QUESTIONS).map(|question| json!([question.to_string(), today.answer(number % ASKERS, question)]));
        case["found"] = found.collect();
        let place = match &verdict {
            Verdict::Keep { outputs, .. } => {
                let records = engine.store().records(&number.to_string());
                let place = records.iter().position(|record| record.outputs == *outputs);
                json!({"reuse": place.unwrap()})
            }
            other => written(other),
        };
        all.push((case, place));
    }
    all
}

/// The rule, written again from `Incremental/Rule.lean`.
fn rule(case: &Value) -> Value {
    let found = pairs(&case["found"]);
    let today =
        |question: &str| found.iter().find(|(of, _)| of == question).map_or(Answer::Unknown, |(_, now)| now.clone());
    let mut why = Value::Null;
    for (place, entry) in case["entries"].as_array().unwrap().iter().enumerate() {
        let changed = pairs(&entry["notes"])
            .into_iter()
            .find(|(question, then)| *then == Answer::Unknown || today(question) != *then)
            .map(|(question, then)| json!({"changed": [question, then]}));
        let failure = match entry["excluded"].as_str() {
            Some(why) => Some(json!({"excluded": why})),
            None => changed,
        };
        match failure {
            None => return json!({"reuse": place}),
            Some(failure) if why.is_null() => why = failure,
            Some(_) => {}
        }
    }
    json!({"run": why})
}

fn count(verdicts: impl Iterator<Item = Value>) -> BTreeMap<String, usize> {
    let mut counts = BTreeMap::new();
    for verdict in verdicts {
        let kind = match &verdict["run"] {
            _ if verdict.get("reuse").is_some() => format!("reuse {}", verdict["reuse"]),
            Value::Object(why) => format!("run {}", why.keys().next().unwrap()),
            _ => "run null".to_owned(),
        };
        *counts.entry(kind).or_insert(0) += 1;
    }
    counts
}

#[test]
fn generated_units_have_the_verdict_of_the_rule() {
    let mut verdicts = Vec::new();
    for seed in 0..20 {
        for (case, verdict) in generated(seed, 200) {
            assert_eq!(verdict, rule(&case), "{case}");
            verdicts.push(verdict);
        }
    }
    let counts = count(verdicts.into_iter());
    for kind in ["reuse 0", "reuse 1", "reuse 2", "run changed", "run excluded", "run null"] {
        assert!(counts.get(kind).is_some_and(|count| *count >= 20), "too few to say anything: {counts:?}");
    }
}

/// `INCREMENTAL_RULE` names the program that `lake build incremental-rule` makes, and `INCREMENTAL_UNITS` how many units.
#[test]
#[ignore = "needs the program that Lean makes from the proved rule"]
fn generated_units_have_the_verdict_of_the_proved_program() {
    let program = std::env::var_os("INCREMENTAL_RULE").expect("INCREMENTAL_RULE names the program");
    let units = std::env::var("INCREMENTAL_UNITS").map_or(100_000, |units| units.parse().unwrap());
    let mut verdicts = Vec::new();
    for seed in 0.. {
        if verdicts.len() >= units {
            break;
        }
        let cases = generated(1_000_000 + seed, 2_000);
        let mut proved = common::program(&program).stdin(Stdio::piped()).stdout(Stdio::piped()).spawn().unwrap();
        let mut to = proved.stdin.take().unwrap();
        let lines: String = cases.iter().map(|(case, _)| format!("{case}\n")).collect();
        let writer = std::thread::spawn(move || to.write_all(lines.as_bytes()).unwrap());
        let output = proved.wait_with_output().unwrap();
        writer.join().unwrap();
        let said: Vec<Value> =
            String::from_utf8(output.stdout).unwrap().lines().map(|line| serde_json::from_str(line).unwrap()).collect();
        assert_eq!(said.len(), cases.len());
        for ((case, verdict), said) in cases.into_iter().zip(said) {
            assert_eq!(verdict, said, "{case}");
            verdicts.push(verdict);
        }
    }
    println!("{} units, all as the proved program says: {:?}", verdicts.len(), count(verdicts.iter().cloned()));
}
