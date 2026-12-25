package retirement_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	. "qits.wohlben.eu/qits-toggles-goservice/internal/retirement"
)

// The good answers are in the consumer pacts (internal/contracts). These are the bad ones.
func TestBadAnswersOfAPeer(t *testing.T) {
	var status int
	var body, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		path = r.URL.Path
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	c := &Client{HTTP: http.DefaultClient, Maintenance: srv.URL + "/maintenance", Projects: srv.URL + "/projects", Deployments: srv.URL + "/deployments"}

	interactions := func() error { _, err := c.Interactions(ctx, Provider); return err }
	waited := func() error { _, err := c.WaitedFor(ctx); return err }
	file := func() error { _, err := c.File(ctx, "qits", "t", "i", "d"); return err }
	read := func() error { _, err := c.Status(ctx, "qits-1"); return err }
	comment := func() error { return c.Comment(ctx, "qits-1", "text") }
	drop := func() error { return c.Drop(ctx, "qits-1") }
	for _, tc := range []struct {
		call   func() error
		status int
		body   string
		want   string
	}{
		{interactions, 503, "try\n later", "interactions?provider=qits-toggles-service answered HTTP 503: try later"},
		{interactions, 200, "<html>", "no readable JSON"},
		{interactions, 200, "{}", "no pacts[]"},
		{interactions, 200, `{"pacts":null}`, "no pacts[]"},
		{waited, 503, "try\n later", "qits-deployments did not answer the toggles that held deployments wait for: GET " + srv.URL + "/deployments/api/claims/toggles answered HTTP 503: try later"},
		{waited, 403, "", "answered HTTP 403"},
		{waited, 200, "<html>", "no readable JSON"},
		{waited, 200, "{}", "no claims[]"},
		{waited, 200, `{"claims":null}`, "no claims[]"},
		{waited, 200, `{"claims":[{"slug":"a"},{"toggle":"b"}]}`, "a claim without a slug"},
		{file, 403, "", "could not file a ticket in project qits: POST " + srv.URL + "/projects/api/work answered HTTP 403"},
		{file, 201, "nonsense", "answered no JSON"},
		{file, 201, `{"qualifiedId":" "}`, "answered no qualified id"},
		{file, 201, `{"id":"00000000-0000-4000-8000-000000000001","qualifiedId":null}`, "answered no qualified id"},
		{read, 500, strings.Repeat("ä", 201), strings.Repeat("ä", 200) + "…"},
		{read, 200, "{}", "no status of ticket qits-1"},
		{comment, 400, "", "could not comment on ticket qits-1: POST " + srv.URL + "/projects/api/work/qits-1/comments answered HTTP 400"},
		{drop, 409, "", "could not drop ticket qits-1"},
	} {
		status, body = tc.status, tc.body
		if err := tc.call(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("got %v, want %q", err, tc.want)
		}
	}

	status, body = 200, `{"pacts":[]}`
	if got, err := c.Interactions(ctx, Provider); err != nil || len(got) != 0 {
		t.Errorf("no deployed pact: %v, %v", got, err)
	}
	status, body = 200, `{"pacts":[{"consumerRepository":"a-service","interactions":[{"path":"/1"},{"path":"/2"}]},{"consumerRepository":"b-service","interactions":[{"path":"/3"}]}]}`
	if got, err := c.Interactions(ctx, Provider); err != nil || fmt.Sprint(got) != "[{a-service /1  []} {a-service /2  []} {b-service /3  []}]" {
		t.Errorf("whose interactions they are: %v, %v", got, err)
	}
	status, body = 200, `{"claims":[]}`
	if got, err := c.WaitedFor(ctx); err != nil || len(got) != 0 {
		t.Errorf("no held deployment waits: %v, %v", got, err)
	}
	status, body = 200, `{"claims":[{"slug":"a","value":true},{"slug":"b","value":false},{"slug":"a","value":true}]}`
	if got, err := c.WaitedFor(ctx); err != nil || fmt.Sprint(got) != "[a b a]" {
		t.Errorf("the toggles waited for: %v, %v", got, err)
	}
	status, body = 201, `{"qualifiedId":"qits-7"}`
	if got, err := c.File(ctx, "qits", "t", "i", "d"); err != nil || got != "qits-7" {
		t.Errorf("a filed ticket: %q, %v", got, err)
	}
	// The stored ticket goes into the path as it is: a UUID from an answer without a qualified id too.
	status, body = 200, `{"status":"REPORTED"}`
	for _, ticket := range []string{"qits-7", "00000000-0000-4000-8000-000000000001"} {
		if got, err := c.Status(ctx, ticket); err != nil || got != "REPORTED" || path != "/projects/api/work/"+ticket {
			t.Errorf("%s: %q, %v, asked %s", ticket, got, err, path)
		}
	}
	status, body = 404, ""
	if got, err := c.Status(ctx, "qits-1"); err != nil || got != "" {
		t.Errorf("a ticket that is gone: %q, %v", got, err)
	}
	srv.Close()
	for _, call := range []func() error{interactions, waited} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "answered no answer") {
			t.Errorf("a peer that is away: %v", err)
		}
	}
	c.Projects = "http://bad host"
	if err := drop(); err == nil {
		t.Error("a bad address was called")
	}
}
