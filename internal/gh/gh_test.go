package gh

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v92/github"
)

func TestRefuse(t *testing.T) {
	c := &Client{owners: map[string]bool{"some-user": true}}
	cases := []struct {
		account, selection string
		served             bool
	}{
		{"some-user", "selected", true},
		{"Some-User", "selected", true},
		{"some-user", "all", false},
		{"stranger", "selected", false},
		{"", "selected", false},
	}
	for _, tc := range cases {
		if got := c.refuse(tc.account, tc.selection) == ""; got != tc.served {
			t.Errorf("refuse(%q, %q) served=%v, want %v", tc.account, tc.selection, got, tc.served)
		}
	}
}

func TestRunJobsStillGood(t *testing.T) {
	t0 := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	r := runJobs{fetched: t0}
	if !r.stillGood(t0.Add(jobsMaxAge - time.Second)) {
		t.Error("a fetch younger than jobsMaxAge isn't reused")
	}
	if r.stillGood(t0.Add(jobsMaxAge)) {
		t.Error("a fetch jobsMaxAge old is reused")
	}
}

// fakeGitHub serves one repo's runs by status, each with one queued job
// whose ID is the run's times ten, and counts the calls by path or status.
func fakeGitHub(t *testing.T, runs map[string][]int64) (*Client, map[string]int) {
	t.Helper()
	calls := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var run int64
		if _, err := fmt.Sscanf(r.URL.Path, "/repos/some-user/repo/actions/runs/%d/jobs", &run); err == nil {
			calls["jobs"]++
			fmt.Fprintf(w, `{"jobs":[{"id":%d,"status":"queued"},{"id":%d,"status":"completed"}]}`, run*10, run*10+1)
			return
		}
		status := r.URL.Query().Get("status")
		calls[status]++
		var out []string
		for _, id := range runs[status] {
			out = append(out, fmt.Sprintf(`{"id":%d}`, id))
		}
		fmt.Fprintf(w, `{"workflow_runs":[%s]}`, strings.Join(out, ","))
	}))
	t.Cleanup(srv.Close)
	base := srv.URL + "/"
	cl, err := github.NewClient(github.WithURLs(&base, nil))
	if err != nil {
		t.Fatal(err)
	}
	return &Client{
		owners:  map[string]bool{"some-user": true},
		byOwner: map[string]*github.Client{"some-user": cl},
		runs:    map[string]map[int64]runJobs{},
		pending: map[string]runList{},
	}, calls
}

func queuedIDs(t *testing.T, c *Client) string {
	t.Helper()
	jobs, err := c.QueuedJobs(t.Context(), "some-user/repo")
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}
	return fmt.Sprint(ids)
}

func TestQueuedJobsReadsPendingRuns(t *testing.T) {
	c, _ := fakeGitHub(t, map[string][]int64{"queued": {1}, "in_progress": {2}, "pending": {3}})
	if got := queuedIDs(t, c); got != "[10 20 30]" {
		t.Errorf("jobs %s, want one from each run state", got)
	}
}

func TestQueuedJobsListsARunOnce(t *testing.T) {
	c, _ := fakeGitHub(t, map[string][]int64{"in_progress": {1}, "pending": {1}})
	if got := queuedIDs(t, c); got != "[10]" {
		t.Errorf("jobs %s, want a run in two lists counted once", got)
	}
}

func TestQueuedJobsReadsARunAgainOnceItStarts(t *testing.T) {
	runs := map[string][]int64{"pending": {1}}
	c, calls := fakeGitHub(t, runs)
	queuedIDs(t, c)
	runs["pending"], runs["queued"] = nil, []int64{1}
	if got := queuedIDs(t, c); got != "[10]" || calls["jobs"] != 2 {
		t.Errorf("jobs %s, calls %v, want the jobs read again and listed once", got, calls)
	}
}

func TestQueuedJobsReusesThePendingList(t *testing.T) {
	c, calls := fakeGitHub(t, map[string][]int64{"pending": {1}})
	for range 3 {
		if got := queuedIDs(t, c); got != "[10]" {
			t.Fatalf("jobs %s, want the pending run's on every poll", got)
		}
	}
	if calls["pending"] != 1 || calls["queued"] != 3 || calls["jobs"] != 1 {
		t.Errorf("calls %v, want pending and jobs read once over three polls", calls)
	}
	c.pending["some-user/repo"] = runList{fetched: time.Now().Add(-jobsMaxAge)}
	queuedIDs(t, c)
	if calls["pending"] != 2 {
		t.Errorf("calls %v, want a list jobsMaxAge old read again", calls)
	}
}
