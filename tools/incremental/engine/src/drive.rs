//! The engine drives: it asks for the units, decides about each after what it needs, and runs those that it must.

use crate::engine::{Engine, Foresight, Heard};
use crate::foreseen::StartPut;
use crate::message::{Claim, Ended, Kept, Observer, Question, Unit, Unplaced, Use, Verdict, Why};
use crate::plan::{Listed, Plan};
use crate::plugin::WithoutRun;
use crate::reason::NotUsed;
use crate::store::Record;
use crate::{Early, Error, Result};
use std::cmp::Reverse;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::path::PathBuf;
use std::rc::Rc;
use std::time::{Duration, Instant, SystemTime};

/// How a unit ended.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum End {
    /// An earlier result was given out, and its outputs were in their place. This one vouches for its record.
    Kept(Observer),
    /// An earlier result was given out, and an output was put back.
    Restored(Observer),
    /// It ran and has a result. The text is how its language says that.
    Ran(Why, Option<String>),
    /// It ran and has no result.
    Failed(Why, String),
    /// It could not run.
    CannotRun(String),
    /// An earlier result held, and an output of it could not be put in its place: it has no result, and it did not run. This
    /// says which output, where, and why.
    Unplaced(Unplaced),
}

impl End {
    /// Whether the unit has a result.
    pub fn is_good(&self) -> bool {
        matches!(self, Self::Kept(_) | Self::Restored(_) | Self::Ran(..))
    }

    /// Whether the unit ran or an output of it was put back.
    fn did_something(&self) -> bool {
        !matches!(self, Self::Kept(_) | Self::CannotRun(_) | Self::Unplaced(_))
    }
}

/// Settles these units and all that they need, or all units where `wanted` is empty. Up to `jobs` requests to run units
/// are open at the same time.
pub fn drive(engine: &mut Engine, wanted: &[String], jobs: usize) -> Result<BTreeMap<String, End>> {
    // This starts every unit itself, so the engine knows when one may write.
    engine.share_looks();
    engine.note_loaded()?;
    let ends = settle(engine, wanted, jobs)?;
    match wanted.iter().find(|unit| !ends.contains_key(*unit)) {
        None => Ok(ends),
        Some(unit) => Err(Error::new(format!("there is no unit {unit}"))),
    }
}

/// The same, for as many of the wanted units as there are. One that another unit makes can be gone after that ran. One that
/// the plug-in lists no more in a later round or pass, since another run made it anew, keeps the end that it had
/// ([`Plugin::leaves`]).
///
/// The units are decided again, all of them, where something was withdrawn while they were settled, or where the load of
/// the project does not hold once they are ([`Engine::confirm_load`]): a keep that rests on the load stands only then. So
/// they are where a unit made something anew that the load had read, and where the project can't be loaded again the run
/// ends with an error ([`Engine::made_anew`]). And so they are once at most where an output that was put back changed the
/// answer of a look that served on ([`Engine::confirm_looks`]), and once where a unit of the pass may have got "nothing" for a
/// path that goes up out of a directory that the pass made later ([`Engine::went_up_early`]); where that comes again, the run
/// ends as one that read too early, and the host runs again. A unit that ran or was restored in an earlier pass and is kept in
/// a later one is told as in the earlier one. For a host that looks back ([`Engine::look_back`]) all is decided once more, once,
/// where somebody wrote unsaid.
///
/// Whatever has units decided again, one that ran in this run starts again in it only where an output of another unit that it
/// read is another one now, or where another unit wrote over an output of it while it ran, and once at most. All else that is
/// wrong with its record is for the next run, and this one says so ([`Engine::later`]).
///
/// A unit that ran only because somebody asked for it, and failed, takes its earlier results with it ([`Engine::take_back`]).
///
/// Where a unit wrote over an output of one that had its end before the writer started, and has no output there itself, that
/// one is put back in this pass ([`Drive::wrote_over`]). The writer starts again only as often as any unit may, so this comes
/// as often at most. Where the writer started before the end of one that ran, what the engine read of that output at that end
/// can be what the writer wrote, whichever ended first: that record is not used, and the unit starts again in this pass once
/// the writer has ended, where it may ([`Drive::written_over`]).
fn settle(engine: &mut Engine, wanted: &[String], jobs: usize) -> Result<BTreeMap<String, End>> {
    engine.begin_run();
    let ends = pass(engine, wanted, jobs).and_then(|ends| {
        engine.note_struck()?;
        let failed = ends.iter().filter(|(_, end)| {
            // This is the reason only where a record held as the unit was decided.
            matches!(end, End::Failed(Why::Excluded(why), _) if why.kind == NotUsed::Asked)
        });
        engine.take_back(&failed.map(|(unit, _)| unit.as_str()).collect())?;
        Ok(ends)
    });
    // Also where the run ends with an error: what ended before that has its result.
    let is_said = engine.end_run();
    ends.and_then(|ends| is_said.map(|()| ends))
}

/// Passes over the units until one stands ([`settle`]).
fn pass(engine: &mut Engine, wanted: &[String], jobs: usize) -> Result<BTreeMap<String, End>> {
    let (mut before, mut went_up, mut looked_again) = (BTreeMap::new(), false, false);
    // How each unit failed last that did so in this run.
    let mut failed: BTreeMap<String, End> = BTreeMap::new();
    let mut settled: BTreeMap<String, End> = BTreeMap::new();
    let mut ends = loop {
        engine.alone.does("decides all units once more");
        engine.begin_pass();
        let number = engine.store().withdrawn()?.number;
        let mut ends = Drive::new(engine, wanted, jobs, &mut failed).settle().inspect_err(|_| {
            // What ended has a result, whatever went wrong after it.
            let _ = engine.rescue();
        })?;
        for (unit, end) in &mut ends {
            if let Some(did) = before.remove(unit)
                && matches!(end, End::Kept(_))
            {
                *end = did;
            }
        }
        engine.alone.does("writes to its store");
        let is_confirmed = engine.confirm_looks();
        // What the pass did is written before the load is confirmed, which can take long.
        engine.close()?;
        engine.ask_who_is_gone()?;
        engine.note_left();
        engine.got_inputs()?;
        engine.alone.does("looks whether something changed during the run that it rests on");
        let is_old = engine.takes_old();
        let is_disturbed = engine.starts_disturbed()?;
        if !is_old
            && !is_disturbed
            && engine.confirm_load()?
            && is_confirmed
            && engine.store().withdrawn()?.number == number
        {
            match engine.made_anew() {
                None => {
                    let wrote =
                        ends.values().any(|end| matches!(end, End::Ran(..) | End::Restored(_) | End::Failed(..)));
                    let units = ends.iter().filter(|(_, end)| end.is_good()).map(|(unit, _)| unit.as_str());
                    let went = engine.went_up_early(wrote, units);
                    match went {
                        None if !wrote => break ends,
                        None if looked_again => {
                            engine.tell_left();
                            break ends;
                        }
                        None => match engine.saw_another() {
                            None => break ends,
                            // Once at most: a file that somebody writes all the time would end no run.
                            Some(path) => {
                                looked_again = true;
                                let path = path.display();
                                crate::aside::tell(&format!("{path} changed during the run: all is decided once more"));
                                crate::profile::event_at("all is decided once more");
                            }
                        },
                        Some((unit, read)) if went_up => {
                            let restored = ends.into_iter().filter(|(_, end)| matches!(end, End::Restored(_)));
                            let restored = restored.map(|(unit, _)| unit).collect();
                            return Err(Error::read_too_early(Early { unit: Some(unit), read, restored }));
                        }
                        Some(_) => went_up = true,
                    }
                }
                Some(why) if !engine.loads_again(&why.to_string())? => {
                    let restored = ends.into_iter().filter(|(_, end)| matches!(end, End::Restored(_)));
                    return Err(Error::read_too_early(Early {
                        restored: restored.map(|(unit, _)| unit).collect(),
                        ..why
                    }));
                }
                Some(_) => {}
            }
        }
        settled.extend(ends.clone());
        // A pass that ends early has no end for the units that it did not come to: what an earlier one did with them stays.
        before.extend(ends.into_iter().filter(|(_, end)| matches!(end, End::Ran(..) | End::Restored(_))));
    };
    for unit in wanted {
        if !ends.contains_key(unit)
            && let Some(end) = settled.remove(unit)
            && engine.leaves(unit)?
        {
            ends.insert(unit.clone(), end);
        }
    }
    Ok(ends)
}

/// What is so of a unit now, before anything runs.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Now {
    /// Its result is still good and in its place. This one vouches for its record.
    Holds(Observer),
    /// Its result is still good, and these outputs of it would be put back from the store. Then those of them that are not
    /// here: another place holds an object of each, which the host said it can bring, and the run puts it back only once
    /// the host brought it ([`Store::promise`](crate::store::Store::promise)). The store has all of the others.
    Restores(Observer, Vec<String>, Vec<String>),
    /// It would run.
    Runs(Why),
    /// Nobody can say before this unit, which it needs, is settled.
    Waits(String),
    /// Its record holds only on answers that rest on the load of the project, which only a run starts and compares
    /// ([`Engine::rests_on_the_load`]). A unit behind it waits.
    Unknown,
    /// Its result is still good, and an output of it can not be put in its place: the run fails the unit, as with
    /// [`End::Unplaced`].
    Unplaced(Unplaced),
}

