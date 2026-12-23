-- Old cards expire without replacement. New cards record the person for slot coordination.
alter table going_requests add column card_person text;
create index going_requests_card_person_created on going_requests (card_person, created_at desc, id desc)
  where card_person is not null;
