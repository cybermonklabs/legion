//! A plug-in that loads its project before it answers, as a pipeline tool does, and vouches for its units. Its answers rest
//! on the load. With the argument `--load` its first line names a load program: itself with the argument `load`, which
//! loads the project in the same way, answers the same questions, and runs no unit.
//!
//! The project is `pipeline.txt`, with a line `unit=param` for each unit. A unit writes its param and the content of
//! `in/<unit>.txt` to `out/<unit>.txt`. The load also reads `extra.txt`. Each time it starts, it adds a line to
//! `state/loads.log`, which it leaves out.
//!
//! Faults for the tests: where `differ.txt` is there, the load gives another param. Where `printed.txt` is there, it says that
//! its answers are not all that they rest on. Where `gap.txt` is there, it asks how much space is free at the path in it, which
//! the recorder cannot see, reads that file, and lists that directory before it changes. Where `slow.txt` is there, it waits a minute before its first line. The unit `touch` waits until a load has read the project,
//! and then writes `extra.txt` anew. Where `state/hidden.txt` is there, each param ends with what it holds: the client hands
//! the project something there that the recorder does not see, as the load leaves `state` out.
//! Where `params/<unit>.txt` is there, the param of that unit ends with what it holds, and only an answer for that unit or
//! its run reads it. A unit `write_<unit>` waits a moment and then writes `written` to `params/<unit>.txt`. A unit
//! `after_<unit>` needs that unit. Where `deep.txt` is there, the known questions of a unit rest on its param, and so on the
//! load only through another answer. Where `load-command.txt` is there, the load program that it names is the words that it
//! holds, for a load that ends at once; with no word there is no program to start. Where `hold.txt` is there, the plug-in
//! keeps from its start until its end what a tool with a pool keeps: it takes a lock on `state/hold.lock`, which it waits
//! for, and hands it to a worker that sleeps, and it makes a temporary directory of its own. Before that it adds a line to
//! `state/starts.log` with how many entries that directory had, and the worker's process ID to `state/workers.log`. Where
//! `mute.txt` is there, it says nothing at a start after `state/greeted` was written, as it is at its first start.

//!
//! The param of each unit also ends with what `given/<unit>.txt` holds when the project is loaded. A unit `count_<unit>`
//! writes there how often it ran, by `state/count`, and no more than `state/limit` says.
//!
//! Where `apart.txt` is there, nothing that is asked of a unit rests on the load, only which units there are. A unit
//! `loose_<unit>` says that its record may miss something, and a unit `fails_<unit>` fails. Each start of a unit adds its
//! name to `state/ran.log`, and why it was started to `state/why.log`.

use serde_json::{Value, json};
use std::io::{BufRead, Write, stdin, stdout};
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant};

fn say(reply: &Value) {
    let mut out = stdout().lock();
    writeln!(out, "{reply}").and_then(|()| out.flush()).expect("the engine reads");
}

/// The units with their params.
fn load() -> Vec<(String, String)> {
    let text = std::fs::read_to_string("pipeline.txt").unwrap_or_default();
    let hidden = std::fs::read_to_string("state/hidden.txt").unwrap_or_default();
    let line = |line: &str| {
        line.split_once('=').map(|(unit, param)| {
            let given = std::fs::read_to_string(format!("given/{}.txt", unit.trim())).unwrap_or_default();
            (unit.trim().to_owned(), format!("{}{given}{hidden}", param.trim()))
        })
    };
    text.lines().filter_map(line).collect()
}

fn param<'a>(units: &'a [(String, String)], unit: &str) -> Option<&'a str> {
    units.iter().find(|(name, _)| name == unit).map(|(_, param)| param.as_str())
}

/// What `params/<unit>.txt` holds, read only now.
fn lazy(unit: &str) -> String {
    std::fs::read_to_string(format!("params/{unit}.txt")).unwrap_or_default()
}