/// What is so of these units now, or of all where `wanted` is empty. Nothing is run and nothing is put back, so a unit
/// behind one that has to run only waits: whether that one's outputs come out equal is not known. A unit behind one whose
/// outputs are put back is decided by what the run puts there, which the store has. Nor is a unit known whose record rests
/// on the load of the project, as no load starts.
pub fn status(engine: &mut Engine, wanted: &[String]) -> Result<BTreeMap<String, Now>> {
    status_from(engine, wanted, Vec::new(), Vec::new())
}

/// [`status`], after what the start of the run writes before any unit (`start`) and the directories whose owner write bit it
/// sets (`writable`, [`Engine::foresee_start`]): each unit is decided from what lies there then.
pub fn status_from(
    engine: &mut Engine,
    wanted: &[String],
    start: Vec<(PathBuf, StartPut)>,
    writable: Vec<PathBuf>,
) -> Result<BTreeMap<String, Now>> {
    // Nothing runs here, so a look serves each decision until it returns.
    engine.with_shared_looks(|engine| {
        loop {
            let now = engine.foresee_start(start.clone(), writable.clone()).and_then(|()| statuses(engine, wanted));
            let now = now.and_then(|now| engine.ask_who_is_gone().map(|()| now));
            engine.note_left();
            let now = now.and_then(|now| engine.got_inputs().map(|()| now));
            engine.forget_foreseen();
            if now.is_err() || !engine.takes_old() {
                return now;
            }
        }
    })
}

fn statuses(engine: &mut Engine, wanted: &[String]) -> Result<BTreeMap<String, Now>> {
    let mut now: BTreeMap<String, Now> = BTreeMap::new();
    let mut plan = Plan::for_status();
    list(engine, &mut plan, None, wanted)?;
    loop {
        // Nothing runs in a status: where units only wait for each other to read, it takes them as the run does once nothing
        // runs ([`Plan::take`]), also beside a unit that would run or rests on the load, so long as none of them reads from
        // such a unit.
        let ready = plan.take(true, usize::MAX);
        if ready.is_empty() {
            now.extend(plan.waiting().map(|(unit, need)| (unit.to_owned(), Now::Waits(need.to_owned()))));
            unordered(engine, &plan, &mut now);
            return Ok(now);
        }
        let verdicts = engine.hold(&ready)?;
        // What the run holds for each of them: one that runs has nothing that comes back.
        let of = |is: &Verdict| if matches!(is, Verdict::Restore { .. }) { Use::PutBack } else { Use::Keep };
        let units: Vec<(&str, Use)> =
            ready.iter().zip(&verdicts).map(|(unit, is)| (unit.unit.as_str(), of(is))).collect();
        let number = engine.store().withdrawn()?.number;
        let left = engine.what_is_left(&units, number, |unit| plan.needs(unit), true)?;
        for (unit, verdict) in in_order(engine, &mut plan, ready.into_iter().zip(verdicts).collect())? {
            let mut settles = false;
            // It rests on what an output that is put back holds, and nothing can say that before it is back.
            let untold = engine.untold(&unit.unit);
            let is = match verdict {
                _ if untold.is_some() => Now::Waits(untold.unwrap_or_default()),
                Verdict::Keep { .. } | Verdict::Restore { .. } if engine.rests_on_the_load(&unit.unit) => Now::Unknown,
                Verdict::Keep { observed_by, .. } => {
                    settles = true;
                    Now::Holds(observed_by)
                }
                Verdict::Restore { observed_by, outputs } => match engine.foresee(&unit.unit, &outputs, &left)? {
                    Foresight::Runs(why) => Now::Runs(why),
                    Foresight::Unplaced(unplaced) => Now::Unplaced(unplaced),
                    // A unit that makes others lists them from the disk, where its outputs are not back yet: those wait.
                    Foresight::Restores(names, is_told, elsewhere) => {
                        settles = is_told && !unit.makes;
                        Now::Restores(observed_by, names, elsewhere)
                    }
                    // The plug-in leaves each output that is not in its place as it is: the run keeps the unit.
                    Foresight::Keeps => {
                        settles = true;
                        Now::Holds(observed_by)
                    }
                },
                Verdict::Run(why) => Now::Runs(why),
            };
            if settles {
                engine.settle(&unit.unit);
                if unit.makes {
                    list(engine, &mut plan, Some(&unit.unit), wanted)?;
                }
                plan.settle(&unit.unit, true)?;
            }
            now.insert(unit.unit.clone(), is);
        }
        engine.tell_what_stays(&left);
    }
}

/// Of the units that hold, or that the run puts back, each that reads where a unit writes that can run in this run waits
/// for it, and in turn each that reads where that one writes. Nothing orders the two ([`Engine::reads_from`]): the run
/// decides the one before the other writes there, or after. A unit writes at the places of its results, and at those that
/// the plug-in says ([`Unit::writes`]); where it has no result and says none, nobody waits for it. Where every unit
/// holds, nothing writes, and nothing is compared.
fn unordered(engine: &Engine, plan: &Plan, now: &mut BTreeMap<String, Now>) {
    let is_settled = |is: &Now| matches!(is, Now::Holds(_) | Now::Restores(..) | Now::Unplaced(_));
    let places = |unit: &str| engine.places_of(unit, plan.unit(unit).map_or(&[][..], |unit| &unit.writes));
    let mut writes = engine.writes();
    for (unit, _) in now.iter().filter(|(_, is)| !is_settled(is)) {
        for place in places(unit) {
            writes.add(&place, unit);
        }
    }
    if !engine.may_read_at(&writes) {
        return;
    }
    while !writes.is_empty() {
        let held = now.iter().filter(|(_, is)| matches!(is, Now::Holds(_) | Now::Restores(..)));
        let found: Vec<(String, String)> =
            held.filter_map(|(unit, _)| Some((unit.clone(), engine.reads_from(unit, &writes)?))).collect();
        if found.is_empty() {
            return;
        }
        for (unit, by) in found {
            for place in places(&unit) {
                writes.add(&place, &unit);
            }
            now.insert(unit, Now::Waits(by));
        }
    }
}

/// A unit that holds, and that gave something else when it ran again.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Rerun {
    /// Its name.
    pub unit: String,
    /// The outputs that its record has.
    pub kept: BTreeMap<String, Kept>,
    /// The outputs of the new run.
    pub now: BTreeMap<String, Kept>,
    /// Why the new run failed, where it did.
    pub failed: Option<String>,
    /// What the new run asked and the record does not have. One of these may be what the record misses.
    pub new: Vec<Question>,
}

/// Runs up to `count` of these units again that hold now, and gives how many ran and which gave something else. Such a
/// unit gives another result for the same answers, or its record misses something. That record is withdrawn, with each that
/// says the same. Where the unit failed, [`settle`] did that, unless something that the record has changed meanwhile.
pub fn rerun(engine: &mut Engine, wanted: &[String], count: usize, jobs: usize) -> Result<(usize, Vec<Rerun>)> {
    // This starts every unit itself, so the engine knows when one may write.
    engine.share_looks();
    let holds = status(engine, wanted)?.into_iter().filter(|(_, now)| matches!(now, Now::Holds(_)));
    let holds: Vec<String> = holds.map(|(unit, _)| unit).collect();
    let step = holds.len().div_ceil(count.max(1)).max(1);
    let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    let first = since.subsec_nanos() as usize % step;
    let sample: Vec<String> = holds.into_iter().skip(first).step_by(step).take(count).collect();
    let before: Vec<Rc<Record>> = sample.iter().filter_map(|unit| engine.used(unit)).collect();
    engine.force(sample.iter().cloned());
    let ends = if sample.is_empty() { Ok(BTreeMap::new()) } else { settle(engine, &sample, jobs) };
    engine.force([]);
    let mut ends = ends?;
    let (mut count, mut differ) = (0, Vec::new());
    for (unit, record) in sample.iter().zip(before) {
        let failed = match ends.remove(unit) {
            Some(end) if end.is_good() => None,
            Some(End::Failed(_, why)) => Some(why),
            // It did not run, because of another one.
            _ => continue,
        };
        count += 1;
        let now = engine.outputs(unit).filter(|_| failed.is_none()).cloned().unwrap_or_default();
        if failed.is_some() || now != record.outputs {
            let new = engine.store().records(unit).first().map(|new| engine.store().new_questions(&record, new));
            if failed.is_none() {
                engine.withdraw(&record, "a check ran the unit again, and it gave something else")?;
            }
            let (unit, kept, new) = (unit.clone(), record.outputs.clone(), new.unwrap_or_default());
            differ.push(Rerun { unit, kept, now, failed, new });
        }
    }
    Ok((count, differ))
}

/// Asks for the units of the project, or for those that a unit made. A wanted unit that is not among those of the project can
/// be one that another unit makes, and nobody knows which, so each unit that makes others is wanted then.
fn list(engine: &mut Engine, plan: &mut Plan, maker: Option<&str>, wanted: &[String]) -> Result<Rc<[Unit]>> {
    let units = engine.units(maker)?;
    let mut are_wanted: BTreeSet<&str> = wanted.iter().map(String::as_str).collect();
    if maker.is_none() && !wanted.is_empty() {
        let of_project: HashSet<&str> = units.iter().map(|unit| unit.unit.as_str()).collect();
        if wanted.iter().any(|one| !of_project.contains(one.as_str())) {
            are_wanted.extend(units.iter().filter(|unit| unit.makes).map(|unit| unit.unit.as_str()));
        }
    }
    let is_wanted = |unit: &str| maker.is_none() && (wanted.is_empty() || are_wanted.contains(unit));
    // To follow what each unit needs costs more than to see that each has a record of this version.
    if engine.store().has_waiting() && units.iter().any(|unit| engine.store().records(&unit.unit).is_empty()) {
        engine.meet(needed(&units, |unit| maker.is_some() || is_wanted(unit)));
    }
    let reads = engine.reads(&units, plan.all().chain(units.iter().map(|unit| unit.unit.as_str())))?;
    plan.add(maker, &units, &reads, is_wanted)?;
    Ok(units)
}

