//! A plug-in under the recorder. It declares nothing, so each keep here rests on what the engine itself saw.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::{Map, Scratch, engine_program, program, time};
use incremental::hidden::{Hidden, Key};
use incremental::message::{Answer, Question};
use incremental::world::{World, digest};
use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::{PermissionsExt, symlink};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

/// Runs these units with the program. Gives for each what it says: `kept`, `restored`, `ran`, and why.
struct Project {
    scratch: Scratch,
    units: Vec<&'static str>,
    options: Vec<&'static str>,
    level: Option<&'static str>,
    hands_out: bool,
    /// A program that starts the engine, with its words, such as `nice -n 1`.
    starter: Vec<&'static str>,
    /// The file of programs whose answers stand beside what the client accepts (`--answers`).
    answers: Option<PathBuf>,
    /// The file of the key with which values are hidden (`--key`).
    key: Option<PathBuf>,
    /// More variables that the engine gets.
    env: Vec<(&'static str, String)>,
}

impl Project {
    fn new(units: &[&'static str], options: &[&'static str]) -> Self {
        Self {
            scratch: Scratch::new(),
            units: units.to_vec(),
            options: options.to_vec(),
            level: None,
            hands_out: false,
            starter: Vec::new(),
            answers: None,
            key: None,
            env: Vec::new(),
        }
    }

    fn engine(&self, command: &str) -> Command {
        let mut engine = match self.starter.split_first() {
            Some((starter, words)) => {
                let mut starter = program(starter);
                starter.args(words).arg(env!("CARGO_BIN_EXE_incremental-engine"));
                starter
            }
            None => engine_program(),
        };
        engine.arg(command).arg("--store").arg(self.scratch.store_dir());
        engine.envs(self.level.map(|level| ("DEMO_LEVEL", level)));
        engine.envs(self.hands_out.then_some(("HAND_OUT", "1")));
        engine.envs(self.env.iter().map(|(name, value)| (*name, value)));
        engine
    }

    fn run(&self) -> BTreeMap<String, String> {
        self.said().0
    }

    /// What [`Project::run`] gives, and what the engine wrote to standard error.
    fn said(&self) -> (BTreeMap<String, String>, String) {
        let ran = self.output();
        let errors = String::from_utf8_lossy(&ran.stderr).into_owned();
        assert!(ran.status.success(), "{errors}");
        let lines = String::from_utf8(ran.stdout).unwrap();
        let line = |line: &str| {
            let (word, rest) = line.split_once(' ')?;
            let (unit, why) = rest.trim_start().split_once(": ")?;
            Some((unit.to_owned(), format!("{word}: {why}")))
        };
        (lines.lines().map(|one| line(one).unwrap()).collect(), errors)
    }

    /// The end of a run, whether the engine did its work or not.
    fn output(&self) -> std::process::Output {
        let mut engine = self.engine("run");
        engine.arg("--root").arg(self.scratch.path("")).args(&self.options);
        if let Some(file) = &self.answers {
            engine.arg("--answers").arg(file);
        }
        if let Some(file) = &self.key {
            engine.arg("--key").arg(file);
        }
        engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(&self.units);
        engine.output().unwrap()
    }

    /// The units that ran.
    fn ran(&self) -> Vec<String> {
        self.run().into_iter().filter(|(_, how)| how.starts_with("ran")).map(|(unit, _)| unit).collect()
    }

