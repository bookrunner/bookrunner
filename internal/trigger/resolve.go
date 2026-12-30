package trigger

import (
	"context"
	"log"
	"regexp"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var labelValuePattern = regexp.MustCompile(`^(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9])?$`)

func validLabelValue(value string) bool {
	return len(value) > 0 && len(value) <= 63 && labelValuePattern.MatchString(value)
}

func formatAlertTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseAlertTime(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, value)
	}
	if err != nil || parsed.IsZero() {
		return time.Time{}, false
	}
	return parsed, true
}

func trackedExecution(exec *v1alpha1.RunbookExecution) (time.Time, bool) {
	if exec.Spec.Trigger.Source != "alertmanager" {
		return time.Time{}, false
	}
	return parseAlertTime(exec.Annotations[v1alpha1.AnnotationAlertStartsAt])
}

func (s *Server) applyResolved(ctx context.Context, item alert) error {
	countAlert("", resultResolved)
	if !validLabelValue(item.Fingerprint) {
		return nil
	}
	var list v1alpha1.RunbookExecutionList
	if err := s.reader().List(ctx, &list, client.InNamespace(s.namespace()), client.MatchingLabels{
		v1alpha1.LabelAlertFingerprint: item.Fingerprint,
	}); err != nil {
		countAlert("", resultError)
		return err
	}
	endsText := formatAlertTime(item.EndsAt)
	for i := range list.Items {
		exec := &list.Items[i]
		startsAt, ok := trackedExecution(exec)
		if !ok || startsAt.After(item.EndsAt) {
			continue
		}
		if exec.Annotations[v1alpha1.AnnotationAlertResolvedAt] != "" {
			continue
		}
		if exec.Status.Outcome != nil {
			continue
		}
		if exec.Status.Phase == v1alpha1.PhaseRejected || exec.Status.Phase == v1alpha1.PhaseExpired {
			continue
		}
		if err := s.patchResolved(ctx, exec, endsText); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) patchResolved(ctx context.Context, exec *v1alpha1.RunbookExecution, endsText string) error {
	before := exec.DeepCopy()
	if exec.Annotations == nil {
		exec.Annotations = map[string]string{}
	}
	exec.Annotations[v1alpha1.AnnotationAlertResolvedAt] = endsText
	err := s.Client.Patch(ctx, exec, client.MergeFrom(before))
	if err == nil || apierrors.IsNotFound(err) {
		return nil
	}
	if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) || apierrors.IsConflict(err) {
		var current v1alpha1.RunbookExecution
		getErr := s.reader().Get(ctx, client.ObjectKeyFromObject(exec), &current)
		if apierrors.IsNotFound(getErr) {
			return nil
		}
		if getErr != nil {
			countAlert("", resultError)
			return getErr
		}
		if current.Annotations[v1alpha1.AnnotationAlertResolvedAt] != "" {
			return nil
		}
		countAlert("", resultRefused)
		log.Printf("resolved annotation refused: %v", err)
		return nil
	}
	countAlert("", resultError)
	return err
}
