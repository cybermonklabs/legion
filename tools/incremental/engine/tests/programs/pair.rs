//! A plug-in with two units, `a` and `b`, that run at once, each in a process of its own. Its argument says what they do, one order
//! after the other: `a read r/f; b write r/f new; a read r/f`. Each order has its moment, so neither unit waits for the other, and
//! nobody hears that one comes after the other. `both <a's order>|<b's order>` gives one moment to two. After `end` a unit is over, and
//! its process goes on, and at a moment of `nobody` none of them does anything: the recorder reads the files of a unit at its end, and the
//! other one waits for that. A unit says what each of its orders gave, or `late` where one came after its moment.

use serde_json::{Value, json};
use std::fs;
use std::io::{BufRead, Read, Write, stdin, stdout};
use std::path::PathBuf;
use std::process::{Command, Stdio};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

/// From one order to the next, and how long the first one waits for both processes to be there, in milliseconds.
const STEP: u64 = 100;
const FIRST: u64 = 2000;

fn now() -> Duration {
    SystemTime::now().duration_since(UNIX_EPOCH).expect("a time after 1970")
}

fn mark(word: &str, unit: &str) {
    if let Some(at) = std::env::var_os("INCREMENTAL_MARK") {
        let _ = PathBuf::from(at).join(word).join(unit).exists();
    }
}

/// What this order gives, by the error's name where there is one.
fn does(order: &str, held: &mut Vec<fs::File>) -> std::io::Result<String> {
    let (word, rest) = order.split_once(' ').unwrap_or((order, ""));
    let (one, other) = rest.split_once(' ').unwrap_or((rest, ""));
    let mut text = String::new();
    match word {
        "read" => text = fs::read_to_string(one)?,
        "stat" => text = format!("{} bytes", fs::metadata(one)?.len()),
        "open" => held.push(fs::File::open(one)?),
        "get" => drop(held.last_mut().expect("an open file").read_to_string(&mut text)?),
        "write" => fs::write(one, other)?,
        "remove" => fs::remove_file(one)?,
        "clear" => fs::remove_file(one).or_else(|_| fs::remove_dir(one))?,
        "mkdir" => fs::create_dir(one)?,
        "rename" => fs::rename(one, other)?,
        "symlink" => std::os::unix::fs::symlink(one, other)?,
        "goes" => std::env::set_current_dir(one)?,
        _ => panic!("no unit does {order}"),
    }
    Ok(text)
}

fn work(unit: &str, first: u64, orders: &str) -> Vec<String> {
    let (mut said, mut held, mut is_over) = (Vec::new(), Vec::new(), false);
    mark("begin", unit);
    for (number, order) in (0..).zip(orders.split("; ")) {
        let (who, order) = order.split_once(' ').expect("who does what");
        let order = match (who, order.split_once('|')) {
            ("both", Some((a, b))) => {
                if unit == "a" {
                    a
                } else {
                    b
                }
            }
            _ if who == unit => order,
            _ => continue,
        };
        let at = Duration::from_millis(first + STEP * number);
        std::thread::sleep(at.saturating_sub(now() + Duration::from_millis(1)));
        while now() < at {
            std::hint::spin_loop();
        }
        if now() - at > Duration::from_millis(STEP / 2) {
            said.push("late".to_owned());
        }
        if order == "end" {
            mark("end", unit);
            is_over = true;
        } else {
            said.push(does(order, &mut held).unwrap_or_else(|error| error.kind().to_string()));
        }
    }
    if !is_over {
        mark("end", unit);
    }
    said
}

fn say(reply: &Value) {
    let mut out = stdout().lock();
    writeln!(out, "{reply}").and_then(|()| out.flush()).expect("the engine reads");
}

fn main() {
    let words: Vec<String> = std::env::args().skip(1).collect();
    if let [is_unit, unit, first, orders] = &words[..] {
        assert_eq!(is_unit, "unit");
        return print!("{}", json!(work(unit, first.parse().expect("a moment"), orders)));
    }
    say(&json!({"plugin": {"speaks": 3, "name": "pair", "version": "1", "takes": 2}}));
    let mut first = 0;
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.expect("a line")).expect("a request");
        if let Some(asked) = request["answer"]["questions"].as_array() {
            let answer = |question: &Value| match question {
                _ if question.get("units").is_some() => json!({"value": [{"unit": "a"}, {"unit": "b"}]}),
                _ if question.get("asks").is_some() => json!({"value": {}}),
                _ => json!("yes"),
            };
            say(&json!({"answers": asked.iter().map(answer).collect::<Vec<_>>()}));
            continue;
        }
        // Both requests come right after each other, and their units begin at the same moment.
        let millis = u64::try_from(now().as_millis()).expect("a moment");
        if millis + FIRST / 2 > first {
            first = millis + FIRST;
        }
        let (id, units, orders) = (request["run"]["id"].clone(), request["run"]["units"].clone(), words[0].clone());
        std::thread::spawn(move || {
            let start = |unit: &Value| {
                let unit = unit["unit"].as_str().expect("its name").to_owned();
                let mut process = Command::new(std::env::current_exe().expect("this"));
                process.args(["unit", &unit, &first.to_string(), &orders]).stdout(Stdio::piped());
                (unit, process.spawn().expect("a process for a unit"))
            };
            let started: Vec<_> = units.as_array().expect("its units").iter().map(start).collect();
            for (unit, process) in started {
                let said = process.wait_with_output().expect("its end").stdout;
                let found = json!({"found": {"text": String::from_utf8(said).expect("a text")}});
                say(&json!({"ran": {"unit": unit, "ended": "done", "outputs": found}}));
            }
            say(&json!({"done": id}));
        });
    }
}
