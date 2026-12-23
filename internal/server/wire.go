package server

import (
	"strconv"
	"strings"
	"time"

	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
	"qits.wohlben.eu/qits-toggles-goservice/internal/retirement"
	"qits.wohlben.eu/qits-toggles-goservice/internal/rules"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
)

// instant is a time as the Java service wrote it: UTC, with 0, 3, 6 or 9 digits of the second.
func instant(t time.Time) apigen.Instant {
	t = t.UTC()
	layout := "2006-01-02T15:04:05Z"
	switch ns := t.Nanosecond(); {
	case ns%1e3 != 0:
		layout = "2006-01-02T15:04:05.000000000Z"
	case ns%1e6 != 0:
		layout = "2006-01-02T15:04:05.000000Z"
	case ns != 0:
		layout = "2006-01-02T15:04:05.000Z"
	}
	return apigen.Instant(strconv.Quote(t.Format(layout)))
}

// optional is t as an instant, nil when there is none.
func optional(t *time.Time) apigen.Instant {
	if t == nil {
		return nil
	}
	return instant(*t)
}

func viewOf(t store.Stored) apigen.ToggleView {
	return apigen.ToggleView{
		Slug: t.Slug, Type: t.Type, Description: t.Description, DeclaredDefault: t.DeclaredDefault,
		FirstDeclaredAt: instant(t.FirstDeclaredAt), Version: t.Version,
		Rules: each(t.Rules, func(r rules.Rule) apigen.RuleView {
			return apigen.RuleView{Kind: r.Kind, Value: r.Value, UserSubjects: r.UserSubjects, AfterInstant: optional(r.AfterInstant)}
		}),
		LastUsedAt: optional(t.LastUsedAt), RemovalTicket: t.RemovalTicket,
	}
}

func reportOf(r retirement.Report) apigen.RetirementReport {
	return apigen.RetirementReport{
		DryRun: r.DryRun, At: instant(r.At),
		Used: append([]string{}, r.Used...),
		Filed: each(r.Filed, func(f retirement.Filed) apigen.Filed {
			return apigen.Filed{Slug: f.Slug, Ticket: f.Ticket, UnusedSince: instant(f.UnusedSince)}
		}),
		Kept:    each(r.Kept, func(k retirement.Kept) apigen.Kept { return apigen.Kept(k) }),
		Dropped: each(r.Dropped, func(d retirement.Dropped) apigen.Dropped { return apigen.Dropped(d) }),
		Failed:  each(r.Failed, func(f retirement.Failed) apigen.Failed { return apigen.Failed(f) }),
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

// typesAsTheyWere keeps the texts of a body that is of the wrong types: they name Go types, and
// callers saw these names before the types were generated.
var typesAsTheyWere = strings.NewReplacer("apigen.RulesReplace", "server.rulesReplace", "RulesReplace.", "rulesReplace.",
	"apigen.RuleSent", "rules.Sent")
