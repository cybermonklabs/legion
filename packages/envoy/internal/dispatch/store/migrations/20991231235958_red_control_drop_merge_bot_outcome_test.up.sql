-- Red control of TestThePreviousReleasesMergeBotRecordsAHeadThatLeftTheQueueOnThisSchema. Never merge.
-- The previous release's merge bot reads this column (OutcomesBetween) and writes it (RecordOutcomes).
-- squawk-ignore ban-drop-column
alter table merge_bot_outcomes drop column test;
