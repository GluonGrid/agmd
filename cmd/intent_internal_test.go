package cmd

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agmd/pkg/registry"
)

// intentClock runs agmd with taskNow moved by the test.
type intentClock struct {
	t   *testing.T
	now time.Time
	reg *registry.Registry
}

func newIntentClock(t *testing.T) *intentClock {
	t.Helper()
	t.Setenv("AGMD_HOME", filepath.Join(t.TempDir(), "home"))
	t.Setenv("AGMD_ACTOR", "orchestrator")
	t.Setenv("AGMD_TURN_FILE", "")
	c := &intentClock{t: t, now: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	old := taskNow
	taskNow = func() time.Time { return c.now }
	t.Cleanup(func() { taskNow = old })
	reg, err := registry.New()
	if err != nil {
		t.Fatal(err)
	}
	c.reg = reg
	return c
}

func (c *intentClock) run(args ...string) {
	c.t.Helper()
	if err := ExecuteArgs(args); err != nil {
		c.t.Fatalf("agmd %v: %v", args, err)
	}
}

// add files an intent and returns its id (the clock moves between adds:
// the newest is the last).
func (c *intentClock) add(args ...string) string {
	c.t.Helper()
	c.run(append([]string{"intent", "add"}, args...)...)
	all := loadIntents(c.reg)
	return all[len(all)-1].ID
}

func (c *intentClock) status(id string) *Intent {
	c.t.Helper()
	in, err := findIntent(c.reg, id)
	if err != nil {
		c.t.Fatal(err)
	}
	return in
}

func (c *intentClock) due() *intentDueResult {
	c.t.Helper()
	res, err := intentDue(c.reg, false)
	if err != nil {
		c.t.Fatal(err)
	}
	return res
}

// due fires at: once its time has come, and expires what waited too long.
func TestIntentDue_FiresAtAndExpires(t *testing.T) {
	c := newIntentClock(t)
	at := c.add("--when", "at:2026-12-03T12:00:00+01:00", "--do", "ask the user")
	c.now = c.now.Add(10 * time.Second)
	mr := c.add("--when", "mr:r!1:merged", "--do", "x", "--expires", "1d")
	c.now = c.now.Add(10 * time.Second)
	sus := c.add("--suspected", "--do", "I'll look at it", "--expires", "2d")
	if in := c.status(at); in.ExpiresAt != "2026-12-17T10:00:00Z" {
		t.Errorf("at: expires %s, want 14 days from now", in.ExpiresAt)
	}

	c.now = time.Date(2026, 12, 3, 10, 59, 59, 0, time.UTC)
	if res := c.due(); len(res.Due) != 0 {
		t.Fatalf("due before its time: %+v", res.Due[0])
	}
	c.now = time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	res := c.due()
	if len(res.Due) != 1 || res.Due[0].ID != at || res.Due[0].Status != intentFired || res.Due[0].Fired.Event != "clock" {
		t.Fatalf("at 11:00 UTC: %+v", res.Due)
	}
	// Fires once: the next tick lists it again (not delivered), fires nothing.
	c.due()
	if n := countIntentRecords(t, c.reg, at, "intent.fired"); n != 1 {
		t.Fatalf("intent.fired %d times", n)
	}

	c.now = c.now.Add(24 * time.Hour)
	c.due()
	if in := c.status(mr); in.Status != intentExpired || in.Fired == nil || in.Fired.Outcome != outcomeExpired {
		t.Fatalf("mr after a day: %+v", in)
	}
	if in := c.status(sus); in.Status != intentSuspected {
		t.Fatalf("suspected expired early: %+v", in)
	}
	c.now = c.now.Add(24 * time.Hour)
	res = c.due()
	if in := c.status(sus); in.Status != intentExpired {
		t.Fatalf("suspected after two days: %+v", in)
	}
	if len(res.Due) != 3 {
		t.Fatalf("due = %d, want the fired and the two expired", len(res.Due))
	}
	// Renewed: waiting again, not due.
	c.run("intent", "reschedule", mr, "--when", "mr:r!1:merged")
	if in := c.status(mr); in.Status != intentWaiting || in.Fired != nil || in.Delivered != nil {
		t.Fatalf("renewed: %+v", in)
	}
}

// A completion inside its --hold fires a task: intent at the first tick
// after the hold, not before.
func TestIntentDue_TaskCompletionHold(t *testing.T) {
	c := newIntentClock(t)
	c.run("task", "new", "a", "--project", "p", "--content", "x")
	id := c.add("--when", "task:p/a:completed", "--do", "x")
	c.run("task", "status", "a", "completed", "--project", "p", "--hold", "30m")
	c.due()
	if in := c.status(id); in.Status != intentWaiting {
		t.Fatalf("fired inside the hold: %+v", in)
	}
	c.now = c.now.Add(31 * time.Minute)
	c.due()
	if in := c.status(id); in.Status != intentFired || in.Fired.Event != "state" {
		t.Fatalf("after the hold: %+v", in)
	}
}

func countIntentRecords(t *testing.T, reg *registry.Registry, id, typ string) int {
	t.Helper()
	n := 0
	for _, dir := range []string{logNoProjectDir, "p"} {
		for _, f := range journalFiles(filepath.Join(getLogRoot(reg), dir)) {
			recs, _, err := readJournalFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range recs {
				if r.Ref == "intent:"+id && r.Type == typ {
					n++
				}
			}
		}
	}
	return n
}

// --for 90d is accepted also when the clock has a fraction of a second.
func TestIntentAdd_For90DaysOnASubSecondClock(t *testing.T) {
	c := newIntentClock(t)
	c.now = c.now.Add(700 * time.Millisecond)
	id := c.add("--for", "90d", "--do", "x")
	in := c.status(id)
	at, err := time.Parse(time.RFC3339, strings.TrimPrefix(in.When, "at:"))
	if err != nil || !at.After(c.now) || at.Sub(c.now) > maxIntentWindow {
		t.Fatalf("--for 90d: %s (now %s)", in.When, c.now)
	}
	c.now = c.now.Add(300 * time.Millisecond)
	if id := c.add("--for", "1s", "--do", "x"); !strings.HasPrefix(c.status(id).When, "at:") {
		t.Fatal("--for 1s")
	}
}

// An id is free only when no project's folder has it.
func TestIntentIDTaken_LooksInEveryProject(t *testing.T) {
	c := newIntentClock(t)
	c.run("task", "new", "a", "--project", "q", "--content", "x")
	other := c.add("--when", "task:q/a:completed", "--do", "x")
	if !intentIDTaken(c.reg, other) {
		t.Fatalf("%s in intent/q is not seen as taken", other)
	}
	if intentIDTaken(c.reg, "int-20261203-1000-0000") {
		t.Fatal("a free id is taken")
	}
	in := &Intent{Project: "p"}
	if err := assignIntentID(c.reg, in, c.now); err != nil || in.ID == other {
		t.Fatalf("assignIntentID = %q, %v", in.ID, err)
	}
}
