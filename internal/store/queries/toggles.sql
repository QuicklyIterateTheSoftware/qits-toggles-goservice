-- name: LockReconcile :exec
SELECT pg_advisory_xact_lock(hashtext('qits-toggles-reconcile'));

-- name: ListSlugs :many
SELECT slug FROM toggle ORDER BY slug;

-- name: InsertToggle :exec
INSERT INTO toggle (slug, type, description, declared_default, first_declared_at, version)
VALUES ($1, 'BOOLEAN', $2, $3, now(), 0);

-- name: UpdateDeclaration :exec
UPDATE toggle SET description = $2, declared_default = $3 WHERE slug = $1;

-- name: DeleteToggle :exec
DELETE FROM toggle WHERE slug = $1;

-- name: ListToggles :many
-- One row per rule, so one statement reads versions and rules that belong together.
-- Without a slug: every toggle.
SELECT t.slug, t.type, t.description, t.declared_default, t.first_declared_at, t.version,
       u.last_used_at, u.removal_ticket,
       r.kind, r.value, r.user_subjects, r.after_instant
FROM toggle t
JOIN toggle_rule r ON r.slug = t.slug
LEFT JOIN toggle_usage u ON u.slug = t.slug
WHERE sqlc.narg(slug)::text IS NULL OR t.slug = sqlc.narg(slug)
ORDER BY t.slug, r.position;

-- name: MoveVersion :execrows
UPDATE toggle SET version = version + 1 WHERE slug = $1 AND version = $2;

-- name: ToggleExists :one
SELECT EXISTS (SELECT 1 FROM toggle WHERE slug = $1);

-- name: DeleteRules :exec
DELETE FROM toggle_rule WHERE slug = $1;

-- name: InsertRule :exec
INSERT INTO toggle_rule (slug, position, kind, value, user_subjects, after_instant)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ReadForEvaluation :many
-- The rules, and on each row the chain's frozen answer if it has one.
SELECT r.kind, r.value, r.user_subjects, r.after_instant, f.value AS frozen
FROM toggle_rule r
LEFT JOIN toggle_freeze f ON f.slug = r.slug AND f.origin_trace_id = $2
WHERE r.slug = $1
ORDER BY r.position;

-- name: Freeze :one
-- Answers the row that stands: ours, or the one another call of the chain wrote first. The
-- DO UPDATE changes nothing; it is what makes RETURNING give that other row.
INSERT INTO toggle_freeze (slug, origin_trace_id, value, frozen_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (slug, origin_trace_id) DO UPDATE SET value = toggle_freeze.value
RETURNING value;

-- name: PurgeFreezes :execrows
DELETE FROM toggle_freeze WHERE frozen_at < $1;

-- name: MarkUsed :exec
INSERT INTO toggle_usage (slug, last_used_at)
SELECT t.slug, sqlc.arg(at)::timestamptz FROM toggle t WHERE t.slug = ANY(sqlc.arg(slugs)::text[])
ON CONFLICT (slug) DO UPDATE SET last_used_at = excluded.last_used_at;

-- name: SetRemovalTicket :exec
INSERT INTO toggle_usage (slug, removal_ticket)
SELECT t.slug, sqlc.narg(ticket)::text FROM toggle t WHERE t.slug = sqlc.arg(slug)
ON CONFLICT (slug) DO UPDATE SET removal_ticket = excluded.removal_ticket;

-- name: Announce :exec
INSERT INTO toggle_announcement (slug, version, change, changed_at)
VALUES (sqlc.arg(slug), sqlc.narg(version), sqlc.arg(change), sqlc.arg(changed_at));

-- name: OldestAnnouncement :many
-- None or one row.
SELECT id, slug, version, change, changed_at FROM toggle_announcement ORDER BY position LIMIT 1;

-- name: DeleteAnnouncement :exec
DELETE FROM toggle_announcement WHERE id = $1;

-- name: LockTimeMark :one
-- Instances that announce at once do it one after the other.
SELECT announced_until FROM toggle_time_mark FOR UPDATE;

-- name: MoveTimeMark :exec
UPDATE toggle_time_mark SET announced_until = $1;

-- name: AnnounceMoments :execrows
-- One announcement for each toggle with a TIME rule whose instant is in (after, until].
INSERT INTO toggle_announcement (slug, version, change, changed_at)
SELECT t.slug, t.version, 'TIME', max(r.after_instant)::timestamptz
FROM toggle t
JOIN toggle_rule r ON r.slug = t.slug
WHERE r.kind = 'TIME' AND r.after_instant > sqlc.arg(after)::timestamptz AND r.after_instant <= sqlc.arg(until)::timestamptz
GROUP BY t.slug, t.version
ORDER BY max(r.after_instant), t.slug;

-- name: NextMoment :many
-- The next instant of a TIME rule, none or one row.
SELECT after_instant::timestamptz AS moment FROM toggle_rule
WHERE kind = 'TIME' AND after_instant > sqlc.arg(after)::timestamptz
ORDER BY after_instant LIMIT 1;
