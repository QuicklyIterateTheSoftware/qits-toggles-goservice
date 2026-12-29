# qits-toggles-goservice

The platform's feature toggles, at `https://toggles.qits.<domain>/toggles`. It replaced the Java
service qits-toggles-service (qits-4661).

- **Declared, never created.** Every toggle is an entry in `internal/declared/declared.go`. At
  startup a new one is created with one STATIC rule holding its default, a known one keeps its rules,
  and one that is no longer declared is deleted with its rules. No API call creates or deletes a
  toggle.
- **Rules.** An ordered list; the first that matches decides: USER (the subject is in a set), TIME
  (now is at or after an instant), STATIC (always; exactly one, last). A change replaces the whole
  list and names the version it read, else it is refused with 409.
- **One answer per call chain.** The first answer for a toggle and an origin trace id is stored and
  given to every later call of the chain for an hour, whatever the rules say by then. The subject is
  the user the chain acts for, else the caller. Only a plain service client may name the chain
  (`X-Qits-Origin-Trace-Id`) and its user (`X-Qits-On-Behalf-Of`); qits-integrations-golib decides that.
- **One event, `ToggleChanged`.** It says that a toggle's value can have changed, and never which
  value: that depends on who asks. See below. The service consumes no events.

`docs/openapi.yml` describes the five operations, who may call them, and the `qits toggles`
commands that are generated from it.
`internal/apigen`, the types and routes of the service, is generated from it too (qits-4859): commit
it with the document. The release refuses stale code, and any route registered by hand that
`openapigen.yaml` does not name with a reason.

## Reading a toggle

Go services use the `toggles` package of qits-integrations-golib. A consumer declares a pact on
`GET /toggles/api/toggle/<slug>/boolean` (state `toggle <slug> is declared`): that is how the
retirement run knows that the toggle is used.

A new toggle also needs its state `toggle <slug> is declared` in `golden-masters/index.json`, copied from the
one of `toggles-smoke`: the consumer's pact is built from it.

A USER rule compares texts, so a service that acts for no person can name something else there.
qits-workspaces asks `workspaces-fill-from-mirror` for `workspace-<number>`, and
`workspaces-tokens-without-project` for the kind of a token, such as `desk`.

`workspaces-agy-terms-accepted` is a setting, not a step of a rollout: with it the platform's owner accepts Antigravity's
terms. Nobody else switches it on, though the roles of the API would let others.

A read takes one statement for a chain that has its answer and two for a new one. While Postgres is
away, a call waits for it for up to half a minute, as in the Java service, and then answers 500. A caller
that gives up earlier (the Go client after 2 s) ends the wait.

## The event ToggleChanged

```json
{"slug": "toggles-smoke", "version": 3, "change": "TIME", "changedAt": "2026-12-25T08:00:00Z"}
```

| `change` | When |
| --- | --- |
| `CREATED` | a newly declared toggle was created at the start |
| `RULES` | its rules were replaced |
| `TIME` | the instant of one of its TIME rules came; `changedAt` is that instant |
| `DELETED` | it is no longer declared. `version` is absent |

qits-events keeps each for 30 days.

- **A consumer reads the value again, in a call chain of its own.** A chain that already has an
  answer keeps it. Events can repeat, and one of a restart comes late.
- **None is lost.** The row in `toggle_announcement` is written in the transaction of the change and
  deleted after the publish, which always uses the row's id. A failed one is tried again after 5 s,
  doubled up to 5 min.
- **TIME never comes early.** A timer runs to the next instant, and there is none without a TIME rule
  ahead. `toggle_time_mark` holds up to when all is announced, so an instant that passed while the
  service was down is announced at the start, and two instances announce it once.
- **An agent can wait for it:** `qits wait --event ToggleChanged --when "slug=new-ui" --work <id>`. The event
  carries no value, so read the toggle afterwards.

## Retiring a toggle

qits-orchestrator's gc calls `POST /toggles/api/retirement/runs`, each night and after deployments. The run asks
qits-maintenance which toggles the deployed pacts read, and qits-deployments for which ones a held
deployment waits. One that had neither use for three days gets a maintenance ticket "remove toggle
`<slug>`" in qits-projects. A ticket that somebody closed is not filed again; one whose toggle is
used again is dropped. When either of the two does not answer, the run answers 502 and decides
nothing.

The pact of qits-deployments-goservice does not count: that service reads whichever toggle a held
deployment waits for, so the one its pact names says nothing. Its answer to the run does.

## Settings

| Variable | Default |
| --- | --- |
| `QITS_TOGGLES_FREEZE_TTL` | `1h`, how long a chain keeps its answer |
| `QITS_TOGGLES_RETIRE_AFTER` | `72h` |
| `QITS_TOGGLES_RETIRE_PROJECT` | `qits`, where the tickets go |
| `QITS_TOGGLES_MAINTENANCE_URL` | `https://maintenance.qits.<domain>/maintenance` |
| `QITS_TOGGLES_DEPLOYMENTS_URL` | `https://deployments.qits.<domain>/deployments` |
| `QITS_TOGGLES_PROJECTS_URL` | `https://projects.qits.<domain>/projects` |

Durations are Go's (`72h`); `3d` and `P3D`, which the Java service took, are refused.

## Where it runs

`.config/qits/deployments.yml` says how it is deployed: one container of 256 MB that starts before the old one
stops, with its database. qits-deployments passes each release to nodes-control, which runs it as a service of the
platform's Docker swarm. To look at it:

    qits swarm services show --service dev-qits-toggles-goservice    # the version that runs, and its tasks
    qits deployments homes list                                      # its service at nodes-control
    qits nodes services results <service>                            # how each deployment ended

## Build and test

```bash
sqlc generate     # after a change in migrations/ or internal/store/queries/
go run qits.wohlben.eu/qits-integrations-golib/openapigen generate   # after a change in docs/openapi.yml
go vet ./...
gotestsum --junitfile .qits-reports/go-root.xml -- -coverprofile=.qits-reports/go-cover.out ./...
```

`internal/contracts` replays the golden masters recorded from the Java service, verifies the pacts
of every deployed consumer, and holds the OpenAPI document and its roles to the code. It needs the
`qits` CLI, signed in. Rewrite generated files with `QITS_GOLDEN_UPDATE=true`.
