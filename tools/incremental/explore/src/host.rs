//! The same property where a host holds the order: `hosted <seed> <steps> <lo-hi units>`.
#![allow(dead_code)]
#[path = "prop.rs"]
mod prop;
use model::*;
use prop::{World, compare, copy_inputs, ends};
use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::{BufRead, BufReader, Write};
use std::path::PathBuf;
use std::process::{Child, ChildStdin, ChildStdout, Command, Stdio};

struct Talk {
    child: Child,
    to: Option<ChildStdin>,
    from: BufReader<ChildStdout>,
}
impl Talk {
    fn start(world: &World, program: &PathBuf, args: &[&str], log: &str) -> Talk {
        let mut c = Command::new(program);
        c.args(args).env_clear().envs(&world.vars).envs(std::env::var_os("FOUND").map(|v| ("FOUND", v)));
        if let Some(fault) = std::env::var_os("PLANT") {
            c.env("PLANT", fault);
        }
        c.env("PATH", format!("{}:/usr/bin:/bin", world.w.join("bin").display()));
        c.env("PROP_LOG", log).env("PROP_STYLE", world.style.to_string()).env("PROP_TMP", world.base.join("tmp"));
        fs::create_dir_all(world.base.join("tmp")).unwrap();
        let mut child = c.current_dir(&world.w).stdin(Stdio::piped()).stdout(Stdio::piped()).spawn().unwrap();
        Talk { to: child.stdin.take(), from: BufReader::new(child.stdout.take().unwrap()), child }
    }
    fn say(&mut self, v: &Value) {
        let to = self.to.as_mut().unwrap();
        writeln!(to, "{v}").unwrap();
        to.flush().unwrap();
    }
    fn hear(&mut self) -> Value {
        let mut line = String::new();
        self.from.read_line(&mut line).unwrap();
        serde_json::from_str(&line).unwrap_or_else(|e| panic!("{e}: {line:?}"))
    }
    /// The verdicts up to `done`.
    fn verdicts(&mut self, bad: &mut Vec<String>) -> Vec<(String, Value)> {
        let mut all = vec![];
        loop {
            let v = self.hear();
            if v == json!("done") {
                return all;
            }
            if v.get("failed").is_some() {
                bad.push(format!("the engine says {v}"));
                return all;
            }
            all.push((s(&v["verdict"]["unit"]).to_owned(), v["verdict"]["verdict"].clone()));
        }
    }
    fn end(mut self) -> i32 {
        self.to = None;
        self.child.wait().unwrap().code().unwrap_or(-1)
    }
}

/// What the plug-in would list for a definition.
fn listed(d: &Value) -> Value {
    let mut u = json!({"unit": d["unit"]});
    for k in ["needs", "asker", "makes", "beside"] {
        if !d[k].is_null() {
            u[k] = d[k].clone();
        }
    }
    if d["view"] == json!(true) {
        u["standpoint"] = own("view", s(&d["asker"]));
    }
    u
}

