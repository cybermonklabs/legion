//! A unit can write a file below the root and not name it as an output. A record of the unit then has nothing of that file, so
//! the engine decides a reader of it as if nobody had made it. (1) The writer writes it no more, the file stays, and the reader is
//! kept on it. (2) The writer still writes it, but an older result of it named it: where the newer result is put back, the engine
//! takes the file away as what the older one left, and the reader finds nothing. A build from nothing with the same code is the
//! measure of each. Each case is here as the recorder sees it, and as a plug-in that says what its unit changed (`Own::changed`);
//! and each also where the writer names the file, which is right.
//!
//! Where a file stays that a result of the writer left and that the writer writes no more, nobody can tell whether a build from
//! nothing would have it. Then the reader runs each time, and the run names the file and who left it. That is right too: the user
//! is told what to delete. A file that the writer still writes is its own, and a reader of it rests.
//!
//! The engine keeps nothing of such a file today (see "What a kept result can miss" in the README). So the four cases where the
//! writer does not name the file expect the wrong result that they get now (`should_panic`, with every wrong turn in its text): a
//! repair changes that text, and then the test fails until its expectation is taken out.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Own, Ran};
use std::fs;

/// The script of the writer: it writes `f.txt` and does not name it. Each script also names `g.txt`, with a text of its own, so that a
/// result of another script is put back and not kept.
const WRITES: &str = "echo x > f.txt\necho w > g.txt\necho out:g.txt\n";
/// The same, and it names the file as its output.
const NAMES: &str = "echo x > f.txt\necho out:f.txt\necho n > g.txt\necho out:g.txt\n";
/// Another script that does the same.
const NAMES_TOO: &str = "echo x > f.txt\necho out:f.txt\necho t > g.txt\necho out:g.txt\n";
/// One that writes only `g.txt`.
const NOTHING: &str = "echo z > g.txt\necho out:g.txt\n";

/// How a turn ended for the reader.
#[derive(Debug, PartialEq, Eq)]
enum Outcome {
    /// No unit runs any more, and the reader found this.
    Rests(String),
    /// The reader runs each time, and so may the writer, and each run of either says that it looked where `f.txt` is, which a result
    /// of the writer left.
    RunsEachTime,
}

/// How many runs in a row the reader has to run, each unit that runs for the file that the writer left, to count as one that runs
/// each time.
const EACH_TIME: usize = 3;

/// Under the recorder, with the plug-in that only marks the units: `w` gives `w.sh` to a shell and names each file that the shell
/// prints as `out:<path>`, and `r` writes `f.txt` in capitals to `f.txt.made`, or what kept it from reading the file.
#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
mod watched {
    use super::*;

    const UNITS: [&str; 2] = ["w=script:w.sh", "r=copy:f.txt"];

    fn run(scratch: &Scratch) -> String {
        let mut engine = engine_program();
        engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path("")).arg("--watch");
        engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(UNITS);
        let ran = engine.output().unwrap();
        assert!(ran.status.success(), "{}", String::from_utf8_lossy(&ran.stderr));
        String::from_utf8(ran.stdout).unwrap()
    }

    /// Runs until no unit runs, or the reader runs each time.
    fn outcome(scratch: &Scratch, turn: &str) -> Outcome {
        let mut said: Vec<(bool, String)> = Vec::new();
        for _ in 0..EACH_TIME + 3 {
            let lines = run(scratch);
            let ran: Vec<&str> = lines.lines().filter(|line| line.starts_with("ran ")).collect();
            if ran.is_empty() {
                return Outcome::Rests(scratch.read("f.txt.made"));
            }
            let is_left = |line: &&str| line.contains("where f.txt is, which a result of w left");
            let has_reader = ran.iter().any(|line| line.contains(" r: "));
            said.push((has_reader && ran.iter().all(is_left), ran.join(" | ")));
            if said.len() >= EACH_TIME && said[said.len() - EACH_TIME..].iter().all(|(is_left, _)| *is_left) {
                return Outcome::RunsEachTime;
            }
        }
        let said: Vec<&str> = said.iter().map(|(_, ran)| ran.as_str()).collect();
        panic!("{turn}: it does not come to rest; each run: {}", said.join("\n- "));
    }

    /// After each of these scripts in turn: how the reader ended, and how it ends in a build from nothing with that script.
    pub fn turns(scripts: &[&str]) -> Vec<(Outcome, Outcome)> {
        let used = Scratch::new();
        let turn = |(at, script): (usize, &&str)| {
            used.write("w.sh", script);
            let clean = Scratch::new();
            clean.write("w.sh", script);
            (outcome(&used, &format!("turn {at}")), outcome(&clean, &format!("turn {at} from nothing")))
        };
        scripts.iter().enumerate().map(turn).collect()
    }
}

