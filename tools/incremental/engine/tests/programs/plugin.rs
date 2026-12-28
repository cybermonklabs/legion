//! A plug-in that the tests start. Its first argument says how it behaves, and the second is its first line.
#![allow(missing_docs)]

use serde_json::{Value, json};
use std::fs;
use std::io::{BufRead, Write, stdin, stdout};
use std::path::Path;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::thread::{sleep, spawn};
use std::time::{Duration, Instant};

fn say(reply: &Value) {
    let mut out = stdout().lock();
    writeln!(out, "{reply}").and_then(|()| out.flush()).unwrap();
}

fn ran(unit: &str, more: Value) {
    let mut ran = json!({"unit": unit, "ended": "done", "complete": true, "observed_by": "plug-in"});
    ran.as_object_mut().unwrap().extend(more.as_object().unwrap().clone());
    say(&json!({ "ran": ran }));
}

/// Calls `run` with each unit of a request, in a thread of its own, and answers with these units and with yes.
fn serve(units: &Value, run: fn(&str)) {
    let mut names: Vec<Value> = Vec::new();
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.unwrap()).unwrap();
        if let Some(more) = request["names"].as_array() {
            names.extend(more.iter().cloned());
        } else if let Some(asked) = request["answer"]["questions"].as_array() {
            let answers: Vec<Value> = asked
                .iter()
                .map(|question| match question.as_u64() {
                    Some(number) => &names[usize::try_from(number).unwrap()],
                    None => question,
                })
                .map(|question| match question.as_object().and_then(|kind| kind.keys().next()).unwrap().as_str() {
                    "units" => json!({ "value": units }),
                    "may_keep" => json!("yes"),
                    _ => json!({"value": {}}),
                })
                .collect();
            say(&json!({ "answers": answers }));
        } else {
            let id = request["run"]["id"].clone();
            let units: Vec<String> = request["run"]["units"]
                .as_array()
                .unwrap()
                .iter()
                .map(|unit| unit["unit"].as_str().unwrap().to_owned())
                .collect();
            spawn(move || {
                units.iter().for_each(|unit| run(unit));
                say(&json!({ "done": id }));
            });
        }
    }
}

/// Each unit but `d` waits for a file that another one writes, so all end only if they run side by side.
fn side_by_side(unit: &str) {
    fs::write(unit, "").unwrap();
    let waits_for = match unit {
        "a" => "b",
        "b" => "a",
        "c" => "d",
        _ => unit,
    };
    let until = Instant::now() + Duration::from_secs(20);
    while !Path::new(waits_for).exists() && Instant::now() < until {
        sleep(Duration::from_millis(1));
    }
    let ended = if Path::new(waits_for).exists() { "done" } else { "failed" };
    ran(unit, json!({"ended": ended, "asked": [2, 0]}));
}

/// `slow` never ends, and `beside` ends only in the second process.
fn slow(unit: &str) {
    if unit == "slow" || unit == "beside" && !Path::new("second").exists() {
        fs::write("second", "").unwrap();
        sleep(Duration::from_secs(60));
    }
    ran(unit, json!({}));
}

/// `long` ends only when the store has a record of `quick`, or after a long time.
fn long(unit: &str) {
    let records = || fs::read_dir("../store/records").is_ok_and(|mut records| records.next().is_some());
    let until = Instant::now() + Duration::from_secs(20);
    while unit == "long" && !records() && Instant::now() < until {
        sleep(Duration::from_millis(1));
    }
    ran(unit, json!({"ended": if unit == "quick" || records() { "done" } else { "failed" }}));
}

/// Says how many units ran at the same time.
fn beside(unit: &str) {
    static RUNNING: AtomicUsize = AtomicUsize::new(0);
    let before = RUNNING.fetch_add(1, Ordering::SeqCst) + 1;
    sleep(Duration::from_millis(50));
    let after = RUNNING.fetch_sub(1, Ordering::SeqCst);
    ran(unit, json!({"outputs": {"most": {"text": before.max(after).to_string()}}}));
}