/// The answer to a question, from what was loaded.
fn answer(units: &[(String, String)], question: &Value, complete: &Value, odd: bool) -> Value {
    let full = |key: &str, what: Value| json!({key: what, "rests_on": [{"load": "project"}], "complete": complete});
    if question.get("units").is_some() {
        let unit = |unit: &str| match unit.strip_prefix("after_") {
            Some(need) => json!({"unit": unit, "needs": [need]}),
            None => json!({"unit": unit}),
        };
        let all: Vec<Value> = units.iter().map(|(name, _)| unit(name)).collect();
        return full("value", json!(all));
    }
    let is_apart = Path::new("apart.txt").exists();
    if let Some(unit) = question.get("asks").and_then(Value::as_str) {
        if is_apart {
            return json!({"value": {}});
        }
        if Path::new("deep.txt").exists() {
            let rests_on = json!([{"own": ["param", unit]}]);
            return json!({"value": {}, "rests_on": rests_on, "complete": complete});
        }
        return full("value", json!({}));
    }
    if question.get("may_keep").is_some() {
        return if is_apart { json!("yes") } else { full("answer", json!("yes")) };
    }
    let own = question.get("own").and_then(Value::as_array);
    if let Some([kind, unit]) = own.map(Vec::as_slice)
        && kind == "param"
    {
        let unit = unit.as_str().unwrap_or_default();
        let param = param(units, unit).map(|param| format!("{param}{}", lazy(unit)));
        return full(
            "answer",
            param.map_or(json!(false), |param| json!(if odd { format!("{param}x") } else { param })),
        );
    }
    json!(null)
}

fn hello(load: Option<Value>) {
    let mut hello = json!({"speaks": 3, "name": "loader", "version": "1"});
    if let Some(load) = load {
        hello["load"] = load;
    }
    say(&json!({"plugin": hello}));
}

fn wait_for_a_load() {
    let began = Instant::now();
    while !Path::new("state/loaded").exists() && began.elapsed() < Duration::from_secs(10) {
        std::thread::sleep(Duration::from_millis(10));
    }
}

/// Waits until a load has read the project, and writes `extra.txt` anew.
fn touch() {
    wait_for_a_load();
    std::fs::write("extra.txt", "touched").expect("extra.txt");
}

/// Waits until a load has read the project, and writes to `given/<unit>.txt` how often it did so.
fn count(unit: &str) {
    wait_for_a_load();
    let number = |name: &str| std::fs::read_to_string(format!("state/{name}")).ok()?.trim().parse::<u32>().ok();
    let ran = number("count").unwrap_or(0) + 1;
    std::fs::create_dir_all("state").and_then(|()| std::fs::write("state/count", ran.to_string())).expect("its state");
    let told = ran.min(number("limit").unwrap_or(u32::MAX)).to_string();
    std::fs::create_dir_all("given").and_then(|()| std::fs::write(format!("given/{unit}.txt"), told)).expect("given");
}

/// Waits for the lock that a worker of an older process may still hold, takes it, makes a temporary directory, and gives
/// the lock to a new worker, which holds it until it is killed.
fn hold() -> std::process::Child {
    std::fs::create_dir_all("state").expect("its state");
    let lock =
        std::fs::File::options().create(true).truncate(false).write(true).open("state/hold.lock").expect("a lock");
    lock.lock().expect("the lock");
    let mine = std::env::temp_dir().join(format!("loader-{}", std::process::id()));
    let found = std::fs::read_dir(&mine).map_or(0, Iterator::count);
    std::fs::create_dir_all(&mine).expect("its directory");
    std::fs::write(mine.join("mine.txt"), std::process::id().to_string()).expect("its directory");
    let log = |name: &str, line: String| {
        let file = std::fs::OpenOptions::new().create(true).append(true).open(format!("state/{name}"));
        writeln!(file.expect("its log"), "{line}").expect("its log");
    };
    log("starts.log", format!("{found}"));
    let worker = std::process::Command::new("sleep")
        .arg("600")
        .stdin(std::process::Stdio::from(lock))
        .stdout(std::process::Stdio::null())
        .stderr(std::process::Stdio::null())
        .spawn()
        .expect("a worker");
    log("workers.log", worker.id().to_string());
    worker
}

