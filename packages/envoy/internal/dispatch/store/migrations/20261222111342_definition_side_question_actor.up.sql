-- Keep the requester of an owed side question so a delivery after restart
-- can distinguish a person's Define from a session acting for that person.
-- An older writer leaves the origin unknown instead of attributing it to a person.
alter table definitions add column side_question_actor jsonb;
