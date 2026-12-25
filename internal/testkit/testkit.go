// Package testkit is the service over a fresh test database, with a fake idp and fake peers.
package testkit

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"qits.wohlben.eu/qits-integrations-golib/auth"
	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-integrations-golib/health"
	"qits.wohlben.eu/qits-integrations-golib/pgtest"
	"qits.wohlben.eu/qits-toggles-goservice/internal/announce"
	"qits.wohlben.eu/qits-toggles-goservice/internal/declared"
	"qits.wohlben.eu/qits-toggles-goservice/internal/retirement"
	"qits.wohlben.eu/qits-toggles-goservice/internal/server"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
	"qits.wohlben.eu/qits-toggles-goservice/migrations"
)

// Main runs a test package with the shared test Postgres.
func Main(m *testing.M) { os.Exit(pgtest.Run(m)) }

// OpenDB is a fresh, migrated database, dropped when t ends.
func OpenDB(t *testing.T) *db.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(pgtest.Database(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := db.Migrate(context.Background(), pool, migrations.FS, db.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	return pool
}

// Env is the running service. Its toggles are the declared ones and those Declare adds.
type Env struct {
	URL   string
	Pool  *db.Pool
	Store *store.Store
	Peers *Peers
	Idp   *Idp

	Events    *Events
	Announcer *announce.Announcer // does not run; a test calls its PublishAll
}

// Start runs the service.
func Start(t *testing.T) *Env {
	t.Helper()
	pool := OpenDB(t)
	e := &Env{Pool: pool, Store: store.Open(pool), Peers: &Peers{}, Idp: NewIdp(t), Events: NewEvents(t)}
	e.Reset(t)
	var probes health.Registry
	probes.AddReadiness("database", pool.Ping)
	log := slog.New(slog.DiscardHandler)
	e.Announcer = announce.New(e.Store, e.Events.Bus(t, pool).Publish, log)
	srv := httptest.NewServer(server.New(server.Deps{
		Auth:       &auth.Validator{IdpURL: e.Idp.URL},
		Store:      e.Store,
		Retirement: &retirement.Run{Store: e.Store, Peers: e.Peers, After: 72 * time.Hour, Project: "qits", Log: log},
		Probes:     &probes,
		Log:        log,
	}))
	t.Cleanup(srv.Close)
	e.URL = srv.URL
	return e
}

// Published publishes what is announced, and answers what arrived since the last call.
func (e *Env) Published(t *testing.T) []Sent {
	t.Helper()
	if err := e.Announcer.PublishAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e.Events.Take()
}

// Reset goes back to the declared toggles, fresh, a time mark of now, and peers that know nothing.
func (e *Env) Reset(t *testing.T) {
	t.Helper()
	e.Exec(t, "DELETE FROM toggle")
	e.Exec(t, "UPDATE toggle_time_mark SET announced_until = now()")
	e.Declare(t)
	e.Peers.Reset()
}

// Declare declares more toggles beside the real ones.
func (e *Env) Declare(t *testing.T, more ...declared.Toggle) {
	t.Helper()
	if _, err := e.Store.Reconcile(context.Background(), append(more, declared.Toggles...)); err != nil {
		t.Fatal(err)
	}
}

// Exec runs one statement on the service's database.
func (e *Env) Exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// Peers is a qits-maintenance, a qits-deployments and a qits-projects in memory. The zero value holds nothing.
type Peers struct {
	mu           sync.Mutex
	interactions []retirement.Interaction
	readError    error
	waitedFor    []string
	waitedError  error
	callError    error
	tickets      map[string]string // id to status
	calls        []string
}

func (p *Peers) locked(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
}

// Reset forgets everything.
func (p *Peers) Reset() {
	p.locked(func() {
		p.interactions, p.readError, p.waitedFor, p.waitedError = nil, nil, nil, nil
		p.callError, p.tickets, p.calls = nil, map[string]string{}, nil
	})
}

// Hold makes these the interactions of the deployed pacts.
func (p *Peers) Hold(interactions ...retirement.Interaction) {
	p.locked(func() { p.interactions = interactions })
}

// FailReads lets the read of the pacts fail.
func (p *Peers) FailReads(err error) { p.locked(func() { p.readError = err }) }

// Wait makes these the toggles that held deployments wait for.
func (p *Peers) Wait(slugs ...string) { p.locked(func() { p.waitedFor = slugs }) }

// FailWaits lets the read of those fail.
func (p *Peers) FailWaits(err error) { p.locked(func() { p.waitedError = err }) }

// FailCalls lets every ticket call fail; nil ends it.
func (p *Peers) FailCalls(err error) { p.locked(func() { p.callError = err }) }

// SetTicket gives a ticket a status; "" removes it.
func (p *Peers) SetTicket(id, status string) { p.locked(func() { p.tickets[id] = status }) }

// Calls are the ticket calls that write, since the last Reset.
func (p *Peers) Calls() (out []string) {
	p.locked(func() { out = append(out, p.calls...) })
	return out
}

func (p *Peers) Interactions(_ context.Context, provider string) (out []retirement.Interaction, err error) {
	p.locked(func() { out, err = p.interactions, p.readError })
	if provider != "qits-toggles-service" {
		err = fmt.Errorf("asked for the pacts of %s", provider)
	}
	return out, err
}

func (p *Peers) WaitedFor(context.Context) (out []string, err error) {
	p.locked(func() { out, err = p.waitedFor, p.waitedError })
	return out, err
}

func (p *Peers) File(_ context.Context, project, title, impetus, description string) (id string, err error) {
	p.locked(func() {
		if err = p.callError; err == nil {
			id = fmt.Sprintf("qits-%d", 100+len(p.tickets))
			p.tickets[id] = "REPORTED"
			p.calls = append(p.calls, "file "+project+" | "+title+" | "+impetus+" | "+description)
		}
	})
	return id, err
}

func (p *Peers) Status(_ context.Context, ticket string) (status string, err error) {
	p.locked(func() { status, err = p.tickets[ticket], p.callError })
	return status, err
}

func (p *Peers) Comment(_ context.Context, ticket, text string) (err error) {
	p.locked(func() { p.calls, err = append(p.calls, "comment "+ticket+" | "+text), p.callError })
	return err
}

func (p *Peers) Drop(_ context.Context, ticket string) (err error) {
	p.locked(func() { p.calls, p.tickets[ticket], err = append(p.calls, "drop "+ticket), "DROPPED", p.callError })
	return err
}

// Idp is a fake qits-idp signing RS256 tokens for contract and integration tests.
type Idp struct {
	URL string
	key *rsa.PrivateKey
	srv *httptest.Server
}

// NewIdp starts a fake qits-idp for the duration of t.
func NewIdp(t testing.TB) *Idp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &Idp{key: key}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	idp.srv = srv
	idp.URL = srv.URL + "/idp"
	mux.HandleFunc("GET /idp/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":   idp.URL,
			"jwks_uri": idp.URL + "/jwks",
		})
	})
	mux.HandleFunc("POST /idp/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "test", "expires_in": 3600})
	})
	mux.HandleFunc("GET /idp/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kty": "RSA",
				"kid": "k1",
				"use": "sig",
				"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			}},
		})
	})
	return idp
}

// Mint signs a token for sub holding roles.
func (i *Idp) Mint(t testing.TB, sub string, roles ...string) string {
	t.Helper()
	c := jwt.MapClaims{
		"iss":    i.URL,
		"aud":    auth.Audience,
		"sub":    sub,
		"exp":    time.Now().Add(time.Hour).Unix(),
		"iat":    time.Now().Unix(),
		"groups": roles,
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
	tok.Header["kid"] = "k1"
	s, err := tok.SignedString(i.key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
