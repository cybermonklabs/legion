//! After each edit, a run with the old store leaves what a run from nothing leaves, and no unit runs again with what an
//! earlier run of it has read. The plug-in is this file, started again. It notes each thing that it reads.
//!
//! The second test edits the project while the engine works. Each line between the engine and the plug-in lies between two
//! looks at the project, so it makes an edit at each of these moments in turn, and undoes it at a later one or not.
#![allow(missing_docs)]

use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::{BufRead, Write};
use std::path::Path;
use std::process::Command;
use std::sync::atomic::{AtomicUsize, Ordering};

/// One of the moments at which the project can change while the engine works. At those that `AIM` names, the project becomes
/// the one in that file.
fn moment() {
    static COUNT: AtomicUsize = AtomicUsize::new(0);
    let now = COUNT.fetch_add(1, Ordering::Relaxed).to_string();
    let aims = std::env::var("AIM").unwrap_or_default();
    for file in aims.lines().filter_map(|aim| aim.strip_prefix(&now)?.strip_prefix(' ')) {
        put(&serde_json::from_str(&fs::read_to_string(file).unwrap()).unwrap(), Path::new(""));
    }
    if let Some(moments) = std::env::var_os("MOMENTS") {
        fs::write(moments, now).unwrap();
    }
}

fn text(value: &Value) -> &str {
    value.as_str().unwrap_or_default()
}

fn own(kind: &str, of: &str) -> Value {
    json!({"own": [kind, of]})
}

fn names(path: impl AsRef<Path>) -> Vec<String> {
    let entries = fs::read_dir(path).into_iter().flatten().flatten();
    entries.map(|entry| entry.file_name().into_string().unwrap()).collect::<BTreeSet<_>>().into_iter().collect()
}

/// All that is at a path, as a reader of it sees it.
fn content(path: &Path) -> String {
    if path.is_dir() {
        let below = names(path).into_iter().map(|name| format!("{name:?}: {}", content(&path.join(&name))));
        return format!("[{}]", below.collect::<Vec<_>>().join(", "));
    }
    fs::read_to_string(path).map_or("nothing".to_owned(), |text| format!("{text:?}"))
}

fn lines(path: &str) -> Vec<String> {
    fs::read_to_string(path).unwrap_or_default().lines().map(str::to_owned).collect()
}

/// The units that `maker` made. `made x` reads `src/x`.
fn made() -> Vec<String> {
    lines("out/maker/text").iter().filter_map(|line| Some(format!("made {}", line.strip_prefix("make ")?))).collect()
}

fn definition(unit: &str) -> Value {
    let path = unit.strip_prefix("made ").map(|name| format!("src/{name}"));
    let made = path.map(|path| json!({"unit": unit, "reads": [{"file": path}]}));
    made.unwrap_or_else(|| serde_json::from_str(&lines(&format!("units/{unit}")).concat()).unwrap())
}

fn see(question: &Value, asker: Option<&str>) -> Value {
    let (kind, of) = question.as_object().unwrap().iter().next().unwrap();
    match kind.as_str() {
        "file" | "tree" => json!(content(text(of).as_ref())),
        "dir" => json!(names(text(of))),
        "variable" => json!(std::env::var(text(of)).ok()),
        "output" => json!(content(format!("out/{}/{}", text(&of[0]), text(&of[1])).as_ref())),
        _ => answer(question, asker, true)["answer"].clone(),
    }
}

