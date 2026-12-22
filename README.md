# qits-toggles-goservice

The platform's feature toggles in Go, a port of the Java service qits-toggles-service. It runs
beside it at `https://toggles-go.qits.<domain>/toggles` until it takes over `toggles.qits.<domain>`
(see "Taking the host over").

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

## Taking the host over (qits-4661)

Change no rule and declare no toggle from step 1 until the host has moved.

1. **Copy the rules.** Compare `qits toggles list -o json` with the same command and
   `--toggles-url https://toggles-go.qits.<domain>`. Where the rules differ, send them with
   `qits toggles set-rules <slug>`, with the version this service names. Slugs, descriptions,
   defaults and rules must then be equal; `version` may differ. On 2026-12-22 there was one
   toggle, `toggles-smoke`, and its rule was its default: nothing to copy.
2. **Carry over what no API sets**, with a migration `V0002`: `toggle.first_declared_at`, and
   `last_used_at` and `removal_ticket` in `toggle_usage`. Write it as `UPDATE` and
   `INSERT ... SELECT ... FROM toggle`, so that it does nothing in an empty database. Without it, the
   gc files a second removal ticket for `toggles-smoke` after three days: qits-2838 was closed
   as "won't do".
3. **Claim the host here**: `host: toggles` and `takes_host_from: qits-toggles` in
   `.config/qits/deployments.yml`. Release. Nothing moves yet: while both applications claim the
   name, qits-dns answers the first by application name, and that is the Java one.
4. **Let the Java service go**: `host: toggles-java` in its `deployments.yml`. Release. Do not
   just delete the line: without it the deployer derives `toggles` from the application's name.
5. **Check**: `qits toggles list`, one read of `toggles-smoke`, and a dry run of the gc.

To go back, give the Java service `host: toggles` again. It keeps its database.

### What a caller sees during the switch

- **After step 4, for some seconds, errors.** The DNS answer lives 10 s. Until a caller asks again
  it reaches the Java service, which answers 421 over TLS because the name is no longer its own.
- **Clients do not keep a last known value.** The Go client keeps an answer for 5 s and only for the
  same call chain. After that `Bool` returns the error and `BoolOr` the fallback its caller
  named. On 2026-12-22 no deployed service read a toggle: the deployed pacts are the landing app's and
  the CLI's on the configuration, and the orchestrator's on the retirement run. Check again with
  `qits artifacts fetch deployed-pacts --provider qits-toggles-service --out <dir>`.
- **A chain that crosses the switch** is decided anew. With equal rules it gets the same answer,
  unless a TIME rule became true in between.

### After the Java service (qits-4662)

Remove `takes_host_from`, and let `.config/qits/release.yml` take over the names `qits-toggles`
(`contracts.application`) and `@apidocs/qits-toggles`. `contracts.provider` stays
`qits-toggles-service` as long as pacts name it: the library's `contracts.TogglesPact` writes it, and
the retirement run asks for it. A test holds the two equal.

## Build and test

```bash
sqlc generate     # after a change in migrations/ or internal/store/queries/
go vet ./...
gotestsum --junitfile .qits-reports/go-root.xml -- -coverprofile=.qits-reports/go-cover.out ./...
```

`internal/contracts` replays the golden masters recorded from the Java service, verifies the pacts
of every deployed consumer, and holds the OpenAPI document and its roles to the code. It needs the
`qits` CLI, signed in. Rewrite generated files with `QITS_GOLDEN_UPDATE=true`.
