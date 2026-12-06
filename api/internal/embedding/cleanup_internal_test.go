package embedding

import (
	"testing"
	"time"
)

func TestDailyRunsAtTheHourInTheAPIsZone(t *testing.T) {
	loc := time.FixedZone("test", -6*3600)
	at := func(month time.Month, day, hour, minute int) time.Time {
		return time.Date(2026, month, day, hour, minute, 0, 0, loc)
	}
	for _, tt := range []struct{ now, want time.Time }{
		{at(12, 5, 1, 0), at(12, 5, CleanupHour, 0)},
		{at(12, 5, CleanupHour, 0), at(12, 6, CleanupHour, 0)},
		{at(12, 5, CleanupHour, 1), at(12, 6, CleanupHour, 0)},
		{at(12, 31, 23, 0), time.Date(2027, 1, 1, CleanupHour, 0, 0, 0, loc)},
	} {
		if got := (daily{CleanupHour}).Next(tt.now); !got.Equal(tt.want) {
			t.Errorf("next after %v: %v, want %v", tt.now, got, tt.want)
		}
	}
}
