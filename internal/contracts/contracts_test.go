// Package contracts_test holds the service to what it promises (docs/openapi.yml, golden-masters/,
// the deployed consumers' pacts) and to what it needs of others (pacts/).
package contracts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/pact-foundation/pact-go/v2/models"
	"github.com/pact-foundation/pact-go/v2/provider"

	certificatesgoldenmasters "qits.wohlben.eu/qits-certificates-golden-masters"
	deploymentsgoldenmasters "qits.wohlben.eu/qits-deployments-goservice-golden-masters"
	eventsgoldenmasters "qits.wohlben.eu/qits-events-golden-masters"
	"qits.wohlben.eu/qits-eventstream-golib"
	idpgoldenmasters "qits.wohlben.eu/qits-idp-golden-masters"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/contracts"
	"qits.wohlben.eu/qits-integrations-golib/entitydocs"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-integrations-golib/pgtest"
	"qits.wohlben.eu/qits-integrations-golib/tlscert"
	maintenancegoldenmasters "qits.wohlben.eu/qits-maintenance-golden-masters"
	projectsgoldenmasters "qits.wohlben.eu/qits-projects-goservice-golden-masters"

	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
	"qits.wohlben.eu/qits-toggles-goservice/internal/declared"
	"qits.wohlben.eu/qits-toggles-goservice/internal/retirement"
	"qits.wohlben.eu/qits-toggles-goservice/internal/rules"
	"qits.wohlben.eu/qits-toggles-goservice/internal/server"
	"qits.wohlben.eu/qits-toggles-goservice/internal/testkit"
)

func TestMain(m *testing.M) {
	contracts.RoleFindingsFail = true
	testkit.Main(m)
}

// The callers of the golden masters. Their bearers are fixed texts, so that consumers can name them.
const (
	admin    = "Bearer contract-qits-admin"
	agent    = "Bearer contract-qits-agent"
	consumer = "Bearer contract-qits-consumer"
)

const smoke = "toggles-smoke"

// start runs the service behind a proxy that turns the callers' fixed bearers into real tokens.
func start(t *testing.T) (*testkit.Env, string) {
	t.Helper()
	env := testkit.Start(t)
	tokens := map[string]string{
		admin:    env.Idp.Mint(t, "00000000-0000-4000-8000-0000000000ad", "qits:admin"),
		agent:    env.Idp.Mint(t, "tok-project-agent-contract", "qits:agent"),
		consumer: env.Idp.Mint(t, "dev-qits-consumer", "clients/dev-qits-consumer", "qits:system"),
	}
	target, err := url.Parse(env.URL)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		if token, ok := tokens[r.In.Header.Get("Authorization")]; ok {
			r.Out.Header.Set("Authorization", "Bearer "+token)
		}
	}})
	t.Cleanup(srv.Close)
	return env, srv.URL
}

// states are the provider states of the golden masters: what each sets up, and its params.
func states(t *testing.T, env *testkit.Env) map[string]func() map[string]any {
	params := func(caller, slug string) map[string]any {
		return map[string]any{"authorization": caller, "slug": slug}
	}
	plain := func(caller, slug string) func() map[string]any {
		return func() map[string]any { return params(caller, slug) }
	}
	out := map[string]func() map[string]any{
		"a toggle is declared, asked by an admin":                plain(admin, smoke),
		"a toggle is declared, asked by an agent":                plain(agent, smoke),
		"a toggle is declared, sent malformed rules by an admin": plain(admin, smoke),
		"a toggle slug is not declared":                          plain(consumer, "no-such-toggle"),
		"a toggle has an open removal ticket, asked by an admin": func() map[string]any {
			env.Exec(t, "INSERT INTO toggle_usage VALUES ($1, '2026-01-04T00:00:00Z', 'qits-1')", smoke)
			return params(admin, smoke)
		},
		"a toggle's rules changed since an admin read them": func() map[string]any {
			if err := env.Store.ReplaceRules(context.Background(), smoke, 0, []rules.Rule{rules.Always(true)}); err != nil {
				t.Fatal(err)
			}
			return params(admin, smoke)
		},
		"a toggle no deployed pact has used for three days, asked by a service": func() map[string]any {
			env.Exec(t, "UPDATE toggle SET first_declared_at = now() - interval '4 days'")
			return params(consumer, smoke)
		},
		"a toggle whose removal ticket was closed, asked by a service": func() map[string]any {
			env.Exec(t, "UPDATE toggle SET first_declared_at = now() - interval '4 days'")
			env.Exec(t, "INSERT INTO toggle_usage VALUES ($1, NULL, 'qits-1')", smoke)
			env.Peers.SetTicket("qits-1", "DONE")
			return params(consumer, smoke)
		},
	}
	// One per declared toggle, so that a consumer's pact names the slug it reads.
	for _, d := range declared.Toggles {
		out["toggle "+d.Slug+" is declared"] = plain(consumer, d.Slug)
	}
	return out
}

