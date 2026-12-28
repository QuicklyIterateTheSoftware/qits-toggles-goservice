package announce

import (
	"testing"

	"qits.wohlben.eu/qits-eventstream-golib"
	"qits.wohlben.eu/qits-eventstream-golib/eventrule"
)

// published are the events this service builds; TestEveryPublishedEventHasAKeep counts them.
var published = map[string]eventstream.Keep{Event: Keep}

// Every event of this service, and who acts on it (qits-5566).
func TestWhatMayGoOnQitsEvents(t *testing.T) {
	eventrule.Check(t, published, map[string]eventrule.Event{
		Event: {Kind: eventrule.Change, ActedOnBy: "qits-deployments, which decides anew on what it holds",
			States: eventrule.ValuesOf(t, "../store", "Change")},
	})
}
