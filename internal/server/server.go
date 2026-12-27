// Package server is the HTTP API under /toggles.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/apicall"
	"qits.wohlben.eu/qits-integrations-golib/apidocs"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-integrations-golib/httpx"
	"qits.wohlben.eu/qits-toggles-goservice/docs"
	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
	"qits.wohlben.eu/qits-toggles-goservice/internal/retirement"
	"qits.wohlben.eu/qits-toggles-goservice/internal/rules"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
)

// maxBody bounds a rules change.
const maxBody = 10 << 20

// Deps are what the API works with.
type Deps struct {
	Auth       *auth.Validator
	Store      *store.Store
	Retirement *retirement.Run
	Probes     *health.Registry
	Log        *slog.Logger
}

// Mux takes the routes: *http.ServeMux, or the recorder of the contract tests.
type Mux interface {
	Handle(pattern string, handler http.Handler)
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// New is the whole API.
func New(d Deps) http.Handler {
	mux := http.NewServeMux()
	Register(mux, d)
	return httpx.Middleware(mux)
}

// Register puts every route on mux. There is none that creates or deletes a toggle: a toggle
// exists by its declaration in internal/declared.
func Register(mux Mux, d Deps) {
	q := http.NewServeMux()
	d.Probes.Register(q)
	q.Handle("GET /q/openapi", apidocs.Handler(docs.OpenAPI))
	mux.Handle("/toggles/q/", http.StripPrefix("/toggles", q))

	apigen.RegisterEvaluation(mux, d, d.admit, d.failed, wire)
	apigen.RegisterToggles(mux, d, d.admit, d.failed, wire)
	apigen.RegisterRetirement(mux, d, d.admit, d.failed, wire)
}

// wire is how callers know this service: text after a rules change's body is left unread.
var wire = apicall.Options{TextAfterBody: true, ShortBooleans: true}

// roles are who may call an operation, beside qits:system, which may call everything. None is any
// signed-in caller.
var roles = map[apicall.Operation][]string{
	apigen.OpGetToggleBoolean:    {},
	apigen.OpGetToggles:          {},
	apigen.OpGetToggle:           {},
	apigen.OpPutToggleRules:      {"qits:admin", "qits:admin-agent", "qits:desk-admin"},
	apigen.OpRunToggleRetirement: {"qits:system"},
}

// admit is the gate of the operations. A refused caller gets a 403 with no body, as the Java
// service answered and its golden masters say.
func (d Deps) admit(op apicall.Operation, next http.Handler) http.Handler {
	admitted, ok := roles[op]
	if !ok {
		panic("server: the operation " + op.ID + " has no roles")
	}
	return d.Auth.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := auth.ClaimsFrom(r.Context())
		if len(admitted) > 0 && !claims.HasRole(auth.RoleSystem) && !slices.ContainsFunc(admitted, claims.HasRole) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// GetToggleBoolean answers for the request's call chain. httpx and auth have settled who that is:
// only a plain service client may name the chain and whom it acts for; anyone else speaks for
// itself.
func (d Deps) GetToggleBoolean(ctx context.Context, call apigen.GetToggleBooleanCall) (none apigen.GetToggleBooleanAnswer, _ error) {
	slug, chain := call.Slug(), httpx.From(ctx)
	subject := chain.OnBehalfOf
	if subject == "" {
		subject = auth.ClaimsFrom(ctx).Subject
	}
	value, err := d.Store.Evaluate(ctx, slug, chain.OriginTraceID, func(list []rules.Rule) (bool, error) {
		return rules.Decide(list, subject, time.Now())
	})
	if errors.Is(err, store.ErrUnknown) {
		return apigen.GetToggleBoolean400(undeclared(slug)), nil
	}
	if err != nil {
		return none, err
	}
	return apigen.GetToggleBoolean200(value), nil
}

// GetToggles is every declared toggle.
func (d Deps) GetToggles(ctx context.Context, _ apigen.GetTogglesCall) (none apigen.GetTogglesAnswer, _ error) {
	toggles, err := d.Store.List(ctx)
	if err != nil {
		return none, err
	}
	return apigen.GetToggles200(each(toggles, viewOf)), nil
}

// GetToggle is one declared toggle.
func (d Deps) GetToggle(ctx context.Context, call apigen.GetToggleCall) (none apigen.GetToggleAnswer, _ error) {
	toggle, err := d.Store.Find(ctx, call.Slug())
	if errors.Is(err, store.ErrUnknown) {
		return apigen.GetToggle404(undeclared(call.Slug())), nil
	}
	if err != nil {
		return none, err
	}
	return apigen.GetToggle200(viewOf(toggle)), nil
}

// PutToggleRules replaces a toggle's rules.
func (d Deps) PutToggleRules(ctx context.Context, call apigen.PutToggleRulesCall) (none apigen.PutToggleRulesAnswer, _ error) {
	if sent := call.ContentType(); sent != "" {
		if media, _, err := mime.ParseMediaType(sent); err != nil || media != "application/json" {
			return apigen.PutToggleRules415(problem("the body must be application/json")), nil
		}
	}
	body, err := call.Body(maxBody)
	if err != nil {
		if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
			return apigen.PutToggleRules413(problem("the body is too large")), nil
		}
		return apigen.PutToggleRules400(problem("the body is no rules change: " + typesAsTheyWere.Replace(err.Error()))), nil
	}
	if body.Version == nil {
		return apigen.PutToggleRules400(problem("the body names no version")), nil
	}
	list, wrong := rules.Check(body.Rules)
	if wrong != nil {
		return apigen.PutToggleRules400(apigen.Problem{Error: wrong.Text, Position: wrong.Position}), nil
	}
	slug := call.Slug()
	err = d.Store.ReplaceRules(ctx, slug, *body.Version, list)
	var toggle store.Stored
	if err == nil {
		d.Log.Info("rules replaced", "toggle", slug, "version", *body.Version, "by", auth.ClaimsFrom(ctx).Subject, "rules", len(list))
		toggle, err = d.Store.Find(ctx, slug)
	}
	switch {
	case errors.Is(err, store.ErrUnknown):
		return apigen.PutToggleRules400(undeclared(slug)), nil
	case errors.Is(err, store.ErrStale):
		return apigen.PutToggleRules409(problem(fmt.Sprintf("the rules of '%s' changed since version %d was read; reload and try again", slug, *body.Version))), nil
	case err != nil:
		return none, err
	}
	return apigen.PutToggleRules200(viewOf(toggle)), nil
}

// RunToggleRetirement makes a retirement run.
func (d Deps) RunToggleRetirement(ctx context.Context, call apigen.RunToggleRetirementCall) (none apigen.RunToggleRetirementAnswer, _ error) {
	dryRun, err := call.DryRun()
	if err != nil {
		return apigen.RunToggleRetirement400(problem("dryRun is true or false")), nil
	}
	// A caller that hangs up does not stop the run: a ticket that was filed must be recorded.
	done, err := d.Retirement.Do(context.WithoutCancel(ctx), dryRun != nil && *dryRun)
	if errors.As(err, new(retirement.ReadFailed)) {
		return apigen.RunToggleRetirement502(problem(err.Error())), nil
	}
	if err != nil {
		return none, err
	}
	return apigen.RunToggleRetirement200(reportOf(done)), nil
}

func undeclared(slug string) apigen.Problem {
	return problem("no toggle is declared as '" + slug + "'")
}

func problem(text string) apigen.Problem { return apigen.Problem{Error: text, Position: nil} }

// failed is the body of a 500.
func (d Deps) failed(r *http.Request, err error) any {
	d.Log.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	return problem("internal error")
}