/// Those of these units, which were decided just now, that were decided after all that they read. One that turned out by its
/// decision to read what a unit without an end can still write goes back into the plan, and is decided again after that one.
fn in_order(
    engine: &mut Engine,
    plan: &mut Plan,
    mut decided: Vec<(Listed, Verdict)>,
) -> Result<Vec<(Listed, Verdict)>> {
    for (unit, reads) in engine.reads_learned(&decided) {
        if plan.wait_too(&unit, &reads)? {
            decided.retain(|(one, _)| one.unit != unit);
        }
    }
    Ok(decided)
}

/// Those of these units that are wanted, with all that they need.
fn needed(units: &[Unit], is_wanted: impl Fn(&str) -> bool) -> impl Iterator<Item = &str> {
    let by_name: HashMap<&str, &Unit> = units.iter().map(|unit| (unit.unit.as_str(), unit)).collect();
    let mut next: Vec<&Unit> = units.iter().filter(|unit| is_wanted(&unit.unit)).collect();
    let mut needed: BTreeSet<&str> = BTreeSet::new();
    while let Some(unit) = next.pop() {
        if needed.insert(&unit.unit) {
            next.extend(unit.needs.iter().filter_map(|need| by_name.get(need.as_str())));
        }
    }
    needed.into_iter()
}

/// A request to run units.
struct Open {
    units: Vec<(Listed, Why)>,
    until: Option<Instant>,
    ended: bool,
    /// When it started.
    since: Instant,
}

/// A unit that waits for one that runs only because its record read where that one writes ([`Drive::let_go`]).
struct Hold {
    /// Since when nothing else in the run could start or end.
    since: Instant,
    /// Whether the run said why it waits.
    is_said: bool,
}

/// Units that run at the same time.
#[derive(Clone, Copy, Default)]
struct Beside {
    is_any: bool,
    /// Whether one of these raced.
    has_raced: bool,
}

impl Beside {
    fn add(&mut self, engine: &Engine, unit: &str) {
        self.is_any = true;
        self.has_raced |= engine.has_raced(unit);
    }

    /// Whether this unit can run beside them. One that raced runs alone, and not only apart from those with which it raced: it
    /// can race with any other one too, and with many units that would take a run for each two of them.
    fn can_have(self, engine: &Engine, unit: &str) -> bool {
        !self.is_any || !self.has_raced && !engine.has_raced(unit)
    }
}

/// The units that have to run, in the order in which they get a place: first the one with the longest chain of units that wait
/// for it ([`Plan::chain`]), and of those with chains of one length the one that came first, so a run is the same each time.
/// The build can't end before the last unit of the longest chain, so that chain does not wait behind units for which nothing
/// waits. Units whose claims the plug-in holds go before all others ([`Drive::start_next`]). Which units go together is for
/// [`Drive::group`].
#[derive(Default)]
struct Queue {
    units: BTreeMap<Place, (Listed, Why)>,
    /// How many units came.
    came: u64,
    /// How often the plan had worked out chains when the queue was ordered last ([`Plan::chains_changed`]).
    chains_changed: usize,
}

/// The place of a unit in the [`Queue`]: whether it goes after those whose claims the plug-in holds, its chain, the longest
/// first, and when it came.
type Place = (bool, Reverse<usize>, u64);

impl Queue {
    fn push(&mut self, plan: &Plan, unit: Listed, why: Why) {
        self.put(true, plan, unit, why);
    }

    /// Puts this unit before all that came by [`Queue::push`].
    fn push_first(&mut self, plan: &Plan, unit: Listed, why: Why) {
        self.put(false, plan, unit, why);
    }

    fn put(&mut self, is_after: bool, plan: &Plan, unit: Listed, why: Why) {
        self.units.insert((is_after, Reverse(plan.chain(&unit.unit)), self.came), (unit, why));
        self.came += 1;
    }

    fn is_empty(&self) -> bool {
        self.units.is_empty()
    }

    /// Takes the units at these places out, in the order of the queue.
    fn take(&mut self, places: &BTreeSet<Place>) -> Vec<(Listed, Why)> {
        places.iter().filter_map(|place| self.units.remove(place)).collect()
    }

    /// Moves each unit whose chain is another one now to its new place, as it came, where the plan worked out chains since the
    /// last time: a unit that makes others can list units that wait for one that is here, and a unit can turn out to read from
    /// one that is here, or wait no more for it.
    fn rechain(&mut self, plan: &Plan) {
        if std::mem::replace(&mut self.chains_changed, plan.chains_changed()) == plan.chains_changed() {
            return;
        }
        let moved = self.units.iter().filter(|((_, Reverse(chain), _), (unit, _))| *chain != plan.chain(&unit.unit));
        let moved: Vec<Place> = moved.map(|(place, _)| *place).collect();
        for place in moved {
            if let Some((unit, why)) = self.units.remove(&place) {
                self.units.insert((place.0, Reverse(plan.chain(&unit.unit)), place.2), (unit, why));
            }
        }
    }
}

/// A unit that has an end.
struct Settled {
    end: End,
    /// How many units had an end when this one was decided. Only those can count as settled before it.
    decided: usize,
    /// How many had one when this one got it, itself included.
    settled: usize,
    /// How many had one when the last of this one and of those that it made got it.
    with_made: usize,
    /// How many had one when this one last ran or was put back in this pass, itself included. `None` where it did neither.
    did: Option<usize>,
}

/// For what the plug-in holds the claims of units that are decided once more.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Held {
    For(Use),
    /// They came back as they were about to run ([`Ended::Again`]). To put back asks for more than that.
    ToRun,
}

impl Held {
    /// Whether what this verdict asks for is claimed already.
    fn covers(self, verdict: &Verdict) -> bool {
        match (self, verdict) {
            (Self::For(Use::PutBack), _) | (_, Verdict::Keep { .. }) => true,
            (Self::For(Use::Keep), _) => false,
            (Self::ToRun, verdict) => matches!(verdict, Verdict::Run(_)),
        }
    }
}

struct Drive<'a, 'b> {
    engine: &'a mut Engine<'b>,
    wanted: &'a [String],
    /// How each unit failed whose last start in this run did so, in this pass or an earlier one.
    failed: &'a mut BTreeMap<String, End>,
    jobs: usize,
    plan: Plan,
    /// The units of the project, as `plan` got them.
    listed: Option<Rc<[Unit]>>,
    /// The units that have a result and make others, for which nobody asked yet.
    makers: Vec<String>,
    settled: HashMap<String, Settled>,
    /// How many units had an end when each of those that wait or run was decided.
    decided: HashMap<String, usize>,
    count: usize,
    queue: Queue,
    /// The units of a request that took too long, and that nobody knows to be the one that did.
    alone: BTreeSet<String>,
    /// The units that made their outputs a second time.
    twice: BTreeSet<String>,
    /// The units that a round of [`Drive::list_again`] held back because another one wrote where they read after they were
    /// decided. Each is held back so once in a pass.
    held_late: BTreeSet<String>,
    /// The answer of the plug-in for which such a round held back each of these units last. Where it is the same one again, the
    /// unit was decided with it, and what it does with it is for the next run.
    held_for: BTreeMap<String, Why>,
    /// The units of which another one wrote over an output after they had their end in this pass, where it has no output there
    /// itself ([`Engine::take_wrote_over`]) and started only after that end: each with the last such writer, where it wrote,
    /// and the count of ends with the writer's own. The next round of [`Drive::list_again`] puts each of them back, so that
    /// their outputs are their own.
    wrote_over: BTreeMap<String, (String, String, usize)>,
    /// The units that ran, of which another one wrote over an output while they ran: it started before their end and ended
    /// after their start ([`Engine::written_over`]). Each with the writer and where it wrote. What the engine read of that
    /// output at their end can be the writer's, so the next round of [`Drive::list_again`] starts each of them again.
    written_over: BTreeMap<String, (String, String)>,
    /// How many units had an end when each unit started last in this pass.
    started: HashMap<String, usize>,
    /// The units that have a record and that no list of the last round of [`Drive::list_again`] names.
    gone: BTreeSet<String>,
    /// The newest list of the project and of each unit that makes others.
    lists: BTreeMap<Option<String>, Rc<[Unit]>>,
    /// The units that a list named since that round, or in this pass before it: where one of them is in no list now, its
    /// maker took it away, maybe after a unit had read what it made.
    named: BTreeSet<String>,
    open: HashMap<u64, Open>,
    /// How many units it decides at most the next time ([`FIRST_PORTION`]).
    portion: usize,
    /// Whether a unit made something anew that the load of the project had read, or another run something on which this pass
    /// rests. What this pass decides after that can rest on the old one, so it starts nothing more.
    is_late: bool,
    /// The units that another run keeps from being given out, each with what for.
    busy: Vec<(Listed, Use)>,
    /// When to ask for them again.
    ask_at: Instant,
    /// Whether another run in this project was at work since this one began, as the plug-in said.
    is_beside: bool,
    /// The units that did not run because they have to be decided again. The plug-in holds their claims.
    again: BTreeSet<String>,
    /// Those of them whose request ended. They are decided together, once all is heard that the plug-in said by then: before
    /// that everything is looked at anew, which takes as long for one as for many.
    ended_again: Vec<Listed>,
    /// Whether the profile was told how many units were decided before the first unit started.
    told_first: bool,
    /// How many requests started and how many units were put back in this pass: what can make a round other than the one
    /// before it ([`Standstill`]).
    did: usize,
    standstill: Standstill,
    /// The orders by [`Unit::after`] that were dropped and said, so each is said once.
    dropped: BTreeSet<(String, String)>,
    /// Each unit that waits for one that runs only because its record read where that one writes, while nothing else can
    /// start or end, with that one ([`Drive::let_go`]).
    holds: BTreeMap<(String, String), Hold>,
    /// When [`Drive::let_go`] has something to do next, where it waits for that.
    hold_at: Option<Instant>,
}

