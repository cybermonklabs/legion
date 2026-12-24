-- The rollback an operator runs by hand: a kept delivery's expiry of a moved post is no longer
-- recorded for its other side.
drop trigger kept_delivery_expiries_mirror on kept_delivery_expiries;
drop function kept_delivery_expiries_mirror();
