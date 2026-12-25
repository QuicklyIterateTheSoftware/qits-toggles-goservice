// Package retirement files a ticket to remove each toggle that nothing uses any more:
// no deployed consumer's pact reads it, and no held deployment waits for it.
package retirement

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
	"qits.wohlben.eu/qits-toggles-goservice/internal/store"
)

// Provider is the name the consumers' pacts are written against (contracts.provider in
// .config/qits/release.yml).
const Provider = "qits-toggles-service"

// readsAnyToggle is the consumer whose pact is no use of the toggle it names: qits-deployments reads
// whichever toggle a held deployment waits for (qits-5209), and its pact has to name some declared one.
// Which toggles those are, Peers.WaitedFor says.
const readsAnyToggle = "qits-deployments-goservice"

// Report is what a run did, or on a dry run would do.
type Report struct {
	DryRun  bool
	At      time.Time
	Used    []string // the declared slugs in use, sorted
	Filed   []Filed
	Kept    []Kept
	Dropped []Dropped
	Failed  []Failed
}

// Filed is a removal ticket; Ticket is nil on a dry run.
type Filed struct {
	Slug        string
	Ticket      *string
	UnusedSince time.Time
}

// Kept is a toggle left as it is.
type Kept struct {
	Slug   string
	Reason apigen.KeptReason
	Ticket *string
}

// Dropped is a removal ticket that is moot: its toggle is used again.
type Dropped struct{ Slug, Ticket string }

// Failed is a toggle whose ticket call failed.
type Failed struct{ Slug, Error string }

// Run makes the retirement runs.
type Run struct {
	Store   *store.Store
	Peers   Peers
	After   time.Duration // how long a toggle must be unused
	Project string        // where the tickets go
	Log     *slog.Logger
}

// ReadFailed says that who uses the toggles could not be read, so nothing was decided.
type ReadFailed struct{ error }

// Do makes one run. A dry run reads and decides the same and writes nothing. A ticket call that
// fails is reported for its toggle, and the others are still decided.
func (r *Run) Do(ctx context.Context, dryRun bool) (Report, error) {
	now := time.Now().UTC()
	interactions, err := r.Peers.Interactions(ctx, Provider)
	if err != nil {
		return Report{}, ReadFailed{err}
	}
	waitedFor, err := r.Peers.WaitedFor(ctx)
	if err != nil {
		return Report{}, ReadFailed{err}
	}
	toggles, err := r.Store.List(ctx)
	if err != nil {
		return Report{}, err
	}
	report := Report{DryRun: dryRun, At: now}
	uses := map[string]string{} // slug to what uses it
	for _, slug := range waitedFor {
		uses[slug] = "a held deployment waits for it"
	}
	for slug := range evaluated(interactions) {
		uses[slug] = "a deployed consumer's pact reads it"
	}
	for _, t := range toggles {
		if uses[t.Slug] != "" {
			report.Used = append(report.Used, t.Slug)
		}
	}
	if !dryRun {
		if err := r.Store.MarkUsed(ctx, report.Used, now); err != nil {
			return Report{}, err
		}
	}
	for _, t := range toggles {
		var callFailed, err error
		if use := uses[t.Slug]; use != "" {
			callFailed, err = r.used(ctx, &report, t, use)
		} else {
			callFailed, err = r.unused(ctx, &report, t)
		}
		if err != nil {
			return Report{}, err
		}
		if callFailed != nil {
			r.Log.Warn("retirement: a ticket call failed", "toggle", t.Slug, "error", callFailed)
			report.Failed = append(report.Failed, Failed{t.Slug, callFailed.Error()})
		}
	}
	r.Log.Info("retirement run", "dry", dryRun, "used", len(report.Used), "filed", len(report.Filed),
		"kept", len(report.Kept), "dropped", len(report.Dropped), "failed", len(report.Failed))
	return report, nil
}

// used drops the open ticket of a toggle that is used again. Like unused, it answers a failed
// ticket call and a failed write apart: only the write ends the run.
func (r *Run) used(ctx context.Context, report *Report, t store.Stored, use string) (callFailed, err error) {
	if t.RemovalTicket == nil {
		report.Kept = append(report.Kept, Kept{Slug: t.Slug, Reason: apigen.KeptReasonUsed})
		return nil, nil
	}
	ticket := *t.RemovalTicket
	status, callFailed := r.Peers.Status(ctx, ticket)
	if callFailed != nil {
		return callFailed, nil
	}
	open := status != "" && !closed(status)
	if !report.DryRun {
		if open {
			if err := r.Peers.Comment(ctx, ticket, usedAgain(t.Slug, use, report.At)); err != nil {
				return err, nil
			}
			if err := r.Peers.Drop(ctx, ticket); err != nil {
				return err, nil
			}
		}
		if err := r.Store.SetRemovalTicket(ctx, t.Slug, nil); err != nil {
			return nil, err
		}
	}
	if open {
		report.Dropped = append(report.Dropped, Dropped{t.Slug, ticket})
	} else {
		report.Kept = append(report.Kept, Kept{Slug: t.Slug, Reason: apigen.KeptReasonUsed})
	}
	return nil, nil
}

