-- The rollback an operator runs by hand: a base write of a message no longer reaches its comment or
-- makes its twin, and the twins that stand keep the values the mirror last gave them.
update mirror_carry_armed set armed = false;