fn answer(question: &Value, asker: Option<&str>, has_values: bool) -> Value {
    let layer = |answer: String, rests_on: &[Value]| json!({"answer": answer, "rests_on": rests_on, "complete": true});
    let file = |path: &String| json!({ "file": path });
    let (kind, of) = question.as_object().unwrap().iter().next().unwrap();
    let (first, second) = text(&of[1]).split_once(' ').unwrap_or((text(&of[1]), ""));
    match (kind.as_str(), text(&of[0])) {
        ("may_keep", _) => json!((definition(text(of))["keep"] != false).then_some("yes")),
        ("asks", _) => {
            let known = Some(definition(text(of))).filter(|unit| unit["known"] == true);
            let known = known.map_or(json!([]), |unit| unit["reads"].clone());
            json!({"value": {"asks": known}, "rests_on": [file(&format!("units/{}", text(of)))], "complete": true})
        }
        ("units", _) if of.is_null() => {
            let all = names("units").into_iter().map(|unit| {
                let mut unit = definition(&unit);
                unit.as_object_mut().unwrap().retain(|key, _| !["reads", "known", "part", "keep"].contains(&&**key));
                unit
            });
            json!({"value": all.collect::<Vec<_>>(), "rests_on": [{"tree": "units"}], "complete": true})
        }
        ("units", _) => {
            let all: Vec<Value> = made().iter().map(|unit| json!({ "unit": unit })).collect();
            json!({"value": all, "rests_on": [{"output": ["maker", "text"]}], "complete": true})
        }
        (_, "line") => {
            let line = lines(second).into_iter().nth(first.parse().unwrap());
            layer(line.unwrap_or_default(), &[file(&second.to_owned())])
        }
        (_, "words") => {
            json!({"answer": lines(first).join(" "), "value": lines(first), "rests_on": [{"file": first}], "complete": true})
        }
        (_, "has") => {
            let files: Vec<String> = names(second).iter().map(|name| format!("{second}/{name}")).collect();
            let mut rests_on: Vec<Value> = files.iter().map(|path| own("words", path)).collect();
            if !has_values && !rests_on.is_empty() {
                return json!({ "first": rests_on });
            }
            rests_on.push(json!({ "dir": second }));
            let has = files.into_iter().filter(|path| lines(path).iter().any(|word| word == first));
            layer(has.collect::<Vec<_>>().join(" "), &rests_on)
        }
        (_, "result") => {
            let order = asker.map(|asker| lines(&format!("askers/{asker}")).join(" ")).unwrap_or_default();
            let mut rests_on = vec![json!({ "made": null })];
            rests_on.extend(asker.map(|asker| own("order", asker)));
            let mut layer = layer(content(format!("out/{first}/text").as_ref()) + &order, &rests_on);
            layer["by_asker"] = json!(asker.is_none());
            layer
        }
        (_, "order") => layer(lines(&format!("askers/{first}")).join(" "), &[file(&format!("askers/{first}"))]),
        _ => {
            let order = asker.map(|asker| lines(&format!("askers/{asker}")));
            let dirs = order.unwrap_or_else(|| vec!["src/d".to_owned(), "src/e".to_owned()]);
            let paths: Vec<String> = dirs.iter().map(|dir| format!("{dir}/{first}")).collect();
            let found = paths.iter().filter(|path| Path::new(path).exists());
            let mut found: Vec<String> = found.map(|path| path.clone() + " " + &content(path.as_ref())).collect();
            let mut rests_on: Vec<Value> = paths.iter().map(file).collect();
            rests_on.extend(asker.map(|asker| own("order", asker)));
            found.truncate(if asker.is_some() { 1 } else { 2 });
            let mut layer = layer(found.join(" "), &rests_on);
            layer["by_asker"] = json!(asker.is_none());
            layer
        }
    }
}

fn run(unit: &str) -> Value {
    let definition = definition(unit);
    let mut reads = definition["reads"].as_array().unwrap().clone();
    reads.extend(made().iter().filter(|_| unit == "all").map(|unit| json!({"output": [unit, "text"]})));
    let (mut all, mut parts) = (definition.to_string() + "\n", Vec::new());
    let mut asked = vec![json!({"file": format!("units/{unit}")})];
    for question in &reads {
        let seen = see(question, definition["asker"].as_str());
        all += &format!("{seen}\n");
        match question["own"][0].as_str() {
            Some("line") if definition["part"] == true => {
                let path = text(&question["own"][1]).split_once(' ').unwrap().1;
                parts.push(json!({"files": [path], "asked": [[question, seen]]}));
            }
            Some(_) => asked.push(json!([question, seen])),
            None => asked.push(question.clone()),
        }
    }
    moment();
    let mut log = fs::File::options().append(true).create(true).open(std::env::var("LOG").unwrap()).unwrap();
    writeln!(log, "{}", json!([unit, all, definition["keep"] != false])).unwrap();
    if unit == "maker" {
        all = lines("src/a").into_iter().collect::<BTreeSet<_>>().iter().map(|line| format!("make {line}\n")).collect();
    }
    let home = format!("out/{unit}");
    let _ = fs::remove_dir_all(&home);
    fs::create_dir_all(format!("{home}/tree/empty")).unwrap();
    fs::write(format!("{home}/text"), &all).unwrap();
    fs::write(format!("{home}/tree/{}", all.len() % 3), "").unwrap();
    // The line comes after the clock moved since these writes, as with every plug-in.
    incremental::clock::settle(&[format!("{home}/text").into(), format!("{home}/tree").into()]);
    let outputs = json!({"text": {"path": format!("{home}/text")}, "tree": {"path": format!("{home}/tree")}});
    json!({"ran": {"unit": unit, "ended": "done", "outputs": outputs, "asked": asked, "parts": parts, "complete": true,
        "observed_by": "plug-in"}})
}

