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
- **No events.** The service publishes and consumes none.

`docs/openapi.yml` describes the five operations, who may call them, and the `qits toggles`
commands that are generated from it.
`internal/apigen`, the types and routes of the service, is generated from it too (qits-4859): commit
it with the document. The release refuses stale code, and any route registered by hand that
`openapigen.yaml` does not name with a reason.

## Reading a toggle

Go services use the `toggles` package of qits-integrations-golib. A consumer declares a pact on
`GET /toggles/api/toggle/<slug>/boolean` (state `toggle <slug> is declared`): that is how the
retirement run knows that the toggle is used.

A read takes one statement for a chain that has its answer and two for a new one. While Postgres is
away, a call waits for it for up to half a minute, as in the Java service, and then answers 500. A caller
that gives up earlier (the Go client after 2 s) ends the wait.

## Retiring a toggle

qits-orchestrator's nightly gc calls `POST /toggles/api/retirement/runs`. The run asks
qits-maintenance which toggles the deployed pacts read. One that none has read for three days gets a
maintenance ticket "remove toggle `<slug>`" in qits-projects. A ticket that somebody closed is not
filed again; one whose toggle is used again is dropped. When qits-maintenance does not answer, the
run answers 502 and decides nothing.

## Settings

| Variable | Default |
| --- | --- |
| `QITS_TOGGLES_FREEZE_TTL` | `1h`, how long a chain keeps its answer |
| `QITS_TOGGLES_RETIRE_AFTER` | `72h` |
| `QITS_TOGGLES_RETIRE_PROJECT` | `qits`, where the tickets go |
| `QITS_TOGGLES_MAINTENANCE_URL` | `https://maintenance.qits.<domain>/maintenance` |
| `QITS_TOGGLES_PROJECTS_URL` | `https://projects.qits.<domain>/projects` |

Durations are Go's (`72h`); `3d` and `P3D`, which the Java service took, are refused.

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
