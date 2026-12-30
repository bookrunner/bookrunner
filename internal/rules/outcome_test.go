package rules

import (
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

func TestDecideOutcomeTable(t *testing.T) {
	started := time.Date(2027, 1, 12, 3, 12, 0, 0, time.UTC)
	finished := time.Date(2027, 1, 12, 3, 14, 0, 0, time.UTC)
	window := 15 * time.Minute

	sameSecond := DecideOutcome(finished, started, finished, window, "2027-01-12T03:12:00.900Z")
	if !sameSecond.Ready || sameSecond.Result != v1alpha1.OutcomeAlreadyResolved {
		t.Fatalf("same second = %+v", sameSecond)
	}

	inWindow := DecideOutcome(finished, started, finished, window, "2027-01-12T03:29:00.100Z")
	if !inWindow.Ready || inWindow.Result != v1alpha1.OutcomeResolved {
		t.Fatalf("last second of window = %+v", inWindow)
	}

	afterWindow := DecideOutcome(finished, started, finished, window, "2027-01-12T03:29:01Z")
	if !afterWindow.Ready || afterWindow.Result != v1alpha1.OutcomeNotResolved || afterWindow.AlertResolvedAt == nil {
		t.Fatalf("first second after window = %+v", afterWindow)
	}

	waiting := DecideOutcome(finished.Add(20*time.Minute), started, finished, window, "")
	if waiting.Ready {
		t.Fatalf("should still wait: %+v", waiting)
	}

	late := DecideOutcome(finished.Add(window+10*time.Minute), started, finished, window, "")
	if !late.Ready || late.Result != v1alpha1.OutcomeNotResolved || late.AlertResolvedAt != nil {
		t.Fatalf("timeout = %+v", late)
	}

	restart := DecideOutcome(finished.Add(window+11*time.Minute), started, finished, window, "2027-01-12T03:16:00Z")
	if !restart.Ready || restart.Result != v1alpha1.OutcomeResolved {
		t.Fatalf("restart with annotation = %+v", restart)
	}
}

func TestAlertAlreadyClearedIgnoresManualAndInvalidTimes(t *testing.T) {
	manual := &v1alpha1.RunbookExecution{}
	manual.Spec.Trigger.Source = "manual"
	manual.Annotations = map[string]string{
		v1alpha1.AnnotationAlertStartsAt:   "2027-01-12T03:11:58Z",
		v1alpha1.AnnotationAlertResolvedAt: "2027-01-12T03:14:40Z",
	}
	if AlertAlreadyCleared(manual) {
		t.Fatal("manual runs are not tracked")
	}

	tracked := &v1alpha1.RunbookExecution{}
	tracked.Spec.Trigger.Source = "alertmanager"
	tracked.Annotations = map[string]string{
		v1alpha1.AnnotationAlertStartsAt:   "2027-01-12T03:11:58.412Z",
		v1alpha1.AnnotationAlertResolvedAt: "not-a-time",
	}
	if AlertAlreadyCleared(tracked) {
		t.Fatal("invalid resolved time must be ignored")
	}
}
