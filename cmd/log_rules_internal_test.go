package cmd

import "testing"

// agmd's own records never reach a rule, whatever their name.
func TestRuleFor_OwnRecordsHaveNoRule(t *testing.T) {
	for _, typ := range []string{"task.status", "task.claimed", "task.released", "task.commented",
		"rule.refused", "rule.would", "intent.fired", "task.mr.merged", "rule.job.queued"} {
		if ruleFor(typ) != nil {
			t.Errorf("ruleFor(%q) is a rule", typ)
		}
	}
	for typ := range logRules {
		if ruleFor(typ) == nil || !logEventTypes[typ] {
			t.Errorf("%s: a rule must be for a type log add accepts", typ)
		}
	}
}

// The hold names are agent-run's follow_wf (tasks.py: slug(repo, 30)).
func TestMRHold_MatchesAgentRun(t *testing.T) {
	cases := map[string]string{
		"agents":      "in-review-agents-mr84",
		"Agents.Repo": "in-review-agents-repo-mr84",
		"--x__y--":    "in-review-x-y-mr84",
		"":            "in-review-repo-mr84",
		"a-very-long-repository-name-over-thirty": "in-review-a-very-long-repository-name-ov-mr84",
	}
	for repo, want := range cases {
		if got := mrHold("in-review", repo, "84"); got != want {
			t.Errorf("mrHold(%q) = %q, want %q", repo, got, want)
		}
	}
}
