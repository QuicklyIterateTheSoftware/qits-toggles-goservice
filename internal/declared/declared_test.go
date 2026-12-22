package declared

import (
	"strings"
	"testing"
)

func TestTheDeclaredTogglesAreWellFormed(t *testing.T) {
	if err := Check(Toggles); err != nil {
		t.Fatal(err)
	}
	if Toggles[0].Slug != "toggles-smoke" {
		t.Fatal("the smoke toggle is not declared")
	}
}

func TestCheck(t *testing.T) {
	for _, good := range []string{"ab", "new-release-page", "a" + strings.Repeat("b", 62)} {
		if err := Check([]Toggle{{Slug: good}}); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{"", "a", "New-page", "1page", "-page", "page_one", "page one", "ab\n", "a" + strings.Repeat("b", 63)} {
		if Check([]Toggle{{Slug: bad}}) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	err := Check([]Toggle{{Slug: "twice"}, {Slug: "once"}, {Slug: "twice"}})
	if err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("a duplicate: %v", err)
	}
}
