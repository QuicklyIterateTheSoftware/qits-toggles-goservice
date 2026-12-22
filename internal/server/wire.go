package server

import (
	"encoding/json"
	"time"

	"qits.wohlben.eu/qits-toggles-goservice/internal/retirement"
	"qits.wohlben.eu/qits-toggles-goservice/internal/rules"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
)

// instant is a time as the Java service wrote it: UTC, with 0, 3, 6 or 9 digits of the second.
type instant time.Time

func (i instant) MarshalJSON() ([]byte, error) {
	t := time.Time(i).UTC()
	layout := "2006-01-02T15:04:05Z"
	switch ns := t.Nanosecond(); {
	case ns%1e3 != 0:
		layout = "2006-01-02T15:04:05.000000000Z"
	case ns%1e6 != 0:
		layout = "2006-01-02T15:04:05.000000Z"
	case ns != 0:
		layout = "2006-01-02T15:04:05.000Z"
	}
	return json.Marshal(t.Format(layout))
}

func optional(t *time.Time) *instant { return (*instant)(t) }

type toggleView struct {
	Slug            string     `json:"slug"`
	Type            string     `json:"type"`
	Description     string     `json:"description"`
	DeclaredDefault bool       `json:"declaredDefault"`
	FirstDeclaredAt instant    `json:"firstDeclaredAt"`
	Version         int64      `json:"version"`
	Rules           []ruleView `json:"rules"`
	LastUsedAt      *instant   `json:"lastUsedAt"`
	RemovalTicket   *string    `json:"removalTicket"`
}

type ruleView struct {
	Kind         string   `json:"kind"`
	Value        bool     `json:"value"`
	UserSubjects []string `json:"userSubjects"`
	AfterInstant *instant `json:"afterInstant"`
}

func viewOf(t store.Stored) toggleView {
	return toggleView{
		Slug: t.Slug, Type: t.Type, Description: t.Description, DeclaredDefault: t.DeclaredDefault,
		FirstDeclaredAt: instant(t.FirstDeclaredAt), Version: t.Version,
		Rules: each(t.Rules, func(r rules.Rule) ruleView {
			return ruleView{r.Kind, r.Value, r.UserSubjects, optional(r.AfterInstant)}
		}),
		LastUsedAt: optional(t.LastUsedAt), RemovalTicket: t.RemovalTicket,
	}
}

// rulesReplace is the body of a rules change.
type rulesReplace struct {
	Version *int64       `json:"version"`
	Rules   []rules.Sent `json:"rules"`
}

// problem is a refusal. Position is the rule it names, from 0, or null.
type problem struct {
	Error    string `json:"error"`
	Position *int   `json:"position"`
}

type report struct {
	DryRun  bool          `json:"dryRun"`
	At      instant       `json:"at"`
	Used    []string      `json:"used"`
	Filed   []filedView   `json:"filed"`
	Kept    []keptView    `json:"kept"`
	Dropped []droppedView `json:"dropped"`
	Failed  []failedView  `json:"failed"`
}

type filedView struct {
	Slug        string  `json:"slug"`
	Ticket      *string `json:"ticket"`
	UnusedSince instant `json:"unusedSince"`
}

type keptView struct {
	Slug   string  `json:"slug"`
	Reason string  `json:"reason"`
	Ticket *string `json:"ticket"`
}

type droppedView struct {
	Slug   string `json:"slug"`
	Ticket string `json:"ticket"`
}

type failedView struct {
	Slug  string `json:"slug"`
	Error string `json:"error"`
}

func reportOf(r retirement.Report) report {
	return report{
		DryRun: r.DryRun, At: instant(r.At),
		Used:    append([]string{}, r.Used...),
		Filed:   each(r.Filed, func(f retirement.Filed) filedView { return filedView{f.Slug, f.Ticket, instant(f.UnusedSince)} }),
		Kept:    each(r.Kept, func(k retirement.Kept) keptView { return keptView(k) }),
		Dropped: each(r.Dropped, func(d retirement.Dropped) droppedView { return droppedView(d) }),
		Failed:  each(r.Failed, func(f retirement.Failed) failedView { return failedView(f) }),
	}
}

// each maps a list; an empty one is [] on the wire, not null.
func each[A, B any](in []A, f func(A) B) []B {
	out := make([]B, len(in))
	for i, a := range in {
		out[i] = f(a)
	}
	return out
}