/// How long to wait before a claim is asked for again that another run held.
const ASKS_AGAIN: Duration = Duration::from_millis(500);

/// How many units it decides at a time while others run. An end is heard between two portions, so what waits for that end
/// waits no longer than one takes.
const PORTION: usize = 256;

/// How many units it decides first where something changed, so where one of them probably starts: that one waits for no more
/// than these. Each portion after it is [`PORTION_GROWS`] times as large, so where none of the first ones starts after all,
/// the others are decided in a few portions and not in hundreds.
const FIRST_PORTION: usize = 2;

/// How many times as large as the one before it each portion is.
const PORTION_GROWS: usize = 64;

/// What the last round of [`Drive::list_again`] held back. A round that holds back the same units, for the same reasons, as
/// the round before it, where nothing started and nothing was put back in between, sees the project as that one saw it: so
/// would every round after it, and the run would never end.
#[derive(Default)]
struct Standstill {
    /// How many requests started and units were put back before that round, and each unit that it held back with what it
    /// waits for.
    last: Option<(usize, BTreeMap<String, String>)>,
}

impl Standstill {
    /// Takes a round. `did` counts the requests that started and the units that were put back in the pass so far. Gives the
    /// words of the error where this round is the one before it again.
    fn round(&mut self, did: usize, held: BTreeMap<String, String>) -> Option<String> {
        if !held.is_empty() && self.last.as_ref().is_some_and(|(before, last)| *before == did && *last == held) {
            let waits: Vec<String> = held.iter().map(|(unit, what)| format!("{unit} waits for {what}")).collect();
            return Some(format!(
                "the run can not go on: two rounds in a row started nothing, put nothing back, and held back the same units: \
                 {}. The next run decides them anew",
                waits.join("; ")
            ));
        }
        self.last = Some((did, held));
        None
    }
}

impl<'a, 'b> Drive<'a, 'b> {
    fn new(
        engine: &'a mut Engine<'b>,
        wanted: &'a [String],
        jobs: usize,
        failed: &'a mut BTreeMap<String, End>,
    ) -> Self {
        Self {
            engine,
            wanted,
            failed,
            jobs: jobs.max(1),
            plan: Plan::default(),
            listed: None,
            makers: Vec::new(),
            settled: HashMap::new(),
            decided: HashMap::new(),
            count: 0,
            queue: Queue::default(),
            alone: BTreeSet::new(),
            twice: BTreeSet::new(),
            held_late: BTreeSet::new(),
            held_for: BTreeMap::new(),
            wrote_over: BTreeMap::new(),
            written_over: BTreeMap::new(),
            started: HashMap::new(),
            gone: BTreeSet::new(),
            lists: BTreeMap::new(),
            named: BTreeSet::new(),
            open: HashMap::new(),
            portion: usize::MAX,
            is_late: false,
            busy: Vec::new(),
            ask_at: Instant::now(),
            is_beside: false,
            again: BTreeSet::new(),
            ended_again: Vec::new(),
            told_first: false,
            did: 0,
            standstill: Standstill::default(),
            dropped: BTreeSet::new(),
            holds: BTreeMap::new(),
            hold_at: None,
        }
    }

    fn settle(mut self) -> Result<BTreeMap<String, End>> {
        self.list(None)?;
        // A circle is refused before anything is given out: the work of a build that cannot end is work for nothing. Two
        // units that make one path are not refused here. The one that is settled first keeps or runs, and the other is
        // refused with the words of `Engine::other_maker`.
        if let Some((unit, need)) = self.plan.circle() {
            return Err(Error::new(format!("some units need each other: {unit} waits for {need}")));
        }
        // Only the order of the decisions: what probably runs, and all that it waits for, comes before the rest. It is
        // asked for here, where every unit of the project is in the plan and nothing has run.
        let changed = self.engine.what_changed(self.plan.needed())?;
        self.plan.expect(&changed);
        if !changed.is_empty() {
            self.portion = FIRST_PORTION;
        }
        loop {
            if self.waits_for_others() && self.ask_at <= Instant::now() && self.engine.can_ask() {
                self.claim_busy()?;
            }
            // Only until a unit can start. The others are decided while that one runs, a portion at a time.
            let mut is_left = !self.is_late && self.engine.can_ask();
            while is_left && self.queue.is_empty() && self.open.is_empty() {
                is_left = self.decide()?;
            }
            if is_left && !self.open.is_empty() {
                is_left = self.decide()?;
            }
            if !self.is_late && self.start()? {
                // What waited for it can be decided.
                continue;
            }
            if !is_left && self.let_go()? {
                continue;
            }
            if !self.open.is_empty() || self.waits_for_others() {
                self.wait(is_left && self.engine.can_ask())?;
                if self.open.is_empty() && !self.waits_for_others() {
                    self.engine.alone.begin(self.settled.len(), "decides about the units that are left");
                }
                continue;
            }
            if self.is_late {
                // Another run may wait for one of these, and this one for that run in its next pass.
                let queued: Vec<&str> = self.queue.units.values().map(|(unit, _)| unit.unit.as_str()).collect();
                self.engine.let_go(&queued)?;
                return Ok(self.settled.into_iter().map(|(unit, one)| (unit, one.end)).collect());
            }
            if let Some((unit, need)) = self.plan.waiting().next() {
                return Err(Error::new(format!("some units need each other: {unit} waits for {need}")));
            }
            if !self.settled.values().any(|one| one.end.did_something()) || !self.list_again()? {
                let needed: BTreeSet<&str> = self.plan.needed().collect();
                let mut ends = BTreeMap::new();
                for (unit, one) in self.settled {
                    if needed.contains(unit.as_str()) || self.wanted.contains(&unit) && self.engine.leaves(&unit)? {
                        ends.insert(unit, one.end);
                    }
                }
                return Ok(ends);
            }
        }
    }

    /// Lets a unit go that waits for one that runs only because its record read where that one writes (`Wait::Reads` in the
    /// plan), where nothing else in the run can start or end and that one ran longer than it may ([`crate::hold`]). Such an
    /// order saves the reader a start, and is no promise: the writer can wait in its own code for something that comes only
    /// after the reader, and then the run would never end. The reader is then decided before the writer ends, and may be kept:
    /// what the writer writes after that where the reader read is caught as for any reader decided before a writer writes, and
    /// the reader runs after it, in this run or the next. An order that the plug-in said or that the units need is never let
    /// go. True where it let one go.
    fn let_go(&mut self) -> Result<bool> {
        self.hold_at = None;
        let now = Instant::now();
        let mut running: HashMap<&str, (Instant, &Listed)> = HashMap::new();
        for open in self.open.values() {
            running.extend(open.units.iter().map(|(unit, _)| (unit.unit.as_str(), (open.since, unit))));
        }
        let held = self.plan.held_by_reads();
        let held: Vec<(&str, Vec<&str>)> = held
            .into_iter()
            .map(|(unit, by)| (unit, by.into_iter().filter(|by| running.contains_key(by)).collect::<Vec<_>>()))
            .filter(|(_, by)| !by.is_empty())
            .collect();
        let writers: HashSet<&str> = held.iter().flat_map(|(_, by)| by.iter().copied()).collect();
        // Nothing else can start or end: no unit is ready or waits for another run, a request could start, and each unit
        // that runs holds one back so.
        let is_stuck = !held.is_empty()
            && !self.is_late
            && self.engine.can_ask()
            && self.queue.is_empty()
            && !self.waits_for_others()
            && self.open.len() < self.jobs
            && self.open.values().all(|open| open.units.iter().all(|(unit, _)| writers.contains(unit.unit.as_str())));
        if !is_stuck {
            self.holds.clear();
            return Ok(false);
        }
        let edges: BTreeSet<(String, String)> =
            held.iter().flat_map(|(unit, by)| by.iter().map(move |by| (unit.to_string(), by.to_string()))).collect();
        self.holds.retain(|edge, _| edges.contains(edge));
        let mut free = Vec::new();
        let mut next: Option<Instant> = None;
        for (unit, writer) in edges {
            let (started, listed) = running[writer.as_str()];
            let limit = self.engine.hold.limit(self.engine.took(&writer));
            let hold = self.holds.entry((unit.clone(), writer.clone())).or_insert(Hold { since: now, is_said: false });
            if started + limit <= now {
                free.push((unit, writer, now - started));
                continue;
            }
            next = next.into_iter().chain([started + limit]).min();
            if hold.is_said {
                continue;
            }
            if hold.since + self.engine.hold.said_after > now {
                next = next.into_iter().chain([hold.since + self.engine.hold.said_after]).min();
                continue;
            }
            hold.is_said = true;
            let at = self.engine.read_where(&unit, &writer, &listed.writes);
            let at = at.map_or_else(|| "something".to_owned(), |path| format!("{path:?}"));
            crate::aside::tell(&format!(
                "{unit} waits for {writer} to end: it read {at} last time, where {writer} writes"
            ));
        }
        self.hold_at = next;
        let mut is_free = false;
        for (unit, writer, ran) in free {
            self.holds.remove(&(unit.clone(), writer.clone()));
            if self.plan.let_go_of(&unit, &writer)? {
                is_free = true;
                let ran = ran.as_secs_f64();
                let ran = if ran < 10.0 { format!("{ran:.1}") } else { format!("{ran:.0}") };
                crate::aside::tell(&format!(
                    "{unit} is decided before {writer} ends: {writer} ran {ran} s, longer than it may; if {writer} \
                     changes what {unit} read, {unit} runs after it, in this run or the next"
                ));
            }
        }
        Ok(is_free)
    }