/// The project's `plan.json` says which units there are, and for each which questions it asks, in parts and in a shared line,
/// and which it could have used and did not. A question is `["code", name]`, with the content of `code/<name>` or false as
/// its answer. With `"by_asker": true` it depends on who asks. With `"facts": true` the list beside a unit names its facts by
/// their numbers, the last first. Each question that the plug-in is asked goes to `../asked.log`, with who asks.
fn unused() {
    let code = |name: &Value| fs::read_to_string(format!("code/{}", name.as_str().unwrap())).map_or(json!(false), Value::from);
    let pairs = |names: &Value| -> Vec<Value> {
        let names = names.as_array().into_iter().flatten();
        names.map(|name| json!([{"own": ["code", name]}, code(name)])).collect()
    };
    let mut log = fs::OpenOptions::new().create(true).append(true).open("../asked.log").unwrap();
    let (mut names, mut facts): (Vec<Value>, u64) = (Vec::new(), 0);
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.unwrap()).unwrap();
        let plan: Value = serde_json::from_str(&fs::read_to_string("plan.json").unwrap()).unwrap();
        if let Some(more) = request["names"].as_array() {
            names.extend(more.iter().cloned());
        } else if let Some(asked) = request["answer"]["questions"].as_array() {
            let asker = &request["answer"]["asker"];
            let mut answers = Vec::new();
            for question in asked {
                let question = question.as_u64().map_or(question, |number| &names[usize::try_from(number).unwrap()]);
                writeln!(log, "{}", json!({"asker": asker, "question": question})).unwrap();
                let kind = question.as_object().and_then(|kind| kind.keys().next()).unwrap();
                answers.push(match kind.as_str() {
                    "units" => json!({"value": plan["units"]}),
                    "may_keep" => json!("yes"),
                    "own" if plan["by_asker"] == true && asker.is_null() => json!({"by_asker": true}),
                    "own" => code(&question["own"][1]),
                    _ => json!({"value": {}}),
                });
            }
            say(&json!({ "answers": answers }));
        } else {
            for unit in request["run"]["units"].as_array().unwrap() {
                let unit = unit["unit"].as_str().unwrap();
                let how = &plan["runs"][unit];
                let mut more = json!({"outputs": {"text": {"text": unit}}, "asked": pairs(&how["asked"])});
                if !how["parts"].is_null() {
                    more["parts"] = json!([{"files": ["code.idx"], "asked": pairs(&how["parts"])}]);
                }
                if !how["shared"].is_null() {
                    let name = format!("process of {unit}");
                    say(&json!({"shared": {"name": name, "asked": pairs(&how["shared"])}}));
                    more["shared"] = json!([name]);
                }
                if !how["beside"].is_null() {
                    let mut beside = pairs(&how["beside"]);
                    if how["facts"] == true {
                        say(&json!({ "facts": beside }));
                        let count = beside.len() as u64;
                        beside = (facts..facts + count).rev().map(Value::from).collect();
                        facts += count;
                    }
                    more["beside"] = json!({"asked": beside, "complete": how["complete"]});
                }
                ran(unit, more);
            }
            say(&json!({ "done": request["run"]["id"] }));
        }
    }
}

fn main() {
    let arguments: Vec<String> = std::env::args().skip(1).collect();
    let greeting: Value = serde_json::from_str(&arguments[1]).unwrap();
    say(&json!({ "plugin": greeting }));
    match arguments[0].as_str() {
        "side by side" => {
            say(&json!({"names": [{"file": "x"}, {"own": ["k", "v"]}]}));
            say(&json!({"facts": [[1, "one"], {"variable": "PATH"}]}));
            say(&json!({"facts": [[0, false]]}));
            let units = json!([{"unit": "a"}, {"unit": "b"}, {"unit": "c"}, {"unit": "d", "needs": ["a"]}]);
            serve(&units, side_by_side);
        }
        "late" => {
            let one = |name: &str| json!({"unit": name, "asker": "P", "time_ms": 300});
            serve(&json!([one("slow"), one("quick"), {"unit": "free", "asker": "P"}]), slow);
        }
        "slow" => serve(&json!([{"unit": "slow", "time_ms": 300}, {"unit": "quick"}, {"unit": "beside"}]), slow),
        "beside" => {
            let units = json!([{"unit": "a"}, {"unit": "alone", "beside": 1}, {"unit": "b"}, {"unit": "c"}]);
            serve(&units, beside);
        }
        "long" => serve(&json!([{"unit": "long"}, {"unit": "quick"}]), long),
        "askers" => stdin().lock().lines().for_each(|request| {
            let request: Value = serde_json::from_str(&request.unwrap()).unwrap();
            let one = |ask: &Value, how: &str| -> Vec<Value> {
                let asked = ask["questions"].as_array().unwrap().iter();
                asked.map(|one| json!(format!("{how} {} {}", ask["asker"], one["own"][1]))).collect()
            };
            let answers: Vec<Value> = match request["answer_many"].as_array() {
                Some(many) => many.iter().flat_map(|ask| one(ask, "many")).collect(),
                None => one(&request["answer"], "one"),
            };
            say(&json!({ "answers": answers }));
        }),
        "unused" => unused(),
        "ends" => drop(stdin().lock().lines().next()),
        reply => {
            let reply: Value = serde_json::from_str(reply).unwrap();
            stdin().lock().lines().for_each(|_| say(&reply));
        }
    }
}
