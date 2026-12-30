package rules

import (
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEvaluateAllowsAValidExecution(t *testing.T) {
	got := Evaluate(validInput())
	if !got.Allowed {
		t.Fatalf("expected allowed, got %s/%s: %s", got.Phase, got.Reason, got.Message)
	}
	if got.ResolvedTarget.Namespace != "default" || got.ResolvedTarget.Name != "demo" {
		t.Fatalf("resolved target = %+v", got.ResolvedTarget)
	}
	if got.ResolvedParams["RB_NAMESPACE"] != "default" || got.ResolvedParams["RB_NAME"] != "demo" {
		t.Fatalf("resolved params = %#v", got.ResolvedParams)
	}
}

func TestEvaluateReasons(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Input)
		phase  string
		reason string
	}{
		{
			name: "runbook missing",
			mutate: func(in *Input) {
				in.Runbook = nil
			},
			phase:  PhaseRejected,
			reason: ReasonRunbookNotFound,
		},
		{
			name: "deadline passed",
			mutate: func(in *Input) {
				in.Now = in.Execution.CreationTimestamp.Add(31 * time.Minute)
			},
			phase:  PhaseExpired,
			reason: ReasonStartDeadline,
		},
		{
			name: "alert already cleared",
			mutate: func(in *Input) {
				in.Execution.Spec.Trigger.Source = "alertmanager"
				in.Execution.Annotations = map[string]string{
					v1alpha1.AnnotationAlertStartsAt:   "2026-12-24T08:00:00.412Z",
					v1alpha1.AnnotationAlertResolvedAt: "2026-12-24T08:01:00.107Z",
				}
			},
			phase:  PhaseExpired,
			reason: ReasonAlertResolved,
		},
		{
			name: "runbook not processed",
			mutate: func(in *Input) {
				in.Runbook.Status.Conditions[0].ObservedGeneration = 0
			},
			phase:  PhasePending,
			reason: ReasonWaitingForRunbook,
		},
		{
			name: "runbook not ready",
			mutate: func(in *Input) {
				in.Runbook.Status.Conditions[0].Status = metav1.ConditionFalse
			},
			phase:  PhaseRejected,
			reason: ReasonRunbookNotReady,
		},
		{
			name: "suspended",
			mutate: func(in *Input) {
				in.Runbook.Spec.Suspended = true
			},
			phase:  PhaseRejected,
			reason: ReasonSuspended,
		},
		{
			name: "paused",
			mutate: func(in *Input) {
				in.Runbook.Status.Conditions = append(in.Runbook.Status.Conditions, metav1.Condition{
					Type:   "Paused",
					Status: metav1.ConditionTrue,
					Reason: "ConsecutiveFailures",
				})
			},
			phase:  PhaseRejected,
			reason: ReasonRunbookPaused,
		},
		{
			name: "resume request not processed",
			mutate: func(in *Input) {
				in.Runbook.Annotations = map[string]string{v1alpha1.AnnotationResumeRequest: "resume-1"}
			},
			phase:  PhasePending,
			reason: ReasonWaitingForRunbook,
		},
		{
			name: "total limit reached",
			mutate: func(in *Input) {
				started := in.Now.Add(-time.Minute)
				in.Runbook.Spec.Policy.TotalLimit = v1alpha1.Limit{Count: 1, Window: "1h"}
				in.RunbookExecutions = []ExecutionFact{{Name: "other", Runbook: in.Runbook.Name, StartedAt: &started, Phase: v1alpha1.PhaseSucceeded}}
			},
			phase:  PhaseRejected,
			reason: ReasonTotalLimitReached,
		},
		{
			name: "capacity full",
			mutate: func(in *Input) {
				in.Runbook.Spec.Policy.MaxConcurrent = 1
				in.ActiveExecutions = []ExecutionFact{{Name: "other", Runbook: in.Runbook.Name, Phase: v1alpha1.PhaseRunning}}
			},
			phase:  PhasePending,
			reason: ReasonWaitingForCapacity,
		},
		{
			name: "requester not allowed",
			mutate: func(in *Input) {
				in.Execution.Spec.Trigger.RequestedBy = "someone-else"
			},
			phase:  PhaseRejected,
			reason: ReasonRequesterNotAllowed,
		},
		{
			name: "undeclared parameter",
			mutate: func(in *Input) {
				in.Execution.Spec.Params["RB_OTHER"] = "x"
			},
			phase:  PhaseRejected,
			reason: ReasonInvalidParams,
		},
		{
			name: "missing required parameter",
			mutate: func(in *Input) {
				in.Execution.Spec.Params = nil
			},
			phase:  PhaseRejected,
			reason: ReasonInvalidParams,
		},
		{
			name: "parameter pattern mismatch",
			mutate: func(in *Input) {
				in.Execution.Spec.Params["RB_NAMESPACE"] = "Default"
			},
			phase:  PhaseRejected,
			reason: ReasonInvalidParams,
		},
		{
			name: "namespace missing",
			mutate: func(in *Input) {
				in.NamespaceExists = false
			},
			phase:  PhaseRejected,
			reason: ReasonOutOfScope,
		},
		{
			name: "namespace protected",
			mutate: func(in *Input) {
				in.NamespaceProtected = true
			},
			phase:  PhaseRejected,
			reason: ReasonOutOfScope,
		},
		{
			name: "namespace not included",
			mutate: func(in *Input) {
				in.Runbook.Spec.Policy.Scope.IncludedNamespaces = []v1alpha1.NamePattern{"payments"}
			},
			phase:  PhaseRejected,
			reason: ReasonOutOfScope,
		},
		{
			name: "namespace included and excluded",
			mutate: func(in *Input) {
				in.Runbook.Spec.Policy.Scope.IncludedNamespaces = []v1alpha1.NamePattern{"*"}
				in.Runbook.Spec.Policy.Scope.ExcludedNamespaces = []v1alpha1.NamePattern{"default"}
			},
			phase:  PhaseRejected,
			reason: ReasonOutOfScope,
		},
		{
			name: "lock held by another execution",
			mutate: func(in *Input) {
				in.LockFree = false
			},
			phase:  PhasePending,
			reason: ReasonWaitingForLock,
		},
		{
			name: "limit reached",
			mutate: func(in *Input) {
				started := in.Now.Add(-time.Minute)
				in.PriorExecutions = []PriorExecution{
					{Name: "a", StartedAt: &started},
					{Name: "b", StartedAt: &started},
					{Name: "c", StartedAt: &started},
				}
			},
			phase:  PhaseRejected,
			reason: ReasonLimitReached,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := validInput()
			tt.mutate(&in)
			got := Evaluate(in)
			if got.Phase != tt.phase || got.Reason != tt.reason {
				t.Fatalf("got %s/%s (%s), want %s/%s", got.Phase, got.Reason, got.Message, tt.phase, tt.reason)
			}
		})
	}
}

