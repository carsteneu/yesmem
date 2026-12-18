package setup

import (
	"errors"
	"testing"
	"time"
)

// scriptedPoll returns a poll func that replays seq in order, then repeats
// the last element forever.
func scriptedPoll(seq []*indexStatus) func() (*indexStatus, error) {
	i := 0
	return func() (*indexStatus, error) {
		if i >= len(seq) {
			return seq[len(seq)-1], nil
		}
		s := seq[i]
		i++
		return s, nil
	}
}

func TestWatchImportProgressWithPoll(t *testing.T) {
	empty := &indexStatus{Running: false, Total: 0, Done: 0, Skipped: 0}

	cases := []struct {
		name       string
		seq        []*indexStatus
		timeout    time.Duration
		want       int
		wantFast   bool // must return well under the timeout
		maxElapsed time.Duration
	}{
		{
			name:    "never started and nothing to import returns fast",
			seq:     []*indexStatus{empty},
			timeout: 90 * time.Second,
			want:    0, wantFast: true, maxElapsed: 60 * time.Second,
		},
		{
			name: "running then finished returns processed count",
			seq: []*indexStatus{
				{Running: true, Total: 10, Done: 3, Skipped: 0},
				{Running: true, Total: 10, Done: 7, Skipped: 1},
				{Running: false, Total: 10, Done: 10, Skipped: 2},
			},
			timeout: 30 * time.Second,
			want:    8,
		},
		{
			name:    "never finishing still times out with 0",
			seq:     []*indexStatus{{Running: true, Total: 10, Done: 3, Skipped: 0}},
			timeout: 2 * time.Second,
			want:    0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			got := watchImportProgressWithPoll(tc.timeout, scriptedPoll(tc.seq))
			elapsed := time.Since(start)
			if got != tc.want {
				t.Errorf("got %d, want %d (elapsed %s)", got, tc.want, elapsed)
			}
			if tc.wantFast && elapsed > tc.maxElapsed {
				t.Errorf("returned after %s, want well under timeout %s (max %s)", elapsed, tc.timeout, tc.maxElapsed)
			}
		})
	}
}

func TestWatchImportProgressWithPollDaemonErrorsDoNotTripEmptyDetection(t *testing.T) {
	calls := 0
	poll := func() (*indexStatus, error) {
		calls++
		if calls <= emptyImportPolls+2 {
			return nil, errors.New("daemon not ready")
		}
		return &indexStatus{Running: false, Total: 5, Done: 5, Skipped: 1}, nil
	}
	got := watchImportProgressWithPoll(90*time.Second, poll)
	if got != 4 {
		t.Errorf("got %d, want 4 (5 done - 1 skipped)", got)
	}
}

// The empty-import grace must absorb the daemon startup window: the socket
// serves before the indexing goroutine sets running=true (daemon.go), so a
// burst of empty polls followed by Running=true must NOT conclude "nothing
// to import". Pins the boundary so lowering the constant fails loudly.
func TestWatchImportProgressWithPollEmptyBurstThenRunning(t *testing.T) {
	empty := &indexStatus{Running: false, Total: 0, Done: 0, Skipped: 0}
	seq := make([]*indexStatus, 0, emptyImportPolls+2)
	for i := 0; i < emptyImportPolls-1; i++ {
		seq = append(seq, empty)
	}
	seq = append(seq,
		&indexStatus{Running: true, Total: 4, Done: 2, Skipped: 0},
		&indexStatus{Running: false, Total: 4, Done: 4, Skipped: 1},
	)
	got := watchImportProgressWithPoll(90*time.Second, scriptedPoll(seq))
	if got != 3 {
		t.Errorf("got %d, want 3 (4 done - 1 skipped); empty burst must not trip the grace", got)
	}
}

// Flapping empty/non-empty polls must reset the counter: only CONSECUTIVE
// empty polls count toward the grace.
func TestWatchImportProgressWithPollFlappingResetsEmptyCounter(t *testing.T) {
	empty := &indexStatus{Running: false, Total: 0, Done: 0, Skipped: 0}
	other := &indexStatus{Running: false, Total: 7, Done: 0, Skipped: 0}
	seq := make([]*indexStatus, 0, 2*emptyImportPolls)
	for i := 0; i < emptyImportPolls; i++ {
		seq = append(seq, empty, other)
	}
	seq = append(seq, &indexStatus{Running: false, Total: 7, Done: 7, Skipped: 2})
	got := watchImportProgressWithPoll(90*time.Second, scriptedPoll(seq))
	if got != 5 {
		t.Errorf("got %d, want 5 (7 done - 2 skipped); flapping must reset the counter", got)
	}
}

// A poll returning (nil, nil) must not panic the watcher.
func TestWatchImportProgressWithPollNilStatus(t *testing.T) {
	calls := 0
	poll := func() (*indexStatus, error) {
		calls++
		if calls <= 2 {
			return nil, nil
		}
		return &indexStatus{Running: false, Total: 3, Done: 3, Skipped: 0}, nil
	}
	got := watchImportProgressWithPoll(30*time.Second, poll)
	if got != 3 {
		t.Errorf("got %d, want 3", got)
	}
}
