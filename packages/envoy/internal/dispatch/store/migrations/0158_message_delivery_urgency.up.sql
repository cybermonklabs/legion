-- replaces: 0158_message_delivery_urgency.up.sql sha256:9752b5dcd1c6fd5d7ee4902ce4a55ee59af420a349a5d0d48cbcf11a519a8ed7
-- replaces: 0158_message_delivery_urgency.up.sql sha256:576b3b82d65e04930aa16e190d7f8ad38631942041a3a377caf6b7b885d67dec
-- replaces: 0158_message_delivery_urgency.up.sql sha256:6761eaf14db1bafed8a37e07e3fb3523941eac8be2d16e8d349c63c7fc650405
alter table message_deliveries add column urgency text;
alter table message_deliveries add constraint message_deliveries_urgency_check
  check (urgency in ('low', 'med', 'high', 'blocking')) not valid;