/// In this process, with a plug-in that says what its units did: `w` writes `f.txt` unless `code` says `nothing`, and names it as its
/// output only for `names`. For `writes` it says that it changed the file (`Own::changed`), as Pivot does; for `silent` it says
/// nothing of it. It writes `code` to `g.txt` and names that as its output each time. `r` writes to `found` what `f.txt` holds, or
/// `nothing`.
mod said {
    use super::*;

    fn run(scratch: &Scratch, name: &str) -> Ran {
        if name == "r" {
            let found = fs::read_to_string(scratch.path("f.txt")).unwrap_or_else(|_| "nothing".to_owned());
            scratch.write("found", &found);
            return with_path(done(name, vec![Asked::Alone(file("f.txt"))]), "found", "found");
        }
        let code = scratch.read("code");
        let mut ran = done(name, vec![Asked::Alone(file("code"))]);
        if code != "nothing" {
            scratch.write("f.txt", "x");
        }
        scratch.write("g.txt", &code);
        ran = with_path(ran, "g.txt", "g.txt");
        match code.as_str() {
            "names" => with_path(ran, "f.txt", "f.txt"),
            "writes" => {
                ran.own = Some(Box::new(Own { changed: vec!["f.txt".to_owned()], ..Own::default() }));
                ran
            }
            _ => ran,
        }
    }

    /// Runs until no unit runs, or the reader runs each time.
    fn outcome(scratch: &Scratch, turn: &str) -> Outcome {
        let mut said: Vec<(bool, String)> = Vec::new();
        for _ in 0..EACH_TIME + 3 {
            let mut plugin =
                Closures::new(vec![unit("w"), unit("r")], |_, asked| yes(asked), |name| run(scratch, name));
            let ends = scratch.drive(&mut plugin);
            let ran: Vec<(&String, String)> = ends
                .iter()
                .filter(|(_, end)| matches!(end, End::Ran(..)))
                .map(|(unit, end)| (unit, format!("{end:?}")))
                .collect();
            if ran.is_empty() {
                return Outcome::Rests(scratch.read("found"));
            }
            let is_left = |(_, end): &(&String, String)| end.contains(r#"LeftBehind { path: "f.txt", unit: "w" }"#);
            let has_reader = ran.iter().any(|(unit, _)| *unit == "r");
            said.push((has_reader && ran.iter().all(is_left), format!("{ran:?}")));
            if said.len() >= EACH_TIME && said[said.len() - EACH_TIME..].iter().all(|(is_left, _)| *is_left) {
                return Outcome::RunsEachTime;
            }
        }
        let said: Vec<&str> = said.iter().map(|(_, ran)| ran.as_str()).collect();
        panic!("{turn}: it does not come to rest; each run: {}", said.join("\n- "));
    }

    /// As [`super::watched::turns`], for these codes of `w`.
    pub fn turns(codes: &[&str]) -> Vec<(Outcome, Outcome)> {
        let used = Scratch::new();
        let turn = |(at, code): (usize, &&str)| {
            used.write("code", code);
            let clean = Scratch::new();
            clean.write("code", code);
            (outcome(&used, &format!("turn {at}")), outcome(&clean, &format!("turn {at} from nothing")))
        };
        codes.iter().enumerate().map(turn).collect()
    }
}

/// In the first turn the reader sees the file, else the scene says nothing; and in each turn it finds what it finds in a build from
/// nothing, or, where `may_run_each_time` says so, it runs each time for a file that a result of the writer left, and the run says
/// so. That is right only for a file that the writer writes no more: one that it still writes is its own. Where it does not hold,
/// the panic lists every wrong turn, so a test that expects that list fails as soon as one turn is otherwise.
fn holds(turns: &[(Outcome, Outcome)], first: &str, may_run_each_time: bool) {
    eprintln!("turns: {turns:?}");
    assert_eq!(
        turns[0].0,
        Outcome::Rests(first.to_owned()),
        "the reader does not see the file at the start: {turns:?}"
    );
    for (at, (_, clean)) in turns.iter().enumerate() {
        assert!(
            matches!(clean, Outcome::Rests(_)),
            "turn {at}: from nothing the reader does not come to rest: {turns:?}"
        );
    }
    let is_right =
        |found: &Outcome, clean: &Outcome| found == clean || may_run_each_time && *found == Outcome::RunsEachTime;
    let wrong: Vec<String> = turns
        .iter()
        .enumerate()
        .filter(|(_, (found, clean))| !is_right(found, clean))
        .map(|(at, (found, clean))| format!("turn {at}: the reader ended {found:?}, and from nothing {clean:?}"))
        .collect();
    assert!(wrong.is_empty(), "wrong: {}. All turns: {turns:?}", wrong.join("; "));
}

#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
#[test]
fn a_file_that_its_unit_named_and_writes_no_more_holds_up_no_reader() {
    holds(&watched::turns(&[NAMES, NOTHING]), "X\n", true);
}

/// Wrong today: the reader is kept on the file that the writer wrote before, where a build from nothing has no such file.
#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
#[test]
#[should_panic(
    expected = r#"wrong: turn 1: the reader ended Rests("X\n"), and from nothing Rests("ENTITY NOT FOUND"). All turns"#
)]
fn a_file_that_its_unit_wrote_unnamed_and_writes_no_more_holds_up_no_reader() {
    holds(&watched::turns(&[WRITES, NOTHING]), "X\n", true);
}