fn main() {
    let a: Vec<String> = std::env::args().collect();
    let (seed, steps): (u64, usize) = (a[1].parse().unwrap(), a[2].parse().unwrap());
    let (lo, hi) = a[3].split_once('-').unwrap();
    let base = PathBuf::from(std::env::var("PROP_DIR").unwrap()).join(format!("h{seed}"));
    let mut world = World::new(base.clone(), seed);
    let mut r = Rng(seed);
    world.generate(&mut r, lo.parse().unwrap(), hi.parse().unwrap());
    let mut counts: BTreeMap<String, usize> = BTreeMap::new();
    let mut edits = vec![];
    let mut seen: BTreeMap<String, Vec<(Value, bool)>> = BTreeMap::new();
    for step in 0..steps {
        edits.push(if step == 0 { "start".to_owned() } else { world.edit(&mut r) });
        world.style = r.next();
        let mut bad: Vec<String> = vec![];
        let log = base.join("log");
        let _ = fs::remove_file(&log);
        let (store, root) = (world.store.display().to_string(), world.w.display().to_string());
        let plug = world.plug.display().to_string();
        let found = std::env::var_os("FOUND").is_some();
        let args: &[&str] = if found {
            &["host", "--store", &store, "--root", &root, "--maker", "prop=2"]
        } else {
            &["host", "--store", &store, "--root", &root, "--", &plug]
        };
        let mut engine = Talk::start(&world, &world.engine, args, base.join("nolog").to_str().unwrap());
        let mut worker = Talk::start(&world, &world.plug, &[], log.to_str().unwrap());
        worker.hear();
        let each_time = r.odds(50);
        let mut units: BTreeMap<String, Value> =
            definitions(&world.w, "units").into_iter().map(|(_, d)| (s(&d["unit"]).to_owned(), d)).collect();
        let mut made: BTreeMap<String, Vec<String>> = BTreeMap::new();
        let mut end: BTreeMap<String, &str> = BTreeMap::new();
        let mut id = 0;
        loop {
            let settled = |u: &String| end.contains_key(u) && made.get(u).into_iter().flatten().all(|m| end.contains_key(m));
            let good = |u: &String| {
                std::iter::once(u).chain(made.get(u).into_iter().flatten()).all(|u| !matches!(end[u], "failed" | "no run"))
            };
            let ready: Vec<String> = units
                .iter()
                .filter(|(u, d)| !end.contains_key(*u) && list(&d["needs"]).iter().all(settled))
                .map(|(u, _)| u.clone())
                .collect();
            if ready.is_empty() {
                break;
            }
            let (can, not): (Vec<String>, Vec<String>) =
                ready.into_iter().partition(|u| list(&units[u]["needs"]).iter().all(good));
            for u in not {
                end.insert(u, "no run");
            }
            // The host may ask about some of the units that are ready, and about the others later.
            let mut can = can;
            if can.len() > 1 && r.odds(40) {
                can.truncate(1 + r.below(can.len()));
            }
            if can.is_empty() {
                continue;
            }
            if found {
                // All that the engine could ask of these units: what their definitions name, and what their runs asked.
                let mut of: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
                for u in &can {
                    let (d, all) = (&units[u], of.entry(s(&units[u]["asker"]).to_owned()).or_default());
                    all.extend([json!({"may_keep": u}), json!({"asks": u}), own("def", u.as_str())].map(|q| q.to_string()));
                    all.extend(d["asker"].as_str().map(|a| own("view", a).to_string()));
                    let ops = d["ops"].as_array().unwrap().iter().filter(|op| op[0] == "own");
                    all.extend(ops.map(|op| own(s(&op[1]), s(&op[2])).to_string()));
                    let before = seen.get(u).into_iter().flatten().flat_map(|(reads, _)| reads.as_object().unwrap().keys());
                    all.extend(before.filter(|q| q.starts_with("{\"own\"")).cloned());
                }
                let mut ask = |asker: Value, all: &[Value]| -> Vec<Value> {
                    worker.say(&json!({"answer": {"asker": asker, "questions": all, "values": []}}));
                    loop {
                        let v = worker.hear();
                        if let Some(answers) = v["answers"].as_array() {
                            let facts: Vec<Value> = all.iter().zip(answers).map(|(q, a)| json!([q, a])).collect();
                            engine.say(&json!({"found": {"asker": asker, "facts": facts}}));
                            return answers.clone();
                        }
                        engine.say(&v);
                    }
                };
                let all: BTreeSet<&String> = of.values().flatten().collect();
                let all: Vec<Value> = all.into_iter().map(|q| serde_json::from_str(q).unwrap()).collect();
                let answers = ask(Value::Null, &all);
                let by: BTreeSet<String> =
                    all.iter().zip(&answers).filter(|(_, a)| a["by_asker"] == json!(true)).map(|(q, _)| q.to_string()).collect();
                for (asker, all) in of.iter().filter(|(asker, _)| !asker.is_empty()) {
                    let all: Vec<Value> = all.intersection(&by).map(|q| serde_json::from_str(q).unwrap()).collect();
                    if !all.is_empty() {
                        ask(json!(asker), &all);
                    }
                }
            }
            engine.say(&json!({"hold": {"units": can.iter().map(|u| listed(&units[u])).collect::<Vec<_>>()}}));
            let verdicts = engine.verdicts(&mut bad);
            let mut run = vec![];
            let mut give = vec![];
            for (u, v) in verdicts {
                if v.get("keep").is_some() || v.get("restore").is_some() {
                    end.insert(u.clone(), if v.get("keep").is_some() { "kept" } else { "restored" });
                    give.push(u);
                } else {
                    run.push((u, v["run"].clone()));
                }
            }
            if !give.is_empty() {
                engine.say(&json!({"give": {"units": give}}));
                for (u, v) in engine.verdicts(&mut bad) {
                    if v.get("keep").is_none() {
                        end.remove(&u);
                        run.push((u, v["run"].clone()));
                    }
                }
            }
            while !run.is_empty() && bad.is_empty() {
                let todo: Vec<Value> = run.iter().map(|(u, why)| json!({"unit": u, "why": why})).collect();
                worker.say(&json!({"run": {"id": id, "units": todo}}));
                let mut again = false;
                loop {
                    let v = worker.hear();
                    if v.get("done").is_some() {
                        break;
                    }
                    engine.say(&v);
                    if let Some(ran) = v.get("ran") {
                        let u = s(&ran["unit"]).to_owned();
                        match s(&ran["ended"]) {
                            "not_run" => again = true,
                            how => {
                                end.insert(u.clone(), if how == "done" { "ran" } else { "failed" });
                                run.retain(|x| x.0 != u);
                            }
                        }
                    }
                }
                id += 1;
                if again || each_time {
                    engine.say(&json!("done"));
                    if engine.hear() != json!("done") {
                        bad.push("no `done` for `done`".into());
                    }
                }
            }
            if !bad.is_empty() {
                break;
            }
            for (u, d) in units.clone() {
                if d["makes"] == json!(true) && !made.contains_key(&u) && matches!(end.get(&u), Some(&("ran" | "kept" | "restored"))) {
                    let all = definitions(&world.w, &format!("out/{}/made", s(&d["id"])));
                    made.insert(u, all.iter().map(|(_, d)| s(&d["unit"]).to_owned()).collect());
                    units.extend(all.into_iter().map(|(_, d)| (s(&d["unit"]).to_owned(), d)));
                }
            }
        }
        if bad.is_empty() && !each_time {
            engine.say(&json!("done"));
            engine.hear();
        }
        let code = engine.end();
        worker.end();
        if code != 0 {
            bad.push(format!("the engine ended with {code}"));
        }
        // The wait before `ran` (contract draft 25): nothing edits the project while the engine works, so no newest record
        // may say that an output has the time of its unit's line, or changed after it.
        let (saw, unwaited) = world.unwaited(&world.store, &mut bad);
        *counts.entry(format!("units with a record: {saw}")).or_default() += 1;
        for (unit, why) in unwaited {
            bad.push(format!("the newest record of {unit:?} says: {why}"));
        }
        let (fresh, fstore) = (base.join("fresh"), base.join("fresh-store"));
        copy_inputs(&world.w, &fresh);
        let _ = fs::remove_dir_all(&fstore);
        let (_, fout, ferr) = world.engine(&fresh, &fstore, 4, &base.join("flog"), &[]);
        bad.extend(compare(&fresh, &world.w));
        let fe = ends(&fout);
        let class = |k: &str| if matches!(k, "kept" | "restored" | "ran") { "good".to_owned() } else { k.to_owned() };
        let mine: BTreeSet<(String, String)> = end.iter().map(|(u, k)| (u.clone(), class(k))).collect();
        let theirs: BTreeSet<(String, String)> = fe.iter().map(|(u, k)| (u.clone(), class(&k.0))).collect();
        if mine != theirs {
            bad.push(format!("other ends: {:?} {ferr}", mine.symmetric_difference(&theirs).collect::<Vec<_>>()));
        }
        for l in text(&log).lines() {
            let v: Value = serde_json::from_str(l).unwrap();
            if let Some(b) = v.get("bad").filter(|b| !s(b).starts_with("BESIDE")) {
                bad.push(format!("the plug-in says: {b}"));
            } else if v.get("ran").is_some() {
                let before = seen.entry(s(&v["ran"]).to_owned()).or_default();
                let good = v["usable"] == json!(true) && v["failed"] != json!(true);
                if good && before.iter().take(16).any(|(r, g)| *g && *r == v["reads"]) {
                    *counts.entry(format!("needless: {}", v["why"].to_string().chars().take(90).collect::<String>())).or_default() += 1;
                }
                before.insert(0, (v["reads"].clone(), good));
            }
        }
        for k in end.values() {
            *counts.entry((*k).to_owned()).or_default() += 1;
        }
        if !bad.is_empty() {
            println!("seed {seed} step {step}: {} differences", bad.len());
            edits.iter().rev().take(5).rev().for_each(|e| println!("  edit: {e}"));
            bad.iter().take(8).for_each(|b| println!("  {}", b.chars().take(400).collect::<String>()));
            std::process::exit(1);
        }
    }
    // A check that looked and found no record after any step of the seed saw nothing, so it cannot have passed.
    if counts.contains_key("units with a record: none") && !counts.contains_key("units with a record: some") {
        println!("seed {seed}: after no step did a unit have a record, so the clock check saw nothing; {counts:?}");
        std::process::exit(1);
    }
    println!("seed {seed}: {steps} steps clean; {counts:?}");
    let _ = fs::remove_dir_all(&base);
}
