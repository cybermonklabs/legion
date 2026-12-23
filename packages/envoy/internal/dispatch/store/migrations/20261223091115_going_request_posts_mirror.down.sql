-- The rollback an operator runs by hand: a going request's moved post is no longer named on its
-- other side.
drop trigger going_request_posts_mirror on going_request_posts;
drop function going_request_posts_mirror();
