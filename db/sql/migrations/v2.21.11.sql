-- Additional SSH keys of an inventory, one row per key beyond the primary
-- project__inventory.ssh_key_id. The effective key list of a task is the
-- primary key first, then these rows ordered by sort_order; all of them are
-- loaded into the task's SSH agent so one inventory can reach host groups
-- that trust different keys. sort_order is the position the user gave the
-- key, so the offer order of the agent is deterministic.
create table `project__inventory_ssh_key`
(
    `inventory_id`  int not null,
    `access_key_id` int not null,
    `sort_order`    int not null,

    primary key (`inventory_id`, `access_key_id`),
    foreign key (`inventory_id`) references `project__inventory` (`id`) on delete cascade,
    foreign key (`access_key_id`) references `access_key` (`id`)
){{if .Mysql}} default charset=utf8mb4{{end}};

-- The referrers of an access key look up the inventories using it.
create index `project__inventory_ssh_key__access_key_id` on `project__inventory_ssh_key` (`access_key_id`);