func setUp(env *testkit.Env) func(*testing.T, string) map[string]any {
	return func(t *testing.T, state string) map[string]any {
		t.Helper()
		enter, ok := states(t, env)[state]
		if !ok {
			t.Fatalf("no provider state %q", state)
		}
		env.Reset(t)
		return enter()
	}
}

func TestOpenAPI(t *testing.T) {
	contracts.CheckOpenAPI(t, contracts.OpenAPIOptions{Register: func(mux contracts.Mux) {
		server.Register(mux, server.Deps{Auth: &auth.Validator{}, Probes: &health.Registry{}})
	}})
}

// golden is how the golden masters are recorded, and how the pacts on the event are verified. The
// announcer does not run beside it: each look at the events publishes first what is announced.
func golden(t *testing.T, env *testkit.Env, url string) contracts.GoldenOptions {
	return contracts.GoldenOptions{
		BaseURL: url,
		Setup:   setUp(env),
		PublishedEvents: func() []contracts.PublishedEvent {
			var out []contracts.PublishedEvent
			for _, e := range env.Published(t) {
				out = append(out, contracts.PublishedEvent{Name: e.Name, Payload: json.RawMessage(e.Payload)})
			}
			return out
		},
		Scenarios: scenarios(t, env),
	}
}

// scenarios are the changes no request makes. That of the rules is the event of putToggleRules.
func scenarios(t *testing.T, env *testkit.Env) []contracts.EventScenario {
	none, one := []declared.Toggle{}, declared.Toggles[:1] // one toggle, one event
	scenario := func(name string, before, change func(context.Context) error) contracts.EventScenario {
		return contracts.EventScenario{Name: name, Run: func(ctx context.Context) error {
			env.Reset(t)
			if err := before(ctx); err != nil {
				return err
			}
			env.Published(t)
			return change(ctx)
		}}
	}
	reconcile := func(toggles []declared.Toggle) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := env.Store.Reconcile(ctx, toggles)
			return err
		}
	}
	instant := time.Now().Add(time.Hour)
	return []contracts.EventScenario{
		scenario("a-toggle-is-created", reconcile(none), reconcile(one)),
		scenario("a-toggle-is-deleted", reconcile(one), reconcile(none)),
		scenario("a-time-rule-reaches-its-instant", func(ctx context.Context) error {
			return env.Store.ReplaceRules(ctx, smoke, 0, []rules.Rule{
				{Kind: apigen.RuleKindTime, Value: true, AfterInstant: &instant}, rules.Always(false),
			})
		}, func(ctx context.Context) error {
			env.Store.Now = func() time.Time { return instant }
			defer func() { env.Store.Now = time.Now }()
			_, _, err := env.Store.AnnounceMoments(ctx)
			return err
		}),
	}
}

// TestGoldenMasters replays the recordings of the service.
func TestGoldenMasters(t *testing.T) {
	env, url := start(t)
	contracts.CheckGoldenMasters(t, golden(t, env, url))
}

// TestScenariosRunTwice: two deployed versions of a consumer run a scenario twice in one
// TestConsumerPacts (qits-5322).
func TestScenariosRunTwice(t *testing.T) {
	env, url := start(t)
	options := golden(t, env, url)
	for _, s := range options.Scenarios {
		t.Run(s.Name, func(t *testing.T) {
			run := func() (names []string) {
				options.PublishedEvents()
				if err := s.Run(t.Context()); err != nil {
					t.Fatal(err)
				}
				for _, e := range options.PublishedEvents() {
					names = append(names, e.Name)
				}
				return names
			}
			first := run()
			if len(first) == 0 {
				t.Fatal("published nothing")
			}
			if second := run(); !slices.Equal(first, second) {
				t.Fatalf("published %q, then %q", first, second)
			}
		})
	}
}

