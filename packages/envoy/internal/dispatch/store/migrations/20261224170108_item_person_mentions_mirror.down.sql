-- The rollback an operator runs by hand: a person named on a moved post is no longer named on its
-- other side.
drop trigger item_person_mentions_mirror on item_person_mentions;
drop function item_person_mentions_mirror();
