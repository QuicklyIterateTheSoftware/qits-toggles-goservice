-- What the Java service knew about the one toggle it had and no API sets (qits-4661). Without the
-- ticket the retirement run would file a second one: qits-2838 was closed as "won't do".
-- Does nothing in an empty database.
update toggle set first_declared_at = '2026-11-26T15:06:51.381270Z' where slug = 'toggles-smoke';

insert into toggle_usage (slug, last_used_at, removal_ticket)
select slug, null, 'qits-2838' from toggle where slug = 'toggles-smoke'
on conflict (slug) do update set removal_ticket = coalesce(toggle_usage.removal_ticket, excluded.removal_ticket);
