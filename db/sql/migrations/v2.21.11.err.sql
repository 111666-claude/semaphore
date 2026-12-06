-- Rollback of v2.21.11: drop the monthly weekday calendar columns.
-- SQLite >= 3.35 supports ALTER TABLE DROP COLUMN (the bundled modernc
-- SQLite is newer); MySQL/MariaDB and PostgreSQL support it as well.
alter table project__schedule drop column local_minute;
alter table project__schedule drop column local_hour;
alter table project__schedule drop column month_week;
alter table project__schedule drop column weekday;
alter table project__schedule drop column timezone;
