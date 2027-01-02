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

/// Calls `run` with each unit of a request, in a thread of its own, and answers with these units and with yes. A unit `u` is gone
/// from the list once there is a file `u-left`.
fn serve(units: &Value, run: fn(&str)) {
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.unwrap()).unwrap();
        if let Some(asked) = request["answer"]["questions"].as_array() {
            let answers: Vec<Value> = asked
                .iter()
                .map(|question| match question.as_object().and_then(|kind| kind.keys().next()).unwrap().as_str() {
                    "units" => {
                        let mut units = units.as_array().unwrap().clone();
                        units.retain(|one| !Path::new(&format!("{}-left", one["unit"].as_str().unwrap())).exists());
                        json!({ "value": units })
                    }
                    "may_keep" => json!("yes"),
                    // The same as its runs say.
                    "own" if question["own"] == json!(["k", "v"]) => json!("one"),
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
    ran(unit, json!({"ended": ended, "asked": [[{"file": "x"}, false], [{"own": ["k", "v"]}, "one"]]}));
}

/// `slow` never ends, and `beside` ends only in the second process.
fn slow(unit: &str) {
    if unit == "slow" || unit == "beside" && !Path::new("second").exists() {
        fs::write("second", "").unwrap();
        sleep(Duration::from_secs(60));
    }
    ran(unit, json!({}));
}

/// Whether the store has a file of records.
fn has_records() -> bool {
    fs::read_dir("../store/records").is_ok_and(|mut records| records.next().is_some())
}

/// `long` ends only when the store has a record of `quick`, or after a long time.
fn long(unit: &str) {
    let until = Instant::now() + Duration::from_secs(20);
    while unit == "long" && !has_records() && Instant::now() < until {
        sleep(Duration::from_millis(1));
    }
    ran(unit, json!({"ended": if unit == "quick" || has_records() { "done" } else { "failed" }}));
}

/// `a` and `b` both write `x`, `b` after `a` did and before `a` reads it. Then `a` ends, and `b` does not come to its end: the plug-in
/// fails once the store has the record of `a`, or says that `b` did not run to its end, or `b` takes too long. With `alone` there is no `b`. `a` says that it looked at `x`
/// where the last word of the first argument is `looks`.
fn breaks_off(unit: &str) {
    let behaves = std::env::args().nth(1).unwrap();
    let wait = |path: &str| {
        let until = Instant::now() + Duration::from_secs(20);
        while !Path::new(path).exists() && Instant::now() < until {
            sleep(Duration::from_millis(1));
        }
    };
    if unit == "a" {
        fs::write("x", "a").unwrap();
        fs::write("a-wrote", "").unwrap();
        if !behaves.contains("alone") {
            wait("b-wrote");
        }
        let seen: &[&str] = if behaves.ends_with("looks") { &["x"] } else { &[] };
        let word = fs::read_to_string("x").unwrap();
        ran(unit, json!({"outputs": {"word": {"text": word}}, "own": {"changed": ["x"], "seen": seen}}));
        fs::write("a-ended", "").unwrap();
    } else if Path::new("b-wrote").exists() {
        ran(unit, json!({}));
    } else {
        wait("a-wrote");
        fs::write("x", "b").unwrap();
        fs::write("b-wrote", "").unwrap();
        wait("a-ended");
        match behaves.split(' ').next().unwrap() {
            "fails" => {
                let until = Instant::now() + Duration::from_secs(20);
                while !has_records() && Instant::now() < until {
                    sleep(Duration::from_millis(1));
                }
                say(&json!({"failed": "b broke the plug-in"}));
            }
            "not_run" => ran(unit, json!({"ended": "not_run"})),
            _ => sleep(Duration::from_secs(60)),
        }
    }
}

/// `a` gives a result or fails, as the first argument says, and may leave the list with that. `b`, which comes after it, breaks the
/// plug-in, once it changed something that `a` asks where the argument says that.
fn forced(unit: &str) {
    let behaves = std::env::args().nth(1).unwrap();
    if unit == "b" {
        if behaves.ends_with("after an edit") {
            fs::write("x", "").unwrap();
        }
        return say(&json!({"failed": "b broke the plug-in"}));
    }
    if behaves == "forced leaves" {
        fs::write("a-left", "").unwrap();
    }
    let ended = if behaves == "forced gives" { "done" } else { "failed" };
    ran(unit, json!({"ended": ended, "asked": [[{"file": "x"}, false], [{"own": ["k", "v"]}, "one"]]}));
}

/// Says how many units ran at the same time.
fn beside(unit: &str) {
    static RUNNING: AtomicUsize = AtomicUsize::new(0);
    let before = RUNNING.fetch_add(1, Ordering::SeqCst) + 1;
    sleep(Duration::from_millis(50));
    let after = RUNNING.fetch_sub(1, Ordering::SeqCst);
    ran(unit, json!({"outputs": {"most": {"text": before.max(after).to_string()}}}));
}

fn main() {
    let arguments: Vec<String> = std::env::args().skip(1).collect();
    let greeting: Value = serde_json::from_str(&arguments[1]).unwrap();
    say(&json!({ "plugin": greeting }));
    match arguments[0].as_str() {
        "side by side" => {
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
        "fails looks" | "fails" | "not_run looks" | "not_run" => {
            serve(&json!([{"unit": "a"}, {"unit": "b"}]), breaks_off);
        }
        "too_long looks" | "too_long" => serve(&json!([{"unit": "a"}, {"unit": "b", "time_ms": 1000}]), breaks_off),
        "alone looks" | "alone" => serve(&json!([{"unit": "a"}]), breaks_off),
        "forced gives" | "forced fails" | "forced leaves" => serve(&json!([{"unit": "a"}]), forced),
        "forced breaks" | "forced breaks after an edit" => {
            serve(&json!([{"unit": "a"}, {"unit": "b", "after": ["a"]}]), forced);
        }
        "one" => serve(&json!([{"unit": "u"}]), |unit| ran(unit, json!({}))),
        "ends" => drop(stdin().lock().lines().next()),
        reply => {
            let reply: Value = serde_json::from_str(reply).unwrap();
            stdin().lock().lines().for_each(|_| say(&reply));
        }
    }
}