/// The load program: it answers and runs nothing.
fn load_alone() {
    std::fs::create_dir_all("state").expect("its state");
    let log = std::fs::OpenOptions::new().create(true).append(true).open("state/loads.log");
    writeln!(log.expect("its log"), "load").expect("its log");
    let units = load();
    let _ = std::fs::read_to_string("extra.txt");
    // A load that the engine told where to mark answers otherwise, so the two loads differ: it gets no mark.
    let odd = Path::new("differ.txt").exists() || std::env::var_os("INCREMENTAL_MARK").is_some();
    let complete = if Path::new("printed.txt").exists() { json!("it printed something") } else { json!(true) };
    if let Ok(at) = std::fs::read_to_string("gap.txt") {
        let look = "df \"$0\" > /dev/null; ls \"$0\" > /dev/null; cat \"$0\" > /dev/null; touch state/new";
        let _ = std::process::Command::new("/bin/sh").args(["-c", look, &at]).status();
    }
    std::fs::write("state/loaded", "").expect("its state");
    if Path::new("slow.txt").exists() {
        std::thread::sleep(Duration::from_secs(60));
    }
    hello(None);
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.expect("a line")).expect("a request");
        let asked = request["answer"]["questions"].as_array().expect("only questions");
        say(&json!({"answers": asked.iter().map(|one| answer(&units, one, &complete, odd)).collect::<Vec<_>>()}));
    }
}

fn main() {
    let arguments: Vec<String> = std::env::args().skip(1).collect();
    if arguments.first().is_some_and(|one| one == "load") {
        return load_alone();
    }
    if Path::new("mute.txt").exists() {
        // A plug-in that says which plug-in it is at its first start and never after: it waits until its input ends.
        if Path::new("state/greeted").exists() {
            return stdin().lock().lines().for_each(drop);
        }
        std::fs::create_dir_all("state").and_then(|()| std::fs::write("state/greeted", "")).expect("its state");
    }
    let this = std::env::current_exe().expect("this").display().to_string();
    let named = |words: String| json!(words.split_whitespace().collect::<Vec<_>>());
    let command = std::fs::read_to_string("load-command.txt").map_or(json!([this, "load"]), named);
    let word = json!({"command": command, "leaves_out": ["state"]});
    hello(arguments.iter().any(|one| one == "--load").then_some(word));
    let mut worker = Path::new("hold.txt").exists().then(hold);
    let units = load();
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.expect("a line")).expect("a request");
        if let Some(asked) = request["answer"]["questions"].as_array() {
            say(
                &json!({"answers": asked.iter().map(|one| answer(&units, one, &json!(true), false)).collect::<Vec<_>>()}),
            );
            continue;
        }
        for unit in request["run"]["units"].as_array().into_iter().flatten() {
            let name = unit["unit"].as_str().expect("its name");
            std::fs::create_dir_all("state").expect("its state");
            for (log, line) in [("state/ran.log", &json!(name)), ("state/why.log", &unit["why"])] {
                let log = std::fs::OpenOptions::new().create(true).append(true).open(log);
                let line = line.as_str().map_or_else(|| line.to_string(), str::to_owned);
                writeln!(log.expect("its log"), "{line}").expect("its log");
            }
            if name == "touch" {
                touch();
            }
            if let Some(other) = name.strip_prefix("write_") {
                std::thread::sleep(Duration::from_millis(300));
                std::fs::create_dir_all("params").expect("params");
                std::fs::write(format!("params/{other}.txt"), "written").expect("params");
            }
            let mut outputs = json!({"out": {"path": format!("out/{name}.txt")}});
            if let Some(other) = name.strip_prefix("count_") {
                count(other);
                let given = format!("given/{other}.txt");
                incremental::clock::settle(&[PathBuf::from(&given)]);
                outputs["given"] = json!({"path": given});
            }
            let param = format!("{}{}", param(&units, name).unwrap_or_default(), lazy(name));
            let (input, out) = (format!("in/{name}.txt"), format!("out/{name}.txt"));
            std::fs::create_dir_all("out").expect("out");
            std::fs::write(&out, format!("{param}{}", std::fs::read_to_string(&input).unwrap_or_default()))
                .expect("out");
            incremental::clock::settle(&[PathBuf::from(&out)]);
            let mut asked = json!([[{"own": ["param", name]}, param], {"file": input}]);
            if Path::new("apart.txt").exists() {
                asked = json!([{"file": input}]);
            }
            let complete = if name.starts_with("loose_") { json!("it left a process running") } else { json!(true) };
            let mut ran = json!({"unit": name, "ended": "done", "outputs": outputs, "asked": asked,
                "complete": complete, "observed_by": "plug-in"});
            if name.starts_with("fails_") {
                (ran["ended"], ran["outputs"]) = (json!("failed"), json!({}));
            }
            say(&json!({"ran": ran}));
        }
        say(&json!({"done": request["run"]["id"]}));
    }
    if let Some(worker) = worker.as_mut() {
        let _ = worker.kill();
        let _ = worker.wait();
    }
}