    fn records(&self, unit: &str) -> Vec<Value> {
        let shown = self.engine("show").arg(unit).output().unwrap();
        String::from_utf8(shown.stdout).unwrap().lines().map(|line| serde_json::from_str(line).unwrap()).collect()
    }
}

type Change = Box<dyn Fn(&Project)>;

const NONE: &[String] = &[];

#[test]
fn a_change_of_an_undeclared_file_or_variable_runs_what_used_it_and_nothing_else() {
    let units = ["file=read:config/extra.txt", "level=variable:DEMO_LEVEL", "other=read:other.txt"];
    let mut project = Project::new(&units, &["--watch", "--give", "DEMO_LEVEL"]);
    project.scratch.write("config/extra.txt", "one");
    project.scratch.write("other.txt", "one");
    project.level = Some("1");
    assert_eq!(project.ran(), ["file", "level", "other"]);
    let again = project.run();
    assert!(again.values().all(|how| how == "kept: nothing that it used changed; the engine saw its run"), "{again:?}");
    project.scratch.write("config/extra.txt", "two");
    assert_eq!(project.ran(), ["file"]);
    // Nobody sees which unit of the process read the variable.
    project.level = Some("2");
    assert_eq!(project.ran(), ["file", "level", "other"]);
    project.level = None;
    assert_eq!(project.ran(), ["file", "level", "other"]);
    assert_eq!(project.ran(), NONE);
    // An edit undone finds the older record.
    project.level = Some("2");
    assert_eq!(project.ran(), NONE);
}

/// A plug-in that asks for it hears when the engine needs the files of a request no more, and may change them then. The record is that of
/// the content before.
#[test]
fn a_plug_in_that_asks_hears_when_it_may_change_what_a_unit_used() {
    let project = Project::new(&["named=read:a.txt", "edits-taken:a.txt:after"], &["--watch"]);
    project.scratch.write("a.txt", "before");
    assert_eq!(project.ran(), ["named"]);
    let now = fs::read_to_string(project.scratch.path("a.txt")).unwrap();
    assert_eq!(now, "after", "the plug-in changed it");
    project.scratch.write("a.txt", "before");
    let again = project.run();
    assert!(again["named"].starts_with("kept"), "the record is that of the content before: {again:?}");
    project.scratch.write("a.txt", "after");
    assert_eq!(project.ran(), ["named"]);
}

#[test]
fn a_run_that_is_not_watched_gives_results_and_keeps_nothing() {
    let mut project = Project::new(&["file=read:a.txt"], &[]);
    project.scratch.write("a.txt", "one");
    assert_eq!(project.ran(), ["file"]);
    assert_eq!(project.ran(), ["file"]);
    project.options = vec!["--watch"];
    assert_eq!(project.ran(), ["file"], "nobody saw the runs before");
    // What was seen once is used in a run that is not watched, if the plug-in has the same variables.
    project.options = vec!["--give", "PATH"];
    assert_eq!(project.ran(), NONE);
    project.scratch.write("a.txt", "two");
    assert_eq!(project.ran(), ["file"]);
    project.scratch.write("a.txt", "one");
    assert_eq!(project.ran(), NONE, "the record of the watched run is still there");
}

/// A unit kept on a record that was made with another text for a name given now with `--by` says the text of its record, as
/// where it was made. Nothing runs for it, and a name that its record does not have says nothing.
#[test]
fn a_unit_kept_on_a_record_made_with_another_by_says_so() {
    let scratch = Scratch::new();
    for checkout in ["a", "b"] {
        scratch.write(&format!("{checkout}/in.txt"), "the same");
    }
    let plugin = ["--watch", "--", env!("CARGO_BIN_EXE_marked-plugin"), "one=read:in.txt"];
    let run = |checkout: &str, options: &[&str]| {
        let root = scratch.path(checkout);
        let done = engine_program()
            .arg("run")
            .args(options)
            .arg("--store")
            .arg(scratch.store_dir())
            .arg("--root")
            .arg(&root)
            .arg("--by")
            .arg(format!("directory={}", root.display()))
            .args(plugin)
            .output()
            .unwrap();
        let said = String::from_utf8(done.stdout).unwrap();
        assert!(done.status.success(), "{said} {}", String::from_utf8_lossy(&done.stderr));
        said
    };
    let a = scratch.path("a").display().to_string();
    let from_a = format!("kept      one: from directory={a}: nothing that it used changed");
    let here = "kept      one: nothing that it used changed";
    assert!(run("a", &[]).starts_with("ran"));
    let elsewhere = run("b", &[]);
    assert!(elsewhere.starts_with(&from_a), "{elsewhere}");
    let back = run("a", &[]);
    assert!(back.starts_with(here), "{back}");
    let other = run("b", &["--by", "other=text"]);
    assert!(other.starts_with(&from_a), "only a name that the record has counts: {other}");
}

#[test]
fn a_plug_in_that_is_not_watched_gets_the_variables_that_are_named() {
    let mut project = Project::new(&["env=shell:echo \"$DEMO_LEVEL\" > level.txt"], &[]);
    project.level = Some("1");
    for (options, found) in [(vec![], "1\n"), (vec!["--give", "HOME"], "\n"), (vec!["--give", "DEMO_LEVEL"], "1\n")] {
        project.options = options;
        project.run();
        assert_eq!(project.scratch.read("level.txt"), found, "{:?}", project.options);
    }
}

#[test]
fn a_variable_that_nobody_gave_when_the_record_was_made() {
    let mut project = Project::new(&["level=variable:DEMO_LEVEL"], &["--watch"]);
    let found = |project: &Project| {
        project.run();
        project.records("level")[0]["outputs"]["found"]["text"].as_str().unwrap().to_owned()
    };
    project.level = Some("1");
    assert_eq!(found(&project), "not set", "it does not reach the plug-in");
    assert_eq!(project.ran(), NONE);
    let watched = std::mem::take(&mut project.options);
    let with_all = project.run();
    assert!(with_all["level"].contains(r#"ran: {"variables":null} was ["PATH"], and is ["#), "{with_all:?}");
    project.options = watched;
    project.options = vec!["--watch", "--give", "DEMO_LEVEL"];
    assert_eq!(found(&project), "1", "a run today has it");
    assert_eq!(project.ran(), NONE);
    // Given and not set is the same to the work as not given.
    project.level = None;
    assert_eq!(found(&project), "1", "the newest record is the other one, and");
    assert_eq!(project.ran(), NONE, "the older one holds");
    // Without the recorder the same names are given, and no other.
    project.options = vec!["--give", "DEMO_LEVEL"];
    project.level = Some("1");
    assert_eq!(project.ran(), NONE);
    project.level = Some("2");
    assert_eq!(project.ran(), ["level"]);
}

#[test]
fn a_variable_is_answered_as_the_plug_in_has_it() {
    let world = |given: Option<&[&str]>| {
        let given = given.map(|given| given.iter().map(|name| (*name).to_owned()).collect());
        let world = World::new("/").starting(given, vec!["plug-in".into(), "an argument".into()]);
        world.hiding(Key::new(&[1; 32]), Vec::new())
    };
    let ask = |given: Option<&[&str]>, question: Question| world(given).answer(&question).unwrap();
    let variable = |name: &str| Question::Variable(name.to_owned());
    // Cargo sets this for each test.
    let name = "CARGO_MANIFEST_DIR";
    let hidden = Hidden::new(Key::new(&[1; 32]).unwrap(), Vec::new());
    let value = Answer::Found(hidden.value(name, env!("CARGO_MANIFEST_DIR")));
    assert_eq!(ask(None, variable(name)), value);
    assert_eq!(ask(Some(&[name]), variable(name)), value);
    assert_eq!(ask(Some(&[]), variable(name)), Answer::Absent);
    assert_ne!(ask(Some(&[]), variable("PATH")), Answer::Absent);
    let list = |names: &str| Answer::Found(names.to_owned());
    assert_eq!(
        ask(Some(&[name, "NOT_SET_ANYWHERE"]), Question::Variables(())),
        list(r#"["CARGO_MANIFEST_DIR", "PATH"]"#)
    );
    assert_eq!(ask(Some(&[]), Question::Variables(())), list(r#"["PATH"]"#));
    let arguments = hidden.value("=arguments", &digest(br#"["an argument"]"#));
    assert!(arguments.starts_with("hmac:"), "one can be a password");
    assert_eq!(ask(None, Question::Arguments(())), Answer::Found(arguments));
}

#[test]
fn the_arguments_of_the_plug_in_count_unless_the_client_takes_its_word() {
    let mut project = Project::new(&["one=read:a.txt"], &["--watch"]);
    project.scratch.write("a.txt", "a");
    project.scratch.write("b.txt", "b");
    project.run();
    assert_eq!(project.ran(), NONE);
    project.units = vec!["one=read:b.txt"];
    assert_eq!(project.ran(), ["one"], "it reads another file, and only an argument says so");
    assert_eq!(project.records("one")[0]["outputs"]["found"]["text"], "b");
    project.options = vec!["--watch", "--accept", "plug-in"];
    project.scratch.write("b.txt", "c");
    project.run();
    let record = project.records("one")[0].to_string();
    assert!(record.contains(r#"{"accepted":"plug-in: its arguments"}"#), "{record}");
    assert!(!record.contains(r#"{"arguments":null}"#), "{record}");
}

#[test]
fn each_record_says_what_is_never_compared() {
    let project = Project::new(&["one=read:a.txt", "runs_nothing=read:a.txt"], &["--watch"]);
    project.scratch.write("a.txt", "a");
    project.run();
    for unit in ["one", "runs_nothing"] {
        let never = project.records(unit)[0]["never_compared"].to_string();
        assert!(never.contains("permission bits"), "{unit}: {never}");
        assert!(never.contains("an edit of an output while its own unit runs"), "{unit}: {never}");
        assert_eq!(never.contains("random numbers"), unit == "one", "only the recorder speaks of those: {never}");
    }
}

/// The recorder and the engine answer each question in the same words, or none of these would be kept.
#[test]
fn whatever_a_unit_asked_the_engine_finds_the_same_when_nothing_changed() {
    let units = [
        "absent=read:nothing.txt",
        "dir=list:dir",
        "link=link:link",
        "program=shell:./tool",
        "refused=read:secret.txt",
        "root=shell:pwd; ls",
        "machine=shell:uname -r; nproc; id -u; ulimit -n",
        "copy=copy:a.txt",
    ];
    let project = Project::new(&units, &["--watch"]);
    for (name, text) in
        [("a.txt", "one"), ("dir/a", ""), ("dir/b/c", ""), ("secret.txt", "s"), ("tool", "#!/bin/sh\necho x\n")]
    {
        project.scratch.write(name, text);
    }
    symlink("a.txt", project.scratch.path("link")).unwrap();
    symlink("a", project.scratch.path("dir/link")).unwrap();
    fs::set_permissions(project.scratch.path("tool"), fs::Permissions::from_mode(0o755)).unwrap();
    fs::set_permissions(project.scratch.path("secret.txt"), fs::Permissions::from_mode(0o000)).unwrap();
    // Who runs as root is refused nothing, and then the change below changes nothing for `refused`.
    let is_refused = fs::read(project.scratch.path("secret.txt")).is_err();
    assert_eq!(project.ran().len(), units.len());
    // The listing of the root has what `copy` made after it, or what the engine made when it kept that.
    let again = project.run();
    let ran: Vec<_> = again.iter().filter(|(unit, how)| !how.starts_with("kept") && *unit != "root").collect();
    assert!(ran.is_empty(), "{ran:?}");
    assert_eq!(project.ran(), NONE);

    let changes: [(&str, Change); 6] = [
        ("absent", Box::new(|one| one.scratch.write("nothing.txt", ""))),
        ("dir", Box::new(|one| one.scratch.write("dir/new", ""))),
        (
            "link",
            Box::new(|one| {
                fs::remove_file(one.scratch.path("link")).unwrap();
                symlink("dir", one.scratch.path("link")).unwrap();
            }),
        ),
        ("program", Box::new(|one| one.scratch.write("tool", "#!/bin/sh\necho y\n"))),
        (
            "refused",
            Box::new(|one| {
                fs::set_permissions(one.scratch.path("secret.txt"), fs::Permissions::from_mode(0o644)).unwrap();
            }),
        ),
        ("copy", Box::new(|one| one.scratch.write("a.txt", "two"))),
    ];
    for (unit, change) in changes {
        change(&project);
        let ran = project.ran();
        assert_eq!(ran.contains(&unit.to_owned()), unit != "refused" || is_refused, "{unit}: {ran:?}");
        assert!(ran.iter().all(|one| one == unit || one == "root"), "{unit}: {ran:?}");
        project.run();
    }
}

fn set_mode(project: &Project, path: &str, mode: u32) {
    fs::set_permissions(project.scratch.path(path), fs::Permissions::from_mode(mode)).unwrap();
}

/// The content of a file and the names in a directory are the same without the right to write there, so a unit that used the
/// right is asked for it.
#[test]
fn a_right_that_a_unit_used_and_that_is_gone_or_given_runs_that_unit() {
    assert!(unsafe { libc::geteuid() } != 0, "UNKNOWN: root may do all of this whatever the mode is");
    let units = [
        "writes=shell:true >> data.txt && echo may",
        "refused=shell:true >> locked.txt || echo may not",
        "makes=shell:mkdir dir/new && rmdir dir/new && echo may",
        "asks=shell:test -w asked.txt && echo may",
        "runs=shell:./tool",
        "reads=read:data.txt",
        "lists=list:dir",
    ];
    let project = Project::new(&units, &["--watch"]);
    for name in ["data.txt", "locked.txt", "asked.txt", "dir/a"] {
        project.scratch.write(name, "one");
    }
    project.scratch.write("tool", "#!/bin/sh\necho x\n");
    set_mode(&project, "tool", 0o755);
    set_mode(&project, "locked.txt", 0o444);
    assert_eq!(project.ran().len(), units.len());
    let again = project.run();
    assert!(again.values().all(|how| how.starts_with("kept")), "{again:#?}");
    for (unit, path, mode, back) in [
        ("writes", "data.txt", 0o444, 0o644),
        ("refused", "locked.txt", 0o644, 0o444),
        ("makes", "dir", 0o555, 0o755),
        ("asks", "asked.txt", 0o444, 0o644),
        ("runs", "tool", 0o655, 0o755),
    ] {
        set_mode(&project, path, mode);
        let run = project.run();
        let ran: Vec<&String> = run.iter().filter(|(_, how)| how.starts_with("ran")).map(|(unit, _)| unit).collect();
        assert_eq!(ran, [unit], "{path} has the mode {mode:o}: {run:?}");
        let why = format!(r#"ran: {{"may":["{path}","{}"]}} was "#, if unit == "runs" { "run" } else { "write" });
        assert!(run[unit].starts_with(&why) || unit == "runs", "{run:?}");
        set_mode(&project, path, back);
        assert_eq!(project.ran(), NONE, "{path} is as it was, and the record of that time holds");
    }
}

/// A host can lock an output once it is made, and a cache can put it back so. The unit made it, and does not run for that.
#[test]
fn an_output_that_may_no_longer_be_written_is_no_reason_to_make_it_again() {
    let units = ["copy=copy:a.txt", "deep=copy:out/b.txt", "reads=read:a.txt.made"];
    let project = Project::new(&units, &["--watch"]);
    project.scratch.write("a.txt", "one");
    project.scratch.write("out/b.txt", "one");
    // What a run leaves is no reason for the next one, also where the outputs were there before it.
    project.run();
    project.run();
    project.scratch.write("a.txt", "two");
    project.scratch.write("out/b.txt", "two");
    assert_eq!(project.ran(), ["copy", "deep", "reads"]);
    assert_eq!(project.ran(), NONE);
    for name in ["a.txt.made", "out/b.txt.made"] {
        set_mode(&project, name, 0o444);
    }
    assert_eq!(project.ran(), NONE);
}

#[test]
fn what_the_recorder_could_not_see_forbids_a_keep_unless_the_client_accepts_it() {
    let space = "space=shell:df . > /dev/null; echo same";
    let mut project = Project::new(&[space], &["--watch"]);
    project.run();
    let again = project.run();
    assert!(again["space"].contains("how much space is free"), "{again:?}");
    project.options = vec!["--watch", "--accept", "host"];
    assert_eq!(project.ran(), ["space"]);
    assert_eq!(project.ran(), NONE);
    let record = project.records("space")[0].to_string();
    assert!(record.contains(r#"{"accepted":"host: .: "#) && record.contains("how much space is free"), "{record}");
    // A client that no longer accepts it does not get what was made while it did.
    project.options = vec!["--watch"];
    let strict = project.run();
    assert!(strict["space"].starts_with("ran: "), "{strict:?}");
}

#[test]
fn a_fact_of_the_machine_that_is_accepted_is_named_and_not_compared() {
    let mut project = Project::new(&["name=shell:uname"], &["--watch"]);
    project.run();
    assert!(project.records("name")[0].to_string().contains(r#"{"host":"uname"}"#));
    project.options = vec!["--watch", "--accept", "host: uname", "--accept", "host: identity"];
    let project = Project { scratch: Scratch::new(), ..project };
    project.run();
    let record = project.records("name")[0].to_string();
    assert!(record.contains(r#"{"accepted":"host: uname"}"#) && !record.contains(r#"{"host":"uname"}"#), "{record}");
    assert_eq!(project.ran(), NONE);
}

/// Only the very text of a fact counts, or a beginning that ends with `*`. An accept that took nothing while a text began with
/// it is named at the end of the run: else a line that took a beginning before would stop working in silence.
#[test]
fn an_accept_that_took_nothing_while_a_text_began_with_it_is_named() {
    let mut project = Project::new(&["name=shell:uname"], &["--watch", "--accept", "host: unam"]);
    let (_, errors) = project.said();
    let record = project.records("name")[0].to_string();
    assert!(record.contains(r#"{"host":"uname"}"#) && !record.contains("host: unam"), "{record}");
    let line = r#"--accept "host: unam" took nothing in this run, and "host: uname" begins with it"#;
    assert!(errors.contains(line), "{errors}");
    project.options = vec!["--watch", "--accept", "host: unam*"];
    let project = Project { scratch: Scratch::new(), ..project };
    let (_, errors) = project.said();
    let record = project.records("name")[0].to_string();
    assert!(record.contains(r#"{"accepted":"host: uname"}"#) && !record.contains(r#"{"host":"uname"}"#), "{record}");
    assert!(!errors.contains("took nothing"), "{errors}");
}

/// A project whose unit asks for the name of the machine, which the client accepts as long as a program says the same: the
/// program prints what `server.txt` beside the project holds. The program is in the project, and the unit does not read it.
fn answered(program: &str) -> Project {
    let project = Project::new(&["name=shell:uname"], &[]);
    project.scratch.write("../server.txt", "one\n");
    project.scratch.write("ident.sh", program);
    let mode = fs::Permissions::from_mode(0o755);
    fs::set_permissions(project.scratch.path("ident.sh"), mode).unwrap();
    let answers = json!([{"accept": "host: uname", "program": ["ident.sh", "an argument"], "says": "rest on the machine's name"}]);
    project.scratch.write("../answers.json", &answers.to_string());
    let answers = Some(project.scratch.path("../answers.json"));
    Project { options: vec!["--watch", "--accept", "host: uname"], answers, ..project }
}

const SERVER: &str = "#!/bin/sh\ncat ../server.txt\n";

/// The answer of a program stands beside a gap that the client accepts: a record holds only with the same answer.
#[test]
fn a_gap_that_is_accepted_with_an_answer_holds_while_the_program_says_the_same() {
    let project = answered(SERVER);
    assert_eq!(project.ran(), ["name"]);
    let (again, errors) = project.said();
    assert!(again["name"].starts_with("kept"), "{again:?} {errors}");
    assert!(errors.trim_end().ends_with("1 units rest on the machine's name"), "{errors}");
    let record = project.records("name")[0].to_string();
    assert!(record.contains(r#"{"accepted":"host: uname"},"accepted "#), "{record}");
    project.scratch.write("../server.txt", "two\n");
    let (changed, _) = project.said();
    assert!(changed["name"].starts_with("ran") && changed["name"].contains("accepted"), "{changed:?}");
    assert_eq!(project.ran(), NONE);
    // The program is part of the question: its bytes, and its arguments.
    project.scratch.write("ident.sh", &format!("{SERVER}# another line\n"));
    assert_eq!(project.ran(), ["name"]);
    assert_eq!(project.ran(), NONE);
    let answers =
        json!([{"accept": "host: uname", "program": ["ident.sh", "another"], "says": "rest on the machine's name"}]);
    project.scratch.write("../answers.json", &answers.to_string());
    assert_eq!(project.ran(), ["name"]);
}

/// A record made while the client accepted the gap without an answer does not hold where it wants one.
#[test]
fn a_record_without_the_answer_runs_again() {
    let mut project = answered(SERVER);
    let answers = project.answers.take();
    assert_eq!(project.ran(), ["name"]);
    assert_eq!(project.ran(), NONE);
    // The control: without the file, the program is nothing that the unit used.
    project.scratch.write("ident.sh", &format!("{SERVER}# another line\n"));
    assert_eq!(project.ran(), NONE);
    project.answers = answers;
    let (again, errors) = project.said();
    assert!(again["name"].starts_with("ran") && again["name"].contains("accepted"), "{again:?} {errors}");
    assert_eq!(project.ran(), NONE);
}

/// Without the file, and for an accept that has no line in it, the record has the plain answer of today, and what a program
/// would say is no question.
#[test]
fn an_accept_without_a_line_is_as_without_the_file() {
    // Every Rust program asks how many processors it may use as it starts, so the plug-in rests on `host: cpus`. This
    // accept is one that no gap of the run uses.
    const OTHER: &str = "network: 192.0.2.1:9: *";
    for has_file in [false, true] {
        let mut project = answered(SERVER);
        let other = json!([{"accept": OTHER, "program": ["ident.sh"], "says": "rest on a server that nobody asks"}]);
        project.scratch.write("../other.json", &other.to_string());
        project.options.extend(["--accept", OTHER]);
        project.answers = has_file.then(|| project.scratch.path("../other.json"));
        assert_eq!(project.ran(), ["name"]);
        let record = project.records("name")[0].to_string();
        assert!(record.contains(r#"{"accepted":"host: uname"},"accepted"]"#), "{record}");
        assert!(!record.contains("192.0.2.1"), "{record}");
        project.scratch.write("../server.txt", "two\n");
        let (again, errors) = project.said();
        assert!(again["name"].starts_with("kept"), "{has_file}: {again:?} {errors}");
        let unused = format!(r#"the line for "{OTHER}" was used by no gap in this run"#);
        assert_eq!(errors.contains(&unused), has_file, "{errors}");
    }
}

/// Only `--accept` accepts: a line of the file whose accept the run does not have is refused, and its program is not asked.
#[test]
fn a_line_whose_accept_the_run_does_not_have_is_refused() {
    let mut project = answered("#!/bin/sh\ntouch ../asked\ncat ../server.txt\n");
    project.options = vec!["--watch"];
    let (ran, errors) = project.said();
    assert!(ran["name"].starts_with("ran"), "{ran:?}");
    assert!(errors.contains(r#"the line for "host: uname" is refused"#), "{errors}");
    assert!(!project.scratch.path("../asked").exists());
    let record = project.records("name")[0].to_string();
    assert!(record.contains(r#"{"host":"uname"}"#) && !record.contains(r#"{"accepted":"host: uname"}"#), "{record}");
    // The control: with the accept, the program is asked.
    project.options = vec!["--watch", "--accept", "host: uname"];
    let (_, errors) = project.said();
    assert!(project.scratch.path("../asked").exists(), "{errors}");
    assert!(!errors.contains("is refused"), "{errors}");
}

/// A line that no gap of the run used is named at the end of the run, so that a typing error in it is seen.
#[test]
fn a_line_that_no_gap_used_is_named() {
    let project = answered(SERVER);
    let answers = json!([
        {"accept": "host: uname", "program": ["ident.sh"], "says": "rest on the machine's name"},
        {"accept": "host: unmae", "program": ["ident.sh"], "says": "rest on a typing error"},
    ]);
    project.scratch.write("../answers.json", &answers.to_string());
    let project = Project { options: vec!["--watch", "--accept", "host: uname", "--accept", "host: unmae"], ..project };
    let (_, errors) = project.said();
    assert!(errors.contains(r#"the line for "host: unmae" was used by no gap in this run"#), "{errors}");
    // The control: the line that a gap used is not named.
    assert!(!errors.contains(r#"the line for "host: uname""#), "{errors}");
    assert!(errors.trim_end().ends_with("1 units rest on the machine's name"), "{errors}");
}

/// A program that fails, says nothing or takes more than 10 seconds gives no answer: nothing that rests on it is kept, and the
/// run says why.
#[test]
fn without_an_answer_nothing_that_rests_on_it_is_kept() {
    for (program, why) in [
        ("#!/bin/sh\nexit 3\n", "it failed"),
        ("#!/bin/sh\ntrue\n", "it said nothing"),
        ("#!/bin/sh\nsleep 11\necho late\n", "it took more than 10 s"),
    ] {
        let project = answered(program);
        for _ in 0..2 {
            let (ran, errors) = project.said();
            assert!(ran["name"].starts_with("ran"), "{program}: {ran:?} {errors}");
            assert!(errors.contains("ident.sh") && errors.contains(why), "{program}: {errors}");
        }
    }
}

/// The store has a digest of what the program says, and never its text.
#[test]
fn what_the_program_says_is_in_no_record() {
    let word = format!("plantedword{}", std::process::id());
    let project = answered(&format!("#!/bin/sh\necho {word}\ncat ../server.txt\n"));
    assert_eq!(project.ran(), ["name"]);
    assert_eq!(project.ran(), NONE);
    let found = store_files(&project);
    // The control: the walk finds what the store has, the gap that was accepted.
    assert!(has(&found, "host: uname"), "{} files", found.len());
    assert!(!has(&found, &word));
}

/// The bytes of each file in the store.
fn store_files(project: &Project) -> Vec<Vec<u8>> {
    let mut found = Vec::new();
    let mut dirs = vec![project.scratch.store_dir()];
    while let Some(dir) = dirs.pop() {
        for entry in fs::read_dir(&dir).unwrap() {
            let path = entry.unwrap().path();
            if path.is_dir() {
                dirs.push(path);
            } else {
                found.push(fs::read(&path).unwrap());
            }
        }
    }
    found
}

/// Whether one of these has this text.
fn has(all: &[Vec<u8>], text: &str) -> bool {
    all.iter().any(|bytes| bytes.windows(text.len()).any(|at| at == text.as_bytes()))
}

/// Where the program says something else after the last unit than before the first, nothing of the run that rests on it holds,
/// also where it says the first again later.
#[test]
fn an_answer_that_changed_during_the_run_keeps_nothing_of_that_run() {
    let changes = "name=shell:uname; echo two > ../server.txt";
    // The control: with the accept alone the same steps keep it, so nothing else of the unit makes it run.
    let plain = Project::new(&[changes], &["--watch", "--accept", "host: uname"]);
    plain.scratch.write("../server.txt", "one\n");
    assert_eq!(plain.ran(), ["name"]);
    plain.scratch.write("../server.txt", "one\n");
    assert_eq!(plain.ran(), NONE);
    let mut project = answered(SERVER);
    project.units = vec![changes];
    let (first, errors) = project.said();
    assert!(first["name"].starts_with("ran"), "{first:?}");
    assert!(errors.contains("ident.sh") && errors.contains("another answer after the last unit"), "{errors}");
    project.scratch.write("../server.txt", "one\n");
    let (again, errors) = project.said();
    assert!(again["name"].starts_with("ran"), "{again:?} {errors}");
}

/// A program of `--answers` that prints what `server.txt` holds, as [`SERVER`], and on its second call, after the last unit,
/// sends this signal to the engine that runs it, where `../stop` is there.
fn stops_the_engine(signal: &str) -> String {
    format!(
        "#!/bin/sh\ncat ../server.txt\nn=$(cat ../asked 2>/dev/null || echo 0)\necho $((n + 1)) > ../asked\n\
         if [ \"$n\" = 1 ] && [ -e ../stop ]; then kill -{signal} $PPID; fi\n"
    )
}

/// A run that ends before it asks the programs of `--answers` again, killed after the last unit, keeps nothing that rests on
/// their answers: only that second look says that the answer held while the units ran. Here the answer changes during the
/// run, as in [`an_answer_that_changed_during_the_run_keeps_nothing_of_that_run`], and the run is killed before it can see
/// that.
#[test]
fn a_run_killed_before_its_second_look_keeps_nothing_that_rests_on_an_answer() {
    use std::os::unix::process::ExitStatusExt;
    // The control: the same program in a run that ends whole, with an answer that holds: the next run keeps the unit.
    let whole = answered(&stops_the_engine("KILL"));
    assert_eq!(whole.ran(), ["name"]);
    assert_eq!(whole.ran(), NONE);
    let mut project = answered(&stops_the_engine("KILL"));
    project.units = vec!["name=shell:uname; echo two > ../server.txt"];
    project.scratch.write("../stop", "");
    let killed = project.output();
    assert_eq!(killed.status.signal(), Some(libc::SIGKILL), "{}", String::from_utf8_lossy(&killed.stderr));
    assert_eq!(fs::read_to_string(project.scratch.path("../asked")).unwrap(), "2\n", "killed at the second look");
    assert_eq!(project.records("name").len(), 1, "the record of the unit was written before");
    fs::remove_file(project.scratch.path("../stop")).unwrap();
    // The answer is the one after the unit, which the record of the killed run does not have.
    assert_eq!(project.ran(), ["name"]);
    // The answer is the one of the first look again, which the record of the killed run has.
    project.scratch.write("../server.txt", "one\n");
    let (again, errors) = project.said();
    assert!(again["name"].starts_with("ran"), "{again:?} {errors}");
}

/// The same where a person stops the run with SIGINT at that moment: the unit that rests on an answer runs the next time, and
/// one that rests on none stays kept.
#[test]
fn a_run_stopped_before_its_second_look_keeps_what_rests_on_no_answer() {
    use std::os::unix::process::ExitStatusExt;
    // A shell starts what it puts into the background with this signal ignored, and the engine would have it so from here.
    unsafe { libc::signal(libc::SIGINT, libc::SIG_DFL) };
    let mut project = answered(&stops_the_engine("INT"));
    project.units = vec!["name=shell:uname", "plain=read:a.txt"];
    project.scratch.write("a.txt", "one");
    project.scratch.write("../stop", "");
    let stopped = project.output();
    assert_eq!(stopped.status.signal(), Some(libc::SIGINT), "{}", String::from_utf8_lossy(&stopped.stderr));
    let plain = project.records("plain")[0].to_string();
    assert!(!plain.contains(r#"{"accepted":"#), "{plain}");
    fs::remove_file(project.scratch.path("../stop")).unwrap();
    assert_eq!(project.ran(), ["name"]);
    // The control: after a run that ends whole, both are kept.
    assert_eq!(project.ran(), NONE);
}

/// A program that fails is named with its exit status, how long it ran and the words of its line, and never with what it
/// printed: a connection string with a password can stand there. What it printed is in no record, nowhere in the store and
/// not in the engine's profile, also where it ends well.
#[test]
fn what_a_program_printed_is_shown_nowhere() {
    let secret = format!("madeuppassword{}", std::process::id());
    let printing = |code: u8| {
        format!(
            "#!/bin/sh\necho postgres://tester:{secret}@127.0.0.1:5432/db\n\
             echo \"connection to postgres://tester:{secret}@127.0.0.1:5432 failed\" >&2\ncat ../server.txt\nexit {code}\n"
        )
    };
    let mut project = answered(&printing(3));
    let profile = project.scratch.path("../profile");
    project.env = vec![("INCREMENTAL_PROFILE", profile.to_string_lossy().into_owned())];
    let failed = project.output();
    let errors = String::from_utf8_lossy(&failed.stderr).into_owned();
    assert!(failed.status.success(), "{errors}");
    let why = errors.lines().find(|line| line.contains("ident.sh")).unwrap_or_default();
    for part in ["it failed (exit status: 3) after ", " s, ", "rest on the machine's name"] {
        assert!(why.contains(part), "{part}: {errors}");
    }
    let mut said = vec![failed.stdout, failed.stderr];
    // The same program, ending well: what it printed counts by its digest alone.
    project.scratch.write("ident.sh", &printing(0));
    let ended = project.output();
    assert!(ended.status.success(), "{}", String::from_utf8_lossy(&ended.stderr));
    said.extend([ended.stdout, ended.stderr]);
    said.push(project.engine("show").arg("name").output().unwrap().stdout);
    said.push(fs::read(&profile).unwrap());
    let stored = store_files(&project);
    // The controls: each has what it is to have.
    assert!(has(&said, "ident.sh") && has(&said, "accepted ") && has(&said, "\"took_ms\""), "{said:?}");
    assert!(has(&stored, "host: uname"), "{} files", stored.len());
    assert!(!has(&said, &secret) && !has(&stored, &secret));
}

/// The variables of `--give` that the program gets go into no answer: the answer is the digest of the program's bytes, its
/// arguments and what it printed. A unit that gets such a variable has it as a question, under a digest made with the key of
/// the store, so no record has its value.
#[test]
fn a_variable_that_the_program_gets_is_in_no_record() {
    let secret = format!("madeuppassword{}", std::process::id());
    let mut project = answered("#!/bin/sh\n[ -n \"$IDENT_TEST_PASSWORD\" ] || exit 9\ncat ../server.txt\n");
    project.options.extend(["--give", "IDENT_TEST_PASSWORD"]);
    project.env = vec![("IDENT_TEST_PASSWORD", secret.clone())];
    let (ran, errors) = project.said();
    assert!(ran["name"].starts_with("ran") && errors.contains("1 units rest on"), "{ran:?} {errors}");
    let (again, errors) = project.said();
    assert!(again["name"].starts_with("kept"), "{again:?} {errors}");
    let said = [project.engine("show").arg("name").output().unwrap().stdout, errors.into_bytes()];
    let stored = store_files(&project);
    for text in [secret.clone(), digest(secret.as_bytes()), digest(format!("IDENT_TEST_PASSWORD={secret}").as_bytes())]
    {
        assert!(!has(&said, &text) && !has(&stored, &text), "{text}");
    }
    // The controls: the record has the variable as a question, and without it the program gives no answer.
    assert!(has(&said, "IDENT_TEST_PASSWORD") && has(&said, "accepted "), "{said:?}");
    project.env.clear();
    let (_, errors) = project.said();
    assert!(errors.contains("it failed (exit status: 9)"), "{errors}");
}

/// What a program printed can be a connection string with a password, and its bytes and words are in the project. So the
/// answer that goes into the store is a digest made with the key of `--key`, as for a variable, or with the store's own key
/// where the run has none: whoever reads the store can not try outputs against it. Two keys give two answers, the plain digest
/// of before is nowhere in the store, and a record still holds in the next run with the same key.
#[test]
fn the_answer_in_the_store_is_made_with_a_key() {
    // The plain digest: of the program's bytes, its words as Rust writes a list, and what it printed.
    let mut plain = format!("{}\n{:?}\n", digest(SERVER.as_bytes()), ["ident.sh", "an argument"]).into_bytes();
    plain.extend_from_slice(b"one\n");
    let plain = digest(&plain);
    let stands = r#"{"accepted":"host: uname"},""#;
    let mut answers = Vec::new();
    for key in [None, Some("1"), Some("2")] {
        let mut project = answered(SERVER);
        if let Some(byte) = key {
            project.scratch.write("../key", &byte.repeat(32));
            project.key = Some(project.scratch.path("../key"));
        }
        assert_eq!(project.ran(), ["name"], "{key:?}");
        let (again, errors) = project.said();
        assert!(again["name"].starts_with("kept"), "{key:?}: {again:?} {errors}");
        let record = project.records("name")[0].to_string();
        let at = record.find(stands).unwrap_or_else(|| panic!("{record}")) + stands.len();
        let answer = record[at..].split('"').next().unwrap_or_default().to_owned();
        let stored = store_files(&project);
        // The control: the search finds the answer as the store has it.
        assert!(answer.starts_with("accepted ") && has(&stored, &answer), "{key:?}: {answer}");
        assert!(!has(&stored, &plain), "{key:?}: the plain digest {plain} is in the store, in {answer}");
        answers.push(answer);
    }
    assert_ne!(answers[1], answers[2], "two keys, one answer");
    assert!(answers.iter().all(|answer| answer.starts_with("accepted hmac:")), "{answers:?}");
}

/// A run without `--answers`, as the runs of Lean and Pivot are, writes nothing of them: no run in `by` and no `answers`
/// in the store. The control: the same unit with `--answers` has both.
#[test]
fn a_run_without_answers_writes_nothing_new() {
    let plain = Project::new(&["name=shell:uname"], &["--watch", "--accept", "host: uname"]);
    assert_eq!(plain.ran(), ["name"]);
    assert_eq!(plain.ran(), NONE);
    let record = &plain.records("name")[0];
    assert_eq!(record["by"], json!({"engine": incremental::COMMIT}), "{record}");
    assert!(!plain.scratch.store_dir().join("answers").exists());
    let project = answered(SERVER);
    assert_eq!(project.ran(), ["name"]);
    let record = &project.records("name")[0];
    let run = record["by"]["answers"].as_str().unwrap_or_default();
    assert_eq!(run.len(), 32, "{record}");
    assert!(project.scratch.store_dir().join("answers").join(run).is_file(), "{record}");
}

/// `collect` removes the note of a run that no record names any more, once the note is a day old, and leaves the note of a run
/// whose record is there, however old it is.
#[test]
fn collecting_removes_the_note_of_a_run_that_no_record_names() {
    let project = answered(SERVER);
    assert_eq!(project.ran(), ["name"]);
    let dir = project.scratch.store_dir().join("answers");
    let run = project.records("name")[0]["by"]["answers"].as_str().unwrap().to_owned();
    let gone = "0123456789abcdef0123456789abcdef".to_owned();
    fs::write(dir.join(&gone), "").unwrap();
    let old = std::time::SystemTime::now() - Duration::from_secs(2 * 24 * 60 * 60);
    for name in [&gone, &run] {
        fs::File::options().append(true).open(dir.join(name)).unwrap().set_modified(old).unwrap();
    }
    let collected = project.engine("collect").output().unwrap();
    assert!(collected.status.success(), "{}", String::from_utf8_lossy(&collected.stderr));
    assert!(!dir.join(&gone).exists(), "the note of no record's run");
    assert!(dir.join(&run).is_file(), "the note of the run whose record is there");
    let (again, errors) = project.said();
    assert!(again["name"].starts_with("kept"), "{again:?} {errors}");
}

/// The second run starts with this priority. A unit that asked for its own runs, and one that did not is kept. They write
/// nothing in the project, which a unit would find in its next run.
fn a_changed_priority_runs_only_the_unit_that_asked_for_it(starter: &[&'static str]) {
    let units = ["asks=shell:nice > /dev/null", "quiet=shell:echo same > /dev/null"];
    let mut project = Project::new(&units, &["--watch"]);
    project.run();
    assert_eq!(project.ran(), NONE);
    project.starter = starter.to_vec();
    let again = project.run();
    assert!(again["asks"].starts_with("ran: ") && again["asks"].contains(r#"{"host":"nice"}"#), "{again:?}");
    assert!(again["quiet"].starts_with("kept: "), "{again:?}");
}

/// A renice between two runs.
#[test]
#[ignore = "it needs a niceness below 19, and the pod's renicer gives each process 19: it runs in a build Job"]
fn a_unit_that_asks_for_its_niceness_runs_after_a_renice_and_no_other() {
    a_changed_priority_runs_only_the_unit_that_asked_for_it(&["nice", "-n", "1"]);
}

/// Another way of being scheduled, which anybody may take, unlike a lower niceness.
#[test]
fn a_unit_that_asks_for_its_niceness_runs_after_its_way_of_being_scheduled_changed_and_no_other() {
    a_changed_priority_runs_only_the_unit_that_asked_for_it(&["chrt", "--batch", "0"]);
}

/// What a unit made and does not find any more, since it or a program of its own took it away, or since the kernel never made it.
#[test]
fn a_unit_that_took_away_what_it_made_or_could_not_make_it_is_kept() {
    let units = [
        "child=shell:echo 1 > n1; /bin/sh -c 'rm n1'; [ -e n1 ] || echo gone",
        "tree=shell:mkdir -p d2/s; echo 1 > d2/s/f; [ -e d2/s/f ]; rm -rf d2; [ -e d2/s/f ] || echo gone",
        "moved=shell:mkdir d3; echo 1 > d3/f; mv d3 e3; [ -e d3/f ] || echo gone; mkdir d3; [ -e d3/f ] || echo gone; rm -r d3 e3",
        "refused=shell:mkdir d4; chmod 555 d4; echo 1 > d4/x; [ -e d4/x ] || echo none; chmod 755 d4; rm -rf d4",
        "back=shell:mkdir d8; chmod 555 d8; echo 1 > d8/x; chmod 755 d8; [ -e d8/x ] || echo none; rm -r d8",
        "early=shell:mkdir d5/x; mkdir d5; [ -e d5/x ] || echo none; rmdir d5",
        "linked=shell:echo 1 > n6; ln nowhere m6; mv nowhere l6; [ -e m6 ] || [ -e l6 ] || echo none; rm n6",
        "over=shell:echo 1 > n7; echo 2 > m7; mv m7 n7; [ -e m7 ] || echo gone; rm n7; [ -e n7 ] || echo gone",
    ];
    let project = Project::new(&units, &["--watch"]);
    project.run();
    let texts: Vec<_> = ["child", "tree", "moved", "refused", "back", "early", "linked", "over"]
        .map(|unit| project.records(unit)[0]["outputs"]["found"]["text"].as_str().unwrap().replace('\n', " "))
        .to_vec();
    assert_eq!(texts, ["gone ", "gone ", "gone gone ", "none ", "none ", "none ", "none ", "gone gone "]);
    let again = project.run();
    assert!(again.values().all(|how| how.starts_with("kept")), "{again:#?}");
}

#[test]
fn a_unit_without_an_end_mark_runs_each_time() {
    let project = Project::new(&["open=read:a.txt"], &["--watch"]);
    project.scratch.write("a.txt", "one");
    project.run();
    let again = project.run();
    assert!(again["open"].contains("its end mark is missing"), "{again:?}");
}

/// However a unit loses its end, its record is not complete and is not used. It says what the unit is known to have used, and
/// nothing of what the plug-in and the units beside it used: once that was 34 million answers for one unit.
#[test]
fn a_unit_that_lost_its_end_has_a_record_of_its_own_uses_that_is_never_used() {
    let units = [
        "whole=read:whole.txt",
        "cut=cut:cat cut.txt; kill -9 $PPID",
        "limited=limited:cat limited.txt; echo > started; while test -e started; do sleep 0.02; done",
        "unbuilt=unbuilt:",
    ];
    let mut project = Project::new(&units, &["--watch", "--give", "HAND_OUT", "--accept", "plug-in"]);
    project.hands_out = true;
    for name in ["whole", "cut", "limited", "plan"] {
        project.scratch.write(&format!("{name}.txt"), "one\n");
    }
    let run = || {
        let mut engine = project.engine("run");
        engine.arg("--root").arg(project.scratch.path("")).args(&project.options);
        engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(&project.units);
        let ran = engine.output().unwrap();
        assert_eq!(ran.status.code(), Some(1), "{}", String::from_utf8_lossy(&ran.stderr));
        String::from_utf8(ran.stdout).unwrap()
    };
    for round in 0..2 {
        let said = run();
        assert!(said.contains(if round == 0 { "ran       whole" } else { "kept      whole" }), "{said}");
        for (unit, missing) in [("cut", "its end mark"), ("limited", "its end mark"), ("unbuilt", "its begin mark")] {
            assert!(said.contains(&format!("failed    {unit}: ")), "round {round}: {said}");
            for record in project.records(unit) {
                assert!(record["complete"].to_string().contains(&format!("mark: {missing} is missing")), "{record}");
                let asked = record["asked"].to_string();
                let named = ["whole", "cut", "limited", "plan"].map(|name| asked.contains(&format!(r#""{name}.txt""#)));
                assert_eq!(named, ["whole", "cut", "limited", "plan"].map(|name| name == unit), "{unit}: {asked}");
            }
            assert!(!project.records(unit).is_empty(), "{unit}");
        }
    }
}

/// The recorder is in the engine's process, so nobody is left who could write a record.
#[test]
fn a_unit_whose_recorder_was_ended_has_no_record() {
    let project = Project::new(&["slow=shell:cat a.txt; echo > started; test -e quick || exec sleep 60"], &["--watch"]);
    project.scratch.write("a.txt", "one");
    let mut engine = project.engine("run");
    engine.arg("--root").arg(project.scratch.path("")).args(&project.options);
    engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(&project.units);
    let mut engine = engine.stdout(Stdio::null()).stderr(Stdio::null()).spawn().unwrap();
    let until = Instant::now() + Duration::from_secs(60);
    while !project.scratch.path("started").exists() && Instant::now() < until {
        std::thread::sleep(Duration::from_millis(5));
    }
    engine.kill().unwrap();
    engine.wait().unwrap();
    assert!(project.records("slow").is_empty());
    project.scratch.write("quick", "");
    assert!(project.run()["slow"].contains("it has no record"));
    assert_eq!(project.ran(), NONE);
}

#[test]
fn a_unit_that_reads_what_another_made_runs_when_that_comes_out_different() {
    let project = Project::new(&["copy=copy:a.txt", "reads=read:a.txt.made", "other=read:b.txt"], &["--watch"]);
    project.scratch.write("a.txt", "one");
    project.scratch.write("b.txt", "one");
    project.run();
    project.run();
    assert_eq!(project.ran(), NONE);
    project.scratch.write("a.txt", "ONE");
    assert_eq!(project.ran(), ["copy"], "its output came out equal");
    project.scratch.write("a.txt", "two");
    assert_eq!(project.ran(), ["copy", "reads"]);
    assert_eq!(project.records("reads")[0]["outputs"]["found"]["text"], "TWO");
}

#[test]
fn a_plug_in_that_hands_out_its_units_keeps_each_by_what_its_worker_used() {
    let units = ["one=read:a.txt", "two=read:b.txt", "made=copy:a.txt"];
    let mut project = Project::new(&units, &["--watch", "--give", "HAND_OUT"]);
    project.hands_out = true;
    for name in ["a.txt", "b.txt", "plan.txt"] {
        project.scratch.write(name, "one");
    }
    // What the plug-in itself read counts for all.
    project.run();
    project.run();
    project.scratch.write("plan.txt", "two");
    assert_eq!(project.ran().len(), 3);

    project.options.extend(["--accept", "plug-in"]);
    assert_eq!(project.ran(), NONE, "what was seen when nothing was accepted still holds");
    project.scratch.write("plan.txt", "three");
    assert_eq!(project.ran().len(), 3, "and it rests on what the plug-in read");
    project.scratch.write("plan.txt", "four");
    assert_eq!(project.ran(), NONE, "now the plug-in answers for that");
    project.scratch.write("b.txt", "two");
    assert_eq!(project.ran(), ["two"]);
    project.scratch.write("a.txt", "two");
    assert_eq!(project.ran(), ["made", "one"]);
    let record = project.records("two")[0].to_string();
    assert!(record.contains(r#"{"accepted":"plug-in: "#), "{record}");
    assert!(record.contains(r#"{"accepted":"plug-in: it answers for all below memory"}"#), "{record}");
    let of_memory = [r#""memory/"#, r#"{"file":"memory""#, r#"{"dir":"memory""#, r#"{"dir_without":["memory""#];
    assert!(!of_memory.iter().any(|path| record.contains(path)), "the plug-in answers for its memory: {record}");
    assert!(record.contains(r#""b.txt""#) && !record.contains(r#""plan.txt""#), "{record}");
}

#[test]
fn a_plug_in_that_says_what_is_missing_is_believed_whatever_the_engine_saw() {
    let project = Project::new(&["doubts=read:a.txt"], &["--watch"]);
    project.scratch.write("a.txt", "one");
    project.run();
    let again = project.run();
    assert!(again["doubts"].contains("it asked a person"), "{again:?}");
}

#[test]
fn a_directory_that_the_plug_in_answers_for_has_to_be_accepted() {
    let mut project = Project::new(&["one=read:a.txt"], &["--watch", "--give", "HAND_OUT"]);
    project.hands_out = true;
    project.scratch.write("a.txt", "one");
    project.run();
    let again = project.run();
    assert!(again["one"].contains("it answers for all below memory"), "{again:?}");
    // One that is gone when the unit has ended is named all the same.
    let forgets = "forgets=shell:mkdir gone && cp a.txt gone/x && cat gone/x && rm -r gone";
    project.units = vec![forgets];
    project.run();
    let record = project.records("forgets")[0].to_string();
    assert!(!project.scratch.path("gone").exists());
    assert!(record.contains(r#"{"accepted":"plug-in: it answers for all below gone"}"#), "{record}");
}

/// A reader has to see of a kept unit that it did nothing the last time either.
#[test]
fn a_unit_that_skipped_itself_is_kept_and_the_report_says_that_it_did() {
    let project = Project::new(&["skips=read:a.txt", "one=read:a.txt"], &["--watch"]);
    project.scratch.write("a.txt", "one");
    project.run();
    let again = project.run();
    assert!(again["one"].starts_with("kept") && again["skips (skip)"].starts_with("kept"), "{again:?}");
    project.scratch.write("a.txt", "two");
    assert_eq!(project.ran(), ["one", "skips"]);
}

/// The memory of some programs is no input where only they used it, and each other use of it counts.
#[test]
fn the_memory_of_a_program_counts_for_a_unit_in_which_another_program_used_it() {
    let units = [
        "reads=by:/bin/cat:cat store/x",
        "writes=by:/bin/cp:cp a.txt store/w",
        "other=by:/bin/cat:head -n 1 store/x",
        "both=by:/bin/cat:cat store/x; head -n 1 store/x",
        "script=by:/usr/bin/env:env ./script",
        "handed=by:/bin/cp:cp a.txt store/h; cat store/h",
        "own=by:kit/cat:kit/cat store/x",
        "without=by:tools/cat:tools/cat store/x",
    ];
    let mut project = Project::new(&units, &["--watch"]);
    project.scratch.write("a.txt", "one\n");
    project.scratch.write("store/x", "one\n");
    project.scratch.write("script", "#!/bin/sh\nread x < store/x; echo $x\n");
    set_mode(&project, "script", 0o755);
    for dir in ["kit", "tools"] {
        fs::create_dir(project.scratch.path(dir)).unwrap();
        fs::copy("/bin/cat", project.scratch.path(&format!("{dir}/cat"))).unwrap();
    }
    project.run();
    project.run();
    assert_eq!(project.ran(), ["without"], "it answers for a directory, and that has to be accepted");
    project.scratch.write("store/x", "none\n");
    let all = ["both", "other", "own", "reads", "script", "without"];
    assert_eq!(project.ran(), all, "the client did not accept the word of the plug-in");

    project.options.extend(["--accept", "plug-in"]);
    // No older record may hold, since those were made without the word.
    project.scratch.write("store/x", "new\n");
    project.scratch.write("a.txt", "new\n");
    // The first time each file is new that a unit writes, and `handed` finds its own the second time.
    (0..3).for_each(|_| drop(project.run()));
    assert_eq!(project.ran(), NONE);
    let record = project.records("reads")[0].to_string();
    assert!(!record.contains(r#""store/x""#), "{record}");
    assert!(record.contains(r#"{"accepted":"plug-in: it answers for what /bin/cat used of store"}"#), "{record}");
    let record = project.records("other")[0].to_string();
    assert!(record.contains(r#""store/x""#) && !record.contains("it answers for what"), "{record}");
    project.scratch.write("store/x", "two\n");
    assert_eq!(project.ran(), ["both", "other", "script", "without"], "`without` has no bytes of its program");
    project.scratch.write("store/w", "two\n");
    assert_eq!(project.ran(), NONE);
    project.scratch.write("store/h", "two\n");
    assert_eq!(project.ran(), ["handed"]);
}

/// The memory of a program can also give the result of work that nobody sees then. The plug-in names the file at which the program
/// looks where that can be, and for a unit that looked there all counts that the memory had.
#[test]
fn all_that_the_memory_of_a_program_had_counts_for_a_unit_that_looked_at_the_file_that_the_plug_in_names() {
    let units = [
        "plain=unless:/bin/cat:cat store/x",
        "looks=unless:/bin/cat:cat store/x store/last",
        "below=unless:/bin/cat,/bin/sh:sh -c 'cat store/x; test -e store/last'",
        "other=unless:/bin/cat:cat store/x; head -n 1 store/last",
        "doubts=by:/bin/cat:cat store/x",
        // Nothing is there when they look.
        "gone=unless:/bin/cat:cat store/last store/new",
        "both=unless:/bin/cat:cat store/last store/new; head -n 1 store/new",
        "fills=unless:/bin/cat,/bin/cp:cat store/last store/made; cp a.txt store/made; cat store/made",
        "inside=unless:/bin/cat:cat store/last store/dir/in",
        "lists=unless:/bin/cat,/bin/ls:cat store/last store/new; ls store",
        "leads=unless:/bin/cat:cat store/last store/link",
    ];
    let project = Project::new(&units, &["--watch", "--accept", "plug-in"]);
    project.scratch.write("store/x", "one\n");
    project.scratch.write("a.txt", "one\n");
    symlink("../else", project.scratch.path("store/link")).unwrap();
    project.run();
    let looked = ["below", "looks", "other"];
    assert_eq!(project.ran(), ["doubts"], "it is never kept");
    let says = |unit: &str| {
        let record = project.records(unit)[0].to_string();
        (record.contains(r#""store/x""#), record.contains("it answers for what"))
    };
    assert_eq!(says("plain"), (false, true));
    looked.iter().for_each(|unit| assert_eq!(says(unit), (true, false), "{unit}"));
    let record = project.records("gone")[0].to_string();
    assert!(!record.contains(r#""store/new""#) && record.contains(r#""store/last""#), "{record}");
    assert!(record.contains(r#"{"accepted":"plug-in: it answers for what /bin/cat used of store"}"#), "{record}");
    assert_eq!(says("doubts"), (true, false), "something is missing in its record, and that can be who used what");
    project.scratch.write("store/x", "two\n");
    assert_eq!(project.ran(), ["below", "doubts", "looks", "other"]);
    // The memory did not have it, so the unit did what it holds itself. Another program that looked there did not.
    project.scratch.write("store/new", "1\n");
    project.scratch.write("store/dir/in", "1\n");
    assert_eq!(project.ran(), ["both", "doubts", "lists"]);
    // The link was there, and now it leads to something.
    project.scratch.write("else", "1\n");
    assert_eq!(project.ran(), ["doubts", "leads"]);
    // Nothing was at the file itself until now, and that always counts.
    project.scratch.write("store/last", "1\n");
    assert_eq!(
        project.ran(),
        ["below", "both", "doubts", "fills", "gone", "inside", "leads", "lists", "looks", "other"]
    );
    // These found it there now.
    project.scratch.write("store/new", "2\n");
    assert_eq!(project.ran(), ["both", "doubts", "gone", "lists"]);
    project.scratch.write("store/made", "2\n");
    assert_eq!(project.ran(), ["doubts", "fills"]);
    assert_eq!(project.ran(), ["doubts"]);
}

/// A project with `prog`, the program of each unit `start:`, and two other names of that file: `alias` leads to it, and
/// `other` is the same file.
fn with_program(units: &[&'static str]) -> Project {
    let project = Project::new(units, &["--watch"]);
    fs::copy(env!("CARGO_BIN_EXE_marked-plugin"), project.scratch.path("prog")).unwrap();
    symlink("prog", project.scratch.path("alias")).unwrap();
    fs::hard_link(project.scratch.path("prog"), project.scratch.path("other")).unwrap();
    project
}

/// Gives `prog` one more byte at its end, with which it still runs.
fn edit_program(project: &Project) {
    let mut prog = fs::OpenOptions::new().append(true).open(project.scratch.path("prog")).unwrap();
    std::io::Write::write_all(&mut prog, b"\n").unwrap();
}

/// Tests 12 and 14 of the contract: a part of the start names the program's own file. Where the program used that file only to
/// start, an edit of it runs nothing. Where it used the file again after its own code began, it runs: by its name, by another
/// path to it, or by starting itself again, as a child that marks nothing or in the same process.
#[test]
fn a_program_that_uses_its_own_file_after_its_code_began_runs_when_that_changes_and_no_other() {
    let units = [
        "early=start:nothing",
        "reads=start:read:prog",
        "late=start:late",
        "exe=start:read:/proc/self/exe",
        "link=start:read:alias",
        "named=start:read:other",
        "child=start:child",
        "again=start:again",
    ];
    let project = with_program(&units);
    assert_eq!(project.ran().len(), units.len());
    let again = project.run();
    assert!(again.values().all(|how| how.starts_with("kept")), "{again:?}");
    let record = project.records("early")[0].to_string();
    assert!(!record.contains(r#"{"file":"prog"}"#) && record.contains(r#"{"own":["start","prog"]}"#), "{record}");
    edit_program(&project);
    assert_eq!(project.ran(), ["again", "child", "exe", "late", "link", "named", "reads"]);
}

/// Runs units whose program is a copy of `prog` that lies in this directory only for this run. Gives those that ran, each with why.
/// `swaps` has a copy of its own: what it puts there is no longer the same file for any unit beside it.
fn ran_in(project: &mut Project, dir: &str) -> BTreeMap<String, String> {
    let (at, own) = (format!("{dir}/prog"), format!("{dir}/own/prog"));
    fs::create_dir_all(project.scratch.path(dir).join("own")).unwrap();
    for copy in [&at, &own] {
        fs::copy(project.scratch.path("prog"), project.scratch.path(copy)).unwrap();
    }
    let does = [
        ("again", "again"),
        ("cat", "cat:{at}"),
        ("child", "child"),
        ("exe", "read:/proc/self/exe"),
        ("never", "never"),
        ("nothing", "nothing"),
        ("read", "read:{at}"),
        ("swaps", "swaps"),
    ];
    let unit = |(name, what): (&str, &str)| {
        let program = if name == "swaps" { &own } else { &at };
        format!("{name}=after:{program}:{}", what.replace("{at}", &at))
    };
    project.units = does.iter().map(|one| &*unit(*one).leak()).collect();
    let ran = project.run().into_iter().filter(|(_, how)| how.starts_with("ran")).collect();
    fs::remove_dir_all(project.scratch.path(dir)).unwrap();
    ran
}

/// A plug-in can say what stands for the bytes of a file of the start. Then that can lie elsewhere the next time, and a unit that used
/// it after its own code began runs only when these bytes change. It has to be one and the same file at each use.
#[test]
fn what_stands_for_the_bytes_of_a_program_counts_for_a_unit_that_used_them_after_its_start() {
    let mut project = Project::new(&[], &["--watch", "--accept", "plug-in"]);
    fs::copy(env!("CARGO_BIN_EXE_marked-plugin"), project.scratch.path("prog")).unwrap();
    let after_edit = ["again", "cat", "child", "exe", "never", "read", "swaps"];
    // One never said that its start was over, and one put another file there.
    let whole = ["never", "swaps"];
    assert_eq!(ran_in(&mut project, "one").len(), 8);
    let ran = ran_in(&mut project, "two");
    assert!(ran.keys().eq(&whole), "{ran:#?}");
    edit_program(&project);
    let ran = ran_in(&mut project, "three");
    assert!(ran.keys().eq(&after_edit), "{ran:#?}");
    let ran = ran_in(&mut project, "four");
    assert!(ran.keys().eq(&whole), "{ran:#?}");
    let has = |unit: &str| {
        // Its output can name the program too, so only what it asked counts.
        let record = project.records(unit).swap_remove(0);
        let asked = record["asked"].to_string();
        (asked.contains(r#"{"own":["bytes","prog"]}"#), asked.contains(r#"/prog""#), record)
    };
    for (unit, by_bytes, by_file) in [("read", true, false), ("nothing", false, false), ("swaps", false, true)] {
        let (bytes, file, record) = has(unit);
        assert_eq!((bytes, file), (by_bytes, by_file), "{unit}: {record:#}");
    }
}

/// The memory of a program goes out only where the record has the bytes of that program. What stands for them is not enough: it says
/// nothing of which file the program was.
#[test]
fn a_memory_counts_where_only_something_else_stands_for_the_bytes_of_its_program() {
    let project = Project::new(&["uses=after:one/prog:memory"], &["--watch", "--accept", "plug-in"]);
    project.scratch.write("store/x", "one");
    fs::create_dir(project.scratch.path("one")).unwrap();
    fs::copy(env!("CARGO_BIN_EXE_marked-plugin"), project.scratch.path("one/prog")).unwrap();
    project.run();
    assert_eq!(project.ran(), NONE);
    let record = project.records("uses")[0].to_string();
    assert!(record.contains(r#"{"own":["bytes","prog"]}"#) && !record.contains(r#""one/prog""#), "{record}");
    project.scratch.write("store/x", "two");
    assert_eq!(project.ran(), ["uses"]);
}

/// A part with both words hides a file only where both hold.
#[test]
fn a_part_of_the_start_and_of_programs_hides_only_what_these_programs_used_to_start() {
    let units = [
        "early=startby:me:nothing",
        "late=startby:me,/bin/cat:cat:prog",
        "other=startby:/bin/cat:nothing",
        "start=start:nothing",
    ];
    let mut project = with_program(&units);
    project.options.extend(["--accept", "plug-in"]);
    project.run();
    assert_eq!(project.ran(), NONE);
    edit_program(&project);
    assert_eq!(project.ran(), ["late", "other"]);
}

/// Test 13 of the contract: the same part, and the program never looks at its `ready` mark. Then the part hides nothing.
#[test]
fn a_part_of_the_start_hides_nothing_where_the_program_never_looks() {
    let project = with_program(&["never=start:never"]);
    project.run();
    assert_eq!(project.ran(), NONE);
    let record = project.records("never")[0].to_string();
    assert!(record.contains(r#"{"file":"prog"}"#), "{record}");
    edit_program(&project);
    assert_eq!(project.ran(), ["never"]);
}

/// Some runtimes ask where their program is before its own code begins. What lies there is of the start then, as the file is: it
/// can be a link the next time.
#[test]
fn what_lies_at_a_file_of_the_start_counts_only_where_the_program_looked_after_its_code_began() {
    let project = with_program(&["early=start:looks", "late=start:looks-late"]);
    project.run();
    assert_eq!(project.ran(), NONE);
    let names_it = |unit| project.records(unit)[0].to_string().contains(r#"{"link":"prog"}"#);
    assert_eq!([names_it("early"), names_it("late")], [false, true]);
    fs::rename(project.scratch.path("prog"), project.scratch.path("far")).unwrap();
    symlink("far", project.scratch.path("prog")).unwrap();
    assert_eq!(project.ran(), ["late"]);
    // Now a look at the path says nothing of the file.
    fs::hard_link(project.scratch.path("far"), project.scratch.path("further")).unwrap();
    fs::remove_file(project.scratch.path("prog")).unwrap();
    symlink("further", project.scratch.path("prog")).unwrap();
    assert_eq!(project.ran(), ["late"]);
}

/// Where one process does several units, the code of the first has run before the second one's look.
#[test]
fn a_part_of_the_start_hides_its_file_only_for_the_first_unit_of_a_process() {
    let project = with_program(&["first=warm:", "second=warm:", "third=read:prog"]);
    project.run();
    assert_eq!(project.ran(), NONE);
    edit_program(&project);
    assert_eq!(project.ran(), ["second", "third"]);
}

/// Checks what only the plug-in read. Gives whether all was well, and the lines that it printed.
fn check_beside(project: &Project) -> (bool, Vec<Value>, String) {
    let mut engine = project.engine("check");
    engine.arg("--root").arg(project.scratch.path("")).args(["--beside", "10"]).args(&project.options);
    engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(&project.units);
    let done = engine.output().unwrap();
    let lines = String::from_utf8(done.stdout).unwrap();
    let lines = lines.lines().map(|line| serde_json::from_str(line).unwrap()).collect();
    (done.status.success(), lines, String::from_utf8(done.stderr).unwrap())
}

#[test]
fn the_kit_finds_a_value_that_the_plug_in_read_and_handed_over_without_a_question() {
    let options = ["--watch", "--give", "HAND_OUT", "--accept", "plug-in"];
    let mut project = Project::new(&["one=read:a.txt", "told=told:"], &options);
    project.hands_out = true;
    project.scratch.write("a.txt", "one");
    project.scratch.write("plan.txt", "level 1");
    project.run();
    project.scratch.write("plan.txt", "level 2");
    assert_eq!(project.ran(), NONE, "the fault: `told` got the first line, and nothing asks for it");
    project.scratch.write("plan.txt", "level 1");

    let (is_good, missed, said) = check_beside(&project);
    assert!(!is_good, "{said}");
    assert!(missed.iter().all(|one| one["unit"] == "told" && one["file"] == "plan.txt"), "{missed:?}");
    assert!(missed.iter().any(|one| one["now"]["found"]["text"] == "level 2"), "{missed:?}");
    assert_eq!(project.scratch.read("plan.txt"), "level 1", "the file is as it was");

    // Without that unit the same check finds nothing, though it changed the same file.
    let mut project = Project::new(&["one=read:a.txt"], &options);
    project.hands_out = true;
    project.scratch.write("a.txt", "one");
    project.scratch.write("plan.txt", "level 1");
    let (is_good, missed, said) = check_beside(&project);
    assert!(is_good && missed.is_empty(), "{missed:?} {said}");
    assert!(said.contains("1 files were changed, 3 kept units ran again, and 0 gave something else"), "{said}");
    let originals = project.scratch.store_dir().join("originals");
    assert_eq!(fs::read_dir(originals).unwrap().count(), 0, "nothing is left that a later command would put back");
}

#[test]
fn the_kit_finds_an_answer_that_names_made_and_reads_a_file() {
    let options = ["--watch", "--give", "HAND_OUT", "--accept", "plug-in"];
    let mut project = Project::new(&["asks=asks:"], &options);
    project.hands_out = true;
    project.scratch.write("plan.txt", "level 1");
    // It is asked anew in each run, so an edit between two runs is seen, and no unit is kept wrongly.
    project.run();
    project.scratch.write("plan.txt", "level 2");
    assert_eq!(project.ran(), ["asks"]);
    let (is_good, found, said) = check_beside(&project);
    assert!(!is_good && said.contains("changed without saying that they rest on that file"), "{said}");
    assert!(found.iter().all(|one| one["unit"].is_null()), "{found:?}");
    let one = found.iter().find(|one| one["now"] == "level 3").unwrap_or_else(|| panic!("{found:?}"));
    assert_eq!((&one["file"], &one["question"]), (&json!("plan.txt"), &json!({"own": ["line", "plan.txt"]})));
    assert_eq!((&one["kept"], &one["rests_on"][0][0]), (&json!("level 2"), &json!({"made": null})));
}

#[test]
fn a_file_with_which_the_plug_in_always_stops_is_not_called_checked() {
    let options = ["--watch", "--give", "HAND_OUT", "--accept", "plug-in"];
    let mut project = Project::new(&["one=read:a.txt", "stops"], &options);
    project.hands_out = true;
    project.scratch.write("a.txt", "one");
    project.scratch.write("plan.txt", "it compiles");
    let (is_good, found, said) = check_beside(&project);
    assert!(!is_good && found.is_empty(), "{found:?}");
    assert!(said.contains("1 files were not checked") && said.contains("plan.txt"), "{said}");
}

/// A unit looked for its cache without following a link, found nothing there, and wrote it, as an interpreter does with the
/// compiled form of a module, and its plug-in says that it used the cache only in part. Whether a link lies there still
/// counts, and the engine is not told who put the file there, so the run after it runs the unit again: that is only slow.
/// A link that comes there later counts as well.
#[test]
fn a_cache_that_its_unit_found_absent_and_wrote_runs_it_again() {
    let options = ["--watch", "--give", "HAND_OUT", "--accept", "plug-in"];
    let mut project = Project::new(&["cached=cache:module.cache"], &options);
    project.hands_out = true;
    assert_eq!(project.ran(), ["cached"]);
    let again = project.run();
    assert!(again["cached"].contains(r#"{"link":"module.cache"}"#), "nothing lay there when it looked: {again:?}");
    fs::remove_file(project.scratch.path("module.cache")).unwrap();
    symlink("nowhere", project.scratch.path("module.cache")).unwrap();
    let linked = project.run();
    assert!(linked["cached"].contains(r#"{"link":"module.cache"}"#), "a link that leads nowhere: {linked:?}");
}

/// Writes `text` at `path` in the project once a waiting unit says in its memory that it looked there.
fn write_when_looked(project: &Project, path: &str, text: &'static str) -> std::thread::JoinHandle<()> {
    let (looked, at) = (project.scratch.path("memory/looked"), project.scratch.path(path));
    std::thread::spawn(move || {
        for _ in 0..3000 {
            if looked.exists() {
                return fs::write(&at, text).unwrap();
            }
            std::thread::sleep(std::time::Duration::from_millis(10));
        }
        panic!("the unit never looked");
    })
}

/// The unit found nothing where its plug-in says that it used a file in part, and somebody else put a file there while it
/// ran. The unit never saw that file, so the run after it runs the unit.
#[test]
fn a_cache_that_somebody_else_put_where_the_unit_found_nothing_runs_it_again() {
    let options = ["--watch", "--give", "HAND_OUT", "--accept", "plug-in"];
    let mut project = Project::new(&["waits=wait:module.cache"], &options);
    project.hands_out = true;
    let writer = write_when_looked(&project, "module.cache", "cache");
    assert_eq!(project.ran(), ["waits"]);
    writer.join().unwrap();
    let again = project.run();
    assert!(again["waits"].contains(r#"{"link":"module.cache"}"#), "it never saw that file: {again:?}");
}

/// The same, where another unit of the run wrote the file, before the plug-in said that the first one ended.
#[test]
fn a_cache_that_another_unit_wrote_where_the_unit_found_nothing_runs_it_again() {
    let options = ["--watch", "--give", "HAND_OUT", "--accept", "plug-in"];
    let mut project = Project::new(&["a=peek:module.cache", "b=cache:module.cache"], &options);
    project.hands_out = true;
    assert_eq!(project.ran(), ["a", "b"]);
    let again = project.run();
    assert!(again["a"].contains(r#"{"link":"module.cache"}"#), "it never saw that file: {again:?}");
}

/// The same, where the unit wrote its cache itself, and somebody else wrote other bytes there before the unit ended.
#[test]
fn a_cache_that_somebody_else_changed_after_the_unit_wrote_it_runs_it_again() {
    let options = ["--watch", "--give", "HAND_OUT", "--accept", "plug-in"];
    let mut project = Project::new(&["waits=waitcache:module.cache"], &options);
    project.hands_out = true;
    let writer = write_when_looked(&project, "module.cache", "other");
    assert_eq!(project.ran(), ["waits"]);
    writer.join().unwrap();
    let again = project.run();
    assert!(again["waits"].contains(r#"{"link":"module.cache"}"#), "it never saw those bytes: {again:?}");
}

#[test]
fn the_word_of_the_plug_in_stands_for_a_unit_that_runs_nothing_and_for_no_other() {
    let units = ["runs_nothing=read:a.txt", "claims=read:a.txt", "other=read:b.txt"];
    let project = Project::new(&units, &["--watch"]);
    project.scratch.write("a.txt", "one");
    project.scratch.write("b.txt", "one");
    project.run();
    let again = project.run();
    assert!(again["runs_nothing"].contains("the plug-in vouches"), "{again:?}");
    assert!(again["claims"].contains("the engine saw its run"), "{again:?}");
    project.scratch.write("a.txt", "two");
    assert_eq!(project.ran(), ["claims"], "it read the file, though the plug-in says that this is all");
}

#[test]
fn the_reason_names_each_gap() {
    let project = Project::new(&["two=shell:df . > /dev/null; kill -0 1 2> /dev/null; echo x"], &["--watch"]);
    project.run();
    let again = project.run();
    assert!(
        again["two"].contains("how much space is free") && again["two"].contains("a process that is not"),
        "{again:?}"
    );
}

#[test]
fn the_engine_takes_the_digests_that_the_recorder_made() {
    let project = Project::new(&["one=read:a.txt"], &["--watch"]);
    project.scratch.write("a.txt", "one");
    // Older than one tick of the clock, so that its times say whether it changed.
    std::thread::sleep(std::time::Duration::from_millis(80));
    // A unit without a record: nothing but the recorder asks for this file.
    project.run();
    let stamps = fs::read(project.scratch.store_dir().join("stamps")).unwrap();
    let digest = incremental::world::digest(b"one");
    assert!(String::from_utf8_lossy(&stamps).contains(&digest));
}

#[test]
fn a_file_that_the_kit_changed_is_put_back_although_the_kit_was_killed() {
    let options = ["--watch", "--give", "HAND_OUT", "--accept", "plug-in"];
    let mut project = Project::new(&["slow=shell:sleep 0.2; cat a.txt"], &options);
    project.hands_out = true;
    project.scratch.write("a.txt", "one");
    project.scratch.write("plan.txt", "level 1");
    let mut engine = project.engine("check");
    engine.arg("--root").arg(project.scratch.path("")).args(["--beside", "10"]).args(&project.options);
    engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(&project.units);
    let mut engine = engine.stdout(Stdio::null()).stderr(Stdio::null()).spawn().unwrap();
    let until = Instant::now() + Duration::from_secs(60);
    while project.scratch.read("plan.txt") == "level 1" && Instant::now() < until {
        std::thread::sleep(Duration::from_millis(1));
    }
    engine.kill().unwrap();
    engine.wait().unwrap();
    assert_ne!(project.scratch.read("plan.txt"), "level 1", "it was killed in the middle");
    project.run();
    assert_eq!(project.scratch.read("plan.txt"), "level 1");
    project.scratch.write("plan.txt", "level 2");
    project.run();
    assert_eq!(project.scratch.read("plan.txt"), "level 2", "it is put back once");
}

#[test]
fn what_a_killed_check_changed_and_a_person_edited_since_is_left_alone() {
    let scratch = Scratch::new();
    let (path, root) = (scratch.path("plan.txt"), scratch.path(""));
    // The check writes each content whole, so a file that holds the start of one of them is a person's.
    for (left, is_ours) in [
        ("level 2", true),
        ("level 1\nmore", true),
        ("lev", false),
        ("", false),
        ("level 1\nmo", false),
        ("level 2, by hand", false),
        ("mine", false),
    ] {
        let store = scratch.store();
        store.keep_original(&path, b"level 1\nmore", b"level 2").unwrap();
        fs::write(&path, left).unwrap();
        let edited = store.put_back(&root).unwrap();
        assert_eq!(scratch.read("plan.txt"), if is_ours { "level 1\nmore" } else { left });
        assert_eq!(edited.is_empty(), is_ours, "{left:?}");
        for one in edited {
            assert_eq!((one.path, fs::read(one.was).unwrap()), (path.clone(), b"level 1\nmore".to_vec()));
            assert_eq!(one.why, "somebody edited it since");
        }
        // A second time nothing is left to do, or the same is said again.
        assert_eq!(store.put_back(&root).unwrap().is_empty(), is_ours);
    }
    fs::remove_file(&path).unwrap();
    assert_eq!(scratch.store().put_back(&root).unwrap().len(), 1, "a person removed it");
    assert!(!path.exists());
    assert!(scratch.store().put_back("/elsewhere".as_ref()).unwrap().is_empty());
}

#[test]
fn a_file_that_a_killed_check_changed_is_put_back_with_its_permissions() {
    let scratch = Scratch::new();
    let (path, root) = (scratch.path("run.sh"), scratch.path(""));
    scratch.write("run.sh", "made");
    fs::set_permissions(&path, fs::Permissions::from_mode(0o751)).unwrap();
    scratch.store().keep_original(&path, b"was", b"made").unwrap();
    assert!(scratch.store().put_back(&root).unwrap().is_empty());
    assert_eq!(scratch.read("run.sh"), "was");
    assert_eq!(fs::metadata(&path).unwrap().permissions().mode() & 0o777, 0o751);
}

/// Runs the engine under the recorder in `root`, with this store, for these units of the marked plug-in. Gives for each
/// unit the word that the engine said of it: `kept`, `restored` or `ran`.
fn in_checkout(store: &Path, root: &Path, units: &[&str], given: &[(&str, String)]) -> BTreeMap<String, String> {
    let mut engine = Command::new(env!("CARGO_BIN_EXE_incremental-engine"));
    engine.arg("run").arg("--store").arg(store).arg("--root").arg(root).arg("--watch");
    // A unit that starts a program names it in a part of its own, for which the plug-in answers.
    if units.iter().any(|unit| unit.contains("=startby:")) || given.iter().any(|(name, _)| *name == "HAND_OUT") {
        engine.args(["--accept", "plug-in"]);
    }
    for (name, value) in given {
        engine.args(["--give", name]).env(name, value);
    }
    engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(units);
    let ran = engine.output().unwrap();
    assert!(ran.status.success(), "{}", String::from_utf8_lossy(&ran.stderr));
    let said = String::from_utf8(ran.stdout).unwrap();
    let line = |one: &str| {
        let (word, rest) = one.split_once(' ')?;
        Some((rest.trim_start().split_once(": ")?.0.to_owned(), word.to_owned()))
    };
    said.lines().map(|one| line(one).unwrap_or_else(|| panic!("no line of a unit: {one:?}"))).collect()
}

/// Two checkouts `a` and `b` of one project with the same bytes, which share a store. Every unit runs in the first. Then
/// `data/target.txt` of the FIRST changes, so that a unit which reads it by its whole path would give another answer in
/// the second than its record says. Gives what the engine said of each unit in the second checkout.
fn in_another_checkout(units: &[&str], given: &dyn Fn(&Path) -> Vec<(&str, String)>) -> BTreeMap<String, String> {
    let scratch = Scratch::new();
    for checkout in ["a", "b"] {
        scratch.write(&format!("{checkout}/data/target.txt"), "A\n");
        scratch.write(&format!("{checkout}/data/plain.txt"), "the same\n");
    }
    let first = scratch.path("a").canonicalize().unwrap();
    let whole = first.display().to_string();
    for checkout in ["a", "b"] {
        // Both checkouts hold the same bytes: the path of the first, whole, and in a piece without its first slash.
        scratch.write(&format!("{checkout}/data/where.txt"), &format!("{whole}/data/target.txt\n"));
        scratch.write(&format!("{checkout}/data/part.txt"), &format!("{}\n", whole.trim_start_matches('/')));
        // The program that a unit `start:` or `startby:` starts. The same bytes in both checkouts.
        if units.iter().any(|unit| unit.contains("=startby:") || unit.contains("=start:")) {
            let prog = scratch.path(&format!("{checkout}/prog"));
            fs::copy(env!("CARGO_BIN_EXE_marked-plugin"), &prog).unwrap();
        }
    }
    let store = scratch.store_dir();
    let said = in_checkout(&store, &first, units, &given(&first));
    assert!(said.values().all(|word| word == "ran"), "all of them run in the first checkout: {said:?}");
    scratch.write("a/data/target.txt", "B\n");
    let second = scratch.path("b").canonicalize().unwrap();
    in_checkout(&store, &second, units, &given(&first))
}

#[test]
fn a_unit_that_named_a_file_of_the_project_by_its_whole_path_runs_in_another_checkout() {
    let said = in_another_checkout(&["whole=follow:data/where.txt", "plain=read:data/plain.txt"], &|_| Vec::new());
    assert_eq!(said.get("whole").map(String::as_str), Some("ran"), "{said:?}");
    assert_ne!(said.get("plain").map(String::as_str), Some("ran"), "the control: it knows no whole path: {said:?}");
}

#[test]
fn a_whole_path_that_a_unit_put_together_out_of_pieces_counts_too() {
    let said = in_another_checkout(&["built=pieces:data/part.txt", "plain=read:data/plain.txt"], &|_| Vec::new());
    assert_eq!(said.get("built").map(String::as_str), Some("ran"), "{said:?}");
    assert_ne!(said.get("plain").map(String::as_str), Some("ran"), "the control: {said:?}");
}

#[test]
fn a_variable_whose_value_is_the_root_tells_each_unit_where_it_is() {
    let units = ["plain=read:data/plain.txt"];
    let said = in_another_checkout(&units, &|root| vec![("WHERE", root.display().to_string())]);
    assert_eq!(said.get("plain").map(String::as_str), Some("ran"), "{said:?}");
    let other = in_another_checkout(&units, &|_| vec![("WHERE", "nowhere".to_owned())]);
    assert_ne!(other.get("plain").map(String::as_str), Some("ran"), "the control: it names no root: {other:?}");
}

#[test]
fn an_argument_of_the_plug_in_that_is_the_root_tells_each_unit_where_it_is() {
    let names_the_root = |says_where: bool| {
        let scratch = Scratch::new();
        for checkout in ["a", "b"] {
            scratch.write(&format!("{checkout}/data/plain.txt"), "the same\n");
        }
        let (first, second) = (scratch.path("a").canonicalize().unwrap(), scratch.path("b").canonicalize().unwrap());
        let told =
            format!("other=told:{}", if says_where { first.display().to_string() } else { "nowhere".to_owned() });
        let units = ["plain=read:data/plain.txt", &told];
        let store = scratch.store_dir();
        let said = in_checkout(&store, &first, &units, &[]);
        assert!(said.values().all(|word| word == "ran"), "{said:?}");
        in_checkout(&store, &second, &units, &[])
    };
    let said = names_the_root(true);
    assert_eq!(said.get("plain").map(String::as_str), Some("ran"), "{said:?}");
    let other = names_the_root(false);
    assert_ne!(other.get("plain").map(String::as_str), Some("ran"), "the control: {other:?}");
}

/// What the engine says of a unit in a second checkout, where the plug-in starts a process for each unit after these words.
fn handed(words: &[&str], unit: &str) -> String {
    let name = unit.split('=').next().unwrap();
    let said = in_another_checkout(&[words, &[unit]].concat(), &|_| vec![("HAND_OUT", "1".to_owned())]);
    said.get(name).unwrap_or_else(|| panic!("no word of {name}: {said:?}")).clone()
}

#[test]
fn a_variable_with_the_root_that_a_plug_in_sets_tells_each_unit_where_it_is_unless_it_hears_who_reads_it() {
    let plain = "plain=read:data/plain.txt";
    assert_eq!(handed(&["set:WHERE:{root}/x"], plain), "ran");
    assert_ne!(handed(&["set:WHERE:nowhere"], plain), "ran", "the control: it names no root");
    assert_ne!(handed(&["set:WHERE:{root}/x", "hears:WHERE"], plain), "ran", "the plug-in hears who reads it");
    assert_eq!(handed(&["set:WHERE:{root}/x", "hears:OTHER"], plain), "ran", "it hears of another one");
    assert_eq!(handed(&["set:WHERE:{root}/x", "set:TOO:{root}", "hears:WHERE"], plain), "ran", "one of two");
    assert_ne!(handed(&["hears:WHERE"], plain), "ran", "a name that the plug-in does not set is no fault");
}

#[test]
fn a_variable_with_the_root_that_a_unit_sets_for_its_own_program_tells_it_where_it_is() {
    let sets = "sets=sets:data/part.txt";
    assert_eq!(handed(&[], sets), "ran");
    assert_ne!(handed(&["hears:WHERE"], sets), "ran", "the plug-in hears who reads it, whoever set it");
    assert_ne!(handed(&[], "plain=read:data/plain.txt"), "ran", "the control");
}

/// The place `lib` is another directory in the second run, in the same checkout.
#[test]
fn a_variable_with_another_place_in_it_tells_a_unit_where_that_is() {
    let after_a_move = |value: &str| {
        let scratch = Scratch::new();
        scratch.write("data/plain.txt", "the same\n");
        let run = |at: &str| {
            let words = [format!("place:lib:{at}"), format!("set:WHERE:{}", value.replace("{lib}", at))];
            let units = [&words[0], &words[1], "plain=read:data/plain.txt"];
            in_checkout(&scratch.store_dir(), &scratch.path(""), &units, &[("HAND_OUT", "1".to_owned())])["plain"]
                .clone()
        };
        assert_eq!(run("build/one"), "ran");
        assert_ne!(run("build/one"), "ran", "the control: it did not move");
        run("build/two")
    };
    assert_eq!(after_a_move("{lib}/x"), "ran");
    assert_ne!(after_a_move("nowhere"), "ran", "the control: the variable names no place");
}

/// The program of a unit reads where it is in what the kernel says of it: `/proc/self/maps` names its own file by the whole
/// path. Its result has that in capitals, so no output holds the path as it stands. It holds in that checkout alone.
/// The control, a program that says nothing of where it is, is kept there.
#[test]
fn a_program_that_reads_its_own_path_in_its_maps_holds_in_that_checkout_alone() {
    let said = in_another_checkout(&["maps=start:maps", "plain=start:nothing"], &|_| vec![]);
    assert_eq!(said.get("maps").map(String::as_str), Some("ran"), "{said:?}");
    assert_ne!(
        said.get("plain").map(String::as_str),
        Some("ran"),
        "the control: it does not know where it is: {said:?}"
    );
}

/// A plug-in hands the program of its unit a variable whose value holds the root, and says nothing of it; the program uses it
/// where nobody hears, in its own memory, and says it in capitals. The variable counts by itself, so the unit runs in another
/// checkout. The plug-in learns the root from a link in `/proc/self/fd`. With a
/// value that holds no place the unit is kept there.
#[test]
fn a_variable_that_the_plug_in_hands_over_with_the_root_in_it_holds_the_unit_in_its_checkout() {
    let said = in_another_checkout(&["told=start:variable:WHERE", "hands-where"], &|_| vec![]);
    assert_eq!(said.get("told").map(String::as_str), Some("ran"), "{said:?}");
    let other = in_another_checkout(&["told=start:variable:WHERE", "hands-nowhere"], &|_| vec![]);
    assert_ne!(other.get("told").map(String::as_str), Some("ran"), "the control: it names no place: {other:?}");
}

/// The same, where the plug-in learns the root by `getcwd`, which the recorder hears.
#[test]
fn a_variable_that_the_plug_in_hands_over_with_the_root_from_getcwd_holds_the_unit_in_its_checkout() {
    let said = in_another_checkout(&["told=start:variable:WHERE", "hands-where-cwd"], &|_| vec![]);
    assert_eq!(said.get("told").map(String::as_str), Some("ran"), "{said:?}");
}

/// The same, where the program reads the variable in `/proc/self/environ`.
#[test]
fn a_variable_with_the_root_in_it_that_a_program_reads_in_its_environ_holds_the_unit_in_its_checkout() {
    let said = in_another_checkout(&["env=start:environ:WHERE", "hands-where"], &|_| vec![]);
    assert_eq!(said.get("env").map(String::as_str), Some("ran"), "{said:?}");
    let other = in_another_checkout(&["env=start:environ:WHERE", "hands-nowhere"], &|_| vec![]);
    assert_ne!(other.get("env").map(String::as_str), Some("ran"), "the control: it names no place: {other:?}");
}

/// A plug-in can say that only these programs used something, and what they used alone stays out of the record. The place
/// is no such use: a whole path says where the work is, whichever program named it. Here the program that the plug-in
/// answers for is the only one that names it, and the unit still holds in its checkout alone.
#[test]
fn a_whole_path_of_a_program_that_the_plug_in_answers_for_holds_the_unit_in_its_checkout() {
    let units = ["started=startby:prog:follow:data/where.txt", "plain=read:data/plain.txt"];
    let said = in_another_checkout(&units, &|_| Vec::new());
    assert_eq!(said.get("started").map(String::as_str), Some("ran"), "{said:?}");
    assert_ne!(said.get("plain").map(String::as_str), Some("ran"), "the control: it knows no whole path: {said:?}");
}

/// The load program has a recorder of its own in this engine, and the kernel gives the orphans of both to the engine. One that
/// the load made while a unit was at work is no process that the unit left running.
#[test]
fn a_process_that_the_load_program_left_running_was_not_left_by_a_unit() {
    let project = Project::new(&["loads", "one=shell:sleep 1; cat a.txt"], &["--watch"]);
    project.scratch.write("a.txt", "one");
    let load = r#"echo '{"plugin": {"speaks": 3, "name": "marked", "version": "1"}}'
(while :; do (sleep 2 &); sleep 0.1; done) < /dev/null > /dev/null 2>&1 &
while read -r request; do echo '{"answers": []}'; done
kill $!
"#;
    project.scratch.write("load.sh", load);
    // Without a complete record it would run once more in this same run, since the load that left something does not hold.
    assert_eq!(project.run()["one"], "ran: it has no record");
    assert_eq!(project.records("one")[0]["complete"], json!(true));
    assert_eq!(project.ran(), NONE);
}

/// Another program has a file open for writing that a unit reads and nobody declared. The unit is kept for as long as the file
/// holds the same, and status says that the file is open. A write of the holder runs the unit.
#[test]
fn an_undeclared_file_that_somebody_holds_open_keeps_its_unit_until_it_holds_something_else() {
    let project = Project::new(&["file=read:base", "other=read:other.txt"], &["--watch"]);
    project.scratch.write("base", "one");
    project.scratch.write("other.txt", "one");
    let holder = fs::File::options().write(true).open(project.scratch.path("base")).unwrap();
    std::thread::sleep(Duration::from_millis(60));
    assert_eq!(project.ran(), ["file", "other"]);
    assert_eq!(project.ran(), NONE);
    let said = |project: &Project| {
        let mut engine = project.engine("status");
        engine.arg("--root").arg(project.scratch.path("")).args(&project.options);
        engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(&project.units);
        let said = String::from_utf8(engine.output().unwrap().stdout).unwrap();
        said.lines().filter(|line| line.starts_with("open ")).map(str::to_owned).collect::<Vec<String>>()
    };
    let open = said(&project);
    assert!(open.len() == 1 && open[0].starts_with("open      base: somebody has it open for writing"), "{open:?}");
    std::os::unix::fs::FileExt::write_all_at(&holder, b"two", 0).unwrap();
    // While the write is younger than a tick of the clock, the next one can have the same time, so there is no answer yet.
    std::thread::sleep(Duration::from_millis(60));
    assert_eq!(project.ran(), ["file"]);
    assert_eq!(project.ran(), NONE);
    drop(holder);
    assert_eq!(project.ran(), NONE);
    assert_eq!(said(&project), NONE);
}

/// Somebody has a file mapped for writing that a unit reads and nobody declared. It changes only after the unit ended, and its time
/// is still the one that it had in the unit. So nothing may stand for that time: the next run reads the file, also where nobody
/// has it any more by then.
#[test]
fn an_undeclared_file_that_changes_through_a_map_after_its_unit_ended_runs_it() {
    let project = Project { scratch: Scratch::in_memory(), ..Project::new(&["file=read:base"], &["--watch"]) };
    project.scratch.write("base", "a");
    let path = project.scratch.path("base");
    let map = Map::new(&path);
    map.put(b'b');
    std::thread::sleep(Duration::from_millis(60));
    let before = time(&path);
    assert_eq!(project.ran(), ["file"]);
    assert_eq!(project.ran(), NONE, "somebody has it, and it holds what it held");
    map.put(b'c');
    assert_eq!(project.ran(), ["file"], "a result of the old bytes was kept");
    assert_eq!(project.ran(), NONE);
    map.put(b'd');
    drop(map);
    assert_eq!(project.ran(), ["file"], "a result of the old bytes was kept, and nobody has the file any more");
    assert_eq!(project.ran(), NONE);
    assert_eq!(time(&path), before, "the time moved, so this shows nothing");
}

/// A unit reads a file twice through links, and nobody declared it. Somebody turns one of the links after the first time and turns it
/// back after the second. The recorder looks at the file once for the unit, and all is at the end as it was at that look. So only the
/// time of the link says that the unit can have read something else. The same without a turn, and turned and turned back between two
/// runs, keeps the unit.
#[test]
fn an_undeclared_file_behind_a_link_that_was_turned_and_turned_back_while_the_unit_ran_runs_it() {
    let waits = |word: &str| format!("while ! test -e memory/{word}; do sleep 0.01; done");
    for (path, link, [there, elsewhere]) in [
        ("l/in", "l", ["v1", "v2"]),
        ("l/s/in", "l", ["v1", "v2"]),
        ("ll/in", "ll", ["l", "v2"]),
        ("ll/in", "l", ["v1", "v2"]),
    ] {
        let line = format!(
            "cat {path}; : > memory/first; {}; cat {path}; : > memory/second; {}",
            waits("turned"),
            waits("back")
        );
        let line: &'static str = format!("twice=shell:{line}").leak();
        let mut project = Project::new(&[line], &["--watch", "--give", "HAND_OUT", "--accept", "plug-in"]);
        project.hands_out = true;
        for (dir, text) in [("v1", "1"), ("v2", "2")] {
            project.scratch.write(&format!("{dir}/in"), text);
            project.scratch.write(&format!("{dir}/s/in"), text);
        }
        for (to, at) in [("v1", "l"), ("l", "ll")] {
            std::os::unix::fs::symlink(to, project.scratch.path(at)).unwrap();
        }
        let turn = |to: &str| {
            std::os::unix::fs::symlink(to, project.scratch.path("next")).unwrap();
            fs::rename(project.scratch.path("next"), project.scratch.path(link)).unwrap();
        };
        std::thread::sleep(Duration::from_millis(60));
        // Gives what the unit read, where it ran.
        let run = |turns: bool| {
            let _ = fs::remove_dir_all(project.scratch.path("memory"));
            fs::create_dir(project.scratch.path("memory")).unwrap();
            let is_over = std::sync::atomic::AtomicBool::new(false);
            std::thread::scope(|scope| {
                scope.spawn(|| {
                    for (seen, done, to) in [("first", "turned", elsewhere), ("second", "back", there)] {
                        while !project.scratch.path(&format!("memory/{seen}")).exists() {
                            if is_over.load(std::sync::atomic::Ordering::Relaxed) {
                                return;
                            }
                            std::thread::sleep(Duration::from_millis(2));
                        }
                        if turns {
                            turn(to);
                        }
                        project.scratch.write(&format!("memory/{done}"), "");
                    }
                });
                let ran = project.ran();
                is_over.store(true, std::sync::atomic::Ordering::Relaxed);
                (!ran.is_empty()).then(|| project.records("twice")[0]["outputs"].to_string())
            })
        };
        let read =
            |found: Option<String>, what: &str| found.is_some_and(|found| found.contains(&format!("\"{what}\"")));
        let case = format!("{path} by {link}");
        assert!(read(run(true), "12"), "{case}: it did not read both, so this shows nothing");
        assert!(read(run(false), "11"), "{case}: it read something else in between");
        assert_eq!(run(false), None, "{case}: nothing changed");
        turn(elsewhere);
        turn(there);
        assert_eq!(run(false), None, "{case}: it leads there again");
        turn(elsewhere);
        assert!(read(run(false), "22"), "{case}: it leads elsewhere");
    }
}

/// The same for a file, which somebody writes, or puts another one in its place, and undoes that. The unit before this one read the file too,
/// so what it holds is known in this run, and at the end only its time says that it was another one for a while.
#[test]
fn a_file_that_was_another_one_for_a_while_while_the_unit_ran_runs_it() {
    let waits = |word: &str| format!("while ! test -e memory/{word}; do sleep 0.01; done");
    // The others said before that they need the file, and write it anew with the text that was there at first. For the file of the last
    // one the plug-in answers, so the recorder says nothing of it.
    let units =
        [("in", "shell:", ""), ("in", "needs:in:", "; echo 1 > in"), ("gone", "needs:gone:", "; echo 1 > gone")];
    let strangers = [
        ("written", "echo 2 > in", "echo 1 > in"),
        ("with its old time", "touch -r in old; echo 2 > in; touch -r old in", "echo 1 > in; touch -r old in"),
        ("another one in its place", "mv in old; echo 2 > in", "mv old in"),
        ("written, and only the unit writes it back", "echo 2 > in", ":"),
    ];
    let cases = units.iter().flat_map(|unit| strangers.iter().map(move |stranger| (unit, stranger)));
    for ((path, kind, writes), (how, does, undoes)) in cases {
        if writes.is_empty() && *undoes == ":" {
            continue; // nobody writes it back
        }
        let [does, undoes] = [does, undoes].map(|line| line.replace(" in", &format!(" {path}")));
        let (changed, back) = (waits("changed"), waits("back"));
        let line = format!("cat {path}; : > memory/first; {changed}; cat {path}; : > memory/second; {back}{writes}");
        let line: &'static str = format!("twice={kind}{line}").leak();
        let how = format!("{kind}, {how}");
        let mut project =
            Project::new(&["before=shell:cat in", line], &["--watch", "--give", "HAND_OUT", "--accept", "plug-in"]);
        project.hands_out = true;
        ["in", path].iter().for_each(|path| project.scratch.write(path, "1\n"));
        std::thread::sleep(Duration::from_millis(60));
        // Gives what the unit read, where it ran.
        let run = |changes: bool| {
            let _ = fs::remove_dir_all(project.scratch.path("memory"));
            fs::create_dir(project.scratch.path("memory")).unwrap();
            let is_over = std::sync::atomic::AtomicBool::new(false);
            std::thread::scope(|scope| {
                scope.spawn(|| {
                    for (seen, done, line) in [("first", "changed", &does), ("second", "back", &undoes)] {
                        while !project.scratch.path(&format!("memory/{seen}")).exists() {
                            if is_over.load(std::sync::atomic::Ordering::Relaxed) {
                                return;
                            }
                            std::thread::sleep(Duration::from_millis(2));
                        }
                        if changes {
                            let mut sh = Command::new("/bin/sh");
                            assert!(
                                sh.args(["-c", line]).current_dir(project.scratch.path("")).status().unwrap().success()
                            );
                        }
                        project.scratch.write(&format!("memory/{done}"), "");
                    }
                });
                let ran = project.ran();
                is_over.store(true, std::sync::atomic::Ordering::Relaxed);
                let has_run = ran.iter().any(|unit| unit == "twice");
                has_run.then(|| project.records("twice")[0]["outputs"].to_string())
            })
        };
        let read =
            |found: Option<String>, what: &str| found.is_some_and(|found| found.contains(&format!("\"{what}\"")));
        assert!(read(run(true), "1\\n2\\n"), "{how}: it did not read both, so this shows nothing");
        assert!(read(run(false), "1\\n1\\n"), "{how}: it read something else in between");
        // Where only the plug-in answers for the file, nobody saw what the unit read of it.
        assert_eq!(run(false).is_none(), *path == "in", "{how}: nothing changed");
    }
}

/// A unit can give a file that it reads another name, or another time, and what the file holds stays. So the unit comes to rest, and other
/// content still runs it.
#[test]
fn a_unit_that_gives_its_file_another_stamp_itself_comes_to_rest() {
    for own in ["ln in k; rm k", "ln in k; mv k j; rm j", "touch in", "chmod 644 in"] {
        let line: &'static str = format!("own=shell:cat in; {own}; cat in; {own}").leak();
        let project = Project::new(&[line], &["--watch", "--give", "HAND_OUT", "--accept", "plug-in"]);
        for text in ["1", "2"] {
            project.scratch.write("in", text);
            assert_eq!(project.ran(), ["own"], "{own}: the file holds {text}");
            assert_eq!(project.ran(), Vec::<String>::new(), "{own}: nothing else changed");
        }
    }
}

/// A tool can set its link anew in each run, or change its time or its owner. The link leads where it led, so the unit comes to rest, and
/// a link that leads elsewhere still runs it.
#[test]
fn a_unit_that_changes_a_link_on_its_way_itself_comes_to_rest() {
    for own in [
        "rm l; ln -s v1 l",
        "ln -s v1 next; mv -T next l",
        "touch -h l",
        "chown -h $(id -u) l",
        "ln -P l other; rm other",
    ] {
        let line: &'static str = format!("own=shell:cat l/in; {own}; cat l/in; {own}").leak();
        let project = Project::new(&[line], &["--watch", "--give", "HAND_OUT", "--accept", "plug-in"]);
        for (dir, text) in [("v1", "1"), ("v2", "2")] {
            project.scratch.write(&format!("{dir}/in"), text);
        }
        let turn = |to: &str| {
            let _ = fs::remove_file(project.scratch.path("l"));
            std::os::unix::fs::symlink(to, project.scratch.path("l")).unwrap();
        };
        turn("v1");
        assert_eq!(project.ran(), ["own"], "{own}");
        assert_eq!(project.ran(), Vec::<String>::new(), "{own}: nothing else changed");
        turn("v1");
        assert_eq!(project.ran(), Vec::<String>::new(), "{own}: a new link that leads there too");
        turn("v2");
        assert_eq!(project.ran(), ["own"], "{own}: it leads elsewhere");
    }
}

/// A formatter writes its own input anew, mostly with the text that was there. What the unit read is what the file holds, so it comes to
/// rest, whether it said before that it needs the file or not.
#[test]
fn a_unit_that_writes_what_it_read_anew_with_the_same_text_comes_to_rest() {
    let mut wrong = Vec::new();
    for how in ["shell:", "needs:in:"] {
        for line in [
            "cat in; echo 1 > in",
            "cat in; echo 1 > in; cat in",
            "echo 1 > in",
            "cat in; echo 1 > next; mv next in",
            "cat in; touch in",
        ] {
            let unit: &'static str = format!("own={how}{line}").leak();
            let mut project = Project::new(&[unit], &["--watch", "--give", "HAND_OUT", "--accept", "plug-in"]);
            project.hands_out = true;
            project.scratch.write("in", "1\n");
            std::thread::sleep(Duration::from_millis(60));
            let runs: Vec<String> = (0..3).map(|_| project.run()["own"].clone()).collect();
            project.scratch.write("in", "2\n");
            let changed = project.run()["own"].clone();
            println!("{how}{line}: {runs:?}, then {changed}");
            if !runs[0].starts_with("ran") || !runs[1].starts_with("kept") || !runs[2].starts_with("kept") {
                wrong.push(format!("{how}{line}: {runs:?}"));
            }
            if !changed.starts_with("ran") && line != "echo 1 > in" {
                wrong.push(format!("{how}{line}: it holds something else: {changed}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// A unit that said that it needs a file, and left something else in it than what it read, runs again also where somebody puts back
/// what it read: what it wrote is gone then.
#[test]
fn a_unit_that_wrote_something_else_over_what_it_read_runs_again_where_that_is_put_back() {
    for line in ["cat in; echo 2 > in", "cat in; echo 2 > next; mv next in"] {
        let unit: &'static str = format!("own=needs:in:{line}").leak();
        let mut project = Project::new(&[unit], &["--watch", "--give", "HAND_OUT", "--accept", "plug-in"]);
        project.hands_out = true;
        project.scratch.write("in", "1\n");
        std::thread::sleep(Duration::from_millis(60));
        assert!(project.run()["own"].starts_with("ran"), "{line}: it has no record");
        project.scratch.write("in", "1\n");
        std::thread::sleep(Duration::from_millis(60));
        let back = project.run()["own"].clone();
        println!("{line}, and 1 is back: {back}");
        assert!(back.starts_with("ran"), "{line}: {back}");
    }
}