func TestEvaluateReturnsTheFirstFailingRule(t *testing.T) {
	in := validInput()
	in.Runbook = nil
	in.Now = in.Execution.CreationTimestamp.Add(31 * time.Minute)
	got := Evaluate(in)
	if got.Reason != ReasonRunbookNotFound {
		t.Fatalf("missing runbook must win over an expired deadline, got %s/%s", got.Phase, got.Reason)
	}

	in = validInput()
	in.Now = in.Execution.CreationTimestamp.Add(31 * time.Minute)
	in.Runbook.Spec.Suspended = true
	got = Evaluate(in)
	if got.Reason != ReasonStartDeadline {
		t.Fatalf("expired deadline must win over suspend, got %s/%s", got.Phase, got.Reason)
	}

	in = validInput()
	in.Runbook.Status.Conditions[0].ObservedGeneration = 0
	in.Runbook.Status.Conditions[0].Status = metav1.ConditionFalse
	got = Evaluate(in)
	if got.Reason != ReasonWaitingForRunbook {
		t.Fatalf("unprocessed generation must win over Ready=False, got %s/%s", got.Phase, got.Reason)
	}

	in = validInput()
	in.LockFree = false
	in.Runbook.Spec.Policy.MaxConcurrent = 1
	in.ActiveExecutions = []ExecutionFact{{Name: "other", Runbook: in.Runbook.Name, Phase: v1alpha1.PhaseRunning}}
	got = Evaluate(in)
	if got.Reason != ReasonWaitingForCapacity {
		t.Fatalf("capacity must win over a busy lock, got %s/%s", got.Phase, got.Reason)
	}

	in = validInput()
	in.AlreadyActive = true
	in.Runbook.Spec.Policy.Limit.Count = 1
	started := in.Now.Add(-time.Minute)
	in.PriorExecutions = []PriorExecution{{Name: "old", StartedAt: &started}}
	got = Evaluate(in)
	if !got.Allowed {
		t.Fatalf("an active run must keep its place after the limit is lowered, got %s/%s", got.Phase, got.Reason)
	}
}

