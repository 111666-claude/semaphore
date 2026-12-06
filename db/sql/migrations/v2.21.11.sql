-- Monthly Nth/last-weekday calendar schedules (type = 'monthly_weekday').
-- The rule is stored as an IANA timezone plus a local wall-clock time and the
-- weekday/occurrence selectors. Existing cron and run_at rows keep the default
-- values and are interpreted exactly as before: their type is '' or 'run_at',
-- so the new columns are never read for them.
alter table project__schedule add column timezone varchar(64) not null default '';
alter table project__schedule add column weekday integer not null default 0;
alter table project__schedule add column month_week integer not null default 0;
alter table project__schedule add column local_hour integer not null default 0;
alter table project__schedule add column local_minute integer not null default 0;
