package scheduler

import (
	"testing"
	"time"
)

func TestParseMonthlyRule(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Helsinki")
	if err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 12, 4, 10, 0, 0, 0, loc)

	t.Run("first-monday", func(t *testing.T) {
		r, err := ParseMonthlyRule("first-monday 09:00", loc)
		if err != nil {
			t.Fatal(err)
		}
		got := r.Next(base)
		// Dec 2026 first Monday is Dec 7
		want := time.Date(2026, 12, 7, 9, 0, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("last-friday", func(t *testing.T) {
		r, err := ParseMonthlyRule("last-friday 18:00", loc)
		if err != nil {
			t.Fatal(err)
		}
		got := r.Next(base)
		// Dec 2026 last Friday is Dec 25
		want := time.Date(2026, 12, 25, 18, 0, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("day-1 wraps to next month", func(t *testing.T) {
		r, err := ParseMonthlyRule("day-1 09:00", loc)
		if err != nil {
			t.Fatal(err)
		}
		got := r.Next(base)
		want := time.Date(2027, 1, 1, 9, 0, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("standard cron fallback", func(t *testing.T) {
		r, err := ParseMonthlyRule("0 9 1 * *", loc)
		if err != nil {
			t.Fatal(err)
		}
		got := r.Next(base)
		want := time.Date(2027, 1, 1, 9, 0, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestIsInQuietHours(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Helsinki")
	if !IsInQuietHours(time.Date(2026, 12, 4, 23, 30, 0, 0, loc), "22:00", "07:00", loc) {
		t.Fatal("expected 23:30 in 22:00-07:00")
	}
	if !IsInQuietHours(time.Date(2026, 12, 4, 6, 45, 0, 0, loc), "22:00", "07:00", loc) {
		t.Fatal("expected 06:45 in 22:00-07:00")
	}
	if IsInQuietHours(time.Date(2026, 12, 4, 14, 0, 0, 0, loc), "22:00", "07:00", loc) {
		t.Fatal("expected 14:00 not in 22:00-07:00")
	}
}