    /// Whether a unit waits for another run in this project.
    fn waits_for_others(&self) -> bool {
        !self.is_late && !self.busy.is_empty()
    }

    fn list(&mut self, maker: Option<&str>) -> Result<()> {
        let units = list(self.engine, &mut self.plan, maker, self.wanted)?;
        self.named.extend(units.iter().map(|unit| unit.unit.clone()));
        self.lists.insert(maker.map(str::to_owned), units.clone());
        if maker.is_none() {
            self.listed = Some(units);
        }
        for (unit, other) in self.plan.dropped() {
            if self.dropped.insert((unit.clone(), other.clone())) {
                let why = "which comes after it already, so the two would wait for each other";
                crate::aside::tell(&format!("{unit} is decided without waiting for {other}, {why}"));
            }
        }
        Ok(())
    }

    /// The units that the newest lists name.
    fn listed_now(&self) -> BTreeSet<String> {
        self.lists.values().flat_map(|units| units.iter().map(|unit| unit.unit.clone())).collect()
    }

    /// Whether nothing that ran or came back can have changed the order in which the units were decided: the project has the
    /// same units, each was decided after all that it needs and reads from, and what ran changed neither from which unit
    /// another one reads nor read itself from one that was settled later. Then a new list would say to decide nothing again,
    /// and this asks only about what ran, and not about each path of the project.
    fn is_still_in_order(&mut self) -> Result<bool> {
        let units = self.engine.units(None)?;
        if !self.plan.is_in_order() || !self.listed.as_ref().is_some_and(|listed| Rc::ptr_eq(listed, &units)) {
            return Ok(false);
        }
        if self.named.difference(&self.listed_now()).next().is_some() {
            return Ok(false);
        }
        let did = self.settled.iter().filter(|(_, one)| one.end.did_something());
        let did: Vec<Unit> = did.filter_map(|(unit, _)| self.plan.unit(unit).cloned()).collect();
        let Some(reads) = self.engine.reads_since(&units, &did)? else { return Ok(false) };
        // One without an end is not wanted here, and did nothing.
        let is_before = |unit: &str, other: &str| match (self.settled.get(unit), self.settled.get(other)) {
            (Some(one), Some(other)) => other.settled <= one.decided,
            _ => true,
        };
        Ok(reads.iter().all(|(unit, others)| others.iter().all(|other| is_before(unit, other))))
    }

    /// The units that have a result, and of which the plug-in says something else now than when they ran or were kept
    /// ([`Engine::answered_otherwise`]). Only where another one did something after it was decided can that be. Such a unit is
    /// decided again, so one that did not run does. One that ran starts again where the answer rests on what another one made,
    /// and once at most. Else the run says that the next one starts it.
    fn answered_otherwise(&mut self, is_asked: bool) -> Result<BTreeMap<String, Why>> {
        let mut ends: Vec<usize> = self.settled.values().filter_map(|one| one.did).collect();
        ends.sort_unstable();
        let is_open = |(_, one): &(&String, &Settled)| {
            let after = ends.len() - ends.partition_point(|end| *end <= one.decided);
            // Its own end can be one of those. Where it was decided again after that and kept, it is not.
            let itself = usize::from(one.did.is_some_and(|did| did > one.decided));
            one.end.is_good() && after > itself
        };
        let open = self.settled.iter().filter(is_open);
        let open = open.filter_map(|(unit, one)| Some((self.plan.unit(unit)?.clone(), one.decided)));
        let open: Vec<(Unit, usize)> = open.collect();
        let settled = |unit: &str| self.settled.get(unit).map(|one| one.settled);
        self.engine.answered_otherwise(&open, settled, is_asked)
    }

    /// Asks for all units again, because what ran may have changed which there are and what they need. False where nothing
    /// is left to do. A unit is decided again where it needs one that got its result after this one was decided, and where
    /// another one wrote over an output of it ([`Drive::wrote_over`]). Where this round holds back the same units as the round
    /// before it, and nothing started or was put back since, the next round could only do the same: the run ends with an error
    /// that says what each of them waits for ([`Standstill`]).
    fn list_again(&mut self) -> Result<bool> {
        self.engine.alone.does("writes the records of what ran");
        // What each unit made is read from its record.
        let is_asked = self.engine.flush()?;
        self.engine.alone.does("asks the plug-in again what the units that ran had asked");
        let otherwise = self.answered_otherwise(is_asked)?;
        self.engine.alone.does("works out which unit reads what another one made");
        if otherwise.is_empty()
            && self.wrote_over.is_empty()
            && self.written_over.is_empty()
            && self.is_still_in_order()?
        {
            return Ok(false);
        }
        // A unit can have read the output of one that its maker lists only later in the run, or no more: what each reads is
        // asked about in the round below, whenever that one was listed. One that no list names now never counts as settled
        // before a unit was decided, whether it ran in this run or not: what it made can be gone since.
        self.engine.alone.does("goes through all units in the order that came out");
        self.gone = self.engine.take_gone()?;
        self.named = self.listed_now();
        self.plan = Plan::default();
        self.list(None)?;
        // Each unit that this round holds back, with what it waits for.
        let mut held: BTreeMap<String, String> = BTreeMap::new();
        loop {
            let ready = self.plan.take(true, usize::MAX);
            if ready.is_empty() {
                self.engine.only(self.plan.all());
                for (unit, need) in self.plan.waiting() {
                    let need = if need.is_empty() { "a unit that is not settled" } else { need };
                    held.entry(unit.to_owned()).or_insert_with(|| format!("{need}, which it needs or reads from"));
                }
                if let Some(why) = self.standstill.round(self.did, held) {
                    return Err(Error::new(why));
                }
                return Ok(self.plan.release() || self.plan.waiting().next().is_some());
            }
            for unit in ready {
                let one = self.settled.get(&unit.unit);
                let is_before = |one: &Settled, other: &str| {
                    !self.gone.contains(other)
                        && self.settled.get(other).is_some_and(|other| other.settled <= one.decided)
                };
                // What a unit needs is the other one with all that it made, unless that one is needed alone.
                let has_all = |one: &Settled, need: &str| {
                    let is_alone = self.plan.unit(need).is_some_and(|need| need.needed_alone);
                    let count = |need: &Settled| if is_alone { need.settled } else { need.with_made };
                    self.settled.get(need).is_some_and(|need| count(need) <= one.decided)
                };
                let needs = |one: &&Settled| unit.needs.iter().all(|need| has_all(one, need));
                let Some(one) = one.filter(needs) else {
                    let open = unit.needs.iter().filter(|need| one.is_none_or(|one| !has_all(one, need)));
                    let open: Vec<&str> = open.map(String::as_str).collect();
                    held.insert(unit.unit.clone(), format!("{}, which it needs", open.join(", ")));
                    self.plan.hold_back(&unit.unit)?;
                    continue;
                };
                // Another unit wrote over an output of it while it ran, so its record can hold what that one wrote, and that
                // record is not used ([`Engine::written_over`]): nothing is put back from it. That writer has ended, and it
                // starts again once, where it may. Else it keeps no result, the next run starts it, and the line names both.
                if let Some((writer, path)) = self.written_over.remove(&unit.unit) {
                    self.wrote_over.remove(&unit.unit);
                    let owner = unit.unit.as_str();
                    let while_ = format!("{writer} wrote {path}, which is an output of {owner}, while {owner} ran");
                    if self.engine.may_start_again(owner) {
                        crate::aside::tell(&format!("{owner} runs again: {while_}"));
                        held.insert(
                            owner.to_owned(),
                            format!("{writer}, which wrote over its output {path} while it ran"),
                        );
                        self.plan.hold_back(owner)?;
                        continue;
                    }
                    crate::aside::tell(&format!(
                        "{owner} keeps no result, and nothing starts again for it in this run: {while_}"
                    ));
                }
                // Another unit wrote over an output of it after it had its end, and has no output there itself: it is put back,
                // so that what is there is its result. That comes once for each run of the writer that wrote there, so as often
                // at most as the writer may start in this run ([`Engine::may_start_again`]). Where it may not start again, the
                // two write there by turns: this is the last time, and the line names both.
                if let Some((writer, path, at)) = self.wrote_over.remove(&unit.unit)
                    && one.settled < at
                {
                    let owner = unit.unit.as_str();
                    crate::aside::tell(&if self.engine.may_start_again(&writer) {
                        format!("{owner} is put back: {writer} wrote {path}, which is an output of {owner}")
                    } else {
                        format!(
                            "{owner} is put back once more, and nothing starts again for it in this run: {writer} and {owner} \
                             write {path} by turns, and only {owner} declares it as an output"
                        )
                    });
                    held.insert(owner.to_owned(), format!("{writer}, which wrote over its output {path}"));
                    self.plan.hold_back(owner)?;
                    continue;
                }
                // Whoever lists a directory counts as reading from all that make something below it. That matters only where
                // the unit would see something else now. Two units can read from each other, so this ends where one of them
                // made its outputs a second time. Its record says what it saw, so the next run goes on from there.
                let late = self.plan.reads(&unit.unit).filter(|other| !is_before(one, other));
                let late: BTreeSet<&str> = late.collect();
                let of_plugin = otherwise.get(&unit.unit);
                let is_otherwise = of_plugin.is_some_and(|why| self.held_for.get(&unit.unit) != Some(why));
                let seen =
                    if is_otherwise || late.is_empty() { None } else { self.engine.sees_another(&unit.unit, &late) };
                // A unit is decided again where something that another one made and that it read is another one now, and
                // only where it did not start twice in this run yet ([`Engine::may_start_again`]); it is held back for that
                // once. After that once it settles as it is, and the next run starts it: what it read can go on changing in
                // this run.
                let is_again = seen.is_some()
                    && self.engine.may_start_again(&unit.unit)
                    && self.held_late.insert(unit.unit.clone());
                if !self.twice.contains(&unit.unit) && (is_otherwise || is_again) {
                    let why = if is_otherwise {
                        "the plug-in, which answers otherwise now than it did for it".to_owned()
                    } else {
                        let late: Vec<&str> = late.iter().copied().collect();
                        format!("{}, which wrote where it reads after it was decided", late.join(", "))
                    };
                    held.insert(unit.unit.clone(), why);
                    if let Some(why) = of_plugin {
                        self.held_for.insert(unit.unit.clone(), why.clone());
                    }
                    self.plan.hold_back(&unit.unit)?;
                    continue;
                }
                if let Some(why) = seen.or_else(|| of_plugin.cloned()).filter(|_| one.end.is_good()) {
                    self.engine.starts_next_run(&unit.unit, why);
                }
                let is_good = one.end.is_good();
                if is_good && unit.makes {
                    self.list(Some(&unit.unit))?;
                }
                self.plan.settle(&unit.unit, is_good)?;
            }
        }
    }

