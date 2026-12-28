package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"qits.wohlben.eu/qits-integrations-golib/httpx"
	"qits.wohlben.eu/qits-integrations-golib/toggles"
	"qits.wohlben.eu/qits-toggles-goservice/internal/declared"
	"qits.wohlben.eu/qits-toggles-goservice/internal/retirement"
	"qits.wohlben.eu/qits-toggles-goservice/internal/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

const (
	slug      = "server-test"
	evaluate  = "/toggles/api/toggle/" + slug + "/boolean"
	rulesPath = "/toggles/api/toggles/" + slug + "/rules"
	runs      = "/toggles/api/retirement/runs"
	three     = `{"version":0,"rules":[
		{"kind":"USER","value":true,"userSubjects":["tok-agent"]},
		{"kind":"TIME","value":true,"afterInstant":"2026-12-01T01:00:00.5+01:00"},
		{"kind":"STATIC","value":false}]}`
)

// service is the running service with one more toggle, and ways to call it.
type service struct {
	*testkit.Env
	t *testing.T
}

func start(t *testing.T) service {
	e := testkit.Start(t)
	e.Declare(t, declared.Toggle{Slug: slug, Description: "a server test"})
	return service{e, t}
}

func (s service) as(sub string, roles ...string) string { return s.Idp.Mint(s.t, sub, roles...) }

func (s service) client() string { return s.as("dev-qits-consumer", "qits:system") }

