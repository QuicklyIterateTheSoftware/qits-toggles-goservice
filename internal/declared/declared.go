// Package declared holds every toggle there is. A toggle exists only by its entry in Toggles:
// adding one and releasing creates it, removing it and releasing deletes it with its rules.
//
// A service that reads a toggle declares a consumer pact on GET /toggles/api/toggle/<slug>/boolean.
// That is how the retirement run knows the toggle is still used.
package declared

import (
	"fmt"
	"regexp"
)

// SlugPattern is what a slug looks like.
const SlugPattern = `^[a-z][a-z0-9-]{1,62}$`

var slug = regexp.MustCompile(SlugPattern)

// Toggle is one declaration. Only boolean toggles exist.
type Toggle struct {
	Slug        string
	Description string // what it is for, shown where its rules are changed
	Default     bool   // the value of the one STATIC rule a new toggle starts with
}

// Toggles are the declared toggles.
var Toggles = []Toggle{
	{
		// No pact uses it, so its removal ticket also proves the retirement run live.
		Slug:        "toggles-smoke",
		Description: "Smoke toggle of qits-toggles itself: proves evaluation and, since no pact uses it, retirement live.",
	},
	{
		// Goes once its default is on (qits-5400).
		Slug: "workspaces-fill-from-mirror",
		Description: "A new workspace on a node gets a directory filled from the node's git mirror instead of a volume " +
			"(qits-workspaces, qits-5400). Asked at each new placement, a recreate too. A USER rule names workspaces: workspace-<number>.",
	},
	{
		// Goes once its default is on (qits-5404).
		Slug: "workspaces-tokens-without-project",
		Description: "A new token of an agent or a workspace container has no claim project (qits-workspaces, qits-5404). Asked at each mint; " +
			"a token that is held stays as it is. A USER rule names kinds of tokens: work (dispatched agents), adhoc, room (refinement), " +
			"ui-builder, developer (every standing agent), container, desk.",
	},
	{
		// A setting of the owner's that stays, and so does its default (qits-5626).
		Slug: "workspaces-agy-terms-accepted",
		Description: "Only the platform's owner switches this on: they have accepted Antigravity's terms (https://antigravity.google/terms), so " +
			"it does not ask at its first start on a node (qits-workspaces, qits-5626). Its data use is not part of it: that is kept in the Google account.",
	},
}

// Check refuses a bad slug and a slug that is declared twice.
func Check(toggles []Toggle) error {
	seen := map[string]bool{}
	for _, t := range toggles {
		if !slug.MatchString(t.Slug) {
			return fmt.Errorf("toggle slug %q does not match %s", t.Slug, SlugPattern)
		}
		if seen[t.Slug] {
			return fmt.Errorf("toggle %s is declared more than once", t.Slug)
		}
		seen[t.Slug] = true
	}
	return nil
}
