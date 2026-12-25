-- Every change that can move a toggle's value is announced as the event ToggleChanged. A row is
-- written in the transaction of the change and deleted once the event is published. No foreign key:
-- a deleted toggle has no row.

--   id          the event's id, so a repeated publish is the same event.
--   position    the order of the events.
--   version     that of the rules; null when the toggle is deleted.
--   changed_at  when the value could change; for TIME the rule's instant.
create table toggle_announcement (
    id         uuid        primary key default gen_random_uuid(),
    position   bigint      not null generated always as identity unique,
    slug       text        not null,
    version    bigint,
    change     text        not null check (change in ('CREATED', 'RULES', 'TIME', 'DELETED')),
    changed_at timestamptz not null
);

-- One row: the instants of TIME rules up to announced_until are announced. Whoever announces locks it.
create table toggle_time_mark (
    only_row        boolean     primary key default true check (only_row),
    announced_until timestamptz not null
);

insert into toggle_time_mark (announced_until) values (now());