func TestMustPause(t *testing.T) {
	rb := validRunbook()
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	failed := func(name string, at time.Time) ExecutionFact {
		return ExecutionFact{Name: name, Runbook: rb.Name, Phase: v1alpha1.PhaseFailed, FinishedAt: &at}
	}
	ok := ExecutionFact{Name: "ok", Runbook: rb.Name, Phase: v1alpha1.PhaseSucceeded, FinishedAt: ptrTime(now.Add(-time.Minute))}
	rejected := ExecutionFact{Name: "no", Runbook: rb.Name, Phase: v1alpha1.PhaseRejected, FinishedAt: ptrTime(now.Add(-30 * time.Second))}

	pause, names := MustPause(rb, []ExecutionFact{
		failed("c", now),
		rejected,
		failed("b", now.Add(-2*time.Minute)),
		failed("a", now.Add(-3*time.Minute)),
	})
	if !pause || len(names) != 3 {
		t.Fatalf("three failures with a rejection between them should pause, got %v %v", pause, names)
	}

	pause, _ = MustPause(rb, []ExecutionFact{failed("c", now), ok, failed("a", now.Add(-3*time.Minute))})
	if pause {
		t.Fatal("a success in between must prevent pausing")
	}

	zero := int32(0)
	rb.Spec.Policy.PauseAfterFailures = &zero
	pause, _ = MustPause(rb, []ExecutionFact{failed("a", now), failed("b", now), failed("c", now)})
	if pause {
		t.Fatal("pauseAfterFailures 0 must turn pausing off")
	}
}

func TestEvaluateExactlyAtDeadlineStillStarts(t *testing.T) {
	in := validInput()
	deadline, err := StartDeadline(in.Execution, in.Runbook)
	if err != nil {
		t.Fatal(err)
	}
	in.Now = deadline
	got := Evaluate(in)
	if !got.Allowed {
		t.Fatalf("exactly at the deadline should still start, got %s/%s", got.Phase, got.Reason)
	}
}

func TestEvaluateStartBeforeShortensDeadline(t *testing.T) {
	in := validInput()
	before := metav1.NewTime(in.Execution.CreationTimestamp.Add(5 * time.Minute))
	in.Execution.Spec.StartBefore = &before
	in.Now = in.Execution.CreationTimestamp.Add(6 * time.Minute)
	got := Evaluate(in)
	if got.Reason != ReasonStartDeadline {
		t.Fatalf("got %s/%s, want %s", got.Phase, got.Reason, ReasonStartDeadline)
	}
}

func TestEvaluateLockHolderPasses(t *testing.T) {
	in := validInput()
	in.LockFree = false
	in.LockHeldByThisExecution = true
	got := Evaluate(in)
	if !got.Allowed {
		t.Fatalf("holder should pass the lock check, got %s/%s", got.Phase, got.Reason)
	}
}

func TestEvaluateExactlyAtLimit(t *testing.T) {
	in := validInput()
	started := in.Now.Add(-time.Minute)
	in.PriorExecutions = []PriorExecution{
		{Name: "a", StartedAt: &started},
		{Name: "b", StartedAt: &started},
	}
	if got := Evaluate(in); !got.Allowed {
		t.Fatalf("two starts with limit 3 should pass, got %s/%s", got.Phase, got.Reason)
	}
	in.PriorExecutions = append(in.PriorExecutions, PriorExecution{Name: "c", StartedAt: &started})
	if got := Evaluate(in); got.Reason != ReasonLimitReached {
		t.Fatalf("exactly at the limit should reject, got %s/%s", got.Phase, got.Reason)
	}
}

