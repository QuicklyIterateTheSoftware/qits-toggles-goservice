// Package server is the HTTP API under /toggles.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/apidocs"
	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-integrations-golib/httpx"
	"qits.wohlben.eu/qits-toggles-goservice/docs"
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

	mux.Handle("GET /toggles/api/toggle/{slug}/boolean", d.admit(d.evaluate))
	mux.Handle("GET /toggles/api/toggles", d.admit(d.list))
	mux.Handle("GET /toggles/api/toggles/{slug}", d.admit(d.show))
	mux.Handle("PUT /toggles/api/toggles/{slug}/rules", d.admit(d.replaceRules, "qits:admin", "qits:desk-admin"))
	mux.Handle("POST /toggles/api/retirement/runs", d.admit(d.retire, "qits:system"))
}

// admit lets a signed-in caller with one of roles in, or any signed-in caller without roles.
// qits:system may call everything. A refused caller gets a 403 with no body, as the Java service
// answered and its golden masters say.
func (d Deps) admit(h http.HandlerFunc, roles ...string) http.Handler {
	return d.Auth.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := auth.ClaimsFrom(r.Context())
		if len(roles) > 0 && !claims.HasRole(auth.RoleSystem) && !slices.ContainsFunc(roles, claims.HasRole) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		h(w, r)
	}))
}

// evaluate answers for the request's call chain. httpx and auth have settled who that is: only a
// plain service client may name the chain and whom it acts for; anyone else speaks for itself.
func (d Deps) evaluate(w http.ResponseWriter, r *http.Request) {
	slug, chain := r.PathValue("slug"), httpx.From(r.Context())
	subject := chain.OnBehalfOf
	if subject == "" {
		subject = auth.ClaimsFrom(r.Context()).Subject
	}
	value, err := d.Store.Evaluate(r.Context(), slug, chain.OriginTraceID, func(list []rules.Rule) (bool, error) {
		return rules.Decide(list, subject, time.Now())
	})
	switch {
	case errors.Is(err, store.ErrUnknown):
		refuse(w, http.StatusBadRequest, undeclared(slug))
	case err != nil:
		d.fail(w, r, err)
	default:
		answer(w, http.StatusOK, value)
	}
}

func (d Deps) list(w http.ResponseWriter, r *http.Request) {
	toggles, err := d.Store.List(r.Context())
	if err != nil {
		d.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, each(toggles, viewOf))
}

func (d Deps) show(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	toggle, err := d.Store.Find(r.Context(), slug)
	switch {
	case errors.Is(err, store.ErrUnknown):
		refuse(w, http.StatusNotFound, undeclared(slug))
	case err != nil:
		d.fail(w, r, err)
	default:
		answer(w, http.StatusOK, viewOf(toggle))
	}
}

func (d Deps) replaceRules(w http.ResponseWriter, r *http.Request) {
	if sent := r.Header.Get("Content-Type"); sent != "" {
		if media, _, err := mime.ParseMediaType(sent); err != nil || media != "application/json" {
			refuse(w, http.StatusUnsupportedMediaType, "the body must be application/json")
			return
		}
	}
	var body rulesReplace
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body); err != nil {
		if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
			refuse(w, http.StatusRequestEntityTooLarge, "the body is too large")
			return
		}
		refuse(w, http.StatusBadRequest, "the body is no rules change: "+err.Error())
		return
	}
	if body.Version == nil {
		refuse(w, http.StatusBadRequest, "the body names no version")
		return
	}
	list, wrong := rules.Check(body.Rules)
	if wrong != nil {
		answer(w, http.StatusBadRequest, problem{wrong.Text, wrong.Position})
		return
	}
	slug := r.PathValue("slug")
	err := d.Store.ReplaceRules(r.Context(), slug, *body.Version, list)
	var toggle store.Stored
	if err == nil {
		d.Log.Info("rules replaced", "toggle", slug, "version", *body.Version, "by", auth.ClaimsFrom(r.Context()).Subject, "rules", len(list))
		toggle, err = d.Store.Find(r.Context(), slug)
	}
	switch {
	case errors.Is(err, store.ErrUnknown):
		refuse(w, http.StatusBadRequest, undeclared(slug))
	case errors.Is(err, store.ErrStale):
		refuse(w, http.StatusConflict, fmt.Sprintf("the rules of '%s' changed since version %d was read; reload and try again", slug, *body.Version))
	case err != nil:
		d.fail(w, r, err)
	default:
		answer(w, http.StatusOK, viewOf(toggle))
	}
}

func (d Deps) retire(w http.ResponseWriter, r *http.Request) {
	dryRun := false
	if r.URL.Query().Has("dryRun") {
		var err error
		if dryRun, err = strconv.ParseBool(r.URL.Query().Get("dryRun")); err != nil {
			refuse(w, http.StatusBadRequest, "dryRun is true or false")
			return
		}
	}
	// A caller that hangs up does not stop the run: a ticket that was filed must be recorded.
	done, err := d.Retirement.Do(context.WithoutCancel(r.Context()), dryRun)
	switch {
	case errors.As(err, new(retirement.ReadFailed)):
		refuse(w, http.StatusBadGateway, err.Error())
	case err != nil:
		d.fail(w, r, err)
	default:
		answer(w, http.StatusOK, reportOf(done))
	}
}

func undeclared(slug string) string { return "no toggle is declared as '" + slug + "'" }

func (d Deps) fail(w http.ResponseWriter, r *http.Request, err error) {
	d.Log.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	refuse(w, http.StatusInternalServerError, "internal error")
}

func refuse(w http.ResponseWriter, status int, text string) { answer(w, status, problem{Error: text}) }

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