#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
#[test]
fn a_file_that_two_results_of_its_unit_name_stays_for_its_reader() {
    holds(&watched::turns(&[NAMES, NAMES_TOO, NAMES, NAMES_TOO]), "X\n", false);
}

/// Wrong today: the file is the writer's own, as it writes it each time, and still the reader and the writer run in each run
/// because an older result of the writer named the file.
#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
#[test]
#[should_panic(
    expected = r#"wrong: turn 1: the reader ended RunsEachTime, and from nothing Rests("X\n"); turn 3: the reader ended RunsEachTime, and from nothing Rests("X\n"). All turns"#
)]
fn a_file_that_its_unit_writes_unnamed_stays_where_an_older_result_named_it() {
    holds(&watched::turns(&[NAMES, WRITES, NAMES, WRITES]), "X\n", false);
}

#[test]
fn a_file_that_its_unit_named_and_makes_no_more_holds_up_no_reader_of_a_plug_in() {
    holds(&said::turns(&["names", "nothing"]), "x", true);
}

/// Wrong today: the plug-in says that the unit changed the file, and still the reader is kept on it after the unit makes it no
/// more, where a build from nothing has no such file.
#[test]
#[should_panic(
    expected = r#"wrong: turn 1: the reader ended Rests("x"), and from nothing Rests("nothing"). All turns"#
)]
fn a_file_that_its_unit_said_it_changed_and_makes_no_more_holds_up_no_reader() {
    holds(&said::turns(&["writes", "nothing"]), "x", true);
}

/// Wrong today: the plug-in says each time that the unit changed the file, and still the reader runs each time in turn 1, and in
/// turn 3 the engine takes the file away as what the older result left, so the reader finds nothing.
#[test]
#[should_panic(
    expected = r#"wrong: turn 1: the reader ended RunsEachTime, and from nothing Rests("x"); turn 3: the reader ended Rests("nothing"), and from nothing Rests("x"). All turns"#
)]
fn a_file_that_its_unit_says_it_changes_stays_where_an_older_result_named_it() {
    holds(&said::turns(&["names", "writes", "names", "writes"]), "x", false);
}

/// The limit: where nobody says that the unit wrote the file, the engine takes it away as what the older result left when the newer
/// result is put back, and the reader finds nothing. Neither the recorder nor `Own::changed` is there to tell it.
#[test]
fn a_file_that_its_unit_writes_and_tells_nobody_of_goes_where_an_older_result_named_it() {
    let turns = said::turns(&["names", "silent", "names", "silent"]);
    eprintln!("turns: {turns:?}");
    assert_eq!(turns[3], (Outcome::Rests("nothing".to_owned()), Outcome::Rests("x".to_owned())), "{turns:?}");
}
