package server

import (
	"testing"
	"time"
)

func TestInstantKeepsNanoseconds(t *testing.T) {
	raw := instant(time.Date(2026, 1, 2, 3, 4, 5, 60, time.FixedZone("", 3600)))
	if string(raw) != `"2026-01-02T02:04:05.000000060Z"` {
		t.Fatalf("%s", raw)
	}
}
