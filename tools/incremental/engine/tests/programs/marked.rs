//! A plug-in that says nothing of what its units use. It only marks where each begins and ends.
//!
//! Its arguments are the units: `name=how:what`, such as `one=read:a.txt`. A unit gives what it found as a text.
//!
//! With `HAND_OUT` set it reads `plan.txt` for itself and starts a process for each unit, which marks it. A unit `told:`
//! gets the first line of that as an argument, and the plug-in has no question for it: a fault that the kit has to find. `memory` is a
//! directory of its own that every unit reads and writes, and it answers for that.

use serde_json::{Value, json};
use std::io::{BufRead, Write, stdin, stdout};
use std::path::PathBuf;

fn mark(word: &str, unit: &str) {
    if let Some(at) = std::env::var_os("INCREMENTAL_MARK") {
        let _ = PathBuf::from(at).join(word).join(unit).exists();
    }
}

fn names(dir: &str) -> std::io::Result<String> {
    let names = std::fs::read_dir(dir)?.map(|entry| Ok(entry?.file_name().display().to_string()));
    let mut names = names.collect::<std::io::Result<Vec<_>>>()?;
    names.sort();
    Ok(names.join(" "))
}

fn work(how: &str, what: &str) -> Value {
    let text = |found: std::io::Result<String>| found.unwrap_or_else(|error| error.kind().to_string());
    let found = match how {
        "read" => text(std::fs::read_to_string(what)),
        "list" => text(names(what)),
        "told" => what.to_owned(),
        "link" => text(std::fs::read_link(what).map(|to| to.display().to_string())),
        "variable" => std::env::var(what).unwrap_or_else(|_| "not set".to_owned()),
        // Writes where it is into a file, in letters that say it otherwise.
        "where" => {
            let at = std::env::current_dir().expect("a directory").display().to_string();
            std::fs::write(what, at.to_uppercase()).expect("its output");
            return json!({"file": {"path": what}});
        }
        "shell" => {
            let out = std::process::Command::new("/bin/sh").args(["-c", what]).output();
            text(out.map(|out| String::from_utf8_lossy(&out.stdout).into_owned()))
        }
        // Reads a file and writes it in capitals beside it.
        "copy" => {
            let made = format!("{what}.made");
            std::fs::write(&made, text(std::fs::read_to_string(what)).to_uppercase()).expect("its output");
            return json!({"file": {"path": made}});
        }
        _ => panic!("no unit works like {how}"),
    };
    json!({"found": {"text": found}})
}

fn say(reply: &Value) {
    let mut out = stdout().lock();
    writeln!(out, "{reply}").and_then(|()| out.flush()).expect("the engine reads");
}

fn remember(unit: &str) {
    let _ = std::fs::read_dir("memory").map(Iterator::count);
    let log = std::fs::OpenOptions::new().create(true).append(true).open("memory/log");
    writeln!(log.expect("its memory"), "{unit}").expect("its memory");
}

fn main() {
    let mut units: Vec<String> = std::env::args().skip(1).collect();
    let hands_out = std::env::var_os("HAND_OUT").is_some();
    let mut plan = String::new();
    if units.first().is_some_and(|word| word == "work") {
        let (name, work_of) = units[1].split_once('=').expect("a unit");
        let (how, what) = work_of.split_once(':').expect("how and what");
        mark("begin", name);
        remember(name);
        let outputs = work(how, what);
        mark("end", name);
        return say(&outputs);
    }
    if hands_out {
        plan = std::fs::read_to_string("plan.txt").unwrap_or_default();
        std::fs::create_dir_all("memory").expect("its memory");
    }
    units.retain(|unit| unit.contains('='));
    let how_of = |name: &str| units.iter().find_map(|unit| unit.strip_prefix(name)?.strip_prefix('=')).expect("a unit");
    say(&json!({"plugin": {"speaks": 3, "name": "marked", "version": "1"}}));
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.expect("a line")).expect("a request");
        if let Some(asked) = request["answer"]["questions"].as_array() {
            let all: Vec<Value> = units.iter().map(|unit| json!({"unit": unit.split('=').next()})).collect();
            let answer = |question: &Value| match question {
                _ if question.get("units").is_some() => json!({"value": all}),
                _ if question.get("asks").is_some() => json!({"value": {}}),
                _ => json!("yes"),
            };
            say(&json!({"answers": asked.iter().map(answer).collect::<Vec<_>>()}));
            continue;
        }
        for unit in request["run"]["units"].as_array().into_iter().flatten() {
            let name = unit["unit"].as_str().expect("its name");
            let (how, what) = how_of(name).split_once(':').expect("how and what");
            if hands_out {
                let what = if how == "told" { plan.lines().next().unwrap_or_default() } else { what };
                let whole = format!("{name}={how}:{what}");
                let done =
                    std::process::Command::new(std::env::current_exe().expect("this")).args(["work", &whole]).output();
                let outputs: Value = serde_json::from_slice(&done.expect("a worker").stdout).expect("what it made");
                let parts = json!([{"files": ["memory"], "asked": []}]);
                say(&json!({"ran": {"unit": name, "ended": "done", "outputs": outputs, "parts": parts}}));
                continue;
            }
            // One that runs nothing, and one that says the same though something ran.
            if name == "runs_nothing" {
                let known = json!([[{"own": ["plan", "1"]}, "yes"]]);
                let ran =
                    json!({"unit": name, "ended": "done", "asked": known, "complete": true, "observed_by": "plug-in"});
                say(&json!({"ran": ran}));
                continue;
            }
            mark("begin", name);
            let outputs = work(how, what);
            // One that forgets to say where it ends.
            if name != "open" {
                mark("end", name);
            }
            let mut ran = json!({"unit": name, "ended": "done", "outputs": outputs});
            // One that knows of something that nobody can see.
            if name == "claims" {
                (ran["complete"], ran["observed_by"]) = (json!(true), json!("plug-in"));
            }
            if name == "doubts" {
                ran["complete"] = json!("it asked a person");
            }
            say(&json!({"ran": ran}));
        }
        say(&json!({"done": request["run"]["id"]}));
    }
}
