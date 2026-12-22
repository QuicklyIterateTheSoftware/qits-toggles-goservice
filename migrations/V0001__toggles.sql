-- A toggle row exists only because internal/declared names it: the reconcile at startup inserts a
-- new slug, keeps the rules of a known one, and deletes a slug that is no longer declared.

--   declared_default   the value of the one STATIC rule a new toggle starts with.
--   version            moves on every change of the rules; a change names the version it read.
create table toggle (
    slug              text        primary key,
    type              text        not null check (type in ('BOOLEAN')),
    description       text        not null,
    declared_default  boolean     not null,
    first_declared_at timestamptz not null,
    version           bigint      not null
);

-- The ordered rules: the first that matches answers its value.
--   USER    the subject is in user_subjects.
--   TIME    now is at or after after_instant.
--   STATIC  always. Exactly one per toggle, always last.
create table toggle_rule (
    slug          text        not null references toggle (slug) on delete cascade,
    position      integer     not null check (position >= 0),
    kind          text        not null check (kind in ('USER', 'TIME', 'STATIC')),
    value         boolean     not null,
    user_subjects text[],
    after_instant timestamptz,
    primary key (slug, position),
    check (kind <> 'USER' or coalesce(cardinality(user_subjects), 0) > 0),
    check (kind <> 'TIME' or after_instant is not null)
);

-- The first answer for a toggle in one call chain. Every later call of the chain gets the same one.
create table toggle_freeze (
    slug            text        not null references toggle (slug) on delete cascade,
    origin_trace_id text        not null,
    value           boolean     not null,
    frozen_at       timestamptz not null,
    primary key (slug, origin_trace_id)
);

create index toggle_freeze_frozen_at on toggle_freeze (frozen_at);

-- Written by the retirement run.
--   last_used_at    the last run that saw a deployed pact read the toggle; null while none has.
--   removal_ticket  the "remove toggle" ticket, by qualified id or entity id; null while none.
create table toggle_usage (
    slug           text        primary key references toggle (slug) on delete cascade,
    last_used_at   timestamptz,
    removal_ticket text
);
