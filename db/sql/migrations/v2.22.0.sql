-- The inventories a template permits its tasks to run with. An absent row for a
-- template means the restriction is not configured: every inventory of the
-- project stays selectable, so templates created before this feature need no
-- backfill. The composite primary key keeps one row per (template, inventory);
-- all three foreign keys cascade, so deleting a project, template or inventory
-- removes the matching rows instead of stranding an id the validation would
-- reject.
create table `project__template_inventory`
(
    `project_id`   int not null,
    `template_id`  int not null,
    `inventory_id` int not null,
    primary key (`template_id`, `inventory_id`),
    foreign key (`project_id`) references `project` (`id`) on delete cascade,
    foreign key (`template_id`) references `project__template` (`id`) on delete cascade,
    foreign key (`inventory_id`) references `project__inventory` (`id`) on delete cascade
);

create index `project__template_inventory__project_id` on `project__template_inventory` (`project_id`);
