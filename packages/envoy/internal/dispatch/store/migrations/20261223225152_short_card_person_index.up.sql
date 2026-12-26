-- pgmigrate:non-transactional
-- Build outside the column migration so a live server can keep accepting questions.
create index concurrently if not exists going_requests_card_person_created
  on going_requests (card_person, created_at desc, id desc)
  where card_person is not null;
