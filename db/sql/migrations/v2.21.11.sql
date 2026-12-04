-- Optional per-project syslog destinations that forward task output to a SIEM.
-- The table stores network settings only, never a credential: project syslog
-- targets authenticate the receiver with TLS, not with a shared secret.
create table `project__syslog_target`
(
    `id`                integer primary key autoincrement,
    `project_id`        int           not null,
    `name`              varchar(128)  not null,
    `enabled`           tinyint       not null default 1,
    `network`           varchar(10)   not null default 'tcp',
    `address`           varchar(255)  not null,
    `tag`               varchar(128)  null,
    `ca_file`           varchar(1024) null,
    `server_name`       varchar(255)  null,
    `max_line_bytes`    int           not null default 4096,
    `max_queue_events`  int           not null default 10000,
    `timeout`           varchar(20)   not null default '10s',
    `retry_attempts`    int           not null default 3,

    unique (`project_id`, `name`),
    foreign key (`project_id`) references `project` (`id`) on delete cascade
){{if .Mysql}} default charset=utf8mb4{{end}};
