package testkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"sync"
	"testing"
	"time"

	"qits.wohlben.eu/qits-eventstream-golib"

	"qits.wohlben.eu/qits-integrations-golib/db"
)

// Sent is an event as it arrived at Events.
type Sent struct {
	ID         string
	Name       string
	OccurredAt time.Time
	Payload    string
	Publisher  string
	Body       string // all of it, as it was sent
}

// Events is a qits-events in memory.
type Events struct {
	URL    string
	mu     sync.Mutex
	sent   []Sent
	status int
}

// NewEvents starts one for the duration of t.
func NewEvents(t testing.TB) *Events {
	t.Helper()
	e := &Events{status: http.StatusCreated}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		s := Sent{ID: path.Base(r.URL.Path)}
		err := json.NewDecoder(r.Body).Decode(&body)
		if err == nil {
			s.Body = string(body)
			err = json.Unmarshal(body, &s)
		}
		if err != nil {
			t.Errorf("an event could not be read: %v", err)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.status < 300 {
			e.sent = append(e.sent, s)
		}
		w.WriteHeader(e.status)
	}))
	t.Cleanup(srv.Close)
	e.URL = srv.URL
	return e
}

// Answer makes this the status of every answer. An event answered with an error is not kept.
func (e *Events) Answer(status int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status = status
}

// Take returns what arrived since the last call, in order.
func (e *Events) Take() []Sent {
	e.mu.Lock()
	defer e.mu.Unlock()
	taken := e.sent
	e.sent = nil
	return taken
}

type staticToken struct{}

func (staticToken) Token(context.Context) (string, error) { return "test", nil }

// Bus publishes to e. Its database has no outbox, so an event that does not arrive is an error of
// Publish and never left to a sweep.
func (e *Events) Bus(t testing.TB, pool *db.Pool) *eventstream.Bus {
	t.Helper()
	t.Setenv("QITS_EVENTSTREAM_ENABLED", "true") // an agent's container may switch the bus off
	bus, err := eventstream.New(eventstream.Options{
		EventsURL: e.URL, Tokens: staticToken{}, DB: pool, Publisher: "qits-toggles-goservice",
		PublishTimeout: time.Minute, // longer than a busy machine needs
	})
	if err != nil {
		t.Fatal(err)
	}
	return bus
}