    /// Decides about each unit that is ready. False where there is none.
    fn decide(&mut self) -> Result<bool> {
        if let Some(maker) = self.makers.pop() {
            self.list(Some(&maker))?;
            self.plan.settle(&maker, true)?;
            return Ok(true);
        }
        let most = if self.open.is_empty() { self.portion } else { self.portion.min(PORTION) };
        let ready = self.plan.take(self.open.is_empty() && self.queue.is_empty() && self.busy.is_empty(), most);
        if ready.is_empty() {
            return Ok(false);
        }
        self.portion = self.portion.saturating_mul(PORTION_GROWS);
        let mut units = Vec::with_capacity(ready.len());
        for unit in ready {
            self.decided.insert(unit.unit.clone(), self.count);
            match self.plan.bad(&unit.unit).map(|bad| format!("it needs {bad}, which has no result")) {
                Some(why) => self.end(&unit, End::CannotRun(why))?,
                None => units.push(unit),
            }
        }
        let verdicts = self.engine.hold(&units)?;
        let decided = in_order(self.engine, &mut self.plan, units.into_iter().zip(verdicts).collect())?;
        self.take(decided, None)?;
        Ok(true)
    }

    /// Decides these units again, whose claims the plug-in holds for this. A unit that has to run now keeps its claim, and is
    /// the next to start.
    fn decide_again(&mut self, units: Vec<Listed>, claimed: Held) -> Result<()> {
        if units.is_empty() {
            return Ok(());
        }
        let names: Vec<&str> = units.iter().map(|unit| unit.unit.as_str()).collect();
        if !self.engine.look_again(&names)? {
            self.is_late = true;
            return self.engine.let_go(&names);
        }
        self.decided.extend(units.iter().map(|unit| (unit.unit.clone(), self.count)));
        let verdicts = self.engine.hold(&units)?;
        self.take(units.into_iter().zip(verdicts).collect(), Some(claimed))
    }

    fn claim(&mut self, units: &[&str], what: Use) -> Result<Vec<Claim>> {
        let claims = self.engine.claim(units, what)?;
        self.is_beside |= claims.iter().any(|claim| *claim != Claim::Mine);
        Ok(claims)
    }

    /// Asks for the units again that another run held. What that run did counts, so they are decided again.
    fn claim_busy(&mut self) -> Result<()> {
        let (keep, put_back): (Vec<_>, Vec<_>) =
            std::mem::take(&mut self.busy).into_iter().partition(|(_, what)| *what == Use::Keep);
        for (units, what) in [(keep, Use::Keep), (put_back, Use::PutBack)] {
            let names: Vec<&str> = units.iter().map(|(unit, _)| unit.unit.as_str()).collect();
            let claims = self.claim(&names, what)?;
            let mut free = Vec::new();
            for ((unit, what), claim) in units.into_iter().zip(claims) {
                if claim == Claim::Busy { self.busy.push((unit, what)) } else { free.push(unit) }
            }
            self.decide_again(free, Held::For(what))?;
        }
        self.ask_at = Instant::now() + ASKS_AGAIN;
        Ok(())
    }

    /// Does what was decided. A result is given out only while no other run works on what it reads or makes. `claimed` says
    /// for what the plug-in holds the claims of these units already, and then they were decided under them.
    fn take(&mut self, units: Vec<(Listed, Verdict)>, claimed: Option<Held>) -> Result<()> {
        let use_of = |verdict: &Verdict| match verdict {
            Verdict::Run(_) => None,
            Verdict::Keep { .. } => Some(Use::Keep),
            Verdict::Restore { .. } => Some(Use::PutBack),
        };
        // To put back asks for more than to keep. Whoever holds only the less gives it back first, and asks as anybody.
        let is_held = |verdict: &Verdict| claimed.is_some_and(|held| held.covers(verdict));
        if claimed.is_some() {
            let less: Vec<&str> =
                units.iter().filter(|(_, is)| !is_held(is)).map(|(unit, _)| unit.unit.as_str()).collect();
            self.engine.let_go(&less)?;
        }
        let mut claims: HashMap<String, Claim> = HashMap::new();
        for what in [Use::Keep, Use::PutBack] {
            let asks = units.iter().filter(|(_, is)| !is_held(is) && use_of(is) == Some(what));
            let asks: Vec<&str> = asks.map(|(unit, _)| unit.unit.as_str()).collect();
            let said = self.claim(&asks, what)?;
            claims.extend(asks.into_iter().map(str::to_owned).zip(said));
        }
        let (mut again, mut taken, mut ended) = ((Vec::new(), Vec::new()), Vec::with_capacity(units.len()), Vec::new());
        for (unit, verdict) in units {
            match (claims.get(&unit.unit), use_of(&verdict)) {
                (Some(Claim::Busy), Some(what)) => {
                    if self.busy.is_empty() {
                        self.ask_at = Instant::now() + ASKS_AGAIN;
                    }
                    self.busy.push((unit, what));
                    continue;
                }
                (Some(Claim::Again), Some(Use::Keep)) => {
                    again.0.push(unit);
                    continue;
                }
                (Some(Claim::Again), Some(Use::PutBack)) => {
                    again.1.push(unit);
                    continue;
                }
                _ => {}
            }
            taken.push((unit, verdict));
        }
        let asked: Vec<(String, Use)> =
            taken.iter().filter_map(|(unit, is)| use_of(is).map(|what| (unit.unit.clone(), what))).collect();
        let asked: Vec<(&str, Use)> = asked.iter().map(|(unit, what)| (unit.as_str(), *what)).collect();
        let mut held = Vec::new();
        let (mut given, mut done) =
            (self.engine.give_all(&asked, |unit| self.plan.needs(unit))?.into_iter(), Vec::with_capacity(asked.len()));
        self.is_late |= self.engine.is_old();
        for (unit, verdict) in taken {
            if matches!(verdict, Verdict::Run(_))
                && let Some(end) = self.stays_failed(&unit.unit).cloned()
            {
                done.push(unit.unit.clone());
                self.end(&unit, end)?;
                continue;
            }
            let is_claimed = is_held(&verdict);
            let before = self.settled.get(&unit.unit).map(|one| &one.end);
            let has_made = before.is_some_and(End::did_something);
            let was_good = before.is_some_and(End::is_good);
            if has_made && !matches!(verdict, Verdict::Keep { .. }) {
                self.twice.insert(unit.unit.clone());
            }
            let (kept, what) = match verdict {
                Verdict::Run(why) => {
                    self.engine.note_raced(&unit.unit);
                    if is_claimed {
                        held.push((unit, why));
                    } else {
                        self.queue.push(&self.plan, unit, why);
                    }
                    continue;
                }
                Verdict::Keep { observed_by, .. } => (End::Kept(observed_by), Use::Keep),
                Verdict::Restore { observed_by, .. } => (End::Restored(observed_by), Use::PutBack),
            };
            let (given, took) =
                given.next().ok_or_else(|| Error::new(format!("nobody said whether {} is given out", unit.unit)))?;
            if matches!(given, Ok(Some(_))) && self.engine.is_decided_again(&unit.unit) {
                // It was decided with looks from before an output was put back. It is held once more, under the claim
                // that it has: it keeps it, so it is not in `done`, which gives the claims back.
                match what {
                    Use::Keep => again.0.push(unit),
                    Use::PutBack => again.1.push(unit),
                }
                continue;
            }
            done.push(unit.unit.clone());
            let end = match given {
                Ok(Some(why)) => {
                    self.engine.note_raced(&unit.unit);
                    self.queue.push(&self.plan, unit, why);
                    continue;
                }
                // The plug-in left each output that was not in its place as it is: nothing was put back.
                Ok(None) => match kept {
                    End::Restored(by) if self.engine.is_kept_as_is(&unit.unit) => End::Kept(by),
                    kept => kept,
                },
                Err(why) => End::Unplaced(why),
            };
            // Kept once more, by a result with other outputs than the one before.
            let is_otherwise = self.engine.is_made_otherwise(&unit.unit);
            self.end(&unit, end.clone())?;
            if !was_good || is_otherwise || !matches!(end, End::Kept(_)) {
                let restored = self.engine.restored(&unit.unit);
                let record = self.engine.used(&unit.unit);
                ended.push(WithoutRun { unit: unit.unit.clone(), end, restored, took, record });
            }
        }
        self.engine.let_go(&done.iter().map(String::as_str).collect::<Vec<_>>())?;
        self.start_next(held)?;
        self.engine.tell_ended(ended)?;
        self.decide_again(again.0, Held::For(Use::Keep))?;
        self.decide_again(again.1, Held::For(Use::PutBack))
    }

