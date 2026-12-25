package retirement

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// Interaction is one interaction of a deployed consumer's pact.
type Interaction struct {
	Consumer       string `json:"-"` // the consumer's repository, which its pact names once
	Path           string `json:"path"`
	OperationID    string `json:"operationId"`
	ProviderStates []struct {
		Params map[string]any `json:"params"`
	} `json:"providerStates"`
}

// Peers are the calls a run makes. An error of one of them says in a sentence what failed.
type Peers interface {
	// Interactions are those of every deployed consumer's pact on provider, from qits-maintenance.
	Interactions(ctx context.Context, provider string) ([]Interaction, error)
	// WaitedFor are the toggles that held deployments wait for, from qits-deployments. One can be in
	// it twice, and one that is not declared too.
	WaitedFor(ctx context.Context) ([]string, error)
	// File files a maintenance ticket in qits-projects and answers its qualified id.
	File(ctx context.Context, project, title, impetus, description string) (string, error)
	// Status is a ticket's status, or "" when qits-projects no longer has the ticket.
	Status(ctx context.Context, ticket string) (string, error)
	Comment(ctx context.Context, ticket, text string) error
	// Drop moves a ticket to DROPPED, outcome OBSOLETE.
	Drop(ctx context.Context, ticket string) error
}

// Client is Peers over HTTP.
type Client struct {
	HTTP        *http.Client // adds this service's bearer
	Maintenance string       // https://maintenance.qits.<domain>/maintenance
	Projects    string       // https://projects.qits.<domain>/projects
	Deployments string       // https://deployments.qits.<domain>/deployments
}

const (
	callTimeout = 20 * time.Second
	maxAnswer   = 64 << 20
)

// answer is what a peer said. Status 0: nothing came back, and body is why.
type answer struct {
	status int
	body   []byte
}

func (a answer) ok() bool { return a.status >= 200 && a.status < 300 }

// brief is the status and the start of the body.
func (a answer) brief() string {
	text := strings.Join(strings.Fields(string(a.body)), " ")
	if utf8.RuneCountInString(text) > 200 {
		text = string([]rune(text)[:200]) + "…"
	}
	said := "no answer"
	if a.status > 0 {
		said = fmt.Sprintf("HTTP %d", a.status)
	}
	if text != "" {
		said += ": " + text
	}
	return said
}

func (c *Client) send(ctx context.Context, method, url string, body any) answer {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return answer{body: []byte(err.Error())}
		}
		payload = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, url, payload)
	if err != nil {
		return answer{body: []byte(err.Error())}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return answer{body: []byte(err.Error())}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return answer{body: []byte(err.Error())}
	}
	return answer{res.StatusCode, raw}
}

func (c *Client) Interactions(ctx context.Context, provider string) ([]Interaction, error) {
	url := c.Maintenance + "/api/deployed-pacts/interactions?provider=" + url.QueryEscape(provider)
	got := c.send(ctx, http.MethodGet, url, nil)
	if !got.ok() {
		return nil, fmt.Errorf("qits-maintenance did not answer the deployed pacts of %s: GET %s answered %s", provider, url, got.brief())
	}
	var held struct {
		Pacts []struct {
			ConsumerRepository string        `json:"consumerRepository"`
			Interactions       []Interaction `json:"interactions"`
		} `json:"pacts"`
	}
	if err := json.Unmarshal(got.body, &held); err != nil {
		return nil, fmt.Errorf("qits-maintenance answered no readable JSON for %s: %s", provider, got.brief())
	}
	if held.Pacts == nil { // absent is not the same as empty: an unread list must retire nothing
		return nil, fmt.Errorf("qits-maintenance answered no pacts[] for %s: %s", provider, got.brief())
	}
	var out []Interaction
	for _, p := range held.Pacts {
		for _, i := range p.Interactions {
			i.Consumer = p.ConsumerRepository
			out = append(out, i)
		}
	}
	return out, nil
}

func (c *Client) WaitedFor(ctx context.Context) ([]string, error) {
	url := c.Deployments + "/api/claims/toggles"
	got := c.send(ctx, http.MethodGet, url, nil)
	if !got.ok() {
		return nil, fmt.Errorf("qits-deployments did not answer the toggles that held deployments wait for: GET %s answered %s", url, got.brief())
	}
	var held struct {
		Claims []struct {
			Slug string `json:"slug"`
		} `json:"claims"`
	}
	if err := json.Unmarshal(got.body, &held); err != nil {
		return nil, fmt.Errorf("qits-deployments answered no readable JSON for the toggles that held deployments wait for: %s", got.brief())
	}
	if held.Claims == nil { // as with pacts[]
		return nil, fmt.Errorf("qits-deployments answered no claims[]: %s", got.brief())
	}
	var out []string
	for _, claim := range held.Claims {
		if claim.Slug == "" {
			return nil, fmt.Errorf("qits-deployments answered a claim without a slug: %s", got.brief())
		}
		out = append(out, claim.Slug)
	}
	return out, nil
}

func (c *Client) File(ctx context.Context, project, title, impetus, description string) (string, error) {
	url := c.Projects + "/api/work"
	got := c.send(ctx, http.MethodPost, url, map[string]string{
		"archetype":   "TICKET",
		"project":     project,
		"ticketType":  "MAINTENANCE",
		"title":       title,
		"impetus":     impetus,
		"description": description,
	})
	if !got.ok() {
		return "", failed("file a ticket in project "+project, http.MethodPost, url, got)
	}
	var made struct{ QualifiedID string }
	if err := json.Unmarshal(got.body, &made); err != nil {
		return "", fmt.Errorf("qits-projects answered no JSON: %s", got.brief())
	}
	if strings.TrimSpace(made.QualifiedID) == "" {
		return "", fmt.Errorf("qits-projects filed a ticket and answered no qualified id: %s", got.brief())
	}
	return made.QualifiedID, nil
}

func (c *Client) Status(ctx context.Context, ticket string) (string, error) {
	url := c.ticket(ticket)
	got := c.send(ctx, http.MethodGet, url, nil)
	if got.status == http.StatusNotFound {
		return "", nil
	}
	if !got.ok() {
		return "", failed("read ticket "+ticket, http.MethodGet, url, got)
	}
	var held struct{ Status string }
	if err := json.Unmarshal(got.body, &held); err != nil || held.Status == "" {
		return "", fmt.Errorf("qits-projects answered no status of ticket %s: %s", ticket, got.brief())
	}
	return held.Status, nil
}

func (c *Client) Comment(ctx context.Context, ticket, text string) error {
	return c.post(ctx, "comment on", ticket, "/comments", map[string]string{"body": text})
}

func (c *Client) Drop(ctx context.Context, ticket string) error {
	return c.post(ctx, "drop", ticket, "/status", map[string]string{"target": "DROPPED", "outcome": "OBSOLETE"})
}

func (c *Client) post(ctx context.Context, what, ticket, path string, body any) error {
	url := c.ticket(ticket) + path
	if got := c.send(ctx, http.MethodPost, url, body); !got.ok() {
		return failed(what+" ticket "+ticket, http.MethodPost, url, got)
	}
	return nil
}

func (c *Client) ticket(id string) string { return c.Projects + "/api/work/" + url.PathEscape(id) }

func failed(what, method, url string, got answer) error {
	return fmt.Errorf("could not %s: %s %s answered %s", what, method, url, got.brief())
}
