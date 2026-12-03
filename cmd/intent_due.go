package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"agmd/pkg/registry"

	"github.com/spf13/cobra"
)

// `intent due` is agent-run's tick (design 4.2). agmd has no process of its
// own: the tick fires the at: intents whose time has come, re-reads the
// tasks of task: and human: intents (a completion whose --hold is over),
// sets expired, makes a check: or --auto filed by anyone but the
// orchestrator or the user invalid, runs the check: commands with
// --run-checks, and prints what is to be delivered and what agent-run
// still has to look up.

var intentDueCmd = &cobra.Command{
	Use:   "due",
	Short: "agent-run's tick: fire what is due, expire, list what to deliver",
	Long: `agent-run's tick. Fires at: intents whose time has come and task: or
human: intents whose task is done (a --hold over), sets expired those past
expires_at, sets invalid a check: or --auto not filed by the orchestrator or
the user, and with --run-checks runs the check: commands (sh -c, 20 s, the
first 2 KB of output; exit 0 fires).

Prints "due": the fired, running, expired and invalid intents not yet
delivered (agent-run delivers each, then 'intent delivered <id>'), and
"unchecked": waiting event intents whose lookback agent-run still owes
(then 'intent checked <id>').`,
	Args: cobra.NoArgs,
	RunE: runIntentDue,
}

func init() {
	intentDueCmd.Flags().BoolVar(&intentRunChecks, "run-checks", false, "Also run the check: commands")
	intentDueCmd.Flags().BoolVar(&taskJSON, "json", false, "Output as JSON")
}

const (
	intentCheckTimeout = 20 * time.Second
	intentCheckOutput  = 2048
	intentCheckWorkers = 4
)

type intentDueResult struct {
	Due       []*Intent `json:"due"`
	Unchecked []*Intent `json:"unchecked"`
}

func runIntentDue(cmd *cobra.Command, args []string) error {
	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	res, err := intentDue(reg, intentRunChecks)
	if err != nil {
		return err
	}
	if taskJSON {
		return printJSON(res)
	}
	if len(res.Due) == 0 && len(res.Unchecked) == 0 {
		fmt.Println("Nothing due.")
	}
	for _, in := range res.Due {
		fmt.Println("due  " + formatIntentLine(in))
	}
	for _, in := range res.Unchecked {
		fmt.Println("unchecked  " + formatIntentLine(in))
	}
	return nil
}

// intentDue is one tick. The check: commands run without the intent lock;
// one that passed fires its intent only if it still waits on the same
// trigger.
func intentDue(reg *registry.Registry, runChecks bool) (*intentDueResult, error) {
	var checks []*Intent
	err := withIntentLock(reg, func() {
		now := taskNow().UTC()
		for _, in := range loadIntents(reg) {
			recs := tickIntent(reg, in, now)
			if len(recs) > 0 {
				if err := saveIntent(reg, in, now); err != nil {
					fmt.Fprintf(os.Stderr, "warning: intent %s: %v\n", in.ID, err)
					continue
				}
				writeIntentRecords(reg, recs)
			}
			if runChecks && in.Status == intentWaiting && strings.HasPrefix(in.When, "check:") {
				checks = append(checks, in)
			}
		}
	})
	if err != nil {
		return nil, err
	}

	if len(checks) > 0 {
		passed := runIntentChecks(checks)
		err = withIntentLock(reg, func() {
			now := taskNow().UTC()
			for _, p := range passed {
				in, err := findIntent(reg, p.in.ID)
				if err != nil || in.Status != intentWaiting || in.When != p.in.When {
					continue
				}
				detail := "check passed"
				if p.output != "" {
					detail += ": " + p.output
				}
				rec := fireIntent(in, outcomePositive, "check", detail, now)
				if err := saveIntent(reg, in, now); err != nil {
					fmt.Fprintf(os.Stderr, "warning: intent %s: %v\n", in.ID, err)
					continue
				}
				writeIntentRecords(reg, []*logRecord{rec})
			}
		})
		if err != nil {
			return nil, err
		}
	}

	res := &intentDueResult{Due: []*Intent{}, Unchecked: []*Intent{}}
	for _, in := range loadIntents(reg) {
		switch {
		case in.Delivered == nil && (in.Status == intentFired || in.Status == intentRunning ||
			in.Status == intentExpired || in.Status == intentInvalid):
			res.Due = append(res.Due, in)
		case in.Status == intentWaiting && in.Checked == nil:
			res.Unchecked = append(res.Unchecked, in)
		}
	}
	return res, nil
}

