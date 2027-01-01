-- replaces: 20261207062052_project_rank_orders_one_board_order.up.sql sha256:84e2e0abd85b8140f64241f1137c5eee1385ff64d3915a14543651ac16aacc85
-- replaces: 20261207062052_project_rank_orders_one_board_order.up.sql sha256:9cf8f06fb761f280a799a1afdcc3fe2ccc691ccac27542bbb08394a72924582b
-- The rollback is this version's .down.sql, run by hand: it puts every project on
-- 'board_rank_alone' and narrows the check.
alter table project_rank_orders
  -- The same ALTER TABLE re-adds the widened check, which still admits every earlier value.
  -- squawk-ignore ban-drop-constraint
  drop constraint project_rank_orders_rank_order_check,
  add constraint project_rank_orders_rank_order_check
    check (rank_order in ('priority_first', 'board_rank_alone', 'one_board_order')) not valid;