    /// Puts units whose claims the plug-in holds before all others that have to run. What is open can wait for another run, and
    /// that one for these claims. So a unit that can't start beside what is open, or beside those of these that go before it,
    /// gives its claims back, and asks again.
    fn start_next(&mut self, held: Vec<(Listed, Why)>) -> Result<()> {
        if held.is_empty() {
            return Ok(());
        }
        let mut with = self.running();
        let (mut now, mut later) = (Vec::new(), Vec::new());
        for one in held {
            if with.can_have(self.engine, &one.0.unit) {
                with.add(self.engine, &one.0.unit);
                now.push(one);
            } else {
                later.push(one);
            }
        }
        self.engine.let_go(&later.iter().map(|(unit, _)| unit.unit.as_str()).collect::<Vec<_>>())?;
        for (unit, why) in now {
            self.queue.push_first(&self.plan, unit, why);
        }
        for (unit, why) in later {
            self.queue.push(&self.plan, unit, why);
        }
        Ok(())
    }

    /// The units that run now.
    fn running(&self) -> Beside {
        let mut running = Beside::default();
        self.open.values().flat_map(|open| &open.units).for_each(|(unit, _)| running.add(self.engine, &unit.unit));
        running
    }

    /// How this unit failed in this run, where it does not start again in it ([`Engine::stays_failed`]).
    fn stays_failed(&self, unit: &str) -> Option<&End> {
        self.failed.get(unit).filter(|_| self.engine.stays_failed(unit))
    }

    fn end(&mut self, unit: &Unit, end: End) -> Result<()> {
        self.count += 1;
        self.did += usize::from(matches!(end, End::Restored(_)));
        self.is_late |= matches!(end, End::Ran(..) | End::Restored(_)) && self.engine.changes_the_load(&unit.unit);
        // Whoever waits for it probably runs now, so what they wait for is decided before the rest.
        if matches!(end, End::Ran(..) | End::Restored(_)) {
            self.plan.came(&unit.unit)?;
        }
        let decided = self.decided.remove(&unit.unit).unwrap_or_default();
        if end.is_good() && unit.makes {
            self.makers.push(unit.unit.clone());
        } else {
            self.plan.settle(&unit.unit, end.is_good())?;
        }
        // One that stays failed did nothing, so nobody else is decided again for it.
        let stays = self.stays_failed(&unit.unit).is_some();
        match end {
            End::Failed(..) => drop(self.failed.insert(unit.unit.clone(), end.clone())),
            End::Ran(..) => drop(self.failed.remove(&unit.unit)),
            _ => {}
        }
        let before = self.settled.remove(&unit.unit);
        // Kept once more by a result with other outputs, as an older one with another text, it gives who reads them another
        // thing: that is a new end of it, as a run is, and an answer that rests on its outputs is asked again.
        let made_otherwise = self.engine.made_otherwise(&unit.unit);
        let is_otherwise = made_otherwise && matches!(end, End::Kept(_));
        let did = (end.did_something() && !stays || is_otherwise).then_some(self.count);
        let did = did.or_else(|| before.as_ref()?.did);
        let one = match (before, end) {
            (Some(before), End::Kept(_)) if before.end.is_good() && !is_otherwise => Settled { decided, ..before },
            (_, end) => {
                for maker in self.plan.makers(&unit.unit) {
                    if let Some(maker) = self.settled.get_mut(maker) {
                        maker.with_made = self.count;
                    }
                }
                Settled { end, decided, settled: self.count, with_made: self.count, did }
            }
        };
        self.settled.insert(unit.unit.clone(), one);
        Ok(())
    }

    /// The places in the queue of the units that go in one request, for the first such group that fits, in the order of the
    /// queue ([`Queue`]). Units of one asker go together, but not those with a limit to their time and those without. A unit
    /// that raced when it ran last ([`crate::reason::Gap::Raced`]) waits until nothing runs, and all others wait until it
    /// ended. What does not run holds nobody back, so where nothing runs there is always a group. In a group such a unit is
    /// alone too.
    fn group(&self, fits: impl Fn(usize) -> bool) -> Option<BTreeSet<Place>> {
        let running = self.running();
        let mut seen = BTreeSet::new();
        for (place, (unit, _)) in &self.queue.units {
            if !running.can_have(self.engine, &unit.unit) {
                continue;
            }
            let is_alone = |unit: &Unit| unit.asker.is_none() || self.alone.contains(&unit.unit);
            if !is_alone(unit) && !seen.insert((&unit.asker, unit.time_ms.is_some())) {
                continue;
            }
            let is_with = |other: &Unit| {
                let of_one = (&other.asker, other.time_ms.is_some()) == (&unit.asker, unit.time_ms.is_some());
                other.unit == unit.unit || !is_alone(unit) && !is_alone(other) && of_one
            };
            let mut with = running;
            let group = self.queue.units.range(place..).filter(|(_, (other, _))| {
                let is_one = is_with(other) && with.can_have(self.engine, &other.unit);
                if is_one {
                    with.add(self.engine, &other.unit);
                }
                is_one
            });
            let (places, beside): (BTreeSet<Place>, Vec<Option<usize>>) =
                group.map(|(place, (unit, _))| (*place, unit.beside)).unzip();
            if fits(beside.into_iter().flatten().min().unwrap_or(usize::MAX)) {
                return Some(places);
            }
        }
        None
    }

    /// Fills the free places. Says whether a unit ended instead, which had started in this run as often as one can.
    fn start(&mut self) -> Result<bool> {
        self.queue.rechain(&self.plan);
        while self.open.len() < self.jobs && self.engine.can_ask() {
            let running = self.open.values().flat_map(|open| &open.units).map(|(unit, _)| unit);
            let most = running.filter_map(|unit| unit.beside).min().unwrap_or(usize::MAX);
            let Some(places) = self.group(|group| self.open.len() < most.min(group).max(1)) else { return Ok(false) };
            let units = self.queue.take(&places);
            let (units, over): (Vec<_>, Vec<_>) =
                units.into_iter().partition(|(unit, _)| self.engine.can_start(&unit.unit));
            let is_over = !over.is_empty();
            for (unit, why) in over {
                // One that failed by itself is told as that.
                let end = match self.failed.get(&unit.unit) {
                    Some(end) => end.clone(),
                    None => {
                        let word = self.engine.comes_to_no_rest(&unit.unit, &why);
                        End::Failed(why, word)
                    }
                };
                self.engine.stays_failed_now(&unit.unit);
                // Nobody starts it, so no end of a run gives its claim back.
                self.engine.let_go(&[&unit.unit])?;
                self.end(&unit, end)?;
            }
            if units.is_empty() {
                return Ok(is_over);
            }
            let time = units.iter().map(|(unit, _)| unit.time_ms).sum::<Option<u64>>();
            if !std::mem::replace(&mut self.told_first, true) {
                // What the first unit of a run waited for: the decisions that were taken before it could be given out.
                let decided = self.decided.len() + self.count;
                crate::profile::note("decided_before_the_first_start", decided as u64);
            }
            self.engine.alone.pause();
            let id = self.engine.start(units.iter().map(|(unit, why)| (unit.unit.clone(), why.clone())).collect())?;
            for (unit, _) in &units {
                self.started.insert(unit.unit.clone(), self.count);
            }
            self.did += 1;
            let until = time.map(|time| Instant::now() + Duration::from_millis(time));
            self.open.insert(id, Open { units, until, ended: false, since: Instant::now() });
            if is_over {
                return Ok(true);
            }
        }
        Ok(false)
    }