func (s service) call(method, path, token, body string, headers ...string) (int, string) {
	s.t.Helper()
	req, err := http.NewRequest(method, s.URL+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return res.StatusCode, strings.TrimSpace(string(raw))
}

func (s service) want(status int, body, method, path, token, sent string, headers ...string) {
	s.t.Helper()
	code, got := s.call(method, path, token, sent, headers...)
	if code != status || !strings.Contains(got, body) {
		s.t.Errorf("%s %s = %d %s, want %d with %s", method, path, code, got, status, body)
	}
}

// rules replaces the toggle's rules by these, as JSON.
func (s service) rules(list string) {
	s.t.Helper()
	var held struct{ Version int }
	_, body := s.call("GET", "/toggles/api/toggles/"+slug, s.client(), "")
	if err := json.Unmarshal([]byte(body), &held); err != nil {
		s.t.Fatal(err)
	}
	s.want(200, "", "PUT", rulesPath, s.as("admin", "qits:admin"), fmt.Sprintf(`{"version":%d,"rules":%s}`, held.Version, list))
}

const alwaysTrue = `[{"kind":"STATIC","value":true}]`

func TestOneChainKeepsItsAnswerWhenTheRulesChange(t *testing.T) {
	s := start(t)
	chain, other := strings.Repeat("a1", 16), strings.Repeat("b2", 16)
	s.want(200, "false", "GET", evaluate, s.client(), "", "X-Qits-Origin-Trace-Id", chain)
	s.rules(alwaysTrue)
	s.want(200, "false", "GET", evaluate, s.client(), "", "X-Qits-Origin-Trace-Id", chain)
	s.want(200, "true", "GET", evaluate, s.client(), "", "X-Qits-Origin-Trace-Id", other)
	// A person cannot choose a chain.
	s.want(200, "true", "GET", evaluate, s.as("alice", "qits:user"), "", "X-Qits-Origin-Trace-Id", chain)
}

func TestWhoTheUserRuleMatches(t *testing.T) {
	s := start(t)
	s.rules(`[{"kind":"USER","value":true,"userSubjects":["alice","dev-qits-named"]},{"kind":"STATIC","value":false}]`)
	for _, tc := range []struct{ name, token, onBehalfOf, want string }{
		{"a client for alice", s.client(), "alice", "true"},
		{"a client for bob", s.client(), "bob", "false"},
		{"a client for itself", s.client(), "", "false"},
		{"a named client for itself", s.as("dev-qits-named", "qits:system"), "", "true"},
		{"mallory, who says alice", s.as("mallory", "qits:user"), "alice", "false"},
		{"alice, who says mallory", s.as("alice", "qits:user"), "mallory", "true"},
		{"an agent, which says alice", s.as("tok-agent", "qits:agent"), "alice", "false"},
	} {
		if code, got := s.call("GET", evaluate, tc.token, "", "X-Qits-On-Behalf-Of", tc.onBehalfOf); code != 200 || got != tc.want {
			t.Errorf("%s = %d %s, want %s", tc.name, code, got, tc.want)
		}
	}
}

func TestReads(t *testing.T) {
	s := start(t)
	agent := s.as("tok-agent", "qits:agent")
	s.want(200, `"slug":"toggles-smoke"`, "GET", "/toggles/api/toggles", agent, "")
	s.want(200, `"version":0,"rules":[{"kind":"STATIC","value":false,"userSubjects":null,"afterInstant":null}],"lastUsedAt":null,"removalTicket":null`,
		"GET", "/toggles/api/toggles/"+slug, agent, "")
	s.want(404, `{"error":"no toggle is declared as 'nobody'","position":null}`, "GET", "/toggles/api/toggles/nobody", agent, "")
	s.want(400, `{"error":"no toggle is declared as 'nobody'","position":null}`, "GET", "/toggles/api/toggle/nobody/boolean", agent, "")
	s.want(401, "", "GET", evaluate, "", "")
	s.want(200, `"UP"`, "GET", "/toggles/q/health/ready", "", "")
	s.want(200, "openapi: 3.1.0", "GET", "/toggles/q/openapi", "", "")
}

// The client that the Go services read toggles with.
func TestTheGoClient(t *testing.T) {
	s := start(t)
	s.rules(`[{"kind":"USER","value":true,"userSubjects":["alice"]},{"kind":"STATIC","value":false}]`)
	client, err := toggles.New(toggles.Options{
		URL: s.URL, AllowedHosts: []string{s.URL}, Tokens: token(s.client()), HTTP: httpx.NewClient(nil),
		OnBehalfOf: func(ctx context.Context) string { return httpx.From(ctx).OnBehalfOf },
	})
	if err != nil {
		t.Fatal(err)
	}
	alice := httpx.With(context.Background(), httpx.Incoming{OnBehalfOf: "alice"})
	if got, err := client.Bool(alice, slug); err != nil || !got {
		t.Errorf("for alice: %v, %v", got, err)
	}
	if got, err := client.Bool(context.Background(), slug); err != nil || got {
		t.Errorf("for nobody: %v, %v", got, err)
	}
	if _, err := client.Bool(alice, "nobody"); !errors.Is(err, toggles.ErrUndeclared) {
		t.Errorf("an undeclared slug: %v", err)
	}
}

type token string

func (t token) Token(context.Context) (string, error) { return string(t), nil }

func TestThereIsNoOtherWay(t *testing.T) {
	s := start(t)
	admin := s.as("admin", "qits:admin")
	s.want(404, "", "GET", "/toggles/api/toggle/"+slug+"/string", admin, "")
	s.want(405, "", "POST", "/toggles/api/toggles", admin, `{"slug":"made-up"}`)
	s.want(405, "", "DELETE", "/toggles/api/toggles/"+slug, admin, "")
	s.want(405, "", "PUT", "/toggles/api/toggles/made-up", admin, `{"slug":"made-up"}`)
}

func TestReplaceRules(t *testing.T) {
	s := start(t)
	admin, desk := s.as("admin", "qits:admin"), s.as("tok-desk", "qits:agent", "qits:desk", "qits:desk-admin")
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"no JSON", `{`, 400, `the body is no rules change`},
		{"no body", ``, 400, `the body is no rules change`},
		{"null", `null`, 400, `"the body names no version"`},
		{"no version", `{"rules":[{"kind":"STATIC","value":true}]}`, 400, `"the body names no version"`},
		{"a bad rule", `{"version":0,"rules":[null,{"kind":"STATIC","value":false}]}`, 400, `{"error":"the rule has no kind: USER, TIME or STATIC","position":0}`},
		{"no rules", `{"version":0}`, 400, `"position":null`},
		{"a stale version", strings.Replace(three, ":0", ":7", 1), 409, `"the rules of 'server-test' changed since version 7 was read; reload and try again"`},
		{"too much", `{"version":0,"rules":"` + strings.Repeat("a", 10<<20), 413, `"the body is too large"`},
	} {
		if code, got := s.call("PUT", rulesPath, admin, tc.body); code != tc.status || !strings.Contains(got, tc.want) {
			t.Errorf("%s = %d %s, want %d with %s", tc.name, code, got, tc.status, tc.want)
		}
	}
	s.want(415, "application/json", "PUT", rulesPath, admin, three, "Content-Type", "text/plain")
	s.want(400, "no toggle is declared as 'nobody'", "PUT", "/toggles/api/toggles/nobody/rules", admin, three)
	s.want(403, "", "PUT", rulesPath, s.as("tok-agent", "qits:agent", "qits:desk"), three)
	s.want(401, "", "PUT", rulesPath, "", three)
	s.want(200, `"version":0,`, "GET", "/toggles/api/toggles/"+slug, admin, "") // nothing changed so far

	s.want(200, `"version":1,"rules":[{"kind":"USER","value":true,"userSubjects":["tok-agent"],"afterInstant":null},`+
		`{"kind":"TIME","value":true,"userSubjects":null,"afterInstant":"2026-12-01T00:00:00.500Z"},{"kind":"STATIC"`,
		"PUT", rulesPath, desk, three, "Content-Type", "application/json; charset=utf-8")
	s.want(409, "", "PUT", rulesPath, admin, three)
	s.want(200, `"version":2,`, "PUT", rulesPath, s.as("tok-admin-agent", "qits:agent", "qits:admin-agent"), strings.Replace(three, ":0", ":1", 1))
}