func TestRoles(t *testing.T) {
	env, url := start(t)
	contracts.CheckRoles(t, contracts.RolesOptions{
		Golden: contracts.GoldenOptions{BaseURL: url, Setup: setUp(env)},
		Authorization: func(t *testing.T, roles ...string) string {
			return "Bearer " + env.Idp.Mint(t, "caller", roles...)
		},
	})
}

// TestConsumerPacts verifies the pacts of every deployed consumer.
func TestConsumerPacts(t *testing.T) {
	env, url := start(t)
	enter := setUp(env)
	handlers := models.StateHandlers{}
	for state := range states(t, env) {
		handlers[state] = func(entering bool, _ models.ProviderState) (models.ProviderStateResponse, error) {
			if !entering {
				return nil, nil
			}
			return enter(t, state), nil
		}
	}
	dir := os.Getenv(contracts.DeployedPactsDirEnv)
	if dir == "" {
		dir = contracts.FetchDeployedPacts(t, retirement.Provider)
	}
	contracts.Verify(t, contracts.Options{
		Provider: retirement.Provider, DeployedPactsDir: dir,
		Required: true,
		Golden:   golden(t, env, url),
		Request:  provider.VerifyRequest{ProviderBaseURL: url, StateHandlers: handlers},
	})
}

// TestTheRunAsksForTheNameConsumersUse: a run that asked qits-maintenance about another name than
// the pacts are written against would see no use of any toggle.
func TestTheRunAsksForTheNameConsumersUse(t *testing.T) {
	d, err := contracts.ReadDeclaration(contracts.RepositoryRoot("."))
	if err != nil {
		t.Fatal(err)
	}
	if d.Provider != retirement.Provider {
		t.Fatalf("release.yml names provider %s, the retirement run asks about %s", d.Provider, retirement.Provider)
	}
}

