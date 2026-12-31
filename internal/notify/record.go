package notify

import (
	"context"
	"encoding/json"
	"fmt"

	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func recordExecution(ctx context.Context, c client.Client, exec *v1alpha1.RunbookExecution, receiver, event, result string) (bool, error) {
	body, err := json.Marshal(map[string]any{
		"status": map[string]any{
			"notifications": map[string]any{
				receiver: map[string]string{event: result},
			},
		},
	})
	if err != nil {
		return false, err
	}
	current := exec.DeepCopy()
	if err := c.Status().Patch(ctx, current, client.RawPatch(types.MergePatchType, body)); err != nil {
		return false, err
	}
	return recordedExec(current, receiver, event), nil
}

func recordRunbook(ctx context.Context, c client.Client, rb *v1alpha1.Runbook, receiver, event, result string, at time.Time) (bool, error) {
	body, err := json.Marshal(map[string]any{
		"status": map[string]any{
			"notifications": map[string]any{
				receiver: map[string]any{
					event: map[string]string{
						"transitionTime": formatTime(at),
						"result":         result,
					},
				},
			},
		},
	})
	if err != nil {
		return false, err
	}
	current := rb.DeepCopy()
	if err := c.Status().Patch(ctx, current, client.RawPatch(types.MergePatchType, body)); err != nil {
		return false, err
	}
	return recordedRunbook(current, receiver, event, at), nil
}

func recordEvent(ctx context.Context, c client.Client, event pendingEvent, receiver, result string) (bool, error) {
	if event.exec != nil {
		return recordExecution(ctx, c, event.exec, receiver, event.kind, result)
	}
	if event.runbook != nil {
		return recordRunbook(ctx, c, event.runbook, receiver, event.kind, result, event.eventTime)
	}
	return false, fmt.Errorf("event has no object")
}