/// Not a test where nobody asks for the plug-in. The test harness writes to the standard output, so this writes to 3.
#[test]
fn the_plugin() {
    if std::env::var_os("LOG").is_none() {
        return;
    }
    let mut out = fs::File::options().write(true).open("/dev/fd/3").unwrap();
    let mut say = |reply: Value| {
        moment();
        writeln!(out, "{reply}").unwrap();
        moment();
    };
    let askers = std::env::var_os("ASKERS").is_some();
    say(json!({"plugin": {"speaks": 3, "name": "random", "version": "1", "askers": askers}}));
    for line in std::io::stdin().lock().lines() {
        let request: Value = serde_json::from_str(&line.unwrap()).unwrap();
        moment();
        let (ask, run_these) = (&request["answer"], &request["run"]);
        if let Some(asked) = ask["questions"].as_array() {
            let answer = |question| answer(question, ask["asker"].as_str(), ask["values"] != json!([]));
            say(json!({"answers": asked.iter().map(answer).collect::<Vec<_>>()}));
        } else if let Some(many) = request["answer_many"].as_array() {
            let of_asker = |one: &Value| {
                let answer = |question| answer(question, one["asker"].as_str(), false);
                one["questions"].as_array().unwrap().iter().map(answer).collect::<Vec<_>>()
            };
            say(json!({"answers": many.iter().flat_map(of_asker).collect::<Vec<_>>()}));
        } else {
            run_these["units"].as_array().unwrap().iter().for_each(|unit| say(run(text(&unit["unit"]))));
            say(json!({"done": run_these["id"]}));
        }
    }
}

struct Random(u64);

impl Random {
    fn below(&mut self, limit: usize) -> usize {
        self.0 = self.0.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
        (self.0 >> 33) as usize % limit
    }
    fn pick<'a>(&mut self, all: &[&'a str]) -> &'a str {
        all[self.below(all.len())]
    }
    fn lines(&mut self) -> String {
        (0..1 + self.below(3)).map(|_| self.pick(&["a\n", "b\n", "c\n", "x\n"])).collect()
    }
    fn unit(&mut self, number: usize) -> String {
        let mut unit = json!({"unit": number.to_string(), "known": self.below(2) > 0, "part": self.below(2) > 0});
        (unit["keep"], unit["reads"]) = (json!(self.below(12) > 0), json!([{"file": self.pick(&FILES)}]));
        if number > 0 && self.below(3) > 0 {
            let need = self.below(number).to_string();
            unit["needs"] = json!([need]);
            let output = json!({"output": [need, self.pick(&["text", "tree"])]});
            unit["reads"] = json!([unit["reads"][0], if self.below(2) > 0 { own("result", &need) } else { output }]);
            unit["asker"] = json!(["A", "B"][number % 2]);
            unit["standpoint"] = own("order", text(&unit["asker"]));
        }
        for _ in 0..1 + self.below(3) {
            let (path, dir) = (self.pick(&FILES), self.pick(&["src", "src/d", "src/e"]));
            let read = match self.below(8) {
                kind @ 0..4 => {
                    let of = [path, dir, dir, "V"][kind];
                    json!({ (["file", "dir", "tree", "variable"][kind]): of })
                }
                4 => own("line", &format!("{} {path}", self.below(3))),
                5 => own("has", self.pick(&["a src/d", "b src/d", "a src/e"])),
                _ => {
                    unit["asker"] = json!(["A", "B"][number % 2]);
                    unit["standpoint"] = own("order", text(&unit["asker"]));
                    own("sees", self.pick(&["a", "b", "c"]))
                }
            };
            unit["reads"].as_array_mut().unwrap().push(read);
        }
        unit.to_string()
    }
}

/// The files of a project, and its variable as `$V`.
type Project = BTreeMap<String, String>;

const FILES: [&str; 9] = ["src/a", "src/b", "src/c", "src/d/a", "src/d/b", "src/e/a", "src/e/b", "src/e/c", "src/none"];
const ORDERS: [&str; 3] = ["src/d\nsrc/e\n", "src/e\nsrc/d\n", "src/e\n"];