func TestARun(t *testing.T) {
	s := start(t)
	s.Exec(t, "UPDATE toggle SET first_declared_at = $1 WHERE slug = $2", time.Date(2026, 1, 2, 3, 4, 5, 120_000, time.UTC), slug)
	s.want(200, `"used":[],"filed":[{"slug":"server-test","ticket":null,"unusedSince":"2026-01-02T03:04:05.000120Z"}],`+
		`"kept":[{"slug":"toggles-smoke","reason":"RECENT","ticket":null},`+
		`{"slug":"workspaces-agy-terms-accepted","reason":"RECENT","ticket":null},`+
		`{"slug":"workspaces-fill-from-mirror","reason":"RECENT","ticket":null},`+
		`{"slug":"workspaces-tokens-without-project","reason":"RECENT","ticket":null}],"dropped":[],"failed":[]}`,
		"POST", runs+"?dryRun=true", s.client(), "")
	s.want(400, "dryRun is true or false", "POST", runs+"?dryRun=perhaps", s.client(), "")
	s.want(400, "dryRun is true or false", "POST", runs+"?dryRun=", s.client(), "")
	if calls := s.Peers.Calls(); len(calls) != 0 {
		t.Errorf("a dry run wrote %v", calls)
	}
	s.want(200, `"ticket":"qits-100"`, "POST", runs, s.client(), "")

	s.Peers.Hold(retirement.Interaction{Path: evaluate})
	s.want(200, `"dropped":[{"slug":"server-test","ticket":"qits-100"}]`, "POST", runs, s.client(), "")
	s.Peers.FailReads(errors.New("qits-maintenance answered HTTP 503"))
	s.want(502, `{"error":"qits-maintenance answered HTTP 503","position":null}`, "POST", runs, s.client(), "")
	s.Peers.FailReads(nil)
	s.Peers.FailWaits(errors.New("qits-deployments answered HTTP 503"))
	s.want(502, `{"error":"qits-deployments answered HTTP 503","position":null}`, "POST", runs, s.client(), "")
	for _, role := range []string{"qits:agent", "qits:admin", "qits:desk-admin"} {
		s.want(403, "", "POST", runs, s.as("somebody", role), "")
	}
}

func TestAFailedTicketCallIsReported(t *testing.T) {
	s := start(t)
	s.Exec(t, "UPDATE toggle SET first_declared_at = now() - interval '4 days' WHERE slug = $1", slug)
	s.Peers.FailCalls(errors.New("no answer"))
	s.want(200, `"failed":[{"slug":"server-test","error":"no answer"}]`, "POST", runs, s.client(), "")
}

func TestABrokenDatabaseIsA500(t *testing.T) {
	s := start(t)
	s.Exec(t, "DROP TABLE toggle CASCADE")
	s.Exec(t, "DROP TABLE toggle_rule")
	admin := s.as("admin", "qits:admin")
	for _, call := range [][3]string{
		{"GET", evaluate}, {"GET", "/toggles/api/toggles"}, {"GET", "/toggles/api/toggles/" + slug}, {"PUT", rulesPath, three}, {"POST", runs},
	} {
		token := admin
		if call[1] == runs {
			token = s.client()
		}
		s.want(500, `{"error":"internal error","position":null}`, call[0], call[1], token, call[2])
	}
}

func TestInstantsAreWrittenAsJavaDid(t *testing.T) {
	s := start(t)
	for sent, want := range map[string]string{
		"2026-12-01T00:00:00Z":        "2026-12-01T00:00:00Z",
		"2026-12-01T00:00:00.120Z":    "2026-12-01T00:00:00.120Z",
		"2026-12-01T00:00:00.123450Z": "2026-12-01T00:00:00.123450Z",
	} {
		s.rules(`[{"kind":"TIME","value":true,"afterInstant":"` + sent + `"},{"kind":"STATIC","value":false}]`)
		s.want(200, `"afterInstant":"`+want+`"`, "GET", "/toggles/api/toggles/"+slug, s.client(), "")
	}
}