    /// Waits until the plug-in says something, and takes all that it said by then. Where there are more units to decide, it
    /// waits for nothing and takes only what is there. Records wait for others, to be written together, but not where another
    /// run is at work: what a unit made is free for that run only once its record is written.
    fn wait(&mut self, is_left: bool) -> Result<()> {
        if self.is_beside && self.engine.write_by().is_some() {
            self.engine.flush()?;
        }
        self.engine.alone.pause();
        let late = self.open.values().filter_map(|open| open.until).min();
        let write = self.engine.write_by();
        let ask = self.waits_for_others().then_some(self.ask_at);
        let until = late.into_iter().chain(write).chain(ask).chain(self.hold_at).min();
        let now = Instant::now();
        let is_time = until.is_some_and(|until| until <= now);
        match self.engine.event(if is_left { Some(now) } else { until })? {
            Some(heard) => self.hear(heard)?,
            None if late.is_some_and(|late| late <= Instant::now()) => return self.late(),
            None if is_left && !is_time => return Ok(()),
            // Also where it is only time to ask for a unit again: the other run may wait for what is not written yet.
            None => return self.engine.flush().map(drop),
        }
        while !self.open.is_empty()
            && let Some(heard) = self.engine.event(Some(Instant::now()))?
        {
            self.hear(heard)?;
        }
        let again = std::mem::take(&mut self.ended_again);
        self.decide_again(again, Held::ToRun)
    }

    /// Takes from the engine the units of which the one that ended wrote over an output, and looks whether another one wrote
    /// over an output of the one that ended while it ran. An owner that ran and had its end after the writer started has a
    /// record that can hold what the writer wrote, whichever of the two ended first ([`Drive::written_over`]). One that had
    /// its end before the writer started is put back ([`Drive::wrote_over`]). One that started again since its end makes its
    /// outputs once more, and its own end looks at them.
    fn note_wrote_over(&mut self, ended: &str) {
        for over in self.engine.take_wrote_over() {
            let Some(at) = self.settled.get(&over.writer).map(|one| one.settled) else { continue };
            let Some(owner) = self.settled.get(&over.owner) else { continue };
            let (settled, has_run) = (owner.settled, matches!(owner.end, End::Ran(..)));
            let started = |unit: &str| self.started.get(unit).copied();
            if started(&over.owner).is_some_and(|start| start >= settled) {
                continue;
            }
            if has_run && started(&over.writer).is_some_and(|start| start < settled) {
                self.write_over(over.owner, over.writer, over.path);
            } else if settled < at {
                self.wrote_over.insert(over.owner, (over.writer, over.path, at));
            }
        }
        // A writer that ended while this one ran had its end before this one had one.
        let Some(one) = self.settled.get(ended).filter(|one| matches!(one.end, End::Ran(..))) else { return };
        let (start, settled) = (self.started.get(ended).copied().unwrap_or_default(), one.settled);
        let meanwhile = self
            .settled
            .iter()
            .filter(|(writer, other)| writer.as_str() != ended && start < other.settled && other.settled < settled);
        let mut writers: Vec<&String> = meanwhile.map(|(writer, _)| writer).collect();
        writers.sort();
        let found =
            writers.into_iter().find_map(|writer| Some((writer.clone(), self.engine.wrote_over_by(ended, writer)?)));
        if let Some((writer, path)) = found {
            self.write_over(ended.to_owned(), writer, path);
        }
    }

    /// Notes that `writer` wrote over the output of `owner` at `path` while `owner` ran ([`Drive::written_over`]).
    fn write_over(&mut self, owner: String, writer: String, path: String) {
        self.engine.written_over(&owner, &writer, &path);
        self.wrote_over.remove(&owner);
        self.written_over.insert(owner, (writer, path));
    }

    fn hear(&mut self, heard: Heard) -> Result<()> {
        match heard {
            Heard::More | Heard::Ended { ended: Ended::NotRun, .. } => {}
            Heard::Ended { unit, ended: Ended::Again, .. } => {
                self.is_beside = true;
                self.again.insert(unit);
            }
            Heard::Ended { unit, ended, word } => {
                for open in self.open.values_mut() {
                    if let Some(place) = open.units.iter().position(|(one, _)| one.unit == unit) {
                        let (unit, why) = open.units.remove(place);
                        open.ended = true;
                        let end = match ended {
                            Ended::Done => End::Ran(why, word),
                            _ => End::Failed(why, word.unwrap_or_default()),
                        };
                        self.end(&unit, end)?;
                        self.note_wrote_over(&unit.unit);
                        return Ok(());
                    }
                }
            }
            Heard::Done(id) => {
                let Some(open) = self.open.remove(&id) else { return Ok(()) };
                let is_again = open.units.iter().any(|(unit, _)| self.again.contains(&unit.unit));
                for (unit, why) in open.units {
                    if self.again.remove(&unit.unit) {
                        self.ended_again.push(unit);
                    } else if open.ended || is_again {
                        self.queue.push(&self.plan, unit, why);
                    } else {
                        self.end(&unit, End::CannotRun("the plug-in ran nothing that it was asked to".to_owned()))?;
                    }
                }
            }
        }
        Ok(())
    }

    /// Ends the plug-in, because a request took too long. The units of others that ran beside it are asked for again.
    fn late(&mut self) -> Result<()> {
        self.engine.abandon()?;
        let now = Instant::now();
        for open in std::mem::take(&mut self.open).into_values() {
            let is_late = open.until.is_some_and(|until| until <= now);
            let is_one = open.units.len() == 1;
            for (unit, why) in open.units {
                if is_late && !is_one {
                    self.alone.insert(unit.unit.clone());
                    self.queue.push(&self.plan, unit, why);
                } else if is_late {
                    let took = unit.time_ms.unwrap_or_default();
                    self.end(&unit, End::Failed(why, format!("it took longer than its {took} ms")))?;
                    self.engine.stays_failed_now(&unit.unit);
                } else {
                    self.queue.push(&self.plan, unit, why);
                }
            }
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::{Queue, Standstill};
    use crate::message::{Unit, Why};
    use crate::plan::Plan;
    use std::collections::BTreeMap;

    fn held(units: &[(&str, &str)]) -> BTreeMap<String, String> {
        units.iter().map(|(unit, what)| ((*unit).to_owned(), (*what).to_owned())).collect()
    }

    #[test]
    fn a_round_like_the_one_before_it_with_nothing_started_between_ends_the_run_and_names_what_waits() {
        let mut standstill = Standstill::default();
        assert_eq!(standstill.round(3, held(&[("b", "a, which wrote")])), None);
        let why = standstill.round(3, held(&[("b", "a, which wrote")])).expect("the same round twice");
        assert!(why.contains("b waits for a, which wrote"), "{why}");
    }

    /// Each control can fail for its own reason: a start between, another unit held back, another reason, or nothing held.
    #[test]
    fn a_round_after_a_start_or_with_other_units_held_back_goes_on() {
        let mut standstill = Standstill::default();
        assert_eq!(standstill.round(3, held(&[("b", "a, which wrote")])), None);
        assert_eq!(standstill.round(4, held(&[("b", "a, which wrote")])), None, "a request started between");
        assert_eq!(standstill.round(4, held(&[("c", "a, which wrote")])), None, "another unit");
        assert_eq!(standstill.round(4, held(&[("c", "d, which it needs")])), None, "another reason");
        assert_eq!(standstill.round(4, held(&[])), None, "nothing held back");
        assert_eq!(standstill.round(4, held(&[])), None, "nothing held back twice");
    }

    fn order(queue: &Queue) -> Vec<String> {
        queue.units.values().map(|(unit, _)| unit.unit.clone()).collect()
    }

    /// `first` and `second` came in turn, and nothing waits for them. `maker` lists a unit that needs `second`: its chain is
    /// longer now, and it moves before `first` once the queue is told so.
    #[test]
    fn a_unit_whose_chain_became_longer_moves_before_one_that_came_before_it() {
        let unit = |json: &str| -> Unit { serde_json::from_str(json).expect(json) };
        let mut plan = Plan::default();
        let units = [r#"{"unit":"maker","makes":true}"#, r#"{"unit":"first"}"#, r#"{"unit":"second"}"#].map(unit);
        plan.add(None, &units.into(), &BTreeMap::new(), |_| true).expect("the plan takes the units");
        let mut queue = Queue::default();
        for one in plan.take(false, usize::MAX).into_iter().filter(|one| !one.makes) {
            queue.push(&plan, one, Why::NoRecord);
        }
        assert_eq!(order(&queue), ["first", "second"]);
        let made = [unit(r#"{"unit":"made","needs":["second"]}"#)];
        plan.add(Some("maker"), &made.into(), &BTreeMap::new(), |_| false).expect("what it made");
        assert_eq!(order(&queue), ["first", "second"], "nothing moves before the queue is told");
        queue.rechain(&plan);
        assert_eq!(order(&queue), ["second", "first"]);
    }

    /// `long` is at the foot of a chain, and `lone` and `late` are not. The plug-in holds the claims of `late`, so it goes
    /// before both; `lone` stays after `long`.
    #[test]
    fn a_unit_whose_claims_the_plug_in_holds_goes_before_one_with_a_longer_chain() {
        let unit = |json: &str| -> Unit { serde_json::from_str(json).expect(json) };
        let mut plan = Plan::default();
        let units =
            [r#"{"unit":"lone"}"#, r#"{"unit":"long"}"#, r#"{"unit":"late"}"#, r#"{"unit":"top","needs":["long"]}"#];
        plan.add(None, &units.map(unit).into(), &BTreeMap::new(), |_| true).expect("the plan takes the units");
        let mut queue = Queue::default();
        for one in plan.take(false, usize::MAX) {
            match one.unit.as_str() {
                "late" => queue.push_first(&plan, one, Why::NoRecord),
                _ => queue.push(&plan, one, Why::NoRecord),
            }
        }
        queue.rechain(&plan);
        assert_eq!(order(&queue), ["late", "long", "lone"]);
    }
}