func TestEvaluateLimitIgnoresUnstartedAndCurrent(t *testing.T) {
	in := validInput()
	started := in.Now.Add(-time.Minute)
	in.PriorExecutions = []PriorExecution{
		{Name: in.Execution.Name, StartedAt: &started},
		{Name: "waiting", StartedAt: nil},
		{Name: "old", StartedAt: ptrTime(in.Now.Add(-25 * time.Hour))},
	}
	if got := Evaluate(in); !got.Allowed {
		t.Fatalf("unstarted, current and expired starts should not count, got %s/%s", got.Phase, got.Reason)
	}
}

func TestResolveParams(t *testing.T) {
	rb := validRunbook()

	t.Run("missing required", func(t *testing.T) {
		_, err := ResolveParams(rb, nil)
		if err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("default applied", func(t *testing.T) {
		got, err := ResolveParams(rb, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default"})
		if err != nil {
			t.Fatal(err)
		}
		if got["RB_NAME"] != "demo" {
			t.Fatalf("default = %q", got["RB_NAME"])
		}
	})
	t.Run("pattern must match entire value", func(t *testing.T) {
		_, err := ResolveParams(rb, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "Default"})
		if err == nil {
			t.Fatal("expected pattern failure")
		}
	})
	t.Run("default must match the pattern", func(t *testing.T) {
		bad := "BAD"
		rb := validRunbook()
		rb.Spec.Params[1].Default = &bad
		_, err := ResolveParams(rb, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default"})
		if err == nil {
			t.Fatal("expected default pattern failure")
		}
	})
	t.Run("optional unset is omitted", func(t *testing.T) {
		rb := validRunbook()
		rb.Spec.Params = append(rb.Spec.Params, v1alpha1.Param{
			Name:    "RB_OPTIONAL",
			Pattern: "[a-z]+",
		})
		got, err := ResolveParams(rb, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default"})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := got["RB_OPTIONAL"]; ok {
			t.Fatal("optional unset parameter should be omitted")
		}
	})
}

func TestResolveTarget(t *testing.T) {
	target := v1alpha1.Target{Namespace: "$(RB_NAMESPACE)", Kind: "Deployment", Name: "$(RB_NAME)-worker"}
	got, err := ResolveTarget(target, map[string]string{"RB_NAMESPACE": "default", "RB_NAME": "api"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Namespace != "default" || got.Name != "api-worker" {
		t.Fatalf("got %+v", got)
	}

	if _, err := ResolveTarget(target, map[string]string{"RB_NAMESPACE": "default"}); err == nil {
		t.Fatal("missing placeholder value should fail")
	}
	if _, err := ResolveTarget(v1alpha1.Target{Namespace: "default", Kind: "deployment", Name: "api"}, nil); err == nil {
		t.Fatal("invalid kind should fail")
	}
	if _, err := ResolveTarget(v1alpha1.Target{Namespace: "Default", Kind: "Deployment", Name: "api"}, nil); err == nil {
		t.Fatal("invalid namespace should fail")
	}
}

func TestCheckParams(t *testing.T) {
	if err := CheckParams(validRunbook()); err != nil {
		t.Fatal(err)
	}

	rb := validRunbook()
	rb.Spec.Params[0].Pattern = "("
	if err := CheckParams(rb); err == nil {
		t.Fatal("uncompilable pattern should fail")
	}

	rb = validRunbook()
	bad := "BAD"
	rb.Spec.Params[1].Default = &bad
	if err := CheckParams(rb); err == nil {
		t.Fatal("default that misses the pattern should fail")
	}
}

func TestUnknownPlaceholders(t *testing.T) {
	rb := validRunbook()
	rb.Spec.Target.Name = "$(RB_MISSING)"
	got := UnknownPlaceholders(rb)
	if len(got) != 1 || got[0] != "RB_MISSING" {
		t.Fatalf("got %#v", got)
	}
	if got := UnknownPlaceholders(validRunbook()); len(got) != 0 {
		t.Fatalf("declared placeholders should be known, got %#v", got)
	}
}

func TestMatchScopeIncludeAndExclude(t *testing.T) {
	target := v1alpha1.Target{Namespace: "payments", Kind: "Deployment", Name: "api"}
	scope := v1alpha1.Scope{
		IncludedNamespaces: []v1alpha1.NamePattern{"pay*"},
		ExcludedNamespaces: []v1alpha1.NamePattern{"payments"},
	}
	if err := MatchScope(scope, target, nil); err == nil {
		t.Fatal("exclude must win when a namespace is both included and excluded")
	}

	scope.ExcludedNamespaces = nil
	if err := MatchScope(scope, target, nil); err != nil {
		t.Fatal(err)
	}

	scope.IncludedResources = []v1alpha1.ResourceMatch{{Kind: "Deployment", Name: "api"}}
	scope.ExcludedResources = []v1alpha1.ResourceMatch{{Kind: "Deployment", Name: "api"}}
	if err := MatchScope(scope, target, nil); err == nil {
		t.Fatal("excluded resource must win")
	}

	included := v1alpha1.Target{Namespace: "payments", Kind: "Deployment", Name: "api"}
	scope = v1alpha1.Scope{IncludedNamespaces: []v1alpha1.NamePattern{"pay*"}}
	if err := MatchScope(scope, included, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMatchScopeNamespaceSelector(t *testing.T) {
	scope := v1alpha1.Scope{
		IncludedNamespaces: []v1alpha1.NamePattern{"*"},
		NamespaceSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{"team": "payments"}},
	}
	target := v1alpha1.Target{Namespace: "payments", Kind: "Deployment", Name: "api"}
	if err := MatchScope(scope, target, map[string]string{"team": "other"}); err == nil {
		t.Fatal("selector mismatch should fail")
	}
	if err := MatchScope(scope, target, map[string]string{"team": "payments"}); err != nil {
		t.Fatal(err)
	}
}

func TestNamespaceProtected(t *testing.T) {
	entries := []string{"kube-*", "openshift", "openshift-*", "argocd", "runbooks", "bookrunner-system"}
	for _, name := range []string{"kube-system", "openshift", "openshift-infra", "argocd", "runbooks"} {
		if !NamespaceProtected(name, entries) {
			t.Errorf("%s should be protected", name)
		}
	}
	if NamespaceProtected("default", entries) {
		t.Fatal("default should not be protected")
	}
}

func validInput() Input {
	created := metav1.NewTime(time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC))
	return Input{
		Now:             created.Add(time.Minute),
		Execution:       validExecution(created),
		Runbook:         validRunbook(),
		NamespaceExists: true,
		NamespaceLabels: map[string]string{},
		LockFree:        true,
	}
}

func validRunbook() *v1alpha1.Runbook {
	nameDefault := "demo"
	return &v1alpha1.Runbook{
		ObjectMeta: metav1.ObjectMeta{Name: "sample-success", Namespace: "runbooks", Generation: 1},
		Spec: v1alpha1.RunbookSpec{
			Description: "sample",
			Owner:       "bookrunner",
			Params: []v1alpha1.Param{
				{Name: "RB_NAMESPACE", Required: true, Pattern: "[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?"},
				{Name: "RB_NAME", Default: &nameDefault, Pattern: "[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?"},
			},
			Target: v1alpha1.Target{Namespace: "$(RB_NAMESPACE)", Kind: "Deployment", Name: "$(RB_NAME)"},
			Policy: v1alpha1.Policy{
				AllowedRequesters: []v1alpha1.Requester{"kubernetes-admin"},
				Scope:             v1alpha1.Scope{IncludedNamespaces: []v1alpha1.NamePattern{"*"}},
				Limit:             v1alpha1.Limit{Count: 3, Window: "24h"},
				StartWithin:       "30m",
				Mode:              v1alpha1.ModeDryRun,
			},
			Job: v1alpha1.RunbookJob{
				Image:           "example:dev",
				ClusterRoleName: "rb-sample",
				Script:          "echo RB_DRY_RUN",
			},
		},
		Status: v1alpha1.RunbookStatus{
			Conditions: []metav1.Condition{{
				Type:               readyCondition,
				Status:             metav1.ConditionTrue,
				Reason:             "Ready",
				Message:            "ok",
				ObservedGeneration: 1,
				LastTransitionTime: metav1.Now(),
			}},
		},
	}
}

func validExecution(created metav1.Time) *v1alpha1.RunbookExecution {
	return &v1alpha1.RunbookExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "sample-success-1",
			Namespace:         "runbooks",
			CreationTimestamp: created,
		},
		Spec: v1alpha1.RunbookExecutionSpec{
			RunbookRef: "sample-success",
			Params:     map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default"},
			Trigger: v1alpha1.Trigger{
				Source:      "manual",
				RequestedBy: "kubernetes-admin",
			},
		},
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