fn edit(random: &mut Random, project: &mut Project, before: &mut Vec<Project>, root: &Path) -> String {
    let (kind, path, number) = (random.below(12), random.pick(&FILES), random.below(8));
    let mut put = |path: &str, text: String| drop(project.insert(path.to_owned(), text));
    match kind {
        0..=2 => put(path, random.lines()),
        3 => put("$V", random.lines()),
        4 => put(random.pick(&["askers/A", "askers/B"]), random.pick(&ORDERS).to_owned()),
        5 => put(&format!("units/{number}"), random.unit(number)),
        6 => drop(project.remove(path)),
        7 => drop(project.remove("src/c").map(|text| project.insert("src/none".to_owned(), text))),
        8 => project.clone_from(&before[random.below(before.len())]),
        9 => drop(fs::write(root.join(format!("out/{number}/text")), "by hand")),
        10 => drop(fs::remove_dir_all(root.join(format!("out/{number}/tree")))),
        _ => drop(fs::remove_file(root.with_file_name("store").join(random.pick(&["layers", "stamps"])))),
    }
    before.push(project.clone());
    format!("{kind} {path} {number}")
}

/// Makes the files of the project what they should be, and touches no other.
fn put(project: &Project, root: &Path) {
    FILES.iter().filter(|path| !project.contains_key(**path)).for_each(|path| drop(fs::remove_file(root.join(path))));
    for (path, text) in project.iter().map(|(path, text)| (root.join(path), text)) {
        if fs::read_to_string(&path).ok().as_ref() != Some(text) {
            fs::create_dir_all(path.parent().unwrap()).unwrap();
            fs::write(path, text).unwrap();
        }
    }
}

/// The engine for this project.
fn command(project: &Project, root: &Path, jobs: usize) -> Command {
    let (store, log) = (root.with_file_name("store"), root.with_file_name("log"));
    let _ = fs::remove_file(&log);
    let mut engine = Command::new(env!("CARGO_BIN_EXE_incremental-engine"));
    engine.args(["run", "--jobs", &jobs.to_string(), "--store"]).arg(store).arg("--root").arg(root);
    engine.args(["--", "sh", "-c", "exec \"$0\" --exact the_plugin --nocapture 3>&1 >/dev/null"]);
    engine.arg(std::env::current_exe().unwrap()).env("LOG", &log);
    if jobs.is_multiple_of(2) {
        engine.env("ASKERS", "");
    }
    engine.envs(project.get("$V").map(|text| ("V", text)));
    engine
}

/// Runs the engine for this project. Gives what the plug-in ran: each unit, with all that it read and whether it may be kept.
fn engine(project: &Project, root: &Path, jobs: usize) -> Vec<(String, String, bool)> {
    put(project, root);
    let output = command(project, root, jobs).output().unwrap();
    assert!(output.status.success(), "{output:?}");
    let log = fs::read_to_string(root.with_file_name("log")).unwrap_or_default();
    log.lines().map(|line| serde_json::from_str(line).unwrap()).collect()
}

/// A project with its first files.
fn start(random: &mut Random) -> Project {
    let all = r#"{"unit": "all", "needs": ["maker"], "reads": [{"output": ["maker", "text"]}]}"#;
    let maker = r#"{"unit": "maker", "makes": true, "reads": [{"file": "src/a"}]}"#;
    let units = [("units/all", all), ("units/maker", maker)];
    let mut project: Project = units.map(|(path, unit)| (path.to_owned(), unit.to_owned())).into();
    project.extend(FILES[..8].iter().map(|path| ((*path).to_owned(), random.lines())));
    let always = ["askers/A", "askers/B", "src/d/always", "src/e/always"];
    project.extend(always.map(|path| (path.to_owned(), ORDERS[0].to_owned())));
    project.extend((0..8).map(|number| (format!("units/{number}"), random.unit(number))));
    project
}

/// The outputs of each unit.
fn outputs(root: &Path) -> BTreeMap<String, String> {
    names(root.join("out")).into_iter().map(|unit| (unit.clone(), content(&root.join("out").join(unit)))).collect()
}

