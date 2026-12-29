package main

import (
	"testing"
	"time"
)

func TestRollingStart(t *testing.T) {
	at := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 15, 0, 0, 0, time.Local) }
	if got, want := rollingStart(at(10, 20)), time.Date(2026, 10, 1, 0, 0, 0, 0, time.Local); !got.Equal(want) {
		t.Errorf("mid-month: %v, want the month's start %v", got, want)
	}
	if got, want := rollingStart(at(10, 3)), at(9, 26); !got.Equal(want) {
		t.Errorf("early in the month: %v, want seven days back %v", got, want)
	}
}
