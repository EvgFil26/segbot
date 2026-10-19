package domain

import "testing"

func TestCanTransition(t *testing.T) {
	cases := []struct {
		from, to JobStatus
		want     bool
	}{
		{JobQueued, JobParsing, true},
		{JobParsing, JobRunning, true},
		{JobRunning, JobDone, true},
		{JobQueued, JobFailed, true},
		{JobRunning, JobFailed, true},
		{JobQueued, JobRunning, false},
		{JobRunning, JobParsing, false},
		{JobDone, JobFailed, false},
		{JobFailed, JobDone, false},
	}
	for _, c := range cases {
		if got := c.from.CanTransition(c.to); got != c.want {
			t.Errorf("%s → %s: got %v, want %v", c.from, c.to, got, c.want)
		}
	}
}
