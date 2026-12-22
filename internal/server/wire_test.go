package server

import (
	"encoding/json"
	"testing"
	"time"
)

func TestInstantKeepsNanoseconds(t *testing.T) {
	raw, err := json.Marshal(instant(time.Date(2026, 1, 2, 3, 4, 5, 60, time.FixedZone("", 3600))))
	if err != nil || string(raw) != `"2026-01-02T02:04:05.000000060Z"` {
		t.Fatalf("%s, %v", raw, err)
	}
}