func ownPacts(t *testing.T) []contracts.ConsumerPact {
	t.Helper()
	const consumer = "qits-toggles-goservice"
	run := contracts.OnOperation("runToggleRetirement")
	maintenance := contracts.MustReadGoldenMasters(t, maintenancegoldenmasters.FS, "qits-maintenance-service")
	deployments := contracts.MustReadGoldenMasters(t, deploymentsgoldenmasters.FS, "qits-deployments-goservice")
	projects := contracts.MustReadGoldenMasters(t, projectsgoldenmasters.FS, "qits-projects-goservice")
	client := func(base string) *retirement.Client {
		return &retirement.Client{
			HTTP: http.DefaultClient, Maintenance: base + "/maintenance", Projects: base + "/projects", Deployments: base + "/deployments",
		}
	}
	row := func(state, operation string, consumes []string, call func(context.Context, *retirement.Client, contracts.Operation) error) contracts.GoldenRow {
		return contracts.GoldenRow{
			Trigger: run, State: state, OperationID: operation, Consumes: consumes,
			Client: "internal/retirement.Client.send",
			Call: func(ctx context.Context, base string, op contracts.Operation) error {
				return call(ctx, client(base), op)
			},
		}
	}

	read := row("a provider whose deployed consumers call it", "listDeployedPactInteractions",
		[]string{"pacts[].consumerRepository", "pacts[].interactions[].path", "pacts[].interactions[].operationId"},
		func(ctx context.Context, c *retirement.Client, op contracts.Operation) error {
			got, err := c.Interactions(ctx, op.Params["provider"])
			if err == nil && (len(got) != 1 || got[0].Consumer == "" || got[0].Path == "" || got[0].OperationID == "") {
				err = fmt.Errorf("read %+v", got)
			}
			return err
		})
	read.AnyLength = []string{"pacts", "pacts[].interactions"}

	waitedFor := func(state, variant string, want int, consumes ...string) contracts.GoldenRow {
		r := row(state, "listToggleClaims", consumes,
			func(ctx context.Context, c *retirement.Client, _ contracts.Operation) error {
				got, err := c.WaitedFor(ctx)
				if err == nil && len(got) != want {
					err = fmt.Errorf("read %q", got)
				}
				return err
			})
		r.Variant = variant
		return r
	}

	return contracts.Merge(t,
		contracts.IdpPact(t, idpgoldenmasters.FS, contracts.IdpCalls{
			Discover: auth.PactDiscover, JWKS: auth.PactJWKS, Mint: auth.PactMint, Grant: auth.PactGrant,
			IntrospectToken: auth.PactIntrospectToken, IntrospectSession: auth.PactIntrospectSession,
		}),
		contracts.CertificatesPact(t, certificatesgoldenmasters.FS, contracts.CertificatesCalls{Fetch: tlscert.PactFetch}),
		// It publishes and listens to nothing, so there is no catch-up to read.
		contracts.EventsPact(t, eventsgoldenmasters.FS, contracts.EventsCalls{Publish: eventstream.PactPublish, Body: eventstream.PactEventBody}),
		maintenance.Pact(t, consumer, nil, read),
		deployments.Pact(t, consumer, nil,
			waitedFor("a toggle a held deployment waits for", "one waits", 1, "claims[].slug"),
			// A list that is absent fails the run, so an empty one has to be there.
			waitedFor("no held deployment waits for a toggle", "none waits", 0, "claims"),
		),
		projects.Pact(t, consumer, nil,
			row("a project exists", "createWork", []string{"qualifiedId"},
				func(ctx context.Context, c *retirement.Client, op contracts.Operation) error {
					var sent struct{ Title, Impetus, Description string }
					if err := json.Unmarshal(op.Body, &sent); err != nil {
						return err
					}
					id, err := c.File(ctx, op.Params["projectId"], sent.Title, sent.Impetus, sent.Description)
					if err == nil && id == "" {
						err = fmt.Errorf("no ticket id")
					}
					return err
				}),
			row("a maintenance ticket in detail", "getWork", []string{"status"},
				func(ctx context.Context, c *retirement.Client, op contracts.Operation) error {
					status, err := c.Status(ctx, op.Params["qualifiedId"])
					if err == nil && status != "REPORTED" {
						err = fmt.Errorf("status %q", status)
					}
					return err
				}),
			row("a ticket with a comment", "addWorkComment", nil,
				func(ctx context.Context, c *retirement.Client, op contracts.Operation) error {
					var sent struct{ Body string }
					if err := json.Unmarshal(op.Body, &sent); err != nil {
						return err
					}
					return c.Comment(ctx, op.Params["qualifiedId"], sent.Body)
				}),
			row("a maintenance ticket in detail", "setWorkStatus", nil,
				func(ctx context.Context, c *retirement.Client, op contracts.Operation) error {
					return c.Drop(ctx, op.Params["qualifiedId"])
				}),
		),
	)
}

func TestOwnPacts(t *testing.T) {
	for _, p := range ownPacts(t) {
		p.Run(t)
	}
}

func TestEveryCallHasAPact(t *testing.T) {
	contracts.Guard(t, contracts.GuardOptions{Pacts: ownPacts(t)})
}

func entityDocs(t *testing.T) entitydocs.Options {
	views := entitydocs.Domain("getToggle", "getToggles", "putToggleRules")
	return entitydocs.Options{
		DSN:   pgtest.DSN(t),
		Units: []entitydocs.Unit{{Name: "toggles", Schema: "migrations"}},
		Tables: map[string]entitydocs.Marking{
			"toggle":              views,
			"toggle_rule":         views,
			"toggle_usage":        views,
			"toggle_freeze":       entitydocs.Technical("a call chain's first answer, kept for an hour"),
			"toggle_announcement": entitydocs.Technical("a ToggleChanged event that is not published yet"),
			"toggle_time_mark":    entitydocs.Technical("up to when the instants of TIME rules are announced"),
		},
	}
}

func TestEntityDiagram(t *testing.T) { entitydocs.CheckDiagrams(t, entityDocs(t)) }

func TestEntityExposure(t *testing.T) { entitydocs.CheckExposure(t, entityDocs(t)) }