func withIntentLock(reg *registry.Registry, fn func()) error {
	unlock, err := lockIntents(reg)
	if err != nil {
		return err
	}
	defer unlock()
	fn()
	return nil
}

// tickIntent applies the clock to one intent and returns the records of
// what changed.
func tickIntent(reg *registry.Registry, in *Intent, now time.Time) []*logRecord {
	if in.Status == intentWaiting || in.Status == intentFired {
		reason := ""
		switch {
		case strings.HasPrefix(in.When, "check:") && !checkAllowed(in):
			reason = "a check: trigger set by " + triggerAuthor(in) + ", not by the orchestrator or the user"
		case in.Auto != "" && !autoAllowed(in):
			reason = "an --auto filed by " + in.CreatedBy + " (trigger set by " + triggerAuthor(in) + "), not by the orchestrator or the user"
		}
		if reason != "" {
			in.Reason, in.Delivered = reason, nil
			return []*logRecord{setIntentStatus(in, intentInvalid, "intent.invalid", in.Reason, nil)}
		}
	}
	if in.Status == intentWaiting {
		if tr, err := parseTrigger(in.When); err == nil {
			switch {
			case tr.Kind == "at" && !now.Before(tr.At):
				return []*logRecord{fireIntent(in, outcomePositive, "clock", "time reached: "+tr.At.Format(time.RFC3339), now)}
			case tr.taskBased():
				if recs := settleTaskIntent(reg, in, tr, nil, now); len(recs) > 0 {
					return recs // fired, or moved to the task that replaced its task
				}
			}
		}
	}
	if in.Status == intentWaiting || in.Status == intentSuspected {
		expires, err := time.Parse(time.RFC3339, in.ExpiresAt)
		if err == nil && !now.Before(expires) {
			in.Fired = &intentFiring{T: taskTimestamp(now), Event: "clock", Outcome: outcomeExpired, Detail: "waited since " + in.CreatedAt}
			in.Delivered = nil
			return []*logRecord{setIntentStatus(in, intentExpired, "intent.expired", "waited for "+in.When+" since "+in.CreatedAt, nil)}
		}
	}
	return nil
}

type intentCheckPass struct {
	in     *Intent
	output string
}

// runIntentChecks runs the check: commands, a few at a time, and returns
// those that exited 0.
func runIntentChecks(checks []*Intent) []intentCheckPass {
	var (
		mu     sync.Mutex
		passed []intentCheckPass
		wg     sync.WaitGroup
		sem    = make(chan struct{}, intentCheckWorkers)
	)
	for _, in := range checks {
		wg.Add(1)
		sem <- struct{}{}
		go func(in *Intent) {
			defer wg.Done()
			defer func() { <-sem }()
			ok, out := runIntentCheck(in)
			if ok {
				mu.Lock()
				passed = append(passed, intentCheckPass{in: in, output: out})
				mu.Unlock()
			}
		}(in)
	}
	wg.Wait()
	return passed
}

// runIntentCheck runs one check: command as task check does (own process
// group, killed on timeout). Exit 0 within the time: true and the output's
// first line.
func runIntentCheck(in *Intent) (bool, string) {
	ctx, cancel := context.WithTimeout(context.Background(), intentCheckTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, "sh", "-c", strings.TrimPrefix(in.When, "check:"))
	c.Env = append(os.Environ(), "AGMD_INTENT="+in.ID, "AGMD_PROJECT="+in.Project, "AGMD_TASK="+in.Task)
	out := &cappedBuffer{max: intentCheckOutput}
	c.Stdout, c.Stderr = out, out
	c.WaitDelay = time.Second
	checkProcessGroup(c)
	err := c.Run()
	if ctx.Err() != nil || err != nil {
		return false, ""
	}
	return true, firstOutputLine(string(out.buf))
}

// cappedBuffer keeps the first max bytes and drops the rest.
type cappedBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.max - len(b.buf); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		b.buf = append(b.buf, p[:room]...)
	}
	return len(p), nil
}