// unused files a ticket for a toggle that is unused for long enough and holds none.
func (r *Run) unused(ctx context.Context, report *Report, t store.Stored) (callFailed, err error) {
	since := t.FirstDeclaredAt
	if t.LastUsedAt != nil {
		since = *t.LastUsedAt
	}
	if !since.Add(r.After).Before(report.At) {
		report.Kept = append(report.Kept, Kept{t.Slug, apigen.KeptReasonRecent, t.RemovalTicket})
		return nil, nil
	}
	if t.RemovalTicket != nil {
		status, callFailed := r.Peers.Status(ctx, *t.RemovalTicket)
		if callFailed != nil {
			return callFailed, nil
		}
		if status != "" {
			reason := apigen.KeptReasonTicketOpen
			if closed(status) {
				reason = apigen.KeptReasonTicketClosed
			}
			report.Kept = append(report.Kept, Kept{t.Slug, reason, t.RemovalTicket})
			return nil, nil
		}
		// qits-projects no longer has the ticket: file a new one.
	}
	filed := Filed{Slug: t.Slug, UnusedSince: since}
	if !report.DryRun {
		ticket, callFailed := r.Peers.File(ctx, r.Project, "remove toggle "+t.Slug, impetus(t.Slug, since, t.LastUsedAt == nil), description(t.Slug))
		if callFailed != nil {
			return callFailed, nil
		}
		if err := r.Store.SetRemovalTicket(ctx, t.Slug, &ticket); err != nil {
			return nil, err
		}
		filed.Ticket = &ticket
	}
	report.Filed = append(report.Filed, filed)
	return nil, nil
}

func closed(status string) bool { return status == "DONE" || status == "DROPPED" }

var (
	evaluation     = regexp.MustCompile(`^/toggles/api/toggle/([a-z][a-z0-9-]{1,62})/boolean/?(?:\?.*)?$`)
	evaluationLike = regexp.MustCompile(`^/toggles/api/toggle/[^/]+/boolean`)
)

// evaluated are the slugs that evaluations name: in the path, else in the provider state's param.
// Pacts on the configuration (the landing app's, the CLI's) and that of readsAnyToggle keep no
// toggle alive.
func evaluated(interactions []Interaction) map[string]bool {
	slugs := map[string]bool{}
	for _, i := range interactions {
		if i.Consumer == readsAnyToggle {
			continue
		}
		if m := evaluation.FindStringSubmatch(i.Path); m != nil {
			slugs[m[1]] = true
			continue
		}
		if i.OperationID != "getToggleBoolean" && !evaluationLike.MatchString(i.Path) {
			continue
		}
		for _, state := range i.ProviderStates {
			if slug, ok := state.Params["slug"].(string); ok {
				slugs[strings.TrimSpace(slug)] = true
			}
		}
	}
	return slugs
}

func impetus(slug string, since time.Time, neverUsed bool) string {
	at := since.UTC().Format(time.RFC3339)
	if neverUsed {
		at = "it was first declared, at " + at
	}
	return fmt.Sprintf("Nothing has used toggle `%s` since %s: no deployed consumer's pact reads it, and no held deployment waits for it.", slug, at)
}

func description(slug string) string {
	return fmt.Sprintf("Toggle `%[1]s` is declared in qits-toggles-goservice, in `internal/declared/declared.go`. "+
		"No deployed consumer's pact reads it any more (`GET /toggles/api/toggle/%[1]s/boolean`), and no held "+
		"deployment waits for it (`GET /deployments/api/claims/toggles` of qits-deployments), so delete its "+
		"declaration there and release qits-toggles-goservice: that is the whole fix. The next start then deletes "+
		"the toggle with its rules, frozen answers and usage. A consumer that still needs it declares a consumer "+
		"pact on that path instead. The next retirement run then drops this ticket, as it does when a held "+
		"deployment waits for the toggle.", slug)
}

func usedAgain(slug, use string, now time.Time) string {
	return fmt.Sprintf("Toggle `%s` is used again: %s (seen by qits-toggles' "+
		"retirement run at %s), so it is no longer to be removed. Dropped by qits-toggles' retirement run.",
		slug, use, now.Format(time.RFC3339))
}