fn holds_for(seed: u64, steps: usize) {
    let dir = std::env::temp_dir().join(format!("incremental-property-{}-{seed}", std::process::id()));
    let (root, fresh, mut random) = (dir.join("old/project"), dir.join("fresh/project"), Random(seed));
    let mut project = start(&mut random);
    let (mut before, mut edits) = (vec![project.clone()], vec!["start".to_owned()]);
    let mut read = BTreeMap::<String, Vec<String>>::new();
    for _ in 0..steps {
        let ran = engine(&project, &root, 1 + random.below(4));
        engine(&project, &fresh, 1);
        for unit in names(fresh.join("out")) {
            let [now, judge] = [&root, &fresh].map(|root| content(&root.join("out").join(&unit)));
            assert_eq!(now, judge, "seed {seed}: the outputs of {unit} after {edits:?}");
        }
        fs::remove_dir_all(dir.join("fresh")).unwrap();
        for (unit, all, may_be_kept) in ran {
            let old = read.entry(unit.clone()).or_default();
            let needless = may_be_kept && old.iter().rev().take(16).any(|one| *one == all);
            assert!(!needless, "seed {seed}: {unit} ran again for nothing after {edits:?}");
            old.push(all);
        }
        for _ in 0..1 + random.below(2) {
            edits.push(edit(&mut random, &mut project, &mut before, &root));
        }
    }
    fs::remove_dir_all(dir).unwrap();
}

#[test]
fn a_run_after_any_edit_leaves_what_a_run_from_nothing_leaves() {
    std::thread::scope(|scope| (1..=8).for_each(|seed| drop(scope.spawn(move || holds_for(seed, 12)))));
}

/// Makes an edit at every `step`th moment of a run, from the `first` on. Then two runs, for the edited project and for the one
/// before, have to leave what runs from nothing leave. The second of them finds what the first did not look at.
fn holds_at_each_moment(seed: u64, first: usize, step: usize) -> usize {
    let dir = std::env::temp_dir().join(format!("incremental-aimed-{}-{seed}", std::process::id()));
    let (root, mut random) = (dir.join("old/project"), Random(seed));
    let mut project = start(&mut random);
    let mut before = vec![project.clone()];
    for _ in 0..3 {
        engine(&project, &root, 1 + random.below(4));
        edit(&mut random, &mut project, &mut before, &root);
    }
    let (jobs, mut edited, mut how) = (1 + random.below(4), project.clone(), String::new());
    // A variable of a process does not change while it runs.
    while edited == project || edited.get("$V") != project.get("$V") {
        edited.clone_from(&project);
        how = edit(&mut random, &mut edited, &mut before.clone(), &root);
    }
    let states = [&project, &edited].map(|state| {
        let fresh = dir.join("fresh/project");
        engine(state, &fresh, 1);
        let judge = outputs(&fresh);
        fs::remove_dir_all(dir.join("fresh")).unwrap();
        (state, judge)
    });
    let files = ["before", "edited"].map(|name| dir.join(name));
    for (file, (state, _)) in files.iter().zip(&states) {
        fs::write(file, serde_json::to_string(state).unwrap()).unwrap();
    }
    let (case, moments) = (dir.join("case/project"), dir.join("moments"));
    let aimed = |aims: &str| {
        let _ = fs::remove_dir_all(dir.join("case"));
        assert!(Command::new("cp").arg("-a").args([dir.join("old"), dir.join("case")]).status().unwrap().success());
        put(&project, &case);
        let done = command(&project, &case, jobs).env("AIM", aims).env("MOMENTS", &moments).output().unwrap();
        assert_ne!(done.status.code(), Some(2), "seed {seed}, {how}, at {aims:?}: {done:?}");
        fs::read_to_string(&moments).unwrap().parse::<usize>().unwrap()
    };
    let last = aimed("");
    let mut count = 0;
    for at in (first..=last).step_by(step) {
        let undone = (random.below(2) > 0).then(|| at + 1 + random.below(last + 1 - at));
        let undo = undone.map_or(String::new(), |undone| format!("{undone} {}\n", files[0].display()));
        let ended = aimed(&format!("{at} {}\n{undo}", files[1].display()));
        // The run can be shorter than the one without an edit.
        let is_undone = undone.is_some_and(|undone| undone <= ended) || at > ended;
        for (state, judge) in [usize::from(!is_undone), usize::from(is_undone)].map(|state| &states[state]) {
            engine(state, &case, jobs);
            let now = outputs(&case);
            for (unit, judge) in judge {
                let what =
                    format!("seed {seed}, {how}, at {at} of {last}, undone at {undone:?}: the outputs of {unit}");
                assert_eq!(now.get(unit), Some(judge), "{what}");
            }
        }
        count += 1;
    }
    fs::remove_dir_all(dir).unwrap();
    count
}

#[test]
fn an_edit_at_any_moment_of_a_run_is_seen_by_the_next() {
    // Each seed takes other moments, and all together every seventh.
    std::thread::scope(|scope| {
        (1..=8).for_each(|seed| drop(scope.spawn(move || holds_at_each_moment(seed, seed as usize % 7, 7))));
    });
}
