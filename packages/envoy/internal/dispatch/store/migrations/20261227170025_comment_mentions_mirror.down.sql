-- The rollback an operator runs by hand: a moved reply's mentions no longer set its message target.
drop trigger comment_mentions_mirror on comment_mentions;
drop function comment_mentions_mirror();
