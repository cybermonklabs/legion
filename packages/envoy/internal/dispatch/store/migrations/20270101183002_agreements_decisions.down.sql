-- Takes the triggers between agreements and decision_keeps away, with their functions. The rows of both tables stay, so the
-- old places say what they said, and nothing keeps the two together from here on. 20270101183000 deletes the agreements with
-- decisions.
lock table agreements, decision_keeps in access exclusive mode nowait;
drop trigger agreements_state_old_decision_written on agreements;
drop trigger agreements_state_old_decision_removed on agreements;
drop trigger decision_keeps_make_agreement on decision_keeps;
drop function agreements_state_old_decision();
drop function decision_keeps_make_agreement();
drop function agreement_actor(agreements);
delete from schema_migrations where version = 20270101183002;
